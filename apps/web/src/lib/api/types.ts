import type { AgentLink } from '$lib/agent-link';
// Shapes copied from docs/interfaces/api.md. This file is the thin typed
// client's contract; a field added there without a matching field here is a
// bug in this file, not a reason to read the response as `any`.

export type SizeClass = 'tiny' | 'small' | 'large' | 'xl';

export type GuestState =
	| 'creating'
	| 'building'
	| 'starting'
	| 'running'
	| 'stopping'
	| 'stopped'
	| 'restoring'
	| 'destroying'
	| 'destroyed'
	| 'error';

/** GET /me's billing.status: a projection of the subscription (I-289).
 * `none` is an account with no plan yet, `trial` a trialing one. */
export type BillingStatus = 'none' | 'trial' | 'active' | 'past_due' | 'suspended' | 'exempt';

/** A plan id. `own` is the Own hardware plan: any number of hosts the user owns, and
 *  none of repose's memory, disk or egress (I-1364). */
export type PlanId = 'solo' | 'plus' | 'pro' | 'own';

/** Billing interval for hosted plans (I-2360). */
export type BillingInterval = 'month' | 'year';

/** The subscription's own status, Polar's words (docs/interfaces/api.md GET /billing). */
export type SubscriptionStatus = 'trialing' | 'active' | 'past_due' | 'paused' | 'canceled';

/** `detail.reason` of a `payment_required` refusal (api.md "Usage and billing"). */
export type PaymentRequiredReason =
	| 'subscription_required'
	| 'plan_limit'
	| 'disk_limit'
	| 'egress_limit'
	| 'past_due'
	| 'suspended';

export type ErrorCode =
	| 'unauthenticated'
	| 'forbidden'
	| 'not_found'
	| 'invalid'
	| 'conflict'
	| 'payment_required'
	| 'capacity'
	| 'waitlisted'
	| 'rate_limited'
	| 'internal'
	| 'billing_disabled'
	// A Nix file sent to an Ubuntu machine, and a config change made over a
	// newer revision than the client loaded (api.md, I-1462, I-1528).
	| 'nix_config_retired'
	| 'menu_stale'
	// The browser view's own refusals (DECISIONS I-1216, api.md).
	| 'view_expired'
	| 'view_busy'
	| 'view_budget'
	| 'view_capacity'
	| 'unavailable'
	// Polar failed a checkout (DECISIONS I-1928, api.md), with a 502.
	| 'payments_down'
	// Connectors' refusals (DECISIONS I-1834, I-1852, I-1862, api.md).
	| 'connector_exists'
	| 'connector_name_reserved'
	| 'connector_check_failed'
	| 'connectors_not_enabled'
	| 'connector_not_allowed'
	| 'connector_broken'
	| 'not_running'
	| 'connector_tokens_live'
	// The account's GitHub mode (DECISIONS I-1872).
	| 'github_not_connected'
	| 'github_mode_off'
	// Hosted workspace proxy & preview refusals (DECISIONS I-2083, I-2087, I-2764).
	| 'workspace_unavailable'
	| 'workspace_dial_failed'
	| 'workspace_busy'
	| 'workspace_capacity'
	| 'workspace_expired'
	| 'machine_not_running'
	| 'preview_unconfigured'
	// Freeze-on-swap and thaw admission refusals (DECISIONS I-2581, I-2582).
	| 'host_busy'
	| 'freeze_refused'
	| 'swap_freeze_failed'
	// BYO S3 snapshot bucket probe refusal (DECISIONS I-3048).
	| 'storage_probe_failed';

export interface ApiErrorBody {
	code: ErrorCode;
	message: string;
	detail?: Record<string, unknown>;
}

/** How machines reach GitHub (DECISIONS I-1872): one per account. */
export type GitHubMode = 'login' | 'app' | 'none';

export interface Me {
	/** What a new machine runs (I-1762): its agents follow it. */
	new_machine_runtime?: GuestRuntime;
	id: string;
	handle: string;
	email: string;
	/** null for an account that signed up with email and never linked GitHub. */
	github_login: string | null;
	tz: string;
	created_at: string;
	billing: {
		status: BillingStatus;
		plan: PlanId | null;
		billing_interval?: BillingInterval | null;
		seats: number;
		period_end: string | null;
		trial_end: string | null;
		cancel_at: string | null;
		/** Whether a subscription exists; kept one release (I-289). */
		has_card: boolean;
		/** Always 0 since I-289; kept one release. */
		trial_credit_cents: number;
		/** The Own hardware trial (I-1814); absent from an older api. */
		own_trial?: OwnTrial;
		/** Hosted trial pass or cardless cloud trial (I-2111, I-2361); active or most recently ended, or null. */
		pass?: PassGrant | null;
		/** Cardless 7-day Cloud Solo trial eligibility (I-2361); absent from an older api. */
		cloud_trial?: CloudTrialStatus | null;
	};
	limits: {
		projects: number;
		xl: number;
		memory_gb: number;
		disk_gb: number;
		egress_gb: number;
		/** How many hosts of their own the account may register (I-1364);
		 *  absent from an api older than it. */
		hosts?: number;
	};
	notify?: {
		email: boolean;
		ntfy_url: string | null;
		/** The Google Chat channel (I-692): the webhook's space and when
		 * Google refused it. The webhook URL itself is never sent back. */
		gchat?: { space: string; broken_at: string | null } | null;
		/**
		 * The Slack app (ENG-291): the workspace it was added to, the
		 * channel messages go to (null: a direct message to the Slack user
		 * who added it) and when Slack stopped accepting them. The bot
		 * token is never sent back. Absent from an api before it.
		 */
		slack?: SlackConnection | null;
		/**
		 * Browser notifications (I-1926): the key a browser subscribes
		 * with and the browsers that have them on, newest first. null when
		 * the server has no VAPID key; absent from an api before it.
		 */
		push?: { public_key: string; devices: PushDevice[] } | null;
	};
	/**
	 * The account's GitHub answer (I-1340, I-1342, I-1872). Absent from
	 * an api before it, which means the laptops copy the gh login as
	 * they always have.
	 */
	github?: {
		/** How machines reach GitHub: the laptop's gh login, repose's
		 * GitHub App acting as the user, or neither. Absent from an api
		 * before I-1872; login_copy then decides. */
		mode?: GitHubMode;
		/** Whether App mode gives each machine its own repository
		 * without asking (I-1908). Absent from an api before it: on. */
		automatic?: boolean;
		/** mode === 'login', kept for one release. A laptop that has
		 * turned the copy off stays off whatever this says. */
		login_copy: boolean;
		/** What GitHub said about the account's GH_TOKEN when it was
		 * stored, null when it said nothing or the secret is gone. */
		token_expires_at: string | null;
	};
	/** The place on the waitlist while the user holds one (I-269, I-290). */
	waitlist?: WaitlistPlace | null;
}

