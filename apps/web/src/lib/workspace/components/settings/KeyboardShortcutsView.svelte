<!--
  Workspace settings > Keyboard shortcuts (DECISIONS I-2815): one table of
  every command with its keys, where it works and whether you changed it.
  Search by words, or turn on Record keys and press a combo to find what it
  runs. The filter cuts the table to one category or to what you modified,
  and the table scrolls under its own header, so the list never grows the
  page. A press on a row records new keys for it (ShortcutRow). Import,
  Export and Reset all sit on the head.
-->
<script lang="ts">
	import { onDestroy, tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import KeyCaps from '$lib/components/shortcuts/KeyCaps.svelte';
	import ShortcutImportDialog from '$lib/components/shortcuts/ShortcutImportDialog.svelte';
	import {
		CATEGORY_LABEL,
		downloadShortcuts,
		matchesEntry,
		SECTION_CATEGORY,
		shortcutRecording,
		type ShortcutCategory
	} from '$lib/components/shortcuts/shortcutView.svelte';
	import {
		conflictKey,
		eventToCombo,
		isApplePlatform,
		matchesShortcut,
		scriptCombos,
		SHORTCUT_SECTIONS
	} from '$lib/workspace/shortcutCatalog';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import type { WorkspaceScript } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import SettingsHead from './SettingsHead.svelte';
	import ShortcutRow from './ShortcutRow.svelte';

	const apple = isApplePlatform();

	let query = $state('');
	let picked = $state<ShortcutCategory>('all');
	/** Record keys: the search box takes a combo in place of words. */
	let recording = $state(false);
	let recorded = $state<string | null>(null);
	let importing = $state(false);
	let confirmingReset = $state(false);

	let capture = $state<HTMLButtonElement | undefined>(undefined);
	let searchInput = $state<HTMLInputElement | undefined>(undefined);

	let asked = $derived(query.trim());
	let entries = $derived(shortcutPrefs.entries);
	let modified = $derived(shortcutPrefs.customizedCount);
	let scriptsShown = $derived(terminalPanel.scriptsSupported || terminalPanel.scripts.length > 0);

	// A filter that went away (the last changed key reset, a daemon with no scripts) falls back to All.
	let category = $derived<ShortcutCategory>(
		(picked === 'modified' && modified === 0) || (picked === 'scripts' && !scriptsShown)
			? 'all'
			: picked
	);

	let filters = $derived<SegmentedOption<ShortcutCategory>[]>([
		{ value: 'all', label: CATEGORY_LABEL.all },
		{ value: 'composer', label: CATEGORY_LABEL.composer },
		{ value: 'panels', label: CATEGORY_LABEL.panels },
		{ value: 'threads', label: CATEGORY_LABEL.threads },
		{ value: 'view', label: CATEGORY_LABEL.view },
		...(scriptsShown ? [{ value: 'scripts' as const, label: CATEGORY_LABEL.scripts }] : []),
		...(modified > 0
			? [{ value: 'modified' as const, label: CATEGORY_LABEL.modified, badge: modified }]
			: [])
	]);

	let onKeys = $derived(
		recording && recorded
			? new Set(shortcutPrefs.findByCombo(recorded, apple).map((entry) => entry.id))
			: null
	);

	let groups = $derived(
		SHORTCUT_SECTIONS.filter((name) => name !== 'Saved scripts')
			.map((name) => ({
				name,
				entries: entries.filter((entry) => {
					if (entry.section !== name) return false;
					if (category === 'scripts') return false;
					if (category === 'modified' && !entry.isCustom) return false;
					if (
						category !== 'all' &&
						category !== 'modified' &&
						SECTION_CATEGORY[name] !== category
					) {
						return false;
					}
					if (recording) return onKeys ? onKeys.has(entry.id) : true;
					return matchesEntry(asked, entry);
				})
			}))
			.filter((group) => group.entries.length > 0)
	);

	let scripts = $derived(
		category !== 'all' && category !== 'scripts'
			? []
			: terminalPanel.scripts.filter((script) => {
					if (recording) {
						if (!recorded) return true;
						const needle = conflictKey(recorded, apple);
						return scriptCombos(script).some((combo) => conflictKey(combo, apple) === needle);
					}
					return matchesShortcut(
						asked,
						[script.name, script.command, script.cwd, 'Saved scripts'],
						scriptCombos(script)
					);
				})
	);
	let scriptsGroup = $derived(
		scripts.length > 0 || (category === 'scripts' && !asked && !(recording && recorded))
	);
	/** One category needs no heading over its rows; several do. */
	let headed = $derived(category === 'all' || category === 'modified');
	let empty = $derived(groups.length === 0 && !scriptsGroup);

	onDestroy(() => shortcutRecording.stop());

	async function toggleRecording(): Promise<void> {
		shortcutRecording.stop();
		recording = !recording;
		recorded = null;
		await tick();
		if (recording) capture?.focus();
		else searchInput?.focus();
	}

	function onCaptureKeydown(e: KeyboardEvent): void {
		const bare = !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey;
		if (e.key === 'Tab' && bare) return;
		e.preventDefault();
		e.stopPropagation();
		if (e.key === 'Escape' && bare) {
			if (recorded) recorded = null;
			else void toggleRecording();
			return;
		}
		const combo = eventToCombo(e, apple);
		if (combo) recorded = combo;
	}

	/** Escape empties a search before it leaves settings. */
	function onSearchKeydown(e: KeyboardEvent): void {
		if (e.key !== 'Escape' || !query) return;
		e.preventDefault();
		e.stopPropagation();
		query = '';
	}

	function resetAll(): void {
		shortcutRecording.stop();
		// Back to Repose's keys. The composer's two settings are not shortcuts and stay.
		shortcutPrefs.setPreset('repose');
		confirmingReset = false;
		picked = 'all';
		toast.success('You reset every shortcut to its default.');
	}

	/** After an import, the table shows what it changed. */
	function onImported(): void {
		query = '';
		recording = false;
		recorded = null;
		picked = shortcutPrefs.customizedCount > 0 ? 'modified' : 'all';
	}

	function run(script: WorkspaceScript): void {
		workspaceStore.closeSettings();
		void terminalPanel.runScript(script);
	}
</script>

{#snippet actions()}
	<button
		type="button"
		class="kv-btn ws-btn-sm ws-interactive"
		aria-haspopup="dialog"
		data-testid="shortcuts-import-open"
		onclick={() => (importing = true)}>Import…</button
	>
	<button
		type="button"
		class="kv-btn ws-btn-sm ws-interactive"
		data-testid="shortcuts-export"
		onclick={downloadShortcuts}>Export</button
	>
	{#if modified > 0}
		<button
			type="button"
			class="kv-btn ws-btn-sm ws-interactive"
			aria-haspopup="dialog"
			data-testid="shortcuts-reset-open"
			onclick={() => (confirmingReset = true)}>Reset all…</button
		>
	{/if}
{/snippet}

<div class="kv" data-testid="keyboard-shortcuts">
	<SettingsHead title="Keyboard shortcuts" {actions} />

	<div class="kv-tools">
		<div
			class="kv-search"
			class:is-recording={recording}
			data-shortcut-recorder={recording ? 'true' : undefined}
		>
			<span class="kv-search-icon" aria-hidden="true"><Icons name="search" size={14} /></span>
			{#if recording}
				<button
					bind:this={capture}
					type="button"
					class="kv-capture"
					aria-label="Press keys to find their command"
					data-testid="shortcut-key-filter"
					onkeydown={onCaptureKeydown}
					onkeyup={(e) => e.preventDefault()}
				>
					{#if recorded}
						<KeyCaps combos={[recorded]} {apple} />
					{:else}
						<span class="kv-ph">Press keys to find their command</span>
					{/if}
				</button>
				{#if recorded}
					<button
						type="button"
						class="kv-inbox-btn ws-interactive"
						title="Clear keys"
						aria-label="Clear recorded keys"
						data-testid="shortcut-key-filter-clear"
						onclick={() => {
							recorded = null;
							capture?.focus();
						}}
					>
						<Icons name="x" size={12} />
					</button>
				{/if}
			{:else}
				<input
					bind:this={searchInput}
					type="search"
					class="kv-input"
					placeholder="Search commands, keys or contexts"
					aria-label="Search commands, keys or contexts"
					autocomplete="off"
					spellcheck="false"
					bind:value={query}
					onkeydown={onSearchKeydown}
				/>
			{/if}
			<button
				type="button"
				class="kv-inbox-btn kv-rec ws-interactive"
				class:is-on={recording}
				title={recording ? 'Search by words' : 'Record keys'}
				aria-label="Record keys"
				aria-pressed={recording}
				data-testid="shortcut-record-toggle"
				onclick={() => void toggleRecording()}
			>
				<Icons name="keyboard" size={14} />
			</button>
		</div>

		<div class="kv-filters">
			<SegmentedControl
				options={filters}
				value={category}
				ariaLabel="Show"
				role="radiogroup"
				size="xs"
				onchange={(next) => {
					shortcutRecording.stop();
					picked = next;
				}}
			/>
		</div>
	</div>

	<div class="kv-table ws-scroll" role="region" aria-label="Shortcuts" tabindex="-1">
		<div class="kv-cols" aria-hidden="true">
			<span>Command</span>
			<span>Keybinding</span>
			<span>When</span>
			<span>Source</span>
		</div>

		{#each groups as group (group.name)}
			<section class="kv-group" aria-label={group.name}>
				{#if headed}<h3 class="kv-group-name">{group.name}</h3>{/if}
				<ul class="kv-rows">
					{#each group.entries as entry (entry.id)}
						<ShortcutRow {entry} />
					{/each}
				</ul>
			</section>
		{/each}

		{#if scriptsGroup}
			<section class="kv-group" aria-label="Saved scripts">
				<div class="kv-group-head">
					{#if headed || scripts.length === 0}<h3 class="kv-group-name">Saved scripts</h3>{/if}
					{#if terminalPanel.scriptsSupported}
						<button
							type="button"
							class="kv-add ws-interactive"
							data-testid="shortcuts-add-script"
							onclick={() => terminalPanel.addScript()}
						>
							<Icons name="plus" size={11} />
							<span>Add script</span>
						</button>
					{/if}
				</div>
				<ul class="kv-rows">
					{#each scripts as script (script.id)}
						<li class="kv-script" data-script-id={script.id}>
							<span class="kv-script-cmd">
								<span class="kv-script-name">{script.name}</span>
								<span class="kv-script-line ws-mono" title={script.command}>{script.command}</span>
							</span>
							<span class="kv-script-keys">
								{#if script.hotkey}
									<KeyCaps combos={scriptCombos(script)} {apple} />
								{:else}
									<span class="kv-none">Unbound</span>
								{/if}
							</span>
							<span class="kv-script-when"
								>{script.cwd && script.cwd !== script.name ? script.cwd : ''}</span
							>
							<span class="kv-script-source">
								<button
									type="button"
									class="kv-run ws-interactive"
									aria-label={`Run ${script.name}`}
									onclick={() => run(script)}
								>
									<Icons name="play" size={11} />
									<span>Run</span>
								</button>
							</span>
						</li>
					{/each}
				</ul>
			</section>
		{/if}

		{#if empty}
			<p class="kv-empty" role="status">
				{#if recording && recorded}
					You have no command on these keys.
				{:else}
					You have no shortcut that matches "{asked}".
				{/if}
			</p>
		{/if}
	</div>
</div>

<ShortcutImportDialog
	open={importing}
	onclose={() => (importing = false)}
	onimported={onImported}
/>

<ConfirmDialog
	open={confirmingReset}
	title="Reset every shortcut?"
	description={`You lose your ${modified} changed ${modified === 1 ? 'shortcut' : 'shortcuts'}.`}
	confirmLabel="Reset"
	testid="shortcuts-reset-confirm"
	onconfirm={resetAll}
	onclose={() => (confirmingReset = false)}
/>

<style>
	.kv {
		--kv-cols: minmax(0, 1fr) 216px 168px 76px;
		--kv-gap: 16px;
		--kv-pad: 12px;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		gap: 12px;
		min-width: 0;
		min-height: 0;
		container-type: inline-size;
		container-name: keys;
	}

	.kv-btn {
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-control-bg);
		color: var(--ws-ink-2);
	}
	.kv-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.kv-tools {
		display: flex;
		flex: none;
		flex-direction: column;
		gap: 10px;
		min-width: 0;
	}

	/* One box: the magnifier, the words or the recorded keys, and the Record keys toggle in its right edge. */
	.kv-search {
		display: flex;
		align-items: center;
		gap: 6px;
		box-sizing: border-box;
		height: 32px;
		padding: 0 4px 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		transition: border-color var(--ws-dur-hover) var(--ws-ease-out);
	}
	.kv-search:focus-within {
		border-color: var(--ws-border-strong);
		box-shadow: var(--ws-focus-ring);
	}
	.kv-search-icon {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}
	.kv-input,
	.kv-capture {
		flex: 1 1 auto;
		min-width: 0;
		height: 100%;
		margin: 0;
		padding: 0;
		border: 0;
		outline: none;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
	}
	.kv-input::placeholder,
	.kv-ph {
		color: var(--ws-ink-3);
	}
	.kv-input::-webkit-search-cancel-button {
		display: none;
	}
	.kv-capture {
		display: inline-flex;
		align-items: center;
		cursor: default;
	}
	.kv-inbox-btn {
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		margin: 0;
		padding: 0;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.kv-inbox-btn:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}
	/* Record keys is on: the toggle reads as pressed, in neutral ink. */
	.kv-rec.is-on {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}

	/* Seven filters are wider than a phone: the row scrolls sideways, no bar. */
	.kv-filters {
		display: flex;
		min-width: 0;
		overflow-x: auto;
		scrollbar-width: none;
	}
	.kv-filters::-webkit-scrollbar {
		display: none;
	}

	/* The table scrolls here, under its own header. */
	.kv-table {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		margin: 0 calc(-1 * var(--kv-pad));
		padding: 0 0 24px;
		overflow-y: auto;
		overscroll-behavior: contain;
		/* The columns stay put when a filter leaves too few rows to scroll. */
		scrollbar-gutter: stable;
		border-top: 1px solid var(--ws-hairline);
		outline: none;
	}
	.kv-cols {
		position: sticky;
		top: 0;
		z-index: 2;
		display: grid;
		grid-template-columns: var(--kv-cols);
		align-items: center;
		column-gap: var(--kv-gap);
		height: 30px;
		padding: 0 var(--kv-pad);
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.kv-group {
		padding-top: 6px;
	}
	.kv-group-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding-right: var(--kv-pad);
	}
	.kv-group-head:not(:has(.kv-group-name)) {
		justify-content: flex-end;
	}
	.kv-group-name {
		margin: 0;
		padding: 8px var(--kv-pad) 4px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 16px;
	}
	.kv-rows {
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.kv-script {
		display: grid;
		grid-template-columns: var(--kv-cols);
		align-items: center;
		column-gap: var(--kv-gap);
		min-height: 32px;
		padding: 0 var(--kv-pad);
		border-radius: var(--ws-radius-sm);
	}
	.kv-script-cmd {
		display: flex;
		align-items: baseline;
		gap: 8px;
		min-width: 0;
	}
	.kv-script-name {
		flex: none;
		max-width: 60%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}
	.kv-script-line,
	.kv-script-when {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
	}
	.kv-script-when {
		font-family: var(--hk-font-mono);
	}
	.kv-none {
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}
	.kv-run,
	.kv-add {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 24px;
		margin: 0 0 0 -6px;
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.kv-add {
		margin: 0;
	}
	.kv-run:focus-visible,
	.kv-add:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}

	.kv-empty {
		margin: 0;
		padding: 72px var(--kv-pad);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
		text-align: center;
		overflow-wrap: anywhere;
	}

	@media (hover: hover) and (pointer: fine) {
		.kv-btn:hover {
			border-color: var(--ws-border-hover);
			color: var(--ws-ink);
		}
		.kv-inbox-btn:not(.is-on):hover,
		.kv-run:hover,
		.kv-add:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.kv-script:hover {
			background: var(--ws-hover-canvas);
		}
	}

	/* A narrow table: no column header, the keys beside the command, the rest out. */
	@container keys (max-width: 599.98px) {
		.kv-cols {
			display: none;
		}
		.kv-script {
			grid-template-columns: minmax(0, 1fr) auto auto;
			min-height: 44px;
		}
		.kv-script-cmd {
			flex-direction: column;
			align-items: flex-start;
			gap: 0;
		}
		.kv-script-name,
		.kv-script-line {
			max-width: 100%;
		}
		.kv-script-when {
			display: none;
		}
	}
</style>
