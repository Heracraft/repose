package billing

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// The compute gate (api.md "Usage and billing", the payment_required
// table; PRICING.md "What a plan means, in rules"). Every place compute is
// asked for goes through Check: create, start, restore, a class
// change, growing a volume. The refusal carries detail.reason and a
// message that is the whole sentence, so an older CLI that prints it is
// right.

// Reasons of a payment_required refusal.
const (
	ReasonSubscriptionRequired = "subscription_required"
	ReasonPlanLimit            = "plan_limit"
	ReasonDiskLimit            = "disk_limit"
	ReasonEgressLimit          = "egress_limit"
	ReasonPastDue              = "past_due"
	ReasonSuspended            = "suspended"
)

// Refusal is a payment_required error with its reason and detail.
type Refusal struct {
	Reason  string
	Message string
	Detail  map[string]any
}

func (r *Refusal) Error() string { return "payment_required: " + r.Message }

// PaymentRequired is the whole sentence the user reads, for a package the
// billing package depends on and so cannot name Refusal (ops).
func (r *Refusal) PaymentRequired() string { return r.Message }

// Request is what the caller is about to do: start a machine of Class
// (empty when no memory is asked for), on behalf of Project (uuid.Nil
// for a new one), which is excluded from the running memory it is
// checked against. Disk asks the disk question (DECISIONS I-585): the
// action may make the projects hold more (a create, a restore as a new
// project, growing a volume). AddHeldBytes is what it adds at once (a
// new volume's first bytes, the copy of a source's), 0 for growing a
// volume, which raises only the ceiling. VolumeBytes is
// the disk size asked for, new or grown: one project's disk may be at
// most the plan's whole disk.
//
// Resume is the api starting a machine a host restart stopped (DECISIONS
// I-645): it was running when the host went down, and a past_due account's
// machines keep running (billing.md, day 0), so past_due lets it through.
// Every other refusal still applies.
//
// OwnHost is the action happening on a host the account owns (DECISIONS
// I-1704): a new machine placement will put on one, or a copy of a
// machine that lives on one. Such a machine counts nothing against any
// plan, so no memory, disk or egress refusal applies to it; the account's
// standing (no plan, past due, suspended) still does. For an existing
// Project the gate reads where it lives itself (OnOwnHost), so a caller
// sets OwnHost only for a machine that has no row yet.
type Request struct {
	Class        string
	Disk         bool
	AddHeldBytes int64
	VolumeBytes  int64
	Project      uuid.UUID
	Resume       bool
	OwnHost      bool
}

// OnOwnHost reports whether the project lives on a host its account owns
// (DECISIONS I-1704), the same term RunningMemory excludes by.
// OnOwnHost reports whether projectID sits on a host the project's
// account owns.
func OnOwnHost(ctx context.Context, q store.Querier, projectID uuid.UUID) (bool, error) {
	if projectID == uuid.Nil {
		return false, nil
	}
	var own bool
	err := q.QueryRow(ctx, `select exists (select 1 from projects p join hosts h on h.id = p.host_id
		where p.id = $1 and h.owner_account_id = p.user_id)`, projectID).Scan(&own)
	return own, err
}

// OnFleetHost reports whether projectID sits on a host repose owns.
func OnFleetHost(ctx context.Context, q store.Querier, projectID uuid.UUID) (bool, error) {
	if projectID == uuid.Nil {
		return false, nil
	}
	var fleet bool
	err := q.QueryRow(ctx, `select exists (select 1 from projects p join hosts h on h.id = p.host_id
		where p.id = $1 and h.owner_account_id is null)`, projectID).Scan(&fleet)
	return fleet, err
}

// Gate decides.
type Gate struct {
	pool *db.Pool
	cfg  Config
	log  *slog.Logger
	m    *metrics.M
	// Enabled is whether Polar is configured; without it every non-exempt
	// user is refused with subscription_required (I-289).
	Enabled bool
	// Enforce is BILLING_ENFORCE (§8); false lets everything through.
	Enforce bool
	Now     func() time.Time
}

// NewGate builds the gate.
func NewGate(pool *db.Pool, cfg Config, m *metrics.M, log *slog.Logger) *Gate {
	if log == nil {
		log = obs.NewLogger(obs.LogOptions{Component: obs.ComponentAPI, Writer: io.Discard})
	}
	return &Gate{pool: pool, cfg: cfg, log: log.With("component", obs.ComponentAPI), m: m, Enabled: cfg.Enabled(), Enforce: cfg.Enforce, Now: time.Now}
}

