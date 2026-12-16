import { Marked, type Token, type TokenizerAndRendererExtension, type Tokens } from 'marked';
import {
	activateCarouselSlide,
	isDiagramFenceLanguage,
	openDiagramLightbox,
	openLightboxForMarkdownImage,
	renderDiagramBlockHtml
} from './diagrams';
import {
	fileBaseName,
	formatFileAnchor,
	parseFileHref,
	resolveRelativeFsDirPath,
	resolveRelativeFsPath,
	slugifyHeading
} from './fs';
import { escapeHtml, highlightCode, normalizeLanguage } from './highlight';
import {
	getWorkspacePortPreviewOpener,
	workspaceHost,
	type PortPreviewOpener
} from './host';

export interface MarkdownFileClick {
	path: string;
	startLine?: number;
	endLine?: number;
	altKey: boolean;
}

export interface RenderMarkdownOptions {
	/** When rendering a file inside FileMarkdownView, resolves relative links & images against the file's directory. */
	basePath?: string;
	/** When rendering in chat or aside, resolves relative links & images against the active worktree directory. */
	baseDir?: string;
	/** Adds deterministic `id="ws-md-h-<slug>"` attributes on headings for TOC jumps and #anchor links. */
	headingSlugs?: boolean;
	/** Set true on the active live-streaming tail block so partial diagrams and carousels do not flash errors. */
	streaming?: boolean;
	/** Internal guard capping nested carousel depth. */
	carouselDepth?: number;
}

type AlertKind = 'note' | 'tip' | 'important' | 'warning' | 'caution';

const ALERT_META: Record<AlertKind, { label: string; icon: string }> = {
	note: {
		label: 'Note',
		icon: '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="8" cy="8" r="6"/><path d="M8 7.5v3.25"/><circle cx="8" cy="5.25" r="0.6" fill="currentColor" stroke="none"/></svg>'
	},
	tip: {
		label: 'Tip',
		icon: '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 12.25h4M6.5 14h3M8 2a4.25 4.25 0 0 0-2.5 7.68c.45.34.75.87.75 1.45v.12h3.5v-.12c0-.58.3-1.11.75-1.45A4.25 4.25 0 0 0 8 2z"/></svg>'
	},
	important: {
		label: 'Important',
		icon: '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.5 3.5A1.5 1.5 0 0 1 4 2h8a1.5 1.5 0 0 1 1.5 1.5v7A1.5 1.5 0 0 1 12 12H6.5L3.5 14.25V12H4a1.5 1.5 0 0 1-1.5-1.5v-7z"/><path d="M8 5v3"/><circle cx="8" cy="10" r="0.6" fill="currentColor" stroke="none"/></svg>'
	},
	warning: {
		label: 'Warning',
		icon: '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7.14 2.5a1 1 0 0 1 1.72 0l5.42 9.25A1 1 0 0 1 13.42 13.25H2.58a1 1 0 0 1-.86-1.5L7.14 2.5z"/><path d="M8 6v3.25"/><circle cx="8" cy="11.25" r="0.6" fill="currentColor" stroke="none"/></svg>'
	},
	caution: {
		label: 'Caution',
		icon: '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5.5 2h5L14 5.5v5L10.5 14h-5L2 10.5v-5L5.5 2z"/><path d="M8 5.25V8.5"/><circle cx="8" cy="10.75" r="0.6" fill="currentColor" stroke="none"/></svg>'
	}
};

const TASK_CHECK_SVG =
	'<svg width="10" height="10" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.5 6.25L5 8.75L9.5 3.5"/></svg>';

const CHEVRON_LEFT_SVG =
	'<svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 3.5L5.5 8 10 12.5"/></svg>';

const CHEVRON_RIGHT_SVG =
	'<svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 3.5L10.5 8 6 12.5"/></svg>';

const MAX_CAROUSEL_DEPTH = 2;
const MAX_CAROUSEL_DOTS = 12;

