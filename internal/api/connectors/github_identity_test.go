package connectors_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
)

// profiledApp is repose's GitHub App with the profile GitHub would answer
// GET /user with; the shared fake GitHub answers a login only.
type profiledApp struct {
	*github.App
	prof  *github.Profile
	err   error
	calls int
}

func (p *profiledApp) Profile(context.Context, string) (*github.Profile, error) {
	p.calls++
	return p.prof, p.err
}

// identityEnv is an account that signed up with email: no GitHub identity,
// no plan, connectors on.
func identityEnv(t *testing.T, prof *github.Profile, perr error) (*dEnv, *profiledApp) {
	t.Helper()
	e := newDEnv(t)
	e.exec("update users set billing_status = 'none', has_card = false where id = $1", e.user)
	app := &profiledApp{App: e.svc.GitHub.(*github.App), prof: prof, err: perr}
	e.svc.GitHub = app
	return e, app
}

func (e *dEnv) cloudTrial() (*store.User, billing.CloudTrialStatus) {
	e.t.Helper()
	u, err := store.GetUser(e.ctx, e.pool, e.user)
	if err != nil {
		e.t.Fatal(err)
	}
	st, err := billing.EvaluateCloudTrial(e.ctx, e.pool, u, billing.Config{Enforce: true}, nil, e.now())
	if err != nil {
		e.t.Fatal(err)
	}
	return u, st
}

// An email sign-up connects GitHub with a person's account older than 90
// days that has a public repository: the identity is kept and the cardless
// cloud trial opens.
func TestGitHubConnectBindsIdentityForCloudTrial(t *testing.T) {
	created := time.Now().UTC().AddDate(0, 0, -400).Truncate(time.Second)
	e, _ := identityEnv(t, &github.Profile{ID: 4711, Login: "owner", Type: "User", CreatedAt: created, PublicRepos: 2, PublicGists: 3}, nil)
	if u, st := e.cloudTrial(); u.GithubUserID != nil || st.Eligible || st.Reason != billing.CloudTrialReasonNoGitHub {
		t.Fatalf("before connecting: github_user_id %v, cloud trial %+v, want no_github", u.GithubUserID, st)
	}
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	u, st := e.cloudTrial()
	if u.GithubUserID == nil || *u.GithubUserID != 4711 {
		t.Fatalf("github_user_id = %v, want 4711", u.GithubUserID)
	}
	if u.GithubLogin == nil || *u.GithubLogin != "owner" {
		t.Errorf("github_login = %v, want owner", u.GithubLogin)
	}
	if u.GithubCreatedAt == nil || !u.GithubCreatedAt.Equal(created) {
		t.Errorf("github_created_at = %v, want %v", u.GithubCreatedAt, created)
	}
	if u.GithubPublicRepos == nil || *u.GithubPublicRepos != 2 || u.GithubPublicActivity == nil || *u.GithubPublicActivity != 5 {
		t.Errorf("public repos %v, activity %v, want 2 and 5 (repos + gists)", u.GithubPublicRepos, u.GithubPublicActivity)
	}
	if u.GithubCheckedAt == nil || !u.GithubCheckedAt.Equal(e.now()) {
		t.Errorf("github_checked_at = %v, want %v", u.GithubCheckedAt, e.now())
	}
	if !st.Eligible || st.Reason != billing.CloudTrialReasonEligible {
		t.Fatalf("cloud trial after connecting = %+v, want eligible", st)
	}
	var audits int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from audit_log where action = 'github_identity_bind' and actor = $1", "user:"+e.user.String()).Scan(&audits); err != nil || audits != 1 {
		t.Errorf("github_identity_bind audit rows = %d (%v), want 1", audits, err)
	}
}

// A young account or one with nothing public is kept, and the trial says
// which check it failed.
func TestGitHubConnectBindsIdentityThatFailsTheChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prof   github.Profile
		reason string
	}{
		{"too new", github.Profile{ID: 9, Login: "owner", Type: "User", CreatedAt: time.Now().UTC().AddDate(0, 0, -10), PublicRepos: 4}, billing.CloudTrialReasonGitHubTooNew},
		{"no activity", github.Profile{ID: 9, Login: "owner", Type: "User", CreatedAt: time.Now().UTC().AddDate(-2, 0, 0)}, billing.CloudTrialReasonGitHubNoActivity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := identityEnv(t, &tc.prof, nil)
			e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
			if u, st := e.cloudTrial(); u.GithubUserID == nil || *u.GithubUserID != 9 || st.Eligible || st.Reason != tc.reason {
				t.Fatalf("github_user_id %v, cloud trial %+v, want 9 and %s", u.GithubUserID, st, tc.reason)
			}
		})
	}
}

