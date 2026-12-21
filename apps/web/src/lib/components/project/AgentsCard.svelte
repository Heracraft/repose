<!--
  The agents on the machine you can attach to or message from this page
  (I-2615), from the newest signals (I-157, I-837): one hairline row each,
  its name, its tmux window (or "no terminal" for a Claude Code outside
  one that takes a message through its inbox, I-1676, I-1766, with when
  it started when two of one name have none, I-1784) and its state as a
  dot and a word (working, needs input or idle from an agent's hooks,
  running for one without hooks, I-694, any other word as the api sends
  it). An agent that needs input and has a question waiting links to it on
  this page. A message for one is written under Messages (I-1604). A
  Workspace thread is not listed here: Threads has it. Under the rows, how
  many SSH sessions and terminal clients are attached, a figure of zero
  left out. The page draws this only while the machine runs one of them.
-->
<script lang="ts">
	import { agentStateLabel } from '$lib/format';
	import { agentTone } from '$lib/components/projects/agentTone';
	import { noTerminal, type AgentSignal, type Question, type Signals } from '$lib/api/types';
	import { startedTag } from '$lib/agentNames';

	let {
		agents,
		signals,
		questions = [],
		rest
	}: {
		/** The agents this page can reach (thread.ts splitAgents' `listed`). */
		agents: AgentSignal[];
		/** For the session figures under the rows. */
		signals?: Signals;
		questions?: Question[];
		/** Resting tier of the machine so agents never read 'idle' on a frozen/paused machine. */
		rest?: 'paused' | 'frozen';
	} = $props();

	function asking(agent: string, window: string): boolean {
		return questions.some((q) => q.agent === agent || (!!q.window && q.window === window));
	}

	const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
	/** "1 SSH session", "2 SSH sessions, 1 tmux client"; a zero figure is left out. */
	let sessions = $derived(
		[
			signals?.ssh_sessions ? plural(signals.ssh_sessions, 'SSH session', 'SSH sessions') : '',
			signals?.tmux_clients ? plural(signals.tmux_clients, 'tmux client', 'tmux clients') : ''
		]
			.filter(Boolean)
			.join(', ')
	);
</script>

<section class="hk-section" aria-labelledby="agents-title" data-testid="agents-card">
	<div class="hk-section-head">
		<h2 id="agents-title" class="hk-h2-app">Agents</h2>
	</div>
	<ul class="agents">
		{#each agents as a, i (`${a.agent}-${a.window}-${a.agent_id ?? ''}-${i}`)}
			{@const label = rest ?? agentStateLabel(a.state)}
			{@const working = !rest && a.state === 'working'}
			<li class="agent">
				<div class="line">
					<span class="who">
						<span class="name" class:name--working={working}>{a.agent}</span>
						{#if noTerminal(a)}
							{@const tag = startedTag(a, agents)}
							<!-- Two with no terminal and one name: when each started (I-1784). -->
							<span class="where" data-testid="agent-no-terminal"
								>no terminal{tag ? ` · ${tag}` : ''}</span
							>
						{:else if a.window && a.window !== a.agent}
							<span class="window">{a.window}</span>
						{/if}
					</span>
					{#if label}
						<svelte:element
							this={!rest && a.state === 'needs_input' && asking(a.agent, a.window) ? 'a' : 'span'}
							href={!rest && a.state === 'needs_input' && asking(a.agent, a.window)
								? '#questions'
								: undefined}
							class="state"
							class:state--working={working}
							class:state--frozen={rest === 'frozen'}
							data-agent-state={rest ?? a.state}
							><span
								class="hk-dot {rest === 'frozen'
									? 'dot--ice'
									: rest === 'paused'
										? 'hk-dot--idle'
										: `hk-dot--${agentTone(a.state)}`}"
								aria-hidden="true"
							></span>{label}</svelte:element
						>
					{/if}
				</div>
			</li>
		{/each}
	</ul>
	{#if sessions}
		<p class="foot" data-testid="agents-sessions">{sessions}</p>
	{/if}
</section>

<style>
	.agents {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.agent {
		padding: var(--hk-row-y) 0;
		border-top: 1px solid var(--hk-hairline);
	}
	/* On a surface the head and the surface's edge close the list: rules run
	   between its rows only (system.md "Surfaces"). */
	:global(.hk-well) .agents {
		border-bottom: 0;
	}
	:global(.hk-well) .agent:first-child {
		padding-top: 0;
		border-top: 0;
	}
	:global(.hk-well) .agent:last-child {
		padding-bottom: 0;
	}
	.line {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 1rem;
	}
	.who {
		display: flex;
		min-width: 0;
		align-items: baseline;
		gap: 0.5rem;
	}
	.name {
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.window {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.where {
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.state {
		display: inline-flex;
		flex: none;
		align-items: center;
		gap: 0.375rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.state--working {
		color: var(--hk-text);
		font-weight: 500;
	}
	.state--frozen {
		color: var(--hk-ice-ink);
	}
	.dot--ice {
		background: transparent;
		box-shadow: inset 0 0 0 1.25px var(--hk-ice-ink);
	}
	a.state {
		text-decoration: underline;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
		text-underline-offset: 3px;
	}
	a.state:hover {
		color: var(--hk-text);
	}
	.foot {
		margin: var(--hk-s2) 0 0;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
</style>
