<script lang="ts">
	import { evaluateRewindAvailability } from '$lib/workspace/checkpoints';
	import type { ThreadCheckpointsResponse } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		open = false,
		turnIndex = 0,
		laterTurnsCount = 0,
		promptPreview = '',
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
		promptPreview?: string;
		checkpoints?: ThreadCheckpointsResponse | null;
		loadingCheckpoints?: boolean;
		busy?: boolean;
		onCancel: () => void;
		onConfirm: (revertFiles: boolean) => void;
		onInspectDiff?: (ordinal: number) => void;
	} = $props();

	let sharedCheckoutConfirmed = $state(false);

	$effect(() => {
		if (open) {
			sharedCheckoutConfirmed = false;
		}
	});

	const availability = $derived(evaluateRewindAvailability(checkpoints, turnIndex));
	const canRevertFiles = $derived(
		!loadingCheckpoints &&
			!busy &&
			availability.checkpointReady &&
			(!availability.sharedCheckoutWarning || sharedCheckoutConfirmed)
	);
	const hasTurnDiff = $derived(
		Boolean(
			checkpoints?.is_git_repo &&
				checkpoints.checkpoints.some((c) => c.ordinal === turnIndex + 1 && c.status === 'ready')
		)
	);

	function handleKeydown(e: KeyboardEvent): void {
		if (!open) return;
		if (e.key === 'Escape' && !busy) {
			e.preventDefault();
			e.stopPropagation();
			onCancel();
		}
	}
</script>

<svelte:window onkeydown={handleKeydown} />