/** The user's place on the waitlist (I-290): invited_at and hold_until are
 * set once a seat is held for them, for 72 hours. */
export interface WaitlistPlace {
	position: number;
	joined_at: string;
	invited_at?: string | null;
	hold_until?: string | null;
}

/** GET /billing's subscription, null without one. */
export interface Subscription {
	plan: PlanId;
	status: SubscriptionStatus;
	seats: number;
	/** Recurring price Polar charges for this subscription in cents, honoring legacy prices (I-2358). */
	price_cents?: number;
	/** Billing interval for this subscription: month or year (I-2360). */
	billing_interval?: BillingInterval;
	period_start: string;
	period_end: string;
	next_billed_at: string | null;
	trial_end: string | null;
	cancel_at: string | null;
	scheduled_plan: PlanId | null;
	/** Scheduled billing interval at period_end, when changing interval (I-2360). */
	scheduled_interval?: BillingInterval | null;
	/** What Polar charges at next_billed_at, in cents (I-497, I-2358). */
	next_charge_cents?: number | null;
	/** When the introductory price ends; null for none or not yet fixed (I-497). */
	intro_until?: string | null;
}

/** GET /billing's usage: this monthly usage window's, or the last 30 days without a plan. */
export interface Usage {
	running_gb: number;
	memory_gb: number;
	/** What the projects' volumes hold, the figure the plan's disk counts
	 *  (I-585); absent from an api older than that. */
	disk_held_gb?: number;
	/** The same figure rounded up to a GB, kept one release (I-585). */
	disk_allocated_gb: number;
	disk_gb: number;
	egress_gb: number;
	egress_included_gb: number;
	overage_cents: number;
	projects: number;
	/** The frozen machines' slugs, which running_gb leaves out (I-1934);
	 *  absent from an older api. */
	frozen?: string[];
	/** Monthly usage window start/end (monthly sub-window on annual plans, I-2360). */
	period_start?: string;
	period_end?: string;
}

/** One of GET /billing's plans (docs/PRICING.md). */
export interface Plan {
	id: PlanId;
	name: string;
	price_cents: number;
	/** Annual price billed yearly in cents (20% off monthly); 0 when monthly-only or unconfigured (I-2360). */
	annual_price_cents?: number;
	currency: string;
	trial_days: number;
	seats: number;
	memory_gb: number;
	disk_gb: number;
	egress_gb: number;
	/** How many hosts of their own the plan allows: any number on every plan
	 *  since I-1704 (2147483647; I-1364, I-1594). On Own hardware, the one
	 *  plan with memory_gb 0, memory, disk and egress read 0 and mean "the
	 *  plan caps nothing"; the host's own memory and disk do. */
	hosts?: number;
	/** Whether this plan's seats are free for this user right now. */
	available: boolean;
	/** The introductory price a month and for how many months; 0 for none. */
	intro_price_cents?: number;
	intro_months?: number;
	/** The egress allowance a month while the introductory offer runs; 0 keeps
	 *  egress_gb. */
	intro_egress_gb?: number;
}

export interface Seats {
	total: number;
	held: number;
	free: number;
	waiting: number;
	trial_held?: number;
	trial_total?: number;
}

/** GET /public/seats, no auth: the landing page's count. */
export interface PublicSeats {
	total: number;
	free: number;
	waiting: number;
	/** Places left at Solo's founding price; null when there is no offer (I-672). */
	founding_left: number | null;
}

/** GET /billing (docs/interfaces/api.md "Usage and billing", I-289, I-290). */
export interface Billing {
	subscription: Subscription | null;
	usage: Usage;
	plans: Plan[];
	/** Whether this user's checkout of a plan with an introductory price gets it (I-497). */
	intro_eligible?: boolean;
	seats: Seats;
	waitlist: WaitlistPlace | null;
	/** The Own hardware trial (I-1814); absent from an older api. */
	own_trial?: OwnTrial;
	/** Hosted trial pass or cardless cloud trial (I-2111, I-2361); active or most recently ended, or null. */
	pass?: PassGrant | null;
	/** Cardless 7-day Cloud Solo trial eligibility (I-2361); absent from an older api. */
	cloud_trial?: CloudTrialStatus | null;
}

/** A hosted trial pass or cardless Cloud Solo trial on the account (I-2111, I-2361). */
export interface PassGrant {
	plan: 'solo' | 'plus' | 'pro';
	kind?: 'pass' | 'cloud_trial';
	seats: number;
	memory_gb?: number;
	disk_gb?: number;
	egress_gb?: number;
	starts_at: string;
	ends_at: string;
	active: boolean;
}

/** Cardless 7-day Cloud Solo trial eligibility and seat availability (DECISIONS I-2361). */
export interface CloudTrialStatus {
	eligible: boolean;
	reason: string;
	plan: 'solo' | 'plus' | 'pro';
	days: number;
	memory_gb: number;
	disk_gb: number;
	egress_gb: number;
	seats_available: boolean;
	card_available: boolean;
}

