import { describe, expect, it } from 'vitest';
import {
	buildGrantDurationOptions,
	formatApprovalDuration,
	formatApprovalScopeInline,
	parseApprovalScopes
} from './approvalFormat';

describe('approvalFormat', () => {
	it('splits comma-separated connector scopes and deduplicates them', () => {
		expect(
			parseApprovalScopes(
				'actions:edit:heracraft/repose,repo:edit:heracraft/repose,repo:edit:heracraft/repose-internal',
				'connector_grant'
			)
		).toEqual([
			'actions:edit:heracraft/repose',
			'repo:edit:heracraft/repose',
			'repo:edit:heracraft/repose-internal'
		]);

		expect(parseApprovalScopes(' read , edit, read , ', 'connector_grant')).toEqual([
			'read',
			'edit'
		]);
		expect(parseApprovalScopes('', 'connector_grant')).toEqual([]);
	});

	it('preserves tool_exec patterns containing commas as a single scope', () => {
		expect(parseApprovalScopes('git diff --stat,{a,b}', 'tool_exec')).toEqual([
			'git diff --stat,{a,b}'
		]);
	});

	it('formats inline scopes with comma spaces', () => {
		expect(
			formatApprovalScopeInline('actions:edit:a/b,repo:edit:a/c', 'connector_grant')
		).toBe('actions:edit:a/b, repo:edit:a/c');
	});

	it('formats durations cleanly in minutes and hours', () => {
		expect(formatApprovalDuration(undefined)).toBe('4h');
		expect(formatApprovalDuration(1800)).toBe('30m');
		expect(formatApprovalDuration(3600)).toBe('1h');
		expect(formatApprovalDuration(7200)).toBe('2h');
		expect(formatApprovalDuration(28800)).toBe('8h');
	});

	it('includes non-preset requested durations in sorted order so selection stays visible', () => {
		expect(buildGrantDurationOptions(undefined).map((d) => d.label)).toEqual(['1h', '4h', '8h']);
		expect(buildGrantDurationOptions(3600).map((d) => d.label)).toEqual(['1h', '4h', '8h']);
		expect(buildGrantDurationOptions(7200)).toEqual([
			{ label: '1h', seconds: 3600 },
			{ label: '2h', seconds: 7200 },
			{ label: '4h', seconds: 14400 },
			{ label: '8h', seconds: 28800 }
		]);
		expect(buildGrantDurationOptions(1800).map((d) => d.label)).toEqual([
			'30m',
			'1h',
			'4h',
			'8h'
		]);
	});
});
