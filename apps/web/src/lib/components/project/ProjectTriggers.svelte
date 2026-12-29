<!--
  A project's triggers, on its Triggers tab (DECISIONS I-1248..I-1262,
  I-1360, I-1906): every way the outside reaches the machine. Add trigger
  opens in a Dialog over the list.
-->
<script lang="ts">
	import { focusAfterRender } from '$lib/focus';
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { listTriggers, listWebhooks } from '$lib/api/client';
	import TriggerForm, { type Saved } from './TriggerForm.svelte';
	import { toastApiError, PollFailure, PollGroup } from '$lib/api/toast';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import { pollWhileVisible } from '$lib/poll';
	import { ageShort, dateTime } from '$lib/format';
	import {
		nextFire,
		resultWord,
		stateDot,
		statusWord,
		zoneNote,
		lastDeliveryStatus
	} from '$lib/triggers';
	import type { Project, Trigger, WebhookRoute } from '$lib/api/types';

	let { project }: { project: Project } = $props();
	const projectId = $derived(project.id);

	let triggers = $state<Trigger[] | undefined>(undefined);
	let routes = $state<WebhookRoute[] | undefined>(undefined);
	const forwards = $derived((routes ?? []).filter((r) => !r.trigger));
	type Row = { key: string; name: string; trigger?: Trigger; route?: WebhookRoute };
	const rows = $derived.by(() => {
		if (!triggers) return undefined;
		return [
			...triggers.map((t) => ({ key: `t-${t.trigger_id}`, name: t.name, trigger: t })),
			...forwards.map((r) => ({ key: `r-${r.route_id}`, name: r.name, route: r }))
		] as Row[];
	});
	let loadFailed = $state(false);
	let loadError = $state<string | undefined>(undefined);
	let adding = $state(false);

	const pollFailures = new PollGroup();
	const failure = new PollFailure('Could not load the triggers.', pollFailures);

	async function load(quiet = false) {
		try {
			[triggers, routes] = await Promise.all([listTriggers(projectId), listWebhooks(projectId)]);
			loadFailed = false;
			failure.ok();
		} catch (err) {
			if (triggers === undefined) {
				loadFailed = true;
				loadError = loadErrorText(err, 'Could not load the triggers.');
			} else if (quiet) {
				failure.fail(err);
			} else {
				toastApiError(err, 'Could not load the triggers.');
			}
		}
	}

	onMount(() => {
		void load();
		return pollWhileVisible(() => load(true));
	});

	function closeForm() {
		adding = false;
		void focusAfterRender('trigger-add-open');
	}

	async function onSaved(saved: Saved) {
		adding = false;
		const name = saved.kind === 'trigger' ? saved.trigger.name : saved.route.name;
		toast.success(`${name} added.`);
		await goto(resolve('/projects/[id]/triggers/[name]', { id: projectId, name }));
	}

	const scheduled = $derived((triggers ?? []).some((t) => t.kind === 'schedule'));

	function lastStatus(t: Trigger): number | undefined {
		if (
			t.kind !== 'route' ||
			!t.last_run ||
			!['failed', 'timeout', 'skipped'].includes(t.last_run.state)
		)
			return undefined;
		return (routes ?? []).find((r) => r.trigger === t.name)?.last_delivery?.status;
	}

	function fires(row: Row): string {
		if (row.route) return 'Webhook';
		const t = row.trigger!;
		return t.kind === 'route' ? 'Webhook' : (t.spec ?? '');
	}
</script>

