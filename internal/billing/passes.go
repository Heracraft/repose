package billing

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/db"
)

// Hosted trial passes (DECISIONS I-2111, I-2112): invite-only, time-boxed
// Solo, Plus or Pro access with no card. Separate from subscriptions (no
// Polar row, no MRR pollution, keeps founding Solo intro eligibility) and
// separate from billing_status = 'exempt' (memory, disk, 1x egress and
// seats are all enforced by the compute gate).

const (
	// PassDefaultDays is the default length of a new pass.
	PassDefaultDays = 14
	// PassMaxDays bounds the length of a single pass.
	PassMaxDays = 365
	// PassWarnWindow is when the first pass_ending email goes out for invite passes.
	PassWarnWindow = 3 * 24 * time.Hour
	// CloudTrialWarnWindow is when the first reminder goes out for 7-day
	// cardless cloud trials: Day 5 (48h left) and Day 6 (24h left) (I-2362).
	CloudTrialWarnWindow = 2 * 24 * time.Hour
	// StopReasonPass is the stop metric/log reason when a pass ends.
	StopReasonPass = "pass"
	// PassKindInvite is an invite-only or operator-granted hosted pass (I-2111).
	PassKindInvite = "pass"
	// PassKindCloudTrial is a GitHub-gated cardless 7-day Cloud Solo trial (I-2361).
	PassKindCloudTrial = "cloud_trial"
)

// Pass statuses reported by GET /v1/public/passes/{code}.
const (
	PassStatusAvailable = "available"
	PassStatusExhausted = "exhausted"
	PassStatusExpired   = "expired"
	PassStatusRevoked   = "revoked"
	PassStatusNotFound  = "not_found"
)

// Account event kinds for passes (DECISIONS I-2112).
const (
	KindPassEnding  = "pass_ending"
	KindPassEnded   = "pass_ended"
	KindPassGranted = "pass_granted"
)

// Errors returned by pass creation, redemption and grants.
var (
	ErrPassNotFound        = errors.New("pass not found")
	ErrPassInvalidCode     = errors.New("pass code must be 3-64 lowercase letters, digits or hyphens")
	ErrPassInvalidPlan     = errors.New("pass plan must be solo, plus or pro")
	ErrPassInvalidDays     = errors.New("pass days must be between 1 and 365")
	ErrPassExhausted       = errors.New("this pass has no uses left")
	ErrPassExpired         = errors.New("this pass expired")
	ErrPassRevoked         = errors.New("this pass is inactive")
	ErrPassAlreadyRedeemed = errors.New("you redeemed this pass before")
	ErrPassActive          = errors.New("your account has an active pass")
	ErrPassSuspended       = errors.New("this account is suspended")
	ErrPassClosedAccount   = errors.New("this account is closed")
	ErrPassNoSeat          = errors.New("repose is full; no seats are free")
	ErrPassCodeExists      = errors.New("a pass with that code already exists")
	ErrPassOverMemory      = errors.New("running machines exceed this pass's memory limit; stop a machine first")
)

var passCodeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,63}$`)

// NormalizePassCode trims and lowercases a pass code.
func NormalizePassCode(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// ValidPassCode reports whether a normalized pass code has an allowed shape.
func ValidPassCode(code string) bool {
	return passCodeRe.MatchString(code) && !strings.HasSuffix(code, "-")
}

// passAlphabet avoids visually ambiguous characters (0/o, 1/i/l).
const passAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// GeneratePassCode generates a random 12-character code (~60 bits of entropy),
// formatted as three 4-character groups ("abcd-efgh-jkmn").
func GeneratePassCode() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	out := make([]byte, 0, 14)
	for i, b := range raw {
		if i > 0 && i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, passAlphabet[int(b)%len(passAlphabet)])
	}
	return string(out), nil
}

// Pass is one row of the passes table (a mintable redemption code).
type Pass struct {
	ID        uuid.UUID  `db:"id"`
	Code      string     `db:"code"`
	Plan      string     `db:"plan"`
	Days      int        `db:"days"`
	MaxUses   int        `db:"max_uses"`
	UsesCount int        `db:"uses_count"`
	ExpiresAt *time.Time `db:"expires_at"`
	RevokedAt *time.Time `db:"revoked_at"`
	Note      string     `db:"note"`
	CreatedBy string     `db:"created_by"`
	CreatedAt time.Time  `db:"created_at"`
}

const passCols = `id, code, plan, days, max_uses, uses_count, expires_at, revoked_at, note, created_by, created_at`

// StatusAt classifies the pass at now.
func (p *Pass) StatusAt(now time.Time) string {
	if p == nil {
		return PassStatusNotFound
	}
	if p.RevokedAt != nil {
		return PassStatusRevoked
	}
	if p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
		return PassStatusExpired
	}
	if p.UsesCount >= p.MaxUses {
		return PassStatusExhausted
	}
	return PassStatusAvailable
}

// PlanInfo returns the hosted plan this pass grants.
func (p *Pass) PlanInfo() Plan {
	if pl, ok := PlanByID(p.Plan); ok && pl.SellsFleetMemory() {
		return pl
	}
	return Solo
}

// UserPass is one row of user_passes: a user's redeemed, granted, or
// GitHub-gated cardless cloud trial pass.
type UserPass struct {
	ID        uuid.UUID  `db:"id"`
	UserID    uuid.UUID  `db:"user_id"`
	PassID    *uuid.UUID `db:"pass_id"`
	Plan      string     `db:"plan"`
	Kind      string     `db:"kind"`
	Seats     int        `db:"seats"`
	DiskGB    *int       `db:"disk_gb"`
	EgressGB  *int       `db:"egress_gb"`
	StartsAt  time.Time  `db:"starts_at"`
	EndsAt    time.Time  `db:"ends_at"`
	ClosedAt  *time.Time `db:"closed_at"`
	GrantedBy string     `db:"granted_by"`
	Note      string     `db:"note"`
	CreatedAt time.Time  `db:"created_at"`
}

const userPassCols = `id, user_id, pass_id, plan, kind, seats, disk_gb, egress_gb, starts_at, ends_at, closed_at, granted_by, note, created_at`

// IsCloudTrial reports whether this pass is an unpaid cardless Cloud Solo trial
// (DECISIONS I-2361).
func (up *UserPass) IsCloudTrial() bool {
	return up != nil && up.Kind == PassKindCloudTrial
}

// Active reports whether the pass is open and has not ended at now.
func (up *UserPass) Active(now time.Time) bool {
	return up != nil && up.ClosedAt == nil && now.Before(up.EndsAt)
}

// Ended reports whether the pass has ended by now (or was closed).
func (up *UserPass) Ended(now time.Time) bool {
	return up != nil && !up.Active(now)
}

// PlanInfo returns the base hosted Plan struct for this grant.
func (up *UserPass) PlanInfo() Plan {
	if up != nil {
		if pl, ok := PlanByID(up.Plan); ok && pl.SellsFleetMemory() {
			return pl
		}
	}
	return Solo
}

// EffectivePlan returns PlanInfo with any per-grant disk/egress caps applied
// (e.g. 50 GB disk and 25 GB hard egress cap for cardless Cloud Solo trials,
// DECISIONS I-2362).
func (up *UserPass) EffectivePlan() Plan {
	p := up.PlanInfo()
	if up != nil {
		if up.DiskGB != nil && *up.DiskGB > 0 {
			p.DiskGB = *up.DiskGB
		}
		if up.EgressGB != nil && *up.EgressGB > 0 {
			p.EgressGB = *up.EgressGB
		}
	}
	return p
}

// Period returns the pass's usage window. Start is truncated down to the UTC
// hour so usage_hours (which buckets by truncated UTC hour) includes the first
// hour of the pass (DECISIONS I-2112).
func (up *UserPass) Period() Period {
	return Period{Start: up.StartsAt.UTC().Truncate(time.Hour), End: up.EndsAt.UTC()}
}

// DaysLeft returns whole days remaining, rounded up, or 0 if ended.
func (up *UserPass) DaysLeft(now time.Time) int {
	if !up.Active(now) {
		return 0
	}
	return int(math.Ceil(up.EndsAt.Sub(now).Hours() / 24))
}

// JSON is the `pass` object in GET /me and GET /billing.
func (up *UserPass) JSON(now time.Time) any {
	if up == nil {
		return nil
	}
	kind := up.Kind
	if kind == "" {
		kind = PassKindInvite
	}
	eff := up.EffectivePlan()
	return map[string]any{
		"plan":      up.Plan,
		"kind":      kind,
		"seats":     up.Seats,
		"memory_gb": eff.MemoryGB,
		"disk_gb":   eff.DiskGB,
		"egress_gb": eff.EgressGB,
		"starts_at": up.StartsAt.UTC(),
		"ends_at":   up.EndsAt.UTC(),
		"active":    up.Active(now),
	}
}

// PassEgressStops reports whether a pass has reached its 1x egress ceiling
// (DECISIONS I-2112, I-2362). Passes carry no card for metered overage, so
// machines stop at the effective egress cap instead of 4x.
func PassEgressStops(plan Plan, egressBytes int64) bool {
	return plan.EgressMetered() && egressBytes >= int64(plan.EgressGB)<<30
}

// PassEgressRefusal is the gate refusal when a pass hits its egress cap.
func PassEgressRefusal(plan Plan, egressBytes int64, url string) *Refusal {
	return passEgressRefusal(plan, egressBytes, url, false)
}

func passEgressRefusal(plan Plan, egressBytes int64, url string, isTrial bool) *Refusal {
	noun := "pass"
	if isTrial {
		noun = "free trial"
	}
	d := map[string]any{
		"reason":   ReasonEgressLimit,
		"plan":     plan.ID,
		"limit_gb": plan.EgressGB,
		"used_gb":  GBCeil(egressBytes),
		"pass":     true,
	}
	if isTrial {
		d["trial"] = true
	}
	return &Refusal{
		Reason: ReasonEgressLimit,
		Message: fmt.Sprintf("Your %s %s hit its %d GB egress limit, so your machines stopped. Choose a plan at %s.",
			plan.Name, noun, plan.EgressGB, url),
		Detail: d,
	}
}

// PassNeedsPlanMessage is the refusal when a hosted pass or cardless cloud
// trial has ended and no paid plan took its place.
func PassNeedsPlanMessage(p *UserPass, url string) string {
	if p == nil {
		return fmt.Sprintf("Choose a plan at %s first.", url)
	}
	noun := "pass"
	if p.IsCloudTrial() {
		noun = "free trial"
	}
	return fmt.Sprintf("Your %s %s ended on %s. Choose a plan at %s to start your machines again.",
		p.PlanInfo().Name, noun, TrialDay(p.EndsAt), url)
}

// PassEndingPayload is pass_ending's and pass_ended's summary.
type PassEndingPayload struct {
	Plan           string     `json:"plan"`
	Trial          bool       `json:"trial,omitempty"`
	AmountCents    int64      `json:"amount_cents,omitempty"`
	EndsAt         time.Time  `json:"ends_at"`
	RetentionUntil *time.Time `json:"retention_until,omitempty"`
	Stopped        int        `json:"stopped,omitempty"`
}

// PassGrantedPayload is pass_granted's summary when an operator grants a pass
// directly to an account.
type PassGrantedPayload struct {
	Plan   string    `json:"plan"`
	Days   int       `json:"days"`
	EndsAt time.Time `json:"ends_at"`
}

// IsHostedPlan reports whether planID is one of the hosted tiers (solo, plus, pro).
func IsHostedPlan(planID string) (Plan, bool) {
	p, ok := PlanByID(planID)
	if !ok || !p.SellsFleetMemory() {
		return Plan{}, false
	}
	return p, true
}

// ActivePass returns the user's currently active hosted pass, or nil.
func ActivePass(ctx context.Context, q store.Querier, userID uuid.UUID, now time.Time) (*UserPass, error) {
	rows, err := q.Query(ctx, "select "+userPassCols+" from user_passes where user_id = $1 and closed_at is null and ends_at > $2 order by created_at desc limit 1", userID, now.UTC())
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[UserPass])
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

// LatestPass returns the user's most recent pass (active or ended), or nil.
func LatestPass(ctx context.Context, q store.Querier, userID uuid.UUID) (*UserPass, error) {
	rows, err := q.Query(ctx, "select "+userPassCols+" from user_passes where user_id = $1 order by created_at desc limit 1", userID)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[UserPass])
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

// HasHadPass reports whether the user has ever redeemed or been granted a pass.
func HasHadPass(ctx context.Context, q store.Querier, userID uuid.UUID) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, "select exists (select 1 from user_passes where user_id = $1)", userID).Scan(&ok)
	return ok, err
}

// LookupPass reads a pass by code and classifies its status at now.
func LookupPass(ctx context.Context, q store.Querier, rawCode string, now time.Time) (*Pass, string, error) {
	code := NormalizePassCode(rawCode)
	if !ValidPassCode(code) {
		return nil, PassStatusNotFound, nil
	}
	rows, err := q.Query(ctx, "select "+passCols+" from passes where code = $1", code)
	if err != nil {
		return nil, "", err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[Pass])
	if err != nil {
		return nil, "", err
	}
	if len(list) == 0 {
		return nil, PassStatusNotFound, nil
	}
	p := &list[0]
	return p, p.StatusAt(now), nil
}

// CreatePassParams configures a newly minted pass code.
type CreatePassParams struct {
	Code      string // optional; random when empty
	Plan      string // solo | plus | pro
	Days      int    // defaults to PassDefaultDays when 0
	MaxUses   int    // defaults to 1 when 0
	ExpiresAt *time.Time
	Note      string
	CreatedBy string
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// CreatePass inserts a new mintable pass code.
func CreatePass(ctx context.Context, pool *db.Pool, in CreatePassParams) (*Pass, error) {
	if _, ok := IsHostedPlan(in.Plan); !ok {
		return nil, ErrPassInvalidPlan
	}
	days := in.Days
	if days == 0 {
		days = PassDefaultDays
	}
	if days < 1 || days > PassMaxDays {
		return nil, ErrPassInvalidDays
	}
	maxUses := in.MaxUses
	if maxUses == 0 {
		maxUses = 1
	}
	if maxUses < 1 {
		return nil, errors.New("max uses must be at least 1")
	}
	code := NormalizePassCode(in.Code)
	if code == "" {
		var err error
		code, err = GeneratePassCode()
		if err != nil {
			return nil, fmt.Errorf("generate pass code: %w", err)
		}
	} else if !ValidPassCode(code) {
		return nil, ErrPassInvalidCode
	}
	var out Pass
	err := db.InTx(ctx, pool, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `insert into passes (code, plan, days, max_uses, expires_at, note, created_by)
			values ($1, $2, $3, $4, $5, $6, $7)
			returning `+passCols,
			code, in.Plan, days, maxUses, in.ExpiresAt, strings.TrimSpace(in.Note), in.CreatedBy)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrPassCodeExists
			}
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByName[Pass])
		if err != nil {
			if isUniqueViolation(err) {
				return ErrPassCodeExists
			}
			return err
		}
		out = list[0]
		_, err = store.Audit(ctx, tx, in.CreatedBy, "pass_create", code, map[string]any{
			"plan": in.Plan, "days": days, "max_uses": maxUses, "note": strings.TrimSpace(in.Note),
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// RedeemPass claims a pass code for user u. It verifies account standing,
// pass availability and seat capacity in a single transaction under the
// waitlist advisory lock so concurrent redemptions cannot oversubscribe the
// pass or the fleet.
func RedeemPass(ctx context.Context, pool *db.Pool, seats waitlist.Seats, u *store.User, rawCode string, now time.Time) (*UserPass, error) {
	now = now.UTC()
	code := NormalizePassCode(rawCode)
	if !ValidPassCode(code) {
		return nil, ErrPassNotFound
	}
	if u.BillingStatus == "exempt" {
		return nil, ErrExempt
	}
	if u.SuspendedAt != nil || u.BillingStatus == "suspended" {
		return nil, ErrPassSuspended
	}
	if u.CancelledAt != nil || u.DeletedAt != nil {
		return nil, ErrPassClosedAccount
	}
	var granted *UserPass
	err := db.InTx(ctx, pool, func(tx db.Tx) error {
		// Advisory lock serializes seat capacity checks alongside waitlist and checkout.
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", db.LockWaitlist); err != nil {
			return err
		}
		sub, err := LiveSubscription(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if sub != nil {
			return ErrSubscribed
		}
		if cur, err := ActivePass(ctx, tx, u.ID, now); err != nil {
			return err
		} else if cur != nil {
			return ErrPassActive
		}
		// Close any expired-but-unclosed pass row before inserting a new open row
		// so the partial unique index user_passes_one_open_idx stays satisfied.
		if _, err := tx.Exec(ctx, "update user_passes set closed_at = $2 where user_id = $1 and closed_at is null and ends_at <= $2", u.ID, now); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "select "+passCols+" from passes where code = $1 for update", code)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByName[Pass])
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return ErrPassNotFound
		}
		p := &list[0]
		var already bool
		if err := tx.QueryRow(ctx, "select exists (select 1 from user_passes where pass_id = $1 and user_id = $2)", p.ID, u.ID).Scan(&already); err != nil {
			return err
		}
		if already {
			return ErrPassAlreadyRedeemed
		}
		switch p.StatusAt(now) {
		case PassStatusRevoked:
			return ErrPassRevoked
		case PassStatusExpired:
			return ErrPassExpired
		case PassStatusExhausted:
			return ErrPassExhausted
		}
		plan := p.PlanInfo()
		// Prevent a downgrade leak if machines from a larger expired pass are
		// still running before the hourly dunning tick stops them.
		if _, usedGB, err := RunningMemory(ctx, tx, u.ID, uuid.Nil); err != nil {
			return err
		} else if usedGB > plan.MemoryGB {
			return ErrPassOverMemory
		}
		// Seat check: when a seat tracker is configured, enforce capacity
		// without joining the waitlist (even when derived host capacity is 0).
		if seats != nil && plan.Seats > 0 {
			ok, err := seats.Fits(ctx, u.ID.String(), plan.Seats)
			if err != nil {
				return err
			}
			if !ok {
				return ErrPassNoSeat
			}
		}
		ends := now.Add(time.Duration(p.Days) * 24 * time.Hour)
		urows, err := tx.Query(ctx, `insert into user_passes (user_id, pass_id, plan, seats, starts_at, ends_at, granted_by, note)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			returning `+userPassCols,
			u.ID, p.ID, plan.ID, plan.Seats, now, ends, "code:"+p.Code, p.Note)
		if err != nil {
			return mapPassUniqueErr(err)
		}
		ulist, err := pgx.CollectRows(urows, pgx.RowToStructByName[UserPass])
		if err != nil {
			return mapPassUniqueErr(err)
		}
		granted = &ulist[0]
		if _, err := tx.Exec(ctx, "update passes set uses_count = uses_count + 1 where id = $1", p.ID); err != nil {
			return err
		}
		// Mark any open waitlist entry converted so a pass holder does not also
		// hold a waitlist invite seat or receive waitlist emails while running.
		if _, err := tx.Exec(ctx, "update waitlist set converted_at = $2 where user_id = $1 and converted_at is null", u.ID, now); err != nil {
			return err
		}
		_, err = store.Audit(ctx, tx, "user:"+u.ID.String(), "pass_redeem", p.Code, map[string]any{
			"plan": plan.ID, "days": p.Days, "ends_at": ends,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return granted, nil
}

func mapPassUniqueErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "user_passes_one_open_idx":
			return ErrPassActive
		case "user_passes_pass_user_idx":
			return ErrPassAlreadyRedeemed
		}
	}
	return err
}

// GrantPass grants a hosted pass directly to a user (repose-admin passes grant).
func GrantPass(ctx context.Context, pool *db.Pool, userID uuid.UUID, planID string, days int, by, note string, now time.Time, notifyUser bool) (*UserPass, error) {
	now = now.UTC()
	plan, ok := IsHostedPlan(planID)
	if !ok {
		return nil, ErrPassInvalidPlan
	}
	if days == 0 {
		days = PassDefaultDays
	}
	if days < 1 || days > PassMaxDays {
		return nil, ErrPassInvalidDays
	}
	var granted *UserPass
	err := db.InTx(ctx, pool, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", db.LockWaitlist); err != nil {
			return err
		}
		u, err := store.GetUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		if u.BillingStatus == "exempt" {
			return ErrExempt
		}
		if u.SuspendedAt != nil || u.BillingStatus == "suspended" {
			return ErrPassSuspended
		}
		if u.CancelledAt != nil || u.DeletedAt != nil {
			return ErrPassClosedAccount
		}
		if sub, err := LiveSubscription(ctx, tx, u.ID); err != nil {
			return err
		} else if sub != nil {
			return ErrSubscribed
		}
		if cur, err := ActivePass(ctx, tx, u.ID, now); err != nil {
			return err
		} else if cur != nil {
			return ErrPassActive
		}
		if _, err := tx.Exec(ctx, "update user_passes set closed_at = $2 where user_id = $1 and closed_at is null and ends_at <= $2", u.ID, now); err != nil {
			return err
		}
		if _, usedGB, err := RunningMemory(ctx, tx, u.ID, uuid.Nil); err != nil {
			return err
		} else if usedGB > plan.MemoryGB {
			return ErrPassOverMemory
		}
		ends := now.Add(time.Duration(days) * 24 * time.Hour)
		urows, err := tx.Query(ctx, `insert into user_passes (user_id, plan, seats, starts_at, ends_at, granted_by, note)
			values ($1, $2, $3, $4, $5, $6, $7)
			returning `+userPassCols,
			u.ID, plan.ID, plan.Seats, now, ends, by, strings.TrimSpace(note))
		if err != nil {
			return mapPassUniqueErr(err)
		}
		ulist, err := pgx.CollectRows(urows, pgx.RowToStructByName[UserPass])
		if err != nil {
			return mapPassUniqueErr(err)
		}
		granted = &ulist[0]
		if _, err := tx.Exec(ctx, "update waitlist set converted_at = $2 where user_id = $1 and converted_at is null", u.ID, now); err != nil {
			return err
		}
		if notifyUser {
			if _, err := events.InsertAccount(ctx, tx, u.ID, now, KindPassGranted, PassGrantedPayload{
				Plan: plan.ID, Days: days, EndsAt: ends,
			}); err != nil {
				return err
			}
		}
		_, err = store.Audit(ctx, tx, by, "pass_grant", u.Handle, map[string]any{
			"plan": plan.ID, "days": days, "ends_at": ends, "note": strings.TrimSpace(note),
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return granted, nil
}

// ExtendPass extends a user's active pass by addDays and/or changes its plan tier.
func ExtendPass(ctx context.Context, pool *db.Pool, userID uuid.UUID, addDays int, planID, by string, now time.Time) (*UserPass, error) {
	now = now.UTC()
	if addDays < 0 || addDays > PassMaxDays {
		return nil, ErrPassInvalidDays
	}
	var newPlan *Plan
	if planID != "" {
		p, ok := IsHostedPlan(planID)
		if !ok {
			return nil, ErrPassInvalidPlan
		}
		newPlan = &p
	}
	var updated *UserPass
	err := db.InTx(ctx, pool, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", db.LockWaitlist); err != nil {
			return err
		}
		cur, err := ActivePass(ctx, tx, userID, now)
		if err != nil {
			return err
		}
		if cur == nil {
			return ErrPassNotFound
		}
		targetPlan := cur.PlanInfo()
		if newPlan != nil {
			targetPlan = *newPlan
			if _, usedGB, err := RunningMemory(ctx, tx, userID, uuid.Nil); err != nil {
				return err
			} else if usedGB > targetPlan.MemoryGB {
				return ErrPassOverMemory
			}
		}
		newEnds := cur.EndsAt.UTC().Add(time.Duration(addDays) * 24 * time.Hour)
		if newEnds.Sub(cur.StartsAt.UTC()) > PassMaxDays*24*time.Hour {
			return ErrPassInvalidDays
		}
		urows, err := tx.Query(ctx, `update user_passes set plan = $2, seats = $3, ends_at = $4
			where id = $1 returning `+userPassCols, cur.ID, targetPlan.ID, targetPlan.Seats, newEnds)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(urows, pgx.RowToStructByName[UserPass])
		if err != nil {
			return err
		}
		updated = &list[0]
		u, err := store.GetUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		_, err = store.Audit(ctx, tx, by, "pass_extend", u.Handle, map[string]any{
			"plan": targetPlan.ID, "add_days": addDays, "ends_at": newEnds,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// CloseOpenPasses closes any open pass rows for a user and returns how many
// rows were closed (used when a Polar subscription arrives or account closes).
func CloseOpenPasses(ctx context.Context, q store.Querier, userID uuid.UUID, now time.Time) (int64, error) {
	tag, err := q.Exec(ctx, "update user_passes set closed_at = $2 where user_id = $1 and closed_at is null", userID, now.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
