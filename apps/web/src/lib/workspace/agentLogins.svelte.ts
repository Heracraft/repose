// Each machine's agent login list, and which login dialog is open. The list
// holds states and times only: an attempt's sign-in URL and device code stay
// in the open dialog (AgentLoginDialog.svelte) and are stripped here.
import { SvelteMap } from 'svelte/reactivity';
import * as api from './api';
import {
	AGENT_LOGIN_OPEN_KEY,
	isLiveAttempt,
	parseOpenMarker,
	withoutAttemptSecrets,
	type AgentLoginOpenMarker
} from './agentLogins';
import type { AgentKind, AgentLogin, WorkspaceEvent } from './types';

/** A list younger than this is not fetched again by a passive refresh. */
const FRESH_MS = 5_000;

interface MachineLogins {
	/** false once the daemon answered 404: the machine shows no entry point. */
	supported: boolean;
	agents: AgentLogin[];
	fetchedAt: number;
}

export interface AgentLoginDialogRequest {
	machine: string;
	agent: AgentKind;
	/** Start an attempt on open: the click that opened the dialog asked for it. */
	start: boolean;
	/** The failed turn the dialog was opened from: `done` then offers Run again. */
	rerun?: { threadId: string; turnIndex: number };
}

function sessionStore(): Storage | undefined {
	try {
		return globalThis.sessionStorage;
	} catch {
		return undefined;
	}
}

class AgentLoginsState {
	#machines = new SvelteMap<string, MachineLogins>();
	#inflight = new Map<string, Promise<void>>();
	#dialog = $state<AgentLoginDialogRequest | null>(null);

	/** The machine's agents, empty until loaded and on a machine with no agent logins. */
	list(machine: string | undefined): AgentLogin[] {
		if (!machine) return [];
		const entry = this.#machines.get(machine);
		return entry?.supported ? entry.agents : [];
	}

	/** Whether the machine's daemon serves agent logins. False until it has answered. */
	supported(machine: string | undefined): boolean {
		return !!machine && this.#machines.get(machine)?.supported === true;
	}

	find(machine: string | undefined, agent: AgentKind | undefined): AgentLogin | undefined {
		if (!agent) return undefined;
		return this.list(machine).find((a) => a.agent === agent);
	}

	get dialog(): AgentLoginDialogRequest | null {
		return this.#dialog;
	}

	/** Opens the login dialog for one agent and starts its login. Call it from a click. */
	open(
		machine: string,
		agent: AgentKind,
		opts?: { rerun?: { threadId: string; turnIndex: number } }
	): void {
		this.#dialog = { machine, agent, start: true, rerun: opts?.rerun };
		this.#mark({ machine, agent });
	}

	close(): void {
		this.#dialog = null;
		this.#mark(undefined);
	}

	/**
	 * After a reload: the dialog this tab had open comes back when its
	 * attempt is still live. It starts nothing.
	 */
	reopenIfLive(machine: string): void {
		if (this.#dialog) return;
		const marker = parseOpenMarker(sessionStore()?.getItem(AGENT_LOGIN_OPEN_KEY));
		if (!marker || marker.machine !== machine) return;
		const entry = this.find(machine, marker.agent);
		if (entry && isLiveAttempt(entry.attempt)) {
			this.#dialog = { machine, agent: marker.agent, start: false };
		} else if (this.#machines.has(machine)) {
			this.#mark(undefined);
		}
	}

	#mark(marker: AgentLoginOpenMarker | undefined): void {
		try {
			const storage = sessionStore();
			if (marker) storage?.setItem(AGENT_LOGIN_OPEN_KEY, JSON.stringify(marker));
			else storage?.removeItem(AGENT_LOGIN_OPEN_KEY);
		} catch {
			// A blocked storage: a reload then shows the row's "Continue" instead.
		}
	}

	/** Fetches the machine's list. `force` skips the freshness window. */
	refresh(machine: string, opts?: { force?: boolean }): Promise<void> {
		if (!machine) return Promise.resolve();
		const known = this.#machines.get(machine);
		if (!opts?.force && known && Date.now() - known.fetchedAt < FRESH_MS) {
			return Promise.resolve();
		}
		const running = this.#inflight.get(machine);
		if (running) return running;
		const p = (async () => {
			try {
				const res = await api.getAgentLogins(machine);
				this.#machines.set(machine, {
					supported: res !== null,
					agents: res ? res.agents.map(withoutAttemptSecrets) : [],
					fetchedAt: Date.now()
				});
				this.reopenIfLive(machine);
			} catch {
				// The machine did not answer: keep what was shown.
			} finally {
				this.#inflight.delete(machine);
			}
		})();
		this.#inflight.set(machine, p);
		return p;
	}

	/** One agent's newer state, from the dialog's own requests. */
	apply(machine: string, entry: AgentLogin): void {
		const known = this.#machines.get(machine);
		if (!known?.supported) return;
		const clean = withoutAttemptSecrets(entry);
		const has = known.agents.some((a) => a.agent === entry.agent);
		this.#machines.set(machine, {
			...known,
			agents: has
				? known.agents.map((a) => (a.agent === entry.agent ? clean : a))
				: [...known.agents, clean]
		});
	}

	/** `agent_login.updated`: the event names what changed and carries no URL or code. */
	noteEvent(event: WorkspaceEvent, machine: string | undefined): void {
		if (event.type !== 'agent_login.updated' || !machine) return;
		void this.refresh(machine, { force: true });
	}

	/** For tests and the preview route: a machine's list as given. */
	seed(machine: string, agents: AgentLogin[] | null): void {
		this.#machines.set(machine, {
			supported: agents !== null,
			agents: agents ? agents.map(withoutAttemptSecrets) : [],
			fetchedAt: Date.now()
		});
	}

	reset(): void {
		this.#machines.clear();
		this.#inflight.clear();
		this.#dialog = null;
	}
}

export const agentLogins = new AgentLoginsState();
