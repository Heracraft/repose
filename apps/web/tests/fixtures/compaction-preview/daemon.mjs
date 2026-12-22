// A stand-in repose-workspace for looking at context compaction and usage
// limits in the real Workspace UI (docs/interfaces/workspace-compaction.md,
// workspace-usage-limits.md). It holds one thread per state, answers the
// routes the page asks for, and plays a manual compaction or a rerun when you
// start one. Nothing here runs an agent.
//
//   node daemon.mjs [port]     default 5751; see ./preview for the whole thing
import http from 'node:http';

const PORT = Number(process.argv[2] || process.env.PORT || 5751);
const MACHINE = 'preview';
const REPO = '/home/dev/app';
const HOUR_AGO = new Date(Date.now() - 3600_000).toISOString();
const iso = (msAgo = 0) => new Date(Date.now() - msAgo).toISOString();

const SUMMARY = `## Goal

Move session storage from cookies to the \`sessions\` table without logging anyone out.

## Done

- Added migration \`0042_sessions.sql\` and registered it in \`migrations.go\`.
- \`SessionStore\` reads the table first and falls back to the cookie.
- Tests: \`go test ./internal/auth/...\` passes (41 tests).

## Decisions you made

- Keep the cookie fallback for 30 days, then delete it.
- No Redis. Postgres only.

## Next

1. Write the backfill job for sessions created before the migration.
2. Remove \`legacyCookieName\` once the fallback window ends.
`;

function bigSummary() {
	const parts = ['## Everything the agent kept\n'];
	let i = 1;
	while (parts.join('\n').length < 64 * 1024 - 400) {
		parts.push(
			`### File ${i}: internal/service/handler_${i}.go\n\n` +
				`- Read lines 1 to ${40 + i}. The handler validates the request, loads the project and writes an audit row.\n` +
				`- Changed \`handle${i}\` to return \`ErrNotFound\` when the project is gone, and added a test for it.\n` +
				`- Open question: whether \`retryBudget${i}\` should be shared with the worker pool.\n`
		);
		i += 1;
	}
	return parts.join('\n');
}

let seq = 0;
const id = (p) => `${p}-${(seq += 1).toString(36).padStart(4, '0')}`;

function step(kind, label, extra = {}) {
	return { id: id('st'), kind, label, status: 'ok', duration_ms: 420, ...extra };
}

function compactionStep(c) {
	const status = c.state === 'running' ? 'running' : c.state === 'done' ? 'ok' : 'error';
	return {
		id: id('cmp'),
		kind: 'compaction',
		label: 'Context compaction',
		status,
		compaction: { trigger: 'auto', started_at: HOUR_AGO, ...c }
	};
}

function turn(prompt, parts, extra = {}) {
	const steps = [];
	const blocks = [];
	let md = '';
	for (const p of parts) {
		if (typeof p === 'string') {
			blocks.push({ kind: 'text', text: p });
			md += p;
		} else {
			steps.push(p);
			blocks.push({ kind: 'step', step_id: p.id });
		}
	}
	return {
		id: id('turn'),
		index: 0,
		prompt,
		created_at: HOUR_AGO,
		duration_ms: 64_000,
		steps,
		blocks,
		assistant_md: md,
		streaming: false,
		edited_files: [],
		context_tokens: 0,
		output_tokens: 0,
		...extra
	};
}

/** A manual compaction: its own turn, the note, one step. */
function manualTurn(c, extra = {}) {
	return turn('', [compactionStep({ trigger: 'manual', ...c })], {
		system_note: 'Context compaction',
		duration_ms: c.duration_ms,
		streaming: c.state === 'running',
		...extra
	});
}

const threads = new Map();
function thread(title, fields, turns) {
	const t = {
		id: id('thr'),
		machine: MACHINE,
		title,
		agent: 'claude',
		model: 'claude-opus-5',
		worktree: REPO,
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		context_tokens: 0,
		output_tokens: 0,
		created_at: HOUR_AGO,
		updated_at: iso(threads.size * 1000),
		queue: [],
		pending_approvals: [],
		// A daemon that knows the contract sends these four on every thread.
		...(fields.older ? {} : { context_window: 0, auto_compact_at: 0, can_compact: false, compact_focus: false }),
		...fields,
		turns: turns.map((tn, i) => ({ ...tn, index: i }))
	};
	t.turn_count = t.turns.length;
	threads.set(t.id, t);
	return t;
}

const NEW = { context_window: 1_000_000, auto_compact_at: 835_000, can_compact: true, compact_focus: true };
const ask = 'Move session storage from cookies to the sessions table.';
const work = () => [
	step('read', 'Read internal/auth/session.go'),
	step('edit', 'Edit internal/auth/session.go', { file_path: 'internal/auth/session.go' }),
	step('bash', 'go test ./internal/auth/...', { command: 'go test ./internal/auth/...', output: 'ok  \tapp/internal/auth\t1.2s' })
];
const reply = 'The store reads the table first and falls back to the cookie. Tests pass.';

