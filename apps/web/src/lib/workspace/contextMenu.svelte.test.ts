import { flushSync, mount, tick, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ContextMenu from './components/shell/ContextMenu.svelte';
import {
	SEPARATOR,
	contextMenuAnchor,
	contextMenuStore,
	contextMenuTarget,
	hasEnabledItem,
	isKeyboardContextMenu,
	normalizeContextMenu,
	openContextMenu,
	resolveContextMenuTarget,
	selectedText,
	shouldDeferToNativeContextMenu,
	type ContextMenuInput,
	type ContextMenuItem
} from './contextMenu.svelte';
import { workspaceStore } from './store.svelte';
import { transientOverlayRegistry } from './transientOverlay.svelte';

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => path }));
// The menu reads four fields of the store, to close when the user goes elsewhere.
vi.mock('$lib/workspace/store.svelte', () => {
	class FakeStore {
		activeThreadId = $state<string | null>('t1');
		activeMachineSlug = $state<string | null>('m1');
		draftNewThread = $state(false);
		goalListOpen = $state(false);
		threads = [];
	}
	return { workspaceStore: new FakeStore() };
});

function item(id: string, extra: Partial<ContextMenuItem> = {}): ContextMenuItem {
	return { type: 'item', id, label: id, run: () => {}, ...extra };
}

function rightClick(target: Element, init: MouseEventInit = {}): MouseEvent {
	const event = new MouseEvent('contextmenu', {
		bubbles: true,
		cancelable: true,
		button: 2,
		clientX: 100,
		clientY: 120,
		...init
	});
	target.dispatchEvent(event);
	return event;
}

/** A `contextmenu` event that has a target but was not dispatched. */
function eventAt(target: Element, init: MouseEventInit = {}): MouseEvent {
	const event = new MouseEvent('contextmenu', {
		bubbles: true,
		cancelable: true,
		button: 2,
		...init
	});
	Object.defineProperty(event, 'target', { value: target });
	return event;
}

function el(html: string): HTMLElement {
	const host = document.createElement('div');
	host.innerHTML = html;
	document.body.appendChild(host);
	return host.firstElementChild as HTMLElement;
}

function key(name: string, init: KeyboardEventInit = {}): KeyboardEvent {
	const event = new KeyboardEvent('keydown', { key: name, bubbles: true, cancelable: true, ...init });
	window.dispatchEvent(event);
	flushSync();
	return event;
}

const types = (entries: readonly ContextMenuInput[]) =>
	normalizeContextMenu(entries).map((e) => (e.type === 'item' ? e.id : e.type));

let app: ReturnType<typeof mount> | undefined;

afterEach(() => {
	contextMenuStore.close();
	transientOverlayRegistry.reset();
	// jsdom tells the window it lost the focus when a focused element is removed. A browser does not.
	if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
	if (app) void unmount(app);
	app = undefined;
	document.body.innerHTML = '';
	vi.restoreAllMocks();
});

