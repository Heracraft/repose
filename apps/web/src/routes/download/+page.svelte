<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import ShareMeta from '$lib/components/ShareMeta.svelte';
	import OnboardingWorkspace from '$lib/components/project/OnboardingWorkspace.svelte';
	import {
		DESKTOP_TARGET_DEFS,
		detectDesktopOs,
		parseDesktopOs,
		parseMachineSlug,
		platformTabForOs,
		refineDesktopOs,
		type ClientUaSource,
		type DesktopOs,
		type DesktopPlatformTab
	} from '$lib/desktopDownload';
	import CommandList from '$lib/hk/CommandList.svelte';
	import Segmented from '$lib/hk/Segmented.svelte';
	import { DESKTOP_INSTALL_COMMAND, DESKTOP_RELEASES_URL } from '$lib/links';
	import { legalJsonLd } from '$lib/seo';
	import { title } from '$lib/title';
	import type { PageData } from './$types';

	let { data }: { data: PageData } = $props();

	const META_DESCRIPTION =
		'Run Workspace as a native app on macOS and Linux with localhost port forwarding, Chrome bridge, and system notifications.';
	const LEDE = 'Run Workspace as a native app on macOS and Linux.';

	let queryOs = $derived(parseDesktopOs(page.url.searchParams.get('os')));
	let machine = $derived(parseMachineSlug(page.url.searchParams.get('machine')));
	let workspaceHref = $derived(
		machine
			? resolve('/(workspace)/workspace/[machine]', { machine })
			: resolve('/(workspace)/workspace')
	);

	let clientOs = $state<DesktopOs>('macos-arm64');
	let pickedTab = $state<DesktopPlatformTab | null>(null);

	// Reset manual tab choice if the `?os=` query parameter changes.
	let prevQueryOs = $state<DesktopOs | undefined>(undefined);
	$effect(() => {
		if (queryOs !== prevQueryOs) {
			prevQueryOs = queryOs;
			pickedTab = null;
		}
	});

	onMount(() => {
		if (typeof navigator === 'undefined') return;
		const nav = navigator as unknown as ClientUaSource;
		clientOs = detectDesktopOs(nav);
		void refineDesktopOs(nav).then((refined) => {
			clientOs = refined;
		});
	});

	let effectiveOs = $derived<DesktopOs>(queryOs ?? clientOs);
	let activeTab = $derived<DesktopPlatformTab>(pickedTab ?? platformTabForOs(effectiveOs));

	let isIntelMac = $derived(effectiveOs === 'macos-x64');
	let macPrimary = $derived(
		isIntelMac ? DESKTOP_TARGET_DEFS['macos-x64'] : DESKTOP_TARGET_DEFS['macos-arm64']
	);
	let macAlternate = $derived(
		isIntelMac ? DESKTOP_TARGET_DEFS['macos-arm64'] : DESKTOP_TARGET_DEFS['macos-x64']
	);
</script>

<svelte:head>
	<title>{title('Download')}</title>
	<meta name="description" content={META_DESCRIPTION} />
</svelte:head>
<ShareMeta
	title="Download · repose"
	description={META_DESCRIPTION}
	jsonLd={legalJsonLd('Repose Desktop', META_DESCRIPTION, page.url.pathname)}
/>

