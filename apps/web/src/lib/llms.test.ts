import { describe, expect, it } from 'vitest';
import { DOCS } from './docs';
import { absoluteLinks, commandLines, docMarkdown, llmsTxt, ORIGIN } from './llms';

describe('llms.txt (I-412)', () => {
	it('lists every page as a fetchable .md', () => {
		const txt = llmsTxt();
		expect(txt.startsWith('# repose\n')).toBe(true);
		for (const d of DOCS) expect(txt).toContain(`(${ORIGIN}/docs/${d.slug}.md): `);
		expect(txt).toContain('~/.repose/cli-version');
	});

	// Every command the reference documents, by heading or by table row, has a
	// line with a description: a new shape in cli.md must not drop out unseen.
	it('names every command in the CLI reference (I-2780)', () => {
		const body = DOCS.find((d) => d.slug === 'cli')!.body;
		const usages = [...body.matchAll(/^(?:### |\| )`(repose [^`]+)`/gm)].map((m) =>
			m[1].replace(/\\\|/g, '|')
		);
		expect(usages.length).toBeGreaterThan(50);
		const lines = commandLines(body);
		for (const u of usages) {
			expect(
				lines.some((l) => l.startsWith(`- \`${u}\`: `) && l.length > u.length + 8),
				u
			).toBe(true);
		}
		expect(llmsTxt()).toContain('- `repose triggers fire NAME`: ');
	});

	it('makes docs links absolute .md links, anchors kept', () => {
		expect(absoluteLinks('see [Sync](/docs/sync#where-the-checkout-is) and [docs](/docs).')).toBe(
			`see [Sync](${ORIGIN}/docs/sync.md#where-the-checkout-is) and [docs](${ORIGIN}/docs/index.md).`
		);
		expect(absoluteLinks('[terms](/terms) [x](https://example.com/docs/a)')).toBe(
			'[terms](/terms) [x](https://example.com/docs/a)'
		);
	});

	it('a page is its title, description and body without frontmatter', () => {
		const md = docMarkdown(DOCS.find((d) => d.slug === 'cli')!);
		expect(md.startsWith('# CLI reference\n\n> ')).toBe(true);
		expect(md).not.toContain('\nsection: ');
		expect(md).toContain('repose exec');
		expect(md).not.toMatch(/\]\(\/docs/);
	});
});
