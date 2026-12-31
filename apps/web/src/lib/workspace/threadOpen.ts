// The browser's half of the light view of a thread
// (docs/interfaces/workspace-thread-open.md). The daemon sends the newest turns
// first, leaves long step text out, and sends nothing this page already has.
import type { ThreadDetail, ToolStep, Turn } from './types';

/** So many older turns are asked for at once, at most: the daemon sends what fits. */
export const FILL_CHUNK = 40;
/** So many turns above the oldest one on the page are kept ready. */
export const FILL_AHEAD = 12;

/**
 * What to send as `have`: the turns of `base` that the daemon need not send
 * again. A stub counts: it stays one, and is filled in its own time. Undefined
 * when the copy has a turn that the daemon never sent.
 */
export function heldMark(base: ThreadDetail | undefined): string | undefined {
	const mark = base?.light?.mark;
	if (!base || !mark || !mark.h || mark.n <= 0 || base.turns.length < mark.n) return undefined;
	for (let i = 0; i < mark.n; i += 1) {
		const t = base.turns[i];
		if (t.streaming || t.id.startsWith('opt-')) return undefined;
	}
	return `${mark.n}.${mark.h}`;
}

/** The whole-length thread, from an answer and the copy its `have` named. */
export function spliceLight(incoming: ThreadDetail, base: ThreadDetail | undefined): ThreadDetail {
	const light = incoming.light;
	if (!light) return incoming; // a daemon from before the light view sent it whole
	if (light.from > 0) {
		if (!base || base.turns.length < light.from) return incoming;
		return { ...incoming, turns: [...base.turns.slice(0, light.from), ...incoming.turns] };
	}
	if (!base || light.stubs === 0) return incoming;
	// An older copy of a turn is better than a gap while the new one is on its way.
	const old = new Map(base.turns.map((t) => [t.id, t]));
	return {
		...incoming,
		turns: incoming.turns.map((t) => {
			const had = t.stub ? old.get(t.id) : undefined;
			return had && !had.streaming ? { ...had, index: t.index, stub: true } : t;
		})
	};
}

/**
 * The next older turns to ask for, newest first, as [from, to). `floor` is the
 * oldest turn the page wants; what is older stays on the machine.
 */
export function nextStubs(detail: ThreadDetail, floor = 0): [number, number] | undefined {
	const turns = detail.turns;
	let last = turns.length - 1;
	while (last >= floor && !turns[last].stub) last -= 1;
	if (last < floor || last < 0) return undefined;
	let from = last;
	while (from > floor && turns[from - 1].stub && last - from + 1 < FILL_CHUNK) from -= 1;
	return [from, last + 1];
}

/**
 * Puts fetched turns in place of their stubs. Undefined when the thread is no
 * longer the one they were asked from: a rewind or a rerun came between.
 */
export function fillStubs(
	detail: ThreadDetail,
	from: number,
	turns: readonly Turn[]
): ThreadDetail | undefined {
	if (turns.some((t, i) => detail.turns[from + i]?.id !== t.id)) return undefined;
	const next = detail.turns.slice();
	turns.forEach((t, i) => {
		if (next[from + i].stub) next[from + i] = t;
	});
	return { ...detail, turns: next };
}

export function wantsText(step: ToolStep): boolean {
	return Boolean(step.omitted && !step.omitted.loaded) || Boolean(step.substeps?.some(wantsText));
}

export function turnWantsText(turn: Turn): boolean {
	return Boolean(turn.stub) || turn.steps.some(wantsText);
}

/** True when every word of the thread is here, as search needs it. */
export function isWhole(detail: ThreadDetail): boolean {
	return !detail.turns.some(turnWantsText);
}

function withText(step: ToolStep, from: ToolStep | undefined): ToolStep {
	const substeps = step.substeps?.some(wantsText)
		? step.substeps.map((s) => withText(s, from?.substeps?.find((f) => f.id === s.id)))
		: step.substeps;
	const o = step.omitted;
	if (!o || o.loaded || !from || wantsText({ ...from, substeps: undefined })) {
		return substeps === step.substeps ? step : { ...step, substeps };
	}
	const text: Partial<Record<string, unknown>> = {};
	for (const f of o.fields) text[f] = (from as unknown as Record<string, unknown>)[f];
	return { ...step, ...text, substeps, omitted: { ...o, loaded: true } };
}

/** Gives a light turn the long text of the same turn sent whole. */
export function withTurnText(turn: Turn, whole: Turn | undefined): Turn {
	if (!whole || whole.id !== turn.id || !turn.steps.some(wantsText)) return turn;
	const byId = new Map(whole.steps.map((s) => [s.id, s]));
	return { ...turn, steps: turn.steps.map((s) => withText(s, byId.get(s.id))) };
}

/**
 * Keeps text that was loaded for `existing` when the same turn comes again
 * light: a step that a person has open must not go blank. A step whose size
 * differs has other text now, and is read again.
 */
export function keepLoadedText(turn: Turn, existing: Turn | undefined): Turn {
	if (!existing || existing === turn || !turn.steps.some(wantsText)) return turn;
	const size = new Map(turn.steps.map((s) => [s.id, s.omitted?.bytes]));
	const steps = existing.steps.filter(
		(s) => !s.omitted || s.omitted.bytes === size.get(s.id) || size.get(s.id) === undefined
	);
	return withTurnText(turn, { ...existing, steps });
}

function lightStep(step: ToolStep): ToolStep {
	const substeps = step.substeps?.map(lightStep);
	if (!step.omitted?.loaded) return substeps ? { ...step, substeps } : step;
	const next = { ...step, substeps } as ToolStep & Record<string, unknown>;
	for (const f of step.omitted.fields) delete next[f];
	next.omitted = { ...step.omitted, loaded: undefined };
	return next;
}

/** The copy to save for the next open: without text that was loaded on demand. */
export function toLight(detail: ThreadDetail): ThreadDetail {
	return {
		...detail,
		turns: detail.turns.map((t) => (t.steps.some((s) => s.omitted) ? { ...t, steps: t.steps.map(lightStep) } : t))
	};
}

/** Bytes of step text that a turn came without. */
export function leftOut(steps: readonly ToolStep[]): number {
	let n = 0;
	for (const s of steps) {
		if (s.omitted && !s.omitted.loaded) n += s.omitted.bytes;
		if (s.substeps) n += leftOut(s.substeps);
	}
	return n;
}
