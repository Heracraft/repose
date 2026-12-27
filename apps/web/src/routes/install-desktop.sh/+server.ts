import {
	DESKTOP_STABLE_INSTALLER_URL,
	getDesktopInstallScript
} from '$lib/server/desktopRelease';
import type { RequestHandler } from './$types';

export const prerender = false;

export const GET: RequestHandler = async ({ fetch }) => {
	const script = await getDesktopInstallScript({ fetchFn: fetch });
	if (script !== null) {
		return new Response(script, {
			headers: {
				'content-type': 'text/plain; charset=utf-8',
				'x-content-type-options': 'nosniff',
				'cache-control': 'public, max-age=300'
			}
		});
	}
	return new Response(null, {
		status: 302,
		headers: {
			location: DESKTOP_STABLE_INSTALLER_URL,
			'cache-control': 'no-store'
		}
	});
};