// Running threads restart their clock on each load, so a capture always shows a live count.
const live = [];
function running(t, sinceMs) {
	live.push({ t, sinceMs });
	return t;
}

running(
	thread('Compacting, by hand', { ...NEW, context_tokens: 612_000, status: 'working', bucket: 'active', status_line: 'Compacting context' }, [
		turn(ask, [...work(), reply]),
		manualTurn({ state: 'running', focus: 'the migration plan and the test results' })
	]),
	47_000
);
running(
	thread('Compacting, in the middle of a turn', { ...NEW, context_tokens: 836_000, status: 'working', bucket: 'active', status_line: 'Compacting context', queue: [{ id: 'q1', text: 'Then write the backfill job.', created_at: HOUR_AGO }] }, [
		turn(ask, [...work(), reply]),
		turn('Now remove the cookie fallback.', ['I will read the callers first.', ...work(), compactionStep({ state: 'running' })], { streaming: true, duration_ms: undefined })
	]),
	92_000
);
thread('Compacted by hand, with a focus', { ...NEW, context_tokens: 31_000 }, [
	turn(ask, [...work(), reply]),
	manualTurn({ state: 'done', focus: 'the migration plan and the test results', duration_ms: 48_000, before_tokens: 612_000, after_tokens: 30_400, summary: SUMMARY }),
	turn('Write the backfill job.', [...work(), 'The backfill job is in `cmd/backfill`. It ran clean on a copy of staging.'])
]);
thread('Compacted in the middle of a turn', { ...NEW, context_tokens: 58_000 }, [
	turn(ask, [
		'I will read the callers first.',
		...work(),
		compactionStep({ state: 'done', duration_ms: 71_000, before_tokens: 965_000, after_tokens: 30_100, summary: SUMMARY }),
		...work(),
		reply
	])
]);
thread('Compacted, size after unknown', { ...NEW, context_tokens: 0 }, [
	turn(ask, [...work(), compactionStep({ state: 'done', duration_ms: 52_000, before_tokens: 840_000, summary: SUMMARY }), reply]),
	turn('And with no sizes or summary at all?', [...work(), compactionStep({ state: 'done' }), reply])
]);
thread('Compaction failed', { ...NEW, context_tokens: 612_000 }, [
	turn(ask, [...work(), reply]),
	manualTurn({ state: 'failed', duration_ms: 9_000, before_tokens: 612_000, error: 'Claude reached its usage limit before it finished the summary.' })
]);
thread('Compaction stopped', { ...NEW, context_tokens: 612_000 }, [
	turn(ask, [...work(), reply]),
	manualTurn({ state: 'stopped', duration_ms: 21_000, before_tokens: 612_000 }),
	turn('Carry on without compacting.', [...work(), compactionStep({ state: 'stopped' }), reply])
]);
thread('A summary of 64 KiB', { ...NEW, context_tokens: 88_000 }, [
	turn(ask, [...work(), reply]),
	manualTurn({ state: 'done', duration_ms: 94_000, before_tokens: 965_000, after_tokens: 88_000, summary: bigSummary() })
]);
thread(
	'100 compactions in one thread',
	{ ...NEW, context_tokens: 212_000 },
	Array.from({ length: 100 }, (_, i) =>
		turn(`Step ${i + 1} of the migration.`, [
			...work(),
			compactionStep({ state: i % 17 === 5 ? 'failed' : 'done', error: i % 17 === 5 ? 'Claude timed out while writing the summary.' : undefined, duration_ms: 42_000 + i * 500, before_tokens: 835_000 + i * 100, after_tokens: 30_000 + i * 40, summary: SUMMARY }),
			`Step ${i + 1} is done.`
		])
	)
);
thread('Meter close to the automatic compaction', { context_window: 200_000, auto_compact_at: 167_000, can_compact: true, compact_focus: true, context_tokens: 161_500, model: 'claude-sonnet-4-5' }, [
	turn(ask, [...work(), reply])
]);
thread('Agent that cannot compact', { agent: 'pi', model: 'openrouter/pi-default', context_window: 128_000, context_tokens: 74_000 }, [
	turn(ask, [...work(), reply])
]);
thread('Agent that takes no focus', { agent: 'codex', model: 'gpt-5', context_window: 400_000, can_compact: true, context_tokens: 212_000 }, [
	turn(ask, [...work(), reply])
]);
thread('Agent that reports no window', { can_compact: true, context_tokens: 74_000 }, [
	turn(ask, [...work(), reply])
]);
thread('Plan mode, compaction last', { ...NEW, context_tokens: 30_000, access_mode: 'plan' }, [
	turn('Plan the migration.', ['1. Add the table.\n2. Read it first.\n3. Backfill.'], { plan_ready: true, plan_approved: true }),
	manualTurn({ state: 'done', duration_ms: 44_000, before_tokens: 412_000, after_tokens: 30_000, summary: SUMMARY }, { plan_ready: true })
]);
{
	const approval = { id: 'apr-1', machine: MACHINE, thread_id: '', kind: 'tool_exec', tool_name: 'Bash', command: 'psql -f 0042_sessions.sql', reason: 'Claude wants to run a migration.', status: 'granted', created_at: HOUR_AGO };
	const t = thread('Compaction after an approval', { ...NEW, context_tokens: 30_000 }, [
		turn(ask, [...work(), reply], { approval }),
		manualTurn({ state: 'done', duration_ms: 44_000, before_tokens: 412_000, after_tokens: 30_000, summary: SUMMARY })
	]);
	approval.thread_id = t.id;
}
// A daemon from before this contract: the note, no step, no meter fields.
thread('Older daemon, compacted', { older: true, context_tokens: 30_000 }, [
	turn(ask, [...work(), reply]),
	turn('', [], { system_note: 'Context compaction', duration_ms: 61_000 }),
	turn('Write the backfill job.', [...work(), reply])
]);
running(
	thread('Older daemon, compacting', { older: true, context_tokens: 412_000, status: 'working', bucket: 'active' }, [
		turn(ask, [...work(), reply]),
		turn('', [], { system_note: 'Context compaction', streaming: true, duration_ms: undefined })
	]),
	0
);

