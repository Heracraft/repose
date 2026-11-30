// Agents waiting at a prompt in their own terminal (`needs_input`) on
// running machines. A permission prompt notifies nobody (DECISIONS
// I-1744), so the dashboard draws the eye to it as to a question: the
// Questions page lists it under "Waiting on you", and the rail's count,
// the page title's "(N)" and the project's amber dot count it. An agent
// with a question pending on that project is the question's, not a
// second wait (AgentsCard's rule: same agent, or same window).
import type { Project, Question } from './api/types';

export interface PromptWait {
	project: Project;
	/** The window the agent runs in, else the agent's name. */
	name: string;
}

export function promptWaits(projects: Project[], pending: Question[]): PromptWait[] {
	const out: PromptWait[] = [];
	for (const p of projects) {
		if (p.state !== 'running') continue;
		const asks = pending.filter((q) => q.state === 'pending' && q.project_id === p.id);
		for (const a of p.signals?.agents ?? []) {
			if (a.state !== 'needs_input') continue;
			if (asks.some((q) => q.agent === a.agent || (!!q.window && q.window === a.window))) continue;
			out.push({ project: p, name: a.window || a.agent });
		}
	}
	return out;
}
