<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { fileTreeEntryMenu } from '$lib/workspace/inspectorContextMenus';
	import type { FsEntry, FsKind } from '$lib/workspace/types';
	import Icons, { type IconName } from '../../shell/Icons.svelte';

	let {
		machine,
		rootPath = '',
		worktree,
		activePath = '',
		onSelectFile,
		onOpenFolder
	}: {
		machine: string;
		rootPath?: string;
		worktree?: string;
		activePath?: string;
		onSelectFile: (entry: FsEntry) => void;
		/** Shows a folder in the main pane. */
		onOpenFolder?: (entry: FsEntry) => void;
	} = $props();

	let filter = $state('');
	let loadingRoot = $state(false);
	let rootEntries = $state<FsEntry[]>([]);
	let resolvedRootPath = $state('');
	let expanded = $state<Record<string, boolean>>({});
	let childrenByPath = $state<Record<string, FsEntry[]>>({});
	let loadingDir = $state<Record<string, boolean>>({});

	$effect(() => {
		const m = machine;
		const rp = rootPath;
		const wt = worktree;
		if (!m) return;
		const controller = new AbortController();
		loadingRoot = true;
		api
			.getMachineFS(m, { path: rp || undefined, worktree: wt, limit: 250 }, controller.signal)
			.then((res) => {
				if (controller.signal.aborted) return;
				if (res.kind === 'dir') {
					resolvedRootPath = res.path;
					rootEntries = res.entries ?? [];
				} else if (res.parent_path) {
					return api
						.getMachineFS(m, { path: res.parent_path, worktree: wt, limit: 250 }, controller.signal)
						.then((parentRes) => {
							if (controller.signal.aborted) return;
							resolvedRootPath = parentRes.path;
							rootEntries = parentRes.entries ?? [];
						});
				}
			})
			.catch(() => {
				if (!controller.signal.aborted) {
					rootEntries = [];
				}
			})
			.finally(() => {
				if (!controller.signal.aborted) {
					loadingRoot = false;
				}
			});
		return () => controller.abort();
	});

	async function toggleDir(entry: FsEntry): Promise<void> {
		const isOpen = Boolean(expanded[entry.path]);
		if (isOpen) {
			expanded = { ...expanded, [entry.path]: false };
			return;
		}
		expanded = { ...expanded, [entry.path]: true };
		if (childrenByPath[entry.path] || loadingDir[entry.path]) return;
		loadingDir = { ...loadingDir, [entry.path]: true };
		try {
			const res = await api.getMachineFS(machine, {
				path: entry.path,
				worktree,
				limit: 200
			});
			childrenByPath = { ...childrenByPath, [entry.path]: res.entries ?? [] };
		} catch {
			childrenByPath = { ...childrenByPath, [entry.path]: [] };
		} finally {
			loadingDir = { ...loadingDir, [entry.path]: false };
		}
	}

	async function download(entry: FsEntry): Promise<void> {
		try {
			await api.downloadFsFile(machine, entry.path, entry.name, worktree);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Download failed');
		}
	}

	function entryMenu(entry: FsEntry): ContextMenuInput[] | 'native' {
		return fileTreeEntryMenu(
			entry,
			{ expanded: Boolean(expanded[entry.path]) },
			{
				open: () => onSelectFile(entry),
				toggle: () => void toggleDir(entry),
				openFolder: () => onOpenFolder?.(entry),
				download: () => download(entry)
			}
		);
	}
	function entryIcon(kind: FsKind, blocked?: boolean): IconName {
		if (blocked) return 'lock';
		if (kind === 'dir') return 'folder';
		if (kind === 'image' || kind === 'svg') return 'image';
		if (kind === 'markdown') return 'file-text';
		return 'file';
	}

	function filterList(list: FsEntry[], q: string): FsEntry[] {
		if (!q) return list;
		return list.filter((e) => {
			if (e.name.toLowerCase().includes(q)) return true;
			const kids = childrenByPath[e.path];
			return Boolean(kids && filterList(kids, q).length > 0);
		});
	}

	const normalizedFilter = $derived(filter.trim().toLowerCase());
	const visibleRoot = $derived(filterList(rootEntries, normalizedFilter));
</script>

