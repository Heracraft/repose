#!/usr/bin/env node
/**
 * Deterministic Repose Desktop brand icon & adaptive tray asset generator.
 *
 * Uses the exact dividing-cell (mitosis) geometry from ops/dev/logo-mitosis.py
 * and apps/web/src/lib/components/Logo.svelte (viewBox="9 9 82 82"):
 *   - Mother lobe: luminous alabaster (#f3f3f1) on obsidian tile
 *   - Daughter lobe: Repose blue (#8aa4d8) on obsidian tile
 *   - Tray icons: monochrome silhouette with a crisp 2px negative-space furrow
 *     cut between lobes so macOS template mode & small Linux panels never blob.
 *
 * Runs cleanly on Linux and macOS with zero extra apt/brew dependencies using
 * headless Chromium via Playwright (already installed in apps/web) and builds
 * the binary Apple .icns container deterministically in pure Node.js.
 */
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const desktopRoot = path.resolve(__dirname, '..');
const webRoot = path.resolve(desktopRoot, '../web');
const assetsDir = path.join(desktopRoot, 'assets');
const hicolorDir = path.join(assetsDir, 'icons', 'hicolor');

// Exact mitosis geometry (ops/dev/logo-mitosis.py, Logo.svelte, DECISIONS I-779 / I-936).
// Resting viewBox: "9 9 82 82" centered at (50, 50).
// Furrow neck points: Na = (54.3, 49.2), Nb = (49.2, 54.3) -> midpoint (51.75, 51.75).
const MOTHER_PATH =
	'M42.7 53.3A23 23 0 1 1 53.3 42.7A5.6 5.6 0 0 0 54.3 49.2L49.2 54.3A5.6 5.6 0 0 0 42.7 53.3Z';
const DAUGHTER_PATH =
	'M60.6 50.3A21 21 0 1 1 50.3 60.6A5.6 5.6 0 0 0 49.2 54.3L54.3 49.2A5.6 5.6 0 0 0 60.6 50.3Z';

const HICOLOR_SIZES = [16, 24, 32, 48, 64, 128, 256, 512];
const ICNS_SPECS = [
	{ type: 'icp4', size: 16 },
	{ type: 'icp5', size: 32 },
	{ type: 'icp6', size: 64 },
	{ type: 'ic07', size: 128 },
	{ type: 'ic08', size: 256 },
	{ type: 'ic09', size: 512 },
	{ type: 'ic10', size: 1024 }
];

/**
 * Generates the static obsidian squircle app icon SVG (no prefers-color-scheme CSS).
 *
 * @param {{ higMargin?: boolean; rimWidth?: number; includeShadow?: boolean }} opts
 */
function buildAppIconSvg({ higMargin = false, rimWidth = 8, includeShadow = false } = {}) {
	const inset = higMargin ? 100 : 44;
	const tileSize = 1024 - inset * 2;
	const rx = higMargin ? 186 : 214;
	const markScale = higMargin ? 6.5 : 7.45;
	const filterDef = includeShadow
		? `<defs>
		<filter id="tile-shadow" x="-15%" y="-15%" width="130%" height="135%">
			<feDropShadow dx="0" dy="18" stdDeviation="20" flood-color="#000000" flood-opacity="0.34" />
		</filter>
	</defs>`
		: '';
	const tileFilter = includeShadow ? ' filter="url(#tile-shadow)"' : '';

	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024" width="1024" height="1024">
	${filterDef}
	<rect x="${inset}" y="${inset}" width="${tileSize}" height="${tileSize}" rx="${rx}" fill="#141413" stroke="#2a2a28" stroke-width="${rimWidth}"${tileFilter} />
	<g transform="translate(512 512) scale(${markScale}) translate(-50 -50)">
		<path d="${MOTHER_PATH}" fill="#f3f3f1" />
		<path d="${DAUGHTER_PATH}" fill="#8aa4d8" />
	</g>
</svg>
`;
}

/**
 * Generates a monochrome tray icon SVG with an explicit negative-space furrow cut
 * along the cleavage axis through (51.75, 51.75) so macOS template rendering and
 * small Linux panels always show two clearly separated dividing lobes.
 *
 * @param {{ color: string; canvasPx: number; paddingPx: number; cutPx: number }} opts
 */
function buildTrayIconSvg({ color, canvasPx, paddingPx, cutPx }) {
	const markPx = canvasPx - paddingPx * 2;
	const scale = markPx / 82;
	// Convert desired physical cut width (in CSS px at 1x) into the 82x82 mark coordinate space.
	const cutStrokeUnits = Number((cutPx / scale).toFixed(2));
	const center = canvasPx / 2;

	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${canvasPx} ${canvasPx}" width="${canvasPx}" height="${canvasPx}">
	<defs>
		<mask id="furrow-cut" maskUnits="userSpaceOnUse" x="0" y="0" width="100" height="100">
			<rect x="0" y="0" width="100" height="100" fill="#ffffff" />
			<line x1="33" y1="70.5" x2="70.5" y2="33" stroke="#000000" stroke-width="${cutStrokeUnits}" stroke-linecap="butt" />
		</mask>
	</defs>
	<g transform="translate(${center} ${center}) scale(${scale.toFixed(6)}) translate(-50 -50)" mask="url(#furrow-cut)">
		<path d="${MOTHER_PATH}" fill="${color}" />
		<path d="${DAUGHTER_PATH}" fill="${color}" />
	</g>
</svg>
`;
}

