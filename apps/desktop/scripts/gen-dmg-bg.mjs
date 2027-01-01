#!/usr/bin/env node
/**
 * The background picture of the macOS disk image's Finder window.
 *
 *   node scripts/gen-dmg-bg.mjs                  writes assets/dmg/dmg-bg.{svg,png} and dmg-bg@2x.png
 *   node scripts/gen-dmg-bg.mjs --preview <dir>  also writes a drawn Finder window, light and dark, to <dir>
 *
 * The window is 540 by 360 points (build-macos.sh sets it). Repose.app sits
 * at 150,170 and the Applications link at 390,170, both 96 point icons with
 * their names under them.
 *
 * The picture is an obsidian field (the app icon's tile) with one stone tray
 * that holds both icons, their names and an arrow from the app to the folder.
 * No words, no gradient.
 *
 * Finder draws an icon's name dark in Light Mode and light in Dark Mode, over
 * any picture. One fixed tone can serve both only near the middle, where black
 * and white reach the same contrast (about 4.5 to 1). The tray is that tone,
 * and it is the only place a name is drawn. This script refuses a tray tone
 * under 4.5 to 1 against either.
 *
 * Rendered with the headless Chromium that apps/web already installs
 * (as gen-icons.mjs does), so it runs on Linux and macOS with nothing added.
 */
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const desktopRoot = path.resolve(__dirname, '..');
const webRoot = path.resolve(desktopRoot, '../web');
const outDir = path.join(desktopRoot, 'assets', 'dmg');

/** The Finder window's content, in points. build-macos.sh uses the same numbers. */
export const DMG_WINDOW = { width: 540, height: 360, iconSize: 96, textSize: 12 };
export const DMG_ICONS = { app: { x: 150, y: 170 }, applications: { x: 390, y: 170 } };

const OBSIDIAN = '#141413'; // the app icon's tile (assets/icon.svg)
const ALABASTER = '#f3f3f1'; // the app icon's mother lobe
const STONE = '#767674'; // black and white both read on it

// The tray: both icons with a 48 point margin, down to under the names.
const TRAY = { x: 54, y: 88, width: 432, height: 188, radius: 30 };
// The arrow: between the two icons' edges (198 to 342), on their centre line.
const ARROW = { from: 228, to: 310, y: 170, head: 10, stroke: 2 };

function luminance(hex) {
	const [r, g, b] = [1, 3, 5].map((i) => {
		const c = parseInt(hex.slice(i, i + 2), 16) / 255;
		return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
	});
	return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a, b) {
	const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
	return (hi + 0.05) / (lo + 0.05);
}

