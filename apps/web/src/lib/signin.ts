// The sign-in flow's shared parts: where a sign-in may come back to, the
// href the sign-in links carry, the shape of the cookie that carries one
// flow's PKCE verifier from /signin to /callback, and the URL building.
//
// DECISIONS I-864, I-878. The landing page is prerendered, so its primary
// call to action has to work before the bundle has hydrated and when the
// bundle never arrives. `GET /signin` starts the OIDC flow on the server,
// which is the only way an `<a href>` can start it: the client flow in
// `auth.svelte.ts` builds its authorization URL in the browser, so until
// that code has run there is no URL to put in an href.
//
// Nothing here reads a secret. The Logto app is a public client (PKCE, no
// client secret), and the three values the flow needs are the same
// PUBLIC_* ones the browser already has.
import { resolve } from '$app/paths';

/** The query parameter `/signin` reads the post-sign-in path from. */
export const RETURN_PARAM = 'return';

/** Where sign-in lands when the caller names no return path. */
export const DEFAULT_RETURN = '/projects' as const;

/**
 * The pages a sign-in may come back to in place of {@link DEFAULT_RETURN}:
 * these paths and no others (Guide B 1.11). The landing's "Start a free
 * week" comes back to /billing, where the plans are. The browser flow
 * (lib/auth.svelte) and `GET /signin` share this one list, so neither can
 * send a visitor somewhere the other would not. `/signin` takes its
 * `?return=` from a URL, which is why it matches the whole value against
 * this list rather than checking the shape of whatever arrived.
 */
export const RETURN_PATHS = ['/billing', '/workspace'] as const;
export type ReturnPath = (typeof RETURN_PATHS)[number];

/**
 * A notification's link to the dialog for an agent's secret question
 * (DECISIONS I-929): `/projects/<id>?answer=<question id>`, both ids
 * UUIDs and nothing else, so the one shape that is not a fixed path still
 * names only a page of this site. A phone that opens the link signed out
 * comes back to it after sign-in.
 */
export type AnswerReturn = `/projects/${string}?answer=${string}`;
const UUID = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
const ANSWER_RETURN = new RegExp(`^/projects/${UUID}\\?answer=${UUID}$`);

/** Whether v is an {@link AnswerReturn}, whole. */
export function isAnswerReturn(v: unknown): v is AnswerReturn {
	return typeof v === 'string' && ANSWER_RETURN.test(v);
}

/**
 * A hosted pass link (`/try/<code>`, I-2111): a lowercase slug of 3-64
 * characters and nothing else, so a signed-out visitor returns to the pass
 * page after sign-in without opening an arbitrary redirect.
 */
export type TryReturn = `/try/${string}`;
const TRY_RETURN = /^\/try\/[a-z0-9][a-z0-9-]{2,63}$/;

/** Whether v is a {@link TryReturn}, whole. */
export function isTryReturn(v: unknown): v is TryReturn {
	return typeof v === 'string' && TRY_RETURN.test(v) && !v.endsWith('-');
}

/**
 * The dashboard's own pages: the seven prefixes a signed-out visitor needs
 * sign-in for, and so the seven a sign-in may come back to when the
 * browser remembered where they opened (ENG-44, ENG-137, I-2330). One
 * definition, read by the layout's guard and by the return rule, so the
 * two cannot disagree about what a private page is.
 *
 * Safe as a return target by construction and not by trust: the pattern
 * is anchored and its second character is the start of one of seven
 * words, so no value matching it can be `//evil.com` or anything but a
 * path of this site. It is never read from a URL -- `GET /signin` takes
 * its `?return=` from one and still matches whole paths against
 * {@link RETURN_PATHS} alone, because that is the query anyone can put
 * in a link. This one is only ever a URL the browser itself was just on.
 */
const PRIVATE_PATH = /^\/(projects|questions|billing|settings|workspace|hosts|connectors)(\/|$)/;

/** Whether p is one of the dashboard's own pages. */
export function isPrivatePath(p: string): boolean {
	return PRIVATE_PATH.test(p);
}

/**
 * Whether v is a safe same-origin private return target (pathname with
 * optional query and fragment, I-2330). Rejects scheme-relative URLs,
 * backslashes, control characters, and `..` traversal segments.
 */
