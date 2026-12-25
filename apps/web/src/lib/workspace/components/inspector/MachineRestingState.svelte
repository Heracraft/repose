<!--
  Shared empty/resting state card for inspector panes (Terminal, Preview, Files,
  Browser) when the active machine is stopped, paused, or frozen.
-->
<script lang="ts">
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import type { Machine } from '$lib/workspace/types';
	import Icons, { type IconName } from '../shell/Icons.svelte';

	let {
		machine,
		surfaceLabel,
		busy = false,
		onWake,
		icon = 'power'
	}: {
		machine: Machine;
		/** Lowercase noun phrase describing what resumes, e.g. "the terminal" or "your files". */
		surfaceLabel: string;
		busy?: boolean;
		onWake: () => void;
		icon?: IconName;
	} = $props();

	let isStopped = $derived(machine.state === 'stopped' || machine.state === 'destroyed');
	let isFrozen = $derived(machine.state === 'running' && machine.resting?.tier === 'frozen');
	let words = $derived(machineWakeWords(machine));
	let heading = $derived(
		isStopped
			? `${machine.slug} is stopped`
			: isFrozen
				? `${machine.slug} is frozen`
				: `${machine.slug} is paused`
	);
	let actionLabel = $derived(
		busy
			? isStopped
				? 'Starting…'
				: `${words.doing}…`
			: isStopped
				? 'Start machine'
				: `${words.verb} machine`
	);
</script>

<div class="ws-mrs">
	<div class="ws-mrs-card">
		<div class="ws-mrs-ico" class:is-ice={isFrozen} aria-hidden="true">
			{#if isFrozen}
				<Snowflake size={18} />
			{:else}
				<Icons name={icon} size={18} />
			{/if}
		</div>
		<h3 class="ws-mrs-title">{heading}</h3>
		<p class="ws-mrs-copy">
			{isStopped ? 'Start' : words.verb} this machine to open {surfaceLabel}.
		</p>
		<button
			type="button"
			class="hk-btn hk-btn-sm ws-mrs-btn ws-interactive"
			disabled={busy}
			aria-busy={busy}
			onclick={onWake}
		>
			{actionLabel}
		</button>
	</div>
</div>

<style>
	.ws-mrs {
		flex: 1 1 auto;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 24px 16px;
		min-height: 0;
	}

	.ws-mrs-card {
		display: flex;
		flex-direction: column;
		align-items: center;
		text-align: center;
		gap: 8px;
		max-width: 320px;
		padding: 20px 22px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.ws-mrs-ico {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 34px;
		height: 34px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-step-bg);
		color: var(--ws-ink-2);
	}

	.ws-mrs-ico.is-ice {
		color: var(--hk-ice-ink);
	}

	.ws-mrs-title {
		margin: 2px 0 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ws-mrs-copy {
		margin: 0 0 6px;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-2);
	}

	.ws-mrs-btn {
		margin-top: 2px;
	}
</style>
