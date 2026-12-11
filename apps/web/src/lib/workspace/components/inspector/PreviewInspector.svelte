<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ListeningPort } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	type ViewportPreset = 'fill' | 'desktop' | 'mobile';

	let {
		onClose,
		fullWidth = false,
		onToggleFullWidth,
		showMobileSwitcher = false
	}: {
		onClose?: () => void;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		showMobileSwitcher?: boolean;
	} = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const isMobile = $derived(mobileQuery.current);

	const machine = $derived(workspaceStore.activeMachineSlug);
	const activeMachine = $derived(workspaceStore.activeMachine);
	const isResting = $derived(Boolean(activeMachine?.resting));
	const isStopped = $derived(activeMachine?.state === 'stopped');
	const isRemoteUnavailable = $derived(
		Boolean(
			activeMachine &&
				!activeMachine.is_local &&
				workspaceStore.health?.mode === 'local'
		)
	);
	const ports = $derived(workspaceStore.ports);
	const target = $derived(workspaceStore.previewTarget);

	const selfPort =
		typeof window !== 'undefined' && window.location.port ? Number(window.location.port) : 0;

	const orderedPorts = $derived.by(() => {
		if (!selfPort) return ports;
		const others = ports.filter((p) => p.port !== selfPort);
		const own = ports.filter((p) => p.port === selfPort);
		return [...others, ...own];
	});

	const nonSelfPortCount = $derived(
		selfPort ? ports.filter((p) => p.port !== selfPort).length : ports.length
	);

	let userPickedPort = $state<boolean>(false);
	let viewport = $state<ViewportPreset>('fill');
	const effectiveViewport = $derived<ViewportPreset>(isMobile ? 'fill' : viewport);

	let previewUrl = $state<string | null>(null);
	let mintLoading = $state<boolean>(false);
	let mintError = $state<string | null>(null);
	let reloadNonce = $state<number>(0);
	let iframeKey = $state<number>(0);
	let waking = $state<boolean>(false);
	let capturing = $state<boolean>(false);

	let stageEl: HTMLDivElement | undefined = $state();
	let stageWidth = $state<number>(0);
	let stageHeight = $state<number>(0);

	const activePortNum = $derived.by<number | null>(() => {
		if (target.kind === 'port' && orderedPorts.some((p) => p.port === target.port)) {
			return target.port;
		}
		const preferred =
			orderedPorts.find((p) => p.port !== selfPort && p.http_ok) ??
			orderedPorts.find((p) => p.port !== selfPort) ??
			orderedPorts[0];
		return preferred?.port ?? null;
	});

	const activePortObj = $derived<ListeningPort | undefined>(
		activePortNum !== null ? orderedPorts.find((p) => p.port === activePortNum) : undefined
	);

	const frameSpec = $derived.by(() => {
		if (effectiveViewport === 'fill') {
			return { width: 0, height: 0, scale: 1 };
		}
		const targetW = effectiveViewport === 'desktop' ? 1440 : 390;
		const targetH = effectiveViewport === 'desktop' ? 900 : 844;
		const availW = Math.max(240, stageWidth - 32);
		const availH = Math.max(240, stageHeight - 32);
		const scaleW = Math.min(1, availW / targetW);
		const scaleH = effectiveViewport === 'desktop' ? Math.min(1, availH / targetH) : 1;
		const scale = Math.max(0.2, Math.min(scaleW, scaleH));
		return { width: targetW, height: targetH, scale };
	});

	function portDisplayName(p?: ListeningPort): string {
		if (!p) return '';
		return (p.title || p.framework || p.process || '').trim();
	}

	function formatPortLabel(p: ListeningPort): string {
		const name = portDisplayName(p);
		return name ? `:${p.port} · ${name}` : `:${p.port}`;
	}

	const activePortName = $derived(portDisplayName(activePortObj));

	function onPortChange(e: Event): void {
		userPickedPort = true;
		const num = Number((e.currentTarget as HTMLSelectElement).value);
		if (Number.isFinite(num) && num > 0) {
			workspaceStore.openPortPreview(num);
		}
	}

	function switchToBrowser(): void {
		workspaceStore.openBrowser();
	}

	async function askAgentAboutPreview(): Promise<void> {
		if (capturing) return;
		const portNum = activePortNum;
		const label = activePortObj
			? formatPortLabel(activePortObj)
			: portNum
				? `:${portNum}`
				: 'the running app';

		if (!machine || portNum === null) {
			workspaceStore.injectComposerContext(`Looking at ${label}: `);
			if (isMobile) workspaceStore.mobileTab = 'chat';
			return;
		}

		capturing = true;
		const controller = new AbortController();
		const timer = setTimeout(() => controller.abort(), 15_000);
		try {
			const width =
				effectiveViewport === 'desktop'
					? 1440
					: effectiveViewport === 'mobile'
						? 390
						: Math.max(390, Math.round(stageWidth || 1280));
			const height =
				effectiveViewport === 'desktop'
					? 900
					: effectiveViewport === 'mobile'
						? 844
						: Math.max(480, Math.round(stageHeight || 800));
			const res = await api.capturePreviewScreenshot(
				machine,
				portNum,
				{ viewport: effectiveViewport, width, height },
				controller.signal
			);
			const desc = res.title || activePortName || res.url || '';
			const contextLine = desc ? `Looking at :${portNum} (${desc}): ` : `Looking at :${portNum}: `;
			workspaceStore.attachToComposer(res.attachment, contextLine);
		} catch {
			const fallbackDesc = activePortName ? ` (${activePortName})` : '';
			workspaceStore.injectComposerContext(`Looking at :${portNum}${fallbackDesc}: `);
			if (isMobile) workspaceStore.mobileTab = 'chat';
			toast.error('Could not capture screenshot. Added page context instead.');
		} finally {
			clearTimeout(timer);
			capturing = false;
		}
	}

	// Ensure default port selection never auto-mirrors the workspace's own port.
	$effect(() => {
		if (userPickedPort || !selfPort) return;
		if (target.kind === 'port' && target.port === selfPort) {
			const fallback =
				ports.find((p) => p.port !== selfPort && p.http_ok) ??
				ports.find((p) => p.port !== selfPort);
			if (fallback) {
				workspaceStore.openPortPreview(fallback.port);
			}
		}
	});

	function reloadPreview(): void {
		reloadNonce += 1;
		iframeKey += 1;
	}

	let refreshingPorts = $state<boolean>(false);

	async function refreshPortsNow(): Promise<void> {
		if (refreshingPorts) return;
		refreshingPorts = true;
		try {
			await workspaceStore.refreshPorts();
		} finally {
			refreshingPorts = false;
		}
	}

	// While Preview is open on a live machine with no detected ports yet, poll
	// every 3s so newly started dev servers appear promptly even if SSE missed
	// a 0->1 transition.
	$effect(() => {
		const currentMachine = machine;
		const resting = isResting;
		const stopped = isStopped;
		const remoteUnavail = isRemoteUnavailable;
		const hasPorts = orderedPorts.length > 0;
		if (!currentMachine || resting || stopped || remoteUnavail || hasPorts) return;
		const timer = setInterval(() => {
			void workspaceStore.refreshPorts();
		}, 3000);
		return () => clearInterval(timer);
	});

	async function wakeAndRetry(): Promise<void> {
		if (!machine || waking) return;
		waking = true;
		try {
			await workspaceStore.runLifecycle(
				machine,
				activeMachine?.state === 'stopped' ? 'start' : 'wake'
			);
			await workspaceStore.refreshPorts();
			reloadNonce += 1;
		} finally {
			waking = false;
		}
	}

	$effect(() => {
		const el = stageEl;
		if (!el || typeof ResizeObserver === 'undefined') return;
		const update = () => {
			stageWidth = el.clientWidth;
			stageHeight = el.clientHeight;
		};
		update();
		const ro = new ResizeObserver(update);
		ro.observe(el);
		return () => ro.disconnect();
	});

	$effect(() => {
		const currentMachine = machine;
		const portNum = activePortNum;
		const resting = isResting;
		const stopped = isStopped;
		const remoteUnavail = isRemoteUnavailable;
		const _nonce = reloadNonce;
		void _nonce;

		if (!currentMachine || portNum === null || resting || stopped || remoteUnavail) {
			previewUrl = null;
			mintError = null;
			mintLoading = false;
			return;
		}

		let cancelled = false;
		mintLoading = true;
		mintError = null;

		api
			.mintPreview(currentMachine, portNum)
			.then((res) => {
				if (cancelled) return;
				previewUrl = res.url;
				mintLoading = false;
			})
			.catch((err) => {
				if (cancelled) return;
				previewUrl = null;
				mintError = err instanceof Error ? err.message : 'Preview unavailable';
				mintLoading = false;
			});

		return () => {
			cancelled = true;
		};
	});
