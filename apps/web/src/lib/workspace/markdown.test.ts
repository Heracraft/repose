import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	activateCarouselSlide,
	closeMarkdownImageLightbox,
	enhanceMarkdown,
	subscribeMarkdownImageLightbox,
	type FetchFsRawBlobFn,
	type MarkdownImageLightboxPayload
} from './diagrams';
import { extractMarkdownHeadings, fsBlobCache, normalizeFsEtag } from './fs';
import {
	handleMarkdownClick,
	isCarouselFenceLanguage,
	renderMarkdown,
	splitCarouselSlides,
	type MarkdownFileClick
} from './markdown';
import { splitStableMarkdownBlocks } from './streamingMarkdown';

describe('Workspace Markdown parity', () => {
	beforeEach(() => {
		fsBlobCache.clear();
		closeMarkdownImageLightbox();
	});

	afterEach(() => {
		vi.restoreAllMocks();
		fsBlobCache.clear();
		closeMarkdownImageLightbox();
	});

	it('parses carousel fences, respects inner code fences, and navigates via clicks and keyboard', () => {
		expect(isCarouselFenceLanguage('carousel')).toBe(true);
		expect(isCarouselFenceLanguage('CAROUSEL')).toBe(true);
		expect(isCarouselFenceLanguage('ts')).toBe(false);

		const md = [
			'````carousel',
			'![Slide One Light](/home/dev/shots/one.png)',
			'<!-- slide -->',
			'![Slide Two Dark](/home/dev/shots/two.png)',
			'<!-- slide -->',
			'```html',
			'<!-- slide -->',
			'<div>literal marker inside code block</div>',
			'```',
			'````'
		].join('\n');

		const slides = splitCarouselSlides(md.replace(/^`{4}carousel\n|\n`{4}$/g, ''));
		expect(slides).toHaveLength(3);
		expect(slides[2]).toContain('<!-- slide -->');

		const html = renderMarkdown(md, { basePath: '/home/dev/docs/report.md' });
		expect(html).not.toContain('ws-code-lang">carousel');
		expect(html).toContain('data-ws-carousel');
		expect(html).toContain('data-ws-carousel-count="3"');
		expect(html).toContain('1 / 3');
		expect(html).toContain('Slide One Light');
		expect(html).toContain('data-ws-rel-img="/home/dev/shots/one.png"');
		expect(html).toContain('data-ws-rel-img="/home/dev/shots/two.png"');

		// Mount into DOM and test Prev/Next, dots, and keyboard navigation.
		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = html;
		document.body.appendChild(host);
		const onClick = (ev: MouseEvent) => handleMarkdownClick(ev);
		host.addEventListener('click', onClick);
		const enhanced = enhanceMarkdown(host);

		try {
			const carousel = host.querySelector<HTMLElement>('[data-ws-carousel]')!;
			const slideEls = carousel.querySelectorAll<HTMLElement>('[data-ws-carousel-slide]');
			const countEl = carousel.querySelector<HTMLElement>('.ws-carousel-count')!;
			const captionEl = carousel.querySelector<HTMLElement>('.ws-carousel-caption')!;

			expect(slideEls[0].hidden).toBe(false);
			expect(slideEls[1].hidden).toBe(true);
			expect(slideEls[2].hidden).toBe(true);

			// Click Next -> Slide 2
			carousel.querySelector<HTMLButtonElement>('[data-ws-carousel-next]')!.click();
			expect(carousel.dataset.wsCarouselIndex).toBe('1');
			expect(slideEls[0].hidden).toBe(true);
			expect(slideEls[1].hidden).toBe(false);
			expect(countEl.textContent).toBe('2 / 3');
			expect(captionEl.textContent).toBe('Slide Two Dark');

			// Keyboard ArrowRight -> Slide 3 (code block)
			carousel.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
			expect(carousel.dataset.wsCarouselIndex).toBe('2');
			expect(slideEls[2].hidden).toBe(false);
			expect(countEl.textContent).toBe('3 / 3');
			expect(captionEl.hidden).toBe(true);

			// Click dot 0 -> back to Slide 1
			carousel.querySelector<HTMLButtonElement>('[data-ws-carousel-dot="0"]')!.click();
			expect(carousel.dataset.wsCarouselIndex).toBe('0');
			expect(slideEls[0].hidden).toBe(false);

			// Keyboard ArrowLeft wraps around to Slide 3
			carousel.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true }));
			expect(carousel.dataset.wsCarouselIndex).toBe('2');
		} finally {
			enhanced.destroy();
			host.removeEventListener('click', onClick);
			host.remove();
		}
	});

	it('keeps streaming 4-backtick carousels atomic and renders partial slides without errors', () => {
		const partial = [
			'Intro paragraph.',
			'',
			'````carousel',
			'```ts',
			'const x = 1;',
			'```',
			'',
			'<!-- slide -->',
			'![Draft](/home/dev/draft.png)'
		].join('\n');

		const blocks = splitStableMarkdownBlocks(partial);
		expect(blocks).toHaveLength(2);
		expect(blocks[0]).toBe('Intro paragraph.');
		expect(blocks[1]).toContain('````carousel');

		const emptyStreaming = renderMarkdown('````carousel\n', { streaming: true });
		expect(emptyStreaming).toContain('ws-carousel--streaming');

		// Headings inside 4-backtick fences with nested 3-backtick blocks must not leak into TOC.
		const tocMd = [
			'# Real Title',
			'````carousel',
			'```md',
			'# Inner Code Heading',
			'```',
			'````',
			'## Real Section'
		].join('\n');
		expect(extractMarkdownHeadings(tocMd).map((h) => h.text)).toEqual([
			'Real Title',
			'Real Section'
		]);
	});

	it('renders all five GitHub-style alerts without literal [!TYPE] markers', () => {
		const md = [
			'> [!NOTE]',
			'> Useful note with `inline`.',
			'',
			'> [!TIP] Inline tip text.',
			'',
			'> [!IMPORTANT]',
			'>',
			'> Multi-paragraph important notice.',
			'',
			'> [!WARNING]',
			'> Check memory usage.',
			'',
			'> [!CAUTION]',
			'> Destructive action.'
		].join('\n');

		const html = renderMarkdown(md);
		for (const kind of ['note', 'tip', 'important', 'warning', 'caution']) {
			expect(html).toContain(`ws-md-alert--${kind}`);
		}
		expect(html).not.toContain('[!NOTE]');
		expect(html).not.toContain('[!TIP]');
		expect(html).not.toContain('[!IMPORTANT]');
		expect(html).not.toContain('[!WARNING]');
		expect(html).not.toContain('[!CAUTION]');
		expect(html).toContain('Useful note with <code class="ws-inline-code">inline</code>.');
		expect(html).toContain('Inline tip text.');
		expect(html).toContain('Multi-paragraph important notice.');
	});

	it('renders GFM task lists cleanly without duplicate native inputs', () => {
		const md = [
			'- [x] Completed step',
			'- [ ] Pending step',
			'  - [x] Nested check'
		].join('\n');

		const html = renderMarkdown(md);
		expect(html).toContain('ws-md-task-item is-checked');
		expect(html).toContain('aria-checked="true"');
		expect(html).toContain('aria-checked="false"');
		expect(html).not.toContain('<input');
	});

	it('renders safe <details>/<summary>, strips HTML comments, allows <br>, and blocks XSS', () => {
		const safeMd = [
			'<!-- hidden comment -->',
			'<details open>',
			'<summary>Inspect `logs`</summary>',
			'',
			'Body with **bold**.',
			'</details>',
			'',
			'| Col |',
			'| --- |',
			'| Line 1<br>Line 2 |'
		].join('\n');

		const safeHtml = renderMarkdown(safeMd);
		expect(safeHtml).not.toContain('hidden comment');
		expect(safeHtml).toContain('<details class="ws-md-details" open>');
		expect(safeHtml).toContain(
			'<summary class="ws-md-summary"><span class="ws-md-summary-label">Inspect <code class="ws-inline-code">logs</code></span></summary>'
		);
		expect(safeHtml).toContain('<strong>bold</strong>');
		expect(safeHtml).toContain('Line 1<br />Line 2');

		// XSS vectors MUST remain strictly blocked or escaped.
		const xssMd = [
			'<details open ontoggle="alert(1)"><summary onclick="alert(2)">Bad</summary>x</details>',
			'<script>alert(3)</script>',
			'<img src=x onerror="alert(4)">',
			'<svg onload="alert(5)"></svg>',
			'[click](javascript:alert(6))',
			'[vb](vbscript:msgbox(7))',
			'![bad](javascript:alert(8))',
			'![data](data:text/html,<script>alert(9)</script>)'
		].join('\n\n');

		const xssHtml = renderMarkdown(xssMd, { basePath: '/home/dev/doc.md' });
		expect(xssHtml).not.toContain('<script');
		expect(xssHtml).not.toContain('ontoggle="alert');
		expect(xssHtml).not.toContain('onclick="alert');
		expect(xssHtml).not.toContain('onerror="alert');
		expect(xssHtml).not.toContain('onload="alert');
		expect(xssHtml.toLowerCase()).not.toContain('href="javascript:');
		expect(xssHtml.toLowerCase()).not.toContain('href="vbscript:');
		expect(xssHtml.toLowerCase()).not.toContain('src="javascript:');
		expect(xssHtml.toLowerCase()).not.toContain('src="data:');
	});

	it('resolves file://, ~/ , absolute guest, and relative links & images across File and Chat surfaces', () => {
		const md = [
			'[Abs](file:///home/dev/repo/src/main.ts#L10-L25)',
			'[Rel](./sub/guide.md#L4)',
			'![AbsImg](/home/dev/shots/a.png)',
			'![FileImg](file:///home/dev/shots/b.png)',
			'![RelImg](./img/c.png)',
			'![Remote](https://example.com/logo.png)'
		].join('\n\n');

		const fileHtml = renderMarkdown(md, { basePath: '/home/dev/repo/docs/README.md' });
		expect(fileHtml).toContain('data-ws-file-path="/home/dev/repo/src/main.ts"');
		expect(fileHtml).toContain('data-ws-file-start="10"');
		expect(fileHtml).toContain('data-ws-file-end="25"');
		expect(fileHtml).toContain('data-ws-file-path="/home/dev/repo/docs/sub/guide.md"');
		expect(fileHtml).toContain('data-ws-rel-img="/home/dev/shots/a.png"');
		expect(fileHtml).toContain('data-ws-rel-img="/home/dev/shots/b.png"');
		expect(fileHtml).toContain('data-ws-rel-img="/home/dev/repo/docs/img/c.png"');
		expect(fileHtml).toContain('src="https://example.com/logo.png"');

		const chatHtml = renderMarkdown(md, { baseDir: '/home/dev/repo' });
		expect(chatHtml).toContain('data-ws-file-path="/home/dev/repo/sub/guide.md"');
		expect(chatHtml).toContain('data-ws-rel-img="/home/dev/shots/a.png"');
		expect(chatHtml).toContain('data-ws-rel-img="/home/dev/shots/b.png"');
		expect(chatHtml).toContain('data-ws-rel-img="/home/dev/repo/img/c.png"');

		// Verify click delegation dispatches exact path + line range.
		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = fileHtml;
		const clicks: MarkdownFileClick[] = [];
		host.addEventListener('click', (ev) => handleMarkdownClick(ev, (c) => clicks.push(c)));
		host.querySelector<HTMLButtonElement>('[data-ws-file-path="/home/dev/repo/src/main.ts"]')!.click();
		expect(clicks).toEqual([
			{ path: '/home/dev/repo/src/main.ts', startLine: 10, endLine: 25, altKey: false }
		]);
	});

	it('hydrates guest images via fetchFsRawBlob, handles broken fallbacks, and opens lightbox on click', async () => {
		const fakeUrl = 'blob:http://localhost/fake-img-1';
		vi.spyOn(URL, 'createObjectURL').mockReturnValue(fakeUrl);
		vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async (_machine, path) => {
			if (path.endsWith('missing.png')) {
				throw new Error('404 Not Found');
			}
			return {
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: 'etag-1'
			};
		});

		const md = [
			'![Good Shot](/home/dev/good.png)',
			'',
			'![Missing Shot](/home/dev/missing.png)'
		].join('\n');

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(md, { baseDir: '/home/dev' });
		document.body.appendChild(host);
		host.addEventListener('click', (ev) => handleMarkdownClick(ev));

		let latestLightbox: MarkdownImageLightboxPayload | null = null;
		const unsub = subscribeMarkdownImageLightbox((p) => {
			latestLightbox = p;
		});

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-box',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
			await vi.waitFor(() => {
				expect(fetchSpy).toHaveBeenCalledTimes(2);
				expect(imgs[0].src).toBe(fakeUrl);
			});

			// Simulate browser decode success on first image -> opens lightbox on click.
			Object.defineProperty(imgs[0], 'naturalWidth', { value: 1440, configurable: true });
			Object.defineProperty(imgs[0], 'naturalHeight', { value: 900, configurable: true });
			imgs[0].dispatchEvent(new Event('load'));
			expect(imgs[0].dataset.wsImgReady).toBe('1');

			imgs[0].click();
			expect(latestLightbox).not.toBeNull();
			expect(latestLightbox!.images[0].name).toBe('Good Shot');
			expect(latestLightbox!.images[0].preview_url).toBe(fakeUrl);

			// Second image failed fetch -> hidden img + clean fallback chip.
			await vi.waitFor(() => {
				expect(imgs[1].hidden).toBe(true);
			});
			const fallback = host.querySelector('.ws-md-img-error');
			expect(fallback?.textContent).toContain('Missing Shot');
			expect(fallback?.textContent).toContain('Image unavailable');
		} finally {
			unsub();
			enhanced.destroy();
			host.remove();
		}
	});

	it('retries transient network errors in hydrateGuestImages without poisoning wsImgHydratedKey, while marking 404 permanent', async () => {
		vi.useFakeTimers();
		const fakeUrl = 'blob:http://localhost/recovered-img-1';
		const createSpy = vi.spyOn(URL, 'createObjectURL').mockReturnValue(fakeUrl);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		let flakyCalls = 0;
		let missingCalls = 0;
		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async (_machine, path) => {
			if (path.endsWith('missing-perm.png')) {
				missingCalls += 1;
				const err = new Error('Not found') as Error & { status: number };
				err.status = 404;
				throw err;
			}
			if (path.endsWith('flaky.png')) {
				flakyCalls += 1;
				if (flakyCalls === 1) {
					throw new TypeError('Failed to fetch');
				}
				return {
					blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
					contentType: 'image/png',
					etag: 'etag-recovered'
				};
			}
			throw new Error(`unexpected path: ${path}`);
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(
			['![Flaky](/home/dev/flaky.png)', '', '![Gone](/home/dev/missing-perm.png)'].join('\n'),
			{ baseDir: '/home/dev' }
		);
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-retry',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			// Initial pass fires both fetches; 404 marks broken & stamps wsImgHydratedKey permanently,
			// while transient network error leaves wsImgHydratedKey unset and schedules retry.
			await vi.advanceTimersByTimeAsync(0);
			const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
			expect(flakyCalls).toBe(1);
			expect(missingCalls).toBe(1);
			expect(imgs[1].hidden).toBe(true);
			expect(imgs[1].dataset.wsImgHydratedKey).toBeTruthy();
			expect(imgs[0].dataset.wsImgHydratedKey).toBeUndefined();
			expect(imgs[0].hidden).toBe(false);

			// Advance past first retry backoff (1500ms) -> flaky image recovers without re-fetching 404.
			await vi.advanceTimersByTimeAsync(1600);
			expect(flakyCalls).toBe(2);
			expect(missingCalls).toBe(1);
			expect(imgs[0].src).toBe(fakeUrl);
			expect(imgs[0].dataset.wsImgHydratedKey).toBeTruthy();
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
			vi.useRealTimers();
		}
	});

	it('does not loop on unchanged update() after transient exhaustion, and retries on online or retryNonce', async () => {
		vi.useFakeTimers();
		const fakeUrl = 'blob:http://localhost/after-reconnect-1';
		const createSpy = vi.spyOn(URL, 'createObjectURL').mockReturnValue(fakeUrl);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		let calls = 0;
		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async () => {
			calls += 1;
			if (calls <= 3) {
				const err = new Error('Bad Gateway') as Error & { status: number };
				err.status = 502;
				throw err;
			}
			return {
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: 'etag-after-reconnect'
			};
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown('![Offline Shot](/home/dev/offline.png)', {
			baseDir: '/home/dev'
		});
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-exhausted',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			// Initial attempt + 2 automatic retries (1.5s, 4s) all fail with 502.
			await vi.advanceTimersByTimeAsync(0);
			expect(calls).toBe(1);
			await vi.advanceTimersByTimeAsync(1600);
			expect(calls).toBe(2);
			await vi.advanceTimersByTimeAsync(4100);
			expect(calls).toBe(3);

			const img = host.querySelector<HTMLImageElement>('img.ws-md-img')!;
			expect(img.hidden).toBe(true);
			expect(img.dataset.wsImgHydratedKey).toBeUndefined();
			expect(host.querySelector('.ws-md-img-error')).not.toBeNull();

			// Streaming re-renders calling update() with unchanged options must NOT retry-storm.
			for (let i = 0; i < 5; i += 1) {
				enhanced.update({
					machine: 'demo-exhausted',
					worktree: '/home/dev',
					fetchBlob: fetchSpy
				});
			}
			await vi.advanceTimersByTimeAsync(0);
			expect(calls).toBe(3);

			// Window online event retries cleanly and removes broken fallback.
			window.dispatchEvent(new Event('online'));
			await vi.advanceTimersByTimeAsync(0);

			expect(calls).toBe(4);
			expect(img.src).toBe(fakeUrl);
			expect(img.hidden).toBe(false);
			expect(img.dataset.wsImgHydratedKey).toBeTruthy();
			expect(host.querySelector('.ws-md-img-error')).toBeNull();
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
			vi.useRealTimers();
		}
	});

	it('retries transiently exhausted guest image when retryNonce increments and marks 413 permanent', async () => {
		vi.useFakeTimers();
		const fakeUrl = 'blob:http://localhost/after-nonce-1';
		const createSpy = vi.spyOn(URL, 'createObjectURL').mockReturnValue(fakeUrl);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		let transientCalls = 0;
		let oversizedCalls = 0;
		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async (_machine, path) => {
			if (path.endsWith('huge.png')) {
				oversizedCalls += 1;
				const err = new Error('Payload Too Large') as Error & { status: number };
				err.status = 413;
				throw err;
			}
			transientCalls += 1;
			if (transientCalls <= 3) {
				const err = new Error('Service Unavailable') as Error & { status: number };
				err.status = 503;
				throw err;
			}
			return {
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: 'etag-nonce'
			};
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(
			['![Retry Nonce](/home/dev/nonce.png)', '', '![Too Big](/home/dev/huge.png)'].join('\n'),
			{ baseDir: '/home/dev' }
		);
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-nonce',
			worktree: '/home/dev',
			fetchBlob: fetchSpy,
			retryNonce: 0
		});

		try {
			await vi.advanceTimersByTimeAsync(0);
			expect(oversizedCalls).toBe(1);
			await vi.advanceTimersByTimeAsync(1600);
			await vi.advanceTimersByTimeAsync(4100);
			expect(transientCalls).toBe(3);
			expect(oversizedCalls).toBe(1);

			enhanced.update({
				machine: 'demo-nonce',
				worktree: '/home/dev',
				fetchBlob: fetchSpy,
				retryNonce: 1
			});
			await vi.advanceTimersByTimeAsync(0);

			const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
			expect(transientCalls).toBe(4);
			expect(oversizedCalls).toBe(1);
			expect(imgs[0].src).toBe(fakeUrl);
			expect(imgs[0].hidden).toBe(false);
			expect(imgs[1].hidden).toBe(true);
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
			vi.useRealTimers();
		}
	});

	it('handles rapid worktree update() mid-fetch without leaving image stuck pending or clobbering second fetch', async () => {
		const fakeUrl2 = 'blob:http://localhost/wt2-img';
		const createSpy = vi.spyOn(URL, 'createObjectURL').mockReturnValue(fakeUrl2);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		let rejectFirst: ((err: unknown) => void) | undefined;
		let resolveSecond:
			| ((val: { blob: Blob; contentType: string; etag?: string }) => void)
			| undefined;
		const seenWorktrees: Array<string | undefined> = [];

		const fetchSpy = vi.fn<FetchFsRawBlobFn>((_machine, _path, opts) => {
			seenWorktrees.push(opts?.worktree);
			if (seenWorktrees.length === 1) {
				return new Promise((_resolve, reject) => {
					rejectFirst = reject;
				});
			}
			return new Promise((resolve) => {
				resolveSecond = resolve;
			});
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown('![Race Shot](assets/race.png)', { baseDir: '' });
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-race',
			worktree: '/home/dev/wt-1',
			fetchBlob: fetchSpy
		});

		try {
			await vi.waitFor(() => {
				expect(seenWorktrees).toEqual(['/home/dev/wt-1']);
			});

			// Switch worktree while fetch #1 is still in flight.
			enhanced.update({
				machine: 'demo-race',
				worktree: '/home/dev/wt-2',
				fetchBlob: fetchSpy
			});

			// Let fetch #2 start before fetch #1 rejects with AbortError.
			await vi.waitFor(() => {
				expect(seenWorktrees).toEqual(['/home/dev/wt-1', '/home/dev/wt-2']);
			});

			const abortErr = new Error('Aborted');
			abortErr.name = 'AbortError';
			rejectFirst?.(abortErr);
			await Promise.resolve();
			await Promise.resolve();

			// Trigger a DOM mutation while fetch #2 is still in flight; fetch #1's catch must NOT
			// have cleared fetch #2's hydrating guard and started a duplicate fetch #3.
			const marker = document.createElement('span');
			host.appendChild(marker);
			await Promise.resolve();
			await Promise.resolve();
			expect(seenWorktrees).toEqual(['/home/dev/wt-1', '/home/dev/wt-2']);

			// Resolve fetch #2 -> image finishes cleanly with pending class cleared.
			resolveSecond?.({
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: 'etag-wt2'
			});

			const img = host.querySelector<HTMLImageElement>('img.ws-md-img')!;
			await vi.waitFor(() => {
				expect(img.src).toBe(fakeUrl2);
			});
			expect(img.classList.contains('ws-md-img--pending')).toBe(false);
			expect(img.classList.contains('ws-md-img--broken')).toBe(false);
			expect(img.hidden).toBe(false);
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});

	it('revalidates overwritten guest images via If-None-Match on fsBlobCache.markStale (304 keeps URL, 200 swaps URL) and normalizes fs-/raw- ETags', async () => {
		expect(normalizeFsEtag('"fs-1a-200-999"')).toBe('1a-200-999');
		expect(normalizeFsEtag('"raw-1a-200-999"')).toBe('1a-200-999');
		expect(normalizeFsEtag('W/"raw-1a-200-999"')).toBe('1a-200-999');

		const urls = ['blob:http://localhost/shot-v1', 'blob:http://localhost/shot-v2'];
		let urlIdx = 0;
		const createSpy = vi.spyOn(URL, 'createObjectURL').mockImplementation(() => urls[urlIdx++] ?? 'blob:extra');
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		let phase: 'initial' | 'unchanged' | 'overwritten' = 'initial';
		const seenIfNoneMatch: Array<string | undefined> = [];
		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async (_machine, _path, opts) => {
			seenIfNoneMatch.push(opts?.ifNoneMatch);
			if (phase === 'initial') {
				return {
					blob: new Blob([new Uint8Array([137, 80, 78, 71, 1])], { type: 'image/png' }),
					contentType: 'image/png',
					etag: '"raw-10-5-100"'
				};
			}
			if (phase === 'unchanged') {
				return {
					blob: new Blob(),
					contentType: '',
					etag: '"raw-10-5-100"',
					notModified: true
				};
			}
			return {
				blob: new Blob([new Uint8Array([137, 80, 78, 71, 2, 3])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: '"raw-10-6-200"'
			};
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown('![Shot](/tmp/shot.png)', { baseDir: '/home/dev' });
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'kanali',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			const img = host.querySelector<HTMLImageElement>('img.ws-md-img')!;
			await vi.waitFor(() => {
				expect(img.src).toBe('blob:http://localhost/shot-v1');
			});
			expect(seenIfNoneMatch).toEqual([undefined]);

			// Mark stale with unchanged file -> sends If-None-Match, gets 304, keeps blob v1 with zero revoke.
			phase = 'unchanged';
			fsBlobCache.markStale('kanali:');
			await vi.waitFor(() => {
				expect(fetchSpy).toHaveBeenCalledTimes(2);
			});
			expect(seenIfNoneMatch[1]).toBe('"raw-10-5-100"');
			expect(img.src).toBe('blob:http://localhost/shot-v1');
			expect(revokeSpy).not.toHaveBeenCalled();

			// Overwrite file -> mark stale -> sends If-None-Match, gets 200 with new ETag -> swaps to blob v2!
			phase = 'overwritten';
			fsBlobCache.markStale('kanali:');
			await vi.waitFor(() => {
				expect(img.src).toBe('blob:http://localhost/shot-v2');
			});
			expect(seenIfNoneMatch[2]).toBe('"raw-10-5-100"');
			expect(revokeSpy).toHaveBeenCalledWith('blob:http://localhost/shot-v1');
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});

	it('caches downloaded blob when <img> disconnects mid-fetch, paints replacement in 0ms, and keeps worker alive for remaining images', async () => {
		let urlCounter = 0;
		const createSpy = vi
			.spyOn(URL, 'createObjectURL')
			.mockImplementation(() => `blob:http://localhost/keep-${++urlCounter}`);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		const resolvers = new Map<
			string,
			(val: { blob: Blob; contentType: string; etag?: string }) => void
		>();
		const fetchSpy = vi.fn<FetchFsRawBlobFn>((_machine, path) => {
			return new Promise((resolve) => {
				resolvers.set(path, resolve);
			});
		});

		// Queue 6 images (> 4 workers) so remaining items depend on workers staying alive.
		const paths = [
			'/home/dev/img-1.png',
			'/home/dev/img-2.png',
			'/home/dev/img-3.png',
			'/home/dev/img-4.png',
			'/home/dev/img-5.png',
			'/home/dev/img-6.png'
		];
		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(
			paths.map((p, i) => `![Img ${i + 1}](${p})`).join('\n\n'),
			{ baseDir: '/home/dev' }
		);
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-disconnect',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			// Initial 4 workers start on the newest 4 images (img-6, img-5, img-4, img-3).
			await vi.waitFor(() => {
				expect(resolvers.size).toBe(4);
			});

			// Disconnect all 4 active <img> elements mid-fetch (simulating streaming DOM replacement).
			const initialImgs = Array.from(host.querySelectorAll<HTMLImageElement>('img.ws-md-img'));
			for (const img of initialImgs.slice(2)) {
				img.remove();
			}

			// Mount a replacement <img> for /home/dev/img-6.png before its fetch resolves.
			const replacementWrap = document.createElement('div');
			replacementWrap.innerHTML = renderMarkdown('![Img 6 Replacement](/home/dev/img-6.png)', {
				baseDir: '/home/dev'
			});
			const replacementImg = replacementWrap.querySelector<HTMLImageElement>('img.ws-md-img')!;
			host.appendChild(replacementImg);

			// Resolve the 4 in-flight fetches for the disconnected images.
			for (const p of ['/home/dev/img-6.png', '/home/dev/img-5.png', '/home/dev/img-4.png', '/home/dev/img-3.png']) {
				resolvers.get(p)?.({
					blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
					contentType: 'image/png',
					etag: `etag-${p}`
				});
			}

			// Blob MUST have been cached despite disconnect, painting replacement <img> immediately.
			await vi.waitFor(() => {
				expect(fsBlobCache.peek('demo-disconnect:raw:/home/dev/img-6.png')).toBeDefined();
				expect(replacementImg.src).toBe(
					fsBlobCache.peek('demo-disconnect:raw:/home/dev/img-6.png')!.url
				);
			});

			// Workers MUST stay alive and pick up remaining connected images (img-2 and img-1)!
			await vi.waitFor(() => {
				expect(resolvers.has('/home/dev/img-2.png')).toBe(true);
				expect(resolvers.has('/home/dev/img-1.png')).toBe(true);
			});
			for (const p of ['/home/dev/img-2.png', '/home/dev/img-1.png']) {
				resolvers.get(p)?.({
					blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
					contentType: 'image/png',
					etag: `etag-${p}`
				});
			}
			await vi.waitFor(() => {
				expect(initialImgs[0].src).toMatch(/^blob:/);
				expect(initialImgs[1].src).toMatch(/^blob:/);
			});
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});

	it('deduplicates concurrent fetches for the same image path into a single network call and preserves absolute fetches across worktree changes', async () => {
		const fakeUrl = 'blob:http://localhost/dedup-1';
		const createSpy = vi.spyOn(URL, 'createObjectURL').mockReturnValue(fakeUrl);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		let resolveFetch:
			| ((val: { blob: Blob; contentType: string; etag?: string }) => void)
			| undefined;
		let aborted = false;
		const fetchSpy = vi.fn<FetchFsRawBlobFn>((_machine, _path, opts) => {
			opts?.signal?.addEventListener('abort', () => {
				aborted = true;
			});
			return new Promise((resolve) => {
				resolveFetch = resolve;
			});
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(
			['![Copy A](/home/dev/shared.png)', '', '![Copy B](/home/dev/shared.png)'].join('\n'),
			{ baseDir: '/home/dev' }
		);
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-dedup',
			worktree: '/home/dev/wt-1',
			fetchBlob: fetchSpy
		});

		try {
			await vi.waitFor(() => {
				expect(resolveFetch).toBeDefined();
			});
			// Two <img> tags pointing to the same path must collapse into exactly 1 network call.
			expect(fetchSpy).toHaveBeenCalledTimes(1);

			// Switching worktree must NOT abort an in-flight absolute guest path download.
			enhanced.update({
				machine: 'demo-dedup',
				worktree: '/home/dev/wt-2',
				fetchBlob: fetchSpy
			});
			await Promise.resolve();
			await Promise.resolve();
			expect(aborted).toBe(false);
			expect(fetchSpy).toHaveBeenCalledTimes(1);

			resolveFetch?.({
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: 'etag-shared'
			});

			const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
			await vi.waitFor(() => {
				expect(imgs[0].src).toBe(fakeUrl);
				expect(imgs[1].src).toBe(fakeUrl);
			});
			expect(fetchSpy).toHaveBeenCalledTimes(1);
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});

	it('hydrates only the active carousel slide eagerly and hydrates target + prefetches next slide on slide switch', async () => {
		let urlCounter = 0;
		const createSpy = vi
			.spyOn(URL, 'createObjectURL')
			.mockImplementation(() => `blob:http://localhost/slide-${++urlCounter}`);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		const fetchOrder: string[] = [];
		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async (_machine, path) => {
			fetchOrder.push(path);
			return {
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: `etag-${path}`
			};
		});

		const md = [
			'````carousel',
			'![Slide 1](/home/dev/slides/s1.png)',
			'<!-- slide -->',
			'![Slide 2](/home/dev/slides/s2.png)',
			'<!-- slide -->',
			'![Slide 3](/home/dev/slides/s3.png)',
			'````'
		].join('\n');

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(md, { baseDir: '/home/dev' });
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-carousel',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			// Only active slide 0 hydrates initially; hidden slides s2 and s3 are skipped!
			const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
			await vi.waitFor(() => {
				expect(imgs[0].src).toMatch(/^blob:/);
			});
			await Promise.resolve();
			await Promise.resolve();
			expect(fetchOrder).toEqual(['/home/dev/slides/s1.png']);
			expect(imgs[1].getAttribute('src')).toBeNull();
			expect(imgs[2].getAttribute('src')).toBeNull();

			// Switching to slide 1 hydrates s2 first, then prefetches s3 strictly after s2!
			const carousel = host.querySelector<HTMLElement>('[data-ws-carousel]')!;
			activateCarouselSlide(carousel, 1);

			await vi.waitFor(() => {
				expect(imgs[1].src).toMatch(/^blob:/);
				expect(imgs[2].src).toMatch(/^blob:/);
			});
			expect(fetchOrder).toEqual([
				'/home/dev/slides/s1.png',
				'/home/dev/slides/s2.png',
				'/home/dev/slides/s3.png'
			]);
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});

	it('keeps stale revalidations strictly below fresh unhydrated images and ignores scrolled-off stale images', async () => {
		let urlCounter = 0;
		const createSpy = vi
			.spyOn(URL, 'createObjectURL')
			.mockImplementation(() => `blob:http://localhost/prio-${++urlCounter}`);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		// Pre-populate cache with two stale entries: one visible, one far off-screen.
		fsBlobCache.set(
			'demo-prio:raw:/home/dev/stale-visible.png',
			new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
			'"raw-vis-1"'
		);
		fsBlobCache.set(
			'demo-prio:raw:/home/dev/stale-offscreen.png',
			new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
			'"raw-off-1"'
		);
		fsBlobCache.markStale('demo-prio:');

		const fetchOrder: Array<{ path: string; ifNoneMatch?: string }> = [];
		const fetchSpy = vi.fn<FetchFsRawBlobFn>(async (_machine, path, opts) => {
			fetchOrder.push({ path, ifNoneMatch: opts?.ifNoneMatch });
			if (opts?.ifNoneMatch) {
				return {
					blob: new Blob(),
					contentType: '',
					etag: opts.ifNoneMatch,
					notModified: true
				};
			}
			return {
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: '"raw-fresh-1"'
			};
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown(
			[
				'![Offscreen Stale](/home/dev/stale-offscreen.png)',
				'',
				'![Visible Stale](/home/dev/stale-visible.png)',
				'',
				'![Fresh Visible](/home/dev/fresh-visible.png)'
			].join('\n'),
			{ baseDir: '/home/dev' }
		);
		document.body.appendChild(host);

		const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
		// Place img[0] far above viewport (-2500px), img[1] and img[2] inside viewport (100..500px).
		vi.spyOn(imgs[0], 'getBoundingClientRect').mockReturnValue({
			top: -2500,
			bottom: -2300,
			left: 0,
			right: 400,
			width: 400,
			height: 200,
			x: 0,
			y: -2500,
			toJSON: () => ({})
		});
		vi.spyOn(imgs[1], 'getBoundingClientRect').mockReturnValue({
			top: 100,
			bottom: 300,
			left: 0,
			right: 400,
			width: 400,
			height: 200,
			x: 0,
			y: 100,
			toJSON: () => ({})
		});
		vi.spyOn(imgs[2], 'getBoundingClientRect').mockReturnValue({
			top: 320,
			bottom: 520,
			left: 0,
			right: 400,
			width: 400,
			height: 200,
			x: 0,
			y: 320,
			toJSON: () => ({})
		});

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-prio',
			worktree: '/home/dev',
			fetchBlob: fetchSpy
		});

		try {
			await vi.waitFor(() => {
				expect(fetchOrder).toHaveLength(2);
			});
			// Fresh unhydrated image MUST run strictly before visible stale revalidation,
			// and off-screen stale image MUST NOT be revalidated!
			expect(fetchOrder[0]).toEqual({
				path: '/home/dev/fresh-visible.png',
				ifNoneMatch: undefined
			});
			expect(fetchOrder[1]).toEqual({
				path: '/home/dev/stale-visible.png',
				ifNoneMatch: '"raw-vis-1"'
			});
			// Subsequent markStale must NOT strip wsImgHydratedKey on scrolled-off images.
			imgs[0].dataset.wsImgHydratedKey = 'demo-prio\0\0/home/dev/stale-offscreen.png';
			fsBlobCache.markStale('demo-prio:');
			await Promise.resolve();
			await Promise.resolve();
			expect(imgs[0].dataset.wsImgHydratedKey).toBe('demo-prio\0\0/home/dev/stale-offscreen.png');
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});

	it('does not write an aborted relative-path fetch into fsBlobCache after a worktree switch', async () => {
		let urlCounter = 0;
		const createSpy = vi
			.spyOn(URL, 'createObjectURL')
			.mockImplementation(() => `blob:http://localhost/wt-abort-${++urlCounter}`);
		const revokeSpy = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});

		const resolvers: Array<{
			worktree: string | undefined;
			resolve: (val: { blob: Blob; contentType: string; etag?: string }) => void;
		}> = [];
		const fetchSpy = vi.fn<FetchFsRawBlobFn>((_machine, _path, opts) => {
			// Deliberately ignore opts.signal abort and hold the promise so we can resolve the
			// old worktree's fetch AFTER the worktree switch aborted relImgAbort.
			return new Promise((resolve) => {
				resolvers.push({ worktree: opts?.worktree, resolve });
			});
		});

		const host = document.createElement('div');
		host.className = 'ws-md';
		host.innerHTML = renderMarkdown('![Relative shot](docs/shot.png)');
		document.body.appendChild(host);

		const enhanced = enhanceMarkdown(host, {
			machine: 'demo-wt-abort',
			worktree: '/home/dev/wt-old',
			fetchBlob: fetchSpy
		});

		try {
			await vi.waitFor(() => {
				expect(resolvers).toHaveLength(1);
			});
			expect(resolvers[0].worktree).toBe('/home/dev/wt-old');

			// Switch worktree -> aborts relImgAbort for the old fetch and starts a new fetch for wt-new.
			enhanced.update({
				machine: 'demo-wt-abort',
				worktree: '/home/dev/wt-new',
				fetchBlob: fetchSpy
			});
			await vi.waitFor(() => {
				expect(resolvers).toHaveLength(2);
			});
			expect(resolvers[1].worktree).toBe('/home/dev/wt-new');

			// Now resolve the OLD aborted fetch first — it MUST NOT populate fsBlobCache!
			resolvers[0].resolve({
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: '"etag-old-wt"'
			});
			await Promise.resolve();
			await Promise.resolve();
			await Promise.resolve();

			expect(fsBlobCache.peek('demo-wt-abort:raw:docs/shot.png')).toBeUndefined();

			// Resolving the NEW worktree's fetch DOES populate fsBlobCache with the new ETag.
			resolvers[1].resolve({
				blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
				contentType: 'image/png',
				etag: '"etag-new-wt"'
			});
			await vi.waitFor(() => {
				expect(fsBlobCache.peek('demo-wt-abort:raw:docs/shot.png')?.etag).toBe('"etag-new-wt"');
			});
		} finally {
			enhanced.destroy();
			host.remove();
			createSpy.mockRestore();
			revokeSpy.mockRestore();
		}
	});
});
