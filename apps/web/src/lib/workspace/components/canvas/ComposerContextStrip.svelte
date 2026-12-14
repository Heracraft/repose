<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		middleTruncateBranch,
		safeHttpUrl,
		sanitizeBranchInput
	} from '$lib/workspace/checkpoints';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { GitBranchInfo, Worktree } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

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
	let creatingWorktree = $state(false);
	let newWtBranch = $state('');
	let newWtFromRemote = $state(false);
	let wtBusy = $state(false);

	let branchQuery = $state('');
	let branchBusy = $state(false);
	let branchSearchEl = $state<HTMLInputElement | null>(null);

	const machine = $derived(workspaceStore.activeMachineSlug);
	const activeThread = $derived(
		workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread
	);
	const isLocked = $derived(Boolean(activeThread && (activeThread.turn_count ?? 0) > 0));
	const isWorking = $derived(activeThread?.status === 'working');
	const gitState = $derived(workspaceStore.gitState);
	const gitBranches = $derived(workspaceStore.gitBranches);

	const worktrees = $derived<Worktree[]>(
		gitBranches?.worktrees?.length
			? gitBranches.worktrees
			: (gitState?.worktrees ?? [])
	);

	const activeWorktreePath = $derived(
		activeThread?.worktree ||
			workspaceStore.activeWorktreePath ||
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
		gitBranches?.current_branch ||
			currentWorktree?.branch ||
			activeThread?.branch ||
			''
	);

	const openPR = $derived(gitBranches?.pr);
	const safePrUrl = $derived(safeHttpUrl(openPR?.url));
	const isGitRepo = $derived(gitBranches ? gitBranches.is_git_repo : worktrees.length > 0);

	const branchDisplay = $derived(
		currentBranch
			? middleTruncateBranch(currentBranch, isCompactStrip ? 16 : 26)
			: 'No branch'
	);

	const worktreeLabel = $derived.by(() => {
		if (!currentWorktree) return 'Current checkout';
		if (currentWorktree.is_primary) {
			return isCompactStrip ? currentWorktree.name : 'Current checkout';
		}
		return currentWorktree.name;
	});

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

	function handleWindowClick(e: MouseEvent): void {
		if (!openPopup || !(e.target instanceof Node)) return;
		if (rootEl && !rootEl.contains(e.target)) {
			openPopup = null;
			creatingWorktree = false;
		}
	}

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape' && openPopup) {
			e.preventDefault();
			openPopup = null;
			creatingWorktree = false;
		}
	}

	function toggleWorktreeMenu(): void {
		if (isLocked) {
			void copyCheckoutPath();
			return;
		}
		creatingWorktree = false;
		openPopup = openPopup === 'worktree' ? null : 'worktree';
	}

	function toggleBranchMenu(): void {
		if (!isGitRepo) return;
		openPopup = openPopup === 'branch' ? null : 'branch';
		if (openPopup === 'branch') {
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

	async function selectExistingWorktree(path: string): Promise<void> {
		openPopup = null;
		creatingWorktree = false;
		try {
			if (activeThread && !workspaceStore.draftNewThread) {
				await workspaceStore.updateThreadSettings({ worktree: path });
			} else {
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
			openPopup = null;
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
			openPopup = null;
			return;
		}
		if (isWorking) {
			toast.error('Cannot switch branches while a turn is running');
			return;
		}
		// If checked out in another worktree, switch to that worktree when unlocked.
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
			openPopup = null;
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
			openPopup = null;
			branchQuery = '';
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

{#if machine && (isGitRepo || activeWorktreePath)}
	<div
		class="ccs-strip"
		class:is-compact={isCompactStrip}
		bind:this={rootEl}
		bind:clientWidth={stripWidth}
		role="region"
		aria-label="Checkout and branch context"
	>
		<!-- Left: Workspace / Worktree selector (or locked path pill after turn 1) -->
		<div class="ccs-anchor">
			{#if isLocked}
				<button
					type="button"
					class="ccs-pill ccs-pill--locked ws-interactive"
					title={activeWorktreePath ? `${activeWorktreePath} (click to copy)` : 'Copy checkout path'}
					onclick={() => void copyCheckoutPath()}
				>
					<Icons name={currentWorktree?.is_primary === false ? 'layers' : 'folder'} size={12} />
					<span class="ccs-trunc">{worktreeLabel}</span>
					<Icons name="copy" size={11} />
				</button>
			{:else}
				<button
					type="button"
					class="ccs-pill ws-interactive"
					aria-haspopup="menu"
					aria-expanded={openPopup === 'worktree'}
					title={activeWorktreePath || 'Choose checkout or create a worktree'}
					onclick={toggleWorktreeMenu}
				>
					<Icons name={currentWorktree?.is_primary === false ? 'layers' : 'folder'} size={12} />
					<span class="ccs-trunc">{worktreeLabel}</span>
					<Icons name="chevron-down" size={11} />
				</button>
			{/if}

			{#if openPopup === 'worktree' && !isLocked}
				<div class="ccs-pop ccs-pop--left" role="menu" aria-label="Checkout mode">
					<div class="ccs-pop-head">Checkout</div>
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
									{wtBusy ? 'Creating…' : 'Create worktree'}
								</button>
							</div>
						</form>
					{:else}
						{#each worktrees as wt (wt.path)}
							<button
								type="button"
								role="menuitem"
								class="ccs-item ws-interactive"
								class:is-selected={wt.path === activeWorktreePath}
								onclick={() => void selectExistingWorktree(wt.path)}
							>
								<span class="ccs-item-main">
									<Icons name={wt.is_primary ? 'folder' : 'layers'} size={12} />
									<span class="ccs-item-title">
										{wt.is_primary ? 'Current checkout' : wt.name}
									</span>
								</span>
								<span class="ccs-item-right">
									<span class="ccs-micro-badge ws-mono">{middleTruncateBranch(wt.branch, 16)}</span>
									{#if wt.path === activeWorktreePath}
										<Icons name="check" size={12} />
									{/if}
								</span>
							</button>
						{/each}
						{#if isGitRepo}
							<div class="ccs-div"></div>
							<button
								type="button"
								role="menuitem"
								class="ccs-item ccs-item--create ws-interactive"
								onclick={() => {
									creatingWorktree = true;
								}}
							>
								<span class="ccs-item-main">
									<Icons name="plus" size={12} />
									<span>New worktree…</span>
								</span>
							</button>
						{/if}
					{/if}
				</div>
			{/if}
		</div>

		<!-- Right: Open PR status pill + searchable Branch Combobox -->
		<div class="ccs-right">
			{#if openPR}
				{#if safePrUrl}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- external PR URL -->
					<a
						class="ccs-pr-pill ws-interactive ws-tabular"
						href={safePrUrl}
						target="_blank"
						rel="noopener noreferrer"
						title={`${openPR.title} (${openPR.head_ref_name || currentBranch} → ${openPR.base_ref_name || gitBranches?.default_branch || 'main'})`}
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

			{#if isGitRepo}
				<div class="ccs-anchor">
					<button
						type="button"
						class="ccs-pill ccs-pill--branch ws-mono ws-interactive"
						aria-haspopup="listbox"
						aria-expanded={openPopup === 'branch'}
						title={currentBranch || 'Switch branch'}
						onclick={toggleBranchMenu}
					>
						<Icons name="git-branch" size={12} />
						<span class="ccs-trunc">{branchDisplay}</span>
						<Icons name="chevron-down" size={11} />
					</button>

					{#if openPopup === 'branch'}
						<div class="ccs-pop ccs-pop--right" role="dialog" aria-label="Switch or create branch">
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

							<div class="ccs-branch-list ws-scroll" role="listbox">
								{#if sanitizedNewBranch && !exactBranchExists}
									<button
										type="button"
										class="ccs-item ccs-item--create ws-interactive"
										disabled={branchBusy}
										onclick={() => void createAndCheckoutBranch()}
									>
										<span class="ccs-item-main">
											<Icons name="plus" size={12} />
											<span>
												Create new branch <strong class="ws-mono">"{sanitizedNewBranch}"</strong>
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
											{#if b.is_current}
												<span class="ccs-micro-badge ccs-micro-badge--strong">current</span>
											{/if}
											{#if b.worktree_path && !b.is_current}
												<span class="ccs-micro-badge">worktree</span>
											{/if}
											{#if b.is_remote}
												<span class="ccs-micro-badge">remote</span>
											{/if}
											{#if b.is_default}
												<span class="ccs-micro-badge">default</span>
											{/if}
										</span>
									</button>
								{:else}
									{#if !sanitizedNewBranch}
										<div class="ccs-empty">No branches found</div>
									{/if}
								{/each}
							</div>
						</div>
					{/if}
				</div>
			{/if}
		</div>
	</div>
{/if}

<style>
	.ccs-strip {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 4px 4px 0;
		min-height: 26px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.ccs-right {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.ccs-anchor {
		position: relative;
		display: inline-flex;
		align-items: center;
		min-width: 0;
	}

	.ccs-pill {
		height: 24px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid transparent;
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		cursor: pointer;
		max-width: 240px;
		min-width: 0;
	}

	.ccs-pill:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
		border-color: var(--ws-border-soft);
	}

	.ccs-pill--locked {
		color: var(--ws-ink-3);
	}

	.ccs-trunc {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ccs-pr-pill {
		height: 22px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		text-decoration: none;
		white-space: nowrap;
	}

	.ccs-pr-pill:hover {
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}

	.ccs-pr-dot {
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-accent);
	}

	.ccs-pr-dot.is-draft {
		background: var(--ws-ink-muted);
	}

	.ccs-pop {
		position: absolute;
		bottom: calc(100% + 6px);
		z-index: 60;
		width: min(300px, calc(100vw - 32px));
		background: var(--ws-pop-bg);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		box-shadow: var(--ws-pop-shadow);
		padding: 6px;
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.ccs-pop--left {
		left: 0;
	}

	.ccs-pop--right {
		right: 0;
	}

	.ccs-pop-head {
		padding: 4px 8px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
	}

	.ccs-item {
		width: 100%;
		min-height: 30px;
		padding: 5px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		cursor: pointer;
		text-align: left;
	}

	.ccs-item:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
	}

	.ccs-item.is-selected {
		background: var(--ws-selected-row-bg);
		font-weight: 500;
	}

	.ccs-item--create {
		color: var(--ws-accent);
	}

	.ccs-item-main {
		display: inline-flex;
		align-items: center;
		gap: 6px;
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
		gap: 4px;
		flex-shrink: 0;
	}

	.ccs-micro-badge {
		padding: 1px 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		border: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-3);
		font-size: 10px;
		line-height: 1.4;
		white-space: nowrap;
	}

	.ccs-micro-badge--strong {
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}

	.ccs-div {
		height: 1px;
		background: var(--ws-border-soft);
		margin: 4px 0;
	}

	.ccs-search-wrap {
		display: flex;
		align-items: center;
		gap: 6px;
		padding: 5px 8px;
		border-bottom: 1px solid var(--ws-border-soft);
		margin-bottom: 4px;
		color: var(--ws-ink-3);
	}

	.ccs-search-input {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		outline: none;
	}

	.ccs-branch-list {
		max-height: 220px;
		overflow-y: auto;
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.ccs-empty {
		padding: 10px 8px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		text-align: center;
	}

	.ccs-new-wt-form {
		padding: 6px 6px 4px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.ccs-input {
		width: 100%;
		box-sizing: border-box;
		height: 30px;
		padding: 0 8px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
	}

	.ccs-check-row {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-sm);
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
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.ccs-mini-btn--primary {
		background: var(--ws-approval-primary-bg);
		border-color: var(--ws-approval-primary-border);
		color: var(--ws-approval-primary-ink);
	}

	@media (max-width: 767.98px) {
		.ccs-pill,
		.ccs-pr-pill,
		.ccs-item,
		.ccs-mini-btn,
		.ccs-input {
			min-height: 44px;
		}
	}
</style>
