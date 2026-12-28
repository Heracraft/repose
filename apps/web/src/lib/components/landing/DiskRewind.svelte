<!--
  01's undo picture (card 1.4): one machine's disk as a block map, wrecked
  and restored in one loop (owner, 2026-12-27: "take the snapshot
  visualization from number two, except instead of this half-and-half
  kind of thing, let's just animate it. Go from the red to restore").

  A block is free, or holds data. The command deletes most of the data:
  those blocks drop out, one after another in disk order, and leave a
  hollow red outline. The snapshot comes back as a wave from the left
  that fills each outline again. The line over the map names the two
  moments, and each one lights while it is the cause of what moves: the
  command in red, then the restore.

  A snapshot holds the whole disk (docs/lifecycle), so the picture is
  a disk and its blocks, with nothing that reads as a git branch. The map
  is a drawing of a disk, not a product screen.

  The loop is anime.js (createTimeline, stagger), built in onMount. It
  pauses while the card is out of view. With reduced motion it never
  starts, and the still frame stands: the disk whole, both moments lit.

  The blocks are the same on the server and in the browser: a seeded
  generator, never Math.random. Files sit in runs, so a block is likelier
  to match the one before it.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import Ico from './Ico.svelte';
	import { watchReducedMotion } from './inview';

	/** `used` holds data; `gone` is data the command deletes. */
	const BLOCKS = (() => {
		let seed = 0x2f6e2b1;
		const rnd = () => {
			seed = (seed + 0x6d2b79f5) | 0;
			let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
			t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
			return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
		};
		let used = true;
		return Array.from({ length: 24 * 9 }, () => {
			if (rnd() < (used ? 0.13 : 0.62)) used = !used;
			return { used, gone: used && rnd() < 0.86 };
		});
	})();

	/** `still` is the frame with no motion; the other three are the loop's. */
	type Phase = 'still' | 'calm' | 'wrecked' | 'restoring';
	let phase = $state<Phase>('still');

	let panel: HTMLElement | undefined = $state();
	let map: HTMLElement | undefined = $state();

	onMount(() => {
		let stopped = false;
		let visible = false;
		let reduce = false;
		let lib: typeof import('animejs') | undefined;
		let tl: import('animejs').Timeline | undefined;

		const sync = () => {
			if (!tl) return;
			if (visible) tl.play();
			else tl.pause();
		};
		const drop = () => {
			tl?.revert();
			tl = undefined;
			phase = 'still';
		};
		const build = () => {
			drop();
			if (!lib || !map || reduce || stopped) return;
			const fills = Array.from(map.querySelectorAll<HTMLElement>('i.x > b'));
			const width = map.clientWidth || 1;
			// The wave's front: a block's delay is how far right it stands.
			const front = (el: unknown) =>
				(((el as HTMLElement).parentElement?.offsetLeft ?? 0) / width) * 1100;
			tl = lib
				.createTimeline({ loop: true, autoplay: false })
				.call(() => (phase = 'calm'), 0)
				// The command runs: the data drops out in disk order.
				.call(() => (phase = 'wrecked'), 1300)
				.add(
					fills,
					{
						opacity: { from: 1, to: 0 },
						scale: { from: 1, to: 0.5 },
						duration: 300,
						ease: 'inQuad',
						delay: lib.stagger(4)
					},
					1300
				)
				// The snapshot comes back, left to right.
				.call(() => (phase = 'restoring'), 3700)
				.add(
					fills,
					{
						opacity: { from: 0, to: 1 },
						scale: { from: 0.5, to: 1 },
						duration: 420,
						ease: 'outCubic',
						delay: front
					},
					3700
				)
				.call(() => (phase = 'calm'), 5350)
				// The whole disk holds before the loop turns.
				.add({ duration: 900 }, 5500);
			sync();
		};

		const io = new IntersectionObserver(
			([e]) => {
				visible = e.isIntersecting;
				sync();
			},
			{ threshold: 0.25 }
		);
		if (panel) io.observe(panel);

		const unwatch = watchReducedMotion((r) => {
			reduce = r;
			build();
		});

		// The map is 16 blocks across on a phone and 24 from 560px; the
		// wave reads each block's place, so it is built again when that turns.
		const narrow = window.matchMedia('(max-width: 559.98px)');
		narrow.addEventListener('change', build);

		// The library loads with the card, never on the server.
		void import('animejs').then((m) => {
			lib = m;
			build();
		});

		return () => {
			stopped = true;
			io.disconnect();
			unwatch();
			narrow.removeEventListener('change', build);
			tl?.revert();
		};
	});
</script>

<div
	class="dk us-card"
	bind:this={panel}
	data-phase={phase}
	role="img"
	aria-label="A machine's disk as a map of blocks. An agent ran sudo rm -rf /etc /var and most of the data was deleted. Restoring the 21:25 snapshot brought the whole disk back."
>
	<p class="dk-head" aria-hidden="true">
		<Ico name="disk" size={14} />
		<b>Machine disk</b>
	</p>
	<p class="dk-say" aria-hidden="true">
		<span class="dk-ran">
			<Ico name="term" size={13} />
			<span class="dk-word">Ran</span>
			<span class="us-chip">sudo rm -rf /etc /var</span>
		</span>
		<span class="dk-ok">
			<Ico name="undo" size={13} />
			<span>Restored · <span class="us-mono">21:25</span><span class="dk-word">snapshot</span></span
			>
		</span>
	</p>
	<div class="dk-map" bind:this={map} aria-hidden="true">
		<div class="dk-cells">
			{#each BLOCKS as b, i (i)}
				{#if b.gone}<i class="x"><b></b></i>{:else}<i class:u={b.used}></i>{/if}
			{/each}
		</div>
	</div>
</div>

<style>
	.dk {
		--dk-cols: 24;
		--dk-rows: 9;
		/* Data on the disk: the pictures' one cobalt. */
		--dk-data: var(--pic-accent);
		width: 100%;
		box-shadow:
			inset 0 1px 0 var(--us-rim),
			var(--us-shadow-pop);
	}
	.dk-head {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		height: 2.5rem;
		padding: 0 0.875rem;
		border-bottom: 1px solid var(--us-line-2);
		color: var(--us-ink-2);
	}
	.dk-head b {
		font-weight: 600;
		color: var(--us-ink);
	}
	.dk-say {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.75rem 0.875rem 0;
		white-space: nowrap;
	}
	.dk-say > span {
		display: inline-flex;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
		transition:
			color 0.25s ease,
			opacity 0.25s ease;
	}

	/* The command: red while it is what happened, grey once it is undone. */
	.dk-ran {
		color: var(--us-del);
	}
	.dk-ran .dk-word {
		color: var(--us-ink-3);
	}
	.dk-ran :global(.us-chip) {
		color: inherit;
		transition: color 0.25s ease;
	}
	.dk[data-phase='calm'] .dk-ran {
		color: var(--us-ink-3);
	}

	/* The restore: lit, but for the moment the disk lies wrecked. */
	.dk-ok {
		font-weight: 500;
		color: var(--us-ink);
	}
	.dk-ok :global(.ico) {
		color: var(--pic-accent);
	}
	.dk-ok .us-mono {
		font-weight: 400;
	}
	.dk-ok .dk-word {
		margin-left: 0.3em;
	}
	.dk[data-phase='wrecked'] .dk-ok {
		opacity: 0.38;
	}

	.dk-map {
		position: relative;
		margin: 0.75rem 0.75rem 0.875rem;
		aspect-ratio: var(--dk-cols) / var(--dk-rows);
		overflow: hidden;
	}
	.dk-cells {
		position: absolute;
		inset: 0;
		display: grid;
		grid-template-columns: repeat(var(--dk-cols), minmax(0, 1fr));
		align-content: start;
	}
	/* A block: free by default; `u` holds data the command spared; `x` is
	   the outline of data it deleted, under the fill that is that data. */
	.dk-cells i {
		position: relative;
		aspect-ratio: 1;
		margin: 2px;
		border-radius: 4px;
		background: var(--us-field);
	}
	.dk-cells i.u {
		background: var(--dk-data);
	}
	.dk-cells i.x {
		background: color-mix(in srgb, var(--us-del) 9%, transparent);
		box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--us-del) 55%, transparent);
	}
	.dk-cells i.x > b {
		position: absolute;
		inset: 0;
		border-radius: inherit;
		background: var(--dk-data);
	}

	/* On a phone: sixteen blocks across, seven rows, and the two moments
	   one under the other. */
	@media (max-width: 559.98px) {
		.dk {
			--dk-cols: 16;
			--dk-rows: 7;
		}
		.dk-say {
			flex-direction: column;
			align-items: flex-start;
			gap: 0.375rem;
			padding-inline: 0.75rem;
		}
		.dk-map {
			margin-inline: 0.625rem;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.dk-say > span,
		.dk-ran :global(.us-chip) {
			transition: none;
		}
	}
</style>
