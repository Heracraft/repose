import { test, type Locator, type Page } from '@playwright/test';
import { BASE_URL } from './fixtures';

/** Drives the whole fake-Logto authorization-code round trip. */
export async function signIn(page: Page): Promise<void> {
	await page.goto('/');
	// A link since I-878; hydrated, its click handler runs the browser flow.
	await page
		.getByRole('navigation', { name: 'Site' })
		.getByRole('link', { name: 'Sign in', exact: true })
		.click();
	await page.waitForURL(/\/oidc\/auth/);
	await page.getByRole('button', { name: 'Continue as heracraft' }).click();
	await page.waitForURL(/\/projects/);
}

/**
 * Creates a project directly against the fake api (no CLI in this suite).
 * The name and remote get a random suffix so a retried test, or a test
 * file that runs more than once in the same fixture process, never hits
 * the (user, name) uniqueness conflict.
 */
export async function createProject(
	apiURL: string,
	body: { name: string; remote_url: string; class?: string }
): Promise<{ id: string; slug: string; name: string }> {
	const suffix = Math.random().toString(36).slice(2, 8);
	const res = await fetch(`${apiURL}/projects`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({
			class: 'large',
			...body,
			name: `${body.name}-${suffix}`,
			remote_url: `${body.remote_url}-${suffix}`
		})
	});
	if (!res.ok) throw new Error(`createProject: ${res.status} ${await res.text()}`);
	return res.json();
}

export function apiURLFromEnv(): string {
	const url = process.env.PUBLIC_API_URL;
	if (!url) throw new Error('PUBLIC_API_URL not set — run tests through global-setup.ts');
	return url;
}

/** Drives the fake api's error switch (cmd/fakeapi's admin listener). */
async function adminCall(route: string, body: { method: string; path: string; code?: string }) {
	const adminURL = process.env.FAKEAPI_ADMIN_URL;
	if (!adminURL) throw new Error('FAKEAPI_ADMIN_URL not set — run tests through global-setup.ts');
	const res = await fetch(`${adminURL}${route}`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(body)
	});
	if (!res.ok) throw new Error(`${route}: ${res.status}`);
}

/**
 * The fake's static desktop behind the browser view's stream route
 * (DECISIONS I-1216). On, the view reaches its watching state and its
 * clipboard panel; `copy` is handed to the page as the machine's own
 * cut-text. Off is the default, which the reconnect cases need.
 */
export async function setDesktop(on: boolean, copy = ''): Promise<void> {
	const res = await fetch(`${adminURL()}/desktop`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ on, copy })
	});
	if (!res.ok) throw new Error(`/desktop: ${res.status}`);
}

/** What the panel's Send put on the wire, as ClientCutText, in order. */
export async function desktopPastes(): Promise<string[]> {
	const res = await fetch(`${adminURL()}/desktop`);
	if (!res.ok) throw new Error(`/desktop: ${res.status}`);
	return (await res.json()) as string[];
}

/**
 * A trigger's run, through the fake's control listener (I-1256), and
 * its id. A seed makes a duplicate of a run it made with `duplicate_of`,
 * or a replay of one with `replay_of` (I-1898).
 */
export async function addTriggerRun(body: {
	project_id: string;
	trigger: string;
	state: string;
	reason?: string;
	summary?: string;
	source?: string;
	window?: string;
	payload_bytes?: number;
	skips?: number;
	ago_minutes?: number;
	took_seconds?: number;
	link_url?: string;
	link_label?: string;
	dedupe_key?: string;
	duplicate_of?: string;
	replay_of?: string;
}): Promise<string> {
	const res = await fetch(`${adminURL()}/trigger-run`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(body)
	});
	if (!res.ok) throw new Error(`/trigger-run: ${res.status}`);
	return ((await res.json()) as { run_id: string }).run_id;
}

/** What the api answers for a path, as the CLI reads it. */
export async function apiGet<T>(path: string): Promise<T> {
	const res = await fetch(`${apiURLFromEnv()}${path}`, {
		headers: { Authorization: 'Bearer playwright' }
	});
	if (!res.ok) throw new Error(`GET ${path}: ${res.status}`);
	return (await res.json()) as T;
}

