<script lang="ts">
	import { listGitHubRepos } from '$lib/api/client';
	import type { GitHubRepoItem } from '$lib/api/types';
	import { parseGitHubRepo } from '$lib/githubRepo';
	import { dashboardLink, type DashboardLink } from './dashboardLink';

	const PAGE_SIZE = 50;

	let {
		open = false,
		value = '',
		disabled = false,
		account = true,
		link = dashboardLink,
		onselect
	}: {
		open: boolean;
		value: string;
		disabled?: boolean;
		/** False on a host with no repose account: the field is the plain input, and asks the api nothing. */
		account?: boolean;
		/** Where a dashboard page opens (dashboardLink.ts). */
		link?: DashboardLink;
		onselect: (repo: string, meta?: { fromPicker: boolean; cloneBlocked?: boolean }) => void;
	} = $props();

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
	let refreshNote = $state<string | undefined>(undefined);
	let fetchError = $state<string | undefined>(undefined);
	let selected = $state<{ name: string; private: boolean } | undefined>(undefined);

	let reqSeq = 0;
	let debounceTimer: ReturnType<typeof setTimeout> | undefined;

	const isAppMode = $derived(connected === true && mode === 'app');
	const cloneBlocked = $derived(isAppMode && (broken || !automatic));
	const parsed = $derived(parseGitHubRepo(value));
	const exactMatch = $derived(
		Boolean(parsed && repos.some((r) => r.name.toLowerCase() === parsed.fullName.toLowerCase()))
	);

	async function loadPage(opts: {
		q: string;
		nextPage: number;
		append: boolean;
		refresh: boolean;
	}): Promise<void> {
		const seq = ++reqSeq;
		if (opts.refresh) refreshing = true;
		else if (opts.append) loadingMore = true;
		else loading = true;
		fetchError = undefined;
		if (opts.refresh) refreshNote = undefined;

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
			refreshNote = res.refresh_error || undefined;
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

	let wasOpen = false;
	$effect(() => {
		if (open && !wasOpen) {
			wasOpen = true;
			selected = undefined;
			if (account) void loadPage({ q: '', nextPage: 1, append: false, refresh: false });
		} else if (!open && wasOpen) {
			wasOpen = false;
			clearTimeout(debounceTimer);
			reqSeq += 1;
		}
	});

	// Connecting GitHub happens on another page, and from Repose Desktop in
	// another app. Coming back reads the list again while it has none.
	function onWindowFocus(): void {
		if (!open || !account || connected === true || loading) return;
		void loadPage({ q: value.trim(), nextPage: 1, append: false, refresh: false });
	}

	function handleInput(raw: string): void {
		selected = undefined;
		onselect(raw, { fromPicker: false, cloneBlocked });
		if (connected !== true || broken) return;
		clearTimeout(debounceTimer);
		debounceTimer = setTimeout(() => {
			void loadPage({ q: raw.trim(), nextPage: 1, append: false, refresh: false });
		}, 180);
	}

	function chooseRepo(item: GitHubRepoItem): void {
		selected = { name: item.name, private: item.private };
		onselect(item.name, { fromPicker: true, cloneBlocked });
	}

	function clearChoice(): void {
		selected = undefined;
		onselect('', { fromPicker: false, cloneBlocked });
		if (connected === true && !broken) {
			void loadPage({ q: '', nextPage: 1, append: false, refresh: false });
		}
	}

	function refreshNow(): void {
		if (refreshing || disabled) return;
		void loadPage({ q: value.trim(), nextPage: 1, append: false, refresh: true });
	}

	function loadMore(): void {
		if (loadingMore || !hasMore || disabled) return;
		void loadPage({ q: value.trim(), nextPage: page + 1, append: true, refresh: false });
	}
</script>

<svelte:window onfocus={onWindowFocus} />

<div class="ghf-root">
	<div class="ghf-head">
		<label for="nm-repo" class="hk-field-label"
			>Repository <span class="ghf-opt">(optional)</span></label
		>
		{#if connected === true && !broken && !selected}
			<button
				type="button"
				class="hk-btn-ghost hk-btn-sm ghf-refresh"
				aria-disabled={refreshing || disabled ? 'true' : undefined}
				onclick={refreshNow}
			>
				{refreshing ? 'Refreshing…' : 'Refresh'}
			</button>
		{/if}
	</div>

	{#if selected}
		<div class="ghf-selected" data-testid="dash-selected-repo">
			<span class="ghf-selected-left">
				{#if selected.private}
					<svg
						viewBox="0 0 16 16"
						width="14"
						height="14"
						fill="none"
						stroke="currentColor"
						stroke-width="1.5"
						stroke-linecap="round"
						stroke-linejoin="round"
						aria-hidden="true"
					>
						<rect x="3.5" y="7" width="9" height="6.5" rx="1.5" />
						<path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" />
					</svg>
				{/if}
				<span class="hk-mono ghf-selected-name">{selected.name}</span>
			</span>
			<button
				type="button"
				class="hk-btn-ghost hk-btn-sm"
				aria-label="Clear repository"
				onclick={clearChoice}
			>
				Change
			</button>
		</div>
	{:else}
		<input
			id="nm-repo"
			class="hk-input hk-mono"
			autocomplete="off"
			spellcheck="false"
			placeholder={connected === true && !broken
				? 'Search or paste owner/repo'
				: 'owner/repo or GitHub URL'}
			aria-describedby={account ? 'nm-repo-help' : undefined}
			{value}
			{disabled}
			oninput={(e) => handleInput(e.currentTarget.value)}
		/>

		{#if connected === false}
			<div class="ghf-cta" data-testid="dash-github-connect">
				<span>Connect GitHub to pick private repositories.</span>
				<a {...link('/connectors/connect/github')}>Connect GitHub</a>
			</div>
		{:else if broken}
			<div class="ghf-cta" data-testid="dash-github-broken">
				<span>GitHub sign-in expired. Reconnect GitHub to clone repositories.</span>
				<a {...link('/connectors')}>Reconnect</a>
			</div>
		{:else if isAppMode && !automatic}
			<div class="ghf-cta" data-testid="dash-github-auto-off">
				<span>Turn on automatic repository access under Connectors to clone on start.</span>
				<a {...link('/connectors')}>Connectors</a>
			</div>
		{/if}

		{#if refreshNote}
			<p class="ghf-note" role="status">{refreshNote}</p>
		{/if}
		{#if fetchError}
			<p class="hk-field-error">{fetchError}</p>
		{/if}

		{#if connected === true && !broken && (loading || repos.length > 0 || value.trim().length > 0)}
			<div class="ghf-box" data-testid="dash-github-repo-list">
				{#if loading && repos.length === 0}
					<div class="ghf-empty">Loading repositories…</div>
				{:else if repos.length === 0}
					<div class="ghf-empty">
						{#if parsed && !exactMatch}
							{#if isAppMode}
								Not in your saved GitHub list. Click Refresh or add <span class="hk-mono"
									>{parsed.fullName}</span
								> under Connectors.
							{:else}
								Submit to use <span class="hk-mono">{parsed.fullName}</span>.
							{/if}
						{:else}
							No matching repositories.
						{/if}
					</div>
				{:else}
					<div class="ghf-list" role="listbox" aria-label="GitHub repositories">
						{#each repos as item (item.name)}
							<button
								type="button"
								role="option"
								aria-selected="false"
								class="ghf-row"
								{disabled}
								onclick={() => chooseRepo(item)}
							>
								<span class="ghf-row-name hk-mono">
									<span class="ghf-owner">{item.owner}/</span>{item.repo}
								</span>
								<span class="ghf-row-meta">
									{#if !item.push}
										<span>read</span>
									{/if}
									{#if item.private}
										<svg
											viewBox="0 0 16 16"
											width="13"
											height="13"
											fill="none"
											stroke="currentColor"
											stroke-width="1.5"
											stroke-linecap="round"
											stroke-linejoin="round"
											aria-label="Private"
										>
											<rect x="3.5" y="7" width="9" height="6.5" rx="1.5" />
											<path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" />
										</svg>
									{/if}
								</span>
							</button>
						{/each}
					</div>
					<div class="ghf-foot">
						<span class="ghf-count hk-num">Showing {repos.length} of {total}</span>
						{#if hasMore}
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm"
								aria-disabled={loadingMore || disabled ? 'true' : undefined}
								onclick={loadMore}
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
	.ghf-root {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
		min-width: 0;
	}
	.ghf-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
	}
	.ghf-head .hk-field-label {
		margin: 0;
		padding: 0;
	}
	.ghf-opt {
		font-weight: 400;
		color: var(--hk-text-3);
	}
	.ghf-refresh {
		height: 26px;
		padding: 0 0.5rem;
		font-size: 0.75rem;
	}
	.ghf-selected {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		min-height: 2.375rem;
		padding: 0.25rem 0.5rem 0.25rem 0.75rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
	}
	.ghf-selected-left {
		display: inline-flex;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
		color: var(--hk-text);
	}
	.ghf-selected-name {
		font-size: 0.875rem;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ghf-cta {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.5rem 0.75rem;
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.ghf-cta a {
		flex: none;
		color: var(--hk-accent);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
	.ghf-cta a:hover {
		text-decoration: underline;
	}
	.ghf-note {
		margin: 0;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.ghf-box {
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		overflow: hidden;
	}
	.ghf-list {
		max-height: 11rem;
		overflow-y: auto;
	}
	.ghf-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		width: 100%;
		min-height: 2.25rem;
		padding: 0.375rem 0.75rem;
		border: 0;
		border-bottom: 1px solid var(--hk-hairline);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.8125rem;
		text-align: left;
		cursor: pointer;
	}
	.ghf-row:last-child {
		border-bottom: 0;
	}
	.ghf-row:hover {
		background: var(--hk-field-on);
	}
	.ghf-row-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.ghf-owner {
		color: var(--hk-text-3);
	}
	.ghf-row-meta {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		flex: none;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.ghf-empty {
		padding: 0.75rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.ghf-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.375rem 0.75rem;
		border-top: 1px solid var(--hk-hairline);
		background: var(--hk-field-on);
	}
	.ghf-count {
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	@media (max-width: 639.98px) {
		.ghf-row {
			min-height: 44px;
		}
	}
</style>
