<script lang="ts">
	// Settings' tabs (DECISIONS I-841, I-1322, round 2): General, Notifications,
	// Secrets, API tokens and Nix (formerly machine.nix, still at /settings/machine-nix).
	// All five labels fit on one 390px phone row without clipping. The frame is
	// the list width for every tab, so the head never moves; a tab whose body is
	// a form or a short list caps itself with hk-col-form (system.md "Widths").
	import type { Snippet } from 'svelte';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import PageShell from '$lib/components/PageShell.svelte';
	import { projectsStore } from '$lib/projects.svelte';
	import { onMount } from 'svelte';

	let { children }: { children: Snippet } = $props();

	const machineNix = resolve('/settings/machine-nix');
	const allTabs = [
		{ href: resolve('/settings'), label: 'General' },
		{ href: resolve('/settings/notifications'), label: 'Notifications' },
		{ href: resolve('/settings/secrets'), label: 'Secrets' },
		{ href: resolve('/settings/tokens'), label: 'API tokens' },
		{ href: machineNix, label: 'Nix' }
	];
	/** A project from before I-1462 has no guest_runtime and is a Nix one. */
	let hasNix = $derived(!!projectsStore.list?.some((p) => (p.guest_runtime ?? 'nix') === 'nix'));
	let tabs = $derived(
		allTabs.filter((t) => t.href !== machineNix || hasNix || page.url.pathname === machineNix)
	);
	const current = (href: string) => page.url.pathname === href;
	onMount(() => {
		void projectsStore.refresh(30_000);
	});
</script>

{#snippet nav()}
	<nav aria-label="Settings" class="hk-tabs settings-tabs">
		{#each tabs as tab (tab.href)}
			<!-- eslint-disable svelte/no-navigation-without-resolve -- tab.href is built with resolve() above -->
			<a href={tab.href} aria-current={current(tab.href) ? 'page' : undefined}>{tab.label}</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		{/each}
	</nav>
{/snippet}

<PageShell title="Settings" width="list" tabs={nav}>
	<div class="settings">
		{@render children()}
	</div>
</PageShell>

<style>
	/* Fit all 5 tabs on a 390px phone cleanly without mid-word clipping. */
	@media (max-width: 479.98px) {
		.settings-tabs {
			gap: 0.875rem;
		}
	}
</style>
