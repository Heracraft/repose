import fs from 'node:fs';
import path from 'node:path';
import adapter from '@sveltejs/adapter-node';
import { vitePreprocess } from '@sveltejs/vite-plugin-svelte';

/**
 * Static SPA adapter used only when building a desktop renderer bundle
 * (`REPOSE_DESKTOP_BUILD=1`). Web production builds keep `@sveltejs/adapter-node`.
 */
function desktopStaticAdapter(outDir) {
	return {
		name: 'repose-desktop-static',
		async adapt(builder) {
			builder.rimraf(outDir);
			builder.writeClient(outDir);
			await builder.generateFallback(path.join(outDir, 'index.html'));
			fs.mkdirSync(path.join(outDir, '_app'), { recursive: true });
			fs.writeFileSync(path.join(outDir, '_app', 'env.js'), 'export const env = {};\n', 'utf8');
		}
	};
}

const isDesktopBuild = process.env.REPOSE_DESKTOP_BUILD === '1';
const desktopOutDir = process.env.REPOSE_DESKTOP_OUT_DIR || '../desktop/dist/renderer';

/** @type {import('@sveltejs/kit').Config} */
const config = {
	preprocess: vitePreprocess(),
	kit: {
		// adapter-node, not adapter-auto: the Dockerfile (5.6) runs `node
		// build` directly, which adapter-auto cannot target ahead of time.
		adapter: isDesktopBuild ? desktopStaticAdapter(desktopOutDir) : adapter(),
		// The one Content-Security-Policy the app has, set here because no
		// layer in front of it (Coolify's Traefik, the edge) sets one. Its
		// point is script-src: the only scripts are the app's own and the
		// tag manager's, and the app has no frame, so default-src covers
		// frames. The checkout is
		// Polar's hosted page, reached by navigation (DECISIONS I-604).
		// SvelteKit nonces its own inline start script (mode auto; hashes
		// on the prerendered legal pages). connect-src cannot name the api
		// and Logto, which are runtime PUBLIC_* values, so it allows https
		// and the loopback the Playwright fixtures listen on. Svelte writes
		// style attributes, so style-src keeps 'unsafe-inline'. The fonts
		// are served from static/fonts (DECISIONS I-371), so style-src and
		// font-src name no font CDN.
		csp: {
			mode: 'auto',
			directives: {
				'default-src': ['self'],
				// The hash is app.html's one inline script, which sets html.js
				// and the stored theme before the first paint (DECISIONS I-398,
				// I-837); editing that script changes it (app-html.test).
				// googletagmanager.com serves gtm.js and the tags the
				// container fires from it (lib/analytics.ts, I-1214); the app
				// sets no nonce-plus-strict-dynamic, so this host allowlist is
				// read. GA4's beacons need no directive of their own: img-src
				// and connect-src already allow https. Cloudflare adds its Web
				// Analytics beacon to every page it serves; the script comes
				// from static.cloudflareinsights.com and reports to
				// cloudflareinsights.com, which connect-src's https covers
				// (DECISIONS I-2076).
				'script-src': [
					'self',
					'sha256-olfWszuTXJ1R52JyLxJAYNcwawtaxv+LE7IrzKvvZ50=',
					'https://www.googletagmanager.com',
					'https://static.cloudflareinsights.com'
				],
				'style-src': ['self', 'unsafe-inline'],
				'font-src': ['self'],
				// Workspace file viewer renders verified raster images, SVGs,
				// audio/video, and PDFs through short-lived blob: URLs (DECISIONS I-2107).
				'img-src': ['self', 'data:', 'blob:', 'https:'],
				'media-src': ['self', 'blob:'],
				'connect-src': [
					'self',
					'https:',
					'wss:',
					'http://127.0.0.1:*',
					'http://localhost:*',
					'ws://127.0.0.1:*',
					'ws://localhost:*'
				],
				// Origin-isolated port previews (:4174 local, preview.<domain> prod)
				// and verified PDF blob: previews (I-2107) render inside workspace iframes.
				'frame-src': ['self', 'blob:', 'https:', 'http://127.0.0.1:*', 'http://localhost:*'],
				'object-src': ['none'],
				'base-uri': ['self'],
				// No page is framed: the secret dialog (I-929) must not sit
				// under another site's overlay. Sent as a header; a page whose
				// CSP is a meta tag leaves it out, as browsers ignore it there.
				'frame-ancestors': ['none']
			}
		}
	}
};

export default config;
