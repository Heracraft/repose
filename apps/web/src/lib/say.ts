// The rules and the words for a message to a project's agent (`repose
// say`, DECISIONS I-1144, I-1146, I-1162; docs/interfaces/api.md
// "Messages for an agent"). A leaf module, as $lib/busyAgents.ts is,
// pinned against the Go source by say.test.ts.
//
// Why the words live here and not at the call site: the api passes the
// machine's own refusal through where it names the agent windows
// (internal/api/http/say.go, sayErr), and the machine's sentence names a
// CLI flag (internal/guestd/sample/say.go: "Name one with --agent").
// A browser must never read that, so every refusal this feature can get
// has a sentence of its own here.
import { ApiError } from '$lib/api/errors';

/** The longest message, internal/api/say/say.go's TextCap. */
export const TEXT_CAP = 4 << 10;

/**
 * A problem with a message as the page shows it: one sentence, and the
 * command that solves it when there is one, which the page shows as code
 * with a Copy button under the sentence (rv-web P2-3) rather than in it.
 */
export interface SayProblem {
	text: string;
	command?: string;
}

/**
 * The dashboard's words for a refusal of POST /projects/:id/say, by
 * `detail.reason` (internal/api/http/say.go's sayErr; api.md). undefined
 * for anything else, which the call site reports the way it reports any
 * other api error.
 */
export function sayRefusal(err: unknown): SayProblem | undefined {
	if (!(err instanceof ApiError)) return undefined;
	switch (err.detail?.reason) {
		case 'text_too_long':
			return { text: 'A message is at most 4 KB.' };
		case 'not_running':
			return { text: 'The machine is not running.' };
		case 'machine_unreachable':
			return { text: 'The machine did not take the message.' };
		case 'no_agent':
			// A Claude Code with no terminal whose hooks gave no inbox
			// socket is refused in the machine's words, which name no flag
			// (cr-say second pass P3-d).
			if (RUNS_OUTSIDE.test(err.message ?? '')) return machineProblem(err.message);
			return { text: 'That agent is no longer running on this machine.' };
		case 'several_agents':
			return { text: 'The machine runs more than one agent now. Reload the page.' };
		case 'at_dialog':
			// The machine's sentence names the dialog and the one command
			// that reaches it, `repose attach NAME -w WINDOW`, and no flag
			// of say's (internal/guestd/sample/say.go atDialog, I-1764):
			// the dashboard has no terminal to answer a dialog in, and no
			// way to type into one (I-1784).
			return (
				machineProblem(err.message) ?? {
					text: 'The agent is waiting on a dialog in its terminal, so the message was not typed.'
				}
			);
		case 'headless_trigger':
			// The machine's sentence names the working headless trigger run
			// and carries no CLI flags (I-2782).
			return (
				machineProblem(err.message) ?? {
					text: 'A headless trigger is running and takes no messages.'
				}
			);
		default:
			return undefined;
	}
}

/**
 * Why a message in the thread failed, from GET /says's `reason` and
 * `detail` (I-1784, amending I-1604), in the past, as history reads; the
 * line under it says "Not delivered:" before this. undefined when the api
 * said nothing (an older api) or nothing more is worth saying.
 */
export function failedProblem(s: { reason?: string; detail?: string }): SayProblem | undefined {
	switch (s.reason) {
		case 'at_dialog':
		case 'headless_trigger':
		case 'not_prompted':
			// The machine's sentence: a dialog, a working headless trigger,
			// a closed window, a later message, tmux refusing; none names a flag.
			return machineProblem(s.detail);
		case 'no_agent':
			if (RUNS_OUTSIDE.test(s.detail ?? '')) return machineProblem(s.detail);
			return { text: 'No agent was running there.' };
		case 'several_agents':
			return { text: 'Several agents were running and none was picked.' };
		case 'machine_unreachable':
			return { text: 'The machine did not take it.' };
		default:
			return undefined;
	}
}

const RUNS_OUTSIDE = / runs outside a terminal repose can type into\.?$/;

/**
 * The machine's sentence as the page shows it: as the machine wrote it,
 * so an agent's name stays in lower case as everywhere else (rv-web
 * P3-2), one full stop, and a `command` in backticks lifted out to be
 * shown as code ("Answer it with the command below").
 */
export function machineProblem(m: string | undefined): SayProblem | undefined {
	let t = (m ?? '').trim().replace(/\.+$/, '');
	if (!t) return undefined;
	let command: string | undefined;
	const code = t.match(/`([^`]+)`/);
	if (code) {
		command = code[1];
		t = t.replace(code[0], 'the command below');
	}
	t = t.replaceAll('`', '');
	return command ? { text: t + '.', command } : { text: t + '.' };
}

/**
 * A failed message's why, short, for one that is not the latest
 * (rv-web pass 2 P3-5): what was in the way, without the instruction
 * and the command, which only the latest refusal keeps.
 */
export function shortProblem(p: SayProblem): SayProblem {
	const i = p.text.indexOf(', so your message was not typed');
	return { text: i > 0 ? p.text.slice(0, i) + '.' : p.text };
}
