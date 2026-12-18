import { dev } from '$app/environment';
import { error, type Handle } from '@sveltejs/kit';
import { isPublicIndexablePath } from '$lib/seo';

// One <title> per page (DECISIONS I-2076), real 404 for dev-only /design routes
// in production, and noindex on non-public SPA shells so private/ephemeral
// routes never enter search indexes (I-2601). Prerendered public pages
// (landing, live docs, legal) are served as static files and carry their own
// <title>, canonical and ShareMeta.
export const handle: Handle = async ({ event, resolve }) => {
	const path = event.url.pathname;
	if (!dev && (path === '/design' || path.startsWith('/design/'))) {
		error(404, 'Not found');
	}
	const indexable = isPublicIndexablePath(path);
	const response = await resolve(event, {
		transformPageChunk: ({ html }) => {
			let out = html.includes('<title>')
				? html
				: html.replace('</head>', '<title>repose</title></head>');
			if (!indexable && !out.includes('name="robots"')) {
				out = out.replace('</head>', '<meta name="robots" content="noindex, nofollow" /></head>');
			}
			return out;
		}
	});
	const contentType = response.headers.get('content-type') ?? '';
	const isRedirect = response.status >= 300 && response.status < 400;
	if (
		!indexable &&
		!isRedirect &&
		contentType.includes('text/html') &&
		!response.headers.has('x-robots-tag')
	) {
		const headers = new Headers(response.headers);
		headers.set('x-robots-tag', 'noindex, nofollow');
		return new Response(response.body, {
			status: response.status,
			statusText: response.statusText,
			headers
		});
	}
	return response;
};
