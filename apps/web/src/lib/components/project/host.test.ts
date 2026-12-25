import { describe, expect, it } from 'vitest';
import { ApiError } from '$lib/api/errors';
import type { GuestState, OwnedHost } from '$lib/api/types';
import {
	capacityRefusalText,
	NO_RUNTIME_HOST,
	destroyRefusalMessage,
	errorBannerText,
	hostCell,
	isProjectUUID,
	offlineHostText,
	ownHostName,
	projectHostLabel,
	projectRowReason,
	baseDownloadText,
	waitingForHostText
} from './host';

const host = (over: Partial<OwnedHost> = {}): OwnedHost => ({
	id: 'h1',
	name: 'mac-mini',
	state: 'ready',
	mem_bytes: 24 * 1024 ** 3,
	vcpus: 8,
	cores: 8,
	projects: 1,
	running_projects: 1,
	last_heartbeat_at: new Date(Date.UTC(2026, 10, 19, 12, 0, 0)).toISOString(),
	created_at: new Date(Date.UTC(2026, 10, 1)).toISOString(),
	...over
});

const NOW = Date.UTC(2026, 10, 19, 12, 14, 0);

describe('host readout (I-1392)', () => {
	it('names an owned host from project.host_name without reading /hosts', () => {
		expect(ownHostName({ host_id: 'h1', host_name: 'mac-mini' })).toBe('mac-mini');
		expect(hostCell({ host_id: 'h1', host_name: 'mac-mini' })).toBe('mac-mini');
	});

	it('returns repose for fleet machines and - for unplaced machines', () => {
		expect(hostCell({ host_id: 'host-02' })).toBe('repose');
		expect(hostCell({})).toBe('-');
	});

	it('falls back to the offline hosts map when an older api omits host_name', () => {
		const hosts = new Map([['h1', host()]]);
		expect(ownHostName({ host_id: 'h1' }, hosts)).toBe('mac-mini');
		expect(hostCell({ host_id: 'h1' }, hosts)).toBe('mac-mini');
	});

	it('shows the detail host label only when this or another listed machine is on an owned host', () => {
		const fleet = { host_id: 'host-02' };
		const own = { host_id: 'h1', host_name: 'mac-mini' };
		const unplaced = {};

		expect(projectHostLabel(fleet, [fleet])).toBeUndefined();
		expect(projectHostLabel(own, undefined)).toBe('mac-mini');
		expect(projectHostLabel(fleet, [own, fleet])).toBe('repose');
		expect(projectHostLabel(unplaced, [own, unplaced])).toBe('-');
	});
});

describe('offlineHostText', () => {
	it('names an owned host from host_name even before /hosts resolves', () => {
		const text = offlineHostText(
			{ host_id: 'h1', host_name: 'mac-mini', host_unreachable: true },
			new Map(),
			NOW
		);
		expect(text).toContain('mac-mini');
		// No heartbeat read yet, so no quiet duration.
		expect(text).not.toMatch(/\d/);
	});

	it('adds the quiet duration once /hosts carries last_heartbeat_at', () => {
		const hosts = new Map([['h1', host({ state: 'unreachable' })]]);
		const text = offlineHostText(
			{ host_id: 'h1', host_name: 'mac-mini', host_unreachable: true },
			hosts,
			NOW
		);
		expect(text).toContain('mac-mini');
		expect(text).toMatch(/\b14m\b/);
	});

	it('names no host for a fleet host', () => {
		const fleet = offlineHostText({ host_id: 'host-02', host_unreachable: true }, new Map(), NOW);
		expect(fleet).toBeTruthy();
		expect(fleet).not.toContain('host-02');
		expect(fleet).not.toMatch(/\d/);
	});
});

describe('a create waiting for Ubuntu to reach its host (I-2677)', () => {
	it('names the host and how far it is, on the row too, and only while it waits', () => {
		const p = {
			state: 'creating' as const,
			last_error: null,
			host_name: 'mini',
			base_download: { percent: 62 }
		};
		expect(baseDownloadText(p)).toContain('mini');
		expect(baseDownloadText(p)).toContain('62%');
		expect(projectRowReason(p)).toBe(baseDownloadText(p));
		expect(baseDownloadText({ ...p, state: 'running' })).toBe('');
		expect(baseDownloadText({ state: 'creating' })).toBe('');
	});
});

