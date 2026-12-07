<!--
  A project's agents on one line of the list (signals.agents, I-617,
  I-837): each agent once, in Inter sans (never mono for agent names),
  with a distinct 6px blue accent dot and primary ink when working,
  amber dot when asking, hollow ring and muted ink when idle. On a
  resting machine the names stand alone in muted ink: the state column
  already says frozen or paused (owner, 2026-12-06).
-->
<script lang="ts">
	import type { AgentSignal } from '$lib/api/types';
	import { agentTone } from './agentTone';
	import { agentSummary, agentWord, type AgentLine } from './agentSummary';

	let {
		agents = [],
		asked = false,
		rest,
		shown = 2
	}: {
		agents?: AgentSignal[];
		/** The row already shows its questions badge. */
		asked?: boolean;
		/** Machine resting tier: its agents are names only, never "idle". */
		rest?: 'paused' | 'frozen';
		/** Names drawn before "+N". */
		shown?: number;
	} = $props();

	let lines = $derived(agentSummary(agents));
	let first = $derived(lines.slice(0, shown));
	let restCount = $derived(lines.length - first.length);

	function tone(a: AgentLine): string {
		const t = agentTone(a.state);
		return t === 'warn' && asked ? 'idle' : t;
	}
</script>

{#if agents.length > 0}
	<span class="chips">
		{#if rest}
			<span class="chip chip--quiet" data-agent-state={rest}>
				<span class="chip-name">{first.map((a) => a.agent).join(', ')}</span>
			</span>
		{:else}
			{#each first as a (a.agent)}
				{@const word = agentWord(a.state)}
				{@const t = tone(a)}
				{@const working = a.state === 'working'}
				<span
					class="chip"
					class:chip--working={working}
					class:chip--quiet={t === 'idle'}
					data-agent-state={a.state}
					title={a.sessions > 1 ? `${a.sessions} sessions` : undefined}
				>
					{#if working}
						<span class="chip-dot chip-dot--working" aria-hidden="true"></span>
					{:else}
						<span class="hk-dot hk-dot--{t} chip-dot" aria-hidden="true"></span>
					{/if}
					<span class="chip-name">{a.agent}</span>{#if word}<span class="chip-word">{word}</span
						>{/if}
				</span>
			{/each}
		{/if}
		{#if restCount > 0}
			<span
				class="more"
				title={lines
					.slice(shown)
					.map((a) => a.agent)
					.join(', ')}>+{restCount}<span class="hk-sr"> more</span></span
			>
		{/if}
	</span>
{/if}

<style>
	.chips {
		display: inline-flex;
		align-items: center;
		gap: 0.625rem;
		max-width: 100%;
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
	}
	.chip {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.chip--working {
		color: var(--hk-text);
		font-weight: 500;
	}
	.chip--working .chip-word {
		color: var(--hk-text);
	}
	.chip--quiet {
		color: var(--hk-text-3);
	}
	.chip--quiet .chip-name,
	.chip--quiet .chip-word {
		color: var(--hk-text-3);
	}
	.chip-name {
		color: inherit;
	}
	.chip-word {
		color: var(--hk-text-3);
	}
	.chip-dot {
		display: inline-block;
		flex: none;
		width: 6px;
		height: 6px;
		border-radius: var(--hk-radius-pill);
	}
	.chip-dot--working {
		background: var(--hk-accent);
	}
	.more {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
</style>