export function buildDmgBackgroundSvg() {
	const { width, height } = DMG_WINDOW;
	const a = ARROW;
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${width} ${height}" width="${width}" height="${height}">
	<rect width="${width}" height="${height}" fill="${OBSIDIAN}" />
	<rect x="${TRAY.x}" y="${TRAY.y}" width="${TRAY.width}" height="${TRAY.height}" rx="${TRAY.radius}" fill="${STONE}" />
	<g fill="none" stroke="${ALABASTER}" stroke-width="${a.stroke}" stroke-linecap="round" stroke-linejoin="round">
		<path d="M${a.from} ${a.y}H${a.to}" />
		<path d="M${a.to - a.head + 1} ${a.y - a.head}l${a.head} ${a.head}l-${a.head} ${a.head}" />
	</g>
</svg>
`;
}

async function launchChromium() {
	const webRequire = createRequire(path.join(webRoot, 'package.json'));
	const { chromium } = webRequire('@playwright/test');
	return chromium.launch({ headless: true });
}

async function render(browser, html, { width, height, scale, out }) {
	const page = await browser.newPage({ viewport: { width, height }, deviceScaleFactor: scale });
	await page.setContent(html, { waitUntil: 'load' });
	await page.screenshot({ path: out, fullPage: false });
	await page.close();
}

/** A drawing of the mounted window, to judge the picture under Finder's icons and names. Not shipped. */
function previewHtml(svg, mode) {
	const { width, height, iconSize, textSize } = DMG_WINDOW;
	const dark = mode === 'dark';
	const icon = fs.readFileSync(path.join(desktopRoot, 'assets', 'icon.png')).toString('base64');
	const half = iconSize / 2;
	const name = (text, at) =>
		`<div style="position:absolute;left:${at.x - 80}px;width:160px;top:${at.y + half + 6}px;text-align:center;font:500 ${textSize}px -apple-system,'SF Pro Text',Inter,sans-serif;color:${dark ? 'rgba(255,255,255,.85)' : 'rgba(0,0,0,.85)'}">${text}</div>`;
	const lights = ['#ff5f57', '#febc2e', '#28c840']
		.map((c) => `<i style="width:12px;height:12px;border-radius:50%;background:${c}"></i>`)
		.join('');
	return `<html><body style="margin:0;background:${dark ? '#1e1e1e' : '#ececec'}">
<div style="position:relative;width:${width}px;height:28px;display:flex;align-items:center;justify-content:center;font:600 13px -apple-system,Inter,sans-serif;color:${dark ? '#dddddd' : '#333333'}"><span style="position:absolute;left:10px;top:8px;display:flex;gap:8px">${lights}</span>Repose</div>
<div style="position:relative;width:${width}px;height:${height}px">
<div style="position:absolute;inset:0">${svg}</div>
<img src="data:image/png;base64,${icon}" style="position:absolute;left:${DMG_ICONS.app.x - half}px;top:${DMG_ICONS.app.y - half}px;width:${iconSize}px;height:${iconSize}px">
<svg viewBox="0 0 96 96" width="${iconSize}" height="${iconSize}" style="position:absolute;left:${DMG_ICONS.applications.x - half}px;top:${DMG_ICONS.applications.y - half}px"><path d="M8 26a8 8 0 0 1 8-8h22l8 8h34a8 8 0 0 1 8 8v40a8 8 0 0 1-8 8H16a8 8 0 0 1-8-8z" fill="#3aa0f0"/><path d="M8 38h80v36a8 8 0 0 1-8 8H16a8 8 0 0 1-8-8z" fill="#62b8f8"/></svg>
${name('Repose', DMG_ICONS.app)}${name('Applications', DMG_ICONS.applications)}
</div></body></html>`;
}

async function main() {
	for (const [label, ink] of [
		['Light Mode', '#000000'],
		['Dark Mode', '#ffffff']
	]) {
		const ratio = contrast(STONE, ink);
		if (ratio < 4.5) {
			throw new Error(
				`gen-dmg-bg: an icon's name in ${label} reads ${ratio.toFixed(2)} to 1 on the tray (${STONE}); it needs 4.5`
			);
		}
	}

	const svg = buildDmgBackgroundSvg();
	fs.mkdirSync(outDir, { recursive: true });
	fs.writeFileSync(path.join(outDir, 'dmg-bg.svg'), svg);

	const { width, height } = DMG_WINDOW;
	const page = `<html><body style="margin:0">${svg}</body></html>`;
	const browser = await launchChromium();
	try {
		await render(browser, page, { width, height, scale: 1, out: path.join(outDir, 'dmg-bg.png') });
		await render(browser, page, { width, height, scale: 2, out: path.join(outDir, 'dmg-bg@2x.png') });

		const at = process.argv.indexOf('--preview');
		if (at !== -1) {
			const previewDir = path.resolve(process.argv[at + 1] ?? '.');
			fs.mkdirSync(previewDir, { recursive: true });
			for (const mode of ['light', 'dark']) {
				await render(browser, previewHtml(svg, mode), {
					width,
					height: height + 28,
					scale: 1,
					out: path.join(previewDir, `dmg-finder-preview-${mode}.png`)
				});
			}
		}
	} finally {
		await browser.close();
	}
	console.log(`gen-dmg-bg: wrote ${path.relative(process.cwd(), outDir)}/dmg-bg.{svg,png} and dmg-bg@2x.png`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
	main().catch((err) => {
		console.error(err.message ?? err);
		process.exit(1);
	});
}
