<!--
  01 Always on: four separate cards, the owner's copy (2026-12-02), two
  across from 960px and stacked under it. Each card is a picture over its
  title and body; its numbered label stays in the markup, hidden with the
  page's other labels (landing.css).

  Each picture is one fragment in the pictures' own drawing (AttachHub's
  tiles, wires and "your sandbox" box), one motion, a few words at most.
  No status dot: a sandbox that is not running has a dashed outline.
  1.1 Grafana's tile fires, a payload runs down its wire into the stopped
      sandbox, the sandbox starts and the agent runs /first-responder;
  1.2 the agent wrecks the sandbox's files, the 21:25 snapshot lights and
      puts them back;
  1.3 the Slack question repose sends for a grant ("web-app · Claude asks",
      Grant and Deny as plain buttons, internal/api/notify/slack.go), with
      the connector's mark, its name and the grant's real scope string
      (dns:edit:repose.run, docs/connectors-cloudflare) at a glance; a
      pointer grants it;
  1.4 the top of a laptop screen, faded, at the stage's foot: a named
      triangle for each thing `repose run` carries (code, skills, mcp,
      settings, logins) flies out of it, slowly, and becomes a block of a
      small sandbox, the code the biggest; each triangle is gone once it
      lands.

  Each picture is a loop of steps on the page's motion controller
  (motion.svelte.ts, group 'grid': the cards take turns, a loop each).
  Its last step is its still frame, drawn on the server, under reduced
  motion and while another card has the turn.
-->
<script lang="ts">
	import { onMount, type Snippet } from 'svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import { brandMarks } from '$lib/components/illustrations/brandMarks';
	import { agentMarks } from '$lib/components/illustrations/marks';
	import { watchReducedMotion } from './inview';
	import { Picture, type Mode } from './motion.svelte';

	let { head }: { head?: Snippet } = $props();

	class Loop {
		step = $state(0);
		readonly picture = new Picture({ group: 'grid' });
		#timer: ReturnType<typeof setInterval> | undefined;
		readonly n: number;
		readonly tick: number;
		constructor(n: number, tick: number) {
			this.n = n;
			this.tick = tick;
			this.step = n - 1;
		}
		#halt() {
			clearInterval(this.#timer);
			this.#timer = undefined;
		}
		#mode = (m: Mode, fromStill: boolean) => {
			this.#halt();
			if (m === 'rest' || fromStill) this.step = this.n - 1;
			if (m !== 'play') return;
			this.#timer = setInterval(() => {
				this.step = (this.step + 1) % this.n;
				if (this.step === this.n - 1) this.picture.looped();
			}, this.tick);
		};
		start(el: Element) {
			this.picture.start(el, this.#mode);
		}
		stop() {
			this.#halt();
			this.picture.stop();
			this.step = this.n - 1;
		}
	}

	const wh = new Loop(20, 350);
	const pl = new Loop(20, 350);
	const gr = new Loop(20, 350);
	const wrecked = $derived(pl.step >= 3 && pl.step < 9);
	const granted = $derived(gr.step >= 6 && gr.step < 17);
	let stages: HTMLElement[] = $state([]);

	onMount(() => {
		const unwatch = watchReducedMotion((reduce) =>
			loops.forEach((l, i) => (reduce ? l.stop() : l.start(stages[i])))
		);
		return () => {
			unwatch();
			loops.forEach((l) => l.stop());
		};
	});

	const claude = agentMarks.find((m) => m.name === 'Claude Code')!;
	const CLOUD = 'M7 18.5h10.5a4 4 0 0 0 .6-7.96A5.5 5.5 0 0 0 7.4 9.1 4.7 4.7 0 0 0 7 18.5z';

	// 1.1: three sources on the left, wired to the sandbox's door.
	const SRC_Y = [52, 100, 148];

	// 1.2: the sandbox's files, and where each falls when the agent wrecks them.
	const ROWS = [
		{ y: 78, w: 128, fall: 'translate(8px, 16px) rotate(9deg)' },
		{ y: 96, w: 100, fall: 'translate(-6px, 24px) rotate(-7deg)' },
		{ y: 114, w: 116, fall: 'translate(12px, 18px) rotate(5deg)' },
		{ y: 132, w: 76, fall: 'translate(-8px, 12px) rotate(-10deg)' }
	];

	// 1.4: what `repose run` carries (docs: sync, agents, secrets), as
	// blocks of a small sandbox, the code the biggest. Block i's triangle
	// leaves the laptop at step 2 + 2i and lands three steps later.
	const BOX = { x: 92.5, y: 18, w: 175, h: 104 };
	const BLOCKS = [
		{ name: 'code', x: 100.5, y: 50, w: 56, h: 64, ex: 150 },
		{ name: 'skills', x: 160.5, y: 50, w: 50, h: 30, ex: 205 },
		{ name: 'mcp', x: 214.5, y: 50, w: 45, h: 30, ex: 172 },
		{ name: 'settings', x: 160.5, y: 84, w: 53, h: 30, ex: 214 },
		{ name: 'logins', x: 217.5, y: 84, w: 42, h: 30, ex: 158 }
	].map((b, i) => ({ ...b, at: 2 + 2 * i, left: b.ex > 180 }));
	const FORMED = 2 + 2 * (BLOCKS.length - 1) + 3;
	const nm = new Loop(FORMED + 10, 350);
	const loops = [gr, wh, pl, nm];
