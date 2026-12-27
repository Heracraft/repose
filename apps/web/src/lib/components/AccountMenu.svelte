<script lang="ts">
	import { tick, onMount } from 'svelte';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { signOut, signedInEmail } from '$lib/auth.svelte';
	import { FEEDBACK_URL, SOURCE_URL } from '$lib/links';
	import ThemeSwitch from './ThemeSwitch.svelte';

	// The account popover on every signed-in dashboard page:
	// - sidebar (desktop >= 1024px): full-width compact avatar+email trigger at
	//   the foot of the docked left rail; opens upward.
	// - topbar (phone/tablet < 1024px): 28px avatar circle in the 48px top bar
	//   (44px invisible touch hit area); opens downward right-aligned, and
	//   surfaces Hosts and Billing alongside Docs, Feedback, GitHub, Theme,
	//   legal links, and Sign out.
	let {
		placement = 'header'
	}: {
		placement?: 'header' | 'sidebar' | 'topbar';
	} = $props();

	const id = $props.id();
	let open = $state(false);
	let email = $state<string | undefined>();
	onMount(() => {
		void signedInEmail().then((e) => (email = e));
	});

	let initial = $derived(email ? email.trim().charAt(0).toUpperCase() : '');

	let wrap: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	let panel: HTMLElement | undefined = $state();

	function items(): HTMLElement[] {
		return panel
			? [...panel.querySelectorAll<HTMLElement>('a, button')].filter((el) => el.checkVisibility())
			: [];
	}

	async function show() {
		open = true;
		await tick();
		items()[0]?.focus({ preventScroll: true });
	}

	function hide(returnFocus: boolean) {
		if (!open) return;
		open = false;
		if (returnFocus) button?.focus({ preventScroll: true });
	}

	let lastHref = page.url.href;
	$effect(() => {
		const href = page.url.href;
		if (href === lastHref) return;
		lastHref = href;
		hide(wrap?.contains(document.activeElement) ?? false);
	});

	function onkeydown(e: KeyboardEvent) {
		if (!open) return;
		if (e.key === 'Escape') {
			e.preventDefault();
			hide(true);
			return;
		}
		if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
		const list = items();
		if (!list.length) return;
		e.preventDefault();
		const at = list.indexOf(document.activeElement as HTMLElement);
		const step = e.key === 'ArrowDown' ? 1 : -1;
		list[(at + step + list.length) % list.length].focus({ preventScroll: true });
	}
</script>

<svelte:window
	onpointerdown={(e) => {
		if (open && wrap && !wrap.contains(e.target as Node)) hide(false);
	}}
/>

