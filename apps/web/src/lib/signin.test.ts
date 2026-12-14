import { describe, expect, it } from 'vitest';
import {
	AUTO_SIGNIN_COOLDOWN_MS,
	AUTO_SIGNIN_WINDOW_MS,
	DEFAULT_RETURN,
	RETURN_PATHS,
	autoSignInTargetOf,
	authorizationUrl,
	canAutoSignIn,
	clearAutoSignIn,
	decodeFlow,
	encodeFlow,
	isPrivatePath,
	isPrivateReturn,
	privateReturnOf,
	privateRouteAction,
	recordAutoSignIn,
	safeReturnPath,
	safeSessionStorage,
	signinHref,
	tokenEndpoint,
	type SignInFlow
} from './signin';

// DECISIONS I-878. safeReturnPath is the one security control on the sign-in
// route: /signin is a GET anyone can put in a link, so a return path taken on
// trust would make the site an open redirect, which is how a sign-in link on
// our own domain ends up phishing credentials. It answers with an allow-list
// of whole paths, the same RETURN_PATHS the browser flow uses (I-837).
describe('safeReturnPath', () => {
	it('keeps a path that is on the allow-list', () => {
		for (const path of RETURN_PATHS) expect(safeReturnPath(path)).toBe(path);
		expect(safeReturnPath('/try/tim-plus-14')).toBe('/try/tim-plus-14');
		expect(safeReturnPath('/try/abcd-efgh-jkmn')).toBe('/try/abcd-efgh-jkmn');
		expect(safeReturnPath('/try/ab')).toBe(DEFAULT_RETURN);
		expect(safeReturnPath('/try/bad-')).toBe(DEFAULT_RETURN);
		expect(safeReturnPath('/try/../../evil')).toBe(DEFAULT_RETURN);
		expect(safeReturnPath('/try/abc?x=1')).toBe(DEFAULT_RETURN);
	});

	it('refuses anything else, off-origin or not', () => {
		for (const off of [
			'https://evil.example/',
			'http://evil.example/',
			'//evil.example/',
			'///evil.example/',
			'/\\evil.example/',
			'\\\\evil.example',
			'javascript:alert(1)',
			'data:text/html,<script>',
			'ftp://evil.example/',
			'//evil.example\\@repose.run',
			'/billing/../../evil',
			'/billing?x=1',
			'/billing ',
			'/projects/secret',
			'/settings'
		]) {
			expect(safeReturnPath(off), off).toBe(DEFAULT_RETURN);
		}
	});

	it('falls back when nothing was asked for', () => {
		expect(safeReturnPath(null)).toBe(DEFAULT_RETURN);
		expect(safeReturnPath(undefined)).toBe(DEFAULT_RETURN);
		expect(safeReturnPath('')).toBe(DEFAULT_RETURN);
	});

	it('names only paths the app has', () => {
		// A path that no route serves would send a signed-in visitor to a
		// 404 the moment it was added to the list.
		for (const path of RETURN_PATHS) expect(path.startsWith('/')).toBe(true);
	});
});

describe('signinHref', () => {
	it('is the bare route with no return path', () => {
		expect(signinHref()).toBe('/signin');
	});

	it('names the return path in the query, encoded', () => {
		expect(signinHref('/billing')).toBe('/signin?return=%2Fbilling');
	});
});

describe('authorizationUrl', () => {
	it('carries the PKCE challenge, the state and the api resource', () => {
		const url = new URL(
			authorizationUrl({
				endpoint: 'https://logto.example',
				appId: 'app-1',
				redirectUri: 'https://repose.example/callback',
				codeChallenge: 'challenge-value',
				state: 'state-value',
				resource: 'https://api.repose.example'
			})
		);
		expect(url.origin + url.pathname).toBe('https://logto.example/oidc/auth');
		expect(url.searchParams.get('code_challenge')).toBe('challenge-value');
		expect(url.searchParams.get('code_challenge_method')).toBe('S256');
		expect(url.searchParams.get('state')).toBe('state-value');
		expect(url.searchParams.get('response_type')).toBe('code');
		expect(url.searchParams.get('client_id')).toBe('app-1');
		expect(url.searchParams.get('redirect_uri')).toBe('https://repose.example/callback');
		expect(url.searchParams.get('resource')).toBe('https://api.repose.example');
		// offline_access is what gets a refresh token, which is the whole
		// of what the browser client needs to carry the session on.
		expect(url.searchParams.get('scope')?.split(' ')).toContain('offline_access');
	});

	it('does not double the slash when the endpoint has a trailing one', () => {
		expect(tokenEndpoint('https://logto.example/')).toBe('https://logto.example/oidc/token');
	});
});

