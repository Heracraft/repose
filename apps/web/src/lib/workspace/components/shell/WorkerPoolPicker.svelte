<!--
  Multi-select tag picker for Goal workers (DECISIONS I-2742).
  Defaults to "Any available" (dynamic across healthy installed harnesses and
  model families). Users can pick one or more families/harnesses or specific
  models as removable chips; the lead dynamically picks tier & effort per step.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import {
		accountHealthFor,
		buildWorkerPoolCatalog,
		poolEntryBrandKind,
		poolEntryKey,
		poolEntryLabel,
		type WorkerPoolOption
	} from '$lib/workspace/workerPool';
	import type {
		AccountUsage,
		AgentOption,
		GoalWorkerPoolEntry
	} from '$lib/workspace/types';
	import AgentBrandIcon from './AgentBrandIcon.svelte';
	import Icons from './Icons.svelte';

	let {
		id = 'goal-workers',
		label = 'Workers',
		agents,
		accounts = [],
		nowMs = Date.now(),
		entries = $bindable<GoalWorkerPoolEntry[]>([]),
		lockSingle = $bindable(false),
		restrictToPool = $bindable(false)
	}: {
		id?: string;
		label?: string;
		agents: readonly AgentOption[];
		accounts?: readonly AccountUsage[];
		nowMs?: number;
		entries: GoalWorkerPoolEntry[];
		lockSingle?: boolean;
		restrictToPool?: boolean;
	} = $props();

	let query = $state('');
	let open = $state(false);
	let rootEl = $state<HTMLElement | undefined>(undefined);
	let inputEl = $state<HTMLInputElement | undefined>(undefined);
	let menuEl = $state<HTMLElement | undefined>(undefined);

	$effect(() => {
		if (!open) return;
		void tick().then(() => {
			menuEl?.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
		});
	});

	const catalog = $derived(buildWorkerPoolCatalog(agents, accounts, nowMs));
	const selectedKeys = $derived(new Set(entries.map(poolEntryKey)));

	const filtered = $derived.by(() => {
		const q = query.trim().toLowerCase();
		const list = q ? catalog.filter((o) => o.searchText.includes(q)) : catalog;
		return {
			families: list.filter((o) => o.kind === 'family'),
			models: list.filter((o) => o.kind === 'model').slice(0, q ? 20 : 12)
		};
	});

	const canLockSingle = $derived(entries.length === 1 && Boolean(entries[0]?.model));
	const limitedSelected = $derived(
		entries
			.map((e) => ({
				entry: e,
				label: poolEntryLabel(e, agents),
				health: accountHealthFor(accounts, e.agent, e.family, nowMs)
			}))
			.filter((x) => x.health.limited)
	);

	function toggleOption(opt: WorkerPoolOption): void {
		const key = opt.key;
		if (selectedKeys.has(key)) {
			entries = entries.filter((e) => poolEntryKey(e) !== key);
		} else {
			if (entries.length >= 20) return;
			entries = [...entries, { ...opt.entry }];
		}
		if (entries.length !== 1 || !entries[0]?.model) {
			lockSingle = false;
		}
		query = '';
		inputEl?.focus();
	}

	function removeEntry(key: string): void {
		entries = entries.filter((e) => poolEntryKey(e) !== key);
		if (entries.length !== 1 || !entries[0]?.model) {
			lockSingle = false;
		}
		if (entries.length === 0) {
			restrictToPool = false;
		}
	}

	function clearAll(): void {
		entries = [];
		lockSingle = false;
		restrictToPool = false;
		query = '';
	}

	function handleKeydown(e: KeyboardEvent): void {
		if (e.key === 'Escape' && open) {
			e.preventDefault();
			e.stopPropagation();
			open = false;
			return;
		}
		if (e.key === 'Backspace' && !query && entries.length > 0) {
			const last = entries[entries.length - 1];
			removeEntry(poolEntryKey(last));
			return;
		}
		if (e.key === 'Enter' && open) {
			const first = filtered.families[0] ?? filtered.models[0];
			if (first) {
				e.preventDefault();
				e.stopPropagation();
				toggleOption(first);
			}
		}
	}

	$effect(() => {
		if (!open || typeof window === 'undefined') return;
		const onPointerDown = (e: PointerEvent) => {
			if (rootEl && !rootEl.contains(e.target as Node)) {
				open = false;
			}
		};
		window.addEventListener('pointerdown', onPointerDown, true);
		return () => window.removeEventListener('pointerdown', onPointerDown, true);
	});
</script>

