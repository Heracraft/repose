// Draws static/og.png, the 1200x630 picture a link to repose.run unfurls
// with on X and other sites (ShareMeta.svelte, DECISIONS I-2076, I-2760):
// the wordmark, a three-line value statement ("Isolate agents. Automate runs.
// Scope cloud access."), one supporting line ("One full-stack ADE, on our
// cloud or your hardware"), and the dividing-cell mark snapped to a faint
// hairline grid on the light page background.
//
//   PLAYWRIGHT_CHROMIUM_PATH=<chromium> node scripts/og-image.mjs
//
// Run it from apps/web. It reads the self-hosted fonts from static/fonts and
// checks that all copy clears X's bottom-left title pill on 512px and 340px
// cards (y <= 490) and stays clear of the dividing-cell mark.
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { chromium } from '@playwright/test';

const STATIC = path.resolve(import.meta.dirname, '../static');
const font = (file) =>
	`url(data:font/woff2;base64,${readFileSync(path.join(STATIC, 'fonts', file)).toString('base64')}) format('woff2')`;

const FONTS = `
@font-face { font-family: 'Noto Serif'; font-weight: 600; src: ${font('noto-serif-latin-600-normal.woff2')}; }
@font-face { font-family: 'Inter'; font-weight: 100 900; src: ${font('inter-latin-opsz-normal.woff2')}; }
`;

// Repose light tokens (apps/web/src/lib/hk/tokens.css, repose.css).
const C = {
	canvas: '#fafafa',
	card: '#ffffff',
	border: '#e4e4e7',
	strong: '#d4d4d8',
	blueTint: '#e3e9f5',
	blueEdge: '#a9bbe0',
	ink: '#18181b',
	ink2: '#52525b',
	ink3: '#a1a1aa',
	logoInk: '#181817',
	logoBlue: '#4d6fb3'
};

// The dividing-cell mark paths (Logo.svelte / static/favicon.svg, viewBox 9 9 82 82).
const MOTHER =
	'M42.7 53.3A23 23 0 1 1 53.3 42.7A5.6 5.6 0 0 0 54.3 49.2L49.2 54.3A5.6 5.6 0 0 0 42.7 53.3Z';
const DAUGHTER =
	'M60.6 50.3A21 21 0 1 1 50.3 60.6A5.6 5.6 0 0 0 49.2 54.3L54.3 49.2A5.6 5.6 0 0 0 60.6 50.3Z';

const mark = (size, mother, daughter) =>
	`<svg viewBox="9 9 82 82" width="${size}" height="${size}" aria-hidden="true"><path fill="${mother}" d="${MOTHER}"/><path fill="${daughter}" d="${DAUGHTER}"/></svg>`;

// Mark geometry at 6.204x on a 76px hairline grid: both cell centres sit on
// grid crossings (mother 900,204 r 143; daughter 1128,432 r 130).
const GRID = 76;
const S = 6.204;
const CX = 900;
const CY = 204;
const M = { x: CX - (32.63 - 9) * S, y: CY - (32.63 - 9) * S, s: S };

const gridLines = () => {
	let d = '';
	for (let x = CX - 5 * GRID; x <= 1200; x += GRID) d += `M${x + 0.5} 0V630`;
	for (let y = CY - 2 * GRID; y <= 630; y += GRID) d += `M440 ${y + 0.5}H1200`;
	return d;
};

