<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { workspaceHost } from '$lib/workspace/host';
	import { crumbMenu, fileTabMenu } from '$lib/workspace/inspectorContextMenus';
	import { isMermaidFileName } from '$lib/workspace/diagrams';
	import {
		buildFallbackBreadcrumbs,
		buildReposeCpCommand,
		extractMarkdownHeadings,
		fileBaseName,
		fsBlobCache,
		isCsvOrTsvName,
		isJsonOrJsonlName
	} from '$lib/workspace/fs';
	import { deskSession } from '$lib/workspace/deskSession.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { machineWakeWords } from '$lib/workspace/machineState';
	import type {
		FileViewMode,
		FsBreadcrumb,
		FsEntry,
		FsKind,
		FsResponse,
		OpenFileTab
	} from '$lib/workspace/types';
	import Icons, { type IconName } from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import FileCodeView from './file/FileCodeView.svelte';
	import FileDiagramView from './file/FileDiagramView.svelte';
	import FileFolderView from './file/FileFolderView.svelte';
	import FileMarkdownView from './file/FileMarkdownView.svelte';
	import FileMediaView from './file/FileMediaView.svelte';
	import FileStructuredView from './file/FileStructuredView.svelte';
	import FileTreeDrawer from './file/FileTreeDrawer.svelte';

	const MAX_RAW_BYTES = 50 * 1024 * 1024;
	const DIR_PAGE_SIZE = 500;
	const PROTECTED_BODY = 'Secret and key files stay on the machine and cannot open in Workspace.';

	let {
		isMobile = false,
		fullWidth = false,
		onToggleFullWidth,
		onClose
	}: {
		isMobile?: boolean;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
	} = $props();

	let loading = $state(false);
	let loadingMore = $state(false);
	let data = $state<FsResponse | null>(null);
	let fsError = $state<{
		status: number;
		code?: string;
		message: string;
		displayPath?: string;
		parentPath?: string;
		breadcrumbs?: FsBreadcrumb[];
	} | null>(null);
	let showHidden = $state(false);
	let wordWrap = $state(true);
	let treeOpen = $state(false);
	let copiedContent = $state(false);
	let copiedPath = $state(false);
	let waking = $state(false);
	let refreshTick = $state(0);
	let lastKnownHomeDir = $state('');

	let mdTocOpen = $state(false);
	let mdTocAnchorEl = $state<HTMLDivElement | null>(null);
	let markdownViewRef = $state<{ jumpToHeading: (slug: string) => void } | null>(null);
	let crumbBarEl = $state<HTMLDivElement | null>(null);
	let crumbBarWidth = $state(0);

	const machine = $derived(workspaceStore.activeMachineSlug);
	const activeMachine = $derived(workspaceStore.activeMachine);
	const isResting = $derived(Boolean(activeMachine?.resting));
	const words = $derived(machineWakeWords(activeMachine));
	const isStopped = $derived(
		activeMachine?.state === 'stopped' || activeMachine?.state === 'destroyed'
	);
	const isRemoteUnavailable = $derived(
		Boolean(
			activeMachine &&
				!workspaceHost.isRemoteMachineReachable(activeMachine, workspaceStore.health?.mode)
		)
	);

	const tabs = $derived(workspaceStore.openFileTabs);
	const activeTab = $derived<OpenFileTab | undefined>(workspaceStore.activeFileTab);
	const activeTabId = $derived(activeTab?.id ?? null);
	const activeTabPath = $derived(activeTab?.path ?? '');
	const activeTabWorktree = $derived(activeTab?.worktree);

	const csvDelimiter = $derived(data?.kind === 'text' ? isCsvOrTsvName(data.name) : null);
	const jsonFlavor = $derived(data?.kind === 'text' ? isJsonOrJsonlName(data.name) : null);
	const isMermaidFile = $derived(data?.kind === 'text' ? isMermaidFileName(data.name) : false);
	const hasGitDiff = $derived(
		Boolean(data && data.kind !== 'dir' && data.git_status && data.git_rel_path)
	);

	function defaultModeFor(res: FsResponse | null): FileViewMode {
		if (!res) return 'code';
		if (res.kind === 'markdown' || res.kind === 'svg') return 'preview';
		if (res.kind === 'html') return 'code';
		if (res.kind === 'text') {
			if (isMermaidFileName(res.name)) return 'preview';
			if (isCsvOrTsvName(res.name)) return 'table';
			if (isJsonOrJsonlName(res.name)) return 'tree';
		}
		return 'code';
	}

	const effectiveMode = $derived.by<FileViewMode>(() => {
		if (!data) return 'code';
		const req = activeTab?.viewMode;
		if (req === 'diff' && hasGitDiff) return 'diff';
		if (data.kind === 'markdown' || data.kind === 'svg' || data.kind === 'html' || isMermaidFile) {
			if (req === 'preview' || req === 'code') return req;
			return defaultModeFor(data);
		}
		if (csvDelimiter) {
			if (req === 'table' || req === 'raw') return req;
			return 'table';
		}
		if (jsonFlavor) {
			if (req === 'tree' || req === 'raw') return req;
			return 'tree';
		}
		return 'code';
	});

	const hasModeToggle = $derived(
		Boolean(
			data &&
				!fsError &&
				(data.kind === 'markdown' ||
					data.kind === 'svg' ||
					data.kind === 'html' ||
					isMermaidFile ||
					csvDelimiter ||
					jsonFlavor ||
					hasGitDiff)
		)
	);

	const mdHeadings = $derived(
		data && !fsError && data.kind === 'markdown' && effectiveMode === 'preview'
			? extractMarkdownHeadings(data.content ?? '')
			: []
	);

	const isProtectedError = $derived(
		Boolean(
			fsError &&
				fsError.status === 403 &&
				(fsError.code === 'sensitive_file_blocked' || fsError.code === 'outside_allowed_roots')
		)
	);

	const canCopyContents = $derived(
		Boolean(
			data &&
				!fsError &&
				(data.kind === 'text' ||
					data.kind === 'markdown' ||
					data.kind === 'svg' ||
					data.kind === 'html') &&
				typeof data.content === 'string'
		)
	);

	const canDownload = $derived(
		Boolean(
			data &&
				!fsError &&
				data.kind !== 'dir' &&
				data.size_bytes <= MAX_RAW_BYTES
		)
	);

	const showWrapToggle = $derived(
		Boolean(
			data &&
				!fsError &&
				data.kind !== 'dir' &&
				(effectiveMode === 'code' ||
					effectiveMode === 'raw' ||
					effectiveMode === 'diff') &&
				(data.kind === 'text' ||
					data.kind === 'markdown' ||
					data.kind === 'svg' ||
					data.kind === 'html')
		)
	);

	const fallbackPathInfo = $derived(
		buildFallbackBreadcrumbs(activeTab?.path || '', {
			homeDir: lastKnownHomeDir || undefined,
			worktreePath: activeTab?.worktree || workspaceStore.activeWorktreePath,
			outsideAllowed: fsError?.code === 'outside_allowed_roots'
		})
	);

	const displayPath = $derived(
		data?.display_path || fsError?.displayPath || fallbackPathInfo.displayPath || '~'
	);

	const activeBreadcrumbs = $derived.by<FsBreadcrumb[]>(() => {
		if (data && data.breadcrumbs.length > 0) return data.breadcrumbs;
		if (fsError?.breadcrumbs && fsError.breadcrumbs.length > 0) return fsError.breadcrumbs;
		if (fsError && fallbackPathInfo.crumbs.length > 0) return fallbackPathInfo.crumbs;
		return [];
	});

	const resolvedErrorParent = $derived.by<string | null>(() => {
		if (fsError?.code === 'outside_allowed_roots') return null;
		if (fsError?.parentPath !== undefined) return fsError.parentPath || null;
		return fallbackPathInfo.parentPath;
	});

	type DesktopCrumbItem =
		| { kind: 'crumb'; name: string; path: string; isRoot: boolean; isLast: boolean }
		| { kind: 'ellipsis'; path: string; title: string };

	const visibleDesktopCrumbs = $derived.by<DesktopCrumbItem[]>(() => {
		const list = activeBreadcrumbs;
		if (list.length === 0) return [];
		const shouldCollapse =
			list.length >= 5 || (list.length === 4 && crumbBarWidth > 0 && crumbBarWidth < 290);
		if (shouldCollapse) {
			const collapsed = list.slice(1, list.length - 2);
			const parentIdx = list.length - 2;
			const lastIdx = list.length - 1;
			const target = collapsed[collapsed.length - 1];
			return [
				{ kind: 'crumb', name: list[0].name, path: list[0].path, isRoot: true, isLast: false },
				{
					kind: 'ellipsis',
					path: target.path,
					title: collapsed.map((c) => c.name).join(' / ')
				},
				{
					kind: 'crumb',
					name: list[parentIdx].name,
					path: list[parentIdx].path,
					isRoot: false,
					isLast: false
				},
				{
					kind: 'crumb',
					name: list[lastIdx].name,
					path: list[lastIdx].path,
					isRoot: false,
					isLast: true
				}
			];
		}
		return list.map((c, idx) => ({
			kind: 'crumb',
			name: c.name,
			path: c.path,
			isRoot: idx === 0,
			isLast: idx === list.length - 1
		}));
	});

	const mobileTitle = $derived(
		data?.name || activeTab?.name || fileBaseName(activeTab?.path || machine || 'Files')
	);

	const mobileBackLabel = $derived(
		workspaceStore.mobileTab === 'chat' ? 'Chat' : 'Back'
	);

	const mobileParentCrumb = $derived.by<{
		head: string;
		tail: string;
		full: string;
		path: string | null;
	}>(() => {
		const crumbs = activeBreadcrumbs;
		if (crumbs.length > 1) {
			const parents = crumbs.slice(0, -1);
			const parentTarget = fsError
				? resolvedErrorParent
				: parents[parents.length - 1]?.path || data?.parent_path || null;
			const full = parents.map((c) => c.name).join('/');
			if (parents.length === 1) {
				return { head: parents[0].name, tail: '', full, path: parentTarget };
			}
			return {
				head: parents
					.slice(0, -1)
					.map((c) => c.name)
					.join('/'),
				tail: `/${parents[parents.length - 1].name}`,
				full,
				path: parentTarget
			};
		}
		if (crumbs.length === 1) {
			return { head: crumbs[0].name, tail: '', full: crumbs[0].name, path: null };
		}
		const clean = displayPath.replace(/\/+$/, '');
		const idx = clean.lastIndexOf('/');
		if (idx > 0) {
			const parentStr = clean.slice(0, idx);
			const pIdx = parentStr.lastIndexOf('/');
			if (pIdx > 0) {
				return {
					head: parentStr.slice(0, pIdx),
					tail: parentStr.slice(pIdx),
					full: parentStr,
					path: resolvedErrorParent
				};
			}
			return { head: parentStr, tail: '', full: parentStr, path: resolvedErrorParent };
		}
		return { head: displayPath, tail: '', full: displayPath, path: null };
	});

	// Measure desktop breadcrumb bar width so 4+ segment paths collapse intermediate dirs cleanly when tight.
	$effect(() => {
		const el = crumbBarEl;
		if (!el || isMobile) {
			crumbBarWidth = 0;
			return;
		}
		const update = () => {
			crumbBarWidth = el.clientWidth;
		};
		update();
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(update);
		ro.observe(el);
		return () => ro.disconnect();
	});

	// Close Markdown TOC popover whenever active file or view mode changes.
	$effect(() => {
		const _p = activeTabPath;
		const _m = effectiveMode;
		void _p;
		void _m;
		mdTocOpen = false;
	});

	// Non-reactive skip key used once when normalizing an empty tab path to the server's canonical path.
	let normalizedPathSkipKey = '';

	// Primary data fetch whenever active tab target, machine, showHidden, or refreshTick changes.
	$effect(() => {
		const tabId = activeTabId;
		const tabPath = activeTabPath;
		const tabWorktree = activeTabWorktree;
		const m = machine;
		const hidden = showHidden;
		const tick = refreshTick;
		const unavailable = isResting || isStopped || isRemoteUnavailable;

		if (!m || !tabId || unavailable) {
			normalizedPathSkipKey = '';
			loading = false;
			if (unavailable) {
				data = null;
				fsError = null;
			}
			return;
		}

		const fetchKey = `${tabId}\0${m}\0${tabPath}\0${tabWorktree ?? ''}\0${hidden ? '1' : '0'}\0${tick}`;
		if (fetchKey === normalizedPathSkipKey) {
			normalizedPathSkipKey = '';
			return;
		}
		normalizedPathSkipKey = '';

		const controller = new AbortController();
		const samePath = untrack(() => Boolean(data && data.path === tabPath));
		if (!samePath) {
			loading = true;
			fsError = null;
		}

		api
			.getMachineFS(
				m,
				{
					path: tabPath || undefined,
					worktree: tabWorktree,
					showHidden: hidden,
					limit: DIR_PAGE_SIZE
				},
				controller.signal
			)
			.then((res) => {
				if (controller.signal.aborted) return;
				data = res;
				fsError = null;
				if (res.breadcrumbs?.[0]?.name === '~' && res.breadcrumbs[0].path) {
					lastKnownHomeDir = res.breadcrumbs[0].path;
				}
				const currentName = untrack(() => activeTab?.name);
				if (currentName !== res.name || (!tabPath && res.path)) {
					if (!tabPath && res.path) {
						normalizedPathSkipKey = `${tabId}\0${m}\0${res.path}\0${tabWorktree ?? ''}\0${hidden ? '1' : '0'}\0${tick}`;
					}
					workspaceStore.updateFileTab(tabId, {
						name: res.name,
						path: tabPath || res.path
					});
				}
			})
			.catch((err) => {
				if (controller.signal.aborted) return;
				data = null;
				if (err instanceof api.WorkspaceApiError) {
					fsError = {
						status: err.status,
						code: err.code,
						message: err.message,
						displayPath: err.displayPath,
						parentPath: err.parentPath,
						breadcrumbs: err.breadcrumbs
					};
					if (err.breadcrumbs?.[0]?.name === '~' && err.breadcrumbs[0].path) {
						lastKnownHomeDir = err.breadcrumbs[0].path;
					}
				} else {
					fsError = {
						status: 500,
						code: 'fs_error',
						message: err instanceof Error ? err.message : 'Unable to load this path.'
					};
				}
			})
			.finally(() => {
				if (!controller.signal.aborted) {
					loading = false;
				}
			});

		return () => controller.abort();
	});

	function revalidateActiveFileInBackground(): void {
		const snap = untrack(() => {
			if (!data || !activeTab || !machine || isResting || isStopped || isRemoteUnavailable) {
				return null;
			}
			return {
				machine,
				tabId: activeTab.id,
				path: activeTab.path || undefined,
				expectedPath: activeTab.path,
				worktree: activeTab.worktree,
				showHidden,
				limit: Math.max(DIR_PAGE_SIZE, data.entries?.length ?? DIR_PAGE_SIZE)
			};
		});
		if (!snap) return;

		void api
			.getMachineFS(snap.machine, {
				path: snap.path,
				worktree: snap.worktree,
				showHidden: snap.showHidden,
				limit: snap.limit
			})
			.then((res) => {
				const cur = workspaceStore.activeFileTab;
				if (cur?.id === snap.tabId && cur.path === snap.expectedPath) {
					data = res;
				}
			})
			.catch(() => {
				// Ignore transient background refresh failures.
			});
	}

	function triggerManualRefresh(): void {
		if (machine) {
			if (data?.path) {
				fsBlobCache.markKeyStale(`${machine}:raw:${data.path}`);
				fsBlobCache.markKeyStale(`${machine}:svg:${data.path}`);
			}
			if (data?.siblings) {
				for (const sib of data.siblings) {
					fsBlobCache.markKeyStale(`${machine}:raw:${sib.path}`);
				}
			}
		}
		refreshTick += 1;
	}

	// Quiet background revalidation on git.updated, turn completion, or thread refresh
	// for ALL open files/folders (including /tmp/*.png, ~/.gemini/..., and gitignored files).
	let lastGitNonce = 0;
	$effect(() => {
		const nonce = workspaceStore.fsGitRefreshNonce;
		if (nonce === 0 || nonce === lastGitNonce) return;
		lastGitNonce = nonce;
		revalidateActiveFileInBackground();
	});

	// Quietly revalidate when the window regains focus or becomes visible (throttled to 2s).
	$effect(() => {
		if (typeof window === 'undefined' || typeof document === 'undefined') return;
		let lastFocusCheck = 0;
		const onResume = () => {
			if (document.visibilityState === 'hidden') return;
			const now = Date.now();
			if (now - lastFocusCheck < 2000) return;
			lastFocusCheck = now;
			const m = untrack(() => machine);
			const curPath = untrack(() => data?.path);
			if (m && curPath) {
				fsBlobCache.markKeyStale(`${m}:raw:${curPath}`);
			}
			revalidateActiveFileInBackground();
		};
		window.addEventListener('focus', onResume);
		document.addEventListener('visibilitychange', onResume);
		return () => {
			window.removeEventListener('focus', onResume);
			document.removeEventListener('visibilitychange', onResume);
		};
	});

	function setViewMode(mode: FileViewMode): void {
		if (!activeTab) return;
		workspaceStore.updateFileTab(activeTab.id, { viewMode: mode });
	}

	function navigateInTab(
		nextPath: string,
		opts?: { pin?: boolean; startLine?: number; endLine?: number }
	): void {
		workspaceStore.openFile(nextPath, {
			pin: opts?.pin,
			startLine: opts?.startLine,
			endLine: opts?.endLine,
			worktree: activeTab?.worktree
		});
	}

	function handleOpenFolderEntry(entry: FsEntry): void {
		if (entry.blocked) return;
		if (entry.kind === 'dir' && activeTab) {
			workspaceStore.updateFileTab(activeTab.id, {
				path: entry.path,
				name: entry.name,
				startLine: undefined,
				endLine: undefined,
				viewMode: undefined
			});
			return;
		}
		workspaceStore.openFile(entry.path, {
			pin: false,
			worktree: activeTab?.worktree
		});
	}

	function handleNavigateParent(parentPath: string): void {
		if (!parentPath) return;
		if (activeTab) {
			workspaceStore.updateFileTab(activeTab.id, {
				path: parentPath,
				name: fileBaseName(parentPath),
				startLine: undefined,
				endLine: undefined,
				viewMode: undefined
			});
		} else {
			workspaceStore.openFile(parentPath);
		}
	}

	function handleSelectSibling(entry: FsEntry): void {
		if (!activeTab) {
			workspaceStore.openFile(entry.path);
			return;
		}
		workspaceStore.updateFileTab(activeTab.id, {
			path: entry.path,
			name: entry.name,
			startLine: undefined,
			endLine: undefined
		});
	}

	async function loadMoreEntries(): Promise<void> {
		if (!data || data.kind !== 'dir' || !machine || !activeTab || loadingMore) return;
		const offset = data.entries?.length ?? 0;
		loadingMore = true;
		try {
			const page = await api.getMachineFS(machine, {
				path: data.path,
				worktree: activeTab.worktree,
				showHidden,
				offset,
				limit: DIR_PAGE_SIZE
			});
			const existing = data.entries ?? [];
			const nextEntries = [...existing, ...(page.entries ?? [])];
			data = {
				...page,
				entries: nextEntries
			};
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to load more entries');
		} finally {
			loadingMore = false;
		}
	}

	function copyPath(): void {
		const target = data?.path || activeTab?.path || '';
		if (!target || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) return;
		void navigator.clipboard.writeText(target).then(() => {
			copiedPath = true;
			toast(`Copied ${displayPath}`);
			setTimeout(() => {
				copiedPath = false;
			}, 1400);
		});
	}

	function copyContents(): void {
		if (!data?.content || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) return;
		void navigator.clipboard.writeText(data.content).then(() => {
			copiedContent = true;
			setTimeout(() => {
				copiedContent = false;
			}, 1500);
		});
	}

	async function handleDownload(): Promise<void> {
		if (!data || !machine) return;
		try {
			await api.downloadFsFile(machine, data.path, data.name, activeTab?.worktree);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Download failed');
		}
	}

	function copyErrorCpCommand(): void {
		const target = activeTab?.path || data?.path || '';
		if (!target || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) return;
		const cmd = buildReposeCpCommand(machine, target);
		void navigator.clipboard.writeText(cmd).then(() => {
			toast('Copied repose cp command');
		});
	}

	async function wakeOrStartMachine(): Promise<void> {
		if (!activeMachine || waking) return;
		waking = true;
		const actionWords = machineWakeWords(activeMachine);
		try {
			await workspaceStore.runLifecycle(
				activeMachine.slug,
				isStopped ? 'start' : 'wake'
			);
			refreshTick += 1;
		} catch (err) {
			toast.error(err instanceof Error ? err.message : `Failed to ${actionWords.verb.toLowerCase()} machine`);
		} finally {
			waking = false;
		}
	}

	function tabIcon(path: string, kind?: FsKind): IconName {
		if (kind === 'dir') return 'folder';
		if (kind === 'image' || kind === 'svg') return 'image';
		if (kind === 'markdown') return 'file-text';
		const lower = path.toLowerCase();
		if (lower.endsWith('/') || !lower.includes('.')) return 'folder';
		if (/\.(png|jpe?g|webp|gif|avif|svg|ico)$/.test(lower)) return 'image';
		if (/\.(md|mdx)$/.test(lower)) return 'file-text';
		if (/\.(csv|tsv)$/.test(lower)) return 'table';
		if (/\.(json|jsonl|ndjson)$/.test(lower)) return 'braces';
		return 'file';
	}

	const modeOptions = $derived.by<SegmentedOption<FileViewMode>[]>(() => {
		if (!data || fsError) return [];
		if (data.kind === 'markdown' || data.kind === 'svg' || data.kind === 'html' || isMermaidFile) {
			const opts: SegmentedOption<FileViewMode>[] = [
				{ value: 'preview', label: 'Preview' },
				{ value: 'code', label: 'Code' }
			];
			if (hasGitDiff) opts.push({ value: 'diff', label: 'Diff' });
			return opts;
		}
		if (csvDelimiter) {
			const opts: SegmentedOption<FileViewMode>[] = [
				{ value: 'table', label: 'Table' },
				{ value: 'raw', label: 'Raw' }
			];
			if (hasGitDiff) opts.push({ value: 'diff', label: 'Diff' });
			return opts;
		}
		if (jsonFlavor) {
			const opts: SegmentedOption<FileViewMode>[] = [
				{ value: 'tree', label: 'Tree' },
				{ value: 'raw', label: 'Raw' }
			];
			if (hasGitDiff) opts.push({ value: 'diff', label: 'Diff' });
			return opts;
		}
		if (hasGitDiff) {
			return [
				{ value: 'code', label: 'File' },
				{ value: 'diff', label: 'Diff' }
			];
		}
		return [];
	});

	const modeControlAriaLabel = $derived(
		csvDelimiter
			? 'Table view mode'
			: jsonFlavor
				? 'JSON view mode'
				: data && (data.kind === 'markdown' || data.kind === 'svg' || data.kind === 'html')
					? 'View mode'
					: 'File or diff view'
	);

	const modeControlValue = $derived<FileViewMode>(
		modeOptions.some((o) => o.value === effectiveMode)
			? effectiveMode
			: (modeOptions[0]?.value ?? effectiveMode)
	);

	function handleBackOrClose(): void {
		if (onClose) {
			onClose();
		} else {
			workspaceStore.closeFileViewer();
		}
	}

	function tabMenu(tab: OpenFileTab): ContextMenuInput[] {
		mdTocOpen = false;
		const id = tab.id;
		return fileTabMenu(
			tab,
			{
				tabCount: tabs.length,
				canShowTree: !isResting && !isStopped && !isRemoteUnavailable
			},
			{
				keepOpen: () => workspaceStore.pinFileTab(id),
				showInTree: () => {
					workspaceStore.selectFileTab(id);
					treeOpen = true;
				},
				close: () => workspaceStore.closeFileTab(id),
				closeOthers: () => {
					for (const other of [...workspaceStore.openFileTabs]) {
						if (other.id !== id) workspaceStore.closeFileTab(other.id);
					}
				},
				closeAll: () => workspaceStore.closeFileViewer()
			}
		);
	}

	function parentCrumbMenu(path: string): ContextMenuInput[] | null {
		mdTocOpen = false;
		return crumbMenu(path, { open: () => handleNavigateParent(path) });
	}
	function handleWindowClick(e: MouseEvent): void {
		if (!mdTocOpen || !(e.target instanceof Node)) return;
		if (mdTocAnchorEl && !mdTocAnchorEl.contains(e.target)) {
			mdTocOpen = false;
		}
	}
