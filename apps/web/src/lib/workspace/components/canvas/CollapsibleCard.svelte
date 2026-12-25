<!--
  Canonical elevated headered card for Workspace chat and inspector surfaces.
  Supports both collapsible accordions and always-open headered cards.
  Header uses `--ws-card-head-bg` so in dark mode the header always steps UP
  lighter than the `--ws-elevated-bg` body (DECISIONS I-2623).
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		open = $bindable(true),
		collapsible = true,
		ariaLabel,
		testId,
		headTestId,
		chevronPosition = 'end',
		chevronSize = 12,
		class: klass = '',
		header,
		headerTrail,
		children
	}: {
		open?: boolean;
		collapsible?: boolean;
		ariaLabel?: string;
		testId?: string;
		headTestId?: string;
		chevronPosition?: 'start' | 'end';
		chevronSize?: number;
		class?: string;
		header: Snippet;
		headerTrail?: Snippet;
		children?: Snippet;
	} = $props();

	const bodyId = $props.id();
	const expanded = $derived(collapsible ? open : true);
</script>

<div class="ws-cc {klass}" class:is-open={expanded} aria-label={ariaLabel} data-testid={testId}>
	{#if collapsible && !headerTrail}
		<button
			type="button"
			class="ws-cc-head ws-cc-head--btn ws-interactive"
			class:has-body={expanded && Boolean(children)}
			aria-expanded={open}
			aria-controls={bodyId}
			data-testid={headTestId}
			onclick={() => {
				open = !open;
			}}
		>
			{#if chevronPosition === 'start'}
				<span class="ws-cc-chev" class:is-open={open} aria-hidden="true">
					<Icons name="chevron-right" size={chevronSize} />
				</span>
			{/if}
			<span class="ws-cc-head-main">{@render header()}</span>
			{#if chevronPosition === 'end'}
				<span class="ws-cc-chev" class:is-open={open} aria-hidden="true">
					<Icons name="chevron-right" size={chevronSize} />
				</span>
			{/if}
		</button>
	{:else if collapsible}
		<div class="ws-cc-head ws-cc-head--split" class:has-body={expanded && Boolean(children)}>
			<button
				type="button"
				class="ws-cc-toggle-part ws-interactive"
				aria-expanded={open}
				aria-controls={bodyId}
				data-testid={headTestId}
				onclick={() => {
					open = !open;
				}}
			>
				{#if chevronPosition === 'start'}
					<span class="ws-cc-chev" class:is-open={open} aria-hidden="true">
						<Icons name="chevron-right" size={chevronSize} />
					</span>
				{/if}
				<span class="ws-cc-head-main">{@render header()}</span>
				{#if chevronPosition === 'end'}
					<span class="ws-cc-chev" class:is-open={open} aria-hidden="true">
						<Icons name="chevron-right" size={chevronSize} />
					</span>
				{/if}
			</button>
			<div class="ws-cc-trail">{@render headerTrail!()}</div>
		</div>
	{:else}
		<div class="ws-cc-head" class:has-body={Boolean(children)} data-testid={headTestId}>
			<div class="ws-cc-head-main">{@render header()}</div>
			{#if headerTrail}
				<div class="ws-cc-trail">{@render headerTrail()}</div>
			{/if}
		</div>
	{/if}

	{#if expanded && children}
		<div id={bodyId} class="ws-cc-body">
			{@render children()}
		</div>
	{/if}
</div>

<style>
	.ws-cc {
		display: flex;
		flex-direction: column;
		min-width: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}

	.ws-cc-head {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 32px;
		padding: 6px 12px;
		background: var(--ws-card-head-bg);
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
		box-sizing: border-box;
	}

	.ws-cc-head.has-body {
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ws-cc-head--btn {
		width: 100%;
		border: 0;
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		text-align: left;
		cursor: pointer;
	}

	.ws-cc-head--split {
		padding: 0 8px 0 0;
	}

	.ws-cc-toggle-part {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 32px;
		padding: 6px 8px 6px 12px;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}

	.ws-cc-head-main {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ws-cc-trail {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.ws-cc-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		color: var(--ws-ink-3);
		transition: transform 140ms var(--ws-ease-out);
	}

	.ws-cc-chev.is-open {
		transform: rotate(90deg);
	}

	.ws-cc-head--btn:focus-visible,
	.ws-cc-toggle-part:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 2px var(--ws-accent);
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-cc-head--btn:hover {
			background: var(--ws-card-head-hover-bg);
			color: var(--ws-ink);
		}
		.ws-cc-toggle-part:hover {
			background: var(--ws-card-head-hover-bg);
			color: var(--ws-ink);
		}
		.ws-cc-head--btn:hover .ws-cc-chev,
		.ws-cc-toggle-part:hover .ws-cc-chev {
			color: var(--ws-ink-2);
		}
	}

	@media (pointer: coarse) {
		.ws-cc-head--btn::after,
		.ws-cc-toggle-part::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}
	}

	.ws-cc-body {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	@media (prefers-reduced-motion: reduce) {
		.ws-cc-chev {
			transition: none;
		}
	}
</style>
