package billing

// Own hardware: the two questions the rest of the api asks the plan about
// a host a user owns (DECISIONS I-1366; the Own hardware plan that
// answers both is 19d's of the Mac mini program).
//
// One is "how many hosts may this account add", which `POST /hosts`
// refuses past. The other is "may this account's machines run on hardware
// repose bought", which placement reads: an Own hardware account buys no
// fleet memory, so placement is the only thing between it and the fleet,
// and a filter is the right shape for it rather than a refusal, because
// the account has a perfectly good host of its own to be placed on.
//
// Both answers come from the plan's own row (Plan.Hosts, Plan.MemoryGB),
// so selling a second host, or a plan that sells both, is a number in
// plans.go and nothing here.

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/store"
)

// Reasons a host or a hosted placement is refused.
const (
	// ReasonOwnHardwarePlanRequired is `POST /hosts` from an account
	// whose plan sells no host.
	ReasonOwnHardwarePlanRequired = "own_hardware_plan_required"
	// ReasonHostedPlanRequired is a project asking for
	// `placement: "hosted"` on a plan that sells no memory on repose's
	// own hosts.
	ReasonHostedPlanRequired = "hosted_plan_required"
	// ReasonHostLimit is `POST /hosts` past a finite host figure: 409
	// conflict on a plan's own figure, 402 payment_required past the
	// trial's OwnTrialHosts (I-1814).
	ReasonHostLimit = "host_limit"
)

// OwnTrialDays is the Own hardware trial (DECISIONS I-1814): 14 days with
// no card, kept in repose rather than Polar, once per account. It starts
// at the account's first `POST /hosts` with no plan; while it runs the
// account is treated as on Own hardware (any number of hosts, every
// machine on them, nothing on repose's servers). The plan's own
// TrialDays is 0, so its checkout charges at once.
const OwnTrialDays = 14

// OwnTrialHosts is how many hosts of its own an account may have during
// the trial and before it (I-1814, cr-free P1-1). The deployment holds
// 1,000 host addresses for every account and repose's own hosts
// (hostmgr.MaxSlots), and a trial needs no card, so an unlimited count
// would let a script of sign-ups hold every address. Three is room to try
// a Linux box and a Mac mini and a spare; any number is what the plan buys.
const OwnTrialHosts = 3

// LapsedHostDays is how long a host of an account with no plan and no
// trial left may stay offline before repose takes back its address
// (I-1816, cr-free P1-1): the host is marked removed and nothing else
// changes. 30 days is the proposal's figure (§3.1), the time a plan's
// snapshots are kept after it ends, and longer than a holiday.
const LapsedHostDays = 30

// StopReasonOwnTrial is the end of an Own hardware trial with no plan.
const StopReasonOwnTrial = "own_trial"

// OwnTrial is where an account stands with the Own hardware trial.
type OwnTrial struct {
	// EndsAt is nil when the trial has not started.
	EndsAt *time.Time
}

// OwnTrialOf reads it from the user row.
func OwnTrialOf(u *store.User) OwnTrial { return OwnTrial{EndsAt: u.OwnTrialEndsAt} }

// Available is a trial the account may still start.
func (t OwnTrial) Available() bool { return t.EndsAt == nil }

// Running is a trial that has started and not ended at now.
func (t OwnTrial) Running(now time.Time) bool { return t.EndsAt != nil && now.Before(*t.EndsAt) }

// Ended is a trial that has started and ended by now.
func (t OwnTrial) Ended(now time.Time) bool { return t.EndsAt != nil && !now.Before(*t.EndsAt) }

// JSON is the `own_trial` object of /me and GET /billing.
func (t OwnTrial) JSON() map[string]any {
	return map[string]any{"days": OwnTrialDays, "ends_at": t.EndsAt}
}

// StartOwnTrial starts the account's trial if it has never had one and
// returns its end; an account that has had one keeps the end it had. The
// column is never cleared, which is what makes it once per account.
func StartOwnTrial(ctx context.Context, q store.Querier, userID uuid.UUID, now time.Time) (time.Time, error) {
	var ends time.Time
	err := q.QueryRow(ctx, `update users set own_trial_ends_at = coalesce(own_trial_ends_at, $2) where id = $1 returning own_trial_ends_at`,
		userID, now.Add(OwnTrialDays*24*time.Hour).UTC()).Scan(&ends)
	return ends, err
}