/** A POST to the api, as the CLI sends it; the caller reads the answer. */
export function apiPost(path: string, body: unknown): Promise<Response> {
	return fetch(`${apiURLFromEnv()}${path}`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify(body)
	});
}

/**
 * One answer of the trigger form's radio lists (I-1906), by its list and
 * its value: `kind` (route, schedule), `then` (agent, forward), `dedupe`
 * (off, header, json) and `stopped` (skip, start, start-stop). A choice is
 * found by the form's value for it, not by the words beside it.
 */
export function triggerChoice(form: Locator, list: string, value: string): Locator {
	return form.locator(`input[type="radio"][name="trigger-${list}"][value="${value}"]`);
}

/** A trigger's page (I-1906): the section with its name, its facts and its actions. */
export function triggerPage(page: Page): Locator {
	return page.locator('section[aria-labelledby="trigger-title"]');
}

/** A fact on a trigger's page or in a run's details: the value beside its term. */
export function fact(scope: Locator, term: string): Locator {
	return scope.locator(`xpath=.//dt[normalize-space(.)="${term}"]/following-sibling::dd[1]`);
}

/** A webhook URL's token: its last segment, and the only secret in it. */
export function urlToken(url: string): string {
	return url.slice(url.lastIndexOf('/') + 1);
}

/**
 * The prompt text the machine was given for a trigger (I-1266). The api
 * carries a prompt into the guest and keeps none of it, so the fake's
 * own copy is the only place a test can read what the guest would hold.
 */
export async function triggerPrompt(projectId: string, trigger: string): Promise<string> {
	const q = new URLSearchParams({ project_id: projectId, trigger });
	const res = await fetch(`${adminURL()}/trigger-prompt?${q}`);
	if (!res.ok) throw new Error(`/trigger-prompt: ${res.status}`);
	return res.text();
}

/** The host refuses the next create for room; the project is gone at once (I-1648). */
export async function refuseNextCreate(message: string): Promise<void> {
	const res = await fetch(`${adminURL()}/refuse-create`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ message })
	});
	if (!res.ok) throw new Error(`/refuse-create: ${res.status}`);
}

/** No host runs this guest runtime, so its creates are refused for no_runtime_host; '' clears it (I-1464). */
export async function setNoRuntimeHost(runtime: 'nix' | 'erofs' | ''): Promise<void> {
	const res = await fetch(`${adminURL()}/no-runtime-host`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ runtime })
	});
	if (!res.ok) throw new Error(`/no-runtime-host: ${res.status}`);
}

export const failNext = (method: string, path: string, code: string) =>
	adminCall('/fail-next', { method, path, code });
export const fail = (method: string, path: string, code: string) =>
	adminCall('/fail', { method, path, code });
export const unfail = (method: string, path: string) => adminCall('/unfail', { method, path });

/** The fake's billing knobs (internal/fakes/api.BillingState, cmd/fakeapi POST /billing). */
export interface BillingState {
	mode?: 'off' | 'none' | 'trial' | 'active' | 'past_due' | 'suspended' | 'exempt';
	plan?: 'solo' | 'plus' | 'pro' | 'own';
	scheduled_plan?: 'solo' | 'plus' | 'pro' | 'own' | '';
	cancelled?: boolean;
	seats?: { total: number; held: number; waiting: number };
	waitlist?: { position: number; invited?: boolean; hold_hours?: number };
	egress_gb?: number;
	/** What the projects hold in all (I-585); negative clears the override. */
	disk_held_gb?: number;
	invoices?: unknown[];
	/** The account had a subscription before: no founding price (I-497, I-672). */
	intro_used?: boolean;
	/** GET /public/seats's founding_left (I-672); negative serves null, no offer. */
	founding_left?: number;
	/** This deployment sells the Own hardware plan: the fake's stand-in for
	 *  POLAR_PRODUCT_OWN being set (I-1364). Off by default, as production
	 *  is, so the plan is listed and offered only where a test turns it on. */
	own_for_sale?: boolean;
	/** Checkout answers 502 payments_down, as the api does when Polar fails (I-1928). */
	payments_down?: boolean;
	/** The Own hardware trial's end (I-1814), RFC 3339; '' for none started. */
	own_trial_ends_at?: string;
	/** Hosted pass or cardless cloud trial grant (I-2111, I-2361). */
	pass?: {
		plan: 'solo' | 'plus' | 'pro' | '';
		kind?: 'pass' | 'cloud_trial';
		days?: number;
		disk_gb?: number;
		egress_gb?: number;
		ends_in_hours?: number;
		ended?: boolean;
	};
	/** Cardless 7-day Cloud Solo trial eligibility (I-2361). */
	cloud_trial?: {
		eligible: boolean;
		reason: string;
		plan?: 'solo' | 'plus' | 'pro';
		days?: number;
		memory_gb?: number;
		disk_gb?: number;
		egress_gb?: number;
		seats_available?: boolean;
		card_available?: boolean;
	};
}

