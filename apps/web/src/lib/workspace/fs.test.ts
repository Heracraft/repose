import { afterEach, describe, expect, it, vi } from 'vitest';
import { GET as getWorkspaceSandbox } from '../../routes/workspace-sandbox/+server';
import {
	buildFallbackBreadcrumbs,
	buildReposeCpCommand,
	canonicalizeEditedFileKey,
	detectNumericColumns,
	disambiguateFileLabels,
	extractMarkdownHeadings,
	formatFileAnchor,
	formatFileBytes,
	formatFileQuote,
	FsBlobCache,
	isCsvOrTsvName,
	isJsonOrJsonlName,
	isPdfMagicBytes,
	parseDelimitedTable,
	parseFileHref,
	parseMarkdownFrontmatter,
	parseStructuredJson,
	resolveRelativeFsPath,
	splitMiddleEllipsis
} from './fs';

describe('parseFileHref', () => {
	it('parses file:// URLs with #L single line and line ranges', () => {
		expect(parseFileHref('file:///home/dev/kanali/app.ts#L10')).toEqual({
			path: '/home/dev/kanali/app.ts',
			startLine: 10
		});
		expect(parseFileHref('file:///home/dev/kanali/app.ts#L10-L25')).toEqual({
			path: '/home/dev/kanali/app.ts',
			startLine: 10,
			endLine: 25
		});
		expect(parseFileHref('file:///home/dev/kanali/my%20file.ts#L25-L10')).toEqual({
			path: '/home/dev/kanali/my file.ts',
			startLine: 10,
			endLine: 25
		});
	});

	it('parses colon line and line-range syntax', () => {
		expect(parseFileHref('src/lib/app.ts:42')).toEqual({
			path: 'src/lib/app.ts',
			startLine: 42
		});
		expect(parseFileHref('src/lib/app.ts:10-25')).toEqual({
			path: 'src/lib/app.ts',
			startLine: 10,
			endLine: 25
		});
		expect(parseFileHref('src/lib/app.ts:12:4')).toEqual({
			path: 'src/lib/app.ts',
			startLine: 12
		});
	});

	it('handles bare paths and non-line hashes cleanly', () => {
		expect(parseFileHref('file:///tmp/shots/')).toEqual({ path: '/tmp/shots/' });
		expect(parseFileHref('docs/DESIGN.md#section-1')).toEqual({ path: 'docs/DESIGN.md' });
	});
});

describe('formatFileAnchor & formatFileQuote', () => {
	it('formats line anchors and chat quotes', () => {
		expect(formatFileAnchor('a/b.ts')).toBe('a/b.ts');
		expect(formatFileAnchor('a/b.ts', 12)).toBe('a/b.ts#L12');
		expect(formatFileAnchor('a/b.ts', 12, 20)).toBe('a/b.ts#L12-L20');
		expect(formatFileQuote('a/b.ts', 12)).toBe('@a/b.ts:L12 ');
		expect(formatFileQuote('a/b.ts', 12, 20)).toBe('@a/b.ts:L12-L20 ');
	});
});

describe('parseMarkdownFrontmatter', () => {
	it('extracts YAML frontmatter as key/value rows and strips it from body', () => {
		const md = [
			'---',
			'title: "Workspace File Viewer"',
			'section: Using repose',
			'order: 12.2',
			'tags:',
			'  - files',
			'  - preview',
			'---',
			'',
			'# Heading',
			'Body copy.'
		].join('\n');

		const parsed = parseMarkdownFrontmatter(md);
		expect(parsed.entries).toEqual([
			{ key: 'Title', value: 'Workspace File Viewer' },
			{ key: 'Section', value: 'Using repose' },
			{ key: 'Order', value: '12.2' },
			{ key: 'Tags', value: 'files, preview' }
		]);
		expect(parsed.body.trimStart()).toBe('# Heading\nBody copy.');
	});

	it('leaves documents without frontmatter unchanged', () => {
		const md = '# Plain doc\n\n---\nHorizontal rule.';
		expect(parseMarkdownFrontmatter(md)).toEqual({ entries: [], body: md });
	});
});

