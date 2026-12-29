<!--
  The scripts of the open thread's checkout: the saved ones, then what the repository
  defines itself. A click runs one in its own terminal, or shows it where it runs.
-->
<script lang="ts">
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { detectedScriptMenu, savedScriptMenu } from '$lib/workspace/inspectorContextMenus';
	import { formatScriptHotkey } from '$lib/workspace/shortcuts';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { DetectedScript, WorkspaceScript } from '$lib/workspace/types';
	import BottomSheet from '../shell/BottomSheet.svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		mobile = false,
		below = false
	}: {
		mobile?: boolean;
		/** Opens under the button, where there is no room above. */
		below?: boolean;
	} = $props();

	const open = $derived(terminalPanel.menuOpen);
	/** What the repository defines, by folder: dev in relay and dev in web stay apart. */
	const groups = $derived.by(() => {
		const out: { folder: string; scripts: DetectedScript[] }[] = [];
		for (const s of terminalPanel.detected) {
			const folder = s.cwd ?? '';
			const group = out.find((g) => g.folder === folder);
			if (group) group.scripts.push(s);
			else out.push({ folder, scripts: [s] });
		}
		return out;
	});
	const empty = $derived(terminalPanel.scripts.length + terminalPanel.detected.length === 0);
	let anchorEl = $state<HTMLDivElement | null>(null);
	let buttonEl = $state<HTMLButtonElement | null>(null);

	function runningWindow(script: WorkspaceScript) {
		return workspaceStore.terminals.find((w) => w.script_id === script.id && w.running);
	}

	function shut(): void {
		terminalPanel.menuOpen = false;
	}

	function toggle(): void {
		if (open) shut();
		else terminalPanel.openScripts();
	}

	function run(script: WorkspaceScript, restart = false): void {
		shut();
		void terminalPanel.runScript(script, { restart });
	}

	function runDetected(script: DetectedScript): void {
		shut();
		void terminalPanel.runCommand(script.command, { name: script.name, cwd: script.cwd });
	}

	function save(script: DetectedScript): void {
		terminalPanel.addScript({ name: script.name, command: script.command, cwd: script.cwd });
	}

	function savedMenu(script: WorkspaceScript): ContextMenuInput[] {
		return savedScriptMenu(
			script,
			{ running: Boolean(runningWindow(script)) },
			{
				run: () => run(script),
				restart: () => run(script, true),
				edit: () => terminalPanel.addScript({ ...script })
			}
		);
	}

	function detectedMenu(script: DetectedScript): ContextMenuInput[] {
		return detectedScriptMenu(script, {
			run: () => runDetected(script),
			save: () => save(script)
		});
	}

	function onWindowPointerDown(e: PointerEvent): void {
		if (!open || mobile || !(e.target instanceof Node) || anchorEl?.contains(e.target)) return;
		// A press on the context menu of one of the rows is a press on the list.
		if (e.target instanceof Element && e.target.closest('[data-ws-ctx]')) return;
		shut();
	}

	function onKey(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			shut();
			buttonEl?.focus();
			return;
		}
		const step = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0;
		if (!step) return;
		e.preventDefault();
		const rows = [...(anchorEl?.querySelectorAll<HTMLElement>('.sm-run') ?? [])];
		const at = rows.indexOf(document.activeElement as HTMLElement);
		rows[(at + step + rows.length) % rows.length]?.focus();
	}

	function focusFirst(node: HTMLElement): void {
		requestAnimationFrame(() => node.querySelector<HTMLElement>('.sm-run, .sm-add')?.focus());
	}
</script>

<svelte:window onpointerdown={onWindowPointerDown} />

