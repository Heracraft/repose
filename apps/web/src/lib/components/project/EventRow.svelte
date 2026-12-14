<!--
  One event on the project page (I-662, I-837), on Guide B's log grid:
  its time, its kind as a word with a 6px dot (amber for a question or
  input asked, red for an error, grey otherwise), the agent, and the
  summary held to two lines, which a click opens in full. The word
  carries the kind; the dot is a cue. guest_state_changed is the
  machine's state, drawn as the state list draws it. On a phone the time,
  kind and agent share the first line and the summary takes the second.
  A row whose notification went nowhere says so under the summary
  (I-1280); one that was sent says nothing.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import StateDot from '$lib/components/StateDot.svelte';
	import { eventKind, eventSummary, notSent, toneDot as dotFor } from '$lib/events';
	import { billingStore } from '$lib/billing.svelte';
	import { clockTime, dateTime } from '$lib/format';
	import { agentLink } from '$lib/agent-link';
	import { splitTicks } from './ticks';
	import AgentText from '$lib/hk/AgentText.svelte';
	import { outcomeLine } from './questionOutcome';
	import type { GuestState, ProjectEvent, Question } from '$lib/api/types';

	let {
		event,
		question
	}: {
		event: ProjectEvent;
		/** The question an asking event is, when the list could match it: amber
		 *  only while it waits, and its outcome under the summary once it closed. */
		question?: Question;
	} = $props();

	const STATES: GuestState[] = [
		'running',
		'stopped',
		'creating',
		'building',
		'starting',
		'stopping',
		'restoring',
		'destroying',
		'destroyed',
		'error'
	];

	let waiting = $derived(question?.state === 'pending');
	let closed = $derived(question && !waiting ? question : undefined);
	let info = $derived.by(() => {
		const k = eventKind(event.kind, event.agent, waiting);
		// An answered question reads as asked, in grey (council r1).
		return closed ? { ...k, label: 'asked' } : k;
	});
	let machineState = $derived(
		event.kind === 'guest_state_changed' && (STATES as string[]).includes(event.summary)
			? (event.summary as GuestState)
			: undefined
	);
	let toneDot = $derived(dotFor(info.tone));
	let link = $derived(agentLink(event.link));
	let unsent = $derived(notSent(event.delivered));

	// The summary turns into a button only when two lines cut it short; a
	// button on every row would be a tab stop that does nothing.
	let open = $state(false);
	let clamped = $state(false);
	let text = $state<HTMLElement | undefined>(undefined);

	function measure() {
		if (text && !open) clamped = text.scrollHeight > text.clientHeight + 1;
	}

	onMount(() => {
		measure();
		const ro = new ResizeObserver(measure);
		if (text) ro.observe(text);
		return () => ro.disconnect();
	});
</script>

<li class="event-row" data-testid="event-row" data-kind={event.kind} data-tone={info.tone}>
	<time class="time" datetime={event.ts} title={dateTime(event.ts)}>{clockTime(event.ts)}</time>
	<span class="kind"
		><span class="hk-dot {toneDot} kdot" aria-hidden="true"></span>{info.label}</span
	>
	<span
		class="agent"
		title={event.window && event.window !== event.agent ? `window ${event.window}` : undefined}
		>{event.agent === 'shell' ? 'Terminal' : (event.agent ?? '')}</span
	>
	<!-- repose's own sentences quote a command in backticks; it is drawn
	     as code, never the backticks (I-837). An agent's markdown is drawn
	     as its words, bold as words and code as code, lists joined on one
	     line (council r1; pass2-dash N5 kept the raw syntax). -->
	{#snippet words()}{#if event.source === 'api' && event.kind !== 'agent_prompted'}{#each splitTicks(event.summary) as part, i (i)}{#if part.code}<code
						>{part.text}</code
					>{:else}{part.text}{/if}{/each}{:else}<AgentText
				text={eventSummary(event.kind, event.summary, billingStore.me?.handle)}
				mode="preview"
			/>{/if}{/snippet}
	<span class="summary">
		{#if machineState}
			<StateDot state={machineState} />
		{:else if clamped || open}
			<button
				type="button"
				class="more"
				class:line-clamp-2={!open}
				aria-expanded={open}
				onclick={() => (open = !open)}
				bind:this={text}>{@render words()}</button
			>
		{:else}
			<span class="line-clamp-2" bind:this={text}>{@render words()}</span>
		{/if}
		{#if link}
			<!-- eslint-disable svelte/no-navigation-without-resolve -- the agent's own address, checked by agentLink -->
			<a class="hk-link elink" href={link.href} target="_blank" rel="noopener noreferrer"
				>{link.text}</a
			>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		{/if}
		{#if closed}
			<span class="unsent" data-testid="event-outcome"
				>{outcomeLine(closed)}{#if closed.answered_at}<span aria-hidden="true">&nbsp;·&nbsp;</span
					><time datetime={closed.answered_at}>{clockTime(closed.answered_at)}</time>{/if}</span
			>
		{/if}
		{#if unsent}
			<span class="unsent" data-testid="event-unsent">{unsent}</span>
		{/if}
	</span>
</li>

<style>
	/* Guide B 12.17: time, kind, agent, then the summary taking the rest. */
	.event-row {
		display: grid;
		grid-template-columns: auto auto minmax(0, 1fr);
		grid-template-areas:
			'time kind agent'
			'summary summary summary';
		column-gap: 0.75rem;
		row-gap: 0.25rem;
		align-items: baseline;
		padding: 0.625rem 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.time {
		grid-area: time;
		font-size: 0.75rem;
		font-variant-numeric: tabular-nums;
		color: var(--hk-text-3);
	}
	.kind {
		grid-area: kind;
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		min-width: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		white-space: nowrap;
	}
	.kdot {
		width: 6px;
		height: 6px;
	}
	.agent {
		grid-area: agent;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.summary {
		grid-area: summary;
		min-width: 0;
		font-size: 0.875rem;
		color: var(--hk-text);
		overflow-wrap: anywhere;
	}
	.elink {
		display: inline-block;
		margin-top: 0.125rem;
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.unsent {
		display: block;
		margin-top: 0.125rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.more {
		width: 100%;
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		color: inherit;
		text-align: left;
		cursor: pointer;
	}
	@media (min-width: 640px) {
		.event-row {
			grid-template-columns: 3.5rem 6.5rem 5.5rem minmax(0, 1fr);
			grid-template-areas: 'time kind agent summary';
			row-gap: 0;
		}
	}
	@media (forced-colors: active) {
		.kdot {
			forced-color-adjust: none;
			background: CanvasText;
		}
	}
</style>
