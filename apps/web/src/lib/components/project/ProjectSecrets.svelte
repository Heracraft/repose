<!--
  A project's secrets, under Secrets on its Config tab (DECISIONS I-697,
  I-841): names and when each changed, Delete… in a ConfirmDialog, and
  "Add secret" in SecretDialog. Under them, the account's secrets, which
  reach this machine too; a name the project sets itself is struck there.
  Values never come back from the api, so none is ever in the page.
-->
<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { listSecrets, putSecret, deleteSecret, listAccountSecrets } from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { ApiError } from '$lib/api/errors';
	import SecretDialog from '$lib/components/SecretDialog.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { clockTime, dateTime } from '$lib/format';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import { focusAfterRender } from '$lib/focus';
	import type { SecretMeta } from '$lib/api/types';

	let { projectId, projectName }: { projectId: string; projectName?: string } = $props();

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

	let secrets = $state<SecretMeta[] | undefined>(undefined);
	let account = $state<SecretMeta[]>([]);
	let own = $derived(new Set((secrets ?? []).map((s) => s.name)));
	let loadFailed = $state(false);
	let loadError = $state<string | undefined>(undefined);

	let adding = $state(false);
	let deleting = $state<string | undefined>(undefined);
	let confirming = $state<string | undefined>(undefined);

	async function load() {
		try {
			[secrets, account] = await Promise.all([
				listSecrets(projectId),
				listAccountSecrets().catch(() => account)
			]);
			loadFailed = false;
		} catch (err) {
			if (secrets === undefined) {
				loadFailed = true;
				loadError = loadErrorText(err, 'Could not load secrets.');
			} else {
				toastApiError(err, 'Could not load secrets.');
			}
		}
	}

	onMount(async () => {
		await load();
		if (location.hash === '#secrets') {
			await tick();
			document.getElementById('secrets')?.scrollIntoView({ block: 'start' });
		}
	});

	async function onAdd(name: string, base64: string): Promise<string | undefined> {
		try {
			await putSecret(projectId, name, base64);
			toast.success(`Stored ${name}.`);
			adding = false;
			await load();
			void focusAfterRender('secret-add-open');
			return undefined;
		} catch (err) {
			if (err instanceof ApiError && err.code === 'invalid') return err.message;
			toastApiError(err, 'Could not store the secret.');
			return 'Could not store the secret. Try again.';
		}
	}

	function replaces(n: string): string | undefined {
		const p = projectName ?? 'This project';
		if (own.has(n)) return `Replaces ${p}’s current ${n}.`;
		if (account.some((s) => s.name === n)) return `${p} uses it in place of your account’s ${n}.`;
		return undefined;
	}

	async function onDelete(n: string) {
		deleting = n;
		try {
			await deleteSecret(projectId, n);
			confirming = undefined;
			await load();
		} catch (err) {
			toastApiError(err, 'Could not delete the secret.');
		} finally {
			deleting = undefined;
		}
	}

	function shortDate(iso: string): string {
		const d = new Date(iso);
		const sameYear = d.getFullYear() === new Date().getFullYear();
		return sameYear
			? `${MONTHS[d.getMonth()]} ${d.getDate()}, ${clockTime(iso)}`
			: `${MONTHS[d.getMonth()]} ${d.getDate()}, ${d.getFullYear()}`;
	}
</script>

