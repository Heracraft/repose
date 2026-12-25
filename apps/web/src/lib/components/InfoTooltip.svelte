<!--
  Quiet inline circle-exclamation info icon with a portaled, viewport-clamped
  tooltip (I-2743). Escapes table overflow clipping and row stacking contexts
  (isolation: isolate) by mounting the tooltip directly inside .hk (document.body)
  with fixed coordinates. Supports hover, keyboard focus, Escape dismissal, and
  click/tap toggle without triggering an enclosing row link.
-->
<script lang="ts">
	let {
		lines,
		label,
		testid,
		waits,
		notFrozen
	}: {
		lines: string[];
		label: string;
		testid?: string;
		waits?: string;
		notFrozen?: string;
	} = $props();

	let hoverOpen = $state(false);
	let focusOpen = $state(false);
	let pinned = $state(false);
	let pointerDownOnTrigger = false;
	let closeTimer: ReturnType<typeof setTimeout> | undefined;

	let triggerEl = $state<HTMLButtonElement | undefined>(undefined);
	let tipEl = $state<HTMLDivElement | undefined>(undefined);
	let pos = $state<{ top: number; left: number }>({ top: 0, left: 0 });
	let placement = $state<'top' | 'bottom'>('top');
	let positioned = $state(false);

	const tipId = $props.id();
	let open = $derived((hoverOpen || focusOpen || pinned) && lines.length > 0);

	function cancelClose() {
		if (closeTimer !== undefined) {
			clearTimeout(closeTimer);
			closeTimer = undefined;
		}
	}

	function scheduleHoverClose() {
		cancelClose();
		closeTimer = setTimeout(() => {
			hoverOpen = false;
			closeTimer = undefined;
		}, 100);
	}

	function closeAll() {
		cancelClose();
		hoverOpen = false;
		focusOpen = false;
		pinned = false;
	}

	function portal(node: HTMLElement) {
		const host = node.closest('.hk') ?? document.body;
		host.appendChild(node);
		return {
			destroy() {
				node.remove();
			}
		};
	}

	function positionTip() {
		if (!triggerEl || !tipEl) return;
		const r = triggerEl.getBoundingClientRect();
		if (r.bottom < 0 || r.top > window.innerHeight || r.right < 0 || r.left > window.innerWidth) {
			closeAll();
			return;
		}
		const tipRect = tipEl.getBoundingClientRect();
		const tipW = tipRect.width || tipEl.offsetWidth;
		const tipH = tipRect.height || tipEl.offsetHeight;
		const margin = 12;
		const gap = 8;
		const topBound = window.innerWidth < 1024 ? 56 : margin;
		const bottomBound = window.innerWidth < 1024 ? 64 : margin;

		let nextPlacement: 'top' | 'bottom' = 'top';
		let top = r.top - tipH - gap;
		if (top < topBound) {
			nextPlacement = 'bottom';
			top = r.bottom + gap;
			if (top + tipH > window.innerHeight - bottomBound) {
				top = Math.max(topBound, window.innerHeight - tipH - bottomBound);
			}
		}

		const idealLeft = r.left + r.width / 2 - tipW / 2;
		const maxLeft = Math.max(margin, window.innerWidth - tipW - margin);
		const left = Math.min(maxLeft, Math.max(margin, idealLeft));

		placement = nextPlacement;
		pos = { top: Math.round(top), left: Math.round(left) };
		positioned = true;
	}

	$effect(() => {
		if (!open || !tipEl || !triggerEl) {
			positioned = false;
			return;
		}
		void lines.join('\n');
		positionTip();
	});

	// Attach global dismiss/reposition listeners only while open so idle tables
	// with 150 rows hold zero window listeners.
	$effect(() => {
		if (!open) return;

		function onPointerDown(e: PointerEvent) {
			const target = e.target as Node | null;
			if (target && (triggerEl?.contains(target) || tipEl?.contains(target))) return;
			closeAll();
		}
		function onKeydown(e: KeyboardEvent) {
			if (e.key === 'Escape') {
				e.stopPropagation();
				closeAll();
			}
		}
		function onReposition() {
			positionTip();
		}

		window.addEventListener('pointerdown', onPointerDown, true);
		window.addEventListener('keydown', onKeydown);
		window.addEventListener('scroll', onReposition, true);
		window.addEventListener('resize', onReposition);
		return () => {
			window.removeEventListener('pointerdown', onPointerDown, true);
			window.removeEventListener('keydown', onKeydown);
			window.removeEventListener('scroll', onReposition, true);
			window.removeEventListener('resize', onReposition);
		};
	});

	$effect(() => () => cancelClose());

	// Attach pointerdown and click directly on the button so stopPropagation()
	// fires at the target before bubbling to native or delegated row handlers
	// (Svelte 5 delegates template `onclick` at document).
	$effect(() => {
		const el = triggerEl;
		if (!el) return;
		el.addEventListener('pointerdown', onTriggerPointerDown);
		el.addEventListener('click', onTriggerClick);
		return () => {
			el.removeEventListener('pointerdown', onTriggerPointerDown);
			el.removeEventListener('click', onTriggerClick);
		};
	});

	function onTriggerPointerDown(e: PointerEvent) {
		e.stopPropagation();
		pointerDownOnTrigger = true;
		const clear = () => {
			pointerDownOnTrigger = false;
			window.removeEventListener('pointerup', clear, true);
			window.removeEventListener('pointercancel', clear, true);
		};
		window.addEventListener('pointerup', clear, true);
		window.addEventListener('pointercancel', clear, true);
	}

	function onTriggerEnter(e: PointerEvent) {
		if (e.pointerType === 'touch') return;
		cancelClose();
		hoverOpen = true;
	}

	function onTriggerLeave(e: PointerEvent) {
		if (e.pointerType === 'touch') return;
		scheduleHoverClose();
	}

	function onTriggerFocus() {
		if (pointerDownOnTrigger) return;
		focusOpen = true;
	}

	function onTriggerBlur(e: FocusEvent) {
		pointerDownOnTrigger = false;
		focusOpen = false;
		const next = e.relatedTarget as Node | null;
		if (next && !tipEl?.contains(next)) {
			pinned = false;
		}
	}

	function onTriggerClick(e: MouseEvent) {
		e.preventDefault();
		e.stopPropagation();
		pointerDownOnTrigger = false;
		if (pinned) {
			closeAll();
		} else {
			cancelClose();
			pinned = true;
		}
	}

	function onTipEnter(e: PointerEvent) {
		if (e.pointerType === 'touch') return;
		cancelClose();
	}

	function onTipLeave(e: PointerEvent) {
		if (e.pointerType === 'touch') return;
		scheduleHoverClose();
	}
