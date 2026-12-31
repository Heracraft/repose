import { describe, expect, it } from 'vitest';
import {
	FILL_CHUNK,
	fillStubs,
	heldMark,
	isWhole,
	keepLoadedText,
	leftOut as missing,
	nextStubs,
	spliceLight,
	toLight,
	withTurnText
} from './threadOpen';
import type { ThreadDetail, ToolStep, Turn } from './types';

const step = (id: string, extra: Partial<ToolStep> = {}): ToolStep => ({
	id,
	kind: 'bash',
	label: 'Run ls',
	status: 'ok',
	...extra
});
const leftOut = (id: string, bytes = 900): ToolStep =>
	step(id, { omitted: { bytes, fields: ['output'] } });
const turn = (i: number, extra: Partial<Turn> = {}): Turn =>
	({ id: `t${i}`, index: i, prompt: `p${i}`, created_at: '', steps: [], assistant_md: 'a', streaming: false, edited_files: [], context_tokens: 0, output_tokens: 0, ...extra }) as Turn;
const stub = (i: number): Turn => turn(i, { prompt: '', assistant_md: '', stub: true });
const thread = (turns: Turn[], light?: Partial<ThreadDetail['light']>): ThreadDetail =>
	({
		id: 'thr-1',
		machine: 'm',
		turns,
		queue: [],
		pending_approvals: [],
		light: light && { from: 0, total: turns.length, stubs: 0, mark: { n: turns.length, h: 'h' }, ...light }
	}) as unknown as ThreadDetail;

describe('heldMark', () => {
	it('names a copy, gaps too, and none with a running turn or one drawn ahead', () => {
		expect(heldMark(thread([turn(0), turn(1)], {}))).toBe('2.h');
		expect(heldMark(thread([turn(0), turn(1, { streaming: true })], { mark: { n: 1, h: 'h' } }))).toBe('1.h');
		expect(heldMark(thread([stub(0), turn(1)], {}))).toBe('2.h');
		expect(heldMark(thread([turn(0), turn(1, { streaming: true })], {}))).toBeUndefined();
		expect(heldMark(thread([turn(0), turn(1, { id: 'opt-turn-1' })], {}))).toBeUndefined();
		expect(heldMark(thread([turn(0)], { mark: { n: 2, h: 'h' } }))).toBeUndefined();
		expect(heldMark(thread([turn(0)]))).toBeUndefined();
	});
});

describe('spliceLight', () => {
	it('puts new turns behind the ones the page has', () => {
		const base = thread([turn(0), turn(1)], {});
		const out = spliceLight(thread([turn(2)], { from: 2, total: 3 }), base);
		expect(out.turns.map((t) => t.id)).toEqual(['t0', 't1', 't2']);
	});
	it('leaves the answer of an older daemon alone', () => {
		const whole = thread([turn(0)]);
		expect(spliceLight(whole, thread([turn(0), turn(1)], {}))).toBe(whole);
	});
	it('shows an old copy in place of a gap, and still asks for the turn', () => {
		const out = spliceLight(thread([stub(0), turn(1)], { stubs: 1 }), thread([turn(0), turn(1)], {}));
		expect(out.turns[0]).toMatchObject({ prompt: 'p0', stub: true });
		expect(nextStubs(out)).toEqual([0, 1]);
	});
});

describe('stubs', () => {
	const many = thread([...Array.from({ length: 100 }, (_, i) => stub(i)), turn(100)], { stubs: 100 });
	it('are asked for newest first, and no older than the page wants', () => {
		expect(nextStubs(many)).toEqual([100 - FILL_CHUNK, 100]);
		expect(nextStubs(many, 90)).toEqual([90, 100]);
		expect(nextStubs(many, 100)).toBeUndefined();
		expect(nextStubs(thread([turn(0)], {}))).toBeUndefined();
	});
	it('are filled only in the thread they were asked from', () => {
		expect(fillStubs(many, 98, [turn(98), turn(99)])?.turns[99].prompt).toBe('p99');
		expect(fillStubs(many, 98, [turn(7), turn(99)])).toBeUndefined();
	});
	it('do not take the place of a turn that came meanwhile', () => {
		const cur = thread([turn(0, { prompt: 'newer' })], {});
		expect(fillStubs(cur, 0, [turn(0)])?.turns[0].prompt).toBe('newer');
	});
});

describe('step text', () => {
	const light = turn(0, { steps: [leftOut('s1'), step('s2', { output: 'x' })] });
	const whole = turn(0, { steps: [step('s1', { output: 'long' }), step('s2', { output: 'x' })] });
	const loaded = withTurnText(light, whole);
	it('is put into the step it was left out of', () => {
		expect(loaded.steps[0]).toMatchObject({ output: 'long', omitted: { loaded: true } });
		expect(isWhole(thread([light]))).toBe(false);
		expect(isWhole(thread([loaded]))).toBe(true);
	});
	it('stays when the same turn comes again, and goes when the step has other text', () => {
		expect(keepLoadedText(light, loaded).steps[0].output).toBe('long');
		const changed = turn(0, { steps: [leftOut('s1', 1200), step('s2')] });
		expect(keepLoadedText(changed, loaded).steps[0].output).toBeUndefined();
	});
	it('is not saved with the copy for the next open', () => {
		const saved = toLight(thread([loaded], {})).turns[0].steps[0];
		expect(saved.output).toBeUndefined();
		expect(saved.omitted?.loaded).toBeUndefined();
	});
	it('is counted where it is still missing', () => {
		expect(missing(light.steps)).toBe(900);
		expect(missing(loaded.steps)).toBe(0);
	});
	it('reaches the steps of a subagent', () => {
		const sub = (s: ToolStep) => turn(0, { steps: [step('p', { kind: 'subagent', substeps: [s] })] });
		const out = withTurnText(sub(leftOut('c')), sub(step('c', { output: 'deep' })));
		expect(out.steps[0].substeps?.[0].output).toBe('deep');
	});
});
