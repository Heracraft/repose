import { describe, expect, it } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';

import MemoryMeter from './MemoryMeter.svelte';

function draw(props: { running: number; limit: number }) {
	const target = document.createElement('div');
	const m = mount(MemoryMeter, { target, props });
	flushSync();
	const meter = target.querySelector('[role=meter]')!;
	const spans = [...target.querySelectorAll<HTMLElement>('.seg')].map((s) => ({
		kind: s.className.match(/seg--(\w+)/)![1],
		left: s.style.left,
		width: s.style.width
	}));
	const out = {
		value: target.querySelector('.hk-meter-value')!.textContent,
		split: [...target.querySelectorAll('[data-testid=memory-split] > span')].map(
			(s) => s.textContent
		),
		valueText: meter.getAttribute('aria-valuetext'),
		valueNow: meter.getAttribute('aria-valuenow'),
		spans,
		tick: !!target.querySelector('.tick'),
		neutral: target.querySelector('.hk-meter')!.classList.contains('hk-meter--neutral')
	};
	unmount(m);
	return out;
}

// Memory running is used against the plan: running, left, and over past
// the plan's tick (owner feedback 2026-10-21). A frozen machine holds none
// of it (I-1934).
describe('MemoryMeter', () => {
	it('draws running and the part over the plan past a tick', () => {
		const r = draw({ running: 36, limit: 32 });
		expect(r.split).toHaveLength(2);
		expect(r.valueNow).toBe('32');
		expect(r.spans.map((s) => s.kind)).toEqual(['run', 'over']);
		// Running fills the plan up to the tick; the bar holds all 36 GB.
		expect(r.spans[1].left).toBe(`${(32 / 36) * 100}%`);
		expect(r.spans[1].width).toBe(`${(4 / 36) * 100}%`);
		expect(r.tick).toBe(true);
	});

	it('leaves what is left as the empty track', () => {
		const r = draw({ running: 12, limit: 32 });
		expect(r.split).toHaveLength(2);
		expect(r.spans.map((s) => s.kind)).toEqual(['run']);
		expect(r.tick).toBe(false);
	});

	it('is a grey track with nothing running', () => {
		const r = draw({ running: 0, limit: 16 });
		expect(r.split).toHaveLength(2);
		expect(r.spans).toEqual([]);
		expect(r.neutral).toBe(true);
	});

	it('counts all of it as over with no plan memory', () => {
		const r = draw({ running: 8, limit: 0 });
		expect(r.spans.map((s) => s.kind)).toEqual(['over']);
	});
});
