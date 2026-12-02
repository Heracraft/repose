<!--
  A project's connectors (DECISIONS I-1834, I-1852): every connector this
  project may use, what its machine has of each now (a live grant and its
  scope and end, setting up, none, broken, or not on this host), Revoke for
  a live grant, and Grant for the owner to give one unasked. Hidden for an
  account with no connectors.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import {
		createProjectGrant,
		listProjectConnectors,
		listProjectGrants,
		revokeProjectGrant
	} from '$lib/api/client';
	import { errorText } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { dateTime } from '$lib/format';
	import { stateWord } from '$lib/connectorState';
	import type { ConnectorGrant, ProjectConnector } from '$lib/api/types';

	let { projectId, running }: { projectId: string; running: boolean } = $props();

	let rows = $state<ProjectConnector[]>([]);
	let grants = $state<ConnectorGrant[]>([]);
	let granting = $state<string | undefined>(undefined);
	let scope = $state('');
	// Asked-for grants default to an hour (DECISIONS I-1910).
	let hours = $state(1);
	let error = $state<string | undefined>(undefined);
	let busy = $state(false);

	async function load() {
		try {
			[rows, grants] = await Promise.all([
				listProjectConnectors(projectId),
				listProjectGrants(projectId)
			]);
		} catch {
			// The account has connectors off, or the read failed: the card stays hidden.
			rows = [];
		}
	}
	onMount(() => {
		void load();
	});

	function liveGrant(name: string) {
		return grants.find((g) => g.connector === name && g.state !== 'ended');
	}

	function stateText(r: ProjectConnector): string {
		if (r.state === 'not_on_this_host') return 'Does not work on machines on this host yet';
		if (r.state === 'broken') return stateWord('broken', r.status_reason, r.method);
		if (r.grant === 'live')
			return `Granted${r.scope ? `, scope ${r.scope}` : ''}${r.expires_at ? `, until ${dateTime(r.expires_at)}` : ''}`;
		if (r.grant === 'pending') return 'Grant setting up';
		return 'No grant';
	}

	function open(r: ProjectConnector) {
		granting = granting === r.name ? undefined : r.name;
		scope = r.scopes[0] ?? '';
		error = undefined;
	}

	async function grant(e: SubmitEvent, r: ProjectConnector) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		error = undefined;
		try {
			await createProjectGrant(projectId, { connector: r.name, scope, duration_s: hours * 3600 });
			granting = undefined;
			await load();
		} catch (err) {
			error = errorText(err, 'Could not grant it.');
		} finally {
			busy = false;
		}
	}

	async function revoke(r: ProjectConnector) {
		const g = liveGrant(r.name);
		if (!g) return;
		try {
			await revokeProjectGrant(projectId, g.id);
			await load();
		} catch (err) {
			toastApiError(err, 'Could not revoke the grant.');
		}
	}
</script>

{#if rows.length > 0}
	<section class="hk-section" aria-labelledby="pc-h" data-testid="project-connectors">
		<div class="hk-section-head">
			<h2 id="pc-h" class="hk-h2-app">Connectors</h2>
			<a class="hk-btn-ghost hk-btn-sm" href={resolve('/connectors')}>Manage</a>
		</div>
		<ul class="pc">
			{#each rows as r (r.name)}
				<li>
					<div class="pc-row">
						<span class="pc-name">{r.name}</span>
						<span
							class="pc-state"
							class:pc-off={r.state !== 'ok'}
							data-state={r.state}
							data-grant={r.grant}
							data-testid={`project-connector-${r.name}`}>{stateText(r)}</span
						>
						<span class="pc-act">
							{#if r.state === 'ok' && r.grant !== 'none'}
								<button type="button" class="hk-btn-ghost hk-btn-sm" onclick={() => revoke(r)}
									>Revoke</button
								>
							{:else if r.state === 'ok' && running}
								<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={() => open(r)}
									>Grant…</button
								>
							{/if}
						</span>
					</div>
					{#if granting === r.name}
						<form class="pc-form" onsubmit={(e) => grant(e, r)}>
							<label class="hk-sr" for={`pc-scope-${r.name}`}>Scope</label>
							<select id={`pc-scope-${r.name}`} class="hk-select" bind:value={scope}>
								{#each r.scopes as s (s)}
									<option value={s}>{s}</option>
								{/each}
							</select>
							<label class="hk-sr" for={`pc-hours-${r.name}`}>For</label>
							<select id={`pc-hours-${r.name}`} class="hk-select" bind:value={hours}>
								{#each [1, 4, 8, 12, 24] as h (h)}
									<option value={h}>{h === 1 ? '1 hour' : `${h} hours`}</option>
								{/each}
							</select>
							<button
								type="submit"
								class="hk-btn hk-btn-sm"
								aria-disabled={busy ? 'true' : undefined}>Grant</button
							>
						</form>
						{#if error}<p class="hk-field-error" role="alert">{error}</p>{/if}
					{/if}
				</li>
			{/each}
		</ul>
	</section>
{/if}

<style>
	.pc {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.pc li {
		padding: 0.625rem 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.pc-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 1rem;
	}
	.pc-name {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		font-weight: 500;
		min-width: 8rem;
	}
	.pc-state {
		flex: 1;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.pc-off {
		color: var(--hk-text-3);
	}
	.pc-act {
		margin-left: auto;
	}
	.pc-form .hk-select {
		width: auto;
	}
	.pc-form {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: 0.5rem;
	}
</style>
