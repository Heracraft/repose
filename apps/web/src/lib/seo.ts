// Technical SEO helpers (DECISIONS I-2601): canonical URLs, robots.txt,
// sitemap.xml, non-public route detection, and JSON-LD structured data.
// Every URL, plan figure and doc slug is derived from links.ts, plans.ts and
// docs.ts so search metadata cannot drift from the app.
import { DOCS, docBySlug, type Doc } from './docs';
import { FEEDBACK_URL, ORIGIN, SOURCE_URL, SUPPORT_EMAIL } from './links';
import { OWN_HARDWARE, PLANS } from './plans';

const PUBLIC_STATIC_PATHS = ['/', '/download', '/docs', '/terms', '/privacy', '/refunds'] as const;

/** Private, ephemeral, dev-only or internal paths kept out of search indexes. */
export const ROBOTS_DISALLOW_PATHS = [
	'/projects',
	'/billing',
	'/settings',
	'/hosts',
	'/connectors',
	'/questions',
	'/workspace',
	'/workspace-sandbox',
	'/callback',
	'/signin',
	'/account',
	'/try/',
	'/design',
	'/healthz'
] as const;

/** Normalizes a pathname so non-root paths carry no trailing slash. */
export function normalizePath(pathname: string): string {
	if (!pathname || pathname === '/') return '/';
	const clean = pathname.replace(/\/+$/, '');
	return clean.startsWith('/') ? clean : `/${clean}`;
}

/** Absolute canonical URL on ORIGIN with query, hash and trailing slashes stripped. */
export function canonicalUrl(pathname: string): string {
	return `${ORIGIN}${normalizePath(pathname)}`;
}

/**
 * True only for public, indexable HTML pages: the landing, live docs pages
 * (not moved stubs or .md alternates) and the legal pages.
 */
export function isPublicIndexablePath(pathname: string): boolean {
	const path = normalizePath(pathname);
	if ((PUBLIC_STATIC_PATHS as readonly string[]).includes(path)) return true;
	if (path.startsWith('/docs/')) {
		const slug = path.slice('/docs/'.length);
		if (!slug || slug.includes('/') || slug.endsWith('.md')) return false;
		return slug !== 'index' && Boolean(docBySlug(slug));
	}
	return false;
}

/** Public HTML URLs included in /sitemap.xml (never moved stubs or .md alternates). */
export function sitemapUrls(): string[] {
	const docPaths = DOCS.filter((d) => d.slug !== 'index').map((d) => `/docs/${d.slug}`);
	return ['/', '/download', '/docs', ...docPaths, '/terms', '/privacy', '/refunds'].map((p) =>
		canonicalUrl(p)
	);
}

