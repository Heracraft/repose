<!--
  The start screen's step while no agent on the machine is logged in: "Log in
  to" and one button per agent that has a login to run. The composer under it
  stays usable; login state can be wrong, so nothing here blocks a prompt.
-->
<script lang="ts">
	import { agentCliName, loginActionLabel } from '$lib/workspace/agentLogins';
	import type { AgentKind, AgentLogin } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';

	let {
		choices,
		onLogin
	}: {
		/** The installed agents that are not logged in and have a login to run. */
		choices: readonly AgentLogin[];
		onLogin: (agent: AgentKind) => void;
	} = $props();
</script>

{#if choices.length > 0}
	<div class="sls" role="group" aria-label="Log in to an agent" data-testid="start-login-step">
		<span class="sls-say">
			<span class="sls-dot" aria-hidden="true"></span>
			<span>Log in to</span>
		</span>
		<span class="sls-agents">
			{#each choices as entry (entry.agent)}
				{@const name = agentCliName(entry.agent, entry.label)}
				<button
					type="button"
					class="sls-btn ws-interactive"
					aria-label={loginActionLabel(name)}
					onclick={() => onLogin(entry.agent)}
				>
					<AgentBrandIcon kind={entry.agent} size={14} />
					<span>{name}</span>
				</button>
			{/each}
		</span>
	</div>
{/if}

<style>
	.sls {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px 10px;
		min-width: 0;
	}
	.sls-say {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
	}
	.sls-dot {
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
	}
	.sls-agents {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		min-width: 0;
	}
	.sls-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 7px;
		height: 30px;
		padding: 0 11px 0 9px;
		border: 1px solid var(--ws-approval-secondary-border);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-approval-secondary-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.sls-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-approval-secondary-bg-hover);
		}
	}
	@media (pointer: coarse) {
		.sls-btn::after {
			content: '';
			position: absolute;
			inset: -7px -3px;
		}
	}
</style>
