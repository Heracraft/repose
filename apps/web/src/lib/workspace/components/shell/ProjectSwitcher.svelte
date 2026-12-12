<script lang="ts">
	import { toast } from 'svelte-sonner';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Machine } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let {
		open = false,
		mode = 'popover',
		preserveDraft = false,
		onClose
	}: {
		open: boolean;
		mode?: 'popover' | 'sheet';
		preserveDraft?: boolean;
		onClose: () => void;
	} = $props();

	let wakingSlug = $state<string | null>(null);

	function isFrozen(m: Machine): boolean {
		return m.state === 'running' && m.resting?.tier === 'frozen';
	}

	function isPaused(m: Machine): boolean {
		return m.state === 'running' && m.resting?.tier === 'paused';
	}

	function machineRank(m: Machine): number {
		if (m.state === 'running' && !m.resting) return 0;
		if (m.state === 'error') return 1;
		if (m.state !== 'stopped' && m.state !== 'destroyed' && !isPaused(m) && !isFrozen(m)) return 2;
		if (isPaused(m) || isFrozen(m)) return 3;
		return 4;
	}

	let sortedMachines = $derived(
		[...workspaceStore.machines].sort((a, b) => machineRank(a) - machineRank(b))
	);

	function stateLabel(m: Machine): string {
		if (isFrozen(m)) return 'Frozen';
		if (isPaused(m)) return 'Paused';
		if (m.state === 'running') return 'Running';
		if (m.state === 'stopped' || m.state === 'destroyed') return 'Stopped';
		if (m.state === 'error') return 'Error';
		return 'Starting';
	}

	function canWake(m: Machine): boolean {
		return isFrozen(m) || isPaused(m) || m.state === 'stopped';
	}

	function chooseMachine(m: Machine): void {
		onClose();
		if (mode === 'sheet' && workspaceStore.mobileTab === 'inbox') {
			workspaceStore.mobileTab = 'chat';
		}
		void workspaceStore.selectMachine(m.slug, { preserveDraft });
	}

	async function wakeMachine(e: MouseEvent, m: Machine): Promise<void> {
		e.stopPropagation();
		if (wakingSlug) return;
		wakingSlug = m.slug;
		const isStopped = m.state === 'stopped' || m.state === 'destroyed';
		try {
			const action = isStopped ? 'start' : 'wake';
			await workspaceStore.runLifecycle(m.slug, action);
			toast.success(isStopped ? `${m.slug} started` : `${m.slug} is awake`);
		} catch (err) {
			toast.error(
				err instanceof Error
					? err.message
					: isStopped
						? `Failed to start ${m.slug}`
						: `Failed to wake ${m.slug}`
			);
		} finally {
			wakingSlug = null;
		}
	}

	function handleKeyDown(e: KeyboardEvent): void {
		if (open && e.key === 'Escape') {
			e.preventDefault();
			onClose();
		}
	}
</script>

<svelte:window onkeydown={handleKeyDown} />

