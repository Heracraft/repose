import type { Handle } from '@sveltejs/kit';

// One <title> per page (DECISIONS I-2076). The prerendered pages (the
// landing, the docs, the legal pages) carry their own from <svelte:head>;
// a page the browser renders (ssr = false, the dashboard) is served as a
// shell with none until its script runs. That shell gets "repose", so a
// tab or a link preview never shows a bare URL, and a page with its own
// title never gets a second one.
export const handle: Handle = ({ event, resolve }) =>
	resolve(event, {
		transformPageChunk: ({ html }) =>
			html.includes('<title>') ? html : html.replace('</head>', '<title>repose</title></head>')
	});
