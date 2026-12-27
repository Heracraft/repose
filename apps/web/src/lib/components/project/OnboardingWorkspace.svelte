<script lang="ts">
	// The Workspace scene, the walkthrough's third and the whole of the
	// post-CLI nudge. Workspace as it stands, three panes wide: the sidebar
	// with a group of named threads, one finished and one open; the open
	// thread, sharp, under its own title, with one agent's turn folded into
	// its trace; and the
	// edge of the split pane, a document's lines under Preview and Code. In
	// the composer the agent's mark changes and a prompt types itself: a
	// second agent
	// picks up where the first stopped. It plays once and rests on its last
	// frame, which reduced motion shows. A picture, hidden from a screen
	// reader.
	import { agentMarks, type Mark } from '$lib/components/illustrations/marks';

	let {
		slug,
		compact = false,
		desktop = false
	}: {
		slug: string;
		/** The nudge's short stage: the turn's last line and the composer. */
		compact?: boolean;
		/** Draws a quiet 18px native window titlebar strip above the three panes. */
		desktop?: boolean;
	} = $props();

	const mark = (name: string): Mark => agentMarks.find((m) => m.name === name) ?? agentMarks[0];
	const first = { name: 'Gemini 4 Neon', mark: mark('Gemini CLI') };
	const second = { name: 'Pi', mark: mark('pi') };
	const PROMPT = 'Review that fix';
</script>

