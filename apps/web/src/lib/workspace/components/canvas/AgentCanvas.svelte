<script lang="ts">
	import { tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import * as api from '$lib/workspace/api';
	import { formatApprovalScopeInline } from '$lib/workspace/approvalFormat';
	import { computeInlineEditDiff } from '$lib/workspace/diff';
	import {
		canonicalizeEditedFileKey,
		disambiguateFileLabels,
		formatFileAnchor
	} from '$lib/workspace/fs';
	import { isMachineTransitional, transitionalBannerText } from '$lib/workspace/machineState';
	import {
		handleMarkdownClick,
		renderMarkdown,
		renderUserPromptHtml,
		type MarkdownFileClick
	} from '$lib/workspace/markdown';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { formatModelName, workspaceStore } from '$lib/workspace/store.svelte';
	import { splitStableMarkdownBlocks } from '$lib/workspace/streamingMarkdown';
	import type {
		AttachmentRef,
		QueuedMessage,
		ThreadCheckpointsResponse,
		ToolStep,
		Turn
	} from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import ApprovalCard from './ApprovalCard.svelte';
	import AsideCard from './AsideCard.svelte';
	import AttachmentLightbox from './AttachmentLightbox.svelte';
	import ComposerBar from './ComposerBar.svelte';
	import RewindDialog from './RewindDialog.svelte';
	import SubagentActivityStrip from './SubagentActivityStrip.svelte';
	import TriggerOriginCard from './TriggerOriginCard.svelte';
	import WorkLogFold from './WorkLogFold.svelte';

	const STARTER_CARDS = [
		{
			label: 'Summarize recent work',
			prompt: 'Summarize the latest commits and current state of this repository.'
		},
		{
			label: 'Check running app',
			prompt: 'Check running apps and open ports, and verify everything is healthy.'
		},
		{
			label: 'Run tests & fix issues',
			prompt: 'Run the test suite and inspect any failures.'
		}
	] as const;

	let scrollEl = $state<HTMLDivElement | null>(null);
	let pinnedToBottom = $state(true);
	let showJump = $state(false);
	let isScrolledFromTop = $state(false);
	let showStickyTrigger = $state(false);
	let originExpanded = $state(false);
	let syncingScroll = false;

	let expandedPrompts = $state<Record<string, boolean>>({});
	let copiedTurnId = $state<string | null>(null);
	let infoTurnId = $state<string | null>(null);

	let waking = $state(false);
	let forkingTurnId = $state<string | null>(null);
	let dockedBusy = $state<'grant' | 'deny' | null>(null);
	let visibleInlineApprovals = $state<Record<string, boolean>>({});
	let approvingPlan = $state(false);

	// Inline prompt edit & rerun state
	let editingTurnId = $state<string | null>(null);
	let editText = $state('');
	let editAttachments = $state<AttachmentRef[]>([]);
	let editBusy = $state(false);
	let editTextareaEl = $state<HTMLTextAreaElement | null>(null);

	// 1-click Rewind confirmation state
	let rewindTarget = $state<{ turn: Turn; turnIdx: number } | null>(null);
	let rewindCheckpoints = $state<ThreadCheckpointsResponse | null>(null);
	let rewindLoadingCp = $state(false);
	let rewindReqSeq = 0;

	async function openRewindDialog(turn: Turn, turnIdx: number): Promise<void> {
		if (!thread || thread.status === 'working' || workspaceStore.rewinding) return;
		rewindTarget = { turn, turnIdx };
		rewindCheckpoints = null;
		rewindLoadingCp = true;
		const reqSeq = ++rewindReqSeq;
		try {
			const res = await api.listThreadCheckpoints(thread.machine, thread.id);
			if (reqSeq === rewindReqSeq) {
				rewindCheckpoints = res;
			}
		} catch {
			if (reqSeq === rewindReqSeq) {
				rewindCheckpoints = null;
			}
		} finally {
			if (reqSeq === rewindReqSeq) {
				rewindLoadingCp = false;
			}
		}
	}

	function closeRewindDialog(): void {
		if (workspaceStore.rewinding) return;
		rewindTarget = null;
	}

	async function confirmRewind(revertFiles: boolean): Promise<void> {
		const target = rewindTarget;
		if (!target) return;
		try {
			const res = await workspaceStore.rewindThread(target.turnIdx, revertFiles);
			rewindTarget = null;
			if (res) {
				toast.success(
					res.reverted_files ? 'Rewound chat and restored files' : 'Rewound chat to composer'
				);
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Rewind failed');
		}
	}

	function inspectTurnDiffFromRewind(ordinal: number): void {
		rewindTarget = null;
		workspaceStore.openChanges({ turnOrdinal: ordinal });
	}

	// Image attachment lightbox state
	let lightboxImages = $state<AttachmentRef[]>([]);
	let lightboxIndex = $state(0);
	let lightboxReturnFocus: HTMLElement | null = null;

	// In-thread find state
	let findQuery = $state('');
	let findCursor = $state(0);
	let findInputEl = $state<HTMLInputElement | null>(null);

	let thread = $derived(
		workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread
	);
	let turns = $derived(Array.isArray(thread?.turns) ? thread.turns : []);
	let queue = $derived(Array.isArray(thread?.queue) ? thread.queue : []);
	let machine = $derived(workspaceStore.activeMachine);
	let wakingState = $derived(workspaceStore.wakingState);
	let wakeError = $derived(workspaceStore.wakeError);
	let isBooting = $derived(!workspaceStore.initialized && !thread && !wakingState && !wakeError);
	let isLoadingUncachedThread = $derived(
		workspaceStore.initialized &&
			!workspaceStore.draftNewThread &&
			workspaceStore.loadingThread &&
			!thread &&
			!wakingState &&
			!wakeError
	);
	let showCenteredWake = $derived(Boolean((wakingState || wakeError) && !thread));
	let wakeElapsedSec = $derived(
		wakingState ? Math.max(0, Math.floor((workspaceStore.nowMs - wakingState.startedAt) / 1000)) : 0
	);
	let isStartCanvas = $derived(
		workspaceStore.initialized &&
			!isLoadingUncachedThread &&
			!showCenteredWake &&
			(workspaceStore.draftNewThread || !thread || (turns.length === 0 && !thread.trigger_origin))
	);

	let isFrozen = $derived(
		Boolean(machine && machine.state === 'running' && machine.resting?.tier === 'frozen')
	);
	let isPaused = $derived(
		Boolean(machine && machine.state === 'running' && machine.resting?.tier === 'paused')
	);
	let isStopped = $derived(
		Boolean(machine && (machine.state === 'stopped' || machine.state === 'destroyed'))
	);
	let unavailable = $derived(
		workspaceStore.workspaceUnavailable &&
			machine &&
			workspaceStore.workspaceUnavailable.slug === machine.slug &&
			machine.state === 'running' &&
			!machine.resting
			? workspaceStore.workspaceUnavailable
			: null
	);
	let restarting = $derived(workspaceStore.restartingMachine);

	let findMatches = $derived.by<string[]>(() => {
		const q = findQuery.trim().toLowerCase();
		if (!workspaceStore.findInThreadOpen || !q) return [];
		const matched: string[] = [];
		for (const t of turns) {
			const hay = `${t.prompt ?? ''}\n${t.assistant_md ?? ''}\n${t.system_note ?? ''}`.toLowerCase();
			if (hay.includes(q)) {
				matched.push(t.id);
			}
		}
		return matched;
	});

	let activeFindTurnId = $derived(
		findMatches.length > 0 ? findMatches[findCursor % findMatches.length] : null
	);

	$effect(() => {
		if (workspaceStore.findInThreadOpen && workspaceStore.findFocusNonce > 0) {
			requestAnimationFrame(() => {
				findInputEl?.focus();
				findInputEl?.select();
			});
		}
		if (!workspaceStore.findInThreadOpen) {
			findQuery = '';
			findCursor = 0;
		}
	});

	$effect(() => {
		void findQuery;
		findCursor = 0;
	});

	$effect(() => {
		const targetId = activeFindTurnId;
		if (!targetId || !scrollEl) return;
		const el = scrollEl.querySelector<HTMLElement>(`[data-turn-id="${CSS.escape(targetId)}"]`);
		if (el) {
			pinnedToBottom = false;
			el.scrollIntoView({ block: 'center', behavior: 'smooth' });
		}
	});

	function stepFind(delta: 1 | -1): void {
		if (findMatches.length === 0) return;
		findCursor = (findCursor + delta + findMatches.length) % findMatches.length;
	}

	let pendingApprovals = $derived(
		workspaceStore.draftNewThread ? [] : workspaceStore.activePendingApprovals
	);
	let pinnedDockApprovalId = $state<string | null>(null);
	let firstPending = $derived.by(() => {
		if (pendingApprovals.length === 0) return undefined;
		if (pinnedDockApprovalId) {
			const pinned = pendingApprovals.find((a) => a.id === pinnedDockApprovalId);
			if (pinned) return pinned;
		}
		return pendingApprovals[0];
	});
	$effect(() => {
		const id = firstPending?.id ?? null;
		if (id !== pinnedDockApprovalId) {
			pinnedDockApprovalId = id;
		}
	});
	let hasInlineFirstPending = $derived(
		Boolean(firstPending && turns.some((t) => t.approval?.id === firstPending.id))
	);
	let showDockApproval = $derived(
		Boolean(
			firstPending &&
				(!hasInlineFirstPending || visibleInlineApprovals[firstPending.id] === false)
		)
	);

	let stickyTriggerText = $derived.by(() => {
		const o = thread?.trigger_origin;
		if (!o) return '';
		const name = o.trigger_name || o.route || (o.kind === 'webhook' ? 'webhook' : 'schedule');
		if (o.wake_ms && o.wake_ms > 0) {
			const wake = o.wake_ms >= 1000 ? `${(o.wake_ms / 1000).toFixed(1)}s` : `${o.wake_ms}ms`;
			return `Triggered by ${name} · Woke in ${wake}`;
		}
		return `Triggered by ${name}`;
	});

	function hasRealAssistantReply(turn: Turn): boolean {
		const trimmed = (turn.assistant_md ?? '').trim();
		if (!trimmed) return false;
		if (!turn.streaming && (trimmed === '...' || trimmed === '…')) return false;
		return true;
	}

	type TurnSegment =
		| { kind: 'steps'; id: string; steps: ToolStep[] }
		| { kind: 'text'; id: string; text: string };

	const turnSegmentsCache = new WeakMap<
		Turn,
		{ stepsLen: number; blocksLen: number; mdLen: number; segments: TurnSegment[] }
	>();

	function buildTurnSegments(turn: Turn): TurnSegment[] {
		const steps = Array.isArray(turn.steps) ? turn.steps : [];
		const blocks = Array.isArray(turn.blocks) ? turn.blocks : [];
		const mdLen = turn.assistant_md?.length ?? 0;

		if (!turn.streaming) {
			const cached = turnSegmentsCache.get(turn);
			if (
				cached &&
				cached.stepsLen === steps.length &&
				cached.blocksLen === blocks.length &&
				cached.mdLen === mdLen
			) {
				return cached.segments;
			}
		}

		if (blocks.length === 0) {
			const out: TurnSegment[] = [];
			if (steps.length > 0) {
				out.push({ kind: 'steps', id: `${turn.id}-steps`, steps });
			}
			if (hasRealAssistantReply(turn)) {
				out.push({ kind: 'text', id: `${turn.id}-text`, text: turn.assistant_md });
			}
			if (!turn.streaming) {
				turnSegmentsCache.set(turn, {
					stepsLen: steps.length,
					blocksLen: blocks.length,
					mdLen,
					segments: out
				});
			}
			return out;
		}

		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local lookup inside helper
		const stepById = new Map<string, ToolStep>();
		for (const s of steps) {
			stepById.set(s.id, s);
		}
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside helper
		const usedStepIds = new Set<string>();
		const segments: TurnSegment[] = [];
		let pendingSteps: ToolStep[] = [];
		let segIdx = 0;

		const flushSteps = () => {
			if (pendingSteps.length > 0) {
				segments.push({
					kind: 'steps',
					id: `${turn.id}-grp-${segIdx++}`,
					steps: pendingSteps
				});
				pendingSteps = [];
			}
		};

		for (const blk of blocks) {
			if (blk.kind === 'step' && blk.step_id) {
				const st = stepById.get(blk.step_id);
				if (st && !usedStepIds.has(st.id)) {
					usedStepIds.add(st.id);
					pendingSteps.push(st);
				}
			} else if (blk.kind === 'text' && blk.text) {
				const trimmed = blk.text.trim();
				if (!trimmed) continue;
				if (!turn.streaming && (trimmed === '...' || trimmed === '…')) continue;
				flushSteps();
				const prev = segments[segments.length - 1];
				if (prev && prev.kind === 'text') {
					prev.text += blk.text;
				} else {
					segments.push({
						kind: 'text',
						id: `${turn.id}-txt-${segIdx++}`,
						text: blk.text
					});
				}
			}
		}

		for (const s of steps) {
			if (!usedStepIds.has(s.id)) {
				pendingSteps.push(s);
			}
		}
		flushSteps();

		if (segments.length === 0 && hasRealAssistantReply(turn)) {
			segments.push({ kind: 'text', id: `${turn.id}-fallback`, text: turn.assistant_md });
		}
		if (!turn.streaming) {
			turnSegmentsCache.set(turn, {
				stepsLen: steps.length,
				blocksLen: blocks.length,
				mdLen,
				segments
			});
		}
		return segments;
	}

	interface TurnFileChange {
		filePath: string;
		basename: string;
		displayName: string;
		additions: number;
		deletions: number;
		firstStepId?: string;
	}

	const MAX_RENDER_CACHE = 200;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- plain memo cache, never rendered directly
	const mdRenderCache = new Map<string, string>();
	const turnFileChangesCache = new WeakMap<
		Turn,
		{ stepsLen: number; editedLen: number; worktree: string; changes: TurnFileChange[] }
	>();

	function buildTurnFileChanges(turn: Turn): TurnFileChange[] {
		const steps = Array.isArray(turn.steps) ? turn.steps : [];
		const edited = Array.isArray(turn.edited_files) ? turn.edited_files : [];
		const worktree = workspaceStore.activeWorktreePath ?? '';
		const cached = turnFileChangesCache.get(turn);
		if (
			cached &&
			cached.stepsLen === steps.length &&
			cached.editedLen === edited.length &&
			cached.worktree === worktree &&
			!turn.streaming
		) {
			return cached.changes;
		}
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside helper
		const byKey = new Map<string, TurnFileChange>();
		const order: string[] = [];

		const ensure = (fp: string): TurnFileChange => {
			const cleanFp = fp.trim().replace(/\/+$/, '');
			const key = canonicalizeEditedFileKey(cleanFp, worktree);
			let matchedKey: string | undefined = byKey.has(key) ? key : undefined;

			// Also collapse absolute vs relative representations of the same file (e.g. /repo/src/a.go vs src/a.go).
			if (!matchedKey && key) {
				if (key.startsWith('/')) {
					for (const existingKey of order) {
						if (!existingKey.startsWith('/') && key.endsWith(`/${existingKey}`)) {
							matchedKey = existingKey;
							break;
						}
					}
				} else {
					for (const existingKey of order) {
						if (existingKey.startsWith('/') && existingKey.endsWith(`/${key}`)) {
							matchedKey = existingKey;
							break;
						}
					}
				}
			}

			if (matchedKey) {
				const existing = byKey.get(matchedKey)!;
				// Prefer absolute path when available so openFile resolves reliably.
				if (cleanFp.startsWith('/') && !existing.filePath.startsWith('/')) {
					existing.filePath = cleanFp;
				}
				return existing;
			}

			const slash = cleanFp.lastIndexOf('/');
			const basename = slash >= 0 && slash < cleanFp.length - 1 ? cleanFp.slice(slash + 1) : cleanFp;
			const entry: TurnFileChange = {
				filePath: cleanFp,
				basename,
				displayName: basename,
				additions: 0,
				deletions: 0
			};
			byKey.set(key, entry);
			order.push(key);
			return entry;
		};

		for (const s of steps) {
			if ((s.kind === 'edit' || s.kind === 'write') && s.file_path) {
				const entry = ensure(s.file_path);
				if (!entry.firstStepId) {
					entry.firstStepId = s.id;
				}
				if (s.old_string || s.new_string) {
					const d = computeInlineEditDiff(s.old_string ?? '', s.new_string ?? '', {
						context: 0,
						filePath: s.file_path
					});
					entry.additions += d.additions;
					entry.deletions += d.deletions;
				}
			}
		}

		for (const fp of edited) {
			if (fp && fp.trim()) ensure(fp);
		}

		const changes = order.map((k) => byKey.get(k)!);
		const labels = disambiguateFileLabels(changes.map((c) => c.filePath));
		for (let i = 0; i < changes.length; i += 1) {
			changes[i].displayName = labels[i] || changes[i].basename;
		}
		if (!turn.streaming) {
			turnFileChangesCache.set(turn, {
				stepsLen: steps.length,
				editedLen: edited.length,
				worktree,
				changes
			});
		}
		return changes;
	}

	function handleScroll(): void {
		if (!scrollEl || syncingScroll) return;
		const dist = scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight;
		const maxScroll = scrollEl.scrollHeight - scrollEl.clientHeight;
		if (editingTurnId !== null) {
			pinnedToBottom = false;
			showJump = maxScroll >= 220 && dist > 180;
		} else if (maxScroll < 220) {
			pinnedToBottom = true;
			showJump = false;
		} else {
			pinnedToBottom = dist <= 48;
			showJump = !pinnedToBottom && dist > 180;
		}
		isScrolledFromTop = scrollEl.scrollTop > 4;
		showStickyTrigger = Boolean(thread?.trigger_origin && scrollEl.scrollTop > 56);
	}

	function pinOnResize(node: HTMLElement): { destroy: () => void } {
		if (typeof ResizeObserver === 'undefined') {
			return { destroy() {} };
		}
		const sync = () => {
			if (editingTurnId !== null) return;
			const maxScroll = node.scrollHeight - node.clientHeight;
			if (!pinnedToBottom && maxScroll >= 220) return;
			syncingScroll = true;
			node.scrollTop = node.scrollHeight;
			showJump = false;
			requestAnimationFrame(() => {
				if (editingTurnId !== null) {
					syncingScroll = false;
					return;
				}
				const nextMax = node.scrollHeight - node.clientHeight;
				if (pinnedToBottom || nextMax < 220) {
					node.scrollTop = node.scrollHeight;
					showJump = false;
				}
				isScrolledFromTop = node.scrollTop > 4;
				showStickyTrigger = Boolean(thread?.trigger_origin && node.scrollTop > 56);
				syncingScroll = false;
			});
		};
		const observer = new ResizeObserver(sync);
		observer.observe(node);
		const inner = node.firstElementChild;
		if (inner) observer.observe(inner);
		return {
			destroy() {
				observer.disconnect();
			}
		};
	}

	function jumpToLatest(): void {
		if (!scrollEl) return;
		pinnedToBottom = true;
		showJump = false;
		scrollEl.scrollTo({ top: scrollEl.scrollHeight, behavior: 'smooth' });
	}

	function jumpToOriginDetails(): void {
		originExpanded = true;
		pinnedToBottom = false;
		scrollEl?.scrollTo({ top: 0, behavior: 'smooth' });
	}

	// Pin scroll cleanly when switching threads, receiving streaming chunks, or mounting bottom banners.
	let scrollSignal = $derived.by(() => {
		if (!thread) return 'none';
		const last = turns[turns.length - 1];
		const lastSteps = Array.isArray(last?.steps) ? last.steps.length : 0;
		const bannerState = isStopped ? 'stopped' : isFrozen ? 'frozen' : isPaused ? 'paused' : 'awake';
		return `${thread.id}:${turns.length}:${last?.assistant_md?.length ?? 0}:${lastSteps}:${bannerState}:${showDockApproval}:${queue.length}`;
	});

	let lastThreadId = $state<string | undefined>(undefined);

	$effect(() => {
		void scrollSignal;
		const currentId = thread?.id;
		const threadSwitched = currentId !== lastThreadId;
		if (threadSwitched) {
			lastThreadId = currentId;
			pinnedToBottom = true;
			showJump = false;
			isScrolledFromTop = false;
			showStickyTrigger = false;
			originExpanded = false;
			infoTurnId = null;
			visibleInlineApprovals = {};
			editingTurnId = null;
			editText = '';
			editAttachments = [];
		}
		if (editingTurnId !== null || !pinnedToBottom || isStartCanvas) return;
		let cancelled = false;
		void tick().then(() => {
			if (cancelled || !scrollEl || editingTurnId !== null) return;
			syncingScroll = true;
			scrollEl.scrollTop = scrollEl.scrollHeight;
			showJump = false;
			requestAnimationFrame(() => {
				if (!cancelled && scrollEl && pinnedToBottom && editingTurnId === null) {
					scrollEl.scrollTop = scrollEl.scrollHeight;
					showJump = false;
					isScrolledFromTop = scrollEl.scrollTop > 4;
					showStickyTrigger = Boolean(thread?.trigger_origin && scrollEl.scrollTop > 56);
				}
				syncingScroll = false;
			});
		});
		return () => {
			cancelled = true;
		};
	});

	function observeInlineApproval(
		node: HTMLElement,
		params: { id: string; isPending: boolean }
	): { update: (next: { id: string; isPending: boolean }) => void; destroy: () => void } {
		let current = params;
		let observer: IntersectionObserver | null = null;

		const detach = () => {
			if (observer) {
				observer.disconnect();
				observer = null;
			}
		};

		const attach = () => {
			detach();
			if (!current.isPending || typeof IntersectionObserver === 'undefined') return;
			const root = node.closest('.timeline-scroll');
			observer = new IntersectionObserver(
				(entries) => {
					const entry = entries[0];
					if (!entry) return;
					visibleInlineApprovals = {
						...visibleInlineApprovals,
						[current.id]: entry.isIntersecting
					};
				},
				{ root, threshold: 0.15 }
			);
			observer.observe(node);
		};

		attach();

		return {
			update(next) {
				if (next.id !== current.id || next.isPending !== current.isPending) {
					current = next;
					attach();
				}
			},
			destroy() {
				detach();
				if (current.id in visibleInlineApprovals) {
					const copy = { ...visibleInlineApprovals };
					delete copy[current.id];
					visibleInlineApprovals = copy;
				}
			}
		};
	}

	function renderAssistantMarkdown(source: string, cacheable = true): string {
		if (cacheable) {
			const hit = mdRenderCache.get(source);
			if (hit !== undefined) {
				mdRenderCache.delete(source);
				mdRenderCache.set(source, hit);
				return hit;
			}
		}
		const html = renderMarkdown(source);
		const out = html.replace(
			/<code class="ws-inline-code">([^<]*)<\/code>/g,
			(match, inner: string) => {
				const plainLen = inner.replace(/&[a-z#0-9]+;/gi, '_').length;
				if (plainLen > 28) {
					return `<code class="ws-inline-code ws-inline-code--wrap">${inner}</code>`;
				}
				return match;
			}
		);
		if (cacheable) {
			mdRenderCache.set(source, out);
			if (mdRenderCache.size > MAX_RENDER_CACHE) {
				const oldest = mdRenderCache.keys().next().value;
				if (oldest !== undefined) mdRenderCache.delete(oldest);
			}
		}
		return out;
	}

	function formatApprovalDuration(sec?: number): string {
		if (!sec || sec <= 0) return '4h';
		const h = Math.round(sec / 3600);
		if (h >= 1) return `${h}h`;
		return `${Math.max(1, Math.round(sec / 60))}m`;
	}

	function isLongPrompt(text: string): boolean {
		if (!text) return false;
		if (text.length > 420) return true;
		let lines = 1;
		for (let i = 0; i < text.length; i += 1) {
			if (text.charCodeAt(i) === 10) {
				lines += 1;
				if (lines > 8) return true;
			}
		}
		return false;
	}

	function togglePromptExpand(turnId: string): void {
		expandedPrompts = { ...expandedPrompts, [turnId]: !expandedPrompts[turnId] };
	}

	function formatTokens(n: number): string {
		if (!n || n <= 0) return '0';
		if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
		if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
		return String(n);
	}

	function formatDuration(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms < 1000) return `${ms}ms`;
		const secs = ms / 1000;
		if (secs < 60) return `${secs >= 10 ? Math.round(secs) : secs.toFixed(1)}s`;
		const m = Math.floor(secs / 60);
		const s = Math.round(secs % 60);
		return `${m}m ${s}s`;
	}

	function copyTurnResponse(turn: Turn): void {
		if (!turn.assistant_md || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(turn.assistant_md).then(() => {
			copiedTurnId = turn.id;
			setTimeout(() => {
				if (copiedTurnId === turn.id) copiedTurnId = null;
			}, 1500);
		});
	}

	async function branchTurn(turn: Turn, turnIdx: number): Promise<void> {
		if (forkingTurnId) return;
		forkingTurnId = turn.id;
		try {
			await workspaceStore.forkThread(turnIdx);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not branch thread');
		} finally {
			forkingTurnId = null;
		}
	}

	async function wakeMachine(): Promise<void> {
		if (!machine || waking) return;
		waking = true;
		try {
			await workspaceStore.runLifecycle(machine.slug, isStopped ? 'start' : 'wake');
		} catch (err) {
			toast.error(
				err instanceof Error
					? err.message
					: isStopped
						? 'Failed to start machine'
						: 'Failed to wake machine'
			);
		} finally {
			waking = false;
		}
	}

	async function handleRestartMachine(): Promise<void> {
		if (!machine || restarting) return;
		try {
			await workspaceStore.restartMachine(machine.slug);
		} catch {
			// Store already reports the failure toast.
		}
	}

	function handleFileAttachmentClick(e: MouseEvent, att: AttachmentRef): void {
		if (att.path) {
			e.preventDefault();
			workspaceStore.openFile(att.path);
			return;
		}
		if (!workspaceMode.isHosted || !machine) return;
		const url = att.url || att.preview_url || '';
		if (!url.startsWith('/api/v1/')) return;
		e.preventDefault();
		void api.downloadHostedAttachment(machine.slug, att).catch((err) => {
			toast.error(err instanceof Error ? err.message : 'Download failed');
		});
	}

	async function decideDocked(decision: 'grant' | 'deny'): Promise<void> {
		if (!firstPending || dockedBusy) return;
		dockedBusy = decision;
		try {
			const resolvedDecision =
				decision === 'grant' && firstPending.kind === 'tool_exec' ? 'allow_once' : decision;
			await workspaceStore.decideApproval(
				firstPending.machine,
				firstPending.id,
				resolvedDecision,
				firstPending.kind === 'connector_grant' ? (firstPending.duration_s ?? 14400) : undefined,
				firstPending.scope
			);
			toast.success(decision === 'grant' ? 'Allowed' : 'Denied');
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Approval request failed');
		} finally {
			dockedBusy = null;
		}
	}

	async function sendQueuedNow(q: QueuedMessage): Promise<void> {
		try {
			await workspaceStore.deleteQueuedMessage(q.id);
			await workspaceStore.sendMessage(q.text, {
				mode: 'steer',
				attachments: q.attachments
			});
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to send queued prompt');
		}
	}

	async function editQueued(q: QueuedMessage): Promise<void> {
		const targetThreadId = thread?.id;
		try {
			await workspaceStore.deleteQueuedMessage(q.id);
			if (workspaceStore.activeThreadId !== targetThreadId || workspaceStore.draftNewThread) {
				return;
			}
			const existing = workspaceStore.composerDraft.trimEnd();
			workspaceStore.composerDraft = existing ? `${existing}\n${q.text}` : q.text;
			if (q.attachments && q.attachments.length > 0) {
				for (const att of q.attachments) {
					workspaceStore.attachToComposer(att);
				}
			}
			workspaceStore.focusComposer();
		} catch (err) {
			if (err instanceof api.WorkspaceApiError && err.status === 404) {
				void workspaceStore.refreshActiveThread();
				return;
			}
			toast.error(err instanceof Error ? err.message : 'Failed to edit queued prompt');
		}
	}

	function formatBytes(bytes?: number): string {
		if (!bytes || bytes <= 0) return '';
		if (bytes < 1024) return `${bytes} B`;
		if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
		return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
	}

	function isImageAttachment(att: AttachmentRef): boolean {
		const mimeLower = (att.mime ?? '').split(';')[0].trim().toLowerCase();
		if (mimeLower === 'image/svg+xml' || /\.svgz?$/i.test(att.name ?? '')) {
			return false;
		}
		return Boolean(
			att.is_image ||
				att.kind === 'image' ||
				(mimeLower.startsWith('image/') && mimeLower !== 'image/svg+xml')
		);
	}

	function openLightbox(turnAttachments: AttachmentRef[], clicked: AttachmentRef, triggerEl: HTMLElement): void {
		const imgs = turnAttachments.filter(isImageAttachment);
		if (imgs.length === 0) return;
		const idx = imgs.findIndex((a) => (a.id && clicked.id ? a.id === clicked.id : a === clicked));
		lightboxReturnFocus = triggerEl;
		lightboxImages = imgs;
		lightboxIndex = idx >= 0 ? idx : 0;
	}

	function closeLightbox(): void {
		lightboxImages = [];
		lightboxIndex = 0;
		const el = lightboxReturnFocus;
		lightboxReturnFocus = null;
		requestAnimationFrame(() => {
			el?.focus();
		});
	}

	function syncEditTextareaHeight(el: HTMLTextAreaElement | null): void {
		if (!el) return;
		el.style.height = 'auto';
		el.style.height = `${Math.min(220, Math.max(56, el.scrollHeight))}px`;
	}

	async function beginEditTurn(turn: Turn): Promise<void> {
		pinnedToBottom = false;
		editingTurnId = turn.id;
		editText = turn.prompt ?? '';
		editAttachments = Array.isArray(turn.attachments) ? [...turn.attachments] : [];
		await tick();
		syncEditTextareaHeight(editTextareaEl);
		const box = editTextareaEl?.closest<HTMLElement>('.user-edit-box');
		if (box) {
			box.scrollIntoView({ block: 'nearest', behavior: 'instant' });
			if (scrollEl) {
				const minTop = Math.max(64, scrollEl.getBoundingClientRect().top + 16);
				const top = box.getBoundingClientRect().top;
				if (top < minTop) {
					scrollEl.scrollTop = Math.max(0, scrollEl.scrollTop - (minTop - top));
				}
			}
		}
		if (editTextareaEl) {
			editTextareaEl.focus({ preventScroll: true });
			const len = editTextareaEl.value.length;
			editTextareaEl.setSelectionRange(len, len);
		}
	}

	function cancelEditTurn(): void {
		editingTurnId = null;
		editText = '';
		editAttachments = [];
	}

	async function saveAndRerunTurn(turn: Turn, turnIdx: number): Promise<void> {
		if (editBusy) return;
		const trimmed = editText.trim();
		if (!trimmed && editAttachments.length === 0) return;
		editBusy = true;
		try {
			await workspaceStore.rerunTurn(turnIdx, trimmed, editAttachments);
			cancelEditTurn();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to rerun turn');
		} finally {
			editBusy = false;
		}
	}

	let lastTurn = $derived(turns.length > 0 ? turns[turns.length - 1] : undefined);
	let showPlanHandoff = $derived(
		Boolean(
			thread &&
				thread.access_mode === 'plan' &&
				thread.status !== 'working' &&
				thread.status !== 'error' &&
				lastTurn &&
				!lastTurn.streaming &&
				!lastTurn.plan_approved &&
				Boolean(lastTurn.plan_ready)
		)
	);

	async function handleApprovePlan(): Promise<void> {
		if (approvingPlan) return;
		approvingPlan = true;
		try {
			await workspaceStore.approvePlanAndBuild();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not start build');
		} finally {
			approvingPlan = false;
		}
	}

	function removeQueued(q: QueuedMessage): void {
		void workspaceStore.deleteQueuedMessage(q.id);
	}

	function startQuickPrompt(prompt: string): void {
		if (machine && isMachineTransitional(machine)) {
			workspaceStore.composerDraft = prompt;
			return;
		}
		void workspaceStore.createThread({ prompt });
	}

	function handleWindowClick(e: MouseEvent): void {
		if (!(e.target instanceof Node)) return;
		if (infoTurnId) {
			const el = e.target as HTMLElement;
			if (!el.closest?.('.turn-info-wrap')) {
				infoTurnId = null;
			}
		}
	}

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape' && infoTurnId) {
			e.preventDefault();
			infoTurnId = null;
		}
	}

	function handleMarkdownFileLink(click: MarkdownFileClick): void {
		if (!click.path) return;
		if (click.altKey) {
			const formatted = formatFileAnchor(click.path, click.startLine, click.endLine);
			if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
				void navigator.clipboard.writeText(formatted).then(() => {
					toast(`Copied ${formatted}`);
				});
			}
			return;
		}
		workspaceStore.openFile(click.path, {
			startLine: click.startLine,
			endLine: click.endLine
		});
	}

	function markdownCopyDelegate(node: HTMLElement): { destroy: () => void } {
		const handler = (ev: MouseEvent) => handleMarkdownClick(ev, handleMarkdownFileLink);
		node.addEventListener('click', handler);
		return {
			destroy() {
				node.removeEventListener('click', handler);
			}
		};
	}

	function copyFilePath(e: MouseEvent, filePath: string): void {
		e.stopPropagation();
		if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(filePath).then(() => {
				toast(`Copied ${filePath}`);
			});
		}
	}
