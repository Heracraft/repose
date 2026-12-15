<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		formatFileAnchor,
		fsBlobCache,
		parseMarkdownFrontmatter
	} from '$lib/workspace/fs';
	import {
		handleMarkdownClick,
		renderMarkdown,
		type MarkdownFileClick
	} from '$lib/workspace/markdown';
	import type { FsResponse } from '$lib/workspace/types';

	let {
		machine,
		data,
		onOpenPath
	}: {
		machine: string;
		data: FsResponse;
		onOpenPath: (path: string, opts?: { startLine?: number; endLine?: number }) => void;
	} = $props();

	let containerEl = $state<HTMLDivElement | null>(null);

	const parsed = $derived(parseMarkdownFrontmatter(data.content ?? ''));
	const renderedHtml = $derived(
		renderMarkdown(parsed.body, { basePath: data.path, headingSlugs: true })
	);

	export function jumpToHeading(slug: string): void {
		if (!containerEl) return;
		const target = containerEl.querySelector<HTMLElement>(`#ws-md-h-${CSS.escape(slug)}`);
		target?.scrollIntoView({ behavior: 'smooth', block: 'start' });
	}

	function handleFileLink(click: MarkdownFileClick): void {
		if (click.altKey) {
			const formatted = formatFileAnchor(click.path, click.startLine, click.endLine);
			if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
				void navigator.clipboard.writeText(formatted).then(() => {
					toast(`Copied ${formatted}`);
				});
			}
			return;
		}
		onOpenPath(click.path, { startLine: click.startLine, endLine: click.endLine });
	}

	function markdownDelegate(node: HTMLElement): { destroy: () => void } {
		const onClick = (e: MouseEvent) => handleMarkdownClick(e, handleFileLink);
		node.addEventListener('click', onClick);
		return {
			destroy() {
				node.removeEventListener('click', onClick);
			}
		};
	}

	// Hydrate relative images inside rendered Markdown via bounded FsBlobCache.
	$effect(() => {
		const el = containerEl;
		const m = machine;
		const _html = renderedHtml;
		void _html;
		if (!el || !m) return;

		const imgs = Array.from(el.querySelectorAll<HTMLImageElement>('img[data-ws-rel-img]'));
		if (imgs.length === 0) return;

		const controller = new AbortController();
		const hydrateOne = async (img: HTMLImageElement) => {
			const relPath = img.dataset.wsRelImg;
			if (!relPath) return;
			const cacheKey = `${m}:raw:${relPath}`;
			const cached = fsBlobCache.get(cacheKey);
			if (cached) {
				img.src = cached.url;
				img.classList.remove('ws-md-img--pending');
				return;
			}
			try {
				const { blob, etag } = await api.fetchFsRawBlob(m, relPath, {
					signal: controller.signal
				});
				if (controller.signal.aborted) return;
				const entry = fsBlobCache.set(cacheKey, blob, etag);
				img.src = entry.url;
				img.classList.remove('ws-md-img--pending');
			} catch {
				if (!controller.signal.aborted) {
					img.classList.remove('ws-md-img--pending');
					img.classList.add('ws-md-img--broken');
				}
			}
		};

		// Bounded concurrency of 4.
		let cursor = 0;
		const runWorker = async () => {
			while (cursor < imgs.length && !controller.signal.aborted) {
				const img = imgs[cursor++];
				await hydrateOne(img);
			}
		};
		const workers = Array.from({ length: Math.min(4, imgs.length) }, () => runWorker());
		void Promise.all(workers);

		return () => controller.abort();
	});

	// Track horizontal overflow on rendered Markdown tables for subtle mobile right-edge scroll fade.
	$effect(() => {
		const el = containerEl;
		const _html = renderedHtml;
		void _html;
		if (!el) return;

		const wraps = Array.from(el.querySelectorAll<HTMLDivElement>('.ws-md-table-wrap'));
		if (wraps.length === 0) return;

		const updateWrap = (wrap: HTMLDivElement) => {
			const shell = wrap.closest('.ws-md-table-shell');
			if (!shell) return;
			const canRight = wrap.scrollWidth - wrap.clientWidth - wrap.scrollLeft > 4;
			shell.classList.toggle('has-overflow-right', canRight);
		};

		const listeners: Array<() => void> = [];
		const ro =
			typeof ResizeObserver !== 'undefined'
				? new ResizeObserver((entries) => {
						for (const entry of entries) {
							if (entry.target instanceof HTMLDivElement) {
								updateWrap(entry.target);
							}
						}
					})
				: null;

		for (const wrap of wraps) {
			updateWrap(wrap);
			const onScroll = () => updateWrap(wrap);
			wrap.addEventListener('scroll', onScroll, { passive: true });
			listeners.push(() => wrap.removeEventListener('scroll', onScroll));
			ro?.observe(wrap);
		}

		return () => {
			for (const off of listeners) off();
			ro?.disconnect();
		};
	});
