import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AgentOption, Goal, ThreadSummary } from '$lib/workspace/types';
import * as api from '$lib/workspace/api';

vi.mock('$env/dynamic/public', () => ({
	env: {}
}));

vi.mock('$app/paths', () => ({
	resolve: (p: string) => p
}));

import GoalPanel from './GoalPanel.svelte';

const NOW = Date.parse('2026-12-24T15:00:00Z');

const testAgents: AgentOption[] = [
	{ kind: 'agy', label: 'Antigravity', installed: true, default_model: 'gemini-4-neon-high', models: [] },
	{ kind: 'pi', label: 'pi', installed: true, default_model: 'deepseek/deepseek-flash', models: [] }
];

const leadThread = {
	id: 'lead-1',
	machine: 'kanali',
	title: 'Ledger App Audit & Fix',
	agent: 'antigravity',
	model: 'gemini',
	status: 'idle',
	settled: false,
	updated_at: '2026-12-24T14:58:00Z'
} as unknown as ThreadSummary;

const workerThread = {
	id: 'worker-1',
	machine: 'kanali',
	title: 'Backend fixes',
	agent: 'antigravity',
	model: 'gemini',
	status: 'idle',
	settled: false,
	updated_at: '2026-12-24T14:50:00Z'
} as unknown as ThreadSummary;

const finishedGoal: Goal = {
	lead_thread_id: 'lead-1',
	machine: 'kanali',
	name: 'Ledger App Audit & Fix',
	text: 'Audit ledger-app for real bugs and UI/API rough edges and fix them with 2 workers.',
	now: 'Audited and fixed backend precision and frontend XSS, merged cleanly, and started live server.',
	now_at: '2026-12-24T14:58:00Z',
	finished_at: '2026-12-24T14:58:00Z',
	tested: '23 backend and frontend tests pass.',
	left_out: 'OAuth SSO deferred.',
	links: [
		{ label: 'Ledger App', url: 'http://localhost:5850' },
		{ label: 'Health API', url: 'http://localhost:5850/api/health' }
	],
	steps: [
		{
			id: 's1',
			title: 'Fix backend precision and CSV export',
			state: 'done',
			thread_id: 'worker-1',
			proof: '270055a',
			note: 'Fixed cent rounding and CSV escaping.',
			changed_at: '2026-12-24T14:40:00Z'
		},
		{
			id: 's2',
			title: 'Start live app server on port 5850',
			state: 'done',
			proof: 'http://localhost:5850',
			note: 'Started server on port 5850.',
			changed_at: '2026-12-24T14:55:00Z'
		}
	],
	decisions: [
		{
			id: 'd1',
			what: 'Split fixes into two non-overlapping worktrees.',
			why: 'Avoid merge conflicts between backend and frontend workers.',
			at: '2026-12-24T14:20:00Z'
		}
	],
	thread_ids: ['lead-1', 'worker-1'],
	created_at: '2026-12-24T14:00:00Z',
	updated_at: '2026-12-24T14:58:00Z',
	revision: 4
};

