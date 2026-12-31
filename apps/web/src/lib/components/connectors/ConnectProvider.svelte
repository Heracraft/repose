<!--
  The body of a provider's connect page, /connectors/connect/[kind] (owner,
  round 3: "inline forms for connectors were good because they gave a lot of
  room, they were their own pages"). As on main (DECISIONS I-1834, I-1856),
  set on round 3's widths and spacing: the provider's steps and the fields
  in the form column, the action under the last field. The route draws the
  page's head from the kind this hands back.

  A second connection of a provider you already use is the same page: the
  name is suggested free (coolify-3) and its help names the ones you have.
  GitHub has no fields: you install repose's app on GitHub, which sends you
  back here with the installation, and the page finishes the connect.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import {
		createConnector,
		getGitHubInstallUrl,
		githubSetup,
		listConnectorKinds,
		listConnectors
	} from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { billingStore } from '$lib/billing.svelte';
	import { CONSOLE, HINT } from '$lib/connectorCopy';
	import { checkConnectorName, savedAsPreview } from '$lib/names';
	import Disclosure from '$lib/components/Disclosure.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import type { Connector, ConnectorKind } from '$lib/api/types';

	const STATE_KEY = 'repose.github.install.state';
	const PENDING_INST_KEY = 'repose.github.install.pending';

	let {
		kindId,
		kind = $bindable(),
		onconnected,
		cancelHref,
		oncancel
	}: {
		/** The provider to connect: the route's [kind]. */
		kindId: string;
		/** The provider's kind once it is read, for the page's head. */
		kind?: ConnectorKind;
		/** Called when the connect finishes, replacing the default redirect to /connectors/[name]. */
		onconnected?: (name: string) => Promise<void> | void;
		/** Where Cancel navigates; defaults to /connectors. */
		cancelHref?: string;
		/** Called when Cancel is clicked. */
		oncancel?: () => void;
	} = $props();

	let kinds = $state<ConnectorKind[]>([]);
	let existing = $state<Connector[]>([]);
	let loaded = $state(false);
	let loadError = $state<string | undefined>(undefined);
	/** Connectors are off for the account (customer review rv-web P3-2). */
	let gated = $state(false);

	let activeKind = $derived(kinds.find((k) => k.kind === kindId));
	$effect(() => {
		kind = activeKind;
	});

	// Standard token / federated provider state
	let name = $state('');
	let token = $state('');
	let inputs = $state<Record<string, string>>({});
	let autoRead = $state(false);
	let saving = $state(false);
	let refusal = $state<string | undefined>(undefined);
	let moreOpen = $state(false);
	let nameField = $state<HTMLInputElement | undefined>(undefined);

	let nameCheck = $derived(checkConnectorName(name));
	let nameSavedAs = $derived(savedAsPreview(name, nameCheck));

	let supportsNarrow = $derived(
		activeKind
			? (activeKind.has_narrow ??
					(activeKind.kind === 'aws' ||
						activeKind.kind === 'azure' ||
						activeKind.kind === 'cloudflare' ||
						activeKind.kind === 'github'))
			: false
	);

	// GitHub OAuth / App install state
	let ghBusy = $state(false);
	let ghFinishing = $state(false);
	let ghRequested = $state(false);

	let sameKind = $derived(activeKind ? existing.filter((c) => c.kind === activeKind.kind) : []);

	let sameAddress = $derived(
		existing.find(
			(c) =>
				c.kind === activeKind?.kind &&
				!!inputs.url &&
				c.inputs.url === inputs.url.trim().replace(/\/$/, '')
		)
	);

	let scopeInputs = $derived(
		(activeKind?.inputs ?? []).filter(
			(x) => x.scope && !x.auto && activeKind?.method !== 'federate'
		)
	);

	let mainInputs = $derived(
		(activeKind?.inputs ?? []).filter(
			(x) => !x.scope && (x.required || (activeKind?.method !== 'federate' && !x.default))
		)
	);

	let moreInputs = $derived(
		(activeKind?.inputs ?? []).filter(
			(x) => (!x.scope && !x.required && (x.default || activeKind?.method === 'federate')) || x.auto
		)
	);

	const hint = (field: string) => (activeKind ? HINT[`${activeKind.kind}.${field}`] : undefined);

	function suggestName(k: ConnectorKind, list: Connector[]): string {
		const taken = new Set(list.map((c) => c.name));
		const same = list.filter((c) => c.kind === k.kind);
		if (same.length === 0 && !taken.has(k.kind)) return k.kind;
		let i = Math.max(2, same.length + 1);
		while (taken.has(`${k.kind}-${i}`)) i++;
		return `${k.kind}-${i}`;
	}

	async function load() {
		try {
			const [k, list] = await Promise.all([listConnectorKinds(), listConnectors()]);
			kinds = k.kinds;
			existing = list;
			const found = k.kinds.find((x) => x.kind === kindId);
			if (!found) {
				loadError =
					kindId === 'github'
						? 'Repose cannot connect GitHub yet.'
						: 'Repose cannot connect that provider.';
				return;
			}
			name = suggestName(found, list);
			autoRead = false;
			const next: Record<string, string> = {};
			for (const i of found.inputs) next[i.name] = i.default ?? '';
			inputs = next;
			loadError = undefined;
			loaded = true;
		} catch (err) {
			if (err instanceof ApiError && err.code === 'connectors_not_enabled') {
				gated = true;
				return;
			}
			loadError = loadErrorText(err, 'Could not load the form.');
			return;
		}
		// Back from GitHub with an installation or OAuth code: finish it, or say it waits on an owner.
		if (kindId === 'github') {
			if (page.url.searchParams.get('setup_action') === 'request') {
				ghRequested = true;
			} else {
				const code = page.url.searchParams.get('code');
				const inst =
					page.url.searchParams.get('installation_id') ?? (code ? storedPendingInst() : null);
				if (inst) await finishGitHub(inst, code);
			}
		}
	}

	function storedState(): string | null {
		try {
			return sessionStorage.getItem(STATE_KEY);
		} catch {
			return null;
		}
	}

	function forgetState() {
		try {
			sessionStorage.removeItem(STATE_KEY);
		} catch {
			// no storage
		}
	}

	function storedPendingInst(): string | null {
		try {
			return sessionStorage.getItem(PENDING_INST_KEY);
		} catch {
			return null;
		}
	}

	function forgetPendingInst() {
		try {
			sessionStorage.removeItem(PENDING_INST_KEY);
		} catch {
			// no storage
		}
	}

	async function finishNavigation(connectedName: string, replaceState: boolean) {
		if (onconnected) {
			await onconnected(connectedName);
			return;
		}
		await goto(resolve('/connectors/[name]', { name: connectedName }), { replaceState });
	}

	async function connectedAs(installationId: string): Promise<string | undefined> {
		for (let i = 0; i < 5; i++) {
			const done = await listConnectors()
				.then((l) =>
					l.find((c) => c.kind === 'github' && c.inputs.installation_id === installationId)
				)
				.catch(() => undefined);
			if (done) return done.name;
			await new Promise((r) => setTimeout(r, 1200));
		}
		return undefined;
	}

	async function finishGitHub(installationId: string, code: string | null) {
		ghFinishing = true;
		const sent = page.url.searchParams.get('state');
		const kept = storedState();
		if (code && (!kept || sent !== kept)) {
			const found = await connectedAs(installationId);
			if (found) {
				forgetPendingInst();
				await finishNavigation(found, true);
				return;
			}
			refusal = 'This install was not started from this page. Install the app again from here.';
			ghFinishing = false;
			return;
		}
		try {
			const c = await githubSetup({ installation_id: installationId, code: code ?? undefined });
			forgetState();
			forgetPendingInst();
			await finishNavigation(c.name, true);
		} catch (err) {
			// GitHub returns setup_action=update with no code when the App is already
			// installed on GitHub but not yet connected in Repose. Hop once through
			// GitHub's OAuth authorize URL so the user signs in and returns with a code.
			if (!code && err instanceof ApiError && err.code === 'invalid') {
				const state = crypto.randomUUID();
				try {
					sessionStorage.setItem(STATE_KEY, state);
					sessionStorage.setItem(PENDING_INST_KEY, installationId);
					const { url } = await getGitHubInstallUrl(state, 'authorize');
					if (url && !url.includes('/installations/new')) {
						window.location.assign(url);
						return;
					}
				} catch {
					// Fall through to the refusal below.
				}
				forgetState();
				forgetPendingInst();
			}
			const reused = code && err instanceof ApiError && err.code === 'invalid';
			const found = reused ? await connectedAs(installationId) : undefined;
			forgetState();
			forgetPendingInst();
			if (found) {
				await finishNavigation(found, true);
				return;
			}
			refusal = errorText(err, 'Could not connect GitHub.');
			ghFinishing = false;
		}
	}

	onMount(() => {
		void load();
		// Back from GitHub (it showed the app's settings, as it does for an
		// app installed already), the browser restores this page as it was
		// left: the button stuck at "Opening GitHub…" (owner, 2026-12-02).
		const back = (e: PageTransitionEvent) => {
			if (e.persisted) ghBusy = false;
		};
		window.addEventListener('pageshow', back);
		return () => window.removeEventListener('pageshow', back);
	});

	async function installGitHub() {
		if (ghBusy) return;
		ghBusy = true;
		refusal = undefined;
		forgetPendingInst();
		const state = crypto.randomUUID();
		try {
			sessionStorage.setItem(STATE_KEY, state);
		} catch {
			refusal = 'Allow site storage in this browser to connect GitHub.';
			ghBusy = false;
			return;
		}
		try {
			const { url } = await getGitHubInstallUrl(state);
			window.location.assign(url);
		} catch (err) {
			refusal = errorText(err, 'Could not reach GitHub.');
			ghBusy = false;
		}
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (!activeKind || saving) return;
		const checked = checkConnectorName(name);
		if (checked.error) {
			refusal = checked.error;
			nameField?.focus();
			return;
		}
		saving = true;
		refusal = undefined;
		try {
			const c = await createConnector({
				kind: activeKind.kind,
				name: checked.value,
				inputs,
				token: activeKind.has_token ? token : undefined,
				auto_read: supportsNarrow && autoRead ? true : undefined
			});
			token = '';
			await finishNavigation(c.name, false);
		} catch (err) {
			refusal = errorText(err, 'Could not connect.');
		} finally {
			saving = false;
		}
	}

	let isGitHub = $derived(kindId === 'github');
