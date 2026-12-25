// The three plans as the landing and /billing draw them (DECISIONS I-663):
// one shape, so the prerendered landing and the signed-in plan picker
// cannot disagree. The figures are internal/billing/plans.go's and
// docs/PRICING.md's; plans.test.ts parses plans.go and fails when one
// differs. /billing maps the api's plans onto the same shape (fromApi),
// so a figure the api changes shows there without a release of the web.
import type { Plan as ApiPlan, PlanId, Project } from '$lib/api/types';
import { sizeGB } from '$lib/format';
import { frozenSince } from '$lib/frozen';

export type { PlanId };

/**
 * The states that hold a plan's memory: running, and the ones on their
 * way to running. internal/billing/usage.go's `memoryStates` is what
 * refuses a start, so a page that counts any other set shows a figure
 * the api will not honour — /projects counted only `running` and so told
 * the user they had room the api then refused. plans.test.ts parses
 * usage.go and fails when the two differ.
 */
export const MEMORY_STATES: ReadonlySet<Project['state']> = new Set([
	'running',
	'starting',
	'restoring',
	'creating',
	'building'
]);

/** A crashed machine that its host boots again by itself: it is down and
 * keeps its place in the plan (internal/billing ComesBackSQL). */
const comesBack = (p: { state: Project['state']; last_error?: string | null }) =>
	p.state === 'error' && !!p.last_error?.startsWith('machine_crashed:');

/** Whether a machine is holding the plan's memory right now. */
export const holdsMemory = (p: { state: Project['state']; last_error?: string | null }) =>
	MEMORY_STATES.has(p.state) || comesBack(p);

/** Whether a machine counts against the plan's memory: a frozen machine
 * gave its memory back and counts for none, as the api's figure does
 * (internal/billing RunningMemory, I-1934). */
export const holdsPlanMemory = (p: Pick<Project, 'state' | 'resting' | 'last_error'>) =>
	holdsMemory(p) && !frozenSince(p);

export interface PlanFigures {
	id: PlanId;
	name: string;
	/** A month, after any introductory price. */
	priceCents: number;
	/** Annual price billed yearly (20% off monthly); undefined when monthly-only. */
	annualPriceCents?: number;
	trialDays: number;
	/** Seats the plan holds on the fleet: 8 GB each (I-290). */
	seats: number;
	/** Memory that may run at once. */
	memoryGB: number;
	/** Disk the projects may hold. */
	diskGB: number;
	/** Egress a month, after any introductory offer. */
	egressGB: number;
	/**
	 * Hosts of their own the plan allows: any number on every plan since
	 * I-1704 (I-1364, I-1594). On an own-hardware plan the three figures
	 * above are 0 and mean "the plan caps nothing" — the host's own
	 * memory and disk do — so a page draws its own words for them rather
	 * than a meter against zero.
	 */
	hosts?: number;
	/**
	 * The introductory offer, for an account's first subscription (I-497).
	 * `limit` is how many subscriptions may hold it at once; undefined when none.
	 */
	intro?: { priceCents: number; months: number; egressGB: number; limit?: number };
}

/**
 * billing.UnlimitedHosts: the hosts figure of a plan that sells any number
 * (I-1594). A finite number rather than 0 or -1, so `hosts > 0` still
 * reads "allows hosts" and 0 still means none; a page that prints a figure
 * says "any number" for it (hostsPhrase). plans.test.ts holds it to Go's.
 */
export const UNLIMITED_HOSTS = 2147483647;

/** internal/billing/plans.go's Solo, Plus and Pro, in that order (DECISIONS I-2359, I-2360).
 *  Each includes any number of hosts of the user's own (I-1704). */
