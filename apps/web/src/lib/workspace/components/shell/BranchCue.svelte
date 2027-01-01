<!--
  The branch icon in a thread's head, in the centre and in the side pane (DECISIONS I-2756).
  It has no words at rest. A click opens the thread's branch, checkout and pull request,
  and asks Git about that thread's own checkout.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import * as api from '$lib/workspace/api';
	import { copyToClipboard } from '$lib/workspace/contextMenuRows';
	import { workspaceHost } from '$lib/workspace/host';
	import { isMachineReachable } from '$lib/workspace/hosted';
	import { formatRepoBreadcrumb } from '$lib/workspace/sidebarOrg';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { threadBranch } from '$lib/workspace/threadBranch';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { GitBranchesResponse, ThreadSummary } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let {
		thread
	}: { thread: Pick<ThreadSummary, 'id' | 'machine' | 'branch' | 'worktree'> | null | undefined } =
		$props();

	const EDGE = 8;

	let open = $state(false);
	let live = $state.raw<GitBranchesResponse | undefined>(undefined);
	/** The widest the menu may be, and how far it slides right, to stay inside a narrow pane. */
	let room = $state(360);
	let shift = $state(0);
	let rootEl = $state<HTMLDivElement | null>(null);
	let triggerEl = $state<HTMLButtonElement | null>(null);
	let menuEl = $state<HTMLDivElement | null>(null);

	// Strings, so a poll that replaces the thread object does not close the menu or ask Git again.
	const threadKey = $derived(thread ? `${thread.machine}/${thread.id}` : '');
	const machine = $derived(thread?.machine ?? '');
	const worktree = $derived(thread?.worktree ?? '');

	const place = $derived(
		threadBranch(
			thread,
			{
				machine: workspaceStore.activeMachineSlug,
				branches: workspaceStore.gitBranches,
				worktrees: workspaceStore.gitState?.worktrees
			},
			live
		)
	);
	const label = $derived(place?.branch ? `Branch: ${place.branch}` : 'No branch');

	function close(refocus = false): void {
		open = false;
		if (refocus) triggerEl?.focus({ preventScroll: true });
	}

	function toggle(): void {
		const head = rootEl?.closest('header');
		if (head) room = Math.min(360, head.clientWidth - 2 * EDGE);
		open = !open;
	}

	function copy(text: string, done: string): void {
		copyToClipboard(text, done);
		close(true);
	}

	$effect(() => {
		void threadKey;
		void worktree;
		return () => {
			close();
			live = undefined;
		};
	});

	// The folder turned out to be outside Git.
	$effect(() => {
		if (open && !place) close();
	});

	// The answer outlives the menu, or the icon would name the old branch again. For a thread
	// on the active machine the store's next read is newer.
	$effect(() => {
		void workspaceStore.gitState;
		void workspaceStore.gitBranches;
		untrack(() => {
			if (!open && live?.is_git_repo && machine === workspaceStore.activeMachineSlug) {
				live = undefined;
			}
		});
	});

	// The store asks Git about the centre's checkout only, so the menu asks for its own thread.
	// A machine at rest stays at rest: the menu then shows what is already known.
	$effect(() => {
		if (!open) return;
		const asked = { machine, worktree };
		// Untracked: the machine list is replaced on each poll, and one click asks Git once.
		const reachable = untrack(() => {
			const target = workspaceStore.machines.find((m) => m.slug === asked.machine);
			if (!target) return false;
			return (
				target.is_local ||
				(workspaceStore.isRemoteMachineReachable(target) && isMachineReachable(target))
			);
		});
		if (!reachable) return;
		const request = new AbortController();
		api.getGitBranches(asked.machine, asked.worktree || undefined, request.signal).then(
			(res) => {
				if (!request.signal.aborted) live = res;
			},
			() => {}
		);
		return () => request.abort();
	});

	$effect(() => {
		if (!open || !menuEl || !rootEl) return;
		void place;
		const head = rootEl.closest('header')?.getBoundingClientRect();
		if (!head) return;
		const right = rootEl.getBoundingClientRect().right;
		shift = Math.max(0, Math.ceil(head.left + EDGE + menuEl.offsetWidth - right));
	});

	$effect(() => {
		if (!open) return;
		const unregister = transientOverlayRegistry.register(() => close());
		// Escape closes the menu and leaves the side pane under it open.
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			e.preventDefault();
			e.stopImmediatePropagation();
			close(true);
		};
		const onPointer = (e: PointerEvent) => {
			if (e.target instanceof Node && rootEl?.contains(e.target)) return;
			close();
		};
		const onResize = () => close();
		window.addEventListener('keydown', onKey, true);
		window.addEventListener('pointerdown', onPointer, true);
		window.addEventListener('resize', onResize);
		return () => {
			unregister();
			window.removeEventListener('keydown', onKey, true);
			window.removeEventListener('pointerdown', onPointer, true);
			window.removeEventListener('resize', onResize);
		};
	});
