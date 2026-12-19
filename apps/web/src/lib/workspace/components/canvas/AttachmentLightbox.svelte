<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { restoreOverlayFocus } from '$lib/workspace/shortcuts';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { AttachmentRef } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		images,
		index = $bindable(0),
		machine,
		onClose
	}: {
		images: AttachmentRef[];
		index?: number;
		machine?: string;
		onClose: () => void;
	} = $props();

	let previouslyFocusedEl: HTMLElement | null =
		typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
			? document.activeElement
			: null;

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

	let closeBtnEl = $state<HTMLButtonElement | null>(null);
	let dialogEl = $state<HTMLDivElement | null>(null);
	let imgError = $state(false);

	let safeIndex = $derived(
		images.length > 0 ? ((index % images.length) + images.length) % images.length : 0
	);
	let current = $derived(images[safeIndex]);
	let rawSrc = $derived(current ? (current.preview_url || current.url || current.data_url || '') : '');
	let src = $derived.by(() => {
		if (!rawSrc) return '';
		if (api.needsAttachmentHydration?.()) {
			const lower = rawSrc.trim().toLowerCase();
			if (lower.startsWith('blob:') || lower.startsWith('data:') || lower.startsWith('https:')) {
				return rawSrc;
			}
			return '';
		}
		return rawSrc;
	});
	let downloadHref = $derived(src || rawSrc);

	function handleDownloadClick(e: MouseEvent): void {
		if (!current || !api.needsAttachmentHydration?.()) return;
		const lowerHref = downloadHref.trim().toLowerCase();
		if (lowerHref.startsWith('blob:') || lowerHref.startsWith('data:')) return;
		const rawUrl = current.url || current.preview_url || '';
		const targetMachine = machine || workspaceStore.activeMachineSlug;
		if (!targetMachine || !rawUrl.startsWith('/api/v1/')) return;
		e.preventDefault();
		void api.downloadHostedAttachment(targetMachine, current).catch((err) => {
			toast.error(err instanceof Error ? err.message : 'Download failed');
		});
	}

	$effect(() => {
		void src;
		imgError = false;
	});

	function formatBytes(bytes?: number): string {
		if (!bytes || bytes <= 0) return '';
		if (bytes < 1024) return `${bytes} B`;
		if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
		return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
	}

	let metaText = $derived.by(() => {
		if (!current) return '';
		const parts: string[] = [];
		if (current.width && current.height) {
			parts.push(`${current.width} × ${current.height}`);
		}
		const sz = formatBytes(current.size_bytes ?? current.size);
		if (sz) parts.push(sz);
		if (images.length > 1) {
			parts.push(`${safeIndex + 1} / ${images.length}`);
		}
		return parts.join(' · ');
	});

	function step(delta: 1 | -1): void {
		if (images.length <= 1) return;
		index = (safeIndex + delta + images.length) % images.length;
	}

	function handleCaptureKeyDown(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopImmediatePropagation();
			closeWithFocusRestore();
			return;
		}
		if (e.key === 'ArrowLeft') {
			e.preventDefault();
			e.stopImmediatePropagation();
			step(-1);
			return;
		}
		if (e.key === 'ArrowRight') {
			e.preventDefault();
			e.stopImmediatePropagation();
			step(1);
			return;
		}
		if (e.key === 'Tab' && dialogEl) {
			const focusables = Array.from(
				dialogEl.querySelectorAll<HTMLElement>(
					'a[href], button:not(:disabled), [tabindex]:not([tabindex="-1"])'
				)
			).filter((el) => el.offsetParent !== null);
			if (focusables.length === 0) return;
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

{#if current}
	<div class="lb-backdrop" role="presentation">
		<button
			type="button"
			class="lb-scrim"
			aria-label="Close image preview"
			onclick={closeWithFocusRestore}
		></button>

		<div
			bind:this={dialogEl}
			class="lb-dialog"
			role="dialog"
			aria-modal="true"
			aria-label={current.name}
		>
			<header class="lb-head">
				<div class="lb-title-group">
					<span class="lb-name">{current.name}</span>
					{#if metaText}
						<span class="lb-meta ws-tabular">{metaText}</span>
					{/if}
				</div>

				<div class="lb-actions">
					{#if downloadHref}
						<!-- eslint-disable svelte/no-navigation-without-resolve -- attachment API download URL, not an app route -->
						<a
							class="lb-icon-btn ws-interactive"
							href={downloadHref}
							download={current.name}
							title="Download"
							aria-label={`Download ${current.name}`}
							onclick={handleDownloadClick}
						>
							<Icons name="download" size={14} />
						</a>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					{/if}
					<button
						bind:this={closeBtnEl}
						type="button"
						class="lb-icon-btn ws-interactive"
						title="Close (Esc)"
						aria-label="Close"
						onclick={closeWithFocusRestore}
					>
						<Icons name="x" size={15} />
					</button>
				</div>
			</header>

			<div class="lb-stage">
				{#if images.length > 1}
					<button
						type="button"
						class="lb-nav lb-nav--prev ws-interactive"
						aria-label="Previous image"
						onclick={() => step(-1)}
					>
						<Icons name="chevron-left" size={16} />
					</button>
				{/if}

				{#if src && !imgError}
					<img
						class="lb-img"
						{src}
						alt={current.name}
						onerror={() => {
							imgError = true;
						}}
					/>
				{:else}
					<div class="lb-unavailable" role="status">
						<Icons name="file" size={20} />
						<span>Image unavailable</span>
					</div>
				{/if}

				{#if images.length > 1}
					<button
						type="button"
						class="lb-nav lb-nav--next ws-interactive"
						aria-label="Next image"
						onclick={() => step(1)}
					>
						<Icons name="chevron-right" size={16} />
					</button>
				{/if}
			</div>
		</div>
	</div>
{/if}

<style>
	.lb-backdrop {
		position: fixed;
		inset: 0;
		z-index: 90;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 20px;
	}

	.lb-scrim {
		position: fixed;
		inset: 0;
		border: 0;
		padding: 0;
		background: var(--ws-modal-scrim);
		cursor: default;
	}

	.lb-dialog {
		position: relative;
		z-index: 1;
		display: flex;
		flex-direction: column;
		max-width: min(92vw, 1080px);
		max-height: 88dvh;
		min-width: min(320px, 92vw);
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-lg);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.lb-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		height: 44px;
		padding: 0 10px 0 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-elevated-bg);
		flex: none;
	}

	.lb-title-group {
		display: flex;
		align-items: baseline;
		gap: 8px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.lb-name {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.lb-meta {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		flex: none;
	}

	.lb-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.lb-icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		text-decoration: none;
		cursor: pointer;
	}

	.lb-stage {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: center;
		min-height: 200px;
		padding: 12px;
		border: 0;
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}

	.lb-img {
		display: block;
		max-width: 100%;
		max-height: calc(88dvh - 72px);
		object-fit: contain;
		border-radius: var(--ws-radius-sm);
	}

	.lb-unavailable {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 8px;
		padding: 32px 24px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
	}

	.lb-nav {
		position: absolute;
		top: 50%;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-elevated-shadow);
		cursor: pointer;
		z-index: 2;
	}
	@media (hover: hover) and (pointer: fine) {
		.lb-icon-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.lb-nav:hover {
			border-color: var(--ws-border-hover);
		}
	}
	.lb-nav--prev {
		left: 12px;
	}
	.lb-nav--next {
		right: 12px;
	}

	@media (max-width: 767.98px) {
		.lb-backdrop {
			padding: 10px;
		}
		.lb-head {
			height: 52px;
			padding: 0 6px 0 12px;
		}
		.lb-icon-btn {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
		}
		.lb-nav {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
		}
	}
</style>
