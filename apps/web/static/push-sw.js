// Browser notifications (DECISIONS I-1926). Settings → Notifications
// registers this worker with scope / and subscribes it to push. It does
// nothing else: no fetch handler, no cache, so pages load as they did.
//
// The api sends {title, body, url, tag} (internal/api/notify/webpush.go),
// encrypted to this browser; the browser decrypts it before `push` fires.

self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (event) => event.waitUntil(self.clients.claim()));

self.addEventListener('push', (event) => {
	let msg = { title: 'repose', body: '', url: '/projects', tag: undefined };
	try {
		msg = { ...msg, ...event.data.json() };
	} catch {
		if (event.data) msg.body = event.data.text();
	}
	event.waitUntil(
		self.registration.showNotification(msg.title, {
			body: msg.body,
			tag: msg.tag,
			icon: '/favicon.png',
			badge: '/favicon.png',
			data: { url: msg.url }
		})
	);
});

// A click opens the message's page: a tab of the dashboard already open
// goes there, else a new one.
self.addEventListener('notificationclick', (event) => {
	event.notification.close();
	const url = new URL(event.notification.data?.url || '/projects', self.location.origin);
	event.waitUntil(
		(async () => {
			const tabs = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
			for (const tab of tabs) {
				if (new URL(tab.url).origin === url.origin && 'navigate' in tab) {
					await tab.focus();
					return tab.navigate(url.href);
				}
			}
			return self.clients.openWindow(url.href);
		})()
	);
});
