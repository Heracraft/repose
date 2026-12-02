<!--
  One measure of a machine over a window, as a thin line over a faint area
  (DECISIONS I-492, I-837). One series, so no legend: the label names it
  and the reading beside it ("now 12%, peak 100%") carries the numbers, as
  a Meter's does. The line is the accent over its wash; nothing rides on
  colour. The dashed lines are
  the top and the middle of the scale, each labelled above itself. A gap
  is a time the machine was stopped or did not report.
  Hover, or focus and the arrow keys, show one bucket's time and value.
  A mark is a solid line at one value (CPU's size, I-1902) in place of
  the middle gridline; the area above it is hatched rather than washed,
  so what lies past it (burst) reads as a different kind of thing
  without a legend.
-->
<script lang="ts">
	import { segments, paths, peak, latest, nearest, type Pt } from '$lib/usage';

	let {
		label,
		points,
		max,
		stepS,
		start,
		end,
		format,
		maxLabel,
		mark,
		tip,
		read,
		live = true
	}: {
		label: string;
		points: Pt[];
		/** The top of the y axis: 1 for a share, the class's memory for memory. */
		max: number;
		stepS: number;
		/** The window, in ms since the epoch, so the x axis is the window and not the data. */
		start: number;
		end: number;
		format: (v: number) => string;
		/** The words at the top gridline ("100%", "8 GB"). */
		maxLabel: string;
		/** A line at v, labelled, in place of the middle gridline; the area
		 * above it is drawn apart (CPU's included cores, I-1902). */
		mark?: { v: number; label: string };
		/** The hover readout's value; format when absent. */
		tip?: (v: number) => string;
		/** The caption's reading; "now 12%, peak 100%" when absent. */
		read?: (now: number, peak: number, live: boolean) => string;
		/** The machine runs, so the newest point is "now"; a stopped one's
		 * is its "last" (pass2-dash N7, I-1658). */
		live?: boolean;
	} = $props();

	// The box is 80px whatever the data, so a poll swaps path data and
	// nothing around the chart moves. TOP leaves room for the top line's
	// label above it.
	const H = 80;
	const TOP = 15;
	const mid = (H + TOP) / 2;
	let width = $state(0);
	let hover = $state<number | undefined>(undefined);
	/** The hover readout's width, so it is kept inside the plot. */
	let tipW = $state(120);
	const uid = $props.id();

	let x = $derived((t: number) => (end > start ? ((t - start) / (end - start)) * width : 0));
	let y = $derived((v: number) => TOP + (1 - Math.min(Math.max(v / max, 0), 1)) * (H - TOP));
	let runs = $derived(segments(points, stepS).map((r) => ({ r, ...paths(r, x, y, H) })));
	let reported = $derived(points.filter((p) => p.v !== null));
	let top = $derived(peak(points));
	let now = $derived(latest(points));
	let reading = $derived(
		now === undefined
			? 'no data'
			: read
				? read(now, top ?? now, live)
				: `${live ? 'now' : 'last'} ${format(now)}, peak ${format(top ?? now)}`
	);
	let hp = $derived(hover !== undefined ? reported[hover] : undefined);
	/** The mark's y, when it is inside the scale and below its top. */
	let markY = $derived(
		mark && mark.v > 0 && mark.v < max ? Math.round(y(mark.v)) + 0.5 : undefined
	);

	function onMove(e: PointerEvent) {
		const box = (e.currentTarget as SVGElement).getBoundingClientRect();
		if (reported.length === 0 || box.width === 0) return;
		const t = start + ((e.clientX - box.left) / box.width) * (end - start);
		hover = nearest(reported, t);
	}

	function onKey(e: KeyboardEvent) {
		if (reported.length === 0) return;
		if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
			e.preventDefault();
			const step = e.key === 'ArrowLeft' ? -1 : 1;
			const from = hover ?? (step < 0 ? reported.length : -1);
			hover = Math.min(Math.max(from + step, 0), reported.length - 1);
		} else if (e.key === 'Escape') {
			hover = undefined;
		}
	}

	/** The left end of the x axis: "1 hour ago", "24 hours ago", "7 days ago". */
	let ago = $derived.by(() => {
		const h = Math.round((end - start) / 3600_000);
		if (h >= 48) return `${Math.round(h / 24)} days ago`;
		return h === 1 ? '1 hour ago' : `${h} hours ago`;
	});

	function when(t: number): string {
		const d = new Date(t);
		const span = end - start;
		const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
		return span > 26 * 3600_000
			? `${d.toLocaleDateString(undefined, { weekday: 'short' })} ${time}`
			: time;
	}
</script>

