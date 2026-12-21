// Agent logins: what a row and the login dialog show for each state the
// daemon reports (docs/interfaces/workspace-agent-logins.md, DECISIONS
// I-2610). Plain
// functions, so the dialog, the rows, the preview route (/design/agent-login)
// and the tests read one set of rules.
import type {
	AgentKind,
	AgentLogin,
	AgentLoginAttempt,
	AgentLoginAttemptState,
	Turn
} from './types';

export type AgentLoginRowState =
	| 'not_installed'
	| 'logged_in'
	| 'not_logged_in'
	| 'unknown'
	| 'secret'
	| 'in_progress';

/** What the dialog draws. `closed` is a cancelled attempt: the dialog goes away. */
export type AgentLoginView =
	| 'starting'
	| 'paste_code'
	| 'device_code'
	| 'checking'
	| 'done'
	| 'failed'
	| 'expired'
	| 'closed';

const LIVE: readonly AgentLoginAttemptState[] = [
	'starting',
	'awaiting_user',
	'submitting',
	'verifying'
];

export function isLiveAttempt(attempt: Pick<AgentLoginAttempt, 'state'> | null | undefined): boolean {
	return !!attempt && LIVE.includes(attempt.state);
}

export function agentLoginRowState(entry: AgentLogin): AgentLoginRowState {
	if (!entry.installed) return 'not_installed';
	if (entry.flow === 'secret') return 'secret';
	if (isLiveAttempt(entry.attempt)) return 'in_progress';
	return entry.login;
}

/** Whether repose can run this agent's login: installed, and not a secret-only agent. */
export function canLogIn(entry: AgentLogin): boolean {
	return entry.installed && entry.flow !== 'secret';
}

/**
 * The CLI's name as login copy says it: the product the person logs in to,
 * which for some agents is longer than the daemon's picker label.
 */
const CLI_NAMES: Partial<Record<AgentKind, string>> = {
	claude: 'Claude Code',
	codex: 'Codex',
	agy: 'Antigravity CLI',
	gemini: 'Gemini CLI'
};

export function agentCliName(agent: AgentKind | undefined, fallback?: string): string {
	return (agent && CLI_NAMES[agent]) || fallback || agent || '';
}

/**
 * The line under the login dialog's title, in the paste and the device-code
 * flow alike: what repose does in this login, in the owner's terms and the
 * wording the owner picked (2026-12-21). "We" is repose and "you" is the
 * person; nothing else is a subject. It claims three things and no more: we
 * only work the official CLI, we call no sign-in API, and we never read or
 * save credentials. It says nothing about the code, which does pass through
 * repose to the CLI.
 */
export function loginTrustLine(name: string): string {
	return `We only work the official ${name} for you, like a puppet. We call no sign-in API and never read or save your credentials.`;
}

/** The action's name wherever the agent is not already named beside it. */
export function loginActionLabel(label: string): string {
	return `Log in to ${label}`;
}

/**
 * The dialog's view for an agent as the daemon last reported it. `pending`
 * is the dialog's own start request in flight, before any attempt exists.
 */
export function agentLoginView(
	entry: AgentLogin | undefined,
	pending: boolean
): AgentLoginView {
	const attempt = entry?.attempt;
	if (!attempt) {
		if (pending) return 'starting';
		// No attempt on record: the daemon dropped it (a restart, or ten
		// minutes after it ended). Logged in is still worth saying.
		return entry?.login === 'logged_in' ? 'done' : 'closed';
	}
	switch (attempt.state) {
		case 'starting':
			return 'starting';
		case 'awaiting_user':
			return entry.flow === 'device_code' || attempt.needs_code === false
				? 'device_code'
				: 'paste_code';
		case 'submitting':
		case 'verifying':
			return 'checking';
		case 'done':
			return 'done';
		case 'failed':
			return 'failed';
		case 'expired':
			return 'expired';
		case 'cancelled':
			return 'closed';
	}
}

/**
 * The list keeps an attempt's id, state and times and drops what only the
 * open dialog may hold: the sign-in URL and the device code.
 */
export function withoutAttemptSecrets(entry: AgentLogin): AgentLogin {
	if (!entry.attempt) return entry;
	const { url: _url, device_code: _code, ...attempt } = entry.attempt;
	void _url;
	void _code;
	return { ...entry, attempt };
}

/** The code as the CLI takes it: one line of printable ASCII, 1 to 2048 bytes. */
export function cleanLoginCode(raw: string): string {
	return raw.trim();
}

export function isValidLoginCode(raw: string): boolean {
	const code = cleanLoginCode(raw);
	return code.length >= 1 && code.length <= 2048 && /^[\x20-\x7e]+$/.test(code);
}

/** Whole minutes left, rounded up; 0 once the time has passed. */
export function minutesLeft(expiresAt: string | undefined, now: number): number | undefined {
	if (!expiresAt) return undefined;
	const end = Date.parse(expiresAt);
	if (Number.isNaN(end)) return undefined;
	return Math.max(0, Math.ceil((end - now) / 60_000));
}

export function timeLeftLabel(expiresAt: string | undefined, now: number): string {
	const min = minutesLeft(expiresAt, now);
	if (min === undefined) return '';
	if (min <= 1) return 'Under a minute left';
	return `${min} minutes left`;
}

/** The CLI's own login command, for the one fallback a failed login names: a terminal. */
const LOGIN_COMMANDS: Partial<Record<AgentKind, string>> = {
	claude: 'claude auth login',
	codex: 'codex login',
	agy: 'agy'
};

