import { describe, expect, it } from 'vitest';
import { hostStateWord, offlineHostLine } from './offlinehost';
import type { OwnedHost } from './api/types';

const host = (over: Partial<OwnedHost> = {}): OwnedHost => ({
	id: 'h1',
	name: 'mac-mini',
	state: 'unreachable',
	mem_bytes: 24 * 1024 ** 3,
	vcpus: 8,
	cores: 8,
	projects: 2,
	running_projects: 1,
	last_heartbeat_at: new Date(Date.UTC(2026, 10, 19, 12, 0, 0)).toISOString(),
	created_at: new Date(Date.UTC(2026, 10, 1)).toISOString(),
	...over
});

const now = Date.UTC(2026, 10, 19, 12, 14, 0);

describe('a host that has stopped answering', () => {
	it('says nothing while the host is answering', () => {
		expect(offlineHostLine({ host_id: 'h1', host_unreachable: false }, new Map(), now)).toBe('');
	});

	// The user's own Mac is named: they are the one who turns it back on
	// (DECISIONS I-1370).
	it('names a host the user owns, with how long it has been quiet', () => {
		const hosts = new Map([['h1', host()]]);
		const line = offlineHostLine({ host_id: 'h1', host_unreachable: true }, hosts, now);
		expect(line).toContain('mac-mini');
		expect(line).toMatch(/\b14m\b/);
	});

	it('leaves out a time it does not have', () => {
		const hosts = new Map([['h1', host({ last_heartbeat_at: undefined })]]);
		const line = offlineHostLine({ host_id: 'h1', host_unreachable: true }, hosts, now);
		expect(line).toContain('mac-mini');
		expect(line).not.toMatch(/\d/);
	});

	// A host of repose's is not the user's to fix, and is not theirs to
	// name either.
	it("names no host for a host of repose's", () => {
		const hosts = new Map([['h1', host()]]);
		const fleet = offlineHostLine({ host_id: 'host-01', host_unreachable: true }, hosts, now);
		expect(fleet).toBeTruthy();
		expect(fleet).not.toContain('host-01');
		expect(fleet).not.toContain('mac-mini');
		expect(offlineHostLine({ host_unreachable: true }, hosts, now)).toBe(fleet);
		// And so does a page whose own /hosts read failed.
		expect(offlineHostLine({ host_id: 'h1', host_unreachable: true }, new Map(), now)).toBe(fleet);
	});
});

describe('host states in the words a user reads', () => {
	it('matches what `repose host ls` prints', () => {
		expect(
			['registering', 'ready', 'unreachable', 'draining', 'retired', 'lost'].map(hostStateWord)
		).toEqual(['waiting', 'online', 'offline', 'removing', 'removed', 'removed']);
	});

	it('passes a state it does not know through', () => {
		expect(hostStateWord('something-new')).toBe('something-new');
	});
});
