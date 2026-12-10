<script lang="ts">
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { CreateMachineRequest } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	type MachineSize = CreateMachineRequest['size'];

	const SIZES: readonly { id: MachineSize; label: string; ram: string }[] = [
		{ id: 'tiny', label: 'tiny', ram: '2 GB' },
		{ id: 'small', label: 'small', ram: '4 GB' },
		{ id: 'large', label: 'large', ram: '8 GB' },
		{ id: 'xl', label: 'xl', ram: '16 GB' }
	];

	let name = $state('');
	let size = $state<MachineSize>('small');
	let repoUrl = $state('');
	let submitting = $state(false);
	let errorMsg = $state<string | null>(null);
	let nameInputEl = $state<HTMLInputElement | null>(null);

	$effect(() => {
		if (workspaceStore.newMachineModalOpen) {
			name = '';
			size = 'small';
			repoUrl = '';
			errorMsg = null;
			submitting = false;
			requestAnimationFrame(() => {
				nameInputEl?.focus();
			});
		}
	});

	function close(): void {
		if (submitting) return;
		workspaceStore.newMachineModalOpen = false;
	}

	async function handleSubmit(e: SubmitEvent): Promise<void> {
		e.preventDefault();
		const trimmed = name.trim();
		if (!trimmed) {
			errorMsg = 'Enter a machine name.';
			nameInputEl?.focus();
			return;
		}
		if (submitting) return;
		submitting = true;
		errorMsg = null;
		try {
			const cleanRepo = repoUrl.trim();
			await workspaceStore.createMachine({
				name: trimmed,
				size,
				repo: cleanRepo || undefined
			});
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Could not create machine.';
		} finally {
			submitting = false;
		}
	}

	function handleKeydown(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			close();
		}
	}
</script>

{#if workspaceStore.newMachineModalOpen}
	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div
		class="nm-backdrop"
		onmousedown={(e) => {
			if (e.target === e.currentTarget) close();
		}}
		onkeydown={handleKeydown}
	>
		<div class="nm-dialog" role="dialog" aria-modal="true" aria-labelledby="nm-title">
			<header class="nm-head">
				<h2 id="nm-title" class="nm-title">New machine</h2>
				<button
					type="button"
					class="nm-close ws-interactive"
					aria-label="Close"
					onclick={close}
				>
					<Icons name="x" size={14} />
				</button>
			</header>

			<form class="nm-form" onsubmit={(e) => void handleSubmit(e)}>
				{#if errorMsg}
					<div class="nm-error" role="alert">{errorMsg}</div>
				{/if}

				<div class="nm-field">
					<label class="nm-label" for="nm-name">Name</label>
					<input
						id="nm-name"
						bind:this={nameInputEl}
						type="text"
						class="nm-input ws-mono"
						bind:value={name}
						placeholder="payments-api"
						autocomplete="off"
						spellcheck="false"
						disabled={submitting}
					/>
				</div>

				<div class="nm-field">
					<span class="nm-label">Size</span>
					<div class="nm-size-grid" role="radiogroup" aria-label="Machine size">
						{#each SIZES as opt (opt.id)}
							<button
								type="button"
								role="radio"
								aria-checked={size === opt.id}
								class="nm-size-btn ws-interactive"
								class:is-selected={size === opt.id}
								disabled={submitting}
								onclick={() => {
									size = opt.id;
								}}
							>
								<span class="nm-size-name ws-mono">{opt.label}</span>
								<span class="nm-size-ram ws-tabular">{opt.ram}</span>
							</button>
						{/each}
					</div>
				</div>

				<div class="nm-field">
					<label class="nm-label" for="nm-repo">
						<span>Repository</span>
						<span class="nm-opt">Optional</span>
					</label>
					<input
						id="nm-repo"
						type="text"
						class="nm-input ws-mono"
						bind:value={repoUrl}
						placeholder="https://github.com/org/repo"
						autocomplete="off"
						spellcheck="false"
						disabled={submitting}
					/>
				</div>

				<footer class="nm-foot">
					<button
						type="button"
						class="nm-btn nm-btn--secondary ws-interactive"
						disabled={submitting}
						onclick={close}
					>
						Cancel
					</button>
					<button
						type="submit"
						class="nm-btn nm-btn--primary ws-interactive"
						disabled={submitting || !name.trim()}
					>
						{submitting ? 'Creating…' : 'Create machine'}
					</button>
				</footer>
			</form>
		</div>
	</div>
{/if}

<style>
	.nm-backdrop {
		position: fixed;
		inset: 0;
		z-index: 80;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
		background: var(--ws-modal-scrim);
	}

	.nm-dialog {
		width: 100%;
		max-width: 420px;
		background: var(--ws-pop-bg);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-lg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.nm-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: 48px;
		padding: 0 10px 0 16px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.nm-title {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.nm-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.nm-close:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.nm-form {
		display: flex;
		flex-direction: column;
		gap: 16px;
		padding: 16px;
	}

	.nm-error {
		padding: 8px 10px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: var(--ws-text-sm);
	}

	.nm-field {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.nm-label {
		display: flex;
		align-items: center;
		justify-content: space-between;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.nm-opt {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-3);
	}

	.nm-input {
		height: 34px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		outline: none;
	}
	.nm-input::placeholder {
		color: var(--ws-ink-muted);
	}
	.nm-input:focus {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.nm-size-grid {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 4px;
		padding: 3px;
		border-radius: var(--ws-radius-md);
		background: var(--ws-modal-track-bg);
	}

	.nm-size-btn {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 2px;
		padding: 7px 4px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		cursor: pointer;
	}
	.nm-size-btn:hover {
		color: var(--ws-ink);
	}
	.nm-size-btn.is-selected {
		background: var(--ws-modal-thumb-bg);
		border-color: var(--ws-modal-thumb-border);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.nm-size-name {
		font-size: var(--ws-text-sm);
		font-weight: 600;
	}

	.nm-size-ram {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.nm-foot {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 8px;
		padding-top: 4px;
	}

	.nm-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 32px;
		padding: 0 14px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}
	.nm-btn:disabled {
		cursor: default;
	}

	.nm-btn--secondary {
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink-2);
	}
	.nm-btn--secondary:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.nm-btn--secondary:disabled {
		opacity: 0.5;
	}

	.nm-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}
	.nm-btn--primary:hover:not(:disabled) {
		opacity: 0.9;
	}
	.nm-btn--primary:disabled {
		border-color: transparent;
		background: var(--ws-btn-disabled-bg);
		color: var(--ws-btn-disabled-ink);
		opacity: 1;
	}

	@media (max-width: 767.98px) {
		.nm-backdrop {
			align-items: flex-start;
			padding: 24px 14px 16px;
			overflow-y: auto;
		}
		.nm-dialog {
			display: flex;
			flex-direction: column;
			max-height: 76dvh;
		}
		.nm-head {
			height: 52px;
			padding: 0 6px 0 16px;
			flex: none;
		}
		.nm-form {
			overflow-y: auto;
			min-height: 0;
		}
		.nm-close {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
		}
		.nm-input {
			min-height: 44px;
			height: 44px;
			font-size: 16px;
		}
		.nm-size-btn {
			min-height: 44px;
			min-width: 44px;
		}
		.nm-foot {
			display: grid;
			grid-template-columns: 1fr 1fr;
			gap: 10px;
		}
		.nm-btn {
			width: 100%;
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			padding: 0 16px;
		}
	}
</style>