/** GET /public/passes/{code}, without a token: public preview for /try/{code}. */
export interface PublicPass {
	code: string;
	status: 'available' | 'exhausted' | 'expired' | 'revoked' | 'not_found';
	plan?: 'solo' | 'plus' | 'pro';
	plan_name?: string;
	days?: number;
	memory_gb?: number;
	disk_gb?: number;
	egress_gb?: number;
}

/** The Own hardware trial (I-1814): 14 days with no card, once per
 *  account; ends_at is null until the account's first host starts it. */
export interface OwnTrial {
	days: number;
	ends_at: string | null;
}

/** POST /billing/checkout's answer: Polar's hosted checkout, where the browser goes (I-604). */
export interface Checkout {
	url: string;
}

export interface AgentSignal {
	agent: string;
	window: string;
	state: string;
	/**
	 * An opaque id for the agent, never a process number, or its terminal (I-1676). An agent outside any
	 * terminal repose can see (Claude Desktop's) has an id and an empty
	 * window and terminal. An older api sends neither.
	 */
	agent_id?: string;
	/** `tmux:<window>`, `herdr:<key>`, or empty for no terminal. */
	terminal?: string;
	/**
	 * For an agent with no terminal only (I-1784): when its process
	 * started, from the machine's clock, and whether the machine can post
	 * a message to its inbox (I-1766). An older api sends neither.
	 */
	started_at?: string;
	inbox?: boolean;
}

/** Whether an agent runs outside any terminal repose can see (I-1676). */
export function noTerminal(a: AgentSignal): boolean {
	return !a.window && !!a.agent_id;
}

export interface Signals {
	ssh_sessions: number;
	tmux_clients: number;
	agents: AgentSignal[];
	/** False when the newest sample found the environment's agent not answering (I-157). */
	guestd_ok?: boolean;
}

export interface Project {
	id: string;
	name: string;
	slug: string;
	remote_url: string;
	class: SizeClass;
	state: GuestState;
	/** True while an explicit or swap freeze op is in flight (DECISIONS I-2587). */
	freezing?: boolean;
	host_id?: string;
	/** The name the account gave the host it is on, for a host of its own
	 * only (I-1392); a host repose runs has host_id alone. */
	host_name?: string;
	/** False for a machine on a host of the account's own: it shares that
	 * host's memory and cores and has no size, so `class` says nothing
	 * (I-1630, I-1632). Absent from an older api, which means sized. */
	sized?: boolean;
	/** Memory the running machine uses, as it sees it, from the newest
	 * sample (I-1632); absent when it is not running or not sampled yet. */
	mem_used_bytes?: number;
	guest_ip?: string;
	agent_default: string;
	hold_base_updates: boolean;
	base_version: string;
	config_revision_id: string;
	volume_bytes: number;
	/** The volume's allocated blocks, which keep a deleted file's blocks
	 * until the daily fstrim; not shown (I-567, I-585). */
	disk_used_bytes?: number;
	/** The guest's root filesystem from the newest sample (I-567); absent
	 * from a guest older than it or one that did not answer. */
	root_used_bytes?: number;
	root_size_bytes?: number;
	created_at: string;
	started_at?: string;
	signals?: Signals;
	cost_today_cents: number;
	cost_month_cents: number;
	last_snapshot_at?: string;
	/** The last failed op's "code: sentence" (I-159); null once an op succeeds. */
	last_error?: string | null;
	host_unreachable?: boolean;
	/** Set while it has run a day with no SSH session and no agent working
	 * (I-262). hourly_cents is 0 since plans (I-289) and is not shown. */
	idle?: { since: string; hourly_cents: number };
	/** Set while the machine rests: nobody is using it, so its cores are
	 * stopped and every process is held (I-818). A marker on `running`,
	 * never a state of its own. `tier` (I-1818) is `paused` while its
	 * memory is held, `frozen` once its memory is saved to disk and its
	 * RAM given back; absent from an older api, read as paused. */
	resting?: {
		since: string;
		tier?: 'paused' | 'frozen';
		/** On a Mac, a machine resting as a save that the locked Mac cannot
		 * read: it wakes once its user unlocks it (I-1682). */
		waits_for?: 'unlock' | 'login';
		/** Why a machine resting paused past the freeze line stays paused (I-2022). */
		not_frozen?:
			| 'webhook'
			| 'no_key'
			| 'no_tpm'
			| 'no_tools'
			| 'off'
			| 'too_large'
			| 'no_room'
			| 'failed';
	} | null;
	/** Set while a running machine's guestd has not answered for about
	 * three minutes (I-1652): hung, its memory full or its kernel stuck.
	 * A Start restarts it, which loses what is in its memory. */
	not_answering?: { since: string } | null;
	/** Set while a machine on a Mac host is parked and
	 * waits for the Mac's user to log in: its memory is kept and it runs
	 * again at the login (I-1672). Never with not_answering. */
	parked?: { since: string; waits_for: string } | null;
	/** Set while the project's create waits for a host of the account's
	 * own to finish installing (I-1700): the machine starts there once it
	 * registers. `provider` is `mac` for a Mac added from that Mac. */
	waiting_for_host?: { name: string; provider: string; hosted_allowed?: boolean } | null;
	/** How much of the machine's Ubuntu is on its host while its create or
	 * start waits for the download (I-2677). Absent on a host that has it. */
	base_download?: { percent: number } | null;
	/** On a running machine of a host that sizes each start (a Mac), the
	 * size its VM got and its size with the host to itself (I-1680). */
	vm?: {
		vcpus: number;
		mem_bytes: number;
		full_vcpus: number;
		full_mem_bytes: number;
		sized_down: boolean;
	} | null;
	/** The running machine could look up no name (I-2680). Absent otherwise. */
	names_failed?: boolean;
	/** The machine never rests while idle, paused or frozen (I-818, I-826, I-1818); the switch
	 * is on its Config page. Absent from an older api, which means off. */
	keep_awake?: boolean;
	/** Set while the project is temporary (`repose run --temp`, I-347): it is
	 * destroyed with no snapshot once this has passed. */
	expires_at?: string;
	/** The account's machine.nix is kept off this machine (I-490). */
	personal_opt_out?: boolean;
	/** What runs the machine's terminals from its next start (I-502).
	 * Absent from an older api, which means tmux. */
	multiplexer?: 'tmux' | 'herdr';
	/** Where the machine goes when it is placed (I-1366): `own` is a
	 * host this account owns when it owns any and the hosted fleet when
	 * it owns none, `hosted` the fleet whatever it owns. Absent from an
	 * older api, which means own. */
	placement?: Placement;
	/** What the machine boots, for life (I-1462): `nix`, or `erofs`, the
	 * Ubuntu base configured by the menu alone. Absent from an older api,
	 * which means nix. */
	guest_runtime?: GuestRuntime;
	/** erofs only: the newer base the machine boots at its next start
	 * (I-1462); null otherwise. */
	pending_base_version?: string | null;
	/** The checkout's name under /home/dev as the CLI last found it
	 * (I-1610): "" when the machine has none, null until a CLI has said.
	 * Absent from an older api, which means unknown. */
	checkout?: string | null;
	/** Opt-in Apple Silicon GPU passthrough on owned macOS 27+ Macs (I-2808). */
	gpu?: boolean;
}