export const PLANS: PlanFigures[] = [
	{
		id: 'solo',
		name: 'Solo',
		priceCents: 2900,
		annualPriceCents: 27600,
		trialDays: 7,
		seats: 1,
		memoryGB: 8,
		diskGB: 100,
		egressGB: 1000,
		hosts: UNLIMITED_HOSTS
	},
	{
		id: 'plus',
		name: 'Plus',
		priceCents: 5500,
		annualPriceCents: 52800,
		trialDays: 7,
		seats: 2,
		memoryGB: 16,
		diskGB: 250,
		egressGB: 2000,
		hosts: UNLIMITED_HOSTS
	},
	{
		id: 'pro',
		name: 'Pro',
		priceCents: 10900,
		annualPriceCents: 104400,
		trialDays: 7,
		seats: 4,
		memoryGB: 32,
		diskGB: 500,
		egressGB: 4000,
		hosts: UNLIMITED_HOSTS
	}
];

/**
 * The Own hardware plan (internal/billing/plans.go's Own, I-1364): $10 a
 * month for any number of hosts the user owns (I-1594). It is not in PLANS, because it is
 * not one of the three cards: it sells no memory, disk or egress, so
 * every row of a card would be blank. The landing and /docs/billing draw
 * it as a row under them, and /billing draws the api's own copy of it.
 */
export const OWN_HARDWARE: PlanFigures = {
	id: 'own',
	name: 'Own hardware',
	priceCents: 1000,
	trialDays: 0,
	seats: 0,
	memoryGB: 0,
	diskGB: 0,
	egressGB: 0,
	hosts: UNLIMITED_HOSTS
};

/** A hosts figure as the pages say it (billing.HostsPhrase). */
export const hostsPhrase = (n: number) =>
	n >= UNLIMITED_HOSTS ? 'Any number of hosts' : n === 1 ? 'One host' : `${n} hosts`;

/** Whether a plan is the Own hardware product: hosts the user owns and no
 *  memory on the fleet (billing.Plan.OwnHardware). Every plan allows hosts
 *  since I-1704, so the memory is what tells the two kinds apart. The
 *  three cards, the seat count and every meter are the hosted plans'. */
export const isOwnHardware = (p: { hosts?: number; memory_gb?: number; memoryGB?: number }) =>
	(p.hosts ?? 0) > 0 && (p.memory_gb ?? p.memoryGB ?? 0) === 0;

/** The hosted plans of a list: the ones the cards and the meters are for. */
export const hostedPlans = <T extends { hosts?: number; memory_gb?: number; memoryGB?: number }>(
	plans: T[]
) => plans.filter((p) => !isOwnHardware(p));

/** One of GET /billing's plans in the shape the cells draw. */
export function fromApi(p: ApiPlan): PlanFigures {
	const intro =
		p.intro_price_cents && p.intro_months
			? {
					priceCents: p.intro_price_cents,
					months: p.intro_months,
					egressGB: p.intro_egress_gb || p.egress_gb,
					// The api sends no limit; the web's figure is plans.go's.
					limit: PLANS.find((q) => q.id === p.id)?.intro?.limit
				}
			: undefined;
	return {
		id: p.id,
		name: p.name,
		priceCents: p.price_cents,
		...(p.annual_price_cents && p.annual_price_cents > 0
			? { annualPriceCents: p.annual_price_cents }
			: {}),
		trialDays: p.trial_days,
		seats: p.seats,
		memoryGB: p.memory_gb,
		diskGB: p.disk_gb,
		egressGB: p.egress_gb,
		hosts: p.hosts,
		intro
	};
}

/** "8 GB running at once": what a plan sells, in the owner's words (b7f7a97c). */
export function memoryLine(gb: number): string {
	return `${gb} GB running at once`;
}

/** A plan's disk or egress: "100 GB", "1 TB". */
export const planSize = sizeGB;

/** How long an invitation holds a seat, in hours: internal/api/waitlist's
 * HoldDuration, which the api does not send. plans.test.ts parses it. */
export const HOLD_HOURS = 72;

/** The ordinal of a place on the waitlist: "1st", "2nd", "13th", "22nd". */
export function ordinal(n: number): string {
	const mod100 = n % 100;
	if (mod100 >= 11 && mod100 <= 13) return `${n}th`;
	return `${n}${{ 1: 'st', 2: 'nd', 3: 'rd' }[n % 10] ?? 'th'}`;
}
