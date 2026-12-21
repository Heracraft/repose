import type { ListeningPort } from './types';

/** Well-known non-HTTP database, broker, and platform trigger ports excluded from web Preview badges and default selection. */
export const NON_HTTP_PREVIEW_PORTS = new Set<number>([5432, 3306, 6379, 27017, 5672, 9227]);

export function isPreviewablePort(port: Pick<ListeningPort, 'port'>, selfPort = 0): boolean {
	if (NON_HTTP_PREVIEW_PORTS.has(port.port)) return false;
	if (selfPort > 0 && port.port === selfPort) return false;
	return true;
}

export function filterPreviewablePorts(ports: ListeningPort[], selfPort = 0): ListeningPort[] {
	return ports.filter((p) => isPreviewablePort(p, selfPort));
}

/**
 * The number a badge shows: apps a person can open now. A listener that does
 * not answer HTTP is found by search in Preview and stays out of the count.
 */
export function countRunningApps(ports: ListeningPort[], selfPort = 0): number {
	return filterPreviewablePorts(ports, selfPort).filter((p) => p.http_ok).length;
}

/** The port this page itself is served from, which Preview never lists. */
export function workspaceSelfPort(): number {
	return typeof window !== 'undefined' && window.location.port ? Number(window.location.port) : 0;
}

/**
 * The name a person reads for a port: the first of the candidates that says
 * more than "Port 3000". Empty when nothing does.
 */
export function cleanPortName(port: number, ...candidates: (string | undefined | null)[]): string {
	const generic = `port ${port}`;
	for (const raw of candidates) {
		const trimmed = (raw ?? '').trim();
		if (!trimmed || trimmed.toLowerCase() === generic) continue;
		return trimmed;
	}
	return '';
}

export function portName(
	p?: Pick<ListeningPort, 'port' | 'title' | 'framework' | 'process'>
): string {
	return p ? cleanPortName(p.port, p.title, p.framework, p.process) : '';
}

export function portLabel(
	p: Pick<ListeningPort, 'port' | 'title' | 'framework' | 'process'>
): string {
	const name = portName(p);
	return name ? `:${p.port} · ${name}` : `:${p.port}`;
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
