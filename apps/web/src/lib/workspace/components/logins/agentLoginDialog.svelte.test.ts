// The login dialog against a mocked api: which request each press sends, what
// the dialog keeps, and what it never does. Structure and roles only.
import { flushSync, mount, tick, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AgentLogin, AgentLoginAttempt } from '$lib/workspace/types';

if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

const URL_CANARY = 'https://signin.canary.test/authorize?state=url-canary';
const DEVICE_CANARY = 'CNRY-DEVCE';
const CODE_CANARY = 'code-canary#0123';

const mockStore = vi.hoisted(() => ({
	activeMachineSlug: 'kanali',
	activeThread: undefined as
		| { id: string; agent?: string; status?: string; turns: { prompt: string; attachments?: unknown[] }[] }
		| undefined,
	draftNewThread: true,
	draftAgent: 'claude',
	agents: [] as { kind: string; installed: boolean; default_model: string; models: { id: string }[] }[],
	sendingMessage: false,
	rerunTurn: vi.fn(async () => {}),
	refreshAgents: vi.fn(async () => {}),
	setDraftAgentModel: vi.fn(),
	updateThreadSettings: vi.fn(async () => {})
}));

const mockApi = vi.hoisted(() => {
	class WorkspaceApiError extends Error {
		status: number;
		code?: string;
		constructor(status: number, message: string, code?: string) {
			super(message);
			this.status = status;
			this.code = code;
		}
	}
	return {
		WorkspaceApiError,
		getAgentLogins: vi.fn(),
		getAgentLogin: vi.fn(),
		startAgentLogin: vi.fn(),
		submitAgentLoginCode: vi.fn(),
		cancelAgentLogin: vi.fn()
	};
});

const openExternal = vi.hoisted(() => vi.fn());