{#snippet glyph(m: Mark)}
	<svg class="mark" viewBox="0 0 24 24">
		{#each m.paths as d (d)}
			<path {d} fill-rule={m.evenodd ? 'evenodd' : undefined} />
		{/each}
	</svg>
{/snippet}

{#snippet chevron()}
	<svg class="chev" viewBox="0 0 12 12"><path d="M4.5 2.5L8 6l-3.5 3.5" /></svg>
{/snippet}

<div class="scene" class:compact class:desktop={desktop && !compact} aria-hidden="true">
	{#if desktop && !compact}
		<div class="winbar">
			<span class="dots"><i></i><i></i><i></i></span>
		</div>
	{/if}
	<div class="panes">
	<!-- The sidebar: a group, its threads, then the ungrouped ones. -->
	<div class="side">
		<div class="group">
			<svg class="layers" viewBox="0 0 16 16">
				<path d="M8 2.5l5.5 3L8 8.5l-5.5-3zM2.5 8.5L8 11.5l5.5-3M2.5 11L8 14l5.5-3" />
			</svg>
			<span class="name">Date handling</span>
			<span class="count">2</span>
		</div>
		<div class="threads">
			<div class="t">
				<svg class="done" viewBox="0 0 12 12"><path d="M2.5 6.5l2.5 2.5 4.5-5" /></svg>
				<span class="name">Add ISO weeks</span>
			</div>
			<div class="t on">
				<span class="name">Fix date tests</span>
			</div>
		</div>
		<span class="bar bar-h"></span>
		<span class="bar" style:width="82%"></span>
		<span class="bar" style:width="64%"></span>
		<span class="bar" style:width="74%"></span>
	</div>

	<div class="canvas">
		{#if !compact}
			<!-- The thread's bar: the machine, then the thread the sidebar marks. -->
			<div class="head">
				<svg class="panel" viewBox="0 0 16 16">
					<rect x="2" y="3" width="12" height="10" rx="1.5" />
					<path d="M6 3v10" />
				</svg>
				<span class="machine">{slug}</span>
				<span class="sep">/</span>
				<span class="name title">Fix date tests</span>
			</div>
		{/if}
		<div class="thread">
			{#if !compact}
				<!-- The turn before, scrolled under the bar: a tall stage (a
				     phone) shows its last lines, a short one cuts them. -->
				<div class="earlier">
					<span class="bar" style:width="80%"></span>
					<span class="bar" style:width="90%"></span>
					<span class="bar" style:width="52%"></span>
					<span class="bar gap" style:width="86%"></span>
					<span class="bar" style:width="70%"></span>
					<span class="bar" style:width="40%"></span>
					<span class="bar gap" style:width="94%"></span>
					<span class="bar" style:width="78%"></span>
					<span class="bar" style:width="34%"></span>
					<span class="bar gap" style:width="84%"></span>
					<span class="bar" style:width="94%"></span>
					<span class="bar" style:width="66%"></span>
					<span class="bar gap" style:width="88%"></span>
					<span class="bar" style:width="96%"></span>
					<span class="bar" style:width="58%"></span>
					<span class="bar gap" style:width="72%"></span>
					<span class="bar" style:width="46%"></span>
				</div>
				<p class="asked">Fix the failing date tests</p>
			{/if}
			<!-- The nudge keeps the folded trace: one line of the turn above. -->
			<p class="ran">Ran 2 commands {@render chevron()}</p>
			{#if !compact}
				<div class="trace">
					<div class="step">
						<svg class="ico" viewBox="0 0 16 16">
							<circle cx="8" cy="8" r="2" />
							<path
								d="M8 2v1.75M8 12.25V14M2 8h1.75M12.25 8H14M3.75 3.75L5 5M11 11l1.25 1.25M12.25 3.75L11 5M5 11l-1.25 1.25"
							/>
						</svg>
						<span class="name">Thought</span>
						{@render chevron()}
					</div>
					<div class="step">
						<svg class="ico" viewBox="0 0 16 16">
							<rect x="2" y="3" width="12" height="10" rx="1.5" />
							<path d="M5 6.5L7 8l-2 1.5M8.5 10H11" />
						</svg>
						<span class="name">Run the date tests</span>
						{@render chevron()}
					</div>
					<div class="step">
						<svg class="ico" viewBox="0 0 16 16">
							<rect x="2" y="3" width="12" height="10" rx="1.5" />
							<path d="M5 6.5L7 8l-2 1.5M8.5 10H11" />
						</svg>
						<span class="name">Patch dates.ts, run them again</span>
						{@render chevron()}
					</div>
				</div>
			{/if}
			<p class="said">
				{@render glyph(first.mark)}
				<span class="who">{first.name}</span>
				<span class="name">14 date tests pass</span>
			</p>
		</div>

		<!-- The composer as Workspace draws it: the prompt, then a row of
		     add, the agent and send. -->
		<div class="composer">
			<span class="draft"
				><span class="typed" style:--n={PROMPT.length}
					><span class="type">{PROMPT}</span><span class="caret"></span></span
				><span class="ask">Ask {slug} anything...</span></span
			>
			<div class="tools">
				<svg class="add" viewBox="0 0 16 16"><path d="M8 3.5v9M3.5 8h9" /></svg>
				<span class="agent">
					<span class="logo">
						<span class="was">{@render glyph(first.mark)}</span>
						<span class="now">{@render glyph(second.mark)}</span>
					</span>
					<svg class="chev" viewBox="0 0 12 12"><path d="M2.5 4.5L6 8l3.5-3.5" /></svg>
				</span>
				<span class="send">
					<svg viewBox="0 0 16 16"><path d="M8 12.5v-9M4.25 7.25L8 3.5l3.75 3.75" /></svg>
				</span>
			</div>
		</div>
	</div>

	<!-- The split pane's edge: a file under Preview, a heading and its
	     paragraphs as lines. -->
	<div class="split">
		<div class="tabs">
			<span class="seg"><span class="tab on">Preview</span><span class="tab">Code</span></span>
		</div>
		<div class="doc">
			<span class="bar bar-h"></span>
			<span class="bar gap" style:width="94%"></span>
			<span class="bar" style:width="82%"></span>
			<span class="bar" style:width="88%"></span>
			<span class="bar" style:width="46%"></span>
			<span class="bar gap" style:width="90%"></span>
			<span class="bar" style:width="76%"></span>
			<span class="bar" style:width="62%"></span>
			<span class="bar bar-h gap"></span>
			<span class="bar gap" style:width="86%"></span>
			<span class="bar" style:width="96%"></span>
			<span class="bar" style:width="70%"></span>
			<span class="bar" style:width="38%"></span>
			<span class="bar gap" style:width="92%"></span>
			<span class="bar" style:width="80%"></span>
			<span class="bar" style:width="54%"></span>
		</div>
	</div>
	</div>
</div>

<style>
	/* A miniature: the stage is some 550 by 330, a third of a window, so
	   every size here is about six tenths of the one Workspace draws.
	   Type is 8 to 9px, a row 16 to 18px, and the room that leaves goes
	   to the space around the thread. */
	.scene {
		container-type: inline-size;
		display: flex;
		flex-direction: column;
		height: 100%;
		min-height: 0;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius);
		background: var(--hk-bg);
		overflow: hidden;
		font-size: 0.5625rem;
		line-height: 0.875rem;
		white-space: nowrap;
		color: var(--hk-text);
	}
	.scene.desktop {
		border-color: var(--hk-border);
	}
	.winbar {
		display: flex;
		flex: none;
		align-items: center;
		height: 1.125rem;
		padding: 0 0.5rem;
		border-bottom: 1px solid var(--hk-border);
		background: var(--hk-well);
	}
	.dots {
		display: inline-flex;
		flex: none;
		gap: 0.25rem;
	}
	.dots i {
		width: 0.375rem;
		height: 0.375rem;
		border: 1px solid var(--hk-text-4);
		border-radius: var(--hk-radius-pill);
		background: var(--hk-surface);
	}
	.panes {
		display: flex;
		flex: 1;
		min-width: 0;
		min-height: 0;
	}
	p {
		margin: 0;
	}
	svg {
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.3;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	.mark {
		width: 0.5625rem;
		height: 0.5625rem;
		fill: currentColor;
		stroke: none;
	}
	.chev {
		width: 0.4375rem;
		height: 0.4375rem;
		color: var(--hk-text-3);
	}
	.name {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* ---- The two side panes: on the well, a step back from the thread ---- */
	.side,
	.split {
		display: flex;
		flex: none;
		flex-direction: column;
		background: var(--hk-well);
		color: var(--hk-text-2);
	}
	.side {
		gap: 0.3125rem;
		width: 6.5rem;
		padding: 0.5rem 0.3125rem;
		border-right: 1px solid var(--hk-well-rule);
		font-size: 0.5rem;
		line-height: 0.75rem;
	}
	.group,
	.t {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		min-width: 0;
		padding: 0 0.25rem;
	}
	.group {
		font-weight: 500;
		color: var(--hk-text);
	}
	.layers,
	.done {
		width: 0.5rem;
		height: 0.5rem;
		color: var(--hk-text-3);
	}
	.count {
		color: var(--hk-text-3);
	}
	/* Threads hang from their group on a rule, as the sidebar draws them. */
	.threads {
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
		margin: -0.0625rem 0 0.3125rem 0.4375rem;
		padding-left: 0.25rem;
		border-left: 1px solid var(--hk-border);
	}
	.t {
		height: 1rem;
		border-radius: var(--hk-radius-xs);
	}
	.t.on {
		padding-left: 1rem;
		background: var(--hk-active);
		font-weight: 500;
		color: var(--hk-text);
	}
	.bar {
		display: block;
		flex: none;
		height: 0.1875rem;
		margin: 0.125rem 0.25rem;
		border-radius: var(--hk-radius-pill);
		background: var(--hk-border);
	}
	.bar-h {
		width: 1.875rem;
		background: var(--hk-border-strong);
	}

	/* ---- The canvas: the thread, then the composer at its foot ---- */
	.canvas {
		--pad: 0.875rem;
		display: flex;
		flex: 1;
		flex-direction: column;
		gap: 0.5rem;
		min-width: 0;
		padding: var(--pad);
	}
	/* The bar runs the canvas's width, in the room of its top padding. */
	.head {
		display: flex;
		flex: none;
		align-items: center;
		gap: 0.1875rem;
		height: 1.25rem;
		margin: calc(-1 * var(--pad)) calc(-1 * var(--pad)) 0;
		padding: 0 var(--pad);
		border-bottom: 1px solid var(--hk-hairline);
		color: var(--hk-text-2);
	}
	.panel {
		width: 0.5625rem;
		height: 0.5625rem;
		margin-right: 0.125rem;
		color: var(--hk-text-3);
	}
	.machine {
		flex: none;
		font-family: var(--hk-font-mono);
		font-size: 0.5rem;
	}
	.sep {
		flex: none;
		color: var(--hk-text-3);
	}
	.title {
		font-weight: 500;
		color: var(--hk-text);
	}
	.thread {
		display: flex;
		flex: 1;
		flex-direction: column;
		justify-content: flex-end;
		gap: 0.375rem;
		min-height: 0;
		overflow: hidden;
	}
	.thread > * {
		flex: none;
	}
	/* Under its bar the thread scrolls: the turn before runs up to the
	   bar's rule, with no band of bare canvas between them. */
	.head + .thread {
		margin-top: -0.5rem;
	}
	/* The turn before: its last lines, as much of them as the stage has
	   room for above this turn. A short stage cuts them from the top. */
	.earlier {
		display: flex;
		flex-direction: column;
		gap: 0.3125rem;
		margin-bottom: 0.5rem;
	}
	.earlier .bar,
	.doc .bar {
		margin: 0;
	}
	.earlier .gap,
	.doc .gap {
		margin-top: 0.375rem;
	}
	.asked {
		align-self: flex-end;
		max-width: 100%;
		padding: 0.1875rem 0.4375rem;
		overflow: hidden;
		border-radius: var(--hk-radius-sm);
		background: var(--hk-surface-2);
		text-overflow: ellipsis;
	}
	.ran {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		color: var(--hk-text-2);
	}
	.ran .chev {
		transform: rotate(90deg);
	}
	.trace {
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-sm);
		background: var(--hk-surface);
	}
	.step {
		display: flex;
		align-items: center;
		gap: 0.3125rem;
		height: 1.125rem;
		padding: 0 0.4375rem;
	}
	.step + .step {
		border-top: 1px solid var(--hk-border);
	}
	.ico {
		width: 0.5625rem;
		height: 0.5625rem;
		color: var(--hk-text-3);
	}
	.said {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		min-width: 0;
		color: var(--hk-text-2);
	}
	.said .mark {
		color: var(--hk-text);
	}
	.who {
		flex: none;
		font-weight: 600;
		color: var(--hk-text);
	}

	.composer {
		display: flex;
		flex: none;
		flex-direction: column;
		gap: 0.1875rem;
		padding: 0.3125rem 0.3125rem 0.3125rem 0.4375rem;
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius-6);
		background: var(--hk-surface);
	}
	.draft {
		position: relative;
		display: flex;
		align-items: center;
		min-width: 0;
		overflow: hidden;
	}
	/* The placeholder holds the line until the first character, then
	   leaves in one step. */
	.ask {
		position: absolute;
		inset: 0 auto 0 0;
		color: var(--hk-text-3);
		opacity: 0;
		animation: ws-before 1.5s step-end 0s both;
	}
	/* Sans text has no fixed advance, so the prompt is revealed by a
	   stepped clip, one step a character, and the caret takes the same
	   steps across the same width: it stays on the typed edge. */
	.typed {
		position: relative;
		display: inline-block;
		flex: none;
		padding-right: 3px;
	}
	.type {
		display: inline-block;
		clip-path: inset(0 0 0 0);
		animation: ws-type calc(var(--n) * 45ms) steps(var(--n)) 1.5s both;
	}
	.caret {
		position: absolute;
		top: 50%;
		left: calc(100% - 2px);
		width: 1px;
		height: 0.625rem;
		margin-top: -0.3125rem;
		background: var(--hk-text);
		opacity: 0;
		animation:
			ws-caret-go calc(var(--n) * 45ms) steps(var(--n)) 1.5s both,
			ws-before 3.4s step-end 0s both;
	}
	.tools {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		min-width: 0;
	}
	.add {
		width: 0.5625rem;
		height: 0.5625rem;
		color: var(--hk-text-3);
	}
	/* The agent picker, as small as Workspace draws it: the agent's mark
	   and a chevron, no name. The first agent's mark gives way to the
	   second's in the same square. */
	.agent {
		display: inline-flex;
		align-items: center;
		gap: 0.1875rem;
		height: 0.875rem;
		padding: 0 0.1875rem;
		border-radius: var(--hk-radius-xs);
		animation: ws-pick 0.5s var(--hk-ease) 0.6s both;
	}
	.logo {
		display: grid;
		flex: none;
		place-items: center;
		color: var(--hk-text);
	}
	.was,
	.now {
		display: grid;
		grid-area: 1 / 1;
	}
	.was {
		opacity: 0;
		animation: ws-was 0.35s var(--hk-ease) 0.7s both;
	}
	.now {
		animation: ws-now 0.35s var(--hk-ease) 0.7s both;
	}
	.send {
		display: grid;
		flex: none;
		place-items: center;
		width: 1rem;
		height: 1rem;
		margin-left: auto;
		border-radius: var(--hk-radius-pill);
		background: var(--hk-text);
		color: var(--hk-bg);
		animation: ws-arm 0.3s var(--hk-ease) 2.2s both;
	}
	.send svg {
		width: 0.5625rem;
		height: 0.5625rem;
		stroke-width: 1.5;
	}

	/* ---- The split pane's edge ---- */
	.split {
		gap: 0.625rem;
		width: 6rem;
		padding: 0.4375rem 0.5rem 0;
		border-left: 1px solid var(--hk-well-rule);
		overflow: hidden;
	}
	.tabs {
		display: flex;
	}
	.seg {
		display: inline-flex;
		padding: 0.0625rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-xs);
		font-size: 0.5rem;
		line-height: 0.75rem;
	}
	.tab {
		padding: 0 0.25rem;
		border-radius: var(--hk-radius-xs);
		color: var(--hk-text-3);
	}
	.tab.on {
		background: var(--hk-surface);
		font-weight: 500;
		color: var(--hk-text);
	}
	/* The file's lines run past the stage's foot, which cuts them. */
	.doc {
		display: flex;
		flex: none;
		flex-direction: column;
		gap: 0.3125rem;
		padding: 0 0.0625rem;
	}

	@keyframes ws-before {
		from {
			opacity: 1;
		}
	}
	@keyframes ws-type {
		from {
			clip-path: inset(0 100% 0 0);
		}
	}
	@keyframes ws-caret-go {
		from {
			left: 0;
		}
	}
	/* The picker is pressed while the agent changes. */
	@keyframes ws-pick {
		40% {
			background: var(--hk-active);
		}
	}
	@keyframes ws-was {
		from {
			opacity: 1;
		}
	}
	@keyframes ws-now {
		from {
			opacity: 0;
		}
	}
	/* Send is dim until there is a prompt to send. */
	@keyframes ws-arm {
		from {
			opacity: 0.3;
		}
	}

	/* The split pane goes first, then the sidebar: a narrow stage (a
	   phone, the nudge) is the thread and its composer alone. */
	@container (max-width: 30rem) {
		.split {
			display: none;
		}
	}
	@container (max-width: 24rem) {
		.side {
			display: none;
		}
	}
	/* The nudge's stage is 112px tall, the height of what it holds: the
	   folded trace, the turn's last line and the composer, with the same
	   sizes and a closer set. */
	.compact .canvas {
		--pad: 0.75rem;
	}
	@media (prefers-reduced-motion: reduce) {
		.ask,
		.type,
		.caret,
		.agent,
		.was,
		.now,
		.send {
			animation: none;
		}
	}
</style>