{#if open}
	<div
		class="rw-scrim"
		role="presentation"
		onclick={() => {
			if (!busy) onCancel();
		}}
	>
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<div
			class="rw-dialog"
			role="dialog"
			tabindex="-1"
			aria-modal="true"
			aria-labelledby="rw-title"
			aria-describedby="rw-desc"
			onclick={(e) => e.stopPropagation()}
		>
			<div class="rw-head">
				<h2 id="rw-title" class="rw-title">Edit from here?</h2>
				<button
					type="button"
					class="rw-close ws-interactive"
					aria-label="Close"
					disabled={busy}
					onclick={onCancel}
				>
					<Icons name="x" size={14} />
				</button>
			</div>

			<p id="rw-desc" class="rw-body">
				Rewind chat to before this message. Your prompt and attachments return to the composer.
				'Revert files too' also undoes your own edits.
			</p>

			{#if promptPreview.trim()}
				<div class="rw-preview">
					<span class="rw-preview-label">Prompt returning to composer</span>
					<p class="rw-preview-text">{promptPreview.trim()}</p>
				</div>
			{/if}

			{#if laterTurnsCount > 0}
				<p class="rw-meta ws-tabular">
					Drops this message and {laterTurnsCount} later {laterTurnsCount === 1 ? 'turn' : 'turns'}.
				</p>
			{/if}

			{#if !loadingCheckpoints && !availability.checkpointReady && availability.disabledReason}
				<div class="rw-note" role="status">
					<Icons name="info" size={13} />
					<span>{availability.disabledReason}</span>
				</div>
			{:else if !loadingCheckpoints && availability.sharedCheckoutWarning}
				<div class="rw-warn" role="alert">
					<div class="rw-warn-head">
						<Icons name="alert" size={13} />
						<span>
							Shared checkout: reverting files restores this checkout to before Turn {turnIndex + 1}
							and affects uncommitted edits outside this thread.
						</span>
					</div>
					<label class="rw-check">
						<input type="checkbox" bind:checked={sharedCheckoutConfirmed} disabled={busy} />
						<span>Confirm reverting files in this shared checkout</span>
					</label>
				</div>
			{/if}

			{#if hasTurnDiff && onInspectDiff}
				<button
					type="button"
					class="rw-diff-link ws-interactive"
					disabled={busy}
					onclick={() => onInspectDiff(turnIndex + 1)}
				>
					<Icons name="diff" size={13} />
					<span>Inspect Turn {turnIndex + 1} diff before rewinding</span>
				</button>
			{/if}

			<div class="rw-actions">
				<button
					type="button"
					class="rw-btn rw-btn--ghost ws-interactive"
					disabled={busy}
					onclick={onCancel}
				>
					Cancel
				</button>
				<button
					type="button"
					class="rw-btn rw-btn--danger-outline ws-interactive"
					disabled={!canRevertFiles}
					title={availability.disabledReason ??
						(availability.sharedCheckoutWarning && !sharedCheckoutConfirmed
							? 'Confirm the shared checkout checkbox to revert files'
							: undefined)}
					onclick={() => onConfirm(true)}
				>
					{busy ? 'Rewinding…' : 'Revert files too'}
				</button>
				<button
					type="button"
					class="rw-btn rw-btn--primary ws-interactive"
					disabled={busy}
					onclick={() => onConfirm(false)}
				>
					{busy ? 'Rewinding…' : 'Revert and keep changes'}
				</button>
			</div>
		</div>
	</div>
{/if}

<style>
	.rw-scrim {
		position: fixed;
		inset: 0;
		z-index: 90;
		background: var(--ws-modal-scrim);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
	}

	.rw-dialog {
		width: min(480px, 100%);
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

	.rw-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
	}

	.rw-title {
		margin: 0;
		font-size: var(--ws-text-lg);
		font-weight: 600;
		line-height: 1.3;
		color: var(--ws-ink);
	}

	.rw-close {
		width: 28px;
		height: 28px;
		border-radius: var(--ws-radius-sm);
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		cursor: pointer;
	}

	.rw-body {
		margin: 0;
		font-size: var(--ws-text-md);
		line-height: 1.5;
		color: var(--ws-ink-2);
	}

	.rw-preview {
		background: var(--ws-surface-subtle);
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		padding: 8px 10px;
		display: flex;
		flex-direction: column;
		gap: 4px;
	}

	.rw-preview-label {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		font-weight: 500;
	}

	.rw-preview-text {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
		display: -webkit-box;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		-webkit-box-orient: vertical;
		overflow: hidden;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.rw-meta {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	.rw-note {
		display: flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
		background: var(--ws-surface-subtle);
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		padding: 8px 10px;
	}

	.rw-warn {
		display: flex;
		flex-direction: column;
		gap: 8px;
		font-size: var(--ws-text-sm);
		color: var(--hk-warn);
		background: var(--ws-warn-bg);
		border: 1px solid var(--ws-warn-border);
		border-radius: var(--ws-radius-sm);
		padding: 10px 12px;
	}

	.rw-warn-head {
		display: flex;
		align-items: flex-start;
		gap: 8px;
		line-height: 1.45;
	}

	.rw-warn-head :global(svg) {
		flex-shrink: 0;
		margin-top: 2px;
	}

	.rw-check {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink);
		cursor: pointer;
	}

	.rw-diff-link {
		align-self: flex-start;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 4px 8px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		cursor: pointer;
	}

	.rw-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 4px;
	}

	.rw-btn {
		height: 34px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		white-space: nowrap;
	}

	.rw-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.rw-btn--ghost {
		background: var(--ws-approval-secondary-bg);
		border: 1px solid var(--ws-approval-secondary-border);
		color: var(--ws-approval-secondary-ink);
	}

	.rw-btn--danger-outline {
		background: transparent;
		border: 1px solid var(--hk-err);
		color: var(--hk-err);
	}

	.rw-btn--primary {
		background: var(--ws-invert-bg);
		border: 1px solid transparent;
		color: var(--ws-invert-ink);
	}

	@media (hover: hover) and (pointer: fine) {
		.rw-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.rw-diff-link:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
			border-color: var(--ws-border-strong);
		}
		.rw-btn--ghost:hover:not(:disabled) {
			background: var(--ws-approval-secondary-bg-hover);
			color: var(--ws-ink);
		}
		.rw-btn--danger-outline:hover:not(:disabled) {
			background: var(--hk-err-wash);
		}
		.rw-btn--primary:hover:not(:disabled) {
			opacity: 0.9;
		}
	}

	@media (max-width: 767.98px) {
		.rw-diff-link {
			min-height: 44px;
		}
		.rw-actions {
			flex-direction: column-reverse;
			align-items: stretch;
		}
		.rw-btn {
			min-height: 44px;
		}
		.rw-close {
			width: 44px;
			height: 44px;
		}
	}
</style>
