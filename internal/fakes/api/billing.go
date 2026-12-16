package api

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/api/waitlist"
)

// Plans, seats and the waitlist as docs/interfaces/api.md "Usage and
// billing" describes them (DECISIONS I-289, I-290). The numbers are
// docs/PRICING.md's; the fake keeps them here rather than importing
// internal/billing so that a change to the real table is a deliberate
// change to the contract the dashboard tests run against.

// Billing modes for SetBilling. "off" is the api without POLAR_ACCESS_TOKEN:
// every billing route answers 503 billing_disabled and the account is
// exempt, so compute is allowed (the default, which is what every test
// that is not about billing wants). The other modes have billing on.
const (
	BillingOff       = "off"
	BillingNone      = "none"      // an account with no plan yet
	BillingTrial     = "trial"     // a trialing subscription
	BillingActive    = "active"    // a paid subscription
	BillingPastDue   = "past_due"  // the last payment failed, day 0 to 3
	BillingSuspended = "suspended" // three days past due; machines were stopped
	BillingExempt    = "exempt"    // billing on, this account is exempt
)

var billingModes = map[string]bool{
	BillingOff: true, BillingNone: true, BillingTrial: true, BillingActive: true,
	BillingPastDue: true, BillingSuspended: true, BillingExempt: true,
}

// PlanDef is one row of GET /billing's plans (docs/PRICING.md).
type PlanDef struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	PriceCents       int64  `json:"price_cents"`
	AnnualPriceCents int64  `json:"annual_price_cents"`
	Currency         string `json:"currency"`
	TrialDays        int    `json:"trial_days"`
	Seats            int    `json:"seats"`
	MemoryGB         int    `json:"memory_gb"`
	DiskGB           int    `json:"disk_gb"`
	EgressGB         int    `json:"egress_gb"`
	// Hosts is how many hosts of their own the account may register:
	// any number on every plan since I-1704 (billing.Plan.Hosts).
	Hosts int `json:"hosts"`
	// ProjectLimit is ProjectCap on every plan; the api keeps sending it
	// for one release after I-569.
	ProjectLimit int `json:"project_limit"`
	// IntroPriceCents and IntroMonths are the introductory price; 0 for none.
	IntroPriceCents int64 `json:"intro_price_cents"`
	IntroMonths     int   `json:"intro_months"`
	IntroEgressGB   int   `json:"intro_egress_gb"`
}

// Plans is docs/PRICING.md's table: the hosted plans, which every seat,
// memory and disk figure belongs to. The Own hardware plan is OwnPlan,
// and GET /billing lists it only where the deployment sells it
// (SetBillingState's own_for_sale, the fake's stand-in for the api's
// POLAR_PRODUCT_OWN; DECISIONS I-1364).
var Plans = []PlanDef{
	{ID: "solo", Name: "Solo", PriceCents: 2900, AnnualPriceCents: 27600, Currency: "USD", TrialDays: 7, Seats: 1, MemoryGB: 8, DiskGB: 100, EgressGB: 1000, Hosts: unlimitedHosts, ProjectLimit: ProjectCap},
	{ID: "plus", Name: "Plus", PriceCents: 5500, AnnualPriceCents: 52800, Currency: "USD", TrialDays: 7, Seats: 2, MemoryGB: 16, DiskGB: 250, EgressGB: 2000, Hosts: unlimitedHosts, ProjectLimit: ProjectCap},
	{ID: "pro", Name: "Pro", PriceCents: 10900, AnnualPriceCents: 104400, Currency: "USD", TrialDays: 7, Seats: 4, MemoryGB: 32, DiskGB: 500, EgressGB: 4000, Hosts: unlimitedHosts, ProjectLimit: ProjectCap},
}

// OwnPlan is the Own hardware plan (billing.Own, DECISIONS I-1364): $10 a
// month for any number of hosts the user owns (I-1594). It sells no
// memory, disk or egress of ours, so those are 0 and no gate of theirs
// refuses anything; the hosts' own memory and disk are the limits.
// No Polar trial since I-1814: its trial is repose's (ownTrialDays).
var OwnPlan = PlanDef{ID: "own", Name: "Own hardware", PriceCents: 1000, Currency: "USD", TrialDays: 0, Hosts: unlimitedHosts, ProjectLimit: ProjectCap}

// ownTrialDays is billing.OwnTrialDays: the Own hardware trial, 14 days
// with no card, kept in repose, started by an account's first host with
// no plan (DECISIONS I-1814). TestOwnTrialIsTheApis holds the two equal.
const ownTrialDays = 14

// ownTrialHosts is billing.OwnTrialHosts: the hosts an account may have
// before and during its trial.
const ownTrialHosts = 3

// unlimitedHosts is billing.UnlimitedHosts: the hosts figure of a plan
// that sells any number (I-1594), a finite number so every comparison
// reads it right. TestUnlimitedHostsIsTheApis holds the two equal.
const unlimitedHosts = math.MaxInt32

// ProjectCap is how many live projects, running or stopped, an account
// may have on every plan (billing.ProjectCap, DECISIONS I-569).
const ProjectCap = 100

// hostedPlan reports whether the plan is one of the hosted products
// rather than the Own hardware one (billing.Plan.OwnHardware): the one
// that sells fleet memory, since every plan sells hosts (I-1704). It
// answers which product a plan is, for the change-of-kind refusal; what
// the plan sells on the fleet is its MemoryGB, which is what the gate
// reads.
func hostedPlan(p *PlanDef) bool { return p == nil || p.MemoryGB > 0 }

// classGB is each size class's memory, the unit a plan counts
// (docs/interfaces/README.md).
var classGB = map[string]int{"tiny": 2, "small": 4, "large": 8, "xl": 16}

// planLimitMessage is billing.PlanLimitMessage's sentence, word for word
// (TestPlanLimitMessageIsTheGates holds them equal): the CLI rewrites the
// one-machine form to name `repose stop`, so a fake that said it another
// way hid that from every test against it.
func planLimitMessage(plan PlanDef, class string, slugs []string) string {
	const url = "https://repose.run/billing"
	if need := classGB[class]; need > plan.MemoryGB {
		smallest := Plans[len(Plans)-1]
		for _, p := range Plans {
			if p.MemoryGB >= need {
				smallest = p
				break
			}
		}
		return fmt.Sprintf("Your %s plan runs %d GB at once and an %s machine needs %d GB. Upgrade to %s at %s.", plan.Name, plan.MemoryGB, class, need, smallest.Name, url)
	}
	switch len(slugs) {
	case 0:
		return fmt.Sprintf("Your %s plan runs %d GB at once. Upgrade at %s.", plan.Name, plan.MemoryGB, url)
	case 1:
		return fmt.Sprintf("Your %s plan runs %d GB at once and %s is using it. Stop it, or upgrade at %s.", plan.Name, plan.MemoryGB, slugs[0], url)
	}
	and := strings.Join(slugs[:len(slugs)-1], ", ") + " and " + slugs[len(slugs)-1]
	return fmt.Sprintf("Your %s plan runs %d GB at once and %s are using it. Stop one, or upgrade at %s.", plan.Name, plan.MemoryGB, and, url)
}

// overageCentsPerGB is the egress price past the allowance.
const overageCentsPerGB = 2

// egressStopFactor is the multiple of the allowance at which machines stop.
const egressStopFactor = 4

// MsgPlanKind refuses a change between the Own hardware plan and a hosted
// plan, in the api's words (internal/api/http's msgPlanKind, which
// TestPlanKindMessageIsTheApis holds equal; I-1364).
const MsgPlanKind = "the Own hardware plan and the hosted plans sell different things; cancel this plan, then choose the other one when it ends"

