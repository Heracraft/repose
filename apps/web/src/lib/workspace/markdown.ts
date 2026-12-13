import { Marked, type Tokens } from 'marked';
import {
	formatFileAnchor,
	parseFileHref,
	resolveRelativeFsPath,
	slugifyHeading
} from './fs';
import { escapeHtml, highlightCode, normalizeLanguage } from './highlight';

export interface MarkdownFileClick {
	path: string;
	startLine?: number;
	endLine?: number;
	altKey: boolean;
}

export interface RenderMarkdownOptions {
	/** When rendering a file inside FileMarkdownView, resolves relative links & images. */
	basePath?: string;
	/** Adds deterministic `id="ws-md-h-<slug>"` attributes on headings for TOC jumps. */
	headingSlugs?: boolean;
}

function sanitizeHref(href: string | null | undefined): string | null {
	if (!href) return null;
	const trimmed = href.trim();
	if (!trimmed) return null;
	if (trimmed.startsWith('#') || trimmed.startsWith('/')) return trimmed;
	try {
		const parsed = new URL(trimmed, 'https://repose.local');
		if (
			parsed.protocol === 'http:' ||
			parsed.protocol === 'https:' ||
			parsed.protocol === 'mailto:'
		) {
			return trimmed;
		}
	} catch {
		return null;
	}
	return null;
}

function isRelativeDocumentHref(rawHref: string): boolean {
	if (!rawHref) return false;
	if (rawHref.startsWith('#')) return false;
	if (/^[a-z][a-z0-9+.-]*:/i.test(rawHref)) return false;
	if (rawHref.startsWith('//')) return false;
	return true;
}

function renderFileLinkButton(
	rawHref: string,
	labelHtml: string,
	basePath?: string
): string {
	const parsed = parseFileHref(rawHref);
	const resolvedPath =
		basePath && !/^file:\/\//i.test(rawHref) && !parsed.path.startsWith('/') && !parsed.path.startsWith('~')
			? resolveRelativeFsPath(basePath, parsed.path)
			: parsed.path;
	const displayTarget = formatFileAnchor(resolvedPath, parsed.startLine, parsed.endLine);
	const startAttr =
		parsed.startLine !== undefined ? ` data-ws-file-start="${parsed.startLine}"` : '';
	const endAttr =
		parsed.endLine !== undefined ? ` data-ws-file-end="${parsed.endLine}"` : '';
	return `<button type="button" class="ws-md-file-link" data-ws-file-path="${escapeHtml(resolvedPath)}"${startAttr}${endAttr} title="${escapeHtml(displayTarget)} · Open in viewer · Alt+click to copy path">${labelHtml}</button>`;
}

