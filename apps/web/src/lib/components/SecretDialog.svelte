<!--
  The one place a secret's value is typed or pasted on the dashboard, in a
  Dialog (system.md "Dialog"; the reference dialog). Two
  uses:
  - ask: an agent asked for a named secret with `repose-ask --secret`.
  - add: "Add secret" on a project's Config tab or under Settings.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import { encodeBase64 } from '$lib/base64';
	import { agentLink, type AgentLink } from '$lib/agent-link';
	import { normalizeSecretName } from '$lib/names';
	import Dialog from './Dialog.svelte';

	const NAME_RE = /^[A-Z][A-Z0-9_]{0,63}$/;
	const SHELL = new Set(['BASH_ENV', 'ENV', 'REPOSE_ENV_GEN']);
	const MAX_BYTES = 64 * 1024;

	let {
		open = false,
		mode,
		name: fixedName = '',
		agent = '',
		reason = '',
		target,
		existing,
		notice,
		link,
		saveLabel = 'Save',
		fileTestId = 'secret-file-name',
		onsave,
		onclose
	}: {
		open?: boolean;
		mode: 'ask' | 'add';
		name?: string;
		agent?: string;
		reason?: string;
		target?: string;
		existing?: (name: string) => string | undefined;
		notice?: string;
		link?: AgentLink;
		saveLabel?: string;
		fileTestId?: string;
		onsave: (name: string, base64: string) => Promise<string | undefined>;
		onclose: () => void;
	} = $props();

	let valueField = $state<HTMLInputElement | HTMLTextAreaElement | undefined>(undefined);
	let nameField = $state<HTMLInputElement | undefined>(undefined);
	let fileInput = $state<HTMLInputElement | undefined>(undefined);

	let typedName = $state('');
	let value = $state('');
	let multiline = $state(false);
	let file = $state<File | undefined>(undefined);
	let shown = $state(false);
	let saving = $state(false);
	let nameError = $state<string | undefined>(undefined);
	let valueError = $state<string | undefined>(undefined);

	const canMaskArea = typeof CSS !== 'undefined' && CSS.supports('-webkit-text-security', 'disc');

	let name = $derived(mode === 'ask' ? fixedName : normalizeSecretName(typedName));
	let nameSavedAs = $derived(
		mode === 'add' &&
			!nameError &&
			name &&
			NAME_RE.test(name) &&
			name !== typedName.trim().toUpperCase()
			? name
			: undefined
	);
	let sent = $derived(value.replace(/\r?\n$/, ''));
	let bytes = $derived(file ? file.size : new Blob([sent]).size);
	let lines = $derived(file || sent === '' ? 0 : sent.split('\n').length);
	let edges = $derived(
		sent !== '' && /^\s/.test(sent)
			? /\s$/.test(sent)
				? 'starts and ends with a space'
				: 'starts with a space'
			: sent !== '' && /\s$/.test(sent)
				? 'ends with a space'
				: ''
	);
	let replaces = $derived(name && NAME_RE.test(name) ? existing?.(name) : undefined);
	let shownLink = $derived(agentLink(link));
	let canToggle = $derived(!file && (!multiline || canMaskArea));

	const uid = $props.id();
	const ids = {
		about: `sdlg-about-${uid}`,
		value: `sdlg-value-${uid}`,
		name: `sdlg-name-${uid}`,
		nameError: `sdlg-name-error-${uid}`,
		nameSaved: `sdlg-name-saved-${uid}`,
		status: `sdlg-status-${uid}`,
		file: `sdlg-file-${uid}`
	};

	$effect(() => {
		if (!open) reset();
	});

	function reset() {
		typedName = '';
		value = '';
		multiline = false;
		file = undefined;
		if (fileInput) fileInput.value = '';
		shown = false;
		nameError = undefined;
		valueError = undefined;
		saving = false;
	}

	function close() {
		reset();
		onclose();
	}

	function size(n: number): string {
		return n < 1024 ? `${n} B` : `${(n / 1024).toFixed(1)} KB`;
	}

	function checkName(n: string): string | undefined {
		if (n === '') return 'Enter a name.';
		if (SHELL.has(n)) return `${n} is reserved for loading secrets.`;
		if (!NAME_RE.test(n))
			return 'Use A-Z, 0-9 and _, starting with a letter, at most 64 characters.';
		return undefined;
	}

	async function save() {
		if (saving) return;
		nameError = mode === 'add' ? checkName(name) : undefined;
		valueError = undefined;
		if (!file && sent === '') valueError = 'Paste the value.';
		else if (bytes > MAX_BYTES) valueError = 'Keep secret values under 64 KB.';
		if (nameError) nameField?.focus();
		else if (valueError) valueField?.focus();
		if (nameError || valueError) return;
		saving = true;
		const base64 = file ? encodeBase64(await file.arrayBuffer()) : encodeBase64(sent);
		const err = await onsave(name, base64);
		saving = false;
		if (err) {
			valueError = err;
			valueField?.focus();
		}
	}

	async function onpaste(e: ClipboardEvent) {
		if (multiline) return;
		const text = e.clipboardData?.getData('text/plain') ?? '';
		if (!/\r|\n/.test(text.replace(/\r?\n$/, ''))) return;
		e.preventDefault();
		value = text;
		multiline = true;
		valueError = undefined;
		await tick();
		valueField?.focus();
		if (valueField) valueField.selectionStart = valueField.selectionEnd = value.length;
	}

	function onareakeydown(e: KeyboardEvent) {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && !e.isComposing) {
			e.preventDefault();
			void save();
		}
	}

	function pickFile() {
		file = fileInput?.files?.[0];
		valueError = undefined;
	}
	function clearFile() {
		file = undefined;
		if (fileInput) fileInput.value = '';
		void tick().then(() => valueField?.focus());
	}
