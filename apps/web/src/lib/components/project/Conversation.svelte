<!--
  The conversation with the machine's agents (DECISIONS I-1604, amending
  I-1144, I-1220): what the owner sent (`GET /projects/:id/says`) and what
  the agents said back (their turn-ended, notify, question, permission
  and error events), oldest first, with the field to write the next
  message under it. Each text shows two lines and "Show all" opens a
  longer one (ENG-280). A message goes into the agent's own terminal as
  `repose say` sends it, so the session the owner attaches to has it;
  the line under it says what became of it. A reply is the agent's last
  message as its own hook reported it, which is the first 200 characters
  of it; the terminal has the rest.

  The field goes to one agent: the only one, else the one the owner
  picked, else the one that spoke last. The phone gets the same page,
  and a notification's link lands here.
-->
<script lang="ts">
	import { onMount, tick, untrack, type Snippet } from 'svelte';
	import { listEventsPage, listQuestions, listSays, sayToAgent } from '$lib/api/client';
	import { PollFailure, type PollGroup } from '$lib/api/toast';
	import { errorText } from '$lib/api/errors';
	import { pollWhileVisible } from '$lib/poll';
	import { agentStateLabel, clockTime, dateTime } from '$lib/format';
	import { clock } from '$lib/clock.svelte';
	import { restTier } from '$lib/frozen';
	import { outcomeLine, questionAt } from './questionOutcome';
	import { agentLabel, relabel } from './agentLabel';
	import { agentTone } from '$lib/components/projects/agentTone';
	import ThreadText from './ThreadText.svelte';
	import { failedProblem, sayRefusal, shortProblem, TEXT_CAP, type SayProblem } from '$lib/say';
	import { agentName, historyNames, withFallback, type KnownAgent } from '$lib/agentNames';
	import { SvelteMap } from 'svelte/reactivity';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	import {
		THREAD_READ,
		THREAD_SHOWN,
		THREAD_MORE,
		agentVerb,
		mergeThread,
		keepNotices,
		pickWindow,
		readAgentEvents,
		sayable,
		sayKey,
		sayLine,
		withoutUnreachable,
		type ThreadItem
	} from '$lib/thread';
	import {
		noTerminal,
		type AgentSignal,
		type Project,
		type ProjectEvent,
		type Question,
		type Say
	} from '$lib/api/types';

	let {
		project,
		initial,
		questions = [],
		pollFailures,
		attachWindow = $bindable(),
		sides,
		shown = true,
		holds = $bindable(false)
	}: {
		project: Project;
		/** The questions still waiting on this project (the Overview's Waiting on you). */
		questions?: Question[];
		/** The Overview's first load reads both halves, so the section paints with the rest. */
		initial: { says: Say[]; events: ProjectEvent[] };
		pollFailures?: PollGroup;
		/**
		 * The window of the agent the box writes to, when it has one: the
		 * Connect card's attach opens on it (`-w`, rv-web P2-3), which is
		 * where a dialog that refused a message is answered.
		 */
		attachWindow?: string;
		/** The Threads and Messages control, in place of the heading (I-2615). */
		sides?: Snippet;
		/**
		 * False while the page's lead shows Threads: nothing is drawn, the
		 * draft and the polls stay, and the extra read for notices waits.
		 */
		shown?: boolean;
		/** Whether there is a conversation to draw: the page asks before it offers the control. */
		holds?: boolean;
	} = $props();

	// svelte-ignore state_referenced_locally
	const failure = new PollFailure('Could not load messages.', pollFailures);

	// svelte-ignore state_referenced_locally
	let says = $state<Say[]>(initial.says);
	// svelte-ignore state_referenced_locally
	let events = $state<ProjectEvent[]>(initial.events);
	/** A message whose POST is still out, drawn as `sending`. */
	let pending = $state<{ id: string; text: string; window: string; at: string } | undefined>();
	let shownCount = $state(THREAD_SHOWN);

	let thread = $derived.by((): ThreadItem[] => {
		// Turn output from an agent the field cannot reach (a Workspace
		// thread) stays out; what an agent chose to send stays (I-2615).
		const items = withoutUnreachable(
			mergeThread(says, events),
			project.state === 'running' ? project.signals?.agents : []
		);
		if (pending) {
			items.push({
				from: 'you',
				id: pending.id,
				at: pending.at,
				text: pending.text,
				window: pending.window,
				state: 'sending'
			});
		}
		return items;
	});
	let drawn = $derived(thread.slice(-shownCount));

	let running = $derived(project.state === 'running');
	let tier = $derived(restTier(project));
	let agents = $derived<AgentSignal[]>(running ? (project.signals?.agents ?? []) : []);

	const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
	const MONTHS = [
		'Jan',
		'Feb',
		'Mar',
		'Apr',
		'May',
		'Jun',
		'Jul',
		'Aug',
		'Sep',
		'Oct',
		'Nov',
		'Dec'
	];

	/** Human relative timestamp ("17:25", "Yesterday 17:25", "Thu 22:09", "Nov 26"). */
	function humanStamp(iso: string, nowMs: number): string {
		const d = new Date(iso);
		const now = new Date(nowMs);
		const dayMs = (x: Date) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
		const diff = Math.round((dayMs(now) - dayMs(d)) / 86_400_000);
		if (diff === 0) return clockTime(iso);
		if (diff === 1) return `Yesterday ${clockTime(iso)}`;
		if (diff > 1 && diff < 7) return `${DAYS[d.getDay()]} ${clockTime(iso)}`;
		if (d.getFullYear() === now.getFullYear()) return `${MONTHS[d.getMonth()]} ${d.getDate()}`;
		return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${d.getFullYear()}`;
	}
	// A message is typed into a terminal, or posted to the inbox of a
	// Claude Code outside one (I-1766); any other agent outside a terminal
	// (a Workspace thread, I-1676) takes messages where it runs.
	let typable = $derived(agents.filter(sayable));
	let chosen = $state<string | undefined>(undefined);
	let target = $derived(pickWindow(typable, thread, chosen));
	let targetAgent = $derived(typable.find((a) => sayKey(a) === target));
	/**
	 * The target as the thread and the field name it: its window, or an
	 * agent with no terminal by its agent's name, with when it started
	 * when another has that name too (I-1784, rv-web P2-1).
	 */

	// The agents with no terminal this page has seen run, by agent_id, so
	// an ended session's turns keep its own name (rv-web pass 2 P3-1).
	// Kept in this browser only, a convenience: a page that never saw the
	// session names it "claude (ended)" where a running one is "claude".
	// svelte-ignore state_referenced_locally
	const knownKey = `repose.agents.${project.id}`;
	const known = new SvelteMap<string, KnownAgent>(readKnown());
	function readKnown(): [string, KnownAgent][] {
		try {
			const v = JSON.parse(localStorage.getItem(knownKey) ?? '[]');
			return Array.isArray(v) ? v : [];
		} catch {
			return [];
		}
	}
	$effect(() => {
		let changed = false;
		for (const a of agents) {
			if (!noTerminal(a) || !a.agent_id) continue;
			if (untrack(() => known.get(a.agent_id!)?.started_at) === a.started_at) continue;
			known.set(a.agent_id, { agent: a.agent, started_at: a.started_at });
			changed = true;
		}
		if (!changed) return;
		untrack(() => {
			for (const id of [...known.keys()].slice(0, Math.max(0, known.size - 50))) known.delete(id);
			try {
				localStorage.setItem(knownKey, JSON.stringify([...known]));
			} catch {
				// A browser that keeps nothing names ended sessions by their agent.
			}
		});
	});
	/** The agents to name against, and each agent with no terminal's name by agent_id. */
	let named = $derived.by(() => {
		const ids: string[] = [];
		const extra: [string, KnownAgent][] = [];
		for (const it of thread) {
			if (!it.agentId) continue;
			ids.push(it.agentId);
			extra.push([it.agentId, { agent: it.from === 'agent' ? it.who : it.window }]);
		}
		return historyNames(agents, withFallback(known, extra), ids);
	});
	let names = $derived(named.names);
	let targetName = $derived(targetAgent ? agentName(targetAgent, named.list) : target);

	/**
	 * The agents with more than one session (window) in view: only those
	 * name the session after the agent ("Claude shell"); an agent with one
	 * session is its name alone (council r1: the thread named tmux windows).
	 */
	let multi = $derived(sessions(true));
	/** The same, counting only the agents running now: what the field names. */
	let multiNow = $derived(sessions(false));
	function sessions(withThread: boolean): Set<string> {
		// A plain map, built and read inside one derivation.
		// eslint-disable-next-line svelte/prefer-svelte-reactivity
		const seen = new Map<string, Set<string>>();
		const add = (agent: string, win: string) => {
			if (!win || win === agent) return;
			let s = seen.get(agent);
			// eslint-disable-next-line svelte/prefer-svelte-reactivity
			if (!s) seen.set(agent, (s = new Set()));
			s.add(win);
		};
		for (const a of agents) add(a.agent, a.window ?? '');
		if (withThread) for (const it of thread) if (it.from === 'agent') add(it.who, it.window);
		return new Set([...seen].filter(([, s]) => s.size > 1).map(([a]) => a));
	}
	/** An agent's name and, when it runs more than one, the session's. */
	function speaker(
		agent: string,
		win: string | undefined,
		pool: Set<string> = multi
	): { name: string; session?: string } {
		return {
			name: agentLabel(agent),
			session: win && win !== agent && pool.has(agent) ? win : undefined
		};
	}
	/** What the field and Send name: "Claude", or "Claude shell" when it runs two. */
	let targetWord = $derived.by(() => {
		if (!targetAgent) return targetName ?? '';
		if (noTerminal(targetAgent)) return relabel(toLabel(targetAgent), targetAgent.agent);
		const s = speaker(targetAgent.agent, targetAgent.window, multiNow);
		return s.session ? `${s.name} ${s.session}` : s.name;
	});

	/**
	 * Questions this project's agents asked, with what became of them,
	 * read once from the Questions list when the thread holds one: an
	 * answered question says its answer where it sat, and only one still
	 * waiting carries amber (council r1).
	 */
	let asked = $state<Question[]>([]);
	let askedRead = false;
	$effect(() => {
		if (askedRead || !thread.some((it) => it.from === 'agent' && it.kind === 'agent_question'))
			return;
		askedRead = true;
		listQuestions('all', { passive: true })
			.then((qs) => (asked = qs.filter((q) => q.project_id === project.id)))
			.catch(() => {});
	});
	/** The question an asking item is, by its window and the minute it was asked. */
	function questionFor(it: Extract<ThreadItem, { from: 'agent' }>): Question | undefined {
		return questionAt(questions, it.window, it.at) ?? questionAt(asked, it.window, it.at);
	}

	$effect(() => {
		attachWindow = targetAgent && !noTerminal(targetAgent) ? targetAgent.window : undefined;
	});

	/**
	 * How the box names an agent: its window, "claude · no terminal", or
	 * "claude (started 10:40)", which says it already and fits a phone's
	 * To (rv-web pass 2 P3-3).
	 */
	function toLabel(a: AgentSignal): string {
		const name = agentName(a, named.list);
		return noTerminal(a) && name === a.agent ? `${name} · no terminal` : name;
	}

	/** The agent as the To control names it: "Claude · working", "Claude · frozen". */
	function pickLabel(a: AgentSignal): string {
		let who: string;
		if (noTerminal(a)) who = relabel(toLabel(a), a.agent);
		else {
			const sp = speaker(a.agent, a.window, multiNow);
			who = sp.session ? `${sp.name} ${sp.session}` : sp.name;
		}
		const state = tier ?? agentStateLabel(a.state);
		return state ? `${who} · ${state}` : who;
	}

	function dotClass(state: string): string {
		if (tier === 'frozen') return 'to-dot--ice';
		if (tier === 'paused') return 'hk-dot--idle';
		return `hk-dot--${agentTone(state)}`;
	}

	let composerPlaceholder = $derived(
		tier === 'frozen'
			? `Message ${targetWord} to thaw ${project.slug}`
			: tier === 'paused'
				? `Message ${targetWord} to resume ${project.slug}`
				: `Message ${targetWord}`
	);

	let draft = $state('');
	let sending = $state(false);
	let error = $state<SayProblem | undefined>(undefined);
	/** The agent the refusal under the box was about. */
	let errorFor = $state<string | undefined>(undefined);
	// A refusal is about the agent it came from: picking another clears
	// it, and the text stays in the field, in view, for the user to send
	// or not (rv-web pass 2 P3-4).
	$effect(() => {
		if (error && target !== errorFor) error = undefined;
	});
	let field = $state<HTMLTextAreaElement | undefined>();

	let reading = false;
	async function read() {
		if (reading) return;
		reading = true;
		// The notices' own read runs while Messages is on screen or has
		// nothing yet; off screen, the notices already read stay.
		const full = shown || !holds;
		try {
			const [s, e] = await Promise.all([
				listSays(project.id, THREAD_READ),
				readAgentEvents(
					(kinds) =>
						listEventsPage(project.id, { limit: THREAD_READ, kinds: [...kinds] }).then(
							(r) => r.events
						),
					full
				)
			]);
			says = s;
			events = full ? e : keepNotices(e, events);
			failure.ok();
		} catch (err) {
			failure.fail(err);
		} finally {
			reading = false;
		}
	}

	/** Refreshes the thread immediately (e.g. after a question is answered above). */
	export function refresh(): Promise<void> {
		return read();
	}

	// After a send or an answer the reply is what the owner waits for, so the
	// thread is read every 3 seconds for a minute rather than on the 10-second
	// poll.
	let quick: ReturnType<typeof setInterval> | undefined;
	function readQuickly() {
		clearInterval(quick);
		const until = Date.now() + 60_000;
		quick = setInterval(() => {
			if (Date.now() > until) clearInterval(quick);
			else if (document.visibilityState === 'visible') void read();
		}, 3_000);
	}

	/** Polls for an agent reply every 3s for a minute after a question is answered. */
	export function watchReply(): void {
		void read();
		readQuickly();
	}

	onMount(() => {
		// A link that names the agent (the Questions page's "Answer in
		// Messages", review F4) opens the box on it: `?to=` is its key,
		// as sayKey makes it; one that no longer runs is ignored.
		const to = new URLSearchParams(location.search).get('to');
		if (to) chosen = to;
		// The first load already has them; the poll's first tick waits its turn.
		let first = true;
		const stopClock = clock.use();
		const stop = pollWhileVisible(() => {
			if (first) {
				first = false;
				return;
			}
			return read();
		});
		return () => {
			stopClock();
			stop();
			clearInterval(quick);
		};
	});

	async function send() {
		const text = draft.trim();
		if (!text || sending || !target) return;
		sending = true;
		error = undefined;
		pending = {
			id: `pending-${Date.now()}`,
			text,
			window: targetName ?? target,
			at: new Date().toISOString()
		};
		draft = '';
		void grow();
		try {
			const answer = await sayToAgent(project.id, text, target);
			says = [answer, ...says.filter((s) => s.id !== answer.id)];
			if (answer.replaced) {
				says = says.map((s) =>
					s.id !== answer.id && s.window === answer.window && s.state === 'waiting'
						? { ...s, state: 'replaced' }
						: s
				);
			}
			readQuickly();
		} catch (err) {
			// The text comes back to the field, so nothing typed is lost.
			draft = text;
			void grow();
			errorFor = target;
			error = sayRefusal(err) ?? { text: errorText(err, 'Could not send the message.') };
			// The refused message is stored failed; the thread lists it now.
			void read();
		} finally {
			pending = undefined;
			sending = false;
		}
	}

	function onkeydown(e: KeyboardEvent) {
		if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
			e.preventDefault();
			void send();
		}
	}

	/** One line, growing to eight. */
	async function grow() {
		await tick();
		if (!field) return;
		field.style.height = 'auto';
		const style = getComputedStyle(field);
		const line = parseFloat(style.lineHeight) || 20;
		const pad = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
		const max = line * 8 + pad;
		field.style.height = `${Math.min(field.scrollHeight, max)}px`;
		field.style.overflowY = field.scrollHeight > max ? 'auto' : 'hidden';
	}

	/** The field takes a message: the machine runs an agent it can reach. */
	let canSend = $derived(running && typable.length > 0);
	$effect(() => {
		holds = thread.length > 0 || canSend;
	});
	// Back on screen: the notices are read again, and a draft gets its height.
	// svelte-ignore state_referenced_locally
	let wasShown = shown;
	$effect(() => {
		if (shown === wasShown) return;
		wasShown = shown;
		if (!shown) return;
		void read();
		void grow();
	});

	/**
	 * The line a stopped machine shows where the field would be, only when
	 * its last agent spoke from a terminal or took a message in one: the
	 * field reaches that agent again after a start. A Workspace thread it
	 * cannot reach either way, so a machine that only ran those says
	 * nothing (I-2615).
	 */
	let startLine = $derived.by(() => {
		if (running) return undefined;
		const last = thread.findLast((it) => it.from === 'agent');
		if (last?.from === 'agent') {
			// An agentId names an agent with no terminal (I-1784).
			return last.agentId ? undefined : `Start ${project.slug} to message ${agentLabel(last.who)}.`;
		}
		return thread.some((it) => it.from === 'you' && !it.agentId)
			? `Start ${project.slug} to message its agents.`
			: undefined;
	});

	/** The agent named on an item, and its session when it runs more than one. */
	function whoLabel(it: Extract<ThreadItem, { from: 'agent' }>): {
		name: string;
		session?: string;
	} {
		// An agent with no terminal is its agent's name alone (I-2615): when
		// it started tells a reader nothing about a Workspace thread.
		if (it.agentId) return { name: agentLabel(it.who) };
		return speaker(it.who, it.window);
	}

	/** Where a message of the owner's went, as the thread names it. */
	function toName(it: Extract<ThreadItem, { from: 'you' }>): string {
		const named = it.agentId ? names.get(it.agentId) : undefined;
		if (named) return named;
		const a = agents.find((x) => x.window === it.window);
		if (!a) return it.window;
		const s = speaker(a.agent, a.window);
		return s.session ? `${s.name} ${s.session}` : s.name;
	}

	/**
	 * The newest message, when it failed and the box shows its refusal: its
	 * why is said once, under the box, where the text went back.
	 */
	let lastYou = $derived(thread.findLast((it) => it.from === 'you'));
	let refusedId = $derived(
		error && lastYou?.from === 'you' && lastYou.state === 'failed' ? lastYou.id : undefined
	);

	/**
	 * Why a failed message failed: in full, with the command, for the
	 * latest message only; an older one says what was in the way, once
	 * (rv-web pass 2 P3-5).
	 */
	function whyFailed(it: Extract<ThreadItem, { from: 'you' }>): SayProblem | undefined {
		if (it.state !== 'failed' || it.id === refusedId) return undefined;
		const p = failedProblem(it);
		return p && it.id !== lastYou?.id ? shortProblem(p) : p;
	}
</script>

<!-- Nothing to read and nobody to write to: a machine that never ran an
     agent the field reaches has no conversation to draw. -->
{#if shown && (thread.length > 0 || canSend)}
	<section
		class="hk-section convo"
		aria-labelledby="convo-title"
		id="messages"
		data-testid="conversation"
	>
		<div class="hk-section-head">
			{#if sides}
				{@render sides()}
				<h2 id="convo-title" class="hk-sr">Messages</h2>
			{:else}
				<h2 id="convo-title" class="hk-h2-app">Messages</h2>
			{/if}
			{#if thread.length > drawn.length}
				<button
					type="button"
					class="hk-btn-ghost hk-btn-sm earlier"
					onclick={() => (shownCount += THREAD_MORE)}
					>Show {thread.length - drawn.length} earlier</button
				>
			{/if}
		</div>

		{#if thread.length > 0}
			<ol class="thread" aria-label="Messages">
				{#each drawn as it (it.id)}
					{@const q =
						it.from === 'agent' && it.kind === 'agent_question' ? questionFor(it) : undefined}
					{@const waiting = q?.state === 'pending'}
					<li class="item item--{it.from}" class:item--asks={waiting} data-from={it.from}>
						<div class="meta">
							{#if it.from === 'you'}
								<span class="who">You</span>
							{:else}
								{@const w = whoLabel(it)}
								<span class="who">{w.name}</span>
								{#if w.session}<span class="session">{w.session}</span>{/if}
							{/if}
							{#if it.from === 'agent' && agentVerb(it.kind)}
								<!-- A question still waiting is amber; one that was answered
								     reads as asked, in grey (council r1). -->
								<span
									class="verb"
									data-kind={it.kind}
									data-open={it.kind === 'agent_question'
										? waiting
											? 'true'
											: 'false'
										: undefined}
									>{it.kind === 'agent_question' && !waiting ? 'asked' : agentVerb(it.kind)}</span
								>
							{/if}
							<time datetime={it.at} title={dateTime(it.at)}>{humanStamp(it.at, clock.now)}</time>
						</div>
						<ThreadText id={it.id} text={it.text} you={it.from === 'you'} />
						{#if it.from === 'you'}
							{@const why = whyFailed(it)}
							<p class="state" data-state={it.state}>
								{sayLine({ state: it.state, window: toName(it) })}{#if why}: {why.text}{/if}
							</p>
							{#if why?.command}
								<div class="fix">
									<CodeCopy command={why.command} what="the repose attach command" />
								</div>
							{/if}
						{:else if waiting}
							<!-- Its Allow and Deny are in Waiting on you, above. -->
							<a class="state state--link hk-link" href="#questions">Answer in Waiting on you</a>
						{:else if q && q.state !== 'pending'}
							<p class="state" data-testid="question-outcome">
								{outcomeLine(q)}{#if q.answered_at}<span aria-hidden="true">&nbsp;·&nbsp;</span
									><time datetime={q.answered_at} title={dateTime(q.answered_at)}
										>{humanStamp(q.answered_at, clock.now)}</time
									>{/if}
							</p>
						{/if}
					</li>
				{/each}
			</ol>
		{/if}

		{#if !tier && targetAgent && targetAgent.state === 'working' && thread.at(-1)?.from === 'you'}
			<p class="working" aria-live="polite">
				<span class="hk-dot hk-dot--{agentTone('working')}" aria-hidden="true"></span>{targetWord} is
				working
			</p>
		{/if}

		{#if startLine}
			<!-- A stopped machine whose agent ran in a terminal: one line says
			     what you do about it, where the field would be (council r1).
			     The header holds Start. -->
			<p class="off" data-testid="convo-off">{startLine}</p>
		{:else if canSend}
			<div class="dock">
				<form
					class="composer"
					onsubmit={(e) => {
						e.preventDefault();
						void send();
					}}
				>
					<label class="hk-sr" for="convo-field"
						>Message{targetName ? ` for ${targetName}` : ''}</label
					>
					<textarea
						id="convo-field"
						class="field"
						rows="1"
						maxlength={TEXT_CAP}
						placeholder={composerPlaceholder}
						aria-invalid={error ? 'true' : undefined}
						aria-describedby={error ? 'convo-error' : undefined}
						bind:this={field}
						bind:value={draft}
						oninput={() => void grow()}
						{onkeydown}
					></textarea>
					<div class="bar">
						<div class="to">
							{#if typable.length > 1}
								<label for="convo-to" class="hk-sr">To</label>
								<span class="to-pick">
									<span
										class="hk-dot {dotClass(targetAgent?.state ?? '')} to-dot"
										aria-hidden="true"
									></span>
									<select
										id="convo-to"
										class="hk-select to-select"
										bind:value={() => target, (v) => (chosen = v)}
									>
										{#each typable as a (sayKey(a))}
											<option value={sayKey(a)}>{pickLabel(a)}</option>
										{/each}
									</select>
								</span>
							{:else if targetAgent}
								<span class="to-one" data-testid="convo-to" data-key={sayKey(targetAgent)}>
									<span class="hk-dot {dotClass(targetAgent.state)}" aria-hidden="true"
									></span>{pickLabel(targetAgent)}
								</span>
							{/if}
						</div>
						<button
							type="submit"
							class={draft.trim() ? 'hk-btn hk-btn-sm' : 'hk-btn-secondary hk-btn-sm'}
							aria-disabled={sending || !draft.trim() ? 'true' : undefined}>Send</button
						>
					</div>
				</form>
			</div>
		{/if}
		{#if error}
			<p id="convo-error" class="hk-field-error" role="alert" data-testid="convo-error">
				{error.text}
			</p>
			{#if error.command}
				<div class="fix"><CodeCopy command={error.command} what="the repose attach command" /></div>
			{/if}
		{/if}
	</section>
{/if}

<style>
	.thread {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	/* A ghost's label ends on the column's edge, as a row's action does. */
	.earlier {
		margin-right: -0.625rem;
	}
	@media (forced-colors: active) {
		.earlier {
			margin-right: 0;
		}
	}
	.item {
		padding: 0.6875rem 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.item:first-child {
		border-top: 0;
		padding-top: 0;
	}
	.meta {
		display: flex;
		align-items: baseline;
		gap: 0.4375rem;
		font-size: 0.8125rem;
	}
	.who {
		font-weight: 500;
		color: var(--hk-text);
	}
	.session {
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.verb {
		color: var(--hk-text-3);
	}
	/* Amber only for what waits on you: a prompt, or a question still open. */
	.verb[data-kind='needs_input'],
	.verb[data-open='true'] {
		color: var(--hk-warn);
	}
	/* A question still waiting: the amber rule the kit gives what needs you. */
	.item--asks {
		padding-left: 0.875rem;
		box-shadow: inset 2px 0 0 var(--hk-warn);
	}
	.verb[data-kind='error'] {
		color: var(--hk-err);
	}
	time {
		margin-left: auto;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.state {
		display: block;
		max-width: 44rem;
		margin: 0.25rem 0 0;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.state[data-state='failed'] {
		color: var(--hk-err);
	}
	.state--link {
		display: inline-flex;
		align-items: center;
		width: fit-content;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.state--link {
			min-height: 2.75rem;
			margin-top: 0;
		}
	}
	/* A machine that takes no message: one quiet hairline row. */
	.off {
		margin: 0.75rem 0 0;
		padding: 0.75rem 0;
		border-top: 1px solid var(--hk-hairline);
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	/* On a surface its edge closes the row (system.md "Surfaces"). */
	:global(.hk-well) .off {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.fix {
		margin-top: 0.5rem;
	}
	.working {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0.25rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}

	/* ---- Composer ---- */
	.dock {
		position: sticky;
		bottom: 0;
		z-index: 4;
		margin-top: 0.5rem;
		padding: 0.5rem 0 0.25rem;
		/* The layer the conversation stands on: a surface's, or the page's. */
		background: var(--hk-ground, var(--hk-bg));
	}
	@media (max-width: 639.98px) {
		.dock {
			bottom: var(--dash-bottom-nav-h, 0px);
			margin-inline: -1rem;
			padding: 0.5rem 1rem 0.625rem;
			border-top: 1px solid var(--hk-hairline);
		}
	}
	.composer {
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
	}
	.composer:focus-within {
		border-color: var(--hk-accent);
		box-shadow: 0 0 0 1px var(--hk-accent);
	}
	.field {
		display: block;
		width: 100%;
		min-height: 2.375rem;
		padding: 0.625rem 0.75rem 0.1875rem;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.875rem;
		line-height: 1.375rem;
		resize: none;
		overflow-y: hidden;
	}
	.field:focus {
		outline: none;
		box-shadow: none;
	}
	.field::placeholder {
		color: var(--hk-text-3);
	}
	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.25rem 0.5rem 0.4375rem 0.75rem;
	}
	.bar:has(.to-pick) {
		padding-left: 0.25rem;
	}
	.bar > button {
		margin-left: auto;
	}
	.to {
		min-width: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.to-one {
		display: inline-flex;
		align-items: center;
		gap: 0.4375rem;
	}
	.to-dot--ice {
		background: transparent;
		box-shadow: inset 0 0 0 1.25px var(--hk-ice-ink);
	}
	.to-pick {
		position: relative;
		display: inline-flex;
		align-items: center;
		max-width: 100%;
	}
	.to-dot {
		position: absolute;
		left: 0.5rem;
		pointer-events: none;
	}
	.bar .to-select {
		width: auto;
		max-width: 100%;
		min-height: 1.75rem;
		height: 1.75rem;
		padding: 0 1.875rem 0 1.375rem;
		border: 1px solid transparent;
		border-radius: var(--hk-radius-6);
		background-color: transparent;
		background-position: right 0.375rem center;
		box-shadow: none;
		color: var(--hk-text-2);
		font-family: inherit;
		font-size: 0.8125rem;
		font-weight: 500;
	}
	.bar .to-select:hover {
		background-color: var(--hk-hover);
		color: var(--hk-text);
	}
	.bar .to-select:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 1px;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.field {
			font-size: 1rem;
		}
		.bar .to-select {
			min-height: 1.9375rem;
			height: 1.9375rem;
			font-size: 0.8125rem;
		}
	}
</style>
