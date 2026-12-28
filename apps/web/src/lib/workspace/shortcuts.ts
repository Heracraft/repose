import { allowChoice } from './approvalChoice.svelte';
import { findModelVariantGroup } from './modelVariants';
import { goalWaiting } from './goals';
import { workspaceStore } from './store.svelte';
import { threadHistory } from './threadHistory.svelte';
import type { WorkspaceScript } from './types';

/**
 * Returns true when running on macOS/iOS so keyboard hints use Apple glyphs
 * (⌘, ⌥, ⇧, ↵) on Apple platforms and standard labels (Ctrl, Alt, Shift, Enter)
 * on Linux and Windows.
 */
export function isApplePlatform(): boolean {
	if (typeof navigator === 'undefined') return false;
	const uaDataPlatform = (navigator as Navigator & { userAgentData?: { platform?: string } })
		.userAgentData?.platform;
	const platform = (uaDataPlatform || navigator.platform || navigator.userAgent || '').toLowerCase();
	return /mac|iphone|ipad|ipod/.test(platform);
}

/**
 * Formats a canonical Apple-style shortcut string (e.g. "⌘⇧B", "⌥⇧N", "⌘↵", "⌘\\")
 * for the active OS platform.
 */
export function formatShortcut(combo: string, apple = isApplePlatform()): string {
	return apple ? combo : shortcutKeys(combo, false).join('+');
}

/** The keys of a combo, one cap each: "⌘⇧B" is Ctrl, Shift and B, or ⌘, ⇧ and B. */
export function shortcutKeys(combo: string, apple = isApplePlatform()): string[] {
	const rest = combo.replace(/[⌃⌘⌥⇧]/g, '');
	const keys = ['⌃', '⌘', '⌥', '⇧'].filter((mod) => combo.includes(mod));
	const names: Record<string, string> = { '⌃': 'Ctrl', '⌘': 'Ctrl', '⌥': 'Alt', '⇧': 'Shift' };
	const label = rest === '↵' && !apple ? 'Enter' : rest;
	return [...keys.map((k) => (apple ? k : names[k])), ...(label ? [label] : [])];
}

/**
 * Restores keyboard focus after dismissing an overlay. Falls back to the
 * thread composer when the saved trigger element is missing or unfocusable,
 * so focus never drops to body.hk.
 */
export function restoreOverlayFocus(previous: HTMLElement | null | undefined): void {
	if (typeof document === 'undefined') return;
	const tryFocus = (el: HTMLElement | null | undefined): boolean => {
		if (!el || !el.isConnected) return false;
		if (el === document.body || el === document.documentElement) return false;
		if ('disabled' in el && (el as HTMLButtonElement).disabled) return false;
		const prevTabIndex = el.tabIndex;
		if (prevTabIndex < 0 && !el.hasAttribute('tabindex')) return false;
		el.focus({ preventScroll: true });
		return document.activeElement === el;
	};
	if (tryFocus(previous)) return;
	const composer = document.querySelector<HTMLElement>('.composer-input');
	if (composer && !composer.hasAttribute('disabled')) {
		composer.focus({ preventScroll: true });
	}
}

function isTerminalTarget(target: EventTarget | null): boolean {
	if (!(target instanceof HTMLElement)) return false;
	return Boolean(target.closest('.xterm, .ws-xterm-host'));
}

/**
 * The digit of a saved script's shortcut. It is Ctrl on every platform: macOS keeps
 * ⌘⇧3 to ⌘⇧5 for screenshots.
 */
export function scriptHotkey(e: KeyboardEvent): string | null {
	if (!e.ctrlKey || !e.shiftKey || e.altKey || e.metaKey) return null;
	return /^Digit([1-9])$/.exec(e.code)?.[1] ?? null;
}

/** The label of a script's shortcut. */
export function formatScriptHotkey(digit: string, apple = isApplePlatform()): string {
	return apple ? `⌃⇧${digit}` : `Ctrl+Shift+${digit}`;
}

/**
 * The few chords that a focused terminal leaves to Workspace. All others, Escape
 * too, are the program's.
 */
export function isWorkspaceChordInTerminal(e: KeyboardEvent, apple = isApplePlatform()): boolean {
	if (e.altKey) return false;
	const mod = e.metaKey || e.ctrlKey;
	const key = e.key.toLowerCase();
	if (!mod) return false;
	if (e.shiftKey) return key === 'b' || key === 'i';
	if (key === 'j') return true;
	// On a Mac ⌘K is the palette, and Ctrl+K stays the shell's "cut to the end".
	return key === 'k' && (e.metaKey || !apple);
}

