<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import type RFBClass from '@novnc/novnc';
	import { tick, untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import { errorText } from '$lib/api/errors';
	import { VIEW_RETRIES, viewEnded } from '$lib/browserView';
	import { stabilizeNoVncRemoteResize } from '$lib/novncResize';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import CopyButton from '$lib/hk/CopyButton.svelte';
	import * as api from '$lib/workspace/api';
	import { subscribeWorkspaceHost, workspaceHost } from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import { RECONNECT_DELAYS_MS } from '$lib/workspace/reconnect';
	import { surfaceCommands } from '$lib/workspace/surfaceCommands.svelte';
	import Icons from '../shell/Icons.svelte';

	type Phase = 'idle' | 'connecting' | 'watching' | 'disconnected';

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

	let hostVersion = $state(0);
	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostVersion += 1;
		});
	});

	const isPopoutWindow = $derived.by(() => {
		void hostVersion;
		return Boolean(workspaceHost.getPopoutTarget());
	});
	const canPopOutBrowser = $derived.by(() => {
		void hostVersion;
		return workspaceHost.capabilities.browserPopout && !isPopoutWindow;
	});
	const showMacPopoutDragStrip = $derived.by(() => {
		void hostVersion;
		return workspaceHost.capabilities.macTitlebar && isPopoutWindow && !full;
	});

	const machine = $derived(workspaceStore.activeMachineSlug);
	const activeMachine = $derived(workspaceStore.activeMachine);
	const isFrozen = $derived(
		activeMachine?.state === 'running' && activeMachine?.resting?.tier === 'frozen'
	);
	const isPaused = $derived(
		activeMachine?.state === 'running' && activeMachine?.resting?.tier === 'paused'
	);
	const isResting = $derived(Boolean(activeMachine?.resting));
	const words = $derived(machineWakeWords(activeMachine));
	const isStopped = $derived(
		activeMachine?.state === 'stopped' || activeMachine?.state === 'destroyed'
	);
	const isUnavailable = $derived(isResting || isStopped);
	const isRemoteUnavailable = $derived(
		Boolean(
			activeMachine &&
				!workspaceHost.isRemoteMachineReachable(activeMachine, workspaceStore.health?.mode)
		)
	);

	let phase = $state<Phase>('idle');
	let statusNote = $state<string>('Connecting to browser...');
	let resumeAction = $state<boolean>(false);
	let browserAvailable = $state<boolean | null>(null);
	let panMode = $state<boolean>(false);
	let full = $state<boolean>(false);
	let waking = $state<boolean>(false);
	let capturing = $state<boolean>(false);
	let bridgeActive = $state<boolean>(false);

	// Explicit clipboard transfer panel (I-1216: never reads or writes watcher clipboard automatically)
	let clipboardOpen = $state<boolean>(false);
	let dockTucked = $state<boolean>(false);
	let toSend = $state<string>('');
	let copied = $state<string>('');
	let sentFlash = $state<boolean>(false);
	let unreadCopied = $state<boolean>(false);

	let frameEl: HTMLDivElement | undefined = $state();
	let screenEl: HTMLDivElement | undefined = $state();
	let clipBtnEl: HTMLButtonElement | undefined = $state();
	let clipPopEl: HTMLDivElement | undefined = $state();
	let clipInputEl: HTMLTextAreaElement | undefined = $state();
	let tuckBtnEl: HTMLButtonElement | undefined = $state();
	let restoreBtnEl: HTMLButtonElement | undefined = $state();
	let rfb: RFBClass | undefined;
	let sock: WebSocket | undefined;
	let sentTimer: ReturnType<typeof setTimeout> | undefined;
	let connectAbort: AbortController | undefined;
	let connectSeq = 0;

	const isLiveWatching = $derived(
		!isUnavailable && browserAvailable !== false && phase === 'watching'
	);
	const effectiveTucked = $derived(dockTucked && !isMobile);
	const effectivePanMode = $derived(isMobile && panMode);
	const hostBridgeActive = $derived.by(() => {
		void hostVersion;
		if (!machine) return null;
		const ext = workspaceHost.getMachineOverviewExtension?.(machine);
		return ext?.bridge ? Boolean(ext.bridge.active) : null;
	});
	const showBridgeBadge = $derived((hostBridgeActive ?? bridgeActive) && isLiveWatching);
	const showDock = $derived(isLiveWatching);

	// On a phone the shell's header holds Reload.
	let seenReloadNonce = surfaceCommands.reloadNonce;
	$effect(() => {
		const nonce = surfaceCommands.reloadNonce;
		if (nonce === seenReloadNonce) return;
		seenReloadNonce = nonce;
		if (untrack(() => isUnavailable)) return;
		untrack(() => void connect(machine, 0, true));
	});

	function setDragViewport(r: RFBClass, on: boolean): void {
		(r as RFBClass & { dragViewport: boolean }).dragViewport = on;
	}

	function pickVncTuning(mobile: boolean): { qualityLevel: number; compressionLevel: number } {
		const nav =
			typeof navigator !== 'undefined'
				? (navigator as Navigator & {
						connection?: { saveData?: boolean; effectiveType?: string };
					})
				: undefined;
		const constrained =
			mobile ||
			Boolean(nav?.connection?.saveData) ||
			nav?.connection?.effectiveType === 'slow-2g' ||
			nav?.connection?.effectiveType === '2g' ||
			nav?.connection?.effectiveType === '3g';
		// Adaptive compression on mobile/cellular shrinks VNC frames 5-10x so
		// scrolling and tapping feel immediate instead of queuing megabytes.
		return constrained
			? { qualityLevel: 5, compressionLevel: 6 }
			: { qualityLevel: 9, compressionLevel: 1 };
	}

	function teardown(): void {
		clearTimeout(retryTimer);
		retryTimer = undefined;
		clearTimeout(sentTimer);
		sentFlash = false;
		connectAbort?.abort();
		connectAbort = undefined;
		const prevRfb = rfb;
		rfb = undefined;
		const prevSock = sock;
		sock = undefined;
		try {
			prevRfb?.disconnect();
		} catch {
			// Ignore disconnect race on closing socket.
		}
		if (prevSock && prevSock.readyState < WebSocket.CLOSING) {
			try {
				prevSock.close();
			} catch {
				// Ignore close error.
			}
		}
	}

	function refreshBridgeBadgeAsync(targetMachine: string, seq: number, signal: AbortSignal): void {
		void api.fetchBrowserBridgeActive(targetMachine, signal).then(
			(active) => {
				if (seq === connectSeq && targetMachine === machine) {
					bridgeActive = active;
				}
			},
			() => {
				// Non-fatal: keep existing badge state.
			}
		);
	}

	let retryTimer: ReturnType<typeof setTimeout> | undefined;

	/**
	 * Opens the stream again after a dropped socket. Hosted streams ride the control-plane API
	 * and follow I-1216 (at most three retries via VIEW_RETRIES, each with a fresh mint); local
	 * and desktop streams ride the daemon and wait out a replacement (~15 s). The last picture
	 * stays until the next one is there. Returns false after the last try.
	 */
	function retryLater(seq: number, targetMachine: string, tries: number, hosted: boolean): boolean {
		const delays = hosted ? VIEW_RETRIES : RECONNECT_DELAYS_MS;
		const delay = delays[tries];
		if (delay === undefined) return false;
		clearTimeout(retryTimer);
		retryTimer = setTimeout(() => {
			if (seq === connectSeq) void connect(targetMachine, tries + 1, hosted);
		}, delay);
		return true;
	}

	/** `tries` counts the tries since the stream last worked; 0 is the person's own. */
	async function connect(targetMachine = machine, tries = 0, forceMint = false): Promise<void> {
		if (!targetMachine || !screenEl) return;
		const seq = ++connectSeq;
		teardown();
		if (tries === 0) dropPicture();

		if (isUnavailable) {
			phase = 'disconnected';
			clipboardOpen = false;
			return;
		}

		if (
			activeMachine &&
			activeMachine.slug === targetMachine &&
			!workspaceHost.isRemoteMachineReachable(activeMachine, workspaceStore.health?.mode)
		) {
			bridgeActive = false;
			browserAvailable = false;
			phase = 'disconnected';
			statusNote = '';
			clipboardOpen = false;
			return;
		}

		const hostedStream = api.isHostedBrowserStream();
		if (tries === 0) {
			phase = 'connecting';
			statusNote = 'Connecting to browser...';
			resumeAction = hostedStream;
		}
		const ac = new AbortController();
		connectAbort = ac;

		// Eliminate the 3-step sequential waterfall (especially on mobile):
		// load @novnc/novnc and prepare the stream/ticket in parallel, never
		// blocking WebSocket open on secondary guest tab metadata probes.
		const [novncResult, prepOutcome] = await Promise.all([
			api.preloadNoVNC().catch(() => null),
			api.prepareBrowserStream(targetMachine, ac.signal, { force: forceMint || tries > 0 }).then(
				(prep) => ({ ok: true as const, prep }),
				(err: unknown) => ({ ok: false as const, err })
			)
		]);
		if (seq !== connectSeq || !screenEl) return;
		if (!prepOutcome.ok) {
			if (hostedStream) {
				// Never retry a refused hosted mint (rate limit, view_busy, wake failed):
				// show the API's own sentence and Resume view instead of "no live browser".
				dropPicture();
				bridgeActive = false;
				browserAvailable = null;
				phase = 'disconnected';
				resumeAction = true;
				statusNote = errorText(prepOutcome.err, 'The view could not be opened.');
				return;
			}
			if (tries > 0 && retryLater(seq, targetMachine, tries, false)) return;
			dropPicture();
			if (tries > 0) {
				phase = 'disconnected';
				resumeAction = false;
				statusNote = 'Browser disconnected.';
			} else {
				bridgeActive = false;
				browserAvailable = false;
				phase = 'disconnected';
				statusNote = '';
				clipboardOpen = false;
			}
			return;
		}

		const prep = prepOutcome.prep;
		if (prep.resting) {
			dropPicture();
			bridgeActive = false;
			browserAvailable = null;
			phase = 'disconnected';
			resumeAction = true;
			statusNote = `${activeMachine?.name || targetMachine} is ${isFrozen ? 'frozen' : 'paused'}, so its screen is off.`;
			return;
		}

		bridgeActive = prep.bridge_active;
		browserAvailable = prep.available;
		if (!prep.available) {
			dropPicture();
			phase = 'disconnected';
			statusNote = '';
			clipboardOpen = false;
			return;
		}
		if (!novncResult) {
			dropPicture();
			phase = 'disconnected';
			statusNote = 'Browser viewer failed to load.';
			return;
		}
		const RFB = novncResult.default;

		// Enrich the Bridge badge asynchronously without delaying first VNC frame.
		if (!prep.bridge_active) {
			refreshBridgeBadgeAsync(targetMachine, seq, ac.signal);
		}

		const url = api.browserWsUrl(targetMachine);
		if (!url) {
			dropPicture();
			phase = 'disconnected';
			resumeAction = hostedStream;
			statusNote = hostedStream ? 'The view could not be opened.' : 'Browser stream unavailable.';
			return;
		}
		const ws = new WebSocket(url);
		sock = ws;
		let closeReason: string | undefined;
		let closeCode: number | undefined;
		let streamEnded = false;
		let picture: Element | null = null;

		function finishReconnectOrDisconnect(wasWatching: boolean): void {
			if (seq !== connectSeq) return;
			const mayRetry = hostedStream || wasWatching || tries > 0;
			if (mayRetry && retryLater(seq, targetMachine, tries, hostedStream)) {
				if (wasWatching && !lastPicture) showPicture(picture);
				return;
			}
			dropPicture();
			phase = 'disconnected';
			resumeAction = hostedStream;
			statusNote = hostedStream ? 'The view could not be reached.' : 'Browser disconnected.';
		}

		function closeAfterBrowserExit(): void {
			if (seq !== connectSeq) return;
			dropPicture();
			clipboardOpen = false;
			if (typeof document !== 'undefined' && document.fullscreenElement === frameEl) {
				void document.exitFullscreen().catch(() => {});
			}
			if (onClose) {
				onClose();
				return;
			}
			if (isPopoutWindow && typeof window !== 'undefined') {
				window.close();
				return;
			}
			if (isMobile) {
				workspaceStore.mobileTab = 'chat';
				return;
			}
			phase = 'disconnected';
			resumeAction = false;
			statusNote = 'Browser window closed.';
		}

		function onStreamEnd(reason: string | undefined, code: number | undefined): void {
			if (streamEnded || seq !== connectSeq) return;
			streamEnded = true;
			rfb = undefined;
			if (hostedStream) {
				api.clearHostedBrowserViewCache(targetMachine);
			}
			const end = viewEnded(reason);
			if (!end.retry) {
				// Deliberate API close (idle, cap, budget, too_large, error): stop and show
				// Resume view so we never mint again or wake a resting machine (I-1216).
				dropPicture();
				phase = 'disconnected';
				resumeAction = true;
				statusNote = end.note ?? 'The view stopped.';
				return;
			}
			const wasWatching = phase === 'watching';
			if (wasWatching && code === 1000) {
				// Clean close while watching: closing Chromium's last window tears down
				// repose-novnc/Xvnc cleanly (I-2770). Check passively whether Chromium
				// exited so we close the pane instead of restarting the browser.
				if (!lastPicture) showPicture(picture);
				const probeAbort = new AbortController();
				connectAbort = probeAbort;
				void api.fetchBrowserRunningStatus(targetMachine, probeAbort.signal).then((running) => {
					if (seq !== connectSeq) return;
					if (running === false) {
						closeAfterBrowserExit();
						return;
					}
					finishReconnectOrDisconnect(wasWatching);
				});
				return;
			}
			finishReconnectOrDisconnect(wasWatching);
		}

		ws.addEventListener('close', (ev) => {
			if (seq !== connectSeq || ws !== sock) return;
			closeReason = ev.reason;
			closeCode = ev.code;
			if (!rfb) {
				onStreamEnd(ev.reason, ev.code);
			}
		});

		let instance: RFBClass;
		try {
			instance = new RFB(screenEl, ws, { credentials: {}, shared: true });
		} catch {
			if (seq !== connectSeq) return;
			dropPicture();
			phase = 'disconnected';
			resumeAction = hostedStream;
			statusNote = 'Browser stream could not start.';
			return;
		}

		stabilizeNoVncRemoteResize(instance);
		rfb = instance;
		picture = screenEl.lastElementChild;
		const tuning = pickVncTuning(isMobile);
		instance.scaleViewport = !effectivePanMode;
		instance.resizeSession = !isMobile && !effectivePanMode;
		instance.clipViewport = effectivePanMode;
		setDragViewport(instance, effectivePanMode);
		instance.qualityLevel = tuning.qualityLevel;
		instance.compressionLevel = tuning.compressionLevel;
		instance.showDotCursor = false;
		instance.focusOnClick = true;
		instance.viewOnly = false;
		instance.background = 'transparent';

		instance.addEventListener('connect', () => {
			if (seq !== connectSeq || rfb !== instance) return;
			dropPictureOnceDrawn(seq);
			tries = 0;
			phase = 'watching';
			statusNote = '';
		});

		instance.addEventListener('clipboard', (ev: CustomEvent<{ text: string }>) => {
			if (seq !== connectSeq || rfb !== instance) return;
			copied = ev.detail.text;
			if (!clipboardOpen) {
				unreadCopied = true;
			}
		});

		instance.addEventListener('disconnect', () => {
			if (seq !== connectSeq || rfb !== instance) return;
			onStreamEnd(closeReason, closeCode);
		});
	}

	let lastPicture: Element | null = null;

	/**
	 * noVNC takes its element away when the stream ends. It goes back in as the still last
	 * picture, and leaves once the next stream has drawn.
	 */
	function showPicture(el: Element | null): void {
		if (!el || !screenEl) return;
		el.classList.add('ws-browser-still');
		// eslint-disable-next-line svelte/no-dom-manipulating -- what is in this element is noVNC's, and nothing of Svelte's
		screenEl.append(el);
		lastPicture = el;
	}

	function dropPicture(): void {
		lastPicture?.remove();
		lastPicture = null;
	}

	function dropPictureOnceDrawn(seq: number, looks = 120): void {
		if (!lastPicture || seq !== connectSeq) return;
		const next = screenEl?.querySelector<HTMLCanvasElement>(
			':scope > :not(.ws-browser-still) canvas'
		);
		const drawn =
			next &&
			next.width > 0 &&
			next.height > 0 &&
			next.getContext('2d')?.getImageData(next.width >> 1, next.height >> 1, 1, 1).data[3];
		if (drawn || looks === 0) dropPicture();
		else requestAnimationFrame(() => dropPictureOnceDrawn(seq, looks - 1));
	}

	function togglePan(): void {
		panMode = !panMode;
		const nextPan = isMobile && panMode;
		if (rfb) {
			rfb.scaleViewport = !nextPan;
			rfb.resizeSession = !isMobile && !nextPan;
			rfb.clipViewport = nextPan;
			setDragViewport(rfb, nextPan);
		}
	}

	async function wakeAndConnect(): Promise<void> {
		if (!machine || waking) return;
		waking = true;
		const actionWords = machineWakeWords(activeMachine);
		statusNote = isStopped ? `Starting ${machine}…` : `${actionWords.doing} ${machine}…`;
		try {
			await workspaceStore.runLifecycle(machine, isStopped ? 'start' : 'wake');
			await connect(machine, 0, true);
		} catch (err) {
			phase = 'disconnected';
			statusNote =
				err instanceof Error
					? err.message
					: `Could not ${actionWords.verb.toLowerCase()} machine.`;
		} finally {
			waking = false;
		}
	}

	async function captureCanvasFallback(
		targetMachine: string
	): Promise<
		| api.WorkspaceApiError
		| null
		| Awaited<ReturnType<typeof api.uploadAttachment>>['attachment']
	> {
		const canvas = screenEl?.querySelector('canvas');
		if (!canvas || canvas.width === 0 || canvas.height === 0) return null;
		const blob = await new Promise<Blob | null>((resolveBlob) => {
			try {
				canvas.toBlob((b) => resolveBlob(b), 'image/png');
			} catch {
				resolveBlob(null);
			}
		});
		if (!blob) return null;
		const stamp = Date.now();
		const file = new File([blob], `browser-${stamp}.png`, { type: 'image/png' });
		const { attachment } = await api.uploadAttachment(targetMachine, file);
		return attachment;
	}

	async function askAgentAboutBrowser(): Promise<void> {
		if (capturing || !machine) return;
		capturing = true;
		const controller = new AbortController();
		const timer = setTimeout(() => controller.abort(), 15_000);
		try {
			const res = await api.captureBrowserScreenshot(machine, controller.signal);
			const desc = res.title || 'browser tab';
			const contextLine = res.url ? `Looking at ${desc} (${res.url}): ` : `Looking at ${desc}: `;
			workspaceStore.attachToComposer(res.attachment, contextLine);
		} catch {
			// Automatic fallback: capture the live VNC <canvas> directly and upload as attachment.
			try {
				const fallbackAtt = await captureCanvasFallback(machine);
				if (fallbackAtt && !(fallbackAtt instanceof api.WorkspaceApiError)) {
					workspaceStore.attachToComposer(fallbackAtt, 'Looking at browser tab: ');
					return;
				}
			} catch {
				// Fall through to text context fallback.
			}
			workspaceStore.injectComposerContext('Looking at the machine browser: ');
			if (isMobile) workspaceStore.mobileTab = 'chat';
			toast.error('Could not capture screenshot. Added page context instead.');
		} finally {
			clearTimeout(timer);
			capturing = false;
		}
	}

	function sendClipboardToMachine(): void {
		if (!toSend || !rfb || phase !== 'watching') return;
		rfb.clipboardPasteFrom(toSend);
		sentFlash = true;
		clearTimeout(sentTimer);
		sentTimer = setTimeout(() => {
			sentFlash = false;
		}, 1200);
	}

	function closeClipboard(restoreFocus = false): void {
		clipboardOpen = false;
		if (restoreFocus) {
			clipBtnEl?.focus({ preventScroll: true });
		}
	}

	function toggleClipboard(): void {
		if (clipboardOpen) {
			closeClipboard(false);
			return;
		}
		clipboardOpen = true;
		unreadCopied = false;
	}

	async function tuckDock(): Promise<void> {
		const hadFocus = typeof document !== 'undefined' && document.activeElement === tuckBtnEl;
		clipboardOpen = false;
		dockTucked = true;
		if (hadFocus) {
			await tick();
			restoreBtnEl?.focus({ preventScroll: true });
		}
	}

	async function restoreDock(): Promise<void> {
		const hadFocus = typeof document !== 'undefined' && document.activeElement === restoreBtnEl;
		dockTucked = false;
		if (hadFocus) {
			await tick();
			tuckBtnEl?.focus({ preventScroll: true });
		}
	}

	function onClipboardKeydown(e: KeyboardEvent): void {
		if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
			e.preventDefault();
			sendClipboardToMachine();
		}
	}

	async function toggleFullscreen(): Promise<void> {
		if (document.fullscreenElement === frameEl) {
			await document.exitFullscreen();
		} else {
			await frameEl?.requestFullscreen();
		}
	}

	function onKeydownCapture(e: KeyboardEvent): void {
		if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'v') {
			e.stopPropagation();
		}
	}

	function onPaste(e: ClipboardEvent): void {
		if (!rfb) return;
		const text = e.clipboardData?.getData('text/plain') ?? '';
		if (!text) return;
		e.preventDefault();
		rfb.clipboardPasteFrom(text);
		rfb.sendKey(0xffe3, 'ControlLeft', true);
		rfb.sendKey(0x76, 'KeyV', true);
		rfb.sendKey(0x76, 'KeyV', false);
		rfb.sendKey(0xffe3, 'ControlLeft', false);
	}

	let didAutoFocusClip = false;

	$effect(() => {
		if (!isLiveWatching && clipboardOpen) {
			clipboardOpen = false;
		}
	});

	$effect(() => {
		if (!clipboardOpen) {
			didAutoFocusClip = false;
			return;
		}
		if (!didAutoFocusClip && clipInputEl) {
			didAutoFocusClip = true;
			clipInputEl.focus({ preventScroll: true });
		}
	});

	$effect(() => {
		if (typeof window === 'undefined' || !clipboardOpen) return;

		const onPointerDown = (e: PointerEvent) => {
			if (!(e.target instanceof Node)) return;
			const path = e.composedPath();
			if (clipPopEl && (clipPopEl.contains(e.target) || path.includes(clipPopEl))) return;
			if (clipBtnEl && (clipBtnEl.contains(e.target) || path.includes(clipBtnEl))) return;
			closeClipboard(false);
		};

		const onCaptureKeydown = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			if (typeof document !== 'undefined' && document.querySelector('[aria-modal="true"]')) return;
			e.preventDefault();
			e.stopImmediatePropagation();
			closeClipboard(true);
		};

		window.addEventListener('pointerdown', onPointerDown, true);
		window.addEventListener('keydown', onCaptureKeydown, true);
		return () => {
			window.removeEventListener('pointerdown', onPointerDown, true);
			window.removeEventListener('keydown', onCaptureKeydown, true);
		};
	});

	$effect(() => {
		const targetMachine = machine;
		const unavailable = isUnavailable;
		const remoteUnavailable = isRemoteUnavailable;
		const el = screenEl;

		if (!targetMachine || !el) return;
		if (unavailable) {
			connectSeq += 1;
			teardown();
			dropPicture();
			phase = 'disconnected';
			browserAvailable = null;
			bridgeActive = false;
			clipboardOpen = false;
			return;
		}
		if (remoteUnavailable) {
			connectSeq += 1;
			teardown();
			dropPicture();
			phase = 'disconnected';
			browserAvailable = false;
			bridgeActive = false;
			clipboardOpen = false;
			return;
		}

		browserAvailable = null;
		untrack(() => {
			void connect(targetMachine);
		});

		return () => {
			connectSeq += 1;
			teardown();
			dropPicture();
		};
	});

	$effect(() => {
		if (rfb) {
			const tuning = pickVncTuning(isMobile);
			rfb.resizeSession = !isMobile && !effectivePanMode;
			rfb.scaleViewport = !effectivePanMode;
			rfb.clipViewport = effectivePanMode;
			setDragViewport(rfb, effectivePanMode);
			rfb.qualityLevel = tuning.qualityLevel;
			rfb.compressionLevel = tuning.compressionLevel;
		}
	});
