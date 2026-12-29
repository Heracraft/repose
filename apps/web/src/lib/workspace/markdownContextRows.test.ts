import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	contextMenuTarget,
	resolveContextMenuTarget,
	type ContextMenuEntry,
	type ContextMenuInput,
	type ContextMenuItem
} from './contextMenu.svelte';

const { store, host, lightbox, toast } = vi.hoisted(() => ({
	store: {
		drafts: {} as Record<string, string>,
		openFile: vi.fn(),
		getComposerDraft: vi.fn(),
		setComposerDraft: vi.fn(),
		focusComposer: vi.fn()
	},
	host: { openExternal: vi.fn(), openPortPreview: vi.fn() },
	lightbox: { openDiagramLightbox: vi.fn(), openLightboxForMarkdownImage: vi.fn() },
	toast: Object.assign(vi.fn(), { error: vi.fn(), success: vi.fn() })
}));

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => path }));
vi.mock('svelte-sonner', () => ({ toast }));
vi.mock('./store.svelte', () => ({ workspaceStore: store }));
vi.mock('./host', async (original) => {
	const actual = await original<typeof import('./host')>();
	return {
		...actual,
		workspaceHost: { ...actual.webHost, openExternal: host.openExternal },
		getWorkspacePortPreviewOpener: () => host.openPortPreview
	};
});
vi.mock('./diagrams', async (original) => ({
	...(await original<typeof import('./diagrams')>()),
	openDiagramLightbox: lightbox.openDiagramLightbox,
	openLightboxForMarkdownImage: lightbox.openLightboxForMarkdownImage
}));

import { renderMarkdown } from './markdown';
import { formatMessageQuote, markdownContextRows, quoteInMessage } from './markdownContextRows';

const SOURCE = [
	'Read [main](file:///home/dev/repo/src/main.ts#L10-L25), the [docs](https://example.com/guide)',
	'and the [app](http://localhost:5173/admin?tab=1). Then run `pnpm test`.',
	'',
	'```ts',
	'const answer = 42;',
	'```',
	'',
	'![shot](/home/dev/shots/a.png)'
].join('\n');

let root: HTMLElement;
const writeText = vi.fn<(text: string) => Promise<void>>(async () => {});

function eventOn(target: Element): MouseEvent {
	const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 });
	Object.defineProperty(event, 'target', { value: target });
	return event;
}

function rowsOn(selector: string, opts: Parameters<typeof markdownContextRows>[1] = {}) {
	const target = root.querySelector(selector);
	if (!target) throw new Error(`the renderer made no ${selector}`);
	return markdownContextRows(eventOn(target), { root, ...opts });
}

const ids = (rows: readonly ContextMenuInput[]) =>
	rows.flatMap((row) => (row && row.type === 'item' ? [row.id] : []));

function pick(rows: readonly (ContextMenuInput | ContextMenuEntry)[], id: string): ContextMenuItem {
	const found = rows.find((row) => row && row.type === 'item' && row.id === id);
	if (!found || found.type !== 'item') throw new Error(`no row ${id}`);
	return found;
}

function select(node: Node): void {
	const range = document.createRange();
	range.selectNodeContents(node);
	const selection = window.getSelection()!;
	selection.removeAllRanges();
	selection.addRange(range);
}

beforeEach(() => {
	vi.clearAllMocks();
	store.drafts = {};
	store.getComposerDraft.mockImplementation(
		(target?: { threadId: string }) => store.drafts[target?.threadId ?? 'centre'] ?? ''
	);
	store.setComposerDraft.mockImplementation((value: string, target?: { threadId: string }) => {
		store.drafts[target?.threadId ?? 'centre'] = value;
	});
	vi.stubGlobal('navigator', { clipboard: { writeText } });
	root = document.createElement('div');
	root.className = 'ws-md';
	root.innerHTML = renderMarkdown(SOURCE, { baseDir: '/home/dev/repo' });
	document.body.appendChild(root);
});

afterEach(() => {
	window.getSelection()?.removeAllRanges();
	root.remove();
	vi.unstubAllGlobals();
});