const GUEST_ABS_PREFIX_RE = /^\/(?:home|tmp|Users|opt|var|usr|workspace|repo|srv)\//;
const RELATIVE_FILE_HINT_RE = /^(?:\.\.?\/|[^/\s]+\/|[A-Za-z0-9_.-]+\.[A-Za-z0-9]{1,10}(?:[:#].*)?$)/;

function sanitizeHref(href: string | null | undefined, allowMailto = true): string | null {
	if (!href) return null;
	const trimmed = href.trim();
	if (!trimmed) return null;
	if (allowMailto && trimmed.startsWith('#')) return trimmed;
	try {
		const parsed = new URL(trimmed, 'https://repose.local');
		if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
			// Reject protocol-relative `//evil.com` or relative paths when caller only wants http(s).
			if (/^https?:\/\//i.test(trimmed)) return trimmed;
			if (allowMailto && trimmed.startsWith('/')) return trimmed;
			return null;
		}
		if (allowMailto && parsed.protocol === 'mailto:') {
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

function resolvePathWithOptions(rawHref: string, opts?: RenderMarkdownOptions): string {
	const parsed = parseFileHref(rawHref);
	const target = parsed.path;
	if (!target) return '';
	if (/^file:\/\//i.test(rawHref) || target.startsWith('/') || target === '~' || target.startsWith('~/')) {
		return resolveRelativeFsDirPath('', target);
	}
	if (opts?.basePath) {
		return resolveRelativeFsPath(opts.basePath, target);
	}
	if (opts?.baseDir) {
		return resolveRelativeFsDirPath(opts.baseDir, target);
	}
	return target;
}

function shouldRenderAsFileLink(rawHref: string, opts?: RenderMarkdownOptions): boolean {
	if (!rawHref || rawHref.startsWith('#') || rawHref.startsWith('//')) return false;
	if (/^file:\/\//i.test(rawHref)) return true;
	if (rawHref === '~' || rawHref.startsWith('~/')) return true;
	if (/^[a-z][a-z0-9+.-]*:/i.test(rawHref)) return false;
	if (opts?.basePath && isRelativeDocumentHref(rawHref)) return true;
	if (GUEST_ABS_PREFIX_RE.test(rawHref)) return true;
	if (opts?.baseDir && isRelativeDocumentHref(rawHref) && !rawHref.startsWith('/') && RELATIVE_FILE_HINT_RE.test(rawHref)) {
		return true;
	}
	return false;
}

function resolveGuestImagePath(rawHref: string, opts?: RenderMarkdownOptions): string | null {
	if (!rawHref || rawHref.startsWith('#') || rawHref.startsWith('//')) return null;
	if (/^file:\/\//i.test(rawHref)) {
		return resolvePathWithOptions(rawHref, opts) || null;
	}
	if (/^[a-z][a-z0-9+.-]*:/i.test(rawHref)) {
		return null;
	}
	if (rawHref === '~' || rawHref.startsWith('~/') || rawHref.startsWith('/')) {
		return resolvePathWithOptions(rawHref, opts) || null;
	}
	if (opts?.basePath || opts?.baseDir || isRelativeDocumentHref(rawHref)) {
		return resolvePathWithOptions(rawHref, opts) || null;
	}
	return null;
}

function renderFileLinkButton(
	rawHref: string,
	labelHtml: string,
	opts?: RenderMarkdownOptions
): string {
	const parsed = parseFileHref(rawHref);
	const resolvedPath = resolvePathWithOptions(rawHref, opts);
	const displayTarget = formatFileAnchor(resolvedPath, parsed.startLine, parsed.endLine);
	const startAttr =
		parsed.startLine !== undefined ? ` data-ws-file-start="${parsed.startLine}"` : '';
	const endAttr =
		parsed.endLine !== undefined ? ` data-ws-file-end="${parsed.endLine}"` : '';
	return `<button type="button" class="ws-md-file-link" data-ws-file-path="${escapeHtml(resolvedPath)}"${startAttr}${endAttr} title="${escapeHtml(displayTarget)} · Open in viewer · Alt+click to copy path">${labelHtml}</button>`;
}

export function isCarouselFenceLanguage(lang: string | undefined): boolean {
	if (!lang) return false;
	return lang.trim().toLowerCase() === 'carousel';
}

/**
 * Splits a `carousel` fenced block into slides on standalone `<!-- slide -->` lines,
 * ignoring markers nested inside inner fenced code blocks (` ``` ` or `~~~`).
 */
export function splitCarouselSlides(source: string): string[] {
	if (!source) return [];
	const lines = source.replace(/\r\n/g, '\n').split('\n');
	const slides: string[] = [];
	let current: string[] = [];
	let fenceChar = '';
	let fenceLen = 0;

	const flush = () => {
		const joined = current.join('\n').trim();
		if (joined) slides.push(joined);
		current = [];
	};

	for (const line of lines) {
		const trimmed = line.trimStart();
		const first = trimmed[0];
		if (first === '`' || first === '~') {
			let run = 0;
			while (run < trimmed.length && trimmed[run] === first) run += 1;
			if (run >= 3) {
				const rest = trimmed.slice(run);
				if (fenceChar === '') {
					if (first !== '`' || !rest.includes('`')) {
						fenceChar = first;
						fenceLen = run;
					}
				} else if (first === fenceChar && run >= fenceLen && rest.trim() === '') {
					fenceChar = '';
					fenceLen = 0;
				}
			}
		}

		if (fenceChar === '' && /^\s*<!--\s*slide\s*-->\s*$/i.test(line)) {
			flush();
			continue;
		}
		current.push(line);
	}
	flush();
	return slides;
}

function extractSlideMeta(slideMd: string): { caption: string; isImageOnly: boolean } {
	const trimmed = slideMd.trim();
	const singleImg = /^!\[([^\]]*)\]\([^)\n]+\)$/.exec(trimmed);
	if (singleImg) {
		const rawAlt = (singleImg[1] ?? '').trim();
		return {
			caption: rawAlt.length > 90 ? `${rawAlt.slice(0, 87)}…` : rawAlt,
			isImageOnly: true
		};
	}
	return { caption: '', isImageOnly: false };
}

function renderCarouselBlockHtml(source: string, opts?: RenderMarkdownOptions): string {
	const slides = splitCarouselSlides(source);
	if (slides.length === 0) {
		if (opts?.streaming) {
			return '<div class="ws-carousel ws-carousel--streaming" role="status"><div class="ws-carousel-placeholder">Streaming slides…</div></div>';
		}
		return '<div class="ws-carousel ws-carousel--empty"><div class="ws-carousel-placeholder">Empty carousel</div></div>';
	}

	const nextDepth = (opts?.carouselDepth ?? 0) + 1;
	const renderedSlides = slides.map((slideMd) => {
		const meta = extractSlideMeta(slideMd);
		const html = renderMarkdown(slideMd, {
			...opts,
			headingSlugs: false,
			carouselDepth: nextDepth
		});
		return { ...meta, html };
	});

	const firstCaption = renderedSlides[0]?.caption ?? '';
	const total = renderedSlides.length;

	const dotsHtml =
		total > 1 && total <= MAX_CAROUSEL_DOTS
			? [
					'<div class="ws-carousel-dots" role="group" aria-label="Choose slide">',
					...renderedSlides.map(
						(_, idx) =>
							`<button type="button" class="ws-carousel-dot${idx === 0 ? ' is-active' : ''}" data-ws-carousel-dot="${idx}" aria-label="Slide ${idx + 1} of ${total}" aria-pressed="${idx === 0}"></button>`
					),
					'</div>'
				].join('')
			: '';

	const controlsHtml =
		total > 1
			? [
					'<div class="ws-carousel-controls">',
					`<button type="button" class="ws-carousel-btn" data-ws-carousel-prev aria-label="Previous slide" title="Previous slide (←)">${CHEVRON_LEFT_SVG}</button>`,
					dotsHtml,
					`<button type="button" class="ws-carousel-btn" data-ws-carousel-next aria-label="Next slide" title="Next slide (→)">${CHEVRON_RIGHT_SVG}</button>`,
					'</div>'
				].join('')
			: '';

	const slidesHtml = renderedSlides
		.map(
			(s, idx) =>
				`<div class="ws-carousel-slide${s.isImageOnly ? ' ws-carousel-slide--media' : ''}" data-ws-carousel-slide="${idx}" data-ws-slide-caption="${escapeHtml(s.caption)}" aria-hidden="${idx > 0}"${idx > 0 ? ' hidden' : ''}>${s.html}</div>`
		)
		.join('');

	return [
		`<div class="ws-carousel" tabindex="0" role="region" aria-roledescription="carousel" aria-label="Slide carousel" data-ws-carousel data-ws-carousel-index="0" data-ws-carousel-count="${total}">`,
		'<div class="ws-carousel-head">',
		'<div class="ws-carousel-meta">',
		`<span class="ws-carousel-count ws-tabular">1 / ${total}</span>`,
		`<span class="ws-carousel-caption"${firstCaption ? '' : ' hidden'}>${escapeHtml(firstCaption)}</span>`,
		'</div>',
		controlsHtml,
		'</div>',
		`<div class="ws-carousel-stage">${slidesHtml}</div>`,
		'</div>'
	].join('');
}

interface WsDetailsToken extends Tokens.Generic {
	type: 'wsDetails';
	raw: string;
	open: boolean;
	summaryTokens: Token[];
	bodyTokens: Token[];
}

/**
 * Safe `<details>` / `<summary>` block extension.
 * Only permits `<details>` or `<details open>` and bare `<summary>...</summary>`
 * with zero arbitrary attributes so inline event handlers can never pass through.
 */
function createDetailsExtension(): TokenizerAndRendererExtension {
	const OPEN_TAG_RE = /^<details(?:\s+open)?>/i;
	const SUMMARY_RE = /^\s*<summary>([\s\S]*?)<\/summary>/i;

	return {
		name: 'wsDetails',
		level: 'block',
		start(src: string): number | undefined {
			const idx = src.search(/^[ \t]{0,3}<details(?:\s+open)?>/im);
			return idx >= 0 ? idx : undefined;
		},
		tokenizer(src: string): WsDetailsToken | undefined {
			const leadMatch = /^[ \t]{0,3}(<details(?:\s+open)?>)/i.exec(src);
			if (!leadMatch) return undefined;

			const openTag = leadMatch[1];
			if (!OPEN_TAG_RE.test(openTag)) return undefined;
			const isOpen = /\s+open>$/i.test(openTag);

			// Scan for the matching closing `</details>` accounting for nested `<details>`.
			const pos = leadMatch[0].length;
			let depth = 1;
			let closeStart = -1;
			let closeEnd = -1;
			const tagRe = /<(\/)?details(?:\s+open)?>/gi;
			tagRe.lastIndex = pos;

			let m: RegExpExecArray | null;
			while ((m = tagRe.exec(src)) !== null) {
				if (m[1]) {
					depth -= 1;
					if (depth === 0) {
						closeStart = m.index;
						closeEnd = tagRe.lastIndex;
						break;
					}
				} else {
					depth += 1;
				}
			}

			if (closeStart < 0) return undefined;

			const inner = src.slice(pos, closeStart);
			const sumMatch = SUMMARY_RE.exec(inner);
			if (!sumMatch) return undefined;

			const summaryRaw = sumMatch[1].trim();
			const bodyRaw = inner.slice(sumMatch[0].length).replace(/^\r?\n/, '').replace(/\r?\n$/, '');

			// Consume trailing newline if present.
			let rawEnd = closeEnd;
			if (src[rawEnd] === '\r') rawEnd += 1;
			if (src[rawEnd] === '\n') rawEnd += 1;

			const summaryTokens = this.lexer.inlineTokens(summaryRaw);
			const bodyTokens = this.lexer.blockTokens(bodyRaw);

			return {
				type: 'wsDetails',
				raw: src.slice(0, rawEnd),
				open: isOpen,
				summaryTokens,
				bodyTokens
			};
		},
		renderer(token): string {
			const t = token as WsDetailsToken;
			const summaryHtml = this.parser.parseInline(t.summaryTokens) || 'Details';
			const bodyHtml = this.parser.parse(t.bodyTokens);
			const openAttr = t.open ? ' open' : '';
			return [
				`<details class="ws-md-details"${openAttr}>`,
				`<summary class="ws-md-summary"><span class="ws-md-summary-label">${summaryHtml}</span></summary>`,
				`<div class="ws-md-details-body">${bodyHtml}</div>`,
				'</details>\n'
			].join('');
		}
	};
}

function parseAlertBlockquote(
	tokens: Token[]
): { kind: AlertKind; bodyTokens: Token[] } | null {
	if (!tokens || tokens.length === 0) return null;
	const first = tokens[0];
	if (first.type !== 'paragraph') return null;
	const para = first as Tokens.Paragraph;
	if (!para.tokens || para.tokens.length === 0) return null;

	const lead = para.tokens[0];
	if (lead.type !== 'text') return null;
	const leadText = lead as Tokens.Text;
	const match = /^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:[ \t]*\r?\n|[ \t]+|$)/i.exec(
		leadText.text
	);
	if (!match) return null;

	const kind = match[1].toLowerCase() as AlertKind;
	const remainingLead = leadText.text.slice(match[0].length);
	const nextInline: Token[] = [];

	if (remainingLead.length > 0) {
		nextInline.push({
			...leadText,
			raw: remainingLead,
			text: remainingLead
		});
	}

	let startIdx = 1;
	// Drop an immediate soft break right after `[!NOTE]\n` when breaks:true splits it into a `br` token.
	if (remainingLead.length === 0 && para.tokens[1]?.type === 'br') {
		startIdx = 2;
	}
	for (let i = startIdx; i < para.tokens.length; i += 1) {
		nextInline.push(para.tokens[i]);
	}

	const restBlocks: Token[] = [];
	if (nextInline.length > 0) {
		restBlocks.push({
			...para,
			tokens: nextInline
		});
	}
	for (let i = 1; i < tokens.length; i += 1) {
		restBlocks.push(tokens[i]);
	}

	return { kind, bodyTokens: restBlocks };
}

function createWorkspaceMarked(opts?: RenderMarkdownOptions): Marked {
	const instance = new Marked({
		gfm: true,
		breaks: true
	});

	const seenSlugs = new Map<string, number>();

	instance.use({
		extensions: [createDetailsExtension()],
		renderer: {
			// Strip HTML comments invisibly, allow bare `<br>` (used in GFM tables), and escape all other raw HTML.
			html({ text }: Tokens.HTML | Tokens.Tag): string {
				const trimmed = text.trim();
				if (/^<!--[\s\S]*?-->$/.test(trimmed)) {
					return '';
				}
				if (/^<br\s*\/?>$/i.test(trimmed)) {
					return '<br />';
				}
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

			blockquote({ tokens }: Tokens.Blockquote): string {
				const alert = parseAlertBlockquote(tokens);
				if (alert) {
					const meta = ALERT_META[alert.kind];
					const body = this.parser.parse(alert.bodyTokens);
					return [
						`<div class="ws-md-alert ws-md-alert--${alert.kind}" role="note">`,
						`<div class="ws-md-alert-title">${meta.icon}<span>${meta.label}</span></div>`,
						body ? `<div class="ws-md-alert-body">${body}</div>` : '',
						'</div>\n'
					].join('');
				}
				const body = this.parser.parse(tokens);
				return `<blockquote>\n${body}</blockquote>\n`;
			},

			checkbox(): string {
				// Task list checkboxes are rendered cleanly inside `listitem()` without double bullets.
				return '';
			},

			listitem(item: Tokens.ListItem): string {
				const innerTokens = item.task
					? item.tokens.filter((t) => t.type !== 'checkbox')
					: item.tokens;
				let body = '';
				if (item.loose) {
					body = this.parser.parse(innerTokens);
				} else {
					for (const tok of innerTokens) {
						if (tok.type === 'text' && 'tokens' in tok && Array.isArray(tok.tokens)) {
							body += this.parser.parseInline(tok.tokens);
						} else {
							body += this.parser.parse([tok]);
						}
					}
				}
				if (item.task) {
					const checked = Boolean(item.checked);
					return [
						`<li class="ws-md-task-item${checked ? ' is-checked' : ''}">`,
						`<span class="ws-md-task-box" role="checkbox" aria-checked="${checked}" aria-disabled="true">${checked ? TASK_CHECK_SVG : ''}</span>`,
						`<div class="ws-md-task-body">${body}</div>`,
						'</li>\n'
					].join('');
				}
				return `<li>${body}</li>\n`;
			},

			code({ text, lang }: Tokens.Code): string {
				const rawLang = (lang ?? '').trim().split(/\s+/)[0] ?? '';
				if (isCarouselFenceLanguage(rawLang) && (opts?.carouselDepth ?? 0) < MAX_CAROUSEL_DEPTH) {
					return renderCarouselBlockHtml(text, opts);
				}
				if (isDiagramFenceLanguage(rawLang)) {
					return renderDiagramBlockHtml(text, rawLang, { streaming: opts?.streaming });
				}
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
				const cls = text.length > 28 ? 'ws-inline-code ws-inline-code--wrap' : 'ws-inline-code';
				return `<code class="${cls}">${escapeHtml(text)}</code>`;
			},

			link({ href, title, tokens }: Tokens.Link): string {
				const rawHref = (href ?? '').trim();
				const label = this.parser.parseInline(tokens);
				if (shouldRenderAsFileLink(rawHref, opts)) {
					return renderFileLinkButton(rawHref, label, opts);
				}
				if (rawHref.startsWith('#') && rawHref.length > 1) {
					const slug = slugifyHeading(rawHref.slice(1));
					const titleAttr = title ? ` title="${escapeHtml(title)}"` : '';
					return `<a href="${escapeHtml(rawHref)}" class="ws-md-link" data-ws-anchor-slug="${escapeHtml(slug)}"${titleAttr}>${label}</a>`;
				}
				const safe = sanitizeHref(rawHref, true);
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
				const guestPath = resolveGuestImagePath(rawHref, opts);
				if (guestPath) {
					const name = fileBaseName(guestPath);
					return `<img data-ws-rel-img="${escapeHtml(guestPath)}" data-ws-img-name="${escapeHtml(name)}" alt="${alt}"${titleAttr} loading="lazy" class="ws-md-img ws-md-img--pending" />`;
				}
				const safe = sanitizeHref(rawHref, false);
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
		const instance =
			opts?.basePath || opts?.baseDir || opts?.headingSlugs || opts?.streaming || opts?.carouselDepth
				? createWorkspaceMarked(opts)
				: defaultMd;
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
 * Copy button, inline file:// link, #heading anchor, carousel control, image
 * lightbox, and diagram control works without per-block listeners or inline scripts.
 */
export function handleMarkdownClick(
	event: MouseEvent,
	onFilePathClick?: (click: MarkdownFileClick) => void,
	onPortPreview?: PortPreviewOpener
): void {
	const target = event.target as HTMLElement | null;
	if (!target) return;

	const fileBtn = target.closest<HTMLButtonElement>('[data-ws-file-path]');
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

	const anchorLink = target.closest<HTMLAnchorElement>('[data-ws-anchor-slug]');
	if (anchorLink) {
		const slug = anchorLink.dataset.wsAnchorSlug;
		const container = anchorLink.closest<HTMLElement>('.ws-md');
		if (slug && container) {
			const heading = container.querySelector<HTMLElement>(`#ws-md-h-${CSS.escape(slug)}`);
			if (heading) {
				event.preventDefault();
				heading.scrollIntoView({ behavior: 'smooth', block: 'start' });
				return;
			}
		}
	}

	const externalLink = target.closest<HTMLAnchorElement>('a[href]:not([data-ws-anchor-slug])');
	if (externalLink) {
		const href = externalLink.getAttribute('href')?.trim() ?? '';
		if (href && /^https?:\/\//i.test(href)) {
			const handled = workspaceHost.handleMarkdownLink(href, event, {
				openPortPreview: onPortPreview ?? getWorkspacePortPreviewOpener()
			});
			if (handled) {
				event.preventDefault();
				return;
			}
		}
	}

	const carouselPrev = target.closest<HTMLButtonElement>('[data-ws-carousel-prev]');
	if (carouselPrev) {
		const carousel = carouselPrev.closest<HTMLElement>('[data-ws-carousel]');
		if (carousel) {
			const current = Number(carousel.dataset.wsCarouselIndex ?? '0');
			activateCarouselSlide(carousel, current - 1);
		}
		return;
	}

	const carouselNext = target.closest<HTMLButtonElement>('[data-ws-carousel-next]');
	if (carouselNext) {
		const carousel = carouselNext.closest<HTMLElement>('[data-ws-carousel]');
		if (carousel) {
			const current = Number(carousel.dataset.wsCarouselIndex ?? '0');
			activateCarouselSlide(carousel, current + 1);
		}
		return;
	}

	const carouselDot = target.closest<HTMLButtonElement>('[data-ws-carousel-dot]');
	if (carouselDot) {
		const carousel = carouselDot.closest<HTMLElement>('[data-ws-carousel]');
		const idx = Number(carouselDot.dataset.wsCarouselDot);
		if (carousel && Number.isInteger(idx)) {
			activateCarouselSlide(carousel, idx);
		}
		return;
	}

	const clickedImg = target.closest<HTMLImageElement>('img.ws-md-img');
	if (clickedImg && clickedImg.dataset.wsImgReady === '1') {
		openLightboxForMarkdownImage(clickedImg);
		return;
	}

	const diagModeBtn = target.closest<HTMLButtonElement>('[data-ws-diagram-mode]');
	if (diagModeBtn && !diagModeBtn.disabled) {
		const block = diagModeBtn.closest<HTMLElement>('.ws-diagram-block');
		const mode = diagModeBtn.dataset.wsDiagramMode === 'code' ? 'code' : 'diagram';
		if (block) {
			block.dataset.wsDiagramView = mode;
			const stage = block.querySelector<HTMLElement>('.ws-diagram-stage');
			const codeWrap = block.querySelector<HTMLElement>('.ws-diagram-code');
			if (stage) stage.hidden = mode !== 'diagram';
			if (codeWrap) codeWrap.hidden = mode !== 'code';
			for (const b of block.querySelectorAll<HTMLButtonElement>('[data-ws-diagram-mode]')) {
				b.setAttribute('aria-pressed', String(b.dataset.wsDiagramMode === mode));
			}
		}
		return;
	}

	const diagExpandBtn = target.closest<HTMLButtonElement>('[data-ws-diagram-expand]');
	if (diagExpandBtn && !diagExpandBtn.disabled) {
		const block = diagExpandBtn.closest<HTMLElement>('.ws-diagram-block');
		const source = block?.querySelector<HTMLElement>('.ws-diagram-code code')?.textContent ?? '';
		const label = block?.dataset.wsDiagramLabel || 'mermaid';
		if (source.trim()) {
			openDiagramLightbox(source, label);
		}
		return;
	}

	const diagCopyBtn = target.closest<HTMLButtonElement>('[data-ws-copy-diagram]');
	if (diagCopyBtn) {
		const block = diagCopyBtn.closest<HTMLElement>('.ws-diagram-block');
		const text = block?.querySelector<HTMLElement>('.ws-diagram-code code')?.textContent ?? '';
		if (text && typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(text).then(() => {
				diagCopyBtn.textContent = 'Copied';
				diagCopyBtn.dataset.copied = 'true';
				setTimeout(() => {
					diagCopyBtn.textContent = 'Copy';
					delete diagCopyBtn.dataset.copied;
				}, 1600);
			});
		}
		return;
	}

	const btn = target.closest<HTMLButtonElement>('[data-ws-copy-code]');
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
