<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		computeInlineEditDiff,
		renderDiffLineHtml,
		type ComputedDiff
	} from '$lib/workspace/diff';
	import {
		contextMenuTarget,
		selectedText,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { copyToClipboard, menuOrNull } from '$lib/workspace/contextMenuRows';
	import { fileBaseName } from '$lib/workspace/fs';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { isWorkspaceFeatureEnabled } from '$lib/workspace/featureFlags';
	import { highlightCode, highlightLine } from '$lib/workspace/highlight';
	import { filterPreviewablePorts, portLabel, workspaceSelfPort } from '$lib/workspace/ports';
	import { goalCommandLine } from '$lib/workspace/goalTranscript';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { leftOut, wantsText } from '$lib/workspace/threadOpen';
	import { extractBinaryImageMime, isImageToolStep } from '$lib/workspace/toolImage';
	import type { ListeningPort, ThreadSummary, ToolStep } from '$lib/workspace/types';
	import Icons, { type IconName } from '../shell/Icons.svelte';
	import SplitCopy from './SplitCopy.svelte';
	import ToolReadImage from './ToolReadImage.svelte';

	let {
		steps,
		machine,
		worktree,
		streaming = false,
		paused = false,
		durationMs,
		shell = false,
		focusFileRequest = null,
		focusStepRequest = null,
		loadText
	}: {
		steps?: ToolStep[] | null;
		machine?: string;
		worktree?: string;
		streaming?: boolean;
		paused?: boolean;
		durationMs?: number;
		/** A `!` command of the person's own: they ran it to read what it prints. */
		shell?: boolean;
		focusFileRequest?: { filePath: string; nonce: number } | null;
		focusStepRequest?: { stepId: string; parentStepId?: string; nonce: number } | null;
		/** Gets the long text that these steps came without. False when it could not. */
		loadText?: (stepIds: string[]) => Promise<boolean>;
	} = $props();

	let targetMachine = $derived(machine || workspaceStore.activeMachineSlug);
	let targetWorktree = $derived(worktree || workspaceStore.activeWorktreePath || undefined);

	let safeSteps = $derived(Array.isArray(steps) ? steps : []);
	// A folded group still says which of its commands left an app running.
	let foldedApps = $derived(
		livePorts(safeSteps.filter((s) => s.kind === 'bash').flatMap(printedPorts))
	);
	// A collapsed turn keeps the rows of its subagents and of what the person ran in it.
	const isPinned = (s: ToolStep) => s.kind === 'subagent' || Boolean(s.by_user);
	let pinnedSteps = $derived(safeSteps.filter(isPinned));
	let foldedSteps = $derived(safeSteps.filter((s) => !isPinned(s)));
	// Keep multi-step wrapper stable during streaming so Step 1 -> Step 2 never swaps DOM.
	let isSingle = $derived(safeSteps.length === 1 && !streaming && !paused);

	let manualOpen = $state<boolean | null>(null);
	let openSteps = $state<Record<string, boolean>>({});
	/** A `!` command. The person ran it to read what it prints, so it starts open. */
	const isMine = (s: ToolStep) => s.kind === 'bash' && (shell || Boolean(s.by_user));
	const isStepOpen = (s: ToolStep) => openSteps[s.id] ?? (shell || Boolean(s.by_user));
	/** The `!` commands that their row cuts: those show whole below it. */
	let cutRows = $state<Record<string, boolean>>({});
	function watchCut(node: HTMLElement, id: string | null): { destroy(): void } | undefined {
		if (id === null || typeof ResizeObserver === 'undefined') return undefined;
		const ro = new ResizeObserver(() => {
			const cut = node.scrollWidth > node.clientWidth;
			if (Boolean(cutRows[id]) !== cut) cutRows[id] = cut;
		});
		ro.observe(node);
		return { destroy: () => ro.disconnect() };
	}
	let copiedKey = $state<string | null>(null);
	let cardEl = $state<HTMLDivElement | null>(null);
	let cardPinnedToBottom = true;
	let lastFocusNonce = 0;
	let lastStepFocusNonce = 0;

	let hasThinking = $derived(
		safeSteps.some((s) => s.kind === 'think' && (Boolean(s.output?.trim()) || wantsText(s)))
	);
	let hasAnyOpenStep = $derived(safeSteps.some((s) => Boolean(openSteps[s.id])));
	let isExpanded = $derived(
		manualOpen !== null
			? manualOpen
			: streaming || paused || (workspaceStore.alwaysExpandThinking && hasThinking)
	);
	let visibleSteps = $derived(isExpanded ? safeSteps : pinnedSteps);

	// A step comes without its long text until a person opens it. A fold with little
	// of it gets all when it opens, so that no step in it waits.
	const PRELOAD_BYTES = 256 * 1024;
	let textFailed = $state(false);
	let wantedText = $derived.by(() => {
		const lacking = safeSteps.filter(wantsText);
		if (lacking.length === 0) return '';
		const all = manualOpen === true && leftOut(lacking) <= PRELOAD_BYTES;
		return lacking
			.filter(
				(s) =>
					all ||
					isStepOpen(s) ||
					s.substeps?.some(
						(c) => openSteps[c.id] || c.substeps?.some((g) => openSteps[`${c.id}::${g.id}`])
					)
			)
			.map((s) => s.id)
			.join('\n');
	});
	async function requestText(ids: string[]): Promise<void> {
		textFailed = false;
		if (loadText && !(await loadText(ids))) textFailed = true;
	}
	$effect(() => {
		const ids = wantedText;
		if (ids) untrack(() => void requestText(ids.split('\n')));
	});
	/** Copies a step's text, which may first have to come from the machine. */
	async function copyStepText(key: string, step: ToolStep, field: 'output' | 'command'): Promise<void> {
		if (step.omitted?.fields.includes(field) && wantsText(step)) {
			await requestText([step.id]);
			step = safeSteps.find((s) => s.id === step.id) ?? step;
			if (wantsText(step)) {
				toast.error('Could not load the text of this step.');
				return;
			}
		}
		await copyText(key, step[field] ?? '');
	}
	let showFoldHead = $derived(
		!isSingle && (streaming || paused || foldedSteps.length > 0 || pinnedSteps.length === 0)
	);

	let lastCardPinnedScrollTop = 0;

	function handleCardScroll(): void {
		if (!cardEl) return;
		const top = cardEl.scrollTop;
		const dist = cardEl.scrollHeight - top - cardEl.clientHeight;
		if (dist <= 28) {
			cardPinnedToBottom = true;
			lastCardPinnedScrollTop = top;
			return;
		}
		// Layout growth from a new streaming step does not decrease scrollTop;
		// only unpin when the user actually scrolls upward.
		if (cardPinnedToBottom && top >= lastCardPinnedScrollTop - 2) {
			return;
		}
		cardPinnedToBottom = false;
	}

	$effect(() => {
		const len = safeSteps.length;
		const live = streaming && !paused;
		const openAny = hasAnyOpenStep;
		if (!live || !cardEl || !cardPinnedToBottom || openAny || len === 0) return;
		const el = cardEl;
		const raf = requestAnimationFrame(() => {
			if (cardPinnedToBottom && el) {
				el.scrollTop = el.scrollHeight;
				lastCardPinnedScrollTop = el.scrollTop;
			}
		});
		return () => cancelAnimationFrame(raf);
	});

	$effect(() => {
		if (!workspaceStore.alwaysExpandThinking || !hasThinking) return;
		const nextOpen = { ...untrack(() => openSteps) };
		let changed = false;
		for (const s of safeSteps) {
			if (s.kind === 'think' && (s.output?.trim() || wantsText(s)) && nextOpen[s.id] === undefined) {
				nextOpen[s.id] = true;
				changed = true;
			}
		}
		if (changed) openSteps = nextOpen;
	});

	$effect(() => {
		const req = focusFileRequest;
		if (!req || !req.filePath || req.nonce === lastFocusNonce) return;
		lastFocusNonce = req.nonce;
		const matching = untrack(() =>
			safeSteps.filter(
				(s) => (s.kind === 'edit' || s.kind === 'write') && s.file_path === req.filePath
			)
		);
		if (matching.length === 0) return;
		manualOpen = true;
		const nextOpen = { ...untrack(() => openSteps) };
		for (const m of matching) {
			nextOpen[m.id] = true;
		}
		openSteps = nextOpen;
	});

	$effect(() => {
		const req = focusStepRequest;
		if (!req || !req.stepId || req.nonce === lastStepFocusNonce) return;
		lastStepFocusNonce = req.nonce;
		const list = untrack(() => safeSteps);
		let foundTop: ToolStep | null = null;
		let foundChildId: string | null = null;
		for (const s of list) {
			if (s.id === req.stepId) {
				foundTop = s;
				break;
			}
			if (Array.isArray(s.substeps)) {
				const subHit = s.substeps.find(
					(sub) =>
						sub.id === req.stepId ||
						(Array.isArray(sub.substeps) && sub.substeps.some((g) => g.id === req.stepId))
				);
				if (subHit) {
					foundTop = s;
					foundChildId = req.stepId;
					break;
				}
			}
		}
		if (!foundTop) return;
		manualOpen = true;
		const nextOpen = { ...untrack(() => openSteps) };
		nextOpen[foundTop.id] = true;
		if (req.parentStepId) nextOpen[req.parentStepId] = true;
		if (foundChildId) nextOpen[foundChildId] = true;
		openSteps = nextOpen;
	});

	function toggleFold(): void {
		manualOpen = !isExpanded;
	}

	function toggleStep(id: string): void {
		const step = safeSteps.find((s) => s.id === id);
		openSteps = { ...openSteps, [id]: !(step ? isStepOpen(step) : openSteps[id]) };
	}

	function copyText(key: string, text: string): void {
		if (!text || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(text).then(() => {
			copiedKey = key;
			setTimeout(() => {
				if (copiedKey === key) copiedKey = null;
			}, 1500);
		});
	}

	function basename(path?: string): string {
		if (!path) return '';
		const clean = path.replace(/\/+$/, '');
		const idx = clean.lastIndexOf('/');
		return idx >= 0 && idx < clean.length - 1 ? clean.slice(idx + 1) : clean;
	}

	function parentHint(path?: string): string {
		if (!path) return '';
		const clean = path.replace(/\/+$/, '');
		const idx = clean.lastIndexOf('/');
		if (idx <= 0) return '';
		const dir = clean.slice(0, idx);
		const parts = dir.split('/').filter(Boolean);
		if (parts.length <= 2) return dir;
		return `…/${parts.slice(-2).join('/')}`;
	}

	function stepIcon(step: ToolStep): IconName {
		if (step.kind === 'read' && isImageToolStep(step)) {
			return 'image';
		}
		switch (step.kind) {
			case 'read':
				return 'file';
			case 'edit':
				return 'edit';
			case 'write':
				return 'file';
			case 'bash':
				return 'terminal';
			case 'search':
				return 'search';
			case 'browser':
				return 'globe';
			case 'grant':
				return 'key';
			case 'think':
				return 'think';
			case 'subagent':
				return 'layers';
			default:
				return 'sliders';
		}
	}

	function formatDuration(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms < 1000) return `${ms}ms`;
		const secs = ms / 1000;
		if (secs < 60) return `${secs >= 10 ? Math.round(secs) : secs.toFixed(1)}s`;
		const m = Math.floor(secs / 60);
		const s = Math.round(secs % 60);
		return `${m}m ${s}s`;
	}

	function thinkBodyText(step: ToolStep): string {
		return (step.output || step.detail || '').trim();
	}

	function thinkPreviewLine(step: ToolStep): string {
		const raw = thinkBodyText(step);
		if (!raw) return '';
		const lines = raw
			.split(/\r?\n/)
			.map((l) => l.trim())
			.filter(Boolean);
		if (lines.length === 0) return '';
		const pick = step.status === 'running' ? lines[lines.length - 1] : lines[0];
		return pick.length > 140 ? `${pick.slice(0, 140)}…` : pick;
	}

	/** The thread a delegated subagent runs in, as the list has it now. */
	function delegatedThread(step: ToolStep): ThreadSummary | undefined {
		if (!step.thread_id) return undefined;
		const m = targetMachine;
		return workspaceStore.threads.find((t) => t.id === step.thread_id && t.machine === m);
	}

	function effectiveSubagentStatus(step: ToolStep): 'running' | 'ok' | 'error' {
		const t = delegatedThread(step);
		if (t) {
			if (t.status === 'working' || t.status === 'needs_you') return 'running';
			return t.status === 'error' ? 'error' : 'ok';
		}
		return step.subagent_status ?? step.status;
	}

	/** How long its first turn ran. A thread you wrote to later has no one duration. */
	function delegatedDuration(t: ThreadSummary | undefined): number | undefined {
		if (!t?.created_at || t.turn_count > 1) return undefined;
		return Date.parse(t.updated_at) - Date.parse(t.created_at);
	}

	function openDelegated(step: ToolStep): void {
		const m = targetMachine;
		if (!step.thread_id || !m) return;
		if (
			isWorkspaceFeatureEnabled('nestedThreadSplit') &&
			typeof workspaceStore.openSideThread === 'function'
		) {
			workspaceStore.openSideThread(m, step.thread_id);
		} else {
			void workspaceStore.selectThread(m, step.thread_id);
		}
	}

	function openDelegatedFull(step: ToolStep): void {
		const m = targetMachine;
		if (step.thread_id && m) void workspaceStore.selectThread(m, step.thread_id);
	}

	let stopping = $state<Record<string, boolean>>({});
	async function stopDelegated(threadId: string): Promise<void> {
		const m = targetMachine;
		if (!m || stopping[threadId]) return;
		stopping = { ...stopping, [threadId]: true };
		try {
			await api.cancelTurn(m, threadId);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not stop the subagent'));
		} finally {
			stopping = { ...stopping, [threadId]: false };
		}
	}

	/**
	 * A right-click on a step: its command, its file or its delegated thread.
	 * A thinking step and a step with one action have no menu; the thread's
	 * answers. The copies go through `copyText`, so "Copied" shows on the step.
	 */
	function stepContextMenu(step: ToolStep, el: Element): ContextMenuInput[] | null {
		if (step.kind === 'think') return null;
		const selection = selectedText(el);
		const copySelection: ContextMenuInput = Boolean(selection) && {
			type: 'item',
			id: 'copy',
			label: 'Copy',
			icon: 'copy',
			shortcut: '⌘C',
			run: () => copyToClipboard(selection)
		};

		const child = delegatedThread(step);
		if (child) {
			const output = step.output ?? '';
			return menuOrNull([
				copySelection,
				isWorkspaceFeatureEnabled('nestedThreadSplit') && {
					type: 'item',
					id: 'open-split',
					label: 'Open in split',
					icon: 'thread-side',
					run: () => openDelegated(step)
				},
				{
					type: 'item',
					id: 'open-centre',
					label: 'Open in the centre',
					icon: 'promote',
					run: () => openDelegatedFull(step)
				},
				(Boolean(output) || Boolean(step.omitted?.fields.includes('output'))) && {
					type: 'item',
					id: 'copy-result',
					label: 'Copy result',
					icon: 'copy',
					run: () => void copyStepText(`subout-${step.id}`, step, 'output')
				},
				child.status === 'working' && {
					type: 'item',
					id: 'stop',
					label: 'Stop',
					icon: 'stop',
					disabled: Boolean(stopping[child.id]),
					run: () => stopDelegated(child.id)
				}
			]);
		}

		if (step.kind === 'bash') {
			const cmd = bashCommandText(step);
			const output = step.output ?? '';
			return menuOrNull([
				copySelection,
				Boolean(cmd) && {
					type: 'item',
					id: 'copy-command',
					label: 'Copy command',
					icon: 'copy',
					run: () => copyText(`cmd-${step.id}`, cmd)
				},
				(Boolean(output) || Boolean(step.omitted?.fields.includes('output'))) && {
					type: 'item',
					id: 'copy-output',
					label: 'Copy output',
					icon: 'copy',
					run: () => void copyStepText(`out-${step.id}`, step, 'output')
				},
				Boolean(cmd) &&
					terminalPanel.scriptsSupported && {
						type: 'item',
						id: 'run-in-terminal',
						label: 'Run in terminal',
						icon: 'terminal',
						run: () => terminalPanel.runCommand(cmd)
					}
			]);
		}

		const path = step.file_path ?? '';
		if (!path) return null;
		return menuOrNull([
			{ type: 'header', label: fileBaseName(path) },
			copySelection,
			{
				type: 'item',
				id: 'open-file',
				label: 'Open',
				icon: 'file',
				run: () =>
					workspaceStore.openFile(path, {
						startLine: step.start_line,
						endLine: step.end_line,
						worktree: targetWorktree
					})
			},
			{
				type: 'item',
				id: 'copy-path',
				label: 'Copy path',
				icon: 'copy',
				run: () => copyText(`path-${step.id}`, path)
			}
		]);
	}

	function flattenSubsteps(substeps?: ToolStep[]): (ToolStep & { _rolePrefix?: string })[] {
		if (!Array.isArray(substeps) || substeps.length === 0) return [];
		const out: (ToolStep & { _rolePrefix?: string })[] = [];
		for (const child of substeps) {
			if (child.kind === 'subagent' && Array.isArray(child.substeps) && child.substeps.length > 0) {
				const prefix = child.subagent_role || child.label;
				for (const grand of child.substeps) {
					out.push({
						...grand,
						id: `${child.id}::${grand.id}`,
						_rolePrefix: prefix
					});
				}
			} else {
				out.push(child);
			}
		}
		return out;
	}

	function bashCommandText(step: ToolStep): string {
		return (step.command || step.detail || '').trim();
	}

	function hasDetail(step: ToolStep): boolean {
		if (step.kind === 'subagent') {
			return Boolean(
				(step.substeps && step.substeps.length > 0) ||
					step.omitted ||
					step.output ||
					step.detail ||
					effectiveSubagentStatus(step) === 'running'
			);
		}
		return Boolean(
			step.omitted ||
				step.command ||
				step.detail ||
				step.output ||
				step.error_msg ||
				step.file_path ||
				step.summary ||
				step.exit_code !== undefined ||
				step.old_string !== undefined ||
				step.new_string !== undefined
		);
	}

	function leftOutEdit(step: ToolStep): boolean {
		return Boolean(
			step.omitted &&
				!step.omitted.loaded &&
				(step.omitted.fields.includes('new_string') || step.omitted.fields.includes('old_string'))
		);
	}

	function isDiffStep(step: ToolStep): boolean {
		return (
			(step.kind === 'edit' || step.kind === 'write') &&
			(Boolean(step.old_string) || Boolean(step.new_string) || leftOutEdit(step))
		);
	}

	function getStepDiff(step: ToolStep): ComputedDiff {
		if (leftOutEdit(step)) {
			return { hunks: [], additions: step.omitted?.added ?? 0, deletions: step.omitted?.removed ?? 0 };
		}
		return computeInlineEditDiff(step.old_string ?? '', step.new_string ?? '', {
			context: 2,
			filePath: step.file_path
		});
	}

	function formatLineRange(step: ToolStep): string {
		if (step.start_line && step.end_line) {
			return `(${step.start_line}–${step.end_line})`;
		}
		if (step.start_line) {
			return `(${step.start_line}+)`;
		}
		return '';
	}

	interface NumberedCodeLine {
		ln: number;
		text: string;
	}

	const LINE_NUM_ARROW_RE = /^\s*(\d+)→(.*)$/;
	const LINE_NUM_COLON_RE = /^\s*(\d+):\s?(.*)$/;
	const LINE_NUM_TAB_RE = /^\s*(\d+)\t(.*)$/;

	function parseReadLines(step: ToolStep): NumberedCodeLine[] {
		const raw = (step.output ?? '').replace(/\r\n/g, '\n');
		if (!raw) return [];
		const rawLines = raw.split('\n');
		if (rawLines.length > 1 && rawLines[rawLines.length - 1] === '') {
			rawLines.pop();
		}
		const firstNonEmpty = rawLines.find((l) => l.length > 0) ?? '';
		const arrowMode = LINE_NUM_ARROW_RE.test(firstNonEmpty);
		const colonMode = !arrowMode && LINE_NUM_COLON_RE.test(firstNonEmpty);
		const tabMode = !arrowMode && !colonMode && LINE_NUM_TAB_RE.test(firstNonEmpty);
		const tabOffset = tabMode && /^\s*0\t/.test(firstNonEmpty) ? 1 : 0;
		const baseStart = step.start_line && step.start_line > 0 ? step.start_line : 1;

		return rawLines.map((line, i) => {
			if (arrowMode) {
				const m = LINE_NUM_ARROW_RE.exec(line);
				if (m) return { ln: Number(m[1]), text: m[2] };
			} else if (colonMode) {
				const m = LINE_NUM_COLON_RE.exec(line);
				if (m) return { ln: Number(m[1]), text: m[2] };
			} else if (tabMode) {
				const m = LINE_NUM_TAB_RE.exec(line);
				if (m) return { ln: Number(m[1]) + tabOffset, text: m[2] };
			}
			return { ln: baseStart + i, text: line };
		});
	}

	function detectPorts(text?: string): number[] {
		if (!text) return [];
		const found: number[] = [];
		const re = /(?:localhost|127\.0\.0\.1|0\.0\.0\.0):(\d{4,5})\b/g;
		let match: RegExpExecArray | null = re.exec(text);
		while (match !== null) {
			const port = Number(match[1]);
			if (port >= 1024 && port <= 65535 && !found.includes(port)) {
				found.push(port);
			}
			match = re.exec(text);
		}
		return found.slice(0, 4);
	}

	/**
	 * The ports a command printed that an app still answers on. A chip for a
	 * server that has stopped would open a dead Preview, so it goes with the app.
	 */
	function printedPorts(step: ToolStep): number[] {
		return step.output ? detectPorts(step.output) : (step.omitted?.ports ?? []);
	}

	function livePorts(printed: number[]): ListeningPort[] {
		if (printed.length === 0) return [];
		return filterPreviewablePorts(workspaceStore.ports, workspaceSelfPort()).filter((p) =>
			printed.includes(p.port)
		);
	}

	const IMPERATIVE_STEP_RE =
		/^Run\s+((?:Check|Create|Verify|Inspect|List|Read|Search|Run|Build|Test|Fetch|Find|Get|Show|Update|Delete|Remove|Install|Start|Stop|Restart|Open|Close|Write|Edit|Compare|Count|Clone|Pull|Push|Commit|Merge|Rebase|Deploy|Lint|Format|Clean|Reset|Revert|Diff|Log|Status|Watch|Query|Curl|Print|Display|Summarize|Analyze|Trace|Debug|Profile|Monitor|Validate|Generate|Export|Import|Copy|Move|Rename|Sync|Upload|Download|Kill|Wait|Sleep)\b.*)$/;

	function formatStepLabel(label: string): string {
		const match = IMPERATIVE_STEP_RE.exec(label);
		return match ? match[1] : label;
	}

	interface RowTitleParts {
		verb: string;
		primary: string;
		meta: string;
		fullTitle?: string;
		isCodePrimary?: boolean;
		isFilePrimary?: boolean;
	}

	function stepRowTitle(step: ToolStep, duplicateBasenames: Set<string>): RowTitleParts {
		const isRunning = step.status === 'running' && !paused;
		const isErr = step.status === 'error';

		switch (step.kind) {
			case 'read': {
				const base = basename(step.file_path) || step.label.replace(/^Read\s+/i, '');
				const dupDir =
					step.file_path && duplicateBasenames.has(base) ? parentHint(step.file_path) : '';
				const range = formatLineRange(step);
				const metaParts = [dupDir, range].filter(Boolean);
				return {
					verb: isRunning || isErr ? 'Reading' : 'Read',
					primary: base,
					meta: metaParts.join(' '),
					fullTitle: step.file_path || step.label,
					isFilePrimary: true
				};
			}
			case 'write': {
				const base = basename(step.file_path) || step.label.replace(/^Write\s+/i, '');
				const dupDir =
					step.file_path && duplicateBasenames.has(base) ? parentHint(step.file_path) : '';
				return {
					verb: isRunning ? 'Creating' : 'Created',
					primary: base,
					meta: dupDir,
					fullTitle: step.file_path || step.label,
					isFilePrimary: true
				};
			}
			case 'edit': {
				const base = basename(step.file_path) || step.label.replace(/^Edit\s+/i, '');
				const dupDir =
					step.file_path && duplicateBasenames.has(base) ? parentHint(step.file_path) : '';
				return {
					verb: isRunning ? 'Editing' : 'Edited',
					primary: base,
					meta: dupDir,
					fullTitle: step.file_path || step.label,
					isFilePrimary: true
				};
			}
			case 'bash': {
				const summary = (step.summary ?? '').trim();
				const cmd = bashCommandText(step);
				// The lead's own goal commands read as what they did; the goal's page shows the rest.
				const goalLine = goalCommandLine(cmd || step.label, isRunning);
				if (goalLine) {
					// Quiet, like "Ran 2 commands": only a decision's own words stand out.
					const at = goalLine.indexOf(': ');
					return at > 0
						? { verb: goalLine.slice(0, at), primary: goalLine.slice(at + 2), meta: '', fullTitle: goalLine }
						: { verb: goalLine, primary: '', meta: '', fullTitle: goalLine };
				}
				if (summary) {
					return {
						verb: '',
						primary: summary,
						meta: '',
						fullTitle: cmd || summary
					};
				}
				const oneLine = cmd ? cmd.replace(/\s+/g, ' ') : formatStepLabel(step.label);
				return {
					verb: isRunning ? 'Running' : 'Ran',
					primary: oneLine,
					meta: '',
					fullTitle: cmd || step.label,
					isCodePrimary: Boolean(cmd)
				};
			}
			case 'search': {
				if (step.label.startsWith('List ')) {
					const target = step.file_path || step.label.slice(5);
					return {
						verb: isRunning ? 'Listing' : 'Listed',
						primary: basename(target) || target,
						meta: parentHint(target),
						fullTitle: target,
						isFilePrimary: true
					};
				}
				if (step.label.startsWith('Fetch ')) {
					const url = step.detail || step.label.slice(6);
					return {
						verb: isRunning ? 'Fetching' : 'Fetched',
						primary: url,
						meta: '',
						fullTitle: url
					};
				}
				const query = step.detail || step.label.replace(/^Search\s+/i, '');
				return {
					verb: isRunning ? 'Searching' : 'Searched',
					primary: query,
					meta: step.file_path ? `in ${basename(step.file_path)}` : '',
					fullTitle: step.label
				};
			}
			default:
				return {
					verb: '',
					primary: formatStepLabel(step.label),
					meta: '',
					fullTitle: step.detail || step.label
				};
		}
	}

	let duplicateBasenames = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside derived
		const seen = new Map<string, Set<string>>();
		for (const s of safeSteps) {
			if (!s.file_path) continue;
			const base = basename(s.file_path);
			let paths = seen.get(base);
			if (!paths) {
				// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside derived
				paths = new Set<string>();
				seen.set(base, paths);
			}
			paths.add(s.file_path);
		}
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- derived return value, replaced on recompute
		const dups = new Set<string>();
		for (const [base, paths] of seen) {
			if (paths.size > 1) dups.add(base);
		}
		return dups;
	});

	let totalStepMs = $derived.by(() => {
		if (durationMs && durationMs > 0) return durationMs;
		return safeSteps.reduce((acc, s) => acc + (s.duration_ms ?? 0), 0);
	});

	interface GroupSummary {
		verb: string;
		primary: string;
		tail: string;
		deltaAdd: number;
		deltaDel: number;
		hasError: boolean;
		shimmer: boolean;
		isFilePrimary?: boolean;
	}

	function capitalize(s: string): string {
		return s ? s.charAt(0).toUpperCase() + s.slice(1) : s;
	}

	let groupSummary = $derived.by<GroupSummary>(() => {
		const collapsedOthersOnly = !isExpanded && pinnedSteps.length > 0 && foldedSteps.length > 0;
		const list = collapsedOthersOnly ? foldedSteps : safeSteps;
		let deltaAdd = 0;
		let deltaDel = 0;
		let failCount = 0;

		for (const s of list) {
			if (s.status === 'error') failCount += 1;
			if (isDiffStep(s)) {
				const d = getStepDiff(s);
				deltaAdd += d.additions;
				deltaDel += d.deletions;
			}
		}

		const live = streaming && !paused;
		const running = live
			? list.find((s) => s.status === 'running' && s.kind !== 'subagent')
			: undefined;
		// Their rows name them, so the head counts them.
		const subsRunning = live
			? list.filter((s) => s.kind === 'subagent' && effectiveSubagentStatus(s) === 'running').length
			: 0;
		if (!running && subsRunning > 0) {
			return {
				verb: `${subsRunning} ${subsRunning === 1 ? 'subagent' : 'subagents'} working`,
				primary: '',
				tail: `${list.length} ${list.length === 1 ? 'step' : 'steps'}`,
				deltaAdd,
				deltaDel,
				hasError: failCount > 0,
				shimmer: true
			};
		}
		if (running) {
			const rt = stepRowTitle(running, duplicateBasenames);
			const activeText =
				running.kind === 'think'
					? 'Thinking'
					: [rt.verb, rt.primary].filter(Boolean).join(' ');
			return {
				verb: activeText,
				primary: '',
				tail: `${list.length} ${list.length === 1 ? 'step' : 'steps'}`,
				deltaAdd,
				deltaDel,
				hasError: failCount > 0,
				shimmer: true
			};
		}

		// Keep a calm live header and stable step count during inter-tool LLM gaps.
		if (streaming && !paused) {
			return {
				verb: 'Working',
				primary: '',
				tail: `${list.length} ${list.length === 1 ? 'step' : 'steps'}`,
				deltaAdd,
				deltaDel,
				hasError: failCount > 0,
				shimmer: true
			};
		}

		const allThink = list.length > 0 && list.every((s) => s.kind === 'think');
		if (allThink) {
			const durMs = collapsedOthersOnly
				? list.reduce((acc, s) => acc + (s.duration_ms ?? 0), 0)
				: totalStepMs;
			const dur = formatDuration(durMs);
			return {
				verb: 'Thought',
				primary: '',
				tail: dur ? `· ${dur}` : '',
				deltaAdd: 0,
				deltaDel: 0,
				hasError: false,
				shimmer: false
			};
		}

		// Same-file write + edit coalescing (e.g., "Created and edited probe.txt +9 -2")
		const nonThink = list.filter((s) => s.kind !== 'think');
		const allFileMods =
			nonThink.length > 0 &&
			nonThink.every((s) => (s.kind === 'write' || s.kind === 'edit') && Boolean(s.file_path));
		if (allFileMods) {
			const uniqueFiles = Array.from(new Set(nonThink.map((s) => s.file_path!)));
			const hasWrite = nonThink.some((s) => s.kind === 'write');
			const hasEdit = nonThink.some((s) => s.kind === 'edit');
			const verb =
				hasWrite && hasEdit ? 'Created and edited' : hasWrite ? 'Created' : 'Edited';
			if (uniqueFiles.length === 1) {
				return {
					verb,
					primary: basename(uniqueFiles[0]),
					tail: failCount > 0 ? `(${failCount} failed)` : '',
					deltaAdd,
					deltaDel,
					hasError: failCount > 0,
					shimmer: false,
					isFilePrimary: true
				};
			}
			return {
				verb: `${verb} ${uniqueFiles.length} files`,
				primary: '',
				tail: failCount > 0 ? `(${failCount} failed)` : '',
				deltaAdd,
				deltaDel,
				hasError: failCount > 0,
				shimmer: false
			};
		}

		// Build semantic English clauses grouped by tool category in order of first appearance.
		const bashSteps = nonThink.filter((s) => s.kind === 'bash');
		const readSteps = nonThink.filter((s) => s.kind === 'read');
		const modSteps = nonThink.filter((s) => s.kind === 'edit' || s.kind === 'write');
		const searchSteps = nonThink.filter((s) => s.kind === 'search');
		const subSteps = nonThink.filter((s) => s.kind === 'subagent');
		const otherSteps = nonThink.filter(
			(s) =>
				s.kind !== 'bash' &&
				s.kind !== 'read' &&
				s.kind !== 'edit' &&
				s.kind !== 'write' &&
				s.kind !== 'search' &&
				s.kind !== 'subagent'
		);

		type CatKey = 'bash' | 'read' | 'mod' | 'search' | 'sub' | 'other';
		const order: CatKey[] = [];
		const addOrder = (k: CatKey) => {
			if (!order.includes(k)) order.push(k);
		};
		for (const s of nonThink) {
			if (s.kind === 'bash') addOrder('bash');
			else if (s.kind === 'read') addOrder('read');
			else if (s.kind === 'edit' || s.kind === 'write') addOrder('mod');
			else if (s.kind === 'search') addOrder('search');
			else if (s.kind === 'subagent') addOrder('sub');
			else addOrder('other');
		}

		const clauses: string[] = [];
		for (const cat of order) {
			if (cat === 'bash' && bashSteps.length > 0) {
				clauses.push(
					`ran ${bashSteps.length} ${bashSteps.length === 1 ? 'command' : 'commands'}`
				);
			} else if (cat === 'read' && readSteps.length > 0) {
				if (readSteps.length === 1) {
					const r0 = readSteps[0];
					const name = basename(r0.file_path) || '1 file';
					clauses.push(r0.status === 'error' ? `tried to read ${name}` : `read ${name}`);
				} else {
					clauses.push(`read ${readSteps.length} files`);
				}
			} else if (cat === 'mod' && modSteps.length > 0) {
				const files = Array.from(new Set(modSteps.map((s) => s.file_path).filter(Boolean)));
				const hasW = modSteps.some((s) => s.kind === 'write');
				const hasE = modSteps.some((s) => s.kind === 'edit');
				const verb = hasW && hasE ? 'created and edited' : hasW ? 'created' : 'edited';
				if (files.length === 1) {
					clauses.push(`${verb} ${basename(files[0]!)}`);
				} else {
					clauses.push(`${verb} ${files.length || modSteps.length} files`);
				}
			} else if (cat === 'search' && searchSteps.length > 0) {
				clauses.push(
					searchSteps.length === 1 ? 'searched files' : `searched ${searchSteps.length} times`
				);
			} else if (cat === 'sub' && subSteps.length > 0) {
				clauses.push(
					`ran ${subSteps.length} ${subSteps.length === 1 ? 'subagent' : 'subagents'}`
				);
			} else if (cat === 'other' && otherSteps.length > 0) {
				clauses.push(
					`ran ${otherSteps.length} ${otherSteps.length === 1 ? 'tool' : 'tools'}`
				);
			}
		}

		if (clauses.length === 0) {
			return {
				verb: `${list.length} ${list.length === 1 ? 'step' : 'steps'}`,
				primary: '',
				tail: '',
				deltaAdd,
				deltaDel,
				hasError: failCount > 0,
				shimmer: false
			};
		}

		const sentence = capitalize(clauses.join(', '));
		const tail = failCount > 0 ? `(${failCount} failed)` : '';

		return {
			verb: sentence,
			primary: '',
			tail,
			deltaAdd,
			deltaDel,
			hasError: failCount > 0,
			shimmer: false
		};
	});
