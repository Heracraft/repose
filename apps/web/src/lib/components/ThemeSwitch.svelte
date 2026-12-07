<script lang="ts">
	// The theme switch: System follows the OS, Light and Dark override it for
	// this browser. On the signed-in dashboard it lives in AccountMenu as a
	// compact 3-icon control (28px tall); on public pages SiteFooter renders
	// the labelled variant. Each instance gets its own radio name so hidden
	// responsive copies never fight over one checked state.
	import Segmented from '$lib/hk/Segmented.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';

	let {
		variant = 'labels'
	}: {
		/** 'icons': compact 3-icon switch (88x28) for menus; 'labels': text segments for public footer. */
		variant?: 'icons' | 'labels';
	} = $props();

	const uid = $props.id();
	const groupName = `theme-${uid}`;

	const options: { value: ThemeChoice; label: string }[] = [
		{ value: 'system', label: 'System' },
		{ value: 'light', label: 'Light' },
		{ value: 'dark', label: 'Dark' }
	];
</script>

{#if variant === 'icons'}
	<div class="ts-icons" role="radiogroup" aria-label="Theme">
		{#each options as opt (opt.value)}
			<label class="ts-opt" title={opt.label}>
				<input
					type="radio"
					name={groupName}
					value={opt.value}
					checked={theme.choice === opt.value}
					onchange={() => setTheme(opt.value)}
				/>
				<svg
					viewBox="0 0 16 16"
					width="14"
					height="14"
					fill="none"
					stroke="currentColor"
					stroke-width="1.4"
					stroke-linecap="round"
					stroke-linejoin="round"
					aria-hidden="true"
				>
					{#if opt.value === 'system'}
						<rect x="2" y="2.75" width="12" height="8" rx="1.25" />
						<path d="M5.75 13.25h4.5M8 10.75v2.5" />
					{:else if opt.value === 'light'}
						<circle cx="8" cy="8" r="2.75" />
						<path
							d="M8 1.75v1.5M8 12.75v1.5M1.75 8h1.5M12.75 8h1.5M3.58 3.58l1.06 1.06M11.36 11.36l1.06 1.06M12.42 3.58l-1.06 1.06M4.64 11.36l-1.06 1.06"
						/>
					{:else}
						<path d="M13 9.75A5.25 5.25 0 0 1 6.25 3a5.25 5.25 0 1 0 6.75 6.75Z" />
					{/if}
				</svg>
				<span class="hk-sr">{opt.label}</span>
			</label>
		{/each}
	</div>
{:else}
	<Segmented
		{options}
		value={theme.choice}
		name={groupName}
		label="Theme"
		size="sm"
		onchange={(v) => setTheme(v)}
	/>
{/if}

<style>
	.ts-icons {
		display: inline-grid;
		grid-template-columns: repeat(3, 1.75rem);
		padding: 2px;
		border-radius: var(--hk-radius-7);
		background: var(--hk-surface-2);
		box-shadow: inset 0 0 0 1px var(--hk-hairline);
	}
	.ts-opt {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 1.5rem;
		border-radius: var(--hk-radius-sm);
		color: var(--hk-text-3);
		cursor: pointer;
		transition:
			color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.ts-opt:hover {
		color: var(--hk-text);
	}
	.ts-opt:has(input:checked) {
		background: var(--hk-surface);
		color: var(--hk-text);
		box-shadow:
			0 1px 2px rgb(0 0 0 / 0.08),
			0 0 0 1px rgb(24 24 27 / 0.08);
	}
	:global(:root[data-theme='dark']) .ts-opt:has(input:checked) {
		background: #27272a;
		color: #fafafa;
		box-shadow:
			inset 0 1px 0 rgb(255 255 255 / 0.06),
			0 1px 2px rgb(0 0 0 / 0.45);
	}
	@media (prefers-color-scheme: dark) {
		:global(:root:not(.light):not([data-theme='light'])) .ts-opt:has(input:checked) {
			background: #27272a;
			color: #fafafa;
			box-shadow:
				inset 0 1px 0 rgb(255 255 255 / 0.06),
				0 1px 2px rgb(0 0 0 / 0.45);
		}
	}
	.ts-opt:has(input:focus-visible) {
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
	}
	.ts-opt input {
		position: absolute;
		opacity: 0;
		pointer-events: none;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.ts-opt::before {
			content: '';
			position: absolute;
			left: 0;
			right: 0;
			top: -10px;
			bottom: -10px;
		}
	}
</style>
