<!--
  A project's snapshots on its Snapshots tab, newest first (I-837, I-841):
  scannable human dates with a Latest badge on the newest row, size, reason,
  and expiry only when at least one snapshot expires. Restore… opens a
  Dialog offering both Restore as new and Restore over this disk.
-->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import { bytes, clockTime, dateTime, relativeTime, timeUntil } from '$lib/format';
	import { checkProjectName, savedAsPreview } from '$lib/names';
	import type { Project, Snapshot } from '$lib/api/types';

	let {
		project,
		snapshots,
		busy = false,
		creating = false,
		restoring = false,
		oncreate,
		onrestore
	}: {
		project: Project;
		snapshots: Snapshot[];
		/** Another operation runs: every action waits. */
		busy?: boolean;
		creating?: boolean;
		restoring?: boolean;
		oncreate: () => void;
		/** true once restored; a string is why the api refused the new name; false otherwise. */
		onrestore: (snapshotId: string, asNew?: string) => Promise<boolean | string>;
	} = $props();

	const SNAPSHOTS_SHOWN = 8;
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

	let all = $state(false);
	let openId = $state<string | undefined>(undefined);
	let newName = $state('');
	let newError = $state<string | undefined>(undefined);
	let newNameField = $state<HTMLInputElement | undefined>(undefined);
	let overWord = $state('');
	let kind = $state<'over' | 'new' | undefined>(undefined);

	let newNameCheck = $derived(checkProjectName(newName));
	let newNameSavedAs = $derived(savedAsPreview(newName, newNameCheck));

	let shown = $derived(all ? snapshots : snapshots.slice(0, SNAPSHOTS_SHOWN));
	let openSnap = $derived(openId ? snapshots.find((s) => s.id === openId) : undefined);

	function open(snapshotId: string) {
		openId = snapshotId;
		newName = `${project.slug}-restored`;
		newError = undefined;
		overWord = '';
	}

	function close() {
		openId = undefined;
		newError = undefined;
		overWord = '';
	}

	async function restore(snapshotId: string, asNew?: string) {
		newError = undefined;
		kind = asNew ? 'new' : 'over';
		const got = await onrestore(snapshotId, asNew);
		if (got === true) {
			openId = undefined;
			newName = '';
			overWord = '';
		} else if (typeof got === 'string') {
			newError = got;
		}
	}

	/** Why it was taken, as words: "on stop", "scheduled", "by you". */
	function why(reason: string): string {
		if (reason === 'stop') return 'on stop';
		if (reason === 'manual') return 'by you';
		return reason;
	}

	function expiry(s: Snapshot): string {
		if (s.gone_with_host) return `gone with removed host ${s.gone_with_host}`;
		const end = project.expires_at;
		if (end && (!s.expires_at || Date.parse(end) <= Date.parse(s.expires_at))) {
			const left = timeUntil(end);
			return left ? `with the machine, in ${left}` : 'with the machine';
		}
		if (!s.expires_at) return 'never';
		const left = timeUntil(s.expires_at);
		return left ? `in ${left}` : 'expired';
	}

	/** Show the Expires column only when at least one snapshot actually expires. */
	let showExpiry = $derived(snapshots.some((s) => expiry(s) !== 'never'));

	/** Human-scannable date ("Dec 5, 16:40" this year, "Dec 5, 2025" otherwise). */
	function shortDate(iso: string): string {
		const d = new Date(iso);
		const sameYear = d.getFullYear() === new Date().getFullYear();
		return sameYear
			? `${MONTHS[d.getMonth()]} ${d.getDate()}, ${clockTime(iso)}`
			: `${MONTHS[d.getMonth()]} ${d.getDate()}, ${d.getFullYear()}`;
	}
</script>

