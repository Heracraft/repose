import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'test-jwt-token')
}));

import * as api from './api';
import { parseWorkspaceErrorBody } from './hosted';
import { workspaceMode } from './mode.svelte';
import { isThreadDetailEquivalent } from './threadCache';
import type { Project } from '$lib/api/types';
import type { AttachmentRef, ThreadDetail } from './types';

function makeProject(overrides: Partial<Project> = {}): Project {
	return {
		id: '11111111-1111-1111-1111-111111111111',
		slug: 'kanali',
		name: 'kanali',
		state: 'running',
		size: 'small',
		disk_gb: 20,
		region: 'eastus',
		keep_awake: false,
		created_at: '2026-12-01T00:00:00Z',
		updated_at: '2026-12-14T00:00:00Z',
		...overrides
	} as Project;
}

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

function makeThreadDetail(attachments: AttachmentRef[]): ThreadDetail {
	return {
		id: 'thr-1',
		machine: 'kanali',
		title: 'Shot',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'supervised',
		status: 'idle',
		bucket: 'ready',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-14T00:00:00Z',
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'check',
				created_at: '2026-12-14T00:00:00Z',
				steps: [],
				assistant_md: 'ok',
				streaming: false,
				edited_files: [],
				context_tokens: 0,
				output_tokens: 0,
				attachments
			}
		],
		queue: [],
		pending_approvals: []
	};
}

