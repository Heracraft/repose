// A stand-in repose-workspace for Goals (docs/interfaces/workspace-goals.md,
// DECISIONS I-2650) in the real Workspace UI. It answers every route and sends
// every event of that contract from memory, on one made-up project, and plays
// what a lead and its workers would do when you start, pause, resume or answer.
// Nothing here runs an agent.
//
//   node daemon.mjs [port]     default 5795; ./preview starts the whole thing
//
// Stand-in routes, outside the contract:
//   POST /api/v1/__chapter {n}   n is 1 to 10, "all" (every state at once,
//                                what the daemon starts in) or "heavy" (one
//                                goal of 4000 characters, 20 steps and 14
//                                workers). Answers
//                                {chapter, url, frame, storage}: the app path
//                                to open and the localStorage keys to write
//                                first, since groups live in the browser.
//   GET  /api/v1/__journey       the chapters and the one that is current
//
// Each browser has its own story: the strip sets a cookie, goals_story, and
// this file keeps one world per id (24 at most, the least used goes first).
// A request with no cookie, or ?story=ID, uses the world named "shared".
// __journey also lists `misses`: goal routes that found no goal.
import http from 'node:http';

const PORT = Number(process.argv[2] || process.env.PORT || 5795);
const MACHINE = 'tally';
const REPO = '/home/dev/tally';
const MIN = 60_000;
const H = 60 * MIN;
const D = 24 * H;

// ---------- state ----------
// S is the whole world. A chapter change throws it away and builds another.
// One world per story id (the strip gives each browser its own, in a cookie),
// so a second viewer or a test drive never moves somebody else's chapter.
// Requests without one share the world named "shared".
let S;
const worlds = new Map();
const MAX_WORLDS = 24;
let seq = 0;
const id = (p) => `${p}-${(seq += 1).toString(36).padStart(4, '0')}`;
/** Story time: a build sets `ago` to write the past; live play leaves it at 0. */
const ts = (extra = 0) => new Date(Date.now() - S.ago - extra).toISOString();
const inMs = (ms) => new Date(Date.now() + ms).toISOString();
const T = (tid) => S.threads.get(tid);

/** Runs now while a world is being built, after `ms` while it is live. */
function later(ms, fn) {
	if (!S.live) return fn();
	const world = S;
	const timer = setTimeout(() => {
		world.timers.delete(timer);
		if (worlds.get(world.sid) !== world) return;
		S = world;
		fn();
	}, ms);
	world.timers.add(timer);
}

function fresh() {
	for (const t of S.timers) clearTimeout(t);
	S = {
		sid: S.sid,
		seenAt: Date.now(),
		misses: S.misses ?? [],
		threads: new Map(),
		goals: new Map(),
		scripts: new Map(),
		approvals: new Map(),
		groups: [],
		usage: {
			claude: { five: 46, weekly: 41, fiveIn: 3.2 * H, weekIn: 90 * H },
			codex: { five: 38, weekly: 22, fiveIn: 2 * H, weekIn: 120 * H }
		},
		prefs: { notify_when_away: false, notify_channels_configured: false, wait_at_limit: false, usage_reserve: 0 },
		timers: new Set(),
		unseen: new Set(),
		live: false,
		ago: 0,
		chapter: 'all',
		armed: null,
		open: ''
	};
	worlds.set(S.sid, S);
}
/** The world a request belongs to; a story id seen for the first time starts on every state. */
function worldOf(req, url) {
	const m = /(?:^|;\s*)goals_story=([a-z0-9]{6,32})/.exec(req.headers.cookie || '');
	const q = url.searchParams.get('story');
	const sid = (q && /^[a-z0-9]{6,32}$/.test(q) ? q : m?.[1]) || 'shared';
	const have = worlds.get(sid);
	if (have) {
		have.seenAt = Date.now();
		return have;
	}
	if (worlds.size >= MAX_WORLDS) {
		const [oldest] = [...worlds.values()].filter((w) => w.sid !== 'shared').sort((a, b) => a.seenAt - b.seenAt);
		if (oldest) {
			for (const t of oldest.timers) clearTimeout(t);
			worlds.delete(oldest.sid);
		}
	}
	S = { sid, timers: new Set() };
	enter('all');
	return S;
}

// ---------- events ----------
const clients = new Set();
/** Keys that start with `_` are this file's own notes on a thread or goal and never leave it. */
const json = (body) => JSON.stringify(body, (k, v) => (k.startsWith('_') ? undefined : v));
function emit(type, payload, threadId) {
	if (!S.live) return;
	const frame = `event: ${type}\ndata: ${json({ type, machine: MACHINE, thread_id: threadId, payload })}\n\n`;
	for (const c of clients) if (c.sid === S.sid) c.res.write(frame);
}
const summaryOf = (t) => {
	const rest = { ...t };
	delete rest.turns;
	delete rest.queue;
	delete rest.pending_approvals;
	return rest;
};
function emitThread(t, changedTurn) {
	t.updated_at = ts();
	t.turn_count = t.turns.length;
	emit(
		'thread.updated',
		{ ...summaryOf(t), patch: { turn: changedTurn ?? t.turns[t.turns.length - 1], queue: t.queue, pending_approvals: t.pending_approvals } },
		t.id
	);
}
function emitGoal(g) {
	g.revision += 1;
	g.updated_at = ts();
	emit('goal.updated', g, g.lead_thread_id);
}
const pendingApprovals = () => [...S.approvals.values()].filter((a) => a.status === 'pending');
function emitFleet() {
	emit('fleet.updated', fleet());
	emit('governance.updated', governance());
}

// ---------- threads and turns ----------
function step(kind, label, extra = {}) {
	return { id: id('st'), kind, label, status: 'ok', duration_ms: 420, ...extra };
}
const read = (path) => step('read', `Read ${path}`, { file_path: path });
const edit = (path) => step('edit', `Edit ${path}`, { file_path: path });
const bash = (command, output = '', extra = {}) => step('bash', command, { command, output, exit_code: 0, duration_ms: 2100, ...extra });

function turn(prompt, parts = [], extra = {}) {
	const tn = {
		id: id('turn'),
		index: 0,
		prompt,
		created_at: ts(),
		duration_ms: 64_000,
		steps: [],
		blocks: [],
		assistant_md: '',
		streaming: false,
		edited_files: [],
		context_tokens: 0,
		output_tokens: 0,
		...extra
	};
	for (const p of parts) add(tn, p);
	return tn;
}
function add(tn, part) {
	if (typeof part === 'string') {
		tn.blocks.push({ kind: 'text', text: part });
		tn.assistant_md += (tn.assistant_md ? '\n\n' : '') + part;
	} else {
		tn.steps.push(part);
		tn.blocks.push({ kind: 'step', step_id: part.id });
		if (part.kind === 'edit' && part.file_path) tn.edited_files.push(part.file_path);
	}
}

function thread(tid, title, fields = {}, turns = []) {
	const t = {
		id: tid,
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
		context_tokens: 48_000,
		context_window: 1_000_000,
		auto_compact_at: 835_000,
		can_compact: true,
		compact_focus: true,
		output_tokens: 3_200,
		created_at: ts(),
		updated_at: ts(),
		queue: [],
		pending_approvals: [],
		...fields,
		turns: []
	};
	S.threads.set(tid, t);
	for (const tn of turns) pushTurn(t, tn);
	return t;
}
function pushTurn(t, tn) {
	tn.index = t.turns.length;
	t.turns.push(tn);
	t.turn_count = t.turns.length;
	return tn;
}
const lastTurn = (t) => t.turns[t.turns.length - 1];
function setWorking(t, line = '') {
	Object.assign(t, { status: 'working', bucket: 'active', status_line: line });
}
function setIdle(t) {
	Object.assign(t, { status: 'idle', bucket: 'ready', status_line: '' });
	t._asked = false;
	// What the person queued while the turn ran goes next: their message always runs.
	if (S.live && t.queue.some((q) => !q.peer_origin)) {
		later(150, () => {
			const i = t.queue.findIndex((q) => !q.peer_origin);
			if (t.status === 'working' || i < 0) return;
			const [mine] = t.queue.splice(i, 1);
			personSays(t, mine.text);
		});
	}
	const tn = lastTurn(t);
	if (tn?.streaming) {
		tn.streaming = false;
		tn.duration_ms = Math.max(1000, Date.now() - S.ago - Date.parse(tn.created_at));
	}
}
function openTurn(t, prompt, extra = {}, line = '') {
	const tn = pushTurn(t, turn(prompt, [], { streaming: true, duration_ms: undefined, ...extra }));
	setWorking(t, line);
	return tn;
}

// ---------- the project's other work ----------
// Enough threads that the rail looks like somebody's week. `state`: idle,
// working, unread (finished since you looked) or settled.
const LOOSE = [
	{ id: 't-export', group: 'bugs', title: 'CSV export times out over 10k rows', age: 2 * D, state: 'idle', pr: 398, ask: 'The CSV export on /invoices times out for our largest account, about 14,000 rows. Find out why and fix it.', file: 'internal/export/csv.go', cmd: 'go test ./internal/export/...', out: 'ok  \ttally/internal/export\t2.1s', reply: 'The export loaded every row into memory before it wrote the first byte. It streams in batches of 500 now. 14,000 rows take 3 seconds on a copy of that account.', diff: [48, 31] },
	{ id: 't-tax', group: 'bugs', title: 'Tax rounds wrong on three line items', age: 26 * H, state: 'working', ask: 'An invoice with three line items at 19% tax is one cent off against the total. Reproduce it with a test, then fix the rounding.', file: 'internal/billing/tax.go', cmd: 'go test ./internal/billing/ -run TestTaxRounding', out: '--- FAIL: TestTaxRounding/three_lines (0.00s)\n    tax_test.go:41: total 357.01, want 357.00', line: 'Reading how totals are summed' },
	{ id: 't-safari', group: 'bugs', title: 'Login loop on Safari 18', age: 3 * D, state: 'settled', ask: 'Two customers report that login sends them back to the login page on Safari 18. Find the cause.', file: 'internal/auth/cookie.go', cmd: 'go test ./internal/auth/...', out: 'ok  \ttally/internal/auth\t0.9s', reply: 'The session cookie was set with `SameSite=None` and no `Secure` on the staging domain, and Safari 18 drops it. The cookie is `Lax` now and the loop is gone.' },
	{ id: 't-pdf', group: 'bugs', title: 'PDF footer overlaps the totals', age: 4 * D, state: 'idle', ask: 'On invoices with more than 22 lines the footer prints over the totals box in the PDF. Fix the page break.', file: 'internal/pdf/layout.go', cmd: 'go test ./internal/pdf/...', out: 'ok  \ttally/internal/pdf\t3.4s', reply: 'The totals box now moves to a new page when fewer than 60 points are left. I checked invoices of 22, 23 and 60 lines.', diff: [22, 9] },
	{ id: 't-invite', group: 'onboarding', title: 'Invite teammates by email', age: 5 * D, state: 'idle', pr: 391, ask: 'Add a way for an account owner to invite a teammate by email. The link expires after 7 days.', file: 'internal/team/invite.go', cmd: 'go test ./internal/team/...', out: 'ok  \ttally/internal/team\t1.1s', reply: 'Owners can invite from Settings, Team. The link holds a signed token that expires after 7 days, and a used token cannot be used again.', diff: [214, 12] },
	{ id: 't-empty', group: 'onboarding', title: 'Empty state for the first invoice', age: 6 * D, state: 'unread', ask: 'A new account sees a blank table on /invoices. Give it an empty state with one button that creates the first invoice.', file: 'web/src/routes/invoices/+page.svelte', cmd: 'pnpm test:unit invoices', out: ' Test Files  3 passed (3)', reply: 'A new account now sees one line and a "New invoice" button. The table header only appears once there is a row.', diff: [37, 4] },
	{ id: 't-welcome', group: 'onboarding', title: 'Welcome email copy', age: 8 * D, state: 'settled', ask: 'Rewrite the welcome email. Three sentences, no marketing voice, one link to create an invoice.', file: 'web/emails/welcome.html', cmd: 'pnpm test:unit emails', out: ' Test Files  1 passed (1)', reply: 'Three sentences and one link. The subject line is "Your Tally account is ready".' },
	{ id: 't-importer', title: 'Flaky importer test', age: 20 * H, state: 'idle', ask: 'TestImportConcurrent fails about one run in ten on CI. Find the race.', file: 'internal/importer/importer_test.go', cmd: 'go test ./internal/importer/ -run TestImportConcurrent -count=50', out: 'ok  \ttally/internal/importer\t18.7s', reply: 'Two goroutines shared one `bytes.Buffer`. Each has its own now. 50 runs pass, and so do 50 more with `-race`.', diff: [9, 6] },
	{ id: 't-pgx', title: 'Upgrade pgx to v6', age: 30 * H, state: 'idle', ask: 'Upgrade pgx from v5 to v6 and fix what breaks.', file: 'go.mod', cmd: 'go build ./... && go test ./internal/store/...', out: 'ok  \ttally/internal/store\t6.2s', reply: 'pgx is at v6.1. Two call sites used the removed `ConnInfo`; they use `TypeMap` now. The store tests pass.', diff: [61, 58] },
	{ id: 't-rate', title: 'Rate limiter for /export', age: 34 * H, state: 'working', ask: 'Limit /export to 5 requests a minute per account, and answer 429 with a Retry-After header.', file: 'internal/httpx/ratelimit.go', cmd: 'go test ./internal/httpx/...', out: '', line: 'Writing the limiter test' },
	{ id: 't-audit', title: 'Audit log pagination', age: 2 * D + 3 * H, state: 'idle', ask: 'The audit log loads every row. Page it, 50 a page, newest first.', file: 'internal/audit/list.go', cmd: 'go test ./internal/audit/...', out: 'ok  \ttally/internal/audit\t0.8s', reply: 'The audit log pages by a cursor on `(created_at, id)`, 50 rows a page. The old `?offset=` still answers for one release.', diff: [73, 20] },
	{ id: 't-docker', title: 'Trim the Docker image', age: 3 * D + 2 * H, state: 'settled', ask: 'Our image is 1.4 GB. Get it under 200 MB.', file: 'Dockerfile', cmd: 'docker build -t tally . && docker images tally', out: 'tally   latest   3f2a9c1d7b0e   8 seconds ago   142MB', reply: 'The image is 142 MB: a distroless base, and the build stage no longer ships.' },
	{ id: 't-deps', title: 'Nightly dependency bumps', age: 9 * H, state: 'unread', ask: 'Bump every dependency that has a patch release, run the suite, and open one PR.', file: 'go.mod', cmd: 'go test ./...', out: 'ok  \ttally/...\t41.3s', reply: 'Eleven Go modules and four npm packages moved one patch version. The suite passes and PR #409 is open.', pr: 409, diff: [30, 30] },
	{ id: 't-slow', title: 'Why is the dashboard query slow?', age: 4 * D + 5 * H, state: 'idle', agent: 'codex', ask: 'The dashboard takes 4 seconds to load for accounts with many invoices. Find the slow query and tell me what you would do. Do not change anything yet.', file: 'internal/dashboard/summary.go', cmd: 'psql -f scripts/explain_summary.sql', out: ' Seq Scan on invoices  (cost=0.00..18334.00 rows=412 width=16) (actual time=0.021..3811.7 rows=388 loops=1)', reply: 'The summary query scans the whole `invoices` table because it filters on `date_trunc(issued_at)`. An index on `(account_id, issued_at)` and a range filter would make it an index scan. I changed nothing.' },
	{ id: 't-readme', title: 'README: how to run the app locally', age: 7 * D, state: 'settled', ask: 'The README still says to use docker-compose v1. Bring the local setup section up to date.', file: 'README.md', cmd: 'make dev', out: 'api  listening on :8080\nweb  listening on :5173', reply: 'The setup section is five commands now and I ran each one on a clean checkout.' }
];
const GROUPS = [
	{ id: 'grp-bugs', name: 'Bugs' },
	{ id: 'grp-onboarding', name: 'Onboarding' }
];
const AGENT_MODEL = { claude: 'claude-opus-5', codex: 'gpt-5' };

