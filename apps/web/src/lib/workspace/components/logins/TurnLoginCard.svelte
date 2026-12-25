<!--
  A turn that failed because its agent is logged out: the login in the place
  of the CLI's raw error. Only the thread's last turn carries an action.
-->
<script lang="ts">
	import { loginActionLabel } from '$lib/workspace/agentLogins';
	import type { AgentKind } from '$lib/workspace/types';
	import TurnActionCard from '../canvas/TurnActionCard.svelte';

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
		loggedIn: boolean;
		inProgress?: boolean;
		last?: boolean;
		canRunAgain?: boolean;
		busy?: boolean;
		onLogin: () => void;
		onRunAgain: () => void;
	} = $props();
</script>

<TurnActionCard
	{agent}
	{last}
	attention={!loggedIn}
	testId="turn-login-card"
	state={loggedIn ? 'logged_in' : 'not_logged_in'}
	pastText={`You were not logged in to ${label}.`}
>
	{#snippet message()}
		<span>{loggedIn ? 'Logged in' : 'Not logged in'}</span>
	{/snippet}
	{#snippet actions()}
		{#if loggedIn}
			<button
				type="button"
				class="tac-btn ws-interactive"
				disabled={busy || !canRunAgain}
				aria-busy={busy ? 'true' : undefined}
				onclick={onRunAgain}>Rerun</button
			>
		{:else}
			<button
				type="button"
				class="tac-btn ws-interactive"
				aria-label={inProgress ? `Continue the ${label} login` : undefined}
				onclick={onLogin}>{inProgress ? 'Continue' : loginActionLabel(label)}</button
			>
		{/if}
	{/snippet}
</TurnActionCard>
