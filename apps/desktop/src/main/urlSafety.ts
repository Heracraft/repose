export interface DeepLinkTarget {
	machine?: string;
	askId?: string;
	threadId?: string;
	inspector?: string;
}

const ALLOWED_EXTERNAL_PROTOCOLS = new Set(['http:', 'https:', 'claude:']);

export function isAllowedExternalUrl(raw: string): boolean {
	if (!raw || typeof raw !== 'string') return false;
	try {
		const u = new URL(raw.trim());
		if (!ALLOWED_EXTERNAL_PROTOCOLS.has(u.protocol)) {
			return false;
		}
		if ((u.protocol === 'http:' || u.protocol === 'https:') && !u.hostname) {
			return false;
		}
		return true;
	} catch {
		return false;
	}
}

export function isTrustedDaemonUrl(rawUrl: string, daemonAddr: string): boolean {
	if (!rawUrl || !daemonAddr) return false;
	return (
		rawUrl.startsWith(`http://${daemonAddr}/desktop/v1/`) ||
		rawUrl.startsWith(`ws://${daemonAddr}/desktop/v1/`)
	);
}

export function isLoopbackPreviewUrl(rawUrl: string): boolean {
	if (!rawUrl || typeof rawUrl !== 'string') return false;
	try {
		const u = new URL(rawUrl.trim());
		if (u.protocol !== 'http:' && u.protocol !== 'https:') return false;
		const host = u.hostname.toLowerCase();
		return host === 'localhost' || host === '127.0.0.1' || host === '[::1]' || host === '::1';
	} catch {
		return false;
	}
}

export function stripCspFrameAncestors(cspHeader: string): string | null {
	const kept = cspHeader
		.split(';')
		.map((part) => part.trim())
		.filter((part) => part.length > 0 && !/^frame-ancestors(?:\s|$)/i.test(part));
	return kept.length > 0 ? kept.join('; ') : null;
}

export interface LoopbackSubframeHeaderDetails {
	url: string;
	resourceType?: string;
	webContentsId?: number;
	responseHeaders?: Record<string, string[]>;
}

export function sanitizeLoopbackSubframeHeaders(
	details: LoopbackSubframeHeaderDetails,
	trustedWebContentsIds: ReadonlySet<number>
): { modified: boolean; responseHeaders: Record<string, string[]> } {
	const rawHeaders = details.responseHeaders ?? {};
	if (
		details.resourceType !== 'subFrame' ||
		typeof details.webContentsId !== 'number' ||
		!trustedWebContentsIds.has(details.webContentsId) ||
		!isLoopbackPreviewUrl(details.url)
	) {
		return { modified: false, responseHeaders: rawHeaders };
	}

	let modified = false;
	const nextHeaders: Record<string, string[]> = {};
	for (const [key, values] of Object.entries(rawHeaders)) {
		const lower = key.toLowerCase();
		if (lower === 'x-frame-options') {
			modified = true;
			continue;
		}
		if (lower === 'content-security-policy') {
			const nextValues: string[] = [];
			for (const val of values) {
				const stripped = stripCspFrameAncestors(val);
				if (stripped !== val.trim()) {
					modified = true;
				}
				if (stripped) {
					nextValues.push(stripped);
				}
			}
			if (nextValues.length > 0) {
				nextHeaders[key] = nextValues;
			} else {
				modified = true;
			}
			continue;
		}
		nextHeaders[key] = values;
	}

	return { modified, responseHeaders: modified ? nextHeaders : rawHeaders };
}

export function parseDeepLink(raw: string): DeepLinkTarget | null {
	if (!raw || !raw.startsWith('repose://')) return null;
	try {
		const u = new URL(raw);
		const kind = u.hostname.toLowerCase();
		const seg = decodeURIComponent(u.pathname.replace(/^\/+/, '').split('/')[0] || '');
		const machineParam = u.searchParams.get('machine') || undefined;

		switch (kind) {
			case 'machine':
				return seg ? { machine: seg } : null;
			case 'browser':
				return seg ? { machine: seg, inspector: 'browser' } : null;
			case 'ask':
				return seg ? { askId: seg, machine: machineParam } : null;
			case 'thread':
				return seg ? { threadId: seg, machine: machineParam } : null;
			default:
				return machineParam ? { machine: machineParam } : null;
		}
	} catch {
		return null;
	}
}
