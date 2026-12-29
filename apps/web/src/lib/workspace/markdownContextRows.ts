// The menu rows for what is under the pointer in rendered markdown (`{@html}`
// content has no Svelte listeners, so one target on its container answers).
// The chat canvas and the file viewer's markdown preview both call this and
// add their own rows after it.
//
// First match wins: selected text, a file link, a link, a code block, inline
// code, an image, a diagram. The selectors are the ones the click handler
// reads (`handleMarkdownClick`, markdown.ts).
//
// A streaming reply replaces its nodes while the menu is open, so the rows
// keep text, paths and URLs, never an element.
import { selectedText, type ContextMenuInput } from './contextMenu.svelte';
import { copyToClipboard } from './contextMenuRows';
import { openDiagramLightbox, openLightboxForMarkdownImage } from './diagrams';
import { fileBaseName, formatFileAnchor } from './fs';
import {
	getWorkspacePortPreviewOpener,
	parseLocalhostPreviewUrl,
	workspaceHost,
	type PortPreviewOpener
} from './host';
import { workspaceStore, type ThreadTarget } from './store.svelte';

export interface MarkdownContextOptions {
	/** The container the target is on. An image is found again inside it when its row runs. */
	root?: Element | null;
	/** Where a selection must touch to count: the turn, the article. Default: `root`. */
	within?: Element | null;
	/** Opens a file link. Default: the file viewer. */
	onOpenPath?: (path: string, opts: { startLine?: number; endLine?: number }) => void;
	/** The thread whose composer takes "Quote in message". Default: the centre's. */
	threadTarget?: ThreadTarget;
	/** Opens a localhost link in the preview pane. Default: the store's opener. */
	openPortPreview?: PortPreviewOpener;
}

/** `text` as a markdown quote, one `>` per line. */
export function formatMessageQuote(text: string): string {
	return text
		.replace(/\r\n?/g, '\n')
		.trim()
		.split('\n')
		.map((line) => (line.trim() ? `> ${line}` : '>'))
		.join('\n');
}

/** Appends the text to the composer's draft as a quote and puts the caret there. */
export function quoteInMessage(text: string, target?: ThreadTarget): void {
	const quote = formatMessageQuote(text);
	if (!quote) return;
	const current = workspaceStore.getComposerDraft(target).trimEnd();
	workspaceStore.setComposerDraft(current ? `${current}\n\n${quote}\n\n` : `${quote}\n\n`, target);
	workspaceStore.focusComposer();
}

function positiveInt(raw: string | undefined): number | undefined {
	if (!raw) return undefined;
	const n = Number(raw);
	return Number.isInteger(n) && n > 0 ? n : undefined;
}

function elementOf(target: EventTarget | null): Element | null {
	if (target instanceof Element) return target;
	if (target instanceof Node) return target.parentElement;
	return null;
}

function imageSource(img: HTMLImageElement): string {
	return img.currentSrc || img.src || '';
}

/** The image the menu opened on, looked up again: the node may have been replaced. */
function findImage(
	root: Element | Document,
	relPath: string,
	src: string
): HTMLImageElement | null {
	for (const img of root.querySelectorAll<HTMLImageElement>('img.ws-md-img')) {
		if (relPath ? img.dataset.wsRelImg === relPath : imageSource(img) === src) return img;
	}
	return null;
}

/**
 * The rows for the markdown element under the pointer, or an empty list when
 * the pointer is on plain text with nothing selected.
 */
