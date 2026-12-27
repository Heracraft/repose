<!--
  A goal's "..." menu on its group in the rail (DECISIONS I-2650): Edit goal,
  Pause or Resume, Mark all done, Rename, Remove goal. On the goal's page the
  same actions are in the header's menu (TopHeader.svelte).

      <GoalMenu {goal} bind:open onRename={...} />

  The menu opens no dialog itself. It asks the store (`openGoalAction`), and
  the one set of dialogs in the shell answers (GoalDialogs.svelte), so the
  words of "Remove this goal?" are the same wherever the menu was opened.

  Keys: arrows move, Escape closes and gives focus back, a press outside closes.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { findGoalGroup } from '$lib/workspace/sidebarOrg';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Goal } from '$lib/workspace/types';
	import IconGlyph, { type IconName } from './Icons.svelte';

	let {
		goal,
		open = $bindable(false),
		onRename,
		label = 'Goal actions'
	}: {
		goal: Goal;
		open?: boolean;
		/** The rail renames in place. Without this, Rename opens a dialog. */
		onRename?: () => void;
		label?: string;
	} = $props();

	interface Item {
		id: string;
		label: string;
		icon: IconName;
		danger?: boolean;
		disabled?: boolean;
		testid?: string;
		run: () => void;
	}

	let openThreads = $derived.by(() => {
		const ids = new Set(goal.thread_ids);
		return workspaceStore.threads.filter(
			(t) => t.machine === goal.machine && ids.has(t.id) && !t.settled
		).length;
	});
	let leadThread = $derived(
		workspaceStore.threads.find((t) => t.machine === goal.machine && t.id === goal.lead_thread_id)
	);
	let hasGroup = $derived.by(() => {
		void workspaceStore.sidebarOrgNonce;
		return Boolean(findGoalGroup(workspaceStore.readSidebarOrg().groups, goal));
	});

	async function setPaused(paused: boolean): Promise<void> {
		try {
			if (paused) await workspaceStore.pauseGoal(goal.lead_thread_id, { machine: goal.machine });
			else await workspaceStore.resumeGoal(goal.lead_thread_id, { machine: goal.machine });
		} catch (err) {
			toast.error(
				formatWorkspaceError(err, paused ? 'The goal did not pause.' : 'The goal did not resume.')
			);
		}
	}

	function findInLog(): void {
		workspaceStore.openGoal(goal.lead_thread_id, { machine: goal.machine, view: 'log' });
		workspaceStore.openFindInThread({ mode: 'thread' });
	}

	let items = $derived<Item[]>([
		{ id: 'edit', label: 'Edit goal', icon: 'edit', run: () => workspaceStore.openGoalAction('edit', goal) },
		...(goal.finished_at
			? []
			: [
					goal.paused_at
						? { id: 'resume', label: 'Resume', icon: 'play' as const, run: () => void setPaused(false) }
						: { id: 'pause', label: 'Pause', icon: 'pause' as const, run: () => void setPaused(true) }
				]),
		{
			id: 'changes',
			label: 'All changes',
			icon: 'diff',
			testid: 'goal-changes',
			run: () => workspaceStore.openGoalChanges(goal)
		},
		{
			id: 'find',
			label: 'Find in log',
			icon: 'search',
			run: findInLog
		},
		leadThread?.settled
			? {
					id: 'reopen',
					label: 'Reopen',
					icon: 'check',
					run: () => void workspaceStore.reopenGoalThread(goal)
				}
			: {
					id: 'done',
					label: 'Mark all done',
					icon: 'check',
					disabled: openThreads === 0,
					run: () => workspaceStore.openGoalAction('done', goal)
				},
		{
			id: 'rename',
			label: 'Rename',
			icon: 'edit',
			run: () => (onRename && hasGroup ? onRename() : workspaceStore.openGoalAction('rename', goal))
		},
		{
			id: 'remove',
			label: 'Remove goal',
			icon: 'trash',
			danger: true,
			run: () => workspaceStore.openGoalAction('remove', goal)
		}
	]);

	let rootEl = $state<HTMLDivElement | undefined>(undefined);
	let buttonEl = $state<HTMLButtonElement | undefined>(undefined);

	function menuItems(): HTMLButtonElement[] {
		return Array.from(rootEl?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)') ?? []);
	}

	async function show(focus: 'first' | 'last' = 'first'): Promise<void> {
		open = true;
		await tick();
		const list = menuItems();
		(focus === 'first' ? list[0] : list[list.length - 1])?.focus();
	}

	function close(returnFocus = true): void {
		if (!open) return;
		open = false;
		if (returnFocus) buttonEl?.focus();
	}

	function onButtonKey(e: KeyboardEvent): void {
		if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
			e.preventDefault();
			e.stopPropagation();
			void show(e.key === 'ArrowDown' ? 'first' : 'last');
		}
	}

	function onMenuKey(e: KeyboardEvent): void {
		const list = menuItems();
		const at = list.indexOf(document.activeElement as HTMLButtonElement);
		// The rail walks its tree with the same keys: they stay in the menu.
		e.stopPropagation();
		if (e.key === 'Escape') {
			e.preventDefault();
			close();
		} else if (e.key === 'ArrowDown') {
			e.preventDefault();
			list[(at + 1) % list.length]?.focus();
		} else if (e.key === 'ArrowUp') {
			e.preventDefault();
			list[(at - 1 + list.length) % list.length]?.focus();
		} else if (e.key === 'Home') {
			e.preventDefault();
			list[0]?.focus();
		} else if (e.key === 'End') {
			e.preventDefault();
			list[list.length - 1]?.focus();
		} else if (e.key === 'Tab') {
			close(false);
		}
	}

	function onWindowPointer(e: PointerEvent): void {
		if (open && rootEl && e.target instanceof Node && !rootEl.contains(e.target)) close(false);
	}
