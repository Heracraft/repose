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
	// ReasonHostLimit is the Free plan's one host (DECISIONS I-1814):
	// `POST /hosts` for a second, and a create or a start while the
	// account holds more hosts than Free includes, as 402
	// payment_required. A plan with a finite Plan.Hosts answers it as
	// 409 conflict on `POST /hosts`, as before I-1814.
	ReasonHostLimit = "host_limit"
)

// FreeOwnHosts is the Free plan (DECISIONS I-1814): how many hosts of
// their own an account with no plan may register and run machines on,
// at no charge and with no card. It is the one place the number is
// written; /me reports it as limits.hosts and GET /billing as
// free_hosts, and the CLI, the dashboard and the fake api read it from
// there.
const FreeOwnHosts = 1

// OwnHost is one of an account's live hosts, as the Free plan counts
// them.
type OwnHost struct {
	ID   uuid.UUID
	Name string
}

// LiveOwnHosts lists the account's hosts that are not removed or lost,
// oldest first: the order the Free plan keeps them in (I-1814). The
// first FreeOwnHosts are the ones its machines keep running on.
func LiveOwnHosts(ctx context.Context, q store.Querier, userID uuid.UUID) ([]OwnHost, error) {
	rows, err := q.Query(ctx, `select id, name from hosts where owner_account_id = $1 and state not in ('retired', 'lost')
		order by created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OwnHost])
}

// PastFree splits an account's live hosts (oldest first) into the ones
// the Free plan includes and the ones past it.
func PastFree(hosts []OwnHost) (kept, past []OwnHost) {
	if len(hosts) <= FreeOwnHosts {
		return hosts, nil
	}
	return hosts[:FreeOwnHosts], hosts[FreeOwnHosts:]
}

func hostNames(hosts []OwnHost) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, h.Name)
	}
	return out
}

// FreeHostLimitMessage is `POST /hosts`'s refusal of a host past the Free
// plan's (I-1814, I-1724's shape: what, then the one action): the hosts
// the account has, and the plan that adds more, with its price from the
// plan table. The CLI prints it on two lines, split after the first
// sentence; the dashboard shows it as it comes.
func FreeHostLimitMessage(have []string, url string) string {
	what := fmt.Sprintf("Free includes %s of your own, and you have %s.", HostsPhrase(FreeOwnHosts), joinAnd(have))
	if plan, ok := OwnPlan(); ok {
		return fmt.Sprintf("%s %s adds more for %s a month: %s", what, plan.Name, Dollars(plan.PriceCents), url)
	}
	return fmt.Sprintf("%s A plan adds more: %s", what, url)
}

// FreeOverLimitMessage is the refusal of a create or a start on an
// account with no plan that holds more hosts than Free includes, which is
// a plan that ended (I-1814, the owner's ruling of 2026-11-30): nothing
// was deleted, and it names the hosts to remove.
func FreeOverLimitMessage(past []string, url string) string {
	verb, them := "is", "it"
	if len(past) > 1 {
		verb, them = "are", "them"
	}
	return fmt.Sprintf("Free includes %s of your own, and %s %s past it. Remove %s, or choose a plan at %s",
		HostsPhrase(FreeOwnHosts), joinAnd(past), verb, them, url)
}

// OnFree reports whether the Free plan is what u has now: billing is
// enforced, the account is not exempt, and it holds no live subscription
// (or the api sells none). Such an account may own FreeOwnHosts hosts
// and run machines on them, and nothing on repose's servers.
func (g *Gate) OnFree(ctx context.Context, q store.Querier, u *store.User) (bool, error) {
	if u.BillingStatus == "exempt" || !g.Enforce {
		return false, nil
	}
	if !g.Enabled {
		return true, nil
	}
	sub, err := LiveSubscription(ctx, q, u.ID)
	return sub == nil, err
}

// freeCheck is the gate for a Free account's machine on a host it owns
// (I-1814): allowed, unless the account holds more hosts than Free
// includes. Then a machine on one of the oldest FreeOwnHosts hosts still
// starts, and a machine on another, or any new one, is refused naming the
// hosts past the limit.
func (g *Gate) freeCheck(ctx context.Context, q store.Querier, u *store.User, req Request) (*Refusal, error) {
	hosts, err := LiveOwnHosts(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	kept, past := PastFree(hosts)
	if len(past) == 0 {
		return nil, nil
	}
	if req.Project != uuid.Nil {
		var host *uuid.UUID
		if err := q.QueryRow(ctx, "select host_id from projects where id = $1", req.Project).Scan(&host); err != nil {
			return nil, err
		}
		for _, h := range kept {
			if host != nil && *host == h.ID {
				return nil, nil
			}
		}
	}
	names := hostNames(past)
	return &Refusal{Reason: ReasonHostLimit, Message: FreeOverLimitMessage(names, g.cfg.BillingURL()),
		Detail: map[string]any{"reason": ReasonHostLimit, "limit": FreeOwnHosts, "hosts": names}}, nil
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
func planHosts(u *store.User, sub *Sub) int {
	if u != nil && u.BillingStatus == "exempt" {
		return ExemptHosts
	}
	if sub != nil && sub.Live() {
		return sub.PlanOrSolo().Hosts
	}
	return FreeOwnHosts
}

// HostsAllowed is how many hosts of their own the account may have now:
// the plan's figure, ExemptHosts for a billing-exempt account or an api
// that does not enforce billing, and FreeOwnHosts for an account with no
// live subscription (the Free plan, I-1814).
func (g *Gate) HostsAllowed(ctx context.Context, q store.Querier, u *store.User) (int, error) {
	if u.BillingStatus == "exempt" || !g.Enforce {
		return ExemptHosts, nil
	}
	sub, err := LiveSubscription(ctx, q, u.ID)
	if err != nil {
		return 0, err
	}
	if sub == nil || !g.Enabled {
		return FreeOwnHosts, nil
	}
	return planHosts(u, sub), nil
}

// FleetAllowed is whether the account's machines may be placed on the
// hosts repose runs: true unless its plan sells no memory there
// (Plan.SellsFleetMemory, which Gate.check reads for the same decision
// on its own side). It
// implements ops.FleetPolicy, which is how the ops engine asks without
// importing this package.
//
// An account with no live subscription is false: it is on the Free plan
// (I-1814), whose machines run on its own host only. The gate lets such
// a machine through because it goes to a host the account owns, so this
// is what keeps placement from falling back to the fleet when that host
// is full: the leak of the proposal's §3.2. An api that does not enforce
// billing is true for the same reason it lets everything else through.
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
	sub, err := LiveSubscription(ctx, q, userID)
	if err != nil {
		return false, err
	}
	if sub == nil || !g.Enabled {
		return false, nil
	}
	// The same predicate the gate's skip reads (Plan.SellsFleetMemory):
	// a plan with no fleet memory is neither placed on the fleet nor
	// gated by it, and one predicate asked twice cannot drift.
	return sub.PlanFor(sub.Period(g.Now()).Start).SellsFleetMemory(), nil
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
