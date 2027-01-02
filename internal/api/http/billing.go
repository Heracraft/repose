package httpapi

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/api/ratelimit"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/obs"
)

// The /billing routes of docs/interfaces/api.md "Usage and billing"
// (DECISIONS I-289, I-290). Every one answers 503 billing_disabled when
// the api has no POLAR_ACCESS_TOKEN (s.d.Billing is nil); the logic is
// internal/billing's, this file maps its answers and refusals to HTTP.

// msgNoSeat is the refusal of an upgrade while every seat is held. There
// is nothing to wait out: each seat that frees is handed to the oldest
// account on the waitlist within the minute (waitlist.Inviter.Run), so
// the sentence names the waitlist instead of a later attempt (I-756,
// completing I-724). An upgrade does not join the list and the answer
// carries no place on it, so the sentence promises none.
const msgNoSeat = "no seat is free for the upgrade; each seat that frees goes to the oldest account on the waitlist"

// msgExempt refuses a checkout or a waitlist join by a billing-exempt
// account (I-1090). The dashboard shows such an account no plan cards
// and no waitlist button, so only a hand-made request reaches it.
// msgPaymentsDown is the buyer's sentence when Polar fails a checkout
// (DECISIONS I-1928).
const msgPaymentsDown = "Payments are down. Try again in a few minutes."

const msgExempt = "This account is billing-exempt, so it has no plan to choose and no place to wait for."

// billingService returns the service or the disabled error.
func (s *Server) billingService() (*billing.Service, error) {
	if s.d.Billing == nil {
		return nil, billing.ErrDisabled
	}
	return s.d.Billing, nil
}

// gate is the compute gate every start, create, restore, class
// change and volume growth passes (api.md's payment_required table). A
// refusal becomes 402 payment_required with detail.reason and the whole
// sentence as message.
func (s *Server) gate(r *http.Request, u *store.User, req billing.Request) error {
	err := s.d.Gate.Check(r.Context(), u, req)
	var ref *billing.Refusal
	if errors.As(err, &ref) {
		return withDetail(errf("payment_required", "%s", ref.Message), ref.Detail)
	}
	return err
}

// limits is the user's limits, for the project cap (I-569)
// (billing.LimitsAtWithPass).
func (s *Server) limits(r *http.Request, u *store.User) (billing.Limits, error) {
	sub, err := billing.LiveSubscription(r.Context(), s.d.Pool, u.ID)
	if err != nil {
		return billing.Limits{}, err
	}
	var pass *billing.UserPass
	if sub == nil {
		pass, err = billing.ActivePass(r.Context(), s.d.Pool, u.ID, s.now())
		if err != nil {
			return billing.Limits{}, err
		}
	}
	return billing.LimitsAtWithPass(u, sub, pass, s.now()), nil
}

