<script lang="ts">
	import './layout.css';
	import { onMount, setContext } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { afterNavigate, goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { Toaster } from 'svelte-sonner';
	import {
		authState,
		initAuth,
		onSignInLinkClick,
		rememberPrivateReturn,
		startAutoSignIn
	} from '$lib/auth.svelte';
	import { autoSignInTargetOf, isPrivatePath, privateRouteAction, signinHref } from '$lib/signin';
	import { reachability } from '$lib/api/reachability.svelte';
	import { init as initTheme, theme } from '$lib/theme.svelte';
	import SiteHeader from '$lib/components/SiteHeader.svelte';
	import SiteFooter from '$lib/components/SiteFooter.svelte';
	import LoadState from '$lib/components/LoadState.svelte';
	import AppBoundary from '$lib/components/AppBoundary.svelte';
	import DashRail from '$lib/components/DashRail.svelte';
	import { legacyTarget } from '$lib/legacyUrls';
	import { pageView, start as startAnalytics } from '$lib/analytics';
	import { billingStore } from '$lib/billing.svelte';
	import { DASH, type DashContext } from '$lib/dash';
	import { workspaceMode } from '$lib/workspace/mode.svelte';

	let { children } = $props();

	let workspace = $derived(
		page.url.pathname === '/workspace' || page.url.pathname.startsWith('/workspace/')
	);

	// Routes reachable while signed out: these, /docs and /try (pass links).
	const PUBLIC_PATHS = new Set(['/', '/download', '/callback', '/terms', '/privacy', '/refunds']);
	function isPublic(path: string): boolean {
		return (
			PUBLIC_PATHS.has(path) ||
			path === '/docs' ||
			path.startsWith('/docs/') ||
			path.startsWith('/try/')
		);
	}
	const isPrivate = isPrivatePath;

	onMount(() => {
		const isWs =
			window.location.pathname === '/workspace' ||
			window.location.pathname.startsWith('/workspace/');
		if (isWs) {
			void workspaceMode.detect().then((mode) => {
				if (mode === 'hosted') {
					void initAuth();
				}
			});
		} else {
			void initAuth();
		}
		return initTheme();
	});

	$effect(() => {
		if (!workspace || workspaceMode.resolved) return;
		void workspaceMode.detect().then((mode) => {
			if (mode === 'hosted' && authState.authenticated === undefined) {
				void initAuth();
			}
		});
	});

	function skipToMain(e: MouseEvent) {
		const main = document.querySelector('main');
		if (!main) return;
		e.preventDefault();
		main.tabIndex = -1;
		main.focus();
	}

	let autoSignInTarget = $state<string | undefined>(undefined);
	let signInFallback = $state(false);

	$effect(() => {
		if (workspace && workspaceMode.mode !== 'hosted') return;
		if (authState.authenticated === undefined) return;
		const action = privateRouteAction({
			url: page.url,
			authenticated: authState.authenticated,
			suppressed: authState.autoSignInSuppressed
		});
		if (action.kind === 'public') {
			authState.autoSignInSuppressed = false;
			autoSignInTarget = undefined;
			signInFallback = false;
			return;
		}
		if (action.kind === 'authenticated') {
			autoSignInTarget = undefined;
			signInFallback = false;
			return;
		}
		if (action.kind === 'fallback') {
			if (action.target) rememberPrivateReturn(action.target);
			signInFallback = true;
			return;
		}
		const target = action.target;
		if (autoSignInTarget === target) return;
		autoSignInTarget = target;
		signInFallback = false;
		void startAutoSignIn(target)
			.catch(() => false)
			.then((started) => {
				if (!started && autoSignInTarget === target) {
					rememberPrivateReturn(target);
					signInFallback = true;
				}
			});
	});

	afterNavigate(({ to }) => {
		const target = to ? legacyTarget(to.url) : null;
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- legacyTarget answers a same-origin path built from the table
		if (target) void goto(target, { replaceState: true, noScroll: false });
		if (target || !to) return;
		startAnalytics();
		pageView(to.url);
	});

	let showChildren = $derived(authState.authenticated === true || !isPrivate(page.url.pathname));
	let dashboard = $derived(
		!workspace &&
			((isPrivate(page.url.pathname) && authState.authenticated !== false) ||
				(authState.authenticated === true && !isPublic(page.url.pathname)))
	);

	const strip = new MediaQuery('max-width: 1023.98px');
	const mobileToaster = new MediaQuery('max-width: 767.98px');
	let billingLate = $state(false);
	onMount(() => {
		const t = setTimeout(() => (billingLate = true), 2500);
		return () => clearTimeout(t);
	});
	let outageH = $state(0);

	let holdMain = $derived(
		dashboard && strip.current && billingStore.mode === 'unknown' && !billingLate
	);

	let holds = $state(0);
	const dashContext: DashContext = {
		get on() {
			return dashboard;
		},
		hold() {
			holds += 1;
			let held = true;
			return () => {
				if (!held) return;
				held = false;
				holds -= 1;
			};
		}
	};
	setContext(DASH, dashContext);
</script>

<a href="#main" class="hk-skip" onclick={skipToMain}>Skip to content</a>

{#if workspace}
	<Toaster
		theme={theme.resolved}
		position={mobileToaster.current ? 'top-center' : 'bottom-right'}
		offset={mobileToaster.current ? { top: '56px' } : { right: '20px', bottom: '20px' }}
		duration={4500}
		closeButton={true}
		mobileOffset={{ top: '56px', left: '16px', right: '16px' }}
	/>
{:else}
	<Toaster
		theme={theme.resolved}
		position="bottom-right"
		offset={{
			right: '24px',
			bottom: '24px'
		}}
		mobileOffset={{
			left: '16px',
			right: '16px',
			top: '12px',
			bottom: dashboard ? 'calc(4.5rem + env(safe-area-inset-bottom, 0px))' : '20px'
		}}
	/>
{/if}

{#snippet signInPrompt()}
	<main id="main" tabindex="-1" class="frame auth-fallback" data-testid="signin-fallback">
		<h1 class="hk-h2">Sign in to continue</h1>
		<p class="auth-fallback-copy">Sign in to open {page.url.pathname}.</p>
		<div class="auth-fallback-actions">
			<!-- eslint-disable svelte/no-navigation-without-resolve -- signinHref() calls resolve('/signin') -->
			<a
				href={signinHref()}
				class="hk-btn"
				onclick={(e) => {
					const target = autoSignInTargetOf(page.url);
					if (target) rememberPrivateReturn(target);
					onSignInLinkClick(e);
				}}>Sign in</a
			>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
			<a href={resolve('/')} class="hk-btn-ghost">Back to repose</a>
		</div>
	</main>
{/snippet}

{#snippet body()}
	{#if showChildren}
		<AppBoundary>{@render children()}</AppBoundary>
	{:else if signInFallback}
		{@render signInPrompt()}
	{:else}
		<main id="main" tabindex="-1" class="auth-wait" class:frame={!dashboard}>
			<LoadState status="loading" shape="page" onretry={() => {}} />
		</main>
	{/if}
{/snippet}

{#if workspace}
	{#if workspaceMode.mode === 'local' || (workspaceMode.mode === 'hosted' && authState.authenticated === true)}
		<AppBoundary>{@render children()}</AppBoundary>
	{:else if signInFallback}
		{@render signInPrompt()}
	{:else}
		<main id="main" tabindex="-1" class="auth-wait frame">
			<LoadState status="loading" shape="page" onretry={() => {}} />
		</main>
	{/if}
{:else}
	<div class="flex min-h-dvh flex-col">
		<div id="outage" role="status" bind:offsetHeight={outageH}>
			{#if !reachability.ok}
				<div class="outage" data-reason={reachability.reason}>
					<p class="frame">
						{reachability.reason === 'network'
							? 'Cannot reach the API. Retrying…'
							: 'The API is failing right now. Retrying…'}
					</p>
				</div>
			{/if}
		</div>

		{#if dashboard}
			<!-- Signed-in application shell: docked 240px left rail on desktop,
			     48px top bar + 56px bottom tab bar on mobile. No marketing header
			     or footer; Docs, Feedback, GitHub, Theme and legal links live in
			     the Account menu. -->
			<div
				class="dash-shell"
				class:dash-shell--filling={holds > 0}
				data-dash-shell
				style:--outage-h="{outageH}px"
			>
				<DashRail />
				<div class="dash-main" class:dash-main--hold={holdMain}>
					<div class="dash-inner">
						{@render body()}
					</div>
				</div>
			</div>
		{:else}
			<SiteHeader dashboard={false} />
			<div class="flex-1">
				{@render body()}
			</div>
			<SiteFooter compact={false} />
		{/if}
	</div>
{/if}

<style>
	.outage {
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: 0.8125rem;
		font-weight: 500;
	}
	.outage p {
		margin-block: 0;
		padding-block: 0.5rem;
		text-align: center;
	}

	.dash-shell {
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: calc(100dvh - var(--outage-h, 0px));
	}
	/* The page margin is --hk-page-x (system.md): 16px on a phone, 32px from
	   640px, 48px from 1280px. overflow-x: clip keeps a child that is too
	   wide from widening the page: on a phone that zoomed the layout
	   viewport out and took the bottom bar off the screen (council r3,
	   connector-github at 390). */
	.dash-main {
		flex: 1;
		min-width: 0;
		container: dash / inline-size;
		padding-inline: var(--hk-page-x);
		overflow-x: clip;
	}
	.dash-inner {
		width: 100%;
		max-width: var(--hk-w-wide);
	}
	.dash-main--hold {
		visibility: hidden;
	}

	@media (min-width: 1024px) {
		.dash-shell {
			display: grid;
			grid-template-columns: 15rem minmax(0, 1fr);
			align-items: start;
		}
		.dash-main {
			grid-column: 2;
			grid-row: 1;
		}
	}

	.auth-wait {
		padding-top: var(--hk-page-top);
		padding-bottom: var(--hk-page-bottom);
	}
	.auth-fallback {
		padding-top: var(--hk-page-top);
		padding-bottom: var(--hk-page-bottom);
		max-width: var(--hk-w-form);
	}
	.auth-fallback-copy {
		margin: var(--hk-s2) 0 0;
		font-size: 0.9375rem;
		color: var(--hk-text-2);
	}
	.auth-fallback-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
		margin-top: var(--hk-s5);
	}
</style>
