<!--
  Canonical Workspace toggle switch (`role="switch"`).
  Replaces per-section `.mi-switch`, `.mcp-switch`, and `.mp-switch-btn` copies
  and provides an invisible 44px touch target on coarse pointers.
-->
<script lang="ts">
	let {
		checked = false,
		disabled = false,
		ariaLabel,
		title,
		testId,
		onchange,
		class: klass = ''
	}: {
		checked: boolean;
		disabled?: boolean;
		ariaLabel: string;
		title?: string;
		testId?: string;
		onchange?: (next: boolean) => void;
		class?: string;
	} = $props();
</script>

<button
	type="button"
	role="switch"
	class="ws-toggle-btn ws-interactive {klass}"
	aria-checked={checked}
	aria-label={ariaLabel}
	{title}
	data-testid={testId}
	{disabled}
	onclick={() => onchange?.(!checked)}
>
	<span class="ws-switch" class:is-on={checked} aria-hidden="true">
		<span class="ws-switch-thumb"></span>
	</span>
</button>

<style>
	.ws-toggle-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-pill);
		background: transparent;
		cursor: pointer;
		flex: none;
	}

	.ws-toggle-btn::after {
		content: '';
		position: absolute;
		inset: -13px -7px;
	}

	.ws-toggle-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.ws-toggle-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
</style>
