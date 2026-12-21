import { describe, expect, it, vi } from 'vitest';
import { createRawSnippet, flushSync, mount, unmount, type Snippet } from 'svelte';
import ThreadsCard from './ThreadsCard.svelte';
import type { ThreadSummary } from '$lib/workspace/types';
import { cachedThreadRows, liveThreadRows } from './threads';

vi.mock('$app/environment', () => ({ browser: false }));

const thread = (i: number, more: Partial<ThreadSummary> = {}) =>
	({
		id: `t${i}`,
		machine: 'kanali',
		title: `thread ${i}`,
		agent: 'claude',
		status: 'idle',
		settled: false,
		pinned: false,
		updated_at: new Date(Date.now() - i * 60_000).toISOString(),
		...more
	}) as ThreadSummary;

function draw(props: { threads?: ThreadSummary[]; cached?: ThreadSummary[]; sides?: Snippet }) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	// As the page draws it: the guest's list when it gave one, else the cache.
	const live = props.threads !== undefined;
	const view = live ? liveThreadRows(props.threads!) : cachedThreadRows(props.cached ?? []);
	const comp = mount(ThreadsCard, {
		target,
		props: { slug: 'kanali', view, live, sides: props.sides }
	});
	flushSync();
	return {
		target,
		done: () => {
			unmount(comp);
			target.remove();
		}
	};
}

describe('ThreadsCard (I-2615)', () => {
	it("draws five rows of the guest's list, each a link to its thread in Workspace", () => {
		const threads = [
			...Array.from({ length: 8 }, (_, i) => thread(i)),
			thread(9, { status: 'working' }),
			thread(10, { title: '{"title": "x", "needsRefinement": true}' })
		];
		const { target, done } = draw({ threads });
		const rows = [...target.querySelectorAll('ul.threads > li')];
		expect(rows).toHaveLength(5);
		expect(target.querySelector('ul.threads')?.getAttribute('data-source')).toBe('guest');
		// The thread that works leads, and every row opens its own thread.
		expect(rows[0].getAttribute('data-status')).toBe('working');
		for (const row of rows) {
			const links = row.querySelectorAll('a');
			expect(links).toHaveLength(1);
			expect(links[0].getAttribute('href')).toMatch(/\/workspace\/kanali\?thread=t\d+$/);
			expect(row.querySelector('button')).toBeNull();
		}
		// More than five: the head links to all of them, and counts them.
		expect(target.querySelector('.hk-section-head a')?.getAttribute('href')).toMatch(
			/\/workspace\/kanali$/
		);
		expect(target.querySelector('.hk-count')?.textContent).toBe('10');
		done();
	});

	it('draws a title as plain text, whatever it holds', () => {
		const title = '<b>bold</b> {"title": "x"} ' + 'long '.repeat(40);
		const { target, done } = draw({ threads: [thread(1, { title })] });
		const link = target.querySelector('ul.threads a');
		expect(link?.textContent).toBe(title.trim());
		expect(link?.querySelector('b')).toBeNull();
		done();
	});

	it("falls back to this browser's cached rows with no state and no count", () => {
		const cached = [thread(1, { status: 'working' }), thread(2, { status: 'needs_you' })];
		const { target, done } = draw({ threads: undefined, cached });
		const rows = [...target.querySelectorAll('ul.threads > li')];
		expect(rows).toHaveLength(2);
		expect(target.querySelector('ul.threads')?.getAttribute('data-source')).toBe('cache');
		expect(rows.every((r) => !r.hasAttribute('data-status'))).toBe(true);
		expect(target.querySelector('.hk-dot--busy, .hk-dot--warn, .hk-dot--err')).toBeNull();
		expect(target.querySelector('.hk-count')).toBeNull();
		done();
	});

	it('counts and links to all only when there are more threads than rows', () => {
		const { target, done } = draw({ threads: [thread(1), thread(2)] });
		expect(target.querySelectorAll('ul.threads > li')).toHaveLength(2);
		expect(target.querySelector('.hk-count')).toBeNull();
		expect(target.querySelector('.hk-section-head a')).toBeNull();
		done();
	});

	it('draws the control where its heading and count would be', () => {
		const sides = createRawSnippet(() => ({ render: () => '<div data-testid="sides"></div>' }));
		const { target, done } = draw({ threads: [thread(1), thread(2)], sides });
		const head = target.querySelector('.hk-section-head');
		expect(head?.querySelector('[data-testid="sides"]')).not.toBeNull();
		expect(head?.querySelector('h2.hk-h2-app')).toBeNull();
		expect(head?.querySelector('.hk-count')).toBeNull();
		expect(target.querySelectorAll('ul.threads > li')).toHaveLength(2);
		done();
	});
});
