// How the dashboard names and groups a project's events (api.md
// "Events"; the kinds are docs/features/notifications.md's, and the
// guest_state_changed the api writes on every start and stop). A kind the
// dashboard has not heard of shows its own name, so a new one is never
// hidden; it falls in the machine group until it is added here.

export type EventTone = 'error' | 'attention' | 'ok' | 'neutral';
export type EventGroup = 'agent' | 'machine' | 'error';

export interface EventKindInfo {
	/** A word or two for the event's tag: "done", "needs input". */
	label: string;
	/** error is red, attention amber (waiting on you), ok emerald, neutral grey. */
	tone: EventTone;
	group: EventGroup;
}

/**
 * The agent hooks' kinds, the three an agent sends itself (I-244, I-688)
 * and the record that a `repose say` reached the agent (I-1144).
 */
const AGENT_KINDS = [
	'completed',
	'needs_input',
	'error',
	'agent_message',
	'agent_question',
	'agent_done',
	'agent_prompted',
	'agent_not_prompted'
];

/** Kinds that say something failed, beyond the *_failed ones. */
const FAILED_KINDS = ['abuse_stopped'];

/**
 * Why an event notified nobody, in a few words, or undefined when it went
 * out, when it is still going out, or when the kind queues no delivery
 * (I-1280). An event that reached a channel says nothing: the answer is
 * wanted for the ping that never came, not for every row.
 */
export function notSent(delivered?: Record<string, string>): string | undefined {
	const outcomes = Object.values(delivered ?? {});
	if (outcomes.length === 0) return undefined;
	let held = false;
	let dropped = false;
	for (const v of outcomes) {
		if (v === 'held') held = true;
		else if (v.startsWith('dropped')) dropped = true;
		else return undefined; // a send time, or a failure of its own
	}
	if (held) return 'not sent yet: you are at the machine';
	if (dropped) return 'not sent: it was over by then';
	return undefined;
}

/**
 * The pager's filters (I-662), as explicit kind lists so the api can
 * filter by them. An agent's error is in both Agents and Errors.
 */
export const EVENT_FILTERS = {
	agents: [...AGENT_KINDS],
	errors: [
		'error',
		'trigger_failed',
		'base_update_failed',
		'snapshot_failed',
		'destroy_failed',
		'stop_failed',
		'power_cut',
		'freeze_failed',
		'personal_failed',
		'boot_failed',
		'abuse_stopped',
		'oom_stopped',
		'machine_crashed',
		'wake_failed',
		'disk_stopped',
		'disk_errors',
		'console_blocked',
		// The whole machine ran out of memory and the kernel killed a
		// process in it, at most one an hour (I-1943).
		'oom_killed',
		'billing_stopped'
	],
	machine: [
		'guest_state_changed',
		// A trigger's run is the machine working without the user, which
		// is what this filter is for; a failed one is under Errors too
		// (I-1256).
		'trigger_run',
		'base_updated',
		'snapshot_done',
		'idle_running',
		'not_frozen',
		'host_disk_high',
		'temp_expiring',
		'temp_destroyed',
		'host_moved',
		'host_restarted',
		// Its host, one of the account's own, stopped answering for five
		// minutes, and answers again (I-2058).
		'host_offline',
		'host_back',
		// Its guestd stopped answering for about three minutes (I-1652).
		'not_answering',
		'grant_extended',
		'grant_auto_read',
		'snapshot.created',
		'project.created'
	]
} as const satisfies Record<string, readonly string[]>;

export type EventFilter = keyof typeof EVENT_FILTERS;

