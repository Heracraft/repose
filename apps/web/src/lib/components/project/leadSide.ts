// Which of Threads and Messages a person last chose on a project's
// Overview, when its machine has both (DECISIONS I-2615). Kept in this
// browser only, as Messages keeps the agents it has seen: one key, the
// newest 50 projects.
export type LeadSide = 'threads' | 'messages';

const KEY = 'repose.lead';
const KEPT = 50;

function all(): [string, unknown][] {
	try {
		const v = JSON.parse(localStorage.getItem(KEY) ?? '{}');
		return v && typeof v === 'object' ? Object.entries(v) : [];
	} catch {
		return [];
	}
}

export function readSide(projectId: string): LeadSide | undefined {
	const v = all().find(([id]) => id === projectId)?.[1];
	return v === 'threads' || v === 'messages' ? v : undefined;
}

export function writeSide(projectId: string, side: LeadSide): void {
	const rest = all()
		.filter(([id]) => id !== projectId)
		.slice(-(KEPT - 1));
	try {
		localStorage.setItem(KEY, JSON.stringify(Object.fromEntries([...rest, [projectId, side]])));
	} catch {
		// A browser that keeps nothing opens on Threads each time.
	}
}
