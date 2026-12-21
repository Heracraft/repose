// The rows, the failed-turn card and the start-screen step: which control
// each state draws and what a press reports. Roles and structure only.
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { agentCliName, loginActionLabel } from '$lib/workspace/agentLogins';
import type { AgentKind, AgentLogin } from '$lib/workspace/types';
import AgentLoginsSection from './AgentLoginsSection.svelte';
import StartLoginStep from './StartLoginStep.svelte';
import TurnLoginCard from './TurnLoginCard.svelte';

function agent(kind: AgentKind, patch: Partial<AgentLogin> = {}): AgentLogin {
	return {
		agent: kind,
		label: kind,
		installed: true,
		flow: 'paste_code',
		login: 'not_logged_in',
		attempt: null,
		...patch
	};
}

const live = {
	id: 'a1',
	state: 'awaiting_user' as const,
	started_at: '2026-12-21T06:00:00Z',
	expires_at: '2026-12-21T06:15:00Z'
};

let mounted: { comp: ReturnType<typeof mount>; target: HTMLElement }[] = [];

function render<P extends Record<string, unknown>>(component: unknown, props: P): HTMLElement {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const comp = mount(component as never, { target, props: props as never });
	flushSync();
	mounted.push({ comp, target });
	return target;
}

afterEach(() => {
	for (const m of mounted) {
		unmount(m.comp);
		m.target.remove();
	}
	mounted = [];
});

describe('AgentLoginsSection', () => {
	const six = [
		agent('claude', { login: 'logged_in' }),
		agent('codex', { flow: 'device_code', attempt: live }),
		agent('agy'),
		agent('gemini', { flow: 'secret', login: 'unknown', secret_names: ['GEMINI_API_KEY'] }),
		agent('opencode', { flow: 'secret', login: 'unknown' }),
		agent('pi', { flow: 'secret', login: 'unknown', installed: false })
	];

	it('draws one row per installed agent that has a login to run, and nothing for none', () => {
		const el = render(AgentLoginsSection, { agents: six, onLogin: () => {} });
		expect(el.querySelectorAll('li')).toHaveLength(3);
		const empty = render(AgentLoginsSection, { agents: [], onLogin: () => {} });
		expect(empty.querySelector('section')).toBeNull();
		const keysOnly = render(AgentLoginsSection, {
			agents: [agent('gemini', { flow: 'secret', login: 'unknown' })],
			onLogin: () => {}
		});
		expect(keysOnly.querySelector('section')).toBeNull();
	});

	it('gives each state a state or one action, never a spinner', () => {
		const onLogin = vi.fn();
		const el = render(AgentLoginsSection, { agents: six, onLogin });
		const row = (state: string) => el.querySelector<HTMLElement>(`li[data-state="${state}"]`)!;

		expect(row('logged_in').querySelector('button, a')).toBeNull();

		const login = row('not_logged_in').querySelector('button')!;
		expect(login.getAttribute('aria-label')).toBe(loginActionLabel(agentCliName('agy')));
		expect(row('not_logged_in').querySelector('[role="img"]')).not.toBeNull();
		login.click();
		expect(onLogin).toHaveBeenLastCalledWith('agy');

		const waiting = row('in_progress');
		expect(waiting.querySelector('.ws-arc-spinner')).toBeNull();
		waiting.querySelector('button')!.click();
		expect(onLogin).toHaveBeenLastCalledWith('codex');
	});

	it('says once that the other agents take keys, with the link where there is a project', () => {
		const linked = render(AgentLoginsSection, {
			agents: six,
			secretsHref: '/projects/p1/secrets',
			onLogin: () => {}
		});
		const notes = linked.querySelectorAll('[data-testid="agent-logins-keys"]');
		expect(notes).toHaveLength(1);
		expect(notes[0].querySelector('a')?.getAttribute('href')).toBe('/projects/p1/secrets');

		const local = render(AgentLoginsSection, { agents: six, onLogin: () => {} });
		expect(local.querySelector('[data-testid="agent-logins-keys"]')).not.toBeNull();
		expect(local.querySelector('a')).toBeNull();

		const none = render(AgentLoginsSection, { agents: [agent('claude')], onLogin: () => {} });
		expect(none.querySelector('[data-testid="agent-logins-keys"]')).toBeNull();
	});

	it('offers a login with no warning mark while the state is unknown', () => {
		const el = render(AgentLoginsSection, {
			agents: [agent('claude', { login: 'unknown' })],
			onLogin: () => {}
		});
		const row = el.querySelector('li')!;
		expect(row.querySelector('button')).not.toBeNull();
		expect(row.querySelector('[role="img"]')).toBeNull();
	});
});