export type GuestRuntime = 'nix' | 'erofs';

export type Placement = 'own' | 'hosted';

/** Whether a Linux host of the account saves machines' memory to its disk
 * (I-2722): on, or why not, the owner's choice, and whether its wrapping key
 * is sealed to a TPM 2.0. */
export interface HostFreeze {
	state: 'on' | 'off' | 'no_tpm' | 'no_tools' | 'no_key';
	choice?: 'on' | 'off';
	tpm?: boolean;
}

/** Whether an Apple Silicon Mac host serves account-wide Workspace voice
 * dictation via pinned headless Hex (DECISIONS I-2819). */
export interface HostVoice {
	state: 'off' | 'installing' | 'on' | 'no_room' | 'error';
	choice?: 'on' | 'off';
	model?: string;
	ready: boolean;
}

/** GET /v1/voice/status account-wide response (DECISIONS I-2819, I-2822). */
export interface AccountVoiceStatus {
	available: boolean;
	ready: boolean;
	state?: string;
	preload_eligible?: boolean;
	backend?: string;
	model?: string;
	language?: string;
	host_id?: string;
	host_name?: string;
	host_label?: string;
}

/** POST /v1/voice/warm response (DECISIONS I-2819). */
export interface AccountVoiceWarmResult {
	ready: boolean;
	model: string;
	warm_ms: number;
	host_id?: string;
	host_name?: string;
	host_label?: string;
}

/** POST /v1/voice/transcribe response (DECISIONS I-2819). */
export interface AccountVoiceTranscribeResult {
	transcript: string;
	duration_ms: number;
	inference_ms: number;
	backend: string;
	model: string;
	host_id?: string;
	host_name?: string;
	host_label?: string;
}

/**
 * One host the account owns, of GET /hosts (DECISIONS I-1366): a machine
 * of their own that runs their projects and nobody else's. `mem_bytes`,
 * `vcpus` and `cores` are 0 and `arch`, `last_heartbeat_at` and
 * `registered_at` are absent until it registers. `join_token` and
 * `install` come on the POST answer alone.
 */
export interface OwnedHost {
	id: string;
	name: string;
	state: HostState;
	provider?: string;
	arch?: string;
	mem_bytes: number;
	vcpus: number;
	cores: number;
	/** The account's live projects placed on it. */
	projects: number;
	/** Those of them in a state that holds memory. */
	running_projects: number;
	/** What a host whose hostd shares it last reported free (I-1654); a
	 * machine starts there at 1 GB free (I-1630). */
	free_mem_bytes?: number;
	/** A Mac that swaps for want of memory, and the machine that holds the
	 * most of it, or what the Mac's other programs hold when that is more
	 * (I-2698). */
	memory_short?: { most_held_by?: string; most_held_bytes?: number; other_programs_bytes?: number };
	/** On a Mac, the machines its cores run at once (I-1640, I-1654). */
	running_limit?: number;
	/** Snapshots kept on its disk, which removing it deletes (I-1542). */
	snapshots?: number;
	/** True when the account configured BYO S3 off-host snapshot storage (I-3048). */
	has_remote_storage?: boolean;
	/** A Mac that parks its machines before a restart, so Restart keeps
	 * their memory (I-1690). */
	can_restart?: boolean;
	/** The host's reported hostd version (I-2065). */
	hostd_version?: string;
	/** The last update the host's updater recorded (I-2065). */
	last_update?: HostUpdateReport;
	/** When the owner's update hold ends, while active (I-2066). */
	update_hold_until?: string;
	/** Whether a Linux host saves machines' memory to its disk, or why not,
	 * and the owner's choice (I-2722). Absent on a Mac and an older hostd. */
	freeze?: HostFreeze;
	/** Whether an Apple Silicon Mac host runs opt-in Hex voice dictation
	 * across all Workspace threads (I-2819). Absent on non-Mac or older hostd. */
	voice?: HostVoice;
	/** Total bytes in the host's guest disk pool, once reported (I-1992). */
	disk_bytes?: number;
	/** Free bytes left in the host's guest disk pool, once reported (I-1992). */
	disk_free_bytes?: number;
	/** True when the host's disk pool is nearly full and a destroy may skip its final snapshot (I-1994). */
	snapshot_at_risk?: boolean;
	/** True when this owned Apple Silicon Mac runs macOS 27+ and supports `--gpu` (I-2808). */
	gpu?: boolean;
	/** On a Mac host, what its running machines leave of
	 * the memory it gives its machines (I-1690 amendment). */
	room_bytes?: number;
	/** Set between a restart through repose and the return of its
	 * machines (I-1690 amendment). */
	restarting_since?: string;
	last_heartbeat_at?: string;
	registered_at?: string;
	created_at: string;
	/** The POST answer alone carries these three. */
	join_token?: string;
	join_token_expires_at?: string;
	/**
	 * What to do with the host (DECISIONS I-1366, I-1380). `command` is
	 * the whole line to run on the machine, from the deployment's
	 * `host_install_command`, and is `""` until an operator records one
	 * — which is every deployment today, so the fallback is the normal
	 * case. `argument` is the join bundle `repose host add --join`
	 * takes: the token and, where the deployment has a hub, the
	 * WireGuard material the machine needs before it can reach the api
	 * at all. The bare `join_token` is neither of these and is an input
	 * to the api rather than something a user runs.
	 */
	install?: { command: string; argument?: string; url: string };
}