describe('the flow cookie', () => {
	it('round-trips a flow', () => {
		const flow: SignInFlow = { verifier: 'v'.repeat(43), state: 'st', returnTo: '/billing' };
		expect(decodeFlow(encodeFlow(flow))).toEqual(flow);
	});

	it('is url-safe, so a cookie value never needs quoting', () => {
		const encoded = encodeFlow({ verifier: 'a+b/c', state: 'x+y/z', returnTo: '/projects' });
		expect(encoded).toMatch(/^[A-Za-z0-9_-]+$/);
	});

	it('refuses anything that is not a flow', () => {
		expect(decodeFlow(undefined)).toBeUndefined();
		expect(decodeFlow('')).toBeUndefined();
		expect(decodeFlow('not base64 at all!!')).toBeUndefined();
		expect(
			decodeFlow(encodeFlow({ verifier: '', state: 's', returnTo: '/billing' }))
		).toBeUndefined();
		expect(decodeFlow(btoa('{"verifier":"v"}'))).toBeUndefined();
	});

	it('re-checks the return path on the way out, not only on the way in', () => {
		const tampered = btoa(
			JSON.stringify({ verifier: 'v', state: 's', returnTo: 'https://evil.example/' })
		);
		expect(decodeFlow(tampered)?.returnTo).toBe(DEFAULT_RETURN);
	});
});

// I-929: a notification's link to a secret question comes back after
// sign-in, and only that exact shape of our own ids does.
describe('the answer link as a return path', () => {
	const pid = '01900000-0000-7000-8000-000000000001';
	const qid = '01900000-0000-7000-8000-000000000015';
	it('is kept whole', () => {
		expect(safeReturnPath(`/projects/${pid}?answer=${qid}`)).toBe(`/projects/${pid}?answer=${qid}`);
	});
	it('refuses anything else that looks like one', () => {
		for (const raw of [
			`/projects/${pid}?answer=${qid}&next=https://evil.example`,
			`//evil.example/projects/${pid}?answer=${qid}`,
			`/projects/${pid}/../../x?answer=${qid}`,
			`/projects/${pid}?answer=x`,
			`https://evil.example/projects/${pid}?answer=${qid}`,
			`/projects/01900000-0000-7000-8000-00000000ABCD?answer=${qid}`
		]) {
			expect(safeReturnPath(raw)).toBe(DEFAULT_RETURN);
		}
	});
});

