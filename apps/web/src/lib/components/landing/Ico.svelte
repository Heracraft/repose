<!--
  The product surface's small glyphs (the hero's stage, 01's artifacts, the
  host telemetry): 16px strokes in the current colour, the shapes
  Workspace's own icons use. Decorative: the word beside each says it.
-->
<script lang="ts" module>
	const PATHS = {
		bolt: 'M9.2 1.75 3.5 9h3.9l-.9 5.25L12.5 7H8.4z',
		clock: 'M8 14.25A6.25 6.25 0 1 0 8 1.75a6.25 6.25 0 0 0 0 12.5zM8 4.5V8l2.25 1.5',
		key: 'M6.1 10.4a3 3 0 1 1 1.9-1.9l5.75 0v2.25h-1.9v1.5H9.9v-1.85z',
		check: 'M3.25 8.5 6.5 11.5l6.25-7',
		x: 'M4 4l8 8M12 4l-8 8',
		file: 'M4.25 1.75h4.5l3 3v9.5h-7.5zM8.5 1.75v3.25h3.25',
		pencil: 'M2.75 13.25l.6-2.9 7.2-7.2 2.3 2.3-7.2 7.2zM9.4 4.3l2.3 2.3',
		term: 'M2.25 3.25h11.5v9.5H2.25zM4.75 6.5 6.75 8l-2 1.5M8.25 9.75h2.75',
		globe:
			'M8 14.25A6.25 6.25 0 1 0 8 1.75a6.25 6.25 0 0 0 0 12.5zM1.75 8h12.5M8 1.75c2 1.9 2 10.6 0 12.5M8 1.75c-2 1.9-2 10.6 0 12.5',
		cloud: 'M4.9 12.25h6.6a2.7 2.7 0 0 0 .4-5.37 3.7 3.7 0 0 0-7.2-.9 3.15 3.15 0 0 0 .2 6.27z',
		mac: 'M2.25 3h11.5v7.5H2.25zM6 13.25h4M8 10.5v2.75',
		server: 'M2.25 2.75h11.5v4.5H2.25zM2.25 8.75h11.5v4.5H2.25zM4.5 5h.01M4.5 11h.01',
		phone: 'M5 1.75h6v12.5H5zM7.25 12.25h1.5',
		plus: 'M8 3.25v9.5M3.25 8h9.5',
		chev: 'M6 4l4 4-4 4',
		down: 'M4 6l4 4 4-4',
		pr: 'M4.25 5.5v5M4.25 5.5a1.5 1.5 0 1 0 0-3 1.5 1.5 0 0 0 0 3zM4.25 13.5a1.5 1.5 0 1 0 0-3 1.5 1.5 0 0 0 0 3zM11.75 13.5a1.5 1.5 0 1 0 0-3 1.5 1.5 0 0 0 0 3zM11.75 10.5V7.25a2 2 0 0 0-2-2H8M9.5 3.5 7.75 5.25 9.5 7',
		undo: 'M5.5 3 2.75 5.75 5.5 8.5M2.75 5.75h6.5a4 4 0 0 1 0 8H6',
		chart: 'M2.25 13.25h11.5M4.5 10.5V7.5M8 10.5V3.5M11.5 10.5V6',
		reload: 'M13.75 8A5.75 5.75 0 1 1 8 2.25c1.6 0 3.1.65 4.2 1.75l1.55 1.5M13.75 2.25V5.5H10.5',
		external: 'M9.25 2.75h4v4M13.25 2.75 7.5 8.5M11.5 9.5v3.75H2.75V4.5H6.5',
		folder: 'M2.25 12.75v-9h3.9l1.5 1.75h6.1v7.25z',
		disk: 'M2.75 4.5c0-1.1 2.35-2 5.25-2s5.25.9 5.25 2-2.35 2-5.25 2-5.25-.9-5.25-2zM2.75 4.5v7c0 1.1 2.35 2 5.25 2s5.25-.9 5.25-2v-7M2.75 8c0 1.1 2.35 2 5.25 2s5.25-.9 5.25-2'
	} as const;
	export type IcoName = keyof typeof PATHS;
</script>

<script lang="ts">
	let { name, size = 14 }: { name: IcoName; size?: number } = $props();
</script>

<svg
	class="ico"
	viewBox="0 0 16 16"
	width={size}
	height={size}
	fill="none"
	stroke="currentColor"
	stroke-width="1.35"
	stroke-linecap="round"
	stroke-linejoin="round"
	aria-hidden="true"><path d={PATHS[name]} /></svg
>

<style>
	.ico {
		flex: none;
		display: block;
	}
</style>
