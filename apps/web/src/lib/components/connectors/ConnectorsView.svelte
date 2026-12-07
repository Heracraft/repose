<!--
  The Connectors page's body (round 3). Your connectors lead, as the shared
  list (system.md "Rows"): the name opens the connector. Under them, Add a
  connector: every provider repose connects, one 44px row each, with
  Connect, or Connect another for one you already use (a work Coolify
  beside a personal one; owner, round 1). Each opens that provider's
  connect page, /connectors/connect/[kind].
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { listConnectors, listConnectorKinds } from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { PollFailure } from '$lib/api/toast';
	import { pollWhileVisible } from '$lib/poll';
	import { title } from '$lib/title';
	import { projectsStore } from '$lib/projects.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import ConnectorStatus from '$lib/components/ConnectorStatus.svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import GitHubAccess from '$lib/components/GitHubAccess.svelte';
	import { ORDER } from '$lib/connectorCopy';
	import type { Connector, ConnectorKind } from '$lib/api/types';

	let connectors = $state<Connector[] | undefined>(undefined);
	let kinds = $state<ConnectorKind[]>([]);
	let loadError = $state<string | undefined>(undefined);
	/** Connectors are off for the account. */
	let gated = $state(false);
	const failure = new PollFailure('Could not load connectors.');

	async function load() {
		if (gated) return;
		const first = connectors === undefined;
		try {
			if (first || kinds.length === 0) {
				const [list, k] = await Promise.all([listConnectors(), listConnectorKinds()]);
				connectors = list;
				kinds = k.kinds;
			} else {
				connectors = await listConnectors({ passive: true });
			}
			loadError = undefined;
			failure.ok();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'connectors_not_enabled') {
				gated = true;
				connectors = [];
				return;
			}
			if (first) loadError = loadErrorText(err, 'Could not load connectors.');
			failure.fail(err, first);
		}
	}

	onMount(() => {
		void projectsStore.refresh(30_000);
		return pollWhileVisible(load);
	});

	let ordered = $derived(
		[...kinds].sort((a, b) => (ORDER.indexOf(a.kind) + 1 || 99) - (ORDER.indexOf(b.kind) + 1 || 99))
	);

	/** How many connectors of this provider you have. */
	const countOf = (kindId: string) => (connectors ?? []).filter((c) => c.kind === kindId).length;

	/** "GitHub · Heracraft, teKsafari": the provider, and for GitHub its accounts. */
	const provider = (c: Connector) => {
		const accounts = c.kind === 'github' ? c.inputs?.accounts || c.inputs?.account : '';
		return accounts ? `${c.title} · ${accounts}` : c.title;
	};

	const projectName = (id: string) => projectsStore.list?.find((p) => p.id === id)?.name ?? id;

	function reachSummary(c: Connector): string {
		if (c.projects.length === 0) return 'Every project';
		if (c.projects.length === 1) return projectName(c.projects[0]);
		return `${c.projects.length} projects`;
	}

	const connectHref = (kindId: string) => resolve('/connectors/connect/[kind]', { kind: kindId });
</script>

<svelte:head><title>{title('Connectors')}</title></svelte:head>

