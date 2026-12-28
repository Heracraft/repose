<script lang="ts">
	import * as api from '$lib/workspace/api';
	import { openMarkdownImageLightbox } from '$lib/workspace/diagrams';
	import {
		dedupFsBlobFetch,
		fileBaseName,
		fsBlobCache,
		fsBlobInFlightKey
	} from '$lib/workspace/fs';
	import { isAbsoluteGuestPath, toolImageCacheKey } from '$lib/workspace/toolImage';
	import Icons from '../shell/Icons.svelte';

	let {
		machine,
		filePath,
		worktree,
		hintMime = ''
	}: {
		machine?: string;
		filePath: string;
		worktree?: string;
		hintMime?: string;
	} = $props();

	let blobUrl = $state<string | null>(null);
	let blobBytes = $state(0);
	let blobMime = $state('');
	let naturalW = $state(0);
	let naturalH = $state(0);
	let loading = $state(false);
	let loadError = $state<string | null>(null);
	let staleTick = $state(0);

	const trimmedPath = $derived((filePath ?? '').trim());
	const fileName = $derived(fileBaseName(trimmedPath) || trimmedPath || 'image');
	const fetchWorktree = $derived(isAbsoluteGuestPath(trimmedPath) ? undefined : worktree);
	const cacheKey = $derived(
		machine && trimmedPath ? toolImageCacheKey(machine, trimmedPath, fetchWorktree) : ''
	);

	// Subscribe to fsBlobCache updates and stale markers so overwritten screenshots refresh live.
	$effect(() => {
		const key = cacheKey;
		if (!key) return;
		return fsBlobCache.subscribe((ev) => {
			if (ev.type === 'updated' && ev.key === key) {
				blobUrl = ev.entry.url;
				blobBytes = ev.entry.bytes;
				blobMime = ev.entry.mime || blobMime;
				loadError = null;
				loading = false;
				return;
			}
			if (ev.type === 'stale' && (!ev.prefix || key.startsWith(ev.prefix))) {
				staleTick += 1;
			}
		});
	});

	$effect(() => {
		const m = machine;
		const path = trimmedPath;
		const wt = fetchWorktree;
		const key = cacheKey;
		void staleTick;

		if (!m || !path || !key) {
			blobUrl = null;
			loading = false;
			loadError = 'Image unavailable';
			return;
		}

		const cached = fsBlobCache.get(key);
		if (cached && !cached.stale) {
			blobUrl = cached.url;
			blobBytes = cached.bytes;
			blobMime = cached.mime || hintMime;
			loading = false;
			loadError = null;
			return;
		}

		const controller = new AbortController();
		if (cached) {
			// Keep painting the previous image while revalidating via If-None-Match.
			blobUrl = cached.url;
			blobBytes = cached.bytes;
			blobMime = cached.mime || hintMime;
			loading = false;
		} else {
			blobUrl = null;
			blobBytes = 0;
			naturalW = 0;
			naturalH = 0;
			loading = true;
		}
		loadError = null;

		const staleEtag = cached?.stale ? cached.etag : undefined;
		const inFlightKey = fsBlobInFlightKey(m, wt, path, staleEtag);

		dedupFsBlobFetch(
			api.fetchFsRawBlob,
			inFlightKey,
			(sharedSignal) =>
				api.fetchFsRawBlob(m, path, {
					...(wt ? { worktree: wt } : {}),
					...(staleEtag ? { ifNoneMatch: staleEtag } : {}),
					signal: sharedSignal
				}),
			controller.signal
		)
			.then(({ blob, contentType, etag, notModified }) => {
				if (controller.signal.aborted) return;
				if (notModified && cached) {
					const fresh = fsBlobCache.markFresh(key, etag);
					blobUrl = fresh?.url ?? cached.url;
					blobBytes = fresh?.bytes ?? cached.bytes;
					blobMime = fresh?.mime || cached.mime || hintMime;
					loading = false;
					loadError = null;
					return;
				}
				const mime = (contentType || blob.type || '').split(';')[0].trim().toLowerCase();
				if (mime && !mime.startsWith('image/')) {
					blobUrl = null;
					loading = false;
					loadError = 'Image unavailable';
					return;
				}
				const stored = fsBlobCache.set(key, blob, etag);
				blobUrl = stored.url;
				blobBytes = stored.bytes;
				blobMime = mime || stored.mime || hintMime;
				loading = false;
				loadError = null;
			})
			.catch((err) => {
				if (controller.signal.aborted) return;
				if (err instanceof Error && err.name === 'AbortError') return;
				if (cached && blobUrl === cached.url) return;
				blobUrl = null;
				loading = false;
				loadError = 'Image unavailable';
			});

		return () => controller.abort();
	});

	function handleImageLoad(e: Event): void {
		const el = e.currentTarget as HTMLImageElement | null;
		if (!el) return;
		naturalW = el.naturalWidth || 0;
		naturalH = el.naturalHeight || 0;
	}

	function handleImageError(): void {
		blobUrl = null;
		loadError = 'Image unavailable';
	}

	function openLightbox(): void {
		if (!blobUrl) return;
		openMarkdownImageLightbox(
			[
				{
					id: trimmedPath,
					name: fileName,
					path: trimmedPath,
					mime: blobMime || hintMime || undefined,
					size_bytes: blobBytes || undefined,
					width: naturalW || undefined,
					height: naturalH || undefined,
					is_image: true,
					preview_url: blobUrl
				}
			],
			0
		);
	}
</script>

{#if blobUrl}
	<button
		type="button"
		class="tool-img-btn ws-interactive"
		data-testid="tool-read-image"
		title={`View ${fileName} full size`}
		aria-label={`View ${fileName} full size`}
		onclick={openLightbox}
	>
		<img
			class="tool-img"
			src={blobUrl}
			alt={fileName}
			onload={handleImageLoad}
			onerror={handleImageError}
		/>
	</button>
{:else if loading}
	<div class="tool-img-loading" role="status" aria-label={`Loading ${fileName}`}></div>
{:else}
	<div class="tool-img-fallback" data-testid="tool-read-image-fallback" role="note">
		<span class="tool-img-fallback-icon" aria-hidden="true">
			<Icons name="image" size={14} />
		</span>
		<span class="tool-img-fallback-meta">{loadError || 'Image unavailable'}</span>
	</div>
{/if}

<style>
	.tool-img-btn {
		display: inline-block;
		align-self: flex-start;
		max-width: 100%;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		cursor: zoom-in;
		line-height: 0;
		overflow: hidden;
	}
	.tool-img-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.tool-img {
		display: block;
		max-width: 100%;
		max-height: 360px;
		width: auto;
		height: auto;
		object-fit: contain;
		border-radius: var(--ws-radius-sm);
	}

	.tool-img-loading {
		align-self: flex-start;
		width: 220px;
		max-width: 100%;
		height: 120px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
	}

	.tool-img-fallback {
		display: inline-flex;
		align-self: flex-start;
		align-items: center;
		gap: 8px;
		max-width: 100%;
		padding: 7px 11px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		line-height: 1.4;
	}

	.tool-img-fallback-icon {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}

	.tool-img-fallback-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	@media (max-width: 640px) {
		.tool-img {
			max-height: 260px;
		}
	}
</style>
