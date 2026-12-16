<script lang="ts">
	import { resolve } from '$app/paths';
	import { listHosts } from '$lib/api/client';
	import type { OwnedHost, Placement } from '$lib/api/types';
	import { billingStore } from '$lib/billing.svelte';
	import { parseGitHubRepo, suggestMachineSlug } from '$lib/githubRepo';
	import { hostStateWord } from '$lib/offlinehost';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { CreateMachineRequest } from '$lib/workspace/types';
	import GitHubRepoPicker from './GitHubRepoPicker.svelte';
	import Icons from './Icons.svelte';

	type MachineSize = CreateMachineRequest['size'];

	const SIZES: readonly { id: MachineSize; label: string; ram: string; hint: string }[] = [
		{ id: 'tiny', label: 'tiny', ram: '2 GB', hint: 'Light tasks' },
		{ id: 'small', label: 'small', ram: '4 GB', hint: 'Web apps' },
		{ id: 'large', label: 'large', ram: '8 GB', hint: 'Monorepos' },
		{ id: 'xl', label: 'xl', ram: '16 GB', hint: 'Heavy builds' }
	];

	let name = $state('');
	let nameTouched = $state(false);
	let size = $state<MachineSize>('small');
	let repoUrl = $state('');
	let cloneBlocked = $state(false);
	let hosts = $state<OwnedHost[]>([]);
	let hostsRead = $state(false);
	let runsOn = $state<string>('own');
	let submitting = $state(false);
	let errorMsg = $state<string | null>(null);
	let nameInputEl = $state<HTMLInputElement | null>(null);

	const isHosted = $derived(workspaceMode.isHosted);
	const hostedAllowed = $derived(billingStore.me?.billing?.plan !== 'own');
	const onOwnHost = $derived(
		isHosted && (!hostedAllowed || (hosts.length > 0 && runsOn !== 'hosted'))
	);
	const noHost = $derived(isHosted && !hostedAllowed && hostsRead && hosts.length === 0);
	const existingSlugs = $derived(workspaceStore.machines.map((m) => m.slug));

	function placementBody(v: string): { placement: Placement; host?: string } {
		if (v === 'own' || v === 'hosted') return { placement: v };
		return { placement: 'own', host: v };
	}

	function hostLabel(h: OwnedHost): string {
		return h.state === 'ready' ? h.name : `${h.name} · ${hostStateWord(h.state)}`;
	}

	$effect(() => {
		if (workspaceStore.newMachineModalOpen) {
			name = '';
			nameTouched = false;
			size = 'small';
			repoUrl = '';
			cloneBlocked = false;
			runsOn = 'own';
			errorMsg = null;
			submitting = false;

			if (workspaceMode.isHosted) {
				void billingStore.refresh({ maxAge: 30_000 }).catch(() => {});
				listHosts({ passive: true })
					.then((all) => {
						hosts = all.filter((h) => h.state !== 'retired' && h.state !== 'lost');
						hostsRead = true;
					})
					.catch(() => {
						hosts = [];
						hostsRead = true;
					});
			} else {
				hosts = [];
				hostsRead = true;
			}
		}
	});

	function handleRepoSelect(
		repo: string,
		meta?: { fromPicker: boolean; private?: boolean; cloneBlocked?: boolean }
	): void {
		repoUrl = repo;
		cloneBlocked = Boolean(meta?.cloneBlocked);
		if (!nameTouched) {
			name = repo ? suggestMachineSlug(repo, existingSlugs) : '';
		}
	}

	function close(): void {
		if (submitting) return;
		workspaceStore.newMachineModalOpen = false;
	}

	async function handleSubmit(e: SubmitEvent): Promise<void> {
		e.preventDefault();
		if (noHost) return;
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
			const isGitHub = Boolean(cleanRepo && parseGitHubRepo(cleanRepo));
			await workspaceStore.createMachine({
				name: trimmed,
				size,
				repo: cleanRepo || undefined,
				...(isGitHub ? { clone: !cloneBlocked } : undefined),
				...(isHosted && hosts.length > 0 ? placementBody(runsOn) : undefined)
			});
			if (isHosted) {
				void billingStore.refresh({ maxAge: 0 }).catch(() => {});
			}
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
				<div class="nm-body ws-scroll">
				{#if errorMsg}
					<div class="nm-error" role="alert">{errorMsg}</div>
				{/if}

				<GitHubRepoPicker
					value={repoUrl}
					hosted={isHosted}
					disabled={submitting}
					onselect={(r, meta) => handleRepoSelect(r, meta)}
				/>

				<div class="nm-field">
					<label class="nm-label" for="nm-name">Name</label>
					<input
						id="nm-name"
						bind:this={nameInputEl}
						type="text"
						class="nm-input"
						bind:value={name}
						oninput={() => {
							nameTouched = name.trim().length > 0;
						}}
						placeholder="e.g. payments-api"
						autocomplete="off"
						spellcheck="false"
						disabled={submitting}
					/>
				</div>

				{#if isHosted && (hosts.length > 1 || (hosts.length === 1 && hostedAllowed))}
					<div class="nm-field">
						<label class="nm-label" for="nm-host">Runs on</label>
						<select
							id="nm-host"
							class="nm-select"
							bind:value={runsOn}
							disabled={submitting}
						>
							{#if hosts.length === 1}
								<option value="own">{hostLabel(hosts[0])}</option>
							{:else}
								<option value="own">Any of your hosts</option>
								{#each hosts as h (h.id)}
									<option value={h.id}>{hostLabel(h)}</option>
								{/each}
							{/if}
							{#if hostedAllowed}
								<option value="hosted">repose's servers</option>
							{/if}
						</select>
					</div>
				{/if}

				{#if !onOwnHost}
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
				{/if}

				{#if noHost}
					<div class="nm-notice" data-testid="ws-nm-no-host">
						<span>Your plan runs machines on your own host.</span>
						<a href={resolve('/hosts')} class="nm-notice-link">Add a host</a>
					</div>
				{/if}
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
						disabled={submitting || noHost || !name.trim()}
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
		display: flex;
		flex-direction: column;
		width: 100%;
		max-width: 480px;
		max-height: calc(100dvh - 48px);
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
		flex: none;
		height: 48px;
		padding: 0 8px 0 16px;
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
	@media (hover: hover) and (pointer: fine) {
		.nm-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.nm-form {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		overflow: hidden;
	}

	.nm-body {
		display: flex;
		flex-direction: column;
		gap: 14px;
		flex: 1 1 auto;
		min-height: 0;
		padding: 16px;
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.nm-error {
		padding: 8px 10px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: var(--ws-text-sm);
	}

	.nm-notice {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
	}

	.nm-notice-link {
		color: var(--ws-accent);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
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

	.nm-input,
	.nm-select {
		height: var(--ws-input-h, 36px);
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-family: var(--hk-font-sans);
		font-size: var(--ws-text-md);
		outline: none;
		box-sizing: border-box;
	}
	.nm-input::placeholder {
		color: var(--ws-ink-3);
	}
	.nm-input:focus,
	.nm-select:focus {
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
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.nm-size-btn:hover:not(.is-selected) {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.nm-size-btn.is-selected {
		border-color: var(--ws-accent);
		background: color-mix(in srgb, var(--ws-accent) 6%, var(--ws-canvas-bg));
		color: var(--ws-ink);
		box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--ws-accent) 24%, transparent);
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
		color: var(--ws-ink-2);
	}

	.nm-foot {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 8px;
		flex: none;
		padding: 12px 16px;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-pop-bg);
	}

	.nm-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-md-h, 34px);
		padding: 0 14px;
		border-radius: var(--ws-radius-btn-md, 7px);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		box-sizing: border-box;
	}
	.nm-btn:disabled {
		cursor: default;
	}

	.nm-btn--secondary {
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink-2);
	}
	@media (hover: hover) and (pointer: fine) {
		.nm-btn--secondary:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.nm-btn--primary:hover:not(:disabled) {
			opacity: 0.9;
		}
		.nm-notice-link:hover {
			text-decoration: underline;
		}
	}
	.nm-btn--secondary:disabled {
		opacity: 0.5;
	}

	.nm-btn--primary {
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font-weight: 600;
	}
	.nm-btn--primary:disabled {
		border-color: var(--ws-primary-disabled-border, transparent);
		background: var(--ws-primary-disabled-bg);
		color: var(--ws-primary-disabled-ink);
		opacity: 1;
		cursor: not-allowed;
	}

	@media (pointer: coarse) {
		.nm-input,
		.nm-select {
			height: 40px;
			font-size: 16px;
			line-height: 1.25;
		}
	}

	@media (max-width: 767.98px) {
		.nm-backdrop {
			align-items: flex-end;
			justify-content: stretch;
			padding: 0;
		}
		.nm-dialog {
			max-width: none;
			max-height: calc(100dvh - 56px);
			border: 0;
			border-top: 1px solid var(--ws-border-soft);
			border-radius: 16px 16px 0 0;
		}
		.nm-handle {
			display: block;
			width: 36px;
			height: 4px;
			min-height: 4px;
			margin: 10px auto 12px;
			border-radius: var(--ws-radius-pill);
			background: var(--ws-sheet-handle-bg, var(--ws-border-hover));
			flex: none;
			flex-shrink: 0;
		}
		.nm-head {
			height: 44px;
			padding: 0 16px;
		}
		.nm-body {
			gap: 14px;
			padding: 14px 16px 16px;
		}
		.nm-close {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
			margin-right: -14px;
		}
		.nm-input,
		.nm-select {
			height: 40px;
			font-size: 16px;
			line-height: 1.25;
		}
		.nm-size-btn {
			min-height: 54px;
			padding: 10px 12px;
		}
		.nm-foot {
			display: grid;
			grid-template-columns: 1fr 1fr;
			gap: 10px;
			padding: 12px 16px max(12px, env(safe-area-inset-bottom, 0px));
			border-top: 1px solid var(--ws-border-soft);
			background: var(--ws-pop-bg);
		}
		.nm-btn {
			width: 100%;
			height: 40px;
			padding: 0 14px;
		}
	}
</style>