// CheckoutBase is where a checkout's URL points unless SetCheckoutBase
// moves it: cmd/fakeapi serves a page there that completes the checkout
// and sends the browser back, as Polar's hosted checkout does.
const (
	CheckoutBase = "https://sandbox.polar.sh/checkout/"
	portalURL    = "https://sandbox.polar.sh/repose/portal?customer_session_token=polar_cst_fake"
)

// Invoice is one row of GET /billing/invoices (a Polar order).
type Invoice struct {
	ID            string    `json:"id"`
	Number        string    `json:"number"`
	Status        string    `json:"status"`
	Currency      string    `json:"currency"`
	AmountCents   int64     `json:"amount_cents"`
	SubtotalCents int64     `json:"subtotal_cents"`
	TaxCents      int64     `json:"tax_cents"`
	CreatedAt     time.Time `json:"created_at"`
	PeriodStart   time.Time `json:"period_start"`
	PeriodEnd     time.Time `json:"period_end"`
	HostedURL     *string   `json:"hosted_url"`
	PDFURL        *string   `json:"pdf_url"`
}

// WaitlistPlace is the user's place, as GET /me and GET /billing show it.
type WaitlistPlace struct {
	Position  int        `json:"position"`
	JoinedAt  time.Time  `json:"joined_at"`
	InvitedAt *time.Time `json:"invited_at"`
	HoldUntil *time.Time `json:"hold_until"`
}

// Seats is GET /public/seats plus held, as GET /billing shows it.
type Seats struct {
	Total      int `json:"total"`
	Held       int `json:"held"`
	Free       int `json:"free"`
	Waiting    int `json:"waiting"`
	TrialHeld  int `json:"trial_held,omitempty"`
	TrialTotal int `json:"trial_total,omitempty"`
}

// BillingState is every knob a test turns, in one struct: cmd/fakeapi's
// admin POST /billing takes it as JSON and SetBillingState applies the
// fields that are set.
type BillingState struct {
	// Mode is one of the Billing* constants.
	Mode *string `json:"mode,omitempty"`
	// Plan is solo, plus, pro or own; ignored unless the mode has a
	// subscription.
	Plan *string `json:"plan,omitempty"`
	// Interval is month or year (DECISIONS I-2360).
	Interval *string `json:"interval,omitempty"`
	// PriceCents overrides the subscription's stored recurring price (legacy prices, I-2358).
	PriceCents *int64 `json:"price_cents,omitempty"`
	// OwnForSale is whether this deployment sells the Own hardware plan,
	// the fake's stand-in for POLAR_PRODUCT_OWN being set (I-1364). It is
	// false by default, as production is: the plan is listed and
	// checked out only where it is turned on.
	OwnForSale *bool `json:"own_for_sale,omitempty"`
	// PaymentsDown makes POST /billing/checkout answer 502
	// payments_down, as the api does when Polar fails (I-1928).
	PaymentsDown *bool `json:"payments_down,omitempty"`
	// ScheduledPlan is a downgrade waiting for the renewal; "" clears it.
	ScheduledPlan *string `json:"scheduled_plan,omitempty"`
	// ScheduledInterval is the interval of a scheduled change; "" clears it.
	ScheduledInterval *string `json:"scheduled_interval,omitempty"`
	// Cancelled sets or clears cancel_at (the period's end).
	Cancelled *bool `json:"cancelled,omitempty"`
	// Seats sets total, held and waiting; free is total minus held.
	Seats *struct {
		Total      int `json:"total"`
		Held       int `json:"held"`
		Waiting    int `json:"waiting"`
		TrialHeld  int `json:"trial_held,omitempty"`
		TrialTotal int `json:"trial_total,omitempty"`
	} `json:"seats,omitempty"`
	// Waitlist puts the user on the list (or, with Position 0, takes them
	// off). Invited adds invited_at now and hold_until now + HoldHours
	// (72 when zero); a negative HoldHours is an expired hold.
	Waitlist *struct {
		Position  int  `json:"position"`
		Invited   bool `json:"invited"`
		HoldHours int  `json:"hold_hours"`
	} `json:"waitlist,omitempty"`
	// EgressGB is this period's egress.
	EgressGB *float64 `json:"egress_gb,omitempty"`
	// DiskHeldGB sets what the projects hold in all (DECISIONS I-585), in
	// place of the sum of their disk_used_bytes; a negative value clears
	// it.
	DiskHeldGB *float64 `json:"disk_held_gb,omitempty"`
	// Invoices replaces the list; nil keeps it, an empty list empties it.
	Invoices *[]Invoice `json:"invoices,omitempty"`
	// IntroUsed marks the account as having had a subscription before, so
	// it gets no introductory price (DECISIONS I-497).
	IntroUsed *bool `json:"intro_used,omitempty"`
	// FoundingLeft is GET /public/seats's founding_left, the founding
	// price's places left (DECISIONS I-672); negative answers null, no
	// offer.
	FoundingLeft *int `json:"founding_left,omitempty"`
	// OwnTrialEndsAt sets when the account's Own hardware trial ends
	// (I-1814); RFC 3339, or "" for a trial not started.
	OwnTrialEndsAt *string `json:"own_trial_ends_at,omitempty"`
	// Pass sets or clears the account's hosted pass (I-2111, I-2361).
	Pass *struct {
		Plan        string `json:"plan"` // "" clears
		Kind        string `json:"kind,omitempty"`
		Days        int    `json:"days"`
		DiskGB      int    `json:"disk_gb,omitempty"`
		EgressGB    int    `json:"egress_gb,omitempty"`
		EndsInHours *int   `json:"ends_in_hours,omitempty"`
		Ended       bool   `json:"ended"`
	} `json:"pass,omitempty"`
	// CloudTrial sets or clears the account's cardless cloud trial eligibility (I-2361).
	CloudTrial *CloudTrialStatusView `json:"cloud_trial,omitempty"`
}

type billingState struct {
	ownTrialEnds      *time.Time // the Own hardware trial's end, nil until a host starts it (I-1814)
	pass              *PassGrantView
	cloudTrial        *CloudTrialStatusView
	trialSeatsHeld    int
	trialSeatsTotal   int
	mode              string
	plan              string
	interval          string
	priceCents        *int64
	scheduledPlan     string
	scheduledInterval string
	cancelAt          *time.Time
	periodStart       time.Time
	periodEnd         time.Time
	trialEnd          *time.Time
	seatsTotal        int
	seatsHeld         int
	waiting           int
	waitlist          *WaitlistPlace
	egressGB          float64
	diskHeldGB        *float64
	invoices          *[]Invoice
	introUsed         bool
	ownForSale        bool                // the deployment sells the Own hardware plan (I-1364)
	paymentsDown      bool                // checkout answers 502 payments_down (I-1928)
	foundingLeft      int                 // negative: no offer, founding_left null
	checkouts         map[string]checkout // checkout id -> plan and return origin
	checkoutSeq       int
	checkoutBase      string
}

func (f *Fake) initBilling() {
	f.bill = billingState{
		mode:         BillingOff,
		interval:     "month",
		seatsTotal:   30,
		seatsHeld:    12,
		foundingLeft: -1,
		checkouts:    map[string]checkout{},
	}
	f.startPeriod()
}

// startPeriod dates a subscription from now: a week's trial, a month's (or year's) period.
func (f *Fake) startPeriod() {
	now := f.now()
	f.bill.periodStart = now
	if f.bill.interval == "year" {
		f.bill.periodEnd = now.AddDate(1, 0, 0)
	} else {
		f.bill.periodEnd = now.AddDate(0, 1, 0)
	}
	te := now.AddDate(0, 0, 7)
	f.bill.trialEnd = &te
}

// SetBilling switches the billing mode at run time, so one fake serves a
// browser test of every state of the billing page. The subscription modes
// default to Solo; SetPlan changes it.
func (f *Fake) SetBilling(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setMode(mode)
}