{#if open}
	{#if mode === 'sheet'}
		<button
			type="button"
			class="ps-scrim"
			aria-label="Close machine switcher"
			onclick={onClose}
		></button>
		<div class="ps-sheet" role="dialog" aria-label="Switch machine">
			<div class="ps-sheet-handle" aria-hidden="true"></div>
			<div class="ps-sheet-head">
				<span class="ps-title">Switch machine</span>
				<button type="button" class="ps-close ws-interactive" aria-label="Close" onclick={onClose}>
					<Icons name="x" size={16} />
				</button>
			</div>
			<div class="ps-list ws-scroll" role="menu">
				{#each sortedMachines as m (m.slug)}
					{@const active = m.slug === workspaceStore.activeMachineSlug}
					{@const frozen = isFrozen(m)}
					{@const paused = isPaused(m)}
					<div
						class="ps-row ps-row--sheet ws-interactive"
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
						<span class="ps-glyph" aria-hidden="true">
							{#if frozen}
								<span class="ps-ice"><Snowflake size={14} /></span>
							{:else if paused}
								<span class="ws-dot-paused"></span>
							{:else if m.state === 'stopped' || m.state === 'destroyed'}
								<span class="ws-dot-stopped"></span>
							{:else if m.state === 'error'}
								<span class="ws-dot-err"></span>
							{:else if m.state === 'running'}
								<span class="ws-dot-ok"></span>
							{:else}
								<span class="ws-dot-paused"></span>
							{/if}
						</span>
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
						{#if m.pending_approvals > 0}
							<span class="ps-warn ws-tabular">{m.pending_approvals}</span>
						{/if}
						{#if canWake(m)}
							{@const isStopped = m.state === 'stopped' || m.state === 'destroyed'}
							<button
								type="button"
								class="ps-wake-hit ws-interactive"
								disabled={wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)}
								onclick={(e) => void wakeMachine(e, m)}
							>
								<span class="ps-wake-pill">
									{wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)
										? isStopped
											? 'Starting…'
											: frozen
												? 'Thawing…'
												: 'Waking…'
										: isStopped
											? 'Start'
											: 'Wake'}
								</span>
							</button>
						{:else if active}
							<span class="ps-check"><Icons name="check" size={14} /></span>
						{/if}
					</div>
				{/each}
			</div>
			<div class="ps-sheet-foot">
				<button
					type="button"
					class="ps-new-btn ps-new-btn--sheet ws-interactive"
					onclick={() => {
						onClose();
						workspaceStore.newMachineModalOpen = true;
					}}
				>
					<Icons name="plus" size={15} />
					<span>New machine</span>
				</button>
			</div>
		</div>
	{:else}
		<div class="ps-pop ws-scroll" role="menu" aria-label="Switch machine">
			<div class="ps-pop-head">Machines</div>
			{#each sortedMachines as m (m.slug)}
				{@const active = m.slug === workspaceStore.activeMachineSlug}
				{@const frozen = isFrozen(m)}
				{@const paused = isPaused(m)}
				<div
					class="ps-row ws-interactive"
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
					<span class="ps-glyph" aria-hidden="true">
						{#if frozen}
							<span class="ps-ice"><Snowflake size={12} /></span>
						{:else if paused}
							<span class="ws-dot-paused"></span>
						{:else if m.state === 'stopped' || m.state === 'destroyed'}
							<span class="ws-dot-stopped"></span>
						{:else if m.state === 'error'}
							<span class="ws-dot-err"></span>
						{:else if m.state === 'running'}
							<span class="ws-dot-ok"></span>
						{:else}
							<span class="ws-dot-paused"></span>
						{/if}
					</span>
					<span class="ps-slug ws-mono">{m.slug}</span>
					<span class="ps-state" class:is-asleep={frozen} class:is-err={m.state === 'error'}>
						<span>{stateLabel(m)}</span>
						{#if m.size}
							<span class="ps-state-sep" aria-hidden="true">·</span>
							<span class="ws-mono">{m.size}</span>
						{/if}
					</span>
					{#if m.pending_approvals > 0}
						<span class="ps-warn ws-tabular">{m.pending_approvals}</span>
					{/if}
					{#if canWake(m)}
						{@const isStopped = m.state === 'stopped' || m.state === 'destroyed'}
						<button
							type="button"
							class="ps-wake ws-interactive"
							disabled={wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)}
							onclick={(e) => void wakeMachine(e, m)}
						>
							{wakingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)
								? isStopped
									? 'Starting…'
									: frozen
										? 'Thawing…'
										: 'Waking…'
								: isStopped
									? 'Start'
									: 'Wake'}
						</button>
					{:else if active}
						<span class="ps-check"><Icons name="check" size={13} /></span>
					{/if}
				</div>
			{/each}
			<div class="ps-pop-div"></div>
			<button
				type="button"
				role="menuitem"
				class="ps-new-btn ws-interactive"
				onclick={() => {
					onClose();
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
		min-width: 344px;
		max-width: 384px;
		max-height: 340px;
		overflow-y: auto;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 65;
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

	.ps-sheet-foot {
		padding: 8px 12px 0;
		border-top: 1px solid var(--ws-border-soft);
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
	.ps-new-btn:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.ps-new-btn--sheet {
		height: 44px;
		padding: 0 12px;
		font-size: var(--ws-text-base);
	}

	.ps-scrim {
		position: fixed;
		inset: 0;
		z-index: 115;
		border: 0;
		background: var(--ws-modal-scrim);
		cursor: default;
	}

	.ps-sheet {
		position: fixed;
		left: 0;
		right: 0;
		bottom: 0;
		z-index: 120;
		display: flex;
		flex-direction: column;
		max-height: 75dvh;
		padding-bottom: calc(20px + env(safe-area-inset-bottom));
		border-top: 1px solid var(--ws-border-soft);
		border-radius: 16px 16px 0 0;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
	}

	.ps-sheet-handle {
		width: 36px;
		height: 4px;
		margin: 8px auto 2px;
		border-radius: var(--ws-radius-pill);
		background: var(--hk-border-strong);
	}

	.ps-sheet-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 4px 12px 8px 16px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ps-title {
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--hk-text);
	}

	.ps-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 44px;
		height: 44px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		cursor: pointer;
	}
	.ps-close:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ps-list {
		overflow-y: auto;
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
	.ps-row:hover {
		background: var(--hk-hover);
	}
	.ps-row.is-active {
		background: var(--ws-selected-row-bg);
	}

	.ps-row--sheet {
		min-height: 52px;
		padding: 6px 12px;
		gap: 10px;
	}

	.ps-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		flex: none;
	}

	.ps-ice {
		display: inline-flex;
		color: var(--ws-ink-2);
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
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}
	.ps-wake:hover:not(:disabled) {
		border-color: var(--ws-border-strong);
		background: var(--ws-hover-canvas);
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
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		font-weight: 500;
		transition:
			background-color var(--ws-dur-hover) var(--ws-ease),
			border-color var(--ws-dur-hover) var(--ws-ease);
	}
	.ps-wake-hit:hover:not(:disabled) .ps-wake-pill,
	.ps-wake-hit:active:not(:disabled) .ps-wake-pill {
		border-color: var(--ws-border-strong);
		background: var(--ws-hover-canvas);
	}

	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .ps-wake,
		:global(:root:not(.light):not([data-theme='light'])) .ps-wake-pill {
			background: rgba(255, 255, 255, 0.08);
		}
		:global(:root:not(.light):not([data-theme='light'])) .ps-wake:hover:not(:disabled),
		:global(:root:not(.light):not([data-theme='light']))
			.ps-wake-hit:hover:not(:disabled)
			.ps-wake-pill {
			background: rgba(255, 255, 255, 0.13);
		}
	}

	:global(:root[data-theme='dark']) .ps-wake,
	:global(:root.dark) .ps-wake,
	:global(:root[data-theme='dark']) .ps-wake-pill,
	:global(:root.dark) .ps-wake-pill {
		background: rgba(255, 255, 255, 0.08);
	}
	:global(:root[data-theme='dark']) .ps-wake:hover:not(:disabled),
	:global(:root.dark) .ps-wake:hover:not(:disabled),
	:global(:root[data-theme='dark']) .ps-wake-hit:hover:not(:disabled) .ps-wake-pill,
	:global(:root.dark) .ps-wake-hit:hover:not(:disabled) .ps-wake-pill {
		background: rgba(255, 255, 255, 0.13);
	}

	.ps-check {
		display: inline-flex;
		color: var(--ws-accent);
		flex: none;
	}
</style>
