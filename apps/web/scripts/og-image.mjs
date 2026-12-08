// Draws static/og.png, the 1200x630 picture a link to repose.run unfurls
// with on X and other sites (ShareMeta.svelte, DECISIONS I-2076): the
// logo's mark and the word "repose" in Noto Serif 600, centred on the
// page's light background, in Logo.svelte's proportions and colours.
//
//   PLAYWRIGHT_CHROMIUM_PATH=<chromium> node scripts/og-image.mjs
//
// Run it from apps/web. It reads the self-hosted font from static/fonts, so
// the picture uses the same cut the header does.
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { chromium } from '@playwright/test';

const STATIC = path.resolve(import.meta.dirname, '../static');
const font = readFileSync(path.join(STATIC, 'fonts/noto-serif-latin-600-normal.woff2')).toString(
	'base64'
);

// Logo.svelte at 128px type: the mark is 1.75rem tall beside 1.125rem
// type with a 0.5rem gap, so 1.556em and 0.444em. At this size the word
// is raised 0.1em, so its x-height centres on the mark.
const html = `<!doctype html><html><head><style>
@font-face { font-family: 'Noto Serif'; font-weight: 600; src: url(data:font/woff2;base64,${font}) format('woff2'); }
html, body { margin: 0; width: 1200px; height: 630px; background: #fafafa; }
body { display: flex; align-items: center; justify-content: center; }
.logo { display: inline-flex; align-items: center; gap: 0.444em; font: 600 128px/1 'Noto Serif'; letter-spacing: -0.01em; color: #181817; }
svg { height: 1.556em; width: auto; }
.word { transform: translateY(-0.1em); }
</style></head><body><span class="logo"><svg viewBox="9 9 82 82"><path fill="#181817" d="M42.7 53.3A23 23 0 1 1 53.3 42.7A5.6 5.6 0 0 0 54.3 49.2L49.2 54.3A5.6 5.6 0 0 0 42.7 53.3Z"/><path fill="#4d6fb3" d="M60.6 50.3A21 21 0 1 1 50.3 60.6A5.6 5.6 0 0 0 49.2 54.3L54.3 49.2A5.6 5.6 0 0 0 60.6 50.3Z"/></svg><span class="word">repose</span></span></body></html>`;

const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_PATH });
const page = await browser.newPage({
	viewport: { width: 1200, height: 630 },
	deviceScaleFactor: 1
});
await page.setContent(html);
await page.evaluate(() => document.fonts.ready);
await page.screenshot({ path: path.join(STATIC, 'og.png') });
await browser.close();
