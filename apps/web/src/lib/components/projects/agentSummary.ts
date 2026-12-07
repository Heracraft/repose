// A project's agents as one line says them (council r1): each agent once,
// with the state that matters most across its sessions, so "claude
// working" reads at a glance where a 6px dot alone did not. Asking beats
// working, working beats a plain run, and a run beats idle.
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
	return out;
}

/** The word after an agent's name: "working", "idle", "asks"; '' when the api says nothing more. */
export function agentWord(state: string, asked = false): string {
	if (asked || state === 'question') return 'asks';
	if (state === 'needs_input') return 'needs input';
	if (state === 'working') return 'working';
	if (state === 'running') return '';
	return 'idle';
}
