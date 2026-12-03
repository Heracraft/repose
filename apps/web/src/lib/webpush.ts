// Browser notifications (DECISIONS I-1926): this browser's side of web
// push. static/push-sw.js is the service worker that shows a message;
// these functions register it, subscribe it with the api's VAPID key and
// find this browser's row among the account's devices.

/** Where the service worker lives; scope / so it outlives the page. */
const WORKER = '/push-sw.js';

/** The browser can subscribe to push: a service worker, PushManager and Notification. */
export function pushSupported(): boolean {
	return (
		typeof navigator !== 'undefined' &&
		'serviceWorker' in navigator &&
		typeof window !== 'undefined' &&
		'PushManager' in window &&
		'Notification' in window
	);
}

/**
 * An iPhone or iPad whose Safari shows the dashboard as a page, not from
 * the Home Screen: Safari offers push only to a site added there.
 */
export function needsHomeScreen(): boolean {
	if (typeof navigator === 'undefined') return false;
	const ios =
		/iPhone|iPad|iPod/.test(navigator.userAgent) ||
		(navigator.userAgent.includes('Macintosh') && navigator.maxTouchPoints > 1);
	const standalone =
		(navigator as Navigator & { standalone?: boolean }).standalone === true ||
		window.matchMedia?.('(display-mode: standalone)').matches;
	return ios && !standalone;
}

/** The base64url key the api gives, as applicationServerKey takes it. */
export function keyBytes(b64url: string): Uint8Array<ArrayBuffer> {
	const pad = '='.repeat((4 - (b64url.length % 4)) % 4);
	const raw = atob((b64url + pad).replace(/-/g, '+').replace(/_/g, '/'));
	const out = new Uint8Array(new ArrayBuffer(raw.length));
	for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
	return out;
}

function sameKey(a: ArrayBuffer | null, b: Uint8Array): boolean {
	if (!a) return false;
	const x = new Uint8Array(a);
	return x.length === b.length && x.every((v, i) => v === b[i]);
}

/** sha256 of the endpoint, the first 8 bytes in hex: the api's endpoint_hash. */
export async function endpointHash(endpoint: string): Promise<string> {
	const sum = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(endpoint));
	return Array.from(new Uint8Array(sum).slice(0, 8), (b) => b.toString(16).padStart(2, '0')).join(
		''
	);
}

/** This browser's subscription, or null. Registers nothing. */
export async function currentSubscription(): Promise<PushSubscription | null> {
	if (!pushSupported()) return null;
	const reg = await navigator.serviceWorker.getRegistration('/');
	return (await reg?.pushManager.getSubscription()) ?? null;
}

/** Why turning notifications on stopped short. */
export class PushRefused extends Error {
	constructor(public reason: 'denied' | 'dismissed') {
		super(reason);
	}
}

/**
 * Asks for permission, registers the worker and subscribes with the
 * api's key. A subscription made with another key (the server's key
 * changed) is replaced.
 */
export async function subscribe(publicKey: string): Promise<{
	endpoint: string;
	keys: { p256dh: string; auth: string };
}> {
	const permission = await Notification.requestPermission();
	if (permission === 'denied') throw new PushRefused('denied');
	if (permission !== 'granted') throw new PushRefused('dismissed');
	await navigator.serviceWorker.register(WORKER, { scope: '/' });
	const reg = await navigator.serviceWorker.ready;
	const key = keyBytes(publicKey);
	let sub = await reg.pushManager.getSubscription();
	if (sub && !sameKey(sub.options.applicationServerKey, key)) {
		await sub.unsubscribe();
		sub = null;
	}
	sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
	const json = sub.toJSON();
	return {
		endpoint: sub.endpoint,
		keys: { p256dh: json.keys?.p256dh ?? '', auth: json.keys?.auth ?? '' }
	};
}

/** Unsubscribes this browser from push; the worker stays, idle. */
export async function unsubscribe(): Promise<void> {
	const sub = await currentSubscription();
	await sub?.unsubscribe();
}
