package admin

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
)

// passesCmd implements `repose-admin passes` (DECISIONS I-2111, I-2112):
// mint, list, inspect and revoke invite-only hosted trial passes for Solo,
// Plus and Pro, or grant/extend/end a pass on a handle directly.
func (e *Env) passesCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return ErrUsage
	}
	if err := e.connect(ctx); err != nil {
		return err
	}
	switch args[0] {
	case "create":
		return e.passesCreate(ctx, args[1:])
	case "list":
		return e.passesList(ctx, args[1:])
	case "active":
		return e.passesActive(ctx, args[1:])
	case "show":
		return e.passesShow(ctx, args[1:])
	case "revoke":
		return e.passesRevoke(ctx, args[1:])
	case "grant":
		return e.passesGrant(ctx, args[1:])
	case "extend":
		return e.passesExtend(ctx, args[1:])
	case "end":
		return e.passesEnd(ctx, args[1:])
	}
	return fmt.Errorf("%w: passes create|list|active|show|revoke|grant|extend|end", ErrUsage)
}

func passBaseURL() string {
	base := strings.TrimRight(os.Getenv("DASHBOARD_URL"), "/")
	if base == "" {
		base = "https://repose.run"
	}
	return base
}

func (e *Env) passesCreate(ctx context.Context, args []string) error {
	var planFlag, codeFlag, expiresFlag, noteFlag *string
	var daysFlag, usesFlag *int
	fs, err := flagsFor("passes create", args, func(fs *flag.FlagSet) {
		planFlag = fs.String("plan", "solo", "plan tier: solo, plus or pro")
		daysFlag = fs.Int("days", billing.PassDefaultDays, "pass length in days (1-365)")
		usesFlag = fs.Int("uses", 1, "maximum redemptions")
		expiresFlag = fs.String("expires", "", "code expiry duration (e.g. 30d, 72h) or RFC3339 timestamp")
		codeFlag = fs.String("code", "", "custom code (default random)")
		noteFlag = fs.String("note", "", "operator note (never shown to users)")
	})
	if err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: passes create takes flags only", ErrUsage)
	}
	var expiresAt *time.Time
	if raw := strings.TrimSpace(*expiresFlag); raw != "" {
		t, err := parsePassExpiry(raw, time.Now())
		if err != nil {
			return fmt.Errorf("%w: --expires %q: %v", ErrUsage, raw, err)
		}
		expiresAt = &t
	}
	p, err := billing.CreatePass(ctx, e.pool, billing.CreatePassParams{
		Code:      *codeFlag,
		Plan:      strings.ToLower(strings.TrimSpace(*planFlag)),
		Days:      *daysFlag,
		MaxUses:   *usesFlag,
		ExpiresAt: expiresAt,
		Note:      *noteFlag,
		CreatedBy: e.Actor,
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "%s/try/%s\n", passBaseURL(), p.Code)
	_, _ = fmt.Fprintf(e.Stdout, "code=%s plan=%s days=%d uses=0/%d expires=%s note=%s\n",
		p.Code, p.Plan, p.Days, p.MaxUses, fmtTime(p.ExpiresAt), orDash(p.Note))
	return nil
}

func (e *Env) passesList(ctx context.Context, args []string) error {
	var allFlag *bool
	fs, err := flagsFor("passes list", args, func(fs *flag.FlagSet) {
		allFlag = fs.Bool("all", false, "include used, expired and revoked passes")
	})
	if err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: passes list [--all]", ErrUsage)
	}
	now := time.Now().UTC()
	var rows pgx.Rows
	if *allFlag {
		rows, err = e.pool.Query(ctx, `select id, code, plan, days, max_uses, uses_count, expires_at, revoked_at, note, created_by, created_at
			from passes order by created_at desc limit 200`)
	} else {
		rows, err = e.pool.Query(ctx, `select id, code, plan, days, max_uses, uses_count, expires_at, revoked_at, note, created_by, created_at
			from passes
			where revoked_at is null and uses_count < max_uses and (expires_at is null or expires_at > $1)
			order by created_at desc limit 200`, now)
	}
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[billing.Pass])
	if err != nil {
		return err
	}
	out := [][]string{{"CODE", "PLAN", "DAYS", "USES", "STATUS", "EXPIRES", "NOTE"}}
	for i := range list {
		p := &list[i]
		out = append(out, []string{
			p.Code, p.Plan, strconv.Itoa(p.Days),
			fmt.Sprintf("%d/%d", p.UsesCount, p.MaxUses),
			p.StatusAt(now), fmtTime(p.ExpiresAt), orDash(p.Note),
		})
	}
	e.table(out)
	return nil
}

