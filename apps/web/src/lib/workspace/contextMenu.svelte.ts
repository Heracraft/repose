// The Workspace context menu: one menu for every surface (ContextMenu.svelte
// draws it, mounted once in WorkspaceShell.svelte).
//
// A surface names its menu in one place:
//
//     <li use:contextMenuTarget={() => threadMenu(thread)}>
//
// The builder runs at the right-click, so it reads the state of that moment.
// The innermost surface under the pointer that returns a usable menu wins. A
// builder that returns nothing hands the click to the surface around it, and
// when no surface answers, the browser's own menu opens.
//
// Shift with a right-click opens the browser's menu, on every surface.
import type { IconName } from './components/shell/Icons.svelte';
import { transientOverlayRegistry } from './transientOverlay.svelte';

export interface ContextMenuItem {
	type: 'item';
	/** A stable name: the row's `data-testid` is `ctx-<id>`. */
	id?: string;
	label: string;
	icon?: IconName;
	/** A combo in the Apple form ("⌘⇧B"). The menu writes it for the platform. */
	shortcut?: string;
	/** A short value on the right: the branch, a count, the current choice. */
	detail?: string;
	/** A toggle or a choice. `true` draws a check. A row with `checked` set draws no icon. */
	checked?: boolean;
	/** Deletes or discards something. Red, and set apart by a hairline. */
	danger?: boolean;
	disabled?: boolean;
	run: () => void | Promise<void>;
}

export interface ContextMenuSubmenu {
	type: 'submenu';
	id?: string;
	label: string;
	icon?: IconName;
	items: readonly ContextMenuInput[];
	disabled?: boolean;
}

export interface ContextMenuSeparator {
	type: 'separator';
}

/** One quiet line that names what the menu acts on: a file name, a branch. */
export interface ContextMenuHeader {
	type: 'header';
	label: string;
}

export type ContextMenuEntry =
	| ContextMenuItem
	| (Omit<ContextMenuSubmenu, 'items'> & { items: readonly ContextMenuEntry[] })
	| ContextMenuSeparator
	| ContextMenuHeader;

/** What a builder may list: an entry, or what `condition && entry` leaves when the condition fails. */
export type ContextMenuInput =
	| ContextMenuItem
	| ContextMenuSubmenu
	| ContextMenuSeparator
	| ContextMenuHeader
	| false
	| ''
	| 0
	| null
	| undefined;

/**
 * The menu for one right-click. It gets the event and the element the menu was
 * named on. `'native'` asks for the browser's menu and stops the search;
 * nothing (or no enabled row) passes the click outward.
 */
export type ContextMenuBuilder = (
	event: MouseEvent,
	element: Element
) => readonly ContextMenuInput[] | 'native' | false | null | undefined;

export interface ContextMenuOptions {
	/** Open over an input, a textarea or editable text. Off by default: those keep the browser's menu. */
	allowEditable?: boolean;
	/** Open on a long press. Off by default: a long press selects text on a phone. */
	allowTouch?: boolean;
	/** What a screen reader calls the menu. */
	label?: string;
}

export type ContextMenuCloseReason =
	| 'select'
	| 'escape'
	| 'outside'
	| 'scroll'
	| 'resize'
	| 'blur'
	| 'navigate'
	| 'history'
	| 'replace'
	| 'dismiss';

export interface ContextMenuState {
	/** Rises with every open, so a second menu at the same point is a new menu. */
	id: number;
	x: number;
	y: number;
	entries: readonly ContextMenuEntry[];
	label: string;
	/** Opened by a key: the first row takes the focus. */
	keyboard: boolean;
}

export const SEPARATOR: ContextMenuSeparator = { type: 'separator' };

const EDITABLE_SELECTOR =
	'input, textarea, select, [contenteditable]:not([contenteditable="false"])';

function isActionable(entry: ContextMenuEntry): boolean {
	return entry.type === 'item' || entry.type === 'submenu';
}

/**
 * The rows as the menu draws them: empty conditions and empty submenus gone, no
 * separator first, last or doubled, no header over nothing, and a hairline on
 * each side of the rows that delete.
 */
