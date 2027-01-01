<!--
  The Terminal panel under the thread: tabs over tmux windows of the machine, the
  scripts of the open thread's checkout, and the app that the shown terminal serves.
  On a phone it is the whole screen, with a switcher in the place of the tabs. Closing
  it stops nothing.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { terminalHeadMenu, terminalTabMenu } from '$lib/workspace/inspectorContextMenus';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { folderName, keptTerminals, terminalTabs } from '$lib/workspace/terminalTabs';
	import {
		clampTerminalHeight,
		TERMINAL_DEFAULT_PX,
		TERMINAL_MIN_PX,
		CANVAS_MIN_PX,
		terminalPanel
	} from '$lib/workspace/terminalPanel.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { TerminalWindow } from '$lib/workspace/types';
	import BottomSheet from '../shell/BottomSheet.svelte';
	import Icons from '../shell/Icons.svelte';
	import ScriptDialog from './ScriptDialog.svelte';
	import ScriptsMenu from './ScriptsMenu.svelte';
	import TerminalView from './TerminalView.svelte';

	let { mobile = false }: { mobile?: boolean } = $props();

	const machine = $derived(workspaceStore.activeMachineSlug);
	const active = $derived(workspaceStore.activeMachine);
	const words = $derived(machineWakeWords(active));
	const stopped = $derived(active?.state === 'stopped');
	const resting = $derived(Boolean(active?.resting));
	const reachable = $derived(
		Boolean(machine) &&
			!stopped &&
			!resting &&
			(!active || workspaceStore.isRemoteMachineReachable(active))
	);
	const windows = $derived(workspaceStore.terminals);
	const shown = $derived(
		windows.find((w) => w.id === workspaceStore.activeTerminalId) ?? windows[0]
	);
	const tabs = $derived(
		terminalTabs(
			windows,
			(w) => terminalPanel.portOf(w)?.port,
			folderName(workspaceStore.activeWorktreePath)
		)
	);
	const shownId = $derived(shown?.id);
	/** The terminals that stay connected, the last shown at the end. */
	let kept = $state.raw<string[]>([]);
	let keptOf = '';
	$effect.pre(() => {
		// tmux counts its windows from @0 on each machine: the ids of one mean nothing on the next.
		const before = keptOf === machine ? untrack(() => kept) : [];
		keptOf = machine;
		kept = terminalPanel.open ? keptTerminals(before, shownId, windows) : [];
	});
	// In one order whichever was shown last: a moved terminal would lose the focus.
	const views = $derived([...kept].sort());
	const shownTab = $derived(tabs.find((t) => t.win.id === shown?.id));
	const app = $derived(terminalPanel.portOf(shown));
	const script = $derived(terminalPanel.scriptOf(shown));

	let panelEl = $state<HTMLElement | null>(null);
	let tabsEl = $state<HTMLDivElement | null>(null);
	let dragging = $state(false);
	/** More tabs lie past that edge. */
	let moreLeft = $state(false);
	let moreRight = $state(false);
	let waking = $state(false);
	/** The phone's list of terminals. */
	let listOpen = $state(false);
	/** The machine that got its first shell for this opening of the panel. */
	let greeted = '';

	// The scripts belong to a checkout: another thread can have another.
	let scriptsOf = '';
	$effect(() => {
		const m = machine;
		if (m !== scriptsOf) {
			// Another machine can have a daemon from before scripts: nothing carries over.
			scriptsOf = m;
			untrack(() => terminalPanel.forgetScripts());
		}
		const worktree = workspaceStore.activeWorktreePath;
		const live = workspaceStore.sseStatus;
		void live;
		if (!reachable) {
			untrack(() => terminalPanel.forgetScripts());
			return;
		}
		const timer = setTimeout(() => void terminalPanel.loadScripts(m, worktree), 250);
		return () => clearTimeout(timer);
	});

	// Opening the panel on a machine with no terminal opens one: nobody opens it for an empty box.
	$effect(() => {
		if (!terminalPanel.open || !reachable) {
			if (!terminalPanel.open) greeted = '';
			return;
		}
		const m = machine;
		if (greeted === m) return;
		greeted = m;
		void untrack(async () => {
			await workspaceStore.refreshTerminals();
			if (terminalPanel.open && machine === m && workspaceStore.terminals.length === 0) {
				await terminalPanel.newShell();
			}
		});
	});

	// The shown tab stays in view, also when the buttons beside the tabs take more room.
	$effect(() => {
		const id = shown?.id;
		const el = tabsEl;
		if (!id || !el) return;
		void tabs;
		const reveal = () => {
			el.querySelector(`[data-window="${CSS.escape(id)}"]`)?.scrollIntoView({
				block: 'nearest',
				inline: 'nearest'
			});
			markEdges();
		};
		// The strip gets narrower when the buttons beside it change, and a tab wider when its port shows.
		const ro = new ResizeObserver(reveal);
		for (const box of [el, ...el.children]) ro.observe(box);
		void tick().then(reveal);
		return () => ro.disconnect();
	});

	// Back on a phone closes the panel, and the keyboard there takes part of the screen.
	let viewport = $state<{ top: number; height: number } | null>(null);
	$effect(() => {
		if (!mobile || !terminalPanel.open) return;
		const unregister = transientOverlayRegistry.register(() => terminalPanel.hide());
		const vv = window.visualViewport;
		const follow = () => {
			viewport = vv ? { top: vv.offsetTop, height: vv.height } : null;
		};
		follow();
		vv?.addEventListener('resize', follow);
		vv?.addEventListener('scroll', follow);
		return () => {
			unregister();
			vv?.removeEventListener('resize', follow);
			vv?.removeEventListener('scroll', follow);
		};
	});

	function markEdges(): void {
		if (!tabsEl) return;
		moreLeft = tabsEl.scrollLeft > 1;
		moreRight = tabsEl.scrollWidth - tabsEl.clientWidth - tabsEl.scrollLeft > 1;
	}

	function select(win: TerminalWindow): void {
		workspaceStore.activeTerminalId = win.id;
		terminalPanel.focusNonce += 1;
	}

	function onTabKey(e: KeyboardEvent, at: number): void {
		const step = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0;
		if (!step || windows.length < 2) return;
		e.preventDefault();
		const next = windows[(at + step + windows.length) % windows.length];
		workspaceStore.activeTerminalId = next.id;
		void tick().then(() => {
			tabsEl
				?.querySelector<HTMLElement>(`[data-window="${CSS.escape(next.id)}"] [role="tab"]`)
				?.focus();
		});
	}

	function columnPx(): number {
		return panelEl?.parentElement?.clientHeight ?? 0;
	}

	function startResize(e: PointerEvent): void {
		if (e.button !== 0 || !panelEl) return;
		e.preventDefault();
		const handle = e.currentTarget as HTMLElement;
		handle.setPointerCapture(e.pointerId);
		dragging = true;
		terminalPanel.maximized = false;
		const from = e.clientY;
		const height = panelEl.offsetHeight;
		const move = (ev: PointerEvent) => {
			terminalPanel.heightPx = clampTerminalHeight(height + from - ev.clientY, columnPx());
		};
		const up = () => {
			dragging = false;
			handle.removeEventListener('pointermove', move);
			handle.removeEventListener('pointerup', up);
			handle.removeEventListener('pointercancel', up);
		};
		handle.addEventListener('pointermove', move);
		handle.addEventListener('pointerup', up);
		handle.addEventListener('pointercancel', up);
	}

	function onResizeKey(e: KeyboardEvent): void {
		const by = e.key === 'ArrowUp' ? 24 : e.key === 'ArrowDown' ? -24 : 0;
		if (!by || !panelEl) return;
		e.preventDefault();
		terminalPanel.heightPx = clampTerminalHeight(panelEl.offsetHeight + by, columnPx());
	}

	async function wake(): Promise<void> {
		if (!machine || waking) return;
		waking = true;
		try {
			await workspaceStore.runLifecycle(machine, stopped ? 'start' : 'wake');
		} finally {
			waking = false;
		}
	}

	function toggleMaximized(): void {
		terminalPanel.maximized = !terminalPanel.maximized;
		terminalPanel.focusNonce += 1;
	}

	function tabMenu(win: TerminalWindow): ContextMenuInput[] {
		terminalPanel.menuOpen = false;
		const tabScript = terminalPanel.scriptOf(win);
		const port = terminalPanel.portOf(win)?.port;
		return terminalTabMenu(
			{
				cwd: win.cwd,
				scriptRunning: Boolean(tabScript && win.running),
				port,
				starting: terminalPanel.starting !== null,
				canNewShell: reachable && terminalPanel.starting === null
			},
			{
				restart: () => {
					if (tabScript) return terminalPanel.runScript(tabScript, { restart: true });
				},
				preview: () => {
					if (port !== undefined) workspaceStore.openPortPreview(port, { userPicked: true });
				},
				newShell: () => terminalPanel.newShell(),
				close: () => terminalPanel.requestClose(win)
			}
		);
	}

	function headMenu(): ContextMenuInput[] {
		terminalPanel.menuOpen = false;
		return terminalHeadMenu(
			{
				canNewShell: reachable && terminalPanel.starting === null,
				scriptsSupported: terminalPanel.scriptsSupported,
				maximized: terminalPanel.maximized
			},
			{
				newShell: () => terminalPanel.newShell(),
				openScripts: () => terminalPanel.openScripts(),
				toggleMaximized,
				hide: () => terminalPanel.hide()
			}
		);
	}

	const closing = $derived(terminalPanel.closing);
	// A named tab is what the person knows it by; a plain shell is known by what runs in it.
	const closingTitle = $derived.by(() => {
		if (!closing) return '';
		const named = terminalPanel.scriptOf(closing)?.name ?? closing.name;
		const says = closing.running || !terminalPanel.scriptsSupported;
		const what = named === 'shell' && says ? closing.command : named;
		const port = terminalPanel.portOf(closing)?.port;
		return `Stop ${what}${port ? ` (:${port})` : ''} and close this terminal?`;
	});