func (e *Env) passesActive(ctx context.Context, args []string) error {
	var allFlag *bool
	fs, err := flagsFor("passes active", args, func(fs *flag.FlagSet) {
		allFlag = fs.Bool("all", false, "include ended passes")
	})
	if err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: passes active [--all]", ErrUsage)
	}
	now := time.Now().UTC()
	type holder struct {
		handle    string
		plan      string
		startsAt  time.Time
		endsAt    time.Time
		closedAt  *time.Time
		grantedBy string
		code      *string
		note      string
	}
	q := `select u.handle, up.plan, up.starts_at, up.ends_at, up.closed_at, up.granted_by, p.code, up.note
		from user_passes up
		join users u on u.id = up.user_id
		left join passes p on p.id = up.pass_id`
	var rows pgx.Rows
	if *allFlag {
		rows, err = e.pool.Query(ctx, q+` order by up.created_at desc limit 200`)
	} else {
		rows, err = e.pool.Query(ctx, q+` where up.closed_at is null and up.ends_at > $1 order by up.ends_at asc limit 200`, now)
	}
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (holder, error) {
		var h holder
		return h, r.Scan(&h.handle, &h.plan, &h.startsAt, &h.endsAt, &h.closedAt, &h.grantedBy, &h.code, &h.note)
	})
	if err != nil {
		return err
	}
	out := [][]string{{"HANDLE", "PLAN", "STATE", "ENDS", "SOURCE", "NOTE"}}
	for _, h := range list {
		up := billing.UserPass{EndsAt: h.endsAt, ClosedAt: h.closedAt}
		state := "ended"
		if up.Active(now) {
			state = fmt.Sprintf("active (%dd)", up.DaysLeft(now))
		}
		src := h.grantedBy
		if h.code != nil && *h.code != "" {
			src = "code:" + *h.code
		}
		out = append(out, []string{
			h.handle, h.plan, state, h.endsAt.UTC().Format("2006-01-02"), orDash(src), orDash(h.note),
		})
	}
	e.table(out)
	return nil
}

func (e *Env) passesShow(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: passes show CODE", ErrUsage)
	}
	now := time.Now()
	p, st, err := billing.LookupPass(ctx, e.pool, args[0], now)
	if err != nil {
		return err
	}
	if p == nil {
		return billing.ErrPassNotFound
	}
	_, _ = fmt.Fprintf(e.Stdout, "url:     %s/try/%s\ncode:    %s\nplan:    %s\ndays:    %d\nuses:    %d/%d\nstatus:  %s\nexpires: %s\nrevoked: %s\nnote:    %s\nby:      %s\ncreated: %s\n",
		passBaseURL(), p.Code, p.Code, p.Plan, p.Days, p.UsesCount, p.MaxUses, st, fmtTime(p.ExpiresAt), fmtTime(p.RevokedAt), orDash(p.Note), orDash(p.CreatedBy), p.CreatedAt.UTC().Format(time.RFC3339))

	type redemption struct {
		handle   string
		startsAt time.Time
		endsAt   time.Time
		closedAt *time.Time
	}
	rows, err := e.pool.Query(ctx, `select u.handle, up.starts_at, up.ends_at, up.closed_at
		from user_passes up join users u on u.id = up.user_id
		where up.pass_id = $1 order by up.created_at desc`, p.ID)
	if err != nil {
		return err
	}
	redemptions, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (redemption, error) {
		var x redemption
		return x, r.Scan(&x.handle, &x.startsAt, &x.endsAt, &x.closedAt)
	})
	if err != nil {
		return err
	}
	if len(redemptions) == 0 {
		return nil
	}
	_, _ = fmt.Fprintln(e.Stdout)
	out := [][]string{{"HANDLE", "STARTED", "ENDS", "STATE"}}
	for _, r := range redemptions {
		state := "active"
		if r.closedAt != nil || !now.Before(r.endsAt) {
			state = "ended"
		}
		out = append(out, []string{r.handle, r.startsAt.UTC().Format("2006-01-02"), r.endsAt.UTC().Format("2006-01-02"), state})
	}
	e.table(out)
	return nil
}

func (e *Env) passesRevoke(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: passes revoke CODE", ErrUsage)
	}
	code := billing.NormalizePassCode(args[0])
	var passID uuid.UUID
	var wasRevoked bool
	err := e.pool.QueryRow(ctx, `with cur as (select id, revoked_at is not null as was_revoked from passes where code = $1)
		update passes p set revoked_at = coalesce(p.revoked_at, now())
		from cur where p.id = cur.id
		returning p.id, cur.was_revoked`, code).Scan(&passID, &wasRevoked)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return billing.ErrPassNotFound
		}
		return err
	}
	if wasRevoked {
		_, _ = fmt.Fprintf(e.Stdout, "%s was already revoked\n", code)
		return nil
	}
	if _, err := e.audited(ctx, "pass_revoke", code, nil); err != nil {
		return err
	}
	var activeHolders int
	_ = e.pool.QueryRow(ctx, "select count(*) from user_passes where pass_id = $1 and closed_at is null and ends_at > now()", passID).Scan(&activeHolders)
	if activeHolders > 0 {
		_, _ = fmt.Fprintf(e.Stdout, "revoked %s (%d active pass holder(s) keep running; use `passes end HANDLE` to stop one)\n", code, activeHolders)
	} else {
		_, _ = fmt.Fprintf(e.Stdout, "revoked %s\n", code)
	}
	return nil
}

