<script lang="ts">
	import { resolve } from '$app/paths';
	import { listGitHubRepos } from '$lib/api/client';
	import type { GitHubRepoItem } from '$lib/api/types';
	import { parseGitHubRepo } from '$lib/githubRepo';
	import Icons from './Icons.svelte';

	const PAGE_SIZE = 50;

	let {
		value = '',
		hosted = true,
		disabled = false,
		onselect
	}: {
		value: string;
		hosted?: boolean;
		disabled?: boolean;
		onselect: (
			repo: string,
			meta?: { fromPicker: boolean; private?: boolean; cloneBlocked?: boolean }
		) => void;
	} = $props();

	let query = $state('');
	let selectedMeta = $state<{ fullName: string; private: boolean; fromPicker: boolean } | null>(
		null
	);
	let connected = $state<boolean | null>(null);
	let broken = $state(false);
	let mode = $state<string>('');
	let automatic = $state(true);
	let repos = $state<GitHubRepoItem[]>([]);
	let total = $state(0);
	let page = $state(1);
	let hasMore = $state(false);
	let loading = $state(false);
	let refreshing = $state(false);
	let loadingMore = $state(false);
	let fetchError = $state<string | null>(null);
	let refreshNote = $state<string | null>(null);

	let reqSeq = 0;
	let debounceTimer: ReturnType<typeof setTimeout> | undefined;

	const isAppMode = $derived(connected === true && mode === 'app');
	const cloneBlocked = $derived(isAppMode && (broken || !automatic));
	const parsedQuery = $derived(parseGitHubRepo(query));
	const exactMatchInList = $derived(
		Boolean(
			parsedQuery &&
				repos.some((r) => r.name.toLowerCase() === parsedQuery.fullName.toLowerCase())
		)
	);
	const selectedParsed = $derived(value ? parseGitHubRepo(value) : null);

	async function loadPage(opts: {
		q: string;
		nextPage: number;
		append: boolean;
		refresh: boolean;
	}): Promise<void> {
		if (!hosted) {
			connected = false;
			repos = [];
			total = 0;
			hasMore = false;
			return;
		}
		const seq = ++reqSeq;
		if (opts.refresh) refreshing = true;
		else if (opts.append) loadingMore = true;
		else loading = true;
		fetchError = null;
		if (opts.refresh) refreshNote = null;

		try {
			const res = await listGitHubRepos({
				q: opts.q,
				page: opts.nextPage,
				per_page: PAGE_SIZE,
				refresh: opts.refresh,
				passive: !opts.refresh
			});
			if (seq !== reqSeq) return;
			connected = res.connected;
			broken = Boolean(res.broken);
			mode = res.mode || '';
			automatic = res.automatic;
			total = res.total;
			page = res.page;
			hasMore = res.has_more;
			refreshNote = res.refresh_error || null;
			if (opts.append) {
				const seen: Record<string, true> = Object.create(null);
				for (const r of repos) seen[r.name.toLowerCase()] = true;
				const merged = [...repos];
				for (const item of res.repositories) {
					const k = item.name.toLowerCase();
					if (!seen[k]) {
						seen[k] = true;
						merged.push(item);
					}
				}
				repos = merged;
			} else {
				repos = res.repositories;
			}
		} catch (err) {
			if (seq !== reqSeq) return;
			fetchError = err instanceof Error ? err.message : 'Could not load repositories.';
		} finally {
			if (seq === reqSeq) {
				loading = false;
				refreshing = false;
				loadingMore = false;
			}
		}
	}

	$effect(() => {
		if (!hosted) {
			connected = false;
			return;
		}
		void loadPage({ q: '', nextPage: 1, append: false, refresh: false });
		return () => {
			clearTimeout(debounceTimer);
			reqSeq += 1;
		};
	});

	function handleInput(raw: string): void {
		query = raw;
		selectedMeta = null;
		onselect(raw.trim(), { fromPicker: false, cloneBlocked });
		if (!hosted || connected !== true || broken) return;
		clearTimeout(debounceTimer);
		debounceTimer = setTimeout(() => {
			void loadPage({ q: query.trim(), nextPage: 1, append: false, refresh: false });
		}, 180);
	}

	function pickRepo(item: GitHubRepoItem): void {
		selectedMeta = { fullName: item.name, private: item.private, fromPicker: true };
		query = '';
		onselect(item.name, { fromPicker: true, private: item.private, cloneBlocked });
	}

	function pickCustomUrl(): void {
		if (!parsedQuery) return;
		selectedMeta = { fullName: parsedQuery.fullName, private: false, fromPicker: false };
		query = '';
		onselect(parsedQuery.fullName, { fromPicker: false, private: false, cloneBlocked });
	}

	function clearSelection(): void {
		selectedMeta = null;
		query = '';
		onselect('', { fromPicker: false, cloneBlocked });
		if (hosted && connected === true && !broken) {
			void loadPage({ q: '', nextPage: 1, append: false, refresh: false });
		}
	}

	function handleRefresh(): void {
		if (refreshing || disabled) return;
		void loadPage({ q: query.trim(), nextPage: 1, append: false, refresh: true });
	}

	function handleLoadMore(): void {
		if (loadingMore || !hasMore || disabled) return;
		void loadPage({ q: query.trim(), nextPage: page + 1, append: true, refresh: false });
	}
