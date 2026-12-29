<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { csvCellMenu, jsonNodeMenu } from '$lib/workspace/inspectorContextMenus';
	import {
		detectNumericColumns,
		parseDelimitedTable,
		parseStructuredJson
	} from '$lib/workspace/fs';
	import type { FsResponse } from '$lib/workspace/types';
	import Icons from '../../shell/Icons.svelte';
	import FileCodeView from './FileCodeView.svelte';

	let {
		machine,
		data,
		variant,
		delimiter = ',',
		isJsonl = false,
		wrap = true,
		onDownload
	}: {
		machine: string;
		data: FsResponse;
		variant: 'html-preview' | 'table' | 'json-tree';
		delimiter?: ',' | '\t';
		isJsonl?: boolean;
		wrap?: boolean;
		onDownload?: () => void;
	} = $props();

	// CSV/TSV state
	let tableFilter = $state('');
	let sortCol = $state<number | null>(null);
	let sortDir = $state<'asc' | 'desc'>('asc');
	let tableScrollEl = $state<HTMLDivElement | null>(null);
	let tableCanScrollRight = $state(false);

	// JSON tree state
	let jsonFilter = $state('');
	let collapsedPaths = $state<Record<string, boolean>>({});
	let defaultExpandDepth = $state(2);
	let selectedJsonPath = $state<string | null>(null);

	// Opaque-origin /workspace-sandbox iframe state for HTML preview.
	let htmlFrameEl = $state<HTMLIFrameElement | null>(null);
	let htmlFrameSeq = $state(0);
	let lastHtmlPayload: string | null = null;
	let deliveredFrameEl: HTMLIFrameElement | null = null;

	$effect(() => {
		if (variant !== 'html-preview') {
			lastHtmlPayload = null;
			deliveredFrameEl = null;
			return;
		}
		const payload = `${data.path}\0${data.content ?? ''}`;
		if (lastHtmlPayload !== null && lastHtmlPayload !== payload) {
			deliveredFrameEl = null;
			htmlFrameSeq += 1;
		}
		lastHtmlPayload = payload;
	});

	function deliverHtmlToSandbox(): void {
		const frame = htmlFrameEl;
		if (variant !== 'html-preview' || !frame?.contentWindow) return;
		if (deliveredFrameEl === frame) return;
		deliveredFrameEl = frame;
		frame.contentWindow.postMessage(
			{ type: 'repose:render-html', html: data.content ?? '' },
			'*'
		);
	}

	function handleWindowMessage(e: MessageEvent): void {
		if (variant !== 'html-preview') return;
		if (!htmlFrameEl?.contentWindow || e.source !== htmlFrameEl.contentWindow) return;
		const msg = e.data as { type?: string } | null;
		if (msg && msg.type === 'repose:sandbox-ready') {
			deliverHtmlToSandbox();
		}
	}

	let lastPath = '';
	$effect(() => {
		const path = data.path;
		if (path === lastPath) return;
		lastPath = path;
		tableFilter = '';
		sortCol = null;
		sortDir = 'asc';
		jsonFilter = '';
		collapsedPaths = {};
		defaultExpandDepth = 2;
		selectedJsonPath = null;
	});

	const tableParsed = $derived(
		variant === 'table'
			? parseDelimitedTable(data.content ?? '', delimiter)
			: { headers: [], rows: [], totalRows: 0, truncated: false }
	);

	const numericCols = $derived(
		variant === 'table'
			? detectNumericColumns(tableParsed.rows, tableParsed.headers.length)
			: []
	);

	const visibleTableRows = $derived.by(() => {
		const q = tableFilter.trim().toLowerCase();
		const filtered = q
			? tableParsed.rows.filter((row) =>
					row.some((cell) => cell.toLowerCase().includes(q))
				)
			: tableParsed.rows;

		if (sortCol === null) return filtered;
		const col = sortCol;
		return [...filtered].sort((a, b) => {
			const av = a[col] ?? '';
			const bv = b[col] ?? '';
			const an = Number(av.replace(/^[$€£¥]/, '').replace(/%$/, '').replace(/,/g, ''));
			const bn = Number(bv.replace(/^[$€£¥]/, '').replace(/%$/, '').replace(/,/g, ''));
			let cmp: number;
			if (av.trim() !== '' && bv.trim() !== '' && Number.isFinite(an) && Number.isFinite(bn)) {
				cmp = an - bn;
			} else {
				cmp = av.localeCompare(bv, undefined, { numeric: true, sensitivity: 'base' });
			}
			return sortDir === 'asc' ? cmp : -cmp;
		});
	});

	function updateTableOverflow(): void {
		const el = tableScrollEl;
		if (!el) {
			tableCanScrollRight = false;
			return;
		}
		tableCanScrollRight = el.scrollWidth - el.clientWidth - el.scrollLeft > 4;
	}

	$effect(() => {
		const el = tableScrollEl;
		const _rowsLen = visibleTableRows.length;
		const _colsLen = tableParsed.headers.length;
		void _rowsLen;
		void _colsLen;
		if (!el || variant !== 'table') {
			tableCanScrollRight = false;
			return;
		}
		updateTableOverflow();
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(() => updateTableOverflow());
		ro.observe(el);
		return () => ro.disconnect();
	});

	const jsonParsed = $derived(
		variant === 'json-tree' ? parseStructuredJson(data.content ?? '', isJsonl) : null
	);

	function toggleColSort(idx: number): void {
		if (sortCol === idx) {
			if (sortDir === 'asc') {
				sortDir = 'desc';
			} else {
				sortCol = null;
			}
		} else {
			sortCol = idx;
			sortDir = 'asc';
		}
	}

	function isExpandable(val: unknown): val is Record<string, unknown> | unknown[] {
		return typeof val === 'object' && val !== null;
	}

	function isNodeOpen(path: string, depth: number): boolean {
		if (path in collapsedPaths) return !collapsedPaths[path];
		return depth < defaultExpandDepth;
	}

	function toggleJsonNode(path: string, depth: number): void {
		selectedJsonPath = path;
		const currentlyOpen = isNodeOpen(path, depth);
		collapsedPaths = { ...collapsedPaths, [path]: currentlyOpen };
	}

	function expandAllJson(): void {
		collapsedPaths = {};
		defaultExpandDepth = 20;
	}

	function collapseAllJson(): void {
		collapsedPaths = {};
		defaultExpandDepth = 1;
	}

	function childJsonPath(parentPath: string, key: string | number): string {
		if (typeof key === 'number') return `${parentPath}[${key}]`;
		if (/^[A-Za-z_$][A-Za-z0-9_$]*$/.test(key)) return `${parentPath}.${key}`;
		return `${parentPath}[${JSON.stringify(key)}]`;
	}

	function selectAndCopyJsonPath(path: string): void {
		selectedJsonPath = path;
		copyJsonPath(path);
	}

	function copyJsonPath(path: string): void {
		if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
			void navigator.clipboard.writeText(path).then(() => {
				toast(`Copied ${path}`);
			});
		}
	}

	function nodeMenu(path: string, val: unknown, depth: number, open: boolean): ContextMenuInput[] {
		return jsonNodeMenu(
			{ value: val, expandable: isExpandable(val), open },
			{
				copyPath: () => selectAndCopyJsonPath(path),
				toggle: () => toggleJsonNode(path, depth),
				expandAll: expandAllJson,
				collapseAll: collapseAllJson
			}
		);
	}

	/** One menu on the table body: the cell is the `td` under the pointer. */
	function cellMenu(event: MouseEvent): ContextMenuInput[] | null {
		const td = event.target instanceof Element ? event.target.closest('td') : null;
		const tr = td?.parentElement;
		if (!(td instanceof HTMLTableCellElement) || !(tr instanceof HTMLTableRowElement)) return null;
		const cells = visibleTableRows[tr.sectionRowIndex];
		if (!cells) return null;
		// The first column is the row number.
		const at = td.cellIndex - 1;
		return csvCellMenu({ cell: at >= 0 ? (cells[at] ?? '') : null, row: cells });
	}
	function matchesJsonFilter(key: string | number | null, val: unknown, q: string): boolean {
		if (!q) return true;
		if (key !== null && String(key).toLowerCase().includes(q)) return true;
		if (!isExpandable(val)) {
			return String(val).toLowerCase().includes(q);
		}
		if (Array.isArray(val)) {
			return val.slice(0, 200).some((item, i) => matchesJsonFilter(i, item, q));
		}
		return Object.entries(val)
			.slice(0, 200)
			.some(([k, v]) => matchesJsonFilter(k, v, q));
	}

	function jsonEntries(val: Record<string, unknown> | unknown[]): [string | number, unknown][] {
		if (Array.isArray(val)) {
			return val.map((v, i) => [i, v]);
		}
		return Object.entries(val);
	}

	function jsonSummary(val: Record<string, unknown> | unknown[]): string {
		if (Array.isArray(val)) {
			return `[${val.length}]`;
		}
		const n = Object.keys(val).length;
		return `{${n}}`;
	}