// An identity already bound is never replaced, whoever connects, and an
// organisation's or a bot's profile is never credited as a person.
func TestGitHubConnectNeverReplacesOrCreditsAnOrg(t *testing.T) {
	old := time.Now().UTC().AddDate(-3, 0, 0).Truncate(time.Second)

	t.Run("already bound", func(t *testing.T) {
		e, app := identityEnv(t, &github.Profile{ID: 4711, Login: "other", Type: "User", CreatedAt: old, PublicRepos: 9}, nil)
		bound := old.AddDate(0, 0, 30)
		e.exec("update users set github_user_id = 1001, github_login = 'first', github_created_at = $2, github_public_repos = 1, github_public_activity = 1, github_checked_at = $2 where id = $1", e.user, bound)
		// An organisation's installation, connected by a different GitHub account.
		e.connectGitHub(77, "acme", []string{"acme/app"}, nil)
		u, _ := e.cloudTrial()
		if u.GithubUserID == nil || *u.GithubUserID != 1001 || u.GithubLogin == nil || *u.GithubLogin != "first" {
			t.Fatalf("identity became %v/%v, want 1001/first kept", u.GithubUserID, u.GithubLogin)
		}
		if !u.GithubCreatedAt.Equal(bound) || *u.GithubPublicRepos != 1 || !u.GithubCheckedAt.Equal(bound) {
			t.Errorf("eligibility fields changed: created %v repos %v checked %v", u.GithubCreatedAt, *u.GithubPublicRepos, u.GithubCheckedAt)
		}
		if app.calls != 0 {
			t.Errorf("GitHub's profile was read %d times for a bound account, want 0", app.calls)
		}
	})

	for _, typ := range []string{"Organization", "Bot", ""} {
		t.Run("profile type "+typ, func(t *testing.T) {
			e, _ := identityEnv(t, &github.Profile{ID: 5500, Login: "acme", Type: typ, CreatedAt: old, PublicRepos: 40}, nil)
			e.connectGitHub(77, "acme", []string{"acme/app"}, nil)
			if u, st := e.cloudTrial(); u.GithubUserID != nil || u.GithubLogin != nil || st.Reason != billing.CloudTrialReasonNoGitHub {
				t.Fatalf("github_user_id %v, login %v, cloud trial %+v, want none and no_github", u.GithubUserID, u.GithubLogin, st)
			}
		})
	}

	// An organisation's installation credits the person who connected it.
	t.Run("org installation credits the person", func(t *testing.T) {
		e, _ := identityEnv(t, &github.Profile{ID: 4711, Login: "owner", Type: "User", CreatedAt: old, PublicRepos: 1}, nil)
		e.connectGitHub(77, "acme", []string{"acme/app"}, nil)
		if u, st := e.cloudTrial(); u.GithubUserID == nil || *u.GithubUserID != 4711 || *u.GithubLogin != "owner" || !st.Eligible {
			t.Fatalf("github_user_id %v, cloud trial %+v, want 4711 and eligible", u.GithubUserID, st)
		}
	})
}

// A GitHub account that claimed a trial once cannot claim another through a
// second repose account that connects it.
func TestGitHubConnectCannotClaimTheTrialTwice(t *testing.T) {
	old := time.Now().UTC().AddDate(-3, 0, 0)
	e, _ := identityEnv(t, &github.Profile{ID: 4711, Login: "owner", Type: "User", CreatedAt: old, PublicRepos: 3}, nil)
	first := store.NewID()
	e.exec("insert into users (id, handle, email, github_login, github_user_id, billing_status, project_limit) values ($1, 'first', 'first@example.com', 'owner', 4711, 'none', 100)", first)
	e.exec("insert into cloud_trial_claims (github_user_id, user_id, claimed_at) values (4711, $1, now())", first)

	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	u, st := e.cloudTrial()
	if u.GithubUserID == nil || *u.GithubUserID != 4711 {
		t.Fatalf("github_user_id = %v, want 4711", u.GithubUserID)
	}
	if st.Eligible || st.Reason != billing.CloudTrialReasonAlreadyUsed {
		t.Fatalf("cloud trial = %+v, want already_used", st)
	}
	if _, _, err := billing.ActivateCloudTrial(e.ctx, e.pool, nil, billing.Config{Enforce: true}, u, e.now()); !errors.Is(err, billing.ErrCloudTrialAlreadyUsed) {
		t.Fatalf("activating = %v, want ErrCloudTrialAlreadyUsed", err)
	}
}

