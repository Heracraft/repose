// Dev-only interactive Workspace chat showcase (full realistic chat with every card,
// tool call, markdown block, held agent accordion, and Antigravity model picker).
// Production builds return 404 and never prerender this route.
import { dev } from '$app/environment';
import { error } from '@sveltejs/kit';

export const prerender = false;
export const ssr = false;

export function load() {
	if (!dev) error(404, 'Not found');
}
