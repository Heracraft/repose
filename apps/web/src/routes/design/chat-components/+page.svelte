<script lang="ts">
	import '$lib/workspace/workspace.css';
	import { onMount, tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { theme } from '$lib/theme.svelte';
	import { openDiagramLightbox } from '$lib/workspace/diagrams';
	import type { Machine } from '$lib/workspace/types';
	import AttachmentLightbox from '$lib/workspace/components/canvas/AttachmentLightbox.svelte';
	import CollapsibleCard from '$lib/workspace/components/canvas/CollapsibleCard.svelte';
	import MarkdownContent from '$lib/workspace/components/canvas/MarkdownContent.svelte';
	import UsageLimitCard from '$lib/workspace/components/canvas/UsageLimitCard.svelte';
	import TurnLoginCard from '$lib/workspace/components/logins/TurnLoginCard.svelte';
	import InspectorHead from '$lib/workspace/components/inspector/InspectorHead.svelte';
	import MachineRestingState from '$lib/workspace/components/inspector/MachineRestingState.svelte';
	import AgentBrandIcon from '$lib/workspace/components/shell/AgentBrandIcon.svelte';
	import BottomSheet from '$lib/workspace/components/shell/BottomSheet.svelte';
	import DiagramLightbox from '$lib/workspace/components/shell/DiagramLightbox.svelte';
	import Icons from '$lib/workspace/components/shell/Icons.svelte';
	import MachineStatusGlyph from '$lib/workspace/components/shell/MachineStatusGlyph.svelte';
	import SegmentedControl from '$lib/workspace/components/shell/SegmentedControl.svelte';
	import ToggleSwitch from '$lib/workspace/components/shell/ToggleSwitch.svelte';
	import {
		SAMPLE_ATTACHMENTS,
		SAMPLE_DIAGRAM_SOURCE,
		SAMPLE_HELD_QUEUE,
		SAMPLE_IMAGE_DATA_URL
	} from '../chat-showcase/sampleData';

	const query = page.url.searchParams;
	const clean = query.get('chrome') === 'clean';
	const forcedTheme = query.get('theme');

	let shade = $state<'dark' | 'light'>(
		forcedTheme === 'light' || forcedTheme === 'dark' ? forcedTheme : 'dark'
	);

	// Interactive Before vs After accordion state
	let beforeHeldOpen = $state(true);
	let afterHeldOpen = $state(true);

	// Interactive Antigravity picker hover-stability widget state
	const AGY_ROWS = [
		{ id: 'gemini-4-neon', label: 'Gemini 4 Neon', provider: 'google', hasEffort: true },
		{ id: 'orchestrator', label: 'Orchestrator', provider: 'google', hasEffort: false },
		{ id: 'claude-thinking', label: 'Claude Opus 4.6 Thinking', provider: 'anthropic', hasEffort: true },
		{ id: 'gpt-oss', label: 'GPT-OSS 120B', provider: 'openai', hasEffort: false }
	] as const;

	let beforeHoverIdx = $state(0);
	let afterHoverIdx = $state(0);
	let beforeEffort = $state<'low' | 'high'>('high');
	let afterEffort = $state<'low' | 'high'>('high');
	let beforeFirstRowEl = $state<HTMLButtonElement | null>(null);
	let afterFirstRowEl = $state<HTMLButtonElement | null>(null);
	let beforeBaselineY: number | null = null;
	let afterBaselineY: number | null = null;
	let beforeShiftPx = $state(0);
	let afterShiftPx = $state(0);

	const beforeShowsFooter = $derived(AGY_ROWS[beforeHoverIdx]?.hasEffort ?? false);

	async function onBeforeRowHover(idx: number): Promise<void> {
		if (beforeFirstRowEl && beforeBaselineY === null) {
			beforeBaselineY = beforeFirstRowEl.getBoundingClientRect().top;
		}
		beforeHoverIdx = idx;
		await tick();
		if (beforeFirstRowEl && beforeBaselineY !== null) {
			beforeShiftPx = Math.round(
				Math.abs(beforeFirstRowEl.getBoundingClientRect().top - beforeBaselineY)
			);
		}
	}

	async function onAfterRowHover(idx: number): Promise<void> {
		if (afterFirstRowEl && afterBaselineY === null) {
			afterBaselineY = afterFirstRowEl.getBoundingClientRect().top;
		}
		afterHoverIdx = idx;
		await tick();
		if (afterFirstRowEl && afterBaselineY !== null) {
			afterShiftPx = Math.round(
				Math.abs(afterFirstRowEl.getBoundingClientRect().top - afterBaselineY)
			);
		}
	}

	// Shared component catalog state
	let demoCardOpen = $state(true);
	let demoSegXs = $state<'low' | 'medium' | 'high'>('high');
	let demoSegSm = $state<'fill' | 'desktop' | 'mobile'>('fill');
	let demoSegMd = $state<'overview' | 'access' | 'automations'>('overview');
	let demoSwitchA = $state(true);
	let demoSwitchB = $state(false);
	let demoHeadFullWidth = $state(false);
	let demoRestMode = $state<'frozen' | 'paused' | 'stopped'>('frozen');
	let demoSheetOpen = $state(false);
	let demoImageLightboxOpen = $state(false);

	const SAMPLE_GLYPH_MACHINES: { label: string; machine: Pick<Machine, 'state' | 'resting'> }[] = [
		{ label: 'Running (quiet)', machine: { state: 'running' } },
		{ label: 'Frozen', machine: { state: 'running', resting: { since: '', tier: 'frozen' } } },
		{ label: 'Paused', machine: { state: 'running', resting: { since: '', tier: 'paused' } } },
		{ label: 'Stopped', machine: { state: 'stopped' } },
		{ label: 'Error', machine: { state: 'error' } },
		{ label: 'Starting', machine: { state: 'starting' } }
	];

	const restingMachineSample = $derived<Machine>({
		slug: 'kanali',
		name: 'kanali',
		state: demoRestMode === 'stopped' ? 'stopped' : 'running',
		resting:
			demoRestMode === 'stopped'
				? undefined
				: { since: new Date().toISOString(), tier: demoRestMode },
		size: 'large',
		is_local: false,
		memory_mb: 16384,
		memory_used_mb: 0,
		disk_gb: 80,
		disk_used_gb: 24,
		keep_awake: false,
		default_repo: 'Heracraft/repose-internal',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 1
	});

	const SAMPLE_MD_BLOCK = `| Token | Dark value | Role |
| --- | --- | --- |
| \`--ws-card-head-bg\` | \`rgba(255, 255, 255, 0.045)\` | Accordion, code, output, and table headers |
| \`--ws-control-bg\` | \`rgba(255, 255, 255, 0.06)\` | Inputs, copy buttons, chips inside cards |

\`\`\`ts
export const elevationStep = 'always-up-in-dark';
\`\`\`

<details open>
<summary>Details accordion inside Markdown</summary>

Header sits lighter than its body at every nesting depth.

</details>`;

	$effect(() => {
		document.documentElement.dataset.theme = shade;
	});

	onMount(() => {
		const root = document.documentElement;
		return () => {
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});
</script>

<svelte:head><title>Before / After &amp; Shared Components · Design · repose</title></svelte:head>

<div class="hk ws-root cg-shell" data-theme={shade}>
	{#if !clean}
		<header class="cg-bar">
			<div class="cg-bar-left">
				<span class="cg-title">Dark elevation &amp; shared components</span>
				<a class="cg-nav-link" href={resolve('/design/chat-showcase')}>
					<Icons name="arrow-left" size={12} />
					<span>Live Chat Showcase</span>
				</a>
			</div>
			<div class="cg-bar-right">
				<a class="cg-jump" href="#before-after">Before / After</a>
				<a class="cg-jump" href="#picker-fix">Antigravity picker</a>
				<a class="cg-jump" href="#shared-ui">Shared components</a>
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

	<main id="main" tabindex="-1" class="cg-body ws-scroll">
		<div class="cg-wrap">
			<!-- SECTION 1: BEFORE vs AFTER -->
			<section id="before-after" class="cg-section">
				<div class="cg-sec-head">
					<h1 class="cg-h1">Before vs After · Dark-mode elevation</h1>
					<p class="cg-sub">
						In dark mode, surfaces closer to the reader step lighter. Every card header, accordion bar,
						code block bar, table header, input, and button inside a card now steps up instead of
						sinking to rail or canvas tones.
					</p>
				</div>

				<!-- 1. Held agent messages accordion (exact owner screenshot) -->
				<article class="cg-pair-card">
					<div class="cg-pair-title">
						<h2>1. Held agent messages accordion</h2>
						<span class="cg-pair-note">Exact component from your screenshot · AgentCanvas.svelte → CollapsibleCard</span>
					</div>
					<div class="cg-pair-grid">
						<div class="cg-col" data-section="before">
							<span class="cg-col-tag">Before · header #08080b darker than body #131318</span>
							<div class="cg-canvas-well demo-before">
								<div class="legacy-queue-stack">
									<button
										type="button"
										class="legacy-queue-head"
										aria-expanded={beforeHeldOpen}
										onclick={() => (beforeHeldOpen = !beforeHeldOpen)}
									>
										<span>2 messages from agents wait</span>
										<Icons name={beforeHeldOpen ? 'chevron-down' : 'chevron-right'} size={12} />
									</button>
									{#if beforeHeldOpen}
										<div class="legacy-queue-body">
											{#each SAMPLE_HELD_QUEUE as item (item.id)}
												<div class="demo-queue-row">
													<span class="demo-queue-sender">{item.peer_origin?.from_label}</span>
													<span class="demo-queue-text">{item.text}</span>
												</div>
											{/each}
										</div>
									{/if}
								</div>
							</div>
						</div>

						<div class="cg-col" data-section="after">
							<span class="cg-col-tag cg-col-tag--after">After · shared CollapsibleCard with --ws-card-head-bg</span>
							<div class="cg-canvas-well">
								<CollapsibleCard bind:open={afterHeldOpen} collapsible={true}>
									{#snippet header()}
										<span>2 messages from agents wait</span>
									{/snippet}
									{#each SAMPLE_HELD_QUEUE as item (item.id)}
										<div class="demo-queue-row">
											<span class="demo-queue-sender">{item.peer_origin?.from_label}</span>
											<span class="demo-queue-text">{item.text}</span>
										</div>
									{/each}
								</CollapsibleCard>
							</div>
						</div>
					</div>
				</article>

				<!-- 2. Tool output & subagent reply headers -->
				<article class="cg-pair-card">
					<div class="cg-pair-title">
						<h2>2. Tool output &amp; subagent reply headers</h2>
						<span class="cg-pair-note">WorkLogFold.svelte · header bars &amp; copy buttons</span>
					</div>
					<div class="cg-pair-grid">
						<div class="cg-col" data-section="before">
							<span class="cg-col-tag">Before · #08080b header, #0d0d11 copy button</span>
							<div class="cg-canvas-well demo-before">
								<div class="demo-out-card">
									<div class="demo-out-head demo-out-head--before">
										<span>Output · exit 0</span>
										<button type="button" class="demo-mini-btn demo-mini-btn--before">Copy</button>
									</div>
									<pre class="demo-out-pre"> ✓ ui-guardrails.test.ts (9 tests) 42ms
 ✓ ComposerBar.picker.svelte.test.ts (5 tests) 186ms</pre>
								</div>
							</div>
						</div>

						<div class="cg-col" data-section="after">
							<span class="cg-col-tag cg-col-tag--after">After · --ws-card-head-bg header, --ws-control-bg button</span>
							<div class="cg-canvas-well">
								<div class="demo-out-card">
									<div class="demo-out-head">
										<span>Output · exit 0</span>
										<button type="button" class="demo-mini-btn">Copy</button>
									</div>
									<pre class="demo-out-pre"> ✓ ui-guardrails.test.ts (9 tests) 42ms
 ✓ ComposerBar.picker.svelte.test.ts (5 tests) 186ms</pre>
								</div>
							</div>
						</div>
					</div>
				</article>

				<!-- 3. Markdown code, details accordion, and table header -->
				<article class="cg-pair-card">
					<div class="cg-pair-title">
						<h2>3. Markdown code blocks, &lt;details&gt; accordions &amp; tables</h2>
						<span class="cg-pair-note">workspace.css · global prose tokens</span>
					</div>
					<div class="cg-pair-grid">
						<div class="cg-col" data-section="before">
							<span class="cg-col-tag">Before · sunken #08080b &amp; #0d0d11 bars</span>
							<div class="cg-canvas-well demo-before-md">
								<MarkdownContent markdown={SAMPLE_MD_BLOCK} />
							</div>
						</div>

						<div class="cg-col" data-section="after">
							<span class="cg-col-tag cg-col-tag--after">After · stepped-up code, details &amp; table headers</span>
							<div class="cg-canvas-well">
								<MarkdownContent markdown={SAMPLE_MD_BLOCK} />
							</div>
						</div>
					</div>
				</article>

				<!-- 4. Inputs, <kbd>, and controls inside elevated cards & user bubbles -->
				<article class="cg-pair-card">
					<div class="cg-pair-title">
						<h2>4. Controls inside cards, user bubbles &amp; resting banners</h2>
						<span class="cg-pair-note">ApprovalCard, QuestionCard, AgentCanvas, ProjectSwitcher</span>
					</div>
					<div class="cg-pair-grid">
						<div class="cg-col" data-section="before">
							<span class="cg-col-tag">Before · #0d0d11 / #08080b nested fields &amp; chips</span>
							<div class="cg-canvas-well demo-before">
								<div class="demo-card-stack">
									<div class="demo-elev-card">
										<div class="demo-card-label">Approval input &amp; key hint</div>
										<div class="demo-input-row">
											<input class="demo-input demo-input--before" value="Allow once for this branch" readonly />
											<kbd class="demo-kbd demo-kbd--before">Enter</kbd>
											<button type="button" class="demo-sec-btn demo-sec-btn--before">Deny</button>
										</div>
									</div>
									<div class="demo-user-bubble">
										<span>Attached files inside user bubble (#191920):</span>
										<div class="demo-att-tile demo-att-tile--before">
											<Icons name="file-text" size={13} />
											<span>workspace-elevation.diff</span>
										</div>
									</div>
								</div>
							</div>
						</div>

						<div class="cg-col" data-section="after">
							<span class="cg-col-tag cg-col-tag--after">After · --ws-control-bg &amp; --ws-control-hover-bg</span>
							<div class="cg-canvas-well">
								<div class="demo-card-stack">
									<div class="demo-elev-card">
										<div class="demo-card-label">Approval input &amp; key hint</div>
										<div class="demo-input-row">
											<input class="demo-input" value="Allow once for this branch" readonly />
											<kbd class="ws-kbd">Enter</kbd>
											<button type="button" class="demo-sec-btn">Deny</button>
										</div>
									</div>
									<div class="demo-user-bubble">
										<span>Attached files inside user bubble (#191920):</span>
										<div class="demo-att-tile">
											<Icons name="file-text" size={13} />
											<span>workspace-elevation.diff</span>
										</div>
									</div>
								</div>
							</div>
						</div>
					</div>
				</article>
			</section>

			<!-- SECTION 2: ANTIGRAVITY MODEL PICKER HOVER STABILITY -->
			<section id="picker-fix" class="cg-section">
				<div class="cg-sec-head">
					<h1 class="cg-h1">Antigravity model picker · Hover stability</h1>
					<p class="cg-sub">
						Move your pointer across the rows in both bottom-anchored popovers below. Previously,
						hovering between effort-variant models (Gemini 4 Neon) and single-variant models
						(Orchestrator) mounted and unmounted the effort footer, shifting every row under the
						cursor until a model was clicked.
					</p>
				</div>

				<div class="cg-pair-grid">
					<div class="cg-col" data-section="before">
						<span class="cg-col-tag">
							Before · footer toggles on hover · shift measured: <strong class="ws-mono">{beforeShiftPx}px</strong>
						</span>
						<div class="cg-picker-stage">
							<div class="cg-picker-pop">
								<div class="cg-picker-tabs">
									<span class="cg-picker-tab">Claude</span>
									<span class="cg-picker-tab is-active">
										<AgentBrandIcon kind="agy" size={13} />
										<span>Antigravity</span>
									</span>
								</div>
								<div class="cg-picker-list">
									{#each AGY_ROWS as row, idx (row.id)}
										{#if idx === 0}
											<button
												type="button"
												bind:this={beforeFirstRowEl}
												class="cg-picker-row"
												class:is-hover={beforeHoverIdx === idx}
												onmouseenter={() => void onBeforeRowHover(idx)}
											>
												<span>{row.label}</span>
												<span class="cg-picker-meta">{row.hasEffort ? 'effort' : 'single'}</span>
											</button>
										{:else}
											<button
												type="button"
												class="cg-picker-row"
												class:is-hover={beforeHoverIdx === idx}
												onmouseenter={() => void onBeforeRowHover(idx)}
											>
												<span>{row.label}</span>
												<span class="cg-picker-meta">{row.hasEffort ? 'effort' : 'single'}</span>
											</button>
										{/if}
									{/each}
								</div>
								{#if beforeShowsFooter}
									<div class="cg-picker-foot">
										<span>Effort</span>
										<SegmentedControl
											size="xs"
											ariaLabel="Before demo effort"
											value={beforeEffort}
											options={[
												{ value: 'low' as const, label: 'Low' },
												{ value: 'high' as const, label: 'High' }
											]}
											onchange={(v) => (beforeEffort = v)}
										/>
									</div>
								{/if}
							</div>
							<div class="cg-picker-trigger-bar">
								<span class="cg-trigger-pill">Claude · Opus 4.6</span>
							</div>
						</div>
					</div>

					<div class="cg-col" data-section="after">
						<span class="cg-col-tag cg-col-tag--after">
							After · footer locked to default/selected model · shift: <strong class="ws-mono">{afterShiftPx}px</strong>
						</span>
						<div class="cg-picker-stage">
							<div class="cg-picker-pop">
								<div class="cg-picker-tabs">
									<span class="cg-picker-tab">Claude</span>
									<span class="cg-picker-tab is-active">
										<AgentBrandIcon kind="agy" size={13} />
										<span>Antigravity</span>
									</span>
								</div>
								<div class="cg-picker-list">
									{#each AGY_ROWS as row, idx (row.id)}
										{#if idx === 0}
											<button
												type="button"
												bind:this={afterFirstRowEl}
												class="cg-picker-row"
												class:is-hover={afterHoverIdx === idx}
												onmouseenter={() => void onAfterRowHover(idx)}
											>
												<span>{row.label}</span>
												<span class="cg-picker-meta">{row.hasEffort ? 'effort' : 'single'}</span>
											</button>
										{:else}
											<button
												type="button"
												class="cg-picker-row"
												class:is-hover={afterHoverIdx === idx}
												onmouseenter={() => void onAfterRowHover(idx)}
											>
												<span>{row.label}</span>
												<span class="cg-picker-meta">{row.hasEffort ? 'effort' : 'single'}</span>
											</button>
										{/if}
									{/each}
								</div>
								<div class="cg-picker-foot">
									<span>Effort</span>
									<SegmentedControl
										size="xs"
										ariaLabel="After demo effort"
										value={afterEffort}
										options={[
											{ value: 'low' as const, label: 'Low' },
											{ value: 'high' as const, label: 'High' }
										]}
										onchange={(v) => (afterEffort = v)}
									/>
								</div>
							</div>
							<div class="cg-picker-trigger-bar">
								<span class="cg-trigger-pill">Claude · Opus 4.6</span>
							</div>
						</div>
					</div>
				</div>
			</section>

			<!-- SECTION 3: CONSOLIDATED SHARED COMPONENTS -->
			<section id="shared-ui" class="cg-section" data-section="shared">
				<div class="cg-sec-head">
					<h1 class="cg-h1">Shared Workspace components</h1>
					<p class="cg-sub">
						Duplicated controls and card chrome consolidated into reusable Workspace primitives.
					</p>
				</div>

				<div class="cg-comp-grid">
					<!-- CollapsibleCard -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">CollapsibleCard</h3>
							<span>Replaces held queue, user queue &amp; TriggerOriginCard</span>
						</div>
						<div class="cg-comp-body">
							<CollapsibleCard bind:open={demoCardOpen} collapsible={true}>
								{#snippet header()}
									<span>Collapsible accordion header</span>
								{/snippet}
								<div class="cg-demo-pad">Body stays grounded at --ws-elevated-bg while header steps up.</div>
							</CollapsibleCard>

							<CollapsibleCard collapsible={false}>
								{#snippet header()}
									<span>Static headered card</span>
								{/snippet}
								{#snippet headerTrail()}
									<button
										type="button"
										class="demo-mini-btn"
										onclick={() => toast('Header trail clicked')}
									>
										Copy
									</button>
								{/snippet}
								<div class="cg-demo-pad">Supports an optional right-aligned headerTrail action slot.</div>
							</CollapsibleCard>
						</div>
					</div>

					<!-- SegmentedControl -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">SegmentedControl</h3>
							<span>Replaces effort, steer, viewport, diff-layout &amp; context tabs</span>
						</div>
						<div class="cg-comp-body">
							<div class="cg-row-wrap">
								<span class="cg-label">xs</span>
								<SegmentedControl
									size="xs"
									ariaLabel="Effort"
									value={demoSegXs}
									options={[
										{ value: 'low' as const, label: 'Low' },
										{ value: 'medium' as const, label: 'Med' },
										{ value: 'high' as const, label: 'High' }
									]}
									onchange={(v) => (demoSegXs = v)}
								/>
							</div>
							<div class="cg-row-wrap">
								<span class="cg-label">sm iconOnly</span>
								<SegmentedControl
									size="sm"
									role="group"
									ariaLabel="Viewport preset"
									value={demoSegSm}
									options={[
										{ value: 'fill' as const, label: 'Fit width', icon: 'fit-width', iconOnly: true },
										{ value: 'desktop' as const, label: 'Desktop', icon: 'monitor', iconOnly: true },
										{ value: 'mobile' as const, label: 'Phone', icon: 'smartphone', iconOnly: true }
									]}
									onchange={(v) => (demoSegSm = v)}
								/>
							</div>
							<div class="cg-row-wrap">
								<span class="cg-label">md + badge</span>
								<SegmentedControl
									size="md"
									ariaLabel="Inspector tabs"
									value={demoSegMd}
									options={[
										{ value: 'overview' as const, label: 'Overview' },
										{ value: 'access' as const, label: 'Access', badge: 2 },
										{ value: 'automations' as const, label: 'Schedules' }
									]}
									onchange={(v) => (demoSegMd = v)}
								/>
							</div>
						</div>
					</div>

					<!-- ToggleSwitch -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">ToggleSwitch</h3>
							<span>Replaces switches in Machine, MCP, Ports &amp; Chrome bridge</span>
						</div>
						<div class="cg-comp-body">
							<div class="cg-switch-row">
								<span>Notify when away ({demoSwitchA ? 'On' : 'Off'})</span>
								<ToggleSwitch
									checked={demoSwitchA}
									ariaLabel="Notify when away"
									onchange={(v) => (demoSwitchA = v)}
								/>
							</div>
							<div class="cg-switch-row">
								<span>Auto-forward ports ({demoSwitchB ? 'On' : 'Off'})</span>
								<ToggleSwitch
									checked={demoSwitchB}
									ariaLabel="Auto-forward ports"
									onchange={(v) => (demoSwitchB = v)}
								/>
							</div>
							<div class="cg-switch-row">
								<span>Disabled state</span>
								<ToggleSwitch checked={true} disabled={true} ariaLabel="Disabled switch" />
							</div>
						</div>
					</div>

					<!-- MachineStatusGlyph -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">MachineStatusGlyph</h3>
							<span>Replaces status indicators in Rail, Header, Inbox, Switcher &amp; Inspector</span>
						</div>
						<div class="cg-comp-body">
							<div class="cg-glyph-grid">
								{#each SAMPLE_GLYPH_MACHINES as item (item.label)}
									<div class="cg-glyph-item">
										<span class="cg-glyph-box">
											<MachineStatusGlyph machine={item.machine} />
										</span>
										<span>{item.label}</span>
									</div>
								{/each}
							</div>
						</div>
					</div>

					<!-- InspectorHead -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">InspectorHead</h3>
							<span>Shared 48px inspector header with split/expand &amp; close controls</span>
						</div>
						<div class="cg-comp-body">
							<div class="cg-frame-box">
								<InspectorHead
									title="Goal · Chat dark elevation"
									fullWidth={demoHeadFullWidth}
									onToggleFullWidth={() => (demoHeadFullWidth = !demoHeadFullWidth)}
									onClose={() => toast('Close panel clicked')}
								>
									{#snippet actions()}
										<button
											type="button"
											class="demo-mini-btn"
											onclick={() => toast('Refresh clicked')}
										>
											Refresh
										</button>
									{/snippet}
								</InspectorHead>
							</div>
						</div>
					</div>

					<!-- MachineRestingState -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">MachineRestingState</h3>
							<span>Shared resting/stopped state card for inspector surfaces</span>
						</div>
						<div class="cg-comp-body">
							<SegmentedControl
								size="xs"
								ariaLabel="Resting state"
								value={demoRestMode}
								options={[
									{ value: 'frozen' as const, label: 'Frozen' },
									{ value: 'paused' as const, label: 'Paused' },
									{ value: 'stopped' as const, label: 'Stopped' }
								]}
								onchange={(v) => (demoRestMode = v)}
							/>
							<div class="cg-frame-box">
								<MachineRestingState
									machine={restingMachineSample}
									surfaceLabel="the terminal"
									icon="terminal"
									onWake={() => toast(`Waking ${restingMachineSample.slug}`)}
								/>
							</div>
						</div>
					</div>

					<!-- TurnActionCard -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">TurnActionCard</h3>
							<span>Shared shell behind UsageLimitCard &amp; TurnLoginCard</span>
						</div>
						<div class="cg-comp-body">
							<UsageLimitCard
								agent="claude"
								last={true}
								view={{
									state: 'waits',
									say: 'Claude 5-hour limit reached · resets in 1h 20m',
									inline: [{ id: 'continue_with', agent: 'codex', label: 'Continue with Codex', primary: true }],
									menu: [{ id: 'continue', label: 'Try again now' }]
								}}
								onAction={(a) => toast(`Action: ${a.label}`)}
							/>
							<TurnLoginCard
								agent="codex"
								label="Codex"
								loggedIn={false}
								last={true}
								onLogin={() => toast('Opens Codex login flow')}
								onRunAgain={() => toast('Reruns turn')}
							/>
							<TurnLoginCard
								agent="claude"
								label="Claude Code"
								loggedIn={false}
								last={false}
								onLogin={() => {}}
								onRunAgain={() => {}}
							/>
						</div>
					</div>

					<!-- BottomSheet & LightboxShell -->
					<div class="cg-comp-card">
						<div class="cg-comp-head">
							<h3 class="ws-mono">BottomSheet &amp; LightboxShell</h3>
							<span>Shared mobile drawer + image &amp; diagram lightbox chrome</span>
						</div>
						<div class="cg-comp-body">
							<div class="cg-btn-row">
								<button
									type="button"
									class="demo-sec-btn"
									onclick={() => (demoSheetOpen = true)}
								>
									Open BottomSheet
								</button>
								<button
									type="button"
									class="demo-sec-btn"
									onclick={() => (demoImageLightboxOpen = true)}
								>
									Open Image Lightbox
								</button>
								<button
									type="button"
									class="demo-sec-btn"
									onclick={() => openDiagramLightbox(SAMPLE_DIAGRAM_SOURCE, 'mermaid')}
								>
									Open Diagram Lightbox
								</button>
							</div>
							<img
								class="cg-thumb-preview"
								src={SAMPLE_IMAGE_DATA_URL}
								alt="Dark elevation ladder preview"
							/>
						</div>
					</div>
				</div>
			</section>
		</div>
	</main>

	<BottomSheet open={demoSheetOpen} title="Machines" onClose={() => (demoSheetOpen = false)}>
		<div class="cg-sheet-list">
			{#each SAMPLE_GLYPH_MACHINES as item (item.label)}
				<div class="cg-sheet-row">
					<MachineStatusGlyph machine={item.machine} />
					<span>{item.label}</span>
				</div>
			{/each}
		</div>
	</BottomSheet>

	{#if demoImageLightboxOpen}
		<AttachmentLightbox
			images={[SAMPLE_ATTACHMENTS[0]]}
			index={0}
			onClose={() => (demoImageLightboxOpen = false)}
		/>
	{/if}

	<DiagramLightbox />
</div>

<style>
	.cg-shell {
		position: fixed;
		inset: 0;
		z-index: 1000;
		display: flex;
		flex-direction: column;
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		overflow: hidden;
	}

	.cg-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-height: 48px;
		padding: 6px 18px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-elevated-bg);
		flex: none;
		overflow-x: auto;
	}

	.cg-bar-left,
	.cg-bar-right {
		display: inline-flex;
		align-items: center;
		gap: 10px;
		flex: none;
	}

	.cg-title {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.cg-nav-link {
		display: inline-flex;
		align-items: center;
		gap: 5px;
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
	.cg-nav-link:hover {
		background: var(--ws-control-hover-bg);
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}

	.cg-jump {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
		text-decoration: none;
		padding: 4px 6px;
		border-radius: var(--ws-radius-sm);
		white-space: nowrap;
	}
	.cg-jump:hover {
		background: var(--ws-control-hover-bg);
		color: var(--ws-ink);
	}

	.cg-body {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
	}

	.cg-wrap {
		max-width: 1220px;
		margin: 0 auto;
		padding: 28px 24px 64px;
		display: flex;
		flex-direction: column;
		gap: 44px;
	}

	.cg-section {
		display: flex;
		flex-direction: column;
		gap: 18px;
	}

	.cg-sec-head {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.cg-h1 {
		margin: 0;
		font-size: 20px;
		font-weight: 600;
		letter-spacing: -0.02em;
		color: var(--ws-ink);
	}

	.cg-sub {
		margin: 0;
		max-width: 72ch;
		font-size: var(--ws-text-md);
		line-height: 1.5;
		color: var(--ws-ink-2);
	}

	.cg-pair-card {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 16px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.cg-pair-title {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: space-between;
		gap: 8px;
	}
	.cg-pair-title h2 {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
	}
	.cg-pair-note {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.cg-pair-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 14px;
	}

	.cg-col {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.cg-col-tag {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.cg-col-tag--after {
		color: var(--ws-ink);
	}

	.cg-canvas-well {
		flex: 1 1 auto;
		padding: 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		min-width: 0;
	}

	/* Intentional legacy Before styling for visual side-by-side comparison */
	.legacy-queue-stack {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}
	.legacy-queue-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		width: 100%;
		padding: 7px 11px;
		border: 0;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-rail-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.legacy-queue-body {
		display: flex;
		flex-direction: column;
	}

	.demo-queue-row {
		display: flex;
		align-items: baseline;
		gap: 8px;
		padding: 8px 11px;
		border-top: 1px solid var(--ws-hairline);
		font-size: var(--ws-text-sm);
		min-width: 0;
	}
	.demo-queue-row:first-child {
		border-top: 0;
	}
	.demo-queue-sender {
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
		flex: none;
	}
	.demo-queue-text {
		color: var(--ws-ink-2);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	/* Output card demo */
	.demo-out-card {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}
	.demo-out-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 6px 10px;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-card-head-bg);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.demo-out-head--before {
		background: var(--ws-rail-bg);
	}
	.demo-out-pre {
		margin: 0;
		padding: 10px;
		font-family: var(--hk-font-mono);
		font-size: 12px;
		line-height: 1.5;
		color: var(--ws-ink);
		overflow-x: auto;
	}

	.demo-mini-btn {
		height: 22px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.demo-mini-btn:hover {
		background: var(--ws-control-hover-bg);
		border-color: var(--ws-border-strong);
	}
	.demo-mini-btn--before {
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
	}

	/* Legacy Before override for Markdown preview column only */
	.demo-before-md {
		--ws-card-head-bg: var(--ws-rail-bg);
		--ws-code-head-bg: var(--ws-rail-bg);
		--ws-code-bg: var(--ws-canvas-bg);
		--ws-code-copy-bg: var(--ws-canvas-bg);
		--ws-table-head-bg: var(--ws-rail-bg);
		--ws-control-bg: var(--ws-canvas-bg);
	}

	/* Card inputs & user bubble demo */
	.demo-card-stack {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.demo-elev-card {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 11px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}
	.demo-card-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.demo-input-row {
		display: flex;
		align-items: center;
		gap: 8px;
	}
	.demo-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
	}
	.demo-input--before {
		background: var(--ws-canvas-bg);
	}
	.demo-kbd--before {
		display: inline-flex;
		align-items: center;
		height: 20px;
		padding: 0 6px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--ws-rail-bg);
		color: var(--ws-ink-2);
		font-family: var(--hk-font-mono);
		font-size: 11px;
	}
	.demo-sec-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 11px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.demo-sec-btn:hover {
		background: var(--ws-control-hover-bg);
		border-color: var(--ws-border-hover);
	}
	.demo-sec-btn--before {
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
	}

	.demo-user-bubble {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px;
		border-radius: 12px;
		background: var(--ws-user-bg);
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
	}
	.demo-att-tile {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		align-self: flex-start;
		padding: 5px 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink);
	}
	.demo-att-tile--before {
		background: var(--ws-canvas-bg);
	}

	/* Antigravity picker hover-stability stage */
	.cg-picker-stage {
		position: relative;
		display: flex;
		flex-direction: column;
		justify-content: flex-end;
		min-height: 290px;
		padding: 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		gap: 8px;
	}
	.cg-picker-pop {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}
	.cg-picker-tabs {
		display: flex;
		align-items: center;
		gap: 4px;
		padding: 6px;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.cg-picker-tab {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 9px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.cg-picker-tab.is-active {
		background: var(--ws-tab-active-bg);
		color: var(--ws-ink);
	}
	.cg-picker-list {
		display: flex;
		flex-direction: column;
		padding: 4px;
	}
	.cg-picker-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		width: 100%;
		height: 32px;
		padding: 0 9px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	.cg-picker-row.is-hover {
		background: var(--ws-selected-row-bg);
	}
	.cg-picker-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.cg-picker-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 8px 10px;
		border-top: 1px solid var(--ws-hairline);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
	}
	.cg-picker-trigger-bar {
		display: flex;
		align-items: center;
	}
	.cg-trigger-pill {
		display: inline-flex;
		align-items: center;
		height: 28px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
	}

	/* Shared components grid */
	.cg-comp-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 16px;
	}
	.cg-comp-card {
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		overflow: hidden;
		min-width: 0;
	}
	.cg-comp-head {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 11px 14px;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-card-head-bg);
	}
	.cg-comp-head h3 {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}
	.cg-comp-head span {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.cg-comp-body {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 14px;
		min-width: 0;
	}

	.cg-demo-pad {
		padding: 10px 12px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
	}

	.cg-row-wrap {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
	}
	.cg-label {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.cg-switch-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
	}

	.cg-glyph-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 8px;
	}
	.cg-glyph-item {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 7px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink);
	}
	.cg-glyph-box {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		flex: none;
	}

	.cg-frame-box {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		overflow: hidden;
	}

	.cg-btn-row {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
	}

	.cg-thumb-preview {
		width: 100%;
		height: auto;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		display: block;
	}

	.cg-sheet-list {
		display: flex;
		flex-direction: column;
		padding: 8px 14px 16px;
		gap: 6px;
	}
	.cg-sheet-row {
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 10px 12px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
	}

	@media (max-width: 860px) {
		.cg-bar {
			flex-wrap: wrap;
			padding: 8px 12px;
			gap: 8px;
		}
		.cg-jump {
			display: none;
		}
		.cg-pair-grid,
		.cg-comp-grid {
			grid-template-columns: 1fr;
		}
		.cg-wrap {
			padding: 18px 14px 48px;
		}
	}
</style>
