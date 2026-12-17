import type { DiagramType, PeleError, RenderOptions, Zoom, ZoomOptions } from 'pele';
import { fileBaseName, fsBlobCache } from './fs';
import { escapeHtml, highlightCode } from './highlight';
import type { AttachmentRef } from './types';

type PeleModule = typeof import('pele');

const DIAGRAM_LANGS = new Set(['mermaid', 'mmd', 'pele']);
const MAX_DIAGRAM_CACHE = 128;

export const PELE_SAFE_OPTIONS: RenderOptions = {
	links: false,
	images: false,
	responsive: true,
	autoDirection: true,
	limit: 50_000,
	outputLimit: 1_500_000,
	maxEdges: 500
};

export interface RenderedDiagramSvg {
	status: 'svg';
	svg: string;
	type: DiagramType;
	width: number;
	height: number;
}

export type SyncDiagramResult =
	| RenderedDiagramSvg
	| { status: 'pending'; type: DiagramType | null }
	| { status: 'streaming'; type: DiagramType | null }
	| { status: 'error'; type: DiagramType | null; message: string };

export type AsyncDiagramResult =
	| RenderedDiagramSvg
	| { status: 'error'; type: DiagramType | null; message: string };

const svgCache = new Map<string, RenderedDiagramSvg>();
let peleMod: PeleModule | null = null;
let peleLoadPromise: Promise<PeleModule> | null = null;

/**
 * Loads the Pele diagram engine on demand in a single cached chunk so pages
 * without diagrams pay 0 KB upfront and all 33 diagram types render synchronously
 * after the first diagram mounts.
 */
export async function loadPele(): Promise<PeleModule> {
	if (peleMod) return peleMod;
	if (!peleLoadPromise) {
		peleLoadPromise = import('pele')
			.then((mod) => {
				peleMod = mod;
				return mod;
			})
			.catch((err) => {
				peleLoadPromise = null;
				throw err;
			});
	}
	return peleLoadPromise;
}

export async function enableDiagramZoom(
	element: HTMLElement,
	options?: ZoomOptions
): Promise<Zoom> {
	const mod = await loadPele();
	return mod.enableZoom(element, options);
}

/** FNV-1a 32-bit hash for deterministic, collision-free SVG id prefixes. */
function hashSource(input: string): string {
	let h = 0x811c9dc5;
	for (let i = 0; i < input.length; i += 1) {
		h ^= input.charCodeAt(i);
		h = Math.imul(h, 0x01000193);
	}
	return (h >>> 0).toString(36);
}

export function isDiagramFenceLanguage(lang: string | undefined): boolean {
	if (!lang) return false;
	return DIAGRAM_LANGS.has(lang.trim().toLowerCase());
}