function escapeXml(text: string): string {
	return text
		.replace(/&/g, '&amp;')
		.replace(/</g, '&lt;')
		.replace(/>/g, '&gt;')
		.replace(/"/g, '&quot;')
		.replace(/'/g, '&apos;');
}

export function sitemapXml(): string {
	const entries = sitemapUrls()
		.map((loc) => `  <url><loc>${escapeXml(loc)}</loc></url>`)
		.join('\n');
	return `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${entries}\n</urlset>\n`;
}

export function robotsTxt(): string {
	const lines = [
		'User-agent: *',
		'Allow: /',
		...ROBOTS_DISALLOW_PATHS.map((p) => `Disallow: ${p}`),
		'',
		`Sitemap: ${ORIGIN}/sitemap.xml`,
		''
	];
	return lines.join('\n');
}

/**
 * A docs page's <title>: its search_title, then the brand unless the title
 * already names it. Google cuts a title near 60 characters (I-2794).
 */
export function docPageTitle(doc: Pick<Doc, 'searchTitle'>): string {
	return /\brepose\b/.test(doc.searchTitle) ? doc.searchTitle : `${doc.searchTitle} · repose`;
}

/** Serializes a JSON-LD object into a safe <script type="application/ld+json"> tag. */
export function jsonLdScript(data: Record<string, unknown>): string {
	const json = JSON.stringify(data).replace(/</g, '\\u003c');
	// Tag names split so the Svelte template parser never mistakes a string literal for a closing tag.
	return '<scr' + 'ipt type="application/ld+json">' + json + '</scr' + 'ipt>';
}

function centsToDollars(cents: number): string {
	return cents % 100 === 0 ? String(cents / 100) : (cents / 100).toFixed(2);
}

/** WebSite + Organization + SoftwareApplication structured data for the landing page. */
export function homeJsonLd(description: string): Record<string, unknown> {
	const offers: Record<string, unknown>[] = [
		...PLANS.map((p) => ({
			'@type': 'Offer',
			name: p.name,
			price: centsToDollars(p.priceCents),
			priceCurrency: 'USD',
			url: `${ORIGIN}/#pricing`,
			description: `${p.memoryGB} GB running at once, ${p.diskGB} GB disk, ${p.egressGB >= 1000 ? `${p.egressGB / 1000} TB` : `${p.egressGB} GB`} egress, unlimited own hosts`
		})),
		{
			'@type': 'Offer',
			name: OWN_HARDWARE.name,
			price: centsToDollars(OWN_HARDWARE.priceCents),
			priceCurrency: 'USD',
			url: `${ORIGIN}/#parts`,
			description: 'Run on your own x86 Linux servers or Mac minis, any number of hosts'
		},
		{
			'@type': 'Offer',
			name: 'Self-host',
			price: '0',
			priceCurrency: 'USD',
			url: SOURCE_URL,
			description: 'Self-host the full stack under Apache License 2.0'
		}
	];

	return {
		'@context': 'https://schema.org',
		'@graph': [
			// Google takes the site name it prints above a result from this node.
			{
				'@type': 'WebSite',
				'@id': `${ORIGIN}/#website`,
				name: 'repose',
				alternateName: 'repose.run',
				url: `${ORIGIN}/`,
				publisher: { '@id': `${ORIGIN}/#organization` }
			},
			{
				'@type': 'Organization',
				'@id': `${ORIGIN}/#organization`,
				name: 'repose',
				url: `${ORIGIN}/`,
				logo: `${ORIGIN}/favicon.png`,
				sameAs: [SOURCE_URL, FEEDBACK_URL],
				contactPoint: {
					'@type': 'ContactPoint',
					email: SUPPORT_EMAIL,
					contactType: 'customer support'
				}
			},
			{
				'@type': 'SoftwareApplication',
				'@id': `${ORIGIN}/#software`,
				name: 'repose',
				url: `${ORIGIN}/`,
				description,
				applicationCategory: 'DeveloperApplication',
				operatingSystem: 'Linux, macOS',
				license: 'https://www.apache.org/licenses/LICENSE-2.0',
				publisher: { '@id': `${ORIGIN}/#organization` },
				offers
			}
		]
	};
}

/** TechArticle + BreadcrumbList structured data for a docs page. */
export function docJsonLd(
	doc: Pick<Doc, 'slug' | 'title' | 'description' | 'section'>
): Record<string, unknown> {
	const path = doc.slug === 'index' ? '/docs' : `/docs/${doc.slug}`;
	const url = canonicalUrl(path);
	const breadcrumbs: Record<string, unknown>[] = [
		{ '@type': 'ListItem', position: 1, name: 'repose', item: `${ORIGIN}/` },
		{ '@type': 'ListItem', position: 2, name: 'Docs', item: `${ORIGIN}/docs` }
	];
	if (doc.slug !== 'index') {
		breadcrumbs.push({ '@type': 'ListItem', position: 3, name: doc.title, item: url });
	}
	return {
		'@context': 'https://schema.org',
		'@graph': [
			{
				'@type': 'TechArticle',
				headline: doc.title,
				description: doc.description,
				articleSection: doc.section,
				url,
				mainEntityOfPage: url,
				isPartOf: { '@type': 'WebSite', name: 'repose', url: `${ORIGIN}/` },
				publisher: { '@type': 'Organization', name: 'repose', url: `${ORIGIN}/` }
			},
			{
				'@type': 'BreadcrumbList',
				itemListElement: breadcrumbs
			}
		]
	};
}

/** WebPage + BreadcrumbList structured data for a legal/policy page. */
export function legalJsonLd(
	title: string,
	description: string,
	pathname: string
): Record<string, unknown> {
	const url = canonicalUrl(pathname);
	const cleanTitle = title.replace(/<[^>]+>/g, '').trim();
	return {
		'@context': 'https://schema.org',
		'@graph': [
			{
				'@type': 'WebPage',
				name: cleanTitle,
				description,
				url,
				isPartOf: { '@type': 'WebSite', name: 'repose', url: `${ORIGIN}/` }
			},
			{
				'@type': 'BreadcrumbList',
				itemListElement: [
					{ '@type': 'ListItem', position: 1, name: 'repose', item: `${ORIGIN}/` },
					{ '@type': 'ListItem', position: 2, name: cleanTitle, item: url }
				]
			}
		]
	};
}
