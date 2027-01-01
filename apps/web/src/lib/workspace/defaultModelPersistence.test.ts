import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'jwt-test-token')
}));

import { workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { AgentOption, MachinePreferences } from './types';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

const SAMPLE_AGENTS: AgentOption[] = [
	{
		kind: 'claude',
		label: 'Claude Code',
		installed: true,
		default_model: 'claude-sonnet-5-5',
		models: [
			{
				id: 'claude-sonnet-5-5',
				label: 'Claude Sonnet 5.5',
				effort_levels: ['low', 'medium', 'high', 'max'],
				default_effort: 'medium'
			},
			{
				id: 'claude-opus-5-5',
				label: 'Claude Opus 5.5',
				effort_levels: ['low', 'medium', 'high', 'max'],
				default_effort: 'high'
			}
		]
	},
	{
		kind: 'agy',
		label: 'Antigravity',
		installed: true,
		default_model: 'gemini-4-neon-high',
		models: [
			{ id: 'gemini-4-neon-low', label: 'Gemini 4 Neon (Low)' },
			{ id: 'gemini-4-neon-medium', label: 'Gemini 4 Neon (Medium)' },
			{ id: 'gemini-4-neon-high', label: 'Gemini 4 Neon (High)' }
		]
	},
	{
		kind: 'codex',
		label: 'Codex',
		installed: true,
		default_model: 'gpt-6.2-sol',
		models: [
			{
				id: 'gpt-6.2-sol',
				label: 'GPT-6.2 Sol',
				effort_levels: ['low', 'medium', 'high'],
				default_effort: 'medium'
			}
		]
	}
];

function mockLocalFetch(opts?: {
	machines?: string[];
	agentsByMachine?: Record<string, AgentOption[]>;
	prefsByMachine?: Record<string, MachinePreferences>;
	onPatchPrefs?: (machine: string, body: Record<string, unknown>) => MachinePreferences;
	delayGetPrefs?: Promise<void>;
}) {
	const machines = opts?.machines ?? ['local-box'];
	const prefsByMachine: Record<string, MachinePreferences> = {
		...(opts?.prefsByMachine ?? {})
	};
	for (const m of machines) {
		if (!prefsByMachine[m]) {
			prefsByMachine[m] = { notify_when_away: false };
		}
	}

	return vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
		const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
		const method = (init?.method ?? 'GET').toUpperCase();

		if (url.endsWith('/api/v1/health')) {
			return jsonResponse({ ok: true, mode: 'local', local_machine: machines[0] });
		}
		if (url.endsWith('/api/v1/machines')) {
			return jsonResponse({
				machines: machines.map((slug, idx) => ({
					slug,
					name: slug,
					state: 'running',
					is_local: idx === 0,
					default_repo: '/home/dev/app',
					active_ports: 0,
					pending_approvals: 0,
					active_threads: 0
				}))
			});
		}
		if (url.endsWith('/api/v1/threads')) {
			return jsonResponse({ threads: [] });
		}

		const machMatch = url.match(/\/api\/v1\/machines\/([^/]+)\/(.+?)(?:\?|$)/);
		if (machMatch) {
			const slug = decodeURIComponent(machMatch[1]);
			const resource = machMatch[2];
			if (resource === 'agents') {
				return jsonResponse({ agents: opts?.agentsByMachine?.[slug] ?? SAMPLE_AGENTS });
			}
			if (resource === 'commands') {
				return jsonResponse({ commands: [] });
			}
			if (resource === 'git') {
				return jsonResponse({ active_worktree: '/home/dev/app', branch: 'main', worktrees: [], files: [] });
			}
			if (resource === 'ports') {
				return jsonResponse({ ports: [] });
			}
			if (resource === 'governance') {
				return jsonResponse({ machine: slug, pending_approvals: [], triggers: [], notify_when_away: false });
			}
			if (resource === 'terminals') {
				return jsonResponse({ windows: [] });
			}
			if (resource === 'preferences') {
				if (method === 'PATCH') {
					const patch = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
					const next = opts?.onPatchPrefs
						? opts.onPatchPrefs(slug, patch)
						: { ...prefsByMachine[slug], ...(patch as Partial<MachinePreferences>) };
					prefsByMachine[slug] = next;
					return jsonResponse(next);
				}
				if (opts?.delayGetPrefs) {
					await opts.delayGetPrefs;
				}
				return jsonResponse(prefsByMachine[slug] ?? { notify_when_away: false });
			}
		}

		return jsonResponse({});
	});
}

