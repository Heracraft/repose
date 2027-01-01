// Repose Desktop's first run (sign in, the start with no machine, the narrow
// macOS titlebar), for building and reviewing it in `vite dev` only: its host
// and its account are samples, so a production build answers 404 here and
// nothing links to it. It reads its query in the browser, so it is never
// prerendered.
import { dev } from '$app/environment';
import { error } from '@sveltejs/kit';

export const prerender = false;
export const ssr = false;

export function load() {
	if (!dev) error(404, 'Not found');
}
