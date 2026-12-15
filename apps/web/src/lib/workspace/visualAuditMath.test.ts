import { describe, expect, it } from 'vitest';
import {
	compositeOver,
	parseCssColor,
	srgbChannelDistance,
	wcagContrastRatio
} from '../../../tests/helpers/workspaceVisualAudit';

describe('workspaceVisualAudit color & contrast math', () => {
	it('parses rgb/rgba and computes WCAG contrast accurately', () => {
		const white = parseCssColor('rgb(255, 255, 255)')!;
		const obsidian = parseCssColor('rgb(13, 13, 17)')!;
		expect(wcagContrastRatio(white, obsidian)).toBeGreaterThan(18);
		expect(wcagContrastRatio(obsidian, obsidian)).toBeCloseTo(1, 3);
	});

	it('composites translucent colors over opaque surfaces', () => {
		const base = parseCssColor('rgb(19, 19, 24)')!;
		const overlay = parseCssColor('rgba(255, 255, 255, 0.08)')!;
		const merged = compositeOver(overlay, base);
		expect(srgbChannelDistance(merged, base)).toBeGreaterThan(15);
	});

	it('detects flat dark-on-dark code block surface separation', () => {
		const panel = parseCssColor('rgb(13, 13, 17)')!;
		const flatCode = parseCssColor('rgb(14, 14, 18)')!;
		const separatedCode = parseCssColor('rgb(22, 22, 28)')!;
		expect(srgbChannelDistance(flatCode, panel)).toBeLessThan(6);
		expect(srgbChannelDistance(separatedCode, panel)).toBeGreaterThanOrEqual(6);
	});
});
