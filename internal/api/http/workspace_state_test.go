package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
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

func TestWorkspaceStateGoalUI(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-ws-goal-ui", "wsgoal")

	// 1. Omitting goal_ui keeps it absent in the stored/returned JSON.
	r0 := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 0,
		"state": map[string]any{
			"version":         1,
			"rail_group_mode": "machine",
		},
	})
	if r0.status != http.StatusOK || r0.body["revision"] != float64(1) {
		t.Fatalf("initial PUT status=%d body=%s", r0.status, r0.raw)
	}
	st0 := r0.body["state"].(map[string]any)
	if _, hasGoalUI := st0["goal_ui"]; hasGoalUI {
		t.Fatalf("expected goal_ui omitted when nil, got %v", st0["goal_ui"])
	}

	// 2. Round-trip + normalization/validation of goal_ui.
	tooLongKey := "m1:" + strings.Repeat("a", 260)
	r1 := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 1,
		"state": map[string]any{
			"version":         1,
			"rail_group_mode": "machine",
			"goal_ui": map[string]any{
				"beside_collapsed": true,
				"by_goal": map[string]any{
					"m1:thr-log": map[string]any{
						"view":            "log",
						"words_open":      true,
						"done_fold_open":  true,
						"decision_filter": "you",
						"fold_open":       true,
						"updated_at":      1735000000123,
					},
					"m1:thr-norm": map[string]any{
						"view":            "bogus",
						"decision_filter": "all",
						"updated_at":      -42,
					},
					"m2:thr-agent": map[string]any{
						"view":            "page",
						"decision_filter": "agent",
						"updated_at":      500,
					},
					"no-colon-key": map[string]any{
						"view":       "log",
						"updated_at": 999,
					},
					"   ": map[string]any{
						"view":       "log",
						"updated_at": 999,
					},
					tooLongKey: map[string]any{
						"view":       "log",
						"updated_at": 999,
					},
				},
			},
		},
	})
	if r1.status != http.StatusOK || r1.body["revision"] != float64(2) {
		t.Fatalf("goal_ui PUT status=%d body=%s", r1.status, r1.raw)
	}
	st1 := r1.body["state"].(map[string]any)
	gui := st1["goal_ui"].(map[string]any)
	if gui["beside_collapsed"] != true {
		t.Fatalf("beside_collapsed=%v, want true", gui["beside_collapsed"])
	}
	byGoal := gui["by_goal"].(map[string]any)
	if len(byGoal) != 3 {
		t.Fatalf("expected 3 valid goal_ui entries, got %d: %v", len(byGoal), byGoal)
	}
	logEntry := byGoal["m1:thr-log"].(map[string]any)
	if logEntry["view"] != "log" || logEntry["words_open"] != true || logEntry["done_fold_open"] != true ||
		logEntry["decision_filter"] != "you" || logEntry["fold_open"] != true || logEntry["updated_at"] != float64(1735000000123) {
		t.Fatalf("unexpected m1:thr-log entry: %+v", logEntry)
	}
	normEntry := byGoal["m1:thr-norm"].(map[string]any)
	if normEntry["view"] != "page" || normEntry["updated_at"] != float64(0) {
		t.Fatalf("unexpected normalized m1:thr-norm entry: %+v", normEntry)
	}
	if _, hasFilter := normEntry["decision_filter"]; hasFilter {
		t.Fatalf("expected decision_filter 'all' normalized to omitted, got %v", normEntry["decision_filter"])
	}
	agentEntry := byGoal["m2:thr-agent"].(map[string]any)
	if agentEntry["view"] != "page" || agentEntry["decision_filter"] != "agent" || agentEntry["updated_at"] != float64(500) {
		t.Fatalf("unexpected m2:thr-agent entry: %+v", agentEntry)
	}

	// GET round-trips identically and idempotent PUT does not bump revision.
	rGet := e.do(t, tok, http.MethodGet, "/me/workspace-state", nil)
	if rGet.status != http.StatusOK || rGet.body["revision"] != float64(2) {
		t.Fatalf("GET status=%d body=%s", rGet.status, rGet.raw)
	}
	rNoop := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 2,
		"state":         rGet.body["state"],
	})
	if rNoop.status != http.StatusOK || rNoop.body["revision"] != float64(2) {
		t.Fatalf("expected idempotent rev 2, got status=%d body=%s", rNoop.status, rNoop.raw)
	}

	// 3. Capping at 200 entries retains the highest updated_at with key tie-break.
	many := make(map[string]any, 225)
	// 25 old entries with updated_at 1..25 (should be evicted)
	for i := 1; i <= 25; i++ {
		many[fmt.Sprintf("m1:old-%03d", i)] = map[string]any{
			"view":       "page",
			"updated_at": i,
		}
	}
	// 195 newer entries with updated_at 1001..1195 (all kept)
	for i := 1; i <= 195; i++ {
		many[fmt.Sprintf("m1:new-%03d", i)] = map[string]any{
			"view":       "log",
			"updated_at": 1000 + i,
		}
	}
	// 10 tied entries at updated_at 500 -> lexicographically first 5 (tie-01..tie-05) kept, tie-06..tie-10 evicted
	for i := 1; i <= 10; i++ {
		many[fmt.Sprintf("m1:tie-%02d", i)] = map[string]any{
			"view":       "page",
			"updated_at": 500,
		}
	}
	rCap := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 2,
		"state": map[string]any{
			"version":         1,
			"rail_group_mode": "machine",
			"goal_ui": map[string]any{
				"by_goal": many,
			},
		},
	})
	if rCap.status != http.StatusOK || rCap.body["revision"] != float64(3) {
		t.Fatalf("capped PUT status=%d body=%s", rCap.status, rCap.raw)
	}
	capped := rCap.body["state"].(map[string]any)["goal_ui"].(map[string]any)["by_goal"].(map[string]any)
	if len(capped) != 200 {
		t.Fatalf("expected 200 capped goal_ui entries, got %d", len(capped))
	}
	if _, ok := capped["m1:old-025"]; ok {
		t.Fatalf("expected m1:old-025 to be evicted")
	}
	if _, ok := capped["m1:new-001"]; !ok {
		t.Fatalf("expected m1:new-001 to be kept")
	}
	for i := 1; i <= 5; i++ {
		k := fmt.Sprintf("m1:tie-%02d", i)
		if _, ok := capped[k]; !ok {
			t.Fatalf("expected tie-break winner %s to be kept", k)
		}
	}
	for i := 6; i <= 10; i++ {
		k := fmt.Sprintf("m1:tie-%02d", i)
		if _, ok := capped[k]; ok {
			t.Fatalf("expected tie-break loser %s to be evicted", k)
		}
	}

	// 4. Privacy invariant: goal keys must never appear in logs.
	logs := e.logText()
	for _, secret := range []string{"m1:thr-log", "m1:thr-norm", "m2:thr-agent", "m1:new-001"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("goal_ui privacy leak: %q appeared in logs", secret)
		}
	}
}