{#snippet create()}
	<button
		type="button"
		class="hk-btn hk-btn-sm"
		aria-disabled={busy ? 'true' : undefined}
		onclick={() => !busy && oncreate()}
	>
		{creating ? 'Snapshotting…' : 'Create snapshot'}
	</button>
{/snippet}

<section
	class="hk-section snaps-section"
	aria-labelledby="snapshots-title"
	data-testid="snapshots-card"
>
	<!-- The tab already says Snapshots; keep the heading for screen readers. -->
	<h2 id="snapshots-title" class="hk-sr">Snapshots</h2>

	{#if snapshots.length === 0}
		<div class="hk-empty-row">
			<span>No snapshots yet.</span>
			{@render create()}
		</div>
	{:else}
		<div class="toolbar">
			<span class="head-count"
				>{snapshots.length} {snapshots.length === 1 ? 'snapshot' : 'snapshots'}</span
			>
			{@render create()}
		</div>

		<table class="hk-table snaps">
			<thead>
				<tr>
					<th scope="col" class="c-taken">Taken</th>
					<th scope="col" class="hk-num-col c-size hidden sm:table-cell">Size</th>
					<th scope="col" class="c-why hidden sm:table-cell">Reason</th>
					{#if showExpiry}
						<th scope="col" class="hidden sm:table-cell">Expires</th>
					{/if}
					<th scope="col" class="act"><span class="hk-sr">Restore</span></th>
				</tr>
			</thead>
			<tbody>
				{#each shown as s, i (s.id)}
					{@const exp = expiry(s)}
					<tr data-testid="snapshot-row">
						<td class="taken">
							<div class="taken-main">
								<span class="num taken-date" title={dateTime(s.created_at)}
									>{shortDate(s.created_at)}</span
								>
								{#if i === 0}
									<span class="latest-tag">Latest</span>
								{:else}
									<span class="age hidden sm:inline">{relativeTime(s.created_at)}</span>
								{/if}
							</div>
							<span class="sub block sm:hidden"
								>{bytes(s.bytes)} · {why(s.reason)}{#if exp !== 'never'}
									·
									<span title={s.expires_at ? dateTime(s.expires_at) : undefined}
										>{s.expires_at && !s.gone_with_host && !project.expires_at
											? `expires ${exp}`
											: exp}</span
									>{/if}</span
							>
						</td>
						<td class="hk-num-col num hidden whitespace-nowrap sm:table-cell">{bytes(s.bytes)}</td>
						<td class="muted hidden sm:table-cell">{why(s.reason)}</td>
						{#if showExpiry}
							<td class="muted num hidden whitespace-nowrap sm:table-cell">
								<span title={s.expires_at ? dateTime(s.expires_at) : undefined}>{exp}</span>
							</td>
						{/if}
						<td class="act">
							{#if !s.gone_with_host}
								<button
									type="button"
									id={`restore-${s.id}`}
									class="hk-btn-ghost hk-btn-sm"
									disabled={busy}
									onclick={() => open(s.id)}>Restore…</button
								>
							{/if}
						</td>
					</tr>
				{/each}
			</tbody>
		</table>

		{#if snapshots.length > SNAPSHOTS_SHOWN}
			<button
				type="button"
				class="hk-btn-ghost hk-btn-sm toggle"
				aria-expanded={all}
				data-testid="snapshots-toggle"
				onclick={() => (all = !all)}>{all ? 'Show fewer' : `Show all ${snapshots.length}`}</button
			>
		{/if}
	{/if}

	<Dialog
		open={!!openSnap}
		title="Restore snapshot"
		description={openSnap
			? `Taken ${shortDate(openSnap.created_at)} · ${bytes(openSnap.bytes)}`
			: undefined}
		size="sm"
		testid="restore-confirm"
		onclose={close}
	>
		{#if openSnap}
			<div class="restore-stack">
				<form
					class="restore-block"
					onsubmit={(e) => {
						e.preventDefault();
						if (busy) return;
						const checked = checkProjectName(newName);
						if (checked.error) {
							newError = checked.error;
							newNameField?.focus();
							return;
						}
						void restore(openSnap.id, checked.value);
					}}
				>
					<h3 class="restore-h">Restore as a new project</h3>
					<p class="restore-p">You keep {project.slug} as it is and create a second machine.</p>
					<div class="restore-field">
						<label class="hk-field-label" for="snap-new-name">Project name</label>
						<input
							id="snap-new-name"
							type="text"
							class="hk-input"
							autocomplete="off"
							spellcheck="false"
							data-autofocus
							bind:this={newNameField}
							bind:value={newName}
							oninput={() => (newError = undefined)}
							aria-invalid={newError ? 'true' : undefined}
							aria-describedby={newError
								? 'snap-new-name-error'
								: newNameSavedAs
									? 'snap-new-name-saved'
									: undefined}
						/>
						{#if newError}
							<p id="snap-new-name-error" class="hk-field-error" role="alert">{newError}</p>
						{:else if newNameSavedAs}
							<p id="snap-new-name-saved" class="hk-field-help">
								Saved as <span class="hk-mono">{newNameSavedAs}</span>
							</p>
						{/if}
					</div>
					<div>
						<button
							type="submit"
							class="hk-btn hk-btn-sm"
							disabled={busy || !newName.trim()}
							aria-busy={restoring && kind === 'new' ? 'true' : undefined}
						>
							{restoring && kind === 'new' ? 'Restoring…' : 'Restore as new'}
						</button>
					</div>
				</form>

				<div class="restore-block restore-block--sep">
					<h3 class="restore-h">Restore over {project.slug}</h3>
					{#if project.state === 'stopped'}
						<p class="restore-p">
							You overwrite {project.slug}'s disk. Anything written since
							<span class="whitespace-nowrap">{shortDate(openSnap.created_at)}</span> is lost.
						</p>
						<form
							class="restore-over"
							onsubmit={(e) => {
								e.preventDefault();
								if (!busy && overWord.trim() === project.slug) void restore(openSnap.id);
							}}
						>
							<div class="restore-field">
								<label class="hk-field-label" for="snap-over-word">
									Type <span class="slug">{project.slug}</span> to confirm
								</label>
								<input
									id="snap-over-word"
									type="text"
									class="hk-input"
									autocomplete="off"
									spellcheck="false"
									placeholder={project.slug}
									bind:value={overWord}
								/>
							</div>
							<div>
								<button
									type="submit"
									class="hk-btn-danger hk-btn-sm"
									class:hk-btn-danger--armed={overWord.trim() === project.slug}
									disabled={busy || overWord.trim() !== project.slug}
								>
									{restoring && kind === 'over' ? 'Restoring…' : `Restore over ${project.slug}`}
								</button>
							</div>
						</form>
					{:else}
						<p class="restore-p">Stop {project.slug} first to restore over it.</p>
					{/if}
				</div>
			</div>
		{/if}

		{#snippet footer()}
			<button type="button" class="hk-btn-secondary" onclick={close}>Close</button>
		{/snippet}
	</Dialog>
</section>

<style>
	.snaps-section {
		margin-top: 0;
	}
	.toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin-bottom: 0.625rem;
	}
	.head-count {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	@media (max-width: 639.98px) {
		.snaps thead {
			display: none;
		}
		.snaps tbody tr:first-child td {
			border-top: 1px solid var(--hk-hairline);
		}
	}
	@media (min-width: 640px) {
		.snaps {
			table-layout: fixed;
		}
		.snaps .c-taken {
			width: 17rem;
		}
		.snaps .c-size {
			width: 6.5rem;
			padding-right: 2rem;
		}
		.snaps th.act {
			width: 6.5rem;
		}
	}
	.snaps {
		border-bottom: 1px solid var(--hk-hairline);
	}
	.snaps td {
		font-size: 0.875rem;
	}
	.taken-main {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		flex-wrap: wrap;
	}
	.taken-date {
		font-weight: 500;
		color: var(--hk-text);
	}
	.latest-tag {
		display: inline-flex;
		align-items: center;
		height: 1.1875rem;
		padding: 0 0.375rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface-2);
		font-size: 0.6875rem;
		font-weight: 500;
		color: var(--hk-text-2);
	}
	.age {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.num {
		font-variant-numeric: tabular-nums;
	}
	.muted {
		color: var(--hk-text-3);
		font-size: 0.8125rem;
	}
	.sub {
		margin-top: 0.125rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.snaps .act {
		width: 1px;
		text-align: right;
		white-space: nowrap;
	}
	.snaps td.act {
		padding-block: 0.375rem;
	}
	.act .hk-btn-ghost {
		margin-right: -0.5rem;
	}
	.toggle {
		margin: 0.5rem 0 0 -0.5rem;
	}

	/* ---- Restore sheet ---- */
	.restore-stack {
		display: flex;
		flex-direction: column;
		gap: 1.25rem;
	}
	.restore-block {
		display: flex;
		flex-direction: column;
		gap: 0.625rem;
	}
	.restore-block--sep {
		padding-top: 1.25rem;
		border-top: 1px solid var(--hk-hairline);
	}
	.restore-h {
		margin: 0;
		font-family: var(--hk-font-sans);
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.restore-p {
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.45;
		color: var(--hk-text-2);
	}
	.restore-field {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
	}
	.restore-field .hk-field-help {
		margin: 0;
	}
	.restore-over {
		display: flex;
		flex-direction: column;
		gap: 0.625rem;
	}
	.slug {
		font-family: var(--hk-font-mono);
		color: var(--hk-text);
	}

	@media (forced-colors: active) {
		.act .hk-btn-ghost {
			margin-inline: 0;
		}
	}
</style>
