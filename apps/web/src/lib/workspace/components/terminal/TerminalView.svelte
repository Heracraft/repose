<script lang="ts">
	import type { FitAddon as FitAddonClass } from '@xterm/addon-fit';
	import type { ITheme, Terminal as TerminalClass } from '@xterm/xterm';
	import { untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { theme } from '$lib/theme.svelte';
	import * as api from '$lib/workspace/api';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import type { TerminalWindow } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	type SocketState = 'idle' | 'connecting' | 'connected' | 'disconnected';

	const DARK_TERM_THEME: ITheme = {
		background: '#0E0E11',
		foreground: '#E8E8E4',
		cursor: '#E8E8E4',
		cursorAccent: '#0E0E11',
		selectionBackground: 'rgba(255, 255, 255, 0.14)',
		selectionInactiveBackground: 'rgba(255, 255, 255, 0.08)',
		black: '#1C1C21',
		red: '#D97B73',
		green: '#82B89A',
		yellow: '#D6B372',
		blue: '#7DA4D4',
		magenta: '#B49ACA',
		cyan: '#7AB3B8',
		white: '#D4D4CE',
		brightBlack: '#6E6E78',
		brightRed: '#E69A93',
		brightGreen: '#A3CEB6',
		brightYellow: '#E5CA94',
		brightBlue: '#A0BEE3',
		brightMagenta: '#CBB6DC',
		brightCyan: '#9CCACC',
		brightWhite: '#F4F4F0'
	};

	const LIGHT_TERM_THEME: ITheme = {
		background: '#FAF9F6',
		foreground: '#191918',
		cursor: '#191918',
		cursorAccent: '#FAF9F6',
		selectionBackground: 'rgba(24, 24, 22, 0.12)',
		selectionInactiveBackground: 'rgba(24, 24, 22, 0.07)',
		black: '#191918',
		red: '#A63A32',
		green: '#2D6A4F',
		yellow: '#8C6218',
		blue: '#2D5A88',
		magenta: '#70477A',
		cyan: '#2A6B70',
		white: '#5C5A55',
		brightBlack: '#78756E',
		brightRed: '#BD463D',
		brightGreen: '#377D5E',
		brightYellow: '#A1721F',
		brightBlue: '#3A6B9E',
		brightMagenta: '#84558F',
		brightCyan: '#347D82',
		brightWhite: '#2B2A28'
	};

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
	const machineName = $derived(activeMachine?.name || machine || 'Machine');
	const isFrozen = $derived(activeMachine?.resting?.tier === 'frozen');
	const isPaused = $derived(activeMachine?.resting?.tier === 'paused');
	const isStopped = $derived(activeMachine?.state === 'stopped');
	const words = $derived(machineWakeWords(activeMachine));
	const isUnavailable = $derived(isFrozen || isPaused || isStopped);
	const terminals = $derived(workspaceStore.terminals);
	const termTheme = $derived<ITheme>(
		theme.resolved === 'dark' ? DARK_TERM_THEME : LIGHT_TERM_THEME
	);

	const tabLabels = $derived.by<Record<string, string>>(() => {
		const byBase: Record<string, { win: TerminalWindow; tail: string }[]> = {};
		for (const win of terminals) {
			const base = (win.name || 'shell').trim();
			const tail = win.cwd ? (win.cwd.replace(/\/+$/, '').split('/').pop() ?? '') : '';
			if (!byBase[base]) byBase[base] = [];
			byBase[base].push({ win, tail });
		}

		const labels: Record<string, string> = {};
		for (const [base, entries] of Object.entries(byBase)) {
			if (entries.length === 1) {
				labels[entries[0].win.id] = base;
				continue;
			}

			const distinctTails = new Set(entries.map((e) => e.tail));
			if (distinctTails.size === 1) {
				entries.forEach((entry, idx) => {
					labels[entry.win.id] = `${base} ${idx + 1}`;
				});
				continue;
			}

			const tailCounts: Record<string, number> = {};
			for (const entry of entries) {
				tailCounts[entry.tail] = (tailCounts[entry.tail] ?? 0) + 1;
			}
			const tailSeen: Record<string, number> = {};
			for (const entry of entries) {
				const showTail = Boolean(entry.tail && entry.tail !== base);
				const stem = showTail ? `${base} · ${entry.tail}` : base;
				if ((tailCounts[entry.tail] ?? 0) > 1) {
					const idx = (tailSeen[entry.tail] ?? 0) + 1;
					tailSeen[entry.tail] = idx;
					labels[entry.win.id] = `${stem} ${idx}`;
				} else {
					labels[entry.win.id] = stem;
				}
			}
		}

		return labels;
	});

	const activeWindowId = $derived(
		workspaceStore.activeTerminalId ??
			terminals.find((w) => w.active)?.id ??
			terminals[0]?.id ??
			null
	);

	let hostEl: HTMLDivElement | undefined = $state();
	let tabsEl: HTMLDivElement | undefined = $state();
	let tabsFadeLeft = $state<boolean>(false);
	let tabsFadeRight = $state<boolean>(false);
	let activeTerm = $state.raw<TerminalClass | undefined>(undefined);
	let socketState = $state<SocketState>('idle');
	let disconnectNote = $state<string>('');
	let creatingTab = $state<boolean>(false);
	let waking = $state<boolean>(false);
	let reconnectNonce = $state<number>(0);

	let refitActive: (() => void) | null = null;

	function updateTabFades(): void {
		const el = tabsEl;
		if (!el) {
			tabsFadeLeft = false;
			tabsFadeRight = false;
			return;
		}
		const maxScroll = el.scrollWidth - el.clientWidth;
		tabsFadeLeft = el.scrollLeft > 2;
		tabsFadeRight = maxScroll - el.scrollLeft > 2;
	}

	function formatTabLabel(win: TerminalWindow): string {
		return tabLabels[win.id] ?? (win.name || 'shell').trim();
	}

	function selectWindow(win: TerminalWindow): void {
		workspaceStore.activeTerminalId = win.id;
	}

	function focusTerminal(): void {
		activeTerm?.focus();
	}

	async function createShell(): Promise<void> {
		if (creatingTab) return;
		if (isUnavailable) {
			await wakeAndOpenShell();
			return;
		}
		creatingTab = true;
		try {
			await workspaceStore.createTerminalWindow({
				cwd: workspaceStore.gitState?.active_worktree || undefined
			});
		} finally {
			creatingTab = false;
		}
	}

	async function wakeAndOpenShell(): Promise<void> {
		if (!machine || waking) return;
		waking = true;
		try {
			await workspaceStore.runLifecycle(machine, isStopped ? 'start' : 'wake');
			await workspaceStore.refreshTerminals();
			if (workspaceStore.terminals.length === 0) {
				creatingTab = true;
				try {
					await workspaceStore.createTerminalWindow({
						cwd: workspaceStore.gitState?.active_worktree || undefined
					});
				} finally {
					creatingTab = false;
				}
			} else {
				reconnectNonce += 1;
			}
		} finally {
			waking = false;
		}
	}

	async function closeShell(e: MouseEvent, windowId: string): Promise<void> {
		e.stopPropagation();
		await workspaceStore.closeTerminalWindow(windowId);
	}

	// Update xterm color theme live on Light <-> Dark switch without reconnecting PTY.
	$effect(() => {
		const nextTheme = termTheme;
		if (activeTerm) {
			activeTerm.options.theme = nextTheme;
		}
	});

	// Track tab strip horizontal overflow for subtle edge fade masks.
	$effect(() => {
		const el = tabsEl;
		void terminals.length;
		void tabLabels;
		void fullWidth;
		void workspaceStore.inspectorFullWidth;
		if (!el) return;
		const raf = requestAnimationFrame(updateTabFades);
		let ro: ResizeObserver | undefined;
		if (typeof ResizeObserver !== 'undefined') {
			ro = new ResizeObserver(updateTabFades);
			ro.observe(el);
		}
		return () => {
			cancelAnimationFrame(raf);
			ro?.disconnect();
		};
	});

	// Refit immediately when expanding or restoring Split <-> Full width.
	$effect(() => {
		void fullWidth;
		void workspaceStore.inspectorFullWidth;
		if (refitActive) {
			refitActive();
		}
	});

	// Connect xterm + FitAddon + PTY WebSocket for the active terminal window.
	$effect(() => {
		const currentMachine = machine;
		const winId = activeWindowId;
		const el = hostEl;
		const unavailable = isUnavailable;
		const _nonce = reconnectNonce;
		void _nonce;

		if (!el || !currentMachine) return;

		if (unavailable) {
			socketState = 'idle';
			disconnectNote = '';
			activeTerm = undefined;
			refitActive = null;
			return;
		}

		if (!winId) {
			socketState = 'idle';
			disconnectNote = '';
			activeTerm = undefined;
			refitActive = null;
			return;
		}

		let disposed = false;
		let term: TerminalClass | undefined;
		let fitAddon: FitAddonClass | undefined;
		let ws: WebSocket | undefined;
		let ro: ResizeObserver | undefined;
		let fitRaf = 0;

		socketState = 'connecting';
		disconnectNote = '';

		const encoder = new TextEncoder();

		const sendResize = () => {
			if (!term || !ws || ws.readyState !== WebSocket.OPEN) return;
			ws.send(
				JSON.stringify({
					type: 'resize',
					cols: Math.max(10, term.cols),
					rows: Math.max(4, term.rows)
				})
			);
		};

		const scheduleFit = () => {
			if (disposed || fitRaf) return;
			fitRaf = requestAnimationFrame(() => {
				fitRaf = 0;
				if (disposed || !fitAddon || !term) return;
				try {
					fitAddon.fit();
					sendResize();
				} catch {
					// Ignore fit while container is collapsing.
				}
			});
		};

		refitActive = scheduleFit;

		void (async () => {
			try {
				const [{ Terminal }, { FitAddon }, { WebLinksAddon }] = await Promise.all([
					import('@xterm/xterm'),
					import('@xterm/addon-fit'),
					import('@xterm/addon-web-links')
				]);

				if (disposed) return;

				el.textContent = '';

				term = new Terminal({
					fontFamily:
						"'Geist Mono', 'JetBrains Mono', ui-monospace, SFMono-Regular, Menlo, monospace",
					fontSize: 13,
					lineHeight: 1.52,
					letterSpacing: 0,
					cursorBlink: true,
					cursorStyle: 'bar',
					cursorWidth: 2,
					scrollback: 5000,
					convertEol: false,
					theme: untrack(() => termTheme)
				});

				fitAddon = new FitAddon();
				term.loadAddon(fitAddon);
				term.loadAddon(new WebLinksAddon());
				term.open(el);
				activeTerm = term;

				try {
					fitAddon.fit();
				} catch {
					// Wait for ResizeObserver if layout has not settled yet.
				}

				const cols = Math.max(20, term.cols || 80);
				const rows = Math.max(6, term.rows || 24);
				const url = await api.preparePtyWsUrl(currentMachine, winId, cols, rows);
				if (disposed) return;

				ws = new WebSocket(url);
				ws.binaryType = 'arraybuffer';

				ws.addEventListener('open', () => {
					if (disposed) return;
					socketState = 'connected';
					disconnectNote = '';
					scheduleFit();
					term?.focus();
				});

				ws.addEventListener('message', (ev) => {
					if (disposed || !term) return;
					if (ev.data instanceof ArrayBuffer) {
						term.write(new Uint8Array(ev.data));
					} else if (typeof ev.data === 'string') {
						term.write(ev.data);
					}
				});

				ws.addEventListener('close', (ev) => {
					if (disposed) return;
					socketState = 'disconnected';
					disconnectNote = ev.reason || 'Session closed';
				});

				ws.addEventListener('error', () => {
					if (disposed) return;
					socketState = 'disconnected';
					disconnectNote = 'Connection lost';
				});

				term.onData((data) => {
					if (disposed || !ws || ws.readyState !== WebSocket.OPEN) return;
					ws.send(encoder.encode(data));
				});

				term.onResize(({ cols: nextCols, rows: nextRows }) => {
					if (disposed || !ws || ws.readyState !== WebSocket.OPEN) return;
					ws.send(JSON.stringify({ type: 'resize', cols: nextCols, rows: nextRows }));
				});

				if (typeof ResizeObserver !== 'undefined') {
					ro = new ResizeObserver(scheduleFit);
					ro.observe(el);
				}
			} catch (err) {
				if (!disposed) {
					socketState = 'disconnected';
					if (err instanceof api.WorkspaceApiError) {
						if (err.code === 'machine_not_running') {
							disconnectNote = 'Machine is not running';
						} else if (err.code === 'workspace_unavailable') {
							disconnectNote = 'Restart machine to enable Workspace';
						} else {
							disconnectNote = err.message || 'Terminal failed to start';
						}
					} else {
						disconnectNote = 'Terminal failed to start';
					}
				}
			}
		})();

		return () => {
			disposed = true;
			refitActive = null;
			activeTerm = undefined;
			if (fitRaf) cancelAnimationFrame(fitRaf);
			ro?.disconnect();
			if (ws && ws.readyState < WebSocket.CLOSING) {
				try {
					ws.close();
				} catch {
					// Ignore close error.
				}
			}
			try {
				term?.dispose();
			} catch {
				// Ignore dispose error.
			}
		};
	});
</script>

<section class="ws-term-root" aria-label="Terminal">
	<header class="ws-term-head">
		<div class="ws-term-left">
			<div
				class="ws-term-tabs"
				class:has-fade-left={tabsFadeLeft}
				class:has-fade-right={tabsFadeRight}
				role="tablist"
				aria-label="Terminal windows"
				bind:this={tabsEl}
				onscroll={updateTabFades}
			>
				{#each terminals as win (win.id)}
					{@const isActive = win.id === activeWindowId}
					<div class="ws-ttab" class:is-active={isActive}>
						<button
							type="button"
							role="tab"
							class="ws-ttab-main ws-interactive ws-mono"
							aria-selected={isActive}
							title={`${win.name || 'shell'}${win.cwd ? ` (${win.cwd})` : ''}`}
							onclick={() => selectWindow(win)}
						>
							<span>{formatTabLabel(win)}</span>
						</button>
						{#if terminals.length > 1}
							<button
								type="button"
								class="ws-ttab-close ws-interactive"
								aria-label={`Close ${formatTabLabel(win)}`}
								onclick={(e) => void closeShell(e, win.id)}
							>
								<Icons name="x" size={11} />
							</button>
						{/if}
					</div>
				{/each}

				{#if terminals.length === 0}
					<span class="ws-term-empty-label">Terminal</span>
				{/if}
			</div>

			<button
				type="button"
				class="ws-ticon ws-interactive"
				disabled={creatingTab}
				onclick={() => void createShell()}
				title="New shell"
				aria-label="New shell"
			>
				<Icons name="plus" size={14} />
			</button>
		</div>

		<div class="ws-term-right">
			{#if onToggleFullWidth && !isMobile}
				<button
					type="button"
					class="ws-ticon ws-interactive"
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
					class="ws-ticon ws-interactive"
					onclick={onClose}
					title={isMobile ? 'Close terminal' : 'Close panel (Esc)'}
					aria-label="Close terminal"
				>
					<Icons name="x" size={14} />
				</button>
			{/if}
		</div>
	</header>

	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div class="ws-term-body" onclick={focusTerminal}>
		<div class="ws-term-stage">
			<div class="ws-xterm-host" bind:this={hostEl}></div>
		</div>

		{#if isUnavailable}
			<div class="ws-term-state-overlay">
				<div class="ws-term-state-card">
					<div class="ws-term-state-icon" aria-hidden="true">
						{#if isFrozen}
							<Snowflake size={18} />
						{:else}
							<span class="ws-term-state-dot"></span>
						{/if}
					</div>
					<p class="ws-term-state-title">
						{machineName} is {isStopped ? 'stopped' : isPaused ? 'paused' : 'frozen'}
					</p>
					<p class="ws-term-state-sub">
						{isStopped
							? 'Start the machine to open a terminal'
							: `Opening a terminal ${words.verb.toLowerCase()}s it (~2s)`}
					</p>
					<button
						type="button"
						class="ws-term-primary-btn ws-interactive"
						disabled={waking || creatingTab}
						onclick={() => void wakeAndOpenShell()}
					>
						{waking
							? isStopped
								? 'Starting…'
								: `${words.doing}…`
							: isStopped
								? 'Start & open terminal'
								: `${words.verb} & open terminal`}
					</button>
				</div>
			</div>
		{:else if terminals.length === 0}
			<div class="ws-term-state-overlay">
				<div class="ws-term-state-card">
					<p class="ws-term-state-title">No open shells</p>
					<p class="ws-term-state-sub">Start a shell session on {machineName}</p>
					<button
						type="button"
						class="ws-term-primary-btn ws-interactive"
						disabled={creatingTab}
						onclick={() => void createShell()}
					>
						{creatingTab ? 'Opening…' : 'New shell'}
					</button>
				</div>
			</div>
		{:else if socketState === 'connecting'}
			<div class="ws-term-pill" role="status" aria-live="polite">
				<span class="ws-arc-spinner" aria-hidden="true"></span>
				<span>Connecting…</span>
			</div>
		{:else if socketState === 'disconnected'}
			<div class="ws-term-pill ws-term-pill--action" role="status">
				<span>{disconnectNote || 'Disconnected'}</span>
				<button
					type="button"
					class="ws-term-pill-btn ws-interactive"
					onclick={() => (reconnectNonce += 1)}
				>
					Reconnect
				</button>
			</div>
		{/if}
	</div>
</section>

<style>
	.ws-term-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		height: 100%;
		width: 100%;
		min-height: 0;
		min-width: 0;
		background: var(--ws-term-bg);
		overflow: hidden;
	}

	/* Unified 44px inspector header matching Preview, Browser, Machine */
	.ws-term-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: 44px;
		flex: none;
		padding: 0 10px;
		background: var(--ws-elevated-bg);
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ws-term-left {
		display: flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ws-term-tabs {
		display: flex;
		align-items: center;
		gap: 2px;
		min-width: 0;
		overflow-x: auto;
		scrollbar-width: none;
	}

	.ws-term-tabs.has-fade-right {
		-webkit-mask-image: linear-gradient(to right, #000 calc(100% - 20px), transparent 100%);
		mask-image: linear-gradient(to right, #000 calc(100% - 20px), transparent 100%);
	}

	.ws-term-tabs.has-fade-left {
		-webkit-mask-image: linear-gradient(to right, transparent 0%, #000 16px, #000 100%);
		mask-image: linear-gradient(to right, transparent 0%, #000 16px, #000 100%);
	}

	.ws-term-tabs.has-fade-left.has-fade-right {
		-webkit-mask-image: linear-gradient(
			to right,
			transparent 0%,
			#000 16px,
			#000 calc(100% - 20px),
			transparent 100%
		);
		mask-image: linear-gradient(
			to right,
			transparent 0%,
			#000 16px,
			#000 calc(100% - 20px),
			transparent 100%
		);
	}

	.ws-term-tabs::-webkit-scrollbar {
		display: none;
	}

	.ws-term-empty-label {
		padding: 0 4px;
		font-size: 13px;
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.ws-ttab {
		display: inline-flex;
		align-items: center;
		flex: none;
		height: 30px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		color: var(--ws-ink-3);
	}

	.ws-ttab:hover {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}

	.ws-ttab.is-active {
		background: var(--ws-elevated-bg);
		border-color: var(--ws-border-soft);
		box-shadow: var(--ws-seg-shadow);
		color: var(--ws-ink);
	}

	.ws-ttab-main {
		display: inline-flex;
		align-items: center;
		height: 100%;
		padding: 0 9px;
		border: 0;
		background: transparent;
		color: inherit;
		font-size: 12px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-ttab:has(.ws-ttab-close) .ws-ttab-main {
		padding-right: 4px;
	}

	.ws-ttab-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		margin-right: 4px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		opacity: 0;
		cursor: pointer;
	}

	.ws-ttab.is-active .ws-ttab-close {
		opacity: 0.55;
	}

	.ws-ttab:hover .ws-ttab-close,
	.ws-ttab:focus-within .ws-ttab-close {
		opacity: 1;
	}

	.ws-ttab-close:hover {
		background: var(--hk-active);
		color: var(--ws-ink);
	}

	.ws-term-right {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.ws-ticon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.ws-ticon:hover:not(:disabled) {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}

	.ws-ticon.is-active {
		background: var(--ws-control-bg);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}

	.ws-ticon.is-active:hover:not(:disabled) {
		background: var(--ws-control-hover-bg);
		color: var(--ws-ink);
	}

	.ws-ticon:disabled {
		opacity: 0.4;
		cursor: not-allowed;
	}

	/* Generous, serene padded terminal stage */
	.ws-term-body {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		width: 100%;
		background: var(--ws-term-bg);
		overflow: hidden;
		cursor: text;
	}

	.ws-term-stage {
		flex: 1 1 auto;
		min-height: 0;
		width: 100%;
		padding: 16px 20px 18px;
		box-sizing: border-box;
		overflow: hidden;
	}

	/* Calm monochrome state overlay (asleep / stopped / no shells) */
	.ws-term-state-overlay {
		position: absolute;
		inset: 0;
		z-index: 4;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 24px;
		background: var(--ws-term-bg);
		cursor: default;
	}

	.ws-term-state-card {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 8px;
		max-width: 300px;
		text-align: center;
	}

	.ws-term-state-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		margin-bottom: 2px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
	}

	.ws-term-state-dot {
		width: 8px;
		height: 8px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink-3);
	}

	.ws-term-state-title {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ws-term-state-sub {
		margin: 0;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-3);
	}

	.ws-term-primary-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 32px;
		margin-top: 6px;
		padding: 0 14px;
		border: 1px solid var(--hk-invert-bg);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.ws-term-primary-btn:hover:not(:disabled) {
		background: var(--hk-invert-bg-hover);
		border-color: var(--hk-invert-bg-hover);
	}

	.ws-term-primary-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	/* Unobtrusive corner status pill */
	.ws-term-pill {
		position: absolute;
		right: 16px;
		bottom: 14px;
		z-index: 5;
		display: inline-flex;
		align-items: center;
		gap: 8px;
		height: 28px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		cursor: default;
	}

	.ws-term-pill--action {
		height: 32px;
		padding: 0 6px 0 10px;
	}

	.ws-term-pill-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 22px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.ws-term-pill-btn:hover {
		background: var(--hk-hover);
		border-color: var(--ws-border-strong);
	}

	@media (max-width: 767.98px) {
		.ws-term-head {
			height: 52px;
			padding: 0 6px;
		}

		.ws-ttab {
			height: 44px;
		}

		.ws-ttab-main {
			padding: 0 12px;
			font-size: 13px;
		}

		.ws-ttab-close {
			width: 32px;
			height: 32px;
			opacity: 0.7;
		}

		.ws-ticon {
			width: 44px;
			height: 44px;
		}

		.ws-term-stage {
			padding: 12px 14px;
		}

		.ws-term-primary-btn {
			height: 44px;
			padding: 0 16px;
			font-size: 13px;
		}
	}
</style>