describe('markdownContextRows', () => {
	it('has nothing to say on plain text with no selection', () => {
		expect(rowsOn('p')).toEqual([]);
	});

	it('opens a file link at its lines and copies its anchor, under the file name', () => {
		const rows = rowsOn('[data-ws-file-path]');
		expect(rows[0]).toEqual({ type: 'header', label: 'main.ts' });
		expect(ids(rows)).toEqual(['open-file', 'copy-path']);

		void pick(rows, 'open-file').run();
		expect(store.openFile).toHaveBeenCalledWith('/home/dev/repo/src/main.ts', {
			startLine: 10,
			endLine: 25
		});
		void pick(rows, 'copy-path').run();
		expect(writeText).toHaveBeenCalledWith('/home/dev/repo/src/main.ts#L10-L25');
	});

	it('hands a file link to the surface that owns the viewer', () => {
		const onOpenPath = vi.fn();
		void pick(rowsOn('[data-ws-file-path]', { onOpenPath }), 'open-file').run();
		expect(onOpenPath).toHaveBeenCalledWith('/home/dev/repo/src/main.ts', {
			startLine: 10,
			endLine: 25
		});
		expect(store.openFile).not.toHaveBeenCalled();
	});

	it('opens and copies a link, with no preview row for an address off the machine', () => {
		const rows = rowsOn('a.ws-md-link[href^="https://example.com"]');
		expect(ids(rows)).toEqual(['open-link', 'copy-link']);
		void pick(rows, 'open-link').run();
		expect(host.openExternal).toHaveBeenCalledWith('https://example.com/guide');
		void pick(rows, 'copy-link').run();
		expect(writeText).toHaveBeenCalledWith('https://example.com/guide');
	});

	it('puts the preview first for a localhost link and keeps its path', () => {
		const rows = rowsOn('a.ws-md-link[href^="http://localhost"]');
		expect(ids(rows)).toEqual(['open-preview', 'open-link', 'copy-link']);
		void pick(rows, 'open-preview').run();
		expect(host.openPortPreview).toHaveBeenCalledWith(5173, {
			path: '/admin?tab=1',
			userPicked: true
		});
	});

	it('copies a code block and inline code', () => {
		void pick(rowsOn('.ws-code-block pre code'), 'copy-code').run();
		expect(writeText.mock.lastCall?.[0]).toContain('const answer = 42;');
		void pick(rowsOn('code.ws-inline-code'), 'copy-inline-code').run();
		expect(writeText).toHaveBeenLastCalledWith('pnpm test');
	});

	it('views an image once it has loaded, and finds it again by its path', () => {
		expect(ids(rowsOn('img.ws-md-img'))).toEqual(['copy-image-path']);

		const first = root.querySelector<HTMLImageElement>('img.ws-md-img')!;
		first.dataset.wsImgReady = '1';
		const rows = rowsOn('img.ws-md-img');
		expect(ids(rows)).toEqual(['view-image', 'copy-image-path']);

		// A streaming reply draws its nodes again while the menu is open.
		const html = root.innerHTML;
		root.innerHTML = html;
		const redrawn = root.querySelector<HTMLImageElement>('img.ws-md-img')!;
		expect(redrawn).not.toBe(first);
		void pick(rows, 'view-image').run();
		expect(lightbox.openLightboxForMarkdownImage).toHaveBeenCalledWith(redrawn);

		void pick(rows, 'copy-image-path').run();
		expect(writeText).toHaveBeenLastCalledWith('/home/dev/shots/a.png');
	});

	it('expands a diagram and copies its source', () => {
		root.innerHTML =
			'<div class="ws-diagram-block" data-ws-diagram-label="mermaid">' +
			'<div class="ws-diagram-stage"><svg></svg></div>' +
			'<div class="ws-diagram-code"><pre><code>graph TD; A--&gt;B;</code></pre></div></div>';
		const rows = rowsOn('.ws-diagram-stage');
		expect(ids(rows)).toEqual(['expand-diagram', 'copy-diagram']);
		void pick(rows, 'expand-diagram').run();
		expect(lightbox.openDiagramLightbox).toHaveBeenCalledWith('graph TD; A-->B;', 'mermaid');
		void pick(rows, 'copy-diagram').run();
		expect(writeText).toHaveBeenLastCalledWith('graph TD; A-->B;');
	});

	it('puts a selection before what is under it, with an icon on each row', () => {
		select(root.querySelector('code.ws-inline-code')!);
		const rows = rowsOn('[data-ws-file-path]', { threadTarget: { machine: 'm1', threadId: 'side' } });
		expect(ids(rows)).toEqual(['copy', 'quote']);
		// The rows a surface adds after these have icons: a row without one leaves a gap in the column.
		expect(rows.every((row) => row && row.type === 'item' && Boolean(row.icon))).toBe(true);

		void pick(rows, 'copy').run();
		expect(writeText).toHaveBeenLastCalledWith('pnpm test');
		void pick(rows, 'quote').run();
		expect(store.drafts.side).toBe('> pnpm test\n\n');
		expect(store.drafts.centre).toBeUndefined();
		expect(store.focusComposer).toHaveBeenCalledTimes(1);
	});

	it('ignores a selection that is outside the surface', () => {
		const elsewhere = document.createElement('p');
		elsewhere.textContent = 'other text';
		document.body.appendChild(elsewhere);
		select(elsewhere);
		expect(ids(rowsOn('code.ws-inline-code'))).toEqual(['copy-inline-code']);
		elsewhere.remove();
	});

	it('answers through one target on the container, the way a surface registers it', () => {
		const action = contextMenuTarget(root, (event, element) =>
			markdownContextRows(event, { root: element })
		);
		const hit = resolveContextMenuTarget(eventOn(root.querySelector('a.ws-md-link[href^="https"]')!));
		expect(hit?.element).toBe(root);
		expect(ids(hit?.entries ?? [])).toEqual(['open-link', 'copy-link']);
		// Plain text has no rows: the surface around it, or the browser, answers.
		expect(resolveContextMenuTarget(eventOn(root.querySelector('p')!))).toBeNull();
		action.destroy();
	});
});

describe('Quote in message', () => {
	it('quotes each line and keeps blank lines inside the quote', () => {
		expect(formatMessageQuote('one\r\n\r\ntwo\n')).toBe('> one\n>\n> two');
	});

	it('adds the quote after what the composer already holds', () => {
		store.drafts.centre = 'Earlier words  ';
		quoteInMessage('a line');
		expect(store.drafts.centre).toBe('Earlier words\n\n> a line\n\n');
	});
});
