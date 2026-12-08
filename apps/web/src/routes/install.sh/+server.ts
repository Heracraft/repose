// The CLI's installer, served at /install.sh with a Content-Type
// (DECISIONS I-2076). As a file in static/ it went out with none: the
// static server knows no type for .sh. The script is the repository's
// root install.sh, read into the bundle at build time, so the Dockerfile's
// copy of the repository is all it needs.
import script from '../../../../../install.sh?raw';

// Not prerendered: a prerendered file goes out through the same static
// server, with no type again.
export const prerender = false;

export function GET(): Response {
	return new Response(script, {
		headers: {
			'content-type': 'text/plain; charset=utf-8',
			'x-content-type-options': 'nosniff'
		}
	});
}
