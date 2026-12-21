import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import { brandMarks } from '$lib/components/illustrations/brandMarks';
import type { AgentOption } from '$lib/workspace/types';

const SAMPLE_AGENTS: AgentOption[] = [
	{
		kind: 'claude',
		label: 'Claude Code',
		installed: true,
		default_model: 'claude-opus-5-5',
		models: [{ id: 'claude-opus-5-5', label: 'Opus 5.5', provider: 'anthropic', section: 'main' }]
	},
	{
		kind: 'codex',
		label: 'Codex',
		installed: true,
		default_model: 'gpt-6.2-sol',
		models: [{ id: 'gpt-6.2-sol', label: 'GPT-6.2-Sol', provider: 'openai', section: 'main' }]
	},
	{
		kind: 'agy',
		label: 'Antigravity',
		installed: true,
		degraded: true,
		default_model: 'gemini-4-neon-high',
		models: [
			{ id: 'gemini-4-neon-high', label: 'Gemini Neon (High)', provider: 'google', section: 'main' },
			{ id: 'gemini-4-neon-low', label: 'Gemini Neon (Low)', provider: 'google', section: 'main' },
			{ id: 'gemini-4-carbon-high', label: 'Gemini Carbon (High)', provider: 'google', section: 'main' }
		]
	},
	{
		kind: 'gemini',
		label: 'Gemini CLI',
		installed: true,
		default_model: 'auto',
		models: [{ id: 'auto', label: 'Auto', provider: 'google', section: 'main' }]
	},
	{
		kind: 'opencode',
		label: 'opencode',
		installed: true,
		default_model: 'openai/gpt-6.2-sol',
		models: [{ id: 'openai/gpt-6.2-sol', label: 'gpt-6.2-sol', provider: 'openai' }]
	},
	{
		kind: 'pi',
		label: 'pi',
		installed: true,
		default_model: 'openai/gpt-6.2-sol',
		models: [{ id: 'openai/gpt-6.2-sol', label: 'gpt-6.2-sol', provider: 'openai' }]
	}
];

const mockStore = vi.hoisted(() => ({
	initialized: true,
	machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true }],
	activeMachineSlug: 'kanali',
	activeMachine: { slug: 'kanali', name: 'kanali', state: 'running', is_local: true },
	agents: [] as AgentOption[],
	slashCommands: [],
	threads: [],
	activeThread: undefined as unknown,
	activeThreadId: undefined as string | undefined,
	draftNewThread: true,
	draftAgent: 'agy' as const,
	draftModel: 'gemini-4-neon-high',
	draftEffort: undefined as unknown,
	activeEffort: undefined as unknown,
	currentModelOption: undefined as unknown,
	composerAttachments: [] as unknown[],
	composerDraft: '',
	composerFocusNonce: 0,
	gitState: undefined as unknown,
	gitBranches: undefined as unknown,
	activeWorktreePath: undefined as string | undefined,
	activeAside: null,
	canReopenLastAside: false,
	freshSessionArmed: false,
	wakingState: null,
	workspaceUnavailable: null,
	restartingMachine: false,
	refreshAgents: vi.fn(async () => {}),
	refreshCommandsForAgent: vi.fn(async () => {}),
	setDraftAgentModel: vi.fn(() => {}),
	setEffort: vi.fn(async () => {}),
	setThreadAgentModel: vi.fn(async () => {}),
	sendMessage: vi.fn(async () => {}),
	isMachineWaking: vi.fn(() => false),
	wakingTierFor: vi.fn(() => undefined)
}));

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: mockStore,
	formatEffortLabel: (lvl: string) => lvl,
	formatModelName: (id: string) => id
}));

vi.mock('svelte-sonner', () => ({
	toast: {
		success: vi.fn(),
		error: vi.fn()
	}
}));

import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
import ComposerBar from './ComposerBar.svelte';

describe('ComposerBar model picker & Antigravity icon', () => {
	let target: HTMLDivElement;

	beforeEach(() => {
		target = document.createElement('div');
		document.body.appendChild(target);
		mockStore.agents = SAMPLE_AGENTS;
		mockStore.refreshAgents.mockClear();
		Object.defineProperty(window, 'matchMedia', {
			writable: true,
			value: vi.fn().mockImplementation((query: string) => ({
				matches: false,
				media: query,
				onchange: null,
				addEventListener: vi.fn(),
				removeEventListener: vi.fn(),
				addListener: vi.fn(),
				removeListener: vi.fn(),
				dispatchEvent: vi.fn()
			}))
		});
	});

	afterEach(() => {
		target.remove();
	});

	it('renders the official Google Antigravity arch mark in AgentBrandIcon', () => {
		const comp = mount(AgentBrandIcon, {
			target,
			props: { kind: 'agy', size: 16 }
		});
		flushSync();
		const path = target.querySelector('svg.is-antigravity path');
		expect(path?.getAttribute('d')).toBe(brandMarks.antigravity.d);
		expect(target.querySelector('svg.is-antigravity circle')).toBeNull();
		unmount(comp);
	});

	it('omits Gemini CLI from composer picker tabs and triggers background refreshAgents on open', () => {
		const comp = mount(ComposerBar, { target });
		flushSync();

		const pickerBtn = target.querySelector<HTMLButtonElement>('button.ctrl-pill--model');
		expect(pickerBtn).not.toBeNull();
		pickerBtn!.click();
		flushSync();

		expect(mockStore.refreshAgents).toHaveBeenCalledTimes(1);

		const tabs = Array.from(target.querySelectorAll<HTMLButtonElement>('.mp-popover .mp-agent-tab'));
		const labels = tabs.map((t) => t.textContent?.trim());
		expect(labels).toEqual(['Claude', 'Codex', 'Antigravity', 'opencode', 'pi']);
		expect(labels).not.toContain('Gemini');

		const agyTabPath = target.querySelector('.mp-popover .mp-agent-tab.is-active svg.is-antigravity path');
		expect(agyTabPath?.getAttribute('d')).toBe(brandMarks.antigravity.d);

		unmount(comp);
	});
});