/** One host's last hostd update outcome (GET /hosts, I-2065). */
export interface HostUpdateReport {
	outcome: 'updated' | 'rolled_back' | 'selftest_failed';
	version?: string;
	from?: string;
	at: string;
}

/** GET/PUT/DELETE /hosts/storage: optional BYO S3 bucket for owned-host snapshots (I-3048). */
export interface HostStorage {
	configured: boolean;
	bucket?: string;
	region?: string;
	endpoint?: string;
	prefix?: string;
	disable_sse?: boolean;
	access_key_hint?: string;
	updated_at?: string;
}

/** PUT /hosts/storage request body (I-3048). */
export interface PutHostStorageRequest {
	bucket: string;
	region: string;
	endpoint?: string;
	prefix?: string;
	access_key_id: string;
	secret_access_key: string;
	disable_sse?: boolean;
}

/** hosts.state: `registering` is minted and never used, `unreachable` is
 * 90 seconds without a heartbeat, which for a machine at home is
 * switched off. */
export type HostState = 'registering' | 'ready' | 'draining' | 'unreachable' | 'retired' | 'lost';

/**
 * POST /projects/:id/browser/view (DECISIONS I-1216): the answer to a
 * mint. The ticket itself is in the cookie the answer sets, and there is
 * no password in the body on this path: the guest's own never leaves the
 * edge. `resting` is a machine whose cores are stopped that this mint did
 * not wake, because one was woken for it inside the last ten minutes.
 */
export interface ViewTicket {
	expires_at: string;
	stream_path: string;
	resting: boolean;
}

/** GET /projects/destroyed (I-167): a destroyed project that can still be restored. */
export interface DestroyedProject {
	id: string;
	name: string;
	slug: string;
	class: SizeClass;
	remote_url?: string | null;
	volume_bytes: number;
	destroyed_at: string;
	/** Whether a restore can take the old name (no live project holds it). */
	name_free: boolean;
	restorable_until?: string | null;
	/** Its snapshot went with a removed host of the account's own (I-1542). */
	gone_with_host?: string | null;
	snapshot: Snapshot;
	/** False for one that ran on a host of the account's own, where a
	 * machine has no size (I-1654). Absent from an older api: sized. */
	sized?: boolean;
}

/** POST /projects/restore's answer (I-167). */
/** Source project items that stay behind on a restore as a new project (I-2032). */
export interface NotRestored {
	secrets: string[];
	triggers: string[];
}

export interface RestoreResult {
	op_id: string;
	project_id: string;
	name: string;
	slug: string;
	snapshot_id: string;
	snapshot_created_at: string;
	from_project_id: string;
	not_restored?: NotRestored;
}

/** A host op (GET /hosts/:id/ops/:op_id, I-1690): a restart's answer. */
export interface HostOp {
	state: 'pending' | 'running' | 'done' | 'error';
	error?: { code: string; message: string } | string;
	result?: { parked?: number; not_parked?: string[]; restarting?: boolean; park_ms?: number };
}

export interface OpStatus {
	state: 'pending' | 'running' | 'done' | 'error';
	error?: string;
	log_url?: string;
	/** What the op left: an agent op's (and a create's that started one)
	 * `agent`, `window` and `existed`, `agent_error` when the create's
	 * agent did not start (I-1702), `warning` on a start fallback (I-590),
	 * or `snapshot_skipped` on a full-pool owned destroy (I-1994). */
	result?: {
		agent?: string;
		window?: string;
		existed?: boolean;
		agent_error?: string;
		warning?: { code: string; message: string };
		snapshot_skipped?: string;
	};
}

/** One menu item (docs/interfaces/api.md "MenuSelection"): a catalog entry
 * with its enum options, or any nixpkgs package by attribute path
 * (DECISIONS I-220). */
export type MenuItem = { id: string; options?: Record<string, string> } | { package: string };

export type MenuSelection = MenuItem[];

export interface Config {
	revision_id: string;
	fragment: string;
	menu?: MenuSelection | null;
	base_version: string;
	applied_at?: string;
	/** The machine.nix text the active revision carries, '' for none (I-490). */
	personal?: string;
}

/** GET /me/config: the account's machine.nix (I-490). */
export interface PersonalConfig {
	revision_id: string | null;
	fragment: string;
	created_at: string | null;
	source: 'cli' | 'dashboard' | null;
	opted_out?: string[];
}

/** One project a machine.nix save reached. */
export interface PersonalChange {
	project_id: string;
	slug: string;
	revision_id: string;
	op_id?: string;
	merged?: boolean;
	running: boolean;
}

export interface PutPersonalResult extends PersonalConfig {
	projects: PersonalChange[];
	unchanged?: boolean;
}

export interface Revision {
	revision_id: string;
	created_at: string;
	status: 'building' | 'applied' | 'failed';
	error?: string;
}

/** One delivery a provider made to a webhook route (DECISIONS I-1110). */
export interface WebhookDelivery {
	at: string;
	status: number;
	outcome: string;
	duration_ms: number;
	bytes_in: number;
	bytes_out: number;
}

/** A project's public webhook route. `url` carries the route's token. */
export interface WebhookRoute {
	route_id: string;
	name: string;
	port: number;
	path: string;
	allow_start: boolean;
	/** The trigger that owns this route, absent for a route of the user's own (I-1250). */
	trigger?: string;
	url: string;
	created_at: string;
	updated_at: string;
	last_delivery?: WebhookDelivery;
	deliveries?: WebhookDelivery[];
}

