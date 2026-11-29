<script lang="ts">
	// /questions (DECISIONS I-841): every question an agent waits on, under
	// its project's name, count and state, answered in place; then the last
	// 7 days' closed ones, each with its outcome and where it came from.
	// Between them, the agents waiting at a prompt in their own terminal,
	// as `repose questions` names them: a permission prompt notifies
	// nobody (DECISIONS I-1744), so this page is where it is seen.
	// The pending list is the rail's own (lib/questions.svelte.ts): this
	// page's 10s poll hands it each answer, so the rail reads nothing more.
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { listQuestions } from '$lib/api/client';
	import { PollFailure } from '$lib/api/toast';
	import { pollWhileVisible } from '$lib/poll';
	import { clock } from '$lib/clock.svelte';
	import { title } from '$lib/title';
	import { pendingQuestions } from '$lib/questions.svelte';
	import { projectsStore } from '$lib/projects.svelte';
	import { ANSWERED_DAYS, answeredRows } from '$lib/question-view';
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

	async function refresh() {
		const first = questions === undefined;
		const before = new Set((questions ?? []).map((q) => q.id));
		try {
			const [list] = await Promise.all([
				listQuestions('pending'),
				first ? readAll() : undefined,
				projectsStore.refresh(first ? 30_000 : 10_000)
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
	/** Agents at a terminal prompt (`needs_input`) on running machines. */
	let atPrompt = $derived(
		(projectsStore.list ?? []).flatMap((p) =>
			p.state === 'running'
				? (p.signals?.agents ?? [])
						.filter((a) => a.state === 'needs_input')
						.map((a) => ({ project: p, name: a.window || a.agent }))
				: []
		)
	);
	let shown = $derived(showAll ? rows : rows.slice(0, ANSWERED_SHOWN));
</script>

<svelte:head><title>{title('Questions')}</title></svelte:head>

<PageShell title="Questions">
	<LoadState
		status={questions !== undefined ? 'ready' : loadFailed ? 'failed' : 'loading'}
		onretry={refresh}
		error={loadError}
	>
		<WaitingCard
			bind:questions={() => questions ?? [], (v) => (questions = v)}
			group
			{projectOf}
			empty="No questions waiting."
			onclosed={() => void readAll()}
		/>

		{#if atPrompt.length > 0}
			<section class="hk-section" aria-labelledby="prompt-title" data-testid="at-prompt">
				<div class="hk-section-head">
					<h2 id="prompt-title" class="hk-h2-app">Waiting at a prompt in their terminal</h2>
				</div>
				<ul class="prompt-list">
					{#each atPrompt as w (w.project.id + w.name)}
						<li class="prompt-row">
							<span><span class="prompt-agent">{w.name}</span> on {w.project.name}</span>
							<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve()'s path with the section's hash -->
							<a
								class="hk-link"
								href={resolve('/projects/[id]', { id: w.project.id }) + '#messages'}
								>Answer in Messages</a
							>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						</li>
					{/each}
				</ul>
			</section>
		{/if}

		{#if rows.length > 0}
			<section class="hk-section answered" aria-labelledby="answered-title">
				<div class="hk-section-head">
					<h2 id="answered-title" class="hk-h2-app">Answered</h2>
					<span>Last {ANSWERED_DAYS} days</span>
				</div>
				<ol class="answered-list" data-testid="answered">
					{#each shown as r (r.question.id)}
						<AnsweredRow row={r} live={live(r.question.project_id)} />
					{/each}
				</ol>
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
		gap: 0.25rem 1rem;
		padding: 0.75rem 0;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.prompt-row:first-child {
		border-top: 0;
		padding-top: 0;
	}
	.prompt-agent {
		font-family: var(--hk-font-mono);
		color: var(--hk-text);
	}
	.answered-list {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.amore {
		margin-top: 0.5rem;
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
