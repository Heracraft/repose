<script lang="ts">
	import '$lib/workspace/workspace.css';
	import { onMount, untrack } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { afterNavigate, pushState, replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { bindWorkspaceShortcuts } from '$lib/workspace/shortcuts';
	import {
		canonicalizeSnapshot,
		classifyHistoryTransition,
		isWorkspaceHistoryEntry,
		normalizeMobileTab,
		ShallowHistoryStack,
		type WorkspaceHistoryEntry,
		type WorkspaceHistorySnapshot,
		type WorkspaceOverlayKind
	} from '$lib/workspace/shallowRouter';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import { normalizeInspectorMode } from '$lib/workspace/types';
	import WorkspaceShell from '$lib/workspace/components/shell/WorkspaceShell.svelte';

	let { children } = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');

	let routerReady = $state(false);
	const historyStack = new ShallowHistoryStack();
	let historyInitialized = false;
	let lastSyncedEntryId: number | null = null;
	let lastWrittenUrl = '';
	let inFlightBack = false;
	let backTimeout: ReturnType<typeof setTimeout> | null = null;
	let pendingSnapAfterBack: WorkspaceHistorySnapshot | null = null;

	function currentOverlay(): { overlay: WorkspaceOverlayKind; transientId: number | null } {
		const topTransient = transientOverlayRegistry.topId;
		if (topTransient !== null) {
			return { overlay: 'transient', transientId: topTransient };
		}
		if (workspaceStore.newMachineModalOpen) {
			return { overlay: 'new_machine', transientId: null };
		}
		if (workspaceStore.projectSwitcherOpen) {
			return { overlay: 'switcher', transientId: null };
		}
		if (workspaceStore.paletteOpen) {
			return { overlay: 'palette', transientId: null };
		}
		if (workspaceStore.findInThreadOpen) {
			return { overlay: 'find', transientId: null };
		}
		return { overlay: null, transientId: null };
	}

	function captureSnapshot(): WorkspaceHistorySnapshot {
		const { overlay, transientId } = currentOverlay();
		return canonicalizeSnapshot(
			{
				machine: workspaceStore.activeMachineSlug,
				threadId: workspaceStore.draftNewThread ? null : (workspaceStore.activeThreadId ?? null),
				draft: workspaceStore.draftNewThread,
				mobileTab: normalizeMobileTab(workspaceStore.mobileTab),
				mobileFileOpen: workspaceStore.mobileFileOpen,
				inspectorMode: workspaceStore.inspectorMode,
				machineTab: workspaceStore.machineInspectorTab,
				fileTabId: workspaceStore.activeFileTabId,
				inspectorFullWidth: workspaceStore.inspectorFullWidth,
				overlay,
				transientId
			},
			mobileQuery.current
		);
	}

	function buildTargetUrl(slug: string): string {
		const query = workspaceStore.buildUrlQuery();
		const targetPath = resolve('/(workspace)/workspace/[machine]', { machine: slug });
		return `${targetPath}${query}`;
	}

	function safePushState(url: string, entry: WorkspaceHistoryEntry): void {
		lastSyncedEntryId = entry.id;
		lastWrittenUrl = url;
		try {
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- url comes directly from resolve() above
			pushState(url, { ...page.state, ws: entry });
		} catch {
			// Ignore if SvelteKit router is mid-teardown.
		}
	}

	function safeReplaceState(url: string, entry: WorkspaceHistoryEntry): void {
		lastSyncedEntryId = entry.id;
		lastWrittenUrl = url;
		try {
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- url comes directly from resolve() above
			replaceState(url, { ...page.state, ws: entry });
		} catch {
			// Ignore if SvelteKit router is mid-teardown.
		}
	}

	function clearBackTimer(): void {
		if (backTimeout !== null) {
			clearTimeout(backTimeout);
			backTimeout = null;
		}
	}

	function commitSnapshotToHistory(next: WorkspaceHistorySnapshot): void {
		if (!next.machine) return;
		const isMobile = mobileQuery.current;
		const targetUrl = buildTargetUrl(next.machine);

		if (!historyInitialized) {
			historyInitialized = true;
			const existing = isWorkspaceHistoryEntry(page.state?.ws) ? page.state.ws : null;
			const entry = historyStack.reset(next, existing?.id, isMobile);
			safeReplaceState(targetUrl, entry);
			return;
		}

		if (inFlightBack) {
			pendingSnapAfterBack = next;
			return;
		}

		const prev = historyStack.current;
		if (!prev) {
			const entry = historyStack.reset(next, undefined, isMobile);
			safeReplaceState(targetUrl, entry);
			return;
		}

		const kind = classifyHistoryTransition(prev, next, historyStack.parent, isMobile);
		if (kind === 'noop') {
			const currentUrl = `${window.location.pathname}${window.location.search}`;
			if (targetUrl !== currentUrl && targetUrl !== lastWrittenUrl) {
				safeReplaceState(targetUrl, prev);
			}
			return;
		}

		if (kind === 'back') {
			const parentEntry = historyStack.stepBack();
			if (parentEntry) {
				lastSyncedEntryId = parentEntry.id;
				lastWrittenUrl = targetUrl;
				inFlightBack = true;
				clearBackTimer();
				backTimeout = setTimeout(() => {
					backTimeout = null;
					inFlightBack = false;
					const queued = pendingSnapAfterBack;
					pendingSnapAfterBack = null;
					if (queued) commitSnapshotToHistory(queued);
				}, 180);
				window.history.back();
				return;
			}
		}

		if (kind === 'push') {
			const entry = historyStack.push(next, isMobile);
			safePushState(targetUrl, entry);
			return;
		}

		const entry = historyStack.replace(next, isMobile);
		safeReplaceState(targetUrl, entry);
	}

	onMount(() => {
		const initialMachine = page.params.machine || undefined;
		const initialThread = page.url.searchParams.get('thread') || undefined;
		const initialInspector = normalizeInspectorMode(page.url.searchParams.get('inspector'));

		lastWrittenUrl = `${window.location.pathname}${window.location.search}`;
		routerReady = true;

		const handlePopState = () => {
			if (!inFlightBack) return;
			clearBackTimer();
			inFlightBack = false;
			const queued = pendingSnapAfterBack;
			pendingSnapAfterBack = null;
			if (queued) {
				queueMicrotask(() => {
					commitSnapshotToHistory(queued);
				});
			}
		};
		window.addEventListener('popstate', handlePopState);

		void workspaceStore.init({
			machine: initialMachine,
			threadId: initialThread,
			inspector: initialInspector
		});

		const unbindShortcuts = bindWorkspaceShortcuts();

		return () => {
			clearBackTimer();
			window.removeEventListener('popstate', handlePopState);
			unbindShortcuts();
			workspaceStore.dispose();
		};
	});

	// Apply shallow-routed Back/Forward transitions when SvelteKit updates page.state on popstate.
	$effect(() => {
		if (!routerReady || !workspaceStore.initialized) return;
		const ws = page.state?.ws;
		if (!isWorkspaceHistoryEntry(ws)) return;
		if (ws.id === lastSyncedEntryId) return;

		untrack(() => {
			clearBackTimer();
			inFlightBack = false;
			pendingSnapAfterBack = null;
			lastSyncedEntryId = ws.id;
			lastWrittenUrl = `${window.location.pathname}${window.location.search}`;
			historyInitialized = true;
			historyStack.syncToPopped(ws, mobileQuery.current);
			transientOverlayRegistry.dismissAbove(ws.overlay === 'transient' ? ws.transientId : null);
			void workspaceStore.applyHistorySnapshot(ws, { isMobile: mobileQuery.current });
		});
	});

	// Sync external cross-route history navigation (Back/Forward from outside Workspace or explicit links).
	afterNavigate((nav) => {
		routerReady = true;
		if (!workspaceStore.initialized) return;
		if (nav.type !== 'popstate' && nav.type !== 'link') return;

		const ws = page.state?.ws;
		if (isWorkspaceHistoryEntry(ws)) {
			if (ws.id === lastSyncedEntryId) return;
			lastSyncedEntryId = ws.id;
			lastWrittenUrl = `${window.location.pathname}${window.location.search}`;
			historyInitialized = true;
			historyStack.syncToPopped(ws, mobileQuery.current);
			transientOverlayRegistry.dismissAbove(ws.overlay === 'transient' ? ws.transientId : null);
			void workspaceStore.applyHistorySnapshot(ws, { isMobile: mobileQuery.current });
			return;
		}

		const url = nav.to?.url;
		if (!url) return;
		const currentUrl = `${url.pathname}${url.search}`;
		if (currentUrl === lastWrittenUrl) return;

		const machine = nav.to?.params?.machine || undefined;
		const threadId = url.searchParams.get('thread') || undefined;
		const inspector = normalizeInspectorMode(url.searchParams.get('inspector'));
		lastWrittenUrl = currentUrl;

		if (machine || threadId || inspector) {
			void workspaceStore.syncFromUrl({ machine, threadId, inspector }).then(() => {
				const snap = captureSnapshot();
				if (snap.machine) {
					const entry = historyStack.reset(snap, undefined, mobileQuery.current);
					safeReplaceState(buildTargetUrl(snap.machine), entry);
				}
			});
		}
	});

	// Reflect Workspace surface & thread transitions into SvelteKit shallow history.
	$effect(() => {
		if (!routerReady || !workspaceStore.initialized || typeof window === 'undefined') return;
		// Track every reactive routing ingredient explicitly.
		const slug = workspaceStore.activeMachineSlug;
		void workspaceStore.activeThreadId;
		void workspaceStore.draftNewThread;
		void workspaceStore.mobileTab;
		void workspaceStore.mobileFileOpen;
		void workspaceStore.inspectorMode;
		void workspaceStore.machineInspectorTab;
		void workspaceStore.activeFileTabId;
		void workspaceStore.inspectorFullWidth;
		void workspaceStore.paletteOpen;
		void workspaceStore.projectSwitcherOpen;
		void workspaceStore.newMachineModalOpen;
		void workspaceStore.findInThreadOpen;
		void transientOverlayRegistry.topId;
		void mobileQuery.current;
		if (!slug) return;

		untrack(() => {
			commitSnapshotToHistory(captureSnapshot());
		});
	});
</script>

<div class="hk ws-root">
	<main id="main" tabindex="-1" class="ws-app-main">
		<WorkspaceShell>
			{@render children()}
		</WorkspaceShell>
	</main>
</div>

<style>
	.ws-app-main {
		width: 100%;
		height: 100%;
		overflow: hidden;
	}
</style>
