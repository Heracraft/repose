import { describe, expect, it } from 'vitest';
import { forgetReturn, keepReturn, keptReturn, safeReturnPath } from './returnPath';

function memory() {
	const m = new Map<string, string>();
	return {
		getItem: (k: string) => m.get(k) ?? null,
		setItem: (k: string, v: string) => void m.set(k, v),
		removeItem: (k: string) => void m.delete(k)
	};
}

describe('safeReturnPath', () => {
	it('keeps a dashboard path and its query', () => {
		expect(safeReturnPath('/billing')).toBe('/billing');
		expect(safeReturnPath('/projects?new')).toBe('/projects?new');
		expect(safeReturnPath('/workspace')).toBe('/workspace');
	});

	it('refuses everything that could leave the dashboard', () => {
		for (const raw of [
			null,
			undefined,
			'',
			'billing',
			'//evil.example',
			'///evil.example',
			'/\\evil.example',
			'\\/evil.example',
			'https://evil.example/billing',
			'javascript:alert(1)',
			'/\tbilling',
			'/\n/evil.example',
			'/../../evil',
			'/' + 'a'.repeat(600)
		]) {
			expect(safeReturnPath(raw), String(raw)).toBeUndefined();
		}
	});

	it('refuses a return to a connect page', () => {
		expect(safeReturnPath('/connectors/connect/github')).toBeUndefined();
	});
});

describe('the kept return', () => {
	it('survives a round trip for the same provider only', () => {
		const s = memory();
		keepReturn('github', '/billing', s);
		expect(keptReturn('aws', s)).toBeUndefined();
		expect(keptReturn('github', s)).toBe('/billing');
		forgetReturn(s);
		expect(keptReturn('github', s)).toBeUndefined();
	});

	it('validates what storage holds', () => {
		const s = memory();
		keepReturn('github', '//evil.example', s);
		expect(keptReturn('github', s)).toBeUndefined();
		s.setItem('repose.connect.return', 'not json');
		expect(keptReturn('github', s)).toBeUndefined();
	});
});