func (f *Fake) setMode(mode string) {
	if !billingModes[mode] {
		panic("fakes/api: unknown billing mode " + mode) // test fixture; a typo in a test is a bug in the test
	}
	f.bill.mode = mode
	if mode == BillingOff {
		// The fake's reset: a later test starts from no trial.
		f.bill.ownTrialEnds = nil
	}
	if f.hasSubscription() {
		if f.bill.plan == "" {
			f.bill.plan = "solo"
		}
		f.bill.waitlist = nil
	} else {
		f.bill.plan = ""
		f.bill.interval = "month"
		f.bill.priceCents = nil
		f.bill.scheduledPlan = ""
		f.bill.scheduledInterval = ""
		f.bill.cancelAt = nil
	}
	switch mode {
	case BillingTrial:
		f.startPeriod()
	case BillingActive, BillingPastDue, BillingSuspended:
		f.startPeriod()
		f.bill.trialEnd = nil
	}
}

// SetPlan puts the subscription on solo, plus, pro or own.
func (f *Fake) SetPlan(plan string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if planByID(plan) == nil {
		panic("fakes/api: unknown plan " + plan) // test fixture
	}
	f.bill.plan = plan
}

// SetSeats sets the fleet's seats: total, held and the number waiting.
func (f *Fake) SetSeats(total, held, waiting int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bill.seatsTotal, f.bill.seatsHeld, f.bill.waiting = total, held, waiting
}

// SetWaitlist puts the user at a place on the waitlist; position 0 takes
// them off. A non-zero holdUntil marks them invited with that hold.
func (f *Fake) SetWaitlist(position int, holdUntil time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setWaitlist(position, holdUntil)
}

func (f *Fake) setWaitlist(position int, holdUntil time.Time) {
	if position <= 0 {
		f.bill.waitlist = nil
		return
	}
	place := &WaitlistPlace{Position: position, JoinedAt: f.now().Add(-time.Hour)}
	if !holdUntil.IsZero() {
		inv := holdUntil.Add(-72 * time.Hour)
		place.InvitedAt = &inv
		hu := holdUntil
		place.HoldUntil = &hu
	}
	f.bill.waitlist = place
}

// SetWaitlisted is the pre-I-290 knob, kept under its name: the user has no
// plan, the fleet has no free seat, and the user is at the given place on
// the waitlist, so a compute gate answers payment_required
// subscription_required with the place in detail.waitlist. 0 turns it off
// and makes the account exempt again.
func (f *Fake) SetWaitlisted(position int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if position <= 0 {
		f.setMode(BillingOff)
		f.bill.waitlist = nil
		return
	}
	f.setMode(BillingNone)
	f.bill.seatsHeld = f.bill.seatsTotal
	f.setWaitlist(position, time.Time{})
}

// SetEgress sets this period's egress in GB.
func (f *Fake) SetEgress(gb float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bill.egressGB = gb
}

// SetInvoices replaces GET /billing/invoices' list.
func (f *Fake) SetInvoices(list []Invoice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bill.invoices = &list
}

// SetBillingState applies every field of s that is set.
func (f *Fake) SetBillingState(s BillingState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.Mode != nil {
		if !billingModes[*s.Mode] {
			return fmt.Errorf("mode: one of off, none, trial, active, past_due, suspended, exempt")
		}
		f.setMode(*s.Mode)
	}
	if s.OwnForSale != nil {
		f.bill.ownForSale = *s.OwnForSale
	}
	if s.PaymentsDown != nil {
		f.bill.paymentsDown = *s.PaymentsDown
	}
	if s.Plan != nil {
		if planByID(*s.Plan) == nil {
			return fmt.Errorf("plan: solo, plus, pro or own")
		}
		f.bill.plan = *s.Plan
	}
	if s.Interval != nil {
		if *s.Interval != "month" && *s.Interval != "year" {
			return fmt.Errorf("interval: month or year")
		}
		f.bill.interval = *s.Interval
		f.startPeriod()
		if f.bill.mode != BillingTrial {
			f.bill.trialEnd = nil
		}
	}
	if s.PriceCents != nil {
		if *s.PriceCents <= 0 {
			f.bill.priceCents = nil
		} else {
			v := *s.PriceCents
			f.bill.priceCents = &v
		}
	}
	if s.ScheduledPlan != nil {
		if *s.ScheduledPlan != "" && planByID(*s.ScheduledPlan) == nil {
			return fmt.Errorf("scheduled_plan: solo, plus, pro, own or empty")
		}
		f.bill.scheduledPlan = *s.ScheduledPlan
	}
	if s.ScheduledInterval != nil {
		if *s.ScheduledInterval != "" && *s.ScheduledInterval != "month" && *s.ScheduledInterval != "year" {
			return fmt.Errorf("scheduled_interval: month, year or empty")
		}
		f.bill.scheduledInterval = *s.ScheduledInterval
	}
	if s.Cancelled != nil {
		if *s.Cancelled {
			end := f.subscriptionEnd()
			f.bill.cancelAt = &end
		} else {
			f.bill.cancelAt = nil
		}
	}
	if s.Seats != nil {
		f.bill.seatsTotal, f.bill.seatsHeld, f.bill.waiting = s.Seats.Total, s.Seats.Held, s.Seats.Waiting
		f.bill.trialSeatsHeld, f.bill.trialSeatsTotal = s.Seats.TrialHeld, s.Seats.TrialTotal
	}
	if s.Waitlist != nil {
		var hold time.Time
		if s.Waitlist.Invited {
			h := s.Waitlist.HoldHours
			if h == 0 {
				h = 72
			}
			hold = f.now().Add(time.Duration(h) * time.Hour)
		}
		f.setWaitlist(s.Waitlist.Position, hold)
	}
	if s.EgressGB != nil {
		f.bill.egressGB = *s.EgressGB
	}
	if s.IntroUsed != nil {
		f.bill.introUsed = *s.IntroUsed
	}
	if s.FoundingLeft != nil {
		f.bill.foundingLeft = *s.FoundingLeft
	}
	if s.OwnTrialEndsAt != nil {
		if *s.OwnTrialEndsAt == "" {
			f.bill.ownTrialEnds = nil
		} else {
			t, err := time.Parse(time.RFC3339, *s.OwnTrialEndsAt)
			if err != nil {
				return fmt.Errorf("own_trial_ends_at: %w", err)
			}
			f.bill.ownTrialEnds = &t
		}
	}
	if s.DiskHeldGB != nil {
		if *s.DiskHeldGB < 0 {
			f.bill.diskHeldGB = nil
		} else {
			v := *s.DiskHeldGB
			f.bill.diskHeldGB = &v
		}
	}
	if s.Invoices != nil {
		list := *s.Invoices
		f.bill.invoices = &list
	}
	if s.Pass != nil {
		if s.Pass.Plan == "" {
			f.bill.pass = nil
		} else if p := planByID(s.Pass.Plan); p != nil {
			days := s.Pass.Days
			if days <= 0 {
				if s.Pass.Kind == "cloud_trial" {
					days = 7
				} else {
					days = 14
				}
			}
			kind := s.Pass.Kind
			if kind == "" {
				kind = "pass"
			}
			var diskPtr, egressPtr *int
			if s.Pass.DiskGB > 0 {
				v := s.Pass.DiskGB
				diskPtr = &v
			} else if kind == "cloud_trial" {
				v := 50
				diskPtr = &v
			}
			if s.Pass.EgressGB > 0 {
				v := s.Pass.EgressGB
				egressPtr = &v
			} else if kind == "cloud_trial" {
				v := 25
				egressPtr = &v
			}
			now := f.now().UTC()
			if s.Pass.Ended {
				f.bill.pass = &PassGrantView{
					Plan: p.ID, Kind: kind, Seats: p.Seats, DiskGB: diskPtr, EgressGB: egressPtr,
					StartsAt: now.Add(-time.Duration(days+2) * 24 * time.Hour),
					EndsAt:   now.Add(-2 * 24 * time.Hour),
					Active:   false,
				}
			} else {
				endsAt := now.Add(time.Duration(days) * 24 * time.Hour)
				startsAt := now
				if s.Pass.EndsInHours != nil {
					endsAt = now.Add(time.Duration(*s.Pass.EndsInHours) * time.Hour)
					startsAt = endsAt.Add(-time.Duration(days) * 24 * time.Hour)
				}
				f.bill.pass = &PassGrantView{
					Plan: p.ID, Kind: kind, Seats: p.Seats, DiskGB: diskPtr, EgressGB: egressPtr,
					StartsAt: startsAt,
					EndsAt:   endsAt,
					Active:   true,
				}
			}
		}
	}
	if s.CloudTrial != nil {
		cp := *s.CloudTrial
		f.bill.cloudTrial = &cp
	}
	return nil
}

