import { describe, expect, it } from 'vitest';
import type { ConnectorGrant } from '$lib/api/types';
import { historyRows } from './grantHistory';

const g = (
	id: string,
	via: ConnectorGrant['granted_via'],
	start: string,
	end: string,
	reason: string,
	guest = 'g1'
): ConnectorGrant =>
	({
		id,
		connector: 'github',
		connector_id: 'c1',
		kind: 'github',
		project_id: 'p1',
		project: 'web',
		guest_id: guest,
		scope: 'editor',
		state: 'ended',
		starts_at: `2026-12-02T${start}:00Z`,
		expires_at: `2026-12-02T${start}:00Z`,
		ended_at: `2026-12-02T${end}:00Z`,
		end_reason: reason,
		granted_via: via
	}) as ConnectorGrant;

describe('historyRows', () => {
	it('folds one run of automatic grants into one row, first start to last end', () => {
		const rows = historyRows([
			g('a3', 'automatic', '12:00', '13:28', 'stopped'),
			g('a1', 'automatic', '08:50', '09:50', 'expired'),
			g('a2', 'automatic', '10:10', '11:10', 'expired')
		]);
		expect(rows).toHaveLength(1);
		expect(rows[0].first.id).toBe('a1');
		expect(rows[0].starts_at).toBe('2026-12-02T08:50:00Z');
		expect(rows[0].ended_at).toBe('2026-12-02T13:28:00Z');
		expect(rows[0].end_reason).toBe('stopped');
	});

	it('starts a new row after the machine stops, and keeps given grants apart', () => {
		const rows = historyRows([
			g('a1', 'automatic', '08:00', '09:00', 'stopped'),
			g('a2', 'automatic', '10:00', '11:00', 'expired'),
			g('d1', 'dashboard', '10:30', '11:30', 'expired'),
			g('d2', 'dashboard', '11:40', '12:40', 'revoked'),
			g('s1', 'standing', '10:00', '18:00', 'replaced'),
			g('s2', 'standing', '18:00', '19:00', 'stopped')
		]);
		expect(rows.map((r) => r.first.id)).toEqual(['s1', 'd2', 'd1', 'a2', 'a1']);
		expect(rows[0].ended_at).toBe('2026-12-02T19:00:00Z');
	});

	it('keeps runs of different machines apart', () => {
		const rows = historyRows([
			g('a1', 'automatic', '08:00', '09:00', 'expired', 'g1'),
			g('a2', 'automatic', '08:10', '09:10', 'expired', 'g2')
		]);
		expect(rows).toHaveLength(2);
	});
});
