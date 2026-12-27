import { getDesktopRelease } from '$lib/server/desktopRelease';
import type { PageServerLoad } from './$types';

export const prerender = false;

export const load: PageServerLoad = async ({ fetch }) => {
	const release = await getDesktopRelease({ fetchFn: fetch });
	return {
		version: release.version,
		publishedAt: release.publishedAt,
		releaseUrl: release.releaseUrl
	};
};
