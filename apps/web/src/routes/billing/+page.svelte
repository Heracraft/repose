<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import {
		getMe,
		getBilling,
		billingCheckout,
		billingActivateCloudTrial,
		billingJoinWaitlist,
		billingChangePlan,
		billingCancel,
		billingResume,
		billingPortal,
		billingInvoices,
		listProjects,
		getUsage
	} from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { reachability } from '$lib/api/reachability.svelte';
	import { billingStore } from '$lib/billing.svelte';
	import { title } from '$lib/title';
	import { trialOffer } from '$lib/components/projects/startOptions';
	import {
		money,
		price,
		gb,
		gbs,
		sizeGB,
		dateOnly,
		dateTime,
		timeUntil
	} from '$lib/format';
	import {
		HOLD_HOURS,
		fromApi,
		isOwnHardware,
		ordinal,
		type PlanFigures
	} from '$lib/plans';
	import { SUPPORT_MAILTO } from '$lib/links';
	import PageShell from '$lib/components/PageShell.svelte';
	import PlanCells from '$lib/components/PlanCells.svelte';
	import OwnHardwarePlan from '$lib/components/OwnHardwarePlan.svelte';
	import Meter from '$lib/components/Meter.svelte';
	import MemoryMeter from '$lib/components/MemoryMeter.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import { focusAfterRender, focusOnMount } from '$lib/focus';
	import type {
		Billing,
		BillingInterval,
		Invoice,
		Me,
		Plan,
		PlanId,
		Project,
		Subscription
	} from '$lib/api/types';

	let me = $state<Me | undefined>(undefined);
	let billing = $state<Billing | undefined>(undefined);
	let billingDisabled = $state(false);
	let loadError = $state<string | undefined>(undefined);
	let invoices = $state<Invoice[]>([]);
	/** The account's projects, for what runs and what is held under the meters. */
	let projects = $state<Project[]>([]);
	/** This period's egress by project, largest first; empty when the api has none. */
	let egressBy = $state<{ id: string; gb: number }[]>([]);
	/** The plan the visitor came for (the landing's "Start Plus" sends ?plan=plus). */
	let wantPlan = $state<PlanId | undefined>(undefined);
	/** Selected billing interval in the plan picker and Change plan drawer (I-2360). */
	let selectedInterval = $state<BillingInterval>('month');

	// When Polar's checkout sends the browser back on ?checkout=done, the
	// subscription is still on its way by webhook: "Setting up your plan"
	// polls until it is there (I-604).
	let settingUp = $state(false);
	let setupTimedOut = $state(false);

	/** The action under way; every other button waits (aria-disabled, I-766). */
	let busy = $state<string | undefined>(undefined);
	let changing = $state(false);
	let changeError = $state<string | undefined>(undefined);
	let confirmCancel = $state(false);

	/** Invoices six to a page, newest first, paged here: Polar's list is short. */
	const INVOICES_PER_PAGE = 6;
	let invoicePage = $state(0);
	let invoicePages = $derived(Math.max(1, Math.ceil(invoices.length / INVOICES_PER_PAGE)));
	let shownInvoices = $derived(
		invoices.slice(invoicePage * INVOICES_PER_PAGE, (invoicePage + 1) * INVOICES_PER_PAGE)
	);

	let sub = $derived(billing?.subscription ?? null);
	let pass = $derived(billing?.pass ?? null);
	let activePass = $derived(
		!sub && !!pass && pass.active && new Date(pass.ends_at).getTime() > Date.now() ? pass : null
	);
	let endedPass = $derived(!sub && !!pass && !activePass ? pass : null);
	let isCloudTrial = $derived(activePass?.kind === 'cloud_trial');
	let endedIsCloudTrial = $derived(endedPass?.kind === 'cloud_trial');
	let cloudTrial = $derived(billing?.cloud_trial ?? me?.billing.cloud_trial ?? null);
	let trialEndingSoon = $derived(
		!!activePass &&
			isCloudTrial &&
			new Date(activePass.ends_at).getTime() - Date.now() <= 48 * 3_600_000
	);
	let passPlan = $derived<Plan | undefined>(
		billing && activePass ? billing.plans.find((p) => p.id === activePass.plan) : undefined
	);
	let plan = $derived<Plan | undefined>(
		billing && sub ? billing.plans.find((p) => p.id === sub.plan) : undefined
	);
	// The cards are the hosted plans; the Own hardware plan is a row of its
	// own, and only where the api lists it (I-1364: it is listed where its
	// Polar product id is configured, so the page follows the api with no
	// flag of its own).
	let figures = $derived<PlanFigures[]>(
		billing ? billing.plans.filter((p) => !isOwnHardware(p)).map(fromApi) : []
	);
	let annualAvailable = $derived(figures.some((f) => (f.annualPriceCents ?? 0) > 0));
	let subInterval = $derived<BillingInterval>(
		sub?.billing_interval === 'year' ? 'year' : 'month'
	);
	let ownApi = $derived<Plan | undefined>(billing?.plans.find(isOwnHardware));
	let own = $derived<PlanFigures | undefined>(ownApi ? fromApi(ownApi) : undefined);
	let ownTrialOfferDays = $derived(
		!endedPass && billing?.own_trial && !billing.own_trial.ends_at ? billing.own_trial.days : 0
	);
	/** The trial's last day as every client names it: "14 December", UTC. */
	const trialDay = (iso: string) =>
		new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'long', timeZone: 'UTC' });
	/** The account is on the Own hardware plan. */
	let onOwn = $derived(!!plan && isOwnHardware(plan));
	/** Whether another plan or billing interval is available to switch to. */
	let canChangePlan = $derived(figures.length > 0 || (!!own && !onOwn));
	let hasScheduledChange = $derived(!!sub && (!!sub.scheduled_plan || !!sub.scheduled_interval));
	let scheduledPlan = $derived<Plan | undefined>(
		billing && hasScheduledChange
			? billing.plans.find((p) => p.id === (sub!.scheduled_plan ?? sub!.plan))
			: undefined
	);
	let scheduledInterval = $derived<BillingInterval | null>(
		hasScheduledChange ? (sub!.scheduled_interval ?? subInterval) : null
	);
	let holdActive = $derived(
		!!billing?.waitlist?.hold_until && new Date(billing.waitlist.hold_until).getTime() > Date.now()
	);
	/** Free seats as this user can count them: the fleet's, plus the one
	 * their invitation holds, so the counts agree with the held-seat banner. */
	let seatsFree = $derived(billing ? billing.seats.free + (holdActive ? 1 : 0) : 0);
	// The hosted plans only: Own hardware needs no seat, so counting it
	// here would hide "repose is full" from a user who cannot buy one.
	let anyAvailable = $derived(
		!!billing?.plans.some((p) => !isOwnHardware(p) && p.available)
	);
	let accountStatus = $derived(me?.billing.status);
	// What the projects hold, which the plan's disk counts (I-585); an api
	// older than that sends only disk_allocated_gb.
	let diskHeld = $derived(
		billing ? (billing.usage.disk_held_gb ?? billing.usage.disk_allocated_gb) : 0
	);
	// The plan's figures, 0 where no plan caps the account: an own-hardware
	// plan sells none of the fleet's, and an account with no subscription
	// has no plan (I-1364, I-1396). /me's limits are not read here: for an
	// exempt account they are the biggest plan's as a figure, and the gate
	// refuses that account nothing, so a meter against them read "over"
	// and "refused" about an account nothing refuses.
	let limits = $derived({
		memory: billing?.usage.memory_gb ?? 0,
		disk: billing?.usage.disk_gb ?? 0,
		egress: billing?.usage.egress_included_gb ?? 0
	});
	// A machine on a host of the account's own (host_name set) holds none
	// of the plan, on any plan (I-1704).
	let fleetProjects = $derived(projects.filter((p) => !p.host_name));
	// Memory running is the api's figure, which is what the gate counts:
	// a frozen machine holds none of it (I-1934). The frozen ones are
	// named under the meter, from the same answer.
	let memRunning = $derived(billing?.usage.running_gb ?? 0);
	let frozenNames = $derived(billing?.usage.frozen ?? []);
	/** Nothing caps the account, so there is nothing to meter. The plan
	 *  sells no memory on repose's hosts, and what runs is bounded by the
	 *  user's own host (billing.Plan.SellsFleetMemory): a resource
	 *  question, not a product one, so a plan selling a host and fleet
	 *  memory both would be metered here like any other. Or the account
	 *  is billing-exempt, which the gate refuses nothing whatever its
	 *  figures say (I-1090, I-1396). */
	let noFleetLimits = $derived(!!billing && (accountStatus === 'exempt' || limits.memory === 0));
	let diskOver = $derived(!!billing && !noFleetLimits && limits.disk > 0 && diskHeld > limits.disk);
	let heaviest = $derived(
		fleetProjects
			.filter((p) => (p.root_used_bytes ?? 0) > 0)
			.sort((a, b) => (b.root_used_bytes ?? 0) - (a.root_used_bytes ?? 0))
			.slice(0, 3)
	);
	/** "kanali 30 GB, landing-site 12 GB": the largest few, for a note. */
	const andList = (xs: string[]) =>
		xs.length < 2 ? xs.join('') : `${xs.slice(0, -1).join(', ')} and ${xs[xs.length - 1]}`;
	const most = (rows: string[][]) => rows.map(([n, v]) => `${n} ${v}`).join(', ');
	let projectName = $derived(new Map(projects.map((p) => [p.id, p.name])));
	let usagePeriodStart = $derived(billing?.usage.period_start ?? sub?.period_start);
	let usagePeriodEnd = $derived(billing?.usage.period_end ?? sub?.period_end);
	let period = $derived(
		usagePeriodStart && usagePeriodEnd
			? periodDays(usagePeriodStart, usagePeriodEnd)
			: undefined
	);
	/** The first charges are the introductory price (I-497): the figure is what is charged next. */
	let introCharge = $derived(
		!!sub &&
			!!plan &&
			!!sub.intro_until &&
			!hasScheduledChange &&
			sub.next_charge_cents != null &&
			sub.next_charge_cents < (sub.price_cents ?? plan.price_cents)
	);
	/** The subscription's recurring price: Polar's stored price (honoring legacy
	 *  prices, I-2358), or the introductory price while an intro offer runs. */
	let priceNow = $derived(
		sub && plan
			? introCharge
				? sub.next_charge_cents!
				: (sub.price_cents ??
					(subInterval === 'year' && plan.annual_price_cents
						? plan.annual_price_cents
						: plan.price_cents))
			: 0
	);
	/** Change plan's hosted cards, with the current one at the price the
	 *  account pays when viewing its current interval (DECISIONS I-2774). */
	let changeFigures = $derived(
		figures.map((f) => {
			if (f.id !== sub?.plan || selectedInterval !== subInterval) return f;
			return subInterval === 'year'
				? { ...f, annualPriceCents: priceNow }
				: { ...f, priceCents: priceNow };
		})
	);

	async function load() {
		// One failure, one report (I-395): an account that did not load is
		// toasted only when the billing call answered, since an outage fails
		// both and the load banner or the outage bar already says so.
		let meError: unknown;
		const reportMe = () => {
			if (meError !== undefined && reachability.ok) {
				toastApiError(meError, 'Could not load the account.');
			}
		};
		try {
			me = await getMe();
			billingStore.setMe(me);
		} catch (err) {
			meError = err;
		}
		try {
			billing = await getBilling();
			// The rail's plan foot and the phone's plan line read the same
			// answer, so they agree with this page the moment it changes
			// (checkout, change, cancel, resume), not at the next 60s read.
			billingStore.set(billing);
			billingDisabled = false;
			loadError = undefined;
			reportMe();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'billing_disabled') {
				billingDisabled = true;
				billingStore.setOff();
				reportMe();
			} else if (billing) {
				// A refresh after an action: what is on screen stays, and the
				// toast says the refresh failed.
				toastApiError(err, 'Could not load billing.');
			} else {
				loadError = loadErrorText(err, 'Could not load billing.');
			}
			return;
		}
		if (billing.subscription || billing.pass?.active || accountStatus === 'exempt') {
			void loadUsage(
				billing.usage.period_start ?? billing.subscription?.period_start,
				billing.pass?.active ? billing.pass.starts_at : undefined
			);
		}
		if (billing.subscription) {
			try {
				invoices = await billingInvoices();
				invoicePage = Math.min(invoicePage, Math.max(0, invoicePages - 1));
			} catch (err) {
				toastApiError(err, 'Could not load invoices.');
			}
		}
	}

	/** The projects under the meters and this period's egress by project.
	 * Both are extras on a page that stands without them, so a failure
	 * leaves them out and says nothing. */
	async function loadUsage(periodStart?: string, passStart?: string) {
		try {
			projects = await listProjects();
		} catch {
			projects = [];
		}
		const from = periodStart
			? dateOnly(periodStart)
			: passStart
				? dateOnly(passStart)
				: undefined;
		if (!from) return;
		try {
			const rows = await getUsage(from, dateOnly(new Date().toISOString()));
			const sums: Record<string, number> = {};
			for (const r of rows) sums[r.project_id] = (sums[r.project_id] ?? 0) + r.egress_gb;
			egressBy = Object.entries(sums)
				.filter(([, v]) => v > 0)
				.sort((a, b) => b[1] - a[1])
				.slice(0, 3)
				.map(([id, v]) => ({ id, gb: v }));
		} catch {
			egressBy = [];
		}
	}

	async function waitForSubscription() {
		settingUp = true;
		setupTimedOut = false;
		for (let i = 0; i < 30; i++) {
			await new Promise((r) => setTimeout(r, 2000));
			try {
				billing = await getBilling();
				billingStore.set(billing);
			} catch {
				// A blip while the webhook lands; the next round asks again.
			}
			if (billing?.subscription) {
				settingUp = false;
				void load();
				return;
			}
		}
		settingUp = false;
		setupTimedOut = true;
	}

	function returnedFromCheckout() {
		const url = new URL(location.href);
		if (url.searchParams.get('checkout') !== 'done') return;
		url.searchParams.delete('checkout');
		history.replaceState(history.state, '', url.pathname + url.search + url.hash);
		if (!billing?.subscription) void waitForSubscription();
	}

	onMount(async () => {
		const params = new URL(location.href).searchParams;
		const asked = params.get('plan');
		if (asked === 'solo' || asked === 'plus' || asked === 'pro') wantPlan = asked;
		const iv = params.get('interval');
		if (iv === 'month' || iv === 'year') selectedInterval = iv;
		await load();
		returnedFromCheckout();
		// The plan the visitor came for takes the focus, so Enter buys it.
		if (wantPlan && billing && !billing.subscription && !settingUp) {
			void focusAfterRender(`choose-${wantPlan}`);
		}
	});

	async function choose(planId: PlanId) {
		if (!billing || busy) return;
		busy = `choose-${planId}`;
		const p = apiPlan(planId);
		const planHasAnnual = (p?.annual_price_cents ?? 0) > 0;
		const interval: BillingInterval =
			planId === 'own' || !annualAvailable || !planHasAnnual ? 'month' : selectedInterval;
		try {
			// Polar's hosted checkout (I-604, I-2360); it sends the browser back to
			// /billing?checkout=done. Busy stays set while the page leaves.
			const { url } = await billingCheckout(planId, interval);
			window.location.assign(url);
		} catch (err) {
			busy = undefined;
			if (err instanceof ApiError && err.code === 'waitlisted') {
				// The seat went while the page was open: the api put the
				// user on the list, and the page shows that place.
				await load();
			} else if (err instanceof ApiError) {
				toastApiError(err);
			} else {
				toast.error(err instanceof Error ? err.message : 'Could not open the checkout.');
			}
		}
	}

	async function joinWaitlist() {
		if (busy) return;
		busy = 'waitlist';
		try {
			await billingJoinWaitlist();
			await load();
		} catch (err) {
			toastApiError(err, 'Could not join the waitlist.');
		} finally {
			busy = undefined;
		}
	}

	/** Opens or closes Change plan. It opens under the Current plan block,
	 * often below the fold: its heading takes the focus and scrolls into
	 * view. Closing gives the focus back to the button. */
	async function toggleChange() {
		if (busy) return;
		changing = !changing;
		if (changing) {
			selectedInterval = subInterval;
		}
		changeError = undefined;
		confirmCancel = false;
		await tick();
		if (!changing) {
			document.getElementById('change-plan-toggle')?.focus();
			return;
		}
		const h = document.getElementById('change-plan-h');
		const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
		h?.focus({ preventScroll: true });
		document
			.getElementById('change-plan')
			?.scrollIntoView({ behavior: still ? 'auto' : 'smooth', block: 'start' });
	}

	async function changePlan(to: PlanId, interval: BillingInterval = selectedInterval) {
		if (busy) return;
		busy = `plan-${to}-${interval}`;
		changeError = undefined;
		try {
			await billingChangePlan(to, interval);
			changing = false;
			await load();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict') changeError = err.message;
			else toastApiError(err, 'Could not change the plan.');
		} finally {
			busy = undefined;
		}
	}

	async function cancel() {
		if (busy) return;
		busy = 'cancel';
		try {
			await billingCancel();
			confirmCancel = false;
			await load();
			// Cancel plan is gone once the plan is cancelled; Resume plan
			// takes its place and the focus with it.
			void focusAfterRender('resume-plan', 'cancel-plan');
		} catch (err) {
			toastApiError(err, 'Could not cancel the plan.');
		} finally {
			busy = undefined;
		}
	}

	async function resume() {
		if (busy) return;
		busy = 'resume';
		try {
			await billingResume();
			await load();
			// The mirror of cancel(): Resume plan is gone once cancel_at
			// clears, so Cancel plan takes the focus.
			void focusAfterRender('cancel-plan');
		} catch (err) {
			toastApiError(err, 'Could not resume the plan.');
		} finally {
			busy = undefined;
		}
	}

	async function activateCloudTrial() {
		if (busy) return;
		busy = 'cloud-trial';
		try {
			await billingActivateCloudTrial();
			toast.success('Solo free trial started.');
			await load();
		} catch (err) {
			toastApiError(err, 'Could not start the free trial.');
			await load();
		} finally {
			busy = undefined;
		}
	}

	async function openPortal(what?: 'payment_method') {
		if (busy) return;
		busy = what ?? 'portal';
		try {
			const { url } = await billingPortal(what);
			location.href = url;
		} catch (err) {
			busy = undefined;
			toastApiError(err, 'Could not open the billing portal.');
		}
	}

	/** aria-disabled while another action runs (I-766): the button keeps
	 * its focus and its name, and a click does nothing. */
	const waiting = () => (busy ? 'true' : undefined);

	const counts = ['none', 'one', 'two', 'three', 'four', 'five', 'six', 'seven', 'eight'];
	const count = (n: number) => counts[n] ?? String(n);
	// Egress reads as the pricing table writes it: 1000 GB is 1 TB.
	const egressFigure = (n: number) => (n >= 1000 && n % 1000 === 0 ? sizeGB(n) : gbs(n));

	/** "Fits one large, two small, or four tiny." for a plan's memory
	 * (docs/PRICING.md): xl 16 GB, large 8, small 4, tiny 2. Solo names
	 * every size it fits because its smallest is the one a reader cannot
	 * work out; a plan with an xl in it names the mix instead, because
	 * four sizes in one sentence is a table, not a line. */
	function runsAtOnce(memoryGB: number): string {
		const xl = Math.floor(memoryGB / 16);
		const large = Math.floor(memoryGB / 8);
		if (xl > 0) return `Fits ${count(xl)} xl, ${count(large)} large, or any mix.`;
		return `Fits ${count(large)} large, ${count(Math.floor(memoryGB / 4))} small, or ${count(Math.floor(memoryGB / 2))} tiny.`;
	}

	/** Which day of the monthly usage period today is, of how many. */
	function periodDays(startIso: string, endIso: string): { day: number; of: number } {
		const start = new Date(startIso).getTime();
		const end = new Date(endIso).getTime();
		const of = Math.max(1, Math.round((end - start) / 86_400_000));
		const day = Math.min(of, Math.floor((Date.now() - start) / 86_400_000) + 1);
		return { day: Math.max(1, day), of };
	}

	/** What is charged next and when; undefined once nothing more is. The
	 * api's next_charge_cents prices a scheduled plan from the renewal on. */
	function nextCharge(s: Subscription, p: Plan): { cents: number; on: string } | undefined {
		if (s.cancel_at) return undefined;
		const on = s.status === 'trialing' && s.trial_end ? s.trial_end : s.next_billed_at;
		if (!on) return undefined;
		const fallback =
			s.billing_interval === 'year' && p.annual_price_cents ? p.annual_price_cents : p.price_cents;
		return { cents: s.next_charge_cents ?? s.price_cents ?? fallback, on };
	}

	let overCents = $derived(billing?.usage?.overage_cents ?? 0);
	/** Next charge is in the plan's list; the egress overage joins it there
	 * (review r3 B1). A trial's Status already names its first charge, and
	 * a failed payment's banner is the charge that matters (R1-A5). */
	let nextShown = $derived(
		!!sub &&
			!!plan &&
			!!nextCharge(sub, plan) &&
			sub.status !== 'trialing' &&
			sub.status !== 'past_due' &&
			accountStatus !== 'suspended'
	);

	const apiPlan = (id: PlanId) => billing?.plans.find((p) => p.id === id);
	/** A downgrade the account does not fit: the api refuses it (over_plan). */
	const doesNotFit = (fp: PlanFigures) =>
		!!billing && (billing.usage.running_gb > fp.memoryGB || diskHeld > fp.diskGB);
