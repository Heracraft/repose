<!--
  One trigger's page (DECISIONS I-1906): header with status chip, clean action
  hierarchy (Send test event / Start a run, Edit -> Dialog, and ⋯ overflow
  menu for Disable/Enable, Rotate URL, Remove), ConfirmDialog for Rotate and
  Remove, single-line URL box, multi-line curl, actionable no_agent diagnostic,
  settings grid, and expandable runs history.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { agentName } from '$lib/agents';
	import {
		deleteTrigger,
		deleteWebhook,
		fireTrigger,
		getWebhook,
		listTriggerRuns,
		listTriggers,
		listWebhooks,
		putTrigger,
		rotateWebhook
	} from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	import CopyButton from '$lib/hk/CopyButton.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import TriggerForm from './TriggerForm.svelte';
	import { httpStatus } from './httpStatus';
	import { agentLink } from '$lib/agent-link';
	import { pollWhileVisible } from '$lib/poll';
	import { ageShort, bytes, dateTime } from '$lib/format';
	import {
		eventFiles,
		runFolder,
		eventNote,
		maskedURL,
		nextFire,
		pausedMeans,
		reasonSentence,
		resultWord,
		sourceWord,
		stateDot,
		statusWord,
		took
	} from '$lib/triggers';
	import type { Project, Trigger, TriggerRun, WebhookDelivery, WebhookRoute } from '$lib/api/types';

	let { project, name }: { project: Project; name: string } = $props();
	const projectId = $derived(project.id);

	let t = $state<Trigger | undefined>(undefined);
	let fwd = $state<WebhookRoute | undefined>(undefined);
	let route = $state<WebhookRoute | undefined>(undefined);
	let runs = $state<TriggerRun[] | undefined>(undefined);
	let deliveries = $state<WebhookDelivery[] | undefined>(undefined);
	let gone = $state(false);
	let loadFailed = $state(false);
	let loadError = $state<string | undefined>(undefined);

	let editing = $state(false);
	let confirming = $state<'remove' | 'rotate' | undefined>(undefined);
	let busy = $state<string | undefined>(undefined);
	let openRun = $state<string | undefined>(undefined);
	let menuOpen = $state(false);
	let menuWrap: HTMLElement | undefined = $state();
	const menuId = $props.id();

	const agent = $derived(agentName(t?.agent || project.agent_default || 'claude'));
	const url = $derived(t?.route?.url ?? fwd?.url ?? '');

	async function load(quiet = false) {
		try {
			const [ts, rs] = await Promise.all([listTriggers(projectId), listWebhooks(projectId)]);
			t = ts.find((x) => x.name === name);
			fwd = t ? undefined : rs.find((r) => r.name === name && !r.trigger);
			route = t?.route ? rs.find((r) => r.name === t!.route!.name) : undefined;
			gone = !t && !fwd;
			if (t) runs = await listTriggerRuns(projectId, name);
			if (fwd) deliveries = (await getWebhook(projectId, name)).deliveries ?? [];
			loadFailed = false;
		} catch (err) {
			if (t === undefined && fwd === undefined) {
				loadFailed = true;
				loadError = loadErrorText(err, `Could not load ${name}.`);
			} else if (!quiet) {
				toastApiError(err, `Could not load ${name}.`);
			}
		}
	}

	onMount(() => {
		void load();
		return pollWhileVisible(() => load(true));
	});

	async function act(what: string, f: () => Promise<unknown>, fail: string) {
		busy = what;
		try {
			await f();
			await load();
		} catch (err) {
			toastApiError(err, fail);
		} finally {
			busy = undefined;
		}
	}

	const toggle = () => {
		menuOpen = false;
		return act(
			'toggle',
			() => putTrigger(projectId, { name, enabled: !t!.enabled }),
			`Could not ${t?.enabled ? 'disable' : 'enable'} ${name}.`
		);
	};

	const runNow = () =>
		act(
			'run',
			async () => {
				const run = await fireTrigger(projectId, name);
				openRun = run.run_id;
			},
			`Could not run ${name}.`
		);

	function eventRun(r: TriggerRun): string | undefined {
		if (r.duplicate_of) return r.duplicate_of;
		if (r.payload_kept && r.payload_bytes > 0) return r.run_id;
		return undefined;
	}

	const replay = (r: TriggerRun, dryRun = false) =>
		act(
			`${dryRun ? 'dry' : 'replay'}-${r.run_id}`,
			async () => {
				const run = await fireTrigger(projectId, name, { payloadRun: eventRun(r), dryRun });
				openRun = run.run_id;
			},
			dryRun ? 'Could not test the gate.' : 'Could not replay the event.'
		);

	async function sendTest() {
		busy = 'test';
		try {
			await fetch(url, {
				method: 'POST',
				mode: 'no-cors',
				headers: { 'Content-Type': 'text/plain' },
				body: '{"test": true}'
			});
			toast.success('You sent a test event. Find its run under Runs.');
			setTimeout(() => void load(true), 1500);
		} catch {
			toast.error(`Could not reach ${name}'s URL.`);
		} finally {
			busy = undefined;
		}
	}

	async function remove() {
		busy = 'remove';
		try {
			if (t) await deleteTrigger(projectId, name);
			else await deleteWebhook(projectId, name);
			confirming = undefined;
			toast.success(`${name} removed.`);
			await goto(resolve('/projects/[id]/triggers', { id: projectId }));
		} catch (err) {
			toastApiError(err, `Could not remove ${name}.`);
		} finally {
			busy = undefined;
		}
	}

	async function rotate() {
		const routeName = t?.route?.name ?? fwd?.name;
		if (!routeName) return;
		busy = 'rotate';
		try {
			const rotated = await rotateWebhook(projectId, routeName);
			confirming = undefined;
			await load();
			const copied = await navigator.clipboard.writeText(rotated.url).then(
				() => true,
				() => false
			);
			toast.success(
				copied
					? 'You have the new URL on your clipboard. Paste it into the provider.'
					: 'You have a new URL. Copy it and paste it into the provider.'
			);
		} catch (err) {
			toastApiError(err, `Could not rotate ${name}'s URL.`);
		} finally {
			busy = undefined;
		}
	}

	function runById(id?: string): TriggerRun | undefined {
		return id ? runs?.find((r) => r.run_id === id) : undefined;
	}

	function why(r: TriggerRun): string {
		if (r.reason === 'duplicate') {
			const first = runById(r.duplicate_of);
			const base = first
				? `Same event as the run ${ageShort(first.created_at)}`
				: 'Same event as an earlier run';
			return r.skips && r.skips > 1 ? `${base} (${r.skips} deliveries)` : base;
		}
		if (r.reason === 'no_agent' && !r.summary) {
			return `${agent} is not installed on ${project.slug}`;
		}
		const reason = reasonSentence(r.reason);
		const said = r.summary || (reason ? reason.charAt(0).toUpperCase() + reason.slice(1) : '');
		return r.skips && r.skips > 1 ? `${said} (${r.skips} events)` : said;
	}

	function whileStopped(x: { allow_start: boolean; stop_after?: boolean }, noun: string): string {
		if (!x.allow_start) return `Skips the ${noun}`;
		return x.stop_after ? 'Starts the machine and stops it after the run' : 'Starts the machine';
	}

	function minutes(s: number): string {
		const m = Math.round(s / 60);
		return m === 1 ? '1 minute' : `${m} minutes`;
	}

	function target(r: WebhookRoute): string {
		return `:${r.port}${r.path === '/' ? '/' : r.path}`;
	}

	const sample = $derived(eventFiles(name, 'RUN'));
	const curlDisplay = (u: string) =>
		`curl -X POST '${u}' \\\n  -H 'Content-Type: application/json' \\\n  -d '{"test": true}'`;
	const curlCopy = (u: string) =>
		`curl -X POST '${u}' -H 'Content-Type: application/json' -d '{"test": true}'`;
