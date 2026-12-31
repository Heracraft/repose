<!--
  "Recently destroyed" on /projects (DECISIONS I-167): every destroyed project
  that still has a snapshot, when that snapshot goes, and a Restore action that
  opens the shared Dialog instead of expanding inline inside the table.
-->
<script lang="ts">
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { restoreProject } from '$lib/api/client';
	import { ApiError, projectLimitText } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { bytes, dateOnly, dateTime, relativeTime } from '$lib/format';
	import {
		DESTROYED_FIRST,
		DESTROYED_STEP,
		defaultRestoreName,
		moreToShow,
		notRestoredText,
		timeLeft
	} from '$lib/destroyed';
	import type { DestroyedProject } from '$lib/api/types';
	import Dialog from '$lib/components/Dialog.svelte';
	import { focusAfterRender } from '$lib/focus';
	import { checkProjectName, savedAsPreview } from '$lib/names';

	let {
		destroyed,
		hasMore = false,
		onmore,
		liveSlugs,
		onrestored
	}: {
		destroyed: DestroyedProject[];
		hasMore?: boolean;
		onmore?: () => Promise<void>;
		liveSlugs: string[];
		onrestored?: () => void;
	} = $props();

	let openItem = $state<DestroyedProject | undefined>(undefined);
	let name = $state('');
	let nameError = $state<string | undefined>(undefined);
	let busy = $state(false);
	let nameField = $state<HTMLInputElement | undefined>(undefined);
	let nameCheck = $derived(checkProjectName(name));
	let nameSavedAs = $derived(savedAsPreview(name, nameCheck));

	let shown = $state(DESTROYED_FIRST);
	let visible = $derived(destroyed.slice(0, shown));
	let more = $derived(moreToShow(shown, destroyed.length));
	let loadingMore = $state(false);

	async function showMore() {
		if (more < DESTROYED_STEP && hasMore && onmore) {
			loadingMore = true;
			try {
				await onmore();
			} catch (err) {
				toastApiError(err, 'Could not load more destroyed projects.');
				return;
			} finally {
				loadingMore = false;
			}
		}
		shown += DESTROYED_STEP;
	}

	function open(d: DestroyedProject) {
		openItem = d;
		name = defaultRestoreName(d, liveSlugs);
		nameError = undefined;
	}

	function close() {
		const id = openItem?.id;
		openItem = undefined;
		nameError = undefined;
		if (id) void focusAfterRender(`restore-open-${id}`);
	}

	async function submitRestore() {
		const d = openItem;
		if (!d || busy) return;
		const checked = checkProjectName(name);
		if (checked.error) {
			nameError = checked.error;
			nameField?.focus();
			return;
		}
		const restoreName = checked.value;
		busy = true;
		nameError = undefined;
		try {
			const res = await restoreProject({ project_id: d.id, name: restoreName });
			const left = notRestoredText(res.not_restored);
			toast.success(
				`Restoring ${res.name} from its snapshot of ${dateTime(res.snapshot_created_at)}.`,
				left ? { description: left } : undefined
			);
			openItem = undefined;
			onrestored?.();
			await goto(resolve('/projects/[id]', { id: res.project_id }));
		} catch (err) {
			if (
				err instanceof ApiError &&
				err.code === 'conflict' &&
				err.detail?.reason === 'name_taken'
			) {
				nameError = `A project called ${String(err.detail?.name ?? restoreName)} already exists; pick another name.`;
			} else if (err instanceof ApiError && err.code === 'invalid' && !projectLimitText(err)) {
				nameError = err.message;
			} else {
				toastApiError(err, 'Could not restore the project.');
			}
		} finally {
			busy = false;
		}
	}
</script>