describe('Workspace attachment wire contract and blob preview hydration', () => {
	const origFetch = globalThis.fetch;
	const origCreateObjectURL = URL.createObjectURL;
	const origRevokeObjectURL = URL.revokeObjectURL;

	beforeEach(() => {
		api.clearHostedImagePreviewCacheForTest();
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([makeProject()]);
	});

	afterEach(() => {
		api.clearHostedImagePreviewCacheForTest();
		globalThis.fetch = origFetch;
		URL.createObjectURL = origCreateObjectURL;
		URL.revokeObjectURL = origRevokeObjectURL;
		workspaceMode.registerProjects([]);
		workspaceMode.setModeForTest('local');
		vi.restoreAllMocks();
	});

	it('toWireAttachments strips data/blob preview URLs and client-only fields', () => {
		const bigDataUrl = 'data:image/png;base64,' + 'A'.repeat(400_000);
		const wire = api.toWireAttachments([
			{
				id: 'att-123',
				name: 'screenshot.png',
				kind: 'image',
				path: '/tmp/repose-paste/kanali/att-123.png',
				mime: 'image/png',
				size: 300_000,
				size_bytes: 300_000,
				is_image: true,
				preview_url: bigDataUrl,
				url: bigDataUrl,
				data_url: bigDataUrl
			},
			{
				name: 'synthetic-no-id.png',
				kind: 'image',
				is_image: true,
				preview_url: 'blob:https://repose.run/temp-2',
				url: '/api/v1/machines/kanali/attachments/fallback'
			}
		]);

		expect(wire).toEqual([
			{ id: 'att-123', name: 'screenshot.png' },
			expect.objectContaining({
				name: 'synthetic-no-id.png',
				url: '/api/v1/machines/kanali/attachments/fallback',
				preview_url: '/api/v1/machines/kanali/attachments/fallback'
			})
		]);
		expect(JSON.stringify(wire)).not.toContain('data:image');
		expect(JSON.stringify(wire)).not.toContain('blob:');
		expect(api.toWireAttachments([])).toBeUndefined();
		expect(api.toWireAttachments(undefined)).toBeUndefined();
	});

	it('normalizeAttachment never copies ephemeral data: or blob: preview_url into canonical url', () => {
		const norm = api.normalizeAttachment({
			id: 'att-1',
			name: 'shot.png',
			mime: 'IMAGE/PNG',
			preview_url: 'blob:https://repose.run/abc-123'
		});
		expect(norm.is_image).toBe(true);
		expect(norm.preview_url).toBe('blob:https://repose.run/abc-123');
		expect(norm.url).toBeUndefined();

		const normWithCanonical = api.normalizeAttachment({
			id: 'att-2',
			name: 'shot.png',
			is_image: true,
			url: '/api/v1/machines/kanali/attachments/att-2',
			preview_url: 'data:image/png;base64,AAAA'
		});
		expect(normWithCanonical.url).toBe('/api/v1/machines/kanali/attachments/att-2');
		expect(normWithCanonical.preview_url).toBe('data:image/png;base64,AAAA');
	});

	it('uploadAttachment uses zero-copy blob URL and createThread/sendMessage/rerunTurn send tiny wire payloads', async () => {
		let blobSeq = 0;
		const createdBlobs: string[] = [];
		const revokedBlobs: string[] = [];
		URL.createObjectURL = vi.fn(() => {
			const u = `blob:https://repose.run/obj-${++blobSeq}`;
			createdBlobs.push(u);
			return u;
		});
		URL.revokeObjectURL = vi.fn((u: string) => {
			revokedBlobs.push(u);
		});

		const readAsDataURLSpy = vi.fn();
		const origFileReader = globalThis.FileReader;
		(globalThis as unknown as { FileReader: unknown }).FileReader = class {
			readAsDataURL = readAsDataURLSpy;
		};

		const sentBodies: Record<string, string> = {};
		const serverAtt = {
			id: 'att-big-shot',
			name: 'retina.png',
			kind: 'image' as const,
			mime: 'image/png',
			size: 350_000,
			size_bytes: 350_000,
			is_image: true,
			url: '/api/v1/machines/kanali/attachments/att-big-shot',
			preview_url: '/api/v1/machines/kanali/attachments/att-big-shot'
		};

		globalThis.fetch = vi.fn<typeof fetch>(async (input, init) => {
			const url = String(input);
			if (url.endsWith('/attachments')) {
				return jsonResponse({ attachment: serverAtt });
			}
			if (url.endsWith('/threads')) {
				sentBodies.createThread = String(init?.body ?? '');
				return jsonResponse({ thread: makeThreadDetail([serverAtt]) });
			}
			if (url.includes('/messages?view=delta')) {
				sentBodies.sendMessage = String(init?.body ?? '');
				return jsonResponse({
					summary: { id: 'thr-1', machine: 'kanali', turn_count: 2 },
					turn: { id: 'turn-2', index: 1, prompt: 'follow up', attachments: [serverAtt] },
					queue: []
				});
			}
			if (url.includes('/turns/1/rerun')) {
				sentBodies.rerunTurn = String(init?.body ?? '');
				const detail = makeThreadDetail([serverAtt]);
				detail.turns.push({
					...detail.turns[0],
					id: 'turn-2b',
					index: 1,
					prompt: 'edited'
				});
				return jsonResponse({ thread: detail });
			}
			throw new Error(`unexpected fetch url: ${url}`);
		});

		try {
			// Supply untrusted octet-stream file.type to prove server-verified norm.mime takes precedence.
			const bigPng = new File([new Uint8Array(350_000)], 'retina.png', {
				type: 'application/octet-stream'
			});
			const { attachment } = await api.uploadAttachment('kanali', bigPng);

			expect(attachment.preview_url).toBe('blob:https://repose.run/obj-1');
			expect(attachment.url).toBe('/api/v1/machines/kanali/attachments/att-big-shot');
			expect(readAsDataURLSpy).not.toHaveBeenCalled();
			expect(api.isLiveHostedPreviewUrl(attachment.preview_url)).toBe(true);

			const withGiantData: AttachmentRef = {
				...attachment,
				preview_url: 'data:image/png;base64,' + 'X'.repeat(400_000)
			};

			const created = await api.createThread('kanali', {
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				prompt: 'check',
				attachments: [withGiantData]
			});
			const sent = await api.sendMessage('kanali', 'thr-1', {
				text: 'follow up',
				mode: 'send',
				attachments: [attachment]
			});
			const rerun = await api.rerunTurn('kanali', 'thr-1', 1, {
				text: 'edited',
				attachments: [withGiantData]
			});

			for (const [label, raw] of Object.entries(sentBodies)) {
				expect(raw.length, `${label} payload should stay tiny`).toBeLessThan(512);
				expect(raw, `${label} must not send data: URL`).not.toContain('data:image');
				expect(raw, `${label} must not send blob: URL`).not.toContain('blob:');
				const parsed = JSON.parse(raw) as { attachments?: Array<Record<string, unknown>> };
				expect(parsed.attachments).toEqual([{ id: 'att-big-shot', name: 'retina.png' }]);
			}

			expect(created.thread.turns[0].attachments?.[0].preview_url).toBe(
				'blob:https://repose.run/obj-1'
			);
			expect(sent.compact?.turn?.attachments?.[0].preview_url).toBe(
				'blob:https://repose.run/obj-1'
			);
			expect(rerun.thread.turns[1].attachments?.[0].preview_url).toBe(
				'blob:https://repose.run/obj-1'
			);
			expect(createdBlobs).toHaveLength(1);
			expect(revokedBlobs).toHaveLength(0);
		} finally {
			(globalThis as unknown as { FileReader: typeof FileReader }).FileReader = origFileReader;
		}
	});

	it('deduplicates concurrent hydrateHostedAttachment fetches without revoking live blob URLs', async () => {
		let seq = 0;
		const revoked: string[] = [];
		let attachmentFetches = 0;
		URL.createObjectURL = vi.fn(() => `blob:https://repose.run/dedup-${++seq}`);
		URL.revokeObjectURL = vi.fn((u: string) => {
			revoked.push(u);
		});

		const att: AttachmentRef = {
			id: 'att-shared',
			name: 'shared.png',
			kind: 'image',
			mime: 'image/png',
			is_image: true,
			url: '/api/v1/machines/kanali/attachments/att-shared'
		};

		globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
			const url = String(input);
			if (/\/threads\/thr-1(\?view=light\S*)?$/.test(url)) {
				const detail = makeThreadDetail([att]);
				detail.turns.push({ ...detail.turns[0], id: 'turn-2', index: 1 });
				return jsonResponse({ thread: detail });
			}
			if (url.endsWith('/attachments/att-shared')) {
				attachmentFetches += 1;
				return new Response(new Uint8Array([137, 80, 78, 71]), {
					status: 200,
					headers: { 'Content-Type': 'image/png' }
				});
			}
			throw new Error(`unexpected url: ${url}`);
		});

		const { thread: rawThread } = await api.getThread('kanali', 'thr-1');
		// getThread returns immediately without blocking on attachment downloads.
		expect(attachmentFetches).toBe(0);
		const thread = await api.hydrateHostedThreadDetail('kanali', rawThread);
		expect(attachmentFetches).toBe(1);
		expect(revoked).toHaveLength(0);
		expect(thread.turns[0].attachments?.[0].preview_url).toBe('blob:https://repose.run/dedup-1');
		expect(thread.turns[1].attachments?.[0].preview_url).toBe('blob:https://repose.run/dedup-1');
	});

	it('skips re-downloading >25 MiB images on upload and thread load', async () => {
		let attachmentFetches = 0;
		URL.createObjectURL = vi.fn(() => 'blob:https://repose.run/should-not-run');
		const hugeAtt: AttachmentRef = {
			id: 'att-huge',
			name: 'huge.png',
			kind: 'image',
			mime: 'image/png',
			size: 30 * 1024 * 1024,
			size_bytes: 30 * 1024 * 1024,
			is_image: true,
			url: '/api/v1/machines/kanali/attachments/att-huge'
		};

		globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
			const url = String(input);
			if (/\/threads\/thr-1(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread: makeThreadDetail([hugeAtt]) });
			}
			if (url.endsWith('/attachments/att-huge')) {
				attachmentFetches += 1;
				return new Response(new Uint8Array([137, 80, 78, 71]), {
					status: 200,
					headers: { 'Content-Type': 'image/png' }
				});
			}
			throw new Error(`unexpected url: ${url}`);
		});

		const { thread } = await api.getThread('kanali', 'thr-1');
		expect(attachmentFetches).toBe(0);
		expect(thread.turns[0].attachments?.[0].preview_url).toBe(
			'/api/v1/machines/kanali/attachments/att-huge'
		);
	});

	it('evicts and revokes oldest blob URLs past cache cap and detects preview_url changes in isThreadDetailEquivalent', async () => {
		let seq = 0;
		const revoked: string[] = [];
		URL.createObjectURL = vi.fn(() => `blob:https://repose.run/cache-${++seq}`);
		URL.revokeObjectURL = vi.fn((u: string) => {
			revoked.push(u);
		});

		globalThis.fetch = vi.fn<typeof fetch>(async () => {
			const id = `att-${seq + 1}`;
			return jsonResponse({
				attachment: {
					id,
					name: `${id}.png`,
					kind: 'image',
					mime: 'image/png',
					is_image: true,
					url: `/api/v1/machines/kanali/attachments/${id}`,
					preview_url: `/api/v1/machines/kanali/attachments/${id}`
				}
			});
		});

		for (let i = 0; i < 85; i++) {
			const f = new File([new Uint8Array([137, 80, 78, 71])], `img-${i}.png`, {
				type: 'image/png'
			});
			await api.uploadAttachment('kanali', f);
		}

		expect(seq).toBe(85);
		expect(revoked).toEqual([
			'blob:https://repose.run/cache-1',
			'blob:https://repose.run/cache-2',
			'blob:https://repose.run/cache-3',
			'blob:https://repose.run/cache-4',
			'blob:https://repose.run/cache-5'
		]);
		expect(api.isLiveHostedPreviewUrl('blob:https://repose.run/cache-1')).toBe(false);
		expect(api.isLiveHostedPreviewUrl('blob:https://repose.run/cache-85')).toBe(true);

		const stale = makeThreadDetail([
			{ id: 'att-1', name: 'img-0.png', preview_url: 'blob:https://repose.run/cache-1' }
		]);
		const refreshed = makeThreadDetail([
			{ id: 'att-1', name: 'img-0.png', preview_url: 'blob:https://repose.run/cache-86' }
		]);
		expect(isThreadDetailEquivalent(stale, refreshed)).toBe(false);
		expect(isThreadDetailEquivalent(refreshed, makeThreadDetail(refreshed.turns[0].attachments!))).toBe(
			true
		);
	});

	it('parseWorkspaceErrorBody surfaces HTTP 413 payload_too_large cleanly', () => {
		const parsed = parseWorkspaceErrorBody(413, {
			error: 'request body too large',
			code: 'payload_too_large'
		});
		expect(parsed.code).toBe('payload_too_large');
		expect(parsed.message).toContain('too large');
	});
});
