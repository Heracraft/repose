<!--
  The 48px head every right pane has: delegates to the canonical InspectorHead.
-->
<script lang="ts">
	import InspectorHead from '../inspector/InspectorHead.svelte';

	let {
		title,
		fullWidth = false,
		onToggleFullWidth,
		onClose
	}: {
		title: string;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
	} = $props();
</script>

<InspectorHead {title} {fullWidth} {onToggleFullWidth} {onClose} />
