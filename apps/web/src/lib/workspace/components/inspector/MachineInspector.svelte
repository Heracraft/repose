<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import { MediaQuery } from 'svelte/reactivity';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { formatApprovalScopeInline } from '$lib/workspace/approvalFormat';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import {
		connectorMenu,
		machineHeaderMenu,
		repositoryMenu,
		snapshotMenu,
		triggerMenu
	} from '$lib/workspace/inspectorContextMenus';
	import {
		countActiveThreadsForMachine,
		deleteScheduleDescription,
		deleteSnapshotDescription,
		restartMachineDescription,
		restoreSnapshotDescription,
		revokeConnectorGrantDescription,
		shutdownMachineDescription
	} from '$lib/workspace/confirmCopy';
	import { canChangeSize, changeSize } from '$lib/workspace/changeSize.svelte';
	import { machineStateLabel, machineWakeWords } from '$lib/workspace/machineState';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		hostedDashboardUrl,
		subscribeWorkspaceHost,
		workspaceHost
	} from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type {
		AgentKind,
		ConnectorGrant,
		LifecycleAction,
		Snapshot,
		TriggerDef,
		TriggerRun
	} from '$lib/workspace/types';
	import { buildSpec, EMPTY_FIELDS, parseSpec } from '$lib/triggerspec';
	import { reasonSentence, runFolder } from '$lib/triggers';
	import InspectorHead from './InspectorHead.svelte';
	import Icons from '../shell/Icons.svelte';
	import MachineStatusGlyph from '../shell/MachineStatusGlyph.svelte';
	import SegmentedControl from '../shell/SegmentedControl.svelte';
	import ToggleSwitch from '../shell/ToggleSwitch.svelte';
	import MachineChromeBridgeSection from './MachineChromeBridgeSection.svelte';
	import MachinePortsSection from './MachinePortsSection.svelte';
	import McpSetupSection from './McpSetupSection.svelte';
	import AgentLoginsSection from '../logins/AgentLoginsSection.svelte';
	import { agentLogins } from '$lib/workspace/agentLogins.svelte';

	type MachineTab = 'overview' | 'access' | 'automations' | 'snapshots';

	let {
		onClose,
		fullWidth = false,
		onToggleFullWidth,
		activeTab,
		onTabChange
	}: {
		onClose?: () => void;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		activeTab?: MachineTab;
		onTabChange?: (tab: MachineTab) => void;
	} = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const isMobile = $derived(mobileQuery.current);

	const currentTab = $derived<MachineTab>(activeTab ?? workspaceStore.machineInspectorTab);
	const isSecondaryTab = $derived(currentTab === 'snapshots' || currentTab === 'automations');
	const secondaryTabTitle = $derived.by(() => {
		if (currentTab === 'snapshots') return 'Snapshots';
		if (currentTab === 'automations') return 'Automations';
		return '';
	});

	function selectTab(tab: MachineTab): void {
		workspaceStore.machineInspectorTab = tab;
		onTabChange?.(tab);
	}

	function openSecondaryTab(tab: 'snapshots' | 'automations'): void {
		powerMenuOpen = false;
		selectTab(tab);
	}

	const machine = $derived(workspaceStore.activeMachine);
	const slug = $derived(workspaceStore.activeMachineSlug);
	const gov = $derived(workspaceStore.governance);

	let hostExtTick = $state<number>(0);
	let busyHostAutoForward = $state<boolean>(false);
	let busyRemoveReversePort = $state<number | null>(null);
	let lendFormOpen = $state<boolean>(false);
	let lendLocalPort = $state<string>('');
	let lendRemotePort = $state<string>('');
	let lendError = $state<string | null>(null);
	let busyLendPort = $state<boolean>(false);

	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostExtTick += 1;
		});
	});

	const overviewExt = $derived.by(() => {
		void hostExtTick;
		return slug ? workspaceHost.getMachineOverviewExtension(slug) : null;
	});

	$effect(() => {
		const activeSlug = slug;
		if (!activeSlug) return;
		untrack(() => {
			const refresh = overviewExt?.refresh;
			if (!refresh) return;
			void refresh(activeSlug).catch(() => {});
		});
	});

	async function toggleHostAutoForward(): Promise<void> {
		if (!slug || !overviewExt?.tunnels || !overviewExt.setAutoForward || busyHostAutoForward) {
			return;
		}
		busyHostAutoForward = true;
		try {
			await overviewExt.setAutoForward(slug, !overviewExt.tunnels.autoForwardEnabled);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not update auto-forward');
		} finally {
			busyHostAutoForward = false;
		}
	}

	async function handleRemoveReverse(remotePort: number): Promise<void> {
		if (!slug || !overviewExt?.removeReverse || busyRemoveReversePort !== null) return;
		busyRemoveReversePort = remotePort;
		try {
			await overviewExt.removeReverse(slug, remotePort);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not stop lent port');
		} finally {
			busyRemoveReversePort = null;
		}
	}

	function parsePortInput(raw: string): number | null {
		const trimmed = raw.trim();
		if (!/^\d+$/.test(trimmed)) return null;
		const n = Number(trimmed);
		if (!Number.isInteger(n) || n < 1 || n > 65535) return null;
		return n;
	}

	async function submitLendPort(): Promise<void> {
		if (!slug || !overviewExt?.addReverse || busyLendPort) return;
		const localPort = parsePortInput(lendLocalPort);
		if (localPort === null) {
			lendError = 'Enter a valid laptop port (1-65535).';
			return;
		}
		let remotePort = localPort;
		if (lendRemotePort.trim()) {
			const parsed = parsePortInput(lendRemotePort);
			if (parsed === null) {
				lendError = 'Enter a valid machine port (1-65535).';
				return;
			}
			remotePort = parsed;
		}
		busyLendPort = true;
		lendError = null;
		try {
			await overviewExt.addReverse(slug, localPort, remotePort);
			lendLocalPort = '';
			lendRemotePort = '';
			lendFormOpen = false;
			toast.success(
				localPort === remotePort
					? `Lent localhost:${localPort}`
					: `Lent localhost:${localPort} to :${remotePort}`
			);
		} catch (err) {
			lendError = err instanceof Error ? err.message : 'Could not lend laptop port';
		} finally {
			busyLendPort = false;
		}
	}

	const isResting = $derived(Boolean(machine?.resting));
	const wakeCopy = $derived(machineWakeWords(machine));
	const isAwake = $derived(machine?.state === 'running' && !machine?.resting);
	// A secret-only agent (Gemini CLI, opencode, pi) links to the project's secrets.
	const agentSecretsHref = $derived.by(() => {
		const projectId = slug ? workspaceMode.projectIdForSlug(slug) : undefined;
		return projectId ? hostedDashboardUrl(`/projects/${projectId}/secrets`) : undefined;
	});
	const isStopped = $derived(machine?.state === 'stopped' || machine?.state === 'destroyed');
	const isLocalHost = $derived(Boolean(machine?.is_local));

	const plainStatusLabel = $derived.by(() => {
		if (!machine) return '';
		return machineStateLabel(machine, workspaceStore.wakingTierFor(machine.slug), {
			includeRunning: true
		});
	});

	const connectors = $derived(gov?.connectors ?? []);
	const mcpRefreshKey = $derived(gov?.mcp_servers.length ?? 0);
	const webhooks = $derived(gov?.webhooks ?? []);
	const triggers = $derived(gov?.triggers ?? []);
	const scheduleTriggers = $derived(triggers.filter((t) => t.kind === 'schedule'));
	let schedFilter = $state<'all' | 'failing' | 'active' | 'paused'>('all');
	const failingScheduleCount = $derived(
		scheduleTriggers.filter((t) => t.last_run?.status === 'error').length
	);
	const activeScheduleCount = $derived(scheduleTriggers.filter((t) => t.enabled).length);
	const filteredScheduleTriggers = $derived.by(() => {
		if (schedFilter === 'failing') return scheduleTriggers.filter((t) => t.last_run?.status === 'error');
		if (schedFilter === 'active') return scheduleTriggers.filter((t) => t.enabled);
		if (schedFilter === 'paused') return scheduleTriggers.filter((t) => !t.enabled);
		return scheduleTriggers;
	});
	const webhookTriggers = $derived(triggers.filter((t) => t.kind === 'webhook'));
	const snapshots = $derived(gov?.snapshots ?? []);

	const selfPort =
		typeof window !== 'undefined' && window.location.port ? Number(window.location.port) : 0;

	const listeningPorts = $derived(
		workspaceStore.ports.filter(
			(p) => (!selfPort || p.port !== selfPort) && p.port !== 9227
		)
	);

	const activeAccessConnectors = $derived(
		connectors.filter(
			(c) =>
				c.health === 'broken' ||
				(c.health === 'ok' && (c.status === 'live' || c.standing))
		)
	);

	const availableConnectors = $derived(
		connectors.filter(
			(c) =>
				c.health === 'not_on_this_host' ||
				(c.health === 'ok' && c.status !== 'live' && !c.standing)
		)
	);

	const ramPct = $derived(
		machine && machine.memory_mb > 0
			? Math.min(100, Math.max(0, (machine.memory_used_mb / machine.memory_mb) * 100))
			: 0
	);
	const diskPct = $derived(
		machine && machine.disk_gb > 0
			? Math.min(100, Math.max(0, (machine.disk_used_gb / machine.disk_gb) * 100))
			: 0
	);

	type PendingMachineConfirm =
		| { kind: 'shutdown'; slug: string; name: string }
		| { kind: 'restart'; slug: string; name: string }
		| { kind: 'restore_snapshot'; slug: string; machineName: string; snapId: string; snapLabel: string }
		| { kind: 'delete_snapshot'; slug: string; machineName: string; snapId: string; snapLabel: string }
		| { kind: 'delete_schedule'; slug: string; triggerId: string; triggerName: string }
		| { kind: 'revoke_grant'; slug: string; machineName: string; grantId: string; connector: string };

	let busyLifecycle = $state<LifecycleAction | null>(null);
	let busyNotify = $state<boolean>(false);
	let powerMenuOpen = $state<boolean>(false);
	let powerMenuBtnEl = $state<HTMLButtonElement | null>(null);
	let pendingConfirm = $state<PendingMachineConfirm | null>(null);
	let prefsOpen = $state<boolean>(false);
	let busyRevokeId = $state<string | null>(null);
	let busyTriggerId = $state<string | null>(null);
	let busyToggleTriggerId = $state<string | null>(null);
	let busyDeleteTriggerId = $state<string | null>(null);
	let busySnapshot = $state<string | null>(null);

	// New schedule inline hairline form state (One-Surface Rule)
	type SchedulePreset = 'every_15m' | 'hourly' | 'daily' | 'custom';
	type ScheduleRunMode = 'background' | 'thread';
	type ScheduleStopped = 'start' | 'start-stop' | 'skip';
	const localZone = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
	const FALLBACK_AGENTS: readonly { kind: AgentKind; label: string }[] = [
		{ kind: 'claude', label: 'Claude' },
		{ kind: 'codex', label: 'Codex' },
		{ kind: 'gemini', label: 'Gemini' },
		{ kind: 'opencode', label: 'OpenCode' },
		{ kind: 'agy', label: 'Antigravity' },
		{ kind: 'pi', label: 'pi' }
	];
	const scheduleAgents = $derived.by(() => {
		const installed = workspaceStore.agents.filter((a) => a.installed);
		if (installed.length > 0) {
			return installed.map((a) => ({ kind: a.kind, label: a.label }));
		}
		return FALLBACK_AGENTS;
	});

	let schedFormOpen = $state<boolean>(false);
	let schedName = $state<string>('');
	let schedPreset = $state<SchedulePreset>('daily');
	let schedDailyTime = $state<string>('08:00');
	let schedCustomSpec = $state<string>('');
	let schedAgent = $state<AgentKind>('claude');
	let schedPrompt = $state<string>('');
	/** What the user picked; an agent with no one-shot form overrides it. */
	let schedRunMode = $state<ScheduleRunMode>('background');
	let schedStopped = $state<ScheduleStopped>('start');
	let schedCustomTouched = $state<boolean>(false);
	let schedSubmitting = $state<boolean>(false);
	let schedMenuFor = $state<string | null>(null);

	let reconnectHelpFor = $state<string | null>(null);

	let snapshotFormOpen = $state<boolean>(false);
	let snapshotLabel = $state<string>('');
	let snapMenuFor = $state<string | null>(null);
	let actionError = $state<string | null>(null);

	const confirmBusy = $derived.by(() => {
		if (!pendingConfirm) return false;
		if (pendingConfirm.kind === 'shutdown') return busyLifecycle === 'stop';
		if (pendingConfirm.kind === 'restart') return workspaceStore.restartingMachine;
		if (pendingConfirm.kind === 'restore_snapshot' || pendingConfirm.kind === 'delete_snapshot') {
			return busySnapshot === pendingConfirm.snapId;
		}
		if (pendingConfirm.kind === 'revoke_grant') {
			return busyRevokeId === pendingConfirm.grantId;
		}
		return busyDeleteTriggerId === pendingConfirm.triggerId;
	});

	const confirmMeta = $derived.by(() => {
		if (!pendingConfirm) {
			return {
				title: '',
				description: undefined as string | undefined,
				confirmLabel: 'Confirm',
				busyLabel: undefined as string | undefined,
				testid: undefined as string | undefined
			};
		}
		if (pendingConfirm.kind === 'shutdown') {
			const activeCount = countActiveThreadsForMachine(workspaceStore.threads, pendingConfirm.slug);
			return {
				title: `Shut down ${pendingConfirm.name}?`,
				description: shutdownMachineDescription(pendingConfirm.name, activeCount),
				confirmLabel: 'Shut down',
				busyLabel: 'Shutting down…',
				testid: 'ws-confirm-shutdown-machine'
			};
		}
		if (pendingConfirm.kind === 'restart') {
			const activeCount = countActiveThreadsForMachine(workspaceStore.threads, pendingConfirm.slug);
			return {
				title: `Restart ${pendingConfirm.name}?`,
				description: restartMachineDescription(pendingConfirm.name, activeCount),
				confirmLabel: 'Restart',
				busyLabel: 'Restarting…',
				testid: 'ws-confirm-restart-machine'
			};
		}
		if (pendingConfirm.kind === 'restore_snapshot') {
			return {
				title: `Restore ${pendingConfirm.snapLabel}?`,
				description: restoreSnapshotDescription(pendingConfirm.machineName),
				confirmLabel: 'Restore',
				busyLabel: 'Restoring…',
				testid: 'ws-confirm-restore-snapshot'
			};
		}
		if (pendingConfirm.kind === 'delete_snapshot') {
			return {
				title: `Delete ${pendingConfirm.snapLabel}?`,
				description: deleteSnapshotDescription(pendingConfirm.machineName),
				confirmLabel: 'Delete',
				busyLabel: 'Deleting…',
				testid: 'ws-confirm-delete-snapshot'
			};
		}
		if (pendingConfirm.kind === 'revoke_grant') {
			return {
				title: `Revoke ${pendingConfirm.connector}?`,
				description: revokeConnectorGrantDescription(
					pendingConfirm.connector,
					pendingConfirm.machineName
				),
				confirmLabel: 'Revoke',
				busyLabel: 'Revoking…',
				testid: 'ws-confirm-revoke-grant'
			};
		}
		return {
			title: `Delete ${pendingConfirm.triggerName}?`,
			description: deleteScheduleDescription(pendingConfirm.triggerName),
			confirmLabel: 'Delete',
			busyLabel: 'Deleting…',
			testid: 'ws-confirm-delete-schedule'
		};
	});

	$effect(() => {
		if (!pendingConfirm) return;
		return transientOverlayRegistry.register(() => {
			if (!confirmBusy) pendingConfirm = null;
		});
	});

	$effect(() => {
		void slug;
		powerMenuOpen = false;
		if (!untrack(() => confirmBusy)) {
			pendingConfirm = null;
		}
		prefsOpen = false;
		lendFormOpen = false;
		lendLocalPort = '';
		lendRemotePort = '';
		lendError = null;
		reconnectHelpFor = null;
		schedFormOpen = false;
		schedMenuFor = null;
		snapMenuFor = null;
		actionError = null;
	});

	$effect(() => {
		const target = pendingConfirm;
		if (!target || confirmBusy) return;
		const liveMachine = workspaceStore.machines.find((m) => m.slug === target.slug);
		if (!liveMachine) {
			pendingConfirm = null;
			return;
		}
		if (target.kind === 'shutdown') {
			if (liveMachine.is_local || liveMachine.state !== 'running') {
				pendingConfirm = null;
			}
			return;
		}
		if (target.kind === 'restart') {
			if (
				liveMachine.is_local ||
				(liveMachine.state !== 'running' && liveMachine.state !== 'error')
			) {
				pendingConfirm = null;
			}
			return;
		}
		if (target.slug !== slug) return;
		if (target.kind === 'restore_snapshot' || target.kind === 'delete_snapshot') {
			if (!snapshots.some((s) => s.id === target.snapId)) {
				pendingConfirm = null;
			}
			return;
		}
		if (target.kind === 'delete_schedule') {
			if (!scheduleTriggers.some((t) => t.id === target.triggerId)) {
				pendingConfirm = null;
			}
			return;
		}
		if (target.kind === 'revoke_grant') {
			if (
				!activeAccessConnectors.some(
					(c) => c.id === target.grantId && c.status === 'live' && !c.standing
				)
			) {
				pendingConfirm = null;
			}
		}
	});

	const TIER_NOMINAL_GB: Record<string, number> = {
		tiny: 2,
		small: 4,
		large: 8,
		xl: 16
	};

	function nominalMemoryGb(m: { size?: string; memory_mb: number }): number {
		const rawGb = m.memory_mb / 1024;
		if (m.size && TIER_NOMINAL_GB[m.size]) {
			const tierGb = TIER_NOMINAL_GB[m.size];
			if (rawGb <= 0 || Math.abs(rawGb - tierGb) / tierGb <= 0.2) {
				return tierGb;
			}
		}
		if (rawGb >= 1.5) return Math.round(rawGb);
		return Math.round(rawGb * 10) / 10;
	}

	function formatGbFromMb(mb: number): string {
		if (mb <= 0) return '0';
		const gb = mb / 1024;
		if (gb >= 10) return `${Math.round(gb * 10) / 10}`;
		return gb.toFixed(1);
	}

	function formatRepoPath(repo: string): string {
		return repo.replace(/^\/home\/dev\//, '~/');
	}

	function formatSizeMb(mb: number): string {
		if (mb >= 1024) return `${(mb / 1024).toFixed(1)} GB`;
		return `${Math.round(mb)} MB`;
	}

	function formatRelative(iso?: string): string {
		if (!iso) return '';
		const ts = Date.parse(iso);
		if (!Number.isFinite(ts)) return '';
		const diffSec = Math.max(0, Math.floor((workspaceStore.nowMs - ts) / 1000));
		if (diffSec < 60) return `${diffSec}s ago`;
		const m = Math.floor(diffSec / 60);
		if (m < 60) return `${m}m ago`;
		const h = Math.floor(m / 60);
		if (h < 24) return `${h}h ago`;
		const d = Math.floor(h / 24);
		return `${d}d ago`;
	}

	function formatLocalTime(iso?: string): string {
		if (!iso) return '';
		const ts = Date.parse(iso);
		if (!Number.isFinite(ts)) return '';
		try {
			return new Intl.DateTimeFormat(undefined, {
				hour: 'numeric',
				minute: '2-digit'
			}).format(new Date(ts));
		} catch {
			return '';
		}
	}

	/** A stored spec in words, with its zone when that is not the reader's own. */
	function formatScheduleSpec(trig: TriggerDef): string {
		const f = parseSpec(trig.spec);
		if (!f) return trig.spec;
		const cap = (d: string) => d.charAt(0).toUpperCase() + d.slice(1);
		if (f.shape === 'every') return cap(trig.spec.trim());
		const days =
			f.shape === 'days'
				? f.days.map(cap).join(', ')
				: f.shape === 'monthly'
					? `Monthly on day ${f.day}`
					: cap(f.shape);
		const zone = trig.zone && trig.zone !== localZone ? ` ${trig.zone}` : '';
		return `${days} at ${f.at}${zone}`;
	}

	/**
	 * Skipped has no status of its own in a Workspace run: it arrives as a
	 * running one that carries a reason, which a run at work never does.
	 */
	function runWasSkipped(run: TriggerRun): boolean {
		return run.status === 'skipped' || (run.status === 'running' && Boolean(run.reason));
	}

	function runStatusWord(run: TriggerRun): string {
		if (runWasSkipped(run)) return 'Skipped';
		if (run.status === 'ok') return 'Succeeded';
		return run.status === 'running' ? 'Running' : 'Failed';
	}

	function runNote(run: TriggerRun): string {
		if (run.summary) return run.summary;
		const why = reasonSentence(run.reason);
		return why.charAt(0).toUpperCase() + why.slice(1);
	}

	/** What a press on a trigger's last run opens, or undefined for nothing. */
	function runTarget(trig: TriggerDef, run: TriggerRun): 'thread' | 'output' | undefined {
		if (run.thread_id) return 'thread';
		// Only a run that started has a window, and only a one-shot run writes its output.
		const readable = machine?.state === 'running' && !machine.resting;
		return trig.headless && run.window && readable ? 'output' : undefined;
	}

	function openRun(trig: TriggerDef, run: TriggerRun): void {
		if (!slug) return;
		if (run.thread_id) {
			void workspaceStore.selectThread(slug, run.thread_id);
			return;
		}
		workspaceStore.openFile(`${runFolder(trig.name, run.id)}output`);
	}

	function formatWakeMs(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms >= 1000) return `Ready in ${(ms / 1000).toFixed(1)}s`;
		return `Ready in ${ms}ms`;
	}

	function meterTone(pct: number): 'ok' | 'err' {
		if (pct >= 92) return 'err';
		return 'ok';
	}

	function copyWebhookUrl(url: string): void {
		if (typeof navigator === 'undefined' || !navigator.clipboard || !url) return;
		void navigator.clipboard.writeText(url).then(() => {
			toast('Webhook URL copied');
		});
	}

	function copySshCommand(machineSlug: string): void {
		if (typeof navigator === 'undefined' || !navigator.clipboard || !machineSlug) return;
		void navigator.clipboard.writeText(`repose ssh ${machineSlug}`).then(() => {
			toast('SSH command copied');
		});
	}

	const builtSpec = $derived.by((): { spec: string } | { error: string } => {
		if (schedPreset === 'every_15m') return { spec: 'every 15m' };
		if (schedPreset === 'hourly') return { spec: 'every 1h' };
		if (schedPreset === 'daily') {
			return buildSpec({ ...EMPTY_FIELDS, shape: 'daily', at: schedDailyTime });
		}
		const fields = parseSpec(schedCustomSpec);
		return fields
			? buildSpec(fields)
			: { error: 'Write it like every 2h, weekdays 09:00, mon,thu 18:30 or monthly 1 09:00.' };
	});

	const customSpecError = $derived(
		schedPreset === 'custom' &&
			schedCustomTouched &&
			schedCustomSpec.trim() &&
			'error' in builtSpec
			? builtSpec.error
			: ''
	);

	/** The name the api takes: a-z, 0-9 and -, 32 at most, from what the user typed. */
	const schedSlug = $derived(
		schedName
			.toLowerCase()
			.replace(/[^a-z0-9]+/g, '-')
			.replace(/^-+/, '')
			.slice(0, 32)
			.replace(/-+$/, '')
	);
	// The api changes a trigger when it gets a name it has, so a repeat
	// here would write over the one the user already made.
	const schedNameError = $derived.by(() => {
		if (!schedName.trim()) return '';
		if (!schedSlug) return 'Use letters a-z or digits in the name.';
		return triggers.some((t) => t.name === schedSlug)
			? `You already have a trigger named ${schedSlug}.`
			: '';
	});

	// Antigravity CLI has no one-shot form (DECISIONS I-1941, I-2771).
	const schedThreadOnly = $derived(schedAgent === 'agy');
	const effectiveRunMode = $derived<ScheduleRunMode>(schedThreadOnly ? 'thread' : schedRunMode);

	const canSubmitSchedule = $derived(
		Boolean(
			schedSlug &&
				!schedNameError &&
				'spec' in builtSpec &&
				schedPrompt.trim() &&
				!schedSubmitting
		)
	);

	function openNewScheduleForm(): void {
		schedFormOpen = !schedFormOpen;
		if (schedFormOpen) {
			schedAgent = scheduleAgents[0]?.kind ?? 'claude';
			actionError = null;
		}
	}

	async function submitNewSchedule(): Promise<void> {
		if (!slug || !canSubmitSchedule || !('spec' in builtSpec)) return;
		schedSubmitting = true;
		actionError = null;
		try {
			await workspaceStore.createTrigger(slug, {
				name: schedSlug,
				kind: 'schedule',
				spec: builtSpec.spec,
				zone: localZone,
				agent: schedAgent,
				prompt: schedPrompt.trim(),
				enabled: true,
				headless: effectiveRunMode === 'background',
				allow_start: schedStopped !== 'skip',
				stop_after: schedStopped === 'start-stop'
			});
			schedName = '';
			schedPrompt = '';
			schedCustomSpec = '';
			schedCustomTouched = false;
			schedPreset = 'daily';
			schedRunMode = 'background';
			schedStopped = 'start';
			schedFormOpen = false;
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Could not create schedule';
		} finally {
			schedSubmitting = false;
		}
	}

	async function toggleTriggerEnabled(trig: { id: string; enabled: boolean }): Promise<void> {
		if (!slug || busyToggleTriggerId === trig.id) return;
		busyToggleTriggerId = trig.id;
		actionError = null;
		try {
			await workspaceStore.toggleTrigger(slug, trig.id, !trig.enabled);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Could not update schedule';
		} finally {
			busyToggleTriggerId = null;
		}
	}

	async function executeDeleteSchedule(triggerId: string, targetSlug = slug): Promise<void> {
		if (!targetSlug || busyDeleteTriggerId) return;
		busyDeleteTriggerId = triggerId;
		schedMenuFor = null;
		actionError = null;
		try {
			await workspaceStore.deleteTrigger(targetSlug, triggerId);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Could not delete schedule';
		} finally {
			busyDeleteTriggerId = null;
		}
	}

	let busyWaitAtLimit = $state(false);
	async function toggleWaitAtLimit(): Promise<void> {
		if (!slug || busyWaitAtLimit) return;
		busyWaitAtLimit = true;
		actionError = null;
		try {
			await workspaceStore.setWaitAtLimit(!workspaceStore.waitAtLimit);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Could not update the preference';
		} finally {
			busyWaitAtLimit = false;
		}
	}

	async function toggleNotifyWhenAway(): Promise<void> {
		if (!slug || busyNotify) return;
		busyNotify = true;
		actionError = null;
		try {
			await workspaceStore.setNotifyWhenAway(!workspaceStore.notifyWhenAway);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Could not update notifications';
		} finally {
			busyNotify = false;
		}
	}

	async function runAction(
		action: LifecycleAction,
		keepAwake?: boolean,
		targetSlug = slug
	): Promise<void> {
		if (!targetSlug || busyLifecycle) return;
		busyLifecycle = action;
		powerMenuOpen = false;
		actionError = null;
		try {
			await workspaceStore.runLifecycle(targetSlug, action, keepAwake);
		} catch (err) {
			actionError = formatWorkspaceError(err, 'Action failed');
		} finally {
			busyLifecycle = null;
		}
	}

	async function handleRevoke(grantId: string, targetSlug = slug): Promise<void> {
		if (!targetSlug || busyRevokeId) return;
		busyRevokeId = grantId;
		actionError = null;
		try {
			await workspaceStore.revokeGrant(targetSlug, grantId);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Revoke failed';
		} finally {
			busyRevokeId = null;
		}
	}

	async function handleFireTrigger(triggerId: string, replayRunId?: string): Promise<void> {
		if (!slug || busyTriggerId) return;
		busyTriggerId = triggerId;
		actionError = null;
		try {
			await workspaceStore.fireTrigger(slug, triggerId, replayRunId);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Run failed';
		} finally {
			busyTriggerId = null;
		}
	}

	async function submitSnapshot(): Promise<void> {
		if (!slug || busySnapshot) return;
		busySnapshot = 'create';
		actionError = null;
		try {
			await workspaceStore.createSnapshot(slug, snapshotLabel.trim() || undefined);
			snapshotLabel = '';
			snapshotFormOpen = false;
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Snapshot creation failed';
		} finally {
			busySnapshot = null;
		}
	}

	async function executeSnapConfirm(
		snapId: string,
		action: 'restore' | 'delete',
		targetSlug = slug
	): Promise<void> {
		if (!targetSlug || busySnapshot) return;
		busySnapshot = snapId;
		snapMenuFor = null;
		actionError = null;
		try {
			if (action === 'restore') {
				await workspaceStore.restoreSnapshot(targetSlug, snapId);
			} else {
				await workspaceStore.deleteSnapshot(targetSlug, snapId);
			}
		} catch (err) {
			actionError = err instanceof Error ? err.message : `Snapshot ${action} failed`;
		} finally {
			busySnapshot = null;
		}
	}

	async function handleRestartMachine(targetSlug = slug): Promise<void> {
		if (!targetSlug || busyLifecycle || workspaceStore.restartingMachine) return;
		powerMenuOpen = false;
		actionError = null;
		try {
			await workspaceStore.restartMachine(targetSlug);
		} catch (err) {
			actionError = err instanceof Error ? err.message : 'Restart failed';
		}
	}

	async function executePendingConfirm(): Promise<void> {
		const target = pendingConfirm;
		if (!target || confirmBusy) return;
		try {
			if (target.kind === 'shutdown') {
				await runAction('stop', undefined, target.slug);
			} else if (target.kind === 'restart') {
				await handleRestartMachine(target.slug);
			} else if (target.kind === 'restore_snapshot') {
				await executeSnapConfirm(target.snapId, 'restore', target.slug);
			} else if (target.kind === 'delete_snapshot') {
				await executeSnapConfirm(target.snapId, 'delete', target.slug);
			} else if (target.kind === 'delete_schedule') {
				await executeDeleteSchedule(target.triggerId, target.slug);
			} else if (target.kind === 'revoke_grant') {
				await handleRevoke(target.grantId, target.slug);
			}
		} finally {
			pendingConfirm = null;
		}
	}

	/** A folder on the machine, or the checkout's root for a repository named another way. */
	function repoFolder(repo: string): string {
		return repo.startsWith('/') || repo.startsWith('~') ? repo : '';
	}

	function openConnectorsPage(): void {
		const inApp =
			workspaceHost.kind !== 'desktop' &&
			!workspaceHost.capabilities.externalLinks &&
			workspaceStore.health?.mode !== 'local';
		if (inApp) {
			window.open(resolve('/connectors'), '_blank', 'noopener,noreferrer');
			return;
		}
		void workspaceHost.openExternal(hostedDashboardUrl('/connectors'));
	}

	// The context menus. Each one first closes the "..." menus of this pane, and its red rows
	// set pendingConfirm, as the buttons do: nothing here restarts, shuts down, restores,
	// deletes or revokes without the dialog.
	function closeRowMenus(): void {
		powerMenuOpen = false;
		schedMenuFor = null;
		snapMenuFor = null;
	}

	function headerMenu(): ContextMenuInput[] | null {
		closeRowMenus();
		const m = machine;
		if (!m) return null;
		const target = m.slug;
		const name = m.name || m.slug;
		return machineHeaderMenu(
			{
				isLocal: isLocalHost,
				isAwake: Boolean(isAwake),
				isResting,
				isStopped: Boolean(isStopped),
				showPower: !isLocalHost && (Boolean(isAwake) || isResting || m.state === 'error'),
				canChangeSize: canChangeSize(m),
				busy: busyLifecycle !== null || workspaceStore.restartingMachine,
				wakeVerb: wakeCopy.verb
			},
			{
				freeze: () => runAction('freeze', undefined, target),
				wake: () => runAction('wake', undefined, target),
				start: () => runAction('start', undefined, target),
				pause: () => runAction('pause', undefined, target),
				restart: () => {
					pendingConfirm = { kind: 'restart', slug: target, name };
				},
				changeSize: () => changeSize.open(target),
				copySsh: () => copySshCommand(target),
				snapshots: () => openSecondaryTab('snapshots'),
				automations: () => openSecondaryTab('automations'),
				shutDown: () => {
					pendingConfirm = { kind: 'shutdown', slug: target, name };
				}
			}
		);
	}

	function repoMenu(): ContextMenuInput[] | null {
		closeRowMenus();
		const repo = machine?.default_repo ?? '';
		return repositoryMenu(repoFolder(repo), {
			browse: () => workspaceStore.openFile(repoFolder(repo), { pin: true })
		});
	}

	function connMenu(conn: ConnectorGrant): ContextMenuInput[] | null {
		closeRowMenus();
		const m = machine;
		if (!m) return null;
		const broken = conn.health === 'broken';
		return connectorMenu(
			{
				broken,
				canRevoke: !broken && !conn.standing && conn.status === 'live',
				busy: busyRevokeId === conn.id
			},
			{
				reconnect: () => {
					reconnectHelpFor = conn.connector;
				},
				openConnectors: openConnectorsPage,
				revoke: () => {
					pendingConfirm = {
						kind: 'revoke_grant',
						slug: m.slug,
						machineName: m.name || m.slug,
						grantId: conn.id,
						connector: conn.connector
					};
				}
			}
		);
	}

	/** A schedule can be deleted. A webhook trigger cannot. */
	function trigMenu(trig: TriggerDef, canDelete: boolean): ContextMenuInput[] | null {
		closeRowMenus();
		const m = machine;
		if (!m) return null;
		return triggerMenu(
			trig,
			{
				running: busyTriggerId === trig.id,
				toggling: busyToggleTriggerId === trig.id,
				deleting: busyDeleteTriggerId === trig.id
			},
			{
				runNow: () => handleFireTrigger(trig.id),
				toggleEnabled: () => toggleTriggerEnabled(trig),
				remove: canDelete
					? () => {
							pendingConfirm = {
								kind: 'delete_schedule',
								slug: m.slug,
								triggerId: trig.id,
								triggerName: trig.name
							};
						}
					: undefined
			}
		);
	}

	function snapMenu(snap: Snapshot): ContextMenuInput[] | null {
		closeRowMenus();
		const m = machine;
		if (!m) return null;
		const label = snap.label || snap.id;
		const ask = (kind: 'restore_snapshot' | 'delete_snapshot') => {
			pendingConfirm = {
				kind,
				slug: m.slug,
				machineName: m.name || m.slug,
				snapId: snap.id,
				snapLabel: label
			};
		};
		return snapshotMenu(
			{ label, busy: busySnapshot === snap.id },
			{ restore: () => ask('restore_snapshot'), remove: () => ask('delete_snapshot') }
		);
	}

	function handleWindowClick(e: MouseEvent): void {
		if (!(e.target instanceof Node)) return;
		const el = e.target as HTMLElement;
		if (!el.closest?.('.mi-overflow-wrap')) {
			if (powerMenuOpen) powerMenuOpen = false;
			if (schedMenuFor) schedMenuFor = null;
			if (snapMenuFor) snapMenuFor = null;
		}
	}

	$effect(() => {
		if (typeof window === 'undefined') return;
		if (!powerMenuOpen && !schedMenuFor && !snapMenuFor) return;
		const onCaptureEscape = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			const wasPower = powerMenuOpen;
			e.preventDefault();
			e.stopImmediatePropagation();
			powerMenuOpen = false;
			schedMenuFor = null;
			snapMenuFor = null;
			if (wasPower) {
				requestAnimationFrame(() => {
					powerMenuBtnEl?.focus({ preventScroll: true });
				});
			}
		};
		window.addEventListener('keydown', onCaptureEscape, true);
		return () => {
			window.removeEventListener('keydown', onCaptureEscape, true);
		};
	});

	function autofocus(node: HTMLElement): void {
		requestAnimationFrame(() => node.focus());
	}
