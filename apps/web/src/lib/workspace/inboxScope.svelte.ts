import { resolveInboxScope, threadsInScope, type InboxScope } from './inboxScope';
import { loadSidebarOrgState } from './sidebarOrg';
import { workspaceStore } from './store.svelte';

export { resolveInboxScope, threadsInScope, type InboxScope };

const KEY = 'repose.ws.inboxScope.v1';

function load(): InboxScope {
	if (typeof window === 'undefined') return { kind: 'all' };
	try {
		const raw = JSON.parse(window.localStorage.getItem(KEY) ?? 'null') as InboxScope | null;
		if (raw?.kind === 'group' && typeof raw.id === 'string') return { kind: 'group', id: raw.id };
		if (raw?.kind === 'machine' && typeof raw.slug === 'string') {
			return { kind: 'machine', slug: raw.slug };
		}
		if (raw?.kind === 'ungrouped') return { kind: 'ungrouped' };
	} catch {
		// unreadable storage: start from every thread
	}
	return { kind: 'all' };
}

export const inboxScope = $state<{ scope: InboxScope; menuOpen: boolean }>({
	scope: load(),
	menuOpen: false
});

export function setInboxScope(scope: InboxScope): void {
	inboxScope.scope = scope;
	try {
		window.localStorage.setItem(KEY, JSON.stringify(scope));
	} catch {
		// the scope still holds for this page load
	}
}

/** A new thread starts where the reader is looking: in the scoped group or on the scoped machine. */
export function startThreadInScope(): void {
	const org = workspaceStore.readSidebarOrg(loadSidebarOrgState());
	const machines = workspaceStore.machines.map((m) => m.slug);
	const scope = resolveInboxScope(inboxScope.scope, org.groups, machines);
	if (workspaceStore.inspectorMode === 'diff') workspaceStore.inspectorMode = null;
	if (scope.kind === 'machine') {
		workspaceStore.startDraftThread(scope.slug);
	} else if (scope.kind === 'group') {
		const members = threadsInScope(scope, workspaceStore.threads, org.groups);
		const machine =
			members.find((t) => machines.includes(t.machine))?.machine ||
			workspaceStore.activeMachineSlug ||
			machines[0];
		workspaceStore.startDraftThread(machine, { groupId: scope.id });
	} else {
		workspaceStore.startDraftThread();
	}
	workspaceStore.mobileTab = 'chat';
}
