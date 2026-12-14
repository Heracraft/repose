package connectors_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/connectors/github"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
)

func TestListGitHubReposPaginationSearchAndRefresh(t *testing.T) {
	e := newDEnv(t)

	// Before connecting GitHub, ListGitHubRepos returns connected=false cleanly.
	empty, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{})
	if err != nil {
		t.Fatalf("ListGitHubRepos unconnected: %v", err)
	}
	if empty.Connected || len(empty.Repositories) != 0 || empty.Total != 0 {
		t.Fatalf("unconnected = %+v, want connected=false empty", empty)
	}

	// Connect an installation with 125 repositories (>100 so GitHub pagination runs).
	repoNames := make([]string, 0, 125)
	for i := 0; i < 125; i++ {
		repoNames = append(repoNames, fmt.Sprintf("acme/repo-%03d", i))
	}
	e.connectGitHub(91, "acme", repoNames, nil)

	p1, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Page: 1, PerPage: 50})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !p1.Connected || p1.Total != 125 || len(p1.Repositories) != 50 || !p1.HasMore {
		t.Fatalf("page 1 = connected=%v total=%d len=%d hasMore=%v", p1.Connected, p1.Total, len(p1.Repositories), p1.HasMore)
	}
	if p1.Repositories[0].Owner != "acme" || p1.Repositories[0].Repo == "" {
		t.Fatalf("unexpected repo item: %+v", p1.Repositories[0])
	}

	p3, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Page: 3, PerPage: 50})
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if len(p3.Repositories) != 25 || p3.HasMore {
		t.Fatalf("page 3 = len=%d hasMore=%v, want 25 false", len(p3.Repositories), p3.HasMore)
	}

	// Overflowing page parameter must not panic and must return an empty page.
	overflow, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Page: math.MaxInt / 10, PerPage: 50})
	if err != nil {
		t.Fatalf("overflow page: %v", err)
	}
	if len(overflow.Repositories) != 0 || overflow.HasMore || overflow.Total != 125 {
		t.Fatalf("overflow = %+v", overflow)
	}

	// Search filters case-insensitively and ranks exact/prefix matches first.
	searched, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Query: "REPO-042", Page: 1, PerPage: 50})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if searched.Total != 1 || searched.Repositories[0].Name != "acme/repo-042" {
		t.Fatalf("search = %+v", searched.Repositories)
	}

	// Simulate creating a brand-new repository on GitHub AFTER setup.
	updatedRepos := append([]string{"acme/brand-new-app"}, repoNames...)
	e.gh.AddInstallation(fakegh.Installation{
		ID:           91,
		Account:      "acme",
		Org:          true,
		Admins:       []string{"owner"},
		Repositories: updatedRepos,
		Permissions:  ghAllPerms,
		Users:        []string{"owner"},
	})

	// Cached list does not show it yet without refresh=1.
	stale, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Query: "brand-new-app"})
	if err != nil {
		t.Fatalf("stale lookup: %v", err)
	}
	if stale.Total != 0 {
		t.Fatalf("expected 0 before refresh, got %d", stale.Total)
	}

	// refresh=1 fetches live from GitHub, persists to Postgres, and returns the brand-new repo.
	fresh, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Query: "brand-new-app", Refresh: true})
	if err != nil {
		t.Fatalf("refresh lookup: %v", err)
	}
	if !fresh.Refreshed || fresh.Total != 1 || fresh.Repositories[0].Name != "acme/brand-new-app" {
		t.Fatalf("after refresh = refreshed=%v total=%d repos=%+v", fresh.Refreshed, fresh.Total, fresh.Repositories)
	}

	// Subsequent non-refresh reads see the persisted repository too.
	persisted, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Query: "brand-new-app"})
	if err != nil {
		t.Fatalf("persisted lookup: %v", err)
	}
	if persisted.Total != 1 || persisted.Repositories[0].Name != "acme/brand-new-app" {
		t.Fatalf("persisted = %+v", persisted.Repositories)
	}

	// Broken connector reports connected=true, broken=true, empty list.
	e.exec(`update connectors set status = 'broken', status_reason = 'signin_needed' where name = 'gh-acme'`)
	broken, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{})
	if err != nil {
		t.Fatalf("broken lookup: %v", err)
	}
	if !broken.Connected || !broken.Broken || len(broken.Repositories) != 0 {
		t.Fatalf("broken = %+v, want connected=true broken=true empty", broken)
	}
}

type multiInterceptGH struct {
	connectors.GitHubApp
	allFn func(ctx context.Context, access string) ([]github.Repo, []github.Installation, error)
}

func (m *multiInterceptGH) AllUserRepos(ctx context.Context, access string) ([]github.Repo, []github.Installation, error) {
	return m.allFn(ctx, access)
}

