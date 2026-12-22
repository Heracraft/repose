/**
 * Runs the portable Linux install path inside a real Electron runtime, where
 * `fs` is patched for `.asar` paths. Plain Node has no patch, so `ota.test.ts`
 * cannot see a failure here (the 0.1.4 to 0.1.5 update, DECISIONS I-2630).
 *
 * `electronInstall.test.ts` bundles this file and starts it with
 * `ELECTRON_RUN_AS_NODE=1 <electron> <bundle>`. It prints one JSON line:
 * `{ electron, checks: [{ name, ok, detail }] }`.
 */
import nodeFs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fs } from './originalFs';
import { buildTarGz, withPortableFeed } from './testFixtures';
import { MAX_INSTALLED_VERSIONS } from './updater';

interface Check {
	name: string;
	ok: boolean;
	detail: string;
}

const checks: Check[] = [];

function check(name: string, ok: boolean, detail: unknown = ''): void {
	checks.push({ name, ok, detail: typeof detail === 'string' ? detail : JSON.stringify(detail) });
}

function isFileOfSize(filePath: string, size: number): boolean {
	try {
		const st = fs.lstatSync(filePath);
		return st.isFile() && st.size === size;
	} catch {
		return false;
	}
}

/**
 * The smallest valid asar archive: a pickled header size, the pickled JSON
 * index, then the one file's byte. Electron reads a valid archive as a
 * directory; the control below fails if this stops being one.
 */
function minimalAsar(): Buffer {
	const index = Buffer.from(JSON.stringify({ files: { 'a.txt': { size: 1, offset: '0' } } }));
	const padded = Math.ceil(index.length / 4) * 4;
	const header = Buffer.alloc(16 + padded);
	header.writeUInt32LE(4, 0);
	header.writeUInt32LE(padded + 8, 4);
	header.writeUInt32LE(padded + 4, 8);
	header.writeUInt32LE(index.length, 12);
	index.copy(header, 16);
	return Buffer.concat([header, Buffer.from('x')]);
}

