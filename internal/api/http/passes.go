package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"

	"github.com/heracraft/repose/internal/api/auth"
	"github.com/heracraft/repose/internal/api/store"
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

func (s *Server) trialSeats() waitlist.Seats {
	if s.d.Seats != nil {
		return s.d.Seats
	}
	if s.d.Billing != nil {
		return s.d.Billing.Seats()
	}
	return nil
}

// refreshGitHubForTrial lazily backfills GitHub eligibility metadata for
// pre-migration users (once) or rate-limited re-checks when force is true or
// when an account with no plan still lacks verified GitHub eligibility (so a
// user who later links GitHub or creates their first public repo unblocks
// after GitHubRefreshCooldown without staying permanently stranded). For email
// or Google sign-ups who linked GitHub through the connector rather than Logto,
// it falls back to refreshing GET /user from their working GitHub connector.
func (s *Server) refreshGitHubForTrial(ctx context.Context, u *store.User, force bool) *store.User {
	if u == nil {
		return u
	}
	minAct := 1
	if s.d.Gate != nil {
		minAct = s.d.Gate.Config().CloudTrialPolicy().MinPublicActivity
	}
	needsCheck := func(usr *store.User) bool {
		return usr.GithubUserID == nil || usr.GithubCreatedAt == nil ||
			(minAct > 0 && (usr.GithubPublicActivity == nil || *usr.GithubPublicActivity < minAct))
	}
	if !force && u.BillingStatus == "none" && needsCheck(u) {
		force = true
	}
	if u.GithubCheckedAt != nil && !force {
		return u
	}
	now := s.now()
	allowConnector := u.GithubCheckedAt == nil || now.Sub(*u.GithubCheckedAt) >= auth.GitHubRefreshCooldown
	fresh := u
	if s.d.Users != nil {
		if updated, err := s.d.Users.RefreshGitHub(ctx, u, force, now); err == nil && updated != nil {
			fresh = updated
		}
	}
	if allowConnector && fresh.BillingStatus == "none" && needsCheck(fresh) && s.d.Connectors != nil {
		if s.d.Connectors.RefreshUserGitHubProfile(ctx, fresh.ID) {
			if reloaded, err := store.GetUser(ctx, s.d.Pool, fresh.ID); err == nil && reloaded != nil {
				fresh = reloaded
			}
		}
	}
	return fresh
}

// billingActivateCloudTrial is POST /v1/billing/cloud-trial: activates the
// signed-in account's one-time 7-day cardless Cloud Solo trial when eligible
// by immutable GitHub numeric ID, account age, and public activity
// (DECISIONS I-2361, I-2362).
func (s *Server) billingActivateCloudTrial(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := s.refreshGitHubForTrial(ctx, userFrom(ctx), true)
	now := s.now()
	up, st, err := billing.ActivateCloudTrial(ctx, s.d.Pool, s.trialSeats(), s.d.Gate.Config(), u, now)
	switch {
	case errors.Is(err, billing.ErrCloudTrialDisabled):
		return withDetail(errf("conflict", "Cardless cloud trials are disabled."), map[string]any{"reason": billing.CloudTrialReasonDisabled})
	case errors.Is(err, billing.ErrSubscribed):
		return withDetail(errf("conflict", "Your account has a plan."), map[string]any{"reason": billing.CloudTrialReasonSubscribed})
	case errors.Is(err, billing.ErrPassActive):
		return withDetail(errf("conflict", "Your account has an active trial or pass."), map[string]any{"reason": billing.CloudTrialReasonPassActive})
	case errors.Is(err, billing.ErrExempt):
		return withDetail(errf("conflict", "This account is billing-exempt."), map[string]any{"reason": billing.CloudTrialReasonExempt})
	case errors.Is(err, billing.ErrCloudTrialAlreadyUsed):
		return withDetail(errf("conflict", "This GitHub account already used a free cloud trial."), map[string]any{"reason": billing.CloudTrialReasonAlreadyUsed})
	case errors.Is(err, billing.ErrCloudTrialHadSubscription):
		return withDetail(errf("conflict", "Accounts with a previous plan are not eligible for a cardless cloud trial."), map[string]any{"reason": billing.CloudTrialReasonHadSubscription})
	case errors.Is(err, billing.ErrCloudTrialHadPass):
		return withDetail(errf("conflict", "Accounts with a previous hosted pass are not eligible for a cardless cloud trial."), map[string]any{"reason": billing.CloudTrialReasonHadPass})
	case errors.Is(err, billing.ErrPassClosedAccount):
		return withDetail(errf("forbidden", "This account is closed."), map[string]any{"reason": billing.CloudTrialReasonClosedAccount})
	case errors.Is(err, billing.ErrPassSuspended):
		ref := s.d.Gate.Suspended()
		return withDetail(errf("payment_required", "%s", ref.Message), ref.Detail)
	case errors.Is(err, billing.ErrCloudTrialNoGitHub):
		return withDetail(errf("forbidden", "Connect GitHub to start a cardless cloud trial, or choose a plan with a card."), map[string]any{"reason": billing.CloudTrialReasonNoGitHub})
	case errors.Is(err, billing.ErrCloudTrialGitHubUnverified):
		return withDetail(errf("forbidden", "GitHub account eligibility could not be verified. Choose a plan with a card or use your own hardware."), map[string]any{"reason": billing.CloudTrialReasonGitHubUnverified})
	case errors.Is(err, billing.ErrCloudTrialGitHubTooNew):
		return withDetail(errf("forbidden", "Your GitHub account is too new for a cardless cloud trial. Choose a plan with a card (7 days free) or use your own hardware."), map[string]any{"reason": billing.CloudTrialReasonGitHubTooNew})
	case errors.Is(err, billing.ErrCloudTrialGitHubNoActivity):
		return withDetail(errf("forbidden", "Cardless cloud trials need public GitHub activity. Choose a plan with a card (7 days free) or use your own hardware."), map[string]any{"reason": billing.CloudTrialReasonGitHubNoActivity})
	case errors.Is(err, billing.ErrCloudTrialSeatsFull):
		return withDetail(errf("capacity", "Free cloud trial spots are full right now. Start immediately with a card at %s, or join the waitlist.", s.d.Gate.Config().BillingURL()),
			map[string]any{"reason": billing.CloudTrialReasonTrialSeatsFull, "card_available": st.CardAvailable})
	case errors.Is(err, billing.ErrCloudTrialFleetFull):
		return withDetail(errf("capacity", "repose is full; no seats are free. Join the waitlist at %s.", s.d.Gate.Config().BillingURL()),
			map[string]any{"reason": billing.CloudTrialReasonFleetFull, "card_available": false})
	case err != nil:
		return err
	}
	obs.Logger(ctx, s.d.Log).Info("cardless cloud trial activated", "event", "cloud_trial_activate", "user_id", u.ID.String(), "plan", up.Plan, "seats", up.Seats)
	writeJSON(w, http.StatusOK, map[string]any{"pass": up.JSON(now), "cloud_trial": st.JSON()})
	return nil
}
