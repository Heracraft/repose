<!--
  One goal, in the centre, on its lead's thread (DECISIONS I-2650, I-2716).
  Direction 3 — Focus-First Outcome Canvas:
  - A quiet 42px utility bar holds status, Overview | Log switcher, and ghost
    lifecycle controls without repeating completion ticks or 4/4 counts.
  - Overview opens with an unmistakable 24px Goal Title hero, a clean outcome
    summary right beneath it, ONE high-contrast primary link CTA, and receded
    ghost disclosures (All changes, Prompt, Completion notes).
  - Every step state uses one calm, borderless single-line row anatomy with
    subtle hover elevation and an on-demand chevron for notes, while Decisions
    sit quietly below with generous clearance above the composer.
-->
<script lang="ts" module>
	let lastInput: 'keyboard' | 'pointer' | undefined;
	if (typeof window !== 'undefined') {
		window.addEventListener(
			'keydown',
			(e) => {
				if ((!e.metaKey && !e.ctrlKey && !e.altKey) || e.key === 'Enter') lastInput = 'keyboard';
			},
			true
		);
		window.addEventListener('pointerdown', () => (lastInput = 'pointer'), true);
	}
</script>

<script lang="ts">
	import { tick, type Snippet } from 'svelte';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		decisionWindow,
		goalMark,
		goalOpens,
		goalState,
		goalThreads,
		goalTitle,
		goalWaiting,
		isNewDecision,
		isNewlyDone,
		leadName,
		reportsWaiting,
		shortAge,
		spokenAge,
		stepView,
		type GoalOpen,
		type Proof,
		type StepView
	} from '$lib/workspace/goals';
	import type { GoalDecisionFilter, GoalViewMode } from '$lib/workspace/goalUiState.svelte';
	import type {
		AccountUsage,
		AgentOption,
		AttachmentRef,
		Goal,
		GoalCheck,
		GoalPolicy,
		PendingApproval,
		ThreadSummary,
		WakeGoalResult
	} from '$lib/workspace/types';
	import { agentName, formatLimitReset } from '$lib/workspace/usageLimits';
	import {
		countGoalContextItems,
		formatThreadModelBadge,
		poolEntryBrandKind,
		poolEntryLabel,
		workersToPoolEntries
	} from '$lib/workspace/workerPool';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { copyToClipboard, menuOrNull } from '$lib/workspace/contextMenuRows';
	import ApprovalCard from '../canvas/ApprovalCard.svelte';
	import AttachmentLightbox from '../canvas/AttachmentLightbox.svelte';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import GoalSteps from './GoalSteps.svelte';
	import GoalText from './GoalText.svelte';
	import KeepForMe from './KeepForMe.svelte';
	import StepMark from './StepMark.svelte';

	let {
		goal,
		title: titleProp,
		threads,
		approvals,
		leadQueue,
		accounts = [],
		agents = [],
		nowMs,
		seenAt,
		reserve = 0,
		repo,
		view = 'page',
		exchange,
		exchangeDismissed = false,
		openStepIds,
		doneFoldOpen,
		wordsOpen: wordsOpenProp,
		decisionPages: decisionPagesProp,
		decisionFilter: decisionFilterProp = 'all',
		initialScrollTop = 0,
		onSelectView,
		onToggleLog,
		onDismissExchange,
		onToggleStep,
		onToggleDoneFold,
		onSetWordsOpen,
		onSetDecisionPages,
		onSetDecisionFilter,
		onScrollTopChange,
		onPause,
		onStopAll,
		onResume,
		onMarkAllDone,
		onContinue,
		onUpdatePolicy,
		onRunCheck,
		onReserve,
		onOpenThread,
		onOpenThreadSide,
		sideThreadId,
		onOpenLeadLog,
		onOpenProof,
		onOpenChanges,
		onEditGoal,
		onOpenFile,
		onOutsideLink,
		onOpenLink
	}: {
		goal: Goal;
		title?: string;
		threads: readonly ThreadSummary[];
		approvals: readonly PendingApproval[];
		leadQueue?: readonly { peer_origin?: { from_thread_id?: string; from_id?: string } }[];
		accounts?: readonly AccountUsage[];
		agents?: readonly AgentOption[];
		nowMs: number;
		seenAt?: string;
		reserve?: number;
		repo?: string;
		view?: GoalViewMode;
		exchange?: Snippet;
		exchangeDismissed?: boolean;
		openStepIds?: readonly string[];
		doneFoldOpen?: boolean;
		wordsOpen?: boolean;
		decisionPages?: number;
		decisionFilter?: GoalDecisionFilter;
		initialScrollTop?: number;
		onSelectView?: (view: GoalViewMode) => void;
		onToggleLog?: () => void;
		onDismissExchange?: () => void;
		onToggleStep?: (stepId: string) => void;
		onToggleDoneFold?: (open: boolean) => void;
		onSetWordsOpen?: (open: boolean) => void;
		onSetDecisionPages?: (pages: number) => void;
		onSetDecisionFilter?: (filter: GoalDecisionFilter) => void;
		onScrollTopChange?: (top: number) => void;
		onPause: () => Promise<unknown>;
		onStopAll?: () => Promise<unknown>;
		onResume: () => Promise<unknown>;
		onMarkAllDone: () => void;
		onContinue: () => Promise<WakeGoalResult | unknown>;
		onUpdatePolicy?: (policy: GoalPolicy) => Promise<unknown>;
		onRunCheck?: (check: GoalCheck) => Promise<unknown>;
		onReserve: (percent: number) => Promise<unknown>;
		onOpenThread: (threadId: string) => void;
		onOpenThreadSide?: (threadId: string) => void;
		sideThreadId?: string;
		onOpenLeadLog?: () => void;
		onOpenProof: (proof: Proof, view: StepView) => void;
		onOpenChanges?: () => void;
		onEditGoal?: () => void;
		onOpenFile?: (path: string) => void;
		onOutsideLink?: (href: string, event: MouseEvent) => boolean;
		onOpenLink?: (href: string, event: MouseEvent) => boolean;
	} = $props();

	let goalKey = $derived(`${goal.machine}:${goal.lead_thread_id}`);
	let title = $derived(titleProp?.trim() || goalTitle(goal));
	let mine = $derived(goalThreads(goal, threads));
	let lead = $derived(mine.find((t) => t.id === goal.lead_thread_id));
	let openThreads = $derived(mine.filter((t) => !t.settled));
	let status = $derived(goalState(goal, threads, accounts, { approvals, reserve }));
	let waiting = $derived(goalWaiting(goal, threads, approvals));
	let newlyDone = $derived(goal.steps.filter((s) => isNewlyDone(s, seenAt)).length);
	let toOpen = $derived(goalOpens(goal, 12, repo ? { repo } : undefined));
	let tested = $derived(goal.finished_at ? (goal.tested?.trim() ?? '') : '');
	let leftOut = $derived(goal.finished_at ? (goal.left_out?.trim() ?? '') : '');

	let views = $derived(
		goal.steps.map((s) =>
			stepView(
				mine.length > 0 || goal.runtime ? s : { ...s, thread_id: undefined },
				mine,
				approvals,
				goal.machine,
				{
					reportsFrom: reportsWaiting(leadQueue),
					repo,
					runtime: goal.runtime
				}
			)
		)
	);

	let hasWait = $derived(waiting.approvals.length + waiting.asking.length + waiting.failed.length > 0);
	let hasSide = $derived(goal.decisions.length > 0);

	// ---- Bar status mark & Overview/Log switcher: avoid duplicating spinners when Overview already shows a live mark.
	let hasVisibleWorkingMark = $derived(
		view === 'page' &&
			(views.some((v) => v.look === 'working' || v.look === 'doing') ||
				(views.length === 0 && !hasWait && !hasSide && status.kind === 'working' && Boolean(lead?.status_line?.trim())))
	);
	let barMark = $derived(
		status.kind === 'finished' || (status.kind === 'working' && hasVisibleWorkingMark)
			? 'none'
			: goalMark(status)
	);

	const viewOptions: readonly SegmentedOption<GoalViewMode>[] = [
		{ value: 'page', label: 'Overview' },
		{ value: 'log', label: 'Log' }
	];

	let hasCodeProofs = $derived(
		views.some((v) => v.proof?.kind === 'commit' || v.proof?.kind === 'file')
	);

	function selectView(next: GoalViewMode): void {
		if (next === view) return;
		if (onSelectView) {
			onSelectView(next);
			return;
		}
		onToggleLog?.();
	}

	function openThreadDefault(threadId: string): void {
		if (onOpenThreadSide) onOpenThreadSide(threadId);
		else onOpenThread(threadId);
	}

	// Right-click menus. Each needs two rows to open: with no side pane a thread has one way to open.

	function threadContextMenu(threadId: string): ContextMenuInput[] | null {
		return menuOrNull([
			onOpenThreadSide && {
				type: 'item',
				id: 'open-split',
				label: 'Open in split',
				icon: 'thread-side',
				run: () => onOpenThreadSide(threadId)
			},
			{
				type: 'item',
				id: 'open-centre',
				label: 'Open in the centre',
				icon: 'promote',
				run: () => onOpenThread(threadId)
			}
		]);
	}

	function fileContextMenu(path: string): ContextMenuInput[] | null {
		if (!path) return null;
		return menuOrNull([
			onOpenFile && {
				type: 'item',
				id: 'open-file',
				label: 'Open',
				icon: 'file',
				run: () => onOpenFile(path)
			},
			{
				type: 'item',
				id: 'copy-path',
				label: 'Copy path',
				icon: 'copy',
				run: () => copyToClipboard(path, 'Path copied')
			}
		]);
	}

	/** A link the lead gave. `keepList`: the row sits in the open list of links, which stays open. */
	function linkContextMenu(href: string, keepList = false): ContextMenuInput[] | null {
		if (!href) return null;
		if (!keepList) linksMenuWhere = null;
		return [
			{
				type: 'item',
				id: 'open-link',
				label: 'Open link',
				icon: 'external',
				run: () => {
					linksMenuWhere = null;
					if (!onOpenLink?.(href, new MouseEvent('click')) && typeof window !== 'undefined') {
						window.open(href, '_blank', 'noopener,noreferrer');
					}
				}
			},
			{
				type: 'item',
				id: 'copy-link',
				label: 'Copy link',
				icon: 'link',
				run: () => {
					linksMenuWhere = null;
					copyToClipboard(href, 'Link copied');
				}
			}
		];
	}

	let leadModelBadge = $derived(formatThreadModelBadge(lead, agents));

	// ---- Mutually-exclusive hero disclosures (Context | Prompt | Completion notes)
	type HeroDisclosure = 'context' | 'prompt' | 'notes';
	let localWordsOpen = $state(false);
	let activeLocalDisclosure = $state<'context' | 'notes' | null>(null);
	let wordsOpen = $derived(wordsOpenProp ?? localWordsOpen);

	function setWordsOpen(next: boolean): void {
		localWordsOpen = next;
		onSetWordsOpen?.(next);
	}

	let prevWordsOpenProp: boolean | undefined;
	$effect(() => {
		const next = wordsOpenProp;
		if (next === true && prevWordsOpenProp !== true) {
			activeLocalDisclosure = null;
		}
		prevWordsOpenProp = next;
	});

	let hasPromptText = $derived(Boolean(goal.text.trim()));
	let hasOutcomeText = $derived(Boolean(goal.now.trim()));
	let showPromptAsFallbackSummary = $derived(
		hasPromptText && !hasOutcomeText && views.length === 0
	);
	let canTogglePrompt = $derived(hasPromptText && !showPromptAsFallbackSummary);

	// ---- Decided (with All | You | Agent filter when mixed)
	let localDecisionPages = $state(0);
	let localDecisionFilter = $state<GoalDecisionFilter>('all');
	let decisionPages = $derived(decisionPagesProp ?? localDecisionPages);
	let activeDecisionFilter = $derived<GoalDecisionFilter>(
		onSetDecisionFilter ? decisionFilterProp : localDecisionFilter
	);

	let hasYouDecisions = $derived(goal.decisions.some((d) => d.by === 'you'));
	let hasAgentDecisions = $derived(goal.decisions.some((d) => d.by !== 'you'));
	let hasMixedDecisions = $derived(hasYouDecisions && hasAgentDecisions);

	const decisionFilterOptions: readonly SegmentedOption<GoalDecisionFilter>[] = [
		{ value: 'all', label: 'All' },
		{ value: 'you', label: 'You' },
		{ value: 'agent', label: 'Agent' }
	];

	let filteredDecisions = $derived.by(() => {
		if (!hasMixedDecisions || activeDecisionFilter === 'all') return goal.decisions;
		if (activeDecisionFilter === 'you') return goal.decisions.filter((d) => d.by === 'you');
		return goal.decisions.filter((d) => d.by !== 'you');
	});

	let decided = $derived(decisionWindow(filteredDecisions, seenAt, { pages: decisionPages }));
	let freshDecisions = $derived(decided.shown.filter((d) => isNewDecision(d, seenAt)));
	let olderDecisions = $derived(decided.shown.filter((d) => !isNewDecision(d, seenAt)));

	function setDecisionFilter(next: GoalDecisionFilter): void {
		if (onSetDecisionFilter) onSetDecisionFilter(next);
		else {
			localDecisionFilter = next;
			localDecisionPages = 0;
		}
	}

	function showMoreDecisions(): void {
		const next = decisionPages + 1;
		if (onSetDecisionPages) onSetDecisionPages(next);
		else localDecisionPages = next;
	}

	// ---- Context attachment hydration & lightbox state
	let hydratedAttachments = $state<Record<string, AttachmentRef>>({});
	let failedAttKeys = $state<Record<string, boolean>>({});
	let loadedImageDims = $state<Record<string, { w: number; h: number }>>({});
	let lightboxOpen = $state(false);
	let lightboxIndex = $state(0);

	// ---- Per-goal reset for purely transient disclosures & scroll restoration
	let keepOpen = $state(false);
	let replyExpanded = $state(false);
	let decidedOpen = $state(true);
	let linksMenuWhere = $state<'bar' | 'hero' | null>(null);
	let barLinksEl = $state<HTMLElement | undefined>(undefined);
	let heroLinksEl = $state<HTMLElement | undefined>(undefined);
	let shownKey = '';
	$effect(() => {
		const key = goalKey;
		if (key === shownKey) return;
		shownKey = key;
		if (wordsOpenProp === undefined) localWordsOpen = false;
		if (decisionPagesProp === undefined) localDecisionPages = 0;
		if (!onSetDecisionFilter) localDecisionFilter = 'all';
		keepOpen = false;
		replyExpanded = false;
		activeLocalDisclosure = null;
		decidedOpen = true;
		linksMenuWhere = null;
		hydratedAttachments = {};
		failedAttKeys = {};
		loadedImageDims = {};
		lightboxOpen = false;
		lightboxIndex = 0;
		focusOnOpen = true;
	});

	let activePolicyCount = $derived.by(() => {
		const p = goal.policy;
		if (!p) return 0;
		return (
			(p.block_browser_bridge ? 1 : 0) +
			(p.block_git_push ? 1 : 0) +
			(p.worktrees_only ? 1 : 0) +
			(p.base_branch?.trim() ? 1 : 0)
		);
	});
	let contextCount = $derived(countGoalContextItems(goal.context) + activePolicyCount);
	let workerPoolEntries = $derived(workersToPoolEntries(goal.workers, agents));
	let hasContextPanel = $derived(
		contextCount > 0 || workerPoolEntries.length > 0 || (!goal.finished_at && Boolean(onUpdatePolicy))
	);
	let hasCompletionNotes = $derived(Boolean(tested || leftOut));
	let hasContextSpecRows = $derived(
		Boolean(
			(goal.context?.attachments?.length ?? 0) > 0 ||
				(goal.context?.skills?.length ?? 0) > 0 ||
				(goal.context?.files?.length ?? 0) > 0 ||
				(goal.context?.thread_ids?.length ?? 0) > 0 ||
				workerPoolEntries.length > 0 ||
				activePolicyCount > 0 ||
				Boolean(onUpdatePolicy)
		)
	);
	let checks = $derived(goal.checks ?? []);

	let activeDisclosure = $derived.by<HeroDisclosure | null>(() => {
		if (activeLocalDisclosure === 'context' && hasContextPanel) return 'context';
		if (activeLocalDisclosure === 'notes' && hasCompletionNotes) return 'notes';
		if (canTogglePrompt && wordsOpen) return 'prompt';
		return null;
	});

	function toggleDisclosure(which: HeroDisclosure): void {
		if (which === 'prompt') {
			const next = activeDisclosure !== 'prompt';
			activeLocalDisclosure = null;
			setWordsOpen(next);
			return;
		}
		if (activeDisclosure === which) {
			activeLocalDisclosure = null;
			if (wordsOpen) setWordsOpen(false);
			return;
		}
		activeLocalDisclosure = which;
		if (wordsOpen) setWordsOpen(false);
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

	function attachmentKey(att: AttachmentRef, idx: number): string {
		return att.id || att.path || att.url || `${att.name}-${idx}`;
	}

	function isSafeDirectImageSrc(url: string): boolean {
		const lower = url.trim().toLowerCase();
		return lower.startsWith('blob:') || lower.startsWith('data:') || lower.startsWith('https:');
	}

	function resolveRenderableImageSrc(att: AttachmentRef): string {
		const raw = att.preview_url || att.url || att.data_url || '';
		if (!raw) return '';
		if (api.needsAttachmentHydration?.()) {
			return isSafeDirectImageSrc(raw) ? raw : '';
		}
		return raw;
	}

	function formatAttachmentBytes(bytes?: number): string {
		if (!bytes || bytes <= 0) return '';
		if (bytes < 1024) return `${bytes} B`;
		if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
		return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
	}

	function formatAttachmentMeta(att: AttachmentRef): string {
		const parts: string[] = [];
		if (att.width && att.height) {
			parts.push(`${att.width}×${att.height}`);
		}
		const sz = formatAttachmentBytes(att.size_bytes ?? att.size);
		if (sz) parts.push(sz);
		if (parts.length > 0) return parts.join(' · ');
		const mimeSub = (att.mime ?? '').split('/')[1]?.split(';')[0]?.trim();
		if (mimeSub && mimeSub.length <= 8) return mimeSub.toUpperCase();
		const ext = att.name.includes('.') ? att.name.split('.').pop()?.trim() : '';
		if (ext && ext.length <= 6) return ext.toUpperCase();
		return '';
	}

	function recordImageDims(key: string, target: EventTarget | null): void {
		if (
			target instanceof HTMLImageElement &&
			target.naturalWidth > 0 &&
			target.naturalHeight > 0 &&
			!loadedImageDims[key]
		) {
			loadedImageDims = {
				...loadedImageDims,
				[key]: { w: target.naturalWidth, h: target.naturalHeight }
			};
		}
	}

	function markAttachmentFailed(failKey: string): void {
		if (failedAttKeys[failKey]) return;
		failedAttKeys = { ...failedAttKeys, [failKey]: true };
	}

	let resolvedContextAttachments = $derived(
		(goal.context?.attachments ?? []).map((att, idx) => {
			const key = attachmentKey(att, idx);
			const base = hydratedAttachments[key] ?? att;
			const dims = loadedImageDims[key];
			if (dims && (!base.width || !base.height)) {
				return { ...base, width: dims.w, height: dims.h };
			}
			return base;
		})
	);

	let contextImageAttachments = $derived(resolvedContextAttachments.filter(isImageAttachment));

	$effect(() => {
		if (activeDisclosure !== 'context' && !lightboxOpen) return;
		if (!api.needsAttachmentHydration?.()) return;
		const list = goal.context?.attachments ?? [];
		if (list.length === 0) return;
		const machine = goal.machine;
		let cancelled = false;
		for (let idx = 0; idx < list.length; idx++) {
			const att = list[idx];
			if (!isImageAttachment(att)) continue;
			const key = attachmentKey(att, idx);
			const existing = hydratedAttachments[key] ?? att;
			if (resolveRenderableImageSrc(existing)) continue;
			void api
				.hydrateHostedAttachment(machine, att)
				.then((hydrated) => {
					if (cancelled) return;
					if (hydrated.preview_url && hydrated.preview_url !== att.preview_url) {
						hydratedAttachments = { ...hydratedAttachments, [key]: hydrated };
					}
				})
				.catch(() => {});
		}
		return () => {
			cancelled = true;
		};
	});

	function openContextLightbox(clicked: AttachmentRef): void {
		if (contextImageAttachments.length === 0) return;
		const idx = contextImageAttachments.findIndex((a) =>
			a.id && clicked.id
				? a.id === clicked.id
				: a.path && clicked.path
					? a.path === clicked.path
					: a.name === clicked.name
		);
		lightboxIndex = idx >= 0 ? idx : 0;
		lightboxOpen = true;
	}

	function handleContextFileDownload(e: MouseEvent, att: AttachmentRef): void {
		if (!api.needsAttachmentHydration?.()) return;
		const rawUrl = att.url || att.preview_url || '';
		const lower = rawUrl.trim().toLowerCase();
		if (lower.startsWith('blob:') || lower.startsWith('data:')) return;
		if (!rawUrl.startsWith('/api/v1/')) return;
		e.preventDefault();
		void api.downloadHostedAttachment(goal.machine, att).catch((err) => {
			toast.error(formatWorkspaceError(err, `Could not download ${att.name}`));
		});
	}

	function refThreadTitle(tid: string): string {
		const found = threads.find((t) => t.machine === goal.machine && t.id === tid);
		return found?.title?.trim() || tid;
	}

	$effect(() => {
		const where = linksMenuWhere;
		if (!where || typeof window === 'undefined') return;
		const onPointerDown = (e: PointerEvent) => {
			const host = where === 'bar' ? barLinksEl : heroLinksEl;
			if (!host || !host.contains(e.target as Node)) {
				linksMenuWhere = null;
			}
		};
		const onKeyDown = (e: KeyboardEvent) => {
			if (e.key === 'Escape') {
				linksMenuWhere = null;
			}
		};
		window.addEventListener('pointerdown', onPointerDown, true);
		window.addEventListener('keydown', onKeyDown);
		return () => {
			window.removeEventListener('pointerdown', onPointerDown, true);
			window.removeEventListener('keydown', onKeyDown);
		};
	});

	function linkIconName(kind: GoalOpen['kind']): 'globe' | 'git-pr' | 'external' {
		return kind === 'page' ? 'globe' : kind === 'pr' ? 'git-pr' : 'external';
	}

	function formatLinkMeta(href: string): string {
		try {
			const u = new URL(href);
			const host = u.host.replace(/^www\./, '');
			const path = u.pathname.replace(/\/+$/, '');
			return path ? `${host}${path}` : host;
		} catch {
			return href;
		}
	}

	// Restore scrollTop cleanly when opening a goal or returning from Log to Overview.
	let scrollEl = $state<HTMLElement | undefined>(undefined);
	let restoringScrollDepth = 0;
	let activeScrollGoalKey: string | null = null;
	let prevTrackedGoalKey: string | null = null;
	$effect.pre(() => {
		const nextKey = view === 'page' ? goalKey : null;
		if (nextKey === prevTrackedGoalKey) return;
		prevTrackedGoalKey = nextKey;
		activeScrollGoalKey = null;
	});
	$effect(() => {
		if (view !== 'page') {
			activeScrollGoalKey = null;
			return;
		}
		const el = scrollEl;
		if (!el) return;
		const key = goalKey;
		const target = initialScrollTop;
		let cancelled = false;
		let released = false;
		restoringScrollDepth += 1;
		const release = () => {
			if (released) return;
			released = true;
			restoringScrollDepth = Math.max(0, restoringScrollDepth - 1);
		};
		void tick().then(() => {
			if (cancelled || scrollEl !== el) {
				release();
				return;
			}
			const apply = () => {
				const max = Math.max(0, el.scrollHeight - el.clientHeight);
				el.scrollTop = Math.max(0, Math.min(max, target));
			};
			apply();
			activeScrollGoalKey = key;
			if (typeof requestAnimationFrame === 'function') {
				requestAnimationFrame(() => {
					if (!cancelled && scrollEl === el && activeScrollGoalKey === key) {
						apply();
					}
					requestAnimationFrame(release);
				});
			} else {
				queueMicrotask(release);
			}
		});
		return () => {
			cancelled = true;
			release();
		};
	});

	function handleScroll(): void {
		if (restoringScrollDepth > 0 || !scrollEl || view !== 'page' || activeScrollGoalKey !== goalKey) {
			return;
		}
		onScrollTopChange?.(scrollEl.scrollTop);
	}

	// ---- Held goal details
	let heldLine = $derived.by((): string => {
		const by = status.kind === 'held' ? status.heldBy : undefined;
		if (!by) return '';
		const name = agentName(by.agent);
		const at = formatLimitReset(by.opensAt, nowMs);
		const resets = at ? ` It resets ${/^\d/.test(at) ? `at ${at}` : at}.` : '';
		if (by.by === 'limit') return `${name} reached its limit.${resets}`;
		const used =
			by.usedPercent !== undefined
				? `${name}'s ${by.limit ?? 'limit'} is ${by.usedPercent}% used`
				: `${name} is near its limit`;
		return reserve > 0 ? `${used}, and you keep ${reserve}%.${resets}` : `${used}.${resets}`;
	});

	function fullTime(iso: string | undefined): string {
		if (!iso) return '';
		const ts = Date.parse(iso);
		return Number.isFinite(ts) ? new Date(ts).toLocaleString() : '';
	}

	let attributionMeta = $derived.by(() => {
		const age = shortAge(goal.now_at || goal.updated_at, nowMs);
		const who = leadModelBadge || (lead ? leadName(lead, { start: true }) : '');
		const ageStr = !age ? '' : age === 'now' ? 'just now' : `${age} ago`;
		if (who && ageStr) return `${who} · ${ageStr}`;
		return who || ageStr;
	});

	// ---- Pause, drain, hard stop, resume, lease-aware wake (mutually exclusive, I-2768)
	let pausing = $state(false);
	let stoppingAll = $state(false);
	let pauseMenuOpen = $state(false);
	let pauseMenuEl = $state<HTMLElement | undefined>(undefined);
	let updatingPolicy = $state(false);
	let runningCheckIds = $state<Record<string, boolean>>({});

	$effect(() => {
		if (!pauseMenuOpen || typeof window === 'undefined') return;
		const onPointerDown = (e: PointerEvent) => {
			if (!pauseMenuEl || !pauseMenuEl.contains(e.target as Node)) pauseMenuOpen = false;
		};
		const onKeyDown = (e: KeyboardEvent) => {
			if (e.key === 'Escape') pauseMenuOpen = false;
		};
		window.addEventListener('pointerdown', onPointerDown, true);
		window.addEventListener('keydown', onKeyDown);
		return () => {
			window.removeEventListener('pointerdown', onPointerDown, true);
			window.removeEventListener('keydown', onKeyDown);
		};
	});

	async function togglePause(): Promise<void> {
		if (pausing) return;
		pauseMenuOpen = false;
		pausing = true;
		try {
			await (goal.paused_at ? onResume() : onPause());
		} catch (err) {
			toast.error(
				formatWorkspaceError(err, goal.paused_at ? 'Could not resume the goal' : 'Could not pause the goal')
			);
		} finally {
			pausing = false;
		}
	}

	async function stopAllNow(): Promise<void> {
		if (!onStopAll || stoppingAll) return;
		pauseMenuOpen = false;
		stoppingAll = true;
		try {
			await onStopAll();
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not stop running turns'));
		} finally {
			stoppingAll = false;
		}
	}

	let canWake = $derived(status.kind === 'idle' && status.attention && (Boolean(lead) || Boolean(goal.runtime)));
	let isDraining = $derived(status.kind === 'draining');
	let isPaused = $derived(status.kind === 'paused' || (Boolean(goal.paused_at) && !isDraining));
	let canPause = $derived(!goal.finished_at && status.leadOpen && !canWake && !isDraining && !isPaused);
	let showSplitPause = $derived(canPause && Boolean(onStopAll) && status.working > 0);
	let continuing = $state(false);
	async function continueGoal(): Promise<void> {
		if (continuing) return;
		continuing = true;
		try {
			const res = (await onContinue()) as WakeGoalResult | undefined;
			if (res && typeof res === 'object' && 'status' in res && res.status !== 'woken' && res.message) {
				toast.info(res.message);
			}
		} catch (err) {
			toast.error(formatWorkspaceError(err, `Could not wake ${leadName(lead)}`));
		} finally {
			continuing = false;
		}
	}

	async function togglePolicyFlag(key: 'block_browser_bridge' | 'block_git_push' | 'worktrees_only'): Promise<void> {
		if (!onUpdatePolicy || updatingPolicy) return;
		updatingPolicy = true;
		const cur = goal.policy ?? {};
		const next: GoalPolicy = { ...cur, [key]: !cur[key] };
		try {
			await onUpdatePolicy(next);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not update guardrails'));
		} finally {
			updatingPolicy = false;
		}
	}

	async function rerunCheck(chk: GoalCheck): Promise<void> {
		if (!onRunCheck || runningCheckIds[chk.id]) return;
		runningCheckIds = { ...runningCheckIds, [chk.id]: true };
		try {
			await onRunCheck(chk);
		} catch (err) {
			toast.error(formatWorkspaceError(err, `Could not run ${chk.name}`));
		} finally {
			const next = { ...runningCheckIds };
			delete next[chk.id];
			runningCheckIds = next;
		}
	}

	function formatCheckDuration(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms < 1000) return `${ms}ms`;
		return `${(ms / 1000).toFixed(1)}s`;
	}

	let canMarkDone = $derived(!!goal.finished_at && openThreads.length > 0);

	// ---- Keyboard focus management for waiting approval cards
	let rootEl = $state<HTMLElement | undefined>(undefined);
	let stateEl = $state<HTMLElement | undefined>(undefined);
	let focusOnOpen = true;
	let cards = $derived(waiting.approvals.map((apr) => ({ apr, from: mine.find((t) => t.id === apr.thread_id) })));
	let cardIds = $derived(cards.map((c) => c.apr.id));

	function focusFirstCard(): boolean {
		const card = rootEl?.querySelector<HTMLElement>('[data-goal-card]');
		if (!card) return false;
		const target =
			card.querySelector<HTMLElement>('[role="radio"], input:not([disabled]):not([type="hidden"]), textarea:not([disabled])') ??
			card.querySelector<HTMLElement>('.approval-card button:not([disabled]), button:not([disabled]):not(.gp-from)') ??
			rootEl?.querySelector<HTMLElement>('#gp-wait-h');
		target?.focus();
		return true;
	}

	let lastCardIds: string[] = [];
	$effect(() => {
		const ids = cardIds;
		const prev = lastCardIds;
		lastCardIds = ids;
		void tick().then(() => {
			if (lastInput !== 'keyboard') {
				focusOnOpen = false;
				return;
			}
			if (focusOnOpen) {
				if (ids.length > 0 && focusFirstCard()) focusOnOpen = false;
				return;
			}
			const gone = prev.some((id) => !ids.includes(id));
			const lost = !document.activeElement || document.activeElement === document.body;
			if (gone && lost && !focusFirstCard()) stateEl?.focus();
		});
	});
	$effect(() => {
		void goal.lead_thread_id;
		const timer = setTimeout(() => (focusOnOpen = false), 1500);
		return () => clearTimeout(timer);
	});

	let hasHeroPrimaryActions = $derived(Boolean(toOpen.length > 0 || (hasCodeProofs && onOpenChanges)));
	let hasHeroDisclosures = $derived(Boolean(hasContextPanel || canTogglePrompt || hasCompletionNotes));
	let hasHeroActions = $derived(
		Boolean(hasHeroPrimaryActions || hasHeroDisclosures || canMarkDone)
	);
	let showSwitcher = $derived(Boolean(onSelectView || onToggleLog));
