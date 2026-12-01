<script lang="ts">
	// Connect one provider (DECISIONS I-1834): the owner's setup steps, the
	// name, the non-secret inputs and the token. The api seals the token to
	// the connector service and checks it before it keeps anything; a refusal
	// shows here, under the form. An AWS connector is kept even when its
	// check fails (its roles name its id), and opens on its own page, which
	// shows the CloudFormation template for each scope.
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { createConnector, listConnectorKinds, listConnectors } from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { title } from '$lib/title';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import type { Connector, ConnectorKind } from '$lib/api/types';

	let kind = $state<ConnectorKind | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let name = $state('');
	let token = $state('');
	let inputs = $state<Record<string, string>>({});
	let saving = $state(false);
	let refusal = $state<string | undefined>(undefined);
	/** Connectors are off for the account (customer review rv-web P3-2). */
	let gated = $state(false);
	let existing = $state<Connector[]>([]);
	/** Another connector of this kind at the same address (rv-web P3-9). */
	let sameAddress = $derived(
		existing.find(
			(c) =>
				c.kind === kind?.kind &&
				!!inputs.url &&
				c.inputs.url === inputs.url.trim().replace(/\/$/, '')
		)
	);
	/** Per-scope inputs of a kind with a token: fill one or more. */
	let scopeInputs = $derived(
		(kind?.inputs ?? []).filter((x) => x.scope && kind?.method !== 'federate')
	);

	async function load() {
		try {
			const [k, list] = await Promise.all([listConnectorKinds(), listConnectors()]);
			kind = k.kinds.find((x) => x.kind === page.params.kind);
			if (!kind) {
				loadError = 'Repose cannot connect that provider.';
				return;
			}
			existing = list;
			const taken = new Set(list.map((c) => c.name));
			let n = kind.kind;
			for (let i = 2; taken.has(n); i++) n = `${kind.kind}-${i}`;
			name = n;
			for (const i of kind.inputs) inputs[i.name] = i.default ?? '';
		} catch (err) {
			if (err instanceof ApiError && err.code === 'connectors_not_enabled') {
				gated = true;
				return;
			}
			loadError = loadErrorText(err, 'Could not load the form.');
		}
	}
	onMount(load);

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (!kind || saving) return;
		saving = true;
		refusal = undefined;
		try {
			const c = await createConnector({
				kind: kind.kind,
				name,
				inputs,
				token: kind.has_token ? token : undefined
			});
			token = '';
			await goto(resolve('/settings/connectors/[name]', { name: c.name }));
		} catch (err) {
			refusal = errorText(err, 'Could not connect.');
		} finally {
			saving = false;
		}
	}
</script>

<svelte:head><title>{title(`Connect ${kind?.title ?? ''} · Settings`)}</title></svelte:head>

{#if gated}
	<section class="hk-section">
		<div class="hk-empty-row" data-testid="connectors-gated">
			<h3 class="hk-empty-title">Connectors are not on for this account yet.</h3>
		</div>
	</section>
{/if}
<LoadState
	status={kind || gated ? 'ready' : loadError ? 'failed' : 'loading'}
	error={loadError}
	onretry={load}
>
	{#if kind}
		<section class="hk-section" aria-labelledby="connect-h">
			<div class="hk-section-head">
				<h2 id="connect-h" class="hk-h2-app">Connect {kind.title}</h2>
				<a class="hk-btn-ghost hk-btn-sm" href={resolve('/settings/connectors')}>Back</a>
			</div>
			<ol class="steps">
				{#each kind.steps as s, i (i)}
					<li>{s}</li>
				{/each}
			</ol>
			<form class="form" onsubmit={save} data-testid="connect-form">
				<div class="field">
					<label for="cn-name" class="hk-field-label">Name</label>
					<input
						id="cn-name"
						class="hk-input mono"
						bind:value={name}
						autocomplete="off"
						spellcheck="false"
					/>
					<p class="hint">Also its MCP server name in every agent.</p>
				</div>
				{#each kind.inputs.filter((x) => kind?.method !== 'federate' || !x.scope) as i (i.name)}
					<div class="field">
						<label for={`cn-${i.name}`} class="hk-field-label"
							>{i.label}{i.required || i.scope ? '' : ' (optional)'}</label
						>
						<input
							id={`cn-${i.name}`}
							class="hk-input"
							class:mono={i.kind !== 'url'}
							type={i.kind === 'url' ? 'url' : 'text'}
							placeholder={i.kind === 'url'
								? 'https://'
								: i.kind === 'arn'
									? 'arn:aws:iam::123456789012:role/…'
									: ''}
							bind:value={inputs[i.name]}
							autocomplete="off"
							spellcheck="false"
						/>
						{#if i.name === 'url' && sameAddress}
							<p class="hint" data-testid="same-address">
								{sameAddress.name} already connects this address. A second connector of it is for a second
								token.
							</p>
						{/if}
					</div>
				{/each}
				{#if scopeInputs.length > 1}
					<p class="hint" data-testid="scope-hint">
						Fill in at least one of {scopeInputs.map((x) => x.label.toLowerCase()).join(' and ')}: a
						scope without one cannot be granted.
					</p>
				{/if}
				{#if kind.kind === 'azure' || kind.kind === 'gcp'}
					<p class="hint" data-testid="connect-next">
						{#if kind.kind === 'azure'}
							The next page gives the federated credential each scope's identity needs. Paste the
							identities' client ids there.
						{:else}
							The next page gives the commands that make the provider and grant each scope's
							principal its roles.
						{/if}
					</p>
				{/if}
				{#if kind.has_token}
					<div class="field">
						<label for="cn-token" class="hk-field-label">Token</label>
						<input
							id="cn-token"
							class="hk-input mono"
							type="password"
							bind:value={token}
							autocomplete="off"
							spellcheck="false"
						/>
						{#if kind.warning}<p class="hint">{kind.warning}</p>{/if}
					</div>
				{/if}
				{#if refusal}
					<p class="hk-field-error" role="alert" data-testid="connect-error">{refusal}</p>
				{/if}
				<div class="actions">
					<button type="submit" class="hk-btn" aria-disabled={saving ? 'true' : undefined}
						>{saving ? 'Checking…' : 'Connect'}</button
					>
				</div>
			</form>
		</section>
	{/if}
</LoadState>

<style>
	.steps {
		margin: 0 0 1.5rem;
		padding-left: 1.25rem;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
		max-width: 40rem;
	}
	.steps li {
		overflow-wrap: anywhere;
	}
	.steps li + li {
		margin-top: 0.375rem;
	}
	.form {
		display: grid;
		gap: 1rem;
		max-width: 32rem;
	}
	.field {
		display: grid;
		gap: 0.375rem;
	}
	.mono {
		font-family: var(--hk-font-mono);
	}
	.hint {
		overflow-wrap: anywhere;
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.actions {
		display: flex;
		gap: 0.5rem;
	}
</style>