const LABELS: Record<string, { label: string; tone: EventTone }> = {
	// A turn's end, which notifies nobody; the agent says it is done with
	// repose-notify --done (I-688).
	completed: { label: 'turn ended', tone: 'neutral' },
	agent_done: { label: 'done', tone: 'ok' },
	// A question or a call for input is history once it is in a list of
	// events: amber is for the one still waiting, which the caller marks
	// with eventKind's `open` (council r1: six answered asks read as six
	// open ones).
	needs_input: { label: 'needs input', tone: 'neutral' },
	error: { label: 'error', tone: 'error' },
	agent_question: { label: 'question', tone: 'neutral' },
	agent_message: { label: 'message', tone: 'neutral' },
	// A message the owner sent with `repose say`, typed into the agent's
	// terminal (I-1144). The summary is who sent it, never the message.
	agent_prompted: { label: 'got a message', tone: 'neutral' },
	// A waiting message dropped before going into the agent's terminal
	// (I-1764, I-2090). The summary is the cause, never the message.
	agent_not_prompted: { label: 'message not delivered', tone: 'attention' },
	guest_state_changed: { label: 'machine', tone: 'neutral' },
	base_updated: { label: 'base', tone: 'neutral' },
	// "unused" is the fixed word for a machine nobody has touched for a
	// day (I-617): eventverbs.go, `repose ls` and the projects list all
	// say it, and this card said "idle", which is an agent's state
	// (I-826).
	// A trigger's run. The summary is the agent's own `--done` words
	// where it sent any, else the reason in the words of
	// features/triggers.md §4.1.
	trigger_run: { label: 'trigger', tone: 'neutral' },
	trigger_failed: { label: 'trigger failed', tone: 'error' },
	idle_running: { label: 'unused', tone: 'attention' },
	temp_expiring: { label: 'expiring', tone: 'attention' },
	temp_destroyed: { label: 'destroyed', tone: 'neutral' },
	host_moved: { label: 'moved', tone: 'neutral' },
	billing_stopped: { label: 'stopped', tone: 'error' },
	'project.created': { label: 'created', tone: 'neutral' },
	// A restart of the machine's server, or of the customer's own host,
	// stopped it (I-645); the summary names which and when it was back.
	// "server restart" read as repose's on a Mac (review-dash-2 P3 12).
	host_restarted: { label: 'restarted', tone: 'attention' },
	// The account's own host stopped answering, and answers again
	// (I-2058); the CLI's words (eventverbs).
	host_offline: { label: 'host offline', tone: 'attention' },
	host_back: { label: 'host back online', tone: 'neutral' },
	// A running machine that has not answered for about three minutes
	// (I-1652): the summary says how long and what `repose start` costs.
	not_answering: { label: 'not answering', tone: 'attention' },
	notifications_paused: { label: 'paused', tone: 'neutral' },
	// A machine resting paused past the freeze line stays paused (I-2022).
	not_frozen: { label: 'not frozen', tone: 'attention' },
	// An owned host's disk pool crossed its warning mark (I-1992).
	host_disk_high: { label: 'host disk high', tone: 'attention' },
	// A machine ran while its owned host's disk pool filled (I-1992); matches eventverbs.go.
	disk_errors: { label: 'disk errors, host disk full', tone: 'error' },
	// The machine hangs and only a restart helps (I-2714); matches eventverbs.go.
	console_blocked: { label: 'hangs, needs a restart', tone: 'error' },
	// The kernel killed a process because the machine ran out of memory
	// (I-1943); the CLI's words (eventverbs).
	oom_killed: { label: 'out of memory', tone: 'error' },
	// Connector automatic grant notices (I-2050, I-2344).
	grant_extended: { label: 'grant extended', tone: 'neutral' },
	grant_auto_read: { label: 'read grant approved', tone: 'neutral' }
};

/** How long the machine card says the machine ran out of memory (I-1943). */
export const OOM_SHOWN_MS = 60 * 60 * 1000;

/**
 * The time of the newest oom_killed event among `evs` when it is under
 * OOM_SHOWN_MS old, else undefined: the machine card's "out of memory 12m
 * ago" beside the memory figure (I-1943).
 */
export function recentOOM(
	evs: readonly { kind: string; ts: string }[],
	now = Date.now()
): string | undefined {
	let newest: string | undefined;
	let newestMs = -Infinity;
	for (const e of evs) {
		if (e.kind !== 'oom_killed') continue;
		const ms = new Date(e.ts).getTime();
		if (ms > newestMs) {
			newestMs = ms;
			newest = e.ts;
		}
	}
	return newest !== undefined && now - newestMs < OOM_SHOWN_MS ? newest : undefined;
}

/** The kinds that are an agent's own turn output, not a message it chose to send. */
export const TURN_KINDS: readonly string[] = ['completed', 'needs_input', 'error'];

/**
 * Turn output from an agent with no terminal: a Workspace thread's turn
 * end, prompt or error (DECISIONS I-2615). An event carries `agent_id`
 * only for such an agent (I-1784). The Overview's Latest events and
 * /projects' Recent activity leave these out, as Messages does; a
 * thread's turns are read in Workspace, and the Events tab stays the
 * full log.
 */
