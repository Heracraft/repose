<script lang="ts">
	// Settings → Connectors (DECISIONS I-1834, I-1862): the provider accounts
	// connected once for the account, each an MCP server in every agent of
	// every project it may use, used by a machine under a grant. The list,
	// with each one's status and live grants, and a Connect button per kind.
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { listConnectors, listConnectorKinds } from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { title } from '$lib/title';
	import { dateTime } from '$lib/format';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import type { Connector, ConnectorKind } from '$lib/api/types';

	let connectors = $state<Connector[] | undefined>(undefined);
	let kinds = $state<ConnectorKind[]>([]);
	let loadError = $state<string | undefined>(undefined);
	let gated = $state(false);

	async function load() {
		try {
			const [list, k] = await Promise.all([listConnectors(), listConnectorKinds()]);
			connectors = list;
			kinds = k.kinds;
			loadError = undefined;
		} catch (err) {
			if (err instanceof ApiError && err.code === 'connectors_not_enabled') {
				gated = true;
				connectors = [];
				return;
			}
			loadError = loadErrorText(err, 'Could not load connectors.');
		}
	}
	onMount(load);

	function statusText(c: Connector): string {
		if (c.status === 'broken') {
			if (c.status_reason === 'setup') return 'Not set up yet';
			if (c.method === 'federate') return 'Roles refused';
			return c.status_reason === 'check_failed' ? 'Check failed' : 'Token stopped working';
		}
		if (c.status === 'expiring') return 'Token expiring';
		return 'Working';
	}
</script>

<svelte:head><title>{title('Connectors · Settings')}</title></svelte:head>

<section class="hk-section" aria-labelledby="connectors-h">
	<div class="hk-section-head">
		<h2 id="connectors-h" class="hk-h2-app">
			{connectors && connectors.length > 0
				? `${connectors.length} ${connectors.length === 1 ? 'connector' : 'connectors'}`
				: 'Connectors'}
		</h2>
	</div>
	<p class="lede">
		Connect a provider once. Each project's agents see it as an MCP server, and a machine uses it
		under a grant you give.
	</p>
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
				<h3 class="hk-empty-title">No connectors.</h3>
			</div>
		{:else if connectors}
			<table class="hk-table list" data-testid="connectors" aria-label="Connectors">
				<thead>
					<tr>
						<th scope="col">Name</th>
						<th scope="col" class="c-kind">Provider</th>
						<th scope="col">Status</th>
						<th scope="col" class="c-num">Live grants</th>
					</tr>
				</thead>
				<tbody>
					{#each connectors as c (c.id)}
						<tr>
							<td class="c-name">
								<a
									class="hk-link"
									href={resolve('/settings/connectors/[name]', { name: c.name })}
									data-testid={`connector-${c.name}`}>{c.name}</a
								>
								<span class="when-phone">{c.title}</span>
							</td>
							<td class="c-kind">{c.title}</td>
							<td>
								<span
									class="hk-badge"
									class:hk-badge--ok={c.status === 'ok'}
									class:hk-badge--err={c.status === 'broken' && c.status_reason !== 'setup'}
									class:hk-badge--info={c.status_reason === 'setup'}
									class:hk-badge--warn={c.status === 'expiring'}
									title={c.checked_at ? `Checked ${dateTime(c.checked_at)}` : undefined}
									>{statusText(c)}</span
								>
							</td>
							<td class="c-num">{c.live_grants}</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}
	</LoadState>
</section>

{#if !gated && kinds.length > 0}
	<section class="hk-section" aria-labelledby="connect-h">
		<div class="hk-section-head">
			<h2 id="connect-h" class="hk-h2-app">Connect a provider</h2>
		</div>
		<ul class="kinds">
			{#each kinds as k (k.kind)}
				<li>
					<a
						class="hk-btn-secondary hk-btn-sm"
						href={resolve('/settings/connectors/connect/[kind]', { kind: k.kind })}
						data-testid={`connect-${k.kind}`}>{k.title}</a
					>
				</li>
			{/each}
		</ul>
	</section>
{/if}

<style>
	.lede {
		margin: -0.25rem 0 1.25rem;
		font-size: 0.875rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	.list {
		border-bottom: 1px solid var(--hk-hairline);
	}
	.c-name {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		font-weight: 500;
		overflow-wrap: anywhere;
	}
	.c-num {
		width: 1%;
		white-space: nowrap;
		text-align: right;
		font-variant-numeric: tabular-nums;
	}
	.kinds {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.when-phone {
		display: none;
	}
	@media (max-width: 639.98px) {
		.c-kind {
			display: none;
		}
		.when-phone {
			display: block;
			margin-top: 0.125rem;
			font-family: var(--hk-font-sans);
			font-size: 0.75rem;
			font-weight: 400;
			color: var(--hk-text-3);
		}
	}
</style>
