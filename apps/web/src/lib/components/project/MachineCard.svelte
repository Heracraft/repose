<!--
  The machine behind a project (I-837): its state and for how long, its
  size, where it runs when that is a host of the account's own, then
  memory in use now (the newest sample, I-492) and the disk (the guest's
  root filesystem, I-567) as meters, then this project's egress this
  billing period. The page's head is the name alone (owner, council round
  3), so the state word, the size and the uptime are read here, once.
  For an hour after the whole machine ran out of memory,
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
	import StateDot from '$lib/components/StateDot.svelte';
	import {
		ageShort,
		bytes,
		classMemoryGB,
		classVCPUs,
		dateTime,
		gb,
		gbs,
		sinceLabel,
		unsized,
		upLabel
	} from '$lib/format';
	import type { Project } from '$lib/api/types';
	import { frozenSince, notFrozenText, restingSince, restTier } from '$lib/frozen';
	import { notAnsweringSince, parkedText, restingWaitText, namesFailedText, sizedDownText } from '$lib/answering';
	import { onMount } from 'svelte';
	import { clock } from '$lib/clock.svelte';
	import { recentOOM } from '$lib/events';

	let {
		project,
		host,
		memUsed,
		memTotal,
		egressGb,
		busy = false,
		resizeOpen = false,
		oomEvents = [],
		onresizetoggle
	}: {
		project: Project;
		/** Where it runs, for an account with a host of its own: the host's name, `repose` or `-`. */
		host?: string;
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

	// "out of memory 12m ago" and "up 3m" move with the 30-second clock;
	// the first goes an hour after the newest oom_killed event (I-1943).
	onMount(() => clock.use());

	/** When the machine began to rest while idle, and its tier: paused or
	 * frozen (I-683, I-1818). */
	let resting = $derived(restingSince(project));
	let tier = $derived(restTier(project));
	// The size's cores (the api calls the field vcpus); a stopped machine is
	// not sampled, so the figure comes from the class (I-492, I-784). A
	// `tiny` sells half a core (I-1168), written as the CLI writes it.
	let vcpus = $derived(classVCPUs(project.class) || undefined);
	let coresLabel = $derived(
		vcpus === 0.5 ? 'half a core' : `${vcpus} ${vcpus === 1 ? 'core' : 'cores'}`
	);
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
		<button
			type="button"
			id="resize-open"
			class="hk-btn-ghost hk-btn-sm resize"
			aria-expanded={resizeOpen}
			disabled={busy && !resizeOpen}
			onclick={onresizetoggle}>Resize…</button
		>
	</div>

	<div class="meters">
		<div class="line line--mid">
			<span class="line-label">State</span>
			<span class="line-value state">
				<span data-testid="project-state"
					><StateDot
						state={project.state}
						frozen={tier === 'frozen'}
						paused={tier === 'paused'}
						silent={!!notAnsweringSince(project)}
					/></span
				>
				{#if resting}
					<span class="since" data-testid="frozen">{sinceLabel(resting, 'for', clock.now)}</span>
				{:else if project.state === 'running'}
					<span class="since">{upLabel(project.started_at, clock.now)}</span>
				{/if}
			</span>
		</div>

		<!-- A machine on a host of the account's own has no size (I-1630):
		     its memory, below, is the whole reading. -->
		{#if !unsized(project)}
			<div class="line">
				<span class="line-label">Size</span>
				<span class="line-value">
					<span data-testid="project-class">{project.class}</span>{#if vcpus}<span class="spec"
							>&nbsp;· {coresLabel} · {classMemoryGB(project.class)} GB</span
						>{/if}
				</span>
			</div>
		{/if}

		{#if host}
			<div class="line">
				<span class="line-label">Host</span>
				<span class="line-value" data-testid="project-host">{host}</span>
			</div>
		{/if}

		{#if project.gpu}
			<div class="line" data-testid="project-gpu">
				<span class="line-label">GPU</span>
				<span class="line-value">on</span>
			</div>
		{/if}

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
			<!-- One size on screen, the meter's (what `repose status` prints);
			     the volume behind it is for Resize and a reader. -->
			<span class="hk-sr" data-testid="disk-volume">{gb(project.volume_bytes)} disk</span>
			{#if full !== null}
				<p class="disk-full" data-testid="disk-full">
					<span class="hk-dot hk-dot--warn" aria-hidden="true"></span>{full}% full
				</p>
			{/if}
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

		{#if notFrozenText(project)}
			<!-- Paused past the freeze line and kept paused (I-2022, ENG-448). -->
			<p
				class="sized-down"
				data-testid="card-not-frozen"
				data-not-frozen={project.resting?.not_frozen}
			>
				{notFrozenText(project)}
			</p>
		{/if}

		{#if parkedText(project)}
			<!-- Parked on a Mac that waits for its user (I-1672): its memory is kept. -->
			<p class="sized-down" data-testid="parked" data-waits={project.parked?.waits_for}>
				{parkedText(project)}
			</p>
		{/if}

		{#if namesFailedText(project)}
			<p class="sized-down" data-testid="names-failed">{namesFailedText(project)}</p>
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
		gap: 1rem;
	}
	/* A figure with no bar, in the meter's top row. */
	.line {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 1rem;
		font-size: 0.8125rem;
	}
	/* The state's snowflake or dot has no text baseline to sit on. */
	.line--mid {
		align-items: center;
	}
	.line-label {
		flex: none;
		color: var(--hk-text-3);
	}
	.line-value {
		min-width: 0;
		text-align: right;
		font-weight: 500;
		font-variant-numeric: tabular-nums;
		color: var(--hk-text);
	}
	/* The state word as the head's line wrote it, then for how long, quiet. */
	.state {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 0 0.375rem;
	}
	.state > :global(span) {
		display: inline-flex;
	}
	.since,
	.spec {
		font-weight: 400;
		color: var(--hk-text-3);
	}
	.line-value--off {
		font-weight: 400;
		color: var(--hk-text-3);
	}
	.disk-full {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		font-variant-numeric: tabular-nums;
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
		margin-right: -0.5rem;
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
