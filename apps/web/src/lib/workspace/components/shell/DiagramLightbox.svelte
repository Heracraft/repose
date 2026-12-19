<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import type { Zoom } from 'pele';
	import {
		closeDiagramLightbox,
		enableDiagramZoom,
		renderDiagramAsync,
		subscribeDiagramLightbox,
		type DiagramLightboxPayload
	} from '$lib/workspace/diagrams';
	import { restoreOverlayFocus } from '$lib/workspace/shortcuts';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import Icons from './Icons.svelte';

	let payload = $state<DiagramLightboxPayload | null>(null);
	let svgHtml = $state('');
	let errMsg = $state<string | null>(null);
	let copied = $state(false);
	let canvasHost = $state<HTMLDivElement | null>(null);
	let zoomCtrl: Zoom | null = null;
	let unsubscribe: (() => void) | null = null;
	let copyTimer: ReturnType<typeof setTimeout> | null = null;
	let renderToken = 0;
	let previouslyFocusedEl: HTMLElement | null = null;

	function closeWithFocusRestore(): void {
		const target = previouslyFocusedEl;
		previouslyFocusedEl = null;
		closeDiagramLightbox();
		requestAnimationFrame(() => {
			restoreOverlayFocus(target);
		});
	}

	onMount(() => {
		unsubscribe = subscribeDiagramLightbox((next) => {
			if (next && !payload && typeof document !== 'undefined' && document.activeElement instanceof HTMLElement) {
				previouslyFocusedEl = document.activeElement;
			}
			payload = next;
		});
	});

	onDestroy(() => {
		unsubscribe?.();
		zoomCtrl?.destroy();
		zoomCtrl = null;
		if (copyTimer) clearTimeout(copyTimer);
	});

	$effect(() => {
		if (!payload) return;
		return transientOverlayRegistry.register(closeWithFocusRestore);
	});

	$effect(() => {
		const cur = payload;
		zoomCtrl?.destroy();
		zoomCtrl = null;
		svgHtml = '';
		errMsg = null;
		if (!cur) return;

		const token = ++renderToken;
		void renderDiagramAsync(cur.source).then((res) => {
			if (token !== renderToken) return;
			if (res.status === 'svg') {
				svgHtml = res.svg;
			} else {
				errMsg = res.message;
			}
		});
	});

	$effect(() => {
		const host = canvasHost;
		const html = svgHtml;
		zoomCtrl?.destroy();
		zoomCtrl = null;
		if (!host || !html) return;
		host.innerHTML = html;
		let cancelled = false;
		void enableDiagramZoom(host, {
			always: true,
			controls: false,
			maxScale: 8
		}).then((z) => {
			if (cancelled) {
				z.destroy();
			} else {
				zoomCtrl = z;
			}
		});
		return () => {
			cancelled = true;
			zoomCtrl?.destroy();
			zoomCtrl = null;
		};
	});

	$effect(() => {
		if (!payload || typeof window === 'undefined') return;
		const onCaptureKeydown = (e: KeyboardEvent) => {
			if (e.key === 'Escape') {
				e.preventDefault();
				e.stopImmediatePropagation();
				closeWithFocusRestore();
			} else if (e.key === '+' || e.key === '=') {
				e.preventDefault();
				zoomCtrl?.zoomBy(1.25);
			} else if (e.key === '-') {
				e.preventDefault();
				zoomCtrl?.zoomBy(0.8);
			} else if (e.key === '0') {
				e.preventDefault();
				zoomCtrl?.reset();
			}
		};
		window.addEventListener('keydown', onCaptureKeydown, true);
		return () => {
			window.removeEventListener('keydown', onCaptureKeydown, true);
		};
	});

	function copySource(): void {
		if (!payload || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(payload.source).then(() => {
			copied = true;
			if (copyTimer) clearTimeout(copyTimer);
			copyTimer = setTimeout(() => {
				copied = false;
				copyTimer = null;
			}, 1500);
		});
	}

	function downloadSvg(): void {
		if (!svgHtml || !payload) return;
		const blob = new Blob([svgHtml], { type: 'image/svg+xml;charset=utf-8' });
		const url = URL.createObjectURL(blob);
		const a = document.createElement('a');
		a.href = url;
		a.download = `${payload.label.replace(/\s+/g, '-') || 'diagram'}.svg`;
		a.click();
		setTimeout(() => URL.revokeObjectURL(url), 1000);
	}
</script>

{#if payload}
	<div class="dlb-overlay" role="dialog" aria-modal="true" aria-label={`Expanded ${payload.label} diagram`}>
		<button
			type="button"
			class="dlb-scrim"
			aria-label="Close diagram preview"
			onclick={closeWithFocusRestore}
		></button>

		<div class="dlb-panel">
			<header class="dlb-head">
				<span class="dlb-title ws-mono">{payload.label}</span>

				<div class="dlb-controls">
					<button
						type="button"
						class="dlb-icon-btn ws-interactive"
						aria-label="Zoom out"
						title="Zoom out (-)"
						onclick={() => zoomCtrl?.zoomBy(0.8)}
					>
						<Icons name="minus" size={14} />
					</button>
					<button
						type="button"
						class="dlb-text-btn ws-interactive"
						aria-label="Reset zoom"
						title="Reset zoom (0)"
						onclick={() => zoomCtrl?.reset()}
					>
						Fit
					</button>
					<button
						type="button"
						class="dlb-icon-btn ws-interactive"
						aria-label="Zoom in"
						title="Zoom in (+)"
						onclick={() => zoomCtrl?.zoomBy(1.25)}
					>
						<Icons name="plus" size={14} />
					</button>

					<span class="dlb-sep" aria-hidden="true"></span>

					<button
						type="button"
						class="dlb-text-btn ws-interactive"
						onclick={copySource}
					>
						<Icons name={copied ? 'check' : 'copy'} size={12} />
						<span>{copied ? 'Copied' : 'Copy'}</span>
					</button>
					{#if svgHtml}
						<button
							type="button"
							class="dlb-icon-btn ws-interactive"
							aria-label="Download SVG"
							title="Download SVG"
							onclick={downloadSvg}
						>
							<Icons name="download" size={14} />
						</button>
					{/if}
					<button
						type="button"
						class="dlb-icon-btn ws-interactive"
						aria-label="Close"
						title="Close (Esc)"
						onclick={closeWithFocusRestore}
					>
						<Icons name="x" size={15} />
					</button>
				</div>
			</header>

			<div class="dlb-stage">
				{#if errMsg}
					<div class="dlb-err" role="alert">{errMsg}</div>
				{:else if !svgHtml}
					<div class="dlb-loading" role="status">Rendering diagram…</div>
				{/if}
				<div class="dlb-canvas" bind:this={canvasHost} hidden={!svgHtml}></div>
			</div>
		</div>
	</div>
{/if}

<style>
	.dlb-overlay {
		position: fixed;
		inset: 0;
		z-index: 95;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
		box-sizing: border-box;
	}

	.dlb-scrim {
		position: fixed;
		inset: 0;
		border: 0;
		background: var(--ws-modal-scrim);
		backdrop-filter: blur(6px);
		-webkit-backdrop-filter: blur(6px);
		cursor: default;
	}

	.dlb-panel {
		position: relative;
		z-index: 1;
		display: flex;
		flex-direction: column;
		width: min(1160px, 100%);
		height: min(86vh, 840px);
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-lg);
		background: var(--ws-canvas-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow: hidden;
	}

	.dlb-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		height: 44px;
		padding: 0 10px 0 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-elevated-bg);
		flex: none;
	}

	.dlb-title {
		font-size: 12px;
		font-weight: 500;
		color: var(--ws-ink-2);
		text-transform: lowercase;
	}

	.dlb-controls {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}

	.dlb-sep {
		width: 1px;
		height: 16px;
		margin: 0 3px;
		background: var(--ws-border-soft);
	}

	.dlb-icon-btn,
	.dlb-text-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		height: 28px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.dlb-icon-btn {
		width: 28px;
		padding: 0;
	}

	.dlb-text-btn {
		padding: 0 8px;
	}

	.dlb-icon-btn::after,
	.dlb-text-btn::after {
		content: '';
		position: absolute;
		inset: -8px -4px;
	}

	@media (hover: hover) and (pointer: fine) {
		.dlb-icon-btn:hover,
		.dlb-text-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.dlb-stage {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		display: flex;
		align-items: center;
		justify-content: center;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	.dlb-canvas {
		width: 100%;
		height: 100%;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 20px;
		box-sizing: border-box;
		cursor: grab;
	}
	.dlb-canvas:active {
		cursor: grabbing;
	}
	.dlb-canvas :global(svg.pele) {
		max-width: 100%;
		max-height: 100%;
	}

	.dlb-loading,
	.dlb-err {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		padding: 16px;
		text-align: center;
	}

	.dlb-err {
		color: var(--hk-err);
	}

	@media (max-width: 767.98px) {
		.dlb-overlay {
			padding: 8px;
		}
		.dlb-panel {
			height: min(88dvh, 840px);
		}
	}
</style>
