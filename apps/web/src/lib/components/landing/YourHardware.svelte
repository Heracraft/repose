<!--
  03 Your hardware: a two-column band. Left: four one-line facts, each
  said once. Right: the host's telemetry, drawn in the product's parts
  (pictures.css, "The product surface"): a Mac mini's memory and the
  machines on it, and the x86 server beside it.

  The picture runs one loop by itself, with nothing to press (owner,
  2026-12-27: "we don't expect users to click around", "show memory
  falling"). A frozen machine wakes and the bar and the reading climb; an
  idle one freezes, frost forms on its row (the dashboard's own,
  Frost.svelte), its share of the bar turns to ice and drains, and the
  reading falls. Each state holds long enough to read, then the next
  machine moves. No label says how much was freed: the bar says it.

  The loop is anime.js (createTimeline), built in onMount. It pauses
  while the band is out of view, and with reduced motion it never starts:
  the first frame stands, two machines running and one frozen.

  Two of the four readings are measured, not drawn to taste: a 16 GB
  Apple M4 Mac mini with two machines up read 8.08 GiB used, and 4.37 GiB
  once the idle one froze (btop on the host, the launch film's capture,
  repose-footage-library "mac-02-uk-freeze", 2026-12-26). The third
  machine's share (3.44 GiB) is a sample of the same size, so 11.52 and
  7.81 are sums and not readings. No row carries a figure of its own but
  the frozen machine's 0 B. The picture writes GB, as the host's own line
  and the rest of the page do; the readings are btop's, in GiB.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import Frost from '$lib/components/Frost.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { price } from '$lib/format';
	import { OWN_HARDWARE } from '$lib/plans';
	import Ico from './Ico.svelte';
	import { watchReducedMotion } from './inview';

	/** The Mac mini's memory, in GiB (see the header for the sources). */
	const TOTAL = 16;
	/** The host with one machine running. */
	const BASE = 4.37;
	/** What each of the two machines that come and go holds while it runs. */
	const HELD = { a: 3.71, b: 3.44 };

	/** Long ago: a row frozen on load shows its frost at once, without forming. */
	const BEFORE = '2026-01-01T00:00:00Z';

	// The loop's first frame, and the still one: a runs, b is frozen.
	let a = $state(HELD.a);
	let b = $state(0);
	let frozenA = $state(false);
	let frozenB = $state(true);
	let sinceA = $state(BEFORE);
	let sinceB = $state(BEFORE);

	const used = $derived(BASE + a + b);
	const pct = (gib: number) => `${((gib / TOTAL) * 100).toFixed(3)}%`;

	let pane: HTMLElement | undefined = $state();

	onMount(() => {
		let stopped = false;
		let visible = false;
		let reduce = false;
		let tl: import('animejs').Timeline | undefined;
		const sync = () => {
			if (!tl) return;
			if (visible && !reduce) tl.play();
			else tl.pause();
		};

		const io = new IntersectionObserver(
			([e]) => {
				visible = e.isIntersecting;
				sync();
			},
			{ threshold: 0.25 }
		);
		if (pane) io.observe(pane);

		const still = () => {
			a = HELD.a;
			b = 0;
			frozenA = false;
			frozenB = true;
			sinceA = sinceB = BEFORE;
		};
		const unwatch = watchReducedMotion((r) => {
			reduce = r;
			if (r && tl) {
				tl.pause();
				tl.seek(0, true);
				still();
			}
			sync();
		});

		// The library loads with the band, never on the server.
		void import('animejs').then(({ createTimeline }) => {
			if (stopped) return;
			const mem = { a: HELD.a, b: 0 };
			const read = () => {
				a = mem.a;
				b = mem.b;
			};
			const RISE = { duration: 1200, ease: 'inOutCubic', onUpdate: read } as const;
			const FALL = { duration: 1500, ease: 'inOutCubic', onUpdate: read } as const;
			tl = createTimeline({ loop: true, autoplay: false })
				// 8.08: hold, then the frozen machine wakes.
				.call(() => {
					frozenA = false;
					frozenB = true;
				}, 0)
				.call(() => (frozenB = false), 1400)
				.add(mem, { b: { from: 0, to: HELD.b }, ...RISE }, 1400)
				// 11.52: hold, then the idle one freezes.
				.call(() => {
					sinceA = new Date().toISOString();
					frozenA = true;
				}, 4100)
				.add(mem, { a: { from: HELD.a, to: 0 }, ...FALL }, 4100)
				// 7.81: hold, then the other freezes.
				.call(() => {
					sinceB = new Date().toISOString();
					frozenB = true;
				}, 7100)
				.add(mem, { b: { from: HELD.b, to: 0 }, ...FALL }, 7100)
				// 4.37: hold, then the first wakes again, back to 8.08.
				.call(() => (frozenA = false), 10100)
				.add(mem, { a: { from: 0, to: HELD.a }, ...RISE }, 10100);
			sync();
		});

		return () => {
			stopped = true;
			io.disconnect();
			unwatch();
			tl?.revert();
		};
	});
</script>

{#snippet row(name: string, frozen: boolean, since: string, n: number)}
	<li data-frost-on={frozen ? 'row' : undefined}>
		{#if frozen}<Frost kind="row" {since} {n} />{/if}
		<b>{name}</b>
		{#if frozen}
			<span class="us-state ice"><Snowflake size={12} />Frozen · 0 B</span>
		{:else}
			<span class="us-state">running</span>
		{/if}
	</li>
{/snippet}

<div class="yh" data-testid="your-hardware">
	<ul class="yh-list">
		<li>
			<strong>Your Mac mini or x86 server.</strong>
			<span
				>{price(OWN_HARDWARE.priceCents)} a month for any number of hosts, no per-minute meter.</span
			>
		</li>
		<li>
			<strong>Keep as many machines as you want.</strong>
			<span>Idle ones save their memory to disk and hold 0 B.</span>
		</li>
		<li>
			<strong>Reach it from anywhere.</strong>
			<span>Zero open ports, no static IP, no VPN to configure.</span>
		</li>
		<li>
			<strong>Physical cores, no noisy neighbors.</strong>
			<span>Apple Silicon on your desk, or dedicated cores on repose Cloud.</span>
		</li>
	</ul>

	<div
		class="yh-pane"
		bind:this={pane}
		role="img"
		aria-label="Memory on a 16 GB Apple M4 Mac mini with three machines. With two running it reads 8.08 GB in use. When an idle machine freezes it holds 0 B and the reading falls, to 4.37 GB with one machine running."
	>
		<div class="yh-host us-card" aria-hidden="true">
			<p class="yh-h">
				<span class="yh-ic"><Ico name="mac" size={15} /></span>
				<span class="yh-n"
					><b>mac-mini</b><span class="us-dim">Apple M4 · 16 GB · 10 cores</span></span
				>
				<span class="us-state">online</span>
			</p>

			<div class="yh-mem">
				<p class="yh-read">
					<span class="yh-num">{used.toFixed(2)}</span>
					<span class="yh-unit">GB</span>
					<span class="yh-of">of {TOTAL} GB memory</span>
				</p>
				<div class="yh-bar">
					<span class="yh-seg" style:width={pct(BASE)}></span>
					<span class="yh-seg" class:ice={frozenA} style:width={pct(a)}></span>
					<span class="yh-seg" class:ice={frozenB} style:width={pct(b)}></span>
				</div>
				<p class="yh-scale us-mono">
					{#each [0, 4, 8, 12, 16] as g (g)}<span>{g}</span>{/each}
				</p>
			</div>

			<ul class="yh-machs">
				{@render row('ledger', false, BEFORE, 0)}
				{@render row('fieldnotes', frozenA, sinceA, 1)}
				{@render row('kestrel-ml', frozenB, sinceB, 2)}
			</ul>
		</div>

		<p class="yh-host yh-host--row us-card" aria-hidden="true">
			<span class="yh-ic"><Ico name="server" size={15} /></span>
			<span class="yh-n"><b>x86 server</b><span class="us-dim">Linux · 64 GB · 16 cores</span></span
			>
			<span class="us-state">online</span>
		</p>
	</div>
</div>

<style>
	.yh {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		margin: 0 calc(-1 * var(--edge));
		border-top: 1px solid var(--rule-in);
	}
	@media (min-width: 960px) {
		.yh {
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
		}
	}
	.yh-list {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.yh-list li {
		flex: 1;
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 0.25rem;
		padding: 1.25rem var(--edge);
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
		line-height: 1.5;
		color: var(--hk-text-3);
	}
	.yh-list li:last-child {
		border-bottom: 0;
	}
	.yh-list strong {
		font-weight: 500;
		color: var(--hk-text);
	}

	/* The pane: the stage fill, the host cards standing on it. */
	.yh-pane {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 0.625rem;
		padding: 1.25rem var(--edge);
		border-top: 1px solid var(--rule-in);
		background: var(--stage);
	}
	@media (min-width: 960px) {
		.yh-list li {
			padding: 1.25rem var(--in) 1.25rem var(--edge);
		}
		.yh-pane {
			padding: 1.5rem var(--edge) 1.5rem var(--in);
			border-top: 0;
			border-left: 1px solid var(--rule-in);
		}
	}

	.yh-host {
		margin: 0;
		box-shadow: var(--us-shadow-win);
	}
	.yh-host b {
		font-weight: 500;
	}
	.yh-h,
	.yh-host--row {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		padding: 0.625rem 0.75rem;
	}
	.yh-ic {
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		border: 1px solid var(--us-line);
		border-radius: 7px;
		background: var(--us-field);
		color: var(--us-ink-2);
	}
	.yh-n {
		display: flex;
		flex-direction: column;
		min-width: 0;
		margin-right: auto;
		line-height: 1.0625rem;
	}
	.yh-n .us-dim {
		font-size: 0.71875rem;
	}

	.yh-mem {
		padding: 0.875rem 0.75rem 0.625rem;
		border-top: 1px solid var(--us-line-2);
	}
	.yh-read {
		display: flex;
		align-items: baseline;
		gap: 0.45rem;
	}
	.yh-num {
		font-size: 1.75rem;
		font-weight: 600;
		line-height: 2rem;
		letter-spacing: -0.03em;
		font-variant-numeric: tabular-nums;
	}
	.yh-unit {
		font-weight: 500;
		color: var(--us-ink-2);
	}
	.yh-of {
		margin-left: auto;
		font-size: 0.75rem;
		color: var(--us-ink-3);
	}
	.yh-bar {
		display: flex;
		height: 1.5rem;
		margin-top: 0.625rem;
		border: 1px solid var(--us-line);
		border-radius: 5px;
		/* The bar's ground, ruled every 4 GB under the scale's figures. */
		background:
			repeating-linear-gradient(
				90deg,
				transparent 0 calc(25% - 1px),
				var(--us-line) calc(25% - 1px) 25%
			),
			var(--us-field);
		overflow: hidden;
	}
	/* One share of the bar per machine, a hairline of the ground between
	   them. A freezing machine's share turns to ice as it drains. */
	.yh-seg {
		flex: none;
		box-sizing: border-box;
		min-width: 0;
		border-right: 1px solid var(--us-field);
		background: var(--us-ink-2);
		transition: background-color 0.35s ease;
	}
	.yh-seg.ice {
		border-right-width: 0;
		background: var(--us-ice);
	}
	.yh-scale {
		display: flex;
		justify-content: space-between;
		margin-top: 0.25rem !important;
		font-size: 0.625rem;
		line-height: 0.875rem;
		color: var(--us-ink-3);
	}

	.yh-machs {
		margin: 0;
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--us-line-2);
	}
	.yh-machs li {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		height: 3.25rem;
		padding: 0 0.75rem;
	}
	.yh-machs li + li {
		border-top: 1px solid var(--us-line-2);
	}
	.yh-machs li:last-child {
		border-radius: 0 0 9px 9px;
		overflow: hidden;
	}

	@media (prefers-reduced-motion: reduce) {
		.yh-seg {
			transition: none;
		}
	}
</style>
