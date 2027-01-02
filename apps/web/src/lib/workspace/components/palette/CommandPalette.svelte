<script lang="ts">
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { onDestroy, untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { setTheme, theme } from '$lib/theme.svelte';
	import * as api from '$lib/workspace/api';
	import {
		proseMatchOf,
		restingHitLabel,
		restingSearchNote,
		searchAllThreads
	} from '$lib/workspace/crossThreadSearch';
	import { agentLogins } from '$lib/workspace/agentLogins.svelte';
	import { agentCliName, canLogIn, loginActionLabel } from '$lib/workspace/agentLogins';
	import { fileBaseName } from '$lib/workspace/fs';
	import { subscribeWorkspaceHost, workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { formatScriptHotkey, formatShortcut, restoreOverlayFocus } from '$lib/workspace/shortcuts';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import { filterPreviewablePorts, portLabel, workspaceSelfPort } from '$lib/workspace/ports';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { shortcutsDialog } from '$lib/workspace/shortcutsDialog.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { ThreadFinder } from '$lib/workspace/threadFinderRun.svelte';
	import {
		compareThreadMatches,
		matchThreadQuery,
		pickWithDoneReserve,
		type RankedThread
	} from '$lib/workspace/threadMatch';
	import type {
		Machine,
		MachineInspectorTab,
		ThreadSearchResult,
		ThreadSummary
	} from '$lib/workspace/types';
	import { goalTitle } from '$lib/workspace/goals';
	import Icons, { type IconName } from '../shell/Icons.svelte';

	type PaletteGroup =
		| 'Files'
		| 'Machines'
		| 'Threads'
		| 'Previews'
		| 'Actions'
		| 'Access'
		| 'Find'
		| 'More threads';

	interface PaletteItem {
		id: string;
		group: PaletteGroup;
		title: string;
		subtitle?: string;
		meta?: string;
		keywords?: string;
		shortcut?: string;
		tone?: 'warn' | 'ice' | 'paused' | 'stopped' | 'busy' | 'idle' | 'err' | 'none';
		icon?: IconName;
		searchOnly?: boolean;
		isMachineWake?: boolean;
		/** Set on a thread's row, which matches by its words and not letter by letter. */
		thread?: ThreadSummary;
		/** For a subagent's row, the thread that started it. */
		parentTitle?: string;
		/** Runs with the palette open, because its answer shows here. */
		staysOpen?: boolean;
		run: () => void | Promise<void>;
	}

	function formatRelative(iso: string, nowMs: number): string {
		const ts = Date.parse(iso);
		if (!Number.isFinite(ts)) return '';
		const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
		if (diffSec < 45) return 'now';
		const mins = Math.floor(diffSec / 60);
		if (mins < 60) return `${mins}m`;
		const hrs = Math.floor(mins / 60);
		if (hrs < 24) return `${hrs}h`;
		const days = Math.floor(hrs / 24);
		return `${days}d`;
	}

	const DEFAULT_GROUP_ORDER: readonly PaletteGroup[] = [
		'Actions',
		'Machines',
		'Threads'
	];

	const SEARCH_GROUP_ORDER: readonly PaletteGroup[] = [
		'Machines',
		'Threads',
		'Files',
		'Actions',
		'Previews',
		'Access',
		'Find',
		// These arrive last, so they go last: a late row moves none that is on screen.
		'More threads'
	];

	/** Groups that need no name over them, only a line between them and the rest. */
	const UNTITLED_GROUPS: readonly PaletteGroup[] = ['Find', 'More threads'];
	const FIND_ITEM_ID = 'find:description';
	const THREADS_SHOWN = 8;
	const DONE_THREADS_KEPT = 3;

	function machineRank(m: Machine, activeSlug: string): number {
		const isStopped = m.state === 'stopped' || m.state === 'destroyed';
		const isFrozen = m.state === 'running' && m.resting?.tier === 'frozen';
		const isPaused = m.state === 'running' && m.resting?.tier === 'paused';
		if (m.state === 'running' && !m.resting) return m.slug === activeSlug ? 0 : 1;
		if (m.state === 'error') return 2;
		if (!isStopped && !isPaused && !isFrozen) return 3;
		if (isPaused) return 4;
		if (isFrozen) return 5;
		return 6;
	}

	const INTERNAL_SUBAGENT_RE =
		/^\s*(?:you are (?:a |an )?(?:dedicated|staff|autonomous|ui council|specialist)|<system[_-]?message>)/i;

	function cleanThreadTitle(raw?: string): string {
		if (!raw) return 'Untitled thread';
		const cleaned = raw
			.replace(/<[^>]+>/g, ' ')
			.replace(/\*\*/g, '')
			.replace(/\s+/g, ' ')
			.trim();
		return cleaned || 'Untitled thread';
	}

	function isInternalSubagentThread(raw?: string): boolean {
		return Boolean(raw && INTERNAL_SUBAGENT_RE.test(raw));
	}

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const isMobile = $derived(mobileQuery.current);

	let query = $state<string>('');
	let fileResults = $state<string[]>([]);
	let messageHits = $state.raw<ThreadSearchResult[]>([]);
	/** The query those hits answer; under another one they stay off the list. */
	let messageHitsFor = $state<string>('');
	let messageSearchNote = $state<string>('');
	/** The row Enter runs, by its id: rows that arrive later cannot take its place. */
	let selectedItemId = $state<string | null>(null);
	const finder = new ThreadFinder();
	let noMatchAttempted = $state<boolean>(false);
	let hostTick = $state<number>(0);
	let inputEl: HTMLInputElement | undefined = $state();
	let listEl: HTMLDivElement | undefined = $state();
	let hasBottomOverflow = $state<boolean>(false);
	let previouslyFocusedEl: HTMLElement | null = null;

	onDestroy(() => finder.cancel());

	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostTick += 1;
		});
	});

	function syncListOverflow(): void {
		const el = listEl;
		if (!el) {
			hasBottomOverflow = false;
			return;
		}
		hasBottomOverflow = el.scrollHeight - el.clientHeight - el.scrollTop > 4;
	}

	function openMachineTab(tab: MachineInspectorTab): void {
		workspaceStore.machineInspectorTab = tab;
		workspaceStore.openInspector('machine');
		if (isMobile) {
			workspaceStore.mobileTab = 'project';
		}
	}

	const allItems = $derived.by<PaletteItem[]>(() => {
		const items: PaletteItem[] = [];
		const activeSlug = workspaceStore.activeMachineSlug;

		// 1. Pending approvals lead Actions. A thread that waits is already under Threads.
		const govPending = workspaceStore.allPendingApprovals;
		for (const apr of govPending) {
			const itemTitle =
				apr.kind === 'question'
					? apr.agent
						? `Answer ${apr.agent}`
						: 'Answer question'
					: apr.kind === 'secret'
						? apr.connector
							? `Enter secret ${apr.connector}`
							: 'Enter secret'
						: `Allow ${apr.connector ?? apr.command ?? apr.tool_name ?? 'action'}`;
			const itemSubtitle =
				apr.kind === 'question' || apr.kind === 'secret'
					? `${apr.machine}${apr.reason ? ` · ${apr.reason}` : ''}`
					: `${apr.machine}${apr.scope ? ` · ${apr.scope}` : ''}`;
			items.push({
				id: `approval:${apr.id}`,
				group: 'Actions',
				title: itemTitle,
				subtitle: itemSubtitle,
				keywords: `${apr.kind} grant approval question secret ${apr.agent ?? ''} ${apr.window ?? ''} ${apr.connector ?? ''} ${apr.reason}`,
				tone: 'warn',
				run: async () => {
					if (apr.thread_id) {
						await workspaceStore.selectThread(apr.machine, apr.thread_id);
					} else {
						await workspaceStore.openMachineAccess(apr.machine);
					}
				}
			});
		}

		// 2. Machines (active first; stopped machines are search-only so empty state stays scannable)
		const rankedMachines = [...workspaceStore.machines].sort(
			(a, b) => machineRank(a, activeSlug) - machineRank(b, activeSlug)
		);
		for (const m of rankedMachines) {
			const isFrozen = m.state === 'running' && m.resting?.tier === 'frozen';
			const isPaused = m.state === 'running' && m.resting?.tier === 'paused';
			const isStopped = m.state === 'stopped' || m.state === 'destroyed';
			const stateLabel = isFrozen
				? 'Frozen'
				: isPaused
					? 'Paused'
					: m.state === 'running'
						? 'Running'
						: m.state === 'stopped'
							? 'Stopped'
							: m.state;
			items.push({
				id: `machine:${m.slug}`,
				group: 'Machines',
				title: m.name,
				subtitle: `${stateLabel}${m.size ? ` · ${m.size}` : ''}${m.slug === activeSlug ? ' · current' : ''}`,
				keywords: `machine project ${m.slug} ${m.name} ${stateLabel} ${m.state} ${m.size}`,
				tone: isFrozen
					? 'ice'
					: isPaused
						? 'paused'
						: isStopped
							? 'stopped'
							: m.state === 'error'
								? 'err'
								: m.state === 'running'
									? 'none'
									: 'paused',
				icon: !isFrozen && !isPaused && !isStopped && m.state === 'running' ? 'cpu' : undefined,
				searchOnly: isStopped,
				// From a thread you have not sent, the machine changes and the thread stays with its words.
				run: () =>
					workspaceStore.selectMachine(m.slug, { preserveDraft: workspaceStore.draftNewThread })
			});

			if (m.resting || m.state === 'stopped') {
				items.push({
					id: `machine-wake:${m.slug}`,
					group: 'Actions',
					title: m.state === 'stopped' ? `Start ${m.name}` : `${machineWakeWords(m).verb} ${m.name}`,
					subtitle: m.state === 'stopped' ? 'Stopped machine' : `${stateLabel} machine`,
					keywords: `wake start thaw resume ${m.slug} ${m.name}`,
					tone: isFrozen ? 'ice' : 'none',
					icon: isFrozen ? undefined : 'play',
					searchOnly: true,
					isMachineWake: true,
					run: async () => {
						await workspaceStore.selectMachine(m.slug);
						await workspaceStore.runLifecycle(
							m.slug,
							m.state === 'stopped' ? 'start' : 'wake'
						);
					}
				});
			}
		}

		// 3. Threads (non-internal, sorted most recent first with open threads prioritized)
		// A goal's lead is listed as the goal, below, and not a second time as a thread.
		const leads = new Set(workspaceStore.goals.map((g) => `${g.machine}:${g.lead_thread_id}`));
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local lookup map inside derived
		const titleByThreadKey = new Map<string, string>();
		for (const th of workspaceStore.threads) {
			titleByThreadKey.set(`${th.machine}:${th.id}`, cleanThreadTitle(th.title));
		}
		const recentThreads = workspaceStore.threads
			.filter((th) => !isInternalSubagentThread(th.title) && !leads.has(`${th.machine}:${th.id}`))
			.sort((a, b) => {
				if (a.settled !== b.settled) return a.settled ? 1 : -1;
				const aTs = Date.parse(a.updated_at);
				const bTs = Date.parse(b.updated_at);
				if (Number.isFinite(aTs) && Number.isFinite(bTs) && aTs !== bTs) return bTs - aTs;
				return b.updated_at.localeCompare(a.updated_at);
			});

		for (const th of recentThreads) {
			const title = cleanThreadTitle(th.title);
			const m = workspaceStore.machines.find((item) => item.slug === th.machine);
			const restTag =
				m?.state === 'running' && m.resting
					? m.resting.tier === 'frozen'
						? 'Frozen'
						: 'Paused'
					: '';
			const isSub = Boolean(th.is_subagent && th.parent_thread_id);
			const parentTitle =
				isSub && th.parent_thread_id
					? titleByThreadKey.get(`${th.machine}:${th.parent_thread_id}`) || 'Parent thread'
					: '';
			const threadIcon: IconName =
				isSub
					? 'fork'
					: th.trigger_origin?.kind === 'webhook'
						? 'bolt'
						: th.trigger_origin?.kind === 'schedule'
							? 'clock'
							: 'message';
			const subParts = isSub
				? [
						`Subagent${th.subagent_role ? ` (${th.subagent_role})` : ''}`,
						parentTitle,
						restTag || th.machine
					].filter(Boolean)
				: [th.machine, restTag || (th.branch ? th.branch : '')].filter(Boolean);
			items.push({
				id: `thread:${th.machine}:${th.id}`,
				group: 'Threads',
				title,
				subtitle: subParts.join(' · '),
				meta: formatRelative(th.updated_at, workspaceStore.nowMs),
				keywords: `${title} ${th.machine} ${restTag} ${th.branch} ${th.agent} ${th.subagent_role ?? ''} ${isSub ? `subagent subthread ${parentTitle}` : ''} ${th.status_line ?? ''}`,
				tone:
					restTag === 'Frozen'
						? 'ice'
						: th.status === 'needs_you'
							? 'warn'
							: th.status === 'working' && !restTag
								? 'busy'
								: 'none',
				thread: th,
				parentTitle: isSub ? `subagent ${parentTitle}` : undefined,
				icon:
					restTag === 'Frozen' || th.status === 'needs_you' || (th.status === 'working' && !restTag)
						? undefined
						: threadIcon,
				run: () => workspaceStore.selectThread(th.machine, th.id)
			});
		}

		// 4. Previews (search-only — avoids dumping ports in default palette)
		for (const p of filterPreviewablePorts(workspaceStore.ports, workspaceSelfPort())) {
			items.push({
				id: `port:${p.port}`,
				group: 'Previews',
				title: portLabel(p),
				subtitle: activeSlug || p.process,
				keywords: `port preview localhost ${p.port} ${p.title ?? ''} ${p.framework ?? ''} ${p.process}`,
				tone: 'none',
				icon: 'globe',
				searchOnly: true,
				run: () => {
					workspaceStore.openPortPreview(p.port);
					if (isMobile) {
						workspaceStore.mobileTab = 'preview';
					}
				}
			});
		}

		// 5. Actions (concise daily + tucked power tools)
		const nextTheme = theme.resolved === 'dark' ? 'light' : 'dark';
		items.push(
			{
				id: 'act:new-thread',
				group: 'Actions',
				title: 'New thread',
				subtitle: activeSlug ? `On ${activeSlug}` : undefined,
				keywords: 'create start conversation chat task thread',
				shortcut: shortcutPrefs.formatPrimary('new-thread') || undefined,
				icon: 'square-pen',
				run: () => workspaceStore.startDraftThread()
			},
			...(workspaceStore.goalsSupported || workspaceStore.goalsSupportedOn(activeSlug)
				? [
						{
							id: 'act:new-goal',
							group: 'Actions' as const,
							title: 'New goal',
							subtitle: 'Hand an agent the work',
							keywords: 'create start goal lead manager workstream delegate plan',
							icon: 'flag' as const,
							run: () => workspaceStore.openStartGoalDialog()
						}
					]
				: []),
			...(workspaceStore.goalsSupported
				? [
						{
							id: 'act:goals',
							group: 'Actions' as const,
							title: 'All goals',
							subtitle: 'Where each goal stands',
							keywords: 'goals list overview progress steps keep usage reserve',
							icon: 'flag' as const,
							run: () => workspaceStore.openGoalList()
						}
					]
				: []),
			...workspaceStore.goals.map((goal) => ({
				id: `goal:${goal.machine}:${goal.lead_thread_id}`,
				group: 'Actions' as const,
				title: workspaceStore.goalNameOf(goal) || goalTitle(goal),
				subtitle: goal.now || 'Goal',
				keywords: `goal ${goal.name} ${workspaceStore.goalNameOf(goal)} ${goal.text.slice(0, 200)}`,
				icon: 'flag' as const,
				run: () => workspaceStore.openGoal(goal.lead_thread_id, { machine: goal.machine })
			})),
			{
				id: 'act:new-machine',
				group: 'Actions',
				title: 'New machine',
				subtitle: 'Create a persistent machine',
				keywords: 'create machine vm project new start',
				icon: 'server',
				run: () => {
					workspaceStore.newMachineModalOpen = true;
				}
			},
			{
				id: 'act:preview',
				group: 'Actions',
				title: 'Open preview',
				subtitle: 'View running apps on this machine',
				keywords: 'preview ports iframe app web',
				shortcut: shortcutPrefs.formatPrimary('preview') || undefined,
				icon: 'globe',
				run: () => workspaceStore.toggleInspector('preview')
			},
			{
				id: 'act:terminal',
				group: 'Actions',
				title: 'Toggle terminal',
				keywords: 'terminal shell console tmux bash panel',
				shortcut: shortcutPrefs.formatPrimary('terminal') || undefined,
				icon: 'terminal',
				run: () => terminalPanel.toggle()
			},
			{
				id: 'act:terminal-new',
				group: 'Actions',
				title: 'New terminal',
				keywords: 'terminal shell console tmux bash open',
				icon: 'plus',
				run: () => terminalPanel.newShell()
			},
			...(terminalPanel.scriptsSupported
				? [
						{
							id: 'act:scripts',
							group: 'Actions' as const,
							title: 'Open scripts',
							keywords: 'scripts script saved commands package.json makefile justfile dev server',
							icon: 'scripts' as const,
							run: () => terminalPanel.openScripts()
						},
						{
							id: 'act:script-add',
							group: 'Actions' as const,
							title: 'Add script',
							keywords: 'scripts script save new command',
							icon: 'plus' as const,
							searchOnly: true,
							run: () => terminalPanel.addScript()
						}
					]
				: []),
			...terminalPanel.scripts.map(
				(s): PaletteItem => ({
					id: `script:${s.id}`,
					group: 'Actions',
					title: `Run ${s.name}`,
					subtitle: s.command,
					keywords: 'scripts script run command terminal',
					shortcut: s.hotkey ? formatScriptHotkey(s.hotkey) : undefined,
					icon: 'play',
					searchOnly: true,
					run: () => terminalPanel.runScript(s)
				})
			),
			{
				id: 'act:browser',
				group: 'Actions',
				title: 'Open browser',
				subtitle: 'Shared machine browser',
				keywords: 'chromium novnc vnc browser shared desktop login',
				icon: 'compass',
				run: () => {
					if (workspaceStore.inspectorMode === 'browser') {
						workspaceStore.inspectorMode = null;
					} else {
						workspaceStore.openBrowser();
					}
				}
			},
			{
				id: 'act:machine-overview',
				group: 'Actions',
				title: 'Machine overview',
				subtitle: 'Power, resources, and machine status',
				keywords: 'machine inspector overview lifecycle power size',
				shortcut: shortcutPrefs.formatPrimary('machine') || undefined,
				icon: 'cpu',
				run: () => openMachineTab('overview')
			},
			{
				id: 'act:machine-access',
				group: 'Actions',
				title: 'Machine access',
				subtitle: 'Connectors, grants, and MCP servers',
				keywords: 'access grants connectors permissions mcp secrets',
				icon: 'shield',
				run: () => openMachineTab('access')
			},
			{
				id: 'act:snapshots',
				group: 'Actions',
				title: 'Snapshots',
				subtitle: 'Disk checkpoints and restore points',
				keywords: 'snapshots backup checkpoint disk restore',
				icon: 'layers',
				run: () => openMachineTab('snapshots')
			},
			{
				id: 'act:automations',
				group: 'Actions',
				title: 'Automations',
				subtitle: 'Webhooks and scheduled triggers',
				keywords: 'automations webhooks triggers schedules cron',
				icon: 'bolt',
				run: () => openMachineTab('automations')
			},
			{
				id: 'act:shortcuts',
				group: 'Actions',
				title: 'Keyboard shortcuts',
				keywords: 'keyboard shortcuts keys hotkeys bindings help cheat sheet',
				shortcut: shortcutPrefs.formatPrimary('shortcuts') || undefined,
				icon: 'keyboard',
				run: () => shortcutsDialog.show()
			},
			{
				id: 'act:settings',
				group: 'Actions',
				title: 'Workspace settings',
				subtitle: 'Keyboard shortcuts and the composer',
				keywords:
					'settings preferences configure customize keybindings keymap rebind import claude t3 orca steer send next queue',
				shortcut: shortcutPrefs.formatPrimary('open-settings') || undefined,
				icon: 'sliders',
				run: () => workspaceStore.openSettings()
			},
			{
				id: 'act:theme',
				group: 'Actions',
				title: 'Toggle theme',
				subtitle: `Switch to ${nextTheme === 'dark' ? 'Dark' : 'Light'}`,
				keywords: 'theme dark light color scheme appearance switch',
				icon: nextTheme === 'dark' ? 'moon' : 'sun',
				run: () => setTheme(nextTheme)
			},
			...(workspaceMode.isHosted && workspaceHost.kind !== 'desktop'
				? [
						{
							id: 'act:download-desktop',
							group: 'Actions' as const,
							title: 'Download Repose Desktop',
							subtitle: 'Native app for macOS and Linux',
							keywords: 'desktop app macos linux dmg download native',
							icon: 'download' as const,
							run: () => goto(resolve('/download'))
						}
					]
				: []),
			// Secondary actions available when searching
			{
				id: 'act:browse-files',
				group: 'Actions',
				title: 'Browse files',
				subtitle: activeSlug ? `Explore files on ${activeSlug}` : 'Explore machine files',
				keywords: 'files folder explorer viewer browse open tree directory',
				shortcut: shortcutPrefs.formatPrimary('files') || undefined,
				icon: 'folder',
				searchOnly: true,
				run: () => workspaceStore.openFile('', { pin: true })
			},
			{
				id: 'act:diff',
				group: 'Actions',
				title: 'Toggle changes (Diff)',
				subtitle: 'Inspect uncommitted diff',
				keywords: 'diff git changes source control review',
				shortcut: shortcutPrefs.formatPrimary('diff') || undefined,
				icon: 'diff',
				searchOnly: true,
				run: () => workspaceStore.toggleInspector('diff')
			},
			{
				id: 'act:sidebar',
				group: 'Actions',
				title: workspaceStore.railOpen ? 'Hide sidebar' : 'Show sidebar',
				subtitle: 'Toggle machine and thread rail',
				keywords: 'sidebar rail navigation panel toggle',
				shortcut: shortcutPrefs.formatPrimary('sidebar') || undefined,
				icon: 'sidebar',
				searchOnly: true,
				run: () => {
					workspaceStore.railOpen = !workspaceStore.railOpen;
				}
			},
			{
				id: 'act:refresh',
				group: 'Actions',
				title: 'Refresh workspace',
				subtitle: 'Reload machines, threads, and status',
				keywords: 'refresh reload sync update',
				icon: 'refresh',
				searchOnly: true,
				run: () => workspaceStore.refreshAll(true)
			},
			{
				id: 'act:snapshot-save',
				group: 'Actions',
				title: 'Save snapshot',
				subtitle: activeSlug ? `Save disk state of ${activeSlug}` : undefined,
				keywords: 'save create snapshot backup checkpoint disk',
				icon: 'layers',
				searchOnly: true,
				run: async () => {
					if (!activeSlug) return;
					openMachineTab('snapshots');
					await workspaceStore.createSnapshot(activeSlug);
				}
			}
		);

		// A login per agent on the active machine: listed while the machine
		// says the agent is logged out, found by search otherwise.
		if (activeSlug) {
			for (const entry of agentLogins.list(activeSlug)) {
				if (!canLogIn(entry)) continue;
				items.push({
					id: `act:agent-login:${entry.agent}`,
					group: 'Actions',
					title: loginActionLabel(agentCliName(entry.agent, entry.label)),
					subtitle: `On ${activeSlug}`,
					keywords: `log in login sign in auth account agent ${entry.agent} ${entry.label}`,
					icon: 'key',
					searchOnly: entry.login !== 'not_logged_in',
					run: () => agentLogins.open(activeSlug, entry.agent)
				});
			}
		}

		if (workspaceStore.activeThread && !workspaceStore.draftNewThread) {
			items.push({
				id: 'act:find',
				group: 'Actions',
				title: 'Find in thread',
				subtitle: cleanThreadTitle(workspaceStore.activeThread.title),
				keywords: 'find search filter transcript text',
				shortcut: shortcutPrefs.formatPrimary('find') || undefined,
				icon: 'search',
				searchOnly: true,
				run: () => workspaceStore.openFindInThread()
			});
		}

		items.push({
			id: 'act:search-all',
			group: 'Actions',
			title: 'Search all threads',
			keywords: 'find search messages transcript text everywhere',
			shortcut: formatShortcut('⌘⇧F'),
			icon: 'search',
			searchOnly: true,
			run: () => workspaceStore.openGlobalSearch()
		});

		if (workspaceStore.activeThread && !workspaceStore.activeThread.settled) {
			items.push({
				id: 'act:mark-done',
				group: 'Actions',
				title: 'Mark done',
				subtitle: cleanThreadTitle(workspaceStore.activeThread.title),
				keywords: 'settle archive close finish complete done thread',
				icon: 'check',
				searchOnly: true,
				run: () => workspaceStore.settleThread()
			});
		}

		// 6. Host-registered actions (empty on webHost)
		void hostTick;
		for (const action of workspaceHost.getPaletteActions({
			activeMachineSlug: activeSlug,
			activeMachine: workspaceStore.activeMachine,
			openMachineTab,
			openPortPreview: (port, opts) => {
				workspaceStore.openPortPreview(port, opts);
				if (isMobile) {
					workspaceStore.mobileTab = 'preview';
				}
			}
		})) {
			items.push({
				...action,
				icon: action.icon as IconName | undefined
			});
		}

		// 7. Access (Connectors — search-only so default palette stays concise)
		for (const c of workspaceStore.governance?.connectors ?? []) {
			const ttl =
				c.status === 'live' && !c.standing
					? workspaceStore.formatRemainingTtl(c.expires_at)
					: '';
			const isBroken = c.health === 'broken';
			const sub = isBroken
				? 'Reconnect needed'
				: c.standing
					? 'Standing grant'
					: c.status === 'live'
						? ttl
							? `Active · ${ttl} left`
							: 'Active'
						: c.status === 'pending'
							? 'Pending approval'
							: 'Available on request';
			items.push({
				id: `connector:${c.connector}`,
				group: 'Access',
				title: c.connector,
				subtitle: `${sub}${!isBroken && c.scope ? ` · ${c.scope}` : ''}`,
				keywords: `connector access grant mcp ${c.connector} ${c.kind} ${c.scope ?? ''}`,
				tone: isBroken
					? 'err'
					: c.status === 'live' || c.standing
						? 'none'
						: c.status === 'pending'
							? 'warn'
							: 'idle',
				icon: !isBroken && (c.status === 'live' || c.standing) ? 'shield' : undefined,
				searchOnly: true,
				run: () => openMachineTab('access')
			});
		}

		return items;
	});

	function fuzzyScore(needle: string, haystack: string): number {
		if (!needle) return 1;
		const q = needle.toLowerCase();
		const text = haystack.toLowerCase();
		if (text === q) return 1000;
		if (text.startsWith(q)) return 600 - text.length * 0.1;
		const idx = text.indexOf(q);
		if (idx >= 0) return 350 - idx;

		let qi = 0;
		let score = 0;
		let consecutive = 0;
		for (let i = 0; i < text.length && qi < q.length; i += 1) {
			if (text[i] === q[qi]) {
				qi += 1;
				consecutive += 1;
				score += 10 + consecutive * 4;
				if (i === 0 || text[i - 1] === ' ' || text[i - 1] === '/' || text[i - 1] === '-') {
					score += 12;
				}
			} else {
				consecutive = 0;
			}
		}
		return qi === q.length ? score : 0;
	}

	/** A thread found in its conversation, or saved from a machine that is stopped. */
	function contentHitItem(hit: ThreadSearchResult, searched: string): PaletteItem | null {
		const match = proseMatchOf(hit);
		if (!match && !hit.title_match) return null;
		const { machine, id, title, updated_at: updatedAt } = hit.thread;
		const restLabel = restingHitLabel(hit);
		return {
			id: `thread:${machine}:${id}`,
			group: 'More threads',
			title: cleanThreadTitle(title),
			subtitle: [machine, restLabel].filter(Boolean).join(' · '),
			meta: formatRelative(updatedAt, workspaceStore.nowMs),
			tone:
				restLabel === 'Frozen'
					? 'ice'
					: restLabel === 'Paused'
						? 'paused'
						: restLabel === 'Stopped'
							? 'stopped'
							: 'none',
			icon: 'message',
			run: () =>
				match
					? workspaceStore.jumpToThreadSearchMatch(machine, id, {
							query: searched,
							turnId: match.turn_id,
							stepId: match.step_id
						})
					: workspaceStore.selectThread(machine, id)
		};
	}

	/** Find by description: the offer, then the search under way, then its answer. */
	function findItems(description: string, noThreads: boolean): PaletteItem[] {
		const run = finder.run;
		if (!run) {
			if (!noThreads && description.split(/\s+/).length < 4) return [];
			return [
				{
					id: FIND_ITEM_ID,
					group: 'Find',
					title: 'Find by description',
					icon: 'search',
					staysOpen: true,
					run: () => finder.start(description)
				}
			];
		}
		if (run.looking) {
			return [
				{
					id: FIND_ITEM_ID,
					group: 'Find',
					title: 'Looking…',
					tone: 'busy',
					staysOpen: true,
					run: () => {}
				}
			];
		}
		if (run.found.length === 0) {
			return [
				{
					id: FIND_ITEM_ID,
					group: 'Find',
					title: 'Search messages',
					subtitle: 'No thread fits that description.',
					shortcut: shortcutPrefs.formatPrimary('search-all') || undefined,
					icon: 'search',
					run: () => workspaceStore.openGlobalSearch(description)
				}
			];
		}
		return run.found.map(({ thread, opening }, i) => ({
			// The first answer takes the id of the row that asked, so it is the one selected.
			id: i === 0 ? FIND_ITEM_ID : `found:${thread.machine}:${thread.id}`,
			group: 'Find' as const,
			title: cleanThreadTitle(thread.title),
			subtitle: opening || thread.machine,
			meta: formatRelative(thread.updated_at, workspaceStore.nowMs),
			icon: 'message' as const,
			run: () => workspaceStore.selectThread(thread.machine, thread.id)
		}));
	}

	const groupedResults = $derived.by(() => {
		const trimmed = query.trim();
		const isAtFileQuery = trimmed.startsWith('@');
		const fileNeedle = isAtFileQuery ? trimmed.slice(1).trim() : trimmed;
		const byGroup: Record<PaletteGroup, { item: PaletteItem; score: number }[]> = {
			Files: [],
			Machines: [],
			Threads: [],
			Previews: [],
			Actions: [],
			Access: [],
			Find: [],
			'More threads': []
		};

		if (trimmed && fileResults.length > 0 && (isAtFileQuery || trimmed.length >= 2)) {
			for (const fp of fileResults) {
				const score = fileNeedle ? fuzzyScore(fileNeedle, fp) : 100;
				if (score <= 0) continue;
				const base = fileBaseName(fp);
				const item: PaletteItem = {
					id: `file:${fp}`,
					group: 'Files',
					title: base,
					subtitle: fp !== base ? fp : undefined,
					keywords: fp,
					icon: 'file',
					run: () => workspaceStore.openFile(fp, { pin: true })
				};
				byGroup.Files.push({ item, score });
			}
		}

		const threadHits: (RankedThread & { item: PaletteItem })[] = [];
		if (!isAtFileQuery) {
			for (const item of allItems) {
				if (!trimmed) {
					if (item.searchOnly) continue;
					byGroup[item.group].push({ item, score: 1 });
					continue;
				}
				if (item.thread) {
					const hit = matchThreadQuery(item.thread, trimmed, { groupName: item.parentTitle });
					if (hit.matched) {
						threadHits.push({ item, thread: item.thread, score: hit.score });
					}
					continue;
				}
				const titleScore = fuzzyScore(trimmed, item.title) * 2;
				const subScore = item.subtitle ? fuzzyScore(trimmed, item.subtitle) : 0;
				const kwScore = item.keywords ? fuzzyScore(trimmed, item.keywords) * 0.8 : 0;
				const best = Math.max(titleScore, subScore, kwScore);
				if (best > 0) {
					byGroup[item.group].push({ item, score: best });
				}
			}
		}

		threadHits.sort(compareThreadMatches);
		const threadsPicked = pickWithDoneReserve(threadHits, THREADS_SHOWN, DONE_THREADS_KEPT);
		if (trimmed) byGroup.Threads = threadsPicked;

		if (!isAtFileQuery && trimmed.length >= 2) {
			for (const item of findItems(trimmed, threadHits.length === 0)) {
				byGroup.Find.push({ item, score: 0 });
			}
			const listed = new Set(threadsPicked.map((hit) => hit.item.id));
			for (const hit of messageHitsFor === trimmed ? messageHits : []) {
				const item = contentHitItem(hit, trimmed);
				if (item && !listed.has(item.id)) byGroup['More threads'].push({ item, score: 0 });
			}
		}

		const order = !trimmed
			? DEFAULT_GROUP_ORDER
			: isAtFileQuery
				? (['Files'] as const)
				: SEARCH_GROUP_ORDER;

		const sections: { group: PaletteGroup; label: string; items: PaletteItem[] }[] = [];
		for (const group of order) {
			const bucket = byGroup[group];
			if (bucket.length === 0) continue;
			// Threads and what follows them come in their own order.
			if (trimmed && group !== 'Threads' && !UNTITLED_GROUPS.includes(group)) {
				bucket.sort((a, b) => b.score - a.score);
			}

			let picked: PaletteItem[];
			if (!trimmed) {
				const cap =
					group === 'Machines'
							? 4
							: group === 'Threads'
								? 5
								: bucket.length;
				picked = bucket.slice(0, cap).map((entry) => entry.item);
			} else if (group === 'Actions') {
				let wakeCount = 0;
				picked = [];
				for (const entry of bucket) {
					if (entry.item.isMachineWake) {
						if (wakeCount >= 4) continue;
						wakeCount += 1;
					}
					picked.push(entry.item);
				}
			} else {
				const cap =
					group === 'Machines'
							? 6
							: group === 'Threads'
								? THREADS_SHOWN
								: group === 'Files' || group === 'More threads'
									? 6
									: 4;
				picked = bucket.slice(0, cap).map((entry) => entry.item);
			}

			if (picked.length === 0) continue;
			const label =
				!trimmed && group === 'Machines'
					? 'Active machines'
					: !trimmed && group === 'Threads'
						? 'Recent threads'
						: UNTITLED_GROUPS.includes(group)
							? ''
							: group;
			sections.push({ group, label, items: picked });
		}

		return sections;
	});

	const flatItems = $derived(groupedResults.flatMap((s) => s.items));
	const selectedItem = $derived(
		flatItems.find((item) => item.id === selectedItemId) ?? flatItems[0]
	);

	function moveSelection(step: 1 | -1): void {
		if (flatItems.length === 0) return;
		const at = flatItems.indexOf(selectedItem);
		selectedItemId = flatItems[(at + step + flatItems.length) % flatItems.length].id;
		scrollSelectedIntoView();
	}

	function close(restoreFocus = true): void {
		workspaceStore.paletteOpen = false;
		if (restoreFocus) {
			const target = previouslyFocusedEl;
			previouslyFocusedEl = null;
			requestAnimationFrame(() => {
				restoreOverlayFocus(target);
			});
		} else {
			previouslyFocusedEl = null;
		}
	}

	function executeItem(item: PaletteItem): void {
		if (item.staysOpen) {
			selectedItemId = item.id;
			void item.run();
			return;
		}
		close(false);
		void item.run();
	}

	function onKeydown(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			close(true);
			return;
		}
		if (e.key === 'ArrowDown') {
			e.preventDefault();
			moveSelection(1);
			return;
		}
		if (e.key === 'ArrowUp') {
			e.preventDefault();
			moveSelection(-1);
			return;
		}
		if (e.key === 'Enter') {
			e.preventDefault();
			if (selectedItem) {
				executeItem(selectedItem);
			} else {
				noMatchAttempted = true;
				inputEl?.focus({ preventScroll: true });
				inputEl?.select();
			}
		}
	}

	function scrollSelectedIntoView(): void {
		requestAnimationFrame(() => {
			const el = listEl?.querySelector<HTMLElement>('[data-selected="true"]');
			el?.scrollIntoView({ block: 'nearest' });
		});
	}

	$effect(() => {
		if (workspaceStore.paletteOpen) {
			if (typeof document !== 'undefined' && document.activeElement instanceof HTMLElement) {
				previouslyFocusedEl = document.activeElement;
			}
			query = '';
			fileResults = [];
			messageHits = [];
			selectedItemId = null;
			noMatchAttempted = false;
			requestAnimationFrame(() => {
				inputEl?.focus();
			});
		}
	});

	$effect(() => {
		if (!workspaceStore.paletteOpen || typeof window === 'undefined') return;
		const onCaptureEscape = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			e.preventDefault();
			e.stopImmediatePropagation();
			close(true);
		};
		window.addEventListener('keydown', onCaptureEscape, true);
		return () => {
			window.removeEventListener('keydown', onCaptureEscape, true);
		};
	});

	// Live @file search (also triggers when typing a path-like query with >= 2 chars and at least one alphanumeric).
	$effect(() => {
		if (!workspaceStore.paletteOpen) {
			fileResults = [];
			return;
		}
		const trimmed = query.trim();
		const isAt = trimmed.startsWith('@');
		const needle = isAt ? trimmed.slice(1).trim() : trimmed;
		const slug = workspaceStore.activeMachineSlug;
		const activeMachine = workspaceStore.activeMachine;
		if (!slug || activeMachine?.resting || activeMachine?.state !== 'running') {
			fileResults = [];
			return;
		}
		if (
			!isAt &&
			(needle.length < 2 ||
				(!needle.includes('/') && !needle.includes('.')) ||
				!/[a-z0-9]/i.test(needle))
		) {
			fileResults = [];
			return;
		}
		const controller = new AbortController();
		const timer = setTimeout(() => {
			void api
				.searchFiles(
					slug,
					{ worktree: workspaceStore.activeWorktreePath, q: needle || undefined },
					controller.signal
				)
				.then((res) => {
					if (!controller.signal.aborted) {
						fileResults = res.files.slice(0, 25);
					}
				})
				.catch(() => {
					if (!controller.signal.aborted) {
						fileResults = [];
					}
				});
		}, 120);
		return () => {
			clearTimeout(timer);
			controller.abort();
		};
	});

	// Live search inside message contents, so a thread is findable by what was said in it.
	$effect(() => {
		const trimmed = query.trim();
		if (!workspaceStore.paletteOpen || trimmed.length < 2 || trimmed.startsWith('@')) {
			messageHits = [];
			messageSearchNote = '';
			return;
		}
		const controller = new AbortController();
		const timer = setTimeout(() => {
			void searchAllThreads({ q: trimmed, limit: 6, snippets: false }, controller.signal)
				.then((res) => {
					if (!controller.signal.aborted) {
						messageHits = res.results;
						messageHitsFor = trimmed;
						messageSearchNote = restingSearchNote(res);
					}
				})
				.catch(() => {
					if (!controller.signal.aborted) {
						messageHits = [];
						messageSearchNote = '';
					}
				});
		}, 180);
		return () => {
			clearTimeout(timer);
			controller.abort();
		};
	});

	$effect(() => {
		void query;
		void workspaceStore.paletteOpen;
		selectedItemId = null;
		noMatchAttempted = false;
		untrack(() => finder.cancel());
	});

	// The first row is the choice until the person moves it, and stays the choice when a
	// file or a thread that arrives later goes above it.
	$effect(() => {
		if (!flatItems.some((item) => item.id === selectedItemId)) {
			selectedItemId = flatItems[0]?.id ?? null;
		}
	});

	$effect(() => {
		const open = workspaceStore.paletteOpen;
		const el = listEl;
		const _count = flatItems.length;
		void _count;
		if (!open || !el) {
			hasBottomOverflow = false;
			return;
		}
		requestAnimationFrame(syncListOverflow);
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(syncListOverflow);
		ro.observe(el);
		return () => ro.disconnect();
	});