// GitHub not answering the profile read leaves the connect standing and
// the account as it was.
func TestGitHubConnectSurvivesAProfileFailure(t *testing.T) {
	e, app := identityEnv(t, nil, errors.New("github: 502"))
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if app.calls != 1 {
		t.Fatalf("profile reads = %d, want 1", app.calls)
	}
	var n int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from connectors where user_id = $1 and kind = 'github' and status = 'ok'", e.user).Scan(&n); err != nil || n != 1 {
		t.Fatalf("working GitHub connectors = %d (%v), want 1", n, err)
	}
	if u, st := e.cloudTrial(); u.GithubUserID != nil || st.Reason != billing.CloudTrialReasonNoGitHub {
		t.Fatalf("github_user_id %v, cloud trial %+v, want none and no_github", u.GithubUserID, st)
	}
}

// Re-saving an existing installation on GitHub (setup_action=update, no OAuth
// code) still binds a missing GitHub identity using the connector's stored
// user token.
func TestGitHubUpdateWithoutCodeBindsIdentity(t *testing.T) {
	old := time.Now().UTC().AddDate(-2, 0, 0).Truncate(time.Second)
	e, app := identityEnv(t, nil, errors.New("temporary 502"))
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if u, _ := e.cloudTrial(); u.GithubUserID != nil {
		t.Fatalf("expected unbound after initial profile failure, got %v", u.GithubUserID)
	}
	// GitHub recovers and user clicks Configure -> Save (setup_action=update, empty code).
	app.err = nil
	app.prof = &github.Profile{ID: 4711, Login: "owner", Type: "User", CreatedAt: old, PublicRepos: 3}
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242"}); err != nil {
		t.Fatalf("GitHubSetup(update) = %v", err)
	}
	u, st := e.cloudTrial()
	if u.GithubUserID == nil || *u.GithubUserID != 4711 || !st.Eligible {
		t.Fatalf("after update: github_user_id %v, cloud trial %+v, want 4711 and eligible", u.GithubUserID, st)
	}
}

// An email sign-up who linked a private-only GitHub account can refresh their
// public activity via the connector token once they add a public repo, while a
// different GitHub user ID can never overwrite the bound identity.
func TestGitHubRefreshUnblocksPrivateRepoUserWithoutSwappingID(t *testing.T) {
	old := time.Now().UTC().AddDate(-2, 0, 0).Truncate(time.Second)
	e, app := identityEnv(t, &github.Profile{ID: 4711, Login: "owner", Type: "User", CreatedAt: old, PublicRepos: 0}, nil)
	e.connectGitHub(4242, "owner", []string{"owner/private"}, nil)
	if _, st := e.cloudTrial(); st.Eligible || st.Reason != billing.CloudTrialReasonGitHubNoActivity {
		t.Fatalf("before public repo: cloud trial = %+v, want github_no_activity", st)
	}

	// A different GitHub user ID must never overwrite the bound identity.
	app.prof = &github.Profile{ID: 9999, Login: "other", Type: "User", CreatedAt: old, PublicRepos: 20}
	if e.svc.RefreshUserGitHubProfile(e.ctx, e.user) {
		t.Fatal("RefreshUserGitHubProfile returned true for a different github_user_id")
	}
	if u, st := e.cloudTrial(); u.GithubUserID == nil || *u.GithubUserID != 4711 || st.Reason != billing.CloudTrialReasonGitHubNoActivity {
		t.Fatalf("different id mutated user: id=%v trial=%+v", u.GithubUserID, st)
	}

	// Same GitHub user creates a public repo: refresh unblocks eligibility.
	app.prof = &github.Profile{ID: 4711, Login: "owner", Type: "User", CreatedAt: old, PublicRepos: 1}
	if !e.svc.RefreshUserGitHubProfile(e.ctx, e.user) {
		t.Fatal("RefreshUserGitHubProfile returned false for matching github_user_id")
	}
	if u, st := e.cloudTrial(); u.GithubUserID == nil || *u.GithubUserID != 4711 || !st.Eligible || *u.GithubPublicActivity != 1 {
		t.Fatalf("after public repo refresh: id=%v act=%v trial=%+v, want 4711, 1, eligible", u.GithubUserID, u.GithubPublicActivity, st)
	}
}

func TestGitHubAuthorizeURL(t *testing.T) {
	e, _ := identityEnv(t, nil, nil)
	u, err := e.svc.GitHubAuthorizeURL(e.ctx, e.user, "st-123")
	if err != nil {
		t.Fatalf("GitHubAuthorizeURL = %v", err)
	}
	if !strings.Contains(u, "/login/oauth/authorize?") || !strings.Contains(u, "state=st-123") {
		t.Fatalf("GitHubAuthorizeURL = %q, want /login/oauth/authorize with state", u)
	}
}
