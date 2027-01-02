<!--
  Change size, mounted once in WorkspaceShell and opened with changeSize.open().

  A size reaches a machine at its next start, so a running one restarts for it
  and every agent on it ends. What would refuse that start is asked before
  anything stops, when the dialog opens and again on the press (DECISIONS
  I-610). The api's answer still decides: a machine whose new size it refuses
  starts again at its old one.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '$lib/api/errors';
	import type { SizeClass } from '$lib/api/types';
	import { billingStore } from '$lib/billing.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import SizeCards from '$lib/components/projects/SizeCards.svelte';
	import { classMemoryGB } from '$lib/format';
	import { exceedsPlan, fits, freeGB, planRoom } from '$lib/planRoom';
	import { projectsStore } from '$lib/projects.svelte';
	import { withoutBillingURL } from '$lib/refusal';
	import { WorkspaceApiError } from '$lib/workspace/api';
	import { canChangeSize, changeSize } from '$lib/workspace/changeSize.svelte';
	import { changeSizeDescription, countActiveThreadsForMachine } from '$lib/workspace/confirmCopy';
	import { workspaceDashboardLink } from '$lib/workspace/dashboardLink';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { Machine } from '$lib/workspace/types';

	/** The machine as it was on the press. The dialog shows it until the change ends. */
	let changing = $state.raw<Machine | undefined>(undefined);
	let chosen = $state<SizeClass | undefined>(undefined);
	let error = $state('');
	let planRefusal = $state(false);
	// Read when the dialog opens: a host's answer is not reactive.
	let account = $state(false);

	const busy = $derived(changing !== undefined);
	const live = $derived(workspaceStore.machines.find((m) => m.slug === changeSize.slug));
	const machine = $derived(changing ?? live);
	const name = $derived(machine?.name || machine?.slug || '');
	const running = $derived(machine?.state === 'running');
	/** The plan beside this machine, whose own memory is free for its new size. A machine on a
	 * host of the account's own counts nothing against the plan. */
	const room = $derived(
		account && machine && !machine.host_name
			? planRoom(
					billingStore.mode,
					billingStore.info,
					projectsStore.list?.filter((p) => p.slug !== machine.slug)
				)
			: undefined
	);
	/** The new size: not the one it has, and not one the plan turns out not to hold. */
	const picked = $derived(
		chosen && chosen !== machine?.size && !exceedsPlan(room, chosen) ? chosen : undefined
	);
	/** A start asks the plan for the whole size, a stopped machine only for a bigger one. */
	const noRoom = $derived(
		picked !== undefined &&
			!fits(room, picked) &&
			(running || classMemoryGB(picked) > classMemoryGB(machine?.size ?? ''))
	);
	/** After a failed payment a machine keeps running, and one that stops cannot start again. */
	const unpaid = $derived(running && account && billingStore.mode === 'past_due');
	const inTheWay = $derived((room?.holders ?? []).map((h) => h.name || h.slug));
	/** A press would change the size now. */
	const ready = $derived(
		!busy &&
			picked !== undefined &&
			!noRoom &&
			!unpaid &&
			canChangeSize(machine) &&
			!workspaceStore.restartingMachine
	);

	async function readPlan(maxAge: number): Promise<void> {
		await Promise.all([
			billingStore.refresh({ maxAge }).catch(() => {}),
			projectsStore.refresh(maxAge)
		]);
	}

	function close(): void {
		if (!busy) changeSize.close();
	}

	$effect(() => {
		if (!changeSize.slug) return;
		return untrack(() => {
			chosen = undefined;
			error = '';
			planRefusal = false;
			account = workspaceMode.hasAccount;
			if (account) void readPlan(5_000);
			return transientOverlayRegistry.register(close);
		});
	});

	// A machine destroyed meanwhile has no size to change.
	$effect(() => {
		if (changeSize.slug && !machine) changeSize.close();
	});

	async function change(): Promise<void> {
		if (!live || busy) return;
		const { slug } = live;
		changing = live;
		error = '';
		planRefusal = false;
		try {
			if (account) await readPlan(0);
			if (!picked || noRoom || unpaid) return;
			await workspaceStore.changeMachineSize(slug, picked);
			changeSize.close();
		} catch (err) {
			planRefusal =
				(err instanceof WorkspaceApiError || err instanceof ApiError) &&
				err.code === 'payment_required';
			error = withoutBillingURL(formatWorkspaceError(err, 'Could not change the size.'));
		} finally {
			changing = undefined;
		}
	}
</script>

<!-- In the browser this page stops and starts the machine, so leaving would strand it off.
     Repose Desktop's daemon finishes without the window. -->
<svelte:window
	onbeforeunload={(e) => {
		if (busy && workspaceHost.kind !== 'desktop') e.preventDefault();
	}}
/>

<Dialog
	open={Boolean(machine)}
	title={`Change size of ${name}`}
	description={changeSizeDescription(
		name,
		running,
		countActiveThreadsForMachine(workspaceStore.threads, machine?.slug ?? '')
	)}
	submitLabel={running ? 'Change and restart' : 'Change size'}
	tone={running && ready ? 'danger' : 'primary'}
	{busy}
	busyLabel="Changing size…"
	submitDisabled={!busy && !ready}
	submitTestId="change-size-submit"
	testid="change-size"
	onconfirm={() => void change()}
	onclose={close}
>
	{#if machine}
		<div class="cs-stack">
			<div class="cs-field" role="radiogroup" aria-labelledby="cs-label" aria-describedby="cs-now">
				<div class="cs-label-row">
					<span id="cs-label" class="hk-field-label">Size</span>
					<span id="cs-now" class="cs-hint">
						Now {machine.size}{#if room}&nbsp;· room for {freeGB(room)} GB on your plan{/if}
					</span>
				</div>
				<SizeCards
					name="cs-size"
					value={picked ?? machine.size}
					{room}
					disabled={busy}
					onpick={(size) => {
						chosen = size;
						error = '';
						planRefusal = false;
					}}
				/>
			</div>

			{#if unpaid && !busy}
				<p class="cs-note" role="status" data-testid="change-size-unpaid">
					Your last payment failed, so {name} could not start again after the change.
					<a class="hk-link" {...workspaceDashboardLink('/billing')}>Update your card</a> first.
				</p>
			{:else if noRoom && !busy}
				<p class="cs-note" role="status" data-testid="change-size-room">
					{picked === 'xl' ? 'An' : 'A'}
					{picked} machine needs {classMemoryGB(picked ?? '')} GB and your plan has room for {freeGB(
						room
					)} GB. Shut down or freeze {inTheWay.length > 2
						? 'another machine'
						: inTheWay.join(' or ')} first, or
					<a class="hk-link" {...workspaceDashboardLink('/billing')}>choose a bigger plan</a>.
				</p>
			{/if}

			{#if error}
				<p class="hk-field-error" role="alert" data-testid="change-size-error">
					{error}
					{#if planRefusal}
						<a class="hk-link" {...workspaceDashboardLink('/billing')}>Open billing</a>
					{/if}
				</p>
			{/if}
		</div>
	{/if}
</Dialog>

<style>
	.cs-stack {
		display: flex;
		flex-direction: column;
		gap: 1rem;
	}
	.cs-field {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
		min-width: 0;
	}
	.cs-label-row {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.5rem;
	}
	.cs-label-row .hk-field-label {
		margin: 0;
		padding: 0;
	}
	.cs-hint {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.cs-note {
		margin: 0;
		padding: 0.75rem 0.875rem;
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
		font-size: 0.8125rem;
		line-height: 1.45;
		color: var(--hk-text-2);
	}
</style>
