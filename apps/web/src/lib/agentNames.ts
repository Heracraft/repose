// How the dashboard names a running agent to a person (DECISIONS I-1784,
// rv-web P2-1): an agent in a terminal by its window, as `repose ps` does;
// one outside any terminal (Claude Desktop's, I-1676) by its agent's name,
// and, when another agent with no terminal has the same name, by when its
// process started, which the machine reports (`started_at`). agent_id is
// what a message is addressed by, never a name a person reads. The
// session's folder and its title are not used: the privacy policy says
// file paths are never recorded, and a title is made from a prompt.
import { noTerminal, type AgentSignal } from '$lib/api/types';
import { clockTime, dayLabel } from '$lib/format';

const pad2 = (n: number) => String(n).padStart(2, '0');

/** "started 09:12", "started yesterday 09:12", "started Thu 9 Oct 09:12"; with seconds when asked. */
export function startedWords(iso: string, now = new Date(), seconds = false): string {
	const d = new Date(iso);
	const t = clockTime(iso) + (seconds ? `:${pad2(d.getSeconds())}` : '');
	const day = dayLabel(iso, now);
	if (day === 'Today') return `started ${t}`;
	return `started ${day === 'Yesterday' ? 'yesterday' : day} ${t}`;
}

/**
 * What tells agent `a` apart from the others with no terminal and the
 * same name, or '' when nothing has to: "started 09:12" (with seconds
 * when two started in the same minute), or "1", "2" in the machine's
 * order when its start is not known (a machine from before I-1784).
 */
export function startedTag(a: AgentSignal, agents: AgentSignal[], now = new Date()): string {
	if (!noTerminal(a)) return '';
	const twins = agents.filter((x) => noTerminal(x) && x.agent === a.agent);
	if (twins.length < 2) return '';
	if (!a.started_at) return String(twins.indexOf(a) + 1);
	const words = startedWords(a.started_at, now);
	const clash = twins.some(
		(x) => x !== a && x.started_at && startedWords(x.started_at, now) === words
	);
	return clash ? startedWords(a.started_at, now, true) : words;
}

/** The name of `a` among `agents`: its window, or "claude", or "claude (started 09:12)". */
export function agentName(a: AgentSignal, agents: AgentSignal[], now = new Date()): string {
	if (!noTerminal(a)) return a.window || a.agent;
	const tag = startedTag(a, agents, now);
	return tag ? `${a.agent} (${tag})` : a.agent;
}

/** Each agent with no terminal's name, by agent_id, for the thread's items. */
export function namesById(agents: AgentSignal[], now = new Date()): Map<string, string> {
	const out = new Map<string, string>();
	for (const a of agents)
		if (noTerminal(a) && a.agent_id) out.set(a.agent_id, agentName(a, agents, now));
	return out;
}
