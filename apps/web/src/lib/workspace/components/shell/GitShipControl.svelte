<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		needsDefaultBranchGuard,
		promoteDefaultBranchShipAction,
		resolveShipCTA,
		resolveShipMenuActions,
		safeHttpUrl,
		shipPhaseLabel,
		summarizeGitChanges
	} from '$lib/workspace/checkpoints';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { GitShipAction, GitShipResponse } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let { compact = false, iconOnly = false }: { compact?: boolean; iconOnly?: boolean } = $props();

	let rootEl = $state<HTMLDivElement | null>(null);
	let menuOpen = $state(false);

	// Commit dialog state
	let commitOpen = $state(false);
	let commitTargetAction = $state<GitShipAction>('commit');
	let commitMessage = $state('');
	let prTitle = $state('');
	let prDraft = $state(false);
	let selectedFiles = $state<Record<string, boolean>>({});

	// Default-branch guardrail dialog state
	let guardOpen = $state(false);
	let guardAction = $state<GitShipAction>('commit_push');
	let guardPayload = $state<{
		message?: string;
		files?: string[];
		prTitle?: string;
		draft?: boolean;
	}>({});

	// Live progress + 10s inline success state
	let shipping = $state(false);
	let shipPhase = $state('');
	let shipStartedAt = $state(0);
	let successResult = $state<GitShipResponse | null>(null);
	let successTimer: ReturnType<typeof setTimeout> | null = null;
	const safeSuccessPrUrl = $derived(safeHttpUrl(successResult?.pr?.url));

	$effect(() => {
		return () => {
			if (successTimer) {
				clearTimeout(successTimer);
				successTimer = null;
			}
		};
	});

	const machine = $derived(workspaceStore.activeMachineSlug);
	const gitState = $derived(workspaceStore.gitState);
	const gitBranches = $derived(workspaceStore.gitBranches);
	const activeWorktree = $derived(
		workspaceStore.activeWorktreePath ||
			gitBranches?.worktree ||
			gitState?.active_worktree ||
			undefined
	);

	const changes = $derived(summarizeGitChanges(gitState));
	const cta = $derived(resolveShipCTA(gitState, gitBranches));
	const menuActions = $derived(resolveShipMenuActions(gitState, gitBranches));
	const uniqueFiles = $derived.by(() => {
		const seen: Record<string, boolean> = {};
		const out = [];
		for (const f of gitState?.files ?? []) {
			if (seen[f.path]) continue;
			seen[f.path] = true;
			out.push(f);
		}
		return out;
	});

	const currentBranch = $derived(gitBranches?.current_branch || '');
	const defaultBranch = $derived(gitBranches?.default_branch || 'main');
	const isOnDefaultBranch = $derived(Boolean(currentBranch && currentBranch === defaultBranch));
	const elapsedSec = $derived(
		shipping && shipStartedAt > 0
			? Math.max(0, Math.floor((workspaceStore.nowMs - shipStartedAt) / 1000))
			: 0
	);

	const selectedFileList = $derived(
		uniqueFiles.filter((f) => selectedFiles[f.path] !== false).map((f) => f.path)
	);

	const showControl = $derived(
		Boolean(machine && (gitState || gitBranches))
	);

	function handleWindowClick(e: MouseEvent): void {
		if (!menuOpen || !(e.target instanceof Node)) return;
		if (rootEl && !rootEl.contains(e.target)) {
			menuOpen = false;
		}
	}

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key !== 'Escape') return;
		if (guardOpen && !shipping) {
			e.preventDefault();
			guardOpen = false;
			return;
		}
		if (commitOpen && !shipping) {
			e.preventDefault();
			commitOpen = false;
			return;
		}
		if (menuOpen) {
			e.preventDefault();
			menuOpen = false;
		}
	}

	function openCommitModal(action: GitShipAction): void {
		menuOpen = false;
		commitTargetAction = action;
		commitMessage = '';
		prTitle = '';
		prDraft = false;
		const next: Record<string, boolean> = {};
		for (const f of uniqueFiles) {
			next[f.path] = true;
		}
		selectedFiles = next;
		commitOpen = true;
	}

	function triggerAction(action: GitShipAction, opensCommit?: boolean): void {
		menuOpen = false;
		if (shipping) return;
		if (opensCommit) {
			openCommitModal(action);
			return;
		}
		if (needsDefaultBranchGuard(action, gitBranches)) {
			guardAction = action;
			guardPayload = {};
			guardOpen = true;
			return;
		}
		void executeShip(action, {});
	}

	function submitCommitModal(onNewBranch: boolean): void {
		if (shipping) return;
		if (uniqueFiles.length > 0 && selectedFileList.length === 0) {
			toast.error('Select at least one file to commit');
			return;
		}
		const payload = {
			message: commitMessage.trim() || undefined,
			files: selectedFileList.length > 0 ? selectedFileList : undefined,
			prTitle: prTitle.trim() || undefined,
			draft: prDraft
		};
		commitOpen = false;
		if (!onNewBranch && needsDefaultBranchGuard(commitTargetAction, gitBranches)) {
			guardAction = commitTargetAction;
			guardPayload = payload;
			guardOpen = true;
			return;
		}
		void executeShip(commitTargetAction, {
			...payload,
			newBranch: onNewBranch ? 'auto' : undefined
		});
	}

	async function executeShip(
		action: GitShipAction,
		opts: {
			message?: string;
			files?: string[];
			newBranch?: string;
			confirmDefaultBranch?: boolean;
			prTitle?: string;
			draft?: boolean;
		}
	): Promise<void> {
		if (!machine || shipping) return;
		shipping = true;
		shipStartedAt = Date.now();
		shipPhase = shipPhaseLabel(action, Boolean(opts.newBranch));
		if (successTimer) {
			clearTimeout(successTimer);
			successTimer = null;
		}
		successResult = null;
		try {
			const res = await api.shipGit(machine, {
				worktree: activeWorktree,
				action,
				message: opts.message,
				files: opts.files,
				new_branch: opts.newBranch,
				confirm_default_branch: opts.confirmDefaultBranch,
				pr_title: opts.prTitle,
				draft: opts.draft
			});
			successResult = res;
			successTimer = setTimeout(() => {
				successResult = null;
				successTimer = null;
			}, 10_000);
			await workspaceStore.refreshGit(activeWorktree);
			if (res.pr?.url) {
				toast.success(`Opened PR #${res.pr.number || ''}`);
			} else if (res.pushed) {
				toast.success(`Pushed ${res.branch}`);
			} else if (res.pulled) {
				toast.success(`Pulled ${res.branch}`);
			} else if (res.commit_sha) {
				toast.success(`Committed ${res.commit_sha}`);
			} else if (res.initialized) {
				toast.success('Initialized Git repository');
			}
		} catch (err) {
			if (err instanceof api.WorkspaceApiError && err.code === 'default_branch_guard') {
				guardAction = action;
				guardPayload = {
					message: opts.message,
					files: opts.files,
					prTitle: opts.prTitle,
					draft: opts.draft
				};
				guardOpen = true;
			} else {
				toast.error(err instanceof Error ? err.message : 'Git action failed');
			}
		} finally {
			shipping = false;
			shipPhase = '';
			shipStartedAt = 0;
		}
	}