func TestWorkspaceStateShortcutsNormalizationAndRoundTrip(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-ws-shortcuts-a", "shortcutsa")

	// 1. Default-only shortcuts block normalizes away cleanly.
	r0 := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 0,
		"state": map[string]any{
			"version":         1,
			"rail_group_mode": "machine",
			"shortcuts": map[string]any{
				"preset":            "repose",
				"default_follow_up": "steer",
				"send_key":          "enter",
				"overrides":         map[string]any{},
			},
		},
	})
	if r0.status != http.StatusOK {
		t.Fatalf("PUT default shortcuts status=%d body=%s", r0.status, r0.raw)
	}
	state0 := r0.body["state"].(map[string]any)
	if _, present := state0["shortcuts"]; present {
		t.Fatalf("expected default-only shortcuts omitted, got %v", state0["shortcuts"])
	}

	// 2. Preset, composer prefs, explicit unbind ([]), dedupe, invalid key drop, and cap.
	r1 := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 1,
		"state": map[string]any{
			"version":         1,
			"rail_group_mode": "machine",
			"shortcuts": map[string]any{
				"preset":            "t3code",
				"default_follow_up": "queue",
				"send_key":          "mod-enter",
				"updated_at":        1700000000000,
				"overrides": map[string]any{
					"send-alternate": []string{"⌘⌥↵", "⌘⌥↵", " ", "⌘1", "⌘2", "⌘3", "⌘4"},
					"sidebar":        []string{},
					"BAD KEY":        []string{"⌘B"},
				},
			},
		},
	})
	if r1.status != http.StatusOK || r1.body["revision"] != float64(2) {
		t.Fatalf("PUT custom shortcuts status=%d body=%s", r1.status, r1.raw)
	}
	sc := r1.body["state"].(map[string]any)["shortcuts"].(map[string]any)
	if sc["preset"] != "t3code" || sc["default_follow_up"] != "queue" || sc["send_key"] != "mod-enter" {
		t.Fatalf("unexpected shortcuts header: %+v", sc)
	}
	ov := sc["overrides"].(map[string]any)
	if _, bad := ov["BAD KEY"]; bad {
		t.Fatalf("invalid shortcut key should have been dropped")
	}
	alt := ov["send-alternate"].([]any)
	if len(alt) != 4 || alt[0] != "⌘⌥↵" {
		t.Fatalf("expected deduped/capped 4 combos, got %+v", alt)
	}
	sb := ov["sidebar"].([]any)
	if len(sb) != 0 {
		t.Fatalf("expected explicit unbind [] preserved, got %+v", sb)
	}

	// 3. Idempotent PUT does not bump revision.
	rNoop := e.do(t, tok, http.MethodPut, "/me/workspace-state", map[string]any{
		"base_revision": 2,
		"state":         r1.body["state"],
	})
	if rNoop.status != http.StatusOK || rNoop.body["revision"] != float64(2) {
		t.Fatalf("expected idempotent rev 2, got status=%d body=%s", rNoop.status, rNoop.raw)
	}
}
