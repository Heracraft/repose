<!--
  04 Unlimited agents (ENG-290): asymmetric 2-column band.
  Left: section label, two-tone heading, and one-line explanation.
  Right: compact, sharp-cornered host list with taller rows so the real
  dashboard Frost component (Frost.svelte + lib/hk/frost.css) breathes.
-->
<script lang="ts">
	import Frost from '$lib/components/Frost.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';

	// `state` picks the look; `says` is today's word for it (docs/lifecycle):
	// a frozen machine holds its memory, a resting one on a Mac has saved it.
	// ENG-290 brings the second tier to the cloud and may rename both.
	const ROWS = [
		{ name: 'api-rewrite', state: 'active', says: 'running', action: 'working', mem: 68 },
		{ name: 'docs-refresh', state: 'paused', says: 'frozen', action: 'wakes in a second', mem: 36 },
		{ name: 'cve-triage', state: 'frozen', says: 'resting', action: 'wakes on connect', mem: 0 },
		{ name: 'billing-v2', state: 'frozen', says: 'resting', action: 'wakes on connect', mem: 0 },
		{ name: 'mobile-sync', state: 'stopped', says: 'stopped', action: 'starts on attach', mem: 0 }
	] as const;

	const FROZEN_SINCE = '2026-01-01T00:00:00Z';
</script>

<div class="it-grid" data-testid="idle-tiers">
	<div class="it-copy">
		<p class="label num"><span class="n">03 </span>Unlimited agents</p>
		<h2 class="hk-h2" id="idle-h">
			Keep as many agents <span class="muted">as you want</span>
		</h2>
		<p class="copy">
			Idle sandboxes freeze and lose no state. On a Mac they then save their memory to disk and give
			it back.
		</p>
	</div>

	<ul class="it-list" aria-hidden="true">
		{#each ROWS as r, idx (r.name)}
			<li class="it-row it-row--{r.state}" data-frost-on={r.state === 'frozen' ? 'row' : undefined}>
				{#if r.state === 'frozen'}
					<Frost kind="row" since={FROZEN_SINCE} n={idx} />
				{/if}
				<span class="it-name">{r.name}</span>
				<span class="it-badge it-badge--{r.state}">
					{#if r.state === 'frozen'}
						<Snowflake size={12} />
					{:else}
						<i class="it-dot it-dot--{r.state}"></i>
					{/if}
					{r.says}
				</span>
				<span class="it-mem">
					{#if r.mem > 0}
						<span class="it-mem-fill it-mem-fill--{r.state}" style:width="{r.mem}%"></span>
					{:else}
						<span class="it-mem-empty">memory freed</span>
					{/if}
				</span>
				<span class="it-act">{r.action}</span>
			</li>
		{/each}
	</ul>
</div>

<style>
	.it-grid {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 1.75rem;
		padding-bottom: 2.5rem;
	}
	@media (min-width: 960px) {
		.it-grid {
			grid-template-columns: minmax(0, 0.72fr) minmax(0, 1.28fr);
			align-items: start;
			gap: 3rem;
		}
	}
	.it-copy {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
	}
	.it-copy :global(.copy) {
		margin-top: 0.25rem;
	}

	/* Sharp-cornered, compact-width list with tall rows so Frost breathes */
	.it-list {
		--hk-row-bleed: 0px;
		margin: 0;
		padding: 0;
		list-style: none;
		border: 1px solid var(--hk-border);
		border-radius: 0;
		background: var(--hk-surface);
	}
	.it-row {
		display: grid;
		grid-template-columns: 7.75rem 5.5rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 1rem;
		min-height: 4.25rem;
		padding: 1.25rem 1.25rem;
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 0.8125rem;
	}
	.it-row:last-child {
		border-bottom: 0;
	}
	@media (max-width: 639.98px) {
		.it-row {
			grid-template-columns: minmax(0, 1fr) auto;
			min-height: 3.75rem;
			padding: 1rem;
		}
		.it-mem,
		.it-act {
			display: none;
		}
	}
	.it-name {
		font-family: var(--hk-font-mono);
		color: var(--hk-text);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.it-badge {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
	}
	.it-badge--active {
		color: var(--hk-text);
	}
	.it-badge--paused {
		color: var(--hk-text-2);
	}
	.it-badge--frozen {
		color: var(--hk-ice-ink, #456b86);
	}
	.it-dot {
		display: inline-block;
		width: 7px;
		height: 7px;
		border-radius: 50%;
		flex: none;
	}
	.it-dot--active {
		background: var(--pic-accent);
	}
	.it-dot--paused {
		background: var(--hk-text-3);
	}
	/* Stopped: nothing running and nothing held, so a hollow dot and no frost. */
	.it-badge--stopped {
		color: var(--hk-text-3);
	}
	.it-dot--stopped {
		border: 1.5px solid var(--hk-text-3);
		background: transparent;
	}
	.it-row--stopped .it-mem {
		height: auto;
		background: transparent;
		overflow: visible;
	}
	.it-row--stopped .it-mem-empty {
		color: var(--hk-text-3);
	}
	.it-mem {
		display: flex;
		align-items: center;
		height: 0.45rem;
		border-radius: 1px;
		background: var(--hk-surface-2);
		overflow: hidden;
	}
	.it-mem-fill {
		display: block;
		height: 100%;
		border-radius: 1px;
	}
	.it-mem-fill--active {
		background: var(--pic-accent);
	}
	.it-mem-fill--paused {
		background: var(--hk-text-3);
		opacity: 0.55;
	}
	.it-mem-empty {
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		color: var(--hk-ice-ink, #456b86);
		white-space: nowrap;
	}
	.it-row--frozen .it-mem {
		height: auto;
		background: transparent;
		overflow: visible;
	}
	.it-act {
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
</style>