describe('a create waiting for its host (I-1700)', () => {
	it('names a Mac as your Mac and any other host by its name, on the row too', () => {
		const mac = {
			state: 'creating' as const,
			last_error: null,
			waiting_for_host: { name: 'mac-mini', provider: 'mac' }
		};
		const text = waitingForHostText(mac);
		expect(text).toContain('mac-mini');
		expect(text).toContain('Mac');
		expect(projectRowReason(mac)).toBe(text);
		const metal = waitingForHostText({
			state: 'creating',
			waiting_for_host: { name: 'box-1', provider: 'metal' }
		});
		expect(metal).toContain('box-1');
		expect(metal).not.toContain('Mac');
	});
	it('says nothing once the machine is past creating', () => {
		expect(
			waitingForHostText({
				state: 'running',
				waiting_for_host: { name: 'mac-mini', provider: 'mac' }
			})
		).toBe('');
		expect(waitingForHostText({ state: 'creating', waiting_for_host: null })).toBe('');
	});
});

describe('error and capacity copy', () => {
	const fleetErr = new ApiError({ code: 'capacity', message: 'no host with capacity' }, 503, null);

	it('formats errorBannerText and projectRowReason from last_error', () => {
		const said = 'your host stalehost has not registered yet';
		const p = { state: 'error' as const, last_error: `capacity: ${said}` };
		expect(projectRowReason(p)).toBe(said);
		expect(errorBannerText(p)).toBe('Your host stalehost has not registered yet.');
	});

	it('preserves existing terminal punctuation in errorBannerText', () => {
		expect(
			errorBannerText({ state: 'error', last_error: 'boot_failed: the machine did not boot.' })
		).toBe('The machine did not boot.');
	});

	it('surfaces own-host capacity refusals instead of the generic fleet message', () => {
		const ownErr = new ApiError(
			{
				code: 'capacity',
				message: 'your host stalehost has not registered yet',
				detail: { reason: 'no_own_host', host: 'stalehost', host_state: 'registering' }
			},
			503,
			null
		);
		expect(capacityRefusalText(ownErr)).toBe('Your host stalehost has not registered yet.');

		// The fleet's refusal is one fixed line, whatever the api said, and not the own host's.
		const fleet = capacityRefusalText(fleetErr);
		expect(fleet).toBeTruthy();
		expect(fleet).not.toBe(capacityRefusalText(ownErr));
		const other = new ApiError({ code: 'capacity', message: 'all hosts are full' }, 503, null);
		expect(capacityRefusalText(other)).toBe(fleet);
	});

	it('says why when no host runs the kind of machine (no_runtime_host, I-1538)', () => {
		const err = new ApiError(
			{
				code: 'capacity',
				message: 'no host with capacity',
				detail: { reason: 'no_runtime_host', hosted_allowed: true }
			},
			503,
			null
		);
		expect(capacityRefusalText(err)).toBe(NO_RUNTIME_HOST);
		expect(capacityRefusalText(err)).not.toBe(capacityRefusalText(fleetErr));
	});
});

describe('destroyRefusalMessage', () => {
	const conflict = (message = 'an operation is in progress') =>
		new ApiError({ code: 'conflict', message }, 409, null);

	const refusal = (state: GuestState) => destroyRefusalMessage(conflict(), state);

	it('names the active transition state when destroy conflicts with an operation in progress', () => {
		const active = ['starting', 'creating', 'stopping', 'destroying'] as const;
		// One line per state in progress, and none of them the settled one.
		expect(new Set([...active.map(refusal), refusal('running')]).size).toBe(active.length + 1);
		expect(refusal('starting')).toContain('starting');
		expect(refusal('stopping')).toContain('stopping');
	});

	it('falls back to one operation message when state is settled', () => {
		expect(refusal('running')).toBeTruthy();
		expect(refusal('stopped')).toBe(refusal('running'));
	});

	it('returns undefined for non-conflict errors', () => {
		expect(
			destroyRefusalMessage(
				new ApiError({ code: 'internal', message: 'internal' }, 500, null),
				'starting'
			)
		).toBeUndefined();
	});
});

describe('isProjectUUID and disk pool row reasons (ENG-432, ENG-448)', () => {
	it('distinguishes canonical UUIDs from project slugs', () => {
		expect(isProjectUUID('01900000-0000-7000-8000-000000000001')).toBe(true);
		expect(isProjectUUID('my-project-slug')).toBe(false);
		expect(isProjectUUID('')).toBe(false);
	});

	it('surfaces disk_errors on running rows and disk_stopped on stopped rows', () => {
		expect(
			projectRowReason({
				state: 'running',
				last_error: "disk_errors: your host box's disk filled up. `repose restart app` repairs it"
			})
		).toContain('disk filled up');
		expect(
			projectRowReason({
				state: 'stopped',
				last_error:
					'disk_stopped: your host box ran out of disk space. `repose start app` starts it'
			})
		).toContain('out of disk space');
	});
});
