<!--
  One goal, in the centre, on its lead's thread (DECISIONS I-2650). At the
  top, always in view: the goal's one state (goalState: the word every
  surface shows), what there is to open (goalOpens: the running page, the
  pull request), the lead's log, Pause or Resume, and under them the goal's own words and the
  lead's `now` sentence. Then, each only when it has content: what waits on
  the person, or once finished what was tested and left out; the steps with
  what each one gave; what was decided. The last thing the person said to the
  lead, and its answer, sit at the foot, above the thread's composer.

  What a person wants now and then is in the header's one menu
  (shell/TopHeader.svelte): rename, a search in the log, all changes. With `view`
  "log" only the top shows, with the way back: the thread's own timeline takes
  the rest (canvas/AgentCanvas.svelte), under the same composer.

  Everything live here is read from the goal's threads. The goal itself
  carries the lead's words and nothing about who works or waits.
-->
<script lang="ts" module>
	// How the person last acted, anywhere in the app. Focus moves into the page only for
	// someone on the keyboard: after a press or a link a ring on the first option is noise.
	let lastInput: 'keyboard' | 'pointer' | undefined;
	if (typeof window !== 'undefined') {
		window.addEventListener('keydown', (e) => { if (!e.metaKey && !e.ctrlKey && !e.altKey || e.key === 'Enter') lastInput = 'keyboard'; }, true);
		window.addEventListener('pointerdown', () => (lastInput = 'pointer'), true);
	}
</script>

