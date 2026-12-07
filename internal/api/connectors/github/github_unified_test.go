package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllUserReposAndConnectMultiOrg(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "ghu_user_1",
				"expires_in":    28800,
				"refresh_token": "ghr_ref_1",
			})
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "Heracraft"})
		case "/user/installations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"installations": []map[string]any{
					{"id": 100, "account": map[string]any{"login": "Heracraft", "type": "User"}},
					{"id": 200, "account": map[string]any{"login": "teKsafari", "type": "Organization"}},
					{"id": 300, "account": map[string]any{"login": "SuspendedOrg", "type": "Organization"}, "suspended_at": "2026-12-01T00:00:00Z"},
				},
			})
		case "/user/installations/100/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"repositories": []map[string]any{
					{"id": 1, "full_name": "Heracraft/repose-internal", "permissions": map[string]any{"push": true}},
				},
			})
		case "/user/installations/200/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"repositories": []map[string]any{
					{"id": 2, "full_name": "teKsafari/izma", "permissions": map[string]any{"push": true}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app := &App{
		ClientID:     "cid",
		ClientSecret: "csec",
		API:          srv.URL,
		Web:          srv.URL,
		HC:           srv.Client(),
	}

	auth, err := app.Connect(context.Background(), "code-1", &Installation{ID: "100", Account: "Heracraft"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if auth.Login != "Heracraft" {
		t.Fatalf("Login = %q", auth.Login)
	}
	if len(auth.Repos) != 2 {
		t.Fatalf("expected 2 repos across personal+org (skipping suspended), got %+v", auth.Repos)
	}
	if auth.Repos[0].Target != "Heracraft" || auth.Repos[1].Target != "teKsafari" {
		t.Fatalf("unexpected repo targets: %+v", auth.Repos)
	}
	if len(auth.Accounts) != 2 || auth.Accounts[0] != "Heracraft" || auth.Accounts[1] != "teKsafari" {
		t.Fatalf("unexpected accounts: %+v", auth.Accounts)
	}
}