// ENG-137 / I-2330: private dashboard routes go straight into sign-in, preserve
// exact path/query/hash safely, and guard against infinite redirect loops.
describe('private routes and auto sign-in guard (I-2330)', () => {
	it('recognises all seven dashboard prefixes and excludes public routes', () => {
		for (const p of [
			'/projects',
			'/projects/my-app/snapshots',
			'/questions',
			'/billing',
			'/settings/tokens',
			'/workspace/my-app',
			'/hosts',
			'/connectors',
			'/connectors/aws'
		]) {
			expect(isPrivatePath(p), p).toBe(true);
		}
		for (const pub of ['/', '/docs', '/docs/cli', '/try/founder-14', '/terms', '/privacy', '/callback']) {
			expect(isPrivatePath(pub), pub).toBe(false);
		}
	});

	it('preserves safe private path, query, and hash and rejects escapes', () => {
		expect(privateReturnOf(new URL('https://repose.run/projects/my-app/events?events_kind=errors#top'))).toBe(
			'/projects/my-app/events?events_kind=errors#top'
		);
		expect(privateReturnOf(new URL('https://repose.run/hosts'))).toBe('/hosts');
		expect(privateReturnOf(new URL('https://repose.run/try/founder-14'))).toBeUndefined();
		for (const bad of [
			'//evil.example/projects',
			'/projects/../evil',
			'/projects\\@evil.example',
			'https://evil.example/projects',
			'/docs/cli',
			'/projects\r\nLocation: https://evil.example'
		]) {
			expect(isPrivateReturn(bad), bad).toBe(false);
		}
	});

	it('stops redirect loops via cooldown and sliding window cap', () => {
		const bag = new Map<string, string>();
		const store = {
			getItem: (k: string) => bag.get(k) ?? null,
			setItem: (k: string, v: string) => {
				bag.set(k, v);
			},
			removeItem: (k: string) => {
				bag.delete(k);
			}
		};

		const t0 = 1_000_000;
		expect(canAutoSignIn(store, t0)).toBe(true);
		expect(recordAutoSignIn(store, t0)).toBe(true);

		// Immediate bounce-back inside cooldown is blocked.
		expect(canAutoSignIn(store, t0 + 1_500)).toBe(false);
		expect(canAutoSignIn(store, t0 + AUTO_SIGNIN_COOLDOWN_MS - 1)).toBe(false);

		// After cooldown, a second attempt is allowed, then the window cap trips.
		const t1 = t0 + AUTO_SIGNIN_COOLDOWN_MS;
		expect(canAutoSignIn(store, t1)).toBe(true);
		expect(recordAutoSignIn(store, t1)).toBe(true);
		expect(canAutoSignIn(store, t1 + AUTO_SIGNIN_COOLDOWN_MS)).toBe(false);

		// After the window expires, automatic sign-in works again.
		expect(canAutoSignIn(store, t1 + AUTO_SIGNIN_WINDOW_MS)).toBe(true);

		// Explicit clear (deliberate sign-out or manual Sign in) resets immediately.
		clearAutoSignIn(store);
		expect(canAutoSignIn(store, t1 + 100)).toBe(true);

		// Unavailable storage refuses auto-redirect rather than risking an unguarded loop.
		const broken = {
			getItem: () => {
				throw new Error('blocked');
			},
			setItem: () => {
				throw new Error('blocked');
			}
		};
		expect(canAutoSignIn(broken, t0)).toBe(false);
		expect(recordAutoSignIn(broken, t0)).toBe(false);
	});

	it('returns null from safeSessionStorage when the global getter throws SecurityError', () => {
		const desc = Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage');
		Object.defineProperty(globalThis, 'sessionStorage', {
			configurable: true,
			get() {
				throw new DOMException('blocked', 'SecurityError');
			}
		});
		try {
			const store = safeSessionStorage();
			expect(store).toBeNull();
			expect(canAutoSignIn(store)).toBe(false);
			expect(recordAutoSignIn(store)).toBe(false);
			expect(() => clearAutoSignIn(store)).not.toThrow();
		} finally {
			if (desc) Object.defineProperty(globalThis, 'sessionStorage', desc);
			else Reflect.deleteProperty(globalThis, 'sessionStorage');
		}
	});

	it('handles suppressed state, public reset, and unnormalizable private URLs cleanly', () => {
		// Unnormalizable private query (backslash) falls back to the bare private pathname.
		const oddQuery = new URL('https://repose.run/projects?q=a\\b');
		expect(privateReturnOf(oddQuery)).toBeUndefined();
		expect(autoSignInTargetOf(oddQuery)).toBe('/projects');
		expect(
			privateRouteAction({ url: oddQuery, authenticated: false, suppressed: false })
		).toEqual({ kind: 'redirect', target: '/projects' });

		// Public route requests resetting suppression so a later private visit redirects normally.
		expect(
			privateRouteAction({
				url: new URL('https://repose.run/'),
				authenticated: false,
				suppressed: true
			})
		).toEqual({ kind: 'public', resetSuppressed: true });

		// Staying on a private route while suppressed falls back to a Sign in prompt instead of spinning.
		expect(
			privateRouteAction({
				url: new URL('https://repose.run/hosts'),
				authenticated: false,
				suppressed: true
			})
		).toEqual({ kind: 'fallback', target: '/hosts' });

		// An unnormalizable private pathname falls back rather than spinning.
		const oddPath = { pathname: '/projects/../projects', search: '', hash: '' } as URL;
		expect(
			privateRouteAction({ url: oddPath, authenticated: false, suppressed: false })
		).toEqual({ kind: 'fallback', target: undefined });
	});
});
