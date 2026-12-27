<script lang="ts">
	import '$lib/workspace/workspace.css';
	import { onMount, tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { theme } from '$lib/theme.svelte';
	import { openDiagramLightbox } from '$lib/workspace/diagrams';
	import {
		registerWorkspaceHost,
		resetWorkspaceHost,
		webHost,
		type WorkspaceHost
	} from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { AgentKind, EffortLevel, ThreadDetail, TurnBlock } from '$lib/workspace/types';
	import AgentCanvas from '$lib/workspace/components/canvas/AgentCanvas.svelte';
	import DiagramLightbox from '$lib/workspace/components/shell/DiagramLightbox.svelte';
	import Icons from '$lib/workspace/components/shell/Icons.svelte';
	import SegmentedControl from '$lib/workspace/components/shell/SegmentedControl.svelte';
	import {
		createSampleMachines,
		createSampleThread,
		createSampleThreadSummaries,
		SAMPLE_AGENTS,
		SAMPLE_ASIDE,
		SAMPLE_COMMANDS,
		SAMPLE_DIAGRAM_SOURCE,
		SAMPLE_MACHINE_SLUG
	} from './sampleData';

	const query = page.url.searchParams;
	const clean = query.get('chrome') === 'clean';
	const forcedTheme = query.get('theme');

	let shade = $state<'dark' | 'light'>(
		forcedTheme === 'light' || forcedTheme === 'dark' ? forcedTheme : 'dark'
	);
	let viewportMode = $state<'desktop' | 'phone'>(
		query.get('viewport') === 'phone' ? 'phone' : 'desktop'
	);
	let includeHeld = $state(true);
	let includeUserQueue = $state(true);
	let includeQuestionCard = $state(true);
	let includeToolApproval = $state(true);
	let showAside = $state(false);
	let frozenMachine = $state(false);
	let showUsageLimit = $state(false);
	let showLoginCard = $state(false);
	let ready = $state(false);

	let currentDetail: ThreadDetail = createSampleThread({
		includeHeld: true,
		includeUserQueue: true,
		includeToolApproval: true,
		includeQuestionCard: true,
		showUsageLimit: false,
		showLoginCard: false
	});

	async function syncScenarioToStore(): Promise<void> {
		const prevAgent = currentDetail.agent;
		const prevModel = currentDetail.model;
		const prevEffort = currentDetail.effort;
		currentDetail = {
			...createSampleThread({
				includeHeld,
				includeUserQueue,
				includeToolApproval,
				includeQuestionCard,
				showUsageLimit,
				showLoginCard
			}),
			agent: prevAgent,
			model: prevModel,
			effort: prevEffort
		};
		await workspaceStore.refreshFleet();
		await workspaceStore.refreshActiveThread();
		if (showAside && !workspaceStore.activeAside) {
			void workspaceStore.askAside(SAMPLE_ASIDE.question);
		} else if (!showAside && workspaceStore.activeAside) {
			workspaceStore.dismissAside();
		}
	}

	async function sampleMachineRequest<T>(
		_machine: string,
		path: string,
		init?: RequestInit
	): Promise<T> {
		if (path.includes('/aside')) {
			return {
				answer_md: SAMPLE_ASIDE.answerMd,
				model: SAMPLE_ASIDE.model,
				duration_ms: SAMPLE_ASIDE.durationMs
			} as T;
		}
		if (path.includes('/messages') && init?.method === 'POST') {
			const parsed = init.body
				? (JSON.parse(String(init.body)) as { prompt?: string; text?: string })
				: {};
			const text = (parsed.prompt ?? parsed.text ?? '').trim();
			if (text) {
				currentDetail = {
					...currentDetail,
					queue: [
						...currentDetail.queue,
						{
							id: `uq-${Date.now()}`,
							text,
							created_at: new Date().toISOString()
						}
					]
				};
				toast('Queued message in showcase');
			}
			return { ok: true, thread: currentDetail } as T;
		}
		if (path.includes('/threads/') && init?.method === 'PATCH') {
			const parsed = init.body
				? (JSON.parse(String(init.body)) as {
						agent?: AgentKind;
						model?: string;
						effort?: EffortLevel;
					})
				: {};
			currentDetail = {
				...currentDetail,
				agent: parsed.agent ?? currentDetail.agent,
				model: parsed.model ?? currentDetail.model,
				effort: parsed.effort ?? currentDetail.effort
			};
			return { ok: true, thread: currentDetail } as T;
		}
		return { ok: true, thread: currentDetail } as T;
	}

	const sampleHost: WorkspaceHost = {
		...webHost,
		kind: 'web',
		previewTarget: 'local',
		transport: {
			initialMode: () => 'local',
			workspaceStateSyncEnabled: () => false,
			usesCloudMachineReachability: () => true,
			api: {
				getHealth: async () => ({
					ok: true,
					mode: 'local',
					local_machine: SAMPLE_MACHINE_SLUG,
					preview_origin: ''
				}),
				getFleet: async () => ({
					machines: createSampleMachines(frozenMachine),
					needs_you_count: includeQuestionCard ? 1 : 0,
					active_count: 1,
					pending_approvals: currentDetail.pending_approvals
				}),
				refreshWorkspace: async () => ({
					ok: true,
					machines: createSampleMachines(frozenMachine),
					threads: createSampleThreadSummaries(currentDetail)
				}),
				listThreads: async () => ({
					threads: createSampleThreadSummaries(currentDetail)
				}),
				getThread: async () => ({
					thread: currentDetail
				}),
				getAgents: async () => ({
					agents: SAMPLE_AGENTS
				}),
				getCommands: async () => ({
					commands: SAMPLE_COMMANDS
				}),
				getGovernance: async () => ({
					machine: SAMPLE_MACHINE_SLUG,
					notify_when_away: true,
					notify_channels_configured: true,
					connectors: [],
					pending_approvals: currentDetail.pending_approvals,
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: []
				}),
				getPreferences: async () => ({
					notify_when_away: true,
					notify_channels_configured: true,
					wait_at_limit: true
				}),
				getBrowserTabs: async () => ({
					available: false,
					bridge_active: false,
					tabs: []
				}),
				getTerminals: async () => ({ windows: [] }),
				listThreadCheckpoints: async () => ({
					thread_id: currentDetail.id,
					worktree: '/home/dev/kanali-chat-elevation',
					is_git_repo: true,
					is_isolated_worktree: true,
					checkpoints: []
				}),
				decideApproval: async (_machine, approvalId, body) => {
					const status =
						body.decision === 'deny' || body.decision === 'cancel' ? 'denied' : 'granted';
					const found =
						currentDetail.pending_approvals.find((a) => a.id === approvalId) ??
						currentDetail.turns.find(
							(t) =>
								t.approval?.id === approvalId ||
								(Array.isArray(t.approvals) && t.approvals.some((a) => a.id === approvalId))
						)?.approval;
					const resolved = found
						? {
								...found,
								status: status as 'granted' | 'denied',
								answers: body.answers ?? found.answers
							}
						: {
								id: approvalId,
								machine: SAMPLE_MACHINE_SLUG,
								thread_id: currentDetail.id,
								kind: 'tool_exec' as const,
								reason: '',
								status: status as 'granted' | 'denied',
								created_at: new Date().toISOString()
							};
					currentDetail = {
						...currentDetail,
						turns: currentDetail.turns.map((t) => {
							const matches =
								t.approval?.id === approvalId ||
								(Array.isArray(t.approvals) && t.approvals.some((a) => a.id === approvalId));
							if (!matches) return t;
							const nextApprovals = Array.isArray(t.approvals)
								? t.approvals.map((a) => (a.id === approvalId ? resolved : a))
								: [resolved];
							const seededBlocks: TurnBlock[] = Array.isArray(t.blocks)
								? [...t.blocks]
								: [
										...t.steps.map((s) => ({ kind: 'step' as const, step_id: s.id })),
										...(t.assistant_md ? [{ kind: 'text' as const, text: t.assistant_md }] : [])
									];
							if (!seededBlocks.some((b) => b.kind === 'approval' && b.approval_id === approvalId)) {
								seededBlocks.push({ kind: 'approval', approval_id: approvalId });
							}
							const followStepId = `step-after-${approvalId}`;
							const nextSteps = t.steps.some((s) => s.id === followStepId)
								? t.steps
								: [
										...t.steps,
										{
											id: followStepId,
											kind: 'write' as const,
											label: 'Applied your answer',
											status: 'ok' as const,
											duration_ms: 210
										}
									];
							if (!seededBlocks.some((b) => b.kind === 'step' && b.step_id === followStepId)) {
								seededBlocks.push({ kind: 'step', step_id: followStepId });
								seededBlocks.push({
									kind: 'text',
									text: 'Continued with your selection below the settled answer.'
								});
							}
							return {
								...t,
								approval: t.approval?.id === approvalId ? resolved : t.approval,
								approvals: nextApprovals,
								steps: nextSteps,
								blocks: seededBlocks
							};
						}),
						pending_approvals: currentDetail.pending_approvals.filter((a) => a.id !== approvalId)
					};
					void workspaceStore.refreshActiveThread();
					toast(`Recorded "${body.decision}" in showcase`);
					return { approval: resolved };
				},
				machineRequest: sampleMachineRequest,
				connectEvents: () => ({ close() {} })
			}
		} as WorkspaceHost['transport'],
		isRemoteMachineReachable: () => true
	};

	async function openAntigravityPicker(): Promise<void> {
		const trigger = document.querySelector<HTMLButtonElement>('button.ctrl-pill--model');
		if (!trigger) return;
		if (trigger.getAttribute('aria-expanded') !== 'true') {
			trigger.click();
			await tick();
		}
		const tabs = Array.from(
			document.querySelectorAll<HTMLButtonElement>('.mp-popover .mp-agent-tab')
		);
		const agy = tabs.find((t) => t.textContent?.trim() === 'Antigravity');
		agy?.click();
	}

	function openSampleDiagram(): void {
		openDiagramLightbox(SAMPLE_DIAGRAM_SOURCE, 'mermaid');
	}

	$effect(() => {
		document.documentElement.dataset.theme = shade;
	});

	$effect(() => {
		if (!ready) return;
		void includeHeld;
		void includeUserQueue;
		void includeQuestionCard;
		void includeToolApproval;
		void showAside;
		void frozenMachine;
		void showUsageLimit;
		void showLoginCard;
		void syncScenarioToStore();
	});

	onMount(() => {
		registerWorkspaceHost(sampleHost);
		void workspaceStore.init().finally(async () => {
			await workspaceStore.selectThread(SAMPLE_MACHINE_SLUG, currentDetail.id);
			await workspaceStore.refreshAgents({ force: true });
			ready = true;
			await tick();
			// Open the held-agent messages accordion on load so the fixed header vs body step-up is visible immediately.
			const heldToggle = document.querySelector<HTMLButtonElement>(
				'.queue-stack--held button.ws-cc-head[aria-expanded="false"]'
			);
			heldToggle?.click();
			if (query.get('picker') === 'agy') {
				await openAntigravityPicker();
			}
		});

		const root = document.documentElement;
		return () => {
			workspaceStore.dismissAside();
			resetWorkspaceHost();
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});
</script>

<svelte:head><title>Chat Showcase · Design · repose</title></svelte:head>

<div class="hk ws-root cs-shell" data-ready={ready} data-theme={shade}>
	{#if !clean}
		<header class="cs-bar" aria-label="Showcase controls">
			<div class="cs-bar-left">
				<span class="cs-title">Chat showcase</span>
				<a class="cs-nav-link" href={resolve('/design/chat-components')}>
					<span>Before / After &amp; Shared UI</span>
					<Icons name="arrow-right" size={12} />
				</a>
			</div>

			<div class="cs-bar-controls">
				<button
					type="button"
					class="cs-chip ws-interactive"
					class:is-on={includeHeld}
					aria-pressed={includeHeld}
					onclick={() => (includeHeld = !includeHeld)}
				>
					Held agents
				</button>
				<button
					type="button"
					class="cs-chip ws-interactive"
					class:is-on={includeQuestionCard}
					aria-pressed={includeQuestionCard}
					onclick={() => (includeQuestionCard = !includeQuestionCard)}
				>
					Questions
				</button>
				<button
					type="button"
					class="cs-chip ws-interactive"
					class:is-on={showAside}
					aria-pressed={showAside}
					onclick={() => (showAside = !showAside)}
				>
					Aside
				</button>
				<button
					type="button"
					class="cs-chip ws-interactive"
					class:is-on={frozenMachine}
					aria-pressed={frozenMachine}
					onclick={() => (frozenMachine = !frozenMachine)}
				>
					Frozen banner
				</button>
				<button
					type="button"
					class="cs-chip ws-interactive"
					class:is-on={showUsageLimit}
					aria-pressed={showUsageLimit}
					onclick={() => (showUsageLimit = !showUsageLimit)}
				>
					Usage limit
				</button>
				<button
					type="button"
					class="cs-chip ws-interactive"
					class:is-on={showLoginCard}
					aria-pressed={showLoginCard}
					onclick={() => (showLoginCard = !showLoginCard)}
				>
					Login card
				</button>

				<span class="cs-sep" aria-hidden="true"></span>

				<button
					type="button"
					class="cs-action ws-interactive"
					onclick={() => void openAntigravityPicker()}
				>
					Antigravity picker
				</button>
				<button type="button" class="cs-action ws-interactive" onclick={openSampleDiagram}>
					Diagram lightbox
				</button>

				<span class="cs-sep" aria-hidden="true"></span>

				<SegmentedControl
					size="xs"
					ariaLabel="Viewport width"
					value={viewportMode}
					options={[
						{ value: 'desktop' as const, label: 'Desktop' },
						{ value: 'phone' as const, label: '390px' }
					]}
					onchange={(v) => (viewportMode = v)}
				/>
				<SegmentedControl
					size="xs"
					ariaLabel="Color theme"
					value={shade}
					options={[
						{ value: 'dark' as const, label: 'Dark' },
						{ value: 'light' as const, label: 'Light' }
					]}
					onchange={(v) => (shade = v)}
				/>
			</div>
		</header>
	{/if}

	<main id="main" tabindex="-1" class="cs-stage" class:is-phone={viewportMode === 'phone'}>
		<div class="cs-canvas-frame" class:is-phone={viewportMode === 'phone'}>
			{#if ready}
				<AgentCanvas />
			{/if}
		</div>
	</main>

	<DiagramLightbox />
</div>

<style>
	.cs-shell {
		position: fixed;
		inset: 0;
		z-index: 1000;
		display: flex;
		flex-direction: column;
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		overflow: hidden;
	}

	.cs-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-height: 46px;
		padding: 6px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-elevated-bg);
		flex: none;
		overflow-x: auto;
	}

	.cs-bar-left {
		display: inline-flex;
		align-items: center;
		gap: 12px;
		flex: none;
	}

	.cs-title {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.cs-nav-link {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 26px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
	.cs-nav-link:hover {
		background: var(--ws-control-hover-bg);
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}

	.cs-bar-controls {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.cs-sep {
		width: 1px;
		height: 16px;
		background: var(--ws-border-soft);
		margin: 0 2px;
		flex: none;
	}

	.cs-chip,
	.cs-action {
		display: inline-flex;
		align-items: center;
		height: 24px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}
	.cs-chip:hover,
	.cs-action:hover {
		background: var(--ws-control-hover-bg);
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}
	.cs-chip.is-on {
		background: var(--ws-control-bg);
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}
	.cs-action {
		background: var(--ws-control-bg);
		color: var(--ws-ink);
	}

	.cs-stage {
		flex: 1 1 auto;
		min-height: 0;
		display: flex;
		flex-direction: column;
		background: var(--ws-canvas-bg);
		overflow: hidden;
	}
	.cs-stage.is-phone {
		align-items: center;
		justify-content: center;
		padding: 16px;
		background: var(--ws-rail-bg);
	}

	.cs-canvas-frame {
		flex: 1 1 auto;
		min-height: 0;
		width: 100%;
		display: flex;
		flex-direction: column;
		overflow: hidden;
	}
	.cs-canvas-frame.is-phone {
		width: 390px;
		max-width: 100%;
		height: min(844px, 100%);
		flex: none;
		border: 1px solid var(--ws-border-strong);
		border-radius: 16px;
		background: var(--ws-canvas-bg);
		box-shadow: var(--ws-pop-shadow);
	}
</style>
