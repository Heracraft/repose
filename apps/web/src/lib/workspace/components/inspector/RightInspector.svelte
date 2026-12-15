<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import FileInspector from './FileInspector.svelte';
	import MachineBrowserView from './MachineBrowserView.svelte';
	import MachineInspector from './MachineInspector.svelte';
	import PreviewInspector from './PreviewInspector.svelte';

	let { showClose = true }: { showClose?: boolean } = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const isMobile = $derived(mobileQuery.current);

	const rawMode = $derived(workspaceStore.inspectorMode ?? 'machine');
	const isFullWidth = $derived(!isMobile && workspaceStore.inspectorFullWidth);

	const isPreview = $derived(rawMode === 'preview');
	const isBrowser = $derived(rawMode === 'browser');
	const isFile = $derived(rawMode === 'file');
	const isDiff = $derived(workspaceStore.inspectorMode === 'diff');

	// Diff inspector is intentionally hidden from workspace chrome; close quietly if ever triggered.
	$effect(() => {
		if (workspaceStore.inspectorMode === 'diff') {
			workspaceStore.inspectorMode = null;
		}
	});

	function closeInspector(): void {
		if (isFile) {
			workspaceStore.closeFileViewer();
		} else {
			workspaceStore.inspectorMode = null;
		}
	}

	function toggleFullWidth(): void {
		workspaceStore.toggleInspectorFullWidth();
	}
</script>

{#if !isDiff}
	<aside
		class="ws-inspector"
		class:is-full={isFullWidth}
		class:is-machine={!isPreview && !isBrowser && !isFile}
		aria-label="Workspace inspector"
		data-inspector-mode={rawMode}
	>
		<div class="ws-inspector-body">
			{#if isFile}
				<FileInspector
					{isMobile}
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{:else if isPreview}
				<PreviewInspector
					showMobileSwitcher={false}
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{:else if isBrowser}
				<MachineBrowserView
					showMobileSwitcher={false}
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{:else}
				<MachineInspector
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{/if}
		</div>
	</aside>
{/if}

<style>
	.ws-inspector {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		height: 100%;
		width: 100%;
		box-sizing: border-box;
		min-width: 0;
		min-height: 0;
		background: var(--ws-canvas-bg);
		border-left: 1px solid var(--ws-hairline);
		overflow: hidden;
	}

	.ws-inspector.is-machine {
		background: var(--ws-rail-bg);
	}

	.ws-inspector.is-full {
		border-left: 0;
	}

	@media (max-width: 767.98px) {
		.ws-inspector,
		.ws-inspector.is-machine {
			border-left: 0;
			background: var(--ws-canvas-bg);
		}
	}

	.ws-inspector-body {
		flex: 1 1 auto;
		height: 100%;
		min-height: 0;
		min-width: 0;
		display: flex;
		flex-direction: column;
		overflow: hidden;
	}
</style>