</script>

<svelte:window onmessage={handleWindowMessage} />

{#snippet renderJsonNode(
	nodeKey: string | number | null,
	val: unknown,
	path: string,
	depth: number,
	q: string
)}
	{#if !q || matchesJsonFilter(nodeKey, val, q)}
		{@const expandable = isExpandable(val)}
		{@const open = expandable ? (q ? true : isNodeOpen(path, depth)) : false}
		{@const isRowActive = selectedJsonPath === path}
		<div class="fsv-jn">
			<div
				class="fsv-jn-row"
				class:is-active={isRowActive}
				use:contextMenuTarget={{
					label: 'Value actions',
					build: () => nodeMenu(path, val, depth, open)
				}}
				onfocusin={() => {
					selectedJsonPath = path;
				}}
			>
				{#if expandable}
					<button
						type="button"
						class="fsv-jn-chev ws-interactive"
						aria-label={open ? 'Collapse node' : 'Expand node'}
						aria-expanded={open}
						onclick={() => toggleJsonNode(path, depth)}
					>
						<Icons name={open ? 'chevron-down' : 'chevron-right'} size={11} />
					</button>
				{:else}
					<span class="fsv-jn-spacer" aria-hidden="true"></span>
				{/if}

				<div class="fsv-jn-content">
					{#if nodeKey !== null}
						<span class="fsv-jn-key-wrap">
							<button
								type="button"
								class="fsv-jn-key ws-mono"
								title={`Copy JSONPath: ${path}`}
								onclick={() => selectAndCopyJsonPath(path)}
							>{typeof nodeKey === 'number' ? `[${nodeKey}]` : nodeKey}</button><span class="fsv-jn-colon">:</span>
						</span>
					{/if}

					{#if expandable}
						<button
							type="button"
							class="fsv-jn-summary ws-mono"
							title={`Copy JSONPath: ${path}`}
							onclick={() => selectAndCopyJsonPath(path)}
						>
							{jsonSummary(val)}
						</button>
					{:else if typeof val === 'string'}
						<button
							type="button"
							class="fsv-jn-val fsv-jn-val--str ws-mono"
							title={`Copy JSONPath: ${path}`}
							onclick={() => selectAndCopyJsonPath(path)}
						>
							{JSON.stringify(val)}
						</button>
					{:else if typeof val === 'number'}
						<button
							type="button"
							class="fsv-jn-val fsv-jn-val--num ws-mono"
							title={`Copy JSONPath: ${path}`}
							onclick={() => selectAndCopyJsonPath(path)}
						>
							{val}
						</button>
					{:else if typeof val === 'boolean'}
						<button
							type="button"
							class="fsv-jn-val fsv-jn-val--bool ws-mono"
							title={`Copy JSONPath: ${path}`}
							onclick={() => selectAndCopyJsonPath(path)}
						>
							{String(val)}
						</button>
					{:else}
						<button
							type="button"
							class="fsv-jn-val fsv-jn-val--null ws-mono"
							title={`Copy JSONPath: ${path}`}
							onclick={() => selectAndCopyJsonPath(path)}
						>
							{String(val)}
						</button>
					{/if}
				</div>

				<button
					type="button"
					class="fsv-jn-copy ws-interactive"
					class:is-visible={isRowActive}
					title={`Copy path ${path}`}
					aria-label={`Copy path ${path}`}
					onclick={(e) => {
						e.stopPropagation();
						selectAndCopyJsonPath(path);
					}}
				>
					<Icons name="copy" size={12} />
				</button>
			</div>

			{#if expandable && open}
				<div class="fsv-jn-children">
					{#each jsonEntries(val) as [childKey, childVal] (String(childKey))}
						{@render renderJsonNode(
							childKey,
							childVal,
							childJsonPath(path, childKey),
							depth + 1,
							q
						)}
					{/each}
				</div>
			{/if}
		</div>
	{/if}
{/snippet}

<div class="fsv-root">
	{#if variant === 'html-preview'}
		<div class="fsv-sandbox-bar">
			<span
				class="fsv-sandbox-badge"
				title="Runs in an isolated sandbox with no access to your workspace, cookies, or network"
			>
				<Icons name="shield" size={12} />
				<span>Sandboxed</span>
			</span>
			<span class="fsv-sandbox-note">No access to workspace</span>
		</div>
		{#key htmlFrameSeq}
			<iframe
				bind:this={htmlFrameEl}
				sandbox="allow-scripts"
				src="/workspace-sandbox"
				referrerpolicy="no-referrer"
				title={data.name}
				class="fsv-html-frame"
				onload={deliverHtmlToSandbox}
			></iframe>
		{/key}
	{:else if variant === 'table'}
		<div class="fsv-bar">
			<div class="fsv-filter-wrap">
				<span class="fsv-filter-icon" aria-hidden="true">
					<Icons name="search" size={13} />
				</span>
				<input
					type="text"
					class="fsv-filter-input"
					bind:value={tableFilter}
					placeholder="Filter rows…"
					aria-label="Filter table rows"
					autocomplete="off"
					spellcheck="false"
				/>
			</div>
			<span class="fsv-meta ws-tabular">
				{visibleTableRows.length} {visibleTableRows.length === 1 ? 'row' : 'rows'} · {tableParsed.headers.length} cols
			</span>
		</div>

		{#if tableParsed.truncated}
			<div class="fsv-notice" role="status">
				Showing first {tableParsed.rows.length} of {tableParsed.totalRows} rows.
			</div>
		{/if}

		<div class="fsv-table-shell" class:has-overflow-right={tableCanScrollRight}>
			<div
				class="fsv-scroll ws-scroll"
				bind:this={tableScrollEl}
				onscroll={updateTableOverflow}
			>
				{#if tableParsed.headers.length === 0}
					<div class="fsv-empty">Empty table</div>
				{:else}
					<table class="fsv-table">
						<thead>
							<tr>
								<th class="fsv-th-idx ws-tabular" aria-label="Row number">#</th>
								{#each tableParsed.headers as header, idx (idx)}
									{@const isNum = numericCols[idx]}
									<th class:is-num={isNum}>
										<button
											type="button"
											class="fsv-th-btn ws-interactive"
											class:is-num={isNum}
											class:is-sorted={sortCol === idx}
											onclick={() => toggleColSort(idx)}
										>
											<span>{header}</span>
											<span class="fsv-sort-ico" aria-hidden="true">
												{#if sortCol === idx}
													<Icons name={sortDir === 'asc' ? 'arrow-up' : 'arrow-down'} size={11} />
												{:else}
													<Icons name="chevrons-up-down" size={11} />
												{/if}
											</span>
										</button>
									</th>
								{/each}
							</tr>
						</thead>
						<tbody use:contextMenuTarget={{ label: 'Cell actions', build: cellMenu }}>
							{#each visibleTableRows as row, rIdx (rIdx)}
								<tr>
									<td class="fsv-td-idx ws-tabular">{rIdx + 1}</td>
									{#each row as cell, cIdx (cIdx)}
										{@const isNum = numericCols[cIdx]}
										<td class:is-num={isNum} class:ws-tabular={isNum}>{cell}</td>
									{/each}
								</tr>
							{/each}
						</tbody>
					</table>
				{/if}
			</div>
		</div>
	{:else if variant === 'json-tree'}
		{#if jsonParsed && jsonParsed.ok}
			{@const q = jsonFilter.trim().toLowerCase()}
			<div class="fsv-bar">
				<div class="fsv-filter-wrap">
					<span class="fsv-filter-icon" aria-hidden="true">
						<Icons name="search" size={13} />
					</span>
					<input
						type="text"
						class="fsv-filter-input"
						bind:value={jsonFilter}
						placeholder="Filter keys or values…"
						aria-label="Filter JSON tree"
						autocomplete="off"
						spellcheck="false"
					/>
				</div>
				<button type="button" class="fsv-btn ws-interactive" onclick={expandAllJson}>
					Expand
				</button>
				<button type="button" class="fsv-btn ws-interactive" onclick={collapseAllJson}>
					Collapse
				</button>
			</div>

			<div class="fsv-scroll ws-scroll">
				<div class="fsv-json-tree">
					{@render renderJsonNode(null, jsonParsed.value, '$', 0, q)}
				</div>
			</div>
		{:else}
			{#if jsonParsed && !jsonParsed.ok}
				<div class="fsv-notice" role="status">{jsonParsed.message}</div>
			{/if}
			<FileCodeView {machine} {data} mode="code" {wrap} {onDownload} />
		{/if}
	{/if}
</div>

<style>
	.fsv-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}

	.fsv-sandbox-bar {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 6px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-muted);
		flex: none;
	}

	.fsv-sandbox-badge {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 1px 7px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.fsv-sandbox-note {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.fsv-html-frame {
		flex: 1 1 auto;
		width: 100%;
		min-height: 0;
		border: 0;
		background: #ffffff;
	}

	.fsv-bar {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 8px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
		min-width: 0;
	}

	.fsv-filter-wrap {
		display: flex;
		align-items: center;
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-sizing: border-box;
	}
	.fsv-filter-wrap:focus-within {
		border-color: var(--ws-accent);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-focus-ring);
	}

	.fsv-filter-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		margin-right: 6px;
		flex: none;
	}

	.fsv-filter-input {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		outline: none;
	}
	.fsv-filter-input::placeholder {
		color: var(--ws-ink-muted);
	}

	.fsv-btn {
		height: 30px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}

	.fsv-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		flex: none;
	}

	.fsv-notice {
		padding: 6px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-muted);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
		flex: none;
	}

	.fsv-table-shell {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
	}

	.fsv-table-shell.has-overflow-right::after {
		content: '';
		position: absolute;
		top: 0;
		right: 0;
		bottom: 0;
		width: 24px;
		pointer-events: none;
		z-index: 4;
		background: linear-gradient(to right, transparent, var(--ws-canvas-bg));
	}

	.fsv-scroll {
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		overflow: auto;
		overscroll-behavior: contain;
	}

	/* CSV/TSV Hairline Sticky Table */
	.fsv-table {
		width: max-content;
		min-width: 100%;
		border-collapse: collapse;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
	}

	.fsv-table thead th {
		position: sticky;
		top: 0;
		z-index: 3;
		background: var(--ws-table-head-bg);
		border-bottom: 1px solid var(--ws-border-strong);
		padding: 0;
		text-align: left;
		white-space: nowrap;
	}

	.fsv-table thead th.fsv-th-idx {
		text-align: right;
		padding: 7px 10px;
	}

	.fsv-table thead th.is-num {
		text-align: right;
	}

	.fsv-th-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		width: 100%;
		padding: 8px 12px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		cursor: pointer;
		text-align: left;
	}
	.fsv-th-btn.is-num {
		justify-content: flex-end;
		text-align: right;
	}
	.fsv-th-btn.is-sorted {
		color: var(--ws-ink);
	}

	.fsv-sort-ico {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		opacity: 0.45;
		flex: none;
	}
	.fsv-th-btn.is-sorted .fsv-sort-ico {
		opacity: 1;
		color: var(--ws-accent);
	}

	.fsv-th-idx,
	.fsv-td-idx {
		width: 44px;
		min-width: 44px;
		padding: 7px 10px;
		text-align: right;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		border-right: 1px solid var(--ws-border-soft);
	}

	.fsv-table tbody td {
		padding: 7px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		color: var(--ws-ink);
		max-width: 360px;
		overflow-wrap: anywhere;
		vertical-align: top;
	}

	.fsv-table tbody td.is-num {
		text-align: right;
		white-space: nowrap;
	}

	/* JSON Tree */
	.fsv-json-tree {
		padding: 12px 14px 36px;
		font-size: 12.5px;
		line-height: 21px;
	}

	.fsv-jn {
		min-width: 0;
	}

	.fsv-jn-children {
		margin-left: 8px;
		padding-left: 12px;
		border-left: 1px solid var(--ws-border-soft);
	}

	.fsv-jn-row {
		display: flex;
		align-items: baseline;
		gap: 4px;
		padding: 1px 4px 1px 0;
		border-radius: 4px;
		min-width: 0;
	}
	.fsv-jn-row.is-active {
		background: var(--ws-selected-row-bg);
	}

	.fsv-jn-content {
		display: flex;
		align-items: baseline;
		flex-wrap: wrap;
		flex: 1 1 auto;
		min-width: 0;
	}

	.fsv-jn-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		border: 0;
		border-radius: 3px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
		transform: translateY(1px);
	}

	.fsv-jn-spacer {
		display: inline-block;
		width: 16px;
		flex: none;
	}

	.fsv-jn-key-wrap {
		display: inline-flex;
		align-items: baseline;
		margin-right: 6px;
		flex: none;
	}

	.fsv-jn-key,
	.fsv-jn-summary,
	.fsv-jn-val {
		border: 0;
		padding: 0;
		background: transparent;
		font-size: inherit;
		line-height: inherit;
		text-align: left;
		cursor: pointer;
	}

	.fsv-jn-key {
		color: var(--ws-syn-key);
		font-weight: 500;
		flex: none;
	}

	.fsv-jn-colon {
		color: var(--ws-syn-punct);
		flex: none;
	}

	.fsv-jn-summary {
		color: var(--ws-ink-3);
	}

	.fsv-jn-val {
		overflow-wrap: anywhere;
		word-break: break-word;
	}
	.fsv-jn-val--str {
		color: var(--ws-syn-string);
	}
	.fsv-jn-val--num {
		color: var(--ws-syn-number);
	}
	.fsv-jn-val--bool {
		color: var(--ws-ink);
		font-weight: 600;
	}
	.fsv-jn-val--null {
		color: var(--ws-ink-3);
		font-style: italic;
	}

	.fsv-jn-copy {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
		opacity: 0;
		align-self: center;
	}
	.fsv-jn-copy.is-visible,
	.fsv-jn-copy:focus-visible {
		opacity: 1;
	}

	@media (hover: hover) and (pointer: fine) {
		.fsv-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
			border-color: var(--ws-border-strong);
		}
		.fsv-th-btn:hover {
			color: var(--ws-ink);
		}
		.fsv-th-btn:hover .fsv-sort-ico {
			opacity: 0.85;
		}
		.fsv-table tbody tr:hover td {
			background: var(--ws-hover-canvas);
		}
		.fsv-jn-row:hover {
			background: var(--ws-hover-canvas);
		}
		.fsv-jn-chev:hover {
			color: var(--ws-ink);
		}
		.fsv-jn-key:hover {
			text-decoration: underline;
		}
		.fsv-jn-row:hover .fsv-jn-copy {
			opacity: 1;
		}
		.fsv-jn-copy:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.fsv-empty {
		padding: 36px 20px;
		text-align: center;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
	}

	@media (pointer: coarse) {
		.fsv-filter-input {
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.fsv-bar {
			padding: 8px 12px;
		}
		.fsv-filter-wrap {
			height: 32px;
		}
		.fsv-filter-input {
			font-size: 16px;
		}
		.fsv-btn {
			position: relative;
			height: 32px;
			padding: 0 10px;
		}
		.fsv-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}
	}

	@media (max-width: 639.98px) {
		.fsv-table thead th {
			min-height: 44px;
			height: 44px;
			vertical-align: middle;
		}
		.fsv-table thead th.fsv-th-idx {
			padding: 0 10px;
		}
		.fsv-th-btn {
			min-height: 44px;
			height: 44px;
			padding: 0 10px;
		}
		.fsv-json-tree {
			padding: 8px 10px 36px;
		}
		.fsv-jn-children {
			margin-left: 10px;
			padding-left: 10px;
		}
		.fsv-jn-row {
			min-height: 44px;
			align-items: center;
			padding: 4px 2px 4px 0;
		}
		.fsv-jn-chev {
			width: 32px;
			height: 44px;
			transform: none;
		}
		.fsv-jn-spacer {
			width: 14px;
		}
		.fsv-jn-copy {
			display: none;
		}
		.fsv-jn-copy.is-visible {
			display: inline-flex;
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
			color: var(--ws-ink-2);
			opacity: 1;
		}
	}
</style>