function buildLoose() {
	for (const l of LOOSE) {
		S.ago = l.age;
		const agent = l.agent || 'claude';
		const t = thread(l.id, l.title, {
			agent,
			model: AGENT_MODEL[agent],
			settled: l.state === 'settled',
			bucket: l.state === 'settled' ? 'settled' : 'ready',
			diff_additions: l.diff?.[0] ?? 0,
			diff_deletions: l.diff?.[1] ?? 0,
			...(l.pr ? { pr_number: l.pr, pr_url: `https://github.com/tally-app/tally/pull/${l.pr}`, pr_state: 'open' } : {})
		});
		if (l.state === 'working') {
			S.ago = 3 * MIN;
			const tn = openTurn(t, l.ask, {}, l.line);
			add(tn, read(l.file));
			add(tn, bash(l.cmd, l.out, l.out.includes('FAIL') ? { exit_code: 1 } : {}));
		} else {
			pushTurn(t, turn(l.ask, [read(l.file), edit(l.file), bash(l.cmd, l.out), l.reply]));
			S.ago = Math.max(0, l.age - 20 * MIN);
		}
		t.updated_at = ts();
		if (l.state === 'unread') S.unseen.add(t.id);
	}
	S.ago = 0;
	S.groups = GROUPS.map((g) => ({ ...g, threadIds: LOOSE.filter((l) => l.group === g.id.slice(4)).map((l) => l.id) }));
}

// ---------- scripts: what a lead and its workers say ----------
// A script is the words of one goal. The play (who starts when, what a pause
// holds) is the same for every goal and lives below.
const PAY = {
	text: 'Customers can pay an invoice by card from the invoice page. Use Stripe Checkout, mark the invoice paid from the webhook, and email a receipt. Keep it behind the payments flag, with tests.',
	name: 'Pay invoices by card',
	branch: 'pay-by-card',
	opening: 'I will read how invoices and the payments flag work before I split this up.',
	reads: ['internal/billing/invoice.go', 'internal/flags/flags.go', 'web/src/routes/invoices/[id]/+page.svelte'],
	planned: 'Seven steps. The table and the Checkout endpoint do not depend on each other, so two workers start on them now. The webhook and the button follow when those land.',
	steps: [
		{ title: 'Payments table and migration', lead: 'The migration applies on an empty database and rolls back clean.', brief: 'Add a `payments` table (invoice, amount in cents, Stripe session id, status) with a migration, and register the migration.', files: ['migrations/0031_payments.sql', 'internal/billing/payment.go'], cmd: 'go test ./internal/billing/...', out: 'ok  \ttally/internal/billing\t1.4s', said: 'The `payments` table is in `0031_payments.sql` and registered. It points at the invoice and stores the amount in cents.', got: 'Each card payment is stored with its invoice, amount and status.', proof: '4c1e9a7', line: 'Writing the migration' },
		{ title: 'Checkout session endpoint', lead: 'I called the endpoint with the flag off and got the 404, then with it on and got a Checkout URL.', brief: 'Add `POST /invoices/{id}/checkout`. It creates a Stripe Checkout session for the balance due and answers its URL. Refuse when the payments flag is off.', files: ['internal/billing/checkout.go', 'internal/billing/checkout_test.go'], cmd: 'go test ./internal/billing/ -run TestCheckout', out: 'ok  \ttally/internal/billing\t0.8s', said: '`POST /invoices/{id}/checkout` creates the session and answers its URL. It answers 404 while the payments flag is off.', got: 'The app opens Stripe\'s payment page for what the invoice still owes.', proof: '9be2f30', line: 'Testing the endpoint' },
		{ title: 'Webhook marks the invoice paid', lead: 'I sent the handler one event twice: one payment row, one paid invoice.', brief: 'Handle `checkout.session.completed`: check the signature, record the payment, mark the invoice paid. A repeated event must change nothing.', files: ['internal/billing/webhook.go', 'internal/billing/webhook_test.go'], cmd: 'go test ./internal/billing/ -run TestWebhook', out: 'ok  \ttally/internal/billing\t1.1s', said: 'The webhook checks the signature, records the payment and marks the invoice paid. A second delivery of the same event changes nothing; there is a test for it.', got: 'A card payment marks the invoice paid. If Stripe reports it twice, it counts once.', proof: '71d0c4e', line: 'Checking the signature test' },
		{ title: 'Pay button on the invoice page', lead: 'The button shows on an unpaid invoice with the flag on and nowhere else, and it follows your answer on part payments.', brief: 'Add a "Pay by card" button to the invoice page, shown only when the invoice is unpaid and the payments flag is on. It sends the customer to Checkout.', files: ['web/src/routes/invoices/[id]/+page.svelte', 'web/src/routes/invoices/[id]/pay.test.ts'], cmd: 'pnpm test:unit invoices', out: ' Test Files  4 passed (4)', said: 'An unpaid invoice shows "Pay by card" when the flag is on. The button opens Checkout for the full balance.', got: 'Unpaid invoices show Pay by card while the payments flag is on.', proof: 'e58a1b2', line: 'Building the button' },
		{ title: 'Receipt email', lead: 'The receipt renders with a real invoice, and its link opens that invoice.', brief: 'When the webhook marks an invoice paid, email the customer a receipt with the amount, the date and a link to the invoice.', files: ['web/emails/receipt.html', 'internal/mail/receipt.go'], cmd: 'go test ./internal/mail/...', out: 'ok  \ttally/internal/mail\t0.6s', said: 'The receipt goes out when the invoice is marked paid: amount, date, and a link to the invoice. The template is `web/emails/receipt.html`.', got: 'The customer gets an email with the amount, the date and a link to the invoice.', proof: 'web/emails/receipt.html', line: 'Writing the template' },
		{ title: 'End-to-end test in Stripe test mode', lead: 'The test passed three runs here as well.', brief: 'Write one end-to-end test: open an unpaid invoice, pay with the 4242 test card, wait for the webhook, and check the invoice is paid and a receipt was sent.', files: ['e2e/pay_invoice.spec.ts'], cmd: 'pnpm e2e pay_invoice', out: '  1 passed (38.2s)', said: 'One test pays an invoice with the 4242 test card, waits for the webhook, and checks the invoice is paid and one receipt was sent. It passes three times in a row.', got: 'A test customer paid an invoice with a test card, three runs in a row.', proof: 'b03f6d8', line: 'Running against Stripe test mode', needsAll: true },
		{ title: 'Open the pull request', cmd: 'gh pr create --title "Pay an invoice by card" --body-file .pr-body.md', out: 'https://github.com/tally-app/tally/pull/412', got: 'All six steps are in it, on the branch pay-by-card.', proof: 'https://github.com/tally-app/tally/pull/412', line: 'Opening the pull request' }
	],
	decisions: [
		{ at: 0, what: 'Use the hosted Checkout page, not a card form of our own', why: 'The goal names Checkout, and with the hosted page no card number reaches our servers.' },
		{ at: 1, what: 'Amounts stay integer cents', why: 'The invoices table already stores cents, so nothing converts on the way in or out.' },
		{ at: 4, what: 'A webhook for an invoice that is already paid changes nothing', why: 'Stripe can deliver one event twice. The event id is stored, and a repeat is answered 200 and ignored.' },
		{ at: 5, what: 'Retry the receipt email three times, then log it and move on', why: 'A failed email must not undo a payment the customer has made.' },
		{ at: 5, what: 'The end-to-end test leaves refunds out', why: 'Refunds are not in the goal. The test covers pay, webhook and receipt.' }
	],
	ask: {
		step: 3,
		header: 'Part payments',
		question: 'Customers who pay by bank transfer can pay part of an invoice today. Should the card page let them pay part as well?',
		options: [
			{ value: 'full', label: 'Full balance only', description: 'One button, no amount field. Checkout takes a fixed amount.', recommended: true },
			{ value: 'part', label: 'Let them type an amount', description: 'Needs an amount field, a minimum, and a second webhook case.' }
		],
		answered: { full: 'The button charges the full balance, with no amount field.', part: 'I added an amount field with a minimum of 1.00 and the balance as the most.' },
		dismissed: 'You dismissed the question, so I am keeping to the full balance: it needs no new field, and it is the easier one to widen later.'
	},
	progress: {
		1: 'The payments table is in. Workers are on the Checkout endpoint and the webhook.',
		2: 'The table and the Checkout endpoint are in. Workers are on the webhook and the pay button.',
		3: 'Three of seven are done. Workers are on the webhook and the receipt email.',
		4: 'Four of seven are done. The receipt email is the last piece before the end-to-end test.',
		5: 'Five of seven are done. The end-to-end test is running against Stripe test mode.'
	},
	nows: {
		started: 'Two workers started: the payments table and the Checkout endpoint.',
		last: 'Six steps are done. I am opening the pull request.',
		finished: 'All seven steps are done. Pull request #412 is open and its checks pass.'
	},
	// The dev server a worker started for step 4 still runs, and the lead says which page to look at.
	links: { 3: [{ label: 'Invoice page', url: 'http://localhost:5173/invoices/1042' }] },
	tested: 'One payment from the button to the receipt, in Stripe test mode, three runs. Each step has tests of its own, and they pass.',
	left_out: 'Refunds and saved cards. The payments flag is off: customers see the button when you turn it on.',
	closing: 'The pull request is open: https://github.com/tally-app/tally/pull/412. Everything sits behind the payments flag, which is off.'
};

/** A script for words this file has never seen: steps any piece of software work has. */
function genericScript(text) {
	const name = leadName(text);
	const s = (title, brief, file, said, proof, line, got = said) => ({ title, brief, files: [file], cmd: 'make test', out: 'ok', said, got, proof, line });
	return {
		text,
		name,
		branch: slug(name),
		opening: 'I will read the code this touches before I split it up.',
		reads: ['README.md', 'docs/architecture.md'],
		planned: 'Seven steps. The first two do not depend on each other, so two workers start on them now.',
		steps: [
			s('Map the code this touches', 'List the files and tests this goal touches, in `docs/notes/map.md`.', 'docs/notes/map.md', 'The map is in `docs/notes/map.md`: nine files and four test files.', 'docs/notes/map.md', 'Reading the code', 'The goal touches nine files and four test files.'),
			s('Write the tests that fail today', 'Write tests that describe the goal and fail on main today.', 'internal/app/goal_test.go', 'Six tests describe the goal. All six fail on main, as they should.', '2a7f1c3', 'Writing tests'),
			s('Build the server side', 'Make the server-side tests pass.', 'internal/app/goal.go', 'The server-side tests pass.', '8d4e0b6', 'Building'),
			s('Build what the person sees', 'Build the screen for it and make its tests pass.', 'web/src/routes/+page.svelte', 'The screen is in and its tests pass.', 'c91a5e2', 'Building the screen'),
			s('Handle what can go wrong', 'Cover the failure cases: bad input, a timeout, a repeat.', 'internal/app/goal_errors.go', 'Bad input, a timeout and a repeated request each have a test and a plain message.', '5f60d17', 'Covering failures'),
			{ ...s('Run the whole suite', 'Run the whole suite and fix what this broke.', 'internal/app/goal.go', 'The whole suite passes.', 'e3b7a90', 'Running the suite'), needsAll: true },
			{ title: 'Open the pull request', cmd: 'gh pr create --fill', out: 'https://github.com/tally-app/tally/pull/413', proof: 'https://github.com/tally-app/tally/pull/413', line: 'Opening the pull request' }
		],
		decisions: [
			{ at: 0, what: 'Tests first, then the code', why: 'The goal is in your words, and a failing test is the closest thing to them that a worker can check.' },
			{ at: 1, what: 'One branch for every worker', why: 'The steps touch each other, and one branch keeps the review to one pull request.' },
			{ at: 3, what: 'The old behaviour stays until the new tests pass', why: 'Nothing a customer uses changes halfway through.' },
			{ at: 5, what: 'Three failure cases get tests, the rest get a log line', why: 'They are the three a person can cause from the screen.' }
		],
		ask: {
			step: 3,
			header: 'One choice',
			question: 'Should this go out behind a flag that is off, or be on for everyone when it merges?',
			options: [
				{ value: 'flag', label: 'Behind a flag, off', description: 'You turn it on when you have looked at it.', recommended: true },
				{ value: 'on', label: 'On when it merges', description: 'No flag to remove later.' }
			],
			answered: { flag: 'It sits behind a flag that is off.', on: 'It is on for everyone when it merges.' }
		},
		nows: {
			started: 'Two workers started: the map of the code and the failing tests.',
			last: 'Six steps are done. I am opening the pull request.',
			finished: 'All seven steps are done. Pull request #413 is open and its checks pass.'
		},
		tested: 'The six tests written first, and the whole suite.',
		left_out: 'Failures that no screen can cause have a log line and no test.',
		closing: 'The pull request is open: https://github.com/tally-app/tally/pull/413.'
	};
}