/**
 * Builds a valid Apple .icns binary buffer embedding PNG payloads.
 * Header: 'icns' (4B) + totalSize BE (4B)
 * Chunks: type (4B) + (8 + png.length) BE (4B) + png bytes
 *
 * @param {Array<{ type: string; png: Buffer }>} chunks
 */
function buildIcnsBuffer(chunks) {
	let totalLen = 8;
	for (const c of chunks) {
		if (c.type.length !== 4) {
			throw new Error(`Invalid ICNS chunk type: ${c.type}`);
		}
		totalLen += 8 + c.png.length;
	}
	const out = Buffer.alloc(totalLen);
	out.write('icns', 0, 4, 'ascii');
	out.writeUInt32BE(totalLen, 4);
	let offset = 8;
	for (const c of chunks) {
		out.write(c.type, offset, 4, 'ascii');
		out.writeUInt32BE(8 + c.png.length, offset + 4);
		c.png.copy(out, offset + 8);
		offset += 8 + c.png.length;
	}
	return out;
}

async function launchChromium() {
	const webRequire = createRequire(path.join(webRoot, 'package.json'));
	const { chromium } = webRequire('@playwright/test');
	return chromium.launch({ headless: true });
}

/**
 * Rasterizes an SVG string into a deterministic transparent RGBA PNG Buffer
 * at exact (width x height) dimensions using Chromium's Skia renderer.
 *
 * @param {import('@playwright/test').Page} page
 * @param {string} svg
 * @param {number} width
 * @param {number} height
 * @param {{ enforcePureBlackAlpha?: boolean }} [opts]
 */
async function rasterizeSvgToPng(page, svg, width, height, opts = {}) {
	const dataUrl = await page.evaluate(
		async ({ svgText, w, h, enforcePureBlackAlpha }) => {
			const blob = new Blob([svgText], { type: 'image/svg+xml;charset=utf-8' });
			const url = URL.createObjectURL(blob);
			try {
				const img = new Image();
				img.decoding = 'sync';
				await new Promise((resolve, reject) => {
					img.onload = resolve;
					img.onerror = () => reject(new Error('Failed to load SVG into Image'));
					img.src = url;
				});
				const canvas = document.createElement('canvas');
				canvas.width = w;
				canvas.height = h;
				const ctx = canvas.getContext('2d');
				if (!ctx) throw new Error('2D context unavailable');
				ctx.imageSmoothingEnabled = true;
				ctx.imageSmoothingQuality = 'high';
				ctx.clearRect(0, 0, w, h);
				ctx.drawImage(img, 0, 0, w, h);

				if (enforcePureBlackAlpha) {
					// Guarantee every non-transparent pixel is strictly #000000 (alpha-only macOS template).
					const imgData = ctx.getImageData(0, 0, w, h);
					const data = imgData.data;
					for (let i = 0; i < data.length; i += 4) {
						data[i] = 0;
						data[i + 1] = 0;
						data[i + 2] = 0;
					}
					ctx.putImageData(imgData, 0, 0);
				}

				return canvas.toDataURL('image/png');
			} finally {
				URL.revokeObjectURL(url);
			}
		},
		{
			svgText: svg,
			w: width,
			h: height,
			enforcePureBlackAlpha: Boolean(opts.enforcePureBlackAlpha)
		}
	);
	const b64 = dataUrl.replace(/^data:image\/png;base64,/, '');
	return Buffer.from(b64, 'base64');
}