// checkout is an open checkout: the plan, billing interval, and the origin of
// the page that asked for it, where the hosted checkout sends the browser back.
type checkout struct {
	plan     string
	interval string
	origin   string
}

// SetCheckoutBase moves the URL a checkout answers with; cmd/fakeapi
// points it at its own page that completes the checkout.
func (f *Fake) SetCheckoutBase(base string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bill.checkoutBase = base
}

// CompleteCheckout stands for Polar's subscription.created webhook after
// a checkout was paid: the account is trialing on the plan the checkout
// named. It returns where the hosted checkout sends the browser:
// <origin>/billing?checkout=done, or "" when the checkout was asked for
// without an Origin. Unknown checkout ids are an error, so a test that
// completes the wrong one finds out.
func (f *Fake) CompleteCheckout(checkoutID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	co, ok := f.bill.checkouts[checkoutID]
	if !ok {
		return "", fmt.Errorf("no open checkout %q", checkoutID)
	}
	plan := co.plan
	delete(f.bill.checkouts, checkoutID)
	// The invitation's held seat becomes the subscription's; a waiting
	// user converts and leaves the count.
	held := planByID(plan).Seats
	if f.holdActive() {
		held--
	}
	if f.bill.waitlist != nil && f.bill.waiting > 0 {
		f.bill.waiting--
	}
	f.bill.interval = co.interval
	if f.bill.interval == "" {
		f.bill.interval = "month"
	}
	f.setMode(BillingTrial)
	f.bill.plan = plan
	f.bill.priceCents = nil
	f.bill.seatsHeld += held
	f.bill.waitlist = nil
	if co.origin == "" {
		return "", nil
	}
	return strings.TrimRight(co.origin, "/") + "/billing?checkout=done", nil
}

// planByID finds a plan by id, Own hardware included whether or not this
// deployment sells it: a subscription already on the plan is honoured
// even where a new checkout of it is refused, as the api honours one
// whose product id was removed.
func planByID(id string) *PlanDef {
	for i := range Plans {
		if Plans[i].ID == id {
			return &Plans[i]
		}
	}
	if id == OwnPlan.ID {
		p := OwnPlan
		return &p
	}
	return nil
}

// plansForSale are the plans GET /billing lists: the hosted three, and
// Own hardware where the deployment sells it (I-1364).
func (f *Fake) plansForSale() []PlanDef {
	out := append([]PlanDef(nil), Plans...)
	if f.bill.ownForSale {
		out = append(out, OwnPlan)
	}
	return out
}

// planChoices is the refusal's list of plan ids, as the api's
// billing.PlanChoices writes it: "solo, plus and pro".
func (f *Fake) planChoices() string {
	ids := make([]string, 0, 4)
	for _, p := range f.plansForSale() {
		ids = append(ids, p.ID)
	}
	if len(ids) < 2 {
		return strings.Join(ids, "")
	}
	return strings.Join(ids[:len(ids)-1], ", ") + " and " + ids[len(ids)-1]
}

func (f *Fake) billingOn() bool { return f.bill.mode != BillingOff }

func (f *Fake) hasSubscription() bool {
	switch f.bill.mode {
	case BillingTrial, BillingActive, BillingPastDue, BillingSuspended:
		return true
	}
	return false
}

// currentPlan is the subscription's plan as it applies to this period:
// with the introductory egress allowance while the offer runs, if the
// plan has one (I-497; Solo's founding price keeps 250 GB, I-672).
func (f *Fake) currentPlan() *PlanDef {
	if !f.hasSubscription() {
		return nil
	}
	p := planByID(f.bill.plan)
	if p == nil {
		return nil
	}
	cp := *p
	if f.introRuns(&cp) && cp.IntroEgressGB > 0 {
		cp.EgressGB = cp.IntroEgressGB
	}
	return &cp
}

// introRuns reports whether the subscription is inside its introductory
// offer: a plan with one, on an account that had no subscription before.
// The fake's period always starts inside the offer's months.
func (f *Fake) introRuns(p *PlanDef) bool {
	return p.IntroMonths > 0 && !f.bill.introUsed
}

func (f *Fake) subscriptionEnd() time.Time {
	if f.bill.mode == BillingTrial && f.bill.trialEnd != nil {
		return *f.bill.trialEnd
	}
	return f.bill.periodEnd
}

func (f *Fake) seatsFree() int {
	free := f.bill.seatsTotal - f.bill.seatsHeld
	if free < 0 {
		return 0
	}
	return free
}

// holdActive is whether the user's waitlist invitation still holds a seat.
func (f *Fake) holdActive() bool {
	w := f.bill.waitlist
	return w != nil && w.HoldUntil != nil && w.HoldUntil.After(f.now())
}

// seatsFor is how many free seats this user can count on for a checkout:
// the fleet's free seats plus the one their own invitation holds.
func (f *Fake) seatsFor() int {
	n := f.seatsFree()
	if f.holdActive() {
		n++
	}
	return n
}

// Usage of the plan by this user's projects.

func (f *Fake) runningGB(u *userRec, exclude *project) int {
	n := 0
	for _, p := range f.userProjects(u) {
		if p != exclude && f.holdsPlanMemory(p) {
			n += classGB[p.Class]
		}
	}
	return n
}

// holdsPlanMemory is the api's RunningMemory term for one machine: in a
// memory state, not on a host the account owns (I-1364, I-1658), and not
// frozen (I-1934).
func (f *Fake) holdsPlanMemory(p *project) bool {
	if f.onOwnedHost(p) || frozen(p) {
		return false
	}
	switch p.State {
	case "running", "starting", "restoring", "creating", "building":
		return true
	}
	return false
}

// frozen is billing.FrozenSQL: a running machine resting with its memory
// on disk (I-1934).
func frozen(p *project) bool {
	return p.State == "running" && p.Resting != nil && p.Resting.Tier == "frozen"
}

// frozenSlugs is usage.frozen: the frozen machines on repose's servers.
func (f *Fake) frozenSlugs(u *userRec) []string {
	out := []string{}
	for _, p := range f.userProjects(u) {
		if frozen(p) && !f.onOwnedHost(p) {
			out = append(out, p.Slug)
		}
	}
	sort.Strings(out)
	return out
}

// thawGate is billing.Gate.Thaw: the wake of a frozen machine asks for
// its class's memory, as a start does (I-1934); nil for any other
// machine. A thaw that passes claims the memory: the machine stops
// reading frozen.
func (f *Fake) thawGate(p *project) *apiError {
	if !frozen(p) || f.onOwnedHost(p) {
		return nil
	}
	if e := f.resourceGate(f.users[p.owner], p.Class, nil, p); e != nil {
		if r, _ := e.Detail["reason"].(string); r == "plan_limit" {
			return e
		}
	}
	p.Resting.Tier = "paused"
	return nil
}

