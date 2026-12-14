<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import * as api from '$lib/workspace/api';
	import {
		computeFileHunks,
		parseMultiFileUnifiedDiff,
		parseUnifiedDiff,
		renderDiffLineHtml,
		toSplitRows,
		type ComputedDiff,
		type DiffHunk,
		type DiffLine,
		type MultiFileDiffSection
	} from '$lib/workspace/diff';
	import { detectLanguageFromPath } from '$lib/workspace/highlight';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type {
		CheckpointDiffResponse,
		GitDiffResponse,
		GitFileChange,
		ThreadCheckpointsResponse
	} from '$lib/workspace/types';

	interface TreeFolderNode {
		kind: 'dir';
		key: string;
		label: string;
		children: TreeNode[];
		fileCount: number;
	}

	interface TreeFileNode {
		kind: 'file';
		key: string;
		name: string;
		file: GitFileChange;
	}

	type TreeNode = TreeFolderNode | TreeFileNode;

	interface CommentTarget {
		key: string;
		lineNumber: number;
		content: string;
		excerpt: string;
	}

	let { onClose }: { onClose?: () => void } = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const isMobile = $derived(mobileQuery.current);

	let rootEl = $state<HTMLElement | null>(null);
	let containerWidth = $state<number>(0);

	let viewMode = $state<'unified' | 'split'>('unified');
	const canSplit = $derived(!isMobile && containerWidth >= 740);
	const effectiveViewMode = $derived<'unified' | 'split'>(canSplit ? viewMode : 'unified');

	let wrapOverride = $state<boolean | null>(null);
	const wrapLines = $derived(
		wrapOverride !== null ? wrapOverride : containerWidth > 0 ? containerWidth < 620 : isMobile
	);

	let treeOpen = $state<boolean>(true);
	let untrackedExpanded = $state<boolean>(false);
	let collapsedDirs = $state<Record<string, boolean>>({});
	let selectedStaged = $state<boolean>(false);

	let diffLoading = $state<boolean>(false);
	let diffError = $state<string | null>(null);
	let diffData = $state<GitDiffResponse | null>(null);
	let refreshNonce = $state<number>(0);

	let diffScrollEl = $state<HTMLDivElement | null>(null);
	let hasRightOverflow = $state<boolean>(false);

	function syncHorizontalOverflow(): void {
		const el = diffScrollEl;
		if (!el) {
			hasRightOverflow = false;
			return;
		}
		const maxScroll = el.scrollWidth - el.clientWidth;
		hasRightOverflow = maxScroll > 4 && el.scrollLeft < maxScroll - 4;
	}

	let mutatingPath = $state<string | null>(null);
	let confirmDiscardKey = $state<string | null>(null);

	let commentTarget = $state<CommentTarget | null>(null);
	let commentText = $state<string>('');
	let sendingComment = $state<boolean>(false);
	let commentFeedback = $state<string | null>(null);

	let commitMessage = $state<string>('');
	let committing = $state<boolean>(false);
	let commitFeedback = $state<{ tone: 'ok' | 'err'; text: string } | null>(null);

	// Per-turn checkpoint diff state (Uncommitted vs Turn N)
	let threadCheckpoints = $state<ThreadCheckpointsResponse | null>(null);
	let checkpointDiff = $state<CheckpointDiffResponse | null>(null);
	let checkpointDiffLoading = $state<boolean>(false);
	let checkpointDiffError = $state<string | null>(null);

	const activeThread = $derived(
		workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread
	);
	const readyTurnCheckpoints = $derived(
		(threadCheckpoints?.checkpoints ?? []).filter((cp) => cp.ordinal >= 1 && cp.status === 'ready')
	);
	const selectedOrdinal = $derived(workspaceStore.selectedCheckpointOrdinal);
	const checkpointFileSections = $derived.by<MultiFileDiffSection[]>(() => {
		if (!checkpointDiff?.patch) return [];
		return parseMultiFileUnifiedDiff(checkpointDiff.patch);
	});

	$effect(() => {
		const m = machine;
		const tid = activeThread?.id;
		const turnCount = activeThread?.turn_count ?? 0;
		const status = activeThread?.status;
		const gitRefreshNonce = workspaceStore.fsGitRefreshNonce;
		void turnCount;
		void status;
		void gitRefreshNonce;
		void refreshNonce;
		if (!m || !tid) {
			threadCheckpoints = null;
			return;
		}
		const ac = new AbortController();
		void api
			.listThreadCheckpoints(m, tid, ac.signal)
			.then((res) => {
				if (!ac.signal.aborted) {
					threadCheckpoints = res;
				}
			})
			.catch(() => {
				if (!ac.signal.aborted) {
					threadCheckpoints = null;
				}
			});
		return () => ac.abort();
	});

	$effect(() => {
		const m = machine;
		const tid = activeThread?.id;
		const ord = selectedOrdinal;
		void refreshNonce;
		if (!m || !tid || ord === null || ord < 1) {
			checkpointDiff = null;
			checkpointDiffError = null;
			checkpointDiffLoading = false;
			return;
		}
		const ac = new AbortController();
		checkpointDiffLoading = true;
		checkpointDiffError = null;
		void api
			.getCheckpointDiff(m, tid, ord, undefined, ac.signal)
			.then((res) => {
				if (!ac.signal.aborted) {
					checkpointDiff = res;
					checkpointDiffLoading = false;
				}
			})
			.catch((err) => {
				if (!ac.signal.aborted) {
					checkpointDiff = null;
					checkpointDiffError = err instanceof Error ? err.message : 'Could not load turn diff';
					checkpointDiffLoading = false;
				}
			});
		return () => ac.abort();
	});

	function onDiffScopeChange(e: Event): void {
		const val = (e.currentTarget as HTMLSelectElement).value;
		if (!val || val === 'uncommitted') {
			workspaceStore.selectedCheckpointOrdinal = null;
		} else {
			const parsed = Number(val);
			workspaceStore.selectedCheckpointOrdinal = Number.isFinite(parsed) && parsed >= 1 ? parsed : null;
		}
	}

	const machine = $derived(workspaceStore.activeMachineSlug);
	const gitState = $derived(workspaceStore.gitState);
	const worktrees = $derived(gitState?.worktrees ?? []);
	const activeWorktree = $derived(gitState?.active_worktree ?? '');
	const allFiles = $derived(gitState?.files ?? []);

	const stagedFiles = $derived(allFiles.filter((f) => f.staged));
	const changedFiles = $derived(allFiles.filter((f) => !f.staged && f.status !== 'U'));
	const untrackedFiles = $derived(allFiles.filter((f) => !f.staged && f.status === 'U'));
	const trackedCount = $derived(stagedFiles.length + changedFiles.length);

	const branchSyncTooltip = $derived.by(() => {
		if (!gitState) return '';
		const parts: string[] = [];
		if (gitState.ahead > 0) parts.push(`${gitState.ahead} ahead`);
		if (gitState.behind > 0) parts.push(`${gitState.behind} behind`);
		return parts.length > 0 ? `${parts.join(', ')} upstream` : 'Up to date with upstream';
	});

	const selectedFile = $derived.by<GitFileChange | undefined>(() => {
		const path = workspaceStore.selectedDiffPath;
		if (path) {
			const exact = allFiles.find((f) => f.path === path && f.staged === selectedStaged);
			if (exact) return exact;
			const anyMatch = allFiles.find((f) => f.path === path);
			if (anyMatch) return anyMatch;
		}
		return changedFiles[0] ?? stagedFiles[0] ?? untrackedFiles[0];
	});

	const stagedTree = $derived(buildFileTree(stagedFiles, 'staged'));
	const changedTree = $derived(buildFileTree(changedFiles, 'changes'));
	const untrackedTree = $derived(buildFileTree(untrackedFiles, 'untracked'));

	const computedDiff = $derived.by<ComputedDiff>(() => {
		if (!diffData || diffData.binary) {
			return { hunks: [], additions: 0, deletions: 0 };
		}
		if (diffData.old_content || diffData.new_content) {
			return computeFileHunks(diffData.old_content, diffData.new_content, {
				context: 3,
				filePath: diffData.path
			});
		}
		if (diffData.unified) {
			return parseUnifiedDiff(diffData.unified);
		}
		return { hunks: [], additions: 0, deletions: 0 };
	});

	function buildFileTree(files: GitFileChange[], prefix: string): TreeNode[] {
		interface MutableDir {
			name: string;
			path: string;
			dirs: Record<string, MutableDir>;
			files: GitFileChange[];
		}

		const root: MutableDir = { name: '', path: '', dirs: {}, files: [] };

		for (const file of files) {
			const parts = file.path.split('/').filter(Boolean);
			if (parts.length <= 1) {
				root.files.push(file);
				continue;
			}
			let cursor = root;
			for (let i = 0; i < parts.length - 1; i += 1) {
				const seg = parts[i];
				if (!cursor.dirs[seg]) {
					cursor.dirs[seg] = {
						name: seg,
						path: cursor.path ? `${cursor.path}/${seg}` : seg,
						dirs: {},
						files: []
					};
				}
				cursor = cursor.dirs[seg];
			}
			cursor.files.push(file);
		}

		function convert(dir: MutableDir): TreeNode[] {
			const dirNames = Object.keys(dir.dirs).sort((a, b) => a.localeCompare(b));
			const nodes: TreeNode[] = [];

			for (const name of dirNames) {
				let cur = dir.dirs[name];
				const chain = [cur.name];
				while (cur.files.length === 0 && Object.keys(cur.dirs).length === 1) {
					const onlyKey = Object.keys(cur.dirs)[0];
					cur = cur.dirs[onlyKey];
					chain.push(cur.name);
				}
				const children = convert(cur);
				const fileCount = countFiles(children);
				nodes.push({
					kind: 'dir',
					key: `${prefix}:${cur.path}`,
					label: middleElide(chain.join('/'), 28),
					children,
					fileCount
				});
			}

			const sortedFiles = [...dir.files].sort((a, b) => a.path.localeCompare(b.path));
			for (const file of sortedFiles) {
				const base = file.path.split('/').pop() ?? file.path;
				nodes.push({
					kind: 'file',
					key: fileKey(file),
					name: base,
					file
				});
			}

			return nodes;
		}

		return convert(root);
	}

	function countFiles(nodes: TreeNode[]): number {
		let total = 0;
		for (const node of nodes) {
			if (node.kind === 'file') total += 1;
			else total += node.fileCount;
		}
		return total;
	}

	function fileKey(file: GitFileChange): string {
		return `${file.staged ? 'S' : 'W'}:${file.path}`;
	}

	function middleElide(text: string, maxLen = 44): string {
		if (text.length <= maxLen) return text;
		const keep = maxLen - 1;
		const head = Math.ceil(keep * 0.45);
		const tail = Math.floor(keep * 0.55);
		return `${text.slice(0, head)}…${text.slice(text.length - tail)}`;
	}

	function toggleDir(key: string): void {
		collapsedDirs = {
			...collapsedDirs,
			[key]: !collapsedDirs[key]
		};
	}

	function selectFile(file: GitFileChange): void {
		selectedStaged = file.staged;
		workspaceStore.selectedDiffPath = file.path;
		confirmDiscardKey = null;
		commentTarget = null;
	}

	async function onWorktreeChange(e: Event): Promise<void> {
		const target = e.currentTarget as HTMLSelectElement;
		confirmDiscardKey = null;
		commentTarget = null;
		await workspaceStore.refreshGit(target.value);
		refreshNonce += 1;
	}

	async function refreshAll(): Promise<void> {
		await workspaceStore.refreshGit(activeWorktree || undefined);
		refreshNonce += 1;
	}

	async function runStageAction(
		paths: string[],
		action: 'stage' | 'unstage' | 'discard',
		key?: string
	): Promise<void> {
		if (paths.length === 0) return;
		mutatingPath = key ?? action;
		confirmDiscardKey = null;
		try {
			await workspaceStore.stageGitFiles(paths, action, activeWorktree || undefined);
			if (action === 'stage' && selectedFile && paths.includes(selectedFile.path)) {
				selectedStaged = true;
			} else if (action === 'unstage' && selectedFile && paths.includes(selectedFile.path)) {
				selectedStaged = false;
			}
			refreshNonce += 1;
		} catch (err) {
			commitFeedback = {
				tone: 'err',
				text: err instanceof Error ? err.message : 'Git action failed'
			};
		} finally {
			mutatingPath = null;
		}
	}

	async function submitCommit(): Promise<void> {
		const msg = commitMessage.trim();
		if (!msg || committing || (stagedFiles.length === 0 && changedFiles.length === 0)) return;
		committing = true;
		commitFeedback = null;
		try {
			// Auto-stage tracked changes when nothing is explicitly staged.
			if (stagedFiles.length === 0 && changedFiles.length > 0) {
				await workspaceStore.stageGitFiles(
					changedFiles.map((f) => f.path),
					'stage',
					activeWorktree || undefined
				);
			}
			const res = await workspaceStore.commitGitChanges(msg, activeWorktree || undefined);
			commitMessage = '';
			const shortSha = res.sha ? res.sha.slice(0, 7) : '';
			commitFeedback = {
				tone: 'ok',
				text: shortSha ? `Committed ${shortSha}` : 'Changes committed'
			};
			refreshNonce += 1;
		} catch (err) {
			commitFeedback = {
				tone: 'err',
				text: err instanceof Error ? err.message : 'Commit failed'
			};
		} finally {
			committing = false;
		}
	}

	function openLineComment(hunk: DiffHunk, lineIdx: number, line: DiffLine): void {
		const lineNumber = line.newLine ?? line.oldLine ?? 1;
		const key = `${hunk.header}:${lineIdx}:${line.kind}:${lineNumber}`;
		if (commentTarget?.key === key) {
			commentTarget = null;
			return;
		}
		const start = Math.max(0, lineIdx - 1);
		const end = Math.min(hunk.lines.length, lineIdx + 2);
		const excerpt = hunk.lines
			.slice(start, end)
			.map((l) => {
				const prefix = l.kind === 'add' ? '+' : l.kind === 'del' ? '-' : ' ';
				return `${prefix}${l.content}`;
			})
			.join('\n');
		commentTarget = {
			key,
			lineNumber,
			content: line.content,
			excerpt
		};
		commentText = '';
	}

	const FENCE_EXT_OVERRIDES: Record<string, string> = {
		svelte: 'svelte',
		vue: 'vue',
		tsx: 'tsx',
		jsx: 'jsx',
		html: 'html',
		htm: 'html',
		svg: 'svg',
		scss: 'scss'
	};

	function fenceLanguageFromPath(path: string): string {
		const base = (path.split('/').pop() ?? path).toLowerCase();
		const dot = base.lastIndexOf('.');
		if (dot > 0 && dot < base.length - 1) {
			const ext = base.slice(dot + 1);
			if (FENCE_EXT_OVERRIDES[ext]) {
				return FENCE_EXT_OVERRIDES[ext];
			}
		}
		return detectLanguageFromPath(path) ?? '';
	}

	function buildCommentSnippet(): string | null {
		if (!commentTarget || !selectedFile) return null;
		const note = commentText.trim();
		if (!note) return null;
		const lang = fenceLanguageFromPath(selectedFile.path);
		return [
			`In \`${selectedFile.path}:${commentTarget.lineNumber}\`:`,
			`\`\`\`${lang}`,
			commentTarget.excerpt,
			'```',
			note
		].join('\n');
	}

	function addLineCommentToComposer(): void {
		const snippet = buildCommentSnippet();
		if (!snippet) return;
		workspaceStore.injectComposerContext(snippet);
		commentTarget = null;
		commentText = '';
		commentFeedback = 'Added to message';
		setTimeout(() => {
			commentFeedback = null;
		}, 1800);
	}

	async function sendLineCommentNow(): Promise<void> {
		const snippet = buildCommentSnippet();
		if (!snippet || sendingComment) return;
		sendingComment = true;
		try {
			await workspaceStore.sendMessage(snippet);
			commentTarget = null;
			commentText = '';
			commentFeedback = 'Sent to agent';
			setTimeout(() => {
				commentFeedback = null;
			}, 1800);
			if (isMobile) {
				workspaceStore.mobileTab = 'chat';
			}
		} catch (err) {
			commitFeedback = {
				tone: 'err',
				text: err instanceof Error ? err.message : 'Failed to send comment'
			};
		} finally {
			sendingComment = false;
		}
	}

	function onCommentKeydown(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			commentTarget = null;
			return;
		}
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			void sendLineCommentNow();
		}
	}

	function onCommitKeydown(e: KeyboardEvent): void {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			void submitCommit();
		}
	}

	function autofocus(node: HTMLElement): void {
		requestAnimationFrame(() => node.focus());
	}

	$effect(() => {
		const currentMachine = machine;
		const currentWorktree = activeWorktree;
		const targetFile = selectedFile;
		const _nonce = refreshNonce;
		void _nonce;

		if (!currentMachine || !targetFile) {
			diffData = null;
			diffError = null;
			diffLoading = false;
			return;
		}

		const controller = new AbortController();
		diffLoading = true;
		diffError = null;

		api
			.getGitDiff(
				currentMachine,
				{
					worktree: currentWorktree || undefined,
					path: targetFile.path,
					staged: targetFile.staged
				},
				controller.signal
			)
			.then((res) => {
				if (controller.signal.aborted) return;
				diffData = res;
				diffLoading = false;
			})
			.catch((err) => {
				if (controller.signal.aborted) return;
				diffError = err instanceof Error ? err.message : 'Failed to load diff';
				diffLoading = false;
			});

		return () => {
			controller.abort();
		};
	});

	$effect(() => {
		const el = rootEl;
		if (!el) return;
		const update = () => {
			containerWidth = el.clientWidth;
		};
		update();
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(update);
		ro.observe(el);
		return () => ro.disconnect();
	});

	$effect(() => {
		const el = diffScrollEl;
		void computedDiff;
		void effectiveViewMode;
		void wrapLines;
		if (!el) {
			hasRightOverflow = false;
			return;
		}
		requestAnimationFrame(syncHorizontalOverflow);
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(syncHorizontalOverflow);
		ro.observe(el);
		return () => ro.disconnect();
	});
