#!/usr/bin/env node
/**
 * Post-build desktop renderer optimizer.
 * Runs exclusively on apps/desktop/dist/renderer (never touches apps/web):
 *   1. Removes non-desktop static marketing/PWA assets (landing/, og.png, push-sw.js,
 *      manifest.webmanifest, unused Noto Serif display fonts).
 *   2. Graph-traces SvelteKit's workspace routes (layout 0, error 1, /(workspace)/workspace*).
 *   3. Consolidates and minifies all startup workspace CSS into a single
 *      /_app/desktop/workspace.css (rewriting relative font URLs and stripping dead
 *      Noto Serif @font-face rules so Chromium never loads system FreeSerif.ttf fallback).
 *   4. Rewrites SvelteKit's app manifest to statically import only the workspace nodes
 *      (0, 1, 2, 8, 9) and bundles the entire startup graph with esbuild (splitting: true,
 *      format: 'esm', target: 'chrome134') into a single /_app/desktop/boot.js while
 *      preserving lazy dynamic chunks (e.g. @novnc/novnc RFB viewer).
 *   5. Replaces the 4-stage inline boot waterfall in index.html with a single
 *      <link rel="stylesheet"> + <script type="module" src="/_app/desktop/boot.js">,
 *      collapsing ~58 cold-start HTTP/1.1 requests down to 2 (+ 3 fonts).
 */
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import * as esbuild from 'esbuild';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const desktopRoot = path.resolve(__dirname, '..');
const rendererDir = path.join(desktopRoot, 'dist/renderer');
const immDir = path.join(rendererDir, '_app/immutable');

function dirSize(target) {
	if (!fs.existsSync(target)) return 0;
	const st = fs.statSync(target);
	if (st.isFile()) return st.size;
	let total = 0;
	for (const entry of fs.readdirSync(target, { withFileTypes: true })) {
		total += dirSize(path.join(target, entry.name));
	}
	return total;
}

function removeIfExists(target) {
	if (fs.existsSync(target)) {
		fs.rmSync(target, { recursive: true, force: true });
	}
}

/**
 * Brace-aware top-level CSS block tokenizer (respects quoted strings and comments).
 * Used to safely prune unreachable marketing/docs/dashboard rules from the shared
 * SvelteKit root stylesheet without breaking any desktop workspace, theme, dialog,
 * Tailwind utility, or dynamic runtime class.
 */
function parseCssBlocks(css) {
	const blocks = [];
	let i = 0;
	const n = css.length;
	while (i < n) {
		while (i < n && /\s/.test(css[i])) i += 1;
		if (i >= n) break;
		if (css[i] === '/' && css[i + 1] === '*') {
			const end = css.indexOf('*/', i + 2);
			i = end === -1 ? n : end + 2;
			continue;
		}
		const start = i;
		let inStr = null;
		while (i < n) {
			const ch = css[i];
			if (inStr) {
				if (ch === '\\') {
					i += 2;
					continue;
				}
				if (ch === inStr) inStr = null;
				i += 1;
				continue;
			}
			// An escaped quote in a class name (`.\[data-x\=\"y\"\]`, which Tailwind writes) opens no string.
			if (ch === '\\') {
				i += 2;
				continue;
			}
			if (ch === '/' && css[i + 1] === '*') {
				const end = css.indexOf('*/', i + 2);
				i = end === -1 ? n : end + 2;
				continue;
			}
			if (ch === '"' || ch === "'") {
				inStr = ch;
				i += 1;
				continue;
			}
			if (ch === '{' || ch === ';') break;
			i += 1;
		}
		if (i >= n) break;
		if (css[i] === ';') {
			blocks.push({ type: 'stmt', raw: css.slice(start, i + 1) });
			i += 1;
			continue;
		}
		const prelude = css.slice(start, i).trim();
		let depth = 0;
		const bodyStart = i;
		while (i < n) {
			const ch = css[i];
			if (inStr) {
				if (ch === '\\') {
					i += 2;
					continue;
				}
				if (ch === inStr) inStr = null;
				i += 1;
				continue;
			}
			if (ch === '\\') {
				i += 2;
				continue;
			}
			if (ch === '/' && css[i + 1] === '*') {
				const end = css.indexOf('*/', i + 2);
				i = end === -1 ? n : end + 2;
				continue;
			}
			if (ch === '"' || ch === "'") {
				inStr = ch;
				i += 1;
				continue;
			}
			if (ch === '{') depth += 1;
			else if (ch === '}') {
				depth -= 1;
				if (depth === 0) {
					i += 1;
					break;
				}
			}
			i += 1;
		}
		blocks.push({
			type: 'block',
			prelude,
			body: css.slice(bodyStart + 1, i - 1),
			raw: css.slice(start, i)
		});
	}
	return blocks;
}

