<!--
  A turn that failed because its agent is logged out: the login in the place
  of the CLI's raw error. Only the thread's last turn carries an action: the
  login while logged out (Continue when one is already open), Rerun once
  logged in. An older turn keeps one quiet line with no box, so a thread with
  three failed tries shows one card. A login started from this card reruns
  the turn by itself when it finishes with the dialog open (AgentLoginDialog);
  the button here is for every other way the agent got logged in.
-->
<script lang="ts">
	import { loginActionLabel } from '$lib/workspace/agentLogins';
	import type { AgentKind } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';

	let {
		agent,
		label,
		loggedIn,
		inProgress = false,
		last = false,
		canRunAgain = false,
		busy = false,
		onLogin,
		onRunAgain
	}: {
		agent: AgentKind;
		label: string;
		/** The agent is logged in now. */
		loggedIn: boolean;
		/** A login for this agent is open on the machine: the action continues it. */
		inProgress?: boolean;
		/** This is the thread's last turn: it carries the action. */
		last?: boolean;
		/** Nothing is running, so the turn can run again. */
		canRunAgain?: boolean;
		busy?: boolean;
		onLogin: () => void;
		onRunAgain: () => void;
	} = $props();
</script>

{#if !last}
	<p class="tlc-past" data-testid="turn-login-card" data-state="past">
		<AgentBrandIcon kind={agent} size={14} />
		<span>You were not logged in to {label}.</span>
	</p>
{:else}
	<div class="tlc" data-state={loggedIn ? 'logged_in' : 'not_logged_in'} data-testid="turn-login-card">
		<span class="tlc-lead">
			<AgentBrandIcon kind={agent} size={15} />
			{#if loggedIn}
				<span class="tlc-say">Logged in</span>
			{:else}
				<span class="tlc-say">
					<span class="tlc-dot" aria-hidden="true"></span>
					<span>Not logged in</span>
				</span>
			{/if}
		</span>
		{#if loggedIn}
			<button
				type="button"
				class="tlc-btn ws-interactive"
				disabled={busy || !canRunAgain}
				aria-busy={busy ? 'true' : undefined}
				onclick={onRunAgain}>Rerun</button
			>
		{:else}
			<button
				type="button"
				class="tlc-btn ws-interactive"
				aria-label={inProgress ? `Continue the ${label} login` : undefined}
				onclick={onLogin}>{inProgress ? 'Continue' : loginActionLabel(label)}</button
			>
		{/if}
	</div>
{/if}

<style>
	.tlc {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px 12px;
		padding: 10px 12px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		min-width: 0;
	}
	.tlc-past {
		display: flex;
		align-items: center;
		gap: 8px;
		margin: 0;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-3);
	}
	.tlc-lead {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		color: var(--ws-ink);
	}
	.tlc-say {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-2);
	}
	.tlc-dot {
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
	}
	.tlc-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 11px;
		border: 1px solid var(--ws-approval-primary-border);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
		margin-left: auto;
	}
	.tlc-btn:disabled {
		opacity: 0.55;
		cursor: progress;
	}
	@media (hover: hover) and (pointer: fine) {
		.tlc-btn:hover:not(:disabled) {
			background: var(--ws-approval-primary-bg-hover);
		}
	}
	@media (pointer: coarse) {
		.tlc-btn::after {
			content: '';
			position: absolute;
			inset: -8px -4px;
		}
	}
</style>
