import { Marked, type Tokens } from 'marked';
import { escapeHtml, highlightCode, normalizeLanguage } from './highlight';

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

function createWorkspaceMarked(): Marked {
	const instance = new Marked({
		gfm: true,
		breaks: true
	});

	instance.use({
		renderer: {
			// Escape raw HTML blocks & inline HTML to eliminate XSS from agent output.
			html({ text }: Tokens.HTML | Tokens.Tag): string {
				return escapeHtml(text);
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
					let filePath = rawHref.replace(/^file:\/\//i, '');
					try {
						filePath = decodeURIComponent(filePath);
					} catch {
						// Keep raw decoded fallback.
					}
					const cleanPath = filePath.replace(/#.*$/, '');
					return `<button type="button" class="ws-md-file-link" data-ws-file-path="${escapeHtml(cleanPath)}" title="${escapeHtml(cleanPath)} · Click to copy path">${label}</button>`;
				}
				const safe = sanitizeHref(rawHref);
				if (!safe) return label;
				const external = /^https?:\/\//i.test(safe);
				const titleAttr = title ? ` title="${escapeHtml(title)}"` : '';
				const targetAttr = external ? ' target="_blank" rel="noopener noreferrer"' : '';
				return `<a href="${escapeHtml(safe)}" class="ws-md-link"${titleAttr}${targetAttr}>${label}</a>`;
			},

			image({ href, text, title }: Tokens.Image): string {
				const safe = sanitizeHref(href);
				const alt = escapeHtml(text || '');
				if (!safe) return alt;
				const titleAttr = title ? ` title="${escapeHtml(title)}"` : '';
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

				return `<div class="ws-md-table-wrap"><table><thead><tr>${headerCells}</tr></thead><tbody>${bodyRows}</tbody></table></div>`;
			}
		}
	});

	return instance;
}

const md = createWorkspaceMarked();

export function renderMarkdown(source: string): string {
	if (!source) return '';
	try {
		const out = md.parse(source);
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
 * Copy button works without per-block listeners or inline scripts.
 */
export function handleMarkdownClick(
	event: MouseEvent,
	onFilePathClick?: (filePath: string) => void
): void {
	const target = event.target as HTMLElement | null;
	const fileBtn = target?.closest<HTMLButtonElement>('[data-ws-file-path]');
	if (fileBtn) {
		const fp = fileBtn.dataset.wsFilePath ?? '';
		if (!fp) return;
		if (onFilePathClick) {
			onFilePathClick(fp);
		} else if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(fp);
		}
		fileBtn.dataset.copied = 'true';
		setTimeout(() => {
			delete fileBtn.dataset.copied;
		}, 1200);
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