</script>

{#snippet secretName(n: string)}{#each n.split('_') as part, i (i)}{#if i > 0}_<wbr
			/>{/if}{part}{/each}{/snippet}

{#snippet askTitle()}
	<span class="sdlg-name">{@render secretName(name)}</span>
{/snippet}

<Dialog
	{open}
	title={mode === 'ask' ? name : 'Add a secret'}
	titleContent={mode === 'ask' ? askTitle : undefined}
	size="md"
	testid="secret-dialog"
	describedBy={mode === 'ask' ? ids.about : undefined}
	onsubmit={() => void save()}
	submitLabel={saveLabel}
	busy={saving}
	busyLabel="Saving…"
	submitTestId="secret-save"
	onclose={close}
>
	<div class="sdlg-body">
		{#if mode === 'ask'}
			<div id={ids.about} class="sdlg-ask">
				<p class="sdlg-who">
					<span class="sdlg-agent">{agent}</span> asks for it on {target}
				</p>
				{#if reason}<p class="sdlg-reason">{reason}</p>{/if}
				{#if shownLink}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- checked by agentLink -->
					<a
						class="hk-link sdlg-link"
						href={shownLink.href}
						target="_blank"
						rel="noopener noreferrer">{shownLink.text}</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
			</div>
		{/if}

		{#if notice}<p class="sdlg-notice" role="status">{notice}</p>{/if}

		{#if mode === 'add'}
			<div class="sdlg-field">
				<label for={ids.name} class="hk-field-label">Name</label>
				<input
					id={ids.name}
					class="hk-input sdlg-name-input"
					placeholder="API_KEY"
					autocomplete="off"
					autocapitalize="characters"
					spellcheck="false"
					data-bwignore
					data-1p-ignore
					data-lpignore="true"
					data-form-type="other"
					data-autofocus
					bind:value={typedName}
					bind:this={nameField}
					aria-invalid={nameError ? 'true' : undefined}
					aria-describedby={nameError
						? ids.nameError
						: nameSavedAs
							? ids.nameSaved
							: undefined}
					oninput={() => (nameError = undefined)}
				/>
				{#if nameError}
					<p id={ids.nameError} class="hk-field-error">{nameError}</p>
				{:else if nameSavedAs}
					<p id={ids.nameSaved} class="hk-field-help">
						Saved as <span class="hk-mono">{nameSavedAs}</span>
					</p>
				{/if}
			</div>
		{/if}

		<div class="sdlg-field">
			<div class="sdlg-value-head">
				<label for={ids.value} class="hk-field-label">Value</label>
				<span class="sdlg-tools">
					{#if canToggle}
						<button
							type="button"
							class="sdlg-tool"
							aria-pressed={shown}
							aria-controls={ids.value}
							onclick={() => (shown = !shown)}>{shown ? 'Hide' : 'Show'}</button
						>
					{/if}
					<label for={ids.file} class="hk-sr">Value from a file</label>
					<input
						id={ids.file}
						type="file"
						tabindex="-1"
						class="hk-sr"
						bind:this={fileInput}
						onchange={pickFile}
					/>
					{#if !file}
						<button type="button" class="sdlg-tool" onclick={() => fileInput?.click()}
							>Load from file</button
						>
					{/if}
				</span>
			</div>

			{#if file}
				<output id={ids.value} class="sdlg-file" aria-describedby={ids.status}>
					<span class="sdlg-file-name" data-testid={fileTestId}>{file.name}</span>
					<span class="sdlg-meta sdlg-file-size">{size(file.size)}</span>
					<button type="button" class="hk-btn-ghost hk-btn-sm sdlg-file-clear" onclick={clearFile}
						>Clear</button
					>
				</output>
			{:else if multiline}
				<textarea
					id={ids.value}
					class="hk-textarea sdlg-value sdlg-value--area"
					class:sdlg-value--masked={canMaskArea && !shown}
					rows="5"
					autocomplete="off"
					autocapitalize="off"
					spellcheck="false"
					data-bwignore
					data-1p-ignore
					data-lpignore="true"
					data-form-type="other"
					data-autofocus={mode === 'ask' ? '' : undefined}
					bind:value
					bind:this={valueField}
					onkeydown={onareakeydown}
					aria-invalid={valueError ? 'true' : undefined}
					aria-describedby={ids.status}
					aria-keyshortcuts="Control+Enter Meta+Enter"
					oninput={() => (valueError = undefined)}
				></textarea>
			{:else}
				<input
					id={ids.value}
					class="hk-input sdlg-value"
					type={shown ? 'text' : 'password'}
					placeholder="Paste the value"
					autocomplete="off"
					autocapitalize="off"
					spellcheck="false"
					data-bwignore
					data-1p-ignore
					data-lpignore="true"
					data-form-type="other"
					data-autofocus={mode === 'ask' ? '' : undefined}
					bind:value
					bind:this={valueField}
					{onpaste}
					aria-invalid={valueError ? 'true' : undefined}
					aria-describedby={ids.status}
					oninput={() => (valueError = undefined)}
				/>
			{/if}

			{#if valueError || (!file && sent !== '')}
				<p
					id={ids.status}
					class="sdlg-status"
					class:hk-field-error={!!valueError}
					aria-live="polite"
				>
					{#if valueError}{valueError}{:else}{size(bytes)}{lines > 1
							? `, ${lines} lines`
							: ''}{edges ? `, ${edges}` : ''}{/if}
				</p>
			{:else}
				<p id={ids.status} class="hk-sr" aria-live="polite"></p>
			{/if}

			{#if replaces}
				<p class="sdlg-replaces" data-testid="secret-replaces">{replaces}</p>
			{:else if mode === 'add' && !target}
				<p class="hk-field-help">
					You give this secret to every project, except one that sets its own secret of this name.
				</p>
			{/if}
		</div>
	</div>
</Dialog>

<style>
	.sdlg-name {
		font-family: var(--hk-font-mono);
		font-size: 1.0625rem;
		font-weight: 500;
		overflow-wrap: anywhere;
	}
	.sdlg-body {
		display: flex;
		flex-direction: column;
		gap: var(--hk-field-gap);
	}
	.sdlg-ask {
		padding-bottom: 1rem;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.sdlg-who {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.sdlg-agent {
		color: var(--hk-text);
		font-weight: 500;
	}
	.sdlg-reason {
		margin: 0.5rem 0 0;
		font-size: 0.875rem;
		line-height: 1.5;
		color: var(--hk-text-2);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.sdlg-link {
		display: inline-block;
		margin-top: 0.5rem;
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.sdlg-notice {
		margin: 0;
		font-size: 0.875rem;
		line-height: 1.5;
		color: var(--hk-text);
	}
	.sdlg-field {
		display: flex;
		flex-direction: column;
	}
	.sdlg-name-input {
		font-family: var(--hk-font-mono);
		text-transform: uppercase;
	}
	.sdlg-name-input::placeholder {
		text-transform: none;
	}
	.sdlg-value-head {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.75rem;
		margin-bottom: 0.375rem;
	}
	.sdlg-value-head .hk-field-label {
		margin: 0;
	}
	/* Two words that act on the field, 16px apart so a thumb takes one. */
	.sdlg-tools {
		display: inline-flex;
		align-items: center;
		gap: var(--hk-s4);
	}
	.sdlg-tool {
		position: relative;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		font-size: 0.8125rem;
		font-weight: 500;
		color: var(--hk-text-2);
		cursor: pointer;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.sdlg-tool:hover {
		color: var(--hk-text);
	}
	.sdlg-tool:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
		border-radius: var(--hk-radius-xs);
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.sdlg-tool::before {
			content: '';
			position: absolute;
			inset: -0.875rem -0.25rem;
		}
	}
	.sdlg-value {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	.sdlg-value--area {
		min-height: 7.5rem;
		resize: vertical;
		overflow-wrap: anywhere;
	}
	.sdlg-value--masked {
		-webkit-text-security: disc;
	}
	.sdlg-file {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		min-height: 2.375rem;
		padding: 0.25rem 0.25rem 0.25rem 0.75rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
	}
	.sdlg-file-name {
		min-width: 0;
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.sdlg-file-size {
		flex-shrink: 0;
		white-space: nowrap;
	}
	.sdlg-file-clear {
		margin-left: auto;
	}
	.sdlg-meta,
	.sdlg-status:not(.hk-field-error) {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.sdlg-status {
		margin: 0.375rem 0 0;
		line-height: 1.25rem;
	}
	.sdlg-replaces {
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-2);
	}
</style>
