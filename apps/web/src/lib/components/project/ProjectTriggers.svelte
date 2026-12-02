<!--
  A project's triggers, on its Triggers tab (DECISIONS I-1248..I-1262,
  I-1360, I-1906): every way the outside reaches the machine. A row is a
  trigger (a webhook or a schedule starts an agent with a prompt) or a
  webhook route that forwards to the app on a port in the machine
  (I-1360: one door, two receivers).

  The list is for reading, and a row opens the trigger's own page, where
  its URL, its settings, its runs and every action are (I-1906, after
  GitHub's workflows and Stripe's endpoints). A list with four buttons
  on every row read as four equal choices, and "Off" named the state the
  button would make rather than the one the trigger was in.

  Add opens the form in place of the list, so the form is the page and
  not a block under the last row.
-->
<script lang="ts">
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
	/** Routes no trigger owns: they forward to the app. */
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

	async function onSaved(saved: Saved) {
		adding = false;
		const name = saved.kind === 'trigger' ? saved.trigger.name : saved.route.name;
		toast.success(`${name} added.`);
		await goto(resolve('/projects/[id]/triggers/[name]', { id: projectId, name }));
	}

	/** What fires it, in the list's words. */
	function fires(row: Row): string {
		if (row.route) return 'Webhook';
		const t = row.trigger!;
		return t.kind === 'route' ? 'Webhook' : (t.spec ?? '');
	}
</script>

<section class="hk-section" id="triggers" aria-labelledby="triggers-title">
	<div class="hk-section-head">
		<h2 id="triggers-title" class="hk-h2-app">{adding ? 'Add a trigger' : 'Triggers'}</h2>
		{#if triggers && !adding}
			<button
				type="button"
				id="trigger-add-open"
				class="hk-btn-secondary hk-btn-sm"
				onclick={() => (adding = true)}>Add trigger</button
			>
		{/if}
	</div>

	{#if adding}
		<TriggerForm {project} onsaved={onSaved} oncancel={() => (adding = false)} />
	{:else}
		<LoadState
			status={triggers !== undefined ? 'ready' : loadFailed ? 'failed' : 'loading'}
			onretry={() => load()}
			error={loadError}
			shape="rows"
		>
			{#if rows && rows.length === 0}
				<div class="hk-empty-row">
					<h3 class="hk-empty-title">No triggers yet</h3>
					<span
						>A trigger starts an agent when a webhook arrives or at a time you choose, or hands the
						webhook to your app.</span
					>
				</div>
			{:else if rows}
				<div class="hk-table-wrap">
					<table class="hk-table hk-table--hover ttable" aria-labelledby="triggers-title">
						<thead>
							<tr>
								<th scope="col">Name</th>
								<th scope="col" class="c-fires">Fires on</th>
								<th scope="col" class="c-status">Status</th>
								<th scope="col" class="c-last">Last run</th>
								<th scope="col" class="c-next">Next run</th>
							</tr>
						</thead>
						<tbody>
							{#each rows as row (row.key)}
								{@const t = row.trigger}
								{@const r = row.route}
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
												>{/if}{#if t && !t.enabled}<span class="zone">Paused</span>{/if}
										</span>
									</td>
									<td class="c-fires">
										{fires(row)}{#if zoneNote(t)}<span class="muted zone">{zoneNote(t)}</span
											>{/if}{#if r}<span class="muted zone">to your app</span>{/if}
									</td>
									<td class="c-status">
										{#if t}
											<span class="hk-badge" class:hk-badge--ok={t.enabled}>{statusWord(t)}</span>
										{:else}
											<span class="hk-badge hk-badge--ok">Active</span>
										{/if}
									</td>
									<td class="c-last">
										{#if t}
											<span class={stateDot(t.last_run?.state)}></span>
											{resultWord(t.last_run?.state)}
											{#if t.last_run}<span class="muted" title={dateTime(t.last_run.created_at)}
													>{ageShort(t.last_run.created_at)}</span
												>{/if}
										{:else if r}
											{#if r.last_delivery}
												<span
													class={r.last_delivery.status < 300
														? 'hk-dot hk-dot--ok'
														: 'hk-dot hk-dot--err'}
												></span>
												{lastDeliveryStatus(r)}
												<span class="muted" title={dateTime(r.last_delivery.at)}
													>{ageShort(r.last_delivery.at)}</span
												>
											{:else}
												<span class="hk-dot"></span> No delivery yet
											{/if}
										{/if}
									</td>
									<td class="c-next">{t ? nextFire(t) : ''}</td>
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
	.c-name {
		font-weight: 500;
	}
	/* The name is the row's link, and the link covers the row: a row is
	   one target, as a workflow is in GitHub's list. */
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
	.c-last :global(.hk-dot) {
		margin-right: 0.375rem;
	}
	.c-last .muted {
		margin-left: 0.375rem;
	}
	.c-status,
	.c-last,
	.c-next {
		white-space: nowrap;
	}
	@media (max-width: 767.98px) {
		.c-fires,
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
