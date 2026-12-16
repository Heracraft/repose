<script lang="ts">
	import { untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import * as api from '$lib/workspace/api';
	import { discardFileChangesDescription } from '$lib/workspace/confirmCopy';
	import {
		computeFileHunks,
		formatDiffDirPrefix,
		parseMultiFileUnifiedDiff,
		parseUnifiedDiff,
		renderDiffLineHtml,
		splitDiffPath,
		toSplitRows,
		type ComputedDiff,
		type DiffHunk,
		type DiffLine,
		type MultiFileDiffSection
	} from '$lib/workspace/diff';
	import { detectLanguageFromPath } from '$lib/workspace/highlight';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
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
	let treeOpenOverride = $state<boolean | null>(null);
	let mobilePicker = $state<'branch' | 'scope' | null>(null);
	const treeOpen = $derived(treeOpenOverride !== null ? treeOpenOverride : !isMobile);
	const desktopTreeWidth = $derived(containerWidth >= 680 ? 244 : 232);
	const effectiveCodeWidth = $derived(
		containerWidth > 0 ? containerWidth - (treeOpen && containerWidth >= 600 ? desktopTreeWidth : 0) : 0
	);
	const wrapLines = $derived(
		wrapOverride !== null
			? wrapOverride
			: isMobile || (effectiveCodeWidth > 0 ? effectiveCodeWidth < 520 : false)
	);

	let untrackedExpandedOverride = $state<boolean | null>(null);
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
	let pendingDiscard = $state<{
		key: string;
		path: string;
		name: string;
		untracked: boolean;
	} | null>(null);
	const busyDiscard = $derived(
		pendingDiscard !== null && mutatingPath === pendingDiscard.key
	);

	$effect(() => {
		if (!pendingDiscard) return;
		return transientOverlayRegistry.register(() => {
			if (!busyDiscard) pendingDiscard = null;
		});
	});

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

	function selectDiffScope(ordinal: number | null): void {
		workspaceStore.selectedCheckpointOrdinal = ordinal;
		mobilePicker = null;
	}

	function onDiffScopeChange(e: Event): void {
		const val = (e.currentTarget as HTMLSelectElement).value;
		if (!val || val === 'uncommitted') {
			selectDiffScope(null);
		} else {
			const parsed = Number(val);
			selectDiffScope(Number.isFinite(parsed) && parsed >= 1 ? parsed : null);
		}
	}

	const machine = $derived(workspaceStore.activeMachineSlug);
	const gitState = $derived(workspaceStore.gitState);
	const worktrees = $derived(gitState?.worktrees ?? []);
	const activeWorktree = $derived(gitState?.active_worktree ?? '');
	const allFiles = $derived(gitState?.files ?? []);
	const activeBranchLabel = $derived.by(() => {
		const wt = worktrees.find((w) => w.path === activeWorktree) ?? worktrees[0];
		return wt?.branch || wt?.name || 'main';
	});
	const activeScopeLabel = $derived(
		selectedOrdinal === null ? 'Uncommitted' : `Turn ${selectedOrdinal}`
	);

	const stagedFiles = $derived(allFiles.filter((f) => f.staged));
	const changedFiles = $derived(allFiles.filter((f) => !f.staged && f.status !== 'U'));
	const untrackedFiles = $derived(allFiles.filter((f) => !f.staged && f.status === 'U'));
	const trackedCount = $derived(stagedFiles.length + changedFiles.length);
	const untrackedExpanded = $derived(
		untrackedExpandedOverride !== null
			? untrackedExpandedOverride
			: trackedCount === 0 && untrackedFiles.length > 0
	);

	$effect(() => {
		void machine;
		void activeWorktree;
		untrackedExpandedOverride = null;
		mobilePicker = null;
		if (!untrack(() => busyDiscard)) {
			pendingDiscard = null;
		}
	});

	$effect(() => {
		const target = pendingDiscard;
		if (!target || busyDiscard) return;
		const stillExists = allFiles.some((f) => !f.staged && f.path === target.path);
		if (!stillExists) {
			pendingDiscard = null;
		}
	});

	$effect(() => {
		if (!isMobile && mobilePicker !== null) {
			mobilePicker = null;
		}
	});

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

	const orderedFiles = $derived<GitFileChange[]>([
		...stagedFiles,
		...changedFiles,
		...untrackedFiles
	]);

	const selectedFileIndex = $derived.by(() => {
		if (!selectedFile) return -1;
		return orderedFiles.findIndex(
			(f) => f.path === selectedFile.path && f.staged === selectedFile.staged
		);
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

	const hasOldLines = $derived(
		computedDiff.hunks.some((h) =>
			h.lines.some((l) => l.oldLine !== null && l.oldLine !== undefined)
		)
	);
	const hasNewLines = $derived(
		computedDiff.hunks.some((h) =>
			h.lines.some((l) => l.newLine !== null && l.newLine !== undefined)
		)
	);
	const singleGutter = $derived(isMobile || !hasOldLines || !hasNewLines);
	const maxDirChars = $derived(
		isMobile
			? 20
			: effectiveCodeWidth > 0
				? Math.max(18, Math.floor((effectiveCodeWidth - 240) / 7.5))
				: 48
	);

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

	function splitFileStemExt(name: string): { stem: string; ext: string } {
		const dot = name.lastIndexOf('.');
		if (dot <= 0 || dot === name.length - 1 || name.length - dot > 8) {
			return { stem: name, ext: '' };
		}
		return { stem: name.slice(0, dot), ext: name.slice(dot) };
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
		commentTarget = null;
		if (isMobile) {
			treeOpenOverride = false;
		}
	}

	async function selectWorktreePath(path: string): Promise<void> {
		if (!busyDiscard) pendingDiscard = null;
		commentTarget = null;
		mobilePicker = null;
		await workspaceStore.refreshGit(path);
		refreshNonce += 1;
	}

	async function onWorktreeChange(e: Event): Promise<void> {
		const target = e.currentTarget as HTMLSelectElement;
		await selectWorktreePath(target.value);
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

	async function executeDiscard(): Promise<void> {
		const target = pendingDiscard;
		if (!target || busyDiscard) return;
		try {
			await runStageAction([target.path], 'discard', target.key);
		} finally {
			pendingDiscard = null;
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
					style:padding-left={`${10 + depth * 10}px`}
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
			{@const nameParts = splitFileStemExt(node.name)}
			{@const isActive = selectedFile?.path === f.path && selectedFile?.staged === f.staged}
			<div class="ws-tree-file-wrap" class:is-active={isActive}>
				<div class="ws-tree-file-row" style:padding-left={`${10 + depth * 10}px`}>
					<button
						type="button"
						class="ws-tree-file-btn"
						onclick={() => selectFile(f)}
						title={f.path}
					>
						<span class="ws-git-status ws-git-status--{f.status.toLowerCase()} ws-mono">
							{f.status}
						</span>
						<span class="ws-tree-file-name ws-mono">
							<span class="ws-tree-file-stem">{nameParts.stem}</span>{#if nameParts.ext}<span class="ws-tree-file-ext">{nameParts.ext}</span>{/if}
						</span>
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
								onclick={() => {
									pendingDiscard = {
										key,
										path: f.path,
										name: node.name,
										untracked: f.status === 'U'
									};
								}}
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
			{#if isMobile && selectedOrdinal === null && allFiles.length > 0}
				<button
					type="button"
					class="ws-files-trigger ws-interactive"
					class:is-active={treeOpen}
					onclick={() => (treeOpenOverride = !treeOpen)}
					aria-expanded={treeOpen}
					title={treeOpen ? 'Hide file list' : `Browse ${allFiles.length} changed files`}
					aria-label={treeOpen ? 'Hide file list' : `Files, ${allFiles.length} changed`}
				>
					<svg
						viewBox="0 0 16 16"
						width="13"
						height="13"
						fill="none"
						stroke="currentColor"
						stroke-width="1.4"
						stroke-linecap="round"
						aria-hidden="true"
					>
						<rect x="2" y="2.5" width="12" height="11" rx="1.5" />
						<path d="M6 2.5v11" />
					</svg>
					<span class="ws-files-trigger-label">Files</span>
					<span class="ws-files-trigger-count ws-tabular">
						{selectedFileIndex >= 0 && allFiles.length > 1
							? `${selectedFileIndex + 1}/${allFiles.length}`
							: allFiles.length}
					</span>
				</button>
			{:else if !isMobile || selectedOrdinal === null}
				<button
					type="button"
					class="ws-tool-icon ws-interactive"
					class:is-active={treeOpen}
					onclick={() => (treeOpenOverride = !treeOpen)}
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
						aria-hidden="true"
					>
						<rect x="2" y="2.5" width="12" height="11" rx="1.5" />
						<path d="M6 2.5v11" />
					</svg>
				</button>
			{/if}

			{#if worktrees.length > 0}
				{#if isMobile}
					<button
						type="button"
						class="ws-diff-picker-btn ws-diff-picker-btn--branch ws-mono ws-interactive"
						class:is-open={mobilePicker === 'branch'}
						onclick={() => (mobilePicker = mobilePicker === 'branch' ? null : 'branch')}
						aria-haspopup="dialog"
						aria-expanded={mobilePicker === 'branch'}
						aria-label="Branch"
						title={branchSyncTooltip || 'Switch branch'}
					>
						<span class="ws-diff-picker-text">{activeBranchLabel}</span>
						<svg
							class="ws-diff-picker-chev"
							viewBox="0 0 16 16"
							width="12"
							height="12"
							fill="none"
							stroke="currentColor"
							stroke-width="1.5"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<path d="M4.5 6.5 8 10l3.5-3.5" />
						</svg>
					</button>
				{:else}
					<span class="ws-select-wrap ws-select-wrap--branch">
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
						<svg
							class="ws-select-chev"
							viewBox="0 0 16 16"
							width="12"
							height="12"
							fill="none"
							stroke="currentColor"
							stroke-width="1.5"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<path d="M4.5 6.5 8 10l3.5-3.5" />
						</svg>
					</span>
				{/if}
			{:else}
				<span class="ws-wt-empty">No repository</span>
			{/if}

			{#if gitState && gitState.ahead > 0 && !(isMobile && readyTurnCheckpoints.length > 0)}
				<span class="ws-ahead-pill ws-tabular" title={branchSyncTooltip}>
					{gitState.ahead} ahead
				</span>
			{/if}

			{#if readyTurnCheckpoints.length > 0}
				{#if isMobile}
					<button
						type="button"
						class="ws-diff-picker-btn ws-diff-picker-btn--scope ws-interactive"
						class:is-open={mobilePicker === 'scope'}
						onclick={() => (mobilePicker = mobilePicker === 'scope' ? null : 'scope')}
						aria-haspopup="dialog"
						aria-expanded={mobilePicker === 'scope'}
						aria-label="Diff scope"
						title="Compare uncommitted changes or a turn checkpoint"
					>
						<span class="ws-diff-picker-text">{activeScopeLabel}</span>
						<svg
							class="ws-diff-picker-chev"
							viewBox="0 0 16 16"
							width="12"
							height="12"
							fill="none"
							stroke="currentColor"
							stroke-width="1.5"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<path d="M4.5 6.5 8 10l3.5-3.5" />
						</svg>
					</button>
				{:else}
					<span class="ws-select-wrap ws-select-wrap--scope">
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
						<svg
							class="ws-select-chev"
							viewBox="0 0 16 16"
							width="12"
							height="12"
							fill="none"
							stroke="currentColor"
							stroke-width="1.5"
							stroke-linecap="round"
							stroke-linejoin="round"
							aria-hidden="true"
						>
							<path d="M4.5 6.5 8 10l3.5-3.5" />
						</svg>
					</span>
				{/if}
			{/if}
		</div>

		<div class="ws-diff-toolbar-right">
			{#if !isMobile || selectedOrdinal !== null || !selectedFile}
				<button
					type="button"
					class="ws-wrap-btn ws-interactive"
					aria-pressed={wrapLines}
					onclick={() => (wrapOverride = !wrapLines)}
					title={wrapLines ? 'Disable line wrap' : 'Wrap long lines'}
				>
					Wrap
				</button>
			{/if}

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
						·
						{#if checkpointDiff.additions > 0}<span class="ws-stat-add">+{checkpointDiff.additions}</span>{/if}
						{#if checkpointDiff.deletions > 0}<span class="ws-stat-del">-{checkpointDiff.deletions}</span>{/if}
						{#if checkpointDiff.additions === 0 && checkpointDiff.deletions === 0}<span>0</span>{/if}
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
									{#if f.additions > 0}<span class="ws-stat-add">+{f.additions}</span>{/if}
									{#if f.deletions > 0}<span class="ws-stat-del">-{f.deletions}</span>{/if}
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
								{#if section.additions > 0}<span class="ws-stat-add">+{section.additions}</span>{/if}
								{#if section.deletions > 0}<span class="ws-stat-del">-{section.deletions}</span>{/if}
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
								<span class="ws-tree-sec-label">Staged · <span class="ws-tabular">{stagedFiles.length}</span></span>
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

					{#if changedFiles.length > 0}
						<div class="ws-tree-section">
							<div class="ws-tree-section-head">
								<span class="ws-tree-sec-label">Changes · <span class="ws-tabular">{changedFiles.length}</span></span>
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
							</div>
							{@render renderTreeNodes(changedTree, 0)}
						</div>
					{/if}

					{#if untrackedFiles.length > 0}
						<div class="ws-tree-section">
							<div class="ws-tree-section-head">
								<button
									type="button"
									class="ws-tree-collapse-btn"
									onclick={() => (untrackedExpandedOverride = !untrackedExpanded)}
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
									<span class="ws-tree-sec-label">
										Untracked · <span class="ws-tabular">{untrackedFiles.length}</span>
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
					{@const fp = splitDiffPath(selectedFile.path)}
					{@const displayDir = formatDiffDirPrefix(fp.dir, maxDirChars)}
					<div class="ws-diff-filebar">
						{#if isMobile && allFiles.length > 1}
							<button
								type="button"
								class="ws-diff-filebar-left ws-diff-filebar-picker ws-interactive"
								onclick={() => (treeOpenOverride = !treeOpen)}
								aria-expanded={treeOpen}
								title={selectedFile.path}
							>
								<span class="ws-git-status ws-git-status--{selectedFile.status.toLowerCase()} ws-mono">
									{selectedFile.status}
								</span>
								<span class="ws-diff-filepath ws-mono">
									{#if displayDir}<span class="ws-diff-filedir">{displayDir}</span>{/if}<span class="ws-diff-filename">{fp.name}</span>
								</span>
								{#if selectedFile.staged}
									<span class="ws-staged-pill">Staged</span>
								{/if}
							</button>
						{:else}
							<div class="ws-diff-filebar-left">
								<span class="ws-git-status ws-git-status--{selectedFile.status.toLowerCase()} ws-mono">
									{selectedFile.status}
								</span>
								<span class="ws-diff-filepath ws-mono" title={selectedFile.path}>
									{#if displayDir}<span class="ws-diff-filedir">{displayDir}</span>{/if}<span class="ws-diff-filename">{fp.name}</span>
								</span>
								{#if selectedFile.staged}
									<span class="ws-staged-pill">Staged</span>
								{/if}
							</div>
						{/if}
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
							{#if isMobile}
								<button
									type="button"
									class="ws-wrap-btn ws-wrap-btn--filebar ws-interactive"
									aria-pressed={wrapLines}
									onclick={() => (wrapOverride = !wrapLines)}
									title={wrapLines ? 'Disable line wrap' : 'Wrap long lines'}
								>
									Wrap
								</button>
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
									class="ws-mini-btn ws-interactive"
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
													class:is-single-gutter={singleGutter}
													class:is-touch-tappable={isMobile}
													class:is-comment-open={commentTarget?.key === rowKey}
													class:ws-diff-line-add={line.kind === 'add'}
													class:ws-diff-line-del={line.kind === 'del'}
												>
													{#if singleGutter}
														<span class="ws-ln ws-tabular">{line.newLine ?? line.oldLine ?? ''}</span>
													{:else}
														<span class="ws-ln ws-tabular">{line.oldLine ?? ''}</span>
														<span class="ws-ln ws-tabular">{line.newLine ?? ''}</span>
													{/if}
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

	{#if isMobile && mobilePicker !== null}
		<div
			class="ws-diff-sheet-backdrop"
			role="dialog"
			aria-modal="true"
			aria-label={mobilePicker === 'branch' ? 'Select branch' : 'Select diff scope'}
			tabindex="-1"
			onclick={(e) => {
				if (e.target === e.currentTarget) mobilePicker = null;
			}}
			onkeydown={(e) => {
				if (e.key === 'Escape') {
					e.preventDefault();
					mobilePicker = null;
				}
			}}
		>
			<div class="ws-diff-sheet">
				<div class="ws-diff-sheet-handle" aria-hidden="true"></div>
				<div class="ws-diff-sheet-head">
					<span class="ws-diff-sheet-title">
						{mobilePicker === 'branch' ? 'Branch' : 'Diff scope'}
					</span>
					<button
						type="button"
						class="ws-diff-sheet-close ws-interactive"
						aria-label="Close"
						onclick={() => (mobilePicker = null)}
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
				</div>
				<div class="ws-diff-sheet-list ws-scroll">
					{#if mobilePicker === 'branch'}
						{#each worktrees as wt (wt.path)}
							{@const selected = wt.path === activeWorktree}
							<button
								type="button"
								class="ws-diff-sheet-opt ws-interactive"
								class:is-selected={selected}
								aria-pressed={selected}
								onclick={() => void selectWorktreePath(wt.path)}
							>
								<span class="ws-diff-sheet-opt-label ws-mono">{wt.branch || wt.name}</span>
								{#if selected}
									<svg
										class="ws-diff-sheet-check"
										viewBox="0 0 16 16"
										width="14"
										height="14"
										fill="none"
										stroke="currentColor"
										stroke-width="1.8"
										stroke-linecap="round"
										stroke-linejoin="round"
										aria-hidden="true"
									>
										<path d="M3.5 8.5 6.5 11.5 12.5 5" />
									</svg>
								{/if}
							</button>
						{/each}
					{:else}
						<button
							type="button"
							class="ws-diff-sheet-opt ws-interactive"
							class:is-selected={selectedOrdinal === null}
							aria-pressed={selectedOrdinal === null}
							onclick={() => selectDiffScope(null)}
						>
							<span class="ws-diff-sheet-opt-label">Uncommitted</span>
							{#if selectedOrdinal === null}
								<svg
									class="ws-diff-sheet-check"
									viewBox="0 0 16 16"
									width="14"
									height="14"
									fill="none"
									stroke="currentColor"
									stroke-width="1.8"
									stroke-linecap="round"
									stroke-linejoin="round"
									aria-hidden="true"
								>
									<path d="M3.5 8.5 6.5 11.5 12.5 5" />
								</svg>
							{/if}
						</button>
						{#each [...readyTurnCheckpoints].reverse() as cp, idx (cp.ordinal)}
							{@const selected = selectedOrdinal === cp.ordinal}
							<button
								type="button"
								class="ws-diff-sheet-opt ws-interactive"
								class:is-selected={selected}
								aria-pressed={selected}
								onclick={() => selectDiffScope(cp.ordinal)}
							>
								<span class="ws-diff-sheet-opt-label">
									{idx === 0 ? `Latest turn (Turn ${cp.ordinal})` : `Turn ${cp.ordinal}`}
								</span>
								{#if selected}
									<svg
										class="ws-diff-sheet-check"
										viewBox="0 0 16 16"
										width="14"
										height="14"
										fill="none"
										stroke="currentColor"
										stroke-width="1.8"
										stroke-linecap="round"
										stroke-linejoin="round"
										aria-hidden="true"
									>
										<path d="M3.5 8.5 6.5 11.5 12.5 5" />
									</svg>
								{/if}
							</button>
						{/each}
					{/if}
				</div>
			</div>
		</div>
	{/if}

	<ConfirmDialog
		open={pendingDiscard !== null}
		title={pendingDiscard ? `Discard ${pendingDiscard.name}?` : 'Discard changes?'}
		description={pendingDiscard
			? discardFileChangesDescription(pendingDiscard.path, pendingDiscard.untracked)
			: undefined}
		confirmLabel="Discard"
		busyLabel="Discarding…"
		tone="danger"
		busy={busyDiscard}
		testid="ws-confirm-discard-file"
		onconfirm={() => void executeDiscard()}
		onclose={() => {
			if (!busyDiscard) pendingDiscard = null;
		}}
	/>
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

	/* Aligned 48px desktop header rail matching LeftRail and TopHeader */
	.ws-diff-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		flex: none;
		padding: 0 12px;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--ws-border-strong);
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
		width: var(--ws-btn-sm-h, 28px);
		height: var(--ws-btn-sm-h, 28px);
		box-sizing: border-box;
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.ws-tool-icon.is-active {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-hairline);
		color: var(--ws-ink);
	}

	.ws-files-trigger {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 4px;
		height: var(--ws-btn-sm-h, 28px);
		box-sizing: border-box;
		padding: 0 8px;
		flex: none;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-files-trigger.is-active {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-border-hover);
		color: var(--ws-ink);
	}

	.ws-files-trigger-count {
		font-size: 11px;
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.ws-diff-picker-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		height: 36px;
		box-sizing: border-box;
		padding: 0 9px 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		line-height: 1;
		min-width: 0;
		cursor: pointer;
	}

	.ws-diff-picker-btn::after {
		content: '';
		position: absolute;
		inset: -4px 0;
	}

	.ws-diff-picker-btn.is-open {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-border-hover);
	}

	.ws-diff-picker-btn--branch {
		flex: 0 1 auto;
		min-width: 60px;
		max-width: 112px;
	}

	.ws-diff-picker-btn--scope {
		flex: 1 1 auto;
		min-width: 100px;
	}

	.ws-diff-picker-text {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		text-align: left;
	}

	.ws-diff-picker-chev {
		flex: none;
		color: var(--ws-ink-2);
	}

	.ws-select-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
		min-width: 0;
	}

	.ws-select-wrap--branch {
		flex: 0 1 168px;
		min-width: 72px;
		max-width: 200px;
	}

	.ws-select-wrap--scope {
		flex: 0 1 148px;
		min-width: 112px;
		max-width: 176px;
	}

	.ws-select-chev {
		position: absolute;
		right: 7px;
		color: var(--ws-ink-2);
		pointer-events: none;
		flex: none;
	}

	.ws-wt-select {
		appearance: none;
		-webkit-appearance: none;
		width: 100%;
		min-width: 0;
		height: var(--ws-btn-sm-h, 28px);
		box-sizing: border-box;
		padding: 0 24px 0 9px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background-color: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font-size: 12px;
		line-height: normal;
		cursor: pointer;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-wt-select:focus-visible {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ws-wt-empty {
		font-size: 12px;
		color: var(--ws-ink-3);
	}

	.ws-ahead-pill {
		flex: none;
		display: inline-flex;
		align-items: center;
		height: 22px;
		padding: 0 7px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-surface-subtle);
		font-size: 11px;
		font-weight: 500;
		color: var(--ws-ink-2);
		white-space: nowrap;
	}

	.ws-wrap-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-sm-h, 28px);
		box-sizing: border-box;
		padding: 0 10px;
		flex: none;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-wrap-btn[aria-pressed='true'] {
		background: var(--ws-toggle-active-bg, var(--ws-surface-subtle));
		border-color: var(--ws-toggle-active-border, var(--ws-border-hover));
		color: var(--ws-toggle-active-ink, var(--ws-ink));
	}

	.ws-seg-mini {
		display: inline-flex;
		align-items: center;
		height: var(--ws-btn-sm-h, 28px);
		box-sizing: border-box;
		padding: 2px;
		gap: 2px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-seg-track-bg);
		box-shadow: inset 0 0 0 1px var(--ws-hairline);
	}

	.ws-seg-mini-btn {
		height: calc(var(--ws-btn-sm-h, 28px) - 4px);
		padding: 0 8px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-seg-mini-btn[aria-pressed='true'] {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-tool-icon:hover,
		.ws-files-trigger:hover,
		.ws-diff-picker-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
			border-color: var(--ws-border-hover);
		}
		.ws-wt-select:hover {
			border-color: var(--ws-border-hover);
		}
		.ws-wrap-btn:not([aria-pressed='true']):hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ws-wrap-btn[aria-pressed='true']:hover {
			border-color: var(--ws-accent);
		}
		.ws-seg-mini-btn:hover {
			color: var(--ws-ink);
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
		overscroll-behavior: contain;
		background: var(--ws-chrome-bg);
		border-bottom: 1px solid var(--ws-hairline);
		padding: 0 0 8px;
	}

	@container (min-width: 600px) {
		.ws-diff-main {
			flex-direction: row;
		}
		.ws-diff-tree {
			width: 232px;
			max-height: none;
			height: 100%;
			border-bottom: 0;
			border-right: 1px solid var(--ws-hairline);
		}
	}

	@container (min-width: 680px) {
		.ws-diff-tree {
			width: 244px;
		}
	}

	.ws-tree-section {
		padding-bottom: 6px;
	}

	.ws-tree-section + .ws-tree-section {
		border-top: 1px solid var(--ws-hairline);
	}

	.ws-tree-section-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: nowrap;
		gap: 6px;
		height: 40px;
		min-height: 40px;
		margin-bottom: 4px;
		padding: 0 10px 0 12px;
		box-sizing: border-box;
		border-bottom: 1px solid var(--ws-hairline);
		font-size: 11px;
		font-weight: 600;
		letter-spacing: 0.04em;
		text-transform: uppercase;
		color: var(--ws-ink-2);
	}

	.ws-tree-sec-label {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-tree-collapse-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: var(--ws-btn-sm-h, 28px);
		padding: 0 4px 0 0;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: inherit;
		font: inherit;
		letter-spacing: inherit;
		text-transform: inherit;
		white-space: nowrap;
		overflow: hidden;
		cursor: pointer;
	}

	.ws-tree-sec-act {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		flex-shrink: 0;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font-family: var(--hk-font-sans);
		font-size: 12px;
		font-weight: 500;
		letter-spacing: 0;
		text-transform: none;
		white-space: nowrap;
		cursor: pointer;
	}

	.ws-tree-dir {
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
		height: 30px;
		padding-right: 14px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		text-align: left;
		cursor: pointer;
	}

	.ws-tree-chev {
		flex: none;
		color: var(--ws-ink-2);
		transform: rotate(0deg);
		transition: transform 140ms var(--ws-ease-out);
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
		padding-left: 4px;
		font-size: 11px;
		color: var(--ws-ink-2);
	}

	.ws-tree-file-wrap {
		min-width: 0;
		width: 100%;
		box-sizing: border-box;
	}

	.ws-tree-file-wrap.is-active > .ws-tree-file-row {
		background: var(--ws-selected-row-bg);
	}

	.ws-tree-file-row {
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
		min-height: 32px;
		padding-right: 14px;
	}

	.ws-tree-file-btn {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 32px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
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
		color: var(--ws-accent);
	}

	.ws-tree-file-name {
		display: flex;
		align-items: baseline;
		flex: 1 1 auto;
		min-width: 0;
		font-size: 12px;
	}

	.ws-tree-file-stem {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-tree-file-ext {
		flex: 0 0 auto;
		white-space: nowrap;
	}

	.ws-tree-file-stats {
		display: inline-flex;
		gap: 4px;
		flex: none;
		flex-shrink: 0;
		margin-left: auto;
		padding-left: 4px;
		white-space: nowrap;
		font-size: 11px;
		font-variant-numeric: tabular-nums;
	}

	.ws-stat-add {
		color: var(--ws-diff-add-ink);
		font-variant-numeric: tabular-nums;
		font-weight: 500;
	}

	.ws-stat-del {
		color: var(--ws-diff-del-ink);
		font-variant-numeric: tabular-nums;
		font-weight: 500;
	}

	.ws-tree-file-actions {
		display: none;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.ws-tree-file-wrap.is-active .ws-tree-file-actions,
	.ws-tree-file-row:focus-within .ws-tree-file-actions {
		display: inline-flex;
	}

	.ws-file-act {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--ws-btn-sm-h, 28px);
		height: var(--ws-btn-sm-h, 28px);
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-tree-collapse-btn:hover {
			color: var(--ws-ink);
		}
		.ws-tree-sec-act:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ws-tree-dir:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ws-tree-file-row:hover {
			background: var(--ws-hover-canvas);
		}
		.ws-tree-file-row:hover .ws-tree-file-actions {
			display: inline-flex;
		}
		.ws-tree-file-row:hover .ws-tree-file-stats {
			display: none;
		}
		.ws-file-act:hover {
			background: var(--hk-active);
			color: var(--ws-ink);
		}
		.ws-file-act--danger:hover {
			background: var(--hk-err-wash);
			color: var(--hk-err);
		}
	}

	.ws-mini-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-mini-btn:hover {
			background: var(--ws-surface-subtle);
			border-color: var(--ws-border-hover);
		}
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
		height: 40px;
		min-height: 40px;
		box-sizing: border-box;
		flex: none;
		padding: 0 12px;
		background: var(--ws-canvas-bg);
		border-bottom: 1px solid var(--ws-hairline);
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

	.ws-diff-filebar-picker {
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		color: inherit;
		text-align: left;
		cursor: pointer;
	}

	.ws-diff-filebar-right {
		flex: none;
	}

	.ws-diff-filepath {
		display: flex;
		align-items: baseline;
		min-width: 0;
		font-size: 12px;
		color: var(--ws-ink);
		overflow: hidden;
		white-space: nowrap;
	}

	.ws-diff-filedir {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		color: var(--ws-ink-2);
	}

	.ws-diff-filename {
		flex: 0 0 auto;
		color: var(--ws-ink);
		font-weight: 500;
		max-width: 100%;
		overflow: hidden;
		text-overflow: ellipsis;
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
		overscroll-behavior: contain;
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
		color: var(--ws-ink-3);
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
		background: var(--ws-surface-subtle);
		border-top: 1px solid var(--ws-hairline);
		border-bottom: 1px solid var(--ws-hairline);
		font-size: 11px;
		color: var(--ws-ink-2);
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
		position: relative;
		display: grid;
		grid-template-columns: 36px 36px 16px minmax(0, 1fr);
		align-items: start;
		min-height: 24px;
	}

	.ws-u-row.is-single-gutter {
		grid-template-columns: 36px 16px minmax(0, 1fr);
	}

	.ws-u-row.is-touch-tappable {
		min-height: 22px;
		cursor: pointer;
	}

	.ws-u-row.is-comment-open {
		box-shadow: inset 0 0 0 999px var(--ws-hover-canvas);
	}

	.ws-ln {
		padding: 2px 8px 2px 4px;
		text-align: right;
		font-size: 11px;
		line-height: 18px;
		color: var(--ws-ink-2);
		user-select: none;
	}

	.ws-diff-line-add .ws-ln,
	.ws-diff-line-del .ws-ln {
		color: var(--ws-ink-2);
	}

	.ws-sign {
		padding: 2px 0;
		text-align: center;
		font-size: 12px;
		line-height: 18px;
		font-weight: 600;
		user-select: none;
	}

	.ws-u-row.is-touch-tappable .ws-ln,
	.ws-u-row.is-touch-tappable .ws-sign {
		padding-top: 2px;
		padding-bottom: 2px;
	}

	.ws-comment-trigger {
		position: absolute;
		left: 4px;
		top: 1px;
		z-index: 2;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		border: 1px solid var(--ws-border-strong);
		border-radius: 5px;
		background: var(--ws-elevated-bg);
		color: var(--ws-accent);
		font-family: var(--hk-font-mono);
		font-size: 13px;
		font-weight: 600;
		line-height: 1;
		opacity: 0;
		pointer-events: none;
		cursor: pointer;
		box-shadow: var(--ws-elevated-shadow);
	}

	.ws-comment-trigger:focus-visible,
	.ws-comment-trigger.is-open {
		opacity: 1;
		pointer-events: auto;
	}

	.ws-comment-trigger.is-open {
		background: var(--ws-status-working-wash);
		border-color: color-mix(in srgb, var(--ws-accent) 35%, transparent);
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-u-row:hover {
			box-shadow: inset 0 0 0 999px var(--ws-hover-canvas);
		}
		.ws-u-row:hover .ws-comment-trigger,
		.ws-s-row:hover .ws-comment-trigger {
			opacity: 1;
			pointer-events: auto;
		}
		.ws-comment-trigger:hover {
			background: var(--ws-status-working-wash);
			border-color: color-mix(in srgb, var(--ws-accent) 35%, transparent);
		}
	}

	.ws-s-right .ws-comment-trigger {
		position: static;
		width: 22px;
		height: 22px;
		margin: 0 auto;
		box-shadow: none;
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
		min-height: 22px;
		padding: 2px 12px 2px 4px;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		line-height: 18px;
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
		width: var(--ws-btn-sm-h, 28px);
		height: var(--ws-btn-sm-h, 28px);
		flex: none;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: 16px;
		line-height: 1;
		cursor: pointer;
	}

	.ws-inline-comment-input {
		box-sizing: border-box;
		width: 100%;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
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
		color: var(--ws-ink-3);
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
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 12px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-comment-btn--primary {
		border-color: var(--ws-invert-bg);
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	.ws-comment-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.ws-comment-btn--primary:disabled {
		opacity: 1;
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, var(--ws-btn-disabled-border));
	}

	.ws-commit-bar {
		flex: none;
		flex-shrink: 0;
		padding: 10px 12px max(10px, env(safe-area-inset-bottom, 0px));
		background: var(--ws-chrome-bg);
		border-top: 1px solid var(--ws-hairline);
	}

	.ws-commit-msg {
		margin-bottom: 6px;
		font-size: 12px;
		color: var(--ws-diff-add-ink);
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
		height: var(--ws-btn-md-h, 34px);
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 13px;
	}

	.ws-commit-input::placeholder {
		color: var(--ws-ink-3);
	}

	.ws-commit-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-md-h, 34px);
		padding: 0 14px;
		flex: none;
		border: 1px solid var(--ws-invert-bg);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		cursor: pointer;
	}

	.ws-commit-btn:disabled {
		opacity: 1;
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, var(--ws-btn-disabled-border));
		cursor: not-allowed;
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-inline-comment-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ws-comment-btn:hover:not(:disabled) {
			background: var(--ws-surface-subtle);
		}
		.ws-comment-btn--primary:hover:not(:disabled) {
			background: var(--ws-invert-bg);
			opacity: 0.9;
		}
		.ws-commit-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
	}

	@media (pointer: coarse) {
		.ws-wt-select,
		.ws-commit-input,
		.ws-inline-comment-input {
			font-size: 16px;
		}
	}

	/* Mobile & touch refinements */
	@media (max-width: 767.98px), (hover: none) {
		.ws-inline-comment-hint {
			display: none;
		}
	}

	@media (max-width: 767.98px) {
		.ws-diff-toolbar {
			height: 48px;
			padding: 0 16px;
			gap: 6px;
			background: var(--ws-canvas-bg);
			border-bottom: 1px solid var(--ws-hairline);
		}

		.ws-diff-toolbar-left,
		.ws-diff-toolbar-right {
			gap: 6px;
		}

		.ws-diff-filebar {
			height: 42px;
			min-height: 42px;
			padding: 0 16px;
			gap: 8px;
		}

		.ws-diff-filebar-right {
			gap: 6px;
		}

		.ws-files-trigger {
			height: 36px;
			padding: 0 9px;
			gap: 5px;
			font-size: 12px;
		}

		.ws-files-trigger::after {
			content: '';
			position: absolute;
			inset: -4px 0;
		}

		.ws-tool-icon {
			position: relative;
			width: 36px;
			height: 36px;
			border-color: var(--ws-border-strong);
			background: var(--ws-elevated-bg);
			color: var(--ws-ink-2);
		}

		.ws-tool-icon::after {
			content: '';
			position: absolute;
			inset: -4px;
		}

		.ws-tool-icon.is-active {
			background: var(--ws-surface-subtle);
			border-color: var(--ws-border-hover);
			color: var(--ws-ink);
		}

		.ws-wrap-btn {
			position: relative;
			height: 36px;
			padding: 0 10px;
			font-size: 12px;
		}

		.ws-wrap-btn::after {
			content: '';
			position: absolute;
			inset: -4px 0;
		}

		.ws-wrap-btn--filebar,
		.ws-mini-btn {
			position: relative;
			min-height: 30px;
			height: 30px;
			min-width: 0;
			padding: 0 9px;
			border-radius: var(--ws-radius-btn-sm, 6px);
			font-size: 12px;
			font-weight: 500;
		}

		.ws-wrap-btn--filebar::after,
		.ws-mini-btn::after {
			content: '';
			position: absolute;
			inset: -7px -2px;
		}

		.ws-hunk-head {
			padding: 6px 16px;
		}

		.ws-diff-truncated {
			padding: 8px 16px;
		}

		.ws-cp-summary,
		.ws-cp-file-row,
		.ws-cp-trunc,
		.ws-cp-patch-file-head,
		.ws-cp-hunk-head,
		.ws-cp-line {
			padding-left: 16px;
			padding-right: 16px;
		}

		.ws-diff-tree {
			max-height: min(44dvh, 280px);
			padding: 0 0 8px;
		}

		.ws-tree-section-head {
			padding: 0 16px;
		}

		.ws-tree-collapse-btn,
		.ws-tree-sec-act {
			min-height: 36px;
			height: 36px;
			font-size: 12px;
		}

		.ws-tree-file-row {
			min-height: 40px;
		}

		.ws-tree-file-btn {
			min-height: 40px;
		}

		.ws-tree-file-actions {
			display: inline-flex;
			gap: 4px;
		}

		.ws-file-act {
			width: 36px;
			height: 36px;
		}

		.ws-mini-btn,
		.ws-comment-btn {
			min-height: 36px;
			height: 36px;
			font-size: 12px;
		}

		.ws-commit-bar {
			padding: 10px 16px max(10px, env(safe-area-inset-bottom, 0px));
		}

		.ws-commit-input,
		.ws-commit-btn {
			min-height: 40px;
			height: 40px;
		}

		.ws-inline-comment-close {
			width: 36px;
			height: 36px;
		}

		/* Collapse diff gutter to single 32px line-number + 16px sign column on mobile */
		.ws-u-row,
		.ws-u-row.is-single-gutter {
			grid-template-columns: 32px 16px minmax(0, 1fr);
		}

		.ws-comment-trigger {
			display: none;
		}
	}

	.ws-cp-view {
		flex: 1 1 auto;
		min-height: 0;
		overflow: auto;
		overscroll-behavior: contain;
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
		color: var(--ws-ink-2);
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
		font-weight: 600;
		user-select: none;
	}

	.ws-cp-line.is-add .ws-cp-sigil {
		color: var(--ws-diff-add-ink);
	}

	.ws-cp-line.is-del .ws-cp-sigil {
		color: var(--ws-diff-del-ink);
	}

	.ws-cp-code {
		flex: 1 1 auto;
		min-width: 0;
	}

	.ws-diff-sheet-backdrop {
		position: fixed;
		inset: 0;
		z-index: 60;
		display: flex;
		align-items: flex-end;
		justify-content: center;
		background: var(--ws-modal-scrim);
		animation: wsDiffFadeIn 180ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}

	.ws-diff-sheet {
		width: 100%;
		max-height: min(68dvh, 420px);
		display: flex;
		flex-direction: column;
		border-radius: 16px 16px 0 0;
		background: var(--ws-pop-bg);
		border-top: 1px solid var(--ws-border-strong);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
		animation: wsDiffSheetUp 260ms var(--ws-ease-drawer, cubic-bezier(0.32, 0.72, 0, 1));
	}

	.ws-diff-sheet-handle {
		width: 36px;
		height: 4px;
		border-radius: 999px;
		background: var(--ws-sheet-handle-bg);
		margin: 10px auto 4px;
		flex: none;
	}

	.ws-diff-sheet-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 16px 10px;
		border-bottom: 1px solid var(--ws-hairline);
		flex: none;
	}

	.ws-diff-sheet-title {
		font-size: 14px;
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ws-diff-sheet-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		margin-right: -6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.ws-diff-sheet-list {
		display: flex;
		flex-direction: column;
		gap: 4px;
		padding: 10px 16px max(16px, env(safe-area-inset-bottom, 0px));
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.ws-diff-sheet-opt {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		width: 100%;
		min-height: 44px;
		padding: 8px 12px;
		box-sizing: border-box;
		border: 1px solid transparent;
		border-radius: 10px;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 14px;
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}

	.ws-diff-sheet-opt.is-selected {
		background: var(--ws-sheet-selected-bg);
		border-color: var(--ws-sheet-selected-border);
	}

	.ws-diff-sheet-opt-label {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-diff-sheet-check {
		flex: none;
		color: var(--ws-accent);
	}

	@keyframes wsDiffFadeIn {
		from {
			opacity: 0;
		}
		to {
			opacity: 1;
		}
	}

	@keyframes wsDiffSheetUp {
		from {
			opacity: 0;
			transform: translateY(20px);
		}
		to {
			opacity: 1;
			transform: translateY(0);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.ws-diff-sheet-backdrop,
		.ws-diff-sheet {
			animation-duration: 140ms;
		}
		@keyframes wsDiffSheetUp {
			from {
				opacity: 0;
				transform: none;
			}
			to {
				opacity: 1;
				transform: none;
			}
		}
	}
</style>