{#snippet list()}
	{#each terminalPanel.scripts as script (script.id)}
		{@const running = runningWindow(script)}
		<div
			class="sm-row"
			use:contextMenuTarget={mobile ? null : { label: 'Script actions', build: () => savedMenu(script) }}
		>
			<button
				type="button"
				class="sm-run sm-run--saved ws-interactive"
				aria-label={running ? `Show ${script.name}` : `Run ${script.name}`}
				title={script.command}
				onclick={() => run(script)}
			>
				<span class="sm-mark">
					<Icons name={running ? 'terminal' : 'play'} size={mobile ? 14 : 12} />
				</span>
				<span class="sm-text">
					<span class="sm-line">
						<span class="sm-name">{script.name}</span>
						{#if script.cwd && script.cwd !== script.name}<span class="sm-where">{script.cwd}</span
							>{/if}
						{#if running}<span class="sm-state">Running</span>{/if}
					</span>
					<span class="sm-cmd ws-mono">{script.command}</span>
				</span>
				{#if script.hotkey && !mobile}
					<kbd class="ws-kbd sm-key">{formatScriptHotkey(script.hotkey)}</kbd>
				{/if}
			</button>
			{#if running}
				<button
					type="button"
					class="sm-act ws-interactive"
					title="Restart"
					aria-label={`Restart ${script.name}`}
					onclick={() => run(script, true)}
				>
					<Icons name="refresh" size={mobile ? 15 : 12} />
				</button>
			{/if}
			<button
				type="button"
				class="sm-act ws-interactive"
				title="Edit"
				aria-label={`Edit ${script.name}`}
				onclick={() => terminalPanel.addScript({ ...script })}
			>
				<Icons name="edit" size={mobile ? 15 : 12} />
			</button>
		</div>
	{/each}

	{#each groups as group (group.folder)}
		<div class="sm-head">{group.folder || 'In this project'}</div>
		{#each group.scripts as script (`${script.source}:${script.name}`)}
			<div
				class="sm-row"
				use:contextMenuTarget={mobile
					? null
					: { label: 'Script actions', build: () => detectedMenu(script) }}
			>
				<button
					type="button"
					class="sm-run ws-interactive"
					aria-label={`Run ${script.name}${group.folder ? ` in ${group.folder}` : ''}`}
					title={`${group.folder ? `${group.folder}/` : ''}${script.source}`}
					onclick={() => runDetected(script)}
				>
					<span class="sm-mark"><Icons name="play" size={mobile ? 14 : 12} /></span>
					<span class="sm-name">{script.name}</span>
					<span class="sm-cmd ws-mono">{script.command}</span>
				</button>
				<button
					type="button"
					class="sm-save ws-interactive"
					aria-label={`Save ${script.name}${group.folder ? ` in ${group.folder}` : ''} as a script`}
					onclick={() => save(script)}
				>
					Save
				</button>
			</div>
		{/each}
	{/each}

	{#if terminalPanel.scriptsFailed}
		<div class="sm-failed" role="alert">
			<span>Workspace could not read the scripts.</span>
			<button
				type="button"
				class="sm-save ws-interactive"
				onclick={() => void terminalPanel.reloadScripts()}
			>
				Try again
			</button>
		</div>
	{/if}
{/snippet}

{#snippet add()}
	<button
		type="button"
		class="sm-add ws-interactive"
		class:is-mobile={mobile}
		onclick={() => terminalPanel.addScript()}
	>
		<Icons name="plus" size={mobile ? 15 : 12} />
		<span>Add script</span>
	</button>
{/snippet}

<div class="sm" class:is-mobile={mobile} bind:this={anchorEl}>
	<button
		type="button"
		class="sm-open ws-interactive"
		class:is-open={open}
		aria-haspopup="dialog"
		aria-expanded={open}
		aria-label="Scripts"
		bind:this={buttonEl}
		onclick={toggle}
	>
		<Icons name="scripts" size={mobile ? 18 : 14} />
		{#if !mobile}<span class="sm-word">Scripts</span>{/if}
	</button>

	{#if open && !mobile}
		<div
			class="sm-pop"
			class:is-below={below}
			role="dialog"
			aria-label="Scripts"
			use:contextMenuTarget={() => 'native'}
			tabindex="-1"
			data-holds-focus
			onkeydown={onKey}
			use:focusFirst
		>
			{#if !empty || terminalPanel.scriptsFailed}
				<div class="sm-list ws-scroll">{@render list()}</div>
			{/if}
			{@render add()}
		</div>
	{/if}
</div>

{#if mobile}
	<BottomSheet {open} title="Scripts" onClose={shut}>
		<div class="sm is-mobile sm-sheet" data-holds-focus={open || undefined}>
			{@render list()}
		</div>
		{#snippet footer()}
			<div class="sm is-mobile sm-sheet sm-sheet--foot">{@render add()}</div>
		{/snippet}
	</BottomSheet>
{/if}

<style>
	.sm {
		position: relative;
		flex: none;
	}

	.sm-open {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		min-width: 28px;
		height: 28px;
		padding: 0 8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.sm-open.is-open {
		border-color: var(--ws-border-soft);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
	}

	.sm-pop {
		position: absolute;
		right: 0;
		bottom: calc(100% + 6px);
		z-index: 40;
		display: flex;
		flex-direction: column;
		width: 440px;
		max-width: calc(100vw - 24px);
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.sm-pop:focus {
		outline: none;
	}

	.sm-pop.is-below {
		top: calc(100% + 6px);
		bottom: auto;
	}

	.sm-list {
		max-height: 380px;
		padding: 4px;
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.sm-head {
		padding: 10px 8px 4px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.sm-head:first-child {
		padding-top: 6px;
	}

	.sm-run--saved {
		height: auto;
		min-height: 46px;
		padding-block: 5px;
	}

	.sm-text {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		gap: 1px;
		min-width: 0;
	}

	.sm-line {
		display: flex;
		align-items: baseline;
		gap: 6px;
		min-width: 0;
	}

	.sm-where {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}

	.sm-text .sm-cmd {
		flex: none;
		max-width: 100%;
	}

	.sm-save {
		flex: none;
		height: 28px;
		margin-right: 2px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
	}

	.sm-failed {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-md);
	}

	.sm-row {
		display: flex;
		align-items: center;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
	}

	.sm-run {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		height: 32px;
		padding: 0 8px;
		border: 0;
		border-radius: inherit;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		cursor: pointer;
	}

	.sm-mark {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 14px;
		color: var(--ws-ink-3);
	}

	.sm-state {
		flex: none;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
	}

	.sm-name {
		flex: none;
		max-width: 150px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.sm-cmd {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
	}

	.sm-key {
		flex: none;
	}

	.sm-act {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 28px;
		height: 28px;
		margin-right: 2px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.sm-add {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: none;
		height: 38px;
		padding: 0 13px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-md);
		cursor: pointer;
	}

	.sm-list + .sm-add {
		border-top: 1px solid var(--ws-hairline);
	}

	@media (hover: hover) and (pointer: fine) {
		.sm-open:hover:not(.is-open),
		.sm-row:hover,
		.sm-add:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.sm-act:hover,
		.sm-save:hover {
			background: var(--hk-active);
			color: var(--ws-ink);
		}
	}

	.sm-open:focus-visible,
	.sm-run:focus-visible,
	.sm-act:focus-visible,
	.sm-save:focus-visible,
	.sm-add:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}

	@container tp-head (max-width: 640px) {
		.sm-word {
			display: none;
		}
	}

	.is-mobile .sm-open {
		width: 44px;
		height: 44px;
	}

	.sm-sheet {
		padding: 0 8px 8px;
	}

	.sm-sheet--foot {
		padding: 0;
	}

	.sm-sheet .sm-run,
	.sm-sheet .sm-act,
	.sm-sheet .sm-save,
	.sm-sheet .sm-add {
		min-height: 48px;
		font-size: 15px;
	}

	.sm-sheet .sm-run--saved {
		min-height: 56px;
	}

	.sm-sheet .sm-act {
		width: 44px;
	}

	.sm-sheet .sm-save {
		min-width: 56px;
		font-size: 14px;
	}

	.sm-sheet .sm-add {
		justify-content: center;
		width: 100%;
		min-height: 44px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
	}

	.sm-sheet .sm-head,
	.sm-sheet .sm-where {
		font-size: 13px;
	}

	.sm-sheet .sm-cmd {
		font-size: 12px;
	}
</style>
