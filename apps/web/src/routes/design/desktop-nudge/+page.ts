// Dev-only preview of the Web Workspace Desktop corner nudge inside the real
// WorkspaceShell, driven by a sample hosted web WorkspaceHost. Production
// builds answer 404 here and nothing links to it.
import { dev } from '$app/environment';
import { error } from '@sveltejs/kit';

export const prerender = false;
export const ssr = false;

export function load() {
	if (!dev) error(404, 'Not found');
}
