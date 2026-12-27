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
	import Icons from './Icons.svelte';
	import LightboxShell from './LightboxShell.svelte';

	let payload = $state<DiagramLightboxPayload | null>(null);
	let svgHtml = $state('');
	let errMsg = $state<string | null>(null);
	let copied = $state(false);
	let canvasHost = $state<HTMLDivElement | null>(null);
	let zoomCtrl: Zoom | null = null;
	let unsubscribe: (() => void) | null = null;
	let copyTimer: ReturnType<typeof setTimeout> | null = null;
	let renderToken = 0;

	onMount(() => {
		unsubscribe = subscribeDiagramLightbox((next) => {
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

	function handleKeyDown(e: KeyboardEvent): void {
		if (e.key === '+' || e.key === '=') {
			e.preventDefault();
			zoomCtrl?.zoomBy(1.25);
		} else if (e.key === '-') {
			e.preventDefault();
			zoomCtrl?.zoomBy(0.8);
		} else if (e.key === '0') {
			e.preventDefault();
			zoomCtrl?.reset();
		}
	}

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
	<LightboxShell
		ariaLabel={`Expanded ${payload.label} diagram`}
		closeAriaLabel="Close diagram preview"
		onClose={closeDiagramLightbox}
		onKeyDown={handleKeyDown}
		class="dlb-panel"
	>
		{#snippet title()}
			<span class="dlb-title ws-mono">{payload?.label}</span>
		{/snippet}

		{#snippet actions()}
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
		{/snippet}

		{#if errMsg}
			<div class="dlb-err" role="alert">{errMsg}</div>
		{:else if !svgHtml}
			<div class="dlb-loading" role="status"><span class="ws-text-shimmer">Rendering diagram…</span></div>
		{/if}
		<div class="dlb-canvas" bind:this={canvasHost} hidden={!svgHtml}></div>
	</LightboxShell>
{/if}

<style>
	:global(.dlb-panel) {
		width: min(1160px, calc(100vw - 32px));
		height: min(86vh, 840px);
	}

	.dlb-title {
		font-size: 12px;
		font-weight: 500;
		color: var(--ws-ink-2);
		text-transform: lowercase;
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
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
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
</style>
