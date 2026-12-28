import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fsBlobCache, type FsRawBlobFetchResult } from '$lib/workspace/fs';
import {
	extractBinaryImageMime,
	isBinaryImageReadOutput,
	isImageToolStep,
	toolImageCacheKey
} from '$lib/workspace/toolImage';
import type { ToolStep } from '$lib/workspace/types';

const mockApi = vi.hoisted(() => ({
	fetchFsRawBlob: vi.fn<
		(
			machine: string,
			path: string,
			opts?: { worktree?: string; ifNoneMatch?: string; signal?: AbortSignal }
		) => Promise<FsRawBlobFetchResult>
	>(),
	cancelTurn: vi.fn(async () => {})
}));

const mockStore = vi.hoisted(() => ({
	activeMachineSlug: 'kanali',
	activeWorktreePath: '/home/dev/kanali',
	alwaysExpandThinking: false,
	ports: [],
	threads: [],
	openFile: vi.fn(),
	openPortPreview: vi.fn(),
	openSideThread: vi.fn(),
	selectThread: vi.fn(async () => {})
}));

const mockDiagrams = vi.hoisted(() => ({
	openMarkdownImageLightbox: vi.fn()
}));

vi.mock('$lib/workspace/api', () => mockApi);
vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: mockStore
}));
vi.mock('$lib/workspace/diagrams', () => mockDiagrams);
vi.mock('svelte-sonner', () => ({
	toast: {
		success: vi.fn(),
		error: vi.fn()
	}
}));

import WorkLogFold from './WorkLogFold.svelte';

function makePngBlob(seed = 1): Blob {
	return new Blob([new Uint8Array([137, 80, 78, 71, seed])], { type: 'image/png' });
}

async function flushMicrotasks(rounds = 4): Promise<void> {
	for (let i = 0; i < rounds; i++) {
		await Promise.resolve();
		flushSync();
	}
}

function mountFold(props: { steps: ToolStep[]; machine?: string; worktree?: string }) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(WorkLogFold, {
		target,
		props
	});
	flushSync();
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

describe('toolImage helpers', () => {
	it('recognizes binary image read placeholders and extracts MIME types', () => {
		expect(isBinaryImageReadOutput('Showing binary file of type image/png')).toBe(true);
		expect(extractBinaryImageMime('Showing binary file of type image/png')).toBe('image/png');
		expect(extractBinaryImageMime('Showing binary file of type image/webp\n')).toBe('image/webp');
		expect(extractBinaryImageMime('Showing binary file of type image/svg+xml')).toBe(
			'image/svg+xml'
		);
		expect(isBinaryImageReadOutput('Showing binary file of type application/pdf')).toBe(false);
		expect(
			isBinaryImageReadOutput('Showing binary file of type image/png\nconst realCode = true;')
		).toBe(false);
	});

	it('classifies image tool steps accurately while preserving SVG source reads and errors', () => {
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: 'docs/shot.png',
				output: 'Showing binary file of type image/png',
				status: 'ok'
			})
		).toBe(true);
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: '/tmp/claude-shot.jpg',
				output: '',
				status: 'ok'
			})
		).toBe(true);
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: '/tmp/extensionless-image',
				output: 'Showing binary file of type image/png',
				status: 'ok'
			})
		).toBe(true);
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: 'icon.svg',
				output: '<svg viewBox="0 0 16 16"></svg>',
				status: 'ok'
			})
		).toBe(false);
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: 'icon.svg',
				output: 'Showing binary file of type image/svg+xml',
				status: 'ok'
			})
		).toBe(true);
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: 'icon.svg',
				output: '',
				status: 'ok'
			})
		).toBe(true);
		expect(
			isImageToolStep({
				kind: 'read',
				file_path: 'docs/missing.png',
				output: 'No such file',
				status: 'error'
			})
		).toBe(false);
		expect(
			isImageToolStep({
				kind: 'other',
				file_path: '/tmp/screen.png',
				output: 'Showing binary file of type image/png',
				status: 'ok'
			})
		).toBe(true);
	});

	it('scopes relative cache keys to worktree while sharing absolute keys', () => {
		expect(toolImageCacheKey('kanali', '/tmp/shot.png', '/home/dev/wt-a')).toBe(
			'kanali:raw:/tmp/shot.png'
		);
		expect(toolImageCacheKey('kanali', '~/shot.png', '/home/dev/wt-a')).toBe(
			'kanali:raw:~/shot.png'
		);
		expect(toolImageCacheKey('kanali', 'docs/shot.png', '/home/dev/wt-a')).toBe(
			'kanali:raw:/home/dev/wt-a::docs/shot.png'
		);
		expect(toolImageCacheKey('kanali', 'docs/shot.png', '/home/dev/wt-b')).toBe(
			'kanali:raw:/home/dev/wt-b::docs/shot.png'
		);
	});
});

