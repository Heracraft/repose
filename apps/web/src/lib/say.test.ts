import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { ApiError } from '$lib/api/errors';
import { TEXT_CAP, failedProblem, machineProblem, sayRefusal, shortProblem } from './say';

const repo = join(__dirname, '..', '..', '..', '..');
const guestSource = readFileSync(join(repo, 'internal', 'guestd', 'sample', 'say.go'), 'utf8');
const apiSource = readFileSync(join(repo, 'internal', 'api', 'http', 'say.go'), 'utf8');
const serviceSource = readFileSync(join(repo, 'internal', 'api', 'say', 'say.go'), 'utf8');

/** The seven refusal reasons internal/api/http/say.go's sayErr can send. */
const REASONS = [
	'text_too_long',
	'not_running',
	'machine_unreachable',
	'no_agent',
	'several_agents',
	'at_dialog',
	'headless_trigger'
] as const;

function refusal(reason: string, code = 'conflict'): ApiError {
	return new ApiError(
		{ code: code as ApiError['code'], message: 'the api said something else', detail: { reason } },
		code === 'invalid' ? 400 : 409,
		null
	);
}

describe('sayRefusal', () => {
	it('owns a sentence for every reason the api can send', () => {
		for (const reason of REASONS) {
			const text = sayRefusal(
				refusal(reason, reason === 'several_agents' ? 'invalid' : 'conflict')
			)?.text;
			expect(text, reason).toBeTruthy();
			if (reason === 'at_dialog' || reason === 'headless_trigger') continue;
			expect(text, reason).not.toContain('the api said something else');
		}
	});

	// The api passes the machine's own sentence through where it names the
	// windows, and that sentence names a CLI flag: no refusal shown in a
	// browser may carry one.
	it('never shows a command-line flag', () => {
		for (const reason of REASONS) {
			expect(sayRefusal(refusal(reason, 'invalid'))?.text).not.toContain('--');
		}
	});

	// cr-say P3-5, I-1764: the machine's sentence names the dialog and the
	// command that reaches it; the dashboard has no terminal of its own.
	// rv-web P2-3, P3-2: the command is lifted out to be shown as code with
	// a Copy button, and the window's name keeps its lower case.
	it('passes the machine sentence for a dialog through, its command apart', () => {
		const asked = 'claude is asking you a question in its terminal, so your message was not typed';
		const err = new ApiError(
			{
				code: 'conflict',
				message: `${asked}. Answer it with \`repose attach todo-app -w claude\`, then send the message again`,
				detail: { reason: 'at_dialog' }
			},
			409,
			null
		);
		const p = sayRefusal(err);
		expect(p?.command).toBe('repose attach todo-app -w claude');
		expect(p?.text.startsWith(asked)).toBe(true);
		expect(p?.text).not.toContain('`');
		expect(p?.text).not.toContain('repose attach');
	});

	// cr-say second pass P3-d: a windowless Claude with no inbox is refused
	// in the machine's words, not as an agent that stopped.
	it('says a windowless agent with no inbox runs outside a terminal', () => {
		const said = 'claude runs outside a terminal repose can type into';
		const err = new ApiError(
			{ code: 'conflict', message: said, detail: { reason: 'no_agent' } },
			409,
			null
		);
		expect(sayRefusal(err)).toEqual({ text: `${said}.` });
	});

	// I-2782: a working headless one-shot trigger explains itself rather than
	// claiming no agent is running, and never exposes a CLI flag.
	it('passes the machine sentence for a headless trigger through with no flags', () => {
		const said =
			'Trigger ops-worker is running headless (one-shot) and takes no messages. Fire a new trigger run, or start an interactive agent session to message it';
		const err = new ApiError(
			{ code: 'conflict', message: said, detail: { reason: 'headless_trigger' } },
			409,
			null
		);
		const p = sayRefusal(err);
		expect(p).toEqual({ text: `${said}.` });
		expect(p?.text).not.toContain('--');
		expect(p?.command).toBeUndefined();
		expect(failedProblem({ reason: 'headless_trigger', detail: said })).toEqual({
			text: `${said}.`
		});
	});

	it('leaves anything it does not know to the caller', () => {
		expect(sayRefusal(refusal('something_new'))).toBeUndefined();
		expect(
			sayRefusal(new ApiError({ code: 'internal', message: 'internal error' }, 500, null))
		).toBeUndefined();
		expect(sayRefusal(new Error('offline'))).toBeUndefined();
		expect(sayRefusal(undefined)).toBeUndefined();
	});

	// The reasons are the api's; this fails the day sayErr grows or renames
	// one, which is the day this module needs another sentence.
	it('covers the reasons internal/api/http/say.go sends, and no others', () => {
		// Both shapes sayErr writes a reason in: the map literal, and the
		// `reason` the no_agent / several_agents branch picks.
		const found = new Set(
			[...apiSource.matchAll(/"reason":\s*"(\w+)"|\breason(?:,\s*code)?\s*:?=\s*"(\w+)"/g)].map(
				(m) => m[1] ?? m[2]
			)
		);
		expect([...found].sort()).toEqual([...REASONS].sort());
	});

	// internal/api/http/say.go:sayErr keeps the machine's wording on
	// purpose ("The machine's own sentence is kept where it names the agent
	// windows"), and the machine's wording names --agent. While both are
	// true, every sentence here has to be the dashboard's own.
	it('is load-bearing: the api still passes a sentence naming --agent through', () => {
		expect(guestSource).toContain('Name one with --agent');
		expect(apiSource).toContain('agentErr.Detail');
	});
});