function adminURL(): string {
	const url = process.env.FAKEAPI_ADMIN_URL;
	if (!url) throw new Error('FAKEAPI_ADMIN_URL not set — run tests through global-setup.ts');
	return url;
}

/** Sets the fake's billing state: mode, plan, seats, waitlist, usage, invoices. */
export async function setBilling(state: BillingState): Promise<void> {
	const res = await fetch(`${adminURL()}/billing`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(state)
	});
	if (!res.ok) throw new Error(`/billing: ${res.status} ${await res.text()}`);
}

/** The default: billing off, the account exempt, seats 18 of 30 free, nobody waiting, 30 founding places. */
export async function resetBilling(): Promise<void> {
	await setBilling({
		mode: 'off',
		seats: { total: 30, held: 12, waiting: 0 },
		waitlist: { position: 0 },
		egress_gb: 0,
		disk_held_gb: -1,
		scheduled_plan: '',
		cancelled: false,
		intro_used: false,
		founding_left: 30,
		own_for_sale: false,
		payments_down: false,
		pass: { plan: '' }
	});
}

export { BASE_URL };

/** Has a project's guest ask a question, as repose-ask would (the fake's admin POST /question). */
export async function addQuestion(
	projectId: string,
	q: {
		agent?: string;
		text: string;
		options?: string[];
		timeout_s?: number;
		secret?: string;
		/** A grant question for this connector (I-1852), with its scope and seconds. */
		grant?: string;
		scope?: string;
		for_s?: number;
		link?: string;
		link_label?: string;
	}
): Promise<{ id: string }> {
	const adminURL = process.env.FAKEAPI_ADMIN_URL;
	if (!adminURL) throw new Error('FAKEAPI_ADMIN_URL not set — run tests through global-setup.ts');
	const res = await fetch(`${adminURL}/question`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ project_id: projectId, ...q })
	});
	if (!res.ok) throw new Error(`/question: ${res.status} ${await res.text()}`);
	return res.json();
}

/** Closes a question from the guest's side (cmd/fakeapi POST /question/close, I-690). */
export async function closeQuestion(
	id: string,
	reason: 'terminal' | 'withdrawn' | 'interrupted' | 'asker_gone' | '' = '',
	state: 'cancelled' | 'expired' = 'cancelled'
): Promise<void> {
	const adminURL = process.env.FAKEAPI_ADMIN_URL;
	if (!adminURL) throw new Error('FAKEAPI_ADMIN_URL not set — run tests through global-setup.ts');
	const res = await fetch(`${adminURL}/question/close`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ question_id: id, state, reason })
	});
	if (!res.ok) throw new Error(`/question/close: ${res.status} ${await res.text()}`);
}

/**
 * count events on a project, spacingMinutes apart (default 1) ending now,
 * e000 oldest (cmd/fakeapi POST /events). kinds, agents, windows and
 * summaries are cycled when given; the project's creation moves to before
 * the first of them, so it stays the oldest event.
 */
