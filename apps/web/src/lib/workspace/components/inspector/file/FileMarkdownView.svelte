<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { formatFileAnchor, parseMarkdownFrontmatter } from '$lib/workspace/fs';
	import {
		SEPARATOR,
		contextMenuTarget,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { menuOrNull } from '$lib/workspace/contextMenuRows';
	import { renderMarkdown, type MarkdownFileClick } from '$lib/workspace/markdown';
	import { markdownContextRows } from '$lib/workspace/markdownContextRows';
	import type { FsResponse } from '$lib/workspace/types';
	import { workspaceMarkdown } from '../../canvas/MarkdownContent.svelte';

	let {
		machine,
		data,
		onOpenPath,
		onViewCode,
		onCopyFile
	}: {
		machine: string;
		data: FsResponse;
		onOpenPath: (path: string, opts?: { startLine?: number; endLine?: number }) => void;
		/** Shows the file's source (the viewer's Code mode). Its menu row shows when this is given. */
		onViewCode?: () => void;
		/** Copies the whole file. Its menu row shows when this is given. */
		onCopyFile?: () => void;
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

	/** What is under the pointer in the rendered text, then the file's own rows. */
	function articleContextMenu(event: MouseEvent, root: Element): ContextMenuInput[] | null {
		return menuOrNull([
			...markdownContextRows(event, { root, onOpenPath }),
			SEPARATOR,
			onViewCode && {
				type: 'item',
				id: 'view-code',
				label: 'View code',
				icon: 'code',
				run: onViewCode
			},
			onCopyFile && {
				type: 'item',
				id: 'copy-file',
				label: 'Copy file',
				icon: 'copy',
				run: onCopyFile
			}
		]);
	}
</script>

<div class="fmv-root ws-scroll" bind:this={containerEl}>
	<article
		class="fmv-article"
		use:workspaceMarkdown={{ machine, onFileClick: handleFileLink }}
		use:contextMenuTarget={{ label: 'Document actions', build: articleContextMenu }}
	>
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

	/* YAML Frontmatter hairline key/value table */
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

	.fmv-md :global(> :first-child) {
		margin-top: 0;
	}

	.fmv-md :global(> :last-child) {
		margin-bottom: 0;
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

	.fmv-md :global(hr) {
		border: 0;
		border-top: 1px solid var(--ws-border-soft);
		margin: 20px 0;
	}

	@media (max-width: 767.98px) {
		.fmv-article {
			padding: 16px 16px 48px;
		}
		.fmv-fm-row {
			grid-template-columns: 92px minmax(0, 1fr);
		}
	}
</style>
