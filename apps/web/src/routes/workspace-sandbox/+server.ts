import type { RequestHandler } from './$types';

const SANDBOX_CSP = [
	'sandbox allow-scripts',
	"default-src 'none'",
	"script-src 'unsafe-inline' 'unsafe-eval' blob: data:",
	"style-src 'unsafe-inline' blob: data:",
	'img-src data: blob:',
	'font-src data: blob:',
	"connect-src 'none'",
	"form-action 'none'",
	"base-uri 'none'",
	"frame-ancestors 'self'"
].join('; ');

const SANDBOX_HTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Workspace Preview</title>
</head>
<body>
<script>
(function () {
	var rendered = false;
	window.addEventListener('message', function (event) {
		if (event.source !== window.parent) return;
		var msg = event.data;
		if (!msg || typeof msg !== 'object' || msg.type !== 'repose:render-html') return;
		if (rendered) return;
		rendered = true;
		var html = typeof msg.html === 'string' ? msg.html : '';
		document.open();
		document.write(html);
		document.close();
	});
	if (window.parent && window.parent !== window) {
		window.parent.postMessage({ type: 'repose:sandbox-ready' }, '*');
	}
})();
</script>
</body>
</html>
`;

// Opaque-origin sandbox shell for Workspace HTML previews (DECISIONS I-2107).
// Served with CSP `sandbox allow-scripts` (never `allow-same-origin`) so the
// preview document executes with a null origin isolated from repose.run
// cookies, storage, DOM, and API endpoints.
export const GET: RequestHandler = () =>
	new Response(SANDBOX_HTML, {
		status: 200,
		headers: {
			'Content-Type': 'text/html; charset=utf-8',
			'Content-Security-Policy': SANDBOX_CSP,
			'X-Content-Type-Options': 'nosniff',
			'Cache-Control': 'public, max-age=3600'
		}
	});