export async function addEvents(
	projectId: string,
	count: number,
	opts: {
		kinds?: string[];
		agents?: string[];
		windows?: string[];
		/** Agents with no terminal the events come from (I-1784). */
		agentIds?: string[];
		summaries?: string[];
		spacingMinutes?: number;
		/** The newest event's `--link` (I-931). */
		link?: string;
		linkLabel?: string;
		/** The newest event's per-channel delivery outcome (I-1280). */
		delivered?: Record<string, string>;
	} = {}
): Promise<void> {
	const res = await fetch(`${adminURL()}/events`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({
			project_id: projectId,
			count,
			kinds: opts.kinds,
			agents: opts.agents,
			windows: opts.windows,
			agent_ids: opts.agentIds,
			summaries: opts.summaries,
			spacing_minutes: opts.spacingMinutes,
			link: opts.link,
			link_label: opts.linkLabel,
			delivered: opts.delivered
		})
	});
	if (!res.ok) throw new Error(`/events: ${res.status} ${await res.text()}`);
}

/**
 * The fake's `repose say` knobs (internal/fakes/api/say.go, cmd/fakeapi
 * POST /say): the agent windows its machines run, the state it answers a
 * message with, and whether the answer replaced one that was waiting.
 * These are the say handler's own windows, separate from the signals
 * setAgents writes, so a test that moves the agents moves both.
 * Defaults: one window `claude`, state `delivered`.
 */
export async function setSay(
	opts: {
		agents?: string[];
		state?: string;
		replaced?: boolean;
		/** What the agent answers a delivered message with, after replyMs (I-1604). */
		reply?: string;
		replyMs?: number;
		/** A dialog on the agent's screen that refuses the message (I-1764). */
		dialog?: 'trust' | 'mcp' | 'question' | 'setup';
		/** Windowless agent ids whose hooks gave no inbox socket. */
		noInbox?: string[];
	} = {}
): Promise<void> {
	const res = await fetch(`${adminURL()}/say`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({
			agents: opts.agents,
			state: opts.state ?? '',
			replaced: opts.replaced ?? false,
			reply: opts.reply ?? '',
			reply_ms: opts.replyMs ?? 0,
			dialog: opts.dialog ?? '',
			no_inbox: opts.noInbox ?? []
		})
	});
	if (!res.ok) throw new Error(`/say: ${res.status} ${await res.text()}`);
}

/** The messages the fake took, oldest first (cmd/fakeapi GET /say). */
export async function says(): Promise<
	{ project_id: string; window: string; text: string; state: string; agent_id?: string }[]
> {
	const res = await fetch(`${adminURL()}/say`);
	if (!res.ok) throw new Error(`GET /say: ${res.status}`);
	return res.json();
}

/** Sets the agents a running project's signals report, and its sessions (cmd/fakeapi POST /agents). */
export async function setAgents(
	projectId: string,
	agents: {
		agent: string;
		window: string;
		state: string;
		agent_id?: string;
		terminal?: string;
		/** For an agent with no terminal (I-1784): when it started, and whether its inbox is held. */
		started_at?: string;
		inbox?: boolean;
	}[],
	sessions: { ssh_sessions?: number; tmux_clients?: number } = {}
): Promise<void> {
	const res = await fetch(`${adminURL()}/agents`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ project_id: projectId, agents, ...sessions })
	});
	if (!res.ok) throw new Error(`/agents: ${res.status} ${await res.text()}`);
}

/**
 * The fake machine drops the message waiting for `window` at the end of a
 * turn, with the machine's sentence `why`, as the api ends it on an
 * agent_not_prompted event (I-1764, I-1784).
 */
export async function dropWaitingSay(
	projectId: string,
	window: string,
	why: string
): Promise<void> {
	const res = await fetch(`${adminURL()}/say/drop`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ project_id: projectId, window, why })
	});
	if (!res.ok) throw new Error(`/say/drop: ${res.status} ${await res.text()}`);
}

/**
 * A fake clock held still from the page's first script: installed at 0 and
 * paused at 1000 before the page loads, so nothing on the page (a loop,
 * a timer) moves until the test calls `page.clock.runFor`. Pausing after
 * the load at the page's `Date.now()` plus a margin raced a loaded machine
 * two ways: past the margin, "Cannot fast-forward to the past"; inside it,
 * a loop that had already run for an unknown time before the pause.
 */