// onOwnedHost reports whether p is placed on a host an account owns.
func (f *Fake) onOwnedHost(p *project) bool {
	for _, h := range f.ownedHosts {
		if h.ID == p.HostID {
			return true
		}
	}
	return false
}

// diskHeldGB is what the user's projects hold, as the api counts the
// plan's disk (DECISIONS I-585): each project's disk_used_bytes, the
// bytes its volume holds, or the override a test set.
func (f *Fake) diskHeldGB(u *userRec) float64 {
	if f.bill.diskHeldGB != nil {
		return *f.bill.diskHeldGB
	}
	// A plan that sells disk counts what its servers hold, and a machine
	// on a host the account owns holds none of it (the api's
	// HeldFleetDisk, I-1704).
	fleetOnly := false
	if plan := f.currentPlan(); plan != nil && plan.DiskGB > 0 {
		fleetOnly = true
	}
	var b int64
	for _, p := range f.userProjects(u) {
		if p.State == "destroying" || (fleetOnly && f.onOwnedHost(p)) {
			continue
		}
		b += p.DiskUsedBytes
	}
	return math.Ceil(float64(b)*10/(1<<30)) / 10
}

// newProjectHeldGB is what a new project adds at once, as the api's
// billing.NewProjectHeldBytes.
const newProjectHeldGB = 1.0

func (f *Fake) runningHolders(u *userRec, exclude *project) ([]string, []map[string]any) {
	var ps []*project
	for _, p := range f.userProjects(u) {
		if p != exclude && f.holdsPlanMemory(p) {
			ps = append(ps, p)
		}
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].Slug < ps[j].Slug })
	slugs := make([]string, 0, len(ps))
	holders := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		slugs = append(slugs, p.Slug)
		canFreeze := p.State == "running" && !f.noFreeze
		freezeReason := ""
		if p.State != "running" {
			freezeReason = p.State
		} else if f.noFreeze {
			freezeReason = "no_freeze_support"
		}
		h := map[string]any{
			"id":         p.ID,
			"slug":       p.Slug,
			"class":      p.Class,
			"memory_gb":  classGB[p.Class],
			"state":      p.State,
			"can_freeze": canFreeze,
		}
		if p.Resting != nil {
			tier := p.Resting.Tier
			if tier == "" {
				tier = "paused"
			}
			h["resting_tier"] = tier
		}
		if freezeReason != "" {
			h["freeze_reason"] = freezeReason
		}
		holders = append(holders, h)
	}
	return slugs, holders
}

func (f *Fake) overageCents(plan *PlanDef) int64 {
	if plan == nil {
		return 0
	}
	over := f.bill.egressGB - float64(plan.EgressGB)
	if over <= 0 {
		return 0
	}
	return int64(math.Ceil(over * overageCentsPerGB))
}

// diskAsk is the disk question of a gate (I-585): about what the action
// adds to what the projects hold, in GB, and the disk size it asks for.
type diskAsk struct {
	addGB       float64
	volumeBytes int64
}

// fmtGB prints a GB figure to a tenth without a trailing ".0".
func fmtGB(gb float64) string {
	return strconv.FormatFloat(math.Ceil(gb*10)/10, 'f', -1, 64)
}

// gate is every compute gate (api.md "payment_required"): the class about
// to run (or "" when nothing starts) and the disk question (nil when the
// action adds nothing the plan's disk counts). exclude is the project
// whose own class is being counted, so a restart of a running project
// does not count itself twice.
func (f *Fake) gate(u *userRec, class string, disk *diskAsk, exclude *project) *apiError {
	if exclude != nil && f.onOwnedHost(exclude) {
		// A machine on a host the account owns counts nothing against the
		// plan (I-1704), as the api's Gate.check; on Free it runs within
		// the hosts Free includes (I-1814).
		return f.ownGate(u, exclude)
	}
	if e := f.standingGate(u); e != nil {
		return e
	}
	return f.resourceGate(u, class, disk, exclude)
}

// ownGate is the gate for a machine on a host the account owns: p, or a
// new one placement puts there (nil). With no plan it is the Own hardware
// trial's (I-1814): through while it runs, the api's sentence naming Own
// hardware's price once it has ended or before it started.
func (f *Fake) ownGate(u *userRec, p *project) *apiError {
	if f.bill.mode == BillingNone {
		if f.hostLimit != nil && *f.hostLimit == 0 {
			// SetHostLimit(0): an api from before I-1814, with no trial,
			// refused a machine anywhere without a plan.
			return f.standingGate(u)
		}
		if !f.ownTrialEnded() {
			// The api's Gate.StartOwnTrialIfDue: a joined host starts it.
			if f.bill.ownTrialEnds == nil {
				for _, h := range f.ownedHosts {
					if h.owner == u.ID && h.State == "ready" {
						ends := f.now().Add(ownTrialDays * 24 * time.Hour).UTC()
						f.bill.ownTrialEnds = &ends
						break
					}
				}
			}
			return nil
		}
		return errf("payment_required", "%s", f.ownNeedsPlan()).withDetail(map[string]any{"reason": "subscription_required", "waitlist": nil})
	}
	return f.standingGate(u)
}

// ownTrialEnded is billing.OwnTrial.Ended.
func (f *Fake) ownTrialEnded() bool {
	return f.bill.ownTrialEnds != nil && !f.now().Before(*f.bill.ownTrialEnds)
}

// ownNeedsPlan is billing.OwnNeedsPlanMessage, word for word.
func (f *Fake) ownNeedsPlan() string {
	what := "Your own hosts need a plan."
	if f.ownTrialEnded() {
		what = "Your Own hardware trial ended on " + f.bill.ownTrialEnds.UTC().Format("2 January") + "."
	}
	return fmt.Sprintf("%s %s is %s a month: choose it at %s/billing.", what, OwnPlan.Name, dollars(OwnPlan.PriceCents), FakeDashboard)
}

// ownTrialJSON is /me's and GET /billing's own_trial.
func (f *Fake) ownTrialJSON() map[string]any {
	return map[string]any{"days": ownTrialDays, "ends_at": f.bill.ownTrialEnds}
}

// standingGate is the part of every gate that a machine on a host the
// account owns still passes (I-1704): no plan, past due, suspended.
func (f *Fake) standingGate(u *userRec) *apiError {
	switch f.bill.mode {
	case BillingOff, BillingExempt:
		return nil
	case BillingNone:
		if f.activePassPlan() != nil {
			return nil
		}
		// The api's words (billing/gate.go).
		detail := map[string]any{"reason": "subscription_required", "waitlist": nil}
		msg := "Choose a plan at https://repose.run/billing first."
		if f.bill.pass != nil && !f.bill.pass.Active {
			if p := planByID(f.bill.pass.Plan); p != nil {
				msg = fmt.Sprintf("Your %s pass ended on %s. Choose a plan at https://repose.run/billing to start your machines again.", p.Name, f.bill.pass.EndsAt.UTC().Format("2 January"))
			}
		}
		if w := f.bill.waitlist; w != nil {
			detail["waitlist"] = map[string]any{"position": w.Position, "joined_at": w.JoinedAt}
			// The api's gate says the same while the user waits (billing/gate.go).
			msg = waitlist.Message(w.Position, u.Email)
		}
		return errf("payment_required", "%s", msg).withDetail(detail)
	case BillingPastDue:
		return errf("payment_required", "Your last payment failed. Update your card at https://repose.run/billing; machines already running keep running.").
			withDetail(map[string]any{"reason": "past_due"})
	case BillingSuspended:
		return errf("payment_required", "Your account is suspended: the payment failed three days ago and your machines were stopped. Pay the invoice at https://repose.run/billing to start them again.").
			withDetail(map[string]any{"reason": "suspended"})
	}
	return nil
}

