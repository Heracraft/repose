import type { PendingApproval, ToolStep, Turn } from './types';
import {
	delegatedSubagentStep,
	isPeerSendToolStep,
	isPeerSpawnToolStep,
	parsePeerWaitStep
} from './relayUi';

export type TurnSegment =
	| { kind: 'steps'; id: string; steps: ToolStep[] }
	| { kind: 'peer_send'; id: string; step: ToolStep }
	| { kind: 'peer_wait'; id: string; step: ToolStep }
	| { kind: 'compaction'; id: string; step: ToolStep }
	| { kind: 'approval'; id: string; approval: PendingApproval }
	| { kind: 'text'; id: string; text: string };

const QUESTION_STEP_RE = /\b(ask[_\s-]?question|askuserquestion|request[_\s-]?user[_\s-]?input)\b/i;

function isRawQuestionToolStep(step: ToolStep): boolean {
	if (step.kind !== 'other') return false;
	return QUESTION_STEP_RE.test((step.label ?? '').trim());
}

export function hasRealAssistantReply(turn: Turn): boolean {
	const trimmed = (turn.assistant_md ?? '').trim();
	if (!trimmed) return false;
	if (!turn.streaming && (trimmed === '...' || trimmed === '…')) return false;
	return true;
}

/** Returns all unique approvals on a turn (chronological `approvals` plus legacy `approval`). */
export function getTurnApprovals(turn: Turn): PendingApproval[] {
	const list = Array.isArray(turn.approvals) ? turn.approvals : [];
	if (list.length === 0) {
		return turn.approval ? [turn.approval] : [];
	}
	const out: PendingApproval[] = [];
	const seen = new Set<string>();
	for (const ap of list) {
		if (ap && ap.id && !seen.has(ap.id)) {
			seen.add(ap.id);
			out.push(ap);
		}
	}
	if (turn.approval && turn.approval.id && !seen.has(turn.approval.id)) {
		out.push(turn.approval);
	}
	return out;
}

export function turnHasApprovalId(turn: Turn, approvalId: string): boolean {
	return getTurnApprovals(turn).some((ap) => ap.id === approvalId);
}

export function turnHasPendingApproval(turn: Turn): boolean {
	return getTurnApprovals(turn).some((ap) => ap.status === 'pending');
}

export function turnHasSettledApproval(turn: Turn): boolean {
	return getTurnApprovals(turn).some((ap) => ap.status !== 'pending');
}

export function turnHasAnyApproval(turn: Turn): boolean {
	return getTurnApprovals(turn).length > 0;
}

function stepMatchesApproval(step: ToolStep, approval: PendingApproval): boolean {
	if (approval.kind === 'questionnaire') {
		return (
			QUESTION_STEP_RE.test(step.label ?? '') ||
			QUESTION_STEP_RE.test(step.summary ?? '') ||
			QUESTION_STEP_RE.test(step.detail ?? '')
		);
	}
	if (approval.kind === 'tool_exec') {
		const cmd = (approval.command ?? '').trim();
		if (cmd && (step.command ?? '').trim() === cmd) {
			return true;
		}
		const tool = (approval.tool_name ?? '').trim().toLowerCase();
		if (tool && (step.label ?? '').trim().toLowerCase() === tool) {
			return true;
		}
		return false;
	}
	if (approval.kind === 'connector_grant') {
		return step.kind === 'grant';
	}
	return false;
}

function findLegacyAnchorStepId(
	orderedSteps: ToolStep[],
	approval: PendingApproval,
	claimedStepIds: Set<string>
): string | null {
	let matchIdx = -1;
	for (let i = orderedSteps.length - 1; i >= 0; i--) {
		const st = orderedSteps[i];
		if (claimedStepIds.has(st.id)) continue;
		if (stepMatchesApproval(st, approval)) {
			matchIdx = i;
			break;
		}
	}
	if (matchIdx < 0) return null;
	// For connector grants without any subsequent work in the same turn, keep the
	// settled chip below the explanatory prose where the pending card sat.
	if (approval.kind === 'connector_grant' && matchIdx === orderedSteps.length - 1) {
		return null;
	}
	const stepId = orderedSteps[matchIdx].id;
	claimedStepIds.add(stepId);
	return stepId;
}

function approvalSignature(turn: Turn): string {
	const aps = getTurnApprovals(turn);
	if (aps.length === 0) return '';
	return aps
		.map((a) => `${a.id}:${a.status}:${a.answer ?? ''}:${Object.keys(a.answers ?? {}).length}`)
		.join('|');
}

const turnSegmentsCache = new WeakMap<
	Turn,
	{
		stepsLen: number;
		blocksLen: number;
		mdLen: number;
		approvalSig: string;
		segments: TurnSegment[];
	}
>();