// Config returns the gate's billing configuration (including CloudTrial policy).
func (g *Gate) Config() Config {
	if g == nil {
		return Config{}
	}
	return g.cfg
}

// Check returns nil or a *Refusal (or a database error).
func (g *Gate) Check(ctx context.Context, u *store.User, req Request) error {
	return g.CheckIn(ctx, g.pool, u, req)
}

// CheckIn is Check reading through q: a caller holding a transaction
// passes it, so the check takes no second connection from the pool.
func (g *Gate) CheckIn(ctx context.Context, q store.Querier, u *store.User, req Request) error {
	if u.BillingStatus == "exempt" || !g.Enforce {
		return nil
	}
	r, err := g.check(ctx, q, u, req)
	if err != nil {
		return err
	}
	if r != nil {
		g.refused(u, r)
		return r
	}
	return nil
}

// refused counts and logs a refusal.
func (g *Gate) refused(u *store.User, r *Refusal) {
	plan, _ := r.Detail["plan"].(string)
	if plan == "" {
		// subscription_required and suspended carry no plan: the
		// account has none. The label is never empty, so a panel
		// grouping by it reads the same word every time (I-802).
		plan = "none"
	}
	if g.m != nil {
		g.m.BillingGateRefusedTotal.WithLabelValues(r.Reason, plan).Inc()
	}
	g.log.Info("compute refused by the billing gate", "event", obs.EventBillingGateRefused, "user_id", u.ID.String(), "reason", r.Reason, "plan", plan)
}

// Suspended is the refusal a suspended account gets, from the gate and
// from every route the account may not call (api.md "payment_required").
func (g *Gate) Suspended() *Refusal {
	return &Refusal{Reason: ReasonSuspended, Message: fmt.Sprintf("Your account is suspended. Pay at %s to lift it, or email support.", g.cfg.BillingURL()), Detail: map[string]any{"reason": ReasonSuspended}}
}

