import { describe, expect, it } from 'vitest';
import {
	agentLoginRowState,
	agentLoginView,
	attemptFailure,
	canLogIn,
	cleanLoginCode,
	isLiveAttempt,
	isRedeliveredCode,
	isValidLoginCode,
	loginChoices,
	loginTrustLine,
	minutesLeft,
	needsLoginStep,
	parseOpenMarker,
	requestFailure,
	timeLeftLabel,
	turnLoginAgent,
	withoutAttemptSecrets,
	withoutLoginError
} from './agentLogins';
import type { AgentLogin, AgentLoginAttempt, AgentLoginAttemptState } from './types';

const NOW = Date.parse('2026-12-21T06:00:00Z');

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

function attempt(patch: Partial<AgentLoginAttempt> = {}): AgentLoginAttempt {
	return {
		id: 'a1',
		state: 'awaiting_user',
		started_at: new Date(NOW - 60_000).toISOString(),
		expires_at: new Date(NOW + 14 * 60_000).toISOString(),
		needs_code: true,
		...patch
	};
}

describe('row state', () => {
	it('puts not installed and secret-only before any login state', () => {
		expect(agentLoginRowState(agent({ installed: false, login: 'logged_in' }))).toBe(
			'not_installed'
		);
		expect(agentLoginRowState(agent({ flow: 'secret', login: 'unknown' }))).toBe('secret');
	});

	it('shows a live attempt as in progress, whoever started it', () => {
		for (const state of ['starting', 'awaiting_user', 'submitting', 'verifying'] as const) {
			expect(agentLoginRowState(agent({ attempt: attempt({ state }) }))).toBe('in_progress');
		}
	});

	it('falls back to the login state once an attempt has ended', () => {
		for (const state of ['done', 'failed', 'expired', 'cancelled'] as const) {
			expect(isLiveAttempt(attempt({ state }))).toBe(false);
		}
		expect(agentLoginRowState(agent({ login: 'logged_in', attempt: attempt({ state: 'done' }) }))).toBe(
			'logged_in'
		);
		expect(agentLoginRowState(agent({ login: 'unknown' }))).toBe('unknown');
	});

	it('offers a login only where repose can run one', () => {
		expect(canLogIn(agent())).toBe(true);
		expect(canLogIn(agent({ flow: 'secret' }))).toBe(false);
		expect(canLogIn(agent({ installed: false }))).toBe(false);
	});
});

describe('dialog view', () => {
	const cases: [AgentLoginAttemptState, Partial<AgentLogin>, string][] = [
		['starting', {}, 'starting'],
		['awaiting_user', {}, 'paste_code'],
		['awaiting_user', { flow: 'device_code' }, 'device_code'],
		['submitting', {}, 'checking'],
		['verifying', {}, 'checking'],
		['done', { login: 'logged_in' }, 'done'],
		['failed', {}, 'failed'],
		['expired', {}, 'expired'],
		['cancelled', {}, 'closed']
	];

	it.each(cases)('attempt %s with %j shows %s', (state, patch, view) => {
		expect(agentLoginView(agent({ ...patch, attempt: attempt({ state }) }), false)).toBe(view);
	});

	it('waits while its own start request is in flight', () => {
		expect(agentLoginView(undefined, true)).toBe('starting');
		expect(agentLoginView(agent(), true)).toBe('starting');
	});

	it('closes when the daemon holds no attempt, and still says logged in', () => {
		expect(agentLoginView(agent(), false)).toBe('closed');
		expect(agentLoginView(undefined, false)).toBe('closed');
		expect(agentLoginView(agent({ login: 'logged_in' }), false)).toBe('done');
	});

	it('takes needs_code false as a login that finishes by itself', () => {
		expect(agentLoginView(agent({ attempt: attempt({ needs_code: false }) }), false)).toBe(
			'device_code'
		);
	});
});

describe('what the list keeps', () => {
	it('drops the sign-in URL and the device code and keeps the rest', () => {
		const full = agent({
			flow: 'device_code',
			attempt: attempt({ url: 'https://example.test/device', device_code: 'ABCD-EFGHI' })
		});
		const kept = withoutAttemptSecrets(full);
		expect(JSON.stringify(kept)).not.toContain('example.test');
		expect(JSON.stringify(kept)).not.toContain('ABCD-EFGHI');
		expect(kept.attempt?.id).toBe('a1');
		expect(kept.attempt?.state).toBe('awaiting_user');
		expect(kept.attempt?.expires_at).toBe(full.attempt?.expires_at);
		// The dialog's copy is untouched.
		expect(full.attempt?.url).toBe('https://example.test/device');
	});

	it('returns an agent with no attempt as it is', () => {
		const entry = agent();
		expect(withoutAttemptSecrets(entry)).toBe(entry);
	});
});

