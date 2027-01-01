<!--
  The strip above a thread list in Select mode (DECISIONS I-2632): how many
  threads you picked, the Pick menu with the sweeps that pick rows for you to
  review, and the way out. One row. Styles live in workspace.css (.ws-bulk-*);
  the rail and the phone inbox share them.
-->
<script lang="ts">
	import Icons from './Icons.svelte';
	import type { ThreadBulkSelect } from '$lib/workspace/bulkSelect.svelte';
	import {
		contextMenuStore,
		SEPARATOR,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';

	let {
		bulk,
		variant = 'rail',
		showCancel = true
	}: {
		bulk: ThreadBulkSelect;
		variant?: 'rail' | 'inbox';
		/** The phone inbox puts Cancel in its header instead. */
		showCancel?: boolean;
	} = $props();

	let idleCount = $derived(bulk.idleKeys.length);
	let doneCount = $derived(bulk.doneKeys.length);
	let canPick = $derived(
		bulk.suggesting || bulk.canSuggestDone || idleCount > 0 || doneCount > 0 || bulk.count > 0
	);
	let label = $derived(
		bulk.notice ?? (bulk.count > 0 ? `${bulk.count} selected` : 'Select threads')
	);

	let pickEl = $state<HTMLButtonElement | null>(null);
	let menuId = $state<number | null>(null);
	/** A press on Pick while its menu shows closes the menu; the click after it must not reopen it. */
	let pressClosedMenu = false;
	let menuOpen = $derived(menuId !== null && contextMenuStore.state?.id === menuId);

	function entries(): ContextMenuInput[] {
		if (bulk.suggesting) {
			return [
				{ type: 'item', id: 'pick-stop', label: 'Stop checking', run: () => bulk.stopSuggesting() }
			];
		}
		return [
			idleCount > 0 && {
				type: 'item',
				id: 'pick-idle',
				label: 'Idle 3d+',
				detail: String(idleCount),
				checked: bulk.sweepPressed('idle'),
				run: () => bulk.sweep('idle')
			},
			doneCount > 0 && {
				type: 'item',
				id: 'pick-done',
				label: 'Done',
				detail: String(doneCount),
				checked: bulk.sweepPressed('done'),
				run: () => bulk.sweep('done')
			},
			SEPARATOR,
			bulk.canSuggestDone && {
				type: 'item',
				id: 'pick-suggest',
				label: 'Suggest done',
				run: () => bulk.suggestDone()
			},
			SEPARATOR,
			bulk.count > 0 && {
				type: 'item',
				id: 'pick-clear',
				label: 'Deselect all',
				run: () => bulk.clear()
			}
		];
	}

	function openPick(keyboard: boolean): void {
		if (!pickEl) return;
		const box = pickEl.getBoundingClientRect();
		const opened = contextMenuStore.open({
			x: Math.round(box.left),
			y: Math.round(box.bottom + 4),
			entries: entries(),
			label: 'Pick threads',
			keyboard,
			restoreFocus: pickEl
		});
		menuId = opened ? (contextMenuStore.state?.id ?? null) : null;
	}

	function onPickClick(e: MouseEvent): void {
		if (pressClosedMenu) {
			pressClosedMenu = false;
			return;
		}
		if (menuOpen) contextMenuStore.close('dismiss');
		else openPick(e.detail === 0);
	}

	function onPickKey(e: KeyboardEvent): void {
		if (e.key !== 'ArrowDown' || menuOpen) return;
		e.preventDefault();
		openPick(true);
	}

	// Runs before the menu's own outside-press listener, which is added later.
	function onWindowPointerDown(e: PointerEvent): void {
		pressClosedMenu = Boolean(
			menuOpen && pickEl && e.target instanceof Node && pickEl.contains(e.target)
		);
	}

	$effect(() => {
		// A bulk action in flight, or nothing left to pick: the menu goes.
		if ((bulk.busy !== null || !canPick) && menuOpen) contextMenuStore.close('dismiss');
	});
	$effect(() => () => {
		if (menuId !== null && contextMenuStore.state?.id === menuId) contextMenuStore.close('dismiss');
	});
</script>

<svelte:window onpointerdowncapture={onWindowPointerDown} />

<div
	class="ws-bulk-strip"
	class:ws-bulk-strip--inbox={variant === 'inbox'}
	role="toolbar"
	aria-label="Select threads"
	data-testid="ws-bulk-strip"
>
	<span
		class="ws-bulk-count ws-tabular"
		class:ws-bulk-count--notice={bulk.notice !== null}
		role="status"
	>
		{label}
	</span>
	{#if canPick}
		<button
			type="button"
			class="ws-bulk-pick ws-interactive"
			bind:this={pickEl}
			aria-haspopup="menu"
			aria-expanded={menuOpen}
			aria-busy={bulk.suggesting || undefined}
			data-testid="ws-bulk-pick"
			disabled={bulk.busy !== null}
			onclick={onPickClick}
			onkeydown={onPickKey}
		>
			<span class:ws-text-shimmer={bulk.suggesting}>{bulk.suggesting ? 'Checking…' : 'Pick'}</span>
			<Icons name="chevron-down" size={11} />
		</button>
	{/if}
	{#if showCancel}
		<button
			type="button"
			class="ws-bulk-cancel ws-interactive"
			disabled={bulk.busy !== null}
			onclick={() => bulk.exit()}
		>
			Cancel
		</button>
	{/if}
</div>
