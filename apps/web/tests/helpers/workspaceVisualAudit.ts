// Reusable Playwright visual contrast, surface-separation, broken-image, and
// overflow audit helper for Repose Workspace (DECISIONS I-2346).
//
// Catches silent visual regressions that typecheck and unit tests miss:
// - dark code blocks melting into an identical-luminance side panel
// - invisible Copy buttons on code block headers
// - broken local/relative <img> elements (naturalWidth === 0)
// - horizontal viewport overflow on desktop (1440) or mobile (390)
import type { Page } from '@playwright/test';

export interface RgbaColor {
	r: number;
	g: number;
	b: number;
	a: number;
}

export function parseCssColor(raw: string): RgbaColor | null {
	const s = raw.trim().toLowerCase();
	if (!s || s === 'transparent') return { r: 0, g: 0, b: 0, a: 0 };
	const rgbMatch = s.match(
		/^rgba?\(\s*([0-9.]+)\s*[,\s]\s*([0-9.]+)\s*[,\s]\s*([0-9.]+)(?:\s*[,/]\s*([0-9.]+%?))?\s*\)$/
	);
	if (rgbMatch) {
		let a = 1;
		if (rgbMatch[4] !== undefined) {
			a = rgbMatch[4].endsWith('%')
				? Number.parseFloat(rgbMatch[4]) / 100
				: Number.parseFloat(rgbMatch[4]);
		}
		return {
			r: Math.min(255, Math.max(0, Number.parseFloat(rgbMatch[1]))),
			g: Math.min(255, Math.max(0, Number.parseFloat(rgbMatch[2]))),
			b: Math.min(255, Math.max(0, Number.parseFloat(rgbMatch[3]))),
			a: Math.min(1, Math.max(0, Number.isFinite(a) ? a : 1))
		};
	}
	return null;
}

export function compositeOver(fg: RgbaColor, bg: RgbaColor): RgbaColor {
	const a = fg.a;
	return {
		r: fg.r * a + bg.r * (1 - a),
		g: fg.g * a + bg.g * (1 - a),
		b: fg.b * a + bg.b * (1 - a),
		a: 1
	};
}

export function relativeLuminance(c: RgbaColor): number {
	const toLinear = (ch: number) => {
		const v = ch / 255;
		return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
	};
	return 0.2126 * toLinear(c.r) + 0.7152 * toLinear(c.g) + 0.0722 * toLinear(c.b);
}

export function wcagContrastRatio(a: RgbaColor, b: RgbaColor): number {
	const la = relativeLuminance(a);
	const lb = relativeLuminance(b);
	const lighter = Math.max(la, lb);
	const darker = Math.min(la, lb);
	return (lighter + 0.05) / (darker + 0.05);
}

export function srgbChannelDistance(a: RgbaColor, b: RgbaColor): number {
	return Math.max(Math.abs(a.r - b.r), Math.abs(a.g - b.g), Math.abs(a.b - b.b));
}

export interface WorkspaceVisualAuditFinding {
	rule: 'overflow' | 'broken-image' | 'code-surface-separation' | 'button-contrast';
	detail: string;
}

export interface WorkspaceVisualAuditOptions {
	rootSelector?: string;
	minCodeSurfaceDelta?: number;
	minButtonTextContrast?: number;
}

