<!--
  Desk tabs: the threads you are working in, in the header's one row. The shown tab is the
  thread's title, so the header has no title of its own. A tab is a view: closing one stops
  nothing, and Stop, Delete and Mark done stay in the thread menu.

  The header is a track, and the shown tab is the top edge of the sheet under it: the canvas's
  own fill, a hairline around it, and no line between the two. The rest are titles in the quiet
  ink that stand on the track's bottom edge. No agent's mark and no colour. A tab is as wide as
  its own title, between 120 and 240px, whatever is shown and whatever stands beside the thread,
  so a switch or a dock moves no tab. Tabs never scroll. Those that do not fit sit behind one
  count.

  Workspace settings, Goals and a thread not yet sent keep no tab: their title stands after the
  tabs, joined to its page the same way, and a click on any tab leaves them for that thread.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import {
		SEPARATOR,
		contextMenuStore,
		contextMenuTarget,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { planStrip } from '$lib/workspace/deskStrip';
	import { deskSession } from '$lib/workspace/deskSession.svelte';
	import {
		DESK_SIDE_DRAG_TYPE as SIDE_TYPE,
		DESK_TAB_DRAG_TYPE as DRAG_TYPE,
		deskTabKey,
		deskTabs,
		type DeskTab,
		type DeskTabRef
	} from '$lib/workspace/deskTabs.svelte';
	import {
		makeThreadKey,
		resolveThreadStatus,
		type ResolvedThreadStatus,
		type StatusContext
	} from '$lib/workspace/sidebarOrg';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { lineRestatesTitle, tabLabel, type TabLabel } from '$lib/workspace/tabLabel';
	import type { Machine, ThreadSummary } from '$lib/workspace/types';
	import Icons from './Icons.svelte';
	import MachineStatusGlyph from './MachineStatusGlyph.svelte';
	import ThreadHoverCard from './ThreadHoverCard.svelte';
	import WorkMark from './WorkMark.svelte';

	let {
		title,
		page = null,
		unfocused = false,
		buildTitleMenu,
		titleMenuLabel = 'Thread actions',
		inner
	}: {
		/** The centre's title: the shown tab is this. */
		title: string;
		/** The centre shows a page that is no thread's: no tab is the shown one, and its title stands after them. */
		page?: 'settings' | 'goals' | 'draft' | null;
		unfocused?: boolean;
		/** The shown thread's own rows, after the tab's in one menu. */
		buildTitleMenu?: () => ContextMenuInput[] | null;
		titleMenuLabel?: string;
		/** Crumbs and the title, or the rename field. */
		inner: Snippet;
	} = $props();

	/** Under this a title says too little; over this it takes the row from its neighbours. */
	const TAB_MIN = 120;
	const TAB_MAX = 240;
	/** One tab alone is the page's title, and may run as long as main's did. */
	const ALONE_MAX = 480;
	/** The room on both sides of a title, the edge included. */
	const TAB_PAD = 24;
	const MORE_W = 44;
	const HOVER_MS = 450;
	const POP_W = 440;
	/** The types a tab is set in (shown, resting, not kept). A title is measured in each and
	    takes the widest, so no change of weight or slant changes a width. */
	const TAB_FONTS = ['500 12.5px', '400 12.5px', 'italic 500 12.5px', 'italic 400 12.5px'];

	interface TabView {
		tab: DeskTab;
		key: string;
		title: string;
		label: TabLabel;
		summary?: ThreadSummary;
		status?: ResolvedThreadStatus;
		machine?: Machine;
		working: boolean;
		waits: boolean;
		unread: boolean;
		/** The last turn ended with a command that did not pass. */
		failed: boolean;
		/** The thread's one line on where it stands, when it says more than the title. */
		line: string;
		/** The machine is resting or stopped, in the rail's word. Empty while it runs. */
		resting: string;
		staged: number;
		shown: boolean;
	}

	let stripEl = $state<HTMLDivElement | null>(null);
	let stripW = $state(0);
	let moreOpen = $state(false);
	let moreFilter = $state('');
	let moreIndex = $state(0);
	/** The count is close to the window's left edge: its list opens to the right. */
	let moreFromLeft = $state(false);
	let moreEl = $state<HTMLDivElement | null>(null);
	let moreReturn: HTMLElement | null = null;
	let dropBefore = $state<string | null>(null);
	let hover = $state<{
		key: string;
		rect: { top: number; left: number; right: number; bottom: number; height: number };
	} | null>(null);
	let hoverTimer: ReturnType<typeof setTimeout> | null = null;

	let closeKeys = $derived(shortcutPrefs.formatPrimary('tab-close'));

	let activeKey = $derived(
		workspaceStore.activeMachineSlug && workspaceStore.activeThreadId && !workspaceStore.draftNewThread
			? deskTabKey(workspaceStore.activeMachineSlug, workspaceStore.activeThreadId)
			: null
	);
	let org = $derived.by(() => {
		void workspaceStore.sidebarOrgNonce;
		return workspaceStore.readSidebarOrg();
	});
	let statusCtx = $derived<StatusContext>({
		nowMs: workspaceStore.nowMs,
		// The rail's key for a thread, which is written unlike a tab's.
		activeThreadKey:
			activeKey && workspaceStore.activeMachineSlug && workspaceStore.activeThreadId
				? makeThreadKey(workspaceStore.activeMachineSlug, workspaceStore.activeThreadId)
				: undefined,
		pendingApprovals: workspaceStore.allPendingApprovals,
		isThreadResting: (t) => workspaceStore.isThreadCachedResting(t),
		visitedAt: org.visitedAt,
		workingSince: org.workingSince,
		completedUnseenAt: org.completedUnseenAt
	});

	/** A machine that is resting or stopped, in the rail's word for it. */
	function restingWord(m: Machine | undefined): string {
		if (!m) return '';
		if (m.state === 'running') return m.resting?.tier === 'frozen' ? 'frozen' : m.resting?.tier === 'paused' ? 'paused' : '';
		return m.state === 'stopped' || m.state === 'destroyed' ? 'stopped' : '';
	}

	let views = $derived.by((): TabView[] => {
		// With no machine left there is no thread to go to.
		if (workspaceStore.initialized && workspaceStore.machines.length === 0) return [];
		const tabs = deskTabs.tabs;
		const threads = workspaceStore.threads;
		const rows = tabs.map((tab) => {
			const summary = threads.find((t) => t.machine === tab.machine && t.id === tab.threadId);
			const goal = summary ? workspaceStore.goalFor(summary.id) : undefined;
			const lead = Boolean(goal && goal.lead_thread_id === tab.threadId && goal.machine === tab.machine);
			return {
				tab,
				summary,
				title: (lead && goal ? workspaceStore.goalNameOf(goal) : summary?.title) || tab.title || 'Untitled thread'
			};
		});
		const titles = rows.map((r) => r.title);
		return rows.map(({ tab, summary, title: name }, i) => {
			const key = deskTabKey(tab.machine, tab.threadId);
			const status = summary ? resolveThreadStatus(summary, statusCtx) : undefined;
			const shown = key === activeKey && page === null;
			const settledKind = status?.kind === 'unread_done' || status?.kind === 'idle';
			const machine = workspaceStore.machines.find((m) => m.slug === tab.machine);
			const line = summary && summary.status !== 'working' ? (summary.handoff?.line ?? '') : '';
			return {
				tab,
				key,
				title: name,
				label: tabLabel(
					name,
					titles.filter((_, j) => j !== i)
				),
				summary,
				status,
				machine,
				working: status?.kind === 'working',
				waits: status?.kind === 'approval' || status?.kind === 'input',
				unread: status?.kind === 'unread_done',
				failed: Boolean(settledKind && summary?.outcome === 'failed'),
				line: lineRestatesTitle(line, name) ? '' : line,
				resting: restingWord(machine),
				staged: shown ? 0 : deskTabs.staged(tab.machine, tab.threadId),
				shown
			};
		});
	});

	// ---------- Widths: each tab is as wide as its own title ----------

	/** The strip's own type, read once it is on the page. */
	let fontFamily = $state('');
	/** Counts up when a font arrives: the same name then draws other widths. */
	let fontLoads = $state(0);
	let pen: CanvasRenderingContext2D | null = null;
	$effect(() => {
		const el = stripEl;
		// A page with no font loader draws no text either: widths come from the letter count.
		if (!el || typeof document === 'undefined' || !('fonts' in document)) return;
		const family = getComputedStyle(el).fontFamily;
		fontFamily = family;
		const loaded = () => (fontLoads += 1);
		// A page may not have drawn one of the types yet: its face loads now, and counts.
		for (const font of TAB_FONTS) void document.fonts.load(`${font} ${family}`).then(loaded, () => {});
		void document.fonts.ready.then(loaded);
		document.fonts.addEventListener('loadingdone', loaded);
		return () => document.fonts.removeEventListener('loadingdone', loaded);
	});

	let widthOf = $derived.by(() => {
		const family = fontFamily;
		void fontLoads;
		const known: Record<string, number> = {};
		if (family) pen ??= document.createElement('canvas').getContext('2d');
		const measure = (text: string): number => {
			if (!family || !pen) return text.length * 6.6;
			let widest = 0;
			for (const font of TAB_FONTS) {
				pen.font = `${font} ${family}`;
				widest = Math.max(widest, pen.measureText(text).width);
			}
			return widest;
		};
		return (text: string, cap: number): number => {
			const w = (known[text] ??= measure(text));
			return Math.max(TAB_MIN, Math.min(cap, Math.ceil(w) + TAB_PAD + 2));
		};
	});

	let widths = $derived.by(() => {
		const cap = views.length === 1 ? ALONE_MAX : TAB_MAX;
		const out: Record<string, number> = {};
		for (const v of views) out[v.key] = widthOf(v.title, cap);
		return out;
	});

	// The centre's title when no tab carries it: a page, or a thread whose tab is still on its way.
	let loose = $derived(Boolean(title) && !views.some((v) => v.shown));
	let looseWidth = $derived(widthOf(title, views.length === 0 ? ALONE_MAX : TAB_MAX));

	// A dock, a resize or a page hides tabs from the end and moves none.
	let plan = $derived(
		planStrip(
			views.map((v) => widths[v.key]),
			{
				stripW,
				moreW: MORE_W,
				shown: views.findIndex((v) => v.shown),
				pageW: loose ? looseWidth : 0
			}
		)
	);
	let layout = $derived({
		strip: plan.strip.map((i) => views[i]),
		hidden: plan.hidden.map((i) => views[i])
	});
	$effect(() => {
		if (stripW > 0) deskTabs.capacity = plan.capacity;
	});

	let moreRows = $derived.by(() => {
		const q = moreFilter.trim().toLowerCase();
		if (!q) return layout.hidden;
		return layout.hidden.filter(
			(v) =>
				v.title.toLowerCase().includes(q) ||
				v.tab.machine.toLowerCase().includes(q) ||
				v.line.toLowerCase().includes(q)
		);
	});

	$effect(() => {
		if (layout.hidden.length === 0) moreOpen = false;
	});
	$effect(() => {
		if (moreIndex >= moreRows.length) moreIndex = Math.max(0, moreRows.length - 1);
	});

	function clearHover(): void {
		if (hoverTimer) clearTimeout(hoverTimer);
		hoverTimer = null;
		hover = null;
	}

	function onSlotEnter(e: PointerEvent, v: TabView): void {
		if (e.pointerType === 'touch' || deskTabs.dragging || contextMenuStore.isOpen || moreOpen) return;
		const el = e.currentTarget as HTMLElement;
		if (hoverTimer) clearTimeout(hoverTimer);
		hoverTimer = setTimeout(() => {
			hoverTimer = null;
			if (!el.isConnected) return;
			// The card hangs from the header's edge, under the tab.
			const r = el.getBoundingClientRect();
			const bottom = (el.closest('header') ?? el).getBoundingClientRect().bottom - 2;
			hover = { key: v.key, rect: { top: r.top, left: r.left, right: r.right, bottom, height: bottom - r.top } };
		}, HOVER_MS);
	}

	let hoverView = $derived(hover ? views.find((v) => v.key === hover?.key) : undefined);

	function showTab(v: TabView): void {
		closeMore(false);
		clearHover();
		if (!v.shown) deskSession.show(v.tab);
	}

	function openMore(): void {
		clearHover();
		moreFilter = '';
		moreIndex = 0;
		moreFromLeft = (moreEl?.getBoundingClientRect().right ?? POP_W) < POP_W + 8;
		const el = document.activeElement;
		moreReturn = el instanceof HTMLElement && el !== document.body ? el : null;
		moreOpen = true;
	}

	/** Closes the list. `back`: the keyboard returns to where it was (you chose nothing). */
	function closeMore(back: boolean): void {
		if (!moreOpen) return;
		moreOpen = false;
		const el = moreReturn;
		moreReturn = null;
		if (back && el?.isConnected) el.focus({ preventScroll: true });
	}

	function onFilterKeyDown(e: KeyboardEvent): void {
		if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
			e.preventDefault();
			const n = moreRows.length;
			if (n > 0) moreIndex = (moreIndex + (e.key === 'ArrowDown' ? 1 : -1) + n) % n;
			return;
		}
		if (e.key === 'Enter') {
			e.preventDefault();
			const row = moreRows[moreIndex];
			if (row) showTab(row);
			return;
		}
		if (isMenuKey(e) && moreRows[moreIndex]) {
			const row = document.getElementById(`dt-row-${moreIndex}`);
			if (row) openMenuByKey(e, moreRows[moreIndex], row);
		}
	}

	function focusOnMount(node: HTMLInputElement): void {
		node.focus({ preventScroll: true });
	}

	// ---------- The right-click menu: the tab's rows, then the shown thread's own ----------

	/** Reads the tab as it is when the menu opens. */
	function tabMenu(v: TabView): ContextMenuInput[] {
		clearHover();
		const ref: DeskTabRef = { machine: v.tab.machine, threadId: v.tab.threadId };
		const own = v.shown ? (buildTitleMenu?.() ?? []) : [];
		return [
			!v.tab.kept && {
				type: 'item',
				id: 'tab-keep',
				label: 'Keep open',
				run: () => deskTabs.keep(ref.machine, ref.threadId)
			},
			// The thread under a page is the centre's own: it has no place beside itself.
			!v.shown &&
				v.key !== activeKey && {
					type: 'item',
					id: 'tab-split',
					label: 'Open in split',
					icon: 'thread-side',
					run: () => {
						closeMore(false);
						deskSession.openInSplit(ref);
					}
				},
			{
				type: 'item',
				id: 'tab-close',
				label: 'Close tab',
				icon: 'x',
				shortcut: v.shown ? shortcutPrefs.primaryCombo('tab-close') : undefined,
				run: () => deskSession.close(ref)
			},
			own.length > 0 && SEPARATOR,
			...own
		];
	}

	function menuLabel(v: TabView): string {
		return v.shown ? titleMenuLabel : 'Tab actions';
	}

	function isMenuKey(e: KeyboardEvent): boolean {
		return e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey);
	}

	/** A Mac sends no `contextmenu` event for these keys, and a row of the list never has the focus. */
	function openMenuByKey(e: KeyboardEvent, v: TabView, el: HTMLElement): void {
		const box = el.getBoundingClientRect();
		const opened = contextMenuStore.open({
			x: Math.round(box.left + 12),
			y: Math.round(box.bottom - 2),
			entries: tabMenu(v),
			label: menuLabel(v),
			keyboard: true
		});
		if (opened) e.preventDefault();
	}

	function onWindowPointerDown(e: PointerEvent): void {
		clearHover();
		if (!(e.target instanceof Node)) return;
		// The list stays under its own row's menu: closing three tabs is three right-clicks.
		if (contextMenuStore.host?.contains(e.target)) return;
		if (moreOpen && moreEl && !moreEl.contains(e.target)) closeMore(false);
	}

	function onWindowKeyDown(e: KeyboardEvent): void {
		clearHover();
		if (e.key !== 'Escape' || !moreOpen || contextMenuStore.isOpen) return;
		e.preventDefault();
		e.stopImmediatePropagation();
		closeMore(true);
	}

	function onTabKeyDown(e: KeyboardEvent, v: TabView): void {
		if (e.target !== e.currentTarget) return;
		if (isMenuKey(e)) {
			openMenuByKey(e, v, e.currentTarget as HTMLElement);
			return;
		}
		if ((e.key === 'Enter' || e.key === ' ') && !v.shown) {
			e.preventDefault();
			showTab(v);
			return;
		}
		if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
		if (e.altKey || e.metaKey || e.ctrlKey) return;
		const tabs = stripEl ? Array.from(stripEl.querySelectorAll<HTMLElement>('[role="tab"]')) : [];
		const at = tabs.indexOf(e.currentTarget as HTMLElement);
		const next = tabs[at + (e.key === 'ArrowRight' ? 1 : -1)];
		if (next) {
			e.preventDefault();
			next.focus();
		}
	}

	// ---------- Drag: onto another tab to move it, onto the dock to open it in a split ----------

	function onDragStart(e: DragEvent, v: TabView): void {
		if (!e.dataTransfer) return;
		e.dataTransfer.setData(DRAG_TYPE, v.key);
		e.dataTransfer.setData('text/plain', v.title);
		e.dataTransfer.effectAllowed = 'move';
		clearHover();
		deskTabs.dragging = { machine: v.tab.machine, threadId: v.tab.threadId };
	}

	function onDragEnd(): void {
		deskTabs.dragging = null;
		dropBefore = null;
	}

	let promoteOver = $state(false);

	function onDragOver(e: DragEvent, key: string | null): void {
		// The side thread's head, dragged here: it takes the centre and keeps its tab.
		if (e.dataTransfer?.types.includes(SIDE_TYPE)) {
			e.preventDefault();
			e.dataTransfer.dropEffect = 'move';
			promoteOver = true;
			return;
		}
		if (!deskTabs.dragging || !e.dataTransfer?.types.includes(DRAG_TYPE)) return;
		e.preventDefault();
		e.dataTransfer.dropEffect = 'move';
		dropBefore = key ?? '';
	}

	function onDrop(e: DragEvent, before: DeskTabRef | null): void {
		if (e.dataTransfer?.types.includes(SIDE_TYPE)) {
			e.preventDefault();
			e.stopPropagation();
			promoteOver = false;
			const side = workspaceStore.sideThread;
			if (side) {
				deskTabs.enter(side.machine, side.threadId, { keep: true });
				workspaceStore.promoteSideThread();
			}
			return;
		}
		const from = deskTabs.dragging;
		if (!from) return;
		e.preventDefault();
		e.stopPropagation();
		if (!before || before.machine !== from.machine || before.threadId !== from.threadId) {
			deskTabs.move(from, before);
		}
		onDragEnd();
	}
