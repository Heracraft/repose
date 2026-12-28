<!--
  Non-blocking corner card in hosted Web Workspace nudging macOS and Linux x64
  browser users toward Repose Desktop (/download). Visually kin to Dashboard's
  OnboardingOverlay `workspace-nudge` card, built strictly with Workspace
  obsidian/alabaster semantic tokens (DECISIONS I-2346, I-2623).
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { browserStorage } from '$lib/components/project/onboarding';
	import {
		canRefineDesktopOs,
		detectDesktopOs,
		readClientUaSource,
		refineDesktopOs,
		type DesktopOs
	} from '$lib/desktopDownload';
	import {
		DESKTOP_NUDGE_COPY,
		DESKTOP_NUDGE_TITLE,
		desktopNudgeCtaLabel,
		desktopNudgeHref,
		hasDesktopBridgeGlobal,
		readDesktopNudgeDismissed,
		shouldShowDesktopNudge,
		writeDesktopNudgeDismissed
	} from '$lib/workspace/desktopNudge';
	import { subscribeWorkspaceHost, workspaceHost } from '$lib/workspace/host';

	let {
		open,
		previewOpen,
		visible = $bindable(false),
		isHosted = false,
		initialized = false,
		machineCount = 0,
		paused = false,
		desktopOs,
		machineSlug = '',
		onDismiss
	}: {
		/** Optional explicit open boolean; when omitted, computed via shouldShowDesktopNudge. */
		open?: boolean;
		/** Optional preview/test override that shows the card regardless of store init. */
		previewOpen?: boolean;
		/** Bindable live visibility flag so WorkspaceShell can reserve desktop gutter space. */
		visible?: boolean;
		/** True when Workspace runs in hosted web mode rather than local daemon mode. */
		isHosted?: boolean;
		/** True once Workspace fleet initialization completes. */
		initialized?: boolean;
		/** Number of machines in the account's fleet. */
		machineCount?: number;
		/** Pauses display without writing dismissal while an inspector, beside pane, or dialog is open. */
		paused?: boolean;
		/** Optional OS override for previews and tests; auto-detected in the browser. */
		desktopOs?: DesktopOs;
		/** Active machine slug used for ?machine=<slug> return link and miniature header. */
		machineSlug?: string;
		/** Optional callback fired when dismissed via ×, Escape, or CTA click. */
		onDismiss?: () => void;
	} = $props();

	const uid = $props.id();
	const titleId = `${uid}-dn-title`;

	let hostTick = $state(0);
	let detectedOs = $state<DesktopOs | undefined>(undefined);
	let storedDismissed = $state(readDesktopNudgeDismissed(browserStorage()));
	let dismissedInSession = $state(false);

	let prevPreviewOpen = $state<boolean | undefined>(undefined);
	$effect(() => {
		if (previewOpen !== prevPreviewOpen) {
			if (previewOpen === true && prevPreviewOpen === false) {
				dismissedInSession = false;
			}
			prevPreviewOpen = previewOpen;
		}
	});

	let prevExplicitOpen = $state<boolean | undefined>(undefined);
	$effect(() => {
		if (open !== prevExplicitOpen) {
			if (open === true && prevExplicitOpen === false) {
				dismissedInSession = false;
			}
			prevExplicitOpen = open;
		}
	});

	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostTick += 1;
		});
	});

	onMount(() => {
		storedDismissed = readDesktopNudgeDismissed(browserStorage());
		if (typeof navigator === 'undefined') return;
		const src = readClientUaSource();
		const syncOs = detectDesktopOs(src);
		if (syncOs === 'other' || !canRefineDesktopOs(src)) {
			detectedOs = syncOs;
			return;
		}
		let cancelled = false;
		void refineDesktopOs(src).then((refined) => {
			if (!cancelled) detectedOs = refined;
		});
		return () => {
			cancelled = true;
		};
	});

	const hostKind = $derived.by(() => {
		void hostTick;
		return workspaceHost.kind;
	});

	const hasDesktopBridge = $derived.by(() => {
		void hostTick;
		return hasDesktopBridgeGlobal();
	});

	const effectiveOs = $derived<DesktopOs | undefined>(desktopOs ?? detectedOs);
	const stageSlug = $derived(machineSlug || 'acme-api');
	const ctaLabel = $derived(desktopNudgeCtaLabel(effectiveOs ?? 'macos-arm64'));
	const downloadHref = $derived(desktopNudgeHref(machineSlug, resolve('/download')));

	const isVisible = $derived.by(() => {
		if (hostKind === 'desktop' || hasDesktopBridge) return false;
		if (!effectiveOs || effectiveOs === 'other') return false;
		if (paused || dismissedInSession) return false;
		if (previewOpen !== undefined) return previewOpen;
		if (open !== undefined) return open;
		return shouldShowDesktopNudge({
			isHosted,
			hostKind,
			hasDesktopBridge,
			os: effectiveOs,
			initialized,
			machineCount,
			dismissed: storedDismissed,
			paused
		});
	});

	$effect(() => {
		if (visible !== isVisible) {
			visible = isVisible;
		}
	});

	function dismiss(): void {
		dismissedInSession = true;
		storedDismissed = true;
		visible = false;
		writeDesktopNudgeDismissed(browserStorage());
		onDismiss?.();
	}

	function onKeydown(e: KeyboardEvent): void {
		if (!isVisible || e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey) return;
		if (e.key === 'Escape' && !document.querySelector('dialog[open]')) {
			dismiss();
		}
	}
