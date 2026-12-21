<!--
  Workspace's New machine dialog: the dashboard's NewMachineForm and
  NoPlanStartDialog in every host (DECISIONS I-2624), so plan gating,
  waiting-host checks, plan room and GitHub cloning stay in one place.

  A host with an account (the hosted web app, Repose Desktop on the cloud)
  gets the whole form. A host with none (a standalone repose-workspace,
  Desktop's demo) gets the same form with `standalone` set, which leaves out
  the fields only an account has.
-->
<script lang="ts">
	import { listHosts, stopProject } from '$lib/api/client';
	import type { OwnedHost, Project } from '$lib/api/types';
	import { billingStore } from '$lib/billing.svelte';
	import NewMachineForm from '$lib/components/projects/NewMachineForm.svelte';
	import NoPlanStartDialog from '$lib/components/projects/NoPlanStartDialog.svelte';
	import { needsPlan } from '$lib/components/projects/startOptions';
	import { planRoom } from '$lib/planRoom';
	import { projectsStore } from '$lib/projects.svelte';
	import { workspaceDashboardLink } from '$lib/workspace/dashboardLink';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { CreateMachineRequest } from '$lib/workspace/types';
	import { toastApiError } from '$lib/api/toast';

	// Read when the dialog opens: a host's answer is not reactive.
	let account = $state(workspaceMode.hasAccount);

	// Gate state (mirrors /projects so clicking + New machine with no plan
	// opens NoPlanStartDialog instead of a form that fails with 402).
	let gateHosts = $state<OwnedHost[] | undefined>(undefined);
	let trialJustStarted = $state(false);

	const cloudTrial = $derived(
		billingStore.info?.cloud_trial ?? billingStore.me?.billing?.cloud_trial ?? null
	);
	const gateOpen = $derived(
		account &&
			workspaceStore.newMachineModalOpen &&
			!trialJustStarted &&
			needsPlan(billingStore.me, gateHosts ?? [])
	);
	const formOpen = $derived(workspaceStore.newMachineModalOpen && !gateOpen);
	const taken = $derived(
		Array.from(
			new Set([
				...(account ? (projectsStore.list ?? []).map((p) => p.name) : []),
				...workspaceStore.machines.map((m) => m.name || m.slug)
			])
		)
	);

	function readHosts(): void {
		listHosts({ passive: true })
			.then((all) => {
				gateHosts = all.filter((h) => h.state !== 'retired' && h.state !== 'lost');
			})
			.catch(() => {
				gateHosts ??= [];
			});
	}

	let wasOpen = false;
	$effect(() => {
		const open = workspaceStore.newMachineModalOpen;
		if (!open) {
			wasOpen = false;
			trialJustStarted = false;
			return;
		}
		if (wasOpen) return;
		wasOpen = true;
		account = workspaceMode.hasAccount;
		if (!account) return;
		void billingStore.refresh({ maxAge: 30_000 }).catch(() => {});
		void projectsStore.refresh(30_000).catch(() => {});
		if (gateHosts === undefined) readHosts();
	});

	// Choosing a plan or adding a host happens on another page, and from
	// Repose Desktop in another app. Coming back reads the account again.
	function onWindowFocus(): void {
		if (!account || !workspaceStore.newMachineModalOpen) return;
		void billingStore.refresh({ maxAge: 5_000 }).catch(() => {});
		if (gateOpen) readHosts();
	}

	function close(): void {
		workspaceStore.newMachineModalOpen = false;
	}

	async function handleSaved(project: Project): Promise<void> {
		void billingStore.refresh({ maxAge: 0 }).catch(() => {});
		void projectsStore.refresh(0).catch(() => {});
		await workspaceStore.adoptCreatedProject(project);
	}

	async function handleStop(id: string): Promise<void> {
		try {
			const slug = (projectsStore.list ?? []).find((p) => p.id === id)?.slug;
			if (slug && workspaceHost.transport?.api?.runLifecycle) {
				// The host stops its own machines, so it also drops what it holds for them.
				await workspaceStore.runLifecycle(slug, 'stop');
			} else {
				await stopProject(id, true);
			}
			void projectsStore.refresh(0).catch(() => {});
			void billingStore.refresh({ maxAge: 0 }).catch(() => {});
		} catch (err) {
			toastApiError(err, 'Could not stop the machine.');
		}
	}

	async function createStandalone(body: {
		name: string;
		class: string;
		repo?: string;
	}): Promise<void> {
		await workspaceStore.createMachine({
			name: body.name,
			size: body.class as CreateMachineRequest['size'],
			...(body.repo ? { repo: body.repo } : undefined)
		});
	}
</script>

<svelte:window onfocus={onWindowFocus} />

{#if account}
	<NoPlanStartDialog
		open={gateOpen}
		{cloudTrial}
		ownTrialDays={billingStore.me?.billing.own_trial?.ends_at
			? 0
			: (billingStore.me?.billing.own_trial?.days ?? 0)}
		waitingHost={gateHosts?.find((h) => h.state === 'registering')?.name}
		returnPath="/workspace"
		link={workspaceDashboardLink}
		onstarted={() => (trialJustStarted = true)}
		onclose={close}
	/>
{/if}

<NewMachineForm
	open={formOpen}
	title="New machine"
	{taken}
	room={account ? planRoom(billingStore.mode, billingStore.info, projectsStore.list) : undefined}
	machines={account ? (projectsStore.list ?? []) : []}
	runtime={account ? billingStore.me?.new_machine_runtime : undefined}
	hostedAllowed={!account || billingStore.me?.billing.plan !== 'own'}
	cloudTrial={account ? cloudTrial : null}
	returnPath="/workspace"
	standalone={account ? undefined : createStandalone}
	link={workspaceDashboardLink}
	onstop={(id) => void handleStop(id)}
	onsaved={(p) => void handleSaved(p)}
	oncancel={close}
/>
