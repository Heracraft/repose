import { toast } from 'svelte-sonner';
import { ApiError } from '$lib/api/errors';
import type { PlanLimitHolder, SizeClass } from '$lib/api/types';
import { parsePlanLimitHolders, pickFreezeSwapOptions, type FreezeSwapOption } from '$lib/refusal';
import { encodeBase64 } from '$lib/base64';
import * as api from './api';
import { isWorkspaceFeatureEnabled } from './featureFlags';
import { agentLogins } from './agentLogins.svelte';
import { usageAccounts } from './usageAccounts.svelte';
import { goalsClient } from './goalsClient.svelte';
import { threadHistory } from './threadHistory.svelte';
import { forgetScroll, scrollKey } from './scrollMemory';
import { deskTabs, MAX_DESK_FILES, type Desk } from './deskTabs.svelte';
import { goalUiState } from './goalUiState.svelte';
import { shortcutPrefs } from './shortcutPrefs.svelte';

export type WorkspaceSettingsSection = 'shortcuts' | 'composer';
import { goalState, goalTitle, isPromptDerivedGoalTitle, type GoalState } from './goals';
import { followUpFor } from './followUp';
import {
	FILL_AHEAD,
	fillStubs,
	isWhole,
	keepLoadedText,
	leftOut,
	nextStubs,
	withTurnText
} from './threadOpen';
import { holdQueues, isContinuedTurn } from './usageLimits';
import { mergeRewoundPrompt } from './checkpoints';
import { armChime, playChime, primeChime, subscribedThreadStopped } from './chime';
import type { Project } from '$lib/api/types';
import { projectToMachine } from './hosted';
import { NO_MACHINE_MESSAGE } from './newMachine';
import { fileBaseName, formatFileQuote, fsBlobCache } from './fs';
import {
	findModelVariantGroup,
	formatEffortLabel,
	resolveVariantForEffort
} from './modelVariants';
import type { EventStreamHandle } from './api';
import {
	extractClosedApprovalFromError,
	isMachineReachable,
	pickDefaultHostedSlug
} from './hosted';
import { wakeWords } from '$lib/frozen';
import { isMachineTransitional } from './machineState';
import {
	normalizePreviewPath,
	setWorkspacePortPreviewOpener,
	workspaceHost
} from './host';
import { workspaceMode } from './mode.svelte';
import {
	countRunningApps,
	filterPreviewablePorts,
	pickPreferredPreviewPort,
	workspaceSelfPort
} from './ports';
import { applyRelayDeliveryUpdate, upsertRelayMessage } from './relayUi';
import {
	GOAL_LIST,
	GOAL_LOG,
	upgradeGoalPanelEntry,
	type GoalLink,
	type WorkspaceHistorySnapshot
} from './shallowRouter';
import { transientOverlayRegistry } from './transientOverlay.svelte';
import {
	assignThreadToGroup,
	defaultSidebarOrgState,
	findGoalGroup,
	goalForGroup,
	loadGoalRailMemory,
	loadSidebarOrgState,
	makeThreadKey,
	mergeLegacySidebarOrgWrite,
	orderedGroups,
	readSidebarOrgWriterRev,
	renameGroup,
	sanitizeGroupName,
	saveGoalRailMemory,
	resolveGoneThreadKeys,
	saveSidebarOrgState,
	setGroupCollapsed,
	SIDEBAR_ORG_STORAGE_KEY,
	syncGoalsIntoGroups,
	type GoalRailMemory,
	sidebarOrgThreadKeys,
	type SidebarOrgState
} from './sidebarOrg';
import {
	applySyncedStateToSidebarOrg,
	buildSyncedWorkspaceState,
	defaultWorkspaceSyncMeta,
	hasNonDefaultWorkspaceState,
	loadWorkspaceSyncMeta,
	mergeWorkspaceSyncMeta,
	normalizeSyncedWorkspaceState,
	reconcileRemoteWorkspaceState,
	saveWorkspaceSyncMeta,
	syncedStatesEqual,
	WORKSPACE_SYNC_META_KEY,
	type SyncedWorkspaceState,
	type WorkspaceSyncMeta
} from './workspaceStateSync';
import {
	isThreadDetailEquivalent,
	workspaceThreadCache
} from './threadCache';
import {
	getLastOpenThreadForMachine,
	loadLastOpenThreads,
	pruneLastOpenMachines,
	pruneLastOpenThread,
	recordLastOpenThread,
	resolveInitialWorkspaceTarget
} from './lastOpenThread';
import { isCompactionTurn } from './compaction';
import {
	mergeIndexIntoSummaries,
	parseThreadIndexes,
	ThreadIndexPusher,
	type MachineThreadIndex
} from './threadIndexSync';
import {
	normalizeInspectorMode,
	type AccessMode,
	type AgentKind,
	type AgentModelOption,
	type AgentOption,
	type AgentRelayResponse,
	type ApprovalDecision,
	type AsideEntry,
	type AttachmentRef,
	type BatchThreadAction,
	type CompactMutationResponse,
	type ComposerAttachment,
	type CreateMachineRequest,
	type CreateTriggerRequest,
	type EffortLevel,
	type FileViewMode,
	type FindJumpTarget,
	type FindMode,
	type GitBranchesResponse,
	type GitFileChange,
	type GitStageAction,
	type GitState,
	type Goal,
	type GoalCheck,
	type GoalContext,
	type GoalPolicy,
	type GoalWorkers,
	type HealthResponse,
	type InspectorMode,
	type LifecycleAction,
	type ListeningPort,
	type Machine,
	type MachineGovernance,
	type MachineInspectorTab,
	type MachinePreferences,
	type MobileTab,
	type OpenFileTab,
	type PendingApproval,
	type PreviewTarget,
	type QuestionAnswer,
	type QueuedMessage,
	type RelayMessage,
	type RelayMessageStatus,
	type RailGroupMode,
	type RewindThreadResponse,
	type SkillOption,
	type SlashCommandOption,
	type SseStatus,
	type StartGoalRequest,
	type TerminalWindow,
	type ThreadDeltaPatch,
	type ThreadDetail,
	type ThreadSummary,
	type ToolStep,
	type WakeGoalResult,
	type TriggerDef,
	type Turn,
	type UpdateThreadRequest,
	type WorkspaceEvent,
	type Worktree
} from './types';

const FLEET_POLL_TRANSITIONAL_MS = 3_000;
const FLEET_POLL_ACTIVE_MS = 4_000;
const FLEET_POLL_STEADY_MS = 20_000;
const RESUME_FOCUS_STALE_MS = 15_000;
const HIDDEN_RECONNECT_SSE_MS = 15_000;
// Coalesces rapid structural UI edits (groups, sort/view mode, preferences) before PUT /v1/me/workspace-state.
const WORKSPACE_STATE_PUSH_FAST_MS = 400;
// Coalesces passive read/visited timestamp updates before PUT /v1/me/workspace-state (flushes immediately on hide/pagehide).
const WORKSPACE_STATE_PUSH_PASSIVE_MS = 30_000;
// Minimum interval between conditional GET /v1/me/workspace-state checks during steady fleet polling.
const WORKSPACE_STATE_POLL_MIN_MS = 30_000;
// Bounds 409 optimistic-concurrency merge retries per push attempt.
const WORKSPACE_STATE_MAX_CONFLICT_RETRIES = 3;

export interface WakingState {
	slug: string;
	tier: 'paused' | 'frozen' | 'stopped';
	threadId?: string;
	threadTitle?: string;
	startedAt: number;
}

export interface WakeErrorState {
	slug: string;
	tier: 'paused' | 'frozen' | 'stopped';
	action?: 'wake' | 'start';
	threadId?: string;
	threadTitle?: string;
	message: string;
	code?: string;
	isMemoryFull: boolean;
	isHostBusy?: boolean;
	holders?: PlanLimitHolder[];
	swapOptions?: FreezeSwapOption[];
}

function isHostBusyError(err: unknown): boolean {
	if (err instanceof ApiError) {
		return err.code === 'host_busy' || err.detail?.reason === 'host_busy';
	}
	if (err instanceof api.WorkspaceApiError) {
		return err.code === 'host_busy';
	}
	return false;
}

function extractPlanLimitSwap(
	err: unknown,
	targetSlug: string,
	targetClass?: string
): { holders: PlanLimitHolder[]; swapOptions: FreezeSwapOption[] } {
	if (err instanceof ApiError) {
		const holders = parsePlanLimitHolders(err.detail);
		return {
			holders,
			swapOptions: pickFreezeSwapOptions(holders, targetSlug, err.detail, targetClass)
		};
	}
	return { holders: [], swapOptions: [] };
}

interface CachedMachineResources {
	agents?: AgentOption[];
	slashCommands?: SlashCommandOption[];
	gitState?: GitState;
	ports?: ListeningPort[];
	governance?: MachineGovernance;
	preferences?: MachinePreferences;
	terminals?: TerminalWindow[];
	fetchedAt: number;
	worktree?: string;
}

const MACHINE_RESOURCE_TTL_MS = 45_000;

/**
 * Bounds post-wake guest Workspace relay retries in `#callGuestWithWakeRecovery`
 * and `#noteGuestError` right after `#wakeMachineSingleFlight` finishes (DECISIONS
 * I-2764). `hostd` completes `WakeGuest` once `guestd` answers vsock `Ping`,
 * while guest network/SSH reachability from `gateway:6081` measured 1.0–3.0 s
 * after wake (2.0 s spread, DECISIONS I-2681). 7,500 ms clears the 3.0 s high
 * mark by 4.5 s (>2x spread); no other operation reads this constant or
 * `#lastWakeCompletedAtBySlug`.
 */
const POST_WAKE_SETTLE_WINDOW_MS = 7_500;
const POST_WAKE_RETRY_DELAYS_MS = [200, 450, 950, 1800] as const;
const POST_WAKE_VERIFY_DELAY_MS = 650;

class OptimisticSendCancelledError extends Error {
	constructor() {
		super('Send cancelled before machine finished waking');
		this.name = 'OptimisticSendCancelledError';
	}
}

type PendingWakeSubmit =
	| {
			machine: string;
			kind: 'createThread';
			opts: NonNullable<Parameters<WorkspaceStore['createThread']>[0]>;
	  }
	| {
			machine: string;
			kind: 'sendMessage';
			text: string;
			opts?: Parameters<WorkspaceStore['sendMessage']>[1];
			target?: ThreadTarget;
	  };
/** The thread index is read again this often at most when the tab comes back. */
const THREAD_INDEX_PULL_MIN_MS = 60_000;

function isMemoryLimitError(err: unknown): boolean {
	if (err instanceof ApiError) {
		if (
			err.status === 402 ||
			err.code === 'payment_required' ||
			err.detail?.reason === 'plan_limit' ||
			/memory|plan.*full|stop.*machine|upgrade/i.test(err.message)
		) {
			return true;
		}
	}
	if (err instanceof api.WorkspaceApiError) {
		if (
			err.status === 402 ||
			err.code === 'payment_required' ||
			err.code === 'plan_limit' ||
			err.code === 'insufficient_memory' ||
			/memory|plan.*full|stop.*machine|upgrade/i.test(err.message)
		) {
			return true;
		}
	}
	if (err instanceof Error) {
		return /plan.*memory|memory.*limit|out of.*memory|using.*memory|stop one or upgrade/i.test(
			err.message
		);
	}
	return false;
}

function restingTierOf(machine: Machine | undefined): 'paused' | 'frozen' | 'stopped' | null {
	if (!machine) return null;
	if (machine.state === 'stopped' || machine.state === 'destroyed') return 'stopped';
	if (machine.state === 'running' && machine.resting) {
		return machine.resting.tier === 'frozen' ? 'frozen' : 'paused';
	}
	return null;
}

/** What a goal's menu asked for; one set of dialogs in the shell answers it (GoalDialogs.svelte). */
export interface GoalActionRequest {
	kind: 'edit' | 'done' | 'remove' | 'rename';
	machine: string;
	lead: string;
}

/** A commit a step gave as its proof, as the right pane shows it. */
export interface CommitProof {
	machine: string;
	sha: string;
	worktree?: string;
	/** The thread that made it, for the way from the diff to its thread. */
	threadId: string;
	/** Set when the pane shows all a goal changed: its lead. `sha` is then the goal's revision. */
	goalLead?: string;
}

export interface ThreadTarget {
	machine: string;
	threadId: string;
}

export interface StartGoalDialogState {
	machine?: string;
	groupId?: string;
	threadId?: string;
	/** Words to start from, as `/new-goal` carries them. */
	text?: string;
}

export interface WorkspaceStoreAPI {
	// Reactive state
	readonly machines: Machine[];
	readonly activeMachineSlug: string;
	readonly activeMachine: Machine | undefined;
	readonly threads: ThreadSummary[];
	readonly queriedMachines: readonly string[];
	/** Saved thread keys a machine's own list proves deleted; the rail prunes them. */
	readonly goneThreadKeys: ReadonlySet<string>;
	readonly activeThreadId: string | undefined;
	readonly activeThreadSummary: ThreadSummary | undefined;
	readonly activeThread: ThreadDetail | undefined;
	readonly activeThreadFromCache: boolean;
	readonly splitThread: ThreadDetail | undefined;
	readonly splitThreadSummary: ThreadSummary | undefined;
	readonly loadingSplitThread: boolean;
	readonly splitThreadError: string | null;
	readonly focusedPane: 'main' | 'split';
	setFocusedPane(pane: 'main' | 'split'): void;
	/** The pane Find in thread searches: the one that had focus when it opened. */
	readonly findPane: 'main' | 'split';
	getThreadDetail(target?: ThreadTarget): ThreadDetail | undefined;
	getThreadSummary(target?: ThreadTarget): ThreadSummary | undefined;
	getPendingApprovals(target?: ThreadTarget): PendingApproval[];
	getComposerDraft(target?: ThreadTarget): string;
	setComposerDraft(value: string, target?: ThreadTarget): void;
	getComposerAttachments(target?: ThreadTarget): ComposerAttachment[];
	isSendingMessage(target?: ThreadTarget): boolean;
	isRewinding(target?: ThreadTarget): boolean;
	isFreshSessionArmed(target?: ThreadTarget): boolean;
	getEffortFor(target?: ThreadTarget): EffortLevel | undefined;
	getEffortOptionsFor(target?: ThreadTarget): EffortLevel[];
	getModelOptionFor(target?: ThreadTarget): AgentModelOption | undefined;
	getModelFor(target?: ThreadTarget): string;
	getAgentFor(target?: ThreadTarget): AgentKind;
	readonly wakingState: WakingState | null;
	readonly wakeError: WakeErrorState | null;
	readonly agents: AgentOption[];
	agentsForMachine(slug?: string): AgentOption[];
	readonly activeRepoSlug: string | undefined;
	readonly slashCommands: SlashCommandOption[];
	readonly freshSessionArmed: boolean;
	readonly activeAside: AsideEntry | null;
	readonly canReopenLastAside: boolean;
	readonly alwaysExpandThinking: boolean;
	readonly chatFontSize: number;
	readonly draftAgent: AgentKind;
	readonly draftModel: string;
	readonly draftEffort: EffortLevel | undefined;
	readonly activeEffort: EffortLevel | undefined;
	readonly currentModelOption: AgentModelOption | undefined;
	readonly composerAttachments: ComposerAttachment[];
	readonly notifyWhenAway: boolean;
	readonly notifyChannelsConfigured: boolean | undefined;
	readonly gitState:
		| {
				worktrees: Worktree[];
				active_worktree: string;
				files: GitFileChange[];
				tracked_count?: number;
				untracked_count?: number;
				ahead: number;
				behind: number;
		  }
		| undefined;
	readonly gitBranches: GitBranchesResponse | undefined;
	readonly rewinding: boolean;
	selectedCheckpointOrdinal: number | null;
	readonly trackedChangesCount: number;
	readonly untrackedChangesCount: number;
	readonly ports: ListeningPort[];
	readonly governance: MachineGovernance | undefined;
	readonly orphanApprovals: PendingApproval[];
	readonly terminals: TerminalWindow[];
	readonly sseStatus: SseStatus;
	readonly refreshing: boolean;
	readonly workspaceUnavailable: { slug: string; pendingBaseVersion: string | null } | null;
	readonly restartingMachine: boolean;
	readonly openFileTabs: OpenFileTab[];
	readonly activeFileTabId: string | null;
	readonly activeFileTab: OpenFileTab | undefined;
	readonly mobileFileOpen: boolean;
	readonly fsGitRefreshNonce: number;
	readonly relayData: AgentRelayResponse | null;
	readonly activeWorktreePath: string | undefined;
	// Layout state
	railOpen: boolean;
	railGroupMode: RailGroupMode;
	inspectorMode: InspectorMode | null;
	inspectorWidthPct: number;
	machineInspectorWidthPx: number;
	inspectorFullWidth: boolean;
	machineInspectorTab: MachineInspectorTab;
	mobileTab: MobileTab | 'diff';
	draftNewThread: boolean;
	readonly draftTargetGroupId: string | null;
	readonly sidebarOrgNonce: number;
	readSidebarOrg(fallback?: SidebarOrgState): SidebarOrgState;
	commitSidebarOrg(
		next: SidebarOrgState,
		urgency?: 'structural' | 'passive' | 'local_only'
	): void;
	syncWorkspaceState(opts?: { passive?: boolean; force?: boolean }): Promise<void>;
	previewTarget: PreviewTarget;
	readonly previewPortUserPicked: boolean;
	isRemoteMachineReachable(machine?: Machine): boolean;
	selectedDiffPath: string | null;
	paletteOpen: boolean;
	projectSwitcherOpen: boolean;
	newMachineModalOpen: boolean;
	findInThreadOpen: boolean;
	findMode: FindMode;
	readonly findFocusNonce: number;
	readonly findStepRequest: { direction: 1 | -1; nonce: number };
	readonly findJumpTarget: FindJumpTarget | null;
	composerDraft: string;
	// Actions
	selectMachine(slug: string): Promise<void>;
	openMachineAccess(slug: string): Promise<void>;
	refreshAgents(opts?: { machine?: string; force?: boolean }): Promise<void>;
	refreshRelay(opts?: { machine?: string }): Promise<void>;
	selectThread(
		machine: string,
		threadId: string,
		opts?: { skipMachineResources?: boolean; preserveSurface?: boolean }
	): Promise<void>;
	applyHistorySnapshot(
		snapshot: WorkspaceHistorySnapshot,
		opts?: { isMobile?: boolean }
	): Promise<void>;
	isMachineWaking(slug: string): boolean;
	wakingTierFor(slug: string): 'paused' | 'frozen' | 'stopped' | undefined;
	wakingStartedAtFor(slug: string): number | undefined;
	prewakeMachineForCompose(slug?: string): void;
	ensureMachineAwakeForComposer(slug: string): Promise<void>;
	noteComposerUserEdit(slug?: string): void;
	isThreadCachedResting(thread: ThreadSummary): boolean;
	isAttachmentHydrating(machine: string, threadId: string, att: AttachmentRef): boolean;
	retryWake(): Promise<void>;
	cancelWakeView(): void;
	startDraftThread(machine?: string, opts?: { groupId?: string | null }): void;
	setDraftAgentModel(agent: AgentKind, model: string, effort?: EffortLevel): void;
	setEffort(effort: EffortLevel, target?: ThreadTarget): Promise<void>;
	cycleEffort(target?: ThreadTarget): Promise<EffortLevel | null>;
	draftAccessMode: AccessMode;
	cycleAccessMode(target?: ThreadTarget): Promise<AccessMode | null>;
	steerFirstQueued(target?: ThreadTarget): Promise<boolean>;
	stashOrPopDraft(target?: ThreadTarget): 'stashed' | 'restored' | 'empty';
	armAsideDraft(): void;
	stepAdjacentThread(delta: 1 | -1): boolean;
	togglePinActiveThread(): Promise<boolean>;
	toggleSettleActiveThread(): Promise<boolean>;
	openModelPicker(): void;
	addComposerAttachment(att: ComposerAttachment, target?: ThreadTarget): void;
	updateComposerAttachment(
		localId: string,
		patch: Partial<ComposerAttachment>,
		target?: ThreadTarget
	): void;
	removeComposerAttachment(localId: string, target?: ThreadTarget): void;
	clearComposerAttachments(keyOrTarget?: string | ThreadTarget): void;
	attachToComposer(att: AttachmentRef, contextSnippet?: string, target?: ThreadTarget): void;
	focusComposer(): void;
	createMachine(body: CreateMachineRequest): Promise<Machine>;
	createThread(opts?: {
		machine?: string;
		agent?: AgentKind;
		model?: string;
		effort?: EffortLevel;
		worktree?: string;
		access_mode?: AccessMode;
		prompt?: string;
		title?: string;
		mentions?: string[];
		attachments?: AttachmentRef[];
	}): Promise<void>;
	sendMessage(
		text: string,
		opts?: {
			mode?: 'send' | 'steer' | 'interrupt' | 'queue';
			effort?: EffortLevel;
			mentions?: string[];
			attachments?: AttachmentRef[];
			approve_plan?: boolean;
			next_access_mode?: AccessMode;
			target?: ThreadTarget;
		},
		target?: ThreadTarget
	): Promise<void>;
	cancelTurn(target?: ThreadTarget): Promise<void>;
	updateThreadSettings(
		patch: UpdateThreadRequest,
		machineOrTarget?: string | ThreadTarget,
		threadId?: string
	): Promise<void>;
	deleteQueuedMessage(queueId: string, target?: ThreadTarget): Promise<void>;
	continueThread(agent?: AgentKind, target?: ThreadTarget): Promise<void>;
	setContinueAfterLimit(on: boolean, target?: ThreadTarget): Promise<void>;
	refreshActiveThread(target?: ThreadTarget): Promise<void>;
	refreshSplitThread(): Promise<void>;
	refreshThread(target?: ThreadTarget): Promise<void>;
	/** Fetches a thread behind a pointer that rests on its row, so that the click finds it here. */
	prefetchThread(machine: string, threadId: string): void;
	/** Gets the text that steps came without. False when it cannot be had now. */
	loadStepText(
		machine: string,
		threadId: string,
		turnId: string,
		stepIds: readonly string[]
	): Promise<boolean>;
	/** Brings every turn, and the step text that has a match, for find in thread. */
	loadFindText(
		machine: string,
		threadId: string,
		query: string,
		opts: { caseSensitive?: boolean; wholeWord?: boolean; regex?: boolean },
		signal: AbortSignal
	): Promise<void>;
	/** The page wants the turns of this thread from this one on (its number). */
	wantTurnsFrom(machine: string, threadId: string, turnIdx: number): void;
	forkThread(turnIndex: number, machine?: string, threadId?: string): Promise<void>;
	startSideChat(question: string): Promise<void>;
	askAside(question: string): Promise<void>;
	dismissAside(): void;
	reopenLastAside(): boolean;
	branchAsideIntoThread(): Promise<void>;
	compactThread(instructions?: string, target?: ThreadTarget): Promise<void>;
	runShellCommand(command: string, target?: ThreadTarget): Promise<void>;
	runningShellCommand(target?: ThreadTarget): RunningShellCommand | undefined;
	armFreshSession(target?: ThreadTarget): void;
	clearFreshSession(target?: ThreadTarget): void;
	toggleAlwaysExpandThinking(): boolean;
	adjustChatFontSize(delta: number): number;
	resetChatFontSize(): number;
	rerunTurn(
		turnIndex: number,
		text: string,
		attachments?: AttachmentRef[],
		target?: ThreadTarget
	): Promise<void>;
	rewindThread(
		turnIndex: number,
		revertFiles: boolean,
		target?: ThreadTarget
	): Promise<RewindThreadResponse | undefined>;
	openChanges(opts?: { turnOrdinal?: number | null; path?: string }): void;
	refreshGitBranches(worktree?: string): Promise<void>;
	recallLatestQueued(target?: ThreadTarget): Promise<boolean>;
	approvePlanAndBuild(target?: ThreadTarget): Promise<void>;
	renameThread(title: string, machine?: string, threadId?: string): Promise<void>;
	regenerateThreadTitle(machine?: string, threadId?: string): Promise<void>;
	isRegeneratingTitle(machine: string, threadId: string): boolean;
	deleteThread(machine?: string, threadId?: string): Promise<void>;
	settleThread(machine?: string, threadId?: string, settled?: boolean): Promise<void>;
	batchThreads(
		targets: Array<{ machine: string; id: string }>,
		action: BatchThreadAction
	): Promise<{
		succeeded: Array<{ machine: string; id: string }>;
		failed: Array<{ machine: string; id: string; error: string }>;
	}>;
	openInspector(mode: InspectorMode): void;
	// Goals (docs/interfaces/workspace-goals.md)
	/** Every known goal, in the rail's order. */
	readonly goals: Goal[];
	/** True when a connected machine's daemon has goals; false on older daemons, where no goal control shows. */
	readonly goalsSupported: boolean;
	goalsSupportedOn(machine: string | undefined): boolean;
	/** True once a machine has said which goals it has. Until then a thread that says it leads one waits for it. */
	goalsAnsweredOn(machine: string | undefined): boolean;
	/** The goal of a group (by group id) or of a thread (as its lead or one of its threads). */
	goalFor(groupOrThreadId: string | undefined): Goal | undefined;
	/** A goal's one name: its group's, which follows the lead's until the person renames it. */
	goalNameOf(goal: Goal): string;
	/** A goal's one state, from the same threads, accounts, approvals and reserve on every surface. */
	goalStateOf(goal: Goal): GoalState;
	/** The goal whose page is in the centre: the open thread leads it. Undefined on the list of all goals. */
	readonly activeGoal: Goal | undefined;
	/** The centre shows the list of all goals in the thread's place. */
	readonly goalListOpen: boolean;
	readonly settingsOpen: boolean;
	readonly settingsSection: WorkspaceSettingsSection;
	openSettings(section?: WorkspaceSettingsSection): void;
	closeSettings(): void;
	setSettingsSection(section: WorkspaceSettingsSection): void;
	/** A goal's page shows its lead's log in place of the steps. */
	readonly goalLogOpen: boolean;
	/** What the centre shows in the thread's place, for history: GOAL_LIST, GOAL_LOG or null. */
	readonly goalHistoryKey: string | null;
	/** Opens a goal's page: its lead's thread, in the centre. Preserves its persisted view unless `opts.view` is passed. */
	openGoal(leadThreadId: string, opts?: { machine?: string; view?: 'page' | 'log' }): void;
	openGoalList(): void;
	closeGoalList(): void;
	setGoalLog(open: boolean, opts?: { userPinned?: boolean }): void;
	/** The commit the right pane shows as a step's proof; null when none is open. */
	readonly commitProof: CommitProof | null;
	openCommit(proof: CommitProof): void;
	openGoalChanges(goal: Pick<Goal, 'machine' | 'lead_thread_id' | 'revision'>): void;
	/** A worker thread opened in the balanced right split pane beside its goal; null when none is open. */
	readonly sideThread: { machine: string; threadId: string } | null;
	/**
	 * Holds a thread beside the centre. Opened from the centre's own thread it follows that thread's
	 * family and closes when the centre leaves it; `pin` keeps it across every thread (DECISIONS I-2759).
	 */
	openSideThread(machine: string, threadId: string, opts?: { pin?: boolean }): void;
	promoteSideThread(): void;
	/** Shows the held side thread in the dock again, after Preview or Machine took its place. */
	showSideThread(): void;
	/** Lets the held side thread go. Hiding the dock keeps it; only this, a promote or a delete drops it. */
	closeSideThread(): void;
	reopenGoalThread(goal: Pick<Goal, 'machine' | 'lead_thread_id'>): Promise<void>;
	startGoal(req: StartGoalRequest, opts?: { machine?: string; groupId?: string }): Promise<Goal>;
	editGoal(
		leadThreadId: string,
		change: {
			text?: string;
			name?: string;
			workers?: GoalWorkers | null;
			context?: GoalContext | null;
			policy?: GoalPolicy | null;
			steer_active?: boolean;
		},
		opts?: { machine?: string }
	): Promise<Goal>;
	listSkills(machine?: string): Promise<SkillOption[]>;
	pauseGoal(leadThreadId: string, opts?: { machine?: string }): Promise<Goal>;
	stopGoalAll(
		leadThreadId: string,
		opts?: { machine?: string }
	): Promise<{ goal: Goal; stopped_threads: string[] }>;
	wakeGoal(leadThreadId: string, opts?: { machine?: string }): Promise<WakeGoalResult>;
	rotateGoalConductor(
		leadThreadId: string,
		req?: { note?: string; wake?: boolean },
		opts?: { machine?: string }
	): Promise<Goal>;
	runGoalCheck(
		leadThreadId: string,
		req: { name: string; command: string; worktree?: string },
		opts?: { machine?: string }
	): Promise<{ goal: Goal; check: GoalCheck }>;
	resumeGoal(leadThreadId: string, opts?: { machine?: string }): Promise<Goal>;
	removeGoal(leadThreadId: string, opts?: { machine?: string }): Promise<void>;
	messageLead(leadThreadId: string, text: string, opts?: { machine?: string }): Promise<void>;
	/** The goal a start just made: the rail brings its group into view. `n` goes up with each start. */
	readonly goalReveal: { lead: string; n: number } | null;
	/** The goal action whose dialog is open: Edit goal, Mark all done, Remove goal or Rename. */
	readonly goalAction: GoalActionRequest | null;
	openGoalAction(kind: GoalActionRequest['kind'], goal: Pick<Goal, 'machine' | 'lead_thread_id'>): void;
	closeGoalAction(): void;
	/** One name for a goal: its group and its lead's thread take it, so the rail, the header and the lists agree. */
	renameGoal(leadThreadId: string, name: string, opts?: { machine?: string }): Promise<void>;
	/** The open threads of a goal are marked done; the goal and its steps stay. */
	markGoalThreadsDone(leadThreadId: string, opts?: { machine?: string }): Promise<void>;
	/** The Start dialog: null while closed. `threadId` makes that thread the lead; `groupId` puts the goal in that group. */
	readonly startGoalDialog: StartGoalDialogState | null;
	openStartGoalDialog(opts?: StartGoalDialogState): void;
	closeStartGoalDialog(): void;
	/** Percent of each account's limit that goals leave for the person: 0, 10, 20 or 30. */
	readonly usageReserve: number;
	setUsageReserve(percent: number): Promise<void>;
	toggleInspector(mode: InspectorMode): void;
	toggleInspectorFullWidth(): void;
	openBrowser(): void;
	openPortPreview(port: number, opts?: { userPicked?: boolean; path?: string }): void;
	openSharedBrowser(): void;
	openFile(
		path: string,
		opts?: {
			startLine?: number;
			endLine?: number;
			pin?: boolean;
			worktree?: string;
			viewMode?: FileViewMode;
		}
	): void;
	pinFileTab(id: string): void;
	selectFileTab(id: string): void;
	updateFileTab(
		id: string,
		patch: Partial<
			Pick<OpenFileTab, 'path' | 'name' | 'viewMode' | 'isPreview' | 'startLine' | 'endLine'>
		>
	): void;
	closeFileTab(id: string): void;
	closeFileViewer(): void;
	quoteFileLinesToComposer(displayPath: string, startLine: number, endLine?: number): void;
	openFindInThread(opts?: { mode?: FindMode; query?: string }): void;
	openGlobalSearch(query?: string): void;
	stepFindInThread(direction: 1 | -1): void;
	jumpToThreadSearchMatch(
		machine: string,
		threadId: string,
		target: Omit<FindJumpTarget, 'nonce'>
	): Promise<void>;
	clearFindJumpTarget(): void;
	closeTopOverlay(): boolean;
	injectComposerContext(snippet: string): void;
	decideApproval(
		machine: string,
		approvalId: string,
		decision: ApprovalDecision,
		duration_s?: number,
		scope?: string
	): Promise<void>;
	answerQuestion(machine: string, approvalId: string, answer: string): Promise<void>;
	submitQuestionnaire(
		machine: string,
		approvalId: string,
		answers: Record<string, QuestionAnswer>
	): Promise<void>;
	cancelQuestionnaire(machine: string, approvalId: string): Promise<void>;
	dismissQuestion(
		machine: string,
		approvalId: string,
		kind?: 'question' | 'secret'
	): Promise<void>;
	submitSecretPrompt(machine: string, approvalId: string, secretValue: string): Promise<void>;
	holdApprovalQuestion(machine: string, approvalId: string): void;
	grantConnector(
		machine: string,
		connector: string,
		scope: string,
		duration_s: number
	): Promise<void>;
	revokeGrant(machine: string, grantId: string): Promise<void>;
	runLifecycle(
		machine: string,
		action: LifecycleAction,
		keepAwake?: boolean,
		opts?: { swapFreezeProjectIds?: string[]; forCompose?: boolean }
	): Promise<void>;
	restartMachine(slug: string): Promise<void>;
	changeMachineSize(slug: string, size: SizeClass): Promise<void>;
	fireTrigger(machine: string, triggerId: string, replayRunId?: string): Promise<void>;
	createTrigger(machine: string, req: CreateTriggerRequest): Promise<TriggerDef>;
	toggleTrigger(machine: string, triggerId: string, enabled: boolean): Promise<void>;
	deleteTrigger(machine: string, triggerId: string): Promise<void>;
	setNotifyWhenAway(v: boolean): Promise<void>;
	createSnapshot(machine: string, label?: string): Promise<void>;
	restoreSnapshot(machine: string, snapshotId: string): Promise<void>;
	deleteSnapshot(machine: string, snapshotId: string): Promise<void>;
	refreshAll(showToast?: boolean): Promise<void>;
	refreshCommandsForAgent(agent: AgentKind, worktree?: string, force?: boolean): Promise<void>;
	refreshGit(worktree?: string): Promise<void>;
	refreshPorts(opts?: { fresh?: boolean }): Promise<void>;
	refreshGovernance(): Promise<void>;
	refreshTerminals(): Promise<void>;
}

/** An inline `!` command that has not answered yet. */
export interface RunningShellCommand {
	command: string;
	startedAt: number;
}

const STORAGE_PREFIX = 'repose.ws.';
const DEFAULT_MODEL_STORAGE_KEY = 'defaultModel';
const MAX_PERSISTED_MACHINE_MODELS = 64;
const VALID_AGENT_KINDS: readonly AgentKind[] = [
	'claude',
	'codex',
	'opencode',
	'gemini',
	'agy',
	'pi'
];
const VALID_EFFORT_LEVELS: readonly EffortLevel[] = ['low', 'medium', 'high', 'xhigh', 'max'];

interface PersistedDefaultModel {
	agent: AgentKind;
	model: string;
	effort?: EffortLevel;
}

interface PersistedDefaultModelStore {
	global?: PersistedDefaultModel;
	byMachine: Record<string, PersistedDefaultModel>;
}

function parsePersistedDefaultModel(raw: unknown): PersistedDefaultModel | undefined {
	if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) return undefined;
	const rec = raw as Record<string, unknown>;
	const agent = rec.agent;
	if (typeof agent !== 'string' || !(VALID_AGENT_KINDS as readonly string[]).includes(agent)) {
		return undefined;
	}
	const model = typeof rec.model === 'string' ? rec.model.trim() : '';
	if (!model || model.length > 128) return undefined;
	const rawEffort = rec.effort;
	const effort =
		typeof rawEffort === 'string' && (VALID_EFFORT_LEVELS as readonly string[]).includes(rawEffort)
			? (rawEffort as EffortLevel)
			: undefined;
	return effort
		? { agent: agent as AgentKind, model, effort }
		: { agent: agent as AgentKind, model };
}

function loadPersistedDefaultModels(): PersistedDefaultModelStore {
	const empty: PersistedDefaultModelStore = { byMachine: {} };
	if (!isBrowser()) return empty;
	try {
		const raw = localStorage.getItem(`${STORAGE_PREFIX}${DEFAULT_MODEL_STORAGE_KEY}`);
		if (!raw) return empty;
		const parsed = JSON.parse(raw) as unknown;
		if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return empty;
		const rec = parsed as Record<string, unknown>;
		const global = parsePersistedDefaultModel(rec.global);
		const byMachine: Record<string, PersistedDefaultModel> = {};
		if (typeof rec.byMachine === 'object' && rec.byMachine !== null && !Array.isArray(rec.byMachine)) {
			const entries = Object.entries(rec.byMachine as Record<string, unknown>);
			for (const [slug, val] of entries.slice(-MAX_PERSISTED_MACHINE_MODELS)) {
				if (!slug || slug.length > 128) continue;
				const item = parsePersistedDefaultModel(val);
				if (item) byMachine[slug] = item;
			}
		}
		return global ? { global, byMachine } : { byMachine };
	} catch {
		return empty;
	}
}

function savePersistedDefaultModels(store: PersistedDefaultModelStore): void {
	const entries = Object.entries(store.byMachine);
	const trimmedByMachine: Record<string, PersistedDefaultModel> = {};
	for (const [slug, val] of entries.slice(-MAX_PERSISTED_MACHINE_MODELS)) {
		trimmedByMachine[slug] = val;
	}
	store.byMachine = trimmedByMachine;
	writeStorage(
		DEFAULT_MODEL_STORAGE_KEY,
		JSON.stringify({
			...(store.global ? { global: store.global } : {}),
			byMachine: trimmedByMachine
		})
	);
}

function isBrowser(): boolean {
	return typeof window !== 'undefined' && typeof localStorage !== 'undefined';
}

function readBool(key: string, fallback: boolean): boolean {
	if (!isBrowser()) return fallback;
	try {
		const raw = localStorage.getItem(`${STORAGE_PREFIX}${key}`);
		if (raw === 'true') return true;
		if (raw === 'false') return false;
	} catch {
		// Ignore storage access errors.
	}
	return fallback;
}

function readNum(key: string, fallback: number, min: number, max: number): number {
	if (!isBrowser()) return fallback;
	try {
		const raw = localStorage.getItem(`${STORAGE_PREFIX}${key}`);
		if (raw !== null) {
			const n = Number(raw);
			if (Number.isFinite(n)) {
				return Math.min(max, Math.max(min, n));
			}
		}
	} catch {
		// Ignore storage access errors.
	}
	return fallback;
}

function readString<T extends string>(key: string, allowed: readonly T[], fallback: T): T {
	if (!isBrowser()) return fallback;
	try {
		const raw = localStorage.getItem(`${STORAGE_PREFIX}${key}`);
		if (raw && (allowed as readonly string[]).includes(raw)) {
			return raw as T;
		}
	} catch {
		// Ignore storage access errors.
	}
	return fallback;
}

function readNullableInspector(fallback: InspectorMode | null): InspectorMode | null {
	if (!isBrowser()) return fallback;
	try {
		const raw = localStorage.getItem(`${STORAGE_PREFIX}inspectorMode`);
		if (raw === 'none' || raw === '') return null;
		const normalized = normalizeInspectorMode(raw);
		if (normalized) return normalized;
	} catch {
		// Ignore storage access errors.
	}
	return fallback;
}

function isMobileViewport(): boolean {
	return isBrowser() && window.innerWidth < 768;
}

function writeStorage(key: string, value: string): void {
	if (!isBrowser()) return;
	try {
		localStorage.setItem(`${STORAGE_PREFIX}${key}`, value);
	} catch {
		// Ignore quota/privacy mode errors.
	}
}

function readBoolMap(key: string): Record<string, boolean> {
	if (!isBrowser()) return {};
	try {
		const raw = localStorage.getItem(`${STORAGE_PREFIX}${key}`);
		if (!raw) return {};
		const parsed = JSON.parse(raw) as unknown;
		if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return {};
		const out: Record<string, boolean> = {};
		for (const [k, v] of Object.entries(parsed)) {
			if (typeof v === 'boolean') out[k] = v;
		}
		return out;
	} catch {
		return {};
	}
}

/**
 * Every key of ThreadSummary is required here, so a field added to the type and
 * forgotten below does not compile. A dropped field overwrites the list's copy:
 * without its parent, a delegated subagent you opened fell into the rail's Ungrouped
 * section (DECISIONS I-2655).
 */
function extractSummary(detail: ThreadDetail): ThreadSummary {
	const summary: { [K in keyof Required<ThreadSummary>]: ThreadSummary[K] } = {
		id: detail.id,
		parent_thread_id: detail.parent_thread_id,
		is_subagent: detail.is_subagent,
		subagent_role: detail.subagent_role,
		machine: detail.machine,
		title: detail.title,
		agent: detail.agent,
		model: detail.model,
		effort: detail.effort,
		worktree: detail.worktree,
		branch: detail.branch,
		access_mode: detail.access_mode,
		bucket: detail.bucket,
		status: detail.status,
		desk_unseen: detail.desk_unseen,
		outcome: detail.outcome,
		handoff: detail.handoff,
		status_line: detail.status_line,
		waiting_background: Boolean(detail.waiting_background),
		pinned: detail.pinned,
		subscribed: detail.subscribed,
		settled: detail.settled,
		trigger_origin: detail.trigger_origin,
		diff_additions: detail.diff_additions,
		diff_deletions: detail.diff_deletions,
		turn_count: detail.turn_count,
		context_tokens: detail.context_tokens,
		usage: detail.usage,
		hold: detail.hold,
		spawned_by: detail.spawned_by,
		goal_lead: detail.goal_lead,
		goal_hold: detail.goal_hold,
		context_window: detail.context_window,
		auto_compact_at: detail.auto_compact_at,
		can_compact: detail.can_compact,
		compact_focus: detail.compact_focus,
		output_tokens: detail.output_tokens,
		updated_at: detail.updated_at,
		created_at: detail.created_at,
		unsettled_at: detail.unsettled_at,
		rail_position: detail.rail_position,
		last_error: detail.last_error,
		pr_number: detail.pr_number,
		pr_url: detail.pr_url,
		pr_state: detail.pr_state
	};
	return summary;
}

const INTERNAL_PROMPT_RE =
	/^(?:you are (?:a |an |the )?(?:dedicated|specialized|helpful|autonomous|senior|staff|expert|ui council|subagent)\b|you are \*\*|you are answering a quick, ephemeral side question|generate a title for this workspace thread|regenerate the title for this workspace thread|<system[_-]?prompt\b|\[system\])/i;

function isInternalSubagentThread(t: ThreadSummary): boolean {
	const raw = (t.title ?? '').trim();
	if (!raw) return false;
	return INTERNAL_PROMPT_RE.test(raw);
}

function sanitizeThreadTitle(title: string | undefined): string {
	const raw = (title ?? '').trim();
	if (!raw) return 'Untitled thread';
	const cleaned = raw
		.replace(/<[^>]+>/g, ' ')
		.replace(/\*\*([^*]+)\*\*/g, '$1')
		.replace(/^\*\*+|\*\*+$/g, '')
		.replace(/\s+/g, ' ')
		.trim();
	return cleaned || 'Untitled thread';
}

function sanitizeThreadSummary(t: ThreadSummary): ThreadSummary {
	const cleanTitle = sanitizeThreadTitle(t.title);
	return cleanTitle === t.title ? t : { ...t, title: cleanTitle };
}

function sortThreads(list: ThreadSummary[], activeId?: string): ThreadSummary[] {
	const bucketRank: Record<ThreadSummary['bucket'], number> = {
		needs_you: 0,
		active: 1,
		ready: 2,
		settled: 3
	};
	return list
		.filter((t) => t.id === activeId || !isInternalSubagentThread(t))
		.map(sanitizeThreadSummary)
		.sort((a, b) => {
			const aSettled = a.settled || a.bucket === 'settled';
			const bSettled = b.settled || b.bucket === 'settled';
			if (aSettled !== bSettled) return aSettled ? 1 : -1;
			if (!aSettled && a.pinned !== b.pinned) return a.pinned ? -1 : 1;
			const rankDiff = bucketRank[a.bucket] - bucketRank[b.bucket];
			if (rankDiff !== 0) return rankDiff;
			if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
			return b.updated_at.localeCompare(a.updated_at);
		});
}

function isObject(v: unknown): v is Record<string, unknown> {
	return typeof v === 'object' && v !== null;
}

function nowIsoString(): string {
	return new Date().toISOString();
}

function preserveHydratedAttachments(
	machine: string,
	incoming: AttachmentRef[] | undefined,
	existing?: AttachmentRef[] | undefined
): AttachmentRef[] | undefined {
	if (!incoming || incoming.length === 0) return incoming;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
	const previewById = new Map<string, string>();
	if (existing && existing.length > 0) {
		for (const att of existing) {
			if (att.id && api.isLiveHostedPreviewUrl(att.preview_url)) {
				previewById.set(att.id, att.preview_url!);
			}
		}
	}
	let changed = false;
	const out = incoming.map((att) => {
		if (api.isLiveHostedPreviewUrl(att.preview_url)) {
			return att;
		}
		const cached =
			api.getCachedHostedImagePreviewUrl(machine, att) ??
			(att.id ? previewById.get(att.id) : undefined);
		if (cached && cached !== att.preview_url) {
			changed = true;
			return { ...att, preview_url: cached };
		}
		if (att.preview_url?.trim().toLowerCase().startsWith('blob:')) {
			changed = true;
			const fallbackUrl =
				att.url && !api.isEphemeralPreviewUrl(att.url) ? att.url : undefined;
			return { ...att, preview_url: fallbackUrl };
		}
		return att;
	});
	return changed ? out : incoming;
}

function preserveHydratedQueue(
	machine: string,
	incoming: QueuedMessage[],
	existing: QueuedMessage[]
): QueuedMessage[] {
	if (incoming.length === 0) return incoming;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
	const existingById = new Map<string, QueuedMessage>();
	for (const q of existing) {
		if (q.id) existingById.set(q.id, q);
	}
	return incoming.map((q) => {
		const prev = existingById.get(q.id);
		const atts = preserveHydratedAttachments(machine, q.attachments, prev?.attachments);
		return atts === q.attachments ? q : { ...q, attachments: atts };
	});
}

function preserveHydratedThreadDetail(
	incoming: ThreadDetail,
	existing?: ThreadDetail | null
): ThreadDetail {
	const machine = incoming.machine;
	const prevTurns = existing?.turns ?? [];
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
	const prevTurnById = new Map<string, Turn>();
	for (const t of prevTurns) {
		if (t.id) prevTurnById.set(t.id, t);
	}
	let turnsChanged = false;
	const turns = incoming.turns.map((t, idx) => {
		const prev = (t.id ? prevTurnById.get(t.id) : undefined) ?? prevTurns[idx];
		const atts = preserveHydratedAttachments(machine, t.attachments, prev?.attachments);
		if (atts !== t.attachments) {
			turnsChanged = true;
			return { ...t, attachments: atts };
		}
		return t;
	});
	const queue = preserveHydratedQueue(machine, incoming.queue, existing?.queue ?? []);
	if (!turnsChanged && queue.every((q, i) => q === incoming.queue[i])) {
		return incoming;
	}
	return { ...incoming, turns, queue };
}

function attachmentHydrationIdentity(att: AttachmentRef): string {
	return att.id?.trim() || att.url?.trim() || att.preview_url?.trim() || att.name;
}

function attachmentHydrationKey(machine: string, threadId: string, att: AttachmentRef): string {
	return `${machine}\0${threadId}\0${attachmentHydrationIdentity(att)}`;
}

/** So many threads of the open machine are fetched ahead, a few kilobytes each. */
const PREFETCH_THREADS = 40;
/** So many of a thread's newest turns are saved for search, as threadIndexDb keeps them. */
const SEARCH_TURNS = 80;
/** So much step text of one thread is saved for search, newest first. */
const SEARCH_BYTES = 2 * 1024 * 1024;
/** Repose Desktop saves no thread above this size. */
const ARCHIVE_BYTES = 8 * 1024 * 1024;

function isUnhydratedImageAttachment(att: AttachmentRef): boolean {
	if (!att.is_image) return false;
	if (api.isLiveHostedPreviewUrl(att.preview_url)) return false;
	const raw = att.url || att.preview_url || '';
	return raw.startsWith('/api/v1/');
}

function patchHydratedAttachmentOnList(
	list: AttachmentRef[] | undefined,
	identity: string,
	previewUrl: string
): AttachmentRef[] | undefined {
	if (!list || list.length === 0) return list;
	let changed = false;
	const out = list.map((att) => {
		if (attachmentHydrationIdentity(att) === identity && att.preview_url !== previewUrl) {
			changed = true;
			return { ...att, preview_url: previewUrl };
		}
		return att;
	});
	return changed ? out : list;
}

function patchHydratedAttachmentOnThread(
	detail: ThreadDetail,
	identity: string,
	previewUrl: string
): ThreadDetail {
	let turnsChanged = false;
	const turns = detail.turns.map((turn) => {
		const nextAtts = patchHydratedAttachmentOnList(turn.attachments, identity, previewUrl);
		if (nextAtts !== turn.attachments) {
			turnsChanged = true;
			return { ...turn, attachments: nextAtts };
		}
		return turn;
	});
	let queueChanged = false;
	const queue = detail.queue.map((item) => {
		const nextAtts = patchHydratedAttachmentOnList(item.attachments, identity, previewUrl);
		if (nextAtts !== item.attachments) {
			queueChanged = true;
			return { ...item, attachments: nextAtts };
		}
		return item;
	});
	if (!turnsChanged && !queueChanged) return detail;
	return { ...detail, turns, queue };
}

function mergeLiveTurnState(machine: string, incoming: Turn, existing: Turn | undefined): Turn {
	const mergedAttachments = preserveHydratedAttachments(
		machine,
		incoming.attachments,
		existing?.attachments
	);
	if (!existing) {
		return mergedAttachments === incoming.attachments
			? incoming
			: { ...incoming, attachments: mergedAttachments };
	}
	if (!incoming.streaming) {
		return mergedAttachments === incoming.attachments
			? incoming
			: { ...incoming, attachments: mergedAttachments };
	}
	const incomingSteps = Array.isArray(incoming.steps) ? incoming.steps : [];
	const incomingBlocks = Array.isArray(incoming.blocks) ? incoming.blocks : [];
	// The daemon takes back a compaction the agent dropped at once: a running
	// compaction step the newer turn no longer has is gone, never "ahead".
	const dropped = new Set(
		(Array.isArray(existing.steps) ? existing.steps : [])
			.filter(
				(s) =>
					s.kind === 'compaction' &&
					s.status === 'running' &&
					!incomingSteps.some((n) => n.id === s.id)
			)
			.map((s) => s.id)
	);
	const existingSteps = (Array.isArray(existing.steps) ? existing.steps : []).filter(
		(s) => !dropped.has(s.id)
	);
	const existingBlocks = (Array.isArray(existing.blocks) ? existing.blocks : []).filter(
		(b) => !(b.kind === 'step' && b.step_id && dropped.has(b.step_id))
	);
	const existingMd = existing.assistant_md ?? '';
	const incomingMd = incoming.assistant_md ?? '';
	const existingApprovals = Array.isArray(existing.approvals) ? existing.approvals : [];
	const incomingApprovals = Array.isArray(incoming.approvals) ? incoming.approvals : [];
	const incomingHasApprovalBlock = incomingBlocks.some((b) => b.kind === 'approval');
	const existingHasAllIncomingApprovalBlocks =
		!incomingHasApprovalBlock ||
		incomingBlocks.every(
			(b) =>
				b.kind !== 'approval' ||
				existingBlocks.some((eb) => eb.kind === 'approval' && eb.approval_id === b.approval_id)
		);
	const existingIsAhead =
		existingHasAllIncomingApprovalBlocks &&
		(existingMd.length > incomingMd.length ||
			existingSteps.length > incomingSteps.length ||
			existingBlocks.length > incomingBlocks.length);
	if (!existingIsAhead) {
		return mergedAttachments === incoming.attachments
			? incoming
			: { ...incoming, attachments: mergedAttachments };
	}
	// A `!` command the person ran reaches this page only with the turn. The turn can
	// be older than the agent's words that came one by one, and brings it all the same.
	const missed = incomingSteps.filter(
		(s) => s.by_user && !existingSteps.some((e) => e.id === s.id)
	);
	for (const step of missed) {
		existingSteps.splice(Math.min(incomingSteps.indexOf(step), existingSteps.length), 0, step);
		const at = incomingBlocks.findIndex((b) => b.kind === 'step' && b.step_id === step.id);
		if (at < 0) continue;
		existingBlocks.splice(Math.min(at, existingBlocks.length), 0, incomingBlocks[at]);
	}
	const mergedApprovals = (() => {
		if (incomingApprovals.length === 0 && existingApprovals.length === 0) return incoming.approvals;
		const byId: Record<string, PendingApproval> = {};
		const order: string[] = [];
		for (const ap of existingApprovals) {
			if (!(ap.id in byId)) order.push(ap.id);
			byId[ap.id] = ap;
		}
		for (const ap of incomingApprovals) {
			if (!(ap.id in byId)) order.push(ap.id);
			byId[ap.id] = ap;
		}
		return order.map((id) => byId[id]);
	})();
	return {
		...incoming,
		attachments: mergedAttachments,
		approvals: mergedApprovals,
		assistant_md: existingMd.length >= incomingMd.length ? existingMd : incomingMd,
		steps: existingSteps.length >= incomingSteps.length ? existingSteps : incomingSteps,
		blocks: existingBlocks.length >= incomingBlocks.length ? existingBlocks : incomingBlocks,
		edited_files:
			(existing.edited_files?.length ?? 0) >= (incoming.edited_files?.length ?? 0)
				? existing.edited_files
				: incoming.edited_files
	};
}

function gitFilesFingerprint(state: GitState | undefined): string {
	if (!state) return '';
	const parts: string[] = [
		state.active_worktree ?? '',
		String(state.tracked_count ?? ''),
		String(state.untracked_count ?? '')
	];
	for (const f of state.files) {
		parts.push(`${f.path}\0${f.status}\0${f.additions}\0${f.deletions}\0${f.staged ? 1 : 0}`);
	}
	return parts.join('\n');
}

function revokeAttachmentObjectUrls(list: readonly ComposerAttachment[] | undefined): void {
	if (!list) return;
	for (const att of list) {
		if (att.object_url) {
			try {
				URL.revokeObjectURL(att.object_url);
			} catch {
				// Ignore revoke errors.
			}
		}
	}
}

function stripProviderPrefix(label: string, provider?: string): string {
	const trimmed = label.trim();
	const prov = provider?.trim();
	if (prov) {
		const prefix = `${prov}/`;
		if (trimmed.toLowerCase().startsWith(prefix.toLowerCase()) && trimmed.length > prefix.length) {
			return trimmed.slice(prefix.length);
		}
	}
	return trimmed;
}

function lookupLiveModelLabel(modelId: string, agents: AgentOption[]): string | undefined {
	if (!agents || agents.length === 0) return undefined;
	for (const agent of agents) {
		for (const m of agent.models) {
			if (m.id === modelId && m.label?.trim()) {
				return stripProviderPrefix(m.label, m.provider);
			}
		}
	}
	const lower = modelId.toLowerCase();
	for (const agent of agents) {
		for (const m of agent.models) {
			if (m.id.toLowerCase() === lower && m.label?.trim()) {
				return stripProviderPrefix(m.label, m.provider);
			}
		}
	}
	return undefined;
}

function titleCaseToken(token: string): string {
	const lower = token.toLowerCase();
	if (lower === 'gpt') return 'GPT';
	if (lower === 'ai') return 'AI';
	if (lower === 'llm') return 'LLM';
	return token.charAt(0).toUpperCase() + token.slice(1);
}

export function formatModelName(modelId: string, agents?: AgentOption[]): string {
	const raw = (modelId ?? '').trim();
	if (!raw) return '';

	const liveList = agents ?? workspaceStore.agents;
	const liveLabel = lookupLiveModelLabel(raw, liveList);
	if (liveLabel) return liveLabel;

	const key = raw.toLowerCase();
	if (key === 'default') return 'Default';
	if (key === 'auto') return 'Auto';

	// Strip provider prefix (e.g., "openrouter/anthropic/claude-sonnet-5-5" -> "claude-sonnet-5-5")
	const slashIdx = raw.lastIndexOf('/');
	const baseRaw = slashIdx >= 0 && slashIdx < raw.length - 1 ? raw.slice(slashIdx + 1) : raw;

	let effortSuffix = '';
	const effortMatch = /-(xhigh|max|high|medium|low)$/i.exec(baseRaw);
	let cleaned = baseRaw;
	if (effortMatch) {
		const rawEff = effortMatch[1].toLowerCase();
		effortSuffix = ` (${rawEff === 'xhigh' ? 'XHigh' : titleCaseToken(rawEff)})`;
		cleaned = baseRaw.slice(0, effortMatch.index);
	}
	cleaned = cleaned.replace(/-(latest|preview)$/i, '').replace(/-\d{8}$/, '');

	const claudeMatch = /^claude-([a-z]+)(?:-(\d+)(?:-(\d+))?)?$/i.exec(cleaned);
	if (claudeMatch) {
		const tier = titleCaseToken(claudeMatch[1]);
		const major = claudeMatch[2];
		const minor = claudeMatch[3];
		const version = major ? (minor ? ` ${major}.${minor}` : ` ${major}`) : '';
		return `${tier}${version}${effortSuffix}`;
	}

	if (/^o\d+(-mini|-pro)?$/i.test(cleaned)) {
		return `${cleaned.toLowerCase()}${effortSuffix}`;
	}

	const gptMatch = /^gpt-([0-9]+(?:\.[0-9]+)?[a-z]?)(?:-(.+))?$/i.exec(cleaned);
	if (gptMatch) {
		const ver = gptMatch[1];
		const rest = gptMatch[2]
			? ' ' +
				gptMatch[2]
					.split(/[-_]+/)
					.filter(Boolean)
					.map(titleCaseToken)
					.join(' ')
			: '';
		return `GPT-${ver}${rest}${effortSuffix}`;
	}

	const tokens = cleaned.split(/[-_]+/).filter(Boolean);
	const out: string[] = [];
	for (let i = 0; i < tokens.length; i += 1) {
		const t = tokens[i];
		if (/^\d{1,2}$/.test(t) && i + 1 < tokens.length && /^\d{1,2}$/.test(tokens[i + 1])) {
			out.push(`${t}.${tokens[i + 1]}`);
			i += 1;
		} else if (/^[0-9.]+$/.test(t)) {
			out.push(t);
		} else {
			out.push(titleCaseToken(t));
		}
	}
	return `${out.join(' ') || raw}${effortSuffix}`;
}

const MAX_DRAFTS = 50;
const DRAFTS_STORAGE_KEY = 'repose.ws.drafts.v1';
const DRAFT_TTL_MS = 7 * 24 * 60 * 60 * 1000;
const DRAFT_ATTACHMENT_TTL_MS = 23 * 60 * 60 * 1000;

interface PersistedDraftEntry {
	text: string;
	attachments: AttachmentRef[];
	updatedAt: number;
}

export { formatEffortLabel } from './modelVariants';

function sanitizePersistableAttachment(att: AttachmentRef): AttachmentRef {
	const safeUrl = att.url && !api.isEphemeralPreviewUrl(att.url) ? att.url : undefined;
	const safePreview =
		att.preview_url && !api.isEphemeralPreviewUrl(att.preview_url) ? att.preview_url : safeUrl;
	return {
		id: att.id,
		name: att.name,
		kind: att.kind,
		path: att.path,
		mime: att.mime,
		size: att.size ?? att.size_bytes,
		size_bytes: att.size_bytes ?? att.size,
		is_image: att.is_image,
		preview_url: safePreview,
		url: safeUrl,
		width: att.width,
		height: att.height
	};
}

function toComposerAttachment(att: AttachmentRef, prefix = 'att'): ComposerAttachment {
	const norm = api.normalizeAttachment(att);
	return {
		...norm,
		local_id: `${prefix}-${norm.id || norm.name}-${Math.random().toString(36).slice(2, 8)}`,
		upload_state: 'ready'
	};
}

function loadPersistedDrafts(): {
	texts: Record<string, string>;
	attachments: Record<string, ComposerAttachment[]>;
	timestamps: Record<string, number>;
} {
	const texts: Record<string, string> = {};
	const attachments: Record<string, ComposerAttachment[]> = {};
	const timestamps: Record<string, number> = {};
	if (!isBrowser()) return { texts, attachments, timestamps };
	try {
		const raw = localStorage.getItem(DRAFTS_STORAGE_KEY);
		if (!raw) return { texts, attachments, timestamps };
		const parsed = JSON.parse(raw) as unknown;
		if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
			return { texts, attachments, timestamps };
		}
		const now = Date.now();
		const entries: [string, PersistedDraftEntry][] = [];
		for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
			if (!isObject(v)) continue;
			const text = typeof v.text === 'string' ? v.text : '';
			const rawAtts = Array.isArray(v.attachments) ? (v.attachments as AttachmentRef[]) : [];
			const updatedAt =
				typeof v.updatedAt === 'number'
					? v.updatedAt
					: typeof v.updated_at === 'number'
						? v.updated_at
						: now;
			if (now - updatedAt > DRAFT_TTL_MS) continue;
			const freshAtts = now - updatedAt > DRAFT_ATTACHMENT_TTL_MS ? [] : rawAtts;
			if (!text.trim() && freshAtts.length === 0) continue;
			entries.push([k, { text, attachments: freshAtts, updatedAt }]);
		}
		entries.sort((a, b) => b[1].updatedAt - a[1].updatedAt);
		for (const [k, entry] of entries.slice(0, MAX_DRAFTS)) {
			if (entry.text) texts[k] = entry.text;
			if (entry.attachments.length > 0) {
				attachments[k] = entry.attachments.map((att) => toComposerAttachment(att, 'restored'));
			}
			timestamps[k] = entry.updatedAt;
		}
	} catch {
		// Ignore corrupt storage or privacy mode errors.
	}
	return { texts, attachments, timestamps };
}

export class WorkspaceStore implements WorkspaceStoreAPI {
	// Core reactive state
	#health = $state<HealthResponse | undefined>(undefined);
	#machines = $state<Machine[]>([]);
	#fleetPendingApprovals = $state<PendingApproval[]>([]);
	#activeMachineSlug = $state<string>('');
	#threads = $state<ThreadSummary[]>([]);
	#queriedMachines = $state<string[]>([]);
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- replaced whole, never mutated
	#goneThreadKeys = $state.raw<ReadonlySet<string>>(new Set());
	// The account's thread index (DECISIONS I-2609): saved from live lists,
	// read back for machines that rest.
	#threadIndexPusher = new ThreadIndexPusher((machine, entries, opts) =>
		api.putWorkspaceThreadIndex(machine, entries, opts)
	);
	#threadIndexPull: Promise<void> | null = null;
	#threadIndexPulledAt = 0;
	// Active-session IndexedDB warm backfill (DECISIONS I-2765): only runs for
	// the currently open awake machine, 1 request at a time, never wakes resting VMs.
	#warmCacheTimer: ReturnType<typeof setTimeout> | null = null;
	#warmCacheAbort: AbortController | null = null;
	#warmCacheMachine = '';
	#activeThreadId = $state<string | undefined>(undefined);
	#cancelledByOwner: { machine: string; id: string; at: number } | null = null;
	#activeThread = $state<ThreadDetail | undefined>(undefined);
	#activeThreadFromCache = $state<boolean>(false);
	#splitThread = $state<ThreadDetail | undefined>(undefined);
	#loadingSplitThread = $state<boolean>(false);
	#splitThreadError = $state<string | null>(null);
	#focusedPane = $state<'main' | 'split'>('main');
	#findPane = $state<'main' | 'split'>('main');
	#wakingState = $state<WakingState | null>(null);
	#wakeError = $state<WakeErrorState | null>(null);
	#wakingSlugs = $state<Record<string, 'paused' | 'frozen' | 'stopped'>>({});
	#wakingStartedAtBySlug = $state<Record<string, number>>({});
	#lastWakeCompletedAtBySlug: Record<string, number> = {};
	#postWakeUnavailableConfirmedBySlug: Record<string, boolean> = {};
	#postWakeRetryTimers: Record<string, ReturnType<typeof setTimeout>> = {};
	#prewakeSuppressedSlug: string | null = null;
	#pendingOptimisticCancels: Record<string, () => void> = {};
	#cancelledOptimisticThreadIds: Record<string, boolean> = {};
	#pendingWakeSubmit: PendingWakeSubmit | null = null;
	#agents = $state<AgentOption[]>([]);
	#agentsFetchedAtByMachine: Record<string, number> = {};
	#agentsRefreshInFlight: Record<string, Promise<void>> = {};
	#degradedAgentsRetryTimer: ReturnType<typeof setTimeout> | null = null;
	#degradedAgentsRetryMachine: string | null = null;
	#degradedAgentsRetryCountByMachine: Record<string, number> = {};
	#slashCommands = $state<SlashCommandOption[]>([]);
	#freshSessionArmedByKey = $state<Record<string, boolean>>({});
	#asideByScope = $state<Record<string, AsideEntry>>({});
	#asideHiddenByScope = $state<Record<string, boolean>>({});
	#asideAborts: Record<string, AbortController> = {};
	#alwaysExpandThinking = $state<boolean>(readBool('expandThinking', false));
	#chatFontSize = $state<number>(readNum('chatFontPx', 14, 12, 22));
	#draftAgent = $state<AgentKind | null>(null);
	#draftModel = $state<string>('');
	#draftEffort = $state<EffortLevel | undefined>(undefined);
	#draftAccessMode = $state<AccessMode>('full');
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral per-thread draft stash
	#stashedDrafts = new Map<string, string>();
	#gitState = $state<GitState | undefined>(undefined);
	#gitBranches = $state<GitBranchesResponse | undefined>(undefined);
	#rewindingByKey = $state<Record<string, boolean>>({});
	#selectedCheckpointOrdinal = $state<number | null>(null);
	#ports = $state<ListeningPort[]>([]);
	#governance = $state<MachineGovernance | undefined>(undefined);
	#preferences = $state<MachinePreferences | undefined>(undefined);
	#terminals = $state<TerminalWindow[]>([]);
	#sseStatus = $state<SseStatus>('reconnecting');
	#initialized = $state<boolean>(false);
	#loadingThread = $state<boolean>(false);
	#sendingTargets = $state<Record<string, number>>({});
	#runningShells = $state<Record<string, RunningShellCommand>>({});
	#regeneratingTitles = $state<Record<string, boolean>>({});
	#refreshing = $state<boolean>(false);
	#error = $state<string | null>(null);
	#workspaceUnavailable = $state<{ slug: string; pendingBaseVersion: string | null } | null>(
		null
	);
	#restartingMachine = $state<boolean>(false);
	#nowMs = $state<number>(Date.now());
	#composerFocusNonce = $state<number>(0);
	#modelPickerNonce = $state<number>(0);
	#findFocusNonce = $state<number>(0);
	#findMode = $state<FindMode>('thread');
	#findStepRequest = $state<{ direction: 1 | -1; nonce: number }>({ direction: 1, nonce: 0 });
	#findJumpTarget = $state<FindJumpTarget | null>(null);
	#findJumpSeq = 0;

	// Layout state (persisted under repose.ws.*)
	#railOpen = $state<boolean>(true);
	#railWidthPx = $state<number>(264);
	#railGroupMode = $state<RailGroupMode>('machine');
	#collapsedMachines = $state<Record<string, boolean>>({});
	#inspectorMode = $state<InspectorMode | null>(null);
	#inspectorWidthPct = $state<number>(40);
	#machineInspectorWidthPx = $state<number>(360);
	#inspectorFullWidth = $state<boolean>(false);
	#machineInspectorTab = $state<MachineInspectorTab>('overview');
	#mobileTab = $state<MobileTab | 'diff'>('chat');
	#draftNewThread = $state<boolean>(false);
	#draftTargetGroupId = $state<string | null>(null);
	#goalListOpen = $state(false);
	#settingsOpen = $state(false);
	#settingsSection = $state<WorkspaceSettingsSection>('shortcuts');
	#goalLog = $state(false);
	#commitProof = $state<CommitProof | null>(null);
	#sideThread = $state<{ machine: string; threadId: string } | null>(null);
	/** The side thread was put there on purpose ("Open in split"): it stays whatever the centre opens. */
	#sideThreadPinned = false;
	/** The centre's thread when the side thread opened: the side thread belongs to its family. */
	#sideThreadAnchor: { machine: string; threadId: string } | null = null;
	/** The side thread each centre thread had when the centre left its family, to reopen on return. */
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a lookup the UI never reads
	#sideThreadMemory = new Map<string, { machine: string; threadId: string }>();
	/** A link from when a goal was a panel named this thread: once its goal is known, its page opens. */
	#goalLanding: string | null = null;
	#startGoalDialog = $state<StartGoalDialogState | null>(null);
	#goalReveal = $state<{ lead: string; n: number } | null>(null);
	#goalStartsInFlight = 0;
	#goalAction = $state<GoalActionRequest | null>(null);
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive "already said" set
	#noGroupSaid = new Set<string>();
	#goalRailMemory = $state.raw<GoalRailMemory | null>(null);
	#goalOrg = $derived.by(() => {
		void this.#sidebarOrgNonce;
		return this.readSidebarOrg();
	});
	#goalsInRailOrder = $derived.by(() => {
		const groups = orderedGroups(this.#goalOrg.groups);
		const rank = (g: Goal): number => {
			const key = makeThreadKey(g.machine, g.lead_thread_id);
			const at = groups.findIndex((group) => group.threadKeys.includes(key));
			return at >= 0 ? at : groups.length;
		};
		return goalsClient
			.all()
			.map((goal) => ({ goal, rank: rank(goal) }))
			.sort(
				(a, b) =>
					a.rank - b.rank ||
					a.goal.created_at.localeCompare(b.goal.created_at) ||
					a.goal.lead_thread_id.localeCompare(b.goal.lead_thread_id)
			)
			.map((entry) => entry.goal);
	});
	#sidebarOrgNonce = $state<number>(0);
	#previewTarget = $state<PreviewTarget>({ kind: 'browser' });
	#previewPortUserPicked = $state<boolean>(false);
	#selectedDiffPath = $state<string | null>(null);
	#activeTerminalId = $state<string | null>(null);
	#openFileTabs = $state<OpenFileTab[]>([]);
	#activeFileTabId = $state<string | null>(null);
	#mobileFileOpen = $state<boolean>(false);
	#fsGitRefreshNonce = $state<number>(0);
	#relayData = $state<AgentRelayResponse | null>(null);
	#relayFetchSeq = 0;
	#fileTabSeq = 0;
	#paletteOpen = $state<boolean>(false);
	#projectSwitcherOpen = $state<boolean>(false);
	#newMachineModalOpen = $state<boolean>(false);
	#findInThreadOpen = $state<boolean>(false);
	#draftsByKey = $state<Record<string, string>>({});
	#attachmentsByKey = $state<Record<string, ComposerAttachment[]>>({});

	// Lifecycle / transport handles (non-reactive)
	#draftTimestamps: Record<string, number> = {};
	#draftPersistTimer: ReturnType<typeof setTimeout> | null = null;
	#guestFilesNotifyTimer: ReturnType<typeof setTimeout> | null = null;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a debounce batch read only by its own flush, never rendered
	#guestFilesNotifySlugs = new Set<string>();
	#guestFilesNotifyAll = false;
	#pagehideHandler: (() => void) | null = null;
	#pageshowHandler: ((ev: PageTransitionEvent) => void) | null = null;
	#visibilityHandler: (() => void) | null = null;
	#onlineHandler: (() => void) | null = null;
	#offlineHandler: (() => void) | null = null;
	#focusHandler: (() => void) | null = null;
	#storageHandler: ((ev: StorageEvent) => void) | null = null;
	#syncMeta: WorkspaceSyncMeta = defaultWorkspaceSyncMeta();
	#sidebarOrgWriterRev = 0;
	#lastTrustedSidebarOrg: SidebarOrgState = defaultSidebarOrgState();
	#workspaceStatePushTimer: ReturnType<typeof setTimeout> | null = null;
	#workspaceStatePushDelayMs = 0;
	#workspaceStatePushInFlight: Promise<void> | null = null;
	#workspaceStatePushQueued = false;
	#workspaceStatePullInFlight: Promise<void> | null = null;
	#lastWorkspaceStatePullAt = 0;
	#sseHandle: EventStreamHandle | null = null;
	#sseMachineSlug = '';
	#lastSseThreadEventAt = 0;
	#lastThreadsListAt = 0;
	#lastSilentSseReconcileAt = 0;
	#fleetPollTick = 0;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- bounded guard against late thread.delta flipping finished turns back to working
	#recentlyEndedTurns = new Map<string, number>();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- coalesces concurrent per-machine thread refreshes
	#machineThreadsInFlight = new Map<string, Promise<void>>();
	#ttlTimer: ReturnType<typeof setInterval> | null = null;
	#fallbackTimer: ReturnType<typeof setInterval> | null = null;
	#fleetPollTimer: ReturnType<typeof setInterval> | null = null;
	#fleetPollIntervalMs = 0;
	#hiddenAt = 0;
	#lastFleetSyncAt = 0;
	#resumeInFlight: Promise<void> | null = null;
	#fleetRefreshInFlight: Promise<void> | null = null;
	#activeLifecycleCount = 0;
	#gitRefreshTimer: ReturnType<typeof setTimeout> | null = null;
	#activeWorktreeOverride: string | undefined = undefined;
	#gitRefreshSeq = 0;
	#gitInFlightKey = '';
	#machineLoadSeq = 0;
	#commandsLoadSeq = 0;
	#threadLoadSeq = 0;
	#navSeq = 0;
	#splitNavSeq = 0;
	#optimisticSeq = 0;
	#defaultModelUserSeq = 0;
	#persistedDefaultModels: PersistedDefaultModelStore = { byMachine: {} };
	#lastDeltaSummarySyncAt = 0;
	#pendingDeltaQueue: WorkspaceEvent[] = [];
	#deltaFlushRafId: number | null = null;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- short-lived ring buffer for deltas arriving during POST /threads flight
	#earlyDeltasByThread = new Map<string, { at: number; events: WorkspaceEvent[] }>();
	#mounted = false;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive internal SWR cache
	#resourceCache = new Map<string, CachedMachineResources>();
	#resourceCacheVersion = $state<number>(0);
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- per-(machine,worktree,agent) commands cache
	#commandsCache = new Map<string, { at: number; commands: SlashCommandOption[] }>();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- in-flight wake deduplication table
	#inFlightWakes = new Map<string, Promise<Machine>>();
	#hydratingAttachments = $state<Record<string, boolean>>({});
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive hydration deduplication sets
	#hydratingAttachmentKeys = new Set<string>();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive settled unhydrated attachment set
	#settledUnhydratedAttachmentKeys = new Set<string>();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- transient hydration retry backoff map
	#transientAttachmentRetryAfter = new Map<string, number>();
	#applyingSyncedState = false;
	#unsubscribeGoalUi: (() => void) | null = null;
	#unsubscribeShortcuts: (() => void) | null = null;

	constructor() {
		this.#unsubscribeGoalUi = goalUiState.subscribe(() => {
			if (this.#applyingSyncedState) return;
			this.#markWorkspaceStateDirty('structural');
		});
		this.#unsubscribeShortcuts = shortcutPrefs.onChange(() => {
			if (this.#applyingSyncedState) return;
			this.#markWorkspaceStateDirty('structural');
		});
		if (isBrowser()) {
			armChime(() => this.#threads.some((t) => t.subscribed));
			const isWide = window.innerWidth >= 1024;
			this.#railOpen = isWide ? readBool('railOpen', true) : false;
			this.#railWidthPx = readNum('railWidthPx', 264, 232, 320);
			this.#railGroupMode = readString(
				'railGroupMode',
				['machine', 'groups', 'recent'] as const,
				'machine'
			);
			this.#collapsedMachines = readBoolMap('collapsedMachines');
			const savedInspector = isWide ? readNullableInspector(null) : null;
			this.#inspectorMode = savedInspector === 'file' ? null : savedInspector;
			this.#inspectorWidthPct = readNum('inspectorWidthPct', 40, 28, 60);
			this.#machineInspectorWidthPx = readNum('machineInspectorWidthPx', 360, 340, 460);
			const restored = loadPersistedDrafts();
			this.#draftsByKey = restored.texts;
			this.#attachmentsByKey = restored.attachments;
			this.#draftTimestamps = restored.timestamps;
			this.#persistedDefaultModels = loadPersistedDefaultModels();
			this.#syncMeta = loadWorkspaceSyncMeta();
			this.#sidebarOrgWriterRev = readSidebarOrgWriterRev();
			this.#lastTrustedSidebarOrg = loadSidebarOrgState();
			if (this.#persistedDefaultModels.global) {
				this.#draftAgent = this.#persistedDefaultModels.global.agent;
				this.#draftModel = this.#persistedDefaultModels.global.model;
				this.#draftEffort = this.#persistedDefaultModels.global.effort;
			}
		}
	}

	// ---------- Readonly State Getters ----------

	get health(): HealthResponse | undefined {
		return this.#health;
	}

	get machines(): Machine[] {
		return this.#machines;
	}

	get activeMachineSlug(): string {
		return this.#activeMachineSlug;
	}

	get activeMachine(): Machine | undefined {
		return this.#machines.find((m) => m.slug === this.#activeMachineSlug);
	}

	get threads(): ThreadSummary[] {
		return this.#threads;
	}

	get queriedMachines(): readonly string[] {
		return this.#queriedMachines;
	}

	/**
	 * Without the threads on screen. A thread that is still being made is in no
	 * machine's list, and one deleted elsewhere can still be open here. The rail
	 * records a visit to what is open, so pruning the same key would never end.
	 */
	get goneThreadKeys(): ReadonlySet<string> {
		const gone = this.#goneThreadKeys;
		const open = [
			this.#activeThreadId && makeThreadKey(this.#activeMachineSlug, this.#activeThreadId),
			this.#sideThread && makeThreadKey(this.#sideThread.machine, this.#sideThread.threadId)
		].filter((k): k is string => Boolean(k) && gone.has(k as string));
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a copy that nobody changes
		return open.length > 0 ? new Set([...gone].filter((k) => !open.includes(k))) : gone;
	}

	/** `keysBeforeList` is `#savedThreadKeys()` from before the list was requested. */
	#noteGoneThreads(
		keysBeforeList: ReadonlySet<string>,
		listed: readonly ThreadSummary[],
		listedMachines: readonly string[]
	): void {
		const next = resolveGoneThreadKeys(
			this.#goneThreadKeys,
			keysBeforeList,
			listed,
			listedMachines
		);
		if (next.size === 0 && this.#goneThreadKeys.size === 0) return;
		this.#goneThreadKeys = next;
	}

	#savedThreadKeys(): Set<string> {
		return sidebarOrgThreadKeys(this.readSidebarOrg());
	}

	#isMachineAwakeForPrune(slug: string): boolean {
		if (!slug) return false;
		const machine = this.#machines.find((m) => m.slug === slug);
		return isMachineReachable(machine);
	}

	#setQueriedMachines(next: string[]): void {
		if (
			next.length === this.#queriedMachines.length &&
			next.every((slug, i) => slug === this.#queriedMachines[i])
		) {
			return;
		}
		this.#queriedMachines = next;
		this.#loadGoals();
	}

	#replaceQueriedMachines(slugs: Iterable<string>): void {
		const next: string[] = [];
		for (const slug of slugs) {
			if (slug && this.#isMachineAwakeForPrune(slug) && !next.includes(slug)) {
				next.push(slug);
			}
		}
		this.#setQueriedMachines(next);
	}

	#markMachineQueried(slug: string): void {
		if (!slug || !this.#isMachineAwakeForPrune(slug)) {
			this.#dropQueriedMachine(slug);
			return;
		}
		if (!this.#queriedMachines.includes(slug)) {
			this.#queriedMachines = [...this.#queriedMachines, slug];
		}
		this.#loadGoals();
	}

	#dropQueriedMachine(slug: string): void {
		if (!slug || !this.#queriedMachines.includes(slug)) return;
		this.#queriedMachines = this.#queriedMachines.filter((s) => s !== slug);
	}

	#pruneQueriedMachinesToAwake(): void {
		if (this.#queriedMachines.length === 0) return;
		const next = this.#queriedMachines.filter((slug) => this.#isMachineAwakeForPrune(slug));
		this.#setQueriedMachines(next);
	}

	get activeThreadId(): string | undefined {
		return this.#activeThreadId;
	}

	get activeThreadSummary(): ThreadSummary | undefined {
		if (!this.#activeThreadId) return undefined;
		const live = this.#threads.find(
			(t) =>
				t.id === this.#activeThreadId &&
				(!this.#activeMachineSlug || t.machine === this.#activeMachineSlug)
		);
		if (live) return live;
		if (!this.#activeMachineSlug) return undefined;
		return workspaceThreadCache
			.getMachineSummaries(this.#activeMachineSlug, { resting: true })
			.find((t) => t.id === this.#activeThreadId);
	}

	get activeThread(): ThreadDetail | undefined {
		return this.#activeThread;
	}

	get activeThreadFromCache(): boolean {
		return this.#activeThreadFromCache;
	}

	get splitThread(): ThreadDetail | undefined {
		return this.#splitThread;
	}

	get splitThreadSummary(): ThreadSummary | undefined {
		if (!this.#sideThread) return undefined;
		const { machine, threadId } = this.#sideThread;
		return this.#threads.find((t) => t.machine === machine && t.id === threadId);
	}

	get loadingSplitThread(): boolean {
		return this.#loadingSplitThread;
	}

	get splitThreadError(): string | null {
		return this.#splitThreadError;
	}

	get focusedPane(): 'main' | 'split' {
		return this.#focusedPane;
	}

	setFocusedPane(pane: 'main' | 'split'): void {
		this.#focusedPane = pane;
	}

	get findPane(): 'main' | 'split' {
		return this.#findPane;
	}

	#isSplitTarget(machine: string, threadId: string): boolean {
		return Boolean(
			this.#splitThread &&
				this.#splitThread.machine === machine &&
				this.#splitThread.id === threadId
		);
	}

	#matchesSideThread(machine: string, threadId: string): boolean {
		return Boolean(
			this.#sideThread &&
				this.#sideThread.machine === machine &&
				this.#sideThread.threadId === threadId
		);
	}

	/**
	 * A side thread opened from the centre stays while the centre is its anchor, a thread with the
	 * same parent as either, the parent itself, or a thread of the goal either works for.
	 */
	#inSideThreadFamily(machine: string, threadId: string): boolean {
		const side = this.#sideThread;
		if (!side) return false;
		const anchor = this.#sideThreadAnchor;
		if (anchor && anchor.machine === machine && anchor.threadId === threadId) return true;
		const find = (m: string, id: string) => this.#threads.find((t) => t.machine === m && t.id === id);
		const next = find(machine, threadId);
		for (const ref of anchor ? [side, anchor] : [side]) {
			if (ref.machine !== machine) continue;
			const member = find(ref.machine, ref.threadId);
			const parent = member?.is_subagent ? member.parent_thread_id : undefined;
			if (parent && (parent === threadId || (next?.is_subagent && next.parent_thread_id === parent))) {
				return true;
			}
			if (next?.is_subagent && next.parent_thread_id === ref.threadId) return true;
			const goal = goalsClient.byThread(ref.threadId, ref.machine);
			if (goal && (goal.lead_thread_id === threadId || goal.thread_ids.includes(threadId))) {
				return true;
			}
		}
		return false;
	}

	#clearSplitThreadState(): void {
		++this.#splitNavSeq;
		this.#sideThreadPinned = false;
		this.#sideThreadAnchor = null;
		this.#sideThread = null;
		this.#splitThread = undefined;
		this.#loadingSplitThread = false;
		this.#splitThreadError = null;
		this.#focusedPane = 'main';
	}

	getThreadDetail(target?: ThreadTarget): ThreadDetail | undefined {
		if (!target) return this.#activeThread;
		if (
			this.#activeThread &&
			this.#activeThread.machine === target.machine &&
			this.#activeThread.id === target.threadId
		) {
			return this.#activeThread;
		}
		if (
			this.#splitThread &&
			this.#splitThread.machine === target.machine &&
			this.#splitThread.id === target.threadId
		) {
			return this.#splitThread;
		}
		return undefined;
	}

	getThreadSummary(target?: ThreadTarget): ThreadSummary | undefined {
		if (!target) return this.activeThreadSummary;
		return this.#threads.find((t) => t.machine === target.machine && t.id === target.threadId);
	}

	get wakingState(): WakingState | null {
		return this.#wakingState;
	}

	get wakeError(): WakeErrorState | null {
		return this.#wakeError;
	}

	isMachineWaking(slug: string): boolean {
		return Boolean(slug && this.#wakingSlugs[slug]);
	}

	wakingTierFor(slug: string): 'paused' | 'frozen' | 'stopped' | undefined {
		return slug ? this.#wakingSlugs[slug] : undefined;
	}

	wakingStartedAtFor(slug: string): number | undefined {
		return slug ? this.#wakingStartedAtBySlug[slug] : undefined;
	}

	noteComposerUserEdit(slug?: string): void {
		const target = slug || this.#activeMachineSlug;
		if (this.#pendingWakeSubmit && (!target || this.#pendingWakeSubmit.machine === target)) {
			this.#pendingWakeSubmit = null;
		}
	}

	prewakeMachineForCompose(slug?: string): void {
		if (!this.#usesCloudMachineSemantics()) return;
		const target = slug || this.#activeMachineSlug;
		if (!target) return;
		if (this.isMachineWaking(target) || this.#inFlightWakes.has(target)) return;
		if (this.#prewakeSuppressedSlug === target || this.#wakeError?.slug === target) return;
		const mObj = this.#machines.find((m) => m.slug === target);
		if (!mObj || mObj.state !== 'running' || !mObj.resting) return;
		void this.runLifecycle(target, 'wake', undefined, { forCompose: true }).catch(() => {
			//Recoverable wake errors surface inline via #wakeError; suppress keystroke retry loops.
		});
	}

	async ensureMachineAwakeForComposer(slug: string): Promise<void> {
		await this.#ensureHostedMachineAwake(slug);
	}

	isThreadCachedResting(thread: ThreadSummary): boolean {
		if (!this.#usesCloudMachineSemantics()) return false;
		const m = this.#machines.find((item) => item.slug === thread.machine);
		return Boolean(m && m.state === 'running' && m.resting);
	}

	isRemoteMachineReachable(machine?: Machine): boolean {
		return workspaceHost.isRemoteMachineReachable(
			machine ?? this.activeMachine,
			this.#health?.mode
		);
	}

	#isWorkspaceStateSyncEnabled(): boolean {
		const hostSync = workspaceHost.transport?.workspaceStateSyncEnabled;
		if (hostSync) return hostSync();
		return workspaceMode.isHosted;
	}

	#usesCloudMachineSemantics(): boolean {
		if (workspaceMode.isHosted) return true;
		return Boolean(workspaceHost.transport?.usesCloudMachineReachability?.());
	}

	get agents(): AgentOption[] {
		return this.#agents;
	}

	agentsForMachine(slug?: string): AgentOption[] {
		const target = slug || this.#activeMachineSlug;
		if (!target || target === this.#activeMachineSlug) return this.#agents;
		void this.#resourceCacheVersion;
		const cached = this.#resourceCache.get(target)?.agents;
		if (cached !== undefined && (cached.length > 0 || target in this.#agentsFetchedAtByMachine)) {
			return cached;
		}
		return this.#agents;
	}

	get activeRepoSlug(): string | undefined {
		const extract = (url?: string): string | undefined => {
			if (!url) return undefined;
			const m = url.match(/github\.com[/:]([^/\s]+\/[^/\s#?]+?)(?:\.git|\/pull\/|\/issues\/|\/|$)/i);
			return m?.[1];
		};
		const fromBranch = extract(this.#gitBranches?.pr?.url);
		if (fromBranch) return fromBranch;
		const fromActive = extract(this.#activeThread?.pr_url);
		if (fromActive) return fromActive;
		if (this.#activeMachineSlug) {
			for (const t of this.#threads) {
				if (t.machine !== this.#activeMachineSlug || !t.pr_url) continue;
				const slug = extract(t.pr_url);
				if (slug) return slug;
			}
		}
		return undefined;
	}

	get slashCommands(): SlashCommandOption[] {
		return this.#slashCommands;
	}

	get freshSessionArmed(): boolean {
		return this.isFreshSessionArmed();
	}

	isFreshSessionArmed(target?: ThreadTarget): boolean {
		if (target) {
			return Boolean(this.#freshSessionArmedByKey[`${target.machine}::${target.threadId}`]);
		}
		if (this.#draftNewThread || !this.#activeThread) return false;
		const key = `${this.#activeThread.machine}::${this.#activeThread.id}`;
		return Boolean(this.#freshSessionArmedByKey[key]);
	}

	#currentAsideScope(): string {
		const machine =
			(!this.#draftNewThread ? this.#activeThread?.machine : undefined) ??
			this.#activeMachineSlug;
		if (!machine) return '';
		if (!this.#draftNewThread && this.#activeThread) {
			return `${machine}::${this.#activeThread.id}`;
		}
		return `${machine}::draft`;
	}

	get activeAside(): AsideEntry | null {
		const scope = this.#currentAsideScope();
		if (!scope || this.#asideHiddenByScope[scope]) return null;
		return this.#asideByScope[scope] ?? null;
	}

	get canReopenLastAside(): boolean {
		const scope = this.#currentAsideScope();
		if (!scope || !this.#asideHiddenByScope[scope]) return false;
		const entry = this.#asideByScope[scope];
		return Boolean(entry && entry.status === 'ready');
	}

	get alwaysExpandThinking(): boolean {
		return this.#alwaysExpandThinking;
	}

	get chatFontSize(): number {
		return this.#chatFontSize;
	}

	toggleAlwaysExpandThinking(): boolean {
		this.#alwaysExpandThinking = !this.#alwaysExpandThinking;
		writeStorage('expandThinking', String(this.#alwaysExpandThinking));
		this.#markWorkspaceStateDirty('structural');
		return this.#alwaysExpandThinking;
	}

	adjustChatFontSize(delta: number): number {
		const next = Math.max(12, Math.min(22, this.#chatFontSize + delta));
		this.#chatFontSize = next;
		writeStorage('chatFontPx', String(next));
		this.#markWorkspaceStateDirty('structural');
		return next;
	}

	resetChatFontSize(): number {
		this.#chatFontSize = 14;
		writeStorage('chatFontPx', '14');
		this.#markWorkspaceStateDirty('structural');
		return 14;
	}

	armFreshSession(target?: ThreadTarget): void {
		if (target) {
			const key = `${target.machine}::${target.threadId}`;
			this.#freshSessionArmedByKey = { ...this.#freshSessionArmedByKey, [key]: true };
			return;
		}
		if (this.#draftNewThread || !this.#activeThread) return;
		const key = `${this.#activeThread.machine}::${this.#activeThread.id}`;
		this.#freshSessionArmedByKey = { ...this.#freshSessionArmedByKey, [key]: true };
	}

	clearFreshSession(target?: ThreadTarget): void {
		if (target) {
			const key = `${target.machine}::${target.threadId}`;
			if (!this.#freshSessionArmedByKey[key]) return;
			const next = { ...this.#freshSessionArmedByKey };
			delete next[key];
			this.#freshSessionArmedByKey = next;
			return;
		}
		if (this.#draftNewThread || !this.#activeThread) return;
		const key = `${this.#activeThread.machine}::${this.#activeThread.id}`;
		if (!this.#freshSessionArmedByKey[key]) return;
		const next = { ...this.#freshSessionArmedByKey };
		delete next[key];
		this.#freshSessionArmedByKey = next;
	}

	get draftAgent(): AgentKind {
		if (
			this.#draftAgent &&
			(this.#agents.length === 0 ||
				this.#agents.some((a) => a.kind === this.#draftAgent && a.installed))
		) {
			return this.#draftAgent;
		}
		return this.#agents.find((a) => a.installed)?.kind ?? this.#agents[0]?.kind ?? 'claude';
	}

	get draftModel(): string {
		const agentKind = this.draftAgent;
		const agentOpt = this.#agents.find((a) => a.kind === agentKind);
		if (
			this.#draftModel &&
			(!agentOpt ||
				agentOpt.models.length === 0 ||
				agentOpt.models.some((m) => m.id === this.#draftModel))
		) {
			return this.#draftModel;
		}
		const saved = this.#preferences?.agent_defaults?.[this.draftAgent]?.model?.trim();
		if (
			saved &&
			(!agentOpt ||
				agentOpt.degraded ||
				agentOpt.models.length === 0 ||
				agentOpt.models.some((m) => m.id === saved))
		) {
			return saved;
		}
		return agentOpt?.default_model || agentOpt?.models[0]?.id || '';
	}

	#applyLocalDefaultModel(machine?: string): void {
		const target =
			(machine ? this.#persistedDefaultModels.byMachine[machine] : undefined) ??
			this.#persistedDefaultModels.global;
		if (!target) return;
		this.#draftAgent = target.agent;
		this.#draftModel = target.model;
		this.#draftEffort = target.effort;
	}

	#applyServerDefaultModel(machine: string, prefs: MachinePreferences | undefined): boolean {
		if (!prefs) return false;
		const agent =
			typeof prefs.default_agent === 'string' &&
			(VALID_AGENT_KINDS as readonly string[]).includes(prefs.default_agent)
				? (prefs.default_agent as AgentKind)
				: undefined;
		const model = typeof prefs.default_model === 'string' ? prefs.default_model.trim() : '';
		if (!agent || !model || model.length > 128) return false;
		const effort =
			typeof prefs.default_effort === 'string' &&
			(VALID_EFFORT_LEVELS as readonly string[]).includes(prefs.default_effort)
				? (prefs.default_effort as EffortLevel)
				: undefined;

		const changed =
			this.#draftAgent !== agent ||
			this.#draftModel !== model ||
			this.#draftEffort !== effort;
		this.#draftAgent = agent;
		this.#draftModel = model;
		this.#draftEffort = effort;

		const entry: PersistedDefaultModel = effort ? { agent, model, effort } : { agent, model };
		const nextByMachine = { ...this.#persistedDefaultModels.byMachine };
		delete nextByMachine[machine];
		nextByMachine[machine] = entry;
		this.#persistedDefaultModels = {
			global: entry,
			byMachine: nextByMachine
		};
		savePersistedDefaultModels(this.#persistedDefaultModels);
		return changed;
	}

	#persistDefaultModel(agent: AgentKind, model: string, effort?: EffortLevel): void {
		const trimmedModel = model.trim();
		if (!trimmedModel || trimmedModel.length > 128) return;
		const seqAtSend = ++this.#defaultModelUserSeq;
		const entry: PersistedDefaultModel = effort
			? { agent, model: trimmedModel, effort }
			: { agent, model: trimmedModel };
		const slug = this.#activeMachineSlug;
		const nextByMachine = { ...this.#persistedDefaultModels.byMachine };
		if (slug) {
			delete nextByMachine[slug];
			nextByMachine[slug] = entry;
		}
		this.#persistedDefaultModels = {
			global: entry,
			byMachine: nextByMachine
		};
		savePersistedDefaultModels(this.#persistedDefaultModels);
		this.#markWorkspaceStateDirty('structural');

		if (!slug) return;
		const machineObj = this.#machines.find((m) => m.slug === slug);
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(machineObj)) return;
		if (this.#workspaceUnavailable?.slug === slug) return;

		const nextAgentDefaults = {
			...(this.#preferences?.agent_defaults ?? {}),
			[agent]: { model: trimmedModel, ...(effort ? { effort } : {}) }
		};
		const optimisticPrefs: MachinePreferences = {
			notify_when_away: this.#preferences?.notify_when_away ?? false,
			...(this.#preferences ?? {}),
			default_agent: agent,
			default_model: trimmedModel,
			default_effort: effort ?? '',
			agent_defaults: nextAgentDefaults
		};
		this.#preferences = optimisticPrefs;
		this.#patchResourceCache(slug, { preferences: optimisticPrefs });

		void api
			.updatePreferences(slug, {
				default_agent: agent,
				default_model: trimmedModel,
				default_effort: effort ?? ''
			})
			.then((updated) => {
				if (this.#defaultModelUserSeq !== seqAtSend) return;
				// Preserve locally chosen fields when talking to an older daemon that omits them.
				const merged: MachinePreferences = {
					...updated,
					default_agent: updated.default_agent || agent,
					default_model: updated.default_model || trimmedModel,
					default_effort:
						updated.default_agent || updated.default_model
							? (updated.default_effort ?? '')
							: (effort ?? ''),
					agent_defaults: {
						...nextAgentDefaults,
						...(updated.agent_defaults ?? {})
					}
				};
				this.#patchResourceCache(slug, { preferences: merged });
				if (slug === this.#activeMachineSlug) {
					this.#preferences = merged;
				}
			})
			.catch(() => {
				// Best-effort server sync; localStorage already persisted the choice.
			});
	}

	setDraftAgentModel(agent: AgentKind, model: string, effort?: EffortLevel): void {
		this.#draftAgent = agent;
		this.#draftModel = model;
		const agentOpt = this.#agents.find((a) => a.kind === agent);
		const modelOpt = agentOpt?.models.find((m) => m.id === model);
		const variantHit = findModelVariantGroup(agentOpt, model);
		if (variantHit?.group.variants && variantHit.effort) {
			this.#draftEffort = variantHit.effort;
		} else if (modelOpt?.effort_levels && modelOpt.effort_levels.length > 0) {
			if (effort && modelOpt.effort_levels.includes(effort)) {
				this.#draftEffort = effort;
			} else if (!this.#draftEffort || !modelOpt.effort_levels.includes(this.#draftEffort)) {
				this.#draftEffort = modelOpt.default_effort ?? modelOpt.effort_levels[0];
			}
		} else if (effort && !modelOpt) {
			this.#draftEffort = effort;
		} else {
			this.#draftEffort = undefined;
		}
		if (model.trim()) {
			this.#persistDefaultModel(agent, model, this.#draftEffort);
		}
	}

	getAgentFor(target?: ThreadTarget): AgentKind {
		if (!target) {
			return !this.#draftNewThread && this.#activeThread
				? this.#activeThread.agent
				: this.draftAgent;
		}
		const detail = this.getThreadDetail(target);
		if (detail?.agent) return detail.agent;
		const summary = this.getThreadSummary(target);
		if (summary?.agent) return summary.agent;
		const agents = this.agentsForMachine(target.machine);
		return agents.find((a) => a.installed)?.kind ?? agents[0]?.kind ?? this.draftAgent;
	}

	getModelFor(target?: ThreadTarget): string {
		if (!target) {
			return !this.#draftNewThread && this.#activeThread
				? this.#activeThread.model
				: this.draftModel;
		}
		const detail = this.getThreadDetail(target);
		if (detail?.model) return detail.model;
		const summary = this.getThreadSummary(target);
		if (summary?.model) return summary.model;
		const agentKind = this.getAgentFor(target);
		const agentOpt = this.agentsForMachine(target.machine).find((a) => a.kind === agentKind);
		const machinePrefs =
			this.#resourceCache.get(target.machine)?.preferences ??
			(target.machine === this.#activeMachineSlug ? this.#preferences : undefined);
		const saved = machinePrefs?.agent_defaults?.[agentKind]?.model?.trim();
		if (
			saved &&
			(!agentOpt ||
				agentOpt.degraded ||
				agentOpt.models.length === 0 ||
				agentOpt.models.some((m) => m.id === saved))
		) {
			return saved;
		}
		return agentOpt?.default_model || agentOpt?.models[0]?.id || '';
	}

	getModelOptionFor(target?: ThreadTarget): AgentModelOption | undefined {
		const agents = target ? this.agentsForMachine(target.machine) : this.#agents;
		const agentKind = this.getAgentFor(target);
		const modelId = this.getModelFor(target);
		const agentOpt = agents.find((a) => a.kind === agentKind);
		if (!agentOpt) return undefined;
		return (
			agentOpt.models.find((m) => m.id === modelId) ??
			agentOpt.models.find((m) => m.id === agentOpt.default_model)
		);
	}

	get currentModelOption(): AgentModelOption | undefined {
		return this.getModelOptionFor();
	}

	get draftEffort(): EffortLevel | undefined {
		const agentOpt = this.#agents.find((a) => a.kind === this.draftAgent);
		const variantHit = findModelVariantGroup(agentOpt, this.draftModel);
		if (variantHit?.group.variants && variantHit.effort) {
			return variantHit.effort;
		}
		const levels = this.currentModelOption?.effort_levels;
		if (!levels || levels.length === 0) return undefined;
		if (this.#draftEffort && levels.includes(this.#draftEffort)) {
			return this.#draftEffort;
		}
		return this.currentModelOption?.default_effort ?? levels[0];
	}

	getEffortOptionsFor(target?: ThreadTarget): EffortLevel[] {
		const agents = target ? this.agentsForMachine(target.machine) : this.#agents;
		const agentKind = this.getAgentFor(target);
		const modelId = this.getModelFor(target);
		const agentOpt = agents.find((a) => a.kind === agentKind);
		const variantHit = findModelVariantGroup(agentOpt, modelId);
		if (variantHit?.group.variants) {
			return [...variantHit.group.effortLevels];
		}
		const modelOpt = this.getModelOptionFor(target);
		return modelOpt?.effort_levels ? [...modelOpt.effort_levels] : [];
	}

	getEffortFor(target?: ThreadTarget): EffortLevel | undefined {
		const agents = target ? this.agentsForMachine(target.machine) : this.#agents;
		const agentKind = this.getAgentFor(target);
		const modelId = this.getModelFor(target);
		const agentOpt = agents.find((a) => a.kind === agentKind);
		const variantHit = findModelVariantGroup(agentOpt, modelId);
		if (variantHit?.group.variants && variantHit.effort) {
			return variantHit.effort;
		}
		const modelOpt = this.getModelOptionFor(target);
		const levels = modelOpt?.effort_levels;
		if (!levels || levels.length === 0) return undefined;
		const threadEff = target
			? (this.getThreadDetail(target)?.effort ?? this.getThreadSummary(target)?.effort)
			: !this.#draftNewThread
				? this.#activeThread?.effort
				: undefined;
		if (threadEff && levels.includes(threadEff)) return threadEff;
		if (!target && this.#draftEffort && levels.includes(this.#draftEffort)) {
			return this.#draftEffort;
		}
		return modelOpt?.default_effort ?? levels[0];
	}

	get activeEffort(): EffortLevel | undefined {
		return this.getEffortFor();
	}

	async setEffort(effort: EffortLevel, target?: ThreadTarget): Promise<void> {
		if (target) {
			const agents = this.agentsForMachine(target.machine);
			const agentKind = this.getAgentFor(target);
			const modelId = this.getModelFor(target);
			const agentOpt = agents.find((a) => a.kind === agentKind);
			const variantHit = findModelVariantGroup(agentOpt, modelId);
			const variantTarget = variantHit?.group.variants?.[effort];
			const detail = this.getThreadDetail(target);
			const prevEffort = detail?.effort;
			const prevModel = detail?.model;
			if (detail) {
				this.#applyOptimisticThreadDetail({
					...detail,
					effort,
					...(variantTarget ? { model: variantTarget.id } : {})
				});
			}
			try {
				await this.updateThreadSettings(
					variantTarget ? { model: variantTarget.id, effort } : { effort },
					target.machine,
					target.threadId
				);
			} catch (err) {
				const cur = this.getThreadDetail(target);
				if (cur && detail) {
					this.#applyOptimisticThreadDetail({
						...cur,
						effort: prevEffort,
						model: prevModel ?? cur.model
					});
				}
				toast.error(err instanceof Error ? err.message : 'Could not update effort');
			}
			return;
		}

		const agentKind = !this.#draftNewThread && this.#activeThread ? this.#activeThread.agent : this.draftAgent;
		const modelId = !this.#draftNewThread && this.#activeThread ? this.#activeThread.model : this.draftModel;
		const agentOpt = this.#agents.find((a) => a.kind === agentKind);
		const variantHit = findModelVariantGroup(agentOpt, modelId);
		const variantTarget = variantHit?.group.variants?.[effort];

		this.#draftEffort = effort;
		const nextModel = variantTarget ? variantTarget.id : modelId;
		if (agentKind && nextModel) {
			this.#draftAgent = agentKind;
			this.#draftModel = nextModel;
			this.#persistDefaultModel(agentKind, nextModel, effort);
		}
		if (!this.#draftNewThread && this.#activeThread) {
			const prevEffort = this.#activeThread.effort;
			const prevModel = this.#activeThread.model;
			this.#activeThread = {
				...this.#activeThread,
				effort,
				...(variantTarget ? { model: variantTarget.id } : {})
			};
			try {
				await this.updateThreadSettings(
					variantTarget ? { model: variantTarget.id, effort } : { effort }
				);
			} catch (err) {
				if (this.#activeThread) {
					this.#activeThread = {
						...this.#activeThread,
						effort: prevEffort,
						model: prevModel
					};
				}
				toast.error(err instanceof Error ? err.message : 'Could not update effort');
			}
		}
	}

	async cycleEffort(target?: ThreadTarget): Promise<EffortLevel | null> {
		const agents = target ? this.agentsForMachine(target.machine) : this.#agents;
		const agentKind = this.getAgentFor(target);
		const modelId = this.getModelFor(target);
		const agentOpt = agents.find((a) => a.kind === agentKind);
		const variantHit = findModelVariantGroup(agentOpt, modelId);
		const levels = this.getEffortOptionsFor(target);
		if (!levels || levels.length < 2) return null;
		const modelOpt = this.getModelOptionFor(target);
		const cur =
			this.getEffortFor(target) ??
			variantHit?.group.defaultEffort ??
			modelOpt?.default_effort ??
			levels[0];
		const idx = levels.indexOf(cur);
		const next = levels[(idx + 1) % levels.length];
		const resolved = variantHit?.group.variants
			? resolveVariantForEffort(variantHit.group, next)
			: null;
		await this.setEffort(next, target);
		const label =
			(resolved && variantHit?.group.effortLabels[next]) || formatEffortLabel(next);
		toast(`Effort: ${label}`);
		return next;
	}

	get draftAccessMode(): AccessMode {
		return this.#draftAccessMode;
	}

	set draftAccessMode(mode: AccessMode) {
		this.#draftAccessMode = mode;
	}

	async cycleAccessMode(target?: ThreadTarget): Promise<AccessMode | null> {
		const order: AccessMode[] = ['full', 'supervised', 'plan'];
		const labels: Record<AccessMode, string> = {
			full: 'YOLO',
			supervised: 'Ask first',
			plan: 'Plan only'
		};
		const thread = target
			? this.getThreadDetail(target)
			: this.#draftNewThread
				? undefined
				: this.#activeThread;
		const cur: AccessMode = thread?.access_mode ?? this.#draftAccessMode;
		const next = order[(order.indexOf(cur) + 1) % order.length];
		this.#draftAccessMode = next;
		if (thread || target) {
			try {
				if (target) {
					await this.updateThreadSettings({ access_mode: next }, target);
				} else if (thread) {
					await this.updateThreadSettings({ access_mode: next }, thread.machine, thread.id);
				}
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'Failed to switch access mode');
				return null;
			}
		}
		toast(`Mode: ${labels[next]}`);
		return next;
	}

	async steerFirstQueued(target?: ThreadTarget): Promise<boolean> {
		const thread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!thread || !Array.isArray(thread.queue) || thread.queue.length === 0) {
			return false;
		}
		const first = thread.queue.find((q) => !q.peer_origin);
		if (!first) return false;
		const resolvedTarget: ThreadTarget | undefined = target
			? { machine: thread.machine, threadId: thread.id }
			: undefined;
		try {
			await this.deleteQueuedMessage(first.id, resolvedTarget);
			await this.sendMessage(
				first.text,
				{
					mode: 'steer',
					force: true,
					attachments: first.attachments
				},
				resolvedTarget
			);
			return true;
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to send queued prompt');
			return false;
		}
	}

	stashOrPopDraft(target?: ThreadTarget): 'stashed' | 'restored' | 'empty' {
		const key = this.#draftKeyFor(target);
		const current = this.getComposerDraft(target);
		if (current.trim().length > 0) {
			this.#stashedDrafts.set(key, current);
			this.setComposerDraft('', target);
			toast('Draft stashed');
			return 'stashed';
		}
		const saved = this.#stashedDrafts.get(key);
		if (!saved) return 'empty';
		this.#stashedDrafts.delete(key);
		this.setComposerDraft(saved, target);
		this.focusComposer();
		toast('Draft restored');
		return 'restored';
	}

	armAsideDraft(): void {
		const current = this.composerDraft;
		if (!/^\s*\/(btw|aside|side)\b/i.test(current)) {
			this.composerDraft = current.trim().length > 0 ? `/btw ${current.trimStart()}` : '/btw ';
		}
		this.focusComposer();
	}

	stepAdjacentThread(delta: 1 | -1): boolean {
		const slug = this.#activeMachineSlug;
		const open = this.#threads.filter((t) => !t.settled && (!slug || t.machine === slug));
		if (open.length === 0) return false;
		const curIdx = open.findIndex((t) => t.id === this.#activeThreadId && !this.#draftNewThread);
		let nextIdx: number;
		if (curIdx === -1) {
			nextIdx = delta > 0 ? 0 : open.length - 1;
		} else {
			nextIdx = (curIdx + delta + open.length) % open.length;
		}
		const target = open[nextIdx];
		if (!target) return false;
		void this.selectThread(target.machine, target.id);
		return true;
	}

	async togglePinActiveThread(): Promise<boolean> {
		const thread = this.#draftNewThread ? undefined : this.#activeThread;
		if (!thread) return false;
		const next = !thread.pinned;
		await this.updateThreadSettings({ pinned: next }, thread.machine, thread.id);
		toast(next ? 'Pinned thread' : 'Unpinned thread');
		return next;
	}

	async toggleSettleActiveThread(): Promise<boolean> {
		const thread = this.#draftNewThread ? undefined : this.#activeThread;
		if (!thread) return false;
		const next = !thread.settled;
		await this.settleThread(thread.machine, thread.id, next);
		return next;
	}

	get notifyWhenAway(): boolean {
		return (
			this.#preferences?.notify_when_away ??
			this.#governance?.notify_when_away ??
			this.activeMachine?.notify_when_away ??
			false
		);
	}

	get notifyChannelsConfigured(): boolean | undefined {
		return (
			this.#preferences?.notify_channels_configured ??
			this.#governance?.notify_channels_configured
		);
	}

	get gitState(): GitState | undefined {
		return this.#gitState;
	}

	get gitBranches(): GitBranchesResponse | undefined {
		return this.#gitBranches;
	}

	get rewinding(): boolean {
		return this.isRewinding();
	}

	isRewinding(target?: ThreadTarget): boolean {
		return Boolean(this.#rewindingByKey[this.#draftKeyFor(target)]);
	}

	get selectedCheckpointOrdinal(): number | null {
		return this.#selectedCheckpointOrdinal;
	}

	set selectedCheckpointOrdinal(v: number | null) {
		this.#selectedCheckpointOrdinal = v;
	}

	get trackedChangesCount(): number {
		if (!this.#gitState) return 0;
		if (typeof this.#gitState.tracked_count === 'number') {
			return this.#gitState.tracked_count;
		}
		return this.#gitState.files.filter((f) => f.status !== 'U').length;
	}

	get untrackedChangesCount(): number {
		if (!this.#gitState) return 0;
		if (typeof this.#gitState.untracked_count === 'number') {
			return this.#gitState.untracked_count;
		}
		return this.#gitState.files.filter((f) => f.status === 'U').length;
	}

	get ports(): ListeningPort[] {
		return this.#ports;
	}

	get governance(): MachineGovernance | undefined {
		return this.#governance;
	}

	get terminals(): TerminalWindow[] {
		return this.#terminals;
	}

	get sseStatus(): SseStatus {
		return this.#sseStatus;
	}

	get initialized(): boolean {
		return this.#initialized;
	}

	get loadingThread(): boolean {
		return this.#loadingThread;
	}

	get sendingMessage(): boolean {
		return this.isSendingMessage();
	}

	isSendingMessage(target?: ThreadTarget): boolean {
		return Boolean(this.#sendingTargets[this.#draftKeyFor(target)]);
	}

	#beginSending(targetKey: string): () => void {
		this.#sendingTargets = {
			...this.#sendingTargets,
			[targetKey]: (this.#sendingTargets[targetKey] ?? 0) + 1
		};
		let released = false;
		return () => {
			if (released) return;
			released = true;
			const cur = this.#sendingTargets[targetKey] ?? 0;
			const next = { ...this.#sendingTargets };
			if (cur <= 1) {
				delete next[targetKey];
			} else {
				next[targetKey] = cur - 1;
			}
			this.#sendingTargets = next;
		};
	}

	get refreshing(): boolean {
		return this.#refreshing;
	}

	get error(): string | null {
		return this.#error;
	}

	get workspaceUnavailable(): { slug: string; pendingBaseVersion: string | null } | null {
		return this.#workspaceUnavailable;
	}

	get restartingMachine(): boolean {
		return this.#restartingMachine;
	}

	get nowMs(): number {
		return this.#nowMs;
	}

	get composerFocusNonce(): number {
		return this.#composerFocusNonce;
	}

	get findFocusNonce(): number {
		return this.#findFocusNonce;
	}

	get needsYouCount(): number {
		const threadCount = this.#threads.filter((t) => !t.settled && t.bucket === 'needs_you').length;
		const approvalCount = this.#machines.reduce((acc, m) => acc + (m.pending_approvals || 0), 0);
		return Math.max(threadCount, approvalCount);
	}

	get activeCount(): number {
		return this.#threads.filter((t) => !t.settled && t.bucket === 'active').length;
	}

	get activePendingApprovals(): PendingApproval[] {
		const seen: Record<string, boolean> = {};
		const out: PendingApproval[] = [];
		const threadApprovals = Array.isArray(this.#activeThread?.pending_approvals)
			? this.#activeThread.pending_approvals
			: [];
		for (const a of threadApprovals) {
			if (a.status !== 'pending' || seen[a.id]) continue;
			seen[a.id] = true;
			out.push(a);
		}
		// Include machine-level control-plane approvals (e.g. repose-ask --grant)
		// for the active machine so the user can approve directly from the chat dock.
		const activeSlug = this.#activeMachineSlug;
		if (activeSlug) {
			const machineSources = [
				...(this.#governance?.machine === activeSlug ? (this.#governance.pending_approvals ?? []) : []),
				...this.#fleetPendingApprovals
			];
			for (const a of machineSources) {
				if (a.status !== 'pending' || a.thread_id || a.machine !== activeSlug || seen[a.id]) {
					continue;
				}
				seen[a.id] = true;
				out.push(a);
			}
		}
		return out;
	}

	getPendingApprovals(target?: ThreadTarget): PendingApproval[] {
		if (!target) return this.activePendingApprovals;
		const seen: Record<string, boolean> = {};
		const out: PendingApproval[] = [];
		const detail = this.getThreadDetail(target);
		const threadApprovals = Array.isArray(detail?.pending_approvals)
			? detail.pending_approvals
			: [];
		for (const a of threadApprovals) {
			if (a.status !== 'pending' || seen[a.id]) continue;
			seen[a.id] = true;
			out.push(a);
		}
		for (const a of this.#fleetPendingApprovals) {
			if (
				a.status !== 'pending' ||
				a.machine !== target.machine ||
				a.thread_id !== target.threadId ||
				seen[a.id]
			) {
				continue;
			}
			seen[a.id] = true;
			out.push(a);
		}
		return out;
	}

	get allPendingApprovals(): PendingApproval[] {
		const seen: Record<string, boolean> = {};
		const out: PendingApproval[] = [];
		const sources = [
			...(this.#governance?.pending_approvals ?? []),
			...(this.#activeThread?.pending_approvals ?? []),
			...(this.#splitThread?.pending_approvals ?? []),
			...this.#fleetPendingApprovals
		];
		for (const item of sources) {
			if (item.status !== 'pending' || item.parent_managed || seen[item.id]) continue;
			seen[item.id] = true;
			out.push(item);
		}
		return out;
	}

	get orphanApprovals(): PendingApproval[] {
		const needsThreadIds: Record<string, boolean> = {};
		for (const t of this.#threads) {
			if (!t.settled && t.bucket === 'needs_you') {
				needsThreadIds[t.id] = true;
			}
		}
		return this.allPendingApprovals.filter(
			(a) => !a.thread_id || !needsThreadIds[a.thread_id]
		);
	}

	get activeGrantsCount(): number {
		return (this.#governance?.connectors ?? []).filter((c) => c.status === 'live').length;
	}

	get brokenConnectorsCount(): number {
		return (this.#governance?.connectors ?? []).filter((c) => c.health === 'broken').length;
	}

	// ---------- Persisted Layout Accessors ----------

	get railOpen(): boolean {
		return this.#railOpen;
	}
	set railOpen(v: boolean) {
		this.#railOpen = v;
		writeStorage('railOpen', String(v));
	}

	get railWidthPx(): number {
		return this.#railWidthPx;
	}
	set railWidthPx(v: number) {
		const clamped = Math.round(Math.min(320, Math.max(232, v)));
		this.#railWidthPx = clamped;
		writeStorage('railWidthPx', String(clamped));
	}

	get railGroupMode(): RailGroupMode {
		return this.#railGroupMode;
	}
	set railGroupMode(v: RailGroupMode) {
		if (this.#railGroupMode === v) return;
		this.#railGroupMode = v;
		writeStorage('railGroupMode', v);
		this.#markWorkspaceStateDirty('structural');
	}

	isMachineCollapsed(slug: string): boolean {
		return Boolean(this.#collapsedMachines[slug]);
	}

	toggleMachineCollapsed(slug: string): void {
		const next = {
			...this.#collapsedMachines,
			[slug]: !this.#collapsedMachines[slug]
		};
		this.#collapsedMachines = next;
		writeStorage('collapsedMachines', JSON.stringify(next));
		this.#markWorkspaceStateDirty('structural');
	}

	setMachineCollapsed(slug: string, collapsed: boolean): void {
		if (Boolean(this.#collapsedMachines[slug]) === collapsed) return;
		const next = { ...this.#collapsedMachines, [slug]: collapsed };
		this.#collapsedMachines = next;
		writeStorage('collapsedMachines', JSON.stringify(next));
		this.#markWorkspaceStateDirty('structural');
	}

	get inspectorMode(): InspectorMode | null {
		return this.#inspectorMode;
	}
	set inspectorMode(v: InspectorMode | null) {
		const prev = this.#inspectorMode;
		this.#inspectorMode = v;
		if (v === null) {
			this.#inspectorFullWidth = false;
		}
		// Another surface in the dock hides the side thread and keeps it held (DECISIONS I-2759):
		// the keyboard goes back to the main pane, the thread stays one click away on the surface rail.
		if (prev === 'thread' && v !== 'thread') {
			this.#focusedPane = 'main';
			if (this.#findPane === 'split') {
				this.#findPane = 'main';
				this.#findInThreadOpen = false;
			}
		}
		// Never persist 'file' across reloads without an open file tab, nor a commit's diff or side thread.
		if (v !== 'file' && v !== 'commit' && v !== 'thread') {
			writeStorage('inspectorMode', v ?? 'none');
		}
	}

	get inspectorWidthPct(): number {
		return this.#inspectorWidthPct;
	}
	set inspectorWidthPct(v: number) {
		const clamped = Math.round(Math.min(60, Math.max(28, v)) * 10) / 10;
		this.#inspectorWidthPct = clamped;
		writeStorage('inspectorWidthPct', String(clamped));
	}

	get machineInspectorWidthPx(): number {
		return this.#machineInspectorWidthPx;
	}
	set machineInspectorWidthPx(v: number) {
		const clamped = Math.round(Math.min(460, Math.max(340, v)));
		this.#machineInspectorWidthPx = clamped;
		writeStorage('machineInspectorWidthPx', String(clamped));
	}

	get inspectorFullWidth(): boolean {
		return this.#inspectorFullWidth;
	}
	set inspectorFullWidth(v: boolean) {
		this.#inspectorFullWidth = v;
	}

	get machineInspectorTab(): MachineInspectorTab {
		return this.#machineInspectorTab;
	}
	set machineInspectorTab(v: MachineInspectorTab) {
		this.#machineInspectorTab = v;
	}

	get mobileTab(): MobileTab | 'diff' {
		return this.#mobileTab;
	}
	set mobileTab(v: MobileTab | 'diff') {
		this.#mobileTab = v;
		this.#mobileFileOpen = false;
		if (v === 'diff') {
			if (this.#inspectorMode !== 'diff') {
				this.inspectorMode = 'diff';
			}
			void this.refreshGit(this.#activeWorktreeOverride);
		} else if (v === 'preview') {
			if (this.#inspectorMode !== 'preview' && this.#inspectorMode !== 'browser') {
				const selfPort = isBrowser() && window.location.port ? Number(window.location.port) : 0;
				const hasPreviewPorts = filterPreviewablePorts(this.#ports, selfPort).length > 0;
				this.inspectorMode = hasPreviewPorts ? 'preview' : 'browser';
			}
			void this.refreshPorts({ fresh: true });
		} else if (v === 'project') {
			if (this.#inspectorMode !== 'machine') {
				const pending =
					this.#governance?.pending_approvals.filter((a) => a.status === 'pending' && !a.parent_managed).length ??
					this.activeMachine?.pending_approvals ??
					0;
				this.#machineInspectorTab = pending > 0 ? 'access' : 'overview';
				this.inspectorMode = 'machine';
			}
			void this.refreshGovernance();
		}
	}

	get openFileTabs(): OpenFileTab[] {
		return this.#openFileTabs;
	}

	get activeFileTabId(): string | null {
		return this.#activeFileTabId;
	}

	get activeFileTab(): OpenFileTab | undefined {
		if (!this.#activeFileTabId) return undefined;
		return this.#openFileTabs.find((t) => t.id === this.#activeFileTabId);
	}

	get mobileFileOpen(): boolean {
		return this.#mobileFileOpen;
	}

	get fsGitRefreshNonce(): number {
		return this.#fsGitRefreshNonce;
	}

	get relayData(): AgentRelayResponse | null {
		return this.#relayData;
	}

	#hasDegradedAgents(agents: AgentOption[]): boolean {
		return agents.some((a) => a.installed && Boolean(a.degraded));
	}

	#clearDegradedAgentsRetry(): void {
		if (this.#degradedAgentsRetryTimer !== null) {
			clearTimeout(this.#degradedAgentsRetryTimer);
			this.#degradedAgentsRetryTimer = null;
		}
		this.#degradedAgentsRetryMachine = null;
	}

	#scheduleDegradedAgentsRetry(machine: string): void {
		if (!isBrowser()) return;
		const attempts = this.#degradedAgentsRetryCountByMachine[machine] ?? 0;
		if (attempts >= 2) return;
		if (this.#degradedAgentsRetryTimer !== null && this.#degradedAgentsRetryMachine === machine) {
			return;
		}
		this.#clearDegradedAgentsRetry();
		this.#degradedAgentsRetryMachine = machine;
		const delayMs = attempts === 0 ? 6000 : 20_000;
		this.#degradedAgentsRetryCountByMachine[machine] = attempts + 1;
		this.#degradedAgentsRetryTimer = setTimeout(() => {
			this.#degradedAgentsRetryTimer = null;
			this.#degradedAgentsRetryMachine = null;
			if (this.#activeMachineSlug !== machine) return;
			void this.refreshAgents({ machine, force: true });
		}, delayMs);
	}

	async refreshAgents(opts?: { machine?: string; force?: boolean }): Promise<void> {
		const slug = opts?.machine || this.#activeMachineSlug;
		if (!slug) return;
		const m = this.#machines.find((item) => item.slug === slug);
		if (m && (m.state !== 'running' || Boolean(m.resting))) return;
		const existing =
			slug === this.#activeMachineSlug
				? this.#agents
				: (this.#resourceCache.get(slug)?.agents ?? []);
		const lastFetchedAt = this.#agentsFetchedAtByMachine[slug] ?? 0;
		const isDegraded = this.#hasDegradedAgents(existing);
		const isStale = Date.now() - lastFetchedAt >= 30_000;
		if (!opts?.force && existing.length > 0 && !isDegraded && !isStale) {
			return;
		}
		const inFlight = this.#agentsRefreshInFlight[slug];
		if (inFlight) {
			return inFlight;
		}
		const p = api
			.getAgents(slug)
			.then((res) => {
				this.#agentsFetchedAtByMachine[slug] = Date.now();
				this.#patchResourceCache(slug, { agents: res.agents });
				if (slug === this.#activeMachineSlug) {
					this.#agents = res.agents;
				}
				if (this.#hasDegradedAgents(res.agents)) {
					this.#scheduleDegradedAgentsRetry(slug);
				} else {
					delete this.#degradedAgentsRetryCountByMachine[slug];
					if (this.#degradedAgentsRetryMachine === slug) {
						this.#clearDegradedAgentsRetry();
					}
				}
			})
			.catch(() => {
				// Best-effort background refresh; keep existing agent catalog intact on transient failures.
			})
			.finally(() => {
				if (this.#agentsRefreshInFlight[slug] === p) {
					delete this.#agentsRefreshInFlight[slug];
				}
			});
		this.#agentsRefreshInFlight[slug] = p;
		return p;
	}

	async refreshRelay(opts?: { machine?: string }): Promise<void> {
		const slug = opts?.machine || this.#activeMachineSlug;
		if (!slug) return;
		const m = this.#machines.find((item) => item.slug === slug);
		if (m && (m.state !== 'running' || Boolean(m.resting))) return;
		const seq = ++this.#relayFetchSeq;
		try {
			const res = await api.getAgentRelay(slug);
			if (seq !== this.#relayFetchSeq || slug !== this.#activeMachineSlug) return;
			this.#relayData = res;
		} catch {
			// Best-effort peer metadata lookup; inline peer disclosures render cleanly without it.
		}
	}

	get activeWorktreePath(): string | undefined {
		return (
			this.#activeWorktreeOverride ||
			this.#activeThread?.worktree ||
			this.#gitState?.active_worktree ||
			undefined
		);
	}

	get draftNewThread(): boolean {
		return this.#draftNewThread;
	}
	set draftNewThread(v: boolean) {
		this.#draftNewThread = v;
		if (!v) {
			this.#draftTargetGroupId = null;
		}
	}

	get draftTargetGroupId(): string | null {
		return this.#draftTargetGroupId;
	}

	get sidebarOrgNonce(): number {
		return this.#sidebarOrgNonce;
	}

	readSidebarOrg(fallback?: SidebarOrgState): SidebarOrgState {
		try {
			if (typeof window !== 'undefined' && window.localStorage) {
				const raw = window.localStorage.getItem(SIDEBAR_ORG_STORAGE_KEY);
				if (raw === null) {
					return fallback ?? defaultSidebarOrgState();
				}
				const loaded = loadSidebarOrgState();
				const rev = readSidebarOrgWriterRev(raw);
				if (
					(rev === 0 && this.#sidebarOrgWriterRev > 0) ||
					(rev > 0 && rev < this.#sidebarOrgWriterRev)
				) {
					return mergeLegacySidebarOrgWrite(this.#lastTrustedSidebarOrg, loaded);
				}
				if (rev > this.#sidebarOrgWriterRev) {
					this.#sidebarOrgWriterRev = rev;
				}
				this.#lastTrustedSidebarOrg = loaded;
				return loaded;
			}
		} catch {
			// Fall back to in-memory state when localStorage is unavailable.
		}
		return fallback ?? this.#lastTrustedSidebarOrg;
	}

	commitSidebarOrg(
		next: SidebarOrgState,
		urgency: 'structural' | 'passive' | 'local_only' = 'structural'
	): void {
		saveSidebarOrgState(next, undefined, this.#sidebarOrgWriterRev);
		const rev = readSidebarOrgWriterRev();
		if (rev > 0) this.#sidebarOrgWriterRev = rev;
		this.#lastTrustedSidebarOrg = next;
		this.#sidebarOrgNonce += 1;
		if (urgency !== 'local_only') {
			this.#markWorkspaceStateDirty(urgency);
		}
	}

	#snapshotSyncedState(): SyncedWorkspaceState {
		return buildSyncedWorkspaceState({
			org: this.readSidebarOrg(),
			railGroupMode: this.#railGroupMode,
			collapsedMachines: this.#collapsedMachines,
			alwaysExpandThinking: this.#alwaysExpandThinking,
			chatFontSize: this.#chatFontSize,
			defaultModel: this.#persistedDefaultModels,
			goalUi: goalUiState.exportSynced(),
			shortcuts: shortcutPrefs.exportSynced()
		});
	}

	#applySyncedState(synced: SyncedWorkspaceState): void {
		this.#applyingSyncedState = true;
		try {
			const currentOrg = this.readSidebarOrg();
			const nextOrg = applySyncedStateToSidebarOrg(synced, currentOrg.workingSince);
			saveSidebarOrgState(nextOrg, undefined, this.#sidebarOrgWriterRev);
			const rev = readSidebarOrgWriterRev();
			if (rev > 0) this.#sidebarOrgWriterRev = rev;
			this.#lastTrustedSidebarOrg = nextOrg;
			this.#sidebarOrgNonce += 1;
			// The account's groups just arrived: a goal may now have its group, or still need one.
			queueMicrotask(() => this.#syncGoalGroups());

			if (this.#railGroupMode !== synced.rail_group_mode) {
				this.#railGroupMode = synced.rail_group_mode;
			}
			writeStorage('railGroupMode', synced.rail_group_mode);

			this.#collapsedMachines = { ...synced.collapsed_machines };
			writeStorage('collapsedMachines', JSON.stringify(this.#collapsedMachines));

			if (this.#alwaysExpandThinking !== synced.always_expand_thinking) {
				this.#alwaysExpandThinking = synced.always_expand_thinking;
			}
			writeStorage('expandThinking', String(synced.always_expand_thinking));

			if (this.#chatFontSize !== synced.chat_font_size) {
				this.#chatFontSize = synced.chat_font_size;
			}
			writeStorage('chatFontPx', String(synced.chat_font_size));

			const nextModels: PersistedDefaultModelStore = {
				...(synced.default_model.global ? { global: { ...synced.default_model.global } } : {}),
				byMachine: Object.fromEntries(
					Object.entries(synced.default_model.by_machine).map(([slug, entry]) => [
						slug,
						{ ...entry }
					])
				)
			};
			this.#persistedDefaultModels = nextModels;
			savePersistedDefaultModels(nextModels);
			if (this.#defaultModelUserSeq === 0) {
				const preferred =
					(this.#activeMachineSlug ? nextModels.byMachine[this.#activeMachineSlug] : undefined) ??
					nextModels.global;
				if (preferred) {
					this.#draftAgent = preferred.agent;
					this.#draftModel = preferred.model;
					this.#draftEffort = preferred.effort;
				}
			}

			if (goalUiState.applySynced(synced.goal_ui)) {
				const active = this.activeGoal;
				if (active) {
					const syncedView = goalUiState.getView(active.machine, active.lead_thread_id);
					if (syncedView !== undefined) {
						this.#goalLog = syncedView === 'log';
					}
				}
			}

			shortcutPrefs.applySynced(synced.shortcuts);
		} finally {
			this.#applyingSyncedState = false;
		}
	}

	#markWorkspaceStateDirty(urgency: 'structural' | 'passive'): void {
		if (!this.#isWorkspaceStateSyncEnabled()) return;
		this.#syncMeta = {
			...mergeWorkspaceSyncMeta(this.#syncMeta, loadWorkspaceSyncMeta()),
			dirty: true
		};
		saveWorkspaceSyncMeta(this.#syncMeta);

		const delayMs =
			urgency === 'structural'
				? WORKSPACE_STATE_PUSH_FAST_MS
				: WORKSPACE_STATE_PUSH_PASSIVE_MS;
		if (this.#workspaceStatePushTimer !== null) {
			if (delayMs >= this.#workspaceStatePushDelayMs) {
				return;
			}
			clearTimeout(this.#workspaceStatePushTimer);
			this.#workspaceStatePushTimer = null;
		}
		this.#workspaceStatePushDelayMs = delayMs;
		this.#workspaceStatePushTimer = setTimeout(() => {
			this.#workspaceStatePushTimer = null;
			this.#workspaceStatePushDelayMs = 0;
			void this.#flushWorkspaceStatePush();
		}, delayMs);
	}

	async syncWorkspaceState(opts?: { passive?: boolean; force?: boolean }): Promise<void> {
		if (!this.#isWorkspaceStateSyncEnabled()) return;
		if (this.#workspaceStatePullInFlight) {
			return this.#workspaceStatePullInFlight;
		}
		// Never race a GET against an in-flight PUT; the PUT already reconciles
		// against the server via 200 or 409.
		if (this.#workspaceStatePushInFlight) {
			if (!opts?.force) return;
			await this.#workspaceStatePushInFlight;
		}
		const now = Date.now();
		if (
			!opts?.force &&
			opts?.passive &&
			this.#lastWorkspaceStatePullAt > 0 &&
			now - this.#lastWorkspaceStatePullAt < WORKSPACE_STATE_POLL_MIN_MS
		) {
			return;
		}
		const run = (async () => {
			try {
				this.#syncMeta = mergeWorkspaceSyncMeta(this.#syncMeta, loadWorkspaceSyncMeta());
				const res = await api.getWorkspaceState<SyncedWorkspaceState>({
					ifNoneMatch: this.#syncMeta.etag,
					passive: opts?.passive
				});
				this.#lastWorkspaceStatePullAt = Date.now();
				if (!res) return;
				// If a push started while GET was in flight, let the push own reconciliation.
				if (this.#workspaceStatePushInFlight) {
					return;
				}
				this.#syncMeta = mergeWorkspaceSyncMeta(this.#syncMeta, loadWorkspaceSyncMeta());
				if (res.status === 'not_modified') {
					if (res.etag && res.etag !== this.#syncMeta.etag) {
						this.#syncMeta = { ...this.#syncMeta, etag: res.etag };
						saveWorkspaceSyncMeta(this.#syncMeta);
					}
					if (this.#syncMeta.dirty && this.#workspaceStatePushTimer === null) {
						await this.#flushWorkspaceStatePush();
					}
					return;
				}
				const local = this.#snapshotSyncedState();
				const reconciled = reconcileRemoteWorkspaceState(
					local,
					this.#syncMeta,
					res.envelope,
					res.etag
				);
				this.#syncMeta = reconciled.nextMeta;
				saveWorkspaceSyncMeta(this.#syncMeta);
				if (reconciled.changedLocal) {
					this.#applySyncedState(reconciled.state);
				}
				if (reconciled.needsPush) {
					await this.#flushWorkspaceStatePush();
				}
			} catch {
				// Best-effort sync; localStorage holds the user's state until connectivity recovers.
			}
		})();
		this.#workspaceStatePullInFlight = run;
		try {
			await run;
		} finally {
			if (this.#workspaceStatePullInFlight === run) {
				this.#workspaceStatePullInFlight = null;
			}
		}
	}

	async #flushWorkspaceStatePush(opts?: { keepalive?: boolean }): Promise<void> {
		if (this.#workspaceStatePushTimer !== null) {
			clearTimeout(this.#workspaceStatePushTimer);
			this.#workspaceStatePushTimer = null;
			this.#workspaceStatePushDelayMs = 0;
		}
		if (!this.#isWorkspaceStateSyncEnabled()) return;
		if (this.#workspaceStatePushInFlight) {
			this.#workspaceStatePushQueued = true;
			return this.#workspaceStatePushInFlight;
		}
		const run = (async () => {
			try {
				do {
					this.#workspaceStatePushQueued = false;
					this.#syncMeta = mergeWorkspaceSyncMeta(this.#syncMeta, loadWorkspaceSyncMeta());
					let candidate = this.#snapshotSyncedState();
					if (this.#syncMeta.revision === 0 && !hasNonDefaultWorkspaceState(candidate)) {
						if (this.#syncMeta.dirty) {
							this.#syncMeta = { ...this.#syncMeta, dirty: false };
							saveWorkspaceSyncMeta(this.#syncMeta);
						}
						return;
					}
					if (
						this.#syncMeta.baseState &&
						this.#syncMeta.revision > 0 &&
						syncedStatesEqual(candidate, this.#syncMeta.baseState)
					) {
						if (this.#syncMeta.dirty) {
							this.#syncMeta = { ...this.#syncMeta, dirty: false };
							saveWorkspaceSyncMeta(this.#syncMeta);
						}
						return;
					}

					let baseRevision = this.#syncMeta.revision;
					for (let attempt = 0; attempt < WORKSPACE_STATE_MAX_CONFLICT_RETRIES; attempt += 1) {
						const res = await api.putWorkspaceState(baseRevision, candidate, {
							keepalive: opts?.keepalive,
							passive: true
						});
						if (!res) return;
						if (res.status === 'ok') {
							const normalizedRemote = res.envelope.state
								? normalizeSyncedWorkspaceState(res.envelope.state)
								: candidate;
							const latestLocal = this.#snapshotSyncedState();
							const changedDuringFlight = !syncedStatesEqual(latestLocal, candidate);
							this.#syncMeta = {
								version: 1,
								userId: res.envelope.user_id || this.#syncMeta.userId,
								revision: res.envelope.revision,
								etag: res.etag ?? `"ws-rev-${res.envelope.revision}"`,
								syncedAt: res.envelope.updated_at ?? nowIsoString(),
								dirty: changedDuringFlight && !syncedStatesEqual(latestLocal, normalizedRemote),
								baseState: normalizedRemote
							};
							saveWorkspaceSyncMeta(this.#syncMeta);
							if (!changedDuringFlight && !syncedStatesEqual(candidate, normalizedRemote)) {
								this.#applySyncedState(normalizedRemote);
							}
							if (this.#syncMeta.dirty) {
								this.#workspaceStatePushQueued = true;
							}
							break;
						}
						// 409 Conflict: merge latest server state with our local changes and retry.
						const latestLocal = this.#snapshotSyncedState();
						const reconciled = reconcileRemoteWorkspaceState(
							latestLocal,
							{ ...this.#syncMeta, dirty: true },
							res.envelope,
							`"ws-rev-${res.envelope.revision}"`
						);
						this.#syncMeta = reconciled.nextMeta;
						saveWorkspaceSyncMeta(this.#syncMeta);
						if (reconciled.changedLocal) {
							this.#applySyncedState(reconciled.state);
						}
						if (!reconciled.needsPush) {
							break;
						}
						candidate = reconciled.state;
						baseRevision = reconciled.baseRevision;
					}
				} while (this.#workspaceStatePushQueued && !opts?.keepalive);
			} catch {
				// Keep dirty=true in syncMeta so the next visibility/online/poll retries cleanly.
			}
		})();
		this.#workspaceStatePushInFlight = run;
		try {
			await run;
		} finally {
			if (this.#workspaceStatePushInFlight === run) {
				this.#workspaceStatePushInFlight = null;
			}
		}
	}

	#handleCrossTabStorage(ev: StorageEvent): void {
		if (!ev.key) return;
		if (ev.key === SIDEBAR_ORG_STORAGE_KEY) {
			if (ev.newValue === null) {
				this.#sidebarOrgWriterRev = 0;
				this.#lastTrustedSidebarOrg = defaultSidebarOrgState();
				this.#sidebarOrgNonce += 1;
				return;
			}
			const incomingRev = readSidebarOrgWriterRev(ev.newValue);
			if (
				(incomingRev === 0 && this.#sidebarOrgWriterRev > 0) ||
				(incomingRev > 0 && incomingRev < this.#sidebarOrgWriterRev)
			) {
				// A legacy/older browser window overwrote SIDEBAR_ORG_STORAGE_KEY
				// without a newer writer revision. Keep our trusted structural state
				// (groups, sort/shelf modes) and merge only monotonic timestamps.
				const repaired = mergeLegacySidebarOrgWrite(
					this.#lastTrustedSidebarOrg,
					loadSidebarOrgState()
				);
				saveSidebarOrgState(repaired, undefined, this.#sidebarOrgWriterRev);
				const nextRev = readSidebarOrgWriterRev();
				if (nextRev > 0) this.#sidebarOrgWriterRev = nextRev;
				this.#lastTrustedSidebarOrg = repaired;
				this.#sidebarOrgNonce += 1;
				return;
			}
			if (incomingRev > this.#sidebarOrgWriterRev) {
				this.#sidebarOrgWriterRev = incomingRev;
			}
			this.#lastTrustedSidebarOrg = loadSidebarOrgState();
			this.#sidebarOrgNonce += 1;
			return;
		}
		if (ev.key === WORKSPACE_SYNC_META_KEY) {
			const stored = loadWorkspaceSyncMeta();
			this.#syncMeta = mergeWorkspaceSyncMeta(this.#syncMeta, stored);
			if (!this.#syncMeta.dirty && this.#workspaceStatePushTimer !== null) {
				clearTimeout(this.#workspaceStatePushTimer);
				this.#workspaceStatePushTimer = null;
				this.#workspaceStatePushDelayMs = 0;
			}
			return;
		}
		if (!ev.key.startsWith(STORAGE_PREFIX)) return;
		const subKey = ev.key.slice(STORAGE_PREFIX.length);
		switch (subKey) {
			case 'railGroupMode':
				this.#railGroupMode = readString(
					'railGroupMode',
					['machine', 'groups', 'recent'] as const,
					'machine'
				);
				break;
			case 'collapsedMachines':
				this.#collapsedMachines = readBoolMap('collapsedMachines');
				break;
			case 'expandThinking':
				this.#alwaysExpandThinking = readBool('expandThinking', false);
				break;
			case 'chatFontPx':
				this.#chatFontSize = readNum('chatFontPx', 14, 12, 22);
				break;
			case DEFAULT_MODEL_STORAGE_KEY:
				this.#persistedDefaultModels = loadPersistedDefaultModels();
				break;
		}
	}

	get previewTarget(): PreviewTarget {
		return this.#previewTarget;
	}
	set previewTarget(v: PreviewTarget) {
		this.#previewTarget = v;
	}

	get previewPortUserPicked(): boolean {
		return this.#previewPortUserPicked;
	}

	get selectedDiffPath(): string | null {
		return this.#selectedDiffPath;
	}
	set selectedDiffPath(v: string | null) {
		this.#selectedDiffPath = v;
	}

	get activeTerminalId(): string | null {
		return this.#activeTerminalId;
	}
	set activeTerminalId(v: string | null) {
		this.#activeTerminalId = v;
	}

	get paletteOpen(): boolean {
		return this.#paletteOpen;
	}
	set paletteOpen(v: boolean) {
		this.#paletteOpen = v;
	}

	get projectSwitcherOpen(): boolean {
		return this.#projectSwitcherOpen;
	}
	set projectSwitcherOpen(v: boolean) {
		this.#projectSwitcherOpen = v;
	}

	get newMachineModalOpen(): boolean {
		return this.#newMachineModalOpen;
	}
	set newMachineModalOpen(v: boolean) {
		this.#newMachineModalOpen = v;
	}

	get findInThreadOpen(): boolean {
		return this.#findInThreadOpen;
	}
	set findInThreadOpen(v: boolean) {
		this.#findInThreadOpen = v;
		if (v) {
			this.#findFocusNonce += 1;
		} else {
			this.#findJumpTarget = null;
		}
	}

	get findMode(): FindMode {
		return this.#findMode;
	}
	set findMode(v: FindMode) {
		this.#findMode = v;
	}

	get findStepRequest(): { direction: 1 | -1; nonce: number } {
		return this.#findStepRequest;
	}

	get findJumpTarget(): FindJumpTarget | null {
		return this.#findJumpTarget;
	}

	openFindInThread(opts?: { mode?: FindMode; query?: string }): void {
		this.#findMode = opts?.mode ?? 'thread';
		this.#findPane =
			this.#findMode === 'thread' && this.#inspectorMode === 'thread' && this.#sideThread
				? this.#focusedPane
				: 'main';
		if (opts?.query !== undefined) {
			this.#findJumpTarget = {
				query: opts.query,
				nonce: ++this.#findJumpSeq
			};
		}
		this.#findInThreadOpen = true;
		this.#findFocusNonce += 1;
	}

	openGlobalSearch(query?: string): void {
		this.#findMode = 'all';
		this.#findPane = 'main';
		if (query !== undefined) {
			this.#findJumpTarget = {
				query,
				nonce: ++this.#findJumpSeq
			};
		}
		this.#findInThreadOpen = true;
		this.#findFocusNonce += 1;
	}

	stepFindInThread(direction: 1 | -1): void {
		if (!this.#findInThreadOpen) return;
		this.#findStepRequest = {
			direction,
			nonce: this.#findStepRequest.nonce + 1
		};
	}

	async jumpToThreadSearchMatch(
		machine: string,
		threadId: string,
		target: Omit<FindJumpTarget, 'nonce'>
	): Promise<void> {
		this.#findMode = 'thread';
		this.#findJumpTarget = {
			...target,
			nonce: ++this.#findJumpSeq
		};
		this.#findInThreadOpen = true;
		this.#findFocusNonce += 1;
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
		}
		await this.selectThread(machine, threadId, { preserveSurface: true });
	}

	clearFindJumpTarget(): void {
		this.#findJumpTarget = null;
	}

	#activeDraftKey(): string {
		return `${this.#activeMachineSlug}::${this.#draftNewThread ? '__draft__' : (this.#activeThreadId ?? '__none__')}`;
	}

	#draftKeyFor(target?: ThreadTarget): string {
		if (!target) return this.#activeDraftKey();
		return `${target.machine}::${target.threadId}`;
	}

	#flushDraftPersist(): void {
		if (!isBrowser()) return;
		if (this.#draftPersistTimer !== null) {
			clearTimeout(this.#draftPersistTimer);
			this.#draftPersistTimer = null;
		}
		try {
			const now = Date.now();
			const keys = Object.keys({
				...this.#draftsByKey,
				...this.#attachmentsByKey
			});
			const entries: [string, PersistedDraftEntry][] = [];
			for (const k of keys) {
				const text = this.#draftsByKey[k] ?? '';
				const updatedAt = this.#draftTimestamps[k] ?? now;
				if (now - updatedAt > DRAFT_TTL_MS) continue;
				const readyAtts =
					now - updatedAt > DRAFT_ATTACHMENT_TTL_MS
						? []
						: (this.#attachmentsByKey[k] ?? [])
								.filter((a) => a.upload_state === 'ready')
								.map(sanitizePersistableAttachment);
				if (!text.trim() && readyAtts.length === 0) continue;
				entries.push([k, { text, attachments: readyAtts, updatedAt }]);
			}
			entries.sort((a, b) => b[1].updatedAt - a[1].updatedAt);
			const out: Record<string, PersistedDraftEntry> = {};
			for (const [k, entry] of entries.slice(0, MAX_DRAFTS)) {
				out[k] = entry;
			}
			localStorage.setItem(DRAFTS_STORAGE_KEY, JSON.stringify(out));
		} catch {
			// Ignore quota or privacy mode errors.
		}
	}

	#scheduleDraftPersist(): void {
		if (!isBrowser()) return;
		if (this.#draftPersistTimer !== null) {
			clearTimeout(this.#draftPersistTimer);
		}
		this.#draftPersistTimer = setTimeout(() => {
			this.#draftPersistTimer = null;
			this.#flushDraftPersist();
		}, 300);
	}

	#clearDraftKey(
		key: string,
		opts?: { revokeObjectUrls?: boolean; flush?: boolean }
	): void {
		const revokeObjectUrls = opts?.revokeObjectUrls ?? true;
		const flush = opts?.flush ?? true;
		let changed = false;
		if (key in this.#draftsByKey) {
			const next = { ...this.#draftsByKey };
			delete next[key];
			this.#draftsByKey = next;
			changed = true;
		}
		if (key in this.#attachmentsByKey) {
			if (revokeObjectUrls) {
				revokeAttachmentObjectUrls(this.#attachmentsByKey[key]);
			}
			const next = { ...this.#attachmentsByKey };
			delete next[key];
			this.#attachmentsByKey = next;
			changed = true;
		}
		delete this.#draftTimestamps[key];
		if (changed) {
			if (flush) {
				this.#flushDraftPersist();
			} else {
				this.#scheduleDraftPersist();
			}
		}
	}

	#migrateDraftKey(fromKey: string, toKey: string): void {
		if (!fromKey || !toKey || fromKey === toKey) return;
		let changed = false;
		if (fromKey in this.#draftsByKey) {
			const val = this.#draftsByKey[fromKey];
			const next = { ...this.#draftsByKey };
			delete next[fromKey];
			if (val && !next[toKey]) {
				next[toKey] = val;
			}
			this.#draftsByKey = next;
			changed = true;
		}
		if (fromKey in this.#attachmentsByKey) {
			const atts = this.#attachmentsByKey[fromKey];
			const next = { ...this.#attachmentsByKey };
			delete next[fromKey];
			if (atts && atts.length > 0) {
				const existing = next[toKey] ?? [];
				next[toKey] = existing.length > 0 ? [...existing, ...atts] : atts;
			}
			this.#attachmentsByKey = next;
			changed = true;
		}
		if (fromKey in this.#freshSessionArmedByKey) {
			const armed = this.#freshSessionArmedByKey[fromKey];
			const next = { ...this.#freshSessionArmedByKey };
			delete next[fromKey];
			if (armed) {
				next[toKey] = true;
			}
			this.#freshSessionArmedByKey = next;
		}
		if (fromKey in this.#draftTimestamps) {
			this.#draftTimestamps[toKey] = this.#draftTimestamps[fromKey];
			delete this.#draftTimestamps[fromKey];
		}
		if (changed) {
			this.#scheduleDraftPersist();
		}
	}

	getComposerDraft(target?: ThreadTarget): string {
		return this.#draftsByKey[this.#draftKeyFor(target)] ?? '';
	}

	setComposerDraft(value: string, target?: ThreadTarget): void {
		const key = this.#draftKeyFor(target);
		const hasAtts = (this.#attachmentsByKey[key]?.length ?? 0) > 0;
		if (!value && !hasAtts) {
			this.#clearDraftKey(key);
			return;
		}
		const next: Record<string, string> = { ...this.#draftsByKey };
		if (value) {
			next[key] = value;
		} else {
			delete next[key];
		}
		this.#draftTimestamps[key] = Date.now();
		const keys = Object.keys(next);
		if (keys.length > MAX_DRAFTS) {
			const oldest = keys.sort(
				(a, b) => (this.#draftTimestamps[a] ?? 0) - (this.#draftTimestamps[b] ?? 0)
			)[0];
			if (oldest && oldest !== key) {
				delete next[oldest];
				delete this.#draftTimestamps[oldest];
			}
		}
		this.#draftsByKey = next;
		this.#scheduleDraftPersist();
	}

	get composerDraft(): string {
		return this.getComposerDraft();
	}
	set composerDraft(v: string) {
		this.setComposerDraft(v);
	}

	getComposerAttachments(target?: ThreadTarget): ComposerAttachment[] {
		return this.#attachmentsByKey[this.#draftKeyFor(target)] ?? [];
	}

	get composerAttachments(): ComposerAttachment[] {
		return this.getComposerAttachments();
	}

	addComposerAttachment(att: ComposerAttachment, target?: ThreadTarget): void {
		const key = this.#draftKeyFor(target);
		const existing = this.#attachmentsByKey[key] ?? [];
		this.#attachmentsByKey = {
			...this.#attachmentsByKey,
			[key]: [...existing, att]
		};
		this.#draftTimestamps[key] = Date.now();
		this.#scheduleDraftPersist();
		if (isUnhydratedImageAttachment(att)) {
			this.#scheduleComposerAttachmentHydration(key);
		}
	}

	updateComposerAttachment(
		localId: string,
		patch: Partial<ComposerAttachment>,
		target?: ThreadTarget
	): void {
		const applyInKey = (key: string, list: ComposerAttachment[]): boolean => {
			const idx = list.findIndex((a) => a.local_id === localId);
			if (idx < 0) return false;
			const prevObjUrl = list[idx].object_url;
			if ('object_url' in patch && prevObjUrl && prevObjUrl !== patch.object_url) {
				try {
					URL.revokeObjectURL(prevObjUrl);
				} catch {
					// Ignore revoke errors.
				}
			}
			const nextList = [...list];
			nextList[idx] = { ...nextList[idx], ...patch };
			this.#attachmentsByKey = { ...this.#attachmentsByKey, [key]: nextList };
			this.#draftTimestamps[key] = Date.now();
			this.#scheduleDraftPersist();
			return true;
		};
		if (target) {
			const key = this.#draftKeyFor(target);
			const list = this.#attachmentsByKey[key];
			if (list) applyInKey(key, list);
			return;
		}
		for (const [key, list] of Object.entries(this.#attachmentsByKey)) {
			if (applyInKey(key, list)) return;
		}
	}

	removeComposerAttachment(localId: string, target?: ThreadTarget): void {
		const removeInKey = (key: string, list: ComposerAttachment[]): boolean => {
			const found = list.find((a) => a.local_id === localId);
			if (!found) return false;
			if (found.object_url) {
				try {
					URL.revokeObjectURL(found.object_url);
				} catch {
					// Ignore revoke errors.
				}
			}
			const remaining = list.filter((a) => a.local_id !== localId);
			if (remaining.length === 0) {
				const next = { ...this.#attachmentsByKey };
				delete next[key];
				this.#attachmentsByKey = next;
			} else {
				this.#attachmentsByKey = { ...this.#attachmentsByKey, [key]: remaining };
			}
			this.#draftTimestamps[key] = Date.now();
			this.#scheduleDraftPersist();
			return true;
		};
		if (target) {
			const key = this.#draftKeyFor(target);
			const list = this.#attachmentsByKey[key];
			if (list) removeInKey(key, list);
			return;
		}
		for (const [key, list] of Object.entries(this.#attachmentsByKey)) {
			if (removeInKey(key, list)) return;
		}
	}

	clearComposerAttachments(keyOrTarget?: string | ThreadTarget): void {
		const targetKey =
			typeof keyOrTarget === 'string'
				? keyOrTarget
				: this.#draftKeyFor(keyOrTarget);
		const prev = this.#attachmentsByKey[targetKey];
		if (!prev) return;
		for (const att of prev) {
			if (att.object_url) {
				try {
					URL.revokeObjectURL(att.object_url);
				} catch {
					// Ignore revoke errors.
				}
			}
		}
		const next = { ...this.#attachmentsByKey };
		delete next[targetKey];
		this.#attachmentsByKey = next;
		this.#scheduleDraftPersist();
	}

	attachToComposer(att: AttachmentRef, contextSnippet?: string, target?: ThreadTarget): void {
		this.addComposerAttachment(toComposerAttachment(att, 'capture'), target);
		if (contextSnippet && this.getComposerDraft(target).trim() === '') {
			this.setComposerDraft(contextSnippet, target);
		}
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
		}
		this.#composerFocusNonce += 1;
		this.#scheduleComposerAttachmentHydration(this.#draftKeyFor(target));
	}

	get modelPickerNonce(): number {
		return this.#modelPickerNonce;
	}

	/** Opens the composer's agent and model picker, from anywhere on the page. */
	openModelPicker(): void {
		this.#modelPickerNonce += 1;
	}

	focusComposer(): void {
		this.#composerFocusNonce += 1;
		this.#scheduleComposerAttachmentHydration();
	}

	// ---------- Lifecycle & Initialization ----------

	/**
	 * Queues a save of a machine's thread index. `listed` says the cache was
	 * just replaced by the machine's own list; without it the machine must have
	 * answered a list this session, since the cache may otherwise hold rows
	 * from the index or from days ago.
	 */
	#noteLiveThreadIndex(slug: string, listed = false): void {
		if (!this.#usesCloudMachineSemantics()) return;
		if (!isMachineReachable(this.#machines.find((m) => m.slug === slug))) return;
		if (!listed && !this.#queriedMachines.includes(slug)) return;
		this.#threadIndexPusher.note(slug, workspaceThreadCache.getMachineSummaries(slug));
	}

	/**
	 * Reads the account's thread index and lists the threads of each resting
	 * machine this device holds nothing newer for, so a new device does not
	 * draw a frozen machine, or a group of its threads, as empty.
	 */
	async #pullThreadIndex(force = false): Promise<void> {
		if (!this.#usesCloudMachineSemantics()) return;
		if (this.#threadIndexPull) return this.#threadIndexPull;
		if (!force && Date.now() - this.#threadIndexPulledAt < THREAD_INDEX_PULL_MIN_MS) return;
		const run = (async () => {
			try {
				const projects = await api.listWorkspaceThreadIndex();
				this.#threadIndexPulledAt = Date.now();
				if (projects) this.#applyThreadIndexes(parseThreadIndexes(projects));
			} catch {
				// The sidebar keeps what this device already holds.
			}
		})();
		this.#threadIndexPull = run;
		try {
			await run;
		} finally {
			if (this.#threadIndexPull === run) this.#threadIndexPull = null;
		}
	}

	#applyThreadIndexes(indexes: readonly MachineThreadIndex[]): void {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral changed set
		const changed = new Set<string>();
		for (const index of indexes) {
			const machine = this.#machines.find((m) => m.slug === index.slug);
			if (!machine) continue;
			this.#threadIndexPusher.prime(index.slug, index.threads);
			// A running, awake machine lists its own threads. Paused, frozen, and
			// stopped machines seed workspaceThreadCache so titles stay searchable
			// on every device (DECISIONS I-2609, I-2765); only resting machines
			// project into the active sidebar list.
			const isResting = machine.state === 'running' && Boolean(machine.resting);
			const isStopped = machine.state === 'stopped';
			if (!isResting && !isStopped) continue;
			const localAt = workspaceThreadCache.getMachineUpdatedAt(index.slug);
			if (localAt !== undefined && localAt >= index.updatedAtMs) continue;
			workspaceThreadCache.seedMachineSummaries(
				index.slug,
				mergeIndexIntoSummaries(
					index.slug,
					workspaceThreadCache.getMachineSummaries(index.slug),
					index.threads
				),
				index.updatedAtMs
			);
			if (isResting) {
				changed.add(index.slug);
			}
		}
		if (changed.size === 0) return;
		const next = this.#threads.filter((t) => !changed.has(t.machine));
		for (const slug of changed) {
			const seeded = workspaceThreadCache.getMachineSummaries(slug, { resting: true });
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
			const seededIds = new Set(seeded.map((t) => t.id));
			next.push(...seeded);
			// A thread being started or opened on a machine mid-wake is not in any index yet.
			for (const t of this.#threads) {
				if (t.machine !== slug || seededIds.has(t.id)) continue;
				if (t.id.startsWith('opt-thr-') || t.id === this.#activeThreadId) next.push(t);
			}
		}
		this.#threads = sortThreads(next, this.#activeThreadId);
	}

	#mergeThreadsWithCache(
		liveThreads: readonly ThreadSummary[],
		queriedMachines?: readonly string[]
	): { threads: ThreadSummary[]; queried: string[] } {
		if (!this.#usesCloudMachineSemantics()) {
			const queried =
				queriedMachines !== undefined
					? [...queriedMachines]
					: this.#machines.filter((m) => isMachineReachable(m)).map((m) => m.slug);
			const next = [...liveThreads];
			for (const prev of this.#threads) {
				if (prev.id.startsWith('opt-thr-') && !next.some((t) => t.id === prev.id)) {
					next.push(prev);
				}
			}
			return {
				threads: sortThreads(next, this.#activeThreadId),
				queried
			};
		}
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral merge bucket
		const liveByMachine = new Map<string, ThreadSummary[]>();
		for (const t of liveThreads) {
			const bucket = liveByMachine.get(t.machine);
			if (bucket) bucket.push(t);
			else liveByMachine.set(t.machine, [t]);
		}
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
		const queriedSet = new Set<string>(queriedMachines ?? []);
		for (const [slug, list] of liveByMachine.entries()) {
			queriedSet.add(slug);
			workspaceThreadCache.replaceMachineSummaries(slug, list);
		}
		for (const slug of queriedSet) {
			if (!liveByMachine.has(slug)) {
				workspaceThreadCache.replaceMachineSummaries(slug, []);
			}
			this.#noteLiveThreadIndex(slug, true);
		}

		const merged: ThreadSummary[] = [...liveThreads];
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral dedupe set
		const seen = new Set(liveThreads.map((t) => `${t.machine}::${t.id}`));
		for (const prev of this.#threads) {
			if (!prev.id.startsWith('opt-thr-')) continue;
			const k = `${prev.machine}::${prev.id}`;
			if (!seen.has(k)) {
				seen.add(k);
				merged.push(prev);
			}
		}
		for (const m of this.#machines) {
			if (queriedSet.has(m.slug)) continue;
			const isResting = m.state === 'running' && Boolean(m.resting);
			const isStopped = m.state === 'stopped' || m.state === 'destroyed';
			if (isStopped) continue;
			const cached = workspaceThreadCache.getMachineSummaries(m.slug, { resting: isResting });
			for (const t of cached) {
				const k = `${t.machine}::${t.id}`;
				if (!seen.has(k)) {
					seen.add(k);
					merged.push(t);
				}
			}
		}
		return {
			threads: sortThreads(merged, this.#activeThreadId),
			queried: Array.from(queriedSet)
		};
	}

	#applyMergedThreads(
		keysBeforeList: ReadonlySet<string>,
		liveThreads: readonly ThreadSummary[],
		queriedMachines?: readonly string[]
	): void {
		this.#lastThreadsListAt = Date.now();
		const merged = this.#mergeThreadsWithCache(liveThreads, queriedMachines);
		// A subscribed thread that stopped while the event stream was down still chimes.
		for (const prev of this.#threads) {
			if (!prev.subscribed || prev.status !== 'working') continue;
			this.#chimeIfStopped(
				prev,
				merged.threads.find((t) => t.id === prev.id && t.machine === prev.machine)
			);
		}
		this.#threads = merged.threads;
		this.#noteGoneThreads(keysBeforeList, liveThreads, merged.queried);
		this.#replaceQueriedMachines(merged.queried);
		// A hosted stream carries one machine's events: the others' goals are read again with their threads.
		this.#loadGoals();
		this.#syncGoalGroups();
		if (this.#activeMachineSlug && merged.queried.includes(this.#activeMachineSlug)) {
			const activeList = liveThreads.filter((t) => t.machine === this.#activeMachineSlug);
			this.#scheduleActiveMachineWarmCache(this.#activeMachineSlug, activeList);
		}
		this.#syncFleetPollTimer();
	}

	/**
	 * Fetches the threads a person is likely to open next, by their light view:
	 * a few kilobytes each, and nothing for one this browser has already.
	 */
	async #prefetchRecent(slug: string, summaries: readonly ThreadSummary[], signal: AbortSignal): Promise<void> {
		const saveData = (navigator as { connection?: { saveData?: boolean } }).connection?.saveData;
		if (saveData) return;
		const candidates = summaries
			.filter((t) => t.id && !t.id.startsWith('opt-thr-') && !t.settled)
			.sort(
				(a, b) =>
					Number(Boolean(b.pinned)) - Number(Boolean(a.pinned)) ||
					(Date.parse(b.updated_at) || 0) - (Date.parse(a.updated_at) || 0)
			)
			.slice(0, PREFETCH_THREADS);
		const have = await workspaceThreadCache.getOpenUpdatedAtMap(slug);
		const wanted = candidates.filter((t) => (have.get(t.id) ?? -1) < (Date.parse(t.updated_at) || 0));
		const next = async (): Promise<void> => {
			for (let t = wanted.shift(); t; t = wanted.shift()) {
				if (signal.aborted || this.#activeMachineSlug !== slug) return;
				if (!isMachineReachable(this.#machines.find((m) => m.slug === slug))) return;
				// A thread that a person opens has the line to itself.
				while (this.#opening) await this.#opening.catch(() => {});
				if (this.getThreadDetail({ machine: slug, threadId: t.id })) continue;
				const res = await this.#openThread(slug, t.id, undefined, true);
				if (!this.getThreadDetail({ machine: slug, threadId: t.id })) {
					workspaceThreadCache.setDetail(res.thread);
				}
			}
		};
		// Stop at the first failure: a machine that stops is not asked again.
		await Promise.all([next(), next()]).catch(() => {});
	}

	#cancelWarmCache(): void {
		if (this.#warmCacheTimer !== null) {
			clearTimeout(this.#warmCacheTimer);
			this.#warmCacheTimer = null;
		}
		if (this.#warmCacheAbort) {
			this.#warmCacheAbort.abort();
			this.#warmCacheAbort = null;
		}
		this.#warmCacheMachine = '';
	}

	/**
	 * Lazily backfills recently updated threads for the currently open awake
	 * machine into IndexedDB (1 request at a time, capped at 15 newest threads)
	 * so full-text search covers unvisited threads after the machine pauses,
	 * freezes, or stops (DECISIONS I-2765). Never touches idle or resting machines.
	 */
	#scheduleActiveMachineWarmCache(slug: string, summaries: readonly ThreadSummary[]): void {
		if (!isBrowser() || !slug || summaries.length === 0) return;
		if (!this.#usesCloudMachineSemantics()) return;
		const machineObj = this.#machines.find((m) => m.slug === slug);
		if (!isMachineReachable(machineObj)) return;

		if (this.#warmCacheMachine && this.#warmCacheMachine !== slug) {
			this.#cancelWarmCache();
		}
		if (this.#warmCacheAbort || this.#warmCacheTimer !== null) return;

		// Pick up to 15 newest non-optimistic, non-working threads.
		const candidates = summaries
			.filter((t) => t.id && !t.id.startsWith('opt-thr-') && t.status !== 'working')
			.sort((a, b) => (Date.parse(b.updated_at) || 0) - (Date.parse(a.updated_at) || 0))
			.slice(0, 15);
		if (candidates.length === 0) return;

		this.#warmCacheMachine = slug;
		// Let the first paint and the thread on screen finish before background caching.
		this.#warmCacheTimer = setTimeout(() => {
			this.#warmCacheTimer = null;
			const controller = new AbortController();
			this.#warmCacheAbort = controller;
			void (async () => {
				try {
					await this.#prefetchRecent(slug, summaries, controller.signal);
					// The whole text is for search on a machine that rests. It is far larger than
					// what opening needs, so it waits until opening is long over.
					await new Promise<void>((resolve) => {
						const wait = setTimeout(resolve, 8000);
						controller.signal.addEventListener(
							'abort',
							() => {
								clearTimeout(wait);
								resolve();
							},
							{ once: true }
						);
					});
					if (controller.signal.aborted) return;
					const indexed = await workspaceThreadCache.getIndexedUpdatedAtMap(slug);
					const hostArchiveIdx = await workspaceHost.transport?.api
						?.getArchiveIndex?.(slug, controller.signal)
						.catch(() => null);
					if (hostArchiveIdx) {
						for (const [tid, ts] of Object.entries(hostArchiveIdx)) {
							const prev = indexed.get(tid) ?? 0;
							if (ts > prev) indexed.set(tid, ts);
						}
					}
					for (const t of candidates) {
						if (controller.signal.aborted || this.#activeMachineSlug !== slug) break;
						const curMachine = this.#machines.find((m) => m.slug === slug);
						if (!isMachineReachable(curMachine)) break;
						const wantedMs = Date.parse(t.updated_at) || 0;
						const cachedMs = indexed.get(t.id);
						if (cachedMs !== undefined && cachedMs >= wantedMs) continue;
						try {
							await this.#saveForSearch(slug, t.id, controller.signal);
							if (controller.signal.aborted) break;
						} catch {
							if (controller.signal.aborted) break;
							// Stop on first guest/network failure so a flaky or stopping machine is not hammered.
							break;
						}
						await new Promise<void>((resolve) => {
							const pause = setTimeout(resolve, 250);
							controller.signal.addEventListener(
								'abort',
								() => {
									clearTimeout(pause);
									resolve();
								},
								{ once: true }
							);
						});
					}
				} finally {
					if (this.#warmCacheAbort === controller) {
						this.#warmCacheAbort = null;
						this.#warmCacheMachine = '';
					}
				}
			})();
		}, 400);
	}

	isAttachmentHydrating(machine: string, threadId: string, att: AttachmentRef): boolean {
		if (!machine || !threadId) return false;
		return Boolean(this.#hydratingAttachments[attachmentHydrationKey(machine, threadId, att)]);
	}

	#setActiveThreadDetail(detail: ThreadDetail, fromCache = false): void {
		const resolved = preserveHydratedThreadDetail(detail);
		this.#activeThread = resolved;
		this.#activeThreadFromCache = fromCache;
		if (!fromCache) {
			workspaceThreadCache.setDetail(resolved);
			this.#scheduleSaveForSearch(resolved);
		}
		this.#scheduleThreadAttachmentHydration(resolved);
	}

	#setSplitThreadDetail(detail: ThreadDetail, fromCache = false): void {
		const resolved = preserveHydratedThreadDetail(detail);
		this.#splitThread = resolved;
		if (!fromCache) {
			workspaceThreadCache.setDetail(resolved);
		}
		this.#scheduleThreadAttachmentHydration(resolved);
	}

	#applyOptimisticThreadDetail(detail: ThreadDetail): void {
		if (
			!this.#draftNewThread &&
			this.#activeThread &&
			this.#activeThread.id === detail.id &&
			this.#activeThread.machine === detail.machine
		) {
			this.#activeThread = detail;
		}
		if (
			this.#splitThread &&
			this.#splitThread.id === detail.id &&
			this.#splitThread.machine === detail.machine
		) {
			this.#splitThread = detail;
		}
		workspaceThreadCache.setDetail(detail, { persistPreview: false });
	}

	#commitThreadDetail(detail: ThreadDetail): void {
		let matched = false;
		if (
			!this.#draftNewThread &&
			this.#activeThreadId === detail.id &&
			(!this.#activeMachineSlug || this.#activeMachineSlug === detail.machine)
		) {
			this.#setActiveThreadDetail(detail, false);
			matched = true;
		}
		if (
			this.#matchesSideThread(detail.machine, detail.id) ||
			this.#isSplitTarget(detail.machine, detail.id)
		) {
			this.#setSplitThreadDetail(detail, false);
			matched = true;
		}
		if (!matched) {
			workspaceThreadCache.setDetail(detail);
		}
		this.#upsertThreadSummary(extractSummary(detail));
	}

	#clearSettledAttachmentsForThread(machine: string, threadId: string): void {
		const prefix = `${machine}\0${threadId}\0`;
		for (const key of this.#settledUnhydratedAttachmentKeys) {
			if (key.startsWith(prefix)) {
				this.#settledUnhydratedAttachmentKeys.delete(key);
			}
		}
		for (const key of this.#transientAttachmentRetryAfter.keys()) {
			if (key.startsWith(prefix)) {
				this.#transientAttachmentRetryAfter.delete(key);
			}
		}
	}

	#markAttachmentHydrationSettled(key: string): void {
		if (this.#settledUnhydratedAttachmentKeys.size >= 500) {
			const oldest = this.#settledUnhydratedAttachmentKeys.values().next().value;
			if (oldest) this.#settledUnhydratedAttachmentKeys.delete(oldest);
		}
		this.#settledUnhydratedAttachmentKeys.add(key);
		this.#transientAttachmentRetryAfter.delete(key);
	}

	#markAttachmentTransientBackoff(key: string): void {
		if (this.#transientAttachmentRetryAfter.size >= 500) {
			const oldest = this.#transientAttachmentRetryAfter.keys().next().value;
			if (oldest) this.#transientAttachmentRetryAfter.delete(oldest);
		}
		this.#transientAttachmentRetryAfter.set(key, Date.now() + 5000);
	}

	#isAttachmentInTransientBackoff(key: string): boolean {
		const until = this.#transientAttachmentRetryAfter.get(key);
		if (until === undefined) return false;
		if (Date.now() >= until) {
			this.#transientAttachmentRetryAfter.delete(key);
			return false;
		}
		return true;
	}

	#flushGuestFilesChanged(): void {
		if (this.#guestFilesNotifyTimer !== null) {
			clearTimeout(this.#guestFilesNotifyTimer);
			this.#guestFilesNotifyTimer = null;
		}
		if (this.#guestFilesNotifyAll) {
			this.#guestFilesNotifyAll = false;
			this.#guestFilesNotifySlugs.clear();
			fsBlobCache.markStale();
		} else if (this.#guestFilesNotifySlugs.size > 0) {
			const slugs = Array.from(this.#guestFilesNotifySlugs);
			this.#guestFilesNotifySlugs.clear();
			for (const slug of slugs) {
				fsBlobCache.markStale(`${slug}:`);
			}
		} else {
			return;
		}
		this.#fsGitRefreshNonce += 1;
	}

	#notifyGuestFilesChanged(machine?: string, opts?: { immediate?: boolean }): void {
		const slug = machine || this.#activeMachineSlug;
		if (slug) {
			this.#guestFilesNotifySlugs.add(slug);
		} else {
			this.#guestFilesNotifyAll = true;
		}
		if (opts?.immediate) {
			this.#flushGuestFilesChanged();
			return;
		}
		if (this.#guestFilesNotifyTimer !== null) {
			clearTimeout(this.#guestFilesNotifyTimer);
		}
		this.#guestFilesNotifyTimer = setTimeout(() => {
			this.#guestFilesNotifyTimer = null;
			this.#flushGuestFilesChanged();
		}, 400);
	}

	#scheduleComposerAttachmentHydration(draftKey?: string): void {
		if (!api.needsAttachmentHydration()) return;
		const key = draftKey ?? this.#activeDraftKey();
		const list = this.#attachmentsByKey[key];
		if (!list || list.length === 0) return;
		const sepIdx = key.indexOf('::');
		const machine = sepIdx > 0 ? key.slice(0, sepIdx) : this.#activeMachineSlug;
		if (!machine) return;
		const targetMachine = this.#machines.find((m) => m.slug === machine);
		if (
			targetMachine &&
			(targetMachine.state === 'stopped' ||
				targetMachine.state === 'destroyed' ||
				Boolean(targetMachine.resting))
		) {
			return;
		}

		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral dedupe map
		const pending = new Map<string, { identity: string; att: ComposerAttachment }>();
		for (const att of list) {
			if (att.upload_state !== 'ready') continue;
			if (!isUnhydratedImageAttachment(att)) continue;
			if (api.isHostedAttachmentPermanentlyFailed(machine, att)) continue;
			const hKey = attachmentHydrationKey(machine, `composer:${key}`, att);
			if (
				this.#hydratingAttachmentKeys.has(hKey) ||
				this.#settledUnhydratedAttachmentKeys.has(hKey) ||
				this.#isAttachmentInTransientBackoff(hKey) ||
				pending.has(hKey)
			) {
				continue;
			}
			pending.set(hKey, { identity: attachmentHydrationIdentity(att), att });
		}
		if (pending.size === 0) return;

		for (const [hKey, { identity, att }] of pending) {
			this.#hydratingAttachmentKeys.add(hKey);
			void api
				.hydrateHostedAttachment(machine, att)
				.then((hydrated) => {
					this.#hydratingAttachmentKeys.delete(hKey);
					if (api.isLiveHostedPreviewUrl(hydrated.preview_url)) {
						this.#settledUnhydratedAttachmentKeys.delete(hKey);
						this.#transientAttachmentRetryAfter.delete(hKey);
						const previewUrl = hydrated.preview_url!;
						const curList = this.#attachmentsByKey[key];
						if (!curList || curList.length === 0) return;
						let changed = false;
						const nextList = curList.map((item) => {
							if (
								attachmentHydrationIdentity(item) === identity &&
								item.preview_url !== previewUrl
							) {
								changed = true;
								return { ...item, preview_url: previewUrl };
							}
							return item;
						});
						if (changed) {
							this.#attachmentsByKey = { ...this.#attachmentsByKey, [key]: nextList };
						}
					} else if (api.isHostedAttachmentPermanentlyFailed(machine, att)) {
						this.#markAttachmentHydrationSettled(hKey);
					} else {
						this.#markAttachmentTransientBackoff(hKey);
					}
				})
				.catch(() => {
					this.#hydratingAttachmentKeys.delete(hKey);
					if (api.isHostedAttachmentPermanentlyFailed(machine, att)) {
						this.#markAttachmentHydrationSettled(hKey);
					} else {
						this.#markAttachmentTransientBackoff(hKey);
					}
				});
		}
	}

	#scheduleThreadAttachmentHydration(detail: ThreadDetail): void {
		if (!api.needsAttachmentHydration()) return;
		const machine = detail.machine;
		const threadId = detail.id;
		if (!machine || !threadId) return;
		const targetMachine = this.#machines.find((m) => m.slug === machine);
		if (
			targetMachine &&
			(targetMachine.state === 'stopped' ||
				targetMachine.state === 'destroyed' ||
				Boolean(targetMachine.resting))
		) {
			return;
		}

		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral dedupe map
		const pending = new Map<string, { identity: string; att: AttachmentRef }>();
		const collect = (list: AttachmentRef[] | undefined) => {
			if (!list || list.length === 0) return;
			for (const att of list) {
				if (!isUnhydratedImageAttachment(att)) continue;
				if (api.isHostedAttachmentPermanentlyFailed(machine, att)) continue;
				const key = attachmentHydrationKey(machine, threadId, att);
				if (
					this.#hydratingAttachmentKeys.has(key) ||
					this.#settledUnhydratedAttachmentKeys.has(key) ||
					this.#isAttachmentInTransientBackoff(key) ||
					pending.has(key)
				) {
					continue;
				}
				pending.set(key, { identity: attachmentHydrationIdentity(att), att });
			}
		};
		// Collect newest-first (pending queue first, then most recent turns down to oldest)
		// so visible images at the bottom of the canvas hydrate before older history.
		for (let i = detail.queue.length - 1; i >= 0; i--) {
			collect(detail.queue[i].attachments);
		}
		for (let i = detail.turns.length - 1; i >= 0; i--) {
			collect(detail.turns[i].attachments);
		}
		if (pending.size === 0) return;

		const nextHydrating = { ...this.#hydratingAttachments };
		for (const key of pending.keys()) {
			this.#hydratingAttachmentKeys.add(key);
			nextHydrating[key] = true;
		}
		this.#hydratingAttachments = nextHydrating;

		const entries = Array.from(pending.entries());
		const THREAD_ATTACHMENT_HYDRATE_CONCURRENCY = 4;
		let cursor = 0;
		const workerCount = Math.min(THREAD_ATTACHMENT_HYDRATE_CONCURRENCY, entries.length);

		const runWorker = async () => {
			while (cursor < entries.length) {
				const [key, { identity, att }] = entries[cursor++];
				try {
					const hydrated = await api.hydrateHostedAttachment(machine, att);
					this.#hydratingAttachmentKeys.delete(key);
					if (this.#hydratingAttachments[key]) {
						const rest = { ...this.#hydratingAttachments };
						delete rest[key];
						this.#hydratingAttachments = rest;
					}
					if (api.isLiveHostedPreviewUrl(hydrated.preview_url)) {
						this.#settledUnhydratedAttachmentKeys.delete(key);
						this.#transientAttachmentRetryAfter.delete(key);
						const previewUrl = hydrated.preview_url!;
						let patchedLive = false;
						if (
							this.#activeThread &&
							this.#activeThread.id === threadId &&
							this.#activeThread.machine === machine
						) {
							const patched = patchHydratedAttachmentOnThread(
								this.#activeThread,
								identity,
								previewUrl
							);
							if (patched !== this.#activeThread) {
								this.#activeThread = patched;
								workspaceThreadCache.setDetail(patched);
							}
							patchedLive = true;
						}
						if (
							this.#splitThread &&
							this.#splitThread.id === threadId &&
							this.#splitThread.machine === machine
						) {
							const patched = patchHydratedAttachmentOnThread(
								this.#splitThread,
								identity,
								previewUrl
							);
							if (patched !== this.#splitThread) {
								this.#splitThread = patched;
								workspaceThreadCache.setDetail(patched);
							}
							patchedLive = true;
						}
						if (!patchedLive) {
							const cached = workspaceThreadCache.getDetail(machine, threadId)?.detail;
							if (cached) {
								const patched = patchHydratedAttachmentOnThread(cached, identity, previewUrl);
								if (patched !== cached) {
									workspaceThreadCache.setDetail(patched);
								}
							}
						}
					} else if (api.isHostedAttachmentPermanentlyFailed(machine, att)) {
						this.#markAttachmentHydrationSettled(key);
					} else {
						this.#markAttachmentTransientBackoff(key);
					}
				} catch {
					this.#hydratingAttachmentKeys.delete(key);
					if (this.#hydratingAttachments[key]) {
						const rest = { ...this.#hydratingAttachments };
						delete rest[key];
						this.#hydratingAttachments = rest;
					}
					if (api.isHostedAttachmentPermanentlyFailed(machine, att)) {
						this.#markAttachmentHydrationSettled(key);
					} else {
						this.#markAttachmentTransientBackoff(key);
					}
				}
			}
		};

		for (let w = 0; w < workerCount; w++) {
			void runWorker();
		}
	}

	async init(initial?: {
		machine?: string;
		threadId?: string;
		inspector?: InspectorMode | null;
		goal?: GoalLink;
	}): Promise<void> {
		const mode = await workspaceMode.detect();

		if (!this.#mounted) {
			this.#mounted = true;
			this.#startTimers();
			if (mode === 'local' && !this.#usesCloudMachineSemantics()) {
				this.#connectEventStream();
			}
		}

		if (initial?.inspector !== undefined) {
			this.inspectorMode = initial.inspector;
		}
		this.#error = null;
		this.#workspaceUnavailable = null;
		this.#wakeError = null;
		const navSeq = ++this.#navSeq;
		// A link names its thread: show this browser's copy at once, and ask for the
		// new one beside the fleet and the lists, not after them.
		const linked =
			initial?.machine && initial.threadId
				? { machine: initial.machine, threadId: initial.threadId }
				: undefined;
		if (linked) void this.#openAtBoot(linked.machine, linked.threadId, navSeq);
		const healthPromise = api.getHealth().catch(() => undefined);
		try {
			const [healthRes, fleetRes] = await Promise.all([
				healthPromise,
				api.getFleet(),
				this.#isWorkspaceStateSyncEnabled()
					? this.syncWorkspaceState({ force: true })
					: Promise.resolve()
			]);

			if (healthRes) this.#health = healthRes;
			this.#machines = fleetRes.machines;
			this.#pruneQueriedMachinesToAwake();
			this.#lastFleetSyncAt = Date.now();
			this.#fleetPendingApprovals = fleetRes.pending_approvals ?? [];
			this.#syncFleetPollTimer();

			const usesCloud = this.#usesCloudMachineSemantics();
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral set for cache pruning
			const liveMachineSlugs = new Set(this.#machines.map((m) => m.slug));
			pruneLastOpenMachines(liveMachineSlugs);
			if (linked && !liveMachineSlugs.has(linked.machine) && this.#activeMachineSlug === linked.machine) {
				this.#activeMachineSlug = '';
				this.#activeThreadId = undefined;
				this.#activeThread = undefined;
				this.#activeThreadFromCache = false;
			}

			if (usesCloud) {
				workspaceThreadCache.pruneMachines(liveMachineSlugs);
				// Hydrate cached summaries immediately so paused/frozen & recent threads paint without waiting.
				// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
				const restingSlugs = new Set(
					this.#machines
						.filter((m) => m.state === 'running' && Boolean(m.resting))
						.map((m) => m.slug)
				);
				const preCached = workspaceThreadCache.getAllCachedSummaries(restingSlugs);
				if (preCached.length > 0) {
					this.#threads = sortThreads(preCached, initial?.threadId ?? this.#activeThreadId);
				}
				void this.#pullThreadIndex(true);
			}

			// Determine target machine before hosted guest thread/resource fetches.
			const requestedMachine = initial?.machine;
			const requestedThreadId = initial?.threadId;

			let targetMachine =
				(requestedMachine &&
					this.#machines.find((m) => m.slug === requestedMachine)?.slug) ||
				this.#activeMachineSlug ||
				(usesCloud
					? pickDefaultHostedSlug(this.#machines)
					: this.#machines.find((m) => m.is_local)?.slug ||
						this.#machines[0]?.slug ||
						healthRes?.local_machine ||
						'');

			const requestedMachineObj = requestedMachine
				? this.#machines.find((m) => m.slug === requestedMachine)
				: undefined;

			// Deep-link fast path: explicit /workspace/<resting-machine>?thread=<id>
			// Preserves ?thread=<id> in URL and immediately auto-wakes that machine into the thread.
			if (
				usesCloud &&
				requestedMachineObj &&
				requestedThreadId &&
				requestedMachineObj.state === 'running' &&
				Boolean(requestedMachineObj.resting)
			) {
				this.#activeMachineSlug = requestedMachineObj.slug;
				this.#activeThreadId = requestedThreadId;
				this.#draftNewThread = false;
				this.#initialized = true;
				if (isMobileViewport()) {
					this.#mobileTab = 'chat';
				}
				// Fetch running machines' threads in the background (never wakes other resting machines).
				const keysBeforeList = this.#savedThreadKeys();
				void api
					.listThreads()
					.then((res) => {
						this.#applyMergedThreads(keysBeforeList, res.threads, res.queried_machines);
					})
					.catch(() => {
						this.#replaceQueriedMachines([]);
					});
				await this.#wakeAndOpenThread(requestedMachineObj.slug, requestedThreadId, navSeq);
				return;
			}

			const last = linked ? undefined : loadLastOpenThreads().last;
			if (last && this.#machines.some((m) => m.slug === last.machine)) {
				this.prefetchThread(last.machine, last.threadId);
			}
			const keysBeforeList = this.#savedThreadKeys();
			const threadsRes = usesCloud
				? await api
						.listThreads()
						.catch(() => ({ threads: [] as ThreadSummary[], queried_machines: [] as string[] }))
				: await api.listThreads();
			this.#applyMergedThreads(keysBeforeList, threadsRes.threads, threadsRes.queried_machines);

			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
			const reachableSlugs = new Set(
				this.#machines
					.filter((m) => !this.#usesCloudMachineSemantics() || isMachineReachable(m))
					.map((m) => m.slug)
			);
			const resolvedInitial = resolveInitialWorkspaceTarget({
				requestedMachine,
				requestedThreadId,
				defaultMachine: targetMachine,
				machines: this.#machines,
				threads: this.#threads,
				reachableSlugs,
				saved: loadLastOpenThreads()
			});
			targetMachine = resolvedInitial.targetMachine;
			const targetThread = resolvedInitial.targetThread;
			const preservedRestingSaved = resolvedInitial.preservedRestingSaved;

			if (targetMachine) {
				this.#activeMachineSlug = targetMachine;
				if (this.#usesCloudMachineSemantics()) {
					this.#connectEventStream(targetMachine);
					this.#scheduleActiveMachineWarmCache(
						targetMachine,
						this.#threads.filter((t) => t.machine === targetMachine)
					);
				}
			}

			// Start resource loading in parallel with thread selection so slow endpoints
			// (e.g. GET /agents) never block rendering the active conversation.
			const initialWorktree = targetThread?.worktree?.trim() || undefined;
			this.#activeWorktreeOverride = initialWorktree;
			const resourcesPromise = targetMachine
				? this.#loadMachineResources(targetMachine, initialWorktree)
				: Promise.resolve();

			const activeObj = this.#machines.find((m) => m.slug === targetMachine);
			const activeReachable = !this.#usesCloudMachineSemantics() || isMachineReachable(activeObj);

			if (
				targetMachine &&
				(targetThread || (requestedThreadId && activeReachable)) &&
				!this.#workspaceUnavailable &&
				activeReachable
			) {
				const openId = targetThread?.id ?? requestedThreadId!;
				this.#activeThreadId = openId;
				this.#draftNewThread = false;
				this.#initialized = true;
				// Opening a thread closes find, and nobody opened this one just now.
				const findOpen = this.#findInThreadOpen;
				const opened = this.selectThread(targetMachine, openId, {
					skipMachineResources: true,
					recordLastOpen: !preservedRestingSaved
				});
				if (findOpen) this.#findInThreadOpen = true;
				await opened;
			} else if (
				targetMachine &&
				requestedThreadId &&
				activeObj &&
				activeObj.state === 'running' &&
				Boolean(activeObj.resting)
			) {
				this.#activeThreadId = requestedThreadId;
				this.#draftNewThread = false;
				this.#initialized = true;
				await this.#wakeAndOpenThread(targetMachine, requestedThreadId, navSeq);
			} else {
				this.#activeThreadId = undefined;
				this.#activeThread = undefined;
				this.#activeThreadFromCache = false;
				this.#draftNewThread = true;
				this.#initialized = true;
				await resourcesPromise;
			}

			// On phone viewports, honor requested inspector/thread deep links cleanly.
			if (isMobileViewport()) {
				if (initial?.inspector === 'diff') {
					this.#mobileTab = 'diff';
				} else if (initial?.inspector === 'preview' || initial?.inspector === 'browser') {
					this.#mobileTab = 'preview';
				} else if (initial?.inspector === 'machine') {
					const pending =
						this.#governance?.pending_approvals.filter((a) => a.status === 'pending' && !a.parent_managed).length ??
						this.activeMachine?.pending_approvals ??
						0;
					this.#machineInspectorTab = pending > 0 ? 'access' : 'overview';
					this.#mobileTab = 'project';
				} else {
					this.#mobileTab = 'chat';
				}
			}

			// After the thread is chosen: choosing one puts the centre back on the thread.
			this.#applyGoalLink(initial);
			this.#scheduleComposerAttachmentHydration();
			void resourcesPromise;
		} catch (err) {
			const healthRes = await healthPromise;
			if (healthRes) this.#health = healthRes;
			if (workspaceHost.transport?.auth?.needsSignIn?.()) {
				this.#machines = [];
				this.#threads = [];
				this.#activeMachineSlug = '';
				this.#activeThreadId = undefined;
				this.#activeThread = undefined;
				this.#activeThreadFromCache = false;
				this.#draftNewThread = true;
				this.#error = null;
				this.#stopFleetPollTimer();
				this.#initialized = true;
				return;
			}
			if (!this.#noteGuestError(this.#activeMachineSlug, err)) {
				this.#error = err instanceof Error ? err.message : 'Failed to load workspace';
			}
			this.#initialized = true;
		}
	}

	async signInWithHost(opts?: { signal?: AbortSignal }): Promise<boolean> {
		const auth = workspaceHost.transport?.auth;
		if (!auth) return false;
		await auth.signIn(opts);
		const signedIn = await auth.initAuth().catch(() => !auth.needsSignIn?.());
		if (!signedIn) return false;
		this.#error = null;
		await this.init();
		return true;
	}

	/** Shows a linked thread while the machines and lists are on their way. */
	async #openAtBoot(machine: string, threadId: string, navSeq: number): Promise<void> {
		const show = (detail: ThreadDetail, fromCache: boolean) => {
			// Once the lists are here, init opens the thread the usual way.
			if (this.#initialized || navSeq !== this.#navSeq) return;
			this.#activeMachineSlug = machine;
			this.#activeThreadId = threadId;
			this.#draftNewThread = false;
			this.#setActiveThreadDetail(detail, fromCache);
		};
		const cached = workspaceThreadCache.getDetail(machine, threadId);
		if (cached) show(cached.detail, true);
		try {
			const res = await this.#openThread(machine, threadId, (saved) => show(saved, true));
			show(res.thread, false);
		} catch {
			// A machine that rests or is gone: init knows what to say about it.
		}
	}

	async syncFromUrl(params: {
		machine?: string;
		threadId?: string;
		inspector?: InspectorMode | null;
		goal?: GoalLink;
	}): Promise<void> {
		if (!this.#initialized) {
			await this.init(params);
			return;
		}

		if (params.threadId) {
			const targetMachine = params.machine || this.#activeMachineSlug;
			if (
				targetMachine &&
				(targetMachine !== this.#activeMachineSlug || params.threadId !== this.#activeThreadId)
			) {
				await this.selectThread(targetMachine, params.threadId);
				if (params.inspector !== undefined) {
					if (params.inspector === null) {
						this.inspectorMode = null;
					} else {
						this.openInspector(params.inspector);
					}
				}
				this.#applyGoalLink(params);
				return;
			}
		}

		if (params.machine && params.machine !== this.#activeMachineSlug) {
			const exists = this.#machines.some((m) => m.slug === params.machine);
			if (exists) {
				await this.selectMachine(params.machine);
			}
		}

		if (params.inspector !== undefined) {
			if (params.inspector === null) {
				if (this.#inspectorMode !== null) this.inspectorMode = null;
			} else if (params.inspector !== this.#inspectorMode || isMobileViewport()) {
				this.openInspector(params.inspector);
			}
		}
		this.#applyGoalLink(params);
	}

	applyHistorySnapshot(
		entry: WorkspaceHistorySnapshot,
		opts?: { isMobile?: boolean }
	): Promise<void> {
		if (!this.#initialized) return Promise.resolve();
		const snap = upgradeGoalPanelEntry(entry);
		const mobile = opts?.isMobile ?? isMobileViewport();

		// 1. Restore store-managed overlay flags synchronously.
		this.#paletteOpen = snap.overlay === 'palette';
		this.#projectSwitcherOpen = snap.overlay === 'switcher';
		this.#newMachineModalOpen = snap.overlay === 'new_machine';
		this.#findInThreadOpen = snap.overlay === 'find';

		// 2. Kick off machine / thread / draft selection synchronously (network fetch runs in background).
		const targetMachine = snap.machine || this.#activeMachineSlug;
		const machineExists = Boolean(
			targetMachine && this.#machines.some((m) => m.slug === targetMachine)
		);
		let pendingLoad: Promise<void> = Promise.resolve();

		if (snap.draft) {
			if (!this.#draftNewThread || (machineExists && targetMachine !== this.#activeMachineSlug)) {
				this.startDraftThread(machineExists ? targetMachine : undefined, { preserveSurface: true });
			}
		} else if (snap.threadId) {
			if (
				machineExists &&
				(targetMachine !== this.#activeMachineSlug ||
					snap.threadId !== this.#activeThreadId ||
					this.#draftNewThread)
			) {
				pendingLoad = this.selectThread(targetMachine, snap.threadId, { preserveSurface: true });
			}
		} else if (machineExists && targetMachine !== this.#activeMachineSlug) {
			pendingLoad = this.selectMachine(targetMachine, { preserveDraft: false });
		}
		// What the centre showed in the thread's place. Sync per-goal view preference on Back/Forward.
		this.#goalListOpen = snap.goal === GOAL_LIST;
		this.#goalLog = snap.goal === GOAL_LOG;
		if (snap.settings === 'shortcuts' || snap.settings === 'composer') {
			this.#settingsSection = snap.settings;
			this.#settingsOpen = true;
		} else {
			this.#settingsOpen = false;
		}
		if (!snap.draft && snap.threadId && targetMachine && !this.#goalListOpen) {
			if (snap.goal === GOAL_LOG) {
				goalUiState.setView(targetMachine, snap.threadId, 'log', { userPinned: true });
			} else if (goalUiState.getView(targetMachine, snap.threadId) === 'log') {
				goalUiState.setView(targetMachine, snap.threadId, 'page', { userPinned: true });
			}
		}

		// 3. Restore file viewer & surface state synchronously for 0ms Back/Forward response.
		const hasTargetFileTab = Boolean(
			snap.fileTabId && this.#openFileTabs.some((t) => t.id === snap.fileTabId)
		);
		const anyFileTab = this.#openFileTabs.length > 0;

		if (mobile) {
			this.#mobileTab = snap.mobileTab;
			if (snap.mobileFileOpen && (hasTargetFileTab || anyFileTab)) {
				if (hasTargetFileTab && snap.fileTabId) {
					this.#activeFileTabId = snap.fileTabId;
				}
				this.#mobileFileOpen = true;
			} else {
				this.#mobileFileOpen = false;
			}
			this.#machineInspectorTab = snap.machineTab;
			if (snap.mobileTab === 'project' && snap.inspectorMode === 'commit') {
				// A commit's diff the app no longer holds has nothing to show: its goal is one step back.
				if (this.#commitProof) this.inspectorMode = 'commit';
				else this.#mobileTab = 'chat';
			} else if (snap.mobileTab === 'project') {
				if (this.#inspectorMode !== 'machine') this.inspectorMode = 'machine';
				void this.refreshGovernance();
			} else if (snap.mobileTab === 'preview') {
				const mode = snap.inspectorMode === 'browser' ? 'browser' : 'preview';
				if (this.#inspectorMode !== mode) this.inspectorMode = mode;
				if (mode === 'preview') void this.refreshPorts({ fresh: true });
			} else if (this.#inspectorMode !== snap.inspectorMode) {
				this.inspectorMode = snap.inspectorMode === 'file' ? null : snap.inspectorMode;
			}
			this.#inspectorFullWidth = false;
		} else {
			this.#mobileFileOpen = false;
			this.#machineInspectorTab = snap.machineTab;
			if (snap.inspectorMode === 'file') {
				if (hasTargetFileTab || anyFileTab) {
					if (hasTargetFileTab && snap.fileTabId) {
						this.#activeFileTabId = snap.fileTabId;
					}
					this.inspectorMode = 'file';
					this.#inspectorFullWidth = snap.inspectorFullWidth;
				} else {
					this.inspectorMode = null;
					this.#inspectorFullWidth = false;
				}
			} else {
				const mode =
				(snap.inspectorMode === 'commit' && !this.#commitProof) ||
				(snap.inspectorMode === 'thread' && !this.#sideThread)
					? null
					: snap.inspectorMode;
				if (this.#inspectorMode !== mode) {
					this.inspectorMode = mode;
				}
				this.#inspectorFullWidth = mode !== null ? snap.inspectorFullWidth : false;
				if (snap.inspectorMode === 'preview') {
					void this.refreshPorts({ fresh: true });
				} else if (snap.inspectorMode === 'machine') {
					void this.refreshGovernance();
				}
			}
		}

		return pendingLoad;
	}

	buildUrlQuery(): string {
		const parts: string[] = [];
		if (this.#activeThreadId && !this.#draftNewThread) {
			parts.push(`thread=${encodeURIComponent(this.#activeThreadId)}`);
		}
		// Never write file paths or inspector=file into window.location.search (analytics privacy).
		// A goal's address is its lead's thread. The list of all goals, and the lead's log, are flags on it.
		if (this.#goalListOpen) parts.push(`goal=${encodeURIComponent(GOAL_LIST)}`);
		else if (this.goalHistoryKey === GOAL_LOG) parts.push('log=1');
		// A commit's diff is not in the address either: a reload has no proof to show it for.
		if (
			this.#inspectorMode &&
			this.#inspectorMode !== 'file' &&
			this.#inspectorMode !== 'commit' &&
			this.#inspectorMode !== 'thread' &&
			!isMobileViewport()
		) {
			parts.push(`inspector=${encodeURIComponent(this.#inspectorMode)}`);
		}
		return parts.length > 0 ? `?${parts.join('&')}` : '';
	}

	async flushWorkspaceState(): Promise<void> {
		this.#flushDraftPersist();
		workspaceThreadCache.flush();
		// Both go out together: the state save must not wait behind the index.
		const indexFlush = this.#threadIndexPusher.flush({ keepalive: true });
		if (this.#syncMeta.dirty || this.#workspaceStatePushTimer !== null) {
			await this.#flushWorkspaceStatePush({ keepalive: true });
		}
		await indexFlush;
	}

	dispose(): void {
		this.#mounted = false;
		if (this.#unsubscribeGoalUi) {
			this.#unsubscribeGoalUi();
			this.#unsubscribeGoalUi = null;
		}
		if (this.#unsubscribeShortcuts) {
			this.#unsubscribeShortcuts();
			this.#unsubscribeShortcuts = null;
		}
		this.#flushDraftPersist();
		if (this.#syncMeta.dirty || this.#workspaceStatePushTimer !== null) {
			void this.#flushWorkspaceStatePush({ keepalive: true });
		}
		this.#cancelWarmCache();
		clearTimeout(this.#searchSaveTimer);
		clearTimeout(this.#fillSaveTimer);
		workspaceThreadCache.flush();
		void workspaceThreadCache.flushIndexDb();
		this.#threadIndexPusher.dispose();
		this.#openFileTabs = [];
		this.#activeFileTabId = null;
		this.#mobileFileOpen = false;
		fsBlobCache.clear();
		transientOverlayRegistry.reset();
		goalsClient.reset();
		threadHistory.reset();
		this.#sideThreadMemory.clear();
		this.#goalListOpen = false;
		this.#goalLog = false;
		this.#commitProof = null;
		this.#goalLanding = null;
		this.#clearSplitThreadState();
		if (isBrowser()) {
			if (this.#pagehideHandler) {
				window.removeEventListener('pagehide', this.#pagehideHandler);
				this.#pagehideHandler = null;
			}
			if (this.#pageshowHandler) {
				window.removeEventListener('pageshow', this.#pageshowHandler);
				this.#pageshowHandler = null;
			}
			if (this.#visibilityHandler) {
				document.removeEventListener('visibilitychange', this.#visibilityHandler);
				this.#visibilityHandler = null;
			}
			if (this.#onlineHandler) {
				window.removeEventListener('online', this.#onlineHandler);
				this.#onlineHandler = null;
			}
			if (this.#offlineHandler) {
				window.removeEventListener('offline', this.#offlineHandler);
				this.#offlineHandler = null;
			}
			if (this.#focusHandler) {
				window.removeEventListener('focus', this.#focusHandler);
				this.#focusHandler = null;
			}
			if (this.#storageHandler) {
				window.removeEventListener('storage', this.#storageHandler);
				this.#storageHandler = null;
			}
		}
		this.#closeEventStream();
		if (this.#deltaFlushRafId !== null) {
			if (typeof cancelAnimationFrame === 'function') {
				cancelAnimationFrame(this.#deltaFlushRafId);
			}
			this.#deltaFlushRafId = null;
		}
		this.#pendingDeltaQueue = [];
		this.#earlyDeltasByThread.clear();
		if (this.#ttlTimer !== null) {
			clearInterval(this.#ttlTimer);
			this.#ttlTimer = null;
		}
		this.#stopFallbackTimer();
		this.#stopFleetPollTimer();
		if (this.#gitRefreshTimer !== null) {
			clearTimeout(this.#gitRefreshTimer);
			this.#gitRefreshTimer = null;
		}
		this.#clearDegradedAgentsRetry();
		if (this.#guestFilesNotifyTimer !== null) {
			clearTimeout(this.#guestFilesNotifyTimer);
			this.#guestFilesNotifyTimer = null;
		}
		this.#guestFilesNotifySlugs.clear();
		this.#guestFilesNotifyAll = false;
		for (const timer of Object.values(this.#postWakeRetryTimers)) {
			clearTimeout(timer);
		}
		this.#postWakeRetryTimers = {};
		this.#pendingOptimisticCancels = {};
		this.#cancelledOptimisticThreadIds = {};
		this.#pendingWakeSubmit = null;
		this.#prewakeSuppressedSlug = null;
		this.#recentlyEndedTurns.clear();
		this.#machineThreadsInFlight.clear();
		this.#lastSseThreadEventAt = 0;
		this.#lastSilentSseReconcileAt = 0;
		this.#fleetPollTick = 0;
	}

	// ---------- SSE & Timers ----------

	#startTimers(): void {
		if (!isBrowser()) return;
		if (this.#ttlTimer === null) {
			this.#ttlTimer = setInterval(() => {
				this.#nowMs = Date.now();
			}, 1000);
		}
		if (!this.#pagehideHandler) {
			this.#pagehideHandler = () => {
				this.#flushDraftPersist();
				if (this.#syncMeta.dirty || this.#workspaceStatePushTimer !== null) {
					void this.#flushWorkspaceStatePush({ keepalive: true });
				}
				workspaceThreadCache.flush();
			};
			window.addEventListener('pagehide', this.#pagehideHandler);
		}
		if (!this.#pageshowHandler) {
			this.#pageshowHandler = (ev: PageTransitionEvent) => {
				if (ev.persisted && this.#initialized) {
					void this.#reconcileOnResume('pageshow', 0);
				}
			};
			window.addEventListener('pageshow', this.#pageshowHandler);
		}
		if (!this.#visibilityHandler) {
			this.#visibilityHandler = () => {
				if (document.visibilityState === 'hidden') {
					this.#hiddenAt = Date.now();
					this.#flushDraftPersist();
					if (this.#syncMeta.dirty || this.#workspaceStatePushTimer !== null) {
						void this.#flushWorkspaceStatePush({ keepalive: true });
					}
					workspaceThreadCache.flush();
					this.#stopFleetPollTimer();
				} else if (document.visibilityState === 'visible') {
					const hiddenMs = this.#hiddenAt > 0 ? Date.now() - this.#hiddenAt : 0;
					this.#hiddenAt = 0;
					this.#syncFleetPollTimer();
					if (this.#initialized) {
						void this.#reconcileOnResume('visibility', hiddenMs);
					}
					if (this.#mounted && this.#activeMachineSlug) {
						void this.refreshPorts({ fresh: true });
					}
				}
			};
			document.addEventListener('visibilitychange', this.#visibilityHandler);
		}
		if (!this.#storageHandler) {
			this.#storageHandler = (ev: StorageEvent) => {
				this.#handleCrossTabStorage(ev);
			};
			window.addEventListener('storage', this.#storageHandler);
		}
		if (!this.#onlineHandler) {
			this.#onlineHandler = () => {
				this.#syncFleetPollTimer();
				if (this.#initialized) {
					void this.#reconcileOnResume('online', 0);
				}
			};
			window.addEventListener('online', this.#onlineHandler);
		}
		if (!this.#offlineHandler) {
			this.#offlineHandler = () => {
				const active = this.activeMachine;
				if (
					active &&
					(!this.#usesCloudMachineSemantics() || isMachineReachable(active)) &&
					this.#workspaceUnavailable?.slug !== active.slug
				) {
					this.#sseStatus = 'offline';
					this.#startFallbackTimer();
				}
			};
			window.addEventListener('offline', this.#offlineHandler);
		}
		if (!this.#focusHandler) {
			this.#focusHandler = () => {
				if (!this.#initialized || document.visibilityState === 'hidden') return;
				if (Date.now() - this.#lastFleetSyncAt >= RESUME_FOCUS_STALE_MS) {
					void this.#reconcileOnResume('focus', 0);
				}
			};
			window.addEventListener('focus', this.#focusHandler);
		}
	}

	#stopFleetPollTimer(): void {
		if (this.#fleetPollTimer !== null) {
			clearInterval(this.#fleetPollTimer);
			this.#fleetPollTimer = null;
		}
		this.#fleetPollIntervalMs = 0;
	}

	#syncFleetPollTimer(): void {
		if (!isBrowser() || !this.#mounted) {
			this.#stopFleetPollTimer();
			return;
		}
		if (document.visibilityState === 'hidden') {
			this.#stopFleetPollTimer();
			return;
		}
		if (workspaceHost.transport?.auth?.needsSignIn?.()) {
			this.#stopFleetPollTimer();
			return;
		}
		const hasTransitional =
			this.#activeLifecycleCount > 0 ||
			this.#inFlightWakes.size > 0 ||
			this.#restartingMachine ||
			this.#machines.some((m) => isMachineTransitional(m));
		const usesCloud = this.#usesCloudMachineSemantics();
		const hasActiveWorkOrGrant =
			usesCloud &&
			(this.#threads.some((t) => !t.settled && t.status === 'working') ||
				this.#activeThread?.status === 'working' ||
				this.#splitThread?.status === 'working' ||
				this.#fleetPendingApprovals.length > 0);
		const desiredMs = hasTransitional
			? FLEET_POLL_TRANSITIONAL_MS
			: hasActiveWorkOrGrant
				? FLEET_POLL_ACTIVE_MS
				: usesCloud
					? FLEET_POLL_STEADY_MS
					: 0;
		if (desiredMs === 0) {
			this.#stopFleetPollTimer();
			return;
		}
		if (this.#fleetPollTimer !== null && this.#fleetPollIntervalMs === desiredMs) {
			return;
		}
		this.#stopFleetPollTimer();
		this.#fleetPollIntervalMs = desiredMs;
		this.#fleetPollTimer = setInterval(() => {
			if (document.visibilityState === 'hidden') {
				this.#stopFleetPollTimer();
				return;
			}
			if (typeof navigator !== 'undefined' && navigator.onLine === false) {
				return;
			}
			this.#fleetPollTick += 1;
			void this.refreshFleet({ passive: true }).finally(() => {
				if (!this.#mounted || document.visibilityState === 'hidden') return;
				this.#pollStaleMachineThreads(desiredMs);
			});
		}, desiredMs);
	}

	/**
	 * Keeps non-active awake machines' thread lists reactive (SSE only targets the active
	 * machine) and provides a safety net if the active machine's SSE stream goes silent
	 * while a thread still shows as working.
	 */
	#pollStaleMachineThreads(pollIntervalMs: number): void {
		if (!this.#usesCloudMachineSemantics()) return;
		const now = Date.now();
		const activeSse = this.#sseMachineSlug;

		// 1. Reconcile non-active awake machines that have active threads or live
		//    control-plane agent/approval signals. Skip completely idle unfocused
		//    machines so background polling never keeps guest Workspace daemons,
		//    SSH pools, or network budgets active and blocking idle rest (I-3045).
		const otherAwake = this.#machines.filter(
			(m) => m.slug !== activeSse && isMachineReachable(m)
		);
		if (otherAwake.length > 0) {
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
			const otherHasActive = new Set<string>();
			for (const t of this.#threads) {
				if (t.settled || t.machine === activeSse) continue;
				if (t.status === 'working' || t.status === 'needs_you' || t.bucket === 'needs_you') {
					otherHasActive.add(t.machine);
				}
			}
			const activeDue = pollIntervalMs >= FLEET_POLL_STEADY_MS || this.#fleetPollTick % 2 === 0;
			if (activeDue) {
				for (const m of otherAwake) {
					const fleetActive = (m.active_threads ?? 0) > 0 || (m.pending_approvals ?? 0) > 0;
					if (otherHasActive.has(m.slug) || fleetActive) {
						void this.#refreshMachineThreads(m.slug);
					}
				}
			}
		}

		// 2. Safety net on the active SSE machine: if a thread claims to be working
		//    but zero SSE thread events arrived for 25s, reconcile that machine's list.
		if (activeSse && this.#sseStatus === 'connected') {
			const activeHasWorking = this.#threads.some(
				(t) =>
					t.machine === activeSse &&
					!t.settled &&
					t.status === 'working' &&
					!this.isThreadCachedResting(t)
			);
			const lastSignal = Math.max(this.#lastSseThreadEventAt, this.#lastThreadsListAt);
			if (
				activeHasWorking &&
				lastSignal > 0 &&
				now - lastSignal >= 25_000 &&
				now - this.#lastSilentSseReconcileAt >= 20_000
			) {
				this.#lastSilentSseReconcileAt = now;
				void this.#refreshMachineThreads(activeSse);
			}
		}
	}

	async #reconcileOnResume(
		reason: 'visibility' | 'online' | 'pageshow' | 'focus',
		hiddenDurationMs: number
	): Promise<void> {
		if (!this.#mounted) return;
		if (typeof navigator !== 'undefined' && navigator.onLine === false) {
			const active = this.activeMachine;
			if (
				active &&
				(!this.#usesCloudMachineSemantics() || isMachineReachable(active)) &&
				this.#workspaceUnavailable?.slug !== active.slug
			) {
				this.#sseStatus = 'offline';
				this.#startFallbackTimer();
			}
			return;
		}
		if (this.#resumeInFlight) {
			return this.#resumeInFlight;
		}
		if (workspaceHost.transport?.auth?.needsSignIn?.()) {
			const auth = workspaceHost.transport.auth;
			const runAuthCheck = (async () => {
				const signedIn = await auth.initAuth().catch(() => false);
				if (signedIn && this.#mounted) {
					this.#error = null;
					await this.init();
				}
			})();
			this.#resumeInFlight = runAuthCheck;
			try {
				await runAuthCheck;
			} finally {
				if (this.#resumeInFlight === runAuthCheck) {
					this.#resumeInFlight = null;
				}
			}
			return;
		}
		const run = (async () => {
			// Control-plane fleet read + account workspace state sync; strictly read-only, never wakes resting/stopped machines.
			await Promise.all([
				this.refreshFleet({ passive: true }),
				this.#isWorkspaceStateSyncEnabled()
					? this.syncWorkspaceState({ passive: true, force: true })
					: Promise.resolve()
			]);
			const activeSlug = this.#activeMachineSlug;
			const active = this.activeMachine;
			const activeReachable =
				Boolean(active) && (!this.#usesCloudMachineSemantics() || isMachineReachable(active));

			if (active && activeReachable) {
				if (this.#workspaceUnavailable?.slug !== active.slug) {
					const forceReconnect =
						reason === 'online' ||
						reason === 'pageshow' ||
						this.#sseStatus !== 'connected' ||
						!this.#sseHandle ||
						hiddenDurationMs >= HIDDEN_RECONNECT_SSE_MS;
					if (forceReconnect) {
						this.#connectEventStream(active.slug, { force: true });
					}
				}
				await Promise.all([
					this.refreshThreads(),
					this.#loadMachineResources(activeSlug, this.#activeWorktreeOverride, { force: true }),
					this.#activeThreadId ? this.refreshActiveThread() : Promise.resolve(),
					this.#sideThread ? this.refreshSplitThread() : Promise.resolve()
				]);
			} else {
				if (this.#usesCloudMachineSemantics() && this.#sseHandle) {
					this.#closeEventStream();
					this.#sseStatus = 'offline';
				}
				await Promise.all([
					this.refreshThreads(),
					activeSlug ? this.refreshGovernance() : Promise.resolve()
				]);
			}
			this.#syncFleetPollTimer();
		})();
		this.#resumeInFlight = run;
		try {
			await run;
		} finally {
			if (this.#resumeInFlight === run) {
				this.#resumeInFlight = null;
			}
		}
	}

	#startFallbackTimer(): void {
		if (!isBrowser() || this.#fallbackTimer !== null) return;
		// Active while SSE is reconnecting or offline (never polls while SSE is live).
		this.#fallbackTimer = setInterval(() => {
			if (this.#sseStatus === 'connected') {
				this.#stopFallbackTimer();
				return;
			}
			if (document.visibilityState === 'hidden') return;
			if (typeof navigator !== 'undefined' && navigator.onLine === false) return;
			void (async () => {
				await this.#reconcileAll();
				const active = this.activeMachine;
				if (
					this.#mounted &&
					active &&
					(!this.#usesCloudMachineSemantics() || isMachineReachable(active)) &&
					this.#workspaceUnavailable?.slug !== active.slug &&
					this.#sseStatus !== 'connected'
				) {
					this.#connectEventStream(active.slug, { force: true });
				}
			})();
		}, 30_000);
	}

	#stopFallbackTimer(): void {
		if (this.#fallbackTimer !== null) {
			clearInterval(this.#fallbackTimer);
			this.#fallbackTimer = null;
		}
	}

	#isWithinPostWakeWindow(machine: string): boolean {
		if (!machine) return false;
		if (this.isMachineWaking(machine) || this.#inFlightWakes.has(machine)) return true;
		const wokeAt = this.#lastWakeCompletedAtBySlug[machine];
		return typeof wokeAt === 'number' && Date.now() - wokeAt <= POST_WAKE_SETTLE_WINDOW_MS;
	}

	#isPreGuestDialRefusal(machine: string, err: unknown): boolean {
		if (!(err instanceof api.WorkspaceApiError)) return false;
		if (
			err.code === 'workspace_dial_failed' ||
			err.code === 'machine_not_running' ||
			err.code === 'upstream_unreachable'
		) {
			return true;
		}
		// Rolling-upgrade compatibility: an older api edge before I-2764 mapped
		// transient post-wake `workspace_dial_failed` to `503 workspace_unavailable`
		// with no `pending_base_version` before sending any request bytes.
		if (
			err.code === 'workspace_unavailable' &&
			err.status === 503 &&
			!err.pendingBaseVersion &&
			this.#isWithinPostWakeWindow(machine) &&
			!this.#postWakeUnavailableConfirmedBySlug[machine]
		) {
			return true;
		}
		return false;
	}

	#schedulePostWakeRecoveryProbe(
		machine: string,
		opts?: { confirmUnavailable?: boolean }
	): void {
		if (!this.#mounted || !machine) return;
		if (machine in this.#postWakeRetryTimers) return;
		const timer = setTimeout(() => {
			delete this.#postWakeRetryTimers[machine];
			if (!this.#mounted) return;
			const cur = this.#machines.find((m) => m.slug === machine);
			if (!cur || !isMachineReachable(cur)) return;
			void api
				.getAgents(machine)
				.then((res) => {
					delete this.#postWakeUnavailableConfirmedBySlug[machine];
					if (this.#workspaceUnavailable?.slug === machine) {
						this.#workspaceUnavailable = null;
					}
					this.#agentsFetchedAtByMachine[machine] = Date.now();
					this.#patchResourceCache(machine, { agents: res.agents });
					if (machine === this.#activeMachineSlug) {
						this.#agents = res.agents;
						if (this.#usesCloudMachineSemantics() && this.#sseStatus !== 'connected') {
							this.#connectEventStream(machine, { force: true });
						}
						void this.#loadMachineResources(machine, this.#activeWorktreeOverride, {
							force: true
						});
					}
					void this.refreshThreads();
				})
				.catch((probeErr) => {
					if (!this.#mounted || machine !== this.#activeMachineSlug) return;
					if (api.isWorkspaceUnavailableError(probeErr)) {
						if (opts?.confirmUnavailable || !this.#isWithinPostWakeWindow(machine)) {
							this.#postWakeUnavailableConfirmedBySlug[machine] = true;
							this.#noteGuestError(machine, probeErr, { afterRetries: true });
						} else {
							this.#schedulePostWakeRecoveryProbe(machine, { confirmUnavailable: true });
						}
					} else if (
						probeErr instanceof api.WorkspaceApiError &&
						probeErr.code === 'workspace_dial_failed' &&
						this.#isWithinPostWakeWindow(machine)
					) {
						this.#schedulePostWakeRecoveryProbe(machine);
					}
				});
		}, POST_WAKE_VERIFY_DELAY_MS);
		this.#postWakeRetryTimers[machine] = timer;
	}

	#noteGuestError(
		machine: string,
		err: unknown,
		opts?: { afterRetries?: boolean }
	): boolean {
		if (!machine) return false;
		if (
			err instanceof api.WorkspaceApiError &&
			err.code === 'workspace_dial_failed' &&
			this.#isWithinPostWakeWindow(machine)
		) {
			this.#schedulePostWakeRecoveryProbe(machine);
			return false;
		}
		if (!api.isWorkspaceUnavailableError(err)) return false;
		const pending =
			err.pendingBaseVersion !== undefined
				? err.pendingBaseVersion
				: (workspaceMode.projectForSlug(machine)?.pending_base_version ?? null);
		if (
			!opts?.afterRetries &&
			!pending &&
			this.#isWithinPostWakeWindow(machine) &&
			!this.#postWakeUnavailableConfirmedBySlug[machine]
		) {
			this.#schedulePostWakeRecoveryProbe(machine, { confirmUnavailable: true });
			return true;
		}
		this.#workspaceUnavailable = { slug: machine, pendingBaseVersion: pending };
		this.#error = null;
		this.#dropQueriedMachine(machine);
		if (this.#usesCloudMachineSemantics() && this.#sseMachineSlug === machine) {
			this.#closeEventStream();
		}
		return true;
	}

	#closeEventStream(): void {
		if (this.#sseHandle) {
			this.#sseHandle.close();
			this.#sseHandle = null;
		}
		this.#sseMachineSlug = '';
		this.#stopFallbackTimer();
	}

	#connectEventStream(machine?: string, opts?: { force?: boolean }): void {
		if (this.#usesCloudMachineSemantics()) {
			const target = machine ?? this.#activeMachineSlug;
			const mObj = this.#machines.find((m) => m.slug === target);
			if (!target || !isMachineReachable(mObj) || this.#workspaceUnavailable?.slug === target) {
				this.#closeEventStream();
				this.#sseStatus = 'offline';
				return;
			}
			if (!opts?.force && this.#sseHandle && this.#sseMachineSlug === target) {
				return;
			}
			this.#closeEventStream();
			this.#sseMachineSlug = target;
			let firstOpenReconciled = false;
			this.#sseHandle = api.connectEvents(
				{
					onStatus: (status) => {
						this.#sseStatus = status;
						if (status === 'connected') {
							this.#stopFallbackTimer();
							this.#lastSseThreadEventAt = Date.now();
							if (
								this.#activeMachineSlug === target &&
								this.#activeThread &&
								!this.#activeThread.id.startsWith('opt-thr-') &&
								(this.#activeThread.status === 'working' ||
									this.#activeThread.turns.some((t) => t.streaming))
							) {
								void this.refreshActiveThread();
							}
							if (!firstOpenReconciled) {
								firstOpenReconciled = true;
								const hasLiveOrStale =
									this.#threads.some(
										(t) =>
											t.machine === target &&
											!t.settled &&
											(t.status === 'working' || t.status === 'needs_you')
									) || Date.now() - this.#lastThreadsListAt >= 2_000;
								if (hasLiveOrStale) {
									void this.#refreshMachineThreads(target);
								}
							}
						} else {
							const cur = this.#machines.find((m) => m.slug === target);
							if (isMachineReachable(cur) && this.#workspaceUnavailable?.slug !== target) {
								this.#startFallbackTimer();
							} else {
								this.#stopFallbackTimer();
							}
						}
					},
					onReconnect: () => {
						this.#settledUnhydratedAttachmentKeys.clear();
						this.#transientAttachmentRetryAfter.clear();
						api.clearHostedAttachmentFailureCache();
						void this.#reconcileAll();
					},
					onUnavailable: (err) => {
						if (err.code === 'workspace_unavailable') {
							this.#noteGuestError(target, err);
						} else if (err.code === 'machine_not_running') {
							this.#dropQueriedMachine(target);
							this.#closeEventStream();
							this.#sseStatus = 'offline';
							void this.refreshFleet({ passive: true });
						}
					},
					onEvent: (event) => {
						this.#handleEvent(event);
					}
				},
				{ machine: target }
			);
			return;
		}

		this.#closeEventStream();
		this.#sseHandle = api.connectEvents({
			onStatus: (status) => {
				this.#sseStatus = status;
				if (status === 'connected') {
					this.#stopFallbackTimer();
				} else {
					this.#startFallbackTimer();
				}
			},
			onReconnect: () => {
				this.#settledUnhydratedAttachmentKeys.clear();
				this.#transientAttachmentRetryAfter.clear();
				api.clearHostedAttachmentFailureCache();
				void this.#reconcileAll();
			},
			onEvent: (event) => {
				this.#handleEvent(event);
			}
		});
	}

	async #reconcileAll(forceResources = false): Promise<void> {
		await this.refreshFleet({ passive: true });
		// The stream was down: a goal may have changed or gone meanwhile.
		this.#loadGoals({ force: true });
		await Promise.all([
			this.refreshThreads().then(() => this.#pullThreadIndex()),
			this.#activeMachineSlug
				? this.#loadMachineResources(this.#activeMachineSlug, this.#activeWorktreeOverride, {
						force: forceResources
					})
				: Promise.resolve(),
			this.#activeThreadId ? this.refreshActiveThread() : Promise.resolve(),
			this.#sideThread ? this.refreshSplitThread() : Promise.resolve()
		]);
		this.#scheduleComposerAttachmentHydration();
	}

	#flushPendingDeltas(): void {
		if (this.#deltaFlushRafId !== null && typeof cancelAnimationFrame === 'function') {
			cancelAnimationFrame(this.#deltaFlushRafId);
			this.#deltaFlushRafId = null;
		}
		if (this.#pendingDeltaQueue.length === 0) return;
		const batch = this.#pendingDeltaQueue;
		this.#pendingDeltaQueue = [];
		for (const ev of batch) {
			this.#applyThreadDelta(ev);
		}
	}

	#enqueueThreadDelta(event: WorkspaceEvent): void {
		// In non-DOM/unit-test environments without requestAnimationFrame, apply
		// immediately so synchronous assertions observe deterministic state.
		if (typeof requestAnimationFrame !== 'function') {
			this.#applyThreadDelta(event);
			return;
		}
		// Coalesce consecutive plain-text deltas for the same (machine, thread, turn)
		// into one event so 60-100 token/sec bursts trigger at most 1 Svelte update/frame.
		const last = this.#pendingDeltaQueue[this.#pendingDeltaQueue.length - 1];
		if (
			last &&
			typeof event.delta === 'string' &&
			event.delta.length > 0 &&
			!event.step &&
			!event.step_delta &&
			typeof last.delta === 'string' &&
			!last.step &&
			!last.step_delta &&
			last.machine === event.machine &&
			last.thread_id === event.thread_id &&
			last.turn_id === event.turn_id
		) {
			last.delta += event.delta;
		} else {
			this.#pendingDeltaQueue.push({ ...event });
		}
		if (this.#deltaFlushRafId === null) {
			this.#deltaFlushRafId = requestAnimationFrame(() => {
				this.#deltaFlushRafId = null;
				this.#flushPendingDeltas();
			});
		}
	}

	#bufferEarlyThreadDelta(event: WorkspaceEvent): void {
		if (!event.thread_id || !this.#activeThreadId?.startsWith('opt-thr-')) return;
		const now = Date.now();
		for (const [k, entry] of this.#earlyDeltasByThread) {
			if (now - entry.at > 10_000) this.#earlyDeltasByThread.delete(k);
		}
		const key = `${event.machine ?? ''}::${event.thread_id}`;
		let bucket = this.#earlyDeltasByThread.get(key);
		if (!bucket) {
			if (this.#earlyDeltasByThread.size >= 8) {
				const oldest = this.#earlyDeltasByThread.keys().next().value;
				if (oldest !== undefined) this.#earlyDeltasByThread.delete(oldest);
			}
			bucket = { at: now, events: [] };
			this.#earlyDeltasByThread.set(key, bucket);
		}
		if (bucket.events.length < 64) {
			bucket.events.push(event);
		}
	}

	#replayEarlyThreadDeltas(machine: string, threadId: string): void {
		const exactKey = `${machine}::${threadId}`;
		const anyKey = `::${threadId}`;
		const bucket = this.#earlyDeltasByThread.get(exactKey) ?? this.#earlyDeltasByThread.get(anyKey);
		this.#earlyDeltasByThread.delete(exactKey);
		this.#earlyDeltasByThread.delete(anyKey);
		if (!bucket || bucket.events.length === 0) return;
		for (const ev of bucket.events) {
			this.#applyThreadDelta(ev);
		}
	}

	#mergeFetchedThreadDetail(incoming: ThreadDetail, existing: ThreadDetail | undefined): ThreadDetail {
		if (!existing || existing.id !== incoming.id || existing.machine !== incoming.machine) {
			return incoming;
		}
		const existingById: Record<string, Turn> = Object.create(null);
		for (const t of existing.turns) {
			existingById[t.id] = t;
		}
		const mergedTurns = incoming.turns.map((t) => {
			const fallbackOpt =
				t.index >= 0 && t.index < existing.turns.length && existing.turns[t.index]?.id.startsWith('opt-turn-')
					? existing.turns[t.index]
					: undefined;
			const had = existingById[t.id];
			if (had === t) return t;
			return keepLoadedText(mergeLiveTurnState(incoming.machine, t, had ?? fallbackOpt), had);
		});
		// Preserve any unacknowledged optimistic turn created while GET /threads/{id} was in flight,
		// but drop it once the server has materialized that turn index so no duplicate ghost turn remains.
		for (const t of existing.turns) {
			if (
				t.id.startsWith('opt-turn-') &&
				incoming.turns.length <= t.index &&
				!mergedTurns.some((m) => m.id === t.id)
			) {
				mergedTurns.push(t);
			}
		}
		const mergedQueue = preserveHydratedQueue(
			incoming.machine,
			Array.isArray(incoming.queue) ? incoming.queue : [],
			Array.isArray(existing.queue) ? existing.queue : []
		);
		return {
			...incoming,
			turns: mergedTurns,
			queue: mergedQueue
		};
	}

	#handleEvent(event: WorkspaceEvent): void {
		switch (event.type) {
			case 'fleet.updated': {
				if (this.#usesCloudMachineSemantics()) {
					// In hosted/cloud mode SSE connects to one guest daemon; never overwrite the
					// account's full fleet with a single-machine local payload.
					void this.refreshFleet({ passive: true });
				} else if (isObject(event.payload) && Array.isArray(event.payload.machines)) {
					this.#machines = event.payload.machines as Machine[];
					this.#pruneQueriedMachinesToAwake();
					this.#syncFleetPollTimer();
				} else if (Array.isArray(event.payload)) {
					this.#machines = event.payload as Machine[];
					this.#pruneQueriedMachinesToAwake();
					this.#syncFleetPollTimer();
				} else {
					void this.refreshFleet({ passive: true });
				}
				break;
			}

			case 'thread.updated': {
				this.#lastSseThreadEventAt = Date.now();
				this.#flushPendingDeltas();
				const rawPayload = event.payload;
				if (isObject(rawPayload) && typeof rawPayload.id === 'string') {
					// In hosted mode, the guest daemon may report its internal slug rather than
					// the cloud project slug that the SSE stream targets. Normalize machine here
					// the same way goal.updated does so worker summaries never split-brain (I-2768).
					const sseMachine =
						this.#usesCloudMachineSemantics() && this.#sseMachineSlug
							? this.#sseMachineSlug
							: undefined;
					const payloadId = rawPayload.id;
					const payload = sseMachine ? { ...rawPayload, machine: sseMachine } : rawPayload;
					const payloadMachine = typeof payload.machine === 'string' ? payload.machine : '';
					if (payload.status === 'working') {
						this.#clearThreadEnded(payloadMachine, payloadId);
					} else if (typeof payload.status === 'string') {
						const patchObj = isObject(payload.patch) ? payload.patch : undefined;
						const patchTurn = patchObj && isObject(patchObj.turn) ? patchObj.turn : undefined;
						const endedTurnId =
							patchTurn && typeof patchTurn.id === 'string' && patchTurn.streaming === false
								? patchTurn.id
								: undefined;
						this.#recordThreadEnded(payloadMachine, payloadId, endedTurnId);
						if (Array.isArray(payload.turns)) {
							for (const tr of payload.turns) {
								if (isObject(tr) && typeof tr.id === 'string' && tr.streaming === false) {
									this.#recordThreadEnded(payloadMachine, payloadId, tr.id);
								}
							}
						}
					}
					const prevSummary = this.#threads.find(
						(t) => t.id === payload.id && (!payload.machine || t.machine === payload.machine)
					);
					const wasWorking = prevSummary?.status === 'working';
					if (isObject(payload.patch)) {
						const patch = payload.patch as unknown as ThreadDeltaPatch;
						const { patch: _ignoredPatch, ...rest } = payload;
						void _ignoredPatch;
						const summary = rest as unknown as ThreadSummary;
						this.#applyCompactMutation({
							summary,
							turn: patch.turn,
							queue: Array.isArray(patch.queue) ? patch.queue : [],
							pending_approvals: Array.isArray(patch.pending_approvals)
								? patch.pending_approvals
								: []
						});
						if (
							wasWorking &&
							summary.status !== 'working' &&
							(!summary.machine || summary.machine === this.#activeMachineSlug)
						) {
							void this.refreshPorts({ fresh: true });
							this.#notifyGuestFilesChanged(summary.machine || this.#activeMachineSlug);
						}
					} else if (
						'turns' in payload ||
						'queue' in payload ||
						'pending_approvals' in payload
					) {
						const rawDetail = api.normalizeThreadDetail(payload as unknown as ThreadDetail);
						const existingDetail =
							this.#activeThread &&
							this.#activeThread.id === rawDetail.id &&
							this.#activeThread.machine === rawDetail.machine
								? this.#activeThread
								: this.#splitThread &&
									  this.#splitThread.id === rawDetail.id &&
									  this.#splitThread.machine === rawDetail.machine
									? this.#splitThread
									: workspaceThreadCache.getDetail(rawDetail.machine, rawDetail.id)?.detail;
						const detail = preserveHydratedThreadDetail(rawDetail, existingDetail);
						workspaceThreadCache.setDetail(detail);
						this.#upsertThreadSummary(extractSummary(detail));
						if (detail.id === this.#activeThreadId && detail.machine === this.#activeMachineSlug) {
							this.#setActiveThreadDetail(detail, false);
						}
						if (
							this.#matchesSideThread(detail.machine, detail.id) ||
							this.#isSplitTarget(detail.machine, detail.id)
						) {
							this.#setSplitThreadDetail(detail, false);
						}
						if (
							wasWorking &&
							detail.status !== 'working' &&
							(!detail.machine || detail.machine === this.#activeMachineSlug)
						) {
							void this.refreshPorts({ fresh: true });
							this.#notifyGuestFilesChanged(detail.machine || this.#activeMachineSlug);
						}
					} else {
						const summary = payload as unknown as ThreadSummary;
						this.#upsertThreadSummary(summary);
						if (summary.id === this.#activeThreadId && summary.machine === this.#activeMachineSlug) {
							if (this.#activeThread && this.#activeThread.id === summary.id) {
								const hasOptimisticTurn = this.#activeThread.turns.some((t) =>
									t.id.startsWith('opt-turn-')
								);
								const merged: ThreadDetail = {
									...this.#activeThread,
									...summary,
									// The daemon omits an empty hold; a spread alone keeps the old one.
									hold: summary.hold,
									waiting_background: Boolean(summary.waiting_background)
								};
								this.#setActiveThreadDetail(merged, false);
								if (
									!hasOptimisticTurn &&
									typeof summary.turn_count === 'number' &&
									summary.turn_count !== this.#activeThread.turns.length
								) {
									void this.refreshActiveThread();
								}
							} else {
								void this.refreshActiveThread();
							}
						}
						if (this.#matchesSideThread(summary.machine, summary.id)) {
							if (
								this.#splitThread &&
								this.#splitThread.id === summary.id &&
								this.#splitThread.machine === summary.machine
							) {
								const hasOptimisticTurn = this.#splitThread.turns.some((t) =>
									t.id.startsWith('opt-turn-')
								);
								const merged: ThreadDetail = {
									...this.#splitThread,
									...summary,
									hold: summary.hold,
									waiting_background: Boolean(summary.waiting_background)
								};
								this.#setSplitThreadDetail(merged, false);
								if (
									!hasOptimisticTurn &&
									typeof summary.turn_count === 'number' &&
									summary.turn_count !== this.#splitThread.turns.length
								) {
									void this.refreshSplitThread();
								}
							} else {
								void this.refreshSplitThread();
							}
						}
						if (
							wasWorking &&
							summary.status !== 'working' &&
							(!summary.machine || summary.machine === this.#activeMachineSlug)
						) {
							void this.refreshPorts({ fresh: true });
							this.#notifyGuestFilesChanged(summary.machine || this.#activeMachineSlug);
						}
					}
					const nextSummary = this.#threads.find(
						(t) => t.id === payload.id && (!payload.machine || t.machine === payload.machine)
					);
					if (
						nextSummary &&
						prevSummary?.title !== nextSummary.title &&
						goalsClient.byLead(nextSummary.id, nextSummary.machine)
					) {
						this.#syncGoalGroups();
					}
					this.#chimeIfStopped(
						prevSummary,
						this.#threads.find((t) => t.id === payload.id && t.machine === prevSummary?.machine)
					);
				} else {
					void this.refreshThreads();
					if (!event.thread_id || event.thread_id === this.#activeThreadId) {
						void this.refreshActiveThread();
					}
					if (
						this.#sideThread &&
						(!event.thread_id || event.thread_id === this.#sideThread.threadId)
					) {
						void this.refreshSplitThread();
					}
				}
				break;
			}

			case 'thread.deleted': {
				this.#lastSseThreadEventAt = Date.now();
				this.#flushPendingDeltas();
				const delId = event.thread_id;
				const sseMachine =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug
						? this.#sseMachineSlug
						: undefined;
				const delMachine = sseMachine || event.machine || this.#activeMachineSlug;
				if (delId) {
					this.#threads = this.#threads.filter(
						(t) => !(t.id === delId && (!delMachine || t.machine === delMachine))
					);
					if (delMachine) {
						deskTabs.forget(delMachine, delId);
						workspaceThreadCache.removeThread(delMachine, delId);
						forgetScroll(scrollKey(delMachine, delId));
						pruneLastOpenThread(delMachine, delId);
						this.#noteLiveThreadIndex(delMachine);
					}
					if (this.#activeThreadId === delId && (!delMachine || this.#activeMachineSlug === delMachine)) {
						this.#activeThreadId = undefined;
						this.#activeThread = undefined;
						this.#activeThreadFromCache = false;
					}
					if (
						(this.#sideThread &&
							this.#sideThread.threadId === delId &&
							(!delMachine || this.#sideThread.machine === delMachine)) ||
						(this.#splitThread &&
							this.#splitThread.id === delId &&
							(!delMachine || this.#splitThread.machine === delMachine))
					) {
						this.#clearSplitThreadState();
						if (this.#inspectorMode === 'thread') {
							this.inspectorMode = null;
						}
					}
				}
				break;
			}

			// An agent put something beside a thread, or you looked at it: a count, never a move.
			case 'desk.updated': {
				const deskMachine = event.machine || this.#activeMachineSlug;
				const counts = event.payload as { unseen?: number } | undefined;
				if (deskMachine && event.thread_id) {
					deskTabs.noteStaged(deskMachine, event.thread_id, Number(counts?.unseen) || 0);
				}
				break;
			}

			case 'thread.delta': {
				this.#lastSseThreadEventAt = Date.now();
				this.#enqueueThreadDelta(event);
				break;
			}

			case 'resync.required': {
				this.#flushPendingDeltas();
				void this.#reconcileAll();
				break;
			}

			case 'daemon.restarting': {
				this.#flushPendingDeltas();
				// The guest daemon is hot-swapping; EventSource will reconnect and
				// trigger #reconcileAll() automatically.
				break;
			}

			case 'approval.updated': {
				this.#lastSseThreadEventAt = Date.now();
				if (isObject(event.payload) && typeof event.payload.id === 'string') {
					const rawApproval = event.payload as unknown as PendingApproval;
					const sseMachine =
						this.#usesCloudMachineSemantics() && this.#sseMachineSlug
							? this.#sseMachineSlug
							: undefined;
					const approval = sseMachine ? { ...rawApproval, machine: sseMachine } : rawApproval;
					this.#applyApprovalUpdate(approval);
					if (!approval.parent_managed) {
						void this.refreshFleet({ passive: true });
					}
				} else {
					void this.refreshFleet({ passive: true });
					void this.refreshThreads();
					if (!event.machine || event.machine === this.#activeMachineSlug) {
						void this.refreshGovernance();
					}
				}
				break;
			}

			case 'governance.updated': {
				if (event.machine && event.machine !== this.#activeMachineSlug) break;
				if (
					isObject(event.payload) &&
					('connectors' in event.payload || 'pending_approvals' in event.payload)
				) {
					this.#governance = api.normalizeGovernance(
						event.payload as unknown as MachineGovernance
					);
				} else {
					void this.refreshGovernance();
				}
				break;
			}

			case 'git.updated': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				this.#scheduleGitRefresh();
				break;
			}

			case 'ports.updated': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				if (isObject(event.payload) && Array.isArray(event.payload.ports)) {
					this.#applyPorts(event.payload.ports as ListeningPort[]);
				} else if (Array.isArray(event.payload)) {
					this.#applyPorts(event.payload as ListeningPort[]);
				} else {
					void this.refreshPorts({ fresh: true });
				}
				break;
			}

			case 'terminals.updated': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				if (isObject(event.payload) && Array.isArray(event.payload.windows)) {
					this.#setTerminals(event.payload.windows as TerminalWindow[]);
					this.#applyTerminalSelection(this.#terminals);
				}
				break;
			}

			case 'relay.message': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				if (isObject(event.payload) && typeof event.payload.id === 'string') {
					const incoming = event.payload as unknown as RelayMessage;
					if (this.#relayData) {
						this.#relayData = {
							...this.#relayData,
							messages: upsertRelayMessage(this.#relayData.messages, incoming)
						};
					} else {
						void this.refreshRelay();
					}
				} else {
					void this.refreshRelay();
				}
				break;
			}

			case 'relay.delivery': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				if (isObject(event.payload) && typeof event.payload.id === 'string') {
					if (this.#relayData) {
						const status =
							typeof event.payload.status === 'string'
								? (event.payload.status as RelayMessageStatus)
								: undefined;
						const recipientId =
							typeof event.payload.recipient_id === 'string'
								? event.payload.recipient_id
								: undefined;
						const reason =
							typeof event.payload.reason === 'string' ? event.payload.reason : undefined;
						const nextMessages = applyRelayDeliveryUpdate(this.#relayData.messages, {
							id: event.payload.id,
							recipient_id: recipientId,
							status,
							reason
						});
						this.#relayData = {
							...this.#relayData,
							messages: nextMessages
						};
					} else {
						void this.refreshRelay();
					}
				}
				break;
			}

			case 'agents.updated': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				void this.refreshAgents({ machine: this.#activeMachineSlug, force: true });
				break;
			}

			case 'agent_login.updated': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				agentLogins.noteEvent(event, this.#activeMachineSlug);
				const payload = isObject(event.payload) ? event.payload : undefined;
				if (payload?.login === 'logged_in' || payload?.attempt_state === 'done') {
					void this.refreshAgents({ machine: this.#activeMachineSlug, force: true });
				}
				break;
			}

			case 'usage.updated': {
				// A hosted stream comes from one guest daemon, which knows itself by
				// another name: the list belongs to the machine the stream is for.
				const hosted = this.#usesCloudMachineSemantics() && this.#sseMachineSlug;
				usageAccounts.noteEvent(
					hosted ? { ...event, machine: this.#sseMachineSlug } : event,
					this.#activeMachineSlug
				);
				break;
			}

			case 'goal.updated': {
				const goal = api.normalizeGoal(event.payload, this.#goalEventMachine(event));
				if (goal && goal.machine && goalsClient.apply(goal)) this.#syncGoalGroups();
				break;
			}

			case 'goal.removed': {
				const payload = isObject(event.payload) ? event.payload : {};
				const lead = typeof payload.lead_thread_id === 'string' ? payload.lead_thread_id : '';
				const machine =
					this.#goalEventMachine(event) ||
					(typeof payload.machine === 'string' ? payload.machine : '');
				if (!lead || !machine) break;
				this.#dropGoal(machine, lead);
				break;
			}

			case 'relay.peers':
			case 'relay.updated': {
				const hostedStreamMatch =
					this.#usesCloudMachineSemantics() && this.#sseMachineSlug === this.#activeMachineSlug;
				if (!hostedStreamMatch && event.machine && event.machine !== this.#activeMachineSlug) break;
				void this.refreshRelay();
				break;
			}
		}
	}

	#mergeCompactMutationIntoDetail(
		target: ThreadDetail,
		compact: CompactMutationResponse,
		opts?: { optimisticTurnId?: string; optimisticQueueId?: string }
	): { merged: ThreadDetail; needsFullRefresh: boolean } {
		const summary = compact.summary;
		const targetMachine = summary.machine || target.machine;
		const nextTurns = Array.isArray(target.turns) ? [...target.turns] : [];
		let needsFullRefresh = false;

		// The daemon started no turn for this message (it queued it): the turn
		// drawn ahead of the answer goes, and the thread is read again.
		if (!compact.turn && opts?.optimisticTurnId) {
			const ghost = nextTurns.findIndex((t) => t.id === opts.optimisticTurnId);
			if (ghost >= 0) {
				nextTurns.splice(ghost, 1);
				needsFullRefresh = true;
			}
		}

		if (compact.turn) {
			const incoming = api.normalizeTurn(compact.turn);
			let idx = nextTurns.findIndex((t) => t.id === incoming.id);
			if (idx < 0 && opts?.optimisticTurnId) {
				idx = nextTurns.findIndex((t) => t.id === opts.optimisticTurnId);
			}
			if (idx < 0) {
				const last = nextTurns[nextTurns.length - 1];
				if (last && last.id.startsWith('opt-turn-')) {
					idx = nextTurns.length - 1;
				}
			}
			if (idx >= 0) {
				nextTurns[idx] = mergeLiveTurnState(targetMachine, incoming, nextTurns[idx]);
			} else if (incoming.index >= 0 && incoming.index < nextTurns.length) {
				nextTurns[incoming.index] = mergeLiveTurnState(
					targetMachine,
					incoming,
					nextTurns[incoming.index]
				);
			} else if (incoming.index === nextTurns.length) {
				nextTurns.push(mergeLiveTurnState(targetMachine, incoming, undefined));
			} else {
				needsFullRefresh = true;
			}
			// When a new streaming turn is appended (e.g. live-injected follow-up
			// while waiting on background subagents), mark earlier streaming turns
			// non-streaming while preserving their running background subagent steps.
			if (incoming.streaming && nextTurns.length > 1) {
				const incomingPos = nextTurns.findIndex((t) => t.id === incoming.id);
				if (incomingPos > 0) {
					for (let i = 0; i < incomingPos; i++) {
						if (nextTurns[i].streaming) {
							nextTurns[i] = { ...nextTurns[i], streaming: false };
						}
					}
				}
			}
		}

		if (
			!needsFullRefresh &&
			typeof summary.turn_count === 'number' &&
			summary.turn_count !== nextTurns.length
		) {
			needsFullRefresh = true;
		}

		let nextQueue = Array.isArray(target.queue) ? target.queue : [];
		if (compact.queue !== undefined) {
			nextQueue = preserveHydratedQueue(
				targetMachine,
				compact.queue.map(api.normalizeQueuedMessage),
				nextQueue
			);
		} else if (opts?.optimisticQueueId) {
			nextQueue = nextQueue.filter((q) => q.id !== opts.optimisticQueueId);
		}

		const nextApprovals =
			compact.pending_approvals !== undefined
				? compact.pending_approvals
				: Array.isArray(target.pending_approvals)
					? target.pending_approvals
					: [];

		const merged: ThreadDetail = {
			...target,
			...summary,
			hold: summary.hold,
			waiting_background: Boolean(summary.waiting_background),
			turns: nextTurns,
			queue: nextQueue,
			pending_approvals: nextApprovals
		};
		return { merged, needsFullRefresh };
	}

	#applyCompactMutation(
		compact: CompactMutationResponse,
		opts?: { optimisticTurnId?: string; optimisticQueueId?: string }
	): void {
		const summary = compact.summary;
		this.#upsertThreadSummary(summary);

		const active = this.#activeThread;
		const isActive =
			Boolean(active) &&
			active!.id === summary.id &&
			(!summary.machine || active!.machine === summary.machine);

		const split = this.#splitThread;
		const isSplit =
			Boolean(split) &&
			split!.id === summary.id &&
			(!summary.machine || split!.machine === summary.machine);

		const matchesSide = Boolean(
			this.#sideThread &&
				this.#sideThread.threadId === summary.id &&
				(!summary.machine || this.#sideThread.machine === summary.machine)
		);

		if (isActive && active) {
			const { merged, needsFullRefresh } = this.#mergeCompactMutationIntoDetail(active, compact, opts);
			this.#setActiveThreadDetail(merged, false);
			if (needsFullRefresh) {
				void this.refreshActiveThread();
			}
		} else if (
			summary.id === this.#activeThreadId &&
			(!summary.machine || summary.machine === this.#activeMachineSlug) &&
			!this.#draftNewThread
		) {
			void this.refreshActiveThread();
		}

		if (isSplit && split) {
			const { merged, needsFullRefresh } = this.#mergeCompactMutationIntoDetail(split, compact, opts);
			this.#setSplitThreadDetail(merged, false);
			if (needsFullRefresh) {
				void this.refreshSplitThread();
			}
		} else if (matchesSide) {
			void this.refreshSplitThread();
		}

		if (!isActive && !isSplit && summary.machine) {
			const cached = workspaceThreadCache.getDetail(summary.machine, summary.id)?.detail;
			if (cached) {
				const { merged } = this.#mergeCompactMutationIntoDetail(cached, compact, opts);
				workspaceThreadCache.setDetail(merged);
			}
		}
	}

	#applyMutationResult(
		res: api.ThreadMutationResult,
		opts?: { optimisticTurnId?: string; optimisticQueueId?: string }
	): ThreadSummary {
		if (res.compact) {
			this.#applyCompactMutation(res.compact, opts);
			const { summary, turn_id, step } = res.compact;
			if (step && turn_id) {
				// The event stream brings the same step, and its id keeps it single.
				this.#enqueueThreadDelta({
					type: 'thread.delta',
					machine: summary.machine,
					thread_id: summary.id,
					turn_id,
					step
				});
			}
			return summary;
		}
		this.#commitThreadDetail(res.thread);
		return extractSummary(res.thread);
	}

	#recordThreadEnded(machine: string, threadId: string, turnId?: string): void {
		if (!threadId) return;
		const now = Date.now();
		this.#recentlyEndedTurns.set(`${machine}::${threadId}`, now);
		if (turnId) {
			this.#recentlyEndedTurns.set(`${machine}::${threadId}::${turnId}`, now);
		}
		if (this.#recentlyEndedTurns.size > 160) {
			const cutoff = now - 60_000;
			for (const [k, ts] of this.#recentlyEndedTurns) {
				if (ts < cutoff || this.#recentlyEndedTurns.size > 120) {
					this.#recentlyEndedTurns.delete(k);
				}
			}
		}
	}

	#clearThreadEnded(machine: string, threadId: string): void {
		if (!threadId) return;
		this.#recentlyEndedTurns.delete(`${machine}::${threadId}`);
	}

	#isStaleDeltaForBackground(machine: string, threadId: string, turnId?: string): boolean {
		const now = Date.now();
		if (turnId) {
			const turnEndedAt = this.#recentlyEndedTurns.get(`${machine}::${threadId}::${turnId}`);
			if (turnEndedAt !== undefined && now - turnEndedAt < 60_000) {
				return true;
			}
		}
		const threadEndedAt = this.#recentlyEndedTurns.get(`${machine}::${threadId}`);
		if (threadEndedAt !== undefined && now - threadEndedAt < 5_000 && !turnId) {
			return true;
		}
		return false;
	}

	#applyThreadDelta(event: WorkspaceEvent): void {
		const matchesThread = (t: ThreadDetail | undefined): t is ThreadDetail => {
			if (!t) return false;
			if (event.thread_id && event.thread_id !== t.id) return false;
			if (
				event.machine &&
				t.machine &&
				event.machine !== t.machine &&
				!(this.#usesCloudMachineSemantics() && this.#sseMachineSlug === t.machine)
			) {
				return false;
			}
			return true;
		};
		const activeMatches = matchesThread(this.#activeThread);
		const splitMatches =
			matchesThread(this.#splitThread) && this.#splitThread !== this.#activeThread;

		if (!activeMatches && !splitMatches) {
			// Buffer early deltas arriving during POST /threads flight while activeThreadId is optimistic.
			this.#bufferEarlyThreadDelta(event);
			// Update summary status to working if we got a live delta for a background thread,
			// but never clobber needs_you/settled threads or flip an already-ended turn back to working.
			if (event.thread_id) {
				const idx = this.#threads.findIndex(
					(t) =>
						t.id === event.thread_id &&
						(!event.machine ||
							t.machine === event.machine ||
							(this.#usesCloudMachineSemantics() && this.#sseMachineSlug === t.machine))
				);
				if (idx >= 0) {
					const cur = this.#threads[idx];
					if (
						!cur.settled &&
						cur.status !== 'working' &&
						cur.status !== 'needs_you' &&
						cur.bucket !== 'needs_you' &&
						!this.#isStaleDeltaForBackground(cur.machine, cur.id, event.turn_id)
					) {
						this.#upsertThreadSummary({
							...cur,
							status: 'working',
							bucket: 'active'
						});
						this.#syncFleetPollTimer();
					}
				}
			}
			return;
		}

		if (activeMatches && this.#activeThread) {
			this.#applyThreadDeltaToDetail(this.#activeThread, event);
		}
		if (splitMatches && this.#splitThread) {
			this.#applyThreadDeltaToDetail(this.#splitThread, event);
		}
	}

	#applyThreadDeltaToDetail(thread: ThreadDetail, event: WorkspaceEvent): void {
		if (!Array.isArray(thread.turns)) {
			thread.turns = [];
		}

		let turn: Turn | undefined;
		let isPriorBgSubagentUpdate = false;
		if (event.turn_id) {
			const matchedIdx = thread.turns.findIndex((t) => t.id === event.turn_id);
			if (matchedIdx >= 0) {
				turn = thread.turns[matchedIdx];
				// Ignore late buffered deltas for a turn that has already stopped,
				// completed, or been superseded by a newer turn (e.g. optimistic steer),
				// EXCEPT background subagent step/substep updates belonging to an earlier
				// turn while the same live process is still working on a live-injected turn.
				if (!turn.streaming || matchedIdx !== thread.turns.length - 1) {
					const targetSubagentStepId = event.parent_step_id
						? event.parent_step_id
						: event.step?.kind === 'subagent'
							? event.step.id
							: undefined;
					isPriorBgSubagentUpdate =
						thread.status === 'working' &&
						Boolean(targetSubagentStepId) &&
						Array.isArray(turn.steps) &&
						turn.steps.some((s) => s.id === targetSubagentStepId && s.kind === 'subagent');
					if (!isPriorBgSubagentUpdate) {
						return;
					}
				}
			}
		}
		if (!turn) {
			const last = thread.turns[thread.turns.length - 1];
			if (last && (last.streaming || !event.turn_id)) {
				if (event.turn_id && last.id.startsWith('opt-turn-')) {
					last.id = event.turn_id;
				}
				turn = last;
			} else if (event.turn_id) {
				const created: Turn = {
					id: event.turn_id,
					index: thread.turns.length,
					prompt: '',
					created_at: nowIsoString(),
					steps: [],
					assistant_md: '',
					streaming: true,
					edited_files: [],
					context_tokens: 0,
					output_tokens: 0
				};
				thread.turns = [...thread.turns, created];
				turn = thread.turns[thread.turns.length - 1];
			}
		}

		if (!turn) return;
		if (!Array.isArray(turn.steps)) turn.steps = [];
		if (!Array.isArray(turn.edited_files)) turn.edited_files = [];
		if (!Array.isArray(turn.blocks)) {
			const seeded = [];
			for (const s of turn.steps) {
				seeded.push({ kind: 'step' as const, step_id: s.id });
			}
			if (turn.assistant_md) {
				seeded.push({ kind: 'text' as const, text: turn.assistant_md });
			}
			turn.blocks = seeded;
		}

		if (!isPriorBgSubagentUpdate) {
			turn.streaming = true;
		}
		if (typeof event.delta === 'string' && event.delta.length > 0) {
			turn.assistant_md = (turn.assistant_md ?? '') + event.delta;
			const prevBlocks = turn.blocks;
			const lastBlock = prevBlocks[prevBlocks.length - 1];
			if (lastBlock && lastBlock.kind === 'text') {
				const nextBlocks = [...prevBlocks];
				nextBlocks[nextBlocks.length - 1] = {
					...lastBlock,
					text: (lastBlock.text ?? '') + event.delta
				};
				turn.blocks = nextBlocks;
			} else {
				turn.blocks = [...prevBlocks, { kind: 'text', text: event.delta }];
			}
		}
		if (event.step) {
			const incoming: ToolStep = api.normalizeToolStep(event.step);
			if (event.parent_step_id) {
				const parentIdx = turn.steps.findIndex((s) => s.id === event.parent_step_id);
				if (parentIdx >= 0) {
					const parent = turn.steps[parentIdx];
					const subs = Array.isArray(parent.substeps) ? [...parent.substeps] : [];
					const subIdx = subs.findIndex((s) => s.id === incoming.id);
					if (subIdx >= 0) {
						subs[subIdx] = incoming;
					} else {
						subs.push(incoming);
					}
					const nextSteps = [...turn.steps];
					nextSteps[parentIdx] = { ...parent, substeps: subs };
					turn.steps = nextSteps;
				}
			} else {
				const stepIdx = turn.steps.findIndex((s) => s.id === incoming.id);
				if (stepIdx >= 0) {
					const prev = turn.steps[stepIdx];
					const nextSteps = [...turn.steps];
					nextSteps[stepIdx] = {
						...incoming,
						substeps:
							incoming.substeps && incoming.substeps.length > 0
								? incoming.substeps
								: prev.substeps
					};
					turn.steps = nextSteps;
				} else {
					turn.steps = [...turn.steps, incoming];
					turn.blocks = [...turn.blocks, { kind: 'step', step_id: incoming.id }];
				}
			}
			if (
				incoming.file_path &&
				(incoming.kind === 'edit' || incoming.kind === 'write') &&
				!turn.edited_files.includes(incoming.file_path)
			) {
				turn.edited_files = [...turn.edited_files, incoming.file_path];
			}
		}

		if (event.step_delta) {
			const sd =
				typeof event.step_delta === 'string'
					? {
							step_id: event.step_id ?? '',
							parent_step_id: event.parent_step_id,
							field: 'output' as const,
							text: event.step_delta,
							append: true
						}
					: event.step_delta;
			if (sd.step_id) {
				const applyTo = (step: ToolStep): ToolStep => {
					const prevVal = step[sd.field] ?? '';
					const nextVal = sd.append ? `${prevVal}${sd.text}` : sd.text;
					return { ...step, [sd.field]: nextVal };
				};
				if (sd.parent_step_id) {
					const parentIdx = turn.steps.findIndex((s) => s.id === sd.parent_step_id);
					if (parentIdx >= 0) {
						const parent = turn.steps[parentIdx];
						const subs = Array.isArray(parent.substeps) ? [...parent.substeps] : [];
						const subIdx = subs.findIndex((s) => s.id === sd.step_id);
						if (subIdx >= 0) {
							subs[subIdx] = applyTo(subs[subIdx]);
							const nextSteps = [...turn.steps];
							nextSteps[parentIdx] = { ...parent, substeps: subs };
							turn.steps = nextSteps;
						}
					}
				} else {
					const stepIdx = turn.steps.findIndex((s) => s.id === sd.step_id);
					if (stepIdx >= 0) {
						const nextSteps = [...turn.steps];
						nextSteps[stepIdx] = applyTo(nextSteps[stepIdx]);
						turn.steps = nextSteps;
					}
				}
			}
		}

		const prevStatus = thread.status;
		const prevBucket = thread.bucket;
		const hasPendingApproval =
			Array.isArray(thread.pending_approvals) &&
			thread.pending_approvals.some((a) => a.status === 'pending');
		if (!(prevStatus === 'needs_you' && hasPendingApproval)) {
			thread.status = 'working';
			thread.bucket = 'active';
		}
		thread.updated_at = nowIsoString();
		workspaceThreadCache.setDetail(thread, { persistPreview: false });
		const now = Date.now();
		if (
			prevStatus !== thread.status ||
			prevBucket !== thread.bucket ||
			now - this.#lastDeltaSummarySyncAt >= 2000
		) {
			this.#lastDeltaSummarySyncAt = now;
			this.#upsertThreadSummary(extractSummary(thread));
		}
	}

	#patchApprovalOnThread(thread: ThreadDetail, approval: PendingApproval): void {
		const pending = Array.isArray(thread.pending_approvals) ? thread.pending_approvals : [];
		const idx = pending.findIndex((a) => a.id === approval.id);
		if (idx >= 0) {
			const next = [...pending];
			next[idx] = approval;
			thread.pending_approvals = next;
		} else if (approval.status === 'pending') {
			thread.pending_approvals = [...pending, approval];
		} else {
			thread.pending_approvals = pending;
		}
		const turns = Array.isArray(thread.turns) ? thread.turns : [];
		for (const turn of turns) {
			if (turn.approval && turn.approval.id === approval.id) {
				turn.approval = approval;
			}
			if (Array.isArray(turn.approvals) && turn.approvals.length > 0) {
				const apIdx = turn.approvals.findIndex((a) => a.id === approval.id);
				if (apIdx >= 0) {
					const nextApprovals = [...turn.approvals];
					nextApprovals[apIdx] = approval;
					turn.approvals = nextApprovals;
				}
			}
		}
	}

	#applyApprovalUpdate(approval: PendingApproval): void {
		if (
			this.#activeThread &&
			this.#activeThread.id === approval.thread_id &&
			(!approval.machine ||
				!this.#activeThread.machine ||
				this.#activeThread.machine === approval.machine)
		) {
			this.#patchApprovalOnThread(this.#activeThread, approval);
		}
		if (
			this.#splitThread &&
			this.#splitThread !== this.#activeThread &&
			this.#splitThread.id === approval.thread_id &&
			(!approval.machine ||
				!this.#splitThread.machine ||
				this.#splitThread.machine === approval.machine)
		) {
			this.#patchApprovalOnThread(this.#splitThread, approval);
		}

		if (this.#governance && this.#governance.machine === approval.machine) {
			const pending = Array.isArray(this.#governance.pending_approvals)
				? this.#governance.pending_approvals
				: [];
			if (approval.parent_managed) {
				const filtered = pending.filter((a) => a.id !== approval.id);
				if (filtered.length !== pending.length) {
					this.#governance = { ...this.#governance, pending_approvals: filtered };
				}
			} else {
				const idx = pending.findIndex((a) => a.id === approval.id);
				let next = pending;
				if (idx >= 0) {
					next = [...pending];
					next[idx] = approval;
				} else if (approval.status === 'pending') {
					next = [...pending, approval];
				}
				this.#governance = {
					...this.#governance,
					pending_approvals: next
				};
			}
		}

		if (approval.status === 'pending' && !approval.parent_managed) {
			const idx = this.#fleetPendingApprovals.findIndex((a) => a.id === approval.id);
			if (idx >= 0) {
				const next = [...this.#fleetPendingApprovals];
				next[idx] = approval;
				this.#fleetPendingApprovals = next;
			} else {
				this.#fleetPendingApprovals = [...this.#fleetPendingApprovals, approval];
			}
		} else {
			this.#fleetPendingApprovals = this.#fleetPendingApprovals.filter(
				(a) => a.id !== approval.id
			);
		}

		// Keep machine badge counts immediately consistent with pending approvals.
		if (approval.machine) {
			const remaining = this.allPendingApprovals.filter((a) => a.machine === approval.machine).length;
			this.#machines = this.#machines.map((m) =>
				m.slug === approval.machine ? { ...m, pending_approvals: remaining } : m
			);
		}
		this.#syncFleetPollTimer();
	}

	/** Plays the chime when a subscribed thread stops working, unless the owner stopped it. */
	#chimeIfStopped(prev: ThreadSummary | undefined, next: ThreadSummary | undefined): void {
		if (!next || !subscribedThreadStopped(prev, next)) return;
		const cancelled = this.#cancelledByOwner;
		if (
			cancelled &&
			cancelled.id === next.id &&
			cancelled.machine === next.machine &&
			Date.now() - cancelled.at < 10_000
		) {
			return;
		}
		playChime();
	}

	#upsertThreadSummary(summary: ThreadSummary): void {
		workspaceThreadCache.upsertSummary(summary);
		this.#noteLiveThreadIndex(summary.machine);
		const idx = this.#threads.findIndex(
			(t) => t.id === summary.id && t.machine === summary.machine
		);
		if (idx >= 0) {
			const next = [...this.#threads];
			next[idx] = summary;
			this.#threads = sortThreads(next, this.#activeThreadId);
		} else {
			this.#threads = sortThreads([summary, ...this.#threads], this.#activeThreadId);
		}
		this.#syncFleetPollTimer();
	}

	#upsertMachine(machine: Machine): void {
		const idx = this.#machines.findIndex((m) => m.slug === machine.slug);
		if (idx >= 0) {
			const next = [...this.#machines];
			next[idx] = machine;
			this.#machines = next;
		} else {
			this.#machines = [...this.#machines, machine];
		}
		if (!isMachineReachable(machine)) {
			this.#dropQueriedMachine(machine.slug);
		}
	}

	#pickDefaultPort(ports: ListeningPort[]): ListeningPort | undefined {
		return pickPreferredPreviewPort(ports, workspaceSelfPort());
	}

	#applyPorts(ports: ListeningPort[]): void {
		const safePorts = Array.isArray(ports) ? ports : [];
		this.#ports = safePorts;
		if (this.#activeMachineSlug) {
			this.#patchResourceCache(this.#activeMachineSlug, { ports: safePorts });
		}
		const selfPort = isBrowser() && window.location.port ? Number(window.location.port) : 0;
		const previewableCount = countRunningApps(safePorts, selfPort);
		if (this.#usesCloudMachineSemantics() && this.#activeMachineSlug) {
			const idx = this.#machines.findIndex((m) => m.slug === this.#activeMachineSlug);
			if (idx >= 0 && this.#machines[idx].active_ports !== previewableCount) {
				const next = [...this.#machines];
				next[idx] = { ...next[idx], active_ports: previewableCount };
				this.#machines = next;
			}
		}
		const target = this.#previewTarget;
		const preferred = this.#pickDefaultPort(safePorts);
		if (target.kind === 'port') {
			const current = safePorts.find((p) => p.port === target.port);
			if (!current) {
				if (!this.#previewPortUserPicked) {
					if (preferred) {
						this.#previewTarget = { kind: 'port', port: preferred.port };
					} else {
						this.#previewTarget = { kind: 'browser' };
					}
				}
			} else if (
				!this.#previewPortUserPicked &&
				!current.http_ok &&
				preferred &&
				preferred.http_ok &&
				preferred.port !== current.port
			) {
				this.#previewTarget = { kind: 'port', port: preferred.port };
			}
		} else if (
			target.kind === 'browser' &&
			preferred &&
			(!this.#initialized || this.#inspectorMode === 'preview')
		) {
			this.#previewTarget = { kind: 'port', port: preferred.port };
		}
	}

	#scheduleGitRefresh(): void {
		if (this.#gitRefreshTimer !== null) {
			clearTimeout(this.#gitRefreshTimer);
		}
		this.#gitRefreshTimer = setTimeout(() => {
			this.#gitRefreshTimer = null;
			void this.refreshGit(this.#activeWorktreeOverride);
		}, 250);
	}

	#patchResourceCache(machine: string, patch: Partial<CachedMachineResources>): void {
		const prev = this.#resourceCache.get(machine);
		this.#resourceCache.set(machine, {
			...(prev ?? { fetchedAt: Date.now() }),
			...patch
		});
		if (patch.agents !== undefined) {
			this.#resourceCacheVersion += 1;
		}
		while (this.#resourceCache.size > 16) {
			const oldest = this.#resourceCache.keys().next().value;
			if (!oldest || oldest === machine) break;
			this.#resourceCache.delete(oldest);
		}
	}

	#applyGitSelection(gitRes: GitState | undefined): void {
		if (gitRes && gitRes.files.length > 0) {
			if (
				!this.#selectedDiffPath ||
				!gitRes.files.some((f) => f.path === this.#selectedDiffPath)
			) {
				const firstTracked = gitRes.files.find((f) => f.status !== 'U');
				this.#selectedDiffPath = (firstTracked ?? gitRes.files[0]).path;
			}
		} else {
			this.#selectedDiffPath = null;
		}
	}

	/**
	 * The list of the active machine. The cache follows it: opening a thread puts the
	 * cached list back, and one without the newest window takes that terminal away.
	 */
	#setTerminals(windows: TerminalWindow[]): void {
		this.#terminals = windows;
		if (this.#resourceCache.has(this.#activeMachineSlug)) {
			this.#patchResourceCache(this.#activeMachineSlug, { terminals: windows });
		}
	}

	#applyTerminalSelection(windows: TerminalWindow[]): void {
		if (
			windows.length > 0 &&
			(!this.#activeTerminalId || !windows.some((w) => w.id === this.#activeTerminalId))
		) {
			this.#activeTerminalId = windows.find((w) => w.active)?.id ?? windows[0].id;
		}
	}

	async #loadMachineResources(
		machine: string,
		worktree?: string,
		opts?: { force?: boolean }
	): Promise<void> {
		const seq = ++this.#machineLoadSeq;
		const userSeqAtStart = this.#defaultModelUserSeq;
		const machineObj = this.#machines.find((m) => m.slug === machine);
		const cached = this.#resourceCache.get(machine);

		this.#applyLocalDefaultModel(machine);

		// In hosted/cloud mode, never fire failing guest requests against stopped/paused/frozen machines.
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(machineObj)) {
			if (this.#workspaceUnavailable?.slug === machine) {
				this.#workspaceUnavailable = null;
			}
			// Scope agents/commands to this machine (never leak another machine's model catalog).
			this.#agents = cached?.agents ?? [];
			this.#slashCommands = cached?.slashCommands ?? [];
			this.#gitState = undefined;
			this.#gitBranches = undefined;
			this.#ports = [];
			this.#terminals = [];
			this.#preferences = undefined;
			this.#selectedDiffPath = null;
			this.#activeTerminalId = null;
			this.#governance = cached?.governance;
			const govRes = await api.getGovernance(machine).catch(() => undefined);
			if (seq !== this.#machineLoadSeq || machine !== this.#activeMachineSlug) return;
			if (govRes) {
				this.#governance = govRes;
				this.#patchResourceCache(machine, { governance: govRes });
			}
			return;
		}

		// Login state moves without this tab (a login over SSH, a revoked token), so it
		// is asked for outside the resource cache's window; the list has its own.
		void agentLogins.refresh(machine, { force: opts?.force });
		void usageAccounts.load(machine, { force: opts?.force });

		// Hydrate synchronously from per-machine SWR cache so switching machines feels instant.
		if (cached) {
			if (cached.agents) this.#agents = cached.agents;
			if (cached.slashCommands) this.#slashCommands = cached.slashCommands;
			if (cached.gitState && (!worktree || cached.worktree === worktree)) {
				this.#gitState = cached.gitState;
				this.#applyGitSelection(cached.gitState);
			}
			if (cached.ports) this.#applyPorts(cached.ports);
			if (cached.governance) this.#governance = cached.governance;
			if (cached.preferences) {
				this.#preferences = cached.preferences;
				this.#applyServerDefaultModel(machine, cached.preferences);
			}
			if (cached.terminals) {
				this.#terminals = cached.terminals;
				this.#applyTerminalSelection(cached.terminals);
			}
			if (
				!opts?.force &&
				Date.now() - cached.fetchedAt < MACHINE_RESOURCE_TTL_MS &&
				(!worktree || cached.worktree === worktree)
			) {
				return;
			}
		} else {
			// Avoid leaking another machine's agents/git/ports before this machine answers.
			this.#agents = [];
			this.#slashCommands = [];
			this.#gitState = undefined;
			this.#gitBranches = undefined;
			this.#ports = [];
			this.#terminals = [];
			this.#preferences = undefined;
		}

		const isCurrent = () => seq === this.#machineLoadSeq && machine === this.#activeMachineSlug;
		let unavailableErr: api.WorkspaceApiError | undefined;
		const captureUnavailable =
			<T>(fallback: T) =>
			(err: unknown): T => {
				if (api.isWorkspaceUnavailableError(err) && !unavailableErr) {
					unavailableErr = err;
					if (isCurrent()) {
						this.#noteGuestError(machine, err);
					}
				}
				return fallback;
			};

		// Update each resource slice as soon as its own promise settles (never block on GET /agents).
		const agentsP = api
			.getAgents(machine)
			.then((res) => {
				this.#agentsFetchedAtByMachine[machine] = Date.now();
				this.#patchResourceCache(machine, { agents: res.agents });
				if (isCurrent()) {
					this.#agents = res.agents;
					if (this.#hasDegradedAgents(res.agents)) {
						this.#scheduleDegradedAgentsRetry(machine);
					} else if (this.#degradedAgentsRetryMachine === machine) {
						this.#clearDegradedAgentsRetry();
					}
				}
				return res;
			})
			.catch(captureUnavailable(undefined));

		const activeAgent = (!this.#draftNewThread ? this.#activeThread?.agent : undefined) ?? this.draftAgent;
		const cmdCacheKey = `${machine}\0${worktree ?? ''}\0${activeAgent}`;
		const commandsP = api
			.getCommands(machine, worktree, activeAgent)
			.then((res) => {
				this.#patchResourceCache(machine, { slashCommands: res.commands });
				this.#storeCommandsCache(cmdCacheKey, res.commands);
				if (isCurrent()) this.#slashCommands = res.commands;
				return res;
			})
			.catch(() => ({ commands: [] as SlashCommandOption[] }));

		const gitSeq = ++this.#gitRefreshSeq;
		const gitP = api
			.getGitState(machine, worktree)
			.then((res) => {
				this.#patchResourceCache(machine, { gitState: res, worktree });
				if (isCurrent() && gitSeq === this.#gitRefreshSeq) {
					this.#gitState = res;
					this.#applyGitSelection(res);
					void this.refreshGitBranches(worktree ?? res.active_worktree);
				}
				return res;
			})
			.catch(captureUnavailable(undefined));

		const portsP = api
			.getPorts(machine)
			.then((res) => {
				this.#patchResourceCache(machine, { ports: res.ports });
				if (isCurrent()) this.#applyPorts(res.ports);
				return res;
			})
			.catch(captureUnavailable({ ports: [] as ListeningPort[] }));

		const govP = api
			.getGovernance(machine)
			.then((res) => {
				this.#patchResourceCache(machine, { governance: res });
				if (isCurrent()) this.#governance = res;
				return res;
			})
			.catch(() => undefined);

		const termsP = api
			.getTerminals(machine)
			.then((res) => {
				this.#patchResourceCache(machine, { terminals: res.windows });
				if (isCurrent()) {
					this.#terminals = res.windows;
					this.#applyTerminalSelection(res.windows);
				}
				return res;
			})
			.catch(captureUnavailable({ windows: [] as TerminalWindow[] }));

		const prefsP = api
			.getPreferences(machine)
			.then((res) => {
				// A pick made while this GET was in flight already wrote the
				// newer default to the cache; keep that default while still
				// accepting non-model fields from the server response.
				if (this.#defaultModelUserSeq !== userSeqAtStart) {
					const cur =
						this.#resourceCache.get(machine)?.preferences ??
						(isCurrent() ? this.#preferences : undefined);
					const merged: MachinePreferences = cur
						? {
								...res,
								default_agent: cur.default_agent ?? res.default_agent,
								default_model: cur.default_model ?? res.default_model,
								default_effort: cur.default_effort ?? res.default_effort,
								agent_defaults: {
									...(res.agent_defaults ?? {}),
									...(cur.agent_defaults ?? {})
								}
							}
						: res;
					this.#patchResourceCache(machine, { preferences: merged });
					if (isCurrent()) this.#preferences = merged;
					return merged;
				}
				this.#patchResourceCache(machine, { preferences: res });
				if (isCurrent()) {
					this.#preferences = res;
					const prevAgent = this.draftAgent;
					const applied = this.#applyServerDefaultModel(machine, res);
					if (applied && this.#draftNewThread && this.draftAgent !== prevAgent) {
						void this.refreshCommandsForAgent(this.draftAgent, worktree);
					}
				}
				return res;
			})
			.catch(captureUnavailable(undefined));

		const [, , , , govRes] = await Promise.all([
			agentsP,
			commandsP,
			gitP,
			portsP,
			govP,
			termsP,
			prefsP
		]);

		if (!isCurrent()) return;

		if (unavailableErr) {
			this.#noteGuestError(machine, unavailableErr);
			this.#governance = govRes;
			this.#gitState = undefined;
			this.#gitBranches = undefined;
			this.#ports = [];
			this.#terminals = [];
			this.#preferences = undefined;
			return;
		}

		this.#patchResourceCache(machine, { fetchedAt: Date.now(), worktree });
		if (this.#workspaceUnavailable?.slug === machine) {
			this.#workspaceUnavailable = null;
		}
		void this.refreshRelay({ machine });
	}

	#resetRelayForMachineSwitch(): void {
		++this.#relayFetchSeq;
		this.#relayData = null;
	}

	// ---------- Selection, Wake & Navigation Actions ----------

	#setWakingSlug(slug: string, tier: 'paused' | 'frozen' | 'stopped' | null): void {
		if (tier === null) {
			if (slug in this.#wakingSlugs) {
				const next = { ...this.#wakingSlugs };
				delete next[slug];
				this.#wakingSlugs = next;
			}
			if (slug in this.#wakingStartedAtBySlug) {
				const nextStarted = { ...this.#wakingStartedAtBySlug };
				delete nextStarted[slug];
				this.#wakingStartedAtBySlug = nextStarted;
			}
		} else {
			this.#wakingSlugs = { ...this.#wakingSlugs, [slug]: tier };
			if (!(slug in this.#wakingStartedAtBySlug)) {
				this.#wakingStartedAtBySlug = { ...this.#wakingStartedAtBySlug, [slug]: Date.now() };
			}
		}
	}

	#wakeMachineSingleFlight(
		machine: string,
		action: 'wake' | 'start',
		tier: 'paused' | 'frozen' | 'stopped',
		opts?: { swapFreezeProjectIds?: string[] }
	): Promise<Machine> {
		const existing = this.#inFlightWakes.get(machine);
		if (existing && !opts?.swapFreezeProjectIds?.length) return existing;

		this.#setWakingSlug(machine, tier);
		const promise = api
			.runLifecycle(machine, action, undefined, opts)
			.then(({ machine: updated }) => {
				this.#upsertMachine(updated);
				if (updated.state === 'running' && !updated.resting) {
					this.#lastWakeCompletedAtBySlug[machine] = Date.now();
					delete this.#postWakeUnavailableConfirmedBySlug[machine];
					if (this.#prewakeSuppressedSlug === machine) {
						this.#prewakeSuppressedSlug = null;
					}
				}
				return updated;
			})
			.finally(() => {
				if (this.#inFlightWakes.get(machine) === promise) {
					this.#inFlightWakes.delete(machine);
					this.#setWakingSlug(machine, null);
				}
			});

		this.#inFlightWakes.set(machine, promise);
		return promise;
	}

	async #wakeAndOpenThread(
		machine: string,
		threadId: string,
		navSeq: number,
		opts?: { preserveSurface?: boolean }
	): Promise<void> {
		const machineObj = this.#machines.find((m) => m.slug === machine);
		const tier = restingTierOf(machineObj) ?? 'paused';
		const summary = this.#threads.find((t) => t.machine === machine && t.id === threadId);
		const cached = workspaceThreadCache.getDetail(machine, threadId);

		this.#activeMachineSlug = machine;
		this.#activeThreadId = threadId;
		this.#scheduleComposerAttachmentHydration();
		this.#selectedCheckpointOrdinal = null;
		this.#clearSettledAttachmentsForThread(machine, threadId);
		this.#draftNewThread = false;
		if (!opts?.preserveSurface) {
			this.#findInThreadOpen = false;
			this.#inspectorFullWidth = false;
		}
		this.#error = null;
		this.#wakeError = null;
		this.#loadingThread = false;
		if (isMobileViewport() && !opts?.preserveSurface) {
			this.#mobileTab = 'chat';
		}

		if (cached) {
			this.#setActiveThreadDetail(cached.detail, true);
		} else {
			this.#activeThread = undefined;
			this.#activeThreadFromCache = false;
			const archivedPromise = workspaceHost.transport?.api
				?.getArchivedThread?.(machine, threadId)
				.catch(() => null);
			void Promise.resolve(archivedPromise).then(async (hostArchived) => {
				const resolved = hostArchived
					? { detail: hostArchived.thread }
					: await workspaceThreadCache.getDetailAsync(machine, threadId);
				if (
					resolved &&
					this.#navSeq === navSeq &&
					this.#activeMachineSlug === machine &&
					this.#activeThreadId === threadId &&
					!this.#activeThread
				) {
					this.#setActiveThreadDetail(resolved.detail, true);
				}
			});
		}

		const prevStartedAt =
			this.#wakingState && this.#wakingState.slug === machine
				? this.#wakingState.startedAt
				: Date.now();
		this.#wakingState = {
			slug: machine,
			tier,
			threadId,
			threadTitle: summary?.title || cached?.detail.title,
			startedAt: prevStartedAt
		};

		// Keep machine agents/governance scoped cleanly without hitting the sleeping guest.
		void this.#loadMachineResources(machine);

		try {
			const updated = await this.#wakeMachineSingleFlight(
				machine,
				tier === 'stopped' ? 'start' : 'wake',
				tier
			);
			if (this.#workspaceUnavailable?.slug === machine) {
				this.#workspaceUnavailable = null;
			}
			api.clearHostedAttachmentFailureCache();

			// Reconcile the woken machine's live thread list right away, even if the user switched away.
			const keysBeforeList = this.#savedThreadKeys();
			const listPromise = this.#callGuestWithWakeRecovery(machine, () =>
				api.listThreads({ machine })
			)
				.then((res) => {
					const authoritative =
						res.queried_machines !== undefined
							? res.queried_machines.includes(machine)
							: !this.#usesCloudMachineSemantics();
					if (!authoritative) {
						this.#dropQueriedMachine(machine);
						return this.#threads.filter((t) => t.machine === machine);
					}
					const others = this.#threads.filter(
						(t) => t.machine !== machine || t.id.startsWith('opt-thr-')
					);
					workspaceThreadCache.replaceMachineSummaries(machine, res.threads);
					this.#threads = sortThreads([...others, ...res.threads], this.#activeThreadId);
					this.#noteGoneThreads(keysBeforeList, res.threads, [machine]);
					this.#markMachineQueried(machine);
					this.#noteLiveThreadIndex(machine, true);
					return res.threads;
				})
				.catch(() => {
					this.#dropQueriedMachine(machine);
					return undefined;
				});

			// If user switched to a different machine or thread mid-wake, do not hijack their screen.
			if (navSeq !== this.#navSeq) {
				void listPromise;
				return;
			}

			if (this.#usesCloudMachineSemantics()) {
				this.#connectEventStream(machine);
			}

			// Fetch the target thread and machine resources in parallel once awake.
			const resourcesPromise = this.#loadMachineResources(machine, summary?.worktree, {
				force: true
			});

			try {
				const res = await this.#callGuestWithWakeRecovery(machine, () =>
					this.#openThread(machine, threadId)
				);
				if (navSeq !== this.#navSeq) return;
				this.#wakingState = null;
				this.#wakeError = null;
				recordLastOpenThread(machine, threadId);
				this.#setActiveThreadDetail(res.thread, false);
				this.#upsertThreadSummary(extractSummary(res.thread));
				void this.#fillThread(machine, threadId);
				void listPromise;
				this.#scheduleComposerAttachmentHydration();
				void resourcesPromise;
			} catch (err) {
				if (navSeq !== this.#navSeq) return;
				this.#wakingState = null;
				if (err instanceof api.WorkspaceApiError && err.status === 404) {
					// Cached thread was deleted on disk while the machine rested: reconcile calmly.
					workspaceThreadCache.removeThread(machine, threadId);
					forgetScroll(scrollKey(machine, threadId));
					pruneLastOpenThread(machine, threadId);
					this.#threads = this.#threads.filter(
						(t) => !(t.machine === machine && t.id === threadId)
					);
					toast(`That thread is no longer on ${updated.slug}.`);
					const liveList = (await listPromise) ?? this.#threads.filter((t) => t.machine === machine);
					const fallback = liveList.find((t) => !t.settled) ?? liveList[0];
					if (navSeq !== this.#navSeq) return;
					if (fallback) {
						await this.selectThread(machine, fallback.id, { skipMachineResources: true });
					} else {
						this.startDraftThread(machine);
					}
				} else if (!this.#noteGuestError(machine, err)) {
					this.#error = err instanceof Error ? err.message : 'Failed to load thread';
				}
			}
		} catch (err) {
			if (navSeq !== this.#navSeq) return;
			this.#wakingState = null;
			const message = err instanceof Error ? err.message : `Failed to ${wakeWords(tier).verb.toLowerCase()} ${machine}`;
			const code =
				err instanceof ApiError || err instanceof api.WorkspaceApiError ? err.code : undefined;
			const { holders, swapOptions } = extractPlanLimitSwap(err, machine, machineObj?.size);
			this.#wakeError = {
				slug: machine,
				tier,
				action: tier === 'stopped' ? 'start' : 'wake',
				threadId,
				threadTitle: summary?.title || cached?.detail.title,
				message,
				code,
				isMemoryFull: isMemoryLimitError(err),
				isHostBusy: isHostBusyError(err),
				holders,
				swapOptions
			};
		}
	}

	async #dispatchPendingWakeSubmit(pending: PendingWakeSubmit): Promise<void> {
		if (pending.kind === 'createThread') {
			await this.createThread(pending.opts);
			return;
		}
		await this.sendMessage(pending.text, pending.opts, pending.target);
	}

	async retryWake(): Promise<void> {
		const failed = this.#wakeError;
		if (!failed) return;
		const pending =
			this.#pendingWakeSubmit?.machine === failed.slug ? this.#pendingWakeSubmit : null;
		this.#pendingWakeSubmit = null;
		this.#prewakeSuppressedSlug = null;
		this.#wakeError = null;
		const navSeq = ++this.#navSeq;
		if (failed.threadId) {
			await this.#wakeAndOpenThread(failed.slug, failed.threadId, navSeq);
		} else {
			await this.runLifecycle(
				failed.slug,
				failed.action ?? (failed.tier === 'stopped' ? 'start' : 'wake'),
				undefined,
				pending ? { forCompose: true } : undefined
			);
		}
		if (pending && navSeq === this.#navSeq && !this.#wakeError) {
			await this.#dispatchPendingWakeSubmit(pending);
		}
	}

	/**
	 * Freezes one or more running machines holding plan memory and opens
	 * the target machine (or thread) in a single atomic swap (DECISIONS I-2581).
	 */
	async swapFreezeAndOpen(victimIds: string[], victimSlugs: string[]): Promise<void> {
		const failed = this.#wakeError;
		if (!failed || victimIds.length === 0) return;
		const pending =
			this.#pendingWakeSubmit?.machine === failed.slug ? this.#pendingWakeSubmit : null;
		this.#pendingWakeSubmit = null;
		this.#prewakeSuppressedSlug = null;
		const action = failed.action ?? (failed.tier === 'stopped' ? 'start' : 'wake');
		const navSeq = ++this.#navSeq;
		this.#wakeError = null;
		this.#wakingState = {
			slug: failed.slug,
			tier: failed.tier,
			threadId: failed.threadId,
			threadTitle:
				victimSlugs.length > 0
					? `Freezing ${victimSlugs.join(', ')} & opening ${failed.slug}…`
					: failed.threadTitle,
			startedAt: Date.now()
		};
		try {
			await this.runLifecycle(failed.slug, action, undefined, {
				swapFreezeProjectIds: victimIds,
				forCompose: Boolean(pending)
			});
			if (navSeq !== this.#navSeq) return;
			this.#wakingState = null;
			void this.refreshFleet({ passive: true });
			if (victimSlugs.length > 0) {
				toast.success(`Froze ${victimSlugs.join(', ')} and opened ${failed.slug}.`);
			}
			if (failed.threadId) {
				await this.selectThread(failed.slug, failed.threadId, { skipMachineResources: true });
			}
			if (pending && navSeq === this.#navSeq && !this.#wakeError) {
				await this.#dispatchPendingWakeSubmit(pending);
			}
		} catch (err) {
			if (navSeq !== this.#navSeq) return;
			this.#wakingState = null;
			this.#pendingWakeSubmit = pending;
			const message = err instanceof Error ? err.message : `Failed to swap to ${failed.slug}`;
			const code =
				err instanceof ApiError || err instanceof api.WorkspaceApiError ? err.code : undefined;
			const targetMachine = this.#machines.find((m) => m.slug === failed.slug);
			const { holders, swapOptions } = extractPlanLimitSwap(err, failed.slug, targetMachine?.size);
			this.#wakeError = {
				...failed,
				message,
				code,
				isMemoryFull: isMemoryLimitError(err),
				isHostBusy: isHostBusyError(err),
				holders,
				swapOptions
			};
		}
	}

	cancelWakeView(): void {
		++this.#navSeq;
		const currentSlug = this.#wakingState?.slug ?? this.#wakeError?.slug ?? this.#activeMachineSlug;
		this.#wakingState = null;
		this.#wakeError = null;
		this.#pendingWakeSubmit = null;
		const fallbackMachine = this.#machines.find(
			(m) => m.slug !== currentSlug && isMachineReachable(m)
		);
		if (fallbackMachine) {
			void this.selectMachine(fallbackMachine.slug);
		} else {
			this.startDraftThread(currentSlug);
		}
	}

	async selectMachine(slug: string, opts?: { preserveDraft?: boolean }): Promise<void> {
		if (!slug) return;
		++this.#navSeq;
		this.#pendingWakeSubmit = null;
		this.#prewakeSuppressedSlug = null;
		const changed = slug !== this.#activeMachineSlug;
		if (changed) {
			this.#goalListOpen = false;
			this.#goalLog = false;
		}
		this.#activeMachineSlug = slug;
		this.#activeWorktreeOverride = undefined;
		this.#wakingState = null;
		this.#wakeError = null;
		this.#error = null;

		if (changed) {
			this.#selectedDiffPath = null;
			this.#activeTerminalId = null;
			this.#previewPortUserPicked = false;
			this.#resetFileViewerForMachineSwitch();
			this.#resetRelayForMachineSwitch();
			if (this.#workspaceUnavailable && this.#workspaceUnavailable.slug !== slug) {
				this.#workspaceUnavailable = null;
			}
			if (this.#usesCloudMachineSemantics()) {
				this.#connectEventStream(slug);
				const nextObj = this.#machines.find((m) => m.slug === slug);
				if (isMachineReachable(nextObj)) {
					void this.#refreshMachineThreads(slug);
				}
				this.#cancelWarmCache();
				this.#scheduleActiveMachineWarmCache(
					slug,
					this.#threads.filter((t) => t.machine === slug)
				);
			}
		}

		const targetObj = this.#machines.find((m) => m.slug === slug);
		const reachable = !this.#usesCloudMachineSemantics() || isMachineReachable(targetObj);

		if (opts?.preserveDraft || !reachable) {
			this.#draftNewThread = true;
			this.#activeThreadId = undefined;
			this.#activeThread = undefined;
			this.#activeThreadFromCache = false;
			this.#loadingThread = false;
			this.#goalLog = false;
			this.#scheduleComposerAttachmentHydration();
			await this.#loadMachineResources(slug);
			return;
		}

		this.#draftNewThread = false;
		const machineThreads = this.#threads.filter((t) => t.machine === slug && !t.settled);
		const savedThreadId = getLastOpenThreadForMachine(slug);
		const candidate =
			machineThreads.find((t) => t.id === this.#activeThreadId) ??
			(savedThreadId ? machineThreads.find((t) => t.id === savedThreadId) : undefined) ??
			machineThreads[0] ??
			(savedThreadId
				? this.#threads.find((t) => t.machine === slug && t.id === savedThreadId)
				: undefined) ??
			this.#threads.find((t) => t.machine === slug);

		const resPromise = this.#loadMachineResources(slug, candidate?.worktree);
		if (candidate) {
			this.#goalLog = goalUiState.getView(slug, candidate.id) === 'log';
			await this.selectThread(slug, candidate.id, { skipMachineResources: true });
		} else {
			this.#activeThreadId = undefined;
			this.#activeThread = undefined;
			this.#activeThreadFromCache = false;
			this.#draftNewThread = true;
			this.#goalLog = false;
			this.#scheduleComposerAttachmentHydration();
		}
		void resPromise;
	}

	async selectThread(
		machine: string,
		threadId: string,
		opts?: {
			skipMachineResources?: boolean;
			preserveSurface?: boolean;
			recordLastOpen?: boolean;
		}
	): Promise<void> {
		if (!machine || !threadId) return;
		// A thread that is still being made is on screen and nowhere else: the address bar
		// names it, and following that would ask the machine for it and lose the message.
		if (
			threadId.startsWith('opt-thr-') &&
			threadId === this.#activeThreadId &&
			machine === this.#activeMachineSlug
		) {
			return;
		}
		this.#pendingWakeSubmit = null;
		this.#draftTargetGroupId = null;
		// A thread takes the centre from the list of all goals, restoring its per-goal view mode (UX-1).
		this.#settingsOpen = false;
		this.#goalListOpen = false;
		this.#goalLog = goalUiState.getView(machine, threadId) === 'log';
		// Close stale commit/changes inspector when navigating away from that commit's goal context (UX-7).
		// A side thread opened from the centre is a detail of that thread: it stays within the family
		// and closes when the centre opens an unrelated thread or goal, to come back when the centre
		// returns. One put there on purpose stays. Opening it in the centre takes it from the side.
		if (this.#sideThread && !opts?.preserveSurface) {
			const st = this.#sideThread;
			const taken = st.machine === machine && st.threadId === threadId;
			const leaves = !taken && !this.#sideThreadPinned && !this.#inSideThreadFamily(machine, threadId);
			if (taken || leaves) {
				if (leaves) {
					const anchor = this.#sideThreadAnchor;
					if (anchor) this.#rememberSideThread(anchor, st);
				}
				const shown = this.#inspectorMode === 'thread';
				this.#clearSplitThreadState();
				if (shown) {
					this.#inspectorMode = null;
					this.#inspectorFullWidth = false;
				}
			} else if (this.#inspectorMode === 'thread') {
				this.#inspectorFullWidth = false;
			}
		}
		threadHistory.record(machine, threadId);
		if (this.#inspectorMode === 'commit' && this.#commitProof && !opts?.preserveSurface) {
			const proof = this.#commitProof;
			const proofGoal = proof.goalLead
				? goalsClient.get(proof.machine, proof.goalLead)
				: goalsClient.byThread(proof.threadId, proof.machine);
			const sameContext =
				proof.machine === machine &&
				(proof.threadId === threadId ||
					(proofGoal !== undefined && proofGoal.thread_ids.includes(threadId)));
			if (!sameContext) {
				this.#commitProof = null;
				this.#inspectorMode = null;
				this.#inspectorFullWidth = false;
			}
		}
		const navSeq = ++this.#navSeq;
		const targetMachineObj = this.#machines.find((m) => m.slug === machine);

		// Explicit intent on a paused/frozen machine: wake smoothly and land directly in this thread.
		if (
			this.#usesCloudMachineSemantics() &&
			targetMachineObj &&
			targetMachineObj.state === 'running' &&
			Boolean(targetMachineObj.resting)
		) {
			await this.#wakeAndOpenThread(machine, threadId, navSeq, {
				preserveSurface: opts?.preserveSurface
			});
			return;
		}

		// Stopped machine: open the locally cached thread read-only without
		// starting the VM (DECISIONS I-2765). If no body is saved locally, show
		// the stopped-thread card with an explicit Start button instead of
		// sending a failing 409 request.
		if (
			this.#usesCloudMachineSemantics() &&
			targetMachineObj &&
			(targetMachineObj.state === 'stopped' || targetMachineObj.state === 'destroyed')
		) {
			const machineChanged = machine !== this.#activeMachineSlug;
			if (machineChanged) {
				this.#cancelWarmCache();
				this.#resetFileViewerForMachineSwitch();
				this.#resetRelayForMachineSwitch();
				if (this.#workspaceUnavailable && this.#workspaceUnavailable.slug !== machine) {
					this.#workspaceUnavailable = null;
				}
			}
			this.#draftNewThread = false;
			if (!opts?.preserveSurface) {
				this.#findInThreadOpen = false;
				this.#inspectorFullWidth = false;
			}
			this.#wakingState = null;
			this.#wakeError = null;
			this.#error = null;
			this.#activeMachineSlug = machine;
			this.#activeThreadId = threadId;
			if (!opts?.preserveSurface) this.#restoreSideThreadFor(machine, threadId);
			this.#scheduleComposerAttachmentHydration();
			this.#selectedCheckpointOrdinal = null;
			this.#clearSettledAttachmentsForThread(machine, threadId);
			if (isMobileViewport() && !opts?.preserveSurface) {
				this.#mobileTab = 'chat';
				this.#mobileFileOpen = false;
			}

			const syncCached = workspaceThreadCache.getDetail(machine, threadId);
			if (syncCached) {
				this.#setActiveThreadDetail(syncCached.detail, true);
				this.#loadingThread = false;
			} else {
				this.#activeThread = undefined;
				this.#activeThreadFromCache = false;
				this.#loadingThread = true;
				const hostArchived = await workspaceHost.transport?.api
					?.getArchivedThread?.(machine, threadId)
					.catch(() => null);
				const asyncCached = hostArchived
					? { detail: hostArchived.thread, cachedAt: Date.now(), source: 'storage' as const }
					: await workspaceThreadCache.getDetailAsync(machine, threadId);
				if (
					navSeq === this.#navSeq &&
					this.#activeMachineSlug === machine &&
					this.#activeThreadId === threadId
				) {
					if (asyncCached) {
						this.#setActiveThreadDetail(asyncCached.detail, true);
					}
					this.#loadingThread = false;
				}
			}
			// The copy for search can have older turns that the copy for opening lacks.
			if (this.#activeThread?.turns.some((t) => t.stub)) void this.#showSavedWhole(machine, threadId);
			void this.#loadMachineResources(machine);
			return;
		}

		const machineChanged = machine !== this.#activeMachineSlug;
		this.#draftNewThread = false;
		if (!opts?.preserveSurface) {
			this.#findInThreadOpen = false;
			this.#inspectorFullWidth = false;
		}
		this.#wakingState = null;
		this.#wakeError = null;
		this.#error = null;
		this.#activeMachineSlug = machine;
		this.#activeThreadId = threadId;
		if (!opts?.preserveSurface) this.#restoreSideThreadFor(machine, threadId);
		if (opts?.recordLastOpen !== false) {
			recordLastOpenThread(machine, threadId);
		}
		this.#scheduleComposerAttachmentHydration();
		this.#selectedCheckpointOrdinal = null;
		this.#clearSettledAttachmentsForThread(machine, threadId);

		if (machineChanged) {
			this.#resetFileViewerForMachineSwitch();
			this.#resetRelayForMachineSwitch();
			if (this.#workspaceUnavailable && this.#workspaceUnavailable.slug !== machine) {
				this.#workspaceUnavailable = null;
			}
			if (this.#usesCloudMachineSemantics()) {
				this.#connectEventStream(machine);
				if (isMachineReachable(targetMachineObj)) {
					void this.#refreshMachineThreads(machine);
				}
			}
		}
		if (isMobileViewport() && !opts?.preserveSurface) {
			this.#mobileTab = 'chat';
			this.#mobileFileOpen = false;
		}

		// Instant render from memory LRU or persistent snapshot cache (0ms flicker/stall).
		const cached = workspaceThreadCache.getDetail(machine, threadId);
		if (cached) {
			this.#setActiveThreadDetail(cached.detail, cached.source === 'storage');
			this.#loadingThread = false;
		} else {
			// Clear previous thread so the old conversation never lingers under the new header.
			this.#activeThread = undefined;
			this.#activeThreadFromCache = false;
			this.#loadingThread = true;
		}

		const summary = this.#threads.find((t) => t.machine === machine && t.id === threadId);
		const initialWorktree = (cached?.detail.worktree ?? summary?.worktree)?.trim() || undefined;
		if (machineChanged) {
			this.#activeWorktreeOverride = initialWorktree;
			this.#selectedDiffPath = null;
		} else if (cached || summary) {
			this.#syncThreadWorktree(initialWorktree);
		}
		const resourcesPromise =
			machineChanged && !opts?.skipMachineResources
				? this.#loadMachineResources(machine, initialWorktree)
				: Promise.resolve();

		const seq = ++this.#threadLoadSeq;
		try {
			const opening = this.#openThread(machine, threadId, (saved) => {
				if (seq !== this.#threadLoadSeq || navSeq !== this.#navSeq || this.#activeThread?.light) return;
				this.#setActiveThreadDetail(saved, true);
				this.#loadingThread = false;
			});
			this.#opening = opening;
			const res = await opening.finally(() => {
				if (this.#opening === opening) this.#opening = undefined;
			});
			if (seq !== this.#threadLoadSeq || navSeq !== this.#navSeq) {
				// Still keep cache warm for background-completed fetch.
				workspaceThreadCache.setDetail(res.thread);
				return;
			}
			this.#flushPendingDeltas();
			const mergedThread = this.#mergeFetchedThreadDetail(res.thread, this.#activeThread);
			if (
				!cached ||
				cached.source === 'storage' ||
				!isThreadDetailEquivalent(this.#activeThread, mergedThread)
			) {
				this.#setActiveThreadDetail(mergedThread, false);
			} else {
				this.#activeThreadFromCache = false;
				workspaceThreadCache.setDetail(mergedThread);
			}
			this.#upsertThreadSummary(extractSummary(mergedThread));
			void this.#fillThread(machine, threadId);

			// Always sync effective worktree override and git state on thread switch,
			// including switching from a feature worktree back to the default main checkout.
			const resolvedWorktree = mergedThread.worktree?.trim() || undefined;
			if (!machineChanged) {
				this.#syncThreadWorktree(resolvedWorktree);
			} else if (resolvedWorktree !== initialWorktree) {
				this.#syncThreadWorktree(resolvedWorktree, { forceRefresh: true });
			}
		} catch (err) {
			if (seq === this.#threadLoadSeq && navSeq === this.#navSeq) {
				if (err instanceof api.WorkspaceApiError && err.status === 404) {
					pruneLastOpenThread(machine, threadId);
				}
				if (err instanceof api.WorkspaceApiError && err.code === 'machine_not_running') {
					// Machine paused/froze/stopped between fleet refresh and click: refresh fleet.
					await this.refreshFleet();
					const refreshed = this.#machines.find((m) => m.slug === machine);
					if (refreshed && refreshed.state === 'running' && refreshed.resting) {
						await this.#wakeAndOpenThread(machine, threadId, navSeq);
						return;
					}
					if (refreshed && (refreshed.state === 'stopped' || refreshed.state === 'destroyed')) {
						if (!cached) {
							const asyncCached = await workspaceThreadCache.getDetailAsync(machine, threadId);
							if (
								asyncCached &&
								seq === this.#threadLoadSeq &&
								navSeq === this.#navSeq &&
								this.#activeMachineSlug === machine &&
								this.#activeThreadId === threadId
							) {
								this.#setActiveThreadDetail(asyncCached.detail, true);
							}
						}
						return;
					}
				}
				if (!this.#noteGuestError(machine, err) && !cached) {
					this.#error = err instanceof Error ? err.message : 'Failed to load thread';
				}
			}
		} finally {
			if (seq === this.#threadLoadSeq) {
				this.#loadingThread = false;
			}
		}
		void resourcesPromise;
	}

	async openMachineAccess(slug: string): Promise<void> {
		if (!slug) return;
		if (slug !== this.#activeMachineSlug) {
			await this.selectMachine(slug);
		}
		this.#machineInspectorTab = 'access';
		this.openInspector('machine');
		void this.refreshGovernance();
	}

	async selectNextPendingApproval(): Promise<void> {
		const needsThread = this.#threads.find((t) => !t.settled && t.bucket === 'needs_you');
		if (needsThread) {
			await this.selectThread(needsThread.machine, needsThread.id);
			return;
		}
		const orphan = this.orphanApprovals[0];
		if (orphan) {
			await this.openMachineAccess(orphan.machine);
			return;
		}
		const machineWithApproval = this.#machines.find((m) => m.pending_approvals > 0);
		if (machineWithApproval) {
			await this.openMachineAccess(machineWithApproval.slug);
		}
	}

	// ---------- Thread Creation, Settling & Messaging ----------

	startDraftThread(
		machine?: string,
		opts?: { groupId?: string | null; preserveSurface?: boolean }
	): void {
		++this.#navSeq;
		this.#pendingWakeSubmit = null;
		this.#prewakeSuppressedSlug = null;
		const target = machine || this.#activeMachineSlug || this.#machines[0]?.slug || '';
		this.#settingsOpen = false;
		this.#goalListOpen = false;
		this.#goalLog = false;
		this.#draftNewThread = true;
		this.#draftTargetGroupId = opts?.groupId ?? null;
		if (!opts?.preserveSurface) {
			this.#findInThreadOpen = false;
			this.#inspectorFullWidth = false;
		}
		this.#wakingState = null;
		this.#wakeError = null;
		this.#loadingThread = false;
		this.#activeThreadId = undefined;
		this.#activeThread = undefined;
		this.#activeThreadFromCache = false;
		this.#selectedCheckpointOrdinal = null;
		if (isMobileViewport() && !opts?.preserveSurface) {
			this.#mobileTab = 'chat';
		}
		if (target && target !== this.#activeMachineSlug) {
			this.#activeMachineSlug = target;
			this.#selectedDiffPath = null;
			this.#activeTerminalId = null;
			this.#activeWorktreeOverride = undefined;
			this.#resetRelayForMachineSwitch();
			if (this.#workspaceUnavailable && this.#workspaceUnavailable.slug !== target) {
				this.#workspaceUnavailable = null;
			}
			if (this.#usesCloudMachineSemantics()) {
				this.#connectEventStream(target);
			}
			void this.#loadMachineResources(target);
		} else {
			this.#syncThreadWorktree(undefined);
		}
		this.#composerFocusNonce += 1;
		this.#scheduleComposerAttachmentHydration();
	}

	async #ensureHostedMachineAwake(machine: string): Promise<void> {
		if (!this.#usesCloudMachineSemantics()) return;
		const mObj = this.#machines.find((m) => m.slug === machine);
		if (!mObj) return;
		if (mObj.state === 'stopped' || mObj.state === 'destroyed') {
			throw new Error('Start the machine before sending a message.');
		}
		if ((mObj.state === 'running' && mObj.resting) || this.#inFlightWakes.has(machine)) {
			await this.runLifecycle(machine, 'wake', undefined, { forCompose: true });
		}
	}

	async #awaitWithCancelKey<T>(cancelKey: string, work: () => Promise<T>): Promise<T> {
		let rejectCancel!: (err: Error) => void;
		const cancelPromise = new Promise<never>((_, reject) => {
			rejectCancel = reject;
		});
		const onCancel = () => {
			rejectCancel(new OptimisticSendCancelledError());
		};
		this.#pendingOptimisticCancels[cancelKey] = onCancel;
		try {
			return await Promise.race([work(), cancelPromise]);
		} finally {
			if (this.#pendingOptimisticCancels[cancelKey] === onCancel) {
				delete this.#pendingOptimisticCancels[cancelKey];
			}
		}
	}

	async #callGuestWithWakeRecovery<T>(
		machine: string,
		fn: () => Promise<T>,
		opts?: { cancelKey?: string }
	): Promise<T> {
		if (opts?.cancelKey) {
			await this.#awaitWithCancelKey(opts.cancelKey, () => this.#ensureHostedMachineAwake(machine));
		} else {
			await this.#ensureHostedMachineAwake(machine);
		}

		let wokeOnStale = false;
		for (let attempt = 0; attempt <= POST_WAKE_RETRY_DELAYS_MS.length; attempt++) {
			try {
				return await fn();
			} catch (err) {
				if (
					this.#usesCloudMachineSemantics() &&
					!wokeOnStale &&
					err instanceof api.WorkspaceApiError &&
					err.code === 'machine_not_running'
				) {
					await this.refreshFleet({ passive: true });
					const refreshed = this.#machines.find((m) => m.slug === machine);
					if (refreshed && refreshed.state === 'running' && refreshed.resting) {
						wokeOnStale = true;
						if (opts?.cancelKey) {
							await this.#awaitWithCancelKey(opts.cancelKey, () =>
								this.#ensureHostedMachineAwake(machine)
							);
						} else {
							await this.#ensureHostedMachineAwake(machine);
						}
						continue;
					}
				}
				if (
					attempt < POST_WAKE_RETRY_DELAYS_MS.length &&
					this.#isWithinPostWakeWindow(machine) &&
					this.#isPreGuestDialRefusal(machine, err)
				) {
					const delayMs = POST_WAKE_RETRY_DELAYS_MS[attempt];
					const waitStep = () => new Promise<void>((r) => setTimeout(r, delayMs));
					if (opts?.cancelKey) {
						await this.#awaitWithCancelKey(opts.cancelKey, waitStep);
					} else {
						await waitStep();
					}
					continue;
				}
				throw err;
			}
		}
		return await fn();
	}

	async createMachine(body: CreateMachineRequest): Promise<Machine> {
		const { machine } = await api.createMachine(body);
		this.#upsertMachine(machine);
		this.#syncFleetPollTimer();
		this.#newMachineModalOpen = false;
		this.setMachineCollapsed(machine.slug, false);
		await this.selectMachine(machine.slug, { preserveDraft: true });
		toast.success(`Created ${machine.name || machine.slug}`);
		return machine;
	}

	/**
	 * Takes a machine the New machine dialog made through the control plane
	 * into the rail and selects it. A host with its own fleet (Repose Desktop)
	 * is asked for the machine first, so the row carries that host's fields.
	 */
	async adoptCreatedProject(project: Project): Promise<Machine> {
		let machine = projectToMachine(project);
		if (workspaceMode.isHosted) {
			workspaceMode.registerProject(project);
		} else {
			try {
				const fleet = await api.getFleet();
				machine = fleet.machines.find((m) => m.slug === project.slug) ?? machine;
			} catch {
				// The fleet poll brings the host's own row; the project's fields stand until then.
			}
		}
		this.#upsertMachine(machine);
		this.#syncFleetPollTimer();
		this.#newMachineModalOpen = false;
		this.setMachineCollapsed(machine.slug, false);
		await this.selectMachine(machine.slug, { preserveDraft: true });
		toast.success(`Created ${machine.name || machine.slug}`);
		return machine;
	}

	async createThread(opts?: {
		machine?: string;
		agent?: AgentKind;
		model?: string;
		effort?: EffortLevel;
		worktree?: string;
		access_mode?: AccessMode;
		prompt?: string;
		title?: string;
		mentions?: string[];
		attachments?: AttachmentRef[];
	}): Promise<void> {
		const trimmedPrompt = opts?.prompt?.trim() ?? '';
		const attachments = opts?.attachments ?? [];
		if (!trimmedPrompt && attachments.length === 0) {
			// Draft-first: never persist an empty ghost thread before the user sends a prompt.
			this.startDraftThread(opts?.machine);
			return;
		}

		const machine = opts?.machine || this.#activeMachineSlug || this.#machines[0]?.slug;
		// Never drop a typed task: the composer shows this inline.
		if (!machine) throw new Error(NO_MACHINE_MESSAGE);

		if (this.#usesCloudMachineSemantics()) {
			const mObj = this.#machines.find((m) => m.slug === machine);
			if (mObj && (mObj.state === 'stopped' || mObj.state === 'destroyed')) {
				throw new Error('Start the machine before sending a message.');
			}
		}

		const activeForInherit = !this.#draftNewThread ? this.#activeThread : undefined;
		const agent = opts?.agent ?? activeForInherit?.agent ?? this.draftAgent;
		const agentOpt = this.#agents.find((a) => a.kind === agent);
		const model =
			opts?.model ||
			(agent === activeForInherit?.agent ? activeForInherit?.model : undefined) ||
			(agent === this.draftAgent ? this.draftModel : undefined) ||
			agentOpt?.default_model ||
			agentOpt?.models[0]?.id ||
			'';
		// Empty is the machine's own checkout. What the store last read from Git may still be
		// the thread somebody just left, or a worktree picked to look at its changes (I-2756).
		const worktree = opts?.worktree ?? activeForInherit?.worktree ?? '';
		const effort = opts?.effort ?? this.activeEffort;
		const accessMode = opts?.access_mode ?? activeForInherit?.access_mode ?? 'full';

		const originDraftKey = this.#activeDraftKey();
		const machineDraftKey = `${machine}::__draft__`;
		const prevOriginDraft = this.#draftsByKey[originDraftKey] ?? '';
		const prevOriginAtts = this.#attachmentsByKey[originDraftKey]
			? [...this.#attachmentsByKey[originDraftKey]]
			: undefined;
		const prevMachineAtts =
			machineDraftKey !== originDraftKey && this.#attachmentsByKey[machineDraftKey]
				? [...this.#attachmentsByKey[machineDraftKey]]
				: undefined;
		const prevDraftNewThread = this.#draftNewThread;
		const targetGroupId = this.#draftTargetGroupId;
		const prevActiveMachine = this.#activeMachineSlug;
		const prevActiveThreadId = this.#activeThreadId;
		const prevActiveThread = this.#activeThread;

		const tempThreadId = `opt-thr-${++this.#optimisticSeq}`;
		const tempThreadKey = makeThreadKey(machine, tempThreadId);
		const tempTurnId = `opt-turn-${++this.#optimisticSeq}`;
		const nowIso = nowIsoString();
		const optimisticTitle =
			opts?.title?.trim() || (trimmedPrompt ? trimmedPrompt.slice(0, 72) : 'New thread');
		const optimisticDetail: ThreadDetail = {
			id: tempThreadId,
			machine,
			title: optimisticTitle,
			agent,
			model,
			effort,
			worktree: worktree ?? '',
			branch: this.#gitState?.worktrees.find((w) => w.path === worktree)?.branch ?? '',
			access_mode: accessMode,
			bucket: 'active',
			status: 'working',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 0,
			output_tokens: 0,
			updated_at: nowIso,
			turns: [
				{
					id: tempTurnId,
					index: 0,
					prompt: trimmedPrompt,
					created_at: nowIso,
					steps: [],
					blocks: [],
					assistant_md: '',
					streaming: true,
					edited_files: [],
					attachments:
						attachments.length > 0 ? attachments.map(api.normalizeAttachment) : undefined,
					context_tokens: 0,
					output_tokens: 0
				}
			],
			queue: [],
			pending_approvals: []
		};

		// Optimistically clear composer and mount the new thread on the very next frame.
		this.#clearDraftKey(originDraftKey, { revokeObjectUrls: false, flush: false });
		if (machineDraftKey !== originDraftKey) {
			this.#clearDraftKey(machineDraftKey, { revokeObjectUrls: false, flush: false });
		}
		this.#draftNewThread = false;
		this.#draftTargetGroupId = null;
		this.#activeMachineSlug = machine;
		this.#activeThreadId = tempThreadId;
		this.#activeThread = optimisticDetail;
		this.#activeThreadFromCache = false;
		if (targetGroupId) {
			const org = this.readSidebarOrg();
			const nextOrg = assignThreadToGroup(org, tempThreadKey, targetGroupId);
			if (nextOrg !== org) {
				// Keep temporary optimistic key local-only; real thread key syncs once created.
				this.commitSidebarOrg(nextOrg, 'local_only');
			}
		}
		this.#threads = sortThreads(
			[extractSummary(optimisticDetail), ...this.#threads],
			this.#activeThreadId
		);
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
		}

		const tempDraftKey = `${machine}::${tempThreadId}`;
		const endSending = this.#beginSending(tempDraftKey);
		try {
			const { thread } = await this.#callGuestWithWakeRecovery(
				machine,
				() =>
					api.createThread(machine, {
						title: opts?.title,
						agent,
						model,
						effort,
						worktree,
						access_mode: accessMode,
						prompt: trimmedPrompt,
						mentions: opts?.mentions && opts.mentions.length > 0 ? opts.mentions : undefined,
						attachments: attachments.length > 0 ? attachments : undefined
					}),
				{ cancelKey: tempDraftKey }
			);
			const cancelledMidFlight = Boolean(this.#cancelledOptimisticThreadIds[tempThreadId]);
			delete this.#cancelledOptimisticThreadIds[tempThreadId];
			if (cancelledMidFlight) {
				void api.cancelTurn(machine, thread.id).catch(() => {});
			}
			revokeAttachmentObjectUrls(prevOriginAtts);
			revokeAttachmentObjectUrls(prevMachineAtts);
			// Preserve any follow-up draft or attachments typed while opt-thr-N was in flight.
			this.#migrateDraftKey(tempDraftKey, `${machine}::${thread.id}`);
			if (targetGroupId) {
				let org = this.readSidebarOrg();
				org = assignThreadToGroup(org, tempThreadKey, null);
				org = assignThreadToGroup(org, makeThreadKey(machine, thread.id), targetGroupId);
				this.commitSidebarOrg(org, 'structural');
			}
			this.#threads = this.#threads.filter((t) => t.id !== tempThreadId);
			deskTabs.rename(machine, tempThreadId, thread.id);
			deskTabs.keep(machine, thread.id);
			if (this.#activeThreadId === tempThreadId) {
				this.#activeMachineSlug = machine;
				this.#activeThreadId = thread.id;
				recordLastOpenThread(machine, thread.id);
				// A turn that fails at once (an agent that is logged out) can end
				// before this response lands. Its final event then named a thread
				// this tab did not know, and left only a summary behind.
				const endedEarly = this.#turnEndedBeforeResponse(thread);
				this.#setActiveThreadDetail(thread, false);
				this.#replayEarlyThreadDeltas(machine, thread.id);
				if (endedEarly) void this.refreshActiveThread();
			} else {
				workspaceThreadCache.setDetail(thread);
			}
			this.#upsertThreadSummary(extractSummary(thread));
		} catch (err) {
			delete this.#cancelledOptimisticThreadIds[tempThreadId];
			if (targetGroupId) {
				const org = this.readSidebarOrg();
				const cleaned = assignThreadToGroup(org, tempThreadKey, null);
				if (cleaned !== org) {
					this.commitSidebarOrg(cleaned, 'local_only');
				}
			}
			this.#clearDraftKey(tempDraftKey, { flush: false });
			this.#threads = this.#threads.filter((t) => t.id !== tempThreadId);
			deskTabs.forget(machine, tempThreadId);
			const restoredDraft = prevOriginDraft || trimmedPrompt;
			if (this.#activeThreadId === tempThreadId) {
				this.#draftNewThread = prevDraftNewThread;
				this.#draftTargetGroupId = targetGroupId;
				this.#activeMachineSlug = prevActiveMachine;
				this.#activeThreadId = prevActiveThreadId;
				this.#activeThread = prevActiveThread;
				if (restoredDraft && !this.#draftsByKey[originDraftKey]) {
					this.#draftsByKey = { ...this.#draftsByKey, [originDraftKey]: restoredDraft };
				}
				if (prevOriginAtts && prevOriginAtts.length > 0 && !this.#attachmentsByKey[originDraftKey]) {
					this.#attachmentsByKey = {
						...this.#attachmentsByKey,
						[originDraftKey]: prevOriginAtts
					};
				}
				this.#scheduleDraftPersist();
			}
			if (err instanceof OptimisticSendCancelledError) {
				return;
			}
			if (this.#wakeError?.slug === machine) {
				this.#pendingWakeSubmit = {
					machine,
					kind: 'createThread',
					opts: {
						...opts,
						machine,
						agent,
						model: model || undefined,
						effort,
						worktree,
						access_mode: accessMode,
						prompt: trimmedPrompt,
						attachments: attachments.length > 0 ? attachments : undefined
					}
				};
			}
			if (!this.#noteGuestError(machine, err, { afterRetries: true })) {
				throw err;
			}
		} finally {
			endSending();
		}
	}

	async sendMessage(
		text: string,
		opts?: {
			mode?: 'send' | 'steer' | 'interrupt' | 'queue';
			/** Send now even when that ends the running turn. */
			force?: boolean;
			effort?: EffortLevel;
			mentions?: string[];
			attachments?: AttachmentRef[];
			approve_plan?: boolean;
			next_access_mode?: AccessMode;
			target?: ThreadTarget;
		},
		targetArg?: ThreadTarget
	): Promise<void> {
		const trimmed = text.trim();
		const attachments = opts?.attachments ?? [];
		if (!trimmed && attachments.length === 0) return;

		const target = targetArg ?? opts?.target;

		if (!target && (this.#draftNewThread || !this.#activeThread || !this.#activeThreadId)) {
			await this.createThread({
				prompt: trimmed,
				effort: opts?.effort,
				mentions: opts?.mentions,
				attachments: attachments.length > 0 ? attachments : undefined
			});
			return;
		}

		const active = target ? this.getThreadDetail(target) : this.#activeThread;
		const summary = target ? this.getThreadSummary(target) : this.activeThreadSummary;
		const machine = active?.machine ?? target?.machine ?? '';
		const threadId = active?.id ?? target?.threadId ?? '';
		if (!machine || !threadId) return;
		if (!target) {
			recordLastOpenThread(machine, threadId);
		}
		// You wrote in it: its tab stays.
		deskTabs.keep(machine, threadId);

		if (this.#usesCloudMachineSemantics()) {
			const mObj = this.#machines.find((m) => m.slug === machine);
			if (mObj && (mObj.state === 'stopped' || mObj.state === 'destroyed')) {
				throw new Error('Start the machine before sending a message.');
			}
		}

		const resolvedTarget: ThreadTarget = { machine, threadId };
		const targetDraftKey = `${machine}::${threadId}`;
		const freshSession = Boolean(this.#freshSessionArmedByKey[targetDraftKey]);
		const statusSource = active ?? summary;
		const isWaitingBg =
			statusSource?.status === 'working' && Boolean(statusSource.waiting_background);
		// A thread the daemon holds until a time queues what it is sent, and
		// shows it queued from the first moment; `steer` tries now.
		const mode =
			opts?.mode ??
			(statusSource?.status === 'working' && !isWaitingBg
				? followUpFor(statusSource.agent, active)
				: holdQueues(statusSource, usageAccounts.now(machine, Date.now()))
					? 'queue'
					: 'send');

		// Snapshot for rollback if the HTTP call fails.
		const prevDraft = this.#draftsByKey[targetDraftKey] ?? '';
		const prevAttachments = this.#attachmentsByKey[targetDraftKey]
			? [...this.#attachmentsByKey[targetDraftKey]]
			: undefined;
		const prevStatus = active?.status ?? 'idle';
		const prevBucket = active?.bucket ?? 'ready';
		const prevAccessMode = active?.access_mode ?? 'full';
		const prevEffort = active?.effort;
		const prevTurnCount = active?.turn_count ?? 0;
		const prevUpdatedAt = active?.updated_at ?? nowIsoString();

		const nowIso = nowIsoString();
		let optimisticTurnId: string | undefined;
		let optimisticQueueId: string | undefined;

		// Optimistically clear composer and append turn / queued item synchronously.
		this.#clearDraftKey(targetDraftKey, { revokeObjectUrls: false, flush: false });
		if (active) {
			// A steer sent during a manual compaction waits for it: the daemon queues
			// it and starts no turn, so it shows as queued from the first moment.
			const lastActiveTurn = active.turns[active.turns.length - 1];
			const heldByCompaction =
				mode === 'steer' && Boolean(lastActiveTurn?.streaming) && isCompactionTurn(lastActiveTurn);
			if (mode === 'queue' || heldByCompaction) {
				optimisticQueueId = `opt-q-${++this.#optimisticSeq}`;
				const optimisticQueued: QueuedMessage = {
					id: optimisticQueueId,
					text: trimmed,
					created_at: nowIso,
					attachments:
						attachments.length > 0 ? attachments.map(api.normalizeAttachment) : undefined
				};
				this.#applyOptimisticThreadDetail({
					...active,
					queue: [...(Array.isArray(active.queue) ? active.queue : []), optimisticQueued],
					updated_at: nowIso
				});
			} else {
				optimisticTurnId = `opt-turn-${++this.#optimisticSeq}`;
				const baseTurns = (Array.isArray(active.turns) ? active.turns : []).map((t) =>
					(mode === 'steer' || mode === 'interrupt' || isWaitingBg) && t.streaming
						? { ...t, streaming: false }
						: t
				);
				const optimisticTurn: Turn = {
					id: optimisticTurnId,
					index: baseTurns.length,
					prompt: trimmed,
					created_at: nowIso,
					steps: [],
					blocks: [],
					assistant_md: '',
					streaming: true,
					edited_files: [],
					attachments:
						attachments.length > 0 ? attachments.map(api.normalizeAttachment) : undefined,
					context_tokens: 0,
					output_tokens: 0
				};
				const nextTurns = [...baseTurns, optimisticTurn];
				const optimisticThread: ThreadDetail = {
					...active,
					status: 'working',
					bucket: 'active',
					waiting_background: false,
					access_mode: opts?.next_access_mode ?? active.access_mode,
					effort: opts?.effort ?? active.effort,
					turn_count: nextTurns.length,
					updated_at: nowIso,
					turns: nextTurns
				};
				this.#applyOptimisticThreadDetail(optimisticThread);
				this.#upsertThreadSummary(extractSummary(optimisticThread));
			}
		}

		const endSending = this.#beginSending(targetDraftKey);
		try {
			const res = await this.#callGuestWithWakeRecovery(
				machine,
				() =>
					api.sendMessage(machine, threadId, {
						text: trimmed,
						mode,
						steer_or_queue:
							(!opts?.force && !opts?.approve_plan && (mode === 'steer' || mode === 'send')) ||
							undefined,
						effort: opts?.effort ?? this.getEffortFor(target ? resolvedTarget : undefined),
						mentions: opts?.mentions,
						attachments: attachments.length > 0 ? attachments : undefined,
						approve_plan: opts?.approve_plan,
						next_access_mode: opts?.next_access_mode,
						fresh_session: freshSession || undefined
					}),
				{ cancelKey: targetDraftKey }
			);
			revokeAttachmentObjectUrls(prevAttachments);
			const currentBeforeApply = this.getThreadDetail(resolvedTarget);
			const endedEarly =
				mode === 'send' &&
				currentBeforeApply?.id === threadId &&
				currentBeforeApply.status !== 'working';
			this.#applyMutationResult(res, { optimisticTurnId, optimisticQueueId });
			// The turn's final event beat this response, which then put the thread
			// back to "working": ask the machine once for where it stands.
			const currentAfterApply = this.getThreadDetail(resolvedTarget);
			if (
				endedEarly &&
				currentAfterApply?.id === threadId &&
				currentAfterApply.status === 'working'
			) {
				void this.refreshThread(resolvedTarget);
			}
			if (freshSession) {
				const next = { ...this.#freshSessionArmedByKey };
				delete next[targetDraftKey];
				this.#freshSessionArmedByKey = next;
			}
		} catch (err) {
			const cur = this.getThreadDetail(resolvedTarget);
			if (cur && cur.id === threadId && active) {
				const rolledBack: ThreadDetail = {
					...cur,
					turns: optimisticTurnId
						? cur.turns.filter((t) => t.id !== optimisticTurnId)
						: cur.turns,
					queue: optimisticQueueId
						? cur.queue.filter((q) => q.id !== optimisticQueueId)
						: cur.queue,
					status: optimisticTurnId ? prevStatus : cur.status,
					bucket: optimisticTurnId ? prevBucket : cur.bucket,
					access_mode: prevAccessMode,
					effort: prevEffort,
					turn_count: optimisticTurnId ? prevTurnCount : cur.turn_count,
					updated_at: prevUpdatedAt
				};
				this.#applyOptimisticThreadDetail(rolledBack);
				this.#upsertThreadSummary(extractSummary(rolledBack));
			}
			const restoredDraft = prevDraft || trimmed;
			if (restoredDraft && !this.#draftsByKey[targetDraftKey]) {
				this.#draftsByKey = { ...this.#draftsByKey, [targetDraftKey]: restoredDraft };
			}
			if (prevAttachments && prevAttachments.length > 0 && !this.#attachmentsByKey[targetDraftKey]) {
				this.#attachmentsByKey = {
					...this.#attachmentsByKey,
					[targetDraftKey]: prevAttachments
				};
			}
			this.#scheduleDraftPersist();
			if (err instanceof OptimisticSendCancelledError) {
				return;
			}
			if (this.#wakeError?.slug === machine) {
				this.#pendingWakeSubmit = {
					machine,
					kind: 'sendMessage',
					text: trimmed,
					opts,
					target
				};
			}
			if (!this.#noteGuestError(machine, err, { afterRetries: true })) {
				throw err;
			}
		} finally {
			endSending();
		}
	}

	async approvePlanAndBuild(target?: ThreadTarget): Promise<void> {
		const thread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!thread || this.isSendingMessage(target)) return;
		const { machine, id } = thread;
		if (thread.access_mode === 'plan') {
			try {
				await this.updateThreadSettings({ access_mode: 'full' }, machine, id);
			} catch {
				// Proceed and let sendMessage handle mode transition if server handles it inline.
			}
		}
		await this.sendMessage(
			'Proceed with the approved plan.',
			{
				mode: 'send',
				approve_plan: true,
				next_access_mode: 'full'
			},
			target
		);
	}

	/**
	 * Whether a turn's final event arrived before the response that started
	 * it: the response says "working" while this tab already holds a newer,
	 * settled state for that thread. Applying the response then leaves the
	 * thread "working" for good, so the caller asks the machine once more. A
	 * turn that fails at once does this (an agent that is logged out).
	 */
	#turnEndedBeforeResponse(response: ThreadDetail): boolean {
		if (response.status !== 'working') return false;
		const held =
			this.#activeThread?.id === response.id && this.#activeThread.machine === response.machine
				? this.#activeThread
				: this.#splitThread?.id === response.id && this.#splitThread.machine === response.machine
					? this.#splitThread
					: this.#threads.find((t) => t.id === response.id && t.machine === response.machine);
		return !!held && held.status !== 'working' && held.updated_at >= response.updated_at;
	}

	async rerunTurn(
		turnIndex: number,
		text: string,
		attachments?: AttachmentRef[],
		target?: ThreadTarget
	): Promise<void> {
		const prevThread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!prevThread || this.isSendingMessage(target)) return;
		const trimmed = text.trim();
		const cleanAtts = attachments && attachments.length > 0 ? attachments : undefined;
		// The turn that went on after a limit has no words of the person's when
		// they typed none; it runs again all the same.
		if (!trimmed && !cleanAtts && !isContinuedTurn(prevThread.turns?.[turnIndex])) return;

		const { machine, id } = prevThread;
		const resolvedTarget: ThreadTarget = { machine, threadId: id };
		const nowIso = nowIsoString();
		const optimisticTurnId = `opt-turn-${++this.#optimisticSeq}`;
		const keptTurns = Array.isArray(prevThread.turns)
			? prevThread.turns.slice(0, Math.max(0, turnIndex))
			: [];
		const rerunsLastTurn = turnIndex >= (prevThread.turns?.length ?? 0) - 1;
		const optimisticTurn: Turn = {
			id: optimisticTurnId,
			index: keptTurns.length,
			prompt: trimmed,
			created_at: nowIso,
			steps: [],
			blocks: [],
			assistant_md: '',
			streaming: true,
			edited_files: [],
			attachments: cleanAtts ? cleanAtts.map(api.normalizeAttachment) : undefined,
			context_tokens: 0,
			output_tokens: 0
		};
		const optimisticThread: ThreadDetail = {
			...prevThread,
			status: 'working',
			bucket: 'active',
			turn_count: keptTurns.length + 1,
			updated_at: nowIso,
			turns: [...keptTurns, optimisticTurn],
			// Running the last turn again keeps the queue: it follows the turn.
			// An earlier turn is an edit of history, and what waited goes with it.
			queue: rerunsLastTurn ? prevThread.queue : [],
			hold: undefined
		};
		this.#applyOptimisticThreadDetail(optimisticThread);
		this.#upsertThreadSummary(extractSummary(optimisticThread));

		const endSending = this.#beginSending(`${machine}::${id}`);
		try {
			await this.#ensureHostedMachineAwake(machine);
			const { thread } = await api.rerunTurn(machine, id, turnIndex, {
				text: trimmed,
				attachments: cleanAtts
			});
			const endedEarly = this.#turnEndedBeforeResponse(thread);
			this.#commitThreadDetail(thread);
			if (endedEarly) void this.refreshThread(resolvedTarget);
		} catch (err) {
			if (this.getThreadDetail(resolvedTarget)?.id === id) {
				this.#applyOptimisticThreadDetail(prevThread);
				this.#upsertThreadSummary(extractSummary(prevThread));
			}
			throw err;
		} finally {
			endSending();
		}
	}

	/**
	 * Goes on now from a usage limit, on another agent or the thread's own
	 * (docs/interfaces/workspace-usage-limits.md). A resting machine wakes
	 * first; a stopped one refuses, as a send does.
	 */
	async continueThread(agent?: AgentKind, target?: ThreadTarget): Promise<void> {
		const prev = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!prev) return;
		const { machine, id } = prev;
		const resolvedTarget: ThreadTarget = { machine, threadId: id };
		const endSending = this.#beginSending(`${machine}::${id}`);
		try {
			await this.#ensureHostedMachineAwake(machine);
			const { thread } = await api.continueThread(machine, id, agent ? { agent } : {});
			const endedEarly = this.#turnEndedBeforeResponse(thread);
			this.#commitThreadDetail(thread);
			if (endedEarly) void this.refreshThread(resolvedTarget);
		} catch (err) {
			// 409 not_held: another tab or the daemon already took it on.
			if (err instanceof api.WorkspaceApiError && err.code === 'not_held') {
				void this.refreshThread(resolvedTarget);
				return;
			}
			throw err;
		} finally {
			endSending();
		}
	}

	/** Sets whether a held thread goes on by itself when its limit lifts. */
	async setContinueAfterLimit(on: boolean, target?: ThreadTarget): Promise<void> {
		const prev = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!prev) return;
		await this.#ensureHostedMachineAwake(prev.machine);
		try {
			await this.updateThreadSettings({ continue_after_limit: on }, prev.machine, prev.id);
		} catch (err) {
			if (err instanceof api.WorkspaceApiError && err.code === 'not_held') {
				void this.refreshThread({ machine: prev.machine, threadId: prev.id });
				return;
			}
			throw err;
		}
	}

	// ---------- Goals (docs/interfaces/workspace-goals.md, DECISIONS I-2650) ----------

	get goals(): Goal[] {
		return this.#goalsInRailOrder;
	}

	get goalsSupported(): boolean {
		return goalsClient.anySupported;
	}

	goalsSupportedOn(machine: string | undefined): boolean {
		return goalsClient.supported(machine);
	}

	goalsAnsweredOn(machine: string | undefined): boolean {
		return goalsClient.answered(machine);
	}

	goalFor(groupOrThreadId: string | undefined): Goal | undefined {
		if (!groupOrThreadId) return undefined;
		const group = this.#goalOrg.groups.find((g) => g.id === groupOrThreadId);
		if (group) return goalForGroup(group, goalsClient.all());
		return goalsClient.byThread(groupOrThreadId);
	}

	goalNameOf(goal: Goal): string {
		const leadKey = makeThreadKey(goal.machine, goal.lead_thread_id);
		const lead = this.#threads.find(
			(t) => t.machine === goal.machine && t.id === goal.lead_thread_id
		);
		const groupName = findGoalGroup(this.#goalOrg.groups, goal)?.name;
		const mem = this.#goalRailMemory?.[leadKey];
		const leadTitle = lead?.title?.trim() ?? '';
		const isKnownAutoName =
			!groupName ||
			(mem?.autoName !== undefined && groupName === mem.autoName) ||
			isPromptDerivedGoalTitle(groupName, goal.text) ||
			(Boolean(goal.name.trim()) && groupName === sanitizeGroupName(goal.name)) ||
			(Boolean(leadTitle) && groupName === sanitizeGroupName(leadTitle));
		const userNamedGroup = Boolean(groupName && (mem?.userNamed || !isKnownAutoName));
		if (userNamedGroup && groupName) return groupName;
		if (goal.name.trim()) return goal.name.trim();
		return goalTitle(goal, 48, lead?.title) || groupName || goalTitle(goal);
	}

	goalStateOf(goal: Goal): GoalState {
		return goalState(goal, this.#threads, usageAccounts.list(goal.machine), {
			approvals: this.allPendingApprovals,
			reserve: this.usageReserve
		});
	}

	get activeGoal(): Goal | undefined {
		if (this.#goalListOpen || this.#draftNewThread || !this.#activeThreadId) return undefined;
		return goalsClient.get(this.#activeMachineSlug, this.#activeThreadId);
	}

	get goalListOpen(): boolean {
		return this.#goalListOpen;
	}

	get goalLogOpen(): boolean {
		const active = this.activeGoal;
		if (!active) return false;
		const persisted = goalUiState.getView(active.machine, active.lead_thread_id);
		return persisted !== undefined ? persisted === 'log' : this.#goalLog;
	}

	get goalHistoryKey(): string | null {
		if (this.#goalListOpen) return GOAL_LIST;
		// What was asked for, whether or not the machine's goals have answered yet: a goal that
		// resolves a moment after the page loads must not read as a second step in history.
		if (!this.#activeThreadId || this.#draftNewThread) return null;
		const persisted = this.#activeMachineSlug
			? goalUiState.getView(this.#activeMachineSlug, this.#activeThreadId)
			: undefined;
		const inLog = persisted !== undefined ? persisted === 'log' : this.#goalLog;
		return inLog ? GOAL_LOG : null;
	}

	/** What a link says about goals (`readGoalLink`). Called once the link's thread is chosen. */
	#applyGoalLink(link?: { threadId?: string; goal?: GoalLink }): void {
		const goal = link?.goal;
		if (!goal) return;
		if (goal.list) {
			this.openGoalList();
		} else if (goal.log) {
			this.#goalLog = true;
			const threadId = link?.threadId ?? this.#activeThreadId;
			if (this.#activeMachineSlug && threadId) {
				goalUiState.setView(this.#activeMachineSlug, threadId, 'log', { userPinned: true });
			}
		} else if (goal.panel) {
			// The named thread's goal, once the machine's goals have loaded; the list when no thread is named.
			const thread = link?.threadId ?? this.#activeThreadId;
			if (!thread) this.openGoalList();
			else this.#goalLanding = thread;
			this.#landOnGoal();
		}
	}

	/** A worker's thread named by an old goal link gives way to its goal's page, once. */
	#landOnGoal(): void {
		const from = this.#goalLanding;
		if (!from) return;
		if (from !== this.#activeThreadId) {
			this.#goalLanding = null;
			return;
		}
		const goal = goalsClient.byThread(from);
		if (!goal) return;
		this.#goalLanding = null;
		if (goal.lead_thread_id !== from) this.openGoal(goal.lead_thread_id, { machine: goal.machine });
	}

	openGoal(leadThreadId: string, opts?: { machine?: string; view?: 'page' | 'log' }): void {
		if (!leadThreadId) return;
		const goal = goalsClient.byLead(leadThreadId, opts?.machine);
		const machine = goal?.machine ?? opts?.machine ?? this.#activeMachineSlug;
		if (!machine) return;
		this.#goalListOpen = false;
		if (opts?.view !== undefined) {
			goalUiState.setView(machine, leadThreadId, opts.view, { userPinned: true });
		}
		if (this.#activeThreadId === leadThreadId && this.#activeMachineSlug === machine && !this.#draftNewThread) {
			if (opts?.view !== undefined) {
				this.#goalLog = opts.view === 'log';
			} else {
				this.#goalLog = goalUiState.getView(machine, leadThreadId) === 'log';
			}
			if (isMobileViewport()) {
				this.#mobileTab = 'chat';
				this.#mobileFileOpen = false;
			}
			return;
		}
		void this.selectThread(machine, leadThreadId);
	}

	openGoalList(): void {
		this.#settingsOpen = false;
		this.#goalListOpen = true;
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
			this.#mobileFileOpen = false;
		}
	}

	closeGoalList(): void {
		this.#goalListOpen = false;
	}

	get settingsOpen(): boolean {
		return this.#settingsOpen;
	}

	get settingsSection(): WorkspaceSettingsSection {
		return this.#settingsSection;
	}

	openSettings(section: WorkspaceSettingsSection = 'shortcuts'): void {
		this.#settingsSection = section;
		this.#settingsOpen = true;
		this.#goalListOpen = false;
		this.#paletteOpen = false;
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
			this.#mobileFileOpen = false;
		}
	}

	closeSettings(): void {
		this.#settingsOpen = false;
	}

	setSettingsSection(section: WorkspaceSettingsSection): void {
		this.#settingsSection = section;
	}

	setGoalLog(open: boolean, opts?: { userPinned?: boolean }): void {
		this.#goalLog = open;
		if (this.#activeMachineSlug && this.#activeThreadId && !this.#draftNewThread) {
			goalUiState.setView(
				this.#activeMachineSlug,
				this.#activeThreadId,
				open ? 'log' : 'page',
				{ userPinned: opts?.userPinned ?? true }
			);
		}
	}

	get commitProof(): CommitProof | null {
		return this.#commitProof;
	}

	openCommit(proof: CommitProof): void {
		this.#commitProof = proof;
		this.openInspector('commit');
	}

	openGoalChanges(goal: Pick<Goal, 'machine' | 'lead_thread_id' | 'revision'>): void {
		this.openCommit({
			machine: goal.machine,
			sha: `r${goal.revision}`,
			threadId: goal.lead_thread_id,
			goalLead: goal.lead_thread_id
		});
	}

	get sideThread(): { machine: string; threadId: string } | null {
		return this.#sideThread;
	}

	#rememberSideThread(
		anchor: { machine: string; threadId: string },
		side: { machine: string; threadId: string }
	): void {
		const key = `${anchor.machine}::${anchor.threadId}`;
		this.#sideThreadMemory.delete(key);
		this.#sideThreadMemory.set(key, { ...side });
		if (this.#sideThreadMemory.size > 32) {
			const oldest = this.#sideThreadMemory.keys().next().value;
			if (oldest !== undefined) this.#sideThreadMemory.delete(oldest);
		}
	}

	/** Back at a thread that had a side thread: it reopens beside it, when the dock is free. */
	#restoreSideThreadFor(machine: string, threadId: string): void {
		const key = `${machine}::${threadId}`;
		const side = this.#sideThreadMemory.get(key);
		if (!side || this.#sideThread || this.#inspectorMode !== null || isMobileViewport()) return;
		this.#sideThreadMemory.delete(key);
		if (!this.#threads.some((t) => t.machine === side.machine && t.id === side.threadId)) return;
		this.openSideThread(side.machine, side.threadId);
		// The centre is what was opened: the keyboard stays there.
		if (this.#sideThread) this.#focusedPane = 'main';
	}

	openSideThread(machine: string, threadId: string, opts?: { pin?: boolean }): void {
		if (!machine || !threadId) return;
		if (!isWorkspaceFeatureEnabled('nestedThreadSplit')) {
			void this.selectThread(machine, threadId);
			return;
		}
		if (
			isMobileViewport() ||
			(this.#activeMachineSlug === machine &&
				this.#activeThreadId === threadId &&
				!this.#goalListOpen &&
				!this.#draftNewThread)
		) {
			void this.selectThread(machine, threadId);
			return;
		}
		// Changing the side thread keeps its anchor; a first one is anchored to the centre's thread.
		if (!this.#sideThread || !this.#sideThreadAnchor) {
			this.#sideThreadAnchor =
				this.#activeThreadId && this.#activeMachineSlug && !this.#draftNewThread
					? { machine: this.#activeMachineSlug, threadId: this.#activeThreadId }
					: null;
		}
		this.#sideThreadPinned = Boolean(opts?.pin);
		this.#sideThread = { machine, threadId };
		this.#focusedPane = 'split';
		this.#inspectorFullWidth = false;
		this.#splitThreadError = null;
		this.#clearSettledAttachmentsForThread(machine, threadId);

		const cached = workspaceThreadCache.getDetail(machine, threadId)?.detail;
		if (cached) {
			this.#setSplitThreadDetail(cached, true);
			this.#loadingSplitThread = false;
		} else {
			this.#splitThread = undefined;
			this.#loadingSplitThread = true;
		}
		this.#scheduleComposerAttachmentHydration(`${machine}::${threadId}`);
		this.openInspector('thread');

		const seq = ++this.#splitNavSeq;
		void api
			.getThread(machine, threadId)
			.then((res) => {
				if (seq !== this.#splitNavSeq || !this.#matchesSideThread(machine, threadId)) {
					workspaceThreadCache.setDetail(res.thread);
					return;
				}
				this.#flushPendingDeltas();
				const merged = this.#mergeFetchedThreadDetail(res.thread, this.#splitThread);
				this.#setSplitThreadDetail(merged, false);
				this.#upsertThreadSummary(extractSummary(merged));
				this.#splitThreadError = null;
			})
			.catch((err) => {
				if (seq === this.#splitNavSeq && this.#matchesSideThread(machine, threadId)) {
					if (!this.#noteGuestError(machine, err) && !this.#splitThread) {
						this.#splitThreadError =
							err instanceof Error ? err.message : 'Failed to load thread';
					}
				}
			})
			.finally(() => {
				if (seq === this.#splitNavSeq) {
					this.#loadingSplitThread = false;
				}
			});
	}

	promoteSideThread(): void {
		const target = this.#sideThread;
		if (!target) return;
		this.#clearSplitThreadState();
		if (this.#inspectorMode === 'thread') {
			this.inspectorMode = null;
			this.#inspectorFullWidth = false;
		}
		void this.selectThread(target.machine, target.threadId);
	}

	showSideThread(): void {
		if (!this.#sideThread || isMobileViewport()) return;
		this.#focusedPane = 'split';
		this.openInspector('thread');
	}

	closeSideThread(): void {
		const shown = this.#inspectorMode === 'thread';
		this.#clearSplitThreadState();
		if (this.#findPane === 'split') {
			this.#findPane = 'main';
			this.#findInThreadOpen = false;
		}
		if (shown) {
			this.inspectorMode = null;
		}
	}

	async reopenGoalThread(goal: Pick<Goal, 'machine' | 'lead_thread_id'>): Promise<void> {
		await this.settleThread(goal.machine, goal.lead_thread_id, false);
	}

	#goalEventMachine(event: WorkspaceEvent): string {
		if (this.#usesCloudMachineSemantics() && this.#sseMachineSlug) return this.#sseMachineSlug;
		if (event.machine) return event.machine;
		const payload = isObject(event.payload) ? event.payload : undefined;
		return payload && typeof payload.machine === 'string' ? payload.machine : '';
	}

	#loadGoals(opts?: { force?: boolean }): void {
		for (const slug of this.#queriedMachines) {
			void goalsClient.load(slug, opts).then(() => {
				this.#syncGoalGroups();
				this.#landOnGoal();
			});
		}
	}

	#dropGoal(machine: string, lead: string): void {
		goalsClient.remove(machine, lead);
		if (goalUiState.getView(machine, lead) === 'log') {
			goalUiState.setView(machine, lead, 'page', { userPinned: false });
		}
		if (this.#activeMachineSlug === machine && this.#activeThreadId === lead) {
			this.#goalLog = false;
		}
		this.#syncGoalGroups();
	}

	/**
	 * Gives each goal its group, puts new workers in it once and lets the group
	 * follow the lead's name (`syncGoalsIntoGroups`). The groups are the
	 * account's, so in hosted mode nothing is made before they have arrived.
	 */
	#syncGoalGroups(): void {
		const goals = goalsClient.all();
		this.#goalRailMemory ??= loadGoalRailMemory();
		if (goals.length === 0 && Object.keys(this.#goalRailMemory).length === 0) return;
		const groupsArrived =
			!this.#isWorkspaceStateSyncEnabled() || this.#lastWorkspaceStatePullAt > 0;
		const createdMs = this.#threadCreatedMsLookup();
		const open = (key: string) =>
			this.#threads.some((t) => !t.settled && makeThreadKey(t.machine, t.id) === key);
		const org = this.readSidebarOrg();
		const result = syncGoalsIntoGroups(org, goals, this.#goalRailMemory, {
			// A start of this browser's own is in flight: it places its goal itself, so an
			// event that arrives before the answer makes no second group.
			canCreate: (goal) =>
				groupsArrived &&
				this.#goalStartsInFlight === 0 &&
				open(makeThreadKey(goal.machine, goal.lead_thread_id)),
			isOpenThread: open,
			isSettledGoal: (goal) => {
				const full = goalsClient.get(goal.machine, goal.lead_thread_id);
				return full
					? this.goalStateOf(full).kind === 'closed'
					: !open(makeThreadKey(goal.machine, goal.lead_thread_id));
			},
			threadCreatedMs: createdMs,
			leadTitle: (goal) =>
				this.#threads.find((t) => t.machine === goal.machine && t.id === goal.lead_thread_id)?.title,
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
			liveMachines: new Set(
				goalsClient.listedMachines().filter((slug) => this.#queriedMachines.includes(slug))
			)
		});
		this.#sayNoGroup(result.noGroupFor);
		if (result.memory !== this.#goalRailMemory) {
			this.#goalRailMemory = result.memory;
			saveGoalRailMemory(result.memory);
		}
		if (result.state !== org) this.commitSidebarOrg(result.state);
	}

	get goalReveal(): { lead: string; n: number } | null {
		return this.#goalReveal;
	}

	get goalAction(): GoalActionRequest | null {
		return this.#goalAction;
	}

	openGoalAction(
		kind: GoalActionRequest['kind'],
		goal: Pick<Goal, 'machine' | 'lead_thread_id'>
	): void {
		this.#goalAction = { kind, machine: goal.machine, lead: goal.lead_thread_id };
	}

	closeGoalAction(): void {
		this.#goalAction = null;
	}

	async renameGoal(leadThreadId: string, name: string, opts?: { machine?: string }): Promise<void> {
		const next = sanitizeGroupName(name);
		if (!next) return;
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		const leadKey = makeThreadKey(machine, leadThreadId);
		this.#goalRailMemory ??= loadGoalRailMemory();
		const org = this.readSidebarOrg();
		const group = findGoalGroup(org.groups, { machine, lead_thread_id: leadThreadId });
		const prevMem = this.#goalRailMemory[leadKey];
		if (!prevMem || !prevMem.userNamed || prevMem.autoName !== undefined) {
			this.#goalRailMemory = {
				...this.#goalRailMemory,
				[leadKey]: {
					grouped: prevMem?.grouped ?? Boolean(group),
					autoName: undefined,
					userNamed: true,
					joined: prevMem?.joined ?? [leadKey]
				}
			};
			saveGoalRailMemory(this.#goalRailMemory);
		}
		if (group) {
			const renamed = renameGroup(org, group.id, next);
			if (renamed !== org) this.commitSidebarOrg(renamed);
		}
		const lead = this.#threads.find((t) => t.machine === machine && t.id === leadThreadId);
		const resting = lead ? this.isThreadCachedResting(lead) : false;
		const writes: Promise<unknown>[] = [];
		if (!resting) {
			writes.push(
				api.editGoal(machine, leadThreadId, { name: next }).then((updated) => {
					goalsClient.apply(updated);
				})
			);
		}
		if (lead && lead.title !== next && !resting) {
			writes.push(this.updateThreadSettings({ title: next }, machine, leadThreadId));
		}
		if (writes.length > 0) await Promise.all(writes);
	}

	async markGoalThreadsDone(leadThreadId: string, opts?: { machine?: string }): Promise<void> {
		const { machine, goal } = this.#goalTarget(leadThreadId, opts?.machine);
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local, never rendered
		const ids = new Set(goal?.thread_ids ?? [leadThreadId]);
		const open = this.#threads.filter(
			(t) => t.machine === machine && ids.has(t.id) && !t.settled && !this.isThreadCachedResting(t)
		);
		if (open.length === 0) return;
		// One batch, as the rail's own "Mark all done" sends it. The person asked to put the
		// goal's threads away, not to go anywhere: the open thread stays open, as done.
		const res = await this.batchThreads(
			open.map((t) => ({ machine: t.machine, id: t.id })),
			'settle',
			{ stay: true }
		);
		this.#syncGoalGroups();
		if (res.failed.length > 0) {
			throw new Error(
				`${res.failed.length} ${res.failed.length === 1 ? 'thread was' : 'threads were'} not marked done. Try again.`
			);
		}
	}

	get startGoalDialog(): StartGoalDialogState | null {
		return this.#startGoalDialog;
	}

	openStartGoalDialog(opts?: StartGoalDialogState): void {
		this.#paletteOpen = false;
		this.#startGoalDialog = { ...opts };
	}

	closeStartGoalDialog(): void {
		this.#startGoalDialog = null;
	}

	#threadCreatedMsLookup(): (threadKey: string) => number | undefined {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
		const byKey = new Map<string, number>();
		for (const t of this.#threads) {
			// A delegated child shows under its parent, never as a row: it takes no place in a group.
			if (t.is_subagent && t.parent_thread_id) continue;
			const ms = Date.parse(t.created_at || t.trigger_origin?.received_at || t.updated_at);
			byKey.set(makeThreadKey(t.machine, t.id), Number.isFinite(ms) ? ms : Date.now());
		}
		return (key) => byKey.get(key);
	}

	/** Said once per goal: the account holds no more groups, so the goal has none. */
	#sayNoGroup(leadKeys: readonly string[]): void {
		for (const key of leadKeys) {
			if (this.#noGroupSaid.has(key)) continue;
			this.#noGroupSaid.add(key);
			toast('This goal has no group, because you have 40 groups. Remove one, or find the goal in All goals.');
		}
	}

	#goalTarget(lead: string, machine?: string): { machine: string; goal: Goal | undefined } {
		const goal = goalsClient.byLead(lead, machine);
		const slug = goal?.machine ?? machine ?? this.#activeMachineSlug;
		if (!slug) throw new Error(NO_MACHINE_MESSAGE);
		return { machine: slug, goal };
	}

	async startGoal(
		req: StartGoalRequest,
		opts?: { machine?: string; groupId?: string }
	): Promise<Goal> {
		const existing = req.thread_id
			? this.#threads.find(
					(t) => t.id === req.thread_id && (!opts?.machine || t.machine === opts.machine)
				)
			: undefined;
		const machine = opts?.machine ?? existing?.machine ?? this.#activeMachineSlug;
		if (!machine) throw new Error(NO_MACHINE_MESSAGE);
		await this.#ensureHostedMachineAwake(machine);
		// Until this start has placed its goal, an event for it makes no group of its own.
		this.#goalStartsInFlight += 1;
		let started: { goal: Goal; thread: ThreadDetail };
		try {
			started = await api.startGoal(machine, req);
		} catch (err) {
			this.#goalStartsInFlight -= 1;
			throw err;
		}
		const { goal, thread } = started;
		goalsClient.apply(goal);
		this.#upsertThreadSummary(extractSummary(thread));

		// The goal lives in a group: the one asked for, the one its lead is
		// already in, or a new one named from the goal's first words.
		const leadKey = makeThreadKey(machine, goal.lead_thread_id);
		this.#goalRailMemory ??= loadGoalRailMemory();
		let org = this.readSidebarOrg();
		const asked = opts?.groupId ? org.groups.find((g) => g.id === opts.groupId) : undefined;
		const current = findGoalGroup(org.groups, goal);
		if (asked && !goalForGroup(asked, goalsClient.all().filter((g) => g !== goal))) {
			org = assignThreadToGroup(org, leadKey, asked.id);
			this.#goalRailMemory = {
				...this.#goalRailMemory,
				[leadKey]: { grouped: true, joined: [leadKey] }
			};
		} else if (current && goalForGroup(current, goalsClient.all()) !== goal) {
			// Its group already carries another goal: this one gets its own.
			org = assignThreadToGroup(org, leadKey, null);
		}
		const synced = syncGoalsIntoGroups(org, [goal], this.#goalRailMemory, {
			threadCreatedMs: this.#threadCreatedMsLookup()
		});
		org = synced.state;
		this.#goalRailMemory = synced.memory;
		saveGoalRailMemory(synced.memory);
		const group = findGoalGroup(org.groups, goal);
		if (group) org = setGroupCollapsed(org, group.id, false);
		this.commitSidebarOrg(org);
		this.#goalStartsInFlight -= 1;
		this.#sayNoGroup(synced.noGroupFor);

		// The person is left looking at the goal without changing their chosen rail mode (UX-16).
		this.#goalListOpen = false;
		this.#goalLog = false;
		if (this.#activeThreadId !== goal.lead_thread_id || this.#activeMachineSlug !== machine) {
			await this.selectThread(machine, goal.lead_thread_id);
		} else {
			void this.refreshActiveThread();
		}
		this.#goalReveal = { lead: goal.lead_thread_id, n: (this.#goalReveal?.n ?? 0) + 1 };
		return goal;
	}

	async editGoal(
		leadThreadId: string,
		change: {
			text?: string;
			name?: string;
			workers?: GoalWorkers | null;
			context?: GoalContext | null;
			policy?: GoalPolicy | null;
			steer_active?: boolean;
		},
		opts?: { machine?: string }
	): Promise<Goal> {
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		await this.#ensureHostedMachineAwake(machine);
		const goal = await api.editGoal(machine, leadThreadId, change);
		goalsClient.apply(goal);
		this.#syncGoalGroups();
		return goal;
	}

	async listSkills(machine?: string): Promise<SkillOption[]> {
		const slug = machine ?? this.#activeMachineSlug;
		if (!slug) return [];
		return api.listSkills(slug);
	}

	async #setGoalPaused(leadThreadId: string, paused: boolean, machineHint?: string): Promise<Goal> {
		const { machine, goal: prev } = this.#goalTarget(leadThreadId, machineHint);
		// Shown at once; the daemon's answer carries the next revision and replaces it.
		if (prev) {
			const nextRuntime = prev.runtime
				? {
						...prev.runtime,
						phase: paused
							? prev.runtime.working_count > 0
								? ('draining' as const)
								: ('held' as const)
							: prev.runtime.working_count > 0
								? ('running' as const)
								: prev.runtime.phase,
						draining_count: paused ? prev.runtime.working_count : 0,
						held_by: paused ? ('paused' as const) : undefined
					}
				: undefined;
			goalsClient.apply({
				...prev,
				paused_at: paused ? nowIsoString() : undefined,
				runtime: nextRuntime
			});
		}
		try {
			await this.#ensureHostedMachineAwake(machine);
			const goal = paused
				? await api.pauseGoal(machine, leadThreadId)
				: await api.resumeGoal(machine, leadThreadId);
			goalsClient.apply(goal);
			return goal;
		} catch (err) {
			const held = goalsClient.get(machine, leadThreadId);
			if (prev && held && held.revision === prev.revision) goalsClient.apply(prev);
			throw err;
		}
	}

	pauseGoal(leadThreadId: string, opts?: { machine?: string }): Promise<Goal> {
		return this.#setGoalPaused(leadThreadId, true, opts?.machine);
	}

	async stopGoalAll(
		leadThreadId: string,
		opts?: { machine?: string }
	): Promise<{ goal: Goal; stopped_threads: string[] }> {
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		await this.#ensureHostedMachineAwake(machine);
		const res = await api.stopGoalAll(machine, leadThreadId);
		goalsClient.apply(res.goal);
		return res;
	}

	async wakeGoal(leadThreadId: string, opts?: { machine?: string }): Promise<WakeGoalResult> {
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		await this.#ensureHostedMachineAwake(machine);
		const res = await api.wakeGoal(machine, leadThreadId);
		goalsClient.apply(res.goal);
		return res;
	}

	async rotateGoalConductor(
		leadThreadId: string,
		req?: { note?: string; wake?: boolean },
		opts?: { machine?: string }
	): Promise<Goal> {
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		await this.#ensureHostedMachineAwake(machine);
		const goal = await api.rotateGoalConductor(machine, leadThreadId, req);
		goalsClient.apply(goal);
		return goal;
	}

	async runGoalCheck(
		leadThreadId: string,
		req: { name: string; command: string; worktree?: string },
		opts?: { machine?: string }
	): Promise<{ goal: Goal; check: GoalCheck }> {
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		await this.#ensureHostedMachineAwake(machine);
		const res = await api.runGoalCheck(machine, leadThreadId, req);
		goalsClient.apply(res.goal);
		return res;
	}

	resumeGoal(leadThreadId: string, opts?: { machine?: string }): Promise<Goal> {
		return this.#setGoalPaused(leadThreadId, false, opts?.machine);
	}

	async removeGoal(leadThreadId: string, opts?: { machine?: string }): Promise<void> {
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		await this.#ensureHostedMachineAwake(machine);
		await api.removeGoal(machine, leadThreadId);
		this.#dropGoal(machine, leadThreadId);
	}

	/** Sends the person's words to the goal's lead thread, queued while it works. */
	async messageLead(leadThreadId: string, text: string, opts?: { machine?: string }): Promise<void> {
		const trimmed = text.trim();
		if (!trimmed) return;
		const { machine } = this.#goalTarget(leadThreadId, opts?.machine);
		const isActive = this.#activeThreadId === leadThreadId && this.#activeMachineSlug === machine;
		const lead = isActive
			? this.#activeThread
			: this.#threads.find((t) => t.id === leadThreadId && t.machine === machine);
		const busy = lead?.status === 'working' && !lead.waiting_background;
		const mode =
			busy || holdQueues(lead, usageAccounts.now(machine, Date.now())) ? 'queue' : 'send';
		await this.#ensureHostedMachineAwake(machine);
		const res = await api.sendMessage(machine, leadThreadId, { text: trimmed, mode });
		if (this.#activeThreadId === leadThreadId && this.#activeMachineSlug === machine) {
			this.#applyMutationResult(res);
		} else {
			this.#upsertThreadSummary(res.compact ? res.compact.summary : extractSummary(res.thread));
		}
	}

	get usageReserve(): number {
		const v = this.#preferences?.usage_reserve;
		return v === 10 || v === 20 || v === 30 ? v : 0;
	}

	/**
	 * One setting for the person, kept by each machine: it is written to every
	 * connected machine that has goals, the open one first.
	 */
	async setUsageReserve(percent: number): Promise<void> {
		const v = percent === 10 || percent === 20 || percent === 30 ? percent : 0;
		const slug = this.#activeMachineSlug;
		const prevPrefs = this.#preferences;
		if (slug && prevPrefs) this.#preferences = { ...prevPrefs, usage_reserve: v };
		const others = goalsClient
			.supportedMachines()
			.filter((m) => m !== slug && this.#queriedMachines.includes(m));
		try {
			if (slug) {
				const updated = await api.updatePreferences(slug, { usage_reserve: v });
				this.#patchResourceCache(slug, { preferences: updated });
				if (slug === this.#activeMachineSlug) this.#preferences = updated;
			}
		} catch (err) {
			if (slug === this.#activeMachineSlug) this.#preferences = prevPrefs;
			throw err;
		}
		await Promise.allSettled(
			others.map(async (m) => {
				const updated = await api.updatePreferences(m, { usage_reserve: v });
				this.#patchResourceCache(m, { preferences: updated });
			})
		);
	}

	get waitAtLimit(): boolean {
		return this.#preferences?.wait_at_limit === true;
	}

	/** True when the machine's daemon knows the preference: an older one sends no field. */
	get waitAtLimitKnown(): boolean {
		return typeof this.#preferences?.wait_at_limit === 'boolean';
	}

	async setWaitAtLimit(v: boolean): Promise<void> {
		const slug = this.#activeMachineSlug;
		if (!slug) return;
		const prevPrefs = this.#preferences;
		if (prevPrefs) this.#preferences = { ...prevPrefs, wait_at_limit: v };
		try {
			const updated = await api.updatePreferences(slug, { wait_at_limit: v });
			this.#patchResourceCache(slug, { preferences: updated });
			if (slug === this.#activeMachineSlug) this.#preferences = updated;
		} catch (err) {
			if (slug === this.#activeMachineSlug) this.#preferences = prevPrefs;
			throw err;
		}
	}

	async rewindThread(
		turnIndex: number,
		revertFiles: boolean,
		target?: ThreadTarget
	): Promise<RewindThreadResponse | undefined> {
		const thread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!thread) return undefined;
		const { machine, id } = thread;
		const key = `${machine}::${id}`;
		if (this.#rewindingByKey[key]) return undefined;
		this.#rewindingByKey = { ...this.#rewindingByKey, [key]: true };
		try {
			const res = await api.rewindThread(machine, id, {
				turn_index: turnIndex,
				revert_files: revertFiles
			});
			this.#commitThreadDetail(res.thread);
			if (
				!target &&
				this.#selectedCheckpointOrdinal !== null &&
				this.#selectedCheckpointOrdinal > res.thread.turns.length
			) {
				this.#selectedCheckpointOrdinal = null;
			}
			const resolvedTarget: ThreadTarget = { machine, threadId: id };
			this.setComposerDraft(
				mergeRewoundPrompt(this.getComposerDraft(resolvedTarget), res.prompt),
				resolvedTarget
			);
			if (res.attachments && res.attachments.length > 0) {
				for (const att of res.attachments) {
					this.addComposerAttachment(toComposerAttachment(att, 'rewound'), resolvedTarget);
				}
			}
			this.#composerFocusNonce += 1;
			if (res.reverted_files) {
				this.#notifyGuestFilesChanged(machine, { immediate: true });
				if (machine === this.#activeMachineSlug) {
					void this.refreshGit(this.#activeWorktreeOverride);
				}
			}
			return res;
		} finally {
			const next = { ...this.#rewindingByKey };
			delete next[key];
			this.#rewindingByKey = next;
		}
	}

	openChanges(opts?: { turnOrdinal?: number | null; path?: string }): void {
		if (opts && opts.turnOrdinal !== undefined) {
			this.#selectedCheckpointOrdinal = opts.turnOrdinal;
		} else {
			this.#selectedCheckpointOrdinal = null;
		}
		if (opts?.path) {
			this.#selectedDiffPath = opts.path;
		}
		const alreadyShowingDiff =
			this.#inspectorMode === 'diff' && (!isMobileViewport() || this.#mobileTab === 'diff');
		if (alreadyShowingDiff && opts?.turnOrdinal === undefined && !opts?.path) {
			if (!isMobileViewport()) {
				this.#inspectorMode = null;
			} else {
				this.#mobileTab = 'chat';
			}
			return;
		}
		this.openInspector('diff');
		void this.refreshGit(this.#activeWorktreeOverride);
	}

	async recallLatestQueued(target?: ThreadTarget): Promise<boolean> {
		const thread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!thread || !Array.isArray(thread.queue) || thread.queue.length === 0) {
			return false;
		}
		const targetMachine = thread.machine;
		const targetThreadId = thread.id;
		const resolvedTarget: ThreadTarget = { machine: targetMachine, threadId: targetThreadId };
		// Only what the person queued comes back to the composer: an agent's held message is not theirs to edit.
		const latest = thread.queue.findLast((q) => !q.peer_origin);
		if (!latest) return false;
		try {
			await this.deleteQueuedMessage(latest.id, target ? resolvedTarget : undefined);
		} catch (err) {
			if (err instanceof api.WorkspaceApiError && err.status === 404) {
				if (this.getThreadDetail(resolvedTarget)?.id === targetThreadId) {
					void this.refreshThread(resolvedTarget);
				}
				return false;
			}
			throw err;
		}
		const stillOpen = target
			? this.#matchesSideThread(targetMachine, targetThreadId) ||
				(this.#activeMachineSlug === targetMachine &&
					this.#activeThreadId === targetThreadId &&
					!this.#draftNewThread)
			: this.#activeThreadId === targetThreadId && !this.#draftNewThread;
		if (!stillOpen) {
			return false;
		}
		const existing = this.getComposerDraft(resolvedTarget).trimEnd();
		this.setComposerDraft(existing ? `${existing}\n${latest.text}` : latest.text, resolvedTarget);
		if (latest.attachments && latest.attachments.length > 0) {
			for (const att of latest.attachments) {
				this.addComposerAttachment(toComposerAttachment(att, 'recalled'), resolvedTarget);
			}
		}
		this.#composerFocusNonce += 1;
		return true;
	}

	async settleThread(machine?: string, threadId?: string, settled = true): Promise<void> {
		const targetMachine = machine ?? this.#activeThread?.machine ?? this.#activeMachineSlug;
		const targetId = threadId ?? this.#activeThread?.id ?? this.#activeThreadId;
		if (!targetMachine || !targetId) return;

		await this.updateThreadSettings({ settled }, targetMachine, targetId);
		this.#syncGoalGroups();

		if (settled) {
			pruneLastOpenThread(targetMachine, targetId);
			// A thread marked done leaves the strip; the turn and the thread are untouched.
			const neighbourTab = deskTabs.close(targetMachine, targetId);
			toast('Marked done', {
				action: {
					label: 'Undo',
					onClick: () => {
						void this.settleThread(targetMachine, targetId, false);
					}
				}
			});

			if (targetId === this.#activeThreadId && targetMachine === this.#activeMachineSlug) {
				const openThreads = this.#threads.filter(
					(t) => !t.settled && t.id !== targetId
				);
				const next =
					(neighbourTab &&
						openThreads.find(
							(t) => t.machine === neighbourTab.machine && t.id === neighbourTab.threadId
						)) ||
					openThreads.find((t) => t.machine === targetMachine) ||
					openThreads[0];
				if (isMobileViewport()) {
					if (next) {
						await this.selectThread(next.machine, next.id);
					} else {
						this.#activeThreadId = undefined;
						this.#activeThread = undefined;
						this.#draftNewThread = true;
					}
					this.#mobileTab = 'inbox';
				} else if (next) {
					await this.selectThread(next.machine, next.id);
				} else {
					this.startDraftThread(targetMachine);
				}
			}
		} else {
			toast('Reopened');
			if (!this.#matchesSideThread(targetMachine, targetId)) {
				await this.selectThread(targetMachine, targetId);
			}
		}
	}

	async deleteQueuedMessage(queueId: string, target?: ThreadTarget): Promise<void> {
		const thread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!thread) return;
		const { machine, id } = thread;
		const resolvedTarget: ThreadTarget = { machine, threadId: id };
		// Optimistic removal
		const prevQueue = Array.isArray(thread.queue) ? thread.queue : [];
		this.#applyOptimisticThreadDetail({
			...thread,
			queue: prevQueue.filter((q) => q.id !== queueId)
		});
		try {
			const res = await api.deleteQueuedMessage(machine, id, queueId);
			this.#applyMutationResult(res);
		} catch (err) {
			const cur = this.getThreadDetail(resolvedTarget);
			if (
				!(err instanceof api.WorkspaceApiError && err.status === 404) &&
				cur &&
				cur.id === id
			) {
				this.#applyOptimisticThreadDetail({ ...cur, queue: prevQueue });
			}
			throw err;
		}
	}

	async cancelTurn(target?: ThreadTarget): Promise<void> {
		const prevThread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!prevThread) {
			if (!target) return;
			const pendingCancel =
				this.#pendingOptimisticCancels[`${target.machine}::${target.threadId}`];
			if (pendingCancel) {
				pendingCancel();
				return;
			}
			if (target.threadId.startsWith('opt-thr-')) {
				this.#cancelledOptimisticThreadIds[target.threadId] = true;
				return;
			}
			const res = await api.cancelTurn(target.machine, target.threadId);
			this.#applyMutationResult(res);
			return;
		}
		const { machine, id } = prevThread;
		const pendingCancel = this.#pendingOptimisticCancels[`${machine}::${id}`];
		if (pendingCancel) {
			pendingCancel();
			return;
		}
		const resolvedTarget: ThreadTarget = { machine, threadId: id };
		const nextTurns = (Array.isArray(prevThread.turns) ? prevThread.turns : []).map((t) =>
			t.streaming ? { ...t, streaming: false } : t
		);
		const optimistic: ThreadDetail = {
			...prevThread,
			status: 'idle',
			bucket: prevThread.settled ? 'settled' : 'ready',
			turns: nextTurns
		};
		this.#applyOptimisticThreadDetail(optimistic);
		this.#cancelledByOwner = { machine, id, at: Date.now() };
		this.#upsertThreadSummary(extractSummary(optimistic));
		if (id.startsWith('opt-thr-')) {
			this.#cancelledOptimisticThreadIds[id] = true;
			return;
		}
		try {
			const res = await api.cancelTurn(machine, id);
			this.#applyMutationResult(res);
		} catch (err) {
			if (this.getThreadDetail(resolvedTarget)?.id === id) {
				this.#applyOptimisticThreadDetail(prevThread);
				this.#upsertThreadSummary(extractSummary(prevThread));
			}
			throw err;
		}
	}

	async updateThreadSettings(
		patch: UpdateThreadRequest,
		machineOrTarget?: string | ThreadTarget,
		threadId?: string
	): Promise<void> {
		const targetMachine =
			typeof machineOrTarget === 'object' && machineOrTarget !== null
				? machineOrTarget.machine
				: (machineOrTarget ?? this.#activeThread?.machine ?? this.#activeMachineSlug);
		const targetId =
			typeof machineOrTarget === 'object' && machineOrTarget !== null
				? machineOrTarget.threadId
				: (threadId ?? this.#activeThread?.id ?? this.#activeThreadId);
		if (!targetMachine || !targetId) return;

		const { thread } = await api.updateThread(targetMachine, targetId, patch);
		this.#upsertThreadSummary(thread);
		let patchedSlot = false;
		if (
			this.#activeThread &&
			this.#activeThread.id === targetId &&
			this.#activeThread.machine === targetMachine
		) {
			this.#setActiveThreadDetail({ ...this.#activeThread, ...thread, hold: thread.hold }, false);
			patchedSlot = true;
		}
		if (
			this.#splitThread &&
			this.#splitThread.id === targetId &&
			this.#splitThread.machine === targetMachine
		) {
			this.#setSplitThreadDetail({ ...this.#splitThread, ...thread, hold: thread.hold }, false);
			patchedSlot = true;
		}
		if (!patchedSlot) {
			const cached = workspaceThreadCache.getDetail(targetMachine, targetId)?.detail;
			if (cached) {
				workspaceThreadCache.setDetail({ ...cached, ...thread, hold: thread.hold });
			}
		}
		if (
			patch.worktree !== undefined &&
			targetMachine === this.#activeMachineSlug &&
			(!this.#activeThread || this.#activeThread.id === targetId)
		) {
			this.#syncThreadWorktree(patch.worktree, { forceRefresh: true });
		}
	}

	/** Subscribes the owner to a thread, or ends the subscription (DECISIONS I-2617). */
	async toggleThreadSubscribed(thread: ThreadSummary): Promise<void> {
		// This runs inside the click, which is when a browser lets the page unlock sound.
		if (!thread.subscribed) primeChime();
		try {
			await this.updateThreadSettings(
				{ subscribed: !thread.subscribed },
				thread.machine,
				thread.id
			);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not update the subscription');
		}
	}

	/** Saves where the owner dropped a thread in the rail (DECISIONS I-2621). */
	async setThreadRailPosition(thread: ThreadSummary, position: number): Promise<void> {
		const previous = thread.rail_position;
		this.#upsertThreadSummary({ ...thread, rail_position: position });
		try {
			await this.updateThreadSettings({ rail_position: position }, thread.machine, thread.id);
		} catch (err) {
			this.#upsertThreadSummary({ ...thread, rail_position: previous });
			toast.error(err instanceof Error ? err.message : 'Could not move the thread');
		}
	}

	async forkThread(turnIndex: number, machine?: string, threadId?: string): Promise<void> {
		const targetMachine = machine ?? this.#activeThread?.machine ?? this.#activeMachineSlug;
		const targetId = threadId ?? this.#activeThread?.id ?? this.#activeThreadId;
		if (!targetMachine || !targetId) return;

		const { thread } = await api.forkThread(targetMachine, targetId, {
			turn_index: turnIndex
		});
		this.#draftNewThread = false;
		this.#findInThreadOpen = false;
		this.#activeMachineSlug = thread.machine;
		this.#activeThreadId = thread.id;
		recordLastOpenThread(thread.machine, thread.id);
		this.#setActiveThreadDetail(thread, false);
		this.#upsertThreadSummary(extractSummary(thread));
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
		}
		toast.success('Branched thread');
		this.#composerFocusNonce += 1;
		this.#scheduleComposerAttachmentHydration();
	}

	async startSideChat(question: string): Promise<void> {
		await this.askAside(question);
	}

	async askAside(question: string): Promise<void> {
		const trimmed = question.trim();
		if (!trimmed) return;

		const thread = !this.#draftNewThread ? this.#activeThread : undefined;
		const machine = thread?.machine ?? this.#activeMachineSlug;
		if (!machine) {
			toast.error('Select a machine before asking a side question');
			return;
		}
		const scope = thread ? `${machine}::${thread.id}` : `${machine}::draft`;

		// Abort any previous in-flight aside for this scope.
		this.#asideAborts[scope]?.abort();
		const controller = new AbortController();
		this.#asideAborts[scope] = controller;

		const entryId = `aside-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
		const agent = thread?.agent ?? this.draftAgent;
		const model = thread?.model || this.draftModel || undefined;
		const worktree =
			thread?.worktree ||
			this.#activeWorktreeOverride ||
			this.#gitState?.active_worktree ||
			undefined;

		const nextMap: Record<string, AsideEntry> = {
			...this.#asideByScope,
			[scope]: {
				id: entryId,
				machine,
				threadId: thread?.id,
				question: trimmed,
				answerMd: '',
				agent,
				model,
				status: 'loading',
				createdAt: Date.now()
			}
		};
		// Cap in-memory ephemeral aside entries across scopes.
		const keys = Object.keys(nextMap);
		if (keys.length > 16) {
			keys.sort((a, b) => (nextMap[a]?.createdAt ?? 0) - (nextMap[b]?.createdAt ?? 0));
			for (const stale of keys.slice(0, keys.length - 16)) {
				if (stale !== scope) delete nextMap[stale];
			}
		}
		this.#asideByScope = nextMap;
		if (this.#asideHiddenByScope[scope]) {
			const nextHidden = { ...this.#asideHiddenByScope };
			delete nextHidden[scope];
			this.#asideHiddenByScope = nextHidden;
		}

		try {
			await this.#ensureHostedMachineAwake(machine);
			if (controller.signal.aborted) return;

			const res = thread
				? await api.askThreadAside(
						machine,
						thread.id,
						{ question: trimmed, agent, model },
						controller.signal
					)
				: await api.askMachineAside(
						machine,
						{ question: trimmed, agent, model, worktree },
						controller.signal
					);

			if (controller.signal.aborted || this.#asideByScope[scope]?.id !== entryId) {
				return;
			}
			this.#asideByScope = {
				...this.#asideByScope,
				[scope]: {
					id: entryId,
					machine,
					threadId: thread?.id,
					question: res.question || trimmed,
					answerMd: res.answer_md,
					agent: res.agent || agent,
					model: res.model || model,
					durationMs: res.duration_ms,
					status: 'ready',
					createdAt: Date.now()
				}
			};
		} catch (err) {
			if (controller.signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
				return;
			}
			if (this.#asideByScope[scope]?.id !== entryId) {
				return;
			}
			const isOlderDaemon = err instanceof api.WorkspaceApiError && err.status === 404;
			const message = isOlderDaemon
				? 'Restart or update this machine’s Workspace service to answer side questions.'
				: err instanceof Error
					? err.message
					: 'Side question failed';
			this.#asideByScope = {
				...this.#asideByScope,
				[scope]: {
					id: entryId,
					machine,
					threadId: thread?.id,
					question: trimmed,
					answerMd: '',
					agent,
					model,
					status: 'error',
					errorMessage: message,
					createdAt: Date.now()
				}
			};
		} finally {
			if (this.#asideAborts[scope] === controller) {
				delete this.#asideAborts[scope];
			}
		}
	}

	dismissAside(): void {
		const scope = this.#currentAsideScope();
		if (!scope) return;
		this.#asideAborts[scope]?.abort();
		delete this.#asideAborts[scope];

		const current = this.#asideByScope[scope];
		if (!current) return;
		if (current.status === 'ready') {
			this.#asideHiddenByScope = { ...this.#asideHiddenByScope, [scope]: true };
			return;
		}
		const next = { ...this.#asideByScope };
		delete next[scope];
		this.#asideByScope = next;
	}

	reopenLastAside(): boolean {
		const scope = this.#currentAsideScope();
		if (!scope || !this.#asideHiddenByScope[scope]) return false;
		const entry = this.#asideByScope[scope];
		if (!entry || entry.status !== 'ready') return false;
		const nextHidden = { ...this.#asideHiddenByScope };
		delete nextHidden[scope];
		this.#asideHiddenByScope = nextHidden;
		return true;
	}

	async branchAsideIntoThread(): Promise<void> {
		const aside = this.activeAside;
		if (!aside) return;
		const question = aside.question.trim();
		if (!question) return;

		this.dismissAside();
		const thread = !this.#draftNewThread ? this.#activeThread : undefined;
		if (thread && thread.turns.length > 0) {
			const latestIdx = thread.turns.length - 1;
			await this.forkThread(latestIdx, thread.machine, thread.id);
			await this.sendMessage(question, { mode: 'send' });
			return;
		}
		await this.createThread({
			machine: aside.machine,
			agent: aside.agent ?? this.draftAgent,
			model: aside.model || this.draftModel || undefined,
			prompt: question
		});
	}

	/**
	 * Starts a compaction of the active thread. It throws when it cannot start,
	 * so the caller can hand the person's text back; the row in the thread, not
	 * a toast, says how it ended (docs/interfaces/workspace-compaction.md).
	 */
	async compactThread(instructions?: string, target?: ThreadTarget): Promise<void> {
		const thread = target ? this.getThreadDetail(target) : this.#activeThread;
		if (!thread || (!target && this.#draftNewThread) || thread.turns.length === 0) {
			throw new Error('Nothing to compact yet.');
		}
		if (thread.status === 'working') {
			throw new Error('Wait for this turn to end, then compact.');
		}
		const { machine, id, agent } = thread;
		const resolvedTarget: ThreadTarget = { machine, threadId: id };
		const targetKey = `${machine}::${id}`;
		if (this.#sendingTargets[targetKey]) return;
		const endSending = this.#beginSending(targetKey);
		try {
			await this.#ensureHostedMachineAwake(machine);
			const res = await api.compactThread(machine, id, instructions?.trim() || undefined);
			// A compaction that ends at once can beat this answer here. The answer
			// still says "running": keep what the event said and ask the machine.
			const started = res.compact?.turn ?? res.thread?.turns[res.thread.turns.length - 1];
			const cur = this.getThreadDetail(resolvedTarget);
			const known =
				started && cur?.id === id
					? cur.turns.find((t) => t.id === started.id)
					: undefined;
			if (known && !known.streaming && started?.streaming) {
				void this.refreshThread(resolvedTarget);
				return;
			}
			this.#applyMutationResult(res);
		} catch (err) {
			if (err instanceof api.WorkspaceApiError && err.code === 'compact_unsupported') {
				const label =
					this.agentsForMachine(machine).find((a) => a.kind === agent)?.label ?? 'This agent';
				throw new Error(`${label} cannot compact here. /clear starts a fresh session.`);
			}
			throw err;
		} finally {
			endSending();
		}
	}

	/** The inline `!` command that runs for a thread now. */
	runningShellCommand(target?: ThreadTarget): RunningShellCommand | undefined {
		return this.#runningShells[this.#draftKeyFor(target)];
	}

	async runShellCommand(command: string, target?: ThreadTarget): Promise<void> {
		const cmd = command.trim();
		if (!cmd) return;
		const targetKey = this.#draftKeyFor(target);
		if (this.#sendingTargets[targetKey]) return;
		if (this.#runningShells[targetKey]) {
			throw new Error('Wait for the last command to finish, or run this one in a terminal.');
		}
		// Beside a thread that is there, the composer stays free: a command can take
		// 50 seconds, and the agent may need a message before that.
		const beside = Boolean(target?.threadId ?? (!this.#draftNewThread && this.#activeThread?.id));
		this.#runningShells = { ...this.#runningShells, [targetKey]: { command: cmd, startedAt: Date.now() } };
		const endSending = beside ? () => {} : this.#beginSending(targetKey);
		let endCreatedSending: (() => void) | null = null;
		try {
			const machine = target?.machine ?? this.#activeThread?.machine ?? this.#activeMachineSlug;
			let threadId = target?.threadId ?? (!this.#draftNewThread ? this.#activeThread?.id : undefined);
			if (!machine) return;
			await this.#ensureHostedMachineAwake(machine);
			if (!threadId) {
				const { thread: created } = await api.createThread(machine, {
					agent: this.draftAgent,
					model: this.draftModel,
					effort: this.draftEffort,
					worktree: this.#activeWorktreeOverride || this.#gitState?.active_worktree || undefined,
					title: `! ${cmd.slice(0, 48)}`
				});
				const createdTargetKey = `${machine}::${created.id}`;
				if (createdTargetKey !== targetKey) {
					endCreatedSending = this.#beginSending(createdTargetKey);
				}
				this.#draftNewThread = false;
				this.#activeThreadId = created.id;
				recordLastOpenThread(machine, created.id);
				this.#setActiveThreadDetail(created, false);
				this.#upsertThreadSummary(extractSummary(created));
				threadId = created.id;
			}
			const res = await api.runThreadShell(machine, threadId, cmd);
			this.#applyMutationResult(res);
			if (!beside) this.#clearDraftKey(`${machine}::${threadId}`, { flush: false });
		} finally {
			const left = { ...this.#runningShells };
			delete left[targetKey];
			this.#runningShells = left;
			endCreatedSending?.();
			endSending();
		}
	}

	async renameThread(title: string, machine?: string, threadId?: string): Promise<void> {
		const trimmed = title.trim();
		if (!trimmed) return;
		await this.updateThreadSettings({ title: trimmed }, machine, threadId);
		toast('Renamed');
	}

	isRegeneratingTitle(machine: string, threadId: string): boolean {
		return Boolean(this.#regeneratingTitles[`${machine}::${threadId}`]);
	}

	async regenerateThreadTitle(machine?: string, threadId?: string): Promise<void> {
		const targetMachine = machine ?? this.#activeThread?.machine ?? this.#activeMachineSlug;
		const targetId = threadId ?? this.#activeThread?.id ?? this.#activeThreadId;
		if (!targetMachine || !targetId) return;

		const key = `${targetMachine}::${targetId}`;
		if (this.#regeneratingTitles[key]) return;
		this.#regeneratingTitles = { ...this.#regeneratingTitles, [key]: true };
		try {
			const { thread } = await api.regenerateThreadTitle(targetMachine, targetId);
			this.#upsertThreadSummary(thread);
			if (goalsClient.byLead(targetId, targetMachine)) {
				this.#syncGoalGroups();
			}
			if (
				this.#activeThread &&
				this.#activeThread.id === targetId &&
				this.#activeThread.machine === targetMachine
			) {
				this.#setActiveThreadDetail({ ...this.#activeThread, ...thread, hold: thread.hold }, false);
			}
			if (
				this.#splitThread &&
				this.#splitThread.id === targetId &&
				this.#splitThread.machine === targetMachine
			) {
				this.#setSplitThreadDetail({ ...this.#splitThread, ...thread, hold: thread.hold }, false);
			}
			toast('Title updated');
		} finally {
			const next = { ...this.#regeneratingTitles };
			delete next[key];
			this.#regeneratingTitles = next;
		}
	}

	async deleteThread(machine?: string, threadId?: string): Promise<void> {
		const targetMachine = machine ?? this.#activeThread?.machine ?? this.#activeMachineSlug;
		const targetId = threadId ?? this.#activeThread?.id ?? this.#activeThreadId;
		if (!targetMachine || !targetId) return;

		await api.deleteThread(targetMachine, targetId);
		this.#clearDraftKey(`${targetMachine}::${targetId}`);
		workspaceThreadCache.removeThread(targetMachine, targetId);
		forgetScroll(scrollKey(targetMachine, targetId));
		pruneLastOpenThread(targetMachine, targetId);
		this.#threads = this.#threads.filter(
			(t) => !(t.id === targetId && t.machine === targetMachine)
		);
		toast('Deleted');
		threadHistory.forget(targetMachine, targetId);
		const neighbourTab = deskTabs.close(targetMachine, targetId);
		deskTabs.forget(targetMachine, targetId);

		if (
			this.#matchesSideThread(targetMachine, targetId) ||
			this.#isSplitTarget(targetMachine, targetId)
		) {
			this.#clearSplitThreadState();
			if (this.#inspectorMode === 'thread') {
				this.inspectorMode = null;
			}
		}

		if (targetId === this.#activeThreadId && targetMachine === this.#activeMachineSlug) {
			const openThreads = this.#threads.filter((t) => !t.settled);
			// The tab beside the one that went takes the centre, as it does on a close.
			const next =
				(neighbourTab &&
					openThreads.find(
						(t) => t.machine === neighbourTab.machine && t.id === neighbourTab.threadId
					)) ||
				openThreads.find((t) => t.machine === targetMachine) ||
				openThreads[0];
			if (next) {
				await this.selectThread(next.machine, next.id);
			} else {
				this.startDraftThread(targetMachine);
			}
		}
	}

	/**
	 * Marks done, reopens or deletes many threads, one request per machine, and applies the
	 * result to the thread list in one step. It reports what failed and never throws; the
	 * caller words the toast.
	 */
	async batchThreads(
		targets: Array<{ machine: string; id: string }>,
		action: BatchThreadAction,
		/** `stay`: the open thread stays open when it is among those marked done. */
		opts?: { stay?: boolean }
	): Promise<{
		succeeded: Array<{ machine: string; id: string }>;
		failed: Array<{ machine: string; id: string; error: string }>;
	}> {
		const succeeded: Array<{ machine: string; id: string }> = [];
		const failed: Array<{ machine: string; id: string; error: string }> = [];
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral grouping map
		const byMachine = new Map<string, string[]>();
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral dedupe set
		const seen = new Set<string>();
		for (const target of targets) {
			if (!target.machine || !target.id) continue;
			const key = `${target.machine}::${target.id}`;
			if (seen.has(key)) continue;
			seen.add(key);
			const ids = byMachine.get(target.machine);
			if (ids) ids.push(target.id);
			else byMachine.set(target.machine, [target.id]);
		}
		if (byMachine.size === 0) return { succeeded, failed };

		// Read before the request: the daemon's own thread.deleted event can clear the open
		// thread while the answer is still on its way.
		const activeId = this.#draftNewThread ? undefined : this.#activeThreadId;
		const activeMachine = this.#activeThread?.machine ?? this.#activeMachineSlug;

		await Promise.all(
			Array.from(byMachine, async ([machine, ids]) => {
				try {
					const res = await api.batchThreads(machine, action, ids);
					// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local, never rendered
					const wanted = new Set(ids);
					for (const id of res.succeeded ?? []) {
						if (wanted.delete(id)) succeeded.push({ machine, id });
					}
					for (const item of res.failed ?? []) {
						if (wanted.delete(item.id)) {
							failed.push({ machine, id: item.id, error: item.error || 'Request failed' });
						}
					}
					// An id the daemon left out of both lists did not change.
					for (const id of wanted) failed.push({ machine, id, error: 'Request failed' });
				} catch (err) {
					const error = err instanceof Error && err.message ? err.message : 'Request failed';
					for (const id of ids) failed.push({ machine, id, error });
				}
			})
		);
		if (succeeded.length === 0) return { succeeded, failed };

		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
		const done = new Set(succeeded.map((t) => `${t.machine}::${t.id}`));
		const stillThere = this.#activeThreadId === activeId || this.#activeThreadId === undefined;
		const activeHit = Boolean(
			activeId &&
				activeMachine &&
				stillThere &&
				!this.#draftNewThread &&
				done.has(`${activeMachine}::${activeId}`)
		);
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral set
		const touchedMachines = new Set(succeeded.map((t) => t.machine));

		if (action === 'delete') {
			for (const t of succeeded) {
				this.#clearDraftKey(`${t.machine}::${t.id}`);
				workspaceThreadCache.removeThread(t.machine, t.id);
				forgetScroll(scrollKey(t.machine, t.id));
				pruneLastOpenThread(t.machine, t.id);
				deskTabs.forget(t.machine, t.id);
			}
			this.#threads = this.#threads.filter((t) => !done.has(`${t.machine}::${t.id}`));
			for (const machine of touchedMachines) this.#noteLiveThreadIndex(machine);
			if (
				(this.#sideThread &&
					done.has(`${this.#sideThread.machine}::${this.#sideThread.threadId}`)) ||
				(this.#splitThread && done.has(`${this.#splitThread.machine}::${this.#splitThread.id}`))
			) {
				this.#clearSplitThreadState();
				if (this.#inspectorMode === 'thread') {
					this.inspectorMode = null;
				}
			}
			if (activeHit && activeMachine) {
				this.#activeThreadId = undefined;
				this.#activeThread = undefined;
				this.#activeThreadFromCache = false;
				await this.#openNextThreadAfter(activeMachine);
			}
			return { succeeded, failed };
		}

		const settled = action === 'settle';
		const nowIso = nowIsoString();
		let activePatched: ThreadSummary | undefined;
		let splitPatched: ThreadSummary | undefined;
		const next = this.#threads.map((t) => {
			if (!done.has(`${t.machine}::${t.id}`)) return t;
			if (settled && !(opts?.stay && activeHit && t.id === activeId && t.machine === activeMachine)) {
				pruneLastOpenThread(t.machine, t.id);
			}
			const patched: ThreadSummary = settled
				? { ...t, settled: true, bucket: 'settled' }
				: {
						...t,
						settled: false,
						unsettled_at: nowIso,
						bucket:
							t.status === 'needs_you' ? 'needs_you' : t.status === 'working' ? 'active' : 'ready'
					};
			workspaceThreadCache.upsertSummary(patched);
			if (activeHit && t.id === activeId && t.machine === activeMachine) activePatched = patched;
			if (this.#splitThread && t.id === this.#splitThread.id && t.machine === this.#splitThread.machine) {
				splitPatched = patched;
			}
			return patched;
		});
		this.#threads = sortThreads(next, activeId);
		for (const machine of touchedMachines) this.#noteLiveThreadIndex(machine);
		if (activePatched && this.#activeThread && this.#activeThread.id === activePatched.id) {
			this.#setActiveThreadDetail({ ...this.#activeThread, ...activePatched }, false);
		}
		if (
			splitPatched &&
			this.#splitThread &&
			this.#splitThread.id === splitPatched.id &&
			this.#splitThread.machine === splitPatched.machine
		) {
			this.#setSplitThreadDetail({ ...this.#splitThread, ...splitPatched }, false);
		}
		if (settled && activeHit && activeMachine && !opts?.stay) {
			await this.#openNextThreadAfter(activeMachine, { settledOnPhone: true });
		}
		return { succeeded, failed };
	}

	/** After the open thread was marked done or deleted: the next open thread, or a new one. */
	async #openNextThreadAfter(
		machine: string,
		opts?: { settledOnPhone?: boolean }
	): Promise<void> {
		const openThreads = this.#threads.filter((t) => !t.settled && t.bucket !== 'settled');
		const next = openThreads.find((t) => t.machine === machine) ?? openThreads[0];
		try {
			if (opts?.settledOnPhone && isMobileViewport()) {
				if (next) {
					await this.selectThread(next.machine, next.id);
				} else {
					this.#activeThreadId = undefined;
					this.#activeThread = undefined;
					this.#draftNewThread = true;
				}
				this.#mobileTab = 'inbox';
			} else if (next) {
				await this.selectThread(next.machine, next.id);
			} else {
				this.startDraftThread(machine);
			}
		} catch {
			// The batch already succeeded; a thread that fails to open reports through its own path.
		}
	}

	// ---------- Inspector, Preview & Composer Context ----------

	openInspector(mode: InspectorMode): void {
		// Commit diffs and side threads open from goal/rail clicks, never from a link or storage.
		const normalized =
			mode === 'commit' || mode === 'thread' ? mode : (normalizeInspectorMode(mode) ?? 'machine');
		this.inspectorMode = normalized;
		if (normalized === 'preview') {
			void this.refreshPorts({ fresh: true });
		} else if (normalized === 'machine') {
			void this.refreshGovernance();
		}

		if (isMobileViewport()) {
			if (normalized === 'diff') {
				this.#mobileTab = 'diff';
			} else if (normalized === 'preview' || normalized === 'browser') {
				this.#mobileTab = 'preview';
			} else if (normalized === 'machine' || normalized === 'commit') {
				// A commit's diff is a pane on a phone, in the place the Machine panel has.
				this.#mobileTab = 'project';
			}
		}
	}

	toggleInspector(mode: InspectorMode): void {
		const normalized = normalizeInspectorMode(mode) ?? 'machine';
		if (this.#inspectorMode === normalized) {
			if (!isMobileViewport()) {
				this.inspectorMode = null;
			}
		} else {
			this.openInspector(normalized);
		}
	}

	toggleInspectorFullWidth(): void {
		if (isMobileViewport() || this.#inspectorMode === null) return;
		this.#inspectorFullWidth = !this.#inspectorFullWidth;
	}

	openBrowser(): void {
		this.#previewPortUserPicked = false;
		this.#previewTarget = { kind: 'browser' };
		this.openInspector('browser');
	}

	openPortPreview(port: number, opts?: { userPicked?: boolean; path?: string }): void {
		if (opts?.userPicked !== undefined) {
			this.#previewPortUserPicked = opts.userPicked;
		}
		const normalizedPath = normalizePreviewPath(opts?.path) || undefined;
		this.#previewTarget = normalizedPath
			? { kind: 'port', port, path: normalizedPath }
			: { kind: 'port', port };
		this.openInspector('preview');
	}

	openSharedBrowser(): void {
		this.openBrowser();
	}

	// ---------- Desk tabs: what stands beside the centre's thread ----------

	/** You answered in it: its tab stays, and so does the tab you answered a worker from. */
	#keepAnsweredTab(machine: string, approval: PendingApproval | undefined): void {
		if (approval?.thread_id) deskTabs.keep(machine, approval.thread_id);
		if (this.#activeThreadId && machine === this.#activeMachineSlug) {
			deskTabs.keep(machine, this.#activeThreadId);
		}
	}

	/** The dock, the side thread, the file tabs, the Preview target and the shown terminal, as they are. */
	snapshotDesk(): Omit<Desk, 'terminalOpen'> {
		const machine = this.#activeMachineSlug;
		const tabs = this.#openFileTabs.filter((t) => t.machine === machine).slice(-MAX_DESK_FILES);
		const side = this.#sideThread;
		const proof = this.#commitProof;
		const mobile = this.#mobileTab;
		return {
			dock: this.#inspectorMode,
			dockPct: this.#inspectorWidthPct,
			machinePx: this.#machineInspectorWidthPx,
			side: side ? { machine: side.machine, threadId: side.threadId, kept: this.#sideThreadPinned } : null,
			commit: proof ? { ...proof } : null,
			files: tabs.map((t) => ({
				path: t.path,
				worktree: t.worktree,
				startLine: t.startLine,
				endLine: t.endLine,
				viewMode: t.viewMode,
				isPreview: t.isPreview || undefined
			})),
			shownFile: tabs.findIndex((t) => t.id === this.#activeFileTabId),
			preview: { ...this.#previewTarget },
			previewPicked: this.#previewPortUserPicked,
			terminalId: this.#activeTerminalId,
			phonePanel: mobile === 'preview' || mobile === 'project' ? mobile : undefined
		};
	}

	/**
	 * Puts a tab's desk back beside its thread, in one step and with no motion. Your click on the
	 * tab asked for this; nothing else calls it. The keyboard stays in the centre.
	 */
	applyDesk(desk: Desk): void {
		const machine = this.#activeMachineSlug;
		if (!machine) return;
		if (isMobileViewport()) {
			// A phone shows one panel at a time: the tab comes back on the one it had up.
			if (desk.phonePanel === 'preview' || desk.phonePanel === 'project') {
				this.mobileTab = desk.phonePanel;
			}
			return;
		}

		// A file that is open already keeps its tab, so its view does not load again.
		const open = this.#openFileTabs.filter((t) => t.machine === machine);
		const files: OpenFileTab[] = desk.files.slice(0, MAX_DESK_FILES).map((f) => {
			const had = open.find((t) => t.path === f.path && t.worktree === f.worktree);
			return {
				id: had?.id ?? `ft-${++this.#fileTabSeq}`,
				machine,
				path: f.path,
				name: f.path ? fileBaseName(f.path) : fileBaseName(f.worktree || machine || '~'),
				worktree: f.worktree,
				isPreview: Boolean(f.isPreview),
				startLine: f.startLine,
				endLine: f.endLine,
				viewMode: f.viewMode,
				nonce: had?.nonce ?? 1
			};
		});
		this.#openFileTabs = files;
		this.#activeFileTabId = (files[desk.shownFile] ?? files[0])?.id ?? null;

		this.#inspectorWidthPct = desk.dockPct;
		this.#machineInspectorWidthPx = desk.machinePx;

		this.#previewTarget = { ...desk.preview };
		this.#previewPortUserPicked = desk.previewPicked || desk.preview.kind === 'port';
		if (desk.terminalId) this.#activeTerminalId = desk.terminalId;

		// The side thread belongs to its tab and comes back with it.
		const side = desk.side;
		const sideLives =
			side &&
			!(side.machine === machine && side.threadId === this.#activeThreadId) &&
			this.#threads.some((t) => t.machine === side.machine && t.id === side.threadId);
		if (side && sideLives) {
			if (!this.#matchesSideThread(side.machine, side.threadId)) {
				this.openSideThread(side.machine, side.threadId, { pin: side.kept });
			}
			this.#sideThreadPinned = side.kept;
			this.#focusedPane = 'main';
		} else if (this.#sideThread) {
			this.#clearSplitThreadState();
		}

		this.#commitProof = desk.commit && desk.commit.machine === machine ? { ...desk.commit } : null;

		let dock = desk.dock;
		if (dock === 'file' && files.length === 0) dock = null;
		if (dock === 'thread' && !this.#sideThread) dock = null;
		if (dock === 'commit' && !this.#commitProof) dock = null;
		this.#inspectorFullWidth = false;
		if (dock !== this.#inspectorMode) this.inspectorMode = dock;
		if (dock === 'preview') void this.refreshPorts({ fresh: true });
		else if (dock === 'machine') void this.refreshGovernance();
	}

	#resetFileViewerForMachineSwitch(): void {
		this.#openFileTabs = [];
		this.#activeFileTabId = null;
		this.#mobileFileOpen = false;
		this.#commitProof = null;
		// A side thread on the machine being opened stays; one on a machine left behind goes.
		const keepSide = this.#sideThread?.machine === this.#activeMachineSlug;
		if (!keepSide) this.#clearSplitThreadState();
		if (
			this.#inspectorMode === 'file' ||
			this.#inspectorMode === 'commit' ||
			(this.#inspectorMode === 'thread' && !keepSide)
		) {
			this.#inspectorMode = null;
			this.#inspectorFullWidth = false;
		}
		fsBlobCache.clear();
	}

	openFile(
		path: string,
		opts?: {
			startLine?: number;
			endLine?: number;
			pin?: boolean;
			worktree?: string;
			viewMode?: FileViewMode;
		}
	): void {
		const machine = this.#activeMachineSlug;
		if (!machine) return;
		const cleanPath = (path ?? '').trim();
		const worktree = opts?.worktree ?? this.activeWorktreePath;
		const name = cleanPath ? fileBaseName(cleanPath) : fileBaseName(worktree || machine || '~');

		const existingIdx = this.#openFileTabs.findIndex(
			(t) => t.machine === machine && t.path === cleanPath
		);
		if (existingIdx >= 0) {
			const existing = this.#openFileTabs[existingIdx];
			const updated: OpenFileTab = {
				...existing,
				worktree: worktree ?? existing.worktree,
				isPreview: opts?.pin ? false : existing.isPreview,
				startLine: opts?.startLine !== undefined ? opts.startLine : existing.startLine,
				endLine:
					opts?.startLine !== undefined
						? opts.endLine
						: opts?.endLine !== undefined
							? opts.endLine
							: existing.endLine,
				viewMode: opts?.viewMode ?? existing.viewMode,
				nonce: existing.nonce + 1
			};
			const next = [...this.#openFileTabs];
			next[existingIdx] = updated;
			this.#openFileTabs = next;
			this.#activeFileTabId = updated.id;
		} else {
			const previewIdx = !opts?.pin
				? this.#openFileTabs.findIndex((t) => t.machine === machine && t.isPreview)
				: -1;
			const tab: OpenFileTab = {
				id: `ft-${++this.#fileTabSeq}`,
				machine,
				path: cleanPath,
				name,
				worktree,
				isPreview: !opts?.pin,
				startLine: opts?.startLine,
				endLine: opts?.endLine,
				viewMode: opts?.viewMode,
				nonce: 1
			};
			if (previewIdx >= 0) {
				const next = [...this.#openFileTabs];
				next[previewIdx] = tab;
				this.#openFileTabs = next;
			} else {
				const next = [...this.#openFileTabs, tab];
				const MAX_FILE_TABS = 12;
				while (next.length > MAX_FILE_TABS) {
					const evictIdx = next.findIndex((t) => t.isPreview && t.id !== tab.id);
					if (evictIdx >= 0) {
						next.splice(evictIdx, 1);
					} else {
						next.shift();
					}
				}
				this.#openFileTabs = next;
			}
			this.#activeFileTabId = tab.id;
		}

		if (isMobileViewport()) {
			this.#mobileFileOpen = true;
		} else {
			this.inspectorMode = 'file';
		}
	}

	pinFileTab(id: string): void {
		const idx = this.#openFileTabs.findIndex((t) => t.id === id);
		if (idx < 0 || !this.#openFileTabs[idx].isPreview) return;
		const next = [...this.#openFileTabs];
		next[idx] = { ...next[idx], isPreview: false };
		this.#openFileTabs = next;
	}

	selectFileTab(id: string): void {
		const tab = this.#openFileTabs.find((t) => t.id === id);
		if (!tab) return;
		this.#activeFileTabId = id;
		if (isMobileViewport()) {
			this.#mobileFileOpen = true;
		} else {
			this.inspectorMode = 'file';
		}
	}

	updateFileTab(
		id: string,
		patch: Partial<
			Pick<OpenFileTab, 'path' | 'name' | 'viewMode' | 'isPreview' | 'startLine' | 'endLine'>
		>
	): void {
		const idx = this.#openFileTabs.findIndex((t) => t.id === id);
		if (idx < 0) return;
		const next = [...this.#openFileTabs];
		next[idx] = { ...next[idx], ...patch };
		this.#openFileTabs = next;
	}

	closeFileTab(id: string): void {
		const idx = this.#openFileTabs.findIndex((t) => t.id === id);
		if (idx < 0) return;
		const next = this.#openFileTabs.filter((t) => t.id !== id);
		this.#openFileTabs = next;
		if (next.length === 0) {
			this.#activeFileTabId = null;
			this.closeFileViewer();
			return;
		}
		if (this.#activeFileTabId === id) {
			const fallback = next[Math.min(idx, next.length - 1)];
			this.#activeFileTabId = fallback.id;
		}
	}

	closeFileViewer(): void {
		this.#mobileFileOpen = false;
		if (this.#inspectorMode === 'file') {
			this.inspectorMode = null;
		}
	}

	quoteFileLinesToComposer(displayPath: string, startLine: number, endLine?: number): void {
		const snippet = formatFileQuote(displayPath, startLine, endLine);
		const current = this.composerDraft;
		if (!current) {
			this.composerDraft = snippet;
		} else {
			const sep = /\s$/.test(current) ? '' : ' ';
			this.composerDraft = `${current}${sep}${snippet}`;
		}
		if (isMobileViewport()) {
			this.#mobileFileOpen = false;
			this.#mobileTab = 'chat';
		}
		this.#composerFocusNonce += 1;
		this.#scheduleComposerAttachmentHydration();
	}

	closeTopOverlay(): boolean {
		if (this.#newMachineModalOpen) {
			this.#newMachineModalOpen = false;
			return true;
		}
		if (this.#projectSwitcherOpen) {
			this.#projectSwitcherOpen = false;
			return true;
		}
		if (this.#paletteOpen) {
			this.#paletteOpen = false;
			return true;
		}
		if (this.#findInThreadOpen) {
			this.#findInThreadOpen = false;
			return true;
		}
		if (this.#settingsOpen) {
			this.#settingsOpen = false;
			return true;
		}
		if (this.activeAside) {
			this.dismissAside();
			return true;
		}
		if (isMobileViewport() && this.#mobileFileOpen) {
			this.#mobileFileOpen = false;
			return true;
		}
		if (this.#railOpen && isBrowser() && window.innerWidth < 1024) {
			this.railOpen = false;
			return true;
		}
		if (this.#inspectorMode !== null && !isMobileViewport()) {
			if (this.#inspectorFullWidth) {
				this.#inspectorFullWidth = false;
				return true;
			}
			this.inspectorMode = null;
			return true;
		}
		return false;
	}

	injectComposerContext(snippet: string): void {
		const clean = snippet.trim();
		if (!clean) return;
		const current = this.composerDraft.trimEnd();
		this.composerDraft = current ? `${current}\n\n${clean}\n` : `${clean}\n`;
		if (isMobileViewport()) {
			this.#mobileTab = 'chat';
		}
		this.#composerFocusNonce += 1;
		this.#scheduleComposerAttachmentHydration();
	}

	// ---------- Approvals, Grants, Lifecycle, Triggers & Snapshots ----------

	#reconcileClosedQuestionError(
		err: unknown,
		machine: string,
		approvalId: string,
		fallbackKind: PendingApproval['kind']
	): boolean {
		const existing = this.allPendingApprovals.find((a) => a.id === approvalId);
		const closed = extractClosedApprovalFromError(err, machine, approvalId, {
			...existing,
			kind: existing?.kind ?? fallbackKind
		});
		if (!closed) return false;
		this.#applyApprovalUpdate(closed);
		void Promise.allSettled([
			this.refreshFleet({ passive: true }),
			this.refreshThreads(),
			machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
		]);
		return true;
	}

	async decideApproval(
		machine: string,
		approvalId: string,
		decision: ApprovalDecision,
		duration_s?: number,
		scope?: string
	): Promise<void> {
		const approval_scope =
			decision === 'allow_once' ? 'once' : decision === 'allow_session' ? 'session' : undefined;
		try {
			const res = await api.decideApproval(machine, approvalId, {
				decision,
				allow_session: decision === 'allow_session' ? true : undefined,
				approval_scope,
				duration_s,
				scope
			});
			this.#applyApprovalUpdate(res.approval);
			this.#keepAnsweredTab(machine, res.approval);
			// Reconcile fleet, threads and governance in the background so the grant
			// button responds immediately instead of blocking on slow guest probes.
			void Promise.allSettled([
				this.refreshFleet({ passive: true }),
				this.refreshThreads(),
				machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
			]);
		} catch (err) {
			this.#reconcileClosedQuestionError(err, machine, approvalId, 'connector_grant');
			throw err;
		}
	}

	async answerQuestion(machine: string, approvalId: string, answer: string): Promise<void> {
		const trimmed = answer.trim();
		if (!trimmed) {
			throw new Error('Enter an answer before sending.');
		}
		try {
			const res = await api.decideApproval(machine, approvalId, {
				decision: 'answer',
				answer: trimmed,
				kind: 'question'
			});
			this.#applyApprovalUpdate(res.approval);
			this.#keepAnsweredTab(machine, res.approval);
			void Promise.allSettled([
				this.refreshFleet({ passive: true }),
				this.refreshThreads(),
				machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
			]);
		} catch (err) {
			this.#reconcileClosedQuestionError(err, machine, approvalId, 'question');
			throw err;
		}
	}

	async submitQuestionnaire(
		machine: string,
		approvalId: string,
		answers: Record<string, QuestionAnswer>
	): Promise<void> {
		try {
			const res = await api.decideApproval(machine, approvalId, {
				decision: 'submit',
				answers,
				kind: 'questionnaire'
			});
			this.#applyApprovalUpdate(res.approval);
			this.#keepAnsweredTab(machine, res.approval);
			void Promise.allSettled([
				this.refreshFleet({ passive: true }),
				this.refreshThreads(),
				machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
			]);
		} catch (err) {
			const closed = this.#reconcileClosedQuestionError(err, machine, approvalId, 'questionnaire');
			// Closed elsewhere is no news. An agent that stopped is: the answer went nowhere.
			if (closed && (err as { code?: unknown } | undefined)?.code !== 'question_gone') return;
			throw err;
		}
	}

	async cancelQuestionnaire(machine: string, approvalId: string): Promise<void> {
		try {
			const res = await api.decideApproval(machine, approvalId, {
				decision: 'cancel',
				kind: 'questionnaire'
			});
			this.#applyApprovalUpdate(res.approval);
			this.#keepAnsweredTab(machine, res.approval);
			void Promise.allSettled([
				this.refreshFleet({ passive: true }),
				this.refreshThreads(),
				machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
			]);
		} catch (err) {
			if (this.#reconcileClosedQuestionError(err, machine, approvalId, 'questionnaire')) {
				return;
			}
			throw err;
		}
	}

	async dismissQuestion(
		machine: string,
		approvalId: string,
		kind: 'question' | 'secret' = 'question'
	): Promise<void> {
		try {
			const res = await api.decideApproval(machine, approvalId, {
				decision: 'dismiss',
				kind
			});
			this.#applyApprovalUpdate(res.approval);
			this.#keepAnsweredTab(machine, res.approval);
			void Promise.allSettled([
				this.refreshFleet({ passive: true }),
				this.refreshThreads(),
				machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
			]);
		} catch (err) {
			if (this.#reconcileClosedQuestionError(err, machine, approvalId, kind)) {
				return;
			}
			throw err;
		}
	}

	async submitSecretPrompt(
		machine: string,
		approvalId: string,
		secretValue: string
	): Promise<void> {
		const normalized = secretValue.replace(/\r?\n$/, '');
		if (!normalized) {
			throw new Error('Paste a secret value before saving.');
		}
		const byteLen = new TextEncoder().encode(normalized).byteLength;
		if (byteLen > 64 * 1024) {
			throw new Error('Keep secret values under 64 KB.');
		}
		try {
			const res = await api.decideApproval(machine, approvalId, {
				decision: 'answer',
				secret_value_b64: encodeBase64(normalized),
				kind: 'secret'
			});
			this.#applyApprovalUpdate(res.approval);
			this.#keepAnsweredTab(machine, res.approval);
			void Promise.allSettled([
				this.refreshFleet({ passive: true }),
				this.refreshThreads(),
				machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
			]);
		} catch (err) {
			this.#reconcileClosedQuestionError(err, machine, approvalId, 'secret');
			throw err;
		}
	}

	holdApprovalQuestion(machine: string, approvalId: string): void {
		void api.holdApprovalQuestion(machine, approvalId).catch((err) => {
			this.#reconcileClosedQuestionError(err, machine, approvalId, 'question');
		});
	}

	async grantConnector(
		machine: string,
		connector: string,
		scope: string,
		duration_s: number
	): Promise<void> {
		await api.grantConnector(machine, { connector, scope, duration_s });
		await Promise.all([
			this.refreshFleet(),
			machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve()
		]);
		toast.success(`Granted ${connector}`);
	}

	async revokeGrant(machine: string, grantId: string): Promise<void> {
		await api.revokeGrant(machine, grantId);
		if (machine === this.#activeMachineSlug) {
			await this.refreshGovernance();
		}
		toast('Access revoked');
	}

	async runLifecycle(
		machine: string,
		action: LifecycleAction,
		keepAwake?: boolean,
		opts?: { swapFreezeProjectIds?: string[]; forCompose?: boolean }
	): Promise<void> {
		this.#activeLifecycleCount += 1;
		this.#syncFleetPollTimer();
		if (action === 'stop' || action === 'freeze' || action === 'pause') {
			if (this.#warmCacheMachine === machine) {
				this.#cancelWarmCache();
			}
			// Persist the active thread and flush the account thread-title index
			// while the machine is still running so stopped-machine search keeps
			// the latest titles and messages (DECISIONS I-2765).
			if (this.#activeThread && this.#activeThread.machine === machine) {
				workspaceThreadCache.setDetail(this.#activeThread, { persistPreview: true });
				// Its long step text is still on the machine. A stop does not wait long for it.
				await Promise.race([
					this.#saveForSearch(machine, this.#activeThread.id).catch(() => {}),
					new Promise((resolve) => setTimeout(resolve, 1500))
				]);
			}
			workspaceThreadCache.flush();
			await workspaceThreadCache.flushIndexDb().catch(() => {});
			if (action === 'stop' || action === 'freeze') {
				this.#noteLiveThreadIndex(machine, true);
				await this.#threadIndexPusher.flush().catch(() => {});
			}
			this.#dropQueriedMachine(machine);
		}
		if ((action === 'wake' || action === 'start') && !opts?.forCompose) {
			if (this.#prewakeSuppressedSlug === machine) {
				this.#prewakeSuppressedSlug = null;
			}
		}
		let updated: Machine;
		try {
			if (action === 'wake' || action === 'start') {
				const cur = this.#machines.find((m) => m.slug === machine);
				const tier = restingTierOf(cur) ?? (action === 'start' ? 'stopped' : 'paused');
				updated = await this.#wakeMachineSingleFlight(machine, action, tier, opts);
			} else {
				if (action === 'stop') {
					const cur = this.#machines.find((m) => m.slug === machine);
					if (cur && (cur.state === 'running' || cur.state === 'starting')) {
						this.#upsertMachine({ ...cur, state: 'stopping', resting: undefined });
					}
				}
				const res = await api.runLifecycle(machine, action, keepAwake, opts);
				updated = res.machine;
				this.#upsertMachine(updated);
			}
		} catch (err) {
			if ((action === 'wake' || action === 'start') && opts?.forCompose) {
				this.#prewakeSuppressedSlug = machine;
			}
			// Surface plan_limit / host_busy refusals from manual Wake/Start clicks
			// inline via #wakeError so Workspace offers Freeze-on-Swap (DECISIONS I-2581).
			if (
				(action === 'wake' || action === 'start') &&
				(isMemoryLimitError(err) || isHostBusyError(err)) &&
				(!opts?.forCompose || this.#activeMachineSlug === machine)
			) {
				const cur = this.#machines.find((m) => m.slug === machine);
				const tier = restingTierOf(cur) ?? (action === 'start' ? 'stopped' : 'paused');
				const message = err instanceof Error ? err.message : `Failed to ${action} ${machine}`;
				const code =
					err instanceof ApiError || err instanceof api.WorkspaceApiError ? err.code : undefined;
				const { holders, swapOptions } = extractPlanLimitSwap(err, machine, cur?.size);
				this.#activeMachineSlug = machine;
				this.#wakeError = {
					slug: machine,
					tier,
					action,
					message,
					code,
					isMemoryFull: isMemoryLimitError(err),
					isHostBusy: isHostBusyError(err),
					holders,
					swapOptions
				};
			}
			// Reconcile control-plane state even on timeout/failure (e.g. long stop snapshot).
			void this.refreshFleet({ passive: true });
			throw err;
		} finally {
			this.#activeLifecycleCount = Math.max(0, this.#activeLifecycleCount - 1);
			this.#syncFleetPollTimer();
		}

		if (machine === this.#activeMachineSlug) {
			if (action === 'start' || action === 'wake') {
				if (this.#workspaceUnavailable?.slug === machine) {
					this.#workspaceUnavailable = null;
				}
				this.#wakeError = null;
				api.clearHostedAttachmentFailureCache();
			}
			const usesCloud = this.#usesCloudMachineSemantics();
			if (usesCloud) {
				this.#connectEventStream(machine);
			}
			if (!usesCloud || isMachineReachable(updated)) {
				void this.#loadMachineResources(machine, this.#activeWorktreeOverride, {
					force: true
				});
				const listStartedAt = Date.now();
				const keysBeforeList = this.#savedThreadKeys();
				void this.#callGuestWithWakeRecovery(machine, () => api.listThreads({ machine }))
					.then((res) => {
						const authoritative =
							res.queried_machines !== undefined
								? res.queried_machines.includes(machine)
								: !usesCloud;
						if (!authoritative) {
							this.#dropQueriedMachine(machine);
							return this.#threads.filter((t) => t.machine === machine);
						}
						const others = this.#threads.filter((t) => t.machine !== machine);
						const existingOnMachine = this.#threads.filter((t) => t.machine === machine);
						// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral dedupe map
						const incomingById = new Map<string, ThreadSummary>();
						for (const t of res.threads) {
							incomingById.set(t.id, t);
						}
						const preserved: ThreadSummary[] = [];
						for (const cur of existingOnMachine) {
							const incoming = incomingById.get(cur.id);
							const createdMs = cur.created_at ? Date.parse(cur.created_at) : NaN;
							const updatedMs = cur.updated_at ? Date.parse(cur.updated_at) : NaN;
							const newerThanListStart =
								(Number.isFinite(createdMs) && createdMs >= listStartedAt) ||
								(Number.isFinite(updatedMs) && updatedMs >= listStartedAt);
							if (!incoming) {
								if (
									cur.id.startsWith('opt-thr-') ||
									(this.#activeThreadId && cur.id === this.#activeThreadId) ||
									newerThanListStart
								) {
									preserved.push(cur);
								}
							} else if (newerThanListStart) {
								const incomingUpdatedMs = incoming.updated_at
									? Date.parse(incoming.updated_at)
									: NaN;
								if (
									!Number.isFinite(incomingUpdatedMs) ||
									(Number.isFinite(updatedMs) && updatedMs > incomingUpdatedMs)
								) {
									incomingById.set(cur.id, cur);
								}
							}
						}
						const mergedMachineThreads = [...preserved, ...incomingById.values()];
						workspaceThreadCache.replaceMachineSummaries(
							machine,
							mergedMachineThreads.filter((t) => !t.id.startsWith('opt-thr-'))
						);
						this.#threads = sortThreads(
							[...others, ...mergedMachineThreads],
							this.#activeThreadId
						);
						this.#noteGoneThreads(keysBeforeList, res.threads, [machine]);
						this.#markMachineQueried(machine);
						this.#noteLiveThreadIndex(machine, true);
						return mergedMachineThreads;
					})
					.then((machineThreads) => {
						// When starting/waking a machine while already viewing one of its cached
						// or uncached stopped threads, load that thread live now that the VM is up.
						if (
							(action === 'wake' || action === 'start') &&
							machine === this.#activeMachineSlug &&
							!this.#draftNewThread &&
							this.#activeThreadId
						) {
							void this.selectThread(machine, this.#activeThreadId, {
								skipMachineResources: true,
								preserveSurface: true
							});
							return;
						}
						// When manually waking a resting machine with no prompt typed yet, land in its
						// most recent unsettled thread rather than leaving the user on an empty draft.
						if (
							!opts?.forCompose &&
							(action === 'wake' || action === 'start') &&
							machine === this.#activeMachineSlug &&
							this.#draftNewThread &&
							!this.#activeThreadId &&
							!this.composerDraft.trim() &&
							this.composerAttachments.length === 0
						) {
							const latest =
								machineThreads.find((t) => !t.settled) ?? machineThreads[0];
							if (latest) {
								void this.selectThread(machine, latest.id, { skipMachineResources: true });
							}
						}
					})
					.catch(() => {
						this.#dropQueriedMachine(machine);
						void this.refreshThreads();
					});
			} else {
				void this.refreshGovernance();
			}
		}
	}

	async restartMachine(slug: string): Promise<void> {
		if (!slug || this.#restartingMachine) return;
		try {
			const updated = await this.#restartWith(slug, () => api.restartMachine(slug));
			toast.success(`Restarted ${updated.name || slug}`);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to restart machine');
			throw err;
		}
	}

	/** Changes a machine's size. A running one restarts for it; a stopped one stays stopped. */
	async changeMachineSize(slug: string, size: SizeClass): Promise<void> {
		if (!slug || this.#restartingMachine) return;
		try {
			const updated = await this.#restartWith(slug, () => api.changeMachineSize(slug, size));
			toast.success(`${updated.name || slug} is ${size} now`);
		} catch (err) {
			// It may have stopped part way: show the state it is in.
			void this.refreshFleet({ passive: true });
			throw err;
		}
	}

	/** Runs what takes a machine down and up again, then reconnects to it. */
	async #restartWith(
		slug: string,
		run: () => Promise<{ machine: Machine }>
	): Promise<Machine> {
		this.#restartingMachine = true;
		this.#syncFleetPollTimer();
		this.#dropQueriedMachine(slug);
		try {
			const { machine: updated } = await run();
			this.#upsertMachine(updated);
			if (this.#workspaceUnavailable?.slug === slug) {
				this.#workspaceUnavailable = null;
			}
			await this.refreshFleet();
			if (slug === this.#activeMachineSlug && updated.state !== 'stopped') {
				if (this.#usesCloudMachineSemantics()) {
					this.#connectEventStream(slug);
				}
				await Promise.all([
					this.#loadMachineResources(slug, this.#activeWorktreeOverride),
					this.refreshThreads()
				]);
			}
			return updated;
		} finally {
			this.#restartingMachine = false;
			this.#syncFleetPollTimer();
		}
	}

	async fireTrigger(machine: string, triggerId: string, replayRunId?: string): Promise<void> {
		const res = await api.fireTrigger(machine, triggerId, replayRunId);
		const targetThreadId = res.thread_id || res.run?.thread_id;
		await Promise.all([
			this.refreshThreads(),
			machine === this.#activeMachineSlug ? this.refreshGovernance() : Promise.resolve(),
			targetThreadId ? this.selectThread(machine, targetThreadId) : Promise.resolve()
		]);
	}

	async createTrigger(machine: string, req: CreateTriggerRequest): Promise<TriggerDef> {
		const { trigger } = await api.createTrigger(machine, req);
		if (this.#governance && this.#governance.machine === machine) {
			const existing = Array.isArray(this.#governance.triggers)
				? this.#governance.triggers
				: [];
			this.#governance = {
				...this.#governance,
				triggers: [trigger, ...existing.filter((t) => t.id !== trigger.id)]
			};
		} else if (machine === this.#activeMachineSlug) {
			await this.refreshGovernance();
		}
		toast.success('Schedule created');
		return trigger;
	}

	async toggleTrigger(machine: string, triggerId: string, enabled: boolean): Promise<void> {
		const prev = Array.isArray(this.#governance?.triggers)
			? this.#governance.triggers
			: undefined;
		const targetName = prev?.find((t) => t.id === triggerId)?.name;
		if (this.#governance && this.#governance.machine === machine && prev) {
			this.#governance = {
				...this.#governance,
				triggers: prev.map((t) => (t.id === triggerId ? { ...t, enabled } : t))
			};
		}
		try {
			const { trigger } = await api.updateTrigger(machine, triggerId, { enabled });
			if (this.#governance && this.#governance.machine === machine) {
				this.#governance = {
					...this.#governance,
					triggers: this.#governance.triggers.map((t) => (t.id === trigger.id ? trigger : t))
				};
			}
			toast(
				targetName
					? enabled
						? `${targetName} enabled`
						: `${targetName} paused`
					: enabled
						? 'Schedule enabled'
						: 'Schedule paused'
			);
		} catch (err) {
			if (prev && this.#governance && this.#governance.machine === machine) {
				this.#governance = { ...this.#governance, triggers: prev };
			}
			toast.error(err instanceof Error ? err.message : 'Could not update schedule');
			throw err;
		}
	}

	async deleteTrigger(machine: string, triggerId: string): Promise<void> {
		const prev = Array.isArray(this.#governance?.triggers)
			? this.#governance.triggers
			: undefined;
		if (this.#governance && this.#governance.machine === machine && prev) {
			this.#governance = {
				...this.#governance,
				triggers: prev.filter((t) => t.id !== triggerId)
			};
		}
		try {
			await api.deleteTrigger(machine, triggerId);
			toast('Schedule deleted');
		} catch (err) {
			if (prev && this.#governance && this.#governance.machine === machine) {
				this.#governance = { ...this.#governance, triggers: prev };
			}
			toast.error(err instanceof Error ? err.message : 'Could not delete schedule');
			throw err;
		}
	}

	async setNotifyWhenAway(v: boolean): Promise<void> {
		const slug = this.#activeMachineSlug;
		if (!slug) return;
		const prevPrefs = this.#preferences;
		const prevGov = this.#governance;
		this.#preferences = {
			...(this.#preferences ?? {}),
			notify_when_away: v
		};
		if (this.#governance && this.#governance.machine === slug) {
			this.#governance = { ...this.#governance, notify_when_away: v };
		}
		try {
			const updated = await api.updatePreferences(slug, { notify_when_away: v });
			this.#patchResourceCache(slug, { preferences: updated });
			if (slug === this.#activeMachineSlug) {
				this.#preferences = updated;
				if (this.#governance && this.#governance.machine === slug) {
					this.#governance = {
						...this.#governance,
						notify_when_away: updated.notify_when_away,
						notify_channels_configured:
							updated.notify_channels_configured ??
							this.#governance.notify_channels_configured
					};
				}
			}
		} catch (err) {
			if (slug === this.#activeMachineSlug) {
				this.#preferences = prevPrefs;
				if (prevGov && this.#governance && this.#governance.machine === slug) {
					this.#governance = prevGov;
				}
			}
			toast.error(err instanceof Error ? err.message : 'Could not update notifications');
			throw err;
		}
	}

	async createSnapshot(machine: string, label?: string): Promise<void> {
		const { snapshot } = await api.createSnapshot(machine, label);
		if (this.#governance && this.#governance.machine === machine) {
			const existing = Array.isArray(this.#governance.snapshots)
				? this.#governance.snapshots
				: [];
			this.#governance = {
				...this.#governance,
				snapshots: [snapshot, ...existing.filter((s) => s.id !== snapshot.id)]
			};
		} else if (machine === this.#activeMachineSlug) {
			await this.refreshGovernance();
		}
		toast.success('Snapshot saved');
	}

	async restoreSnapshot(machine: string, snapshotId: string): Promise<void> {
		const res = await api.restoreSnapshot(machine, snapshotId);
		this.#upsertMachine(res.machine);
		if (machine === this.#activeMachineSlug) {
			await Promise.all([this.refreshGovernance(), this.refreshGit()]);
		}
		toast.success('Restored snapshot');
	}

	async deleteSnapshot(machine: string, snapshotId: string): Promise<void> {
		const prev = Array.isArray(this.#governance?.snapshots)
			? this.#governance.snapshots
			: undefined;
		if (this.#governance && this.#governance.machine === machine) {
			this.#governance = {
				...this.#governance,
				snapshots: (prev ?? []).filter((s) => s.id !== snapshotId)
			};
		}
		try {
			await api.deleteSnapshot(machine, snapshotId);
			toast('Snapshot deleted');
		} catch (err) {
			if (prev && this.#governance && this.#governance.machine === machine) {
				this.#governance = { ...this.#governance, snapshots: prev };
			}
			throw err;
		}
	}

	// ---------- Git & Terminal Mutations ----------

	async stageGitFiles(
		paths: string[],
		action: GitStageAction,
		worktree?: string
	): Promise<void> {
		if (!this.#activeMachineSlug || paths.length === 0) return;
		const wt =
			worktree ??
			this.#gitState?.active_worktree ??
			this.#activeThread?.worktree ??
			'';
		await api.stageGitFiles(this.#activeMachineSlug, { worktree: wt, paths, action });
		await this.refreshGit(wt || undefined);
	}

	async commitGitChanges(
		message: string,
		worktree?: string
	): Promise<{ sha: string; summary: string }> {
		if (!this.#activeMachineSlug) {
			throw new Error('No active machine');
		}
		const wt =
			worktree ??
			this.#gitState?.active_worktree ??
			this.#activeThread?.worktree ??
			'';
		const res = await api.commitGit(this.#activeMachineSlug, { worktree: wt, message });
		await this.refreshGit(wt || undefined);
		return res;
	}

	async createTerminalWindow(opts?: {
		cwd?: string;
		name?: string;
		command?: string;
	}): Promise<TerminalWindow | undefined> {
		const machine = this.#activeMachineSlug;
		if (!machine) return undefined;
		const { window: win } = await api.createTerminal(machine, opts);
		if (this.#activeMachineSlug === machine) this.showTerminalWindow(win);
		return win;
	}

	/** Puts a window that was just opened, or found, in front. */
	showTerminalWindow(win: TerminalWindow): void {
		this.#setTerminals(
			this.#terminals.some((w) => w.id === win.id)
				? this.#terminals.map((w) => (w.id === win.id ? { ...w, ...win } : w))
				: [...this.#terminals, win]
		);
		this.#activeTerminalId = win.id;
	}

	/** Takes a window whose shell ended off the list. */
	forgetTerminalWindow(windowId: string): void {
		const at = this.#terminals.findIndex((w) => w.id === windowId);
		if (at < 0) return;
		this.#setTerminals(this.#terminals.filter((w) => w.id !== windowId));
		if (this.#activeTerminalId === windowId) {
			this.#activeTerminalId = (this.#terminals[at] ?? this.#terminals[at - 1])?.id ?? null;
		}
	}

	async closeTerminalWindow(windowId: string): Promise<void> {
		if (!this.#activeMachineSlug) return;
		await api.deleteTerminal(this.#activeMachineSlug, windowId);
		this.forgetTerminalWindow(windowId);
	}

	// ---------- Explicit Refresh Helpers ----------

	#storeCommandsCache(key: string, commands: SlashCommandOption[]): void {
		this.#commandsCache.set(key, { at: Date.now(), commands });
		while (this.#commandsCache.size > 64) {
			const oldest = this.#commandsCache.keys().next().value;
			if (!oldest || oldest === key) break;
			this.#commandsCache.delete(oldest);
		}
	}

	async refreshCommandsForAgent(
		agent: AgentKind,
		worktree?: string,
		force = false
	): Promise<void> {
		const machine = this.#activeMachineSlug;
		if (!machine) return;
		const machineObj = this.#machines.find((m) => m.slug === machine);
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(machineObj)) {
			return;
		}
		const key = `${machine}\0${worktree ?? ''}\0${agent}`;
		const hit = this.#commandsCache.get(key);
		if (hit) {
			this.#slashCommands = hit.commands;
			if (!force && Date.now() - hit.at < MACHINE_RESOURCE_TTL_MS) {
				return;
			}
		} else {
			// Prevent leaking another harness's commands/skills while the new harness loads.
			this.#slashCommands = [];
		}
		const seq = ++this.#commandsLoadSeq;
		try {
			const res = await api.getCommands(machine, worktree, agent);
			this.#storeCommandsCache(key, res.commands);
			if (seq === this.#commandsLoadSeq && machine === this.#activeMachineSlug) {
				this.#slashCommands = res.commands;
			}
		} catch {
			// Keep cached commands or empty list on transient guest error.
		}
	}

	async refreshAll(showToast = true): Promise<void> {
		if (this.#refreshing) return;
		this.#refreshing = true;
		this.#commandsCache.clear();
		try {
			try {
				await api.refreshWorkspace();
			} catch {
				// Proceed with read reconciliation even if cache bust fails transiently.
			}
			await Promise.all([
				this.#reconcileAll(true),
				this.#isWorkspaceStateSyncEnabled()
					? this.syncWorkspaceState({ force: true })
					: Promise.resolve()
			]);
			const active = this.activeMachine;
			if (
				active &&
				(!this.#usesCloudMachineSemantics() || isMachineReachable(active)) &&
				this.#workspaceUnavailable?.slug !== active.slug &&
				this.#sseStatus !== 'connected'
			) {
				this.#connectEventStream(active.slug, { force: true });
			}
			if (showToast) {
				toast('Refreshed');
			}
		} finally {
			this.#refreshing = false;
		}
	}

	async refreshFleet(opts?: { passive?: boolean }): Promise<void> {
		if (this.#fleetRefreshInFlight) {
			return this.#fleetRefreshInFlight;
		}
		const run = (async () => {
			try {
				// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral diff snapshot
				const prevBySlug = new Map(this.#machines.map((m) => [m.slug, m]));
				const res = await api.getFleet(undefined, opts);
				this.#lastFleetSyncAt = Date.now();
				this.#machines = res.machines;
				const usesCloud = this.#usesCloudMachineSemantics();
				this.#pruneQueriedMachinesToAwake();
				// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral set for bounded map pruning
				const liveSlugSet = new Set(res.machines.map((m) => m.slug));
				for (const k of Object.keys(this.#lastWakeCompletedAtBySlug)) {
					if (!liveSlugSet.has(k)) delete this.#lastWakeCompletedAtBySlug[k];
				}
				for (const k of Object.keys(this.#postWakeUnavailableConfirmedBySlug)) {
					if (!liveSlugSet.has(k)) delete this.#postWakeUnavailableConfirmedBySlug[k];
				}
				if (usesCloud) {
					workspaceThreadCache.pruneMachines(liveSlugSet);
				}
				if (this.#isWorkspaceStateSyncEnabled()) {
					void this.syncWorkspaceState({ passive: true });
				}
				if (res.pending_approvals !== undefined) {
					this.#fleetPendingApprovals = res.pending_approvals;
				}

				const activeSlug = this.#activeMachineSlug;
				const prevActive = activeSlug ? prevBySlug.get(activeSlug) : undefined;
				const nextActive = activeSlug
					? res.machines.find((m) => m.slug === activeSlug)
					: undefined;
				const activeWasReachable =
					Boolean(prevActive) && (!usesCloud || isMachineReachable(prevActive));
				const activeIsReachable =
					Boolean(nextActive) && (!usesCloud || isMachineReachable(nextActive));

				let otherBecameReachable = false;
				for (const m of res.machines) {
					if (m.slug === activeSlug) continue;
					const prev = prevBySlug.get(m.slug);
					const prevReach = Boolean(prev) && (!usesCloud || isMachineReachable(prev));
					const nextReach = !usesCloud || isMachineReachable(m);
					if (!prevReach && nextReach) {
						otherBecameReachable = true;
						break;
					}
				}

				if (nextActive && !activeWasReachable && activeIsReachable) {
					if (this.#workspaceUnavailable?.slug === nextActive.slug) {
						this.#workspaceUnavailable = null;
					}
					if (this.#wakeError?.slug === nextActive.slug) {
						this.#wakeError = null;
					}
					if (usesCloud) {
						this.#connectEventStream(nextActive.slug, { force: true });
					}
					void this.#loadMachineResources(nextActive.slug, this.#activeWorktreeOverride, {
						force: true
					});
					void this.refreshThreads();
					if (this.#activeThreadId) {
						void this.refreshActiveThread();
					}
					if (this.#sideThread) {
						void this.refreshSplitThread();
					}
				} else if (usesCloud && nextActive && activeWasReachable && !activeIsReachable) {
					this.#closeEventStream();
					this.#sseStatus = 'offline';
				} else if (
					usesCloud &&
					nextActive &&
					activeIsReachable &&
					!this.#sseHandle &&
					this.#workspaceUnavailable?.slug !== nextActive.slug
				) {
					this.#connectEventStream(nextActive.slug, { force: true });
				}

				if (otherBecameReachable && !(nextActive && !activeWasReachable && activeIsReachable)) {
					void this.refreshThreads();
				}

				this.#syncFleetPollTimer();
			} catch {
				// Handled by SSE status banner.
			}
		})();
		this.#fleetRefreshInFlight = run;
		try {
			await run;
		} finally {
			if (this.#fleetRefreshInFlight === run) {
				this.#fleetRefreshInFlight = null;
			}
		}
	}

	async #refreshMachineThreads(slug: string): Promise<void> {
		if (!slug) return;
		const existing = this.#machineThreadsInFlight.get(slug);
		if (existing) return existing;
		const machineObj = this.#machines.find((m) => m.slug === slug);
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(machineObj)) {
			return;
		}
		const run = (async () => {
			try {
				const res = await api.listThreads({ machine: slug });
				if (!this.#mounted) return;
				const queried = res.queried_machines ?? [];
				if (!queried.includes(slug)) return;
				const normalized = res.threads.map((t) =>
					t.machine === slug ? t : { ...t, machine: slug }
				);
				// Chime if a subscribed thread on this machine stopped while off-SSE.
				for (const prev of this.#threads) {
					if (prev.machine !== slug || !prev.subscribed || prev.status !== 'working') continue;
					this.#chimeIfStopped(
						prev,
						normalized.find((t) => t.id === prev.id)
					);
				}
				if (this.#usesCloudMachineSemantics()) {
					workspaceThreadCache.replaceMachineSummaries(slug, normalized);
					this.#noteLiveThreadIndex(slug, true);
				}
				// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
				const liveIds = new Set(normalized.map((t) => t.id));
				const next: ThreadSummary[] = [
					...this.#threads.filter(
						(t) => t.machine !== slug || (t.id.startsWith('opt-thr-') && !liveIds.has(t.id))
					),
					...normalized
				];
				this.#threads = sortThreads(next, this.#activeThreadId);
				this.#lastThreadsListAt = Date.now();
				if (!this.#queriedMachines.includes(slug)) {
					this.#replaceQueriedMachines([...this.#queriedMachines, slug]);
				}
				this.#loadGoals();
				this.#syncGoalGroups();
				this.#syncFleetPollTimer();
			} catch {
				// Leave existing rows intact; next poll or reconnect will retry.
			}
		})();
		this.#machineThreadsInFlight.set(slug, run);
		try {
			await run;
		} finally {
			if (this.#machineThreadsInFlight.get(slug) === run) {
				this.#machineThreadsInFlight.delete(slug);
			}
		}
	}

	async refreshThreads(): Promise<void> {
		const keysBeforeList = this.#savedThreadKeys();
		try {
			const res = await api.listThreads();
			this.#applyMergedThreads(keysBeforeList, res.threads, res.queried_machines);
			if (Array.isArray(res.queried_machines)) {
				for (const m of this.#machines) {
					if (
						isMachineReachable(m) &&
						!res.queried_machines.includes(m.slug) &&
						this.#isWithinPostWakeWindow(m.slug)
					) {
						this.#schedulePostWakeRecoveryProbe(m.slug);
					}
				}
			}
		} catch {
			// A failed /threads fetch cannot confirm any machine's live thread list.
			this.#replaceQueriedMachines([]);
		}
	}

	async refreshActiveThread(target?: ThreadTarget): Promise<void> {
		if (target) {
			await this.refreshThread(target);
			return;
		}
		if (!this.#activeMachineSlug || !this.#activeThreadId) return;
		if (this.#activeThreadId.startsWith('opt-thr-')) return;
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(this.activeMachine)) return;
		try {
			const res = await api.openThread(
				this.#activeMachineSlug,
				this.#activeThreadId,
				this.#activeThread?.id === this.#activeThreadId ? this.#activeThread : undefined
			);
			if (res.thread.id === this.#activeThreadId && res.thread.machine === this.#activeMachineSlug) {
				this.#flushPendingDeltas();
				const mergedThread = this.#mergeFetchedThreadDetail(res.thread, this.#activeThread);
				const changed = !isThreadDetailEquivalent(this.#activeThread, mergedThread);
				if (changed) {
					this.#setActiveThreadDetail(mergedThread, false);
				} else {
					this.#activeThreadFromCache = false;
					workspaceThreadCache.setDetail(mergedThread);
				}
				this.#upsertThreadSummary(extractSummary(mergedThread));
				if (changed) {
					this.#notifyGuestFilesChanged(this.#activeMachineSlug);
				}
				void this.#fillThread(this.#activeMachineSlug, this.#activeThreadId);
			}
		} catch {
			// Keep existing view until reconnect.
		}
	}

	async refreshSplitThread(): Promise<void> {
		if (!this.#sideThread) return;
		await this.refreshThread(this.#sideThread);
	}

	/** The copy of a thread that this page holds, on screen or in memory. */
	#heldThread(machine: string, threadId: string): ThreadDetail | undefined {
		const shown = this.getThreadDetail({ machine, threadId });
		if (shown) return shown;
		const cached = workspaceThreadCache.getDetail(machine, threadId);
		return cached?.source === 'memory' ? cached.detail : undefined;
	}

	// Threads on their way, so a click joins the fetch that its hover began.
	/* eslint-disable svelte/prefer-svelte-reactivity -- requests in flight, never drawn */
	#openFlights = new Map<string, { updatedAt?: string; answer: Promise<{ thread: ThreadDetail }> }>();
	#fillingThreads = new Set<string>();
	#textFlights = new Map<string, Promise<boolean>>();
	/* eslint-enable svelte/prefer-svelte-reactivity */
	#wantedFrom: { key: string; idx: number } | undefined;
	#opening: Promise<unknown> | undefined;
	#prefetching = 0;

	/**
	 * Fetches a thread, building on the copy this browser has. `onSaved` gets a
	 * copy that was on disk, before the machine answers.
	 */
	#openThread(
		machine: string,
		threadId: string,
		onSaved?: (saved: ThreadDetail) => void,
		ahead = false
	): Promise<{ thread: ThreadDetail }> {
		const key = `${machine}\0${threadId}`;
		const updatedAt = this.#threads.find((t) => t.machine === machine && t.id === threadId)?.updated_at;
		const flight = this.#openFlights.get(key);
		// One that began before the lists came does not know the thread's time, and is as new.
		if (flight && (flight.updatedAt === undefined || flight.updatedAt === updatedAt)) {
			if (onSaved) {
				void workspaceThreadCache.getOpenDetail(machine, threadId).then((c) => {
					if (c && this.#openFlights.get(key) === flight) onSaved(c.detail);
				});
			}
			return flight.answer;
		}
		let answered = false;
		const answer = (async () => {
			let base = this.#heldThread(machine, threadId);
			if (!base?.light) {
				// The disk answers in a few milliseconds or is busy. The machine is not kept
				// waiting for a copy that may not be there; a late one is still shown. One that
				// is there saves far more than the wait.
				const patience = workspaceThreadCache.getDetail(machine, threadId) ? 300 : 25;
				let asked = false;
				const saved = workspaceThreadCache.getOpenDetail(machine, threadId).then((c) => {
					if (c?.source === 'storage' && !answered) onSaved?.(c.detail);
					return asked ? undefined : c?.detail;
				});
				base =
					(await Promise.race([
						saved,
						new Promise<undefined>((resolve) => setTimeout(resolve, patience))
					])) ?? base;
				asked = true;
			}
			const res = await api.openThread(machine, threadId, base, ahead);
			answered = true;
			return res;
		})();
		const mine = { updatedAt, answer };
		this.#openFlights.set(key, mine);
		const landed = () => {
			if (this.#openFlights.get(key) === mine) this.#openFlights.delete(key);
		};
		answer.then(landed, landed);
		return answer;
	}

	/** Brings the older turns that the page wants, while the thread is on screen. */
	async #fillThread(machine: string, threadId: string): Promise<void> {
		const key = `${machine}\0${threadId}`;
		if (this.#fillingThreads.has(key)) return;
		this.#fillingThreads.add(key);
		try {
			for (;;) {
				const cur = this.getThreadDetail({ machine, threadId });
				if (!cur) return;
				const wanted = this.#wantedFrom?.key === key ? this.#wantedFrom.idx : cur.turns.length;
				const range = nextStubs(cur, Math.max(0, wanted - FILL_AHEAD));
				if (!range) return;
				const got = await api.getThreadTurns(machine, threadId, range[0], range[1], { light: true });
				this.#flushPendingDeltas();
				const now = this.getThreadDetail({ machine, threadId });
				if (!now) return;
				const whole = got.turns.length > 0 && got.from + got.turns.length === range[1];
				const next = whole ? fillStubs(now, got.from, got.turns) : undefined;
				// The thread was rewound or rerun meanwhile; what did that reads it again.
				if (!next) return;
				this.#putThreadDetail(next, { saveLater: true });
			}
		} catch {
			// The next open, scroll or reconnect asks again.
		} finally {
			this.#fillingThreads.delete(key);
		}
	}

	/** Puts a fuller copy of a thread wherever it is on screen. */
	#putThreadDetail(next: ThreadDetail, opts?: { saveLater?: boolean }): void {
		if (this.#activeThread?.id === next.id && this.#activeThread.machine === next.machine) {
			if (opts?.saveLater) {
				// Turns come one answer after another as a person scrolls up. Saving a long
				// thread takes longer than drawing them, so it is saved once they stop.
				this.#activeThread = preserveHydratedThreadDetail(next);
				workspaceThreadCache.setDetail(this.#activeThread, { persistPreview: false });
				clearTimeout(this.#fillSaveTimer);
				this.#fillSaveTimer = setTimeout(() => {
					const cur = this.getThreadDetail({ machine: next.machine, threadId: next.id });
					if (cur) workspaceThreadCache.setDetail(cur);
				}, 2500);
			} else {
				this.#setActiveThreadDetail(next, this.#activeThreadFromCache);
			}
		}
		if (this.#splitThread?.id === next.id && this.#splitThread.machine === next.machine) {
			this.#setSplitThreadDetail(next, false);
		}
	}

	wantTurnsFrom(machine: string, threadId: string, turnIdx: number): void {
		this.#wantedFrom = { key: `${machine}\0${threadId}`, idx: turnIdx };
		void this.#fillThread(machine, threadId);
	}

	prefetchThread(machine: string, threadId: string): void {
		if (!machine || !threadId || threadId.startsWith('opt-thr-') || this.#prefetching >= 3) return;
		if (this.getThreadDetail({ machine, threadId })) return;
		const machineObj = this.#machines.find((m) => m.slug === machine);
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(machineObj)) return;
		const summary = this.#threads.find((t) => t.machine === machine && t.id === threadId);
		if (summary && this.#heldThread(machine, threadId)?.updated_at === summary.updated_at) return;
		this.#prefetching += 1;
		void this.#openThread(machine, threadId, undefined, true)
			.then((res) => {
				// An open that joined this fetch has put its own, newer copy.
				if (!this.getThreadDetail({ machine, threadId })) workspaceThreadCache.setDetail(res.thread);
			})
			.catch(() => {})
			.finally(() => {
				this.#prefetching -= 1;
			});
	}

	loadStepText(
		machine: string,
		threadId: string,
		turnId: string,
		stepIds: readonly string[]
	): Promise<boolean> {
		const key = [machine, threadId, turnId, ...stepIds].join('\0');
		const flight = this.#textFlights.get(key);
		if (flight) return flight;
		const load = (async () => {
			let steps: ToolStep[];
			if (this.#canAsk(machine)) {
				steps = await api.getThreadSteps(machine, threadId, turnId, stepIds).catch(() => []);
			} else {
				const saved = await this.#savedWhole(machine, threadId);
				steps = saved?.turns.find((t) => t.id === turnId)?.steps ?? [];
			}
			return this.#putStepText(machine, threadId, steps.map((step) => ({ turn_id: turnId, step })));
		})().finally(() => this.#textFlights.delete(key));
		this.#textFlights.set(key, load);
		return load;
	}

	async loadFindText(
		machine: string,
		threadId: string,
		query: string,
		opts: { caseSensitive?: boolean; wholeWord?: boolean; regex?: boolean },
		signal: AbortSignal
	): Promise<void> {
		if (!this.#canAsk(machine)) return this.#showSavedWhole(machine, threadId);
		try {
			// All of the turns go in at once: find reads the page again at each change.
			const cur = this.getThreadDetail({ machine, threadId });
			let next = cur;
			for (let range = next && nextStubs(next); next && range; range = next && nextStubs(next)) {
				const got = await api.getThreadTurns(machine, threadId, range[0], range[1], { light: true, signal });
				if (got.turns.length === 0) return;
				next = fillStubs(next, got.from, got.turns);
			}
			if (next && next !== cur) this.#fillFrom(machine, threadId, next);
			if (!query.trim()) return;
			const found = await api.findThreadSteps(machine, threadId, query, opts, signal);
			if (!signal.aborted) this.#putStepText(machine, threadId, found);
		} catch {
			// A broken pattern, or a query that a later one replaced: find says what it has.
		}
	}

	/** Fills the stubs of the thread on screen from a fuller copy of it. */
	#fillFrom(machine: string, threadId: string, fuller: ThreadDetail): void {
		this.#flushPendingDeltas();
		const now = this.getThreadDetail({ machine, threadId });
		if (!now) return;
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
		const byId = new Map(fuller.turns.map((t) => [t.id, t]));
		this.#putThreadDetail({
			...now,
			turns: now.turns.map((t) => (t.stub ? (byId.get(t.id) ?? t) : t))
		});
	}

	#canAsk(machine: string): boolean {
		return (
			!this.#usesCloudMachineSemantics() ||
			isMachineReachable(this.#machines.find((m) => m.slug === machine))
		);
	}

	/** The copy with step text that this device keeps for a machine that rests. */
	async #savedWhole(machine: string, threadId: string): Promise<ThreadDetail | undefined> {
		const archived = await workspaceHost.transport?.api
			?.getArchivedThread?.(machine, threadId)
			.catch(() => null);
		return archived?.thread ?? (await workspaceThreadCache.getWholeDetail(machine, threadId));
	}

	async #showSavedWhole(machine: string, threadId: string): Promise<void> {
		const saved = await this.#savedWhole(machine, threadId);
		if (!saved) return;
		this.#fillFrom(machine, threadId, saved);
		this.#putStepText(
			machine,
			threadId,
			saved.turns.flatMap((t) => t.steps.map((step) => ({ turn_id: t.id, step })))
		);
	}

	#putStepText(machine: string, threadId: string, found: readonly api.FoundStep[]): boolean {
		if (found.length === 0) return false;
		this.#flushPendingDeltas();
		const cur = this.getThreadDetail({ machine, threadId });
		if (!cur) return false;
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
		const byTurn = new Map<string, ToolStep[]>();
		for (const f of found) {
			const steps = byTurn.get(f.turn_id);
			if (steps) steps.push(f.step);
			else byTurn.set(f.turn_id, [f.step]);
		}
		let changed = false;
		const turns = cur.turns.map((t) => {
			const steps = byTurn.get(t.id);
			const next = steps ? withTurnText(t, { ...t, steps }) : t;
			if (next !== t) changed = true;
			return next;
		});
		if (changed) this.#putThreadDetail({ ...cur, turns });
		return changed;
	}

	#searchSaveTimer: ReturnType<typeof setTimeout> | undefined;
	#fillSaveTimer: ReturnType<typeof setTimeout> | undefined;

	/** Saves the thread on screen for search, once it has been at rest for a while. */
	#scheduleSaveForSearch(detail: ThreadDetail): void {
		if (!isBrowser() || !this.#usesCloudMachineSemantics() || detail.status === 'working') return;
		clearTimeout(this.#searchSaveTimer);
		const { machine, id } = detail;
		this.#searchSaveTimer = setTimeout(() => {
			void this.#saveForSearch(machine, id).catch(() => {});
		}, 8000);
	}

	/**
	 * Saves a thread with all of its text, which search on a resting machine reads
	 * (DECISIONS I-2765). Only the turns that the saved copy lacks are fetched.
	 */
	async #saveForSearch(machine: string, threadId: string, signal?: AbortSignal): Promise<void> {
		if ((navigator as { connection?: { saveData?: boolean } }).connection?.saveData) return;
		if (!isMachineReachable(this.#machines.find((m) => m.slug === machine))) return;
		const cur = this.#heldThread(machine, threadId) ??
			(await workspaceThreadCache.getOpenDetail(machine, threadId))?.detail;
		// Repose Desktop saves what passes through it, so there the thread passes whole.
		if (!cur?.light || workspaceHost.transport?.api?.getArchivedThread) {
			const wanted = Date.parse(cur?.updated_at ?? '') || Infinity;
			const archive = await workspaceHost.transport?.api?.getArchiveIndex?.(machine, signal).catch(() => null);
			if ((archive?.[threadId] ?? -1) >= wanted || (cur?.light?.bytes ?? 0) > ARCHIVE_BYTES) return;
			workspaceThreadCache.saveWhole((await api.getThread(machine, threadId, signal)).thread);
			return;
		}
		const saved = await workspaceThreadCache.getWholeDetail(machine, threadId);
		if (saved?.updated_at === cur.updated_at) return;
		// The last saved turn may have been running still.
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup map
		const had = new Map((saved?.turns ?? []).slice(0, -1).map((t) => [t.id, t]));
		const first = Math.max(0, cur.turns.length - SEARCH_TURNS);
		const turns: Turn[] = [];
		let room = SEARCH_BYTES;
		for (let i = cur.turns.length - 1; i >= first; i -= 1) {
			const t = cur.turns[i];
			const size = leftOut(t.steps);
			room -= size;
			// Past the budget, search on a resting machine has the words and not the output.
			if (size === 0 || room < 0) {
				if (!t.stub) turns.unshift(t);
				continue;
			}
			const known = had.get(t.id);
			if (known && isWhole({ ...cur, turns: [known] })) {
				turns.unshift(known);
				continue;
			}
			const got = await api.getThreadTurns(machine, threadId, i, i + 1, { signal });
			if (signal?.aborted || got.turns[0]?.id !== t.id) return;
			turns.unshift(got.turns[0]);
		}
		workspaceThreadCache.saveWhole({ ...cur, turns, light: undefined });
	}

	async refreshThread(target?: ThreadTarget): Promise<void> {
		if (!target) {
			await this.refreshActiveThread();
			return;
		}
		const { machine, threadId } = target;
		if (!machine || !threadId || threadId.startsWith('opt-thr-')) return;
		const machineObj = this.#machines.find((m) => m.slug === machine);
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(machineObj)) return;
		try {
			const res = await api.openThread(machine, threadId, this.#heldThread(machine, threadId));
			this.#flushPendingDeltas();
			let appliedToSlot = false;
			if (
				!this.#draftNewThread &&
				res.thread.id === this.#activeThreadId &&
				res.thread.machine === this.#activeMachineSlug
			) {
				const mergedThread = this.#mergeFetchedThreadDetail(res.thread, this.#activeThread);
				const changed = !isThreadDetailEquivalent(this.#activeThread, mergedThread);
				if (changed) {
					this.#setActiveThreadDetail(mergedThread, false);
				} else {
					this.#activeThreadFromCache = false;
					workspaceThreadCache.setDetail(mergedThread);
				}
				this.#upsertThreadSummary(extractSummary(mergedThread));
				if (changed) {
					this.#notifyGuestFilesChanged(machine);
				}
				appliedToSlot = true;
			}
			if (
				this.#matchesSideThread(res.thread.machine, res.thread.id) ||
				this.#isSplitTarget(res.thread.machine, res.thread.id)
			) {
				const mergedThread = this.#mergeFetchedThreadDetail(res.thread, this.#splitThread);
				const changed = !isThreadDetailEquivalent(this.#splitThread, mergedThread);
				if (changed) {
					this.#setSplitThreadDetail(mergedThread, false);
				} else {
					workspaceThreadCache.setDetail(mergedThread);
				}
				this.#splitThreadError = null;
				this.#upsertThreadSummary(extractSummary(mergedThread));
				if (changed) {
					this.#notifyGuestFilesChanged(machine);
				}
				appliedToSlot = true;
			}
			if (!appliedToSlot) {
				workspaceThreadCache.setDetail(res.thread);
				this.#upsertThreadSummary(extractSummary(res.thread));
			} else {
				void this.#fillThread(machine, threadId);
			}
		} catch {
			// Keep existing view until reconnect.
		}
	}

	#syncThreadWorktree(rawWorktree: string | undefined, opts?: { forceRefresh?: boolean }): void {
		const nextWorktree = rawWorktree?.trim() || undefined;
		const prevOverride = this.#activeWorktreeOverride?.trim() || undefined;
		const currentGitWorktree = this.#gitState?.active_worktree?.trim() || undefined;
		const defaultRepo = this.activeMachine?.default_repo?.trim() || undefined;
		const primaryWorktree =
			defaultRepo || this.#gitState?.worktrees?.[0]?.path?.trim() || undefined;

		this.#activeWorktreeOverride = nextWorktree;

		const changed =
			prevOverride !== nextWorktree ||
			(nextWorktree !== undefined &&
				currentGitWorktree !== undefined &&
				currentGitWorktree !== nextWorktree) ||
			(nextWorktree === undefined &&
				currentGitWorktree !== undefined &&
				((primaryWorktree !== undefined && currentGitWorktree !== primaryWorktree) ||
					prevOverride !== undefined));

		if (!changed && !opts?.forceRefresh) return;

		const inFlightKey = `${this.#activeMachineSlug}\0${nextWorktree ?? ''}`;
		if (changed) {
			this.#selectedDiffPath = null;
		}
		if (!opts?.forceRefresh && this.#gitInFlightKey === inFlightKey) return;
		void this.refreshGit(nextWorktree);
	}

	async refreshGit(worktree?: string): Promise<void> {
		const slug = this.#activeMachineSlug;
		if (!slug) return;
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(this.activeMachine)) return;
		const seq = ++this.#gitRefreshSeq;
		const target =
			worktree !== undefined ? worktree.trim() || undefined : this.#activeWorktreeOverride;
		const inFlightKey = `${slug}\0${target ?? ''}`;
		this.#gitInFlightKey = inFlightKey;
		try {
			const prevGitState = this.#gitState;
			const state = await api.getGitState(slug, target);
			if (seq !== this.#gitRefreshSeq || slug !== this.#activeMachineSlug) return;
			this.#gitState = state;
			if (worktree !== undefined) {
				this.#activeWorktreeOverride = worktree.trim() || undefined;
			}
			this.#applyGitSelection(state);
			if (
				prevGitState !== undefined &&
				gitFilesFingerprint(prevGitState) !== gitFilesFingerprint(state)
			) {
				this.#notifyGuestFilesChanged(slug);
			}
			void this.refreshGitBranches(target ?? state.active_worktree);
		} catch (err) {
			if (seq === this.#gitRefreshSeq && slug === this.#activeMachineSlug) {
				this.#noteGuestError(slug, err);
			}
		} finally {
			if (this.#gitInFlightKey === inFlightKey && seq === this.#gitRefreshSeq) {
				this.#gitInFlightKey = '';
			}
		}
	}

	async refreshGitBranches(worktree?: string): Promise<void> {
		const slug = this.#activeMachineSlug;
		if (!slug) return;
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(this.activeMachine)) return;
		const target = worktree ?? this.#activeWorktreeOverride ?? this.#gitState?.active_worktree;
		try {
			const res = await api.getGitBranches(slug, target);
			if (slug === this.#activeMachineSlug) {
				this.#gitBranches = res;
			}
		} catch {
			// Branch metadata is advisory; ignore transient failures.
		}
	}

	async refreshPorts(opts?: { fresh?: boolean }): Promise<void> {
		const slug = this.#activeMachineSlug;
		if (!slug) return;
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(this.activeMachine)) return;
		try {
			const res = await api.getPorts(slug, { fresh: opts?.fresh });
			if (slug !== this.#activeMachineSlug) return;
			this.#applyPorts(res.ports);
		} catch (err) {
			if (slug === this.#activeMachineSlug) {
				this.#noteGuestError(slug, err);
			}
		}
	}

	async refreshGovernance(): Promise<void> {
		if (!this.#activeMachineSlug) return;
		try {
			const gov = await api.getGovernance(this.#activeMachineSlug);
			if (gov.machine === this.#activeMachineSlug) {
				this.#governance = gov;
			}
		} catch {
			// Ignore transient failure.
		}
	}

	async refreshTerminals(): Promise<void> {
		if (!this.#activeMachineSlug) return;
		if (this.#usesCloudMachineSemantics() && !isMachineReachable(this.activeMachine)) return;
		try {
			const machine = this.#activeMachineSlug;
			const res = await api.getTerminals(machine);
			if (machine !== this.#activeMachineSlug) return;
			this.#setTerminals(res.windows);
			this.#applyTerminalSelection(res.windows);
		} catch (err) {
			this.#noteGuestError(this.#activeMachineSlug, err);
		}
	}

	// ---------- Reactive Time Formatting Helper ----------

	/**
	 * Formats remaining TTL for an active grant using reactive `nowMs` so UI
	 * countdowns tick live every second without extra per-row timers.
	 */
	formatRemainingTtl(expiresAt?: string): string {
		if (!expiresAt) return '';
		const target = Date.parse(expiresAt);
		if (!Number.isFinite(target)) return '';
		const diffSec = Math.max(0, Math.floor((target - this.#nowMs) / 1000));
		if (diffSec === 0) return 'expired';
		const h = Math.floor(diffSec / 3600);
		const m = Math.floor((diffSec % 3600) / 60);
		const s = diffSec % 60;
		if (h > 0) return `${h}h ${String(m).padStart(2, '0')}m`;
		if (m > 0) return `${m}m ${String(s).padStart(2, '0')}s`;
		return `${s}s`;
	}
}

export const workspaceStore = new WorkspaceStore();
setWorkspacePortPreviewOpener((port, opts) => workspaceStore.openPortPreview(port, opts));
