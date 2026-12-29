<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { imageStageMenu } from '$lib/workspace/inspectorContextMenus';
	import {
		buildReposeCpCommand,
		formatFileBytes,
		formatFileMtime,
		fsBlobCache,
		isPdfMagicBytes,
		normalizeFsEtag
	} from '$lib/workspace/fs';
	import type { AttachmentRef, FsEntry, FsResponse } from '$lib/workspace/types';
	import AttachmentLightbox from '../../canvas/AttachmentLightbox.svelte';
	import Icons from '../../shell/Icons.svelte';
	import SegmentedControl from '../../shell/SegmentedControl.svelte';

	const MAX_RAW_BYTES = 50 * 1024 * 1024;

	let {
		machine,
		data,
		isMobile = false,
		onSelectSibling,
		onDownload
	}: {
		machine: string;
		data: FsResponse;
		isMobile?: boolean;
		onSelectSibling?: (entry: FsEntry) => void;
		onDownload?: () => void;
	} = $props();

	let blobUrl = $state<string | null>(null);
	let loading = $state(false);
	let loadError = $state<string | null>(null);
	let pdfVerified = $state(false);

	let zoomMode = $state<'fit' | 'actual' | 'custom'>('fit');
	let zoomPct = $state(100);
	let checkerboard = $state(false);
	let naturalW = $state(0);
	let naturalH = $state(0);

	let stageEl = $state<HTMLDivElement | null>(null);
	let stageInnerW = $state(0);
	let stageInnerH = $state(0);

	let siblingThumbs = $state<Record<string, string>>({});
	let lightboxOpen = $state(false);
	let lightboxIndex = $state(0);
	let mediaStaleTick = $state(0);
	let siblingStaleTick = $state(0);

	const siblings = $derived(data.siblings ?? []);
	const currentSiblingIdx = $derived(
		siblings.findIndex((s) => s.path === data.path)
	);
	const isVisual = $derived(data.kind === 'image' || data.kind === 'svg');
	const oversized = $derived(data.size_bytes > MAX_RAW_BYTES);
	const cpCmd = $derived(buildReposeCpCommand(machine, data.path));

	const dimsWidth = $derived(data.width || naturalW);
	const dimsHeight = $derived(data.height || naturalH);

	const fitScalePct = $derived.by<number | null>(() => {
		if (dimsWidth <= 0 || dimsHeight <= 0 || stageInnerW <= 0 || stageInnerH <= 0) {
			return null;
		}
		const ratio = Math.min(1, stageInnerW / dimsWidth, stageInnerH / dimsHeight);
		return Math.max(1, Math.round(ratio * 100));
	});

	const displayZoomPct = $derived(
		zoomMode === 'fit' ? (fitScalePct ?? 100) : zoomMode === 'actual' ? 100 : zoomPct
	);

	const metaReadout = $derived.by(() => {
		const parts: string[] = [];
		if (dimsWidth > 0 && dimsHeight > 0) {
			parts.push(`${dimsWidth}×${dimsHeight}`);
		}
		const sz = formatFileBytes(data.size_bytes);
		if (sz) parts.push(sz);
		if (data.mime && data.mime !== 'application/octet-stream') {
			parts.push(data.mime);
		}
		return parts.join(' · ');
	});

	const compactMetaReadout = $derived.by(() => {
		const parts: string[] = [];
		if (dimsWidth > 0 && dimsHeight > 0) {
			parts.push(`${dimsWidth}×${dimsHeight}`);
		}
		const sz = formatFileBytes(data.size_bytes);
		if (sz) parts.push(sz);
		return parts.join(' · ');
	});

	const lightboxImages = $derived.by<AttachmentRef[]>(() => {
		if (siblings.length > 0) {
			return siblings.map((s) => ({
				id: s.path,
				name: s.name,
				path: s.path,
				mime: s.mime,
				size_bytes: s.size_bytes,
				is_image: true,
				preview_url: s.path === data.path ? (blobUrl ?? siblingThumbs[s.path] ?? '') : (siblingThumbs[s.path] ?? '')
			}));
		}
		if (!blobUrl) return [];
		return [
			{
				id: data.path,
				name: data.name,
				path: data.path,
				mime: data.mime,
				size_bytes: data.size_bytes,
				width: dimsWidth || undefined,
				height: dimsHeight || undefined,
				is_image: true,
				preview_url: blobUrl
			}
		];
	});

	// Measure stage inner area for live computed Fit zoom percentage.
	$effect(() => {
		const el = stageEl;
		if (!el || !isVisual) return;
		const measure = () => {
			const cs = typeof getComputedStyle === 'function' ? getComputedStyle(el) : null;
			const padX = cs ? parseFloat(cs.paddingLeft) + parseFloat(cs.paddingRight) : 0;
			const padY = cs ? parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom) : 0;
			stageInnerW = Math.max(0, el.clientWidth - padX);
			stageInnerH = Math.max(0, el.clientHeight - padY);
		};
		measure();
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(measure);
		ro.observe(el);
		return () => ro.disconnect();
	});

	// Subscribe to fsBlobCache updates and stale markers so overwritten screenshots refresh live.
	$effect(() => {
		const m = machine;
		const path = data.path;
		const rawKey = `${m}:raw:${path}`;
		const sibList = siblings;
		return fsBlobCache.subscribe((ev) => {
			if (ev.type === 'updated') {
				if (ev.key === rawKey || ev.key === `${m}:svg:${path}`) {
					blobUrl = ev.entry.url;
				}
				const prefix = `${m}:raw:`;
				if (ev.key.startsWith(prefix)) {
					const updatedPath = ev.key.slice(prefix.length);
					if (sibList.some((s) => s.path === updatedPath)) {
						siblingThumbs = { ...siblingThumbs, [updatedPath]: ev.entry.url };
					}
				}
				return;
			}
			if (ev.type === 'stale') {
				if (!ev.prefix || rawKey.startsWith(ev.prefix) || `${m}:svg:${path}`.startsWith(ev.prefix)) {
					mediaStaleTick += 1;
				}
				if (
					sibList.length > 1 &&
					(!ev.prefix || sibList.some((s) => `${m}:raw:${s.path}`.startsWith(ev.prefix)))
				) {
					siblingStaleTick += 1;
				}
			}
		});
	});

	// Load primary media blob via bounded FsBlobCache with ETag normalization & conditional revalidation.
	let lastMediaPath = '';
	let lastMediaKey = '';
	$effect(() => {
		const m = machine;
		const path = data.path;
		const kind = data.kind;
		const etag = data.etag;
		const staleTick = mediaStaleTick;
		const svgContent = kind === 'svg' ? data.content : undefined;
		const normEtag = normalizeFsEtag(etag);
		const mediaKey = `${m}\0${path}\0${kind}\0${normEtag}\0${staleTick}`;

		const pathChanged = path !== lastMediaPath;
		if (pathChanged) {
			lastMediaPath = path;
			zoomMode = 'fit';
			zoomPct = 100;
			naturalW = 0;
			naturalH = 0;
		} else if (
			mediaKey === lastMediaKey &&
			untrack(() => Boolean(blobUrl) && !loadError && (kind !== 'pdf' || pdfVerified))
		) {
			return;
		}
		lastMediaKey = mediaKey;
		loadError = null;
		pdfVerified = false;

		if (kind === 'binary' || data.size_bytes > MAX_RAW_BYTES) {
			blobUrl = null;
			loading = false;
			return;
		}

		// SVG preview strictly renders via <img src={blobUrl}> — zero script execution.
		if (kind === 'svg' && svgContent !== undefined) {
			const cacheKey = `${m}:svg:${path}`;
			const blob = new Blob([svgContent], { type: 'image/svg+xml' });
			const entry = fsBlobCache.set(cacheKey, blob, etag);
			blobUrl = entry.url;
			loading = false;
			return;
		}

		const cacheKey = `${m}:raw:${path}`;
		const cached = fsBlobCache.get(cacheKey);
		const cachedMatchesEtag =
			Boolean(cached) && (!normEtag || normalizeFsEtag(cached?.etag) === normEtag);
		if (cached && cachedMatchesEtag && !cached.stale && kind !== 'pdf') {
			blobUrl = cached.url;
			loading = false;
			return;
		}

		const controller = new AbortController();
		if (cached && !pathChanged && kind !== 'pdf') {
			// Keep displaying the previous image while revalidating to avoid a white flash.
			blobUrl = cached.url;
			loading = false;
		} else {
			loading = true;
			blobUrl = null;
		}

		const ifNoneMatch = cached && cachedMatchesEtag && cached.etag ? cached.etag : undefined;
		api
			.fetchFsRawBlob(m, path, {
				...(ifNoneMatch ? { ifNoneMatch } : {}),
				signal: controller.signal
			})
			.then(async ({ blob, etag: rawEtag, notModified }) => {
				if (controller.signal.aborted) return;
				if (notModified && cached) {
					const fresh = fsBlobCache.markFresh(cacheKey, rawEtag || etag);
					blobUrl = fresh?.url ?? cached.url;
					return;
				}
				if (kind === 'pdf') {
					const head = await blob.slice(0, 8).arrayBuffer();
					if (controller.signal.aborted) return;
					if (!isPdfMagicBytes(head)) {
						pdfVerified = false;
						blobUrl = null;
						loadError = 'This file does not start with a valid PDF header.';
						return;
					}
					pdfVerified = true;
					const pdfBlob = new Blob([blob], { type: 'application/pdf' });
					const stored = fsBlobCache.set(cacheKey, pdfBlob, rawEtag || etag);
					blobUrl = stored.url;
					return;
				}
				const stored = fsBlobCache.set(cacheKey, blob, rawEtag || etag);
				blobUrl = stored.url;
			})
			.catch((err) => {
				if (controller.signal.aborted) return;
				if (!cached || pathChanged) {
					loadError = err instanceof Error ? err.message : 'Unable to load media file.';
				}
			})
			.finally(() => {
				if (!controller.signal.aborted) {
					loading = false;
				}
			});

		return () => controller.abort();
	});

	// Hydrate and revalidate sibling filmstrip thumbnails lazily (bounded concurrency of 4).
	$effect(() => {
		const m = machine;
		const list = siblings;
		const _staleTick = siblingStaleTick;
		void _staleTick;
		// Track sibling size/mtime metadata so overwritten siblings revalidate automatically.
		const _sig = list.map((s) => `${s.path}:${s.size_bytes}:${s.mtime ?? ''}`).join('\0');
		void _sig;
		if (!m || list.length <= 1) {
			siblingThumbs = {};
			return;
		}
		const controller = new AbortController();
		const seeded: Record<string, string> = {};
		const pending: Array<{ item: FsEntry; cachedEtag?: string }> = [];
		for (const item of list) {
			const cached = fsBlobCache.get(`${m}:raw:${item.path}`);
			if (cached) {
				seeded[item.path] = cached.url;
			}
			const sizeMismatch = Boolean(cached && item.size_bytes > 0 && cached.bytes !== item.size_bytes);
			const needsFetch = !cached || Boolean(cached.stale) || sizeMismatch;
			if (needsFetch && item.size_bytes <= 5 * 1024 * 1024) {
				pending.push({ item, cachedEtag: !sizeMismatch ? cached?.etag : undefined });
			}
		}
		siblingThumbs = seeded;

		let cursor = 0;
		const worker = async () => {
			while (cursor < pending.length && !controller.signal.aborted) {
				const { item, cachedEtag } = pending[cursor++];
				const key = `${m}:raw:${item.path}`;
				try {
					const { blob, etag, notModified } = await api.fetchFsRawBlob(m, item.path, {
						...(cachedEtag ? { ifNoneMatch: cachedEtag } : {}),
						signal: controller.signal
					});
					if (controller.signal.aborted) return;
					if (notModified) {
						const fresh = fsBlobCache.markFresh(key, etag);
						if (fresh) {
							siblingThumbs = { ...siblingThumbs, [item.path]: fresh.url };
						}
						continue;
					}
					const stored = fsBlobCache.set(key, blob, etag);
					siblingThumbs = { ...siblingThumbs, [item.path]: stored.url };
				} catch {
					// Ignore individual thumb failures.
				}
			}
		};
		const workers = Array.from({ length: Math.min(4, pending.length) }, () => worker());
		void Promise.all(workers);

		return () => controller.abort();
	});

	function stepZoom(delta: number): void {
		const base = zoomMode === 'custom' ? zoomPct : displayZoomPct;
		const next = Math.min(400, Math.max(10, base + delta));
		zoomPct = next;
		zoomMode = 'custom';
	}

	function handleWheel(e: WheelEvent): void {
		if (!isVisual || (!e.ctrlKey && !e.metaKey)) return;
		e.preventDefault();
		stepZoom(e.deltaY < 0 ? 15 : -15);
	}

	function stepSibling(delta: 1 | -1): void {
		if (siblings.length <= 1 || !onSelectSibling) return;
		const idx = currentSiblingIdx >= 0 ? currentSiblingIdx : 0;
		const next = siblings[(idx + delta + siblings.length) % siblings.length];
		if (next) onSelectSibling(next);
	}

	function handleKeyDown(e: KeyboardEvent): void {
		if (lightboxOpen || !isVisual || siblings.length <= 1) return;
		const target = e.target as HTMLElement | null;
		if (target && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA')) return;
		if (e.key === 'ArrowLeft') {
			e.preventDefault();
			stepSibling(-1);
		} else if (e.key === 'ArrowRight') {
			e.preventDefault();
			stepSibling(1);
		}
	}

	function openLightbox(): void {
		lightboxIndex = currentSiblingIdx >= 0 ? currentSiblingIdx : 0;
		lightboxOpen = true;
	}

	function stageMenu(): ContextMenuInput[] | null {
		return imageStageMenu(
			{ path: data.path, canView: Boolean(blobUrl) && data.kind === 'image' },
			{ view: openLightbox, download: oversized ? undefined : onDownload }
		);
	}
	function copyCpCommand(): void {
		if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(cpCmd).then(() => {
				toast('Copied repose cp command');
			});
		}
	}