function hasOpenModalDialog(target: EventTarget | null): boolean {
	if (target instanceof Element && target.closest('dialog[open]')) return true;
	if (typeof document !== 'undefined' && document.querySelector('dialog[open]')) return true;
	return false;
}

function isEditableTarget(target: EventTarget | null): boolean {
	if (!(target instanceof HTMLElement)) return false;
	if (target.isContentEditable) return true;
	const tag = target.tagName;
	return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
}

function isEmptyComposer(target: EventTarget | null): boolean {
	return (
		target instanceof HTMLElement &&
		target.classList.contains('composer-input') &&
		!hasInputText(target) &&
		!target.textContent?.trim()
	);
}

function isApprovalInputTarget(target: EventTarget | null): boolean {
	if (!isEditableTarget(target) || !(target instanceof HTMLElement)) return false;
	return Boolean(target.closest('.approval-card, .mob-card'));
}

function hasInputText(target: EventTarget | null): boolean {
	if (target instanceof HTMLTextAreaElement || target instanceof HTMLInputElement) {
		return target.value.trim().length > 0;
	}
	return false;
}

function jumpNeedsYou(direction: 1 | -1): void {
	const needs = workspaceStore.threads.filter((t) => !t.settled && t.bucket === 'needs_you');
	if (needs.length === 0) return;
	const currentIdx = needs.findIndex((t) => t.id === workspaceStore.activeThreadId);
	let nextIdx: number;
	if (currentIdx === -1) {
		nextIdx = direction > 0 ? 0 : needs.length - 1;
	} else {
		nextIdx = (currentIdx + direction + needs.length) % needs.length;
	}
	const target = needs[nextIdx];
	if (target) {
		void workspaceStore.selectThread(target.machine, target.id);
	}
}

/**
 * Back (-1) or Forward (1) through the threads the centre showed. A deleted
 * thread is skipped. Returns false at either end of the history.
 */
export function stepThreadHistory(delta: 1 | -1): boolean {
	const target = threadHistory.step(delta, (ref) =>
		workspaceStore.threads.some((t) => t.machine === ref.machine && t.id === ref.threadId)
	);
	if (!target) return false;
	void workspaceStore.selectThread(target.machine, target.threadId);
	return true;
}

export interface ShortcutOptions {
	onEscape?: () => boolean;
	/** The Terminal panel (terminalPanel.svelte.ts). */
	terminal?: {
		readonly scripts: readonly WorkspaceScript[];
		toggle(): void;
		runScript(script: WorkspaceScript): Promise<void>;
	};
	/** The list of shortcuts (shortcutsDialog.svelte.ts). */
	help?: { readonly open: boolean; toggle(): void };
}

/**
 * Installs global keyboard shortcuts for the Repose Unified Workspace and
 * returns a cleanup callback.
 */
