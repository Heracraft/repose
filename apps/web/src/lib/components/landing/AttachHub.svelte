<!--
  04 No lock-in, third Hub (docs/LANDING-BRIEF.md, section 04). Three
  layers, no sentences:
  - left, where you work from: a terminal and a phone as plain glyphs,
    Claude, Cursor and JetBrains by their marks;
  - middle, your sandbox, small, holding your own agent setup, drawn not
    named: the lead on the left, dotted cables to its workers in rows,
    and the tools they use in the box's head. Wires come in to one
    door and leave by one door: many into one, one out to many (owner,
    2026-11-28: the converging lines of Hub+ were the point);
  - right, the model makers: Anthropic, OpenAI, DeepSeek, Google, and a
    local model through Ollama. Only the makers a setup uses are wired.
  Each beat a frontend connects and the whole setup shows at once: every
  line in and out draws together in a quarter second, then the frame
  holds still, so "Claude Code on Anthropic, a builder on DeepSeek" reads
  at a glance, with nothing to wait for (owner, 2026-11-28). Four real setups (sourced 2026-11-28: Claude
  Code docs, openai/codex-plugin-cc, opencode's per-agent models, PAL
  MCP's clink, steipete's Gemini gist, herdr):
  1. Claude Code leading Codex and opencode on DeepSeek, with GitHub, a
     browser (Playwright MCP) and Postgres;
  2. Codex leading opencode on DeepSeek and Gemini CLI (PAL MCP's
     clink), with GitHub and Linear;
  In every setup the lines leave the box in the makers' order, so none
  cross.
  3. Claude Code leading Gemini CLI and pi on a local model, with GitHub
     and Sentry;
  4. three CLIs in stacked panes, no lead, with GitHub.
  Council rounds 1 and 2 (message, craft, first look; 2026-11-28) set the
  pairing lines, the names, the lead tile, the panes, the badges and the
  folder's landing. Reduced motion: the first setup, every line drawn.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { agentMarks } from '$lib/components/illustrations/marks';
	import { brandMarks, type BrandMark } from '$lib/components/illustrations/brandMarks';
	import PauseButton from './PauseButton.svelte';
	import { Picture } from './motion.svelte';

	type Glyph = 'term' | 'phone' | 'browser' | 'folder';
	type Part = { name: string; brand?: BrandMark; agent?: string; glyph?: Glyph };
	const fronts: Part[] = [
		{ name: 'Terminal', glyph: 'term' },
		{ name: 'Claude Desktop', brand: 'claude' },
		{ name: 'Cursor', brand: 'cursor' },
		{ name: 'JetBrains', brand: 'jetbrains' },
		{ name: 'Your phone', glyph: 'phone' }
	];
	const makers: Part[] = [
		{ name: 'Anthropic', brand: 'anthropic' },
		{ name: 'OpenAI', brand: 'openai' },
		{ name: 'DeepSeek', brand: 'deepseek' },
		{ name: 'Google', brand: 'googlegemini' },
		{ name: 'A local model with Ollama', brand: 'ollama' }
	];
	const [ANT, OAI, DS, GOO, LOCAL] = [0, 1, 2, 3, 4];
	type Agent = { agent: string; label: string; by: number };
	const A = (agent: string, by: number, label = agent): Agent => ({ agent, label, by });
	const GH: Part = { name: 'GitHub', brand: 'github' };
	type Setup = { front: number; head?: Agent; workers: Agent[]; tools: Part[] };
	const setups: Setup[] = [
		{
			front: 1,
			head: A('Claude Code', ANT),
			workers: [A('Codex', OAI), A('opencode', DS)],
			tools: [
				GH,
				{ name: 'A browser, through Playwright', glyph: 'browser' },
				{ name: 'Postgres', brand: 'postgresql' }
			]
		},
		{
			front: 0,
			head: A('Codex', OAI),
			workers: [A('opencode', DS), A('Gemini CLI', GOO, 'Gemini')],
			tools: [GH, { name: 'Linear', brand: 'linear' }]
		},
		{
			front: 4,
			head: A('Claude Code', ANT),
			workers: [A('Gemini CLI', GOO, 'Gemini'), A('pi', LOCAL)],
			tools: [GH, { name: 'Sentry', brand: 'sentry' }]
		},
		{
			front: 2,
			workers: [A('Claude Code', ANT), A('Codex', OAI), A('opencode', DS)],
			tools: [GH]
		}
	];
	// Each setup's agents in the order they light: the lead, then its workers.
	const crew = (st: Setup) => (st.head ? [st.head, ...st.workers] : st.workers);

	let cur = $state(0);
	let live = $state(false);
	const setup = $derived(setups[cur]);
	let root: HTMLDivElement;

	// A setup shows whole and at once: every line draws together, then the
	// frame holds still until the next one.
	const BEAT_MS = 2800;

	type P = { x: number; y: number };
	type Box = { x: number; y: number; w: number; h: number };
	type Geo = { w: number; h: number; v: boolean; L: P[]; R: P[]; box: Box; t: number };
	// The box hugs what it holds (owner, 2026-11-28: too much empty space).
	const BW = 240;
	const BH = 172;
	function geo(v: boolean): Geo {
		if (!v) {
			const h = 340;
			const col = (n: number, x: number) =>
				Array.from({ length: n }, (_, i) => ({ x, y: 38 + ((h - 76) * i) / (n - 1) }));
			return {
				w: 900,
				h,
				v,
				L: col(5, 40),
				R: col(5, 860),
				box: { x: 450 - BW / 2, y: 170 - BH / 2, w: BW, h: BH },
				t: 48
			};
		}
		const w = 360;
		const h = 470;
		const row = (n: number, y: number) =>
			Array.from({ length: n }, (_, i) => ({ x: 34 + ((w - 68) * i) / (n - 1), y }));
		return {
			w,
			h,
			v,
			L: row(5, 34),
			R: row(5, h - 34),
			box: { x: 180 - BW / 2, y: 225 - BH / 2, w: BW, h: BH },
			t: 44
		};
	}
	const wide = geo(false);
	const tall = geo(true);

	// Inside the box, from its top left.
	const HEAD_H = 32;
	const LEAD = { x: 52, y: 96, s: 42 };
	const WORK_X = 130;
	const CHIP_R = 16;
	const workYs = (n: number) => (n === 2 ? [80, 122] : [60, 101, 142]);
	const PANE_X = 20;

	type Spot = { c: P; lead: boolean };
	function spots(g: Geo, st: Setup): Spot[] {
		const { x: bx, y: by } = g.box;
		const res: Spot[] = [];
		if (st.head) res.push({ c: { x: bx + LEAD.x, y: by + LEAD.y }, lead: true });
		const ys = workYs(st.workers.length);
		const cxw = st.head ? bx + WORK_X : bx + PANE_X + 32;
		st.workers.forEach((_, i) => res.push({ c: { x: cxw, y: by + ys[i] }, lead: false }));
		return res;
	}
	function toolSpots(g: Geo, st: Setup): P[] {
		const { x: bx, y: by, w: bw } = g.box;
		return st.tools.map((_, i) => ({
			x: bx + bw - 20 - (st.tools.length - 1 - i) * 24,
			y: by + 16
		}));
	}
	function s(a: P, b: P, v: boolean) {
		if (!v) {
			const m = (a.x + b.x) / 2;
			return `M${a.x} ${a.y}C${m} ${a.y} ${m} ${b.y} ${b.x} ${b.y}`;
		}
		const m = (a.y + b.y) / 2;
		return `M${a.x} ${a.y}C${a.x} ${m} ${b.x} ${m} ${b.x} ${b.y}`;
	}
	const inDoor = (g: Geo) =>
		g.v ? { x: g.box.x + g.box.w / 2, y: g.box.y } : { x: g.box.x, y: g.box.y + g.box.h / 2 };
	const inWire = (g: Geo, i: number) => {
		const d = inDoor(g);
		const p = g.L[i];
		if (g.v) {
			const a = { x: p.x, y: p.y + g.t / 2 };
			const m = (a.y + d.y) / 2;
			return `M${a.x} ${a.y}C${a.x} ${m} ${d.x} ${m} ${d.x} ${d.y}`;
		}
		return s({ x: p.x + g.t / 2, y: p.y }, d, false);
	};
	// Many into one, and one out to many: every maker's wire leaves the
	// box by the same door.
	const outDoor = (g: Geo) =>
		g.v
			? { x: g.box.x + g.box.w / 2, y: g.box.y + g.box.h }
			: { x: g.box.x + g.box.w, y: g.box.y + g.box.h / 2 };
	const outWire = (g: Geo, j: number) =>
		s(
			outDoor(g),
			g.v ? { x: g.R[j].x, y: g.R[j].y - g.t / 2 } : { x: g.R[j].x - g.t / 2, y: g.R[j].y },
			g.v
		);
	function cable(lead: P, w: P) {
		const sx = lead.x + LEAD.s / 2;
		const ex = w.x - CHIP_R;
		const m = (sx + ex) / 2;
		return `M${sx} ${lead.y}C${m} ${lead.y} ${m} ${w.y} ${ex} ${w.y}`;
	}

	// The loop runs through the page's motion controller (I-666), so the
	// visitor can pause it (WCAG 2.2.2) and it holds out of view, under the
	// pointer or focus. A held setup stays lit where it is.
	const picture = new Picture();
	onMount(() => {
		if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
		let timer = 0;
		picture.start(root, (m) => {
			clearInterval(timer);
			if (m !== 'play') return;
			live = true;
			timer = window.setInterval(() => (cur = (cur + 1) % setups.length), BEAT_MS);
		});
		return () => {
			picture.stop();
			clearInterval(timer);
		};
	});