function unescapeCssIdent(s) {
	return s.replace(/\\([0-9a-fA-F]{1,6}\s?|.)/g, (_, g) =>
		/^[0-9a-fA-F]/.test(g) ? String.fromCodePoint(parseInt(g, 16)) : g
	);
}

function splitSelectorList(prelude) {
	const sels = [];
	let cur = '';
	let paren = 0;
	let brk = 0;
	let inStr = null;
	for (let i = 0; i < prelude.length; i += 1) {
		const ch = prelude[i];
		if (inStr) {
			cur += ch;
			if (ch === '\\' && i + 1 < prelude.length) {
				i += 1;
				cur += prelude[i];
			} else if (ch === inStr) {
				inStr = null;
			}
			continue;
		}
		if (ch === '\\' && i + 1 < prelude.length) {
			i += 1;
			cur += ch + prelude[i];
			continue;
		}
		if (ch === '"' || ch === "'") {
			inStr = ch;
			cur += ch;
			continue;
		}
		if (ch === '(') paren += 1;
		else if (ch === ')') paren -= 1;
		else if (ch === '[') brk += 1;
		else if (ch === ']') brk -= 1;
		if (ch === ',' && paren === 0 && brk === 0) {
			if (cur.trim()) sels.push(cur.trim());
			cur = '';
		} else {
			cur += ch;
		}
	}
	if (cur.trim()) sels.push(cur.trim());
	return sels;
}

