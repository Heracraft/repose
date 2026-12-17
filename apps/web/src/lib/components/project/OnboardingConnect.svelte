<script lang="ts">
	// The walkthrough's second scene: the Overview's Connect block as it
	// stands in the aside, sharp, with the page around it reduced to bars.
	// The attach row takes the focus edge, a pointer travels to its Copy,
	// and the icon turns to a check. It plays once and rests there; reduced
	// motion shows that last frame. A picture of the block behind the
	// overlay, so it is hidden from a screen reader and copies nothing.
	let { slug }: { slug: string } = $props();

	let rows = $derived([`repose attach ${slug}`, `ssh ${slug}.repose`, `repose code ${slug}`]);
</script>

<div class="scene" aria-hidden="true">
	<!-- The Overview's main column: Messages and the events' well. -->
	<div class="main">
		<span class="bar bar-h"></span>
		<span class="bar" style:width="82%"></span>
		<span class="bar" style:width="64%"></span>
		<span class="bar" style:width="73%"></span>
		<div class="field"></div>
		<div class="events">
			<span class="bar bar-h"></span>
			<span class="bar" style:width="88%"></span>
			<span class="bar" style:width="70%"></span>
		</div>
	</div>

	<!-- The aside's well: Machine above, Connect, Details below. -->
	<div class="well">
		<div class="block">
			<span class="bar bar-h"></span>
			<span class="bar" style:width="100%"></span>
		</div>
		<div class="block connect">
			<div class="head">
				<span class="title">Connect</span>
				<span class="bar" style:width="4.5rem"></span>
			</div>
			<ul class="pane">
				{#each rows as command, i (command)}
					<li class="row" class:row-attach={i === 0}>
						<code><span class="ps">$&nbsp;</span>{command}</code>
						<span class="copy">
							<svg class="i-copy" viewBox="0 0 16 16">
								<rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
								<path
									d="M3.5 10.5h-.25A1.25 1.25 0 012 9.25v-6C2 2.56 2.56 2 3.25 2h6c.69 0 1.25.56 1.25 1.25v.25"
								/>
							</svg>
							{#if i === 0}
								<svg class="i-check" viewBox="0 0 16 16"><path d="M3.5 8.5l3 3 6-7" /></svg>
							{/if}
						</span>
						{#if i === 0}
							<span class="said">Copied</span>
							<svg class="pointer" viewBox="0 0 16 16">
								<path d="M3 2l9.5 5.2-4.1 1.2-1.5 4.1z" />
							</svg>
						{/if}
					</li>
				{/each}
			</ul>
		</div>
		<div class="block">
			<span class="bar bar-h"></span>
			<span class="bar" style:width="76%"></span>
			<span class="bar" style:width="58%"></span>
			<span class="bar" style:width="68%"></span>
			<span class="bar" style:width="49%"></span>
			<span class="bar" style:width="72%"></span>
		</div>
	</div>
</div>

<style>
	.scene {
		--bar: var(--hk-border);
		container-type: inline-size;
		display: flex;
		gap: var(--hk-s4);
		height: 100%;
		min-height: 0;
		padding: var(--hk-s4) var(--hk-s4) 0;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius);
		background: var(--hk-bg);
		overflow: hidden;
	}

	/* ---- What is out of focus: bars, softened ---- */
	.bar {
		display: block;
		flex: none;
		height: 0.375rem;
		border-radius: var(--hk-radius-pill);
		background: var(--bar);
	}
	.bar-h {
		width: 3.5rem;
		height: 0.5rem;
		margin-bottom: var(--hk-s1);
		background: var(--hk-border-strong);
	}
	.main,
	.block:not(.connect) {
		filter: blur(1.5px);
		opacity: 0.6;
	}
	.main {
		display: flex;
		flex: 1;
		flex-direction: column;
		gap: var(--hk-s3);
		min-width: 0;
		padding-top: var(--hk-s3);
	}
	.field {
		flex: none;
		height: 2.25rem;
		border: 1px solid var(--bar);
		border-radius: var(--hk-radius);
	}
	.events {
		display: flex;
		flex: 1;
		flex-direction: column;
		gap: var(--hk-s3);
		padding: var(--hk-s4);
		border: 1px solid var(--hk-well-rule);
		border-bottom: 0;
		border-radius: var(--hk-radius) var(--hk-radius) 0 0;
		background: var(--hk-well);
	}

	/* ---- The well, cut at the stage's foot ---- */
	.well {
		--bar: var(--hk-well-rule);
		display: flex;
		flex: none;
		flex-direction: column;
		width: 19rem;
		max-width: 100%;
		border: 1px solid var(--hk-well-rule);
		border-bottom: 0;
		border-radius: var(--hk-radius) var(--hk-radius) 0 0;
		background: var(--hk-well);
	}
	.block {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s2);
		padding: var(--hk-s3) var(--hk-s4);
	}
	.block + .block {
		border-top: 1px solid var(--hk-well-rule);
	}
	.connect {
		gap: var(--hk-s3);
		padding-block: var(--hk-s4);
	}
	.head {
		display: flex;
		align-items: center;
		justify-content: space-between;
	}
	.title {
		font-size: 0.9375rem;
		font-weight: 600;
		line-height: 1.25rem;
		color: var(--hk-text);
	}

	/* ---- The command pane, as CommandList draws it in a well ---- */
	.pane {
		margin: 0;
		padding: 0.25rem 0;
		list-style: none;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
	}
	.row {
		position: relative;
		display: flex;
		align-items: center;
		gap: var(--hk-s2);
		height: 2rem;
		padding: 0 var(--hk-s2) 0 var(--hk-s3);
		animation: connect-dim 0.4s var(--hk-ease) 0.2s both;
	}
	.row + .row {
		border-top: 1px solid var(--hk-border);
	}
	.row code {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		padding: 0;
		background: none;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		white-space: nowrap;
		text-overflow: ellipsis;
		color: var(--hk-text);
	}
	.ps {
		color: var(--hk-text-3);
	}
	/* Rest: attach holds the focus edge, the other two step back. */
	.row:not(.row-attach) {
		opacity: 0.45;
	}
	.row-attach {
		animation: none;
	}
	.row-attach::after {
		content: '';
		position: absolute;
		inset: 0 0.25rem;
		border-radius: var(--hk-radius-sm);
		box-shadow: 0 0 0 1.5px var(--hk-accent);
		pointer-events: none;
		animation: connect-ring 0.4s var(--hk-ease) 0.2s both;
	}
	.copy {
		position: relative;
		flex: none;
		width: 1.5rem;
		height: 1.5rem;
		border-radius: var(--hk-radius-sm);
		color: var(--hk-text-3);
	}
	.row-attach .copy {
		color: var(--hk-text);
		animation: connect-press 0.3s var(--hk-ease) 1.5s both;
	}
	.copy svg {
		position: absolute;
		inset: 0.3125rem;
		width: 0.875rem;
		height: 0.875rem;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.4;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	/* Rest is the check; the copy icon shows until the press. */
	.row-attach .i-copy {
		opacity: 0;
		animation: connect-before 1.65s step-end 0s both;
	}
	.i-check {
		animation: connect-after var(--hk-dur-draw) var(--hk-ease) 1.65s both;
	}
	/* A tooltip over the button, clear of the command. */
	.said {
		position: absolute;
		right: 0.25rem;
		bottom: calc(100% + 0.125rem);
		z-index: 1;
		padding: 0 var(--hk-s2);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-text);
		font-size: 0.6875rem;
		font-weight: 500;
		line-height: 1.25rem;
		color: var(--hk-bg);
		animation: connect-after var(--hk-dur) var(--hk-ease) 1.7s both;
	}
	.pointer {
		position: absolute;
		/* The tip, 4px in and 3px down the box, rests on Copy's centre. */
		top: 0.8125rem;
		right: 0;
		z-index: 1;
		width: 1.375rem;
		height: 1.375rem;
		fill: var(--hk-text);
		stroke: var(--hk-surface);
		stroke-width: 1;
		stroke-linejoin: round;
		paint-order: stroke;
		animation:
			connect-travel 0.9s var(--hk-ease) 0.5s both,
			connect-leave 0.4s var(--hk-ease) 2.5s forwards;
	}

	@keyframes connect-dim {
		from {
			opacity: 1;
		}
	}
	@keyframes connect-ring {
		from {
			opacity: 0;
		}
	}
	@keyframes connect-travel {
		from {
			opacity: 0;
			transform: translate(-6rem, 3.5rem);
		}
	}
	@keyframes connect-leave {
		to {
			opacity: 0;
		}
	}
	@keyframes connect-press {
		50% {
			transform: scale(0.86);
			background: var(--hk-active);
		}
	}
	@keyframes connect-before {
		from {
			opacity: 1;
		}
	}
	@keyframes connect-after {
		from {
			opacity: 0;
			transform: translateY(2px);
		}
	}

	/* A narrow stage (a phone) is the aside alone, as the page stacks. */
	@container (max-width: 30rem) {
		.main {
			display: none;
		}
		.well {
			width: 100%;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.row,
		.row-attach::after,
		.copy,
		.i-copy,
		.i-check,
		.said,
		.pointer {
			animation: none !important;
		}
		.pointer {
			display: none;
		}
	}
</style>