async function main(): Promise<void> {
	const asar = minimalAsar();

	// The control: this runtime does misread `.asar` paths. Without it a pass proves nothing.
	const control = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-asar-control-'));
	const controlAsar = path.join(control, 'default_app.asar');
	fs.writeFileSync(controlAsar, asar);
	check(
		'runtime patches fs for .asar paths',
		Boolean(process.versions.electron) &&
			fs !== nodeFs &&
			nodeFs.lstatSync(controlAsar).isDirectory() &&
			fs.lstatSync(controlAsar).isFile(),
		{ electron: process.versions.electron ?? null, noAsar: process.noAsar ?? false }
	);
	fs.rmSync(control, { recursive: true, force: true });

	const archive = buildTarGz([
		{ name: 'repose-desktop/', type: '5' },
		{ name: 'repose-desktop/repose-desktop', type: '0', content: '#!/bin/sh\n', mode: 0o755 },
		{ name: 'repose-desktop/resources/', type: '5' },
		{ name: 'repose-desktop/resources/default_app.asar', type: '0', content: asar },
		{ name: 'repose-desktop/resources/app.asar.unpacked/', type: '5' },
		{ name: 'repose-desktop/resources/app.asar.unpacked/addon.node', type: '0', content: 'x' },
		{ name: 'repose-desktop/resources/alias.asar', type: '2', linkname: 'default_app.asar' }
	]);
	const withAsar = { 'resources/default_app.asar': asar };
	// Seven builds on disk, each holding an archive as every build before I-2630 does.
	const builds = ['0.9.0', '0.9.1', '0.9.2', '0.9.3', '0.9.4', '0.9.5', '1.0.0'].map((version) => ({
		version,
		files: withAsar
	}));

	await withPortableFeed(builds, { current: '1.0.0' }, async (ctx) => {
		const versions = path.join(ctx.installRoot, 'versions');
		const installedAsar = (version: string) =>
			path.join(versions, version, 'resources', 'default_app.asar');
		ctx.feed.archive = archive;

		Object.assign(ctx.feed, { version: '1.0.1', seq: 2 });
		const first = await ctx.updaterFor('1.0.0').checkForUpdates();
		check('first update is ready', first.phase === 'ready', {
			phase: first.phase,
			code: first.errorCode ?? null,
			step: first.errorStep ?? null
		});
		check(
			'the .asar file, the .asar.unpacked directory and the .asar symlink are on disk',
			isFileOfSize(installedAsar('1.0.1'), asar.length) &&
				fs.existsSync(path.join(versions, '1.0.1/resources/app.asar.unpacked/addon.node')) &&
				fs.lstatSync(path.join(versions, '1.0.1/resources/alias.asar')).isSymbolicLink()
		);
		check(
			'current points at the new build',
			fs.readlinkSync(path.join(ctx.installRoot, 'current')) === 'versions/1.0.1'
		);
		const afterFirst = fs.readdirSync(versions).sort();
		check(
			'older builds that hold an archive are pruned whole',
			first.installedVersions?.length === MAX_INSTALLED_VERSIONS &&
				afterFirst.length === MAX_INSTALLED_VERSIONS,
			afterFirst
		);

		// Twice in a row: the build updated to now updates again.
		Object.assign(ctx.feed, { version: '1.0.2', seq: 3 });
		const second = await ctx.updaterFor('1.0.1').checkForUpdates();
		check('second update is ready', second.phase === 'ready', {
			phase: second.phase,
			code: second.errorCode ?? null,
			step: second.errorStep ?? null
		});

		// The same version again replaces a build directory that holds an archive.
		Object.assign(ctx.feed, { version: '1.0.2', seq: 4 });
		const again = await ctx.updaterFor('1.0.1').checkForUpdates();
		check(
			'an update over an installed build of the same version is ready',
			again.phase === 'ready' && isFileOfSize(installedAsar('1.0.2'), asar.length),
			{ phase: again.phase, code: again.errorCode ?? null, step: again.errorStep ?? null }
		);

		const switched = ctx.updaterFor('1.0.2').switchVersion('1.0.1');
		check(
			'switching to another installed build works',
			switched.ok && fs.readlinkSync(path.join(ctx.installRoot, 'current')) === 'versions/1.0.1',
			switched
		);

		// A download that stops halfway through unpacking, after the archive is written:
		// the code and the step, no path in the log, and the half-unpacked build removed.
		Object.assign(ctx.feed, {
			version: '1.0.3',
			seq: 5,
			archive: buildTarGz([
				{ name: 'repose-desktop/', type: '5' },
				{ name: 'repose-desktop/resources/default_app.asar', type: '0', content: asar },
				{ name: 'repose-desktop/blocker', type: '0', content: 'x' },
				{ name: 'repose-desktop/blocker/child', type: '0', content: 'x' }
			])
		});
		const broken = await ctx.updaterFor('1.0.1').checkForUpdates();
		check(
			'a failed unpack reports install at extract and leaves nothing behind',
			broken.phase === 'error' &&
				broken.errorCode === 'install' &&
				broken.errorStep === 'extract' &&
				!fs.readdirSync(versions).some((name) => name.startsWith('.staging-')),
			{ phase: broken.phase, code: broken.errorCode ?? null, step: broken.errorStep ?? null }
		);
		check(
			'the diagnostics log names the step and holds no path',
			ctx.logText().includes('code=install step=extract') && !ctx.logText().includes(ctx.tmp)
		);
	});
}

main()
	.catch((err: unknown) => {
		check('harness ran to the end', false, err instanceof Error ? err.message : String(err));
	})
	.finally(() => {
		process.stdout.write(`${JSON.stringify({ electron: process.versions.electron ?? null, checks })}\n`);
	});