export interface LoginFailure {
	/** One sentence with "we" or "you" as its subject, and no word about how repose runs the login. */
	say: string;
	/** The command to run in a terminal instead, where that is the way through. */
	run?: string;
	/** Whether a new attempt can get further. */
	retry: boolean;
}

/** What a failed attempt says, by its `error_code`. */
export function attemptFailure(
	errorCode: string | undefined,
	label: string,
	agent?: AgentKind
): LoginFailure {
	switch (errorCode) {
		case 'code_rejected':
			return { say: `We could not log you in to ${label} with that code.`, retry: true };
		case 'unexpected_screen':
			return {
				say: `We could not log you in to ${label} from here.`,
				run: agent && LOGIN_COMMANDS[agent],
				retry: true
			};
		case 'still_not_logged_in':
			return { say: `We still find you logged out of ${label}.`, retry: true };
		case 'cli_exited':
			return { say: `We could not finish your ${label} login.`, retry: true };
		case 'start_failed':
		default:
			return { say: `We got no sign-in page from ${label}.`, retry: true };
	}
}

/**
 * What a refused request says, by the daemon's `code`. `attempt_lost` is the
 * dialog's own: the machine no longer has the attempt it was showing. Any
 * other value, an empty one included, is a request that got no answer.
 */
export function requestFailure(
	code: string | undefined,
	label: string,
	agent?: AgentKind
): LoginFailure {
	switch (code) {
		case 'daemon_restarting':
			return { say: 'We are updating the machine. Try again in a moment.', retry: true };
		case 'login_rate_limited':
			return { say: 'You started too many logins. Wait 10 minutes, then try again.', retry: false };
		case 'tmux_unavailable':
			return {
				say: `We cannot log you in to ${label} from this machine.`,
				run: agent && LOGIN_COMMANDS[agent],
				retry: false
			};
		case 'agent_not_installed':
			return { say: `You do not have ${label} on this machine.`, retry: false };
		case 'login_flow_unsupported':
			return { say: `You give ${label} an API key in your secrets.`, retry: false };
		case 'invalid_code':
			return { say: 'We could not read that as a code. Copy it again from the sign-in page.', retry: false };
		case 'attempt_lost':
			return { say: 'We lost this login on the machine.', retry: true };
		default:
			return { say: 'We could not reach the machine.', retry: true };
	}
}

/**
 * Codes a code post can meet when the code already arrived: the desktop app
 * re-sends a request whose first delivery it could not confirm. The dialog
 * asks the machine where the attempt stands and shows no error for these.
 */
export function isRedeliveredCode(code: string | undefined): boolean {
	return code === 'not_awaiting_code' || code === 'no_attempt' || code === 'attempt_mismatch';
}

/** One line by the code field while the CLI asks for the code again. */
export function codeProblem(lastError: string | undefined): string {
	return lastError === 'code_incomplete'
		? 'You pasted part of the code. Copy all of it, then paste again.'
		: '';
}

/**
 * The start screen's step: shown while no installed agent is logged in and
 * at least one says it is not. An unknown state never nags, and neither does
 * a machine that has already answered a turn: someone who works with a
 * secret-only agent reads `unknown` for it for good.
 */
export function needsLoginStep(agents: readonly AgentLogin[], machineHasAnswered = false): boolean {
	if (machineHasAnswered) return false;
	const installed = agents.filter((a) => a.installed);
	if (installed.some((a) => a.login === 'logged_in')) return false;
	return installed.some((a) => canLogIn(a) && a.login === 'not_logged_in');
}

/** The agents the start screen and the palette offer a login for. */
export function loginChoices(agents: readonly AgentLogin[]): AgentLogin[] {
	return agents.filter((a) => canLogIn(a) && a.login !== 'logged_in');
}

/** The agent a failed turn ran, when it failed because that agent is logged out. */
export function turnLoginAgent(
	turn: Pick<Turn, 'error_code' | 'agent'>,
	threadAgent: AgentKind | undefined
): AgentKind | undefined {
	if (turn.error_code !== 'not_logged_in') return undefined;
	return turn.agent ?? threadAgent;
}

/**
 * A logged-out turn's text with the CLI's login error cut: the login card
 * stands in its place. A turn that did no work before failing shows no text;
 * one that did keeps what came before the error line.
 */
export function withoutLoginError(text: string, turnDidWork: boolean): string {
	if (!turnDidWork) return '';
	const at = text.search(/(^|\n)Error:/);
	return at < 0 ? text : text.slice(0, at).trimEnd();
}

/** `sessionStorage` key: which login dialog this tab had open, so a reload can show it again. Holds a machine and an agent name, nothing else. */
export const AGENT_LOGIN_OPEN_KEY = 'repose-agent-login-open';

export interface AgentLoginOpenMarker {
	machine: string;
	agent: AgentKind;
}

export function parseOpenMarker(raw: string | null | undefined): AgentLoginOpenMarker | undefined {
	if (!raw) return undefined;
	try {
		const v: unknown = JSON.parse(raw);
		if (!v || typeof v !== 'object') return undefined;
		const o = v as Record<string, unknown>;
		if (typeof o.machine !== 'string' || typeof o.agent !== 'string') return undefined;
		return { machine: o.machine, agent: o.agent as AgentKind };
	} catch {
		return undefined;
	}
}