const CI = {
	text: 'Move our CI from the old self-hosted runners to the new ones. Keep the whole run under 10 minutes, and delete the old runner config when every job is green.',
	name: 'Move CI to the new runners',
	branch: 'ci-new-runners',
	opening: 'I will list the jobs first, since each one needs different things from a runner.',
	reads: ['.github/workflows/ci.yml', '.github/workflows/e2e.yml'],
	planned: 'Five steps. The job list comes first, then the jobs move two at a time.',
	steps: [
		{ title: 'List the jobs and what each needs', brief: 'Write down every CI job, its runtime today and what it needs from a runner, in `docs/ci-jobs.md`.', files: ['docs/ci-jobs.md'], cmd: 'gh run list --limit 20', out: '20 runs, 6 jobs each', said: 'Six jobs. Two need Docker, one needs Postgres 17. The list is in `docs/ci-jobs.md`.', got: 'Six jobs: two need Docker, one needs Postgres 17.', proof: 'docs/ci-jobs.md', line: 'Reading the workflows' },
		{ title: 'Move the build and unit test jobs', brief: 'Move `build` and `unit` to the new runners and check both are green.', files: ['.github/workflows/ci.yml'], cmd: 'gh run watch', out: 'build  1m52s\nunit   3m10s', said: '`build` and `unit` run on the new runners and are green: 1m52s and 3m10s.', got: 'Both jobs pass on the new runners, in 1m52s and 3m10s.', proof: '0d9a3f4', line: 'Watching the run' },
		{ title: 'Move the end-to-end job', brief: 'Move `e2e` to the new runners. It needs Docker and Postgres 17.', files: ['.github/workflows/e2e.yml'], cmd: 'gh run watch', out: 'e2e  6m41s', said: '`e2e` runs on the new runners in 6m41s.', got: 'The end-to-end job passes on the new runners in 6m41s.', proof: 'a7c21e8', line: 'Waiting for the e2e run' },
		{ title: 'Cache dependencies on the new runners', brief: 'Cache Go modules and the pnpm store so a run stays under 10 minutes.', files: ['.github/workflows/ci.yml'], cmd: 'gh run watch', out: 'total  8m05s', said: 'With both caches the whole run takes 8m05s.', got: 'The whole run takes 8m05s.', proof: '6b18d02', line: 'Measuring a warm run' },
		{ title: 'Delete the old runner config', cmd: 'gh pr create --fill', out: 'https://github.com/tally-app/tally/pull/414', proof: 'https://github.com/tally-app/tally/pull/414', line: 'Opening the pull request' }
	],
	decisions: [
		{ at: 0, what: 'Move the jobs two at a time', why: 'If a job fails on the new runners, the old ones still run the rest.' },
		{ at: 1, what: 'Keep the old runners until the last step', why: 'The goal says to delete their config when every job is green, not before.' }
	],
	progress: { 1: 'The job list is written. Workers are moving the first three jobs.', 2: 'Build and unit tests run on the new runners. The end-to-end job and the caches are next.', 3: 'Three of five are done. The caches are the last piece before the old config goes.' },
	nows: { started: 'Two workers started: the job list and the first two jobs.', last: 'Four steps are done. I am opening the pull request.', finished: 'All five steps are done. Pull request #414 is open.' },
	closing: 'The pull request is open: https://github.com/tally-app/tally/pull/414.'
};

const SEARCH = {
	text: 'Add search to the invoices list: by customer name, invoice number and amount. It has to answer in under 200 ms on our biggest account.',
	name: 'Search over invoices',
	branch: 'invoice-search',
	agent: 'codex',
	opening: 'I will look at the invoices table and its indexes first.',
	reads: ['internal/store/invoices.go', 'migrations/0018_invoices.sql'],
	planned: 'Five steps. The index comes first; the endpoint and the search box follow it.',
	steps: [
		{ title: 'Search index on invoices', brief: 'Add a trigram index over customer name and invoice number, with a migration.', files: ['migrations/0032_invoice_search.sql'], cmd: 'go test ./internal/store/...', out: 'ok  \ttally/internal/store\t5.9s', said: 'A trigram index covers customer name and invoice number. The migration is `0032_invoice_search.sql`.', got: 'The database can now look up invoices by customer name and number.', proof: 'f2e84c9', line: 'Writing the migration' },
		{ title: 'Search endpoint with paging', brief: 'Add `GET /invoices?q=`, 50 rows a page, using the new index.', files: ['internal/store/invoice_search.go', 'internal/api/invoices.go'], cmd: 'go test ./internal/api/ -run TestInvoiceSearch', out: 'ok  \ttally/internal/api\t1.3s', said: '`GET /invoices?q=` searches name, number and amount, 50 rows a page.', got: 'The app answers a search by name, number or amount, 50 rows a page.', proof: '1c5b7aa', line: 'Testing the endpoint' },
		{ title: 'Search box on the invoices list', brief: 'Add a search box above the invoices table. It searches as the person types, after 200 ms of quiet.', files: ['web/src/routes/invoices/+page.svelte'], cmd: 'pnpm test:unit invoices', out: ' Test Files  5 passed (5)', said: 'The search box is above the table and searches 200 ms after the last key.', got: 'The invoices list has a search box that answers as you type.', proof: '94d0e3b', line: 'Building the search box' },
		{ title: 'Measure on the biggest account', brief: 'Time the search on a copy of the biggest account and report the slowest of 20 queries.', files: ['scripts/bench_search.sh'], cmd: 'scripts/bench_search.sh', out: 'slowest of 20: 141 ms', said: 'The slowest of 20 searches on the biggest account took 141 ms.', proof: 'scripts/bench_search.sh', line: 'Timing searches', blocked: 'Needs a copy of production data on this machine.' },
		{ title: 'Open the pull request', cmd: 'gh pr create --fill', out: 'https://github.com/tally-app/tally/pull/415', proof: 'https://github.com/tally-app/tally/pull/415', line: 'Opening the pull request' }
	],
	decisions: [{ at: 0, what: 'A trigram index, not a search service', why: 'Postgres already holds the data, and 14,000 invoices is small for an index.' }],
	approve: { step: 1, tool: 'Bash', command: 'psql "$DATABASE_URL" -f migrations/0032_invoice_search.sql', reason: 'Codex wants to run the new migration on the dev database.' },
	progress: { 1: 'The index is in. Workers are on the endpoint and the search box.', 2: 'The index and the endpoint are in. The search box is next.', 3: 'Three of five are done. Timing it on the biggest account is what is left.' },
	nows: { started: 'Two workers started: the index and the endpoint.', last: 'Four steps are done. I am opening the pull request.', finished: 'All five steps are done. Pull request #415 is open.' },
	closing: 'The pull request is open: https://github.com/tally-app/tally/pull/415.'
};

const DARK = {
	text: 'Give the customer portal a dark mode that follows the system setting. Check every page for contrast.',
	name: 'Dark mode for the portal',
	branch: 'portal-dark',
	opening: 'I will look at how the portal sets its colours today.',
	reads: ['web/src/portal/theme.css'],
	planned: 'Three steps. The tokens come first.',
	steps: [
		{ title: 'Colour tokens for both themes', brief: 'Move every portal colour into tokens, with a dark set.', files: ['web/src/portal/theme.css'], cmd: 'pnpm test:unit portal', out: ' Test Files  6 passed (6)', said: 'Every portal colour is a token, and there is a dark set.', got: 'The portal has a dark set of colours beside the light one.', proof: '3a6d9f1', line: 'Moving colours' },
		{ title: 'Check contrast on every page', brief: 'Check each portal page in the dark theme against WCAG AA and fix what fails.', files: ['web/src/portal/theme.css'], cmd: 'pnpm contrast portal', out: '14 pages, 0 failures', said: 'All 14 pages pass AA in both themes. Two greys were too light and are darker now.', got: 'All 14 pages pass the contrast check in both themes. Two greys are darker now.', proof: 'bd4417c', line: 'Checking contrast' },
		{ title: 'Open the pull request', cmd: 'gh pr create --fill', out: 'https://github.com/tally-app/tally/pull/402', proof: 'https://github.com/tally-app/tally/pull/402', line: 'Opening the pull request' }
	],
	decisions: [{ at: 0, what: 'Follow the system setting, with no switch', why: 'The goal says it follows the system. A switch is a second thing to keep right.' }],
	nows: { started: 'Two workers started.', last: 'Two steps are done. I am opening the pull request.', finished: 'All three steps are done. Pull request #402 is open.' },
	closing: 'The pull request is open: https://github.com/tally-app/tally/pull/402.'
};

const EXPORT = {
	text: 'Export a month of invoices in the format our accountant imports.',
	name: 'Export for the accountant',
	branch: 'accountant-export',
	opening: 'I will read the sample file the accountant sent first.',
	reads: ['docs/accountant-sample.csv'],
	planned: 'Four steps. The column map comes first.',
	steps: [
		{ title: 'Map our fields to the accountant\'s columns', brief: 'Write the column map in `docs/accountant-columns.md`.', files: ['docs/accountant-columns.md'], cmd: 'make test', out: 'ok', said: 'The map is written: 14 columns, two of them we do not store.', proof: 'docs/accountant-columns.md', line: 'Reading the sample' },
		{ title: 'Write the exporter', brief: 'Write the exporter for one month of invoices.', files: ['internal/export/accountant.go'], cmd: 'go test ./internal/export/...', out: 'ok', said: 'The exporter writes one month.', proof: 'd21f7b0', line: 'Writing the exporter' },
		{ title: 'Download button on the invoices list', brief: 'Add a download button for the chosen month.', files: ['web/src/routes/invoices/+page.svelte'], cmd: 'pnpm test:unit invoices', out: ' Test Files  5 passed (5)', said: 'The button downloads the chosen month.', proof: '7e90c15', line: 'Building the button' },
		{ title: 'Open the pull request', cmd: 'gh pr create --fill', out: 'https://github.com/tally-app/tally/pull/405', proof: 'https://github.com/tally-app/tally/pull/405', line: 'Opening the pull request' }
	],
	decisions: [{ at: 0, what: 'Leave the two columns we do not store empty', why: 'The accountant\'s sample has them empty in half its rows.' }],
	progress: { 1: 'The column map is written. Workers are on the exporter and the button.' },
	nows: { started: 'Two workers started.', last: 'Three steps are done. I am opening the pull request.', finished: 'All four steps are done.' },
	closing: 'The pull request is open.'
};
/**
 * The heavy case: the longest goal the daemon takes (4000 characters), the most steps
 * (20), and 14 workers at once. Nothing in the story reaches it; `/#heavy` shows it.
 */
function heavyScript() {
	const s = (title, k) => ({ title, brief: `Do "${title}".`, files: [`internal/import/part_${k}.go`], cmd: 'make test', out: 'ok', said: `"${title}" is in and its tests pass.`, proof: (0x3a1c9e0 + k * 0x11b7).toString(16).slice(0, 7), line: 'Building' });
	const titles = [
		'Map every importer and what calls it',
		'One reader for CSV, XLSX and OFX',
		'Column detection with a confidence for each guess',
		'Dates in the eleven formats our customers send',
		'Amounts with a comma, a point, or a currency sign',
		'A dry run that changes nothing and lists what it would do',
		'Duplicate rows across two imports of one statement',
		'Resume an import that stopped halfway, from the row it stopped at, without importing a row twice',
		'Progress the person can see for a file of 200,000 rows',
		'Errors by row, with the row and the reason',
		'An undo for the last import',
		'Imports as background jobs with a queue per account',
		'Limits: file size, rows, and imports per hour',
		'The mapping screen',
		'Saved mappings per bank',
		'The review screen before anything is written',
		'Emails when a long import ends',
		'Migrate the 31 old importers onto the new reader',
		'Run every customer sample file through the dry run',
		'Open the pull request'
	];
	const sentence = 'Rebuild the bank statement import so that one reader takes every format our customers send, every import can be tried before it writes, and a failed import says which row failed and why. ';
	const text = (sentence + 'Keep the 31 old importers working until the new reader passes every customer sample file we hold. ').repeat(20).slice(0, 4000).trim();
	return {
		...genericScript(text),
		name: 'Rebuild the statement import',
		branch: 'statement-import',
		steps: titles.map((t, k) => (k === titles.length - 1 ? { title: t, cmd: 'gh pr create --fill', out: 'https://github.com/tally-app/tally/pull/431', proof: 'https://github.com/tally-app/tally/pull/431', line: 'Opening the pull request' } : s(t, k))),
		decisions: [
			{ at: 0, what: 'One reader, with a small adapter for each format', why: 'The 31 importers differ in how they read a file and agree on everything after that.' },
			{ at: 1, what: 'A guess below 80% confidence asks the person', why: 'A wrong column is worse than a question.' },
			{ at: 2, what: 'Dates that fit two formats follow the bank\'s country', why: 'The file never says, and the account always does.' },
			{ at: 3, what: 'The dry run uses the same code path as the real one', why: 'A dry run that takes another path proves nothing about the real one.' },
			{ at: 4, what: 'An undo removes rows by import id and nothing else', why: 'Rows the person edited after the import are theirs.' },
			{ at: 5, what: 'The old importers stay behind a flag for one release', why: 'A customer with a file we never saw needs a way back.' }
		]
	};
}

