// A connector's grant history, one row per grant someone gave and one per
// machine run for the grants nobody gave by hand: App mode's automatic
// GitHub grants and a standing grant's renewals (DECISIONS I-1910).

import type { ConnectorGrant } from '$lib/api/types';

/** One history row: its first grant names the project, scope and source;
 * the span runs from that grant's start to the last one's end. */
export interface HistoryRow {
	first: ConnectorGrant;
	starts_at: string;
	ended_at?: string;
	end_reason?: string;
}

/** The ends that close a machine run: the machine stopped, was destroyed
 * or restored, or the connector went. */
const RUN_ENDS = new Set(['stopped', 'destroyed', 'restored', 'disconnected']);

const folds = (g: ConnectorGrant) => g.granted_via === 'automatic' || g.granted_via === 'standing';

/** historyRows folds ended grants (any order) into rows, newest end first. */
export function historyRows(past: ConnectorGrant[]): HistoryRow[] {
	const byStart = [...past].sort((a, b) => a.starts_at.localeCompare(b.starts_at));
	const rows: HistoryRow[] = [];
	const open = new Map<string, HistoryRow>();
	for (const g of byStart) {
		const key = `${g.project_id}|${g.guest_id}|${g.granted_via}`;
		const run = folds(g) ? open.get(key) : undefined;
		if (run) {
			run.ended_at = g.ended_at;
			run.end_reason = g.end_reason;
		} else {
			const row = {
				first: g,
				starts_at: g.starts_at,
				ended_at: g.ended_at,
				end_reason: g.end_reason
			};
			rows.push(row);
			if (folds(g)) open.set(key, row);
		}
		if (RUN_ENDS.has(g.end_reason ?? '')) open.delete(key);
	}
	const end = (r: HistoryRow) => r.ended_at ?? r.starts_at;
	return rows.sort((a, b) => end(b).localeCompare(end(a)));
}