</script>

<svelte:window onclick={handleWindowClick} />

<section class="mi-root" aria-label="Machine settings">
	{#snippet sectionTabs()}
		<div class="mi-head-tabs" role="tablist" aria-label="Machine sections">
			<button
				type="button"
				role="tab"
				class="mi-tab ws-interactive"
				aria-selected={currentTab === 'overview'}
				onclick={() => selectTab('overview')}
			>
				<span>Overview</span>
			</button>
			<button
				type="button"
				role="tab"
				class="mi-tab ws-interactive"
				aria-selected={currentTab === 'access'}
				onclick={() => selectTab('access')}
			>
				<span>Access</span>
			</button>
		</div>
	{/snippet}

	{#snippet machineLead()}
		{#if isSecondaryTab}
			<div class="mi-head-subview">
				<button
					type="button"
					class="mi-subview-back ws-interactive"
					onclick={() => selectTab('overview')}
				>
					<Icons name="arrow-left" size={13} />
					<span>Overview</span>
				</button>
				<span class="mi-subview-sep" aria-hidden="true">/</span>
				<h2 class="mi-subview-title">{secondaryTabTitle}</h2>
			</div>
		{:else}
			{@render sectionTabs()}
		{/if}
	{/snippet}

	{#if !isMobile}
		<InspectorHead
			title="Machine"
			left={machine ? machineLead : undefined}
			leadFill={Boolean(machine) && !isSecondaryTab}
			{fullWidth}
			{onToggleFullWidth}
			{onClose}
		/>
	{:else if machine && !isSecondaryTab}
		<!-- On a phone the shell's header names the machine; its sections take the one second bar. -->
		<div class="mi-subhead">
			{@render sectionTabs()}
		</div>
	{/if}

	{#if !machine}
		<div class="mi-empty">No machine selected.</div>
	{:else}
		{#snippet overviewContent()}
			{@const totalMemGb = nominalMemoryGb(machine)}
			{@const showPowerMenuActions = !isLocalHost && (isAwake || isResting || machine.state === 'error')}
			{@const powerBusy = busyLifecycle !== null || workspaceStore.restartingMachine}
			{@const sizeable = canChangeSize(machine)}
			<section
				class="mi-overview-stack"
				aria-label="Machine summary"
				use:contextMenuTarget={{ label: 'Machine actions', build: headerMenu }}
			>
				<div class="mi-state-summary">
					<div class="mi-state-lead">
						<MachineStatusGlyph {machine} snowflakeSize={12} />
						<span class="mi-state-name">{machine.name}</span>
						<span class="mi-status-sep" aria-hidden="true">·</span>
						<span class="mi-status-text" class:is-err={machine.state === 'error'}>
							{plainStatusLabel}
						</span>
					</div>

					<div class="mi-power-inline">
						{#if isLocalHost}
							<span class="mi-state-meta">Always on</span>
						{:else if isAwake}
							<button
								type="button"
								class="mi-tonal-btn ws-interactive"
								disabled={powerBusy}
								onclick={() => void runAction('freeze')}
							>
								{busyLifecycle === 'freeze' ? 'Freezing…' : 'Freeze'}
							</button>
						{:else if isResting}
							<button
								type="button"
								class="mi-primary-btn ws-interactive"
								disabled={powerBusy}
								onclick={() => void runAction('wake')}
							>
								{busyLifecycle === 'wake' ? `${wakeCopy.doing}…` : wakeCopy.verb}
							</button>
						{:else if isStopped}
							<button
								type="button"
								class="mi-primary-btn ws-interactive"
								disabled={powerBusy}
								onclick={() => void runAction('start')}
							>
								{busyLifecycle === 'start' ? 'Starting…' : 'Start'}
							</button>
						{/if}

						<div class="mi-overflow-wrap">
							<button
								bind:this={powerMenuBtnEl}
								type="button"
								class="mi-icon-btn ws-interactive"
								aria-expanded={powerMenuOpen}
								aria-label="Machine actions"
								title="Machine actions"
								onclick={() => (powerMenuOpen = !powerMenuOpen)}
							>
								<Icons name="more" size={14} />
							</button>
							{#if powerMenuOpen}
								<div class="mi-overflow-menu" role="menu">
									{#if showPowerMenuActions}
										{#if isAwake}
											<button
												type="button"
												role="menuitem"
												class="mi-overflow-item ws-interactive"
												disabled={powerBusy}
												onclick={() => void runAction('pause')}
											>
												<Icons name="pause" size={13} />
												<span>{busyLifecycle === 'pause' ? 'Pausing…' : 'Pause'}</span>
											</button>
										{/if}
										<button
											type="button"
											role="menuitem"
											class="mi-overflow-item ws-interactive"
											disabled={powerBusy}
											onclick={() => {
												powerMenuOpen = false;
												pendingConfirm = {
													kind: 'restart',
													slug: machine.slug,
													name: machine.name || machine.slug
												};
											}}
										>
											<Icons name="refresh" size={13} />
											<span>{workspaceStore.restartingMachine ? 'Restarting…' : 'Restart'}</span>
										</button>
									{/if}
									{#if sizeable}
										<button
											type="button"
											role="menuitem"
											class="mi-overflow-item ws-interactive"
											disabled={powerBusy}
											onclick={() => {
												powerMenuOpen = false;
												changeSize.open(machine.slug);
											}}
										>
											<Icons name="sliders" size={13} />
											<span>Change size…</span>
										</button>
									{/if}
									{#if showPowerMenuActions && (isAwake || isResting)}
										<button
											type="button"
											role="menuitem"
											class="mi-overflow-item mi-overflow-item--danger ws-interactive"
											disabled={powerBusy}
											onclick={() => {
												powerMenuOpen = false;
												pendingConfirm = {
													kind: 'shutdown',
													slug: machine.slug,
													name: machine.name || machine.slug
												};
											}}
										>
											<Icons name="power" size={13} />
											<span>Shut down</span>
										</button>
									{/if}
									{#if showPowerMenuActions || sizeable}
										<div class="mi-overflow-sep" role="separator"></div>
									{/if}
									<button
										type="button"
										role="menuitem"
										class="mi-overflow-item ws-interactive"
										onclick={() => openSecondaryTab('snapshots')}
									>
										<Icons name="layers" size={13} />
										<span class="mi-overflow-label">Snapshots</span>
										{#if snapshots.length > 0}
											<span class="mi-overflow-count ws-tabular">{snapshots.length}</span>
										{/if}
									</button>
									<button
										type="button"
										role="menuitem"
										class="mi-overflow-item ws-interactive"
										onclick={() => openSecondaryTab('automations')}
									>
										<Icons name="clock" size={13} />
										<span class="mi-overflow-label">Automations</span>
										{#if scheduleTriggers.length + webhooks.length + webhookTriggers.length > 0}
											<span class="mi-overflow-count ws-tabular">
												{scheduleTriggers.length + webhooks.length + webhookTriggers.length}
											</span>
										{/if}
									</button>
								</div>
							{/if}
						</div>
					</div>
				</div>

				<div class="mi-kv-list">
					<div class="mi-kv-row">
						<span class="mi-kv-k">Size</span>
						{#if sizeable}
							<button
								type="button"
								class="mi-kv-v mi-kv-link ws-tabular ws-interactive"
								title="Change size"
								disabled={powerBusy}
								onclick={() => changeSize.open(machine.slug)}
							>
								<span class="ws-mono">{machine.size}</span> · {totalMemGb} GB
							</button>
						{:else}
							<span class="mi-kv-v ws-tabular">
								<span class="ws-mono">{machine.size}</span>
								<span class="mi-kv-unit"> · {totalMemGb} GB</span>
							</span>
						{/if}
					</div>

					<div class="mi-kv-row mi-kv-row--meter">
						<span class="mi-kv-k">Memory</span>
						<div class="mi-meter-col">
							<span class="mi-kv-v ws-tabular">
								{formatGbFromMb(machine.memory_used_mb)} / {totalMemGb} GB
							</span>
							<div class="mi-meter-track">
								<div
									class="mi-meter-fill"
									class:is-err={meterTone(ramPct) === 'err'}
									style:width={`${ramPct}%`}
								></div>
							</div>
						</div>
					</div>

					<div class="mi-kv-row mi-kv-row--meter">
						<span class="mi-kv-k">Disk</span>
						<div class="mi-meter-col">
							<span class="mi-kv-v ws-tabular">
								{Math.round(machine.disk_used_gb)} / {Math.round(machine.disk_gb)} GB
							</span>
							<div class="mi-meter-track">
								<div
									class="mi-meter-fill"
									class:is-err={meterTone(diskPct) === 'err'}
									style:width={`${diskPct}%`}
								></div>
							</div>
						</div>
					</div>

					{#if machine.default_repo}
						<div
							class="mi-kv-row"
							use:contextMenuTarget={{ label: 'Repository actions', build: repoMenu }}
						>
							<span class="mi-kv-k">Repository</span>
							<button
								type="button"
								class="mi-kv-v mi-kv-link ws-mono ws-interactive"
								title={`Browse ${machine.default_repo}`}
								onclick={() => {
									workspaceStore.openFile(repoFolder(machine.default_repo), { pin: true });
								}}
							>
								{formatRepoPath(machine.default_repo)}
							</button>
						</div>
					{/if}

					<div class="mi-kv-row mi-kv-row--ssh">
						<span class="mi-kv-k">SSH</span>
						<div class="mi-ssh-val">
							<code class="mi-ssh-cmd ws-mono" title={`repose ssh ${machine.slug}`}>
								repose ssh {machine.slug}
							</code>
							<button
								type="button"
								class="mi-ssh-copy ws-interactive"
								aria-label="Copy SSH command"
								title="Copy SSH command"
								onclick={() => copySshCommand(machine.slug)}
							>
								<Icons name="copy" size={14} />
							</button>
						</div>
					</div>
				</div>
			</section>

			{#snippet lendPortForm()}
				<div class="mi-lend-row">
					<button
						type="button"
						class="mi-lend-trigger ws-interactive"
						aria-expanded={lendFormOpen}
						onclick={() => {
							lendFormOpen = !lendFormOpen;
							lendError = null;
						}}
					>
						<span class="mi-prefs-chev" class:is-open={lendFormOpen} aria-hidden="true">
							<Icons name="chevron-right" size={12} />
						</span>
						<span>Lend laptop port</span>
					</button>

					{#if lendFormOpen}
						<form
							class="mi-lend-form"
							onsubmit={(e) => {
								e.preventDefault();
								void submitLendPort();
							}}
						>
							<div class="mi-lend-inputs">
								<label class="mi-lend-field">
									<span class="mi-lend-label">Laptop port</span>
									<input
										type="text"
										inputmode="numeric"
										class="mi-input mi-lend-input ws-mono"
										bind:value={lendLocalPort}
										disabled={busyLendPort}
										placeholder="e.g. 5037"
										aria-label="Laptop port"
									/>
								</label>
								<label class="mi-lend-field">
									<span class="mi-lend-label">Machine port</span>
									<input
										type="text"
										inputmode="numeric"
										class="mi-input mi-lend-input ws-mono"
										bind:value={lendRemotePort}
										disabled={busyLendPort}
										placeholder="Same as laptop"
										aria-label="Machine port"
									/>
								</label>
							</div>
							{#if lendError}
								<span class="mi-field-err">{lendError}</span>
							{/if}
							<div class="mi-lend-actions">
								<button
									type="button"
									class="mi-ghost-btn ws-interactive"
									disabled={busyLendPort}
									onclick={() => {
										lendFormOpen = false;
										lendError = null;
									}}
								>
									Cancel
								</button>
								<button
									type="submit"
									class="mi-primary-btn ws-interactive"
									disabled={busyLendPort || !lendLocalPort.trim()}
								>
									{busyLendPort ? 'Lending…' : 'Lend'}
								</button>
							</div>
						</form>
					{/if}
				</div>
			{/snippet}

			<MachinePortsSection
				{listeningPorts}
				tunnels={overviewExt?.tunnels}
				{isAwake}
				{selfPort}
				busyAutoForward={busyHostAutoForward}
				{busyRemoveReversePort}
				onToggleAutoForward={overviewExt?.setAutoForward ? toggleHostAutoForward : undefined}
				onRemoveReverse={overviewExt?.removeReverse ? handleRemoveReverse : undefined}
				lendPort={overviewExt?.addReverse ? lendPortForm : undefined}
			/>

			{#if slug && isAwake}
				<AgentLoginsSection
					agents={agentLogins.list(slug)}
					secretsHref={agentSecretsHref}
					onLogin={(agent) => agentLogins.open(slug, agent)}
					onOpenSecrets={(href) => void workspaceHost.openExternal(href)}
				/>
			{/if}

			{#if overviewExt?.bridge && slug}
				<MachineChromeBridgeSection
					{slug}
					bridge={overviewExt.bridge}
					onStart={overviewExt.startBridge}
					onStop={overviewExt.stopBridge}
				/>
			{/if}

			<section class="mi-prefs-section">
				<button
					type="button"
					class="mi-prefs-trigger ws-interactive"
					aria-expanded={prefsOpen}
					onclick={() => (prefsOpen = !prefsOpen)}
				>
					<span class="mi-prefs-chev" class:is-open={prefsOpen} aria-hidden="true">
						<Icons name="chevron-right" size={13} />
					</span>
					<span>Preferences &amp; details</span>
				</button>

				{#if prefsOpen}
					<div class="mi-prefs-body">
						<div class="mi-kv-row mi-kv-switch-row">
							<span class="mi-switch-copy">
								<span class="mi-kv-k mi-kv-k--ink">Notifications</span>
								<span class="mi-kv-hint">When an agent finishes or needs you</span>
								{#if workspaceStore.notifyChannelsConfigured === false}
									{#if workspaceHost.kind !== 'desktop' && !workspaceHost.capabilities.externalLinks && workspaceStore.health?.mode !== 'local'}
										<a
											class="mi-link mi-notify-link"
											href={resolve('/settings/notifications')}
											target="_blank"
											rel="noopener noreferrer"
										>
											Set up channels ↗
										</a>
									{:else}
										<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
										<a
											class="mi-link mi-notify-link"
											href={hostedDashboardUrl('/settings/notifications')}
											target="_blank"
											rel="noopener noreferrer"
											onclick={(e) => {
												e.preventDefault();
												void workspaceHost.openExternal(hostedDashboardUrl('/settings/notifications'));
											}}
										>
											Set up channels ↗
										</a>
										<!-- eslint-enable svelte/no-navigation-without-resolve -->
									{/if}
								{/if}
							</span>
							<ToggleSwitch
								checked={workspaceStore.notifyWhenAway}
								ariaLabel="Notifications"
								disabled={busyNotify}
								onchange={() => void toggleNotifyWhenAway()}
							/>
						</div>

						{#if workspaceStore.waitAtLimitKnown}
							<div class="mi-kv-row mi-kv-switch-row">
								<span class="mi-switch-copy">
									<span class="mi-kv-k mi-kv-k--ink">Continue after a usage limit</span>
									<span class="mi-kv-hint">When the limit lifts within 12 hours</span>
								</span>
								<ToggleSwitch
									checked={!workspaceStore.waitAtLimit}
									ariaLabel="Continue after a usage limit"
									disabled={busyWaitAtLimit}
									onchange={() => void toggleWaitAtLimit()}
								/>
							</div>
						{/if}

						<div class="mi-kv-row">
							<span class="mi-kv-k">Host</span>
							<span class="mi-kv-v">
								{machine.is_local ? 'local' : machine.host_name || 'hosted'}
							</span>
						</div>

						{#if !machine.default_repo}
							<div class="mi-kv-row">
								<span class="mi-kv-k">Repository</span>
								<span class="mi-kv-v mi-kv-muted ws-mono">None</span>
							</div>
						{/if}
					</div>
				{/if}
			</section>
		{/snippet}

		{#snippet accessContent()}
			{#if connectors.length === 0}
				<section class="mi-section">
					<div class="mi-sec-head">
						<h3 class="mi-sec-title">Connectors</h3>
					</div>
					<p class="mi-empty-line">No connectors configured.</p>
				</section>
			{:else}
				{#if activeAccessConnectors.length > 0}
					<section class="mi-section">
						<div class="mi-sec-head">
							<h3 class="mi-sec-title">Connectors</h3>
						</div>

						<div class="mi-flat-list">
							{#each activeAccessConnectors as conn (conn.connector)}
								{@const ttl =
									conn.status === 'live' && !conn.standing
										? workspaceStore.formatRemainingTtl(conn.expires_at)
										: ''}
								{@const isBroken = conn.health === 'broken'}
								{@const isReconnectOpen = isBroken && reconnectHelpFor === conn.connector}

								<div
									class="mi-flat-row"
									use:contextMenuTarget={{ label: 'Connector actions', build: () => connMenu(conn) }}
								>
									<div class="mi-row-main">
										<div class="mi-row-info">
											<span class="mi-row-name ws-mono">{conn.connector}</span>
											<div class="mi-row-sub">
												{#if isBroken}
													<span class="ws-dot-err" aria-hidden="true"></span>
													<span class="mi-tone-err">Reconnect needed</span>
												{:else if conn.standing}
													<span>
														Standing grant{#if conn.scope} · {formatApprovalScopeInline(conn.scope, 'connector_grant')}{/if}
													</span>
												{:else if conn.status === 'live'}
													<span class="ws-tabular">
														{#if conn.scope}{formatApprovalScopeInline(conn.scope, 'connector_grant')} · {/if}
														{#if ttl}{ttl} left{:else}Active{/if}
													</span>
												{/if}
											</div>
										</div>

										<div class="mi-row-actions">
											{#if isBroken}
												<button
													type="button"
													class="mi-subtle-btn ws-interactive"
													aria-expanded={isReconnectOpen}
													onclick={() =>
														(reconnectHelpFor = isReconnectOpen ? null : conn.connector)}
												>
													Reconnect
												</button>
											{:else if conn.standing}
												{#if workspaceHost.kind !== 'desktop' && !workspaceHost.capabilities.externalLinks && workspaceStore.health?.mode !== 'local'}
													<a
														class="mi-link"
														href={resolve('/connectors')}
														target="_blank"
														rel="noopener noreferrer"
													>
														Manage ↗
													</a>
												{:else}
													<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
													<a
														class="mi-link"
														href={hostedDashboardUrl('/connectors')}
														target="_blank"
														rel="noopener noreferrer"
														onclick={(e) => {
															e.preventDefault();
															void workspaceHost.openExternal(hostedDashboardUrl('/connectors'));
														}}
													>
														Manage ↗
													</a>
													<!-- eslint-enable svelte/no-navigation-without-resolve -->
												{/if}
											{:else if conn.status === 'live'}
												<button
													type="button"
													class="mi-ghost-btn mi-ghost-btn--danger ws-interactive"
													disabled={busyRevokeId === conn.id}
													onclick={() => {
														pendingConfirm = {
															kind: 'revoke_grant',
															slug: machine.slug,
															machineName: machine.name || machine.slug,
															grantId: conn.id,
															connector: conn.connector
														};
													}}
												>
													{busyRevokeId === conn.id ? 'Revoking…' : 'Revoke'}
												</button>
											{/if}
										</div>
									</div>

									{#if isReconnectOpen}
										<div class="mi-reconnect-help">
											<p>
												Reconnect <span class="ws-mono">{conn.connector}</span> in Account
												settings to restore access.
											</p>
											<div class="mi-reconnect-actions">
												<button
													type="button"
													class="mi-subtle-btn ws-interactive"
													onclick={() => (reconnectHelpFor = null)}
												>
													Done
												</button>
												{#if workspaceHost.kind !== 'desktop' && !workspaceHost.capabilities.externalLinks && workspaceStore.health?.mode !== 'local'}
													<a
														class="mi-primary-btn mi-link-btn ws-interactive"
														href={resolve('/connectors')}
														target="_blank"
														rel="noopener noreferrer"
													>
														Open Account settings ↗
													</a>
												{:else}
													<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
													<a
														class="mi-primary-btn mi-link-btn ws-interactive"
														href={hostedDashboardUrl('/connectors')}
														target="_blank"
														rel="noopener noreferrer"
														onclick={(e) => {
															e.preventDefault();
															void workspaceHost.openExternal(hostedDashboardUrl('/connectors'));
														}}
													>
														Open Account settings ↗
													</a>
													<!-- eslint-enable svelte/no-navigation-without-resolve -->
												{/if}
											</div>
										</div>
									{/if}
								</div>
							{/each}
						</div>
					</section>
				{/if}

				{#if availableConnectors.length > 0}
					<section class="mi-section">
						<div class="mi-sec-head">
							<h3 class="mi-sec-title">Available on request</h3>
							<span class="mi-sec-meta ws-tabular">{availableConnectors.length}</span>
						</div>

						<p class="mi-helper-line">Agents ask when needed</p>

						<div class="mi-chip-wrap">
							{#each availableConnectors as conn (conn.connector)}
								{@const isUnavail = conn.health === 'not_on_this_host'}
								<span
									class="mi-conn-chip ws-mono"
									class:is-unavail={isUnavail}
									title={isUnavail ? 'Unavailable on this host' : undefined}
								>
									{conn.connector}
								</span>
							{/each}
						</div>
					</section>
				{/if}
			{/if}

			<McpSetupSection
				machineSlug={slug}
				isAwake={isAwake || isLocalHost}
				wakeVerb={machineWakeWords(machine).verb}
				refreshKey={mcpRefreshKey}
			/>

			<footer class="mi-access-footer">
				{#if workspaceHost.kind !== 'desktop' && !workspaceHost.capabilities.externalLinks && workspaceStore.health?.mode !== 'local'}
					<a
						class="mi-footer-link ws-interactive"
						href={resolve('/connectors')}
						target="_blank"
						rel="noopener noreferrer"
					>
						<span>Standing grants in Account &amp; Billing</span>
						<span aria-hidden="true">↗</span>
					</a>
				{:else}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
					<a
						class="mi-footer-link ws-interactive"
						href={hostedDashboardUrl('/connectors')}
						target="_blank"
						rel="noopener noreferrer"
						onclick={(e) => {
							e.preventDefault();
							void workspaceHost.openExternal(hostedDashboardUrl('/connectors'));
						}}
					>
						<span>Standing grants in Account &amp; Billing</span>
						<span aria-hidden="true">↗</span>
					</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
			</footer>
		{/snippet}

		{#snippet modeTag(trig: TriggerDef)}
			{#if trig.headless !== undefined}
				<span class="mi-muted-tag">{trig.headless ? 'Background' : 'Thread'}</span>
			{/if}
		{/snippet}

		{#snippet runStatus(run: TriggerRun)}
			{@const skipped = runWasSkipped(run)}
			<span
				class="hk-dot"
				class:hk-dot--on={run.status === 'ok'}
				class:hk-dot--busy={run.status === 'running' && !skipped}
				class:hk-dot--err={run.status === 'error'}
				aria-hidden="true"
			></span>
			<span class:mi-tone-err={run.status === 'error'}>{runStatusWord(run)}</span>
			<span class="mi-auto-time ws-tabular">
				<span class="mi-dot-sep" aria-hidden="true">·</span>
				<span>
					{formatRelative(run.started_at)}{#if formatLocalTime(run.started_at)}{` (${formatLocalTime(run.started_at)})`}{/if}
				</span>
			</span>
		{/snippet}

		{#snippet lastRun(trig: TriggerDef)}
			{#if trig.last_run}
				{@const run = trig.last_run}
				{@const opens = runTarget(trig, run)}
				{@const note = runNote(run)}
				<div class="mi-auto-last">
					<div class="mi-row-sub mi-auto-status">
						{#if opens}
							<button
								type="button"
								class="mi-run-open ws-interactive"
								title={opens === 'thread' ? 'Open thread' : 'Open output'}
								onclick={() => openRun(trig, run)}
							>
								{@render runStatus(run)}
								<span class="hk-sr">
									{opens === 'thread' ? 'Open thread' : 'Open output'} for {trig.name}
								</span>
								<Icons name="chevron-right" size={12} />
							</button>
						{:else}
							{@render runStatus(run)}
						{/if}
						{#if run.wake_ms}
							<span class="mi-muted-tag">{formatWakeMs(run.wake_ms)}</span>
						{/if}
					</div>
					{#if note}<p class="mi-run-note" title={note}>{note}</p>{/if}
				</div>
			{:else}
				<span class="mi-row-sub">Not run yet</span>
			{/if}
		{/snippet}

		{#snippet automationsContent()}
			<section class="mi-section">
				<div class="mi-sec-head">
					<div class="mi-sec-lead">
						<h3 class="mi-sec-title">Schedules</h3>
						{#if scheduleTriggers.length > 0}
							<span class="mi-sec-meta ws-tabular">{scheduleTriggers.length}</span>
						{/if}
					</div>
					{#if !schedFormOpen}
						<button
							type="button"
							class="mi-tonal-btn ws-interactive"
							onclick={openNewScheduleForm}
						>
							+ New schedule
						</button>
					{/if}
				</div>

				{#if schedFormOpen}
					<form
						class="mi-sched-form"
						onsubmit={(e) => {
							e.preventDefault();
							void submitNewSchedule();
						}}
					>
						<div class="mi-field">
							<label class="mi-field-label" for="mi-sched-name">Name</label>
							<input
								id="mi-sched-name"
								type="text"
								class="mi-input"
								use:autofocus
								bind:value={schedName}
								placeholder="morning-triage"
								autocomplete="off"
								spellcheck="false"
								aria-invalid={Boolean(schedNameError)}
								aria-describedby="mi-sched-name-note"
							/>
							<span
								id="mi-sched-name-note"
								class={schedNameError ? 'mi-field-err' : 'mi-field-hint'}
								aria-live="polite"
							>
								{#if schedNameError}
									{schedNameError}
								{:else if schedSlug && schedSlug !== schedName.trim()}
									Saved as <span class="ws-mono">{schedSlug}</span>
								{/if}
							</span>
						</div>

						<div class="mi-field">
							<span class="mi-field-label">Schedule</span>
							<SegmentedControl
								options={[
									{ value: 'every_15m', label: 'Every 15m' },
									{ value: 'hourly', label: 'Hourly' },
									{ value: 'daily', label: 'Daily' },
									{ value: 'custom', label: 'Custom' }
								]}
								value={schedPreset}
								ariaLabel="Schedule cadence"
								role="group"
								size="md"
								fullWidth={true}
								onchange={(v) => (schedPreset = v)}
							/>

							{#if schedPreset === 'daily'}
								<div class="mi-time-row">
									<label class="mi-time-label" for="mi-sched-time">Time ({localZone})</label>
									<input
										id="mi-sched-time"
										type="time"
										class="mi-input mi-time-input"
										bind:value={schedDailyTime}
									/>
								</div>
							{:else if schedPreset === 'custom'}
								<input
									type="text"
									class="mi-input ws-mono"
									bind:value={schedCustomSpec}
									onblur={() => (schedCustomTouched = true)}
									placeholder="weekdays 09:00"
									autocomplete="off"
									spellcheck="false"
									aria-label="Custom schedule"
									aria-invalid={Boolean(customSpecError)}
									aria-describedby="mi-sched-custom-note"
								/>
								<span
									id="mi-sched-custom-note"
									class={customSpecError ? 'mi-field-err' : 'mi-field-hint'}
								>
									{customSpecError ||
										`Or every 2h, mon,thu 18:30, monthly 1 09:00. Times are in ${localZone}.`}
								</span>
							{/if}
						</div>

						<div class="mi-field">
							<label class="mi-field-label" for="mi-sched-agent">Agent</label>
							<div class="mi-select-wrap">
								<select id="mi-sched-agent" class="mi-input mi-select" bind:value={schedAgent}>
									{#each scheduleAgents as ag (ag.kind)}
										<option value={ag.kind}>{ag.label}</option>
									{/each}
								</select>
								<span class="mi-select-chev" aria-hidden="true">
									<Icons name="chevron-down" size={14} />
								</span>
							</div>
						</div>

						<div class="mi-field">
							<span class="mi-field-label">Runs as</span>
							<SegmentedControl
								options={[
									{ value: 'background', label: 'Background', disabled: schedThreadOnly },
									{ value: 'thread', label: 'Workspace thread' }
								]}
								value={effectiveRunMode}
								ariaLabel="Runs as"
								role="radiogroup"
								size="md"
								fullWidth={true}
								onchange={(v) => (schedRunMode = v)}
							/>
							<span class="mi-field-hint" data-testid="mi-sched-mode-note">
								{#if schedThreadOnly}
									Antigravity CLI runs in a thread.
								{:else if effectiveRunMode === 'background'}
									The agent runs once and exits.
								{:else}
									You get a thread you can follow and reply to.
								{/if}
							</span>
						</div>

						<div class="mi-field">
							<span class="mi-field-label">If the machine is stopped</span>
							<SegmentedControl
								options={[
									{ value: 'start', label: 'Start it' },
									{ value: 'start-stop', label: 'Start, then stop' },
									{ value: 'skip', label: 'Skip the run' }
								]}
								value={schedStopped}
								ariaLabel="If the machine is stopped"
								role="radiogroup"
								size="md"
								fullWidth={true}
								onchange={(v) => (schedStopped = v)}
							/>
						</div>

						<div class="mi-field">
							<label class="mi-field-label" for="mi-sched-prompt">Prompt</label>
							<textarea
								id="mi-sched-prompt"
								rows="3"
								class="mi-textarea"
								bind:value={schedPrompt}
								placeholder="Check failed builds and summarize root causes"
							></textarea>
						</div>

						<div class="mi-form-actions">
							<button
								type="button"
								class="mi-ghost-btn ws-interactive"
								disabled={schedSubmitting}
								onclick={() => (schedFormOpen = false)}
							>
								Cancel
							</button>
							<button
								type="submit"
								class="mi-primary-btn ws-interactive"
								disabled={!canSubmitSchedule}
							>
								{schedSubmitting ? 'Creating…' : 'Create'}
							</button>
						</div>
					</form>
				{/if}

				{#if scheduleTriggers.length === 0}
					<p class="mi-empty-line">No schedules configured</p>
				{:else}
					{#if scheduleTriggers.length > 1}
						<div class="mi-sched-filters" role="group" aria-label="Filter schedules">
							<button
								type="button"
								class="mi-filter-chip ws-interactive"
								class:is-active={schedFilter === 'all'}
								onclick={() => (schedFilter = 'all')}
							>
								All <span class="ws-tabular">{scheduleTriggers.length}</span>
							</button>
							<button
								type="button"
								class="mi-filter-chip ws-interactive"
								class:is-active={schedFilter === 'active'}
								onclick={() => (schedFilter = 'active')}
							>
								Active <span class="ws-tabular">{activeScheduleCount}</span>
							</button>
							{#if failingScheduleCount > 0}
								<button
									type="button"
									class="mi-filter-chip mi-filter-chip--err ws-interactive"
									class:is-active={schedFilter === 'failing'}
									onclick={() => (schedFilter = 'failing')}
								>
									Failing <span class="ws-tabular">{failingScheduleCount}</span>
								</button>
							{/if}
							{#if scheduleTriggers.length > activeScheduleCount}
								<button
									type="button"
									class="mi-filter-chip ws-interactive"
									class:is-active={schedFilter === 'paused'}
									onclick={() => (schedFilter = 'paused')}
								>
									Paused <span class="ws-tabular">{scheduleTriggers.length - activeScheduleCount}</span>
								</button>
							{/if}
						</div>
					{/if}
					<div class="mi-flat-list">
						{#each filteredScheduleTriggers as trig (trig.id)}
							{@const enabled = trig.enabled}
							{@const isMenuOpen = schedMenuFor === trig.id}
							<div
								class="mi-flat-row mi-auto-row"
								use:contextMenuTarget={{ label: 'Schedule actions', build: () => trigMenu(trig, true) }}
							>
								<div class="mi-auto-head">
									<span class="mi-row-name" class:is-paused={!enabled}>
										{trig.name}
									</span>
									<div class="mi-auto-controls">
										<ToggleSwitch
											checked={enabled}
											ariaLabel={enabled ? `Pause ${trig.name}` : `Enable ${trig.name}`}
											disabled={busyToggleTriggerId === trig.id}
											onchange={() => void toggleTriggerEnabled(trig)}
										/>
									</div>
								</div>

								<div class="mi-row-sub">
									<span title={trig.zone ? `${trig.spec} ${trig.zone}` : trig.spec}>
										{formatScheduleSpec(trig)}
									</span>
									{@render modeTag(trig)}
								</div>

								<div class="mi-auto-foot">
									{@render lastRun(trig)}

									<div class="mi-auto-foot-actions">
										<button
											type="button"
											class="mi-tonal-btn mi-run-btn ws-interactive"
											disabled={busyTriggerId === trig.id || !enabled}
											onclick={() => void handleFireTrigger(trig.id)}
										>
											<Icons name="play" size={11} />
											<span>{busyTriggerId === trig.id ? 'Running…' : 'Run now'}</span>
										</button>
										<div class="mi-overflow-wrap">
											<button
												type="button"
												class="mi-icon-btn mi-auto-more ws-interactive"
												disabled={busyDeleteTriggerId === trig.id}
												aria-expanded={isMenuOpen}
												aria-label={`More actions for ${trig.name}`}
												onclick={() => {
													schedMenuFor = isMenuOpen ? null : trig.id;
												}}
											>
												<Icons name="more" size={14} />
											</button>
											{#if isMenuOpen}
												<div class="mi-overflow-menu" role="menu">
													<button
														type="button"
														role="menuitem"
														class="mi-overflow-item mi-overflow-item--danger ws-interactive"
														onclick={() => {
															schedMenuFor = null;
															pendingConfirm = {
																kind: 'delete_schedule',
																slug: machine.slug,
																triggerId: trig.id,
																triggerName: trig.name
															};
														}}
													>
														<Icons name="trash" size={13} />
														<span>Delete</span>
													</button>
												</div>
											{/if}
										</div>
									</div>
								</div>
							</div>
						{/each}
					</div>
				{/if}
			</section>

			{#if webhooks.length > 0 || webhookTriggers.length > 0}
				<section class="mi-section">
					<div class="mi-sec-head">
						<h3 class="mi-sec-title">Webhooks</h3>
						<span class="mi-sec-meta ws-tabular">
							{webhooks.length + webhookTriggers.length}
						</span>
					</div>
					<div class="mi-flat-list">
						{#each webhookTriggers as trig (trig.id)}
							{@const enabled = trig.enabled}
							<div
								class="mi-flat-row mi-auto-row"
								use:contextMenuTarget={{ label: 'Webhook actions', build: () => trigMenu(trig, false) }}
							>
								<div class="mi-auto-head">
									<span class="mi-row-name" class:is-paused={!enabled}>
										{trig.name}
									</span>
									<div class="mi-auto-controls">
										<ToggleSwitch
											checked={enabled}
											ariaLabel={enabled ? `Pause ${trig.name}` : `Enable ${trig.name}`}
											disabled={busyToggleTriggerId === trig.id}
											onchange={() => void toggleTriggerEnabled(trig)}
										/>
									</div>
								</div>

								<div class="mi-row-sub">
									<span class="ws-mono">{trig.spec}</span>
									{@render modeTag(trig)}
								</div>

								<div class="mi-auto-foot">
									{@render lastRun(trig)}

									<button
										type="button"
										class="mi-tonal-btn mi-run-btn ws-interactive"
										disabled={busyTriggerId === trig.id || !enabled}
										onclick={() => void handleFireTrigger(trig.id)}
									>
										<Icons name="play" size={11} />
										<span>{busyTriggerId === trig.id ? 'Running…' : 'Run now'}</span>
									</button>
								</div>
							</div>
						{/each}

						{#each webhooks as wh (wh.id)}
							<div class="mi-flat-row">
								<div class="mi-row-main">
									<div class="mi-row-info">
										<div class="mi-wh-head">
											<button
												type="button"
												class="mi-wh-name-btn ws-interactive"
												title="Copy webhook URL"
												onclick={() => copyWebhookUrl(wh.url)}
											>
												<span class="mi-row-name">{wh.name}</span>
												<span class="mi-port-tag ws-mono">:{wh.target_port}</span>
											</button>
										</div>
										<div class="mi-row-sub">
											{#if wh.last_status}
												<span class:mi-tone-err={wh.last_status >= 500}>
													HTTP {wh.last_status}
												</span>
												<span aria-hidden="true">·</span>
											{/if}
											{#if wh.last_delivery_at}
												<span class="ws-tabular">
													{formatRelative(wh.last_delivery_at)}
													{#if formatLocalTime(wh.last_delivery_at)}
														({formatLocalTime(wh.last_delivery_at)})
													{/if}
												</span>
											{:else}
												<span>No deliveries yet</span>
											{/if}
											{#if wh.allow_start}
												<span class="mi-muted-tag">Starts machine</span>
											{/if}
										</div>
									</div>

									<button
										type="button"
										class="mi-tonal-btn mi-run-btn ws-interactive"
										aria-label={`Copy webhook URL for ${wh.name}`}
										onclick={() => copyWebhookUrl(wh.url)}
									>
										<Icons name="copy" size={12} />
										<span>Copy URL</span>
									</button>
								</div>
							</div>
						{/each}
					</div>
				</section>
			{/if}
		{/snippet}

		{#snippet snapshotsContent()}
			<section class="mi-section">
				<div class="mi-sec-head">
					<div class="mi-sec-lead">
						<h3 class="mi-sec-title">Saved snapshots</h3>
						{#if snapshots.length > 0}
							<span class="mi-sec-meta ws-tabular">{snapshots.length}</span>
						{/if}
					</div>
					<button
						type="button"
						class="mi-tonal-btn ws-interactive"
						onclick={() => (snapshotFormOpen = !snapshotFormOpen)}
					>
						{snapshotFormOpen ? 'Cancel' : '+ Save snapshot'}
					</button>
				</div>

				{#if snapshotFormOpen}
					<form
						class="mi-snap-form"
						onsubmit={(e) => {
							e.preventDefault();
							void submitSnapshot();
						}}
					>
						<input
							type="text"
							class="mi-snap-input"
							use:autofocus
							bind:value={snapshotLabel}
							placeholder="Label (optional)"
							aria-label="Snapshot label"
						/>
						<button
							type="submit"
							class="mi-primary-btn ws-interactive"
							disabled={busySnapshot === 'create'}
						>
							{busySnapshot === 'create' ? 'Saving…' : 'Save'}
						</button>
					</form>
				{/if}

				{#if snapshots.length === 0}
					<div class="mi-empty-block">
						<p class="mi-empty-title">No snapshots saved</p>
						<p class="mi-empty-sub">
							Save a snapshot before risky changes so you can restore disk state later.
						</p>
					</div>
				{:else}
					<div class="mi-flat-list">
						{#each snapshots as snap (snap.id)}
							{@const isMenuOpen = snapMenuFor === snap.id}
							<div
								class="mi-flat-row"
								use:contextMenuTarget={{ label: 'Snapshot actions', build: () => snapMenu(snap) }}
							>
								<div class="mi-row-main">
									<div class="mi-row-info">
										<div class="mi-snap-title">
											<span class="mi-row-name">{snap.label || snap.id}</span>
											<span class="mi-muted-tag">{snap.kind}</span>
										</div>
										<div class="mi-row-sub ws-tabular">
											<span class="ws-mono">{formatSizeMb(snap.size_mb)}</span>
											<span aria-hidden="true">·</span>
											<span>{formatRelative(snap.created_at)}</span>
											{#if formatLocalTime(snap.created_at)}
												<span>({formatLocalTime(snap.created_at)})</span>
											{/if}
										</div>
									</div>

									<div class="mi-snap-actions">
										<button
											type="button"
											class="mi-ghost-btn ws-interactive"
											disabled={busySnapshot === snap.id}
											onclick={() => {
												snapMenuFor = null;
												pendingConfirm = {
													kind: 'restore_snapshot',
													slug: machine.slug,
													machineName: machine.name || machine.slug,
													snapId: snap.id,
													snapLabel: snap.label || snap.id
												};
											}}
										>
											Restore
										</button>

										<div class="mi-overflow-wrap">
											<button
												type="button"
												class="mi-icon-btn ws-interactive"
												disabled={busySnapshot === snap.id}
												aria-expanded={isMenuOpen}
												aria-label={`More actions for ${snap.label || snap.id}`}
												onclick={() => {
													snapMenuFor = isMenuOpen ? null : snap.id;
												}}
											>
												<Icons name="more" size={14} />
											</button>
											{#if isMenuOpen}
												<div class="mi-overflow-menu" role="menu">
													<button
														type="button"
														role="menuitem"
														class="mi-overflow-item mi-overflow-item--danger ws-interactive"
														onclick={() => {
															snapMenuFor = null;
															pendingConfirm = {
																kind: 'delete_snapshot',
																slug: machine.slug,
																machineName: machine.name || machine.slug,
																snapId: snap.id,
																snapLabel: snap.label || snap.id
															};
														}}
													>
														Delete snapshot
													</button>
												</div>
											{/if}
										</div>
									</div>
								</div>
							</div>
						{/each}
					</div>
				{/if}
			</section>
		{/snippet}

		{#if actionError}
			<div class="mi-err-strip" role="alert">
				<span>{actionError}</span>
				<button
					type="button"
					class="mi-err-dismiss"
					aria-label="Dismiss error"
					onclick={() => (actionError = null)}
				>
					×
				</button>
			</div>
		{/if}

		<div class="mi-scroll ws-scroll">
			<div class="mi-pane">
				{#if currentTab === 'overview'}
					{@render overviewContent()}
				{:else if currentTab === 'access'}
					{@render accessContent()}
				{:else if currentTab === 'automations'}
					{@render automationsContent()}
				{:else}
					{@render snapshotsContent()}
				{/if}
			</div>
		</div>
	{/if}

	<ConfirmDialog
		open={pendingConfirm !== null}
		title={confirmMeta.title}
		description={confirmMeta.description}
		confirmLabel={confirmMeta.confirmLabel}
		busyLabel={confirmMeta.busyLabel}
		tone="danger"
		busy={confirmBusy}
		testid={confirmMeta.testid}
		onconfirm={() => void executePendingConfirm()}
		onclose={() => {
			if (!confirmBusy) pendingConfirm = null;
		}}
	/>
</section>

<style>
	.mi-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		width: 100%;
		overflow: hidden;
		background: var(--ws-rail-bg);
	}

	.mi-head-subview {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		flex: 1 1 auto;
		margin-left: -6px;
	}

	/* A phone's one second bar: the sections under the shell's header. */
	.mi-subhead {
		display: flex;
		align-items: stretch;
		flex: none;
		height: var(--ws-subhead-h, 40px);
		box-sizing: border-box;
		padding: 0 16px;
		border-bottom: 1px solid var(--ws-hairline);
	}

	.mi-head-tabs {
		display: flex;
		align-items: stretch;
		gap: 16px;
		height: 100%;
		min-width: 0;
		flex: 1 1 auto;
		overflow-x: auto;
		overscroll-behavior-x: contain;
		scrollbar-width: none;
	}
	.mi-head-tabs::-webkit-scrollbar {
		display: none;
	}

	.mi-status-sep {
		color: var(--ws-ink-muted);
		font-size: var(--ws-text-sm);
		flex: none;
	}

	.mi-status-text {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
		white-space: nowrap;
		flex: none;
	}
	.mi-status-text.is-err {
		color: var(--hk-err);
	}

	.mi-icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--ws-btn-icon-size, 32px);
		height: var(--ws-btn-icon-size, 32px);
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.mi-subview-back {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 7px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
	}

	.mi-subview-sep {
		color: var(--ws-ink-muted);
		font-size: var(--ws-text-sm);
		flex: none;
		user-select: none;
	}

	.mi-subview-title {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		min-width: 0;
	}

	.mi-tab {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 100%;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
	}
	.mi-tab[aria-selected='true'] {
		color: var(--ws-ink);
	}
	.mi-tab[aria-selected='true']::after {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		bottom: -1px;
		height: 2px;
		background: var(--ws-tab-active-underline, var(--ws-ink));
	}

	.mi-err-strip {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 16px;
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: var(--ws-text-sm);
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.mi-err-dismiss {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: inherit;
		font-size: 16px;
		cursor: pointer;
	}

	.mi-empty {
		padding: 32px 16px;
		text-align: center;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-3);
	}

	.mi-scroll {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.mi-pane {
		display: flex;
		flex-direction: column;
		gap: 0;
		padding: 12px 16px 24px;
		min-width: 0;
	}
	.mi-pane > :global(section + section),
	.mi-pane > :global(section + footer) {
		margin-top: 16px;
		padding-top: 16px;
		border-top: 1px solid var(--ws-hairline);
	}

	/* Section rhythm — sentence case, zero ALL-CAPS */
	.mi-section {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.mi-sec-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.mi-sec-title {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		letter-spacing: 0;
		color: var(--ws-ink-2);
	}

	.mi-sec-meta {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	.mi-helper-line {
		margin: -4px 0 2px;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-3);
	}

	/* Overview Unified Power/State Summary + Linear 2-column hairline key-value list */
	.mi-overview-stack {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	.mi-state-summary {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 2px 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		min-width: 0;
	}

	.mi-state-lead {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
	}

	.mi-state-name {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mi-state-meta {
		font-size: var(--ws-text-sm);
		font-weight: 400;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mi-kv-list {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 8px 0 0;
		min-width: 0;
	}

	.mi-prefs-section {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.mi-prefs-trigger {
		position: relative;
		display: inline-flex;
		align-items: center;
		align-self: flex-start;
		gap: 6px;
		padding: 2px 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}

	.mi-prefs-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease);
	}
	.mi-prefs-chev.is-open {
		transform: rotate(90deg);
	}

	.mi-prefs-body {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.mi-prefs-body > :first-child {
		padding-top: 2px;
	}

	.mi-lend-row {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 0 0;
		border-top: 1px solid var(--ws-hairline);
		min-width: 0;
	}

	.mi-lend-trigger {
		position: relative;
		display: inline-flex;
		align-items: center;
		align-self: flex-start;
		gap: 5px;
		padding: 2px 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.mi-lend-form {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.mi-lend-inputs {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
		gap: 8px;
		min-width: 0;
	}

	.mi-lend-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
		min-width: 0;
	}

	.mi-lend-label {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
		font-weight: 500;
	}

	.mi-lend-input {
		height: 30px;
		font-size: var(--ws-text-sm);
		width: 100%;
		box-sizing: border-box;
	}

	.mi-lend-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 6px;
	}

	.mi-kv-row {
		display: grid;
		grid-template-columns: 84px minmax(0, 1fr);
		align-items: center;
		gap: 10px;
		padding: 10px 0;
		border-bottom: 1px solid var(--ws-hairline);
		min-width: 0;
	}
	.mi-kv-list .mi-kv-row {
		padding: 6px 0;
		border-bottom: 0;
	}
	.mi-kv-row:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	.mi-kv-row--meter {
		align-items: start;
	}

	.mi-kv-unit {
		color: var(--ws-ink-2);
		font-weight: 400;
	}

	.mi-kv-k {
		font-size: var(--ws-text-sm);
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.mi-kv-k--ink {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
	}

	.mi-kv-v {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mi-kv-link {
		border: 0;
		padding: 0;
		background: transparent;
		text-align: left;
		color: var(--ws-accent);
		cursor: pointer;
		text-decoration: underline;
		text-underline-offset: 3px;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
	}

	.mi-kv-muted {
		font-size: var(--ws-text-md);
		font-weight: 400;
		color: var(--ws-ink-2);
	}

	.mi-power-inline {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.mi-power-inline .mi-icon-btn {
		width: var(--ws-btn-sm-h, 28px);
		height: var(--ws-btn-sm-h, 28px);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
	}

	.mi-ssh-val {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		min-width: 0;
	}

	.mi-ssh-cmd {
		padding: 0;
		border: 0;
		border-radius: 0;
		background: transparent;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mi-ssh-copy {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--ws-btn-sm-h, 28px);
		height: var(--ws-btn-sm-h, 28px);
		margin: -4px -6px -4px 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	.mi-meter-col {
		display: flex;
		flex-direction: column;
		gap: 6px;
		min-width: 0;
	}

	.mi-meter-track {
		width: 100%;
		height: 4px;
		border-radius: 999px;
		background: var(--ws-meter-track);
		overflow: hidden;
	}

	.mi-meter-fill {
		height: 100%;
		border-radius: 999px;
		background: var(--ws-meter-fill);
		transition: width 160ms var(--ws-ease);
	}
	.mi-meter-fill.is-err {
		background: var(--hk-err);
	}

	.mi-switch-copy {
		display: flex;
		flex-direction: column;
		gap: 1px;
	}

	.mi-kv-hint {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	/* Flat Hairline Lists (One Surface Rule — Zero Nested Boxes) */
	.mi-sched-filters {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		margin: 4px 0 8px;
	}

	.mi-filter-chip {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.mi-filter-chip.is-active {
		border-color: var(--ws-border-strong);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		font-weight: 600;
	}
	.mi-filter-chip--err {
		color: var(--hk-err);
		border-color: color-mix(in srgb, var(--hk-err) 30%, transparent);
	}
	.mi-filter-chip--err.is-active {
		border-color: color-mix(in srgb, var(--hk-err) 45%, transparent);
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-weight: 600;
	}

	.mi-flat-list {
		display: flex;
		flex-direction: column;
	}

	.mi-flat-row {
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding: 11px 0;
		border-bottom: 1px solid var(--ws-border-soft);
	}
	.mi-flat-row:last-child {
		border-bottom: 0;
	}

	.mi-row-main {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-width: 0;
	}

	.mi-row-info {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.mi-row-name {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mi-row-name.is-paused {
		color: var(--ws-ink-3);
	}

	.mi-row-sub {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 5px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.mi-row-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.mi-tone-err {
		color: var(--hk-err);
		font-weight: 500;
	}

	/* Available Connector Calm Read-Only Borderless Tags (Zero Manual Grant Controls) */
	.mi-chip-wrap {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}

	.mi-conn-chip {
		display: inline-flex;
		align-items: center;
		height: 26px;
		padding: 0 9px;
		border: none;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: default;
		user-select: none;
	}
	.mi-conn-chip.is-unavail {
		opacity: 0.48;
	}

	.mi-access-footer {
		min-width: 0;
	}

	.mi-footer-link {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		color: var(--ws-accent);
		text-decoration: none;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
	}

	/* Buttons */
	.mi-primary-btn,
	.mi-subtle-btn,
	.mi-tonal-btn,
	.mi-ghost-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 10px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.mi-primary-btn {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}

	.mi-subtle-btn {
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
	}

	.mi-tonal-btn {
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
	}

	.mi-ghost-btn {
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		padding: 0 8px;
	}

	.mi-primary-btn:disabled {
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border: 1px solid var(--ws-primary-disabled-border, var(--ws-border-soft));
		opacity: 1;
		cursor: not-allowed;
	}
	.mi-subtle-btn:disabled,
	.mi-tonal-btn:disabled,
	.mi-ghost-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.mi-link-btn {
		text-decoration: none;
	}

	.mi-link {
		color: var(--ws-accent);
		text-decoration: none;
		font-size: var(--ws-text-sm);
		font-weight: 500;
	}

	.mi-reconnect-help {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px;
		border-radius: 8px;
		background: var(--ws-surface-subtle);
	}
	.mi-reconnect-help p {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-2);
	}
	.mi-reconnect-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 6px;
	}
	.mi-reconnect-help .mi-subtle-btn {
		background: var(--ws-control-bg);
	}

	/* Automations & Webhooks */
	.mi-kv-switch-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
	}

	.mi-notify-link {
		margin-top: 2px;
		align-self: flex-start;
	}

	.mi-sec-lead {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	/* Flush inline hairline schedule form (One-Surface Rule: zero nested bordered boxes) */
	.mi-sched-form {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 10px 0 14px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.mi-field {
		display: flex;
		flex-direction: column;
		gap: 5px;
	}

	.mi-field-label {
		font-size: var(--ws-text-sm);
		line-height: 16px;
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.mi-input,
	.mi-textarea {
		width: 100%;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		outline: none;
	}
	.mi-select option {
		background-color: var(--hk-field-solid);
		color: var(--hk-text);
	}
	.mi-input {
		height: 34px;
		padding: 0 10px;
	}
	.mi-select-wrap {
		position: relative;
		display: flex;
		align-items: center;
		width: 100%;
	}
	.mi-select {
		cursor: pointer;
		appearance: none;
		-webkit-appearance: none;
		padding-right: 32px;
	}
	.mi-select-chev {
		position: absolute;
		right: 10px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		pointer-events: none;
	}
	.mi-textarea {
		padding: 8px 10px;
		line-height: 18px;
		resize: none;
	}
	.mi-input:focus,
	.mi-textarea:focus {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.mi-time-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		margin-top: 7px;
	}

	.mi-time-label {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.mi-time-input {
		width: auto;
		min-width: 112px;
	}

	.mi-field-err {
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--hk-err);
	}

	.mi-field-hint {
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-3);
	}
	.mi-field-hint:empty {
		display: none;
	}

	.mi-form-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 8px;
		padding-top: 2px;
	}

	.mi-auto-row {
		gap: 4px;
		padding: 12px 0;
	}

	.mi-auto-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-width: 0;
	}

	.mi-auto-controls {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.mi-auto-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 4px;
		min-width: 0;
	}

	.mi-auto-foot-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		margin-left: auto;
	}

	.mi-auto-more {
		width: 26px;
		height: 26px;
	}

	.mi-auto-status {
		min-width: 0;
		flex: 1 1 auto;
		gap: 5px;
	}

	.mi-auto-last {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1 1 0;
	}

	.mi-run-open {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 0;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mi-run-open::after {
		content: '';
		position: absolute;
		inset: -6px -4px;
	}

	.mi-run-note {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.4;
		color: var(--ws-ink-3);
		overflow-wrap: anywhere;
	}

	.mi-auto-time {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		white-space: nowrap;
	}

	.mi-dot-sep {
		color: var(--ws-ink-muted);
	}

	.mi-run-btn {
		height: 26px;
		padding: 0 9px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
		flex: none;
	}

	.mi-wh-head {
		display: flex;
		align-items: center;
	}

	.mi-wh-name-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 0;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
		text-align: left;
		min-width: 0;
	}

	.mi-port-tag {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		flex: none;
	}

	.mi-muted-tag {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: 4px;
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	/* Snapshots */
	.mi-snap-form {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 4px 0 8px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.mi-snap-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		outline: none;
	}
	.mi-snap-input:focus {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.mi-snap-title {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.mi-snap-actions {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
	}

	.mi-overflow-wrap {
		position: relative;
	}

	.mi-overflow-menu {
		position: absolute;
		top: calc(100% + 4px);
		right: 0;
		min-width: 176px;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 8px;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 30;
	}

	.mi-overflow-sep {
		height: 1px;
		margin: 4px 6px;
		background: var(--ws-hairline);
	}

	.mi-overflow-item {
		display: flex;
		align-items: center;
		gap: 7px;
		width: 100%;
		height: 30px;
		padding: 0 10px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}
	.mi-overflow-item:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}
	.mi-overflow-item--danger {
		color: var(--hk-err);
	}

	.mi-overflow-label {
		flex: 1 1 auto;
		min-width: 0;
	}

	.mi-overflow-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		flex: none;
	}

	@media (hover: hover) and (pointer: fine) {
		.mi-icon-btn:hover,
		.mi-ssh-copy:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mi-power-inline .mi-icon-btn:hover,
		.mi-tonal-btn:hover:not(:disabled),
		.mi-subtle-btn:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
		.mi-tab:hover,
		.mi-prefs-trigger:hover,
		.mi-lend-trigger:hover {
			color: var(--ws-ink);
		}
		.mi-subview-back:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mi-kv-link:hover {
			text-decoration-color: currentColor;
		}
		.mi-filter-chip:hover,
		.mi-ghost-btn:hover:not(:disabled),
		.mi-overflow-item:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mi-footer-link:hover,
		.mi-link:hover {
			text-decoration: underline;
		}
		.mi-primary-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
		.mi-ghost-btn--danger:hover:not(:disabled),
		.mi-overflow-item--danger:hover {
			background: var(--hk-err-wash);
			color: var(--hk-err);
		}
		.mi-run-open:hover,
		.mi-wh-name-btn:hover .mi-port-tag {
			color: var(--ws-ink);
		}
	}

	@media (pointer: coarse) {
		.mi-input,
		.mi-snap-input,
		.mi-textarea {
			font-size: 16px;
		}
	}

	.mi-empty-line {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	.mi-empty-block {
		padding: 20px 0;
		display: flex;
		flex-direction: column;
		gap: 4px;
	}

	.mi-empty-title {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.mi-empty-sub {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	@media (max-width: 767.98px) {
		.mi-root {
			background: var(--ws-canvas-bg);
		}

		.mi-prefs-trigger::after,
		.mi-lend-trigger::after {
			content: '';
			position: absolute;
			inset: -10px -8px;
		}

		.mi-pane {
			gap: 0;
			padding: 12px 16px max(20px, env(safe-area-inset-bottom, 0px));
		}

		.mi-section {
			gap: 8px;
		}

		.mi-flat-row {
			padding: 9px 0;
		}

		.mi-primary-btn,
		.mi-subtle-btn,
		.mi-ghost-btn {
			position: relative;
			box-sizing: border-box;
			min-height: var(--ws-btn-md-h, 40px);
			height: var(--ws-btn-md-h, 40px);
			padding: 0 14px;
			font-size: var(--ws-text-md);
		}
		.mi-primary-btn::after,
		.mi-subtle-btn::after,
		.mi-ghost-btn::after {
			content: '';
			position: absolute;
			inset: -2px 0;
		}

		.mi-tonal-btn {
			box-sizing: border-box;
			min-height: 34px;
			height: 34px;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
		.mi-tonal-btn::after {
			content: '';
			position: absolute;
			inset: -5px 0;
		}

		.mi-power-inline .mi-icon-btn {
			position: relative;
			width: 36px;
			height: 36px;
			min-width: 36px;
			min-height: 36px;
		}
		.mi-power-inline .mi-icon-btn::after {
			content: '';
			position: absolute;
			inset: -4px;
		}

		.mi-run-btn {
			height: 34px;
			padding: 0 11px;
			font-size: var(--ws-text-sm);
		}
		.mi-run-btn::after {
			content: '';
			position: absolute;
			inset: -5px 0;
		}

		.mi-filter-chip {
			height: 34px;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
		.mi-filter-chip::after {
			content: '';
			position: absolute;
			inset: -5px 0;
		}

		.mi-icon-btn,
		.mi-err-dismiss {
			box-sizing: border-box;
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
		}

		.mi-ssh-copy {
			width: 32px;
			height: 32px;
			margin: -4px -6px -4px 0;
		}
		.mi-ssh-copy::after {
			content: '';
			position: absolute;
			inset: -6px;
		}

		.mi-auto-controls {
			margin-right: 0;
		}

		.mi-auto-more {
			width: 44px;
			height: 44px;
			margin-right: -8px;
		}

		.mi-footer-link {
			display: flex;
			align-items: center;
			width: 100%;
			min-height: 44px;
		}

		.mi-link {
			display: inline-flex;
			align-items: center;
			min-height: 44px;
		}

		.mi-input,
		.mi-snap-input {
			min-height: 44px;
			height: 44px;
			font-size: 16px;
		}

		.mi-textarea {
			font-size: 16px;
		}

		.mi-kv-switch-row {
			min-height: 44px;
		}

		.mi-overflow-item {
			min-height: 44px;
			height: 44px;
		}

		.mi-wh-name-btn {
			min-height: 44px;
		}
	}
</style>
