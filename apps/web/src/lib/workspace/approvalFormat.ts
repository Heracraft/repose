import type { PendingApproval } from './types';

export interface DurationOption {
	label: string;
	seconds: number;
}

export const DEFAULT_GRANT_DURATIONS: readonly DurationOption[] = [
	{ label: '1h', seconds: 3600 },
	{ label: '4h', seconds: 14400 },
	{ label: '8h', seconds: 28800 }
];

export function formatApprovalDuration(sec?: number): string {
	if (!sec || !Number.isFinite(sec) || sec <= 0) return '4h';
	if (sec < 3600) {
		return `${Math.max(1, Math.round(sec / 60))}m`;
	}
	const h = Math.round(sec / 3600);
	return `${Math.max(1, h)}h`;
}

export function buildGrantDurationOptions(requestedSeconds?: number): DurationOption[] {
	const options = DEFAULT_GRANT_DURATIONS.map((d) => ({ ...d }));
	if (!requestedSeconds || !Number.isFinite(requestedSeconds) || requestedSeconds <= 0) {
		return options;
	}
	const normalized = Math.round(requestedSeconds);
	if (options.some((d) => d.seconds === normalized)) {
		return options;
	}
	options.push({
		label: formatApprovalDuration(normalized),
		seconds: normalized
	});
	options.sort((a, b) => a.seconds - b.seconds);
	return options;
}

export function parseApprovalScopes(scope?: string, kind?: PendingApproval['kind']): string[] {
	const trimmed = (scope ?? '').trim();
	if (!trimmed) return [];
	if (kind === 'tool_exec') {
		return [trimmed];
	}
	const seen = new Set<string>();
	const out: string[] = [];
	for (const part of trimmed.split(',')) {
		const item = part.trim();
		if (!item || seen.has(item)) continue;
		seen.add(item);
		out.push(item);
	}
	return out;
}

export function formatApprovalScopeInline(
	scope?: string,
	kind?: PendingApproval['kind']
): string {
	return parseApprovalScopes(scope, kind).join(', ');
}
