import { agentMarks, type Mark } from '$lib/components/illustrations/marks';
import { agentLabel } from '$lib/components/project/agentLabel';
import type {
	AgentKind,
	PeerOrigin,
	RelayMessage,
	RelayMessageStatus,
	RelayPeerAgent,
	RelayPeerState,
	RelayRecipientStatus,
	ThreadSummary,
	ToolStep,
	Turn
} from './types';

export const RELAY_TEXT_MAX_BYTES = 3840;

export interface ParsedPeerTurnMessage {
	origin: PeerOrigin;
	body: string;
	isLegacy: boolean;
}

export interface ParsedPeerSendCall {
	stepId: string;
	target: string;
	targetName: string;
	targetAgent?: AgentKind;
	targetThreadId?: string;
	targetBranch?: string;
	isSpawn?: boolean;
	isBroadcast: boolean;
	toAll: boolean;
	recipients: RelayRecipientStatus[];
	recipientCount: number;
	body: string;
	replyTo?: string;
	msgId?: string;
	status: RelayMessageStatus;
	statusLabel: string;
	queuePosition?: number;
	errorMsg?: string;
	durationMs?: number;
}

export interface ParsedPeerWaitCall {
	stepId: string;
	kind: 'message' | 'turn_ended';
	from: string;
	fromName: string;
	fromAgent?: AgentKind;
	fromThreadId?: string;
	fromBranch?: string;
	body: string;
	replyTo?: string;
	msgId?: string;
	isBroadcast: boolean;
	durationMs?: number;
}

const LEGACY_FROM_RE = /^\[(from|spawned by)\s+([^\]]+)\]\s*/;
const LEGACY_BCAST_RE = /^\[broadcast\]\s*/;
const LEGACY_REPLY_PREFIX_RE = /^\[reply_to\s+([A-Za-z0-9._:-]{1,64})\]\s*/;
const LEGACY_REPLY_FOOTER_RE =
	/\n\n\((?:broadcast from [^;]+;\s*reply 1-to-1 with |reply with )agent_send to[= ]([A-Za-z0-9._:-]+)\s+reply_to=([A-Za-z0-9._:-]+)\)\s*$/;
const LEGACY_HEARS_FOOTER_RE = /\n\n\([^)\n]+ hears when this turn ends\)\s*$/;
const LEGACY_SENDER_ID_RE = /\(([a-z0-9-]{6,32})\)$/i;
const KNOWN_AGENTS = new Set<string>(['claude', 'codex', 'opencode', 'gemini', 'agy', 'pi']);

function stripRelayProtocolBoilerplate(raw: string): {
	body: string;
	isBroadcast: boolean;
	replyTo?: string;
	msgId?: string;
	fromId?: string;
} {
	let body = raw.trim();
	const headerMatch = LEGACY_FROM_RE.exec(body);
	if (headerMatch) {
		body = body.slice(headerMatch[0].length).trim();
	}
	let isBroadcast = false;
	if (LEGACY_BCAST_RE.test(body)) {
		isBroadcast = true;
		body = body.replace(LEGACY_BCAST_RE, '').trim();
	}
	let replyTo: string | undefined;
	const rpMatch = LEGACY_REPLY_PREFIX_RE.exec(body);
	if (rpMatch) {
		replyTo = rpMatch[1];
		body = body.slice(rpMatch[0].length).trim();
	}
	let msgId: string | undefined;
	let fromId: string | undefined;
	const footerMatch = LEGACY_REPLY_FOOTER_RE.exec(body);
	if (footerMatch) {
		if (footerMatch[1]) fromId = footerMatch[1];
		if (footerMatch[2]) msgId = footerMatch[2];
		if (footerMatch[0].includes('broadcast from ')) isBroadcast = true;
		body = body.slice(0, footerMatch.index).trim();
	} else if (LEGACY_HEARS_FOOTER_RE.test(body)) {
		body = body.replace(LEGACY_HEARS_FOOTER_RE, '').trim();
	}
	return { body, isBroadcast, replyTo, msgId, fromId };
}

/**
 * Extracts structured peer message provenance and clean display body from a Turn.
 * Prefers structured `turn.peer_origin` (I-2342) and falls back cleanly for
 * legacy/imported turns carrying `[from ...]` headers.
 */
export function parseTurnPeerMessage(turn: Turn | null | undefined): ParsedPeerTurnMessage | null {
	if (!turn) return null;
	if (turn.peer_origin) {
		const stripped = stripRelayProtocolBoilerplate(turn.prompt || '');
		return {
			origin: turn.peer_origin,
			body: stripped.body,
			isLegacy: false
		};
	}
	const raw = (turn.prompt || '').trim();
	const headerMatch = LEGACY_FROM_RE.exec(raw);
	if (!headerMatch) return null;

	const isSpawn = headerMatch[1].toLowerCase() === 'spawned by';
	const rawHeader = headerMatch[2].trim();
	const stripped = stripRelayProtocolBoilerplate(raw);
	const body = stripped.body;
	const isBroadcast = stripped.isBroadcast;
	const replyTo = stripped.replyTo;
	const msgId = stripped.msgId;
	let fromId = stripped.fromId || rawHeader;

	const isWake = rawHeader.toLowerCase() === 'the agent relay';
	let fromBranch: string | undefined;
	let headerCore = rawHeader;
	const branchSplit = headerCore.split(' · branch ');
	if (branchSplit.length === 2) {
		headerCore = branchSplit[0].trim();
		fromBranch = branchSplit[1].trim() || undefined;
	}
	const idMatch = LEGACY_SENDER_ID_RE.exec(headerCore);
	if (idMatch) {
		if (fromId === rawHeader) fromId = idMatch[1];
		headerCore = headerCore.slice(0, idMatch.index).trim();
	}
	let fromAgent: AgentKind | undefined;
	let fromName = headerCore || rawHeader;
	const parts = headerCore.split(/\s+/).filter(Boolean);
	if (parts.length >= 1 && KNOWN_AGENTS.has(parts[0].toLowerCase())) {
		fromAgent = parts[0].toLowerCase() as AgentKind;
		fromName = parts.length > 1 ? parts.slice(1).join(' ') : parts[0];
	}

	return {
		origin: {
			from_id: fromId,
			from_name: fromName,
			from_label: rawHeader,
			from_agent: fromAgent,
			from_branch: fromBranch,
			msg_id: msgId,
			reply_to: replyTo,
			is_spawn: isSpawn || undefined,
			is_broadcast: isBroadcast || undefined,
			is_wake: isWake || undefined,
			received_at: turn.created_at
		},
		body,
		isLegacy: true
	};
}

