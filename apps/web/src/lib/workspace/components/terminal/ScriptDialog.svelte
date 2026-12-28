<!-- Adds or edits a saved script. The daemon checks it, and its answer shows here. -->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import { holdsSecret } from '$lib/workspace/secretHint';
	import Icons from '../shell/Icons.svelte';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { formatScriptHotkey, restoreOverlayFocus } from '$lib/workspace/shortcuts';
	import { sentence, terminalPanel, type ScriptDraft } from '$lib/workspace/terminalPanel.svelte';

	const DIGITS = ['1', '2', '3', '4', '5', '6', '7', '8', '9'];

	const draft = $derived(terminalPanel.draft);
	const editing = $derived(Boolean(draft?.id));

	let name = $state('');
	let command = $state('');
	let cwd = $state('');
	let hotkey = $state('');
	let port = $state('');
	let busy = $state(false);
	let error = $state('');

	$effect(() => {
		const d = draft;
		if (!d) return;
		name = d.name;
		command = d.command;
		cwd = d.cwd ?? '';
		hotkey = d.hotkey ?? '';
		port = d.preview_port ? String(d.preview_port) : '';
		error = '';
	});

	const secret = $derived(holdsSecret(command));

	function takenBy(digit: string): string | undefined {
		return terminalPanel.scripts.find((s) => s.hotkey === digit && s.id !== draft?.id)?.name;
	}

	function shut(): void {
		terminalPanel.draft = null;
		// What opened the form can be gone, as the list of shortcuts is.
		requestAnimationFrame(() => {
			if (document.activeElement === document.body) restoreOverlayFocus(null);
		});
	}

	function close(): void {
		if (!busy) shut();
	}

	async function finish(work: () => Promise<void>): Promise<void> {
		busy = true;
		error = '';
		try {
			await work();
			shut();
		} catch (err) {
			error = `${sentence(formatWorkspaceError(err, 'The script was not saved'))}.`;
		} finally {
			busy = false;
		}
	}

	function save(): void {
		const number = port.trim().replace(/^:/, '');
		if (number && !/^\d{1,5}$/.test(number)) {
			error = 'Enter the port as a number.';
			return;
		}
		const out: ScriptDraft = {
			id: draft?.id,
			name: name.trim(),
			command: command.trim(),
			cwd: cwd.trim() || undefined,
			hotkey: hotkey || undefined,
			preview_port: number ? Number(number) : undefined
		};
		void finish(() => terminalPanel.saveScript(out));
	}
</script>

<Dialog
	open={draft !== null}
	title={editing ? 'Edit script' : 'Add a script'}
	size="md"
	onsubmit={save}
	submitLabel={editing ? 'Save' : 'Add'}
	{busy}
	busyLabel="Saving…"
	submitDisabled={!name.trim() || !command.trim()}
	backdropCloses={false}
	footerStart={editing ? remove : undefined}
	testid="script-dialog"
	onclose={close}
>
	<div class="hk-fields sd">
		<div>
			<label for="sd-name" class="hk-field-label">Name</label>
			<input
				id="sd-name"
				class="hk-input"
				bind:value={name}
				maxlength="32"
				placeholder="dev"
				autocomplete="off"
				spellcheck="false"
				data-1p-ignore
				data-autofocus
			/>
		</div>
		<div>
			<label for="sd-command" class="hk-field-label">Command</label>
			<input
				id="sd-command"
				class="hk-input sd-mono"
				bind:value={command}
				maxlength="1000"
				placeholder="npm run dev"
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
				aria-describedby={secret ? 'sd-secret' : undefined}
			/>
			{#if secret}
				<p id="sd-secret" class="sd-warn" role="status">
					<Icons name="alert" size={14} />
					<span>
						You save this command as plain text. Store the value as a secret and write its $NAME
						here.
					</span>
				</p>
			{/if}
		</div>
		<div>
			<label for="sd-cwd" class="hk-field-label">Folder (optional)</label>
			<input
				id="sd-cwd"
				class="hk-input sd-mono"
				bind:value={cwd}
				placeholder="server"
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
			/>
		</div>
		<div class="sd-two">
			<div>
				<label for="sd-key" class="hk-field-label">Shortcut</label>
				<select id="sd-key" class="hk-select" bind:value={hotkey}>
					<option value="">None</option>
					{#each DIGITS as digit (digit)}
						{@const owner = takenBy(digit)}
						<option value={digit} disabled={Boolean(owner)}>
							{formatScriptHotkey(digit)}{owner ? ` (${owner})` : ''}
						</option>
					{/each}
				</select>
			</div>
			<div>
				<label for="sd-port" class="hk-field-label">Preview port (optional)</label>
				<input
					id="sd-port"
					class="hk-input"
					bind:value={port}
					inputmode="numeric"
					maxlength="6"
					placeholder="Found when it starts"
					autocomplete="off"
				/>
			</div>
		</div>
		{#if error}<p class="hk-field-error" role="alert">{error}</p>{/if}
	</div>
</Dialog>

{#snippet remove()}
	<button
		type="button"
		class="hk-btn-text-danger"
		disabled={busy}
		onclick={() => {
			const id = draft?.id;
			if (id) void finish(() => terminalPanel.deleteScript(id));
		}}
	>
		Delete
	</button>
{/snippet}

<style>
	.sd {
		display: grid;
		gap: 16px;
	}

	.sd-mono {
		font-family: var(--hk-font-mono);
	}

	.sd-warn {
		display: flex;
		align-items: flex-start;
		gap: 6px;
		margin: 8px 0 0;
		color: var(--ws-status-approval);
		font-size: 0.8125rem;
		line-height: 1.25rem;
	}

	.sd-warn :global(.ws-icon) {
		flex: none;
		margin-top: 3px;
	}

	.sd-two {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 12px;
	}
</style>
