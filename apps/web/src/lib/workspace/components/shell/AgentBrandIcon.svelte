<script lang="ts">
	import { brandMarks } from '$lib/components/illustrations/brandMarks';

	let {
		kind,
		size = 14,
		class: className = ''
	}: {
		kind?: string | null;
		size?: number;
		class?: string;
	} = $props();

	type MarkId =
		| 'claude'
		| 'anthropic'
		| 'openai'
		| 'gemini'
		| 'antigravity'
		| 'deepseek'
		| 'ollama'
		| 'opencode'
		| 'pi'
		| 'generic';

	const mark = $derived.by<MarkId>(() => {
		const raw = (kind ?? '').trim().toLowerCase();
		if (!raw) return 'generic';
		if (raw.includes('claude')) return 'claude';
		if (raw.includes('anthropic')) return 'anthropic';
		if (
			raw.includes('codex') ||
			raw.includes('openai') ||
			raw.includes('gpt') ||
			raw.startsWith('o1') ||
			raw.startsWith('o3') ||
			raw.startsWith('o4')
		) {
			return 'openai';
		}
		if (raw === 'agy' || raw.includes('antigravity') || raw.includes('orchestrator')) {
			return 'antigravity';
		}
		if (raw.includes('gemini') || raw.includes('google')) return 'gemini';
		if (raw.includes('deepseek')) return 'deepseek';
		if (raw.includes('ollama')) return 'ollama';
		if (raw.includes('opencode')) return 'opencode';
		if (raw === 'pi') return 'pi';
		return 'generic';
	});
</script>

<svg
	class="agent-brand-icon {className}"
	class:is-claude={mark === 'claude' || mark === 'anthropic'}
	class:is-gemini={mark === 'gemini'}
	class:is-antigravity={mark === 'antigravity'}
	class:is-openai={mark === 'openai'}
	class:is-deepseek={mark === 'deepseek'}
	width={size}
	height={size}
	viewBox="0 0 24 24"
	fill="none"
	aria-hidden="true"
>
	{#if mark === 'claude'}
		<path d={brandMarks.claude.d} fill="currentColor" />
	{:else if mark === 'anthropic'}
		<path d={brandMarks.anthropic.d} fill="currentColor" />
	{:else if mark === 'openai'}
		<path d={brandMarks.openai.d} fill="currentColor" fill-rule="evenodd" clip-rule="evenodd" />
	{:else if mark === 'gemini'}
		<path d={brandMarks.googlegemini.d} fill="currentColor" />
	{:else if mark === 'deepseek'}
		<path d={brandMarks.deepseek.d} fill="currentColor" />
	{:else if mark === 'ollama'}
		<path d={brandMarks.ollama.d} fill="currentColor" />
	{:else if mark === 'antigravity'}
		<!-- Sleek orbital spark mark for Antigravity -->
		<path
			d="M12 2.4c.55 4.45 2.15 6.85 9.6 9.6-7.45 2.75-9.05 5.15-9.6 9.6-.55-4.45-2.15-6.85-9.6-9.6 7.45-2.75 9.05-5.15 9.6-9.6Z"
			fill="currentColor"
		/>
		<circle cx="18.6" cy="5.4" r="1.75" fill="currentColor" opacity="0.72" />
	{:else if mark === 'opencode'}
		<!-- Crisp geometric terminal mark for opencode -->
		<rect
			x="2.75"
			y="4.25"
			width="18.5"
			height="15.5"
			rx="3.5"
			stroke="currentColor"
			stroke-width="2"
		/>
		<path
			d="M7.75 9.5 11 12l-3.25 2.5M12.75 14.5h3.5"
			stroke="currentColor"
			stroke-width="2"
			stroke-linecap="round"
			stroke-linejoin="round"
		/>
	{:else if mark === 'pi'}
		<!-- Official Pi coding agent mark (pi.dev/logo.svg / badlogic/pi-mono PiLogo.tsx) -->
		<path d="M4 4h12v8h-4V8H4Z" fill="#F09082" />
		<path d="M4 8h4v4h4v4H8v4H4Z" fill="#4D9ABF" />
		<path d="M16 12h4v8h-4Z" fill="#F1BE58" />
	{:else}
		<circle cx="12" cy="12" r="4.5" stroke="currentColor" stroke-width="2" />
		<circle cx="12" cy="12" r="1.5" fill="currentColor" />
	{/if}
</svg>

<style>
	.agent-brand-icon {
		display: inline-block;
		flex: none;
		vertical-align: middle;
	}
</style>
