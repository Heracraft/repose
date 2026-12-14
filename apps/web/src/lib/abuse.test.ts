import { describe, expect, it } from 'vitest';
import { abuseStopReason, diskErrorsReason, diskStopReason, platformStopReason } from './abuse';

const le =
	'abuse_stopped: stopped: a cryptocurrency miner (xmrig) was running; mining is not allowed on repose, see the terms at https://repose.run/terms';

describe('abuseStopReason', () => {
	it('is the sentence for a project stopped for mining', () => {
		expect(abuseStopReason({ state: 'stopped', last_error: le })).toBe(
			'stopped: a cryptocurrency miner (xmrig) was running; mining is not allowed on repose, see the terms at https://repose.run/terms'
		);
	});
	it('is empty for another reason, another state, or none', () => {
		expect(
			abuseStopReason({ state: 'stopped', last_error: 'snapshot_failed: upload failed' })
		).toBe('');
		expect(abuseStopReason({ state: 'running', last_error: le })).toBe('');
		expect(abuseStopReason({ state: 'stopped', last_error: null })).toBe('');
	});
});

describe('disk pool stop and error reasons (I-1992, ENG-448)', () => {
	it('extracts disk_stopped, strips CLI start clause, and preserves fstrim recovery advice', () => {
		const raw =
			"disk_stopped: stopped: your host box-1's disk is nearly full and api was filling it, so repose stopped api to keep the others running. `repose start api` starts it again; to free the space, delete files in it and run `sudo fstrim -a`";
		const got = diskStopReason({ state: 'stopped', last_error: raw });
		expect(got).toContain('box-1');
		expect(got).not.toContain('repose start');
		expect(got).toContain('delete files');
		expect(got).toContain('sudo fstrim -a');
		expect(platformStopReason({ state: 'stopped', last_error: raw })).toBe(got);
		expect(diskStopReason({ state: 'running', last_error: raw })).toBe('');
	});

	it('extracts disk_errors on a running machine and strips trailing CLI restart command', () => {
		const raw =
			"disk_errors: your host box-1's disk filled up while api ran, so api's disk may be read-only. `repose restart api` checks and repairs it";
		const got = diskErrorsReason({ state: 'running', last_error: raw });
		expect(got).toContain('read-only');
		expect(got).not.toContain('repose restart');
		expect(diskErrorsReason({ state: 'stopped', last_error: raw })).toBe('');
	});
});
