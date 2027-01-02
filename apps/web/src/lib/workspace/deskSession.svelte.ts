/**
 * The running half of desk tabs: it watches which thread the centre shows, puts that tab's
 * desk back, keeps the desk current while you work, and tells each machine's daemon what is
 * on your screen so the thread's agent can ask (docs/interfaces/workspace-attention.md).
 *
 * Two kinds of things stand beside a thread. Its files, its side thread and its commit are the
 * thread's: they come and go with its tab, and a new tab starts with none. Preview, the
 * machine's browser and its panel are the machine's: one left up stays up while you move
 * between that machine's threads, until a thread shows a surface of its own that you chose
 * later.
 *
 * Only your click or key moves the centre or the dock. What an agent does arrives here as a
 * count on a tab or a surface, and nothing in this file opens anything by itself.
 */
import { untrack } from 'svelte';
import {
	deskTabKey,
	deskTabs,
	isSharedSurface,
	type Desk,
	type DeskTab,
	type DeskTabRef
} from './deskTabs.svelte';
import { deskFilePath as fullPath, isDeskWork, planDesk } from './deskPlan';
import { workspaceStore } from './store.svelte';
import type { AttentionBeat, DeskItem, DeskItemKind, DeskResponse, DeskView } from './types';

/**
 * What the session needs from the page around it. The shell hands these over when it starts
 * the session, so the keyboard shortcuts can call the session without loading the API.
 */
export interface DeskSessionHost {
	terminal: { readonly open: boolean; restore(open: boolean): void };
	api: {
		putAttention(machine: string, beat: AttentionBeat): Promise<boolean>;
		getDesk(machine: string, threadId: string): Promise<DeskResponse | null>;
		putDesk(
			machine: string,
			threadId: string,
			body: DeskView & { client_id: string; seen_item_ids?: string[] }
		): Promise<DeskResponse | null>;
	};
}

const BEAT_MS = 30_000;
const SETTLE_MS = 500;
/** After this much quiet, your next key, click or scroll is told to the daemon at once. */
const QUIET_MS = 5_000;

function canonical(value: unknown): string {
	return JSON.stringify(value, (_k, v: unknown) =>
		v && typeof v === 'object' && !Array.isArray(v)
			? Object.fromEntries(
					Object.entries(v as Record<string, unknown>)
						.filter(([, x]) => x !== undefined)
						.sort(([a], [b]) => a.localeCompare(b))
				)
			: v
	);
}

/** Two desks that put the same things on screen. */
export function sameDesk(a: Desk | null, b: Desk | null): boolean {
	return canonical(a) === canonical(b);
}

/**
 * One id for one page load, held in memory. A window opened from this one copies
 * sessionStorage, so an id kept there would make two pages one.
 */
function newClientId(): string {
	const bytes = new Uint8Array(6);
	try {
		crypto.getRandomValues(bytes);
	} catch {
		for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256);
	}
	return `c-${Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')}`;
}

/** A thread sent a moment ago, before its machine named it: the daemon does not know it yet. */
function unsent(threadId: string): boolean {
	return threadId.startsWith('opt-thr-');
}

function isPhone(): boolean {
	return typeof window !== 'undefined' && window.innerWidth < 768;
}

function lines(start?: number, end?: number): string | undefined {
	if (!start) return undefined;
	return end && end !== start ? `${start}-${end}` : String(start);
}

/** The path as an agent writes it: from the checkout's root. */
function fromRoot(path: string, worktree: string | undefined): string {
	const root = worktree?.replace(/\/+$/, '');
	return root && path.startsWith(`${root}/`) ? path.slice(root.length + 1) : path;
}

function parseLines(text?: string): { startLine?: number; endLine?: number } {
	const m = /^(\d+)(?:-(\d+))?$/.exec(text ?? '');
	if (!m) return {};
	return { startLine: Number(m[1]), endLine: m[2] ? Number(m[2]) : undefined };
}

