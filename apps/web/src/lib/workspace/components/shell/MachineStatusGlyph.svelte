<!--
  Canonical non-running machine status indicator across Workspace.
  Healthy running machines render nothing (quiet baseline state, DECISIONS I-2346).
  Frozen = snowflake (`--hk-ice-ink`), paused = hollow ring, stopped = square,
  error = red dot, transitional = still half-full work mark.
-->
<script lang="ts">
	import Snowflake from '$lib/components/Snowflake.svelte';
	import WorkMark from './WorkMark.svelte';
	import type { Machine } from '$lib/workspace/types';

	let {
		machine,
		snowflakeSize = 13,
		override,
		iceClass = '',
		class: klass = ''
	}: {
		machine: Pick<Machine, 'state' | 'resting'>;
		snowflakeSize?: number;
		override?: 'frozen' | 'paused';
		iceClass?: string;
		class?: string;
	} = $props();

	let frozen = $derived(
		override === 'frozen' || (machine.state === 'running' && machine.resting?.tier === 'frozen')
	);
	let paused = $derived(
		override === 'paused' || (machine.state === 'running' && machine.resting?.tier === 'paused')
	);
	let stopped = $derived(machine.state === 'stopped' || machine.state === 'destroyed');
	let errored = $derived(machine.state === 'error');
	let transitional = $derived(machine.state !== 'running' && !stopped && !errored);
	let visible = $derived(frozen || paused || stopped || errored || transitional);
</script>

{#if visible}
	<span class="ws-m-glyph {klass}" aria-hidden="true">
		{#if frozen}
			<span class="ws-ice-icon {iceClass}"><Snowflake size={snowflakeSize} /></span>
		{:else if paused}
			<span class="ws-dot-paused"></span>
		{:else if stopped}
			<span class="ws-dot-stopped"></span>
		{:else if errored}
			<span class="ws-dot-err"></span>
		{:else}
			<WorkMark />
		{/if}
	</span>
{/if}

<style>
	.ws-m-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
	}
	.ws-ice-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--hk-ice-ink);
	}
</style>