</script>

{#snippet glyph(kind: Glyph)}
	<g
		fill="none"
		stroke="currentColor"
		stroke-width="1.7"
		stroke-linecap="round"
		stroke-linejoin="round"
	>
		{#if kind === 'term'}
			<rect x="2.5" y="4" width="19" height="16" rx="2" />
			<path d="M7 10l3 2.5L7 15M12.5 15.5H17" />
		{:else if kind === 'phone'}
			<rect x="6.5" y="2" width="11" height="20" rx="2.2" />
			<path d="M10.5 18.6h3" />
		{:else if kind === 'browser'}
			<rect x="2.5" y="4" width="19" height="16" rx="2" />
			<path d="M2.5 9h19" />
		{:else}
			<path d="M2.5 5.5h7l2.2 2.5h9.8v11.5h-19z" />
		{/if}
	</g>
{/snippet}

{#snippet mark(p: Part)}
	{#if p.brand}
		<path
			d={brandMarks[p.brand].d}
			fill="currentColor"
			fill-rule={'evenodd' in brandMarks[p.brand] ? 'evenodd' : undefined}
		/>
	{:else if p.agent}
		{@const a = agentMarks.find((m) => m.name === p.agent)!}
		{#each a.paths as d (d)}<path
				{d}
				fill="currentColor"
				fill-rule={a.evenodd ? 'evenodd' : undefined}
			/>{/each}
	{:else if p.glyph}
		{@render glyph(p.glyph)}
	{/if}
{/snippet}

{#snippet logo(p: Part, c: P, sz: number)}
	<svg x={c.x - sz / 2} y={c.y - sz / 2} width={sz} height={sz} viewBox="0 0 24 24"
		><title>{p.name}</title>{@render mark(p)}</svg
	>
{/snippet}

{#snippet tile(p: Part, c: P, size: number, on: boolean, delay = 0)}
	<g
		transform="translate({c.x - size / 2} {c.y - size / 2})"
		class="t"
		class:on
		style:--d="{delay}s"
	>
		<rect width={size} height={size} rx={size / 4} />
		{@render logo(p, { x: size / 2, y: size / 2 }, size * 0.46)}
	</g>
{/snippet}

<!-- An agent: its own mark, no frame, and its name. The line it draws
     out of the box says which maker it runs on. -->
{#snippet agentAt(a: Agent, sp: Spot)}
	{@const c = sp.c}
	{@const r = sp.lead ? LEAD.s / 2 : CHIP_R}
	<g class="ag" class:lead={sp.lead}>
		{@render logo({ name: a.label, agent: a.agent }, c, sp.lead ? 34 : 24)}
		<text
			class="name"
			x={sp.lead ? c.x : c.x + r + 6}
			y={sp.lead ? c.y + r + 14 : c.y + 4}
			text-anchor={sp.lead ? 'middle' : 'start'}>{a.label}</text
		>
	</g>
{/snippet}

{#snippet pic(g: Geo)}
	{@const sp = spots(g, setup)}
	{@const team = crew(setup)}
	<svg viewBox="0 0 {g.w} {g.h}" class="hub-svg" class:tall={g.v} aria-hidden="true">
		{#each fronts as f, i (f.name)}<path class="w" d={inWire(g, i)} />{/each}
		{#each makers as m, j (m.name)}<path class="w" d={outWire(g, j)} />{/each}

		<g class="box">
			<rect x={g.box.x} y={g.box.y} width={g.box.w} height={g.box.h} rx="16" />
			<path class="sep" d="M{g.box.x} {g.box.y + HEAD_H}h{g.box.w}" />
			<svg x={g.box.x + 12} y={g.box.y + 7} width="18" height="18" viewBox="0 0 24 24"
				><path
					d="M7 18.5h10.5a4 4 0 0 0 .6-7.96A5.5 5.5 0 0 0 7.4 9.1 4.7 4.7 0 0 0 7 18.5z"
					fill="none"
					stroke="currentColor"
					stroke-width="1.6"
					stroke-linejoin="round"
				/></svg
			>
			<text class="hname" x={g.box.x + 36} y={g.box.y + 21}>your sandbox</text>
		</g>

		{#key cur}
			<g class="board">
				<!-- The tools this setup uses, in the box's head. -->
				{#each toolSpots(g, setup) as tp, i (setup.tools[i].name)}
					<g class="tool">{@render logo(setup.tools[i], tp, 15)}</g>
				{/each}

				{#if setup.head}
					{#each setup.workers as w, i (w.label)}
						<path class="cable" d={cable(sp[0].c, sp[i + 1].c)} />
					{/each}
				{:else}
					<!-- No lead: three agents in stacked panes, as tmux splits them. -->
					<g class="panes">
						<rect
							x={g.box.x + PANE_X}
							y={g.box.y + 42}
							width={g.box.w - PANE_X - 40}
							height="120"
							rx="10"
						/>
						{#each [82, 122] as y (y)}
							<path d="M{g.box.x + PANE_X} {g.box.y + y}h{g.box.w - PANE_X - 40}" />
						{/each}
					</g>
				{/if}

				{#if live}
					{#each team as a, k (k)}
						<path class="w lit" pathLength="1" d={outWire(g, a.by)} />
					{/each}
				{/if}

				{#each team as a, k (k)}{@render agentAt(a, sp[k])}{/each}

				{#if live}
					<path class="w lit" pathLength="1" d={inWire(g, setup.front)} />
				{/if}
			</g>
		{/key}

		<circle class="port" cx={inDoor(g).x} cy={inDoor(g).y} r="3.25" />
		<circle class="port" cx={outDoor(g).x} cy={outDoor(g).y} r="3.25" />
		{#each fronts as f, i (f.name)}{@render tile(f, g.L[i], g.t, live && setup.front === i)}{/each}
		{#each makers as m, j (m.name)}
			{@const k = team.findIndex((a) => a.by === j)}
			{@render tile(m, g.R[j], g.t, live && k >= 0, 0)}
		{/each}
	</svg>
{/snippet}

<div class="hub-frame" use:picture.frame>
	<PauseButton {picture} name="attach" />
	<div
		class="hub-pic"
		data-testid="attach-mix"
		bind:this={root}
		role="img"
		aria-label="Attach to your sandbox from a terminal, Claude Desktop, Cursor, JetBrains or your phone, and your config comes with you. Inside runs your own agent setup, each agent on its own maker: Claude Code on Anthropic leading Codex on OpenAI and opencode on DeepSeek, with GitHub, a browser and Postgres; or Codex leading opencode and Gemini; or three CLIs side by side."
	>
		{@render pic(wide)}
		{@render pic(tall)}
	</div>
</div>

<style>
	/* The pause control's right edge on the text line. In the tall picture
	   the front tiles reach the corner, so the control sits above them. */
	.hub-frame {
		--pause-r: 0px;
		--pause-y: 0px;
	}
	.hub-frame:has(:global(.pic-pause)) {
		padding-top: 2.5rem;
	}
	@media (min-width: 720px) {
		.hub-frame {
			--pause-y: 8px;
		}
		.hub-frame:has(:global(.pic-pause)) {
			padding-top: 0;
		}
	}
	.hub-pic {
		padding-bottom: 2.5rem;
	}
	.hub-svg {
		display: block;
		width: 100%;
		height: auto;
		margin-inline: auto;
		overflow: visible;
	}
	.hub-svg:not(.tall) {
		display: none;
		max-width: 900px;
	}
	.hub-svg.tall {
		max-width: 420px;
	}
	@media (min-width: 720px) {
		.hub-svg:not(.tall) {
			display: block;
		}
		.hub-svg.tall {
			display: none;
		}
	}
	.w {
		fill: none;
		stroke: var(--rule);
		stroke-width: 1.25;
	}
	.lit {
		fill: none;
		stroke: var(--pic-accent);
		stroke-width: 2;
		stroke-dasharray: 1;
		stroke-dashoffset: 1;
		animation: draw 0.3s cubic-bezier(0.33, 1, 0.68, 1) var(--d, 0s) forwards;
	}
	@keyframes draw {
		to {
			stroke-dashoffset: 0;
		}
	}
	/* The sandbox is a plain surface with a neutral edge; blue is kept
	   for what is live (lines, ports, the agent whose turn it is). */
	.box > rect {
		fill: var(--surface);
		stroke: color-mix(in srgb, var(--pic-ink) 22%, transparent);
		stroke-width: 1.25;
	}
	.box {
		color: var(--pic-dim);
	}
	.sep {
		stroke: var(--rule);
	}
	text {
		font-family: var(--font-mono);
	}
	.hname {
		font-family: inherit;
		font-size: 12.5px;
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
		transition: stroke 0.2s var(--d, 0s);
	}
	.t {
		color: var(--pic-dim);
		transition: color 0.2s var(--d, 0s);
	}
	.t.on {
		color: var(--pic-ink);
	}
	.t.on rect {
		stroke: var(--pic-accent);
		stroke-width: 1.5;
	}

	/* The setup: everything in it shows at once; only the lines move. */
	.board {
		animation: fade 0.15s ease-out both;
	}
	@keyframes fade {
		from {
			opacity: 0;
		}
	}
	.ag {
		color: var(--pic-ink);
	}
	.name {
		font-size: 10.5px;
		fill: var(--pic-dim);
	}
	.cable {
		fill: none;
		stroke: var(--pic-accent);
		stroke-width: 1.4;
		stroke-linecap: round;
		stroke-dasharray: 1.5 3;
	}
	.panes rect,
	.panes path {
		fill: none;
		stroke: var(--rule);
	}
	.tool {
		color: var(--pic-dim);
	}
	@media (prefers-reduced-motion: reduce) {
		.board {
			animation: none;
		}
		.lit {
			animation: none;
			stroke-dashoffset: 0;
		}
	}
</style>