</script>

{#snippet renderLayer2(step: ToolStep, isThink: boolean, isSubagent: boolean, subStatus: 'running' | 'ok' | 'error', flatSubs: (ToolStep & { _rolePrefix?: string })[], stepDiff: ComputedDiff | null, standalone: boolean)}
	{#if isThink}
		<div class="think-detail ws-scroll">{thinkBodyText(step)}</div>
	{:else if isSubagent}
		<div class="subagent-body" class:is-standalone-card={standalone}>
			{#if step.detail}
				<div class="subagent-prompt">
					<span class="subagent-section-label">Task</span>
					<div class="subagent-prompt-text ws-scroll">{step.detail}</div>
				</div>
			{/if}

			{#if flatSubs.length === 0 && subStatus === 'running'}
				<div class="subagent-starting">
					<span class="ws-text-shimmer">{step.summary ? step.summary : 'Running in background…'}</span>
				</div>
			{:else if flatSubs.length > 0}
				<div class="subagent-steps">
					{#each flatSubs as sub (sub.id)}
						{@render renderStepItem(sub, true, false)}
					{/each}
				</div>
			{/if}

			{#if subStatus === 'error' && step.error_msg}
				<div class="subagent-err">{step.error_msg}</div>
			{:else if step.output}
				<div class="subagent-reply">
					<div class="subagent-reply-head">
						<span class="subagent-section-label">Result</span>
						<button
							type="button"
							class="l2-copy ws-interactive"
							title="Copy result"
							onclick={() => copyText(`subout-${step.id}`, step.output ?? '')}
						>
							<Icons name={copiedKey === `subout-${step.id}` ? 'check' : 'copy'} size={11} />
							<span>{copiedKey === `subout-${step.id}` ? 'Copied' : 'Copy'}</span>
						</button>
					</div>
					<div class="subagent-output ws-scroll">{step.output}</div>
				</div>
			{/if}
		</div>
	{:else}
		<div class="layer2">
			{#if step.kind === 'edit' || step.kind === 'write'}
				{#if step.file_path}
					<div class="l2-bar">
						<button
							type="button"
							class="l2-path l2-path--link ws-mono ws-interactive"
							title={`Open ${step.file_path} in viewer`}
							onclick={() =>
								workspaceStore.openFile(step.file_path!, {
									startLine: step.start_line,
									endLine: step.end_line,
									worktree: targetWorktree
								})}
						>
							{step.file_path}
						</button>
						<button
							type="button"
							class="l2-copy ws-interactive"
							onclick={() => copyText(`path-${step.id}`, step.file_path ?? '')}
						>
							<Icons name={copiedKey === `path-${step.id}` ? 'check' : 'copy'} size={11} />
							<span>{copiedKey === `path-${step.id}` ? 'Copied' : 'Copy'}</span>
						</button>
					</div>
				{/if}

				{#if step.status === 'error' && (step.error_msg || !stepDiff || stepDiff.hunks.length === 0)}
					<div class="l2-err">{step.error_msg || step.output || 'Edit failed'}</div>
				{:else if stepDiff && stepDiff.hunks.length > 0}
					<div class="diff-card ws-diff-code ws-scroll">
						{#each stepDiff.hunks as hunk, hunkIdx (hunk.header + hunkIdx)}
							{#if hunkIdx > 0}
								<div class="diff-sep" aria-hidden="true"></div>
							{/if}
							{#each hunk.lines as line, idx (idx)}
								<div
									class="diff-row"
									class:is-add={line.kind === 'add'}
									class:is-del={line.kind === 'del'}
								>
									<span class="diff-ln ws-tabular">
										{line.kind === 'del' ? (line.oldLine ?? '') : (line.newLine ?? line.oldLine ?? '')}
									</span>
									<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderDiffLineHtml escapes all text -->
									<span class="diff-code">{@html renderDiffLineHtml(line, step.file_path)}</span>
								</div>
							{/each}
						{/each}
					</div>
				{:else if step.output}
					<pre class="l2-out ws-scroll ws-mono">{step.output}</pre>
				{/if}
			{:else if step.kind === 'bash'}
				{@const cmd = bashCommandText(step)}
				{#if cmd}
					<div class="bash-cmd-box ws-code-block ws-cmd-strip">
						<div class="bash-cmd-row">
							<span class="bash-prompt ws-mono" aria-hidden="true">$</span>
							<!-- eslint-disable-next-line svelte/no-at-html-tags -- highlightCode escapes all text -->
							<code class="bash-cmd-code ws-mono">{@html highlightCode(cmd, 'bash').html}</code>
							<button
								type="button"
								class="l2-copy ws-interactive"
								title="Copy command"
								onclick={() => copyText(`cmd-${step.id}`, cmd)}
							>
								<Icons name={copiedKey === `cmd-${step.id}` ? 'check' : 'copy'} size={11} />
								<span>{copiedKey === `cmd-${step.id}` ? 'Copied' : 'Copy'}</span>
							</button>
							{@render inTerminal(cmd)}
						</div>
					</div>
				{/if}

				{#if step.exit_code !== undefined && step.exit_code !== 0}
					<div class="l2-err">Exit code {step.exit_code}</div>
				{:else if step.status === 'error' && step.error_msg}
					<div class="l2-err">{step.error_msg}</div>
				{/if}

				{#if step.output}
					<div class="l2-out-wrap">
						<div class="l2-out-head">
							<span class="l2-out-label">Output</span>
							<button
								type="button"
								class="l2-copy ws-interactive"
								title="Copy output"
								onclick={() => copyText(`out-${step.id}`, step.output ?? '')}
							>
								<Icons name={copiedKey === `out-${step.id}` ? 'check' : 'copy'} size={11} />
								<span>{copiedKey === `out-${step.id}` ? 'Copied' : 'Copy'}</span>
							</button>
						</div>
						<pre class="l2-out ws-scroll ws-mono">{step.output}</pre>
					</div>
				{/if}
			{:else if step.kind === 'read'}
				{@const imageRead = isImageToolStep(step)}
				{#if step.file_path}
					<div class="l2-bar">
						<button
							type="button"
							class="l2-path l2-path--link ws-mono ws-interactive"
							title={`Open ${step.file_path} in viewer`}
							onclick={() =>
								workspaceStore.openFile(step.file_path!, {
									startLine: step.start_line,
									endLine: step.end_line,
									worktree: targetWorktree
								})}
						>
							{step.file_path}
						</button>
						<button
							type="button"
							class="l2-copy ws-interactive"
							title={imageRead ? 'Copy path' : 'Copy output'}
							onclick={() =>
								copyText(
									`read-${step.id}`,
									imageRead ? step.file_path || '' : step.output || step.file_path || ''
								)}
						>
							<Icons name={copiedKey === `read-${step.id}` ? 'check' : 'copy'} size={11} />
							<span>{copiedKey === `read-${step.id}` ? 'Copied' : 'Copy'}</span>
						</button>
					</div>
				{/if}

				{#if step.status === 'error'}
					<div class="l2-err">{step.error_msg || step.output || 'File not found'}</div>
				{:else if imageRead && step.file_path}
					<ToolReadImage
						machine={targetMachine}
						filePath={step.file_path}
						worktree={targetWorktree}
						hintMime={extractBinaryImageMime(step.output)}
					/>
				{:else if step.output}
					{@const codeLines = parseReadLines(step)}
					<div class="read-card ws-diff-code ws-scroll">
						{#each codeLines as cl, idx (idx)}
							<div class="read-row">
								<span class="diff-ln ws-tabular">{cl.ln}</span>
								<!-- eslint-disable-next-line svelte/no-at-html-tags -- highlightLine escapes all text -->
								<span class="diff-code">{@html highlightLine(cl.text, step.file_path)}</span>
							</div>
						{/each}
					</div>
				{/if}
			{:else}
				{@const imageStep = isImageToolStep(step)}
				{#if step.file_path || step.detail}
					<div class="l2-bar">
						{#if step.file_path}
							<button
								type="button"
								class="l2-path l2-path--link ws-mono ws-interactive"
								title={`Open ${step.file_path} in viewer`}
								onclick={() =>
									workspaceStore.openFile(step.file_path!, {
										startLine: step.start_line,
										endLine: step.end_line,
										worktree: targetWorktree
									})}
							>
								{step.file_path}
							</button>
						{:else}
							<span class="l2-path ws-mono">{step.detail}</span>
						{/if}
						<button
							type="button"
							class="l2-copy ws-interactive"
							onclick={() => copyText(`det-${step.id}`, step.detail || step.file_path || '')}
						>
							<Icons name={copiedKey === `det-${step.id}` ? 'check' : 'copy'} size={11} />
							<span>{copiedKey === `det-${step.id}` ? 'Copied' : 'Copy'}</span>
						</button>
					</div>
				{/if}
				{#if step.status === 'error' && step.error_msg}
					<div class="l2-err">{step.error_msg}</div>
				{/if}
				{#if imageStep && step.file_path}
					<ToolReadImage
						machine={targetMachine}
						filePath={step.file_path}
						worktree={targetWorktree}
						hintMime={extractBinaryImageMime(step.output)}
					/>
				{:else if step.output}
					<pre class="l2-out ws-scroll ws-mono">{step.output}</pre>
				{/if}
			{/if}
		</div>
	{/if}
{/snippet}

{#snippet renderStepItem(step: ToolStep & { _rolePrefix?: string }, nested: boolean, standalone: boolean)}
	{@const child = delegatedThread(step)}
	{@const opensThread = Boolean(child)}
	{@const expandable = !opensThread && hasDetail(step)}
	{@const durMs = child ? delegatedDuration(child) : step.duration_ms}
	{@const diffStep = isDiffStep(step)}
	{@const stepDiff = diffStep ? getStepDiff(step) : null}
	{@const stepOpen = isStepOpen(step)}
	{@const ports = step.kind === 'bash' ? livePorts(printedPorts(step)) : []}
	{@const isThink = step.kind === 'think'}
	{@const isSubagent = step.kind === 'subagent' && !nested}
	{@const subStatus = isSubagent ? effectiveSubagentStatus(step) : step.status}
	{@const flatSubs = isSubagent ? flattenSubsteps(step.substeps) : []}
	{@const latestSub = flatSubs.length > 0 ? flatSubs[flatSubs.length - 1] : undefined}
	{@const thinkPreview = isThink && !stepOpen ? thinkPreviewLine(step) : ''}
	{@const isRunning = subStatus === 'running' && !paused}
	{@const mine = !nested && isMine(step)}
	{@const titleParts = mine
		? {
				verb: isRunning ? 'Running' : 'You ran',
				primary: bashCommandText(step) || step.label,
				meta: '',
				fullTitle: bashCommandText(step) || step.label,
				isCodePrimary: true,
				isFilePrimary: false
			}
		: stepRowTitle(step, duplicateBasenames)}

	<div
		class="step-item"
		class:is-standalone={standalone}
		class:is-nested={nested}
		class:is-error={subStatus === 'error'}
		class:is-running={isRunning}
		class:is-open={stepOpen}
		data-step-id={step.id}
		data-by-user={mine || undefined}
		use:contextMenuTarget={{
			label: 'Step actions',
			build: (_event, el) => stepContextMenu(step, el)
		}}
	>
		<div class="step-row" class:is-think={isThink} class:is-subagent={isSubagent}>
			<button
				type="button"
				class="step-trigger ws-interactive"
				disabled={!expandable && !opensThread}
				aria-expanded={expandable ? stepOpen : undefined}
				title={opensThread ? 'Open its thread' : titleParts.fullTitle}
				data-testid={opensThread ? 'delegated-subagent-row' : undefined}
				onclick={() => {
					if (opensThread) openDelegated(step);
					else if (expandable) toggleStep(step.id);
				}}
				ondblclick={() => {
					if (opensThread) openDelegatedFull(step);
				}}
			>
				{#if !standalone || isSubagent || isThink}
					<span class="step-icon" class:is-running={isRunning}>
						{#if subStatus === 'error' && !mine}
							<span class="step-err-icon"><Icons name="alert" size={13} /></span>
						{:else if child?.status === 'needs_you'}
							<span class="ws-status-dot ws-status-dot--approval" aria-hidden="true"></span>
						{:else if isSubagent && isRunning}
							<WorkMark />
						{:else}
							<Icons name={stepIcon(step)} size={13} />
						{/if}
					</span>
				{/if}

				{#if isThink}
					<span class="think-label" class:ws-text-shimmer={isRunning}>
						{step.status === 'running' ? 'Thinking' : 'Thought'}
					</span>
					{#if thinkPreview}
						<span class="think-preview">{thinkPreview}</span>
					{/if}
				{:else if isSubagent}
					{@const liveSubHint = isRunning && !stepOpen ? (child ? (child.status === 'needs_you' ? 'Asks you' : (child.status_line ?? '')) : step.summary || (latestSub?.label ? formatStepLabel(latestSub.label) : '')) : ''}
					<span class="step-primary" class:ws-text-shimmer={isRunning}>
						{child?.title || formatStepLabel(step.label)}
					</span>
					{#if step.subagent_role}
						<span class="subagent-role">{step.subagent_role}</span>
					{/if}
					{#if flatSubs.length > 0}
						<span class="subagent-count ws-tabular">
							{flatSubs.length} {flatSubs.length === 1 ? 'step' : 'steps'}
						</span>
					{/if}
					{#if liveSubHint}
						<span class="subagent-live-hint">· {liveSubHint}</span>
					{/if}
				{:else}
					{#if step._rolePrefix}
						<span class="subagent-prefix">{step._rolePrefix}</span>
					{/if}
					{#if titleParts.verb}
						<span class="step-verb" class:ws-text-shimmer={isRunning}>{titleParts.verb}</span>
					{/if}
					{#if titleParts.primary}
						<span
							class="step-primary"
							class:ws-mono={titleParts.isCodePrimary || titleParts.isFilePrimary}
							class:is-file={titleParts.isFilePrimary}
							class:ws-text-shimmer={isRunning && !titleParts.verb}
							use:watchCut={mine ? step.id : null}
						>
							{titleParts.primary}
						</span>
					{/if}
					{#if titleParts.meta}
						<span class="step-meta ws-tabular">{titleParts.meta}</span>
					{/if}
				{/if}

				{#if stepDiff && (stepDiff.additions > 0 || stepDiff.deletions > 0)}
					<span class="step-delta ws-mono ws-tabular">
						{#if stepDiff.additions > 0}
							<span class="delta-add">+{stepDiff.additions}</span>
						{/if}
						{#if stepDiff.deletions > 0}
							<span class="delta-del">-{stepDiff.deletions}</span>
						{/if}
					</span>
				{/if}

				{#if subStatus === 'error'}
					<span class="step-failed ws-tabular">
						{mine && step.exit_code ? `Exit ${step.exit_code}` : 'Failed'}
					</span>
				{/if}

				{#if durMs && durMs > 0 && (!standalone || isSubagent)}
					<span class="step-dur ws-tabular">{formatDuration(durMs)}</span>
				{/if}

				{#if expandable}
					<span class="step-chev" aria-hidden="true">
						<Icons name={stepOpen ? 'chevron-down' : 'chevron-right'} size={12} />
					</span>
				{:else if opensThread}
					<!-- Goes to its thread; a chevron opens a row in place. -->
					<span class="step-chev" aria-hidden="true"><Icons name="arrow-right" size={12} /></span>
				{/if}
			</button>

			{#if child && child.status === 'working'}
				<button
					type="button"
					class="step-stop ws-interactive"
					title="Stop"
					aria-label={`Stop ${child.title}`}
					disabled={stopping[child.id]}
					onclick={() => void stopDelegated(child.id)}
				>
					<Icons name="stop" size={11} />
				</button>
			{/if}

			{@render appChips(ports)}
		</div>

		{#if stepOpen && expandable}
			{#if mine}
				{@render mineBody(step)}
			{:else}
				{@render renderLayer2(step, isThink, isSubagent, subStatus, flatSubs, stepDiff, standalone)}
			{/if}
			{#if step.omitted && !step.omitted.loaded}
				<div class="step-text-wait" aria-live="polite">
					{#if textFailed}
						<span>Could not load this step.</span>
						<button type="button" class="step-text-retry ws-interactive" onclick={() => void requestText(wantedText.split('\n'))}>
							Try again
						</button>
					{:else}
						<span class="ws-text-shimmer">Loading…</span>
					{/if}
				</div>
			{/if}
		{/if}
	</div>
{/snippet}

<!-- What a `!` command printed, on the card itself: no box in the box. The buttons share
     its line, and go below when the output needs the width. -->
{#snippet mineBody(step: ToolStep)}
	{@const cmd = bashCommandText(step)}
	<div class="mine">
		{#if cmd.includes('\n') || cutRows[step.id]}
			<div class="mine-cmd ws-mono">
				<span class="mine-prompt" aria-hidden="true">$</span><code>{cmd}</code>
			</div>
		{/if}
		<!-- The row has the exit code already, and the daemon's words repeat it. -->
		{#if step.status === 'error' && step.error_msg && step.exit_code === undefined}
			<div class="l2-err">{step.error_msg}</div>
		{/if}
		{#if step.output}
			<pre class="mine-out ws-scroll ws-mono">{step.output}</pre>
		{:else if step.status !== 'running' && !step.omitted}
			<span class="l2-out-label">No output</span>
		{/if}
		<div class="mine-acts">
			{@render inTerminal(cmd)}
			{#if step.output}
				<SplitCopy
					copied={copiedKey === `out-${step.id}` || copiedKey === `cmd-${step.id}`}
					onCopyOutput={() => copyText(`out-${step.id}`, step.output ?? '')}
					onCopyCommand={() => copyText(`cmd-${step.id}`, cmd)}
				/>
			{:else}
				<button
					type="button"
					class="l2-copy ws-interactive"
					onclick={() => copyText(`cmd-${step.id}`, cmd)}
				>
					<Icons name={copiedKey === `cmd-${step.id}` ? 'check' : 'copy'} size={11} />
					<span>{copiedKey === `cmd-${step.id}` ? 'Copied' : 'Copy command'}</span>
				</button>
			{/if}
		</div>
	</div>
{/snippet}

<!-- The command goes on in a terminal of the thread's checkout, with no 50 s limit. -->
{#snippet inTerminal(cmd: string)}
	{#if terminalPanel.scriptsSupported}
		<button
			type="button"
			class="l2-copy ws-interactive"
			title="Run this command in a terminal"
			aria-label="Run in terminal"
			onclick={() => void terminalPanel.runCommand(cmd)}
		>
			<Icons name="terminal" size={11} />
			<span class="l2-long">Run in terminal</span><span class="l2-short">Terminal</span>
		</button>
	{/if}
{/snippet}

{#snippet appChips(apps: ListeningPort[])}
	{#each apps as app (app.port)}
		<button
			type="button"
			class="chip-btn chip-btn--port ws-mono ws-tabular ws-interactive"
			title={`Preview ${portLabel(app)}`}
			aria-label={`Preview ${portLabel(app)}`}
			onclick={() => workspaceStore.openPortPreview(app.port, { userPicked: true })}
		>
			:{app.port}
		</button>
	{/each}
{/snippet}

{#if safeSteps.length > 0}
	<div class="worklog" class:is-open={isExpanded} class:is-single={isSingle}>
		{#if isSingle}
			{#if isMine(safeSteps[0])}
				<!-- Alone or in a turn, a `!` command is the same row in the same card. -->
				<div class="worklog-card">{@render renderStepItem(safeSteps[0], false, false)}</div>
			{:else}
				{@render renderStepItem(safeSteps[0], false, true)}
			{/if}
		{:else}
			{#if showFoldHead}
				<div class="worklog-headrow">
					<button
						type="button"
						class="worklog-head ws-interactive"
						class:is-live={streaming && !paused}
						aria-expanded={isExpanded}
						onclick={toggleFold}
					>
						<span class="worklog-verb" class:ws-text-shimmer={groupSummary.shimmer}>
							{groupSummary.verb}
						</span>
						{#if groupSummary.primary}
							<span
								class="worklog-primary"
								class:ws-mono={groupSummary.isFilePrimary}
								class:is-file={groupSummary.isFilePrimary}
							>
								{groupSummary.primary}
							</span>
						{/if}
						<span class="worklog-meta">
							{#if groupSummary.deltaAdd > 0 || groupSummary.deltaDel > 0}
								<span class="step-delta ws-mono ws-tabular">
									{#if groupSummary.deltaAdd > 0}
										<span class="delta-add">+{groupSummary.deltaAdd}</span>
									{/if}
									{#if groupSummary.deltaDel > 0}
										<span class="delta-del">-{groupSummary.deltaDel}</span>
									{/if}
								</span>
							{/if}
							{#if groupSummary.tail}
								<span class="worklog-tail ws-tabular" class:is-err={groupSummary.hasError}>
									{groupSummary.tail}
								</span>
							{/if}
							<span class="worklog-chev" aria-hidden="true">
								<Icons name={isExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
							</span>
						</span>
					</button>
					{#if !isExpanded}
						{@render appChips(foldedApps)}
					{/if}
				</div>
			{/if}

			{#if visibleSteps.length > 0}
				<div
					class="worklog-card"
					class:is-live={streaming && !paused}
					class:has-open-step={hasAnyOpenStep}
					class:ws-scroll={streaming && !paused}
					bind:this={cardEl}
					onscroll={handleCardScroll}
				>
					{#each visibleSteps as step (step.id)}
						{@render renderStepItem(step, false, false)}
					{/each}
				</div>
			{/if}
		{/if}
	</div>
{/if}

<style>
	.step-text-wait {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 6px 10px 8px;
		font-size: 12px;
		color: var(--ws-ink-muted);
	}
	.step-text-retry {
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		color: var(--ws-ink);
		text-decoration: underline;
		cursor: pointer;
	}

	.worklog {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 6px;
		width: 100%;
		min-width: 0;
	}

	/* Collapsed / group disclosure trigger — borderless single-line inline row, zero card chrome */
	.worklog-headrow {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		width: 100%;
	}

	.worklog-head {
		display: inline-flex;
		align-items: center;
		flex-wrap: nowrap;
		gap: 5px;
		height: 26px;
		min-width: 0;
		max-width: 100%;
		padding: 1px 6px 1px 4px;
		margin-left: -4px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 1.35;
		cursor: pointer;
		text-align: left;
	}
	/* While streaming, span the card width and pin step count + chevron to the right edge
	   so changing active tool labels never shift the step counter horizontally. */
	.worklog-head.is-live {
		display: flex;
		width: calc(100% + 4px);
		padding-right: 10px;
	}

	.worklog-meta {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
		white-space: nowrap;
	}
	.worklog-head.is-live .worklog-meta {
		margin-left: auto;
	}

	.worklog-verb {
		font-weight: 450;
		color: var(--ws-ink-3);
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.worklog-primary {
		font-weight: 500;
		color: var(--ws-ink);
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.worklog-primary.is-file {
		font-size: var(--ws-text-sm);
		font-weight: 450;
		line-height: 1.35;
		padding: 1px 5px;
		border-radius: 4px;
		background: var(--ws-inline-code-bg);
		color: var(--ws-ink);
	}

	.worklog-tail {
		color: var(--ws-ink-3);
		flex: none;
		white-space: nowrap;
	}
	.worklog-tail.is-err {
		color: var(--hk-err);
	}

	.worklog-chev {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-muted);
		flex: none;
		margin-left: 1px;
	}

	/* Layer 1 expanded stacked list — ONE hairline-divided rounded card, zero nested boxes */
	.worklog-card {
		display: flex;
		flex-direction: column;
		width: 100%;
		min-width: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}
	.worklog-card.is-live {
		max-height: 280px;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
	}
	.worklog-card.is-live.has-open-step {
		max-height: 520px;
	}

	.worklog-card > .step-item {
		flex: none;
	}

	.worklog-card > .step-item + .step-item {
		border-top: 1px solid var(--ws-border-soft);
	}

	.step-item {
		position: relative;
		width: 100%;
		min-width: 0;
	}

	.step-row {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		width: 100%;
	}

	.step-trigger {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: 1;
		min-width: 0;
		min-height: 30px;
		padding: 4px 10px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 1.35;
		cursor: pointer;
		text-align: left;
	}

	/* Standalone (1-step group): borderless inline disclosure like Claude Code */
	.step-item.is-standalone > .step-row > .step-trigger {
		flex: 0 1 auto;
		min-height: 26px;
		padding: 1px 6px 1px 4px;
		margin-left: -4px;
		border-radius: var(--ws-radius-sm);
		max-width: 100%;
	}

	.step-trigger:disabled {
		cursor: default;
	}

	.step-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		flex: none;
		color: var(--ws-ink-3);
	}
	.step-icon.is-running {
		color: var(--ws-ink);
	}

	.step-err-icon {
		display: inline-flex;
		color: var(--hk-err);
	}

	.step-verb {
		flex: none;
		color: var(--ws-ink-3);
		font-weight: 450;
		white-space: nowrap;
	}

	.step-primary {
		flex: 0 1 auto;
		min-width: 0;
		color: var(--ws-ink);
		font-weight: 500;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.step-primary.ws-mono {
		font-size: var(--ws-text-sm);
		font-weight: 450;
	}
	.step-primary.is-file {
		padding: 1px 5px;
		border-radius: 4px;
		background: var(--ws-inline-code-bg);
		color: var(--ws-ink);
		line-height: 1.35;
	}

	.step-meta {
		flex: none;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		white-space: nowrap;
	}

	.step-failed {
		flex: none;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--hk-err);
		white-space: nowrap;
	}

	.step-delta {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		white-space: nowrap;
		font-size: var(--ws-text-xs);
		font-variant-numeric: tabular-nums;
		font-weight: 500;
	}
	.delta-add {
		color: var(--ws-diff-add-ink);
	}
	.delta-del {
		color: var(--ws-diff-del-ink);
	}

	.step-dur {
		margin-left: auto;
		flex: none;
		white-space: nowrap;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-muted);
	}

	.step-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-muted);
		flex: none;
		margin-left: auto;
	}
	.step-item.is-standalone > .step-row > .step-trigger .step-chev {
		margin-left: 1px;
	}
	.step-dur + .step-chev {
		margin-left: 2px;
	}

	/* Thought row & calm italic expanded prose */
	.think-label {
		flex: none;
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.think-preview {
		flex: 1 1 auto;
		min-width: 0;
		font-size: var(--ws-text-sm);
		font-style: italic;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.think-detail {
		margin: 2px 10px 10px 26px;
		padding: 4px 2px;
		max-height: 260px;
		overflow-y: auto;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		font-style: italic;
		color: var(--ws-ink-2);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	/* Stop shows with the pointer or the keyboard on the row; its thread has it always. */
	.step-row {
		position: relative;
	}
	.step-stop {
		position: absolute;
		top: 50%;
		right: 30px;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		flex: none;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		opacity: 0;
	}
	/* It takes the duration's place, so nothing in the row moves. */
	.step-row:hover .step-stop,
	.step-stop:focus-visible {
		opacity: 1;
	}
	.step-row:has(.step-stop):hover .step-dur,
	.step-row:has(.step-stop:focus-visible) .step-dur {
		visibility: hidden;
	}
	.step-stop:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.step-stop:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	@media (hover: none) {
		.step-stop {
			display: none;
		}
		.step-row:has(.step-stop):hover .step-dur {
			visibility: visible;
		}
	}

	/* Subagent metadata */
	.subagent-role {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		flex: none;
		white-space: nowrap;
	}
	.subagent-count {
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.subagent-live-hint {
		flex: 1 1 0%;
		min-width: 0;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.subagent-prefix {
		flex: none;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.subagent-body {
		display: flex;
		flex-direction: column;
		margin: 2px 10px 10px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		overflow: hidden;
		min-width: 0;
	}
	.subagent-body.is-standalone-card {
		margin: 4px 0 2px 0;
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}
	.subagent-prompt {
		display: flex;
		flex-direction: column;
		gap: 4px;
		padding: 8px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-subtle);
	}
	.subagent-section-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.subagent-prompt-text {
		max-height: 110px;
		overflow-y: auto;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-2);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}
	.subagent-steps {
		display: flex;
		flex-direction: column;
		background: transparent;
	}
	.subagent-steps > :global(.step-item + .step-item) {
		border-top: 1px solid var(--ws-border-soft);
	}
	.subagent-starting {
		display: flex;
		align-items: center;
		gap: 7px;
		padding: 8px 10px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.subagent-err {
		padding: 8px 10px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-sm);
		color: var(--hk-err);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.subagent-reply {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-subtle);
	}
	.subagent-reply-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 4px 8px 4px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-card-head-bg);
	}
	.subagent-output {
		padding: 8px 10px;
		max-height: 220px;
		overflow-y: auto;
		font-size: var(--ws-text-sm);
		line-height: 1.5;
		color: var(--ws-ink);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	.chip-btn {
		display: inline-flex;
		align-items: center;
		height: 20px;
		padding: 1px 5px;
		margin-right: 6px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--ws-control-bg);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		cursor: pointer;
		flex: none;
	}
	.chip-btn--port {
		color: var(--ws-ink);
	}

	/* ---------- Layer 2 Detail Surface ---------- */

	.layer2 {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
		padding: 4px 10px 10px 10px;
	}

	.step-item.is-standalone > .layer2 {
		padding: 4px 0 4px 0;
	}

	.l2-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-width: 0;
	}

	.l2-short {
		display: none;
	}

	.mine {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		justify-content: flex-end;
		gap: 6px 12px;
		min-width: 0;
		/* Under the words of its row, past the icon. */
		padding: 2px 10px 8px 30px;
	}

	.mine > :global(.l2-err),
	.mine-cmd {
		flex: 1 0 100%;
		min-width: 0;
		max-width: 100%;
	}

	.mine-cmd {
		display: flex;
		gap: 8px;
		color: var(--ws-ink);
		font-size: 12.5px;
		line-height: 19px;
	}

	.mine-prompt {
		flex: none;
		color: var(--ws-ink-3);
		user-select: none;
	}

	.mine-cmd code {
		min-width: 0;
		padding: 0;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.mine-out {
		flex: 1 1 auto;
		min-width: 0;
		max-width: 100%;
		max-height: 400px;
		margin: 0;
		padding: 1px 0;
		overflow: hidden auto;
		background: transparent;
		color: var(--ws-ink-2);
		font-size: 12.5px;
		line-height: 19px;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.mine > .l2-out-label {
		flex: 1 1 auto;
		line-height: 22px;
	}

	.mine-acts {
		display: flex;
		gap: 4px;
		flex: none;
	}

	.l2-path {
		min-width: 0;
		flex: 1;
		padding: 1px 5px;
		border-radius: 4px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		overflow-wrap: anywhere;
		word-break: break-word;
		line-height: 1.4;
	}

	.l2-path--link {
		border: 0;
		margin-left: -5px;
		background: transparent;
		text-align: left;
		color: var(--hk-accent);
		cursor: pointer;
		text-decoration: underline;
		text-underline-offset: 3px;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
	}

	.l2-copy {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		cursor: pointer;
		flex: none;
		white-space: nowrap;
	}

	.worklog-head:active,
	.step-trigger:not(:disabled):active,
	.chip-btn:active,
	.l2-copy:active {
		transform: scale(0.97);
	}

	@media (hover: hover) and (pointer: fine) {
		.worklog-head:hover {
			color: var(--ws-ink-2);
			background: var(--ws-hover-canvas);
		}
		.worklog-head:hover .worklog-verb,
		.worklog-head:hover .worklog-chev,
		.step-trigger:not(:disabled):hover .step-chev {
			color: var(--ws-ink-2);
		}
		.step-trigger:not(:disabled):hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.chip-btn:hover {
			background: var(--ws-control-hover-bg);
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
		.l2-path--link:hover {
			text-decoration-color: currentColor;
		}
		.l2-copy:hover {
			background: var(--ws-control-hover-bg);
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
	}

	.l2-err {
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--hk-err);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	/* Bash command dark rounded box — full wrapping, zero horizontal clipping */
	.bash-cmd-box {
		border-radius: var(--ws-radius-sm);
	}
	.bash-cmd-row {
		display: flex;
		align-items: flex-start;
		gap: 8px;
		padding: 9px 10px 9px 12px;
		min-width: 0;
	}
	.bash-prompt {
		flex: none;
		color: var(--hk-code-comment, #8b8b94);
		font-size: 12.5px;
		line-height: 19px;
		user-select: none;
	}
	.bash-cmd-code {
		flex: 1;
		min-width: 0;
		font-size: 12.5px;
		line-height: 19px;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	/* Output well — max-height 400px, hard wrapping, copy button */
	.l2-out-wrap {
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		overflow: hidden;
		min-width: 0;
	}
	.l2-out-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 4px 8px 4px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-card-head-bg);
	}
	.l2-out-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.l2-out {
		margin: 0;
		padding: 9px 12px;
		max-height: 400px;
		overflow-y: auto;
		overflow-x: hidden;
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: 12.5px;
		line-height: 19px;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}
	.layer2 > .l2-out {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
	}

	/* Inline Diff & Read Code Cards — single compact line-number gutter, 3px left bar, hard wrap */
	.diff-card,
	.read-card {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		max-height: 400px;
		overflow-y: auto;
		overflow-x: hidden;
		padding: 4px 0;
		font-size: 12.5px;
		line-height: 19px;
	}

	.diff-sep {
		height: 1px;
		margin: 4px 0;
		background: var(--ws-border-soft);
	}

	.diff-row,
	.read-row {
		position: relative;
		display: grid;
		grid-template-columns: 38px minmax(0, 1fr);
		align-items: baseline;
		padding: 0 12px 0 6px;
		min-width: 0;
	}

	.diff-row.is-add {
		background: var(--ws-diff-add-bg);
		box-shadow: inset 3px 0 0 var(--ws-diff-add-ink);
	}

	.diff-row.is-del {
		background: var(--ws-diff-del-bg);
	}
	.diff-row.is-del::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: 3px;
		background: repeating-linear-gradient(
			-45deg,
			var(--ws-diff-del-ink) 0 2px,
			transparent 2px 4px
		);
	}

	.diff-ln {
		padding-right: 10px;
		text-align: right;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-muted);
		user-select: none;
	}
	.diff-row.is-add .diff-ln {
		color: var(--ws-diff-add-ink);
		opacity: 0.85;
	}
	.diff-row.is-del .diff-ln {
		color: var(--ws-diff-del-ink);
		opacity: 0.85;
	}

	.diff-code {
		min-width: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	@media (max-width: 640px) {
		.l2-long {
			display: none;
		}
		.l2-short {
			display: inline;
		}
		.step-trigger {
			padding: 6px 8px;
		}
		.diff-row,
		.read-row {
			grid-template-columns: 32px minmax(0, 1fr);
			padding: 0 8px 0 4px;
		}
		.diff-ln {
			padding-right: 7px;
		}
	}
</style>
