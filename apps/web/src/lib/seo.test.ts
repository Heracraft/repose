import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { DOCS, MOVED } from './docs';
import { ORIGIN } from './links';
import { llmsTxt } from './llms';
import { OWN_HARDWARE, PLANS } from './plans';
import {
	ROBOTS_DISALLOW_PATHS,
	canonicalUrl,
	docJsonLd,
	docPageTitle,
	homeJsonLd,
	isPublicIndexablePath,
	jsonLdScript,
	legalJsonLd,
	robotsTxt,
	sitemapUrls,
	sitemapXml
} from './seo';

const read = (rel: string) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8');

describe('SEO technical guardrails (I-2601)', () => {
	it('builds canonical URLs on ORIGIN with trailing slashes normalized', () => {
		expect(canonicalUrl('/')).toBe(`${ORIGIN}/`);
		expect(canonicalUrl('/docs')).toBe(`${ORIGIN}/docs`);
		expect(canonicalUrl('/docs/')).toBe(`${ORIGIN}/docs`);
		expect(canonicalUrl('/docs/agents///')).toBe(`${ORIGIN}/docs/agents`);
	});

	it('classifies only public HTML pages as indexable', () => {
		expect(isPublicIndexablePath('/')).toBe(true);
		expect(isPublicIndexablePath('/download')).toBe(true);
		expect(isPublicIndexablePath('/docs')).toBe(true);
		expect(isPublicIndexablePath('/docs/agents')).toBe(true);
		expect(isPublicIndexablePath('/docs/connectors-aws')).toBe(true);
		expect(isPublicIndexablePath('/terms')).toBe(true);
		expect(isPublicIndexablePath('/privacy')).toBe(true);
		expect(isPublicIndexablePath('/refunds')).toBe(true);

		for (const privatePath of [
			'/projects',
			'/projects/abc',
			'/billing',
			'/settings',
			'/settings/secrets',
			'/hosts',
			'/connectors',
			'/questions',
			'/workspace',
			'/callback',
			'/try/demo-code',
			'/design',
			'/design/onboarding',
			'/docs/index',
			'/docs/agents.md',
			'/docs/not-a-real-doc'
		]) {
			expect(isPublicIndexablePath(privatePath), privatePath).toBe(false);
		}
		for (const movedSlug of Object.keys(MOVED)) {
			expect(isPublicIndexablePath(`/docs/${movedSlug}`), movedSlug).toBe(false);
		}
	});

	// A title past about 60 characters and a description past about 160 are
	// cut in a search result, and two pages with one title compete (I-2794).
	it('gives every docs page its own search title and description that fit a result', () => {
		const titles = DOCS.map((d) => docPageTitle(d));
		expect(new Set(titles).size).toBe(titles.length);
		expect(new Set(DOCS.map((d) => d.description)).size).toBe(DOCS.length);
		expect(DOCS.filter((d) => docPageTitle(d).length > 65).map((d) => d.slug)).toEqual([]);
		expect(DOCS.filter((d) => d.description.length > 160).map((d) => d.slug)).toEqual([]);
		for (const t of titles) expect(t).toMatch(/\brepose\b/);
	});

	it('emits valid robots.txt disallowing private routes and pointing to sitemap.xml', () => {
		const txt = robotsTxt();
		expect(txt).toContain('User-agent: *\nAllow: /\n');
		for (const path of ROBOTS_DISALLOW_PATHS) {
			expect(txt).toContain(`Disallow: ${path}\n`);
		}
		expect(txt).toContain(`Sitemap: ${ORIGIN}/sitemap.xml\n`);
	});

	it('emits valid sitemap.xml with every public HTML page and no moved, .md, or private URLs', () => {
		const urls = sitemapUrls();
		expect(new Set(urls).size).toBe(urls.length);
		expect(urls).toContain(`${ORIGIN}/`);
		expect(urls).toContain(`${ORIGIN}/download`);
		expect(urls).toContain(`${ORIGIN}/docs`);
		expect(urls).toContain(`${ORIGIN}/terms`);
		expect(urls).toContain(`${ORIGIN}/privacy`);
		expect(urls).toContain(`${ORIGIN}/refunds`);
		for (const doc of DOCS) {
			const expected = doc.slug === 'index' ? `${ORIGIN}/docs` : `${ORIGIN}/docs/${doc.slug}`;
			expect(urls).toContain(expected);
		}
		for (const movedSlug of Object.keys(MOVED)) {
			expect(urls).not.toContain(`${ORIGIN}/docs/${movedSlug}`);
		}
		expect(urls.some((u) => u.endsWith('.md'))).toBe(false);
		for (const privatePath of ROBOTS_DISALLOW_PATHS) {
			expect(urls.some((u) => u.startsWith(`${ORIGIN}${privatePath}`))).toBe(false);
		}

		const xml = sitemapXml();
		expect(xml.startsWith('<?xml version="1.0" encoding="UTF-8"?>\n')).toBe(true);
		expect(xml).toContain('<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">');
		expect(xml.match(/<loc>/g)?.length).toBe(urls.length);
	});

	it('keeps home JSON-LD offers aligned with PLANS and OWN_HARDWARE', () => {
		const data = homeJsonLd('Test description');
		const graph = data['@graph'] as Record<string, unknown>[];
		const org = graph.find((n) => n['@type'] === 'Organization');
		const app = graph.find((n) => n['@type'] === 'SoftwareApplication');
		expect(graph.find((n) => n['@type'] === 'WebSite')?.name).toBe('repose');
		expect(org).toBeDefined();
		expect(app).toBeDefined();
		const offers = app!.offers as Record<string, unknown>[];
		expect(offers).toHaveLength(PLANS.length + 2);
		for (const p of PLANS) {
			const offer = offers.find((o) => o.name === p.name);
			expect(offer?.price).toBe(String(p.priceCents / 100));
		}
		expect(offers.find((o) => o.name === OWN_HARDWARE.name)?.price).toBe(
			String(OWN_HARDWARE.priceCents / 100)
		);
		expect(offers.find((o) => o.name === 'Self-host')?.price).toBe('0');
	});

	it('builds valid TechArticle and WebPage JSON-LD and escapes closing script tags', () => {
		const doc = DOCS.find((d) => d.slug === 'agents')!;
		const docTag = jsonLdScript(docJsonLd(doc));
		expect(docTag).toMatch(/^<script type="application\/ld\+json">.*<\/script>$/);
		const parsedDoc = JSON.parse(
			docTag.replace(/^<script type="application\/ld\+json">/, '').replace(/<\/script>$/, '')
		);
		expect(parsedDoc['@graph'][0]['@type']).toBe('TechArticle');
		expect(parsedDoc['@graph'][1]['@type']).toBe('BreadcrumbList');

		const escaped = jsonLdScript(legalJsonLd('Terms', 'Desc </script>', '/terms'));
		expect(escaped).not.toContain('</script></script>');
		expect(escaped).toContain('\\u003c/script>');
	});

	it('keeps llms.txt free of stale NixOS primary positioning', () => {
		const txt = llmsTxt();
		expect(txt.toLowerCase()).not.toContain('persistent nixos machine');
		expect(txt).toContain('Ubuntu Linux microVMs');
	});

	it('holds ShareMeta canonical, SiteHeader clean root link, and non-prerendered moved docs', () => {
		expect(read('./components/ShareMeta.svelte')).toContain('<link rel="canonical"');
		expect(read('./components/SiteHeader.svelte')).not.toContain("href={`${resolve('/')}?home`}");
		expect(read('../routes/docs/[slug]/+page.ts')).not.toContain('MOVED');
	});
});
