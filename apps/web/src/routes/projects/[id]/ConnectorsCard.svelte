<!--
  A machine's grants (DECISIONS I-1834, I-1852; owner, council round 3):
  what its agents hold of each connector now, the scope and the end, and
  Revoke. A connector that is broken or not on this host is listed too,
  since that is why an agent cannot use it. Nothing is granted by hand
  here: an agent asks for the narrow scope it needs, and the connector's
  own page grants one unasked. Hidden for an account with no connectors.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { listProjectConnectors, listProjectGrants, revokeProjectGrant } from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { pollWhileVisible } from '$lib/poll';
	import { clockTime, dateTime, dayLabel } from '$lib/format';
	import { grantPendingWord, stateWord } from '$lib/connectorState';
	import ScopeValue from '$lib/components/ScopeValue.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import type { ConnectorGrant, ProjectConnector } from '$lib/api/types';

	let { projectId, slug }: { projectId: string; slug: string } = $props();

	let all = $state<ProjectConnector[]>([]);
	let grants = $state<ConnectorGrant[]>([]);
	let disabled = false;
	let revoking = $state<ProjectConnector | undefined>(undefined);
	let revokeBusy = $state(false);

	/** A grant, or the reason there can be none. A connector with neither has no row. */
	let rows = $derived(all.filter((r) => r.state !== 'ok' || r.grant !== 'none'));
	let live = $derived(rows.filter((r) => r.state === 'ok').length);

	async function load(passive = false) {
		if (disabled) return;
		const opts = passive ? { passive: true } : undefined;
		try {
			[all, grants] = await Promise.all([
				listProjectConnectors(projectId, opts),
				listProjectGrants(projectId, opts)
			]);
		} catch (err) {
			if (
				err instanceof ApiError &&
				(err.code === 'connectors_not_enabled' || err.code === 'not_found')
			) {
				disabled = true;
				all = [];
				return;
			}
			// On first load keep the card hidden; on background polls keep last rows.
			if (!passive) all = [];
		}
	}

	/** Refreshes grants and connector states immediately (e.g. after granting a question). */
	export function refresh(): Promise<void> {
		return load(true);
	}

	onMount(() => {
		let first = true;
		return pollWhileVisible(() => {
			const passive = !first;
			first = false;
			return load(passive);
		});
	});

	function liveGrant(name: string) {
		return grants.find((g) => g.connector === name && g.state !== 'ended');
	}

	/** A grant lasts a day at most, so its end is a time today, or a day and a time. */
	const until = (iso: string) => (dayLabel(iso) === 'Today' ? clockTime(iso) : dateTime(iso));

	function nonLiveText(r: ProjectConnector): string | null {
		if (r.state === 'not_on_this_host') return 'Not available on this host yet';
		if (r.state === 'broken') return stateWord('broken', r.status_reason, r.method);
		if (r.grant === 'pending') return grantPendingWord(liveGrant(r.name)?.pending_reason);
		return null;
	}

	async function confirmRevoke() {
		if (!revoking || revokeBusy) return;
		const g = liveGrant(revoking.name);
		if (!g) {
			revoking = undefined;
			return;
		}
		revokeBusy = true;
		try {
			await revokeProjectGrant(projectId, g.id);
			revoking = undefined;
			await load();
		} catch (err) {
			toastApiError(err, 'Could not revoke the grant.');
		} finally {
			revokeBusy = false;
		}
	}
</script>

{#if all.length > 0}
	<section class="hk-section" aria-labelledby="pc-h" data-testid="project-connectors">
		<div class="hk-section-head">
			<h2 id="pc-h" class="hk-h2-app">
				Grants{#if live > 0}<span class="hk-count">{live}</span>{/if}
			</h2>
			<a class="hk-link hk-link--solo" href={resolve('/connectors')}>Connectors</a>
		</div>
		{#if rows.length === 0}
			<div class="hk-empty-row" data-testid="project-connectors-empty">
				<span>You have no live grants on {slug}.</span>
			</div>
		{:else}
			<table class="hk-table hk-list pc" aria-label="Grants">
				<thead class="hk-sr">
					<tr>
						<th scope="col">Connector</th>
						<th scope="col">Revoke</th>
					</tr>
				</thead>
				<tbody>
					{#each rows as r (r.name)}
						{@const statusMsg = nonLiveText(r)}
						<tr>
							<td class="hk-cell-name">
								<a class="hk-name-link" href={resolve('/connectors/[name]', { name: r.name })}
									>{r.name}</a
								>
								<span
									class="hk-row-sub hk-row-sub--always"
									data-state={r.state}
									data-grant={r.grant}
									data-testid={`project-connector-${r.name}`}
									>{#if statusMsg}{statusMsg}{:else}{#if r.scope}<ScopeValue
												scope={r.scope}
												mono={false}
											/>{/if}{#if r.scope && r.expires_at}<span aria-hidden="true"
												>&nbsp;·&nbsp;</span
											>{/if}{#if r.expires_at}until {until(r.expires_at)}{/if}{/if}</span
								>
							</td>
							<td class="hk-cell-act">
								{#if r.state === 'ok'}
									<button
										type="button"
										class="hk-btn-ghost hk-btn-sm"
										aria-label={`Revoke ${r.name}…`}
										onclick={() => (revoking = r)}>Revoke…</button
									>
								{/if}
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}
	</section>

	<ConfirmDialog
		open={!!revoking}
		title={revoking ? `Revoke ${revoking.name}?` : 'Revoke grant?'}
		description={`Agents on ${slug} lose ${revoking?.name ?? 'the connector'} now. An agent that needs it asks you again.`}
		confirmLabel="Revoke"
		busyLabel="Revoking…"
		busy={revokeBusy}
		tone="danger"
		onconfirm={() => void confirmRevoke()}
		onclose={() => (revoking = undefined)}
	/>
{/if}

<style>
	/* No header row is drawn, so the first row draws the list's top rule. */
	.pc tbody tr:first-child td {
		border-top: 1px solid var(--hk-hairline);
	}
	/* On a surface the head and the surface's edge close the list: rules run
	   between its rows only (system.md "Surfaces"). */
	:global(.hk-well) .pc {
		border-bottom: 0;
	}
	:global(.hk-well) .pc tbody tr:first-child td {
		border-top: 0;
	}
	:global(.hk-well) .pc tbody tr:first-child td.hk-cell-name {
		padding-top: 0;
	}
	:global(.hk-well) .pc tbody tr:last-child td.hk-cell-name {
		padding-bottom: 0;
	}
</style>
