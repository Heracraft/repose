// The journey's front door: the strip at /, the real app behind it.
//
//   node front.mjs PORT        the dev server is on PORT+1 (see ./preview)
//
// Everything but / goes to the dev server unchanged, WebSockets included, so
// the app in the frame is the app. One header is edited on the way back: the
// app forbids every frame (svelte.config.js, frame-ancestors), and the strip
// has to frame it from the same origin.
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const PORT = Number(process.argv[2] || 5790);
const APP = PORT + 1;
const STRIP = path.join(path.dirname(fileURLToPath(import.meta.url)), 'strip.html');

const server = http.createServer((req, res) => {
	const pathname = (req.url || '/').split('?')[0];
	if (pathname === '/' || pathname === '/index.html') {
		res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' });
		return res.end(fs.readFileSync(STRIP));
	}
	const up = http.request({ host: '127.0.0.1', port: APP, path: req.url, method: req.method, headers: req.headers }, (back) => {
		const headers = { ...back.headers };
		delete headers['x-frame-options'];
		const csp = headers['content-security-policy'];
		if (typeof csp === 'string') headers['content-security-policy'] = csp.replace(/frame-ancestors [^;]*/, "frame-ancestors 'self'");
		res.writeHead(back.statusCode || 502, headers);
		back.pipe(res);
	});
	up.on('error', () => {
		if (!res.headersSent) res.writeHead(502, { 'Content-Type': 'text/plain' });
		res.end('The dev server did not answer.');
	});
	req.pipe(up);
});

server.on('upgrade', (req, socket, head) => {
	const up = net.connect(APP, '127.0.0.1', () => {
		const lines = [`${req.method} ${req.url} HTTP/1.1`];
		for (let i = 0; i < req.rawHeaders.length; i += 2) lines.push(`${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}`);
		up.write(`${lines.join('\r\n')}\r\n\r\n`);
		if (head.length) up.write(head);
		socket.pipe(up).pipe(socket);
	});
	up.on('error', () => socket.destroy());
	socket.on('error', () => up.destroy());
});

server.listen(PORT, '0.0.0.0', () => console.log(`goals journey on http://localhost:${PORT}/`));
