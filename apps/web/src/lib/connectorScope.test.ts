import { describe, expect, it } from 'vitest';
import { scopeText } from './connectorScope';

describe('scopeText', () => {
	it('keeps a named scope as its identifier', () => {
		expect(scopeText('editor')).toEqual({ text: 'editor', named: true });
	});

	it('writes a narrow repository scope without the api grammar', () => {
		const s = scopeText('repo:edit:heracraft/skills');
		expect(s.named).toBe(false);
		expect(s.text).not.toContain(':');
		expect(s.text).toContain('heracraft/skills');
	});

	it('joins several needs and keeps a product with no resource', () => {
		const s = scopeText('repo:read:a/b,logs:edit');
		expect(s.named).toBe(false);
		expect(s.text.split(', ')).toHaveLength(2);
		expect(s.text).toContain('logs');
	});

	it('leaves a scope it cannot parse as it is', () => {
		expect(scopeText('thing:other')).toEqual({ text: 'thing:other', named: true });
	});
});
