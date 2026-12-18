import { robotsTxt } from '$lib/seo';

// Not prerendered so adapter-node serves exact content-type and cache headers (I-2076, I-2601).
export const prerender = false;

const BODY = robotsTxt();

export function GET() {
	return new Response(BODY, {
		headers: {
			'content-type': 'text/plain; charset=utf-8',
			'cache-control': 'public, max-age=3600'
		}
	});
}
