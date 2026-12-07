<script lang="ts">
	import type { Snippet } from 'svelte';
	import Frost from './Frost.svelte';
	import { inDash } from '$lib/dash';
	import { scrollRow } from '$lib/scroller';

	interface Crumb {
		label: string;
		href?: string;
	}

	type Width = 'wide' | 'list' | 'form';

	let {
		title,
		crumbs = [],
		width = 'wide',
		column,
		lede,
		action,
		tabs,
		frozen,
		children
	}: {
		title: string;
		crumbs?: Crumb[];
		/**
		 * The page's frame, head and body: 'wide' 72rem (main and aside, charts,
		 * a table of 7 columns or more), 'list' 54rem (a list or table of 4 to 6
		 * columns), 'form' 40rem (a form, facts, a list of up to 3 columns).
		 * One per page family, so the head does not move between a family's
		 * tabs. 'full' is the old name for 'wide'. system.md "Widths".
		 */
		width?: Width | 'full';
		/** The body's own cap when it is narrower than the frame (a tab of a wide family). */
		column?: Width;
		/** A line under the title: text, or a snippet for markup (a status line). */
		lede?: string | Snippet;
		/** The page's actions, right of the title: the one creating action is hk-btn hk-btn-sm. */
		action?: Snippet;
		/** Links under the title, on a hairline as wide as the frame (ProjectTabs, .hk-tabs). */
		tabs?: Snippet;
		/** The page is a frozen machine's, frozen at this time: frost grows along the head rule. */
		frozen?: string;
		children: Snippet;
	} = $props();

	let frame = $derived<Width>(width === 'full' ? 'wide' : width);

	let parts = $derived(title.split(/(?<=[-_.])/));
	const dash = inDash();

	/** On a phone, a single linked crumb collapses into an inline back chevron beside the title. */
	let backCrumb = $derived(crumbs.length === 1 && crumbs[0].href ? crumbs[0] : undefined);
</script>

<main
	id="main"
	tabindex="-1"
	class="page-shell page-shell--{frame}"
	class:frame={!dash.on}
	class:page-shell--dash={dash.on}
>
	{#if crumbs.length}
		<p class="crumbs" class:crumbs--desktop-only={!!backCrumb}>
			{#each crumbs as crumb, i (crumb.label)}
				{#if i > 0}<span class="crumb-sep" aria-hidden="true">/</span>{/if}
				{#if crumb.href}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- callers build crumb.href with resolve() -->
					<a href={crumb.href}>{crumb.label}</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{:else}
					<span>{crumb.label}</span>
				{/if}
			{/each}
		</p>
	{/if}

	<div class="head" class:head--tabs={tabs} data-frost-on={frozen ? 'head' : undefined}>
		<div class="title-row">
			<div class="title-main">
				{#if backCrumb?.href}
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- caller built crumb.href with resolve() -->
					<a href={backCrumb.href} class="crumb-back" aria-label="Back to {backCrumb.label}">
						<svg
							viewBox="0 0 16 16"
							width="16"
							height="16"
							fill="none"
							stroke="currentColor"
							stroke-width="1.6"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<path d="M10 3.5 5.5 8l4.5 4.5" />
						</svg>
					</a>
				{/if}
				<h1 class="hk-h1-app title">
					{#each parts as part, i (i)}{part}{#if i < parts.length - 1}<wbr />{/if}{/each}
				</h1>
			</div>
			{#if action}<div class="action">{@render action()}</div>{/if}
		</div>

		{#if typeof lede === 'string'}
			<p class="lede">{lede}</p>
		{:else if lede}
			<div class="lede">{@render lede()}</div>
		{/if}

		{#if tabs}<div class="tabs" use:scrollRow>{@render tabs()}</div>{/if}
		{#if frozen}<Frost kind="head" since={frozen} />{/if}
	</div>

	<div class="body" class:hk-col-form={column === 'form'} class:hk-col-list={column === 'list'}>
		{@render children()}
	</div>
</main>

<style>
	/* The page head and its distances (system.md "Page head"). The title
	   starts on the same line on every page: a crumb sits in the top margin
	   over it and never pushes it down. */
	.page-shell {
		padding-top: var(--hk-page-top);
		padding-bottom: calc(var(--hk-page-bottom) + var(--dash-bottom-nav-h, 0px));
	}
	.page-shell--dash.page-shell--list {
		max-width: var(--hk-w-list);
	}
	.page-shell--dash.page-shell--form {
		max-width: var(--hk-w-form);
	}

	.crumbs {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 0.4375rem;
		margin: 0 0 var(--hk-s1);
		font-size: 0.75rem;
		line-height: 1rem;
		color: var(--hk-text-3);
	}
	@media (min-width: 640px) {
		.crumbs {
			height: 1rem;
			margin: calc(-1 * var(--hk-s6)) 0 var(--hk-s2);
			flex-wrap: nowrap;
			white-space: nowrap;
		}
	}
	.crumb-sep {
		color: var(--hk-text-4);
	}
	.crumbs a {
		position: relative;
		color: inherit;
		text-decoration: none;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.crumbs a:hover {
		color: var(--hk-text);
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.crumbs a::after {
			content: '';
			position: absolute;
			inset-inline: -0.25rem;
			inset-block: -0.75rem;
		}
	}
	/* Below 640px one linked crumb is the back chevron beside the title. The
	   same width switches both, so a tablet keeps one of them. */
	@media (max-width: 639.98px) {
		.crumbs--desktop-only {
			display: none;
		}
	}

	/* The action keeps to the title's first line when a long name wraps. */
	.title-row {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: var(--hk-s2) var(--hk-s4);
	}
	.title-main {
		display: flex;
		align-items: center;
		gap: var(--hk-s1);
		min-width: 0;
		flex: 1 1 auto;
	}
	.crumb-back {
		position: relative;
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		width: 1.5rem;
		height: 1.5rem;
		margin-left: -0.375rem;
		border-radius: var(--hk-radius-6);
		color: var(--hk-text-3);
		text-decoration: none;
		transition:
			color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.crumb-back::after {
		content: '';
		position: absolute;
		inset: -0.625rem;
	}
	.crumb-back:hover {
		color: var(--hk-text);
		background: var(--hk-hover);
	}
	@media (min-width: 640px) {
		.crumb-back {
			display: none;
		}
	}

	.title {
		margin: 0;
		text-wrap: balance;
		overflow-wrap: break-word;
	}
	/* Full width beneath the title row so mobile actions never squeeze it into an orphan wrap. */
	.lede {
		margin: var(--hk-s1) 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	/* As tall as the title's line, so a 30px button centres on the title. */
	.action {
		display: flex;
		flex: none;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
		min-height: 1.75rem;
	}
	@media (min-width: 640px) {
		.action {
			min-height: 2.125rem;
		}
	}
	.tabs {
		margin-top: var(--hk-s3);
		border-bottom: 1px solid var(--hk-hairline);
	}
	@media (min-width: 640px) {
		.tabs {
			margin-top: var(--hk-s4);
		}
	}
	.body {
		margin-top: var(--hk-head-body);
	}
</style>