// Triggers (DECISIONS I-1248..I-1262): an event or a time starts an
// agent session on the machine. `prompt_path` is a path in the machine;
// the prompt's text and every payload stay there and never reach the
// api, which is why neither is in these shapes.
export interface TriggerRun {
	run_id: string;
	trigger_id?: string;
	trigger: string;
	source: 'route' | 'clock' | 'hand';
	state: 'queued' | 'working' | 'done' | 'failed' | 'timeout' | 'skipped';
	/** Whether this run uses the agent's headless one-shot form (I-2782). */
	headless?: boolean;
	reason?: string;
	summary?: string;
	/** The agent's `--link URL --label TEXT` (I-931), as an event's. */
	link?: AgentLink;
	window?: string;
	dedupe_key?: string;
	/** On a duplicate skip: the run that first let this event in (I-1898). */
	duplicate_of?: string;
	/** On a run started with an earlier run's event: that run (I-1898). */
	replay_of?: string;
	payload_bytes: number;
	payload_kept: boolean;
	/** Above 1 on a row that stands for several refusals in one hour. */
	skips?: number;
	started_machine: boolean;
	started_at?: string;
	finished_at?: string;
	created_at: string;
}

export interface Trigger {
	trigger_id: string;
	name: string;
	kind: 'route' | 'schedule';
	route?: { name: string; url: string };
	spec?: string;
	zone?: string;
	next_at?: string;
	prompt_path: string;
	workdir: string;
	agent?: string;
	timeout_s: number;
	concurrency: number;
	gate?: string;
	dedupe?: string;
	notify: 'failed' | 'never';
	enabled: boolean;
	allow_start: boolean;
	stop_after: boolean;
	catch_up: boolean;
	/** Runs the agent's one-shot form (I-1941). Absent from an older api. */
	headless?: boolean;
	created_at: string;
	updated_at: string;
	last_run?: TriggerRun;
	runs?: TriggerRun[];
}

export interface SecretMeta {
	name: string;
	created_at: string;
	updated_at: string;
}

/** One row of GET /me/tokens (DECISIONS I-1314): everything but the token. */
export interface ApiToken {
	id: string;
	name: string;
	prefix: string;
	scopes: TokenScope[];
	project: { id: string; slug: string | null } | null;
	expires_at: string;
	created_at: string;
	last_used_at: string | null;
	revoked_at: string | null;
	/** Set on the create answer only. */
	token?: string;
}

export type TokenScope = 'read' | 'projects' | 'config' | 'secrets' | 'triggers' | 'agents';

/** The six scopes and one line each, the api's tokens.Means word for word. */
export const TOKEN_SCOPES: { name: TokenScope; means: string }[] = [
	{
		name: 'read',
		means: "every project's status, events, questions, triggers and settings"
	},
	{ name: 'projects', means: 'create, start, stop, resize, snapshot, restore and remove projects' },
	{ name: 'config', means: "change a project's config" },
	{ name: 'secrets', means: 'set and remove secrets (never read a value)' },
	{ name: 'triggers', means: 'make, change, fire and remove triggers and webhook routes' },
	{ name: 'agents', means: 'message an agent and answer its questions' }
];

/** POST /me/tokens. */
export interface CreateTokenRequest {
	name: string;
	scopes: TokenScope[];
	project_id?: string;
	expires_in_days?: number;
}

/** PUT /me/secrets/:name: the running machines that got it now, and the
 * projects whose own secret of that name wins (I-697). */
export interface AccountSecretPut {
	name: string;
	pushed: number;
	overridden_by: string[];
}

/** One bucket of GET /projects/:id/samples (api.md, I-492, I-493). */
export interface SamplePoint {
	ts: string;
	/** Share of the class's vCPUs used, 0 to 1. */
	cpu: number;
	/** Memory in use as the guest sees it; null from a guest older than I-493. */
	mem_used_bytes: number | null;
	/** Share of the time a task in the guest waited for a vCPU; null as above. */
	cpu_pressure: number | null;
	/** Share of the time the machine waited for a host CPU. */
	host_cpu_wait: number;
	disk_used_bytes: number;
}

export type SampleWindow = '1h' | '24h' | '7d';

export interface Samples {
	window: SampleWindow;
	step_s: number;
	vcpus: number;
	memory_bytes: number;
	points: SamplePoint[];
	procs: { comm: string; cpu_s: number; rss_max_bytes: number }[];
}

export interface Snapshot {
	id: string;
	created_at: string;
	bytes: number;
	reason: string;
	expires_at?: string | null;
	/** The account's own host it was kept on when that host was removed,
	 * which deleted it (I-1542); null otherwise and from an older api. */
	gone_with_host?: string | null;
}

export interface ProjectEvent {
	id: string;
	ts: string;
	kind: string;
	agent?: string;
	/** The tmux window the agent ran in, when the event names one. */
	window?: string;
	/** The agent with no terminal it came from (I-1784). */
	agent_id?: string;
	summary: string;
	/** Who raised it: `api` for repose's own notices, `host` or `http`
	 * for a machine's (api.md's events route). */
	source?: string;
	/** The agent's `--link URL --label TEXT` (I-931). */
	link?: AgentLink;
	/**
	 * Each channel's outcome: a send time, `dropped: resolved`, or a failure.
	 * The row says so only when nothing went out (I-1280).
	 */
	delivered?: Record<string, string>;
}

/** One page of events and, from an api with I-662, how many match in all. */
export interface EventsPage {
	events: ProjectEvent[];
	total?: number;
}

/** A repose-ask question (docs/interfaces/api.md "Questions", I-245). */
export type QuestionState = 'pending' | 'answered' | 'cancelled' | 'expired' | 'no_channel';