<div class="wp" bind:this={rootEl} data-testid={`${id}-picker`}>
	<div class="wp-head">
		<label for={`${id}-input`} class="hk-field-label">{label}</label>
		<span class="wp-mode-note">
			{#if entries.length === 0}
				Any healthy model · dynamic strength &amp; effort
			{:else if canLockSingle && lockSingle}
				Locked to {poolEntryLabel(entries[0], agents)}
			{:else if entries.length === 1}
				Dynamic from {poolEntryLabel(entries[0], agents)}
			{:else}
				Lead mixes dynamically across {entries.length} picks
			{/if}
		</span>
	</div>

	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div
		class="wp-box"
		class:is-open={open}
		onclick={() => {
			open = true;
			inputEl?.focus();
		}}
	>
		{#if entries.length === 0}
			<span class="wp-chip is-auto" data-testid={`${id}-auto-chip`}>
				<Icons name="layers" size={11} />
				<span>Any available</span>
			</span>
		{:else}
			{#each entries as entry (poolEntryKey(entry))}
				{@const key = poolEntryKey(entry)}
				{@const h = accountHealthFor(accounts, entry.agent, entry.family, nowMs)}
				<span
					class="wp-chip"
					class:is-limited={h.limited}
					title={h.detail || poolEntryLabel(entry, agents)}
					data-testid={`${id}-chip`}
				>
					{#if h.limited}
						<span class="wp-dot is-warn" aria-hidden="true"></span>
					{/if}
					<AgentBrandIcon kind={poolEntryBrandKind(entry)} size={13} />
					<span class="wp-chip-label">{poolEntryLabel(entry, agents)}</span>
					<button
						type="button"
						class="wp-chip-rm"
						aria-label={`Remove ${poolEntryLabel(entry, agents)}`}
						onclick={(e) => {
							e.stopPropagation();
							removeEntry(key);
						}}
					>
						<Icons name="x" size={10} />
					</button>
				</span>
			{/each}
		{/if}

		<input
			id={`${id}-input`}
			class="wp-input"
			type="text"
			autocomplete="off"
			placeholder={entries.length === 0 ? 'Add family or model (e.g. Gemini, Opus, Pi)…' : 'Add another…'}
			bind:value={query}
			bind:this={inputEl}
			onfocus={() => (open = true)}
			onkeydown={handleKeydown}
			data-testid={`${id}-search`}
		/>

		{#if entries.length > 0}
			<button
				type="button"
				class="wp-clear"
				title="Reset to Any available"
				aria-label="Reset workers to Any available"
				onclick={(e) => {
					e.stopPropagation();
					clearAll();
				}}
			>
				<Icons name="x" size={12} />
			</button>
		{/if}
	</div>

	{#if open}
		<div class="wp-menu ws-scroll" role="listbox" aria-multiselectable="true" bind:this={menuEl} data-testid={`${id}-menu`}>
			{#if filtered.families.length > 0}
				<div class="wp-group-label">Model families &amp; harnesses</div>
				{#each filtered.families as opt (opt.key)}
					{@const picked = selectedKeys.has(opt.key)}
					<button
						type="button"
						class="wp-opt"
						class:is-selected={picked}
						role="option"
						aria-selected={picked}
						data-testid={`${id}-opt`}
						onclick={() => toggleOption(opt)}
					>
						<span class="wp-opt-check" aria-hidden="true">
							{#if picked}<Icons name="check" size={11} />{/if}
						</span>
						<span class="wp-opt-brand" aria-hidden="true">
							<AgentBrandIcon kind={poolEntryBrandKind(opt.entry)} size={14} />
						</span>
						<span class="wp-opt-body">
							<span class="wp-opt-title">{opt.label}</span>
							<span class="wp-opt-sub">{opt.sublabel}</span>
						</span>
						{#if opt.health.badge}
							<span class="wp-opt-health" class:is-warn={opt.health.limited}>
								{opt.health.badge}
							</span>
						{/if}
					</button>
				{/each}
			{/if}

			{#if filtered.models.length > 0}
				<div class="wp-group-label">Specific models</div>
				{#each filtered.models as opt (opt.key)}
					{@const picked = selectedKeys.has(opt.key)}
					<button
						type="button"
						class="wp-opt"
						class:is-selected={picked}
						role="option"
						aria-selected={picked}
						data-testid={`${id}-opt`}
						onclick={() => toggleOption(opt)}
					>
						<span class="wp-opt-check" aria-hidden="true">
							{#if picked}<Icons name="check" size={11} />{/if}
						</span>
						<span class="wp-opt-brand" aria-hidden="true">
							<AgentBrandIcon kind={poolEntryBrandKind(opt.entry)} size={14} />
						</span>
						<span class="wp-opt-body">
							<span class="wp-opt-title">{opt.label}</span>
							<span class="wp-opt-sub">{opt.sublabel}</span>
						</span>
						{#if opt.health.badge}
							<span class="wp-opt-health" class:is-warn={opt.health.limited}>
								{opt.health.badge}
							</span>
						{/if}
					</button>
				{/each}
			{/if}

			{#if filtered.families.length === 0 && filtered.models.length === 0}
				<div class="wp-empty">No matching harnesses or models.</div>
			{/if}
		</div>
	{/if}

	{#if limitedSelected.length > 0}
		<p class="wp-warn-line" data-testid={`${id}-limit-warn`}>
			<Icons name="alert" size={12} />
			<span>
				{limitedSelected.map((x) => `${x.label} (${x.health.badge})`).join(', ')}.
				{restrictToPool || lockSingle
					? 'Remove or allow failover so workers are not blocked.'
					: 'Lead will fail over to another healthy model.'}
			</span>
		</p>
	{/if}

	{#if canLockSingle}
		<label class="hk-check wp-toggle">
			<input type="checkbox" bind:checked={lockSingle} data-testid={`${id}-strict`} />
			<span>Lock all workers to this model</span>
		</label>
	{:else if entries.length > 0}
		<label class="hk-check wp-toggle">
			<input type="checkbox" bind:checked={restrictToPool} data-testid={`${id}-restrict`} />
			<span>Only use selected models (no failover)</span>
		</label>
	{/if}
</div>

<style>
	.wp {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
		min-width: 0;
		max-width: 100%;
	}
	.wp-head {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.5rem;
		flex-wrap: wrap;
		min-width: 0;
	}
	.wp-mode-note {
		font-size: 0.72rem;
		color: var(--hk-text-3);
	}
	.wp-box {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.3125rem;
		min-width: 0;
		max-width: 100%;
		box-sizing: border-box;
		min-height: 2.375rem;
		padding: 0.3125rem 0.5rem;
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		cursor: text;
		transition:
			border-color 120ms ease,
			box-shadow 120ms ease;
	}
	.wp-box:hover {
		border-color: var(--hk-border-strong);
	}
	.wp-box.is-open,
	.wp-box:focus-within {
		border-color: var(--hk-accent);
		box-shadow:
			0 0 0 1px var(--hk-accent),
			0 0 0 4px var(--hk-ring);
	}
	.wp-chip {
		display: inline-flex;
		align-items: center;
		gap: 0.35rem;
		max-width: 100%;
		padding: 0.2rem 0.45rem;
		border-radius: var(--hk-radius-6);
		border: 1px solid var(--hk-border);
		background: var(--hk-field-on);
		color: var(--hk-text);
		font-size: 0.75rem;
		line-height: 1.25;
	}
	.wp-chip.is-auto {
		background: transparent;
		border-style: dashed;
		color: var(--hk-text-3);
	}
	.wp-chip.is-limited {
		border-color: var(--ws-status-approval);
	}
	.wp-chip-label {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.wp-dot {
		width: 6px;
		height: 6px;
		border-radius: 50%;
		flex: 0 0 auto;
	}
	.wp-dot.is-warn {
		background: var(--ws-status-approval);
	}
	.wp-chip-rm {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0.08rem;
		border: 0;
		border-radius: 50%;
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.wp-chip-rm:hover {
		color: var(--hk-text);
		background: var(--hk-field-on);
	}
	.wp-input {
		flex: 1 1 8rem;
		min-width: 6rem;
		border: 0;
		outline: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.8125rem;
		padding: 0.15rem 0.125rem;
	}
	.wp-input::placeholder {
		color: var(--hk-text-3);
	}
	.wp-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0.2rem;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.wp-clear:hover {
		color: var(--hk-text);
	}
	.wp-menu {
		width: 100%;
		min-width: 0;
		max-width: 100%;
		box-sizing: border-box;
		max-height: 13.5rem;
		overflow-y: auto;
		overflow-x: hidden;
		padding: 0.3125rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
	}
	.wp-group-label {
		padding: 0.35rem 0.5rem 0.2rem;
		font-size: 0.6875rem;
		font-weight: 500;
		color: var(--hk-text-3);
		letter-spacing: 0.01em;
	}
	.wp-opt {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
		padding: 0.4rem 0.5rem;
		border: 0;
		border-radius: calc(var(--hk-radius-6) - 2px);
		background: transparent;
		color: var(--hk-text);
		text-align: left;
		cursor: pointer;
	}
	.wp-opt:hover {
		background: var(--hk-field-on);
	}
	.wp-opt.is-selected {
		background: var(--hk-field-on);
	}
	.wp-opt-check {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 1rem;
		height: 1rem;
		flex: 0 0 auto;
		color: var(--hk-text);
	}
	.wp-opt-brand {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 1.125rem;
		height: 1.125rem;
		flex: 0 0 auto;
		color: var(--hk-text-2);
	}
	.wp-opt:hover .wp-opt-brand,
	.wp-opt.is-selected .wp-opt-brand {
		color: var(--hk-text);
	}
	.wp-opt-body {
		display: flex;
		flex-direction: column;
		min-width: 0;
		flex: 1 1 auto;
	}
	.wp-opt-title {
		font-size: 0.8125rem;
		font-weight: 500;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.wp-opt-sub {
		font-size: 0.72rem;
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.wp-opt-health {
		flex: 0 0 auto;
		font-size: 0.7rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.wp-opt-health.is-warn {
		color: var(--ws-status-approval);
		font-weight: 500;
	}
	.wp-empty {
		padding: 0.75rem 0.5rem;
		font-size: 0.8rem;
		color: var(--hk-text-3);
		text-align: center;
	}
	.wp-warn-line {
		display: flex;
		align-items: flex-start;
		gap: 0.35rem;
		margin: 0;
		font-size: 0.75rem;
		line-height: 1.4;
		color: var(--ws-status-approval);
	}
	.wp-toggle {
		margin-top: 0.125rem;
		font-size: 0.8125rem;
	}
</style>