</script>

{#snippet renderTreeNodes(nodes: TreeNode[], depth: number)}
	{#each nodes as node (node.key)}
		{#if node.kind === 'dir'}
			{@const isCollapsed = Boolean(collapsedDirs[node.key])}
			<div class="ws-tree-group">
				<button
					type="button"
					class="ws-tree-dir ws-interactive"
					style:padding-left={`${10 + depth * 12}px`}
					onclick={() => toggleDir(node.key)}
					aria-expanded={!isCollapsed}
					title={node.key.split(':').slice(1).join(':')}
				>
					<svg
						viewBox="0 0 16 16"
						width="12"
						height="12"
						fill="none"
						stroke="currentColor"
						stroke-width="1.5"
						stroke-linecap="round"
						stroke-linejoin="round"
						class="ws-tree-chev"
						class:is-open={!isCollapsed}
						aria-hidden="true"
					>
						<path d="M6 4l4 4-4 4" />
					</svg>
					<span class="ws-tree-dir-name ws-mono">{node.label}</span>
					<span class="ws-tree-dir-count ws-tabular">{node.fileCount}</span>
				</button>
				{#if !isCollapsed}
					{@render renderTreeNodes(node.children, depth + 1)}
				{/if}
			</div>
		{:else}
			{@const f = node.file}
			{@const key = node.key}
			{@const isActive = selectedFile?.path === f.path && selectedFile?.staged === f.staged}
			<div class="ws-tree-file-wrap" class:is-active={isActive}>
				<div class="ws-tree-file-row" style:padding-left={`${10 + depth * 12}px`}>
					<button
						type="button"
						class="ws-tree-file-btn"
						onclick={() => selectFile(f)}
						title={f.path}
					>
						<span class="ws-git-status ws-git-status--{f.status.toLowerCase()} ws-mono">
							{f.status}
						</span>
						<span class="ws-tree-file-name ws-mono">{node.name}</span>
						{#if f.additions > 0 || f.deletions > 0}
							<span class="ws-tree-file-stats ws-mono">
								{#if f.additions > 0}<span class="ws-stat-add">+{f.additions}</span>{/if}
								{#if f.deletions > 0}<span class="ws-stat-del">-{f.deletions}</span>{/if}
							</span>
						{/if}
					</button>

					<div class="ws-tree-file-actions">
						{#if f.staged}
							<button
								type="button"
								class="ws-file-act ws-interactive"
								title="Unstage file"
								aria-label={`Unstage ${f.path}`}
								disabled={mutatingPath === key}
								onclick={() => void runStageAction([f.path], 'unstage', key)}
							>
								<svg
									viewBox="0 0 16 16"
									width="13"
									height="13"
									fill="none"
									stroke="currentColor"
									stroke-width="1.6"
									stroke-linecap="round"
								>
									<path d="M3.5 8h9" />
								</svg>
							</button>
						{:else}
							<button
								type="button"
								class="ws-file-act ws-interactive"
								title="Stage file"
								aria-label={`Stage ${f.path}`}
								disabled={mutatingPath === key}
								onclick={() => void runStageAction([f.path], 'stage', key)}
							>
								<svg
									viewBox="0 0 16 16"
									width="13"
									height="13"
									fill="none"
									stroke="currentColor"
									stroke-width="1.6"
									stroke-linecap="round"
								>
									<path d="M8 3.5v9M3.5 8h9" />
								</svg>
							</button>
							<button
								type="button"
								class="ws-file-act ws-file-act--danger ws-interactive"
								title="Discard changes"
								aria-label={`Discard ${f.path}`}
								disabled={mutatingPath === key}
								onclick={() => (confirmDiscardKey = confirmDiscardKey === key ? null : key)}
							>
								<svg
									viewBox="0 0 16 16"
									width="13"
									height="13"
									fill="none"
									stroke="currentColor"
									stroke-width="1.5"
									stroke-linecap="round"
									stroke-linejoin="round"
								>
									<path d="M4 6.5H10a3 3 0 1 1 0 6H7.5" />
									<path d="M6.25 4.25 4 6.5l2.25 2.25" />
								</svg>
							</button>
						{/if}
					</div>
				</div>

				{#if confirmDiscardKey === key}
					<div class="ws-discard-confirm">
						<span>Discard changes to {node.name}?</span>
						<div class="ws-discard-btns">
							<button
								type="button"
								class="ws-confirm-btn ws-interactive"
								onclick={() => (confirmDiscardKey = null)}
							>
								Cancel
							</button>
							<button
								type="button"
								class="ws-confirm-btn ws-confirm-btn--danger ws-interactive"
								onclick={() => void runStageAction([f.path], 'discard', key)}
							>
								Discard
							</button>
						</div>
					</div>
				{/if}
			</div>
		{/if}
	{/each}
{/snippet}

{#snippet inlineCommentBox()}
	{#if commentTarget && selectedFile}
		<div class="ws-inline-comment">
			<div class="ws-inline-comment-head">
				<span class="ws-inline-comment-title">
					Ask agent about <span class="ws-mono">{middleElide(selectedFile.path, 36)}:{commentTarget.lineNumber}</span>
				</span>
				<button
					type="button"
					class="ws-inline-comment-close ws-interactive"
					aria-label="Close comment"
					onclick={() => (commentTarget = null)}
				>
					×
				</button>
			</div>
			<textarea
				class="ws-inline-comment-input"
				rows="2"
				use:autofocus
				bind:value={commentText}
				onkeydown={onCommentKeydown}
				placeholder="Describe what to change on this line..."
			></textarea>
			<div class="ws-inline-comment-foot">
				<span class="ws-inline-comment-hint">Cmd+Enter to send</span>
				<div class="ws-inline-comment-actions">
					<button
						type="button"
						class="ws-comment-btn ws-interactive"
						disabled={!commentText.trim() || sendingComment}
						onclick={addLineCommentToComposer}
					>
						Add to message
					</button>
					<button
						type="button"
						class="ws-comment-btn ws-comment-btn--primary ws-interactive"
						disabled={!commentText.trim() || sendingComment}
						onclick={() => void sendLineCommentNow()}
					>
						{sendingComment ? 'Sending...' : 'Send now'}
					</button>
				</div>
			</div>
		</div>
	{/if}
{/snippet}

<section class="ws-diff-root" aria-label="Changes" bind:this={rootEl}>
	<header class="ws-diff-toolbar">
		<div class="ws-diff-toolbar-left">
			<button
				type="button"
				class="ws-tool-icon ws-interactive"
				class:is-active={treeOpen}
				onclick={() => (treeOpen = !treeOpen)}
				title={treeOpen ? 'Hide file list' : 'Show file list'}
				aria-label={treeOpen ? 'Hide file list' : 'Show file list'}
			>
				<svg
					viewBox="0 0 16 16"
					width="14"
					height="14"
					fill="none"
					stroke="currentColor"
					stroke-width="1.4"
					stroke-linecap="round"
				>
					<rect x="2" y="2.5" width="12" height="11" rx="1.5" />
					<path d="M6 2.5v11" />
				</svg>
			</button>

			{#if worktrees.length > 0}
				<select
					class="ws-wt-select ws-mono"
					value={activeWorktree}
					onchange={onWorktreeChange}
					title={branchSyncTooltip || 'Switch branch'}
					aria-label="Branch"
				>
					{#each worktrees as wt (wt.path)}
						<option value={wt.path}>
							{wt.branch || wt.name}
						</option>
					{/each}
				</select>
			{:else}
				<span class="ws-wt-empty">No repository</span>
			{/if}

			{#if gitState && gitState.ahead > 0}
				<span class="ws-ahead-pill ws-tabular" title={branchSyncTooltip}>
					{gitState.ahead} ahead
				</span>
			{/if}

			{#if readyTurnCheckpoints.length > 0}
				<select
					class="ws-wt-select ws-cp-select"
					value={selectedOrdinal === null ? 'uncommitted' : String(selectedOrdinal)}
					onchange={onDiffScopeChange}
					aria-label="Diff scope"
					title="Compare uncommitted changes or a turn checkpoint"
				>
					<option value="uncommitted">Uncommitted</option>
					{#each [...readyTurnCheckpoints].reverse() as cp, idx (cp.ordinal)}
						<option value={String(cp.ordinal)}>
							{idx === 0 ? `Latest turn (Turn ${cp.ordinal})` : `Turn ${cp.ordinal}`}
						</option>
					{/each}
				</select>
			{/if}
		</div>

		<div class="ws-diff-toolbar-right">
			<button
				type="button"
				class="ws-wrap-btn ws-interactive"
				aria-pressed={wrapLines}
				onclick={() => (wrapOverride = !wrapLines)}
				title={wrapLines ? 'Disable line wrap' : 'Wrap long lines'}
			>
				Wrap
			</button>

			{#if canSplit}
				<div class="ws-seg-mini" role="group" aria-label="Diff layout">
					<button
						type="button"
						class="ws-seg-mini-btn ws-interactive"
						aria-pressed={effectiveViewMode === 'unified'}
						onclick={() => (viewMode = 'unified')}
					>
						Unified
					</button>
					<button
						type="button"
						class="ws-seg-mini-btn ws-interactive"
						aria-pressed={effectiveViewMode === 'split'}
						onclick={() => (viewMode = 'split')}
					>
						Split
					</button>
				</div>
			{/if}

			<button
				type="button"
				class="ws-tool-icon ws-interactive"
				onclick={() => void refreshAll()}
				title="Refresh changes"
				aria-label="Refresh changes"
			>
				<svg
					viewBox="0 0 16 16"
					width="13"
					height="13"
					fill="none"
					stroke="currentColor"
					stroke-width="1.5"
					stroke-linecap="round"
					stroke-linejoin="round"
				>
					<path d="M13.2 8a5.2 5.2 0 1 1-1.4-3.55" />
					<path d="M13.2 2.8v2.7h-2.7" />
				</svg>
			</button>

			{#if onClose}
				<button
					type="button"
					class="ws-tool-icon ws-interactive"
					onclick={onClose}
					title="Close panel (Esc)"
					aria-label="Close panel"
				>
					<svg
						viewBox="0 0 16 16"
						width="14"
						height="14"
						fill="none"
						stroke="currentColor"
						stroke-width="1.5"
						stroke-linecap="round"
						aria-hidden="true"
					>
						<path d="M4 4l8 8M12 4l-8 8" />
					</svg>
				</button>
			{/if}
		</div>
	</header>

	{#if selectedOrdinal !== null}
		<div class="ws-cp-view ws-scroll">
			{#if checkpointDiffLoading}
				<div class="ws-diff-empty">
					<p class="ws-diff-empty-title">Loading Turn {selectedOrdinal} diff…</p>
				</div>
			{:else if checkpointDiffError}
				<div class="ws-diff-empty">
					<p class="ws-diff-empty-title">{checkpointDiffError}</p>
				</div>
			{:else if !checkpointDiff || checkpointDiff.status !== 'ready'}
				<div class="ws-diff-empty">
					<p class="ws-diff-empty-title">No checkpoint recorded for Turn {selectedOrdinal}</p>
				</div>
			{:else if checkpointDiff.files.length === 0}
				<div class="ws-diff-empty">
					<p class="ws-diff-empty-title">No file changes in Turn {selectedOrdinal}</p>
				</div>
			{:else}
				<div class="ws-cp-summary">
					<span class="ws-cp-summary-title">
						Turn {checkpointDiff.to_ordinal} checkpoint
					</span>
					<span class="ws-cp-summary-stats ws-tabular">
						{checkpointDiff.files.length} {checkpointDiff.files.length === 1 ? 'file' : 'files'}
						· +{checkpointDiff.additions} -{checkpointDiff.deletions}
					</span>
				</div>
				<div class="ws-cp-files">
					{#each checkpointDiff.files as f (f.path)}
						<div class="ws-cp-file-row">
							<span class="ws-cp-status ws-mono">{f.status}</span>
							<span class="ws-cp-path ws-mono" title={f.path}>{f.path}</span>
							<span class="ws-cp-file-stat ws-tabular">
								{#if f.binary}
									binary
								{:else}
									+{f.additions} -{f.deletions}
								{/if}
							</span>
						</div>
					{/each}
				</div>
				{#if checkpointDiff.truncated}
					<div class="ws-cp-trunc">Diff output truncated at 10 MB.</div>
				{/if}
				<div class="ws-cp-patch ws-mono">
					{#each checkpointFileSections as section, sIdx (section.path + ':' + sIdx)}
						<div class="ws-cp-patch-file-head">
							<span class="ws-cp-patch-file-name" title={section.path}>
								{section.oldPath ? `${section.oldPath} → ${section.path}` : section.path}
							</span>
							<span class="ws-cp-file-stat ws-tabular">
								+{section.additions} -{section.deletions}
							</span>
						</div>
						{#each section.hunks as hunk, hIdx (hunk.header + ':' + hIdx)}
							<div class="ws-cp-hunk-head">{hunk.header}</div>
							{#each hunk.lines as line, lIdx (lIdx)}
								<div
									class="ws-cp-line"
									class:is-add={line.kind === 'add'}
									class:is-del={line.kind === 'del'}
								>
									<span class="ws-cp-sigil" aria-hidden="true">
										{line.kind === 'add' ? '+' : line.kind === 'del' ? '-' : ' '}
									</span>
									<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderDiffLineHtml escapes HTML before syntax highlighting -->
									<span class="ws-cp-code">{@html renderDiffLineHtml(line, section.path)}</span>
								</div>
							{/each}
						{/each}
					{/each}
				</div>
			{/if}
		</div>
	{:else if allFiles.length === 0}
		<div class="ws-diff-empty">
			<p class="ws-diff-empty-title">No uncommitted changes</p>
			{#if worktrees.length > 0}
				<p class="ws-diff-empty-sub ws-mono">
					{worktrees.find((w) => w.path === activeWorktree)?.branch ?? worktrees[0].branch}
				</p>
			{/if}
		</div>
	{:else}
		<div class="ws-diff-main" class:has-tree={treeOpen}>
			{#if treeOpen}
				<div class="ws-diff-tree ws-scroll" aria-label="Changed files">
					{#if stagedFiles.length > 0}
						<div class="ws-tree-section">
							<div class="ws-tree-section-head">
								<span>Staged <span class="ws-tabular">({stagedFiles.length})</span></span>
								<button
									type="button"
									class="ws-tree-sec-act ws-interactive"
									onclick={() =>
										void runStageAction(
											stagedFiles.map((f) => f.path),
											'unstage',
											'unstage-all'
										)}
								>
									Unstage all
								</button>
							</div>
							{@render renderTreeNodes(stagedTree, 0)}
						</div>
					{/if}

					{#if changedFiles.length > 0 || (stagedFiles.length === 0 && trackedCount === 0)}
						<div class="ws-tree-section">
							<div class="ws-tree-section-head">
								<span>Changes <span class="ws-tabular">({changedFiles.length})</span></span>
								{#if changedFiles.length > 0}
									<button
										type="button"
										class="ws-tree-sec-act ws-interactive"
										disabled={mutatingPath !== null}
										onclick={() =>
											void runStageAction(
												changedFiles.map((f) => f.path),
												'stage',
												'stage-changes'
											)}
									>
										Stage all
									</button>
								{/if}
							</div>
							{#if changedFiles.length > 0}
								{@render renderTreeNodes(changedTree, 0)}
							{:else if stagedFiles.length === 0}
								<p class="ws-tree-none">No tracked file changes.</p>
							{/if}
						</div>
					{/if}

					{#if untrackedFiles.length > 0}
						<div class="ws-tree-section">
							<div class="ws-tree-section-head">
								<button
									type="button"
									class="ws-tree-collapse-btn"
									onclick={() => (untrackedExpanded = !untrackedExpanded)}
									aria-expanded={untrackedExpanded}
								>
									<svg
										viewBox="0 0 16 16"
										width="11"
										height="11"
										fill="none"
										stroke="currentColor"
										stroke-width="1.6"
										stroke-linecap="round"
										stroke-linejoin="round"
										class="ws-tree-chev"
										class:is-open={untrackedExpanded}
										aria-hidden="true"
									>
										<path d="M6 4l4 4-4 4" />
									</svg>
									<span>
										Other new files <span class="ws-tabular">({untrackedFiles.length})</span>
									</span>
								</button>
								{#if untrackedExpanded}
									<button
										type="button"
										class="ws-tree-sec-act ws-interactive"
										onclick={() =>
											void runStageAction(
												untrackedFiles.map((f) => f.path),
												'stage',
												'stage-untracked'
											)}
									>
										Stage all
									</button>
								{/if}
							</div>
							{#if untrackedExpanded}
								{@render renderTreeNodes(untrackedTree, 0)}
							{/if}
						</div>
					{/if}
				</div>
			{/if}

			<div class="ws-diff-viewer-col">
				{#if selectedFile}
					<div class="ws-diff-filebar">
						<div class="ws-diff-filebar-left">
							<span class="ws-git-status ws-git-status--{selectedFile.status.toLowerCase()} ws-mono">
								{selectedFile.status}
							</span>
							<span class="ws-diff-filepath ws-mono" title={selectedFile.path}>
								{middleElide(selectedFile.path, 48)}
							</span>
							{#if selectedFile.staged}
								<span class="ws-staged-pill">Staged</span>
							{/if}
						</div>
						<div class="ws-diff-filebar-right">
							{#if commentFeedback}
								<span class="ws-comment-toast">{commentFeedback}</span>
							{/if}
							{#if diffData && (diffData.additions > 0 || diffData.deletions > 0)}
								<span class="ws-filebar-stats ws-mono">
									{#if diffData.additions > 0}<span class="ws-stat-add">+{diffData.additions}</span>{/if}
									{#if diffData.deletions > 0}<span class="ws-stat-del">-{diffData.deletions}</span>{/if}
								</span>
							{/if}
							<button
								type="button"
								class="ws-mini-btn ws-interactive"
								onclick={() =>
									void runStageAction(
										[selectedFile.path],
										selectedFile.staged ? 'unstage' : 'stage',
										fileKey(selectedFile)
									)}
							>
								{selectedFile.staged ? 'Unstage' : 'Stage'}
							</button>
						</div>
					</div>
				{/if}

				<div class="ws-diff-scroll-wrap" class:has-right-overflow={hasRightOverflow}>
					<div
						class="ws-diff-scroll ws-scroll"
						bind:this={diffScrollEl}
						onscroll={syncHorizontalOverflow}
					>
						{#if diffLoading}
							<div class="ws-diff-state">Loading diff...</div>
						{:else if diffError}
							<div class="ws-diff-state">
								<p>{diffError}</p>
								<button
									type="button"
									class="ws-confirm-btn ws-interactive"
									onclick={() => (refreshNonce += 1)}
								>
									Retry
								</button>
							</div>
						{:else if diffData?.binary}
							<div class="ws-diff-state">Binary file changed. Preview unavailable.</div>
						{:else if computedDiff.hunks.length === 0}
							<div class="ws-diff-state">No line changes to display.</div>
						{:else}
							{#if diffData?.truncated}
								<div class="ws-diff-truncated">
									Diff truncated at 2 MiB. Showing partial output.
								</div>
							{/if}

							<div class="ws-diff-code" class:is-wrap={wrapLines}>
								{#each computedDiff.hunks as hunk (hunk.header)}
									<div class="ws-hunk-head ws-mono">{hunk.header}</div>

									{#if effectiveViewMode === 'unified'}
										<div class="ws-unified-table">
											{#each hunk.lines as line, idx (`${hunk.header}:${idx}`)}
												{@const lineNo = line.newLine ?? line.oldLine ?? 1}
												{@const rowKey = `${hunk.header}:${idx}:${line.kind}:${lineNo}`}
												<div
													class="ws-u-row"
													class:is-touch-tappable={isMobile}
													class:is-comment-open={commentTarget?.key === rowKey}
													class:ws-diff-line-add={line.kind === 'add'}
													class:ws-diff-line-del={line.kind === 'del'}
												>
													<span class="ws-ln ws-tabular">{line.oldLine ?? ''}</span>
													<span class="ws-ln ws-tabular">{line.newLine ?? ''}</span>
													<button
														type="button"
														class="ws-comment-trigger ws-interactive"
														class:is-open={commentTarget?.key === rowKey}
														onclick={() => openLineComment(hunk, idx, line)}
														title={`Ask agent about line ${lineNo}`}
														aria-label={`Comment on line ${lineNo}`}
													>
														+
													</button>
													<span
														class="ws-sign"
														class:ws-stat-add={line.kind === 'add'}
														class:ws-stat-del={line.kind === 'del'}
													>
														{line.kind === 'add' ? '+' : line.kind === 'del' ? '-' : ' '}
													</span>
													{#if isMobile}
														<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
														<button
															type="button"
															class="ws-code-cell ws-code-cell--btn"
															aria-label={`Ask agent about line ${lineNo}`}
															onclick={() => openLineComment(hunk, idx, line)}
														>{@html renderDiffLineHtml(line, selectedFile?.path) || ' '}</button>
														<!-- eslint-enable svelte/no-at-html-tags -->
													{:else}
														<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
														<span class="ws-code-cell">{@html renderDiffLineHtml(line, selectedFile?.path) || ' '}</span>
														<!-- eslint-enable svelte/no-at-html-tags -->
													{/if}
												</div>
												{#if commentTarget?.key === rowKey}
													{@render inlineCommentBox()}
												{/if}
											{/each}
										</div>
									{:else}
										{@const splitRows = toSplitRows(hunk)}
										<div class="ws-split-table">
											{#each splitRows as pair, idx (`${hunk.header}:s:${idx}`)}
												{@const activeLine = pair.right ?? pair.left}
												{@const activeNo = activeLine?.newLine ?? activeLine?.oldLine ?? 1}
												{@const rowKey = `${hunk.header}:${idx}:${activeLine?.kind ?? 'context'}:${activeNo}`}
												<div class="ws-s-row">
													<div
														class="ws-s-half"
														class:ws-diff-line-del={pair.left?.kind === 'del'}
														class:ws-s-empty={!pair.left}
													>
														<span class="ws-ln ws-tabular">{pair.left?.oldLine ?? ''}</span>
														<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
														<span class="ws-code-cell">
															{#if pair.left}{@html renderDiffLineHtml(pair.left, selectedFile?.path) || ' '}{/if}
														</span>
														<!-- eslint-enable svelte/no-at-html-tags -->
													</div>

													<div
														class="ws-s-half ws-s-right"
														class:ws-diff-line-add={pair.right?.kind === 'add'}
														class:ws-s-empty={!pair.right}
													>
														<span class="ws-ln ws-tabular">{pair.right?.newLine ?? ''}</span>
														{#if activeLine}
															<button
																type="button"
																class="ws-comment-trigger ws-interactive"
																class:is-open={commentTarget?.key === rowKey}
																onclick={() => {
																	const rawIdx = hunk.lines.indexOf(activeLine);
																	openLineComment(
																		hunk,
																		rawIdx >= 0 ? rawIdx : idx,
																		activeLine
																	);
																}}
																title={`Ask agent about line ${activeNo}`}
																aria-label={`Comment on line ${activeNo}`}
															>
																+
															</button>
														{:else}
															<span class="ws-comment-spacer"></span>
														{/if}
														<!-- eslint-disable svelte/no-at-html-tags -- renderDiffLineHtml escapes all source text before adding highlight/mark spans -->
														<span class="ws-code-cell">
															{#if pair.right}{@html renderDiffLineHtml(pair.right, selectedFile?.path) || ' '}{/if}
														</span>
														<!-- eslint-enable svelte/no-at-html-tags -->
													</div>
												</div>
												{#if commentTarget?.key === rowKey}
													{@render inlineCommentBox()}
												{/if}
											{/each}
										</div>
									{/if}
								{/each}
							</div>
						{/if}
					</div>
				</div>
			</div>
		</div>

		<footer class="ws-commit-bar">
			{#if commitFeedback}
				<div
					class="ws-commit-msg"
					class:is-err={commitFeedback.tone === 'err'}
					role="status"
				>
					{commitFeedback.text}
				</div>
			{/if}
			<div class="ws-commit-row">
				<input
					type="text"
					class="ws-commit-input"
					bind:value={commitMessage}
					onkeydown={onCommitKeydown}
					placeholder={stagedFiles.length > 0
						? `Commit ${stagedFiles.length} staged ${stagedFiles.length === 1 ? 'file' : 'files'}...`
						: 'Describe your changes...'}
					aria-label="Commit message"
				/>
				<button
					type="button"
					class="ws-commit-btn ws-interactive"
					disabled={committing ||
						!commitMessage.trim() ||
						(stagedFiles.length === 0 && changedFiles.length === 0)}
					aria-busy={committing ? 'true' : undefined}
					onclick={() => void submitCommit()}
				>
					{committing ? 'Committing...' : 'Commit'}
				</button>
			</div>
		</footer>
	{/if}
</section>

<style>
	.ws-diff-root {
		container-type: inline-size;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		height: 100%;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	/* Shared 44px drawer header */
	.ws-diff-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: 44px;
		flex: none;
		padding: 0 10px;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--hk-hairline);
	}

	.ws-diff-toolbar-left,
	.ws-diff-toolbar-right {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.ws-diff-toolbar-left {
		flex: 1 1 auto;
	}

	.ws-diff-toolbar-right {
		flex: none;
	}

	.ws-tool-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		flex: none;
		border: 1px solid transparent;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}

	.ws-tool-icon:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ws-tool-icon.is-active {
		background: var(--hk-surface-2);
		border-color: var(--hk-hairline);
		color: var(--hk-text);
	}

	.ws-wt-select {
		flex: 0 1 200px;
		min-width: 0;
		max-width: 200px;
		height: 30px;
		padding: 0 24px 0 8px;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background-color: var(--hk-surface);
		color: var(--hk-text);
		font-size: 12px;
		line-height: 1;
		cursor: pointer;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-wt-empty {
		font-size: 12px;
		color: var(--hk-text-3);
	}

	.ws-ahead-pill {
		flex: none;
		display: inline-flex;
		align-items: center;
		height: 22px;
		padding: 0 7px;
		border-radius: 6px;
		background: var(--hk-surface-2);
		font-size: 11px;
		font-weight: 500;
		color: var(--hk-text-2);
		white-space: nowrap;
	}

	.ws-wrap-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 9px;
		flex: none;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-wrap-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ws-wrap-btn[aria-pressed='true'] {
		background: var(--hk-surface-2);
		border-color: var(--hk-border-strong);
		color: var(--hk-text);
	}

	.ws-seg-mini {
		display: inline-flex;
		align-items: center;
		padding: 0;
		border-radius: 6px;
		background: var(--hk-surface-2);
		box-shadow: inset 0 0 0 1px var(--hk-hairline);
	}

	.ws-seg-mini-btn {
		height: 30px;
		padding: 0 9px;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-seg-mini-btn:hover {
		color: var(--hk-text);
	}

	.ws-seg-mini-btn[aria-pressed='true'] {
		background: var(--hk-surface);
		color: var(--hk-text);
		box-shadow: 0 0 0 1px var(--hk-border);
	}

	:global(:root[data-theme='dark']) .ws-seg-mini-btn[aria-pressed='true'],
	:global(:root.dark) .ws-seg-mini-btn[aria-pressed='true'] {
		background: #27272a;
		color: #fafafa;
		box-shadow: inset 0 0 0 1px #3f3f46;
	}

	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light']))
			.ws-seg-mini-btn[aria-pressed='true'] {
			background: #27272a;
			color: #fafafa;
			box-shadow: inset 0 0 0 1px #3f3f46;
		}
	}

	.ws-diff-empty {
		flex: 1 1 auto;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 4px;
		padding: 24px;
		text-align: center;
	}

	.ws-diff-empty-title {
		margin: 0;
		font-size: 13px;
		font-weight: 500;
		color: var(--hk-text-2);
	}

	.ws-diff-empty-sub {
		margin: 0;
		font-size: 12px;
		color: var(--hk-text-3);
	}

	.ws-diff-main {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
	}

	.ws-diff-tree {
		flex: none;
		max-height: 176px;
		overflow-y: auto;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--hk-hairline);
		padding: 6px 0;
	}

	@container (min-width: 600px) {
		.ws-diff-main {
			flex-direction: row;
		}
		.ws-diff-tree {
			width: 224px;
			max-height: none;
			height: 100%;
			border-bottom: 0;
			border-right: 1px solid var(--hk-hairline);
		}
	}

	.ws-tree-section {
		margin-bottom: 6px;
	}

	.ws-tree-section-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		padding: 4px 10px;
		font-size: 11px;
		font-weight: 600;
		letter-spacing: 0.04em;
		text-transform: uppercase;
		color: var(--hk-text-3);
	}

	.ws-tree-none {
		margin: 0;
		padding: 4px 12px 6px;
		font-size: 12px;
		color: var(--hk-text-3);
	}

	.ws-tree-collapse-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-height: 30px;
		padding: 0 4px 0 0;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: inherit;
		font: inherit;
		letter-spacing: inherit;
		text-transform: inherit;
		cursor: pointer;
	}

	.ws-tree-collapse-btn:hover {
		color: var(--hk-text);
	}

	.ws-tree-sec-act {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 9px;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-2);
		font-family: var(--hk-font-sans);
		font-size: 12px;
		font-weight: 500;
		letter-spacing: 0;
		text-transform: none;
		cursor: pointer;
	}

	.ws-tree-sec-act:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ws-tree-dir {
		display: flex;
		align-items: center;
		gap: 5px;
		width: 100%;
		height: 30px;
		padding-right: 10px;
		border: 0;
		background: transparent;
		color: var(--hk-text-2);
		text-align: left;
		cursor: pointer;
	}

	.ws-tree-dir:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ws-tree-chev {
		flex: none;
		color: var(--hk-text-3);
		transform: rotate(0deg);
	}

	.ws-tree-chev.is-open {
		transform: rotate(90deg);
	}

	.ws-tree-dir-name {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 12px;
	}

	.ws-tree-dir-count {
		flex: none;
		font-size: 11px;
		color: var(--hk-text-3);
	}

	.ws-tree-file-wrap.is-active > .ws-tree-file-row {
		background: var(--hk-surface-2);
	}

	.ws-tree-file-row {
		display: flex;
		align-items: center;
		gap: 6px;
		min-height: 32px;
		padding-right: 6px;
	}

	.ws-tree-file-row:hover {
		background: var(--hk-hover);
	}

	.ws-tree-file-btn {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 32px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		text-align: left;
		cursor: pointer;
	}

	.ws-git-status {
		flex: none;
		width: 14px;
		text-align: center;
		font-size: 11px;
		font-weight: 600;
	}

	.ws-git-status--m {
		color: var(--hk-warn);
	}

	.ws-git-status--a,
	.ws-git-status--u {
		color: var(--ws-diff-add-ink);
	}

	.ws-git-status--d {
		color: var(--ws-diff-del-ink);
	}

	.ws-git-status--r {
		color: var(--hk-accent);
	}

	.ws-tree-file-name {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 12px;
	}

	.ws-tree-file-stats {
		display: inline-flex;
		gap: 4px;
		flex: none;
		font-size: 11px;
	}

	.ws-stat-add {
		color: var(--ws-diff-add-ink);
	}

	.ws-stat-del {
		color: var(--ws-diff-del-ink);
	}

	.ws-tree-file-actions {
		display: none;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.ws-tree-file-row:hover .ws-tree-file-actions,
	.ws-tree-file-wrap.is-active .ws-tree-file-actions,
	.ws-tree-file-row:focus-within .ws-tree-file-actions {
		display: inline-flex;
	}

	.ws-tree-file-row:hover .ws-tree-file-stats {
		display: none;
	}

	.ws-file-act {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border: 1px solid transparent;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-2);
		cursor: pointer;
	}

	.ws-file-act:hover {
		background: var(--hk-active);
		color: var(--hk-text);
	}

	.ws-file-act--danger:hover {
		background: var(--hk-err-wash);
		color: var(--hk-err);
	}

	.ws-discard-confirm {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: 8px;
		padding: 8px 10px;
		margin: 4px 8px 6px;
		border-radius: 10px;
		background: var(--hk-surface-2);
		border: 1px solid var(--hk-border);
		font-size: 12px;
		color: var(--hk-text);
	}

	.ws-discard-btns {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.ws-confirm-btn,
	.ws-mini-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 10px;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: var(--hk-surface);
		color: var(--hk-text);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.ws-confirm-btn:hover,
	.ws-mini-btn:hover {
		background: var(--hk-surface-2);
		border-color: var(--hk-border-strong);
	}

	.ws-confirm-btn--danger {
		border-color: var(--hk-err);
		background: var(--hk-err);
		color: #ffffff;
	}

	.ws-confirm-btn--danger:hover {
		background: var(--hk-err);
		border-color: var(--hk-err);
		opacity: 0.92;
	}

	.ws-diff-viewer-col {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		overflow: hidden;
	}

	.ws-diff-filebar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 38px;
		flex: none;
		padding: 4px 10px;
		background: var(--ws-canvas-bg);
		border-bottom: 1px solid var(--hk-hairline);
	}

	.ws-diff-filebar-left,
	.ws-diff-filebar-right {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.ws-diff-filebar-left {
		flex: 1 1 auto;
	}

	.ws-diff-filebar-right {
		flex: none;
	}

	.ws-diff-filepath {
		font-size: 12px;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-staged-pill {
		padding: 2px 6px;
		border-radius: 6px;
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
		font-size: 11px;
		font-weight: 500;
	}

	.ws-filebar-stats {
		display: inline-flex;
		gap: 5px;
		font-size: 12px;
	}

	.ws-comment-toast {
		font-size: 12px;
		color: var(--hk-ok);
		white-space: nowrap;
	}

	.ws-diff-scroll-wrap {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		display: flex;
		flex-direction: column;
		overflow: hidden;
	}

	.ws-diff-scroll-wrap.has-right-overflow::after {
		content: '';
		position: absolute;
		top: 0;
		right: 0;
		bottom: 8px;
		width: 28px;
		pointer-events: none;
		background: linear-gradient(
			to right,
			transparent,
			color-mix(in srgb, var(--ws-canvas-bg) 88%, transparent) 65%,
			var(--ws-canvas-bg)
		);
		z-index: 4;
	}

	.ws-diff-scroll {
		container-type: inline-size;
		flex: 1 1 auto;
		min-height: 0;
		overflow: auto;
		background: var(--ws-canvas-bg);
	}

	.ws-diff-state {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 8px;
		padding: 28px 16px;
		font-size: 13px;
		color: var(--hk-text-3);
		text-align: center;
	}

	.ws-diff-state p {
		margin: 0;
	}

	.ws-diff-truncated {
		padding: 8px 10px;
		background: var(--hk-warn-wash);
		color: var(--hk-warn);
		font-size: 12px;
		border-bottom: 1px solid var(--hk-hairline);
	}

	.ws-hunk-head {
		padding: 4px 10px;
		background: var(--hk-surface-2);
		border-top: 1px solid var(--hk-hairline);
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 11px;
		color: var(--hk-text-3);
		user-select: none;
	}

	.ws-hunk-head:first-child {
		border-top: 0;
	}

	.ws-unified-table {
		min-width: 100%;
		width: max-content;
	}

	.ws-u-row {
		display: grid;
		grid-template-columns: 38px 38px 28px 14px minmax(0, 1fr);
		align-items: center;
		min-height: 26px;
	}

	.ws-u-row.is-touch-tappable {
		min-height: 34px;
		cursor: pointer;
	}

	.ws-u-row:hover,
	.ws-u-row.is-comment-open {
		box-shadow: inset 0 0 0 999px var(--hk-hover);
	}

	.ws-ln {
		padding: 2px 6px 2px 4px;
		text-align: right;
		font-size: 11px;
		line-height: 18px;
		color: var(--hk-text-3);
		user-select: none;
	}

	.ws-sign {
		text-align: center;
		line-height: 18px;
		user-select: none;
	}

	.ws-comment-trigger {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		margin: 0 auto;
		border: 1px solid transparent;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-accent);
		font-family: var(--hk-font-mono);
		font-size: 14px;
		font-weight: 600;
		line-height: 1;
		opacity: 0;
		cursor: pointer;
	}

	.ws-u-row:hover .ws-comment-trigger,
	.ws-s-row:hover .ws-comment-trigger,
	.ws-comment-trigger:focus-visible,
	.ws-comment-trigger.is-open {
		opacity: 1;
	}

	.ws-comment-trigger:hover,
	.ws-comment-trigger.is-open {
		background: var(--hk-accent-wash);
		border-color: color-mix(in srgb, var(--hk-accent) 35%, transparent);
	}

	.ws-comment-spacer {
		width: 24px;
		flex: none;
	}

	.ws-code-cell {
		padding: 2px 12px 2px 4px;
		white-space: pre;
		line-height: 18px;
	}

	.ws-code-cell--btn {
		display: block;
		width: 100%;
		min-height: 34px;
		padding: 8px 12px 8px 4px;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}

	.ws-split-table {
		min-width: 100%;
	}

	.ws-s-row {
		display: grid;
		grid-template-columns: 1fr 1fr;
		min-height: 26px;
	}

	.ws-s-half {
		display: grid;
		grid-template-columns: 36px minmax(0, 1fr);
		align-items: center;
		min-width: 0;
		overflow-x: hidden;
	}

	.ws-s-right {
		grid-template-columns: 36px 28px minmax(0, 1fr);
		border-left: 1px solid var(--hk-hairline);
	}

	.ws-s-empty {
		background: var(--hk-surface-2);
		opacity: 0.45;
	}

	.ws-s-half .ws-code-cell {
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* Soft-wrap mode keeps long lines fully readable without horizontal clipping */
	.ws-diff-code.is-wrap .ws-unified-table {
		width: 100%;
	}

	.ws-diff-code.is-wrap .ws-u-row,
	.ws-diff-code.is-wrap .ws-s-half {
		align-items: start;
	}

	.ws-diff-code.is-wrap .ws-code-cell {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
		overflow: visible;
		text-overflow: clip;
	}

	.ws-inline-comment {
		position: sticky;
		left: 10px;
		width: min(520px, calc(100cqi - 20px));
		max-width: calc(100cqi - 20px);
		box-sizing: border-box;
		margin: 6px 10px 8px;
		padding: 10px 12px;
		border: 1px solid var(--hk-border);
		border-radius: 10px;
		background: var(--ws-chrome-bg);
		font-family: var(--hk-font-sans);
		z-index: 2;
	}

	.ws-inline-comment-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		margin-bottom: 8px;
		font-size: 12px;
		color: var(--hk-text-2);
	}

	.ws-inline-comment-title {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-inline-comment-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		flex: none;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: var(--hk-text-3);
		font-size: 16px;
		line-height: 1;
		cursor: pointer;
	}

	.ws-inline-comment-close:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ws-inline-comment-input {
		box-sizing: border-box;
		width: 100%;
		padding: 8px 10px;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: var(--hk-surface);
		color: var(--hk-text);
		font-family: var(--hk-font-sans);
		font-size: 13px;
		line-height: 1.5;
		resize: vertical;
	}

	.ws-inline-comment-foot {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		margin-top: 8px;
	}

	.ws-inline-comment-hint {
		font-size: 11px;
		color: var(--hk-text-3);
	}

	.ws-inline-comment-actions {
		display: flex;
		align-items: center;
		gap: 8px;
		margin-left: auto;
	}

	.ws-comment-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 12px;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: var(--hk-surface);
		color: var(--hk-text);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-comment-btn:hover:not(:disabled) {
		background: var(--hk-surface-2);
	}

	.ws-comment-btn--primary {
		border-color: var(--hk-invert-bg);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}

	.ws-comment-btn--primary:hover:not(:disabled) {
		background: var(--hk-invert-bg);
		opacity: 0.9;
	}

	.ws-comment-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.ws-commit-bar {
		flex: none;
		flex-shrink: 0;
		padding: 10px 10px max(10px, env(safe-area-inset-bottom));
		background: var(--ws-chrome-bg);
		border-top: 1px solid var(--hk-hairline);
	}

	.ws-commit-msg {
		margin-bottom: 6px;
		font-size: 12px;
		color: var(--hk-ok);
	}

	.ws-commit-msg.is-err {
		color: var(--hk-err);
	}

	.ws-commit-row {
		display: flex;
		align-items: center;
		gap: 8px;
	}

	.ws-commit-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 10px;
		border: 1px solid var(--hk-border);
		border-radius: 6px;
		background: var(--hk-surface);
		color: var(--hk-text);
		font: inherit;
		font-size: 13px;
	}

	.ws-commit-input::placeholder {
		color: var(--hk-text-4);
	}

	.ws-commit-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 14px;
		flex: none;
		border: 1px solid var(--hk-invert-bg);
		border-radius: 6px;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-commit-btn:hover:not(:disabled) {
		opacity: 0.9;
	}

	.ws-commit-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	/* Mobile & touch refinements */
	@media (max-width: 767.98px), (hover: none) {
		.ws-inline-comment-hint {
			display: none;
		}
	}

	@media (max-width: 767.98px) {
		.ws-diff-toolbar {
			height: 52px;
			padding: 0 8px;
		}

		.ws-tool-icon {
			width: 44px;
			height: 44px;
		}

		.ws-wt-select {
			height: 44px;
			max-width: 170px;
			font-size: 13px;
		}

		.ws-wrap-btn {
			height: 44px;
			padding: 0 10px;
			font-size: 13px;
		}

		.ws-diff-tree {
			max-height: 176px;
		}

		.ws-tree-collapse-btn,
		.ws-tree-sec-act {
			min-height: 44px;
			height: 44px;
			font-size: 13px;
		}

		.ws-tree-file-row {
			min-height: 44px;
		}

		.ws-tree-file-btn {
			min-height: 44px;
		}

		.ws-tree-file-actions {
			display: inline-flex;
			gap: 6px;
		}

		.ws-tree-file-row:hover .ws-tree-file-stats {
			display: inline-flex;
		}

		.ws-file-act {
			width: 44px;
			height: 44px;
		}

		.ws-confirm-btn,
		.ws-mini-btn,
		.ws-comment-btn,
		.ws-commit-input,
		.ws-commit-btn {
			min-height: 44px;
			height: 44px;
			font-size: 13px;
		}

		.ws-inline-comment-close {
			width: 44px;
			height: 44px;
		}

		/* Hide narrow + gutter button on phones because tapping any line opens comment */
		.ws-u-row {
			grid-template-columns: 32px 32px 14px minmax(0, 1fr);
		}

		.ws-comment-trigger {
			display: none;
		}
	}

	.ws-cp-select {
		max-width: 170px;
	}

	.ws-cp-view {
		flex: 1 1 auto;
		min-height: 0;
		overflow: auto;
		display: flex;
		flex-direction: column;
	}

	.ws-cp-summary {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 10px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-subtle);
		font-size: var(--ws-text-sm);
	}

	.ws-cp-summary-title {
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ws-cp-summary-stats {
		color: var(--ws-ink-2);
	}

	.ws-cp-files {
		display: flex;
		flex-direction: column;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ws-cp-file-row {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 6px 14px;
		font-size: var(--ws-text-sm);
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ws-cp-file-row:last-child {
		border-bottom: 0;
	}

	.ws-cp-status {
		width: 16px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-2);
		flex-shrink: 0;
	}

	.ws-cp-path {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
	}

	.ws-cp-file-stat {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		flex-shrink: 0;
	}

	.ws-cp-trunc {
		padding: 8px 14px;
		font-size: var(--ws-text-sm);
		color: var(--hk-warn);
		background: var(--ws-warn-bg);
		border-bottom: 1px solid var(--ws-warn-border);
	}

	.ws-cp-patch {
		font-size: var(--ws-text-sm);
		line-height: 1.5;
	}

	.ws-cp-patch-file-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 14px;
		background: var(--ws-surface-muted);
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ws-cp-patch-file-name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		min-width: 0;
	}

	.ws-cp-hunk-head {
		padding: 4px 14px;
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-3);
		border-bottom: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
	}

	.ws-cp-line {
		display: flex;
		gap: 8px;
		padding: 0 14px;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.ws-cp-line.is-add {
		background: var(--ws-diff-add-bg);
	}

	.ws-cp-line.is-del {
		background: var(--ws-diff-del-bg);
	}

	.ws-cp-sigil {
		width: 12px;
		flex-shrink: 0;
		color: var(--ws-ink-3);
		user-select: none;
	}

	.ws-cp-code {
		flex: 1 1 auto;
		min-width: 0;
	}
</style>
