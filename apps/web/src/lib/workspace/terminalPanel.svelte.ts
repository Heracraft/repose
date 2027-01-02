// The Terminal panel: whether it is open, how tall it is, and the scripts of the open
// thread's checkout. The windows are tmux's, on the machine; workspaceStore lists them.
// Closing the panel only stops showing them.
import { toast } from 'svelte-sonner';
import * as api from './api';
import { formatWorkspaceError } from './errorCopy';
import { filterPreviewablePorts, workspaceSelfPort } from './ports';
import { workspaceStore } from './store.svelte';
import type { DetectedScript, ListeningPort, TerminalWindow, WorkspaceScript } from './types';

export const TERMINAL_MIN_PX = 160;
export const TERMINAL_DEFAULT_PX = 300;
/** What stays for the header, the last lines of the thread and the composer. */
export const CANVAS_MIN_PX = 330;

const HEIGHT_KEY = 'repose.ws.terminalHeightPx';
const OPEN_KEY = 'repose.ws.terminalOpen';

function read(key: string): string | null {
	try {
		return localStorage.getItem(key);
	} catch {
		return null;
	}
}

function write(key: string, value: string): void {
	try {
		localStorage.setItem(key, value);
	} catch {
		// A browser without storage forgets it on reload.
	}
}

/** The daemon's isShellName. */
function isShellName(command: string): boolean {
	return /^-?(bash|zsh|fish|sh|dash|ksh|nu|xonsh|elvish|tcsh)?$/i.test(command.trim());
}

/** What the daemon says starts in lower case, as errors do in Go. */
export function sentence(text: string): string {
	return text.charAt(0).toUpperCase() + text.slice(1);
}

/** The height the panel may have in a column of columnPx. */
export function clampTerminalHeight(px: number, columnPx: number): number {
	const max = Math.max(TERMINAL_MIN_PX, columnPx - CANVAS_MIN_PX);
	return Math.round(Math.min(max, Math.max(TERMINAL_MIN_PX, px)));
}

/** A script to save: a new one, one to edit, or one the repository suggested. */
export type ScriptDraft = Omit<WorkspaceScript, 'id'> & { id?: string };

class TerminalPanel {
	#open = $state(false);
	#heightPx = $state(TERMINAL_DEFAULT_PX);
	maximized = $state(false);
	/** Counts up when the terminal must take the keyboard. */
	focusNonce = $state(0);

	#scripts = $state<WorkspaceScript[]>([]);
	#detected = $state<DetectedScript[]>([]);
	/** False on a machine whose daemon is from before scripts. */
	scriptsSupported = $state(false);
	/** The scripts could not be read: the menu says so and offers another try. */
	scriptsFailed = $state(false);
	/** The Scripts menu, which the palette opens too. */
	menuOpen = $state(false);
	draft = $state<ScriptDraft | null>(null);
	/** The window that waits for "Stop and close?". */
	closing = $state<TerminalWindow | null>(null);
	/** What is starting: a script's id, or a command. */
	starting = $state<string | null>(null);

	#seq = 0;

	constructor() {
		if (typeof window === 'undefined') return;
		const saved = Number(read(HEIGHT_KEY));
		if (Number.isFinite(saved) && saved >= TERMINAL_MIN_PX) this.#heightPx = saved;
		this.#open = read(OPEN_KEY) === 'true' && window.innerWidth >= 768;
	}

	get open(): boolean {
		return this.#open;
	}

