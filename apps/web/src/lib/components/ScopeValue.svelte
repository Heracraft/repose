<!--
  Renders a connector grant scope cleanly:
  - Named presets (viewer, editor, full) stay mono identifiers.
  - Narrow scopes group products sharing (access, resource) and collapse past
    maxItems with an inline "+N more" / "Show less" button so tables and
    compact rows stay 1-2 lines while revealing every product on click.
-->
<script lang="ts">
	import { scopeSummary } from '$lib/connectorScope';

	let {
		scope,
		maxItems = 3,
		repo,
		mono = true,
		expandable = true
	}: {
		scope: string;
		maxItems?: number;
		/** Optional single repository name for named GitHub grants (e.g. "push on owner/repo"). */
		repo?: string;
		/** Render named presets in monospace. */
		mono?: boolean;
		/** Allow toggling full scope text when overflowCount > 0. */
		expandable?: boolean;
	} = $props();

	let expanded = $state(false);
	let info = $derived(scopeSummary(scope, maxItems));
	let display = $derived(
		info.named && repo ? `${info.summary} on ${repo}` : expanded ? info.full : info.summary
	);
</script>

<span class="scope-val" class:hk-mono={mono && info.named && !repo} data-testid="scope-value"
	>{display}{#if expandable && info.overflowCount > 0}{/* eslint-disable-line svelte/no-useless-mustaches -- a literal space here is trimmed */ ' '}<button
			type="button"
			class="scope-more"
			aria-expanded={expanded}
			data-testid="scope-more"
			onclick={() => (expanded = !expanded)}
			>{expanded ? 'Show less' : `+${info.overflowCount} more`}</button
		>{/if}</span
>

<style>
	.scope-val {
		overflow-wrap: anywhere;
	}
	.scope-more {
		appearance: none;
		background: none;
		border: 0;
		padding: 0;
		margin: 0;
		font: inherit;
		font-size: 0.75rem;
		font-weight: 500;
		color: var(--hk-accent);
		cursor: pointer;
		white-space: nowrap;
		border-radius: 3px;
	}
	.scope-more:hover {
		text-decoration: underline;
		text-underline-offset: 2px;
	}
	.scope-more:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 1px;
	}
</style>