describe('TurnLoginCard', () => {
	const base = { agent: 'claude' as AgentKind, label: 'Claude Code', onLogin: () => {}, onRunAgain: () => {} };

	it('offers the login, named for the CLI, on the last turn while logged out', () => {
		const onLogin = vi.fn();
		const el = render(TurnLoginCard, { ...base, last: true, loggedIn: false, onLogin });
		const buttons = el.querySelectorAll('button');
		expect(buttons).toHaveLength(1);
		expect(buttons[0].textContent?.trim()).toBe(loginActionLabel('Claude Code'));
		buttons[0].click();
		expect(onLogin).toHaveBeenCalledTimes(1);
	});

	it('continues an open login with one button and no spinner', () => {
		const onLogin = vi.fn();
		const el = render(TurnLoginCard, { ...base, last: true, loggedIn: false, inProgress: true, onLogin });
		expect(el.querySelector('.ws-arc-spinner')).toBeNull();
		const buttons = el.querySelectorAll('button');
		expect(buttons).toHaveLength(1);
		expect(buttons[0].getAttribute('aria-label')).toContain('Claude Code');
		buttons[0].click();
		expect(onLogin).toHaveBeenCalledTimes(1);
	});

	it('offers one rerun on the last turn once logged in', () => {
		const onRunAgain = vi.fn();
		const el = render(TurnLoginCard, { ...base, last: true, loggedIn: true, canRunAgain: true, onRunAgain });
		expect(el.querySelectorAll('button')).toHaveLength(1);
		el.querySelector('button')!.click();
		expect(onRunAgain).toHaveBeenCalledTimes(1);
	});

	it('is one line with no action on an older turn, logged in or out', () => {
		for (const loggedIn of [true, false]) {
			const el = render(TurnLoginCard, { ...base, last: false, loggedIn, canRunAgain: true });
			expect(el.querySelector('button')).toBeNull();
			expect(el.querySelector('[data-state="past"]')?.tagName).toBe('P');
		}
	});

	it('holds the rerun while a turn is starting or running', () => {
		const busy = render(TurnLoginCard, { ...base, last: true, loggedIn: true, canRunAgain: true, busy: true });
		expect(busy.querySelector('button')?.disabled).toBe(true);
		const running = render(TurnLoginCard, { ...base, last: true, loggedIn: true, canRunAgain: false });
		expect(running.querySelector('button')?.disabled).toBe(true);
	});
});

describe('StartLoginStep', () => {
	it('draws one button per choice and nothing for none', () => {
		const onLogin = vi.fn();
		const el = render(StartLoginStep, { choices: [agent('claude'), agent('codex')], onLogin });
		const buttons = el.querySelectorAll('button');
		expect(buttons).toHaveLength(2);
		expect(buttons[1].getAttribute('aria-label')).toBe(loginActionLabel(agentCliName('codex')));
		buttons[1].click();
		expect(onLogin).toHaveBeenCalledWith('codex');
		const empty = render(StartLoginStep, { choices: [], onLogin });
		expect(empty.querySelector('[role="group"]')).toBeNull();
	});
});