export function markdownContextRows(
	event: MouseEvent,
	opts: MarkdownContextOptions = {}
): ContextMenuInput[] {
	const target = elementOf(event.target);
	if (!target) return [];
	const root = opts.root ?? null;

	// The rows after these (the reply's, the file's) have icons, so these do too: one column, no gaps.
	const selection = selectedText(opts.within ?? root ?? undefined);
	if (selection) {
		return [
			{
				type: 'item',
				id: 'copy',
				label: 'Copy',
				icon: 'copy',
				shortcut: '⌘C',
				run: () => copyToClipboard(selection)
			},
			{
				type: 'item',
				id: 'quote',
				label: 'Quote in message',
				icon: 'quote',
				run: () => quoteInMessage(selection, opts.threadTarget)
			}
		];
	}

	const fileLink = target.closest<HTMLElement>('[data-ws-file-path]');
	const path = fileLink?.dataset.wsFilePath ?? '';
	if (fileLink && path) {
		const startLine = positiveInt(fileLink.dataset.wsFileStart);
		const endLine = positiveInt(fileLink.dataset.wsFileEnd);
		const anchor = formatFileAnchor(path, startLine, endLine);
		const openPath = opts.onOpenPath;
		return [
			{ type: 'header', label: fileBaseName(path) },
			{
				type: 'item',
				id: 'open-file',
				label: 'Open',
				icon: 'file',
				run: () =>
					openPath
						? openPath(path, { startLine, endLine })
						: workspaceStore.openFile(path, { startLine, endLine })
			},
			{
				type: 'item',
				id: 'copy-path',
				label: 'Copy path',
				icon: 'copy',
				run: () => copyToClipboard(anchor, `Copied ${anchor}`)
			}
		];
	}

	const link = target.closest<HTMLAnchorElement>('a.ws-md-link[href]:not([data-ws-anchor-slug])');
	const href = link?.getAttribute('href')?.trim() ?? '';
	if (link && /^https?:\/\//i.test(href)) {
		const local = parseLocalhostPreviewUrl(href);
		const openPreview = opts.openPortPreview ?? getWorkspacePortPreviewOpener();
		return [
			local &&
				openPreview && {
					type: 'item',
					id: 'open-preview',
					label: 'Open in preview',
					icon: 'globe',
					run: () => openPreview(local.port, { path: local.path || undefined, userPicked: true })
				},
			{
				type: 'item',
				id: 'open-link',
				label: 'Open link',
				icon: 'external',
				run: () => workspaceHost.openExternal(href)
			},
			{
				type: 'item',
				id: 'copy-link',
				label: 'Copy link',
				icon: 'link',
				run: () => copyToClipboard(href, 'Link copied')
			}
		];
	}

	const codeBlock = target.closest('.ws-code-block');
	if (codeBlock) {
		const code = codeBlock.querySelector('pre code')?.textContent ?? '';
		if (!code) return [];
		return [
			{
				type: 'item',
				id: 'copy-code',
				label: 'Copy code',
				icon: 'copy',
				run: () => copyToClipboard(code, 'Code copied')
			}
		];
	}

	const inlineCode = target.closest('code.ws-inline-code');
	if (inlineCode) {
		const code = inlineCode.textContent ?? '';
		if (!code) return [];
		return [
			{
				type: 'item',
				id: 'copy-inline-code',
				label: 'Copy',
				icon: 'copy',
				run: () => copyToClipboard(code, 'Copied')
			}
		];
	}

	const img = target.closest<HTMLImageElement>('img.ws-md-img');
	if (img) {
		const relPath = img.dataset.wsRelImg ?? '';
		const src = imageSource(img);
		const ready = img.dataset.wsImgReady === '1';
		return [
			ready && {
				type: 'item',
				id: 'view-image',
				label: 'View',
				icon: 'maximize',
				run: () => {
					const again = findImage(root?.isConnected ? root : document, relPath, src);
					if (again) openLightboxForMarkdownImage(again);
				}
			},
			relPath && {
				type: 'item',
				id: 'copy-image-path',
				label: 'Copy path',
				icon: 'copy',
				run: () => copyToClipboard(relPath, 'Path copied')
			}
		];
	}

	const diagram = target.closest<HTMLElement>('.ws-diagram-block');
	if (diagram) {
		const source = diagram.querySelector('.ws-diagram-code code')?.textContent ?? '';
		if (!source.trim()) return [];
		const label = diagram.dataset.wsDiagramLabel || 'mermaid';
		return [
			{
				type: 'item',
				id: 'expand-diagram',
				label: 'Expand',
				icon: 'maximize',
				run: () => openDiagramLightbox(source, label)
			},
			{
				type: 'item',
				id: 'copy-diagram',
				label: 'Copy source',
				icon: 'code',
				run: () => copyToClipboard(source, 'Source copied')
			}
		];
	}

	return [];
}
