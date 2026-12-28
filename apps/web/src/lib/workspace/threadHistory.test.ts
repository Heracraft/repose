import { beforeEach, describe, expect, it } from 'vitest';
import { threadHistory } from './threadHistory.svelte';

describe('threadHistory', () => {
	beforeEach(() => threadHistory.reset());

	it('steps back to the thread left and forward again without recording the step', () => {
		threadHistory.record('m', 'a');
		threadHistory.record('m', 'b');
		threadHistory.record('m', 'c');
		expect(threadHistory.canBack).toBe(true);
		expect(threadHistory.canForward).toBe(false);

		const back = threadHistory.step(-1);
		expect(back).toEqual({ machine: 'm', threadId: 'b' });
		// The store's selectThread records the thread the step opened: the history keeps its place.
		threadHistory.record('m', 'b');
		expect(threadHistory.canForward).toBe(true);
		expect(threadHistory.step(1)).toEqual({ machine: 'm', threadId: 'c' });
	});

	it('drops the forward entries when a new thread opens after a step back', () => {
		threadHistory.record('m', 'a');
		threadHistory.record('m', 'b');
		threadHistory.step(-1);
		threadHistory.record('m', 'a');
		threadHistory.record('m', 'z');
		expect(threadHistory.canForward).toBe(false);
		expect(threadHistory.previous).toEqual({ machine: 'm', threadId: 'a' });
	});

	it('does not record the open thread twice and skips a deleted thread', () => {
		threadHistory.record('m', 'a');
		threadHistory.record('m', 'a');
		threadHistory.record('m', 'b');
		threadHistory.record('m', 'c');
		const target = threadHistory.step(-1, (ref) => ref.threadId !== 'b');
		expect(target).toEqual({ machine: 'm', threadId: 'a' });
		expect(threadHistory.canBack).toBe(false);
	});

	it('forgets a deleted thread and keeps its place', () => {
		threadHistory.record('m', 'a');
		threadHistory.record('m', 'b');
		threadHistory.record('m', 'c');
		threadHistory.forget('m', 'b');
		expect(threadHistory.previous).toEqual({ machine: 'm', threadId: 'a' });
	});
});