function createWorkspaceMarked(opts?: RenderMarkdownOptions): Marked {
	const instance = new Marked({
		gfm: true,
		breaks: true
	});

	const seenSlugs = new Map<string, number>();

	instance.use({
		renderer: {
			// Escape raw HTML blocks & inline HTML to eliminate XSS from agent output.
			html({ text }: Tokens.HTML | Tokens.Tag): string {
				return escapeHtml(text);
			},

			heading({ tokens, depth, text }: Tokens.Heading): string {
				const inner = this.parser.parseInline(tokens);
				if (opts?.headingSlugs && depth >= 1 && depth <= 4) {
					const plain = text
						.replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
						.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
						.replace(/[`*_~]/g, '')
						.trim();
					const base = slugifyHeading(plain);
					const prev = seenSlugs.get(base) ?? 0;
					seenSlugs.set(base, prev + 1);
					const slug = prev === 0 ? base : `${base}-${prev + 1}`;
					return `<h${depth} id="ws-md-h-${escapeHtml(slug)}">${inner}</h${depth}>\n`;
				}
				return `<h${depth}>${inner}</h${depth}>\n`;
			},

			code({ text, lang }: Tokens.Code): string {
				const rawLang = (lang ?? '').trim().split(/\s+/)[0] ?? '';
				const normalized = normalizeLanguage(rawLang);
				const displayLang = rawLang || normalized || 'text';
				const { html } = highlightCode(text, normalized ?? rawLang);
				const cls = normalized ? `hljs language-${escapeHtml(normalized)}` : 'hljs';
				const lineCount = text ? text.split('\n').length : 0;
				const footer =
					lineCount >= 18
						? [
								'<div class="ws-code-foot">',
								`<span class="ws-code-lines ws-tabular">${lineCount} lines</span>`,
								'<button type="button" class="ws-code-copy" data-ws-copy-code aria-label="Copy code">Copy</button>',
								'</div>'
							].join('')
						: '';
				return [
					'<div class="ws-code-block">',
					'<div class="ws-code-head">',
					`<span class="ws-code-lang">${escapeHtml(displayLang)}</span>`,
					'<button type="button" class="ws-code-copy" data-ws-copy-code aria-label="Copy code">Copy</button>',
					'</div>',
					`<pre class="ws-code-scroll"><code class="${cls}">${html}</code></pre>`,
					footer,
					'</div>'
				].join('');
			},

			codespan({ text }: Tokens.Codespan): string {
				return `<code class="ws-inline-code">${escapeHtml(text)}</code>`;
			},

			link({ href, title, tokens }: Tokens.Link): string {
				const rawHref = (href ?? '').trim();
				const label = this.parser.parseInline(tokens);
				if (/^file:\/\//i.test(rawHref)) {
					return renderFileLinkButton(rawHref, label, opts?.basePath);
				}
				if (opts?.basePath && isRelativeDocumentHref(rawHref)) {
					return renderFileLinkButton(rawHref, label, opts.basePath);
				}
				const safe = sanitizeHref(rawHref);
				if (!safe) return label;
				const external = /^https?:\/\//i.test(safe);
				const titleAttr = title ? ` title="${escapeHtml(title)}"` : '';
				const targetAttr = external ? ' target="_blank" rel="noopener noreferrer"' : '';
				return `<a href="${escapeHtml(safe)}" class="ws-md-link"${titleAttr}${targetAttr}>${label}</a>`;
			},

			image({ href, text, title }: Tokens.Image): string {
				const rawHref = (href ?? '').trim();
				const alt = escapeHtml(text || '');
				const titleAttr = title ? ` title="${escapeHtml(title)}"` : '';
				if (opts?.basePath && (isRelativeDocumentHref(rawHref) || /^file:\/\//i.test(rawHref))) {
					const resolvedPath = resolveRelativeFsPath(opts.basePath, rawHref);
					return `<img data-ws-rel-img="${escapeHtml(resolvedPath)}" alt="${alt}"${titleAttr} loading="lazy" class="ws-md-img ws-md-img--pending" />`;
				}
				const safe = sanitizeHref(rawHref);
				if (!safe) return alt;
				return `<img src="${escapeHtml(safe)}" alt="${alt}"${titleAttr} loading="lazy" class="ws-md-img" />`;
			},

			table(token: Tokens.Table): string {
				const headerCells = token.header
					.map((cell, i) => {
						const align = token.align[i];
						const alignAttr = align ? ` style="text-align:${align}"` : '';
						return `<th${alignAttr}>${this.parser.parseInline(cell.tokens)}</th>`;
					})
					.join('');

				const bodyRows = token.rows
					.map((row) => {
						const cells = row
							.map((cell, i) => {
								const align = token.align[i];
								const alignAttr = align ? ` style="text-align:${align}"` : '';
								return `<td${alignAttr}>${this.parser.parseInline(cell.tokens)}</td>`;
							})
							.join('');
						return `<tr>${cells}</tr>`;
					})
					.join('');

				return `<div class="ws-md-table-shell"><div class="ws-md-table-wrap"><table><thead><tr>${headerCells}</tr></thead><tbody>${bodyRows}</tbody></table></div></div>`;
			}
		}
	});

	return instance;
}

const defaultMd = createWorkspaceMarked();

export function renderMarkdown(source: string, opts?: RenderMarkdownOptions): string {
	if (!source) return '';
	try {
		const instance = opts?.basePath || opts?.headingSlugs ? createWorkspaceMarked(opts) : defaultMd;
		const out = instance.parse(source);
		return typeof out === 'string' ? out : '';
	} catch {
		return `<p>${escapeHtml(source)}</p>`;
	}
}

/**
 * Formats inline code (`` `code` ``) and bold (`**bold**`) inside a user prompt bubble.
 * Every user-supplied character is HTML-escaped before any markup tag is inserted.
 */
export function renderUserPromptHtml(text: string): string {
	if (!text) return '';
	const parts = text.split(/(`[^`\n]+`)/g);
	return parts
		.map((part) => {
			if (part.length >= 2 && part.startsWith('`') && part.endsWith('`')) {
				const inner = part.slice(1, -1);
				const cls =
					inner.length > 28 ? 'user-inline-code user-inline-code--wrap' : 'user-inline-code';
				return `<code class="${cls}">${escapeHtml(inner)}</code>`;
			}
			return escapeHtml(part).replace(/\*\*([^*\n]+?)\*\*/g, '<strong>$1</strong>');
		})
		.join('');
}

/**
 * Delegated click handler for markdown containers so every rendered code block's
 * Copy button and inline file:// link works without per-block listeners or inline scripts.
 */
export function handleMarkdownClick(
	event: MouseEvent,
	onFilePathClick?: (click: MarkdownFileClick) => void
): void {
	const target = event.target as HTMLElement | null;
	const fileBtn = target?.closest<HTMLButtonElement>('[data-ws-file-path]');
	if (fileBtn) {
		const fp = fileBtn.dataset.wsFilePath ?? '';
		if (!fp) return;
		const startRaw = fileBtn.dataset.wsFileStart ? Number(fileBtn.dataset.wsFileStart) : undefined;
		const endRaw = fileBtn.dataset.wsFileEnd ? Number(fileBtn.dataset.wsFileEnd) : undefined;
		const startLine = startRaw && Number.isInteger(startRaw) && startRaw > 0 ? startRaw : undefined;
		const endLine = endRaw && Number.isInteger(endRaw) && endRaw > 0 ? endRaw : undefined;
		if (onFilePathClick) {
			onFilePathClick({ path: fp, startLine, endLine, altKey: event.altKey });
		} else if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(formatFileAnchor(fp, startLine, endLine));
		}
		if (event.altKey || !onFilePathClick) {
			fileBtn.dataset.copied = 'true';
			setTimeout(() => {
				delete fileBtn.dataset.copied;
			}, 1200);
		}
		return;
	}
	const btn = target?.closest<HTMLButtonElement>('[data-ws-copy-code]');
	if (!btn) return;
	const block = btn.closest('.ws-code-block');
	const codeEl = block?.querySelector('pre code');
	const text = codeEl?.textContent ?? '';
	if (!text) return;

	if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
		void navigator.clipboard.writeText(text).then(() => {
			btn.textContent = 'Copied';
			btn.dataset.copied = 'true';
			setTimeout(() => {
				btn.textContent = 'Copy';
				delete btn.dataset.copied;
			}, 1600);
		});
	}
}