// resourceGate is the plan's memory, disk and egress, for a machine on
// repose's servers.
func (f *Fake) resourceGate(u *userRec, class string, disk *diskAsk, exclude *project) *apiError {
	switch f.bill.mode {
	case BillingOff, BillingExempt:
		return nil
	}
	plan := f.currentPlan()
	if plan == nil {
		plan = f.activePassPlan()
	}
	if plan == nil {
		return nil
	}
	if plan.MemoryGB == 0 {
		// A plan that sells no memory on repose's hosts refuses nothing by
		// memory, disk or egress: the machine runs on the user's own host
		// (I-1364). The refusals above (no plan, past due, suspended)
		// still apply. Keyed on the memory the plan sells, as the api's
		// Plan.SellsFleetMemory is, not on whether it comes with a host:
		// a plan selling both is placed on the fleet and metered there.
		return nil
	}
	if f.bill.egressGB >= float64(egressStopFactor*plan.EgressGB) {
		return errf("payment_required", "Your machines on repose's servers are stopped until %s: egress this period is %.0f GB, four times %s's %d GB allowance.",
			f.bill.periodEnd.Format("2006-01-02"), f.bill.egressGB, plan.Name, plan.EgressGB).
			withDetail(map[string]any{"reason": "egress_limit", "plan": plan.ID, "limit_gb": egressStopFactor * plan.EgressGB,
				"used_gb": f.bill.egressGB, "until": f.bill.periodEnd})
	}
	if class != "" {
		used := f.runningGB(u, exclude)
		if used+classGB[class] > plan.MemoryGB {
			slugs, holders := f.runningHolders(u, exclude)
			return errf("payment_required", "%s", planLimitMessage(*plan, class, slugs)).
				withDetail(map[string]any{"reason": "plan_limit", "plan": plan.ID, "limit_gb": plan.MemoryGB, "used_gb": used, "projects": slugs, "holders": holders})
		}
	}
	if disk != nil {
		// The plan's disk counts what the projects hold; a disk size is
		// only the ceiling one project grows to (I-585).
		held := f.diskHeldGB(u)
		if float64(disk.volumeBytes)/(1<<30) > float64(plan.DiskGB) {
			return errf("payment_required", "Your %s plan has %d GB of disk, so one project's disk can be at most %d GB. Upgrade at https://repose.run/billing.",
				plan.Name, plan.DiskGB, plan.DiskGB).
				withDetail(map[string]any{"reason": "disk_limit", "plan": plan.ID, "limit_gb": plan.DiskGB, "volume_gb": disk.volumeBytes >> 30})
		}
		if held+disk.addGB > float64(plan.DiskGB) {
			msg := fmt.Sprintf("Your projects hold %s GB and your %s plan has %d GB of disk", fmtGB(held), plan.Name, plan.DiskGB)
			if held < float64(plan.DiskGB) && disk.addGB > 0 {
				msg += fmt.Sprintf("; this needs about %s GB more", fmtGB(disk.addGB))
			}
			msg += ". Destroy a project, or delete files in one (they stop counting within a day, or when it stops), or upgrade at https://repose.run/billing."
			return errf("payment_required", "%s", msg).
				withDetail(map[string]any{"reason": "disk_limit", "plan": plan.ID, "limit_gb": plan.DiskGB, "used_gb": math.Ceil(held), "held_gb": held, "need_gb": disk.addGB})
		}
	}
	return nil
}

// Views.

type subscriptionView struct {
	Plan              string     `json:"plan"`
	Status            string     `json:"status"`
	Seats             int        `json:"seats"`
	PriceCents        int64      `json:"price_cents"`
	BillingInterval   string     `json:"billing_interval"`
	PeriodStart       time.Time  `json:"period_start"`
	PeriodEnd         time.Time  `json:"period_end"`
	NextBilledAt      *time.Time `json:"next_billed_at"`
	TrialEnd          *time.Time `json:"trial_end"`
	CancelAt          *time.Time `json:"cancel_at"`
	ScheduledPlan     *string    `json:"scheduled_plan"`
	ScheduledInterval *string    `json:"scheduled_interval"`
	// NextChargeCents and IntroUntil as the api answers them (I-497).
	NextChargeCents *int64     `json:"next_charge_cents"`
	IntroUntil      *time.Time `json:"intro_until"`
}

type usageView struct {
	RunningGB        int       `json:"running_gb"`
	MemoryGB         int       `json:"memory_gb"`
	DiskHeldGB       float64   `json:"disk_held_gb"`
	DiskAllocatedGB  float64   `json:"disk_allocated_gb"`
	DiskGB           int       `json:"disk_gb"`
	EgressGB         float64   `json:"egress_gb"`
	EgressIncludedGB int       `json:"egress_included_gb"`
	OverageCents     int64     `json:"overage_cents"`
	Projects         int       `json:"projects"`
	ProjectLimit     int       `json:"project_limit"`
	// Frozen is the frozen machines, which RunningGB leaves out (I-1934).
	Frozen      []string  `json:"frozen"`
	PeriodStart time.Time `json:"period_start"`
	PeriodEnd   time.Time `json:"period_end"`
}

type planView struct {
	PlanDef
	Available bool `json:"available"`
}

type billingResp struct {
	Subscription  *subscriptionView `json:"subscription"`
	Usage         usageView         `json:"usage"`
	Plans         []planView        `json:"plans"`
	IntroEligible bool              `json:"intro_eligible"`
	Seats         Seats             `json:"seats"`
	Waitlist      *WaitlistPlace    `json:"waitlist"`
	// OwnTrial is the Own hardware trial (I-1814).
	OwnTrial map[string]any `json:"own_trial"`
	// Pass is a hosted trial pass or cardless cloud trial (I-2111, I-2361).
	Pass *PassGrantView `json:"pass"`
	// CloudTrial is cardless 7-day Cloud Solo trial eligibility (I-2361).
	CloudTrial *CloudTrialStatusView `json:"cloud_trial,omitempty"`
}

func planPriceForInterval(p *PlanDef, interval string) int64 {
	if interval == "year" && p.AnnualPriceCents > 0 {
		return p.AnnualPriceCents
	}
	return p.PriceCents
}

func (f *Fake) currentInterval() string {
	if f.bill.interval == "year" {
		return "year"
	}
	return "month"
}

func (f *Fake) subscriptionOf() *subscriptionView {
	plan := f.currentPlan()
	if plan == nil {
		return nil
	}
	iv := f.currentInterval()
	curPrice := planPriceForInterval(plan, iv)
	if f.bill.priceCents != nil && *f.bill.priceCents > 0 {
		curPrice = *f.bill.priceCents
	}
	status := map[string]string{BillingTrial: "trialing", BillingActive: "active", BillingPastDue: "past_due", BillingSuspended: "past_due"}[f.bill.mode]
	v := &subscriptionView{Plan: plan.ID, Status: status, Seats: plan.Seats, PriceCents: curPrice, BillingInterval: iv,
		PeriodStart: f.bill.periodStart, PeriodEnd: f.bill.periodEnd, CancelAt: f.bill.cancelAt}
	if f.bill.cancelAt == nil {
		next := f.subscriptionEnd()
		v.NextBilledAt = &next
	}
	if f.bill.mode == BillingTrial {
		v.TrialEnd = f.bill.trialEnd
	}
	if f.bill.scheduledPlan != "" {
		s := f.bill.scheduledPlan
		v.ScheduledPlan = &s
	}
	if f.bill.scheduledInterval != "" {
		si := f.bill.scheduledInterval
		v.ScheduledInterval = &si
	}
	if v.NextBilledAt != nil {
		cents := curPrice
		if f.introRuns(plan) {
			start := f.bill.periodStart
			if f.bill.trialEnd != nil {
				start = *f.bill.trialEnd
			}
			until := start.AddDate(0, plan.IntroMonths, 0)
			v.IntroUntil = &until
			if v.NextBilledAt.Before(until) {
				cents = plan.IntroPriceCents
			}
		}
		if (f.bill.scheduledPlan != "" || f.bill.scheduledInterval != "") && !v.NextBilledAt.Before(f.bill.periodEnd) {
			sp := plan
			if p := planByID(f.bill.scheduledPlan); p != nil {
				sp = p
			}
			si := iv
			if f.bill.scheduledInterval != "" {
				si = f.bill.scheduledInterval
			}
			cents = planPriceForInterval(sp, si)
		}
		v.NextChargeCents = &cents
	}
	return v
}