</script>

<svelte:window onpointerdown={onWindowPointerDown} onkeydowncapture={onWindowKeyDown} />

{#snippet state(v: TabView)}
	{#if v.waits}<span class="dt-vh">, needs you</span>{:else if v.working}<span class="dt-vh"
			>, working</span
		>{:else if v.failed}<span class="dt-vh">, last command failed</span>{:else if v.unread}<span
			class="dt-vh">, finished</span
		>{/if}
{/snippet}

<div
	class="dt-strip"
	role="tablist"
	aria-label="Open threads"
	tabindex="-1"
	data-testid="desk-tabs"
	class:is-promote={promoteOver}
	bind:this={stripEl}
	bind:clientWidth={stripW}
	ondragover={(e) => onDragOver(e, null)}
	ondragleave={() => (promoteOver = false)}
	ondrop={(e) => onDrop(e, null)}
>
	{#each layout.strip as v, i (v.key)}
		<!-- A tab holds controls of its own (its count, its cross), so it is no button. -->
		<div
			class="dt-tab"
			class:is-shown={v.shown}
			class:is-unfocused={v.shown && unfocused}
			class:is-italic={!v.tab.kept}
			class:is-unread={v.unread && !v.shown}
			class:is-drop={dropBefore === v.key}
			class:has-count={v.staged > 0}
			style:width="{widths[v.key]}px"
			style:--dt-w="{widths[v.key]}px"
			role="tab"
			aria-selected={v.shown}
			tabindex={v.shown || (i === 0 && loose) ? 0 : -1}
			draggable="true"
			data-testid={v.shown ? 'desk-tab-shown' : 'desk-tab'}
			data-tab-key={v.key}
			data-working={v.working}
			data-kept={v.tab.kept}
			onclick={() => showTab(v)}
			ondblclick={() => deskTabs.keep(v.tab.machine, v.tab.threadId)}
			use:contextMenuTarget={{ label: menuLabel(v), build: () => tabMenu(v) }}
			onkeydown={(e) => onTabKeyDown(e, v)}
			onpointerenter={(e) => onSlotEnter(e, v)}
			onpointerleave={clearHover}
			onauxclick={(e) => {
				if (e.button === 1) {
					e.preventDefault();
					deskSession.close(v.tab);
				}
			}}
			ondragstart={(e) => onDragStart(e, v)}
			ondragend={onDragEnd}
			ondragover={(e) => {
				e.stopPropagation();
				onDragOver(e, v.key);
			}}
			ondrop={(e) => onDrop(e, v.tab)}
		>
			{#if v.shown}
				<span class="dt-inner">{@render inner()}</span>
			{:else}
				<span class="dt-label">
					<span class="dt-head">{v.label.head}</span>{#if v.label.tail}<span class="dt-tail"
							>{v.label.tail}</span
						>{/if}
				</span>
			{/if}
			{@render state(v)}
			{#if v.working}
				<span class="dt-aux" aria-hidden="true"><WorkMark thread size={11} /></span>
			{:else if v.resting && v.machine}
				<span class="dt-aux" title={`${v.tab.machine} is ${v.resting}`}>
					<MachineStatusGlyph machine={v.machine} snowflakeSize={11} />
					<span class="dt-vh">, {v.tab.machine} is {v.resting}</span>
				</span>
			{/if}
			{#if v.staged > 0}
				<button
					type="button"
					class="dt-count ws-interactive ws-tabular"
					aria-label={`Open ${v.staged} from the agent in ${v.title}`}
					title={`${v.staged} from the agent`}
					data-testid="desk-tab-staged"
					onclick={(e) => {
						e.stopPropagation();
						clearHover();
						deskSession.showBench(v.tab);
					}}
				>
					{v.staged > 9 ? '9+' : v.staged}
				</button>
			{/if}
			<button
				type="button"
				class="dt-x ws-interactive"
				aria-label={`Close ${v.title}`}
				title={v.shown && closeKeys ? `Close (${closeKeys})` : 'Close'}
				tabindex="-1"
				data-testid="desk-tab-close"
				onclick={(e) => {
					e.stopPropagation();
					clearHover();
					deskSession.close(v.tab);
				}}
			>
				<Icons name="x" size={11} />
			</button>
		</div>
	{/each}

	{#if loose && page !== null}
		<!-- A page keeps no tab: its heading stands where the next one would, and joins its page. -->
		<div class="dt-tab is-shown is-page" style:width="{looseWidth}px" data-testid="desk-page-title">
			<span class="dt-inner">{@render inner()}</span>
		</div>
	{:else if loose}
		<div
			class="dt-tab is-shown"
			class:is-unfocused={unfocused}
			style:width="{looseWidth}px"
			style:--dt-w="{looseWidth}px"
			role="tab"
			aria-selected="true"
			tabindex="0"
			data-testid="desk-tab-shown"
			use:contextMenuTarget={{ label: titleMenuLabel, build: () => buildTitleMenu?.() }}
		>
			<span class="dt-inner">{@render inner()}</span>
		</div>
	{/if}

	{#if layout.hidden.length > 0}
		<div class="dt-more-wrap" bind:this={moreEl}>
			<button
				type="button"
				class="dt-more ws-interactive ws-tabular"
				class:is-on={moreOpen}
				aria-haspopup="dialog"
				aria-expanded={moreOpen}
				aria-label={`${layout.hidden.length} more open ${layout.hidden.length === 1 ? 'thread' : 'threads'}`}
				data-testid="desk-tabs-more"
				onmousedown={(e) => e.preventDefault()}
				onclick={() => (moreOpen ? closeMore(true) : openMore())}
			>
				+{layout.hidden.length}
			</button>
			{#if moreOpen}
				<div class="dt-pop" class:is-from-left={moreFromLeft} role="dialog" aria-label="Open threads" data-testid="desk-tabs-more-list">
					<input
						type="text"
						class="dt-filter"
						role="combobox"
						aria-expanded="true"
						aria-controls="desk-tabs-more-rows"
						aria-activedescendant={moreRows[moreIndex] ? `dt-row-${moreIndex}` : undefined}
						aria-label="Filter open threads"
						placeholder="Filter"
						autocomplete="off"
						spellcheck="false"
						data-testid="desk-tabs-filter"
						use:focusOnMount
						bind:value={moreFilter}
						oninput={() => (moreIndex = 0)}
						onkeydown={onFilterKeyDown}
					/>
					<div class="dt-pop-list ws-scroll" role="listbox" id="desk-tabs-more-rows">
						{#each moreRows as v, i (v.key)}
							<!-- svelte-ignore a11y_click_events_have_key_events -->
							<div
								id={`dt-row-${i}`}
								role="option"
								tabindex="-1"
								aria-selected={i === moreIndex}
								class="dt-row"
								class:is-active={i === moreIndex}
								class:is-italic={!v.tab.kept}
								class:is-unread={v.unread}
								data-testid="desk-tabs-more-row"
								onclick={() => showTab(v)}
								onpointermove={() => (moreIndex = i)}
								use:contextMenuTarget={{ label: menuLabel(v), build: () => tabMenu(v) }}
								onauxclick={(e) => {
									if (e.button === 1) {
										e.preventDefault();
										deskSession.close(v.tab);
									}
								}}
							>
								<span class="dt-row-text">
									<span class="dt-row-title">{v.title}{@render state(v)}</span>
									{#if v.line || v.failed}
										<span class="dt-row-line">
											{v.failed ? 'Last command failed' : ''}{v.failed && v.line ? ' · ' : ''}{v.line}
										</span>
									{/if}
								</span>
								{#if v.working}
									<span class="dt-row-aux" aria-hidden="true"><WorkMark thread size={11} /></span>
								{/if}
								{#if v.tab.machine !== workspaceStore.activeMachineSlug}
									<span class="dt-row-machine ws-mono">{v.tab.machine}</span>
								{/if}
								{#if v.staged > 0}
									<span class="dt-count ws-tabular" title={`${v.staged} from the agent`}>
										{v.staged > 9 ? '9+' : v.staged}
									</span>
								{/if}
							</div>
						{/each}
					</div>
				</div>
			{/if}
		</div>
	{/if}
</div>

{#if hoverView && hover && !contextMenuStore.isOpen && !moreOpen}
	<ThreadHoverCard
		thread={hoverView.summary ?? null}
		machine={hoverView.machine}
		status={hoverView.status}
		anchorRect={hover.rect}
		placement="below"
	/>
{/if}

<style>
	.dt-strip {
		display: flex;
		align-items: flex-end;
		align-self: stretch;
		flex: 1 1 auto;
		min-width: 0;
		outline: none;
	}
	/* The side thread, held over the strip: it lands here. */
	.dt-strip.is-promote {
		border-radius: var(--ws-radius-btn-md, 7px);
		box-shadow: inset 0 0 0 1px var(--ws-border-strong);
	}

	/* Every tab stands on the track's bottom edge and has the room of an edge, drawn or not, so
	   no title moves when its tab is shown. Titles sit 2px above the middle, near the line of
	   the header's buttons. */
	.dt-tab {
		position: relative;
		display: flex;
		align-items: center;
		gap: 6px;
		flex: 0 1 auto;
		min-width: 0;
		height: 39px;
		box-sizing: border-box;
		padding: 0 11px 4px;
		border: 1px solid transparent;
		border-bottom: 0;
		border-radius: 8px 8px 0 0;
		color: var(--ws-ink-3);
		font-size: 12.5px;
		font-weight: 400;
		line-height: 18px;
		white-space: nowrap;
		cursor: pointer;
		outline: none;
		transition:
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	/* The shown one reaches 1px further, over the header's rule: its fill runs into the canvas. */
	.dt-tab.is-shown {
		z-index: 1;
		height: 40px;
		margin-bottom: -1px;
		padding-bottom: 5px;
		border-color: var(--ws-hairline);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-weight: 500;
		cursor: default;
		transition: none;
	}
	/* Its edge turns out into the header's rule at both feet: a quarter ring of the hairline,
	   with the canvas under it and the track inside it. */
	.dt-tab.is-shown::after {
		--foot: 7px;
		--line: transparent calc(var(--foot) - 1.25px), var(--ws-hairline) calc(var(--foot) - 0.75px),
			var(--ws-hairline) calc(var(--foot) - 0.25px), transparent calc(var(--foot) + 0.25px);
		--sheet: transparent calc(var(--foot) - 1.25px), var(--ws-canvas-bg) calc(var(--foot) - 0.75px);
		content: '';
		position: absolute;
		right: calc(-1 * var(--foot));
		bottom: 0;
		left: calc(-1 * var(--foot));
		height: var(--foot);
		background:
			radial-gradient(circle at 0 0, var(--line)) left / var(--foot) 100%,
			radial-gradient(circle at 0 0, var(--sheet)) left / var(--foot) 100%,
			radial-gradient(circle at 100% 0, var(--line)) right / var(--foot) 100%,
			radial-gradient(circle at 100% 0, var(--sheet)) right / var(--foot) 100%;
		background-repeat: no-repeat;
		pointer-events: none;
	}
	/* A short rule between two resting tabs. The shown tab and the one under the pointer have an
	   edge of their own. */
	.dt-tab:not(.is-shown):has(+ .dt-tab:not(.is-shown))::after {
		content: '';
		position: absolute;
		top: 9px;
		right: -1px;
		width: 1px;
		height: 16px;
		background: var(--ws-border-strong);
	}
	.dt-tab.is-shown.is-unfocused {
		color: var(--ws-ink-2);
	}
	/* A turn that finished while you were elsewhere: one step up in ink, and no dot. */
	.dt-tab.is-unread {
		color: var(--ws-ink-2);
		font-weight: 500;
	}
	/* The keyboard's ring stands inside the tab, clear of the foot it shares with the canvas. */
	.dt-tab:focus-visible::before {
		content: '';
		position: absolute;
		top: 4px;
		right: 4px;
		left: 4px;
		height: 26px;
		border-radius: var(--ws-radius-sm);
		box-shadow: var(--ws-focus-ring);
		pointer-events: none;
	}
	/* Under the pointer a tab steps up one ink, on a soft fill that stands on the header's rule. */
	@media (hover: hover) and (pointer: fine) {
		.dt-tab:not(.is-shown):hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink-2);
		}
		.dt-tab:not(.is-shown):hover:has(+ .dt-tab)::after,
		.dt-tab:not(.is-shown):has(+ .dt-tab:hover)::after {
			content: none;
		}
	}

	.dt-inner {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: 1 1 auto;
		min-width: 0;
	}
	/* While you rename, a narrow tab widens over its neighbours and none of them moves. */
	.dt-tab.is-shown:has(:global(.header-rename-input)) {
		z-index: 2;
		flex-shrink: 0;
		min-width: 300px;
		margin-right: min(0px, calc(var(--dt-w) - 300px));
	}
	.dt-tab:has(:global(.header-rename-input)) .dt-x {
		display: none;
	}
	.dt-tab.is-italic .dt-inner :global(.thread-title),
	.dt-tab.is-italic .dt-label,
	.dt-row.is-italic .dt-row-title {
		font-style: italic;
	}
	/* The slant is drawn from the upright face and prints heavier: the shown one gives a little back. */
	.dt-tab.is-italic.is-shown {
		font-weight: 450;
	}

	/* The head gives way; the tail (a number, the word that differs) stays whole. */
	.dt-label {
		display: inline-flex;
		align-items: baseline;
		flex: 1 1 auto;
		min-width: 0;
	}
	.dt-head {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.dt-tail {
		flex: none;
		padding-left: 0.28em;
	}

	/* Where a dragged tab lands: a rule on the leading edge. */
	.dt-tab.is-drop {
		z-index: 2;
	}
	.dt-tab.is-drop::before {
		content: '';
		position: absolute;
		top: 7px;
		bottom: 10px;
		left: -2px;
		width: 2px;
		border-radius: 1px;
		background: var(--ws-ink-2);
	}

	/* A turn at work, or a machine at rest: one small mark after the words. */
	.dt-aux {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 12px;
		height: 12px;
		color: var(--ws-ink-3);
		transition: opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}

	/* What an agent put beside the thread and you have not opened. A click opens the first. */
	.dt-count {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		min-width: 15px;
		height: 15px;
		box-sizing: border-box;
		padding: 0 4px;
		border: 0;
		border-radius: 999px;
		background: var(--ws-badge-count-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 10px;
		font-style: normal;
		font-weight: 600;
		line-height: 1;
	}
	button.dt-count {
		cursor: pointer;
	}
	button.dt-count:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		button.dt-count:hover {
			background: var(--ws-invert-bg);
			color: var(--ws-invert-ink);
		}
	}
	/* A count is a button: it keeps clear of the cross at all times. */
	.dt-tab.has-count {
		padding-right: 23px;
	}

	/* The cross fades in with the pointer or the keyboard, over the end of the tab. Words that
	   reach it fade under it; shorter ones are left alone. No letter moves. */
	.dt-x {
		position: absolute;
		top: 8px;
		right: 4px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 18px;
		height: 18px;
		padding: 0;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		opacity: 0;
		pointer-events: none;
		transition: opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.dt-x:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.dt-tab:focus-visible .dt-x,
	.dt-x:focus-visible {
		opacity: 1;
		pointer-events: auto;
	}
	.dt-tab:focus-visible .dt-aux,
	.dt-tab:has(.dt-x:focus-visible) .dt-aux {
		opacity: 0;
	}
	.dt-tab:has(.dt-x):not(.has-count):focus-visible :is(.dt-label, .dt-inner),
	.dt-tab:has(.dt-x):not(.has-count):has(.dt-x:focus-visible) :is(.dt-label, .dt-inner) {
		mask-image: linear-gradient(to right, black calc(100% - 32px), transparent calc(100% - 14px));
	}
	@media (hover: hover) and (pointer: fine) {
		.dt-tab:hover .dt-x {
			opacity: 1;
			pointer-events: auto;
		}
		.dt-tab:hover .dt-aux {
			opacity: 0;
		}
		.dt-tab:has(.dt-x):not(.has-count):not(:has(:global(.header-rename-input))):hover :is(.dt-label, .dt-inner) {
			mask-image: linear-gradient(to right, black calc(100% - 32px), transparent calc(100% - 14px));
		}
		.dt-x:hover {
			background: var(--hk-hover);
			color: var(--ws-ink);
		}
	}

	.dt-vh {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.dt-more-wrap {
		position: relative;
		display: flex;
		align-items: center;
		flex: none;
		height: 39px;
		padding: 0 0 3px 6px;
		box-sizing: border-box;
	}
	.dt-more {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 30px;
		height: 24px;
		box-sizing: border-box;
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}
	.dt-more.is-on {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.dt-more:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.dt-more:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.dt-pop {
		position: absolute;
		top: calc(100% + 5px);
		right: 0;
		z-index: 60;
		display: flex;
		flex-direction: column;
		width: 440px;
		max-width: min(440px, 86vw);
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
	}
	.dt-pop.is-from-left {
		right: auto;
		left: 0;
	}
	.dt-filter {
		height: 28px;
		margin: 2px 2px 4px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-field);
		color: var(--ws-ink);
		font: inherit;
		font-size: 12.5px;
		outline: none;
	}
	/* The caret says where you type. The blue ring is the composer's. */
	.dt-filter:focus {
		border-color: var(--ws-border-strong);
		box-shadow: none;
	}
	.dt-pop-list {
		display: flex;
		flex-direction: column;
		max-height: min(460px, 62vh);
		overflow-y: auto;
	}
	/* A row has the room a tab lacks: the whole title, and the thread's line when it says more. */
	.dt-row {
		display: flex;
		align-items: flex-start;
		gap: 8px;
		flex: none;
		box-sizing: border-box;
		padding: 6px 8px;
		border-radius: var(--ws-radius-sm);
		color: var(--ws-ink-2);
		font-size: 12.5px;
		line-height: 18px;
		cursor: pointer;
	}
	.dt-row.is-active {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}
	.dt-row.is-unread .dt-row-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.dt-row-text {
		display: flex;
		flex-direction: column;
		gap: 1px;
		flex: 1 1 auto;
		min-width: 0;
	}
	.dt-row-title {
		overflow-wrap: anywhere;
		display: -webkit-box;
		line-clamp: 2;
		-webkit-line-clamp: 2;
		-webkit-box-orient: vertical;
		overflow: hidden;
	}
	.dt-row-line {
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm, 12px);
		font-weight: 400;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.dt-row-aux {
		display: inline-flex;
		align-items: center;
		flex: none;
		height: 18px;
		color: var(--ws-ink-3);
	}
	.dt-row-machine {
		flex: none;
		max-width: 120px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-size: 11px;
		font-weight: 400;
	}
	.dt-row .dt-count {
		margin-top: 1.5px;
	}
</style>