const html = `<!doctype html><html><head><meta charset="utf-8"><style>
${FONTS}
* { box-sizing: border-box; margin: 0; padding: 0; }
html, body { width: 1200px; height: 630px; background: ${C.canvas}; overflow: hidden; }
.og {
	position: relative;
	width: 1200px;
	height: 630px;
	overflow: hidden;
	background: ${C.canvas};
	font-family: Inter, sans-serif;
	color: ${C.ink};
	-webkit-font-smoothing: antialiased;
	text-rendering: geometricPrecision;
}
.art { position: absolute; inset: 0; }
.brand {
	position: absolute;
	left: 64px;
	top: 64px;
	display: flex;
	align-items: center;
	gap: 12px;
	font-family: 'Noto Serif';
	font-weight: 600;
	font-size: 34px;
	letter-spacing: -0.01em;
	line-height: 1;
	color: ${C.logoInk};
}
.brand .word { padding-bottom: 4px; }
h1 {
	position: absolute;
	left: 64px;
	top: 182px;
	font-family: 'Noto Serif';
	font-weight: 600;
	font-size: 64px;
	line-height: 74px;
	letter-spacing: -0.026em;
	color: ${C.ink};
}
h1 span { display: block; white-space: nowrap; }
h1 .muted { color: ${C.ink3}; }
.sub {
	position: absolute;
	left: 66px;
	top: 438px;
	white-space: nowrap;
	font-size: 25.5px;
	line-height: 36px;
	font-weight: 450;
	letter-spacing: -0.012em;
	color: ${C.ink2};
}
</style></head><body>
<div class="og">
	<svg class="art" viewBox="0 0 1200 630" width="1200" height="630" aria-hidden="true">
		<defs>
			<linearGradient id="fade" x1="0" x2="1" y1="0" y2="0">
				<stop offset="0" stop-color="#fff" stop-opacity="0"/>
				<stop offset="1" stop-color="#fff" stop-opacity="1"/>
			</linearGradient>
			<mask id="m" maskUnits="userSpaceOnUse" x="440" y="0" width="760" height="630">
				<rect x="440" y="0" width="420" height="630" fill="url(#fade)"/>
				<rect x="860" y="0" width="340" height="630" fill="#fff"/>
			</mask>
			<filter id="lift" x="-10%" y="-10%" width="120%" height="130%">
				<feDropShadow dx="0" dy="0.5" stdDeviation="0.5" flood-color="#18181b" flood-opacity="0.07"/>
			</filter>
		</defs>
		<g transform="translate(${M.x} ${M.y}) scale(${M.s}) translate(-9 -9)">
			<path d="${MOTHER}" fill="${C.card}" stroke="${C.strong}" stroke-width="1.5" vector-effect="non-scaling-stroke" filter="url(#lift)"/>
			<path d="${DAUGHTER}" fill="${C.blueTint}" stroke="${C.blueEdge}" stroke-width="1.5" vector-effect="non-scaling-stroke"/>
		</g>
		<path d="${gridLines()}" stroke="${C.border}" stroke-width="1" fill="none" mask="url(#m)"/>
	</svg>
	<div class="brand">${mark(46, C.logoInk, C.logoBlue)}<span class="word">repose</span></div>
	<h1><span>Isolate agents.</span><span>Automate runs.</span><span class="muted">Scope cloud access.</span></h1>
	<p class="sub">One full-stack ADE, on our cloud or your hardware</p>
</div>
</body></html>`;

const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_PATH });
try {
	const page = await browser.newPage({
		viewport: { width: 1200, height: 630 },
		deviceScaleFactor: 1
	});
	await page.setContent(html, { waitUntil: 'load' });
	await page.evaluate(() => document.fonts.ready);
	const m = await page.evaluate(() => {
		const r = (el) => el.getBoundingClientRect();
		const h1Right = Math.max(...[...document.querySelectorAll('h1 span')].map((el) => r(el).right));
		const sub = r(document.querySelector('.sub'));
		return {
			h1MaxRight: Math.round(h1Right),
			subRight: Math.round(sub.right),
			subBottom: Math.round(sub.bottom)
		};
	});
	console.log(m);
	if (m.subBottom > 490)
		throw new Error(`copy extends past X title-pill safe floor: ${m.subBottom}`);
	if (m.h1MaxRight > 730)
		throw new Error(`headline crowds the dividing-cell mark: ${m.h1MaxRight}`);
	await page.screenshot({
		path: path.join(STATIC, 'og.png'),
		clip: { x: 0, y: 0, width: 1200, height: 630 }
	});
} finally {
	await browser.close();
}