export async function auditWorkspaceVisualHealth(
	page: Page,
	options: WorkspaceVisualAuditOptions = {}
): Promise<WorkspaceVisualAuditFinding[]> {
	const rootSelector = options.rootSelector ?? 'body';
	const minCodeSurfaceDelta = options.minCodeSurfaceDelta ?? 6;
	const minButtonTextContrast = options.minButtonTextContrast ?? 4.5;

	const raw = await page.evaluate(
		({ sel }) => {
			const root = document.querySelector(sel) ?? document.body;
			const overflow = document.documentElement.scrollWidth - window.innerWidth;

			function effectiveBg(el: Element | null): string[] {
				const stack: string[] = [];
				let cur: Element | null = el;
				while (cur) {
					const bg = getComputedStyle(cur).backgroundColor;
					if (bg && bg !== 'rgba(0, 0, 0, 0)' && bg !== 'transparent') {
						stack.push(bg);
					}
					cur = cur.parentElement;
				}
				return stack;
			}

			const brokenImages: string[] = [];
			for (const img of Array.from(root.querySelectorAll('img'))) {
				const rect = img.getBoundingClientRect();
				if (rect.width === 0 && rect.height === 0) continue;
				if (!img.complete || img.naturalWidth === 0) {
					brokenImages.push(img.getAttribute('alt') || img.getAttribute('src') || 'unnamed-img');
				}
			}

			const codeBlocks: {
				label: string;
				bgStack: string[];
				parentBgStack: string[];
				borderColor: string;
				borderWidth: number;
			}[] = [];
			for (const pre of Array.from(root.querySelectorAll('pre'))) {
				const rect = pre.getBoundingClientRect();
				if (rect.width < 20 || rect.height < 16) continue;
				const wrap = pre.closest('.md-code-block') ?? pre;
				const cs = getComputedStyle(wrap);
				codeBlocks.push({
					label: (pre.textContent || '').trim().slice(0, 40),
					bgStack: effectiveBg(pre),
					parentBgStack: effectiveBg(wrap.parentElement),
					borderColor: cs.borderTopColor,
					borderWidth: Number.parseFloat(cs.borderTopWidth) || 0
				});
			}

			const buttons: {
				label: string;
				color: string;
				bgStack: string[];
			}[] = [];
			for (const btn of Array.from(
				root.querySelectorAll('button.md-code-copy, [data-approval-kind] button')
			)) {
				const rect = btn.getBoundingClientRect();
				if (rect.width === 0 || rect.height === 0) continue;
				const cs = getComputedStyle(btn);
				if (Number.parseFloat(cs.opacity) < 0.7) continue;
				const label = (btn.textContent || btn.getAttribute('aria-label') || '').trim();
				if (!label) continue;
				buttons.push({
					label: label.slice(0, 40),
					color: cs.color,
					bgStack: effectiveBg(btn)
				});
			}

			return { overflow, brokenImages, codeBlocks, buttons };
		},
		{ sel: rootSelector }
	);

	const resolveStack = (stack: string[]): RgbaColor => {
		// Stack is ordered innermost -> outermost; composite from outermost inward over white/black fallback.
		let acc: RgbaColor = { r: 13, g: 13, b: 17, a: 1 };
		for (let i = stack.length - 1; i >= 0; i--) {
			const c = parseCssColor(stack[i]);
			if (!c) continue;
			if (i === stack.length - 1 && c.a >= 0.99) {
				acc = { ...c, a: 1 };
			} else {
				acc = compositeOver(c, acc);
			}
		}
		return acc;
	};

	const findings: WorkspaceVisualAuditFinding[] = [];

	if (raw.overflow > 0) {
		findings.push({
			rule: 'overflow',
			detail: `Horizontal overflow of ${raw.overflow}px at viewport ${page.viewportSize()?.width ?? '?'}px`
		});
	}

	for (const img of raw.brokenImages) {
		findings.push({
			rule: 'broken-image',
			detail: `Image failed to load (naturalWidth === 0): ${img}`
		});
	}

	for (const cb of raw.codeBlocks) {
		const codeBg = resolveStack(cb.bgStack);
		const parentBg = resolveStack(cb.parentBgStack);
		const delta = srgbChannelDistance(codeBg, parentBg);
		if (delta < minCodeSurfaceDelta) {
			findings.push({
				rule: 'code-surface-separation',
				detail: `Code block "${cb.label}" blends into its parent surface (max RGB delta ${delta.toFixed(1)} < ${minCodeSurfaceDelta})`
			});
		}
	}

	for (const btn of raw.buttons) {
		const fgRaw = parseCssColor(btn.color);
		if (!fgRaw) continue;
		const bg = resolveStack(btn.bgStack);
		const fg = compositeOver(fgRaw, bg);
		const ratio = wcagContrastRatio(fg, bg);
		if (ratio < minButtonTextContrast) {
			findings.push({
				rule: 'button-contrast',
				detail: `Button "${btn.label}" text contrast ${ratio.toFixed(2)}:1 < ${minButtonTextContrast}:1`
			});
		}
	}

	return findings;
}
