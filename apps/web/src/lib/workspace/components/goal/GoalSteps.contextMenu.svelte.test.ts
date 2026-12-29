import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
	resolveContextMenuTarget,
	type ContextMenuEntry,
	type ContextMenuItem
} from '$lib/workspace/contextMenu.svelte';
import { stepView } from '$lib/workspace/goals';
import type { GoalStep, ThreadSummary } from '$lib/workspace/types';
import GoalSteps from './GoalSteps.svelte';

vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), { success: vi.fn(), error: vi.fn() })
}));

const NOW = Date.parse('2026-12-22T15:00:00Z');
const worker = { id: 'w1', machine: 'm', title: 'Worker', agent: 'claude', model: 'x', status: 'idle', settled: false } as ThreadSummary;

const STEPS: GoalStep[] = [
	{
		id: 'commit',
		title: 'Table',
		state: 'done',
		thread_id: 'w1',
		proof: '4c1e9a7',
		note: 'Payments are stored.',
		changed_at: '2026-12-22T06:00:00Z'
	},
	{
		id: 'link',
		title: 'Published',
		state: 'done',
		proof: 'https://example.com/release',
		changed_at: '2026-12-22T06:00:00Z'
	},
	{ id: 'bare', title: 'Later', state: 'todo', changed_at: '2026-12-22T06:00:00Z' }
];

function menuOn(el: Element | null): ContextMenuEntry[] | null {
	if (!el) throw new Error('nothing to right-click');
	const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 });
	Object.defineProperty(event, 'target', { value: el });
	return resolveContextMenuTarget(event)?.entries ?? null;
}
const ids = (entries: readonly ContextMenuEntry[] | null) =>
	(entries ?? []).flatMap((entry) => (entry.type === 'item' ? [entry.id] : []));
const pick = (entries: readonly ContextMenuEntry[] | null, id: string) =>
	(entries ?? []).find((e): e is ContextMenuItem => e.type === 'item' && e.id === id)!;

describe('GoalSteps right-click menu', () => {
	let app: ReturnType<typeof mount> | undefined;
	const handlers = {
		onOpenThread: vi.fn(),
		onOpenThreadSide: vi.fn(),
		onOpenProof: vi.fn(),
		onOutsideLink: vi.fn(() => true)
	};
	const writeText = vi.fn(async () => {});

	function show(): HTMLElement[] {
		vi.stubGlobal('navigator', { clipboard: { writeText } });
		app = mount(GoalSteps, {
			target: document.body,
			props: {
				views: STEPS.map((s) => stepView(s, [worker], [], 'm')),
				nowMs: NOW,
				doneFoldOpen: true,
				...handlers
			}
		});
		flushSync();
		return [...document.querySelectorAll<HTMLElement>('[data-testid="goal-step"]')];
	}

	afterEach(() => {
		if (app) void unmount(app);
		app = undefined;
		document.body.innerHTML = '';
		vi.unstubAllGlobals();
		vi.clearAllMocks();
	});

	it('opens a step\'s thread beside or in the centre, its changes and its note', () => {
		const rows = show();
		const step = rows.find((el) => el.textContent?.includes('Table'));
		const entries = menuOn(step ?? null);
		expect(ids(entries)).toEqual(['open-split', 'open-centre', 'open-proof', 'toggle-note']);

		void pick(entries, 'open-split').run();
		expect(handlers.onOpenThreadSide).toHaveBeenCalledWith('w1');
		void pick(entries, 'open-centre').run();
		expect(handlers.onOpenThread).toHaveBeenCalledWith('w1');
		void pick(entries, 'open-proof').run();
		expect(handlers.onOpenProof).toHaveBeenCalledWith(
			expect.objectContaining({ kind: 'commit', sha: '4c1e9a7' }),
			expect.objectContaining({ step: expect.objectContaining({ id: 'commit' }) })
		);

		void pick(entries, 'toggle-note').run();
		flushSync();
		expect(document.body.textContent).toContain('Payments are stored.');
	});

	it('opens and copies a proof that is a link', () => {
		const rows = show();
		const entries = menuOn(rows.find((el) => el.textContent?.includes('Published')) ?? null);
		expect(ids(entries)).toEqual(['open-link', 'copy-link']);
		void pick(entries, 'open-link').run();
		expect(handlers.onOutsideLink).toHaveBeenCalledWith(
			'https://example.com/release',
			expect.any(MouseEvent)
		);
		void pick(entries, 'copy-link').run();
		expect(writeText).toHaveBeenCalledWith('https://example.com/release');
	});

	it('has no menu on a step with nothing to open', () => {
		const rows = show();
		expect(menuOn(rows.find((el) => el.textContent?.includes('Later')) ?? null)).toBeNull();
	});
});
