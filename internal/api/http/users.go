package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// userJSON is GET /me's body (api.md "Users", DECISIONS I-289): billing is
// a projection of the live subscription, limits are the plan's, and
// trial_credit_cents is always 0 (kept one release).
func (s *Server) userJSON(ctx context.Context, u *store.User) (map[string]any, error) {
	now := s.now()
	u = s.refreshGitHubForTrial(ctx, u, false)
	sub, err := billing.LiveSubscription(ctx, s.d.Pool, u.ID)
	if err != nil {
		return nil, err
	}
	var pass *billing.UserPass
	if sub == nil {
		pass, err = billing.LatestPass(ctx, s.d.Pool, u.ID)
		if err != nil {
			return nil, err
		}
	}
	var passJSON any
	if u.BillingStatus != "exempt" {
		passJSON = pass.JSON(now)
	}
	cloudTrial, err := billing.EvaluateCloudTrial(ctx, s.d.Pool, u, s.d.Gate.Config(), s.trialSeats(), now)
	if err != nil {
		return nil, err
	}
	b := map[string]any{"status": u.BillingStatus, "plan": nil, "billing_interval": nil, "seats": 0, "period_end": nil, "trial_end": nil, "cancel_at": nil, "has_card": u.HasCard, "trial_credit_cents": 0,
		// The Own hardware trial (I-1814): {days, ends_at}, ends_at null
		// until the account's first host starts it.
		"own_trial": billing.OwnTrialOf(u).JSON(),
		// Hosted trial pass (I-2111): active or most recently ended pass, or null.
		"pass": passJSON,
		// Cardless 7-day Cloud Solo trial eligibility & caps (I-2361).
		"cloud_trial": cloudTrial.JSON()}
	if sub != nil {
		b["plan"], b["billing_interval"], b["seats"], b["period_end"], b["trial_end"], b["cancel_at"] = sub.Plan, sub.Interval(), sub.Seats, sub.PeriodEnd, sub.TrialEnd, sub.CancelAt
	}
	place, err := billing.WaitlistPlace(ctx, s.d.Pool, u.ID)
	if err != nil {
		return nil, err
	}
	// What a create without guest_runtime makes, so the dashboard's New
	// project form offers only the agents such a machine has (I-1762).
	def, err := store.DefaultGuestRuntime(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	sl, err := s.slackJSON(ctx, u)
	if err != nil {
		return nil, err
	}
	push, err := s.pushJSON(ctx, u)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"new_machine_runtime": store.NormalizeRuntime(def),
		"id":                  u.ID, "handle": u.Handle, "email": u.Email, "github_login": u.GithubLogin, "tz": u.TZ, "created_at": u.CreatedAt,
		"billing":  b,
		"limits":   billing.LimitsAtWithPass(u, sub, pass, now).JSON(),
		"notify":   map[string]any{"email": u.NotifyEmail, "ntfy_url": u.NtfyURL, "gchat": gchatJSON(u), "slack": sl, "push": push, "hold_seconds": u.NotifyHoldSeconds},
		"github":   githubJSON(u),
		"waitlist": place.JSON(),
	}, nil
}

// gchatJSON is GET /me's notify.gchat: the space and the broken mark,
// never the webhook URL, whose key and token let anyone post (I-692).
func gchatJSON(u *store.User) any {
	if u.GChatURL == nil || *u.GChatURL == "" {
		return nil
	}
	var broken any
	if u.GChatBrokenAt != nil {
		broken = u.GChatBrokenAt.UTC()
	}
	return map[string]any{"space": notify.GChatSpace(*u.GChatURL), "broken_at": broken}
}

// githubJSON is GET /me's github (DECISIONS I-1340, I-1342, I-1872): the
// mode the machines use for GitHub; automatic, whether App mode gives
// each machine its own repository without asking (I-1908); login_copy,
// kept for one release for a CLI that reads only it, is whether a laptop
// may copy the gh login; and what GitHub said about the GH_TOKEN the
// account stored. Never the token, which is a secret and is only ever
// written.
func githubJSON(u *store.User) any {
	var expires any
	if u.GhTokenExpiresAt != nil {
		expires = u.GhTokenExpiresAt.UTC()
	}
	mode := u.GitHubMode
	if mode == "" {
		mode = "login"
	}
	return map[string]any{"mode": mode, "automatic": u.GitHubAutomatic, "login_copy": mode == "login", "token_expires_at": expires}
}

