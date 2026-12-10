<script lang="ts">
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { MobileTab } from '$lib/workspace/types';
	import Icons, { type IconName } from './Icons.svelte';

	let needsYouCount = $derived(workspaceStore.needsYouCount);
	let activeWorking = $derived(workspaceStore.activeThread?.status === 'working');

	interface NavItem {
		id: MobileTab;
		label: string;
		icon: IconName;
	}

	const ITEMS: readonly NavItem[] = [
		{ id: 'inbox', label: 'Inbox', icon: 'inbox' },
		{ id: 'chat', label: 'Chat', icon: 'message' },
		{ id: 'preview', label: 'Preview', icon: 'globe' },
		{ id: 'project', label: 'Machine', icon: 'cpu' }
	];

	function selectTab(tab: MobileTab): void {
		workspaceStore.mobileTab = tab;
	}
</script>

<nav class="mobile-nav" aria-label="Workspace navigation">
	{#each ITEMS as item (item.id)}
		{@const active = workspaceStore.mobileTab === item.id}
		<button
			type="button"
			class="mobile-nav-btn ws-interactive"
			class:is-active={active}
			aria-current={active ? 'page' : undefined}
			onclick={() => selectTab(item.id)}
		>
			<span class="nav-icon-wrap">
				<Icons name={item.icon} size={18} />
				{#if item.id === 'inbox' && needsYouCount > 0}
					<span class="nav-badge nav-badge--warn ws-tabular">{needsYouCount}</span>
				{:else if item.id === 'chat' && activeWorking}
					<span class="nav-dot-live" aria-hidden="true"></span>
				{/if}
			</span>
			<span class="nav-label">{item.label}</span>
		</button>
	{/each}
</nav>

<style>
	.mobile-nav {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		align-items: stretch;
		height: calc(var(--ws-mobile-nav-h, 56px) + env(safe-area-inset-bottom));
		padding-bottom: env(safe-area-inset-bottom);
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-rail-bg);
		flex: none;
		z-index: 30;
	}

	.mobile-nav-btn {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 3px;
		min-width: 44px;
		min-height: 48px;
		padding: 6px 4px;
		border: 0;
		background: transparent;
		color: var(--hk-text-3);
		font: inherit;
		cursor: pointer;
	}
	.mobile-nav-btn:hover {
		color: var(--hk-text-2);
	}
	.mobile-nav-btn.is-active {
		color: var(--hk-text);
	}

	.nav-icon-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 22px;
	}

	.nav-label {
		font-size: var(--ws-text-xs);
		line-height: 14px;
		font-weight: 500;
	}

	.nav-badge {
		position: absolute;
		top: -4px;
		right: -10px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 17px;
		height: 17px;
		padding: 0 5px;
		border-radius: var(--ws-radius-pill);
		font-size: var(--ws-text-xs);
		font-weight: 700;
		line-height: 1;
	}

	.nav-badge--warn {
		background: var(--ws-badge-warn-bg);
		color: var(--ws-badge-warn-ink);
		border: 1px solid var(--ws-badge-warn-border);
	}

	.nav-dot-live {
		position: absolute;
		top: -1px;
		right: -3px;
		width: 7px;
		height: 7px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink);
		box-shadow: 0 0 0 2px var(--ws-active-halo);
		animation: ws-pulse 1.8s ease-in-out infinite;
	}
</style>
