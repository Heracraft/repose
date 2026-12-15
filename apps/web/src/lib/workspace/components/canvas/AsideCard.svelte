<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { enhanceMarkdown, type EnhanceMarkdownOptions } from '$lib/workspace/diagrams';
	import { formatFileAnchor } from '$lib/workspace/fs';
	import {
		handleMarkdownClick,
		renderMarkdown,
		type MarkdownFileClick
	} from '$lib/workspace/markdown';
	import { formatModelName, workspaceStore } from '$lib/workspace/store.svelte';
	import Icons from '../shell/Icons.svelte';

	let aside = $derived(workspaceStore.activeAside);
	let activeThread = $derived(
		workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread
	);
	let isMainThreadWorking = $derived(activeThread?.status === 'working');
	let asideMachine = $derived(activeThread?.machine || workspaceStore.activeMachineSlug || '');
	let asideWorktree = $derived(activeThread?.worktree || workspaceStore.activeWorktreePath || undefined);

	let copied = $state(false);
	let branching = $state(false);
	let copyTimer: ReturnType<typeof setTimeout> | null = null;

	let renderedAnswer = $derived(
		aside && aside.status === 'ready' && aside.answerMd
			? renderMarkdown(aside.answerMd, { baseDir: asideWorktree })
			: ''
	);

	let metaLabel = $derived.by(() => {
		if (!aside || aside.status !== 'ready') return '';
		const parts: string[] = [];
		if (aside.model) {
			parts.push(formatModelName(aside.model, workspaceStore.agents));
		}
		if (aside.durationMs && aside.durationMs > 0) {
			parts.push(formatDuration(aside.durationMs));
		}
		return parts.join(' · ');
	});

	function formatDuration(ms: number): string {
		if (ms < 1000) return `${ms}ms`;
		const secs = ms / 1000;
		return secs >= 10 ? `${Math.round(secs)}s` : `${secs.toFixed(1)}s`;
	}

	function copyAnswer(): void {
		if (!aside?.answerMd || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(aside.answerMd).then(() => {
			copied = true;
			if (copyTimer) clearTimeout(copyTimer);
			copyTimer = setTimeout(() => {
				copied = false;
				copyTimer = null;
			}, 1500);
		});
	}

	function askAnother(): void {
		workspaceStore.composerDraft = '/btw ';
		workspaceStore.focusComposer();
	}

	async function retryAside(): Promise<void> {
		if (!aside?.question) return;
		await workspaceStore.askAside(aside.question);
	}

	async function branchIntoThread(): Promise<void> {
		if (!aside || branching) return;
		branching = true;
		try {
			await workspaceStore.branchAsideIntoThread();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not branch into thread');
		} finally {
			branching = false;
		}
	}

	function handleAsideFileLink(click: MarkdownFileClick): void {
		if (!click.path) return;
		if (click.altKey) {
			const formatted = formatFileAnchor(click.path, click.startLine, click.endLine);
			if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
				void navigator.clipboard.writeText(formatted).then(() => {
					toast(`Copied ${formatted}`);
				});
			}
			return;
		}
		workspaceStore.openFile(click.path, {
			startLine: click.startLine,
			endLine: click.endLine
		});
	}

	function markdownCopyDelegate(
		node: HTMLElement,
		opts?: EnhanceMarkdownOptions
	): { update: (next?: EnhanceMarkdownOptions) => void; destroy: () => void } {
		const onClick = (e: MouseEvent) => {
			handleMarkdownClick(e, handleAsideFileLink);
		};
		node.addEventListener('click', onClick);
		const enhanced = enhanceMarkdown(node, opts);
		return {
			update(next?: EnhanceMarkdownOptions) {
				enhanced.update(next);
			},
			destroy() {
				node.removeEventListener('click', onClick);
				enhanced.destroy();
			}
		};
	}
</script>

