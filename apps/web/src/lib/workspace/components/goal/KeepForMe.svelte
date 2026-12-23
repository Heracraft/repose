<!--
  How much of every limit goals leave for the person: Off, 10%, 20% or 30%.
  One control, shown under All goals and, while a goal is held, in its panel.
-->
<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { RESERVE_CHOICES, normalizeReserve, reserveLabel } from '$lib/workspace/goals';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';

	let {
		reserve = 0,
		headingId,
		onReserve
	}: {
		reserve?: number;
		/** The id of the heading that names the control; without it the control names itself. */
		headingId?: string;
		onReserve: (percent: number) => Promise<unknown>;
	} = $props();

	const options: SegmentedOption[] = RESERVE_CHOICES.map((c) => ({ value: String(c), label: reserveLabel(c) }));
	let chosen = $derived(normalizeReserve(reserve));
	let saving = $state(false);

	async function set(value: string): Promise<void> {
		const next = normalizeReserve(Number(value));
		if (next === chosen || saving) return;
		saving = true;
		try {
			await onReserve(next);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not save what you keep'));
		} finally {
			saving = false;
		}
	}
</script>

<div class="kf" data-testid="keep-for-me">
	<div class="kf-row">
		{#if headingId}
			<h3 class="kf-h" id={headingId}>Keep for me</h3>
		{:else}
			<span class="kf-h">Keep for me</span>
		{/if}
		<SegmentedControl {options} value={String(chosen)} ariaLabel="Keep for me" role="radiogroup" onchange={(v) => void set(v)} />
	</div>
	<p class="kf-help">
		{#if chosen > 0}
			You keep {chosen}% of each limit. Goals start nothing new past {100 - chosen}% used, and your own messages still run.
		{:else}
			Goals may use all of each limit.
		{/if}
	</p>
</div>

<style>
	.kf-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
	}
	.kf-h {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		line-height: 18px;
		color: var(--ws-ink-2);
	}
	.kf-help {
		max-width: 44em;
		margin: 8px 0 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-3);
		text-wrap: pretty;
	}
</style>
