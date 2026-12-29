<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		contextMenuTarget,
		selectedText,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import {
		computeFileHunks,
		parseUnifiedDiff,
		renderDiffLineHtml,
		type ComputedDiff
	} from '$lib/workspace/diff';
	import { formatFileAnchor, formatFileBytes } from '$lib/workspace/fs';
	import { highlightLine } from '$lib/workspace/highlight';
	import { MAX_DOWNLOAD_BYTES, codeViewMenu } from '$lib/workspace/inspectorContextMenus';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { FsResponse, GitDiffResponse } from '$lib/workspace/types';
	import Icons from '../../shell/Icons.svelte';

	let {
		machine,
		data,
		mode = 'code',
		wrap = true,
		startLine,
		endLine,
		scrollNonce = 0,
		onDownload,
		onToggleWordWrap,
		onCopyContents
	}: {
		machine: string;
		data: FsResponse;
		mode?: 'code' | 'diff';
		wrap?: boolean;
		startLine?: number;
		endLine?: number;
		scrollNonce?: number;
		onDownload?: () => void;
		/** Turns `wrap` on or off. */
		onToggleWordWrap?: () => void;
		/** Copies the file's text. Absent for a file whose text cannot be copied. */
		onCopyContents?: () => void;
	} = $props();

	let scrollerEl = $state<HTMLDivElement | null>(null);
	let selStart = $state<number | null>(null);
	let selEnd = $state<number | null>(null);
	let anchorDismissed = $state(false);

	let diffLoading = $state(false);
	let diffError = $state<string | null>(null);
	let diffData = $state<GitDiffResponse | null>(null);

	const rawLines = $derived.by(() => {
		const text = (data.content ?? '').replace(/\r\n/g, '\n');
		if (!text) return [] as string[];
		const arr = text.split('\n');
		if (arr.length > 1 && arr[arr.length - 1] === '') {
			arr.pop();
		}
		return arr;
	});

	const highlightedLines = $derived.by(() => {
		const pathHint = data.name || data.path;
		return rawLines.map((line) => highlightLine(line, pathHint));
	});

	const activeRange = $derived.by<{ start: number; end: number } | null>(() => {
		if (selStart !== null) {
			const a = selStart;
			const b = selEnd ?? selStart;
			return { start: Math.min(a, b), end: Math.max(a, b) };
		}
		if (!anchorDismissed && startLine && startLine > 0) {
			const b = endLine && endLine >= startLine ? endLine : startLine;
			return { start: startLine, end: b };
		}
		return null;
	});

	const activeRangeLabel = $derived.by(() => {
		if (!activeRange) return '';
		return activeRange.end > activeRange.start
			? `L${activeRange.start}–L${activeRange.end}`
			: `L${activeRange.start}`;
	});

	const computedDiff = $derived.by<ComputedDiff | null>(() => {
		if (!diffData || diffData.binary) return null;
		if (diffData.old_content || diffData.new_content) {
			return computeFileHunks(diffData.old_content, diffData.new_content, {
				context: 3,
				filePath: data.name || data.path
			});
		}
		if (diffData.unified) {
			return parseUnifiedDiff(diffData.unified);
		}
		return { hunks: [], additions: 0, deletions: 0 };
	});

	// Reset user line selection when switching to a different file path.
	let lastPath = '';
	$effect(() => {
		const path = data.path;
		if (path === lastPath) return;
		lastPath = path;
		selStart = null;
		selEnd = null;
		anchorDismissed = false;
	});

	// Re-show anchor selection bar whenever a fresh #L jump arrives.
	let lastAnchorKey = '';
	$effect(() => {
		const key = `${data.path}\0${startLine ?? ''}\0${endLine ?? ''}\0${scrollNonce}`;
		if (key === lastAnchorKey) return;
		lastAnchorKey = key;
		if (startLine && startLine > 0) {
			selStart = null;
			selEnd = null;
			anchorDismissed = false;
		}
	});

	// Scroll to requested line anchor when opening or jumping.
	$effect(() => {
		const targetLine = startLine;
		const _nonce = scrollNonce;
		const curMode = mode;
		const el = scrollerEl;
		void _nonce;
		if (curMode !== 'code' || !targetLine || targetLine <= 0 || !el) return;
		requestAnimationFrame(() => {
			const row = el.querySelector<HTMLElement>(`[data-ln="${targetLine}"]`);
			row?.scrollIntoView({ block: 'center', behavior: 'smooth' });
		});
	});

	// Load git diff when switched into inline Diff mode.
	let lastDiffTarget = '';
	$effect(() => {
		if (mode !== 'diff') return;
		const m = machine;
		const wt = data.git_worktree;
		const rel = data.git_rel_path;
		const _etag = data.etag;
		void _etag;
		if (!m || !rel) {
			lastDiffTarget = '';
			diffData = null;
			diffError = 'No git diff available for this file.';
			return;
		}
		const targetKey = `${m}\0${wt ?? ''}\0${rel}`;
		const sameTarget = targetKey === lastDiffTarget && untrack(() => Boolean(diffData));
		lastDiffTarget = targetKey;
		const controller = new AbortController();
		if (!sameTarget) {
			diffLoading = true;
			diffError = null;
		}
		api
			.getGitDiff(m, { worktree: wt, path: rel }, controller.signal)
			.then((res) => {
				if (controller.signal.aborted) return;
				diffData = res;
				diffError = null;
			})
			.catch((err) => {
				if (controller.signal.aborted) return;
				diffData = null;
				diffError = err instanceof Error ? err.message : 'Could not load git diff.';
			})
			.finally(() => {
				if (!controller.signal.aborted) {
					diffLoading = false;
				}
			});
		return () => controller.abort();
	});

	function handleLineClick(ln: number, e: MouseEvent): void {
		anchorDismissed = false;
		if (e.shiftKey && untrack(() => selStart) !== null) {
			selEnd = ln;
		} else if (selStart === ln && (selEnd === null || selEnd === ln)) {
			selStart = null;
			selEnd = null;
			anchorDismissed = true;
		} else {
			selStart = ln;
			selEnd = null;
		}
	}

	function copyAnchor(start: number, end?: number): void {
		const target = formatFileAnchor(data.display_path || data.path, start, end);
		if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(target).then(() => {
				toast(`Copied ${target}`);
			});
		}
	}

	function copySelectedAnchor(): void {
		if (!activeRange) return;
		copyAnchor(activeRange.start, activeRange.end > activeRange.start ? activeRange.end : undefined);
	}

	function quoteLines(start: number, end?: number): void {
		workspaceStore.quoteFileLinesToComposer(data.display_path || data.path, start, end);
		toast('Added line reference to composer');
	}

	function quoteSelection(): void {
		if (!activeRange) return;
		quoteLines(activeRange.start, activeRange.end > activeRange.start ? activeRange.end : undefined);
	}

	function clearSelection(): void {
		selStart = null;
		selEnd = null;
		anchorDismissed = true;
	}

	/** The rows are `{@html}`: one menu on the table finds the line under the pointer. */
	function codeMenu(event: MouseEvent, table: Element): ContextMenuInput[] | null {
		const at = event.target instanceof Element ? event.target.closest('[data-ln]') : null;
		const line = Number(at?.getAttribute('data-ln')) || null;
		return codeViewMenu(
			{ mode, selection: selectedText(table), line, range: activeRange, wrap },
			{
				quote: quoteLines,
				copyReference: copyAnchor,
				clearSelection,
				toggleWrap: onToggleWordWrap,
				copyFile: onCopyContents,
				download: mode === 'code' && data.size_bytes <= MAX_DOWNLOAD_BYTES ? onDownload : undefined
			}
		);
	}