</script>

<svelte:document onfullscreenchange={() => (full = document.fullscreenElement === frameEl)} />

<div class="ws-browser-root" bind:this={frameEl}>
	{#if showMacPopoutDragStrip}
		<div class="ws-browser-mac-drag" data-testid="ws-browser-mac-drag" aria-hidden="true"></div>
	{/if}

	<div
		class="ws-browser-stage"
		onkeydowncapture={onKeydownCapture}
		onpaste={onPaste}
	>
		<div class="ws-browser-canvas" class:is-pan={effectivePanMode} bind:this={screenEl}></div>

		{#if isUnavailable}
			<div class="ws-browser-state-card">
				<div class="ws-state-card-inner">
					<div class="ws-state-icon" aria-hidden="true">
						{#if isFrozen}
							<Snowflake size={20} />
						{:else}
							<span class="ws-state-dot"></span>
						{/if}
					</div>
					<p class="ws-state-title">
						{activeMachine?.name || machine} is {isStopped ? 'stopped' : isPaused ? 'paused' : 'frozen'}
					</p>
					<p class="ws-state-sub">
						{isStopped
							? 'Start the machine to open the browser.'
							: isPaused
								? 'Resume to open browser.'
								: 'Thaw to open browser.'}
					</p>
					<button
						type="button"
						class="ws-state-btn ws-interactive"
						disabled={waking}
						onclick={() => void wakeAndConnect()}
					>
						{waking
							? isStopped
								? 'Starting…'
								: `${words.doing}…`
							: isStopped
								? 'Start machine'
								: `${words.verb} machine`}
					</button>
				</div>
			</div>
		{:else if browserAvailable === false}
			<div class="ws-browser-state-card">
				<div class="ws-state-card-inner">
					<p class="ws-state-title">
						Browser unavailable on {activeMachine?.name || machine}
					</p>
					<p class="ws-state-sub">
						No live browser session is attached to this machine.
					</p>
					<button
						type="button"
						class="ws-state-btn ws-interactive"
						onclick={() => void connect(machine, 0, true)}
					>
						Check again
					</button>
				</div>
			</div>
		{:else if phase !== 'watching'}
			<div class="ws-browser-overlay">
				<p class="ws-browser-status" role="status">
					<span class:ws-text-shimmer={phase === 'connecting' || waking}>{statusNote}</span>
				</p>
				{#if phase !== 'connecting' && !waking}
					<button
						type="button"
						class="ws-dark-btn ws-interactive"
						onclick={() => void connect(machine, 0, true)}
					>
						{resumeAction ? 'Resume view' : 'Reconnect browser'}
					</button>
				{/if}
			</div>
		{/if}

		{#if !isLiveWatching && onClose}
			<button
				type="button"
				class="ws-stage-close ws-interactive"
				onclick={onClose}
				title="Close panel"
				aria-label="Close panel"
			>
				<Icons name="x" size={14} />
			</button>
		{/if}
	</div>

	{#if clipboardOpen && isLiveWatching}
		<div
			class="ws-clip-backdrop"
			data-testid="ws-clip-backdrop"
			aria-hidden="true"
			onpointerdown={(e) => {
				e.preventDefault();
				e.stopPropagation();
				closeClipboard(false);
			}}
			onclick={(e) => {
				e.preventDefault();
				e.stopPropagation();
				closeClipboard(false);
			}}
		></div>

		<div
			bind:this={clipPopEl}
			class="ws-popover ws-clip-pop"
			role="dialog"
			tabindex="-1"
			aria-label="Machine clipboard"
		>
			<div class="ws-clip-sec">
				<div class="ws-clip-head">
					<label class="ws-clip-label" for="ws-browser-send-clip">
						Send to machine
					</label>
					<button
						type="button"
						class="ws-clip-close ws-interactive"
						aria-label="Close clipboard"
						title="Close clipboard"
						onclick={() => closeClipboard(true)}
					>
						<Icons name="x" size={13} />
					</button>
				</div>
				<textarea
					bind:this={clipInputEl}
					id="ws-browser-send-clip"
					class="ws-clip-ta"
					rows="2"
					bind:value={toSend}
					placeholder="Paste text to send…"
					onkeydown={onClipboardKeydown}
				></textarea>
				<div class="ws-clip-foot">
					<button
						type="button"
						class="ws-clip-send-btn ws-interactive"
						disabled={!toSend || phase !== 'watching'}
						onclick={sendClipboardToMachine}
					>
						{sentFlash ? 'Sent' : 'Send'}
					</button>
				</div>
			</div>

			<div class="ws-clip-sec ws-clip-sec--sep">
				<div class="ws-clip-head">
					<span class="ws-clip-label">Copy from machine</span>
					{#if copied}
						<CopyButton
							text={() => copied}
							size="sm"
							label="Copy"
							ariaLabel="Copy text from machine"
						/>
					{/if}
				</div>
				{#if copied}
					<output class="ws-clip-out ws-scroll ws-mono">{copied}</output>
				{:else}
					<p class="ws-clip-empty">Nothing copied inside the machine yet.</p>
				{/if}
			</div>
		</div>
	{/if}

	{#if showDock}
		<div class="ws-browser-dock-wrap" class:is-tucked={effectiveTucked}>
			<div class="ws-browser-dock" role="group" aria-label="Browser controls">
				{#if effectiveTucked}
					<button
						bind:this={restoreBtnEl}
						type="button"
						class="ws-dock-btn ws-interactive"
						title="Restore browser controls"
						aria-label="Restore browser controls"
						onclick={() => void restoreDock()}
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
							aria-hidden="true"
						>
							<path d="M3.75 10 8 5.75 12.25 10" />
						</svg>
					</button>

					{#if onClose}
						<button
							type="button"
							class="ws-dock-btn ws-dock-layout ws-dock-close ws-interactive"
							onclick={onClose}
							title="Close panel"
							aria-label="Close panel"
						>
							<Icons name="x" size={14} />
						</button>
					{/if}
				{:else}
					{#if showBridgeBadge}
						<span
							class="ws-bridge-badge"
							title="Connected to laptop Chrome via browser bridge"
						>
							<Icons name="link" size={11} />
							<span class="ws-bridge-label">Bridge</span>
						</span>
					{/if}

					{#if isMobile}
						<button
							type="button"
							class="ws-dock-pan ws-interactive"
							class:is-active={panMode}
							aria-pressed={panMode}
							aria-label={panMode ? 'Fit full browser to screen' : 'Zoom 1:1 and drag to pan'}
							title={panMode ? 'Fit full browser to screen' : 'Zoom 1:1 and drag to pan'}
							onclick={togglePan}
						>
							<span>{panMode ? 'Fit' : '1:1'}</span>
						</button>
					{/if}

					<button
						type="button"
						class="ws-dock-btn ws-interactive"
						disabled={capturing}
						aria-busy={capturing}
						aria-label={capturing ? 'Capturing screenshot' : 'Capture screenshot and ask agent'}
						title="Capture screenshot and ask agent"
						onclick={() => void askAgentAboutBrowser()}
					>
						{#if capturing}
							<WorkMark />
						{:else}
							<Icons name="camera" size={isMobile ? 16 : 14} />
						{/if}
					</button>

					<button
						bind:this={clipBtnEl}
						type="button"
						class="ws-dock-btn ws-interactive"
						class:is-active={clipboardOpen}
						aria-expanded={clipboardOpen}
						aria-haspopup="dialog"
						aria-label={unreadCopied ? 'Clipboard (text copied from machine)' : 'Clipboard'}
						title={unreadCopied ? 'Clipboard (text copied from machine)' : 'Clipboard'}
						onclick={toggleClipboard}
					>
						<Icons name="clipboard" size={isMobile ? 16 : 14} />
						{#if unreadCopied}
							<span class="ws-clip-dot" aria-hidden="true"></span>
						{/if}
					</button>

					<button
						type="button"
						class="ws-dock-btn ws-interactive"
						title="Reload browser stream"
						aria-label="Reload browser stream"
						onclick={() => {
							void connect(machine, 0, true);
						}}
					>
						<svg
							viewBox="0 0 16 16"
							width={isMobile ? 16 : 14}
							height={isMobile ? 16 : 14}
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
					</button>

					{#if canPopOutBrowser && machine}
						<button
							type="button"
							class="ws-dock-btn ws-interactive"
							title="Pop out browser window"
							aria-label="Pop out browser window"
							onclick={() => void workspaceHost.popOutBrowser(machine)}
						>
							<Icons name="external" size={14} />
						</button>
					{/if}

					{#if !isMobile}
						<button
							type="button"
							class="ws-dock-btn ws-interactive"
							class:is-active={full}
							aria-pressed={full}
							title={full ? 'Exit fullscreen' : 'Fullscreen browser'}
							aria-label={full ? 'Exit fullscreen' : 'Fullscreen browser'}
							onclick={() => void toggleFullscreen()}
						>
							{#if full}
								<Icons name="minimize" size={14} />
							{:else}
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
									<path d="M2.5 6V2.5H6M10 2.5h3.5V6M13.5 10v3.5H10M6 13.5H2.5V10" />
								</svg>
							{/if}
						</button>
					{/if}

					{#if !isMobile || onClose}
						<span class="ws-dock-sep" aria-hidden="true"></span>
					{/if}

					{#if !isMobile}
						<button
							bind:this={tuckBtnEl}
							type="button"
							class="ws-dock-btn ws-dock-layout ws-interactive"
							onclick={() => void tuckDock()}
							title="Minimize browser controls"
							aria-label="Minimize browser controls"
						>
							<Icons name="chevron-down" size={14} />
						</button>
					{/if}

					{#if onToggleFullWidth && !isMobile}
						<button
							type="button"
							class="ws-dock-btn ws-dock-layout ws-interactive"
							class:is-active={fullWidth}
							aria-pressed={fullWidth}
							onclick={onToggleFullWidth}
							title={fullWidth ? 'Restore split view' : 'Expand panel width'}
							aria-label={fullWidth ? 'Restore split view' : 'Expand panel width'}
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
								aria-hidden="true"
							>
								{#if fullWidth}
									<path d="M2 8h4.5M4.25 5.5 6.75 8l-2.5 2.5M14 8H9.5M11.75 5.5 9.25 8l2.5 2.5" />
								{:else}
									<path d="M6.5 8H2M4.5 5.5 2 8l2.5 2.5M9.5 8H14M11.5 5.5 14 8l-2.5 2.5" />
								{/if}
							</svg>
						</button>
					{/if}

					{#if onClose}
						<button
							type="button"
							class="ws-dock-btn ws-dock-layout ws-dock-close ws-interactive"
							onclick={onClose}
							title="Close panel"
							aria-label="Close panel"
						>
							<Icons name="x" size={14} />
						</button>
					{/if}
				{/if}
			</div>
		</div>
	{/if}
</div>

<style>
	.ws-browser-root {
		position: relative;
		container-type: inline-size;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		height: 100%;
		min-height: 0;
		width: 100%;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	.ws-browser-mac-drag {
		flex: none;
		width: 100%;
		height: 28px;
		box-sizing: border-box;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--ws-hairline);
		-webkit-app-region: drag;
		user-select: none;
	}

	.ws-browser-stage {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		width: 100%;
		overflow: hidden;
		background: var(--ws-rail-bg);
	}

	.ws-browser-canvas {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		overflow: hidden;
		touch-action: none;
	}

	/* Ensure noVNC inner container and canvas scale cleanly on neutral ground without black slabs */
	.ws-browser-canvas :global(> div) {
		width: 100% !important;
		height: 100% !important;
		max-width: 100% !important;
		overflow: hidden !important;
		background: transparent !important;
		box-sizing: border-box !important;
	}

	.ws-browser-canvas:not(.is-pan) :global(canvas) {
		max-width: 100% !important;
		max-height: 100% !important;
		object-fit: contain;
	}

	.ws-browser-canvas :global(canvas) {
		box-shadow: 0 0 0 1px var(--ws-border-soft);
	}

	.ws-browser-canvas :global(> .ws-browser-still) {
		position: absolute;
		inset: 0;
		z-index: 1;
		pointer-events: none;
	}

	.ws-stage-close {
		position: absolute;
		top: 10px;
		right: 10px;
		z-index: 25;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		padding: 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.ws-clip-backdrop {
		position: absolute;
		inset: 0;
		z-index: 15;
		background: transparent;
		pointer-events: auto;
	}

	/* Floating bottom-center action dock: keeps remote Chrome's top tab bar, window controls,
	   omnibox, and right scrollbar 100% unobstructed while keeping Close visible at every width. */
	.ws-browser-dock-wrap {
		position: absolute;
		left: 50%;
		bottom: max(12px, calc(env(safe-area-inset-bottom, 0px) + 8px));
		transform: translateX(-50%);
		z-index: 20;
		display: flex;
		flex-direction: column;
		align-items: center;
		max-width: calc(100% - 16px);
		pointer-events: none;
	}

	.ws-browser-dock-wrap.is-tucked {
		left: auto;
		right: 12px;
		transform: none;
	}

	.ws-browser-dock {
		pointer-events: auto;
		display: inline-flex;
		align-items: center;
		gap: 2px;
		padding: 3px;
		max-width: 100%;
		box-sizing: border-box;
		border-radius: var(--ws-radius-md);
		background: var(--ws-browser-dock-bg);
		backdrop-filter: var(--ws-glass-blur);
		-webkit-backdrop-filter: var(--ws-glass-blur);
		border: 1px solid var(--ws-browser-dock-border);
		box-shadow: var(--ws-browser-dock-shadow);
	}

	.ws-bridge-badge {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 7px;
		margin: 0 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-chip-tonal-bg);
		color: var(--ws-browser-dock-ink);
		font-size: 11px;
		font-weight: 600;
		line-height: 1;
		flex: none;
		user-select: none;
	}

	.ws-dock-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		padding: 0;
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-browser-dock-ink);
		cursor: pointer;
	}

	.ws-dock-btn:focus-visible,
	.ws-dock-pan:focus-visible,
	.ws-stage-close:focus-visible,
	.ws-clip-close:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}

	.ws-dock-btn:disabled {
		opacity: 0.65;
		cursor: progress;
	}

	.ws-dock-btn.is-active {
		background: var(--ws-browser-dock-btn-active);
		color: var(--ws-ink);
	}

	.ws-dock-sep {
		width: 1px;
		height: 15px;
		margin: 0 2px;
		flex: none;
		background: var(--ws-browser-dock-sep);
	}

	.ws-dock-pan {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		box-sizing: border-box;
		min-width: 34px;
		height: 28px;
		padding: 0 8px;
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-browser-dock-ink);
		font: inherit;
		font-size: 12px;
		font-weight: 600;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-dock-pan.is-active {
		background: var(--ws-browser-dock-btn-active);
		color: var(--ws-ink);
	}

	.ws-clip-dot {
		position: absolute;
		top: 4px;
		right: 4px;
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink);
		box-shadow: 0 0 0 1.5px var(--ws-browser-dock-bg);
	}

	.ws-popover {
		pointer-events: auto;
		position: absolute;
		bottom: calc(max(12px, calc(env(safe-area-inset-bottom, 0px) + 8px)) + 44px);
		left: 50%;
		transform: translateX(-50%);
		z-index: 30;
		background: var(--ws-pop-bg);
		border: 1px solid var(--hk-border);
		border-radius: var(--ws-radius-md);
		box-shadow: var(--hk-shadow-pop);
	}

	.ws-clip-pop {
		box-sizing: border-box;
		width: min(288px, calc(100cqw - 32px));
		max-height: min(340px, calc(100dvh - 88px));
		overflow-y: auto;
		padding: 12px;
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.ws-clip-sec {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.ws-clip-sec--sep {
		padding-top: 10px;
		border-top: 1px solid var(--hk-border);
	}

	.ws-clip-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
	}

	.ws-clip-label {
		font-size: 11px;
		font-weight: 600;
		color: var(--hk-text-2);
	}

	.ws-clip-close {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		padding: 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}

	.ws-clip-ta {
		width: 100%;
		box-sizing: border-box;
		padding: 8px 10px;
		border: 1px solid var(--hk-border);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-field);
		color: var(--hk-text);
		font-family: var(--hk-font-mono);
		font-size: 12px;
		line-height: 1.45;
		resize: none;
	}

	.ws-clip-ta:focus,
	.ws-clip-ta:focus-visible {
		outline: none;
		border-color: var(--hk-border-strong);
	}

	.ws-clip-foot {
		display: flex;
		justify-content: flex-end;
	}

	.ws-clip-send-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 28px;
		padding: 0 12px;
		border: 1px solid var(--hk-invert-bg);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-clip-send-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.ws-clip-out {
		display: block;
		max-height: 96px;
		overflow-y: auto;
		padding: 8px 10px;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-field);
		color: var(--hk-text);
		font-size: 12px;
		line-height: 1.45;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.ws-clip-empty {
		margin: 0;
		font-size: 12px;
		color: var(--hk-text-3);
	}

	.ws-browser-state-card {
		position: absolute;
		inset: 0;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 24px;
		background: var(--ws-canvas-bg);
	}

	.ws-state-card-inner {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 8px;
		max-width: 300px;
		padding: 24px 20px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-panel-card-bg);
		text-align: center;
	}

	.ws-state-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		margin-bottom: 2px;
	}

	.ws-state-dot {
		width: 10px;
		height: 10px;
		border-radius: var(--ws-radius-pill);
		background: var(--hk-text-3);
	}

	.ws-state-title {
		margin: 0;
		font-size: 14px;
		font-weight: 600;
		color: var(--hk-text);
	}

	.ws-state-sub {
		margin: 0 0 6px;
		font-size: 13px;
		color: var(--hk-text-3);
	}

	.ws-state-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-md-h, 34px);
		padding: 0 14px;
		border: 1px solid var(--hk-invert-bg);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-state-btn:disabled {
		opacity: 1;
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, var(--ws-btn-disabled-border));
		cursor: not-allowed;
	}

	.ws-browser-overlay {
		position: absolute;
		inset: 0;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 10px;
		padding: 20px;
		background: var(--ws-canvas-bg);
		text-align: center;
	}

	.ws-browser-status {
		margin: 0;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-3);
	}

	.ws-dark-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-md-h, 34px);
		padding: 0 14px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}

	@container (max-width: 372px) {
		.ws-browser-dock-wrap {
			max-width: calc(100% - 10px);
		}

		.ws-browser-dock {
			gap: 1px;
			padding: 3px;
		}

		.ws-dock-btn {
			width: 26px;
			height: 26px;
		}

		.ws-dock-sep {
			height: 14px;
			margin: 0 2px;
		}

		.ws-bridge-badge {
			justify-content: center;
			width: 24px;
			height: 26px;
			padding: 0;
			margin: 0 1px 0 0;
		}

		.ws-bridge-label {
			position: absolute;
			width: 1px;
			height: 1px;
			padding: 0;
			margin: -1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}

		.ws-clip-pop {
			width: calc(100cqw - 20px);
		}
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-dock-btn:hover:not(:disabled),
		.ws-dock-pan:hover {
			background: var(--ws-browser-dock-btn-hover);
			color: var(--ws-ink);
		}
		.ws-dock-btn.is-active:hover:not(:disabled),
		.ws-dock-pan.is-active:hover {
			background: var(--ws-browser-dock-btn-active);
			color: var(--ws-ink);
		}
		.ws-stage-close:hover {
			background: var(--ws-control-hover-bg);
			border-color: var(--ws-border-soft);
			color: var(--ws-ink);
		}
		.ws-dark-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-control-hover-bg);
		}
		.ws-clip-close:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
		.ws-state-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
	}

	@media (pointer: coarse) {
		.ws-clip-ta {
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.ws-browser-dock {
			gap: 3px;
			padding: 3px;
		}

		.ws-dock-btn {
			width: 36px;
			height: 36px;
		}
		.ws-dock-btn::after {
			content: '';
			position: absolute;
			inset: -4px -2px;
		}

		.ws-dock-pan {
			height: 36px;
			min-width: 40px;
			padding: 0 10px;
		}
		.ws-dock-pan::after {
			content: '';
			position: absolute;
			inset: -4px -2px;
		}

		.ws-popover {
			top: 10px;
			bottom: auto;
		}

		.ws-clip-pop {
			width: min(340px, calc(100cqw - 20px));
			max-height: calc(100% - 76px);
		}

		.ws-clip-close {
			width: 32px;
			height: 32px;
		}
		.ws-clip-close::after {
			content: '';
			position: absolute;
			inset: -6px;
		}

		.ws-browser-canvas:not(.is-pan) :global(> div) {
			padding: 12px 8px 64px !important;
		}

		.ws-browser-canvas.is-pan :global(> div) {
			padding: 0 !important;
		}

		.ws-browser-canvas:not(.is-pan) :global(canvas) {
			border-radius: var(--ws-radius-sm);
			box-shadow:
				0 0 0 1px var(--ws-border-soft),
				var(--ws-elevated-shadow);
		}

		.ws-clip-ta {
			font-size: 16px;
		}

		.ws-state-btn,
		.ws-dark-btn,
		.ws-clip-send-btn {
			box-sizing: border-box;
			min-height: 44px;
			height: 44px;
			font-size: 13px;
		}
	}
</style>
