<!--
  The machine behind a project (I-837): memory in use now (the newest
  sample, I-492) and the disk (the guest's root filesystem, I-567) as
  meters, then this project's egress this billing period. The size's
  cores and memory are on the page's status line, so the section does not
  repeat them. For an hour after the whole machine ran out of memory,
  "out of memory 12m ago" under the memory figure (I-1943). Under the
  disk, Resize…, which opens the
  page's resize panel across the frame under this row, since a form needs
  room (I-680).
-->
<script module lang="ts">
	/** The disk sizes Resize offers, as /docs/machine names them (20 to 320 GB). */
	export const DISK_SIZES_GB = [20, 40, 80, 160, 320];
</script>

<script lang="ts">
	import Meter from '$lib/components/Meter.svelte';
	import { diskFullPercent } from '$lib/disk';
	import { ageShort, bytes, classMemoryGB, dateTime, gb, gbs, unsized } from '$lib/format';
	import type { Project } from '$lib/api/types';
	import { frozenSince } from '$lib/frozen';
	import { notAnsweringSince, parkedText, restingWaitText, sizedDownText } from '$lib/answering';
	import { onMount } from 'svelte';
	import { clock } from '$lib/clock.svelte';
	import { recentOOM } from '$lib/events';

	let {
		project,
		memUsed,
		memTotal,
		egressGb,
		busy = false,
		resizeOpen = false,
		oomEvents = [],
		onresizetoggle
	}: {
		project: Project;
		/** The newest sample's memory in use, in bytes; undefined while not running. */
		memUsed?: number;
		/** The machine's memory in bytes, from the samples. */
		memTotal?: number;
		/** This project's egress this billing period, in GB; undefined with billing off. */
		egressGb?: number;
		/** Another operation runs: Resize… waits. */
		busy?: boolean;
		/** The page's resize panel is open. */
		resizeOpen?: boolean;
		/** Opens the page's resize panel, or closes it when open. */
		onresizetoggle: () => void;
		/** The project's events the page has read, the newest oom_killed among them (I-1943). */
		oomEvents?: readonly { kind: string; ts: string }[];
	} = $props();

	// "out of memory 12m ago" moves with the 30-second clock and goes an
	// hour after the newest oom_killed event (I-1943).
	onMount(() => clock.use());
	let oomAt = $derived(recentOOM(oomEvents, clock.now));

	const GIB = 1024 * 1024 * 1024;

	let memBytes = $derived(memTotal ?? classMemoryGB(project.class) * GIB);
	// A machine on a host of the account's own has no size and may use the
	// whole host (I-1630): the samples' memory is the host's, and the
	// figure says whose (I-1632).
	let memText = $derived(
		memUsed === undefined
			? ''
			: unsized(project) && project.host_name && !project.vm
				? `${bytes(memUsed)} of ${project.host_name}'s ${bytes(memBytes)}`
				: `${bytes(memUsed)} of ${bytes(memBytes)}`
	);

	// Used is the guest's root filesystem, what its writes run out of; the
	// volume's allocated figure keeps deleted files until the daily fstrim
	// and is not shown (I-567, I-585).
	let diskUsed = $derived(project.root_used_bytes);
	let diskSize = $derived(project.root_size_bytes || project.volume_bytes);
	let full = $derived(diskFullPercent(project));
	let frozen = $derived(frozenSince(project));
	// A Mac machine resting as a save reports no memory in use (hostd,
	// I-1690 amendment): it holds none of the Mac's.
	let givenBack = $derived(!!frozen && !!project.vm && project.mem_used_bytes === 0);
	// "Memory in use" beside "2.4 GB of e2e-mac's 11.7 GB" wrapped at 1440
	// (review-dash 9): on an owned machine the figure carries the host's
	// name, so the label is the one word (I-1654).
	let memLabel = $derived(
		project.vm ? 'Memory held' : unsized(project) ? 'Memory' : 'Memory in use'
	);
	// On a Mac the figure is what macOS gives up for the machine, its VM's
	// footprint (I-1712), against the size its VM got; the samples' figure
	// is what the guest uses, which is not what decides the next start.
	let held = $derived(
		project.state === 'running' && project.vm && project.mem_used_bytes
			? project.mem_used_bytes
			: undefined
	);
</script>

<section class="hk-section machine" data-testid="machine-card" aria-labelledby="machine-title">
	<div class="hk-section-head">
		<h2 id="machine-title" class="hk-h2-app">Machine</h2>
	</div>

	<div class="meters">
		<div>
			{#if givenBack}
				<!-- Resting as a save on a Mac: its VM has ended and the Mac has
				     its memory back; the next connection reads it back first
				     (review-dash P2 #4). -->
				<div class="line" data-testid="memory-given-back">
					<span class="line-label">{memLabel}</span>
					<span class="line-value line-value--off">0 B, given back while it rests</span>
				</div>
			{:else if held !== undefined && project.vm}
				<div class:hk-meter-ice={!!frozen} data-testid="memory-held">
					<Meter
						label={memLabel}
						used={held / GIB}
						limit={project.vm.mem_bytes / GIB}
						valueText="{bytes(held)} of {bytes(project.vm.mem_bytes)}"
					/>
				</div>
			{:else if project.vm && project.state === 'running'}
				<!-- A Mac with no footprint read yet: no figure, rather than the
				     guest's own reading under "held" (review-dash-2 P3 5). -->
				<div class="line" data-testid="memory-held-none">
					<span class="line-label">{memLabel}</span>
					<span class="line-value line-value--off"
						>{parkedText(project) ? 'parked, kept' : 'no reading yet'}</span
					>
				</div>
			{:else if memUsed !== undefined}
				<!-- A frozen machine's memory is what is frozen: the bar fills in
				     ice ink with a lit top edge (lib/hk/frost.css). -->
				<div class:hk-meter-ice={!!frozen}>
					<Meter label={memLabel} used={memUsed / GIB} limit={memBytes / GIB} valueText={memText} />
				</div>
			{:else}
				<div class="line">
					<span class="line-label">{memLabel}</span>
					<span class="line-value line-value--off"
						>{parkedText(project)
							? 'parked, kept'
							: notAnsweringSince(project)
								? 'not answering'
								: project.state === 'running'
									? 'no reading yet'
									: 'not running'}</span
					>
				</div>
			{/if}
			{#if oomAt}
				<p class="oom" data-testid="oom-recent">
					<span class="hk-dot hk-dot--err" aria-hidden="true"></span>out of memory
					<time datetime={oomAt} title={dateTime(oomAt)}>{ageShort(oomAt, clock.now)}</time>
				</p>
			{/if}
		</div>

		<div>
			{#if diskUsed !== undefined && diskSize}
				<Meter
					label="Disk"
					used={diskUsed / GIB}
					limit={diskSize / GIB}
					valueText="{gb(diskUsed)} of {gb(diskSize)}"
				/>
			{:else}
				<div class="line">
					<span class="line-label">Disk</span>
					<span class="line-value">{gb(diskSize)}</span>
				</div>
			{/if}
			<div class="disk-foot">
				<span class="disk-facts">
					<!-- One size on screen, the meter's (what `repose status`
					     prints); the volume behind it is for Resize and a reader. -->
					<span class="hk-sr" data-testid="disk-volume">{gb(project.volume_bytes)} disk</span>
					{#if full !== null}
						<span class="disk-full" data-testid="disk-full"
							><span class="hk-dot hk-dot--warn" aria-hidden="true"></span>{full}% full</span
						>
					{/if}
				</span>
				<button
					type="button"
					id="resize-open"
					class="hk-btn-ghost hk-btn-sm resize"
					aria-expanded={resizeOpen}
					aria-controls="resize-panel"
					disabled={busy && !resizeOpen}
					onclick={onresizetoggle}>Resize…</button
				>
			</div>
		</div>

		{#if restingWaitText(project)}
			<!-- Resting as a save its locked Mac cannot read (I-1682, I-1712):
			     a connection is answered with this sentence. -->
			<p
				class="sized-down"
				data-testid="card-resting-waits"
				data-waits={project.resting?.waits_for}
			>
				{restingWaitText(project)}
			</p>
		{/if}

		{#if sizedDownText(project)}
			<p class="sized-down" data-testid="sized-down">{sizedDownText(project)}</p>
		{/if}

		{#if egressGb !== undefined}
			<div class="line" data-testid="egress-period">
				<span class="line-label">Egress this period</span>
				<span class="line-value">{gbs(egressGb)}</span>
			</div>
		{/if}
	</div>
</section>

<style>
	.meters {
		display: grid;
		gap: 1.25rem;
	}
	/* A figure with no bar, in the meter's top row. */
	.line {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 1rem;
		font-size: 0.8125rem;
	}
	.line-label {
		color: var(--hk-text-3);
	}
	.line-value {
		font-weight: 500;
		font-variant-numeric: tabular-nums;
		color: var(--hk-text);
	}
	.line-value--off {
		font-weight: 400;
		color: var(--hk-text-3);
	}
	.disk-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		min-height: 1.875rem;
		margin-top: 0.375rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.disk-facts {
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.75rem;
	}
	.disk-full {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--hk-text-2);
	}
	.oom {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		font-variant-numeric: tabular-nums;
	}
	.resize {
		margin-left: auto;
		margin-right: -0.625rem;
	}
	@media (forced-colors: active) {
		.resize {
			margin-right: 0;
		}
	}
	.sized-down {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
</style>