class DeskSession {
	/** What the shown thread's agent put beside it. */
	#items = $state<DeskItem[]>([]);
	#itemsKey: string | null = null;
	#client = newClientId();
	#lastInput = Date.now();
	#lastBeat = 0;
	#seenQueue: string[] = [];
	/** You clicked a tab's count: its first unopened item opens once the tab's items arrive. */
	#benchFor: string | null = null;
	#host: DeskSessionHost | null = null;
	/** Whether each of the agent's items was on screen when last looked: one that arrives on screen is not yet read. */
	#onScreen: Record<string, boolean> = {};
	/** What stood on screen at the last look, to tell what you changed since. */
	#last: Desk | null = null;

	/** Counts up when you ask to rename the shown thread (F2): the header's title becomes a field. */
	renameNonce = $state(0);

	requestRename(): boolean {
		if (!this.#current() || this.#pageOpen()) return false;
		this.renameNonce += 1;
		return true;
	}

	get items(): readonly DeskItem[] {
		return this.#items;
	}

	/** The agent's items of one kind that you have not opened. */
	unseen(kind: DeskItemKind): DeskItem[] {
		return this.#items.filter((i) => i.kind === kind && !i.seen);
	}

	/** True for a file the agent put here that you have not looked at. */
	isUnseenFile(path: string, worktree?: string): boolean {
		const full = fullPath(path, worktree);
		return this.#items.some(
			(i) => i.kind === 'file' && !i.seen && fullPath(i.path, i.worktree) === full
		);
	}

	/** The line the agent wrote beside a file it put here. */
	noteFor(path: string, worktree?: string): string | undefined {
		const full = fullPath(path, worktree);
		return this.#items.find((i) => i.kind === 'file' && fullPath(i.path, i.worktree) === full)?.note;
	}

	// ---------- What your click does to the set ----------

