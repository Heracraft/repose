import { allowChoice } from './approvalChoice.svelte';
import { findModelVariantGroup } from './modelVariants';
import { deskSession } from './deskSession.svelte';
import { goalWaiting } from './goals';
import {
	formatShortcut,
	isApplePlatform,
	matchesPress,
	parseCombo,
	shortcutKeys,
	type ShortcutId
} from './shortcutCatalog';
import { shortcutPrefs } from './shortcutPrefs.svelte';
import { workspaceStore } from './store.svelte';
import { threadHistory } from './threadHistory.svelte';
import type { WorkspaceScript } from './types';
import { dispatchVoiceShortcut, VOICE_HOLD_THRESHOLD_MS } from './voice';

export { formatShortcut, isApplePlatform, shortcutKeys };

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

function comboMatchesSingleEvent(
	e: KeyboardEvent,
	combos: readonly string[],
	apple = isApplePlatform()
): boolean {
	for (const combo of combos) {
		const presses = parseCombo(combo);
		if (presses.length === 1 && matchesPress(e, presses[0], apple)) return true;
	}
	return false;
}

/**
 * The few chords that a focused terminal leaves to Workspace. All others, Escape
 * too, are the program's. Follows the active keymap for terminal, palette,
 * preview, and machine while never stealing Ctrl+K on macOS from the shell.
 */
