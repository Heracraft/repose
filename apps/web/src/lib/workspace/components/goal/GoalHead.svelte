<!--
  The 48px head every goal right pane has: delegates to the canonical
  InspectorHead, adding optional Unified | Split diff mode switcher, Wrap
  toggle, Refresh, and Open full thread controls.
-->
<script lang="ts">
	import InspectorHead from '../inspector/InspectorHead.svelte';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import WorkMark from '../shell/WorkMark.svelte';

	export type GoalDiffViewMode = 'unified' | 'split';

	const DIFF_OPTIONS: readonly SegmentedOption<GoalDiffViewMode>[] = [
		{ value: 'unified', label: 'Unified' },
		{ value: 'split', label: 'Split' }
	];

	let {
		title,
		diffMode,
		onDiffModeChange,
		wrapLines,
		onToggleWrap,
		fullWidth = false,
		refreshing = false,
		onRefresh,
		onOpenFull,
		onToggleFullWidth,
		onClose
	}: {
		title: string;
		diffMode?: GoalDiffViewMode;
		onDiffModeChange?: (mode: GoalDiffViewMode) => void;
		wrapLines?: boolean;
		onToggleWrap?: () => void;
		fullWidth?: boolean;
		refreshing?: boolean;
		onRefresh?: () => void;
		onOpenFull?: () => void;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
	} = $props();
</script>

<InspectorHead {title} {fullWidth} {onToggleFullWidth} {onClose}>
	{#snippet actions()}
		{#if diffMode && onDiffModeChange}
			<SegmentedControl
				options={DIFF_OPTIONS}
				value={diffMode}
				ariaLabel="Diff layout"
				size="sm"
				onchange={onDiffModeChange}
			/>
		{/if}
		{#if onToggleWrap}
			<button
				type="button"
				class="gh-icon ws-interactive"
				class:is-on={wrapLines}
				aria-pressed={wrapLines}
				onclick={onToggleWrap}
				title={wrapLines ? 'Disable line wrap' : 'Wrap long lines'}
				aria-label="Wrap lines"
				data-testid="goal-diff-wrap"
			>
				<Icons name="wrap-text" size={14} />
			</button>
		{/if}
		{#if onRefresh}
			<button
				type="button"
				class="gh-icon ws-interactive"
				disabled={refreshing}
				onclick={onRefresh}
				title="Refresh changes"
				aria-label="Refresh changes"
			>
				{#if refreshing}
					<WorkMark size={13} />
				{:else}
					<Icons name="refresh" size={13} />
				{/if}
			</button>
		{/if}
		{#if onOpenFull}
			<button
				type="button"
				class="gh-icon ws-interactive"
				onclick={onOpenFull}
				title="Open full thread"
				aria-label="Open full thread"
				data-testid="goal-head-open-full"
			>
				<Icons name="external" size={13} />
			</button>
		{/if}
	{/snippet}
</InspectorHead>

<style>
	.gh-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--ws-btn-icon-size, 32px);
		height: var(--ws-btn-icon-size, 32px);
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	.gh-icon:disabled {
		opacity: 0.5;
		cursor: default;
	}
	.gh-icon.is-on {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.gh-icon:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gh-icon:hover:not(:disabled):not(.is-on) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gh-icon.is-on:hover:not(:disabled) {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
	}
</style>