	#current(): DeskTabRef | undefined {
		const machine = workspaceStore.activeMachineSlug;
		const threadId = workspaceStore.activeThreadId;
		if (!machine || !threadId || workspaceStore.draftNewThread) return undefined;
		return { machine, threadId };
	}

	/** Workspace settings or the list of all goals is in the thread's place. The thread waits under it. */
	#pageOpen(): boolean {
		return workspaceStore.settingsOpen || workspaceStore.goalListOpen;
	}

	isShown(ref: DeskTabRef): boolean {
		const cur = this.#current();
		return Boolean(
			cur && cur.machine === ref.machine && cur.threadId === ref.threadId && !this.#pageOpen()
		);
	}

	/**
	 * Gives the centre to a tab's thread. Settings, the goals list and a thread not yet sent give
	 * way first: the thread under one of them is the store's open thread already, and the store
	 * may have nothing to select.
	 */
	show(ref: DeskTabRef): void {
		workspaceStore.closeSettings();
		workspaceStore.closeGoalList();
		if (workspaceStore.draftNewThread) workspaceStore.draftNewThread = false;
		void workspaceStore.selectThread(ref.machine, ref.threadId);
	}

	/** The thread, with the first thing its agent left for you open beside it. */
	showBench(ref: DeskTabRef): void {
		if (this.isShown(ref)) {
			this.walk(1);
			return;
		}
		const cur = this.#current();
		const under = cur && cur.machine === ref.machine && cur.threadId === ref.threadId;
		if (!under) this.#benchFor = deskTabKey(ref.machine, ref.threadId);
		this.show(ref);
		// Its items are here already when it was only under a page.
		if (under) this.walk(1);
	}

	/**
	 * Closes a tab. The turn runs on and the thread stays in the rail. With no tab named, it
	 * closes what the centre shows: a page over a thread goes, and the thread keeps its tab.
	 */
	close(ref?: DeskTabRef): void {
		if (!ref && this.#pageOpen()) {
			workspaceStore.closeSettings();
			workspaceStore.closeGoalList();
			return;
		}
		const target = ref ?? this.#current();
		if (!target) return;
		const wasShown = this.isShown(target);
		const next = deskTabs.close(target.machine, target.threadId);
		if (!wasShown) return;
		if (next) this.show(next);
		else workspaceStore.startDraftThread(target.machine);
	}

	/** The tab closed last, back in its place and with its desk. */
	reopen(): boolean {
		const ref = deskTabs.reopen((r) =>
			workspaceStore.threads.some((t) => t.machine === r.machine && t.id === r.threadId)
		);
		if (!ref) return false;
		this.show(ref);
		return true;
	}

	/** The tab at a place in the strip, from 1. */
	jump(position: number): boolean {
		const tab = deskTabs.at(position);
		if (!tab) return false;
		if (!this.isShown(tab)) this.show(tab);
		return true;
	}

	step(delta: 1 | -1): boolean {
		const cur = this.#current();
		const tab = deskTabs.step(cur?.machine, cur?.threadId, delta);
		if (!tab) return false;
		this.show(tab);
		return true;
	}

	/** Puts a tab's thread beside the centre's, where it stays until you close it. */
	openInSplit(ref: DeskTabRef): void {
		if (this.isShown(ref)) return;
		deskTabs.keep(ref.machine, ref.threadId);
		workspaceStore.openSideThread(ref.machine, ref.threadId, { pin: true });
	}

	// ---------- What the agent put beside the shown thread ----------

	#markSeen(ids: string[]): void {
		const fresh = ids.filter((id) => this.#items.some((i) => i.id === id && !i.seen));
		if (fresh.length === 0) return;
		this.#items = this.#items.map((i) => (fresh.includes(i.id) ? { ...i, seen: true } : i));
		this.#seenQueue.push(...fresh);
		const cur = this.#current();
		if (cur) {
			deskTabs.noteStaged(cur.machine, cur.threadId, this.#items.filter((i) => !i.seen).length);
		}
	}

	/** Opens one of the agent's items in the surface that shows its kind. */
	#openItem(item: DeskItem): boolean {
		const cur = this.#current();
		if (!cur) return false;
		if (item.kind === 'file' && item.path) {
			workspaceStore.openFile(fullPath(item.path, item.worktree), {
				pin: true,
				worktree: item.worktree,
				...parseLines(item.lines)
			});
		} else if (item.kind === 'port' && item.port) {
			workspaceStore.openPortPreview(item.port, { userPicked: true, path: item.url_path });
		} else if (item.kind === 'thread' && item.thread_id) {
			workspaceStore.openSideThread(cur.machine, item.thread_id, { pin: true });
		} else if (item.kind === 'commit' && item.sha) {
			workspaceStore.openCommit({
				machine: cur.machine,
				sha: item.sha,
				worktree: item.worktree,
				threadId: item.from_thread_id || cur.threadId
			});
		} else {
			return false;
		}
		return true;
	}

	/**
	 * You clicked a surface that holds something from the agent: it opens there. Returns false
	 * when the agent put nothing of that kind, and the click does what it always did.
	 */
	openStaged(kind: DeskItemKind): boolean {
		const waiting = this.unseen(kind);
		if (waiting.length === 0) return false;
		if (kind === 'file') {
			// Each becomes a file tab; the first one is the one shown.
			for (const item of [...waiting].reverse()) this.#openItem(item);
			this.#markSeen([waiting[0].id]);
			return true;
		}
		if (!this.#openItem(waiting[0])) return false;
		this.#markSeen([waiting[0].id]);
		return true;
	}

	#isOnScreen(item: DeskItem, desk: Desk): boolean {
		if (item.kind === 'file') {
			const file = desk.dock === 'file' ? desk.files[desk.shownFile] : undefined;
			return Boolean(
				file && fullPath(file.path, file.worktree) === fullPath(item.path, item.worktree)
			);
		}
		if (item.kind === 'port') {
			return desk.dock === 'preview' && desk.preview.kind === 'port' && desk.preview.port === item.port;
		}
		if (item.kind === 'thread') {
			return desk.dock === 'thread' && desk.side?.threadId === item.thread_id;
		}
		return Boolean(desk.dock === 'commit' && item.sha && desk.commit?.sha.startsWith(item.sha));
	}

	/**
	 * The item from the agent that the dock shows now, with its place among them. The dock's
	 * head reads this to say whose it is and to step to the next.
	 */
	get bench(): { item: DeskItem; index: number; total: number; unseen: number } | null {
		const items = this.#items;
		if (items.length === 0) return null;
		const desk = this.#snapshot();
		const index = items.findIndex((i) => this.#isOnScreen(i, desk));
		if (index < 0) return null;
		return { item: items[index], index, total: items.length, unseen: items.filter((i) => !i.seen).length };
	}

	/**
	 * Steps through what the agent left beside the shown thread, in the order it left them:
	 * from the one on screen to the next, or to the first you have not opened.
	 */
	walk(delta: 1 | -1): boolean {
		const items = this.#items;
		if (items.length === 0 || !this.#current()) return false;
		const desk = this.#snapshot();
		const at = items.findIndex((i) => this.#isOnScreen(i, desk));
		let next: number;
		if (at < 0) {
			const fresh = items.findIndex((i) => !i.seen);
			next = fresh >= 0 ? fresh : delta > 0 ? 0 : items.length - 1;
		} else {
			if (items.length === 1) {
				this.#markSeen([items[at].id]);
				return true;
			}
			next = (at + delta + items.length) % items.length;
		}
		const item = items[next];
		if (!this.#openItem(item)) return false;
		this.#markSeen([item.id]);
		return true;
	}

	/**
	 * You brought one of the agent's items on screen yourself: it counts as looked at. One that
	 * was on screen already when the agent put it here does not, since its lines and its note are new.
	 */
	#noteOnScreen(desk: Desk): void {
		const seen: string[] = [];
		const next: Record<string, boolean> = {};
		for (const item of this.#items) {
			const on = this.#isOnScreen(item, desk);
			next[item.id] = on;
			if (!item.seen && on && this.#onScreen[item.id] === false) seen.push(item.id);
		}
		this.#onScreen = next;
		this.#markSeen(seen);
	}

	// ---------- Desk memory ----------

	#snapshot(): Desk {
		return { ...workspaceStore.snapshotDesk(), terminalOpen: this.#host?.terminal.open ?? false };
	}

	#apply(desk: Desk): void {
		workspaceStore.applyDesk(desk);
		if (!isPhone()) this.#host?.terminal.restore(desk.terminalOpen);
	}

	#seenAs(tab: DeskTabRef): { title?: string; agent?: string } {
		const t = workspaceStore.threads.find((x) => x.machine === tab.machine && x.id === tab.threadId);
		return { title: t?.title, agent: t?.agent };
	}

	/** What the machine's threads share, kept current from what is on screen. */
	#noteShared(machine: string, before: Desk | null, now: Desk, at: number): void {
		const had = deskTabs.shared(machine);
		let surface = had?.surface ?? null;
		let since = had?.at ?? 0;
		if (!before || before.dock !== now.dock || !had) {
			if (isSharedSurface(now.dock)) {
				if (surface !== now.dock || !had) since = at;
				surface = now.dock;
			} else if (now.dock === null && before && isSharedSurface(before.dock)) {
				// You closed it: it is down for every thread of the machine.
				surface = null;
				since = at;
			}
		}
		deskTabs.noteShared(machine, {
			surface,
			at: since,
			preview: now.preview,
			previewPicked: now.previewPicked
		});
	}

	// ---------- The daemon's side ----------

	/** A machine that rests is never asked: a question would wake it. */
	#reachable(machine: string): boolean {
		const m = workspaceStore.machines.find((x) => x.slug === machine);
		if (!m) return workspaceStore.machines.length === 0;
		return m.state === 'running' && !m.resting;
	}

	#beat(visible: boolean, gone = false): void {
		this.#lastBeat = Date.now();
		const cur = this.#current();
		const side = workspaceStore.inspectorMode === 'thread' ? workspaceStore.sideThread : null;
		const byMachine: Record<string, string[]> = {};
		for (const t of deskTabs.tabs) {
			if (!unsent(t.threadId)) (byMachine[t.machine] ??= []).push(t.threadId);
		}
		if (cur && !unsent(cur.threadId) && !byMachine[cur.machine]) byMachine[cur.machine] = [cur.threadId];
		for (const machine of Object.keys(byMachine)) {
			if (!this.#reachable(machine)) continue;
			const beat: AttentionBeat = {
				client_id: this.#client,
				kind: isPhone() ? 'phone' : 'desktop',
				visible,
				input_at: new Date(this.#lastInput).toISOString(),
				focused_thread_id:
					cur && cur.machine === machine && !unsent(cur.threadId) && !this.#pageOpen()
						? cur.threadId
						: undefined,
				beside_thread_id: side && side.machine === machine ? side.threadId : undefined,
				open_thread_ids: byMachine[machine],
				gone: gone ? true : undefined
			};
			void this.#host?.api.putAttention(machine, beat).catch(() => {});
		}
	}

	#view(desk: Desk): DeskView {
		const term = workspaceStore.terminals.find((w) => w.id === desk.terminalId);
		return {
			surface: desk.dock ?? '',
			// The folder list is no file; a file is named from its checkout's root.
			files: desk.files
				.map((f, i) => ({
					path: fromRoot(f.path, f.worktree),
					worktree: f.worktree,
					lines: lines(f.startLine, f.endLine),
					shown: desk.dock === 'file' && i === desk.shownFile ? true : undefined
				}))
				.filter((f, i) => {
					const raw = desk.files[i];
					return Boolean(raw.path) && raw.path.replace(/\/+$/, '') !== raw.worktree?.replace(/\/+$/, '');
				}),
			preview:
				desk.preview.kind === 'port' && (desk.dock === 'preview' || desk.previewPicked)
					? { port: desk.preview.port, path: desk.preview.path }
					: null,
			terminal: term
				? { name: term.name || term.command || 'shell', running: Boolean(term.running), open: desk.terminalOpen }
				: null,
			side_thread_id: desk.side?.threadId
		};
	}

	async #syncDesk(ref: DeskTabRef, desk: Desk | null): Promise<void> {
		const api = this.#host?.api;
		if (!api || unsent(ref.threadId) || !this.#reachable(ref.machine)) return;
		const key = deskTabKey(ref.machine, ref.threadId);
		const seen = this.#seenQueue.splice(0);
		try {
			const res = desk
				? await api.putDesk(ref.machine, ref.threadId, {
						...this.#view(desk),
						client_id: this.#client,
						seen_item_ids: seen.length > 0 ? seen : undefined
					})
				: await api.getDesk(ref.machine, ref.threadId);
			if (!res || this.#itemsKey !== key) return;
			// An item you opened while the answer was on its way stays opened.
			const pending = this.#seenQueue;
			this.#items = res.items.map((i) => (pending.includes(i.id) ? { ...i, seen: true } : i));
			const now = this.#snapshot();
			for (const item of this.#items) {
				if (!(item.id in this.#onScreen)) this.#onScreen[item.id] = this.#isOnScreen(item, now);
			}
			deskTabs.noteStaged(ref.machine, ref.threadId, this.#items.filter((i) => !i.seen).length);
			if (this.#benchFor === key) {
				// You asked for this tab by its count: the first unopened item opens.
				this.#benchFor = null;
				if (this.#items.some((i) => !i.seen)) this.walk(1);
			}
		} catch {
			if (seen.length > 0) this.#seenQueue.unshift(...seen);
		}
	}

	/** Starts the session for as long as the Workspace is on screen. Returns its end. */
	bind(host: DeskSessionHost): () => void {
		if (typeof window === 'undefined') return () => {};
		this.#host = host;

		let lastKey: string | null | undefined;
		let lastMachine: string | undefined;
		let lastPage = false;
		let deskTimer: ReturnType<typeof setTimeout> | null = null;
		let beatTimer: ReturnType<typeof setTimeout> | null = null;
		let pulse: ReturnType<typeof setInterval> | null = null;

		// A key, a click, a touch or a scroll: you are here. After a quiet spell the daemon hears
		// of it at once, so an agent that asks does not read a window you left.
		const onInput = () => {
			const now = Date.now();
			const quiet = now - this.#lastInput;
			this.#lastInput = now;
			if (
				quiet >= QUIET_MS &&
				now - this.#lastBeat >= 1000 &&
				document.visibilityState === 'visible'
			) {
				this.#beat(true);
			}
		};
		const startPulse = () => {
			if (pulse) return;
			pulse = setInterval(() => {
				if (document.visibilityState === 'visible') this.#beat(true);
			}, BEAT_MS);
		};
		const onVisibility = () => {
			if (document.visibilityState === 'visible') {
				this.#beat(true);
				startPulse();
			} else {
				// One beat says you left, and then the page is quiet.
				this.#beat(false);
				if (pulse) clearInterval(pulse);
				pulse = null;
				deskTabs.flush();
			}
		};
		// A page that closes says so (the request outlives it), and the daemon forgets it now.
		const onPageHide = (e: PageTransitionEvent) => {
			deskTabs.flush();
			if (!e.persisted) this.#beat(false, true);
		};
		const listen = { capture: true, passive: true } as const;
		window.addEventListener('keydown', onInput, listen);
		window.addEventListener('pointerdown', onInput, listen);
		window.addEventListener('wheel', onInput, listen);
		window.addEventListener('touchmove', onInput, listen);
		document.addEventListener('scroll', onInput, listen);
		document.addEventListener('visibilitychange', onVisibility);
		window.addEventListener('pagehide', onPageHide);
		if (document.visibilityState === 'visible') startPulse();

		const stop = $effect.root(() => {
			// The centre's thread and what stands beside it.
			$effect(() => {
				const machine = workspaceStore.activeMachineSlug;
				const threadId = workspaceStore.draftNewThread ? undefined : workspaceStore.activeThreadId;
				const key = machine && threadId ? deskTabKey(machine, threadId) : null;
				const snap = this.#snapshot();
				const page = this.#pageOpen();
				untrack(() => {
					const now = Date.now();
					// Its tab was closed while a page covered it, and the page is gone: it is on screen
					// again, so it is entered again.
					if (lastPage && !page && machine && threadId && !deskTabs.has(machine, threadId)) {
						lastKey = undefined;
					}
					lastPage = page;
					if (key !== lastKey) {
						const sameMachine = lastMachine === machine;
						lastKey = key;
						if (machine) lastMachine = machine;
						this.#items = [];
						this.#itemsKey = key;
						this.#seenQueue = [];
						this.#onScreen = {};
						if (!machine || !threadId) {
							this.#last = snap;
							return;
						}
						const tab: DeskTab = deskTabs.enter(machine, threadId);
						if (isPhone()) {
							// A narrow window shows one panel: a tab brings none back with it.
							if (!tab.desk) {
								const fresh = planDesk(null, deskTabs.shared(machine), snap, sameMachine).own;
								deskTabs.capture(machine, threadId, { ...fresh, phonePanel: snap.phonePanel }, this.#seenAs(tab));
							}
							this.#last = snap;
							void this.#syncDesk({ machine, threadId }, null);
							return;
						}
						// The first look after a load: what the page restored stands for the machine.
						if (!deskTabs.shared(machine)) this.#noteShared(machine, null, snap, now);
						const plan = planDesk(tab.desk, deskTabs.shared(machine), snap, sameMachine);
						deskTabs.capture(machine, threadId, plan.own, this.#seenAs(tab));
						this.#last = plan.screen;
						// Applying it runs this effect again; that pass sees nothing new.
						if (!sameDesk(plan.screen, snap)) this.#apply(plan.screen);
						void this.#syncDesk({ machine, threadId }, null);
						return;
					}
					const before = this.#last;
					this.#last = snap;
					if (!machine) return;
					if (!isPhone()) this.#noteShared(machine, before, snap, now);
					if (!threadId) return;
					const tab = deskTabs.find(machine, threadId);
					if (!tab) return;
					if (isPhone()) {
						// A narrow window keeps the wide desk and notes the panel.
						const base = tab.desk ?? planDesk(null, deskTabs.shared(machine), snap, true).own;
						const desk: Desk = { ...base, phonePanel: snap.phonePanel ?? base.phonePanel };
						if (!sameDesk(tab.desk, desk)) deskTabs.capture(machine, threadId, desk, this.#seenAs(tab));
						return;
					}
					// What the thread owns follows the screen. A shared surface over it does not
					// replace the surface the thread holds.
					const had = tab.desk;
					const dockMoved = Boolean(before) && before!.dock !== snap.dock;
					const ownDock = isSharedSurface(snap.dock)
						? had && !isSharedSurface(had.dock)
							? had.dock
							: null
						: snap.dock;
					const pickedHere =
						Boolean(before) &&
						snap.previewPicked &&
						snap.preview.kind === 'port' &&
						canonical(before!.preview) !== canonical(snap.preview);
					const desk: Desk = {
						...snap,
						dock: ownDock,
						dockAt: dockMoved && !isSharedSurface(snap.dock) ? now : had?.dockAt,
						previewOwn: pickedHere || had?.previewOwn ? true : undefined,
						phonePanel: snap.phonePanel ?? had?.phonePanel
					};
					if (!sameDesk(had, desk)) deskTabs.capture(machine, threadId, desk, this.#seenAs(tab));
					// A bench you built is yours: the tab stays.
					if (before && !tab.kept && isDeskWork(before, snap)) deskTabs.keep(machine, threadId);
					this.#noteOnScreen(snap);
					if (deskTimer) clearTimeout(deskTimer);
					deskTimer = setTimeout(() => {
						deskTimer = null;
						void this.#syncDesk({ machine, threadId }, snap);
					}, SETTLE_MS);
				});
			});

			// Counts the thread list carries, for tabs that are not shown. The list is read when it
			// says something new: a count from a later event is not undone by an older list.
			const listSaid: Record<string, number> = {};
			$effect(() => {
				const threads = workspaceStore.threads;
				const tabs = deskTabs.tabs;
				untrack(() => {
					for (const tab of tabs) {
						const t = threads.find((x) => x.machine === tab.machine && x.id === tab.threadId);
						if (!t) continue;
						const key = deskTabKey(tab.machine, tab.threadId);
						const said = t.desk_unseen ?? 0;
						if (listSaid[key] === said) continue;
						const first = !(key in listSaid);
						listSaid[key] = said;
						if (first && said === 0) continue;
						if (deskTabs.staged(tab.machine, tab.threadId) !== said) {
							deskTabs.noteStaged(tab.machine, tab.threadId, said);
						}
					}
				});
			});

			// An agent changed a desk: the shown thread's items are read again.
			let lastNonce = deskTabs.stagedNonce;
			$effect(() => {
				const nonce = deskTabs.stagedNonce;
				untrack(() => {
					if (nonce === lastNonce) return;
					lastNonce = nonce;
					const cur = this.#current();
					if (!cur || deskTimer) return;
					if (deskTabs.staged(cur.machine, cur.threadId) === this.#items.filter((i) => !i.seen).length) {
						return;
					}
					void this.#syncDesk(cur, null);
				});
			});

			// Which threads are on screen, when that changes.
			$effect(() => {
				void deskTabs.tabs.length;
				void workspaceStore.activeMachineSlug;
				void workspaceStore.activeThreadId;
				void workspaceStore.draftNewThread;
				void workspaceStore.goalListOpen;
				void workspaceStore.settingsOpen;
				void workspaceStore.inspectorMode;
				void workspaceStore.sideThread;
				untrack(() => {
					if (beatTimer) clearTimeout(beatTimer);
					beatTimer = setTimeout(() => {
						beatTimer = null;
						if (document.visibilityState === 'visible') this.#beat(true);
					}, SETTLE_MS);
				});
			});
		});

		return () => {
			stop();
			if (deskTimer) clearTimeout(deskTimer);
			if (beatTimer) clearTimeout(beatTimer);
			if (pulse) clearInterval(pulse);
			window.removeEventListener('keydown', onInput, { capture: true });
			window.removeEventListener('pointerdown', onInput, { capture: true });
			window.removeEventListener('wheel', onInput, { capture: true });
			window.removeEventListener('touchmove', onInput, { capture: true });
			document.removeEventListener('scroll', onInput, { capture: true });
			document.removeEventListener('visibilitychange', onVisibility);
			window.removeEventListener('pagehide', onPageHide);
			deskTabs.flush();
			this.#host = null;
		};
	}
}

export const deskSession = new DeskSession();
