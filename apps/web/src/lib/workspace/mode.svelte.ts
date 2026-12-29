import { env } from '$env/dynamic/public';
import { SvelteMap } from 'svelte/reactivity';
import type { Project } from '$lib/api/types';
import { workspaceHost } from './host';

export type WorkspaceMode = 'local' | 'hosted';
export type WorkspaceModeState = WorkspaceMode | 'detecting';

const HEALTH_PROBE_TIMEOUT_MS = 2_000;

function isLocalOrigin(): boolean {
	if (typeof window === 'undefined') return false;
	const host = window.location.hostname;
	return host === 'localhost' || host === '127.0.0.1' || host === '[::1]';
}

function isDesktopBridgePresent(): boolean {
	return (
		typeof window !== 'undefined' &&
		Boolean((window as { __REPOSE_DESKTOP__?: unknown }).__REPOSE_DESKTOP__)
	);
}

/**
 * Pure mode resolver (Spec Section 7.1):
 * 1. PUBLIC_WORKSPACE_MODE === 'local' -> 'local'
 * 2. PUBLIC_WORKSPACE_MODE === 'hosted' -> 'hosted'
 * 3. When PUBLIC_API_URL is configured on a non-local host (e.g. repose.run),
 *    return 'hosted' immediately without issuing a doomed /api/v1/health probe.
 * 4. Otherwise probe same-origin GET /api/v1/health (2s timeout):
 *    - ok + JSON { ok: true, mode: 'local' } -> 'local'
 *    - anything else (404, non-JSON, network error, mode: 'hosted') -> 'hosted'
 */
export async function resolveWorkspaceMode(
	envMode: string | undefined,
	fetchFn: typeof fetch = fetch,
	opts?: { publicApiUrl?: string; localOrigin?: boolean }
): Promise<WorkspaceMode> {
	if (envMode === 'local') return 'local';
	if (envMode === 'hosted') return 'hosted';
	if (opts?.publicApiUrl && opts.localOrigin === false) {
		return 'hosted';
	}
	if (typeof fetchFn !== 'function') return 'hosted';

	const controller = typeof AbortController !== 'undefined' ? new AbortController() : undefined;
	const timer =
		controller !== undefined
			? setTimeout(() => {
					controller.abort();
				}, HEALTH_PROBE_TIMEOUT_MS)
			: undefined;

	try {
		const res = await fetchFn('/api/v1/health', {
			credentials: 'same-origin',
			headers: { Accept: 'application/json' },
			signal: controller?.signal
		});
		if (!res.ok) return 'hosted';
		const data = (await res.json()) as { ok?: unknown; mode?: unknown } | null;
		if (data && data.ok === true && data.mode === 'local') {
			return 'local';
		}
		return 'hosted';
	} catch {
		return 'hosted';
	} finally {
		if (timer !== undefined) clearTimeout(timer);
	}
}

function initialMode(): WorkspaceModeState {
	const hostMode = workspaceHost.transport?.initialMode?.();
	if (hostMode === 'local' || hostMode === 'hosted') return hostMode;
	if (isDesktopBridgePresent()) return 'local';
	if (env.PUBLIC_WORKSPACE_MODE === 'local') return 'local';
	if (env.PUBLIC_WORKSPACE_MODE === 'hosted') return 'hosted';
	if (env.PUBLIC_API_URL && typeof window !== 'undefined' && !isLocalOrigin()) {
		return 'hosted';
	}
	return 'detecting';
}

class WorkspaceModeStore {
	#mode = $state<WorkspaceModeState>(initialMode());
	#detectPromise: Promise<WorkspaceMode> | null = null;
	#slugToId = new SvelteMap<string, string>();
	#idToSlug = new SvelteMap<string, string>();
	#slugToProject = new SvelteMap<string, Project>();

	get mode(): WorkspaceModeState {
		return this.#mode;
	}

	get isHosted(): boolean {
		return this.#mode === 'hosted';
	}

	get isLocal(): boolean {
		return this.#mode === 'local';
	}

	get resolved(): boolean {
		return this.#mode !== 'detecting';
	}

	/**
	 * Whether Workspace can ask the account's control plane: the hosted web
	 * app, or a host that relays it (I-2624). Read it when you need it; a
	 * host's answer is not reactive.
	 */
	get hasAccount(): boolean {
		return this.isHosted || workspaceHost.transport?.controlPlane?.available() === true;
	}

	async detect(fetchFn?: typeof fetch): Promise<WorkspaceMode> {
		const hostMode = workspaceHost.transport?.initialMode?.();
		if (hostMode === 'local' || hostMode === 'hosted') {
			this.#mode = hostMode;
			return hostMode;
		}
		if (isDesktopBridgePresent()) {
			this.#mode = 'local';
			return 'local';
		}
		if (this.#mode === 'local' || this.#mode === 'hosted') {
			return this.#mode;
		}
		if (!this.#detectPromise) {
			this.#detectPromise = resolveWorkspaceMode(env.PUBLIC_WORKSPACE_MODE, fetchFn, {
				publicApiUrl: env.PUBLIC_API_URL,
				localOrigin: typeof window === 'undefined' ? true : isLocalOrigin()
			}).then(
				(resolved) => {
					this.#mode = resolved;
					return resolved;
				}
			);
		}
		return this.#detectPromise;
	}

	registerSlugProjectIds(entries: readonly { slug: string; projectId?: string }[]): void {
		for (const { slug, projectId } of entries) {
			if (!slug || !projectId) continue;
			this.#slugToId.set(slug, projectId);
			this.#idToSlug.set(projectId, slug);
		}
	}

	registerProjects(projects: readonly Project[]): void {
		const nextSlugs: Record<string, true> = {};
		for (const p of projects) {
			nextSlugs[p.slug] = true;
			this.#slugToId.set(p.slug, p.id);
			this.#idToSlug.set(p.id, p.slug);
			this.#slugToProject.set(p.slug, p);
		}
		for (const slug of Array.from(this.#slugToId.keys())) {
			if (!nextSlugs[slug]) {
				const oldId = this.#slugToId.get(slug);
				this.#slugToId.delete(slug);
				this.#slugToProject.delete(slug);
				if (oldId) this.#idToSlug.delete(oldId);
			}
		}
	}

	registerProject(project: Project): void {
		this.#slugToId.set(project.slug, project.id);
		this.#idToSlug.set(project.id, project.slug);
		this.#slugToProject.set(project.slug, project);
	}

	projectIdForSlug(slug: string): string | undefined {
		return this.#slugToId.get(slug);
	}

	projectForSlug(slug: string): Project | undefined {
		return this.#slugToProject.get(slug);
	}

	slugForProjectId(id: string): string | undefined {
		return this.#idToSlug.get(id);
	}

	listRegisteredProjects(): Project[] {
		return Array.from(this.#slugToProject.values());
	}

	clearProjects(): void {
		this.#slugToId.clear();
		this.#idToSlug.clear();
		this.#slugToProject.clear();
	}

	/** Test helper: overrides detected mode and resets in-flight probe state. */
	setModeForTest(next: WorkspaceModeState): void {
		this.#mode = next;
		this.#detectPromise = null;
	}
}

export const workspaceMode = new WorkspaceModeStore();
