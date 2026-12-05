<script lang="ts">
	// Connectors (DECISIONS I-1834, I-1862), a place of the dashboard: the provider accounts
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
	import { stateWord } from '$lib/connectorState';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import PageShell from '$lib/components/PageShell.svelte';
	import GitHubAccess from '$lib/components/GitHubAccess.svelte';
	import { HOW, ORDER } from '$lib/connectorCopy';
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

	let ordered = $derived(
		[...kinds].sort((a, b) => (ORDER.indexOf(a.kind) + 1 || 99) - (ORDER.indexOf(b.kind) + 1 || 99))
	);
	const connectedCount = (kind: string) => (connectors ?? []).filter((c) => c.kind === kind).length;

	const statusText = (c: Connector) => stateWord(c.status, c.status_reason, c.method);
</script>

<svelte:head><title>{title('Connectors')}</title></svelte:head>

<PageShell title="Connectors" lede="Connect a service once. Agents ask you before they use it.">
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
									<span class="name-cell">
										<ProviderIcon kind={c.kind} size={18} />
										<a
											class="hk-link"
											href={resolve('/connectors/[name]', { name: c.name })}
											data-testid={`connector-${c.name}`}>{c.name}</a
										>
									</span>
									<span class="when-phone"
										>{c.title}{#if c.kind === 'github' && (c.inputs?.accounts || c.inputs?.account)} · {c.inputs?.accounts || c.inputs?.account}{/if}</span
									>
								</td>
								<td class="c-kind"
									>{c.title}{#if c.kind === 'github' && (c.inputs?.accounts || c.inputs?.account)}
										<span class="muted">· {c.inputs?.accounts || c.inputs?.account}</span>{/if}</td
								>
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
				<h2 id="connect-h" class="hk-h2-app">Add a connector</h2>
			</div>
			<ul class="tiles">
				{#each ordered as k (k.kind)}
					<li>
						<a
							class="tile"
							href={resolve('/connectors/connect/[kind]', { kind: k.kind })}
							data-testid={`connect-${k.kind}`}
						>
							<span class="tile-head">
								<span class="tile-icon"><ProviderIcon kind={k.kind} size={24} /></span>
								<span class="tile-title">{k.title}</span>
								{#if connectedCount(k.kind) > 0}<span class="tile-on">Connected</span>{/if}
							</span>
							{#if HOW[k.kind]}<span class="tile-how">{HOW[k.kind]}</span>{/if}
						</a>
					</li>
				{/each}
			</ul>
		</section>
	{/if}

	<GitHubAccess {connectors} />
</PageShell>

<style>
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
	.name-cell {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		color: var(--hk-text-2);
	}
	.tiles {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(16rem, 1fr));
		gap: 0.75rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.tiles li {
		display: grid;
	}
	.tile {
		display: grid;
		align-content: start;
		gap: 0.625rem;
		padding: 1rem;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface);
		color: var(--hk-text);
		text-decoration: none;
		transition: border-color 120ms;
	}
	.tile:hover {
		border-color: var(--hk-text-4);
	}
	.tile:focus-visible {
		outline: 2px solid var(--hk-accent, currentColor);
		outline-offset: 2px;
	}
	.tile-head {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.tile-icon {
		display: grid;
		place-items: center;
		width: 2.5rem;
		height: 2.5rem;
		flex: none;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
	}
	.tile-title {
		font-weight: 600;
		font-size: 0.9375rem;
	}
	.tile-on {
		margin-left: auto;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.tile-how {
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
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
