<!--
  The rail's two update affordances, both absent on the web host:
  - part="icon": the footer button that opens Updates & version.
  - part="row": one line above the footer, only while an update wants the
    user (downloading, ready to restart, available, rolled back, failed).
-->
<script lang="ts">
	import { subscribeWorkspaceHost, workspaceHost } from '$lib/workspace/host';
	import { railNotice } from '$lib/workspace/desktopUpdates';
	import { readRailSeenKey } from './desktopUpdateSeen';
	import Icons from './Icons.svelte';

	let { part }: { part: 'icon' | 'row' } = $props();

	let hostTick = $state(0);

	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostTick += 1;
		});
	});

	const updates = $derived.by(() => {
		void hostTick;
		return workspaceHost.getDesktopUpdates?.() ?? null;
	});
	const status = $derived.by(() => {
		void hostTick;
		return updates?.status ?? null;
	});
	const notice = $derived.by(() => {
		void hostTick;
		return part === 'row' ? railNotice(status, readRailSeenKey()) : null;
	});

	function activate(): void {
		if (!updates || !notice) return;
		if (notice.action === 'apply') void updates.apply();
		else updates.openDialog();
	}
</script>

{#if updates && part === 'icon'}
	<button
		type="button"
		class="dut-icon ws-interactive"
		title={status ? `Repose ${status.currentVersion}` : 'Updates & version'}
		aria-label="Updates & version"
		data-testid="desktop-updates-open"
		onclick={() => updates.openDialog()}
	>
		<Icons name="info" size={14} />
	</button>
{:else if updates && notice}
	<button
		type="button"
		class="dut-row ws-interactive"
		data-kind={notice.kind}
		data-testid="desktop-update-notice"
		onclick={activate}
	>
		{#if notice.tone === 'warn'}
			<span class="ws-dot-warn" aria-hidden="true"></span>
		{:else if notice.tone === 'err'}
			<span class="ws-dot-err" aria-hidden="true"></span>
		{/if}
		<span class="dut-label">{notice.label}</span>
		{#if notice.meta}
			<span class="dut-meta ws-tabular">{notice.meta}</span>
		{/if}
		{#if notice.pct !== null}
			<span class="dut-bar" aria-hidden="true">
				<span class="dut-bar-fill" style:width="{notice.pct}%"></span>
			</span>
		{/if}
	</button>
{/if}

<style>
	.dut-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		box-sizing: border-box;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	/* A status line reads as text; only the row that restarts the app is filled like a button. */
	.dut-row {
		position: relative;
		display: flex;
		align-items: center;
		gap: 8px;
		height: 32px;
		margin: 0 8px 6px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 400;
		text-align: left;
		cursor: pointer;
		flex: none;
	}
	.dut-row[data-kind='ready'] {
		background: var(--ws-rail-action-bg);
		color: var(--ws-ink);
		font-weight: 500;
	}

	.dut-label {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.dut-meta {
		flex: 1 1 0;
		min-width: 0;
		margin-left: auto;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		text-align: right;
		color: var(--ws-ink-3);
	}

	.dut-bar {
		position: absolute;
		inset: auto 8px 3px;
		height: 2px;
		border-radius: 999px;
		background: var(--ws-meter-track);
		overflow: hidden;
	}
	.dut-bar-fill {
		display: block;
		height: 100%;
		border-radius: inherit;
		background: var(--ws-meter-fill);
		transition: width 200ms var(--ws-ease);
	}

	@media (hover: hover) and (pointer: fine) {
		.dut-icon:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.dut-row:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.dut-row[data-kind='ready']:hover {
			background: var(--ws-rail-action-active-bg);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.dut-bar-fill {
			transition: none;
		}
	}
</style>
