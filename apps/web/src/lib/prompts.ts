// Agents waiting at a prompt in their own terminal (`needs_input`) on
// running machines. A permission prompt notifies nobody (DECISIONS
// I-1744), so the dashboard draws the eye to it as to a question: the
// Questions page lists it under "Waiting on you", and the rail's count,
// the page title's "(N)" and the project's amber dot count it. An agent
// with a question pending on that project is the question's, not a
// second wait (AgentsCard's rule: same agent, or same window).
//
// An agent outside any terminal (Claude Desktop's, a Remote Control
// session, I-1676, I-1772) is answered in Messages only when a message
// can reach it: a Claude Code with an inbox (I-1766). Any other one is
// listed with where to answer instead (review F4).
import { noTerminal, type Project, type Question } from './api/types';
import { sayKey, sayable } from './thread';

export interface PromptWait {
	project: Project;
	/** The window the agent runs in, else the agent's name. */
	name: string;
	/**
	 * Whether it runs outside any terminal: the row reads "claude (no
	 * terminal)", as `repose status` does (I-1678), so a window named
	 * claude and Desktop's claude are two rows a reader can tell apart.
	 */
	outside: boolean;
	/** The Messages box's key for the agent (thread.ts sayKey). */
	to: string;
	/** Whether a message from the box can reach it. */
	reachable: boolean;
}

export function promptWaits(projects: Project[], pending: Question[]): PromptWait[] {
	const out: PromptWait[] = [];
	for (const p of projects) {
		if (p.state !== 'running') continue;
		const asks = pending.filter((q) => q.state === 'pending' && q.project_id === p.id);
		for (const a of p.signals?.agents ?? []) {
			if (a.state !== 'needs_input') continue;
			if (asks.some((q) => q.agent === a.agent || (!!q.window && q.window === a.window))) continue;
			out.push({
				project: p,
				name: a.window || a.agent,
				outside: noTerminal(a),
				to: sayKey(a),
				reachable: sayable(a)
			});
		}
	}
	return out;
}
