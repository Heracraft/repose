<!--
  The head of a thread held in the dock beside the centre (DECISIONS I-2759).
  It is a thread's head, not a diff's: its status, its machine when that is
  not the centre's, its own menu, and the three things a side thread can do:
  move to the centre, take the whole width, or go.
-->
<script lang="ts">
	import { toast } from 'svelte-sonner';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { deleteThreadDescription } from '$lib/workspace/confirmCopy';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		SEPARATOR,
		contextMenuTarget,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { DESK_SIDE_DRAG_TYPE } from '$lib/workspace/deskTabs.svelte';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import { workspaceStore, type ThreadTarget } from '$lib/workspace/store.svelte';
	import InspectorHead from '../inspector/InspectorHead.svelte';
	import BranchCue from '../shell/BranchCue.svelte';
	import Icons from '../shell/Icons.svelte';
	import WorkMark from '../shell/WorkMark.svelte';

	let {
		threadTarget,
		fullWidth = false,
		focused = false,
		onPromote,
		onToggleFullWidth,
		onClose
	}: {
		threadTarget: ThreadTarget;
		fullWidth?: boolean;
		focused?: boolean;
		onPromote?: () => void;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
	} = $props();

	let detail = $derived(workspaceStore.getThreadDetail(threadTarget));
	let summary = $derived(workspaceStore.getThreadSummary(threadTarget));
	let title = $derived(detail?.title || summary?.title || 'Thread');
	let status = $derived(detail?.status ?? summary?.status ?? 'idle');
	let waiting = $derived(status === 'needs_you' || summary?.bucket === 'needs_you');
	let settled = $derived(detail?.settled ?? summary?.settled ?? false);
	let otherMachine = $derived(
		threadTarget.machine !== workspaceStore.activeMachineSlug ? threadTarget.machine : ''
	);

	let menuOpen = $state(false);
	let menuEl = $state<HTMLDivElement | null>(null);
	let renaming = $state(false);
	let renameDraft = $state('');
	let confirmDelete = $state(false);
	let deleting = $state(false);

	function onWindowClick(e: MouseEvent): void {
		if (menuOpen && menuEl && e.target instanceof Node && !menuEl.contains(e.target)) {
			menuOpen = false;
		}
	}

	function onWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape' && menuOpen) {
			e.preventDefault();
			e.stopPropagation();
			menuOpen = false;
		}
	}

	function find(): void {
		menuOpen = false;
		workspaceStore.setFocusedPane('split');
		workspaceStore.openFindInThread();
	}

	function startRename(): void {
		menuOpen = false;
		renameDraft = title;
		renaming = true;
	}

	async function commitRename(): Promise<void> {
		if (!renaming) return;
		renaming = false;
		const next = renameDraft.trim();
		if (!next || next === title) return;
		try {
			await workspaceStore.renameThread(next, threadTarget.machine, threadTarget.threadId);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Rename failed'));
		}
	}

	function toggleDone(): void {
		menuOpen = false;
		void workspaceStore.settleThread(threadTarget.machine, threadTarget.threadId, !settled);
	}

	function stop(): void {
		menuOpen = false;
		void workspaceStore.cancelTurn(threadTarget);
	}

	async function deleteThread(): Promise<void> {
		if (deleting) return;
		deleting = true;
		try {
			await workspaceStore.deleteThread(threadTarget.machine, threadTarget.threadId);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Delete failed'));
		} finally {
			deleting = false;
			confirmDelete = false;
		}
	}

	/** A right-click on the side thread's title: what the head's buttons and its "..." menu do. */
	function headContextMenu(): ContextMenuInput[] | null {
		menuOpen = false;
		if (renaming) return null;
		return [
			onPromote && {
				type: 'item',
				id: 'promote',
				label: 'Open in the centre',
				icon: 'promote',
				run: onPromote
			},
			{
				type: 'item',
				id: 'find',
				label: 'Find in thread',
				icon: 'search',
				shortcut: '⌘F',
				run: find
			},
			SEPARATOR,
			{ type: 'item', id: 'rename', label: 'Rename', icon: 'rename', run: startRename },
			{
				type: 'item',
				id: 'settle',
				label: settled ? 'Reopen' : 'Mark done',
				icon: settled ? 'undo' : 'check',
				run: toggleDone
			},
			status === 'working' && { type: 'item', id: 'stop', label: 'Stop', icon: 'stop', run: stop },
			SEPARATOR,
			onClose && { type: 'item', id: 'close', label: 'Close', icon: 'x', run: onClose },
			{
				type: 'item',
				id: 'delete',
				label: 'Delete',
				icon: 'trash',
				danger: true,
				// The dialog below asks first, as the "..." menu's row does.
				run: () => {
					confirmDelete = true;
				}
			}
		];
	}

	function autofocus(node: HTMLInputElement): void {
		requestAnimationFrame(() => {
			node.focus();
			node.select();
		});
	}
</script>

<svelte:window onclick={onWindowClick} onkeydowncapture={onWindowKey} />

