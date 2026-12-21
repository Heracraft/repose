<!--
  The machine's Workspace threads on its Overview (DECISIONS I-2615): five
  rows at most, what needs you first, then errors, work under way and the
  newest, each row a link that opens its thread in Workspace. The rows are
  the guest's own list, read by the page when the machine's sample shows an
  agent outside a terminal. A machine that does not answer (resting, an
  older base, a slow guest) gets the same rows from this browser's
  Workspace cache, with the time and no state, since nothing says the
  state still holds. The page draws this only when there is a row to
  draw, and in place of Messages, never beside it: on a machine that has
  both, `sides` is the control that switches between them, drawn where
  the heading would be. The count shows only when the machine has more
  threads than the rows drawn.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { resolve } from '$app/paths';
	import { ageShort, dateTime } from '$lib/format';
	import { clock } from '$lib/clock.svelte';
	import { agentLabel } from './agentLabel';
	import type { ThreadRow, ThreadRows } from './threads';

	let {
		slug,
		view,
		live,
		sides
	}: {
		slug: string;
		/** The rows to draw and how many threads are open (threads.ts). */
		view: ThreadRows;
		/** The rows are the guest's own list; false for this browser's cache. */
		live: boolean;
		/** The Threads and Messages control, in place of the heading and its count. */
		sides?: Snippet;
	} = $props();

	let workspace = $derived(resolve('/(workspace)/workspace/[machine]', { machine: slug }));

	const WORDS: Record<string, string> = {
		working: 'working',
		needs_you: 'needs you',
		error: 'error'
	};
	const DOTS: Record<string, string> = {
		working: 'hk-dot--busy',
		needs_you: 'hk-dot--warn',
		error: 'hk-dot--err'
	};
	/** A live thread's word, or '' for an idle one and for a row from the cache. */
	const word = (r: ThreadRow) => (r.status ? (WORDS[r.status] ?? '') : '');
	/** "12m ago" on the page's 30-second clock, or '' for a time that does not parse. */
	const age = (iso: string) => (Number.isFinite(Date.parse(iso)) ? ageShort(iso, clock.now) : '');
</script>

<section class="hk-section" aria-labelledby="threads-title" data-testid="threads-card">
	<div class="hk-section-head">
		{#if sides}
			{@render sides()}
			<h2 id="threads-title" class="hk-sr">Threads</h2>
		{:else}
			<h2 id="threads-title" class="hk-h2-app">
				Threads{#if live && view.open > view.rows.length}<span class="hk-count">{view.open}</span
					>{/if}
			</h2>
		{/if}
		{#if view.open > view.rows.length}
			<a
				class="hk-link hk-link--solo all"
				href={resolve('/(workspace)/workspace/[machine]', { machine: slug })}>All threads</a
			>
		{/if}
	</div>
	<ul class="threads" data-source={live ? 'guest' : 'cache'}>
		{#each view.rows as r (r.id)}
			{@const w = word(r)}
			<li class="thread" data-status={r.status}>
				<span class="what">
					<span
						class="hk-dot {(r.status && DOTS[r.status]) || 'hk-dot--idle'} dot"
						aria-hidden="true"
					></span>
					<span class="names">
						<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- resolve() with a query appended -->
						<a class="hk-name-link title" href={`${workspace}?thread=${encodeURIComponent(r.id)}`}
							>{r.title || 'Untitled thread'}</a
						>
						<span class="hk-row-sub sub"
							>{agentLabel(r.agent)}{#if w}&nbsp;· {w}{:else if age(r.updatedAt)}&nbsp;· <time
									datetime={r.updatedAt}>{age(r.updatedAt)}</time
								>{/if}</span
						>
					</span>
				</span>
				<span class="agent">{agentLabel(r.agent)}</span>
				<!-- What asks for you is the strong one; work under way is quiet. -->
				<span class="state" class:state--asks={r.status === 'needs_you' || r.status === 'error'}>
					{#if w}{w}{:else if age(r.updatedAt)}<time
							datetime={r.updatedAt}
							title={dateTime(r.updatedAt)}>{age(r.updatedAt)}</time
						>{/if}
				</span>
			</li>
		{/each}
	</ul>
</section>

<style>
	.threads {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	/* The one row (system.md "Rows"): 44px, a hairline over each row, as a
	   list with no header has on the ground (Waiting on you), and one
	   closing the list. The title's link covers the row. */
	.thread {
		position: relative;
		isolation: isolate;
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		column-gap: var(--hk-col-x);
		align-items: start;
		padding-block: var(--hk-row-y);
		border-top: 1px solid var(--hk-hairline);
		line-height: 1.25rem;
	}
	.thread::before {
		content: '';
		position: absolute;
		inset: 0 calc(-1 * var(--hk-row-bleed));
		z-index: -1;
		border-radius: var(--hk-radius-sm);
		pointer-events: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.thread:hover::before {
			background: var(--hk-hover);
		}
	}
	/* The dot sits on the title's line, 10px before it. */
	.what {
		display: flex;
		align-items: flex-start;
		gap: 0.625rem;
		min-width: 0;
	}
	.dot {
		margin-top: 0.4375rem;
	}
	.names {
		min-width: 0;
	}
	.title {
		display: block;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 0.875rem;
		font-weight: 500;
	}
	.title::after {
		content: '';
		position: absolute;
		inset: 0;
	}
	.title:focus-visible {
		outline: none;
	}
	.title:focus-visible::after {
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
		border-radius: var(--hk-radius-xs);
	}
	.sub {
		display: block;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.agent,
	.state {
		display: none;
		font-size: 0.8125rem;
		white-space: nowrap;
		font-variant-numeric: tabular-nums;
	}
	.agent {
		color: var(--hk-text-2);
	}
	.state {
		color: var(--hk-text-3);
		text-align: right;
	}
	.state--asks {
		color: var(--hk-text);
		font-weight: 500;
	}
	@media (min-width: 640px) {
		.thread {
			grid-template-columns: minmax(0, 1fr) 5.5rem 4.5rem;
		}
		.sub {
			display: none;
		}
		.agent,
		.state {
			display: block;
		}
	}
	.hk-section-head > .all {
		color: var(--hk-accent);
	}
	/* A thumb's 44px, the row's height unchanged. */
	@media (pointer: coarse), (max-width: 639.98px) {
		.hk-section-head > .all {
			display: inline-flex;
			align-items: center;
			min-height: 2.75rem;
			margin-block: -0.6875rem;
		}
	}
	@media (forced-colors: active) {
		.dot {
			forced-color-adjust: none;
			background: CanvasText;
		}
	}
</style>
