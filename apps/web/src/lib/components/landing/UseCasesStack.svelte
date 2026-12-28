<!--
  01 What the one product holds: an asymmetric bento of four tiles
  (owner, 2026-12-27: "steal the bento style from number two into number
  one. Doesn't mean content"). From 1024px, on twelve columns:

    [ 1.1  all your agents     7 ][ 1.2  scoped grants          5 ]
    [ 1.4  the disk, undone    7 ][ 1.3  webhooks, schedules    5 ]

  The two columns' seams do not meet: 1.1 is short and 1.2 tall. Each
  column shares its spare height between its two tiles. From 720px the
  two wide tiles run the full width with the two narrow ones side by side
  between them, in the order 1.1, 1.2, 1.3, 1.4; under that, one column.

  A tile is a filled, rounded cell holding its artifact and, inside the
  same cell, its serif title and one line. Its numbered label stays in
  the markup, hidden with the page's other labels (landing.css).

  The artifacts are drawn in the product's own parts at their real size
  (pictures.css, "The product surface"), and continue the hero's story:
  the ledger machine an alert woke.
  1.1 All your agents: the five agent CLIs Workspace runs, each one's own
      mark on a large tile, in one Workspace window. The marks are the
      picture; there is no tab strip to read.
  1.2 Scoped grants: the ask for one Worker and one zone, for an hour, and
      under it two records: an AWS grant on one bucket path with its time
      left, and the broad `editor` preset, denied. The ask works: allow it
      and the deploy follows.
  1.3 Webhooks and schedules: one card in two parts with a rule between
      them. Over the rule, one webhook run on an icon rail, from the
      Grafana alert to the pull request to the machine frozen again at
      0 B. Under it, the schedule.
  1.4 Undo: the machine's disk as a block map that a command wrecks and a
      snapshot restores, in one loop (DiskRewind.svelte). It is the one
      artifact here that moves.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import AgentGlyph, { type Agent } from './AgentGlyph.svelte';
	import DiskRewind from './DiskRewind.svelte';
	import GrantCard, { type GrantStatus } from './GrantCard.svelte';
	import Ico from './Ico.svelte';

	let { head }: { head?: Snippet } = $props();

	// 1.1: the agent CLIs Workspace runs.
	const CLIS: { agent: Agent; name: string }[] = [
		{ agent: 'claude', name: 'Claude Code' },
		{ agent: 'codex', name: 'Codex' },
		{ agent: 'antigravity', name: 'Antigravity' },
		{ agent: 'opencode', name: 'opencode' },
		{ agent: 'pi', name: 'pi' }
	];

	// 1.2: the narrow ask. It comes back ten seconds after it settles.
	const NARROW = ['workers:edit', 'dns:edit:ledger.dev'];
	let grant = $state<GrantStatus>('pending');
	let hours = $state(1);
	$effect(() => {
		if (grant === 'pending') return;
		const t = setTimeout(() => (grant = 'pending'), 10_000);
		return () => clearTimeout(t);
	});

	// 1.3: one webhook run. A machine rests after about 15 idle minutes
	// (docs/lifecycle), so it froze 15 minutes after the pull request.
	type Step = {
		at: string;
		icon: 'grafana' | 'wake' | 'agent' | 'github' | 'frozen';
		what: string;
		meta: string;
	};
	const RUN: Step[] = [
		{ at: '3:04:11', icon: 'grafana', what: 'Grafana alert', meta: '5xx 74%' },
		{ at: '3:04:13', icon: 'wake', what: 'Machine started', meta: '1.8 s' },
		{ at: '3:04:14', icon: 'agent', what: 'Agent ran your prompt', meta: '' },
		{ at: '3:09:40', icon: 'github', what: 'Opened PR #212', meta: '+7 −8' },
		{ at: '3:24:40', icon: 'frozen', what: 'Machine froze', meta: '0 B' }
	];
</script>

<div class="uc-band">
	{#if head}{@render head()}{/if}
	<div class="bento" data-testid="use-cases-stack">
		<div class="bt-col bt-col--l">
			<!-- 1.1 All your agents -->
			<article class="bt bt--a">
				<div class="bt-art">
					<div class="a1 us-card">
						<p class="a1-bar" aria-hidden="true">
							<svg viewBox="9 9 82 82" width="16" height="16"
								><path
									class="mother"
									d="M42.7 53.3A23 23 0 1 1 53.3 42.7A5.6 5.6 0 0 0 54.3 49.2L49.2 54.3A5.6 5.6 0 0 0 42.7 53.3Z"
								/><path
									class="daughter"
									d="M60.6 50.3A21 21 0 1 1 50.3 60.6A5.6 5.6 0 0 0 49.2 54.3L54.3 49.2A5.6 5.6 0 0 0 60.6 50.3Z"
								/></svg
							>
							<b>Workspace</b>
						</p>
						<ul class="a1-tiles" aria-label="Agent CLIs in Workspace">
							{#each CLIS as c (c.name)}
								<li>
									<span class="a1-tile"><AgentGlyph agent={c.agent} size={36} /></span>
									<b>{c.name}</b>
								</li>
							{/each}
						</ul>
					</div>
				</div>
				<div class="uc-head">
					<p class="label num"><span class="n">1.1 </span>Workspace</p>
					<h3 class="item-title">All your agents in one Workspace</h3>
					<p class="copy">
						Run them in parallel threads on the same machine. Review diffs and reply from your
						desktop or phone.
					</p>
				</div>
			</article>

			<!-- 1.4 Undo -->
			<article class="bt bt--d">
				<div class="bt-art">
					<DiskRewind />
				</div>
				<div class="uc-head">
					<p class="label num"><span class="n">1.4 </span>MicroVMs + snapshots</p>
					<h3 class="item-title">Run permissionless with undo</h3>
					<p class="copy">
						Isolated Linux microVMs with snapshots. If an agent breaks the machine, rewind the disk.
					</p>
				</div>
			</article>
		</div>

		<div class="bt-col bt-col--r">
			<!-- 1.2 Scoped grants -->
			<article class="bt bt--b">
				<div class="bt-art">
					<div class="a2">
						<GrantCard
							connector="cloudflare"
							scopes={NARROW}
							reason="Deploy the fix to the staging Worker."
							bind:status={grant}
							bind:hours
						/>
						{#if grant === 'granted'}
							<p class="a-ran" aria-hidden="true">
								<Ico name="term" size={13} />
								<span class="us-dim">Ran</span>
								<span class="us-chip">wrangler deploy</span>
								<span class="us-mono us-dim">HTTP 200</span>
							</p>
						{/if}
						<ul class="a2-log" aria-hidden="true">
							<li>
								<ProviderIcon kind="aws" size={19} />
								<span class="us-mono">s3:edit:ledger-invoices/exports</span>
								<em>42 min <span class="a2-left">left</span></em>
							</li>
							<li class="no">
								<ProviderIcon kind="cloudflare" size={19} />
								<s class="us-mono">editor</s>
								<em>Denied</em>
							</li>
						</ul>
					</div>
				</div>
				<div class="uc-head">
					<p class="label num"><span class="n">1.2 </span>Scoped grants</p>
					<h3 class="item-title">Scoped, short-lived cloud grants</h3>
					<p class="copy">
						You approve access to one cloud resource for a set time. Keys never enter the machine,
						so an agent can't exfiltrate them.
					</p>
				</div>
			</article>

			<!-- 1.3 Webhooks and schedules -->
			<article class="bt bt--c">
				<div class="bt-art">
					<div class="a3 us-card" aria-hidden="true">
						<p class="a3-h">
							<Ico name="bolt" size={14} />
							<b>Webhook</b>
							<span class="us-mono us-dim">on-call-triage</span>
						</p>
						<ol class="a3-run">
							{#each RUN as r (r.at)}
								<li class:ice={r.icon === 'frozen'}>
									<time>{r.at}</time>
									<span class="a3-ic">
										{#if r.icon === 'grafana' || r.icon === 'github'}
											<ProviderIcon kind={r.icon} size={13} />
										{:else if r.icon === 'agent'}
											<AgentGlyph agent="claude" size={13} />
										{:else if r.icon === 'frozen'}
											<Snowflake size={12} />
										{:else}
											<Ico name="bolt" size={12} />
										{/if}
									</span>
									<span class="a3-what">{r.what}</span>
									<em>{r.meta}</em>
								</li>
							{/each}
						</ol>
						<p class="a3-h a3-next">
							<Ico name="clock" size={14} />
							<b>Schedule</b>
							<span class="us-mono us-dim">nightly-eval</span>
							<em class="us-mono">weekdays 07:00</em>
						</p>
					</div>
				</div>
				<div class="uc-head">
					<p class="label num"><span class="n">1.3 </span>Webhooks + schedules</p>
					<h3 class="item-title">Run agents on webhooks or schedules</h3>
					<p class="copy">
						GitHub, Stripe, Grafana, or a clock. The machine starts, runs your prompt, and reports
						back.
					</p>
				</div>
			</article>
		</div>
	</div>
</div>

<style>
	/* ---------- The bento ----------

	   Two columns from 1024px, seven and five of twelve. Each column
	   shares its spare height between its two tiles, so neither tile
	   carries all of the other column's extra. Under 1024px the columns
	   dissolve and the tiles take their reading order: 1.1, 1.2, 1.3, 1.4. */
	.bento {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 0.5rem;
		padding-bottom: 2.5rem;
	}
	.bt-col {
		display: contents;
	}
	.bt--a {
		order: 1;
	}
	.bt--b {
		order: 2;
	}
	.bt--c {
		order: 3;
	}
	.bt--d {
		order: 4;
	}
	@media (min-width: 720px) {
		.bento {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.bt--a,
		.bt--d {
			grid-column: 1 / -1;
		}
	}
	@media (min-width: 1024px) {
		.bento {
			grid-template-columns: repeat(12, minmax(0, 1fr));
		}
		.bt-col {
			display: flex;
			flex-direction: column;
			gap: 0.5rem;
			min-width: 0;
		}
		.bt-col--l {
			grid-column: 1 / 8;
		}
		.bt-col--r {
			grid-column: 8 / -1;
		}
		.bt-col > .bt {
			flex: 1 1 auto;
		}
	}

	/* A tile: the stage fill a step off the page, a quiet edge, and inside
	   it the artifact standing over its title and line. */
	.bt {
		display: flex;
		flex-direction: column;
		min-width: 0;
		border: 1px solid var(--bt-edge);
		border-radius: 14px;
		background: var(--stage);
		overflow: hidden;
	}
	.bt-art {
		position: relative;
		flex: 1;
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		place-items: center;
		min-width: 0;
		padding: 1.5rem 1.375rem 0.5rem;
	}
	.uc-head {
		padding: 0.875rem 1.375rem 1.375rem;
	}
	.uc-head :global(.copy) {
		margin-top: 0.4rem;
	}
	.bt-art :global(ul),
	.bt-art ol {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.bt-art b {
		font-weight: 500;
	}
	.bt-art em {
		font-style: normal;
	}

	/* ---------- 1.1: five marks in one window ---------- */
	.a1 {
		width: min(100%, 31.5rem);
		box-shadow:
			inset 0 1px 0 var(--us-rim),
			var(--us-shadow-pop);
	}
	.a1-bar {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		height: 2.5rem;
		padding: 0 0.875rem;
		border-bottom: 1px solid var(--us-line-2);
	}
	.a1-bar b {
		font-weight: 600;
	}
	.a1-bar .mother {
		fill: var(--us-ink);
	}
	.a1-bar .daughter {
		fill: var(--hk-accent);
	}
	.a1-tiles {
		display: flex;
		flex-wrap: wrap;
		justify-content: center;
		gap: 1rem 0.25rem;
		padding: 1.625rem 1rem 1.5rem !important;
	}
	.a1-tiles li {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 0.6875rem;
		width: 5.5rem;
	}
	.a1-tile {
		display: grid;
		place-items: center;
		width: 4.75rem;
		height: 4.75rem;
		border: 1px solid var(--us-line);
		border-radius: 1.1875rem;
		background: var(--us-tile);
		box-shadow:
			inset 0 1px 0 var(--us-rim),
			var(--us-shadow-key);
		color: var(--us-ink);
	}
	.a1-tiles b {
		font-size: 0.78125rem;
		line-height: 1rem;
		white-space: nowrap;
		color: var(--us-ink);
	}

	/* ---------- 1.2: the ask, and two records under it ---------- */
	.a2 {
		display: flex;
		flex-direction: column;
		gap: 0.625rem;
		width: min(100%, 24rem);
	}
	.a2 :global(.gc) {
		box-shadow:
			inset 0 1px 0 var(--us-rim),
			var(--us-shadow-pop);
	}
	.a-ran {
		display: flex;
		align-items: center;
		gap: 0.4rem;
		margin: 0;
		padding: 0 0.125rem;
		font-size: 0.78125rem;
		color: var(--us-ink-2);
	}
	.a-ran .us-mono:last-child {
		margin-left: auto;
	}
	.a2-log {
		border: 1px solid var(--us-line);
		border-radius: 10px;
	}
	.a2-log li {
		display: flex;
		align-items: center;
		gap: 0.55rem;
		min-height: 2.25rem;
		padding: 0 0.75rem;
		color: var(--us-ink-2);
	}
	.a2-log li + li {
		border-top: 1px solid var(--us-line);
	}
	.a2-log :is(span, s) {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--us-ink);
	}
	.a2-log em span {
		color: inherit;
	}
	.a2-log em {
		flex: none;
		margin-left: auto;
		font-size: 0.75rem;
		white-space: nowrap;
		color: var(--us-ink-2);
	}
	.a2-log .no s {
		color: var(--us-ink-2);
		text-decoration-color: var(--us-ink-3);
	}

	/* ---------- 1.3: a webhook run over the rule, the schedule under it ---------- */
	.a3 {
		width: min(100%, 25rem);
		box-shadow:
			inset 0 1px 0 var(--us-rim),
			var(--us-shadow-pop);
	}
	.a3-h {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		height: 2.5rem;
		padding: 0 0.875rem;
	}
	.a3-h :global(.ico) {
		color: var(--us-ink-2);
	}
	.a3-h b {
		font-weight: 600;
	}
	.a3-h em {
		margin-left: auto;
		color: var(--us-ink);
	}
	.a3-next {
		height: 2.75rem;
		border-top: 1px solid var(--us-line);
	}
	.a3-run {
		padding: 0 0 0.625rem !important;
	}
	.a3-run li {
		position: relative;
		display: grid;
		grid-template-columns: 3.25rem 1.375rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.625rem;
		height: 1.875rem;
		padding: 0 0.875rem;
	}
	.a3-run time,
	.a3-run em {
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
		color: var(--us-ink-3);
	}
	.a3-ic {
		position: relative;
		z-index: 1;
		display: grid;
		place-items: center;
		width: 1.375rem;
		height: 1.375rem;
		border: 1px solid var(--us-line);
		border-radius: 6px;
		background: var(--us-field);
		color: var(--us-ink-2);
	}
	/* The rail: one hairline from badge to badge. */
	.a3-run li + li::before {
		content: '';
		position: absolute;
		left: calc(0.875rem + 3.25rem + 0.625rem + 0.6875rem - 0.5px);
		top: -0.25rem;
		height: 0.5rem;
		border-left: 1px solid var(--us-line);
	}
	.a3-what {
		min-width: 0;
		overflow: hidden;
		font-weight: 500;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.a3-run li.ice :is(.a3-ic, em) {
		color: var(--us-ice);
	}

	@media (max-width: 719.98px) {
		.bt-art {
			padding: 1.25rem 0.875rem 0.375rem;
		}
		.uc-head {
			padding: 0.75rem 1.125rem 1.25rem;
		}
	}
	@media (max-width: 639.98px) {
		.a1-tiles {
			gap: 1rem 0.25rem;
			padding: 1.25rem 0.5rem !important;
		}
		.a1-tiles li {
			width: 5.75rem;
		}
		.bt-art :global(.us-kbd),
		.a2-left {
			display: none;
		}
	}
</style>
