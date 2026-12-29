<!--
  Changes & commit diff pane beside a goal's page (Direction 3 — Gutter-Stripe
  Accordion Diffs):
  - Parses unified diffs into structured per-file hunks with syntax-highlighted
    calm code ink (`var(--ws-syn-text)` + `.hljs-*`) and intra-line `<mark>`
    word-diff highlights.
  - Replaces saturated full-row color slabs with ultra-quiet 4.5% washes and a
    crisp 2px left gutter accent stripe, tabular line numbers, clickable file
    navigation, collapsible per-file accordion cards, and Unified | Split + Wrap
    controls in GoalHead.
-->
<script lang="ts">
	import { SvelteSet } from 'svelte/reactivity';
	import {
		contextMenuTarget,
		selectedText,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import {
		formatDiffDirPrefix,
		parseMultiFileUnifiedDiff,
		parseUnifiedDiff,
		renderDiffLineHtml,
		splitDiffPath,
		toSplitRows,
		type DiffHunk,
		type DiffLine,
		type MultiFileDiffSection
	} from '$lib/workspace/diff';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { shortAge, type CommitProof } from '$lib/workspace/goals';
	import { commitDiffMenu, commitFileMenu } from '$lib/workspace/inspectorContextMenus';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import GoalHead, { type GoalDiffViewMode } from './GoalHead.svelte';

	let {
		sha,
		all = false,
		goalKey,
		nowMs,
		load,
		isMobile = false,
		fullWidth = false,
		onToggleFullWidth,
		onClose,
		onOpenThread
	}: {
		sha: string;
		/** All a goal changed, not one commit. */
		all?: boolean;
		/** Optional composite identity key (machine:goalLead:worktree) for switching goals with equal revision. */
		goalKey?: string;
		nowMs: number;
		load: () => Promise<CommitProof>;
		isMobile?: boolean;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
		/** The thread behind the commit, for when the machine cannot show it. */
		onOpenThread?: () => void;
	} = $props();

	interface DiffFileEntry {
		path: string;
		oldPath?: string;
		additions: number;
		deletions: number;
		binary: boolean;
		hunks: DiffHunk[];
	}

	const MOBILE_DIFF_OPTIONS: readonly SegmentedOption<GoalDiffViewMode>[] = [
		{ value: 'unified', label: 'Unified' },
		{ value: 'split', label: 'Split' }
	];

	let commit = $state<CommitProof | undefined>(undefined);
	let error = $state('');
	let loading = $state(false);
	let refreshNonce = $state(0);
	let diffMode = $state<GoalDiffViewMode>('unified');
	let wrapLines = $state(true);
	let collapsedPaths = new SvelteSet<string>();
	let scrollContainerEl = $state<HTMLDivElement | null>(null);
	let short = $derived(sha.slice(0, 7));

	function refresh(): void {
		refreshNonce += 1;
	}

	$effect(() => {
		const compositeKey = `${sha}|${all ? 'all' : 'commit'}|${goalKey ?? ''}|${refreshNonce}`;
		const loader = load;
		void compositeKey;
		commit = undefined;
		error = '';
		loading = true;
		collapsedPaths.clear();
		let live = true;
		loader().then(
			(c) => {
				if (live) {
					commit = c;
					loading = false;
				}
			},
			(err) => {
				if (live) {
					error = formatWorkspaceError(
						err,
						all ? 'This machine could not show the changes.' : `This machine could not show commit ${sha.slice(0, 7)}.`
					);
					loading = false;
				}
			}
		);
		return () => {
			live = false;
		};
	});

	function fallbackParseChunk(chunk: string): MultiFileDiffSection | null {
		const rawLines = chunk.replace(/\r\n/g, '\n').split('\n');
		let path = '';
		let oldPath: string | undefined;
		const hunks: DiffHunk[] = [];
		let current: DiffHunk | null = null;
		let oldNo = 1;
		let newNo = 1;
		let additions = 0;
		let deletions = 0;

		for (const raw of rawLines) {
			if (raw.startsWith('diff --git ')) {
				const m = /^diff --git a\/(.+?) b\/(.+)$/.exec(raw);
				if (m) {
					oldPath = m[1] !== m[2] ? m[1] : undefined;
					path = m[2];
				}
				continue;
			}
			if (!current) {
				if (raw.startsWith('+++ b/')) path = raw.slice(6).trim();
				else if (raw.startsWith('--- a/') && !oldPath) {
					const cand = raw.slice(6).trim();
					if (path && cand !== path) oldPath = cand;
				}
			}
			const hunkMatch = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/.exec(raw);
			if (hunkMatch) {
				oldNo = Number(hunkMatch[1]);
				const oldCount = hunkMatch[2] !== undefined ? Number(hunkMatch[2]) : 1;
				newNo = Number(hunkMatch[3]);
				const newCount = hunkMatch[4] !== undefined ? Number(hunkMatch[4]) : 1;
				current = {
					header: `@@ -${oldNo},${oldCount} +${newNo},${newCount} @@`,
					oldStart: oldNo,
					oldLines: oldCount,
					newStart: newNo,
					newLines: newCount,
					lines: []
				};
				hunks.push(current);
				continue;
			}
			if (!current || raw.startsWith('\\')) continue;
			if (raw === '' && raw === rawLines[rawLines.length - 1]) continue;

			const prefix = raw[0];
			const content = raw.slice(1);
			let line: DiffLine;
			if (prefix === '+') {
				line = { kind: 'add', oldLine: null, newLine: newNo, content };
				newNo += 1;
				additions += 1;
			} else if (prefix === '-') {
				line = { kind: 'del', oldLine: oldNo, newLine: null, content };
				oldNo += 1;
				deletions += 1;
			} else {
				line = { kind: 'context', oldLine: oldNo, newLine: newNo, content: prefix === ' ' ? content : raw };
				oldNo += 1;
				newNo += 1;
			}
			current.lines.push(line);
		}

		if (!path && hunks.length === 0) return null;
		return {
			path: path || 'changes',
			...(oldPath && oldPath !== path ? { oldPath } : {}),
			hunks,
			additions,
			deletions
		};
	}

	function safeParseMultiFile(patchText: string): MultiFileDiffSection[] {
		if (!patchText?.trim()) return [];
		try {
			return parseMultiFileUnifiedDiff(patchText);
		} catch {
			const norm = patchText.replace(/\r\n/g, '\n');
			const parts = norm.startsWith('diff --git ')
				? norm.split(/\n(?=diff --git )/)
				: [norm];
			const out: MultiFileDiffSection[] = [];
			for (const chunk of parts) {
				try {
					const parsed = parseMultiFileUnifiedDiff(chunk);
					out.push(...parsed);
				} catch {
					const fb = fallbackParseChunk(chunk);
					if (fb) out.push(fb);
				}
			}
			return out;
		}
	}

	function safeParseSingle(patchText: string): DiffHunk[] {
		if (!patchText?.trim()) return [];
		try {
			return parseUnifiedDiff(patchText).hunks;
		} catch {
			return fallbackParseChunk(patchText)?.hunks ?? [];
		}
	}

	let fileEntries = $derived.by((): DiffFileEntry[] => {
		if (!commit) return [];
		const sections = safeParseMultiFile(commit.patch);
		const byPath = new Map(sections.map((s) => [s.path, s]));
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside derived
		const used = new Set<string>();
		const out: DiffFileEntry[] = [];

		for (const f of commit.files) {
			const sec = byPath.get(f.path);
			if (sec) used.add(sec.path);
			out.push({
				path: f.path,
				oldPath: sec?.oldPath,
				additions: f.additions,
				deletions: f.deletions,
				binary: Boolean(f.binary),
				hunks: sec?.hunks ?? []
			});
		}

		for (const sec of sections) {
			if (used.has(sec.path)) continue;
			out.push({
				path: sec.path,
				oldPath: sec.oldPath,
				additions: sec.additions,
				deletions: sec.deletions,
				binary: false,
				hunks: sec.hunks
			});
		}

		// Fallback for single-file patches without diff --git headers
		if (out.length === 1 && out[0].hunks.length === 0 && !out[0].binary && commit.patch.trim()) {
			const hunks = safeParseSingle(commit.patch);
			if (hunks.length > 0) {
				out[0] = { ...out[0], hunks };
			}
		} else if (out.length === 0 && commit.patch.trim()) {
			const hunks = safeParseSingle(commit.patch);
			if (hunks.length > 0) {
				out.push({
					path: 'changes',
					additions: commit.additions,
					deletions: commit.deletions,
					binary: false,
					hunks
				});
			}
		}

		return out;
	});

	let hasDiffLines = $derived(fileEntries.some((f) => f.hunks.length > 0));
	let allCollapsed = $derived(
		fileEntries.length > 0 && fileEntries.every((f) => collapsedPaths.has(f.path))
	);

	function isCollapsed(path: string): boolean {
		return collapsedPaths.has(path);
	}

	function toggleFile(path: string): void {
		if (collapsedPaths.has(path)) collapsedPaths.delete(path);
		else collapsedPaths.add(path);
	}

	function toggleAllFiles(): void {
		if (allCollapsed) {
			collapsedPaths.clear();
		} else {
			for (const f of fileEntries) collapsedPaths.add(f.path);
		}
	}

	function fileDomId(idx: number): string {
		return `gc-file-card-${idx}`;
	}

	function jumpToFile(path: string, idx: number): void {
		collapsedPaths.delete(path);
		const el = scrollContainerEl?.querySelector<HTMLElement>(`#${fileDomId(idx)}`);
		el?.scrollIntoView({ behavior: 'smooth', block: 'start' });
	}

	function fileMenu(path: string): ContextMenuInput[] {
		return commitFileMenu(
			{
				path,
				collapsed: isCollapsed(path),
				fileCount: fileEntries.length,
				allCollapsed
			},
			{ toggle: () => toggleFile(path), toggleAll: toggleAllFiles }
		);
	}

	/** The lines are `{@html}`: one menu on the card body. */
	function diffMenu(_event: MouseEvent, body: Element): ContextMenuInput[] {
		return commitDiffMenu(
			{ selection: selectedText(body), wrap: wrapLines, layout: diffMode },
			{
				toggleWrap: () => {
					wrapLines = !wrapLines;
				},
				setLayout: (layout) => {
					diffMode = layout;
				}
			}
		);
	}
</script>

<section class="gc" aria-label={all ? 'All changes' : `Commit ${short}`} data-testid="goal-commit">
	{#if !isMobile}
		<GoalHead
			title={all ? 'All changes' : commit?.subject || `Commit ${short}`}
			diffMode={hasDiffLines ? diffMode : undefined}
			onDiffModeChange={hasDiffLines ? (m) => (diffMode = m) : undefined}
			wrapLines={hasDiffLines ? wrapLines : undefined}
			onToggleWrap={hasDiffLines ? () => (wrapLines = !wrapLines) : undefined}
			{fullWidth}
			refreshing={loading}
			onRefresh={all ? refresh : undefined}
			{onToggleFullWidth}
			{onClose}
		/>
	{/if}
	<div class="gc-scroll ws-scroll" bind:this={scrollContainerEl}>
		{#if error}
			<div class="gc-pad">
				<p class="gc-note">{error}</p>
				<div class="gc-actions">
					{#if all}
						<button type="button" class="gc-btn ws-btn-sm ws-interactive" onclick={refresh}>Try again</button>
					{/if}
					{#if onOpenThread}
						<button type="button" class="gc-btn ws-btn-sm ws-interactive" onclick={onOpenThread}>Open its thread</button>
					{/if}
				</div>
			</div>
		{:else if !commit}
			<p class="gc-pad gc-note" aria-live="polite"><span class="ws-text-shimmer">Reading the changes…</span></p>
		{:else if all && fileEntries.length === 0}
			<div class="gc-pad">
				<p class="gc-note">Nothing is committed yet.</p>
				<div class="gc-actions">
					<button type="button" class="gc-btn ws-btn-sm ws-interactive" onclick={refresh}>Refresh</button>
				</div>
			</div>
		{:else}
			<div class="gc-top">
				{#if isMobile && !all}<h3 class="gc-subject">{commit.subject}</h3>{/if}
				<div class="gc-meta-row">
					<p class="gc-meta ws-tabular">
						{#if !all}<span class="gc-sha">{short}</span>{/if}
						{#if commit.author_time}
							<time datetime={commit.author_time}>{shortAge(commit.author_time, nowMs)}</time>
						{/if}
						<span class="gc-file-total">
							{fileEntries.length} {fileEntries.length === 1 ? 'file' : 'files'}
						</span>
						<span class="gc-add">+{commit.additions}</span>
						<span class="gc-del">-{commit.deletions}</span>
					</p>
					<div class="gc-meta-actions">
						{#if isMobile && hasDiffLines}
							<SegmentedControl
								options={MOBILE_DIFF_OPTIONS}
								value={diffMode}
								ariaLabel="Diff layout"
								size="sm"
								onchange={(m) => (diffMode = m)}
							/>
							<button
								type="button"
								class="gc-ghost-btn ws-interactive"
								class:is-on={wrapLines}
								aria-pressed={wrapLines}
								onclick={() => (wrapLines = !wrapLines)}
							>
								Wrap
							</button>
						{/if}
						{#if fileEntries.length > 1}
							<button
								type="button"
								class="gc-ghost-btn ws-interactive"
								data-testid="goal-diff-toggle-all"
								onclick={toggleAllFiles}
							>
								{allCollapsed ? 'Expand all' : 'Collapse all'}
							</button>
						{/if}
						{#if isMobile && all}
							<button type="button" class="gc-ghost-btn ws-interactive" onclick={refresh}>Refresh</button>
						{/if}
					</div>
				</div>

				{#if fileEntries.length > 1}
					<ul class="gc-files" aria-label="Files changed">
						{#each fileEntries as f, idx (f.path)}
							{@const parts = splitDiffPath(f.path)}
							<li class="gc-file-item">
								<button
									type="button"
									class="gc-file-jump ws-interactive"
									title={f.path}
									data-testid="goal-diff-file-jump"
									use:contextMenuTarget={{ label: 'File actions', build: () => fileMenu(f.path) }}
									onclick={() => jumpToFile(f.path, idx)}
								>
									<span class="gc-path">
										{#if parts.dir}
											<span class="gc-path-dir">{formatDiffDirPrefix(parts.dir, 30)}</span>
										{/if}
										<span class="gc-path-name">{parts.name}</span>
									</span>
									{#if f.binary}
										<span class="gc-count">binary</span>
									{:else}
										<span class="gc-count ws-tabular">
											<span class="gc-add">+{f.additions}</span>
											<span class="gc-del">-{f.deletions}</span>
										</span>
									{/if}
								</button>
							</li>
						{/each}
					</ul>
				{/if}
			</div>

			{#if fileEntries.length > 0}
				<div class="gc-cards">
					{#each fileEntries as entry, idx (entry.path)}
						{@const parts = splitDiffPath(entry.path)}
						{@const collapsed = isCollapsed(entry.path)}
						<article class="gc-card" id={fileDomId(idx)} data-testid="goal-diff-file-card">
							<button
								type="button"
								class="gc-card-head ws-interactive"
								aria-expanded={!collapsed}
								data-testid="goal-diff-file-toggle"
								use:contextMenuTarget={{ label: 'File actions', build: () => fileMenu(entry.path) }}
								onclick={() => toggleFile(entry.path)}
							>
								<span class="gc-card-chev" class:is-collapsed={collapsed} aria-hidden="true">
									<Icons name="chevron-down" size={12} />
								</span>
								<span class="gc-card-path" title={entry.oldPath ? `${entry.oldPath} → ${entry.path}` : entry.path}>
									{#if parts.dir}
										<span class="gc-path-dir">{formatDiffDirPrefix(parts.dir, 36)}</span>
									{/if}
									<span class="gc-card-filename">{parts.name}</span>
									{#if entry.oldPath}
										<span class="gc-card-rename">← {entry.oldPath}</span>
									{/if}
								</span>
								{#if entry.binary}
									<span class="gc-count">binary</span>
								{:else}
									<span class="gc-count ws-tabular">
										<span class="gc-add">+{entry.additions}</span>
										<span class="gc-del">-{entry.deletions}</span>
									</span>
								{/if}
							</button>

							{#if !collapsed}
								{#if entry.binary}
									<p class="gc-card-empty">Binary file changed.</p>
								{:else if entry.hunks.length === 0}
									<p class="gc-card-empty">No line changes in this patch.</p>
								{:else}
									<div
										class="gc-card-body ws-diff-code"
										class:is-wrap={wrapLines}
										use:contextMenuTarget={{ label: 'Diff actions', build: diffMenu }}
									>
										{#each entry.hunks as hunk (hunk.header)}
											<div class="gc-hunk ws-mono">{hunk.header}</div>

											{#if diffMode === 'unified'}
												<div class="gc-u-table">
													{#each hunk.lines as line, lineIdx (`${hunk.header}:${lineIdx}`)}
														<div
															class="gc-u-row"
															class:is-add={line.kind === 'add'}
															class:is-del={line.kind === 'del'}
														>
															<span class="gc-ln ws-tabular">{line.oldLine ?? ''}</span>
															<span class="gc-ln gc-ln--right ws-tabular">{line.newLine ?? ''}</span>
															<span
																class="gc-sign"
																class:is-add={line.kind === 'add'}
																class:is-del={line.kind === 'del'}
															>
																{line.kind === 'add' ? '+' : line.kind === 'del' ? '-' : ' '}
															</span>
															<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
															<span class="gc-code">{@html renderDiffLineHtml(line, entry.path) || ' '}</span>
															<!-- eslint-enable svelte/no-at-html-tags -->
														</div>
													{/each}
												</div>
											{:else}
												{@const splitRows = toSplitRows(hunk)}
												<div class="gc-s-table">
													{#each splitRows as pair, rowIdx (`${hunk.header}:s:${rowIdx}`)}
														<div class="gc-s-row">
															<div
																class="gc-s-half"
																class:is-del={pair.left?.kind === 'del'}
																class:is-empty={!pair.left}
															>
																<span class="gc-ln gc-ln--right ws-tabular">
																	{pair.left?.oldLine ?? ''}
																</span>
																<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
																<span class="gc-code">
																	{#if pair.left}{@html renderDiffLineHtml(pair.left, entry.path) || ' '}{/if}
																</span>
																<!-- eslint-enable svelte/no-at-html-tags -->
															</div>
															<div
																class="gc-s-half gc-s-half--right"
																class:is-add={pair.right?.kind === 'add'}
																class:is-empty={!pair.right}
															>
																<span class="gc-ln gc-ln--right ws-tabular">
																	{pair.right?.newLine ?? ''}
																</span>
																<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
																<span class="gc-code">
																	{#if pair.right}{@html renderDiffLineHtml(pair.right, entry.path) || ' '}{/if}
																</span>
																<!-- eslint-enable svelte/no-at-html-tags -->
															</div>
														</div>
													{/each}
												</div>
											{/if}
										{/each}
									</div>
								{/if}
							{/if}
						</article>
					{/each}
				</div>
			{/if}

			{#if commit.truncated}
				<p class="gc-pad gc-note">
					{all ? 'There is more than this. The rest is not shown.' : 'The commit is longer than this. The rest is not shown.'}
				</p>
			{/if}
		{/if}
	</div>
</section>

<style>
	.gc {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		height: 100%;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}
	.gc-scroll {
		flex: 1 1 auto;
		min-height: 0;
		overflow: auto;
		overscroll-behavior: contain;
	}
	.gc-pad {
		padding: 14px 16px;
	}
	.gc-top {
		padding: 12px 16px 10px;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gc-note {
		margin: 0;
		color: var(--ws-ink-2);
		line-height: 20px;
	}
	.gc-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 10px;
	}
	.gc-btn {
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink);
	}
	.gc-subject {
		margin: 0 0 6px;
		font-size: var(--ws-text-base);
		font-weight: 600;
		line-height: 22px;
		overflow-wrap: anywhere;
	}
	.gc-meta-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}
	.gc-meta {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 4px 10px;
		margin: 0;
		font-size: var(--ws-text-xs);
		line-height: 18px;
		color: var(--ws-ink-3);
	}
	.gc-sha {
		padding: 1px 5px;
		border-radius: 4px;
		background: var(--ws-surface-subtle);
		font-family: var(--hk-font-mono);
		color: var(--ws-ink-2);
	}
	.gc-file-total {
		color: var(--ws-ink-2);
		font-weight: 500;
	}
	.gc-add {
		color: var(--ws-diff-add-ink);
		font-weight: 500;
	}
	.gc-del {
		color: var(--ws-diff-del-ink);
		font-weight: 500;
	}
	.gc-meta-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}
	.gc-ghost-btn {
		height: 24px;
		padding: 0 7px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.gc-ghost-btn.is-on {
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
	}

	/* ---- Clickable File Summary Bar */
	.gc-files {
		display: flex;
		flex-direction: column;
		gap: 1px;
		margin: 8px 0 0;
		padding: 0;
		list-style: none;
	}
	.gc-file-item {
		margin: 0;
		padding: 0;
	}
	.gc-file-jump {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		column-gap: 12px;
		align-items: center;
		width: calc(100% + 12px);
		margin: 0 -6px;
		padding: 4px 6px;
		border: 0;
		border-radius: var(--ws-radius-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		line-height: 18px;
		text-align: left;
		cursor: pointer;
	}
	.gc-path {
		display: inline-flex;
		align-items: baseline;
		min-width: 0;
		font-family: var(--hk-font-mono);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gc-path-dir {
		color: var(--ws-ink-3);
		flex: 0 1 auto;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gc-path-name {
		color: var(--ws-ink-2);
		font-weight: 500;
		flex: none;
	}
	.gc-count {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		white-space: nowrap;
		flex: none;
	}

	/* ---- Collapsible Per-File Accordion Cards */
	.gc-cards {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 12px 12px 24px;
	}
	.gc-card {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md, 10px);
		background: var(--ws-canvas-bg);
		overflow: hidden;
		scroll-margin-top: 12px;
	}
	.gc-card-head {
		display: flex;
		align-items: center;
		gap: 7px;
		width: 100%;
		min-height: 36px;
		padding: 6px 12px;
		border: 0;
		background: var(--ws-card-head-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		text-align: left;
		cursor: pointer;
		box-sizing: border-box;
	}
	.gc-card-head[aria-expanded='true'] {
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gc-card-chev {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		flex: none;
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gc-card-chev.is-collapsed {
		transform: rotate(-90deg);
	}
	.gc-card-path {
		display: flex;
		align-items: baseline;
		flex: 1 1 auto;
		min-width: 0;
		font-family: var(--hk-font-mono);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gc-card-filename {
		color: var(--ws-ink);
		font-weight: 600;
		flex: none;
	}
	.gc-card-rename {
		margin-left: 6px;
		color: var(--ws-ink-3);
		font-weight: 400;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.gc-card-empty {
		margin: 0;
		padding: 12px 14px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	/* ---- Gutter-Stripe Calm Syntax-Highlighted Diff Body */
	.gc-card-body {
		overflow-x: auto;
		tab-size: 4;
	}
	.gc-card-body.is-wrap {
		overflow-x: hidden;
	}
	.gc-card-body :global(.ws-diff-word-add) {
		background: var(--ws-diff-calm-add-word);
		color: inherit;
		border-radius: 2px;
		padding: 0 1px;
	}
	.gc-card-body :global(.ws-diff-word-del) {
		background: var(--ws-diff-calm-del-word);
		color: inherit;
		border-radius: 2px;
		padding: 0 1px;
	}

	.gc-hunk {
		padding: 3px 12px;
		background: var(--ws-diff-hunk-bg);
		border-top: 1px solid var(--ws-hairline);
		border-bottom: 1px solid var(--ws-hairline);
		font-size: 11px;
		line-height: 17px;
		color: var(--ws-ink-3);
		user-select: none;
	}
	.gc-card-body > .gc-hunk:first-child {
		border-top: 0;
	}

	/* ---- Unified Diff Rows */
	.gc-u-table {
		min-width: max-content;
		width: 100%;
	}
	.gc-card-body.is-wrap .gc-u-table {
		min-width: 0;
	}
	.gc-u-row {
		display: grid;
		grid-template-columns: 34px 34px 18px minmax(0, 1fr);
		align-items: stretch;
		min-height: 20px;
	}
	.gc-u-row.is-add {
		background: var(--ws-diff-calm-add-bg);
		box-shadow: inset 2px 0 0 var(--ws-diff-calm-add-stripe);
	}
	.gc-u-row.is-del {
		background: var(--ws-diff-calm-del-bg);
		box-shadow: inset 2px 0 0 var(--ws-diff-calm-del-stripe);
	}
	.gc-ln {
		padding: 1px 6px 1px 4px;
		text-align: right;
		font-size: 11px;
		line-height: 18px;
		color: var(--ws-ink-3);
		user-select: none;
		box-sizing: border-box;
	}
	.gc-ln--right {
		border-right: 1px solid var(--ws-hairline);
	}
	.gc-u-row.is-add .gc-ln,
	.gc-s-half.is-add .gc-ln {
		background: var(--ws-diff-calm-add-gutter);
		color: var(--ws-ink-2);
	}
	.gc-u-row.is-del .gc-ln,
	.gc-s-half.is-del .gc-ln {
		background: var(--ws-diff-calm-del-gutter);
		color: var(--ws-ink-2);
	}
	.gc-sign {
		padding: 1px 0;
		text-align: center;
		font-size: 11.5px;
		line-height: 18px;
		color: var(--ws-ink-3);
		user-select: none;
	}
	.gc-sign.is-add {
		color: var(--ws-diff-add-ink);
	}
	.gc-sign.is-del {
		color: var(--ws-diff-del-ink);
	}
	.gc-code {
		padding: 1px 12px 1px 6px;
		white-space: pre;
		line-height: 18px;
		color: var(--ws-syn-text);
	}
	.gc-card-body.is-wrap .gc-code {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	/* ---- Split Diff Rows */
	.gc-s-table {
		width: 100%;
		min-width: 520px;
	}
	.gc-card-body.is-wrap .gc-s-table {
		min-width: 0;
	}
	.gc-s-row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
		min-height: 20px;
	}
	.gc-s-half {
		display: grid;
		grid-template-columns: 34px minmax(0, 1fr);
		align-items: stretch;
		min-width: 0;
	}
	.gc-s-half--right {
		border-left: 1px solid var(--ws-hairline);
	}
	.gc-s-half.is-add {
		background: var(--ws-diff-calm-add-bg);
		box-shadow: inset 2px 0 0 var(--ws-diff-calm-add-stripe);
	}
	.gc-s-half.is-del {
		background: var(--ws-diff-calm-del-bg);
		box-shadow: inset 2px 0 0 var(--ws-diff-calm-del-stripe);
	}
	.gc-s-half.is-empty {
		background: var(--ws-surface-subtle);
		opacity: 0.42;
	}
	.gc-card-body:not(.is-wrap) .gc-s-half .gc-code {
		overflow-x: auto;
	}

	.gc-btn:focus-visible,
	.gc-ghost-btn:focus-visible,
	.gc-file-jump:focus-visible,
	.gc-card-head:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	@media (hover: hover) and (pointer: fine) {
		.gc-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
		}
		.gc-ghost-btn:hover,
		.gc-file-jump:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gc-file-jump:hover .gc-path-name {
			color: var(--ws-ink);
		}
		.gc-card-head:hover {
			background: var(--ws-surface-subtle);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.gc-card-chev {
			transition: none;
		}
	}
</style>
