<script lang="ts">
	import { tick } from 'svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import {
		restingHitLabel,
		restingSearchNote,
		searchAllThreads
	} from '$lib/workspace/crossThreadSearch';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { formatRelativeShort } from '$lib/workspace/sidebarOrg';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import {
		compactSnippetSegments,
		compileSearchPattern,
		type InThreadMatch
	} from '$lib/workspace/threadSearch';
	import type {
		ThreadSearchMatch,
		ThreadSearchResult,
		ThreadSearchScope
	} from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';

	interface Props {
		query: string;
		caseSensitive: boolean;
		wholeWord: boolean;
		regex: boolean;
		scope: ThreadSearchScope;
		onlyMatches: boolean;
		/** A conversation is on screen, so "this thread" is a place to search. */
		hasThread: boolean;
		count: number;
		activeIndex: number;
		capped: boolean;
		error: string | null;
		matches: readonly InThreadMatch[];
		activeMatchId: string | null;
		onstep: (direction: 1 | -1) => void;
		onselect: (match: InThreadMatch) => void;
	}

	let {
		query = $bindable(),
		caseSensitive = $bindable(),
		wholeWord = $bindable(),
		regex = $bindable(),
		scope = $bindable(),
		onlyMatches = $bindable(),
		hasThread,
		count,
		activeIndex,
		capped,
		error,
		matches,
		activeMatchId,
		onstep,
		onselect
	}: Props = $props();

	const SCOPE_OPTIONS: readonly SegmentedOption<ThreadSearchScope>[] = [
		{ value: 'all', label: 'All' },
		{ value: 'prompts', label: 'Prompts' },
		{ value: 'replies', label: 'Replies' },
		{ value: 'tools', label: 'Tools' }
	];
	const MATCHES_PER_THREAD = 3;
	const MIN_ALL_QUERY = 2;

	interface AllRow {
		key: string;
		result: ThreadSearchResult;
		match: ThreadSearchMatch | null;
		/** First row of its thread: renders the thread title above it. */
		lead: boolean;
		/** Matches in this thread beyond the rows shown. */
		more: number;
	}

	let inputEl = $state<HTMLInputElement | null>(null);
	let listEl = $state<HTMLDivElement | null>(null);
	let drawerOpen = $state(false);

	let allResults = $state.raw<ThreadSearchResult[]>([]);
	let allThreadCount = $state(0);
	let allLoading = $state(false);
	let allFailed = $state(false);
	let allSettledQuery = $state('');
	let allSelected = $state(0);
	/** How machines that are not running were covered by the last search. */
	let allRestingNote = $state('');

	let mode = $derived(workspaceStore.findMode);
	let trimmed = $derived(query.trim());
	let patternError = $derived(
		mode === 'all' ? compileSearchPattern(query, { regex, wholeWord, caseSensitive }).error : error
	);
	let filterActive = $derived(scope !== 'all' || (mode === 'thread' && onlyMatches));
	let showMachine = $derived(workspaceStore.machines.length > 1);

	let allRows = $derived.by<AllRow[]>(() => {
		const rows: AllRow[] = [];
		for (const result of allResults) {
			const id = `${result.thread.machine}:${result.thread.id}`;
			const content = result.matches.filter((m) => m.source !== 'title');
			const shown = content.slice(0, MATCHES_PER_THREAD);
			if (shown.length === 0) {
				rows.push({ key: `${id}:title`, result, match: null, lead: true, more: 0 });
				continue;
			}
			const titleHits = result.matches.length - content.length;
			const more = Math.max(0, result.match_count - titleHits - shown.length);
			shown.forEach((match, i) => {
				rows.push({
					key: `${id}:${i}`,
					result,
					match,
					lead: i === 0,
					more: i === shown.length - 1 ? more : 0
				});
			});
		}
		return rows;
	});

	let counterText = $derived.by(() => {
		if (!trimmed || patternError) return '';
		if (mode === 'all') {
			if (trimmed.length < MIN_ALL_QUERY || allSettledQuery !== trimmed) return '';
			if (allFailed) return '';
			if (allThreadCount === 0) return 'No matches';
			return allThreadCount === 1 ? '1 thread' : `${allThreadCount} threads`;
		}
		if (count === 0) return 'No matches';
		return `${Math.min(activeIndex + 1, count)} / ${count}${capped ? '+' : ''}`;
	});

	$effect(() => {
		void workspaceStore.findFocusNonce;
		requestAnimationFrame(() => {
			inputEl?.focus();
			inputEl?.select();
		});
	});

	// Live search across threads, debounced and abortable.
	$effect(() => {
		if (mode !== 'all') return;
		const q = trimmed;
		const params = { q, scope, caseSensitive, wholeWord, regex, limit: 25 };
		if (q.length < MIN_ALL_QUERY || patternError) {
			allResults = [];
			allThreadCount = 0;
			allLoading = false;
			allFailed = false;
			allSettledQuery = '';
			allRestingNote = '';
			return;
		}
		const controller = new AbortController();
		allLoading = true;
		const timer = setTimeout(() => {
			searchAllThreads(params, controller.signal)
				.then((res) => {
					if (controller.signal.aborted) return;
					allResults = res.results;
					allThreadCount = res.total_threads;
					allRestingNote = restingSearchNote(res);
					allFailed = false;
				})
				.catch(() => {
					if (controller.signal.aborted) return;
					allResults = [];
					allThreadCount = 0;
					allRestingNote = '';
					allFailed = true;
				})
				.finally(() => {
					if (controller.signal.aborted) return;
					allLoading = false;
					allSettledQuery = q;
					allSelected = 0;
				});
		}, 200);
		return () => {
			clearTimeout(timer);
			controller.abort();
		};
	});

	// Keep the selected row in view in either list.
	$effect(() => {
		void activeMatchId;
		void allSelected;
		void drawerOpen;
		const el = listEl;
		if (!el) return;
		void tick().then(() => {
			el.querySelector<HTMLElement>('[data-current="true"]')?.scrollIntoView({ block: 'nearest' });
		});
	});

	function close(): void {
		workspaceStore.findInThreadOpen = false;
	}

	function setMode(next: 'thread' | 'all'): void {
		workspaceStore.findMode = next;
		inputEl?.focus();
	}

	function openRow(row: AllRow | undefined, withTarget = true): void {
		if (!row) return;
		const match = withTarget ? row.match : null;
		void workspaceStore.jumpToThreadSearchMatch(row.result.thread.machine, row.result.thread.id, {
			query: trimmed,
			turnId: match?.turn_id,
			stepId: match?.step_id,
			scope,
			caseSensitive,
			wholeWord,
			regex
		});
	}

	function threadMeta(result: ThreadSearchResult): string {
		const when = formatRelativeShort(result.thread.updated_at, workspaceStore.nowMs);
		const parts = [showMachine ? result.thread.machine : '', restingHitLabel(result) ?? '', when];
		return parts.filter(Boolean).join(' · ');
	}

	function matchTag(source: string): string {
		if (source === 'prompt') return 'Prompt';
		if (source === 'reply') return 'Reply';
		if (source === 'system') return 'Note';
		return 'Tool';
	}

	function onInputKeydown(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			close();
			return;
		}
		if (e.altKey && !e.metaKey && !e.ctrlKey) {
			if (e.code === 'KeyC') caseSensitive = !caseSensitive;
			else if (e.code === 'KeyW') wholeWord = !wholeWord;
			else if (e.code === 'KeyR') regex = !regex;
			else return;
			e.preventDefault();
			return;
		}
		if (mode === 'all') {
			if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
				if (allRows.length === 0) return;
				e.preventDefault();
				const delta = e.key === 'ArrowDown' ? 1 : -1;
				allSelected = (allSelected + delta + allRows.length) % allRows.length;
			} else if (e.key === 'Enter') {
				e.preventDefault();
				openRow(allRows[Math.min(allSelected, allRows.length - 1)]);
			}
			return;
		}
		if (e.key === 'Enter') {
			e.preventDefault();
			onstep(e.shiftKey ? -1 : 1);
		} else if (drawerOpen && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
			e.preventDefault();
			onstep(e.key === 'ArrowDown' ? 1 : -1);
		}
	}
