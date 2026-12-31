import type { TerminalWindow } from './types';

export interface TerminalTab {
	win: TerminalWindow;
	name: string;
	/** What tells it apart at a glance: its port, the program that runs, or its folder. */
	detail: string;
	kind: 'port' | 'program' | 'folder' | 'none';
}

export function folderName(path: string | undefined): string {
	return path?.replace(/\/+$/, '').split('/').pop() ?? '';
}

/**
 * Names the tabs. Two that would read the same get a number. home is the open thread's
 * checkout: a terminal there does not say so, since most are.
 */
export function terminalTabs(
	windows: TerminalWindow[],
	portOf: (win: TerminalWindow) => number | undefined = () => undefined,
	home = ''
): TerminalTab[] {
	const tabs = windows.map((win): TerminalTab => {
		const name = (win.name || 'shell').trim();
		const port = portOf(win);
		if (port) return { win, name, detail: `:${port}`, kind: 'port' };
		const kind = win.running ? 'program' : 'folder';
		const said = win.running ? win.command : folderName(win.cwd);
		if (!said || said === name || (kind === 'folder' && said === home)) {
			return { win, name, detail: '', kind: 'none' };
		}
		return { win, name, detail: said, kind };
	});
	// A narrow panel leaves folders out, so they cannot be what tells two apart.
	const keyOf = (t: TerminalTab) => `${t.name}\n${t.kind === 'folder' ? '' : t.detail}`;
	const total: Record<string, number> = {};
	for (const t of tabs) total[keyOf(t)] = (total[keyOf(t)] ?? 0) + 1;
	const count: Record<string, number> = {};
	return tabs.map((t) => {
		const key = keyOf(t);
		if (total[key] < 2) return t;
		count[key] = (count[key] ?? 0) + 1;
		return { ...t, name: `${t.name} ${count[key]}` };
	});
}

/**
 * How many terminals stay connected, the shown one included. The gateway carries 16
 * connections per project, for all open pages of it together.
 */
export const KEPT_TERMINALS = 3;

/**
 * The terminals to keep connected, the last shown at the end, so that going back to one
 * draws what is there and dials nothing.
 */
export function keptTerminals(
	kept: string[],
	shown: string | undefined,
	windows: Pick<TerminalWindow, 'id'>[]
): string[] {
	const next = kept.filter((id) => id !== shown && windows.some((w) => w.id === id));
	if (shown) next.push(shown);
	return next.slice(-KEPT_TERMINALS);
}
