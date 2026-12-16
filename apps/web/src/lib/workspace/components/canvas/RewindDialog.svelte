<!--
  Rewind confirmation for a user message. Built on the shared ConfirmDialog
  (Dialog.svelte + .hk-* primitives; docs/design/dashboard-council/system.md).
  Rewinds chat only by default; restoring working-tree files is an explicit
  opt-in checkbox so ordinary prompt edits stay calm and never show unprompted
  checkout warnings.
-->
<script lang="ts">
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { evaluateRewindAvailability } from '$lib/workspace/checkpoints';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { ThreadCheckpointsResponse } from '$lib/workspace/types';

	let {
		open = false,
		turnIndex = 0,
		laterTurnsCount = 0,
		checkpoints = null,
		loadingCheckpoints = false,
		busy = false,
		onCancel,
		onConfirm,
		onInspectDiff
	}: {
		open: boolean;
		turnIndex: number;
		laterTurnsCount?: number;
		checkpoints?: ThreadCheckpointsResponse | null;
		loadingCheckpoints?: boolean;
		busy?: boolean;
		onCancel: () => void;
		onConfirm: (revertFiles: boolean) => void;
		onInspectDiff?: (ordinal: number) => void;
	} = $props();

	let restoreFiles = $state(false);

	$effect(() => {
		if (!open) return;
		return transientOverlayRegistry.register(() => {
			if (!busy) onCancel();
		});
	});

	$effect(() => {
		if (open) {
			void turnIndex;
			restoreFiles = false;
		}
	});

	const availability = $derived(evaluateRewindAvailability(checkpoints, turnIndex));
	const canRestoreFiles = $derived(!loadingCheckpoints && availability.checkpointReady);
	const willRestoreFiles = $derived(canRestoreFiles && restoreFiles);
	const hasTurnDiff = $derived(
		Boolean(
			checkpoints?.is_git_repo &&
				checkpoints.checkpoints.some((c) => c.ordinal === turnIndex + 1 && c.status === 'ready')
		)
	);

	const description = $derived(
		laterTurnsCount > 0
			? `Removes this turn and ${laterTurnsCount} later ${laterTurnsCount === 1 ? 'turn' : 'turns'}, and returns your prompt to the composer.`
			: 'Removes this turn and returns your prompt to the composer.'
	);

	function handleClose(): void {
		if (!busy) onCancel();
	}

	function handleConfirm(): void {
		if (!busy) onConfirm(willRestoreFiles);
	}

	function handleInspectDiff(): void {
		if (busy || !onInspectDiff) return;
		onCancel();
		onInspectDiff(turnIndex + 1);
	}
</script>

<ConfirmDialog
	{open}
	title="Rewind to here?"
	{description}
	confirmLabel={willRestoreFiles ? 'Rewind and restore files' : 'Rewind'}
	busyLabel="Rewinding…"
	tone={willRestoreFiles ? 'danger' : 'primary'}
	{busy}
	testid="ws-rewind-dialog"
	onconfirm={handleConfirm}
	onclose={handleClose}
>
	{#if canRestoreFiles}
		<div class="rw-opt">
			<label class="hk-check">
				<input type="checkbox" bind:checked={restoreFiles} disabled={busy} />
				<span>Restore files to before this turn</span>
			</label>

			{#if restoreFiles}
				{#if availability.sharedCheckoutWarning}
					<div class="hk-banner rw-banner" role="alert">
						<p>
							This thread shares a checkout. Restoring files undoes uncommitted edits outside this
							thread.
							{#if hasTurnDiff && onInspectDiff}
								<button
									type="button"
									class="hk-banner-action"
									disabled={busy}
									onclick={handleInspectDiff}
								>
									View Turn {turnIndex + 1} diff
								</button>
							{/if}
						</p>
					</div>
				{:else}
					<p class="hk-field-help rw-help">
						Undoes file edits made since this turn, including your own.
						{#if hasTurnDiff && onInspectDiff}
							<button
								type="button"
								class="hk-link rw-inline-link"
								disabled={busy}
								onclick={handleInspectDiff}
							>
								View Turn {turnIndex + 1} diff
							</button>
						{/if}
					</p>
				{/if}
			{/if}
		</div>
	{:else if !loadingCheckpoints}
		<p class="hk-field-help rw-help rw-help--solo">Files stay unchanged.</p>
	{/if}
</ConfirmDialog>

<style>
	.rw-opt {
		display: flex;
		flex-direction: column;
	}

	.rw-banner {
		margin: var(--hk-s3) 0 0;
		padding: 0.625rem 0.75rem;
		font-size: 0.8125rem;
		line-height: 1.45;
	}

	.rw-help {
		margin: var(--hk-s2) 0 0;
	}

	.rw-help--solo {
		margin-top: 0;
	}

	.rw-inline-link {
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		cursor: pointer;
	}
</style>
