<script module lang="ts">
	export type IconName =
		| 'sidebar'
		| 'search'
		| 'plus'
		| 'diff'
		| 'globe'
		| 'terminal'
		| 'cpu'
		| 'server'
		| 'shield'
		| 'key'
		| 'bolt'
		| 'snowflake'
		| 'clock'
		| 'check'
		| 'check-square'
		| 'x'
		| 'chevron-left'
		| 'chevron-right'
		| 'chevron-down'
		| 'camera'
		| 'download'
		| 'copy'
		| 'external'
		| 'sun'
		| 'moon'
		| 'monitor'
		| 'pin'
		| 'bell'
		| 'archive'
		| 'play'
		| 'pause'
		| 'power'
		| 'stop'
		| 'send'
		| 'paperclip'
		| 'sliders'
		| 'folder'
		| 'file'
		| 'git-branch'
		| 'menu'
		| 'more'
		| 'arrow-up'
		| 'arrow-down'
		| 'arrow-right'
		| 'edit'
		| 'trash'
		| 'refresh'
		| 'alert'
		| 'think'
		| 'fork'
		| 'inbox'
		| 'message'
		| 'info'
		| 'compass'
		| 'layers'
		| 'flag'
		| 'link'
		| 'clipboard'
		| 'maximize'
		| 'minimize'
		| 'panel-expand'
		| 'split'
		| 'eye'
		| 'code'
		| 'lock'
		| 'image'
		| 'table'
		| 'list-tree'
		| 'wrap-text'
		| 'zoom-in'
		| 'zoom-out'
		| 'grid'
		| 'file-text'
		| 'film'
		| 'music'
		| 'braces'
		| 'arrow-left'
		| 'minus'
		| 'chevrons-up-down'
		| 'sidebar-right'
		| 'align-left'
		| 'git-pr'
		| 'slash-cmd'
		| 'dollar-skill'
		| 'square-pen'
		| 'filter'
		| 'fit-width'
		| 'smartphone'
		| 'chevron-up'
		| 'panels'
		| 'thread-side'
		| 'promote'
		| 'scripts'
		| 'keyboard'
		| 'bell-off'
		| 'folder-plus'
		| 'folder-input'
		| 'folder-open'
		| 'history'
		| 'undo'
		| 'quote'
		| 'at-sign'
		| 'hash'
		| 'select-all'
		| 'eraser'
		| 'ban'
		| 'log-in'
		| 'chevrons-down-up'
		| 'rename'
		| 'check-check'
		| 'mic';
</script>

<script lang="ts">
	let {
		name,
		size = 16,
		strokeWidth = 1.5,
		class: className = ''
	}: {
		name: IconName;
		size?: number;
		strokeWidth?: number;
		class?: string;
	} = $props();
</script>

<svg
	viewBox="0 0 16 16"
	width={size}
	height={size}
	fill="none"
	stroke="currentColor"
	stroke-width={strokeWidth}
	stroke-linecap="round"
	stroke-linejoin="round"
	aria-hidden="true"
	class="ws-icon {className}"