<section class="hk-section" aria-label="Your connectors">
	<LoadState
		status={connectors !== undefined ? 'ready' : loadError ? 'failed' : 'loading'}
		error={loadError}
		onretry={load}
		shape="rows"
	>
		{#if gated}
			<div class="hk-empty-row" data-testid="connectors-gated">
				<h3 class="hk-empty-title">Connectors are not on for this account yet.</h3>
			</div>
		{:else if connectors && connectors.length === 0}
			<div class="hk-empty-row">
				<h3 class="hk-empty-title">You have no connectors.</h3>
			</div>
		{:else if connectors}
			<table
				class="hk-table hk-list hk-table--hover"
				data-testid="connectors"
				aria-label="Connectors"
			>
				<thead>
					<tr>
						<th scope="col">Name</th>
						<th scope="col" class="hk-cell-fit hk-desk">Provider</th>
						<th scope="col" class="hk-cell-fit hk-desk">Projects</th>
						<th scope="col" class="hk-cell-fit">Grants</th>
					</tr>
				</thead>
				<tbody>
					{#each connectors as c (c.id)}
						<tr>
							<td class="hk-cell-name">
								<span class="name-cell">
									<ProviderIcon kind={c.kind} size={16} />
									<a
										class="hk-name-link"
										href={resolve('/connectors/[name]', { name: c.name })}
										data-testid={`connector-${c.name}`}>{c.name}</a
									>
									{#if c.status !== 'ok'}
										<span class="inline-status"><ConnectorStatus {c} /></span>
									{/if}
								</span>
								<span class="hk-row-sub under-name">{provider(c)}</span>
							</td>
							<td class="hk-cell-fit hk-desk">{provider(c)}</td>
							<td class="hk-cell-fit hk-desk">{reachSummary(c)}</td>
							<td class="hk-cell-fit" class:live={c.live_grants > 0}>
								{#if c.live_grants > 0}{c.live_grants} live{:else}<span class="hk-sr">None</span
									>{/if}
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}
	</LoadState>
</section>

{#if !gated && connectors && ordered.length > 0}
	<section class="hk-section" id="providers" aria-labelledby="providers-h">
		<div class="hk-section-head">
			<h2 id="providers-h" class="hk-h2-app">Add a connector</h2>
		</div>
		<ul class="kinds" data-testid="connector-kinds">
			{#each ordered as k (k.kind)}
				{@const n = countOf(k.kind)}
				<li class="kind">
					<span class="kind-icon"><ProviderIcon kind={k.kind} size={16} /></span>
					<span class="kind-title">{k.title}</span>
					{#if n > 0}<span class="kind-meta">{n} connected</span>{/if}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- built with resolve() in connectHref -->
					<a
						class="hk-btn-ghost hk-btn-sm kind-go"
						href={connectHref(k.kind)}
						aria-label={n > 0 ? `Connect another ${k.title}` : `Connect ${k.title}`}
						data-testid={`connect-${k.kind}`}>{n > 0 ? 'Connect another' : 'Connect'}</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</li>
			{/each}
		</ul>
	</section>
{/if}

<GitHubAccess {connectors} />

<style>
	/* The provider's mark, the name and, when it needs you, the state. */
	.name-cell {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--hk-s1) var(--hk-s2);
		color: var(--hk-text-2);
	}
	.inline-status {
		margin-left: var(--hk-s1);
		font-size: 0.75rem;
		font-weight: 400;
	}
	/* The phone's second line starts under the name, past the mark. */
	.under-name {
		padding-left: 1.5rem;
	}
	.live {
		font-weight: 500;
		color: var(--hk-text);
	}

	/* Add a connector: the list's 44px row, two to a line once the frame holds them. */
	.kinds {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		column-gap: var(--hk-s12);
		margin: 0;
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--hk-hairline);
	}
	.kind {
		display: flex;
		align-items: center;
		gap: var(--hk-s2);
		min-height: 2.75rem;
		border-bottom: 1px solid var(--hk-hairline);
	}
	@container dash (min-width: 680px) {
		.kinds {
			grid-template-columns: repeat(2, minmax(0, 1fr));
			border-top: 0;
		}
		.kind:nth-child(-n + 2) {
			border-top: 1px solid var(--hk-hairline);
		}
	}
	.kind-icon {
		display: inline-flex;
		flex: none;
		color: var(--hk-text-2);
	}
	.kind-title {
		font-size: 0.875rem;
		font-weight: 500;
		line-height: 1.25rem;
		color: var(--hk-text);
	}
	.kind-meta {
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.kind-go {
		flex: none;
		margin-left: auto;
		margin-right: -0.625rem;
	}
	@media (forced-colors: active) {
		.kind-go {
			margin-right: 0;
		}
	}
</style>