func (f *Fake) usageOf(u *userRec) usageView {
	held := f.diskHeldGB(u)
	ps, pe := f.bill.periodStart, f.bill.periodEnd
	if f.currentInterval() == "year" {
		pe = ps.AddDate(0, 1, 0)
		if pe.After(f.bill.periodEnd) {
			pe = f.bill.periodEnd
		}
	}
	// disk_allocated_gb carries the held figure for one release, as the api's.
	v := usageView{RunningGB: f.runningGB(u, nil), DiskHeldGB: held, DiskAllocatedGB: math.Ceil(held), EgressGB: f.bill.egressGB, Projects: len(f.userProjects(u)), Frozen: f.frozenSlugs(u), PeriodStart: ps, PeriodEnd: pe}
	if plan := f.currentPlan(); plan != nil {
		v.MemoryGB, v.DiskGB, v.EgressIncludedGB, v.ProjectLimit = plan.MemoryGB, plan.DiskGB, plan.EgressGB, plan.ProjectLimit
		v.OverageCents = f.overageCents(plan)
	} else if plan := f.activePassPlan(); plan != nil {
		v.MemoryGB, v.DiskGB, v.EgressIncludedGB, v.ProjectLimit = plan.MemoryGB, plan.DiskGB, plan.EgressGB, plan.ProjectLimit
	}
	return v
}

func (f *Fake) seatsOf() Seats {
	return Seats{
		Total:      f.bill.seatsTotal,
		Held:       f.bill.seatsHeld,
		Free:       f.seatsFree(),
		Waiting:    f.bill.waiting,
		TrialHeld:  f.bill.trialSeatsHeld,
		TrialTotal: f.bill.trialSeatsTotal,
	}
}

// billingStatus is GET /me's billing.status, a projection of the mode.
func (f *Fake) billingStatus() string {
	if f.bill.mode == BillingOff {
		return "exempt"
	}
	return f.bill.mode
}

func (f *Fake) meBilling() billingView {
	v := billingView{Status: f.billingStatus(), HasCard: f.hasSubscription(), OwnTrial: f.ownTrialJSON(), Pass: f.passJSON(), CloudTrial: f.cloudTrialJSON()}
	if sub := f.subscriptionOf(); sub != nil {
		plan := sub.Plan
		v.Plan = &plan
		iv := sub.BillingInterval
		v.BillingInterval = &iv
		v.Seats = sub.Seats
		pe := sub.PeriodEnd
		v.PeriodEnd = &pe
		v.TrialEnd = sub.TrialEnd
		v.CancelAt = sub.CancelAt
	}
	return v
}

func (f *Fake) meLimits() limitsView {
	switch f.bill.mode {
	case BillingOff, BillingExempt:
		// The top plan's numbers (I-289).
		top := Plans[len(Plans)-1]
		// The hosts figure is hostsAllowed()'s, which POST /hosts refuses
		// past: /me and the route answer one number, as the api's
		// Gate.HostsAllowed and limits.hosts do (I-1364).
		return limitsView{Projects: ProjectCap, XL: 1, MemoryGB: top.MemoryGB, DiskGB: top.DiskGB, EgressGB: top.EgressGB, Hosts: f.hostsAllowed()}
	}
	plan := f.currentPlan()
	if plan == nil {
		plan = f.activePassPlan()
	}
	if plan == nil {
		// No plan: the Own hardware trial's hosts (I-1814), as /me's
		// limits.hosts.
		return limitsView{Hosts: f.hostsAllowed()}
	}
	// An xl fits any plan that holds 16 GB of memory for running machines
	// (Plus and Pro), and every class fits an own-hardware plan: what
	// fits there is the host's memory (I-1364).
	xl := 0
	if plan.MemoryGB >= classGB["xl"] || !hostedPlan(plan) {
		xl = 1
	}
	hosts := plan.Hosts
	if hosts > f.hostsAllowed() {
		// A test that asked for a plan that sells no host (SetHostLimit)
		// is answered the same by /me and by POST /hosts.
		hosts = f.hostsAllowed()
	}
	return limitsView{Projects: ProjectCap, XL: xl, MemoryGB: plan.MemoryGB, DiskGB: plan.DiskGB, EgressGB: plan.EgressGB, Hosts: hosts}
}

// Handlers.

func (f *Fake) billingDisabled() *apiError {
	if f.billingOn() {
		return nil
	}
	return errf("billing_disabled", "billing is not configured")
}