</script>

<div class="fcv-root">
	{#if data.truncated && mode === 'code'}
		<div class="fcv-notice" role="status">
			<span class="fcv-notice-text">
				Showing first 1 MB of {formatFileBytes(data.size_bytes)}.
			</span>
			{#if onDownload && data.size_bytes <= 50 * 1024 * 1024}
				<button type="button" class="fcv-notice-btn ws-interactive" onclick={onDownload}>
					<Icons name="download" size={12} />
					<span>Download full file</span>
				</button>
			{/if}
		</div>
	{/if}

	{#if mode === 'code' && activeRange}
		<div class="fcv-sel-bar" role="toolbar" aria-label="Selected lines actions">
			<span class="fcv-sel-pill">
				<span class="fcv-sel-dot" aria-hidden="true"></span>
				<span class="fcv-sel-range ws-mono ws-tabular">{activeRangeLabel}</span>
			</span>
			<div class="fcv-sel-actions">
				<button
					type="button"
					class="fcv-action-btn fcv-action-btn--primary ws-interactive"
					aria-label={`Quote ${activeRangeLabel}`}
					onclick={quoteSelection}
				>
					<Icons name="message" size={12} />
					<span>Quote<span class="fcv-quote-range"> {activeRangeLabel}</span></span>
				</button>
				<button
					type="button"
					class="fcv-action-btn ws-interactive"
					onclick={copySelectedAnchor}
				>
					<Icons name="copy" size={12} />
					<span>Copy ref</span>
				</button>
				<button
					type="button"
					class="fcv-action-close ws-interactive"
					aria-label="Clear line selection"
					title="Clear selection"
					onclick={clearSelection}
				>
					<Icons name="x" size={12} />
				</button>
			</div>
		</div>
	{/if}

	{#if mode === 'diff'}
		<div class="fcv-scroll ws-scroll">
			{#if diffLoading}
				<div class="fcv-state">
					<span class="ws-text-shimmer">Loading diff…</span>
				</div>
			{:else if diffError}
				<div class="fcv-state fcv-state--err">{diffError}</div>
			{:else if diffData?.binary}
				<div class="fcv-state">Binary file changed. Diff view is unavailable.</div>
			{:else if !computedDiff || computedDiff.hunks.length === 0}
				<div class="fcv-state">No unstaged or working-tree diff hunks for this file.</div>
			{:else}
				<div class="fcv-diff-summary">
					<span class="ws-mono ws-tabular fcv-diff-stat">
						<span class="fcv-stat-add">+{computedDiff.additions}</span>
						<span class="fcv-stat-sep">/</span>
						<span class="fcv-stat-del">-{computedDiff.deletions}</span>
					</span>
					<span class="fcv-diff-rel ws-mono">{data.git_rel_path || data.name}</span>
				</div>
				<div
					class="fcv-diff-table ws-diff-code"
					class:is-wrap={wrap}
					use:contextMenuTarget={{ label: 'Code actions', build: codeMenu }}
				>
					{#each computedDiff.hunks as hunk, hIdx (hunk.header + hIdx)}
						<div class="fcv-hunk-head ws-mono">{hunk.header}</div>
						{#each hunk.lines as line, lIdx (lIdx)}
							<div
								class="fcv-diff-row"
								class:ws-diff-line-add={line.kind === 'add'}
								class:ws-diff-line-del={line.kind === 'del'}
							>
								<span class="fcv-diff-ln fcv-diff-ln--old ws-tabular">{line.oldLine ?? ''}</span>
								<span class="fcv-diff-ln fcv-diff-ln--new ws-tabular">{line.newLine ?? ''}</span>
								<span class="fcv-diff-ln fcv-diff-ln--mob ws-tabular">
									{line.kind === 'del' ? (line.oldLine ?? '') : (line.newLine ?? '')}
								</span>
								<span class="fcv-diff-sig" aria-hidden="true">
									{line.kind === 'add' ? '+' : line.kind === 'del' ? '−' : ' '}
								</span>
								<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderDiffLineHtml escapes all text -->
								<span class="fcv-diff-code">{@html renderDiffLineHtml(line, data.name || data.path)}</span>
							</div>
						{/each}
					{/each}
				</div>
			{/if}
		</div>
	{:else}
		<div class="fcv-scroll ws-scroll" bind:this={scrollerEl}>
			{#if rawLines.length === 0}
				<div class="fcv-state">Empty file</div>
			{:else}
				<div
					class="fcv-code-table ws-diff-code"
					class:is-wrap={wrap}
					role="region"
					aria-label={data.name}
					use:contextMenuTarget={{ label: 'Code actions', build: codeMenu }}
				>
					{#each highlightedLines as html, idx (idx)}
						{@const ln = idx + 1}
						{@const isSelected = Boolean(
							activeRange && ln >= activeRange.start && ln <= activeRange.end
						)}
						<div class="fcv-row" class:is-selected={isSelected} data-ln={ln}>
							<button
								type="button"
								class="fcv-ln ws-tabular"
								aria-label={`Line ${ln}`}
								aria-pressed={isSelected}
								title="Click to select line · Shift+click for range"
								onclick={(e) => handleLineClick(ln, e)}
							>
								{ln}
							</button>
							<!-- eslint-disable-next-line svelte/no-at-html-tags -- highlightLine escapes all source text -->
							<span class="fcv-line">{@html html || ' '}</span>
						</div>
					{/each}
				</div>
			{/if}
		</div>
	{/if}
</div>

<style>
	.fcv-root {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}

	.fcv-notice {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 7px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-muted);
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
		flex: none;
	}

	.fcv-notice-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	/* Quiet inline sticky selection action strip */
	.fcv-sel-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 12px 6px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: color-mix(in srgb, var(--hk-accent) 5%, var(--ws-canvas-bg));
		flex: none;
		min-width: 0;
	}

	.fcv-sel-pill {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.fcv-sel-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--hk-accent);
		flex: none;
	}

	.fcv-sel-range {
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.fcv-sel-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.fcv-action-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.fcv-action-btn--primary {
		border-color: transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	.fcv-action-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.fcv-scroll {
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow: auto;
		overscroll-behavior: contain;
	}

	.fcv-code-table {
		display: flex;
		flex-direction: column;
		min-width: max-content;
		width: 100%;
		padding: 10px 0 40px;
		font-size: 12.5px;
		line-height: 20px;
	}

	.fcv-code-table.is-wrap {
		min-width: 0;
		width: 100%;
	}

	.fcv-row {
		display: grid;
		grid-template-columns: 48px minmax(0, 1fr);
		align-items: stretch;
	}

	/* Paint the 2px blue left accent on the full-height outer row so wrapped lines stay continuous */
	.fcv-row.is-selected {
		background: color-mix(in srgb, var(--hk-accent) 9%, transparent);
		box-shadow: inset 2px 0 0 var(--hk-accent);
	}

	.fcv-ln {
		display: block;
		width: 100%;
		padding: 0 12px 0 10px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font-family: var(--hk-font-mono);
		font-size: 11.5px;
		line-height: 20px;
		text-align: right;
		align-self: start;
		user-select: none;
		cursor: pointer;
		white-space: nowrap;
	}

	@media (hover: hover) and (pointer: fine) {
		.fcv-notice-btn:hover {
			border-color: var(--ws-border-hover);
		}
		.fcv-action-btn:hover {
			background: var(--ws-hover-canvas);
			border-color: var(--ws-border-strong);
		}
		.fcv-action-btn--primary:hover {
			background: var(--ws-invert-bg);
			opacity: 0.9;
		}
		.fcv-action-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.fcv-ln:hover {
			color: var(--ws-ink);
		}
	}

	.fcv-row.is-selected .fcv-ln {
		color: var(--hk-accent);
		font-weight: 500;
	}

	.fcv-line {
		display: block;
		min-width: 0;
		padding: 0 16px 0 4px;
		white-space: pre;
		tab-size: 4;
	}

	.fcv-code-table.is-wrap .fcv-line {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	/* Inline Diff Mode */
	.fcv-diff-summary {
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 8px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
	}

	.fcv-diff-stat {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		font-weight: 600;
	}

	.fcv-stat-add {
		color: var(--ws-diff-add-ink);
	}

	.fcv-stat-sep {
		color: var(--ws-ink-3);
	}

	.fcv-stat-del {
		color: var(--ws-diff-del-ink);
	}

	.fcv-diff-rel {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
	}

	.fcv-diff-table {
		display: flex;
		flex-direction: column;
		padding-bottom: 32px;
		font-size: 12.5px;
		line-height: 20px;
	}

	.fcv-hunk-head {
		padding: 5px 14px;
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-3);
		font-size: 11.5px;
	}
	.fcv-hunk-head:first-child {
		border-top: 0;
	}

	.fcv-diff-row {
		display: grid;
		grid-template-columns: 42px 42px 18px minmax(0, 1fr);
		align-items: stretch;
		padding-right: 14px;
	}

	/* Allowed blue-tinted wash on Diff additions (strictly zero green) */
	.fcv-diff-row.ws-diff-line-add {
		background: color-mix(in srgb, var(--hk-accent) 6%, transparent);
		box-shadow: inset 2px 0 0 var(--hk-accent);
	}

	.fcv-diff-row.ws-diff-line-add .fcv-diff-sig {
		color: var(--hk-accent);
		font-weight: 600;
	}

	.fcv-diff-row.ws-diff-line-add :global(.ws-diff-word-add) {
		background: color-mix(in srgb, var(--hk-accent) 14%, transparent);
	}

	.fcv-diff-row.ws-diff-line-del {
		box-shadow: inset 2px 0 0 color-mix(in srgb, var(--hk-err) 65%, transparent);
	}

	.fcv-diff-row.ws-diff-line-del .fcv-diff-sig {
		color: var(--hk-err);
		font-weight: 600;
	}

	.fcv-diff-ln {
		padding: 0 8px 0 4px;
		text-align: right;
		font-family: var(--hk-font-mono);
		font-size: 11px;
		color: var(--ws-ink-3);
		user-select: none;
	}

	.fcv-diff-ln--mob {
		display: none;
	}

	.fcv-diff-sig {
		text-align: center;
		font-family: var(--hk-font-mono);
		color: var(--ws-ink-3);
		user-select: none;
	}

	.fcv-diff-code {
		white-space: pre;
		overflow-x: visible;
		tab-size: 4;
	}

	.fcv-diff-table.is-wrap .fcv-diff-code {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	.fcv-state {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 8px;
		padding: 40px 20px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
	}

	.fcv-state--err {
		color: var(--hk-err);
	}

	@media (max-width: 767.98px) {
		.fcv-sel-bar {
			padding: 6px 10px;
		}
		.fcv-row {
			grid-template-columns: 40px minmax(0, 1fr);
		}
		.fcv-ln {
			padding: 0 8px 0 6px;
		}
	}

	@media (max-width: 639.98px) {
		.fcv-action-btn,
		.fcv-action-close {
			position: relative;
			height: 30px;
		}
		.fcv-action-btn::after,
		.fcv-action-close::after {
			content: '';
			position: absolute;
			inset: -7px 0;
		}
		.fcv-action-close {
			width: 30px;
		}
	}

	@media (max-width: 480px) {
		.fcv-quote-range {
			display: none;
		}
		.fcv-line,
		.fcv-diff-code {
			tab-size: 2;
		}
		.fcv-diff-row {
			grid-template-columns: 36px 14px minmax(0, 1fr);
			padding-right: 10px;
		}
		.fcv-diff-ln--old,
		.fcv-diff-ln--new {
			display: none;
		}
		.fcv-diff-ln--mob {
			display: block;
			padding: 0 6px 0 4px;
		}
	}
</style>