describe('normalizeContextMenu', () => {
	it('drops the entries a false condition left out', () => {
		expect(types([false, item('a'), null, undefined, '', 0, item('b')])).toEqual(['a', 'b']);
	});

	it('keeps no separator first, last or doubled', () => {
		expect(
			types([SEPARATOR, item('a'), SEPARATOR, SEPARATOR, item('b'), SEPARATOR])
		).toEqual(['a', 'separator', 'b']);
	});

	it('drops a separator between two groups when one of them is empty', () => {
		expect(types([item('a'), SEPARATOR, false, SEPARATOR, item('b')])).toEqual([
			'a',
			'separator',
			'b'
		]);
	});

	it('keeps a header over rows and drops one over nothing', () => {
		expect(types([{ type: 'header', label: 'main.ts' }, item('a')])).toEqual(['header', 'a']);
		expect(types([{ type: 'header', label: 'main.ts' }])).toEqual([]);
		expect(types([item('a'), SEPARATOR, { type: 'header', label: 'x' }, SEPARATOR])).toEqual(['a']);
		expect(types([{ type: 'header', label: '  ' }, item('a')])).toEqual(['a']);
	});

	it('sets the rows that delete apart with a hairline', () => {
		expect(types([item('a'), item('del', { danger: true })])).toEqual(['a', 'separator', 'del']);
		expect(types([item('a'), SEPARATOR, item('del', { danger: true })])).toEqual([
			'a',
			'separator',
			'del'
		]);
		expect(types([item('del', { danger: true }), item('a')])).toEqual(['del', 'separator', 'a']);
		expect(types([item('d1', { danger: true }), item('d2', { danger: true })])).toEqual([
			'd1',
			'd2'
		]);
	});

	it('drops a submenu with no rows and cleans the rows of one it keeps', () => {
		const out = normalizeContextMenu([
			{ type: 'submenu', label: 'Empty', items: [false, SEPARATOR] },
			{ type: 'submenu', label: 'Move', items: [SEPARATOR, item('x'), SEPARATOR] }
		]);
		expect(out).toHaveLength(1);
		expect(out[0].type === 'submenu' && out[0].items.map((e) => e.type)).toEqual(['item']);
	});

	it('drops a row without a label', () => {
		expect(types([item('a', { label: ' ' }), item('b')])).toEqual(['b']);
	});
});

describe('hasEnabledItem', () => {
	it('is false for no rows, for disabled rows and for headers and separators alone', () => {
		expect(hasEnabledItem([])).toBe(false);
		expect(hasEnabledItem([item('a', { disabled: true })])).toBe(false);
		expect(hasEnabledItem([{ type: 'header', label: 'x' }, SEPARATOR])).toBe(false);
	});

	it('looks inside submenus', () => {
		const sub = (disabled: boolean, inner: boolean) =>
			normalizeContextMenu([
				{ type: 'submenu', label: 's', disabled, items: [item('x', { disabled: inner })] }
			]);
		expect(hasEnabledItem(sub(false, false))).toBe(true);
		expect(hasEnabledItem(sub(true, false))).toBe(false);
		expect(hasEnabledItem(sub(false, true))).toBe(false);
	});
});

describe('shouldDeferToNativeContextMenu', () => {
	it('leaves a Shift right-click to the browser, whatever the options', () => {
		const target = el('<div></div>');
		expect(shouldDeferToNativeContextMenu(eventAt(target, { shiftKey: true }))).toBe(true);
		expect(
			shouldDeferToNativeContextMenu(eventAt(target, { shiftKey: true }), {
				allowEditable: true,
				allowTouch: true
			})
		).toBe(true);
		expect(shouldDeferToNativeContextMenu(eventAt(target))).toBe(false);
	});

	it('does not read Shift+F10 as the escape hatch: Shift is part of that key', () => {
		const target = el('<button>x</button>');
		const byKey = eventAt(target, { shiftKey: true, button: 0 });
		expect(isKeyboardContextMenu(byKey)).toBe(true);
		expect(shouldDeferToNativeContextMenu(byKey)).toBe(false);
	});

	it('leaves fields to the browser unless the surface asks for them', () => {
		for (const html of [
			'<input />',
			'<textarea></textarea>',
			'<select><option>a</option></select>',
			'<div contenteditable="true"><b>x</b></div>',
			'<div contenteditable><b>x</b></div>'
		]) {
			const field = el(html);
			const target = field.querySelector('b') ?? field;
			expect(shouldDeferToNativeContextMenu(eventAt(target)), html).toBe(true);
			expect(shouldDeferToNativeContextMenu(eventAt(target), { allowEditable: true }), html).toBe(
				false
			);
		}
		expect(
			shouldDeferToNativeContextMenu(eventAt(el('<div contenteditable="false">x</div>')))
		).toBe(false);
	});

	it('leaves a long press to the browser unless the surface asks for it', () => {
		const target = el('<div></div>');
		const press = eventAt(target, { button: 0 });
		Object.defineProperty(press, 'pointerType', { value: 'touch' });
		expect(shouldDeferToNativeContextMenu(press)).toBe(true);
		expect(shouldDeferToNativeContextMenu(press, { allowTouch: true })).toBe(false);
	});

	it('leaves the click to the browser when no row can be chosen', () => {
		const target = el('<div></div>');
		expect(shouldDeferToNativeContextMenu(eventAt(target), { entries: [] })).toBe(true);
		expect(
			shouldDeferToNativeContextMenu(eventAt(target), {
				entries: normalizeContextMenu([item('a', { disabled: true })])
			})
		).toBe(true);
		expect(
			shouldDeferToNativeContextMenu(eventAt(target), { entries: normalizeContextMenu([item('a')]) })
		).toBe(false);
	});

	it('leaves a click inside a modal dialog to the browser, and answers in one that is not modal', () => {
		const dialog = el('<dialog open><p>x</p></dialog>');
		const inside = dialog.querySelector('p')!;
		// jsdom has no :modal. A browser answers it; the stub stands in for showModal() and show().
		const matches = vi.spyOn(dialog, 'matches');
		matches.mockReturnValue(true);
		expect(shouldDeferToNativeContextMenu(eventAt(inside))).toBe(true);
		matches.mockReturnValue(false);
		expect(shouldDeferToNativeContextMenu(eventAt(inside))).toBe(false);
	});
});

