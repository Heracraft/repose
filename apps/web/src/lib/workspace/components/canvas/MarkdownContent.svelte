<!--
  Canonical Workspace Markdown surface and action helper.
  Centralizes `handleMarkdownClick` + Alt-click path copy + `enhanceMarkdown`
  (code copy buttons, interactive Pele/Mermaid diagrams, carousels, and file links)
  so chat messages, side answers, and file previews share one implementation.
-->
<script lang="ts" module>
	import { toast } from 'svelte-sonner';
	import { enhanceMarkdown, type EnhanceMarkdownOptions } from '$lib/workspace/diagrams';
	import { formatFileAnchor } from '$lib/workspace/fs';
	import { handleMarkdownClick, type MarkdownFileClick } from '$lib/workspace/markdown';
	import { workspaceStore } from '$lib/workspace/store.svelte';

	export interface WorkspaceMarkdownActionOptions extends EnhanceMarkdownOptions {
		onFileClick?: (click: MarkdownFileClick) => void;
	}

	export function openWorkspaceMarkdownFileLink(click: MarkdownFileClick): void {
		if (!click.path) return;
		if (click.altKey) {
			const formatted = formatFileAnchor(click.path, click.startLine, click.endLine);
			if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
				void navigator.clipboard.writeText(formatted).then(() => {
					toast(`Copied ${formatted}`);
				});
			}
			return;
		}
		workspaceStore.openFile(click.path, {
			startLine: click.startLine,
			endLine: click.endLine
		});
	}

	export function workspaceMarkdown(
		node: HTMLElement,
		opts?: WorkspaceMarkdownActionOptions
	): { update: (next?: WorkspaceMarkdownActionOptions) => void; destroy: () => void } {
		let currentOnFile = opts?.onFileClick ?? openWorkspaceMarkdownFileLink;
		const onClick = (e: MouseEvent) => {
			handleMarkdownClick(e, currentOnFile);
		};
		node.addEventListener('click', onClick);
		const enhanced = enhanceMarkdown(node, opts);
		return {
			update(next?: WorkspaceMarkdownActionOptions) {
				currentOnFile = next?.onFileClick ?? openWorkspaceMarkdownFileLink;
				enhanced.update(next);
			},
			destroy() {
				node.removeEventListener('click', onClick);
				enhanced.destroy();
			}
		};
	}
</script>

<script lang="ts">
	import { renderMarkdown } from '$lib/workspace/markdown';

	let {
		markdown,
		html,
		machine = '',
		worktree,
		onFileClick,
		class: klass = ''
	}: {
		markdown?: string;
		html?: string;
		machine?: string;
		worktree?: string;
		onFileClick?: (click: MarkdownFileClick) => void;
		class?: string;
	} = $props();

	let rendered = $derived(
		html !== undefined
			? html
			: markdown
				? renderMarkdown(markdown, { baseDir: worktree })
				: ''
	);
</script>

<div
	class="ws-md {klass}"
	use:workspaceMarkdown={{ machine, worktree, onFileClick }}
>
	<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML and sanitizes URLs -->
	{@html rendered}
</div>