export function isPeerSendToolStep(step: ToolStep | null | undefined): boolean {
	if (!step) return false;
	if (step.kind && step.kind !== 'other') return false;
	const label = (step.label || '').trim().toLowerCase();
	return (
		label.includes('agent_send') ||
		label.includes('agent send') ||
		label.includes('repose-agents: send') ||
		label === 'sendmessage' ||
		label === 'send_message' ||
		label.startsWith('send message')
	);
}

export function isPeerSpawnToolStep(step: ToolStep | null | undefined): boolean {
	if (!step) return false;
	if (step.kind && step.kind !== 'other') return false;
	const label = (step.label || '').trim().toLowerCase();
	return (
		label.includes('delegate_task') ||
		label.includes('delegate task') ||
		label.includes('repose-agents: delegate')
	);
}

/**
 * A `delegate_task` call as a subagent's step, so the turn draws it as it draws the
 * agent's own subagents: one kind of row for one kind of thing (DECISIONS I-2655).
 * Undefined for a call that started a thread of its own (`top_level`).
 */
export function delegatedSubagentStep(step: ToolStep): ToolStep | undefined {
	if (!isPeerSpawnToolStep(step)) return undefined;
	const input = tryParseJSONRecord(step.detail) ?? tryParseJSONRecord(step.summary);
	const result = tryParseJSONRecord(step.output);
	if (input?.top_level === true || (result && result.subagent !== true)) return undefined;
	const agent = pickStr(result, ['agent']) || pickStr(input, ['agent']);
	return {
		...step,
		kind: 'subagent',
		label: pickStr(result, ['title']) || pickStr(input, ['title']) || 'Subagent',
		summary: undefined,
		detail: pickStr(input, ['prompt']) || undefined,
		output: undefined,
		error_msg: step.status === 'error' ? step.error_msg || step.output : undefined,
		subagent_role: agent ? formatPeerAgentKind(agent) : undefined,
		subagent_status: step.status,
		thread_id: pickStr(result, ['thread_id']) || undefined
	};
}

export function isPeerWaitToolStep(step: ToolStep | null | undefined): boolean {
	if (!step) return false;
	if (step.kind && step.kind !== 'other') return false;
	const label = (step.label || '').trim().toLowerCase();
	return (
		label.includes('agent_wait') ||
		label.includes('agent wait') ||
		label.includes('repose-agents: wait')
	);
}

function tryParseJSONRecord(raw?: string): Record<string, unknown> | null {
	if (!raw) return null;
	const trimmed = raw.trim();
	if (!trimmed.startsWith('{')) return null;
	try {
		const parsed = JSON.parse(trimmed);
		return parsed && typeof parsed === 'object' && !Array.isArray(parsed)
			? (parsed as Record<string, unknown>)
			: null;
	} catch {
		return null;
	}
}

function pickStr(rec: Record<string, unknown> | null, keys: string[]): string {
	if (!rec) return '';
	for (const k of keys) {
		const v = rec[k];
		if (typeof v === 'string' && v.trim()) return v.trim();
	}
	return '';
}

function mapStepStatusToRelayStatus(raw: string, stepStatus: ToolStep['status']): RelayMessageStatus {
	if (stepStatus === 'error') return 'failed';
	if (stepStatus === 'running') return 'waiting';
	const norm = raw.trim().toLowerCase();
	switch (norm) {
		case 'queued':
			return 'queued';
		case 'waiting':
			return 'waiting';
		case 'woke':
			return 'woke';
		case 'replied':
			return 'replied';
		case 'failed':
			return 'failed';
		case 'delivered':
			return 'delivered';
		default:
			return 'delivered';
	}
}

/**
 * Parses an outgoing `agent_send` tool step into structured display data for
 * `PeerSendCard`, merging live delivery state from `relayMessages` and peer metadata.
 */
