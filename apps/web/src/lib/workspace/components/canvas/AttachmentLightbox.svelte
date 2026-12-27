<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { AttachmentRef } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import LightboxShell from '../shell/LightboxShell.svelte';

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

	function handleKeyDown(e: KeyboardEvent): void {
		if (e.key === 'ArrowLeft') {
			e.preventDefault();
			e.stopImmediatePropagation();
			step(-1);
		} else if (e.key === 'ArrowRight') {
			e.preventDefault();
			e.stopImmediatePropagation();
			step(1);
		}
	}
</script>

{#if current}
	<LightboxShell
		ariaLabel={current.name}
		closeAriaLabel="Close image preview"
		{onClose}
		onKeyDown={handleKeyDown}
		class="lb-dialog"
	>
		{#snippet title()}
			<span class="lb-name">{current.name}</span>
			{#if metaText}
				<span class="lb-meta ws-tabular">{metaText}</span>
			{/if}
		{/snippet}

		{#snippet actions()}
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
		{/snippet}

		<div class="lb-stage-inner">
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
	</LightboxShell>
{/if}

<style>
	:global(.lb-dialog) {
		width: auto;
		max-width: min(92vw, 1080px);
		max-height: 88dvh;
		min-width: min(320px, 92vw);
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

	.lb-icon-btn {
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
		text-decoration: none;
		cursor: pointer;
	}

	.lb-stage-inner {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: center;
		width: 100%;
		min-height: 200px;
		padding: 12px;
		box-sizing: border-box;
	}

	.lb-img {
		display: block;
		max-width: 100%;
		max-height: calc(88dvh - 72px);
		object-fit: contain;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		box-sizing: border-box;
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
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-elevated-shadow);
		cursor: pointer;
		z-index: 2;
	}

	@media (hover: hover) and (pointer: fine) {
		.lb-icon-btn:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
		.lb-nav:hover {
			background: var(--ws-control-hover-bg);
			border-color: var(--ws-border-hover);
		}
	}

	.lb-nav--prev {
		left: 12px;
	}
	.lb-nav--next {
		right: 12px;
	}

	@media (pointer: coarse) {
		.lb-icon-btn::after {
			content: '';
			position: absolute;
			inset: -7px;
		}
		.lb-nav {
			width: 44px;
			height: 44px;
		}
	}
</style>
