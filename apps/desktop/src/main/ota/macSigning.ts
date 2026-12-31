import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { fs } from './originalFs';

/**
 * Bounds the single startup `codesign -dv` metadata inspection on macOS.
 * Not shared with any other operation.
 */
const MAC_CODESIGN_INSPECT_TIMEOUT_MS = 2_000;

/**
 * Parses `codesign -dv` output (stdout/stderr) and returns true only when the
 * bundle has a non-adhoc certificate signature with a real TeamIdentifier
 * (required by Squirrel.Mac for in-place OTA updates; DECISIONS I-2772).
 */
export function parseMacCodesignInfo(output: string): boolean {
	if (!output) return false;
	if (/^Signature=adhoc$/m.test(output)) {
		return false;
	}
	const teamMatch = output.match(/^TeamIdentifier=(.+)$/m);
	if (!teamMatch) return false;
	const team = teamMatch[1].trim();
	if (!team || team === 'not set') {
		return false;
	}
	return /^Authority=.+$/m.test(output);
}

export interface DetectMacSignedOptions {
	platform?: NodeJS.Platform;
	isPackaged?: boolean;
	execPath?: string;
	env?: NodeJS.ProcessEnv;
	runCodesign?: (bundlePath: string) => string;
}

function defaultRunCodesign(bundlePath: string): string {
	// `codesign -dv` writes signing metadata to stderr while exiting 0, so use
	// spawnSync to capture both stdout and stderr cleanly.
	const res = spawnSync('codesign', ['-dv', bundlePath], {
		encoding: 'utf8',
		timeout: MAC_CODESIGN_INSPECT_TIMEOUT_MS
	});
	if (res.error || res.status !== 0) {
		throw res.error ?? new Error(`codesign exited with status ${String(res.status)}`);
	}
	return `${res.stdout ?? ''}\n${res.stderr ?? ''}`;
}

/**
 * Returns true only when running inside a packaged macOS `.app` signed with a
 * real Apple signing certificate (not ad-hoc). Fails closed on ad-hoc builds so
 * Squirrel.Mac does not download a 100+ MB zip only to reject it at handoff.
 */
export function detectMacBundleCodeSigned(opts: DetectMacSignedOptions): boolean {
	const platform = opts.platform ?? process.platform;
	if (platform !== 'darwin' || !opts.isPackaged) return false;

	const env = opts.env ?? process.env;
	if (env.REPOSE_DESKTOP_MAC_SIGNED === '1') return true;
	if (env.REPOSE_DESKTOP_MAC_SIGNED === '0') return false;

	const execPath = opts.execPath ?? process.execPath;
	const bundleRoot = path.resolve(execPath, '../../..');
	const codeResources = path.resolve(execPath, '../../_CodeSignature/CodeResources');
	if (!fs.existsSync(codeResources)) return false;

	const runner = opts.runCodesign ?? defaultRunCodesign;
	try {
		const output = runner(bundleRoot);
		return parseMacCodesignInfo(output);
	} catch {
		return false;
	}
}
