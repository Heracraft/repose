<script lang="ts">
	// Settings → General (DECISIONS I-578, I-841, round 3): the account's facts
	// as the shared read-back list at the form width, the timezone as one of
	// them, and the two actions you cannot undo at the page's end, each behind
	// a ConfirmDialog. Sign out, Hosts and Billing live in the Account menu.
	import { onMount, tick } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { getMe, patchMe, deleteMe, revokeAllCerts } from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { signOut } from '$lib/auth.svelte';
	import { billingStore } from '$lib/billing.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import CopyButton from '$lib/hk/CopyButton.svelte';
	import { dateOnly } from '$lib/format';
	import { focusAfterRender } from '$lib/focus';
	import { title } from '$lib/title';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import type { Me } from '$lib/api/types';

	const seen = billingStore.me;
	const seenTz = seen ? seen.tz || Intl.DateTimeFormat().resolvedOptions().timeZone : '';
	let me = $state<Me | undefined>(seen);
	let tz = $state(seenTz);
	let savedTz = seenTz;
	let loadedTz = $state(seenTz);
	let deleting = $state(false);
	let revoking = $state(false);
	let loadError = $state<string | undefined>(undefined);

	let confirmRevoke = $state(false);
	let revokeTyped = $state('');
	let confirmDelete = $state(false);
	let deleteTyped = $state('');

	const supported =
		typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [];
	let timezones = $derived(
		supported.length && loadedTz && !supported.includes(loadedTz)
			? [loadedTz, ...supported]
			: supported
	);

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

	async function load() {
		try {
			const fresh = await getMe();
			me = fresh;
			billingStore.setMe(me);
			loadError = undefined;
			tz = me.tz || Intl.DateTimeFormat().resolvedOptions().timeZone;
			savedTz = tz;
			loadedTz = tz;
		} catch (err) {
			loadError = loadErrorText(err, 'Could not load settings.');
			return;
		}
		void tick().then(() => {
			const id = decodeURIComponent(location.hash.slice(1));
			// GitHub access moved to Connectors; its old address still lands on it.
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- resolve() with fragment
			if (id === 'github') void goto(resolve('/connectors') + '#github', { replaceState: true });
			else if (id) document.getElementById(id)?.scrollIntoView();
		});
		if (!me.tz && tz) {
			try {
				me = await patchMe({ tz });
			} catch {
				// Left unset; the next change of the select saves it.
			}
		}
	}

	onMount(load);

	async function saveTz() {
		const next = tz;
		try {
			me = await patchMe({ tz: next });
			savedTz = next;
			toast.success(`Timezone set to ${next}.`);
		} catch (err) {
			tz = savedTz;
			toastApiError(err, 'Could not save the timezone.');
		}
	}

	async function onRevoke() {
		revoking = true;
		try {
			const { revoked } = await revokeAllCerts();
			confirmRevoke = false;
			revokeTyped = '';
			toast.success(revoked === 1 ? '1 certificate revoked.' : `${revoked} certificates revoked.`);
			void focusAfterRender('revoke-certs-open');
		} catch (err) {
			toastApiError(err, 'Could not revoke the certificates.');
		} finally {
			revoking = false;
		}
	}

	async function onDelete() {
		deleting = true;
		try {
			await deleteMe();
			toast.success('Account deletion started. Everything is deleted in 30 days.');
			await signOut();
		} catch (err) {
			deleting = false;
			toastApiError(err, 'Could not start account deletion.');
		}
	}
</script>

<svelte:head>
	<title>{title('Settings')}</title>
</svelte:head>

<LoadState
	status={me ? 'ready' : loadError ? 'failed' : 'loading'}
	error={loadError}
	onretry={load}
	shape="rows"