// StartOwnTrialIfDue starts u's Own hardware trial when the account,
// with billing enforced, no exemption and no live plan, has a host of its
// own that has joined (I-1814, cr-free P3-1): the trial starts when there
// is something to try, not when a host is added and may never install.
// The gate calls it on a machine's first own-host check, and the dunning
// tick for accounts whose host joined with no machine yet; an account
// that had one keeps it. It returns u's trial as it now stands.
func (g *Gate) StartOwnTrialIfDue(ctx context.Context, q store.Querier, u *store.User) (OwnTrial, error) {
	t := OwnTrialOf(u)
	if u.BillingStatus == "exempt" || !g.Enforce || !t.Available() {
		return t, nil
	}
	if g.Enabled {
		if sub, err := LiveSubscription(ctx, q, u.ID); err != nil || sub != nil {
			return t, err
		}
	}
	if pass, err := ActivePass(ctx, q, u.ID, g.Now()); err != nil || pass != nil {
		return t, err
	}
	var joined bool
	if err := q.QueryRow(ctx, `select exists (select 1 from hosts where owner_account_id = $1 and registered_at is not null
		and state not in ('retired', 'lost'))`, u.ID).Scan(&joined); err != nil || !joined {
		return t, err
	}
	ends, err := StartOwnTrial(ctx, q, u.ID, g.Now())
	if err != nil {
		return t, err
	}
	u.OwnTrialEndsAt = &ends
	return OwnTrialOf(u), nil
}