export function parsePeerSendStep(
	step: ToolStep,
	relayMessages?: RelayMessage[],
	peers?: RelayPeerAgent[]
): ParsedPeerSendCall | null {
	if (isPeerSpawnToolStep(step)) {
		const inputRec =
			tryParseJSONRecord(step.detail) ?? tryParseJSONRecord(step.summary) ?? null;
		const outputRec = tryParseJSONRecord(step.output) ?? null;

		const outThreadId = pickStr(outputRec, ['thread_id']);
		const outPeerId = pickStr(outputRec, ['peer_id']);
		const outName = pickStr(outputRec, ['name']);
		const outTitle = pickStr(outputRec, ['title']);
		const outAgent = pickStr(outputRec, ['agent']) as AgentKind | '';
		const outBranch = pickStr(outputRec, ['branch']);
		const outStatus = pickStr(outputRec, ['status']);
		const inputAgent = pickStr(inputRec, ['agent']) as AgentKind | '';
		const inputTitle = pickStr(inputRec, ['title']);
		const inputBranch = pickStr(inputRec, ['branch']);
		const body = pickStr(inputRec, ['prompt']);

		const matchedPeer = peers?.find(
			(p) =>
				(outThreadId && p.thread_id === outThreadId) ||
				(outPeerId && p.id === outPeerId) ||
				(outName && p.name === outName)
		);

		const targetName =
			outTitle ||
			outName ||
			matchedPeer?.title ||
			matchedPeer?.name ||
			inputTitle ||
			outAgent ||
			inputAgent ||
			'new thread';
		const status: RelayMessageStatus =
			step.status === 'error'
				? 'failed'
				: step.status === 'running'
					? 'waiting'
					: 'delivered';
		const statusLabel =
			step.status === 'error'
				? 'Failed'
				: step.status === 'running'
					? 'Starting'
					: outStatus === 'idle'
						? 'Idle'
						: outBranch || inputBranch || 'Started';

		return {
			stepId: step.id,
			target: outPeerId || outThreadId || targetName,
			targetName,
			targetAgent: (outAgent || matchedPeer?.agent || inputAgent || undefined) as
				| AgentKind
				| undefined,
			targetThreadId: outThreadId || matchedPeer?.thread_id || undefined,
			targetBranch: outBranch || matchedPeer?.branch || inputBranch || undefined,
			isSpawn: true,
			isBroadcast: false,
			toAll: false,
			recipients: [],
			recipientCount: 1,
			body,
			status,
			statusLabel,
			errorMsg:
				step.error_msg?.trim() || (step.status === 'error' ? step.output?.trim() : undefined),
			durationMs: step.duration_ms && step.duration_ms > 0 ? step.duration_ms : undefined
		};
	}
	if (!isPeerSendToolStep(step)) return null;

	const inputRec =
		tryParseJSONRecord(step.detail) ?? tryParseJSONRecord(step.summary) ?? null;
	const outputRec = tryParseJSONRecord(step.output) ?? null;

	const target = pickStr(inputRec, ['to', 'recipient', 'Recipient', 'target']);
	const inputTargets = Array.isArray(inputRec?.targets)
		? (inputRec!.targets as unknown[]).filter((x): x is string => typeof x === 'string')
		: Array.isArray(inputRec?.to)
			? (inputRec!.to as unknown[]).filter((x): x is string => typeof x === 'string')
			: [];

	const body =
		pickStr(inputRec, ['text', 'message', 'Message', 'content']) ||
		(inputRec ? '' : (step.detail || step.summary || '').trim());
	const replyTo = pickStr(inputRec, ['reply_to', 'replyTo']) || undefined;
	const msgId = pickStr(outputRec, ['msg_id']) || pickStr(inputRec, ['msg_id']) || undefined;
	const outTo = pickStr(outputRec, ['to']);
	const outToName = pickStr(outputRec, ['to_name']);
	const outState = pickStr(outputRec, ['state']);
	const outQueuePos =
		typeof outputRec?.queue_position === 'number' && outputRec.queue_position > 0
			? outputRec.queue_position
			: undefined;

	const toAll =
		target.toLowerCase() === '@all' ||
		target.toLowerCase() === 'all' ||
		outTo.toLowerCase() === '@all';
	let isBroadcast =
		toAll || inputTargets.length > 1 || Boolean(outputRec?.broadcast);

	let recipients: RelayRecipientStatus[] = [];
	if (Array.isArray(outputRec?.recipients)) {
		recipients = (outputRec!.recipients as Record<string, unknown>[]).map((r) => ({
			id: typeof r.to === 'string' ? r.to : typeof r.id === 'string' ? r.id : '',
			name: typeof r.to_name === 'string' ? r.to_name : typeof r.name === 'string' ? r.name : '',
			status: mapStepStatusToRelayStatus(
				typeof r.state === 'string' ? r.state : typeof r.status === 'string' ? r.status : '',
				'ok'
			),
			queue_position: typeof r.queue_position === 'number' ? r.queue_position : undefined,
			reason: typeof r.reason === 'string' ? r.reason : undefined
		}));
		if (recipients.length > 1) isBroadcast = true;
	}

	// Merge live delivery status & metadata from SSE-backed relayMessages when available.
	const liveMsg = msgId
		? relayMessages?.find((m) => m.id === msgId || m.broadcast_id === msgId)
		: undefined;
	if (liveMsg?.is_broadcast) isBroadcast = true;
	if (liveMsg?.recipients && liveMsg.recipients.length > 0) {
		recipients = liveMsg.recipients;
	}
	if (recipients.length > 0 && peers && peers.length > 0) {
		recipients = recipients.map((rec) => {
			if (rec.thread_id) return rec;
			const p = peers.find(
				(peer) =>
					(rec.id && (peer.id === rec.id || peer.thread_id === rec.id)) ||
					(rec.name && peer.name === rec.name)
			);
			return p?.thread_id ? { ...rec, thread_id: p.thread_id, agent: rec.agent ?? p.agent } : rec;
		});
	}

	const resolvedTarget = outTo || liveMsg?.to || target || inputTargets[0] || 'peer';
	const matchedPeer = !isBroadcast
		? peers?.find(
				(p) =>
					p.id === resolvedTarget ||
					p.thread_id === resolvedTarget ||
					p.name === resolvedTarget ||
					p.name === target
			)
		: undefined;

	const status: RelayMessageStatus = liveMsg?.status
		? liveMsg.status
		: mapStepStatusToRelayStatus(outState, step.status);

	const recipientCount = isBroadcast
		? Math.max(recipients.length, inputTargets.length, toAll ? (peers?.length ?? 0) : 0)
		: 1;

	const targetName = isBroadcast
		? liveMsg?.to_name ||
			outToName ||
			(toAll ? (recipientCount > 0 ? `${recipientCount} peers` : 'all peers') : `${recipientCount} peers`)
		: matchedPeer?.name || liveMsg?.to_name || outToName || target || resolvedTarget;

	return {
		stepId: step.id,
		target: resolvedTarget,
		targetName,
		targetAgent: matchedPeer?.agent || liveMsg?.to_agent,
		targetThreadId: matchedPeer?.thread_id || liveMsg?.to_thread_id || liveMsg?.thread_id,
		targetBranch: matchedPeer?.branch || liveMsg?.to_branch,
		isBroadcast,
		toAll,
		recipients,
		recipientCount,
		body,
		replyTo,
		msgId,
		status,
		statusLabel: relayStatusLabel(status),
		queuePosition: outQueuePos,
		errorMsg: step.error_msg?.trim() || (step.status === 'error' ? step.output?.trim() : undefined),
		durationMs: step.duration_ms && step.duration_ms > 0 ? step.duration_ms : undefined
	};
}

