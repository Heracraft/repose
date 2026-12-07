<!--
  "Waiting on you" (I-693, I-841): the questions agents wait on. On
  /questions every project's, grouped under each project's name, count and
  state; on /projects the first one and a link "N more on Questions"; on a
  project's Overview that project's, polled here. Each is a QuestionRow,
  answered in place. Older questions from one agent window fold under its
  newest. A question that closes, here or anywhere else (the terminal, the
  CLI, ntfy, email, Google Chat, the agent taking it back), stays 8
  seconds as one line saying how, then leaves. The head carries no count:
  the Questions place in the rail has the total, and each figure shows
  once a screen. Nothing is drawn while none waits, unless `empty` names
  the row to draw instead. A question the owner is answering (a row's
  field in use, the secret dialog open for it) is held open: the card
  calls the api's hold at once and every minute, and the row's expiry
  follows what the api answers (I-1242).
-->
<script lang="ts">
	import { onMount, tick, untrack, type Snippet } from 'svelte';
	import { page } from '$app/state';
	import { SvelteMap, SvelteSet } from 'svelte/reactivity';
	import { resolve } from '$app/paths';
	import {
		answerQuestion,
		answerSecretQuestion,
		cancelQuestion,
		holdQuestion,
		listAccountSecrets,
		listProjectQuestions,
		listQuestions,
		listSecrets,
		putSecret
	} from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { PollFailure, PollGroup, toastApiError } from '$lib/api/toast';
	import { pollWhileVisible } from '$lib/poll';
	import { Holder } from '$lib/hold';
	import { pendingQuestions } from '$lib/questions.svelte';
	import { clock } from '$lib/clock.svelte';
	import { CLOSED_LINE_MS, closedLine, layoutQuestions } from '$lib/question-view';
	import QuestionRow from './QuestionRow.svelte';
	import SecretDialog from '$lib/components/SecretDialog.svelte';
	import { toast } from 'svelte-sonner';
	import StateDot from '$lib/components/StateDot.svelte';
	import { frozenSince, pausedSince } from '$lib/frozen';
	import type { Project, Question } from '$lib/api/types';

	let {
		questions = $bindable([]),
		projectId,
		pollFailures,
		limit = 0,
		group = false,
		projectOf,
		empty,
		onclosed,
		testid = 'questions',
		hideHeading = false,
		prompts,
		promptCount = 0
	}: {
		/** The open questions; the page's first load fills it, so the card is in the first paint. */
		questions?: Question[];
		/** One project's card, which polls its own questions; without it, every project's, which the page polls. */
		projectId?: string;
		pollFailures?: PollGroup;
		/** Rows shown, folds left out, then "N more on Questions"; 0 shows every row. */
		limit?: number;
		/** Every project's questions under a head with its name, count and state, even when one project asks. */
		group?: boolean;
		/** The project behind a group head, for its state; the head leaves the state out without it. */
		projectOf?: (id: string) => Project | undefined;
		/** The empty row's words; without them nothing is drawn while none waits. */
		empty?: string;
		/** A question here closed, by this card or elsewhere. */
		onclosed?: (q: Question) => void;
		testid?: string;
		/** Replaces the serif H2 with a quiet group label (used on /questions directly under the H1). */
		hideHeading?: boolean;
		/** Rows for agents waiting at a prompt in their terminal, drawn after the questions (I-1744). */
		prompts?: Snippet;
		/** How many rows `prompts` draws; the empty row is left out while any are. */
		promptCount?: number;
	} = $props();

	/** Questions that closed while on screen, kept as their one line for 8 seconds. */
	const closed = new SvelteMap<string, Question>();
	/**
	 * Questions that left the open list without this card closing them,
	 * kept as they were while the card asks the api how they closed, so the
	 * row holds its place (and its focus) until its closing line replaces it.
	 */
	const leaving = new SvelteMap<string, Question>();
	/** Folded windows the reader opened, by their newest question's id. */
	const unfolded = new SvelteSet<string>();
	/** Per-question in-flight action (`Grant`, `Deny`, `dismiss`, or the answer text). */
	const pendingAction = new SvelteMap<string, string>();
	/** Timers clearing closed outcome lines, cancelled on unmount. */
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- timer handles, never rendered
	const closeTimers = new Map<string, ReturnType<typeof setTimeout>>();
	let notes = $state<Record<string, string>>({});
	let said = $state('');
	let section = $state<HTMLElement | undefined>(undefined);
	let heading = $state<HTMLElement | undefined>(undefined);

	let waiting = $derived(questions.filter((q) => !closed.has(q.id)));
	let open = $derived([...waiting, ...[...leaving.values()].filter((q) => !closed.has(q.id))]);
	let groups = $derived(layoutQuestions([...open, ...closed.values()]));
	let grouped = $derived(!projectId && limit === 0 && (group || groups.length > 1));

	const href = (q: { project_id: string }) => resolve('/projects/[id]', { id: q.project_id });

	// The page's group is fixed for its life, so reading it once is right.
	// svelte-ignore state_referenced_locally
	const pollFailure = new PollFailure('Could not load questions.', pollFailures);

	async function refresh() {
		try {
			// The page's own read (the list, the project) says whether the
			// api is up; the card's poll must not clear its outage bar.
			questions = projectId
				? await listProjectQuestions(projectId, true, { passive: true })
				: await listQuestions('pending', { passive: true });
			// Sync the rail's count, project dots and title's (N) immediately.
			if (projectId) pendingQuestions.setForProject(projectId, questions);
			else pendingQuestions.set(questions);
			pollFailure.ok();
		} catch (err) {
			pollFailure.fail(err);
		}
	}

	function clearCloseTimers() {
		for (const t of closeTimers.values()) clearTimeout(t);
		closeTimers.clear();
	}

	onMount(() => {
		const stopClock = clock.use();
		if (projectId) pendingQuestions.setForProject(projectId, questions);
		if (!projectId) {
			return () => {
				stopClock();
				holder.stopAll();
				clearCloseTimers();
			};
		}
		// The first load already has them; the poll's first tick waits its turn.
		let first = true;
		const stopPoll = pollWhileVisible(() => {
			if (first) {
				first = false;
				return;
			}
			return refresh();
		});
		return () => {
			stopClock();
			stopPoll();
			holder.stopAll();
			clearCloseTimers();
		};
	});

	// Holding (I-1242): a question the owner is answering is held open,
	// once at the start and then every minute, and the row's expiry
	// follows the api's answer. A hold that fails is nothing to say: the
	// next one is a minute away, and the answer itself still goes.
	const holder = new Holder();
	async function hold(q: Question) {
		try {
			const res = await holdQuestion(q.project_id, q.id);
			if (questions.some((c) => c.id === res.id && c.expires_at !== res.expires_at)) {
				questions = questions.map((c) =>
					c.id === res.id ? { ...c, expires_at: res.expires_at } : c
				);
				// The api's deadline is five minutes from its own now, so the
				// row counts it from this moment: against a tick up to 30 s
				// old it would read "expires in 6m".
				clock.read();
			}
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict') {
				// Closed elsewhere: nothing left to hold.
				holder.stop(q.id);
				const theirs = err.detail?.question as Question | undefined;
				if (theirs) close(theirs);
				void refresh();
			}
		}
	}
	function setHolding(q: Question, holding: boolean) {
		if (holding) holder.start(q.id, () => hold(q));
		else holder.stop(q.id);
	}
	// The secret dialog holds its question while it is open for a pending one.
	$effect(() => {
		const q = asking;
		if (!q || orphaned) return;
		untrack(() => setHolding(q, true));
		return () => holder.stop(q.id);
	});

	// The question whose secret the dialog takes (I-929), and what that
	// name would replace on its project, read when the dialog opens.
	let asking = $state<Question | undefined>(undefined);
	/**
	 * Why the question can no longer take the value (it closed: expired,
	 * dismissed, the agent stopped): Save then stores it as the project's
	 * secret without answering, so a pasted value is not lost (I-929).
	 */
	let orphaned = $state<string | undefined>(undefined);
	let ownNames = $state<Set<string>>(new Set());
	let accountNames = $state<Set<string>>(new Set());

	async function openSecret(q: Question, closedHow?: string) {
		asking = q;
		orphaned = closedHow;
		ownNames = new Set();
		accountNames = new Set();
		try {
			const [own, acct] = await Promise.all([
				listSecrets(q.project_id),
				listAccountSecrets().catch(() => [])
			]);
			if (asking?.id !== q.id) return;
			ownNames = new Set(own.map((s) => s.name));
			accountNames = new Set(acct.map((s) => s.name));
		} catch {
			// The dialog works without the note.
		}
	}

	function replaces(name: string): string | undefined {
		const p = asking?.project ?? 'the project';
		if (ownNames.has(name)) return `Replaces ${p}’s current ${name}.`;
		if (accountNames.has(name)) return `${p} uses it in place of your account’s ${name}.`;
		return undefined;
	}

	/** Stores the value as the project's secret, the question being closed. */
	async function saveOrphan(q: Question, base64: string): Promise<string | undefined> {
		try {
			await putSecret(q.project_id, q.secret ?? '', base64);
			toast.success(`Saved ${q.secret} on ${q.project}.`);
			asking = undefined;
			orphaned = undefined;
			return undefined;
		} catch (err) {
			if (err instanceof ApiError && err.code === 'invalid') return err.message;
			toastApiError(err, 'Could not save the secret.');
			return 'Could not save the secret. Try again.';
		}
	}

	async function saveSecret(q: Question, base64: string): Promise<string | undefined> {
		const hadFocus = true;
		try {
			const res = await answerSecretQuestion(q.project_id, q.id, base64);
			asking = undefined;
			void passFocus(q.id, hadFocus);
			close(res);
			questions = questions.filter((c) => c.id !== q.id);
			pendingQuestions.remove(q.id);
			await refresh();
			if (projectId) void pendingQuestions.refresh();
			return undefined;
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict') {
				// Closed elsewhere first: nothing was stored. The dialog keeps
				// the value and offers to save it as the project's secret.
				const theirs = err.detail?.question as Question | undefined;
				if (theirs) close(theirs);
				questions = questions.filter((c) => c.id !== q.id);
				pendingQuestions.remove(q.id);
				void refresh();
				if (projectId) void pendingQuestions.refresh();
				if (!theirs) return `Not saved: ${err.message}.`;
				orphaned = closedLine(theirs).text;
				return undefined;
			}
			if (err instanceof ApiError && err.code === 'invalid') return err.message;
			toastApiError(err, 'Could not save the secret.');
			return 'Could not save the secret. Try again.';
		}
	}

	// A notification's link opens the dialog for its question (I-929):
	// /projects/<id>?answer=<question id>. The query leaves the URL once
	// read, so a reload or Back does not open it again.
	let deepLinked = false;
	$effect(() => {
		const want = page.url.searchParams.get('answer');
		if (!want || deepLinked) return;
		const q = questions.find((c) => c.id === want);
		untrack(() => {
			deepLinked = true;
			// As billing drops ?checkout: the router's own state is kept.
			const url = new URL(location.href);
			url.searchParams.delete('answer');
			history.replaceState(history.state, '', url.pathname + url.search + url.hash);
			if (q?.state === 'pending' && q.secret) {
				void openSecret(q);
				return;
			}
			void (async () => {
				try {
					const all = projectId
						? await listProjectQuestions(projectId, false, { passive: true })
						: await listQuestions('all', { passive: true });
					const c = all.find((x) => x.id === want);
					if (c?.secret) void openSecret(c, c.state === 'pending' ? undefined : closedLine(c).text);
					else if (c) toast.info(`That question is closed: ${closedLine(c).text}.`);
				} catch {
					// The card still shows what waits.
				}
			})();
		});
	});

	/** Shows q's closing line for 8 seconds in its row and says it to a screen reader. */
	function close(q: Question) {
		if (q.state === 'pending') return;
		closed.set(q.id, q);
		said = closedLine(q).text;
		onclosed?.(q);
		const prev = closeTimers.get(q.id);
		if (prev) clearTimeout(prev);
		closeTimers.set(
			q.id,
			setTimeout(() => {
				closeTimers.delete(q.id);
				closed.delete(q.id);
			}, CLOSED_LINE_MS)
		);
	}

	// A question that leaves the open list without this card closing it was
	// closed somewhere else: hold its row, ask how once, and show that line.
	// A pre effect runs before the DOM would drop the row, so it never does.
	let known = new Map<string, Question>();
	$effect.pre(() => {
		const now = new Map(questions.map((q) => [q.id, q]));
		untrack(() => {
			const gone = [...known.values()].filter((q) => !now.has(q.id) && !closed.has(q.id));
			for (const id of now.keys()) leaving.delete(id);
			known = now;
			if (!gone.length) return;
			for (const q of gone) leaving.set(q.id, q);
			void lookUp(gone.map((q) => q.id));
		});
	});

	const holdsFocus = (id: string) =>
		!!section?.querySelector(`[data-qid="${id}"]`)?.contains(document.activeElement);

	async function lookUp(ids: string[]) {
		let all: Question[] = [];
		try {
			all = projectId
				? await listProjectQuestions(projectId, false, { passive: true })
				: await listQuestions('all', { passive: true });
		} catch {
			// The line is a courtesy; without it the row just goes.
		}
		for (const id of ids) {
			if (!leaving.has(id)) continue;
			// The row is still drawn, so whether it holds focus is current.
			void passFocus(id, holdsFocus(id));
			const q = all.find((c) => c.id === id);
			if (q) close(q);
			leaving.delete(id);
		}
	}

	/** After a row closes, the keyboard goes on to the next question (or the one above), else the card's title. */
	async function passFocus(id: string, hadFocus: boolean) {
		if (!section || !hadFocus) return;
		const row = section.querySelector(`[data-qid="${id}"]`);
		if (!row) return;
		const firsts = [...section.querySelectorAll<HTMLElement>('[data-qid]')];
		const at = firsts.indexOf(row as HTMLElement);
		// The next row's first control, else the nearest one above.
		const order = [...firsts.slice(at + 1), ...firsts.slice(0, at).reverse()];
		await tick();
		const next = order
			.map((r) => r.querySelector<HTMLElement>('[data-qrow-first]'))
			.find((el) => el?.isConnected);
		(next ?? heading)?.focus();
	}

	async function act(q: Question, answer?: string) {
		if (pendingAction.has(q.id)) return;
		// Read before the row's controls settle.
		const hadFocus = holdsFocus(q.id);
		pendingAction.set(q.id, answer === undefined ? 'dismiss' : answer);
		notes = { ...notes, [q.id]: '' };
		try {
			const res =
				answer === undefined
					? await cancelQuestion(q.project_id, q.id)
					: await answerQuestion(q.project_id, q.id, answer);
			holder.stop(q.id);
			void passFocus(q.id, hadFocus);
			close(res);
			// Drop from local state and global badge immediately before awaiting reconciliation.
			questions = questions.filter((c) => c.id !== q.id);
			pendingQuestions.remove(q.id);
			await refresh();
			// Reconcile the rail's count across all projects (lib/questions.svelte.ts).
			if (projectId) void pendingQuestions.refresh();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict') {
				// Closed elsewhere first: the row says how, from the api's copy.
				holder.stop(q.id);
				const theirs = err.detail?.question as Question | undefined;
				void passFocus(q.id, hadFocus);
				if (theirs) close(theirs);
				questions = questions.filter((c) => c.id !== q.id);
				pendingQuestions.remove(q.id);
				await refresh();
				if (projectId) void pendingQuestions.refresh();
			} else if (err instanceof ApiError && err.code === 'invalid') {
				const opts = (err.detail?.options as string[] | undefined) ?? q.options;
				notes = {
					...notes,
					[q.id]: opts.length ? `The answer is one of: ${opts.join(', ')}.` : err.message
				};
			} else {
				toastApiError(err, 'Could not send the answer.');
			}
		} finally {
			pendingAction.delete(q.id);
		}
	}

	/** The rows to draw, in order, up to the limit. */
	let shown = $derived.by(() => {
		let left = limit > 0 ? limit : Infinity;
		return groups
			.map((g) => {
				const rows = g.rows.slice(0, Math.max(0, left));
				left -= rows.length;
				return { ...g, rows };
			})
			.filter((g) => g.rows.length > 0);
	});
	/** Open questions past the limit, folded ones included: the "N more" link's count. */
	let more = $derived.by(() => {
		if (limit === 0) return 0;
		const drawn = shown.reduce(
			(n, g) => n + g.rows.filter((r) => r.question.state === 'pending').length,
			0
		);
		return Math.max(0, waiting.length - drawn);
	});
	const plural = (n: number) => (n === 1 ? 'question' : 'questions');
