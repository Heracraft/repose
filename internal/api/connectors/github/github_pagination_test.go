package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestUserReposPaginatesBeyond500AndParsesMetadata(t *testing.T) {
	const totalRepos = 620
	var pagesSeen []int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/user/installations/100/repositories" {
			http.NotFound(w, r)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		pagesSeen = append(pagesSeen, page)
		start := (page - 1) * perPage
		if start > totalRepos {
			start = totalRepos
		}
		end := min(start+perPage, totalRepos)

		items := make([]map[string]any, 0, end-start)
		for i := start; i < end; i++ {
			items = append(items, map[string]any{
				"id":             int64(10000 + i),
				"full_name":      fmt.Sprintf("acme/repo-%04d", i),
				"private":        i%2 == 0,
				"default_branch": "main",
				"pushed_at":      fmt.Sprintf("2026-12-%02dT10:00:00Z", (i%28)+1),
				"size":           int64(128 + i),
				"permissions":    map[string]any{"push": i%3 != 0},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count":  totalRepos,
			"repositories": items,
		})
	}))
	defer srv.Close()

	app := &App{API: srv.URL, Web: srv.URL, HC: srv.Client()}
	repos, err := app.UserRepos(context.Background(), "ghu_tok", "100")
	if err != nil {
		t.Fatalf("UserRepos: %v", err)
	}
	if len(repos) != totalRepos {
		t.Fatalf("got %d repos, want %d (must not truncate at 500)", len(repos), totalRepos)
	}
	if len(pagesSeen) != 7 {
		t.Fatalf("fetched %d pages (%v), want 7", len(pagesSeen), pagesSeen)
	}
	if !repos[0].Private || repos[1].Private {
		t.Fatalf("private metadata not parsed: repo[0]=%+v repo[1]=%+v", repos[0], repos[1])
	}
	if repos[0].DefaultBranch != "main" || repos[0].PushedAt == "" {
		t.Fatalf("default_branch/pushed_at not parsed: %+v", repos[0])
	}
}

func TestAllUserReposPaginatesMultiOrg(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		switch r.URL.Path {
		case "/user/installations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 3,
				"installations": []map[string]any{
					{"id": 100, "account": map[string]any{"login": "alice", "type": "User"}},
					{"id": 200, "account": map[string]any{"login": "acme-org", "type": "Organization"}},
					{"id": 300, "account": map[string]any{"login": "paused-org", "type": "Organization"}, "suspended_at": "2026-12-01T00:00:00Z"},
				},
			})
		case "/user/installations/100/repositories":
			const n = 125
			lo, hi := min((page-1)*perPage, n), min(page*perPage, n)
			items := make([]map[string]any, 0, hi-lo)
			for i := lo; i < hi; i++ {
				items = append(items, map[string]any{
					"id":          int64(1000 + i),
					"full_name":   fmt.Sprintf("alice/app-%03d", i),
					"private":     true,
					"permissions": map[string]any{"push": true},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": n, "repositories": items})
		case "/user/installations/200/repositories":
			const n = 115
			lo, hi := min((page-1)*perPage, n), min(page*perPage, n)
			items := make([]map[string]any, 0, hi-lo)
			for i := lo; i < hi; i++ {
				items = append(items, map[string]any{
					"id":          int64(2000 + i),
					"full_name":   fmt.Sprintf("acme-org/svc-%03d", i),
					"private":     false,
					"permissions": map[string]any{"push": true},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": n, "repositories": items})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app := &App{API: srv.URL, Web: srv.URL, HC: srv.Client()}
	repos, installs, err := app.AllUserRepos(context.Background(), "ghu_tok")
	if err != nil {
		t.Fatalf("AllUserRepos: %v", err)
	}
	if len(installs) != 2 {
		t.Fatalf("got %d active installations, want 2", len(installs))
	}
	if len(repos) != 240 {
		t.Fatalf("got %d repos across 2 orgs, want 240", len(repos))
	}
	personalCount, orgCount := 0, 0
	for _, r := range repos {
		switch r.Target {
		case "alice":
			personalCount++
		case "acme-org":
			orgCount++
		default:
			t.Fatalf("unexpected target %q on %+v", r.Target, r)
		}
	}
	if personalCount != 125 || orgCount != 115 {
		t.Fatalf("personal=%d org=%d, want 125 and 115", personalCount, orgCount)
	}
}

func TestAllUserReposGlobalCapAcrossInstallations(t *testing.T) {
	const installCount = 60
	var repoFetches int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user/installations" {
			installs := make([]map[string]any, 0, installCount)
			for i := 1; i <= installCount; i++ {
				installs = append(installs, map[string]any{
					"id":      i,
					"account": map[string]any{"login": fmt.Sprintf("org-%02d", i), "type": "Organization"},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": installCount, "installations": installs})
			return
		}
		repoFetches++
		var instID int
		_, _ = fmt.Sscanf(r.URL.Path, "/user/installations/%d/repositories", &instID)
		items := make([]map[string]any, 0, 100)
		for i := 0; i < 100; i++ {
			items = append(items, map[string]any{
				"id":          int64(instID*1000 + i),
				"full_name":   fmt.Sprintf("org-%02d/repo-%03d", instID, i),
				"permissions": map[string]any{"push": true},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 100, "repositories": items})
	}))
	defer srv.Close()

	app := &App{API: srv.URL, Web: srv.URL, HC: srv.Client()}
	repos, installs, err := app.AllUserRepos(context.Background(), "ghu_tok")
	if err != nil {
		t.Fatalf("AllUserRepos: %v", err)
	}
	if len(repos) != MaxRepositoryIDs {
		t.Fatalf("got %d repos, want global cap %d", len(repos), MaxRepositoryIDs)
	}
	if len(installs) != installCount {
		t.Fatalf("got %d active installs, want %d", len(installs), installCount)
	}
	if repoFetches != 50 {
		t.Fatalf("fetched %d installation repo lists, want 50 (stop once global cap reached)", repoFetches)
	}
}