</script>

<section class="ws-preview-root" aria-label="App preview">
	{#if isMobile && showMobileSwitcher}
		<nav class="ws-mobile-seg-bar" aria-label="Preview mode">
			<div class="ws-mobile-seg" role="tablist">
				<button
					type="button"
					role="tab"
					class="ws-mobile-seg-btn ws-interactive"
					aria-selected="true"
				>
					<span>App Preview</span>
					{#if nonSelfPortCount > 0}
						<span class="ws-mobile-seg-count ws-tabular">{nonSelfPortCount}</span>
					{/if}
				</button>
				<button
					type="button"
					role="tab"
					class="ws-mobile-seg-btn ws-interactive"
					aria-selected="false"
					onclick={switchToBrowser}
				>
					<span>Browser</span>
				</button>
			</div>
		</nav>
	{/if}

	<header class="ws-omnibox">
		<div class="ws-omnibox-left">
			{#if orderedPorts.length > 1 && activePortNum !== null}
				<div
					class="ws-source-picker ws-interactive"
					title={activePortObj ? formatPortLabel(activePortObj) : `:${activePortNum}`}
				>
					<span class="ws-source-display" aria-hidden="true">
						<span class="ws-source-port ws-mono ws-tabular">
							:{activePortObj?.port ?? activePortNum}
						</span>
						{#if activePortName}
							<span class="ws-source-sep">·</span>
							<span class="ws-source-name">{activePortName}</span>
						{/if}
					</span>
					<span class="ws-source-chevron" aria-hidden="true">
						<Icons name="chevron-down" size={12} />
					</span>
					<select
						class="ws-source-select ws-mono ws-tabular"
						value={String(activePortNum)}
						onchange={onPortChange}
						aria-label="Running app"
					>
						{#each orderedPorts as p (p.port)}
							<option value={String(p.port)}>{formatPortLabel(p)}</option>
						{/each}
					</select>
				</div>
			{:else if activePortObj}
				<span class="ws-source-static" title={formatPortLabel(activePortObj)}>
					<span class="ws-source-port ws-mono ws-tabular">:{activePortObj.port}</span>
					{#if activePortName}
						<span class="ws-source-sep" aria-hidden="true">·</span>
						<span class="ws-source-name">{activePortName}</span>
					{/if}
				</span>
			{:else}
				<span class="ws-source-title">Preview</span>
			{/if}
		</div>

		<div class="ws-omnibox-right">
			{#if !isMobile && activePortObj}
				<div class="ws-vp-seg" role="group" aria-label="Viewport size">
					<button
						type="button"
						class="ws-vp-btn ws-interactive"
						aria-pressed={effectiveViewport === 'fill'}
						title="Fit width"
						aria-label="Fit width"
						onclick={() => (viewport = 'fill')}
					>
						<svg
							viewBox="0 0 16 16"
							width="14"
							height="14"
							fill="none"
							stroke="currentColor"
							stroke-width="1.4"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<path d="M2.5 3.5v9M13.5 3.5v9M5 8h6M6.8 6.2 5 8l1.8 1.8M9.2 6.2 11 8l-1.8 1.8" />
						</svg>
					</button>
					<button
						type="button"
						class="ws-vp-btn ws-interactive"
						aria-pressed={effectiveViewport === 'desktop'}
						title="Desktop 1440px"
						aria-label="Desktop 1440px"
						onclick={() => (viewport = 'desktop')}
					>
						<svg
							viewBox="0 0 16 16"
							width="14"
							height="14"
							fill="none"
							stroke="currentColor"
							stroke-width="1.4"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<rect x="2" y="2.5" width="12" height="8.5" rx="1.2" />
							<path d="M5.5 13.5h5M8 11v2.5" />
						</svg>
					</button>
					<button
						type="button"
						class="ws-vp-btn ws-interactive"
						aria-pressed={effectiveViewport === 'mobile'}
						title="Mobile 390px"
						aria-label="Mobile 390px"
						onclick={() => (viewport = 'mobile')}
					>
						<svg
							viewBox="0 0 16 16"
							width="14"
							height="14"
							fill="none"
							stroke="currentColor"
							stroke-width="1.4"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<rect x="4.5" y="1.75" width="7" height="12.5" rx="1.4" />
							<path d="M7.25 11.75h1.5" />
						</svg>
					</button>
				</div>
			{/if}

			{#if activePortObj && !isResting && !isStopped}
				<button
					type="button"
					class="ws-ask-btn ws-interactive"
					disabled={capturing}
					aria-busy={capturing}
					onclick={() => void askAgentAboutPreview()}
					title="Capture screenshot and ask agent"
				>
					{#if capturing}
						<span class="ws-arc-spinner" aria-hidden="true"></span>
						<span>Capturing…</span>
					{:else}
						<Icons name="camera" size={13} />
						<span>Ask agent</span>
					{/if}
				</button>
			{/if}

			<button
				type="button"
				class="ws-omni-icon ws-interactive"
				title="Reload preview"
				aria-label="Reload preview"
				disabled={!activePortObj || isResting || isStopped}
				onclick={reloadPreview}
			>
				<svg
					viewBox="0 0 16 16"
					width="14"
					height="14"
					fill="none"
					stroke="currentColor"
					stroke-width="1.5"
					stroke-linecap="round"
					stroke-linejoin="round"
				>
					<path d="M13.2 8a5.2 5.2 0 1 1-1.4-3.55" />
					<path d="M13.2 2.8v2.7h-2.7" />
				</svg>
			</button>

			{#if previewUrl}
				<!-- eslint-disable svelte/no-navigation-without-resolve -- isolated preview origin URL, not an app route -->
				<a
					class="ws-omni-icon ws-interactive"
					href={previewUrl}
					target="_blank"
					rel="noopener noreferrer"
					title="Open in new tab"
					aria-label="Open preview in new tab"
				>
					<svg
						viewBox="0 0 16 16"
						width="14"
						height="14"
						fill="none"
						stroke="currentColor"
						stroke-width="1.5"
						stroke-linecap="round"
						stroke-linejoin="round"
					>
						<path d="M9.5 2.5h4v4" />
						<path d="M13.5 2.5 7.5 8.5" />
						<path d="M12.5 9.5v3a1 1 0 0 1-1 1h-8a1 1 0 0 1-1-1v-8a1 1 0 0 1 1-1h3" />
					</svg>
				</a>
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			{/if}

			{#if onToggleFullWidth && !isMobile}
				<button
					type="button"
					class="ws-omni-icon ws-interactive"
					class:is-active={fullWidth}
					aria-pressed={fullWidth}
					onclick={onToggleFullWidth}
					title={fullWidth ? 'Split view (Esc)' : 'Full width'}
					aria-label={fullWidth ? 'Restore split view' : 'Expand to full width'}
				>
					<Icons name={fullWidth ? 'split' : 'maximize'} size={14} />
				</button>
			{/if}

			{#if onClose}
				<button
					type="button"
					class="ws-omni-icon ws-interactive"
					onclick={onClose}
					title="Close panel (Esc)"
					aria-label="Close panel"
				>
					<Icons name="x" size={14} />
				</button>
			{/if}
		</div>
	</header>

	{#if isResting || isStopped}
		<div class="ws-preview-empty">
			<p class="ws-preview-empty-title">
				{activeMachine?.name || machine} is {isStopped ? 'stopped' : activeMachine?.resting?.tier === 'paused' ? 'paused' : 'frozen'}
			</p>
			<p class="ws-preview-empty-sub">
				{isStopped ? 'Start the machine to preview running apps.' : 'Wake the machine to preview running apps.'}
			</p>
			<div class="ws-preview-empty-actions">
				<button
					type="button"
					class="ws-primary-btn ws-interactive"
					disabled={waking}
					onclick={() => void wakeAndRetry()}
				>
					{waking ? (isStopped ? 'Starting...' : 'Waking...') : isStopped ? 'Start machine' : 'Wake machine'}
				</button>
			</div>
		</div>
	{:else if isRemoteUnavailable}
		<div class="ws-preview-empty">
			<p class="ws-preview-empty-title">Preview unavailable</p>
			<p class="ws-preview-empty-sub">
				{activeMachine?.name || machine} is a remote machine without a local preview tunnel.
			</p>
		</div>
	{:else if orderedPorts.length === 0 && !previewUrl && !mintLoading}
		<div class="ws-preview-empty">
			<p class="ws-preview-empty-title">No running apps</p>
			<p class="ws-preview-empty-sub">
				Start a server inside {activeMachine?.name || machine || 'this machine'} to preview it here.
			</p>
			<div class="ws-preview-empty-actions">
				<button
					type="button"
					class="ws-ctl-btn ws-interactive"
					disabled={refreshingPorts}
					onclick={() => void refreshPortsNow()}
				>
					{refreshingPorts ? 'Checking…' : 'Refresh'}
				</button>
				<button
					type="button"
					class="ws-ctl-btn ws-interactive"
					onclick={switchToBrowser}
				>
					Open Browser
				</button>
			</div>
		</div>
	{:else}
		<div
			class="ws-preview-stage ws-scroll"
			class:is-framed={effectiveViewport !== 'fill'}
			bind:this={stageEl}
		>
			{#if mintLoading && !previewUrl}
				<div class="ws-preview-state">
					Loading preview for {activePortObj ? formatPortLabel(activePortObj) : `:${activePortNum}`}...
				</div>
			{:else if mintError}
				<div class="ws-preview-state">
					<p>{mintError}</p>
					<div class="ws-preview-empty-actions">
						<button
							type="button"
							class="ws-ctl-btn ws-interactive"
							onclick={reloadPreview}
						>
							Retry
						</button>
					</div>
				</div>
			{:else if previewUrl}
				{@const isFill = effectiveViewport === 'fill'}
				<div class="ws-frame-outer" class:is-fill={isFill}>
					{#if !isFill}
						<div class="ws-frame-caption ws-mono">
							<span>{effectiveViewport === 'desktop' ? '1440 x 900' : '390 x 844'}</span>
							{#if frameSpec.scale < 0.99}
								<span>· {Math.round(frameSpec.scale * 100)}%</span>
							{/if}
						</div>
					{/if}
					<div
						class="ws-frame-shell"
						class:is-fill={isFill}
						style:width={isFill ? undefined : `${Math.round(frameSpec.width * frameSpec.scale)}px`}
						style:height={isFill ? undefined : `${Math.round(frameSpec.height * frameSpec.scale)}px`}
					>
						{#key `${previewUrl}:${iframeKey}`}
							<iframe
								class="ws-preview-iframe"
								class:ws-preview-iframe--fill={isFill}
								class:ws-preview-iframe--scaled={!isFill}
								src={previewUrl}
								sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-downloads"
								title={activePortObj ? formatPortLabel(activePortObj) : 'App preview'}
								style:width={isFill ? undefined : `${frameSpec.width}px`}
								style:height={isFill ? undefined : `${frameSpec.height}px`}
								style:transform={isFill ? undefined : `scale(${frameSpec.scale})`}
							></iframe>
						{/key}
					</div>
				</div>
			{/if}
		</div>
	{/if}
</section>

<style>
	.ws-preview-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		height: 100%;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	.ws-mobile-seg-bar {
		flex: none;
		padding: 6px 10px;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--hk-hairline);
	}

	.ws-mobile-seg {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 4px;
		padding: 3px;
		border-radius: 10px;
		background: var(--hk-surface-2);
		border: 1px solid var(--hk-hairline);
	}

	.ws-mobile-seg-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		min-height: 44px;
		padding: 0 10px;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-mobile-seg-btn[aria-selected='true'] {
		background: var(--hk-surface);
		color: var(--hk-text);
		box-shadow: 0 1px 2px rgb(0 0 0 / 0.08);
	}

	.ws-mobile-seg-count {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 18px;
		height: 18px;
		padding: 0 5px;
		border-radius: 999px;
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
		font-size: 11px;
		font-weight: 600;
	}

	/* Continuous 48px header rail */
	.ws-omnibox {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		flex: none;
		padding: 0 12px;
		background: var(--ws-canvas-bg);
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ws-omnibox-left,
	.ws-omnibox-right {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.ws-omnibox-left {
		flex: 1 1 auto;
	}

	.ws-omnibox-right {
		flex: none;
	}

	.ws-source-picker {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		flex: 0 1 260px;
		min-width: 112px;
		max-width: 280px;
		height: 30px;
		padding: 0 8px 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background-color: var(--ws-elevated-bg);
		color: var(--ws-ink);
		box-sizing: border-box;
		overflow: hidden;
	}

	.ws-source-picker:hover {
		border-color: var(--ws-border-hover);
		background-color: var(--ws-hover-canvas);
	}

	.ws-source-picker:has(.ws-source-select:focus-visible) {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ws-source-display,
	.ws-source-static {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-width: 0;
		flex: 1 1 auto;
		overflow: hidden;
	}

	.ws-source-port {
		flex: 0 0 auto;
		font-size: 12px;
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.ws-source-sep {
		flex: 0 0 auto;
		font-size: 12px;
		color: var(--ws-ink-muted);
	}

	.ws-source-name {
		flex: 1 1 auto;
		min-width: 0;
		font-size: 12px;
		font-weight: 500;
		color: var(--ws-ink-2);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-source-chevron {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: 0 0 auto;
		color: var(--ws-ink-3);
		pointer-events: none;
	}

	.ws-source-select {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		margin: 0;
		padding: 0;
		border: 0;
		opacity: 0;
		appearance: none;
		background: transparent;
		color: var(--ws-ink);
		font-size: 12px;
		cursor: pointer;
	}

	.ws-source-title {
		min-width: 0;
		font-size: 13px;
		font-weight: 600;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-vp-seg {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		padding: 2px;
		border-radius: 6px;
		background: var(--ws-track-bg);
	}

	.ws-vp-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 26px;
		padding: 0;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.ws-vp-btn:hover {
		color: var(--ws-ink);
	}

	.ws-vp-btn[aria-pressed='true'] {
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.ws-ask-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		height: 28px;
		padding: 0 10px;
		flex: none;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-ask-btn:hover:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-hover-canvas);
	}

	.ws-ask-btn:disabled {
		opacity: 0.7;
		cursor: progress;
	}

	.ws-omni-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		flex: none;
		border: 1px solid transparent;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		text-decoration: none;
		cursor: pointer;
	}

	.ws-omni-icon:hover:not(:disabled) {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ws-omni-icon.is-active {
		background: var(--ws-elevated-bg);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}

	.ws-omni-icon:disabled {
		opacity: 0.4;
		cursor: not-allowed;
	}

	.ws-preview-empty,
	.ws-preview-state {
		flex: 1 1 auto;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 8px;
		padding: 24px;
		text-align: center;
		color: var(--hk-text-3);
		font-size: 13px;
	}

	.ws-preview-empty-title {
		margin: 0;
		font-size: 14px;
		font-weight: 600;
		color: var(--hk-text);
	}

	.ws-preview-empty-sub,
	.ws-preview-state p {
		margin: 0;
		max-width: 300px;
		font-size: 13px;
		color: var(--hk-text-3);
	}

	.ws-preview-empty-actions {
		display: flex;
		align-items: center;
		justify-content: center;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 6px;
	}

	.ws-primary-btn,
	.ws-ctl-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 14px;
		border-radius: 6px;
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-primary-btn {
		border: 1px solid var(--hk-invert-bg);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}

	.ws-primary-btn:hover:not(:disabled) {
		opacity: 0.9;
	}

	.ws-ctl-btn {
		border: 1px solid var(--hk-border);
		background: var(--hk-surface);
		color: var(--hk-text);
	}

	.ws-ctl-btn:hover {
		background: var(--hk-surface-2);
	}

	.ws-preview-stage {
		flex: 1 1 auto;
		min-height: 0;
		position: relative;
		overflow: auto;
		display: flex;
		flex-direction: column;
		background: var(--ws-canvas-bg);
	}

	.ws-preview-stage.is-framed {
		align-items: center;
		justify-content: flex-start;
		padding: 14px 16px 20px;
		background: var(--hk-surface-2);
	}

	.ws-preview-iframe {
		border: 0;
		background: #ffffff;
	}

	.ws-preview-iframe--fill {
		width: 100%;
		height: 100%;
		flex: 1 1 auto;
	}

	.ws-frame-outer {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 6px;
	}
	.ws-frame-outer.is-fill {
		flex: 1 1 auto;
		width: 100%;
		height: 100%;
		min-height: 0;
		align-items: stretch;
		gap: 0;
	}

	.ws-frame-caption {
		font-size: 11px;
		color: var(--hk-text-3);
	}

	.ws-frame-shell {
		position: relative;
		overflow: hidden;
		border: 1px solid var(--hk-border);
		border-radius: 10px;
		background: #ffffff;
		box-shadow: var(--hk-shadow-pop);
	}
	.ws-frame-shell.is-fill {
		display: flex;
		flex: 1 1 auto;
		width: 100%;
		height: 100%;
		min-height: 0;
		border: 0;
		border-radius: 0;
		background: transparent;
		box-shadow: none;
	}

	.ws-preview-iframe--scaled {
		position: absolute;
		top: 0;
		left: 0;
		transform-origin: top left;
	}

	@media (max-width: 767.98px) {
		.ws-omnibox {
			height: 52px;
			min-height: 52px;
			padding: 0 8px;
			gap: 6px;
		}

		.ws-omnibox-right {
			gap: 4px;
		}

		.ws-source-picker {
			box-sizing: border-box;
			flex: 1 1 auto;
			min-width: 112px;
			max-width: none;
			min-height: 44px;
			height: 44px;
			padding: 0 10px;
		}

		.ws-source-static {
			min-height: 44px;
		}

		.ws-source-port,
		.ws-source-name {
			font-size: 13px;
		}

		.ws-source-select {
			font-size: 16px;
		}

		.ws-ask-btn {
			box-sizing: border-box;
			min-width: 44px;
			min-height: 44px;
			height: 44px;
			padding: 0 10px;
			border-color: var(--ws-border-soft);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink);
			font-size: 13px;
		}

		.ws-omni-icon {
			box-sizing: border-box;
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
			border-color: var(--ws-border-soft);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink-2);
		}

		.ws-primary-btn,
		.ws-ctl-btn {
			box-sizing: border-box;
			min-height: 44px;
			height: 44px;
			font-size: 13px;
		}
	}
</style>
