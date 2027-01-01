<script lang="ts" module>
	import type { IconName } from './Icons.svelte';

	export interface SegmentedOption<T extends string = string> {
		value: T;
		label: string;
		icon?: IconName;
		iconOnly?: boolean;
		badge?: number | string | null;
		/** The key that picks or does this option, as quiet text after the label. Hidden on touch. */
		keys?: string;
		title?: string;
		disabled?: boolean;
	}
</script>

<script lang="ts" generics="T extends string">
	/**
	 * Canonical Workspace segmented control.
	 *
	 * Visual height stays compact at every viewport width (26px for `xs`, 28px for `sm`,
	 * 32px for `md`); touch targets expand invisibly to 44px vertically via `::after`
	 * so mobile controls never inflate into oversized bricks.
	 */
	import { onMount } from 'svelte';
	import Icons from './Icons.svelte';

	interface Props {
		options: readonly SegmentedOption<T>[];
		value: T;
		ariaLabel: string;
		role?: 'tablist' | 'radiogroup' | 'group';
		size?: 'xs' | 'sm' | 'md';
		fullWidth?: boolean;
		equalWidth?: boolean;
		onchange?: (value: T) => void;
		class?: string;
	}

	let {
		options,
		value = $bindable(),
		ariaLabel,
		role = 'tablist',
		size = 'sm',
		fullWidth = false,
		equalWidth = false,
		onchange,
		class: klass = ''
	}: Props = $props();

	let ready = $state(false);
	let trackEl = $state<HTMLDivElement | null>(null);

	onMount(() => {
		ready = true;
	});

	const useGrid = $derived(fullWidth || equalWidth);
	const activeIndex = $derived(
		Math.max(
			0,
			options.findIndex((opt) => opt.value === value)
		)
	);
	const hasSelection = $derived(options.some((opt) => opt.value === value));

	function select(opt: SegmentedOption<T>): void {
		if (opt.disabled) return;
		if (opt.value !== value) {
			value = opt.value;
		}
		onchange?.(opt.value);
	}

	function handleKeydown(e: KeyboardEvent, idx: number): void {
		if (options.length <= 1) return;
		let delta = 0;
		if (e.key === 'ArrowRight' || e.key === 'ArrowDown') delta = 1;
		else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') delta = -1;
		else if (e.key === 'Home') {
			e.preventDefault();
			const first = options.findIndex((o) => !o.disabled);
			if (first >= 0) focusAndSelect(first);
			return;
		} else if (e.key === 'End') {
			e.preventDefault();
			for (let i = options.length - 1; i >= 0; i -= 1) {
				if (!options[i].disabled) {
					focusAndSelect(i);
					return;
				}
			}
			return;
		} else {
			return;
		}

		e.preventDefault();
		for (let step = 1; step <= options.length; step += 1) {
			const next = (idx + delta * step + options.length) % options.length;
			if (!options[next].disabled) {
				focusAndSelect(next);
				return;
			}
		}
	}

	function focusAndSelect(index: number): void {
		const opt = options[index];
		if (!opt) return;
		select(opt);
		const buttons = trackEl?.querySelectorAll<HTMLButtonElement>('button.ws-sc-btn');
		buttons?.[index]?.focus();
	}
</script>

<div
	bind:this={trackEl}
	class="ws-sc {klass}"
	class:is-xs={size === 'xs'}
	class:is-md={size === 'md'}
	class:is-grid={useGrid}
	class:is-full={fullWidth}
	class:is-ready={ready}
	{role}
	aria-label={ariaLabel}
	style:--ws-sc-n={Math.max(1, options.length)}
	style:--ws-sc-i={activeIndex}
