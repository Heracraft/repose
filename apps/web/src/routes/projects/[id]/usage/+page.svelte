<script lang="ts">
	// A project's Usage tab (DECISIONS I-492, I-841): peak-scaled CPU and Memory
	// charts so low readings remain legible, a compact contention summary strip
	// when core/host wait stay quiet (<5%) that expands on demand, and Busiest
	// processes rising above the fold.
	import { onMount } from 'svelte';
	import { getSamples } from '$lib/api/client';
	import { pollWhileVisible } from '$lib/poll';
	import { bytes, gb } from '$lib/format';
	import { pct, cpuTime, peak, latest, type Pt } from '$lib/usage';
	import UsageChart from '$lib/components/UsageChart.svelte';
	import Disclosure from '$lib/components/Disclosure.svelte';
	import { useProject } from '$lib/components/project/context.svelte';
	import type { Samples, SampleWindow } from '$lib/api/types';

	const ctx = useProject();
	const id = ctx.id;

	const WINDOWS: [SampleWindow, string, number][] = [
		['1h', 'Hour', 3600_000],
		['24h', 'Day', 86400_000],
		['7d', 'Week', 7 * 86400_000]
	];
	let samplesWindow = $state<SampleWindow>('1h');
	let samples = $state<Samples | undefined>(undefined);
	let samplesAt = $state(0);
	let samplesFailed = $state(false);
	let showWaitCharts = $state(false);
	let procsOpen = $state(true);

	async function refresh(force = false) {
		if (ctx.notFound) return;
		if (!force && samples?.window === samplesWindow && Date.now() - samplesAt < 55_000) return;
		const want = samplesWindow;
		try {
			const got = await getSamples(id, want);
			if (want !== samplesWindow) return;
			samples = got;
			samplesAt = Date.now();
			samplesFailed = false;
		} catch {
			samplesFailed = true;
		}
	}

	function chooseWindow(w: SampleWindow) {
		if (w === samplesWindow) return;
		samplesWindow = w;
		void refresh(true);
	}

	onMount(() => pollWhileVisible(() => refresh()));

	let span = $derived(WINDOWS.find(([w]) => w === samples?.window)?.[2] ?? 3600_000);
	let series = $derived.by(() => {
		const pts = samples?.points ?? [];
		const at = (f: (p: (typeof pts)[number]) => number | null): Pt[] =>
			pts.map((p) => ({ t: Date.parse(p.ts), v: f(p) }));
		return {
			cpu: at((p) => p.cpu),
			mem: at((p) => p.mem_used_bytes),
			pressure: at((p) => p.cpu_pressure),
			wait: at((p) => p.host_cpu_wait)
		};
	});

	let pressurePeak = $derived(peak(series.pressure) ?? 0);
	let waitPeak = $derived(peak(series.wait) ?? 0);
	let pressureNow = $derived(latest(series.pressure));
	let waitNow = $derived(latest(series.wait));
	let hasContention = $derived(pressurePeak >= 0.05 || waitPeak >= 0.05);
	let live = $derived(ctx.project?.state === 'running');

	function waitReading(nowVal: number | undefined, peakVal: number): string {
		if (nowVal === undefined) return 'no data';
		return `${live ? 'now' : 'last'} ${pct(nowVal)} · peak ${pct(peakVal)}`;
	}
</script>

