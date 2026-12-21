<script lang="ts">
	import Icons from './Icons.svelte';

	// The small marks on a thread row. Pinned and subscribed together sit in one
	// spot at one size, the bell on top and offset down and right (DECISIONS I-2617).
	let {
		pinned = false,
		subscribed = false,
		size = 10
	}: { pinned?: boolean; subscribed?: boolean; size?: number } = $props();

	let label = $derived(
		pinned && subscribed ? 'Pinned, subscribed' : pinned ? 'Pinned' : 'Subscribed'
	);
</script>

{#if pinned || subscribed}
	<span class="tm" class:is-both={pinned && subscribed} role="img" title={label} aria-label={label}>
		{#if pinned}
			<span class="tm-i tm-pin"><Icons name="pin" {size} /></span>
		{/if}
		{#if subscribed}
			<span class="tm-i tm-bell"><Icons name="bell" {size} /></span>
		{/if}
	</span>
{/if}

<style>
	.tm {
		display: inline-grid;
		align-items: center;
		flex: none;
		color: inherit;
	}
	.tm-i {
		grid-area: 1 / 1;
		display: inline-flex;
	}
	/* Both marks sit in one spot, like overlapping avatars: the bell is on top,
	   a little right and down, and the pin is cut away around it so the two
	   strokes never cross. */
	.tm.is-both {
		margin-right: 4px;
	}
	.tm.is-both .tm-pin {
		transform: translate(-1px, -2px);
		-webkit-mask-image: radial-gradient(circle at 100% 90%, transparent 44%, currentColor 47%);
		mask-image: radial-gradient(circle at 100% 90%, transparent 44%, currentColor 47%);
	}
	.tm.is-both .tm-bell {
		transform: translate(4px, 2px);
	}
</style>
