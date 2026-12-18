// Where a connect page sends you once the provider is connected, when a
// page sent you here with `?return=/billing`. The value comes from the
// URL, so only a path inside the dashboard passes: one leading slash, no
// host, no scheme, no backslash and no control character. Anything else
// is dropped and the connect page goes to the connector as it always did.

const KEY = 'repose.connect.return';
const BASE = 'https://repose.invalid';

/** The path to return to, or undefined when `raw` is not a dashboard path. */
export function safeReturnPath(raw: string | null | undefined): string | undefined {
	if (!raw || raw.length > 512) return undefined;
	if (!raw.startsWith('/') || raw.startsWith('//')) return undefined;
	// eslint-disable-next-line no-control-regex -- control characters are what this refuses
	if (/[\\\u0000-\u001f\u007f]/.test(raw)) return undefined;
	let url: URL;
	try {
		url = new URL(raw, BASE);
	} catch {
		return undefined;
	}
	if (url.origin !== BASE) return undefined;
	// A browser reads "/%5Cevil.example" and "/./" as written; the path
	// the parser made must be the one that was asked for.
	if (!raw.startsWith(url.pathname)) return undefined;
	// Returning to a connect page would loop.
	if (url.pathname.startsWith('/connectors/connect')) return undefined;
	return `${url.pathname}${url.search}`;
}

type Store = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

function store(): Store | undefined {
	try {
		return sessionStorage;
	} catch {
		return undefined;
	}
}

/**
 * Keeps the return path for one provider across GitHub's round trip,
 * which comes back without the query this page was opened with. One tab,
 * one provider: a later connect of another provider never inherits it.
 */
export function keepReturn(kind: string, path: string, s: Store | undefined = store()): void {
	try {
		s?.setItem(KEY, JSON.stringify({ kind, path }));
	} catch {
		// No storage: the connect ends on the connector's page.
	}
}

export function forgetReturn(s: Store | undefined = store()): void {
	try {
		s?.removeItem(KEY);
	} catch {
		// no storage
	}
}

/** The kept path for this provider, validated again on the way out. */
export function keptReturn(kind: string, s: Store | undefined = store()): string | undefined {
	try {
		const raw = s?.getItem(KEY);
		if (!raw) return undefined;
		const v = JSON.parse(raw) as { kind?: unknown; path?: unknown };
		if (v.kind !== kind || typeof v.path !== 'string') return undefined;
		return safeReturnPath(v.path);
	} catch {
		return undefined;
	}
}
