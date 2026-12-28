import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { describe, expect, it } from 'vitest';

const WORKSPACE_ROOT = join(process.cwd(), 'src/lib/workspace');

function walkSvelteFiles(dir: string, out: string[] = []): string[] {
	for (const entry of readdirSync(dir)) {
		const full = join(dir, entry);
		const st = statSync(full);
		if (st.isDirectory()) {
			walkSvelteFiles(full, out);
		} else if (entry.endsWith('.svelte')) {
			out.push(full);
		}
	}
	return out;
}

function extractStyle(src: string): string {
	const match = src.match(/<style[^>]*>([\s\S]*?)<\/style>/);
	return match ? match[1] : '';
}

function stripCssComments(css: string): string {
	return css.replace(/\/\*[\s\S]*?\*\//g, '');
}

function extractCssRules(css: string): { selector: string; body: string }[] {
	const rules: { selector: string; body: string }[] = [];
	const clean = stripCssComments(css);
	const re = /([^{}@]+)\{([^{}]+)\}/g;
	let m: RegExpExecArray | null;
	while ((m = re.exec(clean)) !== null) {
		rules.push({
			selector: m[1].trim().replace(/\s+/g, ' '),
			body: m[2]
		});
	}
	return rules;
}

function parseDeclarations(body: string): { prop: string; val: string }[] {
	const out: { prop: string; val: string }[] = [];
	for (const raw of body.split(';')) {
		const trimmed = raw.trim();
		if (!trimmed) continue;
		const colon = trimmed.indexOf(':');
		if (colon < 0) continue;
		out.push({
			prop: trimmed.slice(0, colon).trim().toLowerCase(),
			val: trimmed.slice(colon + 1).trim()
		});
	}
	return out;
}

const COLOR_PROP_RE =
	/^(?:color|background|background-color|border|border-color|border-top|border-right|border-bottom|border-left|fill|stroke|outline|outline-color)$/;

const RAW_COLOR_VAL_RE = /#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?|oklch)\s*\(/i;

const SELECTION_SELECTOR_RE =
	/(?:\.is-(?:selected|checked|active)|\[aria-(?:checked|selected)|(?:^|[\s>+~])\.[a-z0-9_-]*(?:badge|pill|chip|tab|opt|radio|checkbox|rec-)[a-z0-9_-]*)/i;

// Ratchet caps for pre-existing legacy violations only (DECISIONS I-2346).
// Never add new files or increase numbers here; only lower or remove entries as code is cleaned up.
const LEGACY_RAW_COLOR_CAP: Record<string, number> = {
	'components/canvas/ComposerBar.svelte': 1,
	'components/canvas/WorkLogFold.svelte': 6,
	'components/inspector/PreviewInspector.svelte': 2,
	'components/inspector/file/FileStructuredView.svelte': 1
};

const LEGACY_ACCENT_MIX_CAP: Record<string, number> = {
	'components/inspector/DiffInspector.svelte': 2,
	'components/inspector/file/FileCodeView.svelte': 4,
	'components/inspector/file/FileMarkdownView.svelte': 1
};

const LEGACY_ACCENT_SELECTION_CAP: Record<string, number> = {
	'components/inspector/file/FileCodeView.svelte': 2,
	'components/inspector/file/FileMediaView.svelte': 1
};

describe('Workspace UI guardrails', () => {
	const files = walkSvelteFiles(WORKSPACE_ROOT);

	it('forbids hand-rolled segmented control classes outside SegmentedControl.svelte', () => {
		const violations: string[] = [];
		const bannedClassRe =
			/\.(?:[a-z0-9_-]*seg-(?:btn|track|pill|hit|inline|mini)|(?:mp-effort|steer|ws-vp)-seg|ccs-pop-tabs)\b/g;

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			if (rel === 'components/shell/SegmentedControl.svelte') continue;
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;
			const matches = css.match(bannedClassRe);
			if (matches && matches.length > 0) {
				violations.push(`${rel}: ${Array.from(new Set(matches)).join(', ')}`);
			}
		}

		expect(
			violations,
			'Use the shared SegmentedControl.svelte component instead of hand-rolling segmented control classes'
		).toEqual([]);
	});

	it('forbids inflating segmented controls or compact toolbar buttons to >=40px inside mobile media queries', () => {
		const violations: string[] = [];
		const compactControlSelectorRe =
			/\.(?:[a-z0-9_-]*(?:seg|dur|tool-icon|ffv-btn|fsv-btn|fcv-action-btn|fm-icon-btn)[a-z0-9_-]*)\b/;
		const oversizedHeightRe = /\b(?:min-)?height\s*:\s*(?:4[0-9]|5[0-9])px\b/;

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;

			const mediaRe =
				/@media[^{]*(?:max-width\s*:\s*(?:767\.98|639\.98)px|pointer\s*:\s*coarse)[^{]*\{/g;
			let m: RegExpExecArray | null;
			while ((m = mediaRe.exec(css)) !== null) {
				let depth = 1;
				let i = m.index + m[0].length;
				while (i < css.length && depth > 0) {
					if (css[i] === '{') depth += 1;
					else if (css[i] === '}') depth -= 1;
					i += 1;
				}
				const block = css.slice(m.index + m[0].length, i - 1);
				const ruleRe = /([^{}]+)\{([^{}]+)\}/g;
				let r: RegExpExecArray | null;
				while ((r = ruleRe.exec(block)) !== null) {
					const selector = r[1].trim();
					const body = r[2];
					if (compactControlSelectorRe.test(selector) && oversizedHeightRe.test(body)) {
						violations.push(`${rel} -> "${selector.replace(/\s+/g, ' ')}" sets >=40px height on mobile`);
					}
				}
			}
		}

		expect(
			violations,
			'Keep segmented controls & compact toolbar buttons visually compact (28-32px) on mobile and expand touch targets invisibly with ::after'
		).toEqual([]);
	});

	it('forbids decorative green, emerald, purple, violet, and indigo colors in Workspace components (I-2346)', () => {
		const violations: string[] = [];
		const bannedPaletteRe =
			/(?:--(?:ws|hk)-(?:green|emerald|purple|violet|indigo)\b|#(?:22c55e|16a34a|10b981|059669|8b5cf6|7c3aed|6366f1|4f46e5)\b)/i;

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = stripCssComments(extractStyle(readFileSync(file, 'utf8')));
			if (!css) continue;
			for (const rule of extractCssRules(css)) {
				for (const { prop, val } of parseDeclarations(rule.body)) {
					if (COLOR_PROP_RE.test(prop) && bannedPaletteRe.test(val)) {
						violations.push(`${rel} -> ${rule.selector} { ${prop}: ${val} }`);
					}
				}
			}
		}

		expect(
			violations,
			'Workspace components are monochrome-first (DECISIONS I-2346). Green is reserved strictly for diff addition tokens in workspace.css; never use decorative green/purple/indigo.'
		).toEqual([]);
	});

	it('forbids new raw hex/rgb/hsl/oklch color literals in Workspace component styles (I-2346)', () => {
		const violations: string[] = [];

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;
			const hits: string[] = [];
			for (const rule of extractCssRules(css)) {
				for (const { prop, val } of parseDeclarations(rule.body)) {
					if (COLOR_PROP_RE.test(prop) && RAW_COLOR_VAL_RE.test(val)) {
						hits.push(`${rule.selector} { ${prop}: ${val} }`);
					}
				}
			}
			const cap = LEGACY_RAW_COLOR_CAP[rel] ?? 0;
			if (hits.length > cap) {
				violations.push(
					`${rel}: ${hits.length} raw color declaration(s) (cap ${cap}): ${hits.slice(cap).join(' | ')}`
				);
			}
		}

		expect(
			violations,
			'Define color tokens in workspace.css instead of raw hex/rgb/hsl/oklch literals in Workspace .svelte components (DECISIONS I-2346).'
		).toEqual([]);
	});

	it('forbids new color-mix() accent tint washes in Workspace component styles (I-2346)', () => {
		const violations: string[] = [];

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;
			const hits: string[] = [];
			for (const rule of extractCssRules(css)) {
				for (const { prop, val } of parseDeclarations(rule.body)) {
					if (/color-mix\s*\([^;]*--(?:ws|hk)-accent\b/i.test(val)) {
						hits.push(`${rule.selector} { ${prop}: ${val} }`);
					}
				}
			}
			const cap = LEGACY_ACCENT_MIX_CAP[rel] ?? 0;
			if (hits.length > cap) {
				violations.push(
					`${rel}: ${hits.length} accent color-mix declaration(s) (cap ${cap}): ${hits.slice(cap).join(' | ')}`
				);
			}
		}

		expect(
			violations,
			'Use monochrome Workspace surface tokens (--ws-selected-row-bg, --ws-hover-canvas, --ws-approval-chip-bg) instead of synthesizing accent color-mix washes (DECISIONS I-2346).'
		).toEqual([]);
	});

	it('forbids --ws-accent/--hk-accent on selection, tab, option, radio, checkbox, and badge states (I-2346)', () => {
		const violations: string[] = [];

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;
			const hits: string[] = [];
			for (const rule of extractCssRules(css)) {
				if (
					!SELECTION_SELECTOR_RE.test(rule.selector) ||
					/:focus\b|:focus-visible\b|\ba\b/.test(rule.selector)
				) {
					continue;
				}
				for (const { prop, val } of parseDeclarations(rule.body)) {
					if (COLOR_PROP_RE.test(prop) && /--(?:ws|hk)-accent(?:-wash)?\b/.test(val)) {
						hits.push(`${rule.selector} { ${prop}: ${val} }`);
					}
				}
			}
			const cap = LEGACY_ACCENT_SELECTION_CAP[rel] ?? 0;
			if (hits.length > cap) {
				violations.push(
					`${rel}: ${hits.length} accent selection declaration(s) (cap ${cap}): ${hits.slice(cap).join(' | ')}`
				);
			}
		}

		expect(
			violations,
			'Workspace selection, tab, radio, checkbox, option, and badge states must use monochrome tokens (--ws-invert-bg/--ws-invert-ink, --ws-selected-row-bg, --ws-seg-thumb-bg, --ws-approval-chip-*). Reserve --ws-accent for links, working indicators, and keyboard focus (DECISIONS I-2346).'
		).toEqual([]);
	});

	it('forbids status dots on healthy running machines (.ws-dot-ok)', () => {
		const violations: string[] = [];

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const src = readFileSync(file, 'utf8');
			if (/\bws-dot-ok\b/.test(src)) {
				violations.push(rel);
			}
		}

		expect(
			violations,
			'Healthy running machines are the quiet baseline state and must not render .ws-dot-ok status dots; reserve indicators for non-running/abnormal states (frozen, paused, stopped, error, transitional).'
		).toEqual([]);
	});

	it('forbids dark-mode step-down backgrounds (--ws-rail-bg / --ws-chrome-bg) inside chat cards, accordions, popovers, and dialogs', () => {
		const ALLOWED_CHROME_SURFACES = new Set([
			'components/inspector/DiffInspector.svelte::.ws-diff-toolbar',
			'components/inspector/DiffInspector.svelte::.ws-diff-tree',
			'components/inspector/DiffInspector.svelte::.ws-commit-bar',
			'components/inspector/FileInspector.svelte::.fi-head',
			'components/inspector/MachineBrowserView.svelte::.ws-browser-mac-drag',
			'components/inspector/MachineBrowserView.svelte::.ws-browser-stage',
			'components/inspector/MachineInspector.svelte::.mi-root',
			'components/inspector/MachineInspector.svelte::.mi-header',
			'components/inspector/PreviewInspector.svelte::.ws-omnibox',
			'components/inspector/RightInspector.svelte::.ws-inspector.is-machine',
			'components/inspector/file/FileTreeDrawer.svelte::.ftd-root',
			'components/shell/LeftRail.svelte::.rail',
			'components/terminal/TerminalPanel.svelte::.tp-head',
			'components/shell/WorkspaceShell.svelte::.ws-shell'
		]);
		const violations: string[] = [];

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;
			for (const rule of extractCssRules(css)) {
				for (const { prop, val } of parseDeclarations(rule.body)) {
					if (
						(prop === 'background' || prop === 'background-color') &&
						/var\(--ws-(?:rail-bg|chrome-bg)\)/.test(val)
					) {
						const key = `${rel}::${rule.selector}`;
						if (!ALLOWED_CHROME_SURFACES.has(key)) {
							violations.push(`${key} { ${prop}: ${val} }`);
						}
					}
				}
			}
		}

		expect(
			violations,
			'Never paint --ws-rail-bg or --ws-chrome-bg on nested cards, headers, accordions, inputs, or popovers: in dark mode they step down darker than the canvas/body (DECISIONS I-2623). Use --ws-card-head-bg, --ws-control-bg, or --ws-elevated-bg.'
		).toEqual([]);
	});

	it('forbids form controls in Workspace components from painting the canvas ground (I-2623)', () => {
		const violations: string[] = [];
		const fieldSelectorRe = /(?:^|[\s>+~,])(?:\.[a-z0-9_-]*(?:input|textarea|select)[a-z0-9_-]*|input|textarea|select)\b/i;

		for (const file of files) {
			const rel = relative(WORKSPACE_ROOT, file);
			const css = extractStyle(readFileSync(file, 'utf8'));
			if (!css) continue;
			for (const rule of extractCssRules(css)) {
				if (!fieldSelectorRe.test(rule.selector)) continue;
				for (const { prop, val } of parseDeclarations(rule.body)) {
					if (
						(prop === 'background' || prop === 'background-color') &&
						/var\(--(?:ws-canvas-bg|ws-bg|hk-bg)\)/.test(val)
					) {
						violations.push(`${rel} -> ${rule.selector} { ${prop}: ${val} }`);
					}
				}
			}
		}

		expect(
			violations,
			'Form controls inside Workspace surfaces must step up in dark mode using var(--hk-field), never var(--ws-canvas-bg) or var(--hk-bg) (DECISIONS I-2623).'
		).toEqual([]);
	});

	it('keeps Workspace root background rules free of mixed :has(dialog) specificity traps', () => {
		const wsCss = readFileSync(join(WORKSPACE_ROOT, 'workspace.css'), 'utf8');
		const rules = extractCssRules(wsCss);
		const bad = rules.filter(
			(r) =>
				/\bhtml:has\(\.ws-root\)\b/.test(r.selector) &&
				/:has\(dialog\b/.test(r.selector) &&
				r.selector.includes(',')
		);
		expect(
			bad.map((r) => r.selector),
			'Never combine html:has(.ws-root) and html:has(.ws-root):has(dialog...) in one selector list: LightningCSS folds comma lists into :is(), promoting light-mode specificity above dark-mode root rules and painting a white bottom chin on Android Chrome.'
		).toEqual([]);
	});
});
