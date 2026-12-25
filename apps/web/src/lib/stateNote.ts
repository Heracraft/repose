import type { Project } from './api/types';
import { parkedText, restingWaitText } from './answering';
import { notFrozenText } from './frozen';

export type StateNoteKind = 'resting-waits' | 'not-frozen' | 'parked';

export interface StateNote {
	kind: StateNoteKind;
	text: string;
}

function ensurePeriod(s: string): string {
	return /[.!?]$/.test(s) ? s : `${s}.`;
}

function tighten(s: string, stripPrefix: RegExp, stripSuffix?: RegExp): string {
	let out = s.replace(stripPrefix, '');
	if (stripSuffix) out = out.replace(stripSuffix, '.');
	out = out.trim();
	if (!out) return '';
	out = out.charAt(0).toUpperCase() + out.slice(1);
	return ensurePeriod(out);
}

/**
 * Compact state notes for the Projects list tooltip (I-2743, amending
 * I-1682 and I-2022). Strips redundant state prefixes that already sit
 * beside the icon ("Frozen: ", "Paused, ") while keeping MachineCard's
 * full sentences intact in answering.ts and frozen.ts.
 */
export function stateNotes(
	p: Pick<Project, 'state' | 'resting' | 'parked' | 'host_name'>
): StateNote[] {
	const out: StateNote[] = [];

	const waits = restingWaitText(p);
	if (waits) {
		out.push({
			kind: 'resting-waits',
			text: tighten(waits, /^Frozen:\s*/)
		});
	}

	const notFrozen = notFrozenText(p);
	if (notFrozen) {
		out.push({
			kind: 'not-frozen',
			text: tighten(notFrozen, /^Paused,\s*/, /,\s*so repose keeps it paused\.$/)
		});
	}

	const parked = parkedText(p);
	if (parked) {
		out.push({
			kind: 'parked',
			text: ensurePeriod(parked)
		});
	}

	return out;
}
