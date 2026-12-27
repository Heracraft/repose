<!--
  The action bar for the threads picked in Select mode (DECISIONS I-2632):
  Mark done or Reopen, Group, Delete. It floats over the foot of the list
  while a selection exists and owns the one confirmation Delete needs.
  It stays mounted, hidden and inert, outside Select mode: the bar then
  slides both ways and the dialog closes the way every dialog does.
  Styles live in workspace.css (.ws-bulk-*).
-->
<script lang="ts">
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import type { ThreadBulkSelect } from '$lib/workspace/bulkSelect.svelte';
	import { deleteThreadsDescription, deleteThreadsTitle } from '$lib/workspace/confirmCopy';
	import type { ThreadGroup } from '$lib/workspace/sidebarOrg';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import Icons from './Icons.svelte';

	let {
		bulk,
		groups,
		variant = 'rail'
	}: {
		bulk: ThreadBulkSelect;
		/** The groups a thread can move to, in the order the list shows them. */
		groups: readonly ThreadGroup[];
		variant?: 'rail' | 'inbox';
	} = $props();

	let groupEl = $state<HTMLElement | null>(null);
	let shown = $derived(bulk.active && bulk.count > 0);
	let busy = $derived(bulk.busy !== null);
	// The label holds while the bar slides out, after the selection is already empty.
	let reopen = $state(false);
	$effect.pre(() => {
		if (bulk.count > 0) reopen = bulk.settleAction === 'reopen';
	});
	let counts = $derived(bulk.deleteCounts);

	// The phone's back gesture closes the dialog, as it does every other one.
	$effect(() => {
		if (!bulk.confirmingDelete) return;
		return transientOverlayRegistry.register(() => bulk.cancelDelete());
	});

	function handleWindowClick(e: MouseEvent): void {
		if (!bulk.groupMenuOpen) return;
		if (groupEl && e.target instanceof Node && groupEl.contains(e.target)) return;
		bulk.groupMenuOpen = false;
	}
</script>

<svelte:window onclick={handleWindowClick} />

<div class="ws-bulk-dock" class:ws-bulk-dock--inbox={variant === 'inbox'}>
	<div
		class="ws-bulk-bar"
		class:is-shown={shown}
		role="toolbar"
		aria-label="Actions for selected threads"
		aria-hidden={!shown}
		inert={!shown}
		data-testid="ws-bulk-bar"
	>
		<button
			type="button"
			class="hk-btn-ghost hk-btn-sm ws-bulk-act ws-bulk-act--primary"
			disabled={busy}
			data-bulk-action={reopen ? 'reopen' : 'settle'}
			onclick={() => void bulk.settleSelected()}
		>
			{reopen ? 'Reopen' : 'Mark done'}
		</button>
		<div class="ws-bulk-group-wrap" bind:this={groupEl}>
			<button
				type="button"
				class="hk-btn-ghost hk-btn-sm ws-bulk-act"
				disabled={busy}
				aria-haspopup="menu"
				aria-expanded={bulk.groupMenuOpen}
				data-bulk-action="group"
				onclick={() => {
					bulk.groupMenuOpen = !bulk.groupMenuOpen;
				}}
			>
				Group
			</button>
			{#if bulk.groupMenuOpen}
				<div class="ws-bulk-pop ws-scroll" role="menu" aria-label="Move to group">
					{#if groups.length > 0}
						<div class="ws-bulk-pop-heading">Move to group</div>
						{#each groups as grp (grp.id)}
							<button
								type="button"
								role="menuitem"
								class="ws-bulk-pop-item ws-interactive"
								title={grp.name}
								onclick={() => bulk.moveToGroup(grp.id)}
							>
								<Icons name="layers" size={12} />
								<span>{grp.name}</span>
							</button>
						{/each}
						<div class="ws-bulk-pop-div"></div>
					{/if}
					{#if bulk.anyGrouped}
						<button
							type="button"
							role="menuitem"
							class="ws-bulk-pop-item ws-interactive"
							onclick={() => bulk.moveToGroup(null)}
						>
							<Icons name="x" size={12} />
							<span>Remove from group</span>
						</button>
					{/if}
					<button
						type="button"
						role="menuitem"
						class="ws-bulk-pop-item ws-interactive"
						onclick={() => bulk.createGroupFromSelection()}
					>
						<Icons name="plus" size={12} />
						<span>New group…</span>
					</button>
				</div>
			{/if}
		</div>
		<button
			type="button"
			class="hk-btn-ghost hk-btn-sm ws-bulk-act ws-bulk-act--danger ws-bulk-act--end"
			disabled={busy}
			data-bulk-action="delete"
			onclick={() => bulk.requestDelete()}
		>
			Delete
		</button>
	</div>
</div>

<ConfirmDialog
	open={bulk.confirmingDelete}
	title={deleteThreadsTitle(counts.total)}
	description={deleteThreadsDescription(counts.total, {
		workingCount: counts.workingCount,
		pinnedCount: counts.pinnedCount
	})}
	confirmLabel="Delete"
	busyLabel="Deleting…"
	tone="danger"
	busy={bulk.busy === 'delete'}
	testid="ws-confirm-delete-threads"
	onconfirm={() => void bulk.confirmDelete()}
	onclose={() => bulk.cancelDelete()}
/>
