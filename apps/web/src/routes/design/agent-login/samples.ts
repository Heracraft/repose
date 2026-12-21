// Sample agents and attempts for /design/agent-login: every row state and
// every dialog state of docs/interfaces/workspace-agent-logins.md, with no
// machine behind them. The URLs and codes are fillers.
import type { AgentKind, AgentLogin, AgentLoginAttempt } from '$lib/workspace/types';

const LABELS: Record<AgentKind, string> = {
	claude: 'Claude Code',
	codex: 'Codex',
	agy: 'Antigravity CLI',
	gemini: 'Gemini CLI',
	opencode: 'opencode',
	pi: 'pi'
};

const URLS: Partial<Record<AgentKind, string>> = {
	claude: 'https://claude.ai/oauth/authorize?code=true&client_id=sample&state=sample-state-0000',
	codex: 'https://auth.openai.com/codex/device',
	agy: 'https://accounts.google.com/o/oauth2/auth?client_id=sample&redirect_uri=sample&code_challenge=sample&state=sample'
};

export const DIALOG_STATES = [
	'starting',
	'awaiting',
	'code-incomplete',
	'checking',
	'done',
	'code-refused',
	'needs-terminal',
	'expired',
	'rate-limited',
	'lost',
	'offline'
] as const;
export type DialogState = (typeof DIALOG_STATES)[number];

export const DIALOG_AGENTS: readonly AgentKind[] = ['claude', 'codex', 'agy'];

export function parseDialogState(raw: string | null): DialogState | undefined {
	return DIALOG_STATES.find((s) => s === raw);
}

export function parseAgent(raw: string | null): AgentKind | undefined {
	return DIALOG_AGENTS.find((a) => a === raw);
}

function base(agent: AgentKind): AgentLogin {
	return {
		agent,
		label: LABELS[agent],
		installed: true,
		flow: agent === 'codex' ? 'device_code' : 'paste_code',
		methods: [],
		secret_names: [],
		login: 'not_logged_in',
		login_source: 'status',
		attempt: null
	};
}

function attempt(agent: AgentKind, patch: Partial<AgentLoginAttempt>, now: number): AgentLoginAttempt {
	return {
		id: 'sample000001',
		state: 'awaiting_user',
		started_at: new Date(now - 60_000).toISOString(),
		expires_at: new Date(now + 12 * 60_000 - 5_000).toISOString(),
		needs_code: agent !== 'codex',
		error_code: '',
		...patch
	};
}

/** What the dialog's face is given for one sample state. */
export function dialogSample(
	agent: AgentKind,
	state: DialogState,
	now: number
): { entry: AgentLogin | undefined; pending: boolean; requestError?: string } {
	const entry = base(agent);
	// Codex takes no pasted code, so it has no cut-off code to show.
	if (state === 'code-incomplete' && entry.flow !== 'paste_code') state = 'awaiting';
	switch (state) {
		case 'starting':
			return { entry: undefined, pending: true };
		case 'awaiting':
			entry.attempt = attempt(
				agent,
				{ url: URLS[agent], device_code: agent === 'codex' ? 'ABCD-EFGHI' : undefined },
				now
			);
			return { entry, pending: false };
		case 'code-incomplete':
			entry.attempt = attempt(agent, { url: URLS[agent], last_error: 'code_incomplete' }, now);
			return { entry, pending: false };
		case 'checking':
			entry.attempt = attempt(agent, { state: 'verifying' }, now);
			return { entry, pending: false };
		case 'done':
			entry.login = 'logged_in';
			entry.attempt = attempt(agent, { state: 'done' }, now);
			return { entry, pending: false };
		case 'code-refused':
			entry.attempt = attempt(agent, { state: 'failed', error_code: 'code_rejected' }, now);
			return { entry, pending: false };
		case 'needs-terminal':
			entry.attempt = attempt(agent, { state: 'failed', error_code: 'unexpected_screen' }, now);
			return { entry, pending: false };
		case 'expired':
			entry.attempt = attempt(agent, { state: 'expired' }, now);
			return { entry, pending: false };
		case 'rate-limited':
			return { entry, pending: false, requestError: 'login_rate_limited' };
		case 'lost':
			return { entry, pending: false, requestError: 'attempt_lost' };
		case 'offline':
			return { entry, pending: false, requestError: '' };
	}
}

/** Six agents installed, one in each row state. */
export function mixedAgents(now: number): AgentLogin[] {
	return [
		{ ...base('claude'), login: 'logged_in' },
		{ ...base('codex'), attempt: attempt('codex', {}, now) },
		{ ...base('agy'), login: 'not_logged_in', login_source: 'turn' },
		{ ...base('gemini'), flow: 'secret', secret_names: ['GEMINI_API_KEY'], login: 'unknown' },
		{ ...base('opencode'), flow: 'secret', login: 'unknown' },
		{ ...base('pi'), flow: 'secret', login: 'unknown', installed: false }
	];
}

/** A new machine: nothing logged in yet. */
export function freshAgents(): AgentLogin[] {
	return [base('claude'), base('codex'), base('agy')];
}

/** A machine whose status commands could not say. */
export function unknownAgents(): AgentLogin[] {
	return [
		{ ...base('claude'), login: 'unknown' },
		{ ...base('codex'), login: 'unknown' }
	];
}