func TestListGitHubReposCoalescingAndCooldown(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(92, "acme", []string{"acme/one"}, nil)

	var clockMu sync.Mutex
	now := time.Now().UTC()
	e.svc.Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	e.svc.GitHubRefreshCooldown = 15 * time.Second

	var calls atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	e.svc.GitHub = &multiInterceptGH{
		GitHubApp: e.svc.GitHub,
		allFn: func(ctx context.Context, access string) ([]github.Repo, []github.Installation, error) {
			n := calls.Add(1)
			if n == 1 {
				started <- struct{}{}
				<-gate
			}
			return []github.Repo{
				{ID: 1, Name: "acme/one", Push: true, Target: "acme"},
				{ID: 2, Name: "acme/two", Push: true, Target: "acme"},
			}, []github.Installation{{ID: "92", Account: "acme", Org: true}}, nil
		},
	}

	const workers = 5
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	refreshedCount := atomic.Int32{}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Refresh: true})
			if err != nil {
				errs <- err
				return
			}
			if res.Refreshed {
				refreshedCount.Add(1)
			}
		}()
	}

	<-started
	time.Sleep(40 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent refresh error: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent refresh calls = %d, want 1 (coalesced)", got)
	}
	if got := refreshedCount.Load(); got != workers {
		t.Fatalf("refreshed callers = %d, want %d", got, workers)
	}

	// Second refresh inside cooldown returns cached repos without hitting GitHub.
	inside, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Refresh: true})
	if err != nil {
		t.Fatalf("cooldown refresh: %v", err)
	}
	if inside.Refreshed || inside.RefreshError != "" || inside.Total != 2 {
		t.Fatalf("inside cooldown = refreshed=%v err=%q total=%d", inside.Refreshed, inside.RefreshError, inside.Total)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls inside cooldown = %d, want 1", got)
	}

	// Advance clock past cooldown: refresh hits GitHub again.
	clockMu.Lock()
	now = now.Add(16 * time.Second)
	clockMu.Unlock()

	after, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Refresh: true})
	if err != nil {
		t.Fatalf("after cooldown refresh: %v", err)
	}
	if !after.Refreshed || calls.Load() != 2 {
		t.Fatalf("after cooldown = refreshed=%v calls=%d, want true and 2", after.Refreshed, calls.Load())
	}
}

func TestListGitHubReposMultiOrgErrorPreservesCacheAndInputs(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(93, "acme", []string{"acme/alpha"}, nil)
	e.svc.GitHubRefreshCooldown = -1

	// Seed two orgs + an extra inputs key to ensure atomic jsonb update never clobbers it.
	e.exec(`update connectors
		set github_repos = '[{"id":1,"name":"acme/alpha","push":true,"target":"acme"},{"id":2,"name":"beta/zeta","push":true,"target":"beta"}]'::jsonb,
		    inputs = coalesce(inputs, '{}'::jsonb) || '{"custom_key":"keep-me"}'::jsonb
		where name = 'gh-acme'`)

	// Simulate multi-org failure (HTTP 500): must NOT fall back to single installation and wipe beta/zeta.
	e.svc.GitHub = &multiInterceptGH{
		GitHubApp: e.svc.GitHub,
		allFn: func(ctx context.Context, access string) ([]github.Repo, []github.Installation, error) {
			return nil, nil, &github.Error{Status: http.StatusInternalServerError, Op: "user repositories"}
		},
	}

	failed, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Refresh: true})
	if err != nil {
		t.Fatalf("failed refresh: %v", err)
	}
	if failed.Refreshed || failed.RefreshError == "" || failed.Total != 2 {
		t.Fatalf("failed refresh = refreshed=%v err=%q total=%d, want cached 2 repos preserved", failed.Refreshed, failed.RefreshError, failed.Total)
	}

	// Simulate successful refresh returning nil repos + multiple accounts: stores JSON [] (not null) and keeps custom_key.
	e.svc.GitHub = &multiInterceptGH{
		GitHubApp: e.svc.GitHub,
		allFn: func(ctx context.Context, access string) ([]github.Repo, []github.Installation, error) {
			return nil, []github.Installation{
				{ID: "93", Account: "acme", Org: true},
				{ID: "94", Account: "beta", Org: true},
			}, nil
		},
	}

	cleared, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Refresh: true})
	if err != nil {
		t.Fatalf("empty refresh: %v", err)
	}
	if !cleared.Refreshed || cleared.Total != 0 {
		t.Fatalf("empty refresh = refreshed=%v total=%d, want true and 0", cleared.Refreshed, cleared.Total)
	}

	var rawRepos, customKey, accounts string
	if err := e.pool.QueryRow(e.ctx, `select github_repos::text, coalesce(inputs->>'custom_key', ''), coalesce(inputs->>'accounts', '') from connectors where name = 'gh-acme'`).Scan(&rawRepos, &customKey, &accounts); err != nil {
		t.Fatalf("query connector: %v", err)
	}
	if rawRepos != "[]" {
		t.Fatalf("github_repos jsonb = %q, want []", rawRepos)
	}
	if customKey != "keep-me" {
		t.Fatalf("inputs.custom_key = %q, want keep-me (must not be clobbered)", customKey)
	}
	if accounts != "acme, beta" {
		t.Fatalf("inputs.accounts = %q, want acme, beta", accounts)
	}
}

func TestViewRepositoriesCappedAt500(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(95, "acme", []string{"acme/init"}, nil)

	many := make([]github.Repo, 0, 600)
	for i := 0; i < 600; i++ {
		many = append(many, github.Repo{
			ID:     int64(1000 + i),
			Name:   fmt.Sprintf("acme/r-%04d", i),
			Push:   true,
			Target: "acme",
		})
	}
	b, _ := json.Marshal(many)
	e.exec(`update connectors set github_repos = $1::jsonb where name = 'gh-acme'`, string(b))

	v, err := e.svc.Get(e.ctx, e.user, "gh-acme")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(v.Repositories) != 500 {
		t.Fatalf("View.Repositories len = %d, want 500 cap", len(v.Repositories))
	}

	page, err := e.svc.ListGitHubRepos(e.ctx, e.user, connectors.GitHubReposQuery{Page: 1, PerPage: 50})
	if err != nil {
		t.Fatalf("ListGitHubRepos: %v", err)
	}
	if page.Total != 600 {
		t.Fatalf("ListGitHubRepos total = %d, want 600", page.Total)
	}
}