/**
 * Parses a completed `agent_wait` tool step that received a peer message/reply
 * or a `turn_ended` notification into inline disclosure data. Returns `null`
 * for `timeout`, running waits, or non-JSON outputs so they stay unobtrusively
 * inside `WorkLogFold`.
 */
export function parsePeerWaitStep(
	step: ToolStep | null | undefined,
	relayMessages?: RelayMessage[],
	peers?: RelayPeerAgent[]
): ParsedPeerWaitCall | null {
	if (!isPeerWaitToolStep(step) || !step || step.status === 'running' || step.status === 'error') {
		return null;
	}
	const outputRec = tryParseJSONRecord(step.output);
	if (!outputRec) return null;

	const kind = pickStr(outputRec, ['kind']).toLowerCase();
	if (
		kind === 'timeout' ||
		kind === 'error' ||
		kind === 'not_delivered' ||
		kind === 'needs_input' ||
		kind === 'question'
	) {
		return null;
	}

	const inputRec = tryParseJSONRecord(step.detail) ?? tryParseJSONRecord(step.summary) ?? null;
	const rawText = pickStr(outputRec, ['text']);
	const rawSummary = pickStr(outputRec, ['summary', 'message']);

	const isTurnEnded = kind === 'turn_ended';
	const isMessage = kind === 'message' || (!isTurnEnded && Boolean(rawText));
	if (!isMessage && !isTurnEnded) return null;

	const stripped = isMessage ? stripRelayProtocolBoilerplate(rawText || rawSummary) : null;
	const msgId = pickStr(outputRec, ['msg_id', 'msgId']) || stripped?.msgId || undefined;
	const replyTo = pickStr(outputRec, ['reply_to', 'replyTo']) || stripped?.replyTo || undefined;
	const isBroadcast = Boolean(
		outputRec.is_broadcast || outputRec.broadcast || stripped?.isBroadcast
	);

	const liveMsg = msgId ? relayMessages?.find((m) => m.id === msgId) : undefined;
	const outFrom = pickStr(outputRec, ['from', 'from_id']) || stripped?.fromId || '';
	const outFromName = pickStr(outputRec, ['from_name', 'fromName']);
	const outFromThread = pickStr(outputRec, ['from_thread_id', 'thread_id']);
	const outFromBranch = pickStr(outputRec, ['from_branch', 'branch']);
	const outFromAgentRaw = pickStr(outputRec, ['from_agent', 'agent']).toLowerCase();
	const outFromAgent = KNOWN_AGENTS.has(outFromAgentRaw)
		? (outFromAgentRaw as AgentKind)
		: undefined;
	const inputFrom = pickStr(inputRec, ['from']);

	const matchedPeer = peers?.find(
		(p) =>
			(outFrom && (p.id === outFrom || p.thread_id === outFrom || p.name === outFrom)) ||
			(outFromThread && p.thread_id === outFromThread) ||
			(outFromName && p.name === outFromName) ||
			(inputFrom && (p.id === inputFrom || p.name === inputFrom))
	);

	const from = outFrom || liveMsg?.from || matchedPeer?.id || inputFrom || 'peer';
	const fromName =
		outFromName || matchedPeer?.name || liveMsg?.from_name || outFrom || inputFrom || 'Peer agent';
	const fromAgent = outFromAgent || matchedPeer?.agent || liveMsg?.from_agent;
	const fromThreadId = outFromThread || matchedPeer?.thread_id || liveMsg?.from_thread_id;
	const fromBranch = outFromBranch || matchedPeer?.branch || liveMsg?.from_branch;

	return {
		stepId: step.id,
		kind: isTurnEnded ? 'turn_ended' : 'message',
		from,
		fromName,
		fromAgent,
		fromThreadId,
		fromBranch,
		body: isTurnEnded ? rawSummary || rawText : stripped?.body || '',
		replyTo,
		msgId,
		isBroadcast,
		durationMs: step.duration_ms && step.duration_ms > 0 ? step.duration_ms : undefined
	};
}

export function peerReachLabel(reach?: string, terminal?: string): string {
	const r = (reach || '').toLowerCase();
	const t = (terminal || '').toLowerCase();
	if (r === 'workspace' || t === 'workspace') return 'Workspace';
	if (r === 'typed' || t === 'tmux') return 'tmux';
	if (r === 'inbox') return 'Inbox';
	return 'No terminal';
}

