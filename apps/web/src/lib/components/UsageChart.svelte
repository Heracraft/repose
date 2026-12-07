<!--
  One measure of a machine over a window, as a crisp line over a subtle area
  (DECISIONS I-492, I-837). Supports dynamic peak scaling (round 2) so low
  readings remain clearly legible while keeping the machine's capacity in the
  caption. Hover, or focus and arrow keys, read one bucket's time and value.
-->
<script lang="ts">
	import { segments, paths, peak, latest, nearest, type Pt } from '$lib/usage';

	let {
		label,
		capacityLabel,
		points,
		max,
		autoScale = false,
		scaleKind = 'percent',
		stepS,
		start,
		end,
		format,
		maxLabel,
		live = true,
		testid
	}: {
		label: string;
		/** Optional capacity context shown beside the label ("4 cores", "16 GB"). */
		capacityLabel?: string;
		/** The test id's stem, when the label has changed and the id has not. */
		testid?: string;
		points: Pt[];
		/** The physical capacity ceiling: 1 for a share, memory_bytes for memory. */
		max: number;
		/** Scale y-axis to a clean ceiling above peak so low readings don't hug the axis. */
		autoScale?: boolean;
		scaleKind?: 'percent' | 'bytes';
		stepS: number;
		start: number;
		end: number;
		format: (v: number) => string;
		/** Fallback top gridline label when autoScale is false. */
		maxLabel: string;
		live?: boolean;
	} = $props();

	const H = 128;
	const TOP = 16;
	const at = (share: number) => TOP + (1 - share) * (H - TOP);
	const mid = at(0.5);
	let width = $state(0);
	let hover = $state<number | undefined>(undefined);
	const clip = `uc-${Math.random().toString(36).slice(2, 9)}`;

	const GIB = 1024 * 1024 * 1024;
	const MIB = 1024 * 1024;

	let reported = $derived(points.filter((p) => p.v !== null));
	let top = $derived(peak(points));
	let now = $derived(latest(points));

	/** Pick a clean y-axis ceiling above peak, never exceeding physical capacity. */
	let yMax = $derived.by(() => {
		if (!autoScale || max <= 0) return max;
		const p = top ?? 0;
		const target = p * 1.4;
		if (scaleKind === 'bytes') {
			const steps = [
				256 * MIB,
				512 * MIB,
				1 * GIB,
				2 * GIB,
				4 * GIB,
				8 * GIB,
				12 * GIB,
				16 * GIB,
				24 * GIB,
				32 * GIB,
				64 * GIB
			];
			const chosen = steps.find((s) => s >= target && s <= max);
			return chosen ?? max;
		}
		const pctSteps = [0.1, 0.2, 0.25, 0.5, 1];
		const chosen = pctSteps.find((s) => s >= Math.max(target, 0.08) && s <= max);
		return chosen ?? max;
	});

	let topLabel = $derived(autoScale && yMax < max ? format(yMax) : maxLabel);

	let newest = $derived(points.length > 0 ? points[points.length - 1].t : end);
	let last = $derived(Math.max(end, newest));
	let first = $derived(last - (end - start));
	let x = $derived((t: number) => (last > first ? ((t - first) / (last - first)) * width : 0));
	let y = $derived((v: number) => TOP + (1 - Math.min(Math.max(v / yMax, 0), 1)) * (H - TOP));
	let runs = $derived(segments(points, stepS).map((r) => ({ r, ...paths(r, x, y, H) })));

	let reading = $derived(
		now === undefined
			? 'no data'
			: `${live ? 'now' : 'last'} ${format(now)} · peak ${format(top ?? now)}`
	);
	let hp = $derived(hover !== undefined ? reported[hover] : undefined);

	function onMove(e: PointerEvent) {
		const box = (e.currentTarget as SVGElement).getBoundingClientRect();
		if (reported.length === 0 || box.width === 0) return;
		const t = first + ((e.clientX - box.left) / box.width) * (last - first);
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

<figure
	class="usage-chart"
	data-testid="chart-{testid ?? label.toLowerCase().replace(/[^a-z0-9]+/g, '-')}"
>
	<figcaption class="cap">
		<span class="cap-left">
			<span class="cap-label">{label}</span>
			{#if capacityLabel}<span class="cap-cap">{capacityLabel}</span>{/if}
		</span>
		<span class="cap-reading">{reading}</span>
	</figcaption>
	<div class="plot" bind:clientWidth={width}>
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
			<defs>
				<clipPath id={clip}><rect x="0" y="0" {width} height={H} /></clipPath>
			</defs>
			<line class="grid" x1="0" x2={width} y1={TOP + 0.5} y2={TOP + 0.5} />
			<line class="grid" x1="0" x2={width} y1={mid + 0.5} y2={mid + 0.5} />
			<line class="base" x1="0" x2={width} y1={H - 0.5} y2={H - 0.5} />
			<text class="axis" x="0" y={TOP - 4}>{topLabel}</text>
			<text class="axis" x="0" y={mid - 4}>{format(yMax / 2)}</text>
			{#if width > 0}
				<g clip-path="url(#{clip})">
					{#each runs as run, i (i)}
						{#if run.r.length === 1}
							<circle cx={x(run.r[0].t)} cy={y(run.r[0].v)} r="2" class="pt" />
						{:else}
							<path d={run.area} class="area" />
							<path d={run.line} class="line" />
						{/if}
					{/each}
				</g>
				{#if hp && hp.v !== null}
					<line class="cursor" x1={x(hp.t)} x2={x(hp.t)} y1={TOP} y2={H} />
					<circle class="mark" cx={x(hp.t)} cy={y(hp.v)} r="3.5" />
				{/if}
			{/if}
		</svg>
		{#if hp && hp.v !== null}
			<div
				class="tip"
				style="left: {Math.min(Math.max(x(hp.t), 60), Math.max(width - 60, 60))}px"
				aria-live="polite"
			>
				<span class="tip-when">{when(hp.t)}</span>
				<span class="tip-v">{format(hp.v)}</span>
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
		gap: 0.125rem 0.75rem;
		font-size: 0.8125rem;
	}
	.cap-left {
		display: inline-flex;
		align-items: baseline;
		gap: 0.4375rem;
	}
	.cap-label {
		font-weight: 500;
		color: var(--hk-text);
	}
	.cap-cap {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.cap-reading {
		font-size: 0.75rem;
		color: var(--hk-text-2);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.plot {
		position: relative;
		height: 128px;
		margin-top: 0.5rem;
	}
	.svg {
		display: block;
		overflow: hidden;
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
	.axis {
		fill: var(--hk-text-3);
		font-size: 11px;
		font-variant-numeric: tabular-nums;
	}
	.area {
		fill: var(--hk-accent-wash);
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
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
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
		.mark {
			stroke: CanvasText;
		}
		.area,
		.pt,
		.mark {
			fill: CanvasText;
		}
	}
</style>