// setGitHubMode is PATCH /me's github mode (DECISIONS I-1872). The App
// mode needs the connectors service, which checks for a working GitHub
// connector and ends or issues grants; without it only login and none
// are taken.
func (s *Server) setGitHubMode(ctx context.Context, userID uuid.UUID, mode string) error {
	if s.d.Connectors != nil {
		if err := s.d.Connectors.SetGitHubMode(ctx, userID, mode); err != nil {
			return err
		}
		return s.pushGitHubToken(ctx, userID)
	}
	switch mode {
	case "login", "none":
		_, err := s.d.Pool.Exec(ctx, "update users set github_mode = $2 where id = $1", userID, mode)
		return err
	case "app":
		return errf("github_not_connected", "Connect GitHub first, on the Connectors page.")
	}
	return errf("invalid", "mode is login, app or none")
}

// setGitHubAutomatic is PATCH /me's github.automatic (DECISIONS I-1908);
// the connectors service ends or issues the automatic grants, and without
// it the switch is only stored.
func (s *Server) setGitHubAutomatic(ctx context.Context, userID uuid.UUID, on bool) error {
	if s.d.Connectors != nil {
		return s.d.Connectors.SetGitHubAutomatic(ctx, userID, on)
	}
	_, err := s.d.Pool.Exec(ctx, "update users set github_automatic = $2 where id = $1", userID, on)
	return err
}

// pushGitHubToken queues UpdateSecrets for each running project of the
// account that has a GH_TOKEN, its own or the account's, after the GitHub
// mode may have changed: App mode keeps that secret off the machine
// (DECISIONS I-1872).
func (s *Server) pushGitHubToken(ctx context.Context, userID uuid.UUID) error {
	rows, err := s.d.Pool.Query(ctx, `select p.id from projects p where p.user_id = $1 and p.state = 'running' and p.destroyed_at is null
		and (exists (select 1 from secrets x where x.project_id = p.id and x.name = $2)
		     or exists (select 1 from account_secrets a where a.user_id = p.user_id and a.name = $2))`, userID, secrets.GitHubTokenName)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		pid := id
		if _, err := s.enqueue(ctx, ops.NewOp{Kind: ops.KindUpdateSecrets, ProjectID: &pid, Phases: ops.PlanUpdateSecrets()}, true); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) error {
	j, err := s.userJSON(r.Context(), userFrom(r.Context()))
	if err != nil {
		return err
	}
	// A call made with an API token learns which (I-1314): its name,
	// scopes, project and end, so `repose login --status` can say so.
	if t := tokenFrom(r.Context()); t != nil {
		tj, err := s.tokenJSON(r.Context(), t)
		if err != nil {
			return err
		}
		j["token"] = tj
	}
	writeJSON(w, http.StatusOK, j)
	return nil
}

