// Loads the live sign-in page at accounts.herakraft.co (read only: an
// authorization request starts an interaction and nothing else) and, for
// "after", rewrites the server-rendered sign-in experience in the page the
// way the settings in ops/logto/README.md would, with sign-in-repose.css as the
// app's CSS.
// Once those settings are applied, the before rows read the same as the
// after rows. Run from this directory:
//   CHROME=<chromium> node preview.mjs <out-dir>
import { chromium } from '../../apps/web/node_modules/@playwright/test/index.mjs';
import crypto from 'node:crypto';
import fs from 'node:fs';
const css = fs.readFileSync(new URL('./sign-in-repose.css', import.meta.url), 'utf8');
const out = process.argv[2] || 'shots';
fs.mkdirSync(out, { recursive: true });
const after = {
  color: { primaryColor: '#181817', darkPrimaryColor: '#F4F4F5', isDarkModeEnabled: true },
  branding: { logoUrl: 'https://repose.run/favicon.png', darkLogoUrl: 'https://repose.run/favicon.svg', favicon: 'https://repose.run/favicon.png' },
  hideLogtoBranding: process.env.HIDE_LOGTO !== '0',
  customCss: css,
};
const b = await chromium.launch({ executablePath: process.env.CHROME });
const rows = [];
for (const mode of ['before', 'after']) for (const scheme of ['light', 'dark']) for (const width of [1440, 390]) {
  const ctx = await b.newContext({ viewport: { width, height: width === 390 ? 844 : 900 }, colorScheme: scheme, deviceScaleFactor: 1 });
  const p = await ctx.newPage();
  const v = crypto.randomBytes(32).toString('base64url');
  const q = new URLSearchParams({ client_id: 'osfcu4s5rg0p6tn91lpb8', redirect_uri: 'https://repose.run/callback', response_type: 'code', scope: 'openid offline_access profile email', prompt: 'consent', state: 'preview', code_challenge: crypto.createHash('sha256').update(v).digest('base64url'), code_challenge_method: 'S256' });
  await p.goto('https://accounts.herakraft.co/oidc/auth?' + q, { waitUntil: 'networkidle' });
  if (mode === 'after') {
    let hit = false;
    await p.route(/\/sign-in\?app_id=/, async (route) => {
      const r = await route.fetch();
      let t = await r.text();
      const m = t.match(/window\.logtoSsr = Object\.freeze\((\{[\s\S]*?\})\);\n/);
      const ssr = JSON.parse(m[1]);
      Object.assign(ssr.signInExperience.data, after);
      t = t.replace(m[0], `window.logtoSsr = Object.freeze(${JSON.stringify(ssr)});\n`);
      await route.fulfill({ response: r, body: t }); hit = true;
    });
    await p.reload({ waitUntil: 'networkidle' });
    if (!hit) throw new Error('sign-in page not rewritten');
  }
  await p.waitForSelector('button[type=submit]');
  await p.waitForTimeout(500);
  const m = await p.evaluate(() => {
    const cs = (el) => getComputedStyle(el);
    const btn = document.querySelector('button[type=submit]');
    const gh = document.querySelector('button[class*="socialLinkButton"]');
    const sig = document.querySelector('.logto_signature');
    const card = document.querySelector('.logto_main-content');
    const ghBox = gh?.getBoundingClientRect();
    return {
      theme: document.documentElement.dataset.theme,
      body: cs(document.body).backgroundColor,
      card: cs(card).backgroundColor,
      text: cs(document.querySelector('[class*="_headline"]')).color,
      button: `${cs(btn).backgroundColor} on ${cs(btn).color}`,
      github: gh ? `${cs(gh).backgroundColor} on ${cs(gh).color}, top ${Math.round(ghBox.top)}px` : 'none',
      poweredBy: !!sig && sig.getBoundingClientRect().height > 0,
      link: cs(document.querySelector('.logto_main-content a[class*="_primary"]')).color,
      logo: document.querySelector('.logto_branding-header img')?.src,
      scrollX: document.documentElement.scrollWidth > innerWidth,
    };
  });
  await p.click('input[name=identifier]');
  // The focus ring of each control a keyboard reaches after the email field.
  m.focus = [];
  for (let i = 0; i < 3; i++) {
    await p.keyboard.press('Tab');
    m.focus.push(await p.evaluate(() => {
      const el = document.activeElement; const cs = getComputedStyle(el);
      return `${el.tagName.toLowerCase()}${el.type ? '[' + el.type + ']' : ''} outline ${cs.outlineStyle} ${cs.outlineWidth} ${cs.outlineColor}`;
    }));
  }
  m.inputBorder = await p.evaluate(() => getComputedStyle(document.querySelector('fieldset[class*="_border"]') || document.querySelector('input[name=identifier]')).borderColor);
  const file = `${out}/${mode}-${scheme}-${width}.png`;
  await p.screenshot({ path: file });
  rows.push({ mode, scheme, width, ...m });
  await ctx.close();
}
await b.close();
for (const r of rows) console.log(JSON.stringify(r));
