<!--
  The dashboard navigation shell (round 2):
  - Desktop (>= 1024px): a 240px full-height rail docked to the viewport's left
    edge, with the logo, primary places, active projects list, compact memory /
    plan status, and the account menu at the bottom.
  - Phone / tablet (< 1024px): a compact 48px sticky top bar (logo + 28px avatar
    account trigger) and a fixed 56px bottom tab bar with the five core places
    (Projects, Workspace, Questions, Connectors, Settings) — zero horizontal clipping.
    Hosts and Billing stay one tap away in the Account menu.

  One <nav aria-label="Dashboard"> serves both layouts so landmarks and testids
  never duplicate.
-->
<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { afterNavigate } from '$app/navigation';
	import { authState } from '$lib/auth.svelte';
	import { isTransitionalState, pollWhileVisible } from '$lib/poll';
	import { pendingQuestions } from '$lib/questions.svelte';
	import { projectsStore } from '$lib/projects.svelte';
	import { billingStore } from '$lib/billing.svelte';
	import { footerLines, planLine } from '$lib/billingMode';
	import { band, orderProjects } from '$lib/projectList';
	import { planMemoryGB } from '$lib/format';
	import { holdsPlanMemory } from '$lib/plans';
	import { frozenSince, pausedSince } from '$lib/frozen';
	import { notAnsweringSince, parkedText } from '$lib/answering';
	import type { GuestState, Project } from '$lib/api/types';
	import Logo from './Logo.svelte';
	import AccountMenu from './AccountMenu.svelte';
	import Snowflake from './Snowflake.svelte';
	import { notFound } from '$lib/notFound.svelte';

	const ROWS = 8;

	type Place =
		| 'projects'
		| 'workspace'
		| 'questions'
		| 'connectors'
		| 'settings'
		| 'hosts'
		| 'billing';
	const places: { id: Place; href: string; label: string; secondary?: boolean }[] = [
		{ id: 'projects', href: resolve('/projects'), label: 'Projects' },
		{ id: 'workspace', href: resolve('/(workspace)/workspace'), label: 'Workspace' },
		{ id: 'questions', href: resolve('/questions'), label: 'Questions' },
		{ id: 'connectors', href: resolve('/connectors'), label: 'Connectors' },
		{ id: 'settings', href: resolve('/settings'), label: 'Settings' },
		{ id: 'hosts', href: resolve('/hosts'), label: 'Hosts', secondary: true },
		{ id: 'billing', href: resolve('/billing'), label: 'Billing', secondary: true }
	];

	const TONE: Record<GuestState, 'on' | 'busy' | 'idle' | 'err'> = {
		running: 'on',
		stopped: 'idle',
		creating: 'busy',
		building: 'busy',
		starting: 'busy',
		stopping: 'busy',
		restoring: 'busy',
		destroying: 'busy',
		destroyed: 'idle',
		error: 'err'
	};

	const path = $derived(page.url.pathname);
	const wide = new MediaQuery('min-width: 1024px');
	let projectId = $derived(/^\/projects\/([^/]+)/.exec(path)?.[1]);
	const under = (p: string, href: string) => p === href || p.startsWith(`${href}/`);

	let waiting = $derived(pendingQuestions.count);
	let all = $derived(
		orderProjects(projectsStore.list ?? [], (p) => pendingQuestions.waiting(p.id))
	);
	let awake = $derived(
		all.length <= ROWS
			? all
			: all.filter((p) => band(p, pendingQuestions.waiting(p.id)) !== 'off').slice(0, ROWS)
	);
	let pinned = $derived(
		wide.current &&
			!page.error &&
			!notFound.on &&
			projectId &&
			!awake.some((p) => p.id === projectId)
			? all.find((p) => p.id === projectId)
			: undefined
	);
	let rows = $derived(pinned ? [...awake, pinned] : awake);
	let hidden = $derived(all.filter((p) => !rows.includes(p)));
	let hiddenAtRest = $derived(
		hidden.every((p) => band(p, pendingQuestions.waiting(p.id)) === 'off')
	);

	let rowCurrent = $derived(
		!page.error &&
			!notFound.on &&
			wide.current &&
			!!projectId &&
			rows.some((p) => p.id === projectId)
	);

	function current(id: Place): boolean {
		if (page.error || notFound.on) return false;
		if (id === 'projects') return path === places[0].href || (!!projectId && !rowCurrent);
		return under(path, places.find((p) => p.id === id)!.href);
	}

	function hasWorkingAgent(p: Project): boolean {
		return !!p.signals?.agents?.some((a) => a.state === 'working');
	}

	function rowName(p: Project): string {
		const asks = pendingQuestions.waiting(p.id);
		const state = frozenSince(p)
			? 'frozen'
			: pausedSince(p)
				? 'paused'
				: parkedText(p)
					? p.parked?.waits_for === 'unlock'
						? 'parked, waiting for you to unlock'
						: p.parked?.waits_for === 'restart'
							? 'parked, its host restarting'
							: 'parked, waiting for your login'
					: notAnsweringSince(p)
						? 'running, not answering'
						: p.state;
		return `${p.name}, ${state}${asks ? ', waiting on you' : ''}`;
	}

	let runningGB = $derived(
		projectsStore.list
			? projectsStore.list.filter(holdsPlanMemory).reduce((n, p) => n + planMemoryGB(p), 0)
			: Math.round((billingStore.info?.usage?.running_gb ?? 0) * 10) / 10
	);
	let facts = $derived({ me: billingStore.me, billing: billingStore.info, off: billingStore.off });
	let onBilling = $derived(under(path, resolve('/billing')));
	let foot = $derived(footerLines(billingStore.mode, facts, runningGB));
	let line = $derived(onBilling ? undefined : planLine(billingStore.mode, facts));

	// The shell's reads, once signed in: pending questions every 10s while in
	// view (pages that poll questions update the store's timestamp, so this
	// skips redundant reads there), projects every 30s (3s while any machine is
	// transitioning) and billing every 60s. Returning to the tab or focusing
	// the window refreshes promptly.
	let signedIn = $derived(authState.authenticated === true);
	$effect(() => {
		if (!signedIn) return;
		return pollWhileVisible((reason) =>
			pendingQuestions.refresh(reason === 'visibility' || reason === 'focus' ? 1_000 : 9_000)
		);
	});
	$effect(() => {
		if (!signedIn) return;
		void billingStore.refresh({ maxAge: 30_000 });
		let lastBilling = Date.now();
		return pollWhileVisible(
			async (reason) => {
				const transitioning = (projectsStore.list ?? []).some((p) => isTransitionalState(p.state));
				const maxAge =
					reason === 'visibility' || reason === 'focus' ? 2_000 : transitioning ? 2_500 : 29_000;
				await projectsStore.refresh(maxAge);
				if (Date.now() - lastBilling >= 55_000) {
					lastBilling = Date.now();
					void billingStore.refresh({ maxAge: 55_000 });
				}
			},
			{
				interval: () =>
					(projectsStore.list ?? []).some((p) => isTransitionalState(p.state)) ? 3_000 : 30_000
			}
		);
	});
	afterNavigate((nav) => {
		if (nav.type === 'enter' || !signedIn) return;
		void pendingQuestions.refresh();
		void projectsStore.refresh(30_000);
		void billingStore.refresh({ maxAge: 30_000 });
	});
