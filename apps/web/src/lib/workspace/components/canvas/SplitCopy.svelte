<!--
  One Copy button for what a command printed, with a chevron for the command itself.
  The menu is a popover in the browser's top layer: the card around it cuts what
  sticks out, and nothing cuts the top layer.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		copied,
		onCopyOutput,
		onCopyCommand
	}: {
		/** One of the two was just copied. */
		copied: boolean;
		onCopyOutput: () => void;
		onCopyCommand: () => void;
	} = $props();

	let open = $state(false);
	let splitEl = $state<HTMLElement | null>(null);
	let caretEl = $state<HTMLButtonElement | null>(null);
	let menuEl = $state<HTMLElement | null>(null);

	/** Under the button, or over it where the window ends. */
	function place(): void {
		if (!splitEl || !menuEl) return;
		const at = splitEl.getBoundingClientRect();
		const below = at.bottom + 4;
		const fits = below + menuEl.offsetHeight + 8 <= window.innerHeight;
		menuEl.style.top = `${fits ? below : at.top - 4 - menuEl.offsetHeight}px`;
		menuEl.style.left = `${Math.max(8, at.right - menuEl.offsetWidth)}px`;
	}

	function shut(focus = false): void {
		open = false;
		if (focus) caretEl?.focus({ preventScroll: true });
	}

	$effect(() => {
		if (!open || !menuEl || !splitEl) return;
		menuEl.showPopover?.();
		place();
		void tick().then(() => menuEl?.querySelector('button')?.focus({ preventScroll: true }));

		const outside = (e: Event) => {
			if (e.target instanceof Node && !splitEl?.contains(e.target)) shut();
		};
		// Before anyone else's Escape: that one stops a turn or closes a panel.
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			e.preventDefault();
			e.stopImmediatePropagation();
			shut(true);
		};
		window.addEventListener('pointerdown', outside, true);
		window.addEventListener('focusin', outside, true);
		window.addEventListener('keydown', onKey, true);
		window.addEventListener('scroll', place, true);
		window.addEventListener('resize', place);
		// The thread can scroll the button away while the agent writes.
		const seen =
			typeof IntersectionObserver === 'undefined'
				? null
				: new IntersectionObserver(([entry]) => {
						if (!entry.isIntersecting) shut();
					});
		seen?.observe(splitEl);
		return () => {
			window.removeEventListener('pointerdown', outside, true);
			window.removeEventListener('focusin', outside, true);
			window.removeEventListener('keydown', onKey, true);
			window.removeEventListener('scroll', place, true);
			window.removeEventListener('resize', place);
			seen?.disconnect();
		};
	});
</script>

<div class="sc" bind:this={splitEl}>
	<button
		type="button"
		class="sc-main ws-interactive"
		title="Copy output"
		aria-label={copied ? 'Copied' : 'Copy output'}
		onclick={() => {
			shut();
			onCopyOutput();
		}}
	>
		<Icons name={copied ? 'check' : 'copy'} size={11} />
		<span>{copied ? 'Copied' : 'Copy'}</span>
	</button>
	<button
		type="button"
		class="sc-caret ws-interactive"
		aria-haspopup="menu"
		aria-expanded={open}
		aria-label="More to copy"
		bind:this={caretEl}
		onclick={() => (open = !open)}
	>
		<Icons name="chevron-down" size={10} />
	</button>
	{#if open}
		<div class="sc-menu" popover="manual" role="menu" aria-label="Copy" bind:this={menuEl}>
			<button
				type="button"
				role="menuitem"
				class="sc-item ws-interactive"
				onclick={() => {
					shut(true);
					onCopyCommand();
				}}
			>
				Copy command
			</button>
		</div>
	{/if}
</div>

<style>
	/* The size and colours of the work log's small buttons (.l2-copy). */
	.sc {
		display: inline-flex;
		flex: none;
		box-sizing: border-box;
		height: 22px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink-3);
	}

	.sc-main,
	.sc-caret {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 100%;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--ws-text-xs);
		white-space: nowrap;
		cursor: pointer;
	}

	.sc-main {
		gap: 4px;
		padding: 0 6px 0 7px;
		border-radius: calc(var(--ws-radius-sm) - 1px) 0 0 calc(var(--ws-radius-sm) - 1px);
	}

	.sc-caret {
		width: 19px;
		padding: 0;
		border-left: 1px solid var(--ws-border-soft);
		border-radius: 0 calc(var(--ws-radius-sm) - 1px) calc(var(--ws-radius-sm) - 1px) 0;
	}

	.sc-caret[aria-expanded='true'] {
		background: var(--ws-control-hover-bg);
		color: var(--ws-ink);
	}

	.sc-menu {
		position: fixed;
		inset: auto;
		margin: 0;
		padding: 3px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		color: var(--ws-ink);
	}

	.sc-item {
		display: flex;
		align-items: center;
		width: 100%;
		height: 26px;
		padding: 0 9px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--ws-text-sm);
		white-space: nowrap;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.sc-main:hover,
		.sc-caret:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
		.sc-item:hover {
			background: var(--ws-hover-canvas);
		}
	}

	.sc-main:focus-visible,
	.sc-caret:focus-visible,
	.sc-item:focus-visible {
		outline: none;
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
	}

	/* As small to look at for a finger, with more room around it to hit. */
	@media (max-width: 767.98px), (pointer: coarse) {
		.sc-caret {
			width: 28px;
		}
		.sc-main::after,
		.sc-caret::after {
			content: '';
			position: absolute;
			inset: -5px 0 -9px;
		}
		.sc-caret::after {
			right: -10px;
		}
		.sc-item {
			height: 44px;
			padding: 0 14px;
		}
	}
</style>