<script lang="ts">
	import { tick, type Snippet } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		decisionWindow,
		goalMark,
		goalOpens,
		goalProgress,
		goalState,
		goalThreads,
		goalTitle,
		goalWaiting,
		isNewDecision,
		isNewlyDone,
		leadName,
		reportsWaiting,
		shortAge,
		spokenAge,
		stepView,
		type GoalOpen,
		type Proof,
		type StepView
	} from '$lib/workspace/goals';
	import type { AccountUsage, Goal, PendingApproval, ThreadSummary } from '$lib/workspace/types';
	import { agentName, formatLimitReset } from '$lib/workspace/usageLimits';
	import ApprovalCard from '../canvas/ApprovalCard.svelte';
	import Icons from '../shell/Icons.svelte';
	import GoalSteps from './GoalSteps.svelte';
	import GoalText from './GoalText.svelte';
	import KeepForMe from './KeepForMe.svelte';
	import StepMark from './StepMark.svelte';

	let {
		goal,
		title: titleProp,
		threads,
		approvals,
		leadQueue,
		accounts = [],
		nowMs,
		seenAt,
		reserve = 0,
		view = 'page',
		exchange,
		onToggleLog,
		onPause,
		onResume,
		onMarkAllDone,
		onContinue,
		onReserve,
		onOpenThread,
		onOpenProof,
		onOutsideLink,
		onOpenLink
	}: {
		goal: Goal;
		/** The one name the rail, the header and the list share; the goal's own when none is given. */
		title?: string;
		threads: readonly ThreadSummary[];
		approvals: readonly PendingApproval[];
		/** The lead's queue, when the app holds it: an agent's message there is a report that waits. */
		leadQueue?: readonly { peer_origin?: { from_thread_id?: string; from_id?: string } }[];
		/** The machine's accounts as their agents last said, for the line a held goal shows. */
		accounts?: readonly AccountUsage[];
		nowMs: number;
		/** When the person last looked at this goal; decisions after it are new. */
		seenAt?: string;
		/** Percent of each limit kept for the person. */
		reserve?: number;
		/** `log`: the lead's thread shows under the top, in place of the steps. */
		view?: 'page' | 'log';
		/** What the person last said to the lead and its answer, for the foot of the page. */
		exchange?: Snippet;
		/** Goes to the lead's log and back. Left out while there is no page to go back to. */
		onToggleLog?: () => void;
		onPause: () => Promise<unknown>;
		onResume: () => Promise<unknown>;
		/** Asks before it marks the goal's open threads done. */
		onMarkAllDone: () => void;
		/** Tells the lead to go on with a goal that stalled. */
		onContinue: () => Promise<unknown>;
		onReserve: (percent: number) => Promise<unknown>;
		onOpenThread: (threadId: string) => void;
		onOpenProof: (proof: Proof, view: StepView) => void;
		onOutsideLink?: (href: string, event: MouseEvent) => boolean;
		/** One of the head's links: returns true when the app opened it, as Preview does a running page. */
		onOpenLink?: (href: string, event: MouseEvent) => boolean;
	} = $props();

	let title = $derived(titleProp?.trim() || goalTitle(goal));
	let mine = $derived(goalThreads(goal, threads));
	let lead = $derived(mine.find((t) => t.id === goal.lead_thread_id));
	let openThreads = $derived(mine.filter((t) => !t.settled));
	let status = $derived(goalState(goal, threads, accounts, { approvals, reserve }));
	let waiting = $derived(goalWaiting(goal, threads, approvals));
	let progress = $derived(goalProgress(goal));
	let newlyDone = $derived(goal.steps.filter((s) => isNewlyDone(s, seenAt)).length);
	let toOpen = $derived(goalOpens(goal));
	let tested = $derived(goal.finished_at ? (goal.tested?.trim() ?? '') : '');
	let leftOut = $derived(goal.finished_at ? (goal.left_out?.trim() ?? '') : '');
	// Until the goal's threads have loaded, a step says only what the lead wrote:
	// a thread that is not in the list yet is not a deleted one.
	let views = $derived(
		goal.steps.map((s) =>
			stepView(mine.length > 0 ? s : { ...s, thread_id: undefined }, mine, approvals, goal.machine, { reportsFrom: reportsWaiting(leadQueue) })
		)
	);

	// ---- The goal's words
	let wordsOpen = $state(false);
	// A goal of up to three lines shows whole; a longer one folds there, and "Show" opens it.
	// Beside an open right pane the page is narrow and the words would take more lines: they
	// keep the lines they had at full width, so the steps under them hold still.
	const WORD_LINES = 3;
	let wordsEl = $state<HTMLElement | undefined>(undefined);
	let wordsWidth = $state(0);
	let pageWidth = $state(0);
	let wideLines = $state(0);
	let measuredFor = '';
	let wordsCut = $state(false);
	let wordsClamp = $derived(pageWidth > 0 && pageWidth < 480 ? 2 : pageWidth >= 880 || !wideLines ? WORD_LINES : wideLines);
	$effect(() => {
		void goal.text;
		void wordsWidth;
		void wordsClamp;
		if (!wordsEl || wordsOpen) return;
		wordsCut = wordsEl.scrollHeight > wordsEl.clientHeight + 1;
		// The page's width as it is now: the bound value can be a frame behind the words' own.
		const wide = (rootEl?.clientWidth ?? 0) >= 880;
		const key = `${goal.machine}/${goal.lead_thread_id}`;
		if (wide) wideLines = Math.max(1, Math.round(wordsEl.clientHeight / 20));
		else if (key !== measuredFor) wideLines = 0;
		measuredFor = key;
	});

	// ---- Decided
	let decisionPages = $state(0);
	let decided = $derived(decisionWindow(goal.decisions, seenAt, { pages: decisionPages }));
	let freshDecisions = $derived(decided.shown.filter((d) => isNewDecision(d, seenAt)));
	let olderDecisions = $derived(decided.shown.filter((d) => !isNewDecision(d, seenAt)));

	// Another goal in the same place starts folded again.
	let shownKey = '';
	$effect(() => {
		const key = `${goal.machine}/${goal.lead_thread_id}`;
		if (key === shownKey) return;
		shownKey = key;
		wordsOpen = false;
		decisionPages = 0;
		keepOpen = false;
		nowOpen = false;
		focusOnOpen = true;
		// A goal's page opens at its top, whatever the last one was scrolled to.
		if (scrollEl) scrollEl.scrollTop = 0;
	});

	// ---- A held goal: which account, how full, when it opens
	let keepOpen = $state(false);
	let heldLine = $derived.by((): string => {
		const by = status.kind === 'held' ? status.heldBy : undefined;
		if (!by) return '';
		const name = agentName(by.agent);
		const at = formatLimitReset(by.opensAt, nowMs);
		const resets = at ? ` It resets ${/^\d/.test(at) ? `at ${at}` : at}.` : '';
		if (by.by === 'limit') return `${name} reached its limit.${resets}`;
		const used =
			by.usedPercent !== undefined ? `${name}'s ${by.limit ?? 'limit'} is ${by.usedPercent}% used` : `${name} is near its limit`;
		return reserve > 0 ? `${used}, and you keep ${reserve}%.${resets}` : `${used}.${resets}`;
	});

	function fullTime(iso: string | undefined): string {
		if (!iso) return '';
		const ts = Date.parse(iso);
		return Number.isFinite(ts) ? new Date(ts).toLocaleString() : '';
	}

	// ---- Pause and resume
	let pausing = $state(false);
	async function togglePause(): Promise<void> {
		if (pausing) return;
		pausing = true;
		try {
			await (goal.paused_at ? onResume() : onPause());
		} catch (err) {
			toast.error(formatWorkspaceError(err, goal.paused_at ? 'Could not resume the goal' : 'Could not pause the goal'));
		} finally {
			pausing = false;
		}
	}
	let canPause = $derived(!goal.finished_at && status.leadOpen);
	// Stalled: work is left and nothing runs. Only the person can move it on.
	let canContinue = $derived(status.kind === 'idle' && status.attention && !!lead);
	let continuing = $state(false);
	async function continueGoal(): Promise<void> {
		if (continuing) return;
		continuing = true;
		try {
			await onContinue();
		} catch (err) {
			toast.error(formatWorkspaceError(err, `Could not send to ${leadName(lead)}`));
		} finally {
			continuing = false;
		}
	}

	// ---- now: the lead's own sentence, said as the lead's
	let nowOpen = $state(false);
	let nowFolded = $derived(status.paused || ['paused', 'held', 'closed', 'idle', 'blocked'].includes(status.kind));
	let nowBy = $derived.by(() => {
		const age = shortAge(goal.now_at, nowMs);
		const name = leadName(lead, { start: true });
		return !age ? `${name}:` : age === 'now' ? `${name}, just now:` : `${name}, ${age} ago:`;
	});
	let canMarkDone = $derived(!!goal.finished_at && openThreads.length > 0);

	// ---- Focus: on what waits as the page opens, and still on the page after an answer
	let rootEl = $state<HTMLElement | undefined>(undefined);
	let scrollEl = $state<HTMLElement | undefined>(undefined);
	let stateEl = $state<HTMLElement | undefined>(undefined);
	let focusOnOpen = true;
	let cards = $derived(waiting.approvals.map((apr) => ({ apr, from: mine.find((t) => t.id === apr.thread_id) })));
	let cardIds = $derived(cards.map((c) => c.apr.id));

	function focusFirstCard(): boolean {
		const card = rootEl?.querySelector<HTMLElement>('[data-goal-card]');
		if (!card) return false;
		const target =
			card.querySelector<HTMLElement>('[role="radio"], input:not([disabled]):not([type="hidden"]), textarea:not([disabled])') ??
			card.querySelector<HTMLElement>('.approval-card button:not([disabled]), button:not([disabled]):not(.gp-from)') ??
			rootEl?.querySelector<HTMLElement>('#gp-wait-h');
		target?.focus();
		return true;
	}

	let lastCardIds: string[] = [];
	$effect(() => {
		const ids = cardIds;
		const prev = lastCardIds;
		lastCardIds = ids;
		void tick().then(() => {
			// A person who used the pointer, or came by a link, keeps their focus where it is.
			if (lastInput !== 'keyboard') {
				focusOnOpen = false;
				return;
			}
			if (focusOnOpen) {
				// The page just opened on this goal: the first thing that waits takes the keyboard.
				if (ids.length > 0 && focusFirstCard()) focusOnOpen = false;
				return;
			}
			// A card went (answered, allowed, dismissed). If focus went with it, keep it on the page.
			const gone = prev.some((id) => !ids.includes(id));
			const lost = !document.activeElement || document.activeElement === document.body;
			if (gone && lost && !focusFirstCard()) stateEl?.focus();
		});
	});
	$effect(() => {
		// Only what waits as the page opens takes focus; a card that arrives later must not pull it away.
		void goal.lead_thread_id;
		const timer = setTimeout(() => (focusOnOpen = false), 1500);
		return () => clearTimeout(timer);
	});

	let hasWait = $derived(waiting.approvals.length + waiting.asking.length + waiting.failed.length > 0);
	let hasSide = $derived(goal.decisions.length > 0);
