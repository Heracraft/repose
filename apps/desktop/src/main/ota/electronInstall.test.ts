import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { build } from 'esbuild';
import { describe, expect, it } from 'vitest';

const otaDir = __dirname;

interface HarnessReport {
	electron: string | null;
	checks: Array<{ name: string; ok: boolean; detail: string }>;
}

/**
 * The Electron binary the harness runs in. `REPOSE_DESKTOP_ELECTRON_BIN` points
 * it at a packaged build (`out/linux/repose-desktop/repose-desktop-bin`).
 * A missing binary fails the test: a skip here would hide the one bug plain
 * Node cannot see.
 */
function electronBinary(): string {
	const override = process.env.REPOSE_DESKTOP_ELECTRON_BIN?.trim();
	if (override) return override;
	return createRequire(import.meta.url)('electron') as unknown as string;
}

describe('OTA install under the Electron runtime', () => {
	it('keeps every ota module on originalFs', () => {
		const direct = fs
			.readdirSync(otaDir)
			.filter(
				(name) =>
					name.endsWith('.ts') &&
					!name.endsWith('.test.ts') &&
					!name.endsWith('.harness.ts') &&
					name !== 'originalFs.ts'
			)
			.filter((name) =>
				/['"](?:node:)?fs(?:\/promises)?['"]/.test(fs.readFileSync(path.join(otaDir, name), 'utf8'))
			);
		// Electron's `fs` reads a `.asar` path as an archive; `originalFs.ts` says why that breaks an install.
		expect(direct).toEqual([]);
	});

	it(
		'installs, replaces and prunes builds that hold .asar files, twice in a row',
		async () => {
			const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-electron-'));
			try {
				const bundle = path.join(tmp, 'harness.cjs');
				await build({
					entryPoints: [path.join(otaDir, 'electronInstall.harness.ts')],
					outfile: bundle,
					bundle: true,
					platform: 'node',
					format: 'cjs',
					target: 'node22',
					external: ['electron', 'original-fs'],
					logLevel: 'silent'
				});

				const env: NodeJS.ProcessEnv = {
					...process.env,
					ELECTRON_RUN_AS_NODE: '1',
					HOME: tmp,
					TMPDIR: tmp
				};
				// This one switches the patch off, and the run would then prove nothing.
				delete env.ELECTRON_NO_ASAR;
				const run = spawnSync(electronBinary(), [bundle], {
					env,
					encoding: 'utf8',
					timeout: 90_000
				});
				expect(run.error).toBeUndefined();

				const line = run.stdout.split('\n').find((l) => l.startsWith('{"electron"'));
				expect(line, `no report from the harness; stderr: ${run.stderr.slice(-400)}`).toBeDefined();
				const report = JSON.parse(line!) as HarnessReport;
				expect(report.electron).toBeTruthy();
				expect(report.checks.length).toBeGreaterThan(0);
				expect(report.checks.filter((c) => !c.ok)).toEqual([]);
			} finally {
				fs.rmSync(tmp, { recursive: true, force: true });
			}
		},
		120_000
	);
});