// ---------- usage limits ----------
// One thread per state of docs/interfaces/workspace-usage-limits.md. Times are
// set from the clock at each start, so a capture always shows a reset ahead.
const inMs = (ms) => new Date(Date.now() + ms).toISOString();
const H = 3600_000;
const limitError = "Error: You've hit your 5-hour limit · resets 4am (America/New_York)";
function limitedTurn(prompt, limit, parts = []) {
	const l = { agent: 'claude', ...limit };
	return turn(prompt, [...parts, limitError], { error_code: 'usage_limit', limit: l, agent: l.agent });
}
const failed = (last_error) => ({ status: 'error', last_error, updated_at: iso(-5000) });
const FIVE = { agent: 'claude', window: 'five_hour', resets_at: inMs(3 * H) };
const hold = (limit, extra = {}) => ({ ...limit, since: iso(20 * 60_000), on_model: 'claude-opus-5', ...extra });
const QUEUE = () => [
	{ id: id('q'), text: 'Then write the backfill job.', created_at: HOUR_AGO },
	{ id: id('q'), text: 'And open the PR.', created_at: HOUR_AGO }
];
const half = ['I will read the callers first.', ...work()];

thread('Held: continues by itself', { ...NEW, context_tokens: 212_000, ...failed('5-hour limit'), hold: hold(FIVE, { continues_at: FIVE.resets_at }), queue: QUEUE() }, [
	turn(ask, [...work(), reply]),
	limitedTurn('Now remove the cookie fallback.', FIVE, half)
]);
{
	const weekly = { agent: 'claude', window: 'weekly', resets_at: inMs(70 * H) };
	thread('Held: waits for you, weekly limit', { ...NEW, context_tokens: 212_000, ...failed('weekly limit'), hold: hold(weekly) }, [
		turn(ask, [...work(), reply]),
		limitedTurn('Now remove the cookie fallback.', weekly, half)
	]);
	const none = { agent: 'opencode', window: 'other' };
	thread('Held: no reset time', { agent: 'opencode', model: 'anthropic/claude-sonnet-4-5', context_tokens: 88_000, ...failed('usage limit'), hold: hold(none, { on_model: 'anthropic/claude-sonnet-4-5' }) }, [
		turn(ask, [...work(), reply]),
		limitedTurn('Now remove the cookie fallback.', none)
	]);
	const credits = { agent: 'pi', window: 'credits' };
	thread('Held: credits spent', { agent: 'pi', model: 'openrouter/pi-default', context_window: 128_000, context_tokens: 74_000, ...failed('credits'), hold: hold(credits, { on_model: 'openrouter/pi-default' }) }, [
		turn(ask, [...work(), reply]),
		limitedTurn('Now remove the cookie fallback.', credits, half)
	]);
	const gone = { agent: 'codex', window: 'five_hour', resets_at: inMs(2 * H) };
	thread('Held: the limit lifted', { agent: 'codex', model: 'gpt-5', context_window: 400_000, can_compact: true, context_tokens: 212_000, ...failed('5-hour limit'), hold: hold(gone, { lifted: true, on_model: 'gpt-5' }), queue: QUEUE().slice(0, 1) }, [
		turn(ask, [...work(), reply]),
		limitedTurn('Now remove the cookie fallback.', gone, half)
	]);
	thread('Held: went on four times, now it waits', { ...NEW, context_tokens: 212_000, ...failed('5-hour limit'), hold: hold({ ...FIVE, resets_at: inMs(0.4 * H) }, { tries: 4 }) }, [
		limitedTurn(ask, { ...FIVE, resets_at: inMs(0.4 * H) })
	]);
	thread('Held: moved to Codex, not started', { ...NEW, agent: 'codex', model: 'gpt-5', context_tokens: 212_000, ...failed('5-hour limit'), hold: hold(FIVE) }, [
		turn(ask, [...work(), reply]),
		limitedTurn('Now remove the cookie fallback.', FIVE, half)
	]);
	const model = { agent: 'claude', window: 'model', model: 'Opus', resets_at: inMs(26 * H) };
	thread('Held: one model, in a thread whose own title also runs long enough to need cutting', { ...NEW, context_tokens: 212_000, ...failed('model limit'), hold: hold(model, { continues_at: undefined }) }, [
		limitedTurn(ask, model, half)
	]);
	// An agent that names the model only by its id: the card has to cut it.
	const raw = { agent: 'opencode', window: 'model', model: 'anthropic/claude-opus-5-20261101-extended-thinking-preview', resets_at: inMs(26 * H) };
	thread('Held: a model named by its id', { agent: 'opencode', model: raw.model, context_tokens: 88_000, ...failed('model limit'), hold: hold(raw, { on_model: raw.model }) }, [
		limitedTurn(ask, raw, half)
	]);
	thread('Held: three limits in one thread', { ...NEW, context_tokens: 212_000, ...failed('5-hour limit'), hold: hold(FIVE, { continues_at: FIVE.resets_at }) }, [
		limitedTurn(ask, { ...FIVE, resets_at: inMs(-9 * H) }, half),
		turn('Run the tests before you go on.', [...work(), limitError], { system_note: 'Continued after a usage limit', error_code: 'usage_limit', limit: { ...FIVE, resets_at: inMs(-4 * H) }, agent: 'claude' }),
		turn('', [limitError], { system_note: 'Continued after a usage limit', error_code: 'usage_limit', limit: FIVE, agent: 'claude' })
	]);
}
// One account's limit stops every thread on it: the rail has to stay calm.
for (const title of ['Billing webhooks retry', 'Flaky importer test', 'Docs: session storage', 'Rate limiter for /export', 'Upgrade pgx to v6', 'Audit log pagination', 'Nightly dependency bumps', 'Trim the Docker image']) {
	thread(title, { ...NEW, context_tokens: 96_000, ...failed('5-hour limit'), hold: hold(FIVE, { continues_at: FIVE.resets_at }) }, [
		limitedTurn(ask, FIVE, half)
	]);
}
thread('Usage: Codex, 5-hour window nearly used', { agent: 'codex', model: 'gpt-5', context_window: 400_000, can_compact: true, context_tokens: 212_000 }, [
	turn(ask, [...work(), reply])
]);
// The limit's contract without the hold: the first version of the daemon.
thread('Older daemon: a limit, no hold', { ...NEW, context_tokens: 212_000, ...failed('5-hour limit'), queue: QUEUE() }, [
	turn(ask, [...work(), reply]),
	limitedTurn('Now remove the cookie fallback.', FIVE, half)
]);
// A daemon from before any of it: the agent's sentence and nothing else.
thread('Older daemon: the raw sentence', { context_tokens: 212_000, ...failed("You've hit your 5-hour limit · resets 4am (America/New_York)") }, [
	turn(ask, [...work(), reply]),
	turn('Now remove the cookie fallback.', [limitError])
]);

