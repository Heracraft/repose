<!--
  A project's agents on one line of the list (signals.agents, I-617,
  I-837): each agent once, in Inter sans (never mono for agent names),
  with a distinct 6px blue accent dot and primary ink when working,
  amber dot when asking, hollow ring and muted ink when idle. On a
  resting machine the names stand alone in muted ink: the state column
  already says frozen or paused (owner, 2026-12-06). The line never wraps
  and never cuts a name: when its place cannot hold the kinds it was
  given, it shows one fewer, down to one, and "+N" counts the rest; when
  one kind and its word still do not fit, the dot says the state alone
  (owner, 2026-12-21, I-2615).
-->
<script lang="ts">
	import { tick } from 'svelte';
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
	/** Steps taken because the line's place did not hold it: a kind left out
	 * each, down to one kind, then that kind's word. */
	let dropped = $state(0);
	let first = $derived(lines.slice(0, Math.max(1, shown - dropped)));
	let bare = $derived(dropped >= shown);
	let restCount = $derived(lines.length - first.length);

	let el = $state<HTMLElement | undefined>();
	let fitting = 0;
	/** Shows as many kinds as asked, then one step less while the line overflows. */
	async function fit() {
		const run = ++fitting;
		dropped = 0;
		await tick();
		while (run === fitting && el && el.scrollWidth > el.clientWidth + 1 && dropped < shown) {
			dropped += 1;
			await tick();
		}
	}
	// What the line says, as one string: a poll that brings the same agents
	// again does not measure again.
	let said = $derived(lines.map((l) => `${l.agent}:${l.state}`).join(' ') + `|${shown}|${rest}`);
	$effect(() => {
		void said;
		if (!el) return;
		void fit();
		// The line is as wide as what it says, so its place is what is watched.
		const place = el.parentElement;
		if (!place || typeof ResizeObserver === 'undefined') return;
		let width = place.clientWidth;
		const seen = new ResizeObserver(() => {
			if (place.clientWidth === width) return;
			width = place.clientWidth;
			void fit();
		});
		seen.observe(place);
		return () => seen.disconnect();
	});

	function tone(a: AgentLine): string {
		const t = agentTone(a.state);
		return t === 'warn' && asked ? 'idle' : t;
	}
</script>

{#if agents.length > 0}
	<span class="chips" bind:this={el}>
		{#if rest}
			<span class="chip chip--quiet" data-agent-state={rest}>
				<span class="chip-name">{first.map((a) => a.agent).join(', ')}</span>
			</span>
		{:else}
			{#each first as a (a.agent)}
				{@const word = bare ? '' : agentWord(a.state)}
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
						>{:else if bare && agentWord(a.state)}<span class="hk-sr">
							{agentWord(a.state)}</span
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
