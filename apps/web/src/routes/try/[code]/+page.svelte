<script lang="ts">
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { toast } from 'svelte-sonner';
	import { authState, onSignInLinkClick, signOut } from '$lib/auth.svelte';
	import { billingStore } from '$lib/billing.svelte';
	import { billingRedeemPass, getMe, publicPass } from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { gbs, sizeGB } from '$lib/format';
	import { isTryReturn, signinHref, type TryReturn } from '$lib/signin';
	import { title } from '$lib/title';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import type { Me, PublicPass } from '$lib/api/types';

	let code = $derived((page.params.code ?? '').trim().toLowerCase());
	let info = $state<PublicPass | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let me = $state<Me | undefined>(undefined);
	let meLoaded = $state(false);
	let redeeming = $state(false);
	let redeemError = $state<string | undefined>(undefined);

	const trialDay = (iso: string) =>
		new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'long', timeZone: 'UTC' });

	const egressFigure = (n: number) => (n >= 1000 && n % 1000 === 0 ? sizeGB(n) : gbs(n));

	const planLabel = (id: string | null | undefined) => {
		if (!id) return '';
		if (id === 'own') return 'Own hardware';
		return id.charAt(0).toUpperCase() + id.slice(1);
	};

	let tryPath = $derived.by((): TryReturn | undefined => {
		const path = `/try/${code}`;
		return isTryReturn(path) ? path : undefined;
	});

	let signInUrl = $derived(signinHref(tryPath));

	let unavailableReason = $derived.by(() => {
		switch (info?.status) {
			case 'exhausted':
				return 'This pass has no uses left.';
			case 'expired':
				return 'This pass expired.';
			case 'revoked':
				return 'This pass is inactive.';
			case 'not_found':
				return 'No pass matches this link.';
			default:
				return undefined;
		}
	});

	let activeSelfPass = $derived(
		info?.status === 'exhausted' && me?.billing.pass?.active ? me.billing.pass : undefined
	);

	let accountBlock = $derived.by(
		(): { text: string; route: '/projects' | '/billing'; label: string } | undefined => {
			if (!me) return undefined;
			if (me.billing.status === 'exempt') {
				return {
					text: 'This account is billing-exempt.',
					route: '/projects',
					label: 'Open projects'
				};
			}
			if (me.billing.status === 'suspended') {
				return {
					text: 'This account is suspended.',
					route: '/billing',
					label: 'Open billing'
				};
			}
			if (me.billing.plan) {
				return {
					text: `Your account is on ${planLabel(me.billing.plan)}.`,
					route: '/billing',
					label: 'Open billing'
				};
			}
			if (me.billing.pass?.active) {
				return {
					text: `Your ${planLabel(me.billing.pass.plan)} pass runs until ${trialDay(me.billing.pass.ends_at)}.`,
					route: '/projects',
					label: 'Open projects'
				};
			}
			return undefined;
		}
	);

	let accountLabel = $derived(me?.email || me?.handle || '');

	async function loadPass(targetCode = code) {
		loadError = undefined;
		redeemError = undefined;
		info = undefined;
		try {
			const res = await publicPass(targetCode);
			if (targetCode === code) info = res;
		} catch (err) {
			if (targetCode === code) loadError = loadErrorText(err, 'Could not load this pass.');
		}
	}

	async function loadMe() {
		try {
			me = await getMe();
			billingStore.setMe(me);
		} catch {
			me = undefined;
		} finally {
			meLoaded = true;
		}
	}

	$effect(() => {
		const target = code;
		if (target) void loadPass(target);
	});

	$effect(() => {
		if (authState.authenticated === true && !meLoaded) {
			void loadMe();
		} else if (authState.authenticated === false) {
			me = undefined;
			meLoaded = false;
		}
	});

	async function activate() {
		if (redeeming || !info || info.status !== 'available') return;
		redeeming = true;
		redeemError = undefined;
		try {
			const { pass } = await billingRedeemPass(code);
			await billingStore.refresh({ passive: false });
			toast.success(`${planLabel(pass.plan)} pass active until ${trialDay(pass.ends_at)}.`);
			await goto(resolve('/projects'));
		} catch (err) {
			if (err instanceof ApiError) {
				redeemError = err.message;
				const reason = err.detail?.reason;
				if (reason === 'exhausted' || reason === 'expired' || reason === 'revoked') {
					void loadPass(code);
				}
			} else {
				toastApiError(err, 'Could not activate the pass.');
			}
		} finally {
			redeeming = false;
		}
	}
</script>

<svelte:head>
	<title>{title(info?.plan_name ? `${info.plan_name} pass` : 'Pass')}</title>
</svelte:head>

