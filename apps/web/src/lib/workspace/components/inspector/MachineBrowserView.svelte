<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import type RFBClass from '@novnc/novnc';
	import { untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import { errorText } from '$lib/api/errors';
	import { VIEW_RETRIES, viewEnded } from '$lib/browserView';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import CopyButton from '$lib/hk/CopyButton.svelte';
	import * as api from '$lib/workspace/api';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import { RECONNECT_DELAYS_MS } from '$lib/workspace/reconnect';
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
	const canPopOutBrowser = $derived(
		workspaceHost.capabilities.browserPopout && !workspaceHost.getPopoutTarget()
	);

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
	let viewOnly = $state<boolean>(false);
	let panMode = $state<boolean>(false);
	let full = $state<boolean>(false);
	let waking = $state<boolean>(false);
	let capturing = $state<boolean>(false);
	let bridgeActive = $state<boolean>(false);

	// Explicit clipboard transfer panel (I-1216: never reads or writes watcher clipboard automatically)
	let clipboardOpen = $state<boolean>(false);
	let toSend = $state<string>('');
	let copied = $state<string>('');
	let sentFlash = $state<boolean>(false);
	let unreadCopied = $state<boolean>(false);

	let frameEl: HTMLDivElement | undefined = $state();
	let screenEl: HTMLDivElement | undefined = $state();
	let rfb: RFBClass | undefined;
	let sock: WebSocket | undefined;
	let sentTimer: ReturnType<typeof setTimeout> | undefined;
	let connectAbort: AbortController | undefined;
	let connectSeq = 0;

	function setDragViewport(r: RFBClass, on: boolean): void {
		(r as RFBClass & { dragViewport: boolean }).dragViewport = on;
	}

	function pickVncTuning(mobile: boolean): { qualityLevel: number; compressionLevel: number } {
		const nav = typeof navigator !== 'undefined' ? (navigator as Navigator & { connection?: { saveData?: boolean; effectiveType?: string } }) : undefined;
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
		let streamEnded = false;
		let picture: Element | null = null;

		function onStreamEnd(reason: string | undefined): void {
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
			const mayRetry = hostedStream || phase === 'watching' || tries > 0;
			if (mayRetry && retryLater(seq, targetMachine, tries, hostedStream)) {
				if (phase === 'watching' && !lastPicture) showPicture(picture);
				return;
			}
			dropPicture();
			phase = 'disconnected';
			resumeAction = hostedStream;
			statusNote = hostedStream ? 'The view could not be reached.' : 'Browser disconnected.';
		}

		ws.addEventListener('close', (ev) => {
			if (seq !== connectSeq || ws !== sock) return;
			closeReason = ev.reason;
			if (!rfb) {
				onStreamEnd(ev.reason);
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

		rfb = instance;
		picture = screenEl.lastElementChild;
		const tuning = pickVncTuning(isMobile);
		instance.scaleViewport = !panMode;
		instance.resizeSession = !isMobile && !panMode;
		instance.clipViewport = panMode;
		setDragViewport(instance, panMode);
		instance.qualityLevel = tuning.qualityLevel;
		instance.compressionLevel = tuning.compressionLevel;
		instance.showDotCursor = false;
		instance.focusOnClick = true;
		instance.viewOnly = viewOnly;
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
			onStreamEnd(closeReason);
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
		const next = screenEl?.querySelector<HTMLCanvasElement>(':scope > :not(.ws-browser-still) canvas');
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
		if (rfb) {
			rfb.scaleViewport = !panMode;
			rfb.resizeSession = !isMobile && !panMode;
			rfb.clipViewport = panMode;
			setDragViewport(rfb, panMode);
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
			statusNote = err instanceof Error ? err.message : `Could not ${actionWords.verb.toLowerCase()} machine.`;
		} finally {
			waking = false;
		}
	}

	function toggleControl(): void {
		viewOnly = !viewOnly;
		if (rfb) {
			rfb.viewOnly = viewOnly;
		}
	}

	async function captureCanvasFallback(targetMachine: string): Promise<api.WorkspaceApiError | null | Awaited<ReturnType<typeof api.uploadAttachment>>['attachment']> {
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
			const contextLine = res.url
				? `Looking at ${desc} (${res.url}): `
				: `Looking at ${desc}: `;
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
		if (!toSend || !rfb) return;
		rfb.clipboardPasteFrom(toSend);
		sentFlash = true;
		clearTimeout(sentTimer);
		sentTimer = setTimeout(() => {
			sentFlash = false;
		}, 1200);
	}

	function toggleClipboard(): void {
		clipboardOpen = !clipboardOpen;
		if (clipboardOpen) {
			unreadCopied = false;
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
		if (viewOnly) return;
		if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'v') {
			e.stopPropagation();
		}
	}

	function onPaste(e: ClipboardEvent): void {
		if (viewOnly || !rfb) return;
		const text = e.clipboardData?.getData('text/plain') ?? '';
		if (!text) return;
		e.preventDefault();
		rfb.clipboardPasteFrom(text);
		rfb.sendKey(0xffe3, 'ControlLeft', true);
		rfb.sendKey(0x76, 'KeyV', true);
		rfb.sendKey(0x76, 'KeyV', false);
		rfb.sendKey(0xffe3, 'ControlLeft', false);
	}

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
			rfb.resizeSession = !isMobile && !panMode;
			rfb.scaleViewport = !panMode;
			rfb.clipViewport = panMode;
			setDragViewport(rfb, panMode);
			rfb.qualityLevel = tuning.qualityLevel;
			rfb.compressionLevel = tuning.compressionLevel;
		}
	});
</script>

<svelte:document onfullscreenchange={() => (full = document.fullscreenElement === frameEl)} />

<div class="ws-browser-root" bind:this={frameEl}>
	<header class="ws-browser-header">
		<div class="ws-browser-head-left">
			{#if !isMobile}
				<h2 class="ws-browser-title">Browser</h2>
			{:else if !isUnavailable && browserAvailable !== false}
				<button
					type="button"
					class="ws-control-pill ws-interactive"
					class:is-controlling={!viewOnly}
					aria-pressed={!viewOnly}
					title={viewOnly ? 'Take control of the machine browser' : 'Release control to view-only'}
					onclick={toggleControl}
				>
					<span class="ws-control-dot" aria-hidden="true"></span>
					<span class="ws-control-text">{viewOnly ? 'Take control' : 'Controlling'}</span>
				</button>
			{/if}
			{#if bridgeActive && !isUnavailable}
				<span
					class="ws-bridge-badge"
					title="Connected to laptop Chrome via browser bridge"
				>
					Bridge
				</span>
			{/if}
		</div>

		<div class="ws-browser-actions">
			{#if !isUnavailable && browserAvailable !== false}
				{#if !isMobile}
					<button
						type="button"
						class="ws-control-pill ws-interactive"
						class:is-controlling={!viewOnly}
						aria-pressed={!viewOnly}
						title={viewOnly
							? 'Take control of the machine browser'
							: 'Release control to view-only'}
						onclick={toggleControl}
					>
						<span class="ws-control-dot" aria-hidden="true"></span>
						<span>{isMobile ? (viewOnly ? 'Control' : 'Active') : viewOnly ? 'Take control' : "You're controlling"}</span>
					</button>
				{/if}

				{#if isMobile && phase === 'watching'}
					<button
						type="button"
						class="ws-pan-btn ws-interactive"
						class:is-open={panMode}
						aria-pressed={panMode}
						title={panMode ? 'Fit full browser to screen' : 'Zoom 1:1 and drag to pan'}
						onclick={togglePan}
					>
						<span>{panMode ? 'Fit' : '1:1'}</span>
					</button>
				{/if}

				{#if phase === 'watching'}
					<button
						type="button"
						class="ws-ask-btn ws-interactive"
						disabled={capturing}
						aria-busy={capturing}
						title="Capture screenshot and ask agent"
						onclick={() => void askAgentAboutBrowser()}
					>
						{#if capturing}
							<WorkMark />
							<span>Capturing…</span>
						{:else}
							<Icons name="camera" size={13} />
							<span>Ask agent</span>
						{/if}
					</button>
				{/if}

				<div class="ws-clip-anchor">
					<button
						type="button"
						class="ws-btext-btn ws-interactive"
						class:is-open={clipboardOpen}
						aria-expanded={clipboardOpen}
						aria-label="Clipboard"
						onclick={toggleClipboard}
						title="Transfer clipboard text explicitly"
					>
						<Icons name="clipboard" size={isMobile ? 16 : 14} />
						<span class="ws-clip-btn-label">Clipboard</span>
						{#if unreadCopied}
							<span class="ws-clip-dot" aria-label="Copied text available"></span>
						{/if}
					</button>

					{#if clipboardOpen}
						<div
							class="ws-popover ws-clip-pop"
							role="dialog"
							tabindex="-1"
							aria-label="Machine clipboard"
							onkeydown={(e) => {
								if (e.key === 'Escape') {
									e.stopPropagation();
									clipboardOpen = false;
								}
							}}
						>
							<div class="ws-clip-sec">
								<div class="ws-clip-head">
									<label class="ws-clip-label" for="ws-browser-send-clip">
										Send to machine
									</label>
									<button
										type="button"
										class="ws-clip-close"
										aria-label="Close clipboard"
										onclick={() => (clipboardOpen = false)}
									>
										×
									</button>
								</div>
								<textarea
									id="ws-browser-send-clip"
									class="ws-clip-ta"
									rows="2"
									bind:value={toSend}
									placeholder="Paste text to send to machine clipboard..."
								></textarea>
								<div class="ws-clip-foot">
									<button
										type="button"
										class="ws-clip-send-btn ws-interactive"
										disabled={!toSend || phase !== 'watching'}
										onclick={sendClipboardToMachine}
									>
										{sentFlash ? 'Sent' : 'Send to machine'}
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
				</div>

				<button
					type="button"
					class="ws-bicon ws-interactive"
					title="Reload browser stream"
					aria-label="Reload browser stream"
					onclick={() => {
						void connect(machine, 0, true);
					}}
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

				{#if canPopOutBrowser && machine}
					<button
						type="button"
						class="ws-bicon ws-interactive"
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
						class="ws-bicon ws-interactive"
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
			{/if}

			{#if onToggleFullWidth && !isMobile}
				<button
					type="button"
					class="ws-bicon ws-interactive"
					class:is-active={fullWidth}
					aria-pressed={fullWidth}
					onclick={onToggleFullWidth}
					title={fullWidth ? 'Restore split view (Esc)' : 'Expand panel width'}
					aria-label={fullWidth ? 'Restore split view' : 'Expand panel width'}
				>
					<Icons name={fullWidth ? 'split' : 'panel-expand'} size={14} />
				</button>
			{/if}

			{#if onClose}
				<button
					type="button"
					class="ws-bicon ws-interactive"
					onclick={onClose}
					title="Close panel (Esc)"
					aria-label="Close panel"
				>
					<Icons name="x" size={14} />
				</button>
			{/if}
		</div>
	</header>

	<div
		class="ws-browser-stage"
		onkeydowncapture={onKeydownCapture}
		onpaste={onPaste}
	>
		<div class="ws-browser-canvas" bind:this={screenEl}></div>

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
	</div>
</div>

<style>
	.ws-browser-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		height: 100%;
		min-height: 0;
		width: 100%;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	/* Continuous 48px header rail */
	.ws-browser-header {
		position: relative;
		z-index: 6;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		flex: none;
		padding: 0 12px;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--ws-border-strong);
	}

	.ws-browser-head-left {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ws-browser-title {
		margin: 0;
		font-size: 14px;
		font-weight: 600;
		color: var(--hk-text);
		white-space: nowrap;
	}

	.ws-bridge-badge {
		display: inline-flex;
		align-items: center;
		height: 22px;
		padding: 0 7px;
		border-radius: 6px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: 11px;
		font-weight: 600;
		flex: none;
	}

	.ws-browser-actions {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.ws-control-pill {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 28px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-control-pill.is-controlling {
		border-color: transparent;
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
	}

	.ws-control-dot {
		width: 7px;
		height: 7px;
		border-radius: 999px;
		background: var(--ws-ink-3);
		flex: none;
	}

	.ws-control-pill.is-controlling .ws-control-dot {
		background: var(--ws-ink);
	}

	.ws-clip-anchor {
		position: relative;
		flex: none;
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
	.ws-ask-btn:disabled {
		opacity: 0.7;
		cursor: progress;
	}

	.ws-btext-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 10px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-btext-btn.is-open {
		color: var(--ws-ink);
		background: var(--hk-hover);
		border-color: var(--ws-border-soft);
	}

	.ws-clip-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--ws-ink);
	}

	.ws-bicon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--ws-btn-icon-size, 32px);
		height: var(--ws-btn-icon-size, 32px);
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.ws-bicon.is-active {
		background: var(--ws-elevated-bg);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}

	.ws-popover {
		position: absolute;
		top: calc(100% + 6px);
		z-index: 30;
		background: var(--ws-pop-bg);
		border: 1px solid var(--hk-border);
		border-radius: 10px;
		box-shadow: var(--hk-shadow-pop);
	}

	.ws-clip-pop {
		right: 0;
		width: min(300px, calc(100vw - 24px));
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
		border-top: 1px solid var(--hk-hairline);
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
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		font-size: 16px;
		cursor: pointer;
	}

	.ws-clip-ta {
		width: 100%;
		box-sizing: border-box;
		padding: 8px 10px;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: var(--ws-control-bg);
		color: var(--hk-text);
		font-family: var(--hk-font-mono);
		font-size: 12px;
		line-height: 1.45;
		resize: vertical;
	}

	.ws-clip-foot {
		display: flex;
		justify-content: flex-end;
	}

	.ws-clip-send-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 12px;
		border: 1px solid var(--hk-invert-bg);
		border-radius: 6px;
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
		border-radius: 6px;
		background: var(--hk-surface-2);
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

	.ws-browser-canvas :global(canvas) {
		max-width: 100% !important;
		max-height: 100% !important;
		object-fit: contain;
		box-shadow: 0 0 0 1px var(--ws-border-soft);
	}

	.ws-browser-canvas :global(> .ws-browser-still) {
		position: absolute;
		inset: 0;
		z-index: 1;
		pointer-events: none;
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
		border-radius: 10px;
		background: var(--ws-panel-card-bg);
		text-align: center;
	}

	.ws-state-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		border-radius: 999px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		margin-bottom: 2px;
	}

	.ws-state-dot {
		width: 10px;
		height: 10px;
		border-radius: 999px;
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

	@media (hover: hover) and (pointer: fine) {
		.ws-control-pill:hover {
			background: var(--ws-control-hover-bg);
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
		.ws-ask-btn:hover:not(:disabled),
		.ws-dark-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-control-hover-bg);
		}
		.ws-btext-btn:hover {
			color: var(--ws-ink);
			background: var(--hk-hover);
			border-color: var(--ws-border-soft);
		}
		.ws-bicon:hover,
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
		.ws-browser-header {
			min-height: 44px;
			height: 44px;
			padding: 0 16px;
			gap: 6px;
		}

		.ws-browser-head-left {
			flex: 0 1 auto;
		}

		.ws-browser-actions {
			gap: 6px;
		}

		.ws-control-pill {
			position: relative;
			box-sizing: border-box;
			min-width: 32px;
			min-height: 32px;
			height: 32px;
			padding: 0 10px;
			border: 1px solid var(--ws-border-strong);
			background: var(--ws-elevated-bg);
			font-size: 12px;
		}
		.ws-control-pill::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}

		.ws-btext-btn {
			position: relative;
			box-sizing: border-box;
			min-width: 32px;
			min-height: 32px;
			height: 32px;
			padding: 0 8px;
			border: 1px solid var(--ws-border-strong);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink-2);
			font-size: 12px;
		}
		.ws-btext-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}

		.ws-pan-btn {
			position: relative;
			display: inline-flex;
			align-items: center;
			justify-content: center;
			box-sizing: border-box;
			min-width: 32px;
			min-height: 32px;
			height: 32px;
			padding: 0 8px;
			flex: none;
			border: 1px solid var(--ws-border-strong);
			border-radius: var(--ws-radius-btn-sm, 6px);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink-2);
			font: inherit;
			font-size: 12px;
			font-weight: 500;
			white-space: nowrap;
			cursor: pointer;
		}
		.ws-pan-btn.is-open {
			color: var(--ws-ink);
			background: var(--hk-hover);
			border-color: var(--ws-border-strong);
		}
		.ws-pan-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}

		.ws-ask-btn {
			position: relative;
			box-sizing: border-box;
			min-width: 32px;
			min-height: 32px;
			height: 32px;
			padding: 0 10px;
			border: 1px solid var(--ws-border-strong);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink);
			font-size: 12px;
		}
		.ws-ask-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}

		.ws-bicon,
		.ws-clip-close {
			position: relative;
			box-sizing: border-box;
			min-width: 32px;
			min-height: 32px;
			width: 32px;
			height: 32px;
			border: 1px solid var(--ws-border-strong);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink-2);
		}
		.ws-clip-close {
			background: var(--ws-control-bg);
		}
		.ws-bicon::after,
		.ws-clip-close::after {
			content: '';
			position: absolute;
			inset: -6px;
		}

		.ws-browser-canvas :global(> div) {
			padding: 12px 8px !important;
		}

		.ws-browser-canvas :global(canvas) {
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

	@media (max-width: 479.98px) {
		.ws-browser-actions {
			gap: 4px;
		}
		.ws-control-pill {
			padding: 0 10px;
		}
		.ws-clip-btn-label {
			display: none;
		}
		.ws-btext-btn {
			width: 34px;
			padding: 0;
		}
	}
</style>