export async function holdClock(page: Page): Promise<void> {
	await page.clock.install({ time: 0 });
	await page.clock.pauseAt(1000);
}

/** Freezes a project `minutes` ago, or clears it with a negative number
 * (cmd/fakeapi POST /resting: the mock of DECISIONS I-683). */
export async function setResting(
	projectID: string,
	minutes: number,
	tier: 'paused' | 'frozen' = 'frozen'
): Promise<void> {
	// The tier of the rest (I-1818): frozen by default, the look these
	// suites were written for; paused is the lighter one.
	const res = await fetch(`${adminURL()}/resting`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ project_id: projectID, minutes, tier })
	});
	if (!res.ok) throw new Error(`setResting: ${res.status}`);
}

/**
 * Puts a project on a host the account owns and makes that host quiet,
 * as a Mac mini that is asleep or off the network is (I-1370). Returns
 * the host's id. Three calls to `ownedHost` below: add it, place the
 * project, make it quiet. The host going quiet is what marks its
 * machines unreachable, as the api's sweep does, so nothing here sets
 * that flag by hand.
 */
export async function setOfflineOwnHost(
	projectID: string,
	name: string,
	quietMinutes: number
): Promise<string> {
	const hostID = await ownedHost({ name });
	await ownedHost({ project_id: projectID, host_id: hostID });
	await ownedHost({ id: hostID, quiet_minutes: quietMinutes });
	return hostID;
}

/** Stops a project straight against the fake api (no CLI in this suite). */
export async function stopProject(apiURL: string, id: string): Promise<void> {
	const res = await fetch(`${apiURL}/projects/${id}/stop`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({ snapshot: false })
	});
	if (!res.ok) throw new Error(`stopProject: ${res.status} ${await res.text()}`);
}

/** Destroys a project, so a test that makes many leaves the shared
 *  account under its 100-project cap for the files that run after it. */
export async function destroyProject(apiURL: string, id: string): Promise<void> {
	const res = await fetch(`${apiURL}/projects/${id}`, {
		method: 'DELETE',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({ snapshot: false })
	});
	if (!res.ok && res.status !== 404) throw new Error(`destroyProject: ${res.status}`);
}

/**
 * Destroys every project the fake holds. The suite shares one account, and
 * the files before a project-hungry one leave theirs behind: by
 * projects-list.spec the full run reached the fake's limit of 100 and
 * createProject answered `project_limit` (ui-revamp-ia integration).
 */
export async function pruneProjects(apiURL: string): Promise<void> {
	const res = await fetch(`${apiURL}/projects`, {
		headers: { Authorization: 'Bearer playwright' }
	});
	if (!res.ok) throw new Error(`pruneProjects: ${res.status}`);
	const list = (await res.json()) as { id: string }[];
	// One mid-step may refuse; the rest still free the room.
	for (const p of list) await destroyProject(apiURL, p.id).catch(() => {});
}

/**
 * A locator's box once it has stopped moving: two reads a frame apart that
 * agree. `scrollTo` is fire-and-forget — nothing in it waits for the scroll
 * to land, and sticky layout resolves against the new position a frame
 * later — so a `boundingBox()` read straight after a scroll can measure an
 * element mid-flight. No user asserts on a position mid-scroll, so waiting
 * for the steady state hides nothing; it is the state the tests that use
 * this are named for (I-841's rail, the hero's agent row).
 */
export async function settledBox(
	page: Page,
	locator: Locator
): Promise<{ x: number; y: number; width: number; height: number }> {
	let prev = (await locator.boundingBox())!;
	for (let i = 0; i < 20; i++) {
		await page.waitForTimeout(50);
		const box = (await locator.boundingBox())!;
		if (box.y === prev.y && box.height === prev.height) return box;
		prev = box;
	}
	return prev;
}

/**
 * The hosts a user owns (DECISIONS I-1366). A fake host never registers
 * by itself, because nothing in the fixture runs hostd, so a test about
 * a working host asks for one: `name` adds a registered, answering host
 * and answers its id, `id` with `quiet_minutes` marks one offline that
 * long ago, `project_id` with `host_id` places a machine on it, `limit`
 * is the plan's host count and `set_install` records (or clears) the
 * install line.
 */
