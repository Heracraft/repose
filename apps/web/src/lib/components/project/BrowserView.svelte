<!--
  The machine's browser, watched from the dashboard (DECISIONS I-1216).
  noVNC is drawn here, on the dashboard's own origin: the guest's viewer
  page cannot be framed, since no repose page is (`frame-ancestors:
  none`, svelte.config.js), and the stream is a WebSocket to the api,
  which pipes it to the edge's relay and the guest's SSH.

  The stream arrives past the RFB SecurityResult: the relay holds the
  guest's per-boot password for one handshake and offers this page
  security type None, so nothing here has a credential to send.

  The RFB cut-text channel is carried in both directions, but only on a
  click, and it never touches the watcher's own clipboard on its own
  (I-1216). Text reaches the machine three ways, each the watcher's own
  act: Paste reads their clipboard inside that one click and pastes it
  where the machine's cursor is (I-2618), their Ctrl+V / Cmd+V on the
  view does the same, and Send in the box beside Paste hands over what
  they typed there. A browser that refuses the read opens the box. What
  the machine copied sits in the page until the watcher presses Copy.
  Both are tenant text, so neither is ever logged or kept
  (docs/features/browser.md, docs/ops/OBSERVABILITY.md).

  Every connect, including a reconnect, goes through the authenticated
  mint, because the mint is the only place a frozen machine wakes. So a
  close the api explains as idle, four hours or 2 GB is not reconnected
  to: it offers Resume view, one click, one mint.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import CopyButton from '$lib/hk/CopyButton.svelte';
	import type RFBClass from '@novnc/novnc';
	import { mintBrowserView, viewStreamUrl } from '$lib/api/client';
	import { errorText } from '$lib/api/errors';
	import { VIEW_RETRIES, viewEnded } from '$lib/browserView';
	import { stabilizeNoVncRemoteResize } from '$lib/novncResize';
	import type { Project } from '$lib/api/types';
	import { restTier, wakeWords } from '$lib/frozen';

	/** The socket a connect opens, so a test can close one without a server. */
	type SocketOpener = (url: string) => WebSocket;

	let {
		project,
		openSocket = (url: string) => new WebSocket(url)
	}: { project: Project; openSocket?: SocketOpener } = $props();

	/** connecting: a mint or a handshake is in flight. watching: frames. */
	type Phase = 'connecting' | 'watching' | 'stopped';
	let phase = $state<Phase>('connecting');
	/** Why it stopped, in one line; undefined while frames are coming. */
	let note = $state<string | undefined>(undefined);
	/** The mint in flight is waking a frozen machine, which takes seconds. */
	let waking = $state(false);

	let frame: HTMLDivElement | undefined;
	let screen: HTMLDivElement | undefined;
	let rfb: RFBClass | undefined;
	let sock: WebSocket | undefined;
	/** The close frame's reason word, read before noVNC sees the close. */
	let reason: string | undefined;
	let retries = 0;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let dropped = false;
	/** A stream is up, so its end is still to be answered, once. */
	let live = false;

	/** Clipboard popover state: neither half is logged, and `copied` is only
	    ever filled by the machine's own cut-text. */
	const clipId = $props.id();
	let clipOpen = $state(false);
	let clipWrap: HTMLDivElement | undefined = $state();
	let pasteInput: HTMLTextAreaElement | undefined = $state();
	let toSend = $state('');
	let copied = $state('');
	let sent = $state(false);
	let sentTimer: ReturnType<typeof setTimeout> | undefined;
	/** Paste's own sent state, and a read of the watcher's clipboard still out. */
	let pasted = $state(false);
	let pastedTimer: ReturnType<typeof setTimeout> | undefined;
	let reading = false;

	let full = $state(false);
	/** On narrow screens, switch between fit-to-width (default, zero crop) and
	    1:1 drag-pan so touch users can read and tap small controls. */
	let panMode = $state(false);
	let stageW = $state(0);
	let fbW = $state(0);
	let fbH = $state(0);

	let fbAspect = $derived(fbW > 0 && fbH > 0 ? `${fbW} / ${fbH}` : '16 / 10');
	let canPan = $derived(stageW > 0 && fbW > 0 && (fbW > stageW + 60 || panMode));

	function readCanvasSize() {
		const canvas = screen?.querySelector('canvas');
		if (canvas && canvas.width > 0 && canvas.height > 0) {
			fbW = canvas.width;
			fbH = canvas.height;
		}
	}

	function setDragViewport(r: RFBClass, on: boolean) {
		(r as RFBClass & { dragViewport: boolean }).dragViewport = on;
	}

	/** Keep noVNC's scaling and remote resize aligned with the container's true
	    size so the remote screen fills the stage cleanly and is never cropped. */
	function syncViewport() {
		if (!screen) return;
		const rect = screen.getBoundingClientRect();
		stageW = Math.round(rect.width);
		readCanvasSize();
		if (!rfb) return;
		// Only ask Xvnc to change desktop dimensions on desktop-sized stages:
		// resizing a remote Chromium desktop down to a phone width crops the page.
		const desktopStage = rect.width >= 900 && rect.height >= 480;
		rfb.resizeSession = desktopStage && !panMode;
		rfb.scaleViewport = !panMode;
		rfb.clipViewport = panMode;
		setDragViewport(rfb, panMode);
	}

	function togglePan() {
		panMode = !panMode;
		requestAnimationFrame(() => syncViewport());
	}

	function openClip() {
		clipOpen = true;
		requestAnimationFrame(() => pasteInput?.focus());
	}
	function toggleClip() {
		if (clipOpen) clipOpen = false;
		else openClip();
	}

	/**
	 * Paste: one click reads the watcher's clipboard and pastes it on the
	 * machine, as their Ctrl+V on the view does (I-2618). The read happens
	 * inside the click and nowhere else. A browser that refuses it (no
	 * permission, no clipboard API, an insecure page) or a clipboard with
	 * no text opens the box with the cursor in it, so the button is never
	 * a dead end. A second click while a read is out is dropped, and a read
	 * that answers after the view dropped or reconnected goes nowhere.
	 */
	async function pasteClipboard() {
		const r = rfb;
		if (!r || reading) return;
		reading = true;
		let text = '';
		try {
			text = (await navigator.clipboard?.readText?.()) ?? '';
		} catch {
			text = '';
		} finally {
			reading = false;
		}
		if (dropped || r !== rfb) return;
		if (!text) {
			openClip();
			return;
		}
		clipOpen = false;
		pasteToMachine(text);
		pressPaste(r);
		// The next key belongs to the machine.
		r.focus();
		pasted = true;
		clearTimeout(pastedTimer);
		pastedTimer = setTimeout(() => (pasted = false), 1200);
	}

	/** Ctrl+V on the machine, after its clipboard has the text. */
	function pressPaste(r: RFBClass) {
		r.sendKey(0xffe3, 'ControlLeft', true);
		r.sendKey(0x76, 'KeyV', true);
		r.sendKey(0x76, 'KeyV', false);
		r.sendKey(0xffe3, 'ControlLeft', false);
	}

	function teardown() {
		clearTimeout(timer);
		timer = undefined;
		live = false;
		clearTimeout(sentTimer);
		sent = false;
		clearTimeout(pastedTimer);
		pasted = false;
		// A read still out answers to a view that is gone, and is dropped.
		reading = false;
		clipOpen = false;
		rfb?.disconnect();
		rfb = undefined;
		sock = undefined;
	}

	function send() {
		if (!toSend || !rfb) return;
		pasteToMachine(toSend);
		sent = true;
		clearTimeout(sentTimer);
		sentTimer = setTimeout(() => (sent = false), 1200);
	}

	function onPasteKey(e: KeyboardEvent) {
		if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
			e.preventDefault();
			send();
		}
	}

	/** The one way text reaches the machine's clipboard: Paste, Send, or
	 * the watcher's own paste on the view. */
	function pasteToMachine(text: string) {
		rfb?.clipboardPasteFrom(text);
	}

	async function toggleFull() {
		if (document.fullscreenElement) await document.exitFullscreen();
		else await frame?.requestFullscreen();
	}

	/**
	 * Ctrl+V or Cmd+V on the view pastes what the watcher pasted (ENG-241).
	 * Held back from noVNC until the text is in the machine's clipboard, then
	 * Ctrl+V is sent there. Ignored while typing inside the clipboard popover.
	 */
	function onKeydownCapture(e: KeyboardEvent) {
		if (clipWrap && clipWrap.contains(e.target as Node)) return;
		if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'v') {
			e.stopPropagation();
		}
	}
	function onPaste(e: ClipboardEvent) {
		if (clipWrap && clipWrap.contains(e.target as Node)) return;
		const text = e.clipboardData?.getData('text/plain') ?? '';
		if (!text || !rfb) return;
		e.preventDefault();
		pasteToMachine(text);
		pressPaste(rfb);
	}

	function stop(line: string) {
		teardown();
		phase = 'stopped';
		note = line;
	}

	function ended(reason: string | undefined) {
		if (dropped || !live) return;
		live = false;
		const end = viewEnded(reason);
		if (!end.retry) {
			stop(end.note ?? 'The view stopped.');
			return;
		}
		const wait = VIEW_RETRIES[retries];
		if (wait === undefined) {
			stop('The view could not be reached.');
			return;
		}
		retries += 1;
		teardown();
		phase = 'connecting';
		note = undefined;
		timer = setTimeout(() => void connect(), wait);
	}

	async function connect() {
		if (dropped) return;
		teardown();
		phase = 'connecting';
		note = undefined;
		reason = undefined;

		waking = !!project.resting;
		let RFB: typeof RFBClass;
		let ticket;
		try {
			const [novncMod, minted] = await Promise.all([
				import('@novnc/novnc'),
				mintBrowserView(project.id)
			]);
			RFB = novncMod.default;
			ticket = minted;
		} catch (err) {
			stop(errorText(err, 'The view could not be opened.'));
			return;
		} finally {
			waking = false;
		}
		if (dropped) return;
		if (ticket.resting) {
			stop(`${project.slug} is ${restTier(project) ?? 'paused'}, so its screen is off.`);
			return;
		}
		const url = viewStreamUrl(ticket.stream_path);
		if (!url) {
			stop('The view could not be opened.');
			return;
		}

		const ws = openSocket(url);
		sock = ws;
		live = true;
		ws.addEventListener('close', (e: CloseEvent) => {
			if (ws !== sock) return;
			reason = e.reason;
			if (!rfb) ended(e.reason);
		});

		let r;
		try {
			r = new RFB(screen!, ws, { credentials: {}, shared: true });
		} catch {
			ended(reason);
			return;
		}
		stabilizeNoVncRemoteResize(r);
		rfb = r;
		const rect = screen?.getBoundingClientRect();
		const desktopStage = (rect?.width ?? 0) >= 900 && (rect?.height ?? 0) >= 480;
		r.scaleViewport = !panMode;
		r.resizeSession = desktopStage && !panMode;
		r.clipViewport = panMode;
		setDragViewport(r, panMode);
		r.qualityLevel = desktopStage ? 9 : 5;
		r.compressionLevel = desktopStage ? 1 : 6;
		r.showDotCursor = false;
		r.focusOnClick = true;
		// The room round a screen that does not fill the pane is the pane's
		// own surface, never a dark seam on a light page.
		r.background = 'transparent';
		r.addEventListener('connect', () => {
			retries = 0;
			phase = 'watching';
			note = undefined;
			requestAnimationFrame(() => syncViewport());
		});
		r.addEventListener('clipboard', (e: CustomEvent<{ text: string }>) => {
			if (dropped || r !== rfb) return;
			copied = e.detail.text;
		});
		r.addEventListener('disconnect', () => {
			if (dropped || r !== rfb) return;
			rfb = undefined;
			ended(reason);
		});
	}

	onMount(() => {
		void connect();
		let ro: ResizeObserver | undefined;
		let mo: MutationObserver | undefined;
		if (screen && typeof ResizeObserver !== 'undefined') {
			ro = new ResizeObserver(() => syncViewport());
			ro.observe(screen);
		}
		if (screen && typeof MutationObserver !== 'undefined') {
			mo = new MutationObserver(() => readCanvasSize());
			mo.observe(screen, {
				childList: true,
				subtree: true,
				attributes: true,
				attributeFilter: ['width', 'height']
			});
		}
		return () => {
			dropped = true;
			ro?.disconnect();
			mo?.disconnect();
			teardown();
		};
	});