</script>

{#snippet sandboxHead(x: number, y: number, w: number)}
	<path class="sep" d="M{x} {y + 24}h{w}" />
	<svg x={x + 10} y={y + 5} width="14" height="14" viewBox="0 0 24 24"
		><path class="cloud" d={CLOUD} /></svg
	>
	<text class="hname" x={x + 29} y={y + 16.5}>your machine</text>
{/snippet}

<div class="uc-band">
	{#if head}{@render head()}{/if}
	<div class="uc-grid" data-testid="use-cases-stack">
		<!-- 1.1 Zero-trust scoped grants -->
		<article class="uc-card">
			<div class="stage" bind:this={stages[0]} use:gr.picture.frame>
				<div class="sk" aria-hidden="true">
					<span class="sk-av"
						><svg viewBox="9 9 82 82"
							><path
								class="mother"
								d="M42.7 53.3A23 23 0 1 1 53.3 42.7A5.6 5.6 0 0 0 54.3 49.2L49.2 54.3A5.6 5.6 0 0 0 42.7 53.3Z"
							/><path
								class="daughter"
								d="M60.6 50.3A21 21 0 1 1 50.3 60.6A5.6 5.6 0 0 0 49.2 54.3L54.3 49.2A5.6 5.6 0 0 0 60.6 50.3Z"
							/></svg
						></span
					>
					<div class="sk-main">
						<p class="sk-who"><b>repose</b><span class="sk-app">APP</span><span>10:42 AM</span></p>
						<p class="sk-title">web-app · Claude asks</p>
						<div class="sk-ask">
							<span class="sk-cf"><ProviderIcon kind="cloudflare" size={26} /></span>
							<span class="sk-what"><b>Cloudflare</b><code>dns:edit:repose.run</code></span>
							<span class="sk-for">4 hours</span>
						</div>
						<div class="sk-act">
							<span class="sk-btns" class:gone={granted}>
								<span class="sk-btn" class:press={gr.step === 5}>Grant</span>
								<span class="sk-btn">Deny</span>
							</span>
							<span class="sk-done" class:gone={!granted}>Granted until 2:42 PM</span>
							<svg
								class="cursor"
								class:show={gr.step >= 2 && gr.step < 8}
								class:at={gr.step >= 3 && gr.step < 8}
								class:press={gr.step === 5}
								viewBox="0 0 16 20"
								width="16"
								height="20"><path d="M1 1v15.5l4.2-3.9 2.6 6 2.6-1.1-2.6-5.9H14z" /></svg
							>
						</div>
					</div>
				</div>
			</div>
			<div class="uc-head">
				<p class="label num"><span class="n">1.1 </span>Zero-trust grants</p>
				<h3 class="item-title">Zero-trust access to your cloud</h3>
				<p class="copy">
					Agents request short-lived, scoped grants in Slack. Credentials for Cloudflare, AWS,
					Grafana, and Coolify stay outside the machine.
				</p>
			</div>
		</article>

		<!-- 1.2 Webhooks + Schedules -->
		<article class="uc-card">
			<div class="stage" bind:this={stages[1]} use:wh.picture.frame>
				<svg class="pic" viewBox="0 0 360 200" aria-hidden="true">
					{#each SRC_Y as y (y)}<path class="w" d="M64 {y}C117 {y} 117 100 170 100" />{/each}
					<path class="w lit" class:on={wh.step >= 3} pathLength="1" d="M64 100H170" />

					<g class="box" class:open={wh.step < 5}>
						<rect class="edge" x="170" y="48" width="166" height="104" rx="12" />
						{@render sandboxHead(170, 48, 166)}
						<g class="fade" class:on={wh.step >= 6}>
							<svg x="184" y="85" width="16" height="16" viewBox="0 0 24 24"
								><path class="mark" d={claude.paths[0]} fill-rule="evenodd" /></svg
							>
							<text class="skill" x="207" y="97.5">/first-responder</text>
						</g>
						<rect
							class="work"
							class:on={wh.step >= 7}
							x="184"
							y="113"
							width="118"
							height="6"
							rx="2"
						/>
						<rect
							class="work"
							class:on={wh.step >= 8}
							x="184"
							y="127"
							width="80"
							height="6"
							rx="2"
						/>
					</g>
					<circle class="port" cx="170" cy="100" r="3.25" />

					<g class="pkt" class:go={wh.step >= 3} class:in={wh.step >= 5}>
						<rect x="-11" y="-7.5" width="22" height="15" rx="3" />
						<text x="0" y="3.5" text-anchor="middle">{'{}'}</text>
					</g>

					<g class="t" transform="translate(24 32)">
						<rect width="40" height="40" rx="10" />
						<svg x="10" y="10" width="20" height="20" viewBox="0 0 24 24"
							><path d={brandMarks.github.d} /></svg
						>
					</g>
					<g class="t" class:on={wh.step >= 2} transform="translate(24 80)">
						<rect width="40" height="40" rx="10" />
						<g transform="translate(10 10)"><ProviderIcon kind="grafana" size={20} /></g>
						<circle class="badge" class:on={wh.step >= 2} cx="38" cy="2" r="5" />
					</g>
					<g class="t" transform="translate(24 128)">
						<rect width="40" height="40" rx="10" />
						<svg x="12" y="12" width="16" height="16" viewBox="0 0 16 16"
							><path class="bolt" d="M9.5 2L4.25 8.75H8L6.5 14l5.25-6.75H8L9.5 2z" /></svg
						>
					</g>
				</svg>
			</div>
			<div class="uc-head">
				<p class="label num"><span class="n">1.2 </span>Webhooks + Schedules</p>
				<h3 class="item-title">Wake agents on webhooks or schedules</h3>
				<p class="copy">
					GitHub, Stripe, Grafana, or a clock. The machine wakes, runs the prompt, and reports back.
				</p>
			</div>
		</article>

		<!-- 1.3 Permissionless -->
		<article class="uc-card">
			<div class="stage" bind:this={stages[2]} use:pl.picture.frame>
				<svg class="pic" viewBox="0 0 360 200" aria-hidden="true">
					<path class="w" d="M224 100H264" />
					<path class="w lit" class:on={pl.step >= 8} pathLength="1" d="M264 100H224" />
					<g class="box" class:bad={wrecked}>
						<rect class="edge" x="24" y="36" width="200" height="128" rx="12" />
						{@render sandboxHead(24, 36, 200)}
						<svg x="38" y="74" width="20" height="20" viewBox="0 0 24 24"
							><path class="mark" d={claude.paths[0]} fill-rule="evenodd" /></svg
						>
						{#each ROWS as r, k (r.y)}
							<rect
								class="row"
								class:broke={wrecked && pl.step >= 3 + Math.ceil(k / 2)}
								style:--fall={r.fall}
								x="70"
								y={r.y}
								width={r.w}
								height="8"
								rx="2"
							/>
						{/each}
					</g>
					<circle class="port" cx="224" cy="100" r="3.25" />
					<g class="snap" class:on={pl.step >= 8}>
						<rect x="264" y="68" width="72" height="64" rx="10" />
						<path class="pw-a" d="M300 92V82A10 10 0 0 0 290 92Z" />
						<path class="pw-b" d="M300 92V102A10 10 0 0 0 310 92Z" />
						<text x="300" y="121" text-anchor="middle">21:25</text>
					</g>
				</svg>
			</div>
			<div class="uc-head">
				<p class="label num"><span class="n">1.3 </span>Permissionless</p>
				<h3 class="item-title">Run permissionless with undo</h3>
				<p class="copy">
					Isolated Linux microVMs with snapshots. If an agent breaks the machine, rewind the disk.
				</p>
			</div>
		</article>

		<!-- 1.4 No migration needed -->
		<article class="uc-card">
			<div class="stage stage--foot nm" bind:this={stages[3]} use:nm.picture.frame>
				<svg class="pic" viewBox="0 0 360 210" aria-hidden="true">
					<defs>
						<linearGradient id="uc-lap-fade" x1="0" y1="0" x2="0" y2="1">
							<stop offset="0" stop-color="#fff" stop-opacity="0.75" />
							<stop offset="1" stop-color="#fff" stop-opacity="0.15" />
						</linearGradient>
						<mask id="uc-lap-mask" maskUnits="userSpaceOnUse" x="0" y="160" width="360" height="50">
							<rect x="0" y="160" width="360" height="50" fill="url(#uc-lap-fade)" />
						</mask>
					</defs>
					<g mask="url(#uc-lap-mask)">
						<rect class="lap" x="80" y="172" width="200" height="80" rx="12" />
						<circle class="cam" cx="180" cy="178" r="1.75" />
					</g>
					<g class="box" class:open={nm.step < FORMED}>
						<rect class="edge" x={BOX.x} y={BOX.y} width={BOX.w} height={BOX.h} rx="12" />
						{@render sandboxHead(BOX.x, BOX.y, BOX.w)}
						{#each BLOCKS as b (b.name)}
							<g class="blk" class:laid={nm.step >= b.at + 3}>
								<rect x={b.x} y={b.y} width={b.w} height={b.h} rx="4" />
								<text x={b.x + b.w / 2} y={b.y + b.h / 2 + 3.2} text-anchor="middle">{b.name}</text>
							</g>
						{/each}
					</g>
					{#each BLOCKS as b (b.name)}
						{@const out = nm.step >= b.at}
						<g
							class="tri"
							class:fly={out && nm.step < b.at + 3}
							style:transform="translate({out ? b.x + b.w / 2 : b.ex}px, {out
								? b.y + b.h / 2
								: 184}px)"
						>
							<path d="M0 -5.5L6 5H-6Z" />
							<text x={b.left ? -10 : 10} y="4" text-anchor={b.left ? 'end' : 'start'}
								>{b.name}</text
							>
						</g>
					{/each}
				</svg>
			</div>
			<div class="uc-head">
				<p class="label num"><span class="n">1.4 </span>Local workflow</p>
				<h3 class="item-title">Bring your existing setup</h3>
				<p class="copy">
					<code>repose run</code> syncs your repo, skills, and MCPs. Localhost ports open on your
					laptop.
				</p>
			</div>
		</article>
	</div>
</div>

<style>
	.uc-grid {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 2.5rem 1.5rem;
		padding-bottom: 2.25rem;
	}
	@media (min-width: 960px) {
		.uc-grid {
			grid-template-columns: repeat(2, minmax(0, 1fr));
			row-gap: 3rem;
		}
	}
	.uc-card {
		display: flex;
		flex-direction: column;
		gap: 1.25rem;
		min-width: 0;
	}
	.uc-head :global(.copy) {
		margin-top: 0.4rem;
	}
	.uc-head code {
		font-family: var(--hk-font-mono);
		font-size: 0.9em;
	}

	.stage {
		position: relative;
		display: grid;
		place-items: center;
		height: 15rem;
		padding: 1rem;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: var(--surface);
		overflow: hidden;
	}
	/* In the dark scheme the stage is a step off the page, not a surface. */
	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .stage {
			background: var(--stage);
		}
	}
	:global(:root[data-theme='dark']) .stage,
	:global(:root.dark) .stage {
		background: var(--stage);
	}
	.stage--foot {
		padding-bottom: 0;
		place-items: end center;
	}
	.pic {
		display: block;
		width: 100%;
		height: 100%;
		max-width: 26rem;
		overflow: visible;
	}
	.stage--foot .pic {
		height: calc(100% - 0.25rem);
	}
	.pic text {
		font-family: var(--font-mono);
		font-size: 11px;
	}

	/* The pictures' parts, as AttachHub draws them. */
	.w {
		fill: none;
		stroke: var(--rule);
		stroke-width: 1.25;
	}
	.lit {
		stroke: var(--pic-accent);
		stroke-width: 2;
		stroke-dasharray: 1;
		stroke-dashoffset: 1;
		transition: stroke-dashoffset 0.6s cubic-bezier(0.33, 1, 0.68, 1);
	}
	.lit.on {
		stroke-dashoffset: 0;
	}
	.box > .edge {
		fill: var(--surface);
		stroke: color-mix(in srgb, var(--pic-ink) 22%, transparent);
		stroke-width: 1.25;
		transition: stroke 0.2s ease;
	}
	.box.bad > .edge {
		stroke: var(--pic-stop);
	}
	.box.open > .edge {
		stroke: var(--rule-strong);
		stroke-dasharray: 4 3;
	}
	.box.open .hname {
		fill: var(--pic-dim);
	}
	.sep {
		stroke: var(--rule);
	}
	.cloud {
		fill: none;
		stroke: var(--pic-dim);
		stroke-width: 1.6;
		stroke-linejoin: round;
	}
	.pic .hname {
		font-family: inherit;
		font-size: 11.5px;
		font-weight: 600;
		fill: var(--pic-ink);
	}
	.port {
		fill: var(--surface);
		stroke: var(--pic-accent);
		stroke-width: 1.25;
	}
	.t rect {
		fill: var(--surface);
		stroke: var(--rule);
		transition: stroke 0.2s ease;
	}
	.t {
		color: var(--pic-dim);
		fill: var(--pic-dim);
		transition: color 0.2s ease;
	}
	.t.on {
		color: var(--pic-ink);
		fill: var(--pic-ink);
	}
	.t.on rect {
		stroke: var(--pic-accent);
		stroke-width: 1.5;
	}
	.mark {
		fill: var(--pic-ink);
	}

	/* 1.1 */
	.badge {
		fill: var(--pic-stop);
		stroke: var(--surface);
		stroke-width: 2;
		opacity: 0;
		transition: opacity 0.2s ease;
	}
	.badge.on {
		opacity: 1;
	}
	.pkt {
		opacity: 0;
		transform: translate(76px, 100px);
	}
	.pkt.go {
		opacity: 1;
		transform: translate(158px, 100px);
		transition:
			transform 0.6s cubic-bezier(0.4, 0, 0.2, 1),
			opacity 0.15s ease;
	}
	.pkt.in {
		opacity: 0;
	}
	.pkt rect {
		fill: var(--pic-accent);
	}
	.pkt text {
		font-size: 9px;
		fill: var(--surface);
	}
	.fade {
		opacity: 0;
		transition: opacity 0.25s ease;
	}
	.fade.on {
		opacity: 1;
	}
	.pic .skill {
		fill: var(--pic-accent);
	}
	.work {
		fill: var(--sh-light);
		transform: scaleX(0);
		transform-box: fill-box;
		transform-origin: left center;
		transition: transform 0.45s cubic-bezier(0.33, 1, 0.68, 1);
	}
	.work.on {
		transform: scaleX(1);
	}

	/* 1.2 */
	.row {
		fill: var(--sh-light);
		transform-box: fill-box;
		transform-origin: center;
		transition:
			transform 0.45s cubic-bezier(0.33, 1, 0.68, 1),
			fill 0.2s ease;
	}
	.row.broke {
		fill: var(--pic-stop);
		transform: var(--fall);
	}
	.snap rect {
		fill: var(--surface);
		stroke: var(--rule);
		transition: stroke 0.2s ease;
	}
	.snap .pw-a {
		fill: var(--sh-grey);
		transition: fill 0.2s ease;
	}
	.snap .pw-b {
		fill: var(--sh-light);
	}
	.snap text {
		fill: var(--pic-dim);
		transition: fill 0.2s ease;
	}
	.snap.on rect {
		stroke: var(--pic-accent);
		stroke-width: 1.5;
	}
	.snap.on .pw-a {
		fill: var(--pic-accent);
	}
	.snap.on text {
		fill: var(--pic-ink);
	}

	/* 1.3: the question as Slack shows it, harmonized to the unified Neutral Zinc ladder. */
	.sk {
		--sk-bg: var(--hk-surface, #ffffff);
		--sk-card: var(--hk-surface-2, #f4f4f5);
		--sk-fg: var(--hk-text, #18181b);
		--sk-dim: var(--hk-text-2, #52525b);
		--sk-line: var(--hk-border, #e4e4e7);
		--sk-soft: var(--hk-surface-2, #f4f4f5);
		position: relative;
		display: flex;
		gap: 0.6rem;
		width: min(100%, 21rem);
		padding: 0.85rem 0.9rem 0.95rem;
		border: 1px solid var(--sk-line);
		border-radius: 8px;
		background: var(--sk-bg);
		color: var(--sk-fg);
		font-family: var(--hk-font-sans);
		font-size: 0.8125rem;
		line-height: 1.4;
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .sk {
			--sk-bg: #111113;
			--sk-card: #18181b;
			--sk-fg: #f4f4f5;
			--sk-dim: #a1a1aa;
			--sk-line: #27272a;
			--sk-soft: #27272a;
		}
	}
	:global(:root[data-theme='dark']) .sk,
	:global(:root.dark) .sk {
		--sk-bg: #111113;
		--sk-card: #18181b;
		--sk-fg: #f4f4f5;
		--sk-dim: #a1a1aa;
		--sk-line: #27272a;
		--sk-soft: #27272a;
	}
	.sk p {
		margin: 0;
	}
	.sk-av {
		flex: none;
		display: grid;
		place-items: center;
		width: 36px;
		height: 36px;
		border: 1px solid var(--sk-line);
		border-radius: 6px;
		background: var(--sk-bg);
	}
	.sk-av svg {
		width: 22px;
		height: 22px;
	}
	.sk-av .mother {
		fill: var(--sk-fg);
	}
	.sk-av .daughter {
		fill: var(--hk-accent);
	}
	.sk-main {
		min-width: 0;
		flex: 1;
	}
	.sk-who {
		display: flex;
		align-items: baseline;
		gap: 0.35rem;
		color: var(--sk-dim);
		font-size: 0.6875rem;
	}
	.sk-who b {
		color: var(--sk-fg);
		font-size: 0.8125rem;
	}
	.sk-app {
		padding: 0 0.2rem;
		border-radius: 2px;
		background: var(--sk-soft);
		font-size: 0.5625rem;
		font-weight: 700;
	}
	.sk-title {
		margin-top: 0.3rem !important;
		font-weight: 700;
		font-size: 0.875rem;
	}
	.sk-ask {
		display: flex;
		align-items: center;
		gap: 0.6rem;
		margin-top: 0.5rem;
		padding: 0.5rem 0.65rem;
		border: 1px solid var(--sk-line);
		border-radius: 6px;
		background: var(--sk-card);
	}
	.sk-cf {
		flex: none;
		color: #f38020;
	}
	.sk-what {
		display: flex;
		flex-direction: column;
		min-width: 0;
		line-height: 1.3;
	}
	.sk-what b {
		font-size: 0.875rem;
	}
	.sk-what code {
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
	}
	.sk-for {
		margin-left: auto;
		color: var(--sk-dim);
		font-size: 0.75rem;
		white-space: nowrap;
	}
	.sk-act {
		position: relative;
		display: grid;
		margin-top: 0.65rem;
	}
	.sk-btns,
	.sk-done {
		grid-area: 1 / 1;
		transition: opacity 0.25s ease;
	}
	.sk-btns {
		display: flex;
		gap: 0.45rem;
	}
	.sk-done {
		align-self: center;
		color: var(--sk-dim);
	}
	.gone {
		opacity: 0;
	}
	.sk-btn {
		padding: 0.2rem 0.75rem;
		border: 1px solid var(--sk-line);
		border-radius: 4px;
		font-size: 0.75rem;
		font-weight: 700;
		transition: background-color 0.12s ease;
	}
	.sk-btn.press {
		background: var(--sk-soft);
	}
	.cursor {
		position: absolute;
		top: 0.6rem;
		left: 1.6rem;
		fill: var(--sk-fg);
		stroke: var(--sk-bg);
		stroke-width: 1.2;
		opacity: 0;
		transform: translate(5.5rem, 2.5rem);
		transition:
			transform 0.6s cubic-bezier(0.4, 0, 0.2, 1),
			opacity 0.2s ease;
	}
	.cursor.show {
		opacity: 1;
	}
	.cursor.at {
		transform: translate(0, 0);
	}
	.cursor.at.press {
		transform: translate(0, 0) scale(0.85);
	}

	/* 1.4 */
	.lap {
		fill: var(--surface);
		stroke: var(--pic-dim);
		stroke-width: 4;
	}
	.cam {
		fill: var(--pic-dim);
	}
	.blk rect {
		fill: transparent;
		stroke: var(--rule-strong);
		stroke-dasharray: 3 3;
		transition: fill 0.3s ease;
	}
	.blk text {
		font-size: 9.5px;
		fill: var(--pic-ink);
		opacity: 0;
		transition: opacity 0.3s ease;
	}
	.blk.laid rect {
		fill: var(--blk-fill);
		stroke: var(--blk-edge);
		stroke-dasharray: none;
	}
	.nm {
		--blk-fill: #f4f4f5;
		--blk-edge: #e4e4e7;
	}
	/* Dark: clean one-step-up zinc surface (#18181b on #111113) with #27272a hairline (I-2623). */
	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .nm {
			--blk-fill: #18181b;
			--blk-edge: #27272a;
		}
	}
	:global(:root[data-theme='dark']) .nm,
	:global(:root.dark) .nm {
		--blk-fill: #18181b;
		--blk-edge: #27272a;
	}
	.blk.laid text {
		opacity: 1;
	}
	.tri {
		fill: var(--pic-accent);
		opacity: 0;
	}
	.tri.fly {
		opacity: 1;
		transition: transform 0.95s cubic-bezier(0.45, 0, 0.25, 1);
	}
	.tri text {
		font-size: 10px;
	}
	/* A name goes as its triangle reaches its block. */
	.tri.fly text {
		animation: name-out 0.95s ease-in forwards;
	}
	@keyframes name-out {
		0%,
		70% {
			opacity: 1;
		}
		100% {
			opacity: 0;
		}
	}

	@media (max-width: 639.98px) {
		.stage {
			height: 13rem;
			padding: 0.75rem;
		}
		.stage--foot {
			padding-bottom: 0;
		}
		.pic text {
			font-size: 12.5px;
		}
		.pic .hname {
			font-size: 13px;
		}
		.pic .blk text {
			font-size: 9.5px;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.stage * {
			transition: none !important;
		}
	}
</style>
