<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import {
		folderEntryMenu,
		folderMenu,
		galleryCardMenu
	} from '$lib/workspace/inspectorContextMenus';
	import {
		formatFileBytes,
		formatFileMtime,
		fsBlobCache,
		splitMiddleEllipsis
	} from '$lib/workspace/fs';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { AttachmentRef, FsEntry, FsKind, FsResponse } from '$lib/workspace/types';
	import AttachmentLightbox from '../../canvas/AttachmentLightbox.svelte';
	import Icons, { type IconName } from '../../shell/Icons.svelte';

	type SortKey = 'name' | 'size' | 'mtime';

	let {
		machine,
		data,
		showHidden = false,
		loadingMore = false,
		worktree,
		onToggleHidden,
		onOpenEntry,
		onNavigateParent,
		onLoadMore,
		onRefresh
	}: {
		machine: string;
		data: FsResponse;
		showHidden?: boolean;
		loadingMore?: boolean;
		/** The checkout the folder was opened in, for a file opened or downloaded from here. */
		worktree?: string;
		onToggleHidden: () => void;
		onOpenEntry: (entry: FsEntry) => void;
		onNavigateParent: (parentPath: string) => void;
		onLoadMore?: () => void;
		/** Reads the folder again. */
		onRefresh?: () => void;
	} = $props();

	const MAX_THUMB_BYTES = 5 * 1024 * 1024;
	const MAX_CONCURRENT_THUMBS = 4;

	let filterQuery = $state('');
	let sortKey = $state<SortKey>('name');
	let sortDir = $state<'asc' | 'desc'>('asc');

	let thumbUrls = $state<Record<string, string>>({});
	let thumbErrors = $state<Record<string, boolean>>({});
	let lightboxOpen = $state(false);
	let lightboxIndex = $state(0);

	// Non-reactive concurrency queue for lazy gallery thumbnails.
	let activeThumbFetches = 0;
	const thumbQueue: FsEntry[] = [];
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive internal queue, never rendered
	const queuedPaths = new Set<string>();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive internal cache, mutated inside effect
	const seenThumbEntries = new Map<string, FsEntry>();
	let thumbAbort = new AbortController();
	let lastDirKey = '';

	const entries = $derived(data.entries ?? []);

	const filteredEntries = $derived.by(() => {
		const q = filterQuery.trim().toLowerCase();
		const list = q
			? entries.filter((e) => e.name.toLowerCase().includes(q))
			: entries;
		return [...list].sort((a, b) => {
			// Folders always stay grouped before files.
			const aDir = a.kind === 'dir' ? 0 : 1;
			const bDir = b.kind === 'dir' ? 0 : 1;
			if (aDir !== bDir) return aDir - bDir;

			let cmp = 0;
			if (sortKey === 'name') {
				cmp = a.name.localeCompare(b.name, undefined, { sensitivity: 'base', numeric: true });
			} else if (sortKey === 'size') {
				cmp = (a.size_bytes ?? 0) - (b.size_bytes ?? 0);
			} else if (sortKey === 'mtime') {
				const at = a.mtime ? Date.parse(a.mtime) : 0;
				const bt = b.mtime ? Date.parse(b.mtime) : 0;
				cmp = at - bt;
			}
			return sortDir === 'asc' ? cmp : -cmp;
		});
	});

	const galleryEntries = $derived(
		filteredEntries.filter((e) => !e.blocked && (e.kind === 'image' || e.kind === 'svg'))
	);

	const lightboxImages = $derived<AttachmentRef[]>(
		galleryEntries.map((e) => ({
			id: e.path,
			name: e.name,
			path: e.path,
			mime: e.mime,
			size_bytes: e.size_bytes,
			is_image: true,
			preview_url: thumbUrls[e.path] || ''
		}))
	);

	const totalCount = $derived(data.total_entries ?? entries.length);
	const hasMore = $derived(entries.length < totalCount);

	// Abort any in-flight thumbnail fetches when this folder view unmounts.
	$effect(() => {
		return () => {
			thumbAbort.abort();
			thumbQueue.length = 0;
			queuedPaths.clear();
			seenThumbEntries.clear();
		};
	});

	// Sync thumbnail state on directory changes while preserving state & re-queueing visible
	// uncached images on same-path refreshes (Hidden toggle, Refresh, Load more, git.updated).
	$effect(() => {
		const m = machine;
		const dirPath = data.path;
		const list = data.entries ?? [];
		const dirKey = `${m}\0${dirPath}`;
		const isInitial = lastDirKey === '';
		const dirChanged = !isInitial && dirKey !== lastDirKey;
		lastDirKey = dirKey;

		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup inside effect
		const currentImages = new Map<string, FsEntry>();
		for (const e of list) {
			if (!e.blocked && (e.kind === 'image' || e.kind === 'svg')) {
				currentImages.set(e.path, e);
			}
		}

		for (const path of Array.from(seenThumbEntries.keys())) {
			const fresh = currentImages.get(path);
			if (fresh) {
				seenThumbEntries.set(path, fresh);
			} else {
				seenThumbEntries.delete(path);
			}
		}

		if (dirChanged) {
			filterQuery = '';
			thumbAbort.abort();
			thumbAbort = new AbortController();
			thumbQueue.length = 0;
			queuedPaths.clear();

			const seeded: Record<string, string> = {};
			for (const [path] of currentImages) {
				const cached = fsBlobCache.get(`${m}:raw:${path}`);
				if (cached) seeded[path] = cached.url;
			}
			thumbUrls = seeded;
			thumbErrors = {};

			for (const [path, entry] of seenThumbEntries) {
				if (!seeded[path]) {
					requestThumb(entry);
				}
			}
			return;
		}

		if (thumbAbort.signal.aborted) {
			thumbAbort = new AbortController();
		}

		const prevUrls = untrack(() => thumbUrls);
		const prevErrors = untrack(() => thumbErrors);
		let urlsChanged = false;
		const nextUrls: Record<string, string> = { ...prevUrls };
		for (const [path] of currentImages) {
			if (!nextUrls[path]) {
				const cached = fsBlobCache.get(`${m}:raw:${path}`);
				if (cached) {
					nextUrls[path] = cached.url;
					urlsChanged = true;
				}
			}
		}
		if (urlsChanged) {
			thumbUrls = nextUrls;
		}

		let errorsChanged = false;
		const nextErrors: Record<string, boolean> = {};
		for (const [path, failed] of Object.entries(prevErrors)) {
			const entry = currentImages.get(path);
			if (failed && entry && entry.size_bytes > MAX_THUMB_BYTES) {
				nextErrors[path] = true;
			} else if (failed) {
				errorsChanged = true;
			}
		}
		if (errorsChanged) {
			thumbErrors = nextErrors;
		}

		for (const [path, entry] of seenThumbEntries) {
			if (!nextUrls[path] && !nextErrors[path]) {
				requestThumb(entry);
			}
		}
		pumpThumbQueue();
	});

	function pumpThumbQueue(): void {
		const controller = thumbAbort;
		if (controller.signal.aborted) return;
		const m = untrack(() => machine);
		while (activeThumbFetches < MAX_CONCURRENT_THUMBS && thumbQueue.length > 0) {
			const next = thumbQueue.shift();
			if (!next) break;
			const alreadyHandled = untrack(() => Boolean(thumbUrls[next.path] || thumbErrors[next.path]));
			if (alreadyHandled) {
				queuedPaths.delete(next.path);
				continue;
			}
			if (next.size_bytes > MAX_THUMB_BYTES) {
				queuedPaths.delete(next.path);
				thumbErrors = { ...untrack(() => thumbErrors), [next.path]: true };
				continue;
			}
			const cacheKey = `${m}:raw:${next.path}`;
			const cached = fsBlobCache.get(cacheKey);
			if (cached) {
				queuedPaths.delete(next.path);
				thumbUrls = { ...untrack(() => thumbUrls), [next.path]: cached.url };
				continue;
			}
			activeThumbFetches += 1;
			void api
				.fetchFsRawBlob(m, next.path, { signal: controller.signal })
				.then(({ blob, etag }) => {
					if (controller.signal.aborted) return;
					const stored = fsBlobCache.set(cacheKey, blob, etag);
					thumbUrls = { ...untrack(() => thumbUrls), [next.path]: stored.url };
				})
				.catch(() => {
					if (!controller.signal.aborted) {
						thumbErrors = { ...untrack(() => thumbErrors), [next.path]: true };
					}
				})
				.finally(() => {
					queuedPaths.delete(next.path);
					if (activeThumbFetches > 0) activeThumbFetches -= 1;
					pumpThumbQueue();
				});
		}
	}

	function requestThumb(entry: FsEntry): void {
		const alreadyHandled = untrack(() => Boolean(thumbUrls[entry.path] || thumbErrors[entry.path]));
		if (alreadyHandled || queuedPaths.has(entry.path)) return;
		queuedPaths.add(entry.path);
		thumbQueue.push(entry);
		pumpThumbQueue();
	}

	function observeThumb(
		node: HTMLElement,
		entry: FsEntry
	): { update: (next: FsEntry) => void; destroy: () => void } {
		let current = entry;
		if (typeof IntersectionObserver === 'undefined') {
			seenThumbEntries.set(current.path, current);
			requestThumb(current);
			return {
				update(next: FsEntry) {
					if (next.path !== current.path) {
						seenThumbEntries.delete(current.path);
					}
					current = next;
					seenThumbEntries.set(current.path, current);
					requestThumb(current);
				},
				destroy() {
					seenThumbEntries.delete(current.path);
				}
			};
		}
		let intersected = false;
		const io = new IntersectionObserver(
			(obsEntries) => {
				for (const item of obsEntries) {
					if (item.isIntersecting) {
						intersected = true;
						seenThumbEntries.set(current.path, current);
						requestThumb(current);
						io.disconnect();
						break;
					}
				}
			},
			{ rootMargin: '140px' }
		);
		io.observe(node);
		return {
			update(next: FsEntry) {
				if (next.path !== current.path) {
					seenThumbEntries.delete(current.path);
					intersected = false;
					io.observe(node);
				}
				current = next;
				if (intersected) {
					seenThumbEntries.set(current.path, current);
					requestThumb(current);
				}
			},
			destroy() {
				io.disconnect();
				seenThumbEntries.delete(current.path);
			}
		};
	}

	function toggleSort(key: SortKey): void {
		if (sortKey === key) {
			sortDir = sortDir === 'asc' ? 'desc' : 'asc';
		} else {
			sortKey = key;
			sortDir = key === 'name' ? 'asc' : 'desc';
		}
	}

	function kindIcon(kind: FsKind, blocked?: boolean): IconName {
		if (blocked) return 'lock';
		switch (kind) {
			case 'dir':
				return 'folder';
			case 'image':
			case 'svg':
				return 'image';
			case 'markdown':
				return 'file-text';
			case 'audio':
				return 'music';
			case 'video':
				return 'film';
			case 'html':
				return 'code';
			default:
				return 'file';
		}
	}

	function showInLightbox(idx: number): void {
		for (const item of galleryEntries) {
			requestThumb(item);
		}
		lightboxIndex = idx;
		lightboxOpen = true;
	}

	function openGalleryLightbox(idx: number, e: MouseEvent): void {
		e.stopPropagation();
		showInLightbox(idx);
	}

	async function download(entry: FsEntry): Promise<void> {
		try {
			await api.downloadFsFile(machine, entry.path, entry.name, worktree);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Download failed');
		}
	}

	function entryMenu(entry: FsEntry): ContextMenuInput[] | 'native' {
		return folderEntryMenu(entry, {
			open: () => onOpenEntry(entry),
			keepOpen: () => workspaceStore.openFile(entry.path, { pin: true, worktree }),
			download: () => download(entry)
		});
	}

	function cardMenu(entry: FsEntry): ContextMenuInput[] {
		const path = entry.path;
		return galleryCardMenu(
			entry,
			{ thumbLoaded: Boolean(thumbUrls[path]) },
			{
				open: () => onOpenEntry(entry),
				view: () => {
					const idx = galleryEntries.findIndex((e) => e.path === path);
					if (idx >= 0) showInLightbox(idx);
				},
				download: () => download(entry)
			}
		);
	}

	function blankMenu(): ContextMenuInput[] {
		const parent = data.parent_path;
		return folderMenu(
			{ path: data.path, hasParent: Boolean(parent), showHidden, sortKey },
			{
				openParent: () => onNavigateParent(parent),
				refresh: onRefresh,
				toggleHidden: onToggleHidden,
				sortBy: toggleSort
			}
		);
	}