{#if destroyed.length > 0}
	<section class="hk-section" aria-labelledby="recently-destroyed">
		<div class="hk-section-head">
			<h2 id="recently-destroyed" class="hk-h2-app">
				Recently destroyed <span class="hk-count">{destroyed.length}{hasMore ? '+' : ''}</span>
			</h2>
		</div>
		<table class="hk-table hk-list dtable">
			<thead>
				<tr>
					<th scope="col">Project</th>
					<th scope="col" class="hk-cell-fit hk-desk c-size">Size</th>
					<th scope="col" class="hk-cell-fit hk-desk">Destroyed</th>
					<th scope="col" class="hk-cell-fit hk-desk c-snap">Snapshot</th>
					<th scope="col" class="hk-cell-fit hk-desk">Kept until</th>
					<th scope="col" class="hk-cell-act"><span class="hk-sr">Actions</span></th>
				</tr>
			</thead>
			<tbody>
				{#each visible as d (d.id)}
					{@const until = d.restorable_until ? dateOnly(d.restorable_until) : ''}
					{@const left = d.restorable_until ? timeLeft(d.restorable_until) : ''}
					<tr data-testid="destroyed-row">
						<td class="hk-cell-name">
							<span class="dname-line">
								<span class="dname-text" title={d.name}>{d.name}</span>
								{#if !d.name_free}
									<span class="hk-badge hk-badge--outline">name in use</span>
								{/if}
							</span>
							<span class="hk-row-sub">
								{#if d.sized !== false}{d.class}&nbsp;·&#32;{/if}destroyed {relativeTime(
									d.destroyed_at
								)}{#if d.gone_with_host}&nbsp;· gone with {d.gone_with_host}{:else if left}&nbsp;· {left}{/if}
							</span>
						</td>
						<td class="hk-cell-fit hk-desk c-size" data-testid="destroyed-size">
							{#if d.sized === false}<span class="muted">-</span>{:else}{d.class}{/if}
						</td>
						<td class="hk-cell-fit hk-desk">
							<time datetime={d.destroyed_at} title={dateTime(d.destroyed_at)}
								>{relativeTime(d.destroyed_at)}</time
							>
						</td>
						<td class="hk-cell-fit hk-desk c-snap">
							{dateTime(d.snapshot.created_at)}
							<span aria-hidden="true">·</span>
							{bytes(d.snapshot.bytes)}
						</td>
						<td class="hk-cell-fit hk-desk">
							{#if d.gone_with_host}
								<span class="muted">gone with removed host {d.gone_with_host}</span>
							{:else if until}
								<span title={left}>{until}</span>
							{/if}
						</td>
						<td class="hk-cell-act">
							{#if !d.gone_with_host}
								<button
									type="button"
									id={`restore-open-${d.id}`}
									class="hk-btn-ghost hk-btn-sm"
									disabled={busy}
									onclick={() => open(d)}>Restore…</button
								>
							{/if}
						</td>
					</tr>
				{/each}
			</tbody>
		</table>
		{#if more > 0 || hasMore}
			<div class="dmore">
				<button
					type="button"
					class="hk-btn-ghost hk-btn-sm"
					disabled={loadingMore}
					onclick={showMore}
					>{loadingMore
						? 'Loading…'
						: hasMore
							? `Show ${DESTROYED_STEP} more`
							: `Show ${more} more`}</button
				>
				<span data-testid="destroyed-count"
					>{hasMore ? `${visible.length} shown` : `${visible.length} of ${destroyed.length}`}</span
				>
			</div>
		{/if}
	</section>
{/if}

<Dialog
	open={!!openItem}
	title={openItem ? `Restore ${openItem.name}` : 'Restore project'}
	description={openItem
		? `Snapshot from ${dateTime(openItem.snapshot.created_at)} · ${bytes(openItem.snapshot.bytes)}`
		: undefined}
	size="sm"
	onsubmit={() => void submitRestore()}
	submitLabel="Restore"
	busyLabel="Restoring…"
	{busy}
	onclose={close}
>
	<div class="rfield">
		<label for="restore-destroyed-name" class="hk-field-label">Name for the restored project</label>
		<input
			id="restore-destroyed-name"
			class="hk-input hk-mono"
			autocomplete="off"
			spellcheck="false"
			data-autofocus
			bind:this={nameField}
			bind:value={name}
			oninput={() => (nameError = undefined)}
			aria-invalid={nameError ? 'true' : undefined}
			aria-describedby={nameError
				? 'restore-destroyed-error'
				: nameSavedAs
					? 'restore-destroyed-saved'
					: undefined}
		/>
		{#if nameError}
			<p id="restore-destroyed-error" class="hk-field-error">{nameError}</p>
		{:else if nameSavedAs}
			<p id="restore-destroyed-saved" class="hk-field-help">
				Saved as <span class="hk-mono">{nameSavedAs}</span>
			</p>
		{/if}
	</div>
</Dialog>

<style>
	.dname-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.125rem var(--hk-s2);
	}
	.dname-text {
		font-feature-settings: normal;
	}
	.muted {
		color: var(--hk-text-3);
	}
	/* The snapshot's own date and the size give way before the rest. */
	@container dash (max-width: 43.99rem) {
		.dtable :is(th, td).c-snap {
			display: none;
		}
	}
	@container dash (max-width: 37.99rem) {
		.dtable :is(th, td).c-size {
			display: none;
		}
	}
	.dmore {
		display: flex;
		align-items: center;
		gap: var(--hk-s3);
		margin-top: var(--hk-s2);
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.dmore .hk-btn-ghost {
		margin-left: -0.625rem;
	}
	.rfield {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
	}
	@media (forced-colors: active) {
		.dmore .hk-btn-ghost {
			margin-inline: 0;
		}
	}
</style>
