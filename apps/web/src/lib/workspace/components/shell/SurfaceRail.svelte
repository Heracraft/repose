<!--
  The surface rail: one fixed column on the window's right edge that opens and
  closes every surface beside a thread (DECISIONS I-2759). Preview, Files and
  Machine share the dock; a held side thread or commit gets an item while it
  is held; Terminal sits apart at the foot because its drawer opens below.

  The rail never moves and never collapses, so it stays on screen while a
  dock is expanded: the way sideways and the way back are always here.
-->
<script lang="ts">
	import { preloadNoVNC } from '$lib/workspace/api';
	import { deskSession } from '$lib/workspace/deskSession.svelte';
	import { countRunningApps, workspaceSelfPort } from '$lib/workspace/ports';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import {
		SEPARATOR,
		contextMenuStore,
		contextMenuTarget,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons, { type IconName } from './Icons.svelte';

	let mode = $derived(workspaceStore.inspectorMode);
	let machine = $derived(workspaceStore.activeMachine);

	let resting = $derived(
		Boolean(
			machine &&
				((machine.state === 'running' && machine.resting) ||
					machine.state === 'stopped' ||
					machine.state === 'destroyed')
		)
	);
	let portsCount = $derived(
		resting ? 0 : countRunningApps(workspaceStore.ports, workspaceSelfPort())
	);
	let machineAlert = $derived(
		workspaceStore.brokenConnectorsCount > 0 || machine?.state === 'error'
	);
	let fileCount = $derived(workspaceStore.openFileTabs.length);

	let side = $derived(workspaceStore.sideThread);
	let sideSummary = $derived(workspaceStore.splitThreadSummary);
	let sideDetail = $derived(workspaceStore.splitThread);
	let sideTitle = $derived(sideDetail?.title || sideSummary?.title || 'Thread');
	let commit = $derived(workspaceStore.commitProof);

	let terminalsRunning = $derived(resting ? 0 : terminalPanel.runningCount);

	// What the shown thread's agent put beside it, by the surface it opens in. A click on that
	// surface opens it; until then it is a count and nothing moves.
	let stagedFiles = $derived(deskSession.unseen('file').length);
	let stagedPorts = $derived(deskSession.unseen('port').length);
	let stagedThreads = $derived(deskSession.unseen('thread'));
	let stagedCommits = $derived(deskSession.unseen('commit'));

	function fromAgent(n: number): string {
		return `${n} from the agent`;
	}

	function togglePreview(): void {
		if (deskSession.openStaged('port')) return;
		if (mode === 'preview') workspaceStore.inspectorMode = null;
		else workspaceStore.openInspector('preview');
	}

	function toggleBrowser(): void {
		if (mode === 'browser') {
			workspaceStore.inspectorMode = null;
		} else {
			void preloadNoVNC().catch(() => {});
			workspaceStore.openBrowser();
		}
	}

	function toggleFiles(): void {
		if (deskSession.openStaged('file')) return;
		if (mode === 'file') {
			workspaceStore.inspectorMode = null;
		} else if (workspaceStore.openFileTabs.length === 0) {
			workspaceStore.openFile('', { pin: true });
		} else {
			workspaceStore.openInspector('file');
		}
	}

	function toggle(target: 'machine' | 'commit'): void {
		if (mode === target) workspaceStore.inspectorMode = null;
		else workspaceStore.openInspector(target);
	}

	// A clicked item's label steps aside until the pointer leaves: it would cover the pane head it just opened.
	// An open context menu hushes every label too: the label would show beside the menu.
	let hushed = $state<string | null>(null);

	function toggleSide(): void {
		if (deskSession.openStaged('thread')) return;
		if (mode === 'thread') workspaceStore.inspectorMode = null;
		else workspaceStore.showSideThread();
	}

	function toggleCommit(): void {
		if (deskSession.openStaged('commit')) return;
		toggle('commit');
	}

	/** Every surface as a checked row: checked while it shows. A menu of checks draws no icons. */
	function surfacesContextMenu(): ContextMenuInput[] {
		const row = (
			id: string,
			label: string,
			checked: boolean,
			run: () => void,
			shortcut?: string
		): ContextMenuInput => ({ type: 'item', id, label, checked, shortcut, run });
		const held = commit;
		return [
			row('preview', 'Preview', mode === 'preview', togglePreview, shortcutPrefs.primaryCombo('preview')),
			row('browser', 'Browser', mode === 'browser', toggleBrowser),
			row('files', 'Files', mode === 'file', toggleFiles, shortcutPrefs.primaryCombo('files')),
			row('machine', 'Machine', mode === 'machine', () => toggle('machine'), shortcutPrefs.primaryCombo('machine')),
			side && row('thread', sideTitle, mode === 'thread', toggleSide),
			held &&
				row(
					'commit',
					held.goalLead ? 'All changes' : `Commit ${held.sha.slice(0, 7)}`,
					mode === 'commit',
					toggleCommit
				),
			SEPARATOR,
			row('terminal', 'Terminal', terminalPanel.open, () => terminalPanel.toggle(), shortcutPrefs.primaryCombo('terminal'))
		];
	}

	/** The held side thread's own item: where it goes next. */
	function sideThreadContextMenu(): ContextMenuInput[] | null {
		if (!workspaceStore.sideThread) return null;
		return [
			{
				type: 'item',
				id: 'promote',
				label: 'Open in the centre',
				icon: 'promote',
				run: () => workspaceStore.promoteSideThread()
			},
			{
				type: 'item',
				id: 'close',
				label: 'Close',
				icon: 'x',
				run: () => workspaceStore.closeSideThread()
			}
		];
	}
</script>

{#snippet item(opts: {
	icon: IconName;
	label: string;
	shortcut?: string;
	on: boolean;
	run: () => void;
	testid: string;
	count?: number;
	/** Things the thread's agent put here that you have not opened. */
	staged?: number;
	alert?: boolean;
	detail?: string;
	onPreload?: () => void;
	menu?: { label: string; build: () => ContextMenuInput[] | null };
})}
	<button
		type="button"
		class="sr-item ws-interactive"
		class:is-on={opts.on}
		class:is-hushed={hushed === opts.testid || contextMenuStore.isOpen}
		aria-pressed={opts.on}
		aria-label={opts.label}
		aria-describedby={opts.detail ? `${opts.testid}-detail` : undefined}
		data-testid={opts.testid}
		use:contextMenuTarget={opts.menu}
		onpointerenter={opts.onPreload}
		onpointerdown={opts.onPreload}
		onclick={() => {
			hushed = opts.testid;
			opts.run();
		}}
		onpointerleave={() => {
			if (hushed === opts.testid) hushed = null;
		}}
	>
		<Icons name={opts.icon} size={16} />
		{#if opts.staged}
			<span class="sr-count sr-count--staged ws-tabular" data-testid={`${opts.testid}-staged`}>
				{opts.staged > 9 ? '9+' : opts.staged}
			</span>
		{:else if opts.count}
			<span class="sr-count ws-tabular">
				{opts.count > 99 ? '99+' : opts.count}
			</span>
		{:else if opts.alert}
			<span class="sr-dot sr-dot--alert" aria-hidden="true"></span>
		{/if}
		<span class="sr-tip" role="tooltip">
			<span class="sr-tip-label">{opts.label}</span>
			{#if opts.detail}<span class="sr-tip-detail" id={`${opts.testid}-detail`}>{opts.detail}</span>{/if}
			{#if opts.shortcut}<kbd class="sr-tip-kbd">{formatShortcut(opts.shortcut)}</kbd>{/if}
		</span>
	</button>
{/snippet}

<nav
	class="sr"
	aria-label="Surfaces"
	data-testid="surface-rail"
	use:contextMenuTarget={{ label: 'Surfaces', build: surfacesContextMenu }}
>
	<div class="sr-group">
		{@render item({
			icon: 'globe',
			label: 'Preview',
			shortcut: shortcutPrefs.primaryCombo('preview'),
			on: mode === 'preview',
			run: togglePreview,
			testid: 'surface-preview',
			count: portsCount,
			staged: stagedPorts,
			detail:
				stagedPorts > 0
					? fromAgent(stagedPorts)
					: portsCount > 0
						? `${portsCount} ${portsCount === 1 ? 'port' : 'ports'}`
						: undefined
		})}
		{@render item({
			icon: 'compass',
			label: 'Browser',
			on: mode === 'browser',
			run: toggleBrowser,
			onPreload: () => void preloadNoVNC().catch(() => {}),
			testid: 'surface-browser'
		})}
		{@render item({
			icon: 'folder',
			label: 'Files',
			shortcut: shortcutPrefs.primaryCombo('files'),
			on: mode === 'file',
			run: toggleFiles,
			testid: 'surface-files',
			count: fileCount,
			staged: stagedFiles,
			detail:
				stagedFiles > 0 ? fromAgent(stagedFiles) : fileCount > 0 ? `${fileCount} open` : undefined
		})}
		{@render item({
			icon: 'cpu',
			label: 'Machine',
			shortcut: shortcutPrefs.primaryCombo('machine'),
			on: mode === 'machine',
			run: () => toggle('machine'),
			testid: 'surface-machine',
			alert: machineAlert
		})}
		{#if side || commit || stagedThreads.length > 0 || stagedCommits.length > 0}
			<span class="sr-rule" aria-hidden="true"></span>
		{/if}
		{#if side || stagedThreads.length > 0}
			{@render item({
				icon: 'thread-side',
				label: side ? sideTitle : 'Threads',
				on: mode === 'thread',
				run: toggleSide,
				testid: 'surface-thread',
				staged: stagedThreads.length,
				detail: stagedThreads.length > 0 ? fromAgent(stagedThreads.length) : 'Side thread',
				menu: { label: 'Side thread', build: sideThreadContextMenu }
			})}
		{/if}
		{#if commit || stagedCommits.length > 0}
			{@render item({
				icon: 'diff',
				label: commit
					? commit.goalLead
						? 'All changes'
						: `Commit ${commit.sha.slice(0, 7)}`
					: `Commit ${stagedCommits[0]?.sha?.slice(0, 7) ?? ''}`,
				on: mode === 'commit',
				run: toggleCommit,
				testid: 'surface-commit',
				staged: stagedCommits.length,
				detail: stagedCommits.length > 0 ? fromAgent(stagedCommits.length) : undefined
			})}
		{/if}
	</div>

	<div class="sr-group sr-group--foot">
		{@render item({
			icon: 'terminal',
			label: 'Terminal',
			shortcut: shortcutPrefs.primaryCombo('terminal'),
			on: terminalPanel.open,
			run: () => terminalPanel.toggle(),
			testid: 'surface-terminal',
			count: terminalsRunning,
			detail: terminalsRunning > 0 ? `${terminalsRunning} running` : undefined
		})}
	</div>
</nav>

<style>
	.sr {
		position: relative;
		z-index: 35;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: space-between;
		flex: none;
		width: var(--ws-surface-rail-w, 44px);
		height: 100%;
		box-sizing: border-box;
		padding: 8px 0;
		border-left: 1px solid var(--ws-hairline);
	}

	.sr-group {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 4px;
	}

	.sr-rule {
		width: 16px;
		height: 1px;
		margin: 4px 0;
		background: var(--ws-border-soft);
	}

	.sr-item {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		padding: 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.sr-item.is-on {
		background: var(--ws-selected-row-bg);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.sr-item:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.sr-item:active {
		transform: scale(0.96);
	}
	@media (hover: hover) and (pointer: fine) {
		.sr-item:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.sr-item.is-on:hover {
			background: var(--ws-selected-row-bg);
		}
	}

	/* A count sits on the item's corner, ringed in the rail's ground so it reads apart from the glyph. */
	.sr-count {
		position: absolute;
		top: -3px;
		right: -4px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 15px;
		height: 15px;
		box-sizing: border-box;
		padding: 0 3px;
		border: 1.5px solid var(--ws-rail-bg);
		border-radius: 999px;
		background: var(--ws-badge-count-bg);
		color: var(--ws-ink-2);
		font-size: 9.5px;
		font-weight: 600;
		line-height: 1;
		pointer-events: none;
	}

	/* From the thread's agent, not yet opened: the one count in ink. */
	.sr-count--staged {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	.sr-dot {
		position: absolute;
		top: 4px;
		right: 4px;
		width: 6px;
		height: 6px;
		border-radius: 999px;
		pointer-events: none;
	}
	.sr-dot--alert {
		background: var(--hk-err-dot);
	}

	/* The label, to the left of the item, after a short rest so a pass across the rail shows none. */
	.sr-tip {
		position: absolute;
		top: 50%;
		right: calc(100% + 10px);
		display: inline-flex;
		align-items: center;
		gap: 8px;
		max-width: 280px;
		height: 26px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		opacity: 0;
		visibility: hidden;
		transform: translate(4px, -50%);
		pointer-events: none;
		transition:
			opacity 100ms var(--ws-ease-out, ease-out),
			transform 100ms var(--ws-ease-out, ease-out),
			visibility 0s linear 100ms;
	}
	.sr-tip-label {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.sr-tip-detail {
		flex: none;
		color: var(--ws-ink-3);
		font-weight: 400;
	}
	.sr-tip-kbd {
		flex: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}
	.sr-item:focus-visible .sr-tip {
		opacity: 1;
		visibility: visible;
		transform: translate(0, -50%);
		transition-delay: 0s;
	}
	@media (hover: hover) and (pointer: fine) {
		.sr-item:hover .sr-tip {
			opacity: 1;
			visibility: visible;
			transform: translate(0, -50%);
			transition-delay: 350ms, 350ms, 350ms;
		}
	}
	.sr-item.is-hushed .sr-tip {
		display: none;
	}
	@media (prefers-reduced-motion: reduce) {
		.sr-tip {
			transition: none;
		}
	}
</style>