</script>

{#if workspaceStore.paletteOpen}
	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div
		class="ws-palette-backdrop"
		onmousedown={(e) => {
			if (e.target === e.currentTarget) close();
		}}
		onkeydown={onKeydown}
	>
		<div
			class="ws-palette-modal palette-card"
			role="dialog"
			aria-modal="true"
			aria-label="Search workspace"
		>
			<div class="ws-palette-input-row">
				<svg
					viewBox="0 0 16 16"
					width="15"
					height="15"
					fill="none"
					stroke="currentColor"
					stroke-width="1.5"
					stroke-linecap="round"
					class="ws-palette-search-icon"
					aria-hidden="true"
				>
					<circle cx="7" cy="7" r="4.5" />
					<path d="M10.5 10.5 13.5 13.5" />
				</svg>
				<input
					bind:this={inputEl}
					type="text"
					class="ws-palette-input"
					bind:value={query}
					placeholder="Search machines, threads, actions, or @files…"
					aria-label="Search workspace"
					autocomplete="off"
					spellcheck="false"
				/>
				<button
					type="button"
					class="ws-kbd ws-palette-esc ws-interactive"
					onclick={() => close()}
					title="Close (Esc)"
					aria-label="Close search"
				>
					Esc
				</button>
				<button
					type="button"
					class="ws-palette-close ws-interactive"
					onclick={() => close()}
					title="Close (Esc)"
					aria-label="Close search"
				>
					<svg
						viewBox="0 0 16 16"
						width="14"
						height="14"
						fill="none"
						stroke="currentColor"
						stroke-width="1.5"
						stroke-linecap="round"
						aria-hidden="true"
					>
						<path d="M4 4l8 8M12 4l-8 8" />
					</svg>
				</button>
			</div>

			<div class="ws-palette-list-wrap" class:has-bottom-overflow={hasBottomOverflow}>
				<div
					class="ws-palette-list ws-scroll"
					class:ws-scroll-fade-b={hasBottomOverflow}
					role="listbox"
					bind:this={listEl}
					onscroll={syncListOverflow}
				>
					{#if flatItems.length === 0}
						<div class="ws-palette-empty" role="status" aria-live="polite">
							{noMatchAttempted
								? 'No matching results. Edit your search or press Esc to close.'
								: 'No matching results.'}
						</div>
					{:else}
						{#each groupedResults as section, sectionIdx (section.group)}
							<div class="ws-palette-group">
								{#if section.label}
									<div class="ws-palette-group-title">{section.label}</div>
								{:else if sectionIdx > 0}
									<div class="ws-palette-hairline"></div>
								{/if}
								{#each section.items as item (item.id)}
									{@const isSelected = item === selectedItem}
									<button
										type="button"
										role="option"
										class="ws-palette-row pal-item ws-interactive"
										class:is-selected={isSelected}
										aria-selected={isSelected}
										data-selected={isSelected ? 'true' : undefined}
										onpointermove={(e) => {
											if (e.pointerType === 'mouse' && selectedItemId !== item.id) {
												selectedItemId = item.id;
											}
										}}
										onclick={() => executeItem(item)}
									>
										<span class="ws-palette-lead" aria-hidden="true">
											{#if item.tone === 'ice'}
												<span class="ws-ice-icon"><Snowflake size={12} /></span>
											{:else if item.tone === 'warn'}
												<span class="ws-dot-warn"></span>
											{:else if item.tone === 'err'}
												<span class="ws-dot-err"></span>
											{:else if item.tone === 'paused'}
												<span class="ws-dot-paused"></span>
											{:else if item.tone === 'stopped'}
												<span class="ws-dot-stopped"></span>
											{:else if item.tone === 'busy'}
												<WorkMark />
											{:else if item.tone === 'idle'}
												<span class="ws-dot-paused"></span>
											{:else if item.icon}
												<span class="ws-palette-icon">
													<Icons name={item.icon} size={13} />
												</span>
											{/if}
										</span>

										<span class="ws-palette-text">
											<span class="ws-palette-title">{item.title}</span>
											{#if item.subtitle}
												<span class="ws-palette-sub">{item.subtitle}</span>
											{/if}
										</span>

										{#if item.meta}
											<span class="ws-palette-meta ws-tabular">{item.meta}</span>
										{/if}

										{#if item.shortcut || isSelected}
											<span class="ws-palette-trail" aria-hidden="true">
												{#if item.shortcut}
													<kbd class="ws-kbd">{item.shortcut}</kbd>
												{/if}
												{#if isSelected}
													<kbd class="ws-kbd ws-palette-enter">↵</kbd>
												{/if}
											</span>
										{/if}
									</button>
								{/each}
							</div>
						{/each}
					{/if}
				</div>
			</div>

			{#if !query.trim().startsWith('@') && query.trim().length >= 2 && messageSearchNote}
				<p class="ws-palette-note" role="status">{messageSearchNote}</p>
			{/if}

			<footer class="ws-palette-footer" aria-hidden="true">
				<span class="ws-palette-hint"><kbd class="ws-kbd">↑↓</kbd> Navigate</span>
				<span class="ws-palette-hint-sep">·</span>
				<span class="ws-palette-hint"><kbd class="ws-kbd">↵</kbd> Open</span>
				<span class="ws-palette-hint-sep">·</span>
				<span class="ws-palette-hint"><kbd class="ws-kbd">Esc</kbd> Close</span>
			</footer>
		</div>
	</div>
{/if}

<style>
	.ws-palette-backdrop {
		position: fixed;
		inset: 0;
		z-index: 120;
		display: flex;
		align-items: flex-start;
		justify-content: center;
		padding: min(10vh, 72px) 12px 24px;
		background: var(--hk-scrim);
		animation: none;
		transition: none;
	}

	.ws-palette-modal,
	.palette-card {
		display: flex;
		flex-direction: column;
		width: 100%;
		max-width: 560px;
		max-height: min(560px, 76dvh);
		background: var(--hk-surface);
		color: var(--hk-text);
		border: 0;
		border-radius: var(--ws-radius-lg);
		box-shadow: var(--hk-shadow-dialog);
		overflow: hidden;
		animation: none;
		transition: none;
	}

	.ws-palette-modal .ws-kbd {
		border-color: var(--hk-border);
		background: var(--hk-field);
		color: var(--hk-text-3);
	}

	.ws-palette-input-row {
		display: flex;
		align-items: center;
		gap: 8px;
		height: 48px;
		flex: none;
		padding: 0 12px 0 14px;
		border-bottom: 1px solid var(--hk-hairline);
	}

	.ws-palette-search-icon {
		flex: none;
		color: var(--hk-text-3);
	}

	.ws-palette-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 100%;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 14px;
		outline: none;
	}

	.ws-palette-input:focus-visible {
		outline: none;
	}

	.ws-palette-input::placeholder {
		color: var(--hk-text-4);
	}

	.ws-palette-close {
		display: none;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		flex: none;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-palette-close:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}

	.ws-palette-list-wrap {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		display: flex;
		flex-direction: column;
		overflow: hidden;
	}

	.ws-palette-list {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 6px 6px 14px;
		scroll-padding-top: 8px;
		scroll-padding-bottom: 18px;
	}

	.ws-palette-empty {
		padding: 28px 16px;
		text-align: center;
		font-size: 13px;
		color: var(--hk-text-3);
	}

	.ws-palette-group {
		margin-bottom: 4px;
	}

	.ws-palette-hairline {
		height: 1px;
		margin: 6px 10px;
		background: var(--hk-hairline);
	}

	.ws-palette-group:last-child {
		margin-bottom: 0;
	}

	.ws-palette-group-title {
		padding: 5px 10px 3px;
		font-size: 12px;
		font-weight: 600;
		color: var(--hk-text-2);
	}

	.ws-palette-row {
		display: flex;
		align-items: center;
		gap: 10px;
		width: 100%;
		min-height: 34px;
		padding: 5px 10px;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text);
		text-align: left;
		cursor: pointer;
	}

	.pal-item.is-selected,
	.ws-palette-row[data-selected='true'] {
		background: var(--hk-field-on);
	}

	.ws-palette-lead {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		flex: none;
	}

	.ws-palette-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--hk-text-3);
	}

	.ws-palette-esc {
		flex: none;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.ws-palette-esc:hover {
			border-color: var(--hk-border-strong);
			color: var(--hk-text);
		}
	}

	.ws-palette-meta {
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
		white-space: nowrap;
	}

	.ws-palette-trail {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.ws-palette-enter {
		border-color: var(--hk-border-strong);
		color: var(--hk-text-2);
	}

	.ws-palette-footer {
		display: flex;
		align-items: center;
		gap: 8px;
		height: 32px;
		box-sizing: border-box;
		flex: none;
		padding: 0 14px;
		border-top: 1px solid var(--hk-hairline);
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.ws-palette-hint {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		white-space: nowrap;
	}

	.ws-palette-hint-sep {
		color: var(--hk-text-4);
	}

	.ws-ice-icon {
		display: inline-flex;
		color: var(--hk-ice-ink);
	}

	.ws-palette-text {
		flex: 1 1 auto;
		min-width: 0;
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 10px;
	}

	.ws-palette-title {
		min-width: 0;
		max-width: 100%;
		font-size: 13px;
		font-weight: 500;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-palette-sub {
		flex: none;
		max-width: 50%;
		font-size: 12px;
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	@media (pointer: coarse) {
		.ws-palette-input {
			font-size: 16px;
		}
	}

	.ws-palette-note {
		margin: 0;
		padding: 6px 14px;
		border-top: 1px solid var(--hk-hairline);
		font-size: var(--ws-text-xs);
		line-height: 15px;
		color: var(--hk-text-3);
	}

	@media (max-width: 767.98px) {
		.ws-palette-backdrop {
			padding: 60px 12px 24px;
		}

		.ws-palette-modal {
			max-height: calc(100dvh - 120px);
		}

		.ws-palette-input-row {
			height: 52px;
			padding: 0 4px 0 12px;
		}

		.ws-palette-input {
			font-size: 16px;
		}

		.ws-palette-esc,
		.ws-palette-trail,
		.ws-palette-footer {
			display: none;
		}

		.ws-palette-close {
			display: inline-flex;
			width: 44px;
			height: 44px;
			min-width: 44px;
			min-height: 44px;
		}

		.ws-palette-list {
			padding: 6px 6px 18px;
			scroll-padding-bottom: 22px;
		}

		.ws-palette-row {
			min-height: 44px;
			padding: 8px 10px;
		}

		.ws-palette-text {
			flex-direction: column;
			align-items: flex-start;
			gap: 2px;
		}

		.ws-palette-sub {
			max-width: 100%;
		}
	}
</style>