const ZIP_TEXT = 'Customers can download all their invoices for one year as a single zip file.';

/** The name a goal goes by until its lead gives one: its first words, as the app cuts them. */
function shortName(text, max = 40) {
	const line = text.trim().split(/\s*\n/, 1)[0];
	if (line.length <= max) return line.replace(/[.!?]+$/, '');
	const cut = line.slice(0, max + 1);
	const space = cut.lastIndexOf(' ');
	return `${(space > max * 0.5 ? cut.slice(0, space) : line.slice(0, max)).replace(/[\s,.;:]+$/, '')}…`;
}
/** The name the rail gives a goal's group before its lead names it (sidebarOrg.ts, firstWords). */
function groupName(text, max = 32) {
	const line = text.trim().split(/\s*\n/, 1)[0].replace(/\s+/g, ' ');
	const clean = (v) => v.replace(/[\s,.;:!?]+$/, '');
	if (line.length <= max) return clean(line);
	const cut = line.slice(0, max + 1);
	const space = cut.lastIndexOf(' ');
	return `${clean(space > max * 0.5 ? cut.slice(0, space) : line.slice(0, max))}…`;
}
/** The id the rail gives a goal's group: derived from its lead (sidebarOrg.ts, goalGroupId). */
function groupId(leadId) {
	const text = `${MACHINE}:${leadId}`;
	let a = 0x811c9dc5;
	let b = 5381;
	for (let i = 0; i < text.length; i += 1) {
		const c = text.charCodeAt(i);
		a = Math.imul(a ^ c, 0x01000193);
		b = (Math.imul(b, 33) + c) | 0;
	}
	return `goal-${(a >>> 0).toString(36)}${(b >>> 0).toString(36)}`;
}
/** What a lead calls a goal it has no better name for: its first words, cut on a word, with an ellipsis. */
function leadName(text) {
	const line = text.trim().split(/\s*\n/, 1)[0].replace(/\s+/g, ' ').replace(/[\s,.;:!?]+$/, '');
	if (line.length <= 38) return line;
	const words = line.slice(0, 37).split(' ').slice(0, -1);
	const loose = /^(a|an|the|to|for|of|and|or|in|on|as|by|from|with|all|their|its|our|your|every|can|that|is|be|it)$/i;
	while (words.length > 2 && loose.test(words[words.length - 1])) words.pop();
	return `${words.join(' ').replace(/[\s,.;:!?]+$/, '')}…`;
}
const slug = (s) => s.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '').slice(0, 30) || 'goal';
/** The story's own script when the words are about it, a general one otherwise. */
function scriptFor(text) {
	if (/invoice/i.test(text) && /card|stripe|pay/i.test(text)) return { ...PAY, text };
	return genericScript(text);
}

// ---------- the play ----------
const scriptOf = (g) => S.scripts.get(g.lead_thread_id);
const leadOf = (g) => T(g.lead_thread_id);
const workerId = (g, k) => `${g._gid}-w${k + 1}`;
const goalOfThread = (t) => (t.goal_lead ? S.goals.get(t.goal_lead) : undefined);

function newGoal(gid, lead, text, script) {
	const g = {
		lead_thread_id: lead.id,
		machine: MACHINE,
		text,
		name: '',
		now: '',
		steps: [],
		decisions: [],
		thread_ids: [lead.id],
		created_at: ts(),
		updated_at: ts(),
		revision: 1,
		_gid: gid,
		_inbox: [],
		_decided: 0,
		_starting: true
	};
	lead.goal_lead = lead.id;
	S.goals.set(lead.id, g);
	S.scripts.set(lead.id, script);
	return g;
}

/** Why a turn nobody asked for may not start now, or null when it may. */
function gate(g, t) {
	// A settled lead's goal starts nothing: its gate is shut until the lead is open again.
	if (g.paused_at || leadOf(g)?.settled) return 'paused';
	const r = S.prefs.usage_reserve || 0;
	const u = S.usage[t.agent];
	if (r > 0 && u && Math.max(u.five, u.weekly) >= 100 - r) return 'reserve';
	return null;
}

const goalCmd = (g, verb, rest = '') => `repose-workspace goal ${verb} --thread ${g.lead_thread_id}${rest}`;

/** The lead writes its steps: one tool step in its turn, one change to the goal. */
function writeSteps(g, mutate, now) {
	const lead = leadOf(g);
	mutate(g);
	for (const s of g.steps) s.changed_at ||= ts();
	if (now !== undefined) {
		g.now = now;
		g.now_at = ts();
	}
	const done = g.steps.filter((s) => s.state === 'done').length;
	if (lastTurn(lead)?.streaming) add(lastTurn(lead), bash(goalCmd(g, 'steps', ' < steps.json'), `${g.steps.length} steps, ${done} done`, { duration_ms: 180 }));
	if (g.finished_at) delete g.finished_at;
	emitGoal(g);
	emitThread(lead);
}
function setStep(g, k, patch) {
	Object.assign(g.steps[k], patch, { changed_at: ts() });
}

function decide(g) {
	const sc = scriptOf(g);
	const lead = leadOf(g);
	const d = sc.decisions[g._decided];
	if (!d) return;
	g._decided += 1;
	g.decisions.unshift({ id: id('dec'), at: ts(), what: d.what, why: d.why });
	if (lastTurn(lead)?.streaming) add(lastTurn(lead), bash(goalCmd(g, 'decide', ` --what ${JSON.stringify(d.what)} --why ${JSON.stringify(d.why)}`), 'decision recorded', { duration_ms: 160 }));
	emitGoal(g);
	emitThread(lead);
}
/** Decisions the script makes at report number `n` (0 is the start). */
function decideAt(g, n) {
	const sc = scriptOf(g);
	while (sc.decisions[g._decided] && sc.decisions[g._decided].at <= n) decide(g);
}

/** Who sent a message, as the relay says it: what a held message and a peer's turn both carry. */
function originOf(t, extra = {}) {
	return { from_id: t.id, from_name: t.title, from_agent: t.agent, from_thread_id: t.id, received_at: ts(), ...extra };
}

/** The lead starts a worker on step k. Its first turn is one nobody asked for, so it can be held. */
function spawn(g, k) {
	const sc = scriptOf(g);
	const st = sc.steps[k];
	const lead = leadOf(g);
	const agent = sc.agent || lead.agent;
	const brief = `Step ${k + 1} of "${g.name || sc.name}": ${st.title}.\n\n${st.brief}\n\nWork on the branch \`${sc.branch}\`. When the tests pass, commit and send me the commit id.`;
	const w = thread(workerId(g, k), st.title, {
		agent,
		model: AGENT_MODEL[agent] || lead.model,
		branch: sc.branch,
		spawned_by: lead.id,
		goal_lead: lead.id,
		context_tokens: 21_000,
		_k: k,
		_brief: brief
	});
	g.thread_ids.push(w.id);
	// A new thread in a finished goal means the work goes on.
	delete g.finished_at;
	setStep(g, k, { state: 'doing', thread_id: w.id });
	if (lastTurn(lead)?.streaming) {
		add(
			lastTurn(lead),
			step('other', 'repose-agents: Delegate task', {
				detail: JSON.stringify({ agent, title: st.title, prompt: brief, top_level: true }),
				output: JSON.stringify({ thread_id: w.id, title: st.title, agent, branch: sc.branch, status: 'working' }),
				duration_ms: 900
			})
		);
	}
	const why = gate(g, w);
	if (why) {
		w.goal_hold = why;
		w.queue = [{ id: id('q'), text: brief, created_at: ts(), peer_origin: originOf(lead, { is_spawn: true }) }];
	} else {
		startWorker(g, w);
	}
	emitThread(w);
	emitGoal(g);
	emitThread(lead);
}
function startWorker(g, w) {
	const sc = scriptOf(g);
	const st = sc.steps[w._k];
	const lead = leadOf(g);
	w.goal_hold = undefined;
	w.queue = [];
	const tn = openTurn(
		w,
		w._brief,
		{ peer_origin: originOf(lead, { is_spawn: true }) },
		st.line
	);
	add(tn, read(st.files[0]));
}

/** A worker's turn ends: the work, the commit, and its report to the lead. */
function workerFinish(g, k, note = '') {
	const sc = scriptOf(g);
	const st = sc.steps[k];
	const w = T(workerId(g, k));
	const lead = leadOf(g);
	if (!w || w.status !== 'working') return;
	const tn = lastTurn(w);
	const sha = /^[0-9a-f]{7}$/.test(st.proof) ? st.proof : (0x1000000 + ((k + 3) * 2654435761) % 0xeffffff).toString(16).slice(0, 7);
	for (const f of st.files) add(tn, edit(f));
	add(tn, bash(st.cmd, st.out));
	add(tn, bash(`git commit -am ${JSON.stringify(st.title)}`, `[${sc.branch} ${sha}] ${st.title}`, { duration_ms: 300 }));
	const report = `${st.said}${note ? ` ${note}` : ''} Proof: ${st.proof}`;
	add(
		tn,
		step('other', 'repose-agents: send', {
			detail: JSON.stringify({ to: lead.id, text: report }),
			output: JSON.stringify({ msg_id: id('msg'), to: lead.id, to_name: lead.title, state: 'delivered' }),
			duration_ms: 200
		})
	);
	add(tn, `${st.said}${note ? ` ${note}` : ''}`);
	w.diff_additions = 40 + k * 23;
	w.diff_deletions = 3 + k * 4;
	setIdle(w);
	if (!S.live) {
		// Written into the past: the turn took minutes, whenever its thread began.
		tn.duration_ms = (7 + 3 * k) * MIN;
		tn.created_at = ts(tn.duration_ms);
	}
	emitThread(w);
	g._inbox.push({ k, text: report, from: w });
	pump(g);
}

/** Reports reach the lead one at a time, and only while the goal's gates are open. */
function pump(g) {
	const lead = leadOf(g);
	if (!lead || !g._inbox.length || lead.status === 'working' || g.finished_at) return;
	const why = gate(g, lead);
	if (why) {
		lead.goal_hold = why;
		const mine = lead.queue.filter((q) => !q.peer_origin);
		lead.queue = [
			...g._inbox.map((r) => ({ id: (r.qid ||= id('q')), text: r.text, created_at: (r.at ||= ts()), peer_origin: originOf(r.from, { msg_id: (r.msg ||= id('msg')), received_at: r.at }) })),
			...mine
		];
		emitThread(lead);
		return;
	}
	const r = g._inbox.shift();
	lead.goal_hold = undefined;
	lead.queue = lead.queue.filter((q) => !q.peer_origin);
	handleReport(g, r);
}

const doingCount = (g) => g.steps.filter((s) => s.state === 'doing').length;
const reportsSoFar = (g) => g.steps.filter((s) => s.state === 'done').length;
/** The next step a worker can take: the lowest one not started, never the lead's own last step. */
function nextTodo(g) {
	const sc = scriptOf(g);
	return g.steps.findIndex(
		(s, i) => s.state === 'todo' && i < g.steps.length - 1 && !(sc.steps[i].needsAll && g.steps.slice(0, i).some((e) => e.state !== 'done'))
	);
}

/** What the lead says it did to check a step, in the script's words or one of a few plain ones. */
function checked(sc, k) {
	const st = sc.steps[k];
	if (st.lead) return st.lead;
	const plain = [
		`I opened the proof for "${st.title}" and it holds.`,
		`I ran \`${st.cmd}\` myself and it passes here too.`,
		`I read the diff for "${st.title}" and found nothing to send back.`,
		`"${st.title}" does what its brief asked, and its tests are in the same commit.`
	];
	return plain[k % plain.length];
}
/** After the person edits the goal, the lead's next turn carries the daemon's note, whoever starts it. */
function changedNote(g) {
	if (!g._changed) return {};
	g._changed = false;
	return { system_note: 'Goal changed' };
}

function handleReport(g, r) {
	const lead = leadOf(g);
	const w = r.from;
	openTurn(lead, r.text, { peer_origin: originOf(w, { msg_id: r.msg || id('msg') }), ...changedNote(g) }, 'Checking the report');
	emitThread(lead);
	afterReport(g, r);
}
/** The lead, in a turn that is open, marks step r.k done with its proof and starts what comes next. */
function afterReport(g, r) {
	const sc = scriptOf(g);
	const lead = leadOf(g);
	later(700, () => {
		const st = sc.steps[r.k];
		const done = reportsSoFar(g) + 1;
		const left = g.steps.length - done;
		const said = sc.progress?.[done] ?? `${done} of ${g.steps.length} steps are done.`;
		writeSteps(
			g,
			() => {
				setStep(g, r.k, { state: 'done', proof: st.proof, ...(st.got ? { note: st.got } : {}) });
				if (sc.links?.[r.k]) g.links = sc.links[r.k];
			},
			left === 1 ? sc.nows.last : said
		);
		decideAt(g, done);
		later(600, () => {
			const next = nextTodo(g);
			const last = g.steps.length - 1;
			const onlyLastLeft = g.steps.every((s, i) => i === last || s.state === 'done' || s.state === 'blocked');
			if (next >= 0 && doingCount(g) < 2) {
				spawn(g, next);
			} else if (onlyLastLeft && g.steps[last].state === 'todo' && !g.steps.some((s) => s.state === 'blocked')) {
				// The lead takes the last step itself and keeps working on it.
				writeSteps(g, () => setStep(g, last, { state: 'doing' }), sc.nows.last);
				lead.status_line = sc.steps[last].line;
				add(lastTurn(lead), `${checked(sc, r.k)} That was the last step a worker had, so I will open the pull request myself.`);
				emitThread(lead);
				return;
			}
			later(600, () => {
				add(lastTurn(lead), `${checked(sc, r.k)} Step ${r.k + 1} is done.`);
				setIdle(lead);
				emitThread(lead);
				pump(g);
			});
		});
	});
}