</script>

<svelte:window onclick={handleWindowClick} onkeydown={handleWindowKey} />

<div class="canvas">
	{#if unavailable && machine}
		<div class="start-scroll ws-scroll">
			<section class="unavailable-card" aria-labelledby="ws-unavailable-heading">
				<h2 id="ws-unavailable-heading" class="unavailable-heading">
					Restart machine to enable Workspace
				</h2>
				<p class="unavailable-body">
					{#if unavailable.pendingBaseVersion}
						A newer base image (<span class="ws-mono">{unavailable.pendingBaseVersion}</span>)
						includes Workspace. Restarting stops running processes and boots the update.
					{:else}
						This machine booted without the Workspace daemon. Restart it to start Workspace.
					{/if}
				</p>
				<div class="unavailable-actions">
					<button
						type="button"
						class="unavailable-btn ws-interactive"
						disabled={restarting}
						aria-busy={restarting}
						onclick={() => void handleRestartMachine()}
					>
						{restarting ? 'Restarting…' : 'Restart machine'}
					</button>
				</div>
			</section>
		</div>
	{:else if isBooting || isLoadingUncachedThread}
		<div class="start-scroll ws-scroll">
			<div class="thread-skeleton" aria-busy="true" aria-label="Loading thread">
				{#if workspaceStore.activeThreadSummary?.title}
					<div class="thread-skeleton-title">{workspaceStore.activeThreadSummary.title}</div>
				{/if}
				<div class="skel-bar skel-bar--short"></div>
				<div class="skel-bar skel-bar--wide"></div>
				<div class="skel-bar skel-bar--med"></div>
			</div>
		</div>
	{:else if showCenteredWake}
		<div class="start-scroll ws-scroll">
			{#if wakeError}
				<section class="wake-card wake-card--error" aria-live="polite">
					<div class="wake-card-head">
						<span class="wake-card-icon wake-card-icon--err" aria-hidden="true">
							<Icons name="alert" size={16} />
						</span>
						<h2 class="wake-card-heading">
							Could not {wakeError.tier === 'frozen' ? 'thaw' : wakeError.tier === 'stopped' ? 'start' : 'wake'}
							<span class="ws-mono">{wakeError.slug}</span>
						</h2>
					</div>
					{#if wakeError.threadTitle}
						<p class="wake-card-thread">{wakeError.threadTitle}</p>
					{/if}
					<p class="wake-card-body">{wakeError.message}</p>
					<div class="wake-card-actions">
						<button
							type="button"
							class="rest-wake rest-wake--primary ws-interactive"
							onclick={() => void workspaceStore.retryWake()}
						>
							Retry
						</button>
						{#if wakeError.isMemoryFull}
							<a href={resolve('/projects')} class="rest-wake wake-card-link ws-interactive">
								Manage machines
							</a>
						{/if}
						<button
							type="button"
							class="rest-wake ws-interactive"
							onclick={() => workspaceStore.cancelWakeView()}
						>
							Back
						</button>
					</div>
				</section>
			{:else if wakingState}
				<section class="wake-card" aria-busy="true" aria-live="polite">
					<div class="wake-card-head">
						<span class="wake-card-icon" aria-hidden="true">
							{#if wakingState.tier === 'frozen'}
								<Snowflake size={16} />
							{:else}
								<span class="ws-arc-spinner"></span>
							{/if}
						</span>
						<h2 class="wake-card-heading ws-text-shimmer">
							{wakingState.tier === 'frozen'
								? `Thawing ${wakingState.slug}…`
								: wakingState.tier === 'stopped'
									? `Starting ${wakingState.slug}…`
									: `Waking ${wakingState.slug}…`}
						</h2>
					</div>
					{#if wakingState.threadTitle}
						<p class="wake-card-thread">{wakingState.threadTitle}</p>
					{/if}
					<p class="wake-card-body">
						{wakingState.tier === 'frozen'
							? 'Restoring saved memory before opening your thread.'
							: 'Resuming the machine before opening your thread.'}
						{#if wakeElapsedSec >= 3}
							<span class="wake-elapsed ws-tabular">{wakeElapsedSec}s</span>
						{/if}
					</p>
					<div class="wake-card-actions">
						<button
							type="button"
							class="rest-wake ws-interactive"
							onclick={() => workspaceStore.cancelWakeView()}
						>
							Cancel
						</button>
					</div>
				</section>
			{/if}
		</div>
	{:else if isStartCanvas}
		<!-- Centered Serene Start Canvas (Empty / Draft New Task) -->
		<div class="start-scroll ws-scroll">
			<div class="start-center">
				{#if workspaceStore.error && !thread}
					<div class="canvas-error">
						<Icons name="alert" size={15} />
						<span>{workspaceStore.error}</span>
					</div>
				{/if}

				<div class="start-header">
					<h2 class="start-heading">What would you like to work on?</h2>
				</div>

				{#if wakeError}
					<div class="rest-banner rest-banner--error" role="alert">
						<span class="rest-info">
							<Icons name="alert" size={14} />
							<span>{wakeError.message}</span>
						</span>
						<div class="rest-banner-actions">
							{#if wakeError.isMemoryFull}
								<a href={resolve('/projects')} class="rest-wake wake-card-link ws-interactive">
									Manage machines
								</a>
							{/if}
							<button
								type="button"
								class="rest-wake rest-wake--primary ws-interactive"
								onclick={() => void workspaceStore.retryWake()}
							>
								Retry
							</button>
						</div>
					</div>
				{:else if wakingState}
					<div class="rest-banner rest-banner--waking" aria-busy="true" aria-live="polite">
						<span class="rest-info">
							{#if wakingState.tier === 'frozen'}
								<Snowflake size={13} />
							{:else}
								<span class="ws-arc-spinner"></span>
							{/if}
							<span class="ws-text-shimmer">
								{wakingState.tier === 'frozen'
									? `Thawing ${wakingState.slug} from saved memory…`
									: `Waking ${wakingState.slug}…`}
							</span>
							{#if wakeElapsedSec >= 3}
								<span class="wake-elapsed ws-tabular">{wakeElapsedSec}s</span>
							{/if}
						</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							onclick={() => workspaceStore.cancelWakeView()}
						>
							Cancel
						</button>
					</div>
				{:else if isStopped && machine}
					<div class="rest-banner rest-banner--stopped">
						<span class="rest-info">
							<span class="ws-dot-stopped"></span>
							<span>{machine.slug} is stopped</span>
						</span>
						<button
							type="button"
							class="rest-wake rest-wake--primary ws-interactive"
							disabled={waking}
							onclick={() => void wakeMachine()}
						>
							{waking ? 'Starting…' : 'Start'}
						</button>
					</div>
				{:else if isFrozen && machine}
					<div class="rest-banner rest-banner--frozen">
						<span class="rest-info">
							<Snowflake size={13} />
							<span>{machine.slug} is frozen</span>
						</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							disabled={waking}
							onclick={() => void wakeMachine()}
						>
							{waking ? 'Waking…' : 'Wake'}
						</button>
					</div>
				{:else if isPaused && machine}
					<div class="rest-banner rest-banner--paused">
						<span class="rest-info">
							<span class="ws-dot-paused"></span>
							<span>{machine.slug} is paused</span>
						</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							disabled={waking}
							onclick={() => void wakeMachine()}
						>
							{waking ? 'Waking…' : 'Wake'}
						</button>
					</div>
				{:else if machine && isMachineTransitional(machine)}
					<div class="rest-banner rest-banner--waking" aria-busy="true" aria-live="polite">
						<span class="rest-info">
							<span class="ws-arc-spinner"></span>
							<span class="ws-text-shimmer">{transitionalBannerText(machine)}</span>
						</span>
					</div>
				{/if}

				<div class="start-composer">
					<AsideCard />
					<ComposerBar hero={true} onPreviewImage={openLightbox} />
				</div>

				<div class="starter-grid">
					{#each STARTER_CARDS as card (card.label)}
						<button
							type="button"
							class="starter-card ws-interactive"
							onclick={() => startQuickPrompt(card.prompt)}
						>
							<span class="starter-label">{card.label}</span>
							<span class="starter-arrow" aria-hidden="true">
								<Icons name="arrow-right" size={13} />
							</span>
						</button>
					{/each}
				</div>
			</div>
		</div>
	{:else}
		{#if workspaceStore.findInThreadOpen}
			<div class="find-bar" role="search" aria-label="Find in thread">
				<span class="find-icon" aria-hidden="true">
					<Icons name="search" size={13} />
				</span>
				<input
					bind:this={findInputEl}
					type="text"
					class="find-input"
					bind:value={findQuery}
					placeholder="Find in thread…"
					aria-label="Find in thread"
					onkeydown={(e) => {
						if (e.key === 'Enter') {
							e.preventDefault();
							stepFind(e.shiftKey ? -1 : 1);
						} else if (e.key === 'Escape') {
							e.preventDefault();
							workspaceStore.findInThreadOpen = false;
						}
					}}
				/>
				{#if findQuery.trim()}
					<span class="find-count ws-tabular">
						{findMatches.length > 0
							? `${(findCursor % findMatches.length) + 1} of ${findMatches.length}`
							: 'No matches'}
					</span>
				{/if}
				<button
					type="button"
					class="find-btn ws-interactive"
					aria-label="Previous match"
					disabled={findMatches.length === 0}
					onclick={() => stepFind(-1)}
				>
					<Icons name="arrow-up" size={13} />
				</button>
				<button
					type="button"
					class="find-btn ws-interactive"
					aria-label="Next match"
					disabled={findMatches.length === 0}
					onclick={() => stepFind(1)}
				>
					<Icons name="arrow-down" size={13} />
				</button>
				<button
					type="button"
					class="find-btn ws-interactive"
					aria-label="Close find"
					onclick={() => {
						workspaceStore.findInThreadOpen = false;
					}}
				>
					<Icons name="x" size={13} />
				</button>
			</div>
		{/if}

		{#if thread?.trigger_origin && showStickyTrigger}
			<div class="sticky-trigger-bar">
				<span class="sticky-trigger-info">
					<Icons name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'} size={13} />
					<span class="sticky-trigger-text">{stickyTriggerText}</span>
				</span>
				<button
					type="button"
					class="sticky-trigger-btn ws-interactive"
					onclick={jumpToOriginDetails}
				>
					View details
				</button>
			</div>
		{/if}

		<div class="timeline-stage" style:--ws-chat-font-size={`${workspaceStore.chatFontSize}px`}>
			{#if isScrolledFromTop}
				<div class="timeline-top-fade" aria-hidden="true"></div>
			{/if}
			<div
				class="timeline-scroll ws-scroll"
				bind:this={scrollEl}
				onscroll={handleScroll}
				use:markdownCopyDelegate
				use:pinOnResize
				role="region"
				aria-label="Thread conversation"
			>
			<div
				class="timeline-inner"
				class:has-rest-banner={Boolean(wakingState || wakeError || (machine && (isFrozen || isPaused || isStopped)))}
			>
				{#if thread?.trigger_origin}
					<div class="turn-origin">
						<TriggerOriginCard origin={thread.trigger_origin} bind:expanded={originExpanded} />
					</div>
				{/if}

				{#each turns as turn, turnIdx (turn.id)}
					{@const prevTurn = turnIdx > 0 ? turns[turnIdx - 1] : undefined}
					{@const suppressSystemNote = Boolean(
						turn.system_note && prevTurn?.approval && prevTurn.approval.status !== 'pending'
					)}
					{@const isTurnActive = Boolean(
						turn.streaming || (turnIdx === turns.length - 1 && thread?.status === 'working')
					)}
					{@const turnSegments = buildTurnSegments(turn)}
					{@const turnFileChanges = isTurnActive ? [] : buildTurnFileChanges(turn)}
					{@const showReply = hasRealAssistantReply(turn)}
					{@const turnPausedForApproval = Boolean(
						turn.approval?.status === 'pending' ||
							(turnIdx === turns.length - 1 &&
								(thread?.status === 'needs_you' ||
									pendingApprovals.some(
										(a) => a.kind === 'tool_exec' && a.status === 'pending'
									)))
					)}
					{@const hasInfoMeta = Boolean(
						turn.context_tokens > 0 ||
							turn.output_tokens > 0 ||
							thread?.model ||
							(turn.duration_ms && turn.duration_ms > 0)
					)}
					{@const isFindMatch = findMatches.includes(turn.id)}
					{@const isFindActive = activeFindTurnId === turn.id}
					<article
						class="turn"
						class:is-find-match={isFindMatch}
						class:is-find-active={isFindActive}
						data-turn-id={turn.id}
					>
						{#if turn.system_note}
							{#if !suppressSystemNote}
								<div class="system-note-line">
									<span class="system-note-check" aria-hidden="true">
										<Icons name="check" size={12} />
									</span>
									<span>{turn.system_note}</span>
								</div>
							{/if}
						{:else if turn.prompt || (turn.attachments && turn.attachments.length > 0)}
							{@const turnAtts = Array.isArray(turn.attachments) ? turn.attachments : []}
							{@const longPrompt = isLongPrompt(turn.prompt)}
							{@const promptExpanded = Boolean(expandedPrompts[turn.id])}
							{@const isEditing = editingTurnId === turn.id}
							{@const laterTurnsCount = turns.length - 1 - turnIdx}
							{@const canEdit =
								!turn.system_note &&
								thread?.status !== 'working' &&
								editingTurnId === null}
							<div class="user-turn">
								{#if isEditing}
									{@const hasCurrentResponse =
										(Array.isArray(turn.steps) && turn.steps.length > 0) ||
										hasRealAssistantReply(turn) ||
										Boolean(turn.approval)}
									<div class="user-edit-box">
										{#if editAttachments.length > 0}
											<div class="edit-att-strip">
												{#each editAttachments as att, attIdx (att.id || `${att.name}-${attIdx}`)}
													<span class="edit-att-chip">
														<Icons name={isImageAttachment(att) ? 'camera' : 'file'} size={12} />
														<span class="ws-mono edit-att-name">{att.name}</span>
														<button
															type="button"
															class="edit-att-rm ws-interactive"
															aria-label={`Remove ${att.name}`}
															onclick={() => {
																editAttachments = editAttachments.filter((_, i) => i !== attIdx);
															}}
														>
															<Icons name="x" size={11} />
														</button>
													</span>
												{/each}
											</div>
										{/if}

										<textarea
											bind:this={editTextareaEl}
											class="user-edit-ta ws-scroll"
											rows="2"
											bind:value={editText}
											aria-label="Edit prompt"
											oninput={(e) => syncEditTextareaHeight(e.currentTarget)}
											onkeydown={(e) => {
												if (e.key === 'Escape') {
													e.preventDefault();
													e.stopPropagation();
													cancelEditTurn();
												} else if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
													e.preventDefault();
													void saveAndRerunTurn(turn, turnIdx);
												}
											}}
										></textarea>

										<div class="user-edit-foot">
											{#if laterTurnsCount > 0}
												<span class="user-edit-notice ws-tabular">
													Replaces {laterTurnsCount} later {laterTurnsCount === 1 ? 'turn' : 'turns'}
												</span>
											{:else if hasCurrentResponse}
												<span class="user-edit-notice">Replaces current response</span>
											{/if}
											<div class="user-edit-btns">
												<button
													type="button"
													class="edit-btn edit-btn--ghost ws-interactive"
													disabled={editBusy}
													onclick={cancelEditTurn}
												>
													Cancel
												</button>
												<button
													type="button"
													class="edit-btn edit-btn--primary ws-interactive"
													disabled={editBusy ||
														(!editText.trim() && editAttachments.length === 0)}
													onclick={() => void saveAndRerunTurn(turn, turnIdx)}
												>
													<span>{editBusy ? 'Running…' : 'Save & rerun'}</span>
													<kbd class="ws-kbd edit-kbd-inv">⌘↵</kbd>
												</button>
											</div>
										</div>
									</div>
								{:else}
									<div class="user-bubble">
										{#if turnAtts.length > 0}
											{@const imageAttCount = turnAtts.filter(isImageAttachment).length}
											<div
												class="user-att-strip"
												class:has-text={Boolean(turn.prompt)}
											>
												{#each turnAtts as att, attIdx (att.id || `${att.name}-${attIdx}`)}
													{@const attUrl = att.preview_url || att.url || att.data_url || ''}
													{@const sizeText = formatBytes(att.size_bytes ?? att.size)}
													{#if isImageAttachment(att) && attUrl}
														<button
															type="button"
															class="user-att-img-btn ws-interactive"
															class:is-single-img={imageAttCount === 1}
															aria-label={`View ${att.name}`}
															onclick={(e) => openLightbox(turnAtts, att, e.currentTarget)}
														>
															<img class="user-att-img" src={attUrl} alt={att.name} />
														</button>
													{:else if attUrl}
														<!-- eslint-disable svelte/no-navigation-without-resolve -- attachment API download URL, not an app route -->
														<a
															class="user-att-file ws-interactive"
															href={attUrl}
															download={att.name}
															onclick={(e) => handleFileAttachmentClick(e, att)}
														>
															<Icons name="file" size={13} />
															<span class="ws-mono user-att-fname">{att.name}</span>
															{#if sizeText}
																<span class="user-att-fsize ws-tabular">{sizeText}</span>
															{/if}
														</a>
														<!-- eslint-enable svelte/no-navigation-without-resolve -->
													{:else if att.path}
														<button
															type="button"
															class="user-att-file ws-interactive"
															title={`Open ${att.path}`}
															onclick={() => workspaceStore.openFile(att.path!)}
														>
															<Icons name="file" size={13} />
															<span class="ws-mono user-att-fname">{att.name}</span>
															{#if sizeText}
																<span class="user-att-fsize ws-tabular">{sizeText}</span>
															{/if}
														</button>
													{:else}
														<span class="user-att-file">
															<Icons name="file" size={13} />
															<span class="ws-mono user-att-fname">{att.name}</span>
															{#if sizeText}
																<span class="user-att-fsize ws-tabular">{sizeText}</span>
															{/if}
														</span>
													{/if}
												{/each}
											</div>
										{/if}

										{#if turn.prompt}
											<div
												class="user-bubble-body"
												class:is-clamped={longPrompt && !promptExpanded}
											>
												<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderUserPromptHtml escapes all user text before formatting -->
												<p class="user-text">{@html renderUserPromptHtml(turn.prompt)}</p>
											</div>
											{#if longPrompt && !promptExpanded}
												<div class="user-fade" aria-hidden="true"></div>
											{/if}
										{/if}
									</div>

									{#if longPrompt || (!turn.system_note && editingTurnId === null)}
										{@const rewindDisabled =
											thread?.status === 'working' || workspaceStore.rewinding}
										<div class="user-turn-actions">
											{#if longPrompt}
												<button
													type="button"
													class="prompt-toggle ws-interactive"
													onclick={() => togglePromptExpand(turn.id)}
												>
													{promptExpanded ? 'Collapse prompt' : 'Show full prompt'}
												</button>
											{/if}
											{#if !turn.system_note && editingTurnId === null}
												<button
													type="button"
													class="prompt-edit-btn ws-interactive"
													disabled={rewindDisabled}
													title={rewindDisabled
														? 'Wait for the active turn to finish'
														: 'Rewind to before this message and edit in the composer'}
													onclick={() => void openRewindDialog(turn, turnIdx)}
												>
													<Icons name="arrow-left" size={12} />
													<span>Edit from here</span>
												</button>
											{/if}
											{#if canEdit}
												<button
													type="button"
													class="prompt-edit-btn ws-interactive"
													onclick={() => void beginEditTurn(turn)}
												>
													<Icons name="edit" size={12} />
													<span>Edit</span>
												</button>
											{/if}
										</div>
									{/if}
								{/if}
							</div>
						{/if}

						<SubagentActivityStrip {turn} active={isTurnActive} />

						{#each turnSegments as seg, segIdx (seg.id)}
							{#if seg.kind === 'steps'}
								<WorkLogFold
									steps={seg.steps}
									streaming={isTurnActive &&
										(segIdx === turnSegments.length - 1 ||
											seg.steps.some((s) => s.status === 'running'))}
									paused={turnPausedForApproval}
									durationMs={turnSegments.length === 1 ? turn.duration_ms : undefined}
								/>
							{:else if isTurnActive && segIdx === turnSegments.length - 1}
								{@const mdBlocks = splitStableMarkdownBlocks(seg.text)}
								{#each mdBlocks as block, blockIdx (`${seg.id}:b:${blockIdx}`)}
									<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderAssistantMarkdown wraps renderMarkdown which escapes raw HTML -->
									<div class="ws-md">{@html renderAssistantMarkdown(block, blockIdx < mdBlocks.length - 1)}</div>
								{/each}
							{:else}
								<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderAssistantMarkdown wraps renderMarkdown which escapes raw HTML -->
								<div class="ws-md">{@html renderAssistantMarkdown(seg.text)}</div>
							{/if}
						{/each}

						{#if isTurnActive && !turnPausedForApproval && turnSegments.length === 0 && !showReply}
							<div class="stream-wait">
								<span class="ws-work-bars" aria-hidden="true">
									<span></span><span></span><span></span>
								</span>
								<span class="ws-text-shimmer">Working</span>
							</div>
						{/if}

						{#if turn.approval}
							<div
								class="inline-approval-wrap"
								use:observeInlineApproval={{
									id: turn.approval.id,
									isPending: turn.approval.status === 'pending'
								}}
							>
								<ApprovalCard approval={turn.approval} />
							</div>
						{/if}

						{#if turnFileChanges.length > 0 && !isTurnActive}
							<div class="edited-bar" role="region" aria-label="Modified files">
								<span class="edited-label ws-tabular">
									{turnFileChanges.length}
									{turnFileChanges.length === 1 ? 'file' : 'files'} changed
								</span>
								<div class="edited-chips">
									{#each turnFileChanges as ch (ch.filePath)}
										<span class="edited-chip-group">
											<button
												type="button"
												class="edited-chip ws-interactive"
												title={`Open ${ch.filePath} in viewer`}
												onclick={() => workspaceStore.openFile(ch.filePath)}
											>
												<span class="edited-chip-name ws-mono">{ch.displayName}</span>
												{#if ch.additions > 0 || ch.deletions > 0}
													<span class="edited-chip-delta ws-mono ws-tabular">
														{#if ch.additions > 0}
															<span class="delta-add">+{ch.additions}</span>
														{/if}
														{#if ch.deletions > 0}
															<span class="delta-del">-{ch.deletions}</span>
														{/if}
													</span>
												{/if}
											</button>
											<button
												type="button"
												class="edited-chip-copy ws-interactive"
												title={`Copy path ${ch.filePath}`}
												aria-label={`Copy path ${ch.filePath}`}
												onclick={(e) => copyFilePath(e, ch.filePath)}
											>
												<Icons name="copy" size={11} />
											</button>
										</span>
									{/each}
								</div>
							</div>
						{/if}

						{#if !isTurnActive && showReply}
							<footer class="turn-foot">
								{#if showReply}
									<button
										type="button"
										class="turn-btn ws-interactive"
										title="Copy response"
										onclick={() => copyTurnResponse(turn)}
									>
										<Icons name={copiedTurnId === turn.id ? 'check' : 'copy'} size={13} />
										<span>{copiedTurnId === turn.id ? 'Copied' : 'Copy'}</span>
									</button>
								{/if}
								{#if turn.prompt && !turn.system_note}
									<button
										type="button"
										class="turn-btn ws-interactive"
										title="Branch thread from this turn"
										disabled={forkingTurnId !== null}
										onclick={() => void branchTurn(turn, turnIdx)}
									>
										<Icons name="fork" size={13} />
										<span>{forkingTurnId === turn.id ? 'Branching…' : 'Branch'}</span>
									</button>
								{/if}
								{#if hasInfoMeta}
									<div class="turn-info-wrap">
										<button
											type="button"
											class="turn-icon-btn ws-interactive"
											aria-label="Turn details"
											aria-expanded={infoTurnId === turn.id}
											title="Turn details"
											onclick={() => {
												infoTurnId = infoTurnId === turn.id ? null : turn.id;
											}}
										>
											<Icons name="info" size={13} />
										</button>
										{#if infoTurnId === turn.id}
											<div class="turn-info-pop" role="dialog" aria-label="Turn details">
												{#if turn.executed_model || thread?.model}
													<div class="info-row">
														<span class="info-k">Model</span>
														<span class="info-v">{formatModelName(turn.executed_model || thread?.model || '')}</span>
													</div>
												{/if}
												{#if turn.executed_model && thread?.model && turn.executed_model !== thread.model && thread.model.toLowerCase().includes('orchestrator')}
													<div class="info-row">
														<span class="info-k">Selected</span>
														<span class="info-v">{formatModelName(thread.model)}</span>
													</div>
												{/if}
												{#if turn.duration_ms && turn.duration_ms > 0}
													<div class="info-row">
														<span class="info-k">Duration</span>
														<span class="ws-tabular info-v">{formatDuration(turn.duration_ms)}</span>
													</div>
												{/if}
												{#if turn.context_tokens > 0 || turn.output_tokens > 0}
													<div class="info-row">
														<span class="info-k">Tokens</span>
														<span class="ws-tabular info-v">
															{formatTokens(turn.context_tokens)} in · {formatTokens(turn.output_tokens)} out
														</span>
													</div>
												{/if}
											</div>
										{/if}
									</div>
								{/if}
							</footer>
						{/if}
					</article>
				{/each}

				{#if showPlanHandoff}
					<div class="plan-handoff-bar" role="region" aria-label="Plan ready">
						<span class="plan-handoff-lead">
							<Icons name="layers" size={14} />
							<span>Plan ready</span>
						</span>
						<div class="plan-handoff-actions">
							<button
								type="button"
								class="plan-btn plan-btn--ghost ws-interactive"
								disabled={approvingPlan}
								onclick={() => workspaceStore.focusComposer()}
							>
								Revise
							</button>
							<button
								type="button"
								class="plan-btn plan-btn--primary ws-interactive"
								disabled={approvingPlan}
								aria-busy={approvingPlan}
								onclick={() => void handleApprovePlan()}
							>
								{approvingPlan ? 'Building…' : 'Approve plan & build'}
							</button>
						</div>
					</div>
				{/if}
			</div>
		</div>
		</div>

		<div class="dock-outer">
			<div class="dock-fade" aria-hidden="true"></div>

			{#if showJump && thread && turns.length > 0}
				<div class="jump-wrap">
					<button type="button" class="jump-pill ws-interactive" onclick={jumpToLatest}>
						<Icons name="arrow-down" size={13} />
						<span>Jump to latest</span>
					</button>
				</div>
			{/if}

			<div class="dock-inner">
				{#if showDockApproval && firstPending}
					{#if firstPending.kind === 'question' || firstPending.kind === 'secret'}
						<div class="dock-approval-card">
							<ApprovalCard approval={firstPending} showShortcuts={false} />
						</div>
					{:else}
						<div class="dock-approval">
							<div class="dock-approval-info">
								<span class="ws-dot-warn"></span>
								<span
									class="dock-approval-text"
									class:ws-mono={firstPending.kind === 'tool_exec' && Boolean(firstPending.command)}
								>
									{#if firstPending.kind === 'tool_exec'}
										{firstPending.command || firstPending.reason}
									{:else if firstPending.connector}
										Allow {firstPending.connector}{firstPending.scope ? ` (${formatApprovalScopeInline(firstPending.scope, firstPending.kind)})` : ''}
									{:else}
										{firstPending.reason}
									{/if}
								</span>
							</div>
							<div class="dock-approval-btns">
								<button
									type="button"
									class="dock-btn dock-btn--secondary ws-interactive"
									disabled={dockedBusy !== null}
									aria-busy={dockedBusy === 'deny'}
									onclick={() => void decideDocked('deny')}
								>
									<span>{dockedBusy === 'deny' ? 'Denying…' : 'Deny'}</span>
									<kbd class="ws-kbd">⌥N</kbd>
								</button>
								<button
									type="button"
									class="dock-btn dock-btn--primary ws-interactive"
									disabled={dockedBusy !== null}
									aria-busy={dockedBusy === 'grant'}
									onclick={() => void decideDocked('grant')}
								>
									<span>
										{#if dockedBusy === 'grant'}
											Allowing…
										{:else if firstPending.kind === 'connector_grant'}
											Allow {formatApprovalDuration(firstPending.duration_s)}
										{:else if firstPending.kind === 'tool_exec'}
											Allow once
										{:else}
											Approve
										{/if}
									</span>
									<kbd class="ws-kbd dock-kbd-inv">⌥Y</kbd>
								</button>
							</div>
						</div>
					{/if}
				{/if}

				{#if thread && queue.length > 0}
					<div class="queue-stack" aria-label="Queued follow-up messages">
						<div class="queue-head">
							<span>Up next ({queue.length})</span>
							<span class="queue-recall-hint">⌥↑ edit latest</span>
						</div>
						{#each queue as item (item.id)}
							<div class="queue-row">
								<button
									type="button"
									class="queue-text ws-interactive"
									title={item.text}
									aria-label={`Edit queued message: ${item.text}`}
									onclick={() => void editQueued(item)}
								>
									{item.text}
								</button>
								<div class="queue-actions">
									<button
										type="button"
										class="queue-btn ws-interactive"
										aria-label="Send now"
										title="Send now"
										onclick={() => void sendQueuedNow(item)}
									>
										<span class="queue-btn-ico" aria-hidden="true">
											<Icons name="arrow-up" size={14} />
										</span>
										<span class="queue-btn-txt">Send now</span>
									</button>
									<button
										type="button"
										class="queue-btn queue-btn--edit ws-interactive"
										aria-label="Edit queued message"
										title="Edit"
										onclick={() => void editQueued(item)}
									>
										<span class="queue-btn-ico" aria-hidden="true">
											<Icons name="edit" size={13} />
										</span>
										<span class="queue-btn-txt">Edit</span>
									</button>
									<button
										type="button"
										class="queue-icon-btn ws-interactive"
										aria-label="Remove queued message"
										title="Remove"
										onclick={() => removeQueued(item)}
									>
										<Icons name="x" size={13} />
									</button>
								</div>
							</div>
						{/each}
					</div>
				{/if}

				{#if wakeError}
					<div class="rest-banner rest-banner--error" role="alert">
						<span class="rest-info">
							<Icons name="alert" size={14} />
							<span>{wakeError.message}</span>
						</span>
						<div class="rest-banner-actions">
							{#if wakeError.isMemoryFull}
								<a href={resolve('/projects')} class="rest-wake wake-card-link ws-interactive">
									Manage machines
								</a>
							{/if}
							<button
								type="button"
								class="rest-wake rest-wake--primary ws-interactive"
								onclick={() => void workspaceStore.retryWake()}
							>
								Retry
							</button>
						</div>
					</div>
				{:else if wakingState}
					<div class="rest-banner rest-banner--waking" aria-busy="true" aria-live="polite">
						<span class="rest-info">
							{#if wakingState.tier === 'frozen'}
								<Snowflake size={13} />
							{:else}
								<span class="ws-arc-spinner"></span>
							{/if}
							<span class="ws-text-shimmer">
								{wakingState.tier === 'frozen'
									? `Thawing ${wakingState.slug} from saved memory…`
									: `Waking ${wakingState.slug}…`}
							</span>
							{#if wakeElapsedSec >= 3}
								<span class="wake-elapsed ws-tabular">{wakeElapsedSec}s</span>
							{/if}
						</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							onclick={() => workspaceStore.cancelWakeView()}
						>
							Cancel
						</button>
					</div>
				{:else if isStopped && machine}
					<div class="rest-banner rest-banner--stopped">
						<span class="rest-info">
							<span class="ws-dot-stopped"></span>
							<span>{machine.slug} is stopped</span>
						</span>
						<button
							type="button"
							class="rest-wake rest-wake--primary ws-interactive"
							disabled={waking}
							onclick={() => void wakeMachine()}
						>
							{waking ? 'Starting…' : 'Start'}
						</button>
					</div>
				{:else if isFrozen && machine}
					<div class="rest-banner rest-banner--frozen">
						<span class="rest-info">
							<Snowflake size={13} />
							<span>{machine.slug} is frozen</span>
						</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							disabled={waking}
							onclick={() => void wakeMachine()}
						>
							{waking ? 'Waking…' : 'Wake'}
						</button>
					</div>
				{:else if isPaused && machine}
					<div class="rest-banner rest-banner--paused">
						<span class="rest-info">
							<span class="ws-dot-paused"></span>
							<span>{machine.slug} is paused</span>
						</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							disabled={waking}
							onclick={() => void wakeMachine()}
						>
							{waking ? 'Waking…' : 'Wake'}
						</button>
					</div>
				{:else if machine && isMachineTransitional(machine)}
					<div class="rest-banner rest-banner--waking" aria-busy="true" aria-live="polite">
						<span class="rest-info">
							<span class="ws-arc-spinner"></span>
							<span class="ws-text-shimmer">{transitionalBannerText(machine)}</span>
						</span>
					</div>
				{/if}

				<AsideCard />
				<ComposerBar onPreviewImage={openLightbox} />
			</div>
		</div>
	{/if}
</div>

{#if lightboxImages.length > 0}
	<AttachmentLightbox
		images={lightboxImages}
		bind:index={lightboxIndex}
		onClose={closeLightbox}
	/>
{/if}

<RewindDialog
	open={rewindTarget !== null}
	turnIndex={rewindTarget?.turnIdx ?? 0}
	laterTurnsCount={rewindTarget ? Math.max(0, turns.length - 1 - rewindTarget.turnIdx) : 0}
	promptPreview={rewindTarget?.turn.prompt ?? ''}
	checkpoints={rewindCheckpoints}
	loadingCheckpoints={rewindLoadingCp}
	busy={workspaceStore.rewinding}
	onCancel={closeRewindDialog}
	onConfirm={(revertFiles) => void confirmRewind(revertFiles)}
	onInspectDiff={inspectTurnDiffFromRewind}
/>

<style>
	.canvas {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}

	/* ---------- Centered Start Canvas ---------- */

	.start-scroll {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		display: flex;
		flex-direction: column;
		padding: 24px 20px;
	}

	.start-center {
		width: 100%;
		max-width: 660px;
		margin: auto;
		display: flex;
		flex-direction: column;
		gap: 16px;
		padding-top: 12px;
		padding-bottom: 84px;
	}

	/* Pre-update VM One-Surface monochrome state card */
	.unavailable-card {
		width: 100%;
		max-width: 440px;
		margin: min(20vh, 150px) auto auto;
		padding: 20px 22px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.unavailable-heading {
		margin: 0;
		font-size: var(--ws-text-lg);
		line-height: 22px;
		font-weight: 600;
		letter-spacing: -0.015em;
		color: var(--ws-ink);
	}

	.unavailable-body {
		margin: 0;
		font-size: var(--ws-text-base);
		line-height: 22px;
		color: var(--ws-ink-2);
	}

	.unavailable-actions {
		display: flex;
		align-items: center;
		padding-top: 6px;
	}

	.unavailable-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 36px;
		padding: 0 14px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}

	.unavailable-btn:hover:not(:disabled) {
		opacity: 0.9;
	}

	.unavailable-btn:disabled {
		opacity: 0.6;
		cursor: progress;
	}

	.start-header {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
	}

	.start-heading {
		margin: 0;
		font-size: var(--ws-text-lg);
		line-height: 22px;
		font-weight: 600;
		letter-spacing: -0.015em;
		color: var(--hk-text);
	}

	.start-composer {
		width: 100%;
	}

	.starter-grid {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
	}

	.starter-card {
		display: inline-flex;
		align-items: center;
		justify-content: flex-start;
		min-height: 34px;
		padding: 6px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 1.35;
		text-align: left;
		cursor: pointer;
	}
	.starter-card:hover {
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
		background: var(--ws-hover-canvas);
	}

	.starter-label {
		display: block;
	}

	.starter-arrow {
		display: none;
		align-items: center;
		color: var(--ws-ink-3);
		flex: none;
	}

	@media (max-width: 767.98px) {
		.start-scroll {
			padding: 0;
		}
		.start-center {
			flex: 1;
			margin: 0;
			max-width: 100%;
			padding: 0;
			gap: 0;
		}
		.start-header {
			order: 1;
			margin-top: auto;
			padding: 24px 16px 12px;
		}
		.starter-grid {
			order: 2;
			margin-bottom: auto;
			display: flex;
			flex-direction: column;
			gap: 0;
			padding: 0 16px 24px;
		}
		.starter-card {
			width: 100%;
			min-height: 44px;
			justify-content: space-between;
			gap: 12px;
			padding: 10px 4px;
			border: 0;
			border-top: 1px solid var(--ws-border-soft);
			border-radius: 0;
			background: transparent;
			color: var(--ws-ink-2);
			font-size: var(--ws-text-md);
		}
		.starter-arrow {
			display: inline-flex;
		}
		.starter-card:last-child {
			border-bottom: 1px solid var(--ws-border-soft);
		}
		.starter-card:hover {
			border-color: var(--ws-border-soft);
			background: var(--ws-hover-canvas);
		}
		.start-center > .rest-banner {
			order: 3;
			margin: 0 10px 6px;
		}
		.start-composer {
			order: 4;
			padding: 6px 10px 10px;
			background: var(--ws-canvas-bg);
		}
	}

	/* ---------- Find in Thread Bar ---------- */

	.find-bar {
		display: flex;
		align-items: center;
		gap: 6px;
		height: 40px;
		padding: 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-rail-bg);
		flex: none;
		z-index: 16;
	}

	.find-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}

	.find-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 28px;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		outline: none;
	}
	.find-input::placeholder {
		color: var(--ws-ink-muted);
	}

	.find-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		padding: 0 4px;
	}

	.find-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}
	.find-btn:hover:not(:disabled) {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}
	.find-btn:disabled {
		opacity: 0.35;
		cursor: default;
	}

	/* ---------- Sticky Trigger Strip ---------- */

	.sticky-trigger-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-height: 36px;
		padding: 4px 16px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		flex: none;
		z-index: 15;
	}

	.sticky-trigger-info {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		font-size: var(--ws-text-sm);
		color: var(--hk-text-2);
	}

	.sticky-trigger-text {
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.sticky-trigger-btn {
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}
	.sticky-trigger-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	/* ---------- Timeline ---------- */

	.timeline-stage {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		min-width: 0;
	}

	.timeline-top-fade {
		position: absolute;
		top: 0;
		left: 0;
		right: 0;
		height: 10px;
		background: linear-gradient(to bottom, var(--ws-canvas-bg), transparent);
		pointer-events: none;
		z-index: 12;
	}

	.timeline-scroll {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		scroll-padding-bottom: 48px;
	}

	.timeline-inner {
		max-width: var(--ws-prose-max, 720px);
		margin-inline: auto;
		padding: 20px 24px 64px;
		display: flex;
		flex-direction: column;
		gap: 24px;
	}
	.timeline-inner.has-rest-banner {
		padding-bottom: 76px;
	}

	@media (max-width: 767.98px) {
		.timeline-scroll {
			scroll-padding-top: 12px;
			scroll-padding-bottom: 56px;
		}
		.timeline-inner {
			padding: 12px 14px 56px;
			gap: 20px;
		}
		.timeline-inner.has-rest-banner {
			padding-bottom: 68px;
		}
	}

	.canvas-error {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 10px 12px;
		border-radius: var(--ws-radius-md);
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: var(--ws-text-md);
	}

	.turn-origin {
		margin-bottom: -6px;
	}

	.turn {
		display: flex;
		flex-direction: column;
		gap: 12px;
		border-radius: var(--ws-radius-md);
		transition: box-shadow var(--ws-dur-hover) var(--ws-ease);
	}
	.turn.is-find-match {
		padding: 8px 10px;
		margin: -8px -10px;
		background: var(--ws-hover-canvas);
	}
	.turn.is-find-active {
		padding: 8px 10px;
		margin: -8px -10px;
		background: var(--ws-warn-bg);
		box-shadow: inset 0 0 0 1px var(--ws-warn-border);
	}

	/* System continuation note (never looks like a user bubble) */
	.system-note-line {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		align-self: flex-start;
		padding: 2px 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--hk-text-3);
	}

	.system-note-check {
		display: inline-flex;
		color: var(--ws-ink-2);
		flex: none;
	}

	/* Distinct User Prompt Bubble (right-aligned soft surface, zero harsh border) */
	.user-turn {
		display: flex;
		flex-direction: column;
		align-items: flex-end;
		gap: 4px;
	}

	.user-bubble {
		position: relative;
		max-width: 82%;
		padding: 10px 14px;
		border: 0;
		border-radius: var(--ws-radius-md);
		background: var(--ws-user-bg);
		color: var(--hk-text);
	}

	@media (max-width: 767.98px) {
		.user-bubble {
			max-width: 90%;
		}
	}

	.user-bubble-body {
		overflow: visible;
	}

	.user-bubble-body.is-clamped {
		max-height: 240px;
		overflow: hidden;
	}

	.user-text {
		margin: 0;
		font-size: var(--ws-text-base);
		line-height: 1.55;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.user-text :global(.user-inline-code) {
		margin: 0;
		padding: 0.5px 3px;
		border-radius: 4px;
		background: var(--ws-inline-code-bg);
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-sm);
		color: var(--ws-inline-code-ink);
		white-space: nowrap;
	}
	.user-text :global(.user-inline-code--wrap) {
		white-space: normal;
		overflow-wrap: anywhere;
	}

	.user-fade {
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 44px;
		border-radius: 0 0 var(--ws-radius-md) var(--ws-radius-md);
		background: linear-gradient(to bottom, transparent, var(--ws-user-bg) 88%);
		pointer-events: none;
	}

	.prompt-toggle {
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.prompt-toggle:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.user-att-strip {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}
	.user-att-strip.has-text {
		margin-bottom: 8px;
	}

	.user-att-img-btn {
		display: inline-flex;
		width: 72px;
		height: 72px;
		padding: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		overflow: hidden;
		cursor: zoom-in;
	}
	.user-att-img-btn:hover {
		border-color: var(--ws-border-hover);
	}
	.user-att-img-btn.is-single-img {
		width: auto;
		height: auto;
		max-width: 220px;
		max-height: 140px;
	}

	.user-att-img {
		width: 100%;
		height: 100%;
		object-fit: cover;
		display: block;
	}
	.user-att-img-btn.is-single-img .user-att-img {
		width: auto;
		height: auto;
		max-width: 220px;
		max-height: 140px;
		object-fit: contain;
	}

	.user-att-file {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 30px;
		max-width: 100%;
		padding: 4px 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		text-decoration: none;
		font-size: var(--ws-text-sm);
	}
	a.user-att-file:hover {
		border-color: var(--ws-border-hover);
	}

	.user-att-fname {
		max-width: 180px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.user-att-fsize {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		flex: none;
	}

	.user-turn-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}

	.prompt-edit-btn {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		opacity: 0;
		transition:
			opacity var(--ws-dur-hover) var(--ws-ease),
			background var(--ws-dur-hover) var(--ws-ease),
			color var(--ws-dur-hover) var(--ws-ease);
	}
	.user-turn:hover .prompt-edit-btn,
	.user-turn:focus-within .prompt-edit-btn {
		opacity: 1;
	}
	.prompt-edit-btn:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.prompt-edit-btn:disabled {
		cursor: not-allowed;
	}
	.user-turn:hover .prompt-edit-btn:disabled,
	.user-turn:focus-within .prompt-edit-btn:disabled {
		opacity: 0.45;
	}
	@media (hover: none), (pointer: coarse) {
		.prompt-edit-btn {
			opacity: 1;
		}
		.prompt-edit-btn:disabled {
			opacity: 0.45;
		}
	}

	/* Inline user prompt editor */
	.user-edit-box {
		width: 100%;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-focus-ring);
		scroll-margin-top: 24px;
		scroll-margin-bottom: 24px;
	}

	.edit-att-strip {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}

	.edit-att-chip {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 4px 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
	}

	.edit-att-name {
		max-width: 150px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.edit-att-rm {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.edit-att-rm:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.user-edit-ta {
		width: 100%;
		min-height: 56px;
		max-height: 220px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-base);
		line-height: 22px;
		resize: none;
		outline: none;
	}

	.user-edit-foot {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding-top: 8px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.user-edit-notice {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.user-edit-btns {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		margin-left: auto;
	}

	.edit-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}
	.edit-btn:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}
	.edit-btn--ghost {
		border: 1px solid transparent;
		background: transparent;
		color: var(--ws-ink-2);
	}
	.edit-btn--ghost:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.edit-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}
	.edit-btn--primary:hover:not(:disabled) {
		opacity: 0.9;
	}
	.edit-kbd-inv {
		border: 0;
		border-radius: 4px;
		padding: 0 5px;
		background: color-mix(in srgb, var(--hk-invert-text) 14%, transparent);
		color: var(--hk-invert-text);
	}

	/* Plan ready -> Approve plan & build neutral hairline bar */
	.plan-handoff-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 10px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-muted);
	}

	.plan-handoff-lead {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
	}

	.plan-handoff-actions {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		flex: none;
	}

	.plan-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.plan-btn:disabled {
		opacity: 0.55;
		cursor: progress;
	}
	.plan-btn--ghost {
		border: 1px solid transparent;
		background: transparent;
		color: var(--ws-ink-2);
	}
	.plan-btn--ghost:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.plan-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}
	.plan-btn--primary:hover:not(:disabled) {
		opacity: 0.9;
	}

	.stream-wait {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-md);
		color: var(--hk-text-2);
	}

	/* Assistant Markdown Prose (14px, 1.6 line-height) */
	.ws-md {
		font-size: var(--ws-text-base);
		line-height: 1.6;
		color: var(--hk-text);
		word-break: break-word;
	}

	.ws-md :global(> :first-child) {
		margin-top: 0;
	}
	.ws-md :global(> :last-child) {
		margin-bottom: 0;
	}
	.ws-md :global(p) {
		margin: 0 0 12px;
	}
	.ws-md :global(h1),
	.ws-md :global(h2) {
		margin: 18px 0 8px;
		font-size: 16px;
		line-height: 1.4;
		font-weight: 600;
	}
	.ws-md :global(h3),
	.ws-md :global(h4) {
		margin: 14px 0 6px;
		font-size: var(--ws-text-base);
		line-height: 1.45;
		font-weight: 600;
	}
	.ws-md :global(blockquote) {
		margin: 0 0 12px;
		padding: 2px 0 2px 12px;
		border-left: 2px solid var(--hk-border-strong);
		color: var(--hk-text-2);
	}
	.ws-md :global(hr) {
		border: 0;
		border-top: 1px solid var(--ws-border-soft);
		margin: 16px 0;
	}
	.ws-md :global(.ws-md-link) {
		color: var(--hk-accent);
		text-decoration: underline;
		text-underline-offset: 3px;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
	}
	.ws-md :global(.ws-md-link:hover) {
		text-decoration-color: currentColor;
	}
	.ws-md :global(.ws-md-file-link) {
		display: inline;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--hk-accent);
		font: inherit;
		cursor: pointer;
		text-decoration: underline;
		text-underline-offset: 3px;
		text-decoration-color: color-mix(in srgb, currentColor 40%, transparent);
		-webkit-box-decoration-break: clone;
		box-decoration-break: clone;
	}
	.ws-md :global(.ws-md-file-link:hover) {
		text-decoration-color: currentColor;
	}
	.ws-md :global(.ws-md-file-link .ws-inline-code) {
		background: transparent;
		padding: 0;
		color: inherit;
		font-family: inherit;
		font-size: inherit;
	}
	.ws-md :global(.ws-code-block) {
		position: relative;
		margin: 10px 0 12px;
	}
	.ws-md :global(.ws-code-head) {
		position: sticky;
		top: 0;
		z-index: 2;
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: 32px;
		padding: 0 8px 0 12px;
		background: var(--hk-code-bar);
		border-bottom: 1px solid var(--hk-code-border);
	}
	.ws-md :global(.ws-code-foot) {
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: 30px;
		padding: 0 8px 0 12px;
		background: var(--hk-code-bar);
		border-top: 1px solid var(--hk-code-border);
	}
	.ws-md :global(.ws-code-lines) {
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-xs);
		color: var(--hk-code-muted);
	}
	.ws-md {
		font-size: var(--ws-chat-font-size, var(--ws-text-base));
	}
	.edited-chip-group {
		display: inline-flex;
		align-items: center;
		border-radius: var(--ws-radius-sm);
	}
	.edited-chip-copy {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		margin-left: 2px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.edited-chip-copy:hover {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}
	.ws-md :global(.ws-code-lang) {
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-xs);
		color: var(--hk-code-muted);
		text-transform: lowercase;
	}
	.ws-md :global(.ws-code-copy) {
		height: 24px;
		padding: 0 8px;
		border: 1px solid var(--hk-code-border);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-code-key);
		font-family: var(--hk-font-sans);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.ws-md :global(.ws-code-copy:hover) {
		background: rgb(255 255 255 / 0.06);
	}
	.ws-md :global(.ws-code-copy[data-copied='true']) {
		color: #f4f4f5;
		border-color: rgb(255 255 255 / 0.28);
	}
	.ws-md :global(.ws-md-table-wrap) {
		margin: 10px 0 12px;
		overflow-x: auto;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
	}
	.ws-md :global(table) {
		width: 100%;
		border-collapse: collapse;
		font-size: var(--ws-text-md);
		line-height: 1.45;
	}
	.ws-md :global(th),
	.ws-md :global(td) {
		padding: 8px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		text-align: left;
	}
	.ws-md :global(th) {
		background: var(--ws-rail-bg);
		font-weight: 600;
		color: var(--hk-text);
	}
	.ws-md :global(tr:last-child td) {
		border-bottom: 0;
	}

	/* Turn-level modified files bar (interactive — jumps directly to inline diff) */
	.edited-bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
		padding: 6px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.edited-label {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		flex: none;
	}

	.edited-chips {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		min-width: 0;
	}

	.edited-chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 24px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		cursor: pointer;
		max-width: 100%;
	}
	.edited-chip:hover {
		border-color: var(--ws-border-strong);
		background: var(--ws-hover-canvas);
	}
	.edited-chip-name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.edited-chip-delta {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}
	.edited-chip-delta .delta-add {
		color: var(--ws-diff-add-ink);
	}
	.edited-chip-delta .delta-del {
		color: var(--ws-diff-del-ink);
	}

	/* Calm Turn Footer (no permanent token/model telemetry wall) */
	.turn-foot {
		display: flex;
		align-items: center;
		gap: 4px;
		padding-top: 2px;
	}

	.turn-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.turn-btn:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.turn-info-wrap {
		position: relative;
		display: inline-flex;
	}

	.turn-icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.turn-icon-btn:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.turn-info-pop {
		position: absolute;
		top: calc(100% + 6px);
		left: 0;
		min-width: 220px;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		display: flex;
		flex-direction: column;
		gap: 5px;
		z-index: 35;
	}

	.info-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		font-size: var(--ws-text-sm);
	}

	.info-k {
		color: var(--hk-text-3);
	}

	.info-v {
		color: var(--hk-text);
	}

	/* ---------- Sticky Bottom Dock + Clean Fade Scrim ---------- */

	.dock-outer {
		position: relative;
		flex: none;
		padding: 6px 24px 14px;
		background: var(--ws-canvas-bg);
	}

	@media (max-width: 767.98px) {
		.dock-outer {
			padding: 6px 10px 10px;
		}
		.dock-fade {
			height: 16px;
		}
	}

	.dock-fade {
		position: absolute;
		left: 0;
		right: 0;
		bottom: 100%;
		height: 28px;
		background: linear-gradient(to bottom, transparent, var(--ws-canvas-bg) 82%);
		pointer-events: none;
		z-index: 10;
	}

	.jump-wrap {
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 0 0 8px;
	}

	.jump-pill {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 30px;
		padding: 0 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-pill);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		box-shadow: var(--ws-elevated-shadow);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.jump-pill:hover {
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}

	.dock-inner {
		max-width: var(--ws-prose-max, 720px);
		margin-inline: auto;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.dock-approval-card {
		width: 100%;
		min-width: 0;
	}

	.dock-approval {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 12px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
	}

	.dock-approval-info {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 180px;
		min-width: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
	}

	.dock-approval-text {
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.dock-approval-btns {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.dock-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		height: 28px;
		padding: 0 10px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}
	.dock-btn--secondary {
		border: 1px solid var(--ws-approval-secondary-border);
		background: var(--ws-approval-secondary-bg);
		color: var(--ws-approval-secondary-ink);
	}
	.dock-btn--secondary:hover:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-approval-secondary-bg-hover);
		color: var(--ws-ink);
	}
	.dock-btn--primary {
		border: 1px solid var(--ws-approval-primary-border);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
	}
	.dock-btn--primary:hover:not(:disabled) {
		background: var(--ws-approval-primary-bg-hover);
	}

	.dock-kbd-inv {
		border: 0;
		border-radius: 4px;
		padding: 0 5px;
		background: var(--ws-approval-kbd-bg);
		color: var(--ws-approval-kbd-ink);
	}

	/* Queued follow-ups */
	.queue-stack {
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}

	.queue-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-rail-bg);
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.queue-recall-hint {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-3);
	}

	.queue-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 7px 12px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-md);
	}
	.queue-row:first-of-type {
		border-top: 0;
	}

	.queue-text {
		flex: 1;
		min-width: 0;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		text-align: left;
		color: var(--hk-text);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		cursor: pointer;
	}
	.queue-text:hover {
		color: var(--ws-ink);
	}

	.queue-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.queue-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.queue-btn:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.queue-btn-ico {
		display: none;
		align-items: center;
		justify-content: center;
	}
	.queue-btn-txt {
		display: inline;
	}

	.queue-icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.queue-icon-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	/* Frozen / Paused banner */
	.rest-banner {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 12px;
		border-radius: var(--ws-radius-md);
		font-size: var(--ws-text-sm);
	}

	.rest-banner--frozen,
	.rest-banner--paused,
	.rest-banner--stopped,
	.rest-banner--waking {
		border: 0;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
	}

	.rest-banner--error {
		border: 1px solid color-mix(in srgb, var(--hk-err) 35%, var(--ws-border-soft));
		background: color-mix(in srgb, var(--hk-err) 7%, var(--ws-surface-subtle));
		color: var(--ws-ink);
	}

	.rest-banner-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.thread-skeleton {
		width: 100%;
		max-width: 720px;
		margin: 48px auto auto;
		padding: 0 24px;
		display: flex;
		flex-direction: column;
		gap: 14px;
	}

	.thread-skeleton-title {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink-2);
		margin-bottom: 4px;
	}

	.skel-bar {
		height: 12px;
		border-radius: 6px;
		background: var(--ws-surface-subtle);
		opacity: 0.75;
	}
	.skel-bar--short {
		width: 34%;
	}
	.skel-bar--wide {
		width: 82%;
		height: 14px;
	}
	.skel-bar--med {
		width: 58%;
	}

	.wake-card {
		width: 100%;
		max-width: 440px;
		margin: 88px auto auto;
		padding: 20px 22px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-lg);
		background: var(--ws-surface-subtle);
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.wake-card--error {
		border-color: color-mix(in srgb, var(--hk-err) 35%, var(--ws-border-soft));
	}
	.wake-card-head {
		display: flex;
		align-items: center;
		gap: 9px;
	}
	.wake-card-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-2);
		flex: none;
	}
	.wake-card-icon--err {
		color: var(--hk-err);
	}
	.wake-card-heading {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}
	.wake-card-thread {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.wake-card-body {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.5;
		color: var(--ws-ink-2);
	}
	.wake-elapsed {
		margin-left: 6px;
		color: var(--ws-ink-3);
	}
	.wake-card-actions {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 4px;
	}
	.wake-card-link {
		display: inline-flex;
		align-items: center;
		text-decoration: none;
	}

	.rest-info {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
	}

	.rest-wake {
		position: relative;
		height: 28px;
		padding: 0 11px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-seg-shadow);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}
	.rest-wake:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
	}
	.rest-wake--primary {
		border-color: transparent;
		background: var(--hk-invert-bg);
		box-shadow: none;
		color: var(--hk-invert-text);
	}
	.rest-wake--primary:hover:not(:disabled) {
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		opacity: 0.9;
	}
	.rest-wake:disabled {
		opacity: 0.6;
		cursor: progress;
	}

	@media (max-width: 767.98px) {
		.rest-banner {
			padding: 6px 8px 6px 12px;
			gap: 8px;
		}
		.rest-wake {
			min-height: 34px;
			height: 34px;
			padding: 0 14px;
		}
		.rest-wake::after {
			content: '';
			position: absolute;
			inset: -5px 0;
		}
		.unavailable-card {
			margin: 36px auto auto;
			padding: 18px 16px;
		}
		.unavailable-btn {
			width: 100%;
			min-height: 44px;
			height: 44px;
		}
		.dock-btn {
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			padding: 0 14px;
		}
		.turn-btn,
		.turn-icon-btn {
			display: inline-flex;
			align-items: center;
			justify-content: center;
			min-height: 44px;
			min-width: 44px;
			height: 44px;
		}
		.turn-btn {
			padding: 0 12px;
		}
		.turn-icon-btn {
			width: 44px;
		}
		.prompt-toggle {
			min-height: 44px;
			min-width: 44px;
			padding: 0 12px;
		}
		.prompt-edit-btn {
			opacity: 1;
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			justify-content: center;
			padding: 0 12px;
		}
		.user-att-img-btn:not(.is-single-img) {
			width: 64px;
			height: 64px;
		}
		.user-att-file {
			min-height: 44px;
		}
		.user-edit-ta {
			font-size: 16px;
		}
		.edit-btn {
			min-height: 44px;
			height: 44px;
			padding: 0 14px;
		}
		.plan-handoff-bar {
			flex-direction: column;
			align-items: stretch;
			gap: 10px;
			padding: 12px;
		}
		.plan-handoff-actions {
			display: grid;
			grid-template-columns: auto 1fr;
			width: 100%;
		}
		.plan-btn {
			min-height: 44px;
			height: 44px;
			padding: 0 14px;
		}
		.queue-recall-hint {
			display: none;
		}
		.find-bar {
			height: 52px;
		}
		.find-input {
			min-height: 44px;
			font-size: 16px;
		}
		.find-btn {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
		}
		.dock-approval {
			flex-direction: column;
			align-items: stretch;
			gap: 10px;
			padding: 10px 12px;
		}
		.dock-approval-info {
			flex: none;
			align-items: flex-start;
		}
		.dock-approval-info .ws-dot-warn {
			margin-top: 6px;
			flex: none;
		}
		.dock-approval-text {
			white-space: normal;
			overflow-wrap: anywhere;
			word-break: break-word;
			display: -webkit-box;
			-webkit-line-clamp: 2;
			line-clamp: 2;
			-webkit-box-orient: vertical;
			overflow: hidden;
		}
		.dock-approval-btns {
			display: flex;
			flex-wrap: wrap;
			justify-content: flex-end;
			width: 100%;
			gap: 8px;
		}
		.dock-btn {
			min-height: 32px;
			height: 32px;
			justify-content: center;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
		.dock-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}
		.dock-btn :global(.ws-kbd) {
			display: none;
		}
		.sticky-trigger-btn {
			min-height: 44px;
			min-width: 44px;
			padding: 0 12px;
		}
		.jump-pill {
			min-height: 34px;
			height: 34px;
			padding: 0 14px;
		}
		.jump-pill::after {
			content: '';
			position: absolute;
			inset: -5px 0;
		}
		.queue-head {
			padding: 5px 12px;
		}
		.queue-row {
			height: 44px;
			padding: 0 2px 0 12px;
			gap: 4px;
		}
		.queue-text {
			min-height: 44px;
			line-height: 44px;
		}
		.queue-actions {
			gap: 2px;
		}
		.queue-btn-ico {
			display: inline-flex;
		}
		.queue-btn-txt {
			display: none;
		}
		.queue-btn--edit {
			display: none;
		}
		.queue-btn,
		.queue-icon-btn {
			min-height: 44px;
			min-width: 44px;
			width: 44px;
			height: 44px;
			padding: 0;
		}
		.ws-md :global(.ws-code-head) {
			min-height: 44px;
		}
		.ws-md :global(.ws-code-copy) {
			min-height: 44px;
			min-width: 44px;
			padding: 0 12px;
		}
	}

	@media (max-width: 639.98px) {
		.edited-chip {
			min-height: 40px;
			height: auto;
			padding: 6px 10px;
		}
		.edited-chip-copy {
			display: none;
		}
	}
</style>