func (s *Server) billingOverview(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	u := s.refreshGitHubForTrial(r.Context(), userFrom(r.Context()), false)
	out, err := svc.Overview(r.Context(), u)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) billingCheckout(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	u := userFrom(r.Context())
	var body struct {
		Plan     string `json:"plan"`
		Interval string `json:"interval"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	url, err := svc.CheckoutInterval(r.Context(), u, body.Plan, body.Interval, customerIP(r))
	var wl *billing.WaitlistedError
	switch {
	// A plan this deployment does not sell (no Polar product id) reads as
	// an unknown plan, because to the client it is one (I-1364).
	case errors.Is(err, billing.ErrUnknownPlan), errors.Is(err, billing.ErrNotForSale):
		return errf("invalid", "plan must be %s", billing.PlanChoices(svc.PlansForSale()))
	case errors.Is(err, billing.ErrInvalidInterval):
		return errf("invalid", "interval must be month or year")
	case errors.Is(err, billing.ErrIntervalNotForSale):
		return errf("invalid", "annual billing is not available for that plan")
	case errors.Is(err, billing.ErrSubscribed):
		return withDetail(errf("conflict", "you already have a plan; change it from the billing page"), map[string]any{"reason": "subscribed"})
	case errors.Is(err, billing.ErrExempt):
		return withDetail(errf("conflict", "%s", msgExempt), map[string]any{"reason": "exempt"})
	case errors.As(err, &wl):
		return withDetail(errf("waitlisted", "%s", wl.Message()), map[string]any{"position": wl.Place.Position, "joined_at": wl.Place.JoinedAt, "email": wl.Place.Email})
	case errors.Is(err, billing.ErrPaymentsDown):
		// Polar refused or failed (DECISIONS I-1928): the buyer reads a
		// sentence they can act on, and the owner hears of it through the
		// CheckoutFailing alert, which this counter feeds. Only Polar's
		// status is logged: its detail may repeat the buyer's email.
		s.d.Metrics.BillingCheckoutFailedTotal.Inc()
		polarStatus := 0
		var pe *billing.PolarError
		if errors.As(err, &pe) {
			polarStatus = pe.Status
		}
		obs.Logger(r.Context(), s.d.Log).Error("checkout failed", "event", "billing_checkout_failed", "user_id", u.ID.String(), "polar_status", polarStatus)
		return errf("payments_down", "%s", msgPaymentsDown)
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
	return nil
}

// customerIP is the browser's public address for Polar's tax country:
// the rightmost X-Forwarded-For entry, which the edge proxy appended,
// else the peer. A private or unparsable address gives "", and Polar
// asks the customer for the country instead.
func customerIP(r *http.Request) string {
	cand := ""
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		cand = strings.TrimSpace(parts[len(parts)-1])
	} else if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		cand = host
	}
	ip, err := netip.ParseAddr(cand)
	if err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return ""
	}
	return ip.String()
}

func (s *Server) billingPlan(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	var body struct {
		Plan     string `json:"plan"`
		Interval string `json:"interval"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	ch, err := svc.ChangePlanInterval(r.Context(), userFrom(r.Context()), body.Plan, body.Interval)
	var over *billing.OverPlanError
	switch {
	case errors.Is(err, billing.ErrUnknownPlan), errors.Is(err, billing.ErrNotForSale):
		return errf("invalid", "plan must be %s", billing.PlanChoices(svc.PlansForSale()))
	case errors.Is(err, billing.ErrInvalidInterval):
		return errf("invalid", "interval must be month or year")
	case errors.Is(err, billing.ErrIntervalNotForSale):
		return errf("invalid", "annual billing is not available for that plan")
	case errors.Is(err, billing.ErrAnnualToMonthlyUpgrade):
		return withDetail(errf("conflict", "%s", billing.MsgAnnualToMonthlyUpgrade), map[string]any{"reason": "annual_upgrade_interval"})
	case errors.Is(err, billing.ErrNoSubscription):
		return withDetail(errf("conflict", "you have no plan yet; choose one with a checkout"), map[string]any{"reason": "no_subscription"})
	case errors.Is(err, billing.ErrSamePlan):
		return withDetail(errf("conflict", "you are on that plan already"), map[string]any{"reason": "same_plan"})
	case errors.Is(err, billing.ErrNoSeat):
		return withDetail(errf("conflict", "%s", msgNoSeat), map[string]any{"reason": "no_seat"})
	case errors.As(err, &over):
		// disk_allocated_gb is the held figure too, kept one release (I-585).
		return withDetail(errf("conflict", "your account does not fit the %s plan yet: %d GB running (it allows %d) and %s GB of disk held by your projects (it allows %d); stop machines, or destroy projects or delete files in them, first",
			over.Plan.Name, over.RunningGB, over.Plan.MemoryGB, over.HeldGBText(), over.Plan.DiskGB),
			map[string]any{"reason": "over_plan", "running_gb": over.RunningGB, "disk_held_gb": over.DiskHeldGB(), "disk_allocated_gb": billing.GBCeil(over.DiskHeldBytes)})
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plan":               ch.Plan,
		"billing_interval":   ch.BillingInterval,
		"scheduled_plan":     ch.ScheduledPlan,
		"scheduled_interval": ch.ScheduledInterval,
		"effective_at":       ch.EffectiveAt,
	})
	return nil
}