</script>

<svelte:window onclick={handleWindowClick} onkeydown={handleWindowKey} />

{#if showControl}
	<div class="gsc-wrap" bind:this={rootEl}>
		{#if changes.dirty}
			<button
				type="button"
				class="gsc-diff-pill ws-interactive ws-tabular"
				class:is-active={workspaceStore.inspectorMode === 'diff'}
				title={`${changes.fileCount} changed ${changes.fileCount === 1 ? 'file' : 'files'} (+${changes.additions} -${changes.deletions})`}
				aria-label={`Inspect ${changes.fileCount} changed files`}
				onclick={() => workspaceStore.openChanges()}
			>
				{#if changes.additions > 0 || changes.deletions === 0}
					<span class="gsc-add" class:is-zero={changes.additions === 0}>+{changes.additions}</span>
				{/if}
				{#if changes.deletions > 0}
					<span class="gsc-del">-{changes.deletions}</span>
				{/if}
			</button>
		{/if}

		{#if shipping}
			<div class="gsc-status-pill ws-tabular" role="status" aria-live="polite">
				<span class="ws-arc-spinner" aria-hidden="true"></span>
				<span>{shipPhase}</span>
				<span class="gsc-elapsed">{elapsedSec}s</span>
			</div>
		{:else if successResult}
			{#if successResult.pr && safeSuccessPrUrl}
				<!-- eslint-disable svelte/no-navigation-without-resolve -- external PR URL -->
				<a
					class="gsc-success-pill ws-interactive"
					href={safeSuccessPrUrl}
					target="_blank"
					rel="noopener noreferrer"
					title={successResult.pr.title}
				>
					<Icons name="check" size={12} />
					<span>PR #{successResult.pr.number || 'open'}</span>
					<Icons name="external" size={11} />
				</a>
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			{:else if successResult.pr}
				<span class="gsc-success-pill" title={successResult.pr.title}>
					<Icons name="check" size={12} />
					<span>PR #{successResult.pr.number || 'open'}</span>
				</span>
			{:else}
				<span class="gsc-success-pill">
					<Icons name="check" size={12} />
					<span>
						{successResult.pushed
							? 'Pushed'
							: successResult.pulled
								? 'Pulled'
								: successResult.commit_sha
									? `Committed ${successResult.commit_sha.slice(0, 7)}`
									: 'Done'}
					</span>
				</span>
			{/if}
		{:else}
			<div class="gsc-split" role="group" aria-label="Git ship actions">
				<button
					type="button"
					class="gsc-primary ws-interactive"
					class:is-icon-only={iconOnly}
					disabled={cta.disabled}
					title={cta.disabledReason ?? cta.label}
					aria-label={cta.label}
					onclick={() => triggerAction(cta.action, cta.opensCommitDialog)}
				>
					<Icons name="git-branch" size={12} />
					{#if !iconOnly}
						<span>{compact ? cta.shortLabel : cta.label}</span>
					{/if}
				</button>
				<button
					type="button"
					class="gsc-chev ws-interactive"
					aria-label="More Git actions"
					aria-haspopup="menu"
					aria-expanded={menuOpen}
					onclick={() => {
						menuOpen = !menuOpen;
					}}
				>
					<Icons name="chevron-down" size={12} />
				</button>
			</div>

			{#if menuOpen}
				<div class="gsc-menu" role="menu">
					{#each menuActions as item (item.action)}
						<button
							type="button"
							role="menuitem"
							class="gsc-menu-item ws-interactive"
							disabled={item.disabled}
							title={item.disabledReason}
							onclick={() => triggerAction(item.action, item.opensCommitDialog)}
						>
							<span>{item.label}</span>
							{#if item.disabled && item.disabledReason}
								<span class="gsc-menu-hint">{item.disabledReason}</span>
							{/if}
						</button>
					{/each}
					<div class="gsc-menu-div"></div>
					<button
						type="button"
						role="menuitem"
						class="gsc-menu-item ws-interactive"
						onclick={() => {
							menuOpen = false;
							workspaceStore.openChanges();
						}}
					>
						<span>Inspect diff</span>
					</button>
				</div>
			{/if}
		{/if}
	</div>
{/if}

<!-- Commit Dialog -->
{#if commitOpen}
	<div
		class="gsc-scrim"
		role="presentation"
		onclick={() => {
			if (!shipping) commitOpen = false;
		}}
	>
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<div
			class="gsc-dialog"
			role="dialog"
			tabindex="-1"
			aria-modal="true"
			aria-labelledby="gsc-commit-title"
			onclick={(e) => e.stopPropagation()}
		>
			<div class="gsc-dialog-head">
				<h2 id="gsc-commit-title" class="gsc-dialog-title">
					{commitTargetAction === 'commit_push_pr'
						? 'Commit, push & open PR'
						: commitTargetAction === 'commit_push'
							? 'Commit & push'
							: 'Commit changes'}
				</h2>
				<button
					type="button"
					class="gsc-close ws-interactive"
					aria-label="Close"
					onclick={() => {
						commitOpen = false;
					}}
				>
					<Icons name="x" size={14} />
				</button>
			</div>

			<div class="gsc-branch-row">
				<span class="gsc-branch-badge ws-mono">
					<Icons name="git-branch" size={12} />
					<span>{currentBranch || 'HEAD'}</span>
				</span>
				{#if isOnDefaultBranch}
					<span class="gsc-default-warn">
						<Icons name="alert" size={12} />
						<span>Default branch</span>
					</span>
				{/if}
			</div>

			<div class="gsc-files-box">
				<div class="gsc-files-head">
					<span class="ws-tabular">
						{selectedFileList.length} of {uniqueFiles.length} files selected
					</span>
					<button
						type="button"
						class="gsc-link-btn ws-interactive"
						onclick={() => {
							const allChecked = selectedFileList.length === uniqueFiles.length;
							const next: Record<string, boolean> = {};
							for (const f of uniqueFiles) next[f.path] = !allChecked;
							selectedFiles = next;
						}}
					>
						{selectedFileList.length === uniqueFiles.length ? 'Clear all' : 'Select all'}
					</button>
				</div>
				<div class="gsc-files-list ws-scroll">
					{#each uniqueFiles as f (f.path)}
						<label class="gsc-file-row">
							<input
								type="checkbox"
								checked={selectedFiles[f.path] !== false}
								onchange={(e) => {
									selectedFiles = { ...selectedFiles, [f.path]: e.currentTarget.checked };
								}}
							/>
							<span class="gsc-file-st ws-mono">{f.status}</span>
							<span class="gsc-file-path ws-mono" title={f.path}>{f.path}</span>
							<span class="gsc-file-num ws-tabular">
								{#if f.additions > 0 || f.deletions === 0}
									<span class="gsc-add" class:is-zero={f.additions === 0}>+{f.additions}</span>
								{/if}
								{#if f.deletions > 0}
									<span class="gsc-del">-{f.deletions}</span>
								{/if}
							</span>
						</label>
					{/each}
				</div>
			</div>

			<label class="gsc-field">
				<span class="gsc-field-label">Commit message</span>
				<input
					type="text"
					class="gsc-input"
					bind:value={commitMessage}
					placeholder="Leave empty to auto-generate"
				/>
			</label>

			{#if commitTargetAction === 'commit_push_pr'}
				<label class="gsc-field">
					<span class="gsc-field-label">PR title (optional)</span>
					<input
						type="text"
						class="gsc-input"
						bind:value={prTitle}
						placeholder="Defaults to commit message"
					/>
				</label>
				<label class="gsc-check-row">
					<input type="checkbox" bind:checked={prDraft} />
					<span>Open as draft pull request</span>
				</label>
			{/if}

			<div class="gsc-dialog-actions">
				<button
					type="button"
					class="gsc-btn gsc-btn--ghost ws-interactive"
					onclick={() => {
						commitOpen = false;
					}}
				>
					Cancel
				</button>
				<button
					type="button"
					class="gsc-btn gsc-btn--secondary ws-interactive"
					disabled={uniqueFiles.length > 0 && selectedFileList.length === 0}
					onclick={() => submitCommitModal(true)}
				>
					Commit on new branch
				</button>
				<button
					type="button"
					class="gsc-btn gsc-btn--primary ws-interactive"
					disabled={uniqueFiles.length > 0 && selectedFileList.length === 0}
					onclick={() => submitCommitModal(false)}
				>
					{commitTargetAction === 'commit_push_pr'
						? 'Commit, push & PR'
						: commitTargetAction === 'commit_push'
							? 'Commit & push'
							: 'Commit'}
				</button>
			</div>
		</div>
	</div>
{/if}

<!-- Default-Branch Guardrail Dialog -->
{#if guardOpen}
	<div
		class="gsc-scrim"
		role="presentation"
		onclick={() => {
			if (!shipping) guardOpen = false;
		}}
	>
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<div
			class="gsc-dialog"
			role="dialog"
			tabindex="-1"
			aria-modal="true"
			aria-labelledby="gsc-guard-title"
			onclick={(e) => e.stopPropagation()}
		>
			<div class="gsc-dialog-head">
				<h2 id="gsc-guard-title" class="gsc-dialog-title">You are on {defaultBranch}</h2>
				<button
					type="button"
					class="gsc-close ws-interactive"
					aria-label="Close"
					onclick={() => {
						guardOpen = false;
					}}
				>
					<Icons name="x" size={14} />
				</button>
			</div>

			<p class="gsc-guard-body">
				Check out a new feature branch to keep <code class="ws-mono">{defaultBranch}</code> clean,
				or push straight to <code class="ws-mono">{defaultBranch}</code>.
			</p>

			<div class="gsc-dialog-actions">
				<button
					type="button"
					class="gsc-btn gsc-btn--ghost ws-interactive"
					onclick={() => {
						guardOpen = false;
					}}
				>
					Abort
				</button>
				{#if guardAction === 'push' || guardAction === 'commit_push'}
					<button
						type="button"
						class="gsc-btn gsc-btn--secondary ws-interactive"
						onclick={() => {
							const act = guardAction;
							const pl = guardPayload;
							guardOpen = false;
							void executeShip(act, { ...pl, confirmDefaultBranch: true });
						}}
					>
						{guardAction === 'commit_push'
							? `Commit & push to ${defaultBranch}`
							: `Push to ${defaultBranch}`}
					</button>
				{/if}
				<button
					type="button"
					class="gsc-btn gsc-btn--primary ws-interactive"
					onclick={() => {
						const act = promoteDefaultBranchShipAction(guardAction, changes.dirty);
						const pl = guardPayload;
						guardOpen = false;
						void executeShip(act, { ...pl, newBranch: 'auto' });
					}}
				>
					Check out feature branch & continue
				</button>
			</div>
		</div>
	</div>
{/if}

<style>
	.gsc-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex-shrink: 0;
	}

	.gsc-diff-pill {
		height: 28px;
		box-sizing: border-box;
		padding: 0 8px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-subtle);
		font-size: var(--ws-text-xs);
		font-weight: 600;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		cursor: pointer;
	}

	.gsc-diff-pill.is-active {
		border-color: var(--ws-diff-pill-active-border);
		background: var(--ws-diff-pill-active-bg);
	}

	@media (hover: hover) and (pointer: fine) {
		.gsc-diff-pill:hover {
			border-color: var(--ws-border-strong);
			background: var(--ws-elevated-bg);
		}
		.gsc-diff-pill.is-active:hover {
			border-color: var(--ws-diff-pill-active-border);
			background: var(--ws-diff-pill-active-bg);
		}
	}

	.gsc-add {
		color: var(--ws-diff-add-ink);
	}

	.gsc-add.is-zero {
		color: var(--ws-ink-3);
	}

	.gsc-del {
		color: var(--ws-diff-del-ink);
	}

	.gsc-split {
		display: inline-flex;
		align-items: stretch;
		height: 28px;
		box-sizing: border-box;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}

	.gsc-primary {
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		padding: 0 9px;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		cursor: pointer;
		white-space: nowrap;
	}

	.gsc-primary.is-icon-only {
		padding: 0 7px;
	}

	@media (hover: hover) and (pointer: fine) {
		.gsc-primary:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
		}
	}

	.gsc-primary:disabled {
		color: var(--ws-ink-3);
		cursor: default;
	}

	.gsc-chev {
		width: 24px;
		border: 0;
		border-left: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink-2);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.gsc-chev:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.gsc-status-pill,
	.gsc-success-pill {
		height: 28px;
		box-sizing: border-box;
		padding: 0 10px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		text-decoration: none;
		white-space: nowrap;
	}

	.gsc-elapsed {
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
	}

	.gsc-menu {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		z-index: 70;
		min-width: 200px;
		background: var(--ws-pop-bg);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		box-shadow: var(--ws-pop-shadow);
		padding: 4px;
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.gsc-menu-item {
		width: 100%;
		min-height: 30px;
		padding: 5px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 1px;
		cursor: pointer;
		text-align: left;
	}

	@media (hover: hover) and (pointer: fine) {
		.gsc-menu-item:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
		}
	}

	.gsc-menu-item:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.gsc-menu-hint {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.gsc-menu-div {
		height: 1px;
		background: var(--ws-border-soft);
		margin: 3px 0;
	}

	.gsc-scrim {
		position: fixed;
		inset: 0;
		z-index: 95;
		background: var(--ws-modal-scrim);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
	}

	.gsc-dialog {
		width: min(500px, 100%);
		background: var(--ws-pop-bg);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-lg);
		box-shadow: var(--ws-pop-shadow);
		padding: 18px 20px;
		display: flex;
		flex-direction: column;
		gap: 12px;
		color: var(--ws-ink);
	}

	.gsc-dialog-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
	}

	.gsc-dialog-title {
		margin: 0;
		font-size: var(--ws-text-lg);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.gsc-close {
		width: 28px;
		height: 28px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.gsc-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.gsc-branch-row {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
	}

	.gsc-branch-badge {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 3px 8px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		border: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink);
	}

	.gsc-default-warn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 3px 8px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-badge-warn-bg);
		border: 1px solid var(--ws-badge-warn-border);
		color: var(--ws-badge-warn-ink);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	.gsc-files-box {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		overflow: hidden;
	}

	.gsc-files-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 6px 10px;
		background: var(--ws-surface-subtle);
		border-bottom: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
	}

	.gsc-link-btn {
		border: 0;
		background: transparent;
		color: var(--ws-accent);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		padding: 0;
	}

	.gsc-files-list {
		max-height: 170px;
		overflow-y: auto;
		overscroll-behavior: contain;
		display: flex;
		flex-direction: column;
	}

	.gsc-file-row {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 6px 10px;
		font-size: var(--ws-text-sm);
		border-bottom: 1px solid var(--ws-border-soft);
		cursor: pointer;
	}

	.gsc-file-row:last-child {
		border-bottom: 0;
	}

	.gsc-file-st {
		width: 14px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-2);
		flex-shrink: 0;
	}

	.gsc-file-path {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: var(--ws-text-xs);
	}

	.gsc-file-num {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
		flex-shrink: 0;
	}

	.gsc-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
	}

	.gsc-field-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.gsc-input {
		width: 100%;
		box-sizing: border-box;
		height: 34px;
		padding: 0 10px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}

	.gsc-check-row {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.gsc-guard-body {
		margin: 0;
		font-size: var(--ws-text-md);
		line-height: 1.5;
		color: var(--ws-ink-2);
	}

	.gsc-dialog-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 4px;
	}

	.gsc-btn {
		height: 34px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.gsc-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.gsc-btn--ghost {
		background: transparent;
		border: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-2);
	}

	.gsc-btn--secondary {
		background: var(--ws-approval-secondary-bg);
		border: 1px solid var(--ws-approval-secondary-border);
		color: var(--ws-approval-secondary-ink);
	}

	.gsc-btn--primary {
		background: var(--ws-invert-bg);
		border: 1px solid transparent;
		color: var(--ws-invert-ink);
	}
	.gsc-btn--primary:disabled {
		background: var(--ws-primary-disabled-bg);
		color: var(--ws-primary-disabled-ink);
		border-color: var(--ws-primary-disabled-border, transparent);
		opacity: 1;
		cursor: not-allowed;
	}
	@media (hover: hover) and (pointer: fine) {
		.gsc-btn--primary:hover:not(:disabled) {
			opacity: 0.9;
		}
	}

	@media (pointer: coarse) {
		.gsc-input {
			font-size: 16px;
			height: 40px;
		}
	}

	@media (max-width: 767.98px) {
		.gsc-diff-pill,
		.gsc-split,
		.gsc-primary,
		.gsc-chev,
		.gsc-menu-item,
		.gsc-status-pill,
		.gsc-success-pill {
			min-height: 44px;
		}
		.gsc-chev {
			min-width: 44px;
		}
		.gsc-dialog-actions {
			flex-direction: column-reverse;
			align-items: stretch;
		}
		.gsc-btn {
			min-height: 44px;
		}
		.gsc-close {
			width: 44px;
			height: 44px;
		}
	}
</style>