</script>

<div class="ffv-root">
	<div class="ffv-bar">
		{#if data.parent_path}
			<button
				type="button"
				class="ffv-btn ws-interactive"
				title="Open parent folder"
				aria-label="Open parent folder"
				onclick={() => onNavigateParent(data.parent_path)}
			>
				<Icons name="arrow-up" size={13} />
				<span class="ffv-btn-label">Up</span>
			</button>
		{/if}

		<div class="ffv-filter-wrap">
			<span class="ffv-filter-icon" aria-hidden="true">
				<Icons name="search" size={13} />
			</span>
			<input
				type="text"
				class="ffv-filter-input"
				bind:value={filterQuery}
				placeholder="Filter folder…"
				aria-label="Filter folder entries"
				autocomplete="off"
				spellcheck="false"
			/>
			{#if filterQuery}
				<button
					type="button"
					class="ffv-filter-clear ws-interactive"
					aria-label="Clear filter"
					onclick={() => {
						filterQuery = '';
					}}
				>
					<Icons name="x" size={12} />
				</button>
			{/if}
		</div>

		<button
			type="button"
			class="ffv-btn ffv-btn--hidden ws-interactive"
			class:is-active={showHidden}
			aria-pressed={showHidden}
			title={showHidden ? 'Hide dotfiles' : 'Show hidden files'}
			aria-label={showHidden ? 'Hide dotfiles' : 'Show hidden files'}
			onclick={onToggleHidden}
		>
			<Icons name="eye" size={13} />
			<span class="ffv-hidden-label">Show hidden</span>
		</button>

		<span class="ffv-count ws-tabular">
			{filterQuery.trim() ? `${filteredEntries.length} / ${totalCount}` : `${totalCount} ${totalCount === 1 ? 'item' : 'items'}`}
		</span>
	</div>

	<div class="ffv-scroll ws-scroll" use:contextMenuTarget={{ label: 'Folder', build: blankMenu }}>
		{#if galleryEntries.length > 0}
			<section class="ffv-gallery-section" aria-label="Images in this folder">
				<div class="ffv-section-head">
					<span class="ffv-section-title">Images</span>
					<span class="ffv-section-count ws-tabular">{galleryEntries.length}</span>
				</div>
				<div class="ffv-gallery-grid">
					{#each galleryEntries as item, idx (item.path)}
						{@const thumb = thumbUrls[item.path]}
						{@const failed = thumbErrors[item.path]}
						{@const nameParts = splitMiddleEllipsis(item.name)}
						<div
							class="ffv-thumb-card"
							use:observeThumb={item}
							use:contextMenuTarget={{ label: 'File actions', build: () => cardMenu(item) }}
						>
							<button
								type="button"
								class="ffv-thumb-main ws-interactive"
								title={item.name}
								onclick={() => onOpenEntry(item)}
							>
								<span class="ffv-thumb-stage">
									{#if thumb}
										<img
											src={thumb}
											alt={item.name}
											class="ffv-thumb-img"
											class:is-svg={item.kind === 'svg'}
											loading="lazy"
										/>
									{:else if failed}
										<span class="ffv-thumb-fallback">
											<Icons name="image" size={18} />
										</span>
									{:else}
										<span class="ffv-thumb-skel" aria-hidden="true"></span>
									{/if}
								</span>
								<span class="ffv-thumb-meta">
									<span class="ffv-thumb-name">
										<span class="ffv-thumb-name-head">{nameParts.head}</span>{#if nameParts.tail}<span class="ffv-thumb-name-tail">{nameParts.tail}</span>{/if}
									</span>
									<span class="ffv-thumb-size ws-tabular">{formatFileBytes(item.size_bytes)}</span>
								</span>
							</button>
							{#if thumb}
								<button
									type="button"
									class="ffv-thumb-lb ws-interactive"
									title="Open in lightbox"
									aria-label={`Open ${item.name} in lightbox`}
									onclick={(e) => openGalleryLightbox(idx, e)}
								>
									<Icons name="maximize" size={12} />
								</button>
							{/if}
						</div>
					{/each}
				</div>
			</section>
		{/if}

		{#if filteredEntries.length === 0}
			<div class="ffv-empty">
				{filterQuery.trim() ? 'No matching files or folders.' : 'This folder is empty.'}
			</div>
		{:else}
			<div class="ffv-table-wrap">
				<div class="ffv-thead" role="row">
					<button
						type="button"
						class="ffv-th ffv-th--name ws-interactive"
						onclick={() => toggleSort('name')}
					>
						<span>Name</span>
						{#if sortKey === 'name'}
							<Icons name={sortDir === 'asc' ? 'arrow-up' : 'arrow-down'} size={11} />
						{/if}
					</button>
					<button
						type="button"
						class="ffv-th ffv-th--size ws-interactive"
						onclick={() => toggleSort('size')}
					>
						<span>Size</span>
						{#if sortKey === 'size'}
							<Icons name={sortDir === 'asc' ? 'arrow-up' : 'arrow-down'} size={11} />
						{/if}
					</button>
					<button
						type="button"
						class="ffv-th ffv-th--mtime ws-interactive"
						onclick={() => toggleSort('mtime')}
					>
						<span>Modified</span>
						{#if sortKey === 'mtime'}
							<Icons name={sortDir === 'asc' ? 'arrow-up' : 'arrow-down'} size={11} />
						{/if}
					</button>
				</div>

				<ul class="ffv-tbody">
					{#each filteredEntries as entry (entry.path)}
						<li class="ffv-li">
							{#if entry.blocked}
								<div
									class="ffv-row is-blocked"
									title="Secret and key files stay on the machine and cannot open in Workspace."
									use:contextMenuTarget={() => entryMenu(entry)}
								>
									<span class="ffv-cell-name">
										<span class="ffv-icon"><Icons name="lock" size={14} /></span>
										<span class="ffv-name">{entry.name}</span>
										<span class="ffv-protected-tag">Protected</span>
									</span>
									<span class="ffv-cell-size ws-tabular">—</span>
									<span class="ffv-cell-mtime ws-tabular">
										{formatFileMtime(entry.mtime, workspaceStore.nowMs)}
									</span>
								</div>
							{:else}
								<button
									type="button"
									class="ffv-row ws-interactive"
									onclick={() => onOpenEntry(entry)}
									use:contextMenuTarget={{ label: 'File actions', build: () => entryMenu(entry) }}
								>
									<span class="ffv-cell-name">
										<span class="ffv-icon" class:is-dir={entry.kind === 'dir'}>
											<Icons name={kindIcon(entry.kind)} size={14} />
										</span>
										<span class="ffv-name" class:is-dir={entry.kind === 'dir'}>
											{entry.name}{entry.kind === 'dir' ? '/' : ''}
										</span>
										{#if entry.git_status}
											<span
												class="ffv-git ws-mono"
												class:is-del={entry.git_status === 'D'}
												title={`Git status: ${entry.git_status}`}
											>
												{entry.git_status}
											</span>
										{/if}
									</span>
									<span class="ffv-cell-size ws-tabular">
										{entry.kind === 'dir' ? '—' : formatFileBytes(entry.size_bytes)}
									</span>
									<span class="ffv-cell-mtime ws-tabular">
										{formatFileMtime(entry.mtime, workspaceStore.nowMs)}
									</span>
								</button>
							{/if}
						</li>
					{/each}
				</ul>

				{#if hasMore && onLoadMore}
					<div class="ffv-more-wrap">
						<button
							type="button"
							class="ffv-more-btn ws-interactive"
							disabled={loadingMore}
							onclick={onLoadMore}
						>
							{loadingMore
								? 'Loading…'
								: `Load more (${entries.length} of ${totalCount})`}
						</button>
					</div>
				{/if}
			</div>
		{/if}
	</div>
</div>

{#if lightboxOpen && lightboxImages.length > 0}
	<AttachmentLightbox
		images={lightboxImages}
		bind:index={lightboxIndex}
		onClose={() => {
			lightboxOpen = false;
		}}
	/>
{/if}

<style>
	.ffv-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}

	.ffv-bar {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 8px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
		min-width: 0;
	}

	.ffv-filter-wrap {
		position: relative;
		display: flex;
		align-items: center;
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-sizing: border-box;
	}
	.ffv-filter-wrap:focus-within {
		border-color: var(--ws-accent);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-focus-ring);
	}

	.ffv-filter-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		margin-right: 6px;
		flex: none;
	}

	.ffv-filter-input {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		outline: none;
	}
	.ffv-filter-input::placeholder {
		color: var(--ws-ink-muted);
	}

	.ffv-filter-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	.ffv-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		height: 30px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		flex: none;
		white-space: nowrap;
	}
	.ffv-btn.is-active {
		background: var(--ws-selected-row-bg);
		color: var(--ws-ink);
		border-color: var(--ws-border-hover);
		box-shadow: inset 0 0 0 1px var(--ws-border-soft);
	}

	.ffv-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		flex: none;
	}

	.ffv-scroll {
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
	}

	/* Gallery Grid */
	.ffv-gallery-section {
		padding: 12px 14px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ffv-section-head {
		display: flex;
		align-items: center;
		gap: 6px;
		margin-bottom: 10px;
	}

	.ffv-section-title {
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ffv-section-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.ffv-gallery-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(185px, 1fr));
		gap: 10px;
	}

	.ffv-thumb-card {
		position: relative;
		min-width: 0;
	}

	.ffv-thumb-main {
		display: flex;
		flex-direction: column;
		width: 100%;
		padding: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		text-align: left;
		cursor: pointer;
		overflow: hidden;
	}

	.ffv-thumb-stage {
		display: flex;
		align-items: center;
		justify-content: center;
		width: 100%;
		aspect-ratio: 16 / 10;
		padding: 6px;
		box-sizing: border-box;
		background: var(--ws-surface-subtle);
		border-bottom: 1px solid var(--ws-border-soft);
		overflow: hidden;
	}

	.ffv-thumb-img {
		max-width: 100%;
		max-height: 100%;
		width: auto;
		height: auto;
		object-fit: contain;
		display: block;
		border-radius: 3px;
		box-shadow: 0 0 0 1px var(--ws-border-soft);
	}
	.ffv-thumb-img.is-svg {
		box-shadow: none;
		border-radius: 0;
	}

	.ffv-thumb-fallback {
		color: var(--ws-ink-3);
	}

	.ffv-thumb-skel {
		width: 100%;
		height: 100%;
		border-radius: 3px;
		background: var(--ws-surface-muted);
	}

	.ffv-thumb-meta {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 6px 8px;
		min-width: 0;
		background: var(--ws-elevated-bg);
	}

	.ffv-thumb-name {
		display: flex;
		width: 100%;
		min-width: 0;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1.35;
		color: var(--ws-ink);
	}

	.ffv-thumb-name-head {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ffv-thumb-name-tail {
		flex: 0 0 auto;
		white-space: nowrap;
	}

	.ffv-thumb-size {
		font-size: 10.5px;
		line-height: 1.3;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.ffv-thumb-lb {
		position: absolute;
		top: 6px;
		right: 6px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-2);
		cursor: pointer;
		opacity: 0;
	}
	.ffv-thumb-lb:focus-visible {
		opacity: 1;
		color: var(--ws-ink);
	}

	@media (hover: none) {
		.ffv-thumb-lb {
			display: none;
		}
	}

	/* Hairline Sortable File Table */
	.ffv-table-wrap {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	.ffv-thead {
		position: sticky;
		top: 0;
		z-index: 4;
		display: grid;
		grid-template-columns: minmax(0, 1fr) 76px 84px;
		align-items: center;
		gap: 8px;
		padding: 0 14px;
		height: 32px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.ffv-th {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.ffv-th--size,
	.ffv-th--mtime {
		justify-content: flex-end;
	}

	.ffv-tbody {
		display: flex;
		flex-direction: column;
		list-style: none;
		margin: 0;
		padding: 0;
	}

	.ffv-li {
		margin: 0;
		padding: 0;
	}

	.ffv-row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) 76px 84px;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 36px;
		padding: 6px 14px;
		border: 0;
		border-bottom: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		cursor: pointer;
	}
	.ffv-row.is-blocked {
		color: var(--ws-ink-3);
		cursor: default;
	}

	.ffv-cell-name {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
	}

	.ffv-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}
	.ffv-icon.is-dir {
		color: var(--ws-ink-2);
	}

	.ffv-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ffv-name.is-dir {
		font-weight: 500;
	}

	.ffv-protected-tag {
		flex: none;
		padding: 1px 6px;
		border-radius: 4px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-3);
		font-size: 10.5px;
		font-weight: 500;
	}

	.ffv-git {
		flex: none;
		font-size: 11px;
		font-weight: 600;
		color: var(--ws-ink-2);
	}
	.ffv-git.is-del {
		color: var(--hk-err);
	}

	.ffv-cell-size,
	.ffv-cell-mtime {
		text-align: right;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.ffv-more-wrap {
		display: flex;
		justify-content: center;
		padding: 14px;
	}

	.ffv-more-btn {
		height: 32px;
		padding: 0 14px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.ffv-filter-clear:hover {
			color: var(--ws-ink);
		}
		.ffv-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
			border-color: var(--ws-border-strong);
		}
		.ffv-thumb-main:hover {
			border-color: var(--ws-border-strong);
		}
		.ffv-thumb-card:hover .ffv-thumb-lb {
			opacity: 1;
			color: var(--ws-ink);
		}
		.ffv-th:hover {
			color: var(--ws-ink);
		}
		.ffv-row:hover:not(.is-blocked) {
			background: var(--ws-hover-canvas);
		}
		.ffv-more-btn:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
		}
	}

	.ffv-empty {
		padding: 40px 20px;
		text-align: center;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
	}

	@media (pointer: coarse) {
		.ffv-filter-input {
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.ffv-bar {
			padding: 8px 12px;
			gap: 6px;
		}
		.ffv-filter-wrap {
			height: 32px;
		}
		.ffv-filter-input {
			font-size: 16px;
		}
		.ffv-btn {
			position: relative;
			height: 32px;
			min-width: 32px;
			padding: 0 9px;
		}
		.ffv-btn::after {
			content: '';
			position: absolute;
			inset: -6px;
		}
		.ffv-btn-label,
		.ffv-hidden-label,
		.ffv-count {
			display: none;
		}
		.ffv-gallery-grid {
			grid-template-columns: repeat(2, minmax(0, 1fr));
			gap: 8px;
		}
		.ffv-thumb-lb {
			display: none;
		}
		.ffv-thead {
			grid-template-columns: minmax(0, 1fr) 68px;
			padding: 0 12px;
			height: auto;
			min-height: 44px;
		}
		.ffv-th {
			min-height: 44px;
		}
		.ffv-th--mtime,
		.ffv-cell-mtime {
			display: none;
		}
		.ffv-row {
			grid-template-columns: minmax(0, 1fr) 68px;
			min-height: 44px;
			padding: 8px 12px;
		}
	}
</style>
