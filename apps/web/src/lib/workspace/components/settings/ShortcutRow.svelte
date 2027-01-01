<!--
  One row of the keyboard shortcuts table: Command, Keybinding, When, Source.
  A press on the row turns its keys into a recorder: the next combo you press
  is the new key. A combo another command has waits for Replace or Keep both;
  Escape, Cancel and a press elsewhere leave the key as it was. A changed row
  says User and carries its own reset.

  The <li> carries data-shortcut-recorder while it records, so Workspace's
  global shortcuts stand down (shortcuts.ts). Bare Tab is never recorded: it
  moves to the row's buttons, so a keyboard reaches Unbind, Reset and Cancel.

  The columns come from --kv-cols on the table (KeyboardShortcutsView); a
  narrow table drops When under the command and hides Source.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import KeyCaps from '$lib/components/shortcuts/KeyCaps.svelte';
	import {
		needsModifier,
		shortcutRecording,
		shortcutTitle,
		whenTag
	} from '$lib/components/shortcuts/shortcutView.svelte';
	import {
		browserReservedWarning,
		comboPresses,
		eventToCombo,
		isApplePlatform,
		SHORTCUT_BY_ID,
		shortcutKeys,
		type ShortcutEntry
	} from '$lib/workspace/shortcutCatalog';
	import { shortcutPrefs, type ResolvedShortcutEntry } from '$lib/workspace/shortcutPrefs.svelte';
	import Icons from '../shell/Icons.svelte';

	let { entry }: { entry: ResolvedShortcutEntry } = $props();

	const apple = isApplePlatform();
	const names = new Intl.ListFormat('en', { style: 'long', type: 'conjunction' });

	let title = $derived(shortcutTitle(entry));
	let when = $derived(whenTag(entry));
	let open = $derived(shortcutRecording.id === entry.id);

	/** Modifiers held with no key yet, as caps. */
	let held = $state<string[]>([]);
	/** A combo another command has: it waits for Replace or Keep both. */
	let captured = $state<string | null>(null);
	let clashes = $state<ShortcutEntry[]>([]);
	/** Why the last press was refused: it needs a modifier, or it is the send key. */
	let refused = $state<'modifier' | 'send' | null>(null);

	let row = $state<HTMLLIElement | undefined>(undefined);
	let field = $state<HTMLButtonElement | undefined>(undefined);
	let keysButton = $state<HTMLButtonElement | undefined>(undefined);
	let replaceButton = $state<HTMLButtonElement | undefined>(undefined);

	$effect(() => {
		if (!open) {
			held = [];
			captured = null;
			clashes = [];
			refused = null;
		}
	});

	/** "Ctrl+Shift+D, or Ctrl+J" for a screen reader. */
	function spoken(combos: readonly string[]): string {
		return combos
			.map((combo) =>
				comboPresses(combo, false)
					.map((press) => press.join('+'))
					.join(' then ')
			)
			.join(', or ');
	}

	function titlesOf(entries: readonly Pick<ShortcutEntry, 'id' | 'title'>[]): string {
		return names.format(entries.map((e) => shortcutTitle(e)));
	}

	let keysLabel = $derived(
		entry.combos.length
			? `Change the keys for ${title}: ${spoken(entry.combos)}`
			: `Set keys for ${title}`
	);

	/** Other commands on the same keys, after Keep both or an import. */
	let shared = $derived(
		entry.conflictsWith
			.map((id) => SHORTCUT_BY_ID.get(id))
			.filter((e): e is ShortcutEntry => e !== undefined)
	);
	let reserved = $derived(
		entry.combos.map((combo) => browserReservedWarning(combo)).find((note) => note !== null) ?? null
	);
	/** With Cmd+Enter as the send key, no command can take it. */
	let sendCombo = $derived(shortcutPrefs.sendKey === 'mod-enter' ? '⌘↵' : null);

	async function start(): Promise<void> {
		shortcutRecording.start(entry.id);
		await tick();
		field?.focus();
	}

	async function close(): Promise<void> {
		const had = open;
		shortcutRecording.stop(entry.id);
		if (!had) return;
		await tick();
		keysButton?.focus({ preventScroll: true });
	}

	function heldCaps(e: KeyboardEvent): string[] {
		const mods =
			(apple ? (e.ctrlKey ? '⌃' : '') + (e.metaKey ? '⌘' : '') : e.ctrlKey ? '⌘' : '') +
			(e.altKey ? '⌥' : '') +
			(e.shiftKey ? '⇧' : '');
		return mods ? shortcutKeys(mods, apple) : [];
	}

	async function take(combo: string): Promise<void> {
		if (entry.combos.length === 1 && entry.combos[0] === combo) {
			void close();
			return;
		}
		const found = shortcutPrefs.conflictsFor(entry.id, combo, apple);
		if (found.length === 0) {
			shortcutPrefs.assignCombo(entry.id, combo);
			void close();
			return;
		}
		captured = combo;
		clashes = found;
		await tick();
		replaceButton?.focus();
	}

	function onFieldKeydown(e: KeyboardEvent): void {
		const bare = !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey;
		if (e.key === 'Tab' && bare) return;
		e.preventDefault();
		e.stopPropagation();
		if (e.key === 'Escape' && bare) {
			void close();
			return;
		}
		const combo = eventToCombo(e, apple);
		if (!combo) {
			held = heldCaps(e);
			return;
		}
		held = [];
		captured = null;
		clashes = [];
		if (needsModifier(combo)) {
			refused = 'modifier';
			return;
		}
		if (combo === sendCombo) {
			refused = 'send';
			return;
		}
		refused = null;
		void take(combo);
	}

	function onFieldKeyup(e: KeyboardEvent): void {
		// Space on a button clicks on keyup; the recorder has nothing to click.
		e.preventDefault();
		if (!captured) held = heldCaps(e);
	}

	function onRowKeydown(e: KeyboardEvent): void {
		if (!open || e.key !== 'Escape') return;
		e.preventDefault();
		e.stopPropagation();
		void close();
	}

	/** Focus left the row: a press elsewhere, or another window. */
	function onRowFocusout(e: FocusEvent): void {
		if (!open) return;
		const next = e.relatedTarget;
		if (next instanceof Node && row?.contains(next)) return;
		// A control the row just swapped out (the keys for the recorder, the
		// recorder for Replace) loses focus before its successor takes it.
		// Look once the swap is done.
		setTimeout(() => {
			if (!open || !row) return;
			if (row.contains(document.activeElement)) return;
			shortcutRecording.stop(entry.id);
		}, 0);
	}

	function replace(): void {
		if (captured) shortcutPrefs.assignCombo(entry.id, captured, { stealConflicts: true });
		void close();
	}

	function keepBoth(): void {
		if (captured) shortcutPrefs.assignCombo(entry.id, captured);
		void close();
	}

	function unbind(): void {
		shortcutPrefs.clearBinding(entry.id);
		void close();
	}

	function reset(): void {
		shortcutPrefs.resetAction(entry.id);
		void close();
	}
