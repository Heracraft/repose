// Logto SPA login (docs/workstreams/08-dashboard.md 5.1): authorization code
// with PKCE in the browser, access tokens for the api resource, refresh in
// the client. No server route holds a secret; the Logto app is a public
// client. One flow is the exception, and only one: a sign-in a visitor
// starts through `GET /signin` before this code has run, or without it
// (DECISIONS I-864, I-878). There the server holds the PKCE verifier, so
// the server does that one token exchange and hands the result to
// adoptServerSession below.
import { browser } from '$app/environment';
import { env } from '$env/dynamic/public';
import { goto } from '$app/navigation';
import { resolve } from '$app/paths';
import { toast } from 'svelte-sonner';
import LogtoClient, { BrowserStorage, PersistKey } from '@logto/browser';
import { apiResource } from '$lib/api/resource';
import { workspaceHost } from '$lib/workspace/host';
import { workspaceThreadCache } from '$lib/workspace/threadCache';
import {
	RETURN_PATHS,
	canAutoSignIn,
	clearAutoSignIn,
	isAnswerReturn,
	isPrivateReturn,
	isTryReturn,
	recordAutoSignIn,
	safeSessionStorage,
	signinHref,
	type AnswerReturn,
	type ReturnPath,
	type TryReturn
} from '$lib/signin';

let client: LogtoClient | undefined;

function getClient(): LogtoClient {
	if (!browser) throw new Error('the Logto client only runs in the browser');
	if (!client) {
		client = new LogtoClient({
			endpoint: env.PUBLIC_LOGTO_ENDPOINT ?? '',
			appId: env.PUBLIC_LOGTO_APP_ID ?? '',
			resources: [apiResource()],
			scopes: ['openid', 'profile', 'email', 'offline_access']
		});
	}
	return client;
}

class AuthState {
	// undefined until the first isAuthenticated() check resolves, so the
	// layout can show nothing (rather than flash the landing page) while
	// Logto reads its stored refresh token.
	authenticated = $state<boolean | undefined>(undefined);
	// Set while signing out or handling an expired refresh token so the
	// layout does not immediately send the browser back into sign-in (I-2330).
	autoSignInSuppressed = $state(false);
}

export const authState = new AuthState();

export async function initAuth(): Promise<void> {
	if (!browser) return;
	const hostAuth = workspaceHost.transport?.auth;
	if (hostAuth) {
		try {
			authState.authenticated = await hostAuth.initAuth();
		} catch {
			authState.authenticated = false;
		}
		if (authState.authenticated) {
			authState.autoSignInSuppressed = false;
		}
		return;
	}
	authState.authenticated = await getClient().isAuthenticated();
	if (authState.authenticated) {
		authState.autoSignInSuppressed = false;
		clearAutoSignIn(safeSessionStorage());
	}
}

/**
 * The signed-in user's email from the ID token Logto already holds, with no
 * request: the Account menu's first line. Undefined when the token has
 * none or cannot be read.
 */
export async function signedInEmail(): Promise<string | undefined> {
	if (!browser) return undefined;
	const hostAuth = workspaceHost.transport?.auth;
	if (hostAuth) {
		return hostAuth.signedInEmail();
	}
	try {
		const claims = await getClient().getIdTokenClaims();
		return typeof claims.email === 'string' && claims.email ? claims.email : undefined;
	} catch {
		return undefined;
	}
}

export function callbackUrl(): string {
	return `${location.origin}/callback`;
}

/** Where the browser flow remembers the page it is to come back to. */
const RETURN_KEY = 'repose-return-to';

export async function signIn(returnTo?: ReturnPath | AnswerReturn | TryReturn): Promise<void> {
	const hostAuth = workspaceHost.transport?.auth;
	if (hostAuth) {
		await hostAuth.signIn();
		authState.authenticated = await hostAuth.initAuth();
		return;
	}
	try {
		if (returnTo && (isAnswerReturn(returnTo) || isTryReturn(returnTo) || RETURN_PATHS.includes(returnTo)))
			sessionStorage.setItem(RETURN_KEY, returnTo);
		else if (!isPrivateReturn(sessionStorage.getItem(RETURN_KEY) ?? '')) {
			// A sign-in that names no destination does not throw away the
			// page the visitor was turned away from (ENG-44, I-2330). It still
			// clears anything else, so one flow's destination is never
			// the next one's.
			sessionStorage.removeItem(RETURN_KEY);
		}
	} catch {
		// No storage: the sign-in comes back to /projects.
	}
	await getClient().signIn(callbackUrl());
}

/**
 * Remembers the dashboard page a signed-out visitor asked for (path, query,
 * and fragment), so the sign-in they are sent to comes back to it (ENG-44,
 * ENG-137, I-2330).
 *
 * Browser flow only, and never from a URL: `GET /signin` reads its
 * `?return=` from a query anyone can put in a link and still matches
 * whole paths against RETURN_PATHS. This is a URL the browser itself was
 * just on, checked against {@link isPrivateReturn}.
 */
export function rememberPrivateReturn(target: string): void {
	try {
		if (isPrivateReturn(target)) sessionStorage.setItem(RETURN_KEY, target);
	} catch {
		// No storage: the sign-in comes back to /projects.
	}
}

/**
 * Starts sign-in directly for a signed-out visitor who opened a private
 * dashboard route (ENG-137, I-2330), guarded against redirect loops.
 * Returns true if the redirect was initiated, or false when loop protection
 * trips or sign-in could not start so the caller shows a plain Sign in prompt.
 */
