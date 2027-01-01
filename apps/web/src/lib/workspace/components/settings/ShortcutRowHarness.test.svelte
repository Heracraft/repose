<!-- Two rows that share a scope, as the table holds them: Toggle terminal and Toggle changes. -->
<script lang="ts">
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import ShortcutRow from './ShortcutRow.svelte';

	let entries = $derived(
		shortcutPrefs.entries.filter((entry) => entry.id === 'terminal' || entry.id === 'diff')
	);
</script>

<ul style="--kv-cols: 1fr 1fr 1fr 1fr">
	{#each entries as entry (entry.id)}
		<ShortcutRow {entry} />
	{/each}
</ul>