describe('the pasted code', () => {
	it('trims and accepts one line of printable ASCII', () => {
		expect(cleanLoginCode('  abc#def  \n')).toBe('abc#def');
		expect(isValidLoginCode(' abc#def ')).toBe(true);
	});

	it('refuses empty, multi-line, control characters and over 2048 bytes', () => {
		expect(isValidLoginCode('')).toBe(false);
		expect(isValidLoginCode('   ')).toBe(false);
		expect(isValidLoginCode('a\nb')).toBe(false);
		expect(isValidLoginCode('a\tb')).toBe(false);
		expect(isValidLoginCode('café')).toBe(false);
		expect(isValidLoginCode('x'.repeat(2048))).toBe(true);
		expect(isValidLoginCode('x'.repeat(2049))).toBe(false);
	});
});

describe('time left', () => {
	it('counts whole minutes up and stops at zero', () => {
		expect(minutesLeft(new Date(NOW + 14 * 60_000).toISOString(), NOW)).toBe(14);
		expect(minutesLeft(new Date(NOW + 61_000).toISOString(), NOW)).toBe(2);
		expect(minutesLeft(new Date(NOW - 5_000).toISOString(), NOW)).toBe(0);
	});

	it('has nothing to say without a valid time', () => {
		expect(minutesLeft(undefined, NOW)).toBeUndefined();
		expect(timeLeftLabel('not a date', NOW)).toBe('');
		expect(timeLeftLabel(new Date(NOW + 5 * 60_000).toISOString(), NOW)).not.toBe('');
	});
});

describe('failures', () => {
	const ATTEMPT_CODES = [
		'start_failed',
		'unexpected_screen',
		'code_rejected',
		'cli_exited',
		'still_not_logged_in',
		'something_new'
	];
	const REQUEST_CODES = [
		'daemon_restarting',
		'login_rate_limited',
		'tmux_unavailable',
		'agent_not_installed',
		'login_flow_unsupported',
		'invalid_code',
		'attempt_lost',
		'',
		undefined
	];

	it('gives every error code one sentence that names the agent', () => {
		for (const code of ATTEMPT_CODES) {
			const { say } = attemptFailure(code, 'Codex', 'codex');
			expect(say).toContain('Codex');
			expect(say.endsWith('.')).toBe(true);
		}
	});

	it('speaks as "we" or "you" and nothing else', () => {
		const all = [
			...ATTEMPT_CODES.map((c) => attemptFailure(c, 'Codex', 'codex').say),
			...REQUEST_CODES.map((c) => requestFailure(c, 'Codex', 'codex').say)
		];
		for (const say of all) {
			for (const sentence of say.split(/(?<=\.)\s+/)) {
				expect(sentence).toMatch(/^(We|You|Try|Wait|Copy)\b/);
			}
		}
	});

	it('never says how repose runs the login', () => {
		const all = [
			...ATTEMPT_CODES.map((c) => attemptFailure(c, 'Codex', 'codex').say),
			...REQUEST_CODES.map((c) => requestFailure(c, 'Codex', 'codex').say)
		].join(' ');
		expect(all).not.toMatch(/tmux|screen|pane\b/i);
	});

	it("names the CLI's own login command where a terminal is the way through", () => {
		expect(attemptFailure('unexpected_screen', 'Claude Code', 'claude')).toMatchObject({
			run: 'claude auth login',
			retry: true
		});
		expect(requestFailure('tmux_unavailable', 'Codex', 'codex')).toMatchObject({
			run: 'codex login',
			retry: false
		});
		expect(attemptFailure('code_rejected', 'Codex', 'codex').run).toBeUndefined();
	});

	it('offers a retry unless a new attempt meets the same wall', () => {
		expect(attemptFailure('code_rejected', 'Codex').retry).toBe(true);
		expect(requestFailure('login_rate_limited', 'Codex').retry).toBe(false);
		expect(requestFailure('agent_not_installed', 'Codex').retry).toBe(false);
		expect(requestFailure('attempt_lost', 'Codex').retry).toBe(true);
		expect(requestFailure('', 'Codex').retry).toBe(true);
		expect(requestFailure(undefined, 'Codex').retry).toBe(true);
	});

	it('never echoes what it was given beyond the agent name', () => {
		const say = requestFailure('weird <code>', 'Codex').say;
		expect(say).not.toContain('weird');
	});

	it('treats a code post the machine had already taken as a refetch', () => {
		expect(isRedeliveredCode('not_awaiting_code')).toBe(true);
		expect(isRedeliveredCode('no_attempt')).toBe(true);
		expect(isRedeliveredCode('invalid_code')).toBe(false);
		expect(isRedeliveredCode('')).toBe(false);
	});
});