/** The lead finishes its own last step, with the pull request as proof, and says the goal is finished. */
function finishGoal(g) {
	const sc = scriptOf(g);
	const lead = leadOf(g);
	const last = g.steps.length - 1;
	const st = sc.steps[last];
	if (!lastTurn(lead)?.streaming) return;
	add(lastTurn(lead), bash(st.cmd, st.out));
	writeSteps(g, () => setStep(g, last, { state: 'done', proof: st.proof, ...(st.got ? { note: st.got } : {}) }), sc.nows.finished);
	add(lastTurn(lead), bash(goalCmd(g, 'finish', ` --now ${JSON.stringify(sc.nows.finished)}`), 'finished', { duration_ms: 150 }));
	add(lastTurn(lead), sc.closing);
	Object.assign(g, { finished_at: ts(), ...(sc.tested ? { tested: sc.tested } : {}), ...(sc.left_out ? { left_out: sc.left_out } : {}) });
	const m = /pull\/(\d+)$/.exec(st.proof);
	if (m) Object.assign(lead, { pr_number: Number(m[1]), pr_url: st.proof, pr_state: 'open' });
	setIdle(lead);
	emitGoal(g);
	emitThread(lead);
}

/** The first turn of a lead: read, write the steps, start two workers, say so. */
function playStart(g) {
	const sc = scriptOf(g);
	const lead = leadOf(g);
	// The lead reads before it writes: for a few seconds the goal has no steps, and its
	// page shows this turn as it runs.
	later(700, () => {
		add(lastTurn(lead), sc.opening);
		lead.status_line = 'Reading the code';
		emitThread(lead);
		const readNext = (k) => {
			if (k < sc.reads.length) {
				add(lastTurn(lead), read(sc.reads[k]));
				emitThread(lead);
				return later(650, () => readNext(k + 1));
			}
			if (lead.title !== sc.name && !lead._ownTitle) lead.title = sc.name;
			lead.status_line = 'Writing the steps';
			writeSteps(
				g,
				() => {
					g.name = sc.name.slice(0, 40);
					g.steps = sc.steps.map((st) => ({ id: id('step'), title: st.title, state: st.blocked ? 'blocked' : 'todo', ...(st.blocked ? { note: st.blocked } : {}), changed_at: ts() }));
				},
				'The steps are written. Workers start next.'
			);
			later(700, () => {
				lead.status_line = 'Starting workers';
				spawn(g, 0);
				later(600, () => {
					spawn(g, 1);
					later(600, () => {
						decideAt(g, 0);
						g.now = sc.nows.started;
						g.now_at = ts();
						add(lastTurn(lead), sc.planned);
						g._starting = false;
						setIdle(lead);
						emitGoal(g);
						emitThread(lead);
					});
				});
			});
		};
		later(650, () => readNext(0));
	});
}

/** A pause or the reserve closed a gate: turns that already run finish, and what follows waits. */
function closeGates() {
	for (const g of S.goals.values()) {
		if (g.finished_at) continue;
		for (const tid of g.thread_ids) {
			const t = T(tid);
			// A turn the person asked for is no business of the gate: it runs to its own end.
			if (!t || t.status !== 'working' || !gate(g, t) || t._closing || t._asked) continue;
			// A lead's first turn is one the person asked for: it runs to its end by itself.
			if (tid === g.lead_thread_id && g._starting) continue;
			t._closing = true;
			later(1500, () => {
				t._closing = false;
				if (t.status !== 'working' || t._asked) return;
				if (t.id === g.lead_thread_id) {
					const last = g.steps.length - 1;
					if (g.steps[last]?.state === 'doing' && !g.steps[last].thread_id) return finishGoal(g);
					setIdle(t);
					emitThread(t);
					pump(g);
				} else if (g.steps[t._k]?.state === 'doing') {
					workerFinish(g, t._k);
				} else {
					setIdle(t);
					emitThread(t);
				}
			});
		}
		pump(g);
	}
}
/**
 * A gate opened. Held threads start one after another, the longest wait
 * first, and each keeps its mark until its own turn starts. The daemon
 * spaces them 20 seconds apart; here it is one.
 */
function openGates() {
	const waiting = [];
	for (const g of S.goals.values()) {
		for (const tid of g.thread_ids) {
			const t = T(tid);
			if (!t?.goal_hold) continue;
			const why = gate(g, t);
			if (why) {
				if (t.goal_hold !== why) {
					t.goal_hold = why;
					emitThread(t);
				}
				continue;
			}
			waiting.push({ g, t, since: t.queue.find((q) => q.peer_origin)?.created_at || t.updated_at });
		}
	}
	waiting.sort((a, b) => a.since.localeCompare(b.since));
	waiting.forEach(({ g, t }, i) => later(i * 1000, () => startHeld(g, t)));
}
function startHeld(g, t) {
	if (!t.goal_hold || gate(g, t) || !S.goals.has(g.lead_thread_id)) return;
	if (t.id === g.lead_thread_id) {
		if (g._inbox.length) return pump(g);
		t.goal_hold = undefined;
		return emitThread(t);
	}
	if (t._brief && !t.turns.length) startWorker(g, t);
	else {
		t.goal_hold = undefined;
		t.queue = t.queue.filter((q) => !q.peer_origin);
	}
	emitThread(t);
}

// ---------- a question and an approval ----------
function raise(g, k, approval) {
	const w = T(workerId(g, k));
	if (!w) return;
	const a = { id: id('apr'), machine: MACHINE, thread_id: w.id, agent: w.agent, status: 'pending', created_at: ts(), ...approval };
	S.approvals.set(a.id, a);
	const tn = lastTurn(w);
	tn.approval = a;
	w.pending_approvals = [a];
	Object.assign(w, { status: 'needs_you', bucket: 'needs_you', status_line: '' });
	emit('approval.updated', a, w.id);
	emitThread(w);
	emitFleet();
}
function ask(g) {
	const q = scriptOf(g).ask;
	const w = T(workerId(g, q.step));
	if (!w || w.status !== 'working') return;
	add(lastTurn(w), edit(scriptOf(g).steps[q.step].files[0]));
	raise(g, q.step, {
		kind: 'questionnaire',
		reason: q.question,
		questions: [{ id: 'q1', header: q.header, question: q.question, options: q.options, allow_other: true, required: true }]
	});
}
function askToRun(g) {
	const a = scriptOf(g).approve;
	raise(g, a.step, { kind: 'tool_exec', tool_name: a.tool, command: a.command, reason: a.reason });
}
function decideApproval(a, body) {
	const refused = ['deny', 'cancel', 'reject', 'dismiss'].includes(body.decision);
	const question = a.kind === 'questionnaire';
	a.status = refused ? 'denied' : 'granted';
	if (body.answers) a.answers = body.answers;
	if (typeof body.answer === 'string') a.answer = body.answer;
	const w = T(a.thread_id);
	emit('approval.updated', a, a.thread_id);
	if (!w) return emitFleet();
	w.pending_approvals = [];
	const g = goalOfThread(w);
	const sc = g ? scriptOf(g) : undefined;
	const q = a.questions?.[0];
	const picked = body.answers?.[q?.id]?.selected?.[0];
	const other = body.answers?.[q?.id]?.other_text || (picked ? '' : body.answer) || '';
	if (question && refused) {
		// The agent hears "Cancelled by user" and its turn goes on: what it does next is its own choice.
		setWorking(w, 'Question dismissed, continuing');
		emitThread(w);
		emitFleet();
		return later(900, () => {
			if (w.status !== 'working') return;
			add(lastTurn(w), sc?.ask?.dismissed || 'You dismissed the question, so I am taking the smaller change and will say so in my report.');
			emitThread(w);
		});
	}
	if (question && g) {
		// The person's answer is kept with the goal as their decision.
		const what = q?.options?.find((o) => o.value === picked)?.label || String(other).trim() || 'Answered';
		g.decisions = [{ id: id('dec'), at: ts(), what: what.slice(0, 200), why: String(q?.question || a.reason).slice(0, 300), by: 'you' }, ...g.decisions].slice(0, 200);
		emitGoal(g);
	}
	setWorking(w, sc?.steps[w._k]?.line || '');
	emitThread(w);
	emitFleet();
	later(1800, () => {
		if (w.status !== 'working') return;
		if (refused) {
			add(lastTurn(w), 'I did not run it. The step stays open, and I have told the lead it waits on you.');
			setIdle(w);
			return emitThread(w);
		}
		if (!g || g.steps[w._k]?.state !== 'doing') {
			add(lastTurn(w), 'Done.');
			setIdle(w);
			return emitThread(w);
		}
		const note = question ? (sc.ask?.answered?.[picked] ?? (other ? `I followed your answer: ${String(other).slice(0, 120)}.` : '')) : '';
		workerFinish(g, w._k, note);
	});
}

// ---------- worlds ----------
/**
 * Builds one goal in the past. `reports` is the order workers finished in;
 * `at` holds how long ago the goal started and each report came, in ms.
 */
function buildGoal(gid, script, opts = {}) {
	const { reports = [], at = [], started = 1 * H, fresh: justStarted = false, lead: existing } = opts;
	const agent = script.agent || 'claude';
	S.ago = started;
	const lead =
		existing ||
		thread(`${gid}-lead`, script.name, { agent, model: AGENT_MODEL[agent], branch: script.branch, context_tokens: 96_000, _lead: true });
	const g = newGoal(gid, lead, script.text, script);
	openTurn(lead, script.text, { system_note: 'Goal started' }, 'Reading the code');
	if (justStarted) {
		lead.title = shortName(script.text);
		S.ago = 0;
		return g;
	}
	playStart(g);
	reports.forEach((k, i) => {
		S.ago = at[i] ?? Math.max(0, started - (i + 1) * 12 * MIN);
		workerFinish(g, k);
	});
	S.ago = 0;
	return g;
}

function groupFor(g, extra = {}) {
	return { id: groupId(g.lead_thread_id), lead: g.lead_thread_id, name: g.name || groupName(g.text), threadIds: [...g.thread_ids], ...extra };
}
function mainScript() {
	return S.words ? scriptFor(S.words) : PAY;
}
/** The story's goal at one of its points: `reports` workers have finished. */
function buildMain(n, started, at, extra = {}) {
	const g = buildGoal('g1', mainScript(), { started, reports: [0, 1, 3, 2, 4, 5].slice(0, n), at });
	S.groups.push(groupFor(g, extra));
	return g;
}
function buildOthers() {
	const ci = buildGoal('g2', CI, { started: 3 * D, reports: [0, 1], at: [3 * D - 20 * MIN, 2 * D] });
	// Paused two days ago: a worker's report waits at the pause.
	S.ago = 2 * D - 3 * H;
	ci.paused_at = ts();
	workerFinish(ci, 2);
	workerFinish(ci, 3);
	const search = buildGoal('g3', SEARCH, { started: 5 * H, reports: [0], at: [4 * H] });
	S.ago = 35 * MIN;
	askToRun(search);
	const zip = buildGoal('g4', { ...genericScript(ZIP_TEXT), name: 'A year of invoices as one zip' }, { started: 20_000, fresh: true });
	const dark = buildGoal('g5', DARK, { started: 6 * D, reports: [0, 1], at: [6 * D - 30 * MIN, 6 * D - 70 * MIN] });
	S.ago = 5 * D;
	finishGoal(dark);
	for (const tid of dark.thread_ids) Object.assign(T(tid), { settled: true, bucket: 'settled' });
	// Given up with steps open: the person marked its threads done four days ago, so it is closed.
	const given = buildGoal('g7', EXPORT, { started: 5 * D, reports: [0], at: [5 * D - 25 * MIN] });
	S.ago = 4 * D;
	for (const tid of given.thread_ids) {
		setIdle(T(tid));
		Object.assign(T(tid), { settled: true, bucket: 'settled', updated_at: ts() });
	}
	S.ago = 0;
	S.groups.push(groupFor(search), groupFor(ci), groupFor(zip));
	return { ci, search, zip, dark };
}

// Short enough that the strip can name all ten at 1200px.
const CHAPTERS = [
	{ n: 1, title: 'Morning' },
	{ n: 2, title: 'Start a goal' },
	{ n: 3, title: 'Steps and workers' },
	{ n: 4, title: 'A worker asks' },
	{ n: 5, title: 'After a night' },
	{ n: 6, title: 'Pause and resume' },
	{ n: 7, title: 'Held at 80%' },
	{ n: 8, title: 'All goals' },
	{ n: 9, title: 'Finished, off the rail' },
	{ n: 10, title: 'On a phone' }
];

const NIGHT = [14 * H, 13.8 * H, 13 * H, 9 * H, 40 * MIN];
function enter(n) {
	const words = S?.words;
	fresh();
	S.chapter = n;
	S.words = n === 1 || n === 2 ? undefined : words;
	buildLoose();
	let beats = null;
	let open = 't-tax';
	let list = false;
	if (n === 3) {
		const g = buildGoal('g1', mainScript(), { started: 2000, fresh: true });
		S.groups.push(groupFor(g));
		beats = () => playStart(g);
	} else if (n === 4 || n === 10) {
		const g = buildMain(2, 40 * MIN, [22 * MIN, 14 * MIN], { collapsed: n === 4 });
		beats = () => later(900, () => ask(g));
	} else if (n === 5 || n === 6) {
		buildMain(5, 15 * H, NIGHT);
	} else if (n === 7) {
		buildMain(5, 15 * H, NIGHT);
		const { zip } = buildOthers();
		S.prefs.usage_reserve = 20;
		S.usage.claude.five = 76;
		beats = () =>
			later(900, () => {
				S.usage.claude.five = 81;
				emit('usage.updated', usage());
				closeGates();
				// A lead that has just read the code starts its first worker into the reserve.
				later(600, () => {
					playStart(zip);
				});
			});
	} else if (n === 8 || n === 9) {
		const g = buildMain(6, 16 * H, [...NIGHT, 20 * MIN]);
		buildOthers();
		S.prefs.usage_reserve = 20;
		S.usage.claude.five = 34;
		if (n === 9) beats = () => later(1200, () => finishGoal(g));
	} else if (n === 'heavy') {
		const g = buildGoal('g1', heavyScript(), { started: 9 * H, reports: [0, 1, 2, 3, 4, 5], at: [8.6 * H, 8 * H, 7 * H, 5 * H, 3 * H, 50 * MIN] });
		// Every step but the last in hand at once: 14 workers.
		S.ago = 20 * MIN;
		for (let k = 6; k < g.steps.length - 1; k += 1) if (!g.steps[k].thread_id) spawn(g, k);
		S.groups.push(groupFor(g));
	} else if (n === 'all') {
		const g = buildMain(2, 40 * MIN, [22 * MIN, 14 * MIN]);
		S.ago = 4 * MIN;
		ask(g);
		S.ago = 0;
		buildOthers();
		// A goal an existing thread leads, with nothing written yet beyond its steps.
		S.ago = 6 * MIN;
		const pgx = T('t-pgx');
		pgx._ownTitle = true;
		buildGoal('g6', { ...genericScript('Upgrade pgx to v6 everywhere and get the whole suite green.'), name: 'pgx v6 everywhere' }, { started: 6 * MIN, lead: pgx });
		S.groups.push(groupFor(S.goals.get('t-pgx')));
		// Codex is past the reserve: the search goal's next turn is kept for the person.
		S.prefs.usage_reserve = 20;
		S.usage.codex.five = 92;
		closeGates();
	}
	if (S.goals.has('g1-lead')) {
		// A goal's address is its lead's thread: the chapter lands on the goal's page.
		open = 'g1-lead';
		// `goal=*` is the app's address for the list of all goals.
		list = n === 8;
	}
	// In chapter 5 the person last looked before the night; elsewhere the browser has no such note yet.
	S.seen = n === 5 ? 12 * H : 0;
	S.ago = 0;
	S.live = true;
	S.armed = beats;
	S.open = `/workspace/${MACHINE}?thread=${open}${list ? '&goal=*' : ''}`;
	return journey();
}