// Accounts, as the agents last said. POST /api/v1/__scene {name} swaps them:
// `limit` (the start), `alone`, `near`, `paying`, `plenty`.
const prefs = { notify_when_away: false, notify_channels_configured: false, wait_at_limit: false };
// A window's reset is one fixed time: a note the person closed stays closed until it passes.
const RESETS = { weekly: inMs(90 * H), codexFive: inMs(2 * H), codexWeekly: inMs(120 * H), agyFive: inMs(4.4 * H), agyWeekly: inMs(31 * H) };
let scene = 'limit';
function accounts() {
	const heldOn = (agent) => [...threads.values()].filter((t) => t.hold?.agent === agent);
	const counts = (agent) => ({ held: heldOn(agent).length, waiting: heldOn(agent).filter((t) => t.hold.continues_at).length });
	// opencode and pi give no figures. Their account exists only while a thread
	// a provider refused is held, and its limit is that thread's, as the daemon does it.
	const refused = (agent) => {
		const t = heldOn(agent).find((x) => !x.hold.lifted);
		if (!t) return [];
		const { agent: a, window, model, resets_at } = t.hold;
		return [{ agent, provider: t.hold.on_model.split('/')[0], windows: [], limit: { agent: a, window, model, resets_at }, ...counts(agent) }];
	};
	const said_at = iso(3 * 60_000);
	const weekly = { window: 'weekly', used_percent: 41, resets_at: RESETS.weekly };
	// One model's own limit, counted apart from the plan's.
	const quill = { window: 'model', model: 'Quill', used_percent: 57, resets_at: RESETS.weekly };
	const codex = { agent: 'codex', windows: [{ window: 'five_hour', used_percent: scene === 'plenty' ? 12 : 92, resets_at: RESETS.codexFive }, { window: 'weekly', used_percent: 38, resets_at: RESETS.codexWeekly }], said_at: iso(9 * 60_000), ...counts('codex') };
	// Antigravity reads both of its sets each time: its own models, and the outside ones, here untouched.
	const agy = [
		{ agent: 'agy', provider: 'claude_gpt', windows: [{ window: 'five_hour', used_percent: 0 }, { window: 'weekly', used_percent: 0 }], said_at, held: 0, waiting: 0 },
		{ agent: 'agy', provider: 'gemini', windows: [{ window: 'weekly', used_percent: scene === 'near' ? 94 : 58, resets_at: RESETS.agyWeekly }, { window: 'five_hour', used_percent: 7, resets_at: RESETS.agyFive }], said_at, held: 0, waiting: 0 }
	];
	if (scene === 'paying') {
		return [...agy, { agent: 'claude', windows: [{ window: 'five_hour', used_percent: 104, resets_at: FIVE.resets_at }, weekly, quill], extra: true, said_at, held: 0, waiting: 0 }, codex];
	}
	if (scene === 'near' || scene === 'plenty') {
		return [...agy, { agent: 'claude', windows: [{ window: 'five_hour', used_percent: scene === 'near' ? 86 : 22, resets_at: FIVE.resets_at }, weekly, quill], said_at, held: 0, waiting: 0 }, codex];
	}
	return [
		...agy,
		{ agent: 'claude', windows: [{ window: 'five_hour', used_percent: 100, resets_at: FIVE.resets_at }, weekly, quill], limit: FIVE, said_at, ...counts('claude') },
		// `alone`: no other agent can take a thread, so a card keeps only its menu.
		scene === 'alone' ? { ...codex, limit: { agent: 'codex', window: 'five_hour', resets_at: RESETS.codexFive } } : codex,
		...refused('opencode'),
		...refused('pi')
	];
}

