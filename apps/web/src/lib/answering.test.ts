import { describe, it, expect } from 'vitest';
import {
	notAnsweringSince,
	notAnsweringText,
	parkedText,
	restingWaitText,
	sizedDownShort,
	sizedDownText
} from './answering';
import { bytes } from './format';

describe('notAnswering (I-1652)', () => {
	const since = '2026-11-26T03:32:00Z';
	const now = Date.parse('2026-11-26T03:36:30Z');
	it('says how long a running machine has been silent', () => {
		expect(notAnsweringText({ state: 'running', not_answering: { since } }, now)).toMatch(/\b4m\b/);
	});
	it('is never said of a frozen or a stopped machine', () => {
		expect(
			notAnsweringSince({ state: 'running', resting: { since }, not_answering: { since } })
		).toBeUndefined();
		expect(notAnsweringSince({ state: 'stopped', not_answering: { since } })).toBeUndefined();
		expect(notAnsweringText({ state: 'running' }, now)).toBe('');
	});
});

/** What a machine parked on mac-mini says, by what it waits for. */
const parkedFor = (waits_for: string) =>
	parkedText({
		state: 'running',
		host_name: 'mac-mini',
		parked: { since: '2026-11-27T03:00:00Z', waits_for }
	});

describe('parked (I-1672)', () => {
	const parked = { since: '2026-11-26T03:32:00Z', waits_for: 'login' };
	it('names the host', () => {
		expect(parkedText({ state: 'running', parked, host_name: 'mac-mini' })).toContain('mac-mini');
	});
	it('says nothing of a machine that is not running or not parked', () => {
		expect(parkedText({ state: 'stopped', parked })).toBe('');
		expect(parkedText({ state: 'running' })).toBe('');
	});
});

describe('bytes', () => {
	// review-dash 9: "1006 MB used" beside "1.6 GB used".
	it('says a gigabyte once a figure rounds to 1000 MB', () => {
		expect(bytes(1006 * 1024 * 1024)).toBe('1 GB');
		expect(bytes(999 * 1024 * 1024)).toBe('999 MB');
		expect(bytes(1.6 * 1024 * 1024 * 1024)).toBe('1.6 GB');
	});
});

describe('eventKind of a memory stop (pass2-dash N6)', () => {
	it('reads as stopped, not failed, amber, under Errors', async () => {
		const { eventKind } = await import('./events');
		const kind = eventKind('oom_stopped');
		expect(kind).toMatchObject({ tone: 'attention', group: 'error' });
		expect(kind.label).toContain('stopped');
		expect(kind.label).not.toContain('failed');
	});
});

describe('dashboardWords (pass2-dash N2)', () => {
	it("names New project, not the CLI's flag, as the second way out", async () => {
		const { dashboardWords } = await import('./refusal');
		// The api's facts, then its second way out.
		const facts = 'your Mac mac-mini is running as many machines as it can. Stop a or b there';
		const words = dashboardWords(
			`${facts}, or run it on repose's servers: repose run --host repose`
		);
		expect(words.startsWith(facts)).toBe(true);
		expect(words).toContain('New project');
		expect(words).not.toContain('--host');
	});
});

describe('sizedDownText (I-1680)', () => {
	const G = 1024 * 1024 * 1024;
	it('says what the VM got and what it gets alone', () => {
		const text = sizedDownText({
			state: 'running',
			vm: {
				vcpus: 2,
				mem_bytes: 3968 * 1024 * 1024,
				full_vcpus: 5,
				full_mem_bytes: 8 * G,
				sized_down: true
			}
		});
		for (const figure of [/\b2 vCPUs\b/, /\b3\.9 GB\b/, /\b5\b/, /\b8 GB\b/]) {
			expect(text).toMatch(figure);
		}
	});
	it('says nothing for a full-size, stopped or unsized machine', () => {
		const vm = {
			vcpus: 5,
			mem_bytes: 8 * G,
			full_vcpus: 5,
			full_mem_bytes: 8 * G,
			sized_down: false
		};
		expect(sizedDownText({ state: 'running', vm })).toBe('');
		expect(sizedDownText({ state: 'stopped', vm: { ...vm, sized_down: true } })).toBe('');
		expect(sizedDownText({ state: 'running' })).toBe('');
	});
});

describe('waits for the unlock (I-1682)', () => {
	it('a parked machine on a locked Mac waits for the unlock', () => {
		expect(parkedFor('unlock')).toContain('mac-mini');
		expect(parkedFor('unlock')).not.toBe(parkedFor('login'));
	});
	it('a machine resting as a save says what wakes it, and nothing otherwise', () => {
		const wakesAt = (waits_for: 'unlock' | 'login') =>
			restingWaitText({
				state: 'running',
				host_name: 'mac-mini',
				resting: { since: '2026-11-27T03:00:00Z', waits_for }
			});
		expect(wakesAt('unlock')).toContain('mac-mini');
		expect(wakesAt('unlock')).not.toBe(wakesAt('login'));
		expect(restingWaitText({ state: 'running', resting: { since: '2026-11-27T03:00:00Z' } })).toBe(
			''
		);
	});
});

describe('review-dash fixes (I-1690 amendment)', () => {
	const G = 1024 * 1024 * 1024;
	it('a machine parked by a restart through repose says its host is restarting', () => {
		expect(parkedFor('restart')).toContain('mac-mini');
		expect(parkedFor('restart')).toContain('restarting');
		expect(new Set(['restart', 'unlock', 'login'].map(parkedFor)).size).toBe(3);
	});
	it('a sized-down start has a short form for the header and the row', () => {
		expect(
			sizedDownShort({
				state: 'running',
				vm: { vcpus: 2, mem_bytes: 4 * G, full_vcpus: 5, full_mem_bytes: 8 * G, sized_down: true }
			})
		).toBe('2 of 5 vCPUs · 4 GB of 8 GB');
	});
});

describe('held on a Mac (I-1712)', () => {
	it('says what a Mac holds for a machine, 0 B while it rests as a save', async () => {
		const { heldText, sizeText } = await import('./format');
		expect(heldText(3.8 * 1024 ** 3)).toBe('3.8 GB held');
		expect(heldText(0)).toBe('0 B held');
		// No reading is not 0 (review pass 2, P2-2).
		expect(sizeText({ class: 'large', sized: false, state: 'running', vm: { vcpus: 5 } })).toBe('');
		const vm = { vcpus: 5 };
		expect(
			sizeText({ class: 'large', sized: false, state: 'running', mem_used_bytes: 0, vm })
		).toBe('0 B held');
		expect(
			sizeText({ class: 'large', sized: false, state: 'running', mem_used_bytes: 1 << 30 })
		).toBe('1 GB used');
	});
});
