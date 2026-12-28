<!--
  An agent CLI's own mark in the current colour, one per CLI Workspace
  runs: Claude Code, Antigravity, Codex, opencode, pi. The marks are the
  brands' (illustrations/brandMarks.ts and marks.ts), unaltered.
-->
<script lang="ts" module>
	import { brandMarks } from '$lib/components/illustrations/brandMarks';
	import { agentMarks } from '$lib/components/illustrations/marks';

	const landingMark = (name: string) => agentMarks.find((m) => m.name === name)!.paths[0];

	const GLYPHS = {
		claude: { d: brandMarks.claude.d, evenodd: false },
		antigravity: { d: brandMarks.antigravity.d, evenodd: false },
		codex: { d: brandMarks.openai.d, evenodd: true },
		opencode: { d: landingMark('opencode'), evenodd: true },
		pi: { d: landingMark('pi'), evenodd: true }
	} as const;
	export type Agent = keyof typeof GLYPHS;
</script>

<script lang="ts">
	let { agent, size = 14 }: { agent: Agent; size?: number } = $props();
	const g = $derived(GLYPHS[agent]);
</script>

<svg
	class="ag"
	viewBox="0 0 24 24"
	width={size}
	height={size}
	fill="currentColor"
	aria-hidden="true"
	><path
		d={g.d}
		fill-rule={g.evenodd ? 'evenodd' : 'nonzero'}
		clip-rule={g.evenodd ? 'evenodd' : 'nonzero'}
	/></svg
>

<style>
	.ag {
		flex: none;
		display: block;
	}
</style>