function pruneUnreachableCss(css, corpus) {
	const exactTokens = new Set();
	for (const m of corpus.matchAll(/[A-Za-z0-9_:/[\].!%()-]{2,}/g)) {
		exactTokens.add(m[0]);
	}
	for (const m of corpus.matchAll(/[A-Za-z_-][A-Za-z0-9_-]*/g)) {
		exactTokens.add(m[0]);
	}
	// Collect every dynamic template prefix like `hk-dot--${...}` or `ws-pill--${...}`.
	const dynamicPrefixes = [];
	for (const m of corpus.matchAll(/([A-Za-z][A-Za-z0-9_-]*-)\$\{/g)) {
		dynamicPrefixes.push(m[1]);
	}
	const uniqueDynPrefixes = [...new Set(dynamicPrefixes)];

	// Safe runtime/dynamic class allowlist (workspace, shared hk primitives, dialogs, xterm, sonner, syntax highlight, states).
	// The three field classes stay together: the kit styles them in one `:is(.hk-input, .hk-select, .hk-textarea)`
	// rule, and a rule is kept only when every class in it is reachable, so one missing name drops the border and
	// fill of all three (the New machine dialog's fields in Desktop, I-2624).
	const safeRuntimePattern =
		/^(ws-|xterm|sonner|hljs|tok-|is-|has-|hk$|hk-btn|hk-banner|hk-dot|hk-copy|hk-seg|hk-skel|hk-dialog|hk-confirm|hk-input|hk-select|hk-textarea|hk-check|hk-fields|active|open|selected|focused|dragging|resizing|visible|hidden|js|dark|light)/;

	const isClassReachable = (rawCls) => {
		const cls = unescapeCssIdent(rawCls);
		if (safeRuntimePattern.test(cls)) return true;
		if (exactTokens.has(cls)) return true;
		if (corpus.includes(cls)) return true;
		for (const pref of uniqueDynPrefixes) {
			if (cls.startsWith(pref)) return true;
		}
		// Tailwind variant classes (e.g. hover:bg-foo, dark:text-bar): keep if base class exists.
		const colonIdx = cls.lastIndexOf(':');
		if (colonIdx > 0 && corpus.includes(cls.slice(colonIdx + 1))) return true;
		return false;
	};

	const isSelectorReachable = (sel) => {
		// Strip attribute selectors `[...]` so dots inside attribute values aren't misread as classes.
		const withoutAttrs = sel.replace(/\[[^\]]*\]/g, '');
		const classes = [...withoutAttrs.matchAll(/\.((?:\\.|[A-Za-z0-9_-])+)/g)].map((m) => m[1]);
		if (classes.length === 0) return true;
		return classes.every(isClassReachable);
	};

	let kept = 0;
	let dropped = 0;
	const walk = (blocks) => {
		let out = '';
		for (const b of blocks) {
			if (b.type === 'stmt') {
				out += b.raw;
				kept += 1;
				continue;
			}
			const p = b.prelude;
			if (
				p.startsWith('@media') ||
				p.startsWith('@supports') ||
				p.startsWith('@layer') ||
				p.startsWith('@container')
			) {
				const inner = walk(parseCssBlocks(b.body));
				if (inner.trim().length > 0) {
					out += `${p}{${inner}}`;
				}
				continue;
			}
			if (p.startsWith('@')) {
				// Always keep @font-face, @keyframes, @property, etc.
				out += b.raw;
				kept += 1;
				continue;
			}
			const liveSels = splitSelectorList(p).filter(isSelectorReachable);
			if (liveSels.length > 0) {
				out += `${liveSels.join(',')}{${b.body}}`;
				kept += 1;
			} else {
				dropped += 1;
			}
		}
		return out;
	};

	const pruned = walk(parseCssBlocks(css));
	return { css: pruned, kept, dropped };
}