<figure class="usage-chart" data-testid="chart-{label.toLowerCase().replace(/[^a-z0-9]+/g, '-')}">
	<figcaption class="cap">
		<span class="cap-label">{label}</span>
		<span class="cap-reading">{reading}</span>
	</figcaption>
	<div class="plot" bind:clientWidth={width}>
		<!-- The pointer and the arrow keys move a readout of one point. -->
		<!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
		<svg
			width={width || '100%'}
			height={H}
			class="svg"
			role="img"
			aria-label="{label}: {reading}. Arrow keys read one point at a time."
			tabindex={reported.length > 0 ? 0 : -1}
			onpointermove={onMove}
			onpointerleave={() => (hover = undefined)}
			onkeydown={onKey}
			onblur={() => (hover = undefined)}
		>
			<line class="grid" x1="0" x2={width} y1={TOP + 0.5} y2={TOP + 0.5} />
			{#if markY === undefined}
				<line class="grid" x1="0" x2={width} y1={mid + 0.5} y2={mid + 0.5} />
			{/if}
			<line class="base" x1="0" x2={width} y1={H - 0.5} y2={H - 0.5} />
			{#if width > 0}
				{#if markY !== undefined}
					<defs>
						<clipPath id="{uid}-over"><rect x="0" y="0" {width} height={markY} /></clipPath>
						<clipPath id="{uid}-under"><rect x="0" y={markY} {width} height={H - markY} /></clipPath
						>
						<pattern
							id="{uid}-hatch"
							width="4"
							height="4"
							patternUnits="userSpaceOnUse"
							patternTransform="rotate(45)"
							><line class="hatch" x1="0" y1="0" x2="0" y2="4" /></pattern
						>
					</defs>
				{/if}
				{#each runs as run, i (i)}
					{#if run.r.length === 1}
						<circle cx={x(run.r[0].t)} cy={y(run.r[0].v)} r="2" class="pt" />
					{:else if markY !== undefined}
						<path d={run.area} class="area" clip-path="url(#{uid}-under)" />
						<path
							d={run.area}
							class="area-over"
							fill="url(#{uid}-hatch)"
							clip-path="url(#{uid}-over)"
						/>
					{:else}
						<path d={run.area} class="area" />
					{/if}
				{/each}
				{#if markY !== undefined && mark}
					<line
						class="mark-line"
						data-testid="chart-mark"
						x1="0"
						x2={width}
						y1={markY}
						y2={markY}
					/>
				{/if}
				{#each runs as run, i (i)}
					{#if run.r.length > 1}<path d={run.line} class="line" />{/if}
				{/each}
				{#if markY !== undefined && mark}
					<text class="axis" x="0" y={markY - 3.5}>{mark.label}</text>
				{/if}
				{#if hp && hp.v !== null}
					<line class="cursor" x1={x(hp.t)} x2={x(hp.t)} y1={TOP} y2={H} />
					<circle class="mark" cx={x(hp.t)} cy={y(hp.v)} r="3.5" />
				{/if}
			{/if}
			<text class="axis" x="0" y={TOP - 3}>{maxLabel}</text>
			{#if markY === undefined}
				<text class="axis" x="0" y={mid - 3}>{format(max / 2)}</text>
			{/if}
		</svg>
		{#if hp && hp.v !== null}
			<div
				class="tip"
				data-testid="chart-tip"
				bind:clientWidth={tipW}
				style="left: {Math.min(
					Math.max(x(hp.t), tipW / 2),
					Math.max(width - tipW / 2, tipW / 2)
				)}px"
				aria-live="polite"
			>
				<span class="tip-when">{when(hp.t)}</span>
				<span class="tip-v">{(tip ?? format)(hp.v)}</span>
			</div>
		{/if}
	</div>
	<div class="ends" aria-hidden="true">
		<span>{ago}</span>
		<span>now</span>
	</div>
</figure>

<style>
	.usage-chart {
		min-width: 0;
		margin: 0;
	}
	.cap {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: space-between;
		gap: 0 0.75rem;
		font-size: 0.8125rem;
	}
	.cap-label {
		font-weight: 500;
		color: var(--hk-text);
	}
	.cap-reading {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.plot {
		position: relative;
		height: 80px;
		margin-top: 0.5rem;
	}
	.svg {
		display: block;
		overflow: visible;
	}
	.svg:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
		border-radius: var(--hk-radius-xs);
	}
	.grid {
		stroke: var(--hk-hairline);
		stroke-width: 1;
		stroke-dasharray: 2 3;
	}
	.base {
		stroke: var(--hk-border-strong);
		stroke-width: 1;
	}
	/* Data may run under a label: the page's colour round each glyph
	   keeps it legible. */
	.axis {
		paint-order: stroke;
		stroke: var(--hk-bg);
		stroke-width: 3px;
		stroke-linejoin: round;
		fill: var(--hk-text-3);
		font-size: 11px;
		font-variant-numeric: tabular-nums;
	}
	.area {
		fill: var(--hk-accent-wash);
	}
	/* Burst, above the size's line: hatched, a different kind of thing
	   from the size's own cores under it. */
	.hatch {
		stroke: var(--hk-accent);
		stroke-width: 1.25;
	}
	.mark-line {
		stroke: var(--hk-text-3);
		stroke-width: 1;
	}
	.line {
		fill: none;
		stroke: var(--hk-accent);
		stroke-width: 1.5;
		stroke-linejoin: round;
		stroke-linecap: round;
	}
	.pt {
		fill: var(--hk-accent);
	}
	.cursor {
		stroke: var(--hk-border-strong);
		stroke-width: 1;
	}
	.mark {
		fill: var(--hk-accent);
		stroke: var(--hk-bg);
		stroke-width: 2;
	}
	.tip {
		position: absolute;
		top: 0;
		display: flex;
		gap: 0.375rem;
		padding: 0.25rem 0.5rem;
		transform: translate(-50%, 2px);
		pointer-events: none;
		white-space: nowrap;
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
		box-shadow: var(--hk-shadow-pop);
		font-size: 0.75rem;
		font-variant-numeric: tabular-nums;
	}
	.tip-when {
		color: var(--hk-text-3);
	}
	.tip-v {
		font-weight: 500;
	}
	.ends {
		display: flex;
		justify-content: space-between;
		margin-top: 0.25rem;
		font-size: 0.6875rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	@media (forced-colors: active) {
		.line,
		.mark,
		.mark-line,
		.hatch {
			stroke: CanvasText;
		}
		.area,
		.pt,
		.mark {
			fill: CanvasText;
		}
	}
</style>