// rv-web P3-2: "Agy is asking…" read as a name; every agent's name is its
// binary's, in lower case, at the start of a sentence too.
describe('machineProblem', () => {
	it('keeps an agent name in lower case and ends with one full stop', () => {
		const said = 'agy has not finished starting';
		expect(machineProblem(`${said}...`)).toEqual({ text: `${said}.` });
		expect(machineProblem('')).toBeUndefined();
	});

	// Pinned to the machine's words (internal/guestd/sample/say.go
	// atDialog): each dialog sentence carries the attach command in
	// backticks, which is what is lifted out.
	it('finds the command in every dialog sentence the machine sends', () => {
		const lines = [...guestSource.matchAll(/Errf\(CodeAtDialog, "([^"]+)"/g)].map((m) => m[1]);
		expect(lines.length).toBeGreaterThanOrEqual(4);
		expect(guestSource).toContain('attach := "`repose attach " + slug + " -w " + window + "`"');
		for (const l of lines) {
			const p = machineProblem(
				l.replace('%s', 'agy').replace('%s', '`repose attach todo-app -w agy`')
			);
			expect(p?.command, l).toBe('repose attach todo-app -w agy');
			expect(p?.text, l).toMatch(/^agy /);
			expect(p?.text, l).not.toContain('`');
			expect(p?.text, l).not.toContain('repose attach');
			// One full stop at the end.
			expect(p?.text, l).toMatch(/[^.]\.$/);
		}
	});
});

// rv-web P3-7, I-1784: a failed message says why after a reload, from
// GET /says's reason and detail.
describe('failedProblem', () => {
	it('says why a message was dropped at the end of a turn', () => {
		const trust =
			'claude is asking whether you trust the folder it started in, so your message was not typed';
		const p = failedProblem({
			reason: 'not_prompted',
			detail: `${trust}. Answer it with \`repose attach todo-app -w claude\`, then send the message again`
		});
		expect(p?.command).toBe('repose attach todo-app -w claude');
		expect(p?.text.startsWith(trust)).toBe(true);
		expect(p?.text).not.toContain('`');
		const closed = 'claude closed before your message went in';
		expect(failedProblem({ reason: 'not_prompted', detail: closed })).toEqual({
			text: `${closed}.`
		});
	});

	it('has words for every reason the list sends, and none with a flag', () => {
		// internal/api/say/say.go listReason.
		const fn = serviceSource.slice(serviceSource.indexOf('func listReason'));
		const body = fn.slice(0, fn.indexOf('\n}\n'));
		const reasons = [...body.matchAll(/return "(\w+)"/g)].map((m) => m[1]);
		expect(reasons.sort()).toEqual(['machine_unreachable', 'no_agent', 'several_agents']);
		for (const reason of [...reasons, 'at_dialog', 'headless_trigger']) {
			const p = failedProblem({
				reason,
				detail: '2 agents are running: claude, codex. Name one with --agent'
			});
			if (reason === 'at_dialog' || reason === 'headless_trigger') continue;
			expect(p?.text, reason).toBeTruthy();
			expect(p?.text, reason).not.toContain('--');
		}
		expect(failedProblem({})).toBeUndefined();
	});
});

// rv-web pass 2 P3-5: an older failed message keeps what was in the way
// and drops the instruction and the command.
describe('shortProblem', () => {
	it('keeps what was in the way, without the instruction or the command', () => {
		expect(
			shortProblem({
				text: 'claude is asking whether you trust the folder it started in, so your message was not typed. Answer it with the command below, then send the message again.',
				command: 'repose attach todo-app -w claude'
			})
		).toEqual({ text: 'claude is asking whether you trust the folder it started in.' });
		expect(shortProblem({ text: 'claude closed before your message went in.' })).toEqual({
			text: 'claude closed before your message went in.'
		});
	});
});

describe('TEXT_CAP', () => {
	it('is internal/api/say/say.go TextCap', () => {
		const m = serviceSource.match(/const TextCap = (\d+) << (\d+)/);
		expect(m).toBeTruthy();
		expect(TEXT_CAP).toBe(Number(m![1]) << Number(m![2]));
		expect(TEXT_CAP).toBe(4096);
	});
});