export function normalizeContextMenu(input: readonly ContextMenuInput[]): ContextMenuEntry[] {
	const kept: ContextMenuEntry[] = [];
	for (const entry of input) {
		if (!entry) continue;
		if (entry.type === 'submenu') {
			const items = normalizeContextMenu(entry.items);
			if (!items.some(isActionable)) continue;
			kept.push({ ...entry, items });
		} else if (entry.type === 'header') {
			if (entry.label.trim()) kept.push(entry);
		} else if (entry.type === 'item') {
			if (entry.label.trim()) kept.push(entry);
		} else {
			kept.push(entry);
		}
	}

	// A hairline where the rows turn to or from red.
	const fenced: ContextMenuEntry[] = [];
	for (const entry of kept) {
		const prev = fenced[fenced.length - 1];
		if (prev && isActionable(prev) && isActionable(entry) && isDanger(prev) !== isDanger(entry)) {
			fenced.push(SEPARATOR);
		}
		fenced.push(entry);
	}

	const out: ContextMenuEntry[] = [];
	for (let i = 0; i < fenced.length; i += 1) {
		const entry = fenced[i];
		if (entry.type === 'separator') {
			const prev = out[out.length - 1];
			if (!prev || prev.type === 'separator') continue;
			out.push(entry);
		} else if (entry.type === 'header') {
			const next = fenced.slice(i + 1).find((e) => e.type !== 'header');
			if (!next || next.type === 'separator') continue;
			out.push(entry);
		} else {
			out.push(entry);
		}
	}
	while (out.length > 0 && out[out.length - 1].type === 'separator') out.pop();
	return out;
}

function isDanger(entry: ContextMenuEntry): boolean {
	return entry.type === 'item' && entry.danger === true;
}

/** True when the menu has a row to choose, at any depth. */
export function hasEnabledItem(entries: readonly ContextMenuEntry[]): boolean {
	return entries.some((entry) => {
		if (entry.type === 'item') return !entry.disabled;
		if (entry.type === 'submenu') return !entry.disabled && hasEnabledItem(entry.items);
		return false;
	});
}

/**
 * The Menu key or Shift+F10, and not a pointer. Its event carries no useful
 * point, and Shift is part of the key, so it never counts as the escape hatch.
 *
 * Chromium reports such an event with `button: -1` (and `pointerType: 'mouse'`),
 * Firefox with `mozInputSource: 6`. A right-click has `button: 2` everywhere, a
 * Ctrl click on a Mac has `ctrlKey`, a long press has `pointerType: 'touch'`.
 */
export function isKeyboardContextMenu(event: MouseEvent): boolean {
	if (event.button === 2 || event.ctrlKey) return false;
	if (event.button === -1) return true;
	const source = (event as MouseEvent & { mozInputSource?: number }).mozInputSource;
	if (source !== undefined) return source === 6;
	if ((event as PointerEvent).pointerType) return false;
	return event.button === 0;
}

function isEditableTarget(target: EventTarget | null): boolean {
	return target instanceof Element && target.closest(EDITABLE_SELECTOR) !== null;
}

/**
 * A modal dialog makes everything outside it inert, the menu included (it is
 * drawn in the shell). So a right-click inside one keeps the browser's menu.
 */
function isInsideModal(target: EventTarget | null): boolean {
	if (!(target instanceof Element)) return false;
	const dialog = target.closest('dialog[open]');
	if (!dialog) return false;
	try {
		return dialog.matches(':modal');
	} catch {
		return true;
	}
}

/**
 * True when this right-click belongs to the browser: Shift is held, the target
 * is a field or sits in a modal dialog, the press is a long press, or the menu
 * has nothing to choose.
 */
export function shouldDeferToNativeContextMenu(
	event: MouseEvent,
	opts?: ContextMenuOptions & { entries?: readonly ContextMenuEntry[] }
): boolean {
	if (event.shiftKey && !isKeyboardContextMenu(event)) return true;
	if (!opts?.allowTouch && (event as PointerEvent).pointerType === 'touch') return true;
	if (!opts?.allowEditable && isEditableTarget(event.target)) return true;
	if (isInsideModal(event.target)) return true;
	if (opts?.entries && !hasEnabledItem(opts.entries)) return true;
	return false;
}

/** Where the menu opens: the pointer, or the focused element for a key. */
export function contextMenuAnchor(event: MouseEvent): { x: number; y: number } {
	if (isKeyboardContextMenu(event) && event.target instanceof Element) {
		const box = event.target.getBoundingClientRect();
		if (box.width > 0 || box.height > 0) {
			return {
				x: Math.round(box.left + Math.min(16, box.width / 2)),
				y: Math.round(box.top + Math.min(box.height, 28) - Math.min(4, box.height / 2))
			};
		}
	}
	return { x: event.clientX, y: event.clientY };
}

