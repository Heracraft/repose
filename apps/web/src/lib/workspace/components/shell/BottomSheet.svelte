<!--
  Canonical Workspace mobile bottom sheet.
  Provides a consistent scrim, drag handle, header, scrollable body, optional
  footer, Escape dismissal, transientOverlayRegistry integration, and safe-area padding.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { restoreOverlayFocus } from '$lib/workspace/shortcuts';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import Icons from './Icons.svelte';

	let {
		open = false,
		title = '',
		ariaLabel,
		closeAriaLabel = 'Close',
		closeStyle = 'icon',
		role = 'dialog',
		maxHeight = '84dvh',
		onClose,
		headerExtra,
		subHeader,
		footer,
		class: klass = '',
		children
	}: {
		open: boolean;
		title?: string;
		ariaLabel?: string;
		closeAriaLabel?: string;
		closeStyle?: 'icon' | 'done' | 'none';
		role?: 'dialog' | 'menu';
		maxHeight?: string;
		onClose: () => void;
		headerExtra?: Snippet;
		subHeader?: Snippet;
		footer?: Snippet;
		class?: string;
		children: Snippet;
	} = $props();

	let prevFocused: HTMLElement | null = null;

	function closeWithFocusRestore(): void {
		const target = prevFocused;
		prevFocused = null;
		onClose();
		requestAnimationFrame(() => {
			restoreOverlayFocus(target);
		});
	}

	$effect(() => {
		if (!open) return;
		if (typeof document !== 'undefined' && document.activeElement instanceof HTMLElement) {
			prevFocused = document.activeElement;
		}
		const unregister = transientOverlayRegistry.register(() => closeWithFocusRestore());
		const onKey = (e: KeyboardEvent) => {
			if (e.key === 'Escape') {
				e.preventDefault();
				e.stopImmediatePropagation();
				closeWithFocusRestore();
			}
		};
		window.addEventListener('keydown', onKey, true);
		return () => {
			unregister();
			window.removeEventListener('keydown', onKey, true);
		};
	});
</script>

{#if open}
	<button
		type="button"
		class="ws-bs-scrim"
		aria-label={closeAriaLabel}
		onclick={closeWithFocusRestore}
	></button>
	<div
		class="ws-bottom-sheet {klass}"
		{role}
		aria-label={ariaLabel ?? title}
		style:max-height={maxHeight}
	>
		<div class="ws-sheet-handle" aria-hidden="true"></div>
		{#if title || headerExtra || closeStyle !== 'none'}
			<div class="ws-bs-head">
				{#if title}
					<span class="ws-bs-title">{title}</span>
				{/if}
				{#if headerExtra}
					<div class="ws-bs-extra">{@render headerExtra()}</div>
				{/if}
				{#if closeStyle === 'done'}
					<button
						type="button"
						class="ws-bs-done ws-interactive"
						onclick={closeWithFocusRestore}
					>
						Done
					</button>
				{:else if closeStyle === 'icon'}
					<button
						type="button"
						class="ws-bs-close ws-interactive"
						aria-label="Close"
						onclick={closeWithFocusRestore}
					>
						<Icons name="x" size={16} />
					</button>
				{/if}
			</div>
		{/if}
		{#if subHeader}
			{@render subHeader()}
		{/if}
		<div class="ws-bs-body ws-scroll">
			{@render children()}
		</div>
		{#if footer}
			<div class="ws-bs-footer">
				{@render footer()}
			</div>
		{/if}
	</div>
{/if}

<style>
	.ws-bs-scrim {
		position: fixed;
		inset: 0;
		z-index: 115;
		border: 0;
		background: var(--ws-modal-scrim);
		cursor: default;
		animation: ws-bs-scrim-in 180ms ease-out both;
	}

	.ws-bottom-sheet {
		position: fixed;
		left: 0;
		right: 0;
		bottom: 0;
		z-index: 120;
		display: flex;
		flex-direction: column;
		overflow: hidden;
		border-top: 1px solid var(--ws-border-strong);
		border-radius: 20px 20px 0 0;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		animation: ws-bs-in 260ms var(--ws-ease-drawer) both;
	}

	@keyframes ws-bs-scrim-in {
		from {
			opacity: 0;
		}
		to {
			opacity: 1;
		}
	}

	@keyframes ws-bs-in {
		from {
			transform: translateY(100%);
		}
		to {
			transform: translateY(0);
		}
	}

	.ws-bs-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 2px 14px 10px 16px;
		flex: none;
	}

	.ws-bs-title {
		font-size: 15px;
		font-weight: 600;
		letter-spacing: -0.01em;
		color: var(--ws-ink);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-bs-extra {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		margin-left: auto;
	}

	.ws-bs-close {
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

	.ws-bs-close::after {
		content: '';
		position: absolute;
		inset: -7px;
	}

	.ws-bs-done {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 4px;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-accent);
		font: inherit;
		font-size: 14px;
		font-weight: 600;
		cursor: pointer;
		flex: none;
	}

	.ws-bs-done::after {
		content: '';
		position: absolute;
		inset: -7px -10px;
	}

	.ws-bs-body {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		display: flex;
		flex-direction: column;
	}

	.ws-bs-footer {
		flex: none;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 16px max(14px, env(safe-area-inset-bottom, 0px));
		border-top: 1px solid var(--ws-border-soft);
	}

	@media (prefers-reduced-motion: reduce) {
		.ws-bs-scrim,
		.ws-bottom-sheet {
			animation: none;
		}
	}
</style>
