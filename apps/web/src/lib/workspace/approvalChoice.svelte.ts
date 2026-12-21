import { SvelteMap } from 'svelte/reactivity';
import type { ApprovalDecision, PendingApproval } from './types';

/**
 * What the user picked on an approval card before Allow: how long a connector grant lasts,
 * or whether a tool approval covers one call or the session. Every card that shows one
 * approval (chat, dock, inbox, Machine inspector) and the ⌥Y shortcut read the same pick.
 */
export type ToolAllowScope = 'once' | 'session';

type ApprovalRef = Pick<PendingApproval, 'machine' | 'id'>;

const DEFAULT_GRANT_SECONDS = 14400;
const MAX_REMEMBERED = 100;

const durations = new SvelteMap<string, number>();
const toolScopes = new SvelteMap<string, ToolAllowScope>();

function keyOf(approval: ApprovalRef): string {
	return `${approval.machine}:${approval.id}`;
}

function remember<V>(map: SvelteMap<string, V>, key: string, value: V): void {
	map.delete(key);
	map.set(key, value);
	if (map.size > MAX_REMEMBERED) {
		const oldest = map.keys().next().value;
		if (oldest !== undefined) map.delete(oldest);
	}
}

export function grantDuration(approval: PendingApproval): number {
	const requested =
		approval.duration_s && approval.duration_s > 0 ? approval.duration_s : DEFAULT_GRANT_SECONDS;
	if (approval.fixed_duration) return requested;
	return durations.get(keyOf(approval)) ?? requested;
}

export function setGrantDuration(approval: ApprovalRef, seconds: number): void {
	remember(durations, keyOf(approval), seconds);
}

export function toolAllowScope(approval: ApprovalRef): ToolAllowScope {
	return toolScopes.get(keyOf(approval)) ?? 'once';
}

export function setToolAllowScope(approval: ApprovalRef, scope: ToolAllowScope): void {
	remember(toolScopes, keyOf(approval), scope);
}

/** The decision and duration that Allow sends for this approval, given the user's pick. */
export function allowChoice(approval: PendingApproval): {
	decision: ApprovalDecision;
	durationS?: number;
} {
	if (approval.kind === 'tool_exec') {
		return { decision: toolAllowScope(approval) === 'session' ? 'allow_session' : 'allow_once' };
	}
	if (approval.kind === 'connector_grant') {
		return { decision: 'grant', durationS: grantDuration(approval) };
	}
	return { decision: 'grant' };
}