describe('extractMarkdownHeadings', () => {
	it('extracts headings outside fenced code blocks and deduplicates slugs', () => {
		const md = [
			'---',
			'title: Doc',
			'---',
			'# Overview',
			'```md',
			'# Not a heading',
			'```',
			'## Setup `fast`',
			'### Setup',
			'## [Links](https://example.com) & Details'
		].join('\n');

		expect(extractMarkdownHeadings(md)).toEqual([
			{ level: 1, text: 'Overview', slug: 'overview' },
			{ level: 2, text: 'Setup fast', slug: 'setup-fast' },
			{ level: 3, text: 'Setup', slug: 'setup' },
			{ level: 2, text: 'Links & Details', slug: 'links-details' }
		]);

		const dup = extractMarkdownHeadings('# Intro\n## Intro\n### Intro');
		expect(dup.map((h) => h.slug)).toEqual(['intro', 'intro-2', 'intro-3']);
	});
});

describe('parseDelimitedTable', () => {
	it('parses RFC-4180 CSV with quoted commas, escaped quotes, and embedded newlines', () => {
		const csv = [
			'name,notes,count',
			'"Alice, A.","Says ""hello""',
			'line 2",42',
			'Bob,Plain,7'
		].join('\r\n');

		const res = parseDelimitedTable(csv, ',');
		expect(res.headers).toEqual(['name', 'notes', 'count']);
		expect(res.rows).toEqual([
			['Alice, A.', 'Says "hello"\r\nline 2', '42'],
			['Bob', 'Plain', '7']
		]);
		expect(res.totalRows).toBe(2);
		expect(res.truncated).toBe(false);
	});

	it('parses TSV and enforces row truncation cap', () => {
		const tsv = 'a\tb\n1\t2\n3\t4\n5\t6\n';
		const res = parseDelimitedTable(tsv, '\t', 2);
		expect(res.headers).toEqual(['a', 'b']);
		expect(res.rows).toEqual([
			['1', '2'],
			['3', '4']
		]);
		expect(res.totalRows).toBe(3);
		expect(res.truncated).toBe(true);
	});
});

describe('parseStructuredJson', () => {
	it('parses JSON and JSONL safely', () => {
		const j = parseStructuredJson('{"ok": true, "n": 3}', false);
		expect(j).toEqual({ ok: true, value: { ok: true, n: 3 }, isJsonl: false });

		const jl = parseStructuredJson('{"a":1}\n{"a":2}\n', true);
		expect(jl).toEqual({ ok: true, value: [{ a: 1 }, { a: 2 }], isJsonl: true });
	});

	it('rejects oversized and invalid JSON gracefully', () => {
		const huge = 'x'.repeat(260 * 1024);
		const bigRes = parseStructuredJson(huge, false);
		expect(bigRes.ok).toBe(false);
		if (!bigRes.ok) expect(bigRes.reason).toBe('too_large');

		const badRes = parseStructuredJson('{bad', false);
		expect(badRes.ok).toBe(false);
		if (!badRes.ok) expect(badRes.reason).toBe('invalid');
	});
});

describe('resolveRelativeFsPath', () => {
	it('resolves sibling, parent, absolute, and home paths', () => {
		expect(resolveRelativeFsPath('/home/dev/kanali/docs/README.md', './DESIGN.md')).toBe(
			'/home/dev/kanali/docs/DESIGN.md'
		);
		expect(resolveRelativeFsPath('/home/dev/kanali/docs/README.md', '../assets/shot.png')).toBe(
			'/home/dev/kanali/assets/shot.png'
		);
		expect(resolveRelativeFsPath('/home/dev/kanali/docs/README.md', '/tmp/out.txt')).toBe(
			'/tmp/out.txt'
		);
		expect(resolveRelativeFsPath('/home/dev/kanali/docs/README.md', '~/notes.md')).toBe(
			'~/notes.md'
		);
	});
});

