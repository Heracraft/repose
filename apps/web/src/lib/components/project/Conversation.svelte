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
	import { onMount, tick, untrack } from 'svelte';
	import { listEventsPage, listSays, sayToAgent } from '$lib/api/client';
	import { PollFailure, type PollGroup } from '$lib/api/toast';
	import { errorText } from '$lib/api/errors';
	import { pollWhileVisible } from '$lib/poll';
	import { agentStateLabel, clockTime, dateTime } from '$lib/format';
	import { agentTone } from '$lib/components/projects/agentTone';
	import ThreadText from './ThreadText.svelte';
	import { failedProblem, sayRefusal, shortProblem, TEXT_CAP, type SayProblem } from '$lib/say';
	import { agentName, historyNames, withFallback, type KnownAgent } from '$lib/agentNames';
	import { SvelteMap } from 'svelte/reactivity';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	import {
		AGENT_KINDS,
		THREAD_READ,
		THREAD_SHOWN,
		THREAD_MORE,
		agentVerb,
		mergeThread,
		pickWindow,
		sayable,
		sayKey,
		sayLine,
		type ThreadItem
	} from '$lib/thread';
	import {
		noTerminal,
		type AgentSignal,
		type Project,
		type ProjectEvent,
		type Say
	} from '$lib/api/types';

	let {
		project,
		initial,
		pollFailures,
		attachWindow = $bindable()
	}: {
		project: Project;
		/** The Overview's first load reads both halves, so the section paints with the rest. */
		initial: { says: Say[]; events: ProjectEvent[] };
		pollFailures?: PollGroup;
		/**
		 * The window of the agent the box writes to, when it has one: the
		 * Connect card's attach opens on it (`-w`, rv-web P2-3), which is
		 * where a dialog that refused a message is answered.
		 */
		attachWindow?: string;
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
		const items = mergeThread(says, events);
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
	let agents = $derived<AgentSignal[]>(running ? (project.signals?.agents ?? []) : []);
	// A message is typed into a terminal, or posted to the inbox of a
	// Claude Code outside one (Claude Desktop's, I-1766); any other agent
	// outside a terminal (I-1676) is listed above and cannot take it.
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

	async function read() {
		try {
			const [s, e] = await Promise.all([
				listSays(project.id, THREAD_READ),
				listEventsPage(project.id, { limit: THREAD_READ, kinds: [...AGENT_KINDS] })
			]);
			says = s;
			events = e.events;
			failure.ok();
		} catch (err) {
			failure.fail(err);
		}
	}

	// After a send the reply is what the owner waits for, so the thread
	// is read every 3 seconds for a minute rather than on the 10-second
	// poll.
	let quick: ReturnType<typeof setInterval> | undefined;
	function readQuickly() {
		clearInterval(quick);
		const until = Date.now() + 60_000;
		quick = setInterval(() => {
			if (Date.now() > until) clearInterval(quick);
			else void read();
		}, 3_000);
	}

	onMount(() => {
		// A link that names the agent (the Questions page's "Answer in
		// Messages", review F4) opens the box on it: `?to=` is its key,
		// as sayKey makes it; one that no longer runs is ignored.
		const to = new URLSearchParams(location.search).get('to');
		if (to) chosen = to;
		// The first load already has them; the poll's first tick waits its turn.
		let first = true;
		const stop = pollWhileVisible(() => {
			if (first) {
				first = false;
				return;
			}
			return read();
		});
		return () => {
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

	/** Why the field is off, or undefined when it takes a message. */
	let off = $derived(
		!running
			? 'The machine is not running.'
			: agents.length === 0
				? 'No agent is running on this machine.'
				: typable.length === 0
					? `${[...new Set(agents.map((a) => a.agent))].join(' and ')} runs outside a terminal repose can type into.`
					: undefined
	);

	/** The agent named on an item, with its window when that differs. */
	function whoLabel(it: Extract<ThreadItem, { from: 'agent' }>): string {
		const named = it.agentId ? names.get(it.agentId) : undefined;
		if (named) return named;
		return it.window && it.window !== it.who ? `${it.who} · ${it.window}` : it.who;
	}

	/** Where a message of the owner's went, as the thread names it. */
	function toName(it: Extract<ThreadItem, { from: 'you' }>): string {
		return (it.agentId ? names.get(it.agentId) : undefined) ?? it.window;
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
     agent has no conversation to draw. -->
{#if thread.length > 0 || !off}
	<section
		class="hk-section convo"
		aria-labelledby="convo-title"
		id="messages"
		data-testid="conversation"
	>
		<div class="hk-section-head">
			<h2 id="convo-title" class="hk-h2-app">Messages</h2>
		</div>

		{#if thread.length > 0}
			{#if thread.length > drawn.length}
				<button
					type="button"
					class="hk-btn-ghost hk-btn-sm earlier"
					onclick={() => (shownCount += THREAD_MORE)}>Earlier messages</button
				>
			{/if}
			<ol class="thread" aria-label="Messages">
				{#each drawn as it (it.id)}
					<li class="item item--{it.from}" data-from={it.from}>
						<div class="meta">
							<span class="who">{it.from === 'you' ? 'You' : whoLabel(it)}</span>
							{#if it.from === 'agent' && agentVerb(it.kind)}
								<span class="verb" data-kind={it.kind}>{agentVerb(it.kind)}</span>
							{/if}
							<time datetime={it.at} title={dateTime(it.at)}>{clockTime(it.at)}</time>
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
						{:else if it.kind === 'agent_question'}
							<a class="state hk-link" href="#questions">Answer above</a>
						{/if}
					</li>
				{/each}
			</ol>
		{/if}

		{#if targetAgent && targetAgent.state === 'working' && thread.at(-1)?.from === 'you'}
			<p class="working" aria-live="polite">
				<span class="hk-dot hk-dot--{agentTone('working')}" aria-hidden="true"></span>{targetName} is
				working
			</p>
		{/if}

		<form
			class="composer"
			class:composer--off={!!off}
			onsubmit={(e) => {
				e.preventDefault();
				void send();
			}}
		>
			<label class="hk-sr" for="convo-field">Message{targetName ? ` for ${targetName}` : ''}</label>
			<textarea
				id="convo-field"
				class="field"
				rows="1"
				maxlength={TEXT_CAP}
				placeholder={off ?? `Message ${targetName}`}
				disabled={!!off}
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
						<select id="convo-to" class="to-select" bind:value={() => target, (v) => (chosen = v)}>
							{#each typable as a (sayKey(a))}
								<option value={sayKey(a)}
									>{toLabel(a)}{agentStateLabel(a.state)
										? ` · ${agentStateLabel(a.state)}`
										: ''}</option
								>
							{/each}
						</select>
					{:else if targetAgent}
						<span class="to-one" data-testid="convo-to" data-key={sayKey(targetAgent)}>
							<span class="hk-dot hk-dot--{agentTone(targetAgent.state)}" aria-hidden="true"
							></span>{toLabel(targetAgent)}{agentStateLabel(targetAgent.state)
								? ` · ${agentStateLabel(targetAgent.state)}`
								: ''}
						</span>
					{/if}
				</div>
				<!-- aria-disabled, not disabled: the button keeps its focus and
			     its name while the send runs (I-391, I-766). -->
				<button
					type="submit"
					class="hk-btn-secondary hk-btn-sm"
					disabled={!!off}
					aria-disabled={!off && (sending || !draft.trim()) ? 'true' : undefined}>Send</button
				>
			</div>
		</form>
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
	.earlier {
		margin: 0 0 0.5rem -0.625rem;
	}
	.item {
		padding: 0.75rem 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.item:first-child {
		border-top: 0;
		padding-top: 0;
	}
	.meta {
		display: flex;
		align-items: baseline;
		gap: 0.5rem;
		font-size: 0.8125rem;
	}
	.who {
		font-weight: 500;
		color: var(--hk-text);
	}
	.item--agent .who {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	.verb {
		color: var(--hk-text-3);
	}
	.verb[data-kind='needs_input'],
	.verb[data-kind='agent_question'] {
		color: var(--hk-busy);
	}
	.verb[data-kind='error'] {
		color: var(--hk-err);
	}
	time {
		margin-left: auto;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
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

	/* ---- The field ----
	   One box, the text above and what it goes to and Send under it. */
	.composer {
		margin-top: 0.75rem;
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
	}
	.composer:focus-within {
		border-color: var(--hk-accent);
		box-shadow: 0 0 0 1px var(--hk-accent);
	}
	.composer--off {
		border-color: var(--hk-border);
		background: var(--hk-disabled-bg);
	}
	.field {
		display: block;
		width: 100%;
		min-height: 2.75rem;
		padding: 0.75rem 0.75rem 0.25rem;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.9375rem;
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
	/* A To too long for the row puts Send on a line of its own, so the
	   agent's state is never cut (rv-web pass 2 P3-3). */
	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.25rem 0.5rem 0.5rem 0.75rem;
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
		gap: 0.5rem;
		font-family: var(--hk-font-mono);
	}
	.to-select {
		max-width: 100%;
		padding: 0.25rem 0.5rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-sm);
		background: var(--hk-surface);
		color: var(--hk-text);
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.field {
			font-size: 1rem;
		}
		/* The sans face is narrower than the mono, so a phone's To shows its
		   whole label (rv-web pass 2 P3-3). */
		.to-select {
			min-height: 2.75rem;
			font-family: inherit;
		}
	}
</style>