<section class="hk-section usage-section" data-testid="usage-card" aria-labelledby="usage-title">
	<h2 id="usage-title" class="hk-sr">Usage</h2>
	<div class="uhead">
		<div class="hk-seg--buttons hk-seg--sm" role="group" aria-label="Window">
			{#each WINDOWS as [w, name] (w)}
				<button type="button" aria-pressed={samplesWindow === w} onclick={() => chooseWindow(w)}
					>{name}</button
				>
			{/each}
		</div>
	</div>

	{#if !samples}
		<div class="hk-empty-row">
			<span>{samplesFailed ? 'Could not load usage. It tries again in a minute.' : 'Loading…'}</span
			>
		</div>
	{:else if samples.points.length === 0}
		<div class="hk-empty-row" data-testid={live ? 'usage-none-yet' : 'usage-not-running'}>
			<span
				>{live
					? 'No usage reported in this window yet.'
					: 'No samples in this window: the machine was not running.'}</span
			>
		</div>
	{:else}
		<div class="charts">
			<UsageChart
				label="CPU"
				capacityLabel="{samples.vcpus} {samples.vcpus === 1 ? 'core' : 'cores'}"
				points={series.cpu}
				max={1}
				autoScale
				scaleKind="percent"
				stepS={samples.step_s}
				start={samplesAt - span}
				end={samplesAt}
				format={pct}
				maxLabel="100%"
				{live}
			/>
			<UsageChart
				label="Memory"
				capacityLabel="of {gb(samples.memory_bytes)}"
				points={series.mem}
				max={samples.memory_bytes}
				autoScale
				scaleKind="bytes"
				stepS={samples.step_s}
				start={samplesAt - span}
				end={samplesAt}
				format={bytes}
				maxLabel={gb(samples.memory_bytes)}
				{live}
			/>
		</div>

		{#if hasContention || showWaitCharts}
			<div class="charts charts--wait">
				<UsageChart
					label="Waiting for a core"
					points={series.pressure}
					max={1}
					autoScale
					scaleKind="percent"
					stepS={samples.step_s}
					start={samplesAt - span}
					end={samplesAt}
					format={pct}
					maxLabel="100%"
					{live}
				/>
				<UsageChart
					label="Waiting for host CPU"
					testid="waiting-for-the-server"
					points={series.wait}
					max={1}
					autoScale
					scaleKind="percent"
					stepS={samples.step_s}
					start={samplesAt - span}
					end={samplesAt}
					format={pct}
					maxLabel="100%"
					{live}
				/>
			</div>
			{#if !hasContention}
				<div class="wait-collapse">
					<button type="button" class="wait-toggle" onclick={() => (showWaitCharts = false)}
						>Hide wait charts</button
					>
				</div>
			{/if}
		{:else}
			<div class="wait-strip">
				<div class="wait-cell" data-testid="chart-waiting-for-a-core">
					<span class="wait-label">Waiting for a core</span>
					<span class="wait-val">{waitReading(pressureNow, pressurePeak)}</span>
				</div>
				<div class="wait-cell" data-testid="chart-waiting-for-the-server">
					<span class="wait-label">Waiting for host CPU</span>
					<span class="wait-val">{waitReading(waitNow, waitPeak)}</span>
				</div>
				<button type="button" class="wait-toggle" onclick={() => (showWaitCharts = true)}
					>Show charts</button
				>
			</div>
		{/if}

		{#if samples.procs.length > 0}
			<div class="procs hk-col-form" data-testid="busiest-processes">
				<Disclosure
					bind:open={procsOpen}
					label="Busiest processes"
					meta={String(samples.procs.length)}
				>
					<table class="hk-table procs-table">
						<thead>
							<tr>
								<th scope="col">Process</th>
								<th scope="col" class="hk-num-col">CPU time</th>
								<th scope="col" class="hk-num-col">Peak memory</th>
							</tr>
						</thead>
						<tbody>
							{#each samples.procs as p (p.comm)}
								<tr>
									<td class="hk-mono proc-name">{p.comm}</td>
									<td class="hk-num-col num">{cpuTime(p.cpu_s)}</td>
									<td class="hk-num-col num">{bytes(p.rss_max_bytes)}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</Disclosure>
			</div>
		{/if}
	{/if}
</section>

<style>
	.usage-section {
		margin-top: 0;
	}
	.uhead {
		display: flex;
		align-items: center;
		margin-bottom: 1.125rem;
	}
	.charts {
		display: grid;
		align-items: end;
		gap: 1.5rem 2.25rem;
	}
	.charts--wait {
		margin-top: 1.5rem;
	}
	@container dash (min-width: 640px) {
		.charts {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}

	/* Compact contention readout when CPU wait metrics stay quiet (< 5%). */
	.wait-strip {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.625rem 1.75rem;
		margin-top: 1.25rem;
		padding: 0.6875rem 0;
		border-top: 1px solid var(--hk-hairline);
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 0.8125rem;
	}
	.wait-cell {
		display: inline-flex;
		align-items: baseline;
		gap: 0.5rem;
	}
	.wait-label {
		color: var(--hk-text-2);
		font-weight: 500;
	}
	.wait-val {
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.wait-collapse {
		margin-top: 0.5rem;
	}
	.wait-toggle {
		margin-left: auto;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		font-size: 0.75rem;
		font-weight: 500;
		color: var(--hk-text-3);
		cursor: pointer;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.wait-toggle:hover {
		color: var(--hk-text);
	}

	.procs {
		margin-top: 1.25rem;
	}
	.procs-table {
		margin-top: 0.25rem;
	}
	.proc-name {
		font-size: 0.8125rem;
	}
	.num {
		font-variant-numeric: tabular-nums;
	}
</style>
