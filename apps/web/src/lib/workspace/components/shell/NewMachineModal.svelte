<!--
  Workspace New machine modal.
  In hosted web mode this reuses the exact same NoPlanStartDialog and
  NewMachineForm components as /projects so plan gating, waiting-host checks,
  memory-cap size limits and GitHub repo cloning stay in one place.
  In standalone/local-host mode it renders a compact Dialog against the local
  createMachine API.
-->
<script lang="ts">
	import { listHosts, stopProject } from '$lib/api/client';
	import type { OwnedHost, Project } from '$lib/api/types';
	import { billingStore } from '$lib/billing.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import NewMachineForm from '$lib/components/projects/NewMachineForm.svelte';
	import NoPlanStartDialog from '$lib/components/projects/NoPlanStartDialog.svelte';
	import { needsPlan } from '$lib/components/projects/startOptions';
	import { parseGitHubRepo, suggestMachineSlug } from '$lib/githubRepo';
	import { planRoom } from '$lib/planRoom';
	import { projectsStore } from '$lib/projects.svelte';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { CreateMachineRequest } from '$lib/workspace/types';
	import { toastApiError } from '$lib/api/toast';

	type MachineSize = CreateMachineRequest['size'];

	const SIZES: readonly { id: MachineSize; label: string; ram: string; hint: string }[] = [
		{ id: 'tiny', label: 'tiny', ram: '2 GB', hint: 'Light tasks' },
		{ id: 'small', label: 'small', ram: '4 GB', hint: 'Web apps' },
		{ id: 'large', label: 'large', ram: '8 GB', hint: 'Monorepos' },
		{ id: 'xl', label: 'xl', ram: '16 GB', hint: 'Heavy builds' }
	];

	const useSharedHosted = $derived(
		workspaceMode.isHosted && !workspaceHost.transport?.api?.createMachine
	);

	// Hosted gate state (mirrors /projects so clicking + New machine with no plan
	// immediately opens NoPlanStartDialog instead of a form that fails with 402).
	let gateHosts = $state<OwnedHost[] | undefined>(undefined);
	let trialJustStarted = $state(false);

	const cloudTrial = $derived(
		billingStore.info?.cloud_trial ?? billingStore.me?.billing?.cloud_trial ?? null
	);
	const hostedGateOpen = $derived(
		useSharedHosted &&
			workspaceStore.newMachineModalOpen &&
			!trialJustStarted &&
			needsPlan(billingStore.me, gateHosts ?? [])
	);
	const hostedFormOpen = $derived(
		useSharedHosted && workspaceStore.newMachineModalOpen && !hostedGateOpen
	);
	const hostedTaken = $derived(
		Array.from(
			new Set([
				...(projectsStore.list ?? []).map((p) => p.name),
				...workspaceStore.machines.map((m) => m.name || m.slug)
			])
		)
	);

	// Local / desktop-host fallback form state.
	let localName = $state('');
	let localNameTouched = $state(false);
	let localRepo = $state('');
	let localSize = $state<MachineSize>('small');
	let localSubmitting = $state(false);
	let localError = $state<string | null>(null);
	let localNameEl = $state<HTMLInputElement | null>(null);

	const existingSlugs = $derived(workspaceStore.machines.map((m) => m.slug));

	$effect(() => {
		if (!workspaceStore.newMachineModalOpen) {
			trialJustStarted = false;
			return;
		}
		if (useSharedHosted) {
			void billingStore.refresh({ maxAge: 30_000 }).catch(() => {});
			void projectsStore.refresh(30_000).catch(() => {});
			if (gateHosts === undefined) {
				listHosts({ passive: true })
					.then((all) => {
						gateHosts = all.filter((h) => h.state !== 'retired' && h.state !== 'lost');
					})
					.catch(() => {
						gateHosts = [];
					});
			}
		} else {
			localName = '';
			localNameTouched = false;
			localRepo = '';
			localSize = 'small';
			localSubmitting = false;
			localError = null;
		}
	});

	function close(): void {
		if (localSubmitting) return;
		workspaceStore.newMachineModalOpen = false;
	}

	async function handleHostedSaved(project: Project): Promise<void> {
		void billingStore.refresh({ maxAge: 0 }).catch(() => {});
		void projectsStore.refresh(0).catch(() => {});
		await workspaceStore.adoptHostedProject(project);
	}

	async function handleHostedStop(id: string): Promise<void> {
		try {
			await stopProject(id, true);
			void projectsStore.refresh(0).catch(() => {});
			void billingStore.refresh({ maxAge: 0 }).catch(() => {});
		} catch (err) {
			toastApiError(err, 'Could not stop the machine.');
		}
	}

	function onLocalRepoInput(): void {
		if (!localNameTouched) {
			localName = localRepo.trim() ? suggestMachineSlug(localRepo.trim(), existingSlugs) : '';
		}
	}

	async function handleLocalSubmit(): Promise<void> {
		const trimmed = localName.trim();
		if (!trimmed) {
			localError = 'Enter a machine name.';
			localNameEl?.focus();
			return;
		}
		if (localSubmitting) return;
		localSubmitting = true;
		localError = null;
		try {
			const cleanRepo = localRepo.trim();
			const isGitHub = Boolean(cleanRepo && parseGitHubRepo(cleanRepo));
			await workspaceStore.createMachine({
				name: trimmed,
				size: localSize,
				repo: cleanRepo || undefined,
				...(isGitHub ? { clone: true } : undefined)
			});
		} catch (err) {
			localError = err instanceof Error ? err.message : 'Could not create machine.';
		} finally {
			localSubmitting = false;
		}
	}