export type QuestionVia =
	| 'dashboard'
	| 'cli'
	| 'ntfy'
	| 'email'
	| 'gchat'
	| 'slack'
	| 'terminal'
	| 'agent'
	| 'token';

/** One browser with notifications on (GET /me notify.push.devices). */
export interface PushDevice {
	id: string;
	/** A few words naming the browser: "Chrome on macOS". */
	label: string;
	created_at: string;
	/** sha256 of the endpoint, first 8 bytes in hex: finds this browser's row. */
	endpoint_hash: string;
}

/** The Slack app on an account (GET /me notify.slack). */
export interface SlackConnection {
	workspace: string;
	team_id: string;
	channel: { id: string; name: string } | null;
	broken_at: string | null;
}

/** A channel the Slack app can post to (GET /me/slack/channels). */
export interface SlackChannel {
	id: string;
	name: string;
	private: boolean;
}

export interface Question {
	id: string;
	project_id: string;
	project: string;
	agent: string;
	window?: string;
	text: string;
	options: string[];
	state: QuestionState;
	answer: string | null;
	/**
	 * Where it was answered or closed: `terminal` is an answer typed to the
	 * agent itself (state answered, answer null), `agent` a withdrawal by
	 * the agent (state cancelled), I-690; `gchat` is Google Chat, I-692;
	 * `slack` is a button in Slack.
	 */
	answered_via: QuestionVia | null;
	created_at: string;
	expires_at: string;
	answered_at: string | null;
	/**
	 * The named secret the question asks for (`repose-ask --secret`, I-929).
	 * Its answer is the value, stored as that secret, never in `answer`.
	 */
	secret?: string;
	/** The agent's `--link URL --label TEXT` (I-931). */
	link?: AgentLink;
	/**
	 * A `repose-ask --grant` (I-1852): the connector, scope and duration the
	 * agent asks for. Its answer is Grant or Deny, one tap anywhere; a
	 * scope with confirm true is granted only here, on the dashboard (I-1876).
	 */
	grant?: QuestionGrant;
}

/** What a grant question asks for (docs/interfaces/api.md "Questions"). */
export interface QuestionGrant {
	connector_id: string;
	connector: string;
	kind: string;
	scope: string;
	scope_description?: string;
	duration_s: number;
	confirm?: boolean;
	/** !confirm, kept one release. */
	repeat: boolean;
	recent_grants: number;
	/** The one repository a GitHub grant reaches, owner/repo (I-1882). */
	repo?: string;
	/** With no repo: how many repositories it reaches. */
	repos?: number;
	/** Existing live grant scope this ask replaces, if any. */
	live_scope?: string;
	/** Existing live grant expiry, if any. */
	live_until?: string;
}

/** A connector kind's connect form (GET /connectors/kinds, I-1834). */
export interface ConnectorKind {
	kind: string;
	title: string;
	method: 'relay' | 'mint' | 'federate';
	has_token: boolean;
	has_narrow?: boolean;
	inputs: {
		name: string;
		label: string;
		required: boolean;
		kind: 'url' | 'arn' | 'id' | 'text';
		scope?: string;
		default?: string;
		auto?: boolean;
	}[];
	scopes: ConnectorScope[];
	warning?: string;
	steps: string[];
}

export interface ConnectorScope {
	name: string;
	description: string;
	ready: boolean;
	/** A federated scope's `sub`, which the provider's trust names (I-1854). */
	sub?: string;
}

export interface ConnectorStanding {
	project_id: string;
	scope: string;
	max_duration_s: number;
	/** The project is off the connector's list: not given until ticked back. */
	paused?: boolean;
}

/** A connector of the account (GET /me/connectors). It carries no token. */
export interface Connector {
	id: string;
	name: string;
	kind: string;
	title: string;
	method: 'relay' | 'mint' | 'federate';
	inputs: Record<string, string>;
	has_token: boolean;
	status: 'ok' | 'expiring' | 'broken';
	status_reason?: string;
	status_at: string;
	checked_at?: string;
	env_default: boolean;
	/** Empty: every project may use it. */
	projects: string[];
	standing: ConnectorStanding[];
	scopes: ConnectorScope[];
	upstream_mcp?: string;
	tools: string[];
	live_grants: number;
	/** The kind sets environment variables, so the env default means something. */
	has_env?: boolean;
	/** What to do next when it is not working, in a sentence. */
	next?: string;
	/** A GitHub connector's repositories; push false is read only. */
	repositories?: { name: string; push: boolean; private?: boolean }[];
	created_at: string;
	/** The provider's MCP server did not answer at the last check (a Coolify with MCP off): machines get no MCP entry for it. */
	mcp_off?: boolean;
	/** Extend a live grant when an agent asks for more time at a covered scope. */
	auto_extend?: boolean;
	/** Approve safe read-only narrow scopes without asking the owner. */
	auto_read?: boolean;
	/** The connector supports narrow scopes. */
	has_narrow?: boolean;
}

/** One repository returned by GET /connectors/github/repos (I-2334). */
export interface GitHubRepoItem {
	name: string;
	owner: string;
	repo: string;
	private: boolean;
	push: boolean;
	default_branch?: string;
	pushed_at?: string;
	size_kb?: number;
	connector: string;
}

/** Paginated response from GET /connectors/github/repos (I-2334). */
export interface GitHubReposPage {
	connected: boolean;
	broken?: boolean;
	automatic: boolean;
	mode: string;
	accounts: string[];
	repositories: GitHubRepoItem[];
	total: number;
	page: number;
	per_page: number;
	has_more: boolean;
	refreshed?: boolean;
	refresh_error?: string;
}

/** A grant of a connector to a project's machine. */
export interface ConnectorGrant {
	id: string;
	connector: string;
	connector_id: string;
	kind: string;
	project_id: string;
	/** The project's name, kept after it is destroyed (I-1884). */
	project: string;
	guest_id: string;
	scope: string;
	state: 'live' | 'pending' | 'ended';
	pending_reason?: string;
	starts_at: string;
	expires_at: string;
	ended_at?: string;
	end_reason?: string;
	granted_via: 'dashboard' | 'link' | 'cli' | 'standing' | 'automatic';
}

