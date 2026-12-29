<!--
  The Workspace context menu, mounted once in WorkspaceShell.svelte. Surfaces
  name their rows with `use:contextMenuTarget` (contextMenu.svelte.ts); this
  component listens for the right-click, draws the menu and runs the row.

  Each level is a popover in the browser's top layer, so no pane, rail or
  splitter with `overflow: hidden` can cut it.

  Keys: arrows move, Right opens a submenu and Left closes it, Home and End
  jump, Enter or Space chooses, a letter finds the next row that starts with
  it, Escape closes and gives the focus back. Shift with a right-click opens
  the browser's own menu.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { contextMenuStore, type ContextMenuEntry } from '$lib/workspace/contextMenu.svelte';
	import {
		isAimingAtSubmenu,
		placeContextMenu,
		placeSubmenu,
		type Point
	} from '$lib/workspace/contextMenuPosition';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons from './Icons.svelte';

	interface Level {
		key: number;
		entries: readonly ContextMenuEntry[];
		/** The row of the level before this one that opened it. -1 for the first level. */
		parent: number;
		/** The highlighted row. -1 for none. */
		active: number;
		left: number;
		top: number;
		maxHeight: number;
		maxWidth: number;
		origin: string;
		side: 'left' | 'right';
		placed: boolean;
	}

	/** A pointer resting on a submenu row opens it after this long. */
	const OPEN_DELAY_MS = 110;
	/** A pointer on its way to a submenu may cross other rows for this long before one of them takes over. */
	const AIM_GRACE_MS = 280;
	const TYPEAHEAD_RESET_MS = 600;
	/** A scroll counts as the user's for this long after a wheel or a touch. */
	const SCROLL_INTENT_MS = 400;

	let menu = $derived(contextMenuStore.state);
	let levels = $state.raw<Level[]>([]);
	let levelEls: HTMLElement[] = [];
	let nextKey = 0;
	/** The level the keys act on. */
	let keyDepth = 0;
	let lastPointer: Point | null = null;
	let openTimer: ReturnType<typeof setTimeout> | null = null;
	let graceTimer: ReturnType<typeof setTimeout> | null = null;
	let typed = '';
	let typedAt = 0;
	let scrollIntentAt = 0;

	function clearTimers(): void {
		if (openTimer !== null) clearTimeout(openTimer);
		if (graceTimer !== null) clearTimeout(graceTimer);
		openTimer = null;
		graceTimer = null;
	}

	function canChoose(entry: ContextMenuEntry | undefined): boolean {
		return Boolean(entry && (entry.type === 'item' || entry.type === 'submenu') && !entry.disabled);
	}

	function choosable(entries: readonly ContextMenuEntry[]): number[] {
		const out: number[] = [];
		entries.forEach((entry, i) => {
			if (canChoose(entry)) out.push(i);
		});
		return out;
	}

	function newLevel(entries: readonly ContextMenuEntry[], parent: number, active: number): Level {
		nextKey += 1;
		return {
			key: nextKey,
			entries,
			parent,
			active,
			left: 0,
			top: 0,
			maxHeight: 0,
			maxWidth: 0,
			origin: 'left top',
			side: 'right',
			placed: false
		};
	}

	function patch(depth: number, change: Partial<Level>): void {
		levels = levels.map((level, i) => (i === depth ? { ...level, ...change } : level));
	}

	/**
	 * Closes the submenus from `depth` on. The focus leaves them first: a focused
	 * row must not be the one that goes.
	 */
	function trim(list: Level[], depth: number): Level[] {
		if (list.length <= depth) return list;
		const active = document.activeElement;
		if (active && levelEls.slice(depth).some((el) => el?.contains(active))) {
			levelEls[depth - 1]?.focus({ preventScroll: true });
		}
		return list.slice(0, depth);
	}

	function inside(target: EventTarget | null): boolean {
		return target instanceof Node && levelEls.some((el) => el?.contains(target));
	}

	// A new menu, or none.
	$effect(() => {
		const current = menu;
		untrack(() => {
			clearTimers();
			lastPointer = null;
			typed = '';
			keyDepth = 0;
			levels = current
				? [newLevel(current.entries, -1, current.keyboard ? (choosable(current.entries)[0] ?? -1) : -1)]
				: [];
		});
	});

	// Another thread, another machine, the goals page: the menu belonged to what was there.
	$effect(() => {
		void workspaceStore.activeThreadId;
		void workspaceStore.activeMachineSlug;
		void workspaceStore.draftNewThread;
		void workspaceStore.goalListOpen;
		untrack(() => contextMenuStore.close('navigate'));
	});

	// The one listener every surface shares. Capture: the innermost registered surface answers
	// before any handler on the way.
	$effect(() => {
		const onContextMenu = (e: MouseEvent) => {
			contextMenuStore.handleEvent(e);
		};
		window.addEventListener('contextmenu', onContextMenu, true);
		contextMenuStore.host = { contains: (node) => inside(node) };
		return () => {
			window.removeEventListener('contextmenu', onContextMenu, true);
			contextMenuStore.close('dismiss');
			contextMenuStore.host = null;
		};
	});

	function syncFocus(scroll: boolean): void {
		const level = levels[keyDepth];
		const el = levelEls[keyDepth];
		if (!level || !el) return;
		const row =
			level.active >= 0 ? el.querySelector<HTMLElement>(`[data-index="${level.active}"]`) : null;
		(row ?? el).focus({ preventScroll: true });
		if (scroll) row?.scrollIntoView?.({ block: 'nearest' });
	}

	function place(node: HTMLElement, depth: number): void {
		const level = levels[depth];
		if (!level) return;
		const size = { width: node.offsetWidth, height: node.offsetHeight };
		const viewport = { width: window.innerWidth, height: window.innerHeight };
		if (depth === 0) {
			if (!menu) return;
			const at = placeContextMenu({ x: menu.x, y: menu.y }, size, viewport);
			patch(depth, {
				left: at.left,
				top: at.top,
				maxHeight: at.maxHeight,
				maxWidth: at.maxWidth,
				origin: `${at.flipX ? 'right' : 'left'} ${at.flipY ? 'bottom' : 'top'}`,
				placed: true
			});
		} else {
			const parentEl = levelEls[depth - 1];
			const row = parentEl?.querySelector<HTMLElement>(`[data-index="${level.parent}"]`);
			if (!parentEl || !row) return;
			const menuBox = parentEl.getBoundingClientRect();
			const rowBox = row.getBoundingClientRect();
			// The row's band, as wide as its menu: the submenu stands beside the menu, level with the row.
			const at = placeSubmenu(
				{ left: menuBox.left, right: menuBox.right, top: rowBox.top, bottom: rowBox.bottom },
				size,
				viewport,
				{ prefer: levels[depth - 1]?.side }
			);
			patch(depth, {
				left: at.left,
				top: at.top,
				maxHeight: at.maxHeight,
				maxWidth: at.maxWidth,
				origin: `${at.side === 'right' ? 'left' : 'right'} top`,
				side: at.side,
				placed: true
			});
		}
		void tick().then(() => {
			if (depth === keyDepth) syncFocus(true);
		});
	}

	function surface(node: HTMLElement, depth: number): { destroy: () => void } {
		levelEls[depth] = node;
		try {
			node.showPopover?.();
		} catch {
			// Without the top layer the menu is a fixed element over the shell.
		}
		place(node, depth);
		return {
			destroy: () => {
				if (levelEls[depth] === node) levelEls.splice(depth);
			}
		};
	}

	function setActive(depth: number, index: number, via: 'key' | 'pointer'): void {
		clearTimers();
		const level = levels[depth];
		if (!level) return;
		let next = levels;
		if (next.length > depth + 1 && next[depth + 1].parent !== index) next = trim(next, depth + 1);
		levels = next.map((l, i) => (i === depth ? { ...l, active: index } : l));
		keyDepth = depth;
		const entry = level.entries[index];
		if (via === 'pointer' && entry?.type === 'submenu' && canChoose(entry) && levels.length === depth + 1) {
			openTimer = setTimeout(() => openSubmenu(depth, index, false), OPEN_DELAY_MS);
		}
		void tick().then(() => syncFocus(via === 'key'));
	}

	function openSubmenu(depth: number, index: number, takeKeys: boolean): void {
		const level = levels[depth];
		const entry = level?.entries[index];
		if (!level || !entry || entry.type !== 'submenu' || entry.disabled) return;
		clearTimers();
		const open = levels[depth + 1];
		const first = takeKeys ? (choosable(entry.items)[0] ?? -1) : -1;
		if (open && open.parent === index) {
			if (!takeKeys) return;
			keyDepth = depth + 1;
			patch(depth + 1, { active: first });
			void tick().then(() => syncFocus(true));
			return;
		}
		levels = [
			...trim(levels, depth + 1).map((l, i) => (i === depth ? { ...l, active: index } : l)),
			newLevel(entry.items, index, first)
		];
		if (takeKeys) keyDepth = depth + 1;
	}

	function closeSubmenu(): void {
		if (keyDepth === 0) return;
		clearTimers();
		levels = trim(levels, keyDepth);
		keyDepth -= 1;
		void tick().then(() => syncFocus(true));
	}

	function step(delta: 1 | -1): void {
		const level = levels[keyDepth];
		if (!level) return;
		const order = choosable(level.entries);
		if (order.length === 0) return;
		const at = order.indexOf(level.active);
		const next =
			at === -1
				? order[delta > 0 ? 0 : order.length - 1]
				: order[(at + delta + order.length) % order.length];
		setActive(keyDepth, next, 'key');
	}

	function jump(to: 'first' | 'last'): void {
		const level = levels[keyDepth];
		if (!level) return;
		const order = choosable(level.entries);
		if (order.length === 0) return;
		setActive(keyDepth, to === 'first' ? order[0] : order[order.length - 1], 'key');
	}

	function choose(): void {
		const level = levels[keyDepth];
		const entry = level?.entries[level.active];
		if (!level || !entry || !canChoose(entry)) return;
		if (entry.type === 'item') contextMenuStore.activate(entry);
		else if (entry.type === 'submenu') openSubmenu(keyDepth, level.active, true);
	}

	function typeahead(char: string): void {
		const level = levels[keyDepth];
		if (!level) return;
		const now = Date.now();
		if (now - typedAt > TYPEAHEAD_RESET_MS) typed = '';
		typedAt = now;
		typed += char.toLowerCase();
		const order = choosable(level.entries);
		if (order.length === 0) return;
		// The same letter again steps through the rows that start with it.
		const repeat = typed.split('').every((c) => c === typed[0]);
		const query = repeat ? typed[0] : typed;
		const at = order.indexOf(level.active);
		const from = repeat ? at + 1 : Math.max(at, 0);
		for (let k = 0; k < order.length; k += 1) {
			const index = order[(from + k) % order.length];
			const entry = level.entries[index];
			if ('label' in entry && entry.label.toLowerCase().startsWith(query)) {
				setActive(keyDepth, index, 'key');
				return;
			}
		}
	}

	function onKeyDown(e: KeyboardEvent): void {
		if (e.isComposing) return;
		// A chord is for the app behind the menu: close and let it through.
		if (e.ctrlKey || e.metaKey || e.altKey) {
			if (!['Control', 'Meta', 'Alt', 'Shift'].includes(e.key)) contextMenuStore.close('dismiss');
			return;
		}
		let handled = true;
		const level = levels[keyDepth];
		const active = level?.entries[level.active];
		if (e.key === 'Escape' || e.key === 'Tab') contextMenuStore.close('escape');
		else if (e.key === 'ArrowDown') step(1);
		else if (e.key === 'ArrowUp') step(-1);
		else if (e.key === 'Home' || e.key === 'PageUp') jump('first');
		else if (e.key === 'End' || e.key === 'PageDown') jump('last');
		else if (e.key === 'ArrowRight') {
			if (level && active?.type === 'submenu') openSubmenu(keyDepth, level.active, true);
		} else if (e.key === 'ArrowLeft') closeSubmenu();
		else if (e.key === 'Enter') choose();
		else if (e.key === ' ') {
			if (typed && Date.now() - typedAt <= TYPEAHEAD_RESET_MS) typeahead(' ');
			else choose();
		} else if (e.key.length === 1) typeahead(e.key);
		else handled = e.key !== 'Shift';
		if (handled) e.preventDefault();
		// The menu has the keyboard: no key reaches the terminal, the composer or a shortcut.
		e.stopImmediatePropagation();
	}

	function rowIndex(target: EventTarget | null): number {
		const row = target instanceof Element ? target.closest<HTMLElement>('[data-index]') : null;
		return row ? Number(row.dataset.index) : -1;
	}

	function onPointerMove(e: PointerEvent, depth: number): void {
		if (e.pointerType === 'touch') return;
		const here = { x: e.clientX, y: e.clientY };
		const prev = lastPointer;
		lastPointer = here;
		// The menu moved under a still pointer: not a hover.
		if (prev && prev.x === here.x && prev.y === here.y) return;
		const level = levels[depth];
		if (!level) return;
		let index = rowIndex(e.target);
		if (index >= 0 && !canChoose(level.entries[index])) index = -1;
		if (level.active === index) {
			if (graceTimer !== null) clearTimeout(graceTimer);
			graceTimer = null;
			keyDepth = depth;
			return;
		}
		const child = levels[depth + 1];
		const childEl = levelEls[depth + 1];
		if (
			prev &&
			child &&
			childEl &&
			child.parent === level.active &&
			isAimingAtSubmenu(prev, here, childEl.getBoundingClientRect())
		) {
			if (graceTimer !== null) clearTimeout(graceTimer);
			graceTimer = setTimeout(() => setActive(depth, index, 'pointer'), AIM_GRACE_MS);
			return;
		}
		setActive(depth, index, 'pointer');
	}

	function onPointerLeave(e: PointerEvent, depth: number): void {
		if (e.pointerType === 'touch') return;
		clearTimers();
		const level = levels[depth];
		if (!level || level.active === -1) return;
		// The row that holds a submenu open stays lit while the pointer is in it.
		if (levels[depth + 1]?.parent === level.active) return;
		patch(depth, { active: -1 });
		void tick().then(() => syncFocus(false));
	}

	function onClick(e: MouseEvent, depth: number): void {
		const index = rowIndex(e.target);
		const entry = levels[depth]?.entries[index];
		if (!entry || !canChoose(entry)) return;
		if (entry.type === 'item') contextMenuStore.activate(entry);
		else if (entry.type === 'submenu') openSubmenu(depth, index, e.detail === 0);
	}

	function onLevelScroll(depth: number): void {
		// The rows moved: a submenu beside them no longer lines up.
		if (levels.length > depth + 1) {
			clearTimers();
			levels = trim(levels, depth + 1);
			keyDepth = Math.min(keyDepth, depth);
		}
	}

	// While a menu is open: every way it closes without a choice.
	$effect(() => {
		if (!menu) return;
		const onPointerDown = (e: PointerEvent) => {
			if (!inside(e.target)) contextMenuStore.close('outside');
		};
		const onScrollIntent = (e: Event) => {
			if (!inside(e.target)) scrollIntentAt = performance.now();
		};
		// The user's own scroll closes the menu. A thread that scrolls itself while an agent writes does not.
		const onScroll = (e: Event) => {
			if (inside(e.target)) return;
			if (performance.now() - scrollIntentAt <= SCROLL_INTENT_MS) contextMenuStore.close('scroll');
		};
		const onResize = () => contextMenuStore.close('resize');
		const onBlur = () => contextMenuStore.close('blur');
		const onVisibility = () => {
			if (document.visibilityState === 'hidden') contextMenuStore.close('blur');
		};
		// The store's own listener hands the keys over: it is ahead of every component's (contextMenu.svelte.ts).
		contextMenuStore.keys = onKeyDown;
		window.addEventListener('pointerdown', onPointerDown, true);
		window.addEventListener('wheel', onScrollIntent, { capture: true, passive: true });
		window.addEventListener('touchmove', onScrollIntent, { capture: true, passive: true });
		window.addEventListener('scroll', onScroll, true);
		window.addEventListener('resize', onResize);
		window.addEventListener('blur', onBlur);
		document.addEventListener('visibilitychange', onVisibility);
		return () => {
			contextMenuStore.keys = null;
			window.removeEventListener('pointerdown', onPointerDown, true);
			window.removeEventListener('wheel', onScrollIntent, true);
			window.removeEventListener('touchmove', onScrollIntent, true);
			window.removeEventListener('scroll', onScroll, true);
			window.removeEventListener('resize', onResize);
			window.removeEventListener('blur', onBlur);
			document.removeEventListener('visibilitychange', onVisibility);
			clearTimers();
		};
	});