describe('isKeyboardContextMenu and contextMenuAnchor', () => {
	it('tells the Menu key from a mouse, a Ctrl click and a long press', () => {
		const target = el('<button>x</button>');
		expect(isKeyboardContextMenu(eventAt(target, { button: 2 }))).toBe(false);
		expect(isKeyboardContextMenu(eventAt(target, { button: 0, ctrlKey: true }))).toBe(false);
		expect(isKeyboardContextMenu(eventAt(target, { button: 0 }))).toBe(true);
		const mouse = eventAt(target, { button: 0 });
		Object.defineProperty(mouse, 'pointerType', { value: 'mouse' });
		expect(isKeyboardContextMenu(mouse)).toBe(false);
	});

	it('reads the Menu key as Chromium and Firefox report it', () => {
		const target = el('<button>x</button>');
		// Chromium, measured: button -1, pointerType "mouse", no Shift even for Shift+F10.
		const chromium = eventAt(target, { button: -1 });
		Object.defineProperty(chromium, 'pointerType', { value: 'mouse' });
		expect(isKeyboardContextMenu(chromium)).toBe(true);
		const firefoxKey = eventAt(target, { button: 0 });
		Object.defineProperty(firefoxKey, 'mozInputSource', { value: 6 });
		expect(isKeyboardContextMenu(firefoxKey)).toBe(true);
		const firefoxTouch = eventAt(target, { button: 0 });
		Object.defineProperty(firefoxTouch, 'mozInputSource', { value: 5 });
		expect(isKeyboardContextMenu(firefoxTouch)).toBe(false);
	});

	it('anchors a pointer at the pointer and a key at the focused element', () => {
		const target = el('<button>x</button>');
		vi.spyOn(target, 'getBoundingClientRect').mockReturnValue({
			left: 40,
			top: 200,
			width: 220,
			height: 28,
			right: 260,
			bottom: 228,
			x: 40,
			y: 200,
			toJSON: () => ({})
		});
		expect(contextMenuAnchor(eventAt(target, { button: 2, clientX: 77, clientY: 88 }))).toEqual({
			x: 77,
			y: 88
		});
		expect(contextMenuAnchor(eventAt(target, { button: 0 }))).toEqual({ x: 56, y: 224 });
	});
});

