// The x86 host installer, ops/install-host-x86.sh, served at
// /install-host.sh with a Content-Type, as /install.sh is (DECISIONS
// I-2076): read into the bundle at build time.
import script from '../../../../../ops/install-host-x86.sh?raw';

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
