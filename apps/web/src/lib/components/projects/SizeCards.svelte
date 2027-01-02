<!--
  The four sizes as one row of cards, for New machine and for Workspace's
  Change size. The caller puts a labelled role="radiogroup" around it.

  A size past the plan's whole memory cannot be picked and says which plan has
  it. One past what the plan has free now is a choice in the quiet ink: the
  dialog says what is in the way.
-->
<script lang="ts">
	import { classMemoryGB, classVCPUs } from '$lib/format';
	import { CLASSES, exceedsPlan, fits, type PlanRoom } from '$lib/planRoom';

	type Size = (typeof CLASSES)[number];

	let {
		name,
		value,
		room,
		disabled = false,
		onpick
	}: {
		/** The radios' name: one group per page. */
		name: string;
		/** The size picked. */
		value: string | undefined;
		/** The plan's memory, where the plan meters it. */
		room?: PlanRoom;
		disabled?: boolean;
		onpick: (size: Size) => void;
	} = $props();

	function coresText(size: string): string {
		const cores = classVCPUs(size);
		return cores === 0.5 ? '0.5 core' : `${cores} ${cores === 1 ? 'core' : 'cores'}`;
	}
</script>

<div class="size-box">
	<div class="sizes">
		{#each CLASSES as c (c)}
			{@const selected = value === c}
			{@const past = exceedsPlan(room, c)}
			<label
				class="size-card"
				class:size-card--on={selected}
				class:size-card--over={!past && !fits(room, c)}
				class:size-card--disabled={past}
			>
				<input
					type="radio"
					{name}
					value={c}
					checked={selected}
					disabled={past || disabled}
					data-autofocus={selected || undefined}
					onchange={() => onpick(c)}
				/>
				<span class="size-head">
					<span class="size-name">{c}</span>
					{#if past}
						<span class="hk-badge hk-badge--outline">Plus+</span>
					{:else}
						<span class="size-mark" aria-hidden="true"></span>
					{/if}
				</span>
				<span class="size-mem">{classMemoryGB(c)} GB</span>
				<span class="size-cpu">{coresText(c)}</span>
			</label>
		{/each}
	</div>
</div>

<style>
	/* Four cards in one row, smallest first. A card's three lines take the
	   row's three tracks (subgrid), so the four memories share a line and the
	   four core counts share the next. */
	.size-box {
		container-type: inline-size;
	}
	.sizes {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 0.5rem;
	}
	.size-card {
		position: relative;
		display: grid;
		grid-row: span 3;
		grid-template-rows: subgrid;
		row-gap: 0;
		min-width: 0;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		cursor: pointer;
		transition:
			border-color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	/* The radio is the control; the card draws it. */
	.size-card input {
		position: absolute;
		opacity: 0;
		pointer-events: none;
	}
	.size-card:hover:not(.size-card--disabled) {
		background: var(--hk-field-on);
	}
	.size-card--on {
		border-color: var(--hk-selected-border);
		background: var(--hk-field-on);
	}
	.size-card:has(input:focus-visible) {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
	}
	.size-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.25rem 0.375rem;
		min-height: 1.25rem;
		margin-bottom: 0.375rem;
	}
	.size-name {
		font-size: 0.875rem;
		font-weight: 500;
		line-height: 1.25rem;
		color: var(--hk-text);
	}
	/* The kit's radio, drawn by the card: a 16px ring, an ink dot when picked. */
	.size-mark {
		position: relative;
		flex: none;
		width: 1rem;
		height: 1rem;
		border: 1px solid var(--hk-check-edge);
		border-radius: 50%;
		background: var(--hk-field);
		transition: border-color var(--hk-dur-fast) var(--hk-ease);
	}
	.size-mark::after {
		content: '';
		position: absolute;
		inset: 3px;
		border-radius: 50%;
		background: var(--hk-text);
		opacity: 0;
		transition: opacity var(--hk-dur-fast) var(--hk-ease);
	}
	.size-card:hover .size-mark {
		border-color: var(--hk-text-2);
	}
	.size-card--on .size-mark,
	.size-card--on:hover .size-mark {
		border-color: var(--hk-text);
	}
	.size-card--on .size-mark::after {
		opacity: 1;
	}
	.size-mem,
	.size-cpu {
		font-size: 0.75rem;
		line-height: 1.125rem;
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.size-mem {
		color: var(--hk-text-2);
	}
	.size-cpu {
		color: var(--hk-text-3);
	}
	/* More than the plan has free now: still a choice, in the quiet ink. */
	.size-card--over:not(.size-card--on) :is(.size-name, .size-mem) {
		color: var(--hk-text-3);
	}
	/* More than the plan holds: no fill, no radio, and the plan that has it.
	   Not --hk-field-off: in the light that is the picked card's own fill, and
	   a card that cannot be picked would sit beside the picked one looking
	   the same. */
	.size-card--disabled {
		border-color: var(--hk-border);
		background: transparent;
		cursor: not-allowed;
	}
	.size-card--disabled :is(.size-name, .size-mem) {
		color: var(--hk-text-3);
	}
	/* A phone keeps the row: tighter cards, so a name and its radio share a
	   line. Under 333px (a 360px phone) the row is two rows of two. */
	@container (max-width: 24rem) {
		.sizes {
			gap: 0.375rem;
		}
		.size-card {
			padding: 0.625rem 0.5rem;
		}
		.size-head {
			column-gap: 0.25rem;
		}
	}
	@container (max-width: 20.75rem) {
		.sizes {
			grid-template-columns: repeat(2, minmax(0, 1fr));
			gap: 0.5rem;
		}
		.size-card {
			padding: 0.625rem 0.75rem;
		}
	}
	@media (forced-colors: active) {
		.size-card--on {
			border-color: Highlight;
		}
		.size-card--on .size-mark::after {
			background: Highlight;
		}
	}
</style>