describe('GoalPanel (Direction 3 — Focus-First Outcome Canvas)', () => {
	let app: ReturnType<typeof mount> | undefined;
	afterEach(() => {
		if (app) void unmount(app);
		app = undefined;
		document.body.innerHTML = '';
		vi.restoreAllMocks();
	});

	it('renders 24px hero title, hides raw prompt behind Prompt toggle, avoids 2/2 count on finished goal, and preserves link dropdown + completion notes testids', () => {
		const onSetWordsOpen = vi.fn();
		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: finishedGoal,
				threads: [leadThread, workerThread],
				approvals: [],
				nowMs: NOW,
				onSetWordsOpen,
				onPause: async () => {},
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue: async () => {},
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn(),
				onOpenChanges: vi.fn()
			}
		});
		flushSync();

		// Hero title + outcome summary present, raw prompt hidden by default.
		expect(document.querySelector('[data-testid="goal-hero-title"]')?.textContent).toBe(
			'Ledger App Audit & Fix'
		);
		expect(document.querySelector('[data-testid="goal-now"]')?.textContent).toContain(
			'Audited and fixed backend precision'
		);
		expect(document.querySelector('[data-testid="goal-text"]')).toBeNull();

		// No redundant "2/2" progress badge anywhere on a finished goal.
		expect(document.body.textContent).not.toContain('2/2');

		// Prompt toggle triggers onSetWordsOpen.
		const promptToggle = document.querySelector<HTMLButtonElement>('[data-testid="goal-prompt-toggle"]')!;
		promptToggle.click();
		expect(onSetWordsOpen).toHaveBeenCalledWith(true);

		// Unified primary link split dropdown opens and renders menu items.
		expect(document.querySelector('[data-testid="goal-link-split"]')).not.toBeNull();
		const dropdownToggle = document.querySelector<HTMLButtonElement>(
			'[data-testid="goal-link-dropdown-toggle"]'
		)!;
		dropdownToggle.click();
		flushSync();
		expect(document.querySelector('[data-testid="goal-link-dropdown-menu"]')).not.toBeNull();

		// Completion notes start collapsed and expand cleanly on demand.
		expect(document.querySelector('[data-testid="goal-completion-notes"]')).toBeNull();
		document.querySelector<HTMLButtonElement>('[data-testid="goal-completion-notes-toggle"]')!.click();
		flushSync();
		expect(document.querySelector('[data-testid="goal-completion-notes"]')?.textContent).toContain(
			'23 backend and frontend tests pass.'
		);
	});

	it('switches Context, Prompt, and Completion notes mutually exclusively without stacking boxes', () => {
		const onSetWordsOpen = vi.fn();
		const goalWithContext: Goal = {
			...finishedGoal,
			context: {
				instructions: 'Run npm test before reporting done.',
				skills: ['user-facing-craft', 'stop-slop'],
				files: ['server.js']
			},
			workers: {
				mode: 'pool',
				pool: [
					{ agent: 'agy', family: 'gemini', label: 'Gemini (Antigravity)' },
					{ agent: 'agy', family: 'claude', label: 'Claude (Antigravity)' },
					{ agent: 'pi', label: 'pi' }
				]
			}
		};

		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: goalWithContext,
				threads: [leadThread, workerThread],
				approvals: [],
				agents: testAgents,
				nowMs: NOW,
				onSetWordsOpen,
				onPause: async () => {},
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue: async () => {},
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn(),
				onOpenChanges: vi.fn(),
				onEditGoal: vi.fn(),
				onOpenFile: vi.fn()
			}
		});
		flushSync();

		const contextBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-context-toggle"]')!;
		const promptBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-prompt-toggle"]')!;
		const notesBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-completion-notes-toggle"]')!;

		// Open Context -> only Context card is mounted.
		contextBtn.click();
		flushSync();
		expect(document.querySelector('[data-testid="goal-context-card"]')).not.toBeNull();
		expect(document.querySelector('[data-testid="goal-text"]')).toBeNull();
		expect(document.querySelector('[data-testid="goal-completion-notes"]')).toBeNull();
		expect(contextBtn.getAttribute('aria-expanded')).toBe('true');

		// Real AgentBrandIcon marks render on workers (Gemini, Claude, Pi).
		const workerSvgs = document.querySelectorAll('[data-testid="goal-context-worker"] svg.agent-brand-icon');
		expect(workerSvgs).toHaveLength(3);
		expect(workerSvgs[0].classList.contains('is-gemini')).toBe(true);
		expect(workerSvgs[1].classList.contains('is-claude')).toBe(true);

		// Switch to Prompt -> Context closes, Prompt opens, onSetWordsOpen(true) fires.
		promptBtn.click();
		flushSync();
		expect(onSetWordsOpen).toHaveBeenLastCalledWith(true);
		expect(document.querySelector('[data-testid="goal-context-card"]')).toBeNull();
		expect(document.querySelector('[data-testid="goal-text"]')).not.toBeNull();
		expect(document.querySelector('[data-testid="goal-completion-notes"]')).toBeNull();

		// Switch to Completion notes -> Prompt closes (onSetWordsOpen(false)), Notes opens.
		notesBtn.click();
		flushSync();
		expect(onSetWordsOpen).toHaveBeenLastCalledWith(false);
		expect(document.querySelector('[data-testid="goal-context-card"]')).toBeNull();
		expect(document.querySelector('[data-testid="goal-text"]')).toBeNull();
		expect(document.querySelector('[data-testid="goal-completion-notes"]')).not.toBeNull();

		// Clicking active Completion notes closes it cleanly.
		notesBtn.click();
		flushSync();
		expect(document.querySelector('[data-testid="goal-completion-notes"]')).toBeNull();
		expect(notesBtn.getAttribute('aria-expanded')).toBe('false');
	});

	it('opens AttachmentLightbox on image click and opens/downloads non-image files on click', async () => {
		const onOpenFile = vi.fn();
		const onEditGoal = vi.fn();
		const downloadSpy = vi.spyOn(api, 'downloadHostedAttachment').mockResolvedValue();
		const needsHydrationSpy = vi.spyOn(api, 'needsAttachmentHydration').mockReturnValue(false);

		const goalWithMedia: Goal = {
			...finishedGoal,
			context: {
				attachments: [
					{
						id: 'img-1',
						name: 'kpi-wireframe.png',
						kind: 'image',
						is_image: true,
						mime: 'image/png',
						width: 480,
						height: 280,
						size_bytes: 2048,
						preview_url: 'data:image/png;base64,iVBORw0KGgo='
					},
					{
						id: 'doc-1',
						name: 'spec.md',
						kind: 'file',
						path: 'docs/spec.md',
						mime: 'text/markdown',
						size_bytes: 1536
					},
					{
						id: 'pdf-1',
						name: 'report.pdf',
						kind: 'file',
						url: '/api/v1/attachments/report.pdf',
						mime: 'application/pdf',
						size_bytes: 4096
					}
				]
			}
		};

		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: goalWithMedia,
				threads: [leadThread, workerThread],
				approvals: [],
				agents: testAgents,
				nowMs: NOW,
				onPause: async () => {},
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue: async () => {},
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn(),
				onEditGoal,
				onOpenFile
			}
		});
		flushSync();

		document.querySelector<HTMLButtonElement>('[data-testid="goal-context-toggle"]')!.click();
		flushSync();

		// Edit ghost button fires onEditGoal.
		document.querySelector<HTMLButtonElement>('[data-testid="goal-context-edit"]')!.click();
		expect(onEditGoal).toHaveBeenCalledTimes(1);

		// Image preview card renders thumbnail + metadata and opens AttachmentLightbox on click.
		const imgCard = document.querySelector<HTMLButtonElement>('[data-testid="goal-context-image"]')!;
		expect(imgCard.textContent).toContain('kpi-wireframe.png');
		expect(imgCard.textContent).toContain('480×280 · 2 KB');
		expect(imgCard.querySelector('img')?.getAttribute('src')).toBe('data:image/png;base64,iVBORw0KGgo=');

		imgCard.click();
		flushSync();
		const dialog = document.querySelector('[role="dialog"][aria-label="kpi-wireframe.png"]');
		expect(dialog).not.toBeNull();

		// Close lightbox via Close button.
		dialog!.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click();
		flushSync();
		expect(document.querySelector('[role="dialog"][aria-label="kpi-wireframe.png"]')).toBeNull();

		// Non-image attachment with path opens via onOpenFile.
		const fileTiles = document.querySelectorAll<HTMLElement>('[data-testid="goal-context-file"]');
		expect(fileTiles).toHaveLength(2);
		fileTiles[0].click();
		expect(onOpenFile).toHaveBeenCalledWith('docs/spec.md');

		// Non-image attachment without path (hosted URL) calls downloadHostedAttachment when hosted.
		needsHydrationSpy.mockReturnValue(true);
		fileTiles[1].click();
		expect(downloadSpy).toHaveBeenCalledWith(
			'kanali',
			expect.objectContaining({ id: 'pdf-1', name: 'report.pdf' })
		);
	});

	it('lazily hydrates hosted image attachments when Context opens', async () => {
		vi.spyOn(api, 'needsAttachmentHydration').mockReturnValue(true);
		const hydrateSpy = vi.spyOn(api, 'hydrateHostedAttachment').mockResolvedValue({
			id: 'img-hosted',
			name: 'wireframe.png',
			kind: 'image',
			is_image: true,
			mime: 'image/png',
			url: '/api/v1/attachments/wireframe.png',
			preview_url: 'blob:http://localhost/hydrated-wireframe'
		});

		const goalHosted: Goal = {
			...finishedGoal,
			context: {
				attachments: [
					{
						id: 'img-hosted',
						name: 'wireframe.png',
						kind: 'image',
						is_image: true,
						mime: 'image/png',
						url: '/api/v1/attachments/wireframe.png'
					}
				]
			}
		};

		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: goalHosted,
				threads: [leadThread, workerThread],
				approvals: [],
				agents: testAgents,
				nowMs: NOW,
				onPause: async () => {},
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue: async () => {},
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn()
			}
		});
		flushSync();

		// Not hydrated while Context is collapsed.
		expect(hydrateSpy).not.toHaveBeenCalled();

		// Opening Context triggers lazy hydration and updates thumbnail src.
		document.querySelector<HTMLButtonElement>('[data-testid="goal-context-toggle"]')!.click();
		flushSync();
		await Promise.resolve();
		flushSync();

		expect(hydrateSpy).toHaveBeenCalledWith(
			'kanali',
			expect.objectContaining({ id: 'img-hosted', name: 'wireframe.png' })
		);
		expect(document.querySelector('[data-testid="goal-context-image"] img')?.getAttribute('src')).toBe(
			'blob:http://localhost/hydrated-wireframe'
		);
	});

	it('keeps running goals calm: omits 4/8 counts, running-agent chip strip, and duplicate top-bar spinner', () => {
		const activeLead = {
			...leadThread,
			status: 'working',
			model: 'gemini-4-neon-high'
		} as unknown as ThreadSummary;
		const workerA = {
			...workerThread,
			id: 'worker-a',
			title: 'Backend worker',
			status: 'working',
			model: 'gemini-4-neon-high'
		} as unknown as ThreadSummary;
		const workerB = {
			...workerThread,
			id: 'worker-b',
			title: 'Frontend worker',
			status: 'working',
			agent: 'pi',
			model: 'deepseek/deepseek-flash'
		} as unknown as ThreadSummary;

		const runningGoal: Goal = {
			...finishedGoal,
			finished_at: undefined,
			tested: undefined,
			left_out: undefined,
			now: 'Building the billing ledger endpoints and UI in parallel.',
			steps: [
				{ id: 's1', title: 'Audit schema', state: 'done', proof: '270055a', changed_at: '2026-12-24T14:20:00Z' },
				{ id: 's2', title: 'Fix API precision', state: 'done', proof: '4c1e9a7', changed_at: '2026-12-24T14:30:00Z' },
				{ id: 's3', title: 'Build CSV export', state: 'done', proof: '7d46a44', changed_at: '2026-12-24T14:35:00Z' },
				{ id: 's4', title: 'Harden auth middleware', state: 'done', proof: '8e12b0c', changed_at: '2026-12-24T14:40:00Z' },
				{ id: 's5', title: 'Update billing routes', state: 'doing', thread_id: 'worker-a', note: 'Wiring webhooks.', changed_at: '2026-12-24T14:55:00Z' },
				{ id: 's6', title: 'Polish invoice drawer', state: 'doing', thread_id: 'worker-b', changed_at: '2026-12-24T14:56:00Z' },
				{ id: 's7', title: 'Run end-to-end suite', state: 'todo', changed_at: '2026-12-24T14:57:00Z' },
				{ id: 's8', title: 'Deploy preview build', state: 'todo', changed_at: '2026-12-24T14:58:00Z' }
			],
			thread_ids: ['lead-1', 'worker-a', 'worker-b']
		};

		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: runningGoal,
				threads: [activeLead, workerA, workerB],
				approvals: [],
				agents: testAgents,
				nowMs: NOW,
				onPause: async () => {},
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue: async () => {},
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn(),
				onOpenChanges: vi.fn()
			}
		});
		flushSync();

		// No redundant 4/8 fraction anywhere on the page.
		expect(document.body.textContent).not.toContain('4/8');
		// No redundant Active running-workers chip strip.
		expect(document.querySelector('[data-testid="goal-workers"]')).toBeNull();
		// Top bar avoids duplicating the spinner while active steps already show live marks.
		const stateEl = document.querySelector('[data-testid="goal-state"]')!;
		expect(stateEl.textContent?.trim()).toBe('3 threads working');
		expect(stateEl.querySelector('.sm')).toBeNull();
		// Step using the same model as the lead omits a redundant model tag; a different worker model shows quietly.
		const modelTags = [...document.querySelectorAll('[data-testid="goal-step-model"]')];
		expect(modelTags).toHaveLength(1);
		expect(modelTags[0].textContent?.trim()).toBe('DeepSeek Flash');
	});

	it('renders mutually-exclusive lifecycle controls (never Wake + Pause together), guardrails, and checks (I-2768)', () => {
		const onPause = vi.fn(async () => {});
		const onStopAll = vi.fn(async () => {});
		const onContinue = vi.fn(async () => ({ goal: finishedGoal, status: 'woken' as const }));
		const onUpdatePolicy = vi.fn(async () => {});
		const onRunCheck = vi.fn(async () => {});

		// 1. Stalled goal -> ONLY Wake lead, NEVER Pause alongside it.
		const stalledGoal: Goal = {
			...finishedGoal,
			finished_at: undefined,
			steps: [{ id: 's1', title: 'Finish migration', state: 'doing', changed_at: '2026-12-24T14:55:00Z' }],
			policy: { block_browser_bridge: true, worktrees_only: true },
			checks: [
				{
					id: 'chk-1',
					name: 'Unit tests',
					command: 'go test ./...',
					status: 'pass',
					exit_code: 0,
					duration_ms: 820,
					summary: '42 passed',
					ran_at: '2026-12-24T14:56:00Z'
				},
				{
					id: 'chk-2',
					name: 'Lint',
					command: 'golangci-lint run',
					status: 'fail',
					exit_code: 2,
					duration_ms: 340,
					summary: 'unused var foo',
					ran_at: '2026-12-24T14:56:30Z'
				}
			],
			runtime: {
				phase: 'needs_attention',
				attention_reason: 'stalled',
				working_count: 0,
				waiting_count: 0,
				failed_count: 0,
				held_count: 0,
				queued_count: 0,
				blocked_count: 0,
				draining_count: 0,
				lead_open: true,
				leases: [],
				state_rev: 2
			}
		};

		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: stalledGoal,
				threads: [leadThread],
				approvals: [],
				agents: testAgents,
				nowMs: NOW,
				onPause,
				onStopAll,
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue,
				onUpdatePolicy,
				onRunCheck,
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn()
			}
		});
		flushSync();

		const wakeBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-continue"]');
		expect(wakeBtn?.textContent?.trim()).toBe('Wake lead');
		expect(document.querySelector('[data-testid="goal-pause"]')).toBeNull();
		expect(document.querySelector('[data-testid="goal-stop-all"]')).toBeNull();

		// Checks section renders both pass and fail checks + Re-run button.
		const checkRows = document.querySelectorAll('[data-testid="goal-check-row"]');
		expect(checkRows).toHaveLength(2);
		document.querySelector<HTMLButtonElement>('[data-testid="goal-check-rerun"]')!.click();
		expect(onRunCheck).toHaveBeenCalledTimes(1);

		// Guardrails live inside Context disclosure and toggle via onUpdatePolicy.
		document.querySelector<HTMLButtonElement>('[data-testid="goal-context-toggle"]')!.click();
		flushSync();
		const pushToggle = document.querySelector<HTMLButtonElement>('[data-testid="goal-policy-push"]')!;
		pushToggle.click();
		expect(onUpdatePolicy).toHaveBeenCalledWith({
			block_browser_bridge: true,
			worktrees_only: true,
			block_git_push: true
		});

		// 2. Running goal -> split Pause + Stop all now menu, NO Wake lead.
		unmount(app);
		const runningGoal: Goal = {
			...stalledGoal,
			runtime: {
				...stalledGoal.runtime!,
				phase: 'running',
				attention_reason: undefined,
				working_count: 1,
				leases: [{ thread_id: 'worker-1', title: 'Worker', kind: 'execution' }],
				state_rev: 3
			}
		};
		app = mount(GoalPanel, {
			target: document.body,
			props: {
				goal: runningGoal,
				threads: [leadThread],
				approvals: [],
				agents: testAgents,
				nowMs: NOW,
				onPause,
				onStopAll,
				onResume: async () => {},
				onMarkAllDone: vi.fn(),
				onContinue,
				onReserve: async () => {},
				onOpenThread: vi.fn(),
				onOpenProof: vi.fn()
			}
		});
		flushSync();

		expect(document.querySelector('[data-testid="goal-continue"]')).toBeNull();
		expect(document.querySelector('[data-testid="goal-pause"]')?.textContent?.trim()).toBe('Pause');
		document.querySelector<HTMLButtonElement>('[data-testid="goal-pause-menu-toggle"]')!.click();
		flushSync();
		document.querySelector<HTMLButtonElement>('[data-testid="goal-stop-all"]')!.click();
		expect(onStopAll).toHaveBeenCalledTimes(1);
	});
});
