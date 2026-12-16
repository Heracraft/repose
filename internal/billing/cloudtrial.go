package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/db"
)

// Cardless 7-day Cloud Solo trial defaults (DECISIONS I-2361, I-2362).
const (
	CloudTrialDefaultDays              = 7
	CloudTrialDefaultMinGitHubAgeDays  = 90
	CloudTrialDefaultMinPublicActivity = 1
	CloudTrialDefaultDiskGB            = 50
	CloudTrialDefaultEgressGB          = 25
	CloudTrialDefaultSeatPct           = waitlist.DefaultTrialSeatPct
	CloudTrialDefaultPauseAfter        = 10 * time.Minute
	CloudTrialDefaultFreezeAfter       = 20 * time.Minute
	CloudTrialDefaultCPUPct            = 90
	CloudTrialDefaultCPUWindow         = 30 * time.Minute
)

// Eligibility and activation reason codes returned by EvaluateCloudTrial and
// POST /v1/billing/cloud-trial.
const (
	CloudTrialReasonEligible          = "eligible"
	CloudTrialReasonActive            = "active"
	CloudTrialReasonDisabled          = "disabled"
	CloudTrialReasonExempt            = "exempt"
	CloudTrialReasonSuspended         = "suspended"
	CloudTrialReasonClosedAccount     = "closed_account"
	CloudTrialReasonSubscribed        = "subscribed"
	CloudTrialReasonHadSubscription   = "had_subscription"
	CloudTrialReasonPassActive        = "pass_active"
	CloudTrialReasonHadPass           = "had_pass"
	CloudTrialReasonAlreadyUsed       = "already_used"
	CloudTrialReasonNoGitHub          = "no_github"
	CloudTrialReasonGitHubUnverified  = "github_unverified"
	CloudTrialReasonGitHubTooNew      = "github_too_new"
	CloudTrialReasonGitHubNoActivity  = "github_no_activity"
	CloudTrialReasonTrialSeatsFull    = "trial_seats_full"
	CloudTrialReasonFleetFull         = "fleet_full"
)

// Errors returned by ActivateCloudTrial / ActivateCloudTrialTx.
var (
	ErrCloudTrialDisabled         = errors.New("cardless cloud trials are disabled")
	ErrCloudTrialAlreadyUsed      = errors.New("this GitHub account already used a free cloud trial")
	ErrCloudTrialHadSubscription  = errors.New("accounts with a previous plan are not eligible for a cardless cloud trial")
	ErrCloudTrialHadPass          = errors.New("accounts with a previous hosted pass are not eligible for a cardless cloud trial")
	ErrCloudTrialNoGitHub         = errors.New("sign in with GitHub to start a cardless cloud trial")
	ErrCloudTrialGitHubUnverified = errors.New("GitHub account eligibility could not be verified")
	ErrCloudTrialGitHubTooNew     = errors.New("GitHub account does not meet the minimum age for a cardless cloud trial")
	ErrCloudTrialGitHubNoActivity = errors.New("GitHub account needs public repository activity for a cardless cloud trial")
	ErrCloudTrialSeatsFull        = errors.New("free cloud trial spots are full right now")
	ErrCloudTrialFleetFull        = errors.New("repose is full; no seats are free")
)

