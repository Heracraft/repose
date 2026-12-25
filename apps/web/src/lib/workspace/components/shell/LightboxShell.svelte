<!--
  Canonical fullscreen lightbox shell shared by AttachmentLightbox and DiagramLightbox.
  Uses `--ws-elevated-bg` for the panel/stage and `--ws-card-head-bg` for the header so
  neither stage nor header ever steps down in dark mode. Includes capture-phase Escape,
  Tab focus trap, transientOverlayRegistry integration, and focus restoration.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { restoreOverlayFocus } from '$lib/workspace/shortcuts';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import Icons from './Icons.svelte';

	let {
		ariaLabel,
		closeAriaLabel = 'Close preview',
		onClose,
		onKeyDown,
		title,
		actions,
		footer,
		class: klass = '',
		children
	}: {
		ariaLabel: string;
		closeAriaLabel?: string;
		onClose: () => void;
		onKeyDown?: (e: KeyboardEvent) => void;
		title: Snippet;
		actions?: Snippet;
		footer?: Snippet;
		class?: string;
		children: Snippet;
	} = $props();

	let previouslyFocusedEl: HTMLElement | null =
		typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
			? document.activeElement
			: null;

	let dialogEl = $state<HTMLDivElement | null>(null);
	let closeBtnEl = $state<HTMLButtonElement | null>(null);

	function closeWithFocusRestore(): void {
		const target = previouslyFocusedEl;
		previouslyFocusedEl = null;
		onClose();
		requestAnimationFrame(() => {
			restoreOverlayFocus(target);
		});
	}

	$effect(() => {
		return transientOverlayRegistry.register(() => closeWithFocusRestore());
	});

	function handleCaptureKeyDown(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopImmediatePropagation();
			closeWithFocusRestore();
			return;
		}
		if (e.key === 'Tab' && dialogEl) {
			const focusables = Array.from(
				dialogEl.querySelectorAll<HTMLElement>(
					'a[href], button:not(:disabled), [tabindex]:not([tabindex="-1"])'
				)
			).filter((el) => el.offsetParent !== null);
			if (focusables.length > 0) {
				const first = focusables[0];
				const last = focusables[focusables.length - 1];
				const active = document.activeElement as HTMLElement | null;
				if (e.shiftKey) {
					if (!active || active === first || !dialogEl.contains(active)) {
						e.preventDefault();
						last.focus();
					}
				} else if (!active || active === last || !dialogEl.contains(active)) {
					e.preventDefault();
					first.focus();
				}
			}
			return;
		}
		onKeyDown?.(e);
	}

	$effect(() => {
		if (typeof window === 'undefined') return;
		window.addEventListener('keydown', handleCaptureKeyDown, true);
		return () => {
			window.removeEventListener('keydown', handleCaptureKeyDown, true);
		};
	});

	$effect(() => {
		requestAnimationFrame(() => {
			closeBtnEl?.focus();
		});
	});
</script>

<div class="ws-lb-backdrop" role="presentation">
	<button
		type="button"
		class="ws-lb-scrim"
		aria-label={closeAriaLabel}
		onclick={closeWithFocusRestore}
	></button>

	<div
		bind:this={dialogEl}
		class="ws-lb-dialog {klass}"
		role="dialog"
		aria-modal="true"
		aria-label={ariaLabel}
	>
		<header class="ws-lb-head">
			<div class="ws-lb-title">{@render title()}</div>
			<div class="ws-lb-actions">
				{#if actions}
					{@render actions()}
				{/if}
				<button
					bind:this={closeBtnEl}
					type="button"
					class="ws-lb-close ws-interactive"
					title="Close (Esc)"
					aria-label="Close"
					onclick={closeWithFocusRestore}
				>
					<Icons name="x" size={15} />
				</button>
			</div>
		</header>

		<div class="ws-lb-stage">
			{@render children()}
		</div>

		{#if footer}
			<footer class="ws-lb-foot">
				{@render footer()}
			</footer>
		{/if}
	</div>
</div>

<style>
	.ws-lb-backdrop {
		position: fixed;
		inset: 0;
		z-index: 160;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 20px;
		box-sizing: border-box;
	}

	.ws-lb-scrim {
		position: absolute;
		inset: 0;
		border: 0;
		background: var(--ws-modal-scrim);
		-webkit-backdrop-filter: blur(4px);
		backdrop-filter: blur(4px);
		cursor: default;
	}

	.ws-lb-dialog {
		position: relative;
		z-index: 1;
		display: flex;
		flex-direction: column;
		width: min(1080px, calc(100vw - 40px));
		max-height: calc(100dvh - 40px);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-lg);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.ws-lb-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-height: 44px;
		padding: 6px 10px 6px 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-card-head-bg);
		flex: none;
	}

	.ws-lb-title {
		display: flex;
		align-items: baseline;
		gap: 10px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ws-lb-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.ws-lb-close {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}

	.ws-lb-close:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	@media (hover: hover) and (pointer: fine) {
		.ws-lb-close:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
	}

	@media (pointer: coarse) {
		.ws-lb-close::after {
			content: '';
			position: absolute;
			inset: -7px;
		}
	}

	.ws-lb-stage {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: center;
		flex: 1 1 auto;
		min-height: 240px;
		min-width: 0;
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}

	.ws-lb-foot {
		flex: none;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-card-head-bg);
	}

	@media (max-width: 767.98px) {
		.ws-lb-backdrop {
			padding: 10px;
		}
		.ws-lb-dialog {
			width: calc(100vw - 20px);
			max-height: calc(100dvh - 20px);
		}
	}
</style>