>
	{#if useGrid && hasSelection}
		<span class="ws-sc-thumb" aria-hidden="true"></span>
	{/if}

	{#each options as opt, idx (opt.value)}
		{@const selected = opt.value === value}
		<button
			type="button"
			class="ws-sc-btn ws-interactive"
			class:is-selected={selected}
			class:is-icon-only={Boolean(opt.iconOnly && opt.icon)}
			role={role === 'tablist' ? 'tab' : role === 'radiogroup' ? 'radio' : undefined}
			aria-selected={role === 'tablist' ? selected : undefined}
			aria-checked={role === 'radiogroup' ? selected : undefined}
			aria-pressed={role === 'group' ? selected : undefined}
			aria-label={opt.iconOnly ? opt.label : undefined}
			tabindex={role === 'tablist' || role === 'radiogroup' ? (selected ? 0 : -1) : undefined}
			title={opt.title ?? (opt.iconOnly ? opt.label : undefined)}
			disabled={opt.disabled}
			onclick={() => select(opt)}
			onkeydown={(e) => handleKeydown(e, idx)}
		>
			{#if opt.icon}
				<Icons name={opt.icon} size={size === 'xs' ? 12 : 13} />
			{/if}
			{#if !opt.iconOnly}
				<span class="ws-sc-label">{opt.label}</span>
			{/if}
			{#if opt.keys}
				<span class="ws-sc-keys" aria-hidden="true">{opt.keys}</span>
			{/if}
			{#if opt.badge !== undefined && opt.badge !== null && opt.badge !== ''}
				<span class="ws-sc-badge ws-tabular">{opt.badge}</span>
			{/if}
		</button>
	{/each}
</div>

<style>
	/* Compact segmented control: 28px (sm) or 32px (md) visual height at EVERY viewport.
	   Touch targets expand invisibly to 44px via ::after on buttons; never inflate height. */
	.ws-sc {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 2px;
		height: 28px;
		max-width: 100%;
		padding: 2px;
		border-radius: 7px;
		background: var(--ws-seg-track-bg);
		box-shadow: inset 0 0 0 1px var(--ws-border-soft);
		box-sizing: border-box;
		overflow: visible;
		flex: none;
	}

	.ws-sc.is-xs {
		height: 26px;
		border-radius: 6px;
	}

	.ws-sc.is-md {
		height: 32px;
		border-radius: 8px;
	}

	.ws-sc.is-grid {
		display: inline-grid;
		grid-template-columns: repeat(var(--ws-sc-n, 2), minmax(0, 1fr));
		gap: 0;
	}

	.ws-sc.is-full {
		display: grid;
		width: 100%;
		flex: 1 1 auto;
		min-width: 0;
	}

	.ws-sc-thumb {
		position: absolute;
		top: 2px;
		bottom: 2px;
		left: 2px;
		width: calc((100% - 4px) / var(--ws-sc-n, 2));
		border-radius: 5px;
		background: var(--ws-seg-thumb-bg);
		box-shadow: var(--ws-seg-shadow);
		transform: translateX(calc(var(--ws-sc-i, 0) * 100%));
		pointer-events: none;
		z-index: 0;
	}

	.ws-sc.is-md .ws-sc-thumb {
		border-radius: 6px;
	}

	.ws-sc.is-ready .ws-sc-thumb {
		transition: transform 200ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}

	.ws-sc-btn {
		position: relative;
		z-index: 1;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		height: 100%;
		min-height: 0;
		min-width: 0;
		padding: 0 9px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
		cursor: pointer;
		user-select: none;
		-webkit-tap-highlight-color: transparent;
		transition:
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}

	.ws-sc.is-xs .ws-sc-btn {
		padding: 0 7px;
		border-radius: 4px;
		font-size: 11.5px;
	}

	.ws-sc.is-xs .ws-sc-btn.is-icon-only {
		padding: 0 6px;
	}

	.ws-sc .ws-sc-btn.is-icon-only {
		padding: 0 7px;
	}

	.ws-sc.is-md .ws-sc-btn {
		padding: 0 11px;
		border-radius: 6px;
		font-size: 12.5px;
	}

	.ws-sc.is-grid .ws-sc-btn {
		padding: 0 8px;
		width: 100%;
	}

	/* Invisible 44px vertical touch target without inflating visual control height */
	.ws-sc-btn::after {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		top: -10px;
		bottom: -10px;
	}

	.ws-sc.is-md .ws-sc-btn::after {
		top: -8px;
		bottom: -8px;
	}

	.ws-sc-btn:active:not(:disabled) {
		transform: scale(0.97);
	}

	.ws-sc-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.ws-sc-btn:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}

	.ws-sc-btn.is-selected {
		color: var(--ws-ink);
	}

	/* Non-grid (auto-width) active pill carries thumb surface directly */
	.ws-sc:not(.is-grid) .ws-sc-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		box-shadow: var(--ws-seg-shadow);
	}

	.ws-sc-label {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	/* A key after a label: smaller and quieter than the label, no box. A phone
	   has no keys, so it drops out there and the control keeps its width. */
	.ws-sc-keys {
		flex: none;
		color: var(--ws-ink-3);
		font-size: 10.5px;
		font-weight: 400;
		letter-spacing: 0.02em;
	}

	@media (max-width: 767.98px), (hover: none) {
		.ws-sc-keys {
			display: none;
		}
	}

	.ws-sc-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 15px;
		height: 15px;
		padding: 0 4px;
		border-radius: var(--ws-radius-pill);
		background: color-mix(in srgb, var(--ws-ink) 10%, transparent);
		color: var(--ws-ink-2);
		font-size: 10px;
		font-weight: 600;
		line-height: 1;
		flex: none;
	}

	.ws-sc-btn.is-selected .ws-sc-badge {
		background: color-mix(in srgb, var(--ws-ink) 12%, transparent);
		color: var(--ws-ink);
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-sc-btn:hover:not(:disabled):not(.is-selected) {
			color: var(--ws-ink);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.ws-sc.is-ready .ws-sc-thumb,
		.ws-sc-btn {
			transition: none;
		}
		.ws-sc-btn:active:not(:disabled) {
			transform: none;
		}
	}
</style>