describe('contextMenuStore', () => {
	it('opens with clean rows and closes', () => {
		const opened = contextMenuStore.open({
			x: 10,
			y: 20,
			entries: [SEPARATOR, item('a'), false, item('b')],
			label: 'Thread actions'
		});
		expect(opened).toBe(true);
		expect(contextMenuStore.isOpen).toBe(true);
		expect(contextMenuStore.state).toMatchObject({ x: 10, y: 20, label: 'Thread actions' });
		expect(contextMenuStore.state?.entries.map((e) => e.type)).toEqual(['item', 'item']);
		contextMenuStore.close();
		expect(contextMenuStore.isOpen).toBe(false);
		expect(contextMenuStore.state).toBeNull();
	});

	it('does not open a menu with nothing to choose', () => {
		expect(contextMenuStore.open({ x: 0, y: 0, entries: [] })).toBe(false);
		expect(contextMenuStore.open({ x: 0, y: 0, entries: [item('a', { disabled: true })] })).toBe(
			false
		);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('gives each open a new id, so a second menu replaces the first', () => {
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a')] });
		const first = contextMenuStore.state?.id;
		contextMenuStore.open({ x: 5, y: 5, entries: [item('b')] });
		expect(contextMenuStore.state?.id).not.toBe(first);
		expect(contextMenuStore.state?.x).toBe(5);
		expect(transientOverlayRegistry.depth).toBe(1);
	});

	it('closes on the browser Back through the overlay registry', () => {
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a')] });
		expect(transientOverlayRegistry.depth).toBe(1);
		transientOverlayRegistry.dismissAbove(null);
		expect(contextMenuStore.isOpen).toBe(false);
		expect(transientOverlayRegistry.depth).toBe(0);
	});

	it('leaves the registry when it closes by itself', () => {
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a')] });
		contextMenuStore.close('escape');
		expect(transientOverlayRegistry.depth).toBe(0);
	});

	it('closes, then runs the row', () => {
		const order: string[] = [];
		const row = item('a', {
			run: () => {
				order.push(contextMenuStore.isOpen ? 'open' : 'closed');
			}
		});
		contextMenuStore.open({ x: 0, y: 0, entries: [row] });
		contextMenuStore.activate(row);
		expect(order).toEqual(['closed']);
	});

	it('does not run a disabled row', () => {
		const run = vi.fn();
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a'), item('b', { disabled: true, run })] });
		contextMenuStore.activate(item('b', { disabled: true, run }));
		expect(run).not.toHaveBeenCalled();
		expect(contextMenuStore.isOpen).toBe(true);
	});

	it('keeps a failed row out of the unhandled errors', async () => {
		const log = vi.spyOn(console, 'error').mockImplementation(() => {});
		contextMenuStore.activate(
			item('a', {
				run: () => {
					throw new Error('sync');
				}
			})
		);
		contextMenuStore.activate(item('b', { run: () => Promise.reject(new Error('async')) }));
		await Promise.resolve();
		await Promise.resolve();
		expect(log).toHaveBeenCalledTimes(2);
	});

	it('gives the focus back on Escape and leaves it alone after a press elsewhere', () => {
		const button = el('<button>row</button>');
		button.focus();
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a')] });
		(document.activeElement as HTMLElement).blur();
		contextMenuStore.close('escape');
		expect(document.activeElement).toBe(button);

		const other = el('<button>other</button>');
		button.focus();
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a')] });
		other.focus();
		contextMenuStore.close('outside');
		expect(document.activeElement).toBe(other);
	});

	it('does not take the focus from an element that got it while the menu was open', () => {
		const button = el('<button>row</button>');
		const input = el('<input />');
		button.focus();
		contextMenuStore.open({ x: 0, y: 0, entries: [item('a')] });
		input.focus();
		contextMenuStore.close('select');
		expect(document.activeElement).toBe(input);
	});
});

describe('openContextMenu', () => {
	it('takes the event only when a menu opens', () => {
		const target = el('<div></div>');
		const outer = vi.fn();
		document.body.addEventListener('contextmenu', outer);
		target.addEventListener('contextmenu', (e) => openContextMenu(e, () => [item('a')]));
		const event = rightClick(target);
		expect(event.defaultPrevented).toBe(true);
		expect(outer).not.toHaveBeenCalled();
		expect(contextMenuStore.state).toMatchObject({ x: 100, y: 120, keyboard: false });
		document.body.removeEventListener('contextmenu', outer);
	});

	it('leaves the event alone when nothing opens', () => {
		const target = el('<div></div>');
		const outer = vi.fn();
		document.body.addEventListener('contextmenu', outer);
		const results: boolean[] = [];
		const builds = [() => [], () => null, () => 'native' as const, () => [item('a', { disabled: true })]];
		for (const build of builds) {
			const node = target.appendChild(document.createElement('span'));
			node.addEventListener('contextmenu', (e) => results.push(openContextMenu(e, build)));
			expect(rightClick(node).defaultPrevented).toBe(false);
		}
		expect(results).toEqual([false, false, false, false]);
		expect(outer).toHaveBeenCalledTimes(builds.length);
		expect(contextMenuStore.isOpen).toBe(false);
		document.body.removeEventListener('contextmenu', outer);
	});

	it('does not build the rows for a Shift right-click', () => {
		const target = el('<div></div>');
		const build = vi.fn(() => [item('a')]);
		target.addEventListener('contextmenu', (e) => openContextMenu(e, build));
		expect(rightClick(target, { shiftKey: true }).defaultPrevented).toBe(false);
		expect(build).not.toHaveBeenCalled();
	});

	it('lets the inner of two nested surfaces answer', () => {
		const outer = el('<section><article><code>x</code></article></section>');
		const inner = outer.querySelector('article')!;
		outer.addEventListener('contextmenu', (e) => openContextMenu(e, () => [item('outer')]));
		inner.addEventListener('contextmenu', (e) => openContextMenu(e, () => [item('inner')]));
		rightClick(outer.querySelector('code')!);
		expect(contextMenuStore.state?.entries.map((e) => e.type === 'item' && e.id)).toEqual(['inner']);
	});

	it('does not open over an event another handler took', () => {
		const target = el('<div></div>');
		target.addEventListener('contextmenu', (e) => e.preventDefault());
		target.addEventListener('contextmenu', (e) => openContextMenu(e, () => [item('a')]));
		rightClick(target);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('marks a menu opened by the Menu key', () => {
		const target = el('<button>x</button>');
		target.addEventListener('contextmenu', (e) => openContextMenu(e, () => [item('a')]));
		rightClick(target, { button: 0 });
		expect(contextMenuStore.state?.keyboard).toBe(true);
	});
});

describe('contextMenuTarget', () => {
	const ids = () => contextMenuStore.state?.entries.map((e) => e.type === 'item' && e.id);

	it('marks the element and unmarks it', () => {
		const node = el('<div></div>');
		const target = contextMenuTarget(node, () => [item('a')]);
		expect(node.hasAttribute('data-context-menu')).toBe(true);
		expect(resolveContextMenuTarget(eventAt(node))?.element).toBe(node);
		target.destroy();
		expect(node.hasAttribute('data-context-menu')).toBe(false);
		expect(resolveContextMenuTarget(eventAt(node))).toBeNull();
	});

	it('answers with the innermost surface', () => {
		const outer = el('<section><article><code>x</code></article></section>');
		contextMenuTarget(outer, () => [item('outer')]);
		contextMenuTarget(outer.querySelector('article')!, () => [item('inner')]);
		expect(contextMenuStore.handleEvent(eventAt(outer.querySelector('code')!))).toBe(true);
		expect(ids()).toEqual(['inner']);
		contextMenuStore.handleEvent(eventAt(outer));
		expect(ids()).toEqual(['outer']);
	});

	it('passes the click outward when the inner surface has nothing to offer', () => {
		const outer = el('<section><article><code>x</code></article></section>');
		contextMenuTarget(outer, () => [item('outer')]);
		contextMenuTarget(outer.querySelector('article')!, () => [item('inner', { disabled: true })]);
		contextMenuTarget(outer.querySelector('code')!, () => null);
		contextMenuStore.handleEvent(eventAt(outer.querySelector('code')!));
		expect(ids()).toEqual(['outer']);
	});

	it('stops at a surface that asks for the browser menu', () => {
		const outer = el('<section><a href="/x">link</a></section>');
		const build = vi.fn(() => [item('outer')]);
		contextMenuTarget(outer, build);
		contextMenuTarget(outer.querySelector('a')!, () => 'native');
		const event = eventAt(outer.querySelector('a')!);
		expect(contextMenuStore.handleEvent(event)).toBe(false);
		expect(event.defaultPrevented).toBe(false);
		expect(build).not.toHaveBeenCalled();
	});

	it('gives the builder the event and its element, so one target answers for the rows inside it', () => {
		const list = el('<ul><li data-id="t1">one</li><li data-id="t2">two</li></ul>');
		const seen: Element[] = [];
		contextMenuTarget(list, (event, element) => {
			seen.push(element);
			const row = (event.target as Element).closest('li');
			return row ? [item(row.dataset.id!)] : null;
		});
		contextMenuStore.handleEvent(eventAt(list.querySelectorAll('li')[1]));
		expect(ids()).toEqual(['t2']);
		expect(seen).toEqual([list]);
	});

	it('keeps a field inside a surface for the browser, unless a surface asks for it', () => {
		const outer = el('<section><div class="composer"><textarea></textarea></div></section>');
		const field = outer.querySelector('textarea')!;
		contextMenuTarget(outer, () => [item('outer')]);
		expect(contextMenuStore.handleEvent(eventAt(field))).toBe(false);
		contextMenuTarget(outer.querySelector('.composer')!, {
			allowEditable: true,
			label: 'Composer',
			build: () => [item('composer')]
		});
		expect(contextMenuStore.handleEvent(eventAt(field))).toBe(true);
		expect(ids()).toEqual(['composer']);
		expect(contextMenuStore.state?.label).toBe('Composer');
	});

	it('follows a new builder and stops when the builder is removed', () => {
		const node = el('<div></div>');
		const target = contextMenuTarget(node, () => [item('a')]);
		target.update(() => [item('b')]);
		contextMenuStore.handleEvent(eventAt(node));
		expect(ids()).toEqual(['b']);
		contextMenuStore.close();
		target.update(null);
		expect(contextMenuStore.handleEvent(eventAt(node))).toBe(false);
	});

	it('takes the event when it opens: no browser menu and no handler behind', () => {
		const node = el('<div></div>');
		contextMenuTarget(node, () => [item('a')]);
		const event = eventAt(node);
		const stop = vi.spyOn(event, 'stopPropagation');
		contextMenuStore.handleEvent(event);
		expect(event.defaultPrevented).toBe(true);
		expect(stop).toHaveBeenCalled();
	});
});

describe('selectedText', () => {
	it('returns the selection that touches the element and nothing otherwise', () => {
		const a = el('<p>alpha beta</p>');
		const b = el('<p>gamma</p>');
		const range = document.createRange();
		range.selectNodeContents(a);
		const selection = window.getSelection()!;
		selection.removeAllRanges();
		selection.addRange(range);
		expect(selectedText()).toBe('alpha beta');
		expect(selectedText(a)).toBe('alpha beta');
		expect(selectedText(b)).toBe('');
		selection.removeAllRanges();
		expect(selectedText(a)).toBe('');
	});
});

describe('ContextMenu', () => {
	function render(): void {
		app = mount(ContextMenu, { target: document.body });
		flushSync();
	}

	async function open(entries: ContextMenuInput[], opts: { keyboard?: boolean } = {}): Promise<void> {
		contextMenuStore.open({ x: 100, y: 100, entries, keyboard: opts.keyboard });
		flushSync();
		await tick();
		flushSync();
	}

	const menus = () => Array.from(document.querySelectorAll<HTMLElement>('[role="menu"]'));
	const row = (id: string) => document.querySelector<HTMLElement>(`[data-testid="ctx-${id}"]`);
	const active = () =>
		document.querySelector<HTMLElement>('.is-active')?.getAttribute('data-testid') ?? null;

	it('draws nothing until a menu opens', () => {
		render();
		expect(menus()).toHaveLength(0);
	});

	it('draws the rows with their roles and states', async () => {
		render();
		await open([
			{ type: 'header', label: 'main.ts' },
			item('copy', { icon: 'copy', shortcut: '⌘C' }),
			item('wrap', { checked: true }),
			item('gone', { disabled: true }),
			{ type: 'submenu', id: 'move', label: 'Move', items: [item('g1')] },
			item('del', { danger: true })
		]);
		expect(menus()).toHaveLength(1);
		expect(menus()[0].getAttribute('data-testid')).toBe('ws-context-menu');
		expect(row('copy')?.getAttribute('role')).toBe('menuitem');
		expect(row('wrap')?.getAttribute('role')).toBe('menuitemcheckbox');
		expect(row('wrap')?.getAttribute('aria-checked')).toBe('true');
		expect(row('gone')?.getAttribute('aria-disabled')).toBe('true');
		expect(row('move')?.getAttribute('aria-haspopup')).toBe('menu');
		expect(row('move')?.getAttribute('aria-expanded')).toBe('false');
		expect(row('del')?.classList.contains('is-danger')).toBe(true);
		expect(document.querySelectorAll('[role="separator"]')).toHaveLength(1);
	});

	it('moves with the arrows, skips disabled rows and wraps', async () => {
		render();
		await open([item('a'), item('b', { disabled: true }), item('c')]);
		expect(active()).toBeNull();
		key('ArrowDown');
		expect(active()).toBe('ctx-a');
		key('ArrowDown');
		expect(active()).toBe('ctx-c');
		key('ArrowDown');
		expect(active()).toBe('ctx-a');
		key('ArrowUp');
		expect(active()).toBe('ctx-c');
		key('Home');
		expect(active()).toBe('ctx-a');
		key('End');
		expect(active()).toBe('ctx-c');
	});

	it('starts on the first row when a key opened it', async () => {
		render();
		await open([item('a', { disabled: true }), item('b')], { keyboard: true });
		expect(active()).toBe('ctx-b');
		await tick();
		expect(document.activeElement).toBe(row('b'));
	});

	it('runs the row on Enter and on Space, and closes', async () => {
		render();
		const run = vi.fn();
		await open([item('a', { run })]);
		key('ArrowDown');
		const enter = key('Enter');
		expect(enter.defaultPrevented).toBe(true);
		expect(run).toHaveBeenCalledTimes(1);
		expect(contextMenuStore.isOpen).toBe(false);

		await open([item('a', { run })]);
		key('ArrowDown');
		key(' ');
		expect(run).toHaveBeenCalledTimes(2);
	});

	it('runs the row on a click and ignores a click on a disabled row', async () => {
		render();
		const run = vi.fn();
		const off = vi.fn();
		await open([item('a', { run }), item('b', { disabled: true, run: off })]);
		row('b')!.click();
		expect(off).not.toHaveBeenCalled();
		expect(contextMenuStore.isOpen).toBe(true);
		row('a')!.click();
		expect(run).toHaveBeenCalledTimes(1);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('closes on Escape and keeps the key from the app behind', async () => {
		render();
		const behind = vi.fn();
		window.addEventListener('keydown', behind);
		await open([item('a')]);
		const escape = key('Escape');
		expect(escape.defaultPrevented).toBe(true);
		expect(behind).not.toHaveBeenCalled();
		expect(contextMenuStore.isOpen).toBe(false);
		flushSync();
		expect(menus()).toHaveLength(0);
		window.removeEventListener('keydown', behind);
	});

	it('finds a row by its first letters, and steps through rows that share one', async () => {
		render();
		await open([item('copy', { label: 'Copy' }), item('close', { label: 'Close' }), item('pin', { label: 'Pin' })]);
		key('p');
		expect(active()).toBe('ctx-pin');
		vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 5000);
		key('c');
		expect(active()).toBe('ctx-copy');
		key('c');
		expect(active()).toBe('ctx-close');
		key('c');
		expect(active()).toBe('ctx-copy');
		vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 10000);
		key('c');
		key('l');
		expect(active()).toBe('ctx-close');
	});

	it('opens a submenu with Right, closes it with Left, and runs a row inside it', async () => {
		render();
		const run = vi.fn();
		await open([
			item('a'),
			{ type: 'submenu', id: 'move', label: 'Move', items: [item('g1', { run }), item('g2')] }
		]);
		key('End');
		key('ArrowRight');
		await tick();
		flushSync();
		expect(menus()).toHaveLength(2);
		expect(menus()[1].getAttribute('data-testid')).toBe('ws-context-submenu');
		expect(row('move')?.getAttribute('aria-expanded')).toBe('true');
		expect(menus()[1].querySelector('.is-active')?.getAttribute('data-testid')).toBe('ctx-g1');

		key('ArrowLeft');
		expect(menus()).toHaveLength(1);
		expect(active()).toBe('ctx-move');

		key('Enter');
		await tick();
		flushSync();
		expect(menus()).toHaveLength(2);
		key('Enter');
		expect(run).toHaveBeenCalledTimes(1);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('closes on a press outside and stays open on a press inside', async () => {
		render();
		const outside = el('<div></div>');
		await open([item('a')]);
		row('a')!.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		expect(contextMenuStore.isOpen).toBe(true);
		outside.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('closes on the user scroll and not on a scroll the page makes', async () => {
		render();
		const pane = el('<div></div>');
		await open([item('a')]);
		pane.dispatchEvent(new Event('scroll'));
		expect(contextMenuStore.isOpen).toBe(true);
		pane.dispatchEvent(new Event('wheel', { bubbles: true }));
		pane.dispatchEvent(new Event('scroll'));
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('closes when the window changes size or loses the focus', async () => {
		render();
		await open([item('a')]);
		window.dispatchEvent(new Event('resize'));
		expect(contextMenuStore.isOpen).toBe(false);
		await open([item('a')]);
		window.dispatchEvent(new Event('blur'));
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('closes for a chord and lets it through', async () => {
		render();
		const behind = vi.fn();
		window.addEventListener('keydown', behind);
		await open([item('a')]);
		const chord = key('k', { metaKey: true });
		expect(chord.defaultPrevented).toBe(false);
		expect(behind).toHaveBeenCalledTimes(1);
		expect(contextMenuStore.isOpen).toBe(false);
		window.removeEventListener('keydown', behind);
	});

	it('opens for a right-click on a registered surface, at the pointer', async () => {
		render();
		const surface = el('<div><span>x</span></div>');
		contextMenuTarget(surface, () => [item('a')]);
		const event = rightClick(surface.querySelector('span')!, { clientX: 300, clientY: 240 });
		flushSync();
		await tick();
		flushSync();
		expect(event.defaultPrevented).toBe(true);
		expect(menus()).toHaveLength(1);
		expect(menus()[0].style.left).toBe('300px');
		expect(menus()[0].style.top).toBe('240px');
	});

	it('leaves a right-click with Shift, and one on no surface, to the browser', async () => {
		render();
		const surface = el('<div></div>');
		const bare = el('<div></div>');
		contextMenuTarget(surface, () => [item('a')]);
		expect(rightClick(surface, { shiftKey: true }).defaultPrevented).toBe(false);
		expect(rightClick(bare).defaultPrevented).toBe(false);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('shows no second menu for a right-click on the menu itself', async () => {
		render();
		const shell = el('<div></div>');
		contextMenuTarget(document.body, () => [item('shell')]);
		void shell;
		await open([item('a')]);
		const id = contextMenuStore.state?.id;
		const event = rightClick(row('a')!);
		expect(event.defaultPrevented).toBe(true);
		expect(contextMenuStore.state?.id).toBe(id);
		contextMenuTarget(document.body, null);
	});

	it('closes when the user opens another thread or the goals page', async () => {
		render();
		await open([item('a')]);
		(workspaceStore as { activeThreadId: string | null }).activeThreadId = 't2';
		flushSync();
		expect(contextMenuStore.isOpen).toBe(false);
		await open([item('a')]);
		(workspaceStore as { goalListOpen: boolean }).goalListOpen = true;
		flushSync();
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('closes when the component goes away', async () => {
		render();
		await open([item('a')]);
		await unmount(app!);
		app = undefined;
		expect(contextMenuStore.isOpen).toBe(false);
	});
});
