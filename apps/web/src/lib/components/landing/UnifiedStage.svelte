<!--
  The hero's stage: the product's three facets in one composition, drawn
  in the product's own parts at their real size (pictures.css, "The
  product surface").

    1. The agentic development environment: a Workspace window with its
       machines and threads (an agent CLI's mark on each), the thread an
       alert started, the work log, the access request, and the app the
       agent is fixing, rendered live from the machine's port 3000. The
       phone beside it holds the same thread.
    2. Machines and hosts: the Hosts card, one machine on Repose Cloud,
       one on a Mac mini, one frozen on an x86 server holding 0 B.
    3. Automations: the Triggers card, a webhook that started this run and
       a schedule.

  One story: a Grafana alert wakes ledger's machine, the agent fixes the
  bug and asks for a Cloudflare grant scoped to one Worker and one zone,
  for an hour.

  The preview is a browser pane: an address field on localhost:3000, the
  viewport switch, reload and open, and under them another product's page
  in its own brand colour (an invoice, its total, its pay button), so it
  reads as a rendered app and never as one more Workspace list.

  The composition is layered, with air between its parts (owner,
  2026-12-27, twice: first "the preview does not land" under a phone that
  hid it, then "over-corrected" when nothing overlapped at all). Hosts
  hangs off the window's left edge over the sidebar's empty foot.
  Triggers stands far from it, across the foot of the thread and the
  preview, under the invoice's last line. The phone, at its natural
  width, overlaps the window's right edge from under the browser bar
  down. What it covers is the invoice's right margin and its amounts;
  the bar, the app's name and tabs, the total and the pay button all sit
  on the left of the pane, clear of it.

  No state carries a blue dot or the word "working" (owner, 2026-12-27).

  The access request works. Allow or deny it on the window or on the
  phone and both settle, the deploy row follows, and the ask returns
  after ten seconds. Nothing else moves.

  Under 1024px the window keeps its thread and the preview (beside it
  from 720px, under it on a phone), the two cards stand under it, and the
  phone goes: the visitor holds one.
-->
<script lang="ts">
	import Snowflake from '$lib/components/Snowflake.svelte';
	import AgentGlyph, { type Agent } from './AgentGlyph.svelte';
	import GrantCard, { type GrantStatus } from './GrantCard.svelte';
	import Ico, { type IcoName } from './Ico.svelte';

	const CONNECTOR = 'cloudflare';
	const SCOPES = ['workers:edit', 'dns:edit:ledger.dev'];
	const REASON = 'Deploy the fix to the staging Worker.';

	let status = $state<GrantStatus>('pending');
	let hours = $state(1);

	// A settled ask comes back, so the next glance finds the request.
	$effect(() => {
		if (status === 'pending') return;
		const t = setTimeout(() => (status = 'pending'), 10_000);
		return () => clearTimeout(t);
	});

	type Thread = { title: string; agent: Agent; at: string; on?: boolean };
	const MACHINES: { name: string; frozen?: boolean; threads: Thread[] }[] = [
		{
			name: 'ledger',
			threads: [
				{ title: 'Export 503 triage', agent: 'claude', at: '2m', on: true },
				{ title: 'Idempotency review', agent: 'antigravity', at: '14m' }
			]
		},
		{
			name: 'fieldnotes',
			threads: [{ title: 'Offline CRDT sync', agent: 'codex', at: '36m' }]
		},
		{
			name: 'velox',
			frozen: true,
			threads: [{ title: 'WAL benchmark', agent: 'opencode', at: '1h' }]
		}
	];

	const LOG: {
		icon: IcoName;
		verb: string;
		what: string;
		note: string;
		diff?: [string, string];
	}[] = [
		{ icon: 'pencil', verb: 'Edited', what: 'export/queue.ts', note: '', diff: ['+7', '−8'] },
		{ icon: 'term', verb: 'Ran', what: 'pnpm test', note: '38 passed' }
	];

	const HOSTS: { icon: IcoName; name: string; sub: string; frozen?: boolean }[] = [
		{ icon: 'cloud', name: 'Repose Cloud', sub: 'ledger · 4 GB' },
		{ icon: 'mac', name: 'mac-mini', sub: 'fieldnotes · 16 GB' },
		{ icon: 'server', name: 'x86 server', sub: 'velox · 0 B held', frozen: true }
	];

	// The app on :3000: one invoice.
	const LINES = [
		{ what: 'Settlement cluster', amount: '€9,380.00' },
		{ what: 'SEPA Instant clearing', amount: '€4,820.00' }
	];
</script>

{#snippet thread(onPhone: boolean)}
	<p class="us-origin">
		<Ico name="bolt" size={13} />
		<span>{onPhone ? 'Triggered by a webhook' : 'Triggered by on-call-triage · 3:04 AM'}</span>
	</p>
	{#if !onPhone}
		<ul class="us-log us-card" aria-hidden="true">
			{#each LOG as l (l.what)}
				<li>
					<Ico name={l.icon} size={13} />
					<span class="us-dim">{l.verb}</span>
					<span class="us-chip">{l.what}</span>
					{#if l.diff}
						<span class="us-diff us-mono"><b>{l.diff[0]}</b> <i>{l.diff[1]}</i></span>
					{:else}
						<span class="us-note us-mono us-dim">{l.note}</span>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}
	<p class="us-say">
		The 5xx came from a sync write in the export queue. Fixed in <span class="us-chip">a9d41e2</span
		>, opened <span class="us-chip">PR #212</span>.
	</p>
	<GrantCard
		connector={CONNECTOR}
		scopes={SCOPES}
		reason={onPhone ? undefined : REASON}
		bind:status
		bind:hours
		keys={!onPhone}
		stacked={onPhone}
	/>
	{#if status === 'granted'}
		<p class="us-ran">
			<Ico name="term" size={13} />
			<span class="us-dim">Ran</span>
			<span class="us-chip">wrangler deploy</span>
			<span class="us-note us-mono us-dim">HTTP 200</span>
		</p>
	{/if}
{/snippet}

<figure
	class="us"
	aria-label="Repose Workspace: a webhook from Grafana started an agent on the ledger machine. It fixed the bug, opened a pull request and asks for a one-hour Cloudflare grant scoped to one Worker and one DNS zone. Beside the thread, a browser pane shows the app running on the machine's localhost:3000, and the same thread is on a phone. Machines run on Repose Cloud, a Mac mini and an x86 server, where a frozen one holds no memory."
>
	<div class="us-win" data-testid="unified-stage">
		<aside class="us-side" aria-hidden="true">
			<p class="us-brand">
				<svg viewBox="9 9 82 82" width="18" height="18"
					><path
						class="mother"
						d="M42.7 53.3A23 23 0 1 1 53.3 42.7A5.6 5.6 0 0 0 54.3 49.2L49.2 54.3A5.6 5.6 0 0 0 42.7 53.3Z"
					/><path
						class="daughter"
						d="M60.6 50.3A21 21 0 1 1 50.3 60.6A5.6 5.6 0 0 0 49.2 54.3L54.3 49.2A5.6 5.6 0 0 0 60.6 50.3Z"
					/></svg
				>
				Workspace
			</p>
			{#each MACHINES as m (m.name)}
				<div class="us-mach" class:frozen={m.frozen}>
					<p class="us-mach-n">
						{#if m.frozen}<Snowflake size={12} />{/if}
						<span>{m.name}</span>
						{#if m.frozen}<em>Frozen</em>{/if}
					</p>
					{#each m.threads as t (t.title)}
						<p class="us-th" class:on={t.on}>
							<AgentGlyph agent={t.agent} size={13} />
							<span class="us-th-t">{t.title}</span>
							<span class="us-th-at">{t.at}</span>
						</p>
					{/each}
				</div>
			{/each}
		</aside>

		<div class="us-main">
			<p class="us-bar" aria-hidden="true">
				<span class="us-bar-m">ledger</span>
				<span class="us-dim">/</span>
				<b>Export 503 triage</b>
				<span class="us-bar-r"><Ico name="bolt" size={13} />on-call-triage</span>
			</p>
			<div class="us-body">
				{@render thread(false)}
			</div>
		</div>

		<div class="us-prev" aria-hidden="true">
			<p class="us-bar us-bar--web">
				<Ico name="reload" size={13} />
				<span class="us-url"><Ico name="globe" size={12} /><span>localhost:3000</span></span>
				<span class="us-view"
					><i class="on"><Ico name="mac" size={13} /></i><i><Ico name="phone" size={13} /></i></span
				>
				<Ico name="external" size={13} />
			</p>
			<div class="lg">
				<p class="lg-nav">
					<svg class="lg-mark" viewBox="0 0 20 20" width="20" height="20"
						><rect width="20" height="20" rx="5.5" /><path
							d="M7 5.5v8.75h6.5M10.25 9.75h3.25"
						/></svg
					>
					<b>Ledger</b>
					<span class="lg-tabs"><i class="on">Invoices</i><i>Clients</i></span>
				</p>
				<div class="lg-body">
					<p class="lg-meta">Invoice <span>INV-4821</span> · Nordic Rail GmbH</p>
					<p class="lg-total">€14,200.00</p>
					<p class="lg-due">Due Jan 25, 2027 · Net 30</p>
					<p class="lg-pay">Pay via SEPA Instant <span>→</span></p>
					<ul class="lg-lines">
						{#each LINES as l (l.what)}
							<li><span>{l.what}</span><b>{l.amount}</b></li>
						{/each}
						<li class="sum"><span>Amount due</span><b>€14,200.00</b></li>
					</ul>
				</div>
			</div>
		</div>
	</div>

	<div class="us-hosts us-pop" aria-hidden="true">
		<p class="us-h">Hosts</p>
		<ul>
			{#each HOSTS as h (h.name)}
				<li>
					<span class="us-hi"><Ico name={h.icon} size={15} /></span>
					<span class="us-hn"><b>{h.name}</b><span class="us-dim">{h.sub}</span></span>
					{#if h.frozen}
						<span class="us-state ice"><Snowflake size={12} />Frozen</span>
					{:else}
						<span class="us-state">running</span>
					{/if}
				</li>
			{/each}
		</ul>
	</div>

	<div class="us-trig us-pop" aria-hidden="true">
		<p class="us-h">Triggers</p>
		<ul>
			<li>
				<span class="us-hi"><Ico name="bolt" size={15} /></span>
				<span class="us-hn"><b>on-call-triage</b><span class="us-dim">Webhook · Grafana</span></span
				>
				<span class="us-state">3:04 AM</span>
			</li>
			<li>
				<span class="us-hi"><Ico name="clock" size={15} /></span>
				<span class="us-hn"
					><b>nightly-eval</b><span class="us-dim">Schedule · weekdays 07:00</span></span
				>
				<span class="us-state">in 4h</span>
			</li>
		</ul>
	</div>

	<div class="us-phone">
		<div class="us-phone-in us-win">
			<p class="us-phone-st" aria-hidden="true"><b>3:09</b><i></i></p>
			<p class="us-phone-h" aria-hidden="true">
				<AgentGlyph agent="claude" size={13} />
				<b>Export 503 triage</b>
			</p>
			<div class="us-phone-b">
				{@render thread(true)}
			</div>
		</div>
	</div>
</figure>

<style>
	.us {
		position: relative;
		margin: 0;
		color: var(--us-ink);
	}

	/* ---------- The window ---------- */
	.us-win {
		border: 1px solid var(--us-line);
		border-radius: 12px;
		background: var(--us-win);
		box-shadow:
			inset 0 1px 0 var(--us-rim),
			var(--us-shadow-win);
		color: var(--us-ink);
	}
	.us > .us-win {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		overflow: hidden;
	}
	.us-side {
		display: none;
	}
	.us-bar {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		height: 2.75rem;
		padding: 0 0.875rem;
		border-bottom: 1px solid var(--us-line-2);
		white-space: nowrap;
	}
	.us-bar b {
		font-weight: 600;
	}
	.us-bar-m {
		color: var(--us-ink-2);
	}
	/* From 1024px the thread's origin stands in its bar, and the line in
	   the thread goes: the Triggers card under it carries the time. */
	.us-bar-r {
		display: none;
		align-items: center;
		gap: 0.35rem;
		margin-left: auto;
		font-size: 0.78125rem;
		color: var(--us-ink-2);
	}
	.us-main {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.us-body,
	.us-phone-b {
		display: flex;
		flex-direction: column;
		gap: 0.625rem;
		min-width: 0;
		padding: 0.875rem;
	}
	.us-origin,
	.us-ran {
		display: flex;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
		font-size: 0.78125rem;
		color: var(--us-ink-2);
	}
	.us-origin > span {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.us-log {
		margin: 0;
		padding: 0;
		list-style: none;
		overflow: hidden;
	}
	.us-log li {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		height: 1.875rem;
		padding: 0 0.625rem;
		font-size: 0.78125rem;
		color: var(--us-ink-3);
	}
	.us-log li + li {
		border-top: 1px solid var(--us-line-2);
	}
	.us-note,
	.us-diff {
		flex: none;
		margin-left: auto;
		white-space: nowrap;
	}
	.us-log :global(.us-chip) {
		display: block;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	@media (max-width: 719.98px) {
		.us :global(.us-kbd) {
			display: none;
		}
	}
	.us-diff b {
		font-weight: 500;
		color: var(--us-add);
	}
	.us-diff i {
		font-style: normal;
		color: var(--us-del);
	}
	.us-say {
		line-height: 1.375rem;
		text-wrap: pretty;
	}

	/* ---------- The preview: a browser pane on the machine's port ---------- */
	.us-prev {
		display: flex;
		flex-direction: column;
		min-width: 0;
		border-top: 1px solid var(--us-line-2);
		background: var(--lg-bg);
	}
	.us-bar--web {
		gap: 0.5rem;
		padding: 0 0.75rem;
		background: var(--us-win);
		color: var(--us-ink-3);
	}
	.us-url {
		flex: 1;
		display: flex;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
		height: 1.75rem;
		padding: 0 0.625rem;
		border: 1px solid var(--us-line);
		border-radius: 999px;
		background: var(--us-field);
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		letter-spacing: -0.01em;
		color: var(--us-ink);
	}
	.us-url > span {
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.us-url :global(.ico) {
		color: var(--us-ink-3);
	}
	.us-view {
		display: flex;
		gap: 1px;
		padding: 2px;
		border: 1px solid var(--us-line);
		border-radius: 8px;
		background: var(--us-field);
	}
	.us-view i {
		display: grid;
		place-items: center;
		width: 1.5rem;
		height: 1.25rem;
		border-radius: 5px;
	}
	.us-view i.on {
		background: var(--us-field-on);
		box-shadow: 0 1px 2px rgb(0 0 0 / 0.12);
		color: var(--us-ink);
	}

	/* The app in the pane: another product, in its own type and colour. */
	.lg {
		flex: 1;
		min-width: 0;
		color: var(--lg-ink);
	}
	.lg-nav {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		height: 2.875rem;
		padding: 0 1rem;
		border-bottom: 1px solid var(--lg-line);
	}
	.lg-mark rect {
		fill: var(--lg-brand);
	}
	.lg-mark path {
		fill: none;
		stroke: var(--lg-on-brand);
		stroke-width: 1.9;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	.lg-nav b {
		font-family: var(--hk-font-display);
		font-size: 1.0625rem;
		font-weight: 600;
		letter-spacing: -0.01em;
	}
	.lg-tabs {
		display: flex;
		align-self: stretch;
		gap: 0.875rem;
		margin-left: 0.75rem;
		font-size: 0.78125rem;
		color: var(--lg-ink-2);
	}
	.lg-tabs i {
		display: flex;
		align-items: center;
		font-style: normal;
		border-bottom: 2px solid transparent;
		margin-bottom: -1px;
	}
	.lg-tabs i.on {
		border-bottom-color: var(--lg-brand);
		font-weight: 500;
		color: var(--lg-ink);
	}
	.lg-body {
		padding: 1.125rem 1rem 1rem;
	}
	.lg-meta,
	.lg-due {
		font-size: 0.78125rem;
		color: var(--lg-ink-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.lg-meta span {
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: var(--lg-ink);
	}
	.lg-total {
		margin-top: 0.25rem !important;
		font-family: var(--hk-font-display);
		font-size: 2.125rem;
		font-weight: 600;
		line-height: 2.5rem;
		letter-spacing: -0.03em;
		font-variant-numeric: lining-nums tabular-nums;
	}
	.lg-pay {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
		width: fit-content;
		height: 2.25rem;
		margin-top: 0.875rem !important;
		padding: 0 0.875rem;
		border-radius: 8px;
		background: var(--lg-brand);
		font-size: 0.84375rem;
		font-weight: 600;
		color: var(--lg-on-brand);
	}
	.lg-lines {
		display: none;
		margin: 1rem 0 0;
		padding: 0.125rem 0.75rem;
		border: 1px solid var(--lg-line);
		border-radius: 10px;
		background: var(--lg-card);
		list-style: none;
	}
	.lg-lines li {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.5rem 0;
		font-size: 0.75rem;
		line-height: 1.125rem;
		color: var(--lg-ink-2);
	}
	.lg-lines li + li {
		border-top: 1px solid var(--lg-line);
	}
	.lg-lines li span {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.lg-lines b {
		flex: none;
		font-family: var(--hk-font-mono);
		font-size: 0.71875rem;
		font-weight: 400;
		font-variant-numeric: tabular-nums;
		color: var(--lg-ink);
	}
	.lg-lines .sum {
		color: var(--lg-ink);
	}
	.lg-lines .sum :is(span, b) {
		font-weight: 600;
	}

	/* ---------- The two cards ---------- */
	.us-hosts,
	.us-trig {
		margin-top: 0.75rem;
		padding: 0.625rem 0.75rem 0.375rem;
	}
	:is(.us-hosts, .us-trig) ul {
		margin: 0.25rem 0 0;
		padding: 0;
		list-style: none;
	}
	:is(.us-hosts, .us-trig) li {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		padding: 0.4rem 0;
	}
	:is(.us-hosts, .us-trig) li + li {
		border-top: 1px solid var(--us-line-2);
	}
	.us-hi {
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		border: 1px solid var(--us-line);
		border-radius: 7px;
		background: var(--us-field);
		color: var(--us-ink-2);
	}
	.us-hn {
		display: flex;
		flex-direction: column;
		min-width: 0;
		margin-right: auto;
		line-height: 1.0625rem;
	}
	.us-hn b {
		font-weight: 500;
	}
	.us-hn .us-dim {
		overflow: hidden;
		font-size: 0.71875rem;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.us-phone {
		display: none;
	}

	@media (min-width: 720px) {
		.us {
			display: grid;
			grid-template-columns: repeat(2, minmax(0, 1fr));
			column-gap: 0.75rem;
		}
		.us > .us-win {
			grid-column: 1 / -1;
			grid-template-columns: minmax(0, 1fr) minmax(0, 0.8fr);
		}
		.us-prev {
			border-top: 0;
			border-left: 1px solid var(--us-line-2);
		}
		.lg-lines {
			display: block;
		}
	}

	/* ---------- From 1024px: one layered composition ----------

	   The window stands inset on the stage. Hosts hangs off its left edge
	   over the sidebar's empty foot; Triggers hangs off its right edge
	   over the preview's, under the invoice. */
	@media (min-width: 1024px) {
		.us {
			display: block;
			height: 35.5rem;
		}
		.us > .us-win {
			position: absolute;
			top: 1.25rem;
			left: 5.5rem;
			right: 1.5rem;
			height: 37rem;
			grid-template-columns: 12rem minmax(0, 1.2fr) minmax(0, 1fr);
		}
		.us-side {
			display: flex;
			flex-direction: column;
			gap: 0.75rem;
			min-width: 0;
			padding: 0 0.5rem;
			border-right: 1px solid var(--us-line-2);
		}
		.us-brand {
			display: flex;
			align-items: center;
			gap: 0.5rem;
			height: 2.75rem;
			padding: 0 0.375rem;
			font-weight: 600;
		}
		.us-brand .mother {
			fill: var(--us-ink);
		}
		.us-brand .daughter {
			fill: var(--hk-accent);
		}
		.us-mach-n {
			display: flex;
			align-items: center;
			gap: 0.35rem;
			padding: 0 0.375rem 0.125rem;
			font-size: 0.78125rem;
			font-weight: 500;
			color: var(--us-ink-2);
		}
		.us-mach-n em {
			margin-left: auto;
			font-size: 0.71875rem;
			font-style: normal;
			font-weight: 400;
		}
		.us-mach.frozen .us-mach-n {
			color: var(--us-ice);
		}
		.us-th {
			display: flex;
			align-items: center;
			gap: 0.45rem;
			height: 1.75rem;
			padding: 0 0.375rem;
			border-radius: 7px;
			font-size: 0.78125rem;
			color: var(--us-ink-2);
		}
		.us-th.on {
			background: var(--us-field);
			color: var(--us-ink);
		}
		.us-th-t {
			flex: 1;
			min-width: 0;
			overflow: hidden;
			text-overflow: ellipsis;
			white-space: nowrap;
		}
		.us-th-at {
			font-size: 0.6875rem;
			font-variant-numeric: tabular-nums;
			color: var(--us-ink-3);
		}
		.us-mach.frozen .us-th {
			color: var(--us-ink-3);
		}
		.us-bar-r {
			display: flex;
		}
		.us-body > .us-origin {
			display: none;
		}
		.us-body {
			gap: 0.6875rem;
			padding: 0.875rem 1rem;
		}
		.us-prev {
			border-top: 0;
		}

		.us-hosts,
		.us-trig {
			position: absolute;
			z-index: 2;
			margin: 0;
		}
		.us-hosts {
			left: 0;
			bottom: 2.5rem;
			width: 17rem;
		}
		.us-trig {
			right: 0;
			bottom: 2rem;
			width: 17rem;
		}
	}

	/* ---------- From 1200px: the phone, holding the same thread ----------

	   It overlaps the window's right edge from under the browser bar. The
	   preview's left 15rem stay clear of it: the app's name and tabs, the
	   total and the pay button. Triggers moves in beside it, across the
	   foot of the thread and the preview. */
	@media (min-width: 1200px) {
		.us > .us-win {
			right: 7.5rem;
			grid-template-columns: 12rem minmax(0, 1.03fr) minmax(0, 1fr);
		}
		.us-trig {
			right: 16.25rem;
			bottom: 1.75rem;
		}
		.us-phone {
			position: absolute;
			z-index: 3;
			top: 4.5rem;
			right: 0;
			display: block;
			width: 14.5rem;
			padding: 0.4375rem;
			border: 1px solid var(--us-line);
			border-radius: 2.25rem;
			background: var(--us-card);
			box-shadow:
				inset 0 1px 0 var(--us-rim),
				var(--us-shadow-pop);
		}
		.us-phone-in {
			height: 24.5rem;
			overflow: hidden;
			border-radius: 1.8125rem;
			box-shadow: none;
		}
		.us-phone-st {
			display: flex;
			align-items: center;
			justify-content: space-between;
			height: 1.875rem;
			padding: 0 1.125rem 0 1.25rem;
			font-size: 0.71875rem;
		}
		.us-phone-st b {
			font-weight: 600;
		}
		.us-phone-st i {
			width: 3.25rem;
			height: 0.9375rem;
			margin-right: auto;
			margin-left: 1.5rem;
			border-radius: 999px;
			background: #09090b;
		}
		.us-phone-h {
			display: flex;
			align-items: center;
			gap: 0.45rem;
			height: 2.25rem;
			padding: 0 0.875rem;
			border-bottom: 1px solid var(--us-line-2);
			font-size: 0.78125rem;
		}
		.us-phone-h b {
			font-weight: 600;
		}
		.us-phone-b {
			gap: 0.625rem;
			padding: 0.75rem;
		}
		.us-phone-b .us-say {
			font-size: 0.78125rem;
			line-height: 1.25rem;
		}
		.us-phone-b .us-ran {
			flex-wrap: wrap;
		}
	}
</style>
