<script lang="ts">
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { authState, onSignInLinkClick } from '$lib/auth.svelte';
	import { isTryReturn, signinHref } from '$lib/signin';
	import { FEEDBACK_URL, SOURCE_URL, pricingHref } from '$lib/links';
	import Logo from './Logo.svelte';
	import AccountMenu from './AccountMenu.svelte';

	let {
		dashboard
	}: {
		/** A dashboard page: the account slot is the Account menu, and the rail or strip under the header holds the places. */
		dashboard: boolean;
	} = $props();

	/** A signed-in dashboard page: no Pricing, and below sm Docs and Feedback move into the Account menu (I-679, I-841). */
	let dash = $derived(dashboard && authState.authenticated);
	let onDocs = $derived(page.url.pathname === '/docs' || page.url.pathname.startsWith('/docs/'));
	let onDownload = $derived(page.url.pathname === '/download');
	/** The landing plays the mark's division once, where a visitor meets the
	    brand; every other page shows it still, and a pointer or keyboard
	    focus replays it anywhere (DECISIONS I-779). */
	let onLanding = $derived(page.url.pathname === '/');
	let tryReturn = $derived(isTryReturn(page.url.pathname) ? page.url.pathname : undefined);

	// The links' one look: full row height, so the
	// current one's 1px accent edge lies on the header's rule; accent when
	// current, with the edge as its non-colour cue, muted otherwise, and no
	// weight change. The focus ring is drawn inside the link, so the rule
	// under it does not cut it.
	const LINK = 'hk-navlink';
</script>

<!--
  The one header (DECISIONS I-655): every page draws this, from the root
  layout, at once, without waiting for the sign-in check, so the first
  paint is the header in its final place. Sticky on every page, on a
  full-bleed hairline, its row on the shared .frame, so the logo stands at
  the content's left edge (x=160 at 1440, x=20 at 390) wherever you are,
  and the logo goes home, to /, from every page (owner's asks).
  The items are the same everywhere and in one order: Docs, Pricing,
  Feedback, GitHub, then one account slot. Below 390px Feedback goes (the
  footer has it), so Pricing stays on every phone (I-2076), and below sm
  GitHub and the logo's word go, so the row fits a 320px phone. A dashboard page drops Pricing and below sm moves
  Docs and Feedback into the Account menu (I-679); its places are in the
  rail beside the page, or the strip under this header below 1024px
  (DashRail, I-841).
-->
<!-- eslint-disable svelte/no-navigation-without-resolve -- the logo is resolve() with a query appended -->
<header class="site-header">
	<div class="frame flex h-14 items-center justify-between gap-4">
		<!-- Signed-out and prerendered HTML links to canonical / (I-2601);
		     signed-in visitors get /?home so app.html's /projects redirect
		     shows the landing on purpose (ENG-239). -->
		<a
			href={authState.authenticated ? `${resolve('/')}?home` : resolve('/')}
			aria-label="repose, home"
			class="-m-2 flex shrink-0 items-center self-center p-2 focus-visible:-outline-offset-2"
			><span class="sm:hidden"><Logo size="sm" mark word={false} divide={onLanding} /></span><span
				class="hidden sm:inline"><Logo mark divide={onLanding} /></span
			></a
		>
		<nav aria-label="Site" class="flex h-full items-stretch gap-4 sm:gap-6">
			<a
				href={resolve('/docs')}
				aria-current={onDocs ? 'page' : undefined}
				class="{LINK} {dash ? 'max-sm:hidden' : ''}">Docs</a
			>
			{#if !dash}
				<a
					href={resolve('/download')}
					aria-current={onDownload ? 'page' : undefined}
					class="{LINK} hidden sm:flex">Download</a
				>
			{/if}
			<!-- eslint-disable svelte/no-navigation-without-resolve -- pricingHref() builds it with resolve(); the other two are off-site -->
			{#if !dash}
				<a href={pricingHref()} class={LINK}>Pricing</a>
			{/if}
			<a href={FEEDBACK_URL} class="{LINK} {dash ? 'max-sm:hidden' : 'max-[390px]:hidden'}"
				>Feedback</a
			>
			<a href={SOURCE_URL} class="{LINK} hidden sm:flex">GitHub</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
			<!-- One slot, one size: the three variants share a minimum width,
			     so the links beside it do not move when the sign-in check
			     answers. Unknown (and in the prerendered HTML) it is Sign in. -->
			<div class="flex items-center self-center">
				{#if authState.authenticated && dashboard}
					<AccountMenu />
				{:else if authState.authenticated}
					<a class="hk-btn-secondary hk-btn-sm min-w-26" href={resolve('/projects')}>Dashboard</a>
				{:else}
					<!-- A link, not a button, for the same reason the landing's
					     call to action is one: the header is in the prerendered
					     HTML, where a press before hydration did nothing
					     (DECISIONS I-864, I-878). -->
					<!-- eslint-disable svelte/no-navigation-without-resolve -- signinHref() calls resolve('/signin') (lib/signin) -->
					<a
						class="hk-btn-secondary hk-btn-sm min-w-26"
						href={signinHref(tryReturn)}
						onclick={(e) => onSignInLinkClick(e, tryReturn)}>Sign in</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
			</div>
		</nav>
	</div>
</header>

<style>
	.site-header {
		position: sticky;
		top: 0;
		z-index: 40;
		isolation: isolate;
		border-bottom: 1px solid var(--hk-hairline);
		/* Opaque: scrolled rows showed through a see-through header and
		   their text printed beside the logo (ENG-315, council r1). */
		background-color: var(--hk-bg);
	}
</style>