function reportRunError(err: unknown): void {
	// The action's own handler tells the user. This keeps a missed rejection out of the unhandled list.
	console.error('[context-menu] action failed', err instanceof Error ? err.name : typeof err);
}

class ContextMenuStore {
	#state = $state.raw<ContextMenuState | null>(null);
	#seq = 0;
	#unregister: (() => void) | null = null;
	#restoreFocus: HTMLElement | null = null;
	/** The drawn menu (ContextMenu.svelte sets it), so the store knows what is inside it. */
	host: { contains(node: Node): boolean } | null = null;
	/** What the keys do while a menu shows (ContextMenu.svelte sets it, and clears it when the menu goes). */
	keys: ((event: KeyboardEvent) => void) | null = null;

	get state(): ContextMenuState | null {
		return this.#state;
	}

	get isOpen(): boolean {
		return this.#state !== null;
	}

	/** Opens the menu at a point. False, and nothing opens, when no row can be chosen. */
	open(request: {
		x: number;
		y: number;
		entries: readonly ContextMenuInput[];
		label?: string;
		keyboard?: boolean;
		/** Gets the focus back when the menu closes. Default: what has it now. */
		restoreFocus?: HTMLElement | null;
	}): boolean {
		const entries = normalizeContextMenu(request.entries);
		if (!hasEnabledItem(entries)) return false;

		const focused =
			typeof document !== 'undefined' &&
			document.activeElement instanceof HTMLElement &&
			document.activeElement !== document.body
				? document.activeElement
				: null;
		const insideMenu = Boolean(focused && this.host?.contains(focused));
		const restore =
			request.restoreFocus !== undefined
				? request.restoreFocus
				: insideMenu
					? this.#restoreFocus
					: focused;

		if (this.#state) this.close('replace');
		this.#restoreFocus = restore;
		this.#seq += 1;
		this.#state = {
			id: this.#seq,
			x: request.x,
			y: request.y,
			entries,
			label: request.label?.trim() || 'Actions',
			keyboard: request.keyboard === true
		};
		// The browser's Back closes the menu (shallowRouter, +layout.svelte).
		this.#unregister = transientOverlayRegistry.register(() => this.close('history'));
		return true;
	}

	/**
	 * Opens the menu for a `contextmenu` event. It takes the event (no browser
	 * menu, no surface behind) only when a menu opens. Returns whether it did.
	 */
	openFromEvent(event: MouseEvent, build: ContextMenuBuilder, opts?: ContextMenuOptions): boolean {
		if (event.defaultPrevented) return false;
		if (shouldDeferToNativeContextMenu(event, opts)) return false;
		const element =
			event.currentTarget instanceof Element
				? event.currentTarget
				: event.target instanceof Element
					? event.target
					: null;
		if (!element) return false;
		const built = build(event, element);
		if (!built || built === 'native') return false;
		const entries = normalizeContextMenu(built);
		if (!hasEnabledItem(entries)) return false;
		return this.#take(event, entries, opts);
	}

	#take(
		event: MouseEvent,
		entries: readonly ContextMenuEntry[],
		opts: ContextMenuOptions | undefined
	): boolean {
		const at = contextMenuAnchor(event);
		const opened = this.open({
			x: at.x,
			y: at.y,
			entries,
			label: opts?.label,
			keyboard: isKeyboardContextMenu(event)
		});
		if (opened) {
			event.preventDefault();
			event.stopPropagation();
		}
		return opened;
	}

	close(reason: ContextMenuCloseReason = 'dismiss'): void {
		if (!this.#state) return;
		const host = this.host;
		const restore = this.#restoreFocus;
		this.#state = null;
		this.#restoreFocus = null;
		const unregister = this.#unregister;
		this.#unregister = null;
		unregister?.();

		if (typeof document === 'undefined') return;
		const active = document.activeElement;
		const inMenu = Boolean(active && host?.contains(active));
		// A press elsewhere, another window or another thread decides the focus itself.
		const givesBack =
			reason !== 'outside' && reason !== 'blur' && reason !== 'navigate' && reason !== 'replace';
		if (givesBack && restore?.isConnected && (inMenu || !active || active === document.body)) {
			restore.focus({ preventScroll: true });
		} else if (inMenu && active instanceof HTMLElement) {
			// The rows are about to leave the page: the focus must not stay on one of them.
			active.blur();
		}
	}

	/** Closes the menu, gives the focus back, then runs the row. In that order: the row may move the focus. */
	activate(item: ContextMenuItem): void {
		if (item.disabled) return;
		this.close('select');
		try {
			const result = item.run();
			if (result && typeof result.then === 'function') result.catch(reportRunError);
		} catch (err) {
			reportRunError(err);
		}
	}

	/** The window's one `contextmenu` listener: finds the surface under the pointer and opens its menu. */
	handleEvent(event: MouseEvent): boolean {
		if (event.defaultPrevented) return false;
		// A right-click on the menu itself: no second menu, ours or the browser's.
		if (event.target instanceof Node && this.host?.contains(event.target)) {
			event.preventDefault();
			event.stopPropagation();
			return false;
		}
		const hit = resolveContextMenuTarget(event);
		if (!hit) return false;
		return this.#take(event, hit.entries, hit.opts);
	}
}

