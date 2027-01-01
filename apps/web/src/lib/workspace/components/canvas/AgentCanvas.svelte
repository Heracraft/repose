<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { goalProgress, leadName } from '$lib/workspace/goals';
	import { goalUiKey, goalUiState } from '$lib/workspace/goalUiState.svelte';
	import { tick, untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import { billingStore } from '$lib/billing.svelte';
	import { trialOffer } from '$lib/components/projects/startOptions';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import * as api from '$lib/workspace/api';
	import {
		countActiveThreadsForMachine,
		restartMachineDescription
	} from '$lib/workspace/confirmCopy';
	import { isCompactionNote, isCompactionTurn, showsSystemNote } from '$lib/workspace/compaction';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		holdGoesItself,
		holdQueues,
		holdView,
		isContinuedTurn,
		pastLimitView,
		readyAgents,
		limitedTurnIndex,
		threadHold,
		turnLimit,
		withoutLimitError,
		type HoldAction
	} from '$lib/workspace/usageLimits';
	import {
		heldMessagesLine,
		isGoalNoteTurn,
		lastExchange,
		queuedSender,
		splitQueue
	} from '$lib/workspace/goalTranscript';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import {
		hostedDashboardUrl,
		workspaceHost
	} from '$lib/workspace/host';
	import { hostAuth } from '$lib/workspace/hostAuth.svelte';
	import { isComposerLocked } from '$lib/workspace/newMachine';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import {
		applyCssHighlights,
		clearCssHighlights,
		collectDomSearchRanges,
		scrollRangeIntoView,
		type DomSearchRange
	} from '$lib/workspace/domHighlight';
	import { wakeWords } from '$lib/frozen';
	import {
		isMachineTransitional,
		machineWakeWords,
		transitionalBannerText
	} from '$lib/workspace/machineState';
	import {
		renderMarkdown,
		renderUserPromptHtml
	} from '$lib/workspace/markdown';
	import { parseTurnPeerMessage } from '$lib/workspace/relayUi';
	import {
		buildTurnSegments,
		hasRealAssistantReply,
		turnHasAnyApproval,
		turnHasApprovalId,
		turnHasPendingApproval
	} from '$lib/workspace/turnSegments';
	import {
		formatModelName,
		workspaceStore,
		type ThreadTarget
	} from '$lib/workspace/store.svelte';
	import { splitAssistantMarkdownBlocks } from '$lib/workspace/streamingMarkdown';
	import {
		searchTurns,
		type InThreadMatch,
		type MatchSource,
		type SearchTurnsResult
	} from '$lib/workspace/threadSearch';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import {
		SEPARATOR,
		contextMenuTarget,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { copyToClipboard, menuOrNull } from '$lib/workspace/contextMenuRows';
	import { markdownContextRows } from '$lib/workspace/markdownContextRows';
	import type {
		AgentKind,
		AttachmentRef,
		Goal,
		Machine,
		QueuedMessage,
		ThreadCheckpointsResponse,
		ThreadSearchScope,
		Turn
	} from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import ApprovalCard from './ApprovalCard.svelte';
	import AsideCard from './AsideCard.svelte';
	import AttachmentLightbox from './AttachmentLightbox.svelte';
	import CollapsibleCard from './CollapsibleCard.svelte';
	import ComposerBar from './ComposerBar.svelte';
	import CompactionRow from './CompactionRow.svelte';
	import { workspaceMarkdown } from './MarkdownContent.svelte';
	import UsageLimitCard from './UsageLimitCard.svelte';
	import PeerMessageCard from './PeerMessageCard.svelte';
	import PeerSendCard from './PeerSendCard.svelte';
	import PeerWaitCard from './PeerWaitCard.svelte';
	import RewindDialog from './RewindDialog.svelte';
	import SearchOverviewRuler from './SearchOverviewRuler.svelte';
	import ThreadSearchBar from './ThreadSearchBar.svelte';
	import TriggerOriginCard from './TriggerOriginCard.svelte';
	import StartLoginStep from '../logins/StartLoginStep.svelte';
	import TurnLoginCard from '../logins/TurnLoginCard.svelte';
	import { agentLogins } from '$lib/workspace/agentLogins.svelte';
	import {
		agentCliName,
		canLogIn,
		isLiveAttempt,
		loginChoices,
		needsLoginStep,
		turnLoginAgent,
		withoutLoginError
	} from '$lib/workspace/agentLogins';
	import WorkLogFold from './WorkLogFold.svelte';
	import {
		captureScrollAnchor,
		computePrependScrollTop,
		firstDomTurnId,
		forgetScroll,
		measurePrependAnchor,
		recallScroll,
		rememberScroll,
		resolveScrollRestoreTop,
		scrollKey,
		shouldUnpinOnScroll,
		type PrependSnapshot,
		type ScrollPlace
	} from '$lib/workspace/scrollMemory';
	import SplitThreadHead from './SplitThreadHead.svelte';
	import GoalPage from '../goal/GoalPage.svelte';
	import DesktopSignInView from '../onboarding/DesktopSignInView.svelte';
	import StartMachineView from '../onboarding/StartMachineView.svelte';

	let {
		onOpenSetupGuide,
		threadTarget,
		pane = 'main',
		fullWidth = false,
		onOpenFull,
		onToggleFullWidth,
		onClose
	}: {
		onOpenSetupGuide?: () => void;
		threadTarget?: ThreadTarget;
		pane?: 'main' | 'split';
		fullWidth?: boolean;
		onOpenFull?: () => void;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
	} = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	let isMobile = $derived(mobileQuery.current);
	let isSplit = $derived(pane === 'split');
	let isFocusedPane = $derived((workspaceStore.focusedPane ?? 'main') === pane);
	let isDraft = $derived(isSplit ? false : workspaceStore.draftNewThread);
	let loading = $derived(
		isSplit ? workspaceStore.loadingSplitThread : workspaceStore.loadingThread
	);
	let canvasError = $derived(isSplit ? workspaceStore.splitThreadError : workspaceStore.error);
	let rewinding = $derived(
		threadTarget ? workspaceStore.isRewinding(threadTarget) : workspaceStore.rewinding
	);
	let machineSlug = $derived(threadTarget?.machine ?? workspaceStore.activeMachineSlug);
	let availableAgents = $derived(
		threadTarget
			? (workspaceStore.agentsForMachine?.(threadTarget.machine) ?? workspaceStore.agents)
			: workspaceStore.agents
	);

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
	let syncScrollDepth = 0;
	let lastProgrammaticTargetTop: number | null = null;
	let lastPinnedScrollTop = 0;
	let activeScrollThreadKey: string | null = null;
	let lastUserScrollUpAt = 0;
	let lastTouchY: number | null = null;
	let smoothScrollTarget: 'bottom' | 'top' | null = null;
	let smoothScrollTimer: ReturnType<typeof setTimeout> | null = null;
	let pendingOriginScroll = false;

	let expandedPrompts = $state<Record<string, boolean>>({});
	let copiedTurnId = $state<string | null>(null);
	let infoTurnId = $state<string | null>(null);

	let waking = $state(false);
	let pendingRestartMachine = $state<Machine | null>(null);
	let forkingTurnId = $state<string | null>(null);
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
		if (!thread || thread.status === 'working' || rewinding) return;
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
		if (rewinding) return;
		rewindTarget = null;
	}

	async function confirmRewind(revertFiles: boolean): Promise<void> {
		const target = rewindTarget;
		if (!target) return;
		try {
			const res = threadTarget
				? await workspaceStore.rewindThread(target.turnIdx, revertFiles, threadTarget)
				: await workspaceStore.rewindThread(target.turnIdx, revertFiles);
			rewindTarget = null;
			if (res) {
				forgetScroll(threadKey);
				pinnedToBottom = true;
				pendingScrollRestore = null;
				toast.success(
					res.reverted_files ? 'Rewound thread and restored files' : 'Rewound to composer'
				);
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Rewind failed');
		}
	}

	// Image attachment lightbox state
	let lightboxImages = $state<AttachmentRef[]>([]);
	let lightboxIndex = $state(0);
	let lightboxReturnFocus: HTMLElement | null = null;
	let failedAttIds = $state<Record<string, boolean>>({});

	// In-thread find state. A hit is one occurrence: a painted DOM range, or a
	// match still folded inside collapsed work (range-less until it is opened).
	interface FindHit {
		turnId: string;
		source: MatchSource;
		stepId?: string;
		parentStepId?: string;
		occ: number;
		dom: DomSearchRange | null;
		node: Node;
		ratio: number;
	}
	interface FindPending {
		turnId: string;
		stepId?: string;
		occ: number;
		deadline: number;
		requested: boolean;
	}
	const EMPTY_FIND: SearchTurnsResult = {
		matches: [],
		matchedTurnIds: new Set<string>(),
		toolMatchCount: 0,
		capped: false,
		error: null
	};

	let findQuery = $state('');
	let findCase = $state(false);
	let findWord = $state(false);
	let findRegex = $state(false);
	let findScope = $state<ThreadSearchScope>('all');
	let findOnlyMatches = $state(false);
	let findHits = $state.raw<FindHit[]>([]);
	let findActive = $state(0);
	let findCapped = $state(false);
	let findEpoch = $state(0);
	let foldFocus = $state<{
		turnId: string;
		stepId: string;
		parentStepId?: string;
		nonce: number;
	} | null>(null);
	let findPending: FindPending | null = null;
	let findRefreshTimer: ReturnType<typeof setTimeout> | null = null;
	let findFoldNonce = 0;
	let lastFindOnly = false;
	let findRunSeq = 0;
	let findResetQueued = false;
	let lastFindStepNonce = workspaceStore.findStepRequest.nonce;

	let thread = $derived(
		threadTarget
			? workspaceStore.getThreadDetail(threadTarget)
			: isDraft
				? undefined
				: workspaceStore.activeThread
	);
	let summary = $derived(
		threadTarget
			? workspaceStore.getThreadSummary(threadTarget)
			: workspaceStore.activeThreadSummary
	);
	let turns = $derived(Array.isArray(thread?.turns) ? thread.turns : []);
	let wholeQueue = $derived(Array.isArray(thread?.queue) ? thread.queue : []);
	// What the person queued is theirs to send, edit or remove. What agents sent while a
	// goal's gate was shut keeps its sender, and the person can only remove it.
	let queueParts = $derived(splitQueue(wholeQueue));
	let queue = $derived(queueParts.mine);
	let heldFromAgents = $derived(queueParts.fromAgents);
	let heldOpen = $state(false);
	// The thread of a goal's lead is the goal's page (goal/GoalPage.svelte): the goal on
	// top, and under it the steps, or this timeline as the lead's log. One composer for both.
	// Split panes always render the thread conversation + full composer, never GoalPage.
	let activeGoal = $derived(isSplit ? undefined : workspaceStore.activeGoal);
	let leadGoal = $derived(thread ? activeGoal : undefined);
	let threadLeadsGoal = $derived(Boolean(leadGoal));
	let goalClosed = $derived(Boolean(leadGoal && workspaceStore.goalStateOf(leadGoal).kind === 'closed'));
	// The thread says it leads a goal and the machine's goals have not arrived: the
	// timeline waits a moment, so the page does not open on a transcript and then change.
	// A machine that does not answer must not leave the thread blank, so the wait is short.
	let leadWaitOver = $state(false);
	$effect(() => {
		void thread?.id;
		leadWaitOver = false;
		const timer = setTimeout(() => (leadWaitOver = true), 1500);
		return () => clearTimeout(timer);
	});
	let leadGoalPending = $derived(
		Boolean(
			!isSplit &&
				thread &&
				thread.goal_lead === thread.id &&
				!leadGoal &&
				!leadWaitOver &&
				!workspaceStore.goalsAnsweredOn(thread.machine)
		)
	);
	// Track a goal opened in Log while it had 0 steps so the 0 -> N steps transition
	// stays in Log instead of yanking the user mid-read (UX-2).
	let stayInLogForKey = $state<string | null>(null);
	$effect(() => {
		const g = leadGoal;
		if (!g) {
			stayInLogForKey = null;
			return;
		}
		const key = goalUiKey(g.machine, g.lead_thread_id);
		const storedView = goalUiState.getView(g.machine, g.lead_thread_id);
		const prefs = goalUiState.get(g.machine, g.lead_thread_id);
		if (g.steps.length === 0 && !prefs.userPinnedView && storedView !== 'page') {
			stayInLogForKey = key;
		} else if (storedView === 'page' && prefs.userPinnedView) {
			if (stayInLogForKey === key) stayInLogForKey = null;
		} else if (stayInLogForKey !== null && stayInLogForKey !== key) {
			stayInLogForKey = null;
		}
	});

	let goalView = $derived.by<'page' | 'log' | null>(() => {
		if (!leadGoal) return null;
		if (workspaceStore.findInThreadOpen) return 'log';
		const key = goalUiKey(leadGoal.machine, leadGoal.lead_thread_id);
		const storedView = goalUiState.getView(leadGoal.machine, leadGoal.lead_thread_id);
		const prefs = goalUiState.get(leadGoal.machine, leadGoal.lead_thread_id);
		if (workspaceStore.goalLogOpen) return 'log';
		if (storedView !== undefined && prefs.userPinnedView) return storedView;
		if (storedView === 'log') return 'log';
		if (leadGoal.steps.length === 0 || stayInLogForKey === key) return 'log';
		return 'page';
	});

	let reopeningGoal = $state(false);
	async function reopenClosedGoal(goal: Goal): Promise<void> {
		if (reopeningGoal) return;
		reopeningGoal = true;
		try {
			const storeExt = workspaceStore as typeof workspaceStore & {
				reopenGoalThread?: (g: Pick<Goal, 'machine' | 'lead_thread_id'>) => Promise<void>;
			};
			if (storeExt.reopenGoalThread) {
				await storeExt.reopenGoalThread(goal);
			} else {
				await workspaceStore.settleThread(goal.machine, goal.lead_thread_id, false);
			}
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not reopen the goal'));
		} finally {
			reopeningGoal = false;
		}
	}
	let goalExchange = $derived(
		goalView === 'page' ? lastExchange(turns, (t) => Boolean(parseTurnPeerMessage(t))) : undefined
	);
	let goalExchangeLive = $derived(
		Boolean(
			goalExchange &&
				(goalExchange.streaming ||
					(goalExchange === turns[turns.length - 1] && thread?.status === 'working'))
		)
	);
	// The log opens where a thread does: at its newest turn.
	let shownGoalView: typeof goalView = null;
	let isTimelineHidden = $derived(goalView === 'page' || leadGoalPending);
	$effect(() => {
		const view = goalView;
		const was = shownGoalView;
		shownGoalView = view;
		if (view !== 'log' || was !== 'page') return;
		const key = threadKey;
		void tick().then(() => {
			if (!scrollEl || scrollEl.clientHeight === 0 || threadKey !== key) return;
			pendingScrollRestore = null;
			pinnedToBottom = true;
			pinElementToBottom(scrollEl);
			activeScrollThreadKey = key;
			saveCurrentScroll(scrollEl, key, { forcePinned: true });
		});
	});
	let machine = $derived(
		threadTarget
			? workspaceStore.machines.find((m) => m.slug === threadTarget.machine)
			: workspaceStore.activeMachine
	);
	let wakingState = $derived(
		isSplit
			? workspaceStore.wakingState?.slug === machineSlug
				? workspaceStore.wakingState
				: null
			: workspaceStore.wakingState
	);
	let wakeError = $derived(
		isSplit
			? workspaceStore.wakeError?.slug === machineSlug
				? workspaceStore.wakeError
				: null
			: workspaceStore.wakeError
	);
	let isBooting = $derived(!isSplit && !workspaceStore.initialized && !thread && !wakingState && !wakeError);
	let isLoadingUncachedThread = $derived(
		(isSplit || workspaceStore.initialized) &&
			!isDraft &&
			loading &&
			!thread &&
			!wakingState &&
			!wakeError
	);
	let stoppedUncachedThread = $derived(
		!isSplit &&
			workspaceStore.initialized &&
			!isDraft &&
			!loading &&
			!thread &&
			!wakingState &&
			!wakeError &&
			Boolean(
				machine &&
					(machine.state === 'stopped' || machine.state === 'destroyed') &&
					workspaceStore.activeThreadId
			)
	);
	let showCenteredWake = $derived(
		Boolean(((wakingState || wakeError) && !thread && !isDraft) || stoppedUncachedThread)
	);
	let activeWakeTier = $derived(
		wakingState?.tier ?? (machine ? workspaceStore.wakingTierFor?.(machine.slug) : undefined)
	);
	let activeWakeStartedAt = $derived(
		wakingState?.startedAt ??
			(machine ? workspaceStore.wakingStartedAtFor?.(machine.slug) : undefined)
	);
	let wakeElapsedSec = $derived(
		activeWakeStartedAt
			? Math.max(0, Math.floor((workspaceStore.nowMs - activeWakeStartedAt) / 1000))
			: 0
	);
	let turnWaitingOnWakeTier = $derived.by(() => {
		if (!thread || thread.status !== 'working') return undefined;
		const lastTurn = turns[turns.length - 1];
		if (
			!lastTurn ||
			!lastTurn.streaming ||
			lastTurn.steps.length > 0 ||
			(lastTurn.assistant_md ?? '').trim().length > 0
		) {
			return undefined;
		}
		if (activeWakeTier) return activeWakeTier;
		if (isFrozen) return 'frozen' as const;
		if (isPaused) return 'paused' as const;
		return undefined;
	});
	let isStartCanvas = $derived(
		!isSplit &&
			workspaceStore.initialized &&
			!isLoadingUncachedThread &&
			!showCenteredWake &&
			(isDraft || !thread || (turns.length === 0 && !thread.trigger_origin))
	);

	// Repose Desktop before sign-in: the canvas is the sign-in screen and nothing else.
	let desktopNeedsSignIn = $derived(!isSplit && hostAuth.needsSignIn);

	// Nothing can receive a message: hide the composer and offer a machine.
	let composerLocked = $derived(
		!isSplit &&
			!desktopNeedsSignIn &&
			isComposerLocked({
				initialized: workspaceStore.initialized,
				machineCount: workspaceStore.machines.length
			})
	);
	// Agent logins: the start screen's step, and the card on a turn that failed
	// logged out. Both need a machine whose daemon serves them and is awake.
	let loginsOn = $derived(agentLogins.supported(machine?.slug));
	let startLoginChoices = $derived.by(() => {
		if (!machine || machine.state !== 'running' || machine.resting) return [];
		const list = agentLogins.list(machine.slug);
		// A machine that has answered a turn has an agent that works, whatever
		// the login states say: someone on a secret-only agent reads "unknown".
		const answered = workspaceStore.threads.some(
			(t) =>
				t.machine === machine.slug &&
				(t.output_tokens > 0 || (t.turn_count > 0 && t.status === 'idle'))
		);
		return needsLoginStep(list, answered) ? loginChoices(list) : [];
	});
	let rerunningTurnId = $state<string | null>(null);

	function agentLabel(kind: AgentKind): string {
		return agentCliName(
			kind,
			agentLogins.find(machine?.slug, kind)?.label ??
				availableAgents.find((a) => a.kind === kind)?.label
		);
	}

	// The machine's clock, so a browser that runs fast says nothing early.
	let limitNowMs = $derived(usageAccounts.now(thread?.machine, workspaceStore.nowMs));
	// While a limit is known to hold the thread, its queue waits with it:
	// until the daemon continues it, or until the person does.
	let queueHeld = $derived(holdQueues(thread, limitNowMs));
	let queueGoesItself = $derived(holdGoesItself(thread));

	// Opening a held thread, or coming back to its tab, asks the agents once
	// (the daemon allows one read a minute): an account that came back early
	// then frees the thread at once.
	let heldKey = $derived(thread && threadHold(thread) ? `${thread.machine}:${thread.id}` : '');
	$effect(() => {
		if (!heldKey) return;
		const machineSlug = heldKey.slice(0, heldKey.indexOf(':'));
		void usageAccounts.refresh(machineSlug);
		const onVisible = () => {
			if (document.visibilityState === 'visible') void usageAccounts.refresh(machineSlug);
		};
		document.addEventListener('visibilitychange', onVisible);
		return () => document.removeEventListener('visibilitychange', onVisible);
	});

	// The card on the last turn: the thread's hold, or from an older daemon
	// only the turn's own limit.
	// The card sits on the last turn a limit ended, past any `!` shell commands
	// run since: the daemon continues from that turn too.
	let limitedIdx = $derived(limitedTurnIndex(turns));
	let lastHoldView = $derived.by(() => {
		if (!thread || thread.status === 'working') return undefined;
		const limit = limitedIdx >= 0 ? turnLimit(turns[limitedIdx]) : undefined;
		const hold = threadHold(thread);
		if (!limit && !hold) return undefined;
		const accounts = usageAccounts.list(thread.machine);
		return holdView({
			hold,
			turnLimit: limit,
			threadAgent: thread.agent,
			threadModel: thread.model,
			others: readyAgents(
				availableAgents,
				// One click must not start a turn that fails at the door: offer an
				// agent the machine reports as logged in, and none the picker leaves out.
				(kind) =>
					kind === 'gemini' ||
					(loginsOn && agentLogins.find(thread.machine, kind)?.login !== 'logged_in'),
				accounts,
				limitNowMs
			),
			machineStopped: isStopped,
			nowMs: limitNowMs
		});
	});

	let limitActionBusy = $state(false);

	async function runLimitAction(action: HoldAction, turn: Turn, turnIdx: number): Promise<void> {
		if (action.id === 'rerun') return runTurnAgain(turn, turnIdx);
		if (action.id === 'switch') {
			workspaceStore.setFocusedPane?.(pane);
			return workspaceStore.openModelPicker();
		}
		if (limitActionBusy) return;
		limitActionBusy = true;
		try {
			if (action.id === 'continue') {
				if (threadTarget) await workspaceStore.continueThread(undefined, threadTarget);
				else await workspaceStore.continueThread();
			} else if (action.id === 'continue_with') {
				if (threadTarget) await workspaceStore.continueThread(action.agent, threadTarget);
				else await workspaceStore.continueThread(action.agent);
			} else {
				const on = action.id === 'continue_then';
				if (threadTarget) await workspaceStore.setContinueAfterLimit(on, threadTarget);
				else await workspaceStore.setContinueAfterLimit(on);
			}
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'The thread did not continue.'));
		} finally {
			limitActionBusy = false;
		}
	}

	async function runTurnAgain(turn: Turn, turnIdx: number): Promise<void> {
		if (rerunningTurnId) return;
		rerunningTurnId = turn.id;
		try {
			if (threadTarget) {
				await workspaceStore.rerunTurn(turnIdx, turn.prompt, turn.attachments, threadTarget);
			} else {
				await workspaceStore.rerunTurn(turnIdx, turn.prompt, turn.attachments);
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'The turn did not start.');
		} finally {
			rerunningTurnId = null;
		}
	}

	let cloudTrial = $derived(billingStore.info?.cloud_trial ?? billingStore.me?.billing?.cloud_trial);
	let workspaceTrialOffer = $derived(
		composerLocked && (workspaceMode.isHosted || hostAuth.hasAccount)
			? trialOffer(cloudTrial)
			: 'none'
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

	$effect(() => {
		if (!pendingRestartMachine) return;
		return transientOverlayRegistry.register(() => {
			if (!restarting) pendingRestartMachine = null;
		});
	});

	$effect(() => {
		const target = pendingRestartMachine;
		if (!target || restarting) return;
		if (
			!unavailable ||
			!machine ||
			machine.slug !== target.slug ||
			machine.state !== 'running'
		) {
			pendingRestartMachine = null;
		}
	});

	// Find in thread searches the pane that had focus when it opened; search across threads stays in the centre.
	let ownsFind = $derived((workspaceStore.findPane ?? 'main') === pane);
	let findOpen = $derived(ownsFind && workspaceStore.findInThreadOpen);
	let findLive = $derived(findOpen && workspaceStore.findMode === 'thread' && !isStartCanvas);
	let findModel = $derived(
		findLive
			? searchTurns(turns, findQuery, {
					caseSensitive: findCase,
					wholeWord: findWord,
					regex: findRegex,
					scope: findScope
				})
			: EMPTY_FIND
	);
	let findFiltering = $derived(findLive && findOnlyMatches && findModel.matches.length > 0);
	let findTicks = $derived(findHits.map((h, index) => ({ ratio: h.ratio, index })));
	let findActiveMatchId = $derived.by(() => {
		const hit = findHits[findActive];
		if (!hit) return null;
		let last: InThreadMatch | null = null;
		for (const m of findModel.matches) {
			if (m.turnId !== hit.turnId || m.source !== hit.source || (m.stepId ?? '') !== (hit.stepId ?? '')) {
				continue;
			}
			if (m.occurrenceInUnit === hit.occ) return m.id;
			last = m;
		}
		return last?.id ?? null;
	});

	// Older turns are drawn when a person scrolls up to them. A long thread has
	// thousands of steps, and opening one draws only what fills the screen.
	const FIRST_TURNS = 3;
	const MORE_TURNS = 6;
	const threadKey = $derived(thread ? scrollKey(thread.machine, thread.id) : null);
	// By the turn's id: a saved preview counts its turns from another start.
	let drawn = $state.raw<{ key: string | null; from: string | null }>({ key: null, from: null });
	const isGap = (t: Turn) => Boolean(t.stub) && !t.prompt && !t.assistant_md && t.steps.length === 0;
	let wantedFrom = $derived.by(() => {
		const tail = Math.max(0, turns.length - FIRST_TURNS);
		let from = drawn.key === threadKey ? drawn.from : undefined;
		if (from === null) return 0;
		if (from === undefined) {
			// A thread that was left scrolled up opens with the turns around its saved anchor.
			const place = recallScroll(threadKey);
			if (place && !place.pinnedToBottom) {
				if (place.anchorTurnId) {
					const anchorIdx = turns.findIndex((t) => t.id === place.anchorTurnId);
					if (anchorIdx >= 0) {
						return Math.min(Math.max(0, anchorIdx - 1), tail);
					}
				}
				from = place.fromTurn;
			}
		}
		const at = from ? turns.findIndex((t) => t.id === from) : -1;
		return at >= 0 ? Math.min(at, tail) : tail;
	});
	let drawnFrom = $derived.by(() => {
		for (let i = turns.length - 1; i >= wantedFrom; i -= 1) {
			if (isGap(turns[i])) return i + 1;
		}
		return wantedFrom;
	});
	let drawnTurns = $derived(drawnFrom > 0 ? turns.slice(drawnFrom) : turns);
	let growing = false;

	function drawOlder(all = false): void {
		if (drawnFrom === 0 || growing || !scrollEl || isTimelineHidden) return;
		if (drawnFrom > wantedFrom) {
			return; // the next ones are on their way, and are drawn when they come
		}
		const key = threadKey;
		if (!all && (!key || activeScrollThreadKey !== key || pendingScrollRestore !== null)) return;
		growing = true;
		drawn = { key, from: all ? null : (turns[Math.max(0, drawnFrom - MORE_TURNS)]?.id ?? null) };
		void tick().then(() => {
			if (threadKey === key) growing = false;
		});
	}

	// The turns to draw, and a few above them, are fetched as the person gets near.
	$effect(() => {
		if (!thread || !turns.some((t) => t.stub)) return;
		const { machine, id } = thread;
		const from = wantedFrom;
		untrack(() => workspaceStore.wantTurnsFrom(machine, id, from));
	});

	// A few short turns can leave the screen half empty: draw until it is well filled.
	$effect(() => {
		void drawnFrom;
		void turns.length;
		const key = threadKey;
		if (drawnFrom === 0 || !scrollEl || isTimelineHidden || !key) return;
		const idle = setTimeout(() => {
			if (!scrollEl || isTimelineHidden || threadKey !== key) return;
			if (findLive) {
				drawOlder(true);
				return;
			}
			if (activeScrollThreadKey !== key || pendingScrollRestore !== null) return;
			if (scrollEl.scrollTop < scrollEl.clientHeight) drawOlder(false);
		}, 60);
		return () => clearTimeout(idle);
	});

	// Find reads each word of the thread, the folded ones too.
	$effect(() => {
		if (!findLive || !thread?.id) return;
		const { machine, id } = thread;
		const query = findQuery;
		const opts = { caseSensitive: findCase, wholeWord: findWord, regex: findRegex };
		const controller = new AbortController();
		const typed = setTimeout(
			() =>
				void workspaceStore.loadFindText(machine, id, query, opts, controller.signal).then(() => {
					if (!controller.signal.aborted) drawn = { key: threadKey, from: null };
				}),
			query ? 200 : 0
		);
		return () => {
			clearTimeout(typed);
			controller.abort();
		};
	});

	function findTurnEl(turnId: string): HTMLElement | null {
		return scrollEl?.querySelector<HTMLElement>(`[data-turn-id="${CSS.escape(turnId)}"]`) ?? null;
	}

	/** Where a still-folded tool match sits: its step row, else the fold that holds it. */
	function findHiddenAnchor(match: InThreadMatch): HTMLElement | null {
		const turnEl = findTurnEl(match.turnId);
		if (!turnEl) return null;
		for (const id of [match.stepId, match.parentStepId]) {
			if (!id) continue;
			const stepEl = turnEl.querySelector<HTMLElement>(`[data-step-id="${CSS.escape(id)}"]`);
			if (stepEl) return stepEl;
		}
		const turn = turns.find((t) => t.id === match.turnId);
		const topId = match.parentStepId ?? match.stepId;
		if (turn && topId) {
			const folds = turnEl.querySelectorAll<HTMLElement>(':scope > .worklog');
			let foldIdx = 0;
			for (const seg of buildTurnSegments(turn)) {
				if (seg.kind !== 'steps') continue;
				if (seg.steps.some((st) => st.id === topId)) return folds[foldIdx] ?? turnEl;
				foldIdx += 1;
			}
		}
		return turnEl;
	}

	function findRatioOf(el: HTMLElement): number {
		if (!scrollEl) return 0;
		const rect = el.getBoundingClientRect();
		const y = rect.top - scrollEl.getBoundingClientRect().top + scrollEl.scrollTop + rect.height / 2;
		return Math.max(0, Math.min(1, y / Math.max(1, scrollEl.scrollHeight)));
	}

	function compareFindHits(a: FindHit, b: FindHit): number {
		if (a.dom && b.dom) {
			return a.dom.range.compareBoundaryPoints(Range.START_TO_START, b.dom.range);
		}
		if (a.node === b.node) return a.occ - b.occ;
		const rel = a.node.compareDocumentPosition(b.node);
		// A folded match is anchored on its container and reads after what is visible inside it.
		if (rel & Node.DOCUMENT_POSITION_CONTAINED_BY) return 1;
		if (rel & Node.DOCUMENT_POSITION_CONTAINS) return -1;
		return rel & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1;
	}

	function paintFind(): void {
		const painted: DomSearchRange[] = [];
		let activePainted = -1;
		findHits.forEach((hit, i) => {
			if (!hit.dom) return;
			if (i === findActive) activePainted = painted.length;
			painted.push(hit.dom);
		});
		applyCssHighlights(painted, activePainted);
	}

	function resetFindView(): void {
		if (findRefreshTimer) clearTimeout(findRefreshTimer);
		findRefreshTimer = null;
		findPending = null;
		if (findHits.length > 0) findHits = [];
		findActive = 0;
		findCapped = false;
		clearCssHighlights();
	}

	/**
	 * Rebuilds the hit list from the rendered DOM plus matches still folded in
	 * collapsed work. `reset` picks the first hit from the viewport down;
	 * otherwise the current hit stays selected.
	 */
	function refreshFind(reset: boolean): void {
		if (!findLive || !scrollEl) return;
		const model = findModel;
		if (!findQuery.trim() || model.error) {
			resetFindView();
			return;
		}
		const opts = {
			caseSensitive: findCase,
			wholeWord: findWord,
			regex: findRegex,
			scope: findScope
		};
		const dom = collectDomSearchRanges(scrollEl, findQuery, opts);
		const hits: FindHit[] = [];
		const shown: Record<string, number> = {};
		for (const r of dom.ranges) {
			if (r.source === 'tool') {
				const unit = `${r.turnId}:${r.stepId ?? ''}`;
				shown[unit] = (shown[unit] ?? 0) + 1;
			}
			hits.push({
				turnId: r.turnId,
				source: r.source,
				stepId: r.stepId,
				occ: r.occurrenceInUnit,
				dom: r,
				node: r.range.startContainer,
				ratio: r.ratio
			});
		}
		const seen: Record<string, number> = {};
		let folded = 0;
		for (const m of model.matches) {
			if (m.source !== 'tool') continue;
			const unit = `${m.turnId}:${m.stepId ?? ''}`;
			const n = seen[unit] ?? 0;
			seen[unit] = n + 1;
			if (n < (shown[unit] ?? 0)) continue;
			const anchor = findHiddenAnchor(m);
			if (!anchor) continue;
			folded += 1;
			hits.push({
				turnId: m.turnId,
				source: 'tool',
				stepId: m.stepId,
				parentStepId: m.parentStepId,
				occ: n,
				dom: null,
				node: anchor,
				ratio: findRatioOf(anchor)
			});
		}
		if (folded > 0) hits.sort(compareFindHits);

		let next = -1;
		let landed = false;
		const pending = findPending;
		if (pending) {
			const inUnit = hits.filter(
				(h) => h.turnId === pending.turnId && (!pending.stepId || h.stepId === pending.stepId)
			);
			const visible = inUnit.filter((h) => h.dom);
			const foldedHit = pending.stepId ? inUnit.find((h) => !h.dom) : undefined;
			if (visible.length > 0 && (!foldedHit || pending.requested)) {
				next = hits.indexOf(visible[Math.min(pending.occ, visible.length - 1)]);
				landed = true;
				findPending = null;
			} else if (foldedHit) {
				next = hits.indexOf(foldedHit);
			}
			if (findPending && Date.now() > findPending.deadline) findPending = null;
		}
		if (next < 0 && !reset) {
			const prev = findHits[findActive];
			if (prev) {
				next = hits.findIndex(
					(h) =>
						h.turnId === prev.turnId &&
						h.source === prev.source &&
						h.stepId === prev.stepId &&
						h.occ === prev.occ &&
						Boolean(h.dom) === Boolean(prev.dom)
				);
			}
			if (next < 0) next = Math.min(findActive, hits.length - 1);
		}
		if (next < 0 && hits.length > 0) {
			const top = scrollEl.scrollTop / Math.max(1, scrollEl.scrollHeight);
			next = Math.max(
				0,
				hits.findIndex((h) => h.ratio >= top)
			);
		}

		findHits = hits;
		findActive = Math.max(0, next);
		findCapped = dom.capped || model.capped;
		paintFind();
		if (hits.length === 0) return;
		if (landed) revealFindHit(pending?.requested ? 'smooth' : 'auto');
		else if (reset || (findPending && !findPending.requested)) revealFindHit('smooth');
	}

	function scheduleFindRefresh(): void {
		// Throttled, not debounced: a streaming reply mutates the DOM without pause.
		if (findRefreshTimer) return;
		findRefreshTimer = setTimeout(() => {
			findRefreshTimer = null;
			refreshFind(false);
		}, 80);
	}

	/** Brings the exact word into view, inside nested scrollers too. */
	function scrollFindRange(range: Range, behavior: ScrollBehavior): void {
		if (!scrollEl) return;
		let el: HTMLElement | null =
			range.startContainer instanceof HTMLElement
				? range.startContainer
				: range.startContainer.parentElement;
		while (el && el !== scrollEl) {
			if (el.scrollHeight > el.clientHeight + 1) {
				const overflow = getComputedStyle(el).overflowY;
				if (overflow === 'auto' || overflow === 'scroll') {
					const delta = range.getBoundingClientRect().top - el.getBoundingClientRect().top;
					el.scrollTop += delta - el.clientHeight / 2;
				}
			}
			el = el.parentElement;
		}
		scrollRangeIntoView(scrollEl, range, behavior);
	}

	function revealFindHit(behavior: ScrollBehavior): void {
		const hit = findHits[findActive];
		if (!hit || !scrollEl) return;
		pendingScrollRestore = null;
		activeScrollThreadKey = threadKey;
		clearSmoothScroll();
		pinnedToBottom = false;
		if (hit.dom) {
			const range = hit.dom.range;
			if (hit.source === 'prompt' && !expandedPrompts[hit.turnId]) {
				const turn = turns.find((t) => t.id === hit.turnId);
				if (turn && isLongPrompt(turn.prompt)) {
					expandedPrompts = { ...expandedPrompts, [hit.turnId]: true };
					void tick().then(() =>
						requestAnimationFrame(() => scrollFindRange(range, behavior))
					);
					return;
				}
			}
			scrollFindRange(range, behavior);
			return;
		}
		// Folded inside collapsed work: open it, then land on the word once it renders.
		findPending = {
			turnId: hit.turnId,
			stepId: hit.stepId,
			occ: hit.occ,
			deadline: Date.now() + 1500,
			requested: true
		};
		if (hit.stepId) {
			findFoldNonce += 1;
			foldFocus = {
				turnId: hit.turnId,
				stepId: hit.stepId,
				parentStepId: hit.parentStepId,
				nonce: findFoldNonce
			};
		}
		if (hit.node instanceof HTMLElement) {
			hit.node.scrollIntoView({ block: 'center', behavior });
		}
	}

	function stepFind(delta: 1 | -1): void {
		if (findHits.length === 0) return;
		findPending = null;
		findActive = (findActive + delta + findHits.length) % findHits.length;
		paintFind();
		revealFindHit('smooth');
	}

	function selectFindIndex(index: number): void {
		if (index < 0 || index >= findHits.length) return;
		findPending = null;
		findActive = index;
		paintFind();
		revealFindHit('smooth');
	}

	function selectFindMatch(match: InThreadMatch): void {
		const inUnit = (h: FindHit) =>
			h.turnId === match.turnId &&
			h.source === match.source &&
			(h.stepId ?? '') === (match.stepId ?? '');
		let index = findHits.findIndex((h) => inUnit(h) && h.occ === match.occurrenceInUnit);
		if (index < 0) index = findHits.findIndex(inUnit);
		if (index < 0) index = findHits.findIndex((h) => h.turnId === match.turnId);
		selectFindIndex(index);
	}

	// Search again when the query, an option or the thread changes.
	$effect(() => {
		void findQuery;
		void findCase;
		void findWord;
		void findRegex;
		void findScope;
		void findEpoch;
		void thread?.id;
		const only = findOnlyMatches;
		const live = findLive;
		untrack(() => {
			if (!live) {
				resetFindView();
				return;
			}
			const reset = only === lastFindOnly;
			lastFindOnly = only;
			// Several triggers in one frame (a jump sets the mode, query and target) run one search.
			findResetQueued ||= reset;
			const seq = ++findRunSeq;
			void tick().then(() =>
				requestAnimationFrame(() => {
					if (seq !== findRunSeq) return;
					const wasReset = findResetQueued;
					findResetQueued = false;
					refreshFind(wasReset);
					if (!wasReset) revealFindHit('auto');
				})
			);
		});
	});

	// Streaming text, opened folds and late-rendered code all change what is on screen.
	$effect(() => {
		const el = scrollEl;
		if (!findLive || !el || typeof MutationObserver === 'undefined') return;
		const observer = new MutationObserver(scheduleFindRefresh);
		observer.observe(el, { childList: true, subtree: true, characterData: true });
		return () => observer.disconnect();
	});

	$effect(() => {
		const req = workspaceStore.findStepRequest;
		if (req.nonce === lastFindStepNonce) return;
		lastFindStepNonce = req.nonce;
		if (!untrack(() => ownsFind)) return;
		untrack(() => stepFind(req.direction));
	});

	// A hit opened from All threads, the palette or the sidebar: wait for the
	// thread to load, then land on the word.
	$effect(() => {
		if (!ownsFind) return;
		const target = workspaceStore.findJumpTarget;
		if (!target) return;
		if (workspaceStore.findMode === 'all') {
			untrack(() => {
				findQuery = target.query;
				workspaceStore.clearFindJumpTarget();
			});
			return;
		}
		if (isStartCanvas || turns.length === 0) return;
		const loaded = target.turnId ? turns.some((t) => t.id === target.turnId) : true;
		if (!loaded && loading) return;
		untrack(() => {
			findQuery = target.query;
			findCase = Boolean(target.caseSensitive);
			findWord = Boolean(target.wholeWord);
			findRegex = Boolean(target.regex);
			findScope = target.scope ?? 'all';
			findPending = target.turnId
				? {
						turnId: target.turnId,
						stepId: target.stepId,
						occ: 0,
						deadline: Date.now() + 2500,
						requested: false
					}
				: null;
			findEpoch += 1;
			workspaceStore.clearFindJumpTarget();
		});
	});

	$effect(() => {
		return () => {
			if (findRefreshTimer) clearTimeout(findRefreshTimer);
			if (!isSplit || untrack(() => ownsFind)) clearCssHighlights();
		};
	});

	let pendingApprovals = $derived(
		threadTarget
			? workspaceStore.getPendingApprovals(threadTarget)
			: isDraft
				? []
				: workspaceStore.activePendingApprovals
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
		Boolean(firstPending && turns.some((t) => turnHasApprovalId(t, firstPending.id)))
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
			return `Triggered by ${name} · Ready in ${wake}`;
		}
		return `Triggered by ${name}`;
	});

	// A message sent now would only wait behind a manual compaction, as the queue already does.
	let manualCompacting = $derived.by(() =>
		Boolean(thread?.status === 'working' && lastTurn?.streaming && isCompactionTurn(lastTurn))
	);

	const MAX_RENDER_CACHE = 200;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- plain memo cache, never rendered directly
	const mdRenderCache = new Map<string, string>();

	function clearSmoothScroll(): void {
		smoothScrollTarget = null;
		if (smoothScrollTimer) {
			clearTimeout(smoothScrollTimer);
			smoothScrollTimer = null;
		}
	}

	function cancelPendingRestoreForUser(): void {
		if (pendingScrollRestore) {
			pendingScrollRestore = null;
			activeScrollThreadKey = threadKey;
		}
	}

	function noteUserScrollUp(cancelRestore = true): void {
		lastUserScrollUpAt = Date.now();
		clearSmoothScroll();
		pendingOriginScroll = false;
		if (cancelRestore) cancelPendingRestoreForUser();
	}

	function hasRecentUserScrollUp(): boolean {
		return Date.now() - lastUserScrollUpAt < 300;
	}

	function setScrollTopProgrammatic(el: HTMLElement, top: number): void {
		const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
		const clamped = Math.max(0, Math.min(maxScroll, top));
		syncScrollDepth += 1;
		lastProgrammaticTargetTop = clamped;
		el.scrollTop = clamped;
		let released = false;
		const release = () => {
			if (released) return;
			released = true;
			syncScrollDepth = Math.max(0, syncScrollDepth - 1);
			if (syncScrollDepth === 0) lastProgrammaticTargetTop = null;
		};
		// Hold suppression across two frames so the async `scroll` event queued by
		// mutating `scrollTop` (even from inside a rAF callback) arrives while suppressed.
		if (typeof requestAnimationFrame === 'function') {
			requestAnimationFrame(() => {
				requestAnimationFrame(release);
			});
		} else {
			queueMicrotask(release);
		}
	}

	function pinElementToBottom(el: HTMLElement): void {
		setScrollTopProgrammatic(el, el.scrollHeight);
		const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
		lastPinnedScrollTop = maxScroll;
		showJump = false;
		isScrolledFromTop = el.scrollTop > 4;
		showStickyTrigger = Boolean(thread?.trigger_origin && el.scrollTop > 56);
	}

	function saveCurrentScroll(
		el: HTMLElement,
		key: string | null,
		opts?: { forcePinned?: boolean; fromDom?: boolean }
	): void {
		if (!key) return;
		const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
		const pinned = opts?.forcePinned ?? pinnedToBottom;
		const fromTurn = opts?.fromDom
			? firstDomTurnId(el)
			: (turns[drawnFrom]?.id ?? firstDomTurnId(el));
		const anchor = pinned ? undefined : captureScrollAnchor(el);
		rememberScroll(key, {
			scrollTop: pinned ? maxScroll : el.scrollTop,
			pinnedToBottom: pinned,
			fromTurn,
			anchorTurnId: anchor?.anchorTurnId,
			anchorOffset: anchor?.anchorOffset
		});
	}

	function handleScroll(): void {
		if (!scrollEl || isTimelineHidden) return;
		const key = threadKey;
		// Ignore scroll events caused by DOM swaps while switching threads until positioned.
		if (!key || activeScrollThreadKey !== key) return;

		const top = scrollEl.scrollTop;
		const maxScroll = Math.max(0, scrollEl.scrollHeight - scrollEl.clientHeight);
		const dist = maxScroll - top;

		// Suppress async scroll events from our own programmatic writes, while allowing
		// an immediate user scroll-up (e.g. during fast streaming) to break out on frame 1.
		if (syncScrollDepth > 0) {
			const userOverrodeUp =
				lastProgrammaticTargetTop !== null &&
				top < lastProgrammaticTargetTop - 4 &&
				(hasRecentUserScrollUp() || pinnedToBottom);
			if (!userOverrodeUp) return;
		}

		if (smoothScrollTarget === 'bottom') {
			isScrolledFromTop = top > 4;
			showStickyTrigger = Boolean(thread?.trigger_origin && top > 56);
			if (dist <= 48) {
				clearSmoothScroll();
				pinnedToBottom = true;
				showJump = false;
				lastPinnedScrollTop = top;
				saveCurrentScroll(scrollEl, key, { forcePinned: true });
			}
			return;
		}
		if (smoothScrollTarget === 'top') {
			isScrolledFromTop = top > 4;
			showStickyTrigger = Boolean(thread?.trigger_origin && top > 56);
			if (top <= 4) {
				clearSmoothScroll();
				saveCurrentScroll(scrollEl, key, { forcePinned: false });
			}
			return;
		}

		const unpin = shouldUnpinOnScroll({
			wasPinned: pinnedToBottom,
			dist,
			maxScroll,
			drawnFrom,
			scrollTop: top,
			lastPinnedScrollTop,
			recentUserScrollUp: hasRecentUserScrollUp(),
			editing: editingTurnId !== null
		});

		if (unpin) {
			pinnedToBottom = false;
			showJump = (drawnFrom > 0 || maxScroll >= 220) && dist > 180;
		} else {
			pinnedToBottom = true;
			showJump = false;
			if (dist <= 48) {
				lastPinnedScrollTop = top;
			} else if (editingTurnId === null) {
				// Content grew or viewport shrank without user scrolling up: keep pinned at bottom.
				pinElementToBottom(scrollEl);
				return;
			}
		}

		isScrolledFromTop = scrollEl.scrollTop > 4;
		showStickyTrigger = Boolean(thread?.trigger_origin && scrollEl.scrollTop > 56);
		// Where this thread was left, for the next time it opens. Not while a restore is still settling.
		if (thread && pendingScrollRestore === null) {
			saveCurrentScroll(scrollEl, key);
		}
		if (scrollEl.scrollTop < scrollEl.clientHeight * 1.5) drawOlder();
	}

	function pinOnResize(node: HTMLElement): { destroy: () => void } {
		const onWheel = (e: WheelEvent) => {
			if (e.deltaY < 0) {
				noteUserScrollUp();
			} else if (e.deltaY > 0) {
				clearSmoothScroll();
				cancelPendingRestoreForUser();
			}
		};
		const onTouchStart = (e: TouchEvent) => {
			lastTouchY = e.touches[0]?.clientY ?? null;
		};
		const onTouchMove = (e: TouchEvent) => {
			const y = e.touches[0]?.clientY;
			if (y !== undefined && lastTouchY !== null && y > lastTouchY + 2) {
				noteUserScrollUp();
			} else {
				clearSmoothScroll();
				cancelPendingRestoreForUser();
			}
			if (y !== undefined) lastTouchY = y;
		};
		const onPointerDown = (e: PointerEvent) => {
			// Clicking directly on the scroll container hits its scrollbar track/thumb.
			if (e.target === node) {
				noteUserScrollUp();
			}
		};
		const onKeyDown = (e: KeyboardEvent) => {
			if (e.key === 'PageUp' || e.key === 'Home' || e.key === 'ArrowUp') {
				const target = e.target as HTMLElement | null;
				if (target && (target.tagName === 'TEXTAREA' || target.tagName === 'INPUT' || target.isContentEditable)) {
					return;
				}
				noteUserScrollUp();
			}
		};
		const onScrollEnd = () => {
			if (!smoothScrollTarget || !scrollEl || scrollEl !== node) return;
			const target = smoothScrollTarget;
			clearSmoothScroll();
			const key = threadKey;
			if (target === 'bottom') {
				const maxScroll = Math.max(0, node.scrollHeight - node.clientHeight);
				if (maxScroll - node.scrollTop > 48 && pinnedToBottom && editingTurnId === null) {
					pinElementToBottom(node);
				} else {
					lastPinnedScrollTop = node.scrollTop;
				}
				if (key) saveCurrentScroll(node, key, { forcePinned: true });
			} else if (key) {
				saveCurrentScroll(node, key, { forcePinned: false });
			}
		};

		node.addEventListener('wheel', onWheel, { passive: true });
		node.addEventListener('touchstart', onTouchStart, { passive: true });
		node.addEventListener('touchmove', onTouchMove, { passive: true });
		node.addEventListener('pointerdown', onPointerDown, { passive: true });
		node.addEventListener('keydown', onKeyDown);
		node.addEventListener('scrollend', onScrollEnd, { passive: true });

		let observer: ResizeObserver | null = null;
		if (typeof ResizeObserver !== 'undefined') {
			const sync = () => {
				if (editingTurnId !== null || isTimelineHidden) return;
				const key = threadKey;
				// While a thread switch is restoring an anchored position, keep the anchor steady
				// as diagrams, images, or late folds settle instead of yanking to the bottom.
				if (pendingScrollRestore && pendingScrollRestore.key === key) {
					const resolved = resolveScrollRestoreTop(node, pendingScrollRestore.place);
					if (resolved.anchored && Math.abs(resolved.top - node.scrollTop) > 2) {
						setScrollTopProgrammatic(node, resolved.top);
					}
					return;
				}
				const maxScroll = node.scrollHeight - node.clientHeight;
				if (!pinnedToBottom && (drawnFrom > 0 || maxScroll >= 220)) return;
				if (smoothScrollTarget === 'top') return;
				pinElementToBottom(node);
				requestAnimationFrame(() => {
					if (editingTurnId !== null || isTimelineHidden || pendingScrollRestore !== null) return;
					const nextMax = node.scrollHeight - node.clientHeight;
					if (pinnedToBottom || (drawnFrom === 0 && nextMax < 220)) {
						pinElementToBottom(node);
					}
				});
			};
			observer = new ResizeObserver(sync);
			observer.observe(node);
			const inner = node.firstElementChild;
			if (inner) observer.observe(inner);
		}
		return {
			destroy() {
				observer?.disconnect();
				node.removeEventListener('wheel', onWheel);
				node.removeEventListener('touchstart', onTouchStart);
				node.removeEventListener('touchmove', onTouchMove);
				node.removeEventListener('pointerdown', onPointerDown);
				node.removeEventListener('keydown', onKeyDown);
				node.removeEventListener('scrollend', onScrollEnd);
			}
		};
	}

	function jumpToLatest(): void {
		if (!scrollEl) return;
		const key = threadKey;
		pendingScrollRestore = null;
		pendingOriginScroll = false;
		pinnedToBottom = true;
		showJump = false;
		clearSmoothScroll();
		smoothScrollTarget = 'bottom';
		// Record bottom intent immediately so switching threads mid-animation reopens at the bottom.
		if (key) saveCurrentScroll(scrollEl, key, { forcePinned: true });
		scrollEl.scrollTo({ top: scrollEl.scrollHeight, behavior: 'smooth' });
		smoothScrollTimer = setTimeout(() => {
			if (smoothScrollTarget !== 'bottom') return;
			clearSmoothScroll();
			if (scrollEl && pinnedToBottom && editingTurnId === null && threadKey === key) {
				pinElementToBottom(scrollEl);
				if (key) saveCurrentScroll(scrollEl, key, { forcePinned: true });
			}
		}, 700);
	}

	function triggerOriginScrollTop(): void {
		if (!scrollEl) return;
		pendingOriginScroll = false;
		clearSmoothScroll();
		smoothScrollTarget = 'top';
		scrollEl.scrollTo({ top: 0, behavior: 'smooth' });
		smoothScrollTimer = setTimeout(() => {
			if (smoothScrollTarget !== 'top') return;
			clearSmoothScroll();
			if (scrollEl && threadKey) saveCurrentScroll(scrollEl, threadKey, { forcePinned: false });
		}, 700);
	}

	function jumpToOriginDetails(): void {
		originExpanded = true;
		pinnedToBottom = false;
		pendingScrollRestore = null;
		drawn = { key: threadKey, from: null };
		pendingOriginScroll = true;
		void tick().then(() => {
			if (pendingOriginScroll && drawnFrom === 0) triggerOriginScrollTop();
		});
	}

	// Pin scroll cleanly when switching threads, receiving streaming chunks, or mounting bottom banners.
	let scrollSignal = $derived.by(() => {
		if (!thread) return 'none';
		const last = turns[turns.length - 1];
		const lastSteps = Array.isArray(last?.steps) ? last.steps.length : 0;
		const bannerState = isStopped ? 'stopped' : isFrozen ? 'frozen' : isPaused ? 'paused' : 'awake';
		return `${threadKey}:${turns.length}:${drawnFrom}:${drawnTurns.length}:${last?.id ?? ''}:${last?.assistant_md?.length ?? 0}:${lastSteps}:${bannerState}:${showDockApproval}:${wholeQueue.length}:${heldOpen}:${isTimelineHidden ? 1 : 0}:${loading ? 1 : 0}`;
	});

	let lastThreadKey = $state<string | null>(null);
	let lastSeenOptTurnId: string | null = null;
	// The place to put a thread back at, held until its anchor turn is mounted and laid out.
	let pendingScrollRestore: { key: string; place: ScrollPlace; tries: number; startedAt: number } | null = null;
	let pendingPrepend: { key: string; wasPinned: boolean; snapshot: PrependSnapshot | null } | null = null;
	let prevTrackedThreadKey: string | null = null;
	let prevDrawnState: { key: string | null; from: number } = { key: null, from: 0 };

	// Snapshot the outgoing thread directly from its DOM before Svelte swaps in the next thread,
	// and lock out stale/clamped scroll events until the incoming thread finishes positioning.
	$effect.pre(() => {
		const nextKey = threadKey;
		if (nextKey === prevTrackedThreadKey) return;
		const leavingKey = prevTrackedThreadKey;
		prevTrackedThreadKey = nextKey;

		untrack(() => {
			if (
				leavingKey &&
				activeScrollThreadKey === leavingKey &&
				pendingScrollRestore === null &&
				scrollEl &&
				!isTimelineHidden
			) {
				const maxScroll = Math.max(0, scrollEl.scrollHeight - scrollEl.clientHeight);
				const dist = maxScroll - scrollEl.scrollTop;
				const pinned =
					smoothScrollTarget === 'bottom'
						? true
						: smoothScrollTarget === 'top'
							? false
							: pinnedToBottom || dist <= 48;
				saveCurrentScroll(scrollEl, leavingKey, { forcePinned: pinned, fromDom: true });
			}
			activeScrollThreadKey = null;
			clearSmoothScroll();
			pendingOriginScroll = false;
			pendingPrepend = null;
			growing = false;
			if (drawn.key !== null) {
				drawn = { key: null, from: null };
			}
		});
	});

	// Capture the viewport anchor immediately before older turns prepend (via drawOlder or async fillStubs).
	$effect.pre(() => {
		const key = threadKey;
		const from = drawnFrom;
		const prev = prevDrawnState;
		prevDrawnState = { key, from };

		if (!key || prev.key !== key || from >= prev.from) return;
		untrack(() => {
			if (!scrollEl || isTimelineHidden || activeScrollThreadKey !== key) return;
			if (pendingScrollRestore !== null) return;
			pendingPrepend = {
				key,
				wasPinned: pinnedToBottom,
				snapshot: pinnedToBottom ? null : measurePrependAnchor(scrollEl)
			};
		});
	});

	// Compensate scroll immediately after older turns prepend (before paint) so pinned threads
	// stay at the bottom and scrolled-up threads stay on the exact same pixel.
	$effect(() => {
		const key = threadKey;
		const from = drawnFrom;
		const prep = pendingPrepend;
		untrack(() => {
			if (pendingOriginScroll && from === 0) {
				triggerOriginScrollTop();
			}
			if (!prep || prep.key !== key) return;
			pendingPrepend = null;
			const el = scrollEl;
			if (!el || isTimelineHidden) return;
			if (prep.wasPinned && pinnedToBottom && editingTurnId === null) {
				pinElementToBottom(el);
			} else if (!pinnedToBottom && pendingScrollRestore === null && prep.snapshot) {
				const targetTop = computePrependScrollTop(el, prep.snapshot);
				setScrollTopProgrammatic(el, targetTop);
				isScrolledFromTop = el.scrollTop > 4;
				showStickyTrigger = Boolean(thread?.trigger_origin && el.scrollTop > 56);
				saveCurrentScroll(el, key);
			}
		});
	});

	$effect(() => {
		return () => {
			clearSmoothScroll();
		};
	});

	$effect(() => {
		void scrollSignal;
		const el = scrollEl;
		const currentKey = threadKey;
		const threadSwitched = currentKey !== lastThreadKey;
		if (threadSwitched) {
			lastThreadKey = currentKey;
			const last = turns[turns.length - 1];
			lastSeenOptTurnId = last?.id.startsWith('opt-turn-') ? last.id : null;
			// A thread opens where it was left; one never read from above opens at its last message.
			const place = currentKey ? recallScroll(currentKey) : undefined;
			if (currentKey && place && !place.pinnedToBottom && !workspaceStore.findJumpTarget) {
				pinnedToBottom = false;
				pendingScrollRestore = { key: currentKey, place, tries: 0, startedAt: Date.now() };
			} else {
				pinnedToBottom = true;
				pendingScrollRestore = null;
			}
			showJump = false;
			isScrolledFromTop = false;
			showStickyTrigger = false;
			originExpanded = false;
			infoTurnId = null;
			visibleInlineApprovals = {};
			editingTurnId = null;
			editText = '';
			editAttachments = [];
		} else {
			// When the user submits a new prompt or reruns a turn while scrolled up, pin to bottom.
			const last = turns[turns.length - 1];
			if (last?.id.startsWith('opt-turn-') && last.id !== lastSeenOptTurnId) {
				lastSeenOptTurnId = last.id;
				pendingScrollRestore = null;
				clearSmoothScroll();
				pinnedToBottom = true;
				showJump = false;
				if (el && currentKey && !isTimelineHidden) {
					saveCurrentScroll(el, currentKey, { forcePinned: true });
				}
			}
		}
		if (isStartCanvas || isTimelineHidden || !el || !currentKey) return;
		if (pendingScrollRestore && pendingScrollRestore.key === currentKey) {
			const restore = pendingScrollRestore;
			let stale = false;
			let waitTimer: ReturnType<typeof setTimeout> | null = null;
			const settleRestore = (el: HTMLElement, resolvedTop: number, anchored: boolean) => {
				const max = Math.max(0, el.scrollHeight - el.clientHeight);
				setScrollTopProgrammatic(el, resolvedTop);
				restore.tries += 1;
				requestAnimationFrame(() => {
					if (stale || !scrollEl || isTimelineHidden || pendingScrollRestore !== restore) return;
					if (anchored) {
						const recheck = resolveScrollRestoreTop(scrollEl, restore.place);
						if (recheck.anchored && Math.abs(recheck.top - scrollEl.scrollTop) > 2) {
							setScrollTopProgrammatic(scrollEl, recheck.top);
						}
						pendingScrollRestore = null;
						activeScrollThreadKey = restore.key;
						const finalMax = Math.max(0, scrollEl.scrollHeight - scrollEl.clientHeight);
						const finalDist = finalMax - scrollEl.scrollTop;
						showJump = (drawnFrom > 0 || finalMax >= 220) && finalDist > 180;
						isScrolledFromTop = scrollEl.scrollTop > 4;
						showStickyTrigger = Boolean(thread?.trigger_origin && scrollEl.scrollTop > 56);
						saveCurrentScroll(scrollEl, restore.key, { forcePinned: false });
						return;
					}
					const timedOutNow = Date.now() - restore.startedAt > 2500;
					// Legacy entry without anchorTurnId, or anchor turn was removed (e.g. rewind).
					if (max >= restore.place.scrollTop || (!loading && restore.tries > 2) || timedOutNow) {
						pendingScrollRestore = null;
						activeScrollThreadKey = restore.key;
						const finalMax = Math.max(0, scrollEl.scrollHeight - scrollEl.clientHeight);
						const finalDist = finalMax - scrollEl.scrollTop;
						showJump = (drawnFrom > 0 || finalMax >= 220) && finalDist > 180;
						isScrolledFromTop = scrollEl.scrollTop > 4;
						showStickyTrigger = Boolean(thread?.trigger_origin && scrollEl.scrollTop > 56);
						saveCurrentScroll(scrollEl, restore.key, { forcePinned: false });
					}
				});
			};
			void tick().then(() => {
				if (stale || !scrollEl || isTimelineHidden || pendingScrollRestore !== restore) return;
				const resolved = resolveScrollRestoreTop(scrollEl, restore.place);
				const anchorExistsInTurns = Boolean(
					restore.place.anchorTurnId && turns.some((t) => t.id === restore.place.anchorTurnId)
				);
				const canFetchStubs = !isStopped && !isFrozen && !isPaused;
				const remainingMs = 2500 - (Date.now() - restore.startedAt);
				// If the saved anchor turn exists in the thread but is still a light-view stub
				// waiting on wantTurnsFrom, wait for it instead of clamping and saving a wrong offset.
				if (
					resolved.waitingForAnchor &&
					remainingMs > 0 &&
					((anchorExistsInTurns && canFetchStubs) || loading)
				) {
					waitTimer = setTimeout(() => {
						if (stale || !scrollEl || isTimelineHidden || pendingScrollRestore !== restore) return;
						const fallback = resolveScrollRestoreTop(scrollEl, restore.place);
						settleRestore(scrollEl, fallback.top, fallback.anchored);
					}, remainingMs);
					return;
				}
				settleRestore(scrollEl, resolved.top, resolved.anchored);
			});
			return () => {
				stale = true;
				if (waitTimer) clearTimeout(waitTimer);
			};
		}
		if (editingTurnId !== null || !pinnedToBottom) return;
		let cancelled = false;
		void tick().then(() => {
			if (cancelled || !scrollEl || isTimelineHidden || editingTurnId !== null || threadKey !== currentKey) return;
			pinElementToBottom(scrollEl);
			activeScrollThreadKey = currentKey;
			requestAnimationFrame(() => {
				if (
					!cancelled &&
					scrollEl &&
					!isTimelineHidden &&
					pinnedToBottom &&
					editingTurnId === null &&
					threadKey === currentKey
				) {
					pinElementToBottom(scrollEl);
				}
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
		const baseDir = thread?.worktree || workspaceStore.activeWorktreePath || undefined;
		const cacheKey = `${baseDir ?? ''}\0${source}`;
		if (cacheable) {
			const hit = mdRenderCache.get(cacheKey);
			if (hit !== undefined) {
				mdRenderCache.delete(cacheKey);
				mdRenderCache.set(cacheKey, hit);
				return hit;
			}
		}
		const out = renderMarkdown(source, { baseDir, streaming: !cacheable });
		// Skip caching blocks that still contain a pending lazy diagram placeholder so
		// re-renders after the diagram module loads emit the synchronous SVG directly.
		if (cacheable && !out.includes('data-ws-diagram-state="pending"')) {
			mdRenderCache.set(cacheKey, out);
			if (mdRenderCache.size > MAX_RENDER_CACHE) {
				const oldest = mdRenderCache.keys().next().value;
				if (oldest !== undefined) mdRenderCache.delete(oldest);
			}
		}
		return out;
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
			if (threadTarget) {
				await workspaceStore.forkThread(turnIdx, threadTarget.machine, threadTarget.threadId);
			} else {
				await workspaceStore.forkThread(turnIdx);
			}
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not branch thread'));
		} finally {
			forkingTurnId = null;
		}
	}

	async function wakeMachine(): Promise<void> {
		if (!machine || waking) return;
		waking = true;
		const words = machineWakeWords(machine);
		try {
			await workspaceStore.runLifecycle(machine.slug, isStopped ? 'start' : 'wake');
		} catch (err) {
			// If store surfaced an inline wakeError banner (e.g. plan_limit with Freeze-on-Swap),
			// avoid a duplicate error toast.
			if (workspaceStore.wakeError?.slug !== machine.slug) {
				toast.error(
					formatWorkspaceError(err, `Failed to ${words.verb.toLowerCase()} machine`)
				);
			}
		} finally {
			waking = false;
		}
	}

	async function executeRestartMachine(targetSlug: string): Promise<void> {
		if (!targetSlug || restarting) return;
		try {
			await workspaceStore.restartMachine(targetSlug);
		} catch {
			// Store already reports the failure toast.
		}
	}

	function handleRestartMachine(): void {
		if (!machine || restarting) return;
		if (machine.state === 'running') {
			pendingRestartMachine = machine;
			return;
		}
		void executeRestartMachine(machine.slug);
	}

	async function confirmRestartMachine(): Promise<void> {
		const target = pendingRestartMachine;
		if (!target || restarting) return;
		try {
			await executeRestartMachine(target.slug);
		} finally {
			pendingRestartMachine = null;
		}
	}

	$effect(() => {
		void thread?.id;
		failedAttIds = {};
	});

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

	function attachmentFailKey(att: AttachmentRef, idx: number, imgSrc: string): string {
		return `${att.id || att.url || `${att.name}-${idx}`}\0${imgSrc}`;
	}

	function markAttachmentFailed(failKey: string): void {
		if (failedAttIds[failKey]) return;
		failedAttIds = { ...failedAttIds, [failKey]: true };
	}

	function handleFileAttachmentClick(e: MouseEvent, att: AttachmentRef): void {
		if (att.path) {
			e.preventDefault();
			workspaceStore.openFile(att.path);
			return;
		}
		if (!api.needsAttachmentHydration?.() || !machine) return;
		const url = att.url || att.preview_url || '';
		if (!url.startsWith('/api/v1/')) return;
		e.preventDefault();
		void api.downloadHostedAttachment(machine.slug, att).catch((err) => {
			toast.error(err instanceof Error ? err.message : 'Download failed');
		});
	}

	async function sendQueuedNow(q: QueuedMessage): Promise<void> {
		try {
			if (threadTarget) {
				await workspaceStore.deleteQueuedMessage(q.id, threadTarget);
				await workspaceStore.sendMessage(
					q.text,
					{
						mode: 'steer',
						force: true,
						attachments: q.attachments
					},
					threadTarget
				);
			} else {
				await workspaceStore.deleteQueuedMessage(q.id);
				await workspaceStore.sendMessage(q.text, {
					mode: 'steer',
					force: true,
					attachments: q.attachments
				});
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to send queued prompt');
		}
	}

	async function editQueued(q: QueuedMessage): Promise<void> {
		const targetThreadId = thread?.id ?? threadTarget?.threadId;
		try {
			if (threadTarget) {
				await workspaceStore.deleteQueuedMessage(q.id, threadTarget);
				if (
					workspaceStore.sideThread?.machine !== threadTarget.machine ||
					workspaceStore.sideThread?.threadId !== threadTarget.threadId
				) {
					return;
				}
				const existing = workspaceStore.getComposerDraft(threadTarget).trimEnd();
				workspaceStore.setComposerDraft(existing ? `${existing}\n${q.text}` : q.text, threadTarget);
				if (q.attachments && q.attachments.length > 0) {
					for (const att of q.attachments) {
						workspaceStore.attachToComposer(att, undefined, threadTarget);
					}
				}
				workspaceStore.setFocusedPane?.(pane);
				workspaceStore.focusComposer();
			} else {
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
				workspaceStore.setFocusedPane?.(pane);
				workspaceStore.focusComposer();
			}
		} catch (err) {
			if (err instanceof api.WorkspaceApiError && err.status === 404) {
				void (threadTarget
					? workspaceStore.refreshThread(threadTarget)
					: workspaceStore.refreshActiveThread());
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
		pendingScrollRestore = null;
		activeScrollThreadKey = threadKey;
		clearSmoothScroll();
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
			if (threadTarget) {
				await workspaceStore.rerunTurn(turnIdx, trimmed, editAttachments, threadTarget);
			} else {
				await workspaceStore.rerunTurn(turnIdx, trimmed, editAttachments);
			}
			cancelEditTurn();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to rerun turn');
		} finally {
			editBusy = false;
		}
	}

	let lastTurn = $derived(turns.length > 0 ? turns[turns.length - 1] : undefined);

	// A CLI that is logged out prints its own "not logged in" line a moment
	// before the turn ends with error_code, and the login card then replaces
	// it: a flash of raw error. While the turn's agent is not known to be
	// logged in, a turn's first text waits this long before it is drawn. An
	// agent that reads logged in pays nothing.
	const FIRST_TEXT_HOLD_MS = 450;
	let firstText = $state<{ id: string; at: number } | null>(null);
	let firstTextTick = $state(0);
	// The id alone: a turn that is fetched again, as after each reconnect, is a
	// new object, and what it shows must not go away for another wait.
	let turnWithText = $derived(lastTurn?.assistant_md ? lastTurn.id : undefined);

	$effect(() => {
		const id = turnWithText;
		if (!id) return;
		firstText = { id, at: Date.now() };
		const timer = setTimeout(() => (firstTextTick += 1), FIRST_TEXT_HOLD_MS + 20);
		return () => clearTimeout(timer);
	});

	function holdsFirstText(turn: Turn, active: boolean): boolean {
		if (!active || !loginsOn || turn.error_code || turn.steps.length > 0) return false;
		const entry = agentLogins.find(thread?.machine, turn.agent ?? thread?.agent);
		if (!entry || !canLogIn(entry) || entry.login === 'logged_in') return false;
		void firstTextTick;
		return firstText?.id !== turn.id || Date.now() - firstText.at < FIRST_TEXT_HOLD_MS;
	}
	let showPlanHandoff = $derived(
		Boolean(
			thread &&
				thread.access_mode === 'plan' &&
				thread.status !== 'working' &&
				thread.status !== 'error' &&
				lastTurn &&
				!lastTurn.streaming &&
				!lastTurn.plan_approved &&
				!isCompactionTurn(lastTurn) &&
				Boolean(lastTurn.plan_ready)
		)
	);

	async function handleApprovePlan(): Promise<void> {
		if (approvingPlan) return;
		approvingPlan = true;
		try {
			if (threadTarget) {
				await workspaceStore.approvePlanAndBuild(threadTarget);
			} else {
				await workspaceStore.approvePlanAndBuild();
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not start build');
		} finally {
			approvingPlan = false;
		}
	}

	function removeQueued(q: QueuedMessage): void {
		if (threadTarget) {
			void workspaceStore.deleteQueuedMessage(q.id, threadTarget);
		} else {
			void workspaceStore.deleteQueuedMessage(q.id);
		}
	}

	// Right-click menus (contextMenu.svelte.ts). One target on the timeline answers
	// for the rendered markdown and for the turn under the pointer. A streaming
	// turn replaces its nodes while the menu is open, so a row keeps the turn's id
	// and finds the turn again when it runs. Every call passes `threadTarget`, so
	// the side pane acts on its own thread.

	function findInThisThread(): void {
		workspaceStore.setFocusedPane(pane);
		workspaceStore.openFindInThread();
	}

	const findRow: ContextMenuInput = {
		type: 'item',
		id: 'find',
		label: 'Find in thread',
		icon: 'search',
		shortcut: '⌘F',
		run: findInThisThread
	};

	function onTurn(turnId: string, act: (turn: Turn, turnIdx: number) => void): () => void {
		return () => {
			const idx = turns.findIndex((t) => t.id === turnId);
			if (idx >= 0) act(turns[idx], idx);
		};
	}

	function blankTimelineRows(): ContextMenuInput[] {
		return [
			findRow,
			showJump && {
				type: 'item',
				id: 'jump-latest',
				label: 'Jump to latest',
				icon: 'arrow-down',
				run: jumpToLatest
			},
			SEPARATOR,
			{
				type: 'submenu',
				id: 'text-size',
				label: 'Text size',
				icon: 'zoom-in',
				items: [
					{
						type: 'item',
						id: 'text-larger',
						label: 'Larger',
						shortcut: '⌘⇧+',
						run: () => void workspaceStore.adjustChatFontSize(1)
					},
					{
						type: 'item',
						id: 'text-smaller',
						label: 'Smaller',
						shortcut: '⌘⇧-',
						run: () => void workspaceStore.adjustChatFontSize(-1)
					},
					{
						type: 'item',
						id: 'text-reset',
						label: 'Reset',
						shortcut: '⌘⇧0',
						run: () => void workspaceStore.resetChatFontSize()
					}
				]
			}
		];
	}

	function userMessageRows(turn: Turn): ContextMenuInput[] {
		const prompt = turn.prompt ?? '';
		const working = thread?.status === 'working';
		const plain = !turn.system_note && editingTurnId === null;
		const expanded = Boolean(expandedPrompts[turn.id]);
		return [
			Boolean(prompt) && {
				type: 'item',
				id: 'copy-message',
				label: 'Copy message',
				icon: 'copy',
				run: () => copyToClipboard(prompt, 'Message copied')
			},
			plain &&
				!working && {
					type: 'item',
					id: 'edit-message',
					label: 'Edit',
					icon: 'edit',
					run: onTurn(turn.id, (t) => void beginEditTurn(t))
				},
			plain && {
				type: 'item',
				id: 'rewind',
				label: 'Rewind to here',
				icon: 'history',
				disabled: working || rewinding,
				// Opens the dialog that asks first (RewindDialog).
				run: onTurn(turn.id, (t, idx) => void openRewindDialog(t, idx))
			},
			isLongPrompt(prompt) && {
				type: 'item',
				id: 'toggle-prompt',
				label: expanded ? 'Collapse prompt' : 'Show full prompt',
				icon: expanded ? 'chevron-up' : 'chevron-down',
				run: () => togglePromptExpand(turn.id)
			}
		];
	}

	function assistantReplyRows(turn: Turn): ContextMenuInput[] {
		return [
			Boolean(turn.assistant_md) && {
				type: 'item',
				id: 'copy-reply',
				label: 'Copy reply',
				icon: 'copy',
				run: onTurn(turn.id, (t) => copyTurnResponse(t))
			},
			Boolean(turn.prompt) &&
				!turn.system_note && {
					type: 'item',
					id: 'branch',
					label: 'Branch from here',
					icon: 'fork',
					disabled: forkingTurnId !== null,
					run: onTurn(turn.id, (t, idx) => void branchTurn(t, idx))
				},
			findRow
		];
	}

	function timelineContextMenu(event: MouseEvent, root: Element): ContextMenuInput[] | null {
		const target =
			event.target instanceof Element
				? event.target
				: event.target instanceof Node
					? event.target.parentElement
					: null;
		if (!target || !thread) return null;
		// Cards that ask for an answer, the edit box and the plan bar have no menu of ours.
		if (target.closest('.user-edit-box, .inline-approval-wrap, .plan-handoff-bar')) return null;

		const turnEl = target.closest<HTMLElement>('[data-turn-id]');
		const turnId = turnEl?.dataset.turnId;
		const turnIdx = turnId ? turns.findIndex((t) => t.id === turnId) : -1;
		const turn = turnIdx >= 0 ? turns[turnIdx] : undefined;
		const pointer = markdownContextRows(event, {
			root,
			within: turnEl ?? root,
			threadTarget
		});

		let message: ContextMenuInput[];
		if (!turn) {
			message = blankTimelineRows();
		} else if (turn.streaming || (turnIdx === turns.length - 1 && thread.status === 'working')) {
			message = [findRow];
		} else if (target.closest('.user-bubble')) {
			message = userMessageRows(turn);
		} else if (target.closest('.ws-md, .turn-foot')) {
			message = assistantReplyRows(turn);
		} else {
			message = blankTimelineRows();
		}
		return menuOrNull([...pointer, SEPARATOR, ...message]);
	}

	function attachmentContextMenu(
		turnAtts: AttachmentRef[],
		att: AttachmentRef
	): ContextMenuInput[] | null {
		const path = att.path ?? '';
		const copyPath: ContextMenuInput = Boolean(path) && {
			type: 'item',
			id: 'copy-path',
			label: 'Copy path',
			icon: 'copy',
			run: () => copyToClipboard(path, 'Path copied')
		};
		if (isImageAttachment(att)) {
			return menuOrNull([
				{
					type: 'item',
					id: 'view-image',
					label: 'View',
					icon: 'maximize',
					run: () => {
						const focused = document.activeElement;
						const back = focused instanceof HTMLElement ? focused : scrollEl;
						if (back) openLightbox(turnAtts, att, back);
					}
				},
				copyPath
			]);
		}
		return menuOrNull([
			Boolean(path) && {
				type: 'item',
				id: 'open-file',
				label: 'Open',
				icon: 'file',
				run: () => workspaceStore.openFile(path)
			},
			copyPath
		]);
	}

	function queuedContextMenu(item: QueuedMessage): ContextMenuInput[] {
		return [
			!manualCompacting && {
				type: 'item',
				id: 'send-now',
				label: 'Send now',
				icon: 'send',
				run: () => sendQueuedNow(item)
			},
			{ type: 'item', id: 'edit-queued', label: 'Edit', icon: 'edit', run: () => editQueued(item) },
			{
				type: 'item',
				id: 'remove-queued',
				label: 'Remove',
				icon: 'x',
				run: () => removeQueued(item)
			}
		];
	}

	// An agent's held message is the only copy of what it reported: removing it asks first.
	let pendingHeldRemoval = $state<QueuedMessage | null>(null);
	$effect(() => {
		// The message went on, or was removed elsewhere: the question goes with it.
		const asked = pendingHeldRemoval;
		if (asked && !heldFromAgents.some((q) => q.id === asked.id)) pendingHeldRemoval = null;
	});

	function startQuickPrompt(prompt: string): void {
		if (machine && isMachineTransitional(machine)) {
			workspaceStore.composerDraft = prompt;
			return;
		}
		workspaceStore.createThread({ prompt }).catch((err: unknown) => {
			toast.error(err instanceof Error ? err.message : 'Failed to start task');
		});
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

	$effect(() => {
		if (!infoTurnId || typeof window === 'undefined') return;
		const onCaptureEscape = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			e.preventDefault();
			e.stopImmediatePropagation();
			infoTurnId = null;
		};
		window.addEventListener('keydown', onCaptureEscape, true);
		return () => {
			window.removeEventListener('keydown', onCaptureEscape, true);
		};
	});
</script>

<svelte:window onclick={handleWindowClick} />

{#snippet machineRestBanner()}
	{#if wakeError}
		<div class="rest-banner rest-banner--error" role="alert">
			<span class="rest-info">
				<Icons name="alert" size={14} />
				<span>{wakeError.message}</span>
			</span>
			<div class="rest-banner-actions">
				{#if wakeError.isMemoryFull && wakeError.swapOptions?.length}
					{#each wakeError.swapOptions as opt (opt.key)}
						<button
							type="button"
							class="rest-wake rest-wake--primary ws-interactive"
							onclick={() => void workspaceStore.swapFreezeAndOpen(opt.ids, opt.slugs)}
						>
							{opt.label}
						</button>
					{/each}
				{/if}
				{#if wakeError.isMemoryFull}
					{#if workspaceMode.isHosted && workspaceHost.kind !== 'desktop'}
						<a href={resolve('/projects')} class="rest-wake wake-card-link ws-interactive">
							Manage machines
						</a>
					{:else}
						<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
						<a
							href={hostedDashboardUrl('/projects')}
							target="_blank"
							rel="noopener noreferrer"
							class="rest-wake wake-card-link ws-interactive"
							onclick={(e) => {
								e.preventDefault();
								void workspaceHost.openExternal(hostedDashboardUrl('/projects'));
							}}
						>
							Manage machines
						</a>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					{/if}
				{/if}
				<button
					type="button"
					class="rest-wake {wakeError.isMemoryFull && wakeError.swapOptions?.length
						? ''
						: 'rest-wake--primary'} ws-interactive"
					onclick={() => void workspaceStore.retryWake()}
				>
					Retry
				</button>
			</div>
		</div>
	{:else if wakingState || (activeWakeTier && machine)}
		{@const bannerTier = wakingState?.tier ?? activeWakeTier ?? 'paused'}
		{@const bannerSlug = wakingState?.slug ?? machine?.slug ?? ''}
		<div class="rest-banner rest-banner--waking" aria-busy="true" aria-live="polite">
			<span class="rest-info">
				{#if bannerTier === 'frozen'}
					<Snowflake size={13} />
				{:else}
					<WorkMark />
				{/if}
				<span class="ws-text-shimmer">
					{bannerTier === 'frozen'
						? `Thawing ${bannerSlug} from saved memory…`
						: `${wakeWords(bannerTier).doing} ${bannerSlug}…`}
				</span>
				{#if wakeElapsedSec >= 3}
					<span class="wake-elapsed ws-tabular">{wakeElapsedSec}s</span>
				{/if}
			</span>
			{#if wakingState}
				<button
					type="button"
					class="rest-wake ws-interactive"
					onclick={() => workspaceStore.cancelWakeView()}
				>
					Cancel
				</button>
			{/if}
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
				{waking ? 'Thawing…' : 'Thaw'}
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
				{waking ? 'Resuming…' : 'Resume'}
			</button>
		</div>
	{:else if machine && isMachineTransitional(machine)}
		<div class="rest-banner rest-banner--waking" aria-busy="true" aria-live="polite">
			<span class="rest-info">
				<WorkMark />
				<span class="ws-text-shimmer">{transitionalBannerText(machine)}</span>
			</span>
		</div>
	{/if}
{/snippet}

{#snippet findBar()}
	<ThreadSearchBar
		bind:query={findQuery}
		bind:caseSensitive={findCase}
		bind:wholeWord={findWord}
		bind:regex={findRegex}
		bind:scope={findScope}
		bind:onlyMatches={findOnlyMatches}
		hasThread={!isStartCanvas}
		count={findHits.length}
		activeIndex={findActive}
		capped={findCapped}
		error={findModel.error}
		matches={findModel.matches}
		activeMatchId={findActiveMatchId}
		onstep={stepFind}
		onselect={selectFindMatch}
	/>
{/snippet}

{#snippet goalExchangeRows()}
	{#if goalExchange}
		{@const reply = goalExchange.assistant_md.trim()}
		<dl
			class="goal-said"
			use:workspaceMarkdown={{
				machine: thread?.machine || machine?.slug || '',
				worktree: thread?.worktree || workspaceStore.activeWorktreePath || undefined
			}}
		>
			<dt>You</dt>
			<dd class="goal-said-you">{goalExchange.prompt.trim()}</dd>
			<dt>{leadName(thread, { start: true })}</dt>
			<dd>
				{#if reply}
					<div class="ws-md">
						{#each splitAssistantMarkdownBlocks(reply) as block, blockIdx (blockIdx)}
							<div class="ws-md-block">
								<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderAssistantMarkdown wraps renderMarkdown which escapes raw HTML -->
								{@html renderAssistantMarkdown(block, !goalExchangeLive)}
							</div>
						{/each}
					</div>
				{:else if goalExchangeLive}
					<span class="ws-text-shimmer">Working</span>
				{:else}
					<span class="goal-said-none">No answer in words.</span>
				{/if}
			</dd>
		</dl>
	{/if}
{/snippet}

<div
	class="canvas"
	class:is-goal={Boolean(leadGoal)}
	class:is-split={isSplit}
	role="presentation"
	data-testid={isSplit ? 'split-thread-canvas' : 'main-thread-canvas'}
	onpointerdown={() => workspaceStore.setFocusedPane?.(pane)}
	onfocusin={() => workspaceStore.setFocusedPane?.(pane)}
>
	{#if isSplit && !isMobile && threadTarget}
		<SplitThreadHead
			{threadTarget}
			{fullWidth}
			focused={isFocusedPane}
			onPromote={onOpenFull}
			{onToggleFullWidth}
			{onClose}
		/>
	{/if}
	{#if desktopNeedsSignIn}
		<DesktopSignInView />
	{:else if unavailable && machine}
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
						onclick={handleRestartMachine}
					>
						{restarting ? 'Restarting…' : 'Restart machine'}
					</button>
				</div>
			</section>
		</div>
	{:else if isBooting || isLoadingUncachedThread}
		<div class="start-scroll ws-scroll">
			<div class="thread-skeleton" aria-busy="true" aria-label="Loading thread">
				{#if summary?.title}
					<div class="thread-skeleton-title">{summary.title}</div>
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
							Could not {wakeWords(wakeError.tier).verb.toLowerCase()}
							<span class="ws-mono">{wakeError.slug}</span>
						</h2>
					</div>
					{#if wakeError.threadTitle}
						<p class="wake-card-thread">{wakeError.threadTitle}</p>
					{/if}
					<p class="wake-card-body">{wakeError.message}</p>
					<div class="wake-card-actions">
						{#if wakeError.isMemoryFull && wakeError.swapOptions?.length}
							{#each wakeError.swapOptions as opt (opt.key)}
								<button
									type="button"
									class="rest-wake rest-wake--primary ws-interactive"
									onclick={() => void workspaceStore.swapFreezeAndOpen(opt.ids, opt.slugs)}
								>
									{opt.label}
								</button>
							{/each}
							<button
								type="button"
								class="rest-wake ws-interactive"
								onclick={() => void workspaceStore.retryWake()}
							>
								Retry
							</button>
						{:else}
							<button
								type="button"
								class="rest-wake rest-wake--primary ws-interactive"
								onclick={() => void workspaceStore.retryWake()}
							>
								Retry
							</button>
						{/if}
						{#if wakeError.isMemoryFull}
							{#if workspaceMode.isHosted && workspaceHost.kind !== 'desktop'}
								<a href={resolve('/projects')} class="rest-wake wake-card-link ws-interactive">
									Manage machines
								</a>
							{:else}
								<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
								<a
									href={hostedDashboardUrl('/projects')}
									target="_blank"
									rel="noopener noreferrer"
									class="rest-wake wake-card-link ws-interactive"
									onclick={(e) => {
										e.preventDefault();
										void workspaceHost.openExternal(hostedDashboardUrl('/projects'));
									}}
								>
									Manage machines
								</a>
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
							{/if}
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
								<WorkMark />
							{/if}
						</span>
						<h2 class="wake-card-heading ws-text-shimmer">
							{`${wakeWords(wakingState.tier).doing} ${wakingState.slug}…`}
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
			{:else if stoppedUncachedThread && machine}
				<section class="wake-card" data-testid="stopped-thread-card">
					<div class="wake-card-head">
						<span class="ws-dot-stopped" aria-hidden="true"></span>
						<h2 class="wake-card-heading">{machine.slug} is stopped</h2>
					</div>
					{#if workspaceStore.activeThreadSummary?.title}
						<p class="wake-card-thread">{workspaceStore.activeThreadSummary.title}</p>
					{/if}
					<p class="wake-card-body">
						This thread is not saved on this device. Start the machine to load it.
					</p>
					{#if machine.state === 'stopped'}
						<div class="wake-card-actions">
							<button
								type="button"
								class="rest-wake rest-wake--primary ws-interactive"
								disabled={waking}
								onclick={() => void wakeMachine()}
							>
								{waking ? 'Starting…' : 'Start'}
							</button>
						</div>
					{/if}
				</section>
			{/if}
		</div>
	{:else if isStartCanvas && composerLocked}
		<StartMachineView
			trial={workspaceTrialOffer}
			trialDays={cloudTrial?.days ?? 7}
			signedInCli={workspaceHost.kind === 'desktop'}
			loadError={canvasError}
			{onOpenSetupGuide}
		/>
	{:else if isStartCanvas}
		<!-- Centered Serene Start Canvas (Empty / Draft New Task) -->
		{#if findOpen && workspaceStore.findMode === 'all'}
			{@render findBar()}
		{/if}
		<div class="start-scroll ws-scroll">
			<div class="start-center">
				{#if canvasError && !thread}
					<div class="canvas-error">
						<Icons name="alert" size={15} />
						<span>{canvasError}</span>
					</div>
				{/if}

				<div class="start-header">
					<h2 class="start-heading">What would you like to work on?</h2>
				</div>

				{@render machineRestBanner()}

				{#if startLoginChoices.length > 0 && machine}
					<div class="start-login">
						<StartLoginStep
							choices={startLoginChoices}
							onLogin={(agent) => agentLogins.open(machine.slug, agent)}
						/>
					</div>
				{/if}
				<div class="start-composer">
					{#if isFocusedPane}
						<AsideCard />
					{/if}
					<ComposerBar hero={true} {threadTarget} {pane} onPreviewImage={openLightbox} />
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
		{#if leadGoal && goalView}
			<GoalPage
				goal={leadGoal}
				view={goalView}
				exchange={goalExchange ? goalExchangeRows : undefined}
				exchangeTurnId={goalExchange?.id}
			/>
		{/if}

		{#if thread?.trigger_origin && showStickyTrigger && goalView !== 'page'}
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

		<div
			class="timeline-stage"
			class:is-under-goal={goalView === 'page' || leadGoalPending}
			style:--ws-chat-font-size={`${workspaceStore.chatFontSize}px`}
		>
			{#if findOpen}
				{@render findBar()}
				{#if findLive && findTicks.length > 0}
					<SearchOverviewRuler
						ticks={findTicks}
						activeIndex={findActive}
						onselect={selectFindIndex}
					/>
				{/if}
			{/if}
			{#if isScrolledFromTop}
				<div class="timeline-top-fade" aria-hidden="true"></div>
			{/if}
			<div
				class="timeline-scroll ws-scroll"
				bind:this={scrollEl}
				onscroll={handleScroll}
				use:workspaceMarkdown={{
					machine: thread?.machine || machine?.slug || '',
					worktree: thread?.worktree || workspaceStore.activeWorktreePath || undefined
				}}
				use:pinOnResize
				use:contextMenuTarget={{ label: 'Message actions', build: timelineContextMenu }}
				role="region"
				aria-label="Thread conversation"
			>
			<div
				class="timeline-inner"
				class:has-find={findOpen}
				class:has-rest-banner={Boolean(wakingState || wakeError || (machine && (isFrozen || isPaused || isStopped)))}
			>
				{#if isSplit && canvasError && !thread}
					<div class="canvas-error">
						<Icons name="alert" size={15} />
						<span>{canvasError}</span>
						<button
							type="button"
							class="rest-wake ws-interactive"
							onclick={() => void workspaceStore.refreshThread(threadTarget)}
						>
							Try again
						</button>
					</div>
				{/if}
				{#if thread?.trigger_origin && drawnFrom === 0}
					<div class="turn-origin">
						<TriggerOriginCard origin={thread.trigger_origin} bind:expanded={originExpanded} />
					</div>
				{/if}

				{#each drawnTurns as turn, drawnIdx (turn.id)}
					{@const turnIdx = drawnFrom + drawnIdx}
					{@const prevTurn = turnIdx > 0 ? turns[turnIdx - 1] : undefined}
					{@const showNote = showsSystemNote(turn, prevTurn)}
					{@const isTurnActive = Boolean(
						turn.streaming || (turnIdx === turns.length - 1 && thread?.status === 'working')
					)}
					{@const turnSegments = buildTurnSegments(turn)}
					{@const lastTurnSeg = turnSegments[turnSegments.length - 1]}
					{@const waitingAfterSettledApproval =
						lastTurnSeg?.kind === 'approval' && lastTurnSeg.approval.status !== 'pending'}
					{@const loginAgent = loginsOn ? turnLoginAgent(turn, thread?.agent) : undefined}
					{@const holdText = holdsFirstText(turn, isTurnActive)}
					{@const limit = turnLimit(turn)}
					{@const showReply =
						hasRealAssistantReply(turn) &&
						!loginAgent &&
						(!limit || Boolean(withoutLimitError(turn.assistant_md ?? '').trim()))}
					{@const turnPausedForApproval = Boolean(
						turnHasPendingApproval(turn) ||
							(turnIdx === turns.length - 1 &&
								(thread?.status === 'needs_you' ||
									pendingApprovals.some(
										(a) =>
											(a.kind === 'tool_exec' || a.kind === 'questionnaire') &&
											a.status === 'pending'
									)))
					)}
					{@const hasInfoMeta = Boolean(
						turn.context_tokens > 0 ||
							turn.output_tokens > 0 ||
							thread?.model ||
							(turn.duration_ms && turn.duration_ms > 0)
					)}
					{@const peerTurn = parseTurnPeerMessage(turn)}
					<article
						class="turn"
						class:is-find-hidden={findFiltering && !findModel.matchedTurnIds.has(turn.id)}
						data-turn-id={turn.id}
					>
						{#if turn.system_note}
							<!-- The card of a `!` command says itself what it is. -->
							{#if showNote && turn.system_note !== 'Shell command'}
								<div class="system-note-line">
									{#if !isTurnActive && !isCompactionNote(turn.system_note)}
										<span class="system-note-check" aria-hidden="true">
											<Icons name="check" size={12} />
										</span>
									{/if}
									<span>{turn.system_note}</span>
								</div>
							{/if}
						{/if}
						<!-- The turn that went on after a limit carries what the person wrote
						     meanwhile, and the turn that took a goal to its lead carries the goal:
						     their bubble, under the note. -->
						{#if turn.system_note && !((isContinuedTurn(turn) || isGoalNoteTurn(turn)) && turn.prompt)}
							<!-- the note stands alone -->
						{:else if peerTurn}
							<PeerMessageCard {turn} peer={peerTurn} machine={thread?.machine} />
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
										turnHasAnyApproval(turn)}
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
													<kbd class="ws-kbd edit-kbd-inv">{formatShortcut('⌘↵')}</kbd>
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
													{#if isImageAttachment(att)}
														{@const imgSrc = resolveRenderableImageSrc(att)}
														{@const failKey = attachmentFailKey(att, attIdx, imgSrc)}
														{@const isHydrating =
															!imgSrc &&
															Boolean(
																thread &&
																	workspaceStore.isAttachmentHydrating?.(
																		thread.machine,
																		thread.id,
																		att
																	)
															)}
														{#if imgSrc && !failedAttIds[failKey]}
															<button
																type="button"
																class="user-att-img-btn ws-interactive"
																class:is-single-img={imageAttCount === 1}
																aria-label={`View ${att.name}`}
																use:contextMenuTarget={{
																	label: 'Attachment actions',
																	build: () => attachmentContextMenu(turnAtts, att)
																}}
																onclick={(e) => openLightbox(turnAtts, att, e.currentTarget)}
															>
																<img
																	class="user-att-img"
																	src={imgSrc}
																	alt={att.name}
																	onerror={() => markAttachmentFailed(failKey)}
																/>
															</button>
														{:else if isHydrating}
															<span
																class="user-att-img-loading"
																class:is-single-img={imageAttCount === 1}
																role="status"
																aria-label={`Loading ${att.name}`}
															>
																<WorkMark />
															</span>
														{:else}
															<span
																class="user-att-broken"
																role="img"
																aria-label={`${att.name} (Image unavailable)`}
															>
																<Icons name="camera" size={12} />
																<span class="ws-mono user-att-fname">{att.name}</span>
																<span class="user-att-broken-meta">Image unavailable</span>
															</span>
														{/if}
													{:else if attUrl}
														<!-- eslint-disable svelte/no-navigation-without-resolve -- attachment API download URL, not an app route -->
														<a
															class="user-att-file ws-interactive"
															href={attUrl}
															download={att.name}
															use:contextMenuTarget={{
																label: 'Attachment actions',
																build: () => attachmentContextMenu(turnAtts, att)
															}}
															onclick={(e) => handleFileAttachmentClick(e, att)}
														>
															<Icons name="file" size={12} />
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
															use:contextMenuTarget={{
																label: 'Attachment actions',
																build: () => attachmentContextMenu(turnAtts, att)
															}}
															onclick={() => workspaceStore.openFile(att.path!)}
														>
															<Icons name="file" size={12} />
															<span class="ws-mono user-att-fname">{att.name}</span>
															{#if sizeText}
																<span class="user-att-fsize ws-tabular">{sizeText}</span>
															{/if}
														</button>
													{:else}
														<span class="user-att-file">
															<Icons name="file" size={12} />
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
										{@const rewindDisabled = thread?.status === 'working' || rewinding}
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
														: 'Rewind thread to before this message'}
													onclick={() => void openRewindDialog(turn, turnIdx)}
												>
													<Icons name="arrow-left" size={12} />
													<span>Rewind</span>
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

						{#each turnSegments as seg, segIdx (seg.id)}
							{#if seg.kind === 'steps'}
								<WorkLogFold
									steps={seg.steps}
									machine={thread?.machine || machineSlug}
									worktree={thread?.worktree || workspaceStore.activeWorktreePath || undefined}
									streaming={isTurnActive &&
										(segIdx === turnSegments.length - 1 ||
											seg.steps.some((s) => s.status === 'running'))}
									paused={turnPausedForApproval}
									durationMs={turnSegments.length === 1 ? turn.duration_ms : undefined}
									shell={turn.system_note === 'Shell command'}
									focusStepRequest={foldFocus?.turnId === turn.id ? foldFocus : null}
									loadText={(ids) =>
										thread
											? workspaceStore.loadStepText(thread.machine, thread.id, turn.id, ids)
											: Promise.resolve(false)}
								/>
							{:else if seg.kind === 'compaction'}
								<CompactionRow
									step={turn.steps.find((st) => st.id === seg.step.id) ?? seg.step}
									live={isTurnActive}
									focusRequest={foldFocus?.turnId === turn.id ? foldFocus : null}
								>
									{#snippet summary(md: string)}
										<div class="ws-md">
											{#each splitAssistantMarkdownBlocks(md) as block, blockIdx (blockIdx)}
												<div class="ws-md-block">
													<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderAssistantMarkdown wraps renderMarkdown which escapes raw HTML -->
													{@html renderAssistantMarkdown(block)}
												</div>
											{/each}
										</div>
									{/snippet}
								</CompactionRow>
							{:else if seg.kind === 'peer_send'}
								<PeerSendCard step={seg.step} machine={thread?.machine} />
							{:else if seg.kind === 'peer_wait'}
								<PeerWaitCard step={seg.step} machine={thread?.machine} />
							{:else if seg.kind === 'approval'}
								<div
									class="inline-approval-wrap"
									use:observeInlineApproval={{
										id: seg.approval.id,
										isPending: seg.approval.status === 'pending'
									}}
								>
									<ApprovalCard approval={seg.approval} />
								</div>
							{:else}
								{@const isStreamingSeg = isTurnActive && segIdx === turnSegments.length - 1}
								{@const segText = holdText
									? ''
									: loginAgent
										? withoutLoginError(seg.text, turn.steps.length > 0)
										: limit
											? withoutLimitError(seg.text)
											: seg.text}
								{@const mdBlocks = segText ? splitAssistantMarkdownBlocks(segText) : []}
								{#if mdBlocks.length > 0}
									<div class="ws-md">
										{#each mdBlocks as block, blockIdx (`${seg.id}:b:${blockIdx}`)}
											<div class="ws-md-block">
												<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderAssistantMarkdown wraps renderMarkdown which escapes raw HTML -->
												{@html renderAssistantMarkdown(
													block,
													!isStreamingSeg || blockIdx < mdBlocks.length - 1
												)}
											</div>
										{/each}
									</div>
								{/if}
							{/if}
						{/each}

						{#if isTurnActive && !turnPausedForApproval && (holdText || waitingAfterSettledApproval || (turnSegments.length === 0 && !showReply))}
							{#if turnIdx === turns.length - 1 && turnWaitingOnWakeTier}
								<div
									class="stream-wait stream-wait--waking"
									data-testid="turn-waking-status"
									aria-live="polite"
								>
									{#if turnWaitingOnWakeTier === 'frozen'}
										<Snowflake size={13} />
									{/if}
									<span class="ws-text-shimmer">
										{`${wakeWords(turnWaitingOnWakeTier).doing} ${thread?.machine || machineSlug}…`}
									</span>
									{#if wakeElapsedSec >= 3}
										<span class="wake-elapsed ws-tabular">{wakeElapsedSec}s</span>
									{/if}
								</div>
							{:else}
								<div class="stream-wait">
									<span class="ws-text-shimmer">Working</span>
								</div>
							{/if}
						{/if}

						{#if loginAgent}
							{@const loginEntry = agentLogins.find(thread?.machine, loginAgent)}
							<TurnLoginCard
								agent={loginAgent}
								label={agentLabel(loginAgent)}
								loggedIn={loginEntry?.login === 'logged_in'}
								inProgress={isLiveAttempt(loginEntry?.attempt)}
								last={turnIdx === turns.length - 1}
								canRunAgain={thread?.status !== 'working'}
								busy={rerunningTurnId === turn.id}
								onLogin={() =>
									thread &&
									agentLogins.open(thread.machine, loginAgent, {
										rerun: { threadId: thread.id, turnIndex: turnIdx }
									})}
								onRunAgain={() => void runTurnAgain(turn, turnIdx)}
							/>
						{/if}

						{#if limit}
							{@const limitAgent = limit.agent ?? turn.agent ?? thread?.agent ?? 'claude'}
							{@const isLastTurn = turnIdx === limitedIdx}
							{#if isLastTurn && lastHoldView}
								<UsageLimitCard
									view={lastHoldView}
									agent={limitAgent}
									last
									busy={limitActionBusy || rerunningTurnId === turn.id}
									onShowUsage={() => {
										workspaceStore.setFocusedPane?.(pane);
										workspaceStore.openModelPicker();
									}}
									onAction={(action) => void runLimitAction(action, turn, turnIdx)}
								/>
							{:else if !isLastTurn || thread?.status !== 'working'}
								<UsageLimitCard
									view={pastLimitView(limit)}
									agent={limitAgent}
									onAction={() => {}}
								/>
							{/if}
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
										<Icons name={copiedTurnId === turn.id ? 'check' : 'copy'} size={12} />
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
										<Icons name="fork" size={12} />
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
											<Icons name="info" size={12} />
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
								onclick={() => {
									workspaceStore.setFocusedPane?.(pane);
									workspaceStore.focusComposer();
								}}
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
			<!-- A goal's page ends above the dock: nothing of it shows through a fade. -->
			{#if goalView !== 'page'}<div class="dock-fade" aria-hidden="true"></div>{/if}

			{#if showJump && thread && turns.length > 0 && goalView !== 'page'}
				<div class="jump-wrap">
					<button type="button" class="jump-pill ws-interactive" onclick={jumpToLatest}>
						<Icons name="arrow-down" size={13} />
						<span>Jump to latest</span>
					</button>
				</div>
			{/if}

			<div class="dock-inner">
				<!-- A goal's page shows what waits on the person itself, the lead's own question included. -->
				{#if showDockApproval && firstPending && goalView !== 'page'}
					<div class="dock-approval-card">
						<ApprovalCard approval={firstPending} showShortcuts={false} />
					</div>
				{/if}

				{#if thread && heldFromAgents.length > 0}
					<CollapsibleCard
						bind:open={heldOpen}
						collapsible={heldFromAgents.length > 1}
						ariaLabel="Messages from agents that wait"
						testId="held-agent-messages"
						chevronPosition="end"
					>
						{#snippet header()}
							<span>{heldMessagesLine(heldFromAgents.length, threadLeadsGoal ? leadName(thread) : undefined)}</span>
						{/snippet}
						{#each heldFromAgents as item (item.id)}
							<div class="queue-row">
								<span class="queue-text queue-text--held" title={item.text}>
									<span class="queue-sender">{queuedSender(item)}</span>
									{item.text}
								</span>
								<div class="queue-actions">
									<button
										type="button"
										class="queue-icon-btn ws-interactive"
										aria-label={`Remove the message from ${queuedSender(item)}`}
										title="Remove"
										onclick={() => (pendingHeldRemoval = item)}
									>
										<Icons name="x" size={13} />
									</button>
								</div>
							</div>
						{/each}
					</CollapsibleCard>
				{/if}

				{#if thread && queue.length > 0}
					<CollapsibleCard collapsible={false} ariaLabel="Queued follow-up messages">
						{#snippet header()}
							<span>
								{queueHeld
									? queueGoesItself
										? `Waiting for the limit (${queue.length})`
										: `Waiting for you to continue (${queue.length})`
									: `Up next (${queue.length})`}
							</span>
						{/snippet}
						{#snippet headerTrail()}
							{#if shortcutPrefs.formatPrimary('recall') || shortcutPrefs.formatPrimary('steer-queued')}
								<span class="queue-recall-hint">
									{#if shortcutPrefs.formatPrimary('steer-queued')}{shortcutPrefs.formatPrimary('steer-queued')} send now{/if}
									{#if shortcutPrefs.formatPrimary('steer-queued') && shortcutPrefs.formatPrimary('recall')} · {/if}
									{#if shortcutPrefs.formatPrimary('recall')}{shortcutPrefs.formatPrimary('recall')} edit latest{/if}
								</span>
							{/if}
						{/snippet}
						{#each queue as item (item.id)}
							<div
								class="queue-row"
								use:contextMenuTarget={{
									label: 'Queued message',
									build: () => queuedContextMenu(item)
								}}
							>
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
									{#if !manualCompacting}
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
									{/if}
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
					</CollapsibleCard>
				{/if}

				{#if !turnWaitingOnWakeTier || wakeError}
					{@render machineRestBanner()}
				{/if}

				<!-- A closed goal's lead is done: offer a clear Reopen bar in place of the hidden composer. -->
				{#if !goalClosed}
					{#if isFocusedPane}
						<AsideCard />
					{/if}
					<ComposerBar {threadTarget} {pane} onPreviewImage={openLightbox} />
				{:else if leadGoal}
					{@const closedGoal = leadGoal}
					{@const closedProg = goalProgress(closedGoal)}
					<div class="goal-closed-bar" data-testid="goal-closed-bar">
						<span class="goal-closed-text">
							{closedProg.label ? `Goal closed at ${closedProg.label}` : 'Goal closed'}
						</span>
						<button
							type="button"
							class="goal-closed-btn ws-btn-sm ws-interactive"
							disabled={reopeningGoal}
							onclick={() => void reopenClosedGoal(closedGoal)}
						>
							{reopeningGoal ? 'Reopening…' : 'Reopen'}
						</button>
					</div>
				{/if}
			</div>
		</div>
	{/if}
</div>

{#if lightboxImages.length > 0}
	<AttachmentLightbox
		images={lightboxImages}
		machine={machine?.slug}
		bind:index={lightboxIndex}
		onClose={closeLightbox}
	/>
{/if}

<RewindDialog
	open={rewindTarget !== null}
	turnIndex={rewindTarget?.turnIdx ?? 0}
	laterTurnsCount={rewindTarget ? Math.max(0, turns.length - 1 - rewindTarget.turnIdx) : 0}
	checkpoints={rewindCheckpoints}
	loadingCheckpoints={rewindLoadingCp}
	busy={rewinding}
	onCancel={closeRewindDialog}
	onConfirm={(revertFiles) => void confirmRewind(revertFiles)}
	onInspectDiff={(ordinal) => workspaceStore.openChanges({ turnOrdinal: ordinal })}
/>

<ConfirmDialog
	open={pendingHeldRemoval !== null}
	title={threadLeadsGoal ? 'Remove this report?' : 'Remove this message?'}
	description={pendingHeldRemoval
		? `${queuedSender(pendingHeldRemoval)} sent it. ${threadLeadsGoal ? leadName(thread, { start: true }) : 'This thread'} will not see it.`
		: undefined}
	confirmLabel="Remove"
	tone="danger"
	onconfirm={() => {
		const item = pendingHeldRemoval;
		pendingHeldRemoval = null;
		if (item) removeQueued(item);
	}}
	onclose={() => (pendingHeldRemoval = null)}
/>

<ConfirmDialog
	open={pendingRestartMachine !== null}
	title={pendingRestartMachine
		? `Restart ${pendingRestartMachine.name || pendingRestartMachine.slug}?`
		: 'Restart machine?'}
	description={pendingRestartMachine
		? restartMachineDescription(
				pendingRestartMachine.name || pendingRestartMachine.slug,
				countActiveThreadsForMachine(workspaceStore.threads, pendingRestartMachine.slug)
			)
		: undefined}
	confirmLabel="Restart"
	busyLabel="Restarting…"
	tone="danger"
	busy={restarting}
	testid="ws-confirm-restart-machine"
	onconfirm={() => void confirmRestartMachine()}
	onclose={() => {
		if (!restarting) pendingRestartMachine = null;
	}}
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
		overscroll-behavior: contain;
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
		.start-center > .rest-banner {
			order: 3;
			margin: 0 16px 6px;
		}
		.start-login {
			order: 3;
			margin: 0 16px 10px;
		}
		.start-composer {
			order: 4;
			padding: 6px 16px max(10px, env(safe-area-inset-bottom, 0px));
			background: var(--ws-canvas-bg);
		}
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

	/* ---------- Timeline ---------- */

	.timeline-stage {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		min-width: 0;
	}

	/* A goal's page stands in the timeline's place. The timeline stays mounted, so the log is there at once. */
	.timeline-stage.is-under-goal {
		display: none;
	}

	/* What the person last said to the lead and its answer, at the foot of a goal's page. */
	.goal-said {
		display: grid;
		grid-template-columns: max-content minmax(0, 1fr);
		gap: 6px 12px;
		margin: 0;
		font-size: var(--ws-text-md);
		line-height: 20px;
	}
	.goal-said dt {
		color: var(--ws-ink-3);
	}
	.goal-said dd {
		min-width: 0;
		margin: 0;
		overflow-wrap: anywhere;
	}
	.goal-said-you {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		overflow: hidden;
		white-space: pre-wrap;
	}
	.goal-said-none {
		color: var(--ws-ink-3);
	}
	.goal-said .ws-md {
		font-size: var(--ws-text-md);
	}
	.goal-closed-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 10px 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-md);
	}
	.goal-closed-text {
		min-width: 0;
		font-weight: 500;
		color: var(--ws-ink);
	}
	.goal-closed-btn {
		flex: none;
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font-weight: 500;
	}
	.goal-closed-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.goal-closed-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
	}

	.timeline-top-fade {
		position: absolute;
		top: 0;
		left: 0;
		right: 0;
		height: 12px;
		background: linear-gradient(to bottom, var(--ws-canvas-bg) 18%, transparent);
		pointer-events: none;
		z-index: 12;
	}

	.timeline-scroll {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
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
	/* Keeps the first lines of the thread clear of the floating find bar. */
	.timeline-inner.has-find {
		padding-top: 60px;
	}

	@media (max-width: 767.98px) {
		.timeline-top-fade {
			height: 18px;
			background: linear-gradient(to bottom, var(--ws-canvas-bg) 28%, transparent);
		}
		.timeline-scroll {
			scroll-padding-top: 16px;
			scroll-padding-bottom: 56px;
		}
		.timeline-inner {
			padding: 16px 16px 56px;
			gap: 20px;
		}
		.timeline-inner.has-rest-banner {
			padding-bottom: 68px;
		}
		.timeline-inner.has-find {
			padding-top: 58px;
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
	.turn.is-find-hidden {
		display: none;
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
		background: var(--ws-control-bg);
		overflow: hidden;
		cursor: zoom-in;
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

	.user-att-img-loading {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 72px;
		height: 72px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-3);
	}
	.user-att-img-loading.is-single-img {
		width: 140px;
		height: 92px;
	}

	.user-att-broken {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 30px;
		max-width: 100%;
		padding: 4px 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
	}

	.user-att-broken-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		flex: none;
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
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		text-decoration: none;
		font-size: var(--ws-text-sm);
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
	.user-turn:focus-within .prompt-edit-btn {
		opacity: 1;
	}
	.prompt-edit-btn:disabled {
		cursor: not-allowed;
	}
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
	.edit-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}
	.edit-btn--primary:disabled {
		opacity: 1;
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, var(--ws-btn-disabled-border));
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
	.plan-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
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
		font-size: var(--ws-chat-font-size, var(--ws-text-base));
		line-height: 1.6;
		color: var(--hk-text);
		word-break: break-word;
	}

	.ws-md :global(> :first-child),
	.ws-md > .ws-md-block:first-child :global(> :first-child) {
		margin-top: 0;
	}
	.ws-md :global(> :last-child),
	.ws-md > .ws-md-block:last-child :global(> :last-child) {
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
	.ws-md :global(hr) {
		border: 0;
		border-top: 1px solid var(--ws-border-soft);
		margin: 16px 0;
	}

	/* Calm Turn Footer (no permanent token/model telemetry wall) */
	.turn-foot {
		display: flex;
		align-items: center;
		gap: 2px;
		margin-top: -2px;
		margin-left: -6px;
		padding-top: 0;
	}

	.turn-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 26px;
		padding: 0 7px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.turn-info-wrap {
		position: relative;
		display: inline-flex;
		margin-left: auto;
	}

	.turn-icon-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.turn-info-pop {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		left: auto;
		transform-origin: top right;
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
			padding: 6px 16px max(10px, env(safe-area-inset-bottom, 0px));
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

	/* Queued follow-up rows inside CollapsibleCard */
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
	.queue-text--held {
		cursor: default;
	}
	.queue-sender {
		margin-right: 6px;
		color: var(--ws-ink-2);
		font-weight: 600;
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
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}
	.rest-wake--primary {
		border-color: transparent;
		background: var(--hk-invert-bg);
		box-shadow: none;
		color: var(--hk-invert-text);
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
		.turn-btn,
		.turn-icon-btn {
			display: inline-flex;
			align-items: center;
			justify-content: center;
			height: 28px;
		}
		.turn-btn {
			padding: 0 8px;
			font-size: var(--ws-text-xs);
		}
		.turn-btn::after {
			content: '';
			position: absolute;
			inset: -8px -4px;
		}
		.turn-icon-btn {
			width: 28px;
		}
		.turn-icon-btn::after {
			content: '';
			position: absolute;
			inset: -8px;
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
	}

	@media (hover: hover) and (pointer: fine) {
		.unavailable-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
		.starter-card:hover {
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
			background: var(--ws-hover-canvas);
		}
		.sticky-trigger-btn:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
		.prompt-toggle:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
		.user-att-img-btn:hover {
			border-color: var(--ws-border-hover);
		}
		a.user-att-file:hover {
			border-color: var(--ws-border-hover);
		}
		.user-turn:hover .prompt-edit-btn {
			opacity: 1;
		}
		.prompt-edit-btn:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.user-turn:hover .prompt-edit-btn:disabled {
			opacity: 0.45;
		}
		.edit-att-rm:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.edit-btn--ghost:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.edit-btn--primary:hover:not(:disabled) {
			opacity: 0.9;
		}
		.plan-btn--ghost:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.plan-btn--primary:hover:not(:disabled) {
			opacity: 0.9;
		}
		.turn-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.turn-icon-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.jump-pill:hover {
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
		.queue-text:hover {
			color: var(--ws-ink);
		}
		.queue-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.queue-icon-btn:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
		.rest-wake:hover:not(:disabled) {
			background: var(--ws-control-hover-bg);
		}
		.rest-wake--primary:hover:not(:disabled) {
			background: var(--hk-invert-bg);
			color: var(--hk-invert-text);
			opacity: 0.9;
		}
	}

	@media (pointer: coarse) {
		.user-edit-ta {
			font-size: 16px;
		}
	}
</style>
