<!--
  The head a goal's right pane has: the shared InspectorHead with the diff's
  own actions (Unified | Split, Wrap, Refresh, Open full thread).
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
				class="ws-head-btn ws-interactive"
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
				class="ws-head-btn ws-interactive"
				disabled={refreshing}
				onclick={onRefresh}
				title="Refresh changes"
				aria-label="Refresh changes"
			>
				{#if refreshing}
					<WorkMark size={14} />
				{:else}
					<Icons name="refresh" size={14} />
				{/if}
			</button>
		{/if}
		{#if onOpenFull}
			<button
				type="button"
				class="ws-head-btn ws-interactive"
				onclick={onOpenFull}
				title="Open full thread"
				aria-label="Open full thread"
				data-testid="goal-head-open-full"
			>
				<Icons name="external" size={14} />
			</button>
		{/if}
	{/snippet}
</InspectorHead>