function pngToDataUrl(buf) {
	return `data:image/png;base64,${buf.toString('base64')}`;
}

async function renderContactSheet(page, outPath, assets) {
	const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<style>
  * { box-sizing: border-box; margin: 0; padding: 0; }
  body {
    font-family: -apple-system, BlinkMacSystemFont, "Inter", "Segoe UI", sans-serif;
    background: #101010;
    color: #e8e8e6;
    width: 1120px;
    padding: 28px;
  }
  h1 { font-size: 16px; font-weight: 600; letter-spacing: -0.01em; margin-bottom: 4px; }
  .sub { font-size: 12px; color: #9a9a95; margin-bottom: 20px; }
  .grid { display: grid; grid-template-columns: 1fr 1fr; gap: 18px; }
  .panel {
    border-radius: 14px;
    padding: 20px;
    border: 1px solid rgba(128,128,128,0.22);
  }
  .panel.dark { background: #181817; color: #f3f3f1; }
  .panel.light { background: #f3f3f1; color: #181817; }
  .label { font-size: 11px; font-weight: 600; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.65; margin-bottom: 14px; }
  .row { display: flex; align-items: flex-end; gap: 18px; flex-wrap: wrap; margin-bottom: 18px; }
  .item { display: flex; flex-direction: column; align-items: center; gap: 6px; }
  .cap { font-size: 10px; opacity: 0.7; font-family: ui-monospace, SFMono-Regular, monospace; }
  .tray-bar {
    display: flex;
    align-items: center;
    gap: 18px;
    padding: 10px 14px;
    border-radius: 9px;
    margin-bottom: 12px;
  }
  .panel.dark .tray-bar { background: #0d0d0c; border: 1px solid #2a2a28; }
  .panel.light .tray-bar { background: #e6e6e3; border: 1px solid #d1d1cc; }
  .pixelated { image-rendering: pixelated; }
  .mac-template-dark { filter: invert(1); }
</style>
</head>
<body>
  <h1>Repose Desktop — Brand Icon &amp; Adaptive Tray Contact Sheet</h1>
  <div class="sub">Exact mitosis geometry (viewBox 9 9 82 82) · Obsidian #141413 tile + #2a2a28 rim · #f3f3f1 mother + #8aa4d8 daughter · 2px furrow cut on monochrome tray marks</div>
  <div class="grid">
    <div class="panel dark">
      <div class="label">Dark Dock / Panel Surface (#181817)</div>
      <div class="row">
        <div class="item"><img src="${pngToDataUrl(assets.app256)}" width="128" height="128" /><span class="cap">Linux 128</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.icns256)}" width="128" height="128" /><span class="cap">macOS HIG 128</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.app64)}" width="64" height="64" /><span class="cap">64</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.app32)}" width="32" height="32" /><span class="cap">32</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.app16)}" width="16" height="16" /><span class="cap">16</span></div>
      </div>
      <div class="tray-bar">
        <div class="item"><img src="${pngToDataUrl(assets.trayLight22)}" width="22" height="22" /><span class="cap">tray-light 1x</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.trayLight44)}" width="22" height="22" /><span class="cap">tray-light @2x</span></div>
        <div class="item"><img class="pixelated" src="${pngToDataUrl(assets.trayLight22)}" width="66" height="66" /><span class="cap">3x zoom</span></div>
        <div class="item"><img class="mac-template-dark" src="${pngToDataUrl(assets.trayTpl18)}" width="18" height="18" /><span class="cap">macTpl 18</span></div>
        <div class="item"><img class="mac-template-dark pixelated" src="${pngToDataUrl(assets.trayTpl18)}" width="54" height="54" /><span class="cap">macTpl 3x</span></div>
      </div>
    </div>

    <div class="panel light">
      <div class="label">Light Dock / Panel Surface (#f3f3f1)</div>
      <div class="row">
        <div class="item"><img src="${pngToDataUrl(assets.app256)}" width="128" height="128" /><span class="cap">Linux 128</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.icns256)}" width="128" height="128" /><span class="cap">macOS HIG 128</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.app64)}" width="64" height="64" /><span class="cap">64</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.app32)}" width="32" height="32" /><span class="cap">32</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.app16)}" width="16" height="16" /><span class="cap">16</span></div>
      </div>
      <div class="tray-bar">
        <div class="item"><img src="${pngToDataUrl(assets.trayDark22)}" width="22" height="22" /><span class="cap">tray-dark 1x</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.trayDark44)}" width="22" height="22" /><span class="cap">tray-dark @2x</span></div>
        <div class="item"><img class="pixelated" src="${pngToDataUrl(assets.trayDark22)}" width="66" height="66" /><span class="cap">3x zoom</span></div>
        <div class="item"><img src="${pngToDataUrl(assets.trayTpl18)}" width="18" height="18" /><span class="cap">macTpl 18</span></div>
        <div class="item"><img class="pixelated" src="${pngToDataUrl(assets.trayTpl18)}" width="54" height="54" /><span class="cap">macTpl 3x</span></div>
      </div>
    </div>
  </div>
