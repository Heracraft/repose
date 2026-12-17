<script lang="ts">
	// The walkthrough's first scene: the corner of a terminal window on your
	// laptop, cut at the stage's right edge and foot. You go to your project
	// and run `repose run`, which names no machine; one line says what it
	// brought over; then you start Claude Code yourself and it asks you to
	// sign in. Nothing opens by itself. It plays once and rests on its last
	// frame, which is also what reduced motion shows. A picture: the
	// commands to copy sit under it, in the overlay.
	import { agentMarks } from '$lib/components/illustrations/marks';

	const claude = agentMarks[0];
	const CD = 'cd my-app';
	const RUN = 'repose run';
	const AGENT = 'claude';
</script>

<div class="term" aria-hidden="true">
	<div class="win">
		<div class="bar">
			<span class="dots"><i></i><i></i><i></i></span>
			<span class="tab">zsh</span>
			<span class="where">your laptop</span>
		</div>
		<div class="lines">
			<p class="l">
				<span class="ps">$</span>
				<span class="cmd"
					><span class="type" style:--n={CD.length}>{CD}</span><span class="cur cur-cd"
					></span></span
				>
			</p>
			<p class="l l-run">
				<span class="ps">$</span>
				<span class="cmd"
					><span class="type type-run" style:--n={RUN.length}>{RUN}</span><span class="cur cur-run"
					></span></span
				>
			</p>
			<p class="l out out-sync">
				<svg class="tick" viewBox="0 0 12 12"><path d="M2.5 6.5l2.5 2.5 4.5-5" /></svg>
				<span>Synced code, MCP servers, CLIs, skills</span>
			</p>
			<p class="l l-agent">
				<span class="ps">$</span>
				<span class="cmd"
					><span class="type type-agent" style:--n={AGENT.length}>{AGENT}</span><span
						class="cur cur-agent"
					></span></span
				>
			</p>
			<p class="l out out-login">
				<svg class="mark" viewBox="0 0 24 24">
					{#each claude.paths as d (d)}
						<path {d} fill-rule={claude.evenodd ? 'evenodd' : undefined} />
					{/each}
				</svg>
				<span><span class="who">{claude.name}</span> Sign in once to start</span>
			</p>
		</div>
	</div>
</div>

<style>
	.term {
		--ch: 40ms;
		position: relative;
		height: 100%;
		min-height: 0;
		/* The frame all three scenes share; this one is a desk, a step
		   under the window that stands on it. */
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius);
		background: var(--hk-well);
		overflow: hidden;
	}
	/* The window's top left corner: it runs off the stage's right edge and
	   foot, so its two visible edges and its bar are all the chrome. */
	.win {
		position: absolute;
		inset: var(--hk-s4) -1px -1px var(--hk-s4);
		display: flex;
		flex-direction: column;
		border: 1px solid var(--hk-border-strong);
		border-radius: var(--hk-radius) 0 0 0;
		background: var(--hk-surface);
		overflow: hidden;
	}
	.bar {
		display: flex;
		flex: none;
		align-items: center;
		gap: var(--hk-s3);
		height: 1.75rem;
		padding: 0 var(--hk-s4) 0 var(--hk-s3);
		border-bottom: 1px solid var(--hk-border);
		background: var(--hk-surface-2);
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		line-height: 1rem;
		color: var(--hk-text-2);
	}
	.dots {
		display: inline-flex;
		flex: none;
		gap: 0.3125rem;
	}
	.dots i {
		width: 0.5rem;
		height: 0.5rem;
		border: 1px solid var(--hk-border-strong);
		border-radius: var(--hk-radius-pill);
		background: var(--hk-surface);
	}
	.where {
		margin-left: auto;
		color: var(--hk-text-3);
	}
	.lines {
		flex: 1;
		min-height: 0;
		padding: var(--hk-s3) var(--hk-s4);
	}
	.l {
		display: flex;
		align-items: center;
		gap: 1ch;
		margin: 0;
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		line-height: 1.4375rem;
		white-space: nowrap;
		color: var(--hk-text);
	}
	.ps {
		color: var(--hk-text-3);
	}
	.cmd {
		position: relative;
		display: inline-flex;
		align-items: center;
		font-weight: 500;
	}
	.type {
		display: inline-block;
		flex: none;
		clip-path: inset(0 0 0 0);
		animation: term-type calc(var(--n) * var(--ch)) steps(var(--n), start) 0.2s both;
	}
	.cur {
		position: absolute;
		top: 50%;
		left: 100%;
		width: 1ch;
		height: 1rem;
		margin-top: -0.5rem;
		background: var(--hk-text);
		opacity: 0;
	}
	/* Each cursor tracks its line's typed edge and clears once entered;
	   the last frame has none. */
	.cur-cd {
		animation:
			term-cur-go calc(9 * var(--ch)) steps(9, start) 0.2s both,
			term-cursor 0.75s step-end 0s both;
	}
	.l-run {
		animation: term-show 1ms linear 0.75s both;
	}
	.type-run {
		animation-delay: 0.9s;
	}
	.cur-run {
		animation:
			term-cur-go calc(10 * var(--ch)) steps(10, start) 0.9s both,
			term-cursor 0.75s step-end 0.75s both;
	}
	.l-agent {
		animation: term-show 1ms linear 2.2s both;
	}
	.type-agent {
		animation-delay: 2.5s;
	}
	.cur-agent {
		animation:
			term-cur-go calc(6 * var(--ch)) steps(6, start) 2.5s both,
			term-cursor 0.8s step-end 2.2s both;
	}
	.out {
		color: var(--hk-text-2);
		animation: term-rise var(--hk-dur-enter) var(--hk-ease) both;
	}
	.out-sync {
		animation-delay: 1.7s;
	}
	/* A beat after the command is entered, as the sync line takes. */
	.out-login {
		animation-delay: 3.2s;
	}
	.out .who {
		margin-right: 0.5ch;
		font-weight: 600;
		color: var(--hk-text);
	}
	/* 13px marks, centred on the prompts' column. */
	.tick,
	.mark {
		flex: none;
		width: 0.8125rem;
		height: 0.8125rem;
		margin: 0 calc((1ch - 0.8125rem) / 2);
	}
	.tick {
		fill: none;
		stroke: var(--hk-text);
		stroke-width: 1.5;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	.mark {
		fill: var(--hk-text);
	}
	@keyframes term-type {
		from {
			clip-path: inset(0 100% 0 0);
		}
	}
	@keyframes term-cur-go {
		from {
			left: 0;
		}
	}
	@keyframes term-cursor {
		from {
			opacity: 1;
		}
	}
	@keyframes term-show {
		from {
			opacity: 0;
		}
	}
	@keyframes term-rise {
		from {
			opacity: 0;
			transform: translateY(3px);
		}
	}
	/* A phone: the window keeps its corner, a size down, and the longest
	   line still ends inside the stage. */
	@media (max-width: 639.98px) {
		.win {
			inset: var(--hk-s2) -1px -1px var(--hk-s2);
		}
		.bar {
			height: 1.5rem;
		}
		.lines {
			padding: var(--hk-s2) var(--hk-s3);
		}
		.l {
			font-size: 0.75rem;
			line-height: 1.375rem;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.type,
		.cur,
		.l-run,
		.l-agent,
		.out {
			animation: none;
		}
	}
</style>