export async function startAutoSignIn(target: string): Promise<boolean> {
	if (!browser || !isPrivateReturn(target)) return false;
	const store = safeSessionStorage();
	if (!canAutoSignIn(store)) return false;
	if (!recordAutoSignIn(store)) return false;
	if (isAnswerReturn(target)) {
		location.assign(signinHref(target));
		return true;
	}
	rememberPrivateReturn(target);
	try {
		await signIn();
		return true;
	} catch {
		return false;
	}
}

/**
 * The dashboard page a turned-away visitor asked for, once. Separate
 * from takeReturnPath so the narrow set a sign-in LINK may name stays
 * narrow and this one capability is visible on its own.
 */
export function takePrivateReturn(): string | undefined {
	try {
		const v = sessionStorage.getItem(RETURN_KEY);
		if (v && isPrivateReturn(v)) {
			sessionStorage.removeItem(RETURN_KEY);
			return v;
		}
	} catch {
		// No storage: the sign-in comes back to /projects.
	}
	return undefined;
}

/** The page the sign-in asked to come back to, once; undefined for /projects. */
export function takeReturnPath(): ReturnPath | AnswerReturn | TryReturn | undefined {
	try {
		const v = sessionStorage.getItem(RETURN_KEY);
		sessionStorage.removeItem(RETURN_KEY);
		if (isAnswerReturn(v) || isTryReturn(v)) return v;
		return RETURN_PATHS.find((p) => p === v);
	} catch {
		return undefined;
	}
}

/** Said when a sign-in did not finish, wherever that is noticed. */
export const SIGN_IN_FAILED = 'Sign-in was cancelled or failed; try again.';

/** Guards a second client flow while the first is still starting. */
let signingIn = false;

/**
 * The click handler every sign-in link carries. The link's href is the
 * floor: it is `GET /signin`, which starts the flow on the server and so
 * works before this code has run and when it never runs at all (DECISIONS
 * I-864, I-878). Once it has run a plain left click takes the browser flow
 * instead, which costs no extra navigation and keeps the tokens the
 * server's business out of it. A middle click or a modified click is left
 * to the browser, which is what makes open-in-new-tab and copy-link work.
 */
export function onSignInLinkClick(event: MouseEvent, returnTo?: ReturnPath | TryReturn): void {
	if (event.defaultPrevented) return;
	if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
		return;
	}
	event.preventDefault();
	if (signingIn) return;
	signingIn = true;
	authState.autoSignInSuppressed = false;
	clearAutoSignIn(safeSessionStorage());
	void signIn(returnTo).catch(() => {
		signingIn = false;
		toast.error(SIGN_IN_FAILED);
	});
}

/**
 * Takes over a sign-in that `GET /signin` started and
 * routes/callback/+page.server.ts completed, by writing the two tokens the
 * Logto browser client persists into that client's own storage
 * (`PersistKey`, `BrowserStorage`: both are its public API, so this does
 * not depend on how it lays its storage out). The client is rebuilt
 * afterwards so that no access token it cached for the session before this
 * one survives into it.
 *
 * The access token is deliberately not written: the client fetches one per
 * resource from the refresh token, which is what it does on every reload
 * anyway.
 */
export async function adoptServerSession(idToken: string, refreshToken: string): Promise<void> {
	const storage = new BrowserStorage(env.PUBLIC_LOGTO_APP_ID ?? '');
	await storage.setItem(PersistKey.IdToken, idToken);
	await storage.setItem(PersistKey.RefreshToken, refreshToken);
	client = undefined;
	authState.authenticated = await getClient().isAuthenticated();
	if (!authState.authenticated) throw new Error('the adopted session did not take');
	authState.autoSignInSuppressed = false;
	clearAutoSignIn(safeSessionStorage());
}

export async function handleSignInCallback(url: string): Promise<void> {
	await getClient().handleSignInCallback(url);
	authState.authenticated = true;
	authState.autoSignInSuppressed = false;
	clearAutoSignIn(safeSessionStorage());
}

/**
 * Sends the browser to Logto's end-session page, which comes back to /.
 * authState stays as it is until the browser leaves (DECISIONS I-331):
 * flipping it first re-renders the page signed out and sends it to / for a
 * moment before the navigation, a visible flash on every sign-out. Only if
 * the redirect cannot start does the page sign out locally.
 */
export async function signOut(): Promise<void> {
	// Saved thread text never outlives the session on this device (I-2613).
	try {
		await workspaceThreadCache.clearForSignOut();
	} catch {
		// Storage errors never block a sign-out.
	}
	const hostAuth = workspaceHost.transport?.auth;
	if (hostAuth) {
		await hostAuth.signOut();
		authState.authenticated = false;
		return;
	}
	authState.autoSignInSuppressed = true;
	clearAutoSignIn(safeSessionStorage());
	try {
		await getClient().signOut(`${location.origin}/`);
	} catch {
		authState.authenticated = false;
		await goto(resolve('/'));
	}
}

/**
 * Signs the user out locally and sends them to the landing page without a
 * round trip to Logto's own end-session endpoint, for the "refresh failed"
 * failure mode (08-dashboard.md 6): the refresh token is already dead, so
 * there is nothing for Logto to revoke.
 */
async function forceSignOutExpired(): Promise<void> {
	authState.autoSignInSuppressed = true;
	authState.authenticated = false;
	toast.error('Session expired, sign in again.');
	await goto(resolve('/'));
}

/** Used by the api client. Throws if the user is signed out or refresh failed. */
export async function getAccessToken(): Promise<string> {
	try {
		const token = await getClient().getAccessToken(apiResource());
		if (!token) throw new Error('no access token');
		return token;
	} catch (err) {
		await forceSignOutExpired();
		throw err;
	}
}
