import { describe, expect, it, vi } from 'vitest';

vi.mock('./store.svelte', () => ({ workspaceStore: {} }));

import { formatShortcut } from './shortcuts';

describe('formatShortcut', () => {
	it('keeps Apple symbols on macOS', () => {
		expect(formatShortcut('⌘K', true)).toBe('⌘K');
		expect(formatShortcut('⌘⇧B', true)).toBe('⌘⇧B');
		expect(formatShortcut('⌥⇧N', true)).toBe('⌥⇧N');
		expect(formatShortcut('⌘\\', true)).toBe('⌘\\');
		expect(formatShortcut('⌘↵', true)).toBe('⌘↵');
		expect(formatShortcut('⌥↓', true)).toBe('⌥↓');
	});

	it('renders Ctrl/Alt/Shift/Enter labels on Linux and Windows', () => {
		expect(formatShortcut('⌘K', false)).toBe('Ctrl+K');
		expect(formatShortcut('⌘⇧B', false)).toBe('Ctrl+Shift+B');
		expect(formatShortcut('⌘⇧I', false)).toBe('Ctrl+Shift+I');
		expect(formatShortcut('⌥⇧N', false)).toBe('Alt+Shift+N');
		expect(formatShortcut('⌘\\', false)).toBe('Ctrl+\\');
		expect(formatShortcut('⌘↵', false)).toBe('Ctrl+Enter');
		expect(formatShortcut('⌥Y', false)).toBe('Alt+Y');
		expect(formatShortcut('⌥N', false)).toBe('Alt+N');
		expect(formatShortcut('⌥↓', false)).toBe('Alt+↓');
		expect(formatShortcut('⌥↑', false)).toBe('Alt+↑');
	});
});