</script>

<div class="fmv-root ws-scroll" bind:this={containerEl}>
	<article class="fmv-article" use:markdownDelegate>
		{#if parsed.entries.length > 0}
			<dl class="fmv-frontmatter" aria-label="Document properties">
				{#each parsed.entries as entry (entry.key)}
					<div class="fmv-fm-row">
						<dt class="fmv-fm-k">{entry.key}</dt>
						<dd class="fmv-fm-v">{entry.value}</dd>
					</div>
				{/each}
			</dl>
		{/if}

		<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes all raw HTML -->
		<div class="ws-md fmv-md">{@html renderedHtml}</div>
	</article>
</div>

<style>
	.fmv-root {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow-y: auto;
		overflow-x: hidden;
		background: var(--ws-canvas-bg);
	}

	.fmv-article {
		max-width: var(--ws-prose-max, 720px);
		margin: 0 auto;
		padding: 20px 28px 56px;
		box-sizing: border-box;
		min-width: 0;
	}

	/* YAML Frontmatter Notion/Claude-style hairline key/value table */
	.fmv-frontmatter {
		margin: 0 0 20px;
		padding: 0;
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.fmv-fm-row {
		display: grid;
		grid-template-columns: 112px minmax(0, 1fr);
		gap: 12px;
		padding: 7px 0;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-sm);
		line-height: 1.45;
	}
	.fmv-fm-row:first-child {
		border-top: 0;
	}

	.fmv-fm-k {
		color: var(--ws-ink-3);
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fmv-fm-v {
		margin: 0;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
	}

	/* Editorial Markdown typography */
	.fmv-md {
		font-size: var(--ws-text-base);
		line-height: 1.65;
		color: var(--ws-ink);
		overflow-wrap: break-word;
	}

	.fmv-md :global(h1) {
		font-size: 1.375rem;
		line-height: 1.3;
		font-weight: 600;
		margin: 0 0 14px;
		padding-bottom: 8px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.fmv-md :global(h2) {
		font-size: 1.0625rem;
		line-height: 1.35;
		font-weight: 600;
		margin: 26px 0 10px;
	}

	.fmv-md :global(h3) {
		font-size: 0.9375rem;
		line-height: 1.4;
		font-weight: 600;
		margin: 20px 0 8px;
	}

	.fmv-md :global(h4) {
		font-size: var(--ws-text-base);
		font-weight: 600;
		margin: 16px 0 6px;
		color: var(--ws-ink-2);
	}

	.fmv-md :global(p) {
		margin: 0 0 12px;
	}

	.fmv-md :global(blockquote) {
		margin: 0 0 14px;
		padding: 2px 0 2px 14px;
		border-left: 2px solid var(--ws-border-strong);
		color: var(--ws-ink-2);
	}

	.fmv-md :global(hr) {
		border: 0;
		border-top: 1px solid var(--ws-border-soft);
		margin: 20px 0;
	}

	.fmv-md :global(.ws-md-link),
	.fmv-md :global(.ws-md-file-link) {
		display: inline;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-accent);
		font: inherit;
		cursor: pointer;
		text-decoration: underline;
		text-underline-offset: 3px;
		text-decoration-color: color-mix(in srgb, currentColor 40%, transparent);
	}

	/* Theme-adaptive fenced code blocks (light #F7F8FA/#F2F4F7 in light mode; dark in dark mode) */
	.fmv-md :global(.ws-code-block) {
		margin: 12px 0 16px;
		background: var(--ws-rail-bg);
		color: var(--ws-syn-text);
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		overflow: hidden;
	}
	.fmv-md :global(.ws-code-block pre) {
		margin: 0;
		padding: 12px 14px;
		overflow-x: auto;
		background: var(--ws-rail-bg);
		color: var(--ws-syn-text);
		font-family: var(--hk-font-mono);
		font-size: 12px;
		line-height: 18px;
		scrollbar-color: var(--ws-scroll-thumb) transparent;
	}
	.fmv-md :global(.ws-code-block pre::-webkit-scrollbar-thumb) {
		background-color: var(--ws-scroll-thumb);
	}
	.fmv-md :global(.ws-code-head) {
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: 32px;
		padding: 0 8px 0 12px;
		background: var(--ws-surface-muted);
		border-bottom: 1px solid var(--ws-border-soft);
	}
	.fmv-md :global(.ws-code-foot) {
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: 30px;
		padding: 0 8px 0 12px;
		background: var(--ws-surface-muted);
		border-top: 1px solid var(--ws-border-soft);
	}
	.fmv-md :global(.ws-code-lang),
	.fmv-md :global(.ws-code-lines) {
		font-family: var(--hk-font-mono);
		font-size: 11px;
		color: var(--ws-ink-3);
	}
	.fmv-md :global(.ws-code-copy) {
		height: 22px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font-family: var(--hk-font-sans);
		font-size: 11px;
		font-weight: 500;
		cursor: pointer;
	}
	.fmv-md :global(.ws-code-copy[data-copied='true']) {
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}
	@media (hover: hover) and (pointer: fine) {
		.fmv-md :global(.ws-md-link:hover),
		.fmv-md :global(.ws-md-file-link:hover) {
			text-decoration-color: currentColor;
		}
		.fmv-md :global(.ws-code-block pre::-webkit-scrollbar-thumb:hover) {
			background-color: var(--ws-scroll-thumb-hover);
		}
		.fmv-md :global(.ws-code-copy:hover) {
			color: var(--ws-ink);
			border-color: var(--ws-border-strong);
		}
	}

	/* Match FileCodeView syntax palette (blue strings, amber numbers) in both Light and Dark themes */
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-comment),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-quote) {
		color: var(--ws-syn-comment);
		font-style: italic;
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-keyword),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-selector-tag),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-meta),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-type),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-built_in) {
		color: var(--ws-syn-keyword);
		font-weight: 500;
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-title),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-title.function_),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-title.class_),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-section) {
		color: var(--ws-syn-fn);
		font-weight: 500;
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-attr),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-attribute),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-property),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-name),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-tag) {
		color: var(--ws-syn-key);
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-string),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-meta .hljs-string),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-char.escape_),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-regexp),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-variable),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-template-variable) {
		color: var(--ws-syn-string);
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-subst) {
		color: var(--ws-syn-text);
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-number),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-literal),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-symbol),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-bullet) {
		color: var(--ws-syn-number);
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-punctuation),
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-operator) {
		color: var(--ws-syn-punct);
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-addition) {
		color: var(--ws-syn-add);
		background: color-mix(in srgb, var(--hk-accent) 6%, transparent);
	}
	:global(.ws-root) .fmv-md :global(.ws-code-block .hljs-deletion) {
		color: var(--ws-syn-del);
		background: var(--ws-diff-del-bg);
	}

	.fmv-md :global(.ws-md-table-shell) {
		position: relative;
		width: 100%;
		margin: 14px 0 16px;
	}

	.fmv-md :global(.ws-md-table-wrap) {
		width: 100%;
		overflow-x: auto;
		-webkit-overflow-scrolling: touch;
		margin: 0;
	}

	.fmv-md :global(table) {
		width: max-content;
		min-width: 100%;
		border-collapse: collapse;
		font-size: var(--ws-text-md);
		line-height: 1.5;
	}

	.fmv-md :global(th),
	.fmv-md :global(td) {
		padding: 8px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		text-align: left;
		vertical-align: top;
	}

	.fmv-md :global(th) {
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
		border-bottom-color: var(--ws-border-strong);
		white-space: nowrap;
	}

	.fmv-md :global(td) {
		max-width: 280px;
	}

	.fmv-md :global(th code),
	.fmv-md :global(td code) {
		white-space: nowrap;
	}

	.fmv-md :global(.ws-md-img) {
		display: block;
		max-width: 100%;
		height: auto;
		margin: 14px 0;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
	}

	.fmv-md :global(.ws-md-img--pending) {
		min-height: 96px;
		min-width: 160px;
		background: var(--ws-surface-muted);
	}

	.fmv-md :global(.ws-md-img--broken) {
		padding: 8px 10px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		background: var(--ws-surface-muted);
	}

	@media (max-width: 767.98px) {
		.fmv-article {
			padding: 16px 16px 48px;
		}
		.fmv-fm-row {
			grid-template-columns: 92px minmax(0, 1fr);
		}
		.fmv-md :global(td) {
			max-width: 220px;
		}
		.fmv-md :global(.ws-md-table-shell.has-overflow-right::after) {
			content: '';
			position: absolute;
			top: 0;
			right: 0;
			bottom: 0;
			width: 24px;
			pointer-events: none;
			z-index: 2;
			background: linear-gradient(to right, transparent, var(--ws-canvas-bg));
		}
	}
</style>
