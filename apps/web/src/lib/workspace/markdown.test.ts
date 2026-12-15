import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	closeMarkdownImageLightbox,
	enhanceMarkdown,
	subscribeMarkdownImageLightbox,
	type FetchFsRawBlobFn,
	type MarkdownImageLightboxPayload
} from './diagrams';
import { extractMarkdownHeadings, fsBlobCache } from './fs';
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
			await vi.waitFor(() => {
				expect(fetchSpy).toHaveBeenCalledTimes(2);
			});

			const imgs = host.querySelectorAll<HTMLImageElement>('img.ws-md-img');
			expect(imgs[0].src).toBe(fakeUrl);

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
});
