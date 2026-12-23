<script lang="ts">
	import { page } from '$app/state';
	import { goalTitle } from '$lib/workspace/goals';
	import { workspaceStore } from '$lib/workspace/store.svelte';

	let titleText = $derived.by(() => {
		const machine = workspaceStore.activeMachineSlug || page.params.machine;
		if (workspaceStore.draftNewThread) {
			return machine ? `New task · ${machine} · repose` : 'New task · repose';
		}
		const thread = workspaceStore.activeGoal ? goalTitle(workspaceStore.activeGoal) : workspaceStore.activeThread?.title;
		if (thread && machine) return `${thread} · ${machine} · repose`;
		if (machine) return `${machine} · repose`;
		return 'Workspace · repose';
	});
</script>

<svelte:head>
	<title>{titleText}</title>
</svelte:head>
