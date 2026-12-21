import { describe, expect, it } from 'vitest';
import {
	countRunningApps,
	filterPreviewablePorts,
	pickPreferredPreviewPort,
	portName,
	shouldAutoReloadPreview
} from './ports';
import type { ListeningPort } from './types';

function makePort(overrides: Partial<ListeningPort> & { port: number }): ListeningPort {
	return {
		host: '127.0.0.1',
		pid: 1234,
		process: 'node',
		title: `App ${overrides.port}`,
		http_ok: true,
		...overrides
	};
}

describe('workspace preview port helpers', () => {
	it('filters database, broker, platform trigger, and self ports', () => {
		const ports: ListeningPort[] = [
			makePort({ port: 5432, process: 'postgres', http_ok: false }),
			makePort({ port: 6379, process: 'redis', http_ok: false }),
			makePort({ port: 9227, process: 'repose-trigger', http_ok: false }),
			makePort({ port: 5173, title: 'Self UI', http_ok: true }),
			makePort({ port: 4173, title: 'Vite Preview', http_ok: true }),
			makePort({ port: 3000, title: 'Blog', http_ok: true })
		];
		const filtered = filterPreviewablePorts(ports, 5173);
		expect(filtered.map((p) => p.port)).toEqual([4173, 3000]);
	});

	it('prefers http_ok ports over non-http listeners when picking default preview port', () => {
		const ports: ListeningPort[] = [
			makePort({ port: 5432, http_ok: false }),
			makePort({ port: 8000, http_ok: false }),
			makePort({ port: 4173, http_ok: true })
		];
		expect(pickPreferredPreviewPort(ports)?.port).toBe(4173);
	});

	it('detects auto-reload transitions when a port finishes booting or restarts under a new PID', () => {
		const booting = { port: 3000, pid: 100, httpOk: false };
		const ready = makePort({ port: 3000, pid: 100, http_ok: true });
		expect(shouldAutoReloadPreview(booting, ready)).toBe(true);

		const steady = { port: 3000, pid: 100, httpOk: true };
		expect(shouldAutoReloadPreview(steady, ready)).toBe(false);

		const restarted = makePort({ port: 3000, pid: 205, http_ok: true });
		expect(shouldAutoReloadPreview(steady, restarted)).toBe(true);

		const restartedNotReady = makePort({ port: 3000, pid: 205, http_ok: false });
		expect(shouldAutoReloadPreview(steady, restartedNotReady)).toBe(false);

		const otherPort = makePort({ port: 4173, pid: 300, http_ok: true });
		expect(shouldAutoReloadPreview(steady, otherPort)).toBe(false);
	});
});

describe('port names and the app count', () => {
	it('counts only apps that answer', () => {
		const ports = [
			makePort({ port: 5173 }),
			makePort({ port: 5174 }),
			makePort({ port: 5175, http_ok: false }),
			makePort({ port: 5432 })
		];
		expect(countRunningApps(ports)).toBe(2);
	});

	it('names a port by the first thing that says more than its number', () => {
		expect(portName({ port: 3000, title: 'Port 3000', framework: 'Vite', process: 'node' })).toBe(
			'Vite'
		);
		expect(portName({ port: 3000, title: '', process: '' })).toBe('');
	});
});
