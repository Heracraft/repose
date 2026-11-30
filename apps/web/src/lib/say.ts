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
 * The dashboard's sentence for a refusal of POST /projects/:id/say, by
 * `detail.reason` (internal/api/http/say.go's sayErr; api.md). undefined
 * for anything else, which the call site reports the way it reports any
 * other api error.
 */
export function sayRefusal(err: unknown): string | undefined {
	if (!(err instanceof ApiError)) return undefined;
	switch (err.detail?.reason) {
		case 'text_too_long':
			return 'A message is at most 4 KB.';
		case 'not_running':
			return 'The machine is not running.';
		case 'machine_unreachable':
			return 'The machine did not take the message.';
		case 'no_agent':
			// A Claude Code with no terminal whose hooks gave no inbox
			// socket is refused in the machine's words, which name no flag
			// (cr-say second pass P3-d); the agents list says nothing of the
			// inbox, so the box can pick it.
			if (/ runs outside a terminal repose can type into\.?$/.test(err.message ?? ''))
				return machineSentence(err.message);
			return 'That agent is no longer running on this machine.';
		case 'several_agents':
			return 'The machine runs more than one agent now. Reload the page.';
		case 'at_dialog':
			// The machine's sentence names the dialog and the one command
			// that reaches it, `repose attach NAME -w WINDOW`, and no flag
			// of say's (internal/guestd/sample/say.go atDialog, I-1764):
			// the dashboard has no terminal to answer a dialog in.
			return (
				machineSentence(err.message) ??
				'The agent is waiting on a dialog in its terminal, so the message was not typed.'
			);
		default:
			return undefined;
	}
}

/** The machine's sentence as the page shows it: capitalised, no backticks, one full stop. */
function machineSentence(m: string | undefined): string | undefined {
	const t = (m ?? '').replaceAll('`', '').trim().replace(/\.+$/, '');
	if (!t) return undefined;
	return t[0].toUpperCase() + t.slice(1) + '.';
}
