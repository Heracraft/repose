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
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import { CONSOLE, HINT, HOW } from '$lib/connectorCopy';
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
		(kind?.inputs ?? []).filter((x) => x.scope && !x.auto && kind?.method !== 'federate')
	);

	/** Fields up front: required ones, and optional ones nobody fills in by default. */
	let mainInputs = $derived(
		(kind?.inputs ?? []).filter((x) => !x.scope && !(x.default && !x.required))
	);
	/** Fields with a default most people keep, behind More options. */
	let moreInputs = $derived(
		(kind?.inputs ?? []).filter((x) => (!x.scope && x.default && !x.required) || x.auto)
	);
	const hint = (field: string) => (kind ? HINT[`${kind.kind}.${field}`] : undefined);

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

{#snippet field(i: ConnectorKind['inputs'][number], label: string, tag: string)}
	<div class="field">
		<div class="label-row">
			<label for={`cn-${i.name}`} class="hk-field-label">{label}</label>
			{#if tag}<span class="tag">{tag}</span>{/if}
		</div>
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
			aria-describedby={hint(i.name) ? `cn-${i.name}-hint` : undefined}
			autocomplete="off"
			spellcheck="false"
		/>
		{#if hint(i.name)}<p class="hint" id={`cn-${i.name}-hint`}>{hint(i.name)}</p>{/if}
		{#if i.name === 'url' && sameAddress}
			<p class="hint" data-testid="same-address">
				{sameAddress.name} already connects this address. Connect it again only for a second token.
			</p>
		{/if}
	</div>
{/snippet}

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
				<div class="title">
					<span class="icon"><ProviderIcon kind={kind.kind} size={28} /></span>
					<h2 id="connect-h" class="hk-h2-app">Connect {kind.title}</h2>
				</div>
				<a class="hk-btn-ghost hk-btn-sm" href={resolve('/settings/connectors')}>Back</a>
			</div>
			{#if HOW[kind.kind]}<p class="how">{HOW[kind.kind]}</p>{/if}

			<ol class="steps">
				{#each kind.steps as s, i (i)}
					<li>{s}</li>
				{/each}
			</ol>
			{#if CONSOLE[kind.kind]}
				<p class="console">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- a provider's console URL -->
					<a
						class="hk-link"
						href={CONSOLE[kind.kind].href}
						target="_blank"
						rel="noopener noreferrer">Open the {CONSOLE[kind.kind].label}</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</p>
			{/if}

			<form class="form" onsubmit={save} data-testid="connect-form">
				{#each mainInputs as i (i.name)}
					{@render field(i, i.label, i.required ? 'Required' : 'Optional')}
				{/each}
				{#if scopeInputs.length > 0}
					<fieldset class="group" aria-describedby="scope-hint">
						<legend class="label-row">
							<span class="hk-field-label">Scopes</span>
							<span class="tag" id="scope-hint" data-testid="scope-hint"
								>{scopeInputs.length > 1 ? 'At least one' : 'Required'}</span
							>
						</legend>
						<div class="scopes">
							{#each scopeInputs as i (i.name)}
								{@render field(i, i.label, '')}
							{/each}
						</div>
					</fieldset>
				{/if}
				{#if kind.has_token}
					<div class="field">
						<div class="label-row">
							<label for="cn-token" class="hk-field-label">Token</label>
							<span class="tag">Required</span>
						</div>
						<input
							id="cn-token"
							class="hk-input mono"
							type="password"
							bind:value={token}
							aria-describedby="cn-token-hint"
							autocomplete="off"
							spellcheck="false"
						/>
						<div id="cn-token-hint">
							{#if hint('token')}<p class="hint">{hint('token')}</p>{/if}
							{#if kind.warning}<p class="warn">{kind.warning}</p>{/if}
						</div>
					</div>
				{/if}
				<details class="more">
					<summary>More options</summary>
					<div class="more-body">
						<div class="field">
							<div class="label-row">
								<label for="cn-name" class="hk-field-label">Name</label>
							</div>
							<input
								id="cn-name"
								class="hk-input mono"
								bind:value={name}
								aria-describedby="cn-name-hint"
								autocomplete="off"
								spellcheck="false"
							/>
							<p class="hint" id="cn-name-hint">{HINT.name}</p>
						</div>
						{#each moreInputs as i (i.name)}
							{@render field(i, i.label, '')}
						{/each}
					</div>
				</details>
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
	.hk-section-head:has(.title) {
		align-items: center;
	}
	.title {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		min-width: 0;
	}
	.icon {
		display: grid;
		place-items: center;
		width: 2.75rem;
		height: 2.75rem;
		flex: none;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface);
		color: var(--hk-text);
	}
	.how {
		margin: -0.25rem 0 1.5rem;
		max-width: 40rem;
		font-size: 0.9375rem;
		line-height: 1.5rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.steps {
		counter-reset: step;
		display: grid;
		gap: 0.625rem;
		margin: 0 0 0.75rem;
		padding: 0;
		max-width: 40rem;
		list-style: none;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text);
	}
	.steps li {
		counter-increment: step;
		display: grid;
		grid-template-columns: 1.5rem 1fr;
		gap: 0.5rem;
		overflow-wrap: anywhere;
	}
	.steps li::before {
		content: counter(step);
		display: grid;
		place-items: center;
		width: 1.375rem;
		height: 1.375rem;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.console {
		margin: 0 0 0 2rem;
		font-size: 0.875rem;
	}
	.form {
		display: grid;
		gap: 1.25rem;
		max-width: 32rem;
		margin-top: 2rem;
		padding-top: 2rem;
		border-top: 1px solid var(--hk-hairline);
	}
	.field {
		display: grid;
		gap: 0.375rem;
	}
	.label-row {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.75rem;
		width: 100%;
		padding: 0;
	}
	.tag {
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.group {
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	.group legend {
		margin-bottom: 0.375rem;
	}
	.scopes {
		display: grid;
		gap: 1rem;
		padding: 1rem;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
	}
	.mono {
		font-family: var(--hk-font-mono);
	}
	.hint,
	.warn {
		overflow-wrap: anywhere;
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	.warn {
		margin-top: 0.25rem;
		color: var(--hk-warn);
	}
	.more summary {
		cursor: pointer;
		width: fit-content;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.more-body {
		display: grid;
		gap: 1.25rem;
		margin-top: 1rem;
	}
	.actions {
		display: flex;
		gap: 0.5rem;
	}
</style>