function refreshLive() {
	for (const { t, sinceMs } of live) {
		if (t.status !== 'working') continue;
		const last = t.turns[t.turns.length - 1];
		for (const s of last.steps) {
			if (s.compaction?.state === 'running') s.compaction.started_at = iso(sinceMs);
		}
		t.updated_at = iso(sinceMs);
	}
}

const summaryOf = (t) => {
	const rest = { ...t };
	delete rest.turns;
	delete rest.queue;
	delete rest.pending_approvals;
	delete rest.older;
	return rest;
};

// ---------- events ----------
const clients = new Set();
function emit(type, t, payload) {
	const frame = `event: ${type}\ndata: ${JSON.stringify({ type, machine: MACHINE, thread_id: t?.id, payload })}\n\n`;
	for (const c of clients) c.write(frame);
}
function emitThread(t, changedTurn) {
	emit('thread.updated', t, {
		...summaryOf(t),
		patch: { turn: changedTurn, queue: t.queue, pending_approvals: t.pending_approvals }
	});
}

// ---------- a manual compaction you start ----------
const timers = new Map();
function finish(t, state, patch = {}) {
	clearTimeout(timers.get(t.id));
	timers.delete(t.id);
	const last = t.turns[t.turns.length - 1];
	const s = last.steps.find((x) => x.compaction?.state === 'running');
	if (!s) return;
	const took = Date.now() - Date.parse(s.compaction.started_at);
	s.compaction = { ...s.compaction, state, duration_ms: took, ...patch };
	s.status = state === 'done' ? 'ok' : 'error';
	last.streaming = false;
	last.duration_ms = took;
	t.status = 'idle';
	t.bucket = 'ready';
	t.status_line = '';
	// The real daemon sends the queue on after a compaction ends, stopped or not.
	t.queue = [];
	if (state === 'done') t.context_tokens = s.compaction.after_tokens;
	t.updated_at = iso();
	emitThread(t, last);
}
function startCompaction(t, focus) {
	const tn = manualTurn({ state: 'running', started_at: iso(), focus: focus || undefined, before_tokens: t.context_tokens });
	tn.index = t.turns.length;
	tn.created_at = iso();
	t.turns.push(tn);
	t.turn_count = t.turns.length;
	t.status = 'working';
	t.bucket = 'active';
	t.status_line = 'Compacting context';
	t.updated_at = iso();
	// "fail" in the focus plays a failure; anything else ends well after 12 seconds.
	timers.set(
		t.id,
		setTimeout(() => {
			if (/fail/i.test(focus || '')) {
				finish(t, 'failed', { error: 'Claude reached its usage limit before it finished the summary.' });
			} else {
				finish(t, 'done', { after_tokens: 30_400, summary: SUMMARY });
			}
		}, 12_000)
	);
	emitThread(t, tn);
}