{#snippet renderTree(entries: FsEntry[], depth: number)}
	{#each entries as entry (entry.path)}
		{@const isDir = entry.kind === 'dir'}
		{@const isOpen = Boolean(expanded[entry.path])}
		{@const isActive = entry.path === activePath}
		<div class="ftd-node">
			{#if entry.blocked}
				<div
					class="ftd-row is-blocked"
					style:padding-left={`${8 + depth * 14}px`}
					aria-disabled="true"
					title="Protected"
					use:contextMenuTarget={() => entryMenu(entry)}
				>
					<span class="ftd-chev-spacer"></span>
					<span class="ftd-icon"><Icons name="lock" size={13} /></span>
					<span class="ftd-name">{entry.name}</span>
				</div>
			{:else}
				<button
					type="button"
					class="ftd-row ws-interactive"
					class:is-active={isActive}
					style:padding-left={`${8 + depth * 14}px`}
					title={entry.path}
					use:contextMenuTarget={{ label: 'File actions', build: () => entryMenu(entry) }}
					onclick={() => {
						if (isDir) {
							void toggleDir(entry);
						} else {
							onSelectFile(entry);
						}
					}}
				>
					{#if isDir}
						<span class="ftd-chev">
							<Icons name={isOpen ? 'chevron-down' : 'chevron-right'} size={11} />
						</span>
					{:else}
						<span class="ftd-chev-spacer"></span>
					{/if}
					<span class="ftd-icon"><Icons name={entryIcon(entry.kind)} size={13} /></span>
					<span class="ftd-name">{entry.name}</span>
					{#if entry.git_status}
						<span class="ftd-git ws-mono">{entry.git_status}</span>
					{/if}
				</button>
			{/if}

			{#if isDir && isOpen}
				{#if loadingDir[entry.path]}
					<div class="ftd-loading" style:padding-left={`${26 + depth * 14}px`}><span class="ws-text-shimmer">Loading…</span></div>
				{:else}
					{@const kids = filterList(childrenByPath[entry.path] ?? [], normalizedFilter)}
					{#if kids.length > 0}
						{@render renderTree(kids, depth + 1)}
					{:else}
						<div class="ftd-loading" style:padding-left={`${26 + depth * 14}px`}>Empty</div>
					{/if}
				{/if}
			{/if}
		</div>
	{/each}
{/snippet}

<aside class="ftd-root" aria-label="File tree">
	<div class="ftd-head">
		<div class="ftd-search">
			<span class="ftd-search-icon" aria-hidden="true">
				<Icons name="search" size={12} />
			</span>
			<input
				type="text"
				class="ftd-input"
				bind:value={filter}
				placeholder="Filter tree…"
				aria-label="Filter file tree"
				autocomplete="off"
				spellcheck="false"
			/>
		</div>
	</div>

	<div class="ftd-body ws-scroll">
		{#if loadingRoot && rootEntries.length === 0}
			<div class="ftd-loading ftd-loading--root"><span class="ws-text-shimmer">Loading files…</span></div>
		{:else if visibleRoot.length === 0}
			<div class="ftd-loading ftd-loading--root">No matching files</div>
		{:else}
			{@render renderTree(visibleRoot, 0)}
		{/if}
	</div>

	{#if resolvedRootPath}
		<div class="ftd-foot ws-mono" title={resolvedRootPath}>
			{resolvedRootPath.split('/').slice(-2).join('/')}
		</div>
	{/if}
</aside>

<style>
	.ftd-root {
		display: flex;
		flex-direction: column;
		width: 240px;
		flex: none;
		min-height: 0;
		border-left: 1px solid var(--ws-border-soft);
		background: var(--ws-rail-bg);
	}

	.ftd-head {
		padding: 8px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.ftd-search {
		display: flex;
		align-items: center;
		gap: 6px;
		height: 28px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
	}
	.ftd-search:focus-within {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ftd-search-icon {
		color: var(--ws-ink-3);
		display: inline-flex;
		flex: none;
	}

	.ftd-input {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		outline: none;
	}
	.ftd-input::placeholder {
		color: var(--ws-ink-muted);
	}

	.ftd-body {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		padding: 6px 4px;
	}

	.ftd-row {
		display: flex;
		align-items: center;
		gap: 5px;
		width: 100%;
		height: 28px;
		padding-right: 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	.ftd-row.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
		color: var(--ws-ink);
		font-weight: 500;
	}
	@media (hover: hover) and (pointer: fine) {
		.ftd-row:hover:not(.is-blocked) {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
	}
	@media (pointer: coarse) {
		.ftd-input {
			font-size: 16px;
		}
	}
	.ftd-row.is-blocked {
		color: var(--ws-ink-muted);
		cursor: default;
	}

	.ftd-chev,
	.ftd-chev-spacer {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 12px;
		flex: none;
		color: var(--ws-ink-3);
	}

	.ftd-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}

	.ftd-name {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ftd-git {
		font-size: 10.5px;
		font-weight: 600;
		color: var(--ws-ink-3);
		flex: none;
	}

	.ftd-loading {
		padding: 4px 8px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.ftd-loading--root {
		padding: 16px 10px;
		text-align: center;
	}

	.ftd-foot {
		padding: 6px 10px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: 10.5px;
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		flex: none;
	}
</style>
