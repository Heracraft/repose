import { afterEach, describe, expect, it, vi } from 'vitest';
import { SEPARATOR, type ContextMenuInput } from './contextMenu.svelte';

const { toast } = vi.hoisted(() => ({
	toast: Object.assign(vi.fn(), { error: vi.fn(), success: vi.fn() })
}));
vi.mock('svelte-sonner', () => ({ toast }));

import { copyToClipboard, countMenuChoices, menuOrNull } from './contextMenuRows';

const item = (id: string): ContextMenuInput => ({ type: 'item', id, label: id, run: () => {} });

afterEach(() => {
	vi.unstubAllGlobals();
	vi.clearAllMocks();
});

describe('menuOrNull', () => {
	it('counts rows and submenus, never separators, headers or empty conditions', () => {
		const rows: ContextMenuInput[] = [
			{ type: 'header', label: 'a.ts' },
			item('one'),
			SEPARATOR,
			false,
			null,
			{ type: 'submenu', id: 'more', label: 'More', items: [item('x'), item('y')] }
		];
		expect(countMenuChoices(rows)).toBe(2);
	});

	it('gives no menu where one row would stand alone', () => {
		expect(menuOrNull([item('one'), SEPARATOR, false])).toBeNull();
		expect(menuOrNull([])).toBeNull();
		expect(menuOrNull([item('one'), item('two')])).toHaveLength(2);
	});
});

describe('copyToClipboard', () => {
	it('writes the text and says so', async () => {
		const writeText = vi.fn(async () => {});
		vi.stubGlobal('navigator', { clipboard: { writeText } });
		copyToClipboard('abc', 'Copied');
		await vi.waitFor(() => expect(toast).toHaveBeenCalledWith('Copied'));
		expect(writeText).toHaveBeenCalledWith('abc');
	});

	it('says when the browser refused, and writes nothing for empty text', async () => {
		const writeText = vi.fn(async () => {
			throw new Error('denied');
		});
		vi.stubGlobal('navigator', { clipboard: { writeText } });
		copyToClipboard('', 'Copied');
		expect(writeText).not.toHaveBeenCalled();
		copyToClipboard('abc', 'Copied');
		await vi.waitFor(() => expect(toast.error).toHaveBeenCalledTimes(1));
		expect(toast).not.toHaveBeenCalled();
	});
});