</script>

<svelte:window onclick={handleWindowClick} />

<div class="fi-root" class:is-mobile={isMobile}>
	{#if isMobile}
		<header class="fi-mob-head">
			<button
				type="button"
				class="fi-mob-back ws-interactive"
				aria-label={`Return to ${mobileBackLabel.toLowerCase()}`}
				onclick={handleBackOrClose}
			>
				<Icons name="chevron-left" size={18} />
			</button>

			<div class="fi-mob-title-group">
				<div class="fi-mob-title" title={displayPath}>{mobileTitle}</div>
				{#if mobileParentCrumb.full && mobileParentCrumb.full !== mobileTitle}
					{#if mobileParentCrumb.path}
						<button
							type="button"
							class="fi-mob-sub fi-mob-sub--btn ws-mono ws-interactive"
							title={`Open ${mobileParentCrumb.full}`}
							onclick={() => {
								if (mobileParentCrumb.path) handleNavigateParent(mobileParentCrumb.path);
							}}
						>
							<span class="fi-mob-sub-head">{mobileParentCrumb.head}</span>{#if mobileParentCrumb.tail}<span class="fi-mob-sub-tail">{mobileParentCrumb.tail}</span>{/if}
						</button>
					{:else}
						<div class="fi-mob-sub ws-mono" title={mobileParentCrumb.full}>
							<span class="fi-mob-sub-head">{mobileParentCrumb.head}</span>{#if mobileParentCrumb.tail}<span class="fi-mob-sub-tail">{mobileParentCrumb.tail}</span>{/if}
						</div>
					{/if}
				{/if}
			</div>

			<div class="fi-mob-actions">
				{#if canCopyContents}
					<button
						type="button"
						class="fi-mob-icon ws-interactive"
						aria-label="Copy contents"
						onclick={copyContents}
					>
						<Icons name={copiedContent ? 'check' : 'copy'} size={15} />
					</button>
				{:else if canDownload}
					<button
						type="button"
						class="fi-mob-icon ws-interactive"
						aria-label="Download file"
						onclick={() => void handleDownload()}
					>
						<Icons name="download" size={15} />
					</button>
				{:else if data && !fsError}
					<button
						type="button"
						class="fi-mob-icon ws-interactive"
						aria-label="Copy path"
						onclick={copyPath}
					>
						<Icons name={copiedPath ? 'check' : 'copy'} size={15} />
					</button>
				{/if}
				{#if !isResting && !isStopped && !isRemoteUnavailable && !isProtectedError}
					<button
						type="button"
						class="fi-mob-icon ws-interactive"
						aria-label="Refresh file"
						title="Refresh"
						onclick={triggerManualRefresh}
					>
						<Icons name="refresh" size={15} />
					</button>
				{/if}
			</div>
		</header>
	{:else}
		<header class="fi-head">
			<div class="fi-tabs ws-scroll" role="tablist" aria-label="Open files">
				{#each tabs as tab (tab.id)}
					{@const active = tab.id === activeTab?.id}
					{@const note = deskSession.noteFor(tab.path, tab.worktree)}
					<div
						class="fi-tab"
						class:is-active={active}
						class:is-preview={tab.isPreview}
						class:is-unseen={!active && deskSession.isUnseenFile(tab.path, tab.worktree)}
						use:contextMenuTarget={{ label: 'Tab actions', build: () => tabMenu(tab) }}
						role="presentation"
					>
						<button
							type="button"
							role="tab"
							aria-selected={active}
							class="fi-tab-btn ws-interactive"
							title={tab.isPreview
								? `${tab.path || tab.name} (double-click to keep open)`
								: note
									? `${tab.path || tab.name} · ${note}`
									: tab.path || tab.name}
							onclick={() => workspaceStore.selectFileTab(tab.id)}
							ondblclick={() => workspaceStore.pinFileTab(tab.id)}
						>
							<span class="fi-tab-icon">
								<Icons
									name={tabIcon(tab.path, active ? data?.kind : undefined)}
									size={13}
								/>
							</span>
							<span class="fi-tab-name">{tab.name || 'Files'}</span>
						</button>
						<button
							type="button"
							class="fi-tab-close ws-interactive"
							aria-label={`Close ${tab.name}`}
							title="Close tab"
							onclick={(e) => {
								e.stopPropagation();
								workspaceStore.closeFileTab(tab.id);
							}}
						>
							<Icons name="x" size={11} />
						</button>
					</div>
				{/each}
			</div>

			<div class="fi-head-actions">
				<button
					type="button"
					class="ws-head-btn ws-interactive"
					title="Browse files"
					aria-label="Browse files"
					onclick={() => {
						if (activeTab && (!activeTab.path || data?.kind === 'dir')) {
							treeOpen = !treeOpen;
						} else {
							workspaceStore.openFile('', { pin: true });
						}
					}}
				>
					<Icons name="plus" size={14} />
				</button>
				{#if !isResting && !isStopped && !isRemoteUnavailable}
					<button
						type="button"
						class="ws-head-btn ws-interactive"
						class:is-on={treeOpen}
						aria-pressed={treeOpen}
						title={treeOpen ? 'Hide file tree' : 'Show file tree'}
						aria-label={treeOpen ? 'Hide file tree' : 'Show file tree'}
						onclick={() => {
							treeOpen = !treeOpen;
						}}
					>
						<Icons name="sidebar-right" size={14} />
					</button>
				{/if}
				{#if onToggleFullWidth}
					<button
						type="button"
						class="ws-head-btn ws-interactive"
						class:is-on={fullWidth}
						aria-pressed={fullWidth}
						title={fullWidth ? 'Restore' : 'Expand'}
						aria-label={fullWidth ? 'Restore' : 'Expand'}
						data-testid="pane-expand"
						onclick={onToggleFullWidth}
					>
						<Icons name={fullWidth ? 'split' : 'panel-expand'} size={14} />
					</button>
				{/if}
				{#if onClose}
					<button
						type="button"
						class="ws-head-btn ws-interactive"
						title="Close"
						aria-label="Close"
						data-testid="pane-close"
						onclick={handleBackOrClose}
					>
						<Icons name="x" size={14} />
					</button>
				{/if}
			</div>
		</header>
	{/if}

	<!-- Adaptive subbar: Desktop shows breadcrumbs + controls; Mobile renders ONLY when a mode toggle exists -->
	{#if !isResting && !isStopped && !isRemoteUnavailable && (!isMobile || hasModeToggle)}
		<div class="fi-subbar" class:is-mobile-strip={isMobile}>
			{#if !isMobile}
				<div class="fi-crumb-bar" bind:this={crumbBarEl}>
					<nav class="fi-crumbs" aria-label="Path breadcrumbs">
						{#if visibleDesktopCrumbs.length > 0}
							{@const singleCrumb = visibleDesktopCrumbs.length === 1}
							{#each visibleDesktopCrumbs as item, idx (item.kind === 'ellipsis' ? `ellipsis-${idx}` : item.path + idx)}
								{#if idx > 0}
									<span class="fi-crumb-sep" aria-hidden="true">/</span>
								{/if}
								{#if item.kind === 'ellipsis'}
									<button
										type="button"
										class="fi-crumb-btn fi-crumb-btn--ellipsis ws-interactive"
										title={`Open ${item.title}`}
										aria-label={`Open parent folder ${item.title}`}
										use:contextMenuTarget={{
											label: 'Folder actions',
											build: () => parentCrumbMenu(item.path)
										}}
										onclick={() => handleNavigateParent(item.path)}
									>
										…
									</button>
								{:else if item.isLast}
									<span
										class="fi-crumb-cur"
										class:fi-crumb-cur--only={singleCrumb}
										title={data?.path || item.path}
									>
										{item.name}
									</span>
								{:else}
									<button
										type="button"
										class="fi-crumb-btn ws-interactive"
										class:fi-crumb-btn--root={item.isRoot}
										class:fi-crumb-btn--mid={!item.isRoot}
										title={item.path}
										use:contextMenuTarget={{
											label: 'Folder actions',
											build: () => parentCrumbMenu(item.path)
										}}
										onclick={() => handleNavigateParent(item.path)}
									>
										{item.name}
									</button>
								{/if}
							{/each}
						{:else if !fsError}
							<span class="fi-crumb-cur fi-crumb-cur--full ws-mono" title={displayPath}>
								{displayPath}
							</span>
						{/if}
					</nav>

					{#if !fsError}
						<button
							type="button"
							class="fi-crumb-copy ws-interactive"
							title="Copy path"
							aria-label="Copy path"
							onclick={copyPath}
						>
							<Icons name={copiedPath ? 'check' : 'copy'} size={12} />
						</button>
					{/if}
				</div>
			{/if}

			<div class="fi-controls" class:is-mobile-controls={isMobile}>
				{#if data && !fsError}
					{#if !isMobile && mdHeadings.length >= 3}
						<div class="fi-toc-wrap" bind:this={mdTocAnchorEl}>
							<button
								type="button"
								class="fi-toc-btn ws-interactive"
								class:is-active={mdTocOpen}
								aria-expanded={mdTocOpen}
								aria-haspopup="menu"
								title={`On this page (${mdHeadings.length} headings)`}
								aria-label="On this page"
								onclick={() => {
									mdTocOpen = !mdTocOpen;
								}}
							>
								<Icons name="align-left" size={13} />
								<span class="fi-toc-count ws-tabular">{mdHeadings.length}</span>
							</button>

							{#if mdTocOpen}
								<nav class="fi-toc-pop ws-scroll" aria-label="On this page">
									{#each mdHeadings as h (h.slug)}
										<button
											type="button"
											class="fi-toc-item ws-interactive"
											style:padding-left={`${10 + (h.level - 1) * 10}px`}
											onclick={() => {
												mdTocOpen = false;
												markdownViewRef?.jumpToHeading(h.slug);
											}}
										>
											{h.text}
										</button>
									{/each}
								</nav>
							{/if}
						</div>
					{/if}

					{#if modeOptions.length > 0}
						<SegmentedControl
							options={modeOptions}
							value={modeControlValue}
							ariaLabel={modeControlAriaLabel}
							role="group"
							size="sm"
							onchange={(mode) => setViewMode(mode)}
						/>
					{/if}

					<div class="fi-tool-group">
						{#if showWrapToggle}
							<button
								type="button"
								class="fi-tool-icon ws-interactive"
								class:is-active={wordWrap}
								aria-pressed={wordWrap}
								title={wordWrap ? 'Disable word wrap' : 'Enable word wrap'}
								aria-label="Toggle word wrap"
								onclick={() => {
									wordWrap = !wordWrap;
								}}
							>
								<Icons name="wrap-text" size={13} />
							</button>
						{/if}

						{#if canCopyContents && !isMobile}
							<button
								type="button"
								class="fi-tool-icon ws-interactive"
								title="Copy file contents"
								aria-label="Copy file contents"
								onclick={copyContents}
							>
								<Icons name={copiedContent ? 'check' : 'copy'} size={13} />
							</button>
						{/if}

						{#if canDownload && !isMobile && (data.kind === 'image' || data.kind === 'svg' || data.kind === 'pdf' || data.kind === 'audio' || data.kind === 'video' || data.kind === 'binary')}
							<button
								type="button"
								class="fi-tool-icon ws-interactive"
								title="Download file"
								aria-label="Download file"
								onclick={() => void handleDownload()}
							>
								<Icons name="download" size={13} />
							</button>
						{/if}

						{#if !isMobile}
							<button
								type="button"
								class="fi-tool-icon ws-interactive"
								title="Refresh"
								aria-label="Refresh file"
								onclick={triggerManualRefresh}
							>
								<Icons name="refresh" size={13} />
							</button>
						{/if}
					</div>
				{:else if !isProtectedError && !isMobile}
					<button
						type="button"
						class="fi-tool-icon ws-interactive"
						title="Refresh"
						aria-label="Refresh file"
						onclick={triggerManualRefresh}
					>
						<Icons name="refresh" size={13} />
					</button>
				{/if}
			</div>
		</div>
	{/if}

	<!-- Main Split Body (Content on left adjacent to Chat; optional 240px File Tree on right edge) -->
	<div class="fi-body">
		<div class="fi-stage">
			{#if isResting || isStopped}
				<div class="fi-center-state">
					<span class="fi-state-icon">
						<Icons name={isStopped ? 'power' : 'snowflake'} size={22} />
					</span>
					<h2 class="fi-state-title">
						{isStopped
							? `${activeMachine?.name || machine} is stopped`
							: `${activeMachine?.name || machine} is ${activeMachine?.resting?.tier === 'paused' ? 'paused' : 'frozen'}`}
					</h2>
					<p class="fi-state-body">
						{isStopped
							? 'Start this machine to browse and inspect its files.'
							: `${words.verb} this machine to browse and inspect its files.`}
					</p>
					<button
						type="button"
						class="fi-primary-btn ws-interactive"
						disabled={waking}
						onclick={() => void wakeOrStartMachine()}
					>
						{waking ? (isStopped ? 'Starting…' : `${words.doing}…`) : isStopped ? 'Start machine' : `${words.verb} machine`}
					</button>
				</div>
			{:else if isRemoteUnavailable}
				<div class="fi-center-state">
					<span class="fi-state-icon"><Icons name="server" size={22} /></span>
					<h2 class="fi-state-title">Connected live machine required</h2>
					<p class="fi-state-body">
						Files can only be viewed on connected live machines.
					</p>
				</div>
			{:else if loading && !data}
				<div class="fi-skeleton" aria-busy="true" aria-label="Loading file">
					<div class="fi-skel-line" style:width="44%"></div>
					<div class="fi-skel-line" style:width="82%"></div>
					<div class="fi-skel-line" style:width="68%"></div>
					<div class="fi-skel-line" style:width="76%"></div>
					<div class="fi-skel-line" style:width="52%"></div>
				</div>
			{:else if fsError}
				{@const fallbackParent = resolvedErrorParent}
				{@const isTooLarge = fsError.status === 413 || fsError.code === 'file_too_large'}
				<div class="fi-center-state" role="alert">
					<span class="fi-state-icon" class:is-err={fsError.status >= 500}>
						<Icons name={isProtectedError ? 'lock' : isTooLarge ? 'download' : 'alert'} size={22} />
					</span>
					<h2 class="fi-state-title">
						{#if fsError.code === 'sensitive_file_blocked'}
							Protected file
						{:else if fsError.code === 'outside_allowed_roots'}
							Outside allowed folders
						{:else if fsError.status === 404}
							File or folder not found
						{:else if isTooLarge}
							File exceeds 50 MB limit
						{:else}
							Could not open path
						{/if}
					</h2>
					<p class="fi-state-body">
						{fsError.code === 'sensitive_file_blocked' ? PROTECTED_BODY : fsError.message}
					</p>
					{#if displayPath}
						<code class="fi-state-path ws-mono">{displayPath}</code>
					{/if}
					<div class="fi-state-actions">
						{#if isTooLarge}
							<button
								type="button"
								class="fi-primary-btn ws-interactive"
								onclick={copyErrorCpCommand}
							>
								<Icons name="copy" size={13} />
								<span>Copy repose cp</span>
							</button>
						{/if}
						<button type="button" class="fi-secondary-btn ws-interactive" onclick={copyPath}>
							<Icons name="copy" size={13} />
							<span>Copy path</span>
						</button>
						{#if fallbackParent && fsError.code !== 'outside_allowed_roots'}
							<button
								type="button"
								class="fi-secondary-btn ws-interactive"
								onclick={() => handleNavigateParent(fallbackParent)}
							>
								<Icons name="folder" size={13} />
								<span>Open parent folder</span>
							</button>
						{/if}
					</div>
				</div>
			{:else if data}
				{#if data.kind === 'dir'}
					<FileFolderView
						{machine}
						{data}
						{showHidden}
						{loadingMore}
						worktree={activeTab?.worktree}
						onRefresh={triggerManualRefresh}
						onToggleHidden={() => {
							showHidden = !showHidden;
						}}
						onOpenEntry={handleOpenFolderEntry}
						onNavigateParent={handleNavigateParent}
						onLoadMore={loadMoreEntries}
					/>
				{:else if data.kind === 'markdown' && effectiveMode === 'preview'}
					<FileMarkdownView
						bind:this={markdownViewRef}
						{machine}
						{data}
						onOpenPath={(p, opts) => navigateInTab(p, opts)}
						onViewCode={() => setViewMode('code')}
						onCopyFile={canCopyContents ? copyContents : undefined}
					/>
				{:else if isMermaidFile && effectiveMode === 'preview'}
					<FileDiagramView {data} />
				{:else if data.kind === 'html' && effectiveMode === 'preview'}
					<FileStructuredView
						{machine}
						{data}
						variant="html-preview"
						wrap={wordWrap}
						onDownload={() => void handleDownload()}
					/>
				{:else if csvDelimiter && effectiveMode === 'table'}
					<FileStructuredView
						{machine}
						{data}
						variant="table"
						delimiter={csvDelimiter}
						wrap={wordWrap}
						onDownload={() => void handleDownload()}
					/>
				{:else if jsonFlavor && effectiveMode === 'tree'}
					<FileStructuredView
						{machine}
						{data}
						variant="json-tree"
						isJsonl={jsonFlavor === 'jsonl'}
						wrap={wordWrap}
						onDownload={() => void handleDownload()}
					/>
				{:else if data.kind === 'image' || (data.kind === 'svg' && effectiveMode === 'preview') || data.kind === 'pdf' || data.kind === 'audio' || data.kind === 'video' || data.kind === 'binary'}
					<FileMediaView
						{machine}
						{data}
						{isMobile}
						onSelectSibling={handleSelectSibling}
						onDownload={() => void handleDownload()}
					/>
				{:else}
					<FileCodeView
						{machine}
						{data}
						mode={effectiveMode === 'diff' ? 'diff' : 'code'}
						wrap={wordWrap}
						startLine={activeTab?.startLine}
						endLine={activeTab?.endLine}
						scrollNonce={activeTab?.nonce ?? 0}
						onToggleWordWrap={() => {
							wordWrap = !wordWrap;
						}}
						onCopyContents={canCopyContents ? copyContents : undefined}
						onDownload={() => void handleDownload()}
					/>
				{/if}
			{:else}
				<div class="fi-center-state">
					<span class="fi-state-icon"><Icons name="folder" size={22} /></span>
					<h2 class="fi-state-title">No file open</h2>
					<button
						type="button"
						class="fi-secondary-btn ws-interactive"
						onclick={() => workspaceStore.openFile('', { pin: true })}
					>
						Browse workspace files
					</button>
				</div>
			{/if}
		</div>

		{#if !isMobile && treeOpen && !isResting && !isStopped && !isRemoteUnavailable}
			<FileTreeDrawer
				{machine}
				rootPath={data?.git_worktree || workspaceStore.activeWorktreePath || ''}
				worktree={activeTab?.worktree}
				onOpenFolder={(entry) => {
					workspaceStore.openFile(entry.path, { worktree: activeTab?.worktree });
				}}
				activePath={data?.path || activeTab?.path || ''}
				onSelectFile={(entry) => {
					workspaceStore.openFile(entry.path, {
						pin: true,
						worktree: activeTab?.worktree
					});
				}}
			/>
		{/if}
	</div>
</div>

<style>
	.fi-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		width: 100%;
		height: 100%;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
		overflow: hidden;
	}

	/* The shared pane head: tabs lead, the pane's actions, then Expand and Close. */
	.fi-head {
		position: relative;
		z-index: 6;
		display: flex;
		align-items: stretch;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		padding: 0 12px 0 10px;
		border-bottom: 1px solid var(--ws-hairline);
		flex: none;
		min-width: 0;
	}

	.fi-tabs {
		display: flex;
		align-items: center;
		gap: 2px;
		flex: 1 1 auto;
		min-width: 0;
		overflow-x: auto;
		overflow-y: hidden;
		scrollbar-width: none;
	}
	.fi-tabs::-webkit-scrollbar {
		display: none;
	}

	.fi-tab {
		position: relative;
		display: inline-flex;
		align-items: center;
		max-width: 256px;
		height: 30px;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		flex: none;
	}
	.fi-tab.is-active {
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
	}

	.fi-tab-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 100%;
		min-width: 0;
		padding: 0 2px 0 9px;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.fi-tab.is-preview .fi-tab-name {
		font-style: italic;
		padding-right: 4px;
	}
	/* A file the thread's agent put here that you have not looked at: heavier, and no dot. */
	.fi-tab.is-unseen .fi-tab-btn {
		color: var(--ws-ink);
		font-weight: 600;
	}

	.fi-tab-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}
	.fi-tab.is-active .fi-tab-icon {
		color: var(--ws-ink-2);
	}

	.fi-tab-name {
		min-width: 0;
		max-width: 200px;
		padding-right: 4px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fi-tab-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		margin-right: 4px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
		opacity: 0;
	}
	.fi-tab.is-active .fi-tab-close,
	.fi-tab-close:focus-visible {
		opacity: 1;
	}

	.fi-head-actions {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
	}

	/* Mobile 48px pushed navigation header (replaces TopHeader — matches TopHeader geometry) */
	.fi-mob-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 4px;
		height: 48px;
		min-height: 48px;
		padding: 0 10px 0 6px;
		box-sizing: border-box;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-header-glass-bg);
		backdrop-filter: blur(16px);
		-webkit-backdrop-filter: blur(16px);
		flex: none;
		min-width: 0;
	}

	.fi-mob-back {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 34px;
		height: 34px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink);
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.fi-mob-back::after {
		content: '';
		position: absolute;
		inset: -5px;
	}
	.fi-mob-back:active {
		background: var(--hk-hover);
		transform: scale(0.97);
	}

	.fi-mob-title-group {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		justify-content: center;
		flex: 1 1 auto;
		min-width: 0;
		padding-left: 2px;
		gap: 1px;
	}

	.fi-mob-title {
		max-width: 100%;
		font-size: 14px;
		font-weight: 600;
		line-height: 17px;
		letter-spacing: -0.015em;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fi-mob-sub {
		display: inline-flex;
		align-items: center;
		justify-content: flex-start;
		max-width: 100%;
		min-width: 0;
		font-size: 11px;
		line-height: 14px;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.fi-mob-sub-head {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fi-mob-sub-tail {
		flex: 0 0 auto;
		white-space: nowrap;
	}

	.fi-mob-sub--btn {
		padding: 0;
		border: 0;
		border-radius: 3px;
		background: transparent;
		font-family: inherit;
		cursor: pointer;
	}

	.fi-mob-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		justify-content: flex-end;
		flex: none;
	}

	.fi-mob-icon {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 34px;
		height: 34px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.fi-mob-icon::after {
		content: '';
		position: absolute;
		inset: -5px;
	}
	.fi-mob-icon:active {
		background: var(--hk-hover);
		color: var(--ws-ink);
		transform: scale(0.97);
	}

	/* Adaptive Sub-Header Toolbar */
	.fi-subbar {
		position: relative;
		z-index: 10;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-height: 40px;
		padding: 4px 10px 4px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		flex: none;
		min-width: 0;
	}

	.fi-crumb-bar {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
	}

	.fi-crumbs {
		display: flex;
		align-items: center;
		gap: 2px;
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		font-size: var(--ws-text-sm);
	}

	.fi-crumb-sep {
		color: var(--ws-ink-muted);
		padding: 0 2px;
		user-select: none;
		flex: none;
	}

	.fi-crumb-btn {
		padding: 2px 4px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.fi-crumb-btn--root,
	.fi-crumb-btn--ellipsis {
		flex: 0 0 auto;
	}
	.fi-crumb-btn--mid {
		flex: 0 1 auto;
		min-width: 24px;
	}

	.fi-crumb-cur {
		color: var(--ws-ink);
		font-weight: 500;
		padding: 2px 4px;
		flex: 0 0 auto;
		max-width: min(280px, 65%);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fi-crumb-cur--only,
	.fi-crumb-cur--full {
		max-width: 100%;
		flex: 0 1 auto;
		min-width: 0;
	}

	.fi-crumb-copy {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	.fi-controls {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.fi-controls.is-mobile-controls {
		flex: 1 1 auto;
		justify-content: space-between;
	}

	.fi-tool-group {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	/* Markdown On this page outline trigger in desktop subbar */
	.fi-toc-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
	}

	.fi-toc-btn {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 26px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.fi-toc-btn.is-active {
		background: var(--ws-surface-muted);
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}

	.fi-toc-count {
		color: inherit;
	}

	.fi-toc-pop {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		z-index: 30;
		width: 248px;
		max-height: min(55vh, 360px);
		overflow-y: auto;
		padding: 6px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		display: flex;
		flex-direction: column;
		gap: 1px;
	}

	.fi-toc-item {
		display: block;
		width: 100%;
		padding: 6px 10px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fi-tool-icon {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	.fi-tool-icon::after {
		content: '';
		position: absolute;
		inset: -8px;
	}
	.fi-tool-icon.is-active {
		background: var(--ws-surface-muted);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}

	/* Main Body */
	.fi-body {
		display: flex;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
	}

	.fi-stage {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
	}

	/* Loading Skeleton */
	.fi-skeleton {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 24px 20px;
	}

	.fi-skel-line {
		height: 12px;
		border-radius: 4px;
		background: var(--ws-surface-muted);
	}

	/* Calm Centered Error & Machine State Cards */
	.fi-center-state {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		flex: 1 1 auto;
		gap: 8px;
		padding: 36px 24px;
		text-align: center;
		max-width: min(560px, 100%);
		margin: 0 auto;
		box-sizing: border-box;
	}

	.fi-state-icon {
		color: var(--ws-ink-3);
		margin-bottom: 2px;
	}
	.fi-state-icon.is-err {
		color: var(--hk-err);
	}

	.fi-state-title {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.fi-state-body {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.5;
		color: var(--ws-ink-2);
	}

	.fi-state-path {
		margin-top: 2px;
		padding: 4px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		max-width: min(520px, 100%);
		overflow-wrap: anywhere;
		box-sizing: border-box;
	}

	.fi-state-actions {
		display: flex;
		align-items: center;
		justify-content: center;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 8px;
	}

	.fi-primary-btn,
	.fi-secondary-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: var(--ws-btn-md-h, 34px);
		padding: 0 14px;
		border-radius: var(--ws-radius-btn-md, 7px);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}
	.fi-primary-btn {
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.fi-secondary-btn {
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
	}

	@media (hover: hover) and (pointer: fine) {
		.fi-tab:hover,
		.fi-tab-close:hover,
		.fi-mob-sub--btn:hover,
		.fi-crumb-btn:hover,
		.fi-crumb-copy:hover,
		.fi-toc-item:hover,
		.fi-tool-icon:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.fi-tab:hover .fi-tab-close {
			opacity: 1;
		}
		.fi-mob-back:hover {
			color: var(--ws-ink);
		}
		.fi-toc-btn:hover {
			background: var(--ws-surface-muted);
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
		.fi-primary-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
		.fi-secondary-btn:hover {
			border-color: var(--ws-border-hover);
		}
	}

	@media (max-width: 767.98px) {
		.fi-subbar.is-mobile-strip {
			padding: 5px 12px;
			min-height: 38px;
			gap: 8px;
		}
		.fi-primary-btn,
		.fi-secondary-btn {
			min-height: 40px;
			padding: 0 14px;
		}
	}
</style>
