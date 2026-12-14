<script lang="ts">
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { PROJECT_TABS, tabOf, type ProjectTab } from './project/tabs';

	// A project's tabs on the title's hairline rule:
	// - Desktop / tablet (>= 640px): all seven tabs in one horizontal row.
	// - Phone (< 640px): four primary tabs (Overview, Triggers, Events, Usage)
	//   plus a compact "More" popover holding Browser, Snapshots and Config.
	//   When an overflow tab is current, the trigger shows its name with the
	//   active underline. Zero horizontal clipping at 390px.
	let { id }: { id: string } = $props();

	const PHONE_PRIMARY = new Set<ProjectTab>(['Overview', 'Triggers', 'Events', 'Usage']);
	const overflowTabs = PROJECT_TABS.filter(([label]) => !PHONE_PRIMARY.has(label));

	let base = $derived(resolve('/projects/[id]', { id }));
	let current = $derived(tabOf(page.url.pathname, id));
	let currentOverflow = $derived(overflowTabs.find(([label]) => label === current)?.[0]);

	const menuId = $props.id();
	let moreOpen = $state(false);
	let moreWrap: HTMLElement | undefined = $state();

	let lastPath = page.url.pathname;
	$effect(() => {
		const p = page.url.pathname;
		if (p !== lastPath) {
			lastPath = p;
			moreOpen = false;
		}
	});
</script>

<svelte:window
	onpointerdown={(e) => {
		if (moreOpen && moreWrap && !moreWrap.contains(e.target as Node)) moreOpen = false;
	}}
	onkeydown={(e) => {
		if (moreOpen && e.key === 'Escape') moreOpen = false;
	}}
/>

<nav aria-label="Project" class="hk-tabs project-tabs">
	{#each PROJECT_TABS as [label, path] (label)}
		<!-- eslint-disable svelte/no-navigation-without-resolve -- base is built with resolve() above -->
		<a
			href={base + path}
			class:tab-overflow={!PHONE_PRIMARY.has(label)}
			aria-current={current === label ? 'page' : undefined}>{label}</a
		>
		<!-- eslint-enable svelte/no-navigation-without-resolve -->
	{/each}

	<div class="more-wrap" bind:this={moreWrap}>
		<button
			type="button"
			class="more-btn"
			class:more-btn--active={!!currentOverflow}
			aria-haspopup="menu"
			aria-expanded={moreOpen}
			aria-controls={menuId}
			onclick={() => (moreOpen = !moreOpen)}
		>
			<span>{currentOverflow ?? 'More'}</span>
			<svg
				viewBox="0 0 16 16"
				width="12"
				height="12"
				class="more-chev"
				class:more-chev--open={moreOpen}
				fill="none"
				stroke="currentColor"
				stroke-width="1.6"
				stroke-linecap="round"
				stroke-linejoin="round"
				aria-hidden="true"
			>
				<path d="M4 6l4 4 4-4" />
			</svg>
		</button>
		{#if moreOpen}
			<div id={menuId} class="more-menu">
				{#each overflowTabs as [label, path] (label)}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- base is built with resolve() above -->
					<a
						href={base + path}
						class="more-item"
						aria-current={current === label ? 'page' : undefined}
						onclick={() => (moreOpen = false)}>{label}</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/each}
			</div>
		{/if}
	</div>
</nav>

<style>
	.more-wrap {
		display: none;
	}

	@media (max-width: 639.98px) {
		.project-tabs {
			gap: 0.875rem;
			overflow: visible;
			mask-image: none !important;
		}
		.project-tabs > a {
			font-size: 0.8125rem;
		}
		.tab-overflow {
			display: none !important;
		}
		.more-wrap {
			position: relative;
			display: inline-flex;
			align-items: stretch;
			flex: none;
			margin-left: auto;
		}
		.more-btn {
			position: relative;
			display: inline-flex;
			align-items: center;
			gap: 0.25rem;
			height: 2.375rem;
			margin-bottom: -1px;
			padding: 0;
			border: 0;
			border-bottom: 1.5px solid transparent;
			background: transparent;
			font: inherit;
			font-size: 0.8125rem;
			color: var(--hk-text-2);
			white-space: nowrap;
			cursor: pointer;
			transition:
				color var(--hk-dur-fast) var(--hk-ease),
				border-color var(--hk-dur-fast) var(--hk-ease);
		}
		.more-btn::before {
			content: '';
			position: absolute;
			inset: -3px -6px;
		}
		.more-btn:hover {
			color: var(--hk-text);
		}
		.more-btn--active {
			color: var(--hk-text);
			font-weight: 500;
			border-bottom-color: var(--hk-text);
		}
		.more-chev {
			color: var(--hk-text-3);
			transition: transform var(--hk-dur-fast) var(--hk-ease);
		}
		.more-chev--open {
			transform: rotate(180deg);
		}
		.more-menu {
			position: absolute;
			top: calc(100% + 0.375rem);
			right: 0;
			z-index: 40;
			min-width: 9.5rem;
			padding: 0.3125rem;
			border: 1px solid var(--hk-border);
			border-radius: var(--hk-radius);
			background: var(--hk-surface);
			box-shadow: var(--hk-shadow-pop);
			display: flex;
			flex-direction: column;
			gap: 0.0625rem;
		}
		.more-item {
			display: flex;
			align-items: center;
			height: 2.25rem;
			padding: 0 0.625rem;
			border-radius: var(--hk-radius-6);
			font-size: 0.875rem;
			color: var(--hk-text-2);
			text-decoration: none;
		}
		.more-item:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
		.more-item[aria-current='page'] {
			background: var(--hk-surface-2);
			color: var(--hk-text);
			font-weight: 500;
		}
	}
</style>
