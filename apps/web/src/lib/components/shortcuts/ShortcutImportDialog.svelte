<!--
  Import keybindings (DECISIONS I-2815). Two ways in, one dialog:
  - another tool's defaults (T3 Code, Orca, Claude Code), for a person who
    never changed a key there and has no file to hunt for;
  - a keybindings file, pasted or chosen: Claude Code's, T3 Code's, Orca's or
    a Repose export. The importer names the source as soon as it can read
    the text.
  Either way the dialog lists the Repose shortcuts it sets before anything
  changes, and every imported key lands as a change the table shows under
  Modified, so a person sees it and resets what they do not want.
-->
<script lang="ts">
	import { toast } from 'svelte-sonner';
	import Dialog from '$lib/components/Dialog.svelte';
	import { KEYMAP_PRESETS, SHORTCUT_BY_ID, type ShortcutId } from '$lib/workspace/shortcutCatalog';
	import {
		importKeybindingsJson,
		type ImportSourceFormat,
		type ShortcutImportResult
	} from '$lib/workspace/shortcutImport';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import KeyCaps from './KeyCaps.svelte';
	import {
		importPlatform,
		shortcutRecording,
		shortcutTitle,
		starterChanges,
		starterSources,
		type StarterSource
	} from './shortcutView.svelte';

	let {
		open = $bindable(false),
		onclose,
		onimported
	}: {
		open: boolean;
		onclose: () => void;
		/** After keys changed: the table switches to what the import set. */
		onimported?: () => void;
	} = $props();

	const uid = $props.id();
	const SOURCE_LABEL: Record<ImportSourceFormat, string> = {
		claude: 'Claude Code',
		t3code: 'T3 Code',
		orca: 'Orca',
		repose: 'Repose'
	};
	const paths = KEYMAP_PRESETS.filter((p) => p.importPathHint);

	type Source = StarterSource | 'file' | '';

	let source = $state<Source>('');
	let text = $state('');
	/** A tool's file holds only what its owner changed: its defaults come along unless unticked. */
	let withDefaults = $state(true);
	let fileInput = $state<HTMLInputElement | undefined>(undefined);
	let readError = $state<string | undefined>(undefined);

	$effect(() => {
		if (open) {
			source = '';
			text = '';
			withDefaults = true;
			readError = undefined;
		}
	});

	let starters = $derived(open ? starterSources() : []);
	let starter = $derived(starters.find((s) => s.id === source));

	let result = $derived<ShortcutImportResult | null>(
		source === 'file' && text.trim() ? importKeybindingsJson(text, importPlatform()) : null
	);
	let found = $derived(result?.ok ? result : null);
	let error = $derived(readError ?? (result && !result.ok ? result.error : undefined));
	/** The tool a pasted file comes from, when its defaults can come along. */
	let fileTool = $derived<StarterSource | null>(
		found?.format && found.format !== 'repose' && starterChanges(found.format).length > 0
			? found.format
			: null
	);

	/** What Import sets: a row for each Repose shortcut, in the order the source gives them. */
	let preview = $derived.by((): { id: ShortcutId; combos: string[] }[] => {
		if (starter) return starter.changes;
		if (!found) return [];
		// The tool's defaults first; a key the file sets takes that command's row.
		const rows: { id: ShortcutId; combos: string[] }[] =
			fileTool && withDefaults ? starterChanges(fileTool).map((change) => ({ ...change })) : [];
		for (const binding of found.mapped) {
			const at = rows.findIndex((row) => row.id === binding.id);
			if (at >= 0) rows[at] = { id: binding.id, combos: binding.combos };
			else rows.push({ id: binding.id, combos: binding.combos });
		}
		return rows;
	});

	/** A Repose export carries a follow-up default and a send key even with no changed key. */
	let importable = $derived(preview.length > 0 || found?.format === 'repose');
	let replaced = $derived(shortcutPrefs.customizedCount);

	function count(n: number, one: string, many: string): string {
		return `${n} ${n === 1 ? one : many}`;
	}

	async function onFile(e: Event): Promise<void> {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = '';
		if (!file) return;
		readError = undefined;
		if (file.size > 1_000_000) {
			readError = 'Choose a keybindings file under 1 MB.';
			return;
		}
		try {
			text = await file.text();
		} catch {
			readError = 'Could not read that file. Paste its text.';
		}
	}

	function apply(): void {
		if (!importable) return;
		shortcutRecording.stop();
		let from = '';
		if (starter) {
			shortcutPrefs.importStarter(starter.id);
			from = starter.label;
		} else if (found) {
			if (fileTool && withDefaults) {
				// The tool's defaults first, then what the file changes on top of them.
				shortcutPrefs.importStarter(fileTool);
				for (const binding of found.mapped) shortcutPrefs.setOverride(binding.id, binding.combos);
			} else {
				shortcutPrefs.applyImport(found);
			}
			from = found.format ? SOURCE_LABEL[found.format] : '';
		}
		const n = preview.length;
		toast.success(
			n > 0
				? `You imported ${count(n, 'shortcut', 'shortcuts')}${from ? ` from ${from}` : ''}.`
				: 'You imported your shortcut settings.'
		);
		onimported?.();
		onclose();
	}