func (s *Server) patchMe(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	var body struct {
		TZ     *string `json:"tz"`
		Notify *struct {
			Email *bool `json:"email"`
			// Raw so an explicit null (clear, as interfaces/api.md says
			// and the CLI's `--ntfy none` sends) is told apart from an
			// absent key (leave alone); a *string made both nil, and
			// `--ntfy none` silently kept the old topic.
			NtfyURL json.RawMessage `json:"ntfy_url"`
			// GChatURL is a Google Chat webhook (I-692), null or "" to clear.
			GChatURL json.RawMessage `json:"gchat_url"`
			// Slack is null to remove the app (I-1800); it is added
			// with POST /me/slack/install. SlackChannel is a channel id
			// or name, or "" or "dm" (or null) for a DM.
			Slack        json.RawMessage `json:"slack"`
			SlackChannel json.RawMessage `json:"slack_channel"`
			// HoldSeconds is the presence hold (I-1282): 0 off, at most
			// an hour. Absent leaves it alone.
			HoldSeconds *int `json:"hold_seconds"`
		} `json:"notify"`
		// GitHub is the account's answer to what its machines use for
		// GitHub (I-1340, I-1342, I-1872). Absent keys are left alone.
		GitHub *struct {
			// Mode is login, app or none; app needs a working GitHub
			// connector.
			Mode *string `json:"mode"`
			// LoginCopy is the older switch: true is login, false none
			// (an account on the App stays there).
			LoginCopy *bool `json:"login_copy"`
			// Automatic is whether App mode gives each machine its own
			// repository without asking (I-1908).
			Automatic *bool `json:"automatic"`
			// TokenExpiresAt is what GitHub said about the GH_TOKEN the
			// client has just stored; null clears it. Only `repose
			// github setup` sends it, and nothing is refused by it.
			TokenExpiresAt json.RawMessage `json:"token_expires_at"`
		} `json:"github"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.TZ != nil {
		if _, err := time.LoadLocation(*body.TZ); err != nil || strings.ContainsAny(*body.TZ, "\n\r") {
			return errf("invalid", "tz is not an IANA zone name")
		}
		if _, err := s.d.Pool.Exec(r.Context(), "update users set tz = $2 where id = $1", u.ID, *body.TZ); err != nil {
			return err
		}
	}
	if body.Notify != nil {
		if len(body.Notify.NtfyURL) > 0 {
			var ntfy *string
			if err := json.Unmarshal(body.Notify.NtfyURL, &ntfy); err != nil {
				return errf("invalid", "ntfy_url must be a string or null")
			}
			v := ""
			if ntfy != nil {
				v = strings.TrimSpace(*ntfy)
			}
			if v == "" {
				if _, err := s.d.Pool.Exec(r.Context(), "update users set ntfy_url = null where id = $1", u.ID); err != nil {
					return err
				}
				if err := events.DropQueued(r.Context(), s.d.Pool, u.ID, "ntfy"); err != nil {
					return err
				}
			} else {
				pu, err := url.Parse(v)
				if err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" {
					return errf("invalid", "ntfy_url must be an http(s) URL")
				}
				if m := notify.NtfyURLProblem(pu); m != "" {
					return errf("invalid", "%s", m)
				}
				// The sender refuses every non-public address when it dials
				// (I-444); a literal one, or localhost, is refused here too,
				// so the mistake shows when the URL is saved.
				if h := strings.ToLower(strings.TrimSuffix(pu.Hostname(), ".")); h == "localhost" || strings.HasSuffix(h, ".localhost") {
					return errf("invalid", "ntfy_url must point at a public address")
				}
				if ip, err := netip.ParseAddr(pu.Hostname()); err == nil && !notify.PublicAddr(ip) {
					return errf("invalid", "ntfy_url must point at a public address")
				}
				if _, err := s.d.Pool.Exec(r.Context(), "update users set ntfy_url = $2 where id = $1", u.ID, v); err != nil {
					return err
				}
			}
		}
		if len(body.Notify.GChatURL) > 0 {
			if err := s.setGChat(r.Context(), u, body.Notify.GChatURL); err != nil {
				return err
			}
		}
		if len(body.Notify.Slack) > 0 || len(body.Notify.SlackChannel) > 0 {
			if err := s.setSlack(r.Context(), u, body.Notify.Slack, body.Notify.SlackChannel); err != nil {
				return err
			}
		}
		if body.Notify.HoldSeconds != nil {
			if *body.Notify.HoldSeconds < 0 || *body.Notify.HoldSeconds > notify.MaxHoldSeconds {
				return errf("invalid", "hold_seconds is 0 to %d", notify.MaxHoldSeconds)
			}
			if _, err := s.d.Pool.Exec(r.Context(), "update users set notify_hold_seconds = $2 where id = $1", u.ID, *body.Notify.HoldSeconds); err != nil {
				return err
			}
		}
		if body.Notify.Email != nil {
			if _, err := s.d.Pool.Exec(r.Context(), "update users set notify_email = $2 where id = $1", u.ID, *body.Notify.Email); err != nil {
				return err
			}
			if !*body.Notify.Email {
				if err := events.DropQueued(r.Context(), s.d.Pool, u.ID, "email"); err != nil {
					return err
				}
			}
		}
	}
	if body.GitHub != nil {
		// Before the mode, so entering App mode with it off issues nothing.
		if body.GitHub.Automatic != nil {
			if err := s.setGitHubAutomatic(r.Context(), u.ID, *body.GitHub.Automatic); err != nil {
				return err
			}
		}
		mode := ""
		switch {
		case body.GitHub.Mode != nil:
			mode = *body.GitHub.Mode
		case body.GitHub.LoginCopy != nil && *body.GitHub.LoginCopy:
			mode = "login"
		case body.GitHub.LoginCopy != nil && u.GitHubMode != "app":
			mode = "none"
		}
		if mode != "" {
			if err := s.setGitHubMode(r.Context(), u.ID, mode); err != nil {
				return err
			}
		}
		if len(body.GitHub.TokenExpiresAt) > 0 {
			var t *time.Time
			if err := json.Unmarshal(body.GitHub.TokenExpiresAt, &t); err != nil {
				return errf("invalid", "token_expires_at must be a time or null")
			}
			if t != nil && (t.Before(time.Now().Add(-24*time.Hour)) || t.After(time.Now().AddDate(10, 0, 0))) {
				return errf("invalid", "token_expires_at is not a plausible expiry")
			}
			if _, err := s.d.Pool.Exec(r.Context(), "update users set gh_token_expires_at = $2 where id = $1", u.ID, t); err != nil {
				return err
			}
		}
	}
	fresh, err := store.GetUser(r.Context(), s.d.Pool, u.ID)
	if err != nil {
		return err
	}
	j, err := s.userJSON(r.Context(), fresh)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, j)
	return nil
}

// setGChat saves or clears the user's Google Chat webhook. A URL is
// stored in canonical form and clears the broken mark; clearing drops
// the channel's queued rows through events.DropQueued, project events and
// user notices alike (I-691). Neither the URL nor anything quoting it reaches the answer.
func (s *Server) setGChat(ctx context.Context, u *store.User, raw json.RawMessage) error {
	var v *string
	if err := json.Unmarshal(raw, &v); err != nil {
		return errf("invalid", "gchat_url must be a string or null")
	}
	if v == nil || strings.TrimSpace(*v) == "" {
		if _, err := s.d.Pool.Exec(ctx, "update users set gchat_url = null, gchat_broken_at = null where id = $1", u.ID); err != nil {
			return err
		}
		return events.DropQueued(ctx, s.d.Pool, u.ID, events.ChannelGChat)
	}
	canonical, _, err := notify.CanonicalGChatURL(*v)
	if err != nil {
		return errf("invalid", "%s", notify.ErrGChatURL.Error())
	}
	_, err = s.d.Pool.Exec(ctx, "update users set gchat_url = $2, gchat_broken_at = null where id = $1", u.ID, canonical)
	return err
}

// deleteMe begins cancellation: any pending egress overage is sent to
// Polar and the subscription ended (revoked at once, or at the period's
// end when overage is owed, because Polar bills metered usage only on the
// order a period's end makes; DECISIONS I-604), then every live project is
// destroyed (a final snapshot kept 30 days) and the account is marked
// cancelled.
func (s *Server) deleteMe(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	ctx := r.Context()
	if _, err := billing.CloseOpenPasses(ctx, s.d.Pool, u.ID, s.now()); err != nil {
		return err
	}
	if s.d.Billing != nil {
		if err := s.d.Billing.CloseAccount(ctx, u.ID); err != nil {
			return err
		}
	}
	projects, err := store.ListUserProjects(ctx, s.d.Pool, u.ID)
	if err != nil {
		return err
	}
	var opIDs []string
	for i := range projects {
		p := &projects[i]
		pid := p.ID
		err := db.InTx(ctx, s.d.Pool, func(tx db.Tx) error {
			id, err := s.d.Engine.Enqueue(ctx, tx, ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(p)}, true)
			if err != nil {
				return err
			}
			d := destroyAuditDetail(ctx, p, id)
			d["reason"] = "account_cancel"
			if _, err := store.Audit(ctx, tx, "user:"+u.ID.String(), "project_destroy", pid.String(), d); err != nil {
				return err
			}
			opIDs = append(opIDs, id.String())
			return nil
		})
		if err != nil {
			return err
		}
	}
	if _, err := s.d.Pool.Exec(ctx, "update users set cancelled_at = coalesce(cancelled_at, now()) where id = $1", u.ID); err != nil {
		return err
	}
	if _, err := s.d.CA.RevokeAll(ctx, u.ID, "user:"+u.ID.String()); err != nil {
		return err
	}
	if _, err := store.Audit(ctx, s.d.Pool, "user:"+u.ID.String(), "account_cancel", u.ID.String(), map[string]any{"projects": len(projects)}); err != nil {
		return err
	}
	s.d.Engine.Kick()
	obs.Logger(ctx, s.d.Log).Info("account cancellation started", "event", "account_cancel", "projects", len(projects))
	writeJSON(w, http.StatusAccepted, map[string]any{"cancelled_at": time.Now().UTC(), "op_ids": opIDs, "retention_days": 30})
	return nil
}

func (s *Server) notifyTest(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	res := s.d.Outbox.Test(r.Context(), u)
	writeJSON(w, http.StatusOK, res)
	return nil
}

// now is the gate's clock, so /me's limits and the gate answer one figure
// (cr-free P3-7).
func (s *Server) now() time.Time {
	if s.d.Gate != nil && s.d.Gate.Now != nil {
		return s.d.Gate.Now()
	}
	return time.Now()
}
