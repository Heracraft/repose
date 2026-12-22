<!--
  Shared overflow action menu (three-dot trigger + popover menu) reused across
  dashboard rows and detail headers (TriggerDetail, OwnHosts). Anchors the menu
  with fixed coordinates from the trigger so it never clips inside overflow
  containers like .hk-table-wrap.
-->
<script lang="ts">
	export interface ActionMenuItem {
		label: string;
		id?: string;
		testid?: string;
		danger?: boolean;
		disabled?: boolean;
		separatorBefore?: boolean;
		onclick: () => void;
	}

	let {
		label,
		items,
		triggerId
	}: {
		label: string;
		items: ActionMenuItem[];
		triggerId?: string;
	} = $props();

	let open = $state(false);
	let triggerEl = $state<HTMLButtonElement | undefined>(undefined);
	let menuEl = $state<HTMLDivElement | undefined>(undefined);
	let pos = $state<{ top: number; right: number }>({ top: 0, right: 0 });
	const menuId = $props.id();

	function positionMenu() {
		if (!triggerEl) return;
		const r = triggerEl.getBoundingClientRect();
		pos = {
			top: Math.round(r.bottom + 6),
			right: Math.round(Math.max(8, window.innerWidth - r.right))
		};
	}

	function toggle() {
		if (!open) positionMenu();
		open = !open;
	}

	function menuButtons(): HTMLButtonElement[] {
		return Array.from(menuEl?.querySelectorAll<HTMLButtonElement>('.am-item:not(:disabled)') ?? []);
	}

	// Focus moves into the menu when it opens, so the keyboard reaches its items.
	$effect(() => {
		if (open && menuEl) menuButtons()[0]?.focus();
	});

	function onMenuKeydown(e: KeyboardEvent) {
		const buttons = menuButtons();
		if (buttons.length === 0) return;
		const at = buttons.indexOf(document.activeElement as HTMLButtonElement);
		let next = -1;
		if (e.key === 'ArrowDown') next = (at + 1) % buttons.length;
		else if (e.key === 'ArrowUp') next = (at - 1 + buttons.length) % buttons.length;
		else if (e.key === 'Home') next = 0;
		else if (e.key === 'End') next = buttons.length - 1;
		else if (e.key === 'Tab') open = false;
		if (next < 0) return;
		e.preventDefault();
		buttons[next].focus();
	}

	function choose(item: ActionMenuItem) {
		if (item.disabled) return;
		open = false;
		triggerEl?.focus();
		item.onclick();
	}
</script>

<svelte:window
	onpointerdown={(e) => {
		if (!open) return;
		const target = e.target as Node;
		if (triggerEl?.contains(target) || menuEl?.contains(target)) return;
		open = false;
	}}
	onkeydown={(e) => {
		if (open && e.key === 'Escape') {
			e.stopPropagation();
			open = false;
			triggerEl?.focus();
		}
	}}
	onscroll={() => {
		if (open) positionMenu();
	}}
	onresize={() => {
		if (open) positionMenu();
	}}
/>

<div class="am-wrap">
	<button
		type="button"
		id={triggerId}
		bind:this={triggerEl}
		class="hk-btn-ghost hk-btn-sm am-trigger"
		aria-label={label}
		aria-haspopup="menu"
		aria-expanded={open}
		aria-controls={menuId}
		onclick={toggle}
	>
		<svg viewBox="0 0 16 16" width="16" height="16" fill="currentColor" aria-hidden="true">
			<circle cx="3.5" cy="8" r="1.25" />
			<circle cx="8" cy="8" r="1.25" />
			<circle cx="12.5" cy="8" r="1.25" />
		</svg>
	</button>
	{#if open}
		<div
			id={menuId}
			bind:this={menuEl}
			class="am-menu"
			role="menu"
			tabindex="-1"
			onkeydown={onMenuKeydown}
			style:top={`${pos.top}px`}
			style:right={`${pos.right}px`}
		>
			{#each items as item (item.label)}
				{#if item.separatorBefore}
					<div class="am-sep" role="separator"></div>
				{/if}
				<button
					type="button"
					id={item.id}
					data-testid={item.testid}
					class="am-item"
					class:am-item--danger={item.danger}
					role="menuitem"
					disabled={item.disabled}
					onclick={() => choose(item)}
				>
					{item.label}
				</button>
			{/each}
		</div>
	{/if}
</div>

<style>
	.am-wrap {
		position: relative;
		display: inline-flex;
	}
	.am-trigger {
		width: 2rem;
		padding: 0;
		color: var(--hk-text-2);
	}
	.am-menu {
		position: fixed;
		z-index: 60;
		min-width: 10.5rem;
		padding: 0.25rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
		background: var(--hk-surface);
		box-shadow: var(--hk-shadow-pop);
		display: flex;
		flex-direction: column;
	}
	.am-item {
		display: flex;
		align-items: center;
		width: 100%;
		height: 2rem;
		padding: 0 0.625rem;
		border: 0;
		border-radius: var(--hk-radius-xs);
		background: transparent;
		font: inherit;
		font-size: 0.8125rem;
		color: var(--hk-text);
		text-align: left;
		white-space: nowrap;
		cursor: pointer;
	}
	.am-item:hover:not(:disabled) {
		background: var(--hk-hover);
	}
	.am-item:disabled {
		opacity: 0.5;
		cursor: default;
	}
	.am-item--danger {
		color: var(--hk-err);
	}
	.am-sep {
		height: 1px;
		margin: 0.25rem 0;
		background: var(--hk-hairline);
	}
</style>