/** A connector as a project's machine has it (GET /projects/:id/connectors). */
export interface ProjectConnector {
	name: string;
	kind: string;
	title: string;
	state: 'ok' | 'broken' | 'not_on_this_host';
	grant: 'none' | 'pending' | 'live';
	scope?: string;
	expires_at?: string;
	scopes: string[];
	status_reason?: string;
	method?: string;
}

/** A federated connector's setup at the provider (GET /me/connectors/:name/setup). */
export interface ConnectorSetup {
	issuer: string;
	audience: string;
	scopes: {
		name: string;
		sub: string;
		role_name?: string;
		policy?: string;
		/** Azure: the identity whose federated credential names `sub`. */
		client_id?: string;
		/** Azure: that federated credential, as `az` takes it. */
		credential?: string;
		/** GCP: the principal the scope's roles are granted to. */
		principal?: string;
	}[];
	template?: string;
	console_url?: string;
	/** Azure, GCP: the setup as CLI commands, titled `commands_title`. */
	commands?: string;
	commands_title?: string;
	/** Azure UAMI onboarding (DECISIONS I-2357). */
	deploy_url?: string;
	deploy_rg_url?: string;
	template_rg?: string;
	cloud_shell_url?: string;
	cloud_shell_script?: string;
	callback_url?: string;
	cli_command?: string;
}

/**
 * A message the owner typed for a project's agent (docs/interfaces/api.md
 * "Messages for an agent", DECISIONS I-1144). `text` is tenant content:
 * shown to the owner, typed into the agent's terminal, never logged.
 * `window` is the agent window the machine resolved it to, as `repose ps`
 * names it. `delivered` means the text is in the agent's terminal now;
 * `waiting` means the agent was mid-turn and the machine types it in at
 * the end of the turn. One message waits per window, so a second while
 * one waits answers `replaced: true` and the earlier row moves to
 * `replaced`.
 */
export interface Say {
	id: string;
	project_id: string;
	window: string;
	text: string;
	sender?: string;
	state: 'delivered' | 'waiting' | 'replaced' | 'failed';
	replaced?: boolean;
	/** The agent with no terminal it was sent to (I-1784). */
	agent_id?: string;
	/**
	 * On a failed message (I-1784): why, as POST /say's detail.reason
	 * names it or `not_prompted` for one dropped at the end of a turn,
	 * and the machine's sentence where it names the window or the dialog.
	 * An older api sends neither.
	 */
	reason?: string;
	detail?: string;
	created_at: string;
}

export interface UsageRow {
	guest_hours: Partial<Record<SizeClass, number>>;
	gb_months: number;
	egress_gb: number;
	cost_cents: number;
}

/** One element of GET /billing/invoices: a Polar order (I-604). */
export interface Invoice {
	id: string;
	number?: string | null;
	/** Polar's order status: `paid`, `pending`, `refunded`, `partially_refunded`. */
	status: string;
	currency: string;
	amount_cents: number;
	subtotal_cents: number;
	tax_cents: number;
	created_at: string;
	period_start: string;
	period_end: string;
	hosted_url?: string | null;
	pdf_url?: string | null;
}

export interface Route {
	host_id: string;
	guest_ip: string;
	state: GuestState;
}

/** POST /projects/:id/wake response. */
export interface WakeResult {
	was_resting: boolean;
	wake_ms: number;
	swapped_project_ids?: string[];
	swap_freeze_op_ids?: string[];
}

/** POST /projects/:id/freeze response (DECISIONS I-2581, I-2587). */
export interface FreezeResult {
	op_id?: string;
	state?: string;
	frozen: boolean;
	already_frozen: boolean;
	already_freezing?: boolean;
}

/** Optional swap-freeze body accepted by start, wake, and create (DECISIONS I-2581). */
export interface SwapFreezeOptions {
	swapFreezeProjectIds?: string[];
}

/** One machine holding plan memory inside a plan_limit refusal's detail.holders (DECISIONS I-2581). */
export interface PlanLimitHolder {
	id: string;
	slug: string;
	class: string;
	memory_gb: number;
	state: string;
	resting_tier?: string;
	can_freeze: boolean;
	freeze_reason?: string;
}

/** POST /projects/:id/workspace/stream-ticket response (DECISIONS I-2083). */
export interface WorkspaceStreamTicket {
	ok: boolean;
	events_path: string;
	pty_path: string;
	expires_at: string;
}

/** POST /projects/:id/preview/mint response (DECISIONS I-2087). */
export interface WorkspacePreviewMint {
	url: string;
	token: string;
	expires_at: string;
}

/**
 * One row of a project's Workspace thread index (DECISIONS I-2609): what a
 * sidebar row shows, and nothing a thread contains.
 */
export interface WorkspaceThreadIndexEntry {
	id: string;
	title: string;
	agent: string;
	pinned: boolean;
	settled: boolean;
	updated_at: string;
	created_at?: string;
}

/** A project's saved thread index, as GET /me/workspace-threads lists it. */
export interface ProjectWorkspaceThreads {
	project_id: string;
	slug: string;
	updated_at: string;
	threads: WorkspaceThreadIndexEntry[];
}

/** GET/PUT /me/workspace-state response envelope (DECISIONS I-2349). */
export interface ApiWorkspaceStateEnvelope<TState = unknown> {
	user_id: string;
	revision: number;
	updated_at: string | null;
	state: TState | null;
}

export type GetWorkspaceStateResult<TState = unknown> =
	| { status: 'not_modified'; etag?: string }
	| { status: 'ok'; envelope: ApiWorkspaceStateEnvelope<TState>; etag?: string };

export type PutWorkspaceStateResult<TState = unknown> =
	| { status: 'ok'; envelope: ApiWorkspaceStateEnvelope<TState>; etag?: string }
	| { status: 'conflict'; envelope: ApiWorkspaceStateEnvelope<TState> };