>
	{#if me}
		<div class="hk-col-form">
			<section class="hk-section" id="account" aria-labelledby="account-h">
				<div class="hk-section-head">
					<h2 id="account-h" class="hk-h2-app">Account</h2>
				</div>
				<dl class="hk-facts">
					<div>
						<dt>Handle</dt>
						<dd class="fact-row">
							<span class="hk-mono">{me.handle}</span>
							<span class="fact-action">
								<CopyButton
									text={me.handle}
									label="Copy"
									ariaLabel="Copy handle"
									tone="page"
									size="sm"
								/>
							</span>
						</dd>
					</div>
					<div>
						<dt>Email</dt>
						<dd>{me.email}</dd>
					</div>
					{#if me.github_login}
						<div>
							<dt>GitHub sign-in</dt>
							<dd>{me.github_login}</dd>
						</div>
					{/if}
					<div>
						<dt>Created</dt>
						<dd class="hk-num" title={dateOnly(me.created_at)}>{prettyDate(me.created_at)}</dd>
					</div>
					<div id="timezone">
						<dt><label for="tz-select">Timezone</label></dt>
						<dd>
							{#if timezones.length}
								<select id="tz-select" class="hk-select tz" bind:value={tz} onchange={saveTz}>
									{#each timezones as z (z)}
										<option value={z}>{z}</option>
									{/each}
								</select>
							{:else}
								<input id="tz-select" class="hk-input tz" bind:value={tz} onchange={saveTz} />
							{/if}
							<p class="hk-field-help">
								Each time you run <code>repose run</code>, you update this from your laptop's
								timezone.
							</p>
						</dd>
					</div>
				</dl>
			</section>

			<section class="hk-section" aria-labelledby="security-h">
				<div class="hk-section-head">
					<h2 id="security-h" class="hk-h2-app">Security</h2>
				</div>
				<div class="danger-list">
					<div class="danger-row" id="revoke-certs">
						<div class="danger-text">
							<p class="danger-name" id="revoke-h">Revoke certificates</p>
							<p class="danger-desc">
								You close every connection your certificates opened, on any device, within 30
								seconds.
							</p>
						</div>
						<button
							type="button"
							id="revoke-certs-open"
							class="hk-btn-danger hk-btn-sm"
							onclick={() => {
								revokeTyped = '';
								confirmRevoke = true;
							}}>Revoke certificates…</button
						>
					</div>

					<div class="danger-row" id="delete-account">
						<div class="danger-text">
							<p class="danger-name" id="delete-h">Delete account</p>
							<p class="danger-desc">
								You stop every machine now. We delete everything, snapshots included, 30 days later.
							</p>
						</div>
						<button
							type="button"
							id="delete-account-open"
							class="hk-btn-danger hk-btn-sm"
							onclick={() => {
								deleteTyped = '';
								confirmDelete = true;
							}}>Delete account…</button
						>
					</div>
				</div>
			</section>
		</div>

		<ConfirmDialog
			bind:open={confirmRevoke}
			title="Revoke all certificates?"
			description="You close every connection your certificates opened, on any device, within 30 seconds."
			confirmLabel="Revoke certificates"
			cancelLabel="Keep them"
			tone="danger"
			busy={revoking}
			busyLabel="Revoking…"
			disabled={revokeTyped !== me.handle}
			onconfirm={onRevoke}
			onclose={() => {
				confirmRevoke = false;
				revokeTyped = '';
				void focusAfterRender('revoke-certs-open');
			}}
		>
			<div>
				<label for="revoke-confirm-input" class="hk-field-label"
					>Type <code>{me.handle}</code> to confirm</label
				>
				<input
					id="revoke-confirm-input"
					class="hk-input hk-mono"
					bind:value={revokeTyped}
					autocomplete="off"
					spellcheck="false"
				/>
			</div>
		</ConfirmDialog>

		<ConfirmDialog
			bind:open={confirmDelete}
			title="Delete account?"
			description="You stop every machine now. We delete everything, snapshots included, 30 days later."
			confirmLabel="Delete account"
			cancelLabel="Keep it"
			tone="danger"
			busy={deleting}
			busyLabel="Deleting…"
			disabled={deleteTyped !== me.handle}
			onconfirm={onDelete}
			onclose={() => {
				confirmDelete = false;
				deleteTyped = '';
				void focusAfterRender('delete-account-open');
			}}
		>
			<div>
				<label for="delete-confirm-input" class="hk-field-label"
					>Type <code>{me.handle}</code> to confirm</label
				>
				<input
					id="delete-confirm-input"
					class="hk-input hk-mono"
					bind:value={deleteTyped}
					autocomplete="off"
					spellcheck="false"
				/>
			</div>
		</ConfirmDialog>
	{/if}
</LoadState>

<style>
	/* A fact with its one action at the row's right end. */
	.fact-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s3);
	}
	/* The 30px button sits on the fact's 20px line without growing the row. */
	.fact-action {
		display: inline-flex;
		flex: none;
		margin-block: -0.3125rem;
	}
	.tz {
		width: 100%;
	}
	@media (min-width: 640px) {
		.tz {
			max-width: 20rem;
		}
	}

	/* Actions you cannot undo: what each does, and its button on the right. */
	.danger-list {
		border-bottom: 1px solid var(--hk-hairline);
	}
	.danger-row {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: var(--hk-s3);
		padding: var(--hk-row-y) 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.danger-row:first-child {
		border-top: 0;
		padding-top: 0;
	}
	@container dash (min-width: 640px) {
		.danger-row {
			flex-direction: row;
			align-items: center;
			justify-content: space-between;
			gap: var(--hk-col-x);
		}
	}
	.danger-text {
		min-width: 0;
	}
	.danger-name {
		margin: 0;
		font-size: 0.875rem;
		font-weight: 500;
		line-height: 1.25rem;
		color: var(--hk-text);
	}
	.danger-desc {
		margin: 0.125rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	.danger-row button {
		flex: none;
	}
</style>
