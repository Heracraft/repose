<script lang="ts">
	import { resolve } from '$app/paths';
	import { pendingQuestions } from '$lib/questions.svelte';
	import { hostedDashboardUrl, workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';

	type AppPlace = 'projects' | 'workspace' | 'questions' | 'connectors' | 'settings';

	const PLACES: readonly { id: AppPlace; href: string; externalPath: string; label: string }[] = [
		{ id: 'projects', href: resolve('/projects'), externalPath: '/projects', label: 'Projects' },
		{
			id: 'workspace',
			href: resolve('/(workspace)/workspace'),
			externalPath: '/workspace',
			label: 'Workspace'
		},
		{
			id: 'questions',
			href: resolve('/questions'),
			externalPath: '/questions',
			label: 'Questions'
		},
		{
			id: 'connectors',
			href: resolve('/connectors'),
			externalPath: '/connectors',
			label: 'Connectors'
		},
		{ id: 'settings', href: resolve('/settings'), externalPath: '/settings', label: 'Settings' }
	];

	let waiting = $derived(pendingQuestions.count);
	let useExternalHostedLinks = $derived(
		workspaceHost.kind === 'desktop' || !workspaceMode.isHosted
	);
</script>

<nav class="mobile-nav" aria-label="Dashboard">
	<ul class="mobile-nav-list">
		{#each PLACES as place (place.id)}
			{@const isWorkspace = place.id === 'workspace'}
			<li>
				<!-- eslint-disable svelte/no-navigation-without-resolve -- place.href is built with resolve() above -->
				<a
					href={place.href}
					class="mobile-nav-link ws-interactive"
					aria-current={isWorkspace ? 'page' : undefined}
					aria-label={place.id === 'questions' && waiting > 0
						? `Questions, ${waiting} waiting`
						: undefined}
					onclick={(e) => {
						if (isWorkspace) {
							e.preventDefault();
							if (workspaceStore.inspectorMode === 'diff') {
								workspaceStore.inspectorMode = null;
							}
							workspaceStore.mobileTab = 'inbox';
						} else if (useExternalHostedLinks) {
							e.preventDefault();
							void workspaceHost.openExternal(hostedDashboardUrl(place.externalPath));
						}
					}}
				>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
					<span class="nav-icon-wrap">
						<svg
							class="nav-icon"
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
							{:else}
								<path d="M2.5 4.5h6M11.5 4.5h2M2.5 11.5h2M7.5 11.5h6" />
								<circle cx="10" cy="4.5" r="1.5" />
								<circle cx="6" cy="11.5" r="1.5" />
							{/if}
						</svg>
						{#if place.id === 'questions' && waiting > 0}
							<span class="nav-qbadge ws-tabular" aria-hidden="true">{waiting}</span>
						{/if}
					</span>
					<span class="nav-label">{place.label}</span>
				</a>
			</li>
		{/each}
	</ul>
</nav>

<style>
	.mobile-nav {
		flex: none;
		z-index: 35;
		background: var(--ws-nav-glass-bg, var(--ws-glass-bg));
		backdrop-filter: var(--ws-glass-blur, blur(16px) saturate(160%));
		-webkit-backdrop-filter: var(--ws-glass-blur, blur(16px) saturate(160%));
		border-top: 1px solid var(--ws-hairline, var(--ws-border-soft));
		box-shadow: 0 -6px 16px -8px rgb(0 0 0 / 0.12);
		padding-bottom: env(safe-area-inset-bottom, 0px);
	}
	:global(:root[data-theme='dark']) .mobile-nav,
	:global(:root.dark) .mobile-nav {
		box-shadow: 0 -8px 20px -6px rgb(0 0 0 / 0.55);
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .mobile-nav {
			box-shadow: 0 -8px 20px -6px rgb(0 0 0 / 0.55);
		}
	}

	.mobile-nav-list {
		display: grid;
		grid-template-columns: repeat(5, minmax(0, 1fr));
		height: var(--ws-mobile-nav-h, 56px);
		margin: 0;
		padding: 0 4px;
		list-style: none;
	}

	.mobile-nav-list li {
		display: flex;
		min-width: 0;
	}

	.mobile-nav-link {
		position: relative;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 3px;
		width: 100%;
		height: 100%;
		min-width: 44px;
		padding: 4px 2px;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1;
		color: var(--ws-ink-3);
		text-decoration: none;
		touch-action: manipulation;
		user-select: none;
		-webkit-user-select: none;
		-webkit-touch-callout: none;
		transition:
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}

	@media (hover: hover) and (pointer: fine) {
		.mobile-nav-link:hover {
			color: var(--ws-ink);
		}
	}

	.mobile-nav-link:active {
		transform: scale(0.97);
	}

	.mobile-nav-link[aria-current='page'] {
		color: var(--ws-ink);
	}

	.mobile-nav-link[aria-current='page']::before {
		content: '';
		position: absolute;
		top: 1px;
		left: 50%;
		transform: translateX(-50%);
		width: var(--ws-mobile-nav-indicator-w, 28px);
		height: var(--ws-mobile-nav-indicator-h, 2px);
		border-radius: 0 0 2px 2px;
		background: var(--ws-accent);
	}

	.mobile-nav-link:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -3px;
		border-radius: var(--ws-radius-sm);
	}

	.nav-icon-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.nav-icon {
		flex: none;
		width: 18px;
		height: 18px;
		color: currentColor;
	}

	.mobile-nav-link[aria-current='page'] .nav-icon {
		color: var(--ws-accent);
	}

	.nav-label {
		font-size: 0.6875rem;
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
	}

	.mobile-nav-link[aria-current='page'] .nav-label {
		font-weight: 500;
	}

	.nav-qbadge {
		position: absolute;
		top: -4px;
		right: -8px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 15px;
		height: 15px;
		padding: 0 3px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-badge-warn-bg);
		color: var(--ws-badge-warn-ink);
		border: 1px solid var(--ws-badge-warn-border);
		font-size: 10px;
		font-weight: 600;
		line-height: 1;
	}
</style>
