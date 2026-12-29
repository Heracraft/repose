<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		middleTruncateBranch,
		safeHttpUrl,
		sanitizeBranchInput
	} from '$lib/workspace/checkpoints';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { copyToClipboard, menuOrNull } from '$lib/workspace/contextMenuRows';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceStore, type ThreadTarget } from '$lib/workspace/store.svelte';
	import type { GitBranchInfo, Worktree } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl from '../shell/SegmentedControl.svelte';

	let {
		embedded = false,
		externalPopup = null,
		onCloseExternal,
		threadTarget,
		pane = 'main'
	}: {
		embedded?: boolean;
		externalPopup?: 'worktree' | 'branch' | null;
		onCloseExternal?: () => void;
		threadTarget?: ThreadTarget;
		pane?: 'main' | 'split';
	} = $props();

	let rootEl = $state<HTMLDivElement | null>(null);
	let stripWidth = $state(600);
	let isCompactStrip = $state(false);

	// Width-adaptive collapse with hysteresis (collapse < 440px, expand >= 480px)
	$effect(() => {
		if (!isCompactStrip && stripWidth > 0 && stripWidth < 440) {
			isCompactStrip = true;
		} else if (isCompactStrip && stripWidth >= 480) {
			isCompactStrip = false;
		}
	});

	let openPopup = $state<'worktree' | 'branch' | null>(null);
	let activePopup = $derived<'worktree' | 'branch' | null>(externalPopup ?? openPopup);

	let creatingWorktree = $state(false);
	let newWtBranch = $state('');
	let newWtFromRemote = $state(false);
	let wtBusy = $state(false);

	let branchQuery = $state('');
	let branchBusy = $state(false);
	let branchSearchEl = $state<HTMLInputElement | null>(null);

	const isSplit = $derived(pane === 'split');
	const machine = $derived(threadTarget?.machine ?? workspaceStore.activeMachineSlug);
	const sameMachineGit = $derived(!threadTarget || threadTarget.machine === workspaceStore.activeMachineSlug);
	const activeThread = $derived(
		threadTarget
			? workspaceStore.getThreadDetail(threadTarget)
			: workspaceStore.draftNewThread
				? undefined
				: workspaceStore.activeThread
	);
	const isLocked = $derived(Boolean(activeThread && (activeThread.turn_count ?? 0) > 0));
	const isWorking = $derived(activeThread?.status === 'working');
	const gitState = $derived(sameMachineGit ? workspaceStore.gitState : undefined);
	const gitBranches = $derived(sameMachineGit ? workspaceStore.gitBranches : undefined);

	const worktrees = $derived<Worktree[]>(
		gitBranches?.worktrees?.length ? gitBranches.worktrees : (gitState?.worktrees ?? [])
	);

	const activeWorktreePath = $derived(
		activeThread?.worktree ||
			(sameMachineGit ? workspaceStore.activeWorktreePath : '') ||
			gitBranches?.worktree ||
			gitState?.active_worktree ||
			''
	);

	const currentWorktree = $derived.by<Worktree | undefined>(() => {
		if (!activeWorktreePath) return worktrees[0];
		return (
			worktrees.find((w) => w.path === activeWorktreePath) ??
			worktrees.find((w) => w.is_primary) ??
			worktrees[0]
		);
	});

	const currentBranch = $derived(
		gitBranches?.current_branch || currentWorktree?.branch || activeThread?.branch || ''
	);

	const openPR = $derived(gitBranches?.pr);
	const safePrUrl = $derived(safeHttpUrl(openPR?.url));
	const isGitRepo = $derived(gitBranches ? gitBranches.is_git_repo : worktrees.length > 0);
	const isNonDefaultWorktree = $derived(Boolean(currentWorktree && currentWorktree.is_primary === false));

	// Only show the whisper-minimal inline footer strip when the user is actively on a
	// non-default worktree or has an open PR. Default checkout (single worktree / main)
	// stays clean and quiet; branch/worktree switching remains reachable via the + menu.
	const showInlineStrip = $derived(Boolean(machine && (isNonDefaultWorktree || openPR)));

	const branchDisplay = $derived(
		currentBranch ? middleTruncateBranch(currentBranch, isCompactStrip ? 18 : 28) : 'No branch'
	);

	const filteredBranches = $derived.by<GitBranchInfo[]>(() => {
		const list = gitBranches?.branches ?? [];
		const q = branchQuery.trim().toLowerCase();
		if (!q) return list;
		return list.filter((b) => b.name.toLowerCase().includes(q));
	});

	const sanitizedNewBranch = $derived(sanitizeBranchInput(branchQuery));
	const exactBranchExists = $derived.by(() => {
		if (!sanitizedNewBranch) return true;
		const list = gitBranches?.branches ?? [];
		return list.some(
			(b) => b.name === sanitizedNewBranch || b.name.endsWith('/' + sanitizedNewBranch)
		);
	});

	$effect(() => {
		if (externalPopup === 'branch') {
			branchQuery = '';
			creatingWorktree = false;
			void workspaceStore.refreshGitBranches(activeWorktreePath || undefined);
			requestAnimationFrame(() => branchSearchEl?.focus());
		} else if (externalPopup === 'worktree') {
			creatingWorktree = false;
		}
	});

	function closeAll(): void {
		openPopup = null;
		creatingWorktree = false;
		onCloseExternal?.();
	}

	function handleWindowClick(e: MouseEvent): void {
		if (!activePopup || !(e.target instanceof Node)) return;
		if (rootEl && !rootEl.contains(e.target)) {
			closeAll();
		}
	}

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape' && activePopup) {
			e.preventDefault();
			closeAll();
		}
	}

	function toggleBranchMenu(): void {
		if (!isGitRepo) return;
		if (activePopup === 'branch') {
			closeAll();
			return;
		}
		onCloseExternal?.();
		creatingWorktree = false;
		openPopup = 'branch';
		branchQuery = '';
		void workspaceStore.refreshGitBranches(activeWorktreePath || undefined);
		requestAnimationFrame(() => branchSearchEl?.focus());
	}

	function switchPopupTab(tab: 'branch' | 'worktree'): void {
		creatingWorktree = false;
		if (externalPopup) {
			// Local override once switched inside the open popover
			openPopup = tab;
			onCloseExternal?.();
		} else {
			openPopup = tab;
		}
		if (tab === 'branch') {
			branchQuery = '';
			void workspaceStore.refreshGitBranches(activeWorktreePath || undefined);
			requestAnimationFrame(() => branchSearchEl?.focus());
		}
	}

	async function copyCheckoutPath(): Promise<void> {
		const path = activeWorktreePath || currentWorktree?.path;
		if (!path || typeof navigator === 'undefined' || !navigator.clipboard) return;
		try {
			await navigator.clipboard.writeText(path);
			toast.success('Checkout path copied');
		} catch {
			toast.error('Could not copy path');
		}
	}

	function branchContextMenu(): ContextMenuInput[] | null {
		closeAll();
		const branch = currentBranch;
		const path = activeWorktreePath || currentWorktree?.path;
		return menuOrNull([
			Boolean(branch) && {
				type: 'item',
				id: 'copy-branch',
				label: 'Copy branch name',
				icon: 'copy',
				run: () => copyToClipboard(branch, 'Branch name copied')
			},
			Boolean(path) && {
				type: 'item',
				id: 'copy-checkout-path',
				label: 'Copy checkout path',
				icon: 'copy',
				run: copyCheckoutPath
			}
		]);
	}

	function pullRequestContextMenu(url: string): ContextMenuInput[] {
		return [
			{
				type: 'item',
				id: 'open-link',
				label: 'Open link',
				icon: 'external',
				run: () => workspaceHost.openExternal(url)
			},
			{
				type: 'item',
				id: 'copy-link',
				label: 'Copy link',
				icon: 'link',
				run: () => copyToClipboard(url, 'Link copied')
			}
		];
	}

	async function selectExistingWorktree(path: string): Promise<void> {
		closeAll();
		try {
			if (activeThread && (threadTarget || !workspaceStore.draftNewThread)) {
				if (threadTarget) {
					await workspaceStore.updateThreadSettings({ worktree: path }, threadTarget);
				} else {
					await workspaceStore.updateThreadSettings({ worktree: path });
				}
			} else if (!isSplit) {
				await workspaceStore.setDraftWorktree(path);
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not switch worktree');
		}
	}

	async function submitNewWorktree(): Promise<void> {
		if (!machine || wtBusy) return;
		const cleanBranch = newWtBranch.trim() ? sanitizeBranchInput(newWtBranch) : '';
		if (newWtBranch.trim() && !cleanBranch) {
			toast.error('Enter a valid branch name');
			return;
		}
		wtBusy = true;
		try {
			const res = await api.createGitWorktree(machine, {
				branch: cleanBranch || undefined,
				from_remote: newWtFromRemote
			});
			newWtBranch = '';
			creatingWorktree = false;
			closeAll();
			await selectExistingWorktree(res.worktree.path);
			toast.success(`Created worktree on ${res.worktree.branch}`);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not create worktree');
		} finally {
			wtBusy = false;
		}
	}

	async function pickBranch(branch: GitBranchInfo): Promise<void> {
		if (!machine || branchBusy) return;
		if (branch.is_current) {
			closeAll();
			return;
		}
		if (isWorking) {
			toast.error('Cannot switch branches while a turn is running');
			return;
		}
		if (branch.worktree_path && branch.worktree_path !== activeWorktreePath) {
			if (isLocked) {
				toast.error(`Branch ${branch.name} is checked out in another worktree`);
				return;
			}
			await selectExistingWorktree(branch.worktree_path);
			return;
		}
		branchBusy = true;
		try {
			await api.checkoutGitBranch(machine, {
				worktree: activeWorktreePath || undefined,
				branch: branch.name,
				create: false
			});
			closeAll();
			await workspaceStore.refreshGit(activeWorktreePath || undefined);
			toast.success(`Switched to ${branch.name}`);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not switch branch');
		} finally {
			branchBusy = false;
		}
	}

	async function createAndCheckoutBranch(): Promise<void> {
		if (!machine || !sanitizedNewBranch || branchBusy) return;
		if (isWorking) {
			toast.error('Cannot create a branch while a turn is running');
			return;
		}
		branchBusy = true;
		try {
			const res = await api.checkoutGitBranch(machine, {
				worktree: activeWorktreePath || undefined,
				branch: sanitizedNewBranch,
				create: true
			});
			branchQuery = '';
			closeAll();
			await workspaceStore.refreshGit(activeWorktreePath || undefined);
			toast.success(`Created branch ${res.branch}`);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not create branch');
		} finally {
			branchBusy = false;
		}
	}
</script>

<svelte:window onclick={handleWindowClick} onkeydown={handleWindowKey} />

{#if machine && (showInlineStrip || activePopup)}
	<div
		class="ccs-root"
		class:ccs-root--pop-only={!showInlineStrip}
		bind:this={rootEl}
		bind:clientWidth={stripWidth}
	>
		{#if activePopup}
			<div
				class="ccs-pop"
				class:ccs-pop--anchored={!showInlineStrip}
				role="dialog"
				aria-label={activePopup === 'worktree' ? 'Switch worktree' : 'Switch or create branch'}
			>
				<div class="ccs-pop-head">
					<SegmentedControl
						options={[
							...(isGitRepo ? [{ value: 'branch' as const, label: 'Branches', icon: 'git-branch' as const }] : []),
							{ value: 'worktree' as const, label: 'Worktrees', icon: 'layers' as const }
						]}
						value={activePopup}
						ariaLabel="Git context"
						role="tablist"
						size="xs"
						onchange={(next) => switchPopupTab(next)}
					/>
					{#if activeWorktreePath}
						<button
							type="button"
							class="ccs-copy-path ws-interactive"
							title={`Copy path: ${activeWorktreePath}`}
							aria-label="Copy checkout path"
							onclick={() => void copyCheckoutPath()}
						>
							<Icons name="copy" size={12} />
						</button>
					{/if}
				</div>

				{#if activePopup === 'worktree'}
					{#if creatingWorktree}
						<form
							class="ccs-new-wt-form"
							onsubmit={(e) => {
								e.preventDefault();
								void submitNewWorktree();
							}}
						>
							<input
								type="text"
								class="ccs-input ws-mono"
								bind:value={newWtBranch}
								placeholder="feat/branch-name (optional)"
								aria-label="New worktree branch name"
								disabled={wtBusy}
							/>
							<label class="ccs-check-row">
								<input type="checkbox" bind:checked={newWtFromRemote} disabled={wtBusy} />
								<span>Start from remote</span>
							</label>
							<div class="ccs-form-btns">
								<button
									type="button"
									class="ccs-mini-btn ws-interactive"
									disabled={wtBusy}
									onclick={() => {
										creatingWorktree = false;
									}}
								>
									Back
								</button>
								<button
									type="submit"
									class="ccs-mini-btn ccs-mini-btn--primary ws-interactive"
									disabled={wtBusy}
								>
									{wtBusy ? 'Creating…' : 'Create'}
								</button>
							</div>
						</form>
					{:else}
						<div class="ccs-list ws-scroll">
							{#each worktrees as wt (wt.path)}
								<button
									type="button"
									class="ccs-item ws-interactive"
									class:is-selected={wt.path === activeWorktreePath}
									disabled={isLocked && wt.path !== activeWorktreePath}
									onclick={() => {
										if (isLocked) {
											void copyCheckoutPath();
										} else {
											void selectExistingWorktree(wt.path);
										}
									}}
								>
									<span class="ccs-item-main">
										<Icons name={wt.is_primary ? 'folder' : 'layers'} size={13} />
										<span class="ccs-item-title">
											{wt.is_primary ? 'Main checkout' : wt.name}
										</span>
									</span>
									<span class="ccs-item-right">
										<span class="ccs-micro-badge ws-mono">
											{middleTruncateBranch(wt.branch, 16)}
										</span>
										{#if wt.path === activeWorktreePath}
											<span class="ccs-check" aria-hidden="true">
												<Icons name="check" size={13} />
											</span>
										{/if}
									</span>
								</button>
							{/each}
							{#if isGitRepo && !isLocked}
								<div class="ccs-div"></div>
								<button
									type="button"
									class="ccs-item ccs-item--create ws-interactive"
									onclick={() => {
										creatingWorktree = true;
									}}
								>
									<span class="ccs-item-main">
										<Icons name="plus" size={13} />
										<span>New worktree…</span>
									</span>
								</button>
							{/if}
						</div>
					{/if}
				{:else if activePopup === 'branch'}
					<div class="ccs-search-wrap">
						<Icons name="search" size={12} />
						<input
							bind:this={branchSearchEl}
							type="text"
							class="ccs-search-input ws-mono"
							bind:value={branchQuery}
							placeholder="Filter or create branch…"
							aria-label="Filter or create branch"
							onkeydown={(e) => {
								if (e.key === 'Enter' && sanitizedNewBranch && !exactBranchExists) {
									e.preventDefault();
									void createAndCheckoutBranch();
								}
							}}
						/>
					</div>

					<div class="ccs-list ws-scroll" role="listbox">
						{#if sanitizedNewBranch && !exactBranchExists}
							<button
								type="button"
								class="ccs-item ccs-item--create ws-interactive"
								disabled={branchBusy}
								onclick={() => void createAndCheckoutBranch()}
							>
								<span class="ccs-item-main">
									<Icons name="plus" size={13} />
									<span>
										Create <strong class="ws-mono">"{sanitizedNewBranch}"</strong>
									</span>
								</span>
							</button>
						{/if}

						{#each filteredBranches as b (b.name + (b.is_remote ? ':r' : ':l'))}
							<button
								type="button"
								role="option"
								aria-selected={b.is_current}
								class="ccs-item ws-interactive"
								class:is-selected={b.is_current}
								disabled={branchBusy}
								onclick={() => void pickBranch(b)}
							>
								<span class="ccs-item-main">
									<Icons name="git-branch" size={12} />
									<span class="ccs-branch-name ws-mono" title={b.name}>
										{middleTruncateBranch(b.name, 26)}
									</span>
								</span>
								<span class="ccs-badges">
									{#if b.worktree_path && !b.is_current}
										<span class="ccs-micro-badge">worktree</span>
									{/if}
									{#if b.is_remote}
										<span class="ccs-micro-badge">remote</span>
									{/if}
									{#if b.is_current}
										<span class="ccs-check" aria-hidden="true">
											<Icons name="check" size={13} />
										</span>
									{/if}
								</span>
							</button>
						{:else}
							{#if !sanitizedNewBranch}
								<div class="ccs-empty">No branches found</div>
							{/if}
						{/each}
					</div>
				{/if}
			</div>
		{/if}

		{#if showInlineStrip}
			<div
				class="ccs-strip"
				class:is-compact={isCompactStrip}
				class:is-embedded={embedded}
				role="region"
				aria-label="Active worktree and pull request"
			>
				{#if isNonDefaultWorktree}
					<button
						type="button"
						class="ccs-pill ws-mono ws-interactive"
						aria-haspopup="dialog"
						aria-expanded={activePopup !== null}
						title={`${currentWorktree?.name ?? ''} · ${currentBranch || activeWorktreePath}`}
						use:contextMenuTarget={{ label: 'Branch actions', build: branchContextMenu }}
						onclick={toggleBranchMenu}
					>
						<Icons name="layers" size={11} />
						<span class="ccs-trunc">{branchDisplay}</span>
						<Icons name="chevron-down" size={10} />
					</button>
				{/if}

				{#if openPR}
					{#if safePrUrl}
						<!-- eslint-disable svelte/no-navigation-without-resolve -- external PR URL -->
						<a
							class="ccs-pr-pill ws-interactive ws-tabular"
							href={safePrUrl}
							target="_blank"
							rel="noopener noreferrer"
							title={`${openPR.title} (${openPR.head_ref_name || currentBranch} → ${openPR.base_ref_name || gitBranches?.default_branch || 'main'})`}
							use:contextMenuTarget={{
								label: 'Pull request actions',
								build: () => pullRequestContextMenu(safePrUrl)
							}}
						>
							<span class="ccs-pr-dot" class:is-draft={openPR.is_draft} aria-hidden="true"></span>
							<span class="ws-mono">#{openPR.number}</span>
							{#if !isCompactStrip}
								<span class="ccs-pr-state">{openPR.is_draft ? 'Draft' : 'PR'}</span>
							{/if}
							<Icons name="external" size={10} />
						</a>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					{:else}
						<span
							class="ccs-pr-pill ws-tabular"
							title={`${openPR.title} (${openPR.head_ref_name || currentBranch} → ${openPR.base_ref_name || gitBranches?.default_branch || 'main'})`}
						>
							<span class="ccs-pr-dot" class:is-draft={openPR.is_draft} aria-hidden="true"></span>
							<span class="ws-mono">#{openPR.number}</span>
							{#if !isCompactStrip}
								<span class="ccs-pr-state">{openPR.is_draft ? 'Draft' : 'PR'}</span>
							{/if}
						</span>
					{/if}
				{/if}
			</div>
		{/if}
	</div>
{/if}

<style>
	.ccs-root {
		position: relative;
		width: 100%;
	}

	.ccs-root--pop-only {
		height: 0;
	}

	.ccs-strip {
		display: flex;
		align-items: center;
		justify-content: flex-start;
		gap: 6px;
		padding: 5px 6px 0;
		min-height: 22px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.ccs-strip.is-embedded {
		padding: 2px 8px 4px;
	}

	.ccs-pill {
		height: 22px;
		padding: 0 7px;
		border-radius: 999px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font-size: 11px;
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		cursor: pointer;
		max-width: 240px;
		min-width: 0;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease, cubic-bezier(0.23, 1, 0.32, 1));
	}

	@media (hover: hover) and (pointer: fine) {
		.ccs-pill:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.ccs-trunc {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ccs-pr-pill {
		height: 20px;
		padding: 0 7px;
		border-radius: 999px;
		border: 0;
		background: var(--ws-hover-canvas);
		color: var(--ws-ink-2);
		font-size: 11px;
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		text-decoration: none;
		white-space: nowrap;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease, cubic-bezier(0.23, 1, 0.32, 1));
	}

	@media (hover: hover) and (pointer: fine) {
		.ccs-pr-pill:hover {
			color: var(--ws-ink);
		}
	}

	.ccs-pr-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--ws-accent);
	}

	.ccs-pr-dot.is-draft {
		background: var(--ws-ink-muted);
	}

	.ccs-pop {
		position: absolute;
		bottom: calc(100% + 8px);
		left: 0;
		z-index: 60;
		width: min(312px, calc(100vw - 24px));
		background: var(--ws-pop-bg);
		backdrop-filter: var(--ws-glass-blur, blur(20px) saturate(160%));
		-webkit-backdrop-filter: var(--ws-glass-blur, blur(20px) saturate(160%));
		border: 1px solid var(--ws-border-strong);
		border-radius: 14px;
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
		display: flex;
		flex-direction: column;
		transform-origin: bottom left;
		animation: ccs-pop-in 160ms var(--ws-ease, cubic-bezier(0.23, 1, 0.32, 1)) both;
	}

	.ccs-pop--anchored {
		bottom: 46px;
	}

	@keyframes ccs-pop-in {
		from {
			opacity: 0;
			transform: scale(0.96) translateY(4px);
		}
		to {
			opacity: 1;
			transform: scale(1) translateY(0);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.ccs-pop {
			animation: none;
		}
	}

	.ccs-pop-head {
		display: flex;
		align-items: center;
		gap: 4px;
		padding: 7px 8px 6px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ccs-copy-path {
		margin-left: auto;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: 7px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.ccs-copy-path:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.ccs-list {
		max-height: 224px;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 6px;
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.ccs-item {
		width: 100%;
		min-height: 32px;
		padding: 0 9px;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 13px;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		cursor: pointer;
		text-align: left;
		transition: background-color 110ms var(--ws-ease, cubic-bezier(0.23, 1, 0.32, 1));
	}

	@media (hover: hover) and (pointer: fine) {
		.ccs-item:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
		}
	}

	.ccs-item.is-selected {
		background: var(--ws-hover-canvas);
		box-shadow: inset 0 0 0 1px var(--ws-border-soft);
		font-weight: 500;
	}

	.ccs-item:disabled {
		opacity: 0.48;
		cursor: default;
	}

	.ccs-item--create {
		color: var(--ws-accent);
	}

	.ccs-item-main {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		overflow: hidden;
	}

	.ccs-item-title,
	.ccs-branch-name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ccs-item-right,
	.ccs-badges {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex-shrink: 0;
	}

	.ccs-check {
		display: inline-flex;
		align-items: center;
		color: var(--ws-accent);
	}

	.ccs-micro-badge {
		padding: 1px 6px;
		border-radius: 999px;
		background: var(--ws-hover-canvas);
		color: var(--ws-ink-3);
		font-size: 10.5px;
		line-height: 1.4;
		white-space: nowrap;
	}

	.ccs-div {
		height: 1px;
		background: var(--ws-border-soft);
		margin: 4px 6px;
	}

	.ccs-search-wrap {
		display: flex;
		align-items: center;
		gap: 7px;
		padding: 7px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-3);
	}

	.ccs-search-input {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font-size: 12.5px;
		outline: none;
	}

	.ccs-search-input::placeholder {
		color: var(--ws-ink-3);
	}

	.ccs-empty {
		padding: 14px 8px;
		font-size: 12.5px;
		color: var(--ws-ink-3);
		text-align: center;
	}

	.ccs-new-wt-form {
		padding: 10px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.ccs-input {
		width: 100%;
		box-sizing: border-box;
		height: 32px;
		padding: 0 9px;
		border-radius: 8px;
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font-size: 12.5px;
	}

	.ccs-check-row {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: 12.5px;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.ccs-form-btns {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 6px;
	}

	.ccs-mini-btn {
		height: 28px;
		padding: 0 10px;
		border-radius: 7px;
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.ccs-mini-btn--primary {
		background: var(--ws-invert-bg);
		border-color: transparent;
		color: var(--ws-invert-ink);
	}

	@media (max-width: 767.98px) {
		.ccs-strip {
			min-height: 20px;
			padding: 4px 4px 0;
		}
		.ccs-pill,
		.ccs-pr-pill {
			position: relative;
		}
		.ccs-pill::after,
		.ccs-pr-pill::after {
			content: '';
			position: absolute;
			inset: -10px -4px;
		}
		.ccs-item,
		.ccs-mini-btn,
		.ccs-input {
			min-height: 40px;
		}
		.ccs-search-input,
		.ccs-input {
			font-size: 16px;
		}
	}

	@media (pointer: coarse) {
		.ccs-search-input,
		.ccs-input {
			font-size: 16px;
		}
	}
</style>
