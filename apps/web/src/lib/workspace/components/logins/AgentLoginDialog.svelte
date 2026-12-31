<!--
  The one login dialog (DECISIONS I-2610), mounted once in WorkspaceShell. Every entry point
  opens it through agentLogins.open(machine, agent), from a click: that click
  starts the CLI's own login on the machine.

  The attempt's sign-in URL and device code live in `detail` here and nowhere
  else, and go when the dialog closes. While an attempt is live the dialog
  asks the machine every 2 seconds and again when the tab comes back to the
  front: a phone drops the event stream while the person signs in elsewhere.

  Only Cancel ends an attempt. Closing the dialog any other way leaves it
  live (the daemon ends it at its 15 minutes), so a stray press never costs
  the person the code they came back with; the agent's row then offers
  Continue, which opens this dialog on the same attempt.
-->
<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { agentLogins, type AgentLoginDialogRequest } from '$lib/workspace/agentLogins.svelte';
	import {
		agentCliName,
		agentLoginView,
		canLogIn,
		isLiveAttempt,
		isRedeliveredCode
	} from '$lib/workspace/agentLogins';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { AgentKind, AgentLogin } from '$lib/workspace/types';
	import AgentLoginDialogView from './AgentLoginDialogView.svelte';

	const POLL_MS = 2_000;
	const CLOCK_MS = 15_000;
	/** Right after a code is sent the CLI's answer is near: ask sooner than the poll. */
	const AFTER_CODE_MS = [350, 900];

	let request = $derived(agentLogins.dialog);
	let detail = $state<AgentLogin | undefined>(undefined);
	let pending = $state(false);
	let busy = $state(false);
	let requestError = $state<string | undefined>(undefined);
	let now = $state(Date.now());
	let seq = 0;
	/** This dialog has shown an attempt: one that then vanishes was lost, not never there. */
	let sawAttempt = false;

	let known = $derived(request ? agentLogins.find(request.machine, request.agent) : undefined);
	let label = $derived(agentCliName(request?.agent, detail?.label ?? known?.label));
	let view = $derived(agentLoginView(detail, pending));
	let live = $derived(pending || isLiveAttempt(detail?.attempt));

	/** The failed turn this login was started from, while it is still the thread's last. */
	function turnToRerun(req: AgentLoginDialogRequest) {
		const target = req.rerun;
		const thread = workspaceStore.activeThread;
		if (!target || !thread || thread.id !== target.threadId) return undefined;
		const turns = thread.turns ?? [];
		// Running a turn again drops the turns after it.
		if (target.turnIndex !== turns.length - 1) return undefined;
		if (thread.status === 'working' || workspaceStore.sendingMessage) return undefined;
		return { index: target.turnIndex, turn: turns[target.turnIndex] };
	}

	/** '' for a request that got no answer, or one with no code. */
	function errorCode(err: unknown): string {
		return err instanceof api.WorkspaceApiError ? (err.code ?? '') : '';
	}

	function take(req: AgentLoginDialogRequest, entry: AgentLogin) {
		const was = detail?.attempt?.state;
		now = Date.now();
		detail = entry;
		if (entry.attempt) sawAttempt = true;
		agentLogins.apply(req.machine, entry);
		if (entry.attempt?.state === 'done' && was !== 'done') void loggedIn(req);
	}

	/**
	 * The login reached `done` with this dialog open. The composer moves to
	 * the agent that just logged in when the one it had is logged out, so the
	 * next prompt does not go to an agent that cannot answer. A login started
	 * from a failed turn that is still the thread's last runs that turn again
	 * and closes: the person logged in to get its answer.
	 */
	async function loggedIn(req: AgentLoginDialogRequest) {
		const refreshPromise =
			req.machine === workspaceStore.activeMachineSlug
				? workspaceStore.refreshAgents({ machine: req.machine, force: true })
				: Promise.resolve();
		const again = turnToRerun(req);
		if (again) {
			close();
			try {
				await workspaceStore.rerunTurn(again.index, again.turn.prompt, again.turn.attachments);
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'The turn did not start.');
			}
			return;
		}
		await useAgentInComposer(req.machine, req.agent, refreshPromise);
	}

	async function useAgentInComposer(
		machine: string,
		agent: AgentKind,
		refreshPromise: Promise<void>
	) {
		if (machine !== workspaceStore.activeMachineSlug) return;
		const thread = workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread;
		const current = thread?.agent ?? workspaceStore.draftAgent;
		if (current === agent) {
			await refreshPromise;
			return;
		}
		const held = agentLogins.find(machine, current);
		if (!held || !canLogIn(held) || held.login !== 'not_logged_in') {
			await refreshPromise;
			return;
		}
		const modelOf = () => {
			const option = workspaceStore.agents.find((a) => a.kind === agent && a.installed);
			return option ? option.default_model || option.models[0]?.id || '' : undefined;
		};
		const known = modelOf();
		if (known === undefined) {
			await refreshPromise;
			return;
		}
		// A new thread moves at once: the person may send within a second, and
		// with no model named it takes the agent's own default.
		if (!thread) workspaceStore.setDraftAgentModel(agent, known);
		// A logged-out agent lists no models; the machine lists them now. That
		// answer can take seconds, so nothing above waits for it.
		await refreshPromise;
		const model = modelOf();
		if (!thread || !model) return;
		// A thread names its model, so it moves only once the agent lists one,
		// and only if the person has not moved it meanwhile.
		const now = workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread;
		if (now?.id !== thread.id || now.agent !== current) return;
		workspaceStore.setDraftAgentModel(agent, model);
		try {
			await workspaceStore.updateThreadSettings({ agent, model });
		} catch {
			// The thread keeps its agent; the picker still offers the switch.
		}
	}

	async function start(req: AgentLoginDialogRequest) {
		const mine = ++seq;
		pending = true;
		requestError = undefined;
		try {
			const res = await api.startAgentLogin(req.machine, req.agent);
			if (mine === seq) take(req, res.agent);
		} catch (err) {
			if (mine === seq) requestError = errorCode(err);
		} finally {
			if (mine === seq) pending = false;
		}
	}

	async function load(req: AgentLoginDialogRequest) {
		const mine = seq;
		try {
			const entry = await api.getAgentLogin(req.machine, req.agent);
			if (mine === seq && agentLogins.dialog === req) take(req, entry);
		} catch {
			// One missed answer: the next poll asks again.
		}
	}

	async function submitCode(code: string) {
		const req = request;
		const attemptId = detail?.attempt?.id;
		if (!req || !attemptId || busy) return;
		busy = true;
		try {
			take(req, await api.submitAgentLoginCode(req.machine, req.agent, attemptId, code));
			for (const ms of AFTER_CODE_MS) setTimeout(() => void load(req), ms);
		} catch (err) {
			const failed = errorCode(err);
			// The code may have arrived on a first delivery this tab never saw
			// answered: ask where the attempt stands and say nothing.
			if (isRedeliveredCode(failed)) await load(req);
			else requestError = failed;
		} finally {
			busy = false;
		}
	}

	/** Closes the dialog and forgets the URL and device code. The attempt stays as it is. */
	function close() {
		const req = request;
		if (!req) return;
		seq += 1;
		detail = undefined;
		pending = false;
		busy = false;
		requestError = undefined;
		sawAttempt = false;
		agentLogins.close();
		void agentLogins.refresh(req.machine, { force: true });
	}

	/** The Cancel button: the one way to end an attempt early. */
	function cancel() {
		const req = request;
		if (!req) return;
		const ending = live;
		close();
		if (!ending) return;
		void api
			.cancelAgentLogin(req.machine, req.agent)
			.then((entry) => agentLogins.apply(req.machine, entry))
			.catch(() => {});
	}

	function retry() {
		if (request) void start(request);
	}

	function openPage(url: string) {
		if (/^https:\/\//i.test(url)) void workspaceHost.openExternal(url);
	}

	// A request opens the dialog: start the login the click asked for, or
	// show the attempt this tab already had (a reload).
	$effect(() => {
		const req = request;
		if (!req) return;
		detail = undefined;
		requestError = undefined;
		sawAttempt = false;
		now = Date.now();
		if (req.start) void start(req);
		else {
			pending = true;
			void load(req).finally(() => (pending = false));
		}
		return transientOverlayRegistry.register(close);
	});

	// Live: ask every 2 seconds, and when the tab comes back to the front.
	$effect(() => {
		const req = request;
		if (!req || !live || pending) return;
		const poll = setInterval(() => void load(req), POLL_MS);
		const onVisible = () => {
			if (document.visibilityState === 'visible') void load(req);
		};
		document.addEventListener('visibilitychange', onVisible);
		return () => {
			clearInterval(poll);
			document.removeEventListener('visibilitychange', onVisible);
		};
	});

	$effect(() => {
		if (!request) return;
		const clock = setInterval(() => (now = Date.now()), CLOCK_MS);
		return () => clearInterval(clock);
	});

	// The event stream said this agent's attempt moved: ask now, not at the next poll.
	let knownState = $derived(known?.attempt?.state);
	$effect(() => {
		const req = request;
		if (!req || pending || !knownState) return;
		if (knownState !== detail?.attempt?.state) void load(req);
	});

	// No attempt to show. Cancelled elsewhere, or a reload whose attempt has
	// ended: the dialog goes away. An attempt this dialog was showing that the
	// machine no longer has (it restarted) is a failure the person is told.
	$effect(() => {
		if (!request || requestError !== undefined || view !== 'closed') return;
		if (sawAttempt && !detail?.attempt) requestError = 'attempt_lost';
		else close();
	});
</script>

{#if request}
	<AgentLoginDialogView
		open
		entry={detail}
		{label}
		{pending}
		{busy}
		{requestError}
		{now}
		onopenpage={openPage}
		onsubmitcode={submitCode}
		onretry={retry}
		oncancel={cancel}
		onclose={close}
	/>
{/if}
