<script lang="ts">
	export interface RulerTick {
		/** Vertical position of the match inside the scrolled content, 0..1. */
		ratio: number;
		/** Index of the match this tick jumps to. */
		index: number;
	}

	interface Props {
		ticks: readonly RulerTick[];
		activeIndex: number;
		onselect: (index: number) => void;
	}

	let { ticks, activeIndex, onselect }: Props = $props();

	/** Matches closer than this share one tick, so 200 matches stay readable. */
	const BUCKET_PX = 3;

	let height = $state(0);

	let marks = $derived.by(() => {
		const byRow: Record<number, { y: number; index: number; current: boolean }> = {};
		const usable = Math.max(0, height - BUCKET_PX);
		for (const tick of ticks) {
			const row = Math.floor((tick.ratio * usable) / BUCKET_PX);
			const current = tick.index === activeIndex;
			const existing = byRow[row];
			if (!existing) {
				byRow[row] = { y: row * BUCKET_PX, index: tick.index, current };
			} else if (current) {
				existing.index = tick.index;
				existing.current = true;
			}
		}
		return Object.values(byRow);
	});
</script>

<div class="sor" bind:clientHeight={height} role="group" aria-label="Match positions">
	{#each marks as mark (mark.y)}
		<button
			type="button"
			class="sor-tick"
			class:is-current={mark.current}
			style:top={`${mark.y}px`}
			tabindex="-1"
			aria-label={`Go to match ${mark.index + 1}`}
			onclick={() => onselect(mark.index)}
		></button>
	{/each}
</div>

<style>
	.sor {
		position: absolute;
		top: 0;
		right: 8px;
		bottom: 0;
		z-index: 13;
		width: 10px;
		pointer-events: none;
	}

	.sor-tick {
		position: absolute;
		right: 0;
		width: 6px;
		height: 2px;
		padding: 0;
		border: 0;
		border-radius: 1px;
		background: var(--ws-find-ruler-tick);
		cursor: pointer;
		pointer-events: auto;
	}
	.sor-tick::before {
		content: '';
		position: absolute;
		inset: -3px 0 -3px -4px;
	}
	.sor-tick.is-current {
		width: 10px;
		height: 3px;
		background: var(--ws-find-ruler-active);
	}

	@media (max-width: 767.98px) {
		.sor {
			right: 2px;
		}
	}
</style>
