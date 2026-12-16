package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestWorkspaceStateSync covers DECISIONS I-2349 end-to-end against real
// Postgres: empty rev 0 read + ETag 304, canonical bootstrap write, idempotent
// no-op save, optimistic concurrency 409 carrying latest server state in
// error.detail, normalization/bounds, cross-user isolation, and API-token
// refusal.
func TestWorkspaceStateSync(t *testing.T) {
	e := newEnv(t)
	tokA := e.signIn(t, "sub-ws-a", "wsa")
	tokB := e.signIn(t, "sub-ws-b", "wsb")

	// 1. Fresh account returns revision 0, state null, and ETag "ws-rev-0".
	req, err := http.NewRequest(http.MethodGet, e.api.URL+"/v1/me/workspace-state", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokA)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET initial status=%d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("ETag"); got != `"ws-rev-0"` {
		t.Fatalf("initial ETag=%q, want %q", got, `"ws-rev-0"`)
	}
	var env0 map[string]any
	if err := json.NewDecoder(res.Body).Decode(&env0); err != nil {
		t.Fatal(err)
	}
	if env0["revision"] != float64(0) || env0["state"] != nil || env0["updated_at"] != nil {
		t.Fatalf("unexpected initial envelope: %+v", env0)
	}
	userA, _ := env0["user_id"].(string)
	if userA == "" {
		t.Fatalf("expected non-empty user_id in envelope: %+v", env0)
	}

	// 2. Conditional GET with matching ETag returns 304 Not Modified.
	req304, err := http.NewRequest(http.MethodGet, e.api.URL+"/v1/me/workspace-state", nil)
	if err != nil {
		t.Fatal(err)
	}
	req304.Header.Set("Authorization", "Bearer "+tokA)
	req304.Header.Set("If-None-Match", `"ws-rev-0"`)
	res304, err := http.DefaultClient.Do(req304)
	if err != nil {
		t.Fatal(err)
	}
	_ = res304.Body.Close()
	if res304.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional GET status=%d, want 304", res304.StatusCode)
	}

	// 3. Bootstrap save from canonical browser (base_revision 0 -> revision 1),
	// verifying deduplication across groups, font clamping, and unseen pruning.
	state1 := map[string]any{
		"version":            1,
		"rail_group_mode":    "groups",
		"sort_mode":          "created_at",
		"show_working_shelf": true,
		"groups": []map[string]any{
			{
				"id":          "grp-1",
				"name":        "  Core   Frontend  ",
				"pinned":      true,
				"collapsed":   false,
				"thread_keys": []string{"m1:t1", "m1:t2", "bad-no-colon"},
				"created_at":  "2026-12-15T20:00:00Z",
				"updated_at":  "2026-12-15T20:05:00Z",
			},
			{
				"id":          "grp-2",
				"name":        "Backend",
				"pinned":      false,
				"collapsed":   true,
				"thread_keys": []string{"m1:t2", "m2:t3"},
				"created_at":  "2026-12-15T20:01:00Z",
				"updated_at":  "2026-12-15T20:02:00Z",
			},
		},
		"collapsed_machines": map[string]bool{
			"m1": true,
			"m2": false,
		},
		"visited_at": map[string]int64{
			"m1:t1": 2000,
			"m2:t3": 500,
		},
		"completed_unseen_at": map[string]int64{
			"m1:t1": 1500, // superseded by visited_at 2000 -> pruned
			"m2:t3": 1000, // still unseen (> 500) -> kept
		},
		"always_expand_thinking": true,
		"chat_font_size":         99, // clamped to 22
		"default_model": map[string]any{
			"global": map[string]any{"agent": "claude", "model": "claude-sonnet-4-6", "effort": "high"},
			"by_machine": map[string]any{
				"m1": map[string]any{"agent": "codex", "model": "gpt-5.3-codex", "effort": "medium"},
			},
		},
	}
	r := e.do(t, tokA, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 0,
		"state":         state1,
	})
	if r.status != http.StatusOK {
		t.Fatalf("PUT bootstrap status=%d body=%s", r.status, r.raw)
	}
	if r.body["revision"] != float64(1) {
		t.Fatalf("expected revision 1, got %v", r.body["revision"])
	}
	savedState, ok := r.body["state"].(map[string]any)
	if !ok {
		t.Fatalf("expected state object, got %T", r.body["state"])
	}
	if savedState["chat_font_size"] != float64(22) {
		t.Fatalf("expected clamped chat_font_size 22, got %v", savedState["chat_font_size"])
	}
	groups := savedState["groups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(groups))
	}
	g0 := groups[0].(map[string]any)
	g1 := groups[1].(map[string]any)
	if g0["name"] != "Core Frontend" {
		t.Fatalf("expected normalized name 'Core Frontend', got %q", g0["name"])
	}
	if keys0 := g0["thread_keys"].([]any); len(keys0) != 2 || keys0[0] != "m1:t1" || keys0[1] != "m1:t2" {
		t.Fatalf("unexpected g0 thread_keys: %v", keys0)
	}
	// m1:t2 already claimed by grp-1 so grp-2 keeps only m2:t3.
	if keys1 := g1["thread_keys"].([]any); len(keys1) != 1 || keys1[0] != "m2:t3" {
		t.Fatalf("unexpected g1 thread_keys: %v", keys1)
	}
	unseen := savedState["completed_unseen_at"].(map[string]any)
	if _, hasPruned := unseen["m1:t1"]; hasPruned {
		t.Fatalf("expected superseded completed_unseen_at m1:t1 to be pruned: %v", unseen)
	}
	if unseen["m2:t3"] != float64(1000) {
		t.Fatalf("expected m2:t3 unseen 1000, got %v", unseen)
	}

	// 4. Idempotent no-op PUT with identical state does not bump revision.
	rSame := e.do(t, tokA, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 1,
		"state":         savedState,
	})
	if rSame.status != http.StatusOK || rSame.body["revision"] != float64(1) {
		t.Fatalf("expected idempotent rev 1, got status=%d body=%s", rSame.status, rSame.raw)
	}

	// 5. Phone updates state (base_revision 1 -> revision 2).
	state2 := map[string]any{
		"version":            1,
		"rail_group_mode":    "groups",
		"sort_mode":          "updated_at",
		"show_working_shelf": false,
		"groups":             groups,
		"collapsed_machines": map[string]bool{},
		"visited_at": map[string]int64{
			"m1:t1": 2000,
			"m2:t3": 3000,
		},
		"completed_unseen_at":    map[string]int64{},
		"always_expand_thinking": false,
		"chat_font_size":         15,
		"default_model":          savedState["default_model"],
	}
	r2 := e.do(t, tokA, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 1,
		"state":         state2,
	})
	if r2.status != http.StatusOK || r2.body["revision"] != float64(2) {
		t.Fatalf("expected rev 2, got status=%d body=%s", r2.status, r2.raw)
	}

	// 6. Stale desktop PUT (base_revision 1) gets 409 Conflict with rev 2 in error.detail.
	rConflict := e.do(t, tokA, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 1,
		"state":         state1,
	})
	if rConflict.status != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got status=%d body=%s", rConflict.status, rConflict.raw)
	}
	errObj := rConflict.body["error"].(map[string]any)
	if errObj["code"] != "conflict" {
		t.Fatalf("expected error code conflict, got %v", errObj["code"])
	}
	detail := errObj["detail"].(map[string]any)
	if detail["revision"] != float64(2) || detail["state"] == nil {
		t.Fatalf("expected conflict detail with revision 2 and state, got %+v", detail)
	}

	// 7. Cross-account isolation: User B still sees revision 0 and null state.
	rB := e.do(t, tokB, http.MethodGet, "/me/workspace-state", nil)
	if rB.status != http.StatusOK || rB.body["revision"] != float64(0) || rB.body["state"] != nil {
		t.Fatalf("expected isolated rev 0 for user B, got status=%d body=%s", rB.status, rB.raw)
	}

	// 8. Validation errors and >128 KiB body cap.
	rBadMode := e.do(t, tokA, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 2,
		"state":         map[string]any{"version": 1, "rail_group_mode": "invalid"},
	})
	if rBadMode.status != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid rail_group_mode, got %d", rBadMode.status)
	}
	huge := `{"base_revision":2,"state":{"version":1,"groups":[{"id":"g","name":"` + strings.Repeat("a", 140<<10) + `"}]}}`
	reqHuge, _ := http.NewRequest(http.MethodPut, e.api.URL+"/v1/me/workspace-state", bytes.NewBufferString(huge))
	reqHuge.Header.Set("Authorization", "Bearer "+tokA)
	reqHuge.Header.Set("Content-Type", "application/json")
	resHuge, err := http.DefaultClient.Do(reqHuge)
	if err != nil {
		t.Fatal(err)
	}
	_ = resHuge.Body.Close()
	if resHuge.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for >128 KiB payload, got %d", resHuge.StatusCode)
	}

	// 9. API tokens (rpt_) are refused on Workspace state routes.
	rTok := e.do(t, tokA, http.MethodPost, "/me/tokens", map[string]any{
		"name":   "ws-state-test",
		"scopes": []string{"projects"},
	})
	if rTok.status != http.StatusCreated {
		t.Fatalf("create api token failed: %d %s", rTok.status, rTok.raw)
	}
	apiTok := rTok.body["token"].(string)
	rTokGet := e.do(t, apiTok, http.MethodGet, "/me/workspace-state", nil)
	if rTokGet.status != http.StatusForbidden {
		t.Fatalf("expected 403 for API token GET /me/workspace-state, got %d %s", rTokGet.status, rTokGet.raw)
	}
	rTokPut := e.do(t, apiTok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 2,
		"state":         state2,
	})
	if rTokPut.status != http.StatusForbidden {
		t.Fatalf("expected 403 for API token PUT /me/workspace-state, got %d %s", rTokPut.status, rTokPut.raw)
	}

	// 10. Privacy invariant: logs record metadata only, never group names or thread keys.
	logs := e.logText()
	for _, secret := range []string{"Core Frontend", "Backend", "m1:t1", "m2:t3"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("workspace state privacy leak: %q appeared in logs", secret)
		}
	}
}
