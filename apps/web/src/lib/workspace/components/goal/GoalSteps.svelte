<!--
  A goal's steps, in the lead's order. The mark and the line under a title
  come from the step's thread: a step the lead calls "doing" whose thread
  sits idle says so.

  On the goal's page a done step says what the person now has, in the lead's
  words, and a press on any step opens it in place: its thread, and what
  proves it. A commit id means nothing to most people, so it stands there and
  nowhere else. A step done since the person looked reads in full ink, as an
  unread row does in the rail.

  With `compact` (beside a worker's thread) the list is a way around: a title
  opens its thread and nothing unfolds.
-->
<script lang="ts">
	import {
		foldSteps,
		isNewlyDone,
		proofOpensOutside,
		shortAge,
		spokenAge,
		type GoalStateKind,
		type Proof,
		type StepLook,
		type StepView
	} from '$lib/workspace/goals';
	import Icons from '../shell/Icons.svelte';
	import GoalText from './GoalText.svelte';
	import StepMark from './StepMark.svelte';

	let {
		views,
		goalKind,
		nowMs,
		seenAt,
		compact = false,
		brief = false,
		lead = 'the agent',
		activeThreadId,
		onOpenThread,
		onOpenProof,
		onOutsideLink
	}: {
		views: StepView[];
		/** The goal's state, so an idle thread in a paused or held goal says that and not "Idle". */
		goalKind?: GoalStateKind;
		nowMs: number;
		/** When the person last looked at this goal; steps done after it are new. */
		seenAt?: string;
		/** A narrow list beside a thread: titles lead to threads, and no step unfolds. */
		compact?: boolean;
		/** Something waits on the person above the steps: a done step keeps to its title until it is opened. */
		brief?: boolean;
		/** What the person calls the agent that leads. */
		lead?: string;
		/** The thread in the centre, beside these steps: its step is marked. */
		activeThreadId?: string;
		onOpenThread?: (threadId: string) => void;
		/** A commit or a file: it opens in the app. */
		onOpenProof?: (proof: Proof, view: StepView) => void;
		/** A PR or a URL: returns true when the host took the link. */
		onOutsideLink?: (href: string, event: MouseEvent) => boolean;
	} = $props();

	const uid = $props.id();
	let openIds = $state<string[]>([]);
	function toggle(id: string): void {
		openIds = openIds.includes(id) ? openIds.filter((x) => x !== id) : [...openIds, id];
	}

	let foldOpen = $state(false);
	let rows = $derived(foldSteps(views, { seenAt }));
	let fold = $derived(rows[0]?.kind === 'fold' ? rows[0].views : []);
	let rest = $derived(rows.flatMap((r) => (r.kind === 'step' ? [r.view] : [])));

	const WORD: Record<StepLook, string> = {
		done: 'Done',
		todo: 'To do',
		doing: 'Doing',
		stalled: 'Doing',
		blocked: 'Blocked',
		working: 'Working',
		waiting: 'Waiting on you',
		failed: 'Failed'
	};

	/** The line under a title: the thread's own state, said once. */
	function factLine(v: StepView): string {
		if (v.look === 'done') return '';
		if (v.look === 'working') return v.fact?.line ?? 'Working';
		if (v.look === 'waiting') return 'Waiting on you';
		if (v.look === 'failed') return 'Failed';
		// What is true of the thread, in the goal's own state words.
		if (v.reportWaits) return `Its report waits for ${lead}`;
		switch (v.fact?.kind) {
			case 'paused':
				return 'Paused';
			case 'kept':
			case 'limit':
				return 'Held';
			case 'settled':
				return 'Thread done';
			case 'gone':
				return 'Thread deleted';
			case 'idle': {
				if (v.look !== 'stalled') return '';
				// In a paused or held goal an idle thread is not a stalled one: it waits with the goal.
				if (goalKind === 'paused') return 'Paused';
				if (goalKind === 'held') return 'Held';
				const age = shortAge(v.fact.at, nowMs);
				return age && age !== 'now' ? `Idle for ${age}` : 'Idle';
			}
			default:
				return v.look === 'blocked' ? 'Blocked' : '';
		}
	}

	/** Whether a step has anything behind it: a thread or a proof to open. */
	function opens(v: StepView): boolean {
		return Boolean((v.thread && onOpenThread) || (v.proof && v.proof.kind !== 'text'));
	}
</script>

{#snippet proofButton(v: StepView)}
	{@const proof = v.proof}
	{#if proof && proof.kind !== 'text'}
		{#if proofOpensOutside(proof) && 'href' in proof && proof.href}
			<!-- eslint-disable svelte/no-navigation-without-resolve -- a proof outside this app -->
			<a
				class="gs-btn ws-btn-sm ws-interactive"
				href={proof.href}
				target="_blank"
				rel="noopener noreferrer"
				title={proof.href}
				onclick={(e) => {
					if (onOutsideLink?.(proof.href ?? '', e)) e.preventDefault();
				}}
			>
				<span class="gs-btn-text">
					{#if proof.kind === 'pr'}Pull request {proof.label}{:else if proof.kind === 'commit'}Commit <span class="gs-sha">{proof.label}</span>{:else}{proof.label}{/if}
				</span>
				<Icons name="external" size={11} />
			</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		{:else if proof.kind === 'pr'}
			<span class="gs-when">Pull request {proof.label}</span>
		{:else}
			<button
				type="button"
				class="gs-btn ws-btn-sm ws-interactive"
				title={proof.kind === 'file' ? `Open ${proof.path}` : undefined}
				onclick={() => onOpenProof?.(proof, v)}
			>
				<span class="gs-btn-text">
					{#if proof.kind === 'commit'}Changes <span class="gs-sha">{proof.label}</span>{:else}Open {proof.label}{/if}
				</span>
			</button>
		{/if}
	{/if}
{/snippet}

{#snippet stepRow(v: StepView)}
	{@const fact = factLine(v)}
	{@const canOpen = !compact && opens(v)}
	{@const isOpen = canOpen && openIds.includes(v.step.id)}
	{@const fresh = isNewlyDone(v.step, seenAt)}
	{@const moreId = `${uid}-${v.step.id}`}
	{@const tail = v.step.title.lastIndexOf(' ') + 1}
	<li class="gs-row" class:can-open={canOpen} class:is-open={isOpen} class:is-fresh={fresh} data-look={v.look} data-testid="goal-step">
		<span class="gs-mark"><StepMark look={v.look} label={WORD[v.look]} /></span>
		<div class="gs-main">
			{#if canOpen}
				<button
					type="button"
					class="gs-title is-press ws-interactive"
					aria-expanded={isOpen}
					aria-controls={isOpen ? moreId : undefined}
					onclick={() => toggle(v.step.id)}
				>
					<!-- The chevron keeps to the title's last word, however many lines the title takes. -->
					<span class="gs-title-text">{v.step.title.slice(0, tail)}<span class:gs-tail={v.step.title.length - tail <= 24}>{v.step.title.slice(tail)}{#if fresh}<span class="hk-sr">, new since you looked</span>{/if}&nbsp;<span class="gs-chev" aria-hidden="true"><Icons name="chevron-right" size={12} /></span></span></span>
				</button>
			{:else if compact && v.thread && onOpenThread}
				<button
					type="button"
					class="gs-title is-link ws-interactive"
					aria-current={v.thread.id === activeThreadId ? 'true' : undefined}
					title={v.look === 'done' ? v.step.title : `Open ${v.thread.title}`}
					onclick={() => v.thread && onOpenThread?.(v.thread.id)}
				>
					<span class="gs-title-text">{v.step.title}</span>
				</button>
			{:else}
				<span class="gs-title" title={v.look === 'done' ? v.step.title : undefined}>
					<span class="gs-title-text">{v.step.title}</span>
				</span>
			{/if}
			{#if fact}
				<p class="gs-fact" data-tone={v.look === 'waiting' ? 'wait' : v.look === 'failed' ? 'fail' : undefined}>{fact}</p>
			{/if}
			{#if v.step.note && !(v.look === 'done' && (compact || (brief && !isOpen)))}
				<!-- Done: what the person now has. Open: what the lead says about it. -->
				<p class="gs-note" class:is-got={v.look === 'done'}><GoalText text={v.step.note} {onOutsideLink} /></p>
			{/if}
			{#if v.proof?.kind === 'text'}
				<p class="gs-note"><GoalText text={v.proof.label} {onOutsideLink} /></p>
			{/if}
			{#if isOpen}
				<div class="gs-more" id={moreId}>
					{#if v.proof && v.proof.kind !== 'commit'}{@render proofButton(v)}{/if}
					{#if v.thread && onOpenThread}
						<button type="button" class="gs-btn ws-btn-sm ws-interactive" onclick={() => v.thread && onOpenThread?.(v.thread.id)}>
							Open thread
						</button>
					{/if}
					{#if v.proof?.kind === 'commit'}{@render proofButton(v)}{/if}
					{#if v.look === 'done'}
						<time class="gs-when" datetime={v.step.changed_at}>Done {spokenAge(v.step.changed_at, nowMs)}</time>
					{/if}
				</div>
			{/if}
		</div>
	</li>
{/snippet}

<ol class="gs" data-testid="goal-steps">
	{#if fold.length > 0}
		<li class="gs-fold-row">
			<button type="button" class="gs-fold ws-interactive" aria-expanded={foldOpen} onclick={() => (foldOpen = !foldOpen)}>
				<span class="gs-mark"><StepMark look="done" /></span>
				<!-- The heading carries the one count of steps. -->
				<span>Done steps</span>
				<span class="gs-fold-chev" class:is-open={foldOpen}><Icons name="chevron-right" size={12} /></span>
			</button>
		</li>
		{#if foldOpen}
			{#each fold as v (v.step.id)}
				{@render stepRow(v)}
			{/each}
		{/if}
	{/if}
	{#each rest as v (v.step.id)}
		{@render stepRow(v)}
	{/each}
</ol>

<style>
	.gs {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gs-row {
		position: relative;
		display: grid;
		grid-template-columns: 14px minmax(0, 1fr);
		column-gap: 10px;
		align-items: start;
		padding: 6px 0;
		font-size: var(--ws-text-md);
		line-height: 20px;
	}
	.gs-mark {
		display: inline-flex;
		align-items: center;
		height: 20px;
	}
	.gs-main {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		min-width: 0;
	}
	.gs-title-text {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		overflow: hidden;
	}
	.gs-title {
		display: block;
		max-width: 100%;
		margin: 0;
		padding: 0;
		border: 0;
		background: none;
		color: var(--ws-ink);
		font: inherit;
		font-weight: 500;
		text-align: left;
		overflow-wrap: anywhere;
	}
	.gs-title.is-link,
	.gs-title.is-press {
		cursor: pointer;
		border-radius: 3px;
	}
	/* The whole row takes the press; the fill reaches past the text on both sides. */
	.gs-title.is-press::after {
		content: '';
		position: absolute;
		inset: 0 -8px;
		border-radius: var(--ws-radius-btn-sm, 6px);
	}
	.gs-tail {
		white-space: nowrap;
	}
	.gs-chev {
		display: inline-flex;
		vertical-align: -1px;
		color: var(--ws-ink-3);
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-row.is-open .gs-chev {
		transform: rotate(90deg);
	}
	.gs-title.is-press:focus-visible {
		outline: none;
	}
	.gs-title.is-press:focus-visible::after,
	.gs-title:not(.is-press):focus-visible,
	.gs-btn:focus-visible,
	.gs-fold:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gs-row[data-look='todo'] .gs-title {
		color: var(--ws-ink-2);
		font-weight: 400;
	}
	/* Done recedes, unless it is news. */
	.gs-row[data-look='done'] .gs-title {
		color: var(--ws-ink-2);
		font-weight: 400;
	}
	.gs-row[data-look='done'].is-fresh .gs-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.gs-row .gs-title[aria-current='true'] {
		font-weight: 600;
		color: var(--ws-ink);
	}
	.gs-fact,
	.gs-note {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
		text-wrap: pretty;
	}
	.gs-note:not(.is-got) {
		color: var(--ws-ink-3);
	}
	.gs-fact[data-tone='wait'] {
		color: var(--ws-status-approval);
	}
	.gs-fact[data-tone='fail'] {
		color: var(--ws-status-failed);
	}
	/* Two lines at rest; the whole of it once the step is open. */
	.gs-row:not(.is-open) .gs-note.is-got {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
	}
	/* Links and buttons stand above the row's own press. */
	.gs-note :global(a),
	.gs-more {
		position: relative;
		z-index: 1;
	}
	.gs-more {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
		margin: 8px 0 4px;
	}
	.gs-btn {
		min-width: 0;
		max-width: 100%;
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink);
		text-decoration: none;
	}
	.gs-btn-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.gs-sha {
		margin-left: 2px;
		color: var(--ws-ink-3);
		font-family: var(--hk-font-mono);
		font-variant-ligatures: no-contextual;
	}
	.gs-when {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.gs-fold-row {
		padding: 2px 0;
	}
	.gs-fold {
		display: inline-flex;
		align-items: center;
		gap: 10px;
		height: 28px;
		margin: 0 0 0 -6px;
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-md);
		cursor: pointer;
	}
	.gs-fold-chev {
		display: inline-flex;
		margin-left: -4px;
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-fold-chev.is-open {
		transform: rotate(90deg);
	}
	@media (hover: hover) and (pointer: fine) {
		.gs-title.is-link:hover {
			text-decoration: underline;
			text-decoration-color: var(--ws-border-hover);
			text-underline-offset: 3px;
		}
		.gs-title.is-press:hover::after {
			background: var(--ws-hover-canvas);
		}
		.gs-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
		}
		.gs-fold:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink-2);
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.gs-chev,
		.gs-fold-chev {
			transition: none;
		}
	}
	@media (max-width: 767.98px) {
		.gs-row {
			padding: 8px 0;
		}
		/* A finger needs the room the pointer does not. */
		.gs-row.can-open {
			min-height: 40px;
			box-sizing: border-box;
		}
		.gs-title.is-link {
			position: relative;
		}
		.gs-title.is-link::after {
			content: '';
			position: absolute;
			inset: -10px -6px;
		}
		.gs-fold {
			height: 40px;
		}
	}
</style>
