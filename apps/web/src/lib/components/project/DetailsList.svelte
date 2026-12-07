<!--
  What a project is built from and when things happened to it (I-837), as
  read-back rows: its repository, its base (and whether base updates are
  held), the config revision it runs and whether that built, the agent a
  bare `repose run` opens, herdr while a stopped machine starts on it next
  (I-502), when it was created, when a temporary one is destroyed (with Keep, as `repose keep`
  does), and when it last took a snapshot. A fact the project does not
  have is left out.
-->
<script lang="ts">
	import { resolve } from '$app/paths';
	import { dateTime, normalizeRemoteDisplay, relativeTime } from '$lib/format';
	import type { Project, Revision } from '$lib/api/types';

	let {
		project,
		revision,
		/** Keeps a temporary machine; absent where the section is read-only. */
		onkeep
	}: { project: Project; revision?: Revision; onkeep?: () => Promise<void> } = $props();

	let keeping = $state(false);

	async function keep() {
		if (keeping || !onkeep) return;
		keeping = true;
		try {
			await onkeep();
		} finally {
			keeping = false;
		}
	}
</script>

<section class="hk-section" aria-labelledby="details-title" data-testid="details-card">
	<div class="hk-section-head">
		<h2 id="details-title" class="hk-h2-app">Details</h2>
	</div>
	<dl class="details">
		{#if project.remote_url}
			<div>
				<dt>Repository</dt>
				<dd>{normalizeRemoteDisplay(project.remote_url)}</dd>
			</div>
		{/if}
		<div>
			<dt>Base</dt>
			<dd>
				<span class="hk-mono">{project.base_version}</span>{#if project.hold_base_updates}<span
						class="aside">&nbsp;· held</span
					>{/if}{#if project.pending_base_version}<span class="aside"
						>&nbsp;· <span class="hk-mono">{project.pending_base_version}</span> at restart</span
					>{/if}
			</dd>
		</div>
		<div>
			<dt>Config</dt>
			<dd class="config">
				{#if revision}
					<span class="status"
						>{#if revision.status === 'failed'}<span class="hk-dot hk-dot--err" aria-hidden="true"
							></span>{/if}{revision.status}</span
					>
					<span class="aside" title={dateTime(revision.created_at)}
						>{relativeTime(revision.created_at)}</span
					>
				{/if}
				<a href={resolve('/projects/[id]/config', { id: project.id })} class="hk-link view-link"
					>View</a
				>
			</dd>
		</div>
		{#if project.agent_default}
			<div>
				<dt>Default agent</dt>
				<dd>{project.agent_default}</dd>
			</div>
		{/if}
		{#if project.multiplexer === 'herdr' && project.state === 'stopped'}
			<!-- The stored multiplexer is the next start's (I-502, I-509): a
			     running machine may still run tmux until it stops. -->
			<div>
				<dt>Multiplexer</dt>
				<dd>herdr</dd>
			</div>
		{/if}
		<div>
			<dt>Created</dt>
			<dd class="num" title={dateTime(project.created_at)}>{relativeTime(project.created_at)}</dd>
		</div>
		{#if project.expires_at}
			<div data-testid="details-expires">
				<dt>Expires</dt>
				<dd class="expires num">
					<span>{dateTime(project.expires_at)}</span>
					{#if onkeep}
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm keep"
							aria-disabled={keeping ? 'true' : undefined}
							onclick={keep}>{keeping ? 'Keeping…' : 'Keep'}</button
						>
					{/if}
				</dd>
			</div>
		{/if}
		{#if project.last_snapshot_at}
			<div>
				<dt>Last snapshot</dt>
				<dd class="num" title={dateTime(project.last_snapshot_at)}>
					{relativeTime(project.last_snapshot_at)}
				</dd>
			</div>
		{/if}
	</dl>
</section>

<style>
	.details {
		margin: 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.details > div {
		display: grid;
		grid-template-columns: 6.75rem minmax(0, 1fr);
		gap: 0.25rem 0.75rem;
		align-items: baseline;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.details dt {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.details dd {
		margin: 0;
		min-width: 0;
		font-size: 0.8125rem;
		color: var(--hk-text);
		overflow-wrap: anywhere;
	}
	.num {
		font-variant-numeric: tabular-nums;
	}
	.aside {
		color: var(--hk-text-3);
	}
	.config {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 0.4375rem;
	}
	.status {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--hk-text-2);
	}
	.expires {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.5rem;
	}
	.keep {
		margin-block: -0.375rem;
		margin-right: -0.5rem;
	}
	/* On a surface the head and the surface's edge close the list: rules run
	   between its rows only (system.md "Surfaces"). */
	:global(.hk-well) .details {
		border-top: 0;
	}
	:global(.hk-well) .details > div:first-child {
		padding-top: 0;
	}
	:global(.hk-well) .details > div:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.view-link {
			display: inline-flex;
			align-items: center;
			min-height: 2.75rem;
			margin-block: -0.6875rem;
		}
	}
	@media (forced-colors: active) {
		.keep {
			margin-inline: 0;
		}
	}
</style>