>
	{#if name === 'sidebar'}
		<rect x="2" y="2.5" width="12" height="11" rx="1.75" />
		<path d="M5.75 2.5v11" />
	{:else if name === 'search'}
		<circle cx="7.25" cy="7.25" r="4.5" />
		<path d="M10.75 10.75 13.75 13.75" />
	{:else if name === 'plus'}
		<path d="M8 3v10" />
		<path d="M3 8h10" />
	{:else if name === 'diff'}
		<path d="M5 3v4" />
		<path d="M3 5h4" />
		<path d="M9 11h4" />
		<path d="M11.5 3.5 4.5 12.5" />
	{:else if name === 'globe'}
		<circle cx="8" cy="8" r="5.75" />
		<path d="M2.5 8h11" />
		<path d="M8 2.25c1.6 1.55 2.4 3.45 2.4 5.75S9.6 12.2 8 13.75C6.4 12.2 5.6 10.3 5.6 8S6.4 3.8 8 2.25Z" />
	{:else if name === 'scripts'}
		<path d="M2.5 4h11M2.5 8h4.5M2.5 12h4.5" />
		<path d="M10 7.25v5.5L14 10l-4-2.75Z" />
	{:else if name === 'keyboard'}
		<rect x="1.5" y="3.75" width="13" height="8.5" rx="1.75" />
		<path d="M4.25 6.5h.01M6.75 6.5h.01M9.25 6.5h.01M11.75 6.5h.01M5.5 9.5h5" />
	{:else if name === 'terminal'}
		<rect x="2" y="2.75" width="12" height="10.5" rx="1.75" />
		<path d="M4.75 6.25 6.75 8 4.75 9.75" />
		<path d="M8.5 9.75h2.75" />
	{:else if name === 'cpu'}
		<rect x="4.5" y="4.5" width="7" height="7" rx="1" />
		<path d="M6.5 2v2.5M9.5 2v2.5M6.5 11.5V14M9.5 11.5V14M2 6.5h2.5M2 9.5h2.5M11.5 6.5H14M11.5 9.5H14" />
	{:else if name === 'server'}
		<rect x="2.25" y="2.5" width="11.5" height="4.5" rx="1.25" />
		<rect x="2.25" y="9" width="11.5" height="4.5" rx="1.25" />
		<path d="M5 4.75h.01M5 11.25h.01" />
	{:else if name === 'shield'}
		<path d="M8 2 13 3.9v3.8c0 3.05-2.05 5.2-5 6.3-2.95-1.1-5-3.25-5-6.3V3.9L8 2Z" />
	{:else if name === 'key'}
		<circle cx="5.5" cy="8" r="2.75" />
		<path d="M8.25 8H14M11.75 8v2.25M13.75 8v1.75" />
	{:else if name === 'bolt'}
		<path d="M9.2 1.75 3.75 8.75h4l-.95 5.5 5.45-7h-4l.95-5.5Z" />
	{:else if name === 'snowflake'}
		<path d="M8 2v12M2.8 5l10.4 6M13.2 5 2.8 11" />
	{:else if name === 'clock'}
		<circle cx="8" cy="8" r="5.75" />
		<path d="M8 4.75V8l2.25 1.5" />
	{:else if name === 'check'}
		<path d="M3.25 8.25 6.5 11.5 12.75 4.75" />
	{:else if name === 'check-square'}
		<rect x="2.5" y="2.5" width="11" height="11" rx="2.25" />
		<path d="M5.25 8.25 7.25 10.25 10.75 6" />
	{:else if name === 'x'}
		<path d="M4 4l8 8M12 4l-8 8" />
	{:else if name === 'chevron-left'}
		<path d="M10 3.75 5.75 8 10 12.25" />
	{:else if name === 'chevron-right'}
		<path d="M6 3.75 10.25 8 6 12.25" />
	{:else if name === 'chevron-down'}
		<path d="M3.75 6 8 10.25 12.25 6" />
	{:else if name === 'camera'}
		<path d="M2.25 5.25A1.25 1.25 0 0 1 3.5 4h1.6l.95-1.5h3.9l.95 1.5h1.6a1.25 1.25 0 0 1 1.25 1.25v6.5A1.25 1.25 0 0 1 12.5 13h-9a1.25 1.25 0 0 1-1.25-1.25v-6.5Z" />
		<circle cx="8" cy="8.5" r="2.25" />
	{:else if name === 'download'}
		<path d="M8 2.5v8" />
		<path d="M4.75 7.5 8 10.75 11.25 7.5" />
		<path d="M2.75 13h10.5" />
	{:else if name === 'copy'}
		<rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
		<path d="M10.5 5.5V4a1.5 1.5 0 0 0-1.5-1.5H4A1.5 1.5 0 0 0 2.5 4v5A1.5 1.5 0 0 0 4 10.5h1.5" />
	{:else if name === 'external'}
		<path d="M9.5 2.5h4v4" />
		<path d="M7.5 8.5 13.5 2.5" />
		<path d="M12 9v3a1.5 1.5 0 0 1-1.5 1.5h-6A1.5 1.5 0 0 1 3 12V6a1.5 1.5 0 0 1 1.5-1.5h3" />
	{:else if name === 'sun'}
		<circle cx="8" cy="8" r="2.75" />
		<path d="M8 1.75v1.5M8 12.75v1.5M1.75 8h1.5M12.75 8h1.5M3.6 3.6l1.05 1.05M11.35 11.35l1.05 1.05M12.4 3.6l-1.05 1.05M4.65 11.35 3.6 12.4" />
	{:else if name === 'moon'}
		<path d="M12.75 9.75A5 5 0 0 1 6.25 3.25a5.5 5.5 0 1 0 6.5 6.5Z" />
	{:else if name === 'monitor'}
		<rect x="2" y="2.75" width="12" height="8.25" rx="1.5" />
		<path d="M5.5 13.5h5M8 11v2.5" />
	{:else if name === 'pin'}
		<path d="M9.75 2.5 13.5 6.25 11.25 8.5l-.75 2.25-5.25-5.25L7.5 4.75 9.75 2.5Z" />
		<path d="M6.25 9.75 2.5 13.5" />
	{:else if name === 'bell'}
		<path d="M4 11.25V7a4 4 0 0 1 8 0v4.25l1.25 1.5H2.75L4 11.25Z" />
		<path d="M6.5 14.25a1.6 1.6 0 0 0 3 0" />
	{:else if name === 'archive'}
		<rect x="2" y="2.75" width="12" height="2.75" rx="0.75" />
		<path d="M3.25 5.5v7a1.25 1.25 0 0 0 1.25 1.25h7a1.25 1.25 0 0 0 1.25-1.25v-7" />
		<path d="M6.5 8.5h3" />
	{:else if name === 'play'}
		<path d="M4.75 3.25 12.5 8l-7.75 4.75V3.25Z" />
	{:else if name === 'pause'}
		<path d="M5.75 3.5v9M10.25 3.5v9" />
	{:else if name === 'power'}
		<path d="M8 2.25v5" />
		<path d="M4.6 4.6a5 5 0 1 0 6.8 0" />
	{:else if name === 'stop'}
		<rect x="4" y="4" width="8" height="8" rx="1.25" fill="currentColor" stroke="none" />
	{:else if name === 'send'}
		<path d="M8 12.75V3.25" />
		<path d="M4.25 7 8 3.25 11.75 7" />
	{:else if name === 'paperclip'}
		<path d="M11.75 7.25 6.8 12.2a2.5 2.5 0 0 1-3.55-3.55l5.65-5.65a1.65 1.65 0 0 1 2.35 2.35L5.6 11a.85.85 0 0 1-1.2-1.2l4.95-4.95" />
	{:else if name === 'sliders'}
		<path d="M2.5 4.5h3.5M9.5 4.5h4M2.5 8h7.5M13 8h.5M2.5 11.5h2M7.5 11.5h6" />
		<circle cx="7.75" cy="4.5" r="1.4" />
		<circle cx="11.5" cy="8" r="1.4" />
		<circle cx="6" cy="11.5" r="1.4" />
	{:else if name === 'folder'}
		<path d="M2.25 4.5A1.25 1.25 0 0 1 3.5 3.25h2.8l1.4 1.5h4.8a1.25 1.25 0 0 1 1.25 1.25v5.5a1.25 1.25 0 0 1-1.25 1.25h-9a1.25 1.25 0 0 1-1.25-1.25v-7Z" />
	{:else if name === 'file'}
		<path d="M4 2.25h5l3.25 3.25v8.25H4V2.25Z" />
		<path d="M9 2.25V5.5h3.25" />
	{:else if name === 'git-branch'}
		<circle cx="4.75" cy="3.75" r="1.5" />
		<circle cx="4.75" cy="12.25" r="1.5" />
		<circle cx="11.25" cy="5.75" r="1.5" />
		<path d="M4.75 5.25v5.5" />
		<path d="M11.25 7.25c0 2-1.5 3-6.5 3" />
	{:else if name === 'menu'}
		<path d="M2.5 4.5h11M2.5 8h11M2.5 11.5h11" />
	{:else if name === 'more'}
		<circle cx="3.5" cy="8" r="1.15" fill="currentColor" stroke="none" />
		<circle cx="8" cy="8" r="1.15" fill="currentColor" stroke="none" />
		<circle cx="12.5" cy="8" r="1.15" fill="currentColor" stroke="none" />
	{:else if name === 'arrow-up'}
		<path d="M8 12.75v-9.5M4.5 6.75 8 3.25l3.5 3.5" />
	{:else if name === 'arrow-down'}
		<path d="M8 3.25v9.5M4.5 9.25 8 12.75l3.5-3.5" />
	{:else if name === 'arrow-right'}
		<path d="M3.25 8h9.5M9.25 4.5 12.75 8l-3.5 3.5" />
	{:else if name === 'edit'}
		<path d="M10.75 2.75 13.25 5.25 5.75 12.75H3.25v-2.5l7.5-7.5Z" />
	{:else if name === 'trash'}
		<path d="M3 4.5h10M6 4.5V3.25a.75.75 0 0 1 .75-.75h2.5a.75.75 0 0 1 .75.75V4.5M4.5 4.5l.65 8.25a1 1 0 0 0 1 .95h3.7a1 1 0 0 0 1-.95L11.5 4.5" />
	{:else if name === 'refresh'}
		<path d="M13 4v3.25H9.75" />
		<path d="M12.6 7.25A4.9 4.9 0 1 0 12.2 10.7" />
	{:else if name === 'alert'}
		<circle cx="8" cy="8" r="5.75" />
		<path d="M8 5.25v3.25M8 10.75h.01" />
	{:else if name === 'think'}
		<circle cx="8" cy="8" r="5.5" stroke-dasharray="2 2.5" />
		<circle cx="8" cy="8" r="1.5" />
	{:else if name === 'fork'}
		<circle cx="4.75" cy="3.75" r="1.4" />
		<circle cx="11.25" cy="3.75" r="1.4" />
		<circle cx="8" cy="12.25" r="1.4" />
		<path d="M4.75 5.15c0 2 3.25 2.1 3.25 4.2v1.5M11.25 5.15c0 2-3.25 2.1-3.25 4.2" />
	{:else if name === 'inbox'}
		<path d="M2.5 9.25V4a1.5 1.5 0 0 1 1.5-1.5h8A1.5 1.5 0 0 1 13.5 4v5.25" />
		<path d="M2.5 9.25h3.1l1.1 1.75h2.6l1.1-1.75h3.1V12a1.5 1.5 0 0 1-1.5 1.5H4A1.5 1.5 0 0 1 2.5 12V9.25Z" />
	{:else if name === 'message'}
		<path d="M3 4.25A1.75 1.75 0 0 1 4.75 2.5h6.5A1.75 1.75 0 0 1 13 4.25v5.5a1.75 1.75 0 0 1-1.75 1.75H6.5L3.25 13.75V11.5A1.75 1.75 0 0 1 3 9.75v-5.5Z" />
	{:else if name === 'info'}
		<circle cx="8" cy="8" r="5.75" />
		<path d="M8 7.25v3.5M8 5.25h.01" />
	{:else if name === 'compass'}
		<circle cx="8" cy="8" r="5.75" />
		<polygon points="10.5,5.5 9,9 5.5,10.5 7,7" />
	{:else if name === 'flag'}
		<path d="M3.75 14V2.5" />
		<path d="M3.75 3h8l-1.9 2.75L11.75 8.5h-8" />
	{:else if name === 'layers'}
		<path d="M8 2.25 13.5 5.5 8 8.75 2.5 5.5 8 2.25Z" />
		<path d="M2.5 8.5 8 11.75 13.5 8.5" />
		<path d="M2.5 11.25 8 14.25 13.5 11.25" />
	{:else if name === 'link'}
		<path d="M6.75 9.25 9.25 6.75" />
		<path d="M8.5 5.25 9.75 4a2.3 2.3 0 0 1 3.25 3.25L11.75 8.5" />
		<path d="M7.5 10.75 6.25 12A2.3 2.3 0 0 1 3 8.75L4.25 7.5" />
	{:else if name === 'clipboard'}
		<rect x="3.25" y="3.25" width="9.5" height="11" rx="1.5" />
		<path d="M6 2h4a.75.75 0 0 1 .75.75V4a.75.75 0 0 1-.75.75H6A.75.75 0 0 1 5.25 4V2.75A.75.75 0 0 1 6 2Z" />
		<path d="M5.75 7.5h4.5M5.75 10.25h3.25" />
	{:else if name === 'maximize'}
		<path d="M9.5 2.5h4v4" />
		<path d="M13.5 2.5 9 7" />
		<path d="M6.5 13.5h-4v-4" />
		<path d="M2.5 13.5 7 9" />
	{:else if name === 'minimize'}
		<path d="M9.5 6.5h4M9.5 6.5v-4M13.5 2.5 9.5 6.5" />
		<path d="M6.5 9.5h-4M6.5 9.5v4M2.5 13.5 6.5 9.5" />
	{:else if name === 'panel-expand'}
		<rect x="2" y="2.75" width="12" height="10.5" rx="1.75" />
		<path d="M5.5 2.75v10.5M10.75 6 8.5 8l2.25 2" />
	{:else if name === 'split'}
		<rect x="2" y="2.75" width="12" height="10.5" rx="1.75" />
		<path d="M8 2.75v10.5" />
	{:else if name === 'eye'}
		<path d="M1.75 8s2.25-4 6.25-4 6.25 4 6.25 4-2.25 4-6.25 4-6.25-4-6.25-4Z" />
		<circle cx="8" cy="8" r="1.75" />
	{:else if name === 'code'}
		<path d="M5.5 4.75 2.25 8l3.25 3.25" />
		<path d="M10.5 4.75 13.75 8l-3.25 3.25" />
		<path d="M9 3.25 7 12.75" />
	{:else if name === 'lock'}
		<rect x="3.25" y="7.25" width="9.5" height="6.5" rx="1.5" />
		<path d="M5.25 7.25V5.25a2.75 2.75 0 0 1 5.5 0v2" />
	{:else if name === 'image'}
		<rect x="2.25" y="2.75" width="11.5" height="10.5" rx="1.5" />
		<circle cx="5.75" cy="6" r="1.1" />
		<path d="M2.5 11.25 6 8l2.5 2.25 2-1.75 3 2.75" />
	{:else if name === 'table'}
		<rect x="2.25" y="2.75" width="11.5" height="10.5" rx="1.5" />
		<path d="M2.25 6.25h11.5M2.25 9.75h11.5M6.25 6.25v7" />
	{:else if name === 'list-tree'}
		<path d="M3 3.25v8.5h3" />
		<path d="M3 7.5h3" />
		<path d="M7.5 3.25h5.5M7.5 7.5h5.5M7.5 11.75h5.5" />
	{:else if name === 'wrap-text'}
		<path d="M2.5 4h11" />
		<path d="M2.5 8h8.25a2 2 0 1 1 0 4H8.5" />
		<path d="M10 10.5 8.5 12l1.5 1.5" />
		<path d="M2.5 12h3" />
	{:else if name === 'zoom-in'}
		<circle cx="7.25" cy="7.25" r="4.5" />
		<path d="M10.75 10.75 13.75 13.75" />
		<path d="M7.25 5.25v4M5.25 7.25h4" />
	{:else if name === 'zoom-out'}
		<circle cx="7.25" cy="7.25" r="4.5" />
		<path d="M10.75 10.75 13.75 13.75" />
		<path d="M5.25 7.25h4" />
	{:else if name === 'grid'}
		<rect x="2.5" y="2.5" width="4.5" height="4.5" rx="1" />
		<rect x="9" y="2.5" width="4.5" height="4.5" rx="1" />
		<rect x="2.5" y="9" width="4.5" height="4.5" rx="1" />
		<rect x="9" y="9" width="4.5" height="4.5" rx="1" />
	{:else if name === 'file-text'}
		<path d="M4 2.25h5l3.25 3.25v8.25H4V2.25Z" />
		<path d="M9 2.25V5.5h3.25" />
		<path d="M6 8.25h4M6 10.75h3" />
	{:else if name === 'film'}
		<rect x="2.25" y="3" width="11.5" height="10" rx="1.5" />
		<path d="M5 3v10M11 3v10M2.25 6.25H5M2.25 9.75H5M11 6.25h2.75M11 9.75h2.75" />
	{:else if name === 'music'}
		<path d="M6.5 12.25V4.25l6.5-1.5v8" />
		<circle cx="4.75" cy="12.25" r="1.75" />
		<circle cx="11.25" cy="10.75" r="1.75" />
	{:else if name === 'braces'}
		<path d="M5.75 2.75c-1.1 0-1.5.6-1.5 1.5v2c0 .9-.4 1.5-1.25 1.75.85.25 1.25.85 1.25 1.75v2c0 .9.4 1.5 1.5 1.5" />
		<path d="M10.25 2.75c1.1 0 1.5.6 1.5 1.5v2c0 .9.4 1.5 1.25 1.75-.85.25-1.25.85-1.25 1.75v2c0 .9-.4 1.5-1.5 1.5" />
	{:else if name === 'chevron-up'}
		<path d="M3.75 10 8 5.75 12.25 10" />
	{:else if name === 'panels'}
		<rect x="2" y="2.75" width="12" height="10.5" rx="1.75" />
		<path d="M9.75 2.75v10.5M2 9.5h7.75" />
	{:else if name === 'thread-side'}
		<rect x="2" y="2.75" width="12" height="10.5" rx="1.75" />
		<path d="M7.5 2.75v10.5M9.75 6.25h2M9.75 8.5h2" />
	{:else if name === 'promote'}
		<rect x="2" y="2.75" width="12" height="10.5" rx="1.75" />
		<path d="M10.5 2.75v10.5M8.25 8h-4M5.75 6.25 4 8l1.75 1.75" />
	{:else if name === 'arrow-left'}
		<path d="M12.75 8h-9.5M6.75 4.5 3.25 8l3.5 3.5" />
	{:else if name === 'minus'}
		<path d="M3.25 8h9.5" />
	{:else if name === 'chevrons-up-down'}
		<path d="M5.25 6.25 8 3.5l2.75 2.75" />
		<path d="M5.25 9.75 8 12.5l2.75-2.75" />
	{:else if name === 'sidebar-right'}
		<rect x="2" y="2.5" width="12" height="11" rx="1.75" />
		<path d="M10.25 2.5v11" />
	{:else if name === 'align-left'}
		<path d="M2.5 4h11M2.5 8h7.5M2.5 12h9.5" />
	{:else if name === 'git-pr'}
		<circle cx="4.5" cy="3.75" r="1.5" />
		<circle cx="4.5" cy="12.25" r="1.5" />
		<circle cx="11.5" cy="12.25" r="1.5" />
		<path d="M4.5 5.25v5.5" />
		<path d="M8.5 3.75h1.5a1.5 1.5 0 0 1 1.5 1.5v5.5" />
		<path d="M9.75 2.5 8.25 3.75 9.75 5" />
	{:else if name === 'slash-cmd'}
		<path d="M10.25 3.25 5.75 12.75" />
	{:else if name === 'dollar-skill'}
		<path d="M8 2.5v1.35M8 12.15v1.35" />
		<path d="M10.5 5.35c0-.9-.95-1.5-2.5-1.5s-2.5.6-2.5 1.5c0 1.25 1.15 1.6 2.5 1.95 1.35.35 2.5.7 2.5 1.95 0 .95-1 1.6-2.5 1.6s-2.5-.65-2.5-1.6" />
	{:else if name === 'square-pen'}
		<path d="M8.5 2.75H4A1.5 1.5 0 0 0 2.5 4.25v7.75A1.5 1.5 0 0 0 4 13.5h7.75a1.5 1.5 0 0 0 1.5-1.5V7.5" />
		<path d="M11.6 2.55a1.25 1.25 0 0 1 1.85 1.7L8 9.75l-2.35.6.6-2.35 5.35-5.45Z" />
	{:else if name === 'filter'}
		<path d="M2.5 3.5h11L9.25 8.5v4l-2.5 1.25V8.5L2.5 3.5Z" />
	{:else if name === 'fit-width'}
		<path d="M2.5 3.5v9M13.5 3.5v9M5 8h6M6.8 6.2 5 8l1.8 1.8M9.2 6.2 11 8l-1.8 1.8" />
	{:else if name === 'smartphone'}
		<rect x="4.5" y="1.75" width="7" height="12.5" rx="1.4" />
		<path d="M7.25 11.75h1.5" />
	{:else if name === 'bell-off'}
		<path d="M4 11.25V7a4 4 0 0 1 8 0v4.25l1.25 1.5H2.75L4 11.25Z" />
		<path d="M6.5 14.25a1.6 1.6 0 0 0 3 0" />
		<path d="M2.5 2.5 13.5 13.5" />
	{:else if name === 'folder-plus'}
		<path d="M2.25 4.5A1.25 1.25 0 0 1 3.5 3.25h2.8l1.4 1.5h4.8a1.25 1.25 0 0 1 1.25 1.25v5.5a1.25 1.25 0 0 1-1.25 1.25h-9a1.25 1.25 0 0 1-1.25-1.25v-7Z" />
		<path d="M8 7v3.5M6.25 8.75h3.5" />
	{:else if name === 'folder-input'}
		<path d="M2.25 4.5A1.25 1.25 0 0 1 3.5 3.25h2.8l1.4 1.5h4.8a1.25 1.25 0 0 1 1.25 1.25v5.5a1.25 1.25 0 0 1-1.25 1.25h-9a1.25 1.25 0 0 1-1.25-1.25v-7Z" />
		<path d="M5.5 8.75h4.75M8.75 7.25l1.5 1.5-1.5 1.5" />
	{:else if name === 'folder-open'}
		<path d="M2.25 12V4.5c0-.69.56-1.25 1.25-1.25h2.8l1.4 1.5h4.05c.69 0 1.25.56 1.25 1.25v1.25" />
		<path d="M2.25 12.75 4.1 8.1c.15-.37.5-.6.9-.6h8.4c.55 0 .92.56.7 1.06l-1.5 3.58c-.16.37-.52.61-.92.61H2.25Z" />
	{:else if name === 'history'}
		<path d="M2.5 8A5.5 5.5 0 1 0 8 2.5c-1.56 0-3 .62-4.07 1.66L2.5 5.5" />
		<path d="M2.5 2.75V5.5h2.75" />
		<path d="M8 5.25V8l2 1.25" />
	{:else if name === 'undo'}
		<path d="M3 6.5h6.25a3.25 3.25 0 0 1 0 6.5H6.5" />
		<path d="M5.5 4 3 6.5 5.5 9" />
	{:else if name === 'quote'}
		<path d="M3.25 3.5v9" />
		<path d="M6.25 5h6.5M6.25 8h6.5M6.25 11h4" />
	{:else if name === 'at-sign'}
		<circle cx="8" cy="8" r="2.5" />
		<path d="M10.5 5.5v3.4a1.75 1.75 0 0 0 3.5 0V8a6 6 0 1 0-2.4 4.8" />
	{:else if name === 'hash'}
		<path d="M6.25 2.75 5 13.25M11 2.75 9.75 13.25M3 6h10.25M2.75 10H13" />
	{:else if name === 'select-all'}
		<rect x="2.5" y="2.5" width="11" height="11" rx="2" stroke-dasharray="2.2 2.2" />
		<rect x="5.75" y="5.75" width="4.5" height="4.5" rx="0.75" />
	{:else if name === 'eraser'}
		<path d="M5 13.5 2.6 11.1a1.4 1.4 0 0 1 0-2l6.1-6.1a1.4 1.4 0 0 1 2 0l3 3a1.4 1.4 0 0 1 0 2L8.7 13.5" />
		<path d="M13.5 13.5H5" />
		<path d="M5.1 6.6 9.9 11.4" />
	{:else if name === 'ban'}
		<circle cx="8" cy="8" r="5.75" />
		<path d="M3.95 3.95 12.05 12.05" />
	{:else if name === 'log-in'}
		<path d="M9.5 2.75h2.25A1.25 1.25 0 0 1 13 4v8a1.25 1.25 0 0 1-1.25 1.25H9.5" />
		<path d="M2.75 8h6.5" />
		<path d="M6.75 5.5 9.25 8l-2.5 2.5" />
	{:else if name === 'chevrons-down-up'}
		<path d="M5.25 3.5 8 6.25l2.75-2.75" />
		<path d="M5.25 12.5 8 9.75l2.75 2.75" />
	{:else if name === 'rename'}
		<path d="M8 3v10M6.25 3h3.5M6.25 13h3.5" />
		<path d="M5 5.5H3.25A1.25 1.25 0 0 0 2 6.75v2.5a1.25 1.25 0 0 0 1.25 1.25H5M11 5.5h1.75A1.25 1.25 0 0 1 14 6.75v2.5a1.25 1.25 0 0 1-1.25 1.25H11" />
	{:else if name === 'check-check'}
		<path d="M1.75 8.5 4.75 11.5 10.75 4.75" />
		<path d="M8.6 10.6 9.5 11.5l4.75-5.25" />
	{:else if name === 'mic'}
		<rect x="5.75" y="2" width="4.5" height="7.25" rx="2.25" />
		<path d="M3.25 7.75a4.75 4.75 0 0 0 9.5 0" />
		<path d="M8 12.5V14.5M5.75 14.5h4.5" />
	{/if}
</svg>

<style>
	.ws-icon {
		display: inline-block;
		flex: none;
		vertical-align: middle;
	}
</style>