export function aggregateBroadcastStatus(recipients: RelayRecipientStatus[]): RelayMessageStatus {
	if (!Array.isArray(recipients) || recipients.length === 0) return 'delivered';
	let pending = 0;
	let delivered = 0;
	let woke = 0;
	let replied = 0;
	let failed = 0;
	let skipped = 0;
	for (const r of recipients) {
		switch (r.status) {
			case 'queued':
			case 'waiting':
				pending++;
				break;
			case 'woke':
				woke++;
				break;
			case 'replied':
				replied++;
				break;
			case 'delivered':
				delivered++;
				break;
			case 'failed':
				failed++;
				break;
			case 'skipped':
				skipped++;
				break;
			default:
				delivered++;
		}
	}
	if (pending > 0) return 'queued';
	if (failed > 0 && delivered === 0 && woke === 0 && replied === 0) return 'failed';
	if (replied > 0 && delivered === 0 && woke === 0 && failed === 0) return 'replied';
	if (woke > 0 && delivered === 0 && failed === 0) return 'woke';
	if (delivered > 0 || woke > 0 || replied > 0) return 'delivered';
	if (skipped > 0) return 'skipped';
	return 'delivered';
}

export function applyRelayDeliveryUpdate(
	messages: RelayMessage[],
	update: { id?: string; recipient_id?: string; status?: RelayMessageStatus; reason?: string }
): RelayMessage[] {
	if (!update.id || !update.status) return messages;
	let changed = false;
	const next = messages.map((msg) => {
		if (msg.id !== update.id && msg.broadcast_id !== update.id) return msg;
		changed = true;
		let recipients = msg.recipients;
		let nextStatus: RelayMessageStatus = update.status!;
		if (msg.is_broadcast && update.recipient_id && Array.isArray(msg.recipients) && msg.recipients.length > 0) {
			recipients = msg.recipients.map((r) =>
				r.id === update.recipient_id
					? { ...r, status: update.status!, reason: update.reason ?? r.reason }
					: r
			);
			nextStatus = aggregateBroadcastStatus(recipients);
		}
		return {
			...msg,
			status: nextStatus,
			recipients
		};
	});
	return changed ? next : messages;
}

export interface TurnSubagentItem {
	id: string;
	stepId: string;
	role: string;
	label: string;
	status: 'running' | 'ok' | 'error';
	durationMs?: number;
	stepCount: number;
	messageCount: number;
	substeps: ToolStep[];
	output?: string;
	errorMsg?: string;
}

export interface TurnSubagentSummary {
	items: TurnSubagentItem[];
	runningCount: number;
	doneCount: number;
	errorCount: number;
	messageCount: number;
}

export interface RelayFeedItem {
	id: string;
	fromName: string;
	toName: string;
	timestamp: string;
	timeLabel: string;
	preview: string;
	body: string;
	hasFullBody: boolean;
	replyTo?: string;
	status: RelayMessageStatus;
	statusLabel: string;
	threadId?: string;
}

export interface RelayFeedGroup {
	key: string;
	label: string;
	items: RelayFeedItem[];
}

function isSendMessageStep(step: ToolStep): boolean {
	if (step.kind && step.kind !== 'other') return false;
	const label = (step.label || '').trim().toLowerCase();
	return (
		label === 'sendmessage' ||
		label === 'send_message' ||
		label.startsWith('send message') ||
		label.includes('agent_send') ||
		label.includes('agent send')
	);
}

function isSubagentToolStep(step: ToolStep): boolean {
	if (step.kind === 'subagent') return true;
	if (step.kind && step.kind !== 'other') return false;
	const label = (step.label || '').trim().toLowerCase();
	return (
		(label.startsWith('run ') && label.includes(' subagent')) ||
		label === 'agent' ||
		label === 'task' ||
		label === 'invoke_subagent'
	);
}

function normalizeSubagentState(step: ToolStep): 'running' | 'ok' | 'error' {
	const raw = (step.subagent_status || step.status || 'ok').toLowerCase();
	if (raw === 'running') return 'running';
	if (raw === 'error') return 'error';
	return 'ok';
}

/**
 * Extracts subagent executions and inter-subagent SendMessage counts from a
 * single turn's steps without duplicating generic tool noise.
 */
export function extractTurnSubagents(turn: Turn | null | undefined): TurnSubagentSummary {
	const steps = Array.isArray(turn?.steps) ? turn.steps : [];
	const items: TurnSubagentItem[] = [];
	let topLevelMessages = 0;

	for (const step of steps) {
		if (isSubagentToolStep(step)) {
			const substeps = Array.isArray(step.substeps) ? step.substeps : [];
			const subMsgCount = substeps.filter(isSendMessageStep).length;
			const status = normalizeSubagentState(step);
			const role = (step.subagent_role || 'subagent').trim() || 'subagent';
			const label = (step.label || `Run ${role} subagent`).trim();
			items.push({
				id: step.subagent_id || step.id,
				stepId: step.id,
				role,
				label,
				status,
				durationMs: step.duration_ms && step.duration_ms > 0 ? step.duration_ms : undefined,
				stepCount: substeps.length,
				messageCount: subMsgCount,
				substeps,
				output: step.output?.trim() || undefined,
				errorMsg: step.error_msg?.trim() || undefined
			});
		} else if (isSendMessageStep(step)) {
			topLevelMessages++;
		}
	}

	let runningCount = 0;
	let doneCount = 0;
	let errorCount = 0;
	let nestedMessages = 0;
	for (const item of items) {
		if (item.status === 'running') runningCount++;
		else if (item.status === 'error') errorCount++;
		else doneCount++;
		nestedMessages += item.messageCount;
	}

	return {
		items,
		runningCount,
		doneCount,
		errorCount,
		messageCount: topLevelMessages + nestedMessages
	};
}