// LiveOwnHosts lists the account's hosts that are not removed or lost,
// oldest first.
func LiveOwnHosts(ctx context.Context, q store.Querier, userID uuid.UUID) ([]OwnHost, error) {
	rows, err := q.Query(ctx, `select id, name from hosts where owner_account_id = $1 and state not in ('retired', 'lost')
		order by created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OwnHost])
}

// OwnHost is one of an account's live hosts.
type OwnHost struct {
	ID   uuid.UUID
	Name string
}

// OwnNeedsPlanMessage is the refusal of a machine on the account's own
// host with no plan and no trial running (I-1814): the trial ended, or a
// plan ended. It names Own hardware's price from the plan table, and that
// nothing is lost.
func OwnNeedsPlanMessage(t OwnTrial, now time.Time, url string) string {
	what := "Your own hosts need a plan."
	if t.Ended(now) {
		what = fmt.Sprintf("Your Own hardware trial ended on %s.", TrialDay(*t.EndsAt))
	}
	plan, ok := OwnPlan()
	if !ok {
		return what + " Choose a plan at " + url + "."
	}
	return fmt.Sprintf("%s %s is %s a month: choose it at %s.", what, plan.Name, Dollars(plan.PriceCents), url)
}

// TrialDay is how every client names the trial's last day (cr-free
// P3-3): the UTC calendar date, "14 December", so the refusal, the email,
// the CLI and the dashboard never differ by a day near midnight.
func TrialDay(t time.Time) string { return t.UTC().Format("2 January") }

// TrialHostLimitMessage is `POST /hosts`'s refusal of a host past
// OwnTrialHosts (I-1814): the hosts the account has and the plan that
// adds any number, with its price from the plan table.
func TrialHostLimitMessage(have []string, url string) string {
	what := fmt.Sprintf("Your trial includes %d hosts of your own, and you have %s.", OwnTrialHosts, joinAnd(have))
	if plan, ok := OwnPlan(); ok {
		return fmt.Sprintf("%s %s is %s a month for any number: choose it at %s.", what, plan.Name, Dollars(plan.PriceCents), url)
	}
	return what + " Choose a plan at " + url + "."
}

// ExemptHosts is how many hosts a billing-exempt account may own, and
// an api that does not enforce billing. An exempt account pays for
// nothing and is refused nothing (I-1090), and the owner adding their
// own Mac must not have to sell themselves a plan first. It was one, the
// Own hardware plan's figure, then eight so the owner's account could
// hold x86 test hosts beside the Mac (I-1582). Since the Own hardware
// plan sells any number (I-1594) it is that rule too: an account that is
// refused nothing must not be refused what a $10 customer is sold.
const ExemptHosts = UnlimitedHosts

// planHosts is the plan's own answer: the hosts an account's live
// subscription sells it, and ExemptHosts for a billing-exempt account,
// which pays for nothing and is refused nothing (I-1090). It is the one
// implementation of the number: Gate.HostsAllowed adds what only the
// gate knows (billing off, enforcement off) and `POST /hosts` refuses
// past it, LimitsFor reports the same figure as /me's `limits.hosts`,
// and the two therefore cannot tell a user different things.
func planHosts(u *store.User, sub *Sub, pass *UserPass, now time.Time) int {
	if u != nil && u.BillingStatus == "exempt" {
		return ExemptHosts
	}
	if sub != nil && sub.Live() {
		return sub.PlanOrSolo().Hosts
	}
	if pass != nil && pass.Active(now) {
		return pass.PlanInfo().Hosts
	}
	// No plan: the Own hardware trial's OwnTrialHosts while it may start
	// or runs (I-1814), and none once it has ended.
	if u != nil && !OwnTrialOf(u).Ended(now) {
		return OwnTrialHosts
	}
	return 0
}

// HostsAllowed is how many hosts of their own the account may have now:
// the plan's figure, ExemptHosts for a billing-exempt account or an api
// that does not enforce billing, and for an account with no live
// subscription Own hardware's any number while its trial may start or
// runs (I-1814), none once it has ended. A `POST /hosts` past that point
// starts the trial (StartOwnTrial).
func (g *Gate) HostsAllowed(ctx context.Context, q store.Querier, u *store.User) (int, error) {
	if u.BillingStatus == "exempt" || !g.Enforce {
		return ExemptHosts, nil
	}
	now := g.Now()
	sub, err := LiveSubscription(ctx, q, u.ID)
	if err != nil {
		return 0, err
	}
	if sub == nil || !g.Enabled {
		pass, err := ActivePass(ctx, q, u.ID, now)
		if err != nil {
			return 0, err
		}
		return planHosts(u, nil, pass, now), nil
	}
	return planHosts(u, sub, nil, now), nil
}

// FleetAllowed is whether the account's machines may be placed on the
// hosts repose runs: true unless its plan sells no memory there
// (Plan.SellsFleetMemory, which Gate.check reads for the same decision
// on its own side). It
// implements ops.FleetPolicy, which is how the ops engine asks without
// importing this package.
//
// An account with no live subscription in its Own hardware trial is
// false (I-1814): the trial is Own hardware's, which runs nothing on
// repose's servers, and the gate lets its own-host machines through, so
// this is what keeps placement from falling back to the fleet when its
// host is full (the proposal's §3.2 leak). Any other account with no live
// subscription is true: the gate has already refused it with
// subscription_required before placement runs, and false here would turn
// that refusal into a placement failure with a worse sentence. An api that
// does not enforce billing is true for the same reason it lets everything
// else through.
func (g *Gate) FleetAllowed(ctx context.Context, q store.Querier, userID uuid.UUID) (bool, error) {
	if !g.Enforce {
		return true, nil
	}
	u, err := store.GetUser(ctx, q, userID)
	if err != nil {
		return false, err
	}
	if u.BillingStatus == "exempt" {
		return true, nil
	}
	now := g.Now()
	sub, err := LiveSubscription(ctx, q, userID)
	if err != nil {
		return false, err
	}
	if sub == nil || !g.Enabled {
		pass, err := ActivePass(ctx, q, userID, now)
		if err != nil {
			return false, err
		}
		if pass != nil {
			return pass.PlanInfo().SellsFleetMemory(), nil
		}
		// No plan and the trial to come or running: its machines go to
		// its own hosts only. After the trial the gate refuses first.
		return OwnTrialOf(u).Ended(now), nil
	}
	// The same predicate the gate's skip reads (Plan.SellsFleetMemory):
	// a plan with no fleet memory is neither placed on the fleet nor
	// gated by it, and one predicate asked twice cannot drift.
	return sub.PlanFor(sub.Period(now).Start).SellsFleetMemory(), nil
}

// OwnHardwareRequiredMessage is what `POST /hosts` answers an account
// whose plan sells no host of its own: since I-1704 every plan includes
// them, so that is an account with no live plan. It names the price,
// because the customer review found a buyer who committed hardware to
// the product and was never told it costs anything: the CLI has no plan,
// billing or price command, and this refusal is the one place in the
// product that says the number to someone who asked for a host (ENG-39,
// ENG-36).
//
// The figure and the hosted plans' names come from the plan table rather
// than literals, so they cannot drift from PRICING.md the way a second
// copy of a price does. url is Config.BillingURL(). The fake api says the
// same sentence and TestOwnHardwareRefusalIsTheApis holds the two equal.
func OwnHardwareRequiredMessage(url string) string {
	var hosted []string
	for _, p := range HostedPlans() {
		if p.Hosts > 0 {
			hosted = append(hosted, p.Name)
		}
	}
	plan, ok := OwnPlan()
	switch {
	case !ok && len(hosted) == 0:
		// No plan in the table sells a host at all: say what is true
		// rather than quote a price for a plan nobody sells.
		return "Your plan does not include a host of your own. See " + url + "."
	case !ok:
		return fmt.Sprintf("A host of your own needs a plan: %s include them. Choose one at %s.", joinAnd(hosted), url)
	case len(hosted) == 0:
		return fmt.Sprintf("Your plan does not include a host of your own. The %s plan is %s a month for %s: choose it at %s.",
			plan.Name, Dollars(plan.PriceCents), HostsPhrase(plan.Hosts), url)
	}
	return fmt.Sprintf("A host of your own needs a plan. %s is %s a month for %s, and %s include them: choose one at %s.",
		plan.Name, Dollars(plan.PriceCents), HostsPhrase(plan.Hosts), joinAnd(hosted), url)
}

// Dollars prints a price the way the product says it: "$10", and "$10.50"
// when the cents are not whole.
func Dollars(cents int64) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

// HostedRefusal is the refusal a project that asked for the hosted fleet
// gets when its plan sells no memory there. It names the one way out:
// the machine runs on the account's own host, or the account changes
// plan.
func (g *Gate) HostedRefusal(plan string) *Refusal {
	return &Refusal{
		Reason:  ReasonHostedPlanRequired,
		Message: "Your plan runs machines on your own host. Choose a plan at " + g.cfg.BillingURL() + " to run one on repose's servers.",
		Detail:  map[string]any{"reason": ReasonHostedPlanRequired, "plan": plan},
	}
}
