<!--
  The login dialog's face: one agent, one attempt, drawn from what the daemon
  last said (agentLogins.ts holds the rules). AgentLoginDialog.svelte feeds it
  from the machine; /design/agent-login feeds it samples.

  The code field is this component's own state and nothing else's: it goes
  out once, through onsubmitcode, and is cleared in the same tick. The
  sign-in URL is opened and copied, never drawn.

  Two ways out. Cancel ends the attempt. The close button, Esc and a press
  on the backdrop only close the dialog: the person may be holding a code
  from the sign-in page, and the attempt it belongs to stays live for the
  agent's row to continue. A backdrop press does nothing while the field
  holds text.

  After a code is sent the form stays, disabled, for a moment: a code the
  CLI turns down at once (a cut-off paste) comes back to the same form with
  its line, and the dialog never flips to "checking" and back.
-->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import CopyButton from '$lib/hk/CopyButton.svelte';
	import {
		agentCliName,
		agentLoginView,
		attemptFailure,
		codeProblem,
		isValidLoginCode,
		cleanLoginCode,
		loginActionLabel,
		loginTrustLine,
		requestFailure,
		timeLeftLabel
	} from '$lib/workspace/agentLogins';
	import type { AgentLogin } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import Icons from '../shell/Icons.svelte';

	/** How long the form stays after a code is sent, before "checking" takes over. */
	const HOLD_MS = 1_200;

	let {
		open,
		entry,
		label,
		pending = false,
		busy = false,
		requestError,
		now,
		onopenpage,
		onsubmitcode,
		onretry,
		oncancel,
		onclose
	}: {
		open: boolean;
		/** The agent with its attempt, sign-in URL and device code included. */
		entry: AgentLogin | undefined;
		/** The agent's name before `entry` has loaded. */
		label: string;
		/** The start request is in flight. */
		pending?: boolean;
		/** The code is on its way to the CLI. */
		busy?: boolean;
		/** The `code` of a request that failed ('' for no answer at all). */
		requestError?: string;
		now: number;
		onopenpage: (url: string) => void;
		onsubmitcode: (code: string) => void;
		onretry: () => void;
		/** Cancel pressed: end the attempt and close. */
		oncancel: () => void;
		/** Close asked for: the attempt, when one is live, stays live. */
		onclose: () => void;
	} = $props();

	const uid = $props.id();
	const codeId = `${uid}-code`;

	let code = $state('');
	let codeEl = $state<HTMLInputElement | undefined>(undefined);
	let opened = $state(false);
	let holding = $state(false);
	let holdTimer: ReturnType<typeof setTimeout> | undefined;

	let name = $derived(agentCliName(entry?.agent, entry?.label ?? label));
	let reported = $derived(agentLoginView(entry, pending));
	// The form holds through the first moment of "checking".
	let view = $derived(reported === 'checking' && holding ? 'paste_code' : reported);
	let sending = $derived(busy || (holding && reported === 'checking'));
	let attempt = $derived(entry?.attempt ?? undefined);
	let refused = $derived(
		requestError === undefined ? undefined : requestFailure(requestError, name, entry?.agent)
	);
	let failure = $derived(
		refused ??
			(view === 'failed' ? attemptFailure(attempt?.error_code, name, entry?.agent) : undefined)
	);
	let timeLeft = $derived(
		!refused && (view === 'paste_code' || view === 'device_code')
			? timeLeftLabel(attempt?.expires_at, now)
			: ''
	);
	let canPaste = $derived(
		typeof navigator !== 'undefined' && typeof navigator.clipboard?.readText === 'function'
	);
	let codeReady = $derived(isValidLoginCode(code));
	let codeSay = $derived(view === 'paste_code' ? codeProblem(attempt?.last_error) : '');
	/** What we do in this login, said once under the title; the controls carry the steps. */
	let say = $derived(
		!refused && (view === 'paste_code' || view === 'device_code')
			? loginTrustLine(name)
			: undefined
	);

	// A new attempt never inherits the last one's code or its "opened" mark.
	let attemptId = $derived(attempt?.id);
	$effect(() => {
		void attemptId;
		code = '';
		opened = false;
	});

	// Back from the sign-in page: the field is ready for the paste.
	$effect(() => {
		if (!open || view !== 'paste_code') return;
		const onVisible = () => {
			if (document.visibilityState === 'visible' && opened) codeEl?.focus();
		};
		document.addEventListener('visibilitychange', onVisible);
		window.addEventListener('focus', onVisible);
		return () => {
			document.removeEventListener('visibilitychange', onVisible);
			window.removeEventListener('focus', onVisible);
		};
	});

	$effect(() => () => clearTimeout(holdTimer));

	function openPage() {
		if (!attempt?.url) return;
		opened = true;
		onopenpage(attempt.url);
	}

	/** Device code: the code is on the clipboard before the sign-in page takes the screen. */
	function copyAndOpen() {
		if (!attempt?.url) return;
		const text = attempt.device_code ?? '';
		if (text) void navigator.clipboard?.writeText(text).catch(() => {});
		openPage();
	}

	async function paste() {
		try {
			const text = await navigator.clipboard.readText();
			if (text) code = cleanLoginCode(text);
		} catch {
			// The browser refused the read: the field takes the system's own paste.
		}
		codeEl?.focus();
	}

	function submit() {
		if (!codeReady || sending) return;
		const value = cleanLoginCode(code);
		code = '';
		holding = true;
		clearTimeout(holdTimer);
		holdTimer = setTimeout(() => (holding = false), HOLD_MS);
		onsubmitcode(value);
	}