</script>

<button
	type="button"
	bind:this={triggerEl}
	class="info-tip-btn"
	aria-label={label}
	aria-expanded={open}
	aria-describedby={open ? tipId : undefined}
	data-testid={testid}
	data-waits={waits}
	data-not-frozen={notFrozen}
	data-open={open ? '' : undefined}
	onpointerenter={onTriggerEnter}
	onpointerleave={onTriggerLeave}
	onfocus={onTriggerFocus}
	onblur={onTriggerBlur}
>
	<svg viewBox="0 0 14 14" width="14" height="14" fill="none" aria-hidden="true">
		<circle cx="7" cy="7" r="5.5" stroke="currentColor" stroke-width="1.25" />
		<path d="M7 4.05V7.3" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" />
		<circle cx="7" cy="9.85" r="0.75" fill="currentColor" />
	</svg>
</button>

{#if open}
	<div
		use:portal
		id={tipId}
		bind:this={tipEl}
		class="info-tip"
		role="tooltip"
		data-testid="state-note-tooltip"
		data-placement={placement}
		style:top={`${pos.top}px`}
		style:left={`${pos.left}px`}
		style:visibility={positioned ? 'visible' : 'hidden'}
		onpointerenter={onTipEnter}
		onpointerleave={onTipLeave}
	>
		{#each lines as line, i (i)}
			<p class="info-tip-line">{line}</p>
		{/each}
	</div>
{/if}

<style>
	.info-tip-btn {
		position: relative;
		z-index: 1;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		width: 1rem;
		height: 1rem;
		padding: 0;
		border: 0;
		border-radius: var(--hk-radius-pill);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
		transition:
			color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.info-tip-btn:hover,
	.info-tip-btn:focus-visible,
	.info-tip-btn[data-open] {
		color: var(--hk-text);
		background: var(--hk-hover);
	}
	.info-tip-btn:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 1px;
	}
	/* Expanded touch hit area without inflating row height or overlapping the
	   project name link directly above on stacked mobile rows. */
	@media (pointer: coarse), (max-width: 639.98px) {
		.info-tip-btn::before {
			content: '';
			position: absolute;
			top: -4px;
			bottom: -10px;
			left: -6px;
			right: -8px;
		}
	}

	.info-tip {
		position: fixed;
		z-index: 60;
		max-width: min(17.5rem, calc(100vw - 1.5rem));
		padding: 0.5rem 0.6875rem;
		/* One 1px edge in both themes: dark's pop shadow carries its own ring,
		   matching AccountMenu.svelte. */
		border: 0;
		border-radius: var(--hk-radius);
		background: var(--hk-surface);
		box-shadow:
			0 0 0 1px var(--hk-border),
			var(--hk-shadow-pop);
		color: var(--hk-text);
		font-size: 0.75rem;
		font-weight: 400;
		line-height: 1.45;
		text-wrap: pretty;
		white-space: normal;
	}
	.info-tip-line {
		margin: 0;
	}
	.info-tip-line + .info-tip-line {
		margin-top: 0.375rem;
	}
	@media (forced-colors: active) {
		.info-tip {
			border: 1px solid CanvasText;
		}
	}
</style>
