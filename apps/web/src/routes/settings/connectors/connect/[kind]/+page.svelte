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
	import { errorText } from '$lib/api/errors';
	import { title } from '$lib/title';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import type { ConnectorKind } from '$lib/api/types';

	let kind = $state<ConnectorKind | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let name = $state('');
	let token = $state('');
	let inputs = $state<Record<string, string>>({});
	let saving = $state(false);
	let refusal = $state<string | undefined>(undefined);

	async function load() {
		try {
			const [k, list] = await Promise.all([listConnectorKinds(), listConnectors()]);
			kind = k.kinds.find((x) => x.kind === page.params.kind);
			if (!kind) {
				loadError = 'Repose cannot connect that provider.';
				return;
			}
			const taken = new Set(list.map((c) => c.name));
			let n = kind.kind;
			for (let i = 2; taken.has(n); i++) n = `${kind.kind}-${i}`;
			name = n;
			for (const i of kind.inputs) inputs[i.name] = i.default ?? '';
		} catch (err) {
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

<LoadState
	status={kind ? 'ready' : loadError ? 'failed' : 'loading'}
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
							>{i.label}{i.required ? '' : ' (optional)'}</label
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
					</div>
				{/each}
				{#if kind.method === 'federate'}
					<p class="hint" data-testid="connect-next">
						{#if kind.kind === 'azure'}
							The next page gives the federated credential each scope's identity needs. Paste the
							identities' client ids there.
						{:else if kind.kind === 'gcp'}
							The next page gives the principal of each scope to grant roles to.
						{:else}
							The next page gives a CloudFormation template that makes one role per scope. Paste the
							role ARNs it prints there.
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
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.actions {
		display: flex;
		gap: 0.5rem;
	}
</style>