export function formatSubagentDuration(ms?: number): string {
	if (!ms || ms <= 0) return '';
	if (ms < 1000) return `${Math.round(ms)}ms`;
	const secs = ms / 1000;
	if (secs < 60) return `${secs >= 10 ? Math.round(secs) : secs.toFixed(1)}s`;
	const mins = Math.floor(secs / 60);
	const rem = Math.round(secs % 60);
	return `${mins}m ${rem}s`;
}

export function formatSubagentSummaryLabel(summary: TurnSubagentSummary): string {
	const total = summary.items.length;
	if (total === 0) return '';
	if (summary.runningCount > 0) {
		const done = summary.doneCount + summary.errorCount;
		if (done > 0) {
			return `${summary.runningCount} running · ${done} done`;
		}
		return summary.runningCount === 1
			? '1 subagent running'
			: `${summary.runningCount} subagents running`;
	}
	if (summary.errorCount > 0) {
		return `${total} ${total === 1 ? 'subagent' : 'subagents'} · ${summary.errorCount} failed`;
	}
	return total === 1 ? '1 subagent' : `${total} subagents`;
}

export function peerStateLabel(state: RelayPeerState | string): string {
	switch (state) {
		case 'working':
			return 'Working';
		case 'needs_input':
			return 'Needs input';
		default:
			return 'Idle';
	}
}

export function canSteerPeer(peer: RelayPeerAgent): boolean {
	if (peer.reach === 'workspace' || peer.terminal === 'workspace') return true;
	if (peer.reach === 'typed' && peer.terminal === 'tmux') return true;
	if (peer.thread_id) return true;
	return false;
}

export function upsertRelayMessage(list: RelayMessage[], msg: RelayMessage): RelayMessage[] {
	if (!msg.id) return [...list, msg];
	const idx = list.findIndex((item) => item.id === msg.id);
	if (idx === -1) return [...list, msg];
	const next = [...list];
	next[idx] = msg;
	return next;
}

export function relayStatusLabel(status: RelayMessageStatus | string): string {
	switch (status) {
		case 'delivered':
			return 'Delivered';
		case 'queued':
			return 'Queued';
		case 'waiting':
			return 'Waiting';
		case 'woke':
			return 'Woke';
		case 'replied':
			return 'Replied';
		case 'skipped':
			return 'Skipped';
		case 'failed':
			return 'Failed';
		default:
			return 'Observed';
	}
}

