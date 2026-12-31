<!--
  One terminal: a tmux window of the machine, drawn by xterm.js. The program runs on
  the machine, so this view can come and go. It draws what the window has already
  printed when it opens (docs/interfaces/workspace-terminal.md).
-->
<script lang="ts">
	import type { Terminal as TerminalClass } from '@xterm/xterm';
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { theme } from '$lib/theme.svelte';
	import * as api from '$lib/workspace/api';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { terminalCanvasMenu } from '$lib/workspace/inspectorContextMenus';
	import {
		formatShortcut,
		isApplePlatform,
		isWorkspaceChordInTerminal
	} from '$lib/workspace/shortcuts';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { leaveQuestionsToTmux, readTerminalTheme } from '$lib/workspace/terminalTheme';
	import { workspaceHost } from '$lib/workspace/host';
	import Icons, { type IconName } from '../shell/Icons.svelte';

	let {
		machine,
		windowId,
		shown = true,
		focusNonce = 0,
		touchKeys = false,
		onEnded
	}: {
		machine: string;
		windowId: string;
		/** False keeps the terminal connected and out of sight. */
		shown?: boolean;
		/** Counts up when the terminal must take the keyboard. */
		focusNonce?: number;
		/** Draws the keys a phone's keyboard lacks. */
		touchKeys?: boolean;
		/** The window's shell ended. */
		onEnded?: (windowId: string) => void;
	} = $props();

	type SocketState = 'connecting' | 'connected' | 'lost';

	const RETRY_MS = [600, 1500, 4000, 8000];
	const encoder = new TextEncoder();
	const SCROLLBAR_PX = 7;
	const apple = isApplePlatform();

	let hostEl: HTMLDivElement | undefined = $state();
	let term = $state.raw<TerminalClass | undefined>(undefined);
	let socket = $state<SocketState>('connecting');
	let lostNote = $state('');
	/** "Connecting" shows only when it takes a while. */
	let slow = $state(false);
	let ctrlHeld = $state(false);
	let send: ((data: string) => void) | null = null;
	let reconnect: (() => void) | null = null;

	$effect(() => {
		void theme.resolved;
		const t = term;
		const el = hostEl;
		if (!t || !el) return;
		// The page's own colours change with this one: read them after it.
		const raf = requestAnimationFrame(() => {
			t.options.theme = readTerminalTheme(el);
		});
		return () => cancelAnimationFrame(raf);
	});

	$effect(() => {
		void focusNonce;
		const t = term;
		if (t && shown && !document.querySelector('dialog[open], [data-holds-focus]')) t.focus();
	});

	function copySelection(t: TerminalClass): void {
		void navigator.clipboard?.writeText(t.getSelection()).catch(() => {});
		t.clearSelection();
	}

	/** Types the clipboard's text. A browser that refuses to read it leaves the key. */
	async function pasteClipboard(t: TerminalClass): Promise<void> {
		try {
			const text = await navigator.clipboard.readText();
			if (text) t.paste(text);
			t.focus();
		} catch {
			toast(`Press ${formatShortcut('⌘V')} to paste`);
		}
	}

	/**
	 * The menu of the terminal. Not on a phone, where a long press selects. It
	 * opens over xterm's hidden textarea too: Firefox puts that under the pointer
	 * before the right-click arrives.
	 */
	function canvasMenu(): ContextMenuInput[] | null {
		const t = term;
		const id = windowId;
		if (!t) return null;
		return terminalCanvasMenu(
			t,
			{
				canPaste: typeof navigator !== 'undefined' && Boolean(navigator.clipboard?.readText),
				canNewShell: terminalPanel.starting === null,
				maximized: terminalPanel.maximized
			},
			{
				copy: () => copySelection(t),
				paste: () => pasteClipboard(t),
				newShell: () => terminalPanel.newShell(),
				toggleMaximized: () => {
					terminalPanel.maximized = !terminalPanel.maximized;
					terminalPanel.focusNonce += 1;
				},
				hide: () => terminalPanel.hide(),
				close: () => {
					const win = workspaceStore.terminals.find((w) => w.id === id);
					if (win) return terminalPanel.requestClose(win);
				}
			}
		);
	}

	/** False leaves the key to the page or the browser. */
	function takesKey(t: TerminalClass, e: KeyboardEvent): boolean {
		if (isWorkspaceChordInTerminal(e, apple)) return false;
		if (apple || !e.ctrlKey || e.altKey || e.metaKey) return true;
		const key = e.key.toLowerCase();
		if (key === 'v') return false; // the browser pastes
		if (key === 'c' && t.hasSelection()) {
			if (e.type === 'keydown') {
				e.preventDefault();
				copySelection(t);
			}
			return false;
		}
		return true;
	}

	// A prop that reads a list (windowId={win.id}) counts as changed each time the list is
	// replaced, and the machine sends the list again whenever a command starts or ends. A
	// derived changes with its value alone, so the socket below stays.
	const machineSlug = $derived(machine);
	const tmuxWindow = $derived(windowId);

	// The xterm and its socket, for as long as this view is there.
	$effect(() => {
		const el = hostEl;
		const m = machineSlug;
		const id = tmuxWindow;
		if (!el || !m || !id) return;

		let disposed = false;
		let ws: WebSocket | undefined;
		let ro: ResizeObserver | undefined;
		let fit: (() => void) | undefined;
		let raf = 0;
		let retry = 0;
		/** The last socket was lost: the next one takes a new ticket. */
		let redial = false;
		let retryTimer: ReturnType<typeof setTimeout> | undefined;
		let slowTimer: ReturnType<typeof setTimeout> | undefined;
		let ackTimer: ReturnType<typeof setTimeout> | undefined;
		/**
		 * What this one socket is. pane is true once its daemon has said {"type":"pane"}.
		 * Before that, and on a daemon that never says it, only keys and resize may go out:
		 * a daemon from before the word types any other message into the shell.
		 */
		let link = { pane: false, drawn: 0 };
		/** Typed before the socket was open. */
		let early = '';
		let t: TerminalClass | undefined;
		/** Set while the pane keeps a size of its own, which a laptop chose. */
		let paneSize = false;

		const say = (msg: object) => {
			if (ws?.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg));
		};
		const ack = () => {
			ackTimer = undefined;
			if (link.pane && link.drawn > 0) say({ type: 'ack', bytes: link.drawn });
			link.drawn = 0;
		};
		const unlink = () => {
			clearTimeout(ackTimer);
			ackTimer = undefined;
			link = { pane: false, drawn: 0 };
		};
		const draw = (data: Uint8Array) => {
			const from = link;
			t?.write(data, () => {
				// Drawn for a socket that is gone, or for a daemon that counts nothing.
				if (from !== link || !link.pane) return;
				link.drawn += data.length;
				if (link.drawn > 64 * 1024) {
					clearTimeout(ackTimer);
					ack();
				} else ackTimer ??= setTimeout(ack, 100);
			});
		};

		const connect = async () => {
			socket = 'connecting';
			unlink();
			clearTimeout(slowTimer);
			slowTimer = setTimeout(() => (slow = true), 400);
			try {
				const url = await api.preparePtyWsUrl(m, id, t!.cols, t!.rows, redial);
				if (disposed) return;
				ws = new WebSocket(url);
			} catch (err) {
				lose(err instanceof api.WorkspaceApiError ? err.message : '');
				return;
			}
			ws.binaryType = 'arraybuffer';
			ws.addEventListener('open', () => {
				if (disposed) return;
				clearTimeout(slowTimer);
				slow = false;
				socket = 'connected';
				redial = false;
				paneSize = false;
				t?.reset();
				say({ type: 'resize', cols: t!.cols, rows: t!.rows });
				if (early) ws?.send(encoder.encode(early));
				early = '';
			});
			ws.addEventListener('message', (ev) => {
				if (disposed || !t) return;
				retry = 0;
				if (ev.data instanceof ArrayBuffer) {
					draw(new Uint8Array(ev.data));
					return;
				}
				let msg: { type?: string; cols?: number; rows?: number } = {};
				try {
					msg = JSON.parse(String(ev.data));
				} catch {
					return;
				}
				if (msg.type === 'pane') {
					link.pane = true;
				} else if (msg.type === 'size' && msg.cols && msg.rows) {
					paneSize = true;
					t.resize(msg.cols, msg.rows);
				}
			});
			ws.addEventListener('close', (ev) => {
				if (disposed) return;
				if (ev.code === 1000 && ev.reason === 'session ended') {
					onEnded?.(id);
					return;
				}
				lose('');
			});
		};

		const lose = (note: string) => {
			if (disposed) return;
			clearTimeout(slowTimer);
			slow = false;
			unlink();
			ws = undefined;
			redial = true;
			early = '';
			lostNote = note;
			socket = 'lost';
			const wait = RETRY_MS[retry++];
			if (wait) retryTimer = setTimeout(() => void connect(), wait);
		};
		// A laptop that wakes has lost the socket and all its tries.
		const wake = () => {
			if (document.visibilityState !== 'visible' || disposed || socket !== 'lost') return;
			clearTimeout(retryTimer);
			retry = 0;
			void connect();
		};

		const scheduleFit = () => {
			if (raf || disposed) return;
			raf = requestAnimationFrame(() => {
				raf = 0;
				if (!disposed && el.clientWidth > 40 && el.clientHeight > 20) fit?.();
			});
		};

		void (async () => {
			const [{ Terminal }, { FitAddon }, { WebLinksAddon }, { WebglAddon }] = await Promise.all([
				import('@xterm/xterm'),
				import('@xterm/addon-fit'),
				import('@xterm/addon-web-links'),
				import('@xterm/addon-webgl'),
				// xterm measures its cells once: with the fallback font they stay wrong.
				document.fonts?.load("13px 'Geist Mono'").catch(() => [])
			]);
			if (disposed) return;
			el.textContent = '';
			t = new Terminal({
				fontFamily: getComputedStyle(el).fontFamily,
				fontSize: untrack(() => touchKeys) ? 12 : 13,
				lineHeight: 1.2,
				cursorBlink: true,
				cursorStyle: 'bar',
				cursorWidth: 2,
				cursorInactiveStyle: 'outline',
				scrollback: 10_000,
				overviewRuler: { width: SCROLLBAR_PX },
				macOptionIsMeta: true,
				// A program that picks its own grey for a dark screen stays readable in the light.
				minimumContrastRatio: 4.5,
				theme: readTerminalTheme(el)
			});
			const fitAddon = new FitAddon();
			t.loadAddon(fitAddon);
			t.loadAddon(
				new WebLinksAddon((e, uri) => {
					e.preventDefault();
					void workspaceHost.openExternal(uri);
				})
			);
			t.open(el);
			// It draws boxes, blocks and the prompt's branch mark itself, so the lines of a
			// full-screen program meet. Without a GPU context the page draws text instead.
			try {
				const webgl = new WebglAddon();
				webgl.onContextLoss(() => webgl.dispose());
				t.loadAddon(webgl);
			} catch {
				// xterm goes on with its own renderer.
			}
			leaveQuestionsToTmux(t, () => link.pane);
			t.attachCustomKeyEventHandler((e) => takesKey(t!, e));
			fit = () => {
				paneSize = false;
				fitAddon.fit();
			};
			fit();
			t.onResize(({ cols, rows }) => {
				if (!paneSize) say({ type: 'resize', cols, rows });
			});
			const type = (data: string) => {
				if (disposed) return;
				if (ctrlHeld && data.length === 1) {
					data = String.fromCharCode(data.toUpperCase().charCodeAt(0) & 31);
					ctrlHeld = false;
				}
				if (ws?.readyState === WebSocket.OPEN) ws.send(encoder.encode(data));
				else if (socket === 'connecting' && early.length < 4096) early += data;
			};
			t.onData(type);
			t.onBinary((data) => {
				if (ws?.readyState !== WebSocket.OPEN) return;
				ws.send(Uint8Array.from(data, (c) => c.charCodeAt(0)));
			});
			send = type;
			term = t;
			ro = new ResizeObserver(scheduleFit);
			ro.observe(el);
			document.addEventListener('visibilitychange', wake);
			window.addEventListener('online', wake);
			await connect();
		})();

		reconnect = () => {
			clearTimeout(retryTimer);
			retry = 0;
			void connect();
		};

		return () => {
			disposed = true;
			send = null;
			reconnect = null;
			term = undefined;
			cancelAnimationFrame(raf);
			clearTimeout(retryTimer);
			clearTimeout(slowTimer);
			unlink();
			slow = false;
			ro?.disconnect();
			document.removeEventListener('visibilitychange', wake);
			window.removeEventListener('online', wake);
			ws?.close();
			t?.dispose();
		};
	});
	type Key = { label: string; name: string; data?: string; arrow?: string; icon?: IconName };
	const KEYS: Key[] = [
		{ label: 'esc', name: 'Escape', data: '\x1b' },
		{ label: 'tab', name: 'Tab', data: '\t' },
		{ label: '^C', name: 'Control C', data: '\x03' },
		{ label: '', name: 'Up', arrow: 'A', icon: 'arrow-up' },
		{ label: '', name: 'Down', arrow: 'B', icon: 'arrow-down' },
		{ label: '', name: 'Left', arrow: 'D', icon: 'arrow-left' },
		{ label: '', name: 'Right', arrow: 'C', icon: 'arrow-right' }
	];

	function press(key: Key): void {
		// A program that asked for application cursor keys reads the arrows in another form.
		const lead = term?.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[';
		send?.(key.arrow ? lead + key.arrow : (key.data ?? ''));
	}
</script>

<div class="tv-root" class:is-hidden={!shown}>
	<div class="tv-stage">
		<div
			class="ws-xterm-host"
			bind:this={hostEl}
			data-testid="terminal-view"
			use:contextMenuTarget={touchKeys
				? null
				: { label: 'Terminal', allowEditable: true, build: canvasMenu }}
		></div>
	</div>

	{#if socket === 'lost'}
		<div class="tv-pill" role="status">
			<span>{lostNote || 'Connection lost'}</span>
			<button type="button" class="tv-pill-btn ws-interactive" onclick={() => reconnect?.()}>
				Reconnect
			</button>
		</div>
	{:else if slow}
		<div class="tv-pill" role="status"><span class="ws-text-shimmer">Connecting…</span></div>
	{/if}

	{#if touchKeys}
		<!-- Pressing a key must not take the focus, which would close the phone's keyboard. -->
		<div class="tv-keys" role="toolbar" aria-label="Terminal keys">
			<button
				type="button"
				class="tv-key ws-mono ws-interactive"
				class:is-held={ctrlHeld}
				aria-pressed={ctrlHeld}
				aria-label="Control"
				onpointerdown={(e) => e.preventDefault()}
				onclick={() => (ctrlHeld = !ctrlHeld)}
			>
				ctrl
			</button>
			{#each KEYS as key (key.name)}
				<button
					type="button"
					class="tv-key ws-mono ws-interactive"
					aria-label={key.name}
					onpointerdown={(e) => e.preventDefault()}
					onclick={() => press(key)}
				>
					{#if key.icon}<Icons name={key.icon} size={16} />{:else}{key.label}{/if}
				</button>
			{/each}
		</div>
	{/if}
</div>

<style>
	.tv-root {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		background: var(--ws-term-bg);
		overflow: hidden;
	}

	.tv-root.is-hidden {
		display: none;
	}

	.tv-stage {
		flex: 1 1 auto;
		min-height: 0;
		padding: 8px 4px 6px 14px;
		overflow: hidden;
	}

	.tv-pill {
		position: absolute;
		right: 16px;
		top: 10px;
		z-index: 5;
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-height: 30px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
	}

	.tv-pill-btn {
		padding: 2px 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-weight: 500;
		text-decoration: underline;
		text-underline-offset: 2px;
		cursor: pointer;
	}

	.tv-keys {
		display: flex;
		flex: none;
		gap: 3px;
		padding: 6px 4px max(6px, env(safe-area-inset-bottom, 0px));
		overflow-x: auto;
		scrollbar-width: none;
		border-top: 1px solid var(--ws-hairline);
		background: var(--ws-elevated-bg);
	}

	.tv-key {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: 1 0 44px;
		min-width: 44px;
		height: 44px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		font-size: 13px;
		cursor: pointer;
	}

	.tv-key:active {
		background: var(--hk-active);
	}

	.tv-key.is-held {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	@media (max-width: 767.98px) {
		.tv-stage {
			padding: 8px 2px 4px 10px;
		}
	}
</style>