export function isMermaidFileName(nameOrPath: string): boolean {
	const clean = nameOrPath.split(/[?#]/)[0]?.toLowerCase() ?? '';
	return clean.endsWith('.mmd') || clean.endsWith('.mermaid');
}

export function formatDiagramTypeLabel(
	type: DiagramType | null | undefined,
	fallback = 'mermaid'
): string {
	if (!type) return fallback;
	switch (type) {
		case 'gitGraph':
			return 'git graph';
		case 'quadrantChart':
			return 'quadrant';
		case 'treeView':
			return 'tree';
		case 'eventmodeling':
			return 'event model';
		default:
			return type;
	}
}

function isPeleError(err: unknown): err is PeleError {
	return err instanceof Error && 'code' in err && 'line' in err;
}

function summarizePeleError(err: unknown): string {
	if (isPeleError(err)) {
		const lines = err.message
			.split('\n')
			.map((l) => l.trim())
			.filter(Boolean);
		const first = (lines[0] || 'Invalid diagram syntax').replace(/:$/, '');
		const last = lines.length > 1 ? lines[lines.length - 1] : '';
		const detail = last && last !== first && !/^-+\^$/.test(last) ? `${first} (${last})` : first;
		if (typeof err.line === 'number' && err.line > 0 && !detail.toLowerCase().includes('line ')) {
			return `Line ${err.line}: ${detail}`;
		}
		return detail;
	}
	if (err instanceof Error) {
		return err.message.split('\n')[0]?.trim() || 'Could not render diagram';
	}
	return 'Could not render diagram';
}

function cacheSet(key: string, value: RenderedDiagramSvg): void {
	svgCache.delete(key);
	svgCache.set(key, value);
	if (svgCache.size > MAX_DIAGRAM_CACHE) {
		const oldest = svgCache.keys().next().value;
		if (oldest !== undefined) svgCache.delete(oldest);
	}
}

export function renderDiagramSync(
	source: string,
	opts?: { streaming?: boolean }
): SyncDiagramResult {
	const trimmed = source.trim();
	if (!trimmed) {
		return opts?.streaming
			? { status: 'streaming', type: null }
			: { status: 'error', type: null, message: 'Empty diagram' };
	}

	const key = `${trimmed.length}:${hashSource(trimmed)}:${trimmed.slice(0, 48)}`;
	const cached = svgCache.get(key);
	if (cached) {
		svgCache.delete(key);
		svgCache.set(key, cached);
		return cached;
	}

	if (!peleMod) {
		return opts?.streaming ? { status: 'streaming', type: null } : { status: 'pending', type: null };
	}

	const type = peleMod.detectType(trimmed);
	if (!type) {
		if (opts?.streaming) {
			return { status: 'streaming', type: null };
		}
		return { status: 'error', type: null, message: 'Unrecognized diagram syntax' };
	}

	try {
		const res = peleMod.render(trimmed, {
			...PELE_SAFE_OPTIONS,
			idPrefix: `ws-pele-${hashSource(trimmed)}`
		});
		const out: RenderedDiagramSvg = {
			status: 'svg',
			svg: res.svg,
			type: res.type,
			width: res.width,
			height: res.height
		};
		cacheSet(key, out);
		return out;
	} catch (err) {
		if (opts?.streaming) {
			return { status: 'streaming', type };
		}
		return { status: 'error', type, message: summarizePeleError(err) };
	}
}

export async function renderDiagramAsync(source: string): Promise<AsyncDiagramResult> {
	const trimmed = source.trim();
	if (!trimmed) {
		return { status: 'error', type: null, message: 'Empty diagram' };
	}

	const key = `${trimmed.length}:${hashSource(trimmed)}:${trimmed.slice(0, 48)}`;
	const cached = svgCache.get(key);
	if (cached) {
		svgCache.delete(key);
		svgCache.set(key, cached);
		return cached;
	}

	let mod: PeleModule;
	try {
		mod = await loadPele();
	} catch (err) {
		return { status: 'error', type: null, message: summarizePeleError(err) };
	}

	const type = mod.detectType(trimmed);
	if (!type) {
		return { status: 'error', type: null, message: 'Unrecognized diagram syntax' };
	}

	try {
		const res = mod.render(trimmed, {
			...PELE_SAFE_OPTIONS,
			idPrefix: `ws-pele-${hashSource(trimmed)}`
		});
		const out: RenderedDiagramSvg = {
			status: 'svg',
			svg: res.svg,
			type: res.type,
			width: res.width,
			height: res.height
		};
		cacheSet(key, out);
		return out;
	} catch (err) {
		return { status: 'error', type, message: summarizePeleError(err) };
	}
}

/**
 * Renders a fenced Mermaid/Pele diagram into the unified `.ws-diagram-block` HTML card
 * shared across Workspace chat, `.md` files, and `/btw` asides.
 */
export function renderDiagramBlockHtml(
	source: string,
	rawLang: string,
	opts?: { streaming?: boolean }
): string {
	const result = renderDiagramSync(source, { streaming: opts?.streaming });
	const highlighted = highlightCode(source, 'text').html;
	const label = formatDiagramTypeLabel(result.type, rawLang || 'mermaid');

	const stateAttr =
		result.status === 'svg'
			? 'ready'
			: result.status === 'pending'
				? 'pending'
				: result.status === 'streaming'
					? 'streaming'
					: 'error';

	const initialView =
		result.status === 'error' || result.status === 'streaming' ? 'code' : 'diagram';
	const diagramDisabled = result.status === 'error' || result.status === 'streaming';

	const stageInner =
		result.status === 'svg'
			? result.svg
			: result.status === 'pending'
				? '<div class="ws-diagram-placeholder" role="status">Rendering diagram…</div>'
				: '';

	const errorBanner =
		result.status === 'error'
			? `<div class="ws-diagram-err" role="status">${escapeHtml(result.message)}</div>`
			: result.status === 'streaming'
				? '<div class="ws-diagram-streaming" role="status">Streaming diagram…</div>'
				: '';

	return [
		`<div class="ws-diagram-block" data-ws-diagram-state="${stateAttr}" data-ws-diagram-view="${initialView}" data-ws-diagram-label="${escapeHtml(label)}">`,
		'<div class="ws-diagram-head">',
		`<span class="ws-diagram-lang">${escapeHtml(label)}</span>`,
		'<div class="ws-diagram-actions">',
		'<div class="ws-diagram-mode" role="group" aria-label="Diagram view">',
		`<button type="button" class="ws-diagram-mode-btn" data-ws-diagram-mode="diagram" aria-pressed="${initialView === 'diagram'}"${diagramDisabled ? ' disabled' : ''}>Diagram</button>`,
		`<button type="button" class="ws-diagram-mode-btn" data-ws-diagram-mode="code" aria-pressed="${initialView === 'code'}">Code</button>`,
		'</div>',
		`<button type="button" class="ws-diagram-icon-btn" data-ws-diagram-expand aria-label="Expand diagram" title="Expand & zoom"${diagramDisabled ? ' disabled' : ''}>` +
			'<svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 2h4v4M6 14H2v-4M14 2L9.5 6.5M2 14l4.5-4.5"/></svg>' +
			'</button>',
		'<button type="button" class="ws-diagram-copy" data-ws-copy-diagram aria-label="Copy diagram source">Copy</button>',
		'</div>',
		'</div>',
		errorBanner,
		`<div class="ws-diagram-stage"${initialView === 'code' ? ' hidden' : ''}>`,
		`<div class="ws-diagram-canvas">${stageInner}</div>`,
		'</div>',
		`<div class="ws-diagram-code"${initialView === 'diagram' ? ' hidden' : ''}>`,
		`<pre class="ws-code-scroll"><code class="hljs language-mermaid">${highlighted}</code></pre>`,
		'</div>',
		'</div>'
	].join('');
}

export interface DiagramLightboxPayload {
	source: string;
	label: string;
}

type LightboxListener = (payload: DiagramLightboxPayload | null) => void;
const lightboxListeners = new Set<LightboxListener>();
let currentLightbox: DiagramLightboxPayload | null = null;

export function openDiagramLightbox(source: string, label = 'mermaid'): void {
	currentLightbox = { source, label };
	for (const fn of lightboxListeners) fn(currentLightbox);
}

export function closeDiagramLightbox(): void {
	if (!currentLightbox) return;
	currentLightbox = null;
	for (const fn of lightboxListeners) fn(null);
}

export function subscribeDiagramLightbox(fn: LightboxListener): () => void {
	lightboxListeners.add(fn);
	fn(currentLightbox);
	return () => {
		lightboxListeners.delete(fn);
	};
}

export interface MarkdownImageLightboxPayload {
	images: AttachmentRef[];
	index: number;
}

type ImageLightboxListener = (payload: MarkdownImageLightboxPayload | null) => void;
const imageLightboxListeners = new Set<ImageLightboxListener>();
let currentImageLightbox: MarkdownImageLightboxPayload | null = null;

export function openMarkdownImageLightbox(images: AttachmentRef[], index = 0): void {
	if (images.length === 0) return;
	const safeIndex = ((index % images.length) + images.length) % images.length;
	currentImageLightbox = { images, index: safeIndex };
	for (const fn of imageLightboxListeners) fn(currentImageLightbox);
}

export function closeMarkdownImageLightbox(): void {
	if (!currentImageLightbox) return;
	currentImageLightbox = null;
	for (const fn of imageLightboxListeners) fn(null);
}

export function subscribeMarkdownImageLightbox(fn: ImageLightboxListener): () => void {
	imageLightboxListeners.add(fn);
	fn(currentImageLightbox);
	return () => {
		imageLightboxListeners.delete(fn);
	};
}

/**
 * Opens the shared AttachmentLightbox for a clicked Markdown image. If the image
 * sits inside a carousel, all loaded slide images are included in order so
 * Prev/Next steps across the carousel slides at full size.
 */
export function openLightboxForMarkdownImage(img: HTMLImageElement): void {
	const src = img.currentSrc || img.src;
	if (!src || img.classList.contains('ws-md-img--broken')) return;

	const carousel = img.closest<HTMLElement>('[data-ws-carousel]');
	const candidates = carousel
		? Array.from(carousel.querySelectorAll<HTMLImageElement>('img.ws-md-img'))
		: [img];

	const items: AttachmentRef[] = [];
	let activeIndex = 0;
	for (const el of candidates) {
		const elSrc = el.currentSrc || el.src;
		if (!elSrc || el.classList.contains('ws-md-img--broken')) continue;
		if (el === img) activeIndex = items.length;
		const relPath = el.dataset.wsRelImg || '';
		const name =
			el.getAttribute('alt')?.trim() ||
			el.dataset.wsImgName ||
			(relPath ? fileBaseName(relPath) : '') ||
			'Image';
		items.push({
			id: relPath || elSrc,
			name,
			path: relPath || undefined,
			width: el.naturalWidth || undefined,
			height: el.naturalHeight || undefined,
			is_image: true,
			preview_url: elSrc
		});
	}

	if (items.length > 0) {
		openMarkdownImageLightbox(items, activeIndex);
	}
}

/**
 * Activates slide `nextIndex` (wrapping around) inside a `.ws-carousel` element,
 * updating hidden panels, slide counter, caption, dots, and any newly visible table fades.
 */
export function activateCarouselSlide(carousel: HTMLElement, nextIndex: number): void {
	const stage = carousel.querySelector<HTMLElement>(':scope > .ws-carousel-stage');
	if (!stage) return;
	const slides = Array.from(stage.querySelectorAll<HTMLElement>(':scope > .ws-carousel-slide'));
	const total = slides.length;
	if (total === 0) return;

	const targetIdx = ((nextIndex % total) + total) % total;
	carousel.dataset.wsCarouselIndex = String(targetIdx);

	for (let i = 0; i < total; i += 1) {
		const isActive = i === targetIdx;
		slides[i].hidden = !isActive;
		slides[i].setAttribute('aria-hidden', String(!isActive));
	}

	const countEl = carousel.querySelector<HTMLElement>(':scope > .ws-carousel-head .ws-carousel-count');
	if (countEl) {
		countEl.textContent = `${targetIdx + 1} / ${total}`;
	}

	const captionEl = carousel.querySelector<HTMLElement>(
		':scope > .ws-carousel-head .ws-carousel-caption'
	);
	if (captionEl) {
		const caption = slides[targetIdx]?.dataset.wsSlideCaption ?? '';
		captionEl.textContent = caption;
		captionEl.hidden = caption.length === 0;
	}

	const dots = carousel.querySelectorAll<HTMLButtonElement>(
		':scope > .ws-carousel-head [data-ws-carousel-dot]'
	);
	for (const dot of dots) {
		const dotIdx = Number(dot.dataset.wsCarouselDot);
		const active = dotIdx === targetIdx;
		dot.classList.toggle('is-active', active);
		dot.setAttribute('aria-pressed', String(active));
	}

	// Re-evaluate table scroll-fade indicators on any tables inside the newly shown slide.
	const activeSlide = slides[targetIdx];
	if (activeSlide) {
		for (const wrap of activeSlide.querySelectorAll<HTMLDivElement>('.ws-md-table-wrap')) {
			const shell = wrap.closest('.ws-md-table-shell');
			if (!shell) continue;
			const canRight = wrap.scrollWidth - wrap.clientWidth - wrap.scrollLeft > 4;
			shell.classList.toggle('has-overflow-right', canRight);
		}
	}
}

export type FetchFsRawBlobFn = (
	machine: string,
	path: string,
	opts?: { download?: boolean; worktree?: string; signal?: AbortSignal }
) => Promise<{ blob: Blob; contentType: string; etag?: string }>;

export interface EnhanceMarkdownOptions {
	machine?: string;
	worktree?: string;
	/** Optional override for unit tests; defaults to workspace `api.fetchFsRawBlob`. */
	fetchBlob?: FetchFsRawBlobFn;
	/** Increment to explicitly retry transiently exhausted guest images. */
	retryNonce?: number;
}

let cachedDefaultFetchBlob: FetchFsRawBlobFn | null = null;
async function loadDefaultFetchBlob(): Promise<FetchFsRawBlobFn> {
	if (!cachedDefaultFetchBlob) {
		const mod = await import('./api');
		cachedDefaultFetchBlob = mod.fetchFsRawBlob;
	}
	return cachedDefaultFetchBlob;
}

const PERMANENT_IMAGE_ERROR_STATUSES = new Set([400, 403, 404, 410, 413, 415]);
const GUEST_IMAGE_RETRY_DELAYS_MS = [1500, 4000] as const;

function extractImageErrorStatus(err: unknown): number | undefined {
	if (err && typeof err === 'object' && 'status' in err) {
		const st = (err as { status?: unknown }).status;
		if (typeof st === 'number' && Number.isFinite(st)) return st;
	}
	if (err instanceof Error) {
		const m = err.message.trim().match(/^(?:HTTP\s+)?(400|403|404|410|413|415)\b/i);
		if (m) return Number(m[1]);
	}
	return undefined;
}

function isImageAbortError(err: unknown): boolean {
	return err instanceof Error && err.name === 'AbortError';
}

function isPermanentImageFetchError(err: unknown): boolean {
	const status = extractImageErrorStatus(err);
	return status !== undefined && PERMANENT_IMAGE_ERROR_STATUSES.has(status);
}

/**
 * Hydrates pending `.ws-diagram-block[data-ws-diagram-state="pending"]` nodes,
 * local guest images (`img[data-ws-rel-img]`), broken-image fallbacks,
 * carousel keyboard navigation, and `.has-overflow-right` on `.ws-md-table-wrap`.
 */
export function enhanceMarkdown(
	node: HTMLElement,
	initialOpts?: EnhanceMarkdownOptions
): { update: (nextOpts?: EnhanceMarkdownOptions) => void; destroy: () => void } {
	let destroyed = false;
	let currentMachine = initialOpts?.machine?.trim() || '';
	let currentWorktree = initialOpts?.worktree?.trim() || undefined;
	let currentFetchBlob = initialOpts?.fetchBlob;
	let currentRetryNonce = initialOpts?.retryNonce;
	const tableCleanups = new Map<HTMLDivElement, () => void>();
	const imgListenerCleanups = new Map<HTMLImageElement, () => void>();
	const imgRetryTimers = new Map<HTMLImageElement, ReturnType<typeof setTimeout>>();
	const exhaustedTransientKeys = new Map<HTMLImageElement, string>();
	const hydratingImages = new Map<HTMLImageElement, { key: string; gen: number }>();
	let nextHydrateGen = 0;
	let imgAbort = new AbortController();

	const clearHydrating = (img: HTMLImageElement, gen: number) => {
		if (hydratingImages.get(img)?.gen === gen) {
			hydratingImages.delete(img);
		}
	};

	const clearAllImageRetryTimers = () => {
		for (const timer of imgRetryTimers.values()) {
			clearTimeout(timer);
		}
		imgRetryTimers.clear();
	};

	const updateTableWrap = (wrap: HTMLDivElement) => {
		const shell = wrap.closest('.ws-md-table-shell');
		if (!shell) return;
		const canRight = wrap.scrollWidth - wrap.clientWidth - wrap.scrollLeft > 4;
		shell.classList.toggle('has-overflow-right', canRight);
	};

	const ro =
		typeof ResizeObserver !== 'undefined'
			? new ResizeObserver((entries) => {
					for (const entry of entries) {
						if (entry.target instanceof HTMLDivElement) {
							updateTableWrap(entry.target);
						}
					}
				})
			: null;

	const syncTables = () => {
		const wraps = new Set(Array.from(node.querySelectorAll<HTMLDivElement>('.ws-md-table-wrap')));
		for (const [wrap, off] of tableCleanups) {
			if (!wraps.has(wrap)) {
				off();
				tableCleanups.delete(wrap);
			}
		}
		for (const wrap of wraps) {
			if (!tableCleanups.has(wrap)) {
				const onScroll = () => updateTableWrap(wrap);
				wrap.addEventListener('scroll', onScroll, { passive: true });
				ro?.observe(wrap);
				tableCleanups.set(wrap, () => {
					wrap.removeEventListener('scroll', onScroll);
					ro?.unobserve(wrap);
				});
			}
			updateTableWrap(wrap);
		}
	};

	const markImageReady = (img: HTMLImageElement) => {
		img.classList.remove('ws-md-img--pending', 'ws-md-img--broken');
		img.hidden = false;
		img.dataset.wsImgReady = '1';
		img.tabIndex = 0;
		img.setAttribute('role', 'button');
		const alt = img.getAttribute('alt')?.trim() || img.dataset.wsImgName || 'image';
		img.setAttribute('aria-label', `Expand ${alt}`);
		const next = img.nextElementSibling;
		if (next?.classList.contains('ws-md-img-error')) {
			next.remove();
		}
	};

	const markImageBroken = (img: HTMLImageElement) => {
		img.classList.remove('ws-md-img--pending');
		img.classList.add('ws-md-img--broken');
		delete img.dataset.wsImgReady;
		img.removeAttribute('tabindex');
		img.removeAttribute('role');
		img.hidden = true;

		if (img.nextElementSibling?.classList.contains('ws-md-img-error')) return;
		const fallback = document.createElement('span');
		fallback.className = 'ws-md-img-error';
		fallback.setAttribute('role', 'img');
		const alt = img.getAttribute('alt')?.trim() || '';
		const name = img.dataset.wsImgName || (img.dataset.wsRelImg ? fileBaseName(img.dataset.wsRelImg) : '');
		const label = alt || name || 'Image';
		fallback.setAttribute('aria-label', `${label} (unavailable)`);
		fallback.innerHTML =
			'<svg class="ws-md-img-error-icon" width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="3" width="12" height="10" rx="1.5"/><circle cx="5.75" cy="6.5" r="1"/><path d="M14 10.5l-3.2-3.2a1 1 0 0 0-1.4 0L4.5 12.2"/></svg>' +
			`<span class="ws-md-img-error-label">${escapeHtml(label)}</span>` +
			'<span class="ws-md-img-error-meta">Image unavailable</span>';
		img.insertAdjacentElement('afterend', fallback);
	};

	const hydrateGuestImages = () => {
		const allImgs = Array.from(node.querySelectorAll<HTMLImageElement>('img.ws-md-img'));
		const liveSet = new Set(allImgs);
		for (const [img, off] of imgListenerCleanups) {
			if (!liveSet.has(img)) {
				off();
				imgListenerCleanups.delete(img);
			}
		}
		for (const [img, timer] of imgRetryTimers) {
			if (!liveSet.has(img)) {
				clearTimeout(timer);
				imgRetryTimers.delete(img);
			}
		}
		for (const img of exhaustedTransientKeys.keys()) {
			if (!liveSet.has(img)) {
				exhaustedTransientKeys.delete(img);
			}
		}
		for (const img of hydratingImages.keys()) {
			if (!liveSet.has(img)) {
				hydratingImages.delete(img);
			}
		}

		const pendingGuestImgs: Array<{ img: HTMLImageElement; gen: number }> = [];

		for (const img of allImgs) {
			if (!imgListenerCleanups.has(img)) {
				const onLoad = () => {
					if (destroyed) return;
					if (img.naturalWidth > 0) {
						markImageReady(img);
					}
				};
				const onError = () => {
					if (destroyed) return;
					// Ignore empty src before guest hydration completes.
					if (img.dataset.wsRelImg && !img.getAttribute('src')) return;
					markImageBroken(img);
				};
				img.addEventListener('load', onLoad);
				img.addEventListener('error', onError);
				imgListenerCleanups.set(img, () => {
					img.removeEventListener('load', onLoad);
					img.removeEventListener('error', onError);
				});
			}

			const relPath = img.dataset.wsRelImg;
			if (!relPath) {
				// External http(s) image.
				if (img.complete && img.getAttribute('src')) {
					if (img.naturalWidth > 0) {
						markImageReady(img);
					} else {
						markImageBroken(img);
					}
				}
				continue;
			}

			if (!currentMachine) continue;

			const hydratedKey = `${currentMachine}\0${currentWorktree ?? ''}\0${relPath}`;
			if (img.dataset.wsImgHydratedKey === hydratedKey) continue;
			if (exhaustedTransientKeys.get(img) === hydratedKey) continue;
			if (imgRetryTimers.has(img)) continue;

			const cacheKey = `${currentMachine}:raw:${relPath}`;
			const cached = fsBlobCache.get(cacheKey);
			if (cached) {
				exhaustedTransientKeys.delete(img);
				hydratingImages.delete(img);
				delete img.dataset.wsImgRetryCount;
				img.dataset.wsImgHydratedKey = hydratedKey;
				img.classList.remove('ws-md-img--broken');
				img.hidden = false;
				if (img.nextElementSibling?.classList.contains('ws-md-img-error')) {
					img.nextElementSibling.remove();
				}
				img.src = cached.url;
				if (img.complete && img.naturalWidth > 0) {
					markImageReady(img);
				} else {
					img.classList.remove('ws-md-img--pending');
				}
				continue;
			}

			if (hydratingImages.get(img)?.key === hydratedKey) continue;
			const gen = ++nextHydrateGen;
			hydratingImages.set(img, { key: hydratedKey, gen });
			pendingGuestImgs.push({ img, gen });
		}

		if (pendingGuestImgs.length === 0 || !currentMachine) return;

		const machineAtStart = currentMachine;
		const worktreeAtStart = currentWorktree;
		const signal = imgAbort.signal;

		let cursor = 0;
		const worker = async () => {
			while (cursor < pendingGuestImgs.length && !destroyed && !signal.aborted) {
				const { img, gen } = pendingGuestImgs[cursor++];
				const relPath = img.dataset.wsRelImg;
				if (!relPath || !img.isConnected || hydratingImages.get(img)?.gen !== gen) continue;
				const hydratedKey = `${machineAtStart}\0${worktreeAtStart ?? ''}\0${relPath}`;
				const cacheKey = `${machineAtStart}:raw:${relPath}`;
				const cached = fsBlobCache.get(cacheKey);
				if (cached) {
					exhaustedTransientKeys.delete(img);
					delete img.dataset.wsImgRetryCount;
					img.dataset.wsImgHydratedKey = hydratedKey;
					clearHydrating(img, gen);
					img.classList.remove('ws-md-img--pending', 'ws-md-img--broken');
					img.hidden = false;
					if (img.nextElementSibling?.classList.contains('ws-md-img-error')) {
						img.nextElementSibling.remove();
					}
					img.src = cached.url;
					continue;
				}
				try {
					const fetchFn = currentFetchBlob ?? (await loadDefaultFetchBlob());
					const { blob, contentType, etag } = await fetchFn(machineAtStart, relPath, {
						worktree: worktreeAtStart,
						signal
					});
					if (
						destroyed ||
						signal.aborted ||
						!img.isConnected ||
						hydratingImages.get(img)?.gen !== gen
					) {
						clearHydrating(img, gen);
						return;
					}
					const mime = (contentType || blob.type || '').split(';')[0].trim().toLowerCase();
					if (mime && !mime.startsWith('image/')) {
						exhaustedTransientKeys.delete(img);
						delete img.dataset.wsImgRetryCount;
						img.dataset.wsImgHydratedKey = hydratedKey;
						clearHydrating(img, gen);
						markImageBroken(img);
						continue;
					}
					const entry = fsBlobCache.set(cacheKey, blob, etag);
					exhaustedTransientKeys.delete(img);
					delete img.dataset.wsImgRetryCount;
					img.dataset.wsImgHydratedKey = hydratedKey;
					clearHydrating(img, gen);
					img.classList.remove('ws-md-img--pending', 'ws-md-img--broken');
					img.hidden = false;
					if (img.nextElementSibling?.classList.contains('ws-md-img-error')) {
						img.nextElementSibling.remove();
					}
					img.src = entry.url;
				} catch (err) {
					clearHydrating(img, gen);
					if (
						destroyed ||
						signal.aborted ||
						!img.isConnected ||
						isImageAbortError(err) ||
						hydratingImages.has(img)
					) {
						return;
					}
					if (isPermanentImageFetchError(err)) {
						exhaustedTransientKeys.delete(img);
						delete img.dataset.wsImgRetryCount;
						img.dataset.wsImgHydratedKey = hydratedKey;
						markImageBroken(img);
						continue;
					}
					// Transient failure (network error, 5xx, timeout): never stamp wsImgHydratedKey.
					const attempt = Number(img.dataset.wsImgRetryCount ?? '0');
					if (attempt < GUEST_IMAGE_RETRY_DELAYS_MS.length) {
						img.dataset.wsImgRetryCount = String(attempt + 1);
						const delayMs = GUEST_IMAGE_RETRY_DELAYS_MS[attempt];
						const prevTimer = imgRetryTimers.get(img);
						if (prevTimer !== undefined) clearTimeout(prevTimer);
						const timer = setTimeout(() => {
							imgRetryTimers.delete(img);
							if (destroyed || signal.aborted || !img.isConnected) return;
							hydrateGuestImages();
						}, delayMs);
						imgRetryTimers.set(img, timer);
					} else {
						delete img.dataset.wsImgRetryCount;
						exhaustedTransientKeys.set(img, hydratedKey);
						markImageBroken(img);
					}
				}
			}
		};

		const workers = Array.from({ length: Math.min(4, pendingGuestImgs.length) }, () => worker());
		void Promise.all(workers);
	};

	const onKeyDown = (event: KeyboardEvent) => {
		const target = event.target as HTMLElement | null;
		if (!target) return;

		if (
			(event.key === 'Enter' || event.key === ' ') &&
			target instanceof HTMLImageElement &&
			target.classList.contains('ws-md-img') &&
			target.dataset.wsImgReady === '1'
		) {
			event.preventDefault();
			openLightboxForMarkdownImage(target);
			return;
		}

		const carousel = target.closest<HTMLElement>('[data-ws-carousel]');
		if (!carousel) return;
		if (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA') return;

		const total = Number(carousel.dataset.wsCarouselCount ?? '0');
		if (total <= 1) return;
		const current = Number(carousel.dataset.wsCarouselIndex ?? '0');

		if (event.key === 'ArrowLeft') {
			event.preventDefault();
			activateCarouselSlide(carousel, current - 1);
		} else if (event.key === 'ArrowRight') {
			event.preventDefault();
			activateCarouselSlide(carousel, current + 1);
		} else if (event.key === 'Home') {
			event.preventDefault();
			activateCarouselSlide(carousel, 0);
		} else if (event.key === 'End') {
			event.preventDefault();
			activateCarouselSlide(carousel, total - 1);
		}
	};
	node.addEventListener('keydown', onKeyDown);

	const hydrateBlock = async (block: HTMLElement) => {
		if (block.dataset.wsDiagramHydrating === '1') return;
		const codeEl = block.querySelector<HTMLElement>('.ws-diagram-code code');
		const source = codeEl?.textContent ?? '';
		if (!source.trim()) return;
		block.dataset.wsDiagramHydrating = '1';

		const res = await renderDiagramAsync(source);
		if (destroyed || !block.isConnected) return;
		delete block.dataset.wsDiagramHydrating;

		const canvas = block.querySelector<HTMLElement>('.ws-diagram-canvas');
		const stage = block.querySelector<HTMLElement>('.ws-diagram-stage');
		const codeWrap = block.querySelector<HTMLElement>('.ws-diagram-code');
		const diagBtn = block.querySelector<HTMLButtonElement>('[data-ws-diagram-mode="diagram"]');
		const codeBtn = block.querySelector<HTMLButtonElement>('[data-ws-diagram-mode="code"]');
		const expandBtn = block.querySelector<HTMLButtonElement>('[data-ws-diagram-expand]');
		const langEl = block.querySelector<HTMLElement>('.ws-diagram-lang');

		if (res.status === 'svg' && canvas) {
			canvas.innerHTML = res.svg;
			block.dataset.wsDiagramState = 'ready';
			const label = formatDiagramTypeLabel(res.type);
			block.dataset.wsDiagramLabel = label;
			if (langEl) langEl.textContent = label;
			if (diagBtn) diagBtn.disabled = false;
			if (expandBtn) expandBtn.disabled = false;
			if (block.dataset.wsDiagramView !== 'code') {
				block.dataset.wsDiagramView = 'diagram';
				if (stage) stage.hidden = false;
				if (codeWrap) codeWrap.hidden = true;
				if (diagBtn) diagBtn.setAttribute('aria-pressed', 'true');
				if (codeBtn) codeBtn.setAttribute('aria-pressed', 'false');
			}
		} else if (res.status === 'error') {
			block.dataset.wsDiagramState = 'error';
			block.dataset.wsDiagramView = 'code';
			if (stage) stage.hidden = true;
			if (codeWrap) codeWrap.hidden = false;
			if (diagBtn) {
				diagBtn.disabled = true;
				diagBtn.setAttribute('aria-pressed', 'false');
			}
			if (codeBtn) codeBtn.setAttribute('aria-pressed', 'true');
			if (expandBtn) expandBtn.disabled = true;
			if (!block.querySelector('.ws-diagram-err')) {
				const errDiv = document.createElement('div');
				errDiv.className = 'ws-diagram-err';
				errDiv.setAttribute('role', 'status');
				errDiv.textContent = res.message;
				const head = block.querySelector('.ws-diagram-head');
				head?.insertAdjacentElement('afterend', errDiv);
			}
		}
	};

	const syncDiagrams = () => {
		const pending = node.querySelectorAll<HTMLElement>(
			'.ws-diagram-block[data-ws-diagram-state="pending"]'
		);
		for (const block of pending) {
			void hydrateBlock(block);
		}
		// Warm pele in the background when a streaming diagram fence opens so the
		// moment the first complete statement arrives it renders synchronously.
		if (
			!peleMod &&
			node.querySelector('.ws-diagram-block[data-ws-diagram-state="streaming"]')
		) {
			void loadPele();
		}
	};

	let scheduled = false;
	const scheduleSync = () => {
		if (scheduled || destroyed) return;
		scheduled = true;
		queueMicrotask(() => {
			scheduled = false;
			if (destroyed) return;
			syncTables();
			syncDiagrams();
			hydrateGuestImages();
		});
	};

	syncTables();
	syncDiagrams();
	hydrateGuestImages();

	const mo =
		typeof MutationObserver !== 'undefined'
			? new MutationObserver(() => {
					scheduleSync();
				})
			: null;
	mo?.observe(node, { childList: true, subtree: true });

	const onOnline = () => {
		if (destroyed || exhaustedTransientKeys.size === 0) return;
		exhaustedTransientKeys.clear();
		scheduleSync();
	};
	if (typeof window !== 'undefined') {
		window.addEventListener('online', onOnline);
	}

	return {
		update(nextOpts?: EnhanceMarkdownOptions) {
			const nextMachine = nextOpts?.machine?.trim() || '';
			const nextWorktree = nextOpts?.worktree?.trim() || undefined;
			const nextFetch = nextOpts?.fetchBlob;
			const nextRetryNonce = nextOpts?.retryNonce;
			if (
				nextMachine !== currentMachine ||
				nextWorktree !== currentWorktree ||
				nextFetch !== currentFetchBlob ||
				nextRetryNonce !== currentRetryNonce
			) {
				clearAllImageRetryTimers();
				exhaustedTransientKeys.clear();
				hydratingImages.clear();
				imgAbort.abort();
				imgAbort = new AbortController();
				currentMachine = nextMachine;
				currentWorktree = nextWorktree;
				currentFetchBlob = nextFetch;
				currentRetryNonce = nextRetryNonce;
				scheduleSync();
			}
		},
		destroy() {
			destroyed = true;
			clearAllImageRetryTimers();
			exhaustedTransientKeys.clear();
			hydratingImages.clear();
			imgAbort.abort();
			if (typeof window !== 'undefined') {
				window.removeEventListener('online', onOnline);
			}
			node.removeEventListener('keydown', onKeyDown);
			mo?.disconnect();
			for (const off of tableCleanups.values()) off();
			tableCleanups.clear();
			for (const off of imgListenerCleanups.values()) off();
			imgListenerCleanups.clear();
			ro?.disconnect();
		}
	};
}
