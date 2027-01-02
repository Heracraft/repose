<script lang="ts">
	import { tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		goalMachineSubmitState,
		isGoalMachineUnsupported,
		machineOptionRepo,
		rankGoalMachines,
		type GoalMachineCapability
	} from '$lib/workspace/goalMachine';
	import {
		isMachineFrozen,
		isMachinePaused,
		isMachineStopped,
		machineStateLabel,
		machineWakeWords,
		type WakingTier
	} from '$lib/workspace/machineState';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Machine } from '$lib/workspace/types';
	import BottomSheet from './BottomSheet.svelte';
	import Icons from './Icons.svelte';
	import MachineStatusGlyph from './MachineStatusGlyph.svelte';

	const SEARCH_THRESHOLD = 6;
	const STOPPED_FOLD_THRESHOLD = 3;

	let {
		open = false,
		mode = 'popover',
		preserveDraft = false,
		onClose,
		// Field mode props (used inside forms such as StartGoalDialog)
		id = 'machine-pick',
		label = 'Machine',
		machines: machinesProp,
		value = $bindable<string | undefined>(undefined),
		goalsSupportedOn,
		goalsAnsweredOn,
		wakingTierFor: wakingTierForProp,
		startingMachine = false,
		onStartMachine,
		onChange
	}: {
		open?: boolean;
		mode?: 'popover' | 'sheet' | 'field';
		preserveDraft?: boolean;
		onClose?: () => void;
		id?: string;
		label?: string;
		machines?: readonly Machine[];
		value?: string;
		goalsSupportedOn?: (slug: string) => boolean;
		goalsAnsweredOn?: (slug: string) => boolean;
		wakingTierFor?: (slug: string) => WakingTier | null;
		startingMachine?: boolean;
		onStartMachine?: (slug: string) => void;
		onChange?: (nextSlug: string, prevSlug: string | undefined) => void;
	} = $props();

	let wakingSlug = $state<string | null>(null);
	let showStopped = $state(false);
	let fieldOpen = $state(false);
	let query = $state('');
	let activeIndex = $state(0);

	let rootEl = $state<HTMLElement | undefined>(undefined);
	let triggerEl = $state<HTMLButtonElement | undefined>(undefined);
	let searchEl = $state<HTMLInputElement | undefined>(undefined);
	let menuEl = $state<HTMLElement | undefined>(undefined);

	$effect(() => {
		if (mode !== 'field' && !open) {
			showStopped = false;
		}
	});

	function machineRank(m: Machine): number {
		if (m.state === 'running' && !m.resting) return 0;
		if (m.state === 'error') return 1;
		if (!isMachineStopped(m) && !isMachinePaused(m) && !isMachineFrozen(m)) return 2;
		if (isMachinePaused(m) || isMachineFrozen(m)) return 3;
		return 4;
	}

	const sourceMachines = $derived(machinesProp ?? workspaceStore.machines);
	const cap = $derived<GoalMachineCapability>({ goalsSupportedOn, goalsAnsweredOn });
	const wakingFor = $derived(
		wakingTierForProp ?? ((slug: string) => workspaceStore.wakingTierFor(slug) ?? null)
	);

	// Popover & sheet ordering (preserved for TopHeader and MobileNav).
	let sortedMachines = $derived(
		[...sourceMachines].sort((a, b) => machineRank(a) - machineRank(b))
	);
	let primaryMachines = $derived(
		sortedMachines.filter(
			(m) => !isMachineStopped(m) || m.slug === workspaceStore.activeMachineSlug
		)
	);
	let stoppedMachines = $derived(
		sortedMachines.filter(
			(m) => isMachineStopped(m) && m.slug !== workspaceStore.activeMachineSlug
		)
	);
	let visibleMachines = $derived(
		showStopped || primaryMachines.length === 0 ? sortedMachines : primaryMachines
	);

	// Field mode ordering, search, and fold.
	const rankedFieldMachines = $derived(rankGoalMachines(sourceMachines, cap));
	const selectedField = $derived(
		rankedFieldMachines.find((m) => m.slug === value) ?? rankedFieldMachines[0]
	);
	const canPickField = $derived(rankedFieldMachines.length > 1);
	const showFieldSearch = $derived(rankedFieldMachines.length >= SEARCH_THRESHOLD);

	const filteredField = $derived.by(() => {
		const q = query.trim().toLowerCase();
		if (!q) return rankedFieldMachines;
		return rankedFieldMachines.filter((m) => {
			const name = (m.name || m.slug).toLowerCase();
			const repo = machineOptionRepo(m).toLowerCase();
			const state = machineStateLabel(m, wakingFor(m.slug)).toLowerCase();
			return (
				name.includes(q) ||
				m.slug.toLowerCase().includes(q) ||
				repo.includes(q) ||
				state.includes(q)
			);
		});
	});
	const primaryField = $derived(
		filteredField.filter((m) => !isMachineStopped(m) || m.slug === selectedField?.slug)
	);
	const stoppedField = $derived(
		filteredField.filter((m) => isMachineStopped(m) && m.slug !== selectedField?.slug)
	);
	const foldStoppedField = $derived(
		!query.trim() && primaryField.length > 0 && stoppedField.length >= STOPPED_FOLD_THRESHOLD
	);
	const visibleFieldOptions = $derived(
		foldStoppedField && !showStopped ? primaryField : [...primaryField, ...stoppedField]
	);

	const selectedWaking = $derived(selectedField ? wakingFor(selectedField.slug) : null);
	const selectedStateLabel = $derived(
		selectedField ? machineStateLabel(selectedField, selectedWaking) : ''
	);
	const selectedUnsupported = $derived(isGoalMachineUnsupported(selectedField?.slug, cap));
	const selectedRepo = $derived(selectedField ? machineOptionRepo(selectedField) : '');
	const selectedSubmit = $derived(
		goalMachineSubmitState(selectedField, { ...cap, wakingTier: selectedWaking })
	);

	function stateLabel(m: Machine): string {
		return machineStateLabel(m, wakingFor(m.slug), { includeRunning: true });
	}

	function fieldOptionState(m: Machine): string {
		if (isGoalMachineUnsupported(m.slug, cap)) return 'Update needed';
		return machineStateLabel(m, wakingFor(m.slug));
	}

	function fieldOptionTone(m: Machine): 'ice' | 'err' | 'warn' | 'muted' {
		if (isGoalMachineUnsupported(m.slug, cap)) return 'warn';
		if (m.state === 'error') return 'err';
		if (isMachineFrozen(m) && !wakingFor(m.slug)) return 'ice';
		return 'muted';
	}

	function canWake(m: Machine): boolean {
		return isMachineFrozen(m) || isMachinePaused(m) || m.state === 'stopped';
	}

	function chooseMachine(m: Machine): void {
		onClose?.();
		if (mode === 'sheet' && workspaceStore.mobileTab === 'inbox') {
			workspaceStore.mobileTab = 'chat';
		}
		void workspaceStore.selectMachine(m.slug, { preserveDraft });
	}

	async function wakeMachine(e: MouseEvent, m: Machine): Promise<void> {
		e.stopPropagation();
		if (wakingSlug) return;
		wakingSlug = m.slug;
		const isStopped = isMachineStopped(m);
		const words = machineWakeWords(m);
		try {
			const action = isStopped ? 'start' : 'wake';
			await workspaceStore.runLifecycle(m.slug, action);
			toast.success(`${m.slug} ${words.done.toLowerCase()}`);
			onClose?.();
		} catch (err) {
			toast.error(
				formatWorkspaceError(
					err,
					isStopped ? `Failed to start ${m.slug}` : `Failed to ${words.verb.toLowerCase()} ${m.slug}`
				)
			);
		} finally {
			wakingSlug = null;
		}
	}

	function openFieldMenu(): void {
		if (!canPickField) return;
		fieldOpen = true;
		query = '';
		const idx = visibleFieldOptions.findIndex((m) => m.slug === selectedField?.slug);
		activeIndex = idx >= 0 ? idx : 0;
		void tick().then(() => {
			if (showFieldSearch) searchEl?.focus();
			menuEl?.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
		});
	}

	function closeFieldMenu(refocusTrigger = false): void {
		if (!fieldOpen) return;
		fieldOpen = false;
		query = '';
		showStopped = false;
		if (refocusTrigger) {
			void tick().then(() => triggerEl?.focus());
		}
	}

	function toggleFieldMenu(): void {
		if (fieldOpen) closeFieldMenu(false);
		else openFieldMenu();
	}

	function selectFieldMachine(m: Machine): void {
		if (isGoalMachineUnsupported(m.slug, cap)) return;
		const prev = value;
		value = m.slug;
		closeFieldMenu(true);
		if (prev !== m.slug) {
			onChange?.(m.slug, prev);
		}
	}

	function moveFieldActive(delta: number): void {
		if (visibleFieldOptions.length === 0) return;
		let next = activeIndex;
		for (let step = 0; step < visibleFieldOptions.length; step++) {
			next = (next + delta + visibleFieldOptions.length) % visibleFieldOptions.length;
			if (!isGoalMachineUnsupported(visibleFieldOptions[next].slug, cap)) {
				activeIndex = next;
				return;
			}
		}
	}

	function handleFieldKeydown(e: KeyboardEvent): void {
		if (!fieldOpen) {
			if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
				if (canPickField) {
					e.preventDefault();
					openFieldMenu();
				}
			}
			return;
		}
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			closeFieldMenu(true);
			return;
		}
		if (e.key === 'ArrowDown') {
			e.preventDefault();
			moveFieldActive(1);
			return;
		}
		if (e.key === 'ArrowUp') {
			e.preventDefault();
			moveFieldActive(-1);
			return;
		}
		if (e.key === 'Home') {
			e.preventDefault();
			activeIndex = 0;
			return;
		}
		if (e.key === 'End') {
			e.preventDefault();
			activeIndex = Math.max(0, visibleFieldOptions.length - 1);
			return;
		}
		if (e.key === 'Enter') {
			const opt = visibleFieldOptions[activeIndex];
			if (opt && !isGoalMachineUnsupported(opt.slug, cap)) {
				e.preventDefault();
				e.stopPropagation();
				selectFieldMachine(opt);
			}
		}
	}

	$effect(() => {
		if (activeIndex >= visibleFieldOptions.length) {
			activeIndex = Math.max(0, visibleFieldOptions.length - 1);
		}
	});

	$effect(() => {
		if (mode === 'field') {
			if (!fieldOpen || typeof window === 'undefined') return;
			const onPointerDown = (e: PointerEvent) => {
				if (rootEl && !rootEl.contains(e.target as Node)) {
					closeFieldMenu(false);
				}
			};
			window.addEventListener('pointerdown', onPointerDown, true);
			return () => window.removeEventListener('pointerdown', onPointerDown, true);
		}
		if (!open || typeof window === 'undefined') return;
		const onCaptureKeyDown = (e: KeyboardEvent) => {
			if (e.key === 'Escape') {
				e.preventDefault();
				e.stopImmediatePropagation();
				onClose?.();
			}
		};
		window.addEventListener('keydown', onCaptureKeyDown, true);
		return () => {
			window.removeEventListener('keydown', onCaptureKeyDown, true);
		};
	});