</script>

<svelte:window
	onpointerdown={(e) => {
		if (menuOpen && menuWrap && !menuWrap.contains(e.target as Node)) menuOpen = false;
	}}
	onkeydown={(e) => {
		if (menuOpen && e.key === 'Escape') menuOpen = false;
	}}
/>

<section class="hk-section td-section" aria-labelledby="trigger-title">
	<p class="crumbs"><a href={resolve('/projects/[id]/triggers', { id: projectId })}>Triggers</a></p>

	<LoadState
		status={t || fwd || gone ? 'ready' : loadFailed ? 'failed' : 'loading'}
		onretry={() => load()}
		error={loadError}
		shape="rows"
	>
		{#if gone}
			<div class="hk-empty-row" data-testid="trigger-gone">
				<h3 class="hk-empty-title">There is no trigger named {name}.</h3>
				<a class="hk-link" href={resolve('/projects/[id]/triggers', { id: projectId })}
					>All triggers</a
				>
			</div>
		{:else if editing && (t || fwd)}
			<!-- Edit opens the form here, in the trigger's place, as
			     production does (owner, round 3). -->
			<div class="hk-col-form">
				<div class="hk-section-head">
					<h2 id="trigger-title" class="hk-h2-app">Edit {name}</h2>
				</div>
				<TriggerForm
					{project}
					trigger={t}
					route={fwd}
					onsaved={async () => {
						editing = false;
						toast.success(`${name} saved.`);
						await load();
					}}
					oncancel={() => (editing = false)}
				/>
			</div>
		{:else if t || fwd}
			{@const isOn = t ? t.enabled : true}
			<div class="head">
				<div class="title">
					<h2 id="trigger-title" class="hk-h2-app">{name}</h2>
					<span class="status-chip" class:status-chip--on={isOn} data-testid="trigger-status">
						<span class="hk-dot {isOn ? 'hk-dot--on' : 'hk-dot--idle'}" aria-hidden="true"></span>
						{t ? statusWord(t) : 'On'}
					</span>
				</div>
				<div class="actions">
					{#if t?.kind === 'schedule'}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							disabled={busy === 'run'}
							onclick={runNow}>{busy === 'run' ? 'Starting…' : 'Start a run'}</button
						>
					{:else if t?.kind === 'route' && url}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							disabled={busy === 'test'}
							onclick={sendTest}>{busy === 'test' ? 'Sending…' : 'Send test event'}</button
						>
					{/if}
					<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={() => (editing = true)}
						>Edit</button
					>
					<div class="more-wrap" bind:this={menuWrap}>
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm more-trigger"
							aria-label="More actions for {name}"
							aria-expanded={menuOpen}
							aria-controls={menuId}
							onclick={() => (menuOpen = !menuOpen)}
						>
							<svg
								viewBox="0 0 16 16"
								width="16"
								height="16"
								fill="currentColor"
								aria-hidden="true"
							>
								<circle cx="3.5" cy="8" r="1.25" />
								<circle cx="8" cy="8" r="1.25" />
								<circle cx="12.5" cy="8" r="1.25" />
							</svg>
						</button>
						{#if menuOpen}
							<div id={menuId} class="more-menu" role="menu">
								{#if t}
									<button
										type="button"
										class="more-item"
										role="menuitem"
										disabled={busy === 'toggle'}
										onclick={toggle}>{t.enabled ? 'Disable' : 'Enable'}</button
									>
								{/if}
								{#if url}
									<button
										type="button"
										class="more-item"
										role="menuitem"
										onclick={() => {
											menuOpen = false;
											confirming = 'rotate';
										}}>Rotate URL…</button
									>
								{/if}
								{#if t || url}
									<div class="more-sep" role="separator"></div>
								{/if}
								<button
									type="button"
									class="more-item more-item--danger"
									role="menuitem"
									onclick={() => {
										menuOpen = false;
										confirming = 'remove';
									}}>Remove…</button
								>
							</div>
						{/if}
					</div>
				</div>
			</div>

			{#if t?.kind !== 'route'}
				<p class="lede">
					{#if t}
						You get a {agent} run on the schedule below, with your prompt.
					{:else if fwd}
						You get each delivery forwarded to your app on <span class="hk-mono">{target(fwd)}</span
						>.
					{/if}
				</p>
			{/if}

			{#if t && !t.enabled}
				<div class="hk-banner hk-banner--info" role="status" data-testid="trigger-paused">
					<p>Trigger disabled. {pausedMeans(t)}</p>
				</div>
			{/if}

			<dl class="hk-facts facts">
				{#if url}
					<div>
						<dt>Last delivery</dt>
						<dd data-testid="last-delivery">
							{#if (route ?? fwd)?.last_delivery}
								{@const d = (route ?? fwd)!.last_delivery!}
								{@const failedRun =
									t?.last_run &&
									['failed', 'timeout', 'skipped'].includes(t.last_run.state) &&
									Math.abs(Date.parse(t.last_run.created_at) - Date.parse(d.at)) < 120_000
										? t.last_run
										: undefined}
								<span class="ld-line">
									<span class={d.status < 300 ? 'hk-dot hk-dot--ok' : 'hk-dot hk-dot--err'}></span>
									<span class="ld-code"
										>{httpStatus(
											d.status
										)}{#if d.outcome !== 'delivered' && d.outcome !== 'woke'}&nbsp;{d.outcome}{/if}</span
									>
									<span class="muted" aria-hidden="true">·</span>
									<span class="muted num" title={dateTime(d.at)}>{ageShort(d.at)}</span>
									{#if t}
										<a class="hk-link ld-link" href="#runs">See run</a>
									{/if}
								</span>
								{#if failedRun?.reason === 'no_agent'}
									<span class="ld-why">
										{agent} is not installed on {project.slug}. Install it on the machine or pick
										another agent in
										<button
											type="button"
											class="hk-link inline-btn"
											onclick={() => (editing = true)}>Edit</button
										>.
									</span>
								{:else if failedRun && reasonSentence(failedRun.reason)}
									{@const r = reasonSentence(failedRun.reason)}
									<span class="ld-why">{r.charAt(0).toUpperCase() + r.slice(1)}.</span>
								{/if}
							{:else}
								<span class="muted">None</span>
							{/if}
						</dd>
					</div>
					<div>
						<dt>URL</dt>
						<dd>
							<div class="url-box">
								<code class="url-text" title={maskedURL(url)}>{maskedURL(url)}</code>
								<CopyButton
									text={url}
									label="Copy"
									ariaLabel="Copy {name}'s URL"
									tone="page"
									size="sm"
								/>
							</div>
						</dd>
					</div>
					<div>
						<dt>Test it</dt>
						<dd class="curl-box">
							<CodeCopy
								command={curlDisplay(maskedURL(url))}
								copy={curlCopy(url)}
								what="the test command"
							/>
						</dd>
					</div>
				{/if}
				{#if t?.kind === 'schedule'}
					<div>
						<dt>Schedule</dt>
						<dd><span class="hk-mono">{t.spec}</span> <span class="muted">{t.zone}</span></dd>
					</div>
					<div>
						<dt>Next run</dt>
						<dd>{nextFire(t) || (t.enabled ? '' : 'None while disabled')}</dd>
					</div>
				{/if}
				{#if t}
					<div>
						<dt>Agent</dt>
						<dd>
							{agent}, in {t.workdir === 'checkout' ? 'the project checkout' : t.workdir}
						</dd>
					</div>
					<div>
						<dt>Prompt</dt>
						<dd class="hk-mono">{t.prompt_path}</dd>
					</div>
					<div>
						<dt>The agent gets</dt>
						<dd>
							{#if t.kind === 'route'}
								Your prompt, then this line:
								<blockquote class="note" data-testid="event-note">
									{eventNote(sample.payload, sample.headers)}
								</blockquote>
							{:else}
								Your prompt.
							{/if}
						</dd>
					</div>
				{/if}
			</dl>

			{#if t}
				<h2 class="hk-h2-app sub-h">Settings</h2>
				<dl class="hk-facts hk-facts--row settings">
					{#if t.kind === 'route'}
						<div class="wide">
							<dt>Duplicates</dt>
							<dd>
								{#if t.dedupe}
									{@const [kind, field] = t.dedupe.split(':', 2)}
									Skips an event if its {#if kind === 'json'}body's
										<span class="nw">{field}</span> field{:else}<span class="nw">{field}</span>
										header{/if} repeats within 24 hours
								{:else}
									Starts a run for every delivery
								{/if}
							</dd>
						</div>
						<div>
							<dt>Gate</dt>
							<dd>
								{#if t.gate}<span class="hk-mono">{t.gate}</span>{:else}None{/if}
							</dd>
						</div>
					{:else}
						<div>
							<dt>Missed runs</dt>
							<dd>
								{t.catch_up ? 'Runs one missed run when the machine comes back' : 'Skips them'}
							</dd>
						</div>
					{/if}
					<div>
						<dt>Machine stopped</dt>
						<dd>{whileStopped(t, t.kind === 'route' ? 'delivery' : 'run')}</dd>
					</div>
					<div>
						<dt>Time limit</dt>
						<dd>{minutes(t.timeout_s)}</dd>
					</div>
					<div>
						<dt>At once</dt>
						<dd>{t.concurrency === 1 ? 'One run at a time' : `Up to ${t.concurrency} runs`}</dd>
					</div>
					<div>
						<dt>Headless</dt>
						<dd>{t.headless ? 'Yes, the run ends when the agent exits' : 'No'}</dd>
					</div>
					<div>
						<dt>Notifies you</dt>
						<dd>{t.notify === 'failed' ? 'When a run fails' : 'No'}</dd>
					</div>
				</dl>
			{:else if fwd}
				<h2 class="hk-h2-app sub-h">Settings</h2>
				<dl class="hk-facts hk-facts--row settings">
					<div>
						<dt>Machine stopped</dt>
						<dd>{whileStopped(fwd, 'delivery')}</dd>
					</div>
				</dl>
			{/if}
		{/if}
	</LoadState>
</section>

{#if t && !editing}
	<section class="hk-section" id="runs" aria-labelledby="runs-title">
		<div class="hk-section-head">
			<h2 id="runs-title" class="hk-h2-app">Runs</h2>
		</div>
		{#if runs === undefined}
			<p class="muted">Loading…</p>
		{:else if runs.length === 0}
			<div class="hk-empty-row">
				<h3 class="hk-empty-title">No runs</h3>
				<span>
					{t.kind === 'route'
						? 'Send an event to its URL to start one.'
						: `First run ${nextFire(t) || 'after you enable it'}`}
				</span>
			</div>
		{:else}
			<div class="hk-table-wrap">
				<table class="hk-table rtable" aria-labelledby="runs-title">
					<thead>
						<tr>
							<th scope="col">Result</th>
							<th scope="col" class="c-src">Started by</th>
							<th scope="col" class="c-when">When</th>
							<th scope="col" class="c-took">Took</th>
							<th scope="col" class="c-act"><span class="hk-sr">Details</span></th>
						</tr>
					</thead>
					<tbody>
						{#each runs as r (r.run_id)}
							{@const open = openRun === r.run_id}
							{@const ev = eventRun(r)}
							<tr id={`run-${r.run_id}`} class:open data-testid="run-row">
								<td class="c-result">
									<span class="state"
										><span class={stateDot(r.state)}></span>{resultWord(r.state)}</span
									>
									{#if why(r)}<span class="why">{why(r)}</span>{/if}
								</td>
								<td class="c-src">{sourceWord(r)}</td>
								<td class="c-when num" title={dateTime(r.created_at)}>{ageShort(r.created_at)}</td>
								<td class="c-took num">{took(r)}</td>
								<td class="c-act">
									<button
										type="button"
										class="hk-btn-ghost hk-btn-sm"
										aria-expanded={open}
										aria-controls={`run-detail-${r.run_id}`}
										onclick={() => (openRun = open ? undefined : r.run_id)}
										>{open ? 'Hide' : 'Details'}</button
									>
								</td>
							</tr>
							{#if open}
								{@const files = ev ? eventFiles(name, ev) : undefined}
								{@const link = agentLink(r.link ?? undefined)}
								<tr class="detail-row">
									<td colspan="5" id={`run-detail-${r.run_id}`}>
										<dl class="hk-facts facts run-facts">
											<div>
												<dt>Event</dt>
												<dd>
													{#if r.duplicate_of}
														The same event as
														<button
															type="button"
															class="hk-link linkbtn"
															onclick={() => (openRun = r.duplicate_of)}
															>the run {runById(r.duplicate_of)
																? ageShort(runById(r.duplicate_of)!.created_at)
																: 'before it'}</button
														>{#if r.dedupe_key}, matched on <span class="hk-mono"
																>{r.dedupe_key}</span
															>{/if}.
													{:else if r.payload_bytes > 0}
														{bytes(r.payload_bytes)}{r.payload_kept
															? ', kept in the machine'
															: ', not kept'}
													{:else}
														None
													{/if}
												</dd>
											</div>
											{#if files && (r.payload_kept || r.duplicate_of)}
												<div>
													<dt>Files</dt>
													<dd class="files">
														<span class="hk-mono">{files.payload}</span>
														<span class="hk-mono">{files.headers}</span>
													</dd>
												</div>
											{/if}
											{#if r.replay_of}
												<div>
													<dt>Event from</dt>
													<dd>
														<button
															type="button"
															class="hk-link linkbtn"
															onclick={() => (openRun = r.replay_of)}
															>the run {runById(r.replay_of)
																? ageShort(runById(r.replay_of)!.created_at)
																: 'it replays'}</button
														>
													</dd>
												</div>
											{/if}
											{#if r.window}
												<div>
													<dt>Window</dt>
													<dd>
														<CodeCopy
															command={`repose attach ${project.slug} -w ${r.window}`}
															what="the repose attach command"
														/>
													</dd>
												</div>
												<div>
													<dt>Files</dt>
													<dd>
														<span class="hk-mono" data-testid="run-folder"
															>{runFolder(name, r.run_id)}</span
														>
													</dd>
												</div>
											{/if}
											{#if link}
												<div>
													<dt>The agent's link</dt>
													<dd>
														<!-- eslint-disable svelte/no-navigation-without-resolve -- the agent's own address, checked by agentLink -->
														<a
															class="hk-link"
															href={link.href}
															target="_blank"
															rel="noopener noreferrer">{link.text}</a
														>
														<!-- eslint-enable svelte/no-navigation-without-resolve -->
													</dd>
												</div>
											{/if}
											{#if r.started_machine}
												<div>
													<dt>Machine</dt>
													<dd>Started by this run</dd>
												</div>
											{/if}
											<div>
												<dt>Run</dt>
												<dd class="hk-mono muted">{r.run_id}</dd>
											</div>
										</dl>
										{#if ev && t.kind === 'route'}
											<div class="run-actions">
												<button
													type="button"
													class="hk-btn-secondary hk-btn-sm"
													disabled={busy === `replay-${r.run_id}`}
													onclick={() => replay(r)}>Replay this event</button
												>
												{#if t.gate}
													<button
														type="button"
														class="hk-btn-ghost hk-btn-sm"
														disabled={busy === `dry-${r.run_id}`}
														onclick={() => replay(r, true)}>Test the gate</button
													>
												{/if}
											</div>
										{/if}
									</td>
								</tr>
							{/if}
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
	</section>
{/if}

{#if fwd && !editing}
	<section class="hk-section" aria-labelledby="deliveries-title">
		<div class="hk-section-head">
			<h2 id="deliveries-title" class="hk-h2-app">Deliveries</h2>
		</div>
		{#if deliveries === undefined}
			<p class="muted">Loading…</p>
		{:else if deliveries.length === 0}
			<div class="hk-empty-row"><h3 class="hk-empty-title">No deliveries yet</h3></div>
		{:else}
			<table class="hk-table rtable" aria-labelledby="deliveries-title" data-testid="deliveries">
				<thead>
					<tr>
						<th scope="col">Answer</th>
						<th scope="col" class="c-when">When</th>
						<th scope="col" class="c-took">Took</th>
					</tr>
				</thead>
				<tbody>
					{#each deliveries as d, i (`${d.at}-${i}`)}
						<tr>
							<td
								><span class={d.status < 300 ? 'hk-dot hk-dot--ok' : 'hk-dot hk-dot--err'}
								></span><span class="num">{d.status}</span>{#if d.outcome !== 'delivered'}<span
										class="muted"
									>
										{d.outcome}</span
									>{/if}</td
							>
							<td class="c-when num" title={dateTime(d.at)}>{ageShort(d.at)}</td>
							<td class="c-took num">{d.duration_ms} ms</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}
	</section>
{/if}

<ConfirmDialog
	open={confirming === 'rotate'}
	title={`Rotate ${name}'s URL?`}
	description="Providers that call the old URL get 410 for 30 days. You get the new URL on your clipboard."
	confirmLabel="Rotate URL"
	cancelLabel="Keep"
	busyLabel="Rotating…"
	busy={busy === 'rotate'}
	tone="danger"
	testid="confirm-rotate"
	onconfirm={() => void rotate()}
	onclose={() => (confirming = undefined)}
/>

<ConfirmDialog
	open={confirming === 'remove'}
	title={`Remove ${name}?`}
	description={`${url ? 'Its URL answers 410 for 30 days. ' : ''}${t ? 'Its prompt file stays on the machine.' : ''}`.trim() ||
		undefined}
	confirmLabel="Remove"
	cancelLabel="Keep"
	busyLabel="Removing…"
	busy={busy === 'remove'}
	tone="danger"
	testid="confirm-remove"
	onconfirm={() => void remove()}
	onclose={() => (confirming = undefined)}
/>

<style>
	.td-section {
		margin-top: 0;
	}
	.crumbs {
		margin: 0 0 0.5rem;
		font-size: 0.8125rem;
	}
	.crumbs a {
		color: var(--hk-text-3);
		text-decoration: none;
	}
	.crumbs a::before {
		content: '← ';
	}
	.crumbs a:hover {
		color: var(--hk-text);
	}
	.head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.625rem 1rem;
	}
	.title {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-width: 0;
	}
	.status-chip {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		height: 1.375rem;
		padding: 0 0.5rem;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface-2);
		font-size: 0.75rem;
		font-weight: 500;
		color: var(--hk-text-3);
	}
	.status-chip--on {
		color: var(--hk-text);
		border-color: var(--hk-border);
	}
	.actions {
		display: flex;
		align-items: center;
		gap: 0.375rem;
	}
	.more-wrap {
		position: relative;
	}
	.more-trigger {
		width: 2rem;
		padding: 0;
		color: var(--hk-text-2);
	}
	.more-menu {
		position: absolute;
		top: calc(100% + 0.375rem);
		right: 0;
		z-index: 30;
		min-width: 10.5rem;
		padding: 0.25rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
		background: var(--hk-surface);
		box-shadow: var(--hk-shadow-pop);
		display: flex;
		flex-direction: column;
	}
	.more-item {
		display: flex;
		align-items: center;
		width: 100%;
		height: 2rem;
		padding: 0 0.625rem;
		border: 0;
		border-radius: var(--hk-radius-xs);
		background: transparent;
		font: inherit;
		font-size: 0.8125rem;
		color: var(--hk-text);
		text-align: left;
		cursor: pointer;
	}
	.more-item:hover {
		background: var(--hk-hover);
	}
	.more-item--danger {
		color: var(--hk-err);
	}
	.more-sep {
		height: 1px;
		margin: 0.25rem 0;
		background: var(--hk-hairline);
	}

	.lede {
		margin: 0.375rem 0 1.25rem;
		font-size: 0.875rem;
		color: var(--hk-text-2);
		max-width: 44rem;
	}
	.hk-banner {
		margin-bottom: 1.25rem;
	}
	.facts dd :global(.hk-dot) {
		margin-right: 0.375rem;
	}
	.num {
		font-variant-numeric: tabular-nums;
	}
	/* Single-line URL box with clean truncation and inline Copy. */
	.url-box {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		width: min(100%, 46rem);
		padding: 0.375rem 0.4375rem 0.375rem 0.75rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
	}
	.url-text {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		color: var(--hk-text);
		background: transparent;
		padding: 0;
	}
	.facts :global(.code-copy) {
		width: min(100%, 46rem);
		max-width: none;
		align-items: flex-start;
	}
	/* Keep multi-line curl commands horizontally scrollable so trailing backslashes never wrap. */
	.curl-box :global(.line) {
		overflow-x: auto;
		white-space: pre;
		overflow-wrap: normal;
	}
	.settings {
		grid-template-columns: repeat(3, minmax(0, 1fr));
	}
	@media (max-width: 639.98px) {
		.settings {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.settings .wide {
			grid-column: 1 / -1;
		}
	}
	.nw {
		white-space: nowrap;
	}
	.muted {
		color: var(--hk-text-3);
	}
	.note {
		margin: 0.5rem 0 0;
		padding: 0.5rem 0.75rem;
		border-left: 2px solid var(--hk-border);
		color: var(--hk-text-2);
		font-size: 0.8125rem;
		max-width: 44rem;
	}
	.sub-h {
		margin: 2.25rem 0 0.875rem;
	}
	.ld-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		column-gap: 0.375rem;
	}
	.ld-code {
		font-weight: 500;
	}
	.facts dd .ld-line :global(.hk-dot) {
		margin-right: 0;
	}
	.ld-link {
		margin-left: 0.375rem;
		font-size: 0.8125rem;
	}
	.ld-why {
		display: block;
		margin-top: 0.25rem;
		font-size: 0.8125rem;
		line-height: 1.45;
		color: var(--hk-text-2);
	}
	.inline-btn {
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		cursor: pointer;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.ld-link {
			display: inline-flex;
			align-items: center;
			min-height: 2.75rem;
			margin-block: -0.75rem;
		}
	}
	.rtable .state {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 500;
		white-space: nowrap;
	}
	.why {
		display: block;
		margin-top: 0.125rem;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.c-src,
	.c-when,
	.c-took {
		white-space: nowrap;
		color: var(--hk-text-2);
	}
	.c-act {
		width: 1px;
		text-align: right;
	}
	.rtable tr.open > td {
		border-bottom: 0;
	}
	.detail-row > td {
		border-top: 0;
		padding-top: 0;
		padding-bottom: 1.25rem;
	}
	.run-facts {
		padding: 0.25rem 0 0 1rem;
		border-left: 2px solid var(--hk-hairline);
	}
	.files {
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
	}
	.linkbtn {
		all: unset;
		cursor: pointer;
		color: var(--hk-text);
		text-decoration: underline;
		text-underline-offset: 3px;
	}
	.linkbtn:focus-visible {
		outline: 2px solid var(--hk-ring);
		outline-offset: 2px;
	}
	.run-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin: 0.75rem 0 0 1rem;
	}
	@media (max-width: 639.98px) {
		.c-src,
		.c-took {
			display: none;
		}
	}
</style>