async function main() {
	const indexPath = path.join(rendererDir, 'index.html');
	if (!fs.existsSync(indexPath)) {
		throw new Error(`Missing renderer build at ${rendererDir}`);
	}

	const beforeBytes = dirSize(rendererDir);

	// 1. Remove non-desktop static assets (marketing landing, OG card, web push SW, PWA manifest, Noto Serif).
	for (const rel of ['landing', 'og.png', 'push-sw.js', 'manifest.webmanifest']) {
		removeIfExists(path.join(rendererDir, rel));
	}
	const fontsDir = path.join(rendererDir, 'fonts');
	if (fs.existsSync(fontsDir)) {
		for (const f of fs.readdirSync(fontsDir)) {
			if (f.startsWith('noto-serif') || f === 'OFL-noto-serif.txt') {
				removeIfExists(path.join(fontsDir, f));
			}
		}
	}

	// 2. Locate SvelteKit entry bundles and parse the route dictionary + node map.
	const entryDir = path.join(immDir, 'entry');
	const entryFiles = fs.readdirSync(entryDir);
	const appFile = entryFiles.find((f) => f.startsWith('app.') && f.endsWith('.js'));
	const startFile = entryFiles.find((f) => f.startsWith('start.') && f.endsWith('.js'));
	if (!appFile || !startFile) {
		throw new Error('Could not locate SvelteKit entry/app or entry/start bundles');
	}

	const appPath = path.join(entryDir, appFile);
	const startPath = path.join(entryDir, startFile);
	const appSrc = fs.readFileSync(appPath, 'utf8');

	const mapMatch = appSrc.match(/m\.f=\[([^\]]+)\]/);
	const dictMatch = appSrc.match(/(\b[A-Za-z0-9_$]+)=\{"\/":[\s\S]*?\}(?=,[A-Za-z0-9_$]+=\{handleError)/);
	if (!mapMatch || !dictMatch) {
		throw new Error('Could not parse SvelteKit app manifest (mapDeps/dictionary)');
	}

	const mapDeps = JSON.parse(`[${mapMatch[1]}]`);
	const dictVar = dictMatch[1];
	const dictJson = dictMatch[0].slice(dictVar.length + 1);
	const dictObj = JSON.parse(dictJson);

	const nodeRegex =
		/\(\)=>[A-Za-z0-9_$]+\(\(\)=>import\([`"']([^`"']+)[`"']\),__vite__mapDeps\(\[([^\]]*)\]\),import\.meta\.url\)/g;
	const nodeMatches = [...appSrc.matchAll(nodeRegex)];
	if (nodeMatches.length === 0) {
		throw new Error('Could not parse SvelteKit node loader table');
	}

	// Keep root layout (0), root error (1), and all /workspace routes.
	const keepNodeIndices = new Set([0, 1]);
	const desktopDict = {};
	for (const [route, spec] of Object.entries(dictObj)) {
		if (route.includes('/workspace')) {
			desktopDict[route] = spec;
			const flat = spec.flat(Infinity).map((n) => Math.abs(Number(n)));
			for (const idx of flat) keepNodeIndices.add(idx);
		}
	}
	if (Object.keys(desktopDict).length === 0) {
		throw new Error('Could not locate /workspace routes in SvelteKit dictionary; aborting optimize');
	}

	// 3. Collect all startup CSS files in topological node order (0, 1, 2, ...).
	const sortedKeptIndices = [...keepNodeIndices].sort((a, b) => a - b);
	const cssOrdered = [];
	const cssSeen = new Set();
	for (const idx of sortedKeptIndices) {
		const nm = nodeMatches[idx];
		if (!nm) continue;
		const deps = nm[2] ? nm[2].split(',').map(Number) : [];
		for (const d of deps) {
			const rel = mapDeps[d];
			if (!rel || !rel.endsWith('.css')) continue;
			const absCss = path.resolve(entryDir, rel);
			if (!cssSeen.has(absCss) && fs.existsSync(absCss)) {
				cssSeen.add(absCss);
				cssOrdered.push(absCss);
			}
		}
	}

	let rawCss = '';
	for (const cssFile of cssOrdered) {
		let chunk = fs.readFileSync(cssFile, 'utf8');
		// Strip dead Noto Serif @font-face rules pointing to pruned font files so Chromium
		// never attempts to fetch deleted woff2 assets or fall back to system FreeSerif.ttf.
		chunk = chunk.replace(/@font-face\s*\{[^}]*noto-serif[^}]*\}/gi, '');
		// Rewrite relative ../../../fonts/ URLs (authored relative to _app/immutable/assets/)
		// so they resolve cleanly from /_app/desktop/workspace.css.
		chunk = chunk.replace(/url\(\s*["']?(?:\.\.\/)+fonts\//g, 'url(/fonts/');
		rawCss += `${chunk}\n`;
	}

	const desktopOutDir = path.join(rendererDir, '_app/desktop');
	removeIfExists(desktopOutDir);
	fs.mkdirSync(desktopOutDir, { recursive: true });
	const outCssPath = path.join(desktopOutDir, 'workspace.css');

	// 4. Synthesize a workspace-only app module with static node imports and bundle via esbuild.
	//    Dynamic imports inside workspace nodes (e.g. @novnc/novnc RFB viewer) stay lazy split chunks.
	const nodesStartMatch = appSrc.match(/,([A-Za-z0-9_$]+)=\[\(\)=>[A-Za-z0-9_$]+\(\(\)=>import\(/);
	const nodesEndIdx = dictMatch.index - 1;
	if (!nodesStartMatch || nodesEndIdx <= nodesStartMatch.index) {
		throw new Error('Could not locate nodes array bounds in SvelteKit app.js');
	}
	const nodesVar = nodesStartMatch[1];
	const nodesStartIdx = nodesStartMatch.index;

	// Strip the leading __vite__mapDeps helper (no longer needed once nodes are static imports).
	const firstImportIdx = appSrc.indexOf('import{');
	if (firstImportIdx === -1) {
		throw new Error('Could not locate ES imports in SvelteKit app.js');
	}

	const staticNodeImports = [];
	const nodeEntries = [];
	for (let i = 0; i < nodeMatches.length; i += 1) {
		if (keepNodeIndices.has(i)) {
			const relNode = nodeMatches[i][1];
			staticNodeImports.push(`import * as __desktop_node_${i} from ${JSON.stringify(relNode)};`);
			nodeEntries.push(`()=>Promise.resolve(__desktop_node_${i})`);
		} else {
			nodeEntries.push('()=>Promise.reject(new Error("Route disabled in desktop build"))');
		}
	}

	// Preserve everything between the end of the nodes array and the dictionary (e.g. server_loads `M=[]`).
	const lastNodeMatch = nodeMatches[nodeMatches.length - 1];
	const lastNodeEnd = lastNodeMatch.index + lastNodeMatch[0].length;
	const nodesArrayCloseIdx = appSrc.indexOf(']', lastNodeEnd);
	if (nodesArrayCloseIdx === -1 || nodesArrayCloseIdx >= nodesEndIdx) {
		throw new Error('Could not locate closing bracket of SvelteKit nodes array');
	}
	const betweenNodesAndDict = appSrc.slice(nodesArrayCloseIdx + 1, nodesEndIdx);
	const afterDictIdx = dictMatch.index + dictMatch[0].length;
	const tail = appSrc.slice(afterDictIdx);

	const desktopAppSrc =
		`${staticNodeImports.join('\n')}\n` +
		appSrc.slice(firstImportIdx, nodesStartIdx) +
		`,${nodesVar}=[${nodeEntries.join(',')}]` +
		betweenNodesAndDict +
		`,${dictVar}=${JSON.stringify(desktopDict)}` +
		tail;

	const tempInitPath = path.join(rendererDir, '__desktop_init.mjs');
	const tempAppPath = path.join(entryDir, '__desktop_app.mjs');
	const tempBootPath = path.join(rendererDir, '__desktop_boot.mjs');

	// Extract SvelteKit's global variable name (e.g. __sveltekit_1pta6n2) from index.html.
	let html = fs.readFileSync(indexPath, 'utf8');
	const kitVarMatch = html.match(/(__sveltekit_[A-Za-z0-9_$]+)\s*=/);
	if (!kitVarMatch) {
		throw new Error('Could not locate __sveltekit_* global in index.html');
	}
	const kitVar = kitVarMatch[1];

	// Read SvelteKit's public env object before bundling/pruning _app/env.js so we can
	// initialize globalThis.__sveltekit_* synchronously in index.html BEFORE any ES module
	// chunk (including shared runtime chunks hoisted above boot.js by esbuild splitting) executes.
	let envExpr = '{}';
	const envJsPath = path.join(rendererDir, '_app/env.js');
	if (fs.existsSync(envJsPath)) {
		const envSrc = fs.readFileSync(envJsPath, 'utf8');
		const envMatch = envSrc.match(/export\s+const\s+env\s*=\s*(\{[\s\S]*?\})\s*;?/);
		if (envMatch) {
			envExpr = envMatch[1].replace(/\s+/g, ' ').trim();
		}
	}

	fs.writeFileSync(
		tempInitPath,
		`import { env } from './_app/env.js';\nglobalThis.${kitVar} = globalThis.${kitVar} || { base: '', env };\n`,
		'utf8'
	);
	fs.writeFileSync(tempAppPath, desktopAppSrc, 'utf8');
	fs.writeFileSync(
		tempBootPath,
		[
			`import './__desktop_init.mjs';`,
			`import * as kit from './_app/immutable/entry/${startFile}';`,
			`import * as app from './_app/immutable/entry/__desktop_app.mjs';`,
			`const target = document.getElementById('repose-svelte-root') || document.body.firstElementChild;`,
			`kit.start(app, target);`
		].join('\n'),
		'utf8'
	);

	try {
		await esbuild.build({
			entryPoints: { boot: tempBootPath },
			bundle: true,
			splitting: true,
			format: 'esm',
			platform: 'browser',
			target: 'chrome134',
			minify: true,
			treeShaking: true,
			outdir: desktopOutDir,
			chunkNames: 'chunks/[name]-[hash]',
			logLevel: 'warning',
			plugins: [
				{
					name: 'strip-stale-vite-mapdeps',
					setup(build) {
						build.onLoad({ filter: /\.js$/ }, (args) => {
							if (!args.path.startsWith(immDir)) return null;
							const contents = fs.readFileSync(args.path, 'utf8');
							if (!contents.includes('__vite__mapDeps')) return null;
							// Neutralize Vite's pre-esbuild _app/immutable/ preload table so dynamic
							// imports (desktopBridge, novnc, pele) never emit 404 modulepreload links
							// for deleted _app/immutable/ chunks after esbuild rebundles them.
							const rewritten = contents.replace(
								/const\s+__vite__mapDeps\s*=\s*\([\s\S]*?=>\s*[A-Za-z0-9_$]+\.map\([^)]+\)\s*;/g,
								'const __vite__mapDeps=()=>[];'
							);
							return { contents: rewritten, loader: 'js' };
						});
					}
				}
			]
		});
	} finally {
		removeIfExists(tempInitPath);
		removeIfExists(tempAppPath);
		removeIfExists(tempBootPath);
	}

	// Remove now-obsolete unbundled SvelteKit chunks (all reachable code is in _app/desktop/).
	removeIfExists(immDir);
	removeIfExists(path.join(rendererDir, '_app/env.js'));

	// 5. Prune genuinely unreachable marketing/docs/dashboard CSS rules against the bundled
	//    desktop JS + raw HTML corpus, minify workspace.css, and compute content hashes so
	//    Electron's immutable HTTP/V8 code cache busts automatically across app upgrades.
	let jsCorpus = fs.readFileSync(path.join(desktopOutDir, 'boot.js'), 'utf8') + '\n' + html;
	const chunksDir = path.join(desktopOutDir, 'chunks');
	if (fs.existsSync(chunksDir)) {
		for (const f of fs.readdirSync(chunksDir)) {
			if (f.endsWith('.js')) {
				jsCorpus += '\n' + fs.readFileSync(path.join(chunksDir, f), 'utf8');
			}
		}
	}
	const prunedCss = pruneUnreachableCss(rawCss, jsCorpus);
	if (!prunedCss.css.includes('.ws-shell')) {
		throw new Error('The pruned stylesheet has no .ws-shell rule; the CSS was not parsed to its end');
	}
	const minifiedCss = await esbuild.transform(prunedCss.css, {
		loader: 'css',
		minify: true,
		target: 'chrome134'
	});
	fs.writeFileSync(outCssPath, minifiedCss.code, 'utf8');

	const bootHash = crypto
		.createHash('sha256')
		.update(fs.readFileSync(path.join(desktopOutDir, 'boot.js')))
		.digest('hex')
		.slice(0, 10);
	const cssHash = crypto.createHash('sha256').update(minifiedCss.code, 'utf8').digest('hex').slice(0, 10);
	const bootHref = `/_app/desktop/boot.js?v=${bootHash}`;
	const cssHref = `/_app/desktop/workspace.css?v=${cssHash}`;

	// 6. Patch dist/renderer/index.html:
	//    - Strip dead PWA manifest, pruned Noto Serif preloads, browser favicon/apple-touch links,
	//      HTML comments, web-only Logto root-redirect check, and old _app/immutable links.
	//    - Inject <link rel="preload" as="style">, <link rel="modulepreload" href="/_app/desktop/boot.js?v=...">
	//      immediately after <meta charset="utf-8" /> so Chromium's preload scanner fetches them first.
	//    - Replace the inline 4-stage SvelteKit boot script with <script type="module" async src="/_app/desktop/boot.js?v=...">.
	html = html.replace(/<!--[\s\S]*?-->/g, '');
	html = html.replace(/\s*<link\s+rel="manifest"[^>]*>\s*/g, '\n\t\t');
	html = html.replace(/\s*<link\s+rel="(?:icon|apple-touch-icon)"[^>]*>\s*/g, '\n\t\t');
	html = html.replace(
		/\s*<link\s+rel="preload"\s+href="\/fonts\/noto-serif[^"]*"[\s\S]*?\/>\s*/g,
		'\n\t\t'
	);
	html = html.replace(/\s*<link\s+[^>]*href="\/_app\/[^"]*"[^>]*>\s*/g, '\n\t\t');

	// Replace the inline boot script with a lean desktop theme + SvelteKit env initializer
	// (dropping web-only Logto localStorage root redirect) and update its SHA-256 hash in the CSP meta tag.
	// Initializing globalThis.__sveltekit_* synchronously here ensures shared esbuild split chunks
	// imported statically by boot.js always see globalThis.__sveltekit_*.env during module evaluation.
	const leanThemeScript = `globalThis.${kitVar}={base:'',env:${envExpr}};document.documentElement.classList.add('js');try{var t=localStorage.getItem('hk-theme');if(t==='light'||t==='dark'){document.documentElement.dataset.theme=t;var m=document.querySelectorAll('meta[name="theme-color"]');for(var i=0;i<m.length;i++)m[i].content=t==='dark'?'#09090b':'#fafafa';}}catch(e){}`;
	const inlineScriptRe = /<script>([\s\S]*?document\.documentElement\.classList\.add\('js'\)[\s\S]*?)<\/script>/;
	const inlineMatch = html.match(inlineScriptRe);
	if (inlineMatch) {
		const oldHash = crypto.createHash('sha256').update(inlineMatch[1], 'utf8').digest('base64');
		const newHash = crypto.createHash('sha256').update(leanThemeScript, 'utf8').digest('base64');
		html = html.replace(inlineScriptRe, `<script>${leanThemeScript}</script>`);
		html = html.replace(`'sha256-${oldHash}'`, `'sha256-${newHash}'`);
	}

	// Ensure Desktop renderer CSP frame-src explicitly permits loopback origins
	// (localhost & 127.0.0.1 over HTTP & HTTPS) so split PreviewInspector iframes never block.
	// Note: Chromium rejects IPv6 literal wildcards like http://[::1]:* in CSP source expressions.
	html = html.replace(
		/(<meta\s+http-equiv="content-security-policy"\s+content="[^"]*?frame-src\s+)([^;"]+)/i,
		(_full, prefix, existing) => {
			const tokens = existing
				.trim()
				.split(/\s+/)
				.filter((t) => Boolean(t) && t !== 'http://[::1]:*');
			for (const src of [
				'http://localhost:*',
				'http://127.0.0.1:*',
				'https://localhost:*',
				'https://127.0.0.1:*'
			]) {
				if (!tokens.includes(src)) tokens.push(src);
			}
			return `${prefix}${tokens.join(' ')}`;
		}
	);

	const earlyPreloadLines = [
		`\t\t<link rel="preload" href="${cssHref}" as="style" />`,
		`\t\t<link rel="modulepreload" href="${bootHref}" />`
	];
	// Modulepreload every static chunk imported by boot.js so startup resolves in 1 wave,
	// while keeping heavy lazy dynamic chunks (e.g. pele diagrams, @novnc/novnc) strictly on-demand.
	const bootSrc = fs.readFileSync(path.join(desktopOutDir, 'boot.js'), 'utf8');
	const preloadedChunks = new Set();
	for (const m of bootSrc.matchAll(/from\s*["']\.\/chunks\/([^"']+\.js)["']/g)) {
		const chunkName = m[1];
		if (!preloadedChunks.has(chunkName) && fs.existsSync(path.join(chunksDir, chunkName))) {
			preloadedChunks.add(chunkName);
			earlyPreloadLines.push(`\t\t<link rel="modulepreload" href="/_app/desktop/chunks/${chunkName}" />`);
		}
	}
	// Preload the lazy desktopBridge split chunk (0 KB for web browsers, always loaded on Desktop onMount)
	// so Desktop hydrates in Wave 1 with zero extra roundtrip latency.
	if (fs.existsSync(chunksDir)) {
		for (const f of fs.readdirSync(chunksDir)) {
			if (!f.endsWith('.js') || preloadedChunks.has(f)) continue;
			const chunkSrc = fs.readFileSync(path.join(chunksDir, f), 'utf8');
			if (
				f.toLowerCase().includes('desktopbridge') ||
				chunkSrc.includes('/desktop/v1/fleet')
			) {
				preloadedChunks.add(f);
				earlyPreloadLines.push(`\t\t<link rel="modulepreload" href="/_app/desktop/chunks/${f}" />`);
			}
		}
	}
	const earlyPreload = earlyPreloadLines.join('\n');
	if (html.includes('<meta charset="utf-8" />')) {
		html = html.replace('<meta charset="utf-8" />', `<meta charset="utf-8" />\n${earlyPreload}`);
	} else {
		html = html.replace('</head>', `${earlyPreload}\n\t</head>`);
	}
	// Place workspace.css AFTER the inline <style> (which hides body until layout.css sets
	// body { visibility: visible }) so cascade order always reveals the workspace cleanly.
	const stylesheetTag = `\t\t<link rel="stylesheet" href="${cssHref}" />`;
	if (html.includes('</style>')) {
		html = html.replace('</style>', `</style>\n${stylesheetTag}`);
	} else {
		html = html.replace('</head>', `${stylesheetTag}\n\t</head>`);
	}

	const replacedBody = html.replace(
		/<div style="display: contents">[\s\S]*?<script>[\s\S]*?kit\.start\(app,\s*element\);[\s\S]*?<\/script>\s*<\/div>/,
		`<div id="repose-svelte-root" style="display: contents"></div>\n\t\t<script type="module" async src="${bootHref}"></script>`
	);
	if (replacedBody === html) {
		throw new Error('Failed to replace inline SvelteKit boot script in index.html');
	}
	html = replacedBody;

	fs.writeFileSync(indexPath, html, 'utf8');

	const afterBytes = dirSize(rendererDir);
	const bootKb = (fs.statSync(path.join(desktopOutDir, 'boot.js')).size / 1024).toFixed(1);
	const cssKb = (fs.statSync(outCssPath).size / 1024).toFixed(1);
	const lazyChunks = fs.existsSync(path.join(desktopOutDir, 'chunks'))
		? fs.readdirSync(path.join(desktopOutDir, 'chunks')).length
		: 0;
	const toMb = (b) => (b / (1024 * 1024)).toFixed(2);
	console.log(
		`Optimized desktop renderer: ${toMb(beforeBytes)} MB -> ${toMb(afterBytes)} MB ` +
			`(boot.js=${bootKb} KB, workspace.css=${cssKb} KB [pruned ${prunedCss.dropped} dead rules, kept ${prunedCss.kept}], ${lazyChunks} lazy split chunk(s))`
	);
}

main().catch((err) => {
	console.error(err);
	process.exit(1);
});