/** What the browser has to hold before the app loads: groups live in localStorage. */
function storage() {
	const now = Date.now();
	const visitedAt = {};
	for (const t of S.threads.values()) if (!S.unseen.has(t.id)) visitedAt[`${MACHINE}:${t.id}`] = now;
	const org = {
		version: 1,
		sortMode: 'updated_at',
		groups: S.groups.map((g) => ({
			id: g.id,
			name: g.name,
			pinned: false,
			collapsed: Boolean(g.collapsed),
			threadKeys: g.threadIds.map((tid) => `${MACHINE}:${tid}`),
			createdAt: new Date(now - 9 * D).toISOString(),
			updatedAt: new Date(now).toISOString()
		})),
		visitedAt,
		workingSince: {},
		completedUnseenAt: {}
	};
	return {
		'repose.ws.sidebarOrg.v1': JSON.stringify(org),
		'repose.ws.railGroupMode': 'groups',
		// The right pane starts shut: a goal's page has its two columns, and the morning has the thread alone.
		'repose.ws.inspectorMode': 'none',
		// On a phone the inbox lists one group: the story's goal, once there is one.
		...(S.goals.has('g1-lead') ? { 'repose.ws.inboxScope.v1': JSON.stringify({ kind: 'group', id: groupId('g1-lead') }) } : {}),
		// What the rail remembers of the groups it made for goals, as if it had made these.
		'repose.ws.goalRail.v1': JSON.stringify(
			Object.fromEntries(S.groups.filter((g) => g.lead).map((g) => [`${MACHINE}:${g.lead}`, { grouped: true, autoName: g.name, joined: g.threadIds.map((tid) => `${MACHINE}:${tid}`) }]))
		),
		...(S.seen ? { 'repose.ws.goalSeen.v1': JSON.stringify({ [`${MACHINE}/g1-lead`]: new Date(now - S.seen).toISOString() }) } : {})
	};
}
function journey() {
	return { story: S.sid, misses: S.misses, chapter: S.chapter, chapters: CHAPTERS, url: S.open, frame: S.chapter === 10 ? 'phone' : 'desk', storage: storage(), goal: PAY.text };
}