</script>

{#snippet machineList(isSheet: boolean)}
	{#each visibleMachines as m (m.slug)}
		{@const active = m.slug === workspaceStore.activeMachineSlug}
		{@const frozen = isMachineFrozen(m)}
		<div
			class="ps-row ws-interactive"
			class:ps-row--sheet={isSheet}
			class:is-active={active}
			role="menuitemradio"
			aria-checked={active}
			tabindex="0"
			onclick={() => chooseMachine(m)}
			onkeydown={(e) => {
				if (e.key === 'Enter' || e.key === ' ') {
					e.preventDefault();
					chooseMachine(m);
				}
			}}
		>
			<MachineStatusGlyph machine={m} snowflakeSize={isSheet ? 14 : 12} class="ps-glyph" />
			{#if isSheet}
				<div class="ps-info">
					<span class="ps-slug ws-mono">{m.slug}</span>
					<span class="ps-state" class:is-asleep={frozen} class:is-err={m.state === 'error'}>
						<span>{stateLabel(m)}</span>
						{#if m.size}
							<span class="ps-state-sep" aria-hidden="true">·</span>
							<span class="ws-mono">{m.size}</span>
						{/if}
					</span>
				</div>
			{:else}
				<span class="ps-slug ws-mono">{m.slug}</span>
				<span class="ps-state" class:is-asleep={frozen} class:is-err={m.state === 'error'}>
					<span>{stateLabel(m)}</span>
					{#if m.size}
						<span class="ps-state-sep" aria-hidden="true">·</span>
						<span class="ws-mono">{m.size}</span>
					{/if}
				</span>
			{/if}
			{#if m.pending_approvals > 0}
				<span class="ps-warn ws-tabular">{m.pending_approvals}</span>
			{/if}
			{#if canWake(m)}
				{@const isStopped = isMachineStopped(m)}
				{@const wakeLabel =
					wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)
						? isStopped
							? 'Starting…'
							: frozen
								? 'Thawing…'
								: 'Resuming…'
						: isStopped
							? 'Start'
							: frozen
								? 'Thaw'
								: 'Resume'}
				{#if isSheet}
					<button
						type="button"
						class="ps-wake-hit ws-interactive"
						disabled={wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)}
						onclick={(e) => void wakeMachine(e, m)}
					>
						<span class="ps-wake-pill">{wakeLabel}</span>
					</button>
				{:else}
					<button
						type="button"
						class="ps-wake ws-interactive"
						disabled={wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)}
						onclick={(e) => void wakeMachine(e, m)}
					>
						{wakeLabel}
					</button>
				{/if}
			{:else if active}
				<span class="ps-check"><Icons name="check" size={isSheet ? 14 : 13} /></span>
			{/if}
		</div>
	{/each}
	{#if stoppedMachines.length > 0 && primaryMachines.length > 0}
		<button
			type="button"
			class="ps-stopped-toggle ws-interactive ws-tabular"
			class:ps-stopped-toggle--sheet={isSheet}
			aria-expanded={showStopped}
			onclick={() => {
				showStopped = !showStopped;
			}}
		>
			<Icons name={showStopped ? 'chevron-down' : 'chevron-right'} size={isSheet ? 13 : 12} />
			<span>{showStopped ? 'Hide stopped' : `Stopped (${stoppedMachines.length})`}</span>
		</button>
	{/if}
{/snippet}

{#if mode === 'field'}
	{#if selectedField}
		<div class="ps-field" bind:this={rootEl} data-testid={`${id}-picker`}>
			<label for={`${id}-trigger`} class="hk-field-label">{label}</label>
			<div class="ps-field-row">
				<button
					id={`${id}-trigger`}
					type="button"
					class="ps-field-trigger"
					class:is-open={fieldOpen}
					class:is-static={!canPickField}
					bind:this={triggerEl}
					disabled={!canPickField}
					aria-haspopup={canPickField ? 'listbox' : undefined}
					aria-expanded={canPickField ? fieldOpen : undefined}
					aria-controls={fieldOpen ? `${id}-listbox` : undefined}
					data-testid={`${id}-trigger`}
					onclick={toggleFieldMenu}
					onkeydown={handleFieldKeydown}
				>
					<span class="ps-field-lead">
						<MachineStatusGlyph machine={selectedField} snowflakeSize={13} />
						<span class="ps-field-name">{selectedField.name || selectedField.slug}</span>
						{#if !selectedStateLabel && !selectedUnsupported && selectedRepo}
							<span class="ps-field-repo hk-mono">{selectedRepo}</span>
						{/if}
					</span>
					<span class="ps-field-tail">
						{#if selectedUnsupported}
							<span class="ps-field-state is-warn">Update needed</span>
						{:else if selectedStateLabel}
							<span
								class="ps-field-state"
								class:is-ice={isMachineFrozen(selectedField) && !selectedWaking}
								class:is-err={selectedField.state === 'error'}
							>
								{selectedStateLabel}
							</span>
						{/if}
						{#if canPickField}
							<span class="ps-field-chevron" class:is-open={fieldOpen} aria-hidden="true">
								<Icons name="chevron-down" size={13} />
							</span>
						{/if}
					</span>
				</button>

				{#if selectedSubmit.reason === 'stopped' && onStartMachine}
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm ps-field-start"
						disabled={startingMachine}
						aria-busy={startingMachine ? 'true' : undefined}
						data-testid={`${id}-start-btn`}
						onclick={() => onStartMachine(selectedField.slug)}
					>
						{startingMachine ? 'Starting…' : 'Start machine'}
					</button>
				{/if}
			</div>

			{#if fieldOpen}
				<div
					id={`${id}-listbox`}
					class="ps-field-menu"
					role="listbox"
					tabindex="-1"
					aria-label={label}
					bind:this={menuEl}
					data-testid={`${id}-menu`}
					onkeydown={handleFieldKeydown}
				>
					{#if showFieldSearch}
						<div class="ps-field-search-wrap">
							<span class="ps-field-search-icon" aria-hidden="true">
								<Icons name="search" size={12} />
							</span>
							<input
								type="text"
								class="ps-field-search"
								placeholder="Filter machines…"
								aria-label="Filter machines"
								bind:this={searchEl}
								bind:value={query}
								data-testid={`${id}-search`}
								oninput={() => {
									activeIndex = 0;
								}}
							/>
							{#if query}
								<button
									type="button"
									class="ps-field-search-clear"
									aria-label="Clear filter"
									onclick={() => {
										query = '';
										activeIndex = 0;
										searchEl?.focus();
									}}
								>
									<Icons name="x" size={11} />
								</button>
							{/if}
						</div>
					{/if}

					{#if visibleFieldOptions.length === 0}
						<div class="ps-field-empty">No matching machines.</div>
					{:else}
						<div class="ps-field-list">
							{#each visibleFieldOptions as m, idx (m.slug)}
								{@const isSelected = m.slug === selectedField.slug}
								{@const unsupported = isGoalMachineUnsupported(m.slug, cap)}
								{@const stateText = fieldOptionState(m)}
								{@const tone = fieldOptionTone(m)}
								{@const repo = machineOptionRepo(m)}
								<button
									type="button"
									role="option"
									class="ps-field-opt"
									class:is-selected={isSelected}
									class:is-active={idx === activeIndex}
									class:is-disabled={unsupported}
									aria-selected={isSelected}
									aria-disabled={unsupported ? 'true' : undefined}
									disabled={unsupported}
									data-testid={`${id}-opt-${m.slug}`}
									onmouseenter={() => {
										if (!unsupported) activeIndex = idx;
									}}
									onclick={() => selectFieldMachine(m)}
								>
									<span class="ps-field-opt-check" aria-hidden="true">
										{#if isSelected}
											<Icons name="check" size={12} />
										{/if}
									</span>
									<span class="ps-field-opt-main">
										<span class="ps-field-opt-title">
											<MachineStatusGlyph machine={m} snowflakeSize={12} />
											<span class="ps-field-opt-name">{m.name || m.slug}</span>
										</span>
										{#if repo}
											<span class="ps-field-opt-repo hk-mono">{repo}</span>
										{/if}
									</span>
									{#if stateText}
										<span
											class="ps-field-opt-state"
											class:is-ice={tone === 'ice'}
											class:is-err={tone === 'err'}
											class:is-warn={tone === 'warn'}
										>
											{stateText}
										</span>
									{/if}
								</button>
							{/each}
						</div>

						{#if foldStoppedField}
							<button
								type="button"
								class="ps-field-stopped-toggle"
								data-testid={`${id}-stopped-toggle`}
								onclick={() => {
									showStopped = !showStopped;
								}}
							>
								<Icons name={showStopped ? 'chevron-down' : 'chevron-right'} size={11} />
								<span>{showStopped ? 'Hide stopped' : `Stopped (${stoppedField.length})`}</span>
							</button>
						{/if}
					{/if}
				</div>
			{/if}

			{#if selectedSubmit.notice && !(selectedSubmit.reason === 'stopped' && onStartMachine)}
				<p
					class="ps-field-note"
					class:is-err={selectedSubmit.reason === 'error'}
					class:is-warn={selectedSubmit.reason === 'unsupported'}
					data-testid={`${id}-note`}
				>
					{selectedSubmit.notice}
				</p>
			{/if}
		</div>
	{/if}
{:else if open}
	{#if mode === 'sheet'}
		<BottomSheet
			{open}
			title="Switch machine"
			closeAriaLabel="Close machine switcher"
			maxHeight="78dvh"
			onClose={() => onClose?.()}
		>
			<div class="ps-list" role="menu">
				{@render machineList(true)}
			</div>
			{#snippet footer()}
				<button
					type="button"
					class="ps-new-btn ps-new-btn--sheet ws-interactive"
					onclick={() => {
						onClose?.();
						workspaceStore.newMachineModalOpen = true;
					}}
				>
					<Icons name="plus" size={15} />
					<span>New machine</span>
				</button>
			{/snippet}
		</BottomSheet>
	{:else}
		<div class="ps-pop ws-scroll" role="menu" aria-label="Switch machine">
			<div class="ps-pop-head">Machines</div>
			{@render machineList(false)}
			<div class="ps-pop-div"></div>
			<button
				type="button"
				role="menuitem"
				class="ps-new-btn ws-interactive"
				onclick={() => {
					onClose?.();
					workspaceStore.newMachineModalOpen = true;
				}}
			>
				<Icons name="plus" size={13} />
				<span>New machine</span>
			</button>
		</div>
	{/if}
{/if}

<style>
	.ps-pop {
		position: absolute;
		top: calc(100% + 6px);
		left: 0;
		min-width: 300px;
		max-width: min(368px, calc(100vw - 24px));
		max-height: 340px;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 4px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		backdrop-filter: var(--ws-glass-blur);
		-webkit-backdrop-filter: var(--ws-glass-blur);
		box-shadow: var(--ws-pop-shadow);
		z-index: 65;
	}
	.ps-stopped-toggle {
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		min-height: 30px;
		padding: 4px 10px;
		margin-top: 2px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.ps-stopped-toggle--sheet {
		min-height: 40px;
		padding: 8px 12px;
		font-size: var(--ws-text-md);
	}
	@media (hover: hover) and (pointer: fine) {
		.ps-stopped-toggle:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink-2);
		}
	}

	.ps-pop-head {
		padding: 6px 8px 4px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.ps-pop-div {
		height: 1px;
		margin: 4px 0;
		background: var(--ws-border-soft);
	}

	.ps-new-btn {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		height: 32px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		text-align: left;
	}
	@media (hover: hover) and (pointer: fine) {
		.ps-new-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.ps-new-btn--sheet {
		height: 44px;
		padding: 0 12px;
		font-size: var(--ws-text-base);
	}

	.ps-list {
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 6px 8px;
	}

	.ps-row {
		display: flex;
		align-items: center;
		gap: 8px;
		min-height: 34px;
		padding: 4px 8px;
		border-radius: var(--ws-radius-sm);
		color: var(--hk-text);
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.ps-row:hover {
			background: var(--hk-hover);
		}
	}
	.ps-row.is-active {
		background: var(--ws-sheet-selected-bg, var(--ws-selected-row-bg));
		box-shadow: inset 0 0 0 1px var(--ws-sheet-selected-border, transparent);
	}

	.ps-row--sheet {
		min-height: 52px;
		padding: 6px 12px;
		gap: 10px;
	}

	.ps-info {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1;
	}

	.ps-slug {
		flex: 1 1 auto;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--hk-text);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ps-row--sheet .ps-slug {
		flex: 0 1 auto;
		font-size: var(--ws-text-base);
	}

	.ps-state {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		margin-left: auto;
		padding-left: 16px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		flex: none;
		white-space: nowrap;
	}
	.ps-state-sep {
		opacity: 0.7;
	}
	.ps-row--sheet .ps-state {
		margin-left: 0;
		padding-left: 0;
	}
	.ps-state.is-asleep {
		color: var(--ws-ink-3);
	}
	.ps-state.is-err {
		color: var(--hk-err);
	}

	.ps-warn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 18px;
		height: 18px;
		padding: 0 5px;
		border-radius: var(--ws-radius-pill);
		background: var(--hk-warn-wash);
		color: var(--hk-warn);
		font-size: var(--ws-text-xs);
		font-weight: 600;
		flex: none;
	}

	.ps-wake {
		height: 26px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-wake-pill-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.ps-wake:hover:not(:disabled) {
			border-color: var(--ws-border-strong);
			background: var(--ws-wake-pill-hover-bg);
		}
	}
	.ps-wake:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.ps-wake-hit {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		min-width: 44px;
		height: 44px;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		cursor: pointer;
		flex: none;
	}
	.ps-wake-hit:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.ps-wake-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 36px;
		padding: 0 14px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-wake-pill-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		font-weight: 500;
		transition:
			background-color var(--ws-dur-hover) var(--ws-ease),
			border-color var(--ws-dur-hover) var(--ws-ease);
	}
	@media (hover: hover) and (pointer: fine) {
		.ps-wake-hit:hover:not(:disabled) .ps-wake-pill {
			border-color: var(--ws-border-strong);
			background: var(--ws-wake-pill-hover-bg);
		}
	}
	.ps-wake-hit:active:not(:disabled) .ps-wake-pill {
		border-color: var(--ws-border-strong);
		background: var(--ws-wake-pill-hover-bg);
	}

	.ps-check {
		display: inline-flex;
		color: var(--ws-accent);
		flex: none;
	}

	/* Inline field mode inside forms (e.g. StartGoalDialog) */
	.ps-field {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
		min-width: 0;
	}
	.ps-field > .hk-field-label {
		margin-bottom: 0;
	}
	.ps-field-row {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-width: 0;
	}
	.ps-field-trigger {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.625rem;
		flex: 1 1 auto;
		min-width: 0;
		height: 2.25rem;
		padding: 0 0.625rem 0 0.75rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
		background: var(--hk-field);
		color: var(--hk-text);
		font: inherit;
		font-size: 0.875rem;
		text-align: left;
		cursor: pointer;
		transition:
			background-color var(--hk-dur-fast) var(--hk-ease),
			border-color var(--hk-dur-fast) var(--hk-ease);
	}
	.ps-field-trigger:hover:not(:disabled) {
		background: var(--hk-field-on);
	}
	.ps-field-trigger.is-open {
		border-color: var(--hk-border-strong);
		background: var(--hk-field);
	}
	.ps-field-trigger:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -1px;
	}
	.ps-field-trigger.is-static {
		cursor: default;
	}
	.ps-field-lead {
		display: inline-flex;
		align-items: center;
		gap: 0.45rem;
		min-width: 0;
		flex: 1 1 auto;
	}
	.ps-field-name {
		font-weight: 500;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ps-field-repo {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		min-width: 0;
	}
	.ps-field-tail {
		display: inline-flex;
		align-items: center;
		gap: 0.45rem;
		flex: 0 0 auto;
	}
	.ps-field-state {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
	.ps-field-state.is-ice {
		color: var(--hk-ice-ink);
	}
	.ps-field-state.is-err {
		color: var(--hk-err);
	}
	.ps-field-state.is-warn {
		color: var(--ws-status-approval);
	}
	.ps-field-chevron {
		display: inline-flex;
		align-items: center;
		color: var(--hk-text-3);
		transition: transform var(--hk-dur-fast) var(--hk-ease);
	}
	.ps-field-chevron.is-open {
		transform: rotate(180deg);
		color: var(--hk-text);
	}
	.ps-field-start {
		flex: 0 0 auto;
		height: 2.25rem;
		white-space: nowrap;
	}
	.ps-field-menu {
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
		overflow: hidden;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
	}
	.ps-field-search-wrap {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		padding: 0 0.75rem;
		height: 2.25rem;
		border-bottom: 1px solid var(--hk-border);
	}
	.ps-field-search-icon {
		display: inline-flex;
		color: var(--hk-text-3);
		flex: 0 0 auto;
	}
	.ps-field-search {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		outline: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.8125rem;
	}
	.ps-field-search::placeholder {
		color: var(--hk-text-3);
	}
	.ps-field-search-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0.15rem;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.ps-field-search-clear:hover {
		color: var(--hk-text);
	}
	.ps-field-list {
		display: flex;
		flex-direction: column;
		gap: 2px;
		max-height: 13rem;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
		padding: 0.3125rem;
	}
	/* Single calm highlight glides with pointer/keyboard focus; the selected row
	   keeps its crisp checkmark without painting a competing background slab. */
	.ps-field-opt {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
		padding: 0.4375rem 0.5rem;
		border: 0;
		border-radius: calc(var(--hk-radius-6) - 2px);
		background: transparent;
		color: var(--hk-text);
		text-align: left;
		cursor: pointer;
		transition: background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.ps-field-opt.is-active:not(:disabled) {
		background: var(--ws-selected-row-bg);
	}
	.ps-field-opt.is-disabled {
		opacity: 0.55;
		cursor: not-allowed;
	}
	.ps-field-opt-check {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 0.9375rem;
		height: 0.9375rem;
		flex: 0 0 auto;
		color: var(--hk-text);
	}
	.ps-field-opt-main {
		display: flex;
		flex-direction: column;
		gap: 0.0625rem;
		min-width: 0;
		flex: 1 1 auto;
	}
	.ps-field-opt-title {
		display: inline-flex;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
	}
	.ps-field-opt-name {
		font-size: 0.8125rem;
		font-weight: 500;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ps-field-opt-repo {
		font-size: 0.72rem;
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ps-field-opt-state {
		flex: 0 0 auto;
		font-size: 0.72rem;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
	.ps-field-opt-state.is-ice {
		color: var(--hk-ice-ink);
	}
	.ps-field-opt-state.is-err {
		color: var(--hk-err);
	}
	.ps-field-opt-state.is-warn {
		color: var(--ws-status-approval);
	}
	.ps-field-stopped-toggle {
		display: flex;
		align-items: center;
		gap: 0.35rem;
		width: 100%;
		padding: 0.45rem 0.75rem;
		border: 0;
		border-top: 1px solid var(--hk-border);
		background: transparent;
		color: var(--hk-text-3);
		font: inherit;
		font-size: 0.75rem;
		font-weight: 500;
		cursor: pointer;
		text-align: left;
	}
	.ps-field-stopped-toggle:hover {
		color: var(--hk-text);
	}
	.ps-field-empty {
		padding: 0.75rem 0.5rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		text-align: center;
	}
	.ps-field-note {
		margin: 0;
		font-size: 0.75rem;
		line-height: 1.4;
		color: var(--hk-text-3);
	}
	.ps-field-note.is-err {
		color: var(--hk-err);
	}
	.ps-field-note.is-warn {
		color: var(--ws-status-approval);
	}
	@media (max-width: 639.98px) {
		.ps-field-repo {
			display: none;
		}
		.ps-field-row {
			flex-wrap: wrap;
		}
		.ps-field-start {
			width: 100%;
		}
	}
</style>