export function isPrivateReturn(v: unknown): v is string {
	if (typeof v !== 'string' || !v.startsWith('/') || v.startsWith('//') || v.includes('\\')) {
		return false;
	}
	if (/[\r\n\t\0]/.test(v)) return false;
	try {
		const parsed = new URL(v, 'https://repose.invalid');
		if (parsed.origin !== 'https://repose.invalid') return false;
		const rawPath = v.split(/[?#]/, 1)[0];
		if (parsed.pathname !== rawPath) return false;
		return isPrivatePath(parsed.pathname);
	} catch {
		return false;
	}
}

/** Extracts the full safe private return target (path + query + hash) from a URL. */
export function privateReturnOf(url: URL): string | undefined {
	const candidate = `${url.pathname}${url.search}${url.hash}`;
	return isPrivateReturn(candidate) ? candidate : undefined;
}

/**
 * Target to return to for a signed-out visitor on a private route (ENG-137).
 * Falls back to pathname alone when query/hash fails normalization (for
 * example a backslash in the query string) so the route still proceeds.
 */
export function autoSignInTargetOf(url: URL): string | undefined {
	const full = privateReturnOf(url);
	if (full) return full;
	return isPrivateReturn(url.pathname) ? url.pathname : undefined;
}

export type PrivateRouteDecision =
	| { kind: 'public'; resetSuppressed: true }
	| { kind: 'authenticated' }
	| { kind: 'fallback'; target: string | undefined }
	| { kind: 'redirect'; target: string };

/**
 * Decides what the root layout does for the current route and auth state
 * (ENG-137, I-2330): public routes clear suppression, private routes while
 * suppressed or unnormalizable show the plain Sign in fallback, and normal
 * signed-out private visits start direct sign-in.
 */
export function privateRouteAction(opts: {
	url: URL;
	authenticated: boolean;
	suppressed: boolean;
}): PrivateRouteDecision {
	if (!isPrivatePath(opts.url.pathname)) {
		return { kind: 'public', resetSuppressed: true };
	}
	if (opts.authenticated) {
		return { kind: 'authenticated' };
	}
	const target = autoSignInTargetOf(opts.url);
	if (opts.suppressed || !target) {
		return { kind: 'fallback', target };
	}
	return { kind: 'redirect', target };
}

/** Returns global sessionStorage, or null if absent or blocked by SecurityError. */
export function safeSessionStorage(): Storage | null {
	try {
		return typeof sessionStorage !== 'undefined' ? sessionStorage : null;
	} catch {
		return null;
	}
}

/** sessionStorage key holding timestamps of recent automatic sign-in redirects (I-2330). */
export const AUTO_SIGNIN_KEY = 'repose-signin-attempts';
/** Sliding window bounding automatic sign-in redirects on private routes (I-2330). */
export const AUTO_SIGNIN_WINDOW_MS = 60_000;
/** Minimum interval between consecutive automatic sign-in redirects (I-2330). */
export const AUTO_SIGNIN_COOLDOWN_MS = 10_000;
/** Maximum automatic sign-in redirects allowed inside AUTO_SIGNIN_WINDOW_MS (I-2330). */
export const AUTO_SIGNIN_MAX = 2;

function readAutoSignInAttempts(
	storage: Pick<Storage, 'getItem'> | null | undefined,
	now: number
): number[] | undefined {
	if (!storage) return undefined;
	try {
		const raw = storage.getItem(AUTO_SIGNIN_KEY);
		if (!raw) return [];
		const parsed: unknown = JSON.parse(raw);
		if (!Array.isArray(parsed)) return [];
		return parsed.filter(
			(t): t is number =>
				typeof t === 'number' && Number.isFinite(t) && t <= now && now - t < AUTO_SIGNIN_WINDOW_MS
		);
	} catch {
		return undefined;
	}
}

/** Whether another automatic sign-in redirect is safe to start without looping (I-2330). */
export function canAutoSignIn(
	storage: Pick<Storage, 'getItem'> | null | undefined,
	now = Date.now()
): boolean {
	const recent = readAutoSignInAttempts(storage, now);
	if (recent === undefined) return false;
	if (recent.length >= AUTO_SIGNIN_MAX) return false;
	const last = recent[recent.length - 1];
	if (last !== undefined && now - last < AUTO_SIGNIN_COOLDOWN_MS) return false;
	return true;
}

/** Records an automatic sign-in redirect attempt. Returns false if storage is unavailable (I-2330). */
export function recordAutoSignIn(
	storage: Pick<Storage, 'getItem' | 'setItem'> | null | undefined,
	now = Date.now()
): boolean {
	const recent = readAutoSignInAttempts(storage, now);
	if (!storage || recent === undefined) return false;
	try {
		recent.push(now);
		storage.setItem(AUTO_SIGNIN_KEY, JSON.stringify(recent));
		return true;
	} catch {
		return false;
	}
}

/** Clears recorded automatic sign-in attempts (after deliberate sign-out or manual Sign in). */
export function clearAutoSignIn(storage: Pick<Storage, 'removeItem'> | null | undefined): void {
	if (!storage) return;
	try {
		storage.removeItem(AUTO_SIGNIN_KEY);
	} catch {
		// Storage unavailable.
	}
}

/** Everywhere a completed sign-in may land. */
export type SignInReturn = ReturnPath | typeof DEFAULT_RETURN | AnswerReturn | TryReturn;

/** The href for a return path: a fixed one through resolve, an answer or pass link as it is. */
export function returnHref(r: SignInReturn): string {
	if (isAnswerReturn(r) || isTryReturn(r)) return r;
	if (r === '/workspace') return resolve('/(workspace)/workspace');
	return resolve(r);
}

/** The path Logto is told to come back to, and the only path the cookie below is sent to. */
export const CALLBACK_PATH = '/callback';

/** The cookie that carries one flow's verifier, state and return path. */
export const SIGNIN_COOKIE = 'repose_signin';

/** How long a started flow stays completable, in seconds. */
export const SIGNIN_COOKIE_MAX_AGE = 600;

/** What the cookie holds. The verifier never reaches the browser's scripts. */
export interface SignInFlow {
	/** The PKCE code verifier, kept on the server side of the cookie. */
	verifier: string;
	/** The `state` the authorization request carried. */
	state: string;
	/** Where to send the browser once the flow completes. */
	returnTo: SignInReturn;
}

/**
 * The path a signed-in visitor is sent to, from whatever the request asked
 * for. Anything that is not one of {@link RETURN_PATHS} becomes
 * {@link DEFAULT_RETURN}.
 *
 * This is the one security-relevant decision in the flow: `/signin` is a
 * GET anyone can put in a link, so a return path taken on trust would make
 * the site an open redirect — a sign-in link on our own domain that hands
 * the visitor to an attacker's page the moment they authenticate, which is
 * how credentials get phished. An allow-list of whole paths, rather than a
 * check on the shape of an arbitrary one, leaves nothing to get wrong:
 * there is no parsing to outwit, and the set of destinations is the set a
 * reader can see in this file.
 */
export function safeReturnPath(raw: string | null | undefined): SignInReturn {
	if (isAnswerReturn(raw) || isTryReturn(raw)) return raw;
	return RETURN_PATHS.find((p) => p === raw) ?? DEFAULT_RETURN;
}

/**
 * Where a sign-in link points. `resolve` is what makes it right from a
 * page at any depth; the query parameter is read back by `GET /signin`
 * through safeReturnPath above.
 */
export function signinHref(returnTo?: ReturnPath | AnswerReturn | TryReturn): string {
	const base = resolve('/signin');
	return returnTo ? `${base}?${RETURN_PARAM}=${encodeURIComponent(returnTo)}` : base;
}

/** Logto's authorization endpoint for an instance at `endpoint`. */
export function authorizationEndpoint(endpoint: string): string {
	return `${endpoint.replace(/\/+$/, '')}/oidc/auth`;
}

/** Logto's token endpoint for an instance at `endpoint`. */
export function tokenEndpoint(endpoint: string): string {
	return `${endpoint.replace(/\/+$/, '')}/oidc/token`;
}

/**
 * The authorization request, in the same parameters `@logto/js`'s
 * `generateSignInUri` sends for the browser flow (scopes, `resource`,
 * `prompt=consent`), so a visitor who arrives through this route and one
 * who arrives through the bundle reach the same Logto page.
 */
export function authorizationUrl(params: {
	endpoint: string;
	appId: string;
	redirectUri: string;
	codeChallenge: string;
	state: string;
	resource: string;
}): string {
	const query = new URLSearchParams({
		client_id: params.appId,
		redirect_uri: params.redirectUri,
		response_type: 'code',
		scope: 'openid offline_access profile email',
		prompt: 'consent',
		state: params.state,
		code_challenge: params.codeChallenge,
		code_challenge_method: 'S256'
	});
	query.append('resource', params.resource);
	return `${authorizationEndpoint(params.endpoint)}?${query.toString()}`;
}

/** The cookie value for a started flow. */
export function encodeFlow(flow: SignInFlow): string {
	return btoa(JSON.stringify(flow)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/** The flow a cookie value holds, or undefined if it is not one. */
export function decodeFlow(raw: string | undefined): SignInFlow | undefined {
	if (!raw) return undefined;
	try {
		const json: unknown = JSON.parse(atob(raw.replace(/-/g, '+').replace(/_/g, '/')));
		if (typeof json !== 'object' || json === null) return undefined;
		const { verifier, state, returnTo } = json as Record<string, unknown>;
		if (typeof verifier !== 'string' || typeof state !== 'string') return undefined;
		if (!verifier || !state) return undefined;
		return {
			verifier,
			state,
			returnTo: safeReturnPath(typeof returnTo === 'string' ? returnTo : null)
		};
	} catch {
		return undefined;
	}
}