describe('start screen step', () => {
	it('shows while nothing is logged in and something says so', () => {
		expect(needsLoginStep([agent(), agent({ agent: 'codex', login: 'unknown' })])).toBe(true);
	});

	it('stays away once any installed agent is logged in', () => {
		expect(needsLoginStep([agent(), agent({ agent: 'codex', login: 'logged_in' })])).toBe(false);
	});

	it('stays away on a machine that has answered a turn', () => {
		expect(needsLoginStep([agent()], true)).toBe(false);
		expect(needsLoginStep([agent()], false)).toBe(true);
	});

	it('never nags on unknown, secret-only or uninstalled agents alone', () => {
		expect(needsLoginStep([agent({ login: 'unknown' })])).toBe(false);
		expect(needsLoginStep([agent({ flow: 'secret', login: 'not_logged_in' })])).toBe(false);
		expect(needsLoginStep([agent({ installed: false })])).toBe(false);
		expect(needsLoginStep([])).toBe(false);
	});

	it('offers the agents that have a login to run and are not logged in', () => {
		const picks = loginChoices([
			agent(),
			agent({ agent: 'codex', login: 'unknown' }),
			agent({ agent: 'agy', login: 'logged_in' }),
			agent({ agent: 'gemini', flow: 'secret' }),
			agent({ agent: 'pi', installed: false })
		]);
		expect(picks.map((a) => a.agent)).toEqual(['claude', 'codex']);
	});
});

describe('failed turn', () => {
	it('names the turn agent, then the thread agent', () => {
		expect(turnLoginAgent({ error_code: 'not_logged_in', agent: 'agy' }, 'claude')).toBe('agy');
		expect(turnLoginAgent({ error_code: 'not_logged_in' }, 'claude')).toBe('claude');
	});

	it('ignores every other turn', () => {
		expect(turnLoginAgent({}, 'claude')).toBeUndefined();
		expect(turnLoginAgent({ error_code: 'other' }, 'claude')).toBeUndefined();
	});
});

describe('reopen marker', () => {
	it('reads a machine and an agent and nothing else', () => {
		expect(parseOpenMarker('{"machine":"kanali","agent":"codex","url":"x"}')).toEqual({
			machine: 'kanali',
			agent: 'codex'
		});
	});

	it('is undefined for anything malformed', () => {
		expect(parseOpenMarker(null)).toBeUndefined();
		expect(parseOpenMarker('nope')).toBeUndefined();
		expect(parseOpenMarker('{"machine":1}')).toBeUndefined();
	});
});

describe('a logged-out turn\'s text', () => {
	it('shows nothing when the turn did no work', () => {
		expect(withoutLoginError('Not logged in\n\nError: Not logged in', false)).toBe('');
	});

	it('keeps what came before the error line when it did', () => {
		expect(withoutLoginError('I read the file.\n\nError: 401 Unauthorized', true)).toBe(
			'I read the file.'
		);
		expect(withoutLoginError('Error: 401 Unauthorized', true)).toBe('');
		expect(withoutLoginError('An Error: in a sentence stays.', true)).toBe(
			'An Error: in a sentence stays.'
		);
	});
});

describe('the line under the dialog title', () => {
	it('names the agent, speaks as "we", and claims nothing about the code', () => {
		const line = loginTrustLine('Antigravity CLI');
		expect(line).toContain('Antigravity CLI');
		expect(line).not.toMatch(/\bcode\b/i);
		for (const sentence of line.split(/(?<=\.)\s+/)) {
			expect(sentence).toMatch(/^(We|You)\b/);
		}
	});
});