</script>

<!-- Mobile / tablet sticky top bar (hidden from 1024px up) -->
<header class="dash-topbar">
	<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- landing link with query -->
	<a href={`${resolve('/')}?home`} aria-label="repose, home" class="topbar-logo">
		<Logo size="sm" mark />
	</a>
	<AccountMenu placement="topbar" />
</header>

{#if line || (!onBilling && billingStore.reserve)}
	<div class="plan-line" class:plan-line--reserve={!onBilling && billingStore.reserve}>
		{#if line}
			<p>
				{#if line.tone}<span class="hk-dot hk-dot--{line.tone}" aria-hidden="true"></span>{/if}
				<span>{line.text}</span>
				<a href={resolve('/billing')}>{line.link}</a>
			</p>
		{/if}
	</div>
{/if}

<!-- Docked left sidebar on desktop (>= 1024px) / fixed bottom tab bar on phone (< 1024px) -->
<aside class="rail" data-dash-rail>
	<div class="rail-brand">
		<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- landing link with query -->
		<a href={`${resolve('/')}?home`} aria-label="repose, home" class="brand-link">
			<Logo size="sm" mark />
		</a>
	</div>

	<div class="rail-scroll">
		<nav aria-label="Dashboard" class="rail-nav">
			<ul class="places">
				{#each places as place (place.id)}
					<li
						class:place-item--secondary={place.secondary}
						class:place-item--sep={place.id === 'hosts'}
					>
						<!-- eslint-disable svelte/no-navigation-without-resolve -- place.href is built with resolve() above -->
						<a
							href={place.href}
							class="place"
							aria-current={current(place.id) ? 'page' : undefined}
							aria-label={place.id === 'questions' && waiting > 0
								? `Questions, ${waiting} waiting`
								: undefined}
						>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
							<span class="icon-wrap">
								<svg
									class="icon"
									viewBox="0 0 16 16"
									fill="none"
									stroke="currentColor"
									stroke-width="1.4"
									stroke-linecap="round"
									stroke-linejoin="round"
									aria-hidden="true"
								>
									{#if place.id === 'projects'}
										<rect x="2.25" y="2.25" width="4.75" height="4.75" rx="1" />
										<rect x="9" y="2.25" width="4.75" height="4.75" rx="1" />
										<rect x="2.25" y="9" width="4.75" height="4.75" rx="1" />
										<rect x="9" y="9" width="4.75" height="4.75" rx="1" />
									{:else if place.id === 'workspace'}
										<rect x="2" y="2.5" width="12" height="11" rx="1.5" />
										<path d="M6 2.5v11" />
									{:else if place.id === 'questions'}
										<path
											d="M2.5 4a1.5 1.5 0 0 1 1.5-1.5h8A1.5 1.5 0 0 1 13.5 4v5.5A1.5 1.5 0 0 1 12 11H7l-3 2.5V11a1.5 1.5 0 0 1-1.5-1.5Z"
										/>
										<path d="M6.6 5.4a1.45 1.45 0 0 1 2.8.5c0 1-1.4 1.2-1.4 2" />
										<path d="M8 9.3v.01" />
									{:else if place.id === 'connectors'}
										<path d="M6 2v3M10 2v3" />
										<path d="M4.5 5h7v2.5a3.5 3.5 0 0 1-7 0Z" />
										<path d="M8 11v3" />
									{:else if place.id === 'hosts'}
										<rect x="2.25" y="2.5" width="11.5" height="4.5" rx="1" />
										<rect x="2.25" y="9" width="11.5" height="4.5" rx="1" />
										<path d="M5 4.75h.01M5 11.25h.01" />
									{:else if place.id === 'billing'}
										<rect x="1.75" y="3.5" width="12.5" height="9" rx="1.5" />
										<path d="M1.75 6.5h12.5M4.5 10h2" />
									{:else}
										<path d="M2.5 4.5h6M11.5 4.5h2M2.5 11.5h2M7.5 11.5h6" />
										<circle cx="10" cy="4.5" r="1.5" />
										<circle cx="6" cy="11.5" r="1.5" />
									{/if}
								</svg>
								{#if place.id === 'questions' && waiting > 0}
									<span class="qbadge-mobile" aria-hidden="true">{waiting}</span>
								{/if}
							</span>
							<span class="label">{place.label}</span>
							{#if place.id === 'workspace'}
								<span class="beta-tag" aria-hidden="true">Beta</span>
							{:else if place.id === 'questions' && waiting > 0}
								<span class="qcount" aria-hidden="true">
									<span class="hk-dot hk-dot--warn"></span>
									<span class="hk-num" data-testid="pending-questions">{waiting}</span>
								</span>
							{/if}
						</a>
					</li>
				{/each}
			</ul>

			{#if all.length > 0}
				<div class="group">
					<p class="group-head" id="rail-projects">
						<span>Projects</span>
						<span class="hk-num">{all.length}</span>
					</p>
					<ul aria-labelledby="rail-projects">
						{#each rows as p (p.id)}
							{@const asks = pendingQuestions.waiting(p.id)}
							{@const working = hasWorkingAgent(p)}
							<li>
								<a
									href={resolve('/projects/[id]', { id: p.id })}
									class="prow"
									aria-current={rowCurrent && projectId === p.id ? 'page' : undefined}
									aria-label={rowName(p)}
								>
									<span class="mark" aria-hidden="true">
										{#if asks}
											<span class="hk-dot hk-dot--warn" data-tone="warn"></span>
										{:else if frozenSince(p)}
											<Snowflake size={12} />
										{:else if pausedSince(p)}
											<span class="hk-dot paused-dot" data-tone="on" data-paused=""></span>
										{:else if notAnsweringSince(p)}
											<span class="hk-dot hk-dot--err" data-tone="err"></span>
										{:else if working}
											<span class="hk-dot hk-dot--busy" data-tone="busy"></span>
										{:else}
											<span class="hk-dot hk-dot--{TONE[p.state]}" data-tone={TONE[p.state]}></span>
										{/if}
									</span>
									<span class="slug">{p.name}</span>
								</a>
							</li>
						{/each}
						{#if hidden.length > 0}
							<li>
								{#if hiddenAtRest}
									<a
										href="{resolve('/projects')}?state=off"
										class="prow more"
										data-testid="rail-stopped">{hidden.length} stopped</a
									>
								{:else}
									<a href={resolve('/projects')} class="prow more">All {all.length}</a>
								{/if}
							</li>
						{/if}
					</ul>
				</div>
			{/if}
		</nav>
	</div>

	<div class="rail-foot">
		{#if !onBilling && billingStore.mode !== 'off'}
			<section
				class="foot-plan"
				class:foot-plan--inline={billingStore.mode === 'exempt' || (!!foot && !foot.name)}
				aria-label="Plan"
				data-testid="plan-strip"
				data-mode={billingStore.mode}
			>
				{#if billingStore.mode === 'exempt' || (foot && !foot.name)}
					<span class="foot-label">{foot?.label ?? 'Memory running'}</span>
					{#if foot?.link}
						<a class="foot-link" href={resolve('/billing')}>{foot.state}</a>
					{:else}
						<span class="foot-figure hk-num">
							{#if foot}{foot.state}{:else}<span class="hk-skel skel-fig"></span>{/if}
						</span>
					{/if}
				{:else}
					<div class="foot-plan-row">
						<span class="foot-label">
							{#if foot}{foot.label}{:else}<span class="hk-skel skel-label"></span>{/if}
						</span>
						{#if !foot || foot.name}
							<span class="foot-name">
								{#if foot}{foot.name}{:else}<span class="hk-skel skel-name"></span>{/if}
							</span>
						{/if}
					</div>
					<p class="foot-state" class:foot-state--quiet={!foot?.link}>
						{#if !foot}
							<span class="hk-skel skel-state"></span>
						{:else}
							{#if foot.tone}<span class="hk-dot hk-dot--{foot.tone}" aria-hidden="true"
								></span>{/if}
							{#if foot.link}
								<a href={resolve('/billing')}>{foot.state}</a>
							{:else}
								{foot.state}
							{/if}
						{/if}
					</p>
				{/if}
			</section>
		{/if}

		<div class="foot-account">
			<AccountMenu placement="sidebar" />
		</div>
	</div>
</aside>

<style>
	/* ---------- Mobile / Tablet (< 1024px) ---------- */
	.dash-topbar {
		position: sticky;
		top: 0;
		z-index: 40;
		isolation: isolate;
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: 3rem;
		/* The page's own margin, so the logo stands over the title's first
		   letter at every width under 1024px (system.md "Spacing"). */
		padding: 0 var(--hk-page-x);
		background-color: var(--hk-bg);
		border-bottom: 1px solid var(--hk-hairline);
	}
	.topbar-logo {
		position: relative;
		display: inline-flex;
		align-items: center;
		text-decoration: none;
	}
	.topbar-logo::after {
		content: '';
		position: absolute;
		inset: -0.5rem;
	}
	.topbar-logo:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 4px;
		border-radius: var(--hk-radius-xs);
	}

	.plan-line {
		padding: 0 var(--hk-page-x);
		background: var(--hk-bg);
		border-bottom: 1px solid var(--hk-hairline);
	}
	.plan-line p {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.375rem 0.5rem;
		margin: 0;
		padding: 0.5rem 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.plan-line--reserve {
		min-height: 2.25rem;
	}
	.plan-line a {
		color: var(--hk-accent);
		text-decoration: none;
		font-weight: 500;
	}

	/* Fixed bottom tab bar (< 1024px) */
	.rail {
		position: fixed;
		right: 0;
		bottom: 0;
		left: 0;
		z-index: 35;
		background: var(--hk-bg);
		border-top: 1px solid var(--hk-hairline);
		padding-bottom: env(safe-area-inset-bottom, 0px);
		overflow: hidden;
	}
	.rail-brand,
	.group,
	.rail-foot,
	.qcount,
	.beta-tag {
		display: none;
	}
	.rail-scroll {
		overflow: visible;
	}
	.places {
		display: grid;
		grid-template-columns: repeat(5, minmax(0, 1fr));
		height: 3.5rem;
		margin: 0;
		padding: 0 0.25rem;
		list-style: none;
	}
	.places li {
		display: flex;
	}
	@media (max-width: 1023.98px) {
		.places li.place-item--secondary {
			display: none;
		}
	}
	.place {
		position: relative;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 0.1875rem;
		width: 100%;
		height: 100%;
		padding: 0.25rem 0.125rem;
		font-size: 0.6875rem;
		font-weight: 500;
		line-height: 1;
		color: var(--hk-text-3);
		text-decoration: none;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.place:hover {
		color: var(--hk-text);
	}
	.place[aria-current='page'] {
		color: var(--hk-text);
	}
	.place[aria-current='page']::before {
		content: '';
		position: absolute;
		top: -1px;
		left: 25%;
		right: 25%;
		height: 2px;
		border-radius: 0 0 2px 2px;
		background: var(--hk-accent);
	}
	.place:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: -3px;
		border-radius: var(--hk-radius-6);
	}
	.icon-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
	.icon {
		flex: none;
		width: 1.125rem;
		height: 1.125rem;
		color: currentColor;
	}
	.place[aria-current='page'] .icon {
		color: var(--hk-accent);
	}
	.qbadge-mobile {
		position: absolute;
		top: -4px;
		right: -8px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 0.9375rem;
		height: 0.9375rem;
		padding: 0 0.2rem;
		border-radius: var(--hk-radius-pill);
		background: var(--hk-warn-wash);
		color: var(--hk-warn);
		border: 1px solid color-mix(in srgb, var(--hk-warn) 25%, transparent);
		font-size: 0.625rem;
		font-weight: 600;
		line-height: 1;
		font-variant-numeric: tabular-nums;
	}

	/* ---------- Desktop Docked Rail (>= 1024px) ---------- */
	@media (min-width: 1024px) {
		.dash-topbar,
		.plan-line,
		.qbadge-mobile {
			display: none;
		}
		.rail {
			position: sticky;
			top: var(--outage-h, 0px);
			right: auto;
			bottom: auto;
			left: auto;
			z-index: 20;
			display: flex;
			flex-direction: column;
			width: 15rem;
			height: calc(100dvh - var(--outage-h, 0px));
			padding-bottom: 0;
			background: var(--hk-rail-bg);
			border-top: 0;
			border-right: 1px solid var(--hk-hairline);
			overflow: visible;
		}
		.rail-brand {
			display: flex;
			align-items: center;
			flex: none;
			height: 3.25rem;
			padding: 0 1rem;
		}
		.brand-link {
			display: inline-flex;
			align-items: center;
			padding: 0.25rem 0.25rem;
			margin-left: -0.25rem;
			border-radius: var(--hk-radius-6);
			text-decoration: none;
		}
		.brand-link:focus-visible {
			outline: 2px solid var(--hk-accent);
			outline-offset: 2px;
		}

		.rail-scroll {
			flex: 1 1 auto;
			min-height: 0;
			overflow-y: auto;
			padding: 0.375rem 0.75rem 1rem;
			scrollbar-width: thin;
		}
		.rail-nav {
			display: flex;
			flex-direction: column;
		}

		.places {
			display: flex;
			flex-direction: column;
			gap: 0.125rem;
			height: auto;
			padding: 0;
		}
		/* Quiet visual separation before Hosts / Billing */
		.places li.place-item--sep {
			margin-top: 0.375rem;
			padding-top: 0.375rem;
			border-top: 1px solid var(--hk-hairline);
		}
		.place {
			flex-direction: row;
			justify-content: flex-start;
			gap: 0.5rem;
			height: 1.9375rem;
			padding: 0 0.5rem;
			border-radius: var(--hk-radius-6);
			font-size: 0.8125rem;
			font-weight: 400;
			line-height: 1.25rem;
			color: var(--hk-text-2);
			white-space: nowrap;
		}
		.place:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
		.place[aria-current='page'] {
			background: var(--hk-rail-active);
			color: var(--hk-text);
			font-weight: 500;
			box-shadow: inset 0 0 0 1px var(--hk-hairline);
		}
		.place[aria-current='page']::before {
			display: none;
		}
		.place:focus-visible {
			outline-offset: -2px;
		}
		.icon {
			width: 0.9375rem;
			height: 0.9375rem;
			color: var(--hk-text-3);
		}
		.place[aria-current='page'] .icon {
			color: var(--hk-accent);
		}
		.qcount {
			display: inline-flex;
			align-items: center;
			gap: 0.3125rem;
			margin-left: auto;
			font-size: 0.75rem;
			font-weight: 500;
			color: var(--hk-text);
		}
		.beta-tag {
			display: inline-flex;
			align-items: center;
			height: 1.125rem;
			margin-left: auto;
			padding: 0 0.375rem;
			border-radius: 999px;
			border: 1px solid var(--hk-border);
			background: var(--hk-surface-2);
			color: var(--hk-text-2);
			font-size: 0.65rem;
			font-weight: 500;
			letter-spacing: 0.01em;
			line-height: 1;
		}
		.qcount .hk-dot {
			width: 6px;
			height: 6px;
		}

		/* Active projects switcher */
		.group {
			display: block;
			margin-top: 1rem;
			padding-top: 1rem;
			border-top: 1px solid var(--hk-hairline);
		}
		.group-head {
			display: flex;
			align-items: center;
			justify-content: space-between;
			margin: 0 0 0.375rem;
			padding: 0 0.5rem;
			font-size: 0.75rem;
			font-weight: 500;
			color: var(--hk-text-3);
		}
		.group ul {
			display: flex;
			flex-direction: column;
			gap: 0.0625rem;
			margin: 0;
			padding: 0;
			list-style: none;
		}
		.prow {
			display: flex;
			align-items: center;
			gap: 0.5rem;
			height: 1.8125rem;
			padding: 0 0.5rem;
			border-radius: var(--hk-radius-6);
			font-size: 0.8125rem;
			color: var(--hk-text-2);
			text-decoration: none;
			transition:
				color var(--hk-dur-fast) var(--hk-ease),
				background-color var(--hk-dur-fast) var(--hk-ease);
		}
		.prow:hover {
			color: var(--hk-text);
			background: var(--hk-hover);
		}
		.prow:focus-visible {
			outline: 2px solid var(--hk-accent);
			outline-offset: -2px;
		}
		.prow[aria-current='page'] {
			color: var(--hk-text);
			font-weight: 500;
			background: var(--hk-rail-active);
			box-shadow: inset 0 0 0 1px var(--hk-hairline);
		}
		.mark {
			display: inline-flex;
			flex: none;
			align-items: center;
			justify-content: center;
			width: 0.875rem;
			color: var(--hk-ice-ink);
		}
		.mark .hk-dot {
			width: 6px;
			height: 6px;
		}
		.slug {
			min-width: 0;
			overflow: hidden;
			text-overflow: ellipsis;
			white-space: nowrap;
		}
		.more {
			color: var(--hk-text-3);
			padding-left: 1.875rem;
			font-size: 0.75rem;
		}

		/* Pinned bottom dock (memory/plan + account menu) */
		.rail-foot {
			display: flex;
			flex-direction: column;
			flex: none;
			gap: 0.375rem;
			padding: 0.625rem 0.75rem 0.75rem;
			border-top: 1px solid var(--hk-hairline);
		}
		.foot-plan {
			padding: 0.25rem 0.5rem;
		}
		.foot-plan--inline {
			display: flex;
			align-items: baseline;
			justify-content: space-between;
			gap: 0.5rem;
		}
		.foot-plan-row {
			display: flex;
			align-items: baseline;
			justify-content: space-between;
			gap: 0.5rem;
		}
		.foot-label {
			font-size: 0.75rem;
			color: var(--hk-text-3);
		}
		.foot-figure {
			font-size: 0.75rem;
			font-weight: 500;
			color: var(--hk-text);
		}
		.foot-name {
			font-size: 0.8125rem;
			font-weight: 500;
			color: var(--hk-text);
		}
		.foot-state {
			display: flex;
			align-items: center;
			gap: 0.375rem;
			margin: 0.125rem 0 0;
			font-size: 0.75rem;
		}
		.foot-state--quiet {
			color: var(--hk-text-3);
		}
		.foot-state a,
		.foot-link {
			font-size: 0.75rem;
			color: var(--hk-accent);
			text-decoration: none;
		}
		.foot-state a:hover,
		.foot-link:hover {
			text-decoration: underline;
		}
		.foot-plan .hk-skel {
			display: inline-block;
			vertical-align: middle;
			height: 0.75rem;
			border-radius: var(--hk-radius-xs);
		}
		.skel-fig {
			width: 2.5rem;
		}
		.skel-label {
			width: 2.5rem;
		}
		.skel-name {
			width: 3rem;
		}
		.skel-state {
			width: 8rem;
		}
		.foot-account {
			position: relative;
		}
	}

	@media (forced-colors: active) {
		.place[aria-current='page'],
		.prow[aria-current='page'] {
			text-decoration: underline;
			text-decoration-thickness: 2px;
			text-underline-offset: 0.35em;
		}
	}

	.paused-dot {
		background: var(--hk-text-3);
	}
</style>
