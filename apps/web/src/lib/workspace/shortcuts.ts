import { allowChoice } from './approvalChoice.svelte';
import { findModelVariantGroup } from './modelVariants';
import { goalWaiting } from './goals';
import { workspaceStore } from './store.svelte';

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
	if (apple) return combo;
	const parts: string[] = [];
	let rest = combo;
	if (rest.includes('⌘')) {
		parts.push('Ctrl');
		rest = rest.replaceAll('⌘', '');
	}
	if (rest.includes('⌥')) {
		parts.push('Alt');
		rest = rest.replaceAll('⌥', '');
	}
	if (rest.includes('⇧')) {
		parts.push('Shift');
		rest = rest.replaceAll('⇧', '');
	}
	if (rest === '↵') {
		parts.push('Enter');
	} else if (rest) {
		parts.push(rest);
	}
	return parts.join('+');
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

export interface ShortcutOptions {
	onEscape?: () => boolean;
}

/**
 * Installs global keyboard shortcuts for the Repose Unified Workspace and
 * returns a cleanup callback.
 */
export function bindWorkspaceShortcuts(opts?: ShortcutOptions): () => void {
	if (typeof window === 'undefined') return () => {};

	let lastEscapeAt = 0;

	const onKeyDown = (e: KeyboardEvent) => {
		if (hasOpenModalDialog(e.target)) return;
		const mod = e.metaKey || e.ctrlKey;
		const key = e.key.toLowerCase();
		const code = e.code;
		const inTerminal = isTerminalTarget(e.target);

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