</script>

<!-- Escape and focus leaving the row close its recorder. -->
<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<li
	bind:this={row}
	class="kr"
	class:is-open={open}
	class:is-user={entry.isCustom}
	data-shortcut-id={entry.id}
	data-shortcut-recorder={open ? 'true' : undefined}
	onkeydown={onRowKeydown}
	onfocusout={onRowFocusout}
>
	<div class="kr-main">
		<span class="kr-cmd">{title}</span>

		<span class="kr-keys">
			{#if open}
				<button
					bind:this={field}
					type="button"
					class="kr-field"
					aria-label={`Press the new keys for ${title}`}
					data-testid="shortcut-recorder"
					onkeydown={onFieldKeydown}
					onkeyup={onFieldKeyup}
				>
					{#if captured}
						<KeyCaps combos={[captured]} {apple} />
					{:else if held.length}
						<span class="kr-held">
							{#each held as key (key)}<kbd>{key}</kbd>{/each}
						</span>
					{:else}
						<span class="kr-caret" aria-hidden="true"></span>
						<span class="kr-ph">Press keys</span>
					{/if}
				</button>
			{:else}
				<button
					bind:this={keysButton}
					type="button"
					class="kr-edit"
					aria-label={keysLabel}
					onclick={() => void start()}
				>
					{#if entry.combos.length}
						<KeyCaps combos={entry.combos} {apple} />
					{:else}
						<span class="kr-unbound">Unbound</span>
					{/if}
				</button>
			{/if}
		</span>

		<span class="kr-when">{when}</span>

		<span class="kr-source">
			<span class="kr-source-name">{entry.isCustom ? 'User' : 'Default'}</span>
			{#if entry.isCustom && !open}
				<button
					type="button"
					class="kr-reset ws-interactive"
					title="Reset to default"
					aria-label={`Reset ${title} to its default keys`}
					data-action="row-reset"
					onclick={reset}
				>
					<Icons name="undo" size={12} />
				</button>
			{/if}
		</span>
	</div>

	{#if open}
		<!-- A press on a button here must not take focus from the recorder first:
		     Safari gives a clicked button no focus, and the row would close under the click. -->
		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div class="kr-panel" onmousedown={(e) => e.preventDefault()}>
			<p
				class="kr-msg"
				role="status"
				data-state={captured ? 'clash' : refused ? 'refused' : 'listening'}
			>
				{#if captured}
					You use <KeyCaps combos={[captured]} {apple} size="sm" /> for {titlesOf(clashes)}.
				{:else if refused === 'modifier'}
					Hold {apple ? '⌘, ⌃ or ⌥' : 'Ctrl or Alt'} with that key.
				{:else if refused === 'send' && sendCombo}
					You send with <KeyCaps combos={[sendCombo]} {apple} size="sm" />. Press other keys.
				{/if}
			</p>
			<div class="kr-acts">
				{#if captured}
					<button
						bind:this={replaceButton}
						type="button"
						class="kr-btn kr-btn--strong ws-btn-sm ws-interactive"
						data-action="replace"
						onclick={replace}>Replace</button
					>
					<button
						type="button"
						class="kr-btn ws-btn-sm ws-interactive"
						data-action="keep-both"
						onclick={keepBoth}>Keep both</button
					>
				{:else}
					{#if entry.combos.length}
						<button
							type="button"
							class="kr-btn ws-btn-sm ws-interactive"
							data-action="unbind"
							onclick={unbind}>Unbind</button
						>
					{/if}
					{#if entry.isCustom}
						<button
							type="button"
							class="kr-btn ws-btn-sm ws-interactive"
							data-action="reset"
							onclick={reset}>Reset</button
						>
					{/if}
				{/if}
				<button
					type="button"
					class="kr-btn ws-btn-sm ws-interactive"
					data-action="cancel"
					onclick={() => void close()}>Cancel</button
				>
			</div>
		</div>
	{:else if shared.length}
		<p class="kr-note kr-note--warn" data-note="shared">
			You also use these keys for {titlesOf(shared)}.
		</p>
	{:else if reserved}
		<p class="kr-note" data-note="reserved">{reserved}</p>
	{/if}
</li>

<style>
	.kr {
		position: relative;
		border-radius: var(--ws-radius-sm);
	}
	.kr.is-open {
		background: var(--ws-selected-row-bg);
	}

	.kr-main {
		position: relative;
		display: grid;
		grid-template-columns: var(--kv-cols);
		align-items: center;
		column-gap: var(--kv-gap, 16px);
		min-height: 32px;
		padding: 0 var(--kv-pad, 12px);
		border-radius: var(--ws-radius-sm);
	}

	.kr-cmd {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		line-height: 20px;
	}

	.kr-keys {
		display: flex;
		align-items: center;
		min-width: 0;
	}

	/* The keys are the button; it covers the row, so a press anywhere records. */
	.kr-edit {
		display: inline-flex;
		align-items: center;
		min-height: 24px;
		margin: 0;
		padding: 0;
		border: 0;
		border-radius: var(--hk-radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}
	.kr-edit::after {
		content: '';
		position: absolute;
		inset: 0;
		border-radius: var(--ws-radius-sm);
	}
	.kr-edit:focus-visible {
		outline: none;
	}
	.kr-edit:focus-visible::after {
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}
	.kr-unbound,
	.kr-ph {
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}

	.kr-field {
		display: inline-flex;
		align-items: center;
		justify-content: flex-start;
		gap: 6px;
		box-sizing: border-box;
		width: 100%;
		max-width: 200px;
		height: 26px;
		margin: 0;
		padding: 0 8px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-2);
		font: inherit;
		cursor: default;
	}
	.kr-field:focus {
		outline: 2px solid var(--ws-accent);
		outline-offset: 1px;
	}
	.kr-held {
		display: inline-flex;
		align-items: center;
		gap: 3px;
	}
	.kr-held kbd {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		box-sizing: border-box;
		min-width: 20px;
		height: 20px;
		padding: 0 5px;
		border: 1px solid var(--hk-border);
		border-bottom-color: var(--hk-border-strong);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-field);
		color: var(--hk-text-2);
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		line-height: 1;
	}
	/* A text caret: the field takes what you press next. It blinks only while
	   the field has the keyboard. */
	.kr-caret {
		width: 1px;
		height: 14px;
		background: var(--ws-ink-3);
		opacity: 0;
	}
	.kr-field:focus .kr-caret {
		opacity: 1;
		animation: kr-blink 1.1s steps(1, end) infinite;
	}
	@keyframes kr-blink {
		50% {
			opacity: 0;
		}
	}

	.kr-when {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-xs);
	}

	.kr-source {
		display: flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}
	.kr.is-user .kr-source-name {
		color: var(--ws-ink);
	}
	/* Above the row's own button, so it takes its press. */
	.kr-reset {
		position: relative;
		z-index: 1;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		margin: 0;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.kr-reset:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}

	.kr-panel {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 4px 12px;
		padding: 2px var(--kv-pad, 12px) 8px;
	}
	/* The sentence keeps one line while the row has room for it; the buttons
	   take the next line before the sentence breaks. */
	.kr-msg {
		flex: 1 1 auto;
		width: max-content;
		max-width: 100%;
		min-width: 0;
		margin: 0;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-md);
		line-height: 24px;
	}
	.kr-msg:empty {
		display: none;
	}
	.kr-acts {
		display: flex;
		flex: none;
		align-items: center;
		gap: 6px;
	}
	.kr-btn {
		border: 1px solid transparent;
		background: transparent;
		color: var(--ws-ink-2);
	}
	.kr-btn--strong {
		border-color: var(--ws-border-strong);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
	}
	.kr-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.kr-note {
		margin: -4px 0 0;
		padding: 0 var(--kv-pad, 12px) 6px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		line-height: 16px;
		text-wrap: pretty;
	}
	.kr-note--warn {
		color: var(--ws-status-approval);
	}

	@media (hover: hover) and (pointer: fine) {
		.kr:not(.is-open) .kr-main:has(.kr-edit:hover) {
			background: var(--ws-hover-canvas);
		}
		.kr-reset {
			opacity: 0;
		}
		.kr:hover .kr-reset,
		.kr-reset:focus-visible {
			opacity: 1;
		}
		.kr-reset:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
		.kr-btn:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
	}

	/* A narrow table: the command over its context, the keys beside them. */
	@container keys (max-width: 599.98px) {
		.kr-main {
			grid-template-columns: minmax(0, 1fr) auto;
			grid-template-areas:
				'cmd keys'
				'when keys';
			row-gap: 0;
			min-height: 44px;
			padding-block: 5px;
		}
		.kr-cmd {
			grid-area: cmd;
			white-space: normal;
		}
		.kr-keys {
			grid-area: keys;
			justify-content: flex-end;
		}
		.kr-when {
			grid-area: when;
		}
		.kr-when:empty,
		.kr-source {
			display: none;
		}
		.kr-field {
			width: 9.5rem;
		}
		.kr-panel {
			justify-content: flex-start;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.kr-field:focus .kr-caret {
			animation: none;
		}
	}
</style>