</script>

<Dialog
	{open}
	title={loginActionLabel(name)}
	description={say}
	size="sm"
	phone="card"
	backdropCloses={!code}
	testid="agent-login-dialog"
	onsubmit={view === 'paste_code' && !refused ? submit : undefined}
	{onclose}
>
	{#snippet icon()}
		<AgentBrandIcon kind={entry?.agent ?? label} size={20} />
	{/snippet}

	<!-- Focus lands on the view, not on the close button: opening should not
	     ring a control the person did not reach for. -->
	<div
		class="al"
		data-view={refused ? 'refused' : view}
		aria-live="polite"
		tabindex="-1"
		data-autofocus
	>
		{#if failure}
			<p class="al-line al-line--err" role="alert">
				<Icons name="alert" size={15} />
				<span>
					{failure.say}
					{#if failure.run}
						{failure.retry ? 'Or run' : 'Run'} <code class="al-run">{failure.run}</code> in a terminal.
					{/if}
				</span>
			</p>
		{:else if view === 'starting'}
			<p class="al-line">
				<span class="ws-arc-spinner" aria-hidden="true"></span>
				<span>Getting the sign-in page…</span>
			</p>
		{:else if view === 'paste_code'}
			<div class="al-open">
				<button
					type="button"
					class={code ? 'hk-btn-secondary' : 'hk-btn'}
					data-testid="agent-login-open"
					disabled={sending}
					onclick={openPage}
				>
					<span>Open sign-in page</span>
					<Icons name="external" size={13} />
				</button>
				<CopyButton
					text={() => attempt?.url ?? ''}
					label="Copy link"
					size="btn"
					ariaLabel="Copy link to the sign-in page"
				/>
			</div>
			<div class="al-field">
				<label class="hk-field-label" for={codeId}>Code from the sign-in page</label>
				<div class="al-code-row">
					<input
						id={codeId}
						bind:this={codeEl}
						bind:value={code}
						type="text"
						class="hk-input al-code"
						name="agent-login-code"
						autocomplete="off"
						autocapitalize="off"
						autocorrect="off"
						spellcheck="false"
						enterkeyhint="go"
						data-bwignore
						data-1p-ignore
						data-lpignore="true"
						data-form-type="other"
						aria-invalid={codeSay ? 'true' : undefined}
						aria-describedby={codeSay ? `${codeId}-say` : undefined}
						disabled={sending}
					/>
					{#if canPaste}
						<button type="button" class="hk-btn-secondary" disabled={sending} onclick={paste}
							>Paste</button
						>
					{/if}
				</div>
				{#if codeSay}
					<p id="{codeId}-say" class="al-code-say" role="alert">{codeSay}</p>
				{/if}
			</div>
		{:else if view === 'device_code'}
			<div class="al-device">
				<output class="al-device-code" data-testid="agent-login-device-code"
					>{attempt?.device_code ?? ''}</output
				>
				<CopyButton text={() => attempt?.device_code ?? ''} ariaLabel="Copy the code" />
			</div>
			<button
				type="button"
				class="{opened ? 'hk-btn-secondary' : 'hk-btn'} al-wide"
				data-testid="agent-login-open"
				onclick={copyAndOpen}>Copy code and open sign-in page</button
			>
			{#if opened}
				<p class="al-hint al-wait" data-testid="agent-login-waiting">
					<span class="ws-arc-spinner" aria-hidden="true"></span>
					<span>We are waiting for you to sign in there</span>
				</p>
			{/if}
			<p class="al-hint">We got this code from {name} when you pressed Log in.</p>
		{:else if view === 'checking'}
			<p class="al-line">
				<span class="ws-arc-spinner" aria-hidden="true"></span>
				<span>Checking the login…</span>
			</p>
		{:else if view === 'done'}
			<p class="al-line al-line--ok">
				<Icons name="check" size={15} />
				<span>Logged in</span>
			</p>
		{:else if view === 'expired'}
			<p class="al-line al-line--err" role="alert">
				<Icons name="alert" size={15} />
				<span>You ran out of time on this login.</span>
			</p>
		{/if}
	</div>

	{#snippet footerStart()}
		{#if timeLeft}<span class="ws-tabular">{timeLeft}</span>{/if}
	{/snippet}

	{#snippet footer()}
		{#if failure || view === 'expired'}
			<button type="button" class="hk-btn-ghost" onclick={onclose}>Close</button>
			{#if view === 'expired' || failure?.retry}
				<button type="button" class="hk-btn" data-testid="agent-login-retry" onclick={onretry}
					>Try again</button
				>
			{/if}
		{:else if view === 'paste_code'}
			<button type="button" class="hk-btn-ghost" data-testid="agent-login-cancel" onclick={oncancel}
				>Cancel</button
			>
			<button
				type="submit"
				class="hk-btn"
				disabled={!codeReady && !sending}
				aria-disabled={sending ? 'true' : undefined}
				aria-busy={sending ? 'true' : undefined}
				data-testid="agent-login-submit">Log in</button
			>
		{:else if view === 'done'}
			<button type="button" class="hk-btn" data-testid="agent-login-done" onclick={onclose}
				>Done</button
			>
		{:else}
			<button type="button" class="hk-btn-ghost" data-testid="agent-login-cancel" onclick={oncancel}
				>Cancel</button
			>
		{/if}
	{/snippet}
</Dialog>

<style>
	.al {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s4);
		outline: none;
	}
	.al-hint {
		margin: calc(-1 * var(--hk-s2)) 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-align: center;
	}
	.al-wide {
		width: 100%;
	}
	/* After the button: the dialog is waiting on the sign-in page, and says so. */
	.al-wait {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: var(--hk-s2);
		color: var(--hk-text-2);
	}
	.al-wait + .al-hint {
		margin-top: calc(-1 * var(--hk-s3));
	}
	.al-run {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		white-space: nowrap;
	}
	.al-line {
		display: flex;
		align-items: flex-start;
		gap: var(--hk-s2);
		margin: 0;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text);
	}
	/* A mark as tall as the line's first row, so it centres on the text. */
	.al-line > :global(:first-child) {
		flex: none;
		margin-top: 0.25rem;
	}
	.al-line--err > :global(svg) {
		color: var(--hk-err);
	}
	.al-line--ok > :global(svg) {
		color: var(--hk-text-2);
	}
	.al-open {
		display: flex;
		flex-wrap: wrap;
		gap: var(--hk-s2);
	}
	/* Two equal halves; a label too long for its half takes the room it needs. */
	.al-open :global(.hk-btn),
	.al-open :global(.hk-btn-secondary) {
		flex: 1 1 0;
		min-width: max-content;
		gap: 0.375rem;
	}
	.al-code-row {
		display: flex;
		gap: var(--hk-s2);
	}
	.al-code {
		flex: 1;
		min-width: 0;
		font-family: var(--hk-font-mono);
	}
	.al-code-say {
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-err);
	}
	.al-device {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: var(--hk-s2);
		padding: var(--hk-s4) var(--hk-s3);
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
	}
	.al-device-code {
		font-family: var(--hk-font-mono);
		font-size: 1.5rem;
		font-weight: 500;
		line-height: 2rem;
		letter-spacing: 0.08em;
		color: var(--hk-text);
		user-select: all;
	}
</style>
