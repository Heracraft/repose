package httpapi

import (
	"errors"
	"net"
	"net/http"
	"strconv"

	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/obs"
)

// PassLookupRate caps unauthenticated lookups on GET /v1/public/passes/{code}
// per client IP per minute so pass codes cannot be enumerated (DECISIONS I-2111).
const PassLookupRate = 30

// PassRedeemRate caps authenticated code redemptions per user per minute.
const PassRedeemRate = 10

// publicPass is GET /v1/public/passes/{code}: public preview for /try/{code}.
// Returns only plan figures and availability status, never operator notes or
// redemption counts.
func (s *Server) publicPass(w http.ResponseWriter, r *http.Request) error {
	key := customerIP(r)
	if key == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			key = host
		} else {
			key = r.RemoteAddr
		}
	}
	if ok, retry := s.passes.Allow(key); !ok {
		secs := max(1, int(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		return errf("rate_limited", "Too many requests. Try again in a minute.")
	}
	raw := r.PathValue("code")
	code := billing.NormalizePassCode(raw)
	p, status, err := billing.LookupPass(r.Context(), s.d.Pool, code, s.now())
	if err != nil {
		return err
	}
	if p == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"code":   code,
			"status": billing.PassStatusNotFound,
		})
		return nil
	}
	plan := p.PlanInfo()
	writeJSON(w, http.StatusOK, map[string]any{
		"code":      p.Code,
		"status":    status,
		"plan":      plan.ID,
		"plan_name": plan.Name,
		"days":      p.Days,
		"memory_gb": plan.MemoryGB,
		"disk_gb":   plan.DiskGB,
		"egress_gb": plan.EgressGB,
	})
	return nil
}

// billingRedeemPass is POST /v1/billing/passes/redeem: claims a hosted pass
// code for the signed-in account (DECISIONS I-2111, I-2112).
func (s *Server) billingRedeemPass(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	var body struct {
		Code string `json:"code"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	var seats waitlist.Seats
	if s.d.Seats != nil {
		seats = s.d.Seats
	}
	now := s.now()
	up, err := billing.RedeemPass(r.Context(), s.d.Pool, seats, u, body.Code, now)
	switch {
	case errors.Is(err, billing.ErrPassNotFound):
		return errf("not_found", "Pass not found.")
	case errors.Is(err, billing.ErrPassExhausted):
		return withDetail(errf("conflict", "This pass has no uses left."), map[string]any{"reason": "exhausted"})
	case errors.Is(err, billing.ErrPassExpired):
		return withDetail(errf("conflict", "This pass expired."), map[string]any{"reason": "expired"})
	case errors.Is(err, billing.ErrPassRevoked):
		return withDetail(errf("conflict", "This pass is inactive."), map[string]any{"reason": "revoked"})
	case errors.Is(err, billing.ErrPassAlreadyRedeemed):
		return withDetail(errf("conflict", "You redeemed this pass before."), map[string]any{"reason": "already_redeemed"})
	case errors.Is(err, billing.ErrSubscribed):
		return withDetail(errf("conflict", "Your account has a plan."), map[string]any{"reason": "subscribed"})
	case errors.Is(err, billing.ErrPassActive):
		return withDetail(errf("conflict", "Your account has an active pass."), map[string]any{"reason": "pass_active"})
	case errors.Is(err, billing.ErrExempt):
		return withDetail(errf("conflict", "This account is billing-exempt."), map[string]any{"reason": "exempt"})
	case errors.Is(err, billing.ErrPassClosedAccount):
		return withDetail(errf("forbidden", "This account is closed."), map[string]any{"reason": "closed_account"})
	case errors.Is(err, billing.ErrPassOverMemory):
		return withDetail(errf("conflict", "Running machines exceed this pass's memory limit; stop a machine first."), map[string]any{"reason": "over_memory"})
	case errors.Is(err, billing.ErrPassSuspended):
		ref := s.d.Gate.Suspended()
		return withDetail(errf("payment_required", "%s", ref.Message), ref.Detail)
	case errors.Is(err, billing.ErrPassNoSeat):
		return withDetail(errf("capacity", "No seats are free. Try again later."), map[string]any{"reason": "no_seat"})
	case err != nil:
		return err
	}
	obs.Logger(r.Context(), s.d.Log).Info("hosted pass redeemed", "event", "pass_redeem", "user_id", u.ID.String(), "plan", up.Plan, "seats", up.Seats)
	writeJSON(w, http.StatusOK, map[string]any{"pass": up.JSON(now)})
	return nil
}