<main id="main" tabindex="-1" class="frame try-page">
	{#if !info || (info.status === 'exhausted' && authState.authenticated === true && !meLoaded)}
		<LoadState
			status={loadError ? 'failed' : 'loading'}
			error={loadError}
			onretry={() => loadPass(code)}
		/>
	{:else if activeSelfPass}
		<section class="try-card" data-testid="pass-active-self">
			<p class="hk-label">Pass</p>
			<h1 class="hk-h2 try-title">{planLabel(activeSelfPass.plan)}</h1>
			<p class="try-lead">
				Your {planLabel(activeSelfPass.plan)} pass runs until {trialDay(activeSelfPass.ends_at)}.
			</p>
			<div class="try-actions">
				<a href={resolve('/projects')} class="hk-btn">Open projects</a>
			</div>
			{#if accountLabel}
				<p class="try-account-row">
					Signed in as {accountLabel} ·
					<button type="button" class="try-signout" onclick={() => void signOut()}>Sign out</button>
				</p>
			{/if}
		</section>
	{:else if unavailableReason}
		<section class="try-card" data-testid="pass-unavailable">
			<p class="hk-label">Pass</p>
			<h1 class="hk-h2 try-title">
				{info.status === 'not_found' ? 'Pass not found' : 'Pass unavailable'}
			</h1>
			<p class="try-lead">{unavailableReason}</p>
			<div class="try-actions">
				{#if authState.authenticated}
					<a href={resolve('/billing')} class="hk-btn-secondary">Open billing</a>
				{:else}
					<a href={resolve('/')} class="hk-btn-secondary">Back to repose</a>
				{/if}
			</div>
		</section>
	{:else}
		<section class="try-card" data-testid="pass-card">
			<p class="hk-label">Pass</p>
			<h1 class="hk-h2 try-title">{info.plan_name}</h1>
			<p class="try-lead">
				{info.days} days free. No card; when it ends, machines stop and snapshots stay 30 days.
			</p>

			<dl class="hk-facts hk-facts--row try-facts">
				<div>
					<dt>Memory</dt>
					<dd>{gbs(info.memory_gb ?? 0)}</dd>
				</div>
				<div>
					<dt>Disk</dt>
					<dd>{gbs(info.disk_gb ?? 0)}</dd>
				</div>
				<div>
					<dt>Egress</dt>
					<dd>{egressFigure(info.egress_gb ?? 0)}</dd>
				</div>
			</dl>

			{#if redeemError}
				<div class="hk-banner hk-banner--err try-banner" role="alert" data-testid="pass-error">
					<p>{redeemError}</p>
				</div>
			{/if}

			{#if authState.authenticated === undefined || (authState.authenticated && !meLoaded)}
				<div class="try-actions">
					<button type="button" class="hk-btn" aria-disabled="true">Checking account…</button>
				</div>
			{:else if !authState.authenticated}
				<div class="try-actions">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- signinHref resolves /signin -->
					<a
						href={signInUrl}
						class="hk-btn"
						onclick={(e) => onSignInLinkClick(e, tryPath)}
						data-testid="pass-signin">Sign in to activate</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</div>
			{:else if accountBlock}
				<div class="hk-banner hk-banner--info try-banner" role="status" data-testid="pass-blocked">
					<p>{accountBlock.text}</p>
					<a href={resolve(accountBlock.route)} class="hk-banner-action">{accountBlock.label}</a>
				</div>
				{#if accountLabel}
					<p class="try-account-row">
						Signed in as {accountLabel} ·
						<button type="button" class="try-signout" onclick={() => void signOut()}
							>Sign out</button
						>
					</p>
				{/if}
			{:else}
				<div class="try-actions">
					<button
						type="button"
						class="hk-btn"
						aria-disabled={redeeming ? 'true' : undefined}
						onclick={activate}
						data-testid="pass-activate"
					>
						{redeeming ? 'Activating…' : 'Activate pass'}
					</button>
				</div>
				{#if accountLabel}
					<p class="try-account-row">
						Signed in as {accountLabel} ·
						<button type="button" class="try-signout" onclick={() => void signOut()}
							>Sign out</button
						>
					</p>
				{/if}
			{/if}
		</section>
	{/if}
</main>

<style>
	.try-page {
		padding-top: 3rem;
		padding-bottom: 4rem;
		max-width: 40rem;
	}
	.try-card {
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
		padding: 2rem;
	}
	@media (max-width: 639.98px) {
		.try-page {
			padding-top: 1.5rem;
		}
		.try-card {
			padding: 1.5rem 1.25rem;
		}
	}
	.try-title {
		margin: 0.25rem 0 0;
	}
	.try-lead {
		margin: 0.75rem 0 0;
		font-size: 0.9375rem;
		line-height: 1.5;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.try-facts {
		margin-top: 1.5rem;
		padding-top: 1.25rem;
		border-top: 1px solid var(--hk-hairline);
		grid-template-columns: repeat(3, minmax(0, 1fr));
	}
	@media (max-width: 479.98px) {
		.try-facts {
			gap: 0.75rem;
		}
	}
	.try-banner {
		margin-top: 1.5rem;
	}
	.try-actions {
		margin-top: 1.75rem;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.75rem 1rem;
	}
	@media (max-width: 479.98px) {
		.try-actions :global(.hk-btn),
		.try-actions :global(.hk-btn-secondary) {
			width: 100%;
			justify-content: center;
		}
	}
	.try-account-row {
		margin: 1rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.try-signout {
		border: 0;
		background: none;
		padding: 0;
		font: inherit;
		color: var(--hk-text-2);
		text-decoration: underline;
		text-underline-offset: 2px;
		cursor: pointer;
	}
	.try-signout:hover {
		color: var(--hk-text);
	}
</style>
