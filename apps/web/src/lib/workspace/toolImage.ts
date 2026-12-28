import type { ToolStep } from './types';

const RASTER_IMAGE_EXT_RE = /\.(?:png|jpe?g|gif|webp|avif|bmp|ico)$/i;
const SVG_EXT_RE = /\.svg$/i;
const BINARY_IMAGE_OUTPUT_RE =
	/^(?:showing\s+binary\s+file\s+of\s+type|binary\s+file\s+of\s+type|read\s+image(?:\s+file)?(?:\s*[:[\-(])?)\s*(image\/[a-z0-9.+-]+)/i;

function stripPathSuffix(filePath: string): string {
	return filePath.trim().replace(/[?#].*$/, '');
}

export function isAbsoluteGuestPath(filePath: string): boolean {
	const trimmed = filePath.trim();
	return trimmed.startsWith('/') || trimmed === '~' || trimmed.startsWith('~/');
}

export function isRasterImagePath(filePath?: string): boolean {
	if (!filePath) return false;
	return RASTER_IMAGE_EXT_RE.test(stripPathSuffix(filePath));
}

export function isSvgPath(filePath?: string): boolean {
	if (!filePath) return false;
	return SVG_EXT_RE.test(stripPathSuffix(filePath));
}

/**
 * Matches single-line binary image placeholders returned by agents when reading
 * an image file (for example, Antigravity's "Showing binary file of type image/png").
 */
export function extractBinaryImageMime(output?: string): string {
	const trimmed = (output ?? '').trim();
	if (!trimmed || trimmed.includes('\n')) return '';
	const match = BINARY_IMAGE_OUTPUT_RE.exec(trimmed);
	return match ? match[1].toLowerCase() : '';
}

export function isBinaryImageReadOutput(output?: string): boolean {
	return extractBinaryImageMime(output) !== '';
}

/**
 * Returns true when an expanded tool step should render an inline guest image
 * preview instead of source code lines or raw binary placeholder text.
 */
export function isImageToolStep(
	step: Pick<ToolStep, 'kind' | 'file_path' | 'output' | 'status'>
): boolean {
	const filePath = (step.file_path ?? '').trim();
	if (!filePath || step.status === 'error') return false;

	if (step.kind === 'read') {
		if (isRasterImagePath(filePath)) return true;
		if (isBinaryImageReadOutput(step.output)) return true;
		if (isSvgPath(filePath) && !(step.output ?? '').trim() && step.status === 'ok') {
			return true;
		}
		return false;
	}

	return isBinaryImageReadOutput(step.output);
}

/**
 * Cache key for `fsBlobCache`, sharing entries with FileMediaView and Markdown
 * images for absolute paths while scoping relative paths to their worktree.
 */
export function toolImageCacheKey(machine: string, filePath: string, worktree?: string): string {
	const trimmed = filePath.trim();
	if (isAbsoluteGuestPath(trimmed) || !worktree) {
		return `${machine}:raw:${trimmed}`;
	}
	return `${machine}:raw:${worktree}::${trimmed}`;
}
