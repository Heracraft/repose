import { sitemapXml } from '$lib/seo';

// Not prerendered so adapter-node serves exact application/xml; charset=utf-8 headers (I-2601).
export const prerender = false;

const BODY = sitemapXml();

export function GET() {
	return new Response(BODY, {
		headers: {
			'content-type': 'application/xml; charset=utf-8',
			'cache-control': 'public, max-age=3600'
		}
	});
}