vi.mock('$lib/workspace/store.svelte', () => ({ workspaceStore: mockStore }));
vi.mock('$lib/workspace/api', () => mockApi);
vi.mock('$lib/workspace/host', () => ({ workspaceHost: { openExternal } }));
vi.mock('svelte-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { agentLogins } from '$lib/workspace/agentLogins.svelte';
import AgentLoginDialog from './AgentLoginDialog.svelte';

function attempt(patch: Partial<AgentLoginAttempt> = {}): AgentLoginAttempt {
	return {
		id: 'att-1',
		state: 'awaiting_user',
		started_at: new Date(Date.now() - 30_000).toISOString(),
		expires_at: new Date(Date.now() + 14 * 60_000).toISOString(),
		needs_code: true,
		url: URL_CANARY,
		...patch
	};
}

function agent(patch: Partial<AgentLogin> = {}): AgentLogin {
	return {
		agent: 'claude',
		label: 'Claude Code',
		installed: true,
		flow: 'paste_code',
		login: 'not_logged_in',
		attempt: null,
		...patch
	};
}

async function settle() {
	for (let i = 0; i < 6; i++) {
		await Promise.resolve();
		await tick();
	}
	flushSync();
}

function byTest(id: string): HTMLElement | null {
	return document.querySelector<HTMLElement>(`[data-testid="${id}"]`);
}

function view(): string | null {
	return document.querySelector('dialog .al')?.getAttribute('data-view') ?? null;
}


describe('AgentLoginDialog', () => {
	let target: HTMLElement;
	let comp: ReturnType<typeof mount> | undefined;

	beforeEach(() => {
		vi.useFakeTimers();
		for (const fn of Object.values(mockApi)) if (typeof fn === 'function' && 'mockReset' in fn) fn.mockReset();
		mockStore.rerunTurn.mockClear();
		mockStore.refreshAgents.mockClear();
		mockStore.setDraftAgentModel.mockClear();
		mockStore.updateThreadSettings.mockClear();
		mockStore.activeThread = undefined;
		mockStore.draftNewThread = true;
		mockStore.draftAgent = 'claude';
		mockStore.agents = [
			{ kind: 'claude', installed: true, default_model: 'sonnet', models: [{ id: 'sonnet' }] },
			{ kind: 'codex', installed: true, default_model: '', models: [{ id: 'gpt-codex' }] }
		];
		openExternal.mockClear();
		sessionStorage.clear();
		agentLogins.reset();
		agentLogins.seed('kanali', [agent(), agent({ agent: 'codex', label: 'Codex', flow: 'device_code' })]);
		mockApi.getAgentLogins.mockResolvedValue({ agents: [agent()] });
		mockApi.cancelAgentLogin.mockResolvedValue(agent());
		target = document.createElement('div');
		document.body.appendChild(target);
		comp = mount(AgentLoginDialog, { target });
		flushSync();
	});

	afterEach(() => {
		if (comp) unmount(comp);
		target.remove();
		agentLogins.reset();
		vi.useRealTimers();
	});

	it('draws nothing and asks nothing until something opens it', () => {
		expect(document.querySelector('dialog')).toBeNull();
		expect(mockApi.startAgentLogin).not.toHaveBeenCalled();
		expect(mockApi.getAgentLogin).not.toHaveBeenCalled();
	});

	it('starts the login on open and shows the paste step', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		agentLogins.open('kanali', 'claude');
		flushSync();
		expect(view()).toBe('starting');
		await settle();
		expect(mockApi.startAgentLogin).toHaveBeenCalledTimes(1);
		expect(mockApi.startAgentLogin).toHaveBeenCalledWith('kanali', 'claude');
		expect(view()).toBe('paste_code');
		expect(document.querySelector('dialog input[type="text"]')).not.toBeNull();
		expect(byTest('agent-login-submit')?.hasAttribute('disabled')).toBe(true);
	});

	it('opens the sign-in page through the host and never draws the URL', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		agentLogins.open('kanali', 'claude');
		await settle();
		byTest('agent-login-open')?.click();
		expect(openExternal).toHaveBeenCalledWith(URL_CANARY);
		expect(document.body.innerHTML).not.toContain('signin.canary.test');
		expect(document.querySelector('iframe')).toBeNull();
	});

	it('refuses to open a sign-in URL that is not https', async () => {
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ attempt: attempt({ url: 'javascript:alert(1)' }) }),
			joined: false
		});
		agentLogins.open('kanali', 'claude');
		await settle();
		byTest('agent-login-open')?.click();
		expect(openExternal).not.toHaveBeenCalled();
	});

	it('keeps the URL and the device code out of the list and out of storage', async () => {
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({
				agent: 'codex',
				label: 'Codex',
				flow: 'device_code',
				attempt: attempt({ needs_code: false, device_code: DEVICE_CANARY })
			}),
			joined: false
		});
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(view()).toBe('device_code');
		expect(byTest('agent-login-device-code')?.textContent).toBe(DEVICE_CANARY);
		expect(document.querySelector('dialog input')).toBeNull();

		const listed = JSON.stringify(agentLogins.list('kanali'));
		expect(listed).not.toContain('url-canary');
		expect(listed).not.toContain(DEVICE_CANARY);
		expect(agentLogins.find('kanali', 'codex')?.attempt?.state).toBe('awaiting_user');
		const stored = JSON.stringify([Object.entries(sessionStorage), Object.entries(localStorage)]);
		expect(stored).not.toContain('url-canary');
		expect(stored).not.toContain(DEVICE_CANARY);
	});

	it('sends the code once with the attempt id, and clears the field', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.submitAgentLoginCode.mockResolvedValue(agent({ attempt: attempt({ state: 'submitting', url: undefined }) }));
		mockApi.getAgentLogin.mockResolvedValue(agent({ attempt: attempt({ state: 'verifying', url: undefined }) }));
		agentLogins.open('kanali', 'claude');
		await settle();
		const input = document.querySelector<HTMLInputElement>('dialog input[type="text"]')!;
		input.value = `  ${CODE_CANARY}  `;
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		expect(byTest('agent-login-submit')?.hasAttribute('disabled')).toBe(false);
		document.querySelector('dialog form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
		await settle();
		expect(mockApi.submitAgentLoginCode).toHaveBeenCalledTimes(1);
		expect(mockApi.submitAgentLoginCode).toHaveBeenCalledWith('kanali', 'claude', 'att-1', CODE_CANARY);
		// The form holds, disabled, before "checking" takes over.
		expect(view()).toBe('paste_code');
		expect(document.querySelector<HTMLInputElement>('dialog input[type="text"]')?.disabled).toBe(true);
		await vi.advanceTimersByTimeAsync(1300);
		await settle();
		expect(view()).toBe('checking');
		expect(document.body.innerHTML).not.toContain(CODE_CANARY);
		const kept = JSON.stringify([
			agentLogins.list('kanali'),
			Object.entries(sessionStorage),
			Object.entries(localStorage),
			location.href
		]);
		expect(kept).not.toContain(CODE_CANARY);
	});

	it('follows the attempt by polling while it is live', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.getAgentLogin.mockResolvedValue(
			agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) })
		);
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(mockApi.getAgentLogin).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(2100);
		await settle();
		expect(mockApi.getAgentLogin).toHaveBeenCalled();
		expect(view()).toBe('done');
		const calls = mockApi.getAgentLogin.mock.calls.length;
		await vi.advanceTimersByTimeAsync(6000);
		expect(mockApi.getAgentLogin.mock.calls.length).toBe(calls);
	});

	it('asks again when the tab comes back to the front', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.getAgentLogin.mockResolvedValue(agent({ attempt: attempt({ state: 'expired', url: undefined }) }));
		agentLogins.open('kanali', 'claude');
		await settle();
		document.dispatchEvent(new Event('visibilitychange'));
		await settle();
		expect(mockApi.getAgentLogin).toHaveBeenCalledTimes(1);
		expect(view()).toBe('expired');
	});

	it('closes without ending the attempt, and Cancel ends it', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		agentLogins.open('kanali', 'claude');
		await settle();
		document.querySelector<HTMLButtonElement>('dialog .hk-dialog-close')!.click();
		await settle();
		expect(agentLogins.dialog).toBeNull();
		expect(mockApi.cancelAgentLogin).not.toHaveBeenCalled();

		agentLogins.open('kanali', 'claude');
		await settle();
		byTest('agent-login-cancel')!.click();
		await settle();
		expect(agentLogins.dialog).toBeNull();
		expect(mockApi.cancelAgentLogin).toHaveBeenCalledTimes(1);
		expect(mockApi.cancelAgentLogin).toHaveBeenCalledWith('kanali', 'claude');
	});

	it('goes away when another tab cancels the attempt', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.getAgentLogin.mockResolvedValue(agent({ attempt: attempt({ state: 'cancelled', url: undefined }) }));
		agentLogins.open('kanali', 'claude');
		await settle();
		await vi.advanceTimersByTimeAsync(2100);
		await settle();
		expect(agentLogins.dialog).toBeNull();
		expect(mockApi.cancelAgentLogin).not.toHaveBeenCalled();
	});

	it('shows a refused start with a way to try again where one helps', async () => {
		mockApi.startAgentLogin.mockRejectedValueOnce(new mockApi.WorkspaceApiError(503, 'restarting', 'daemon_restarting'));
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(view()).toBe('refused');
		expect(document.querySelector('dialog [role="alert"]')).not.toBeNull();
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		byTest('agent-login-retry')!.click();
		await settle();
		expect(mockApi.startAgentLogin).toHaveBeenCalledTimes(2);
		expect(view()).toBe('paste_code');
	});

	it('offers no second start after too many', async () => {
		mockApi.startAgentLogin.mockRejectedValueOnce(new mockApi.WorkspaceApiError(429, 'slow down', 'login_rate_limited'));
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(view()).toBe('refused');
		expect(byTest('agent-login-retry')).toBeNull();
	});

	it('takes starting straight to done', async () => {
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		});
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(view()).toBe('done');
	});

	it('reruns the failed turn by itself when the login it started finishes, and closes', async () => {
		mockStore.draftNewThread = false;
		mockStore.activeThread = {
			id: 'th-1',
			agent: 'claude',
			status: 'error',
			turns: [{ prompt: 'first' }, { prompt: 'fix the tests' }]
		};
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.getAgentLogin.mockResolvedValue(
			agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) })
		);
		agentLogins.open('kanali', 'claude', { rerun: { threadId: 'th-1', turnIndex: 1 } });
		await settle();
		expect(mockStore.rerunTurn).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(2100);
		await settle();
		expect(mockStore.rerunTurn).toHaveBeenCalledTimes(1);
		expect(mockStore.rerunTurn).toHaveBeenCalledWith(1, 'fix the tests', undefined);
		expect(agentLogins.dialog).toBeNull();
	});

	it('does not rerun a turn that is no longer the last, or while one runs; the dialog offers no rerun', async () => {
		mockStore.draftNewThread = false;
		mockStore.activeThread = {
			id: 'th-1',
			agent: 'claude',
			status: 'error',
			turns: [{ prompt: 'first' }, { prompt: 'second' }]
		};
		const done = { agent: agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }), joined: false };
		mockApi.startAgentLogin.mockResolvedValue(done);
		agentLogins.open('kanali', 'claude', { rerun: { threadId: 'th-1', turnIndex: 0 } });
		await settle();
		expect(mockStore.rerunTurn).not.toHaveBeenCalled();
		expect(view()).toBe('done');
		expect(document.querySelectorAll('dialog footer button')).toHaveLength(1);
		byTest('agent-login-done')!.click();
		await settle();

		mockStore.activeThread.status = 'working';
		agentLogins.open('kanali', 'claude', { rerun: { threadId: 'th-1', turnIndex: 1 } });
		await settle();
		expect(mockStore.rerunTurn).not.toHaveBeenCalled();
	});

	it('moves the composer to the agent that just logged in when its own is logged out', async () => {
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ agent: 'codex', label: 'Codex', flow: 'device_code', login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		});
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(mockStore.refreshAgents).toHaveBeenCalledTimes(1);
		expect(mockStore.setDraftAgentModel).toHaveBeenCalledWith('codex', 'gpt-codex');
		expect(mockStore.updateThreadSettings).not.toHaveBeenCalled();
	});

	it('moves a new thread at once, before the slow model list answers', async () => {
		mockStore.refreshAgents.mockImplementationOnce(() => new Promise(() => {}));
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ agent: 'codex', label: 'Codex', flow: 'device_code', login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		});
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(mockStore.setDraftAgentModel).toHaveBeenCalledWith('codex', 'gpt-codex');
	});

	it('moves an open thread too, and leaves a composer whose agent can answer', async () => {
		mockStore.draftNewThread = false;
		mockStore.activeThread = { id: 'th-1', agent: 'claude', status: 'error', turns: [{ prompt: 'p' }] };
		const codexDone = {
			agent: agent({ agent: 'codex', label: 'Codex', flow: 'device_code', login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		};
		mockApi.startAgentLogin.mockResolvedValue(codexDone);
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(mockStore.updateThreadSettings).toHaveBeenCalledWith({ agent: 'codex', model: 'gpt-codex' });
		byTest('agent-login-done')!.click();
		await settle();

		mockStore.setDraftAgentModel.mockClear();
		mockStore.updateThreadSettings.mockClear();
		agentLogins.seed('kanali', [agent({ login: 'logged_in' }), agent({ agent: 'codex', label: 'Codex', flow: 'device_code' })]);
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(mockStore.setDraftAgentModel).not.toHaveBeenCalled();
		expect(mockStore.updateThreadSettings).not.toHaveBeenCalled();
	});

	it('refreshes models when the already-selected agent logs in', async () => {
		mockStore.draftNewThread = true;
		mockStore.draftAgent = 'claude';
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		});
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(mockStore.refreshAgents).toHaveBeenCalledWith({ machine: 'kanali', force: true });
		expect(mockStore.setDraftAgentModel).not.toHaveBeenCalled();
	});

	it('refreshes models when another agent logs in while the current agent is already logged in', async () => {
		mockStore.draftNewThread = true;
		mockStore.draftAgent = 'codex';
		agentLogins.seed('kanali', [
			agent({ login: 'not_logged_in' }),
			agent({ agent: 'codex', label: 'Codex', flow: 'device_code', login: 'logged_in' })
		]);
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		});
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(mockStore.refreshAgents).toHaveBeenCalledWith({ machine: 'kanali', force: true });
		expect(mockStore.setDraftAgentModel).not.toHaveBeenCalled();
	});

	it('leaves an open thread alone when the agent that logged in lists no model', async () => {
		mockStore.draftNewThread = false;
		mockStore.activeThread = { id: 'th-1', agent: 'claude', status: 'error', turns: [{ prompt: 'p' }] };
		mockStore.agents = [
			{ kind: 'claude', installed: true, default_model: 'sonnet', models: [{ id: 'sonnet' }] },
			{ kind: 'codex', installed: true, default_model: '', models: [] }
		];
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ agent: 'codex', label: 'Codex', flow: 'device_code', login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) }),
			joined: false
		});
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(mockStore.setDraftAgentModel).not.toHaveBeenCalled();
		expect(mockStore.updateThreadSettings).not.toHaveBeenCalled();
	});

	it('shows a start that got no answer, with a way to try again', async () => {
		mockApi.startAgentLogin.mockRejectedValueOnce(new TypeError('Failed to fetch'));
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(agentLogins.dialog).not.toBeNull();
		expect(view()).toBe('refused');
		expect(document.querySelector('dialog [role="alert"]')).not.toBeNull();
		expect(byTest('agent-login-retry')).not.toBeNull();
	});

	it('shows a start refused with no code, with a way to try again', async () => {
		mockApi.startAgentLogin.mockRejectedValueOnce(new mockApi.WorkspaceApiError(500, 'boom'));
		agentLogins.open('kanali', 'claude');
		await settle();
		expect(agentLogins.dialog).not.toBeNull();
		expect(view()).toBe('refused');
		expect(byTest('agent-login-retry')).not.toBeNull();
	});

	it('says so when the machine drops the attempt it was showing', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.getAgentLogin.mockResolvedValue(agent({ attempt: null }));
		agentLogins.open('kanali', 'claude');
		await settle();
		await vi.advanceTimersByTimeAsync(2100);
		await settle();
		expect(agentLogins.dialog).not.toBeNull();
		expect(view()).toBe('refused');
		expect(document.querySelector('dialog [role="alert"]')).not.toBeNull();
		expect(byTest('agent-login-retry')).not.toBeNull();
		expect(mockApi.cancelAgentLogin).not.toHaveBeenCalled();
	});

	it('asks the machine, with no error, when a code post finds the code already taken', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.submitAgentLoginCode.mockRejectedValueOnce(
			new mockApi.WorkspaceApiError(409, 'not awaiting a code', 'not_awaiting_code')
		);
		mockApi.getAgentLogin.mockResolvedValue(
			agent({ login: 'logged_in', attempt: attempt({ state: 'done', url: undefined }) })
		);
		agentLogins.open('kanali', 'claude');
		await settle();
		const input = document.querySelector<HTMLInputElement>('dialog input[type="text"]')!;
		input.value = CODE_CANARY;
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		document.querySelector('dialog form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
		await settle();
		expect(mockApi.getAgentLogin).toHaveBeenCalled();
		expect(document.querySelector('dialog [role="alert"]')).toBeNull();
		expect(view()).toBe('done');
	});

	it('keeps the form through a code the CLI turns down at once', async () => {
		mockApi.startAgentLogin.mockResolvedValue({ agent: agent({ attempt: attempt() }), joined: false });
		mockApi.submitAgentLoginCode.mockResolvedValue(agent({ attempt: attempt({ state: 'submitting', url: undefined }) }));
		mockApi.getAgentLogin.mockResolvedValue(agent({ attempt: attempt({ last_error: 'code_incomplete' }) }));
		agentLogins.open('kanali', 'claude');
		await settle();
		const input = document.querySelector<HTMLInputElement>('dialog input[type="text"]')!;
		input.value = 'cut-off';
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		const seen: (string | null)[] = [];
		document.querySelector('dialog form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
		for (let i = 0; i < 12; i++) {
			await vi.advanceTimersByTimeAsync(100);
			await settle();
			seen.push(view());
		}
		expect(new Set(seen)).toEqual(new Set(['paste_code']));
		const field = document.querySelector<HTMLInputElement>('dialog input[type="text"]')!;
		expect(field.disabled).toBe(false);
		expect(field.getAttribute('aria-invalid')).toBe('true');
	});

	it('shows it is waiting once the device code went to the sign-in page', async () => {
		mockApi.startAgentLogin.mockResolvedValue({
			agent: agent({ agent: 'codex', label: 'Codex', flow: 'device_code', attempt: attempt({ needs_code: false, device_code: DEVICE_CANARY }) }),
			joined: false
		});
		agentLogins.open('kanali', 'codex');
		await settle();
		expect(byTest('agent-login-waiting')).toBeNull();
		byTest('agent-login-open')!.click();
		flushSync();
		expect(byTest('agent-login-waiting')).not.toBeNull();
		expect(openExternal).toHaveBeenCalledTimes(1);
	});

	it('reopens after a reload only on an attempt that is still live, and starts nothing', async () => {
		sessionStorage.setItem('repose-agent-login-open', JSON.stringify({ machine: 'kanali', agent: 'claude' }));
		mockApi.getAgentLogins.mockResolvedValue({ agents: [agent({ attempt: attempt({ url: undefined }) })] });
		mockApi.getAgentLogin.mockResolvedValue(agent({ attempt: attempt() }));
		await agentLogins.refresh('kanali', { force: true });
		await settle();
		expect(agentLogins.dialog?.agent).toBe('claude');
		expect(mockApi.startAgentLogin).not.toHaveBeenCalled();
		expect(view()).toBe('paste_code');
	});

	it('forgets a reload marker whose attempt has ended', async () => {
		sessionStorage.setItem('repose-agent-login-open', JSON.stringify({ machine: 'kanali', agent: 'claude' }));
		mockApi.getAgentLogins.mockResolvedValue({ agents: [agent()] });
		await agentLogins.refresh('kanali', { force: true });
		await settle();
		expect(agentLogins.dialog).toBeNull();
		expect(sessionStorage.getItem('repose-agent-login-open')).toBeNull();
	});
});

