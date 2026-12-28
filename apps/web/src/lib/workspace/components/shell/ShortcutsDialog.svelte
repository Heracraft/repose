<!--
  Every shortcut of Workspace, and the scripts of the open thread's checkout with
  theirs. Typing filters the list; a script runs from its row.
-->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import {
		comboPresses,
		matchesShortcut,
		scriptCombos,
		SHORTCUT_SECTIONS,
		SHORTCUTS
	} from '$lib/workspace/shortcutCatalog';
	import { shortcutsDialog } from '$lib/workspace/shortcutsDialog.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import type { WorkspaceScript } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let query = $state('');
	const asked = $derived(query.trim());

	const scripts = $derived(
		terminalPanel.scripts.filter((s) =>
			matchesShortcut(asked, [s.name, s.command, s.cwd, 'Saved scripts'], scriptCombos(s))
		)
	);
	const sections = $derived(
		SHORTCUT_SECTIONS.map((name) => ({
			name,
			entries: SHORTCUTS.filter(
				(s) => s.section === name && matchesShortcut(asked, [s.title, s.section, s.when], s.combos)
			)
		})).filter((s) =>
			s.name === 'Saved scripts'
				? scripts.length > 0 || (!asked && terminalPanel.scriptsSupported)
				: s.entries.length > 0
		)
	);

	$effect(() => {
		if (shortcutsDialog.open) query = '';
	});

	function run(script: WorkspaceScript): void {
		shortcutsDialog.hide({ restoreFocus: false });
		void terminalPanel.runScript(script);
	}

	function add(): void {
		shortcutsDialog.hide({ restoreFocus: false });
		terminalPanel.addScript();
	}
</script>

{#snippet keys(combos: string[])}
	<span class="sk-keys">
		{#each combos as combo, i (combo)}
			{#if i > 0}<span class="sk-or">or</span>{/if}
			{#each comboPresses(combo) as press, at (at)}
				<span class="sk-press">
					{#each press as key (key)}<kbd class="ws-kbd">{key}</kbd>{/each}
				</span>
			{/each}
		{/each}
	</span>
{/snippet}

<Dialog
	open={shortcutsDialog.open}
	title="Keyboard shortcuts"
	size="lg"
	testid="shortcuts-dialog"
	onclose={() => shortcutsDialog.hide()}
>
	<div class="sk">
		<div class="sk-search">
			<input
				type="search"
				class="hk-input hk-input--search"
				placeholder="Search shortcuts…"
				aria-label="Search shortcuts"
				autocomplete="off"
				spellcheck="false"
				data-autofocus
				bind:value={query}
			/>
		</div>

		{#each sections as section (section.name)}
			<section class="sk-section" aria-label={section.name}>
				<div class="sk-head">
					<h3>{section.name}</h3>
					{#if section.name === 'Saved scripts' && terminalPanel.scriptsSupported}
						<button type="button" class="sk-add ws-interactive" onclick={add}>
							<Icons name="plus" size={11} />
							<span>Add script</span>
						</button>
					{/if}
				</div>
				<ul>
					{#if section.name === 'Saved scripts'}
						{#each scripts as script (script.id)}
							<li>
								<button
									type="button"
									class="sk-row sk-row--run ws-interactive"
									aria-label={`Run ${script.name}`}
									title={script.command}
									onclick={() => run(script)}
								>
									<span class="sk-title">{script.name}</span>
									<span class="sk-note ws-mono">
										{script.cwd && script.cwd !== script.name
											? `${script.cwd}: `
											: ''}{script.command}
									</span>
									{#if script.hotkey}
										{@render keys(scriptCombos(script))}
									{:else}
										<span class="sk-none">No shortcut</span>
									{/if}
								</button>
							</li>
						{/each}
					{:else}
						{#each section.entries as entry (entry.id)}
							<li class="sk-row">
								<span class="sk-title">{entry.title}</span>
								{#if entry.when}<span class="sk-note">{entry.when}</span>{/if}
								{@render keys(entry.combos)}
							</li>
						{/each}
					{/if}
				</ul>
			</section>
		{:else}
			<p class="sk-empty" role="status">No shortcuts match "{asked}"</p>
		{/each}
	</div>
</Dialog>

<style>
	/* The list keeps its height while a search shortens it, so the dialog stays put. */
	.sk {
		min-height: min(560px, calc(100dvh - 180px));
		font-size: var(--ws-text-sm);
	}

	/* As wide as the dialog and from the very top of what scrolls: it stays where it is,
	   and a row, wider than the text by its hover fill, ends at the line. */
	.sk-search {
		position: sticky;
		top: 0;
		z-index: 1;
		margin: calc(-1 * var(--hk-s5)) calc(-1 * var(--dialog-x)) 0;
		padding: var(--hk-s4) var(--dialog-x);
		border-bottom: 1px solid var(--hk-hairline);
		background: var(--hk-surface);
	}

	.sk-search input {
		width: 100%;
	}

	.sk-section {
		padding-top: 10px;
	}

	.sk-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		min-height: 26px;
	}

	.sk-head h3 {
		margin: 0;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.sk ul {
		margin: 0 -8px;
		padding: 0;
		list-style: none;
	}

	.sk-row {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-width: 0;
		min-height: 30px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
	}

	.sk-row--run {
		cursor: pointer;
	}

	.sk-title {
		flex: none;
		max-width: 60%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.sk-note {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
	}

	.sk-keys,
	.sk-none {
		flex: none;
		margin-left: auto;
	}

	.sk-keys,
	.sk-press {
		display: inline-flex;
		align-items: center;
		gap: 3px;
	}

	.sk-keys {
		gap: 6px;
	}

	/* The keys are what this list is for, on a phone with a keyboard too. */
	.sk-keys .sk-press .ws-kbd {
		display: inline-flex;
		min-width: 20px;
		height: 20px;
		color: var(--ws-ink-2);
	}

	.sk-or,
	.sk-none {
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
	}

	.sk-add {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 24px;
		margin-right: -8px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.sk-empty {
		margin: 0;
		padding: 72px 0;
		color: var(--ws-ink-3);
		text-align: center;
		overflow-wrap: anywhere;
	}

	@media (hover: hover) and (pointer: fine) {
		.sk-row--run:hover,
		.sk-add:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.sk-row--run:focus-visible,
	.sk-add:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}

	@media (max-width: 767.98px) {
		.sk-row {
			min-height: 44px;
		}
	}
</style>