describe('WorkspaceStore default model persistence', () => {
	beforeEach(() => {
		localStorage.clear();
		workspaceThreadCache.clear();
		workspaceMode.setModeForTest('local');
	});

	afterEach(() => {
		vi.restoreAllMocks();
	});

	it('persists chosen agent, model, and effort to localStorage and server preferences across reloads', async () => {
		const patches: { machine: string; body: Record<string, unknown> }[] = [];
		const prefsByMachine: Record<string, MachinePreferences> = {
			'local-box': { notify_when_away: false }
		};
		mockLocalFetch({
			prefsByMachine,
			onPatchPrefs: (machine, body) => {
				patches.push({ machine, body });
				const next = { ...prefsByMachine[machine], ...(body as Partial<MachinePreferences>) };
				prefsByMachine[machine] = next;
				return next;
			}
		});

		const store1 = new WorkspaceStore();
		await store1.init();

		store1.setDraftAgentModel('claude', 'claude-opus-5-5', 'max');
		await Promise.resolve();

		expect(store1.draftAgent).toBe('claude');
		expect(store1.draftModel).toBe('claude-opus-5-5');
		expect(store1.activeEffort).toBe('max');
		expect(patches).toHaveLength(1);
		expect(patches[0]).toEqual({
			machine: 'local-box',
			body: {
				default_agent: 'claude',
				default_model: 'claude-opus-5-5',
				default_effort: 'max'
			}
		});
		store1.dispose();

		// Fresh store simulates full page reload: hydrates synchronously before init() and keeps choice after init().
		const store2 = new WorkspaceStore();
		expect(store2.draftAgent).toBe('claude');
		expect(store2.draftModel).toBe('claude-opus-5-5');

		await store2.init();
		expect(store2.draftAgent).toBe('claude');
		expect(store2.draftModel).toBe('claude-opus-5-5');
		expect(store2.activeEffort).toBe('max');
		store2.dispose();
	});

	it('persists variant-grouped model effort changes via setEffort', async () => {
		const patches: Record<string, unknown>[] = [];
		mockLocalFetch({
			onPatchPrefs: (_machine, body) => {
				patches.push(body);
				return { notify_when_away: false, ...(body as Partial<MachinePreferences>) };
			}
		});

		const store1 = new WorkspaceStore();
		await store1.init();

		store1.setDraftAgentModel('agy', 'gemini-4-neon-high');
		await store1.setEffort('medium');

		expect(store1.draftAgent).toBe('agy');
		expect(store1.draftModel).toBe('gemini-4-neon-medium');
		expect(store1.activeEffort).toBe('medium');
		expect(patches[patches.length - 1]).toEqual({
			default_agent: 'agy',
			default_model: 'gemini-4-neon-medium',
			default_effort: 'medium'
		});
		store1.dispose();

		const store2 = new WorkspaceStore();
		await store2.init();
		expect(store2.draftAgent).toBe('agy');
		expect(store2.draftModel).toBe('gemini-4-neon-medium');
		expect(store2.activeEffort).toBe('medium');
		store2.dispose();
	});

	it('hydrates default model from server preferences on a fresh browser with empty localStorage', async () => {
		mockLocalFetch({
			prefsByMachine: {
				'local-box': {
					notify_when_away: false,
					default_agent: 'codex',
					default_model: 'gpt-6.2-sol',
					default_effort: 'high'
				}
			}
		});

		const store = new WorkspaceStore();
		await store.init();

		expect(store.draftAgent).toBe('codex');
		expect(store.draftModel).toBe('gpt-6.2-sol');
		expect(store.activeEffort).toBe('high');
		store.dispose();
	});

	it('keeps localStorage choice when talking to an older daemon that omits default_model in preferences', async () => {
		mockLocalFetch({
			// Older daemon ignores default_* fields on PATCH and returns only notify_when_away.
			onPatchPrefs: () => ({ notify_when_away: false }),
			prefsByMachine: { 'local-box': { notify_when_away: false } }
		});

		const store1 = new WorkspaceStore();
		await store1.init();
		store1.setDraftAgentModel('agy', 'gemini-4-neon-high');
		store1.dispose();

		const store2 = new WorkspaceStore();
		await store2.init();
		expect(store2.draftAgent).toBe('agy');
		expect(store2.draftModel).toBe('gemini-4-neon-high');
		store2.dispose();
	});

	it('never overwrites a newer user selection with a stale in-flight GET /preferences response', async () => {
		let releasePrefs!: () => void;
		const delayGetPrefs = new Promise<void>((resolve) => {
			releasePrefs = resolve;
		});

		mockLocalFetch({
			delayGetPrefs,
			prefsByMachine: {
				'local-box': {
					notify_when_away: true,
					default_agent: 'codex',
					default_model: 'gpt-6.2-sol',
					default_effort: 'low'
				}
			}
		});

		const store = new WorkspaceStore();
		const initPromise = store.init();
		// Wait a tick for init() to start #loadMachineResources and issue GET /preferences.
		await new Promise((r) => setTimeout(r, 10));

		store.setDraftAgentModel('agy', 'gemini-4-neon-high');
		releasePrefs();
		await initPromise;

		expect(store.draftAgent).toBe('agy');
		expect(store.draftModel).toBe('gemini-4-neon-high');
		expect(store.notifyWhenAway).toBe(true);
		store.dispose();
	});

	it('falls back cleanly when a persisted model or agent is not available on a machine', async () => {
		localStorage.setItem(
			'repose.ws.defaultModel',
			JSON.stringify({
				global: { agent: 'agy', model: 'removed-model-id', effort: 'high' },
				byMachine: {
					'local-box': { agent: 'agy', model: 'removed-model-id', effort: 'high' }
				}
			})
		);

		mockLocalFetch({
			agentsByMachine: {
				'local-box': [
					SAMPLE_AGENTS[0], // claude installed
					{ ...SAMPLE_AGENTS[1], installed: false } // agy not installed here
				]
			}
		});

		const store = new WorkspaceStore();
		await store.init();

		expect(store.draftAgent).toBe('claude');
		expect(store.draftModel).toBe('claude-sonnet-5-5');
		store.dispose();
	});

	it('refreshAgents heals a degraded 1-model Antigravity catalog without reloading the page', async () => {
		const degradedAgy: AgentOption = {
			kind: 'agy',
			label: 'Antigravity',
			installed: true,
			degraded: true,
			default_model: 'gemini-4-neon-high',
			models: [{ id: 'gemini-4-neon-high', label: 'gemini-4-neon-high' }]
		};
		const currentAgentsByMachine: Record<string, AgentOption[]> = {
			'local-box': [SAMPLE_AGENTS[0], degradedAgy]
		};
		mockLocalFetch({ agentsByMachine: currentAgentsByMachine });

		const store = new WorkspaceStore();
		await store.init();
		expect(store.agents.find((a) => a.kind === 'agy')?.models).toHaveLength(1);
		expect(store.agents.find((a) => a.kind === 'agy')?.degraded).toBe(true);

		// Backend recovers with full Antigravity model catalog.
		currentAgentsByMachine['local-box'] = [SAMPLE_AGENTS[0], SAMPLE_AGENTS[1]];
		await store.refreshAgents();

		const healed = store.agents.find((a) => a.kind === 'agy');
		expect(healed?.models).toHaveLength(3);
		expect(healed?.degraded).toBeFalsy();
		store.dispose();
	});

	it('uses saved per-agent agent_defaults when falling back to another installed agent', async () => {
		mockLocalFetch({
			agentsByMachine: {
				'local-box': [
					SAMPLE_AGENTS[0], // claude installed (default claude-sonnet-5-5, has claude-opus-5-5)
					{ ...SAMPLE_AGENTS[1], installed: false } // agy unavailable
				]
			},
			prefsByMachine: {
				'local-box': {
					notify_when_away: false,
					default_agent: 'agy',
					default_model: 'gemini-4-neon-high',
					agent_defaults: {
						claude: { model: 'claude-opus-5-5', effort: 'high' },
						agy: { model: 'gemini-4-neon-high', effort: 'high' }
					}
				}
			}
		});

		const store = new WorkspaceStore();
		await store.init();

		expect(store.draftAgent).toBe('claude');
		expect(store.draftModel).toBe('claude-opus-5-5');
		store.dispose();
	});
});
