<!--
  Settings → API tokens (DECISIONS I-1314..I-1322, round 2):
  no redundant H2 under the API tokens tab; Create token uses Dialog,
  Revoke uses ConfirmDialog, and names/dates keep crisp Inter tabular figures
  with Geist Mono reserved for token prefixes and scope keys.
-->
<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { listTokens, createToken, deleteToken } from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { ApiError, errorText } from '$lib/api/errors';
	import { dateOnly, relativeTime } from '$lib/format';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { focusAfterRender } from '$lib/focus';
	import { checkTokenName, savedAsPreview } from '$lib/names';
	import { projectsStore } from '$lib/projects.svelte';
	import { TOKEN_SCOPES, type ApiToken, type TokenScope } from '$lib/api/types';

	const EXPIRIES = [
		{ days: 7, label: '7 days' },
		{ days: 30, label: '30 days' },
		{ days: 90, label: '90 days' },
		{ days: 365, label: '365 days' }
	];
	const MONTHS = [
		'Jan',
		'Feb',
		'Mar',
		'Apr',
		'May',
		'Jun',
		'Jul',
		'Aug',
		'Sep',
		'Oct',
		'Nov',
		'Dec'
	];

	function prettyDate(iso: string): string {
		const d = new Date(iso);
		return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${d.getFullYear()}`;
	}

	let tokens = $state<ApiToken[] | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let deleting = $state<string | undefined>(undefined);
	let confirming = $state<string | undefined>(undefined);

	let open = $state(false);
	let name = $state('');
	let scopes = $state<TokenScope[]>(['read']);
	let projectId = $state('');
	let days = $state(30);
	let saving = $state(false);
	let nameError = $state<string | undefined>(undefined);
	let scopeError = $state<string | undefined>(undefined);
	let createError = $state<string | undefined>(undefined);
	let made = $state<ApiToken | undefined>(undefined);
	let nameField = $state<HTMLInputElement | undefined>(undefined);

	let nameCheck = $derived(checkTokenName(name));
	let savedAs = $derived(savedAsPreview(name, nameCheck));

	let live = $derived((tokens ?? []).filter((t) => !t.revoked_at));
	let revoked = $derived((tokens ?? []).filter((t) => !!t.revoked_at));
	let projects = $derived(projectsStore.list ?? []);

	async function load() {
		try {
			tokens = await listTokens();
			loadError = undefined;
		} catch (err) {
			if (tokens === undefined) loadError = loadErrorText(err, 'Could not load tokens.');
			else toastApiError(err, 'Could not load tokens.');
		}
	}

	onMount(() => {
		void load();
		void projectsStore.refresh();
	});

	$effect(() => {
		if (!open) reset();
	});

	function reset() {
		name = '';
		scopes = ['read'];
		projectId = '';
		days = 30;
		saving = false;
		nameError = undefined;
		scopeError = undefined;
		createError = undefined;
		made = undefined;
	}

	function close() {
		open = false;
		void focusAfterRender('token-create-open');
	}

	function toggle(s: TokenScope, on: boolean) {
		scopes = on ? [...scopes, s] : scopes.filter((x) => x !== s);
		if (scopes.length) scopeError = undefined;
	}

	async function create() {
		if (saving) return;
		const checked = checkTokenName(name);
		const n = checked.value;
		nameError = checked.error;
		scopeError = scopes.length ? undefined : 'Pick at least one.';
		createError = undefined;
		if (nameError) nameField?.focus();
		if (nameError || scopeError) return;
		saving = true;
		try {
			const ordered = TOKEN_SCOPES.map((s) => s.name).filter((s) => scopes.includes(s));
			made = await createToken({
				name: n,
				scopes: ordered,
				project_id: projectId || undefined,
				expires_in_days: days
			});
			await load();
			void tick().then(() => document.getElementById('token-done')?.focus());
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict') {
				nameError = `You already have a token named ${n}.`;
			} else if (
				err instanceof ApiError &&
				err.code === 'invalid' &&
				err.detail?.reason === 'name'
			) {
				nameError = err.message;
			} else if (
				err instanceof ApiError &&
				err.code === 'invalid' &&
				err.detail?.reason === 'scopes'
			) {
				scopeError = err.message;
			} else {
				createError = errorText(err, 'Could not make the token.');
			}
		} finally {
			saving = false;
		}
	}

	function keep(n: string) {
		confirming = undefined;
		void focusAfterRender(`token-delete-${n}`);
	}

	async function onDelete(n: string) {
		if (deleting) return;
		deleting = n;
		const names = live.map((t) => t.name);
		const at = names.indexOf(n);
		const after = [names[at + 1], names[at - 1]].filter(Boolean).map((m) => `token-delete-${m}`);
		try {
			await deleteToken(n);
			confirming = undefined;
			await load();
			void focusAfterRender(...after, 'token-create-open');
		} catch (err) {
			toastApiError(err, 'Could not revoke the token.');
		} finally {
			deleting = undefined;
		}
	}

	function reach(t: ApiToken): string {
		return t.project ? (t.project.slug ?? t.project.id) : 'All projects';
	}

	function ends(t: ApiToken): string {
		if (t.revoked_at) return `Revoked ${relativeTime(t.revoked_at)}`;
		if (new Date(t.expires_at).getTime() <= Date.now())
			return `Expired ${relativeTime(t.expires_at)}`;
		return prettyDate(t.expires_at);
	}

	function used(t: ApiToken): string {
		return t.last_used_at ? relativeTime(t.last_used_at) : 'Never';
	}
</script>

{#snippet tokenRow(t: ApiToken)}
	<tr class:gone={!!t.revoked_at}>
		<td class="hk-cell-name">
			{t.name}
			<span class="hk-row-sub hk-row-sub--always prefix">{t.prefix}…</span>
			<span class="hk-row-sub"
				>{t.scopes.join(', ')} · {reach(t)} · {t.revoked_at ? ends(t) : `expires ${ends(t)}`}</span
			>
		</td>
		<td class="hk-desk scopes">{t.scopes.join(', ')}</td>
		<td class="hk-cell-fit hk-desk">{reach(t)}</td>
		<td
			class="hk-cell-fit hk-desk"
			title={t.revoked_at ? dateOnly(t.revoked_at) : dateOnly(t.expires_at)}>{ends(t)}</td
		>
		<td class="hk-cell-fit hk-desk">{used(t)}</td>
		<td class="hk-cell-act">
			{#if !t.revoked_at}
				<button
					type="button"
					id={`token-delete-${t.name}`}
					class="hk-btn-ghost hk-btn-sm"
					aria-label={`Revoke ${t.name}…`}
					onclick={() => (confirming = t.name)}>Revoke…</button
				>
			{/if}
		</td>
	</tr>
{/snippet}

{#snippet doneFooter()}
	<button type="button" id="token-done" class="hk-btn" onclick={close}>Done</button>
{/snippet}

<section id="tokens" aria-label="API tokens">
	<div class="hk-section-head">
		<p>
			You give a token to a script or an agent that calls the API as you.
			<a class="hk-link" href={resolve('/docs/[slug]', { slug: 'api' })}>API docs</a>
		</p>
		{#if tokens}
			<button
				type="button"
				id="token-create-open"
				class="hk-btn hk-btn-sm"
				aria-haspopup="dialog"
				onclick={() => (open = true)}>Create token</button
			>
		{/if}
	</div>
	<LoadState
		status={tokens !== undefined ? 'ready' : loadError ? 'failed' : 'loading'}
		error={loadError}
		onretry={load}
		shape="rows"
	>
		{#if tokens && tokens.length === 0}
			<div class="hk-empty-row">
				<h3 class="hk-empty-title">You have no API tokens.</h3>
			</div>
		{:else if tokens}
			<table class="hk-table hk-list" data-testid="api-tokens" aria-label="API tokens">
				<thead>
					<tr>
						<th scope="col">Name</th>
						<th scope="col" class="hk-desk">Scopes</th>
						<th scope="col" class="hk-cell-fit hk-desk">Project</th>
						<th scope="col" class="hk-cell-fit hk-desk">Expires</th>
						<th scope="col" class="hk-cell-fit hk-desk">Last used</th>
						<th scope="col" class="hk-cell-act"><span class="hk-sr">Revoke</span></th>
					</tr>
				</thead>
				<tbody>
					{#each live as t (t.id)}
						{@render tokenRow(t)}
					{:else}
						<tr>
							<td colspan="6" class="none-live">You have no active token.</td>
						</tr>
					{/each}
				</tbody>
				{#if revoked.length > 0}
					<tbody class="revoked">
						<tr class="group">
							<th scope="colgroup" colspan="6" class="hk-group-label"
								>Revoked<span class="hk-count">{revoked.length}</span></th
							>
						</tr>
						{#each revoked as t (t.id)}
							{@render tokenRow(t)}
						{/each}
					</tbody>
				{/if}
			</table>
		{/if}
	</LoadState>
</section>

<Dialog
	bind:open
	title={made ? made.name : 'Create a token'}
	size="md"
	onsubmit={made ? undefined : create}
	submitLabel={made ? undefined : 'Create'}
	busy={saving}
	busyLabel="Creating…"
	footer={made ? doneFooter : undefined}
	testid="token-dialog"
	onclose={close}
>
	{#if !made}
		<div class="sheet-fields">
			<div class="tok-field">
				<label for="tdlg-name" class="hk-field-label">Name</label>
				<input
					id="tdlg-name"
					class="hk-input"
					bind:this={nameField}
					bind:value={name}
					oninput={() => {
						nameError = undefined;
						createError = undefined;
					}}
					autocomplete="off"
					data-bwignore
					data-1p-ignore
					data-lpignore="true"
					data-form-type="other"
					spellcheck="false"
					placeholder="ci"
					data-autofocus
					aria-invalid={nameError ? 'true' : undefined}
					aria-describedby={nameError
						? 'tdlg-name-error'
						: savedAs
							? 'tdlg-name-saved'
							: undefined}
				/>
				{#if nameError}
					<p id="tdlg-name-error" class="hk-field-error">{nameError}</p>
				{:else if savedAs}
					<p id="tdlg-name-saved" class="hk-field-help">
						Saved as <span class="hk-mono">{savedAs}</span>
					</p>
				{/if}
			</div>
			<fieldset
				class="tok-field scopes"
				aria-describedby={scopeError ? 'tdlg-scope-error' : undefined}
			>
				<legend class="hk-field-label">Scopes</legend>
				{#each TOKEN_SCOPES as s (s.name)}
					<label class="hk-check scope">
						<input
							type="checkbox"
							checked={scopes.includes(s.name)}
							onchange={(e) => toggle(s.name, e.currentTarget.checked)}
						/>
						<span
							><span class="scope-name">{s.name}</span>
							<span class="scope-means">{s.means}</span></span
						>
					</label>
				{/each}
				{#if scopeError}<p id="tdlg-scope-error" class="hk-field-error">{scopeError}</p>{/if}
			</fieldset>
			<div class="two">
				<div class="tok-field">
					<label for="tdlg-project" class="hk-field-label">Project</label>
					<select id="tdlg-project" class="hk-select" bind:value={projectId}>
						<option value="">All projects</option>
						{#each projects as p (p.id)}
							<option value={p.id}>{p.slug}</option>
						{/each}
					</select>
				</div>
				<div class="tok-field">
					<label for="tdlg-expires" class="hk-field-label">Expires in</label>
					<select id="tdlg-expires" class="hk-select" bind:value={days}>
						{#each EXPIRIES as x (x.days)}
							<option value={x.days}>{x.label}</option>
						{/each}
					</select>
				</div>
			</div>
			{#if createError}
				<p class="hk-field-error" role="alert" data-testid="token-create-error">
					{createError}
				</p>
			{/if}
		</div>
	{:else}
		<div class="sheet-fields">
			<p class="tdlg-once">Copy it now. You see it once.</p>
			<div data-testid="token-value">
				<CodeCopy command={made.token ?? ''} what="the token" />
			</div>
			<p class="tdlg-facts">
				{made.scopes.join(', ')} · {reach(made)} · until {prettyDate(made.expires_at)}
			</p>
		</div>
	{/if}
</Dialog>

{#if confirming}
	{@const targetName = confirming}
	<ConfirmDialog
		open={!!confirming}
		title={`Revoke ${targetName}?`}
		description="You stop every call with this token from now on."
		confirmLabel="Revoke"
		cancelLabel="Keep it"
		tone="danger"
		busy={deleting === targetName}
		busyLabel="Revoking…"
		testid="confirm-revoke-token"
		onconfirm={() => onDelete(targetName)}
		onclose={() => keep(targetName)}
	/>
{/if}

<style>
	/* Scopes may be six words long: one line while the frame holds it, wrapping under that. */
	.scopes {
		min-width: 9rem;
		color: var(--hk-text-2);
	}
	.prefix {
		font-family: var(--hk-font-mono);
	}
	/* A revoked token reads quieter than a live one. */
	tr.gone :global(td.hk-cell-name),
	tr.gone td {
		color: var(--hk-text-3);
	}
	.none-live {
		color: var(--hk-text-3);
	}
	/* "Revoked 3": a label over its rows, inside the one table. */
	.group th {
		padding: var(--hk-s6) 0 var(--hk-s2);
		border: 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.sheet-fields {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 1.125rem;
	}
	.tok-field {
		display: grid;
		gap: 0.375rem;
		min-width: 0;
	}
	.tok-field .hk-field-label,
	.tok-field .hk-field-help {
		margin: 0;
	}
	fieldset.tok-field {
		margin: 0;
		padding: 0;
		border: 0;
	}
	.scopes legend {
		margin-bottom: 0.375rem;
	}
	.scope {
		align-items: flex-start;
		padding-block: 0.125rem;
	}
	.scope > input {
		margin-top: calc((1.6 * 0.8125rem - 1rem) / 2);
	}
	.scope > span {
		display: grid;
		grid-template-columns: 4.5rem 1fr;
		column-gap: 0.5rem;
		font-size: 0.8125rem;
		line-height: 1.6;
	}
	@media (max-width: 479.98px) {
		.scope > span {
			display: inline;
		}
	}
	.scope-name {
		font-family: var(--hk-font-mono);
	}
	.scope-means {
		color: var(--hk-text-3);
	}
	.two {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 1rem;
	}
	@media (max-width: 479.98px) {
		.two {
			grid-template-columns: 1fr;
		}
	}
	.tdlg-once {
		margin: 0;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.tdlg-facts {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
</style>