export function formatRelayTimestamp(iso: string, nowMs = Date.now()): string {
	const ts = Date.parse(iso);
	if (Number.isNaN(ts)) return '';
	const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
	if (diffSec < 15) return 'just now';
	if (diffSec < 60) return `${diffSec}s ago`;
	const diffMin = Math.floor(diffSec / 60);
	if (diffMin < 60) return `${diffMin}m ago`;
	const d = new Date(ts);
	return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

function dayBucketKey(iso: string, nowMs: number): { key: string; label: string } {
	const ts = Date.parse(iso);
	if (Number.isNaN(ts)) return { key: 'recent', label: 'Recent' };
	const d = new Date(ts);
	const now = new Date(nowMs);
	const sameDay =
		d.getFullYear() === now.getFullYear() &&
		d.getMonth() === now.getMonth() &&
		d.getDate() === now.getDate();
	if (sameDay) {
		return { key: 'today', label: 'Today' };
	}
	const key = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
	const label = d.toLocaleDateString([], { month: 'short', day: 'numeric' });
	return { key, label };
}

/**
 * Sorts relay messages chronologically and groups them by calendar day for the
 * cross-agent message feed.
 */
export function groupRelayMessages(
	messages: RelayMessage[],
	nowMs = Date.now()
): RelayFeedGroup[] {
	if (!Array.isArray(messages) || messages.length === 0) return [];
	const sorted = [...messages].sort((a, b) => (a.timestamp || '').localeCompare(b.timestamp || ''));
	const groups: RelayFeedGroup[] = [];
	const byKey = new Map<string, RelayFeedGroup>();

	for (const msg of sorted) {
		const bucket = dayBucketKey(msg.timestamp, nowMs);
		let group = byKey.get(bucket.key);
		if (!group) {
			group = { key: bucket.key, label: bucket.label, items: [] };
			byKey.set(bucket.key, group);
			groups.push(group);
		}
		const preview = (msg.preview || msg.body || '').trim();
		const body = (msg.body || msg.preview || '').trim();
		const hasFullBody = Boolean(body && (body !== preview || body.includes('\n') || body.length > 120));
		group.items.push({
			id: msg.id,
			fromName: msg.from_name || msg.from || 'Agent',
			toName: msg.to_name || msg.to || 'Peer',
			timestamp: msg.timestamp,
			timeLabel: formatRelayTimestamp(msg.timestamp, nowMs),
			preview,
			body,
			hasFullBody,
			replyTo: msg.reply_to || undefined,
			status: msg.status,
			statusLabel: relayStatusLabel(msg.status),
			threadId: msg.thread_id || undefined
		});
	}

	return groups;
}

export function utf8ByteLength(text: string): number {
	return new TextEncoder().encode(text).length;
}

export function validateRelaySendDraft(to: string, text: string): string | null {
	if (!to.trim()) return 'Choose a peer agent first.';
	if (!text.trim()) return 'Enter a message to send.';
	const bytes = utf8ByteLength(text);
	if (bytes > RELAY_TEXT_MAX_BYTES) {
		return `Message is ${bytes} bytes (max ${RELAY_TEXT_MAX_BYTES}). Write longer handoffs to a file and send its path.`;
	}
	return null;
}

export function formatRelaySendError(err: unknown): string {
	if (err && typeof err === 'object') {
		const rec = err as { code?: string; message?: string; hint?: string };
		const msg = typeof rec.message === 'string' ? rec.message.trim() : '';
		const hint = typeof rec.hint === 'string' ? rec.hint.trim() : '';
		if (rec.code === 'relay_off') {
			return 'Agent relay is turned off on this machine.';
		}
		if (rec.code === 'at_dialog') {
			return msg || 'Target agent is waiting at a terminal dialog. Answer it first.';
		}
		if (rec.code === 'queue_full') {
			return msg || 'Target agent queue is full. Wait for its current turns to finish.';
		}
		if (rec.code === 'payload_too_large') {
			return hint ? `${msg} ${hint}` : msg || 'Message exceeds the 3,840-byte relay cap.';
		}
		if (msg && hint && !msg.includes(hint)) {
			return `${msg} ${hint}`;
		}
		if (msg) return msg;
	}
	return 'Could not send message to peer agent.';
}

const MARK_NAME_BY_AGENT: Record<AgentKind, string> = {
	claude: 'Claude Code',
	codex: 'Codex',
	opencode: 'opencode',
	gemini: 'Gemini CLI',
	pi: 'pi',
	agy: 'Antigravity'
};

export function agentMarkFor(kind: AgentKind | string): Mark | undefined {
	const name = MARK_NAME_BY_AGENT[kind as AgentKind];
	if (!name) return undefined;
	return agentMarks.find((m) => m.name === name);
}

export function formatPeerAgentKind(kind: AgentKind | string): string {
	return agentLabel(kind);
}

function isWorkingThread(t: ThreadSummary): boolean {
	return t.status === 'working' || t.bucket === 'active';
}

function isSettledThread(t: ThreadSummary): boolean {
	return Boolean(t.settled || t.bucket === 'settled');
}

/**
 * Walks `parent_thread_id` links (with cycle protection) to find the top-level
 * ancestor thread in `byKey`. Returns undefined when the parent does not exist
 * in the current thread list (orphan subagent).
 */
export function resolveRootParentThread(
	t: ThreadSummary,
	byKey: ReadonlyMap<string, ThreadSummary>,
	keyOf: (machine: string, threadId: string) => string
): ThreadSummary | undefined {
	if (!t.is_subagent || !t.parent_thread_id) return undefined;
	const seen = new Set<string>([keyOf(t.machine, t.id)]);
	let cur: ThreadSummary | undefined = byKey.get(keyOf(t.machine, t.parent_thread_id));
	if (!cur) return undefined;
	while (cur.is_subagent && cur.parent_thread_id) {
		const ck = keyOf(cur.machine, cur.id);
		if (seen.has(ck)) break;
		seen.add(ck);
		const parent = byKey.get(keyOf(cur.machine, cur.parent_thread_id));
		if (!parent) break;
		cur = parent;
	}
	return keyOf(cur.machine, cur.id) === keyOf(t.machine, t.id) ? undefined : cur;
}

/**
 * Keys of delegated subagents that cleanly nest under an existing visible parent.
 * An open subagent whose parent is missing (deleted/pruned) or settled stays out of
 * this set so it surfaces in the rail/inbox instead of vanishing.
 */
export function nestedSubagentKeys(
	threads: readonly ThreadSummary[],
	keyOf: (machine: string, threadId: string) => string
): Set<string> {
	const byKey = new Map<string, ThreadSummary>();
	for (const t of threads) byKey.set(keyOf(t.machine, t.id), t);
	const nested = new Set<string>();
	for (const t of threads) {
		if (!t.is_subagent || !t.parent_thread_id) continue;
		const root = resolveRootParentThread(t, byKey, keyOf);
		if (!root) continue;
		if (!isSettledThread(t) && isSettledThread(root)) continue;
		nested.add(keyOf(t.machine, t.id));
	}
	return nested;
}

/**
 * The delegated subagents nested under each root parent thread, by parent key.
 * Every open (non-settled) subagent stays under its parent — working, waiting,
 * failed, or finished — until settled individually, cleared by the parent agent,
 * or settled with its parent. A settled subagent appears only while currently open
 * in the main canvas or split pane. Oldest first, so rows hold their place.
 */
export function railChildThreads(
	threads: readonly ThreadSummary[],
	keyOf: (machine: string, threadId: string) => string,
	activeKey: string | null | undefined,
	sideKey?: string | null
): Record<string, ThreadSummary[]> {
	const byKey = new Map<string, ThreadSummary>();
	for (const t of threads) byKey.set(keyOf(t.machine, t.id), t);

	const out: Record<string, ThreadSummary[]> = {};
	for (const t of threads) {
		if (!t.is_subagent || !t.parent_thread_id) continue;
		const root = resolveRootParentThread(t, byKey, keyOf);
		if (!root) continue;
		const key = keyOf(t.machine, t.id);
		const settled = isSettledThread(t);
		if (!settled && isSettledThread(root)) continue;
		const open = (activeKey && key === activeKey) || (sideKey && key === sideKey);
		if (settled && !open) continue;
		const rootKey = keyOf(root.machine, root.id);
		(out[rootKey] ??= []).push(t);
	}
	for (const list of Object.values(out)) {
		list.sort(
			(a, b) =>
				(a.created_at || '').localeCompare(b.created_at || '') || a.id.localeCompare(b.id)
		);
	}
	return out;
}

/**
 * The top-level threads a flat list shows: delegated subagents with a visible parent
 * stay nested under that parent (orphans and open children of settled parents stay
 * visible so nothing vanishes), and an idle parent reads as working while one of its
 * subagents does.
 */
export function threadsWithoutSubagents(threads: readonly ThreadSummary[]): ThreadSummary[] {
	const keyOf = (machine: string, id: string) => `${machine}:${id}`;
	const byKey = new Map<string, ThreadSummary>();
	for (const t of threads) byKey.set(keyOf(t.machine, t.id), t);
	const nested = nestedSubagentKeys(threads, keyOf);

	const working: Record<string, number> = {};
	for (const t of threads) {
		const k = keyOf(t.machine, t.id);
		if (!nested.has(k) || isSettledThread(t) || !isWorkingThread(t)) continue;
		const root = resolveRootParentThread(t, byKey, keyOf);
		if (!root) continue;
		const rk = keyOf(root.machine, root.id);
		working[rk] = (working[rk] ?? 0) + 1;
	}
	const out: ThreadSummary[] = [];
	for (const t of threads) {
		if (nested.has(keyOf(t.machine, t.id))) continue;
		const n = working[keyOf(t.machine, t.id)] ?? 0;
		if (n === 0 || isSettledThread(t) || t.status !== 'idle') {
			out.push(t);
			continue;
		}
		const status_line = `${n} ${n === 1 ? 'subagent' : 'subagents'} working`;
		out.push({ ...t, status: 'working', bucket: 'active', status_line });
	}
	return out;
}

export type SubthreadFoldState = 'auto' | 'expanded' | 'collapsed';

export interface SubthreadPartition {
	/** Subagents rendered immediately as rows under the parent. */
	visible: ThreadSummary[];
	/** Subagents tucked behind the inline fold row (when open) or hidden while parent is inactive. */
	folded: ThreadSummary[];
	/** True when the subthread list container should render (visible rows or an inline fold trigger). */
	showTray: boolean;
	/** True when every subagent is hidden behind the inactive/collapsed parent row. */
	collapsed: boolean;
	/** Short label for the inline fold row, e.g. "2 done". */
	foldLabel: string;
}

export interface PartitionSubthreadsOptions {
	isParentEngaged: boolean;
	isLive: (sub: ThreadSummary) => boolean;
	searchActive?: boolean;
	manualState?: SubthreadFoldState;
	foldedRevealed?: boolean;
	/** False when inactive parents should keep a quiet "N done" row reachable (e.g. mobile inbox or goal lead). */
	allowChipCollapse?: boolean;
}

/**
 * Splits a parent thread's subagents into immediately visible rows and folded rows.
 *
 * - Live subagents (working, waiting on approval/input, failed, or currently open)
 *   stay visible even when another thread is active.
 * - Completed subagents hide completely while their parent is inactive (or show a
 *   quiet "N done" trigger when mixed with live siblings or when `allowChipCollapse` is false).
 * - Clicking into a parent reveals a single completed subagent directly, or shows one
 *   quiet "N done" trigger for multiple completed subagents so clicking between threads
 *   never jumps the list. Triggering "N done" appends them in place and keeps them open
 *   for as long as that parent tree stays active; clicking away folds them back.
 */
export function partitionSubthreads(
	subs: readonly ThreadSummary[],
	opts: PartitionSubthreadsOptions
): SubthreadPartition {
	if (subs.length === 0) {
		return { visible: [], folded: [], showTray: false, collapsed: false, foldLabel: '' };
	}

	if (opts.searchActive) {
		return { visible: [...subs], folded: [], showTray: true, collapsed: false, foldLabel: '' };
	}

	const manual = opts.manualState ?? 'auto';
	const allowChipCollapse = opts.allowChipCollapse !== false;

	if (manual === 'collapsed' && allowChipCollapse) {
		return { visible: [], folded: [...subs], showTray: false, collapsed: true, foldLabel: '' };
	}

	if (manual === 'expanded') {
		return { visible: [...subs], folded: [], showTray: true, collapsed: false, foldLabel: '' };
	}

	const live: ThreadSummary[] = [];
	const done: ThreadSummary[] = [];
	for (const s of subs) {
		if (opts.isLive(s)) live.push(s);
		else done.push(s);
	}

	if (!opts.isParentEngaged) {
		if (live.length === 0) {
			if (allowChipCollapse) {
				return { visible: [], folded: done, showTray: false, collapsed: true, foldLabel: '' };
			}
			if (opts.foldedRevealed) {
				return { visible: [...done], folded: [], showTray: true, collapsed: false, foldLabel: '' };
			}
			return {
				visible: [],
				folded: done,
				showTray: true,
				collapsed: false,
				foldLabel: `${done.length} done`
			};
		}
		if (done.length === 0) {
			return { visible: live, folded: [], showTray: true, collapsed: false, foldLabel: '' };
		}
		if (opts.foldedRevealed) {
			return {
				visible: [...live, ...done],
				folded: [],
				showTray: true,
				collapsed: false,
				foldLabel: ''
			};
		}
		return {
			visible: live,
			folded: done,
			showTray: true,
			collapsed: false,
			foldLabel: `${done.length} done`
		};
	}

	// Parent (or one of its subagents) is active.
	if (done.length === 0) {
		return { visible: live, folded: [], showTray: true, collapsed: false, foldLabel: '' };
	}

	// A single completed subagent with no live siblings shows directly (one fold row for one thread saves nothing).
	if (live.length === 0 && done.length === 1) {
		return { visible: done, folded: [], showTray: true, collapsed: false, foldLabel: '' };
	}

	if (opts.foldedRevealed) {
		// Append revealed completed rows in place below live rows so rows above never jump.
		return {
			visible: [...live, ...done],
			folded: [],
			showTray: true,
			collapsed: false,
			foldLabel: ''
		};
	}

	return {
		visible: live,
		folded: done,
		showTray: true,
		collapsed: false,
		foldLabel: `${done.length} done`
	};
}
