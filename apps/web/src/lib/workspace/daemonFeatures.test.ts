import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: '',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import * as api from './api';
import { daemonCan, daemonLacks, forgetDaemon } from './daemonFeatures';
import { registerWorkspaceHost, resetWorkspaceHost, webHost } from './host';
import { workspaceMode } from './mode.svelte';
import type { HealthResponse } from './types';

const says = (features?: string[]) =>
	vi.fn(async () => ({ ok: true, features }) as unknown as HealthResponse);

describe('daemonCan', () => {
	afterEach(() => {
		forgetDaemon();
		resetWorkspaceHost();
		workspaceMode.setModeForTest('detecting');
	});

	it('says no only when the daemon left the word out', async () => {
		const ask = says(['usage']);
		expect(await daemonCan('m', 'usage', ask)).toBe(true);
		expect(await daemonCan('m', 'goals', ask)).toBe(false);
		expect(ask).toHaveBeenCalledTimes(1);
	});

	it('leaves a daemon from before the list to answer for itself', async () => {
		expect(await daemonCan('m', 'goals', says())).toBe(true);
		daemonLacks('m', 'goals');
		expect(await daemonCan('m', 'goals', says())).toBe(false);
		expect(await daemonCan('m', 'usage', says())).toBe(true);
		forgetDaemon('m');
		expect(await daemonCan('m', 'goals', says())).toBe(true);
	});

	it('asks again after no answer, and after another daemon has come', async () => {
		const silent = vi.fn(async () => Promise.reject(new Error('away')));
		expect(await daemonCan('m', 'goals', silent)).toBe(true);
		expect(await daemonCan('m', 'goals', says([]))).toBe(false);
		forgetDaemon('m');
		expect(await daemonCan('m', 'goals', says(['goals']))).toBe(true);
	});

	it('forgets cached features on reconnect in local mode and with a host-supplied connectEvents', async () => {
		// Host-supplied connectEvents (e.g. Desktop): onReconnect clears cached features.
		let hostReconnect: (() => void) | undefined;
		registerWorkspaceHost({
			...webHost,
			transport: {
				api: {
					connectEvents(handlers) {
						hostReconnect = handlers.onReconnect;
						return { close: () => {} };
					}
				}
			}
		});
		expect(await daemonCan('m', 'goals', says([]))).toBe(false);
		const onReconnect = vi.fn();
		const h1 = api.connectEvents({ onEvent: () => {}, onReconnect }, { machine: 'm' });
		hostReconnect?.();
		expect(onReconnect).toHaveBeenCalledTimes(1);
		expect(await daemonCan('m', 'goals', says(['goals']))).toBe(true);
		h1.close();
		resetWorkspaceHost();

		// Built-in EventSource in local mode (no target machine): reconnect clears cached features.
		workspaceMode.setModeForTest('local');
		const origES = globalThis.EventSource;
		const sources: Array<{ onopen: (() => void) | null; onerror: (() => void) | null; close: () => void }> = [];
		class FakeES {
			onopen: (() => void) | null = null;
			onmessage: ((ev: MessageEvent) => void) | null = null;
			onerror: (() => void) | null = null;
			constructor() {
				sources.push(this);
			}
			addEventListener() {}
			close() {}
		}
		(globalThis as unknown as { EventSource: unknown }).EventSource = FakeES;
		vi.useFakeTimers();
		try {
			forgetDaemon();
			expect(await daemonCan('local', 'goals', says([]))).toBe(false);
			const h2 = api.connectEvents({ onEvent: () => {} });
			sources[0].onopen?.();
			sources[0].onerror?.();
			await vi.advanceTimersByTimeAsync(1_000);
			sources[1].onopen?.();
			expect(await daemonCan('local', 'goals', says(['goals']))).toBe(true);
			h2.close();
		} finally {
			vi.useRealTimers();
			(globalThis as unknown as { EventSource: unknown }).EventSource = origES;
		}
	});
});
