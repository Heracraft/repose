import { agentMarks, type Mark } from '$lib/components/illustrations/marks';
import { agentLabel } from '$lib/components/project/agentLabel';
import type {
	AgentKind,
	RelayMessage,
	RelayMessageStatus,
	RelayPeerAgent,
	RelayPeerState,
	ToolStep,
	Turn
} from './types';

export const RELAY_TEXT_MAX_BYTES = 3840;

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