// CloudTrialStatus is the `cloud_trial` object returned by GET /me and GET /billing.
type CloudTrialStatus struct {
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

// JSON returns the API payload for GET /me (`billing.cloud_trial`) and
// GET /billing (`cloud_trial`).
func (s CloudTrialStatus) JSON() map[string]any {
	return map[string]any{
		"eligible":        s.Eligible,
		"reason":          s.Reason,
		"plan":            s.Plan,
		"days":            s.Days,
		"memory_gb":       s.MemoryGB,
		"disk_gb":         s.DiskGB,
		"egress_gb":       s.EgressGB,
		"seats_available": s.SeatsAvailable,
		"card_available":  s.CardAvailable,
	}
}

// txSeatCounter is implemented by *waitlist.Service so seat capacity can be
// computed inside an existing advisory-locked transaction without acquiring a
// second connection from the pool.
type txSeatCounter interface {
	CountIn(ctx context.Context, q store.Querier, now time.Time) (waitlist.Count, error)
}

func seatCountForTrial(ctx context.Context, q store.Querier, seats waitlist.Seats, policy CloudTrialConfig, now time.Time) (waitlist.Count, bool, error) {
	if seats == nil {
		// No seat tracker configured (e.g. unit tests without seats): allow.
		return waitlist.Count{Total: 0, Free: 1, TrialTotal: 1}, false, nil
	}
	if sc, ok := seats.(txSeatCounter); ok {
		c, err := sc.CountIn(ctx, q, now)
		if err != nil {
			return waitlist.Count{}, true, err
		}
		if c.Total > 0 {
			c.TrialTotal = waitlist.TrialSeatBudget(c.Total, policy.SeatPct)
		}
		return c, true, nil
	}
	c, err := seats.Count(ctx)
	if err != nil {
		return waitlist.Count{}, true, err
	}
	if c.Total > 0 {
		c.TrialTotal = waitlist.TrialSeatBudget(c.Total, policy.SeatPct)
	}
	return c, true, nil
}

// HasClaimedCloudTrial reports whether githubUserID has ever claimed a
// cardless cloud trial (even across deleted accounts or handle renames).
func HasClaimedCloudTrial(ctx context.Context, q store.Querier, githubUserID int64) (bool, error) {
	if githubUserID <= 0 {
		return false, nil
	}
	var exists bool
	err := q.QueryRow(ctx, "select exists (select 1 from cloud_trial_claims where github_user_id = $1)", githubUserID).Scan(&exists)
	return exists, err
}

// EvaluateCloudTrial classifies whether user u can activate a 7-day cardless
// Cloud Solo trial right now (DECISIONS I-2361, I-2362). Never writes to the
// database.
func EvaluateCloudTrial(ctx context.Context, q store.Querier, u *store.User, cfg Config, seats waitlist.Seats, now time.Time) (CloudTrialStatus, error) {
	now = now.UTC()
	p := cfg.CloudTrialPolicy()
	st := CloudTrialStatus{
		Plan:     Solo.ID,
		Days:     p.Days,
		MemoryGB: Solo.MemoryGB,
		DiskGB:   p.DiskGB,
		EgressGB: p.EgressGB,
	}
	// Populate seat availability up front so callers (CLI, Dashboard) always
	// know whether instant card-backed checkout is open even when the user
	// falls back for GitHub eligibility reasons (DECISIONS I-2361, I-2362).
	c, tracked, err := seatCountForTrial(ctx, q, seats, p, now)
	if err != nil {
		return st, err
	}
	fleetFull := false
	trialSeatsFull := false
	switch {
	case !tracked:
		st.SeatsAvailable = true
		st.CardAvailable = true
	case c.Total == 0:
		if _, isStub := seats.(*SubscriptionSeats); isStub {
			st.SeatsAvailable = true
			st.CardAvailable = true
		} else {
			fleetFull = true
		}
	default:
		st.CardAvailable = c.Free >= Solo.Seats && c.Waiting == 0
		if c.Free < Solo.Seats {
			fleetFull = true
		} else if c.Waiting > 0 || c.Free <= Solo.Seats || c.TrialTotal <= 0 || c.TrialHeld+Solo.Seats > c.TrialTotal {
			// Protect paying subscribers and waitlisted users (DECISIONS I-2362):
			// never let an unpaid trial take the last free fleet seat or jump
			// ahead of waitlisted paying users.
			trialSeatsFull = true
		} else {
			st.SeatsAvailable = true
		}
	}

	if p.Disabled {
		st.Reason = CloudTrialReasonDisabled
		return st, nil
	}
	if u == nil {
		st.Reason = CloudTrialReasonNoGitHub
		return st, nil
	}
	if u.BillingStatus == "exempt" {
		st.Reason = CloudTrialReasonExempt
		return st, nil
	}
	if u.SuspendedAt != nil || u.BillingStatus == "suspended" {
		st.Reason = CloudTrialReasonSuspended
		return st, nil
	}
	if u.CancelledAt != nil || u.DeletedAt != nil {
		st.Reason = CloudTrialReasonClosedAccount
		return st, nil
	}
	if sub, err := LiveSubscription(ctx, q, u.ID); err != nil {
		return st, err
	} else if sub != nil {
		st.Reason = CloudTrialReasonSubscribed
		return st, nil
	}
	if cur, err := ActivePass(ctx, q, u.ID, now); err != nil {
		return st, err
	} else if cur != nil {
		if cur.IsCloudTrial() {
			st.Reason = CloudTrialReasonActive
		} else {
			st.Reason = CloudTrialReasonPassActive
		}
		return st, nil
	}
	if ever, err := EverSubscribed(ctx, q, u.ID); err != nil {
		return st, err
	} else if ever {
		st.Reason = CloudTrialReasonHadSubscription
		return st, nil
	}
	if had, err := HasHadPass(ctx, q, u.ID); err != nil {
		return st, err
	} else if had {
		st.Reason = CloudTrialReasonHadPass
		return st, nil
	}
	if u.GithubUserID == nil || *u.GithubUserID <= 0 {
		st.Reason = CloudTrialReasonNoGitHub
		return st, nil
	}
	if claimed, err := HasClaimedCloudTrial(ctx, q, *u.GithubUserID); err != nil {
		return st, err
	} else if claimed {
		st.Reason = CloudTrialReasonAlreadyUsed
		return st, nil
	}
	if u.GithubCreatedAt == nil || u.GithubCreatedAt.IsZero() || u.GithubCreatedAt.After(now) {
		st.Reason = CloudTrialReasonGitHubUnverified
		return st, nil
	}
	minAge := time.Duration(p.MinGitHubAgeDays) * 24 * time.Hour
	if now.Sub(u.GithubCreatedAt.UTC()) < minAge {
		st.Reason = CloudTrialReasonGitHubTooNew
		return st, nil
	}
	activity := 0
	hasActivityField := false
	if u.GithubPublicActivity != nil {
		activity = *u.GithubPublicActivity
		hasActivityField = true
	} else if u.GithubPublicRepos != nil {
		activity = *u.GithubPublicRepos
		hasActivityField = true
	}
	if p.MinPublicActivity > 0 {
		if !hasActivityField {
			st.Reason = CloudTrialReasonGitHubUnverified
			return st, nil
		}
		if activity < p.MinPublicActivity {
			st.Reason = CloudTrialReasonGitHubNoActivity
			return st, nil
		}
	}

	// Seat budget check (DECISIONS I-2362): paying seats are always protected.
	if fleetFull {
		st.Reason = CloudTrialReasonFleetFull
		return st, nil
	}
	if trialSeatsFull {
		st.Reason = CloudTrialReasonTrialSeatsFull
		return st, nil
	}
	st.Eligible = true
	st.Reason = CloudTrialReasonEligible
	return st, nil
}

// CloudTrialError maps a non-eligible CloudTrialStatus reason to a typed error.
func CloudTrialError(reason string) error {
	switch reason {
	case CloudTrialReasonDisabled:
		return ErrCloudTrialDisabled
	case CloudTrialReasonExempt:
		return ErrExempt
	case CloudTrialReasonSuspended:
		return ErrPassSuspended
	case CloudTrialReasonClosedAccount:
		return ErrPassClosedAccount
	case CloudTrialReasonSubscribed:
		return ErrSubscribed
	case CloudTrialReasonHadSubscription:
		return ErrCloudTrialHadSubscription
	case CloudTrialReasonActive, CloudTrialReasonPassActive:
		return ErrPassActive
	case CloudTrialReasonHadPass:
		return ErrCloudTrialHadPass
	case CloudTrialReasonAlreadyUsed:
		return ErrCloudTrialAlreadyUsed
	case CloudTrialReasonNoGitHub:
		return ErrCloudTrialNoGitHub
	case CloudTrialReasonGitHubUnverified:
		return ErrCloudTrialGitHubUnverified
	case CloudTrialReasonGitHubTooNew:
		return ErrCloudTrialGitHubTooNew
	case CloudTrialReasonGitHubNoActivity:
		return ErrCloudTrialGitHubNoActivity
	case CloudTrialReasonTrialSeatsFull:
		return ErrCloudTrialSeatsFull
	case CloudTrialReasonFleetFull:
		return ErrCloudTrialFleetFull
	default:
		return fmt.Errorf("cloud trial unavailable (%s)", reason)
	}
}

// ActivateCloudTrial atomically verifies eligibility, enforces the fleet trial
// seat budget, records the immutable GitHub numeric ID claim, and grants a
// 7-day cardless Cloud Solo trial pass.
func ActivateCloudTrial(ctx context.Context, pool *db.Pool, seats waitlist.Seats, cfg Config, u *store.User, now time.Time) (*UserPass, CloudTrialStatus, error) {
	var (
		granted *UserPass
		status  CloudTrialStatus
	)
	err := db.InTx(ctx, pool, func(tx db.Tx) error {
		var err error
		granted, status, err = ActivateCloudTrialTx(ctx, tx, seats, cfg, u, now)
		return err
	})
	return granted, status, err
}

// ActivateCloudTrialTx performs cardless Cloud Solo trial activation inside an
// existing transaction so callers (such as first-cloud POST /v1/projects) can
// atomically roll back trial activation if machine placement or creation fails.
func ActivateCloudTrialTx(ctx context.Context, tx db.Tx, seats waitlist.Seats, cfg Config, u *store.User, now time.Time) (*UserPass, CloudTrialStatus, error) {
	now = now.UTC()
	// Serialize with waitlist, checkout, and concurrent trial activations.
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", db.LockWaitlist); err != nil {
		return nil, CloudTrialStatus{}, err
	}
	// Re-read the user row inside the transaction so concurrent updates are visible.
	fresh, err := store.GetUser(ctx, tx, u.ID)
	if err != nil {
		return nil, CloudTrialStatus{}, err
	}
	st, err := EvaluateCloudTrial(ctx, tx, fresh, cfg, seats, now)
	if err != nil {
		return nil, st, err
	}
	if !st.Eligible {
		return nil, st, CloudTrialError(st.Reason)
	}
	// Close any expired-but-unclosed pass row before inserting.
	if _, err := tx.Exec(ctx, "update user_passes set closed_at = $2 where user_id = $1 and closed_at is null and ends_at <= $2", fresh.ID, now); err != nil {
		return nil, st, err
	}
	p := cfg.CloudTrialPolicy()
	ends := now.Add(time.Duration(p.Days) * 24 * time.Hour)
	// Insert user_passes row first so cloud_trial_claims can reference pass_id.
	rows, err := tx.Query(ctx, `insert into user_passes (user_id, plan, kind, seats, disk_gb, egress_gb, starts_at, ends_at, granted_by, note)
		values ($1, $2, $3, $4, $5, $6, $7, $8, 'github-trial', '')
		returning `+userPassCols,
		fresh.ID, Solo.ID, PassKindCloudTrial, Solo.Seats, p.DiskGB, p.EgressGB, now, ends)
	if err != nil {
		return nil, st, mapPassUniqueErr(err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[UserPass])
	if err != nil {
		return nil, st, mapPassUniqueErr(err)
	}
	granted := &list[0]
	// Durable anti-double-dip ledger keyed on immutable GitHub numeric ID.
	if _, err := tx.Exec(ctx, `insert into cloud_trial_claims (github_user_id, user_id, pass_id, claimed_at)
		values ($1, $2, $3, $4)`, *fresh.GithubUserID, fresh.ID, granted.ID, now); err != nil {
		if isUniqueViolation(err) {
			return nil, st, ErrCloudTrialAlreadyUsed
		}
		return nil, st, err
	}
	// Mark any open waitlist entry converted while the trial runs.
	if _, err := tx.Exec(ctx, "update waitlist set converted_at = $2 where user_id = $1 and converted_at is null", fresh.ID, now); err != nil {
		return nil, st, err
	}
	if _, err := store.Audit(ctx, tx, "user:"+fresh.ID.String(), "cloud_trial_activate", fresh.Handle, map[string]any{
		"plan": Solo.ID, "days": p.Days, "disk_gb": p.DiskGB, "egress_gb": p.EgressGB, "ends_at": ends,
	}); err != nil {
		return nil, st, err
	}
	st.Eligible = false
	st.Reason = CloudTrialReasonActive
	return granted, st, nil
}
