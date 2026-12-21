// A host that holds the login itself sends the dashboard client's requests
// (DECISIONS I-2624). Repose Desktop keeps the token in its daemon, so the
// page there has none to send: it registers a relay, and client.ts hands
// each request to it in place of fetch. No relay is the browser's own
// behaviour, unchanged.

export interface ApiRelayInit {
	method: string;
	/** The JSON body, already serialised. */
	body?: string;
}

/** Sends one request for an api path (`/hosts`, `/projects?…`) and resolves the api's answer. */
export type ApiRelay = (path: string, init: ApiRelayInit) => Promise<Response>;

let relay: ApiRelay | null = null;

export function setApiRelay(next: ApiRelay | null): void {
	relay = next;
}

export function getApiRelay(): ApiRelay | null {
	return relay;
}