</script>

{#snippet threadRow(t: ThreadSummary, tone: 'wait' | 'fail')}
	{@const badge = formatThreadModelBadge(t, agents)}
	<li
		class="gp-ask"
		use:contextMenuTarget={{ label: 'Thread actions', build: () => threadContextMenu(t.id) }}
	>
		<span class="gp-ask-mark"><StepMark look={tone === 'wait' ? 'waiting' : 'failed'} /></span>
		<div class="gp-ask-main">
			<div class="gp-ask-head">
				<p class="gp-ask-title">{t.title}</p>
				{#if badge}
					<span class="gp-inline-model">{badge}</span>
				{/if}
			</div>
			<p class="gp-ask-sub" data-tone={tone}>
				{#if tone === 'fail'}
					{t.last_error?.trim() || 'Its last turn failed.'}
				{:else}
					Asked {spokenAge(t.updated_at, nowMs)}
				{/if}
			</p>
		</div>
		<button
			type="button"
			class="gp-secondary-btn ws-btn-sm ws-interactive"
			onclick={() => openThreadDefault(t.id)}
			ondblclick={() => onOpenThread(t.id)}
		>
			Open
		</button>
	</li>
{/snippet}

{#snippet unifiedLinks(where: 'bar' | 'hero', primary: boolean)}
	{#if toOpen.length === 1}
		{@const item = toOpen[0]}
		<div class="gp-link-split" class:is-primary={primary} data-testid="goal-link-split">
			<!-- eslint-disable svelte/no-navigation-without-resolve -- an address the lead gave, outside this app -->
			<a
				class="gp-link-single ws-interactive"
				href={item.href}
				target="_blank"
				rel="noopener noreferrer"
				title={item.href}
				data-testid="goal-open"
				use:contextMenuTarget={{
					label: 'Link actions',
					build: () => linkContextMenu(item.href)
				}}
				onclick={(e) => {
					if (onOpenLink?.(item.href, e)) e.preventDefault();
				}}
			>
				<Icons name={linkIconName(item.kind)} size={13} />
				<span class="gp-open-text">{item.label}</span>
			</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		</div>
	{:else if toOpen.length > 1}
		{@const first = toOpen[0]}
		{@const isOpen = linksMenuWhere === where}
		<div
			class="gp-link-split"
			class:is-primary={primary}
			class:is-open={isOpen}
			data-testid="goal-link-split"
		>
			<!-- eslint-disable svelte/no-navigation-without-resolve -- an address the lead gave, outside this app -->
			<a
				class="gp-link-main ws-interactive"
				href={first.href}
				target="_blank"
				rel="noopener noreferrer"
				title={first.href}
				data-testid="goal-open"
				use:contextMenuTarget={{
					label: 'Link actions',
					build: () => linkContextMenu(first.href)
				}}
				onclick={(e) => {
					linksMenuWhere = null;
					if (onOpenLink?.(first.href, e)) e.preventDefault();
				}}
			>
				<Icons name={linkIconName(first.kind)} size={13} />
				<span class="gp-open-text">{first.label}</span>
			</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
			<button
				type="button"
				class="gp-link-caret ws-interactive"
				aria-haspopup="menu"
				aria-expanded={isOpen}
				aria-label={`Show all ${toOpen.length} links`}
				title={`All ${toOpen.length} links`}
				data-testid="goal-link-dropdown-toggle"
				onclick={() => (linksMenuWhere = isOpen ? null : where)}
			>
				<Icons name="chevron-down" size={12} />
			</button>
			{#if isOpen}
				<div
					class="gp-link-menu"
					class:is-left={where === 'hero'}
					role="menu"
					aria-label="Goal links"
					data-testid="goal-link-dropdown-menu"
				>
					{#each toOpen as item (item.href)}
						<div class="gp-link-row">
							<!-- eslint-disable svelte/no-navigation-without-resolve -- an address the lead gave, outside this app -->
							<a
								class="gp-link-item ws-interactive"
								role="menuitem"
								href={item.href}
								target="_blank"
								rel="noopener noreferrer"
								title={item.href}
								data-testid="goal-link-item"
								use:contextMenuTarget={{
									label: 'Link actions',
									build: () => linkContextMenu(item.href, true)
								}}
								onclick={(e) => {
									linksMenuWhere = null;
									if (onOpenLink?.(item.href, e)) e.preventDefault();
								}}
							>
								<span class="gp-link-item-icon" aria-hidden="true">
									<Icons name={linkIconName(item.kind)} size={12} />
								</span>
								<span class="gp-link-item-body">
									<span class="gp-link-item-label">{item.label}</span>
									<span class="gp-link-item-meta">{formatLinkMeta(item.href)}</span>
								</span>
							</a>
							<a
								class="gp-link-item-ext ws-interactive"
								href={item.href}
								target="_blank"
								rel="noopener noreferrer"
								title={`Open ${item.label} in new window`}
								aria-label={`Open ${item.label} in new window`}
								data-testid="goal-link-item-external"
								onclick={(e) => {
									e.stopPropagation();
									linksMenuWhere = null;
								}}
							>
								<Icons name="external" size={11} />
							</a>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						</div>
					{/each}
				</div>
			{/if}
		</div>
	{/if}
{/snippet}

<section
	class="gp"
	aria-label={`Goal: ${title}`}
	data-testid="goal-panel"
	data-state={status.kind}
	data-view={view}
	bind:this={rootEl}
>
	{#if view !== 'page'}
		<h2 class="hk-sr">{title}</h2>
	{/if}

	<!-- Quiet 42px sticky utility bar: status & secondary view/lifecycle controls -->
	<header class="gp-bar">
		<div class="gp-frame gp-bar-inner">
			<div class="gp-bar-left">
				<p
					class="gp-state"
					data-testid="goal-state"
					data-kind={status.kind}
					data-attention={status.attention ? 'true' : undefined}
					tabindex="-1"
					bind:this={stateEl}
				>
					{#if status.kind === 'idle' && status.attention}
						<StepMark look="stalled" />
					{:else if barMark !== 'none' && barMark !== 'waiting'}
						<StepMark look={barMark} />
					{/if}
					<span class="gp-state-label">{status.label}</span>
				</p>
				{#if attributionMeta}
					<span class="gp-bar-meta" title={fullTime(goal.now_at || goal.updated_at)}>
						{attributionMeta}
					</span>
				{/if}
			</div>

			<div class="gp-bar-right">
				{#if view === 'log' && toOpen.length > 0}
					<div class="gp-open-wide" bind:this={barLinksEl}>
						{@render unifiedLinks('bar', false)}
					</div>
				{/if}

				{#if canWake}
					<button
						type="button"
						class="gp-ghost-btn ws-interactive"
						aria-disabled={continuing}
						data-testid="goal-continue"
						title={`Wake ${leadName(lead)} to continue this goal`}
						onclick={() => void continueGoal()}
					>
						<Icons name="play" size={11} />
						<span>Wake lead</span>
					</button>
				{:else if isDraining}
					<button
						type="button"
						class="gp-ghost-btn gp-ghost-primary ws-interactive"
						aria-disabled={pausing}
						data-testid="goal-pause"
						onclick={() => void togglePause()}
					>
						<Icons name="play" size={11} />
						<span>Resume</span>
					</button>
					{#if onStopAll}
						<button
							type="button"
							class="gp-ghost-btn gp-ghost-danger ws-interactive"
							aria-disabled={stoppingAll}
							data-testid="goal-stop-all"
							onclick={() => void stopAllNow()}
						>
							<Icons name="stop" size={11} />
							<span>Stop now</span>
						</button>
					{/if}
				{:else if isPaused && !goal.finished_at && status.leadOpen}
					<button
						type="button"
						class="gp-ghost-btn ws-interactive"
						aria-disabled={pausing}
						data-testid="goal-pause"
						onclick={() => void togglePause()}
					>
						<Icons name="play" size={11} />
						<span>Resume</span>
					</button>
				{:else if showSplitPause}
					<div class="gp-pause-split" bind:this={pauseMenuEl}>
						<button
							type="button"
							class="gp-ghost-btn gp-pause-main ws-interactive"
							aria-disabled={pausing}
							data-testid="goal-pause"
							title="Pause after active turns finish"
							onclick={() => void togglePause()}
						>
							<Icons name="pause" size={11} />
							<span>Pause</span>
						</button>
						<button
							type="button"
							class="gp-ghost-btn gp-pause-caret ws-interactive"
							aria-haspopup="menu"
							aria-expanded={pauseMenuOpen}
							aria-label="More pause options"
							data-testid="goal-pause-menu-toggle"
							onclick={() => (pauseMenuOpen = !pauseMenuOpen)}
						>
							<Icons name="chevron-down" size={11} />
						</button>
						{#if pauseMenuOpen}
							<div class="gp-link-menu gp-pause-menu" role="menu" aria-label="Pause options" data-testid="goal-pause-menu">
								<button
									type="button"
									class="gp-pause-item ws-interactive"
									role="menuitem"
									onclick={() => void togglePause()}
								>
									<span class="gp-link-item-label">Drain</span>
									<span class="gp-link-item-meta">Let active turns finish, hold new ones</span>
								</button>
								<button
									type="button"
									class="gp-pause-item is-danger ws-interactive"
									role="menuitem"
									data-testid="goal-stop-all"
									onclick={() => void stopAllNow()}
								>
									<span class="gp-link-item-label">Stop all now</span>
									<span class="gp-link-item-meta">Cancel every running turn in this goal</span>
								</button>
							</div>
						{/if}
					</div>
				{:else if canPause}
					<button
						type="button"
						class="gp-ghost-btn ws-interactive"
						aria-disabled={pausing}
						data-testid="goal-pause"
						onclick={() => void togglePause()}
					>
						<Icons name="pause" size={11} />
						<span>Pause</span>
					</button>
				{:else if canMarkDone}
					<button
						type="button"
						class="gp-ghost-btn gp-mark-done-bar ws-interactive"
						data-testid="goal-mark-done"
						onclick={onMarkAllDone}
					>
						<span>Mark all done</span>
					</button>
				{/if}

				{#if showSwitcher}
					<div class="gp-view-switch" data-testid="goal-view-switch">
						<SegmentedControl
							options={viewOptions}
							value={view}
							ariaLabel="Goal view"
							size="sm"
							onchange={(v) => selectView(v)}
						/>
					</div>
				{/if}
			</div>
		</div>
	</header>

	<!-- Overview: ONE unified vertical scroll container with clear Hero -> Steps -> Decisions hierarchy -->
	{#if view === 'page'}
		<div class="gp-scroll ws-scroll" bind:this={scrollEl} onscroll={handleScroll}>
			<div class="gp-frame gp-body">
				<header class="gp-hero">
					<h2 class="gp-hero-title" data-testid="goal-hero-title">{title}</h2>

					{#if heldLine}
						<p class="gp-held" data-testid="goal-held">
							<span>{heldLine}</span>
							<button
								type="button"
								class="gp-inline ws-interactive"
								aria-expanded={keepOpen}
								aria-controls="gp-keep"
								onclick={() => (keepOpen = !keepOpen)}
							>
								Change
							</button>
						</p>
						{#if keepOpen}
							<div class="gp-keep" id="gp-keep"><KeepForMe {reserve} {onReserve} /></div>
						{/if}
					{/if}

					{#if hasOutcomeText}
						<p class="gp-outcome" data-testid="goal-now">
							<GoalText text={goal.now.trim()} {onOutsideLink} />
						</p>
					{:else if showPromptAsFallbackSummary}
						<p class="gp-outcome" data-testid="goal-text">
							<GoalText text={goal.text.trim()} {onOutsideLink} />
						</p>
					{/if}

					{#if hasHeroActions}
						<div class="gp-hero-actions" data-testid="goal-result">
							{#if hasHeroPrimaryActions || canMarkDone}
								<div class="gp-hero-primary" class:has-desktop-primary={hasHeroPrimaryActions}>
									{#if toOpen.length > 0}
										<div class="gp-hero-cta" bind:this={heroLinksEl}>
											{@render unifiedLinks('hero', true)}
										</div>
									{/if}

									{#if hasCodeProofs && onOpenChanges}
										<button
											type="button"
											class="gp-ghost-btn ws-interactive"
											data-testid="goal-all-changes"
											onclick={onOpenChanges}
										>
											<Icons name="diff" size={12} />
											<span>All changes</span>
										</button>
									{/if}

									{#if canMarkDone}
										<button
											type="button"
											class="gp-ghost-btn gp-mark-done-inline ws-interactive"
											onclick={onMarkAllDone}
										>
											<span>Mark all done</span>
										</button>
									{/if}
								</div>
							{/if}

							{#if hasHeroPrimaryActions && hasHeroDisclosures}
								<span class="gp-actions-sep" aria-hidden="true"></span>
							{/if}

							{#if hasHeroDisclosures}
								<div class="gp-disc-group" role="group" aria-label="Goal details">
									{#if hasContextPanel}
										<button
											type="button"
											class="gp-ghost-btn ws-interactive"
											aria-expanded={activeDisclosure === 'context'}
											aria-controls="gp-context-card"
											data-testid="goal-context-toggle"
											onclick={() => toggleDisclosure('context')}
										>
											<span>Context</span>
											{#if contextCount > 0}
												<span class="gp-ghost-count ws-tabular">{contextCount}</span>
											{/if}
											<span class="gp-chev" class:is-open={activeDisclosure === 'context'} aria-hidden="true">
												<Icons name="chevron-right" size={11} />
											</span>
										</button>
									{/if}

									{#if canTogglePrompt}
										<button
											type="button"
											class="gp-ghost-btn ws-interactive"
											aria-expanded={activeDisclosure === 'prompt'}
											aria-controls="gp-prompt-card"
											data-testid="goal-prompt-toggle"
											onclick={() => toggleDisclosure('prompt')}
										>
											<span>Prompt</span>
											<span class="gp-chev" class:is-open={activeDisclosure === 'prompt'} aria-hidden="true">
												<Icons name="chevron-right" size={11} />
											</span>
										</button>
									{/if}

									{#if hasCompletionNotes}
										<button
											type="button"
											class="gp-ghost-btn ws-interactive"
											aria-expanded={activeDisclosure === 'notes'}
											aria-controls="gp-completion-notes"
											data-testid="goal-completion-notes-toggle"
											onclick={() => toggleDisclosure('notes')}
										>
											<span>Completion notes</span>
											<span class="gp-chev" class:is-open={activeDisclosure === 'notes'} aria-hidden="true">
												<Icons name="chevron-right" size={11} />
											</span>
										</button>
									{/if}
								</div>
							{/if}
						</div>
					{/if}

					{#if activeDisclosure === 'context'}
						<div class="gp-disclosure gp-ctx-card" id="gp-context-card" data-testid="goal-context-card">
							<div class="gp-ctx-head">
								<span class="gp-ctx-title">Shared with lead and workers</span>
								{#if onEditGoal}
									<button
										type="button"
										class="gp-ctx-edit ws-interactive"
										data-testid="goal-context-edit"
										onclick={onEditGoal}
									>
										<Icons name="edit" size={11} />
										<span>Edit</span>
									</button>
								{/if}
							</div>

							{#if goal.context?.instructions?.trim()}
								<p class="gp-disclosure-text">{goal.context.instructions.trim()}</p>
							{/if}

							{#if hasContextSpecRows}
								<div class="gp-ctx-rows" class:has-divider={Boolean(goal.context?.instructions?.trim())}>
									{#if resolvedContextAttachments.length > 0}
										<div class="gp-ctx-row">
											<span class="gp-ctx-label">Files</span>
											<div class="gp-ctx-chips gp-ctx-files">
												{#each resolvedContextAttachments as att, idx (attachmentKey(att, idx))}
													{@const key = attachmentKey(att, idx)}
													{#if isImageAttachment(att)}
														{@const imgSrc = resolveRenderableImageSrc(att)}
														{@const failKey = `${key}\0${imgSrc}`}
														{@const meta = formatAttachmentMeta(att)}
														<button
															type="button"
															class="gp-media-card ws-interactive"
															title={`Preview ${att.name}`}
															data-testid="goal-context-image"
															onclick={() => openContextLightbox(att)}
														>
															<span class="gp-media-thumb-wrap">
																{#if imgSrc && !failedAttKeys[failKey]}
																	<img
																		class="gp-media-thumb"
																		src={imgSrc}
																		alt={att.name}
																		onload={(e) => recordImageDims(key, e.currentTarget)}
																		onerror={() => markAttachmentFailed(failKey)}
																	/>
																{:else}
																	<Icons name="image" size={14} />
																{/if}
															</span>
															<span class="gp-media-body">
																<span class="gp-media-name">{att.name}</span>
																{#if meta}
																	<span class="gp-media-meta ws-tabular">{meta}</span>
																{/if}
															</span>
															<span class="gp-media-expand" aria-hidden="true">
																<Icons name="maximize" size={12} />
															</span>
														</button>
													{:else}
														{@const fileHref = att.url || att.preview_url || att.data_url || ''}
														{@const fileSize = formatAttachmentBytes(att.size_bytes ?? att.size)}
														{#if att.path && onOpenFile}
															<button
																type="button"
																class="gp-ctx-chip is-btn ws-interactive"
																title={`Open ${att.path}`}
																data-testid="goal-context-file"
																use:contextMenuTarget={{
																	label: 'File actions',
																	build: () => fileContextMenu(att.path ?? '')
																}}
																onclick={() => onOpenFile?.(att.path!)}
															>
																<span class="gp-ctx-chip-icon" aria-hidden="true">
																	<Icons name="paperclip" size={12} />
																</span>
																<span class="gp-ctx-chip-text">{att.name}</span>
																{#if fileSize}
																	<span class="gp-ctx-chip-meta ws-tabular">{fileSize}</span>
																{/if}
																<span class="gp-ctx-chip-trail" aria-hidden="true">
																	<Icons name="chevron-right" size={11} />
																</span>
															</button>
														{:else if fileHref}
															<!-- eslint-disable svelte/no-navigation-without-resolve -- attachment API download URL, not an app route -->
															<a
																class="gp-ctx-chip is-btn ws-interactive"
																href={fileHref}
																download={att.name}
																title={`Download ${att.name}`}
																data-testid="goal-context-file"
																onclick={(e) => handleContextFileDownload(e, att)}
															>
																<span class="gp-ctx-chip-icon" aria-hidden="true">
																	<Icons name="download" size={12} />
																</span>
																<span class="gp-ctx-chip-text">{att.name}</span>
																{#if fileSize}
																	<span class="gp-ctx-chip-meta ws-tabular">{fileSize}</span>
																{/if}
															</a>
															<!-- eslint-enable svelte/no-navigation-without-resolve -->
														{:else}
															<span
																class="gp-ctx-chip"
																title={att.path || att.name}
																data-testid="goal-context-file"
															>
																<span class="gp-ctx-chip-icon" aria-hidden="true">
																	<Icons name="paperclip" size={12} />
																</span>
																<span class="gp-ctx-chip-text">{att.name}</span>
																{#if fileSize}
																	<span class="gp-ctx-chip-meta ws-tabular">{fileSize}</span>
																{/if}
															</span>
														{/if}
													{/if}
												{/each}
											</div>
										</div>
									{/if}

									{#if (goal.context?.skills?.length ?? 0) > 0}
										<div class="gp-ctx-row">
											<span class="gp-ctx-label">Skills</span>
											<div class="gp-ctx-chips">
												{#each goal.context?.skills ?? [] as sk (sk)}
													<span class="gp-ctx-chip">
														<span class="gp-ctx-chip-icon" aria-hidden="true">
															<Icons name="dollar-skill" size={12} />
														</span>
														<span class="gp-ctx-chip-text">{sk}</span>
													</span>
												{/each}
											</div>
										</div>
									{/if}

									{#if (goal.context?.files?.length ?? 0) > 0}
										<div class="gp-ctx-row">
											<span class="gp-ctx-label">Repo</span>
											<div class="gp-ctx-chips">
												{#each goal.context?.files ?? [] as f (f)}
													{#if onOpenFile}
														<button
															type="button"
															class="gp-ctx-chip is-btn ws-interactive"
															title={`Open ${f}`}
															use:contextMenuTarget={{
																label: 'File actions',
																build: () => fileContextMenu(f)
															}}
															onclick={() => onOpenFile?.(f)}
														>
															<span class="gp-ctx-chip-icon" aria-hidden="true">
																<Icons name="file-text" size={12} />
															</span>
															<span class="gp-ctx-chip-text gp-ctx-mono">{f}</span>
															<span class="gp-ctx-chip-trail" aria-hidden="true">
																<Icons name="chevron-right" size={11} />
															</span>
														</button>
													{:else}
														<span class="gp-ctx-chip" title={f}>
															<span class="gp-ctx-chip-icon" aria-hidden="true">
																<Icons name="file-text" size={12} />
															</span>
															<span class="gp-ctx-chip-text gp-ctx-mono">{f}</span>
														</span>
													{/if}
												{/each}
											</div>
										</div>
									{/if}

									{#if (goal.context?.thread_ids?.length ?? 0) > 0}
										<div class="gp-ctx-row">
											<span class="gp-ctx-label">Threads</span>
											<div class="gp-ctx-chips">
												{#each goal.context?.thread_ids ?? [] as tid (tid)}
													<button
														type="button"
														class="gp-ctx-chip is-btn ws-interactive"
														title={refThreadTitle(tid)}
														use:contextMenuTarget={{
															label: 'Thread actions',
															build: () => threadContextMenu(tid)
														}}
														onclick={() => openThreadDefault(tid)}
													>
														<span class="gp-ctx-chip-icon" aria-hidden="true">
															<Icons name="message" size={12} />
														</span>
														<span class="gp-ctx-chip-text">{refThreadTitle(tid)}</span>
														<span class="gp-ctx-chip-trail" aria-hidden="true">
															<Icons name="chevron-right" size={11} />
														</span>
													</button>
												{/each}
											</div>
										</div>
									{/if}

									{#if workerPoolEntries.length > 0}
										<div class="gp-ctx-row">
											<span class="gp-ctx-label">Workers</span>
											<div class="gp-ctx-chips">
												{#each workerPoolEntries as entry, idx (idx)}
													<span class="gp-ctx-chip gp-ctx-worker-chip" data-testid="goal-context-worker">
														<AgentBrandIcon kind={poolEntryBrandKind(entry)} size={14} />
														<span class="gp-ctx-chip-text">{poolEntryLabel(entry, agents)}</span>
													</span>
												{/each}
											</div>
										</div>
									{/if}

									{#if activePolicyCount > 0 || onUpdatePolicy}
										<div class="gp-ctx-row" data-testid="goal-policy-row">
											<span class="gp-ctx-label">Guardrails</span>
											<div class="gp-ctx-chips">
												{#if onUpdatePolicy}
													<button
														type="button"
														class="gp-ctx-chip is-btn ws-interactive"
														class:is-policy-on={Boolean(goal.policy?.block_browser_bridge)}
														aria-pressed={Boolean(goal.policy?.block_browser_bridge)}
														disabled={updatingPolicy}
														data-testid="goal-policy-browser"
														onclick={() => void togglePolicyFlag('block_browser_bridge')}
													>
														<span class="gp-ctx-chip-icon" aria-hidden="true">
															<Icons name={goal.policy?.block_browser_bridge ? 'check' : 'shield'} size={12} />
														</span>
														<span class="gp-ctx-chip-text">No personal Chrome bridge</span>
													</button>
													<button
														type="button"
														class="gp-ctx-chip is-btn ws-interactive"
														class:is-policy-on={Boolean(goal.policy?.block_git_push)}
														aria-pressed={Boolean(goal.policy?.block_git_push)}
														disabled={updatingPolicy}
														data-testid="goal-policy-push"
														onclick={() => void togglePolicyFlag('block_git_push')}
													>
														<span class="gp-ctx-chip-icon" aria-hidden="true">
															<Icons name={goal.policy?.block_git_push ? 'check' : 'lock'} size={12} />
														</span>
														<span class="gp-ctx-chip-text">Block git push</span>
													</button>
													<button
														type="button"
														class="gp-ctx-chip is-btn ws-interactive"
														class:is-policy-on={Boolean(goal.policy?.worktrees_only)}
														aria-pressed={Boolean(goal.policy?.worktrees_only)}
														disabled={updatingPolicy}
														data-testid="goal-policy-worktrees"
														onclick={() => void togglePolicyFlag('worktrees_only')}
													>
														<span class="gp-ctx-chip-icon" aria-hidden="true">
															<Icons name={goal.policy?.worktrees_only ? 'check' : 'git-branch'} size={12} />
														</span>
														<span class="gp-ctx-chip-text">Worktrees only</span>
													</button>
												{:else}
													{#if goal.policy?.block_browser_bridge}
														<span class="gp-ctx-chip is-policy-on">No personal Chrome bridge</span>
													{/if}
													{#if goal.policy?.block_git_push}
														<span class="gp-ctx-chip is-policy-on">Block git push</span>
													{/if}
													{#if goal.policy?.worktrees_only}
														<span class="gp-ctx-chip is-policy-on">Worktrees only</span>
													{/if}
												{/if}
												{#if goal.policy?.base_branch}
													<span class="gp-ctx-chip is-policy-on">
														<span class="gp-ctx-chip-icon" aria-hidden="true"><Icons name="git-branch" size={12} /></span>
														<span class="gp-ctx-chip-text gp-ctx-mono">base: {goal.policy.base_branch}</span>
													</span>
												{/if}
											</div>
										</div>
									{/if}
								</div>
							{/if}
						</div>
					{:else if activeDisclosure === 'prompt'}
						<div class="gp-disclosure" id="gp-prompt-card" data-testid="goal-text">
							<p class="gp-disclosure-text">
								<GoalText text={goal.text.trim()} {onOutsideLink} />
							</p>
						</div>
					{:else if activeDisclosure === 'notes'}
						<div class="gp-disclosure gp-notes-card" id="gp-completion-notes" data-testid="goal-completion-notes">
							{#if tested}
								<div class="gp-note-row">
									<span class="gp-ctx-label">Tested</span>
									<p class="gp-note-item">
										<GoalText text={tested} {onOutsideLink} />
									</p>
								</div>
							{/if}
							{#if leftOut}
								<div class="gp-note-row">
									<span class="gp-ctx-label">Left out</span>
									<p class="gp-note-item">
										<GoalText text={leftOut} {onOutsideLink} />
									</p>
								</div>
							{/if}
						</div>
					{/if}
				</header>

				<div class="gp-col">
					{#if hasWait}
						<div class="gp-wait">
							{#if waiting.approvals.length + waiting.asking.length > 0}
								<section class="gp-sec" aria-labelledby="gp-wait-h" data-testid="goal-waiting">
									<h3 class={status.kind === 'waiting' ? 'hk-sr' : 'gp-h'} id="gp-wait-h" tabindex="-1">
										Waiting on you <span class="gp-count ws-tabular">{waiting.approvals.length + waiting.asking.length}</span>
									</h3>
									{#if cards.length > 0}
										<ul class="gp-cards">
											{#each cards as { apr, from } (apr.id)}
												{@const worker = from && from.id !== goal.lead_thread_id ? from : undefined}
												<li class="gp-card" data-goal-card>
													{#if worker && apr.kind === 'questionnaire'}
														<button
															type="button"
															class="gp-from ws-interactive"
															onclick={() => openThreadDefault(worker.id)}
															ondblclick={() => onOpenThread(worker.id)}
														>
															From: {worker.title}
														</button>
													{/if}
													<ApprovalCard
														approval={apr}
														showShortcuts={false}
														source={worker ? { title: worker.title, onopen: () => openThreadDefault(worker.id) } : undefined}
													/>
												</li>
											{/each}
										</ul>
									{/if}
									{#if waiting.asking.length > 0}
										<ul class="gp-asks">
											{#each waiting.asking as t (t.id)}
												{@render threadRow(t, 'wait')}
											{/each}
										</ul>
									{/if}
								</section>
							{/if}

							{#if waiting.failed.length > 0}
								<section class="gp-sec" aria-labelledby="gp-failed-h" data-testid="goal-failed">
									<h3 class="gp-h" id="gp-failed-h">
										Stopped on an error <span class="gp-count ws-tabular">{waiting.failed.length}</span>
									</h3>
									<ul class="gp-asks">
										{#each waiting.failed as t (t.id)}
											{@render threadRow(t, 'fail')}
										{/each}
									</ul>
								</section>
							{/if}
						</div>
					{/if}

					{#if views.length > 0}
						<section class="gp-sec gp-steps" aria-labelledby="gp-steps-h">
							<h3 class="gp-h" id="gp-steps-h">
								<span>Steps</span>
								{#if newlyDone > 0}
									<span class="gp-fresh" data-testid="goal-newly-done">{newlyDone} done since you looked</span>
								{/if}
							</h3>
							<GoalSteps
								{views}
								{agents}
								defaultModelBadge={leadModelBadge}
								goalKind={status.kind}
								{nowMs}
								{seenAt}
								{openStepIds}
								{onToggleStep}
								{doneFoldOpen}
								{onToggleDoneFold}
								{onOpenThread}
								{onOpenThreadSide}
								{sideThreadId}
								onOpenLeadLog={onOpenLeadLog ?? (showSwitcher ? () => selectView('log') : undefined)}
								{onOpenProof}
								{onOutsideLink}
							/>
						</section>
					{:else if !hasWait && !hasSide}
						<section class="gp-sec gp-empty-steps">
							{#if status.kind === 'working' && lead?.status_line?.trim()}
								<div class="gp-empty-live" data-testid="goal-live-status">
									<StepMark look="working" />
									<span class="gp-empty-live-text">{lead.status_line.trim()}</span>
									{#if showSwitcher}
										<button
											type="button"
											class="gp-inline ws-interactive"
											onclick={() => selectView('log')}
										>
											View log
										</button>
									{/if}
								</div>
							{:else}
								<p class="gp-empty-note">
									No steps yet. Switch to Log to follow {leadName(lead)} live.
								</p>
							{/if}
						</section>
					{/if}

					{#if checks.length > 0}
						<section class="gp-sec gp-checks" aria-labelledby="gp-checks-h" data-testid="goal-checks">
							<h3 class="gp-h" id="gp-checks-h">
								<span>Checks</span>
								<span class="gp-count ws-tabular">{checks.length}</span>
							</h3>
							<ul class="gp-check-list">
								{#each checks as chk (chk.id)}
									{@const busy = chk.status === 'running' || Boolean(runningCheckIds[chk.id])}
									{@const dur = formatCheckDuration(chk.duration_ms)}
									<li class="gp-check-row" data-status={chk.status} data-testid="goal-check-row">
										<span class="gp-check-mark">
											<StepMark look={busy ? 'working' : chk.status === 'pass' ? 'done' : 'failed'} />
										</span>
										<div class="gp-check-main">
											<span class="gp-check-name">{chk.name}</span>
											{#if chk.summary}
												<span class="gp-check-summary" title={chk.summary}>{chk.summary}</span>
											{/if}
										</div>
										<div class="gp-check-meta ws-tabular">
											{#if !busy && chk.status === 'fail'}
												<span class="gp-check-exit">exit {chk.exit_code}</span>
											{/if}
											{#if dur}
												<span class="gp-check-dur">{dur}</span>
											{/if}
											{#if onRunCheck}
												<button
													type="button"
													class="gp-check-rerun ws-interactive"
													disabled={busy}
													title={`Re-run ${chk.command}`}
													data-testid="goal-check-rerun"
													onclick={() => void rerunCheck(chk)}
												>
													<Icons name="refresh" size={11} />
													<span>Re-run</span>
												</button>
											{/if}
										</div>
									</li>
								{/each}
							</ul>
						</section>
					{/if}

					{#if hasSide}
						<section class="gp-sec gp-decided" aria-labelledby="gp-decided-h" data-testid="goal-decided">
							<div class="gp-sec-head" class:is-collapsed={!decidedOpen}>
								<h3 class="gp-h" id="gp-decided-h">
									<button
										type="button"
										class="gp-sec-toggle ws-interactive"
										aria-expanded={decidedOpen}
										aria-controls="gp-decided-body"
										data-testid="goal-decided-toggle"
										onclick={() => (decidedOpen = !decidedOpen)}
									>
										<span class="gp-chev" class:is-open={decidedOpen} aria-hidden="true">
											<Icons name="chevron-right" size={11} />
										</span>
										<span>Decided</span>
										<span class="gp-count ws-tabular">{filteredDecisions.length}</span>
									</button>
								</h3>
								{#if decidedOpen && hasMixedDecisions}
									<SegmentedControl
										options={decisionFilterOptions}
										value={activeDecisionFilter}
										ariaLabel="Filter decisions"
										size="sm"
										onchange={(v) => setDecisionFilter(v)}
									/>
								{/if}
							</div>
							{#if decidedOpen}
								<div id="gp-decided-body">
									{#snippet decisionRow(d: (typeof decided.shown)[number])}
										{#if d.by === 'you'}
											<li class="gp-dec" data-by="you">
												<p class="gp-dec-why"><GoalText text={d.why || 'A thread asked you'} {onOutsideLink} /></p>
												<time class="gp-age ws-tabular" datetime={d.at} title={fullTime(d.at)}>{shortAge(d.at, nowMs)}</time>
												<p class="gp-dec-what gp-dec-answer">
													<span class="gp-you">You answered:</span>
													<GoalText text={d.what} {onOutsideLink} />
												</p>
											</li>
										{:else}
											<li class="gp-dec">
												<p class="gp-dec-what"><GoalText text={d.what} {onOutsideLink} /></p>
												<time class="gp-age ws-tabular" datetime={d.at} title={fullTime(d.at)}>{shortAge(d.at, nowMs)}</time>
												{#if d.why}<p class="gp-dec-why"><GoalText text={d.why} {onOutsideLink} /></p>{/if}
											</li>
										{/if}
									{/snippet}
									{#if freshDecisions.length > 0}
										<h4 class="gp-new" data-testid="goal-new">New since you looked</h4>
										<ol class="gp-decs">
											{#each freshDecisions as d (d.id)}
												{@render decisionRow(d)}
											{/each}
										</ol>
										{#if olderDecisions.length > 0}<hr class="gp-rule" />{/if}
									{/if}
									{#if olderDecisions.length > 0}
										<ol class="gp-decs">
											{#each olderDecisions as d (d.id)}
												{@render decisionRow(d)}
											{/each}
										</ol>
									{/if}
									{#if decided.more > 0}
										<button type="button" class="gp-more ws-interactive" onclick={showMoreDecisions}>
											Show {Math.min(50, decided.more)} more
										</button>
									{/if}
								</div>
							{/if}
						</section>
					{/if}
				</div>
			</div>
		</div>

		<!-- Slim dismissible latest reply strip -->
		{#if exchange && !exchangeDismissed}
			<div class="gp-reply" class:is-expanded={replyExpanded} data-testid="goal-exchange">
				<div class="gp-frame gp-reply-inner">
					<div class="gp-reply-body" class:ws-scroll={replyExpanded} class:is-faded={!replyExpanded}>
						{@render exchange()}
					</div>
					<div class="gp-reply-actions">
						<button
							type="button"
							class="gp-reply-log ws-interactive"
							aria-expanded={replyExpanded}
							onclick={() => (replyExpanded = !replyExpanded)}
						>
							{replyExpanded ? 'Less' : 'Expand'}
						</button>
						{#if showSwitcher}
							<button
								type="button"
								class="gp-reply-log ws-interactive"
								onclick={() => selectView('log')}
							>
								View in Log
							</button>
						{/if}
						{#if onDismissExchange}
							<button
								type="button"
								class="gp-reply-icon ws-interactive"
								title="Dismiss latest reply"
								aria-label="Dismiss latest reply"
								data-testid="goal-exchange-dismiss"
								onclick={onDismissExchange}
							>
								<Icons name="x" size={12} />
							</button>
						{/if}
					</div>
				</div>
			</div>
		{/if}
	{/if}

	{#if lightboxOpen && contextImageAttachments.length > 0}
		<AttachmentLightbox
			images={contextImageAttachments}
			bind:index={lightboxIndex}
			machine={goal.machine}
			onClose={() => {
				lightboxOpen = false;
			}}
		/>
	{/if}
</section>

<style>
	.gp {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		container-type: inline-size;
		container-name: goal;
	}
	/* In log view, only the slim utility bar mounts; the timeline takes all remaining height. */
	.gp[data-view='log'] {
		flex: none;
	}
	.gp-frame {
		box-sizing: border-box;
		width: 100%;
		max-width: 760px;
		margin: 0 auto;
		padding-left: 28px;
		padding-right: 28px;
	}

	/* ---- Quiet 42px sticky top utility bar */
	.gp-bar {
		position: relative;
		z-index: 10;
		flex: none;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
	}
	.gp-bar-inner {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px 12px;
		min-height: 42px;
		padding-top: 5px;
		padding-bottom: 5px;
	}
	.gp-bar-left {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		flex: 1 1 auto;
	}
	.gp-state {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 18px;
		color: var(--ws-ink-2);
		border-radius: 4px;
	}
	.gp-state[data-kind='finished'],
	.gp-state[data-kind='closed'] {
		color: var(--ws-ink-3);
	}
	.gp-state[data-kind='working'] {
		color: var(--ws-ink);
		font-weight: 600;
	}
	.gp-state[data-kind='failed'] {
		color: var(--ws-status-failed);
		font-weight: 600;
	}
	.gp-state[data-kind='draining'] {
		color: var(--ws-ink-2);
	}
	.gp-state[data-kind='idle'][data-attention='true'] {
		color: var(--ws-status-approval);
		font-weight: 600;
	}
	.gp-check-list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-direction: column;
		gap: 2px;
	}
	.gp-check-row {
		display: flex;
		align-items: center;
		gap: 10px;
		min-height: 32px;
		padding: 5px 8px;
		margin: 0 -8px;
		border-radius: var(--ws-radius-btn-sm, 6px);
	}
	.gp-check-mark {
		display: inline-flex;
		align-items: center;
		flex: none;
	}
	.gp-check-main {
		display: flex;
		align-items: baseline;
		gap: 8px;
		min-width: 0;
		flex: 1 1 auto;
	}
	.gp-check-name {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		flex: none;
	}
	.gp-check-summary {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-check-meta {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.gp-check-exit {
		color: var(--ws-status-failed);
		font-weight: 500;
	}
	.gp-check-rerun {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		cursor: pointer;
	}
	.gp-state:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gp-state-label {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-bar-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-bar-meta::before {
		content: '·';
		margin-right: 7px;
		color: var(--ws-ink-muted);
	}
	.gp-bar-right {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}
	.gp-view-switch {
		display: inline-flex;
		align-items: center;
		flex: none;
	}
	.gp-open-wide {
		display: inline-flex;
		align-items: center;
		flex: none;
	}
	.gp-open-text {
		max-width: 170px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	/* ---- Unified Link CTA: Primary high-contrast in Hero, compact bordered in Log bar */
	.gp-link-split {
		position: relative;
		display: inline-flex;
		align-items: stretch;
		height: 28px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		flex: none;
	}
	.gp-link-split.is-primary {
		height: 30px;
		border-color: transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.gp-link-single,
	.gp-link-main {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 100%;
		padding: 0 11px;
		color: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 1;
		text-decoration: none;
		white-space: nowrap;
	}
	.gp-link-single {
		border-radius: calc(var(--ws-radius-btn-sm, 6px) - 1px);
	}
	.gp-link-main {
		padding-right: 9px;
		border-radius: calc(var(--ws-radius-btn-sm, 6px) - 1px) 0 0 calc(var(--ws-radius-btn-sm, 6px) - 1px);
	}
	.gp-link-caret {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 100%;
		padding: 0;
		border: 0;
		border-left: 1px solid var(--ws-border-soft);
		border-radius: 0 calc(var(--ws-radius-btn-sm, 6px) - 1px) calc(var(--ws-radius-btn-sm, 6px) - 1px) 0;
		background: transparent;
		color: inherit;
		opacity: 0.82;
		cursor: pointer;
	}
	.gp-link-split.is-primary .gp-link-caret {
		border-left-color: var(--ws-approval-kbd-bg);
	}
	.gp-link-menu {
		position: absolute;
		top: calc(100% + 5px);
		right: 0;
		z-index: 40;
		display: flex;
		flex-direction: column;
		gap: 1px;
		min-width: 240px;
		max-width: min(340px, calc(100vw - 32px));
		padding: 4px;
		border-radius: var(--ws-radius-md, 10px);
		background: var(--ws-pop-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-pop-shadow);
	}
	.gp-link-menu.is-left {
		left: 0;
		right: auto;
	}
	.gp-link-row {
		display: flex;
		align-items: center;
		gap: 2px;
		border-radius: var(--ws-radius-btn-sm, 6px);
	}
	.gp-link-item {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		padding: 6px 8px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		color: var(--ws-ink);
		text-decoration: none;
		min-width: 0;
	}
	.gp-link-item-icon {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-2);
		flex: none;
	}
	.gp-link-item-body {
		display: flex;
		flex-direction: column;
		min-width: 0;
		flex: 1 1 auto;
		gap: 1px;
	}
	.gp-link-item-label {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 16px;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-link-item-meta {
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-link-item-ext {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		margin-right: 4px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		color: var(--ws-ink-3);
		text-decoration: none;
		opacity: 0.55;
		flex: none;
	}
	.gp-link-row:hover .gp-link-item-ext,
	.gp-link-item-ext:focus-visible {
		opacity: 1;
	}
	.gp-link-item-ext:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	/* ---- Unified single vertical scroll container */
	.gp-scroll {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
	}
	.gp-body {
		padding-bottom: 72px;
	}

	/* ---- Unmistakable Hero Focus Block */
	.gp-hero {
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding: 26px 0 22px;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gp-hero-title {
		margin: 0;
		font-size: 24px;
		font-weight: 600;
		line-height: 1.24;
		letter-spacing: -0.025em;
		color: var(--ws-ink);
		text-wrap: balance;
		overflow-wrap: anywhere;
	}
	.gp-outcome {
		margin: 0;
		max-width: 68ch;
		font-size: var(--ws-text-base);
		line-height: 1.55;
		color: var(--ws-ink-2);
		text-wrap: pretty;
		overflow-wrap: anywhere;
	}
	.gp-held {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-status-approval);
		line-height: 19px;
	}
	.gp-inline {
		margin: 0 0 0 4px;
		padding: 0 2px;
		border: 0;
		border-radius: 3px;
		background: none;
		color: var(--ws-ink);
		font: inherit;
		font-weight: 500;
		text-decoration: underline;
		text-decoration-color: var(--ws-border-hover);
		text-underline-offset: 3px;
		cursor: pointer;
	}
	.gp-keep {
		max-width: 620px;
		margin-top: 4px;
		padding-top: 10px;
		border-top: 1px solid var(--ws-hairline);
	}

	.gp-hero-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		margin-top: 4px;
	}
	.gp-hero-primary {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}
	.gp-hero-primary:not(.has-desktop-primary) {
		display: none;
	}
	.gp-disc-group {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 4px;
		min-width: 0;
	}
	.gp-hero-cta {
		display: inline-flex;
		align-items: center;
		margin-right: 4px;
		flex: none;
	}
	.gp-actions-sep {
		width: 1px;
		height: 16px;
		margin: 0 2px;
		background: var(--ws-hairline);
		flex: none;
	}

	/* ---- Ultra-receded ghost secondary actions */
	.gp-ghost-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
	}
	.gp-ghost-btn[aria-disabled='true'] {
		opacity: 0.45;
		cursor: default;
	}
	.gp-ghost-btn[aria-expanded='true'] {
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		box-shadow: inset 0 0 0 1px var(--ws-border-soft);
	}
	.gp-ghost-btn[aria-expanded='true'] .gp-chev {
		color: var(--ws-ink-2);
	}
	.gp-ghost-btn.gp-ghost-primary {
		border: 1px solid var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.gp-ghost-btn.gp-ghost-danger {
		color: var(--ws-status-failed);
	}
	.gp-pause-split {
		position: relative;
		display: inline-flex;
		align-items: stretch;
		height: 28px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		flex: none;
	}
	.gp-pause-split .gp-pause-main {
		height: 100%;
		padding: 0 8px;
		border-radius: calc(var(--ws-radius-btn-sm, 6px) - 1px) 0 0 calc(var(--ws-radius-btn-sm, 6px) - 1px);
		color: var(--ws-ink-2);
	}
	.gp-pause-split .gp-pause-caret {
		height: 100%;
		padding: 0 6px;
		border-left: 1px solid var(--ws-border-soft);
		border-radius: 0 calc(var(--ws-radius-btn-sm, 6px) - 1px) calc(var(--ws-radius-btn-sm, 6px) - 1px) 0;
		color: var(--ws-ink-3);
	}
	.gp-pause-menu {
		min-width: 230px;
	}
	.gp-pause-item {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 1px;
		width: 100%;
		padding: 7px 9px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		text-align: left;
		cursor: pointer;
	}
	.gp-pause-item.is-danger .gp-link-item-label {
		color: var(--ws-status-failed);
	}
	.gp-mark-done-inline {
		display: none;
	}

	/* ---- Single mutually-exclusive disclosure sheet (Context | Prompt | Completion notes) */
	.gp-disclosure {
		display: flex;
		flex-direction: column;
		gap: 10px;
		margin-top: 2px;
		padding: 14px 16px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md, 10px);
		background: var(--ws-disclosure-bg);
		min-width: 0;
		box-sizing: border-box;
	}
	.gp-disclosure-text,
	.gp-note-item {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 19px;
		color: var(--ws-ink-2);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.gp-note-item {
		white-space: normal;
	}
	.gp-notes-card {
		gap: 8px;
	}
	.gp-note-row {
		display: grid;
		grid-template-columns: 60px minmax(0, 1fr);
		column-gap: 10px;
		align-items: baseline;
		min-width: 0;
	}
	.gp-note-row .gp-ctx-label {
		line-height: 19px;
	}
	.gp-chev {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gp-chev.is-open {
		transform: rotate(90deg);
	}

	.gp-inline-model {
		flex: none;
		padding: 1px 6px;
		border-radius: var(--ws-radius-pill, 999px);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 450;
		line-height: 16px;
		white-space: nowrap;
	}
	.gp-ask-head {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}
	.gp-ghost-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.gp-ctx-card {
		gap: 10px;
	}
	.gp-ctx-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 24px;
	}
	.gp-ctx-title {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.gp-ctx-edit {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 24px;
		padding: 0 8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
	}
	.gp-ctx-rows {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}
	.gp-ctx-rows.has-divider {
		padding-top: 10px;
		border-top: 1px solid var(--ws-hairline);
	}
	.gp-ctx-row {
		display: grid;
		grid-template-columns: 60px minmax(0, 1fr);
		column-gap: 10px;
		align-items: start;
		min-width: 0;
	}
	.gp-ctx-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 26px;
		color: var(--ws-ink-3);
	}
	.gp-ctx-chips {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}
	.gp-ctx-chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		max-width: 100%;
		min-height: 26px;
		box-sizing: border-box;
		padding: 3px 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm, 6px);
		background: var(--hk-field);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 16px;
		text-decoration: none;
	}
	.gp-ctx-worker-chip {
		color: var(--ws-ink);
	}
	.gp-ctx-chip-icon {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		flex: none;
	}
	.gp-ctx-chip-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-ctx-chip.is-policy-on,
	.gp-ctx-chip.is-btn.is-policy-on {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		border-color: transparent;
	}
	.gp-ctx-chip.is-policy-on .gp-ctx-chip-icon,
	.gp-ctx-chip.is-btn.is-policy-on .gp-ctx-chip-icon,
	.gp-ctx-chip.is-policy-on .gp-ctx-chip-text,
	.gp-ctx-chip.is-btn.is-policy-on .gp-ctx-chip-text {
		color: var(--ws-invert-ink);
	}
	.gp-ctx-chip-meta {
		flex: none;
		color: var(--ws-ink-3);
		font-weight: 400;
	}
	.gp-ctx-chip-trail {
		display: inline-flex;
		align-items: center;
		margin-left: -1px;
		color: var(--ws-ink-3);
		opacity: 0.65;
		flex: none;
		transition:
			opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gp-ctx-chip.is-btn {
		color: var(--ws-ink);
		cursor: pointer;
	}
	.gp-media-card {
		display: inline-flex;
		align-items: center;
		gap: 10px;
		min-width: 0;
		max-width: 100%;
		box-sizing: border-box;
		padding: 5px 10px 5px 5px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm, 6px);
		background: var(--hk-field);
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.gp-media-thumb-wrap {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 80px;
		height: 48px;
		padding: 2px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--hk-field-on);
		color: var(--ws-ink-3);
		overflow: hidden;
		flex: none;
	}
	.gp-media-thumb {
		display: block;
		width: 100%;
		height: 100%;
		border-radius: 2px;
		object-fit: contain;
	}
	.gp-media-body {
		display: flex;
		flex-direction: column;
		min-width: 0;
		flex: 1 1 auto;
		gap: 1px;
	}
	.gp-media-name {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 16px;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-media-meta {
		font-size: var(--ws-text-xs);
		line-height: 15px;
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-media-expand {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		margin-left: 4px;
		color: var(--ws-ink-3);
		opacity: 0.6;
		flex: none;
		transition:
			opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gp-ctx-mono {
		font-family: var(--hk-font-mono);
	}
	.gp-empty-live {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
		line-height: 20px;
	}
	.gp-empty-live-text {
		min-width: 0;
		overflow-wrap: anywhere;
	}

	/* ---- Content sections */
	.gp-col {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.gp-sec {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		min-width: 0;
		padding: 20px 0;
	}
	.gp-col > * + *,
	.gp-wait > .gp-sec + .gp-sec {
		border-top: 1px solid var(--ws-hairline);
	}
	.gp-sec-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		margin-bottom: 10px;
	}
	.gp-sec-head.is-collapsed {
		margin-bottom: 0;
	}
	.gp-sec-head .gp-h {
		margin-bottom: 0;
	}
	.gp-sec-toggle {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		margin: 0 0 0 -6px;
		padding: 2px 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}
	.gp-h {
		display: flex;
		align-items: baseline;
		flex-wrap: wrap;
		gap: 7px;
		margin: 0 0 10px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		letter-spacing: 0.01em;
		line-height: 18px;
		color: var(--ws-ink-3);
	}
	.gp-count {
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.gp-fresh {
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.gp-empty-note {
		margin: 0;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		line-height: 20px;
	}

	/* ---- Waiting on you */
	.gp-cards {
		display: flex;
		flex-direction: column;
		gap: 10px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gp-card {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		gap: 4px;
		min-width: 0;
	}
	.gp-from {
		align-self: flex-start;
		max-width: 100%;
		margin: 0 0 0 -4px;
		padding: 1px 4px;
		border: 0;
		border-radius: 4px;
		background: none;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		text-align: left;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		cursor: pointer;
	}
	.gp-asks {
		display: flex;
		flex-direction: column;
		gap: 6px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gp-cards + .gp-asks {
		margin-top: 8px;
	}
	.gp-ask {
		display: grid;
		grid-template-columns: 14px minmax(0, 1fr) auto;
		column-gap: 10px;
		align-items: center;
		padding: 10px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md, 10px);
		background: var(--ws-panel-card-bg);
		line-height: 20px;
	}
	.gp-ask-mark {
		display: inline-flex;
		align-items: center;
		height: 20px;
	}
	.gp-ask-main {
		min-width: 0;
	}
	.gp-ask-title {
		margin: 0;
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-ask-sub {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		overflow-wrap: anywhere;
		color: var(--ws-ink-2);
	}
	.gp-ask-sub[data-tone='wait'] {
		color: var(--ws-status-approval);
	}
	.gp-ask-sub[data-tone='fail'] {
		color: var(--ws-status-failed);
	}

	/* ---- Understated Decisions section (never out-brightens hero or steps) */
	.gp-decided {
		padding-top: 22px;
	}
	.gp-decs {
		display: flex;
		flex-direction: column;
		gap: 10px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gp-dec {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		column-gap: 14px;
		align-items: baseline;
		font-size: var(--ws-text-md);
		line-height: 20px;
	}
	.gp-dec-what {
		margin: 0;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.gp-dec-why {
		grid-column: 1 / -1;
		margin: 2px 0 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-3);
		overflow-wrap: anywhere;
	}
	.gp-dec[data-by='you'] .gp-dec-why {
		grid-column: 1;
	}
	.gp-dec-answer {
		grid-column: 1 / -1;
	}
	.gp-you {
		color: var(--ws-ink-3);
	}
	.gp-new {
		margin: 0 0 8px;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 18px;
		color: var(--ws-ink-2);
	}
	.gp-rule {
		height: 0;
		margin: 12px 0;
		border: 0;
		border-top: 1px solid var(--ws-hairline);
	}
	.gp-decs + .gp-more {
		margin-top: 8px;
	}
	.gp-more {
		align-self: flex-start;
		height: 26px;
		margin: 2px 0 0 -6px;
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.gp-age {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	/* ---- Secondary button (used on ask/error card Open action) */
	.gp-secondary-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: none;
		height: 28px;
		padding: 0 10px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.gp-ghost-btn:focus-visible,
	.gp-secondary-btn:focus-visible,
	.gp-link-single:focus-visible,
	.gp-link-main:focus-visible,
	.gp-link-caret:focus-visible,
	.gp-link-item:focus-visible,
	.gp-sec-toggle:focus-visible,
	.gp-ctx-edit:focus-visible,
	.gp-ctx-chip.is-btn:focus-visible,
	.gp-media-card:focus-visible,
	.gp-more:focus-visible,
	.gp-inline:focus-visible,
	.gp-from:focus-visible,
	.gp-reply-icon:focus-visible,
	.gp-reply-log:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gp-media-card:focus-visible .gp-media-expand {
		opacity: 1;
		color: var(--ws-ink);
	}

	/* ---- Slim dismissible latest reply strip */
	.gp-reply {
		flex: none;
		border-top: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
	}
	.gp-reply-inner {
		display: flex;
		align-items: flex-start;
		gap: 10px;
		padding-top: 8px;
		padding-bottom: 8px;
	}
	.gp-reply-body {
		flex: 1 1 auto;
		min-width: 0;
		max-height: 76px;
		overflow: hidden;
	}
	.gp-reply-body.is-faded {
		-webkit-mask-image: linear-gradient(to bottom, var(--ws-ink) 56%, transparent 100%);
		mask-image: linear-gradient(to bottom, var(--ws-ink) 56%, transparent 100%);
	}
	.gp-reply.is-expanded .gp-reply-body {
		max-height: min(32vh, 240px);
		overflow-y: auto;
		overscroll-behavior: contain;
	}
	.gp-reply-actions {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}
	.gp-reply-log {
		height: 24px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.gp-reply-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.gp-ghost-btn:hover:not([aria-disabled='true']):not([aria-expanded='true']),
		.gp-sec-toggle:hover,
		.gp-more:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gp-ctx-edit:hover {
			background: var(--hk-field-on);
			border-color: var(--ws-border-soft);
			color: var(--ws-ink);
		}
		.gp-ctx-chip.is-btn:hover,
		.gp-media-card:hover {
			background: var(--hk-field-on);
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
		.gp-ctx-chip.is-btn.is-policy-on:hover {
			background: var(--ws-invert-bg);
			border-color: transparent;
			color: var(--ws-invert-ink);
			opacity: 0.9;
		}
		.gp-ctx-chip.is-btn.is-policy-on:hover .gp-ctx-chip-icon {
			color: var(--ws-invert-ink);
		}
		.gp-pause-item:hover {
			background: var(--ws-hover-canvas);
		}
		.gp-ghost-btn.gp-ghost-danger:hover:not([aria-disabled='true']) {
			color: var(--ws-status-failed);
		}
		.gp-ctx-chip.is-btn:hover .gp-ctx-chip-icon {
			color: var(--ws-ink-2);
		}
		.gp-ctx-chip.is-btn:hover .gp-ctx-chip-trail {
			opacity: 1;
			color: var(--ws-ink);
		}
		.gp-media-card:hover .gp-media-expand {
			opacity: 1;
			color: var(--ws-ink);
		}
		.gp-secondary-btn:hover,
		.gp-reply-log:hover,
		.gp-reply-icon:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gp-link-split:not(.is-primary):hover {
			border-color: var(--ws-border-hover);
		}
		.gp-link-split.is-primary .gp-link-single:hover,
		.gp-link-split.is-primary .gp-link-main:hover,
		.gp-link-split.is-primary .gp-link-caret:hover {
			opacity: 0.9;
		}
		.gp-link-split:not(.is-primary) .gp-link-single:hover,
		.gp-link-split:not(.is-primary) .gp-link-main:hover,
		.gp-link-split:not(.is-primary) .gp-link-caret:hover,
		.gp-link-item:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gp-inline:hover {
			text-decoration-color: currentColor;
		}
		.gp-from:hover {
			color: var(--ws-ink);
			text-decoration: underline;
			text-underline-offset: 3px;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.gp-chev,
		.gp-ctx-chip-trail,
		.gp-media-expand {
			transition: none;
		}
	}

	@container goal (max-width: 559.98px) {
		.gp-bar-meta {
			display: none;
		}
		.gp-open-wide {
			display: none;
		}
		.gp-actions-sep {
			display: none;
		}
		.gp-hero-primary {
			flex: 1 1 100%;
		}
		.gp-disc-group {
			flex: 1 1 100%;
		}
	}

	@container goal (max-width: 479.98px) {
		.gp-mark-done-bar {
			display: none;
		}
		.gp-hero-primary:not(.has-desktop-primary) {
			display: inline-flex;
		}
		.gp-mark-done-inline {
			display: inline-flex;
		}
		.gp-ctx-row,
		.gp-note-row {
			grid-template-columns: minmax(0, 1fr);
			row-gap: 4px;
		}
		.gp-ctx-label {
			line-height: 16px;
		}
		.gp-media-card {
			width: 100%;
		}
		.gp-media-expand {
			margin-left: auto;
		}
	}

	@media (max-width: 767.98px) {
		.gp-hero {
			padding: 20px 0 18px;
		}
		.gp-hero-title {
			font-size: 20px;
		}
		.gp-more {
			height: 32px;
		}
		.gp-from {
			margin: -8px 0 -6px -4px;
			padding: 8px 4px;
		}
		.gp-inline {
			position: relative;
		}
		.gp-inline::after {
			content: '';
			position: absolute;
			inset: -10px -8px;
		}
		.gp-frame {
			padding-left: 16px;
			padding-right: 16px;
		}
	}
</style>