export const contextMenuStore = new ContextMenuStore();

// An open menu has the keyboard. Listeners on the window run in the order they were added, and
// this one is added when the module loads, before any component mounts. So Escape closes the menu
// first, and only the next Escape ends Select mode or closes the popover behind it.
if (typeof window !== 'undefined') {
	window.addEventListener('keydown', (event) => contextMenuStore.keys?.(event), true);
}

/**
 * For a `contextmenu` listener written by hand, on a surface no registered
 * target contains: `oncontextmenu={(e) => openContextMenu(e, () => rows)}`.
 * Prefer `use:contextMenuTarget`, which also settles which of two nested
 * surfaces answers.
 */
export function openContextMenu(
	event: MouseEvent,
	build: ContextMenuBuilder,
	opts?: ContextMenuOptions
): boolean {
	return contextMenuStore.openFromEvent(event, build, opts);
}

interface TargetRegistration {
	build: ContextMenuBuilder;
	opts: ContextMenuOptions;
}

const targets = new WeakMap<Element, TargetRegistration>();

export type ContextMenuTargetParam =
	| ContextMenuBuilder
	| (ContextMenuOptions & { build: ContextMenuBuilder })
	| null
	| undefined;

function toRegistration(param: ContextMenuTargetParam): TargetRegistration | null {
	if (!param) return null;
	if (typeof param === 'function') return { build: param, opts: {} };
	const { build, ...opts } = param;
	return { build, opts };
}

/**
 * Names the menu of an element: `use:contextMenuTarget={(event, element) => rows}`,
 * or `{ build, allowEditable, label }` for the options. The builder gets the
 * event, so one target on a container can answer for the rows, links or code
 * blocks inside it (`event.target.closest(...)`).
 */
export function contextMenuTarget(
	node: Element,
	param: ContextMenuTargetParam
): { update: (next: ContextMenuTargetParam) => void; destroy: () => void } {
	const set = (next: ContextMenuTargetParam) => {
		const registration = toRegistration(next);
		if (registration) {
			targets.set(node, registration);
			node.setAttribute('data-context-menu', '');
		} else {
			targets.delete(node);
			node.removeAttribute('data-context-menu');
		}
	};
	set(param);
	return {
		update: set,
		destroy: () => set(null)
	};
}

/**
 * Walks from the event's target outward and returns the first registered
 * surface with a usable menu. Null: the browser's menu.
 */
export function resolveContextMenuTarget(
	event: MouseEvent
): { element: Element; entries: ContextMenuEntry[]; opts: ContextMenuOptions } | null {
	const start =
		event.target instanceof Element
			? event.target
			: event.target instanceof Node
				? event.target.parentElement
				: null;
	for (let el: Element | null = start; el; el = el.parentElement) {
		const registration = targets.get(el);
		if (!registration) continue;
		if (shouldDeferToNativeContextMenu(event, registration.opts)) continue;
		const built = registration.build(event, el);
		if (built === 'native') return null;
		if (!built) continue;
		const entries = normalizeContextMenu(built);
		if (!hasEnabledItem(entries)) continue;
		return { element: el, entries, opts: registration.opts };
	}
	return null;
}

/**
 * The text the user has selected, when the selection touches `within` (or
 * anywhere, without it). Empty when nothing is selected. For "Copy" on a
 * selection.
 */
export function selectedText(within?: Element | null): string {
	if (typeof window === 'undefined') return '';
	const selection = window.getSelection();
	if (!selection || selection.isCollapsed || selection.rangeCount === 0) return '';
	const text = selection.toString();
	if (!text.trim()) return '';
	if (within) {
		const range = selection.getRangeAt(0);
		if (!range.intersectsNode(within)) return '';
	}
	return text;
}
