// Dev-only gallery for the Workspace context menu (contextMenu.svelte.ts):
// sample surfaces to right-click, in both themes. Production builds return 404.
import { dev } from '$app/environment';
import { error } from '@sveltejs/kit';

export const prerender = false;
export const ssr = false;

export function load() {
	if (!dev) error(404, 'Not found');
}
