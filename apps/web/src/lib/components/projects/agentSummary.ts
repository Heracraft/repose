// A project's agents as one line says them (council r1): each agent once,
// with the state that matters most across its sessions, so "claude
// working" reads at a glance where a 6px dot alone did not. Asking beats
// working, working beats a plain run, and a run beats idle. The kinds come
// out in that order too (I-2615), so a row that shows one or two of them
// shows the ones that matter, whatever order the machine listed them in.
import type { AgentSignal } from '$lib/api/types';

const RANK: Record<string, number> = { question: 4, needs_input: 4, working: 3, running: 2 };
const rank = (state: string) => RANK[state] ?? 1;

export interface AgentLine {
	agent: string;
	state: string;
	/** How many sessions of this agent run. */
	sessions: number;
}

export function agentSummary(agents: AgentSignal[] = []): AgentLine[] {
	const out: AgentLine[] = [];
	for (const a of agents) {
		const have = out.find((l) => l.agent === a.agent);
		if (!have) out.push({ agent: a.agent, state: a.state, sessions: 1 });
		else {
			have.sessions += 1;
			if (rank(a.state) > rank(have.state)) have.state = a.state;
		}
	}
	// Array.sort is stable: kinds of one rank keep the machine's order.
	return out.sort((a, b) => rank(b.state) - rank(a.state));
}

/**
 * The agents as a phone's row says them (I-2615): the first `shown` kinds
 * by name and "+N" for the kinds left over ("claude +1"), so ten sessions
 * of one agent are its name once. '' with no agent.
 */
export function agentsFact(agents: AgentSignal[] = [], shown = 1): string {
	const lines = agentSummary(agents);
	const names = lines
		.slice(0, shown)
		.map((l) => l.agent)
		.join(', ');
	const more = lines.length - shown;
	return more > 0 ? `${names} +${more}` : names;
}

/** The word after an agent's name: "working", "idle", "asks"; '' when the api says nothing more. */
export function agentWord(state: string, asked = false): string {
	if (asked || state === 'question') return 'asks';
	if (state === 'needs_input') return 'needs input';
	if (state === 'working') return 'working';
	if (state === 'running') return '';
	return 'idle';
}