</script>

<div class="ghp-root">
	<div class="ghp-head">
		<label class="ghp-label" for="nm-repo">
			<span>Repository</span>
			<span class="ghp-opt">Optional</span>
		</label>
		{#if hosted && connected === true && !broken && !selectedMeta}
			<button
				type="button"
				class="ghp-refresh ws-interactive"
				disabled={refreshing || disabled}
				aria-label="Refresh GitHub repositories"
				onclick={handleRefresh}
			>
				<span class="ghp-refresh-icon" class:is-spinning={refreshing} aria-hidden="true">
					<Icons name="refresh" size={12} />
				</span>
				<span>{refreshing ? 'Refreshing…' : 'Refresh'}</span>
			</button>
		{/if}
	</div>

	{#if selectedMeta}
		<div class="ghp-selected" data-testid="ws-selected-repo">
			<div class="ghp-selected-main">
				<span class="ghp-selected-icon" aria-hidden="true">
					<Icons name={selectedMeta.private ? 'lock' : 'git-branch'} size={13} />
				</span>
				<span class="ghp-selected-name ws-mono">{selectedMeta.fullName}</span>
				{#if selectedParsed && !cloneBlocked}
					<span class="ghp-clone-tag">Clones on start</span>
				{/if}
			</div>
			<button
				type="button"
				class="ghp-clear ws-interactive"
				aria-label="Clear repository"
				{disabled}
				onclick={clearSelection}
			>
				<Icons name="x" size={13} />
			</button>
		</div>
	{:else}
		<div class="ghp-input-wrap">
			<span class="ghp-search-icon" aria-hidden="true">
				<Icons name={hosted && connected === true ? 'search' : 'git-branch'} size={13} />
			</span>
			<input
				id="nm-repo"
				type="text"
				class="ghp-input"
				value={query}
				placeholder={hosted && connected === true
					? 'Search or paste owner/repo'
					: 'owner/repo or GitHub URL'}
				autocomplete="off"
				spellcheck="false"
				{disabled}
				oninput={(e) => handleInput(e.currentTarget.value)}
			/>
		</div>

		{#if hosted && connected === false}
			<div class="ghp-cta-bar" data-testid="ws-github-connect-cta">
				<span class="ghp-cta-text">Connect GitHub to pick private repositories.</span>
				<a href={resolve('/connectors/connect/github')} class="ghp-cta-link">Connect GitHub</a>
			</div>
		{:else if hosted && broken}
			<div class="ghp-cta-bar ghp-cta-bar--warn" data-testid="ws-github-broken">
				<span class="ghp-cta-text">GitHub sign-in expired. Reconnect GitHub to clone repositories.</span>
				<a href={resolve('/connectors')} class="ghp-cta-link">Reconnect</a>
			</div>
		{:else if hosted && isAppMode && !automatic}
			<div class="ghp-cta-bar ghp-cta-bar--warn" data-testid="ws-github-auto-off">
				<span class="ghp-cta-text">Turn on automatic repository access under Connectors to clone on start.</span>
				<a href={resolve('/connectors')} class="ghp-cta-link">Connectors</a>
			</div>
		{/if}

		{#if refreshNote}
			<p class="ghp-note" role="status">{refreshNote}</p>
		{/if}
		{#if fetchError}
			<p class="ghp-note ghp-note--err" role="alert">{fetchError}</p>
		{/if}

		{#if parsedQuery && !exactMatchInList && !cloneBlocked}
			<button
				type="button"
				class="ghp-custom-row ws-interactive"
				{disabled}
				data-testid="ws-use-custom-repo"
				onclick={pickCustomUrl}
			>
				<span class="ghp-row-left">
					<Icons name="git-branch" size={13} />
					<span class="ws-mono">Use {parsedQuery.fullName}</span>
				</span>
				<span class="ghp-row-meta">{isAppMode ? 'Must be in GitHub app' : 'Public repo'}</span>
			</button>
		{/if}

		{#if hosted && connected === true && !broken}
			<div class="ghp-list-box" data-testid="ws-github-repo-list">
				{#if loading && repos.length === 0}
					<div class="ghp-empty">Loading repositories…</div>
				{:else if repos.length === 0}
					<div class="ghp-empty">
						{query.trim()
							? isAppMode
								? 'Not in your saved GitHub list. Click Refresh or add it under Connectors.'
								: 'No matching repositories.'
							: 'No repositories found. Click Refresh to sync from GitHub.'}
					</div>
				{:else}
					<div class="ghp-list ws-scroll" role="listbox" aria-label="GitHub repositories">
						{#each repos as item (item.name)}
							<button
								type="button"
								role="option"
								aria-selected="false"
								class="ghp-row ws-interactive"
								{disabled}
								onclick={() => pickRepo(item)}
							>
								<span class="ghp-row-left ws-mono">
									<span class="ghp-owner">{item.owner}/</span><span class="ghp-repo">{item.repo}</span>
								</span>
								<span class="ghp-row-right">
									{#if !item.push}
										<span class="ghp-ro">read</span>
									{/if}
									{#if item.private}
										<span class="ghp-lock" title="Private repository" aria-label="Private">
											<Icons name="lock" size={12} />
										</span>
									{/if}
								</span>
							</button>
						{/each}
					</div>
					<div class="ghp-list-foot">
						<span class="ghp-count ws-tabular">
							Showing {repos.length} of {total}
						</span>
						{#if hasMore}
							<button
								type="button"
								class="ghp-more ws-interactive"
								disabled={loadingMore || disabled}
								onclick={handleLoadMore}
							>
								{loadingMore ? 'Loading…' : 'Load more'}
							</button>
						{/if}
					</div>
				{/if}
			</div>
		{/if}
	{/if}
</div>

<style>
	.ghp-root {
		display: flex;
		flex-direction: column;
		gap: 6px;
		min-width: 0;
	}

	.ghp-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.ghp-label {
		display: flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.ghp-opt {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-2);
	}

	.ghp-refresh {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 9px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.ghp-refresh:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
			border-color: var(--ws-border-hover);
		}
	}
	.ghp-refresh:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.ghp-refresh-icon {
		display: inline-flex;
	}
	.ghp-refresh-icon.is-spinning {
		animation: ghp-spin 0.8s linear infinite;
	}
	@keyframes ghp-spin {
		to {
			transform: rotate(360deg);
		}
	}

	.ghp-input-wrap {
		position: relative;
		display: flex;
		align-items: center;
	}

	.ghp-search-icon {
		position: absolute;
		left: 10px;
		display: inline-flex;
		color: var(--ws-ink-3);
		pointer-events: none;
	}

	.ghp-input {
		width: 100%;
		height: var(--ws-input-h, 36px);
		padding: 0 10px 0 30px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-family: var(--hk-font-sans);
		font-size: var(--ws-text-md);
		outline: none;
		box-sizing: border-box;
	}
	.ghp-input::placeholder {
		color: var(--ws-ink-3);
	}
	.ghp-input:focus {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ghp-selected {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 38px;
		padding: 6px 8px 6px 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
	}

	.ghp-selected-main {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		flex: 1;
	}

	.ghp-selected-icon {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-2);
	}

	.ghp-selected-name {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ghp-clone-tag {
		flex: none;
		padding: 1px 6px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.ghp-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		flex: none;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.ghp-cta-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		font-size: var(--ws-text-sm);
	}
	.ghp-cta-bar--warn {
		border-color: var(--ws-badge-warn-border);
		background: var(--ws-badge-warn-bg);
		color: var(--ws-badge-warn-ink);
	}

	.ghp-cta-text {
		color: var(--ws-ink-2);
		min-width: 0;
	}
	.ghp-cta-bar--warn .ghp-cta-text {
		color: inherit;
	}

	.ghp-cta-link {
		flex: none;
		color: var(--ws-accent);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}

	.ghp-note {
		margin: 0;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.ghp-note--err {
		color: var(--hk-err);
	}

	.ghp-custom-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		width: 100%;
		min-height: 36px;
		padding: 6px 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}

	.ghp-list-box {
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		overflow: hidden;
	}

	.ghp-list {
		max-height: 168px;
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.ghp-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		width: 100%;
		min-height: 36px;
		padding: 6px 12px;
		border: 0;
		border-bottom: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		cursor: pointer;
	}
	.ghp-row:last-child {
		border-bottom: 0;
	}
	@media (hover: hover) and (pointer: fine) {
		.ghp-row:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
		}
		.ghp-custom-row:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			border-color: var(--ws-border-hover);
		}
		.ghp-clear:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ghp-cta-link:hover {
			text-decoration: underline;
		}
		.ghp-more:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
		}
	}

	.ghp-row-left {
		display: inline-flex;
		align-items: baseline;
		gap: 0;
		min-width: 0;
		font-size: var(--ws-text-md);
		line-height: 1.4;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ghp-custom-row .ghp-row-left {
		align-items: center;
		gap: 6px;
	}

	.ghp-owner {
		color: var(--ws-ink-2);
	}

	.ghp-repo {
		color: var(--ws-ink);
		font-weight: 500;
	}

	.ghp-row-right {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.ghp-row-meta,
	.ghp-ro {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
		flex: none;
	}

	.ghp-lock {
		display: inline-flex;
		color: var(--ws-ink-3);
	}

	.ghp-empty {
		padding: 12px 12px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
	}

	.ghp-list-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 10px 12px;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-subtle);
	}

	.ghp-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
	}

	.ghp-more {
		border: 0;
		padding: 3px 8px;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-accent);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	@media (pointer: coarse) {
		.ghp-input {
			height: 40px;
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.ghp-input {
			height: 40px;
			font-size: 16px;
			line-height: 1.25;
		}
		.ghp-row,
		.ghp-custom-row {
			min-height: 44px;
		}
		.ghp-refresh {
			height: 28px;
			padding: 0 9px;
			font-size: 12px;
		}
		.ghp-refresh::after {
			content: '';
			position: absolute;
			inset: -8px -4px;
		}
		.ghp-clear {
			width: 36px;
			height: 36px;
		}
	}
</style>