func (g *Gate) check(ctx context.Context, q store.Querier, u *store.User, req Request) (*Refusal, error) {
	url := g.cfg.BillingURL()
	if u.SuspendedAt != nil || u.BillingStatus == "suspended" {
		return g.Suspended(), nil
	}
	sub, err := LiveSubscription(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	now := g.Now()
	if sub == nil || !g.Enabled {
		// Hosted trial pass (DECISIONS I-2111, I-2112): enforced with the
		// pass's real plan limits (memory, disk, 1x egress) whenever no paid
		// subscription is active.
		pass, err := ActivePass(ctx, q, u.ID, now)
		if err != nil {
			return nil, err
		}
		if pass != nil {
			return g.checkPlan(ctx, q, u, req, pass.EffectivePlan(), pass.Period(), true, pass.IsCloudTrial(), url)
		}
		// The Own hardware trial (DECISIONS I-1814): while it runs, a
		// machine on a host the account owns runs, as on Own hardware; once
		// it has ended, or a plan has, such a machine needs a plan, in
		// words that name Own hardware's price. A machine on repose's
		// servers needs a plan either way.
		own := req.OwnHost
		if !own {
			if own, err = OnOwnHost(ctx, q, req.Project); err != nil {
				return nil, err
			}
		}
		trial := OwnTrialOf(u)
		if own && !trial.Ended(now) {
			// Before the trial starts (a host still installing, or an
			// account that had hosts before the trial existed, cr-free
			// P2-1) and while it runs. A joined host starts it here.
			if _, err := g.StartOwnTrialIfDue(ctx, q, u); err != nil {
				return nil, err
			}
			return nil, nil
		}
		msg := fmt.Sprintf("Choose a plan at %s first.", url)
		if own {
			msg = OwnNeedsPlanMessage(trial, now, url)
		} else if latest, err := LatestPass(ctx, q, u.ID); err != nil {
			return nil, err
		} else if latest != nil && latest.Ended(now) {
			msg = PassNeedsPlanMessage(latest, url)
		}
		r := &Refusal{Reason: ReasonSubscriptionRequired, Message: msg, Detail: map[string]any{"reason": ReasonSubscriptionRequired, "waitlist": nil}}
		if place, err := WaitlistPlace(ctx, q, u.ID); err != nil {
			return nil, err
		} else if place != nil && place.Position > 0 && !own {
			// The waitlist is for repose's servers; Own hardware holds no
			// seat, so its sentence stays its own.
			r.Detail["waitlist"] = map[string]any{"position": place.Position, "joined_at": place.JoinedAt}
			email := ""
			if u.Email != nil {
				email = *u.Email
			}
			r.Message = waitlist.Message(place.Position, email)
		}
		return r, nil
	}
	period := sub.Period(now)
	plan := sub.PlanFor(period.Start)
	if (sub.Status == StatusPastDue || u.BillingStatus == "past_due") && !req.Resume {
		return &Refusal{Reason: ReasonPastDue, Message: fmt.Sprintf("Your last payment failed. Update your card at %s to start machines again.", url), Detail: map[string]any{"reason": ReasonPastDue, "plan": plan.ID}}, nil
	}
	return g.checkPlan(ctx, q, u, req, plan, period, false, false, url)
}

func (g *Gate) checkPlan(ctx context.Context, q store.Querier, u *store.User, req Request, plan Plan, period Period, isPass, isTrial bool, url string) (*Refusal, error) {
	own := req.OwnHost
	if !own {
		var err error
		if own, err = OnOwnHost(ctx, q, req.Project); err != nil {
			return nil, err
		}
	}
	if own {
		// A machine on a host the account owns counts nothing against the
		// plan, on every plan (DECISIONS I-1704): the host's memory and
		// disk are its limits and its traffic leaves the user's own
		// network. A hosted plan's memory, disk and egress are for
		// repose's servers. The refusals above still apply.
		return nil, nil
	}
	if !plan.SellsFleetMemory() {
		// If this project already lives on one of repose's servers (e.g.
		// created during a hosted pass or hosted plan before switching to
		// Own hardware), refuse starting it on the fleet.
		if fleet, err := OnFleetHost(ctx, q, req.Project); err != nil {
			return nil, err
		} else if fleet {
			return g.HostedRefusal(plan.ID), nil
		}
		// A plan that sells no memory on repose's hosts refuses nothing
		// by memory, disk or egress: the machine runs on the user's own
		// host, whose memory and disk are the limits, and whose traffic
		// leaves their own network (DECISIONS I-1364). Everything above
		// this line still applies: a suspended account, no subscription
		// and a failed payment refuse a start as they do on any plan.
		//
		// This skip is safe only because placement keeps such an account
		// off the hosts repose bought (Gate.FleetAllowed, DECISIONS
		// I-1366), and the two read one predicate so they cannot drift:
		// relax the placement term and this gate silently stops metering
		// the fleet, with no test failing. The test that does fail is
		// TestAPlanThatSellsFleetMemoryIsGatedOnIt, which gives the
		// own-hardware plan fleet memory and expects every refusal back.
		// The condition is the plan's memory, not its host count: a plan
		// that sold a host and fleet memory both is placed on the fleet
		// and must be metered there.
		return nil, nil
	}
	var (
		egress int64
		err    error
	)
	if isTrial {
		egress, err = PeriodEgressLive(ctx, q, u.ID, period)
	} else {
		egress, err = PeriodEgress(ctx, q, u.ID, period)
	}
	if err != nil {
		return nil, err
	}
	if isPass {
		if PassEgressStops(plan, egress) {
			return passEgressRefusal(plan, egress, url, isTrial), nil
		}
	} else if plan.EgressStops(egress) {
		return &Refusal{Reason: ReasonEgressLimit,
			Message: fmt.Sprintf("Your machines on repose's servers are stopped until %s: this period's egress passed %d GB, four times the %s plan's %d GB allowance. Upgrade at %s, or wait for the period to end.",
				period.End.Format("2 January"), plan.EgressHardStopBytes()>>30, plan.Name, plan.EgressGB, url),
			Detail: map[string]any{"reason": ReasonEgressLimit, "plan": plan.ID, "limit_gb": plan.EgressHardStopBytes() >> 30, "used_gb": GBCeil(egress), "until": period.End}}, nil
	}
	if req.Class != "" {
		if r, err := memoryRefusal(ctx, q, u.ID, plan, req.Class, req.Project, isPass, isTrial, url); r != nil || err != nil {
			return r, err
		}
	}
	if req.Disk {
		// The plan's disk counts the bytes the projects' volumes hold,
		// not their sizes (I-585). Starting a stopped project is never
		// refused for disk: its bytes are already counted, and starting
		// it is how files are deleted to get under.
		limit := int64(plan.DiskGB) << 30
		if req.VolumeBytes > limit {
			noun := "plan"
			action := fmt.Sprintf("Upgrade at %s.", url)
			if isTrial {
				noun = "free trial"
				action = fmt.Sprintf("Choose a plan at %s.", url)
			} else if isPass {
				noun = "pass"
				action = fmt.Sprintf("Choose a plan at %s.", url)
			}
			return &Refusal{Reason: ReasonDiskLimit,
				Message: fmt.Sprintf("Your %s %s has %d GB of disk, so one project's disk can be at most %d GB. %s", plan.Name, noun, plan.DiskGB, plan.DiskGB, action),
				Detail:  map[string]any{"reason": ReasonDiskLimit, "plan": plan.ID, "limit_gb": plan.DiskGB, "volume_gb": GBCeil(req.VolumeBytes)}}, nil
		}
		held, _, err := HeldFleetDisk(ctx, q, u.ID)
		if err != nil {
			return nil, err
		}
		if held+req.AddHeldBytes > limit {
			return &Refusal{Reason: ReasonDiskLimit, Message: diskLimitMessage(plan, held, req.AddHeldBytes, isPass, isTrial, url),
				Detail: map[string]any{"reason": ReasonDiskLimit, "plan": plan.ID, "limit_gb": plan.DiskGB, "used_gb": GBCeil(held), "held_gb": gbTenths(held), "need_gb": gbTenths(req.AddHeldBytes)}}, nil
		}
	}
	return nil, nil
}

// memoryRefusal is the plan_limit question: does a machine of class fit
// beside the machines that hold the plan's memory now, project left out.
func memoryRefusal(ctx context.Context, q store.Querier, userID uuid.UUID, plan Plan, class string, project uuid.UUID, isPass, isTrial bool, url string) (*Refusal, error) {
	running, usedGB, err := RunningMemory(ctx, q, userID, project)
	if err != nil {
		return nil, err
	}
	if usedGB+ClassMemoryGB(class) <= plan.MemoryGB {
		return nil, nil
	}
	slugs := make([]string, 0, len(running))
	holders := make([]map[string]any, 0, len(running))
	for _, p := range running {
		slugs = append(slugs, p.Slug)
		h := map[string]any{
			"id":         p.ID.String(),
			"slug":       p.Slug,
			"class":      p.Class,
			"memory_gb":  ClassMemoryGB(p.Class),
			"state":      p.State,
			"can_freeze": p.CanFreeze,
		}
		if p.RestingTier != "" {
			h["resting_tier"] = p.RestingTier
		}
		if p.FreezeReason != "" {
			h["freeze_reason"] = p.FreezeReason
		}
		holders = append(holders, h)
	}
	return &Refusal{Reason: ReasonPlanLimit, Message: planLimitMessage(plan, class, slugs, isPass, isTrial, url),
		Detail: map[string]any{"reason": ReasonPlanLimit, "plan": plan.ID, "limit_gb": plan.MemoryGB, "used_gb": usedGB, "projects": slugs, "holders": holders}}, nil
}

// diskLimitMessage is the disk_limit sentence: what the projects hold
// against the plan's disk and, when this would take them past it, about
// how much it adds. A deleted file stops counting when the guest trims
// its disk: daily, and when the machine stops (I-585).
func diskLimitMessage(plan Plan, held, add int64, isPass, isTrial bool, url string) string {
	noun := "plan"
	fix := fmt.Sprintf("Destroy a project, or delete files in one (they stop counting within a day, or when it stops), or upgrade at %s.", url)
	if isTrial {
		noun = "free trial"
		fix = fmt.Sprintf("Destroy a project, or delete files in one (they stop counting within a day, or when it stops), or choose a plan at %s.", url)
	} else if isPass {
		noun = "pass"
		fix = fmt.Sprintf("Destroy a project, or delete files in one (they stop counting within a day, or when it stops), or choose a plan at %s.", url)
	}
	if held >= int64(plan.DiskGB)<<30 || add <= 0 {
		return fmt.Sprintf("Your projects hold %s GB and your %s %s has %d GB of disk. %s", fmtGB(held), plan.Name, noun, plan.DiskGB, fix)
	}
	return fmt.Sprintf("Your projects hold %s GB and your %s %s has %d GB of disk; this needs about %s GB more. %s", fmtGB(held), plan.Name, noun, plan.DiskGB, fmtGB(add), fix)
}

// fmtGB prints bytes as GB rounded up to a tenth, without a trailing
// ".0": 1.5, 104, 0.1.
func fmtGB(bytes int64) string {
	return strconv.FormatFloat(gbTenths(bytes), 'f', -1, 64)
}

// PlanLimitMessage names the machines using the memory, or the class that
// does not fit at all: "Your Solo plan runs 8 GB at once and todo-app is
// using it. Stop it, or upgrade at https://repose.run/billing."
// The fake api sends the same words; its test holds them equal.
func PlanLimitMessage(plan Plan, class string, slugs []string, url string) string {
	return planLimitMessage(plan, class, slugs, false, false, url)
}

func planLimitMessage(plan Plan, class string, slugs []string, isPass, isTrial bool, url string) string {
	noun := "plan"
	action := fmt.Sprintf("upgrade at %s", url)
	if isTrial {
		noun = "free trial"
		action = fmt.Sprintf("choose a plan at %s", url)
	} else if isPass {
		noun = "pass"
		action = fmt.Sprintf("choose a plan at %s", url)
	}
	need := ClassMemoryGB(class)
	if need > plan.MemoryGB {
		if isPass {
			return fmt.Sprintf("Your %s %s runs %d GB at once and an %s machine needs %d GB. Choose %s at %s.", plan.Name, noun, plan.MemoryGB, class, need, SmallestFor(class).Name, url)
		}
		return fmt.Sprintf("Your %s plan runs %d GB at once and an %s machine needs %d GB. Upgrade to %s at %s.", plan.Name, plan.MemoryGB, class, need, SmallestFor(class).Name, url)
	}
	switch len(slugs) {
	case 0:
		if isPass {
			return fmt.Sprintf("Your %s %s runs %d GB at once. Choose a plan at %s.", plan.Name, noun, plan.MemoryGB, url)
		}
		return fmt.Sprintf("Your %s plan runs %d GB at once. Upgrade at %s.", plan.Name, plan.MemoryGB, url)
	case 1:
		return fmt.Sprintf("Your %s %s runs %d GB at once and %s is using it. Stop it, or %s.", plan.Name, noun, plan.MemoryGB, slugs[0], action)
	}
	return fmt.Sprintf("Your %s %s runs %d GB at once and %s are using it. Stop one, or %s.", plan.Name, noun, plan.MemoryGB, joinAnd(slugs), action)
}

func joinAnd(s []string) string {
	if len(s) <= 1 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// Limits is the `limits` block of /me: the account's project cap
// (running or stopped, the same on every plan, I-569), whether xl fits,
// memory, disk and egress. An exempt account, or one without a plan, has
// the operator-set xl_limit and the Solo plan's other numbers, which is
// what an operator's own account works within (I-16).
type Limits struct {
	Projects int
	XL       int
	MemoryGB int
	DiskGB   int
	EgressGB int
	// Hosts is how many hosts of their own the account may register: the
	// plan's (DECISIONS I-1364), any number on every plan since I-1704,
	// and without a plan any number while the Own hardware trial may
	// start or runs, else 0 (I-1814). POST /hosts refuses past it (item
	// 19a).
	Hosts int
	Plan  *Plan
}

// LimitsFor computes a user's limits from their live subscription, with
// the egress allowance of the current period (DECISIONS I-497).
func LimitsFor(u *store.User, sub *Sub) Limits { return LimitsAt(u, sub, time.Now()) }

// LimitsAt is LimitsFor at now, the gate's clock (cr-free P3-7).
func LimitsAt(u *store.User, sub *Sub, now time.Time) Limits {
	return LimitsAtWithPass(u, sub, nil, now)
}

// LimitsAtWithPass computes a user's limits from their live subscription or,
// when none exists, an active hosted pass (DECISIONS I-2111).
func LimitsAtWithPass(u *store.User, sub *Sub, pass *UserPass, now time.Time) Limits {
	if sub != nil && sub.Live() {
		p := sub.PlanFor(sub.Period(now).Start)
		xl := 0
		if p.AllowsXL() {
			xl = 1
		}
		// An own-hardware plan's memory, disk and egress are 0, which is
		// what "no limit from the plan" looks like here: the client reads
		// 0 as "the plan does not cap this" and prints no figure against
		// it (internal/cli's planLine), and hosts is the one limit it has.
		return Limits{Projects: AccountProjectCap(u.ProjectLimit), XL: xl, MemoryGB: p.MemoryGB, DiskGB: p.DiskGB, EgressGB: p.EgressGB, Hosts: planHosts(u, sub, pass, now), Plan: &p}
	}
	if u.BillingStatus != "exempt" && pass != nil && pass.Active(now) {
		p := pass.EffectivePlan()
		xl := 0
		if p.AllowsXL() {
			xl = 1
		}
		return Limits{Projects: AccountProjectCap(u.ProjectLimit), XL: xl, MemoryGB: p.MemoryGB, DiskGB: p.DiskGB, EgressGB: p.EgressGB, Hosts: planHosts(u, nil, pass, now), Plan: &p}
	}
	l := Limits{Projects: AccountProjectCap(u.ProjectLimit), XL: u.XLLimit, MemoryGB: Solo.MemoryGB, DiskGB: Solo.DiskGB, EgressGB: Solo.EgressGB}
	if u.BillingStatus == "exempt" {
		// An exempt account is not gated on memory or disk; its limits
		// block says what the biggest plan would allow.
		l.MemoryGB, l.DiskGB, l.EgressGB = Pro.MemoryGB, Pro.DiskGB, Pro.EgressGB
		if l.XL == 0 {
			l.XL = 1
		}
	}
	l.Hosts = planHosts(u, sub, nil, now)
	return l
}

// JSON is the /me limits object.
func (l Limits) JSON() map[string]any {
	return map[string]any{"projects": l.Projects, "xl": l.XL, "memory_gb": l.MemoryGB, "disk_gb": l.DiskGB, "egress_gb": l.EgressGB, "hosts": l.Hosts}
}

// Place is a user's waitlist row as /me, /billing and the gate report it.
type Place struct {
	Position  int
	JoinedAt  time.Time
	InvitedAt *time.Time
	HoldUntil *time.Time
}

// WaitlistPlace reads the user's waitlist place from the 0008 schema
// (I-290): the position among waiting users of live accounts, oldest
// first, or the invitation and its hold. nil when the user holds no place
// (never joined, converted, lapsed (I-1033), billing-exempt (I-1090), or
// suspended, cancelled or deleted). The exempt filter is on both sides of
// the count, so this position and store.waitlistSQL's agree.
func WaitlistPlace(ctx context.Context, q store.Querier, userID uuid.UUID) (*Place, error) {
	var p Place
	var converted, lapsed *time.Time
	err := q.QueryRow(ctx, `select w.joined_at, w.invited_at, w.hold_until, w.converted_at, w.lapsed_at,
		coalesce((select count(*) from waitlist w2 join users u2 on u2.id = w2.user_id
			where w2.invited_at is null and w2.converted_at is null and w2.lapsed_at is null and u2.suspended_at is null and u2.cancelled_at is null and u2.deleted_at is null
			and u2.billing_status <> 'exempt'
			and (w2.joined_at, w2.user_id) <= (w.joined_at, w.user_id)), 0)::integer
		from waitlist w join users u on u.id = w.user_id
		where w.user_id = $1 and u.suspended_at is null and u.cancelled_at is null and u.deleted_at is null
		  and u.billing_status <> 'exempt'`, userID).
		Scan(&p.JoinedAt, &p.InvitedAt, &p.HoldUntil, &converted, &lapsed, &p.Position)
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if converted != nil || lapsed != nil {
		return nil, nil
	}
	// A hold that ran out and the tick has not lapsed yet: no place
	// either, rather than "0th of N waiting" for up to a minute.
	if p.InvitedAt != nil && (p.HoldUntil == nil || !p.HoldUntil.After(time.Now())) {
		return nil, nil
	}
	if p.InvitedAt != nil {
		p.Position = 0
	}
	return &p, nil
}

// JSON is the /me and /billing `waitlist` object.
func (p *Place) JSON() any {
	if p == nil {
		return nil
	}
	return map[string]any{"position": p.Position, "joined_at": p.JoinedAt, "invited_at": p.InvitedAt, "hold_until": p.HoldUntil}
}
