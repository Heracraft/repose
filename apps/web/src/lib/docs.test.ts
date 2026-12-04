import { describe, expect, it } from 'vitest';
import {
	DOCS,
	FIGURE,
	MOVED,
	NOBREAK_MAX,
	SECTIONS,
	closestDocs,
	docBySlug,
	highlightNix,
	movedDoc,
	renderShell,
	SEARCH,
	searchDocs,
	slugify
} from './docs';
import { unaskedIn } from './unasked';

// Every /docs link in the docs names a page that exists and, when it has a
// #fragment, a heading on that page: a renamed heading otherwise breaks
// links silently.
describe('user docs', () => {
	it('has an overview and puts every page in a known section', () => {
		expect(docBySlug('index')).toBeDefined();
		for (const d of DOCS) {
			expect(SECTIONS, d.slug).toContain(d.section);
			expect(d.title, d.slug).not.toBe(d.slug);
			expect(d.description, d.slug).not.toBe('');
		}
	});

	it('links only to pages and headings that exist', () => {
		const broken: string[] = [];
		for (const d of DOCS) {
			for (const [, slug, anchor] of d.body.matchAll(
				/\]\(\/docs(?:\/([a-z0-9-]+))?(?:#([a-z0-9-]+))?\)/g
			)) {
				const target = docBySlug(slug ?? 'index');
				if (!target) {
					broken.push(`${d.slug} -> /docs/${slug}`);
					continue;
				}
				// A heading's id, or an old anchor kept alive with <a id="..."> where
				// a cut section's words now live.
				if (
					anchor &&
					!target.headings.some((h) => h.id === anchor) &&
					!target.html.includes(`id="${anchor}"`)
				) {
					broken.push(`${d.slug} -> /docs/${slug ?? ''}#${anchor}`);
				}
			}
		}
		expect(broken).toEqual([]);
	});

	// The docs grew back to 72k words after the 2026-09 trim because only
	// phrasings were checked. These hold the shape instead: short pages,
	// and short paragraphs (docs trim, 2026-12-02).
	const words = (html: string) =>
		html
			.replace(/<pre[\s\S]*?<\/pre>/g, '')
			.replace(/<[^>]+>/g, ' ')
			.split(/\s+/)
			.filter(Boolean).length;

	it('keeps every page short', () => {
		const long = DOCS.filter((d) => words(d.html) > (d.slug === 'cli' ? 6500 : 1300)).map(
			(d) => `${d.slug}: ${words(d.html)} words`
		);
		expect(long).toEqual([]);
	});

	it('keeps every paragraph under 60 words', () => {
		const long: string[] = [];
		for (const d of DOCS) {
			for (const [, p] of d.html.matchAll(/<p>([\s\S]*?)<\/p>/g)) {
				const n = words(p);
				if (n > 60) long.push(`${d.slug} (${n}): ${p.replace(/<[^>]+>/g, '').slice(0, 60)}`);
			}
		}
		expect(long).toEqual([]);
	});

	it('renders a tabs block as tabs, each pane but the first hidden', () => {
		const d = DOCS.find((x) => x.html.includes('class="tabs"'));
		expect(d, 'a page with Dashboard | CLI tabs').toBeTruthy();
		const block = d!.html.slice(d!.html.indexOf('<div class="tabs">'));
		expect(block).toMatch(/role="tab"[^>]*aria-selected="true"/);
		expect(block).toMatch(/class="tab-pane"[^>]*hidden/);
		expect(d!.html).not.toMatch(/^::: tabs/m);
	});

	it('uses no em dashes', () => {
		for (const d of DOCS) expect(d.body.includes('—'), d.slug).toBe(false);
	});

	// Help the reader asked for is welcome; help nobody asked for is cut
	// (DECISIONS I-485). The phrasings a grep can catch are in unasked.ts.
	it('asks nothing of the reader it did not ask for', () => {
		expect(DOCS.flatMap((d) => unaskedIn(d.slug, d.body))).toEqual([]);
	});

	// Plans, not a card and not an hourly meter (DECISIONS I-289): the docs
	// send nobody to add a card and quote no price per hour. billing, cli
	// and limits are checked once their owners' rewrite lands (their pages
	// are still the hourly ones on this branch); the rest must be clean now.
	it('promises no card step, no hourly price, and has no stale release notes', () => {
		const stillHourly = new Set(['billing', 'cli', 'limits']);
		for (const d of DOCS) {
			expect(d.text.includes('add a card'), d.slug).toBe(false);
			expect(d.text.includes('not in a release yet'), d.slug).toBe(false);
			if (stillHourly.has(d.slug)) continue;
			expect(d.text.toLowerCase().includes('per hour'), d.slug).toBe(false);
			expect(/\$\d+(\.\d+)?\/h\b/.test(d.text), d.slug).toBe(false);
		}
	});

	it('gives every page its own title and a place in its section', () => {
		const titles = new Set(DOCS.map((d) => d.title));
		expect(titles.size).toBe(DOCS.length);
		const places = new Set(DOCS.map((d) => `${d.section}/${d.order}`));
		expect(places.size).toBe(DOCS.length);
	});

	it('slugs headings the way links spell them', () => {
		expect(slugify("What you'll get")).toBe('what-youll-get');
		expect(slugify('`repose open`')).toBe('repose-open');
		expect(slugify('Things that don’t work yet')).toBe('things-that-dont-work-yet');
	});

	it('lists every page, with its section, for an empty query', () => {
		const all = searchDocs('  ');
		expect(all.map((r) => r.entry.slug)).toEqual(DOCS.map((d) => d.slug));
		expect(all.map((r) => r.entry.context)).toEqual(DOCS.map((d) => d.section));
		expect(all.every((r) => !r.snippet && !r.label.some((p) => p.hit))).toBe(true);
	});

	it('lands every entry on a heading the page has', () => {
		for (const e of SEARCH) {
			if (e.kind === 'page') continue;
			// A table above a page's first heading lands on the page.
			if (e.id === undefined && e.kind === 'item') continue;
			const doc = docBySlug(e.slug)!;
			expect(
				doc.headings.map((h) => h.id),
				`${e.label} in ${e.slug}`
			).toContain(e.id);
		}
	});

	it('marks the query in a label, and snippets only a match in the text', () => {
		for (const q of ['snap', 'cores memory', 'secret', '--temp']) {
			for (const r of searchDocs(q)) {
				expect(r.label.map((p) => p.text).join('')).toBe(r.entry.label);
				if (r.snippet) {
					expect(
						r.snippet.some((p) => p.hit),
						`${q}: ${r.entry.label}`
					).toBe(true);
					const text = r.snippet
						.map((p) => p.text)
						.join('')
						.replace(/^…/, '');
					expect(r.entry.body).toContain(text);
					expect(text).not.toMatch(/-{3,}/);
				} else {
					const marked = [...r.label, ...r.context]
						.filter((p) => p.hit)
						.map((p) => p.text.toLowerCase());
					expect(
						q.split(' ').every((t) => marked.includes(t)),
						`${q}: ${r.entry.label}`
					).toBe(true);
				}
			}
		}
	});

	it('sends a moved page on to its new slug', () => {
		expect(movedDoc('tutorial-your-chrome')).toBe('your-chrome');
		expect(docBySlug(movedDoc('tutorial-your-chrome') ?? '')).toBeDefined();
		expect(movedDoc('your-chrome')).toBeUndefined();
		// /docs/quickstart is the overview (slug 'index', served at /docs)
		// and /docs/pricing the plans page.
		expect(movedDoc('quickstart')).toBe('index');
		expect(docBySlug('index')!.title).toBe('Quickstart');
		expect(movedDoc('pricing')).toBe('billing');
		// An old slug is never a live page's, or the redirect would hide it.
		for (const [from, to] of Object.entries(MOVED)) {
			expect(docBySlug(from), from).toBeUndefined();
			expect(docBySlug(to), to).toBeDefined();
		}
	});

	// "100 GB" never breaks between the number and its unit.
	it('marks the figures in a table', () => {
		for (const f of ['100 GB', '1 TB', '$29*', '$0.05', '4 vCPUs', '12%', '8']) {
			expect(FIGURE.test(f), f).toBe(true);
		}
		for (const f of ['Solo', 'day 3', '30 minutes', '8 GB: one large']) {
			expect(FIGURE.test(f), f).toBe(false);
		}
		const billing = docBySlug('billing')!.html;
		expect(billing).toContain('<td class="num">100 GB</td>');
		expect(billing).toContain('<td class="num">$89</td>');
		expect(billing).not.toContain('<td class="num">Solo</td>');
		// A heading over a column of figures sits right with them.
		const machine = docBySlug('machine')!.html;
		expect(machine).toContain('<th class="num">Cores</th>');
		expect(machine).toContain('<th class="num">Disk</th>');
		expect(machine).toContain('<th>Size</th>');
	});

	// The rail lists h2s and h3s; a command heading shows as its command.
	it('gives each section a label for the rail', () => {
		const cli = docBySlug('cli')!.headings;
		expect(cli.filter((h) => h.depth === 3).length).toBeGreaterThanOrEqual(29);
		const label = (id: string) => cli.find((h) => h.id === id)?.label;
		expect(label('repose-run-project')).toBe('repose run');
		expect(label('repose-mcp-forward-name')).toBe('repose mcp forward');
		expect(label('repose-cp-src-dst')).toBe('repose cp');
		expect(label('which-project')).toBe('Which project');
		expect(cli.find((h) => h.text === 'config.toml')?.label).toBe('config.toml');
	});

	it('puts the first line of a code block in its own span', () => {
		const html = docBySlug('lifecycle')!.html;
		expect(html).toContain('<code class="language-shell"><span class="l1">');
		// Plain output has no Copy button and no span.
		expect(docBySlug('index')!.html).not.toContain('language-text"><span class="l1">');
	});

	// The grammar's bare `parser` export has no highlight tags (they live on
	// nixLanguage), which rendered every block as plain text.
	it('highlights nix blocks', () => {
		const out = highlightNix('{ pkgs, ... }:\n{\n  # a\n  x = with pkgs; [ "s" true 1 ];\n}\n');
		for (const tok of ['tok-comment', 'tok-keyword', 'tok-string', 'tok-bool', 'tok-number']) {
			expect(out, tok).toContain(`class="${tok}"`);
		}
		expect(highlightNix('x = "<b>";')).toContain('&lt;b&gt;');
	});

	it('highlights shell, toml and json blocks and gives each a copy button', () => {
		// Program output is ```text: plain, nothing to copy. Every highlighted
		// block has its copy button.
		expect(DOCS.some((d) => d.html.includes('<code class="language-text">'))).toBe(true);
		for (const d of DOCS) {
			expect(d.html.match(/class="copy"/g)?.length ?? 0, d.slug).toBe(
				d.html.match(/<div class="code">/g)?.length ?? 0
			);
		}
	});

	it('copies only the commands of a block with prompts', () => {
		const { html, copy } = renderShell(
			'$ repose ls\nPROJECT  STATE\n\n$ repose stop "a"\nStopped a.'
		);
		expect(copy).toBe('repose ls\nrepose stop "a"');
		expect(html).toContain('<span class="prompt">$ </span>');
		expect(html).toContain('<span class="output">Stopped a.</span>');
		expect(renderShell('repose run # go').copy).toBe('repose run # go');
		// A command that goes on past a trailing backslash is copied whole.
		expect(renderShell('$ repose run \\\n    --temp\nStarted.').copy).toBe(
			'repose run \\\n    --temp'
		);
	});

	it('fits every code block in the reading column, clear of its Copy button', () => {
		// Code blocks scroll sideways rather than wrap (DECISIONS I-345), so the
		// docs are written to fit. From 1280 wide up, where the column is the
		// narrowest above a phone, a block holds 70 columns of 13px monospace,
		// and the Copy button covers the last 8 of the first line. On a phone a
		// long line scrolls, as it would in a terminal.
		const COLUMNS = 70;
		const UNDER_COPY = 8;
		const long: string[] = [];
		let blocks = 0;
		for (const d of DOCS) {
			for (const [, lang, code] of d.body.matchAll(/^```(\w*)\n([\s\S]*?)^```$/gm)) {
				blocks++;
				code
					.replace(/\n$/, '')
					.split('\n')
					.forEach((line, i) => {
						const limit = i === 0 && lang !== 'text' ? COLUMNS - UNDER_COPY : COLUMNS;
						const width = [...line.replace(/\t/g, '  ')].length;
						if (width > limit) long.push(`${d.slug}: ${width} > ${limit}: ${line}`);
					});
			}
		}
		expect(blocks).toBeGreaterThan(100);
		expect(long).toEqual([]);
	});

	// A span that never breaks is only safe while it fits a phone's
	// column; a longer one must be allowed to wrap, or the page scrolls
	// sideways (a 44-character URL on notifications did).
	it('keeps only short inline code spans on one line', () => {
		const long: string[] = [];
		let kept = 0;
		for (const d of DOCS) {
			for (const [, text] of d.html.matchAll(/<code class="nobreak">([^<]*)<\/code>/g)) {
				kept++;
				if (text.length > NOBREAK_MAX) long.push(`${d.slug}: ${text}`);
			}
		}
		expect(kept).toBeGreaterThan(100);
		expect(long).toEqual([]);
		expect(docBySlug('notifications')!.html).toContain(
			'<code>https://user:password@ntfy.example.com/topic</code>'
		);
	});

	it("breaks code with spaces at its spaces, not at a flag's hyphens", () => {
		const html = docBySlug('cli')!.html;
		expect(html).toContain(
			'<code><span class="nobreak">--api-url</span> <span class="nobreak">URL</span></code>'
		);
	});

	it('scrolls a code block instead of wrapping it', () => {
		const html = DOCS.find((d) => d.html.includes('<code class="language-text">'))!.html;
		expect(html).not.toContain('class="line"');
	});
});

// The docs 404 lists the pages closest to the slug asked for (spec 2.2).
describe('closestDocs', () => {
	const slugs = (s: string) => closestDocs(s).map((d) => d.slug);

	it('ranks the longest shared prefix first', () => {
		expect(slugs('secret')[0]).toBe('secrets');
		expect(slugs('cli-ref')[0]).toBe('cli');
	});

	it('matches a word of a title or slug', () => {
		expect(slugs('chrome')).toContain('your-chrome');
		expect(slugs('lifecycl')).toContain('lifecycle');
	});

	it('puts a whole slug before a word of a title, and skips short words', () => {
		expect(slugs('agent')[0]).toBe('agents');
		expect(slugs('and')).toEqual(['index']);
	});

	it('holds to six pages, in sidebar order among equals', () => {
		const tutorials = DOCS.filter((d) => d.slug.startsWith('tutorial-')).map((d) => d.slug);
		expect(slugs('tutorial')).toEqual(tutorials.slice(0, 6));
		expect(closestDocs('tutorial').length).toBeLessThanOrEqual(6);
	});

	it('falls back to the Quickstart when nothing shares four letters', () => {
		expect(slugs('zzzz')).toEqual(['index']);
		expect(slugs('')).toEqual(['index']);
	});
});
