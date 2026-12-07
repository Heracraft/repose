<!--
  The agents running on the machine, from the newest signals (I-157,
  I-837): one hairline row each, its name, its tmux window (or "no
  terminal" for an agent outside one, Claude Desktop's, I-1676, with when it
  started when two of one name have none, I-1784) and its state
  as a dot and a word (working, needs input or idle from an agent's
  hooks, running for one without hooks, I-694, any other word as the api
  sends it). An agent that needs input and has a question waiting links
  to it on this page. A message for one is written under Messages, above
  (I-1604; the Say field this card had, I-1220, gave way to it). Under
  them, how many SSH sessions and terminal clients are attached, while
  any are. The head's right end holds the section's one action (Start
  agent). The page draws this only while the machine runs.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { agentStateLabel } from '$lib/format';
	import { agentTone } from '$lib/components/projects/agentTone';
	import { noTerminal, type Question, type Signals } from '$lib/api/types';
	import { startedTag } from '$lib/agentNames';

	let {
		signals,
		questions = [],
		rest,
		action
	}: {
		signals?: Signals;
		questions?: Question[];
		/** Resting tier of the machine so agents never read 'idle' on a frozen/paused machine. */
		rest?: 'paused' | 'frozen';
		/** The head's one button. */
		action?: Snippet;
	} = $props();

	let agents = $derived(signals?.agents ?? []);

	function asking(agent: string, window: string): boolean {
		return questions.some((q) => q.agent === agent || (!!q.window && q.window === window));
	}

	const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
</script>

<section class="hk-section" aria-labelledby="agents-title" data-testid="agents-card">
	<div class="hk-section-head">
		<h2 id="agents-title" class="hk-h2-app">Agents</h2>
		{@render action?.()}
	</div>
	{#if agents.length === 0}
		<div class="hk-empty-row" data-testid="agents-none">
			<span>You have no agent running.</span>
		</div>
	{/if}
	<ul class="agents" class:agents--none={agents.length === 0}>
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
	{#if signals && signals.ssh_sessions + signals.tmux_clients > 0}
		<p class="foot">
			{plural(signals.ssh_sessions, 'SSH session', 'SSH sessions')}, {plural(
				signals.tmux_clients,
				'tmux client',
				'tmux clients'
			)}
		</p>
	{/if}
</section>

<style>
	.agents {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.agents--none {
		display: none;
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