</script>

{#if terminalPanel.open}
	<section
		class="tp"
		class:is-mobile={mobile}
		class:is-max={terminalPanel.maximized && !mobile}
		class:is-dragging={dragging}
		aria-label="Terminal"
		data-testid="terminal-panel"
		bind:this={panelEl}
		style:--tp-h="{terminalPanel.heightPx}px"
		style:--tp-min="{TERMINAL_MIN_PX}px"
		style:--tp-canvas="{CANVAS_MIN_PX}px"
		style:top={mobile && viewport ? `${viewport.top}px` : undefined}
		style:height={mobile && viewport ? `${viewport.height}px` : undefined}
	>
		{#if !mobile}
			<!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
			<!-- A separator that moves takes the focus and the arrow keys. -->
			<div
				class="ws-resize-y tp-resize"
				data-dragging={dragging}
				role="separator"
				tabindex="0"
				aria-orientation="horizontal"
				aria-label="Resize the terminal"
				aria-valuemin={TERMINAL_MIN_PX}
				aria-valuenow={terminalPanel.heightPx}
				onpointerdown={startResize}
				onkeydown={onResizeKey}
				ondblclick={() => {
					terminalPanel.maximized = false;
					terminalPanel.heightPx = TERMINAL_DEFAULT_PX;
				}}
			></div>
		{/if}

		<header
			class="tp-head"
			use:contextMenuTarget={mobile ? null : { label: 'Terminal', build: headMenu }}
		>
			{#if mobile}
				<button
					type="button"
					class="tp-icon ws-interactive"
					aria-label="Close the terminal"
					onclick={() => terminalPanel.hide()}
				>
					<Icons name="chevron-left" size={18} />
				</button>
				{#if shownTab}
					<button
						type="button"
						class="tp-switch ws-interactive"
						aria-haspopup="dialog"
						aria-expanded={listOpen}
						aria-label={`${shownTab.name}${tabs.length > 1 ? `, one of ${tabs.length}` : ''}. Switch terminal`}
						data-testid="terminal-switcher"
						onclick={() => (listOpen = true)}
					>
						<span class="tp-mark"><Icons name="terminal" size={14} /></span>
						<span class="tp-name">{shownTab.name}</span>
						{#if shownTab.detail}<span class="tp-detail ws-mono">{shownTab.detail}</span>{/if}
						<span class="tp-chev"><Icons name="chevron-down" size={12} /></span>
						{#if tabs.length > 1}<span class="tp-count ws-tabular">{tabs.length}</span>{/if}
					</button>
				{:else}
					<h2 class="tp-title">Terminal</h2>
				{/if}
			{:else}
				<div
					class="tp-tabs"
					class:more-left={moreLeft}
					class:more-right={moreRight}
					role="tablist"
					aria-label="Terminals"
					bind:this={tabsEl}
					onscroll={markEdges}
				>
					{#each tabs as tab, at (tab.win.id)}
						{@const isActive = tab.win.id === shown?.id}
						<div
							class="tp-tab"
							class:is-active={isActive}
							data-window={tab.win.id}
							use:contextMenuTarget={{ label: 'Terminal tab', build: () => tabMenu(tab.win) }}
						>
							<button
								type="button"
								role="tab"
								class="tp-tab-main ws-interactive"
								aria-selected={isActive}
								tabindex={isActive ? 0 : -1}
								title={tab.win.cwd}
								onclick={() => select(tab.win)}
								onkeydown={(e) => onTabKey(e, at)}
								onauxclick={(e) => {
									if (e.button === 1) void terminalPanel.requestClose(tab.win);
								}}
							>
								<span class="tp-mark"><Icons name="terminal" size={13} /></span>
								<span class="tp-name">{tab.name}</span>
								{#if tab.detail}
									<span class="tp-detail ws-mono" class:is-folder={tab.kind === 'folder'}
										>{tab.detail}</span
									>
								{/if}
								{#if tab.win.running}<span class="sr-only">, running</span>{/if}
							</button>
							<!-- On the shown tab alone: over another, a click meant to show it would close it. -->
							{#if isActive}
								<button
									type="button"
									class="tp-tab-close ws-interactive"
									aria-label={`Close ${tab.name}`}
									title="Close tab"
									onclick={() => void terminalPanel.requestClose(tab.win)}
								>
									<Icons name="x" size={11} />
								</button>
							{/if}
						</div>
					{/each}
				</div>
			{/if}

			<div class="tp-actions">
				{#if app}
					<button
						type="button"
						class="tp-app ws-interactive"
						data-testid="terminal-preview"
						title={`Preview what runs on :${app.port}`}
						aria-label={`Preview :${app.port}`}
						onclick={() => {
							const port = app.port;
							if (mobile) terminalPanel.hide();
							workspaceStore.openPortPreview(port, { userPicked: true });
						}}
					>
						<Icons name="globe" size={mobile ? 16 : 13} />
						{#if !mobile}<span class="tp-port ws-mono ws-tabular">:{app.port}</span>{/if}
					</button>
				{/if}
				{#if script && shown?.running}
					<button
						type="button"
						class="tp-icon ws-interactive"
						title={`Restart ${script.name}`}
						aria-label={`Restart ${script.name}`}
						disabled={terminalPanel.starting !== null}
						onclick={() => void terminalPanel.runScript(script, { restart: true })}
					>
						<Icons name="refresh" size={mobile ? 16 : 14} />
					</button>
				{/if}
				{#if !mobile}
					<button
						type="button"
						class="tp-icon ws-interactive"
						disabled={!reachable || terminalPanel.starting !== null}
						title="New terminal"
						aria-label="New terminal"
						onclick={() => void terminalPanel.newShell()}
					>
						<Icons name="plus" size={14} />
					</button>
				{/if}
				{#if terminalPanel.scriptsSupported}
					<ScriptsMenu {mobile} below={terminalPanel.maximized} />
				{/if}
				{#if !mobile}
					<span class="tp-sep" aria-hidden="true"></span>
					<button
						type="button"
						class="tp-icon ws-interactive"
						aria-pressed={terminalPanel.maximized}
						title={terminalPanel.maximized ? 'Restore the panel' : 'Fill the window'}
						aria-label={terminalPanel.maximized ? 'Restore the panel' : 'Fill the window'}
						onclick={toggleMaximized}
					>
						<Icons name={terminalPanel.maximized ? 'minimize' : 'maximize'} size={14} />
					</button>
					<button
						type="button"
						class="tp-icon ws-interactive"
						title={shortcutPrefs.formatPrimary('terminal')
							? `Hide terminal (${shortcutPrefs.formatPrimary('terminal')})`
							: 'Hide terminal'}
						aria-label="Hide terminal"
						onclick={() => terminalPanel.hide()}
					>
						<Icons name="x" size={14} />
					</button>
				{/if}
			</div>
		</header>

		{#if mobile}
			<BottomSheet open={listOpen} title="Terminals" onClose={() => (listOpen = false)}>
				<div class="tl" data-holds-focus>
					{#each tabs as tab (tab.win.id)}
						{@const isActive = tab.win.id === shown?.id}
						<div class="tl-row" class:is-active={isActive} data-window={tab.win.id}>
							<button
								type="button"
								class="tl-pick ws-interactive"
								aria-current={isActive || undefined}
								onclick={() => {
									listOpen = false;
									select(tab.win);
								}}
							>
								<span class="tp-mark"><Icons name="terminal" size={16} /></span>
								<span class="tl-text">
									<span class="tp-name">{tab.name}</span>
									<span class="tl-sub ws-mono">{tab.detail || folderName(tab.win.cwd)}</span>
								</span>
								{#if isActive}<span class="tl-check"><Icons name="check" size={15} /></span>{/if}
							</button>
							<button
								type="button"
								class="tp-icon ws-interactive"
								aria-label={`Close ${tab.name}`}
								onclick={() => void terminalPanel.requestClose(tab.win)}
							>
								<Icons name="x" size={15} />
							</button>
						</div>
					{/each}
				</div>
				{#snippet footer()}
					<button
						type="button"
						class="tl-new ws-interactive"
						disabled={!reachable || terminalPanel.starting !== null}
						onclick={() => {
							listOpen = false;
							void terminalPanel.newShell();
						}}
					>
						<Icons name="plus" size={15} />
						<span>New terminal</span>
					</button>
				{/snippet}
			</BottomSheet>
		{/if}

		{#if stopped || resting}
			<div class="tp-empty">
				{#if active?.resting?.tier === 'frozen'}<Snowflake size={18} />{/if}
				<p>
					{active?.name || machine} is {stopped
						? 'stopped'
						: active?.resting?.tier === 'paused'
							? 'paused'
							: 'frozen'}
				</p>
				<button
					type="button"
					class="hk-btn-secondary hk-btn-sm"
					disabled={waking}
					onclick={() => void wake()}
				>
					{waking ? (stopped ? 'Starting…' : `${words.doing}…`) : stopped ? 'Start' : words.verb}
				</button>
			</div>
		{:else if shown}
			{#each views as id (`${machine}:${id}`)}
				<TerminalView
					{machine}
					windowId={id}
					shown={id === shownId}
					focusNonce={terminalPanel.focusNonce}
					touchKeys={mobile}
					onEnded={(ended) => terminalPanel.ended(ended)}
				/>
			{/each}
		{:else}
			<div class="tp-empty">
				{#if terminalPanel.starting}
					<p class="ws-text-shimmer">Opening…</p>
				{:else}
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						disabled={!reachable}
						onclick={() => void terminalPanel.newShell()}
					>
						New terminal
					</button>
				{/if}
			</div>
		{/if}
	</section>
{/if}

<ScriptDialog />

<ConfirmDialog
	open={closing !== null}
	title={closingTitle}
	description={closing?.cwd ? `It runs in ${closing.cwd}.` : undefined}
	confirmLabel="Stop and close"
	cancelLabel="Keep running"
	testid="terminal-close-dialog"
	onconfirm={() => {
		if (closing) void terminalPanel.close(closing);
	}}
	onclose={() => (terminalPanel.closing = null)}
/>

<style>
	.tp {
		position: relative;
		z-index: 20;
		display: flex;
		flex-direction: column;
		flex: none;
		min-width: 0;
		height: max(var(--tp-min), min(var(--tp-h), calc(100% - var(--tp-canvas))));
		background: var(--ws-term-bg);
	}

	.tp.is-max {
		flex: 1 1 auto;
		height: auto;
		min-height: 0;
	}

	.tp.is-mobile {
		position: fixed;
		inset: 0;
		z-index: 60;
		height: 100dvh;
	}

	/* The header's own top line is the edge; this is what takes the pointer. */
	.tp .tp-resize {
		position: absolute;
		inset: 0 0 auto;
		z-index: 2;
		background: transparent;
	}

	.tp .tp-resize:focus-visible {
		outline: none;
		background: var(--ws-ink-3);
	}

	/* The terminal must not select text while its edge moves. */
	.tp.is-dragging {
		user-select: none;
	}

	/* The same bar as over a file or a preview (FileInspector, PreviewInspector). */
	.tp-head {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
		box-sizing: border-box;
		height: 40px;
		padding: 0 8px 0 6px;
		border-top: 1px solid var(--ws-hairline);
		border-bottom: 1px solid var(--ws-border-strong);
		background: var(--ws-chrome-bg);
		container-type: inline-size;
		container-name: tp-head;
	}

	.tp-tabs {
		display: flex;
		align-items: center;
		gap: 2px;
		flex: 1 1 auto;
		min-width: 0;
		overflow-x: auto;
		scrollbar-width: none;
		/* A tab that is brought into view stops short of the faded edge. */
		scroll-padding-inline: 28px;
		--fade-l: 0px;
		--fade-r: 0px;
		mask-image: linear-gradient(
			to right,
			transparent,
			black var(--fade-l),
			black calc(100% - var(--fade-r)),
			transparent
		);
	}

	.tp-tabs.more-left {
		--fade-l: 24px;
	}

	.tp-tabs.more-right {
		--fade-r: 24px;
	}

	.tp-tabs::-webkit-scrollbar {
		display: none;
	}

	.tp-tab {
		display: inline-flex;
		align-items: center;
		flex: none;
		height: 30px;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
	}

	/* The file viewer's fill is 1.04:1 on this bar in the light; this one shows. */
	.tp-tab.is-active {
		background: var(--hk-active);
		color: var(--ws-ink);
	}

	.tp-tab-main {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 100%;
		max-width: 240px;
		padding: 0 9px;
		border: 0;
		border-radius: inherit;
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.tp-tab.is-active .tp-tab-main {
		padding-right: 4px;
	}

	.tp-mark {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}

	.tp-tab.is-active .tp-mark {
		color: var(--ws-ink-2);
	}

	.tp-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.tp-detail {
		overflow: hidden;
		text-overflow: ellipsis;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 400;
	}

	.tp-tab-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 20px;
		height: 20px;
		margin-right: 4px;
		padding: 0;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.tp-actions {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
		margin-left: auto;
	}

	.tp-sep {
		flex: none;
		width: 1px;
		height: 14px;
		margin: 0 3px;
		background: var(--ws-border-soft);
	}

	.tp-icon,
	.tp-app {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		box-sizing: border-box;
		min-width: 28px;
		height: 28px;
		padding: 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.tp-icon:disabled {
		opacity: 0.4;
		cursor: default;
	}

	.tp-app {
		gap: 5px;
		padding: 0 7px;
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
	}

	@media (hover: hover) and (pointer: fine) {
		.tp-tab:not(.is-active):hover,
		.tp-icon:hover:not(:disabled),
		.tp-app:hover,
		.tp-switch:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.tp-tab-close:hover {
			background: var(--hk-active);
			color: var(--ws-ink);
		}
	}

	.tp-tab-main:focus-visible,
	.tp-tab-close:focus-visible,
	.tp-icon:focus-visible,
	.tp-app:focus-visible,
	.tp-switch:focus-visible,
	.tl-pick:focus-visible,
	.tl-new:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	@container tp-head (max-width: 640px) {
		.tp-detail.is-folder,
		.tp-port {
			display: none;
		}
		.tp-app {
			padding: 0;
		}
		.tp-tab-main {
			gap: 5px;
			padding-left: 6px;
		}
		.tp-tab:not(.is-active) .tp-tab-main {
			padding-right: 6px;
		}
	}

	.tp-empty {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 10px;
		flex: 1 1 auto;
		min-height: 0;
		padding: 16px;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-md);
	}

	.tp-empty p {
		margin: 0;
	}

	/* A phone has one bar, as tall as Workspace's own, and 44px for a finger. */
	.is-mobile .tp-head {
		gap: 0;
		height: 48px;
		padding: 0 4px 0 2px;
		border-top: 0;
	}

	.is-mobile .tp-icon,
	.is-mobile .tp-app {
		width: 44px;
		height: 44px;
	}

	.is-mobile .tp-actions {
		gap: 0;
	}

	.tp-title {
		margin: 0;
		font-size: 15px;
		font-weight: 600;
		color: var(--ws-ink);
	}

	.tp-switch {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		flex: 0 1 auto;
		min-width: 0;
		height: 44px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 600;
		cursor: pointer;
	}

	.tp-switch .tp-detail {
		flex: none;
	}

	.tp-chev {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}

	.tp-count {
		flex: none;
		min-width: 18px;
		height: 18px;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		line-height: 18px;
		text-align: center;
	}

	.tl {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 0 8px 8px;
	}

	.tl-row {
		display: flex;
		align-items: center;
		border-radius: var(--ws-radius-sm);
	}

	.tl-row.is-active {
		background: var(--ws-selected-row-bg);
	}

	.tl-pick {
		display: flex;
		align-items: center;
		gap: 12px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 54px;
		padding: 0 4px 0 10px;
		border: 0;
		border-radius: inherit;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 15px;
		text-align: left;
		cursor: pointer;
	}

	.tl-text {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		gap: 1px;
		min-width: 0;
	}

	.tl-sub {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-size: 12px;
	}

	.tl-check {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink);
	}

	.tl-new {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 8px;
		width: 100%;
		min-height: 44px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		font: inherit;
		font-size: 15px;
		cursor: pointer;
	}

	.tl-new:disabled {
		opacity: 0.4;
		cursor: default;
	}
</style>