</script>

<Dialog
	{open}
	title="Import keybindings"
	size="md"
	testid="shortcut-import-dialog"
	submitLabel="Import"
	submitDisabled={!importable}
	submitTestId="shortcut-import-apply"
	autofocus={false}
	onsubmit={apply}
	{onclose}
>
	<div class="si">
		<fieldset class="si-sources">
			<legend class="hk-sr">Import from</legend>
			{#each starters as item (item.id)}
				<label class="si-source" class:is-on={source === item.id} data-source={item.id}>
					<input type="radio" name={`${uid}-source`} value={item.id} bind:group={source} />
					<span class="si-source-name">{item.label} defaults</span>
					<span class="si-source-count">{count(item.changes.length, 'shortcut', 'shortcuts')}</span>
				</label>
			{/each}
			<label class="si-source" class:is-on={source === 'file'} data-source="file">
				<input type="radio" name={`${uid}-source`} value="file" bind:group={source} />
				<span class="si-source-name">A keybindings file</span>
			</label>
		</fieldset>

		{#if source === 'file'}
			<div class="si-field">
				<div class="si-label">
					<label class="hk-field-label" for={`${uid}-text`}>Keybindings JSON</label>
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						onclick={() => fileInput?.click()}>Choose file…</button
					>
					<input
						bind:this={fileInput}
						type="file"
						class="si-file"
						accept=".json,.jsonc,application/json,text/plain"
						tabindex="-1"
						aria-label="Keybindings file"
						onchange={onFile}
					/>
				</div>
				<!-- svelte-ignore a11y_autofocus -->
				<textarea
					id={`${uid}-text`}
					class="hk-textarea si-text"
					rows="5"
					placeholder="Paste the text of a keybindings.json file"
					spellcheck="false"
					autocomplete="off"
					autocapitalize="off"
					aria-invalid={error ? 'true' : undefined}
					aria-describedby={error ? `${uid}-error` : undefined}
					autofocus
					bind:value={text}
					oninput={() => (readError = undefined)}
				></textarea>
				{#if error}
					<p id={`${uid}-error`} class="hk-field-error" role="alert">{error}</p>
				{:else if !found}
					<dl class="si-paths">
						{#each paths as path (path.id)}
							<div>
								<dt>{path.label}</dt>
								<dd>{path.importPathHint}</dd>
							</div>
						{/each}
					</dl>
				{/if}
			</div>
		{/if}

		{#if starter || found}
			<section class="si-found" aria-label="What this sets" data-testid="shortcut-import-found">
				{#if found}
					<p class="si-summary">
						<span class="hk-badge" data-testid="shortcut-import-source"
							>{found.format ? SOURCE_LABEL[found.format] : 'Keybindings'}</span
						>
						{#if preview.length}
							<span>{count(preview.length, 'shortcut', 'shortcuts')}</span>
						{:else if found.format === 'repose'}
							<span>No changed shortcuts</span>
						{:else}
							<span>You have no Repose shortcut for the commands in this file.</span>
						{/if}
					</p>
				{/if}

				{#if preview.length}
					<ul class="si-list">
						{#each preview as binding (binding.id)}
							{@const entry = SHORTCUT_BY_ID.get(binding.id)}
							<li>
								<span class="si-name">{entry ? shortcutTitle(entry) : binding.id}</span>
								{#if binding.combos.length}
									<KeyCaps combos={binding.combos} />
								{:else}
									<span class="si-none">Unbound</span>
								{/if}
							</li>
						{/each}
					</ul>
				{/if}

				{#if found?.unmappedCommands.length}
					<details class="si-unmapped">
						<summary>
							{count(found.unmappedCommands.length, 'command', 'commands')} with no Repose shortcut
						</summary>
						<p>{found.unmappedCommands.join(', ')}</p>
					</details>
				{/if}

				{#if fileTool}
					<label class="hk-check si-defaults">
						<input type="checkbox" bind:checked={withDefaults} />
						<span>Include {SOURCE_LABEL[fileTool]}'s defaults</span>
					</label>
				{/if}

				{#if importable && replaced > 0}
					<p class="si-replaces">
						You replace your {count(replaced, 'changed shortcut', 'changed shortcuts')}.
					</p>
				{/if}
			</section>
		{/if}
	</div>
</Dialog>

<style>
	.si {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--hk-s4);
	}

	/* Where the keys come from: one row each, the radio its control. */
	.si-sources {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
	}
	.si-source {
		display: flex;
		align-items: center;
		gap: var(--hk-s3);
		min-height: 2.5rem;
		padding: 0 var(--hk-s3);
		border-top: 1px solid var(--hk-hairline);
		cursor: pointer;
		font-size: 0.875rem;
	}
	.si-source:first-of-type {
		border-top: 0;
		border-radius: var(--hk-radius) var(--hk-radius) 0 0;
	}
	.si-source:last-of-type {
		border-radius: 0 0 var(--hk-radius) var(--hk-radius);
	}
	.si-source:hover,
	.si-source.is-on {
		background: var(--hk-field-on);
	}
	.si-source-name {
		flex: 1 1 auto;
		min-width: 0;
		color: var(--hk-text);
	}
	.si-source-count {
		flex: none;
		color: var(--hk-text-3);
		font-size: 0.8125rem;
		font-variant-numeric: tabular-nums;
	}

	.si-label {
		display: flex;
		align-items: flex-end;
		justify-content: space-between;
		gap: var(--hk-s3);
		margin-bottom: 0.375rem;
	}
	.si-label :global(.hk-field-label) {
		margin-bottom: 0;
	}
	.si-file {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
	.si-text {
		min-height: 6.5rem;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		line-height: 1.125rem;
	}

	/* Where each tool keeps the file: the answer to "which file?". */
	.si-paths {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: 0.125rem var(--hk-s3);
		margin: var(--hk-s2) 0 0;
		color: var(--hk-text-3);
		font-size: 0.75rem;
		line-height: 1.125rem;
	}
	.si-paths > div {
		display: contents;
	}
	.si-paths dt,
	.si-paths dd {
		margin: 0;
	}
	.si-paths dd {
		min-width: 0;
		overflow-wrap: anywhere;
		font-family: var(--hk-font-mono);
	}

	.si-found {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--hk-s3);
	}
	.si-summary {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
		margin: 0;
		color: var(--hk-text-2);
		font-size: 0.8125rem;
	}
	.si-list {
		max-height: 13.75rem;
		margin: 0;
		padding: 0 var(--hk-s3);
		overflow-y: auto;
		overscroll-behavior: contain;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		list-style: none;
	}
	.si-list li {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s3);
		min-height: 2.125rem;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.8125rem;
	}
	/* A phone's dialog is a page: the list takes its height and the page scrolls. */
	@media (max-width: 639.98px) {
		.si-list {
			max-height: none;
		}
	}
	.si-list li:first-child {
		border-top: 0;
	}
	.si-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--hk-text);
	}
	.si-none {
		flex: none;
		color: var(--hk-text-3);
		font-size: 0.75rem;
	}

	.si-unmapped {
		color: var(--hk-text-3);
		font-size: 0.8125rem;
	}
	.si-unmapped summary {
		width: fit-content;
		cursor: pointer;
	}
	.si-unmapped p {
		margin: var(--hk-s1) 0 0;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		line-height: 1.125rem;
		overflow-wrap: anywhere;
	}
	.si-replaces {
		margin: 0;
		color: var(--hk-text-2);
		font-size: 0.8125rem;
	}
</style>
