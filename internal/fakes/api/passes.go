package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// FakePass is a pass code seeded into the fake API for Playwright and CLI tests.
type FakePass struct {
	Code      string `json:"code"`
	Plan      string `json:"plan"` // solo | plus | pro
	Days      int    `json:"days"`
	Status    string `json:"status,omitempty"` // available | exhausted | expired | revoked
	MaxUses   int    `json:"max_uses,omitempty"`
	UsesCount int    `json:"uses_count,omitempty"`
}

// PassGrantView mirrors GET /me and GET /billing's pass object (I-2111, I-2361).
type PassGrantView struct {
	Plan     string    `json:"plan"`
	Kind     string    `json:"kind,omitempty"`
	Seats    int       `json:"seats"`
	DiskGB   *int      `json:"disk_gb,omitempty"`
	EgressGB *int      `json:"egress_gb,omitempty"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	Active   bool      `json:"active"`
}

// CloudTrialStatusView mirrors billing.CloudTrialStatus (DECISIONS I-2361).
type CloudTrialStatusView struct {
	Eligible       bool   `json:"eligible"`
	Reason         string `json:"reason"`
	Plan           string `json:"plan"`
	Days           int    `json:"days"`
	MemoryGB       int    `json:"memory_gb"`
	DiskGB         int    `json:"disk_gb"`
	EgressGB       int    `json:"egress_gb"`
	SeatsAvailable bool   `json:"seats_available"`
	CardAvailable  bool   `json:"card_available"`
}

// AddPass seeds a pass code in the fake API.
func (f *Fake) AddPass(p FakePass) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.passes == nil {
		f.passes = map[string]*FakePass{}
	}
	code := strings.ToLower(strings.TrimSpace(p.Code))
	cp := p
	cp.Code = code
	if cp.Days <= 0 {
		cp.Days = 14
	}
	if cp.MaxUses <= 0 {
		cp.MaxUses = 1
	}
	if cp.Status == "" {
		cp.Status = "available"
	}
	f.passes[code] = &cp
}

func (f *Fake) activePassPlan() *PlanDef {
	if f.bill.mode != BillingNone || f.bill.pass == nil || !f.bill.pass.Active || !f.now().Before(f.bill.pass.EndsAt) {
		return nil
	}
	base := planByID(f.bill.pass.Plan)
	if base == nil {
		return nil
	}
	cp := *base
	if f.bill.pass.DiskGB != nil && *f.bill.pass.DiskGB > 0 {
		cp.DiskGB = *f.bill.pass.DiskGB
	}
	if f.bill.pass.EgressGB != nil && *f.bill.pass.EgressGB > 0 {
		cp.EgressGB = *f.bill.pass.EgressGB
	}
	return &cp
}

func (f *Fake) passJSON() *PassGrantView {
	if f.bill.pass == nil || f.hasSubscription() {
		return nil
	}
	cp := *f.bill.pass
	if cp.Kind == "" {
		cp.Kind = "pass"
	}
	cp.Active = cp.Active && f.now().Before(cp.EndsAt)
	return &cp
}

func (f *Fake) cloudTrialJSON() *CloudTrialStatusView {
	if f.bill.cloudTrial == nil {
		return nil
	}
	st := *f.bill.cloudTrial
	if st.Plan == "" {
		st.Plan = "solo"
	}
	if st.Days <= 0 {
		st.Days = 7
	}
	if st.MemoryGB <= 0 {
		st.MemoryGB = 8
	}
	if st.DiskGB <= 0 {
		st.DiskGB = 50
	}
	if st.EgressGB <= 0 {
		st.EgressGB = 25
	}
	switch {
	case f.bill.mode == BillingExempt || f.bill.mode == BillingOff:
		st.Eligible = false
		st.Reason = "exempt"
	case f.bill.mode == BillingSuspended:
		st.Eligible = false
		st.Reason = "suspended"
	case f.hasSubscription():
		st.Eligible = false
		st.Reason = "subscribed"
	case f.bill.pass != nil:
		st.Eligible = false
		if f.bill.pass.Active && f.now().Before(f.bill.pass.EndsAt) {
			if f.bill.pass.Kind == "cloud_trial" {
				st.Reason = "active"
			} else {
				st.Reason = "pass_active"
			}
		} else if f.bill.pass.Kind == "cloud_trial" {
			st.Reason = "already_used"
		} else {
			st.Reason = "had_pass"
		}
	}
	return &st
}

// verifyCloudTrialByGitHub is the api keeping the GitHub account of the
// person who connected GitHub on an account that had none: a cardless
// cloud trial refused no_github becomes eligible, as for a personal
// account old enough with public activity. Any other answer stays: an
// account GitHub already knows is never read again.
func (f *Fake) verifyCloudTrialByGitHub() {
	ct := f.bill.cloudTrial
	if ct == nil || ct.Eligible || ct.Reason != "no_github" {
		return
	}
	f.bill.cloudTrial = &CloudTrialStatusView{Eligible: true, Reason: "eligible", Plan: "solo", Days: 7, MemoryGB: 8, DiskGB: 50, EgressGB: 25,
		SeatsAvailable: true, CardAvailable: true}
}

func (f *Fake) activateCloudTrialLocked() (*PassGrantView, *apiError) {
	st := f.cloudTrialJSON()
	if st == nil || !st.Eligible {
		reason := "disabled"
		if st != nil && st.Reason != "" {
			reason = st.Reason
		}
		switch reason {
		case "trial_seats_full":
			return nil, errf("capacity", "Free cloud trial spots are full right now. Start a card-backed trial at %s/billing or join the waitlist.", FakeDashboard).
				withDetail(map[string]any{"reason": reason, "card_available": st != nil && st.CardAvailable})
		case "fleet_full":
			return nil, errf("capacity", "repose is full; no seats are free.").withDetail(map[string]any{"reason": reason})
		case "suspended":
			return nil, errf("payment_required", "Your account is suspended.").withDetail(map[string]any{"reason": reason})
		case "github_too_new", "github_no_activity", "no_github", "github_unverified":
			return nil, errf("forbidden", "This GitHub account is not eligible for a cardless cloud trial. Choose a plan at %s/billing.", FakeDashboard).
				withDetail(map[string]any{"reason": reason, "card_available": st != nil && st.CardAvailable})
		default:
			return nil, errf("conflict", "Cardless cloud trial is not available on this account.").withDetail(map[string]any{"reason": reason})
		}
	}
	now := f.now().UTC()
	disk := st.DiskGB
	egress := st.EgressGB
	f.bill.pass = &PassGrantView{
		Plan:     "solo",
		Kind:     "cloud_trial",
		Seats:    1,
		DiskGB:   &disk,
		EgressGB: &egress,
		StartsAt: now,
		EndsAt:   now.Add(time.Duration(st.Days) * 24 * time.Hour),
		Active:   true,
	}
	f.bill.seatsHeld++
	f.bill.trialSeatsHeld++
	f.bill.waitlist = nil
	return f.passJSON(), nil
}

func (f *Fake) billingActivateCloudTrial(w http.ResponseWriter, r *http.Request) *apiError {
	if e := f.billingDisabled(); e != nil {
		return e
	}
	p, e := f.activateCloudTrialLocked()
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, map[string]any{"pass": p, "cloud_trial": f.cloudTrialJSON()})
	return nil
}

func (f *Fake) publicPass(w http.ResponseWriter, r *http.Request) *apiError {
	code := strings.ToLower(strings.TrimSpace(r.PathValue("code")))
	p, ok := f.passes[code]
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"code": code, "status": "not_found"})
		return nil
	}
	st := p.Status
	if st == "available" && p.UsesCount >= p.MaxUses {
		st = "exhausted"
	}
	plan := planByID(p.Plan)
	if plan == nil {
		plan = &Plans[0]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code":      p.Code,
		"status":    st,
		"plan":      plan.ID,
		"plan_name": plan.Name,
		"days":      p.Days,
		"memory_gb": plan.MemoryGB,
		"disk_gb":   plan.DiskGB,
		"egress_gb": plan.EgressGB,
	})
	return nil
}

func (f *Fake) billingRedeemPass(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return errf("invalid", "invalid JSON body")
	}
	code := strings.ToLower(strings.TrimSpace(body.Code))
	if f.bill.mode == BillingExempt {
		return errf("conflict", "This account is billing-exempt.").withDetail(map[string]any{"reason": "exempt"})
	}
	if f.bill.mode == BillingSuspended {
		return errf("payment_required", "Your account is suspended.").withDetail(map[string]any{"reason": "suspended"})
	}
	if f.hasSubscription() {
		return errf("conflict", "Your account has a plan.").withDetail(map[string]any{"reason": "subscribed"})
	}
	if f.activePassPlan() != nil {
		return errf("conflict", "Your account has an active pass.").withDetail(map[string]any{"reason": "pass_active"})
	}
	p, ok := f.passes[code]
	if !ok {
		return errf("not_found", "Pass not found.")
	}
	st := p.Status
	if st == "available" && p.UsesCount >= p.MaxUses {
		st = "exhausted"
	}
	switch st {
	case "exhausted":
		return errf("conflict", "This pass has no uses left.").withDetail(map[string]any{"reason": "exhausted"})
	case "expired":
		return errf("conflict", "This pass expired.").withDetail(map[string]any{"reason": "expired"})
	case "revoked":
		return errf("conflict", "This pass is inactive.").withDetail(map[string]any{"reason": "revoked"})
	}
	plan := planByID(p.Plan)
	if plan == nil {
		return errf("not_found", "Pass not found.")
	}
	if f.bill.seatsTotal > 0 && f.seatsFor() < plan.Seats {
		return errf("capacity", "No seats are free. Try again later.").withDetail(map[string]any{"reason": "no_seat"})
	}
	now := f.now().UTC()
	p.UsesCount++
	f.bill.pass = &PassGrantView{
		Plan:     plan.ID,
		Seats:    plan.Seats,
		StartsAt: now,
		EndsAt:   now.Add(time.Duration(p.Days) * 24 * time.Hour),
		Active:   true,
	}
	f.bill.seatsHeld += plan.Seats
	f.bill.waitlist = nil
	writeJSON(w, http.StatusOK, map[string]any{"pass": f.passJSON()})
	return nil
}