	get heightPx(): number {
		return this.#heightPx;
	}
	set heightPx(px: number) {
		this.#heightPx = Math.max(TERMINAL_MIN_PX, Math.round(px));
		write(HEIGHT_KEY, String(this.#heightPx));
	}

	get scripts(): WorkspaceScript[] {
		return this.#scripts;
	}
	get detected(): DetectedScript[] {
		return this.#detected;
	}

	/** Terminals where a program runs, open panel or not. */
	get runningCount(): number {
		return workspaceStore.terminals.filter((w) => w.running).length;
	}

	show(): void {
		this.#open = true;
		this.focusNonce += 1;
		write(OPEN_KEY, 'true');
	}

	hide(opts?: { focusComposer?: boolean }): void {
		if (!this.#open) return;
		this.#open = false;
		this.maximized = false;
		this.menuOpen = false;
		write(OPEN_KEY, 'false');
		// The terminal goes with its focus; the composer is where the person was.
		if (opts?.focusComposer === false || typeof document === 'undefined') return;
		requestAnimationFrame(() => {
			const at = document.activeElement;
			if (at && at !== document.body) return;
			document.querySelector<HTMLElement>('.composer-input')?.focus({ preventScroll: true });
		});
	}

	toggle(): void {
		if (this.#open) this.hide();
		else this.show();
	}

	/** A tab's desk comes back with its terminal open or closed. The keyboard stays where it is. */
	restore(open: boolean): void {
		if (this.#open === open) return;
		this.#open = open;
		if (!open) {
			this.maximized = false;
			this.menuOpen = false;
		}
		write(OPEN_KEY, String(open));
	}

	async #run<T>(what: string, start: () => Promise<T>): Promise<T | undefined> {
		if (this.starting) return undefined;
		this.starting = what;
		try {
			return await start();
		} catch (err) {
			toast.error(sentence(formatWorkspaceError(err, 'The terminal did not open')));
			return undefined;
		} finally {
			this.starting = null;
			this.focusNonce += 1;
		}
	}

	/** A shell in the open thread's checkout. */
	async newShell(): Promise<void> {
		this.show();
		await this.#run('shell', () =>
			workspaceStore.createTerminalWindow({ cwd: workspaceStore.activeWorktreePath })
		);
	}

	openScripts(): void {
		this.show();
		this.menuOpen = true;
		void this.reloadScripts();
	}

	addScript(from?: ScriptDraft): void {
		this.menuOpen = false;
		this.draft = from ?? { name: '', command: '' };
	}

	/** Types command into a new window, where it runs on when the page closes. */
	async runCommand(command: string, opts?: { name?: string; cwd?: string }): Promise<void> {
		// A daemon from before scripts would open a shell and leave the command out.
		if (!this.scriptsSupported) return;
		this.show();
		const root = workspaceStore.activeWorktreePath;
		const cwd = opts?.cwd && root ? `${root.replace(/\/+$/, '')}/${opts.cwd}` : root;
		// With no name it is a shell like any other: its tab says what runs in it now.
		await this.#run(command, () =>
			workspaceStore.createTerminalWindow({ cwd, name: opts?.name, command })
		);
	}

	async runScript(script: WorkspaceScript, opts?: { restart?: boolean }): Promise<void> {
		const machine = workspaceStore.activeMachineSlug;
		if (!machine) return;
		this.show();
		const res = await this.#run(script.id, () =>
			api.runScript(machine, script.id, {
				worktree: workspaceStore.activeWorktreePath,
				restart: opts?.restart
			})
		);
		if (res && workspaceStore.activeMachineSlug === machine) {
			workspaceStore.showTerminalWindow(res.window);
		}
	}

	/** Closes a window at once when its shell is idle, and asks when a program runs in it. */
	async requestClose(win: TerminalWindow): Promise<void> {
		let unsaid = false;
		if (!this.scriptsSupported) {
			// A daemon from before scripts never says that a program runs, nor that the list
			// changed: ask it what is there now. It calls a window it just opened "tmux".
			await workspaceStore.refreshTerminals();
			win = workspaceStore.terminals.find((w) => w.id === win.id) ?? win;
			unsaid = win.command !== 'tmux' && !isShellName(win.command);
		}
		if (win.running || unsaid || this.portOf(win)) {
			this.closing = win;
			return;
		}
		await this.close(win);
	}

	async close(win: TerminalWindow): Promise<void> {
		this.closing = null;
		try {
			await workspaceStore.closeTerminalWindow(win.id);
			if (workspaceStore.terminals.length === 0) this.hide();
			else this.focusNonce += 1;
		} catch (err) {
			toast.error(sentence(formatWorkspaceError(err, 'The terminal did not close')));
			void workspaceStore.refreshTerminals();
		}
	}

	/** The shell of a window ended by itself (`exit`, or a close from elsewhere). */
	ended(windowId: string): void {
		workspaceStore.forgetTerminalWindow(windowId);
		// The person may still be typing: that text must not land in a message to an agent.
		if (workspaceStore.terminals.length === 0) this.hide({ focusComposer: false });
		else this.focusNonce += 1;
	}

	scriptOf(win: TerminalWindow | undefined): WorkspaceScript | undefined {
		return win?.script_id ? this.#scripts.find((s) => s.id === win.script_id) : undefined;
	}

	/** The app a window serves: a port of a process in it, or its script's own port. */
	portOf(win: TerminalWindow | undefined): ListeningPort | undefined {
		if (!win) return undefined;
		const apps = filterPreviewablePorts(workspaceStore.ports, workspaceSelfPort()).filter(
			(p) => p.http_ok
		);
		const wanted = this.scriptOf(win)?.preview_port;
		return (
			apps.find((p) => p.terminal_id === win.id && p.port === wanted) ??
			apps.find((p) => p.terminal_id === win.id) ??
			(win.running && wanted ? apps.find((p) => p.port === wanted) : undefined)
		);
	}

	forgetScripts(): void {
		this.#seq += 1;
		this.#scripts = [];
		this.#detected = [];
		this.scriptsSupported = false;
		this.scriptsFailed = false;
	}

	async loadScripts(machine: string, worktree?: string): Promise<void> {
		const seq = ++this.#seq;
		try {
			const res = await api.getScripts(machine, worktree);
			if (seq !== this.#seq) return;
			this.#scripts = res?.scripts ?? [];
			this.#detected = res?.detected ?? [];
			this.scriptsSupported = res !== null;
			this.scriptsFailed = false;
		} catch {
			if (seq === this.#seq) this.scriptsFailed = true;
		}
	}

	reloadScripts(): Promise<void> {
		return this.loadScripts(workspaceStore.activeMachineSlug, workspaceStore.activeWorktreePath);
	}

	/** Throws what the daemon said, for the form to show. */
	async saveScript(draft: ScriptDraft): Promise<void> {
		await api.saveScript(
			workspaceStore.activeMachineSlug,
			draft,
			workspaceStore.activeWorktreePath
		);
		await this.reloadScripts();
	}

	async deleteScript(id: string): Promise<void> {
		await api.deleteScript(workspaceStore.activeMachineSlug, id, workspaceStore.activeWorktreePath);
		await this.reloadScripts();
	}
}

export const terminalPanel = new TerminalPanel();
