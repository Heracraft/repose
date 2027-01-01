<!--
  Workspace settings, in the centre in the thread's place (DECISIONS I-2815).
  The rail and the dock stay; a thread, Escape, the close button and the
  settings shortcut all go back. Sections sit in a column on the left, and
  as a row of tabs when the centre is narrow. A new section is one line in
  SECTIONS and one branch below.
-->
<script lang="ts">
	import { workspaceStore, type WorkspaceSettingsSection } from '$lib/workspace/store.svelte';
	import Icons, { type IconName } from '../shell/Icons.svelte';
	import ComposerSettingsView from './ComposerSettingsView.svelte';
	import KeyboardShortcutsView from './KeyboardShortcutsView.svelte';

	const SECTIONS: { id: WorkspaceSettingsSection; label: string; icon: IconName }[] = [
		{ id: 'shortcuts', label: 'Keyboard shortcuts', icon: 'keyboard' },
		{ id: 'composer', label: 'Composer', icon: 'message' }
	];

	let section = $derived(workspaceStore.settingsSection);

	function onNavKeydown(e: KeyboardEvent, at: number): void {
		const step =
			e.key === 'ArrowDown' || e.key === 'ArrowRight'
				? 1
				: e.key === 'ArrowUp' || e.key === 'ArrowLeft'
					? -1
					: 0;
		if (!step) return;
		e.preventDefault();
		const next = SECTIONS[(at + step + SECTIONS.length) % SECTIONS.length];
		workspaceStore.setSettingsSection(next.id);
		const tabs = (e.currentTarget as HTMLElement).parentElement?.querySelectorAll<HTMLElement>(
			'[role="tab"]'
		);
		tabs?.[(at + step + SECTIONS.length) % SECTIONS.length]?.focus();
	}
</script>

<div class="wsx" data-testid="workspace-settings">
	<h1 class="hk-sr">Settings</h1>
	<div class="wsx-frame">
		<div class="wsx-nav" role="tablist" aria-label="Settings sections" aria-orientation="vertical">
			{#each SECTIONS as item, at (item.id)}
				<button
					type="button"
					role="tab"
					class="wsx-nav-item ws-interactive"
					class:is-current={section === item.id}
					aria-selected={section === item.id}
					tabindex={section === item.id ? 0 : -1}
					data-section={item.id}
					onclick={() => workspaceStore.setSettingsSection(item.id)}
					onkeydown={(e) => onNavKeydown(e, at)}
				>
					<span class="wsx-nav-icon" aria-hidden="true"><Icons name={item.icon} size={14} /></span>
					<span>{item.label}</span>
				</button>
			{/each}
		</div>

		<div
			class="wsx-main"
			role="tabpanel"
			aria-label={SECTIONS.find((s) => s.id === section)?.label}
		>
			{#if section === 'composer'}
				<ComposerSettingsView />
			{:else}
				<KeyboardShortcutsView />
			{/if}
		</div>
	</div>
</div>

<style>
	.wsx {
		display: flex;
		flex: 1 1 auto;
		flex-direction: column;
		min-width: 0;
		min-height: 0;
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		container-type: inline-size;
		container-name: settings;
	}

	/* The sections and their page on one measure, at the centre's left. */
	.wsx-frame {
		display: grid;
		grid-template-columns: 196px minmax(0, 1fr);
		flex: 1 1 auto;
		width: 100%;
		max-width: 1160px;
		min-height: 0;
	}

	.wsx-nav {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		padding: 16px 8px 16px 12px;
		border-right: 1px solid var(--ws-hairline);
	}
	.wsx-nav-item {
		display: flex;
		align-items: center;
		gap: 8px;
		height: 30px;
		margin: 0;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		white-space: nowrap;
		cursor: pointer;
	}
	.wsx-nav-icon {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}
	.wsx-nav-item.is-current {
		background: var(--ws-selected-row-bg);
		color: var(--ws-ink);
		font-weight: 500;
	}
	.wsx-nav-item.is-current .wsx-nav-icon {
		color: var(--ws-ink-2);
	}
	.wsx-nav-item:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}

	.wsx-main {
		display: flex;
		flex-direction: column;
		min-width: 0;
		min-height: 0;
		padding: 16px 28px 0;
	}

	@media (hover: hover) and (pointer: fine) {
		.wsx-nav-item:not(.is-current):hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	/* A narrow centre and a phone: the sections are a row of tabs over the page. */
	@container settings (max-width: 719.98px) {
		.wsx-frame {
			display: flex;
			flex-direction: column;
		}
		.wsx-nav {
			flex: none;
			flex-direction: row;
			gap: 16px;
			padding: 0 16px;
			overflow-x: auto;
			border-right: 0;
			border-bottom: 1px solid var(--ws-hairline);
			scrollbar-width: none;
		}
		.wsx-nav::-webkit-scrollbar {
			display: none;
		}
		.wsx-nav-item {
			flex: none;
			height: 40px;
			padding: 0;
			border-radius: 0;
			box-shadow: inset 0 -1.5px 0 transparent;
		}
		.wsx-nav-icon {
			display: none;
		}
		.wsx-nav-item.is-current {
			background: transparent;
			box-shadow: inset 0 -1.5px 0 var(--ws-ink);
		}
		.wsx-main {
			flex: 1 1 auto;
			padding: 12px 16px 0;
		}
	}
</style>