func (s *Server) billingCancel(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	at, err := svc.Cancel(r.Context(), userFrom(r.Context()))
	switch {
	case errors.Is(err, billing.ErrNoSubscription):
		return withDetail(errf("conflict", "you have no plan to cancel"), map[string]any{"reason": "no_subscription"})
	case errors.Is(err, billing.ErrAlreadyCancelled):
		return withDetail(errf("conflict", "the plan is already cancelled"), map[string]any{"reason": "already_cancelled"})
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancel_at": at})
	return nil
}

func (s *Server) billingResume(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	sub, err := svc.Resume(r.Context(), userFrom(r.Context()))
	switch {
	case errors.Is(err, billing.ErrNoSubscription):
		return withDetail(errf("conflict", "you have no plan to resume"), map[string]any{"reason": "no_subscription"})
	case errors.Is(err, billing.ErrNotCancelled):
		return withDetail(errf("conflict", "the plan is not cancelled"), map[string]any{"reason": "not_cancelled"})
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": sub.Plan, "period_end": sub.PeriodEnd})
	return nil
}

func (s *Server) billingPortal(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	var body struct {
		For string `json:"for"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &body); err != nil {
			return err
		}
	}
	if body.For != "" && body.For != "payment_method" {
		return errf("invalid", "for must be payment_method or absent")
	}
	url, err := svc.Portal(r.Context(), userFrom(r.Context()), body.For)
	if errors.Is(err, billing.ErrNoSubscription) {
		return withDetail(errf("conflict", "you have no plan yet; choose one with a checkout"), map[string]any{"reason": "no_subscription"})
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
	return nil
}

func (s *Server) billingInvoices(w http.ResponseWriter, r *http.Request) error {
	svc, err := s.billingService()
	if err != nil {
		return err
	}
	inv, err := svc.Invoices(r.Context(), userFrom(r.Context()))
	if err != nil {
		return err
	}
	if inv == nil {
		inv = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, inv)
	return nil
}

// BillingWebhookRate caps unauthenticated POST /v1/billing/webhook requests
// per client IP per minute so invalid-signature floods hit 429 cleanly.
const BillingWebhookRate = 120

// limitedWebhookIP wraps a public handler with a per-IP token bucket and
// periodically sweeps idle buckets so memory stays bounded.
func (s *Server) limitedWebhookIP(perMinute int, h handler) handler {
	lim := ratelimit.New(perMinute)
	var lastSweep atomic.Int64
	lastSweep.Store(time.Now().Unix())
	return func(w http.ResponseWriter, r *http.Request) error {
		now := time.Now().Unix()
		if prev := lastSweep.Load(); now-prev >= 600 && lastSweep.CompareAndSwap(prev, now) {
			lim.Sweep(10 * time.Minute)
		}
		if err := s.allowPublicIP(w, r, lim); err != nil {
			return err
		}
		return h(w, r)
	}
}

// POST /v1/billing/webhook. Polar authenticates itself with the
// Standard Webhooks headers (webhook-id, webhook-timestamp,
// webhook-signature), so the route carries no bearer token and is
// registered outside the authenticated set behind a per-IP rate limit.
// The body is read with a cap and never parsed or logged before signature
// verification succeeds; metrics and logs bucket event types through an
// explicit allowlist.
const webhookMaxBytes = 1 << 20

func (s *Server) billingWebhook(w http.ResponseWriter, r *http.Request) error {
	if s.d.Webhooks == nil {
		return errf("billing_disabled", "billing is not configured")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, webhookMaxBytes))
	if err != nil {
		return errf("invalid", "could not read the webhook body")
	}
	kind, err := s.d.Webhooks.Handle(r.Context(), body, billing.HeadersFrom(r.Header))
	label := billing.WebhookMetricKind(kind)
	switch {
	case errors.Is(err, billing.ErrDuplicate):
		// Already applied; answering 200 stops Polar retrying.
		s.d.Metrics.BillingWebhookTotal.WithLabelValues(label, "duplicate").Inc()
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "duplicate": true})
		return nil
	case errors.Is(err, billing.ErrForeign):
		// Recorded with its reason and acknowledged, so Polar neither
		// retries it nor counts it toward disabling the endpoint.
		s.d.Metrics.BillingWebhookTotal.WithLabelValues(label, "ignored").Inc()
		obs.Logger(r.Context(), s.d.Log).Warn("polar webhook not repose's", "event", obs.EventBillingWebhook, "kind", label, "result", "ignored", "err", err.Error())
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "ignored": true})
		return nil
	case errors.Is(err, billing.ErrBadSignature):
		s.d.Metrics.BillingWebhookTotal.WithLabelValues(label, "bad_signature").Inc()
		obs.Logger(r.Context(), s.d.Log).Warn("polar webhook signature rejected", "event", obs.EventBillingWebhook, "kind", label, "result", "bad_signature")
		return errf("invalid", "polar signature verification failed")
	case errors.Is(err, billing.ErrDisabled):
		return err
	case err != nil:
		s.d.Metrics.BillingWebhookTotal.WithLabelValues(label, "error").Inc()
		obs.Logger(r.Context(), s.d.Log).Error("polar webhook not applied", "event", obs.EventBillingWebhook, "kind", label, "result", "error", "err", err.Error())
		return err
	}
	s.d.Metrics.BillingWebhookTotal.WithLabelValues(label, "ok").Inc()
	writeJSON(w, http.StatusOK, map[string]any{"received": true})
	return nil
}