</script>

{#snippet field(i: ConnectorKind['inputs'][number], label: string, optionalTag: boolean)}
	<div>
		<div class="label-row">
			<label for={`cn-${i.name}`} class="hk-field-label">{label}</label>
			{#if optionalTag}<span class="tag">Optional</span>{/if}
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
			data-bwignore
			data-1p-ignore
			data-lpignore="true"
			data-form-type="other"
		/>
		{#if hint(i.name)}<p class="hk-field-help" id={`cn-${i.name}-hint`}>{hint(i.name)}</p>{/if}
		{#if i.name === 'url' && sameAddress}
			<p class="hk-field-help" data-testid="same-address">
				You already connect this address as <span class="mono">{sameAddress.name}</span>. Connect it
				again only for a second token.
			</p>
		{/if}
	</div>
{/snippet}

{#snippet steps(list: string[])}
	<ol class="steps">
		{#each list as s, i (i)}
			<li>{s}</li>
		{/each}
	</ol>
{/snippet}

{#if gated}
	<div class="hk-empty-row hk-col-form" data-testid="connectors-gated">
		<h3 class="hk-empty-title">Connectors are not on for this account yet.</h3>
	</div>
{/if}
<LoadState
	status={loaded || gated ? 'ready' : loadError ? 'failed' : 'loading'}
	error={loadError}
	onretry={load}
>
	{#if activeKind && loaded}
		<div class="hk-col-form">
			{#if isGitHub}
				{#if ghRequested}
					<p class="note" role="status" data-testid="github-requested">
						Your request went to the organisation's owners on GitHub. Once one of them approves it,
						install again from here.
					</p>
				{/if}
				{#if ghFinishing}
					<p class="note" role="status" data-testid="github-finishing">
						Checking the installation…
					</p>
				{:else}
					{@render steps(activeKind.steps)}
					<p class="note">
						Once you connect it, your machines use the app for GitHub instead of your
						<code>gh</code>
						login.{billingStore.me?.github?.automatic !== false
							? ' Each machine can push to its own repository without asking.'
							: ''}
					</p>
					{#if existing.some((c) => c.kind === 'github')}
						<p class="hk-field-help" data-testid="github-existing">
							You have {existing
								.filter((c) => c.kind === 'github')
								.map((c) => c.name)
								.join(', ')}. Install again to add an account or change its repositories.
						</p>
					{/if}
				{/if}
				{#if refusal}
					<p class="hk-field-error" role="alert" data-testid="connect-error">{refusal}</p>
				{/if}
				{#if !ghFinishing}
					<div class="actions">
						<button
							type="button"
							class="hk-btn"
							aria-disabled={ghBusy ? 'true' : undefined}
							onclick={installGitHub}
							data-testid="github-install"
							>{ghBusy ? 'Opening GitHub…' : 'Install on GitHub'}</button
						>
						<!-- eslint-disable svelte/no-navigation-without-resolve -- cancelHref is a validated dashboard path -->
						<a
							class="hk-btn-ghost"
							href={cancelHref ?? resolve('/connectors')}
							onclick={() => oncancel?.()}>Cancel</a
						>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					</div>
				{/if}
			{:else}
				{#if activeKind.steps.length > 0}
					<div class="before">
						{@render steps(activeKind.steps)}
						{#if CONSOLE[activeKind.kind]}
							<p class="console">
								<!-- eslint-disable svelte/no-navigation-without-resolve -- a provider's console URL -->
								<a
									class="hk-link hk-link--solo"
									href={CONSOLE[activeKind.kind].href}
									target="_blank"
									rel="noopener noreferrer">{CONSOLE[activeKind.kind].label}</a
								>
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
							</p>
						{/if}
					</div>
				{/if}

				<form class="hk-fields" onsubmit={save} data-testid="connect-form">
					<div>
						<label for="cn-name" class="hk-field-label">Name</label>
						<input
							id="cn-name"
							class="hk-input mono"
							bind:this={nameField}
							bind:value={name}
							oninput={() => (refusal = undefined)}
							aria-describedby="cn-name-hint"
							autocomplete="off"
							spellcheck="false"
							data-bwignore
							data-1p-ignore
							data-lpignore="true"
							data-form-type="other"
						/>
						<p class="hk-field-help" id="cn-name-hint">
							{#if nameSavedAs}
								Saved as <span class="hk-mono">{nameSavedAs}</span>.
							{/if}
							{#if sameKind.length > 0}
								You have {sameKind.map((c) => c.name).join(', ')}. {HINT.name}
							{:else}
								{HINT.name}
							{/if}
						</p>
					</div>

					{#each mainInputs as i (i.name)}
						{@render field(i, i.label, !i.required)}
					{/each}

					{#if scopeInputs.length > 0}
						<fieldset class="group" aria-describedby="scope-hint">
							<legend class="label-row">
								<span class="hk-field-label">Scopes</span>
								{#if scopeInputs.length > 1}
									<span class="tag" id="scope-hint" data-testid="scope-hint">At least one</span>
								{/if}
							</legend>
							<div class="scopes">
								{#each scopeInputs as i (i.name)}
									{@render field(i, i.label, false)}
								{/each}
							</div>
						</fieldset>
					{/if}

					{#if activeKind.has_token}
						<div>
							<label for="cn-token" class="hk-field-label">Token</label>
							<input
								id="cn-token"
								class="hk-input mono"
								type="password"
								bind:value={token}
								aria-describedby="cn-token-hint"
								autocomplete="off"
								spellcheck="false"
								data-bwignore
								data-1p-ignore
								data-lpignore="true"
								data-form-type="other"
							/>
							<div id="cn-token-hint">
								{#if hint('token')}<p class="hk-field-help">{hint('token')}</p>{/if}
								{#if activeKind.warning}
									<p class="warn">
										<svg
											class="warn-icon"
											viewBox="0 0 16 16"
											width="14"
											height="14"
											fill="none"
											stroke="currentColor"
											stroke-width="1.5"
											stroke-linecap="round"
											stroke-linejoin="round"
											aria-hidden="true"
										>
											<path d="M8 2.5 14 13H2L8 2.5Z" />
											<path d="M8 6.5v3" />
											<circle cx="8" cy="11.2" r="0.5" fill="currentColor" stroke="none" />
										</svg>
										<span>{activeKind.warning}</span>
									</p>
								{/if}
							</div>
						</div>
					{/if}

					{#if moreInputs.length > 0}
						<Disclosure bind:open={moreOpen} label="More options">
							<div class="hk-fields more-body">
								{#each moreInputs as i (i.name)}
									{@render field(i, i.label, !i.required)}
								{/each}
							</div>
						</Disclosure>
					{/if}

					{#if supportsNarrow}
						<div class="auto-read-field">
							<label class="hk-check">
								<input
									type="checkbox"
									bind:checked={autoRead}
									aria-describedby="cn-auto-read-hint"
									data-testid="connect-auto-read"
								/>
								<span>Auto-approve safe reads (metadata, logs, and repos)</span>
							</label>
							<p class="hk-field-help auto-read-help" id="cn-auto-read-hint">
								Presets, edit scopes, and sensitive data reads still ask.
							</p>
						</div>
					{/if}

					{#if refusal}
						<p class="hk-field-error" role="alert" data-testid="connect-error">{refusal}</p>
					{/if}
					<div class="actions">
						<button type="submit" class="hk-btn" aria-disabled={saving ? 'true' : undefined}
							>{saving ? 'Checking…' : 'Connect'}</button
						>
						<!-- eslint-disable svelte/no-navigation-without-resolve -- cancelHref is a validated dashboard path -->
						<a
							class="hk-btn-ghost"
							href={cancelHref ?? resolve('/connectors')}
							onclick={() => oncancel?.()}>Cancel</a
						>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					</div>
				</form>
			{/if}
		</div>
	{/if}
</LoadState>

<style>
	/* What you do at the provider first, over a rule; then the fields. */
	.before {
		padding-bottom: var(--hk-s6);
		margin-bottom: var(--hk-s6);
		border-bottom: 1px solid var(--hk-hairline);
	}
	.steps {
		counter-reset: step;
		display: grid;
		gap: var(--hk-s2);
		margin: 0;
		padding: 0;
		list-style: none;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text);
	}
	.steps li {
		counter-increment: step;
		display: grid;
		grid-template-columns: 1.375rem minmax(0, 1fr);
		gap: var(--hk-s3);
		overflow-wrap: anywhere;
	}
	.steps li::before {
		content: counter(step);
		display: grid;
		place-items: center;
		width: 1.375rem;
		height: 1.375rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-xs);
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.console {
		margin: var(--hk-s3) 0 0 2.125rem;
		font-size: 0.875rem;
	}
	.note {
		max-width: var(--hk-w-prose);
		margin: var(--hk-s4) 0 0;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.note:first-child {
		margin-top: 0;
	}
	.label-row {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: var(--hk-s3);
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
	/* The scope fields answer one question: a rule down their side, no box. */
	.scopes {
		display: grid;
		gap: var(--hk-s4);
		padding-left: var(--hk-s4);
		border-left: 1px solid var(--hk-hairline);
	}
	.mono {
		font-family: var(--hk-font-mono);
	}
	.hk-field-help {
		overflow-wrap: anywhere;
	}
	/* What a wide token risks: one line with an amber mark, no box. */
	.warn {
		display: flex;
		align-items: flex-start;
		gap: var(--hk-s2);
		max-width: var(--hk-w-prose);
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-2);
	}
	.warn-icon {
		flex: none;
		margin-top: 0.1875rem;
		color: var(--hk-warn-dot);
	}
	.more-body {
		padding-top: var(--hk-s3);
	}
	.auto-read-field {
		padding-top: var(--hk-s1);
	}
	.auto-read-help {
		margin-left: 1.5rem;
	}
	/* The action under the last field, 24px down: the primary, then the way out. */
	.actions {
		display: flex;
		align-items: center;
		gap: var(--hk-s2);
		margin-top: var(--hk-s1);
	}
	:not(form) > .actions {
		margin-top: var(--hk-s6);
	}
</style>