</script>

<svelte:window onpointerdown={onWindowPointer} />

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="gm" bind:this={rootEl} onclick={(e) => e.stopPropagation()}>
	<button
		type="button"
		class="gm-button ws-interactive"
		class:is-open={open}
		data-testid="goal-menu"
		bind:this={buttonEl}
		aria-haspopup="menu"
		aria-expanded={open}
		aria-label={label}
		title={label}
		onclick={() => (open ? close() : void show())}
		onkeydown={onButtonKey}
	>
		<IconGlyph name="more" size={13} />
	</button>
	{#if open}
		<!-- svelte-ignore a11y_interactive_supports_focus -->
		<div class="gm-pop ws-popover" role="menu" aria-label={label} onkeydown={onMenuKey}>
			{#each items as item (item.id)}
				<button
					type="button"
					role="menuitem"
					class="gm-item ws-interactive"
					class:is-danger={item.danger}
					disabled={item.disabled}
					data-testid={item.testid}
					onclick={() => {
						close();
						item.run();
					}}
				>
					<IconGlyph name={item.icon} size={12} />
					<span>{item.label}</span>
				</button>
			{/each}
		</div>
	{/if}
</div>

<style>
	.gm {
		position: relative;
		display: inline-flex;
		flex: none;
	}
	.gm-button {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.gm-button.is-open {
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
	}
	.gm-button:focus-visible,
	.gm-item:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gm-pop {
		position: absolute;
		top: calc(100% + 4px);
		right: 0;
		z-index: 60;
		min-width: 176px;
		max-width: min(220px, calc(100vw - 16px));
		box-sizing: border-box;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
	}
	.gm-item {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		height: 30px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-align: left;
		white-space: nowrap;
		cursor: pointer;
	}
	.gm-item:disabled {
		color: var(--ws-ink-muted);
		cursor: default;
	}
	.gm-item.is-danger {
		color: var(--hk-err);
	}
	@media (hover: hover) and (pointer: fine) {
		.gm-button:hover:not(.is-open) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gm-button.is-open:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
		.gm-item:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
		}
		.gm-item.is-danger:hover:not(:disabled) {
			background: var(--hk-err-wash);
		}
	}
	@media (max-width: 767.98px) {
		.gm-item {
			height: 38px;
			font-size: var(--ws-text-md);
		}
	}
</style>
