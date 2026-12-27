<script lang="ts">
	import { page } from '$app/state';
	import { workspaceStore } from '$lib/workspace/store.svelte';

	let titleText = $derived.by(() => {
		const machine = workspaceStore.activeMachineSlug || page.params.machine;
		if (workspaceStore.goalListOpen) {
			return machine ? `Goals · ${machine} · repose` : 'Goals · repose';
		}
		if (workspaceStore.draftNewThread) {
			return machine ? `New task · ${machine} · repose` : 'New task · repose';
		}
		const thread = workspaceStore.activeGoal
			? workspaceStore.goalNameOf(workspaceStore.activeGoal)
			: workspaceStore.activeThread?.title;
		if (thread && machine) return `${thread} · ${machine} · repose`;
		if (machine) return `${machine} · repose`;
		return 'Workspace · repose';
	});
</script>

<svelte:head>
	<title>{titleText}</title>
</svelte:head>
