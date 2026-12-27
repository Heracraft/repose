<!--
  The one mark for work under way: a ring, half full, the shape a goal's step has
  (StepMark.svelte). It stands still. In the accent it is a thread at work, in the rail
  and the inbox; in ink it is work inside what you are looking at: a subagent, a
  machine, a file or a message on its way.
-->
<script lang="ts">
	let { thread = false, size = 12 }: { thread?: boolean; size?: number } = $props();
</script>

<span class="ws-work-mark" class:ws-work-mark--thread={thread} aria-hidden="true">
	<svg viewBox="1 1 12 12" width={size} height={size} fill="none">
		<circle cx="7" cy="7" r="5.2" stroke="currentColor" stroke-width="1.3" />
		<path d="M7 4a3 3 0 0 1 0 6z" fill="currentColor" />
	</svg>
</span>
