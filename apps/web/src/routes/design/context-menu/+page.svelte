<script lang="ts">
	// The Workspace context menu on sample surfaces: a rail row, a message with a
	// code block inside it, a terminal, an elevated card. Dev only (+page.ts).
	import '$lib/workspace/workspace.css';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { theme } from '$lib/theme.svelte';
	import {
		SEPARATOR,
		contextMenuTarget,
		selectedText,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import ContextMenu from '$lib/workspace/components/shell/ContextMenu.svelte';
	import Icons, { type IconName } from '$lib/workspace/components/shell/Icons.svelte';
	import SegmentedControl from '$lib/workspace/components/shell/SegmentedControl.svelte';

	const forced = page.url.searchParams.get('theme');
	let shade = $state<'dark' | 'light'>(forced === 'light' ? 'light' : 'dark');
	let last = $state('Nothing chosen yet');
	let pinned = $state(false);
	let subscribed = $state(true);
	let wrap = $state(true);
	let group = $state('Billing');

	$effect(() => {
		document.documentElement.dataset.theme = shade;
	});
	onMount(() => {
		const root = document.documentElement;
		return () => {
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});

	const say = (what: string) => () => {
		last = what;
	};

	const THREADS = ['Fix the retry loop in webhooks', 'Port the billing page', 'Review PR 214'];
	const GROUPS = ['Billing', 'Webhooks', 'Docs'];
	const NEW_ICONS: IconName[] = [
		'bell-off',
		'folder-plus',
		'folder-input',
		'folder-open',
		'history',
		'undo',
		'quote',
		'at-sign',
		'hash',
		'select-all',
		'eraser',
		'ban',
		'log-in',
		'chevrons-down-up',
		'rename',
		'check-check'
	];

	function threadMenu(title: string): ContextMenuInput[] {
		return [
			{ type: 'item', id: 'open-side', label: 'Open beside', icon: 'thread-side', run: say(`Open beside: ${title}`) },
			{ type: 'item', id: 'select', label: 'Select', icon: 'check-square', run: say('Select') },
			SEPARATOR,
			{ type: 'item', id: 'rename', label: 'Rename', icon: 'rename', shortcut: 'F2', run: say('Rename') },
			{
				type: 'item',
				id: 'pin',
				label: pinned ? 'Unpin' : 'Pin',
				icon: 'pin',
				run: () => {
					pinned = !pinned;
					last = pinned ? 'Pinned' : 'Unpinned';
				}
			},
			{
				type: 'item',
				id: 'subscribe',
				label: subscribed ? 'Unsubscribe' : 'Subscribe',
				icon: subscribed ? 'bell-off' : 'bell',
				run: () => {
					subscribed = !subscribed;
					last = subscribed ? 'Subscribed' : 'Unsubscribed';
				}
			},
			{ type: 'item', id: 'done', label: 'Mark done', icon: 'check', run: say('Mark done') },
			SEPARATOR,
			{
				type: 'submenu',
				id: 'move',
				label: 'Move to group',
				icon: 'folder-input',
				items: [
					...GROUPS.map(
						(g): ContextMenuInput => ({
							type: 'item',
							id: `group-${g}`,
							label: g,
							checked: group === g,
							run: () => {
								group = g;
								last = `Moved to ${g}`;
							}
						})
					),
					SEPARATOR,
					// Checked rows above: no icon here, as in the rail.
					{ type: 'item', id: 'new-group', label: 'New group', run: say('New group') }
				]
			},
			{ type: 'item', id: 'goal', label: 'Give it a goal', icon: 'flag', run: say('Give it a goal') },
			{ type: 'item', id: 'copy-link', label: 'Copy link', icon: 'link', run: say('Copy link') },
			{ type: 'item', id: 'delete', label: 'Delete', icon: 'trash', danger: true, run: say('Delete') }
		];
	}

	function messageMenu(_event: MouseEvent, element: Element): ContextMenuInput[] {
		const picked = selectedText(element);
		return [
			picked
				? { type: 'item', id: 'copy-selection', label: 'Copy', icon: 'copy', shortcut: '⌘C', run: say('Copy selection') }
				: { type: 'item', id: 'copy-reply', label: 'Copy reply', icon: 'copy', run: say('Copy reply') },
			picked && { type: 'item', id: 'quote', label: 'Quote in message', icon: 'quote', run: say('Quote') },
			SEPARATOR,
			{ type: 'item', id: 'branch', label: 'Branch from here', icon: 'fork', run: say('Branch') },
			{ type: 'item', id: 'rewind', label: 'Rewind to here', icon: 'history', disabled: true, run: say('Rewind') },
			SEPARATOR,
			{ type: 'item', id: 'find', label: 'Find in thread', icon: 'search', shortcut: '⌘F', run: say('Find') }
		];
	}

	const codeMenu = (): ContextMenuInput[] => [
		{ type: 'header', label: 'apps/web/src/lib/workspace/contextMenuPosition.ts' },
		{ type: 'item', id: 'copy-code', label: 'Copy code', icon: 'copy', run: say('Copy code') },
		{ type: 'item', id: 'run', label: 'Run in terminal', icon: 'terminal', run: say('Run in terminal') },
		SEPARATOR,
		{
			type: 'item',
			id: 'wrap',
			label: 'Wrap lines',
			checked: wrap,
			run: () => {
				wrap = !wrap;
				last = wrap ? 'Wrap on' : 'Wrap off';
			}
		}
	];

	const terminalMenu = (): ContextMenuInput[] => [
		{ type: 'item', id: 'copy', label: 'Copy', shortcut: '⌘C', disabled: true, run: say('Copy') },
		{ type: 'item', id: 'paste', label: 'Paste', shortcut: '⌘V', run: say('Paste') },
		{ type: 'item', id: 'select-all', label: 'Select all', run: say('Select all') },
		SEPARATOR,
		{ type: 'item', id: 'clear', label: 'Clear', run: say('Clear') },
		SEPARATOR,
		{ type: 'item', id: 'new', label: 'New terminal', run: say('New terminal') },
		{ type: 'item', id: 'hide', label: 'Hide terminal', shortcut: '⌘J', run: say('Hide terminal') },
		{ type: 'item', id: 'close', label: 'Close terminal', danger: true, run: say('Close terminal') }
	];

	const cardMenu = (): ContextMenuInput[] => [
		{ type: 'header', label: 'before-deploy' },
		{ type: 'item', id: 'restore', label: 'Restore', icon: 'history', detail: '2.1 GB', run: say('Restore') },
		{ type: 'item', id: 'delete-snap', label: 'Delete snapshot', icon: 'trash', danger: true, run: say('Delete snapshot') }
	];

	const longMenu = (): ContextMenuInput[] =>
		Array.from({ length: 44 }, (_, i): ContextMenuInput => ({
			type: 'item',
			id: `row-${i + 1}`,
			label: `feature/branch-${String(i + 1).padStart(2, '0')}`,
			icon: 'git-branch',
			run: say(`Branch ${i + 1}`)
		}));
</script>

<svelte:head><title>Context menu · Design · repose</title></svelte:head>

<div class="hk ws-root cm" data-theme={shade}>
	<header class="cm-bar">
		<span class="cm-title">Context menu</span>
		<span class="cm-last" data-testid="cm-last">{last}</span>
		<SegmentedControl
			size="xs"
			ariaLabel="Color theme"
			value={shade}
			options={[
				{ value: 'dark' as const, label: 'Dark' },
				{ value: 'light' as const, label: 'Light' }
			]}
			onchange={(v) => (shade = v)}
		/>
	</header>

	<div class="cm-stage">
		<aside class="cm-rail" data-testid="cm-rail">
			<p class="cm-cap">Rail</p>
			{#each THREADS as title (title)}
				<button
					type="button"
					class="cm-thread"
					data-testid="cm-thread"
					use:contextMenuTarget={{ label: 'Thread actions', build: () => threadMenu(title) }}
				>
					<Icons name="message" size={14} />
					<span>{title}</span>
				</button>
			{/each}
			<p class="cm-cap cm-cap--low">Right-click a row. Shift with a right-click opens the browser's menu.</p>
		</aside>

		<main id="main" tabindex="-1" class="cm-canvas" data-testid="cm-canvas">
			<p class="cm-cap">Canvas</p>
			<div class="cm-user">Why does the menu close when I scroll?</div>
			<div
				class="cm-reply"
				data-testid="cm-reply"
				use:contextMenuTarget={{ label: 'Message actions', build: messageMenu }}
			>
				<p>
					The menu belongs to what was under the pointer. Select a few of these words and right-click
					them, or right-click the code block: the inner surface answers first.
				</p>
				<pre
					class="cm-code"
					data-testid="cm-code"
					use:contextMenuTarget={{ label: 'Code block actions', build: codeMenu }}><code>const at = placeContextMenu(pointer, size, viewport);</code></pre>
				<p>
					A field keeps the browser's menu:
					<input class="hk-input cm-input" value="spellcheck, paste" aria-label="Sample field" />
				</p>
			</div>
			<div
				class="cm-term"
				data-testid="cm-term"
				use:contextMenuTarget={{ label: 'Terminal actions', build: terminalMenu }}
			>
				<span>dev@machine:~/app$ pnpm test</span>
				<span>Test Files 2 passed (2)</span>
			</div>
		</main>

		<aside class="cm-side">
			<p class="cm-cap">Elevated card</p>
			<div
				class="cm-card"
				data-testid="cm-card"
				use:contextMenuTarget={{ label: 'Snapshot actions', build: cardMenu }}
			>
				<Icons name="camera" size={14} />
				<span>before-deploy</span>
				<span class="cm-card-meta">2.1 GB</span>
			</div>
			<p class="cm-cap">Tall menu</p>
			<div class="cm-card" data-testid="cm-long" use:contextMenuTarget={longMenu}>
				<Icons name="git-branch" size={14} />
				<span>44 branches</span>
			</div>
			<p class="cm-cap">New icons, 14 px and 16 px</p>
			<div class="cm-icons">
				{#each NEW_ICONS as name (name)}
					<span class="cm-icon" title={name}>
						<Icons {name} size={14} />
						<Icons {name} size={16} />
						<em>{name}</em>
					</span>
				{/each}
			</div>
		</aside>
	</div>

	<ContextMenu />
</div>

<style>
	.cm {
		display: flex;
		flex-direction: column;
	}
	.cm-bar {
		display: flex;
		align-items: center;
		gap: 16px;
		height: var(--ws-header-h);
		padding: 0 16px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}
	.cm-title {
		font-weight: 600;
	}
	.cm-last {
		flex: 1;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
	}
	.cm-stage {
		display: grid;
		grid-template-columns: 264px minmax(0, 1fr) 320px;
		flex: 1;
		min-height: 0;
	}
	.cm-rail {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 12px 8px;
		border-right: 1px solid var(--ws-border-soft);
	}
	.cm-cap {
		margin: 0 0 6px;
		padding: 0 8px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}
	.cm-cap--low {
		margin-top: auto;
	}
	.cm-thread {
		display: flex;
		align-items: center;
		gap: 8px;
		height: 32px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		cursor: pointer;
	}
	.cm-thread span {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.cm-thread:hover {
		background: var(--ws-hover-rail);
	}
	.cm-canvas {
		display: flex;
		flex-direction: column;
		gap: 16px;
		min-width: 0;
		padding: 12px 32px 24px;
		overflow: auto;
		background: var(--ws-canvas-bg);
	}
	.cm-canvas .cm-cap,
	.cm-side .cm-cap {
		padding: 0;
	}
	.cm-user {
		align-self: flex-end;
		max-width: 420px;
		padding: 10px 14px;
		border-radius: var(--ws-radius-lg);
		background: var(--ws-user-bg);
	}
	.cm-reply {
		max-width: 640px;
		line-height: 1.6;
	}
	.cm-reply p {
		margin: 0 0 12px;
	}
	.cm-code {
		margin: 0 0 12px;
		padding: 12px 14px;
		overflow: auto;
		border: 1px solid var(--ws-code-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-code-bg);
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-sm);
	}
	.cm-input {
		width: 200px;
		margin-left: 8px;
	}
	.cm-term {
		display: flex;
		flex-direction: column;
		gap: 4px;
		min-height: 120px;
		margin-top: auto;
		padding: 12px 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-term-bg);
		color: var(--ws-term-fg);
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-sm);
	}
	.cm-side {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 12px 16px;
		overflow: auto;
		border-left: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}
	.cm-card {
		display: flex;
		align-items: center;
		gap: 8px;
		margin-bottom: 12px;
		padding: 10px 12px;
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		font-size: var(--ws-text-md);
	}
	.cm-card-meta {
		margin-left: auto;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}
	.cm-icons {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 6px 12px;
	}
	.cm-icon {
		display: flex;
		align-items: center;
		gap: 8px;
		color: var(--ws-ink);
		font-size: var(--ws-text-xs);
	}
	.cm-icon em {
		color: var(--ws-ink-3);
		font-style: normal;
	}
</style>