describe('WorkLogFold inline image preview', () => {
	let blobSeq = 0;
	let clipboardWriteText: ReturnType<typeof vi.fn>;
	let mounted: Array<{ unmount: () => void }> = [];

	beforeEach(() => {
		blobSeq = 0;
		fsBlobCache.clear();
		vi.clearAllMocks();
		mockStore.activeMachineSlug = 'kanali';
		mockStore.activeWorktreePath = '/home/dev/kanali';
		vi.spyOn(URL, 'createObjectURL').mockImplementation(() => `blob:test-img-${++blobSeq}`);
		vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
		clipboardWriteText = vi.fn(async () => {});
		Object.defineProperty(navigator, 'clipboard', {
			value: { writeText: clipboardWriteText },
			configurable: true
		});
	});

	afterEach(() => {
		for (const m of mounted) m.unmount();
		mounted = [];
		fsBlobCache.clear();
		vi.restoreAllMocks();
	});

	it('renders the actual image instead of "Showing binary file of type image/png" and opens lightbox on click', async () => {
		mockApi.fetchFsRawBlob.mockResolvedValue({
			blob: makePngBlob(1),
			contentType: 'image/png',
			etag: '"raw-1"'
		});

		const step: ToolStep = {
			id: 'step-img-1',
			kind: 'read',
			label: 'Read docs/hero.png',
			file_path: 'docs/hero.png',
			output: 'Showing binary file of type image/png',
			status: 'ok',
			duration_ms: 42
		};

		const view = mountFold({
			steps: [step],
			machine: 'kanali',
			worktree: '/home/dev/kanali-wt'
		});
		mounted.push(view);

		// Does not fetch while collapsed.
		expect(mockApi.fetchFsRawBlob).not.toHaveBeenCalled();

		// Expand the standalone read step.
		const trigger = view.target.querySelector<HTMLButtonElement>('.step-trigger')!;
		trigger.click();
		flushSync();
		await flushMicrotasks();

		expect(mockApi.fetchFsRawBlob).toHaveBeenCalledTimes(1);
		expect(mockApi.fetchFsRawBlob).toHaveBeenCalledWith(
			'kanali',
			'docs/hero.png',
			expect.objectContaining({ worktree: '/home/dev/kanali-wt' })
		);

		// Never shows the raw binary placeholder or numbered code gutter.
		expect(view.target.textContent).not.toContain('Showing binary file of type image/png');
		expect(view.target.querySelector('.read-card')).toBeNull();

		const img = view.target.querySelector<HTMLImageElement>(
			'[data-testid="tool-read-image"] img'
		);
		expect(img).not.toBeNull();
		expect(img?.getAttribute('src')).toBe('blob:test-img-1');
		expect(img?.getAttribute('alt')).toBe('hero.png');

		// Clicking the image opens the shared lightbox.
		const imgBtn = view.target.querySelector<HTMLButtonElement>(
			'[data-testid="tool-read-image"]'
		)!;
		imgBtn.click();
		expect(mockDiagrams.openMarkdownImageLightbox).toHaveBeenCalledWith(
			[
				expect.objectContaining({
					name: 'hero.png',
					path: 'docs/hero.png',
					mime: 'image/png',
					is_image: true,
					preview_url: 'blob:test-img-1'
				})
			],
			0
		);

		// Copy button copies the file path, not "Showing binary file of type image/png".
		const copyBtn = view.target.querySelector<HTMLButtonElement>('.l2-copy')!;
		copyBtn.click();
		expect(clipboardWriteText).toHaveBeenCalledWith('docs/hero.png');

		// Path button opens the image in the FileInspector with the thread worktree.
		const pathBtn = view.target.querySelector<HTMLButtonElement>('.l2-path--link')!;
		pathBtn.click();
		expect(mockStore.openFile).toHaveBeenCalledWith('docs/hero.png', {
			startLine: undefined,
			endLine: undefined,
			worktree: '/home/dev/kanali-wt'
		});
	});

	it('renders Claude image reads with empty output and omits worktree for absolute paths', async () => {
		mockApi.fetchFsRawBlob.mockResolvedValue({
			blob: makePngBlob(2),
			contentType: 'image/png',
			etag: '"raw-2"'
		});

		const step: ToolStep = {
			id: 'step-claude-img',
			kind: 'read',
			label: 'Read /tmp/screenshot.png',
			file_path: '/tmp/screenshot.png',
			output: '',
			status: 'ok'
		};

		const view = mountFold({
			steps: [step],
			machine: 'kanali',
			worktree: '/home/dev/kanali-wt'
		});
		mounted.push(view);

		view.target.querySelector<HTMLButtonElement>('.step-trigger')!.click();
		flushSync();
		await flushMicrotasks();

		expect(mockApi.fetchFsRawBlob).toHaveBeenCalledTimes(1);
		const callOpts = mockApi.fetchFsRawBlob.mock.calls[0][2];
		expect(callOpts?.worktree).toBeUndefined();
		expect(
			view.target.querySelector<HTMLImageElement>('[data-testid="tool-read-image"] img')?.src
		).toBe('blob:test-img-1');
	});

	it('shows a quiet unavailable fallback instead of raw binary text when the image cannot be fetched or is not an image', async () => {
		mockApi.fetchFsRawBlob.mockRejectedValueOnce(new Error('Not found'));

		const step: ToolStep = {
			id: 'step-missing-img',
			kind: 'read',
			label: 'Read /tmp/deleted.png',
			file_path: '/tmp/deleted.png',
			output: 'Showing binary file of type image/png',
			status: 'ok'
		};

		const view = mountFold({ steps: [step], machine: 'kanali' });
		mounted.push(view);

		view.target.querySelector<HTMLButtonElement>('.step-trigger')!.click();
		flushSync();
		await flushMicrotasks();

		expect(view.target.textContent).not.toContain('Showing binary file of type image/png');
		const fallback = view.target.querySelector('[data-testid="tool-read-image-fallback"]');
		expect(fallback).not.toBeNull();
		expect(fallback?.textContent).toContain('Image unavailable');
	});

	it('refuses non-image MIME responses for image tool steps', async () => {
		mockApi.fetchFsRawBlob.mockResolvedValueOnce({
			blob: new Blob(['<html>bad</html>'], { type: 'text/html' }),
			contentType: 'text/html',
			etag: '"raw-html"'
		});

		const step: ToolStep = {
			id: 'step-fake-png',
			kind: 'read',
			label: 'Read /tmp/fake.png',
			file_path: '/tmp/fake.png',
			output: 'Showing binary file of type image/png',
			status: 'ok'
		};

		const view = mountFold({ steps: [step], machine: 'kanali' });
		mounted.push(view);

		view.target.querySelector<HTMLButtonElement>('.step-trigger')!.click();
		flushSync();
		await flushMicrotasks();

		expect(view.target.querySelector('[data-testid="tool-read-image"]')).toBeNull();
		expect(view.target.querySelector('[data-testid="tool-read-image-fallback"]')).not.toBeNull();
	});

	it('keeps rendering SVG source code lines when an agent read SVG XML text', () => {
		const step: ToolStep = {
			id: 'step-svg-src',
			kind: 'read',
			label: 'Read logo.svg',
			file_path: 'logo.svg',
			output: '<svg viewBox="0 0 16 16"><circle cx="8" cy="8" r="6" /></svg>',
			status: 'ok'
		};

		const view = mountFold({ steps: [step], machine: 'kanali' });
		mounted.push(view);

		view.target.querySelector<HTMLButtonElement>('.step-trigger')!.click();
		flushSync();

		expect(mockApi.fetchFsRawBlob).not.toHaveBeenCalled();
		expect(view.target.querySelector('.read-card')).not.toBeNull();
		expect(view.target.querySelector('[data-testid="tool-read-image"]')).toBeNull();
	});

	it('revalidates stale cached tool images via If-None-Match when fsBlobCache marks them stale', async () => {
		mockApi.fetchFsRawBlob
			.mockResolvedValueOnce({
				blob: makePngBlob(1),
				contentType: 'image/png',
				etag: '"raw-v1"'
			})
			.mockResolvedValueOnce({
				blob: makePngBlob(2),
				contentType: 'image/png',
				etag: '"raw-v2"'
			});

		const step: ToolStep = {
			id: 'step-stale-img',
			kind: 'read',
			label: 'Read /tmp/live.png',
			file_path: '/tmp/live.png',
			output: 'Showing binary file of type image/png',
			status: 'ok'
		};

		const view = mountFold({ steps: [step], machine: 'kanali' });
		mounted.push(view);

		view.target.querySelector<HTMLButtonElement>('.step-trigger')!.click();
		flushSync();
		await flushMicrotasks();

		const img = view.target.querySelector<HTMLImageElement>(
			'[data-testid="tool-read-image"] img'
		)!;
		expect(img.getAttribute('src')).toBe('blob:test-img-1');

		fsBlobCache.markStale('kanali:');
		flushSync();
		await flushMicrotasks();

		expect(mockApi.fetchFsRawBlob).toHaveBeenCalledTimes(2);
		expect(mockApi.fetchFsRawBlob.mock.calls[1][2]?.ifNoneMatch).toBe('"raw-v1"');
		expect(
			view.target
				.querySelector<HTMLImageElement>('[data-testid="tool-read-image"] img')
				?.getAttribute('src')
		).toBe('blob:test-img-2');
	});
});