</script>

<svelte:document
	onfullscreenchange={() => {
		full = document.fullscreenElement === frame;
		requestAnimationFrame(() => syncViewport());
	}}
/>

<svelte:window
	onpointerdown={(e) => {
		if (clipOpen && clipWrap && !clipWrap.contains(e.target as Node)) clipOpen = false;
	}}
	onkeydown={(e) => {
		if (clipOpen && e.key === 'Escape') clipOpen = false;
	}}
/>

<section class="hk-section" aria-labelledby="browser-title">
	<h2 id="browser-title" class="hk-sr">Browser</h2>
	<!-- No card: a line of state and tools, as a section head is, and the
	     screen under it on a hairline. The line keeps its height while
	     nothing is live, so the screen never moves when the picture comes. -->
	<div
		class="stage"
		class:stage--pan={panMode}
		style:--fb-aspect={fbAspect}
		bind:this={frame}
		onkeydowncapture={onKeydownCapture}
		onpaste={onPaste}
		data-testid="view-frame"
	>
		<div class="bar">
			{#if phase === 'watching'}
				<div class="bar-left">
					{#if copied && !clipOpen}
						<div class="copied-pill">
							<span class="copied-tag">Copied</span>
							<output class="copied-text" data-testid="view-copied">{copied}</output>
							<CopyButton text={() => copied} size="sm" ariaLabel="Copy what the machine copied" />
						</div>
					{/if}
				</div>

				<div class="bar-actions">
					{#if canPan}
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm"
							aria-pressed={panMode}
							title={panMode ? 'Fit the screen to the page' : 'Show the screen at its own size'}
							onclick={togglePan}>{panMode ? 'Fit' : '1:1'}</button
						>
					{/if}

					<!-- Two ways in, one control: Paste sends the watcher's clipboard
					     in one click, and the arrow joined to it opens the box to
					     type or paste text and Send it. -->
					<div class="clip-wrap" bind:this={clipWrap}>
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm paste-now"
							data-testid="view-paste-now"
							onclick={() => void pasteClipboard()}
							><span class="swap"
								><span aria-hidden={pasted}>Paste</span><span aria-hidden={!pasted}>Pasted</span></span
							></button
						>
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm paste-box"
							aria-label="Type text to paste"
							title="Type text to paste"
							aria-expanded={clipOpen}
							aria-controls={clipId}
							data-testid="view-paste-box"
							onclick={toggleClip}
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
								<path d="M4 6l4 4 4-4" />
							</svg>
							{#if copied}<span class="clip-dot" aria-hidden="true"></span>{/if}
						</button>

						{#if clipOpen}
							<div id={clipId} class="clip-pop" role="region" aria-label="Clipboard">
								<div class="clip-group">
									<label class="hk-field-label" for="view-paste">Paste into {project.slug}</label>
									<textarea
										id="view-paste"
										bind:this={pasteInput}
										class="hk-textarea clipfield"
										rows="3"
										bind:value={toSend}
										onkeydown={onPasteKey}
										data-testid="view-paste"
									></textarea>
									<div class="clip-foot">
										<button
											type="button"
											class="hk-btn hk-btn-sm"
											aria-disabled={toSend ? undefined : 'true'}
											onclick={send}>{sent ? 'Sent' : 'Send'}</button
										>
									</div>
								</div>

								{#if copied}
									<div class="clip-group clip-group--copied">
										<div class="clip-copied-head">
											<span class="hk-field-label" id="view-copied-label"
												>Copied on {project.slug}</span
											>
											<CopyButton
												text={() => copied}
												size="sm"
												ariaLabel="Copy what the machine copied"
											/>
										</div>
										<output
											class="clipout"
											aria-labelledby="view-copied-label"
											data-testid="view-copied">{copied}</output
										>
									</div>
								{/if}
							</div>
						{/if}
					</div>

					<button
						type="button"
						class="hk-btn-ghost hk-btn-sm bar-icon"
						aria-label={full ? 'Exit full screen' : 'Full screen'}
						title={full ? 'Exit full screen' : 'Full screen'}
						onclick={() => void toggleFull()}
					>
						<svg
							viewBox="0 0 16 16"
							width="15"
							height="15"
							fill="none"
							stroke="currentColor"
							stroke-width="1.5"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							{#if full}
								<path d="M6 2.5V6H2.5M10 2.5V6h3.5M10 13.5V10h3.5M6 13.5V10H2.5" />
							{:else}
								<path d="M2.5 6V2.5H6M10 2.5h3.5V6M13.5 10v3.5H10M6 13.5H2.5V10" />
							{/if}
						</svg>
					</button>
				</div>
			{/if}
		</div>

		<div class="viewport">
			<!-- noVNC adds its canvas here and scales it to this box. -->
			<div class="screen" bind:this={screen} data-testid="view-screen"></div>
			{#if phase !== 'watching'}
				<div class="over">
					<p class="line" role="status">
						{phase === 'connecting'
							? waking
								? `${wakeWords(restTier(project)).doing} ${project.slug}…`
								: 'Connecting…'
							: note}
					</p>
					{#if phase === 'stopped'}
						<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={() => void connect()}
							>Resume view</button
						>
					{/if}
				</div>
			{/if}
		</div>
	</div>
</section>

<style>
	.stage {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: var(--hk-head-gap);
	}
	/* Full screen: the tools keep a strip over the picture, on the page's
	   own ground. */
	.stage:fullscreen {
		gap: 0;
		width: 100vw;
		height: 100vh;
		background: var(--hk-bg);
	}

	/* The tools' line: 30px, a section head's height. */
	.bar {
		position: relative;
		z-index: 5;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s3);
		min-height: 1.875rem;
	}
	.stage:fullscreen .bar {
		padding: var(--hk-s2) var(--hk-s4);
		border-bottom: 1px solid var(--hk-hairline);
	}
	.bar-left {
		display: flex;
		align-items: center;
		gap: var(--hk-s3);
		min-width: 0;
		flex: 1 1 auto;
	}
	.copied-pill {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		min-width: 0;
		max-width: 24rem;
	}
	.copied-tag {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
	.copied-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: var(--hk-text);
	}

	/* The last ghost's icon ends on the screen's edge. */
	.bar-actions {
		display: flex;
		align-items: center;
		gap: 0.125rem;
		flex: none;
		margin-right: -0.4375rem;
	}
	.stage:fullscreen .bar-actions {
		margin-right: 0;
	}
	.bar-icon {
		width: 1.875rem;
		padding: 0;
	}

	/* Paste and the arrow that opens its box are one control: two ghosts
	   with nothing between them. */
	.clip-wrap {
		position: relative;
		display: flex;
		align-items: center;
	}
	.paste-now {
		padding-right: 0.25rem;
	}
	.paste-box {
		position: relative;
		width: 1.375rem;
		padding: 0;
	}
	/* Both words take one box, so the tools beside Paste never move when it
	   says Pasted. */
	.swap {
		display: inline-grid;
	}
	/* The spare room sits before the word, so Paste stays beside its arrow. */
	.swap > span {
		grid-area: 1 / 1;
		text-align: right;
	}
	.swap > span[aria-hidden='true'] {
		visibility: hidden;
	}
	/* The machine copied something: its text is in the box. */
	.clip-dot {
		position: absolute;
		top: 0.3125rem;
		right: 0.125rem;
		width: 5px;
		height: 5px;
		border-radius: var(--hk-radius-pill);
		background: var(--hk-accent);
	}
	.clip-pop {
		position: absolute;
		top: calc(100% + var(--hk-s2));
		right: 0;
		z-index: 30;
		display: flex;
		flex-direction: column;
		gap: var(--hk-s3);
		width: 21rem;
		max-width: calc(100vw - 2rem);
		padding: var(--hk-s3);
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
		background: var(--hk-surface);
		color: var(--hk-text);
		box-shadow: var(--hk-shadow-pop);
	}
	.clip-group {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
	}
	.clip-group--copied {
		padding-top: var(--hk-s3);
		border-top: 1px solid var(--hk-hairline);
	}
	.clip-copied-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s2);
	}
	.clipfield {
		width: 100%;
		min-width: 0;
		resize: vertical;
		font-size: 0.8125rem;
	}
	.clip-foot {
		display: flex;
		justify-content: flex-end;
	}
	.clipout {
		display: block;
		max-height: 6.5rem;
		overflow-y: auto;
		padding: 0.4375rem 0.5625rem;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface-2);
		color: var(--hk-text);
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		line-height: 1.25rem;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	/* The screen: a hairline and a screen's small corners. It takes what
	   the window leaves under the page's head; on a desktop the machine's
	   screen is resized to this box, so the whole of it shows. */
	.viewport {
		position: relative;
		width: 100%;
		height: clamp(24rem, calc(100dvh - 18.5rem), 54rem);
		overflow: hidden;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface-2);
	}
	.stage:fullscreen .viewport {
		flex: 1 1 auto;
		height: auto;
		border: 0;
		border-radius: 0;
	}
	.screen {
		position: absolute;
		inset: 0;
	}

	.over {
		position: relative;
		z-index: 1;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: var(--hk-s3);
		height: 100%;
		padding: var(--hk-s6);
		text-align: center;
	}
	.line {
		margin: 0;
		max-width: 28rem;
		font-size: 0.875rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}

	/* A phone: the screen runs edge to edge, as tall as its own shape
	   makes it; 1:1 trades that for a taller pane you drag around in. */
	@media (max-width: 639.98px) {
		.viewport {
			width: auto;
			height: auto;
			aspect-ratio: var(--fb-aspect, 16 / 10);
			min-height: 14rem;
			max-height: 58dvh;
			margin-inline: calc(-1 * var(--hk-page-x));
			border-inline: 0;
			border-radius: 0;
		}
		.stage--pan .viewport {
			aspect-ratio: auto;
			height: clamp(20rem, 60dvh, 32rem);
			max-height: none;
		}
		.stage:fullscreen .viewport {
			margin-inline: 0;
			max-height: none;
			aspect-ratio: auto;
		}
		.copied-tag {
			display: none;
		}
		.copied-pill {
			max-width: 9rem;
		}
		/* The box hangs from the bar, margin to margin: hung from Paste it
		   ran off the screen's left edge. */
		.clip-wrap {
			position: static;
		}
		.clip-pop {
			left: 0;
			right: 0;
			width: auto;
			max-width: none;
		}
	}
	@media (forced-colors: active) {
		.bar-actions {
			margin-right: 0;
		}
	}
</style>