export function noTerminalTurn(e: { kind: string; agent_id?: string }): boolean {
	return !!e.agent_id && TURN_KINDS.includes(e.kind);
}

// A relay delivery's summary is the sending agent as the machine names it
// (I-1786): "AGENT [NAME ](aHEX)", the id cut to 9 characters. A Workspace
// thread's id reads "ws-HEX" (I-2615).
const RELAY_SENDER =
	/^(claude|codex|opencode|gemini|agy|pi) (?:(.+) )?\((?:a[0-9a-f]{6,16}|ws-[0-9a-z]{1,13})\)$/;
// Auto-generated Logto handles (`user-c7fh26yzrl93`) have no human meaning on
// a user's own events; display "from you" instead of the opaque id (ENG-435).
const GENERATED_HANDLE = /^user-[a-z0-9]{6,}$/i;

/**
 * The words an event row shows for its summary. A delivered message
 * (agent_prompted) says who it came from: "from you" for the signed-in
 * account's own handle or a generated `user-...` handle (ENG-435), the
 * handle for another human sender, or the agent and its window for one an
 * agent sent through the relay, without the opaque id, and without the
 * agent's name twice when the window is named after it.
 */
export function eventSummary(kind: string, summary: string, myHandle?: string): string {
	if (kind !== 'agent_prompted' || !summary) return summary;
	const m = RELAY_SENDER.exec(summary);
	if (!m) {
		if (myHandle ? summary === myHandle : GENERATED_HANDLE.test(summary)) {
			return 'from you';
		}
		return `from ${summary}`;
	}
	const [, agent, name] = m;
	return name && name !== agent ? `from ${agent} in ${name}` : `from ${agent}`;
}

/** Kinds that ask the owner something; amber only while `open`. */
const ASKING_KINDS = ['agent_question', 'needs_input'];

/**
 * The label, tone and group of an event's kind. `open` says a question or
 * call for input is still waiting on the owner: only then is it amber.
 */
export function eventKind(kind: string, agent?: string, open = false): EventKindInfo {
	if (open && ASKING_KINDS.includes(kind)) {
		return { ...LABELS[kind], tone: 'attention', group: 'agent' };
	}
	if (kind === 'oom_stopped') {
		// repose stopped it so the others keep running (I-1650): the
		// CLI's words (eventverbs), amber, still under Errors. It read
		// "failed" in red (pass2-dash N6, I-1658).
		return { label: 'stopped, host out of memory', tone: 'attention', group: 'error' };
	}
	if (kind === 'wake_failed') {
		return { label: 'did not wake', tone: 'error', group: 'error' };
	}
	if (kind === 'machine_crashed') {
		return { label: 'keeps crashing', tone: 'error', group: 'error' };
	}
	if (kind === 'power_cut') {
		// It did not shut down when asked (I-2717).
		return { label: 'power cut', tone: 'attention', group: 'error' };
	}
	if (kind === 'disk_stopped') {
		// repose stopped it because its owned host's disk pool filled (I-1992).
		return { label: 'stopped, host disk full', tone: 'attention', group: 'error' };
	}
	if (kind.endsWith('_failed') || FAILED_KINDS.includes(kind)) {
		return { label: 'failed', tone: 'error', group: 'error' };
	}
	// The api writes some kinds dotted (snapshot.created, project.created),
	// as the CLI's eventverbs reads them.
	if (kind.startsWith('snapshot_') || kind.startsWith('snapshot.')) {
		return { label: 'snapshot', tone: 'neutral', group: 'machine' };
	}
	const known = LABELS[kind];
	if (known) {
		const group: EventGroup =
			known.tone === 'error' ? 'error' : AGENT_KINDS.includes(kind) ? 'agent' : 'machine';
		return { ...known, group };
	}
	// An unknown kind reads as words, as the CLI's eventverbs.Verb does.
	return { label: kind.replace(/[._]/g, ' '), tone: 'neutral', group: agent ? 'agent' : 'machine' };
}

/** The kit dot class for a kind's 6px cue: amber for a question or input
 * asked, red for an error, grey otherwise. The project's Events list and
 * /projects' Recent activity draw the same cue from it. */
export function toneDot(tone: EventTone): string {
	return tone === 'error' ? 'hk-dot--err' : tone === 'attention' ? 'hk-dot--warn' : '';
}