</script>

{#if useSharedHosted}
	<NoPlanStartDialog
		open={hostedGateOpen}
		{cloudTrial}
		ownTrialDays={billingStore.me?.billing.own_trial?.ends_at
			? 0
			: (billingStore.me?.billing.own_trial?.days ?? 0)}
		waitingHost={gateHosts?.find((h) => h.state === 'registering')?.name}
		returnPath="/workspace"
		onstarted={() => (trialJustStarted = true)}
		onclose={close}
	/>

	<NewMachineForm
		open={hostedFormOpen}
		title="New machine"
		taken={hostedTaken}
		room={planRoom(billingStore.mode, billingStore.info, projectsStore.list)}
		machines={projectsStore.list ?? []}
		runtime={billingStore.me?.new_machine_runtime}
		hostedAllowed={billingStore.me?.billing.plan !== 'own'}
		{cloudTrial}
		returnPath="/workspace"
		onstop={(id) => void handleHostedStop(id)}
		onsaved={(p) => void handleHostedSaved(p)}
		oncancel={close}
	/>
{:else}
	<Dialog
		open={workspaceStore.newMachineModalOpen}
		title="New machine"
		size="md"
		onsubmit={() => void handleLocalSubmit()}
		onclose={close}
		testid="new-machine-modal"
	>
		{#snippet footer()}
			<button type="button" class="hk-btn-ghost" disabled={localSubmitting} onclick={close}>
				Cancel
			</button>
			<button type="submit" class="hk-btn" disabled={localSubmitting}>
				{localSubmitting ? 'Creating…' : 'Create'}
			</button>
		{/snippet}

		<div class="hk-fields">
			{#if localError}
				<p class="hk-field-error" role="alert">{localError}</p>
			{/if}

			<div class="hk-field">
				<label class="hk-field-label" for="ws-local-repo">Repository (optional)</label>
				<input
					id="ws-local-repo"
					type="text"
					class="hk-input"
					bind:value={localRepo}
					oninput={onLocalRepoInput}
					placeholder="owner/repo or https://github.com/…"
					autocomplete="off"
					spellcheck="false"
					disabled={localSubmitting}
				/>
			</div>

			<div class="hk-field">
				<label class="hk-field-label" for="ws-local-name">Name</label>
				<input
					id="ws-local-name"
					bind:this={localNameEl}
					type="text"
					class="hk-input"
					bind:value={localName}
					oninput={() => (localNameTouched = localName.trim().length > 0)}
					placeholder="e.g. payments-api"
					autocomplete="off"
					spellcheck="false"
					data-autofocus
					disabled={localSubmitting}
				/>
			</div>

			<div class="hk-field">
				<span class="hk-field-label">Size</span>
				<div class="nm-size-grid" role="radiogroup" aria-label="Machine size">
					{#each SIZES as opt (opt.id)}
						<button
							type="button"
							role="radio"
							aria-checked={localSize === opt.id}
							class="nm-size-btn ws-interactive"
							class:is-selected={localSize === opt.id}
							disabled={localSubmitting}
							onclick={() => (localSize = opt.id)}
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
		</div>
	</Dialog>
{/if}

<style>
	.nm-size-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 8px;
	}

	.nm-size-btn {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 3px;
		padding: 10px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		text-align: left;
		font: inherit;
		cursor: pointer;
	}

	.nm-size-btn.is-selected {
		border-color: var(--ws-border-strong);
		background: var(--ws-selected-row-bg);
		color: var(--ws-ink);
	}

	.nm-size-top {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		width: 100%;
		gap: 8px;
	}

	.nm-size-name {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.nm-size-ram {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.nm-size-hint {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
</style>