// ---------- what the routes answer ----------
function usage() {
	const account = (agent) => {
		const u = S.usage[agent];
		return {
			agent,
			windows: [
				{ window: 'five_hour', used_percent: u.five, resets_at: inMs(u.fiveIn) },
				{ window: 'weekly', used_percent: u.weekly, resets_at: inMs(u.weekIn) }
			],
			said_at: new Date(Date.now() - 2 * MIN).toISOString(),
			held: 0,
			waiting: 0
		};
	};
	return { accounts: [account('claude'), account('codex')], now: new Date().toISOString() };
}
const machine = () => ({
	slug: MACHINE,
	name: MACHINE,
	state: 'running',
	size: 'owned',
	is_local: true,
	memory_mb: 16384,
	memory_used_mb: 5200,
	disk_gb: 80,
	disk_used_gb: 31,
	keep_awake: false,
	default_repo: REPO,
	active_ports: 0,
	pending_approvals: pendingApprovals().length,
	active_threads: [...S.threads.values()].filter((t) => t.status === 'working').length
});
const fleet = () => ({
	machines: [machine()],
	needs_you_count: pendingApprovals().length,
	active_count: machine().active_threads,
	pending_approvals: pendingApprovals()
});
const governance = () => ({ machine: MACHINE, connectors: [], pending_approvals: pendingApprovals(), mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [], notify_when_away: false });
const AGENTS = [
	{
		kind: 'agy',
		label: 'Antigravity',
		installed: true,
		default_model: 'gemini-4-neon-high',
		models: [
			{ id: 'gemini-pro-orchestrator-neon', label: 'Orchestrator (Neon)', provider: 'google', section: 'main' },
			{ id: 'gemini-pro-orchestrator', label: 'Orchestrator (Carbon)', provider: 'google', section: 'main' },
			{ id: 'gemini-4-neon-high', label: 'Gemini Neon (High)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh'], default_effort: 'high' },
			{ id: 'gemini-4-neon-xhigh', label: 'Gemini Neon (XHigh)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh'], default_effort: 'xhigh' },
			{ id: 'gemini-4-neon-medium', label: 'Gemini Neon (Medium)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh'], default_effort: 'medium' },
			{ id: 'gemini-4-neon-low', label: 'Gemini Neon (Low)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh'], default_effort: 'low' },
			{ id: 'gemini-4-carbon-high', label: 'Gemini Carbon (High)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'high' },
			{ id: 'gemini-4-carbon-medium', label: 'Gemini Carbon (Medium)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'medium' },
			{ id: 'gemini-4-carbon-low', label: 'Gemini Carbon (Low)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'low' },
			{ id: 'claude-opus-5-5-high', label: 'Claude Opus 5.5 (High)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'high' },
			{ id: 'claude-opus-5-5-medium', label: 'Claude Opus 5.5 (Medium)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'medium' },
			{ id: 'claude-opus-5-5-low', label: 'Claude Opus 5.5 (Low)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'low' }
		]
	},
	{
		kind: 'claude',
		label: 'Claude Code',
		installed: true,
		default_model: 'claude-opus-5-6',
		models: [
			{ id: 'claude-opus-5-6', label: 'Opus 5.6', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'], default_effort: 'high' },
			{ id: 'claude-sonnet-5-6', label: 'Sonnet 5.6', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'], default_effort: 'high' },
			{ id: 'claude-haiku-4-5-20251001', label: 'Haiku 4.5', provider: 'anthropic', section: 'overflow' }
		]
	},
	{
		kind: 'codex',
		label: 'Codex',
		installed: true,
		default_model: 'gpt-6.2-sol',
		models: [
			{ id: 'gpt-6.2-sol', label: 'GPT-6.2-Sol', provider: 'openai', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'], default_effort: 'low' },
			{ id: 'gpt-5.5', label: 'GPT-5.5', provider: 'openai', section: 'main', effort_levels: ['low', 'medium', 'high', 'xhigh'], default_effort: 'medium' }
		]
	}
];

/** A file a proof points at, so the app can open it. */
function fileFor(path) {
	const rel = path.replace(`${REPO}/`, '').replace(/^\.?\//, '');
	const name = rel.split('/').pop() || rel;
	const bodies = {
		'web/emails/receipt.html': '<!doctype html>\n<html lang="en">\n  <body style="font-family: system-ui, sans-serif; color: #1a1a1a">\n    <p>Hello {{ .CustomerName }},</p>\n    <p>We received {{ .Amount }} for invoice {{ .InvoiceNumber }} on {{ .PaidOn }}.</p>\n    <p><a href="{{ .InvoiceURL }}">View the invoice</a></p>\n    <p>Thank you.</p>\n  </body>\n</html>\n',
		'docs/ci-jobs.md': '# CI jobs\n\n| Job | Runtime | Needs |\n|---|---|---|\n| build | 2m10s | Go 1.24 |\n| unit | 3m40s | Go 1.24 |\n| web | 1m30s | Node 24 |\n| lint | 0m50s | Go 1.24, Node 24 |\n| e2e | 9m20s | Docker, Postgres 17 |\n| image | 4m05s | Docker |\n',
		'docs/notes/map.md': '# What this goal touches\n\n- `internal/app/goal.go`\n- `internal/app/goal_test.go`\n- `web/src/routes/+page.svelte`\n',
		'scripts/bench_search.sh': '#!/usr/bin/env bash\nset -euo pipefail\nfor q in "acme" "2026-0412" "357.00"; do\n  curl -s -o /dev/null -w "%{time_total}\\n" "http://localhost:8080/invoices?q=$q"\ndone | sort -n | tail -1\n'
	};
	const content = bodies[rel] ?? `# ${name}\n`;
	const kind = /\.md$/.test(rel) ? 'markdown' : /\.html$/.test(rel) ? 'html' : 'text';
	return { rel, name, content, kind };
}

/** The story's own app, as its dev server shows it: what the lead's link opens in Preview. */
const INVOICE_PAGE = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Invoice 1042</title><style>
body{margin:0;background:#f6f5f2;color:#1d1d1b;font:15px/1.5 system-ui,sans-serif}main{max-width:440px;margin:40px auto;padding:28px;background:#fff;border:1px solid #e3e1db;border-radius:8px}
h1{margin:0;font-size:20px}p{margin:4px 0 20px;color:#66645e}dl{display:grid;grid-template-columns:1fr auto;gap:8px 16px;margin:0 0 20px;padding:16px 0;border-block:1px solid #e3e1db}dd{margin:0;text-align:right}
.due{font-weight:600}button{width:100%;height:44px;border:0;border-radius:6px;background:#1f5f4a;color:#fff;font:600 15px system-ui,sans-serif}</style></head>
<body><main><h1>Invoice 1042</h1><p>Harbour Street Bakery, due 30 December</p><dl><dt>Bookkeeping, December</dt><dd>297.00</dd><dt>VAT 20%</dt><dd>60.00</dd><dt class="due">Balance due</dt><dd class="due">357.00</dd></dl><button>Pay by card</button></main></body></html>`;

// ---------- commits a proof points at ----------
// What the story's workers "wrote", so a commit proof opens a diff that reads
// like the step it proves. A file with no entry gets a few plain lines.
const WROTE = {
	'migrations/0031_payments.sql': `CREATE TABLE payments (
    id            BIGSERIAL PRIMARY KEY,
    invoice_id    BIGINT NOT NULL REFERENCES invoices (id),
    amount_cents  BIGINT NOT NULL CHECK (amount_cents > 0),
    stripe_session TEXT NOT NULL UNIQUE,
    status        TEXT NOT NULL DEFAULT 'pending',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX payments_invoice_id ON payments (invoice_id);`,
	'internal/billing/payment.go': `package billing

import "time"

// Payment is one card payment against an invoice. Amounts are cents.
type Payment struct {
	ID            int64
	InvoiceID     int64
	AmountCents   int64
	StripeSession string
	Status        string
	CreatedAt     time.Time
}`,
	'internal/billing/checkout.go': `package billing

// Checkout starts a Stripe Checkout session for what the invoice still owes
// and answers the URL the customer pays at.
func (s *Service) Checkout(ctx context.Context, invoiceID int64) (string, error) {
	if !s.flags.On(ctx, "payments") {
		return "", ErrNotFound
	}
	inv, err := s.invoices.Get(ctx, invoiceID)
	if err != nil {
		return "", err
	}
	if inv.BalanceCents() <= 0 {
		return "", ErrAlreadyPaid
	}
	sess, err := s.stripe.NewSession(ctx, inv.BalanceCents(), inv.Currency, inv.PublicURL())
	if err != nil {
		return "", fmt.Errorf("checkout session: %w", err)
	}
	return sess.URL, s.payments.Create(ctx, inv.ID, inv.BalanceCents(), sess.ID)
}`,
	'internal/billing/checkout_test.go': `func TestCheckoutRefusedWhileFlagIsOff(t *testing.T) {
	s := newService(t, withFlag("payments", false))
	if _, err := s.Checkout(ctx, unpaidInvoice(t, s)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestCheckoutChargesTheBalance(t *testing.T) {
	s := newService(t, withFlag("payments", true))
	id := unpaidInvoice(t, s, cents(35700))
	if _, err := s.Checkout(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := s.stripe.(*fakeStripe).lastAmount; got != 35700 {
		t.Fatalf("charged %d cents, want 35700", got)
	}
}`,
	'internal/billing/webhook.go': `package billing

// HandleWebhook marks an invoice paid when Stripe says its session completed.
// Stripe may send one event twice: the event id is stored, and a repeat
// changes nothing.
func (s *Service) HandleWebhook(ctx context.Context, payload []byte, signature string) error {
	ev, err := s.stripe.Verify(payload, signature)
	if err != nil {
		return ErrBadSignature
	}
	if ev.Type != "checkout.session.completed" {
		return nil
	}
	seen, err := s.events.Record(ctx, ev.ID)
	if err != nil || seen {
		return err
	}
	return s.payments.MarkPaid(ctx, ev.SessionID)
}`,
	'internal/billing/webhook_test.go': `func TestWebhookTwiceMarksPaidOnce(t *testing.T) {
	s := newService(t, withFlag("payments", true))
	id := unpaidInvoice(t, s)
	ev := completed(t, s, id)
	for range 2 {
		if err := s.HandleWebhook(ctx, ev.Payload, ev.Signature); err != nil {
			t.Fatal(err)
		}
	}
	if n := countPayments(t, s, id); n != 1 {
		t.Fatalf("%d payments, want 1", n)
	}
}`,
	'web/src/routes/invoices/[id]/+page.svelte': `{#if data.flags.payments && invoice.balance_cents > 0}
	<form method="POST" action="?/checkout">
		<button class="btn btn-primary" type="submit">Pay by card</button>
	</form>
{/if}`,
	'web/src/routes/invoices/[id]/pay.test.ts': `it('shows Pay by card on an unpaid invoice when the flag is on', async () => {
	render(Page, { data: page({ balance_cents: 35700, flags: { payments: true } }) });
	expect(screen.getByRole('button', { name: 'Pay by card' })).toBeTruthy();
});

it('shows no button once the invoice is paid', async () => {
	render(Page, { data: page({ balance_cents: 0, flags: { payments: true } }) });
	expect(screen.queryByRole('button', { name: 'Pay by card' })).toBeNull();
});`,
	'e2e/pay_invoice.spec.ts': `import { expect, test } from '@playwright/test';

test('a customer pays an invoice by card and gets one receipt', async ({ page, mail }) => {
	const invoice = await seedUnpaidInvoice({ cents: 35700 });
	await page.goto(invoice.publicUrl);
	await page.getByRole('button', { name: 'Pay by card' }).click();
	await payWithTestCard(page, '4242 4242 4242 4242');
	await expect(page.getByText('Paid')).toBeVisible({ timeout: 30_000 });
	expect(await mail.receiptsFor(invoice.id)).toHaveLength(1);
});`
};
const PLAIN = {
	go: (name) => `package app\n\n// ${name} holds what this step added.\nfunc run(ctx context.Context) error {\n\tif err := check(ctx); err != nil {\n\t\treturn fmt.Errorf("check: %w", err)\n\t}\n\treturn nil\n}`,
	sql: () => `CREATE EXTENSION IF NOT EXISTS pg_trgm;\n\nCREATE INDEX invoices_search ON invoices\n    USING gin (customer_name gin_trgm_ops, number gin_trgm_ops);`,
	yml: () => `jobs:\n  build:\n    runs-on: [self-hosted, linux, x64, pool-2]\n    steps:\n      - uses: actions/checkout@v4\n      - uses: actions/cache@v4\n        with:\n          path: ~/go/pkg/mod\n          key: go-\${{ hashFiles('go.sum') }}\n      - run: make build test`,
	css: () => `:root {\n\t--surface: #ffffff;\n\t--ink: #1a1a1a;\n\t--muted: #5c5c5c;\n}\n\n@media (prefers-color-scheme: dark) {\n\t:root {\n\t\t--surface: #141414;\n\t\t--ink: #ededed;\n\t\t--muted: #a3a3a3;\n\t}\n}`,
	svelte: () => `<label class="search">\n\t<span class="sr-only">Search invoices</span>\n\t<input type="search" bind:value={q} oninput={later} placeholder="Customer, number or amount" />\n</label>`,
	ts: () => `export function check(input: string): boolean {\n\treturn input.trim().length > 0;\n}`
};
function wrote(path) {
	const ext = path.split('.').pop() || '';
	return WROTE[path] ?? PLAIN[ext]?.(path.split('/').pop()) ?? `# ${path.split('/').pop()}\n\nWritten in this step.`;
}
/** One commit, in the shape of GET git/commits/{sha}; undefined when no step of this world has it as proof. */
function commitFor(sha) {
	for (const [lead, sc] of S.scripts) {
		const k = sc.steps.findIndex((st) => /^[0-9a-f]{7,40}$/.test(st.proof || '') && (st.proof.startsWith(sha) || sha.startsWith(st.proof)));
		if (k < 0) continue;
		const st = sc.steps[k];
		const g = S.goals.get(lead);
		const files = st.files.map((path) => {
			const lines = wrote(path).split('\n');
			return { path, additions: lines.length, deletions: 0, lines };
		});
		const patch = files
			.map((f) => [`diff --git a/${f.path} b/${f.path}`, 'new file mode 100644', '--- /dev/null', `+++ b/${f.path}`, `@@ -0,0 +1,${f.lines.length} @@`, ...f.lines.map((l) => `+${l}`)].join('\n'))
			.join('\n');
		const additions = files.reduce((n, f) => n + f.additions, 0);
		return {
			sha: st.proof.padEnd(40, 'a1c93e07b5d24f68'.repeat(3)).slice(0, 40),
			subject: st.title,
			author_time: g?.steps[k]?.changed_at || new Date().toISOString(),
			files: files.map(({ path, additions: a, deletions }) => ({ path, additions: a, deletions })),
			additions,
			deletions: 0,
			patch: `${patch}\n`,
			truncated: false
		};
	}
	return undefined;
}

/** All the goal changed so far, as GET goals/{lead}/changes answers it: the done steps' commits as one. */
function changesOf(g) {
	const all = { sha: '', subject: '', files: [], additions: 0, deletions: 0, patch: '', truncated: false };
	for (const st of g.steps) {
		const c = st.state === 'done' && /^[0-9a-f]{7,40}$/.test(st.proof || '') ? commitFor(st.proof) : undefined;
		if (!c) continue;
		all.sha = c.sha;
		all.files.push(...c.files);
		all.additions += c.additions;
		all.patch += c.patch;
	}
	return all;
}

function validSteps(g, b) {
	if (!Array.isArray(b.steps)) return 'Send {now, steps: [...]}.';
	if (b.steps.length > 20) return `A goal holds at most 20 steps and you sent ${b.steps.length}. Merge the small ones.`;
	if (typeof b.name === 'string' && b.name.length > 40) return `The name is ${b.name.length} characters. Keep it to 40.`;
	if (typeof b.now === 'string' && b.now.length > 200) return `"now" is ${b.now.length} characters. Say it in 200.`;
	for (const [i, s] of b.steps.entries()) {
		const n = i + 1;
		if (!s || typeof s.title !== 'string' || !s.title.trim()) return `Step ${n} has no title.`;
		if (s.title.length > 120) return `Step ${n}'s title is ${s.title.length} characters. Keep it to 120.`;
		if (!['todo', 'doing', 'done', 'blocked'].includes(s.state)) return `Step ${n} has state "${s.state}". Use todo, doing, done or blocked.`;
		if (s.state === 'done' && !String(s.proof || '').trim()) return `Step ${n} is done with no proof. Give a commit, a pull request, a URL or a path.`;
		if (s.proof && s.proof.length > 300) return `Step ${n}'s proof is ${s.proof.length} characters. Keep it to 300.`;
		if (s.note && s.note.length > 200) return `Step ${n}'s note is ${s.note.length} characters. Keep it to 200.`;
	}
	return '';
}

function send(res, status, body) {
	if (status === 204) {
		res.writeHead(204);
		return res.end();
	}
	res.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
	res.end(json(body));
}
/** Errors are `{error, code?}`, as the daemon sends them. */
const fail = (res, status, code, message) => send(res, status, { error: message, ...(code ? { code } : {}) });
async function body(req) {
	let raw = '';
	for await (const chunk of req) raw += chunk;
	try {
		return JSON.parse(raw || '{}');
	} catch {
		return {};
	}
}

/** A message a person typed: it always runs, held thread or not. */
function personSays(t, text) {
	if (t.status === 'working') {
		t.queue.push({ id: id('q'), text, created_at: ts() });
		return emitThread(t);
	}
	const g = goalOfThread(t);
	const leads = g && t.id === g.lead_thread_id;
	const reopened = leads && Boolean(g.finished_at);
	if (reopened) {
		// A message the person sends the lead of a finished goal means the work goes on.
		delete g.finished_at;
		emitGoal(g);
	}
	const changed = leads ? changedNote(g) : {};
	openTurn(t, text, changed, 'Reading your message');
	t._asked = true;
	t.settled = false;
	const u = S.usage[t.agent];
	if (u && u.five < 99) {
		u.five += 1;
		emit('usage.updated', usage());
		closeGates();
	}
	emitThread(t);
	later(1800, () => {
		if (t.status !== 'working' || lastTurn(t).prompt !== text) return;
		const n = text.length % 3;
		const reply = !g
			? ['I read that. I will start with a test that fails today, then make it pass.', 'On it. I will look at the code first and come back with what I find.', 'Understood. I will do it here and tell you when the tests pass.'][n]
			: leads
				? `${changed.system_note ? 'I read the goal again, and the steps still fit it. ' : ''}${leadAnswer(g, reopened)}`
				: ['Understood. I will do that before I report to the lead.', 'Yes. I will add it to this step and say so in my report.', 'Got it. I will fold that in and run the tests again.'][n];
		// A stalled goal moves only when the person says so: the lead goes on in this same turn.
		if (leads && stalled(g)) return moveOn(g);
		add(lastTurn(t), reply);
		setIdle(t);
		emitThread(t);
		if (g) pump(g);
	});
}
/** Steps are open, nothing runs, nothing is held and nobody is asked: only the person can move the goal. */
function stalled(g) {
	if (g.finished_at || g.paused_at || !g.steps.some((x) => x.state !== 'done')) return false;
	const others = g.thread_ids.map(T).filter((t) => t && t.id !== g.lead_thread_id);
	return !gate(g, leadOf(g)) && !g._inbox.length && !others.some((t) => t.status === 'working' || t.status === 'needs_you' || t.goal_hold);
}
/**
 * The person told a stalled lead to go on, in a turn that is open. A step
 * whose worker stopped without its report reaching the lead is checked on
 * the branch; otherwise the next step starts.
 */
function moveOn(g) {
	const sc = scriptOf(g);
	const lead = leadOf(g);
	const k = g.steps.findIndex((x, i) => x.state === 'doing' && x.thread_id && T(x.thread_id)?.status === 'idle' && sc.steps[i]);
	if (k >= 0) {
		add(lastTurn(lead), `Nothing was running. No report for "${g.steps[k].title}" reached me, so I looked at the branch myself: its commit is there.`);
		lead.status_line = 'Checking the branch';
		emitThread(lead);
		return afterReport(g, { k, from: T(g.steps[k].thread_id) });
	}
	const next = nextTodo(g);
	const last = g.steps.length - 1;
	if (next >= 0) {
		add(lastTurn(lead), `Nothing was running, so I am starting a worker on "${g.steps[next].title}".`);
		spawn(g, next);
	} else if (g.steps[last]?.state === 'todo' && g.steps.every((x, i) => i === last || x.state === 'done')) {
		add(lastTurn(lead), 'Every step a worker had is done. I will open the pull request myself.');
		writeSteps(g, () => setStep(g, last, { state: 'doing' }), sc.nows.last);
		lead.status_line = sc.steps[last].line;
		return emitThread(lead);
	} else {
		add(lastTurn(lead), `${g.steps.filter((x) => x.state === 'blocked').length ? 'What is left is blocked, and I cannot clear it from here' : 'I found nothing I can start'}. Tell me what to change and I will write the steps again.`);
	}
	setIdle(lead);
	emitThread(lead);
}
/** A lead's answer to the person: where the goal stands, and what it will do with what they wrote. */
function leadAnswer(g, reopened) {
	const total = g.steps.length;
	const done = g.steps.filter((x) => x.state === 'done').length;
	const doing = g.steps.filter((x) => x.state === 'doing').map((x) => x.title);
	const stands = total ? `${done} of ${total} steps are done` : 'I have not written the steps yet';
	if (reopened) return `The goal was finished, so I have opened it again. All ${total} steps still stand; tell me what is missing and I will add a step for it.`;
	if (g.paused_at) return `The goal is paused, so I start nothing. ${stands}${doing.length ? `, and "${doing[0]}" waits where it stopped` : ''}. I have kept what you wrote for when you resume.`;
	if (gate(g, leadOf(g))) return `Part of this limit is kept for you, so I start no worker now. ${stands}. I have kept what you wrote and will pass it on when they run again.`;
	if (!total) return `${stands}. I will take what you wrote into them.`;
	if (doing.length) return `${stands}. I have sent this on to the worker on "${doing[0]}"${doing[1] ? ` and the one on "${doing[1]}"` : ''}.`;
	return `${stands} and no worker is running. I will take this into the next step I start.`;
}
function startGoal(b) {
	const text = String(b.text || '').trim();
	const main = (S.chapter === 1 || S.chapter === 2) && !S.goals.has('g1-lead') && !b.thread_id;
	const gid = main ? 'g1' : id('g');
	const script = scriptFor(text);
	let lead;
	if (b.thread_id) {
		lead = T(b.thread_id);
		lead._ownTitle = true;
	} else {
		const agent = AGENTS.some((a) => a.kind === b.agent) ? b.agent : 'claude';
		lead = thread(`${gid}-lead`, shortName(text), {
			agent,
			model: b.model || AGENT_MODEL[agent],
			...(b.effort ? { effort: b.effort } : {}),
			...(b.access_mode ? { access_mode: b.access_mode } : {}),
			...(b.worktree ? { worktree: b.worktree } : {})
		});
		script.agent = agent;
	}
	const g = newGoal(gid, lead, text, script);
	if (b.workers) g.workers = b.workers;
	openTurn(lead, text, { system_note: 'Goal started' }, 'Reading the code');
	if (main) {
		S.words = text;
		S.chapter = 3;
		emit('journey.chapter', { chapter: 3 });
	}
	emit('goal.updated', g);
	emitThread(lead);
	playStart(g);
	return { goal: g, thread: lead };
}

S = { sid: 'shared', timers: new Set() };
enter('all');

http
	.createServer(async (req, res) => {
		const url = new URL(req.url || '/', 'http://x');
		const p = url.pathname.replace(/^\/api\/v1/, '');
		const m = req.method || 'GET';
		// The body is read before the world is chosen: nothing below waits, so S stays this request's.
		const b = m === 'GET' ? {} : await body(req);
		const W = worldOf(req, url);
		S = W;

		if (p === '/events/stream') {
			res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' });
			res.write(': connected\n\n');
			const client = { res, sid: S.sid };
			clients.add(client);
			const beat = setInterval(() => res.write(': beat\n\n'), 15_000);
			req.on('close', () => {
				clearInterval(beat);
				clients.delete(client);
			});
			// A chapter's story starts when the app that will show it is listening.
			if (!url.searchParams.has('journey') && S.armed) {
				const play = S.armed;
				S.armed = null;
				later(500, play);
			}
			return;
		}
		if (p === '/__journey' && m === 'GET') return send(res, 200, journey());
		if (p === '/__chapter' && m === 'POST') {
			const n = b.n === 'all' || b.n === 'heavy' ? b.n : Number(b.n);
			if (n !== 'all' && n !== 'heavy' && !CHAPTERS.some((c) => c.n === n)) return fail(res, 400, '', 'n is 1 to 10, "all" or "heavy".');
			return send(res, 200, enter(n));
		}
		if (p.startsWith('/__page')) {
			res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' });
			return res.end(INVOICE_PAGE);
		}
		if (p === '/health') return send(res, 200, { ok: true, mode: 'local', local_machine: MACHINE, preview_origin: '' });
		if (p === '/fleet') return send(res, 200, fleet());
		if (p === '/refresh') return send(res, 200, { ok: true });
		const list = () => ({ threads: [...S.threads.values()].map(summaryOf), queried_machines: [MACHINE] });
		if (p === '/threads' && m === 'GET') return send(res, 200, list());

		const tm = p.match(/^\/machines\/[^/]+\/threads(?:\/([^/]+))?(?:\/(.*))?$/);
		if (tm && !tm[1]) {
			if (m === 'GET') return send(res, 200, list());
			const agent = AGENTS.some((a) => a.kind === b.agent) ? b.agent : 'claude';
			const prompt = String(b.prompt || '').trim();
			const t = thread(id('thr'), b.title || shortName(prompt || 'New thread'), { agent, model: b.model || AGENT_MODEL[agent], ...(b.access_mode ? { access_mode: b.access_mode } : {}) });
			emitThread(t);
			if (prompt) personSays(t, prompt);
			return send(res, 200, { thread: t });
		}
		if (tm && tm[1] === 'search') return send(res, 200, { query: url.searchParams.get('q') || '', total_threads: S.threads.size, total_matches: 0, results: [] });
		if (tm) {
			const t = T(decodeURIComponent(tm[1]));
			if (!t) return fail(res, 404, '', 'No such thread.');
			const sub = tm[2] || '';
			if (!sub && m === 'GET') return send(res, 200, { thread: t });
			if (!sub && m === 'DELETE') {
				const g = S.goals.get(t.id);
				if (g) removeGoal(g);
				S.threads.delete(t.id);
				emit('thread.deleted', undefined, t.id);
				return send(res, 200, { ok: true });
			}
			if (!sub && m === 'PATCH') {
					for (const k of ['title', 'pinned', 'subscribed', 'agent', 'model', 'effort', 'access_mode', 'rail_position']) if (b[k] !== undefined) t[k] = b[k];
				if (b.title !== undefined) t._ownTitle = true;
				if (typeof b.settled === 'boolean') Object.assign(t, { settled: b.settled, bucket: b.settled ? 'settled' : 'ready' });
				emitThread(t);
				return send(res, 200, { thread: summaryOf(t) });
			}
			if (sub === 'messages' && m === 'POST') {
					personSays(t, String(b.text || ''));
				return send(res, 200, { thread: t });
			}
			if (sub === 'cancel' && m === 'POST') {
				if (t.status === 'working') {
					setIdle(t);
					emitThread(t);
					// Stop on a lead means the goal (I-2652).
					const led = S.goals.get(t.id);
					if (led && !led.paused_at && !led.finished_at) {
						led.paused_at = ts();
						emitGoal(led);
						closeGates();
					}
				}
				return send(res, 200, { thread: t });
			}
			const q = sub.match(/^queue\/([^/]+)$/);
			if (q && m === 'DELETE') {
				t.queue = t.queue.filter((x) => x.id !== q[1]);
				const own = S.goals.get(t.id);
				if (own) own._inbox = own._inbox.filter((r) => r.qid !== q[1]);
				emitThread(t);
				return send(res, 200, { thread: t });
			}
			if (sub === 'checkpoints') return send(res, 200, { checkpoints: [] });
			if (sub === 'regenerate-title') return send(res, 200, { thread: summaryOf(t) });
			return send(res, 200, { ok: true, thread: t });
		}

		// ---------- goals: docs/interfaces/workspace-goals.md ----------
		const gm = p.match(/^\/machines\/[^/]+\/goals(?:\/([^/]+))?(?:\/(.*))?$/);
		if (gm && !gm[1]) {
			if (m === 'GET') return send(res, 200, { goals: [...S.goals.values()].sort((x, y) => x.created_at.localeCompare(y.created_at)) });
			if (m === 'POST' && S.goals.size >= 200) return fail(res, 400, '', 'This machine already has 200 goals. Remove one first.');
			if (m !== 'POST') return fail(res, 405, '', 'GET or POST.');
			const text = String(b.text || '').trim();
			if (!text || text.length > 4000) return fail(res, 400, '', 'A goal is 1 to 4000 characters.');
			if (b.thread_id) {
				const t = T(b.thread_id);
				if (!t) return fail(res, 404, '', 'No such thread.');
				if (t.goal_lead) return fail(res, 409, 'goal_exists', t.goal_lead === t.id ? 'This thread already has a goal.' : 'This thread belongs to another goal.');
			}
			return send(res, 200, startGoal(b));
		}
		if (gm) {
			const g = S.goals.get(decodeURIComponent(gm[1]));
			if (!g) {
				// Kept for the drive to read: a goal route that misses right after a chapter load is a bug somewhere.
				S.misses.push({ at: new Date().toISOString(), method: m, path: p, chapter: S.chapter });
				return fail(res, 404, T(decodeURIComponent(gm[1])) ? 'no_goal' : '', T(decodeURIComponent(gm[1])) ? 'This thread leads no goal.' : 'No such thread.');
			}
			const sub = gm[2] || '';
			if (!sub && m === 'GET') return send(res, 200, { goal: g });
			if (sub === 'changes' && m === 'GET') return send(res, 200, changesOf(g));
			if (!sub && m === 'PATCH') {
					if (b.workers !== undefined) {
					if (b.workers) g.workers = b.workers;
					else delete g.workers;
					if (b.text === undefined) {
						emitGoal(g);
						return send(res, 200, { goal: g });
					}
				}
				const text = String(b.text || '').trim();
				if (!text || text.length > 4000) return fail(res, 400, '', 'A goal is 1 to 4000 characters.');
				g.text = text;
				g._changed = true;
				if (g._gid === 'g1') S.words = text;
				emitGoal(g);
				return send(res, 200, { goal: g });
			}
			if (!sub && m === 'DELETE') {
				removeGoal(g);
				return send(res, 204);
			}
			if (sub === 'pause' && m === 'POST') {
				if (!g.paused_at) {
					g.paused_at = ts();
					emitGoal(g);
					closeGates();
				}
				return send(res, 200, { goal: g });
			}
			if (sub === 'resume' && m === 'POST') {
				if (g.paused_at) {
					delete g.paused_at;
					emitGoal(g);
					openGates();
				}
				return send(res, 200, { goal: g });
			}
			if (sub === 'steps' && m === 'PUT') {
					const bad = validSteps(g, b);
				if (bad) return fail(res, 422, 'goal_refused', bad);
				const old = g.steps;
				g.steps = b.steps.map((s) => {
					const was = old.find((o) => (s.id ? o.id === s.id : o.title === s.title));
					const next = { id: was?.id || id('step'), title: s.title, state: s.state, ...(s.thread_id ? { thread_id: s.thread_id } : {}), ...(s.proof ? { proof: s.proof } : {}), ...(s.note ? { note: s.note } : {}) };
					next.changed_at = was && was.state === next.state && was.proof === next.proof ? was.changed_at : ts();
					return next;
				});
				if (typeof b.name === 'string') g.name = b.name;
				if (typeof b.now === 'string') Object.assign(g, { now: b.now, now_at: ts() });
				if (Array.isArray(b.links)) g.links = b.links;
				delete g.finished_at;
				emitGoal(g);
				return send(res, 200, { goal: g });
			}
			if (sub === 'decisions' && m === 'POST') {
					const what = String(b.what || '').trim();
				const why = String(b.why || '').trim();
				if (!what || !why) return fail(res, 422, 'goal_refused', 'A decision needs what you chose and why.');
				if (what.length > 200 || why.length > 300) return fail(res, 422, 'goal_refused', '"what" holds 200 characters and "why" holds 300.');
				g.decisions = [{ id: id('dec'), at: ts(), what, why }, ...g.decisions].slice(0, 200);
				emitGoal(g);
				return send(res, 200, { goal: g });
			}
			if (sub === 'finish' && m === 'POST') {
					const open = g.steps.filter((s) => s.state !== 'done');
				if (!g.steps.length) return fail(res, 422, 'goal_refused', 'The goal has no steps. Write the steps first, then finish.');
				if (open.length) return fail(res, 422, 'goal_refused', `${open.length} of ${g.steps.length} steps are not done. The first is "${open[0].title}".`);
				if (typeof b.now === 'string' && b.now.length > 200) return fail(res, 422, 'goal_refused', `"now" is ${b.now.length} characters. Say it in 200.`);
				Object.assign(g, { now: String(b.now || g.now), now_at: ts(), finished_at: ts(), tested: b.tested || undefined, left_out: b.left_out || undefined });
				emitGoal(g);
				return send(res, 200, { goal: g });
			}
			return fail(res, 404, '', 'No such goal route.');
		}

		const am = p.match(/^\/machines\/[^/]+\/approvals\/([^/]+)$/);
		if (am && m === 'POST') {
			const a = S.approvals.get(decodeURIComponent(am[1]));
			if (!a) return fail(res, 404, '', 'No such approval.');
			if (a.status === 'pending') decideApproval(a, b);
			return send(res, 200, { approval: a });
		}

		const mm = p.match(/^\/machines\/[^/]+\/(.*)$/);
		const sub = mm ? mm[1] : p.slice(1);
		if (sub === 'usage') return send(res, 200, usage());
		if (sub === 'usage/refresh' && m === 'POST') {
			await new Promise((r) => setTimeout(r, 600));
			S = W;
			return send(res, 200, usage());
		}
		if (sub === 'governance') return send(res, 200, governance());
		if (sub === 'agents') return send(res, 200, { agents: AGENTS });
		if (sub === 'agent-logins') {
			return send(res, 200, { agents: AGENTS.map((a) => ({ agent: a.kind, label: a.label, installed: true, flow: 'paste_code', login: 'logged_in', attempt: null })) });
		}
		if (sub === 'preferences') {
			if (m !== 'GET') {
					const before = S.prefs.usage_reserve;
				if (b.usage_reserve !== undefined && ![0, 10, 20, 30].includes(b.usage_reserve)) return fail(res, 400, '', 'The reserve is 0, 10, 20 or 30.');
				Object.assign(S.prefs, b);
				if (S.prefs.usage_reserve !== before) {
					openGates();
					closeGates();
				}
			}
			return send(res, 200, S.prefs);
		}
		if (sub === 'fs' || sub === 'fs/raw') {
			const f = fileFor(url.searchParams.get('path') || '');
			if (sub === 'fs/raw') {
				res.writeHead(200, { 'Content-Type': 'text/plain; charset=utf-8' });
				return res.end(f.content);
			}
			return send(res, 200, { path: f.rel, abs_path: `${REPO}/${f.rel}`, name: f.name, kind: f.kind, size: f.content.length, size_bytes: f.content.length, mtime: new Date().toISOString(), content: f.content, text: f.content, truncated: false, breadcrumbs: [], entries: [], worktree: REPO });
		}
		const cm = sub.match(/^git\/commits\/([^/]+)$/);
		if (cm) {
			const sha = decodeURIComponent(cm[1]);
			if (!/^[0-9a-f]{7,40}$/.test(sha)) return fail(res, 400, '', 'A commit is 7 to 40 hex characters.');
			const commit = commitFor(sha);
			return commit ? send(res, 200, commit) : fail(res, 404, 'no_commit', 'This worktree has no such commit.');
		}
		if (sub === 'git/diff') return send(res, 200, { path: url.searchParams.get('path') || '', diff: '', hunks: [] });
		if (sub.startsWith('git')) return send(res, 200, { repo_path: REPO, active_worktree: REPO, branch: 'main', files: [], worktrees: [{ path: REPO, name: 'tally', branch: 'main', is_primary: true, dirty_count: 0 }], branches: [], ahead: 0, behind: 0 });
		const page = [...S.goals.values()].some((g) => g.links?.length);
		if (sub === 'ports') return send(res, 200, { ports: page ? [{ port: 5173, host: '127.0.0.1', pid: 4120, process: 'node', title: 'Tally', framework: 'vite', http_ok: true }] : [] });
		if (sub === 'preview/mint') return send(res, 200, { url: `${req.headers['x-forwarded-proto'] || 'http'}://${req.headers.host}/api/v1/__page`, token: 'preview', expires_at: inMs(H) });
		if (sub === 'terminals') return send(res, 200, { windows: [] });
		if (sub === 'commands') return send(res, 200, { commands: [] });
		if (sub === 'mcps') return send(res, 200, { servers: [] });
		if (sub === 'files') return send(res, 200, { files: [] });
		if (sub === 'agents/relay') return send(res, 200, { peers: [], messages: [] });
		if (m === 'GET') return send(res, 200, {});
		return send(res, 200, { ok: true });
	})
	.listen(PORT, '127.0.0.1', () => console.log(`goals preview daemon on 127.0.0.1:${PORT}`));

function removeGoal(g) {
	S.goals.delete(g.lead_thread_id);
	for (const tid of g.thread_ids) {
		const t = T(tid);
		if (!t) continue;
		// What waited at the gate stays in the thread's queue, for the person to run or remove.
		t.goal_lead = undefined;
		t.goal_hold = undefined;
		emitThread(t);
	}
	emit('goal.removed', { machine: MACHINE, lead_thread_id: g.lead_thread_id }, g.lead_thread_id);
}