describe('isPdfMagicBytes', () => {
	it('verifies %PDF- magic header', () => {
		const valid = new TextEncoder().encode('%PDF-1.7\n...');
		const htmlSpoof = new TextEncoder().encode('<html><body>not a pdf</body></html>');
		expect(isPdfMagicBytes(valid)).toBe(true);
		expect(isPdfMagicBytes(valid.buffer)).toBe(true);
		expect(isPdfMagicBytes(htmlSpoof)).toBe(false);
		expect(isPdfMagicBytes(new Uint8Array([0x25, 0x50]))).toBe(false);
	});
});

describe('formatFileBytes, buildReposeCpCommand, extension detectors', () => {
	it('formats byte sizes and shell-safe repose cp commands', () => {
		expect(formatFileBytes(512)).toBe('512 B');
		expect(formatFileBytes(2048)).toBe('2.0 KB');
		expect(formatFileBytes(5 * 1024 * 1024)).toBe('5.0 MB');
		expect(buildReposeCpCommand('kanali', '/tmp/report.pdf')).toBe(
			'repose cp kanali:/tmp/report.pdf .'
		);
		expect(buildReposeCpCommand('kanali', '/tmp/my report.pdf')).toBe(
			"repose cp 'kanali:/tmp/my report.pdf' ."
		);
		expect(isCsvOrTsvName('metrics.CSV')).toBe(',');
		expect(isCsvOrTsvName('data.tsv')).toBe('\t');
		expect(isCsvOrTsvName('readme.md')).toBeNull();
		expect(isJsonOrJsonlName('package.json')).toBe('json');
		expect(isJsonOrJsonlName('events.jsonl')).toBe('jsonl');
		expect(isJsonOrJsonlName('app.ts')).toBeNull();
	});
});

describe('FsBlobCache', () => {
	afterEach(() => {
		vi.restoreAllMocks();
	});

	it('evicts by entry count and byte cap while revoking every evicted object URL', () => {
		let seq = 0;
		const revoked: string[] = [];
		vi.spyOn(URL, 'createObjectURL').mockImplementation(() => `blob:test-${++seq}`);
		vi.spyOn(URL, 'revokeObjectURL').mockImplementation((u) => {
			revoked.push(u);
		});

		const cache = new FsBlobCache({ maxEntries: 2, maxBytes: 100 });
		const b1 = new Blob(['a'.repeat(40)], { type: 'image/png' });
		const b2 = new Blob(['b'.repeat(40)], { type: 'image/png' });
		const b3 = new Blob(['c'.repeat(40)], { type: 'image/png' });

		const e1 = cache.set('m:/1.png', b1, 'etag1');
		const e2 = cache.set('m:/2.png', b2, 'etag2');
		expect(cache.stats()).toEqual({ entries: 2, bytes: 80 });

		// Touch e1 so e2 becomes LRU.
		expect(cache.get('m:/1.png')?.url).toBe(e1.url);

		// Adding e3 exceeds both maxEntries (3 > 2) and maxBytes (120 > 100); e2 is evicted first.
		cache.set('m:/3.png', b3, 'etag3');
		expect(revoked).toContain(e2.url);
		expect(cache.get('m:/2.png')).toBeUndefined();
		expect(cache.get('m:/1.png')?.url).toBe(e1.url);
		expect(cache.stats()).toEqual({ entries: 2, bytes: 80 });

		cache.clear();
		expect(revoked.length).toBe(3);
		expect(cache.stats()).toEqual({ entries: 0, bytes: 0 });
	});
});

describe('splitMiddleEllipsis & detectNumericColumns', () => {
	it('splits long filenames while keeping distinguishing tails intact', () => {
		expect(splitMiddleEllipsis('short.png')).toEqual({ head: 'short.png', tail: '' });
		expect(splitMiddleEllipsis('desktop-dark-chips.png')).toEqual({
			head: 'desktop-dark',
			tail: '-chips.png'
		});
		expect(splitMiddleEllipsis('desktop-dark-dollar.png')).toEqual({
			head: 'desktop-dark-',
			tail: 'dollar.png'
		});
	});

	it('detects numeric CSV columns including currency, percentages, and formatted numbers', () => {
		const rows = [
			['api', '128', '$1,240.50', '99.4%', 'ok'],
			['web', '64', '$890.00', '98.1%', 'warn'],
			['worker', '-', '$0', '100%', 'ok']
		];
		expect(detectNumericColumns(rows, 5)).toEqual([false, true, true, true, false]);
	});
});