<InspectorHead {fullWidth} {onToggleFullWidth} {onClose} class="sth">
	{#snippet left()}
		<!-- Dragged onto the header's tabs, the side thread takes the centre. -->
		<div
			class="sth-lead"
			class:is-focused={focused}
			data-testid="split-thread-head"
			use:contextMenuTarget={{ label: 'Thread actions', build: headContextMenu }}
			role="group"
			draggable={!renaming}
			ondragstart={(e) => {
				if (!e.dataTransfer) return;
				e.dataTransfer.setData(DESK_SIDE_DRAG_TYPE, `${threadTarget.machine}::${threadTarget.threadId}`);
				e.dataTransfer.setData('text/plain', title);
				e.dataTransfer.effectAllowed = 'move';
			}}
		>
			{#if status === 'working'}
				<span class="sth-mark" title="Working"><WorkMark thread size={12} /></span>
			{:else if waiting}
				<span class="sth-dot sth-dot--waiting" role="img" aria-label="Waiting on you"></span>
			{:else if status === 'error'}
				<span class="sth-dot sth-dot--error" role="img" aria-label="Failed"></span>
			{/if}
			{#if otherMachine}
				<span class="sth-machine ws-mono" title={`On ${otherMachine}`}>{otherMachine}</span>
			{/if}
			{#if renaming}
				<input
					type="text"
					class="sth-rename"
					use:autofocus
					bind:value={renameDraft}
					aria-label="Rename thread"
					onkeydown={(e) => {
						if (e.key === 'Enter') {
							e.preventDefault();
							void commitRename();
						} else if (e.key === 'Escape') {
							e.preventDefault();
							e.stopPropagation();
							renaming = false;
						}
					}}
					onblur={() => void commitRename()}
				/>
			{:else}
				<h2 class="sth-title" {title}>{title}</h2>
			{/if}
		</div>
	{/snippet}
	{#snippet actions()}
		<BranchCue thread={summary ?? detail} />
		<div class="sth-menu-wrap" bind:this={menuEl}>
			<button
				type="button"
				class="ws-head-btn ws-interactive"
				class:is-on={menuOpen}
				aria-label="Thread actions"
				title="Thread actions"
				aria-haspopup="menu"
				aria-expanded={menuOpen}
				data-testid="split-thread-menu"
				onclick={() => (menuOpen = !menuOpen)}
			>
				<Icons name="more" size={14} />
			</button>
			{#if menuOpen}
				<div class="sth-menu" role="menu">
					<button type="button" role="menuitem" class="sth-item ws-interactive" onclick={find}>
						<Icons name="search" size={13} />
						<span>Find in thread</span>
						<kbd class="sth-kbd">{formatShortcut('⌘F')}</kbd>
					</button>
					<button type="button" role="menuitem" class="sth-item ws-interactive" onclick={startRename}>
						<Icons name="edit" size={13} />
						<span>Rename</span>
					</button>
					{#if status === 'working'}
						<button type="button" role="menuitem" class="sth-item ws-interactive" onclick={stop}>
							<Icons name="stop" size={13} />
							<span>Stop</span>
						</button>
					{/if}
					<button type="button" role="menuitem" class="sth-item ws-interactive" onclick={toggleDone}>
						<Icons name="check" size={13} />
						<span>{settled ? 'Reopen' : 'Mark done'}</span>
					</button>
					<div class="sth-rule" role="separator"></div>
					<button
						type="button"
						role="menuitem"
						class="sth-item sth-item--danger ws-interactive"
						onclick={() => {
							menuOpen = false;
							confirmDelete = true;
						}}
					>
						<Icons name="trash" size={13} />
						<span>Delete</span>
					</button>
				</div>
			{/if}
		</div>
		{#if onPromote}
			<button
				type="button"
				class="ws-head-btn ws-interactive"
				aria-label="Open in the centre"
				title="Open in the centre"
				data-testid="split-thread-promote"
				onclick={onPromote}
			>
				<Icons name="promote" size={14} />
			</button>
		{/if}
	{/snippet}
</InspectorHead>

<ConfirmDialog
	open={confirmDelete}
	title="Delete thread?"
	description={deleteThreadDescription(title)}
	confirmLabel="Delete"
	busyLabel="Deleting…"
	tone="danger"
	busy={deleting}
	onconfirm={() => void deleteThread()}
	onclose={() => {
		if (!deleting) confirmDelete = false;
	}}
/>

<style>
	/* As the centre's head: its menus open over the thread's top fade, not under it. */
	:global(header.ws-ih.sth) {
		z-index: 25;
	}
	.sth-lead {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
	}
	/* The pane the keyboard is in reads in full ink; the other steps back. */
	.sth-title {
		flex: 0 1 auto;
		margin: 0;
		min-width: 0;
		font-size: 13.5px;
		line-height: 19px;
		font-weight: 600;
		letter-spacing: -0.015em;
		color: var(--ws-ink-2);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.sth-lead.is-focused .sth-title {
		color: var(--ws-ink);
	}
	.sth-mark {
		display: inline-flex;
		flex: none;
	}
	.sth-dot {
		flex: none;
		width: 6px;
		height: 6px;
		border-radius: 999px;
	}
	.sth-dot--waiting {
		background: var(--ws-status-approval);
	}
	.sth-dot--error {
		background: var(--hk-err-dot);
	}
	.sth-machine {
		flex: none;
		max-width: 120px;
		padding: 1px 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-chip-bg);
		color: var(--ws-ink-2);
		font-size: 11.5px;
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.sth-rename {
		flex: 1 1 0;
		min-width: 80px;
		height: 28px;
		padding: 0 8px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-field);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-base);
		font-weight: 500;
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.sth-menu-wrap {
		position: relative;
		display: inline-flex;
	}
	.sth-menu {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		min-width: 196px;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 60;
	}
	.sth-item {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		height: 32px;
		padding: 0 10px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-md);
		cursor: pointer;
		text-align: left;
	}
	.sth-item > span {
		flex: 1 1 auto;
	}
	.sth-item--danger {
		color: var(--hk-err);
	}
	.sth-kbd {
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
	}
	.sth-rule {
		height: 1px;
		margin: 4px 6px;
		background: var(--ws-border-soft);
	}
	@media (hover: hover) and (pointer: fine) {
		.sth-item:hover {
			background: var(--hk-hover);
		}
		.sth-item--danger:hover {
			background: var(--hk-err-wash);
		}
	}
</style>