</script>

{#if place}
	<div
		class="bc"
		bind:this={rootEl}
		onfocusout={(e) => {
			if (e.relatedTarget instanceof Node && !rootEl?.contains(e.relatedTarget)) close();
		}}
	>
		<button
			bind:this={triggerEl}
			type="button"
			class="ws-head-btn ws-interactive"
			class:is-on={open}
			aria-haspopup="menu"
			aria-expanded={open}
			aria-label={label}
			title={label}
			data-testid="branch-cue"
			onclick={toggle}
		>
			<Icons name="git-branch" size={14} />
		</button>

		{#if open}
			<div
				bind:this={menuEl}
				class="bc-menu"
				role="menu"
				style:right="{-shift}px"
				style:max-width="{room}px"
				data-testid="branch-menu"
			>
				{#if place.branch}
					<button
						type="button"
						role="menuitem"
						class="bc-row ws-interactive"
						title="Copy branch name"
						aria-label={`Copy branch ${place.branch}`}
						data-testid="branch-menu-branch"
						onclick={() => copy(place.branch, 'Branch name copied')}
					>
						<Icons name="git-branch" size={13} />
						<span class="bc-text ws-mono">{place.branch}</span>
						<span class="bc-end"><Icons name="copy" size={12} /></span>
					</button>
				{:else}
					<div class="bc-row bc-row--still">
						<Icons name="git-branch" size={13} />
						<span class="bc-text">No branch</span>
					</div>
				{/if}
				{#if place.path}
					<button
						type="button"
						role="menuitem"
						class="bc-row ws-interactive"
						title="Copy checkout path"
						aria-label={`Copy checkout path ${place.path}`}
						data-testid="branch-menu-path"
						onclick={() => copy(place.path, 'Checkout path copied')}
					>
						<Icons name="folder" size={13} />
						<span class="bc-text ws-mono">{formatRepoBreadcrumb(place.path)}</span>
						<span class="bc-end"><Icons name="copy" size={12} /></span>
					</button>
				{/if}
				{#if place.pr}
					{@const pr = place.pr}
					<button
						type="button"
						role="menuitem"
						class="bc-row ws-interactive"
						title="Open pull request"
						data-testid="branch-menu-pr"
						onclick={() => {
							void workspaceHost.openExternal(pr.url);
							close(true);
						}}
					>
						<Icons name="git-pr" size={13} />
						<span class="bc-text">PR #{pr.number}</span>
						<span class="bc-state">{pr.state}</span>
						<span class="bc-end"><Icons name="external" size={12} /></span>
					</button>
				{/if}
			</div>
		{/if}
	</div>
{/if}

<style>
	.bc {
		position: relative;
		display: inline-flex;
	}
	.bc-menu {
		position: absolute;
		top: calc(100% + 6px);
		width: max-content;
		min-width: 212px;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 60;
	}
	.bc-row {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 32px;
		padding: 6px 10px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		cursor: pointer;
	}
	.bc-row--still {
		color: var(--ws-ink-2);
		cursor: default;
	}
	/* The full name is what the click was for, so a long one wraps. */
	.bc-text {
		flex: 1 1 auto;
		min-width: 0;
		line-height: 18px;
		overflow-wrap: anywhere;
	}
	.bc-text.ws-mono {
		font-size: var(--ws-text-sm);
	}
	.bc-state {
		flex: none;
		color: var(--ws-ink-3);
	}
	.bc-end {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}
	@media (hover: hover) and (pointer: fine) {
		.bc-row:not(.bc-row--still):hover {
			background: var(--hk-hover);
		}
	}
</style>