describe('agent login list', () => {
	beforeEach(() => {
		for (const fn of Object.values(mockApi)) if (typeof fn === 'function' && 'mockReset' in fn) fn.mockReset();
		agentLogins.reset();
	});

	it('shows nothing for a machine whose daemon answers 404', async () => {
		mockApi.getAgentLogins.mockResolvedValue(null);
		await agentLogins.refresh('old-base', { force: true });
		expect(agentLogins.supported('old-base')).toBe(false);
		expect(agentLogins.list('old-base')).toEqual([]);
	});

	it('is unsupported until the machine has answered, and keeps the last list on a failed fetch', async () => {
		expect(agentLogins.supported('kanali')).toBe(false);
		mockApi.getAgentLogins.mockResolvedValueOnce({ agents: [agent()] });
		await agentLogins.refresh('kanali', { force: true });
		expect(agentLogins.supported('kanali')).toBe(true);
		mockApi.getAgentLogins.mockRejectedValueOnce(new Error('offline'));
		await agentLogins.refresh('kanali', { force: true });
		expect(agentLogins.list('kanali')).toHaveLength(1);
	});

	it('refetches on agent_login.updated and ignores other events', async () => {
		mockApi.getAgentLogins.mockResolvedValue({ agents: [agent({ login: 'logged_in' })] });
		agentLogins.noteEvent({ type: 'ports.updated' }, 'kanali');
		expect(mockApi.getAgentLogins).not.toHaveBeenCalled();
		agentLogins.noteEvent({ type: 'agent_login.updated', payload: { agent: 'claude' } }, 'kanali');
		await Promise.resolve();
		await Promise.resolve();
		expect(mockApi.getAgentLogins).toHaveBeenCalledWith('kanali');
	});
});