export function buildTurnSegments(turn: Turn): TurnSegment[] {
	const steps = Array.isArray(turn.steps) ? turn.steps : [];
	const blocks = Array.isArray(turn.blocks) ? turn.blocks : [];
	const mdLen = turn.assistant_md?.length ?? 0;
	const approvalSig = approvalSignature(turn);

	if (!turn.streaming) {
		const cached = turnSegmentsCache.get(turn);
		if (
			cached &&
			cached.stepsLen === steps.length &&
			cached.blocksLen === blocks.length &&
			cached.mdLen === mdLen &&
			cached.approvalSig === approvalSig
		) {
			return cached.segments;
		}
	}

	const allApprovals = getTurnApprovals(turn);
	const approvalById = new Map<string, PendingApproval>();
	for (const ap of allApprovals) {
		approvalById.set(ap.id, ap);
	}

	const blockApprovalIds = new Set<string>();
	for (const blk of blocks) {
		if (blk.kind === 'approval' && blk.approval_id && approvalById.has(blk.approval_id)) {
			blockApprovalIds.add(blk.approval_id);
		}
	}

	const stepById = new Map<string, ToolStep>();
	for (const s of steps) {
		stepById.set(s.id, s);
	}

	// Build the chronological step list as rendered so legacy approvals (persisted
	// before TurnBlock{kind:'approval'}) can anchor right after the step that raised them.
	const orderedSteps: ToolStep[] = [];
	if (blocks.length === 0) {
		orderedSteps.push(...steps);
	} else {
		const seenStepIds = new Set<string>();
		for (const blk of blocks) {
			if (blk.kind === 'step' && blk.step_id) {
				const st = stepById.get(blk.step_id);
				if (st && !seenStepIds.has(st.id)) {
					seenStepIds.add(st.id);
					orderedSteps.push(st);
				}
			}
		}
		for (const s of steps) {
			if (!seenStepIds.has(s.id)) {
				seenStepIds.add(s.id);
				orderedSteps.push(s);
			}
		}
	}

	const anchorAfterStepId = new Map<string, PendingApproval[]>();
	const unanchoredSettled: PendingApproval[] = [];
	const unanchoredPending: PendingApproval[] = [];
	const claimedStepIds = new Set<string>();
	// Duplicate raw Ask question / AskUserQuestion tool steps absorbed by their
	// floated-out questionnaire card so WorkLogFold never shows a redundant
	// "ran 1 tool" entry right above the question/answered row.
	const suppressedStepIds = new Set<string>();

	// 1-to-1 claim raw question tool steps for explicit approval blocks.
	for (let bi = 0; bi < blocks.length; bi++) {
		const blk = blocks[bi];
		if (blk.kind !== 'approval' || !blk.approval_id) continue;
		const ap = approvalById.get(blk.approval_id);
		if (!ap || ap.kind !== 'questionnaire') continue;

		let matchedId: string | null = null;
		for (let j = bi - 1; j >= 0; j--) {
			const prevBlk = blocks[j];
			if (prevBlk.kind === 'approval') break;
			if (prevBlk.kind === 'step' && prevBlk.step_id && !claimedStepIds.has(prevBlk.step_id)) {
				const st = stepById.get(prevBlk.step_id);
				if (st && isRawQuestionToolStep(st)) {
					matchedId = st.id;
					break;
				}
			}
		}
		if (!matchedId) {
			for (let j = bi + 1; j < blocks.length; j++) {
				const nextBlk = blocks[j];
				if (nextBlk.kind === 'approval') break;
				if (nextBlk.kind === 'step' && nextBlk.step_id && !claimedStepIds.has(nextBlk.step_id)) {
					const st = stepById.get(nextBlk.step_id);
					if (st && isRawQuestionToolStep(st)) {
						matchedId = st.id;
						break;
					}
				}
			}
		}
		if (matchedId) {
			claimedStepIds.add(matchedId);
			suppressedStepIds.add(matchedId);
		}
	}

	for (const ap of allApprovals) {
		if (blockApprovalIds.has(ap.id)) continue;
		if (ap.status === 'pending') {
			if (ap.kind === 'questionnaire') {
				for (let i = orderedSteps.length - 1; i >= 0; i--) {
					const st = orderedSteps[i];
					if (claimedStepIds.has(st.id)) continue;
					if (isRawQuestionToolStep(st)) {
						claimedStepIds.add(st.id);
						suppressedStepIds.add(st.id);
						break;
					}
				}
			}
			unanchoredPending.push(ap);
			continue;
		}
		const anchorId = findLegacyAnchorStepId(orderedSteps, ap, claimedStepIds);
		if (anchorId) {
			const anchoredStep = stepById.get(anchorId);
			if (ap.kind === 'questionnaire' && anchoredStep && isRawQuestionToolStep(anchoredStep)) {
				suppressedStepIds.add(anchorId);
			}
			const bucket = anchorAfterStepId.get(anchorId);
			if (bucket) bucket.push(ap);
			else anchorAfterStepId.set(anchorId, [ap]);
		} else {
			unanchoredSettled.push(ap);
		}
	}

	let segIdx = 0;
	const segments: TurnSegment[] = [];
	let pendingSteps: ToolStep[] = [];
	const usedApprovalIds = new Set<string>();

	const flushSteps = () => {
		if (pendingSteps.length > 0) {
			segments.push({
				kind: 'steps',
				id: `${turn.id}-grp-${segIdx++}`,
				steps: pendingSteps
			});
			pendingSteps = [];
		}
	};

	const pushApproval = (ap: PendingApproval) => {
		if (usedApprovalIds.has(ap.id)) return;
		usedApprovalIds.add(ap.id);
		flushSteps();
		segments.push({
			kind: 'approval',
			id: `${turn.id}-apr-${ap.id}`,
			approval: ap
		});
	};

	const pushStep = (st: ToolStep) => {
		if (!suppressedStepIds.has(st.id)) {
			if (st.kind === 'compaction') {
				// A compaction is a line of its own where it ran, never a row folded into work.
				flushSteps();
				segments.push({ kind: 'compaction', id: `${turn.id}-cmp-${st.id}`, step: st });
			} else if (isPeerSpawnToolStep(st) && delegatedSubagentStep(st)) {
				pendingSteps.push(delegatedSubagentStep(st)!);
			} else if (isPeerSendToolStep(st) || isPeerSpawnToolStep(st)) {
				flushSteps();
				segments.push({
					kind: 'peer_send',
					id: `${turn.id}-peer-${st.id}`,
					step: st
				});
			} else if (parsePeerWaitStep(st)) {
				flushSteps();
				segments.push({
					kind: 'peer_wait',
					id: `${turn.id}-peerwait-${st.id}`,
					step: st
				});
			} else {
				pendingSteps.push(st);
			}
		}

		const anchored = anchorAfterStepId.get(st.id);
		if (anchored) {
			for (const ap of anchored) {
				pushApproval(ap);
			}
		}
	};

	if (blocks.length === 0) {
		for (const st of steps) {
			pushStep(st);
		}
		flushSteps();
		if (hasRealAssistantReply(turn)) {
			segments.push({ kind: 'text', id: `${turn.id}-text`, text: turn.assistant_md });
		}
	} else {
		const usedStepIds = new Set<string>();

		for (const blk of blocks) {
			if (blk.kind === 'step' && blk.step_id) {
				const st = stepById.get(blk.step_id);
				if (st && !usedStepIds.has(st.id)) {
					usedStepIds.add(st.id);
					pushStep(st);
				}
			} else if (blk.kind === 'approval' && blk.approval_id) {
				const ap = approvalById.get(blk.approval_id);
				if (ap) {
					pushApproval(ap);
				}
			} else if (blk.kind === 'text' && blk.text) {
				const trimmed = blk.text.trim();
				if (!trimmed) continue;
				if (!turn.streaming && (trimmed === '...' || trimmed === '…')) continue;
				flushSteps();
				const prev = segments[segments.length - 1];
				if (prev && prev.kind === 'text') {
					prev.text += blk.text;
				} else {
					segments.push({
						kind: 'text',
						id: `${turn.id}-txt-${segIdx++}`,
						text: blk.text
					});
				}
			}
		}

		for (const s of steps) {
			if (!usedStepIds.has(s.id)) {
				pushStep(s);
			}
		}
		flushSteps();

		if (segments.length === 0 && hasRealAssistantReply(turn)) {
			segments.push({ kind: 'text', id: `${turn.id}-fallback`, text: turn.assistant_md });
		}
	}

	// Place legacy settled mid-turn answers/tool approvals before any trailing
	// assistant reply so an answered prompt never sits below the post-answer reply.
	if (unanchoredSettled.length > 0) {
		const beforeReply: PendingApproval[] = [];
		const afterAll: PendingApproval[] = [];
		for (const ap of unanchoredSettled) {
			if (usedApprovalIds.has(ap.id)) continue;
			if (ap.kind === 'questionnaire' || ap.kind === 'tool_exec' || ap.kind === 'question') {
				beforeReply.push(ap);
			} else {
				afterAll.push(ap);
			}
		}
		if (beforeReply.length > 0) {
			let insertAt = segments.length;
			while (insertAt > 0 && segments[insertAt - 1].kind === 'text') {
				insertAt -= 1;
			}
			const inserted: TurnSegment[] = [];
			for (const ap of beforeReply) {
				usedApprovalIds.add(ap.id);
				inserted.push({
					kind: 'approval',
					id: `${turn.id}-apr-${ap.id}`,
					approval: ap
				});
			}
			segments.splice(insertAt, 0, ...inserted);
		}
		for (const ap of afterAll) {
			pushApproval(ap);
		}
	}

	for (const ap of unanchoredPending) {
		pushApproval(ap);
	}

	if (!turn.streaming) {
		turnSegmentsCache.set(turn, {
			stepsLen: steps.length,
			blocksLen: blocks.length,
			mdLen,
			approvalSig,
			segments
		});
	}
	return segments;
}