func (e *Env) passesGrant(ctx context.Context, args []string) error {
	var planFlag, noteFlag *string
	var daysFlag *int
	var notifyFlag *bool
	fs, err := flagsFor("passes grant", args, func(fs *flag.FlagSet) {
		planFlag = fs.String("plan", "solo", "plan tier: solo, plus or pro")
		daysFlag = fs.Int("days", billing.PassDefaultDays, "pass length in days (1-365)")
		noteFlag = fs.String("note", "", "operator note")
		notifyFlag = fs.Bool("notify", true, "email the user that their pass is ready")
	})
	if err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("%w: passes grant HANDLE --plan solo|plus|pro [--days 14] [--note TEXT] [--notify=true]", ErrUsage)
	}
	u, err := e.findUser(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	up, err := billing.GrantPass(ctx, e.pool, u.ID, strings.ToLower(strings.TrimSpace(*planFlag)), *daysFlag, e.Actor, *noteFlag, time.Now(), *notifyFlag)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "granted %s %s pass until %s\n", u.Handle, up.Plan, up.EndsAt.UTC().Format("2006-01-02"))
	return nil
}

func (e *Env) passesExtend(ctx context.Context, args []string) error {
	var planFlag *string
	var daysFlag *int
	fs, err := flagsFor("passes extend", args, func(fs *flag.FlagSet) {
		daysFlag = fs.Int("days", 0, "additional days to add to the active pass")
		planFlag = fs.String("plan", "", "new hosted plan tier: solo, plus or pro")
	})
	if err != nil {
		return err
	}
	if fs.NArg() != 1 || (*daysFlag == 0 && strings.TrimSpace(*planFlag) == "") {
		return fmt.Errorf("%w: passes extend HANDLE [--days N] [--plan solo|plus|pro]", ErrUsage)
	}
	u, err := e.findUser(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	up, err := billing.ExtendPass(ctx, e.pool, u.ID, *daysFlag, strings.ToLower(strings.TrimSpace(*planFlag)), e.Actor, time.Now())
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "updated %s pass to %s until %s\n", u.Handle, up.Plan, up.EndsAt.UTC().Format("2006-01-02"))
	return nil
}

func (e *Env) passesEnd(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: passes end HANDLE", ErrUsage)
	}
	u, err := e.findUser(ctx, args[0])
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var passID uuid.UUID
	err = e.pool.QueryRow(ctx, `update user_passes
		set ends_at = greatest(starts_at + interval '1 microsecond', least(ends_at, $2)),
		    closed_at = $2
		where user_id = $1 and closed_at is null and ends_at > $2 returning id`, u.ID, now).Scan(&passID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%s has no active pass", u.Handle)
		}
		return err
	}
	keepOwn := !billing.OwnTrialOf(u).Ended(now)
	projects, _ := store.ListUserProjects(ctx, e.pool, u.ID)
	stopping := 0
	for _, p := range projects {
		if p.State != "running" && p.State != "starting" {
			continue
		}
		// Leave own-host machines running while the account's Own hardware
		// trial is still available or running, matching Dunning.endPass.
		if keepOwn {
			if own, err := billing.OnOwnHost(ctx, e.pool, p.ID); err == nil && own {
				continue
			}
		}
		pid := p.ID
		if _, err := e.enqueue(ctx, ops.NewOp{Kind: ops.KindStop, ProjectID: &pid, Params: map[string]any{"snapshot": true}, Phases: ops.PlanStop()}, false); err != nil {
			_, _ = fmt.Fprintf(e.Stderr, "warning: stop %s: %v\n", p.Slug, err)
		} else {
			stopping++
		}
	}
	if _, err := e.audited(ctx, "pass_end", u.Handle, map[string]any{"pass_id": passID.String(), "stopping": stopping}); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "ended active pass for %s (%d project(s) stopping)\n", u.Handle, stopping)
	return nil
}

// parsePassExpiry accepts day suffixes ("30d"), Go durations ("72h"), or
// future RFC3339 timestamps.
func parsePassExpiry(raw string, now time.Time) (time.Time, error) {
	if strings.HasSuffix(raw, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil || n <= 0 {
			return time.Time{}, errors.New("expected positive days like 30d")
		}
		return now.UTC().Add(time.Duration(n) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d <= 0 {
			return time.Time{}, errors.New("duration must be positive")
		}
		return now.UTC().Add(d), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, errors.New("expected 30d, 72h, or RFC3339")
	}
	if !t.After(now) {
		return time.Time{}, errors.New("expiry must be in the future")
	}
	return t.UTC(), nil
}