export function bindWorkspaceShortcuts(opts?: ShortcutOptions): () => void {
	if (typeof window === 'undefined') return () => {};

	let lastEscapeAt = 0;

	const onKeyDown = (e: KeyboardEvent) => {
		const mod = e.metaKey || e.ctrlKey;
		const key = e.key.toLowerCase();
		const code = e.code;
		const inTerminal = isTerminalTarget(e.target);

		// mod+/, or ? when nobody types: the list of shortcuts. mod+/ closes it again,
		// which is the one chord that works while a dialog, this one, is open.
		const help = opts?.help;
		// Some layouts have "-" on that key, and mod+- is the browser's zoom.
		const slash =
			mod && !e.altKey && !e.shiftKey && (e.key === '/' || (code === 'Slash' && e.key !== '-'));
		if (help && slash && !inTerminal && (help.open || !hasOpenModalDialog(e.target))) {
			e.preventDefault();
			if (!e.repeat) help.toggle();
			return;
		}

		if (hasOpenModalDialog(e.target)) return;

		if (help && e.key === '?' && !mod && !e.altKey) {
			if (inTerminal || isEditableTarget(e.target)) return;
			e.preventDefault();
			if (!e.repeat) help.toggle();
			return;
		}

		// mod+J: the terminal, from anywhere, the terminal itself included.
		const terminal = opts?.terminal;
		if (terminal && mod && key === 'j' && !e.altKey && !e.shiftKey) {
			e.preventDefault();
			if (!e.repeat) terminal.toggle();
			return;
		}

		// Ctrl+Shift+1 to 9: a saved script, and never in the middle of typing. An empty
		// composer has the focus whenever a thread opens, so it counts as not typing.
		const digit = scriptHotkey(e);
		if (digit && terminal) {
			if (inTerminal || (isEditableTarget(e.target) && !isEmptyComposer(e.target))) return;
			const script = terminal.scripts.find((s) => s.hotkey === digit);
			if (!script) return;
			e.preventDefault();
			if (!e.repeat) void terminal.runScript(script);
			return;
		}

		// Escape: let local popovers handle first, then close topmost workspace overlay
		// (restoring split view from full-width before closing inspector), or double-Esc
		// to stop streaming. Never steal Escape from an active focused terminal PTY.
		if (e.key === 'Escape') {
			if (e.defaultPrevented) return;
			if (opts?.onEscape?.()) {
				e.preventDefault();
				return;
			}
			if (inTerminal && !workspaceStore.paletteOpen && !workspaceStore.projectSwitcherOpen) {
				return;
			}
			if (workspaceStore.closeTopOverlay()) {
				e.preventDefault();
				return;
			}
			if (!inTerminal && workspaceStore.activeThread?.status === 'working') {
				const now = Date.now();
				if (now - lastEscapeAt < 650) {
					e.preventDefault();
					lastEscapeAt = 0;
					void workspaceStore.cancelTurn();
				} else {
					lastEscapeAt = now;
				}
			}
			return;
		}

		// Alt+ArrowDown / Alt+ArrowUp: cycle through Needs You threads.
		// When .composer-input is focused, empty, and has queued follow-ups, ComposerBar handles
		// Alt+ArrowUp to recall the latest queued follow-up and marks defaultPrevented.
		if (e.altKey && !mod && !e.shiftKey && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
			if (inTerminal || e.defaultPrevented) return;
			if (
				e.key === 'ArrowUp' &&
				e.target instanceof HTMLElement &&
				e.target.classList.contains('composer-input') &&
				!hasInputText(e.target) &&
				workspaceStore.composerAttachments.length === 0 &&
				(workspaceStore.activeThread?.queue.length ?? 0) > 0
			) {
				e.preventDefault();
				void workspaceStore.recallLatestQueued();
				return;
			}
			if (isEditableTarget(e.target)) return;
			e.preventDefault();
			jumpNeedsYou(e.key === 'ArrowDown' ? 1 : -1);
			return;
		}

		// Alt+ArrowLeft / Alt+ArrowRight: back and forward through the threads you had open.
		if (e.altKey && !mod && !e.shiftKey && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
			if (inTerminal || e.defaultPrevented || isEditableTarget(e.target)) return;
			if (stepThreadHistory(e.key === 'ArrowLeft' ? -1 : 1)) e.preventDefault();
			return;
		}

		// Alt+Shift+N: New draft task in active machine (no collision with browser Cmd+N).
		if (e.altKey && e.shiftKey && !mod && (code === 'KeyN' || key === 'n')) {
			if (inTerminal) return;
			e.preventDefault();
			workspaceStore.startDraftThread();
			return;
		}

		// Alt+Y / Alt+N: Approve or Deny focused pending approval when one is active
		// on the current thread and no input is holding text. Never fires for free-text/choice
		// questions or secret prompts, and never steals keystrokes from an approval/question input.
		if (
			e.altKey &&
			!mod &&
			!e.shiftKey &&
			(code === 'KeyY' || key === 'y' || code === 'KeyN' || key === 'n')
		) {
			if (inTerminal || isApprovalInputTarget(e.target)) return;
			const pending = workspaceStore.activeGoal
				? goalWaiting(
						workspaceStore.activeGoal,
						workspaceStore.threads,
						workspaceStore.allPendingApprovals
					).approvals[0]
				: workspaceStore.activePendingApprovals[0];
			if (
				!pending ||
				pending.kind === 'question' ||
				pending.kind === 'secret' ||
				pending.kind === 'questionnaire'
			) {
				return;
			}
			const editable = isEditableTarget(e.target);
			if (!editable || !hasInputText(e.target)) {
				if (code === 'KeyY' || key === 'y') {
					e.preventDefault();
					const choice = allowChoice(pending);
					void workspaceStore.decideApproval(
						pending.machine,
						pending.id,
						choice.decision,
						choice.durationS,
						pending.scope
					);
					return;
				}
				if (code === 'KeyN' || key === 'n') {
					e.preventDefault();
					void workspaceStore.decideApproval(pending.machine, pending.id, 'deny');
					return;
				}
			}
		}

		// F3 / Shift+F3: Step next/previous find match while find bar is open.
		if (e.key === 'F3' && !mod && !e.altKey && workspaceStore.findInThreadOpen) {
			e.preventDefault();
			workspaceStore.stepFindInThread(e.shiftKey ? -1 : 1);
			return;
		}

		// '[': Toggle Left Rail when not typing in an input or terminal (browser-safe, no Firefox/Zen Cmd+B conflict).
		if (!mod && !e.altKey && !e.shiftKey && e.key === '[' && !inTerminal && !isEditableTarget(e.target)) {
			e.preventDefault();
			workspaceStore.railOpen = !workspaceStore.railOpen;
			return;
		}

		if (!mod || e.altKey) return;

		// mod+Shift+E: Cycle reasoning effort when active model supports effort levels.
		if ((code === 'KeyE' || key === 'e') && e.shiftKey) {
			if (inTerminal) return;
			const agentKind =
				!workspaceStore.draftNewThread && workspaceStore.activeThread
					? workspaceStore.activeThread.agent
					: workspaceStore.draftAgent;
			const modelId =
				!workspaceStore.draftNewThread && workspaceStore.activeThread
					? workspaceStore.activeThread.model
					: workspaceStore.draftModel;
			const agentOpt = workspaceStore.agents.find((a) => a.kind === agentKind);
			const variantHit = findModelVariantGroup(agentOpt, modelId);
			const levels = variantHit?.group.variants
				? variantHit.group.effortLevels
				: workspaceStore.currentModelOption?.effort_levels;
			if ((levels?.length ?? 0) > 1) {
				e.preventDefault();
				void workspaceStore.cycleEffort();
			}
			return;
		}

		// mod+K: Command Palette.
		if (key === 'k' && !e.shiftKey) {
			if (inTerminal && !isWorkspaceChordInTerminal(e)) return;
			e.preventDefault();
			workspaceStore.paletteOpen = !workspaceStore.paletteOpen;
			return;
		}

		// mod+Shift+F: Search across all threads.
		if (
			key === 'f' &&
			e.shiftKey &&
			!workspaceStore.paletteOpen &&
			!workspaceStore.newMachineModalOpen
		) {
			if (inTerminal) return;
			e.preventDefault();
			workspaceStore.openGlobalSearch();
			return;
		}

		// mod+F: Find in active thread when a conversation is open.
		if (
			key === 'f' &&
			!e.shiftKey &&
			!workspaceStore.draftNewThread &&
			workspaceStore.activeThread &&
			!workspaceStore.paletteOpen &&
			!workspaceStore.newMachineModalOpen
		) {
			e.preventDefault();
			workspaceStore.openFindInThread({ mode: 'thread' });
			return;
		}

		// mod+G / mod+Shift+G: Step next/previous match while find bar is open.
		if (key === 'g' && workspaceStore.findInThreadOpen && !inTerminal) {
			e.preventDefault();
			workspaceStore.stepFindInThread(e.shiftKey ? -1 : 1);
			return;
		}

		// mod+Shift+B: Toggle Preview Inspector.
		if (key === 'b' && e.shiftKey) {
			e.preventDefault();
			workspaceStore.toggleInspector('preview');
			return;
		}

		// mod+Shift+I: Toggle Machine Inspector.
		if (key === 'i' && e.shiftKey) {
			e.preventDefault();
			workspaceStore.toggleInspector('machine');
			return;
		}

		// Let terminal receive standard control sequences (Ctrl+D, Ctrl+N, Ctrl+B, Ctrl+Y).
		if (inTerminal) return;

		// mod+Shift+= / - / 0: Resize conversation text independently of browser zoom.
		if (e.shiftKey && (code === 'Equal' || key === '+')) {
			e.preventDefault();
			workspaceStore.adjustChatFontSize(1);
			return;
		}
		if (e.shiftKey && (code === 'Minus' || key === '_' || key === '-')) {
			e.preventDefault();
			workspaceStore.adjustChatFontSize(-1);
			return;
		}
		if (e.shiftKey && (code === 'Digit0' || key === ')')) {
			e.preventDefault();
			workspaceStore.resetChatFontSize();
			return;
		}

		// mod+\ (primary, browser-safe) or mod+B: Toggle Left Rail.
		if ((code === 'Backslash' || key === '\\' || key === 'b') && !e.shiftKey) {
			e.preventDefault();
			e.stopPropagation();
			workspaceStore.railOpen = !workspaceStore.railOpen;
		}
	};

	window.addEventListener('keydown', onKeyDown);
	return () => {
		window.removeEventListener('keydown', onKeyDown);
	};
}
