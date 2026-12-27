import { isDesktopTarget } from '$lib/desktopDownload';
import { resolveDesktopDownloadUrl } from '$lib/server/desktopRelease';
import type { RequestHandler } from './$types';

export const prerender = false;

export const GET: RequestHandler = async ({ params, fetch }) => {
	if (!isDesktopTarget(params.target)) {
		return new Response('Not found', {
			status: 404,
			headers: {
				'content-type': 'text/plain; charset=utf-8',
				'x-content-type-options': 'nosniff'
			}
		});
	}

	const url = await resolveDesktopDownloadUrl(params.target, { fetchFn: fetch });
	return new Response(null, {
		status: 302,
		headers: {
			location: url,
			'cache-control': 'no-store'
		}
	});
};