// ---------- http ----------
function send(res, status, body) {
	res.writeHead(status, { 'Content-Type': 'application/json' });
	res.end(JSON.stringify(body));
}
async function body(req) {
	let raw = '';
	for await (const chunk of req) raw += chunk;
	try {
		return JSON.parse(raw || '{}');
	} catch {
		return {};
	}
}
const machine = () => ({
	slug: MACHINE,
	name: MACHINE,
	state: 'running',
	size: 'owned',
	is_local: true,
	memory_mb: 8192,
	memory_used_mb: 2100,
	disk_gb: 40,
	disk_used_gb: 12,
	keep_awake: false,
	default_repo: REPO,
	active_ports: 0,
	pending_approvals: 0,
	active_threads: [...threads.values()].filter((t) => t.status === 'working').length
});
// Model lists the size and shape of real ones (15 to about 420 a tab, effort
// variants, several providers): a one-model list hid a picker that ran off the
// screen. Every name is invented.
const EFFORTS = ['low', 'medium', 'high', 'max'];
const withEffort = (m, section = 'main') => ({ ...m, section, effort_levels: EFFORTS, default_effort: 'high', supports_images: true });
const CLAUDE_MODELS = [
	...[['claude-opus-5', 'Opus 5'], ['claude-opus-4-9', 'Opus 4.9'], ['claude-quill-5', 'Quill 5'], ['claude-sonnet-5', 'Sonnet 5'], ['claude-sonnet-4-5', 'Sonnet 4.5'], ['claude-haiku-5', 'Haiku 5']].map(([id, label]) => withEffort({ id, label, provider: 'anthropic' })),
	...[['claude-quill-4-9', 'Quill 4.9'], ['claude-haiku-4-5', 'Haiku 4.5'], ['claude-sonnet-4-4', 'Sonnet 4.4'], ['claude-opus-4-8', 'Opus 4.8'], ['claude-quill-4-8', 'Quill 4.8'], ['claude-opus-4-7', 'Opus 4.7'], ['claude-opus-4-6', 'Opus 4.6'], ['claude-opus-4-5', 'Opus 4.5']].map(([id, label]) => withEffort({ id, label, provider: 'anthropic' }, 'overflow')),
	withEffort({ id: 'claude-sonnet-4-3', label: 'Sonnet 4.3', provider: 'anthropic' }, 'deprecated')
];
const CODEX_MODELS = ['gpt-5', 'gpt-5-vega', 'gpt-4.9-tera', 'gpt-4.9-vega', 'gpt-4.8-lyra', 'gpt-4.8-vega', 'gpt-4.8-mini', 'gpt-4.7-vega', 'gpt-4.7-tera', 'gpt-4.7-mini', 'gpt-4.6'].map((id) => ({
	id,
	label: id.replace('gpt', 'GPT').replace(/-([a-z])/g, (_, c) => `-${c.toUpperCase()}`),
	provider: 'openai',
	section: 'main',
	effort_levels: ['low', 'medium', 'high'],
	default_effort: 'medium',
	supports_images: true
}));
// Antigravity lists an id per effort, and counts its own models apart from the outside ones.
const tiers = (base, label, provider, levels) => levels.map((l) => ({ id: `${base}-${l}`, label: `${label} (${l === 'xhigh' ? 'XHigh' : l[0].toUpperCase() + l.slice(1)})`, provider, section: 'main' }));
const AGY_MODELS = [
	{ id: 'gemini-pro-conductor-onyx', label: 'Conductor (Onyx)', provider: 'google', section: 'main' },
	{ id: 'gemini-pro-conductor', label: 'Conductor (Slate)', provider: 'google', section: 'main' },
	...tiers('gemini-4-onyx', 'Gemini Onyx', 'google', ['high', 'xhigh', 'medium', 'low']),
	...tiers('gemini-4-slate', 'Gemini Slate', 'google', ['medium', 'high', 'low']),
	...tiers('gemini-flint', 'Gemini Flint', 'google', ['high', 'xhigh', 'medium', 'low']),
	...tiers('gemini-4-chalk', 'Gemini Chalk', 'google', ['high', 'xhigh', 'medium', 'low']),
	...tiers('claude-opus-4-9', 'Claude Opus 4.9', 'anthropic', ['low', 'medium', 'high']),
	...tiers('claude-sonnet-4-5', 'Claude Sonnet 4.5', 'anthropic', ['low', 'medium', 'high'])
];
// opencode and pi name a model "provider/model", hundreds of them through a router.
const MAKERS = ['~anthropic', 'aurora', 'basalt', 'cinder', 'deepfield', 'ember', 'fathom', 'glacier', 'harbor', 'ion', 'juniper', 'kestrel', 'lumen', 'meridian', 'nimbus', 'orchid', 'pinecone', 'quartz'];
const SIZES = ['nano', 'mini', 'flash', 'base', 'pro', 'max', 'coder', 'vision', 'instruct', 'reasoner', 'preview-04-2026', 'thinking-preview'];
const routed = (n) => Array.from({ length: n }, (_, i) => `${MAKERS[i % MAKERS.length]}/${MAKERS[i % MAKERS.length].replace('~', '')}-${1 + (Math.floor(i / MAKERS.length) % 4)}-${SIZES[Math.floor(i / MAKERS.length) % SIZES.length]}${i >= MAKERS.length * SIZES.length ? ':free' : ''}`);
const provided = (provider, names) => names.map((name) => ({ id: `${provider}/${name}`, label: name, provider }));
const OPENCODE_MODELS = [
	...provided('deepfield', ['deepfield-flash', 'deepfield-v4-pro']),
	...provided('anthropic', ['claude-sonnet-4-5', 'claude-opus-5', 'claude-opus-5-20261101-extended-thinking-preview']),
	...provided('google', Array.from({ length: 20 }, (_, i) => `gemini-${3 + (i % 2)}-${SIZES[i % SIZES.length]}${i >= SIZES.length ? '-exp' : ''}`)),
	...provided('openai', Array.from({ length: 22 }, (_, i) => `gpt-4.${9 - (i % 4)}-${SIZES[i % SIZES.length]}${i >= SIZES.length ? '-latest' : ''}`)),
	...provided('opencode', ['auto', 'big-pickle', 'small-pickle', 'grok-free', 'nova-free', 'tide', 'tide-mini', 'kelp', 'kelp-coder', 'reef']),
	...provided('openrouter', routed(352))
];
const PI_MODELS = [...provided('deepfield', ['deepfield-flash', 'deepfield-v4-pro']), ...provided('openrouter', ['pi-default', ...routed(420)])];
const AGENTS = [
	{ kind: 'claude', label: 'Claude Code', installed: true, default_model: 'claude-opus-5', models: CLAUDE_MODELS },
	{ kind: 'codex', label: 'Codex', installed: true, default_model: 'gpt-5', models: CODEX_MODELS },
	{ kind: 'agy', label: 'Antigravity', installed: true, default_model: 'gemini-4-onyx-high', models: AGY_MODELS },
	{ kind: 'opencode', label: 'opencode', installed: true, default_model: 'deepfield/deepfield-flash', models: OPENCODE_MODELS },
	{ kind: 'pi', label: 'pi', installed: true, default_model: 'deepfield/deepfield-flash', models: PI_MODELS }
];

