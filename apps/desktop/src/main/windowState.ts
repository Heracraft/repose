import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

export interface Rect {
	x: number;
	y: number;
	width: number;
	height: number;
}

export interface WindowBoundsState {
	x?: number;
	y?: number;
	width: number;
	height: number;
	maximized?: boolean;
}

export interface WindowBoundsDefaults {
	width: number;
	height: number;
	minWidth: number;
	minHeight: number;
}

const WINDOW_STATE_FILE = 'window-state.json';

export function resolveWindowStatePath(userDataDir?: string): string {
	const base =
		userDataDir ||
		path.join(
			process.env.XDG_CONFIG_HOME || path.join(os.homedir(), '.config'),
			'repose-desktop'
		);
	return path.join(base, WINDOW_STATE_FILE);
}

export function readWindowState(userDataDir?: string): WindowBoundsState | null {
	const filePath = resolveWindowStatePath(userDataDir);
	try {
		const raw = fs.readFileSync(filePath, 'utf8');
		const parsed = JSON.parse(raw) as Partial<WindowBoundsState>;
		if (
			typeof parsed.width !== 'number' ||
			!Number.isFinite(parsed.width) ||
			typeof parsed.height !== 'number' ||
			!Number.isFinite(parsed.height)
		) {
			return null;
		}
		const state: WindowBoundsState = {
			width: Math.round(parsed.width),
			height: Math.round(parsed.height)
		};
		if (typeof parsed.x === 'number' && Number.isFinite(parsed.x)) {
			state.x = Math.round(parsed.x);
		}
		if (typeof parsed.y === 'number' && Number.isFinite(parsed.y)) {
			state.y = Math.round(parsed.y);
		}
		if (typeof parsed.maximized === 'boolean') {
			state.maximized = parsed.maximized;
		}
		return state;
	} catch {
		return null;
	}
}

export function writeWindowState(state: WindowBoundsState, userDataDir?: string): void {
	const filePath = resolveWindowStatePath(userDataDir);
	try {
		fs.mkdirSync(path.dirname(filePath), { recursive: true });
		const tmp = `${filePath}.${process.pid}.tmp`;
		const payload: WindowBoundsState = {
			width: Math.round(state.width),
			height: Math.round(state.height),
			...(typeof state.x === 'number' && Number.isFinite(state.x) ? { x: Math.round(state.x) } : {}),
			...(typeof state.y === 'number' && Number.isFinite(state.y) ? { y: Math.round(state.y) } : {}),
			...(typeof state.maximized === 'boolean' ? { maximized: state.maximized } : {})
		};
		fs.writeFileSync(tmp, `${JSON.stringify(payload, null, 2)}\n`, { mode: 0o600 });
		fs.renameSync(tmp, filePath);
	} catch {
		// Non-fatal persistence error.
	}
}

/**
 * Clamps saved window bounds against a display's visible workArea so unplugging
 * an external monitor or shrinking resolution never strands the window off-screen.
 */
export function clampWindowBounds(
	saved: WindowBoundsState | null,
	workArea: Rect,
	defaults: WindowBoundsDefaults
): WindowBoundsState {
	const maxWidth = Math.max(defaults.minWidth, Math.floor(workArea.width));
	const maxHeight = Math.max(defaults.minHeight, Math.floor(workArea.height));

	const rawWidth = saved?.width ?? defaults.width;
	const rawHeight = saved?.height ?? defaults.height;
	const width = Math.min(Math.max(Math.round(rawWidth), defaults.minWidth), maxWidth);
	const height = Math.min(Math.max(Math.round(rawHeight), defaults.minHeight), maxHeight);

	if (saved === null || typeof saved.x !== 'number' || typeof saved.y !== 'number') {
		return {
			width,
			height,
			maximized: Boolean(saved?.maximized)
		};
	}

	const minX = Math.floor(workArea.x);
	const maxX = Math.floor(workArea.x + Math.max(0, workArea.width - width));
	const minY = Math.floor(workArea.y);
	const maxY = Math.floor(workArea.y + Math.max(0, workArea.height - height));

	const x = Math.min(Math.max(Math.round(saved.x), minX), maxX);
	const y = Math.min(Math.max(Math.round(saved.y), minY), maxY);

	return {
		x,
		y,
		width,
		height,
		maximized: Boolean(saved.maximized)
	};
}
