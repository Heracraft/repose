<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import DiffInspector from './DiffInspector.svelte';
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
	const isDiff = $derived(rawMode === 'diff');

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

<aside
	class="ws-inspector"
	class:is-full={isFullWidth}
	class:is-machine={!isPreview && !isBrowser && !isFile && !isDiff}
	aria-label="Workspace inspector"
	data-inspector-mode={rawMode}
>
	<div class="ws-inspector-body">
		{#if isDiff}
			<DiffInspector onClose={showClose && !isMobile ? closeInspector : undefined} />
		{:else if isFile}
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
		border-left: 1px solid var(--ws-border-soft);
		overflow: hidden;
	}

	.ws-inspector.is-full {
		border-left: 0;
	}

	@media (max-width: 767.98px) {
		.ws-inspector {
			border-left: 0;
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