</script>

{#each levels as level, depth (level.key)}
	{@const lead = level.entries.some(
		(e) =>
			(e.type === 'item' && (e.icon !== undefined || e.checked !== undefined)) ||
			(e.type === 'submenu' && e.icon !== undefined)
	)}
	{@const parentEntry = depth > 0 ? levels[depth - 1]?.entries[level.parent] : undefined}
	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<div
		class="ws-ctx"
		class:is-placed={level.placed}
		popover="manual"
		role="menu"
		tabindex="-1"
		aria-orientation="vertical"
		aria-label={depth === 0
			? menu?.label
			: parentEntry && 'label' in parentEntry
				? parentEntry.label
				: undefined}
		data-ws-ctx={depth}
		data-testid={depth === 0 ? 'ws-context-menu' : 'ws-context-submenu'}
		style:left="{level.left}px"
		style:top="{level.top}px"
		style:max-height={level.placed ? `${level.maxHeight}px` : undefined}
		style:max-width={level.placed ? `min(276px, ${level.maxWidth}px)` : undefined}
		style:transform-origin={level.origin}
		use:surface={depth}
		onpointermove={(e) => onPointerMove(e, depth)}
		onpointerleave={(e) => onPointerLeave(e, depth)}
		onmousedown={(e) => e.preventDefault()}
		onclick={(e) => onClick(e, depth)}
		onscroll={() => onLevelScroll(depth)}
	>
		{#each level.entries as entry, index (index)}
			{#if entry.type === 'separator'}
				<div class="ws-ctx-sep" role="separator"></div>
			{:else if entry.type === 'header'}
				<div class="ws-ctx-head" title={entry.label}>{entry.label}</div>
			{:else}
				{@const checkable = entry.type === 'item' && entry.checked !== undefined}
				{@const holdsOpen = entry.type === 'submenu' && levels[depth + 1]?.parent === index}
				<button
					type="button"
					class="ws-ctx-row"
					class:is-active={level.active === index}
					class:is-open={holdsOpen}
					class:is-danger={entry.type === 'item' && entry.danger}
					role={checkable ? 'menuitemcheckbox' : 'menuitem'}
					aria-checked={entry.type === 'item' && checkable ? entry.checked : undefined}
					aria-disabled={entry.disabled ? 'true' : undefined}
					aria-haspopup={entry.type === 'submenu' ? 'menu' : undefined}
					aria-expanded={entry.type === 'submenu' ? holdsOpen : undefined}
					tabindex={level.active === index ? 0 : -1}
					data-index={index}
					data-testid={entry.id ? `ctx-${entry.id}` : undefined}
				>
					{#if lead}
						<span class="ws-ctx-lead">
							{#if entry.type === 'item' && checkable}
								{#if entry.checked}<Icons name="check" size={14} />{/if}
							{:else if entry.icon}
								<Icons name={entry.icon} size={14} />
							{/if}
						</span>
					{/if}
					<span class="ws-ctx-label">{entry.label}</span>
					{#if entry.type === 'item'}
						{#if entry.detail}<span class="ws-ctx-detail">{entry.detail}</span>{/if}
						{#if entry.shortcut}
							<span class="ws-ctx-keys">{formatShortcut(entry.shortcut)}</span>
						{/if}
					{:else}
						<span class="ws-ctx-more"><Icons name="chevron-right" size={12} /></span>
					{/if}
				</button>
			{/if}
		{/each}
	</div>
{/each}

<style>
	.ws-ctx {
		position: fixed;
		inset: auto;
		z-index: 120;
		box-sizing: border-box;
		min-width: min(188px, calc(100vw - 16px));
		max-width: 276px;
		margin: 0;
		padding: 4px;
		overflow-x: hidden;
		overflow-y: auto;
		overscroll-behavior: contain;
		scrollbar-width: thin;
		scrollbar-color: var(--ws-scroll-thumb) transparent;
		border: 1px solid var(--ws-ctx-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-ctx-bg);
		box-shadow: var(--ws-ctx-shadow);
		color: var(--ws-ink);
		font-family: var(--hk-font-sans);
		font-size: var(--ws-text-md);
		line-height: 1;
		outline: none;
		visibility: hidden;
		user-select: none;
		-webkit-user-select: none;
	}
	.ws-ctx.is-placed {
		visibility: visible;
		animation: ws-ctx-in var(--ws-dur-hover) var(--ws-ease-out) both;
	}
	@keyframes ws-ctx-in {
		from {
			opacity: 0;
			transform: scale(0.97);
		}
	}

	.ws-ctx-row {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		height: 28px;
		margin: 0;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		white-space: nowrap;
		cursor: default;
		outline: none;
	}
	.ws-ctx-row.is-active,
	.ws-ctx-row.is-open {
		background: var(--ws-ctx-hover);
	}
	.ws-ctx-row[aria-disabled='true'] {
		color: var(--ws-ctx-ink-disabled);
	}

	.ws-ctx-lead {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 14px;
		height: 14px;
		color: var(--ws-ink-3);
	}
	.ws-ctx-row.is-active .ws-ctx-lead,
	.ws-ctx-row.is-open .ws-ctx-lead {
		color: var(--ws-ink);
	}
	.ws-ctx-row[aria-disabled='true'] .ws-ctx-lead {
		color: inherit;
	}

	.ws-ctx-label {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		/* Room for a descender inside the clipped line. */
		line-height: 18px;
	}
	.ws-ctx-detail,
	.ws-ctx-keys {
		flex: none;
		margin-left: 12px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}
	.ws-ctx-detail {
		max-width: 104px;
		overflow: hidden;
		text-overflow: ellipsis;
		line-height: 18px;
	}
	.ws-ctx-detail + .ws-ctx-keys {
		margin-left: 8px;
	}
	.ws-ctx-keys {
		font-variant-numeric: tabular-nums;
	}
	.ws-ctx-row[aria-disabled='true'] :is(.ws-ctx-detail, .ws-ctx-keys, .ws-ctx-more) {
		color: inherit;
	}
	.ws-ctx-more {
		display: inline-flex;
		flex: none;
		margin-left: 8px;
		margin-right: -3px;
		color: var(--ws-ink-3);
	}

	.ws-ctx-row.is-danger:not([aria-disabled='true']),
	.ws-ctx-row.is-danger:not([aria-disabled='true']) .ws-ctx-lead {
		color: var(--hk-err);
	}
	.ws-ctx-row.is-danger.is-active {
		background: var(--ws-ctx-danger-hover);
	}

	.ws-ctx-sep {
		height: 1px;
		margin: 4px -4px;
		background: var(--ws-ctx-sep);
	}
	.ws-ctx-head {
		padding: 5px 8px 4px;
		overflow: hidden;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 14px;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	@media (pointer: coarse) {
		.ws-ctx-row {
			height: 36px;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.ws-ctx.is-placed {
			animation: none;
		}
	}
</style>
