<!--
  A confirmation: the small Dialog with no close button and no fields, for
  an action you cannot take back or that costs something (Delete, Revoke,
  Remove, Rotate, Stop with its snapshot choice). One look with every form
  (system.md "Dialog"); on a phone it stays a centred card.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import Dialog from './Dialog.svelte';

	let {
		open = $bindable(false),
		title,
		description,
		confirmLabel,
		cancelLabel = 'Cancel',
		tone = 'danger',
		busy = false,
		busyLabel,
		disabled = false,
		testid,
		onconfirm,
		onclose,
		children
	}: {
		open: boolean;
		/** The question, naming its object: "Delete DEEPSEEK_API_KEY?". */
		title: string;
		/** What follows from it, in one sentence. */
		description?: string;
		/** The verb alone: "Delete", "Revoke". */
		confirmLabel: string;
		cancelLabel?: string;
		/** 'danger' (default, the filled red button) or 'primary' (ink). */
		tone?: 'danger' | 'primary';
		busy?: boolean;
		busyLabel?: string;
		disabled?: boolean;
		testid?: string;
		onconfirm: () => void;
		onclose: () => void;
		/** A choice that goes with the action (Stop's snapshot checkbox, ConfirmType). */
		children?: Snippet;
	} = $props();
</script>

<Dialog
	{open}
	{title}
	{description}
	size="sm"
	phone="card"
	closeButton={false}
	autofocus={false}
	submitLabel={confirmLabel}
	{cancelLabel}
	{tone}
	{busy}
	{busyLabel}
	submitDisabled={disabled}
	{testid}
	{onconfirm}
	{onclose}
	{children}
/>