</script>

<svelte:window onkeydown={onKeydown} />

{#if isVisible}
	<aside
		class="dn-card"
		aria-labelledby={titleId}
		data-testid="ws-desktop-nudge"
		data-os={effectiveOs}
	>
		<div class="dn-head">
			<h2 id={titleId} class="dn-title">{DESKTOP_NUDGE_TITLE}</h2>
			<button
				type="button"
				class="dn-close ws-interactive"
				aria-label="Dismiss"
				data-testid="ws-desktop-nudge-dismiss"
				onclick={dismiss}
			>
				<svg viewBox="0 0 16 16" aria-hidden="true">
					<path d="M4 4l8 8M12 4l-8 8" />
				</svg>
			</button>
		</div>

		<p class="dn-say">{DESKTOP_NUDGE_COPY}</p>

		<div class="dn-stage" aria-hidden="true">
			<div class="dn-window">
				<div class="dn-winbar">
					{#if effectiveOs !== 'linux-x64'}
						<span class="dn-dots" data-testid="ws-desktop-nudge-dots">
							<i></i><i></i><i></i>
						</span>
					{/if}
					<span class="dn-wintitle">
						<span class="dn-app">Repose</span>
						<span class="dn-sep">/</span>
						<span class="dn-slug">{stageSlug}</span>
					</span>
					{#if effectiveOs === 'linux-x64'}
						<span class="dn-linux-controls" data-testid="ws-desktop-nudge-linux-controls">
							<svg viewBox="0 0 9 9">
								<path d="M1.75 4.5h5.5" />
							</svg>
							<svg viewBox="0 0 9 9">
								<rect x="1.75" y="1.75" width="5.5" height="5.5" rx="0.75" />
							</svg>
							<svg viewBox="0 0 9 9">
								<path d="M2 2l5 5M7 2L2 7" />
							</svg>
						</span>
					{/if}
				</div>

				<div class="dn-rows">
					<div class="dn-row">
						<span class="dn-row-main">
							<svg class="dn-ico" viewBox="0 0 16 16">
								<circle cx="8" cy="8" r="5.5" />
								<ellipse cx="8" cy="8" rx="2.5" ry="5.5" />
								<path d="M2.6 8h10.8" />
							</svg>
							<span class="dn-port">localhost:3000</span>
						</span>
						<span class="dn-readout">
							<span class="dn-status-dot"></span>
							<span>Forwarded</span>
						</span>
					</div>

					<div class="dn-row">
						<span class="dn-row-main">
							<svg class="dn-ico" viewBox="0 0 16 16">
								<circle cx="8" cy="8" r="5.5" />
								<circle cx="8" cy="8" r="2.1" />
								<path d="M8 5.9h5.1M6.2 9.1 3.6 4.7M9.8 9.1l-2.5 4.3" />
							</svg>
							<span class="dn-feature">Chrome bridge</span>
						</span>
						<span class="dn-readout">
							<span class="dn-status-dot"></span>
							<span>Connected</span>
						</span>
					</div>
				</div>
			</div>
		</div>

		<div class="dn-actions">
			<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
			<a
				class="hk-btn hk-btn-sm dn-cta"
				href={downloadHref}
				data-testid="ws-desktop-nudge-cta"
				onclick={dismiss}>{ctaLabel}</a
			>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		</div>
	</aside>
{/if}

<style>
	/* Below 1180px: render in-flow above the chat scroll container so messages
	   and the header are never covered or clipped. */
	.dn-card {
		position: static;
		display: flex;
		flex: none;
		flex-direction: column;
		width: auto;
		margin: 12px 12px 4px;
		box-sizing: border-box;
		padding: 14px 15px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-lg);
		background: var(--ws-pop-bg);
		box-shadow: none;
		color: var(--ws-ink);
		animation: dn-enter var(--ws-dur-pop, 160ms) var(--ws-ease-out);
	}

	/* Wide desktop (>= 1180px): float in the top-right corner of .ws-main-body. */
	@media (min-width: 1180px) {
		.dn-card {
			position: absolute;
			top: 16px;
			right: 16px;
			z-index: 25;
			width: 288px;
			margin: 0;
			box-shadow: var(--ws-pop-shadow);
		}
	}

	.dn-head {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 12px;
		margin-bottom: 4px;
	}

	.dn-title {
		margin: 0;
		font-family: inherit;
		font-size: 0.9375rem;
		font-weight: 600;
		line-height: 1.3;
		letter-spacing: -0.015em;
		color: var(--ws-ink);
	}

	.dn-close {
		position: relative;
		display: grid;
		flex: none;
		place-items: center;
		width: 32px;
		height: 32px;
		margin: -7px -9px -7px 0;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.dn-close::before {
		content: '';
		position: absolute;
		inset: -8px;
	}

	@media (hover: hover) and (pointer: fine) {
		.dn-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.dn-close:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}

	.dn-close svg {
		width: 14px;
		height: 14px;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.5;
		stroke-linecap: round;
	}

	.dn-say {
		margin: 0 0 10px;
		font-size: var(--ws-text-md);
		line-height: 1.1875rem;
		color: var(--ws-ink-2);
	}

	/* ---- Calm static miniature Repose Desktop window stage (94px tall) ---- */
	.dn-stage {
		height: 94px;
		margin-bottom: 10px;
		pointer-events: none;
		user-select: none;
	}

	.dn-window {
		display: flex;
		flex-direction: column;
		height: 100%;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-step-bg);
		overflow: hidden;
	}

	.dn-winbar {
		display: flex;
		flex: none;
		align-items: center;
		gap: 7px;
		height: 25px;
		padding: 0 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-step-bg-strong);
	}

	.dn-dots {
		display: inline-flex;
		flex: none;
		align-items: center;
		gap: 4px;
	}

	.dn-dots i {
		width: 5px;
		height: 5px;
		border: none;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink-3);
		opacity: 0.65;
	}

	.dn-wintitle {
		display: flex;
		flex: 1 1 auto;
		align-items: center;
		gap: 4px;
		min-width: 0;
		font-size: var(--ws-text-xs);
		line-height: 1;
	}

	.dn-app {
		flex: none;
		font-weight: 500;
		color: var(--ws-ink);
	}

	.dn-sep {
		flex: none;
		color: var(--ws-ink-2);
	}

	.dn-slug {
		min-width: 0;
		overflow: hidden;
		color: var(--ws-ink-2);
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.dn-linux-controls {
		display: inline-flex;
		flex: none;
		align-items: center;
		gap: 7px;
		color: var(--ws-ink-2);
		opacity: 0.85;
	}

	.dn-linux-controls svg {
		width: 10px;
		height: 10px;
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.3;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.dn-rows {
		display: flex;
		flex: 1 1 auto;
		flex-direction: column;
		min-height: 0;
		background: var(--hk-field);
	}

	.dn-row {
		display: flex;
		flex: 1 1 0;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-width: 0;
		padding: 0 10px;
	}

	.dn-row + .dn-row {
		border-top: 1px solid var(--ws-border-soft);
	}

	.dn-row-main {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
	}

	.dn-ico {
		width: 14px;
		height: 14px;
		flex: none;
		fill: none;
		stroke: var(--ws-ink-2);
		stroke-width: 1.35;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.dn-port {
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.dn-feature {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.dn-readout {
		display: inline-flex;
		flex: none;
		align-items: center;
		gap: 5px;
		height: 20px;
		padding: 0;
		border: 0;
		background: transparent;
		font-size: var(--ws-text-xs);
		line-height: 1;
		color: var(--ws-ink-2);
		white-space: nowrap;
	}

	.dn-status-dot {
		width: 4.5px;
		height: 4.5px;
		flex: none;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink);
	}

	.dn-actions {
		display: flex;
	}

	.dn-actions .dn-cta {
		width: 100%;
		justify-content: center;
	}

	@keyframes dn-enter {
		from {
			opacity: 0;
			transform: translateY(-4px);
		}
	}

	@media (max-width: 767.98px) {
		.dn-card {
			margin: 12px 16px 8px;
			padding: 10px 14px;
		}
		.dn-head {
			margin-bottom: 2px;
		}
		.dn-close {
			width: 34px;
			height: 34px;
			margin: -8px -10px -8px 0;
		}
		.dn-say {
			margin-bottom: 7px;
			line-height: 1.15rem;
		}
		.dn-stage {
			height: 72px;
			margin-bottom: 8px;
		}
		.dn-winbar {
			height: 22px;
		}
		.dn-actions .dn-cta {
			height: 32px;
			min-height: 32px;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.dn-card {
			animation: none;
		}
	}
</style>
