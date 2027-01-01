import { describe, expect, it } from 'vitest';
import {
	FRESH_MS,
	NUDGE_TITLE,
	ONBOARDING_KEY,
	ONBOARDING_STEPS,
	autoMode,
	cliStartCommands,
	connectedByCli,
	dismissed,
	initialStep,
	parseMode,
	parseStep,
	readSeen,
	stepBy,
	writeSeen
} from './onboarding';

const NOW = Date.parse('2026-12-17T12:00:00Z');
const fresh = new Date(NOW - 60_000).toISOString();
const old = new Date(NOW - FRESH_MS - 1).toISOString();
const signals = (tmux_clients = 0, agents = 0) => ({
	ssh_sessions: 0,
	tmux_clients,
	agents: Array.from({ length: agents }, (_, i) => ({ window: `w${i}` }) as never)
});

function memory(initial?: string) {
	const data = new Map<string, string>();
	if (initial !== undefined) data.set(ONBOARDING_KEY, initial);
	return {
		getItem: (k: string) => data.get(k) ?? null,
		setItem: (k: string, v: string) => void data.set(k, v)
	};
}

describe('query params', () => {
	it('reads the supported modes and nothing else', () => {
		expect(parseMode('walkthrough')).toBe('walkthrough');
		expect(parseMode('workspace-nudge')).toBe('workspace-nudge');
		expect(parseMode('workspace-first')).toBe('workspace-first');
		expect(parseMode('nudge')).toBeUndefined();
		expect(parseMode(null)).toBeUndefined();
	});
	it('reads steps 0 to 2 and nothing else', () => {
		expect(parseStep('0')).toBe(0);
		expect(parseStep('2')).toBe(2);
		for (const raw of ['3', '-1', '1.5', ' 1', '', 'two', null, undefined]) {
			expect(parseStep(raw), String(raw)).toBeUndefined();
		}
	});
});

describe('steps', () => {
	it('has a step per pip and names Desktop on the final step and nudge', () => {
		expect(ONBOARDING_STEPS).toHaveLength(3);
		expect(ONBOARDING_STEPS[2]).toEqual({
			key: 'workspace',
			label: 'Desktop',
			title: 'Try Repose Desktop after setup'
		});
		expect(NUDGE_TITLE).toBe('Get Repose Desktop');
	});
	it('moves one step and stops at both ends', () => {
		expect(stepBy(0, 1)).toBe(1);
		expect(stepBy(1, 1)).toBe(2);
		expect(stepBy(2, 1)).toBe(2);
		expect(stepBy(1, -1)).toBe(0);
		expect(stepBy(0, -1)).toBe(0);
	});
	it('opens on the CLI step', () => {
		expect(initialStep()).toBe(0);
	});
});

describe('connectedByCli', () => {
	it('is false until a CLI has reached the machine', () => {
		expect(connectedByCli({})).toBe(false);
		expect(connectedByCli({ signals: signals(), checkout: null })).toBe(false);
	});
	it('is true for an attached terminal, an agent or a reported checkout', () => {
		expect(connectedByCli({ signals: signals(1) })).toBe(true);
		expect(connectedByCli({ signals: signals(0, 1) })).toBe(true);
		expect(connectedByCli({ checkout: 'acme-api' })).toBe(true);
		expect(connectedByCli({ checkout: '' })).toBe(true);
	});
});

describe('autoMode', () => {
	it('walks a fresh machine no CLI has reached through the steps', () => {
		expect(autoMode({ created_at: fresh }, {}, NOW)).toBe('walkthrough');
	});
	it('nudges toward Workspace once a CLI has', () => {
		expect(autoMode({ created_at: fresh, checkout: 'acme-api' }, {}, NOW)).toBe('workspace-nudge');
		expect(autoMode({ created_at: fresh, signals: signals(1) }, { walkthrough: true }, NOW)).toBe(
			'workspace-nudge'
		);
	});
	it('opens nothing this browser dismissed', () => {
		expect(autoMode({ created_at: fresh }, { walkthrough: true }, NOW)).toBeUndefined();
		expect(
			autoMode({ created_at: fresh, checkout: 'acme-api' }, { nudge: true }, NOW)
		).toBeUndefined();
	});
	it('opens nothing on an old machine or an unreadable date', () => {
		expect(autoMode({ created_at: old }, {}, NOW)).toBeUndefined();
		expect(autoMode({ created_at: old, checkout: 'acme-api' }, {}, NOW)).toBeUndefined();
		expect(autoMode({ created_at: '' }, {}, NOW)).toBeUndefined();
	});
});

describe('dismissed', () => {
	it('settles the walkthrough alone', () => {
		expect(dismissed({}, 'walkthrough')).toEqual({ walkthrough: true });
	});
	it('leaves the nudge to open after a walkthrough', () => {
		const seen = dismissed({}, 'walkthrough');
		expect(autoMode({ created_at: fresh, checkout: 'acme-api' }, seen, NOW)).toBe(
			'workspace-nudge'
		);
	});
	it('settles the nudge and keeps what was there', () => {
		expect(dismissed({ walkthrough: true }, 'workspace-nudge')).toEqual({
			walkthrough: true,
			nudge: true
		});
		expect(dismissed({}, 'workspace-nudge')).toEqual({ nudge: true });
		expect(dismissed({}, 'workspace-first')).toEqual({ workspaceFirst: true });
	});
});

describe('cliStartCommands', () => {
	it('lists commands to copy and no row to type by hand', () => {
		for (const signedIn of [false, true]) {
			const commands = cliStartCommands(signedIn);
			expect(commands.every((c) => c.copy !== false)).toBe(true);
			expect(commands.some((c) => c.command.startsWith('cd '))).toBe(false);
			expect(commands.at(-1)?.command.endsWith('repose run')).toBe(true);
		}
	});

	it('leaves the login out for a host that already signed the CLI in', () => {
		expect(cliStartCommands(false).some((c) => c.command.includes('repose login'))).toBe(true);
		expect(cliStartCommands(true).some((c) => c.command.includes('repose login'))).toBe(false);
	});
});

describe('storage', () => {
	it('reads back what it wrote', () => {
		const store = memory();
		writeSeen(store, { walkthrough: true });
		expect(readSeen(store)).toEqual({ walkthrough: true, nudge: false, workspaceFirst: false });
	});
	it('reads nothing from an empty, broken or foreign value', () => {
		expect(readSeen(memory())).toEqual({});
		expect(readSeen(memory('{'))).toEqual({});
		expect(readSeen(memory('"yes"'))).toEqual({});
		expect(readSeen(memory('{"walkthrough":"true"}'))).toEqual({
			walkthrough: false,
			nudge: false,
			workspaceFirst: false
		});
		expect(readSeen(undefined)).toEqual({});
	});
	it('survives a storage that throws', () => {
		const blocked = {
			getItem: () => {
				throw new Error('blocked');
			},
			setItem: () => {
				throw new Error('blocked');
			}
		};
		expect(readSeen(blocked)).toEqual({});
		expect(() => writeSeen(blocked, { nudge: true })).not.toThrow();
		expect(() => writeSeen(undefined, { nudge: true })).not.toThrow();
	});
});
