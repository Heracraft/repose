<script lang="ts">
	// /questions (DECISIONS I-841): every question an agent waits on, under
	// its project's name, count and state, answered in place; then the last
	// 7 days' closed ones, each with its outcome and where it came from.
	// Under "Waiting on you", after the questions, the agents waiting at a
	// prompt in their own terminal, as `repose questions` names them: a
	// permission prompt notifies nobody (DECISIONS I-1744).
	// The pending list is the rail's own (lib/questions.svelte.ts): this
	// page's 10s poll hands it each answer, so the rail reads nothing more.
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { listQuestions } from '$lib/api/client';
	import { PollFailure } from '$lib/api/toast';
	import { pollWhileVisible, type PollReason } from '$lib/poll';
	import { clock } from '$lib/clock.svelte';
	import { title } from '$lib/title';
	import { pendingQuestions } from '$lib/questions.svelte';
	import { projectsStore } from '$lib/projects.svelte';
	import { ANSWERED_DAYS, answeredRows, type AnsweredRow as Row } from '$lib/question-view';
	import { clockTime, dayLabel } from '$lib/format';
	import PageShell from '$lib/components/PageShell.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import AnsweredRow from '$lib/components/questions/AnsweredRow.svelte';
	import WaitingCard from '$lib/components/questions/WaitingCard.svelte';
	import type { Question } from '$lib/api/types';

	/** Rows of Answered drawn before "Show all N". */
	const ANSWERED_SHOWN = 10;

	let questions = $state<Question[] | undefined>(undefined);
	let all = $state<Question[]>([]);
	let loadFailed = $state(false);
	let loadError = $state<string | undefined>(undefined);
	let showAll = $state(false);
	/** When the closed list was last read; it moves only when a question closes. */
	let lastAll = 0;

	const failure = new PollFailure('Could not load questions.');

	async function readAll() {
		try {
			// A side read: passive, so its answer never clears an outage the
			// pending list reported (I-393).
			all = await listQuestions('all', { passive: true });
			lastAll = Date.now();
		} catch {
			// Answered keeps what it showed.
		}
	}

	async function refresh(reason: PollReason = 'interval') {
		const first = questions === undefined;
		const before = new Set((questions ?? []).map((q) => q.id));
		const projectsMaxAge =
			reason === 'visibility' || reason === 'focus' ? 2_000 : first ? 30_000 : 10_000;
		try {
			const [list] = await Promise.all([
				listQuestions('pending'),
				first ? readAll() : undefined,
				projectsStore.refresh(projectsMaxAge)
			]);
			questions = list;
			pendingQuestions.set(list);
			loadFailed = false;
			failure.ok();
			// A question that left the pending list closed somewhere: Answered
			// gains it now, not on the minute.
			const left = [...before].some((id) => !list.some((q) => q.id === id));
			if (!first && (left || Date.now() - lastAll >= 60_000)) await readAll();
		} catch (err) {
			if (questions === undefined) {
				loadFailed = true;
				loadError = loadErrorText(err, 'Could not load questions.');
			}
			failure.fail(err, questions === undefined);
		}
	}

	onMount(() => {
		const stopClock = clock.use();
		const stopPoll = pollWhileVisible(refresh);
		return () => {
			stopClock();
			stopPoll();
		};
	});

	const projectOf = (id: string) => projectsStore.list?.find((p) => p.id === id);
	/** A project that is gone keeps its name, unlinked: its page would be a 404. */
	const live = (id: string) => !projectsStore.list || !!projectOf(id);

	let rows = $derived(answeredRows(all, clock.now));
	/** Agents at a terminal prompt with no question of theirs pending (I-1744). */
	let atPrompt = $derived(pendingQuestions.prompts);
	let shown = $derived(showAll ? rows : rows.slice(0, ANSWERED_SHOWN));
	/** Nothing waits: the title's line says so and the section is left out (council r1). */
	let none = $derived(questions !== undefined && questions.length === 0 && atPrompt.length === 0);
	/**
	 * Answered, under one head a day ("Today", "Yesterday", "Thu 3 Dec"),
	 * as Events groups its rows; each row then shows its time alone.
	 */
	let days = $derived.by(() => {
		const out: { day: string; rows: Row[] }[] = [];
		const now = new Date(clock.now);
		for (const r of shown) {
			const at = r.question.answered_at ?? r.question.created_at;
			const day = dayLabel(at, now);
			const row = { ...r, when: clockTime(at) };
			const last = out.at(-1);
			if (last && last.day === day) last.rows.push(row);
			else out.push({ day, rows: [row] });
		}
		return out;
	});