{#snippet avatar(size: 'sm' | 'md')}
	<span class="avatar avatar--{size}" aria-hidden="true">
		{#if initial}
			{initial}
		{:else}
			<svg
				viewBox="0 0 16 16"
				width="13"
				height="13"
				fill="none"
				stroke="currentColor"
				stroke-width="1.4"
				stroke-linecap="round"
				stroke-linejoin="round"
			>
				<circle cx="8" cy="5.5" r="2.5" />
				<path d="M3.25 13.25a4.75 4.75 0 0 1 9.5 0" />
			</svg>
		{/if}
	</span>
{/snippet}

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
	bind:this={wrap}
	class="acct-wrap acct-wrap--{placement}"
	{onkeydown}
	onfocusout={(e) => {
		if (open && wrap && !wrap.contains(e.relatedTarget as Node | null)) hide(false);
	}}
>
	{#if placement === 'sidebar'}
		<button
			bind:this={button}
			type="button"
			class="acct-rail-btn"
			aria-label="Account"
			aria-expanded={open}
			aria-controls="{id}-panel"
			onclick={() => (open ? hide(true) : show())}
		>
			{@render avatar('sm')}
			<span class="acct-rail-email">{email ?? 'Account'}</span>
			<svg
				viewBox="0 0 16 16"
				width="14"
				height="14"
				class="acct-chev"
				fill="none"
				stroke="currentColor"
				stroke-width="1.4"
				stroke-linecap="round"
				stroke-linejoin="round"
				aria-hidden="true"
			>
				<path d="M5 6.5 8 3.5l3 3M5 9.5 8 12.5l3-3" />
			</svg>
		</button>
	{:else if placement === 'topbar'}
		<button
			bind:this={button}
			type="button"
			class="acct-avatar-btn"
			aria-label="Account"
			aria-expanded={open}
			aria-controls="{id}-panel"
			onclick={() => (open ? hide(true) : show())}
		>
			{@render avatar('md')}
		</button>
	{:else}
		<button
			bind:this={button}
			type="button"
			class="acct-pill hk-btn-secondary hk-btn-sm"
			aria-expanded={open}
			aria-controls="{id}-panel"
			onclick={() => (open ? hide(true) : show())}
		>
			{@render avatar('sm')}
			<span>Account</span>
		</button>
	{/if}

	<div bind:this={panel} id="{id}-panel" hidden={!open} class="acct-panel acct-panel--{placement}">
		{#if email}
			<p class="acct-email">{email}</p>
		{/if}

		<div class="acct-theme-row">
			<span class="acct-theme-label">Theme</span>
			<ThemeSwitch variant="icons" />
		</div>

		{#if placement === 'topbar'}
			<div class="acct-group">
				<a href={resolve('/hosts')} class="acct-item">Hosts</a>
				<a href={resolve('/billing')} class="acct-item">Billing</a>
			</div>
		{/if}

		<div class="acct-group">
			<a href={resolve('/docs')} class="acct-item">Docs</a>
			<a href={resolve('/download')} class="acct-item">Desktop app</a>
			<!-- eslint-disable svelte/no-navigation-without-resolve -- off-site links -->
			<a
				href={FEEDBACK_URL}
				class="acct-item acct-item--ext"
				target="_blank"
				rel="noopener noreferrer"
			>
				<span>Feedback</span>
				<span class="acct-ext" aria-hidden="true">↗</span>
			</a>
			<a
				href={SOURCE_URL}
				class="acct-item acct-item--ext"
				target="_blank"
				rel="noopener noreferrer"
			>
				<span>GitHub</span>
				<span class="acct-ext" aria-hidden="true">↗</span>
			</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		</div>

		<div class="acct-group">
			<button type="button" class="acct-item" onclick={() => signOut()}>Sign out</button>
		</div>

		<div class="acct-legal">
			<a href={resolve('/terms')}>Terms</a>
			<span aria-hidden="true">·</span>
			<a href={resolve('/privacy')}>Privacy</a>
			<span aria-hidden="true">·</span>
			<a href={resolve('/refunds')}>Refunds</a>
		</div>
	</div>
</div>

<style>
	.acct-wrap {
		position: relative;
	}
	.acct-wrap--sidebar {
		width: 100%;
	}

	.avatar {
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		border-radius: var(--hk-radius-pill);
		background: var(--hk-surface-2);
		box-shadow: inset 0 0 0 1px var(--hk-border);
		font-weight: 500;
		color: var(--hk-text);
		line-height: 1;
	}
	.avatar--sm {
		width: 1.5rem;
		height: 1.5rem;
		font-size: 0.6875rem;
	}
	.avatar--md {
		width: 1.75rem;
		height: 1.75rem;
		font-size: 0.75rem;
	}

	/* Sidebar bottom trigger (desktop) */
	.acct-rail-btn {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		width: 100%;
		height: 2.25rem;
		padding: 0 0.5rem;
		border: 0;
		border-radius: var(--hk-radius-7);
		background: transparent;
		font: inherit;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		text-align: left;
		cursor: pointer;
		transition:
			background-color var(--hk-dur-fast) var(--hk-ease),
			color var(--hk-dur-fast) var(--hk-ease);
	}
	.acct-rail-btn:hover,
	.acct-rail-btn[aria-expanded='true'] {
		background: var(--hk-hover);
		color: var(--hk-text);
	}
	.acct-rail-btn:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
	}
	.acct-rail-email {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.acct-chev {
		flex: none;
		color: var(--hk-text-3);
	}

	/* Mobile topbar 28px avatar button with 44px touch target */
	.acct-avatar-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 1.75rem;
		height: 1.75rem;
		padding: 0;
		border: 0;
		border-radius: var(--hk-radius-pill);
		background: transparent;
		cursor: pointer;
	}
	.acct-avatar-btn::before {
		content: '';
		position: absolute;
		inset: -8px;
	}
	.acct-avatar-btn:hover .avatar,
	.acct-avatar-btn[aria-expanded='true'] .avatar {
		box-shadow: inset 0 0 0 1px var(--hk-border-strong);
	}
	.acct-avatar-btn:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
	}

	.acct-pill {
		gap: 0.375rem;
	}

	/* Popover panel */
	.acct-panel {
		position: absolute;
		z-index: 50;
		width: 14rem;
		padding: 0.375rem;
		/* One 1px edge in both themes: dark's pop shadow carries its own ring,
		   and a border beside it drew the edge twice as bright (round 3). */
		border: 0;
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
		box-shadow:
			0 0 0 1px var(--hk-border),
			var(--hk-shadow-pop);
	}
	.acct-panel--topbar,
	.acct-panel--header {
		top: calc(100% + 0.5rem);
		right: 0;
	}
	.acct-panel--sidebar {
		bottom: calc(100% + 0.5rem);
		left: 0;
		width: 100%;
		min-width: 13.5rem;
	}

	.acct-email {
		margin: 0;
		padding: 0.375rem 0.5rem 0.5rem;
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 0.75rem;
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.acct-theme-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.375rem 0.375rem 0.375rem 0.5rem;
	}
	.acct-theme-label {
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}

	.acct-group {
		margin-top: 0.25rem;
		padding-top: 0.25rem;
		border-top: 1px solid var(--hk-hairline);
		display: flex;
		flex-direction: column;
		gap: 0.0625rem;
	}

	.acct-item {
		display: flex;
		align-items: center;
		justify-content: space-between;
		width: 100%;
		height: 2rem;
		padding: 0 0.5rem;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: transparent;
		font: inherit;
		font-size: 0.8125rem;
		color: var(--hk-text);
		text-align: left;
		text-decoration: none;
		cursor: pointer;
		transition: background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.acct-item:hover {
		background: var(--hk-hover);
	}
	.acct-item:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
	}
	.acct-ext {
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}

	.acct-legal {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		margin-top: 0.25rem;
		padding: 0.375rem 0.5rem 0.125rem;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.6875rem;
		color: var(--hk-text-3);
	}
	.acct-legal a {
		color: inherit;
		text-decoration: none;
	}
	.acct-legal a:hover {
		color: var(--hk-text);
	}

	@media (pointer: coarse), (max-width: 639.98px) {
		.acct-item {
			height: 2.5rem;
			font-size: 0.875rem;
		}
		/* The legal links keep their quiet size and gain a thumb's height. */
		.acct-legal {
			gap: 0.5rem;
			padding: 0.625rem 0.5rem 0.375rem;
			font-size: 0.75rem;
		}
	}
</style>
