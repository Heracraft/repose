// Fills inside a surface (system.md "Fills inside a surface", DECISIONS I-2623).
//
// In the dark, lighter is nearer: a field, a choice card or a list box is one
// step lighter than the dialog, card or page it sits on. A component that
// paints the page colour (--hk-bg) inside a dialog breaks that: the fill is a
// faint tint in the light and the darkest colour in the kit in the dark, so a
// light screenshot does not show the mistake.
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { describe, expect, it } from 'vitest';

const SRC = join(process.cwd(), 'src');

// The page colour belongs to the page. These are the places that are the
// page: rails, headers, full-screen stages, and the two onboarding pictures
// that draw a small page. Anything else that wants a quiet fill inside a
// dialog, card or panel takes var(--hk-field); a picked or hovered one takes
// var(--hk-field-on). Add a line here only for page chrome, and say why.
const PAGE_CHROME: Record<string, string[]> = {
	'lib/components/DashRail.svelte': ['.dash-topbar', '.plan-line', '.rail'],
	'lib/components/SiteHeader.svelte': ['.site-header'],
	'lib/components/project/BrowserView.svelte': ['.stage:fullscreen'],
	// A small picture of the product's own page.
	'lib/components/project/OnboardingConnect.svelte': ['.scene'],
	'lib/components/project/OnboardingWorkspace.svelte': ['.scene'],
	// The landing's sticky bands cover what scrolls under them.
	'lib/components/landing/ScrollWheel.svelte': [
		'.sw-sticky',
		'.sw-backdrop',
		'.sw-place',
		'.sw-mix'
	],
	// The docs rail and its sticky search band.
	'routes/docs/+layout.svelte': ['.sidebar', '.search-box'],
	// A step's number sits on the page and covers the line behind it.
	'routes/connectors/[name]/+page.svelte': ['.steps li::before']
};

function walk(dir: string, out: string[] = []): string[] {
	for (const entry of readdirSync(dir)) {
		const full = join(dir, entry);
		if (statSync(full).isDirectory()) walk(full, out);
		else if (entry.endsWith('.svelte')) out.push(full);
	}
	return out;
}

describe('the page colour stays on the page', () => {
	it('forbids background: var(--hk-bg) in a component outside page chrome', () => {
		const offenders: string[] = [];
		const files = [
			...walk(join(SRC, 'lib/components')),
			...walk(join(SRC, 'lib/workspace')),
			...walk(join(SRC, 'routes'))
		];
		for (const file of files) {
			const rel = relative(SRC, file);
			const style = readFileSync(file, 'utf8').match(/<style[^>]*>([\s\S]*?)<\/style>/)?.[1];
			if (!style) continue;
			const css = style.replace(/\/\*[\s\S]*?\*\//g, '');
			for (const m of css.matchAll(/([^{}@]+)\{([^{}]+)\}/g)) {
				if (!/background(?:-color)?\s*:\s*var\(--hk-bg\)/.test(m[2])) continue;
				const selector = m[1].trim().replace(/\s+/g, ' ');
				const allowed = PAGE_CHROME[rel] ?? [];
				if (selector.split(',').some((s) => allowed.includes(s.trim()))) continue;
				offenders.push(`${rel}: ${selector}`);
			}
		}
		expect(
			offenders,
			'These rules paint the page colour (--hk-bg). Inside a dialog, card or panel it is darker than its container in the dark. Use var(--hk-field) for a field, choice card or list box and var(--hk-field-on) for its picked or hovered state (system.md "Fills inside a surface", I-2623).'
		).toEqual([]);
	});
});