<section class="hk-section triggers-section" id="triggers" aria-labelledby="triggers-title">
	<!-- The tab already says Triggers, so the list keeps its heading for
	     screen readers. Add trigger opens the form here, in the list's
	     place, as production does (owner, round 3). -->
	{#if adding}
		<div class="hk-col-form">
			<div class="hk-section-head">
				<h2 id="triggers-title" class="hk-h2-app">Add a trigger</h2>
			</div>
			<TriggerForm {project} onsaved={onSaved} oncancel={closeForm} />
		</div>
	{:else}
		<h2 id="triggers-title" class="hk-sr">Triggers</h2>

		<LoadState
			status={triggers !== undefined ? 'ready' : loadFailed ? 'failed' : 'loading'}
			onretry={() => load()}
			error={loadError}
			shape="rows"
		>
			{#if rows && rows.length === 0}
				<div class="hk-empty-row">
					<div class="empty-copy">
						<h3 class="hk-empty-title">No triggers</h3>
						<span>Start an agent from a webhook or schedule, or forward a webhook to your app.</span
						>
					</div>
					<button
						type="button"
						id="trigger-add-open"
						class="hk-btn hk-btn-sm"
						onclick={() => (adding = true)}>Add trigger</button
					>
				</div>
			{:else if rows}
				<div class="toolbar">
					<span class="head-count">{rows.length} {rows.length === 1 ? 'trigger' : 'triggers'}</span>
					<button
						type="button"
						id="trigger-add-open"
						class="hk-btn hk-btn-sm"
						onclick={() => (adding = true)}>Add trigger</button
					>
				</div>

				<div class="hk-table-wrap">
					<table class="hk-table hk-table--hover ttable" aria-labelledby="triggers-title">
						<thead>
							<tr>
								<th scope="col">Name</th>
								<th scope="col" class="c-fires">Fires on</th>
								{#if triggers?.length}<th scope="col" class="c-mode">Runs as</th>{/if}
								<th scope="col" class="c-status">Status</th>
								<th scope="col" class="c-last">Last run</th>
								{#if scheduled}<th scope="col" class="c-next">Next run</th>{/if}
								<th scope="col" class="c-go"><span class="hk-sr">Open</span></th>
							</tr>
						</thead>
						<tbody>
							{#each rows as row (row.key)}
								{@const t = row.trigger}
								{@const r = row.route}
								{@const on = t ? t.enabled : true}
								<tr data-testid={`trigger-row-${row.name}`}>
									<td class="c-name">
										<a
											class="tlink"
											href={resolve('/projects/[id]/triggers/[name]', {
												id: projectId,
												name: row.name
											})}>{row.name}</a
										>
										<span class="sub">
											{fires(row)}{#if zoneNote(t)}<span class="muted zone">{zoneNote(t)}</span
												>{/if}{#if r}<span class="muted zone">to your app</span
												>{/if}{#if t && !t.enabled}<span class="zone">Off</span>{/if}
										</span>
									</td>
									<td class="c-fires">
										{fires(row)}{#if zoneNote(t)}<span class="muted zone">{zoneNote(t)}</span
											>{/if}{#if r}<span class="muted zone">to your app</span>{/if}
									</td>
									{#if triggers?.length}
										<td class="c-mode"
											>{t ? (t.headless ? 'Background' : 'Workspace thread') : ''}</td
										>
									{/if}
									<td class="c-status">
										<span class="status-chip" class:status-chip--on={on}>
											<span class="hk-dot {on ? 'hk-dot--on' : 'hk-dot--idle'}" aria-hidden="true"
											></span>{t ? statusWord(t) : 'On'}
										</span>
									</td>
									<td class="c-last">
										{#if t}
											{@const code = lastStatus(t)}
											<span class="last-inline">
												<span class={stateDot(t.last_run?.state)}></span>
												<span>{resultWord(t.last_run?.state)}</span>{#if code}<span
														class="muted sep">·</span
													><span>{code}</span>{/if}{#if t.last_run}<span
														class="muted sep"
														aria-hidden="true">·</span
													><span class="muted when" title={dateTime(t.last_run.created_at)}
														>{ageShort(t.last_run.created_at)}</span
													>{/if}
											</span>
										{:else if r}
											{#if r.last_delivery}
												<span class="last-inline">
													<span
														class={r.last_delivery.status < 300
															? 'hk-dot hk-dot--ok'
															: 'hk-dot hk-dot--err'}
													></span>
													<span>{lastDeliveryStatus(r)}</span>
													<span class="muted" title={dateTime(r.last_delivery.at)}
														>{ageShort(r.last_delivery.at)}</span
													>
												</span>
											{:else}
												<span class="last-inline"><span class="hk-dot"></span>No delivery yet</span>
											{/if}
										{/if}
									</td>
									{#if scheduled}<td class="c-next">{t ? nextFire(t) : ''}</td>{/if}
									<td class="c-go" aria-hidden="true">
										<svg viewBox="0 0 16 16" width="16" height="16" fill="none"
											><path
												d="M6 4l4 4-4 4"
												stroke="currentColor"
												stroke-width="1.4"
												stroke-linecap="round"
												stroke-linejoin="round"
											/></svg
										>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</LoadState>
	{/if}
</section>

<style>
	.triggers-section {
		margin-top: 0;
	}
	.toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin-bottom: 0.625rem;
	}
	.head-count {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.empty-copy {
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
	}
	.c-name {
		font-weight: 500;
	}
	.ttable tbody tr {
		position: relative;
	}
	.tlink {
		color: inherit;
		text-decoration: none;
	}
	.tlink::after {
		content: '';
		position: absolute;
		inset: 0;
	}
	.tlink:hover {
		text-decoration: underline;
		text-underline-offset: 3px;
	}
	.tlink:focus-visible {
		outline: none;
	}
	.tlink:focus-visible::after {
		outline: 2px solid var(--hk-ring);
		outline-offset: -2px;
		border-radius: var(--hk-radius-sm);
	}
	.sub {
		display: none;
		font-size: 0.75rem;
		font-weight: 400;
		color: var(--hk-text-3);
	}
	.muted {
		color: var(--hk-text-3);
	}
	.zone {
		margin-left: 0.375rem;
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
	.last-inline {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-variant-numeric: tabular-nums;
	}
	.c-go {
		width: 2rem;
		text-align: right;
		color: var(--hk-text-3);
	}
	.c-go svg {
		display: inline-block;
		vertical-align: -0.1875rem;
	}
	.c-mode,
	.c-status,
	.c-last,
	.c-next {
		white-space: nowrap;
	}
	@media (max-width: 767.98px) {
		.c-fires,
		.c-mode,
		.c-next {
			display: none;
		}
		.sub {
			display: block;
		}
	}
	.sub .zone:not(.muted) {
		color: var(--hk-text-2);
	}
	@media (max-width: 479.98px) {
		.c-status {
			display: none;
		}
	}
</style>
