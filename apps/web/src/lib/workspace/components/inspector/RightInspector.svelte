<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import DeskBenchBar from './DeskBenchBar.svelte';
	import FileInspector from './FileInspector.svelte';
	import { getGitCommitShow, getGoalChanges } from '$lib/workspace/api';
	import AgentCanvas from '../canvas/AgentCanvas.svelte';
	import GoalCommit from '../goal/GoalCommit.svelte';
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
	// A step's proof that is a commit (goal/GoalPage.svelte). With none held, the pane has nothing to show.
	const commit = $derived(rawMode === 'commit' ? workspaceStore.commitProof : null);
	$effect(() => {
		if (rawMode === 'commit' && !workspaceStore.commitProof) workspaceStore.inspectorMode = null;
	});
	// A worker thread opened in the balanced side split (single-click from goal/rail).
	const sideThread = $derived(rawMode === 'thread' ? workspaceStore.sideThread : null);
	$effect(() => {
		if (rawMode === 'thread' && !workspaceStore.sideThread) workspaceStore.inspectorMode = null;
	});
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
		class:is-machine={!isPreview && !isBrowser && !isFile && !commit && !sideThread}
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
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{:else if isBrowser}
				<MachineBrowserView
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{:else if sideThread}
				{@const st = sideThread}
				{#key `${st.machine}:${st.threadId}`}
					<AgentCanvas
						threadTarget={st}
						pane="split"
						fullWidth={isFullWidth}
						onOpenFull={() => workspaceStore.promoteSideThread()}
						onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
						onClose={showClose && !isMobile ? () => workspaceStore.closeSideThread() : undefined}
					/>
				{/key}
			{:else if commit}
				{@const c = commit}
				{#key `${c.machine}:${c.goalLead ?? ''}:${c.sha}:${c.worktree ?? ''}`}
					<GoalCommit
						sha={c.sha}
						all={!!c.goalLead}
						nowMs={workspaceStore.nowMs}
						load={() =>
							c.goalLead
								? getGoalChanges(c.machine, c.goalLead)
								: getGitCommitShow(c.machine, { sha: c.sha, worktree: c.worktree })}
						{isMobile}
						fullWidth={isFullWidth}
						onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
						onClose={showClose && !isMobile ? closeInspector : undefined}
						onOpenThread={() => void workspaceStore.selectThread(c.machine, c.threadId)}
					/>
				{/key}
			{:else}
				<MachineInspector
					fullWidth={isFullWidth}
					onToggleFullWidth={showClose && !isMobile ? toggleFullWidth : undefined}
					onClose={showClose && !isMobile ? closeInspector : undefined}
				/>
			{/if}
		</div>
		{#if !isMobile}
			<DeskBenchBar />
		{/if}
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
