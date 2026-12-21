<!--
  "Agent logins" in the machine inspector's Overview: one row per installed
  agent that has a login to run here, with its state or its one action. The
  agents that take an API key are said once, under the rows, with a link to
  the project's secrets where there is a project. A machine whose daemon has
  no agent logins (an older base) draws nothing.
-->
<script lang="ts">
	import { agentCliName, agentLoginRowState, canLogIn, loginActionLabel } from '$lib/workspace/agentLogins';
	import type { AgentKind, AgentLogin } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';

	let {
		agents,
		secretsHref,
		onLogin,
		onOpenSecrets
	}: {
		agents: readonly AgentLogin[];
		/** The project's secrets page, where the machine has a project. */
		secretsHref?: string;
		onLogin: (agent: AgentKind) => void;
		/** Opens `secretsHref` where a plain link cannot (the desktop app). */
		onOpenSecrets?: (href: string) => void;
	} = $props();

	let rows = $derived(agents.filter(canLogIn));
	let keyed = $derived(agents.some((a) => a.installed && a.flow === 'secret'));
</script>

{#if rows.length > 0}
	<section class="alg-sec" aria-label="Agent logins">
		<h3 class="alg-title">Agent logins</h3>
		<ul class="alg-list">
			{#each rows as entry (entry.agent)}
				{@const state = agentLoginRowState(entry)}
				{@const name = agentCliName(entry.agent, entry.label)}
				<li class="alg-row" data-state={state}>
					<span class="alg-agent">
						<AgentBrandIcon kind={entry.agent} size={14} />
						<span class="alg-name">{name}</span>
					</span>

					{#if state === 'logged_in'}
						<span class="alg-state">Logged in</span>
					{:else}
						{#if state !== 'unknown'}
							<span class="alg-dot" role="img" aria-label="Not logged in"></span>
						{/if}
						<button
							type="button"
							class="alg-btn ws-interactive"
							aria-label={state === 'in_progress'
								? `Continue the ${name} login`
								: loginActionLabel(name)}
							onclick={() => onLogin(entry.agent)}
							>{state === 'in_progress' ? 'Continue' : 'Log in'}</button
						>
					{/if}
				</li>
			{/each}
		</ul>
		{#if keyed}
			<p class="alg-note" data-testid="agent-logins-keys">
				You can give other agents API keys in
				{#if secretsHref}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- the caller resolves the path -->
					<a
						class="alg-link"
						href={secretsHref}
						target="_blank"
						rel="noopener noreferrer"
						onclick={(e) => {
							if (!onOpenSecrets) return;
							e.preventDefault();
							onOpenSecrets(secretsHref);
						}}>secrets</a
					>.
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{:else}
					secrets.
				{/if}
			</p>
		{/if}
	</section>
{/if}

<style>
	.alg-sec {
		display: flex;
		flex-direction: column;
		gap: 6px;
		min-width: 0;
	}
	.alg-title {
		margin: 0;
		min-height: 22px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		line-height: 22px;
		color: var(--ws-ink-2);
	}
	.alg-list {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
		min-width: 0;
	}
	.alg-row {
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 7px 0;
		border-bottom: 1px solid var(--ws-hairline);
		min-width: 0;
	}
	.alg-row:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	.alg-agent {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		color: var(--ws-ink);
	}
	.alg-name {
		font-size: var(--ws-text-md);
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.alg-state {
		flex: none;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	/* Amber is the one mark for "needs you"; the action beside it says why. */
	.alg-dot {
		width: 6px;
		height: 6px;
		margin-right: -4px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
	}
	.alg-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 8px;
		margin-right: -8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
		transition: background-color var(--ws-dur-hover, 120ms) var(--ws-ease);
	}
	.alg-note {
		margin: 4px 0 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.alg-link {
		color: var(--ws-accent);
		text-decoration: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.alg-btn:hover {
			background: var(--ws-hover-canvas);
		}
		.alg-link:hover {
			text-decoration: underline;
		}
	}
	@media (pointer: coarse), (max-width: 767.98px) {
		.alg-btn::after {
			content: '';
			position: absolute;
			inset: -9px -4px;
		}
	}
</style>