http
	.createServer(async (req, res) => {
		const url = new URL(req.url || '/', 'http://x');
		const p = url.pathname.replace(/^\/api\/v1/, '');
		const m = req.method || 'GET';

		if (p === '/events/stream') {
			res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' });
			res.write(': connected\n\n');
			clients.add(res);
			const beat = setInterval(() => res.write(': beat\n\n'), 15_000);
			req.on('close', () => {
				clearInterval(beat);
				clients.delete(res);
			});
			return;
		}
		if (p === '/health') return send(res, 200, { ok: true, mode: 'local', local_machine: MACHINE, preview_origin: '' });
		if (p === '/fleet') return send(res, 200, { machines: [machine()], needs_you_count: 0, active_count: 2, pending_approvals: [] });
		if (p === '/refresh') return send(res, 200, { ok: true });
		if (p === '/threads' || p === `/machines/${MACHINE}/threads`) {
			if (m === 'GET') {
				refreshLive();
				return send(res, 200, { threads: [...threads.values()].map(summaryOf) });
			}
			return send(res, 409, { error: { code: 'preview', message: 'This preview holds fixed threads.' } });
		}

		const tm = p.match(/^\/machines\/[^/]+\/threads\/([^/]+)(?:\/(.*))?$/);
		if (tm) {
			const t = threads.get(decodeURIComponent(tm[1]));
			if (!t) return send(res, 404, { error: { code: 'not_found', message: 'No such thread.' } });
			const sub = tm[2] || '';
			if (!sub && m === 'GET') {
				refreshLive();
				return send(res, 200, { thread: t });
			}
			if (sub === 'compact' && m === 'POST') {
				if (t.can_compact === false) {
					return send(res, 409, { error: { code: 'compact_unsupported', message: 'This agent has no compaction of its own.' } });
				}
				if (t.status === 'working') {
					return send(res, 409, { error: { code: 'conflict', message: 'A turn is running.' } });
				}
				const b = await body(req);
				startCompaction(t, typeof b.instructions === 'string' ? b.instructions : '');
				return send(res, 200, { thread: t });
			}
			if (sub === 'continue' && m === 'POST') {
				if (!t.hold) return send(res, 409, { error: 'No usage limit holds this thread.', code: 'not_held' });
				// The thread goes on for three seconds and ends well; the queue follows it.
				const b = await body(req);
				const agent = AGENTS.find((a) => a.kind === b.agent);
				if (b.agent && !agent) return send(res, 400, { error: { code: 'bad_request', message: 'unknown agent' } });
				if (agent) Object.assign(t, { agent: agent.kind, model: agent.default_model });
				// What the person wrote since the limit goes into this turn as its prompt.
				const since = t.queue.filter((q) => q.since_limit).map((q) => q.text).join('\n\n');
				t.queue = t.queue.filter((q) => !q.since_limit);
				const tn = turn(since, [], { system_note: 'Continued after a usage limit', streaming: true, duration_ms: undefined, created_at: iso(), agent: t.agent });
				tn.index = t.turns.length;
				t.turns.push(tn);
				Object.assign(t, { status: 'working', bucket: 'active', last_error: undefined, hold: undefined, turn_count: t.turns.length, updated_at: iso() });
				emit('usage.updated', undefined, { accounts: accounts(), now: iso() });
				setTimeout(() => {
					Object.assign(tn, { streaming: false, assistant_md: reply, blocks: [{ kind: 'text', text: reply }], duration_ms: 3000 });
					Object.assign(t, { status: 'idle', bucket: 'ready', queue: [], updated_at: iso() });
					emitThread(t, tn);
				}, 3000);
				return send(res, 200, { thread: t });
			}
			const rerun = sub.match(/^turns\/(\d+)\/rerun$/);
			if (rerun && m === 'POST') {
				// A rerun runs for three seconds and ends well; the queue follows it.
				const b = await body(req);
				const i = Number(rerun[1]);
				const tn = turn(String(b.text ?? t.turns[i]?.prompt ?? ''), [], { streaming: true, duration_ms: undefined, created_at: iso() });
				tn.index = i;
				t.turns = [...t.turns.slice(0, i), tn];
				t.hold = undefined;
				Object.assign(t, { status: 'working', bucket: 'active', status_line: '', last_error: undefined, usage: undefined, updated_at: iso() });
				setTimeout(() => {
					Object.assign(tn, { streaming: false, assistant_md: reply, blocks: [{ kind: 'text', text: reply }], duration_ms: 3000 });
					Object.assign(t, { status: 'idle', bucket: 'ready', queue: [], updated_at: iso() });
					emitThread(t, tn);
				}, 3000);
				return send(res, 200, { thread: t });
			}
			if (sub === 'cancel' && m === 'POST') {
				finish(t, 'stopped');
				if (t.status === 'working') {
					const last = t.turns[t.turns.length - 1];
					last.streaming = false;
					t.status = 'idle';
					t.bucket = 'ready';
					t.status_line = '';
				}
				return send(res, 200, { thread: t });
			}
			if (sub === 'messages' && m === 'POST') {
				const b = await body(req);
				t.queue.push({ id: id('q'), text: String(b.text || ''), created_at: iso(), since_limit: Boolean(t.hold) });
				return send(res, 200, { thread: t });
			}
			if (sub === 'checkpoints') return send(res, 200, { checkpoints: [] });
			if (m === 'PATCH') {
				const b = await body(req);
				if (typeof b.continue_after_limit === 'boolean') {
					if (!t.hold || (b.continue_after_limit && !t.hold.resets_at)) {
						return send(res, 409, { error: 'No usage limit with a reset time holds this thread.', code: 'not_held' });
					}
					t.hold = { ...t.hold, continues_at: b.continue_after_limit ? t.hold.resets_at : undefined };
					emit('usage.updated', undefined, { accounts: accounts(), now: iso() });
				}
				return send(res, 200, { thread: summaryOf(t) });
			}
			return send(res, 200, { ok: true, thread: t });
		}

		const mm = p.match(/^\/machines\/[^/]+\/(.*)$/);
		const sub = mm ? mm[1] : p.slice(1);
		if (p === '/__scene' && m === 'POST') {
			scene = String((await body(req)).name || 'limit');
			emit('usage.updated', undefined, { accounts: accounts(), now: iso() });
			return send(res, 200, { scene });
		}
		if (sub === 'usage') return send(res, 200, { accounts: accounts(), now: iso() });
		if (sub === 'usage/refresh' && m === 'POST') {
			// The real read takes up to 15 seconds; long enough here to see it.
			await new Promise((r) => setTimeout(r, 1200));
			return send(res, 200, { accounts: accounts().map((a) => (a.windows.length ? { ...a, said_at: iso() } : a)), now: iso() });
		}
		if (sub === 'governance') return send(res, 200, { machine: MACHINE, connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [], notify_when_away: false });
		if (sub === 'agents') return send(res, 200, { agents: AGENTS });
		if (sub === 'agent-logins') {
			// Claude and Codex are logged in; the others take a key and say nothing.
			return send(res, 200, { agents: AGENTS.map((a) => ({ agent: a.kind, label: a.label, installed: true, flow: 'paste_code', login: a.kind === 'claude' || a.kind === 'codex' ? 'logged_in' : 'unknown', attempt: null })) });
		}
		if (sub.startsWith('git')) return send(res, 200, { repo_path: REPO, active_worktree: REPO, branch: 'main', files: [], worktrees: [{ path: REPO, name: 'app', branch: 'main', is_primary: true, dirty_count: 0 }], branches: [], ahead: 0, behind: 0 });
		if (sub === 'ports') return send(res, 200, { ports: [] });
		if (sub === 'terminals') return send(res, 200, { windows: [] });
		if (sub === 'commands') return send(res, 200, { commands: [] });
		if (sub === 'mcps') return send(res, 200, { servers: [] });
		if (sub === 'preferences') {
			if (m !== 'GET') Object.assign(prefs, await body(req));
			return send(res, 200, prefs);
		}
		if (sub === 'relay') return send(res, 200, { peers: [], messages: [] });
		if (m === 'GET') return send(res, 200, {});
		return send(res, 200, { ok: true });
	})
	.listen(PORT, '127.0.0.1', () => console.log(`compaction preview daemon on 127.0.0.1:${PORT}`));
