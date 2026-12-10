<script lang="ts">
	import '$lib/workspace/workspace.css';
	import { onMount, untrack } from 'svelte';
	import { afterNavigate, replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { bindWorkspaceShortcuts } from '$lib/workspace/shortcuts';
	import { normalizeInspectorMode } from '$lib/workspace/types';
	import WorkspaceShell from '$lib/workspace/components/shell/WorkspaceShell.svelte';

	let { children } = $props();

	let routerReady = $state(false);
	let lastWrittenUrl = '';

	onMount(() => {
		const initialMachine = page.params.machine || undefined;
		const initialThread = page.url.searchParams.get('thread') || undefined;
		const initialInspector = normalizeInspectorMode(page.url.searchParams.get('inspector'));

		lastWrittenUrl = `${window.location.pathname}${window.location.search}`;
		routerReady = true;

		void workspaceStore.init({
			machine: initialMachine,
			threadId: initialThread,
			inspector: initialInspector
		});

		const unbindShortcuts = bindWorkspaceShortcuts();

		return () => {
			unbindShortcuts();
			workspaceStore.dispose();
		};
	});

	// Sync external browser history navigation (Back/Forward or explicit route links)
	// into the store. Never reacts to store mutations, preventing snap-back loops.
	afterNavigate((nav) => {
		routerReady = true;
		if (!workspaceStore.initialized) return;
		if (nav.type !== 'popstate' && nav.type !== 'link') return;

		const url = nav.to?.url;
		if (!url) return;
		const currentUrl = `${url.pathname}${url.search}`;
		if (currentUrl === lastWrittenUrl) return;

		const machine = nav.to?.params?.machine || undefined;
		const threadId = url.searchParams.get('thread') || undefined;
		const inspector = normalizeInspectorMode(url.searchParams.get('inspector'));
		lastWrittenUrl = currentUrl;

		if (machine || threadId || inspector) {
			void workspaceStore.syncFromUrl({ machine, threadId, inspector });
		}
	});

	// Reflect store navigation into the browser URL via SvelteKit's replaceState.
	$effect(() => {
		if (!routerReady || !workspaceStore.initialized || typeof window === 'undefined') return;
		const slug = workspaceStore.activeMachineSlug;
		// Track reactive URL ingredients explicitly.
		void workspaceStore.activeThreadId;
		void workspaceStore.draftNewThread;
		void workspaceStore.inspectorMode;
		if (!slug) return;

		untrack(() => {
			const query = workspaceStore.buildUrlQuery();
			const targetPath = resolve('/(workspace)/workspace/[machine]', { machine: slug });
			const target = `${targetPath}${query}`;
			const current = `${window.location.pathname}${window.location.search}`;
			if (target !== current && target !== lastWrittenUrl) {
				lastWrittenUrl = target;
				// eslint-disable-next-line svelte/no-navigation-without-resolve -- targetPath comes directly from resolve() above
				replaceState(target, page.state);
			}
		});
	});
</script>

<div class="hk ws-root">
	<main id="main" tabindex="-1" class="ws-app-main">
		<WorkspaceShell>
			{@render children()}
		</WorkspaceShell>
	</main>
</div>

<style>
	.ws-app-main {
		width: 100%;
		height: 100%;
		overflow: hidden;
	}
</style>