</script>

{#snippet precision()}
	<button
		type="button"
		class="tsb-flag ws-interactive"
		aria-label="Match case"
		title="Match case"
		aria-pressed={caseSensitive}
		onclick={() => (caseSensitive = !caseSensitive)}
	>
		Aa
	</button>
	<button
		type="button"
		class="tsb-flag tsb-flag--word ws-interactive"
		aria-label="Whole word"
		title="Whole word"
		aria-pressed={wholeWord}
		onclick={() => (wholeWord = !wholeWord)}
	>
		<span>ab</span>
	</button>
	<button
		type="button"
		class="tsb-flag ws-mono ws-interactive"
		aria-label="Regular expression"
		title="Regular expression"
		aria-pressed={regex}
		onclick={() => (regex = !regex)}
	>
		.*
	</button>
{/snippet}

<div
	class="tsb"
	role="search"
	aria-label={mode === 'all' ? 'Search all threads' : 'Find in thread'}
	data-find-ignore
>
	<div class="tsb-row">
		<div class="tsb-field">
			<span class="tsb-lens" aria-hidden="true"><Icons name="search" size={13} /></span>
			<input
				bind:this={inputEl}
				type="text"
				class="tsb-input"
				bind:value={query}
				placeholder={mode === 'all' ? 'Search all threads…' : 'Find in thread…'}
				aria-label={mode === 'all' ? 'Search all threads' : 'Find in thread'}
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
				onkeydown={onInputKeydown}
			/>
			<span class="tsb-flags tsb-wide-only">{@render precision()}</span>
		</div>

		{#if patternError}
			<span class="tsb-err" role="status" title={patternError}>Invalid regex</span>
		{:else if counterText}
			<span class="tsb-count ws-tabular" role="status">{counterText}</span>
		{/if}

		{#if mode === 'thread'}
			<button
				type="button"
				class="tsb-btn ws-interactive"
				aria-label="Previous match"
				disabled={count === 0}
				onclick={() => onstep(-1)}
			>
				<Icons name="arrow-up" size={13} />
			</button>
			<button
				type="button"
				class="tsb-btn ws-interactive"
				aria-label="Next match"
				disabled={count === 0}
				onclick={() => onstep(1)}
			>
				<Icons name="arrow-down" size={13} />
			</button>
		{/if}
		<button
			type="button"
			class="tsb-btn ws-interactive"
			class:is-on={drawerOpen || filterActive}
			aria-label="Filters"
			aria-expanded={drawerOpen}
			onclick={() => (drawerOpen = !drawerOpen)}
		>
			<Icons name="filter" size={13} />
		</button>
		<button type="button" class="tsb-btn ws-interactive" aria-label="Close" onclick={close}>
			<Icons name="x" size={13} />
		</button>
	</div>

	{#if drawerOpen}
		<div class="tsb-drawer">
			<div class="tsb-flags tsb-narrow-only">{@render precision()}</div>
			<SegmentedControl
				options={SCOPE_OPTIONS}
				bind:value={scope}
				ariaLabel="Search in"
				role="radiogroup"
				fullWidth
			/>
			<div class="tsb-drawer-row">
				{#if mode === 'thread'}
					<button
						type="button"
						class="tsb-text-btn ws-interactive"
						aria-pressed={onlyMatches}
						onclick={() => (onlyMatches = !onlyMatches)}
					>
						Only matching turns
					</button>
					<button type="button" class="tsb-text-btn ws-interactive" onclick={() => setMode('all')}>
						All threads
						{#if shortcutPrefs.formatPrimary('search-all')}
							<kbd class="ws-kbd">{shortcutPrefs.formatPrimary('search-all')}</kbd>
						{/if}
					</button>
				{:else if hasThread}
					<button
						type="button"
						class="tsb-text-btn ws-interactive"
						onclick={() => setMode('thread')}
					>
						This thread
						{#if shortcutPrefs.formatPrimary('find')}
							<kbd class="ws-kbd">{shortcutPrefs.formatPrimary('find')}</kbd>
						{/if}
					</button>
				{/if}
			</div>
		</div>
	{/if}

	{#if mode === 'thread'}
		{#if drawerOpen && matches.length > 0}
			<div class="tsb-list ws-scroll" bind:this={listEl} role="listbox" aria-label="Matches">
				{#each matches as match (match.id)}
					{@const current = match.id === activeMatchId}
					<button
						type="button"
						role="option"
						class="tsb-hit ws-interactive"
						aria-selected={current}
						data-current={current ? 'true' : undefined}
						onclick={() => onselect(match)}
					>
						<span class="tsb-hit-tag">{matchTag(match.source)}</span>
						<span class="tsb-hit-text">
							{#each compactSnippetSegments(match.snippet, match.matchStart, match.matchEnd) as part, i (i)}
								{#if part.match}<mark class="ws-find-mark">{part.text}</mark>{:else}{part.text}{/if}
							{/each}
						</span>
					</button>
				{/each}
			</div>
		{:else if !drawerOpen && trimmed && !patternError && count === 0}
			<div class="tsb-drawer-row tsb-escalate">
				<button type="button" class="tsb-text-btn ws-interactive" onclick={() => setMode('all')}>
					Search all threads
					{#if shortcutPrefs.formatPrimary('search-all')}
						<kbd class="ws-kbd">{shortcutPrefs.formatPrimary('search-all')}</kbd>
					{/if}
				</button>
			</div>
		{/if}
	{:else if allFailed && allSettledQuery === trimmed}
		<p class="tsb-note" role="status">Search failed. Try again.</p>
	{:else if allRows.length > 0}
		<div
			class="tsb-list ws-scroll"
			class:is-stale={allLoading}
			bind:this={listEl}
			role="listbox"
			aria-label="Threads"
		>
			{#each allRows as row, rowIdx (row.key)}
				{@const current = rowIdx === allSelected}
				{#if row.lead && row.match}
					<div class="tsb-thread">
						<span class="tsb-thread-title">{row.result.thread.title || 'Untitled thread'}</span>
						<span class="tsb-thread-meta ws-tabular">
							{#if restingHitLabel(row.result) === 'Frozen'}<span class="tsb-ice"
									><Snowflake size={11} /></span
								>{/if}{threadMeta(row.result)}
						</span>
					</div>
				{/if}
				<button
					type="button"
					role="option"
					class="tsb-hit ws-interactive"
					class:is-title-only={!row.match}
					aria-selected={current}
					data-current={current ? 'true' : undefined}
					onpointermove={(e) => {
						if (e.pointerType === 'mouse') allSelected = rowIdx;
					}}
					onclick={() => openRow(row)}
				>
					{#if row.match}
						<span class="tsb-hit-tag">{matchTag(row.match.source)}</span>
						<span class="tsb-hit-text">
							{#each compactSnippetSegments(row.match.snippet, row.match.match_start, row.match.match_end) as part, i (i)}
								{#if part.match}<mark class="ws-find-mark">{part.text}</mark>{:else}{part.text}{/if}
							{/each}
						</span>
					{:else}
						<span class="tsb-thread-title">{row.result.thread.title || 'Untitled thread'}</span>
						<span class="tsb-thread-meta ws-tabular">
							{#if restingHitLabel(row.result) === 'Frozen'}<span class="tsb-ice"
									><Snowflake size={11} /></span
								>{/if}{threadMeta(row.result)}
						</span>
					{/if}
				</button>
				{#if row.more > 0}
					<button
						type="button"
						class="tsb-more ws-interactive"
						tabindex="-1"
						onclick={() => openRow(row, false)}
					>
						{row.more} more in this thread
					</button>
				{/if}
			{/each}
		</div>
	{/if}
	{#if mode === 'all' && allRestingNote && !allFailed}
		<p class="tsb-foot" role="status">{allRestingNote}</p>
	{/if}
</div>

<style>
	.tsb {
		position: absolute;
		top: 10px;
		right: 22px;
		z-index: 20;
		display: flex;
		flex-direction: column;
		width: min(440px, calc(100% - 44px));
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.tsb-row {
		display: flex;
		align-items: center;
		gap: 2px;
		height: 38px;
		padding: 0 5px 0 4px;
		flex: none;
	}

	.tsb-field {
		display: flex;
		align-items: center;
		flex: 1 1 auto;
		min-width: 0;
		height: 28px;
		margin-right: 4px;
	}

	.tsb-lens {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		color: var(--ws-ink-3);
		flex: none;
	}

	.tsb-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 28px;
		padding: 0;
		border: 0;
		outline: none;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
	}
	.tsb-input::placeholder {
		color: var(--ws-ink-muted);
	}

	.tsb-flags {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
	}
	.tsb-narrow-only {
		display: none;
	}

	.tsb-flag {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 24px;
		height: 22px;
		padding: 0 4px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		letter-spacing: 0.01em;
		cursor: pointer;
	}
	.tsb-flag--word span {
		padding: 0 1px;
		border-bottom: 1.5px solid currentColor;
		line-height: 1.15;
	}
	.tsb-flag[aria-pressed='true'] {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	.tsb-count,
	.tsb-err {
		flex: none;
		padding: 0 6px;
		font-size: var(--ws-text-xs);
		white-space: nowrap;
	}
	.tsb-count {
		color: var(--ws-ink-3);
	}
	.tsb-err {
		height: 20px;
		line-height: 20px;
		margin-right: 2px;
		border-radius: var(--ws-radius-pill);
		background: var(--hk-err-wash);
		color: var(--hk-err);
	}

	.tsb-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}
	.tsb-btn:disabled {
		opacity: 0.35;
		cursor: default;
	}
	.tsb-btn.is-on {
		background: var(--ws-selected-row-bg);
		color: var(--ws-ink);
	}

	.tsb-drawer {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 8px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.tsb-drawer-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 26px;
	}
	.tsb-drawer-row:empty {
		display: none;
	}
	.tsb-escalate {
		justify-content: flex-end;
		padding: 4px 8px 6px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.tsb-text-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
	}
	.tsb-text-btn[aria-pressed='true'] {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	.tsb-list {
		display: flex;
		flex-direction: column;
		max-height: min(300px, 46vh);
		padding: 4px;
		border-top: 1px solid var(--ws-border-soft);
		overflow-y: auto;
		overscroll-behavior: contain;
	}
	.tsb-list.is-stale {
		opacity: 0.6;
	}

	.tsb-thread {
		display: flex;
		align-items: baseline;
		gap: 8px;
		padding: 8px 8px 2px;
	}
	.tsb-thread:first-child {
		padding-top: 4px;
	}
	.tsb-thread-title {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 600;
		text-align: left;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.tsb-thread-meta {
		flex: none;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		white-space: nowrap;
	}

	.tsb-ice {
		display: inline-flex;
		margin-right: 4px;
		color: var(--hk-ice-ink);
		vertical-align: -1.5px;
	}

	.tsb-hit {
		display: flex;
		align-items: baseline;
		gap: 8px;
		flex: none;
		min-height: 28px;
		padding: 5px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	.tsb-hit[aria-selected='true'] {
		background: var(--ws-selected-row-bg);
		color: var(--ws-ink);
	}
	.tsb-hit-tag {
		flex: none;
		width: 44px;
		overflow: hidden;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.tsb-hit-text {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.tsb-more {
		align-self: flex-start;
		flex: none;
		margin-left: 52px;
		padding: 2px 8px 4px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		cursor: pointer;
	}

	.tsb-note {
		margin: 0;
		padding: 8px 12px 10px;
		border-top: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}

	.tsb-foot {
		margin: 0;
		padding: 6px 12px 8px;
		border-top: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		line-height: 15px;
	}

	@media (hover: hover) and (pointer: fine) {
		.tsb-btn:hover:not(:disabled),
		.tsb-text-btn:hover:not([aria-pressed='true']),
		.tsb-flag:hover:not([aria-pressed='true']),
		.tsb-hit:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.tsb-more:hover {
			color: var(--ws-ink);
		}
	}

	@media (max-width: 767.98px) {
		.tsb {
			top: 8px;
			right: 8px;
			left: 8px;
			width: auto;
		}
		.tsb-wide-only {
			display: none;
		}
		.tsb-narrow-only {
			display: inline-flex;
		}
		.tsb-list {
			max-height: min(240px, 38vh);
		}
	}

	/* Controls stay 28px tall; the touch target grows invisibly. */
	@media (pointer: coarse) {
		.tsb-input {
			font-size: 16px;
		}
		.tsb-btn::after,
		.tsb-flag::after,
		.tsb-text-btn::after {
			content: '';
			position: absolute;
			inset: -8px -2px;
		}
	}
</style>
