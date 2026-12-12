<script lang="ts">
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { CreateMachineRequest } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	type MachineSize = CreateMachineRequest['size'];

	const SIZES: readonly { id: MachineSize; label: string; ram: string; hint: string }[] = [
		{ id: 'tiny', label: 'tiny', ram: '2 GB', hint: 'Light tasks' },
		{ id: 'small', label: 'small', ram: '4 GB', hint: 'Web apps' },
		{ id: 'large', label: 'large', ram: '8 GB', hint: 'Monorepos' },
		{ id: 'xl', label: 'xl', ram: '16 GB', hint: 'Heavy builds' }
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
			<div class="nm-handle" aria-hidden="true"></div>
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
						placeholder="e.g. payments-api"
						autocomplete="off"
						spellcheck="false"
						disabled={submitting}
					/>
				</div>

				<div class="nm-field">
					<span class="nm-label">Size</span>
					<div class="nm-size-grid" role="radiogroup" aria-label="Machine size">
						{#each SIZES as opt (opt.id)}
							{@const selected = size === opt.id}
							<button
								type="button"
								role="radio"
								aria-checked={selected}
								class="nm-size-btn ws-interactive"
								class:is-selected={selected}
								disabled={submitting}
								onclick={() => {
									size = opt.id;
								}}
							>
								<span class="nm-size-top">
									<span class="nm-size-name ws-mono">{opt.label}</span>
									<span class="nm-size-ram ws-tabular">{opt.ram}</span>
								</span>
								<span class="nm-size-hint">{opt.hint}</span>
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
						placeholder="e.g. https://github.com/org/repo"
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
		z-index: 120;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
		background: var(--ws-modal-scrim);
	}

	.nm-dialog {
		width: 100%;
		max-width: 440px;
		background: var(--ws-pop-bg);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-lg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.nm-handle {
		display: none;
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
		height: 36px;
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
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 8px;
	}

	.nm-size-btn {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		justify-content: center;
		gap: 3px;
		padding: 10px 12px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.nm-size-btn:hover:not(.is-selected) {
		border-color: var(--ws-border-hover);
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.nm-size-btn.is-selected {
		border-color: var(--ws-ink);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		box-shadow: inset 0 0 0 0.5px var(--ws-ink);
	}

	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .nm-size-btn {
			background: rgba(255, 255, 255, 0.02);
		}
		:global(:root:not(.light):not([data-theme='light'])) .nm-size-btn.is-selected {
			border-color: rgba(244, 244, 245, 0.72);
			background: rgba(255, 255, 255, 0.065);
			box-shadow: inset 0 0 0 0.5px rgba(244, 244, 245, 0.45);
		}
	}

	:global(:root[data-theme='dark']) .nm-size-btn,
	:global(:root.dark) .nm-size-btn {
		background: rgba(255, 255, 255, 0.02);
	}
	:global(:root[data-theme='dark']) .nm-size-btn.is-selected,
	:global(:root.dark) .nm-size-btn.is-selected {
		border-color: rgba(244, 244, 245, 0.72);
		background: rgba(255, 255, 255, 0.065);
		box-shadow: inset 0 0 0 0.5px rgba(244, 244, 245, 0.45);
	}

	.nm-size-top {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 8px;
	}

	.nm-size-name {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.nm-size-ram {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.nm-size-btn.is-selected .nm-size-ram {
		color: var(--ws-ink);
	}

	.nm-size-hint {
		font-size: var(--ws-text-sm);
		line-height: 16px;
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
		height: 34px;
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
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.nm-btn--primary:hover:not(:disabled) {
		opacity: 0.9;
	}
	.nm-btn--primary:disabled {
		border-color: var(--ws-border-soft);
		background: var(--ws-btn-disabled-bg);
		color: var(--ws-btn-disabled-ink);
		opacity: 1;
	}

	@media (max-width: 767.98px) {
		.nm-backdrop {
			align-items: flex-end;
			justify-content: stretch;
			padding: 0;
		}
		.nm-dialog {
			display: flex;
			flex-direction: column;
			max-width: none;
			max-height: calc(100dvh - 64px);
			border: 0;
			border-top: 1px solid var(--ws-border-soft);
			border-radius: 16px 16px 0 0;
			padding-bottom: max(12px, env(safe-area-inset-bottom));
		}
		.nm-handle {
			display: block;
			width: 36px;
			height: 4px;
			min-height: 4px;
			margin: 10px auto 2px;
			border-radius: var(--ws-radius-pill);
			background: var(--ws-border-hover);
			flex: none;
			flex-shrink: 0;
		}
		.nm-head {
			height: 46px;
			padding: 0 6px 0 16px;
			flex: none;
		}
		.nm-form {
			overflow-y: auto;
			min-height: 0;
			gap: 14px;
			padding: 14px 16px 16px;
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
			min-height: 54px;
			padding: 10px 12px;
		}
		.nm-foot {
			display: grid;
			grid-template-columns: 1fr 1fr;
			gap: 10px;
			padding-top: 6px;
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