func (f *Fake) getBilling(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	u := userFrom(r)
	var out billingResp
	out.Subscription = f.subscriptionOf()
	out.Usage = f.usageOf(u)
	out.Seats = f.seatsOf()
	out.Waitlist = f.bill.waitlist
	out.OwnTrial = f.ownTrialJSON()
	out.Pass = f.passJSON()
	out.CloudTrial = f.cloudTrialJSON()
	out.IntroEligible = false
	for _, p := range Plans {
		if p.IntroMonths > 0 {
			out.IntroEligible = !f.hasSubscription() && !f.bill.introUsed
			break
		}
	}
	for _, p := range f.plansForSale() {
		available := f.seatsFor() >= p.Seats
		if cur := f.currentPlan(); cur != nil {
			// A subscriber holds their seats already; another plan needs
			// only the difference.
			available = f.seatsFree() >= p.Seats-cur.Seats
		}
		out.Plans = append(out.Plans, planView{PlanDef: p, Available: available})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// joinWaitlist puts the user on the list if they are not on it, or back
// at the end when their hold ran out (I-1033); the place is the same on a
// second call.
func (f *Fake) joinWaitlist() *WaitlistPlace {
	if w := f.bill.waitlist; w != nil && w.HoldUntil != nil && !w.HoldUntil.After(f.now()) {
		f.bill.waitlist = nil
	}
	if f.bill.waitlist == nil {
		f.bill.waiting++
		f.bill.waitlist = &WaitlistPlace{Position: f.bill.waiting, JoinedAt: f.now()}
	}
	return f.bill.waitlist
}

func (f *Fake) billingCheckout(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	var body struct {
		Plan     string `json:"plan"`
		Interval string `json:"interval"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.Interval == "" {
		body.Interval = "month"
	}
	if body.Interval != "month" && body.Interval != "year" {
		return invalid("interval must be month or year")
	}
	plan := planByID(body.Plan)
	if plan == nil || (!hostedPlan(plan) && !f.bill.ownForSale) {
		// A plan this deployment does not sell reads as an unknown plan,
		// as the api answers it (I-1364).
		return invalid("plan must be %s", f.planChoices())
	}
	if body.Interval == "year" && plan.AnnualPriceCents == 0 {
		return invalid("annual billing is not available for that plan")
	}
	if f.hasSubscription() {
		return errf("conflict", "you already have a plan; change it instead").withDetail(map[string]any{"reason": "subscribed"})
	}
	u := userFrom(r)
	if f.seatsFor() < plan.Seats {
		place := f.joinWaitlist()
		return errf("waitlisted", "%s", waitlist.Message(place.Position, u.Email)).
			withDetail(map[string]any{"position": place.Position, "joined_at": place.JoinedAt, "email": u.Email})
	}
	if f.bill.paymentsDown {
		return errf("payments_down", "Payments are down. Try again in a few minutes.")
	}
	f.bill.checkoutSeq++
	id := fmt.Sprintf("chk_fake_%06d", f.bill.checkoutSeq)
	f.bill.checkouts[id] = checkout{plan: plan.ID, interval: body.Interval, origin: r.Header.Get("Origin")}
	base := f.bill.checkoutBase
	if base == "" {
		base = CheckoutBase
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": base + id})
	return nil
}

func (f *Fake) billingWaitlist(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	if f.hasSubscription() {
		return errf("conflict", "you already have a plan").withDetail(map[string]any{"reason": "subscribed"})
	}
	place := f.joinWaitlist()
	writeJSON(w, http.StatusOK, map[string]any{"position": place.Position, "joined_at": place.JoinedAt})
	return nil
}

func (f *Fake) billingPlan(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	var body struct {
		Plan     string `json:"plan"`
		Interval string `json:"interval"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.Interval != "" && body.Interval != "month" && body.Interval != "year" {
		return invalid("interval must be month or year")
	}
	to := planByID(body.Plan)
	if to == nil || (!hostedPlan(to) && !f.bill.ownForSale) {
		return invalid("plan must be %s", f.planChoices())
	}
	cur := f.currentPlan()
	if cur == nil {
		return errf("conflict", "no plan to change; choose one first").withDetail(map[string]any{"reason": "no_subscription"})
	}
	curInterval := f.currentInterval()
	targetInterval := body.Interval
	if targetInterval == "" {
		targetInterval = curInterval
	}
	if hostedPlan(to) != hostedPlan(cur) {
		// The api's sentence, word for word (I-1364).
		return errf("conflict", "%s", MsgPlanKind).withDetail(map[string]any{"reason": "plan_kind"})
	}
	if targetInterval == "year" && to.AnnualPriceCents == 0 {
		return invalid("annual billing is not available for that plan")
	}
	u := userFrom(r)
	now := f.now()
	if curInterval == "year" && targetInterval == "month" && to.Seats > cur.Seats {
		return errf("conflict", "upgrade on annual billing now, or switch your current plan to monthly at renewal").withDetail(map[string]any{"reason": "annual_upgrade_interval"})
	}
	immediate := to.Seats > cur.Seats || (to.Seats == cur.Seats && curInterval == "month" && targetInterval == "year")
	switch {
	case to.ID == cur.ID && targetInterval == curInterval:
		// Choosing the current plan and interval again cancels a scheduled change.
		f.bill.scheduledPlan = ""
		f.bill.scheduledInterval = ""
		writeJSON(w, http.StatusOK, map[string]any{"plan": cur.ID, "billing_interval": curInterval, "scheduled_plan": nil, "scheduled_interval": nil, "effective_at": now})
	case immediate:
		if to.Seats > cur.Seats && f.seatsFree() < to.Seats-cur.Seats {
			// The real api's sentence, with the plan named (I-756).
			return errf("conflict", "no seat is free for the upgrade to %s; each seat that frees goes to the oldest account on the waitlist", to.Name).withDetail(map[string]any{"reason": "no_seat"})
		}
		f.bill.seatsHeld += to.Seats - cur.Seats
		f.bill.plan = to.ID
		f.bill.interval = targetInterval
		f.bill.priceCents = nil
		f.bill.scheduledPlan = ""
		f.bill.scheduledInterval = ""
		if curInterval != targetInterval {
			f.startPeriod()
			if f.bill.mode != BillingTrial {
				f.bill.trialEnd = nil
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": to.ID, "billing_interval": targetInterval, "scheduled_plan": nil, "scheduled_interval": nil, "effective_at": now})
	default:
		if to.Seats < cur.Seats {
			running, disk := f.runningGB(u, nil), f.diskHeldGB(u)
			if running > to.MemoryGB || disk > float64(to.DiskGB) {
				return errf("conflict", "your account does not fit the %s plan yet: %d GB running (it allows %d) and %s GB of disk held by your projects (it allows %d); stop machines, or destroy projects or delete files in them, first",
					to.Name, running, to.MemoryGB, fmtGB(disk), to.DiskGB).
					withDetail(map[string]any{"reason": "over_plan", "running_gb": running, "disk_held_gb": disk, "disk_allocated_gb": math.Ceil(disk)})
			}
		}
		f.bill.scheduledPlan = to.ID
		f.bill.scheduledInterval = targetInterval
		writeJSON(w, http.StatusOK, map[string]any{"plan": cur.ID, "billing_interval": curInterval, "scheduled_plan": to.ID, "scheduled_interval": targetInterval, "effective_at": f.bill.periodEnd})
	}
	return nil
}

func (f *Fake) billingCancel(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	if !f.hasSubscription() {
		return errf("conflict", "no plan to cancel").withDetail(map[string]any{"reason": "no_subscription"})
	}
	if f.bill.cancelAt != nil {
		return errf("conflict", "the plan is already cancelled").withDetail(map[string]any{"reason": "already_cancelled"})
	}
	end := f.subscriptionEnd()
	f.bill.cancelAt = &end
	writeJSON(w, http.StatusOK, map[string]any{"cancel_at": end})
	return nil
}

func (f *Fake) billingResume(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	if !f.hasSubscription() || f.bill.cancelAt == nil {
		return errf("conflict", "the plan is not cancelled").withDetail(map[string]any{"reason": "not_cancelled"})
	}
	f.bill.cancelAt = nil
	writeJSON(w, http.StatusOK, map[string]any{"plan": f.bill.plan, "period_end": f.bill.periodEnd})
	return nil
}

func (f *Fake) billingPortal(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	var body struct {
		For string `json:"for"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	if body.For != "" && body.For != "payment_method" {
		return invalid("for must be payment_method or absent")
	}
	// Polar knows a customer only after a first checkout.
	if !f.hasSubscription() && !f.bill.introUsed {
		return errf("conflict", "you have no plan yet; choose one with a checkout").withDetail(map[string]any{"reason": "no_subscription"})
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": portalURL})
	return nil
}

func (f *Fake) billingInvoices(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	if f.bill.invoices != nil {
		writeJSON(w, http.StatusOK, *f.bill.invoices)
		return nil
	}
	if !f.hasSubscription() || f.bill.mode == BillingTrial {
		writeJSON(w, http.StatusOK, []Invoice{})
		return nil
	}
	plan := f.currentPlan()
	amt := planPriceForInterval(plan, f.currentInterval())
	if f.bill.priceCents != nil && *f.bill.priceCents > 0 {
		amt = *f.bill.priceCents
	}
	pdf := "https://sandbox-api.polar.sh/v1/orders/ord_fake_000001/invoice.pdf"
	writeJSON(w, http.StatusOK, []Invoice{{
		ID: "ord_fake_000001", Number: "REPOSE-0001", Status: "paid", Currency: "USD",
		AmountCents: amt, SubtotalCents: amt, TaxCents: 0,
		CreatedAt: f.bill.periodStart, PeriodStart: f.bill.periodStart, PeriodEnd: f.bill.periodEnd,
		HostedURL: &pdf, PDFURL: &pdf,
	}})
	return nil
}

// billingWebhook stands in for Polar's endpoint: it checks only that a
// signature header is present and answers what the real route answers.
func (f *Fake) billingWebhook(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	if r.Header.Get("webhook-signature") == "" {
		return errf("invalid", "polar signature verification failed")
	}
	writeJSON(w, http.StatusOK, map[string]any{"received": true})
	return nil
}

func (f *Fake) publicSeats(w http.ResponseWriter, r *http.Request) *apiError {
	s := f.seatsOf()
	var left *int
	if n := f.bill.foundingLeft; n >= 0 {
		left = &n
	}
	writeJSON(w, http.StatusOK, struct {
		Total        int  `json:"total"`
		Free         int  `json:"free"`
		Waiting      int  `json:"waiting"`
		FoundingLeft *int `json:"founding_left"`
	}{s.Total, s.Free, s.Waiting, left})
	return nil
}