</script>

<svelte:window onkeydown={handleKeyDown} />

<div class="fm-root">
	{#if isVisual}
		<div class="fm-toolbar">
			<div class="fm-zoom-group" role="group" aria-label="Zoom controls">
				<SegmentedControl
					options={[
						{ value: 'fit', label: 'Fit' },
						{ value: 'actual', label: '100%' }
					]}
					value={zoomMode}
					ariaLabel="Zoom preset"
					role="group"
					size="sm"
					onchange={(v) => {
						zoomMode = v;
						zoomPct = 100;
					}}
				/>
				<span class="fm-tool-sep" aria-hidden="true"></span>
				<button
					type="button"
					class="fm-icon-btn ws-interactive"
					aria-label="Zoom out"
					title="Zoom out"
					onclick={() => stepZoom(-25)}
				>
					<Icons name="minus" size={13} />
				</button>
				<span class="fm-zoom-val ws-tabular">{displayZoomPct}%</span>
				<button
					type="button"
					class="fm-icon-btn ws-interactive"
					aria-label="Zoom in"
					title="Zoom in"
					onclick={() => stepZoom(25)}
				>
					<Icons name="plus" size={13} />
				</button>
			</div>

			<div class="fm-toolbar-right">
				{#if metaReadout}
					<span class="fm-meta ws-tabular">{metaReadout}</span>
				{/if}
				<button
					type="button"
					class="fm-icon-btn ws-interactive"
					class:is-active={checkerboard}
					aria-pressed={checkerboard}
					title="Toggle transparency grid"
					aria-label="Toggle transparency grid"
					onclick={() => {
						checkerboard = !checkerboard;
					}}
				>
					<Icons name="grid" size={13} />
				</button>
				{#if blobUrl && data.kind === 'image'}
					<button
						type="button"
						class="fm-icon-btn ws-interactive"
						title="Open in lightbox"
						aria-label="Open in lightbox"
						onclick={openLightbox}
					>
						<Icons name="maximize" size={13} />
					</button>
				{/if}
			</div>
		</div>

		<div
			class="fm-stage ws-scroll"
			class:is-checker={checkerboard}
			class:is-svg={data.kind === 'svg'}
			use:contextMenuTarget={{ label: 'Image actions', build: stageMenu }}
			bind:this={stageEl}
			onwheel={handleWheel}
		>
			{#if loading}
				<div class="fm-state">
					<span class="ws-text-shimmer">Loading image…</span>
				</div>
			{:else if loadError || !blobUrl}
				<div class="fm-card">
					<Icons name="image" size={22} />
					<p class="fm-card-title">{loadError || 'Image preview unavailable.'}</p>
					{#if onDownload && !oversized}
						<button type="button" class="fm-primary-btn ws-interactive" onclick={onDownload}>
							<Icons name="download" size={13} />
							<span>Download</span>
						</button>
					{/if}
				</div>
			{:else}
				<img
					src={blobUrl}
					alt={data.name}
					class="fm-img"
					class:is-fit={zoomMode === 'fit'}
					class:is-svg={data.kind === 'svg'}
					style:width={zoomMode === 'custom' && dimsWidth > 0
						? `${Math.round((dimsWidth * zoomPct) / 100)}px`
						: zoomMode === 'custom'
							? `${zoomPct}%`
							: undefined}
					onload={(e) => {
						const img = e.currentTarget as HTMLImageElement;
						naturalW = img.naturalWidth;
						naturalH = img.naturalHeight;
					}}
				/>
			{/if}
		</div>

		{#if compactMetaReadout}
			<div class="fm-mob-meta ws-tabular">{compactMetaReadout}</div>
		{/if}

		{#if siblings.length > 1 && onSelectSibling}
			<div class="fm-filmstrip-bar" role="region" aria-label="Sibling images">
				<button
					type="button"
					class="fm-film-nav ws-interactive"
					aria-label="Previous image"
					onclick={() => stepSibling(-1)}
				>
					<Icons name="chevron-left" size={14} />
				</button>

				<div class="fm-filmstrip ws-scroll">
					{#each siblings as item (item.path)}
						{@const active = item.path === data.path}
						{@const thumb = active ? (blobUrl || siblingThumbs[item.path]) : siblingThumbs[item.path]}
						<button
							type="button"
							class="fm-film-item ws-interactive"
							class:is-active={active}
							title={item.name}
							aria-label={item.name}
							aria-current={active ? 'true' : undefined}
							onclick={() => onSelectSibling(item)}
						>
							{#if thumb}
								<img src={thumb} alt={item.name} class="fm-film-img" loading="lazy" />
							{:else}
								<span class="fm-film-placeholder"><Icons name="image" size={13} /></span>
							{/if}
						</button>
					{/each}
				</div>

				<span class="fm-film-count ws-tabular">
					{currentSiblingIdx >= 0 ? `${currentSiblingIdx + 1}/${siblings.length}` : `${siblings.length}`}
				</span>

				<button
					type="button"
					class="fm-film-nav ws-interactive"
					aria-label="Next image"
					onclick={() => stepSibling(1)}
				>
					<Icons name="chevron-right" size={14} />
				</button>
			</div>
		{/if}
	{:else if data.kind === 'pdf'}
		<div class="fm-stage fm-stage--fill">
			{#if loading}
				<div class="fm-state">
					<span class="ws-text-shimmer">Verifying PDF…</span>
				</div>
			{:else if !isMobile && pdfVerified && blobUrl}
				<iframe src={blobUrl} title={data.name} class="fm-pdf-frame"></iframe>
			{:else}
				<div class="fm-card">
					<span class="fm-card-icon"><Icons name="file-text" size={22} /></span>
					<p class="fm-card-title">{data.name}</p>
					<p class="fm-card-meta ws-tabular">
						{loadError || [formatFileBytes(data.size_bytes), 'PDF document'].filter(Boolean).join(' · ')}
					</p>
					<div class="fm-card-actions">
						{#if onDownload && !oversized}
							<button type="button" class="fm-primary-btn ws-interactive" onclick={onDownload}>
								<Icons name="download" size={13} />
								<span>Download PDF</span>
							</button>
						{:else}
							<button type="button" class="fm-secondary-btn ws-interactive" onclick={copyCpCommand}>
								<Icons name="copy" size={13} />
								<span>Copy repose cp</span>
							</button>
						{/if}
					</div>
				</div>
			{/if}
		</div>
	{:else if data.kind === 'audio' || data.kind === 'video'}
		<div class="fm-stage">
			{#if loading}
				<div class="fm-state">
					<span class="ws-text-shimmer">Loading media…</span>
				</div>
			{:else if oversized || loadError || !blobUrl}
				<div class="fm-card">
					<span class="fm-card-icon">
						<Icons name={data.kind === 'audio' ? 'music' : 'film'} size={22} />
					</span>
					<p class="fm-card-title">{data.name}</p>
					<p class="fm-card-meta">
						{oversized
							? `File is ${formatFileBytes(data.size_bytes)} (above 50 MB stream limit).`
							: loadError || 'Unable to stream media.'}
					</p>
					<button type="button" class="fm-secondary-btn ws-interactive" onclick={copyCpCommand}>
						<Icons name="copy" size={13} />
						<span>Copy repose cp</span>
					</button>
				</div>
			{:else}
				<div class="fm-media-box">
					{#if data.kind === 'video'}
						<!-- svelte-ignore a11y_media_has_caption -->
						<video src={blobUrl} controls playsinline class="fm-video"></video>
					{:else}
						<audio src={blobUrl} controls class="fm-audio"></audio>
					{/if}
					<div class="fm-media-foot">
						<span class="fm-card-meta ws-tabular">{metaReadout}</span>
						{#if onDownload}
							<button type="button" class="fm-secondary-btn ws-interactive" onclick={onDownload}>
								<Icons name="download" size={13} />
								<span>Download</span>
							</button>
						{/if}
					</div>
				</div>
			{/if}
		</div>
	{:else}
		<div class="fm-stage">
			<div class="fm-card">
				<span class="fm-card-icon"><Icons name="file" size={22} /></span>
				<p class="fm-card-title">{data.name}</p>
				<p class="fm-card-meta ws-tabular">
					{[formatFileBytes(data.size_bytes), data.mime, formatFileMtime(data.mtime)]
						.filter(Boolean)
						.join(' · ')}
				</p>
				<p class="fm-card-sub">
					{oversized
						? 'Files over 50 MB download over SSH with repose cp.'
						: 'Binary file preview is not available.'}
				</p>
				<div class="fm-card-actions">
					{#if onDownload && !oversized}
						<button type="button" class="fm-primary-btn ws-interactive" onclick={onDownload}>
							<Icons name="download" size={13} />
							<span>Download</span>
						</button>
					{/if}
					<button type="button" class="fm-secondary-btn ws-interactive" onclick={copyCpCommand}>
						<Icons name="copy" size={13} />
						<span>Copy repose cp</span>
					</button>
				</div>
			</div>
		</div>
	{/if}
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
	.fm-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}

	.fm-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
		min-width: 0;
	}

	.fm-zoom-group,
	.fm-toolbar-right {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
	}

	.fm-tool-sep {
		width: 1px;
		height: 14px;
		margin: 0 3px;
		background: var(--ws-border-soft);
		flex: none;
	}

	.fm-icon-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	.fm-icon-btn::after {
		content: '';
		position: absolute;
		inset: -8px;
	}
	.fm-icon-btn.is-active {
		background: var(--ws-surface-muted);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}

	.fm-zoom-val {
		min-width: 36px;
		text-align: center;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.fm-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		margin-right: 4px;
	}

	.fm-mob-meta {
		display: none;
	}

	.fm-stage {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: center;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow: auto;
		padding: 20px;
		background: var(--ws-canvas-bg);
	}

	.fm-stage--fill,
	.fm-stage.is-svg:not(.is-checker) {
		padding: 0;
	}
	.fm-stage--fill {
		overflow: hidden;
	}

	.fm-stage.is-checker {
		background-image:
			linear-gradient(45deg, var(--ws-surface-muted) 25%, transparent 25%),
			linear-gradient(-45deg, var(--ws-surface-muted) 25%, transparent 25%),
			linear-gradient(45deg, transparent 75%, var(--ws-surface-muted) 75%),
			linear-gradient(-45deg, transparent 75%, var(--ws-surface-muted) 75%);
		background-size: 16px 16px;
		background-position:
			0 0,
			0 8px,
			8px -8px,
			-8px 0;
	}

	/* Crisp hairline border so dark-on-dark and light-on-light screenshots never melt into stage */
	.fm-img {
		display: block;
		max-width: none;
		height: auto;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		box-sizing: border-box;
	}
	.fm-img.is-svg {
		border: 0;
		border-radius: 0;
	}
	.fm-stage.is-checker .fm-img.is-svg {
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
	}
	.fm-img.is-fit {
		max-width: 100%;
		max-height: 100%;
		object-fit: contain;
	}

	.fm-pdf-frame {
		width: 100%;
		height: 100%;
		border: 0;
		background: var(--ws-canvas-bg);
	}

	.fm-media-box {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 14px;
		width: 100%;
		max-width: 720px;
	}

	.fm-video {
		width: 100%;
		max-height: 68vh;
		border-radius: var(--ws-radius-md);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.fm-audio {
		width: 100%;
		max-width: 440px;
	}

	.fm-media-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		width: 100%;
	}

	/* Filmstrip */
	.fm-filmstrip-bar {
		display: flex;
		align-items: center;
		gap: 6px;
		padding: 8px 10px;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-elevated-bg);
		flex: none;
		min-width: 0;
	}

	.fm-film-nav {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 44px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}

	.fm-filmstrip {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: 1 1 auto;
		min-width: 0;
		overflow-x: auto;
		overscroll-behavior: contain;
		padding: 2px 14px 2px 0;
		-webkit-mask-image: linear-gradient(to right, #000 calc(100% - 16px), transparent);
		mask-image: linear-gradient(to right, #000 calc(100% - 16px), transparent);
	}

	.fm-film-item {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 54px;
		height: 38px;
		padding: 0;
		border: 1.5px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		overflow: hidden;
		cursor: pointer;
		flex: none;
		opacity: 0.72;
	}
	.fm-film-item.is-active {
		opacity: 1;
		border-color: var(--ws-accent);
	}

	.fm-film-img {
		width: 100%;
		height: 100%;
		object-fit: cover;
		display: block;
	}

	.fm-film-placeholder {
		color: var(--ws-ink-3);
	}

	.fm-film-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		flex: none;
		padding: 0 2px;
	}

	/* State / Binary Card */
	.fm-state {
		display: flex;
		align-items: center;
		gap: 8px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
	}

	.fm-card {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 8px;
		max-width: 380px;
		text-align: center;
		padding: 24px 20px;
	}

	.fm-card-icon {
		color: var(--ws-ink-3);
	}

	.fm-card-title {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
	}

	.fm-card-meta {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	.fm-card-sub {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
	}

	.fm-card-actions {
		display: flex;
		align-items: center;
		justify-content: center;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 6px;
	}

	.fm-primary-btn,
	.fm-secondary-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.fm-primary-btn {
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.fm-secondary-btn {
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
	}

	@media (hover: hover) and (pointer: fine) {
		.fm-icon-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.fm-film-nav:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.fm-film-item:hover {
			opacity: 0.95;
			border-color: var(--ws-border-strong);
		}
		.fm-primary-btn:hover {
			opacity: 0.9;
		}
		.fm-secondary-btn:hover {
			border-color: var(--ws-border-hover);
		}
	}

	@media (max-width: 767.98px) {
		.fm-toolbar {
			padding: 4px 8px;
			gap: 4px;
		}
		.fm-meta {
			display: none;
		}
		.fm-mob-meta {
			display: flex;
			align-items: center;
			justify-content: center;
			padding: 4px 12px;
			border-top: 1px solid var(--ws-border-soft);
			background: var(--ws-elevated-bg);
			font-size: var(--ws-text-xs);
			color: var(--ws-ink-3);
			flex: none;
		}
		.fm-zoom-group,
		.fm-toolbar-right {
			gap: 2px;
		}
		.fm-tool-sep {
			margin: 0 2px;
		}
		.fm-icon-btn {
			width: 30px;
			height: 30px;
		}
		.fm-zoom-val {
			min-width: 34px;
		}
		.fm-stage {
			padding: 12px;
		}
		.fm-stage.is-svg:not(.is-checker) {
			padding: 0;
		}
		.fm-primary-btn,
		.fm-secondary-btn {
			min-height: 44px;
			padding: 0 14px;
		}
	}
</style>
