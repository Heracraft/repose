<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { hostedDashboardUrl, workspaceHost } from '$lib/workspace/host';
	import { previewMenu, previewPortMenu } from '$lib/workspace/inspectorContextMenus';
	import {
		NON_HTTP_PREVIEW_PORTS,
		filterPreviewablePorts,
		pickPreferredPreviewPort,
		portLabel,
		portName,
		shouldAutoReloadPreview,
		workspaceSelfPort,
		type PortSnapshot
	} from '$lib/workspace/ports';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import type { ListeningPort } from '$lib/workspace/types';
	import { surfaceCommands } from '$lib/workspace/surfaceCommands.svelte';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import InspectorHead from './InspectorHead.svelte';

	type ViewportPreset = 'fill' | 'desktop' | 'mobile';

	const VIEWPORT_OPTIONS: readonly SegmentedOption<ViewportPreset>[] = [
		{ value: 'fill', label: 'Fit width', title: 'Fit width', icon: 'fit-width', iconOnly: true },
		{ value: 'desktop', label: 'Desktop 1440px', title: 'Desktop 1440px', icon: 'monitor', iconOnly: true },
		{ value: 'mobile', label: 'Mobile 390px', title: 'Mobile 390px', icon: 'smartphone', iconOnly: true }
	];

	let {
		onClose,
		fullWidth = false,
		onToggleFullWidth
	}: {
		onClose?: () => void;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
	} = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const isMobile = $derived(mobileQuery.current);

	const machine = $derived(workspaceStore.activeMachineSlug);
	const activeMachine = $derived(workspaceStore.activeMachine);
	const isResting = $derived(Boolean(activeMachine?.resting));
	const words = $derived(machineWakeWords(activeMachine));
	const isStopped = $derived(activeMachine?.state === 'stopped');
	const isRemoteUnavailable = $derived(
		Boolean(
			activeMachine &&
				!workspaceHost.isRemoteMachineReachable(activeMachine, workspaceStore.health?.mode)
		)
	);
	const ports = $derived(workspaceStore.ports);
	const target = $derived(workspaceStore.previewTarget);

	const selfPort = workspaceSelfPort();

	const orderedPorts = $derived(filterPreviewablePorts(ports, selfPort));
	const preferredPort = $derived(pickPreferredPreviewPort(ports, selfPort));

	let userPickedPort = $state<boolean>(false);
	let forceLoadPort = $state<number | null>(null);
	let portMenuOpen = $state<boolean>(false);
	let customPortDraft = $state<string>('');
	let customPortError = $state<string>('');
	let viewport = $state<ViewportPreset>('fill');
	const effectiveViewport = $derived<ViewportPreset>(isMobile ? 'fill' : viewport);

	let previewUrl = $state<string | null>(null);
	let externalPreviewUrl = $state<string | null>(null);
	let previewExpires = $state<boolean>(false);
	let previewExpiresAt = $state<number>(0);
	let silentRefreshing = false;
	let lastPortSnap: PortSnapshot | null = null;
	let mintLoading = $state<boolean>(false);
	let mintError = $state<string | null>(null);
	let reloadNonce = $state<number>(0);
	let iframeKey = $state<number>(0);
	let waking = $state<boolean>(false);
	let capturing = $state<boolean>(false);
	let stoppingPort = $state<number | null>(null);
	const canStopPorts = $derived(Boolean(workspaceStore.health?.features?.includes('stop_port')));

	const SILENT_REFRESH_LEAD_MS = 5 * 60_000;
	const DESKTOP_DOCS_URL = hostedDashboardUrl('/docs/desktop');

	function buildPreviewRefreshUrl(rawUrl: string): string | null {
		try {
			const u = new URL(rawUrl);
			const match = /^\/p\/([^/]+)\//.exec(u.pathname);
			if (!match) return null;
			return `${u.origin}/p/${match[1]}/_repose_preview_refresh`;
		} catch {
			return null;
		}
	}

	async function refreshPreviewTokenSilently(): Promise<void> {
		if (silentRefreshing) return;
		const currentMachine = machine;
		const portNum = activePortNum;
		const portPath = activePortPath;
		if (!currentMachine || portNum === null || !previewUrl || !previewExpires) return;
		silentRefreshing = true;
		try {
			const res = await workspaceHost.resolvePreview(currentMachine, portNum, portPath);
			if (machine !== currentMachine || activePortNum !== portNum || activePortPath !== portPath) {
				return;
			}
			externalPreviewUrl = res.url;
			previewExpires = res.expires;
			const parsedExp = res.expires && res.expiresAt ? Date.parse(res.expiresAt) : NaN;
			previewExpiresAt = Number.isFinite(parsedExp) ? parsedExp : 0;
			const refreshUrl = buildPreviewRefreshUrl(res.url);
			if (refreshUrl && typeof fetch === 'function') {
				try {
					await fetch(refreshUrl, { method: 'GET', credentials: 'include', mode: 'cors' });
				} catch {
					await fetch(refreshUrl, { method: 'GET', credentials: 'include', mode: 'no-cors' }).catch(
						() => {}
					);
				}
			}
		} catch {
			// Leave the current preview mounted; visibilitychange or manual reload will recover.
		} finally {
			silentRefreshing = false;
		}
	}

	let stageEl: HTMLDivElement | undefined = $state();
	let stageWidth = $state<number>(0);
	let stageHeight = $state<number>(0);
	// The head sizes itself by the pane's width: under 640px the viewport sizes and
	// "Open in new tab" fold into one menu and the port shows its number only.
	let rootEl: HTMLElement | undefined = $state();
	let rootWidth = $state<number>(0);
	const compactToolbar = $derived(!isMobile && rootWidth > 0 && rootWidth < 640);
	let moreOpen = $state<boolean>(false);
	let moreAnchorEl: HTMLDivElement | undefined = $state();

	const isExplicitPortSelection = $derived(
		userPickedPort || workspaceStore.previewPortUserPicked
	);

	const activePortNum = $derived.by<number | null>(() => {
		if (target.kind === 'port') {
			if (orderedPorts.some((p) => p.port === target.port)) {
				return target.port;
			}
			if (isExplicitPortSelection && target.port > 0) {
				return target.port;
			}
		}
		return preferredPort?.port ?? null;
	});

	const activePortPath = $derived<string | undefined>(
		target.kind === 'port' && target.port === activePortNum ? target.path : undefined
	);

	const activePortObj = $derived<ListeningPort | undefined>(
		activePortNum !== null ? ports.find((p) => p.port === activePortNum) : undefined
	);

	function submitCustomPort(): void {
		const raw = customPortDraft.trim().replace(/^:/, '');
		const num = Number(raw);
		if (!/^\d+$/.test(raw) || !Number.isInteger(num) || num < 1 || num > 65535) {
			customPortError = 'Enter a port between 1 and 65535';
			return;
		}
		customPortError = '';
		customPortDraft = '';
		portMenuOpen = false;
		userPickedPort = true;
		forceLoadPort = num;
		workspaceStore.openPortPreview(num, { userPicked: true });
	}

	// A machine can hold tens of listeners. The list opens on the apps a person
	// can see, which are the ones that answer HTTP. The rest sit behind one row,
	// and typing searches all of them.
	let showQuietPorts = $state<boolean>(false);
	const portQuery = $derived(customPortDraft.trim().replace(/^:/, '').toLowerCase());
	const quietPorts = $derived(
		orderedPorts.filter((p) => !p.http_ok && p.port !== activePortNum)
	);
	const listedPorts = $derived.by(() => {
		if (portQuery) {
			return orderedPorts.filter(
				(p) =>
					String(p.port).includes(portQuery) ||
					portName(p).toLowerCase().includes(portQuery) ||
					(p.thread_title?.toLowerCase().includes(portQuery) ?? false)
			);
		}
		return showQuietPorts ? orderedPorts : orderedPorts.filter((p) => !quietPorts.includes(p));
	});
	// A typed number that no listed app holds becomes its own "Open :3000" row.
	const typedPort = $derived.by<number | null>(() => {
		if (!/^\d+$/.test(portQuery)) return null;
		const num = Number(portQuery);
		if (!Number.isInteger(num) || num < 1 || num > 65535) return null;
		return orderedPorts.some((p) => p.port === num) ? null : num;
	});

	function submitPortQuery(): void {
		if (typedPort !== null || !portQuery) {
			submitCustomPort();
			return;
		}
		const first = listedPorts[0];
		if (first) {
			customPortDraft = '';
			selectDetectedPort(first.port);
		} else {
			customPortError = 'No app matches';
		}
	}

	$effect(() => {
		if (portMenuOpen) return;
		showQuietPorts = false;
	});

	function selectDetectedPort(port: number): void {
		portMenuOpen = false;
		customPortError = '';
		userPickedPort = true;
		forceLoadPort = null;
		workspaceStore.openPortPreview(port, { userPicked: true });
	}

	async function handleStopPort(port: number): Promise<void> {
		if (!machine || stoppingPort !== null) return;
		stoppingPort = port;
		try {
			await api.stopPort(machine, port);
			toast(`Stopped :${port}`);
			await workspaceStore.refreshPorts({ fresh: true });
		} catch (err) {
			const msg = err instanceof Error ? err.message : `Could not stop :${port}`;
			toast.error(msg);
		} finally {
			stoppingPort = null;
		}
	}

	function autofocusInput(node: HTMLElement): void {
		requestAnimationFrame(() => node.focus());
	}

	let portAnchorEl: HTMLDivElement | undefined = $state();

	function handleWindowPointerDown(e: PointerEvent): void {
		if (!(e.target instanceof Node)) return;
		// A press on the context menu of a port row is a press on the picker.
		if (e.target instanceof Element && e.target.closest('[data-ws-ctx]')) return;
		if (portMenuOpen && portAnchorEl && !portAnchorEl.contains(e.target)) {
			portMenuOpen = false;
		}
		if (moreOpen && moreAnchorEl && !moreAnchorEl.contains(e.target)) {
			moreOpen = false;
		}
	}

	$effect(() => {
		void machine;
		portMenuOpen = false;
		customPortError = '';
		userPickedPort = false;
		forceLoadPort = null;
		externalPreviewUrl = null;
		previewExpires = false;
		previewExpiresAt = 0;
		lastPortSnap = null;
	});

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

	const activePortName = $derived(portName(activePortObj));

	function askAgentToStartApp(): void {
		workspaceStore.injectComposerContext('Start the dev server for this project.');
		if (isMobile) workspaceStore.mobileTab = 'chat';
	}
	const isNonHttpPort = $derived(
		Boolean(
			activePortObj &&
				activePortObj.http_ok === false &&
				forceLoadPort !== activePortObj.port
		)
	);
	const hasLivePreview = $derived(
		Boolean(
			previewUrl &&
				!isNonHttpPort &&
				!mintError &&
				!isResting &&
				!isStopped &&
				!isRemoteUnavailable
		)
	);

	function switchToBrowser(): void {
		workspaceStore.openBrowser();
	}

	async function askAgentAboutPreview(): Promise<void> {
		if (capturing) return;
		const portNum = activePortNum;
		const label = activePortObj
			? portLabel(activePortObj)
			: portNum
				? `:${portNum}`
				: 'the running app';

		if (!machine || portNum === null || isNonHttpPort) {
			const ctx =
				isNonHttpPort && portNum !== null
					? `Port :${portNum} on ${activeMachine?.name || machine} is not answering HTTP requests: `
					: `Looking at ${label}: `;
			workspaceStore.injectComposerContext(ctx);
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

	// Ensure default port selection never auto-mirrors the workspace's own port or a DB port.
	$effect(() => {
		if (isExplicitPortSelection) return;
		if (
			target.kind === 'port' &&
			((selfPort && target.port === selfPort) || NON_HTTP_PREVIEW_PORTS.has(target.port))
		) {
			if (preferredPort) {
				workspaceStore.openPortPreview(preferredPort.port);
			}
		}
	});

	function reloadPreview(): void {
		reloadNonce += 1;
		iframeKey += 1;
	}

	function handleOpenExternalPreview(e: MouseEvent): void {
		const targetUrl = externalPreviewUrl ?? previewUrl;
		if (!targetUrl) return;
		if (
			workspaceHost.capabilities.externalLinks ||
			(e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey)
		) {
			e.preventDefault();
			void workspaceHost.openExternal(targetUrl);
		}
	}

	let refreshingPorts = $state<boolean>(false);

	/** The pane head and the margins around the frame. The framed app answers inside the frame. */
	function paneMenu(): ContextMenuInput[] {
		portMenuOpen = false;
		moreOpen = false;
		const port = activePortNum;
		const targetUrl = externalPreviewUrl ?? previewUrl;
		return previewMenu(
			{
				live: hasLivePreview,
				canOpenExternal: Boolean(targetUrl),
				capturing,
				reloadDisabled: isResting || isStopped || refreshingPorts,
				viewport: effectiveViewport,
				canStop: Boolean(canStopPorts && port !== null && activePortObj?.can_stop),
				stopping: stoppingPort !== null
			},
			{
				reload: () => retryPreview(),
				openExternal: () => {
					if (targetUrl) return workspaceHost.openExternal(targetUrl);
				},
				askWithScreenshot: () => askAgentAboutPreview(),
				setViewport: (v) => (viewport = v),
				openBrowser: switchToBrowser,
				stop: () => {
					if (port !== null) return handleStopPort(port);
				}
			}
		);
	}

	function portRowMenu(p: ListeningPort): ContextMenuInput[] | null {
		const port = p.port;
		return previewPortMenu(
			port,
			{ canStop: Boolean(canStopPorts && p.can_stop), stopping: stoppingPort !== null },
			{ open: () => selectDetectedPort(port), stop: () => handleStopPort(port) }
		);
	}

	async function refreshPortsNow(): Promise<void> {
		if (refreshingPorts) return;
		refreshingPorts = true;
		try {
			await workspaceStore.refreshPorts({ fresh: true });
		} finally {
			refreshingPorts = false;
		}
	}

	// Poll fresh port state while Preview is waiting on a server to bind, finish
	// cold-starting HTTP, or recover from a degraded SSE connection.
	$effect(() => {
		const currentMachine = machine;
		const resting = isResting;
		const stopped = isStopped;
		const remoteUnavail = isRemoteUnavailable;
		const sseDisconnected = workspaceStore.sseStatus !== 'connected';
		const needsPoll =
			orderedPorts.length === 0 ||
			sseDisconnected ||
			activePortObj?.http_ok === false ||
			(isExplicitPortSelection && activePortNum !== null && !activePortObj);
		if (!currentMachine || resting || stopped || remoteUnavail || !needsPoll) return;
		const timer = setInterval(() => {
			void workspaceStore.refreshPorts({ fresh: true });
		}, 2500);
		return () => clearInterval(timer);
	});

	// Auto-reload the iframe when the previewed port finishes booting or restarts
	// under a new PID so the user never stays stuck on a stale 502 error page.
	$effect(() => {
		const cur = activePortObj;
		const shouldReload = shouldAutoReloadPreview(lastPortSnap, cur);
		lastPortSnap = cur ? { port: cur.port, pid: cur.pid, httpOk: cur.http_ok } : null;
		if (shouldReload) {
			if (previewExpires && previewExpiresAt > 0 && Date.now() >= previewExpiresAt - 30_000) {
				reloadNonce += 1;
			}
			iframeKey += 1;
		}
	});

	// Rotate the preview cookie silently before expiry so active sessions and
	// pop-out links stay live without remounting the iframe or losing SPA state.
	$effect(() => {
		if (
			!machine ||
			activePortNum === null ||
			!previewUrl ||
			!previewExpires ||
			previewExpiresAt <= 0 ||
			isResting ||
			isStopped ||
			isRemoteUnavailable ||
			isNonHttpPort
		) {
			return;
		}
		const remainingMs = previewExpiresAt - Date.now();
		if (remainingMs <= 0) return;
		const delayMs =
			remainingMs > SILENT_REFRESH_LEAD_MS
				? remainingMs - SILENT_REFRESH_LEAD_MS
				: Math.max(5_000, Math.floor(remainingMs * 0.8));
		const timer = setTimeout(() => {
			void refreshPreviewTokenSilently();
		}, delayMs);
		return () => clearTimeout(timer);
	});

	// Refresh approaching-expiry preview cookies silently on tab return; only
	// remount the iframe if the token already expired while the tab was hidden.
	$effect(() => {
		if (typeof document === 'undefined') return;
		const onVis = () => {
			if (
				document.visibilityState !== 'visible' ||
				!previewUrl ||
				!previewExpires ||
				previewExpiresAt <= 0
			) {
				return;
			}
			const now = Date.now();
			if (now >= previewExpiresAt) {
				reloadNonce += 1;
			} else if (now >= previewExpiresAt - SILENT_REFRESH_LEAD_MS) {
				void refreshPreviewTokenSilently();
			}
		};
		document.addEventListener('visibilitychange', onVis);
		return () => document.removeEventListener('visibilitychange', onVis);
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
		const el = rootEl;
		if (!el || typeof ResizeObserver === 'undefined') return;
		const update = () => {
			rootWidth = el.clientWidth;
		};
		update();
		const ro = new ResizeObserver(update);
		ro.observe(el);
		return () => ro.disconnect();
	});

	async function retryPreview(): Promise<void> {
		await refreshPortsNow();
		reloadPreview();
	}

	// On a phone this pane has no bar of its own: the shell's header menu holds Reload.
	let seenReloadNonce = surfaceCommands.reloadNonce;
	$effect(() => {
		const nonce = surfaceCommands.reloadNonce;
		if (nonce === seenReloadNonce) return;
		seenReloadNonce = nonce;
		if (isResting || isStopped) return;
		void retryPreview();
	});

	$effect(() => {
		const currentMachine = machine;
		const portNum = activePortNum;
		const portPath = activePortPath;
		const resting = isResting;
		const stopped = isStopped;
		const remoteUnavail = isRemoteUnavailable;
		const nonHttp = isNonHttpPort;
		const _nonce = reloadNonce;
		void _nonce;

		if (!currentMachine || portNum === null || resting || stopped || remoteUnavail || nonHttp) {
			previewUrl = null;
			externalPreviewUrl = null;
			previewExpires = false;
			previewExpiresAt = 0;
			mintError = null;
			mintLoading = false;
			return;
		}

		let cancelled = false;
		mintLoading = true;
		mintError = null;

		workspaceHost
			.resolvePreview(currentMachine, portNum, portPath)
			.then((res) => {
				if (cancelled) return;
				previewUrl = res.url;
				externalPreviewUrl = res.url;
				previewExpires = res.expires;
				const parsedExp = res.expires && res.expiresAt ? Date.parse(res.expiresAt) : NaN;
				previewExpiresAt = Number.isFinite(parsedExp) ? parsedExp : 0;
				mintLoading = false;
			})
			.catch((err) => {
				if (cancelled) return;
				previewUrl = null;
				externalPreviewUrl = null;
				previewExpires = false;
				previewExpiresAt = 0;
				mintError = err instanceof Error ? err.message : 'Preview unavailable';
				mintLoading = false;
			});

		return () => {
			cancelled = true;
		};
	});
</script>

<svelte:window onpointerdown={handleWindowPointerDown} />

{#snippet portPicker(compact: boolean)}
	{#if !isResting && !isStopped && !isRemoteUnavailable}
		<div class="ws-port-anchor" class:is-compact={compact} bind:this={portAnchorEl}>
			<button
				type="button"
				class="ws-port-trigger ws-interactive"
				class:is-open={portMenuOpen}
				class:is-compact={compact}
				aria-expanded={portMenuOpen}
				aria-haspopup="dialog"
				aria-label={activePortNum !== null ? `Preview port ${activePortNum}, switch or open port` : 'Open port'}
				title={activePortObj
					? `${portLabel(activePortObj)}${activePortPath ?? ''}`
					: activePortNum !== null
						? `:${activePortNum}${activePortPath ?? ''}`
						: 'Open port'}
				onclick={() => {
					portMenuOpen = !portMenuOpen;
					customPortError = '';
					if (portMenuOpen) {
						void workspaceStore.refreshPorts({ fresh: true });
					}
				}}
			>
				{#if activePortNum !== null}
					<span class="ws-source-display">
						<span class="ws-source-port ws-mono ws-tabular">
							:{activePortObj?.port ?? activePortNum}
						</span>
						{#if activePortPath && !compact}
							<span class="ws-source-name ws-mono">{activePortPath}</span>
						{:else if activePortName && !compact}
							<span class="ws-source-sep" aria-hidden="true">·</span>
							<span class="ws-source-name">{activePortName}</span>
						{/if}
					</span>
				{:else}
					<span class="ws-port-hint">Port</span>
				{/if}
				<span class="ws-source-chevron" aria-hidden="true">
					<Icons name="chevron-down" size={12} />
				</span>
			</button>

			{#if portMenuOpen}
				<div
					class="ws-port-pop"
					role="dialog"
					tabindex="-1"
					aria-label="Choose or open preview port"
					use:contextMenuTarget={() => 'native'}
					onkeydown={(e) => {
						if (e.key === 'Escape') {
							e.stopPropagation();
							portMenuOpen = false;
						}
					}}
				>
					<form
						class="ws-port-form"
						onsubmit={(e) => {
							e.preventDefault();
							submitPortQuery();
						}}
					>
						<input
							id="ws-preview-custom-port"
							type="text"
							class="ws-port-input"
							placeholder="Find an app or type a port"
							aria-label="Find an app or type a port"
							autocomplete="off"
							use:autofocusInput
							bind:value={customPortDraft}
							oninput={() => (customPortError = '')}
						/>
						{#if customPortError}
							<p class="ws-port-err">{customPortError}</p>
						{/if}
					</form>

					{#if listedPorts.length > 0 || typedPort !== null || quietPorts.length > 0}
						<div class="ws-port-list ws-scroll" role="listbox" aria-label="Running apps">
							{#if typedPort !== null}
								<button
									type="button"
									role="option"
									aria-selected="false"
									class="ws-port-opt ws-interactive"
									onclick={submitCustomPort}
								>
									<span class="ws-port-opt-left">
										<span class="ws-port-opt-name">Open</span>
										<span class="ws-mono ws-tabular">:{typedPort}</span>
									</span>
								</button>
							{/if}
							{#each listedPorts as p (p.port)}
								{@const name = portName(p)}
								{@const selected = p.port === activePortNum}
								<div
									class="ws-port-row"
									class:is-selected={selected}
									class:is-quiet={!p.http_ok}
									use:contextMenuTarget={{ label: 'Port actions', build: () => portRowMenu(p) }}
								>
									<button
										type="button"
										role="option"
										aria-selected={selected}
										class="ws-port-opt ws-interactive"
										class:is-selected={selected}
										class:is-quiet={!p.http_ok}
										onclick={() => selectDetectedPort(p.port)}
									>
										<span class="ws-port-opt-main">
											<span class="ws-port-opt-left">
												<span class="ws-mono ws-tabular">:{p.port}</span>
												{#if name}
													<span class="ws-port-opt-name">{name}</span>
												{/if}
											</span>
											{#if p.thread_title}
												<span class="ws-port-opt-thread">{p.thread_title}</span>
											{/if}
										</span>
										{#if selected}
											<span class="ws-port-check" aria-hidden="true">
												<Icons name="check" size={13} />
											</span>
										{/if}
									</button>
									{#if canStopPorts && p.can_stop}
										<button
											type="button"
											class="ws-port-stop ws-interactive"
											disabled={stoppingPort === p.port}
											aria-label={`Stop server on :${p.port}`}
											title="Stop server"
											onclick={() => void handleStopPort(p.port)}
										>
											<Icons name="stop" size={11} />
										</button>
									{/if}
								</div>
							{/each}
							{#if !portQuery && quietPorts.length > 0}
								<button
									type="button"
									class="ws-port-more ws-interactive"
									aria-expanded={showQuietPorts}
									onclick={() => (showQuietPorts = !showQuietPorts)}
								>
									{showQuietPorts
										? 'Hide ports that do not answer'
										: `${quietPorts.length} more do not answer`}
								</button>
							{/if}
						</div>
					{/if}
					<div class="ws-port-foot">
						<button
							type="button"
							class="ws-port-foot-link ws-interactive"
							onclick={() => {
								portMenuOpen = false;
								switchToBrowser();
							}}
						>
							Open in Browser
						</button>
						{#if workspaceHost.kind === 'web'}
							<!-- eslint-disable svelte/no-navigation-without-resolve -- external docs URL -->
							<a
								class="ws-port-foot-link ws-interactive"
								href={DESKTOP_DOCS_URL}
								target="_blank"
								rel="noopener noreferrer"
								onclick={() => (portMenuOpen = false)}
							>
								Desktop app
							</a>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						{/if}
					</div>
				</div>
			{/if}
		</div>
	{/if}
{/snippet}

{#snippet reloadGlyph()}
	<svg
		viewBox="0 0 16 16"
		width="14"
		height="14"
		fill="none"
		stroke="currentColor"
		stroke-width="1.5"
		stroke-linecap="round"
		stroke-linejoin="round"
		aria-hidden="true"
	>
		<path d="M13.2 8a5.2 5.2 0 1 1-1.4-3.55" />
		<path d="M13.2 2.8v2.7h-2.7" />
	</svg>
{/snippet}

<section class="ws-preview-root" aria-label="App preview" bind:this={rootEl}>
	{#if !isMobile}
		<div class="ws-preview-head" use:contextMenuTarget={{ label: 'Preview', build: paneMenu }}>
			<InspectorHead {fullWidth} {onToggleFullWidth} {onClose}>
				{#snippet left()}
					{@render portPicker(compactToolbar)}
				{/snippet}
				{#snippet actions()}
					{#if hasLivePreview && !compactToolbar}
						<SegmentedControl
							size="sm"
							role="group"
							ariaLabel="Viewport size"
							value={effectiveViewport}
							options={VIEWPORT_OPTIONS}
							onchange={(v) => (viewport = v)}
						/>
					{/if}

					{#if hasLivePreview}
						<button
							type="button"
							class="ws-head-btn ws-interactive"
							disabled={capturing}
							aria-busy={capturing}
							aria-label={capturing ? 'Capturing screenshot' : 'Capture screenshot and ask agent'}
							onclick={() => void askAgentAboutPreview()}
							title="Capture screenshot and ask agent"
						>
							{#if capturing}
								<WorkMark size={14} />
							{:else}
								<Icons name="camera" size={14} />
							{/if}
						</button>
					{/if}

					<button
						type="button"
						class="ws-head-btn ws-interactive"
						title={activePortNum !== null ? 'Reload preview' : 'Refresh ports'}
						aria-label={activePortNum !== null ? 'Reload preview' : 'Refresh ports'}
						disabled={isResting || isStopped || refreshingPorts}
						onclick={() => void retryPreview()}
					>
						{@render reloadGlyph()}
					</button>

					{#if hasLivePreview && previewUrl && !compactToolbar}
						<!-- eslint-disable svelte/no-navigation-without-resolve -- isolated preview origin URL, not an app route -->
						<a
							class="ws-head-btn ws-interactive"
							href={externalPreviewUrl ?? previewUrl}
							target="_blank"
							rel="noopener noreferrer"
							title="Open in new tab"
							aria-label="Open preview in new tab"
							onclick={handleOpenExternalPreview}
						>
							<Icons name="external" size={14} />
						</a>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					{/if}

					{#if hasLivePreview && compactToolbar}
						<div class="ws-more-anchor" bind:this={moreAnchorEl}>
							<button
								type="button"
								class="ws-head-btn ws-interactive"
								class:is-on={moreOpen}
								aria-haspopup="menu"
								aria-expanded={moreOpen}
								aria-label="More preview actions"
								title="More"
								onclick={() => (moreOpen = !moreOpen)}
							>
								<Icons name="more" size={14} />
							</button>
							{#if moreOpen}
								<div
									class="ws-more-pop"
									role="menu"
									tabindex="-1"
									aria-label="Preview actions"
									onkeydown={(e) => {
										if (e.key === 'Escape') {
											e.stopPropagation();
											moreOpen = false;
										}
									}}
								>
									{#each VIEWPORT_OPTIONS as opt (opt.value)}
										<button
											type="button"
											role="menuitemradio"
											aria-checked={effectiveViewport === opt.value}
											class="ws-more-item ws-interactive"
											onclick={() => {
												viewport = opt.value;
												moreOpen = false;
											}}
										>
											{#if opt.icon}<Icons name={opt.icon} size={13} />{/if}
											<span>{opt.label}</span>
											{#if effectiveViewport === opt.value}
												<span class="ws-more-check" aria-hidden="true">
													<Icons name="check" size={12} />
												</span>
											{/if}
										</button>
									{/each}
									{#if previewUrl}
										<div class="ws-more-div" role="separator"></div>
										<!-- eslint-disable svelte/no-navigation-without-resolve -- isolated preview origin URL, not an app route -->
										<a
											role="menuitem"
											class="ws-more-item ws-interactive"
											href={externalPreviewUrl ?? previewUrl}
											target="_blank"
											rel="noopener noreferrer"
											onclick={(e) => {
												moreOpen = false;
												handleOpenExternalPreview(e);
											}}
										>
											<Icons name="external" size={13} />
											<span>Open in new tab</span>
										</a>
										<!-- eslint-enable svelte/no-navigation-without-resolve -->
									{/if}
								</div>
							{/if}
						</div>
					{/if}
				{/snippet}
			</InspectorHead>
		</div>
	{/if}

	{#if isResting || isStopped}
		<div class="ws-preview-empty">
			<p class="ws-preview-empty-title">
				{activeMachine?.name || machine} is {isStopped ? 'stopped' : activeMachine?.resting?.tier === 'paused' ? 'paused' : 'frozen'}
			</p>
			<p class="ws-preview-empty-sub">
				{isStopped ? 'Start to preview running apps.' : `${words.verb} to preview running apps.`}
			</p>
			<div class="ws-preview-empty-actions">
				<button
					type="button"
					class="ws-primary-btn ws-interactive"
					disabled={waking}
					onclick={() => void wakeAndRetry()}
				>
					{waking ? (isStopped ? 'Starting…' : `${words.doing}…`) : isStopped ? 'Start' : words.verb}
				</button>
			</div>
		</div>
	{:else if isRemoteUnavailable}
		<div class="ws-preview-empty">
			<p class="ws-preview-empty-title">Preview unavailable</p>
			<p class="ws-preview-empty-sub">
				Remote machine without a local preview tunnel.
			</p>
		</div>
	{:else if activePortNum === null && !previewUrl && !mintLoading}
		<div class="ws-preview-empty">
			<div class="ws-preview-empty-icon" aria-hidden="true">
				<Icons name="globe" size={16} />
			</div>
			<p class="ws-preview-empty-title">No running apps</p>
			<div class="ws-preview-empty-actions">
				<button type="button" class="ws-primary-btn ws-interactive" onclick={askAgentToStartApp}>
					Ask agent to start it
				</button>
			</div>
			<form
				class="ws-empty-port-form"
				onsubmit={(e) => {
					e.preventDefault();
					submitCustomPort();
				}}
			>
				<input
					type="text"
					inputmode="numeric"
					class="ws-port-input ws-empty-port-input ws-mono ws-tabular"
					placeholder="3000"
					aria-label="Port number"
					bind:value={customPortDraft}
					oninput={() => (customPortError = '')}
				/>
				<button
					type="submit"
					class="ws-tonal-btn ws-interactive"
					disabled={!customPortDraft.trim()}
				>
					Open port
				</button>
			</form>
			{#if customPortError}
				<p class="ws-port-err">{customPortError}</p>
			{/if}
		</div>
	{:else}
		<div
			class="ws-preview-stage ws-scroll"
			class:is-framed={effectiveViewport !== 'fill'}
			bind:this={stageEl}
		>
			{#if isNonHttpPort && activePortObj}
				<div class="ws-preview-empty" role="status">
					<p class="ws-preview-empty-title">
						<span class="ws-text-shimmer">
							Waiting for <span class="ws-mono ws-tabular">:{activePortObj.port}</span> to answer
						</span>
					</p>
					<div class="ws-preview-empty-actions">
						<button
							type="button"
							class="ws-tonal-btn ws-interactive"
							onclick={() => {
								forceLoadPort = activePortObj.port;
								reloadPreview();
							}}
						>
							Open anyway
						</button>
						<button
							type="button"
							class="ws-empty-link ws-interactive"
							disabled={capturing}
							onclick={() => void askAgentAboutPreview()}
						>
							Ask agent
						</button>
					</div>
				</div>
			{:else if mintLoading && !previewUrl}
				<div class="ws-preview-state">
					<p class="ws-tabular">
						<span class="ws-text-shimmer">
							Loading {activePortObj ? portLabel(activePortObj) : `:${activePortNum}`}…
						</span>
					</p>
				</div>
			{:else if mintError}
				<div class="ws-preview-empty">
					<div class="ws-preview-empty-icon" aria-hidden="true">
						<Icons name="alert" size={16} />
					</div>
					<p class="ws-preview-empty-title">Preview unavailable</p>
					<p class="ws-preview-empty-sub">{mintError}</p>
					<div class="ws-preview-empty-actions">
						<button
							type="button"
							class="ws-primary-btn ws-interactive"
							onclick={() => void retryPreview()}
						>
							Retry
						</button>
						<button
							type="button"
							class="ws-empty-link ws-interactive"
							onclick={switchToBrowser}
						>
							Open Browser
						</button>
						<button
							type="button"
							class="ws-empty-link ws-interactive"
							onclick={() => void askAgentAboutPreview()}
						>
							Ask agent
						</button>
					</div>
				</div>
			{:else if previewUrl}
				{@const isFill = effectiveViewport === 'fill'}
				<div
					class="ws-frame-outer"
					class:is-fill={isFill}
					use:contextMenuTarget={isMobile ? null : { label: 'Preview', build: paneMenu }}
				>
					{#if !isFill}
						<div class="ws-frame-caption ws-mono ws-tabular">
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
								sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals allow-downloads"
								allow="clipboard-read; clipboard-write; fullscreen"
								title={activePortObj ? portLabel(activePortObj) : 'App preview'}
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
	/* Names the head for its context menu and takes no box of its own. */
	.ws-preview-head {
		display: contents;
	}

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

	/* The port list hangs from the head's left edge, so it never runs past a narrow pane. */
	.ws-port-anchor {
		display: inline-flex;
		align-items: center;
		min-width: 0;
		max-width: 100%;
	}

	.ws-port-trigger {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		max-width: 280px;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 8px 0 10px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		box-sizing: border-box;
		cursor: pointer;
		min-width: 0;
	}

	.ws-port-trigger.is-open {
		border-color: var(--ws-border-soft);
		background: var(--ws-hover-canvas);
	}

	.ws-port-trigger:focus-visible {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ws-port-hint {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink-2);
		white-space: nowrap;
	}

	.ws-port-pop {
		position: absolute;
		top: calc(100% - 4px);
		left: 12px;
		width: min(340px, calc(100% - 24px));
		padding: 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 30;
		display: flex;
		flex-direction: column;
		gap: 8px;
		transform-origin: top left;
	}

	.ws-port-list {
		display: flex;
		flex-direction: column;
		gap: 2px;
		max-height: min(46vh, 348px);
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.ws-port-opt,
	.ws-port-more {
		flex: none;
	}

	.ws-port-opt.is-quiet .ws-port-opt-name,
	.ws-port-opt.is-quiet .ws-mono {
		color: var(--ws-ink-3);
	}

	.ws-port-more {
		display: flex;
		align-items: center;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		text-align: left;
		cursor: pointer;
	}

	.ws-port-row {
		display: flex;
		align-items: center;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
		flex: none;
	}

	.ws-port-row.is-selected {
		background: var(--ws-selected-row-bg);
	}

	.ws-port-opt {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 32px;
		padding: 4px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}

	.ws-port-opt-main {
		display: flex;
		flex-direction: column;
		gap: 1px;
		min-width: 0;
		overflow: hidden;
	}

	.ws-port-opt-left {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		overflow: hidden;
	}

	.ws-port-opt-name {
		color: var(--ws-ink-2);
		font-weight: 400;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-port-opt-thread {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-port-stop {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 26px;
		height: 26px;
		margin-right: 4px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.ws-port-stop:disabled {
		opacity: 0.4;
		cursor: progress;
	}

	.ws-port-check {
		display: inline-flex;
		align-items: center;
		color: var(--ws-accent);
		flex: none;
	}

	.ws-port-form {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 2px;
	}

	.ws-port-input {
		flex: 1 1 auto;
		min-width: 0;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 9px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		outline: none;
		box-sizing: border-box;
	}

	.ws-port-input:focus {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ws-port-err {
		margin: 0;
		font-size: var(--ws-text-xs);
		color: var(--hk-err);
	}

	.ws-port-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding-top: 6px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.ws-port-foot-link {
		display: inline-flex;
		align-items: center;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		text-decoration: none;
		cursor: pointer;
	}

	.ws-port-foot-link:hover {
		color: var(--ws-ink);
	}

	.ws-empty-port-form {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		margin-top: 6px;
		width: min(248px, 100%);
	}
	.ws-empty-port-form .ws-tonal-btn {
		flex: none;
		white-space: nowrap;
	}

	.ws-more-anchor {
		position: relative;
		display: inline-flex;
		flex: none;
	}
	.ws-more-pop {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		z-index: 30;
		min-width: 188px;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
	}
	.ws-more-item {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		height: 32px;
		box-sizing: border-box;
		padding: 0 10px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		text-decoration: none;
		white-space: nowrap;
		cursor: pointer;
	}
	.ws-more-check {
		display: inline-flex;
		margin-left: auto;
		color: var(--ws-ink-2);
	}
	.ws-more-div {
		height: 1px;
		margin: 4px 6px;
		background: var(--ws-border-soft);
	}

	.ws-empty-port-input {
		width: 132px;
		flex: 1 1 132px;
	}

	.ws-source-display {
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

	.ws-preview-empty,
	.ws-preview-state {
		flex: 1 1 auto;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 6px;
		padding: 24px 20px;
		text-align: center;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}

	.ws-preview-empty-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-3);
		margin-bottom: 2px;
	}

	.ws-preview-empty-title {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ws-preview-empty-sub,
	.ws-preview-state p {
		margin: 0;
		max-width: 260px;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-3);
	}

	.ws-preview-empty-actions {
		display: flex;
		align-items: center;
		justify-content: center;
		flex-wrap: wrap;
		gap: 6px;
		margin-top: 6px;
	}

	.ws-empty-link {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 28px;
		padding: 0 10px;
		margin-top: 2px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.ws-primary-btn,
	.ws-tonal-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 12px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.ws-primary-btn {
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	.ws-primary-btn:disabled {
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, var(--ws-border-soft));
		cursor: not-allowed;
	}

	.ws-tonal-btn {
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
	}

	.ws-port-trigger:active:not(:disabled),
	.ws-primary-btn:active:not(:disabled),
	.ws-tonal-btn:active:not(:disabled),
	.ws-empty-link:active:not(:disabled) {
		transform: scale(0.97);
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-port-trigger:hover {
			border-color: var(--ws-border-soft);
			background: var(--ws-hover-canvas);
		}
		.ws-port-row:hover {
			background: var(--ws-hover-canvas);
		}
		.ws-more-item:hover {
			background: var(--ws-hover-canvas);
		}
		.ws-port-stop:hover:not(:disabled) {
			color: var(--hk-err);
			background: var(--ws-hover-canvas);
		}
		.ws-port-more:hover {
			color: var(--ws-ink-2);
		}
		.ws-tonal-btn:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
			background: var(--ws-control-hover-bg);
		}
		.ws-empty-link:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ws-primary-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
	}

	@media (pointer: coarse) {
		.ws-port-input {
			font-size: 16px;
		}
	}

	.ws-preview-stage {
		flex: 1 1 auto;
		min-height: 0;
		position: relative;
		overflow: auto;
		overscroll-behavior: contain;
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

		.ws-port-opt {
			min-height: 44px;
		}

		.ws-port-stop {
			width: 34px;
			height: 34px;
		}

		.ws-port-input {
			min-height: 40px;
			height: 40px;
			font-size: 16px;
		}

		.ws-source-port,
		.ws-source-name {
			font-size: 12px;
		}

		.ws-primary-btn,
		.ws-tonal-btn {
			box-sizing: border-box;
			min-height: var(--ws-btn-md-h, 40px);
			height: var(--ws-btn-md-h, 40px);
			padding: 0 16px;
			font-size: 13px;
		}
	}
</style>
