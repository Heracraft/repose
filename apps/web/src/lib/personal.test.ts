import { describe, expect, it } from 'vitest';
import { machineNixLine, rebuildSummary } from './personal';

const ch = (slug: string, running: boolean) => ({
	project_id: slug,
	slug,
	revision_id: 'r',
	running
});

describe('rebuildSummary', () => {
	it('names every machine, a running one apart from a stopped one', () => {
		expect(rebuildSummary([])).toBe('');
		expect(rebuildSummary([ch('blog', true)])).toContain('blog');
		expect(rebuildSummary([ch('blog', true)])).not.toBe(rebuildSummary([ch('blog', false)]));
		// The running ones first, then the stopped.
		const mixed = rebuildSummary([ch('docs', false), ch('blog', true), ch('api', true)]);
		for (const slug of ['blog', 'api', 'docs']) expect(mixed).toContain(slug);
		expect(mixed.indexOf('api')).toBeLessThan(mixed.indexOf('docs'));
		const stopped = rebuildSummary([ch('cron', false), ch('mail', false)]);
		expect(stopped).toContain('cron');
		expect(stopped).toContain('mail');
	});
});

describe('machineNixLine', () => {
	it('reads the line from a machine.nix location', () => {
		expect(machineNixLine("syntax error at machine.nix:2:3, unexpected ']'")).toBe(2);
		expect(machineNixLine('error at fragment.nix:4:1')).toBeUndefined();
		expect(machineNixLine(undefined)).toBeUndefined();
	});
});