</script>

{#snippet threadRow(t: ThreadSummary, tone: 'wait' | 'fail')}
	<li class="gp-ask">
		<span class="gp-ask-mark"><StepMark look={tone === 'wait' ? 'waiting' : 'failed'} /></span>
		<div class="gp-ask-main">
			<p class="gp-ask-title">{t.title}</p>
			<p class="gp-ask-sub" data-tone={tone}>
				{#if tone === 'fail'}
					{t.last_error?.trim() || 'Its last turn failed.'}
				{:else}
					Asked {spokenAge(t.updated_at, nowMs)}
				{/if}
			</p>
		</div>
		<button type="button" class="gp-btn ws-btn-sm ws-interactive" onclick={() => onOpenThread(t.id)}>Open</button>
	</li>
{/snippet}

{#snippet openLink(item: GoalOpen, main: boolean)}
	<!-- eslint-disable svelte/no-navigation-without-resolve -- an address the lead gave, outside this app -->
	<a
		class="gp-btn ws-btn-sm ws-interactive"
		class:gp-btn-main={main}
		href={item.href}
		target="_blank"
		rel="noopener noreferrer"
		title={item.href}
		data-testid="goal-open"
		onclick={(e) => {
			if (onOpenLink?.(item.href, e)) e.preventDefault();
		}}
	>
		<Icons name={item.kind === 'page' ? 'globe' : item.kind === 'pr' ? 'git-pr' : 'external'} size={12} />
		<span class="gp-open-text">{item.label}</span>
	</a>
	<!-- eslint-enable svelte/no-navigation-without-resolve -->
{/snippet}

<section
	class="gp"
	aria-label={`Goal: ${title}`}
	data-testid="goal-panel"
	data-state={status.kind}
	data-view={view}
	bind:this={rootEl}
	bind:clientWidth={pageWidth}
>
	<!-- The shell's header holds the goal's name, its menu and the way back. -->
	<h2 class="hk-sr">{title}</h2>

	<div class="gp-top">
		<div class="gp-frame gp-top-frame">
			<div class="gp-state-row">
				<p class="gp-state" data-testid="goal-state" data-kind={status.kind} tabindex="-1" bind:this={stateEl}>
					{#if ['paused', 'held', 'finished', 'failed'].includes(goalMark(status))}<StepMark look={goalMark(status)} />{/if}
					<span>{status.label}</span>
				</p>
				<div class="gp-state-actions">
					{#if view === 'page'}
						<!-- What there is to look at stands first. A narrow page gives it a row of its own, under the lead's line. -->
						{#each toOpen as item, i (item.href)}
							<span class="gp-open-wide">{@render openLink(item, status.kind === 'finished' && i === 0)}</span>
						{/each}
					{/if}
					{#if onToggleLog}
						<!-- One button there and back, in one place, so a second press returns. -->
						<button type="button" class="gp-btn ws-btn-sm ws-interactive" data-testid="goal-log" onclick={onToggleLog}>
							<Icons name={view === 'log' ? 'arrow-left' : 'message'} size={12} />
							<span>{view === 'log' ? 'Back to the goal' : 'Log'}</span>
						</button>
					{/if}
					{#if canContinue}
						<button
							type="button"
							class="gp-btn gp-btn-main ws-btn-sm ws-interactive"
							aria-disabled={continuing}
							data-testid="goal-continue"
							title={`Tell ${leadName(lead)} to continue with the goal`}
							onclick={() => void continueGoal()}
						>
							<span>Continue</span>
						</button>
					{/if}
					{#if canPause}
						<button
							type="button"
							class="gp-btn ws-btn-sm ws-interactive"
							aria-disabled={pausing}
							data-testid="goal-pause"
							onclick={() => void togglePause()}
						>
							<Icons name={goal.paused_at ? 'play' : 'pause'} size={12} />
							<span>{goal.paused_at ? 'Resume' : 'Pause'}</span>
						</button>
					{:else if canMarkDone}
						<button type="button" class="gp-btn ws-btn-sm ws-interactive" data-testid="goal-mark-done" onclick={onMarkAllDone}>
							<Icons name="check" size={12} />
							<span>Mark all done</span>
						</button>
					{/if}
				</div>
			</div>
			{#if heldLine}
				<p class="gp-held" data-testid="goal-held">
					<span>{heldLine}</span>
					<button type="button" class="gp-inline ws-interactive" aria-expanded={keepOpen} aria-controls="gp-keep" onclick={() => (keepOpen = !keepOpen)}>
						Change
					</button>
				</p>
				{#if keepOpen}
					<div class="gp-keep" id="gp-keep"><KeepForMe {reserve} {onReserve} /></div>
				{/if}
			{/if}
			{#if views.length > 0}
				<!-- Once steps exist the goal's own words stand here. Before that the log under this shows them. -->
				<div class="gp-words" class:is-open={wordsOpen} data-testid="goal-text">
					<p
						class="gp-line"
						class:is-clamped={!wordsOpen}
						style:--gp-clamp={wordsClamp}
						bind:this={wordsEl}
						bind:clientWidth={wordsWidth}
					>
						<span class="gp-line-by">Goal:</span>
						<GoalText text={goal.text.trim()} {onOutsideLink} />
					</p>
					{#if wordsCut || wordsOpen}
						<button type="button" class="gp-show ws-interactive" aria-expanded={wordsOpen} onclick={() => (wordsOpen = !wordsOpen)}>
							{wordsOpen ? 'Hide' : 'Show'}
						</button>
					{/if}
				</div>
			{/if}
			{#if goal.now.trim()}
				<!-- The lead's word, marked as the lead's and dated: it is not the goal's state. It has
				     room for two lines, so a narrower page moves nothing under it. -->
				<div class="gp-now">
					{#if nowFolded && !nowOpen}
						<button type="button" class="gp-line is-folded ws-interactive" data-testid="goal-now" aria-expanded="false" title={goal.now} onclick={() => (nowOpen = true)}>
							<span class="gp-line-by" title={fullTime(goal.now_at)}>{nowBy}</span>
							{goal.now}
						</button>
					{:else}
						<p class="gp-line" data-testid="goal-now">
							<span class="gp-line-by" title={fullTime(goal.now_at)}>{nowBy}</span>
							<GoalText text={goal.now} {onOutsideLink} />
						</p>
					{/if}
				</div>
			{/if}
			{#if view === 'page' && toOpen.length > 0}
				<div class="gp-open-row">
					{#each toOpen as item, i (item.href)}{@render openLink(item, status.kind === 'finished' && i === 0)}{/each}
				</div>
			{/if}
		</div>
	</div>

	{#if view === 'page'}
		<div class="gp-scroll ws-scroll" bind:this={scrollEl}>
			<div class="gp-frame gp-grid" class:has-side={hasSide}>
				{#if hasWait}
					<div class="gp-wait">
						{#if waiting.approvals.length + waiting.asking.length > 0}
							<section class="gp-sec" aria-labelledby="gp-wait-h" data-testid="goal-waiting">
								<!-- The state line above already says "Waiting on you": the heading stays for a screen reader only. -->
								<h3 class={status.kind === 'waiting' ? 'hk-sr' : 'gp-h'} id="gp-wait-h" tabindex="-1">
									Waiting on you <span class="gp-count ws-tabular">{waiting.approvals.length + waiting.asking.length}</span>
								</h3>
								{#if cards.length > 0}
									<ul class="gp-cards">
										{#each cards as { apr, from } (apr.id)}
											{@const worker = from && from.id !== goal.lead_thread_id ? from : undefined}
											<li class="gp-card" data-goal-card>
												{#if worker && apr.kind === 'questionnaire'}
													<!-- The question card names its agent; this names the worker. -->
													<button type="button" class="gp-from ws-interactive" onclick={() => onOpenThread(worker.id)}>
														From: {worker.title}
													</button>
												{/if}
												<ApprovalCard
													approval={apr}
													showShortcuts={false}
													source={worker ? { title: worker.title, onopen: () => onOpenThread(worker.id) } : undefined}
												/>
											</li>
										{/each}
									</ul>
								{/if}
								{#if waiting.asking.length > 0}
									<ul class="gp-asks">
										{#each waiting.asking as t (t.id)}
											{@render threadRow(t, 'wait')}
										{/each}
									</ul>
								{/if}
							</section>
						{/if}

						{#if waiting.failed.length > 0}
							<!-- A failed turn is not a question: it has its own heading, in the state's own words. -->
							<section class="gp-sec" aria-labelledby="gp-failed-h" data-testid="goal-failed">
								<h3 class="gp-h" id="gp-failed-h">Stopped on an error <span class="gp-count ws-tabular">{waiting.failed.length}</span></h3>
								<ul class="gp-asks">
									{#each waiting.failed as t (t.id)}
										{@render threadRow(t, 'fail')}
									{/each}
								</ul>
							</section>
						{/if}
					</div>
				{/if}

				{#if tested || leftOut}
					<!-- The lead's own account, once it says the goal is finished. -->
					<div class="gp-result" data-testid="goal-result">
						{#if tested}
							<section class="gp-sec" aria-labelledby="gp-tested-h">
								<h3 class="gp-h" id="gp-tested-h">Tested</h3>
								<p class="gp-said"><GoalText text={tested} {onOutsideLink} /></p>
							</section>
						{/if}
						{#if leftOut}
							<section class="gp-sec" aria-labelledby="gp-left-h">
								<h3 class="gp-h" id="gp-left-h">Left out</h3>
								<p class="gp-said"><GoalText text={leftOut} {onOutsideLink} /></p>
							</section>
						{/if}
					</div>
				{/if}

				{#if views.length > 0}
					<section class="gp-sec gp-steps" aria-labelledby="gp-steps-h">
						<h3 class="gp-h" id="gp-steps-h">
							Steps
							<!-- A closed goal's state already carries the count. -->
							{#if status.kind !== 'closed'}
								<span class="gp-count ws-tabular" aria-label={progress.spoken}>{progress.label}</span>
							{/if}
							{#if newlyDone > 0}
								<span class="gp-fresh" data-testid="goal-newly-done">{newlyDone} done since you looked</span>
							{/if}
						</h3>
						<GoalSteps {views} goalKind={status.kind} {nowMs} {seenAt} brief={hasWait} lead={leadName(lead)} {onOpenThread} {onOpenProof} {onOutsideLink} />
					</section>
				{/if}

				{#if hasSide}
					<section class="gp-sec gp-decided" aria-labelledby="gp-decided-h" data-testid="goal-decided">
						<h3 class="gp-h" id="gp-decided-h">Decided <span class="gp-count ws-tabular">{goal.decisions.length}</span></h3>
						{#snippet decisionRow(d: (typeof decided.shown)[number] & { by?: string })}
							{#if d.by === 'you'}
								<!-- The person's own answer: the question a thread asked, then what they said. -->
								<li class="gp-dec" data-by="you">
									<p class="gp-dec-why"><GoalText text={d.why || 'A thread asked you'} {onOutsideLink} /></p>
									<time class="gp-age ws-tabular" datetime={d.at} title={fullTime(d.at)}>{shortAge(d.at, nowMs)}</time>
									<p class="gp-dec-what gp-dec-answer"><span class="gp-you">You answered:</span> <GoalText text={d.what} {onOutsideLink} /></p>
								</li>
							{:else}
								<li class="gp-dec">
									<p class="gp-dec-what"><GoalText text={d.what} {onOutsideLink} /></p>
									<time class="gp-age ws-tabular" datetime={d.at} title={fullTime(d.at)}>{shortAge(d.at, nowMs)}</time>
									{#if d.why}<p class="gp-dec-why"><GoalText text={d.why} {onOutsideLink} /></p>{/if}
								</li>
							{/if}
						{/snippet}
						{#if freshDecisions.length > 0}
							<h4 class="gp-new" data-testid="goal-new">New since you looked</h4>
							<ol class="gp-decs">
								{#each freshDecisions as d (d.id)}
									{@render decisionRow(d)}
								{/each}
							</ol>
							{#if olderDecisions.length > 0}<hr class="gp-rule" />{/if}
						{/if}
						{#if olderDecisions.length > 0}
							<ol class="gp-decs">
								{#each olderDecisions as d (d.id)}
									{@render decisionRow(d)}
								{/each}
							</ol>
						{/if}
						{#if decided.more > 0}
							<button type="button" class="gp-more ws-interactive" onclick={() => (decisionPages += 1)}>
								Show {Math.min(50, decided.more)} more
							</button>
						{/if}
					</section>
				{/if}
			</div>
		</div>

		{#if exchange}
			<div class="gp-last" data-testid="goal-exchange">
				<div class="gp-frame gp-last-frame">{@render exchange()}</div>
			</div>
		{/if}
	{/if}
</section>

<style>
	.gp {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		container-type: inline-size;
		container-name: goal;
	}
	/* The log's timeline takes the height; the top keeps its own. */
	.gp[data-view='log'] {
		flex: none;
	}
	.gp-scroll {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
	}
	/* One frame for the top, the columns and the last exchange: the log's and the composer's own. */
	.gp-frame {
		box-sizing: border-box;
		width: 100%;
		max-width: var(--ws-prose-max, 720px);
		margin: 0 auto;
		padding-left: 24px;
		padding-right: 24px;
	}
	.gp-sec {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		min-width: 0;
		padding: 16px 0;
	}
	.gp-grid > * + *,
	.gp-wait > .gp-sec + .gp-sec {
		border-top: 1px solid var(--ws-hairline);
	}
	.gp-h {
		display: flex;
		align-items: baseline;
		gap: 8px;
		margin: 0 0 8px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		line-height: 18px;
		color: var(--ws-ink-2);
	}
	.gp-count {
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	/* As "New since you looked" reads over the decisions. */
	.gp-fresh {
		font-weight: 500;
		color: var(--ws-ink);
	}

	/* ---- The state, always in view */
	.gp-top {
		flex: none;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gp-top-frame {
		padding-top: 10px;
		padding-bottom: 10px;
	}
	.gp-state-row {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		justify-content: space-between;
		gap: 6px 12px;
		min-height: var(--ws-btn-sm-h, 28px);
	}
	.gp-state {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		line-height: 22px;
		border-radius: 4px;
	}
	.gp-state:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gp-state-actions {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}
	.gp-open-wide {
		display: contents;
	}
	.gp-open-row {
		display: none;
	}
	.gp-open-text {
		max-width: 180px;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.gp-held {
		margin: 4px 0 0;
		color: var(--ws-ink-2);
		line-height: 20px;
	}
	.gp-inline {
		margin: 0 0 0 2px;
		padding: 0 2px;
		border: 0;
		border-radius: 3px;
		background: none;
		color: var(--ws-ink);
		font: inherit;
		font-weight: 500;
		text-decoration: underline;
		text-decoration-color: var(--ws-border-hover);
		text-underline-offset: 3px;
		cursor: pointer;
	}
	.gp-keep {
		max-width: 620px;
		margin-top: 10px;
		padding-top: 10px;
		border-top: 1px solid var(--ws-hairline);
	}
	/* The lead's sentence and the goal's own words: one quiet line each, said whose it is. */
	.gp-line {
		display: block;
		width: 100%;
		min-width: 0;
		margin: 4px 0 0;
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		font-size: var(--ws-text-md);
		line-height: 20px;
		color: var(--ws-ink-2);
		text-align: left;
		overflow-wrap: anywhere;
	}
	.gp-line.is-folded {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		border-radius: 3px;
	}
	.gp-line.is-clamped {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: var(--gp-clamp, 3);
		line-clamp: var(--gp-clamp, 3);
		overflow: hidden;
	}
	button.gp-line {
		cursor: pointer;
	}
	.gp-line-by {
		color: var(--ws-ink-3);
	}
	.gp-keep + .gp-words,
	.gp-keep + .gp-now {
		margin-top: 8px;
	}
	.gp-words {
		display: flex;
		align-items: flex-end;
		gap: 8px;
		min-width: 0;
	}
	.gp-words .gp-line {
		flex: 0 1 auto;
		width: auto;
	}
	/* Open, the words keep their lines, and a long goal scrolls in its own height. */
	.gp-words.is-open .gp-line {
		max-height: min(40vh, 320px);
		overflow-y: auto;
		white-space: pre-wrap;
	}
	.gp-show {
		flex: none;
		margin: 0;
		padding: 0 2px;
		border: 0;
		border-radius: 3px;
		background: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 20px;
		cursor: pointer;
	}

	/* ---- Waiting on you */
	.gp-cards {
		display: flex;
		flex-direction: column;
		gap: 8px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gp-card {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		gap: 4px;
		min-width: 0;
	}
	.gp-from {
		align-self: flex-start;
		max-width: 100%;
		margin: 0 0 0 -4px;
		padding: 1px 4px;
		border: 0;
		border-radius: 4px;
		background: none;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		text-align: left;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		cursor: pointer;
	}
	.gp-asks {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gp-cards + .gp-asks {
		margin-top: 8px;
	}
	.gp-ask {
		display: grid;
		grid-template-columns: 14px minmax(0, 1fr) auto;
		column-gap: 10px;
		align-items: start;
		padding: 6px 0;
		line-height: 20px;
	}
	.gp-ask-mark {
		display: inline-flex;
		align-items: center;
		height: 20px;
	}
	.gp-ask-main {
		min-width: 0;
	}
	.gp-ask-title {
		margin: 0;
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gp-ask-sub {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		overflow-wrap: anywhere;
		color: var(--ws-ink-2);
	}
	.gp-ask-sub[data-tone='wait'] {
		color: var(--ws-status-approval);
	}
	.gp-ask-sub[data-tone='fail'] {
		color: var(--ws-status-failed);
	}

	.gp-more {
		align-self: flex-start;
		height: 24px;
		margin: 2px 0 0 -6px;
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.gp-btn.gp-btn-main {
		border-color: transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.gp-age {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	/* ---- Finished: what was tested, what was left out */
	.gp-result > .gp-sec + .gp-sec {
		padding-top: 0;
	}
	.gp-said {
		margin: 0;
		line-height: 20px;
		overflow-wrap: anywhere;
	}

	/* ---- Decided */
	.gp-decs {
		display: flex;
		flex-direction: column;
		gap: 12px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gp-dec {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		column-gap: 12px;
		align-items: baseline;
		line-height: 20px;
	}
	.gp-dec-what {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.gp-dec-why {
		grid-column: 1 / -1;
		margin: 0;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.gp-dec[data-by='you'] .gp-dec-why {
		grid-column: 1;
	}
	.gp-dec-answer {
		grid-column: 1 / -1;
	}
	.gp-you {
		color: var(--ws-ink-2);
	}
	.gp-new {
		margin: 0 0 8px;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 18px;
		color: var(--ws-ink);
	}
	.gp-rule {
		height: 0;
		margin: 14px 0;
		border: 0;
		border-top: 1px solid var(--ws-border-strong);
	}
	.gp-decs + .gp-more {
		margin-top: 10px;
	}

	/* ---- Buttons */
	.gp-btn {
		flex: none;
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink);
		text-decoration: none;
	}
	.gp-btn[aria-disabled='true'] {
		color: var(--ws-ink-3);
		cursor: default;
	}
	.gp-btn:focus-visible,
	.gp-more:focus-visible,
	.gp-show:focus-visible,
	.gp-inline:focus-visible,
	.gp-from:focus-visible,
	button.gp-line:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	/* ---- What the person last said to the lead, and its answer */
	.gp-last {
		flex: none;
		max-height: 34%;
		overflow-y: auto;
		overscroll-behavior: contain;
		border-top: 1px solid var(--ws-hairline);
	}
	/* The composer's dock fades the 28px above it: the last line stays clear of that. */
	.gp-last-frame {
		padding-top: 12px;
		padding-bottom: 12px;
	}
	.gp-grid {
		padding-bottom: 12px;
	}

	@media (hover: hover) and (pointer: fine) {
		.gp-btn-main:hover:not([aria-disabled='true']) {
			opacity: 0.9;
		}
		.gp-btn:hover:not([aria-disabled='true']):not(.gp-btn-main) {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
		}
		.gp-inline:hover {
			text-decoration-color: currentColor;
		}
		.gp-from:hover {
			color: var(--ws-ink);
			text-decoration: underline;
			text-underline-offset: 3px;
		}
		.gp-more:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gp-show:hover {
			color: var(--ws-ink);
		}
	}

	/* Room for the lead's second line where the page can be narrowed by a right pane. */
	@container goal (min-width: 480px) {
		.gp-now {
			min-height: 44px;
		}
	}

	@container goal (max-width: 479.98px) {
		.gp-open-wide {
			display: none;
		}
		.gp-open-row {
			display: flex;
			flex-wrap: wrap;
			gap: 8px;
			margin-top: 8px;
		}
	}

	/* With width: what waits across the frame, then the steps, and what was decided beside them. */
	@container goal (min-width: 880px) {
		.gp-grid.has-side {
			display: grid;
			grid-template-columns: minmax(0, 1fr) minmax(0, 340px);
			grid-auto-rows: min-content;
			column-gap: 40px;
			align-content: start;
		}
		.gp-grid.has-side > .gp-wait,
		.gp-grid.has-side > .gp-result {
			grid-column: 1 / -1;
		}
		/* The same two columns as the steps and what was decided, right under them. */
		.gp-result {
			display: grid;
			grid-template-columns: minmax(0, 1fr) minmax(0, 340px);
			column-gap: 40px;
		}
		.gp-result > .gp-sec + .gp-sec {
			padding-top: 16px;
		}
		.gp-grid.has-side > .gp-decided {
			border-top: 0;
		}
		.gp-grid.has-side > :is(.gp-wait, .gp-result) + .gp-steps + .gp-decided {
			border-top: 1px solid var(--ws-hairline);
		}
		.gp-grid:not(.has-side) > .gp-steps {
			max-width: 560px;
		}
	}

	@media (max-width: 767.98px) {
		.gp-more {
			height: 40px;
		}
		/* A finger needs the room the pointer does not. */
		.gp-from {
			margin: -10px 0 -8px -4px;
			padding: 10px 4px;
		}
		.gp-show,
		.gp-inline {
			position: relative;
		}
		.gp-show::after,
		.gp-inline::after {
			content: '';
			position: absolute;
			inset: -10px -8px;
		}
		.gp-frame {
			padding-left: 16px;
			padding-right: 16px;
		}
	}
</style>
