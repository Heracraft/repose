<script lang="ts">
	// Connect GitHub (DECISIONS I-1856): the owner installs repose's GitHub
	// App on GitHub and picks repositories; GitHub sends them back here with
	// the installation id and a code, and the api checks with the code that
	// the GitHub user who installed can see that installation before it
	// connects it. The same page handles a change of repositories.
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import {
		getGitHubInstallUrl,
		githubSetup,
		listConnectorKinds,
		listConnectors
	} from '$lib/api/client';
	import { errorText } from '$lib/api/errors';
	import { title } from '$lib/title';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import PageShell from '$lib/components/PageShell.svelte';
	import { HOW } from '$lib/connectorCopy';
	import type { ConnectorKind } from '$lib/api/types';

	const STATE_KEY = 'repose.github.install.state';

	let kind = $state<ConnectorKind | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let refusal = $state<string | undefined>(undefined);
	let busy = $state(false);
	let finishing = $state(false);
	/** GitHub sent back an install request an organisation owner must approve. */
	let requested = $state(false);

	function storedState(): string | null {
		try {
			return sessionStorage.getItem(STATE_KEY);
		} catch {
			return null;
		}
	}

	// A new connection needs GitHub's code and the state this browser sent,
	// so a link from someone else cannot connect their installation to
	// this account. Without a code (a change made on GitHub), the api only
	// refreshes an installation this account holds already.
	async function finish(installationId: string, code: string | null) {
		finishing = true;
		const sent = page.url.searchParams.get('state');
		const kept = storedState();
		try {
			sessionStorage.removeItem(STATE_KEY);
		} catch {
			// no storage: the check below refuses a new connection
		}
		if (code && (!kept || sent !== kept)) {
			// A reload of the page GitHub sent back to, after it connected:
			// the connector is there, so open it (customer review rv-web P3-7).
			const done = await listConnectors()
				.then((l) =>
					l.find((c) => c.kind === 'github' && c.inputs.installation_id === installationId)
				)
				.catch(() => undefined);
			if (done) {
				await goto(resolve('/connectors/[name]', { name: done.name }), {
					replaceState: true
				});
				return;
			}
			refusal = 'This install was not started from this page. Install the app again from here.';
			finishing = false;
			return;
		}
		try {
			const c = await githubSetup({ installation_id: installationId, code: code ?? undefined });
			await goto(resolve('/connectors/[name]', { name: c.name }), { replaceState: true });
		} catch (err) {
			refusal = errorText(err, 'Could not connect GitHub.');
			finishing = false;
		}
	}

	async function load() {
		try {
			const k = await listConnectorKinds();
			kind = k.kinds.find((x) => x.kind === 'github');
			if (!kind) {
				loadError = 'Repose cannot connect GitHub yet.';
				return;
			}
		} catch (err) {
			loadError = loadErrorText(err, 'Could not load the page.');
			return;
		}
		if (page.url.searchParams.get('setup_action') === 'request') {
			requested = true;
			return;
		}
		const inst = page.url.searchParams.get('installation_id');
		if (inst) await finish(inst, page.url.searchParams.get('code'));
	}
	onMount(load);

	async function install() {
		if (busy) return;
		busy = true;
		refusal = undefined;
		const state = crypto.randomUUID();
		try {
			sessionStorage.setItem(STATE_KEY, state);
		} catch {
			refusal = 'Allow site storage in this browser to connect GitHub.';
			busy = false;
			return;
		}
		try {
			const { url } = await getGitHubInstallUrl(state);
			window.location.assign(url);
		} catch (err) {
			refusal = errorText(err, 'Could not reach GitHub.');
			busy = false;
		}
	}
</script>

<svelte:head><title>{title('Connect GitHub · Connectors')}</title></svelte:head>

<PageShell
	title="Connect GitHub"
	crumbs={[{ label: 'Connectors', href: resolve('/connectors') }]}
	lede={HOW.github}
>
	<LoadState
		status={kind ? 'ready' : loadError ? 'failed' : 'loading'}
		error={loadError}
		onretry={load}
	>
		{#if kind}
			<section class="hk-section" aria-label="Install">
				{#if requested}
					<p class="lede" role="status" data-testid="github-requested">
						Your request went to the organisation's owners on GitHub. Once one of them approves it,
						install again from here.
					</p>
				{/if}
				{#if finishing}
					<p class="lede" role="status" data-testid="github-finishing">
						Checking the installation…
					</p>
				{:else}
					<ol class="steps">
						{#each kind.steps as s, i (i)}
							<li>{s}</li>
						{/each}
					</ol>
					<p class="lede">
						Once connected, machines use the app for GitHub, acting as you, instead of your
						<code>gh</code> login.
					</p>
					<div class="actions">
						<button
							type="button"
							class="hk-btn"
							aria-disabled={busy ? 'true' : undefined}
							onclick={install}
							data-testid="github-install">{busy ? 'Opening GitHub…' : 'Install on GitHub'}</button
						>
					</div>
				{/if}
				{#if refusal}
					<p class="hk-field-error" role="alert" data-testid="connect-error">{refusal}</p>
				{/if}
			</section>
		{/if}
	</LoadState>
</PageShell>

<style>
	.steps {
		margin: 0 0 1rem;
		padding-left: 1.25rem;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
		max-width: 40rem;
	}
	.steps li + li {
		margin-top: 0.375rem;
	}
	.lede {
		margin: 0 0 1.25rem;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
		max-width: 40rem;
	}
	.actions {
		display: flex;
		gap: 0.5rem;
	}
</style>