<main id="main" tabindex="-1" class="frame dl-page">
	<section class="dl-hero" aria-labelledby="dl-title">
		<div class="dl-copy">
			<h1 id="dl-title" class="hk-h1 dl-title">Repose Desktop</h1>
			<p class="dl-lede">{LEDE}</p>

			{#if effectiveOs === 'other'}
				<div class="dl-other" data-testid="download-other-notice">
					<p class="dl-other-copy">
						Use Workspace in your browser on this device, or grab an installer for Mac or Linux
						below.
					</p>
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
					<a class="hk-btn hk-btn-lg dl-primary" href={workspaceHref}
						>{machine ? `Open ${machine} in browser` : 'Open Workspace in browser'}</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</div>
			{/if}

			<div class="dl-switcher" class:dl-switcher--secondary={effectiveOs === 'other'}>
				<Segmented
					options={[
						{ value: 'macos', label: 'macOS' },
						{ value: 'linux', label: 'Linux' }
					]}
					value={activeTab}
					name="desktop-platform"
					label="Platform"
					size="sm"
					onchange={(next) => (pickedTab = next)}
				/>
			</div>

			{#if activeTab === 'macos'}
				<div class="dl-panel" data-testid="download-panel-macos">
					<div class="dl-act">
						<a
							class="{effectiveOs === 'other' ? 'hk-btn-secondary' : 'hk-btn'} hk-btn-lg dl-primary"
							href={resolve('/download/[target]', { target: macPrimary.target })}
							data-sveltekit-reload
							data-sveltekit-preload-data="off"
							data-testid="download-macos-primary">{macPrimary.label}</a
						>
					</div>
					<p class="dl-meta">
						<a
							class="hk-link"
							href={resolve('/download/[target]', { target: macAlternate.target })}
							data-sveltekit-reload
							data-sveltekit-preload-data="off">{macAlternate.shortLabel}</a
						>
						{#if data.version}
							<span class="sep" aria-hidden="true">·</span>
							<span class="ver">v{data.version}</span>
						{/if}
						<span class="sep" aria-hidden="true">·</span>
						<span>macOS 13+</span>
						<span class="sep" aria-hidden="true">·</span>
						<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- off-site GitHub Releases -->
						<a class="hk-link" href={DESKTOP_RELEASES_URL} target="_blank" rel="noopener noreferrer"
							>All releases</a
						>
					</p>
				</div>
			{:else}
				<div class="dl-panel" data-testid="download-panel-linux">
					<div class="dl-cmd">
						<CommandList
							label="Install Repose Desktop on Linux"
							compact
							commands={[
								{ command: DESKTOP_INSTALL_COMMAND, what: 'the desktop install command' }
							]}
						/>
					</div>
					<p class="dl-meta">
						<a
							class="hk-link"
							href={resolve('/download/[target]', { target: 'linux-deb' })}
							data-sveltekit-reload
							data-sveltekit-preload-data="off">.deb</a
						>
						<span class="sep" aria-hidden="true">·</span>
						<a
							class="hk-link"
							href={resolve('/download/[target]', { target: 'linux-rpm' })}
							data-sveltekit-reload
							data-sveltekit-preload-data="off">.rpm</a
						>
						<span class="sep" aria-hidden="true">·</span>
						<a
							class="hk-link"
							href={resolve('/download/[target]', { target: 'linux-tarball' })}
							data-sveltekit-reload
							data-sveltekit-preload-data="off">.tar.gz</a
						>
						{#if data.version}
							<span class="sep" aria-hidden="true">·</span>
							<span class="ver">v{data.version}</span>
						{/if}
						<span class="sep" aria-hidden="true">·</span>
						<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- off-site GitHub Releases -->
						<a class="hk-link" href={DESKTOP_RELEASES_URL} target="_blank" rel="noopener noreferrer"
							>All releases</a
						>
					</p>
					<p class="dl-note">Installs to <code>~/.local</code> without root and updates itself.</p>
				</div>
			{/if}

			{#if machine && effectiveOs !== 'other'}
				<p class="dl-return">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
					<a class="hk-link" href={workspaceHref} data-testid="download-open-machine"
						>Open {machine} in browser</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</p>
			{/if}
		</div>

		<div class="dl-stage">
			<OnboardingWorkspace desktop slug={machine ?? 'acme-api'} />
		</div>
	</section>

	<section class="dl-capabilities" aria-label="Desktop capabilities">
		<dl class="dl-features">
			<div class="dl-feature">
				<dt>Localhost ports</dt>
				<dd>
					Reach running dev servers at <code>localhost</code> on your laptop, or lend
					<code>adb</code> and <code>ollama</code> back into a machine.
				</dd>
			</div>
			<div class="dl-feature">
				<dt>Chrome bridge</dt>
				<dd>
					Let agents use your laptop's Chrome logins and extensions behind a host allowlist.
				</dd>
			</div>
			<div class="dl-feature">
				<dt>Native alerts</dt>
				<dd>
					Get system notifications when an agent asks or pings you, and check active machines from
					the menu bar.
				</dd>
			</div>
			<div class="dl-feature">
				<dt>CLI login &amp; updates</dt>
				<dd>
					Pick up your existing <code>repose login</code> on first launch, with signed auto-updates.
				</dd>
			</div>
		</dl>
	</section>
</main>

<style>
	.dl-page {
		padding-top: var(--hk-s8);
		padding-bottom: var(--hk-s16);
		outline: none;
	}
	@media (min-width: 1024px) {
		.dl-page {
			padding-top: 3.25rem;
		}
	}

	.dl-hero {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--hk-s8);
		align-items: center;
	}
	@media (min-width: 1024px) {
		.dl-hero {
			grid-template-columns: minmax(0, 33rem) minmax(0, 1fr);
			gap: var(--hk-s12);
		}
	}

	.dl-copy {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		min-width: 0;
	}

	.dl-title {
		margin: 0;
		font-family: var(--hk-font-display);
		font-weight: 400;
		font-size: clamp(1.875rem, 1.4rem + 1.8vw, 2.5rem);
		line-height: 1.12;
		letter-spacing: -0.024em;
		color: var(--hk-text);
	}

	.dl-lede {
		margin: var(--hk-s3) 0 0;
		max-width: var(--hk-w-prose);
		font-size: 0.9375rem;
		line-height: 1.5rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}

	.dl-other {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: var(--hk-s3);
		margin-top: var(--hk-s4);
	}
	.dl-other-copy {
		margin: 0;
		max-width: var(--hk-w-prose);
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
	}

	.dl-switcher {
		margin-top: var(--hk-s6);
	}
	.dl-switcher--secondary {
		width: 100%;
		padding-top: var(--hk-s5);
		border-top: 1px solid var(--hk-hairline);
	}

	.dl-panel {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		width: 100%;
		min-width: 0;
		margin-top: var(--hk-s4);
	}

	.dl-act {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
	}

	.dl-cmd {
		width: 100%;
		max-width: 33rem;
		min-width: 0;
	}
	@media (max-width: 639.98px) {
		.dl-cmd :global(.cl .line) {
			overflow-x: visible;
			font-size: 0.75rem;
			white-space: pre-wrap;
			overflow-wrap: anywhere;
			mask-image: none;
		}
		.dl-cmd :global(.cl .line code) {
			padding-left: 2ch;
			text-indent: -2ch;
		}
	}

	.dl-meta {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem var(--hk-s2);
		margin: var(--hk-s3) 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	.dl-meta .hk-link {
		color: var(--hk-text-2);
	}
	.dl-meta .hk-link:hover {
		color: var(--hk-text);
	}
	.dl-meta .ver {
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		font-variant-numeric: tabular-nums;
	}
	.dl-meta .sep {
		color: var(--hk-text-4);
	}

	.dl-note {
		margin: var(--hk-s2) 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	.dl-note code {
		font-size: 0.75rem;
		color: var(--hk-text-2);
	}

	.dl-return {
		margin: var(--hk-s4) 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
	}

	.dl-stage {
		width: 100%;
		height: 17.5rem;
		min-width: 0;
	}
	@media (min-width: 640px) {
		.dl-stage {
			height: 21rem;
		}
	}
	.dl-stage :global(.scene) {
		border-color: var(--hk-border);
		box-shadow: var(--hk-shadow-dialog);
	}

	.dl-capabilities {
		margin-top: var(--hk-s10);
	}
	@media (min-width: 1024px) {
		.dl-capabilities {
			margin-top: var(--hk-s12);
		}
	}

	.dl-features {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		margin: 0;
	}
	@media (min-width: 768px) {
		.dl-features {
			grid-template-columns: repeat(2, minmax(0, 1fr));
			column-gap: var(--hk-s12);
		}
	}

	.dl-feature {
		padding-block: var(--hk-s4);
		border-top: 1px solid var(--hk-hairline);
	}
	@media (min-width: 768px) {
		.dl-feature {
			padding-block: var(--hk-s5);
		}
	}

	.dl-feature dt {
		margin: 0;
		font-size: 0.875rem;
		font-weight: 600;
		line-height: 1.25rem;
		color: var(--hk-text);
	}

	.dl-feature dd {
		margin: var(--hk-s1) 0 0;
		max-width: var(--hk-w-prose);
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
	}
	.dl-feature dd code {
		font-size: 0.8125rem;
		color: var(--hk-text);
	}

	@media (pointer: coarse), (max-width: 639.98px) {
		.dl-primary.hk-btn-lg {
			height: 2.5rem;
			min-height: 2.5rem;
			padding: 0 1rem;
		}
	}
</style>