export async function ownedHost(body: {
	name?: string;
	id?: string;
	quiet_minutes?: number;
	project_id?: string;
	host_id?: string;
	limit?: number;
	set_install?: boolean;
	install_line?: string;
	/** Moves the host of that name to `state` (`registering` is waiting). */
	state_host?: string;
	state?: string;
	/** Overrides the host's reported arch, for layout resilience tests (ENG-88). */
	arch?: string;
	/** With state_host: the free memory that host reports (I-1630). */
	free_bytes?: number;
	/** With project_id: the memory that running machine reports in use (I-1632). */
	mem_used_bytes?: number;
	/** With state_host: a Mac that parks its machines and restarts (I-1690). */
	restart?: boolean;
	/** With restart: the slugs its next restart cannot park. */
	not_parked?: string[];
	/** With restart: the Mac's screen is locked, so its restart parks nothing. */
	locked?: boolean;
	/** With state_host: the host is restarting through repose (I-1690 amendment). */
	restarting?: boolean;
	/** With state_host: its join token runs out now (ENG-60). */
	expire_token?: boolean;
	/** Every host address in the deployment held, or free again (ENG-215). */
	addresses_full?: boolean;
	/** The host's reported hostd version (I-2065). */
	hostd_version?: string;
	/** The host's last hostd update outcome (I-2065). */
	last_update?: {
		outcome: 'updated' | 'rolled_back' | 'selftest_failed';
		version?: string;
		from?: string;
		ago_minutes?: number;
	};
	/** Host runs an older hostd without the update_hold feature (I-2066). */
	no_hold?: boolean;
}): Promise<string> {
	const res = await fetch(`${adminURL()}/owned-host`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(body)
	});
	if (!res.ok) throw new Error(`/owned-host: ${res.status}`);
	return ((await res.json()) as { id: string }).id;
}

/**
 * Removes every host the shared account still owns, and fails when one
 * stays. A test about one host starts from none: with any number allowed
 * (I-1582, I-1594) a host another file left behind turns the create's refusal
 * into "none of your hosts can start a machine: ...", which names them all.
 */
export async function removeOwnedHosts(apiURL: string): Promise<void> {
	const auth = { Authorization: 'Bearer playwright' };
	const list = async () =>
		(await (await fetch(`${apiURL}/hosts`, { headers: auth })).json()) as {
			id: string;
			name: string;
			state: string;
		}[];
	for (const h of await list()) {
		if (h.state === 'retired' || h.state === 'lost') continue;
		await fetch(`${apiURL}/hosts/${h.id}?force=true`, { method: 'DELETE', headers: auth });
	}
	const left = (await list()).filter((h) => h.state !== 'retired' && h.state !== 'lost');
	if (left.length > 0)
		throw new Error(`removeOwnedHosts: still owned: ${left.map((h) => h.name).join(', ')}`);
}

/**
 * The root-filesystem figures a machine's Disk column reads (I-567).
 * Every machine the fake makes is at 1 GiB used, which draws the
 * narrowest figure that column ever shows; a test about whether the
 * column is wide enough has to be able to ask for a wide one (ENG-24).
 */
export async function setDisk(projectId: string, usedBytes: number, sizeBytes: number) {
	const res = await fetch(`${adminURL()}/disk`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ project_id: projectId, used_bytes: usedBytes, size_bytes: sizeBytes })
	});
	if (!res.ok) throw new Error(`/disk: ${res.status} ${await res.text()}`);
}

/**
 * Every spec file starts from the fake's default hosts (ENG-106): none
 * owned, and the plan's own host limit. The suite shares one fake api and
 * one account, so a host one file leaves registering or offline made every
 * later file's creates answer about hosts. Call it once at the top of a
 * spec file, before its own hooks; tests/suite-hygiene.spec.ts fails a
 * file that does not.
 */
export function cleanSlate(): void {
	test.beforeAll(async () => {
		const api = process.env.PUBLIC_API_URL;
		if (!api) return;
		await removeOwnedHosts(api);
		await ownedHost({ limit: -1, addresses_full: false });
	});
}
