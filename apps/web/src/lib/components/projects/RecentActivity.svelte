<!--
  The newest events across the running projects on /projects, a section
  under the list.
-->
<script lang="ts">
	import { agentLink } from '$lib/agent-link';
	import { onMount, untrack } from 'svelte';
	import { browser } from '$app/environment';
	import { resolve } from '$app/paths';
	import { listEvents } from '$lib/api/client';
	import { eventKind, eventSummary, noTerminalTurn, toneDot } from '$lib/events';
	import { billingStore } from '$lib/billing.svelte';
	import { clockTime, dateTime, dayLabel, relativeTime } from '$lib/format';
	import type { Project, ProjectEvent, Question } from '$lib/api/types';
	import { questionAt } from '$lib/components/project/questionOutcome';
	import { foldActivity, type Folded } from './activity';
	import AgentText from '$lib/hk/AgentText.svelte';
	import { plain } from '$lib/agentText';

	let {
		projects,
		pending = [],
		onsettled
	}: {
		projects: Project[];
		pending?: Question[];
		onsettled?: () => void;
	} = $props();

	const SHOWN = 5;
	const PER_PROJECT = 10;
	const FAN_OUT = 10;

	interface Row extends ProjectEvent {
		project: Pick<Project, 'id' | 'name'>;
	}

	let rows = $state<Folded<Row>[]>([]);

	let asked = $derived(
		projects
			.filter((p) => p.state === 'running')
			.sort((a, b) => (b.started_at ?? '').localeCompare(a.started_at ?? ''))
			.slice(0, FAN_OUT)
	);
	let key = $derived(asked.map((p) => p.id).join(','));
	let running = $derived(projects.filter((p) => p.state === 'running').length);

	let seq = 0;
	let settled = false;
	function settle() {
		if (settled) return;
		settled = true;
		onsettled?.();
	}
	async function load() {
		const mine = ++seq;
		const targets = asked.map((p) => ({ id: p.id, name: p.name }));
		const pages = await Promise.allSettled(
			targets.map((p) => listEvents(p.id, { limit: PER_PROJECT }))
		);
		if (mine !== seq) return;
		settle();
		const merged: Row[] = [];
		pages.forEach((r, i) => {
			if (r.status === 'fulfilled') {
				// A Workspace thread's turn output is read in Workspace (I-2615).
				for (const e of r.value) if (!noTerminalTurn(e)) merged.push({ ...e, project: targets[i] });
			}
		});
		if (merged.length === 0 && pages.some((r) => r.status === 'rejected')) return;
		merged.sort((a, b) => (a.ts < b.ts ? 1 : a.ts > b.ts ? -1 : 0));
		rows = foldActivity(merged).slice(0, SHOWN);
	}

	$effect(() => {
		void key;
		untrack(() => void load());
	});

	onMount(() => {
		if (!browser) return;
		const timer = setInterval(() => {
			if (document.visibilityState === 'visible') void load();
		}, 60_000);
		return () => clearInterval(timer);
	});

	function when(iso: string): string {
		return dayLabel(iso) === 'Today' ? clockTime(iso) : relativeTime(iso);
	}
</script>

{#if rows.length > 0}
	<section class="hk-section" aria-labelledby="recent-activity" data-testid="recent-activity">
		<div class="hk-section-head">
			<h2 id="recent-activity" class="hk-h2-app">Recent activity</h2>
			{#if running > FAN_OUT}
				<span>Newest {FAN_OUT} of {running} running</span>
			{/if}
		</div>
		<ol class="ra">
			{#each rows as e (`${e.project.id}-${e.id}`)}
				{@const waits =
					e.kind === 'agent_question' &&
					!!questionAt(
						pending.filter((q) => q.project_id === e.project.id),
						e.window,
						e.ts
					)}
				{@const k0 = eventKind(e.kind, e.agent, waits)}
				{@const k = e.kind === 'agent_question' && !waits ? { ...k0, label: 'asked' } : k0}
				{@const link = agentLink(e.link)}
				<li class="ra-row">
					<div class="ra-top">
						<span class="hk-dot {toneDot(k.tone)} kdot" aria-hidden="true"></span>
						<a href={resolve('/projects/[id]', { id: e.project.id })} class="ra-project"
							><span class="hk-sr">Project </span>{e.project.name}</a
						>
						<span class="ra-meta">
							{#if e.agent}<span>{e.agent}</span><span aria-hidden="true">·</span>{/if}<span
								>{k.label}</span
							>
						</span>
						<time class="ra-time" datetime={e.ts} title={dateTime(e.ts)}>{when(e.ts)}</time>
					</div>
					<div class="ra-body">
						<span
							class="ra-summary"
							title={plain(eventSummary(e.kind, e.summary, billingStore.me?.handle))}
							><AgentText
								text={eventSummary(e.kind, e.summary, billingStore.me?.handle)}
								mode="preview"
							/>{#if e.more > 0}<span class="ra-more">&nbsp;(+{e.more})</span>{/if}</span
						>
						{#if link}
							<!-- eslint-disable svelte/no-navigation-without-resolve -- the agent's own address, checked by agentLink -->
							<a class="hk-link ra-link" href={link.href} target="_blank" rel="noopener noreferrer"
								>{link.text}</a
							>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						{/if}
					</div>
				</li>
			{/each}
		</ol>
	</section>
{/if}

<style>
	.ra {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.ra-row {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s1);
		padding: var(--hk-row-y) 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.ra-top {
		display: flex;
		align-items: center;
		gap: 0.4375rem;
		min-width: 0;
		font-size: 0.8125rem;
	}
	.kdot {
		flex: none;
		width: 6px;
		height: 6px;
	}
	.ra-project {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: 500;
		font-feature-settings: normal;
		color: var(--hk-text);
		text-decoration: none;
		text-underline-offset: 3px;
	}
	.ra-project:hover {
		text-decoration: underline;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
	}
	.ra-meta {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
		flex: none;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
	.ra-time {
		margin-left: auto;
		flex: none;
		font-size: 0.75rem;
		font-variant-numeric: tabular-nums;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
	.ra-body {
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
		padding-left: 0.8125rem;
		min-width: 0;
	}
	.ra-summary {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		font-size: 0.8125rem;
		line-height: 1.4;
		color: var(--hk-text-2);
		overflow-wrap: anywhere;
	}
	.ra-more {
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.ra-link {
		align-self: flex-start;
		max-width: 100%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 0.75rem;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.ra-project {
			padding-block: 0.5rem;
			margin-block: -0.5rem;
		}
	}
</style>