{#snippet secretName(n: string)}{#each n.split('_') as part, i (i)}{#if i > 0}_<wbr
			/>{/if}{part}{/each}{/snippet}

<section class="hk-section hk-col-form" id="secrets" aria-labelledby="secrets-title">
	<div class="hk-section-head">
		<h2 id="secrets-title" class="hk-h2-app">
			Secrets{#if secrets && secrets.length > 0}<span class="hk-count"
					><span class="hk-sr">, </span>{secrets.length}</span
				>{/if}
		</h2>
		{#if secrets}
			<button
				type="button"
				id="secret-add-open"
				class="hk-btn hk-btn-sm"
				aria-haspopup="dialog"
				onclick={() => (adding = true)}>Add secret</button
			>
		{/if}
	</div>

	<LoadState
		status={secrets !== undefined ? 'ready' : loadFailed ? 'failed' : 'loading'}
		onretry={load}
		error={loadError}
		shape="rows"
	>
		{#if secrets && secrets.length === 0}
			<div class="hk-empty-row">
				<h3 class="hk-empty-title">You have no secrets on {projectName ?? 'this project'}.</h3>
			</div>
		{:else if secrets}
			<table class="hk-table hk-list" aria-label="Secrets">
				<thead>
					<tr>
						<th scope="col">Name</th>
						<th scope="col" class="hk-cell-fit hk-desk">Updated</th>
						<th scope="col" class="hk-cell-act"><span class="hk-sr">Delete</span></th>
					</tr>
				</thead>
				<tbody>
					{#each secrets as s (s.name)}
						<tr>
							<td class="hk-cell-name">
								<span class="hk-mono">{@render secretName(s.name)}</span>
								<span class="hk-row-sub" title={dateTime(s.updated_at)}
									>{shortDate(s.updated_at)}</span
								>
							</td>
							<td class="hk-cell-fit hk-desk" title={dateTime(s.updated_at)}
								>{shortDate(s.updated_at)}</td
							>
							<td class="hk-cell-act">
								<button
									type="button"
									id={`delete-${s.name}`}
									class="hk-btn-ghost hk-btn-sm"
									aria-label={`Delete ${s.name}`}
									onclick={() => (confirming = s.name)}>Delete…</button
								>
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}

		{#if secrets && account.length > 0}
			<!-- What the project also gets, from the account: read only here. -->
			<div class="acct" data-testid="account-secrets">
				<div class="acct-head">
					<h3 class="hk-group-label">From your account</h3>
					<a class="hk-link hk-link--solo hk-tap" href={resolve('/settings/secrets')}
						>Account secrets</a
					>
				</div>
				<ul class="acct-list">
					{#each account as s (s.name)}
						<li class="hk-row">
							<span class="sname" class:overridden={own.has(s.name)}
								>{@render secretName(s.name)}</span
							>
							{#if own.has(s.name)}<span class="soverride">Overridden by this project</span>{/if}
						</li>
					{/each}
				</ul>
			</div>
		{/if}
	</LoadState>
</section>

<SecretDialog
	open={adding}
	mode="add"
	target={projectName}
	existing={replaces}
	onsave={onAdd}
	onclose={() => {
		adding = false;
		void focusAfterRender('secret-add-open');
	}}
/>

<ConfirmDialog
	open={!!confirming}
	title={confirming ? `Delete ${confirming}?` : 'Delete secret?'}
	description="Running processes that already read this secret keep their copy until they restart."
	confirmLabel="Delete"
	cancelLabel="Keep it"
	busyLabel="Deleting…"
	busy={!!confirming && deleting === confirming}
	tone="danger"
	testid="confirm-delete-secret"
	onconfirm={() => confirming && void onDelete(confirming)}
	onclose={() => (confirming = undefined)}
/>

<style>
	.sname {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		font-weight: 500;
		overflow-wrap: anywhere;
	}
	/* A group inside the section: 24px under the project's own list. */
	.acct {
		margin-top: var(--hk-group-gap);
	}
	.acct-head {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: var(--hk-s4);
		margin-bottom: var(--hk-s2);
		font-size: 0.8125rem;
	}
	.acct-list {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.acct-list li {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: space-between;
		gap: var(--hk-s1) var(--hk-s4);
		border-top: 1px solid var(--hk-hairline);
		line-height: 1.25rem;
	}
	.overridden {
		color: var(--hk-text-3);
		text-decoration: line-through;
	}
	.soverride {
		white-space: nowrap;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
</style>
