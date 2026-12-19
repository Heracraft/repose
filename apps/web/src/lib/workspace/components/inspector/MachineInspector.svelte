<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import { MediaQuery } from 'svelte/reactivity';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import {
		buildGrantDurationOptions,
		formatApprovalDuration,
		formatApprovalScopeInline,
		parseApprovalScopes
	} from '$lib/workspace/approvalFormat';
	import {
		countActiveThreadsForMachine,
		deleteScheduleDescription,
		deleteSnapshotDescription,
		restartMachineDescription,
		restoreSnapshotDescription,
		revokeConnectorGrantDescription,
		shutdownMachineDescription
	} from '$lib/workspace/confirmCopy';
	import { machineStateLabel } from '$lib/workspace/machineState';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		hostedDashboardUrl,
		subscribeWorkspaceHost,
		workspaceHost
	} from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type {
		AgentKind,
		ApprovalDecision,
		ConnectorGrant,
		LifecycleAction,
		PendingApproval
	} from '$lib/workspace/types';
	import ApprovalCard from '../canvas/ApprovalCard.svelte';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl from '../shell/SegmentedControl.svelte';
	import MachineChromeBridgeSection from './MachineChromeBridgeSection.svelte';
	import MachinePortsSection from './MachinePortsSection.svelte';
	import McpSetupSection from './McpSetupSection.svelte';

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

	const isFrozen = $derived(machine?.state === 'running' && machine?.resting?.tier === 'frozen');
	const isPaused = $derived(machine?.state === 'running' && machine?.resting?.tier === 'paused');
	const isResting = $derived(Boolean(machine?.resting));
	const isAwake = $derived(machine?.state === 'running' && !machine?.resting);
	const isStopped = $derived(machine?.state === 'stopped' || machine?.state === 'destroyed');
	const isLocalHost = $derived(Boolean(machine?.is_local));

	const plainStatusLabel = $derived.by(() => {
		if (!machine) return '';
		return machineStateLabel(machine, workspaceStore.wakingTierFor(machine.slug), {
			includeRunning: true
		});
	});

	const pendingApprovals = $derived.by(() => {
		const seen: Record<string, boolean> = {};
		const out: PendingApproval[] = [];
		const sources = [
			...(gov?.pending_approvals ?? []),
			...workspaceStore.allPendingApprovals.filter((a) => !slug || a.machine === slug)
		];
		for (const a of sources) {
			if (a.status !== 'pending' || seen[a.id]) continue;
			seen[a.id] = true;
			out.push(a);
		}
		return out;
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

	function approvalSourceThread(apr: PendingApproval) {
		if (!apr.thread_id) return undefined;
		return workspaceStore.threads.find(
			(t) => t.id === apr.thread_id && (!apr.machine || t.machine === apr.machine)
		);
	}

	function jumpToApprovalThread(apr: PendingApproval): void {
		const thread = approvalSourceThread(apr);
		if (!thread) return;
		void workspaceStore.selectThread(thread.machine, thread.id);
		if (isMobile) {
			workspaceStore.mobileTab = 'chat';
		}
	}

	function isPendingConnector(conn: ConnectorGrant): boolean {
		return (
			conn.health === 'ok' &&
			conn.status !== 'live' &&
			!conn.standing &&
			(conn.status === 'pending' ||
				pendingApprovals.some(
					(a) => a.kind === 'connector_grant' && a.connector === conn.connector
				))
		);
	}

	// Never duplicate a connector that is already rendered in Needs approval above.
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
				(c.health === 'ok' && c.status !== 'live' && !c.standing && !isPendingConnector(c))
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
	let busyApproval = $state<{ id: string; decision: ApprovalDecision } | null>(null);
	let approvalDurations = $state<Record<string, number>>({});
	let busyRevokeId = $state<string | null>(null);
	let busyTriggerId = $state<string | null>(null);
	let busyToggleTriggerId = $state<string | null>(null);
	let busyDeleteTriggerId = $state<string | null>(null);
	let busySnapshot = $state<string | null>(null);

	// New schedule inline hairline form state (One-Surface Rule)
	type SchedulePreset = 'every_15m' | 'hourly' | 'daily' | 'custom';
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

	function formatScheduleSpec(spec: string): string {
		const trimmed = spec.trim();
		const daily24 = trimmed.match(/^daily\s+(?:at\s+)?(\d{1,2}):(\d{2})\s+UTC$/i);
		const daily12 = trimmed.match(/^daily\s+(?:at\s+)?(\d{1,2}):(\d{2})\s*(AM|PM)\s+UTC$/i);
		let h = NaN;
		let m = NaN;
		if (daily24) {
			h = Number(daily24[1]);
			m = Number(daily24[2]);
		} else if (daily12) {
			h = Number(daily12[1]) % 12;
			if (daily12[3].toUpperCase() === 'PM') h += 12;
			m = Number(daily12[2]);
		}
		if (Number.isFinite(h) && Number.isFinite(m)) {
			const ref = new Date(Date.UTC(2026, 0, 1, h, m, 0, 0));
			try {
				const localStr = new Intl.DateTimeFormat(undefined, {
					hour: 'numeric',
					minute: '2-digit',
					timeZoneName: 'short'
				}).format(ref);
				return `Daily at ${localStr}`;
			} catch {
				return spec;
			}
		}
		return spec;
	}

	function formatWakeMs(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms >= 1000) return `Woke in ${(ms / 1000).toFixed(1)}s`;
		return `Woke in ${ms}ms`;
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

	function openPort(port: number): void {
		workspaceStore.openPortPreview(port, { userPicked: true });
		if (isMobile) {
			workspaceStore.mobileTab = 'preview';
		}
	}

	function getApprovalDuration(apr: PendingApproval): number {
		const chosen = approvalDurations[apr.id];
		if (chosen && chosen > 0) return chosen;
		if (apr.duration_s && apr.duration_s > 0) return apr.duration_s;
		return 14400;
	}

	function approvalTitle(apr: PendingApproval): string {
		if (apr.kind === 'connector_grant') {
			return apr.connector ? `Allow ${apr.connector}` : 'Access requested';
		}
		if (apr.kind === 'secret') {
			return apr.connector ? `Secret ${apr.connector}` : 'Secret requested';
		}
		if (apr.kind === 'question' || apr.kind === 'questionnaire') {
			return apr.agent ? `${apr.agent} asks` : 'Question';
		}
		return apr.command ? `Allow ${apr.command}` : 'Command approval requested';
	}

	const resolvedScheduleSpec = $derived.by(() => {
		if (schedPreset === 'every_15m') return 'every 15m';
		if (schedPreset === 'hourly') return 'hourly';
		if (schedPreset === 'daily') {
			const cleanTime = /^\d{2}:\d{2}$/.test(schedDailyTime) ? schedDailyTime : '08:00';
			return `daily ${cleanTime} UTC`;
		}
		return schedCustomSpec.trim();
	});

	function isValidCronPart(part: string, min: number, max: number): boolean {
		const [rangePart, stepStr, ...extra] = part.split('/');
		if (extra.length > 0 || !rangePart) return false;
		if (stepStr !== undefined) {
			if (!/^\d+$/.test(stepStr)) return false;
			const step = Number(stepStr);
			if (!Number.isInteger(step) || step < 1 || step > max) return false;
		}
		if (rangePart === '*') return true;
		const [startStr, endStr, ...extraRange] = rangePart.split('-');
		if (extraRange.length > 0 || !startStr || !/^\d+$/.test(startStr)) return false;
		const start = Number(startStr);
		if (start < min || start > max) return false;
		if (endStr !== undefined) {
			if (!/^\d+$/.test(endStr)) return false;
			const end = Number(endStr);
			if (end < start || end > max) return false;
		}
		return true;
	}

	function isValidCronField(field: string, min: number, max: number): boolean {
		if (!field) return false;
		return field.split(',').every((part) => isValidCronPart(part, min, max));
	}

	function isValidScheduleSpec(raw: string): boolean {
		const trimmed = raw.trim();
		if (!trimmed) return false;

		// Keywords supported by systemd OnCalendar & scheduler
		if (
			/^(?:minutely|hourly|daily|weekly|monthly|yearly|annually|quarterly|semiannually)$/i.test(
				trimmed
			)
		) {
			return true;
		}

		// Preset-style intervals: every Nm / every Nh
		const everyMatch = /^every\s+(\d+)([mh])$/i.exec(trimmed);
		if (everyMatch) {
			const n = Number(everyMatch[1]);
			const unit = everyMatch[2].toLowerCase();
			if (unit === 'm') return n >= 1 && n <= 59;
			return n >= 1 && n <= 24;
		}

		// daily HH:MM UTC
		const dailyUtcMatch = /^daily\s+(?:at\s+)?(\d{1,2}):(\d{2})\s+UTC$/i.exec(trimmed);
		if (dailyUtcMatch) {
			const h = Number(dailyUtcMatch[1]);
			const m = Number(dailyUtcMatch[2]);
			return h >= 0 && h <= 23 && m >= 0 && m <= 59;
		}

		// Standard 5-field cron: min hour dom month dow
		const fields = trimmed.split(/\s+/);
		if (fields.length === 5) {
			return (
				isValidCronField(fields[0], 0, 59) &&
				isValidCronField(fields[1], 0, 23) &&
				isValidCronField(fields[2], 1, 31) &&
				isValidCronField(fields[3], 1, 12) &&
				isValidCronField(fields[4], 0, 7)
			);
		}

		// systemd OnCalendar: *:0/15, *:00, *-*-* 08:00, Mon..Fri *-*-* 09:00:00
		const shortTimeCal = /^\*(?:\/(\d+))?:(\*|\d{1,2})(?:\/(\d+))?(?::(\*|\d{1,2})(?:\/(\d+))?)?$/.exec(
			trimmed
		);
		if (shortTimeCal) {
			const minVal = shortTimeCal[2];
			if (minVal !== '*' && Number(minVal) > 59) return false;
			if (shortTimeCal[3] && (Number(shortTimeCal[3]) < 1 || Number(shortTimeCal[3]) > 59)) {
				return false;
			}
			const secVal = shortTimeCal[4];
			if (secVal && secVal !== '*' && Number(secVal) > 59) return false;
			return true;
		}

		const fullCal =
			/^(?:(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)(?:(?:\.\.|,)(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun))*\s+)?(?:\*|\d{4})-(?:\*|\d{1,2})-(?:\*|\d{1,2})(?:\s+(\*|\d{1,2})(?:\/\d+)?:(\*|\d{1,2})(?:\/\d+)?(?::(\*|\d{1,2})(?:\/\d+)?)?)?$/i.exec(
				trimmed
			);
		if (fullCal) {
			const h = fullCal[1];
			const m = fullCal[2];
			const s = fullCal[3];
			if (h && h !== '*' && Number(h) > 23) return false;
			if (m && m !== '*' && Number(m) > 59) return false;
			if (s && s !== '*' && Number(s) > 59) return false;
			return true;
		}

		return false;
	}

	const customSpecError = $derived.by(() => {
		if (schedPreset !== 'custom') return '';
		const raw = schedCustomSpec.trim();
		if (!raw) return '';
		if (!isValidScheduleSpec(raw)) {
			return 'Use 5-field cron (0 8 * * *) or OnCalendar (*:0/15, *-*-* 08:00, hourly, daily, weekly).';
		}
		return '';
	});

	const canSubmitSchedule = $derived(
		Boolean(
			schedName.trim() &&
				resolvedScheduleSpec &&
				!customSpecError &&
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
		if (!slug || !canSubmitSchedule) return;
		schedSubmitting = true;
		actionError = null;
		try {
			await workspaceStore.createTrigger(slug, {
				name: schedName.trim(),
				kind: 'schedule',
				spec: resolvedScheduleSpec,
				agent: schedAgent,
				prompt: schedPrompt.trim(),
				enabled: true
			});
			schedName = '';
			schedPrompt = '';
			schedCustomSpec = '';
			schedPreset = 'daily';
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

	async function handleApproval(
		approvalId: string,
		decision: ApprovalDecision,
		durationS?: number,
		scope?: string
	): Promise<void> {
		if (!slug || busyApproval) return;
		busyApproval = { id: approvalId, decision };
		actionError = null;
		try {
			await workspaceStore.decideApproval(slug, approvalId, decision, durationS, scope);
			toast.success(decision === 'deny' ? 'Denied' : 'Allowed');
		} catch (err) {
			const msg = err instanceof Error ? err.message : 'Approval update failed';
			actionError = msg;
			toast.error(msg);
		} finally {
			busyApproval = null;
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
	{#if !isMobile}
		<header class="mi-header">
			{#if !machine}
				<div class="mi-head-left">
					<h2 class="mi-title">Machine</h2>
				</div>
			{:else if isSecondaryTab}
				<div class="mi-head-left mi-head-subview">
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
						{#if pendingApprovals.length > 0}
							<span class="mi-tab-badge is-warn ws-tabular">
								{pendingApprovals.length}
							</span>
						{/if}
					</button>
				</div>
			{/if}

			<div class="mi-head-right">
				{#if onToggleFullWidth}
					<button
						type="button"
						class="mi-icon-btn ws-interactive"
						class:is-active={fullWidth}
						aria-pressed={fullWidth}
						onclick={onToggleFullWidth}
						title={fullWidth ? 'Restore split view (Esc)' : 'Expand panel width'}
						aria-label={fullWidth ? 'Restore split view' : 'Expand panel width'}
					>
						<Icons name={fullWidth ? 'split' : 'panel-expand'} size={14} />
					</button>
				{/if}

				{#if onClose}
					<button
						type="button"
						class="mi-icon-btn ws-interactive"
						onclick={onClose}
						title="Close panel (Esc)"
						aria-label="Close panel"
					>
						<Icons name="x" size={14} />
					</button>
				{/if}
			</div>
		</header>
	{/if}

	{#if !machine}
		<div class="mi-empty">No machine selected.</div>
	{:else}
		{#snippet overviewContent()}
			{@const totalMemGb = nominalMemoryGb(machine)}
			{@const showPowerMenuActions = !isLocalHost && (isAwake || isResting || machine.state === 'error')}
			{@const powerBusy = busyLifecycle !== null || workspaceStore.restartingMachine}
			<section class="mi-overview-stack" aria-label="Machine summary">
				<div class="mi-state-summary">
					<div class="mi-state-lead">
						{#if isFrozen || isPaused || isStopped || machine.state === 'error' || !isAwake}
							<span class="mi-status-glyph" class:is-frozen={isFrozen} aria-hidden="true">
								{#if isFrozen}
									<Snowflake size={12} />
								{:else if isPaused}
									<span class="ws-dot-paused"></span>
								{:else if isStopped}
									<span class="ws-dot-stopped"></span>
								{:else if machine.state === 'error'}
									<span class="ws-dot-err"></span>
								{:else}
									<span class="ws-arc-spinner"></span>
								{/if}
							</span>
						{/if}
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
								{busyLifecycle === 'wake' ? 'Waking…' : 'Wake'}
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
										{#if isAwake || isResting}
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
						<span class="mi-kv-v ws-tabular">
							<span class="ws-mono">{machine.size}</span>
							<span class="mi-kv-unit"> · {totalMemGb} GB</span>
						</span>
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
						<div class="mi-kv-row">
							<span class="mi-kv-k">Repository</span>
							<button
								type="button"
								class="mi-kv-v mi-kv-link ws-mono ws-interactive"
								title={`Browse ${machine.default_repo}`}
								onclick={() => {
									const target =
										machine.default_repo.startsWith('/') ||
										machine.default_repo.startsWith('~')
											? machine.default_repo
											: '';
									workspaceStore.openFile(target, { pin: true });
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

			<MachinePortsSection
				{listeningPorts}
				tunnels={overviewExt?.tunnels}
				{isAwake}
				{selfPort}
				busyAutoForward={busyHostAutoForward}
				{busyRemoveReversePort}
				onOpenPort={openPort}
				onToggleAutoForward={overviewExt?.setAutoForward ? toggleHostAutoForward : undefined}
				onRemoveReverse={overviewExt?.removeReverse ? handleRemoveReverse : undefined}
			/>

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
								<span class="mi-kv-k mi-kv-k--ink">Notify when away</span>
								<span class="mi-kv-hint">Ping when finished or waiting</span>
								{#if workspaceStore.notifyChannelsConfigured === false}
									<!-- eslint-disable svelte/no-navigation-without-resolve -- notifications settings page outside workspace -->
									<a
										class="mi-link mi-notify-link"
										href="/settings/notifications"
										target="_blank"
										rel="noopener noreferrer"
									>
										Set up channels ↗
									</a>
									<!-- eslint-enable svelte/no-navigation-without-resolve -->
								{/if}
							</span>
							<button
								type="button"
								role="switch"
								class="mi-switch-btn ws-interactive"
								aria-checked={workspaceStore.notifyWhenAway}
								aria-label="Notify when away"
								disabled={busyNotify}
								onclick={() => void toggleNotifyWhenAway()}
							>
								<span class="mi-switch" class:is-on={workspaceStore.notifyWhenAway} aria-hidden="true">
									<span class="mi-switch-thumb"></span>
								</span>
							</button>
						</div>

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

						{#if overviewExt?.addReverse}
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
						{/if}
					</div>
				{/if}
			</section>
		{/snippet}

		{#snippet accessContent()}
			{#if pendingApprovals.length > 0}
				<section class="mi-section">
					<div class="mi-sec-head">
						<h3 class="mi-sec-title">Needs approval</h3>
						<span class="mi-sec-meta ws-tabular">
							{pendingApprovals.length}
						</span>
					</div>

					<div class="mi-apr-list">
						{#each pendingApprovals as apr (apr.id)}
							{#if apr.kind === 'question' || apr.kind === 'secret' || apr.kind === 'questionnaire'}
								<ApprovalCard approval={apr} showShortcuts={false} />
							{:else}
							{@const selectedDur = getApprovalDuration(apr)}
							{@const scopes = parseApprovalScopes(apr.scope, apr.kind)}
							{@const inlineSingleScope = scopes.length === 1 && scopes[0].length <= 20}
							{@const durationOptions =
								apr.kind === 'connector_grant' ? buildGrantDurationOptions(apr.duration_s) : []}
							{@const sourceThread = approvalSourceThread(apr)}
							{@const isActiveCanvasThread = Boolean(
								!isMobile &&
									sourceThread &&
									!workspaceStore.draftNewThread &&
									workspaceStore.activeThreadId === sourceThread.id
							)}
							<div class="mi-apr-row">
								<div class="mi-apr-top">
									<span class="mi-apr-badge">
										<Icons name={apr.kind === 'tool_exec' ? 'terminal' : 'key'} size={14} />
										<span class="mi-apr-name">{approvalTitle(apr)}</span>
									</span>
									{#if inlineSingleScope}
										<span class="mi-scope-chip ws-mono">{scopes[0]}</span>
									{/if}
								</div>
								{#if scopes.length > 0 && !inlineSingleScope}
									<div class="mi-scope-list">
										{#each scopes as scopeItem (scopeItem)}
											<span class="mi-scope-chip ws-mono">{scopeItem}</span>
										{/each}
									</div>
								{/if}
								{#if sourceThread}
									{#if isActiveCanvasThread}
										<p class="mi-apr-thread" title={sourceThread.title}>
											Open in thread · {sourceThread.title}
										</p>
									{:else}
										<button
											type="button"
											class="mi-apr-thread-btn ws-interactive"
											title={`Open thread: ${sourceThread.title}`}
											onclick={() => jumpToApprovalThread(apr)}
										>
											From: {sourceThread.title}
										</button>
									{/if}
								{/if}
								{#if apr.scope_description}
									<p class="mi-apr-desc">{apr.scope_description}</p>
								{/if}
								{#if apr.reason}
									<p class="mi-apr-reason">{apr.reason}</p>
								{/if}
								<div class="mi-apr-actions">
									{#if apr.kind === 'connector_grant' && !apr.fixed_duration}
										<div class="mi-dur-seg" role="group" aria-label="Access duration">
											{#each durationOptions as d (d.seconds)}
												<button
													type="button"
													class="mi-dur-btn ws-interactive"
													class:is-selected={selectedDur === d.seconds}
													aria-pressed={selectedDur === d.seconds}
													disabled={busyApproval?.id === apr.id}
													onclick={() => {
														approvalDurations = {
															...approvalDurations,
															[apr.id]: d.seconds
														};
													}}
												>
													{d.label}
												</button>
											{/each}
										</div>
									{/if}
									<div class="mi-apr-btns" class:is-tool-exec={apr.kind === 'tool_exec'}>
										<button
											type="button"
											class="mi-ghost-btn ws-interactive"
											disabled={busyApproval?.id === apr.id}
											aria-busy={busyApproval?.id === apr.id && busyApproval.decision === 'deny'}
											onclick={() => void handleApproval(apr.id, 'deny')}
										>
											{busyApproval?.id === apr.id && busyApproval.decision === 'deny'
												? 'Denying…'
												: 'Deny'}
										</button>
										{#if apr.kind === 'tool_exec'}
											<button
												type="button"
												class="mi-primary-btn ws-interactive"
												disabled={busyApproval?.id === apr.id}
												aria-busy={busyApproval?.id === apr.id &&
													busyApproval.decision === 'allow_once'}
												onclick={() =>
													void handleApproval(apr.id, 'allow_once', undefined, apr.scope)}
											>
												{busyApproval?.id === apr.id && busyApproval.decision === 'allow_once'
													? 'Allowing…'
													: 'Allow once'}
											</button>
											<button
												type="button"
												class="mi-subtle-btn mi-apr-session ws-interactive"
												disabled={busyApproval?.id === apr.id}
												aria-busy={busyApproval?.id === apr.id &&
													busyApproval.decision === 'allow_session'}
												onclick={() =>
													void handleApproval(apr.id, 'allow_session', undefined, apr.scope)}
											>
												{busyApproval?.id === apr.id && busyApproval.decision === 'allow_session'
													? 'Allowing…'
													: 'Allow session'}
											</button>
										{:else}
											<button
												type="button"
												class="mi-primary-btn ws-interactive"
												disabled={busyApproval?.id === apr.id}
												aria-busy={busyApproval?.id === apr.id && busyApproval.decision === 'grant'}
												onclick={() =>
													void handleApproval(
														apr.id,
														'grant',
														apr.kind === 'connector_grant' ? selectedDur : undefined,
														apr.scope
													)}
											>
												{#if busyApproval?.id === apr.id && busyApproval.decision === 'grant'}
													Allowing…
												{:else if apr.kind === 'connector_grant'}
													Allow {formatApprovalDuration(selectedDur)}
												{:else}
													Approve
												{/if}
											</button>
										{/if}
									</div>
								</div>
							</div>
							{/if}
						{/each}
					</div>
				</section>
			{/if}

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

								<div class="mi-flat-row">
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
								placeholder="Morning triage"
							/>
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
									<label class="mi-time-label" for="mi-sched-time">Time (UTC)</label>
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
									placeholder="0 8 * * * or *-*-* 08:00"
									aria-label="Custom schedule expression"
								/>
								{#if customSpecError}
									<span class="mi-field-err">{customSpecError}</span>
								{/if}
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
							<div class="mi-flat-row mi-auto-row">
								<div class="mi-auto-head">
									<span class="mi-row-name" class:is-paused={!enabled}>
										{trig.name}
									</span>
									<div class="mi-auto-controls">
										<button
											type="button"
											role="switch"
											class="mi-switch-btn ws-interactive"
											aria-checked={enabled}
											aria-label={enabled
												? `Pause ${trig.name}`
												: `Enable ${trig.name}`}
											disabled={busyToggleTriggerId === trig.id}
											onclick={() => void toggleTriggerEnabled(trig)}
										>
											<span class="mi-switch" class:is-on={enabled} aria-hidden="true">
												<span class="mi-switch-thumb"></span>
											</span>
										</button>
									</div>
								</div>

								<span class="mi-row-sub">
									{formatScheduleSpec(trig.spec)}
								</span>

								<div class="mi-auto-foot">
									{#if trig.last_run}
										<div class="mi-row-sub mi-auto-status">
											<span
												class="hk-dot"
												class:hk-dot--on={trig.last_run.status === 'ok'}
												class:hk-dot--busy={trig.last_run.status === 'running'}
												class:hk-dot--err={trig.last_run.status === 'error'}
												aria-hidden="true"
											></span>
											<span class:mi-tone-err={trig.last_run.status === 'error'}>
												{trig.last_run.status === 'ok'
													? 'Succeeded'
													: trig.last_run.status === 'running'
														? 'Running'
														: 'Failed'}
											</span>
											<span class="mi-auto-time ws-tabular">
												<span class="mi-dot-sep" aria-hidden="true">·</span>
												<span>
													{formatRelative(trig.last_run.started_at)}{#if formatLocalTime(trig.last_run.started_at)}{` (${formatLocalTime(trig.last_run.started_at)})`}{/if}
												</span>
											</span>
											{#if trig.last_run.wake_ms}
												<span class="mi-muted-tag">
													{formatWakeMs(trig.last_run.wake_ms)}
												</span>
											{/if}
										</div>
									{:else}
										<span class="mi-row-sub">Not run yet</span>
									{/if}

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
							<div class="mi-flat-row mi-auto-row">
								<div class="mi-auto-head">
									<span class="mi-row-name" class:is-paused={!enabled}>
										{trig.name}
									</span>
									<div class="mi-auto-controls">
										<button
											type="button"
											role="switch"
											class="mi-switch-btn ws-interactive"
											aria-checked={enabled}
											aria-label={enabled
												? `Pause ${trig.name}`
												: `Enable ${trig.name}`}
											disabled={busyToggleTriggerId === trig.id}
											onclick={() => void toggleTriggerEnabled(trig)}
										>
											<span class="mi-switch" class:is-on={enabled} aria-hidden="true">
												<span class="mi-switch-thumb"></span>
											</span>
										</button>
									</div>
								</div>

								<span class="mi-row-sub ws-mono">
									{trig.spec}
								</span>

								<div class="mi-auto-foot">
									{#if trig.last_run}
										<div class="mi-row-sub mi-auto-status">
											<span
												class="hk-dot"
												class:hk-dot--on={trig.last_run.status === 'ok'}
												class:hk-dot--busy={trig.last_run.status === 'running'}
												class:hk-dot--err={trig.last_run.status === 'error'}
												aria-hidden="true"
											></span>
											<span class:mi-tone-err={trig.last_run.status === 'error'}>
												{trig.last_run.status === 'ok'
													? 'Succeeded'
													: trig.last_run.status === 'running'
														? 'Running'
														: 'Failed'}
											</span>
											<span class="mi-auto-time ws-tabular">
												<span class="mi-dot-sep" aria-hidden="true">·</span>
												<span>
													{formatRelative(trig.last_run.started_at)}{#if formatLocalTime(trig.last_run.started_at)}{` (${formatLocalTime(trig.last_run.started_at)})`}{/if}
												</span>
											</span>
											{#if trig.last_run.wake_ms}
												<span class="mi-muted-tag">
													{formatWakeMs(trig.last_run.wake_ms)}
												</span>
											{/if}
										</div>
									{:else}
										<span class="mi-row-sub">Not run yet</span>
									{/if}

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
												<span class="mi-muted-tag">Wakes machine</span>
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
							<div class="mi-flat-row">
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

	/* Single 48px header rail matching LeftRail and TopHeader — inline tabs with zero nested header */
	.mi-header {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		min-height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		flex: none;
		padding: 0 12px 0 16px;
		background: var(--ws-rail-bg);
		border-bottom: 1px solid var(--ws-border-strong);
	}

	.mi-head-left {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.mi-head-subview {
		gap: 6px;
		margin-left: -6px;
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

	.mi-status-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-2);
		flex: none;
	}
	.mi-status-glyph.is-frozen {
		color: var(--hk-ice-ink);
	}

	.mi-title {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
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

	.mi-head-right {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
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
	.mi-icon-btn.is-active {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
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

	.mi-tab-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 16px;
		height: 16px;
		padding: 0 5px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}
	.mi-tab-badge.is-warn {
		background: var(--ws-warn-bg);
		border: 1px solid var(--ws-warn-border);
		color: var(--hk-warn);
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

	.mi-switch-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0;
		border: 0;
		background: transparent;
		cursor: pointer;
		flex: none;
	}

	.mi-switch {
		position: relative;
		display: inline-flex;
		align-items: center;
		width: 30px;
		height: 18px;
		padding: 2px;
		box-sizing: border-box;
		border: 0;
		border-radius: 9999px;
		background: var(--ws-switch-off-bg);
		box-shadow: inset 0 0 0 1px var(--ws-switch-off-border);
		flex: none;
		transition:
			background-color 140ms var(--ws-ease),
			box-shadow 140ms var(--ws-ease);
	}
	.mi-switch.is-on {
		background: var(--ws-switch-on-bg);
		box-shadow: none;
	}

	.mi-switch-thumb {
		width: 14px;
		height: 14px;
		border-radius: 9999px;
		background: var(--ws-switch-thumb-off);
		box-shadow: var(--ws-switch-thumb-shadow);
		transform: translateX(0);
		transition:
			transform 140ms var(--ws-ease),
			background-color 140ms var(--ws-ease);
	}
	.mi-switch.is-on .mi-switch-thumb {
		background: var(--ws-switch-thumb-on);
		transform: translateX(12px);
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

	/* Pending Approval Card — Unified 100% with Inline ApprovalCard */
	.mi-apr-list {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.mi-apr-row {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 12px 14px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
		min-width: 0;
	}

	.mi-apr-thread,
	.mi-apr-thread-btn {
		margin: 0;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 16px;
		color: var(--ws-ink-3);
		text-align: left;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		max-width: 100%;
	}
	.mi-apr-thread-btn {
		align-self: flex-start;
		cursor: pointer;
	}

	.mi-apr-top {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 6px 8px;
		min-width: 0;
	}

	.mi-apr-badge {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		color: var(--ws-ink-2);
		min-width: 0;
	}

	.mi-apr-name {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.mi-scope-list {
		display: flex;
		flex-wrap: wrap;
		gap: 5px;
		min-width: 0;
		max-width: 100%;
	}

	.mi-scope-chip {
		display: inline-flex;
		align-items: center;
		min-height: 22px;
		max-width: 100%;
		padding: 3px 7px;
		border: 1px solid var(--ws-approval-chip-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-chip-bg);
		color: var(--ws-approval-chip-ink);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1.35;
		overflow-wrap: anywhere;
		word-break: break-word;
		box-sizing: border-box;
	}

	.mi-apr-desc {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}

	.mi-apr-reason {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 400;
		line-height: 1.45;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}

	.mi-apr-actions {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 4px;
		min-width: 0;
	}

	.mi-apr-btns {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 6px;
		margin-left: auto;
		min-width: 0;
		max-width: 100%;
	}
	.mi-apr-btns .mi-primary-btn {
		border: 1px solid var(--ws-approval-primary-border);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
	}
	.mi-apr-btns .mi-ghost-btn,
	.mi-apr-btns .mi-subtle-btn {
		border: 1px solid var(--ws-approval-secondary-border);
		background: var(--ws-approval-secondary-bg);
		color: var(--ws-approval-secondary-ink);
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

	.mi-dur-seg {
		display: inline-flex;
		align-items: center;
		padding: 2px;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-seg-bg);
		box-shadow: inset 0 0 0 1px var(--ws-approval-seg-border);
	}

	.mi-dur-btn {
		height: 24px;
		padding: 0 7px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}
	.mi-dur-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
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
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		outline: none;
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
		background: var(--ws-canvas-bg);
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
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mi-tab:hover,
		.mi-dur-btn:hover:not(:disabled),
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
		.mi-apr-thread-btn:hover {
			color: var(--ws-ink);
			text-decoration: underline;
		}
		.mi-apr-btns .mi-primary-btn:hover:not(:disabled) {
			background: var(--ws-approval-primary-bg-hover);
			opacity: 1;
		}
		.mi-apr-btns .mi-ghost-btn:hover:not(:disabled),
		.mi-apr-btns .mi-subtle-btn:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
			background: var(--ws-approval-secondary-bg-hover);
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

		.mi-header {
			display: none;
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

		.mi-switch-btn {
			box-sizing: border-box;
			justify-content: flex-end;
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
		}

		.mi-switch {
			width: 34px;
			height: 20px;
			padding: 2px;
		}

		.mi-switch-thumb {
			width: 16px;
			height: 16px;
		}

		.mi-switch.is-on .mi-switch-thumb {
			transform: translateX(14px);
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

		.mi-apr-actions {
			flex-direction: column;
			align-items: stretch;
			gap: 10px;
		}

		.mi-dur-seg {
			display: grid;
			grid-auto-flow: column;
			grid-auto-columns: minmax(0, 1fr);
			width: 100%;
		}

		.mi-dur-btn {
			position: relative;
			height: 28px;
			font-size: var(--ws-text-sm);
		}
		.mi-dur-btn::after {
			content: '';
			position: absolute;
			inset: -8px 0;
		}

		.mi-apr-btns {
			display: flex;
			flex-wrap: wrap;
			justify-content: flex-end;
			width: 100%;
			margin-left: 0;
			gap: 8px;
		}
		.mi-apr-btns .mi-primary-btn,
		.mi-apr-btns .mi-subtle-btn,
		.mi-apr-btns .mi-ghost-btn {
			min-height: 32px;
			height: 32px;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
		.mi-apr-btns .mi-primary-btn::after,
		.mi-apr-btns .mi-subtle-btn::after,
		.mi-apr-btns .mi-ghost-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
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