</body>
</html>`;

	await page.setViewportSize({ width: 1120, height: 420 });
	await page.setContent(html, { waitUntil: 'load' });
	const bodyHeight = await page.evaluate(() => Math.ceil(document.body.getBoundingClientRect().height));
	await page.setViewportSize({ width: 1120, height: bodyHeight });
	await page.screenshot({ path: outPath, fullPage: false });
}

async function main() {
	const previewIdx = process.argv.indexOf('--preview-out');
	const skipPreview = process.argv.includes('--no-preview');
	const previewOut =
		previewIdx >= 0 && process.argv[previewIdx + 1]
			? process.argv[previewIdx + 1]
			: '/tmp/desktop-icon-preview.png';

	fs.mkdirSync(assetsDir, { recursive: true });
	const scalableDir = path.join(hicolorDir, 'scalable', 'apps');
	fs.mkdirSync(scalableDir, { recursive: true });

	// 1. Write static SVG app icon (NO @media prefers-color-scheme CSS).
	const appIconSvg = buildAppIconSvg({ higMargin: false, rimWidth: 8, includeShadow: false });
	fs.writeFileSync(path.join(assetsDir, 'app-icon.svg'), appIconSvg, 'utf8');
	fs.writeFileSync(path.join(assetsDir, 'icon.svg'), appIconSvg, 'utf8');
	fs.writeFileSync(path.join(scalableDir, 'repose-desktop.svg'), appIconSvg, 'utf8');

	const browser = await launchChromium();
	try {
		const page = await browser.newPage();

		// 2. Rasterize Linux hicolor PNGs + 256x256 root icon.png.
		const hicolorPngs = new Map();
		for (const size of HICOLOR_SIZES) {
			// Ensure rim remains crisp (~1px) at smaller icon sizes while staying subtle at 128+.
			const rimWidth = size <= 24 ? 28 : size <= 48 ? 16 : 8;
			const svg = buildAppIconSvg({ higMargin: false, rimWidth, includeShadow: false });
			const png = await rasterizeSvgToPng(page, svg, size, size);
			hicolorPngs.set(size, png);

			const dir = path.join(hicolorDir, `${size}x${size}`, 'apps');
			fs.mkdirSync(dir, { recursive: true });
			fs.writeFileSync(path.join(dir, 'repose-desktop.png'), png);
		}
		fs.writeFileSync(path.join(assetsDir, 'icon.png'), hicolorPngs.get(256));

		// 3. Rasterize macOS HIG (~10% safe squircle margin) chunks & pack valid .icns container.
		const icnsChunks = [];
		let icns256 = null;
		for (const spec of ICNS_SPECS) {
			const rimWidth = spec.size <= 32 ? 24 : spec.size <= 64 ? 14 : 8;
			const svg = buildAppIconSvg({
				higMargin: true,
				rimWidth,
				includeShadow: spec.size >= 128
			});
			const png = await rasterizeSvgToPng(page, svg, spec.size, spec.size);
			if (spec.size === 256) icns256 = png;
			icnsChunks.push({ type: spec.type, png });
		}
		const icnsBuf = buildIcnsBuffer(icnsChunks);
		fs.writeFileSync(path.join(assetsDir, 'icon.icns'), icnsBuf);

		// 4. Rasterize macOS template tray icon (18x18 & 36x36 @2x, pure #000000 alpha-only, 2px furrow cut).
		const trayTpl18Svg = buildTrayIconSvg({
			color: '#000000',
			canvasPx: 18,
			paddingPx: 1,
			cutPx: 2.1
		});
		const trayTpl18 = await rasterizeSvgToPng(page, trayTpl18Svg, 18, 18, {
			enforcePureBlackAlpha: true
		});
		const trayTpl36 = await rasterizeSvgToPng(page, trayTpl18Svg, 36, 36, {
			enforcePureBlackAlpha: true
		});
		fs.writeFileSync(path.join(assetsDir, 'trayTemplate.png'), trayTpl18);
		fs.writeFileSync(path.join(assetsDir, 'trayTemplate@2x.png'), trayTpl36);

		// 5. Rasterize Linux adaptive tray icons: tray-light (#f3f3f1 for dark panels) & tray-dark (#181817 for light panels).
		const trayLightSvg = buildTrayIconSvg({
			color: '#f3f3f1',
			canvasPx: 22,
			paddingPx: 2,
			cutPx: 2.2
		});
		const trayLight22 = await rasterizeSvgToPng(page, trayLightSvg, 22, 22);
		const trayLight44 = await rasterizeSvgToPng(page, trayLightSvg, 44, 44);
		fs.writeFileSync(path.join(assetsDir, 'tray-light.png'), trayLight22);
		fs.writeFileSync(path.join(assetsDir, 'tray-light@2x.png'), trayLight44);

		const trayDarkSvg = buildTrayIconSvg({
			color: '#181817',
			canvasPx: 22,
			paddingPx: 2,
			cutPx: 2.2
		});
		const trayDark22 = await rasterizeSvgToPng(page, trayDarkSvg, 22, 22);
		const trayDark44 = await rasterizeSvgToPng(page, trayDarkSvg, 44, 44);
		fs.writeFileSync(path.join(assetsDir, 'tray-dark.png'), trayDark22);
		fs.writeFileSync(path.join(assetsDir, 'tray-dark@2x.png'), trayDark44);

		// 6. Render visual contact sheet for 1x inspection.
		if (!skipPreview) {
			await renderContactSheet(page, previewOut, {
				app256: hicolorPngs.get(256),
				app64: hicolorPngs.get(64),
				app32: hicolorPngs.get(32),
				app16: hicolorPngs.get(16),
				icns256,
				trayTpl18,
				trayLight22,
				trayLight44,
				trayDark22,
				trayDark44
			});
		}

		// Quick self-verification of generated magic headers.
		const icnsMagic = icnsBuf.toString('ascii', 0, 4);
		if (icnsMagic !== 'icns') {
			throw new Error(`Unexpected .icns magic: ${icnsMagic}`);
		}
		console.log(
			`Generated Repose Desktop icons: ${HICOLOR_SIZES.length} hicolor PNGs, icon.png (256x256), ` +
				`icon.icns (${icnsChunks.length} chunks, ${icnsBuf.length} bytes, magic='${icnsMagic}'), ` +
				`trayTemplate (18/@2x), tray-light (22/@2x), tray-dark (22/@2x)` +
				(skipPreview ? '' : `, preview=${previewOut}`)
		);
	} finally {
		await browser.close();
	}
}

main().catch((err) => {
	console.error(err);
	process.exit(1);
});