</script>

<svelte:head><title>{title('Questions')}</title></svelte:head>

{#snippet noneLine()}
	<span data-testid="questions-empty">No questions waiting.</span>
{/snippet}

<PageShell title="Questions" width="list" lede={none ? noneLine : undefined}>
	<LoadState
		status={questions !== undefined ? 'ready' : loadFailed ? 'failed' : 'loading'}
		onretry={refresh}
		error={loadError}
	>
		<WaitingCard
			bind:questions={() => questions ?? [], (v) => (questions = v)}
			group
			hideHeading
			{projectOf}
			onclosed={() => void readAll()}
			promptCount={atPrompt.length}
		>
			{#snippet prompts()}
				<div data-testid="at-prompt">
					<p class="hk-group-label prompt-head">At a prompt in their terminal</p>
					<ul class="prompt-list">
						{#each atPrompt as w (w.project.id + ' ' + w.to)}
							<li class="prompt-row">
								<span
									><span class="prompt-agent">{w.name}</span>{w.outside ? ' (no terminal)' : ''} on {w
										.project.name}</span
								>
								{#if w.reachable}
									<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve()'s path with the box's agent and the section's hash -->
									<a
										class="hk-link"
										href={resolve('/projects/[id]', { id: w.project.id }) +
											'?to=' +
											encodeURIComponent(w.to) +
											'#messages'}>Answer in Messages</a
									>
									<!-- eslint-enable svelte/no-navigation-without-resolve -->
								{:else}
									<span class="prompt-where">Answer it where it runs.</span>
								{/if}
							</li>
						{/each}
					</ul>
				</div>
			{/snippet}
		</WaitingCard>

		{#if rows.length > 0}
			<section class="hk-section" aria-labelledby="answered-title">
				<div class="hk-section-head">
					<h2 id="answered-title" class="hk-h2-app">Answered</h2>
					<span>Last {ANSWERED_DAYS} days</span>
				</div>
				<div data-testid="answered">
					{#each days as d (d.day)}
						<h3 class="hk-group-label day-head">{d.day}</h3>
						<ol class="answered-list">
							{#each d.rows as r (r.question.id)}
								<AnsweredRow row={r} live={live(r.question.project_id)} />
							{/each}
						</ol>
					{/each}
				</div>
				{#if rows.length > ANSWERED_SHOWN}
					<div class="amore">
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm"
							onclick={() => (showAll = !showAll)}
							>{showAll ? 'Show fewer' : `Show all ${rows.length}`}</button
						>
					</div>
				{/if}
			</section>
		{/if}
	</LoadState>
</PageShell>

<style>
	.prompt-list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.prompt-row {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: space-between;
		gap: var(--hk-s1) var(--hk-s4);
		padding: var(--hk-row-y) 0;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.prompt-head {
		margin: var(--hk-s6) 0 var(--hk-s2);
	}
	.prompt-where {
		color: var(--hk-text-3);
	}
	.prompt-agent {
		font-weight: 500;
		color: var(--hk-text);
	}
	.answered-list {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	/* A day's label over its rows, 24px under the day before. */
	.day-head {
		margin: var(--hk-s6) 0 var(--hk-s2);
	}
	.day-head:first-child {
		margin-top: 0;
	}
	.amore {
		margin-top: var(--hk-s2);
	}
	.amore .hk-btn-ghost {
		margin-left: -0.625rem;
	}
	@media (forced-colors: active) {
		.amore .hk-btn-ghost {
			margin-inline: 0;
		}
	}
</style>
