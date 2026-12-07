<!--
  The account's secrets, Settings > Secrets (DECISIONS I-697, I-841). The
  reference list for round 3 (system.md "Rows" and "Dialog"): a form-width
  column, the rule and the tab's one primary on the head line, the shared
  hk-list rows, Add secret in a Dialog and Delete in a ConfirmDialog.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { listAccountSecrets, putAccountSecret, deleteAccountSecret } from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { errorText } from '$lib/api/errors';
	import SecretDialog from '$lib/components/SecretDialog.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { clockTime, dateTime, dayLabel } from '$lib/format';
	import { clock } from '$lib/clock.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import { focusAfterRender } from '$lib/focus';
	import type { SecretMeta } from '$lib/api/types';

	let secrets = $state<SecretMeta[] | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let adding = $state(false);
	let deleting = $state<string | undefined>(undefined);
	let confirming = $state<string | undefined>(undefined);

	const MONTHS = [
		'Jan',
		'Feb',
		'Mar',
		'Apr',
		'May',
		'Jun',
		'Jul',
		'Aug',
		'Sep',
		'Oct',
		'Nov',
		'Dec'
	];

	function updatedLabel(iso: string, nowMs: number): string {
		const now = new Date(nowMs);
		const d = new Date(iso);
		const day = dayLabel(iso, now);
		if (day === 'Today') return clockTime(iso);
		if (day === 'Yesterday') return `Yesterday ${clockTime(iso)}`;
		if (d.getFullYear() === now.getFullYear()) {
			return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${clockTime(iso)}`;
		}
		return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${d.getFullYear()}`;
	}

	async function load() {
		try {
			secrets = await listAccountSecrets();
			loadError = undefined;
		} catch (err) {
			if (secrets === undefined) loadError = loadErrorText(err, 'Could not load secrets.');
			else toastApiError(err, 'Could not load secrets.');
		}
	}

	onMount(() => {
		const stopClock = clock.use();
		void load();
		return () => stopClock();
	});

	async function onAdd(name: string, base64: string): Promise<string | undefined> {
		try {
			const res = await putAccountSecret(name, base64);
			const own = res?.overridden_by ?? [];
			toast.success(`Stored ${name} for every project.`, {
				description: own.length
					? `${own.join(', ')} ${own.length === 1 ? 'keeps its' : 'keep their'} own.`
					: undefined
			});
			adding = false;
			await load();
			void focusAfterRender('account-secret-add-open');
			return undefined;
		} catch (err) {
			return errorText(err, 'Could not store the secret.');
		}
	}

	function replaces(n: string): string | undefined {
		return secrets?.some((s) => s.name === n)
			? `You replace your account’s current ${n}.`
			: undefined;
	}

	function keep(n: string) {
		confirming = undefined;
		void focusAfterRender(`account-delete-${n}`);
	}

	async function onDelete(n: string) {
		if (deleting) return;
		deleting = n;
		const names = (secrets ?? []).map((s) => s.name);
		const at = names.indexOf(n);
		const after = [names[at + 1], names[at - 1]].filter(Boolean).map((m) => `account-delete-${m}`);
		try {
			await deleteAccountSecret(n);
			confirming = undefined;
			await load();
			void focusAfterRender(...after, 'account-secret-add-open');
		} catch (err) {
			toastApiError(err, 'Could not delete the secret.');
		} finally {
			deleting = undefined;
		}
	}
</script>

<!-- A name breaks after an underscore before anywhere else. -->
{#snippet secretName(n: string)}{#each n.split('_') as part, i (i)}{#if i > 0}_<wbr
			/>{/if}{part}{/each}{/snippet}

<section class="hk-col-form" id="secrets" aria-label="Account secrets">
	<div class="hk-section-head">
		<p>You give these to every project, except one that sets its own secret of the same name.</p>
		{#if secrets}
			<button
				type="button"
				id="account-secret-add-open"
				class="hk-btn hk-btn-sm"
				aria-haspopup="dialog"
				onclick={() => (adding = true)}>Add secret</button
			>
		{/if}
	</div>
	<LoadState
		status={secrets !== undefined ? 'ready' : loadError ? 'failed' : 'loading'}
		error={loadError}
		onretry={load}
		shape="rows"
	>
		{#if secrets && secrets.length === 0}
			<div class="hk-empty-row">
				<h3 class="hk-empty-title">You have no account secrets.</h3>
			</div>
		{:else if secrets}
			<table class="hk-table hk-list" data-testid="account-secrets" aria-label="Account secrets">
				<thead>
					<tr>
						<th scope="col">Name</th>
						<th scope="col" class="hk-cell-fit hk-desk">Updated</th>
						<th scope="col" class="hk-cell-act"><span class="hk-sr">Delete</span></th>
					</tr>
				</thead>
				<tbody>
					{#each secrets as s (s.name)}
						<tr>
							<td class="hk-cell-name">
								<span class="hk-mono">{@render secretName(s.name)}</span>
								<span class="hk-row-sub" title={dateTime(s.updated_at)}
									>{updatedLabel(s.updated_at, clock.now)}</span
								>
							</td>
							<td class="hk-cell-fit hk-desk" title={dateTime(s.updated_at)}
								>{updatedLabel(s.updated_at, clock.now)}</td
							>
							<td class="hk-cell-act">
								<button
									type="button"
									id={`account-delete-${s.name}`}
									class="hk-btn-ghost hk-btn-sm"
									aria-label={`Delete ${s.name}…`}
									onclick={() => (confirming = s.name)}>Delete…</button
								>
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}
	</LoadState>
</section>

<SecretDialog
	open={adding}
	mode="add"
	existing={replaces}
	fileTestId="account-secret-file-name"
	onsave={onAdd}
	onclose={() => {
		adding = false;
		void focusAfterRender('account-secret-add-open');
	}}
/>

{#if confirming}
	{@const targetName = confirming}
	<ConfirmDialog
		open={!!confirming}
		title={`Delete ${targetName}?`}
		description="You remove this secret from every project. A project with its own keeps that one."
		confirmLabel="Delete"
		cancelLabel="Keep it"
		tone="danger"
		busy={deleting === targetName}
		busyLabel="Deleting…"
		testid="confirm-delete-account-secret"
		onconfirm={() => onDelete(targetName)}
		onclose={() => keep(targetName)}
	/>
{/if}
