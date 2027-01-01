// Settings > Shortcuts and Workspace's shortcuts dialog with no sign-in, for
// building and reviewing them in `vite dev` only: a production build answers
// 404 here and nothing links to it. It reads its query in the browser, so it
// is never prerendered.
import { dev } from '$app/environment';
import { error } from '@sveltejs/kit';

export const prerender = false;
export const ssr = false;

export function load() {
	if (!dev) error(404, 'Not found');
}
