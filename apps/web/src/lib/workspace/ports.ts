import type { ListeningPort } from './types';

/** Well-known non-HTTP database, broker, and platform trigger ports excluded from web Preview badges and default selection. */
export const NON_HTTP_PREVIEW_PORTS = new Set<number>([5432, 3306, 6379, 27017, 5672, 9227]);

export function isPreviewablePort(port: ListeningPort, selfPort = 0): boolean {
	if (NON_HTTP_PREVIEW_PORTS.has(port.port)) return false;
	if (selfPort > 0 && port.port === selfPort) return false;
	return true;
}

export function filterPreviewablePorts(ports: ListeningPort[], selfPort = 0): ListeningPort[] {
	return ports.filter((p) => isPreviewablePort(p, selfPort));
}

export function pickPreferredPreviewPort(
	ports: ListeningPort[],
	selfPort = 0
): ListeningPort | undefined {
	const candidates = filterPreviewablePorts(ports, selfPort);
	return candidates.find((p) => p.http_ok) ?? candidates[0];
}

export interface PortSnapshot {
	port: number;
	pid: number;
	httpOk: boolean;
}

/**
 * Returns true when an already-displayed preview port transitions from
 * not-yet-answering HTTP to healthy HTTP, or restarts under a new PID, so the
 * preview iframe automatically reloads out of a stale 502 error page.
 */
export function shouldAutoReloadPreview(
	prev: PortSnapshot | null,
	next: ListeningPort | undefined
): boolean {
	if (!prev || !next || prev.port !== next.port) return false;
	if (!prev.httpOk && next.http_ok) return true;
	if (prev.pid > 0 && next.pid > 0 && prev.pid !== next.pid && next.http_ok) return true;
	return false;
}
