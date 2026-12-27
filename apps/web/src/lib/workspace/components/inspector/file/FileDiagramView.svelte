<script lang="ts">
	import { onDestroy } from 'svelte';
	import type { Zoom } from 'pele';
	import {
		enableDiagramZoom,
		formatDiagramTypeLabel,
		renderDiagramAsync
	} from '$lib/workspace/diagrams';
	import type { FsResponse } from '$lib/workspace/types';
	import Icons from '../../shell/Icons.svelte';

	let { data }: { data: FsResponse } = $props();

	let svgHtml = $state('');
	let diagramLabel = $state('mermaid');
	let errMsg = $state<string | null>(null);
	let loading = $state(true);
	let canvasHost = $state<HTMLDivElement | null>(null);
	let zoomCtrl: Zoom | null = null;
	let renderToken = 0;

	onDestroy(() => {
		zoomCtrl?.destroy();
		zoomCtrl = null;
	});

	$effect(() => {
		const source = data.content ?? '';
		const token = ++renderToken;
		loading = true;
		errMsg = null;
		svgHtml = '';
		void renderDiagramAsync(source).then((res) => {
			if (token !== renderToken) return;
			loading = false;
			if (res.status === 'svg') {
				svgHtml = res.svg;
				diagramLabel = formatDiagramTypeLabel(res.type);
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
</script>

<div class="fdv-root">
	<div class="fdv-toolbar">
		<span class="fdv-kind ws-mono">{diagramLabel}</span>
		<div class="fdv-zoom">
			<button
				type="button"
				class="fdv-btn ws-interactive"
				aria-label="Zoom out"
				title="Zoom out"
				disabled={!svgHtml}
				onclick={() => zoomCtrl?.zoomBy(0.8)}
			>
				<Icons name="minus" size={13} />
			</button>
			<button
				type="button"
				class="fdv-fit ws-interactive"
				aria-label="Reset zoom"
				title="Fit diagram"
				disabled={!svgHtml}
				onclick={() => zoomCtrl?.reset()}
			>
				Fit
			</button>
			<button
				type="button"
				class="fdv-btn ws-interactive"
				aria-label="Zoom in"
				title="Zoom in"
				disabled={!svgHtml}
				onclick={() => zoomCtrl?.zoomBy(1.25)}
			>
				<Icons name="plus" size={13} />
			</button>
		</div>
	</div>

	<div class="fdv-stage">
		{#if loading}
			<div class="fdv-status" role="status"><span class="ws-text-shimmer">Rendering diagram…</span></div>
		{:else if errMsg}
			<div class="fdv-err" role="alert">{errMsg}</div>
		{/if}
		<div class="fdv-canvas" bind:this={canvasHost} hidden={!svgHtml}></div>
	</div>
</div>

<style>
	.fdv-root {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}

	.fdv-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: 36px;
		padding: 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-elevated-bg);
		flex: none;
	}

	.fdv-kind {
		font-size: 11.5px;
		color: var(--ws-ink-3);
	}

	.fdv-zoom {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}

	.fdv-btn,
	.fdv-fit {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		cursor: pointer;
	}

	.fdv-btn {
		width: 26px;
		padding: 0;
	}

	.fdv-fit {
		padding: 0 7px;
	}

	.fdv-btn::after,
	.fdv-fit::after {
		content: '';
		position: absolute;
		inset: -9px -4px;
	}

	.fdv-btn:disabled,
	.fdv-fit:disabled {
		opacity: 0.4;
		cursor: default;
	}

	@media (hover: hover) and (pointer: fine) {
		.fdv-btn:hover:not(:disabled),
		.fdv-fit:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.fdv-stage {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
		display: flex;
		align-items: center;
		justify-content: center;
		overflow: hidden;
	}

	.fdv-canvas {
		width: 100%;
		height: 100%;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 20px;
		box-sizing: border-box;
		cursor: grab;
	}
	.fdv-canvas:active {
		cursor: grabbing;
	}
	.fdv-canvas :global(svg.pele) {
		max-width: 100%;
		max-height: 100%;
	}

	.fdv-status,
	.fdv-err {
		padding: 20px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		text-align: center;
	}

	.fdv-err {
		color: var(--hk-err);
	}
</style>