export function isWorkspaceChordInTerminal(e: KeyboardEvent, apple = isApplePlatform()): boolean {
	if (e.altKey) {
		// Allow Orca's floating terminal toggle (⌘⌥A) if bound to terminal.
		return comboMatchesSingleEvent(e, shortcutPrefs.combosFor('terminal'), apple);
	}
	const mod = e.metaKey || e.ctrlKey;
	if (!mod) return false;
	if (comboMatchesSingleEvent(e, shortcutPrefs.combosFor('terminal'), apple)) {
		// Leave Ctrl+` to shell only if user didn't bind it; otherwise toggle terminal.
		return true;
	}
	if (comboMatchesSingleEvent(e, shortcutPrefs.combosFor('preview'), apple)) return true;
	if (comboMatchesSingleEvent(e, shortcutPrefs.combosFor('machine'), apple)) return true;
	if (comboMatchesSingleEvent(e, shortcutPrefs.combosFor('palette'), apple)) {
		// On a Mac ⌘K is the palette, and Ctrl+K stays the shell's "cut to the end".
		return e.metaKey || !apple;
	}
	return false;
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

function isComposerTarget(target: EventTarget | null): boolean {
	return target instanceof HTMLElement && target.classList.contains('composer-input');
}

/** The thread's own composer, and no field of a card, a dialog or a rename. */
function isThreadComposer(target: EventTarget | null): boolean {
	return (
		isComposerTarget(target) &&
		!(target as HTMLElement).closest('.approval-card, .mob-card, [role="dialog"]')
	);
}

/**
 * Option typed a letter of the text: "[" is Option+5 on a German Mac and Option+Shift+5 on a
 * French one. A US layout prints no ASCII with Option, so the shortcuts lose nothing there.
 */
function optionTypes(e: KeyboardEvent, apple: boolean): boolean {
	return apple && e.altKey && !e.metaKey && !e.ctrlKey && /^[!-~]$/.test(e.key);
}

/** The digit of Option+1 to Option+9, by the key's place: Option prints another letter on a Mac. */
function tabPlace(e: KeyboardEvent): number | null {
	if (!e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return null;
	const digit = /^Digit([1-9])$/.exec(e.code)?.[1] ?? (!e.code && /^[1-9]$/.test(e.key) ? e.key : null);
	return digit ? Number(digit) : null;
}

function hasInputText(target: EventTarget | null): boolean {
	if (target instanceof HTMLTextAreaElement || target instanceof HTMLInputElement) {
		return target.value.trim().length > 0;
	}
	return false;
}

function isEmptyComposer(target: EventTarget | null): boolean {
	return (
		isComposerTarget(target) &&
		!hasInputText(target) &&
		!(target as HTMLElement).textContent?.trim()
	);
}

function isApprovalInputTarget(target: EventTarget | null): boolean {
	if (!isEditableTarget(target) || !(target instanceof HTMLElement)) return false;
	return Boolean(target.closest('.approval-card, .mob-card'));
}

function isPlainUnmodifiedCombo(combo: string): boolean {
	const presses = parseCombo(combo);
	if (presses.length !== 1) return false;
	const p = presses[0];
	return !p.mod && !p.ctrl && !p.alt && !p.shift && p.key !== 'Esc' && !/^F([1-9]|1[0-2])$/.test(p.key);
}

function isShiftOnlyTextKey(combo: string): boolean {
	const presses = parseCombo(combo);
	if (presses.length !== 1) return false;
	const p = presses[0];
	return !p.mod && !p.ctrl && !p.alt && p.shift && p.key.length === 1;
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
 * returns a cleanup callback. Reads live bindings from `shortcutPrefs`.
 */
export function bindWorkspaceShortcuts(opts?: ShortcutOptions): () => void {
	if (typeof window === 'undefined') return () => {};

	// Tracks the first press of any 2-press sequence (e.g. "Esc Esc" for stop).
	let pendingChord: { key: string; at: number } | null = null;
	const CHORD_WINDOW_MS = 650;
	let voiceChordDownAt = 0;

	const matchAction = (
		e: KeyboardEvent,
		id: ShortcutId,
		apple: boolean,
		allowBareInEditable = false
	): 'single' | 'sequence' | null => {
		const combos = shortcutPrefs.combosFor(id);
		const editable = isEditableTarget(e.target);
		for (const combo of combos) {
			const presses = parseCombo(combo);
			if (presses.length === 1) {
				if (editable && !allowBareInEditable && (isPlainUnmodifiedCombo(combo) || isShiftOnlyTextKey(combo))) {
					continue;
				}
				if (matchesPress(e, presses[0], apple)) return 'single';
			} else if (presses.length === 2) {
				const now = Date.now();
				if (
					pendingChord &&
					now - pendingChord.at < CHORD_WINDOW_MS &&
					pendingChord.key === combo &&
					matchesPress(e, presses[1], apple)
				) {
					pendingChord = null;
					return 'sequence';
				}
			}
		}
		return null;
	};

	const armSequenceIfMatched = (e: KeyboardEvent, id: ShortcutId, apple: boolean): boolean => {
		for (const combo of shortcutPrefs.combosFor(id)) {
			const presses = parseCombo(combo);
			if (presses.length === 2 && matchesPress(e, presses[0], apple)) {
				pendingChord = { key: combo, at: Date.now() };
				return true;
			}
		}
		return false;
	};

	const onKeyUp = (e: KeyboardEvent) => {
		if (voiceChordDownAt === 0) return;
		const key = e.key.toLowerCase();
		if (key === 'd' || e.code === 'KeyD' || key === 'meta' || key === 'control' || key === 'shift' || key === 'alt') {
			const heldMs = Date.now() - voiceChordDownAt;
			voiceChordDownAt = 0;
			if (heldMs >= VOICE_HOLD_THRESHOLD_MS) {
				dispatchVoiceShortcut('release');
			}
		}
	};

	const onKeyDown = (e: KeyboardEvent) => {
		const apple = isApplePlatform();
		const inTerminal = isTerminalTarget(e.target);
		const editable = isEditableTarget(e.target);

		// While the shortcuts key-recorder is capturing a new keybinding, ignore global shortcuts.
		if (
			e.target instanceof Element &&
			e.target.closest('[data-shortcut-recorder="true"]')
		) {
			return;
		}

		// Shortcuts dialog toggle: modifier bindings (e.g. ⌘/) close its own dialog too.
		const help = opts?.help;
		if (help && !inTerminal) {
			const helpCombos = shortcutPrefs.combosFor('shortcuts');
			for (const combo of helpCombos) {
				const presses = parseCombo(combo);
				if (presses.length !== 1) continue;
				const p = presses[0];
				const isModCombo = p.mod || p.ctrl || p.alt;
				if (!matchesPress(e, p, apple)) continue;
				if (isModCombo) {
					if (help.open || !hasOpenModalDialog(e.target)) {
						e.preventDefault();
						if (!e.repeat) help.toggle();
						return;
					}
				} else if (!hasOpenModalDialog(e.target) && !editable) {
					e.preventDefault();
					if (!e.repeat) help.toggle();
					return;
				}
			}
		}

		if (hasOpenModalDialog(e.target)) return;

		// Terminal toggle: works from anywhere, including inside the terminal itself.
		const terminal = opts?.terminal;
		if (terminal && matchAction(e, 'terminal', apple)) {
			e.preventDefault();
			if (!e.repeat) terminal.toggle();
			return;
		}

		// Ctrl+Shift+1 to 9: a saved script, and never in the middle of typing.
		const digit = scriptHotkey(e);
		if (digit && terminal) {
			if (inTerminal || (editable && !isEmptyComposer(e.target))) return;
			const script = terminal.scripts.find((s) => s.hotkey === digit);
			if (!script) return;
			e.preventDefault();
			if (!e.repeat) void terminal.runScript(script);
			return;
		}

		// Close overlay & Stop running turn (handles Esc and Esc Esc cleanly).
		if (!e.defaultPrevented && matchAction(e, 'close', apple, true)) {
			if (dispatchVoiceShortcut('cancel')) {
				e.preventDefault();
				pendingChord = null;
				return;
			}
			if (opts?.onEscape?.()) {
				e.preventDefault();
				pendingChord = null;
				return;
			}
			if (inTerminal && !workspaceStore.paletteOpen && !workspaceStore.projectSwitcherOpen) {
				return;
			}
			if (workspaceStore.closeTopOverlay()) {
				e.preventDefault();
				pendingChord = null;
				return;
			}
			// No overlay was open: check stop running turn (single-press or 2nd press of Esc Esc).
			if (!inTerminal && workspaceStore.activeThread?.status === 'working') {
				if (matchAction(e, 'stop', apple, true)) {
					e.preventDefault();
					void workspaceStore.cancelTurn();
					return;
				}
				if (armSequenceIfMatched(e, 'stop', apple)) {
					return;
				}
			}
			return;
		}

		// Explicit stop binding when customized away from Esc (e.g. ⌘. or ⌃C).
		if (
			!inTerminal &&
			!e.defaultPrevented &&
			workspaceStore.activeThread?.status === 'working'
		) {
			if (matchAction(e, 'stop', apple)) {
				e.preventDefault();
				void workspaceStore.cancelTurn();
				return;
			}
			if (armSequenceIfMatched(e, 'stop', apple)) {
				return;
			}
		}

		// Recall latest queued follow-up (in empty composer with queued messages).
		if (
			!inTerminal &&
			!e.defaultPrevented &&
			isComposerTarget(e.target) &&
			!hasInputText(e.target) &&
			workspaceStore.composerAttachments.length === 0 &&
			(workspaceStore.activeThread?.queue.length ?? 0) > 0 &&
			matchAction(e, 'recall', apple, true)
		) {
			e.preventDefault();
			void workspaceStore.recallLatestQueued();
			return;
		}

		// Workspace settings (⌘,).
		if (matchAction(e, 'open-settings', apple)) {
			e.preventDefault();
			if (workspaceStore.settingsOpen) {
				workspaceStore.closeSettings?.();
			} else {
				workspaceStore.openSettings?.('shortcuts');
			}
			return;
		}

		// Command palette (allowed in terminal when OS-safe).
		if (matchAction(e, 'palette', apple)) {
			if (inTerminal && !isWorkspaceChordInTerminal(e, apple)) return;
			e.preventDefault();
			workspaceStore.paletteOpen = !workspaceStore.paletteOpen;
			return;
		}

		// Preview Inspector (allowed in terminal).
		if (matchAction(e, 'preview', apple)) {
			e.preventDefault();
			workspaceStore.toggleInspector('preview');
			return;
		}

		// Machine Inspector (allowed in terminal).
		if (matchAction(e, 'machine', apple)) {
			e.preventDefault();
			workspaceStore.toggleInspector('machine');
			return;
		}

		// Let terminal receive all remaining keys (Ctrl+C, Ctrl+D, Ctrl+O, Ctrl+S, etc.).
		if (inTerminal) return;

		// Cycle access mode (Shift+Tab only in composer/body so focus tabbing in forms stays intact;
		// modifier chords like ⌘⇧A work globally).
		const cycleCombos = shortcutPrefs.combosFor('cycle-mode');
		for (const combo of cycleCombos) {
			const presses = parseCombo(combo);
			if (presses.length !== 1) continue;
			const p = presses[0];
			if (!matchesPress(e, p, apple)) continue;
			const isTabOnly = !p.mod && !p.ctrl && !p.alt && p.key === 'Tab';
			if (isTabOnly) {
				const atBody = e.target === document.body || e.target === document.documentElement;
				if (!isComposerTarget(e.target) && !atBody) continue;
				if (e.defaultPrevented) continue;
			}
			e.preventDefault();
			void workspaceStore.cycleAccessMode?.();
			return;
		}

		// Send first queued message now (⌘⇧↵).
		if (
			!e.defaultPrevented &&
			(workspaceStore.activeThread?.queue.length ?? 0) > 0 &&
			matchAction(e, 'steer-queued', apple, true)
		) {
			e.preventDefault();
			void workspaceStore.steerFirstQueued?.();
			return;
		}

		// Switch agent / model picker (⌘⇧M).
		if (matchAction(e, 'model-picker', apple)) {
			e.preventDefault();
			workspaceStore.openModelPicker?.();
			return;
		}

		// Voice dictation (tap to toggle, hold >=300ms for push-to-talk; default ⌥⇧D).
		if (matchAction(e, 'dictate', apple)) {
			e.preventDefault();
			if (!e.repeat) {
				voiceChordDownAt = Date.now();
				dispatchVoiceShortcut('press');
			}
			return;
		}

		// Cycle reasoning effort (⌘⇧E).
		if (matchAction(e, 'effort', apple)) {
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

		// Side question /btw (⌘;).
		if (matchAction(e, 'aside', apple)) {
			e.preventDefault();
			workspaceStore.armAsideDraft?.();
			return;
		}

		// Stash or restore draft (⌃S / ⌘S).
		if (matchAction(e, 'stash-draft', apple)) {
			e.preventDefault();
			workspaceStore.stashOrPopDraft?.();
			return;
		}

		// Toggle expanded thinking (⌃O).
		if (matchAction(e, 'toggle-thinking', apple)) {
			e.preventDefault();
			workspaceStore.toggleAlwaysExpandThinking?.();
			return;
		}

		// Focus composer (⇧Esc).
		if (matchAction(e, 'focus-composer', apple, true)) {
			e.preventDefault();
			workspaceStore.focusComposer?.();
			return;
		}

		// Pending approval Allow / Deny (⌥Y / ⌥N).
		if (!isApprovalInputTarget(e.target) && (!editable || !hasInputText(e.target))) {
			const wantsAllow = matchAction(e, 'allow', apple);
			const wantsDeny = !wantsAllow && matchAction(e, 'deny', apple);
			if (wantsAllow || wantsDeny) {
				const pending = workspaceStore.activeGoal
					? goalWaiting(
							workspaceStore.activeGoal,
							workspaceStore.threads,
							workspaceStore.allPendingApprovals
						).approvals[0]
					: workspaceStore.activePendingApprovals[0];
				if (
					pending &&
					pending.kind !== 'question' &&
					pending.kind !== 'secret' &&
					pending.kind !== 'questionnaire'
				) {
					e.preventDefault();
					// A held key decides one request and no more: each decision takes its own press.
					if (e.repeat) return;
					if (wantsAllow) {
						const choice = allowChoice(pending);
						void workspaceStore.decideApproval(
							pending.machine,
							pending.id,
							choice.decision,
							choice.durationS,
							pending.scope
						);
					} else {
						void workspaceStore.decideApproval(pending.machine, pending.id, 'deny');
					}
					return;
				}
			}
		}

		// Find match stepping (while find bar is open).
		if (workspaceStore.findInThreadOpen) {
			if (matchAction(e, 'match-prev', apple, true)) {
				e.preventDefault();
				workspaceStore.stepFindInThread(-1);
				return;
			}
			if (matchAction(e, 'match-next', apple, true)) {
				e.preventDefault();
				workspaceStore.stepFindInThread(1);
				return;
			}
		}

		// Search all threads (⌘⇧F).
		if (
			!workspaceStore.paletteOpen &&
			!workspaceStore.newMachineModalOpen &&
			matchAction(e, 'search-all', apple)
		) {
			e.preventDefault();
			workspaceStore.openGlobalSearch();
			return;
		}

		// Find in active thread (⌘F).
		if (
			!workspaceStore.draftNewThread &&
			workspaceStore.activeThread &&
			!workspaceStore.paletteOpen &&
			!workspaceStore.newMachineModalOpen &&
			matchAction(e, 'find', apple)
		) {
			e.preventDefault();
			workspaceStore.openFindInThread({ mode: 'thread' });
			return;
		}

		// Toggle Diff inspector (⌘⇧D / ⌘D / ⌘⇧G).
		if (matchAction(e, 'diff', apple)) {
			e.preventDefault();
			workspaceStore.toggleInspector('diff');
			return;
		}

		// Browse files (⌘P).
		if (matchAction(e, 'files', apple)) {
			e.preventDefault();
			workspaceStore.openFile?.('', { pin: true });
			return;
		}

		// Expand / restore inspector (⌘⌥E).
		if (matchAction(e, 'inspector-expand', apple)) {
			e.preventDefault();
			workspaceStore.toggleInspectorFullWidth?.();
			return;
		}

		// New thread (⌥⇧N / ⌘⇧O / ⌘⇧N).
		if (matchAction(e, 'new-thread', apple)) {
			e.preventDefault();
			workspaceStore.startDraftThread();
			return;
		}

		// Mark thread done / reopen (⌘⇧S).
		if (matchAction(e, 'settle-thread', apple)) {
			e.preventDefault();
			void workspaceStore.toggleSettleActiveThread?.();
			return;
		}

		// Pin / unpin thread (⌘⇧P).
		if (matchAction(e, 'pin-thread', apple)) {
			e.preventDefault();
			void workspaceStore.togglePinActiveThread?.();
			return;
		}

		// Adjacent thread stepping (⌘⇧[ / ⌘⇧] or ⌘⇧↑ / ⌘⇧↓).
		if (matchAction(e, 'thread-prev', apple)) {
			e.preventDefault();
			workspaceStore.stepAdjacentThread?.(-1);
			return;
		}
		if (matchAction(e, 'thread-next', apple)) {
			e.preventDefault();
			workspaceStore.stepAdjacentThread?.(1);
			return;
		}

		if (editable && optionTypes(e, apple)) return;

		// Desk tabs. A browser keeps mod+W, mod+1 to 9 and Ctrl+Tab, so the defaults are Option combos.
		if (matchAction(e, 'tab-prev', apple)) {
			e.preventDefault();
			deskSession.step(-1);
			return;
		}
		if (matchAction(e, 'tab-next', apple)) {
			e.preventDefault();
			deskSession.step(1);
			return;
		}
		if (matchAction(e, 'tab-close', apple)) {
			e.preventDefault();
			if (!e.repeat) deskSession.close();
			return;
		}
		if (matchAction(e, 'tab-reopen', apple)) {
			e.preventDefault();
			if (!e.repeat) deskSession.reopen();
			return;
		}
		// What the shown thread's agent put beside it, one step at a time.
		if (matchAction(e, 'desk-prev', apple)) {
			e.preventDefault();
			if (!e.repeat) deskSession.walk(-1);
			return;
		}
		if (matchAction(e, 'desk-next', apple)) {
			e.preventDefault();
			if (!e.repeat) deskSession.walk(1);
			return;
		}
		// Rename works from the composer too. Any other field keeps its keys, and a row of the rail
		// that has the focus renames itself.
		if (
			!e.defaultPrevented &&
			(!editable || isThreadComposer(e.target)) &&
			matchAction(e, 'rename-thread', apple)
		) {
			if (deskSession.requestRename()) e.preventDefault();
			return;
		}
		// Option+1 to 9: the tab at that place, nine the last one. A key you bound yourself wins.
		const place = tabPlace(e);
		if (place && shortcutPrefs.findByCombo(`⌥${place}`, apple).length === 0) {
			e.preventDefault();
			if (!e.repeat) deskSession.jump(place);
			return;
		}

		// Needs You cycling. The composer lets it through, draft or not: a waiting agent interrupts
		// you while you type, and the draft stays with its thread. Any other field keeps the keys.
		if ((!editable || isThreadComposer(e.target)) && !e.defaultPrevented) {
			if (matchAction(e, 'needs-next', apple)) {
				e.preventDefault();
				jumpNeedsYou(1);
				return;
			}
			if (matchAction(e, 'needs-prev', apple)) {
				e.preventDefault();
				jumpNeedsYou(-1);
				return;
			}
		}
		if (!editable && !e.defaultPrevented) {
			if (matchAction(e, 'thread-back', apple)) {
				if (stepThreadHistory(-1)) e.preventDefault();
				return;
			}
			if (matchAction(e, 'thread-forward', apple)) {
				if (stepThreadHistory(1)) e.preventDefault();
				return;
			}
		}

		// Back/Forward when bound to a mod chord (e.g. T3 Code's ⌘[ / ⌘] or Orca's ⌘⌥← / ⌘⌥→) works even while composer is focused.
		if (editable && !e.defaultPrevented) {
			const hasModChord = (id: ShortcutId) =>
				shortcutPrefs
					.combosFor(id)
					.some((c) => {
						const p = parseCombo(c);
						return p.length === 1 && (p[0].mod || p[0].ctrl) && matchesPress(e, p[0], apple);
					});
			if (hasModChord('thread-back')) {
				if (stepThreadHistory(-1)) e.preventDefault();
				return;
			}
			if (hasModChord('thread-forward')) {
				if (stepThreadHistory(1)) e.preventDefault();
				return;
			}
		}

		// Text zoom (⌘⇧+ / ⌘⇧- / ⌘⇧0).
		if (matchAction(e, 'text-larger', apple)) {
			e.preventDefault();
			workspaceStore.adjustChatFontSize(1);
			return;
		}
		if (matchAction(e, 'text-smaller', apple)) {
			e.preventDefault();
			workspaceStore.adjustChatFontSize(-1);
			return;
		}
		if (matchAction(e, 'text-reset', apple)) {
			e.preventDefault();
			workspaceStore.resetChatFontSize();
			return;
		}

		// Sidebar toggle (⌘\ / [ / ⌘B).
		if (matchAction(e, 'sidebar', apple)) {
			e.preventDefault();
			e.stopPropagation();
			workspaceStore.railOpen = !workspaceStore.railOpen;
			return;
		}
		// Keep legacy mod+B fallback when sidebar is still on default ⌘\ and nothing else claims ⌘B.
		if (
			(e.metaKey || e.ctrlKey) &&
			!e.altKey &&
			!e.shiftKey &&
			e.key.toLowerCase() === 'b' &&
			shortcutPrefs.combosFor('sidebar').includes('⌘\\')
		) {
			const claimedElsewhere = shortcutPrefs.entries.some(
				(entry) => entry.id !== 'sidebar' && entry.combos.includes('⌘B')
			);
			if (!claimedElsewhere) {
				e.preventDefault();
				e.stopPropagation();
				workspaceStore.railOpen = !workspaceStore.railOpen;
			}
		}
	};

	window.addEventListener('keydown', onKeyDown);
	window.addEventListener('keyup', onKeyUp);
	return () => {
		window.removeEventListener('keydown', onKeyDown);
		window.removeEventListener('keyup', onKeyUp);
	};
}