describe('buildFallbackBreadcrumbs', () => {
	it('builds ~-shortened interactive parent breadcrumbs under $HOME and repo', () => {
		const homeRes = buildFallbackBreadcrumbs('/home/dev/workspace-demo/.env', {
			homeDir: '/home/dev'
		});
		expect(homeRes.displayPath).toBe('~/workspace-demo/.env');
		expect(homeRes.parentPath).toBe('/home/dev/workspace-demo');
		expect(homeRes.crumbs).toEqual([
			{ name: '~', path: '/home/dev' },
			{ name: 'workspace-demo', path: '/home/dev/workspace-demo' },
			{ name: '.env', path: '/home/dev/workspace-demo/.env' }
		]);

		const repoRes = buildFallbackBreadcrumbs('/tmp/workspace-demo/src/missing.go', {
			worktreePath: '/tmp/workspace-demo'
		});
		expect(repoRes.displayPath).toBe('workspace-demo/src/missing.go');
		expect(repoRes.parentPath).toBe('/tmp/workspace-demo/src');
		expect(repoRes.crumbs.map((c) => c.name)).toEqual(['workspace-demo', 'src', 'missing.go']);

		const tmpRes = buildFallbackBreadcrumbs('/tmp/shots/.env');
		expect(tmpRes.displayPath).toBe('/tmp/shots/.env');
		expect(tmpRes.parentPath).toBe('/tmp/shots');
		expect(tmpRes.crumbs).toEqual([
			{ name: '/tmp', path: '/tmp' },
			{ name: 'shots', path: '/tmp/shots' },
			{ name: '.env', path: '/tmp/shots/.env' }
		]);

		const denied = buildFallbackBreadcrumbs('/etc/passwd', { outsideAllowed: true });
		expect(denied.crumbs).toEqual([]);
		expect(denied.parentPath).toBeNull();
	});
});

describe('canonicalizeEditedFileKey & disambiguateFileLabels', () => {
	it('normalizes relative and worktree-absolute duplicates to one key', () => {
		expect(canonicalizeEditedFileKey('./src/gateway.go', '/home/dev/app')).toBe('src/gateway.go');
		expect(canonicalizeEditedFileKey('/home/dev/app/src/gateway.go', '/home/dev/app')).toBe(
			'src/gateway.go'
		);
	});

	it('disambiguates colliding basenames with shortest parent segments', () => {
		expect(
			disambiguateFileLabels([
				'/repo/src/gateway.go',
				'/repo/cmd/gateway.go',
				'/repo/README.md'
			])
		).toEqual(['src/gateway.go', 'cmd/gateway.go', 'README.md']);
	});
});

describe('/workspace-sandbox HTTP route', () => {
	it('serves an opaque-origin sandbox HTML shell with strict CSP headers', async () => {
		const res = await getWorkspaceSandbox({} as Parameters<typeof getWorkspaceSandbox>[0]);
		expect(res.status).toBe(200);
		expect(res.headers.get('content-type')).toBe('text/html; charset=utf-8');
		expect(res.headers.get('x-content-type-options')).toBe('nosniff');
		expect(res.headers.get('cache-control')).toBe('public, max-age=3600');
		const csp = res.headers.get('content-security-policy') ?? '';
		expect(csp).toContain('sandbox allow-scripts');
		expect(csp).not.toContain('allow-same-origin');
		expect(csp).toContain("default-src 'none'");
		expect(csp).toContain("connect-src 'none'");
		expect(csp).toContain("form-action 'none'");
		expect(csp).toContain("base-uri 'none'");
		expect(csp).toContain("frame-ancestors 'self'");
		const html = await res.text();
		expect(html).toContain('repose:render-html');
		expect(html).toContain('repose:sandbox-ready');
		expect(html).toContain('event.source !== window.parent');
	});
});
