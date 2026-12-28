<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import ShareMeta from '$lib/components/ShareMeta.svelte';
	import {
		DESKTOP_TARGET_DEFS,
		detectDesktopOs,
		parseDesktopOs,
		parseMachineSlug,
		platformTabForOs,
		readClientUaSource,
		refineDesktopOs,
		type DesktopOs,
		type DesktopPlatformTab
	} from '$lib/desktopDownload';
	import CommandList from '$lib/hk/CommandList.svelte';
	import Segmented from '$lib/hk/Segmented.svelte';
	import { DESKTOP_INSTALL_COMMAND, DESKTOP_RELEASES_URL, INSTALL_COMMAND } from '$lib/links';
	import { legalJsonLd } from '$lib/seo';
	import { title } from '$lib/title';
	import type { PageData } from './$types';

	let { data }: { data: PageData } = $props();

	const META_DESCRIPTION =
		'Install Repose Desktop or the repose CLI on macOS and Linux, or open Workspace in your browser.';

	let queryOs = $derived(parseDesktopOs(page.url.searchParams.get('os')));
	let machine = $derived(parseMachineSlug(page.url.searchParams.get('machine')));
	let workspaceHref = $derived(
		machine
			? resolve('/(workspace)/workspace/[machine]', { machine })
			: resolve('/(workspace)/workspace')
	);
	let desktopDocsHref = $derived(resolve('/docs/[slug]', { slug: 'desktop' }));
	let installDocsHref = $derived(resolve('/docs/[slug]', { slug: 'install' }));
	let ownHardwareDocsHref = $derived(resolve('/docs/[slug]', { slug: 'own-hardware' }));

	let clientOs = $state<DesktopOs>('macos-arm64');
	let pickedTab = $state<DesktopPlatformTab | null>(null);

	let prevQueryOs = $state<DesktopOs | undefined>(undefined);
	$effect(() => {
		if (queryOs !== prevQueryOs) {
			prevQueryOs = queryOs;
			pickedTab = null;
		}
	});

	onMount(() => {
		if (typeof navigator === 'undefined') return;
		const src = readClientUaSource();
		clientOs = detectDesktopOs(src);
		let cancelled = false;
		void refineDesktopOs(src).then((refined) => {
			if (!cancelled) clientOs = refined;
		});
		return () => {
			cancelled = true;
		};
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

	const HERO_ALT =
		'Repose Workspace running an agent thread with an inline cloud grant approval alongside a live localhost preview.';

	const APPLE_PATH =
		'M18.71 19.5c-.83 1.24-1.71 2.45-3.05 2.47-1.34.03-1.77-.79-3.29-.79-1.53 0-2 .77-3.27.82-1.31.05-2.3-1.32-3.14-2.53C4.25 17 2.94 12.45 4.7 9.39c.87-1.52 2.43-2.48 4.12-2.51 1.28-.02 2.5.87 3.29.87.78 0 2.26-1.07 3.81-.91.65.03 2.47.26 3.64 1.98-.09.06-2.17 1.28-2.15 3.81.03 3.02 2.65 4.03 2.68 4.04-.03.07-.42 1.44-1.38 2.83M15.96 6.33c.64-.78 1.08-1.86.96-2.94-.93.04-2.06.62-2.72 1.4-.58.68-1.1 1.79-.96 2.84 1.04.08 2.08-.52 2.72-1.3';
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
	<!-- Band 1: Breathable Hero Header + OS-Smart Primary Download + Unchromed Showcase -->
	<section class="dl-hero" aria-labelledby="dl-title">
		<div class="dl-head">
			<h1 id="dl-title" class="dl-title">Download Repose</h1>
			<p class="dl-lede">
				Install the desktop app or CLI to connect to your machines, or open Workspace in your
				browser.
			</p>

			<div id="dl-install" class="dl-actions">
				{#if effectiveOs === 'other'}
					<div class="dl-other" data-testid="download-other-notice">
						<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
						<a class="hk-btn hk-btn-lg dl-cta" href={workspaceHref}>
							<svg class="cta-icon" viewBox="0 0 18 18" width="16" height="16" fill="none" aria-hidden="true">
								<circle cx="9" cy="9" r="6.75" stroke="currentColor" stroke-width="1.4" />
								<ellipse cx="9" cy="9" rx="3" ry="6.75" stroke="currentColor" stroke-width="1.3" />
								<path d="M2.6 9h12.8" stroke="currentColor" stroke-width="1.3" />
							</svg>
							<span>{machine ? `Open ${machine} in browser` : 'Open Workspace in browser'}</span>
						</a>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					</div>
				{/if}

				<div class="dl-controls" class:dl-controls--tucked={effectiveOs === 'other'}>
					<div class="dl-switcher">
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
							<a
								class="{effectiveOs === 'other' ? 'hk-btn-secondary' : 'hk-btn'} hk-btn-lg dl-cta"
								href={resolve('/download/[target]', { target: macPrimary.target })}
								data-sveltekit-reload
								data-sveltekit-preload-data="off"
								data-testid="download-macos-primary"
							>
								<svg class="cta-icon" viewBox="0 0 24 24" width="16" height="16" aria-hidden="true">
									<path d={APPLE_PATH} fill="currentColor" />
								</svg>
								<span>{macPrimary.label}</span>
							</a>

							<p class="dl-meta">
								<a
									class="hk-link"
									href={resolve('/download/[target]', { target: macAlternate.target })}
									data-sveltekit-reload
									data-sveltekit-preload-data="off">{macAlternate.shortLabel} (.dmg)</a
								>
								{#if data.version}
									<span class="sep" aria-hidden="true">·</span>
									<span class="ver">v{data.version}</span>
								{/if}
								<span class="sep" aria-hidden="true">·</span>
								<span>macOS 13+</span>
								<span class="sep" aria-hidden="true">·</span>
								<!-- eslint-disable svelte/no-navigation-without-resolve -- off-site GitHub Releases -->
								<a
									class="hk-link"
									href={DESKTOP_RELEASES_URL}
									target="_blank"
									rel="noopener noreferrer">All releases</a
								>
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
								{#if machine && effectiveOs !== 'other'}
									<span class="sep" aria-hidden="true">·</span>
									<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
									<a class="hk-link" href={workspaceHref} data-testid="download-open-machine"
										>Open {machine} in browser</a
									>
									<!-- eslint-enable svelte/no-navigation-without-resolve -->
								{/if}
							</p>
						</div>
					{:else}
						<div class="dl-panel" data-testid="download-panel-linux">
							<div class="dl-hero-cmd">
								<CommandList
									label="Install Repose Desktop on Linux"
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
								<!-- eslint-disable svelte/no-navigation-without-resolve -- off-site GitHub Releases -->
								<a
									class="hk-link"
									href={DESKTOP_RELEASES_URL}
									target="_blank"
									rel="noopener noreferrer">All releases</a
								>
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
								{#if machine && effectiveOs !== 'other'}
									<span class="sep" aria-hidden="true">·</span>
									<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
									<a class="hk-link" href={workspaceHref} data-testid="download-open-machine"
										>Open {machine} in browser</a
									>
									<!-- eslint-enable svelte/no-navigation-without-resolve -->
								{/if}
							</p>
						</div>
					{/if}
				</div>
			</div>
		</div>

		<figure class="ws-showcase" aria-label="Repose Workspace screenshot">
			<picture class="ws-pic ws-pic--light">
				<source
					media="(max-width: 767.98px)"
					srcset="/download/workspace-mobile-light.webp"
					width="840"
					height="1240"
				/>
				<img
					class="ws-shot"
					src="/download/workspace-light.webp"
					alt={HERO_ALT}
					width="2048"
					height="1180"
					fetchpriority="high"
					decoding="async"
				/>
			</picture>
			<picture class="ws-pic ws-pic--dark">
				<source
					media="(max-width: 767.98px)"
					srcset="/download/workspace-mobile-dark.webp"
					width="840"
					height="1240"
				/>
				<img
					class="ws-shot"
					src="/download/workspace-dark.webp"
					alt={HERO_ALT}
					width="2048"
					height="1180"
					fetchpriority="high"
					decoding="async"
				/>
			</picture>
		</figure>
	</section>

	<!-- Band 2: All Surfaces & Packages -->
	<section class="surfaces-band" aria-labelledby="surfaces-heading">
		<div class="surfaces-head">
			<h2 id="surfaces-heading" class="surfaces-title">Desktop, CLI, and web</h2>
			<p class="surfaces-sub">
				Connect to your remote Linux VMs from any device, on Repose Cloud or your own hardware.
			</p>
		</div>

		<div class="surfaces-grid">
			<!-- 1. Desktop app -->
			<article class="surface-card">
				<div class="card-head">
					<span class="surface-icon surface-icon--desktop" aria-hidden="true">
						<svg viewBox="0 0 20 20" width="18" height="18" fill="none">
							<rect x="2.25" y="3.25" width="15.5" height="11" rx="2.25" class="icon-screen-fill" />
							<path d="M2.5 6.25h15" class="icon-screen-bar" stroke-width="1.2" />
							<rect
								x="2.25"
								y="3.25"
								width="15.5"
								height="11"
								rx="2.25"
								class="icon-screen-stroke"
								stroke-width="1.35"
							/>
							<path
								d="M7 17h6M10 14.5V17"
								class="icon-screen-stand"
								stroke-width="1.35"
								stroke-linecap="round"
							/>
						</svg>
					</span>
					<h3 class="card-title">Desktop app</h3>
				</div>

				<p class="card-note">Native app with localhost port forwarding and Chrome bridge.</p>

				<div class="card-body">
					<ul class="pkg-box" aria-label="Desktop packages">
						<li class="pkg-item">
							<a
								class="pkg-row pkg-row--link"
								href={resolve('/download/[target]', { target: 'macos-arm64' })}
								data-sveltekit-reload
								data-sveltekit-preload-data="off"
							>
								<span class="pkg-label">
									<svg
										class="os-mark os-mark--apple"
										viewBox="0 0 24 24"
										width="14"
										height="14"
										aria-hidden="true"
									>
										<path d={APPLE_PATH} fill="currentColor" />
									</svg>
									<span>macOS · Apple Silicon</span>
								</span>
								<span class="pkg-ext">
									<code>.dmg</code>
									<svg viewBox="0 0 14 14" width="12" height="12" fill="none" aria-hidden="true">
										<path
											d="M7 2.5v7.25M4.25 7.25L7 10l2.75-2.75M3 11.75h8"
											stroke="currentColor"
											stroke-width="1.3"
											stroke-linecap="round"
											stroke-linejoin="round"
										/>
									</svg>
								</span>
							</a>
						</li>

						<li class="pkg-item">
							<a
								class="pkg-row pkg-row--link"
								href={resolve('/download/[target]', { target: 'macos-x64' })}
								data-sveltekit-reload
								data-sveltekit-preload-data="off"
							>
								<span class="pkg-label">
									<svg
										class="os-mark os-mark--apple"
										viewBox="0 0 24 24"
										width="14"
										height="14"
										aria-hidden="true"
									>
										<path d={APPLE_PATH} fill="currentColor" />
									</svg>
									<span>macOS · Intel</span>
								</span>
								<span class="pkg-ext">
									<code>.dmg</code>
									<svg viewBox="0 0 14 14" width="12" height="12" fill="none" aria-hidden="true">
										<path
											d="M7 2.5v7.25M4.25 7.25L7 10l2.75-2.75M3 11.75h8"
											stroke="currentColor"
											stroke-width="1.3"
											stroke-linecap="round"
											stroke-linejoin="round"
										/>
									</svg>
								</span>
							</a>
						</li>

						<li class="pkg-item pkg-row pkg-row--multi">
							<span class="pkg-label">
								<!-- Crisp miniature Tux penguin with subtle golden-amber beak & feet -->
								<svg
									class="os-mark os-mark--linux"
									viewBox="0 0 20 20"
									width="14"
									height="14"
									aria-hidden="true"
								>
									<ellipse cx="7.1" cy="17.5" rx="2.3" ry="1.15" fill="#d97706" />
									<ellipse cx="12.9" cy="17.5" rx="2.3" ry="1.15" fill="#d97706" />
									<path
										d="M10 2.1c-2.6 0-4.2 1.95-4.45 4.85-.28 1.55-1.4 3.2-1.4 5.1 0 2.9 2.35 5.15 5.85 5.15s5.85-2.25 5.85-5.15c0-1.9-1.12-3.55-1.4-5.1C14.2 4.05 12.6 2.1 10 2.1Z"
										class="tux-coat"
									/>
									<ellipse cx="10" cy="12.45" rx="3.25" ry="4.05" fill="#fafafa" />
									<circle cx="8.7" cy="5.65" r="0.85" fill="#fafafa" />
									<circle cx="11.3" cy="5.65" r="0.85" fill="#fafafa" />
									<circle cx="8.85" cy="5.7" r="0.42" fill="#18181b" />
									<circle cx="11.15" cy="5.7" r="0.42" fill="#18181b" />
									<path d="M8.35 7.2c.95-.35 2.35-.35 3.3 0L10 8.65 8.35 7.2Z" fill="#f59e0b" />
								</svg>
								<span>Linux x86_64</span>
							</span>
							<span class="pkg-formats">
								<a
									class="pkg-chip"
									href={resolve('/download/[target]', { target: 'linux-deb' })}
									data-sveltekit-reload
									data-sveltekit-preload-data="off">.deb</a
								>
								<a
									class="pkg-chip"
									href={resolve('/download/[target]', { target: 'linux-rpm' })}
									data-sveltekit-reload
									data-sveltekit-preload-data="off">.rpm</a
								>
								<a
									class="pkg-chip"
									href={resolve('/download/[target]', { target: 'linux-tarball' })}
									data-sveltekit-reload
									data-sveltekit-preload-data="off">.tar.gz</a
								>
							</span>
						</li>
					</ul>
				</div>

				<div class="card-foot">
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- resolved above -->
					<a class="card-more" href={desktopDocsHref}>Desktop docs</a>
				</div>
			</article>

			<!-- 2. CLI -->
			<article class="surface-card">
				<div class="card-head">
					<span class="surface-icon surface-icon--cli" aria-hidden="true">
						<svg viewBox="0 0 20 20" width="18" height="18" fill="none">
							<rect x="2" y="3" width="16" height="14" rx="2.5" fill="#141417" stroke="#2e2e36" stroke-width="1.2" />
							<path
								d="M5.75 7.75L8.75 10l-3 2.25"
								stroke="#34d399"
								stroke-width="1.5"
								stroke-linecap="round"
								stroke-linejoin="round"
							/>
							<path
								d="M10.5 12.25h3.75"
								stroke="#e4e4e7"
								stroke-width="1.5"
								stroke-linecap="round"
							/>
						</svg>
					</span>
					<h3 class="card-title">CLI</h3>
				</div>

				<p class="card-note">Manage machines, SSH, and ports from macOS, Linux, or WSL.</p>

				<div class="card-body">
					<div class="card-cmd">
						<CommandList
							label="Install the repose CLI"
							compact
							commands={[{ command: INSTALL_COMMAND, what: 'the CLI install command' }]}
						/>
					</div>
					<p class="card-tech">macOS &amp; Linux (ARM64, x86_64) · Windows via WSL</p>
				</div>

				<div class="card-foot">
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- resolved above -->
					<a class="card-more" href={installDocsHref}>CLI install docs</a>
				</div>
			</article>

			<!-- 3. Web & own hardware -->
			<article class="surface-card">
				<div class="card-head">
					<span class="surface-icon surface-icon--web" aria-hidden="true">
						<svg viewBox="0 0 20 20" width="18" height="18" fill="none">
							<circle cx="10" cy="10" r="7.25" class="icon-globe-fill" />
							<circle cx="10" cy="10" r="7.25" class="icon-globe-stroke" stroke-width="1.35" />
							<ellipse cx="10" cy="10" rx="3.2" ry="7.25" class="icon-globe-stroke" stroke-width="1.2" />
							<path d="M3.1 10h13.8" class="icon-globe-stroke" stroke-width="1.2" />
						</svg>
					</span>
					<h3 class="card-title">Web &amp; own hardware</h3>
				</div>

				<p class="card-note">
					Open Workspace from any browser or phone, or run VMs on your own Mac mini or Linux server.
				</p>

				<div class="card-body">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
					<a class="hk-btn-secondary web-btn" href={workspaceHref}>
						<span>Open Web Workspace</span>
						<svg viewBox="0 0 14 14" width="13" height="13" fill="none" aria-hidden="true">
							<path
								d="M4.25 9.75l5.5-5.5M5.25 4.25h4.5v4.5"
								stroke="currentColor"
								stroke-width="1.35"
								stroke-linecap="round"
								stroke-linejoin="round"
							/>
						</svg>
					</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</div>

				<div class="card-foot">
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- resolved above -->
					<a class="card-more" href={ownHardwareDocsHref}>Host on your own hardware</a>
				</div>
			</article>
		</div>
	</section>
</main>

<style>
	.dl-page {
		padding-top: 2.5rem;
		padding-bottom: 3rem;
		outline: none;
	}
	@media (min-width: 768px) {
		.dl-page {
			padding-top: 3.75rem;
			padding-bottom: 3.5rem;
		}
	}

	.sep {
		color: var(--hk-text-4);
	}

	.ver {
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		font-variant-numeric: tabular-nums;
	}

	/* ---------- Band 1: Breathable Hero + Showcase ---------- */
	.dl-hero {
		display: flex;
		flex-direction: column;
		align-items: center;
	}

	.dl-head {
		display: flex;
		flex-direction: column;
		align-items: center;
		text-align: center;
		width: 100%;
		max-width: 44rem;
	}

	.dl-title {
		margin: 0;
		font-family: var(--hk-font-display);
		font-weight: 400;
		font-size: clamp(2.125rem, 1.65rem + 1.9vw, 2.875rem);
		line-height: 1.08;
		letter-spacing: -0.025em;
		color: var(--hk-text);
		text-wrap: balance;
	}

	.dl-lede {
		margin: 0.875rem 0 0;
		max-width: 35rem;
		font-size: 1.03125rem;
		line-height: 1.55;
		color: var(--hk-text-2);
		text-wrap: balance;
	}

	.dl-actions {
		display: flex;
		flex-direction: column;
		align-items: center;
		width: 100%;
		margin-top: 1.75rem;
		scroll-margin-top: calc(var(--hk-header-h) + 1.5rem);
	}

	.dl-other {
		display: flex;
		flex-direction: column;
		align-items: center;
		margin-bottom: 1.125rem;
	}

	.dl-controls {
		display: flex;
		flex-direction: column;
		align-items: center;
		width: 100%;
	}
	.dl-controls--tucked {
		padding-top: 1rem;
		border-top: 1px solid var(--hk-hairline);
		max-width: 24rem;
	}

	.dl-switcher {
		display: flex;
		justify-content: center;
	}

	.dl-panel {
		display: flex;
		flex-direction: column;
		align-items: center;
		width: 100%;
		margin-top: 0.875rem;
	}
	@media (min-width: 768px) {
		.dl-panel {
			min-height: 4.5rem;
		}
	}

	.dl-cta {
		gap: 0.5rem;
	}
	.cta-icon {
		flex-shrink: 0;
	}

	.dl-hero-cmd {
		display: flex;
		justify-content: center;
		width: 100%;
		text-align: left;
	}
	@media (max-width: 639.98px) {
		.dl-hero-cmd :global(.hk-code.cl) {
			width: 100%;
			min-width: 0;
		}
		.dl-hero-cmd :global(.cl .line) {
			overflow-x: visible;
			font-size: 0.75rem;
			white-space: pre-wrap;
			overflow-wrap: anywhere;
			mask-image: none;
		}
		.dl-hero-cmd :global(.cl .line code) {
			padding-left: 2ch;
			text-indent: -2ch;
		}
	}

	.dl-meta {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: center;
		gap: 0.25rem 0.5rem;
		margin: 0.625rem 0 0;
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

	/* Clean, unchromed Workspace showcase frame aligned flush to the .frame grid */
	.ws-showcase {
		margin: 2.25rem auto 0;
		width: 100%;
		max-width: 24.5rem;
		border-radius: var(--hk-radius-lg);
		border: 1px solid var(--hk-border);
		overflow: hidden;
		background: var(--hk-surface);
		box-shadow:
			0 1px 2px rgb(9 9 11 / 0.04),
			0 18px 44px -16px rgb(9 9 11 / 0.12);
	}
	@media (min-width: 768px) {
		.ws-showcase {
			margin-top: 3rem;
			max-width: none;
			border-radius: var(--hk-radius-xl);
		}
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not([data-theme='light']):not(.light)) .ws-showcase {
			box-shadow: 0 24px 56px -18px rgb(0 0 0 / 0.65);
		}
	}
	:global(:root[data-theme='dark']) .ws-showcase,
	:global(:root.dark) .ws-showcase {
		box-shadow: 0 24px 56px -18px rgb(0 0 0 / 0.65);
	}

	.ws-pic {
		display: block;
	}
	.ws-pic--dark {
		display: none;
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not([data-theme='light']):not(.light)) .ws-pic--light {
			display: none;
		}
		:global(:root:not([data-theme='light']):not(.light)) .ws-pic--dark {
			display: block;
		}
	}
	:global(:root[data-theme='dark']) .ws-pic--light,
	:global(:root.dark) .ws-pic--light {
		display: none;
	}
	:global(:root[data-theme='dark']) .ws-pic--dark,
	:global(:root.dark) .ws-pic--dark {
		display: block;
	}

	.ws-shot {
		display: block;
		width: 100%;
		height: auto;
		aspect-ratio: 840 / 1240;
	}
	@media (min-width: 768px) {
		.ws-shot {
			aspect-ratio: 2048 / 1180;
		}
	}

	/* ---------- Band 2: All Surfaces & Packages ---------- */
	.surfaces-band {
		margin-top: 3rem;
		padding-top: 2.25rem;
		border-top: 1px solid var(--hk-hairline);
	}
	@media (min-width: 1024px) {
		.surfaces-band {
			margin-top: 3.5rem;
			padding-top: 2.5rem;
		}
	}

	.surfaces-head {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
	}
	@media (min-width: 960px) {
		.surfaces-head {
			flex-direction: row;
			align-items: baseline;
			justify-content: space-between;
			gap: 2rem;
		}
	}

	.surfaces-title {
		margin: 0;
		font-family: var(--hk-font-display);
		font-weight: 400;
		font-size: clamp(1.5rem, 1.25rem + 1vw, 1.875rem);
		line-height: 1.15;
		letter-spacing: -0.02em;
		color: var(--hk-text);
	}

	.surfaces-sub {
		margin: 0;
		font-size: 0.90625rem;
		line-height: 1.45;
		color: var(--hk-text-2);
	}

	.surfaces-grid {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 1rem;
		margin-top: 1.375rem;
	}
	@media (min-width: 960px) {
		.surfaces-grid {
			grid-template-columns: repeat(3, minmax(0, 1fr));
			gap: 1.125rem;
		}
	}

	.surface-card {
		display: flex;
		flex-direction: column;
		min-width: 0;
		padding: 1.1875rem 1.25rem;
		background: var(--hk-surface);
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-lg);
	}

	.card-head {
		display: flex;
		align-items: center;
		gap: 0.625rem;
	}

	.surface-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 2rem;
		height: 2rem;
		flex-shrink: 0;
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		border: 1px solid var(--hk-border);
	}
	.surface-icon--cli {
		background: #141417;
		border-color: #2a2a32;
	}

	/* Subtle real color for Desktop & Web platform icons */
	.icon-screen-fill {
		fill: rgb(37 99 235 / 0.1);
	}
	.icon-screen-bar {
		stroke: rgb(37 99 235 / 0.35);
	}
	.icon-screen-stroke {
		stroke: #2563eb;
	}
	.icon-screen-stand {
		stroke: var(--hk-text-2);
	}
	.icon-globe-fill {
		fill: rgb(2 132 199 / 0.1);
	}
	.icon-globe-stroke {
		stroke: #0284c7;
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not([data-theme='light']):not(.light)) .icon-screen-fill {
			fill: rgb(96 165 250 / 0.14);
		}
		:global(:root:not([data-theme='light']):not(.light)) .icon-screen-bar {
			stroke: rgb(96 165 250 / 0.35);
		}
		:global(:root:not([data-theme='light']):not(.light)) .icon-screen-stroke {
			stroke: #60a5fa;
		}
		:global(:root:not([data-theme='light']):not(.light)) .icon-globe-fill {
			fill: rgb(56 189 248 / 0.12);
		}
		:global(:root:not([data-theme='light']):not(.light)) .icon-globe-stroke {
			stroke: #38bdf8;
		}
	}
	:global(:root[data-theme='dark']) .icon-screen-fill,
	:global(:root.dark) .icon-screen-fill {
		fill: rgb(96 165 250 / 0.14);
	}
	:global(:root[data-theme='dark']) .icon-screen-bar,
	:global(:root.dark) .icon-screen-bar {
		stroke: rgb(96 165 250 / 0.35);
	}
	:global(:root[data-theme='dark']) .icon-screen-stroke,
	:global(:root.dark) .icon-screen-stroke {
		stroke: #60a5fa;
	}
	:global(:root[data-theme='dark']) .icon-globe-fill,
	:global(:root.dark) .icon-globe-fill {
		fill: rgb(56 189 248 / 0.12);
	}
	:global(:root[data-theme='dark']) .icon-globe-stroke,
	:global(:root.dark) .icon-globe-stroke {
		stroke: #38bdf8;
	}

	.card-title {
		margin: 0;
		font-family: var(--hk-font-sans);
		font-size: 0.96875rem;
		font-weight: 600;
		line-height: 1.3;
		letter-spacing: -0.01em;
		color: var(--hk-text);
	}

	.card-note {
		margin: 0.5rem 0 0;
		font-size: 0.875rem;
		line-height: 1.45;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}

	.card-body {
		display: flex;
		flex-direction: column;
		flex: 1;
		margin-top: 0.9375rem;
		min-width: 0;
	}

	/* Nested package list inside Desktop card: uses --hk-field / --hk-field-on (I-2623) */
	.pkg-box {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		overflow: hidden;
	}

	.pkg-item + .pkg-item {
		border-top: 1px solid var(--hk-hairline);
	}

	.pkg-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		min-height: 2.125rem;
		padding: 0.3125rem 0.6875rem;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text);
		text-decoration: none;
	}
	.pkg-row--link {
		transition: background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.pkg-row--link:hover {
		background: var(--hk-field-on);
	}

	.pkg-label {
		display: inline-flex;
		align-items: center;
		gap: 0.4375rem;
		min-width: 0;
		font-weight: 500;
	}

	.os-mark {
		flex-shrink: 0;
	}
	.os-mark--apple {
		color: var(--hk-text-2);
	}
	.tux-coat {
		fill: #1f1f23;
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not([data-theme='light']):not(.light)) .tux-coat {
			fill: #1f1f23;
			stroke: #71717a;
			stroke-width: 0.65;
		}
	}
	:global(:root[data-theme='dark']) .tux-coat,
	:global(:root.dark) .tux-coat {
		fill: #1f1f23;
		stroke: #71717a;
		stroke-width: 0.65;
	}

	.pkg-ext {
		display: inline-flex;
		align-items: center;
		gap: 0.3125rem;
		color: var(--hk-text-3);
		flex-shrink: 0;
	}
	.pkg-row--link:hover .pkg-ext {
		color: var(--hk-text);
	}
	.pkg-ext code {
		padding: 0;
		border: 0;
		background: none;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: inherit;
	}

	.pkg-formats {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem;
	}

	.pkg-chip {
		display: inline-flex;
		align-items: center;
		padding: 0.125rem 0.375rem;
		border-radius: var(--hk-radius-xs);
		border: 1px solid var(--hk-border);
		background: var(--hk-field);
		font-family: var(--hk-font-mono);
		font-size: 0.71875rem;
		line-height: 1.125rem;
		color: var(--hk-text-2);
		text-decoration: none;
		transition:
			background-color var(--hk-dur-fast) var(--hk-ease),
			border-color var(--hk-dur-fast) var(--hk-ease),
			color var(--hk-dur-fast) var(--hk-ease);
	}
	.pkg-chip:hover {
		background: var(--hk-field-on);
		border-color: var(--hk-border-strong);
		color: var(--hk-text);
	}

	/* CLI card command: show full command cleanly without horizontal cutoff */
	.card-cmd {
		width: 100%;
		min-width: 0;
	}
	.card-cmd :global(.hk-code.cl) {
		--hk-code-bg: var(--hk-field);
	}
	.card-cmd :global(.cl .line) {
		overflow-x: visible;
		font-size: 0.75rem;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		mask-image: none;
	}
	.card-cmd :global(.cl .line code) {
		padding-left: 2ch;
		text-indent: -2ch;
	}

	.card-tech {
		margin: 0.5625rem 0 0;
		font-size: 0.78125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}

	/* Secondary button inside Web card takes --hk-field / --hk-field-on (I-2623) */
	.surface-card .web-btn {
		width: fit-content;
		background: var(--hk-field);
		border-color: var(--hk-border);
	}
	.surface-card .web-btn:hover {
		background: var(--hk-field-on);
		border-color: var(--hk-border-strong);
	}

	.card-foot {
		margin-top: auto;
		padding-top: 0.9375rem;
	}

	.card-more {
		display: inline-flex;
		align-items: center;
		font-size: 0.8125rem;
		font-weight: 500;
		color: var(--hk-accent);
		text-decoration: none;
	}
	.card-more:hover {
		text-decoration: underline;
		text-underline-offset: 3px;
	}
	.card-more::after {
		content: '\00a0\2192';
	}
</style>