</script>

<svelte:head>
	<title>{title('Billing')}</title>
</svelte:head>

<!-- A plan's button in the picker. Only the plan the visitor came for is
     the solid button; a plan without the seats says why where its button
     would be. -->
{#snippet chooseAction(fp: PlanFigures)}
	{@const p = apiPlan(fp.id)}
	{#if p && !p.available && billing}
		<p class="refused">
			<span class="hk-dot hk-dot--warn" aria-hidden="true"></span>Needs {p.seats} seats; {seatsFree} free.
		</p>
	{:else}
		<button
			type="button"
			id="choose-{fp.id}"
			class={wantPlan === fp.id ? 'hk-btn' : 'hk-btn-secondary'}
			aria-disabled={waiting()}
			onclick={() => choose(fp.id)}
		>
			{busy === `choose-${fp.id}` ? 'Opening checkout…' : `Choose ${fp.name}`}
		</button>
	{/if}
{/snippet}

<!-- While every seat is held, the plans are shown and none can be bought. -->
{#snippet waitingAction(fp: PlanFigures)}
	{#if billing?.waitlist}
		<button type="button" class="hk-btn-secondary" aria-disabled="true">Waiting for a seat</button>
	{:else}
		<p class="refused">
			<span class="hk-dot hk-dot--warn" aria-hidden="true"></span>Needs {fp.seats}
			{fp.seats === 1 ? 'seat' : 'seats'}; none free.
		</p>
	{/if}
{/snippet}

<!-- Monthly / annual toggle for hosted plans (I-2360). -->
{#snippet intervalToggle()}
	{#if annualAvailable}
		<div class="interval-row">
			<div
				class="hk-tablist"
				role="tablist"
				aria-label="Billing interval"
				data-testid="interval-toggle"
			>
				<button
					type="button"
					role="tab"
					aria-selected={selectedInterval === 'month'}
					data-testid="interval-month"
					onclick={() => (selectedInterval = 'month')}
				>
					Monthly
				</button>
				<button
					type="button"
					role="tab"
					aria-selected={selectedInterval === 'year'}
					data-testid="interval-year"
					onclick={() => (selectedInterval = 'year')}
				>
					Annual · Save 20%
				</button>
			</div>
		</div>
	{/if}
{/snippet}

<!-- Change plan: the other plans upgrade or downgrade; the current one
     carries its badge when viewing its interval, a scheduled one says from
     when. A downgrade the account does not fit says why on its card and waits. -->
{#snippet changeAction(fp: PlanFigures)}
	{@const targetInterval: BillingInterval =
		annualAvailable && selectedInterval === 'year' && (fp.annualPriceCents ?? 0) > 0
			? 'year'
			: 'month'}
	{#if sub && plan && !(fp.id === sub.plan && targetInterval === subInterval)}
		{@const isScheduledHere =
			hasScheduledChange &&
			fp.id === (sub.scheduled_plan ?? sub.plan) &&
			targetInterval === (scheduledInterval ?? subInterval)}
		{#if isScheduledHere}
			<p class="refused">From {@render day(sub.period_end)}</p>
		{:else}
			{@const sameTier = fp.id === sub.plan}
			{@const annualToMonthlyUpgrade =
				subInterval === 'year' && targetInterval === 'month' && fp.seats > plan.seats}
			{@const up =
				(!annualToMonthlyUpgrade && fp.seats > plan.seats) ||
				(sameTier && subInterval === 'month' && targetInterval === 'year')}
			{@const refused = (fp.seats < plan.seats && doesNotFit(fp)) || annualToMonthlyUpgrade}
			{@const actionBusy = busy === `plan-${fp.id}-${targetInterval}`}
			{#if annualToMonthlyUpgrade}
				<p class="refused" id="annual-only-{fp.id}">
					Upgrade on annual billing now, or switch to monthly at renewal.
				</p>
			{/if}
			<button
				type="button"
				class="hk-btn-secondary"
				aria-disabled={refused ? 'true' : waiting()}
				aria-describedby={annualToMonthlyUpgrade
					? `annual-only-${fp.id}`
					: refused
						? `over-${fp.id}`
						: undefined}
				data-testid="change-to-{fp.id}"
				onclick={() => !refused && changePlan(fp.id, targetInterval)}
			>
				{#if actionBusy}
					{sameTier ? 'Switching…' : up ? 'Upgrading…' : 'Scheduling…'}
				{:else if sameTier}
					{targetInterval === 'year' ? 'Switch to annual' : 'Switch to monthly'}
				{:else}
					{fp.seats > plan.seats ? 'Upgrade' : 'Downgrade'} to {fp.name}
				{/if}
			</button>
		{/if}
	{/if}
{/snippet}

<!-- Own hardware inside Change plan: downgrading from a hosted plan applies at renewal. -->
{#snippet ownChangeAction(fp: PlanFigures)}
	{#if sub && plan && fp.id !== sub.plan}
		{#if hasScheduledChange && sub.scheduled_plan === fp.id}
			<p class="refused">From {@render day(sub.period_end)}</p>
		{:else}
			{@const actionBusy = busy === `plan-${fp.id}-month`}
			<button
				type="button"
				class="hk-btn-secondary"
				aria-disabled={waiting()}
				data-testid="change-to-{fp.id}"
				onclick={() => changePlan(fp.id, 'month')}
			>
				{actionBusy ? 'Scheduling…' : `Downgrade to ${fp.name}`}
			</button>
		{/if}
	{/if}
{/snippet}

<!-- A date never splits at its hyphens. -->
{#snippet day(iso: string)}<span class="nw">{dateOnly(iso)}</span>{/snippet}

<!-- Context line above the plan picker when an active or ended pass changes how billing starts. -->
{#snippet buyLine()}
	{#if activePass || endedPass}
		<div class="buy-line">
			<p>
				{#if activePass}
					{@const pName =
						passPlan?.name ?? activePass.plan.charAt(0).toUpperCase() + activePass.plan.slice(1)}
					{#if activePass.plan === 'solo'}
						Choose Solo now; billing waits until {trialDay(activePass.ends_at)}.
					{:else}
						Choose {pName} or smaller now; billing waits until {trialDay(activePass.ends_at)}.
					{/if}
				{:else if endedPass}
					Card at checkout, billed {annualAvailable && selectedInterval === 'year'
						? 'yearly'
						: 'monthly'}, cancel any time.
				{/if}
			</p>
		</div>
	{/if}
{/snippet}

<!-- The Own hardware trial (I-1814): when active or ended, shown as a status
     banner at the top; before a host joins, its 14-day offer lives inside the
     Own hardware card below so the top of the page never stacks two banners. -->
{#snippet ownTrial()}
	{@const t = billing?.own_trial}
	{#if t && own && t.ends_at}
		{#if new Date(t.ends_at).getTime() > Date.now()}
			<div class="hk-banner hk-banner--ok trial" role="status" data-testid="own-trial">
				<p>
					Own hardware trial until {trialDay(t.ends_at)}, then {price(own.priceCents)} a month.
				</p>
			</div>
		{:else}
			<div class="hk-banner trial" role="status" data-testid="own-trial">
				<p>
					Your Own hardware trial ended on {trialDay(t.ends_at)}. Choose Own hardware to run machines on
					your hosts again.
				</p>
			</div>
		{/if}
	{/if}
{/snippet}

{#snippet pricesNote()}
	<p class="terms">
		{#if !sub && !activePass && !endedPass}
			{billing?.plans[0]?.trial_days ?? 7} days free, cancel any time.
		{/if}
		Prices in USD, before tax. <a href={resolve('/refunds')} class="hk-link">Refunds</a>
	</p>
{/snippet}

<!-- This month: what the account holds against its plan (I-674), each
     cell the Meter's anatomy (label, reading, figure). -->
{#snippet thisMonth()}
	{#if billing}
		<section class="hk-section" aria-labelledby="month-h">
			<div class="hk-section-head">
				<h2 id="month-h" class="hk-h2-app">
					{isCloudTrial ? 'This trial' : activePass ? 'This pass' : 'This month'}
				</h2>
				{#if sub && period && usagePeriodEnd}
					<p>
						Day {period.day} of {period.of}, {sub.cancel_at &&
						Date.parse(usagePeriodEnd) === Date.parse(sub.period_end)
							? 'ends'
							: 'resets'}
						{@render day(usagePeriodEnd)}
					</p>
				{/if}
			</div>
			{#if noFleetLimits}
				<!-- The plan caps nothing, so there is nothing to meter: what
				     the machines on the user's own host hold, and the one line
				     that says what bounds it (I-1364). -->
				<dl class="hk-facts hk-facts--row own-facts" data-testid="own-usage">
					<div>
						<dt>Running</dt>
						<dd>{gbs(billing.usage.running_gb)}</dd>
					</div>
					<div>
						<dt>Disk held</dt>
						<dd>{gbs(diskHeld)}</dd>
					</div>
					<div>
						<dt>Machines</dt>
						<dd>{billing.usage.projects}</dd>
					</div>
				</dl>
				{#if accountStatus !== 'exempt'}
					<p class="own-note">Your host's memory and disk are the limits.</p>
				{/if}
			{:else}
			<div class="month">
				<div class="cell">
					<MemoryMeter running={memRunning} limit={limits.memory}>
						<p class="note">{runsAtOnce(limits.memory)}</p>
						{#if frozenNames.length}
							<p class="note" data-testid="memory-frozen">
								You have {andList(frozenNames)} frozen on disk, outside this figure.
							</p>
						{/if}
					</MemoryMeter>
				</div>
				<div class="cell">
					<Meter label="Disk held" used={diskHeld} limit={limits.disk} />
					{#if heaviest.length && diskHeld >= limits.disk * 0.8}
						<!-- Who holds it, once it nears the limit and while it is over,
						     when the user picks what to shrink (review r3 B3). -->
						<p class="note">
							Most: {most(heaviest.map((p) => [p.name, gb(p.root_used_bytes ?? 0)]))}
						</p>
					{/if}
				</div>
				<div class="cell">
					<Meter
						label={activePass ? 'Egress' : 'Egress this period'}
						used={billing.usage.egress_gb}
						limit={limits.egress}
						valueText="{egressFigure(billing.usage.egress_gb)} of {egressFigure(
							limits.egress
						)}{billing.usage.egress_gb > limits.egress ? ' · over' : ''}"
					/>
					{#if activePass && limits.egress > 0 && billing.usage.egress_gb >= limits.egress}
						<p class="note note--over" data-testid="egress-over">
							<span class="hk-dot hk-dot--warn" aria-hidden="true"></span>Limit reached. Choose a
							plan to start machines again.
						</p>
					{:else if !activePass && billing.usage.overage_cents > 0}
						<p class="note note--over" data-testid="egress-over">
							<span class="hk-dot hk-dot--warn" aria-hidden="true"></span>Over by {gbs(
								Math.round((billing.usage.egress_gb - limits.egress) * 10) / 10
							)}{nextShown
								? ' at $0.02 a GB.'
								: `: ${money(overCents)} on the next invoice at $0.02 a GB.`}
						</p>
					{:else if egressBy.length && billing.usage.egress_gb >= limits.egress * 0.5}
						<p class="note">
							Most: {most(
								egressBy.map((e) => [
									projectName.get(e.id) ?? 'a destroyed project',
									gbs(Math.round(e.gb * 10) / 10)
								])
							)}
						</p>
					{/if}
				</div>
			</div>
			{/if}
			{#if diskOver}
				<div class="hk-banner month-banner" role="status" data-testid="disk-over">
					<p>
						Creating and restoring projects, and growing a disk, are refused until your
						projects hold less.
					</p>
				</div>
			{/if}
		</section>
	{/if}
{/snippet}

<!-- Back from Polar's checkout, the browser may restore this page as it
     left it, still opening the checkout. -->
<svelte:window
	onpageshow={(e) => {
		if (e.persisted) busy = undefined;
	}}
	onkeydown={(e) => {
		// Escape inside Change plan closes it, as the toggle above it does.
		if (e.key !== 'Escape' || !changing) return;
		if (!document.getElementById('change-plan')?.contains(document.activeElement)) return;
		e.preventDefault();
		void toggleChange();
	}}
/>

<PageShell title="Billing">
	{#if billingDisabled}
		<div class="hk-empty-row" data-testid="billing-disabled">
			<h2 class="hk-empty-title">Billing is not switched on yet</h2>
		</div>
	{:else if !billing}
		<LoadState status={loadError ? 'failed' : 'loading'} error={loadError} onretry={load} />
	{:else if settingUp}
		<div class="hk-banner hk-banner--info" data-testid="setting-up" role="status">
			<p>Setting up your plan…</p>
		</div>
	{:else if !sub}
		{#if setupTimedOut}
			<!-- Alone: the payment went through, so no second checkout is offered. -->
			<div class="hk-banner" role="alert" data-testid="setup-timeout">
				<p>
					The plan has not arrived.
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- a mailto, not a route -->
					<a href={SUPPORT_MAILTO} data-testid="support-link">Email us</a> and we will finish it by hand.
				</p>
			</div>
		{:else if accountStatus === 'exempt'}
			<!-- Exempt: no plan to buy, so no cards and no buy buttons; what it
			     holds, with no figure beside it, since nothing refuses it. -->
			<div class="hk-banner hk-banner--ok" role="status" data-testid="billing-exempt">
				<p>This account is billing-exempt.</p>
			</div>
			{@render thisMonth()}
		{:else if activePass}
			{#if trialEndingSoon}
				<div class="hk-banner trial" role="status" data-testid="cloud-trial-ending">
					<p>
						Your Solo free trial ends on {trialDay(activePass.ends_at)}. Running machines stop then
						with a snapshot. Choose Solo below to keep running; billing waits until
						{trialDay(activePass.ends_at)}.
					</p>
				</div>
			{/if}
			<section class="current" data-testid="active-pass" aria-labelledby="pass-h">
				<p class="hk-label">{isCloudTrial ? 'Free trial' : 'Pass'}</p>
				<h2 id="pass-h" class="hk-h2 plan-name">
					{passPlan?.name ?? activePass.plan.charAt(0).toUpperCase() + activePass.plan.slice(1)}
				</h2>
				<dl class="hk-facts hk-facts--row facts">
					<div>
						<dt>Cost</dt>
						<dd>
							<span>Free</span>
							<span class="sub">No card</span>
						</dd>
					</div>
					<div>
						<dt>Ends</dt>
						<dd>
							<span>{trialDay(activePass.ends_at)}</span>
							<span class="sub">Machines stop; no charge</span>
						</dd>
					</div>
				</dl>
			</section>
			{@render thisMonth()}
			<section class="hk-section" aria-labelledby="choose-plan-h">
				<div class="hk-section-head">
					<h2 id="choose-plan-h" class="hk-h2-app">Keep running</h2>
				</div>
				{@render buyLine()}
				{@render intervalToggle()}
				<PlanCells
					plans={figures}
					introEligible={!!billing.intro_eligible}
					interval={annualAvailable ? selectedInterval : 'month'}
					compare={{ runningGB: billing.usage.running_gb, diskHeldGB: diskHeld }}
					action={chooseAction}
				/>
				{@render pricesNote()}
			</section>
			{#if own}
				<section class="hk-section" aria-label="Own hardware">
					<OwnHardwarePlan plan={own} action={chooseAction} />
				</section>
			{/if}
		{:else if holdActive || anyAvailable}
			{#if endedPass}
				<div class="hk-banner trial" role="status" data-testid="pass-ended">
					<p>
						Your {endedPass.plan.charAt(0).toUpperCase() + endedPass.plan.slice(1)}
						{endedIsCloudTrial ? 'free trial' : 'pass'} ended on {trialDay(endedPass.ends_at)}.
						Snapshots stay 30 days; choose a plan to restart your machines.
					</p>
				</div>
			{:else if cloudTrial?.eligible}
				<div class="hk-banner hk-banner--info trial" role="status" data-testid="cloud-trial-offer">
					<p>You qualify for a {cloudTrial.days}-day free trial with no card.</p>
					<button
						type="button"
						class="hk-banner-action"
						aria-disabled={waiting()}
						data-testid="start-cloud-trial"
						onclick={activateCloudTrial}
					>
						{busy === 'cloud-trial'
							? 'Starting trial…'
							: `Start ${cloudTrial.days}-day free trial`}
					</button>
				</div>
			{:else if cloudTrial?.reason === 'trial_seats_full' && cloudTrial.card_available}
				<div class="hk-banner trial" role="status" data-testid="cloud-trial-seats-full">
					<p>
						Free cloud trial spots are full right now. Start a plan with a card or run on your own
						hardware below.
					</p>
				</div>
			{:else if cloudTrial && trialOffer(cloudTrial) === 'github'}
				<div
					class="hk-banner hk-banner--info trial"
					role="status"
					data-testid="cloud-trial-no-github"
				>
					<p>No card? Connect GitHub to check if you qualify for a free trial.</p>
					<!-- eslint-disable svelte/no-navigation-without-resolve -- starts with resolve() -->
					<a
						class="hk-banner-action"
						data-testid="connect-github-trial"
						href={`${resolve('/connectors/connect/[kind]', { kind: 'github' })}?return=/billing`}
						>Connect GitHub for a free trial</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</div>
			{:else if trialOffer(cloudTrial) === 'ineligible'}
				<div class="hk-banner trial" role="status" data-testid="cloud-trial-github-ineligible">
					<p>
						You get a trial with no card once your GitHub account is 90 days old and has public
						repository activity. You can start a plan with a card or run on your own hardware
						below.
					</p>
				</div>
			{:else if cloudTrial?.reason === 'already_used'}
				<div class="hk-banner trial" role="status" data-testid="cloud-trial-already-used">
					<p>
						This GitHub account used its free cloud trial. Start a plan with a card or run on your
						own hardware below.
					</p>
				</div>
			{:else if cloudTrial?.reason === 'github_unverified'}
				<div class="hk-banner trial" role="status" data-testid="cloud-trial-github-unverified">
					<p>
						Could not check your GitHub account. Reload in a minute, or start a plan below.
					</p>
				</div>
			{/if}
			{@render ownTrial()}
			{#if holdActive && billing.waitlist?.hold_until}
				<div class="hk-banner hk-banner--ok" role="status" data-testid="seat-held">
					<p>
						Your seat is held until <span class="nw">{dateTime(billing.waitlist.hold_until)}</span>
						({timeUntil(billing.waitlist.hold_until)} left). Choose a plan before then.
					</p>
				</div>
			{/if}
			{@render buyLine()}
			{@render intervalToggle()}
			<PlanCells
				plans={figures}
				introEligible={!!billing.intro_eligible}
				interval={annualAvailable ? selectedInterval : 'month'}
				action={chooseAction}
			/>
			{#if own}<OwnHardwarePlan plan={own} trialDays={ownTrialOfferDays} action={chooseAction} />{/if}
			{@render pricesNote()}
		{:else}
			{#if endedPass}
				<div class="hk-banner trial" role="status" data-testid="pass-ended">
					<p>
						Your {endedPass.plan.charAt(0).toUpperCase() + endedPass.plan.slice(1)}
						{endedIsCloudTrial ? 'free trial' : 'pass'} ended on {trialDay(endedPass.ends_at)}.
						Snapshots stay 30 days; choose a plan when a seat frees to restart your machines.
					</p>
				</div>
			{/if}
			{@render ownTrial()}
			{#if billing.waitlist}
				<div class="place" data-testid="waitlist-place">
					<div class="hk-banner hk-banner--info" role="status">
						<p>
							{ordinal(billing.waitlist.position)}
							of {Math.max(billing.seats.waiting, billing.waitlist.position)} waiting. An email goes to
							<span class="email">{me?.email ?? 'you'}</span> when a seat frees.
						</p>
					</div>
					<dl class="hk-facts hk-facts--row">
						<div>
							<dt>Seats free</dt>
							<dd>{billing.seats.free}</dd>
						</div>
						<div>
							<dt>Hold after invite</dt>
							<dd>{HOLD_HOURS} h to choose a plan</dd>
						</div>
					</dl>
				</div>
			{:else}
				<section class="full" data-testid="full" aria-labelledby="full-h">
					<h2 id="full-h" class="hk-h2-app">repose is full</h2>
					<div class="full-row">
						<p>
							Every seat is taken and {billing.seats.waiting}
							{billing.seats.waiting === 1 ? 'person is' : 'people are'} waiting.
						</p>
						<button
							type="button"
							class="hk-btn"
							aria-disabled={waiting()}
							onclick={joinWaitlist}
							data-testid="join-waitlist"
						>
							{busy === 'waitlist' ? 'Joining…' : 'Join the waitlist'}
						</button>
					</div>
				</section>
			{/if}
			{@render intervalToggle()}
			<PlanCells
				plans={figures}
				introEligible={!!billing.intro_eligible}
				interval={annualAvailable ? selectedInterval : 'month'}
				action={waitingAction}
			/>
			<!-- Own hardware holds no seat, so it is for sale while the fleet
			     is full and keeps its own action here (I-1364). -->
			{#if own}<OwnHardwarePlan plan={own} trialDays={ownTrialOfferDays} action={chooseAction} />{/if}
			{@render pricesNote()}
		{/if}
	{:else if plan}
		{#if accountStatus === 'suspended'}
			<div class="hk-banner hk-banner--err" role="alert" data-testid="status-suspended">
				<p>
					Your account is suspended: the payment failed three days ago and your machines were
					stopped. Once the invoice is paid you can start them again; snapshots are kept 30 days.
				</p>
				<button
					type="button"
					class="hk-banner-action"
					aria-disabled={waiting()}
					onclick={() => openPortal('payment_method')}>Update card and pay</button
				>
			</div>
		{:else if sub.status === 'past_due'}
			<!-- docs/PRICING.md "Failed payments": starts are refused from day
			     0 and every machine stops on day 3. The api gives no date of
			     the failure, so the line counts from it. -->
			<!-- Warn, as on /projects and kit section 7: err is for suspended
			     (review r1 sys-4). -->
			<div class="hk-banner" role="alert" data-testid="status-past-due">
				<p>
					Your last payment failed. New starts are refused and running machines keep running. Three
					days after the failure every machine stops, unless the card is updated.
				</p>
				<button
					type="button"
					class="hk-banner-action"
					aria-disabled={waiting()}
					onclick={() => openPortal('payment_method')}>Update card</button
				>
			</div>
		{:else if onOwn && holdActive && billing.waitlist?.hold_until}
			<div class="hk-banner hk-banner--ok" role="status" data-testid="seat-held">
				<p>
					Your seat is held until <span class="nw">{dateTime(billing.waitlist.hold_until)}</span>
					({timeUntil(billing.waitlist.hold_until)} left). Use Change plan below before then.
				</p>
			</div>
		{/if}

		<section class="current" data-testid="plan" aria-labelledby="plan-h">
			<p class="hk-label">Current plan</p>
			<h2 id="plan-h" class="hk-h2 plan-name">{plan.name}</h2>
			<dl class="hk-facts hk-facts--row facts">
				<div>
					<dt>Price</dt>
					<dd>
						<span class="plan-price" data-testid="current-price"
							><span class="n">{price(priceNow)}</span>
							{subInterval === 'year' ? 'a year' : 'a month'}</span
						>
						{#if subInterval === 'year'}
							<span class="sub" data-testid="annual-monthly-eq"
								>{price(Math.round(priceNow / 12))} a month</span
							>
						{:else if introCharge && sub.intro_until}
							<span class="sub" data-testid="intro-until"
								>then {price(sub.price_cents ?? plan.price_cents)} a month from {@render day(
									sub.intro_until
								)}</span
							>
						{/if}
					</dd>
				</div>
				{#if sub.cancel_at || sub.status !== 'past_due' || scheduledPlan}
					<div>
						<dt>Status</dt>
						<dd>
							<span data-testid="plan-status">
								{#if sub.cancel_at}
									Cancelled. Ends {@render day(sub.cancel_at)}; machines stop then and snapshots
									stay 30 days.
								{:else if sub.status === 'trialing' && sub.trial_end}
									Trial. First charge of {price(sub.next_charge_cents ?? priceNow)} on {@render day(
										sub.trial_end
									)}.
								{:else if sub.status === 'past_due'}
									<!-- The banner says the payment failed. -->
								{:else}
									<!-- Next charge says when it renews. -->
									Active.
								{/if}
								{#if scheduledPlan}
									Changes to {scheduledPlan.name}{scheduledInterval &&
									scheduledInterval !== subInterval
										? ` (${scheduledInterval === 'year' ? 'annual' : 'monthly'})`
										: ''} on {@render day(sub.period_end)}.
								{/if}
							</span>
							{#if scheduledPlan}
								<button
									type="button"
									class="hk-btn-ghost hk-btn-sm keep"
									data-testid="change-keep"
									aria-disabled={waiting()}
									onclick={() => changePlan(sub.plan, subInterval)}
								>
									{busy === `plan-${sub.plan}-${subInterval}`
										? 'Saving…'
										: scheduledPlan.id === plan.id
											? `Keep ${subInterval === 'year' ? 'annual' : 'monthly'}`
											: `Keep ${plan.name}`}
								</button>
							{/if}
						</dd>
					</div>
				{/if}
				{#if nextShown}
					{@const next = nextCharge(sub, plan)!}
					<div>
						<dt>Next charge</dt>
						<dd>
							<span data-testid="next-charge">{money(next.cents)}</span>{overCents > 0
								? ` + ${money(overCents)} egress`
								: ''} on {@render day(next.on)}
						</dd>
					</div>
				{/if}
			</dl>
			<div class="actions">
				{#if sub.cancel_at}
					<button
						type="button"
						id="resume-plan"
						class="hk-btn"
						aria-disabled={waiting()}
						onclick={resume}
					>
						{busy === 'resume' ? 'Resuming…' : 'Resume plan'}
					</button>
				{:else if canChangePlan}
					<button
						type="button"
						id="change-plan-toggle"
						class="hk-btn-secondary"
						aria-expanded={changing}
						aria-controls="change-plan"
						aria-disabled={waiting()}
						onclick={toggleChange}>Change plan</button
					>
				{/if}
				<button
					type="button"
					class="hk-btn-secondary"
					aria-disabled={waiting()}
					onclick={() => openPortal()}
					>{busy === 'portal' ? 'Opening…' : 'Card and receipts'}</button
				>
			</div>
		</section>

		{#if changing}
			<section
				id="change-plan"
				class="hk-section"
				data-testid="change-plan"
				aria-labelledby="change-plan-h"
			>
				<div class="hk-section-head">
					<h2 id="change-plan-h" class="hk-h2-app" tabindex="-1">Change plan</h2>
					<p>
						Upgrades and switches to annual apply now, prorated. Downgrades and switches to monthly
						apply at renewal on {@render day(sub.period_end)}.
					</p>
				</div>
				{@render intervalToggle()}
				<PlanCells
					plans={changeFigures}
					current={selectedInterval === subInterval ? sub.plan : undefined}
					interval={annualAvailable ? selectedInterval : 'month'}
					compare={onOwn ? undefined : { runningGB: billing.usage.running_gb, diskHeldGB: diskHeld }}
					action={changeAction}
					level={3}
				/>
				{#if own}
					<OwnHardwarePlan
						plan={own}
						current={onOwn}
						note={onOwn
							? undefined
							: "Machines on repose's servers stop at renewal with a snapshot. Your own hosts keep running."}
						action={onOwn ? undefined : ownChangeAction}
						level={3}
					/>
				{/if}
				{#if changeError}
					<div
						class="hk-banner hk-banner--err change-error"
						role="alert"
						data-testid="change-error"
					>
						<p>{changeError}</p>
					</div>
				{/if}
			</section>
		{/if}

		{@render thisMonth()}

		<section class="hk-section" aria-labelledby="invoices-h">
			<div class="hk-section-head">
				<h2 id="invoices-h" class="hk-h2-app">Invoices</h2>
				{#if invoicePages > 1}
					<nav class="pager" aria-label="Invoice pages">
						<span class="pos"
							>{invoicePage * INVOICES_PER_PAGE + 1}–{Math.min(
								invoices.length,
								(invoicePage + 1) * INVOICES_PER_PAGE
							)} of {invoices.length}</span
						>
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm"
							disabled={invoicePage === 0}
							onclick={() => (invoicePage -= 1)}>Newer</button
						>
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm"
							disabled={invoicePage >= invoicePages - 1}
							onclick={() => (invoicePage += 1)}>Older</button
						>
					</nav>
				{/if}
			</div>
			{#if invoices.length === 0}
				<p class="hk-empty-row">No invoices yet.</p>
			{:else}
				<table class="hk-table invoices" aria-label="Invoices">
					<thead>
						<tr>
							<th scope="col" class="c-date">Date</th>
							<th scope="col" class="c-num">Number</th>
							<th scope="col" class="c-status">Status</th>
							<th scope="col" class="c-amount">Amount</th>
							<th scope="col" class="c-link"><span class="hk-sr">Invoice</span></th>
						</tr>
					</thead>
					<tbody>
						{#each shownInvoices as inv (inv.id)}
							<tr>
								<td class="c-date">{dateOnly(inv.created_at)}</td>
								<td class="c-num">{inv.number ?? ''}</td>
								<td class="c-status">
									{#if inv.status === 'paid'}
										paid
									{:else}
										<span class="hk-badge hk-badge--outline">{inv.status.replaceAll('_', ' ')}</span
										>
									{/if}
								</td>
								<td class="c-amount">
									{money(inv.amount_cents)}
									{#if inv.tax_cents > 0}
										<span class="tax">tax {money(inv.tax_cents)}</span>
									{/if}
								</td>
								<td class="c-link">
									{#if inv.pdf_url}
										<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- Polar's invoice PDF, not an app route -->
										<a href={inv.pdf_url} class="hk-link">PDF</a>
									{:else if inv.hosted_url}
										<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- Polar's hosted invoice, not an app route -->
										<a href={inv.hosted_url} class="hk-link">View</a>
									{/if}
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			{/if}
		</section>

		{#if !sub.cancel_at}
			<!-- The page's one destructive action, last (Guide B 1.4). The
			     documented two-step (I-393): the button turns into the
			     question, and Keep it brings it back with the focus on it.
			     One panel at a time: opening the question closes Change plan
			     and the reverse. -->
			<section class="cancel" aria-label="Cancel plan">
				{#if confirmCancel}
					<div class="hk-confirm" data-testid="confirm-cancel">
						<p>
							Cancel the plan? It ends on {@render day(
								sub.status === 'trialing' && sub.trial_end ? sub.trial_end : sub.period_end
							)}. Machines stop then and snapshots are kept 30 days after. Nothing is charged after
							that.
						</p>
						<div class="hk-confirm-actions">
							<button
								type="button"
								class="hk-btn-danger hk-btn-sm"
								aria-disabled={waiting()}
								onclick={cancel}
							>
								{busy === 'cancel' ? 'Cancelling…' : 'Cancel plan'}
							</button>
							<!-- Focus lands on the safe choice when the question opens. -->
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm"
								use:focusOnMount
								onclick={() => {
									confirmCancel = false;
									void focusAfterRender('cancel-plan');
								}}>Keep it</button
							>
						</div>
					</div>
				{:else}
					<button
						type="button"
						id="cancel-plan"
						class="hk-btn-text-danger"
						aria-disabled={waiting()}
						onclick={() => {
							if (busy) return;
							changing = false;
							confirmCancel = true;
						}}>Cancel plan</button
					>
				{/if}
			</section>
		{/if}
	{/if}
</PageShell>

<style>
	.nw {
		white-space: nowrap;
	}

	/* The plans for sale. */
	.buy-line {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.25rem 1.5rem;
		margin-bottom: 1rem;
		font-size: 0.9375rem;
		color: var(--hk-text-2);
	}
	.buy-line p {
		margin: 0;
	}
	.interval-row {
		display: flex;
		margin-bottom: 1rem;
	}
	.terms {
		margin: 1.25rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	/* A plan that cannot be had here, where its button would be: one line,
	   the button's height, so the three feet stay level. */
	.refused {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: 2.25rem;
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.refused {
			min-height: 2.75rem;
		}
	}

	/* Seats full, and the place on the list. */
	.full {
		margin-bottom: 2rem;
	}
	.full-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem 1.5rem;
		margin-top: 0.875rem;
		padding: 1rem 0;
		border-top: 1px solid var(--hk-hairline);
		border-bottom: 1px solid var(--hk-hairline);
	}
	.full-row p {
		flex: 1 1 24rem;
		margin: 0;
		font-size: 0.9375rem;
		color: var(--hk-text-2);
	}
	.place {
		margin-bottom: 2rem;
	}
	/* The banner and the facts row under it are two blocks (review r4). */
	.place .hk-banner {
		margin-bottom: 1.5rem;
	}
	.email {
		overflow-wrap: anywhere;
	}

	/* The current plan: a label, the name, its facts in one row, two actions. */
	.current {
		margin-bottom: 0;
	}
	.plan-name {
		margin: 0.25rem 0 0;
	}
	.trial {
		margin-bottom: 1.5rem;
	}
	.facts {
		margin-top: 1.25rem;
		grid-template-columns: repeat(2, minmax(0, 1fr));
	}
	/* From a 640px column the one to three facts take their content's width in one
	   row, so Status and Next charge stay on one line where they fit,
	   with no empty tracks after them (review r4). */
	@container dash (min-width: 640px) {
		.facts {
			display: flex;
			flex-wrap: wrap;
			gap: 1rem 3rem;
		}
		.facts > div {
			flex: 0 1 auto;
			min-width: 9rem;
			max-width: 40rem;
		}
	}
	@container dash (width < 440px) {
		.facts {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.facts dd {
		text-wrap: pretty;
	}
	.facts .sub {
		display: block;
		margin-top: 0.125rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.keep {
		display: flex;
		margin: 0.375rem 0 0 -0.75rem;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: 1.5rem;
	}
	/* On a phone the two actions share one row at equal width. */
	@media (max-width: 639.98px) {
		.actions {
			display: grid;
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.actions > button {
			min-width: 0;
			padding-inline: 0.5rem;
		}
	}
	/* Below 360px "Card and receipts" outgrows half the row: each action
	   takes the full row, as the landing's hero buttons do (review r4). */
	@media (max-width: 359.98px) {
		.actions {
			grid-template-columns: minmax(0, 1fr);
		}
	}

	.change-error {
		margin: 1rem 0 0;
	}

	/* This month: three cells between two hairlines. */
	.month {
		display: grid;
		gap: 1.5rem;
		padding: 1.25rem 0;
		border-top: 1px solid var(--hk-hairline);
		border-bottom: 1px solid var(--hk-hairline);
	}
	/* Three across from a 760px column: at 700 (the rail at 1024) the
	   memory cell's label and figure no longer share a line. */
	@container dash (min-width: 760px) {
		.month {
			grid-template-columns: repeat(3, minmax(0, 1fr));
			gap: 2.5rem;
		}
	}
	.cell {
		min-width: 0;
	}
	.note {
		margin: 0.75rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	.note--over {
		color: var(--hk-text-2);
	}
	.note .hk-dot {
		margin-right: 0.5rem;
		vertical-align: 0.0625rem;
	}
	.month-banner {
		margin: 1rem 0 0;
	}
	/* On the Own hardware plan the month is figures, not meters: nothing
	   caps them (I-1364). */
	.own-facts {
		padding: 1.25rem 0;
		border-top: 1px solid var(--hk-hairline);
		border-bottom: 1px solid var(--hk-hairline);
	}
	.own-note {
		margin: 0.75rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	/* Invoices. */
	.pager {
		display: flex;
		align-items: center;
		gap: 0.25rem;
	}
	.pager .pos {
		margin-right: 0.5rem;
		font-variant-numeric: tabular-nums;
	}
	.invoices {
		table-layout: fixed;
	}
	/* Short columns take their content's width and Status the slack, so
	   each amount sits one gap from its link and Status follows Number
	   (review r4). */
	.c-date {
		width: 7.5rem;
		white-space: nowrap;
	}
	.c-num {
		width: 10rem;
	}
	td.c-num {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	.c-status {
		width: auto;
	}
	td.c-status {
		color: var(--hk-text-2);
	}
	.c-amount {
		width: 8rem;
		text-align: right;
		font-variant-numeric: tabular-nums;
	}
	.tax {
		display: block;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.c-link {
		width: 4rem;
		text-align: right;
	}
	/* A row's lone link takes a thumb's height without growing its row. */
	@media (pointer: coarse), (max-width: 639.98px) {
		.c-link a {
			display: inline-flex;
			align-items: center;
			min-height: 2.75rem;
			margin-block: -0.75rem;
			padding-inline: 0.5rem;
			margin-inline: -0.5rem;
		}
	}
	/* Below 640px a row is two lines: date and amount, then number and
	   status; the link stays right. */
	@media (max-width: 639.98px) {
		.invoices thead {
			display: none;
		}
		.invoices tr {
			display: grid;
			/* A fixed link track, so PDF and View rows end their amounts at
			   one x (review r4). */
			grid-template-columns: auto auto minmax(0, 1fr) 3rem;
			grid-template-areas:
				'date date amount link'
				'num status amount link';
			column-gap: 0.5rem;
			padding: 0.75rem 0;
			border-top: 1px solid var(--hk-hairline);
		}
		.invoices tbody tr:last-child {
			border-bottom: 1px solid var(--hk-hairline);
		}
		.invoices td {
			display: block;
			width: auto;
			padding: 0;
			border: 0;
		}
		.invoices td.c-date {
			grid-area: date;
		}
		.invoices td.c-amount {
			grid-area: amount;
		}
		.invoices td.c-link {
			grid-area: link;
			align-self: center;
			justify-self: end;
		}
		.invoices td.c-num {
			grid-area: num;
			color: var(--hk-text-3);
		}
		.invoices td.c-status {
			grid-area: status;
			font-size: 0.8125rem;
			color: var(--hk-text-3);
		}
		.invoices td.c-status::before {
			content: '· ';
		}
	}

	.cancel {
		margin-top: 2.75rem;
	}
	.cancel .hk-btn-text-danger {
		margin-left: -0.625rem;
	}
</style>
