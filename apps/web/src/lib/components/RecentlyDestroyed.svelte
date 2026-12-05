<!-- "Recently destroyed" on /projects (DECISIONS I-167): every destroyed
     project that still has a snapshot, when that snapshot goes, and a
     Restore that brings it back as a new project. The CLI's `repose
     projects --destroyed` and `repose restore NAME` are the same list and
     the same route. -->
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
		timeLeft
	} from '$lib/destroyed';
	import type { DestroyedProject } from '$lib/api/types';
	import RestoreNameForm from '$lib/components/RestoreNameForm.svelte';
	import { focusAfterRender } from '$lib/focus';

	let {
		destroyed,
		hasMore = false,
		onmore,
		liveSlugs,
		onrestored
	}: {
		destroyed: DestroyedProject[];
		/** The api has rows past `destroyed`; onmore fetches the next page (I-420). */
		hasMore?: boolean;
		onmore?: () => Promise<void>;
		liveSlugs: string[];
		onrestored?: () => void;
	} = $props();

	// The row whose name field is open, the name in it, and why the api
	// refused it last time.
	let openFor = $state<string | undefined>(undefined);
	let name = $state('');
	let nameError = $state<string | undefined>(undefined);
	let busy = $state(false);

	// The newest first, then more on request (DECISIONS I-333). The count
	// survives the list's refreshes, so a poll never folds it back.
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
		openFor = d.id;
		name = defaultRestoreName(d, liveSlugs);
		nameError = undefined;
	}

	/** Close the name field and give focus back to the row's Restore button. */
	function close(d: DestroyedProject) {
		openFor = undefined;
		void focusAfterRender(`restore-open-${d.id}`);
	}

	async function restore(d: DestroyedProject, restoreName: string) {
		busy = true;
		nameError = undefined;
		try {
			const res = await restoreProject({ project_id: d.id, name: restoreName });
			toast.success(
				`Restoring ${res.name} from its snapshot of ${dateTime(res.snapshot_created_at)}.`
			);
			openFor = undefined;
			onrestored?.();
			await goto(resolve('/projects/[id]', { id: res.project_id }));
		} catch (err) {
			if (
				err instanceof ApiError &&
				err.code === 'conflict' &&
				err.detail?.reason === 'name_taken'
			) {
				nameError = `A project called ${String(err.detail?.name ?? name)} already exists; pick another name.`;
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
			<h2 id="recently-destroyed" class="hk-h2-app">Recently destroyed</h2>
		</div>
		<!-- One tbody per project, so the name field a Restore opens sits in
		     the project's own group, on a row of its own under it. -->
		<table class="hk-table dtable">
			<thead class="max-sm:sr-only">
				<tr>
					<th scope="col">Project</th>
					<th scope="col" class="hidden md:table-cell">Size</th>
					<th scope="col" class="hidden sm:table-cell">Destroyed</th>
					<th scope="col" class="hidden lg:table-cell">Snapshot</th>
					<th scope="col" class="hidden sm:table-cell">Kept until</th>
					<th scope="col"><span class="hk-sr">Actions</span></th>
				</tr>
			</thead>
			{#each visible as d (d.id)}
				{@const until = d.restorable_until ? dateOnly(d.restorable_until) : ''}
				<tbody data-testid="destroyed-row">
					<tr class:dopen={openFor === d.id}>
						<td class="dname">
							<span class="dname-line">
								<span class="dname-text" title={d.name}>{d.name}</span>
								{#if !d.name_free}
									<span class="hk-badge hk-badge--outline">name in use</span>
								{/if}
							</span>
							<!-- Below sm the other columns are not drawn; their figures
							     go under the name, the date it is kept until on a line
							     of its own. -->
							<span class="dsub block sm:hidden">
								<!-- No size for one that ran on a host of the account's
								     own (I-1654). -->
								{#if d.sized !== false}<span class="hk-mono">{d.class}</span> ·
								{/if}destroyed {relativeTime(d.destroyed_at)}
								{#if d.gone_with_host}
									<span class="block">gone with removed host {d.gone_with_host}</span>
								{:else if until}
									<span class="block whitespace-nowrap"
										>until {until} · {timeLeft(d.restorable_until)}</span
									>
								{/if}
							</span>
						</td>
						<td class="hidden whitespace-nowrap md:table-cell" data-testid="destroyed-size">
							{#if d.sized === false}<span class="muted">-</span>{:else}<span class="hk-mono"
									>{d.class}</span
								>{/if}
						</td>
						<td class="muted hidden whitespace-nowrap sm:table-cell">
							<time datetime={d.destroyed_at} title={dateTime(d.destroyed_at)}
								>{relativeTime(d.destroyed_at)}</time
							>
						</td>
						<td class="muted hidden whitespace-nowrap lg:table-cell">
							{dateTime(d.snapshot.created_at)}
							<span aria-hidden="true">·</span>
							{bytes(d.snapshot.bytes)}
						</td>
						<td class="hidden whitespace-nowrap sm:table-cell">
							{#if d.gone_with_host}
								<!-- Kept on a host of the account's own that was removed,
								     which deleted it (I-1546): nothing to restore. -->
								<span class="muted">gone with removed host {d.gone_with_host}</span>
							{:else if until}
								<span title={timeLeft(d.restorable_until)}>{until}</span>
							{/if}
						</td>
						<td class="dcell-action">
							{#if openFor !== d.id && !d.gone_with_host}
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
					{#if openFor === d.id}
						<tr>
							<td colspan="6" class="dform">
								<RestoreNameForm
									id={d.id}
									bind:value={name}
									error={nameError}
									{busy}
									onsubmit={(n) => void restore(d, n)}
									oncancel={() => close(d)}
								/>
							</td>
						</tr>
					{/if}
				</tbody>
			{/each}
		</table>
		{#if more > 0 || hasMore}
			<div class="dmore">
				<button
					type="button"
					class="hk-btn-ghost hk-btn-sm"
					disabled={loadingMore}
					onclick={showMore}
					>{loadingMore ? 'Loading…' : hasMore ? 'Show more' : `Show ${more} more`}</button
				>
				<span data-testid="destroyed-count"
					>{hasMore
						? `${visible.length} shown`
						: `${visible.length} of ${destroyed.length} shown`}</span
				>
			</div>
		{/if}
	</section>
{/if}

<style>
	/* The list's rows read as one line each, so a long list does not take
	   the page; the last row closes with a hairline. */
	.dtable {
		border-bottom: 1px solid var(--hk-hairline);
	}
	.dtable tbody + tbody tr:first-child td {
		border-top: 1px solid var(--hk-hairline);
	}
	.dname-line {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.25rem 0.5rem;
	}
	.dname-text {
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.dsub {
		margin-top: 0.125rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.muted {
		color: var(--hk-text-3);
	}
	/* From lg the name takes what the figures leave and a long one ends in
	   an ellipsis, so a row stays one line; the form under it shows it whole. */
	@media (min-width: 1024px) {
		.dtable td.dname {
			width: 100%;
			max-width: 0;
		}
		.dname-line {
			flex-wrap: nowrap;
		}
		.dname-text {
			min-width: 0;
			overflow: hidden;
			text-overflow: ellipsis;
			white-space: nowrap;
		}
	}
	/* The row whose name field is open and the field's row read as one. */
	.dtable tr.dopen td {
		padding-bottom: 0.25rem;
	}
	.dtable td.dform {
		padding-top: 0.25rem;
		padding-bottom: 0.875rem;
		border-top: 0;
	}
	.dtable td.dcell-action {
		width: 1px;
		padding-block: 0.375rem;
		white-space: nowrap;
		text-align: right;
	}
	.dcell-action .hk-btn-ghost {
		margin-right: -0.625rem;
	}
	.dmore {
		display: flex;
		align-items: baseline;
		gap: 0.75rem;
		margin-top: 0.5rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.dmore .hk-btn-ghost {
		margin-left: -0.625rem;
	}
	/* Forced colours draw a ghost's border: keep it inside the frame. */
	@media (forced-colors: active) {
		.dcell-action .hk-btn-ghost,
		.dmore .hk-btn-ghost {
			margin-inline: 0;
		}
	}
</style>
