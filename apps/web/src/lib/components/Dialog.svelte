<!--
  The one overlay for a form or a confirmation (round 3; owner: "dialogs,
  not sheets"). docs/design/dashboard-council/system.md "Dialog" is the
  contract; ConfirmDialog is this component with no fields.

  - From 640px: centred, as wide as its size says (sm 400, md 480, lg 600),
    as tall as its content up to the window less 64px (720px at most), 8px
    corners, the title and a close button over the fields, the actions in a
    footer on a hairline. A long body scrolls between head and footer.
  - Below 640px a form fills the screen like a page (phone="page"): a title
    bar with the close button, the fields from the top so the keyboard
    never covers them, the actions under the last field. A confirmation
    stays a centred card (phone="card").

  A native <dialog> opened with showModal(): it paints in the top layer, the
  page behind is inert (the focus trap), Escape asks to close, and
  role="dialog" comes with it. A press that starts and ends on the backdrop
  closes; a drag that starts inside does not. Focus goes to [data-autofocus]
  or the first field on open and back to the opener on close.
-->
<script lang="ts">
	import { tick, type Snippet } from 'svelte';

	let {
		open = $bindable(false),
		title,
		description,
		size = 'md',
		phone = 'page',
		icon,
		titleContent,
		onsubmit,
		onconfirm,
		submitLabel,
		cancelLabel = 'Cancel',
		tone = 'primary',
		busy = false,
		busyLabel,
		submitDisabled = false,
		submitTestId,
		footer,
		footerStart,
		closeButton = true,
		backdropCloses = true,
		autofocus = true,
		testid,
		describedBy,
		onclose,
		children
	}: {
		open: boolean;
		/** The heading and the dialog's accessible name: the action and its object ("Add a secret"). */
		title: string;
		/** One sentence under the title: what follows from the action. Leave it out when the title says it. */
		description?: string;
		/** sm 400px (a confirmation, one field), md 480px (two to four fields), lg 600px (a long form, choices side by side). */
		size?: 'sm' | 'md' | 'lg';
		/** Below 640px: 'page' fills the screen (every form), 'card' stays centred (a confirmation with no field). */
		phone?: 'page' | 'card';
		/** A 20px mark left of the title (a provider's icon). */
		icon?: Snippet;
		/** The title's markup when it is not plain text (a secret's name in mono with <wbr>). */
		titleContent?: Snippet;
		/** Wraps the dialog in a <form>; Enter in a field and the primary button both call it. */
		onsubmit?: (e: SubmitEvent) => void;
		/** The primary button's click when the dialog is not a form (a confirmation). */
		onconfirm?: () => void;
		/** Draws the footer: Cancel and this primary. */
		submitLabel?: string;
		cancelLabel?: string;
		/** 'danger' fills the primary red: an action you cannot undo. */
		tone?: 'primary' | 'danger';
		/** In flight: the primary keeps focus (aria-disabled) and shows busyLabel. */
		busy?: boolean;
		busyLabel?: string;
		/** A true disabled primary (nothing to save, a typed name that does not match yet). */
		submitDisabled?: boolean;
		submitTestId?: string;
		/** Replaces the footer's Cancel and primary. */
		footer?: Snippet;
		/** The footer's left end: one quiet link or a second, lesser action. */
		footerStart?: Snippet;
		/** The close button in the head. A confirmation drops it: Cancel is the way out. */
		closeButton?: boolean;
		/** A press on the backdrop closes. False while a field holds what a stray press must not lose. */
		backdropCloses?: boolean;
		/** Focus [data-autofocus] or the first field on open. */
		autofocus?: boolean;
		testid?: string;
		describedBy?: string;
		onclose: () => void;
		children?: Snippet;
	} = $props();

	const uid = $props.id();
	const titleId = `${uid}-title`;
	const descId = `${uid}-desc`;

	let dialog = $state<HTMLDialogElement | undefined>(undefined);
	let scroller = $state<HTMLElement | undefined>(undefined);
	let opener: HTMLElement | null = null;
	let pressedBackdrop = false;

	$effect(() => {
		if (!dialog) return;
		if (open && !dialog.open) {
			opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
			dialog.showModal();
			if (autofocus) {
				void tick().then(() => {
					if (!dialog?.open || !scroller) return;
					const target =
						scroller.querySelector<HTMLElement>('[data-autofocus]') ??
						scroller.querySelector<HTMLElement>(
							'input:not([type="hidden"]):not([type="file"]):not(:disabled), textarea:not(:disabled), select:not(:disabled)'
						);
					target?.focus();
				});
			}
		} else if (!open && dialog.open) {
			const prev = opener;
			opener = null;
			dialog.close();
			if (
				prev?.isConnected &&
				(!document.activeElement || document.activeElement === document.body)
			) {
				prev.focus({ preventScroll: true });
			}
		}
	});

	function handleSubmit(e: SubmitEvent) {
		e.preventDefault();
		if (busy || submitDisabled) return;
		onsubmit?.(e);
	}

	function handleCancel(e: Event) {
		e.preventDefault();
		onclose();
	}

	/** A press on the backdrop: the event lands on the <dialog> itself, outside
	    its box. A phone's full-screen dialog has no backdrop to press, and its
	    own blank space under a short form is inside the box. */
	function onBackdrop(e: MouseEvent): boolean {
		if (!dialog || e.target !== dialog) return false;
		const box = dialog.getBoundingClientRect();
		return (
			e.clientX < box.left || e.clientX > box.right || e.clientY < box.top || e.clientY > box.bottom
		);
	}

	function handlePointerDown(e: PointerEvent) {
		pressedBackdrop = onBackdrop(e);
	}

	function handleClick(e: MouseEvent) {
		if (backdropCloses && pressedBackdrop && onBackdrop(e)) onclose();
		pressedBackdrop = false;
	}

	let hasFooter = $derived(!!footer || !!submitLabel);
	let describes = $derived(describedBy ?? (description ? descId : undefined));
</script>

{#snippet inner()}
	<header class="hk-dialog-head">
		<div class="hk-dialog-heading">
			{#if icon}
				<span class="hk-dialog-icon" aria-hidden="true">{@render icon()}</span>
			{/if}
			<h2 id={titleId} class="hk-dialog-title">
				{#if titleContent}{@render titleContent()}{:else}{title}{/if}
			</h2>
		</div>
		{#if closeButton}
			<button type="button" class="hk-dialog-close" aria-label="Close" onclick={onclose}>
				<svg
					viewBox="0 0 16 16"
					width="16"
					height="16"
					fill="none"
					stroke="currentColor"
					stroke-width="1.5"
					stroke-linecap="round"
					aria-hidden="true"
				>
					<path d="M4 4l8 8M12 4l-8 8" />
				</svg>
			</button>
		{/if}
	</header>

	<div class="hk-dialog-scroll" bind:this={scroller}>
		{#if description}
			<p id={descId} class="hk-dialog-desc">{description}</p>
		{/if}
		{#if children}
			<div class="hk-dialog-body">
				{@render children()}
			</div>
		{/if}
	</div>

	{#if hasFooter}
		<footer class="hk-dialog-foot">
			{#if footerStart}
				<div class="hk-dialog-foot-start">{@render footerStart()}</div>
			{/if}
			{#if footer}
				{@render footer()}
			{:else if submitLabel}
				<button type="button" class="hk-btn-ghost" onclick={onclose}>{cancelLabel}</button>
				<button
					type={onsubmit ? 'submit' : 'button'}
					class={tone === 'danger' ? 'hk-btn-danger hk-btn-danger--armed' : 'hk-btn'}
					disabled={submitDisabled}
					aria-disabled={busy ? 'true' : undefined}
					aria-busy={busy ? 'true' : undefined}
					data-testid={submitTestId}
					onclick={onsubmit
						? undefined
						: () => {
								if (!busy && !submitDisabled) onconfirm?.();
							}}
				>
					{busy && busyLabel ? busyLabel : submitLabel}
				</button>
			{/if}
		</footer>
	{/if}
{/snippet}

<dialog
	bind:this={dialog}
	class="hk-dialog hk-dialog--{size}"
	class:hk-dialog--page={phone === 'page'}
	aria-labelledby={titleId}
	aria-describedby={describes}
	data-testid={testid}
	oncancel={handleCancel}
	onpointerdown={handlePointerDown}
	onclick={handleClick}
>
	{#if open}
		{#if onsubmit}
			<form class="hk-dialog-frame" autocomplete="off" onsubmit={handleSubmit}>
				{@render inner()}
			</form>
		{:else}
			<div class="hk-dialog-frame">
				{@render inner()}
			</div>
		{/if}
	{/if}
</dialog>

<style>
	.hk-dialog {
		--dialog-x: var(--hk-s6);
		width: min(var(--hk-dialog-md), calc(100vw - 2rem));
		max-width: none;
		max-height: min(calc(100dvh - 4rem), 45rem);
		margin: auto;
		padding: 0;
		border: 0;
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
		color: var(--hk-text);
		box-shadow: var(--hk-shadow-dialog);
		overflow: hidden;
	}
	.hk-dialog--sm {
		width: min(var(--hk-dialog-sm), calc(100vw - 2rem));
	}
	.hk-dialog--lg {
		width: min(var(--hk-dialog-lg), calc(100vw - 2rem));
	}
	.hk-dialog[open] {
		display: flex;
		flex-direction: column;
		animation: hk-dialog-in var(--hk-dur-fast) var(--hk-ease);
	}
	.hk-dialog::backdrop {
		background: var(--hk-scrim);
	}
	.hk-dialog[open]::backdrop {
		animation: hk-dialog-fade var(--hk-dur-fast) var(--hk-ease);
	}
	@keyframes hk-dialog-in {
		from {
			opacity: 0;
			transform: translateY(4px);
		}
	}
	@keyframes hk-dialog-fade {
		from {
			opacity: 0;
		}
	}

	.hk-dialog-frame {
		display: flex;
		flex: 0 1 auto;
		flex-direction: column;
		min-width: 0;
		min-height: 0;
	}

	.hk-dialog-head {
		display: flex;
		flex: none;
		align-items: flex-start;
		justify-content: space-between;
		gap: var(--hk-s4);
		padding: var(--hk-s5) var(--dialog-x) 0;
	}
	.hk-dialog-heading {
		display: flex;
		align-items: flex-start;
		gap: 0.625rem;
		min-width: 0;
	}
	/* A 24px box, the title's line, so a 20px mark sits on the title's
	   first line however many lines the title takes. */
	.hk-dialog-icon {
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		height: 1.5rem;
	}
	.hk-dialog-title {
		margin: 0;
		font-family: var(--hk-font-display);
		font-size: 1.125rem;
		font-weight: 400;
		line-height: 1.5rem;
		letter-spacing: -0.015em;
		color: var(--hk-text);
		overflow-wrap: anywhere;
	}
	/* 28px with a 16px cross: pulled 6px right and 2px up, the cross ends on
	   the fields' right edge and centres on the title's line. */
	.hk-dialog-close {
		position: relative;
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		width: 1.75rem;
		height: 1.75rem;
		margin: -0.125rem -0.375rem 0 0;
		padding: 0;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
		transition:
			color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.hk-dialog-close::before {
		content: '';
		position: absolute;
		inset: -8px;
	}
	.hk-dialog-close:hover {
		color: var(--hk-text);
		background: var(--hk-hover);
	}
	.hk-dialog-close:active {
		background: var(--hk-active);
	}

	.hk-dialog-scroll {
		flex: 0 1 auto;
		min-width: 0;
		min-height: 0;
		overflow-x: hidden;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 0 var(--dialog-x) var(--hk-s6);
	}
	.hk-dialog-desc {
		margin: var(--hk-s2) 0 0;
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.hk-dialog-body {
		min-width: 0;
		margin-top: var(--hk-s5);
		font-size: 0.875rem;
	}
	.hk-dialog-desc + .hk-dialog-body {
		margin-top: var(--hk-s4);
	}
	/* Fields and copyable code lines take the dialog's width; the dialog's size is the measure. */
	.hk-dialog-body :global(.hk-fields) {
		max-width: none;
	}
	.hk-dialog-body :global(.code-copy) {
		width: 100%;
		min-width: 0;
		max-width: 100%;
	}

	.hk-dialog-foot {
		display: flex;
		flex: none;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: var(--hk-s2);
		padding: var(--hk-s3) var(--dialog-x);
		border-top: 1px solid var(--hk-hairline);
	}
	.hk-dialog-foot-start {
		display: flex;
		align-items: center;
		gap: var(--hk-s2);
		margin-right: auto;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}

	/* A phone's form is a page: the whole screen, a title bar, the fields
	   from the top, the actions under the last field. */
	@media (max-width: 639.98px) {
		.hk-dialog {
			--dialog-x: var(--hk-s4);
		}
		.hk-dialog--page {
			width: 100%;
			max-width: 100%;
			height: 100dvh;
			max-height: none;
			margin: 0;
			border-radius: 0;
			box-shadow: none;
		}
		.hk-dialog--page[open] {
			animation-name: hk-dialog-fade;
		}
		.hk-dialog--page .hk-dialog-frame {
			max-height: 100dvh;
		}
		.hk-dialog--page .hk-dialog-head {
			align-items: center;
			min-height: 3rem;
			padding-block: var(--hk-s2);
			border-bottom: 1px solid var(--hk-hairline);
		}
		.hk-dialog--page .hk-dialog-close {
			margin-top: 0;
		}
		.hk-dialog--page .hk-dialog-scroll {
			padding-bottom: var(--hk-s5);
		}
		.hk-dialog--page .hk-dialog-desc {
			margin-top: var(--hk-s4);
		}
		.hk-dialog--page .hk-dialog-foot {
			padding-bottom: max(var(--hk-s3), env(safe-area-inset-bottom));
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.hk-dialog[open],
		.hk-dialog[open]::backdrop {
			animation: none !important;
		}
	}
</style>
