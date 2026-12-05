import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { READY } from './OneCommand.svelte';

const index = join(__dirname, '..', '..', '..', 'content', 'docs', 'index.md');

// The machine's "Ready in Ns" is the docs quickstart's time for a run that
// creates the machine (DECISIONS I-668, F39): when index.md's figure
// changes, the picture changes with it.
describe('OneCommand', () => {
	it("shows the quickstart's ready time", () => {
		const m = readFileSync(index, 'utf8').match(/^Ready in ([\d.]+)s\.$/m);
		expect(m, 'index.md has a "Ready in Ns." line').not.toBeNull();
		expect(READY.match(/[\d.]+/)?.[0]).toBe(m![1]);

		// The machine's title shows it, and the story read aloud takes its figure from it.
		const src = readFileSync(join(__dirname, 'OneCommand.svelte'), 'utf8');
		expect(src).toMatch(/class="ready[^"]*"\s*>\s*\{READY\}/);
		const story = src.match(/const story =([\s\S]*?)const descId/);
		expect(story, 'OneCommand.svelte builds its story before descId').not.toBeNull();
		expect(story![1]).toContain('${READY.');
	});
});
