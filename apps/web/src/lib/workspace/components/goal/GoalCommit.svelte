<!--
  A step's proof that is a commit, in the right pane beside the goal's page:
  the subject, the files with their counts, and the patch. It closes as every
  right pane does.
-->
<script lang="ts">
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { patchLines, shortAge, type CommitProof } from '$lib/workspace/goals';
	import GoalHead from './GoalHead.svelte';

	let {
		sha,
		all = false,
		nowMs,
		load,
		isMobile = false,
		fullWidth = false,
		onToggleFullWidth,
		onClose,
		onOpenThread
	}: {
		sha: string;
		/** All a goal changed, not one commit. */
		all?: boolean;
		nowMs: number;
		load: () => Promise<CommitProof>;
		isMobile?: boolean;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
		/** The thread behind the commit, for when the machine cannot show it. */
		onOpenThread?: () => void;
	} = $props();

	let commit = $state<CommitProof | undefined>(undefined);
	let error = $state('');
	let short = $derived(sha.slice(0, 7));

	$effect(() => {
		void sha;
		commit = undefined;
		error = '';
		let live = true;
		load().then(
			(c) => {
				if (live) commit = c;
			},
			(err) => {
				if (live) error = formatWorkspaceError(err, all ? 'This machine could not show the changes.' : `This machine could not show commit ${sha.slice(0, 7)}.`);
			}
		);
		return () => {
			live = false;
		};
	});

	let patch = $derived(commit ? patchLines(commit.patch) : { lines: [], cut: false });

</script>

<section class="gc" aria-label={all ? 'All changes' : `Commit ${short}`} data-testid="goal-commit">
	{#if !isMobile}
		<GoalHead title={all ? 'All changes' : commit?.subject || `Commit ${short}`} {fullWidth} {onToggleFullWidth} {onClose} />
	{/if}
	<div class="gc-scroll ws-scroll">
		{#if error}
			<div class="gc-pad">
				<p class="gc-note">{error}</p>
				{#if onOpenThread}
					<button type="button" class="gc-btn ws-btn-sm ws-interactive" onclick={onOpenThread}>Open its thread</button>
				{/if}
			</div>
		{:else if !commit}
			<p class="gc-pad gc-note" aria-live="polite">Reading the changes…</p>
		{:else if all && commit.files.length === 0}
			<p class="gc-pad gc-note">Nothing is committed yet.</p>
		{:else}
			<div class="gc-pad">
				{#if isMobile && !all}<h3 class="gc-subject">{commit.subject}</h3>{/if}
				<p class="gc-meta ws-tabular">
					{#if !all}<span class="gc-sha">{short}</span>{/if}
					{#if commit.author_time}<time datetime={commit.author_time}>{shortAge(commit.author_time, nowMs)}</time>{/if}
					<span class="gc-add">+{commit.additions}</span>
					<span class="gc-del">-{commit.deletions}</span>
				</p>
				<ul class="gc-files" aria-label="Files changed">
					{#each commit.files as f (f.path)}
						<li class="gc-file">
							<span class="gc-path" title={f.path}>{f.path}</span>
							{#if f.binary}
								<span class="gc-count">binary</span>
							{:else}
								<span class="gc-count ws-tabular"><span class="gc-add">+{f.additions}</span> <span class="gc-del">-{f.deletions}</span></span>
							{/if}
						</li>
					{/each}
				</ul>
			</div>
			{#if patch.lines.length > 0}
				<pre class="gc-patch" aria-label="Patch">{#each patch.lines as line, i (i)}<span class="gc-line" data-kind={line.kind}>{line.text || ' '}
</span>{/each}</pre>
			{/if}
			{#if commit.truncated || patch.cut}
				<p class="gc-pad gc-note">{all ? 'There is more than this. The rest is not shown.' : 'The commit is longer than this. The rest is not shown.'}</p>
			{/if}
		{/if}
	</div>
</section>

<style>
	.gc {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		height: 100%;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}
	.gc-scroll {
		flex: 1 1 auto;
		min-height: 0;
		overflow: auto;
		overscroll-behavior: contain;
	}
	.gc-pad {
		padding: 14px 16px;
	}
	.gc-note {
		margin: 0;
		color: var(--ws-ink-2);
		line-height: 20px;
	}
	.gc-pad > .gc-btn {
		margin-top: 10px;
	}
	.gc-btn {
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink);
	}
	.gc-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gc-subject {
		margin: 0 0 6px;
		font-size: var(--ws-text-base);
		font-weight: 600;
		line-height: 22px;
		overflow-wrap: anywhere;
	}
	.gc-meta {
		display: flex;
		flex-wrap: wrap;
		gap: 4px 12px;
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-3);
	}
	.gc-sha {
		font-family: var(--hk-font-mono);
		color: var(--ws-ink-2);
	}
	.gc-add {
		color: var(--ws-diff-add-ink);
	}
	.gc-del {
		color: var(--ws-diff-del-ink);
	}
	.gc-files {
		margin: 10px 0 0;
		padding: 0;
		list-style: none;
	}
	.gc-file {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		column-gap: 12px;
		align-items: baseline;
		padding: 3px 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
	}
	.gc-path {
		font-family: var(--hk-font-mono);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		direction: rtl;
		text-align: left;
	}
	.gc-count {
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.gc-patch {
		display: block;
		min-width: max-content;
		margin: 0;
		padding: 0 0 16px;
		border-top: 1px solid var(--ws-hairline);
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-sm);
		line-height: 18px;
		font-variant-ligatures: no-contextual;
		tab-size: 4;
	}
	.gc-line {
		display: block;
		padding: 0 16px;
		white-space: pre;
	}
	.gc-line[data-kind='file'] {
		margin-top: 12px;
		padding-top: 6px;
		padding-bottom: 6px;
		border-top: 1px solid var(--ws-hairline);
		border-bottom: 1px solid var(--ws-hairline);
		color: var(--ws-ink);
		font-weight: 600;
	}
	.gc-line[data-kind='file']:first-child {
		margin-top: 0;
		border-top: 0;
	}
	.gc-line[data-kind='hunk'],
	.gc-line[data-kind='meta'] {
		color: var(--ws-ink-3);
	}
	.gc-line[data-kind='context'] {
		color: var(--ws-ink-2);
	}
	.gc-line[data-kind='add'] {
		background: var(--ws-diff-add-bg);
		color: var(--ws-diff-add-ink);
	}
	.gc-line[data-kind='del'] {
		background: var(--ws-diff-del-bg);
		color: var(--ws-diff-del-ink);
	}
	@media (hover: hover) and (pointer: fine) {
		.gc-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
		}
	}
</style>