</script>

{#snippet row(q: Question, single: boolean)}
	<QuestionRow
		question={q}
		now={clock.now}
		projectHref={single ? href(q) : undefined}
		busy={pendingAction.has(q.id)}
		busyAction={pendingAction.get(q.id)}
		note={notes[q.id]}
		onanswer={(a) => act(q, a)}
		onsecret={() => openSecret(q)}
		ondismiss={() => act(q)}
		onhold={(h) => setHolding(q, h)}
	/>
{/snippet}

<SecretDialog
	open={!!asking}
	mode="ask"
	name={asking?.secret ?? ''}
	agent={asking?.agent ?? ''}
	reason={asking?.text ?? ''}
	link={asking?.link}
	target={asking?.project}
	existing={replaces}
	notice={orphaned
		? `The question is closed (${orphaned.toLowerCase()}). Save stores ${asking?.secret} on ${asking?.project} without answering it.`
		: undefined}
	saveLabel={orphaned ? 'Save anyway' : 'Save'}
	onsave={(_, b64) =>
		asking
			? orphaned
				? saveOrphan(asking, b64)
				: saveSecret(asking, b64)
			: Promise.resolve(undefined)}
	onclose={() => {
		const id = asking?.id;
		asking = undefined;
		orphaned = undefined;
		if (id)
			void tick().then(() =>
				section?.querySelector<HTMLElement>(`[data-qid="${id}"] [data-qrow-first]`)?.focus()
			);
	}}
/>

{#if open.length > 0 || closed.size > 0 || empty || promptCount > 0}
	<!-- A section on the page's paper, no frame (I-837). -->
	<section
		class="hk-section waiting"
		id="questions"
		data-testid={testid}
		aria-labelledby="questions-title"
		bind:this={section}
	>
		{#if hideHeading}
			<div class="hk-section-head">
				<h2 id="questions-title" class="hk-h2-app" tabindex="-1" bind:this={heading}>
					Waiting{#if waiting.length > 0}<span class="hk-count">{waiting.length}</span>{/if}
				</h2>
			</div>
		{:else}
			<div class="hk-section-head waiting-head">
				<h2 id="questions-title" class="hk-h2-app" tabindex="-1" bind:this={heading}>
					Waiting on you
				</h2>
			</div>
		{/if}
		<!-- Always in the page, so the line put in it is announced. -->
		<p class="hk-sr" role="status">{said}</p>
		{#if shown.length === 0 && empty && promptCount === 0}
			<div class="hk-empty-row" data-testid="questions-empty"><span>{empty}</span></div>
		{/if}
		<ul class="waiting-list" class:waiting-list--empty={shown.length === 0}>
			{#each shown as g (g.project_id)}
				{@const p = projectOf?.(g.project_id)}
				<li class="waiting-group" class:waiting-group--head={grouped}>
					{#if grouped}
						<p class="waiting-project">
							<a
								href={resolve('/projects/[id]', { id: g.project_id })}
								class="waiting-project-link hk-tap">{g.project}</a
							>
							{#if p}
								<span class="waiting-project-state"
									><StateDot
										state={p.state}
										frozen={!!frozenSince(p)}
										paused={!!pausedSince(p)}
									/></span
								>
							{/if}
							{#if g.pending > 1}
								<span class="waiting-project-sep" aria-hidden="true">·</span>
								<span class="waiting-project-n hk-num">{g.pending} {plural(g.pending)}</span>
							{/if}
						</p>
					{/if}
					<ul>
						{#each g.rows as r (r.question.id)}
							{@render row(r.question, !projectId && !grouped)}
							{#if r.folded.length > 0 && limit === 0}
								{#if unfolded.has(r.question.id)}
									{#each r.folded as f (f.id)}
										{@render row(f, !projectId && !grouped)}
									{/each}
								{:else}
									<li class="waiting-fold" data-testid="question-fold">
										<span
											>{r.folded.length} earlier {plural(r.folded.length)} from
											<span class="waiting-fold-agent">{r.question.agent}</span
											>{#if r.question.window && r.question.window !== r.question.agent}<span
													class="waiting-fold-window">&nbsp;· {r.question.window}</span
												>{/if}</span
										>
										<button
											type="button"
											class="hk-btn-ghost hk-btn-sm waiting-fold-show"
											onclick={() => unfolded.add(r.question.id)}>Show</button
										>
									</li>
								{/if}
							{/if}
						{/each}
					</ul>
				</li>
			{/each}
		</ul>
		{#if prompts && promptCount > 0}
			{@render prompts()}
		{/if}
		{#if more > 0}
			<a href={resolve('/questions')} class="hk-more hk-tap waiting-more"
				>{more} more on Questions</a
			>
		{/if}
	</section>
{/if}

<style>
	.waiting-head {
		justify-content: flex-start;
		align-items: center;
		gap: 0.625rem;
	}
	.waiting-list {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.waiting-list--empty {
		display: none;
	}
	.waiting-list ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	/* Each row hairline-topped, the first included: the head has no rule. */
	.waiting :global(.qrow),
	.waiting-fold {
		border-top: 1px solid var(--hk-hairline);
	}
	.waiting-group--head {
		border-top: 1px solid var(--hk-hairline);
	}
	/* On a surface the head and the rule under the block close the list:
	   rules run between its rows only (system.md "Surfaces"). */
	:global(.hk-well) > .waiting .waiting-list {
		border-bottom: 0;
	}
	:global(.hk-well)
		> .waiting
		.waiting-group:first-child
		> ul
		> :global(.qrow:first-child) {
		padding-top: 0;
		border-top: 0;
	}
	:global(.hk-well)
		> .waiting
		.waiting-group:last-child
		> ul
		> :global(.qrow:last-child) {
		padding-bottom: 0;
	}
	.waiting-group--head :global(.qrow:first-child) {
		border-top: 0;
		padding-top: var(--hk-s1);
	}
	.waiting-project {
		display: flex;
		align-items: baseline;
		gap: 0.5rem;
		margin: 0;
		padding: var(--hk-row-y) 0 0;
		font-size: 0.8125rem;
	}
	.waiting-project-link {
		font-weight: 500;
		font-feature-settings: normal;
		color: var(--hk-text);
		text-decoration: none;
		text-underline-offset: 3px;
	}
	.waiting-project-link:hover {
		text-decoration: underline;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
	}
	.waiting-project-sep {
		color: var(--hk-text-4);
	}
	.waiting-project-n {
		color: var(--hk-text-3);
	}
	.waiting-project-state {
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.waiting-fold {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 0.25rem 0.75rem;
		padding: 0.4375rem 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.waiting-fold-agent {
		font-family: var(--hk-font-mono);
	}
	.waiting-fold-show {
		margin-block: -0.25rem;
	}
	.waiting-more {
		margin-top: 0.75rem;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.waiting .waiting-more {
			margin-top: calc(0.75rem + (1lh - 2.75rem) / 2);
		}
	}
	/* A phone drops the window from the row's meta line, so the fold does too. */
	@media (max-width: 639.98px) {
		.waiting-fold-window {
			display: none;
		}
	}
</style>