{#if aside}
	<section
		class="aside-card"
		class:is-loading={aside.status === 'loading'}
		class:is-error={aside.status === 'error'}
		aria-label="Side question answer"
		aria-live="polite"
	>
		<header class="aside-head">
			<div class="aside-head-lead">
				<span class="aside-badge ws-mono">/btw</span>
				<span class="aside-title">Side question</span>
				{#if metaLabel}
					<span class="aside-meta ws-tabular">{metaLabel}</span>
				{/if}
			</div>
			<button
				type="button"
				class="aside-dismiss ws-interactive"
				aria-label="Dismiss side answer"
				title="Dismiss (Esc)"
				onclick={() => workspaceStore.dismissAside()}
			>
				<Icons name="x" size={14} />
			</button>
		</header>

		<div class="aside-question">{aside.question}</div>

		<div
			class="aside-body ws-scroll"
			use:markdownCopyDelegate={{ machine: asideMachine, worktree: asideWorktree }}
		>
			{#if aside.status === 'loading'}
				<div class="aside-loading" role="status">
					<span class="aside-loading-lead">
						<span class="ws-work-bars" aria-hidden="true"><span></span><span></span><span></span></span>
						<span class="ws-text-shimmer">
							{isMainThreadWorking
								? 'Answering without interrupting thread…'
								: 'Answering side question…'}
						</span>
					</span>
					<button
						type="button"
						class="aside-inline-btn ws-interactive"
						onclick={() => workspaceStore.dismissAside()}
					>
						Cancel
					</button>
				</div>
			{:else if aside.status === 'error'}
				<div class="aside-error" role="alert">
					<span class="aside-error-lead">
						<Icons name="alert" size={14} />
						<span>{aside.errorMessage || 'Could not answer side question.'}</span>
					</span>
					<button
						type="button"
						class="aside-inline-btn ws-interactive"
						onclick={() => void retryAside()}
					>
						Retry
					</button>
				</div>
			{:else}
				<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes all raw HTML -->
				<div class="ws-md aside-md">{@html renderedAnswer}</div>
			{/if}
		</div>

		{#if aside.status === 'ready'}
			<footer class="aside-foot">
				<span class="aside-ephemeral-note">Not saved to thread</span>
				<div class="aside-actions">
					<button
						type="button"
						class="aside-action ws-interactive"
						onclick={copyAnswer}
					>
						<Icons name={copied ? 'check' : 'copy'} size={12} />
						<span>{copied ? 'Copied' : 'Copy'}</span>
					</button>
					<button
						type="button"
						class="aside-action ws-interactive"
						onclick={askAnother}
					>
						<Icons name="message" size={12} />
						<span>Ask another</span>
					</button>
					<button
						type="button"
						class="aside-action ws-interactive"
						disabled={branching}
						title="Fork this question into its own thread"
						onclick={() => void branchIntoThread()}
					>
						<Icons name="fork" size={12} />
						<span>{branching ? 'Branching…' : 'Branch into thread'}</span>
					</button>
				</div>
			</footer>
		{/if}
	</section>
{/if}

<style>
	.aside-card {
		display: flex;
		flex-direction: column;
		margin-bottom: 8px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		overflow: hidden;
	}

	.aside-card.is-error {
		border-color: color-mix(in srgb, var(--hk-err) 28%, var(--ws-border-soft));
	}

	.aside-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 7px 8px 7px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: transparent;
	}

	.aside-head-lead {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		overflow: hidden;
	}

	.aside-badge {
		flex: none;
		padding: 1px 6px;
		border: 0;
		border-radius: 4px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-xs);
		font-weight: 600;
		line-height: 16px;
	}

	.aside-title {
		flex: none;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.aside-meta {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.aside-dismiss {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	.aside-question {
		padding: 8px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: color-mix(in srgb, var(--ws-surface-muted) 45%, var(--ws-elevated-bg));
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		white-space: pre-wrap;
		word-break: break-word;
		max-height: 76px;
		overflow-y: auto;
	}

	.aside-body {
		padding: 10px 12px;
		max-height: min(36vh, 270px);
		overflow-y: auto;
	}

	.aside-md {
		font-size: var(--ws-text-md);
		line-height: 1.55;
		color: var(--ws-ink);
	}

	.aside-md :global(p:first-child) {
		margin-top: 0;
	}

	.aside-md :global(p:last-child) {
		margin-bottom: 0;
	}
	.aside-md :global(.ws-md-file-link) {
		display: inline;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--hk-accent);
		font: inherit;
		cursor: pointer;
		text-decoration: underline;
		text-underline-offset: 3px;
		text-decoration-color: color-mix(in srgb, currentColor 40%, transparent);
	}

	.aside-loading,
	.aside-error {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		font-size: var(--ws-text-sm);
	}

	.aside-loading-lead {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		color: var(--ws-ink-2);
	}

	.aside-error-lead {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		color: var(--hk-err);
	}

	.aside-inline-btn {
		flex: none;
		padding: 4px 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.aside-foot {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 8px 6px 12px;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-muted);
	}

	.aside-ephemeral-note {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.aside-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex-wrap: wrap;
		justify-content: flex-end;
	}

	.aside-action {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.aside-action:disabled {
		opacity: 0.55;
		cursor: default;
	}

	@media (hover: hover) and (pointer: fine) {
		.aside-dismiss:hover {
			background: var(--hk-hover);
			color: var(--ws-ink);
		}
		.aside-md :global(.ws-md-file-link:hover) {
			text-decoration-color: currentColor;
		}
		.aside-inline-btn:hover {
			background: var(--hk-hover);
			border-color: var(--ws-border-strong);
		}
		.aside-action:hover:not(:disabled) {
			background: var(--hk-hover);
			border-color: var(--ws-border-soft);
			color: var(--ws-ink);
		}
	}

	@media (max-width: 767.98px) {
		.aside-card {
			margin-bottom: 6px;
		}
		.aside-head {
			padding: 4px 4px 4px 12px;
		}
		.aside-dismiss {
			width: 44px;
			height: 44px;
			min-width: 44px;
			min-height: 44px;
		}
		.aside-body {
			max-height: min(40dvh, 280px);
		}
		.aside-ephemeral-note {
			display: none;
		}
		.aside-foot {
			padding: 2px 8px;
			justify-content: flex-start;
		}
		.aside-actions {
			width: 100%;
			justify-content: flex-start;
			gap: 8px;
		}
		.aside-action {
			min-height: 44px;
			height: 44px;
			padding: 0 8px;
			font-size: var(--ws-text-sm);
		}
		.aside-inline-btn {
			min-height: 44px;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
	}
</style>
