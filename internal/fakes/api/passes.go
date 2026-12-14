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

// PassGrantView mirrors GET /me and GET /billing's pass object (I-2111).
type PassGrantView struct {
	Plan     string    `json:"plan"`
	Seats    int       `json:"seats"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	Active   bool      `json:"active"`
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
	return planByID(f.bill.pass.Plan)
}

func (f *Fake) passJSON() *PassGrantView {
	if f.bill.pass == nil || f.hasSubscription() {
		return nil
	}
	cp := *f.bill.pass
	cp.Active = cp.Active && f.now().Before(cp.EndsAt)
	return &cp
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
