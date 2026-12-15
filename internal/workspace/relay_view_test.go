package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func startMockHooksSocket(t *testing.T, handler http.Handler) string {
	t.Helper()
	// Keep Unix socket path short to stay well under Linux's 108-byte sun_path limit.
	dir, err := os.MkdirTemp("/tmp", "rly-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "hooks.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sock, err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	})
	return sock
}

func newRelayTestServer(t *testing.T, hooksSock string, logBuf *bytes.Buffer) (*Server, *httptest.Server, string) {
	t.Helper()
	tmp := t.TempDir()
	var logger *slog.Logger
	if logBuf != nil {
		logger = slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	srv := NewServer(Config{
		HomeDir:       tmp,
		RepoRoot:      tmp,
		AttachmentDir: filepath.Join(tmp, "att"),
		PrefsPath:     filepath.Join(tmp, "prefs.json"),
		ThreadsDir:    filepath.Join(tmp, "threads"),
		Demo:          false,
		Mode:          "local",
		Logger:        logger,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	t.Cleanup(srv.Close)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, srv.fleet.LocalSlug()
}

func TestAgentRelayGracefulWhenSocketMissingRelayOffAndBadJSON(t *testing.T) {
	// 1. Missing hooks socket degrades cleanly with 200 and non-null empty arrays.
	missingSock := filepath.Join(t.TempDir(), "does-not-exist.sock")
	_, ts, local := newRelayTestServer(t, missingSock, nil)

	resp, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/agents/relay")
	if err != nil {
		t.Fatalf("GET relay: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if raw["relay_available"] != false || raw["relay_enabled"] != false {
		t.Fatalf("expected relay_available=false relay_enabled=false, got %+v", raw)
	}
	for _, field := range []string{"peers", "messages", "subagents"} {
		arr, ok := raw[field].([]any)
		if !ok {
			t.Fatalf("field %q is not a JSON array (got %T)", field, raw[field])
		}
		if len(arr) != 0 {
			t.Fatalf("field %q len = %d, want 0", field, len(arr))
		}
	}

	// 2. Relay switched off on guestd (409 relay_off) returns 200 with relay_available=true, relay_enabled=false.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"relay_off","message":"the agent relay is off for this machine"}`))
	})
	offSock := startMockHooksSocket(t, mux)
	_, tsOff, localOff := newRelayTestServer(t, offSock, nil)

	resp2, err := http.Get(tsOff.URL + "/api/v1/machines/" + localOff + "/agents/relay")
	if err != nil {
		t.Fatalf("GET relay off: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("relay_off status = %d, want 200", resp2.StatusCode)
	}
	var body2 AgentRelayResponse
	if err := json.NewDecoder(resp2.Body).Decode(&body2); err != nil {
		t.Fatalf("decode off: %v", err)
	}
	if !body2.RelayAvailable || body2.RelayEnabled {
		t.Fatalf("expected relay_available=true relay_enabled=false, got %+v", body2)
	}

	// Sending while relay is off returns 409 relay_off.
	sendResp := doJSONRequest(t, http.MethodPost, tsOff.URL+"/api/v1/machines/"+localOff+"/agents/relay/send", RelaySendRequest{
		To:   "codex",
		Text: "please run tests",
	})
	defer func() { _ = sendResp.Body.Close() }()
	if sendResp.StatusCode != http.StatusConflict {
		t.Fatalf("send relay_off status = %d, want 409", sendResp.StatusCode)
	}

	// 3. P2 #9: Malformed JSON on HTTP 200 from hooks.sock reports relay_available=false, relay_enabled=false.
	badMux := http.NewServeMux()
	badMux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{not-json`))
	})
	badSock := startMockHooksSocket(t, badMux)
	_, tsBad, localBad := newRelayTestServer(t, badSock, nil)
	resp3, err := http.Get(tsBad.URL + "/api/v1/machines/" + localBad + "/agents/relay")
	if err != nil {
		t.Fatalf("GET relay bad json: %v", err)
	}
	defer func() { _ = resp3.Body.Close() }()
	var body3 AgentRelayResponse
	if err := json.NewDecoder(resp3.Body).Decode(&body3); err != nil {
		t.Fatalf("decode bad json resp: %v", err)
	}
	if body3.RelayAvailable || body3.RelayEnabled {
		t.Fatalf("expected relay_available=false relay_enabled=false on malformed 200 JSON, got %+v", body3)
	}
}

func TestAgentRelayPeersMessagesSubagentsAndNoFalsePositives(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agents": []map[string]any{
				{
					"id":       "a1111111111111111",
					"agent":    "claude",
					"name":     "claude-api",
					"dir":      "repo",
					"branch":   "feat/relay-ui",
					"pane":     "%1",
					"terminal": "tmux",
					"state":    "working",
					"reach":    "typed",
					"can_send": true,
					"queued":   1,
					"unread":   2,
				},
				{
					"id":       "a2222222222222222",
					"agent":    "codex",
					"name":     "codex-qa",
					"dir":      "repo-qa",
					"branch":   "qa/race",
					"pane":     "%2",
					"terminal": "tmux",
					"state":    "needs_input",
					"reach":    "typed",
					"can_send": true,
				},
			},
		})
	})

	sock := startMockHooksSocket(t, mux)
	srv, ts, local := newRelayTestServer(t, sock, nil)

	now := time.Now().UTC()
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-relay-alpha",
			Machine:   local,
			Title:     "Relay UI Builder",
			Agent:     AgentClaude,
			Model:     "claude-sonnet-4-6",
			Worktree:  "repo",
			Branch:    "feat/relay-ui",
			Status:    "working",
			Bucket:    BucketActive,
			UpdatedAt: now.Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:        "turn-1",
				Index:     0,
				Prompt:    "[from codex codex-qa (a22222222)] [reply_to msg-0] Run the relay tests\n\n(reply with agent_send to a2222222222222222 reply_to=msg-in-1)",
				CreatedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
				Steps: []ToolStep{
					// P1 #3 regression fixtures: must NEVER be classified as relay messages or subagents!
					{ID: "fp-read", Kind: "read", Label: "Read agent_send.go", Status: "ok"},
					{ID: "fp-edit", Kind: "edit", Label: "Edit send_message.ts", Status: "ok"},
					{ID: "fp-bash", Kind: "bash", Label: "Run pytest subagent tests", Status: "ok"},
					{ID: "fp-search", Kind: "search", Label: "Search agent_send callers", Status: "ok"},
					{ID: "fp-think", Kind: "think", Label: "Run explore subagent next", Status: "ok"},
					// True positives:
					{
						ID:             "step-sub-done",
						Kind:           "subagent",
						Label:          "Explore relay hooks",
						SubagentID:     "sub-exp-1",
						SubagentRole:   "explore",
						SubagentStatus: "ok",
						Status:         "ok",
						DurationMs:     4200,
						Substeps: []ToolStep{
							{ID: "c1", Kind: "read", Label: "Read relay.go", Status: "ok"},
						},
					},
					{
						ID:     "step-send-1",
						Kind:   "other",
						Label:  "repose-agents: agent send",
						Detail: `{"to":"codex-qa","text":"Race tests are green","reply_to":"msg-in-1"}`,
						Status: "ok",
					},
					{
						ID:             "step-sub-run",
						Kind:           "subagent",
						Label:          "Verify mobile screenshots",
						SubagentID:     "sub-qa-2",
						SubagentRole:   "reviewer",
						SubagentStatus: "running",
						Status:         "running",
						DurationMs:     1500,
					},
				},
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, td.ID)] = td
	srv.runner.mu.Unlock()

	resp, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/agents/relay")
	if err != nil {
		t.Fatalf("GET relay: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var got AgentRelayResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !got.RelayAvailable || !got.RelayEnabled {
		t.Fatalf("expected relay available & enabled, got %+v", got)
	}
	if len(got.Peers) != 3 {
		t.Fatalf("peers len = %d, want 3 (2 tmux peers + 1 workspace thread): %+v", len(got.Peers), got.Peers)
	}
	if got.Peers[0].Terminal != "tmux" || got.Peers[0].ThreadID != "" {
		t.Fatalf("expected tmux peer 0 NOT linked to a Workspace thread, got %+v", got.Peers[0])
	}
	if got.Peers[2].Terminal != "workspace" || got.Peers[2].ThreadID != "thr-relay-alpha" {
		t.Fatalf("expected peer 2 to be Workspace thread thr-relay-alpha, got %+v", got.Peers[2])
	}
	if len(got.Messages) != 2 {
		t.Fatalf("expected exactly 2 observed messages (no false positives), got %d: %+v", len(got.Messages), got.Messages)
	}
	if len(got.Subagents) != 2 {
		t.Fatalf("expected exactly 2 observed subagents (no false positives), got %d: %+v", len(got.Subagents), got.Subagents)
	}
	// Running subagent must sort first and carry StepID (P2 #8).
	if got.Subagents[0].ID != "sub-qa-2" || got.Subagents[0].StepID != "step-sub-run" || got.Subagents[0].Status != "running" {
		t.Fatalf("expected running subagent with step_id first, got %+v", got.Subagents[0])
	}
	if got.Subagents[1].ID != "sub-exp-1" || got.Subagents[1].StepID != "step-sub-done" || got.Subagents[1].StepCount != 1 {
		t.Fatalf("unexpected second subagent: %+v", got.Subagents[1])
	}
}

func TestAgentRelaySendValidationCapsControlCharsAndLRUHistory(t *testing.T) {
	var (
		mu       sync.Mutex
		sentReqs []RelaySendRequest
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agents": []map[string]any{
				{
					"id":       "a9999999999999999",
					"agent":    "codex",
					"name":     "codex-w2",
					"branch":   "fix/tests",
					"pane":     "%5",
					"terminal": "tmux",
					"state":    "idle",
					"reach":    "typed",
					"can_send": true,
				},
			},
		})
	})
	mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, r *http.Request) {
		var req RelaySendRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		sentReqs = append(sentReqs, req)
		n := len(sentReqs)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"msg_id":  fmt.Sprintf("relay-msg-%d", n),
			"to":      "a9999999999999999",
			"to_name": "codex-w2",
			"state":   "delivered",
		})
	})

	var logBuf bytes.Buffer
	sock := startMockHooksSocket(t, mux)
	srv, ts, local := newRelayTestServer(t, sock, &logBuf)
	sendURL := ts.URL + "/api/v1/machines/" + local + "/agents/relay/send"

	// 1. Validation & control-byte rejection (P0 #1)
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"empty target", `{"to":"","text":"hello"}`, http.StatusBadRequest},
		{"empty text", `{"to":"codex-w2","text":"   "}`, http.StatusBadRequest},
		{"nul byte", `{"to":"codex-w2","text":"hi\u0000there"}`, http.StatusBadRequest},
		{"esc control byte", `{"to":"codex-w2","text":"hi\u001b[31mred"}`, http.StatusBadRequest},
		{"bell control byte", `{"to":"codex-w2","text":"hi\u0007"}`, http.StatusBadRequest},
		{"bare cr byte", `{"to":"codex-w2","text":"line1\rline2"}`, http.StatusBadRequest},
		{"del byte", `{"to":"codex-w2","text":"hi\u007f"}`, http.StatusBadRequest},
		{"invalid reply_to", `{"to":"codex-w2","text":"hi","reply_to":"bad reply id!"}`, http.StatusBadRequest},
		{"malformed json", `{"to":"codex-w2"`, http.StatusBadRequest},
		{"trailing json", `{"to":"codex-w2","text":"hi"}{"extra":1}`, http.StatusBadRequest},
		{"text exceeds cap", fmt.Sprintf(`{"to":"codex-w2","text":"%s"}`, strings.Repeat("a", maxRelayTextBytes+1)), http.StatusRequestEntityTooLarge},
		{"body exceeds raw cap", fmt.Sprintf(`{"to":"codex-w2","text":"%s"}`, strings.Repeat("b", maxRelaySendBodyBytes+100)), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Post(sendURL, "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("POST: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}

	// 2. CRLF is normalized to LF and tabs are allowed; canary text never appears in slog.
	canary := "TOP_SECRET_PROMPT_CANARY_9911"
	resp := doJSONRequest(t, http.MethodPost, sendURL, RelaySendRequest{
		To:      "codex-w2",
		Text:    canary + "\r\n\tsecond line",
		ReplyTo: "msg-prev-1",
	})
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("send status = %d, want 200", resp.StatusCode)
	}
	var sent RelaySendResponse
	if err := json.NewDecoder(resp.Body).Decode(&sent); err != nil {
		t.Fatalf("decode send: %v", err)
	}
	if sent.Message.Body != canary+"\n\tsecond line" {
		t.Fatalf("expected CRLF normalized to LF, got %q", sent.Message.Body)
	}
	if strings.Contains(logBuf.String(), canary) {
		t.Fatalf("slog leaked message body canary! logs:\n%s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "event=workspace_relay_send") {
		t.Fatalf("expected obslint event=workspace_relay_send in logs, got:\n%s", logBuf.String())
	}

	// 3. Per-machine history cap (80) + P2 #7 deterministic LRU machine eviction.
	for i := 0; i < 90; i++ {
		r := doJSONRequest(t, http.MethodPost, sendURL, RelaySendRequest{
			To:   "codex-w2",
			Text: fmt.Sprintf("handoff-%d", i),
		})
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("burst send %d status = %d", i, r.StatusCode)
		}
	}
	if got := srv.relayHistorySnapshot(local); len(got) != maxRelayHistoryPerMachine {
		t.Fatalf("messages len = %d, want cap %d", len(got), maxRelayHistoryPerMachine)
	}

	// Verify deterministic LRU eviction across machines (m-0 touched again stays; m-1 is evicted first).
	for i := 0; i < maxRelayHistoryMachines; i++ {
		srv.recordRelayMessage(fmt.Sprintf("lru-m-%d", i), RelayMessage{ID: fmt.Sprintf("id-%d", i)})
	}
	// Touch lru-m-0 so it becomes MRU, making lru-m-1 the LRU entry (after local was already evicted).
	srv.recordRelayMessage("lru-m-0", RelayMessage{ID: "id-0-touch"})
	srv.recordRelayMessage("lru-m-new", RelayMessage{ID: "id-new"})
	if srv.relayHistorySnapshot("lru-m-0") == nil {
		t.Fatalf("expected recently touched lru-m-0 to be retained")
	}
	if srv.relayHistorySnapshot("lru-m-1") != nil {
		t.Fatalf("expected least-recently-used lru-m-1 to be evicted")
	}
	if srv.relayHistorySnapshot("lru-m-new") == nil {
		t.Fatalf("expected newly recorded lru-m-new to be present")
	}
}

func TestAgentRelayNoSenderFallbackAndTmuxSafetyGuards(t *testing.T) {
	var (
		peersMu    sync.Mutex
		mockPeers  []map[string]any
		sendHits   atomic.Int64
	)
	setPeers := func(p []map[string]any) {
		peersMu.Lock()
		mockPeers = p
		peersMu.Unlock()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		peersMu.Lock()
		cp := mockPeers
		peersMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"agents": cp})
	})
	mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, _ *http.Request) {
		sendHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"no_sender","message":"only an agent on this machine can use the agent relay"}`))
	})

	sock := startMockHooksSocket(t, mux)
	srv, ts, local := newRelayTestServer(t, sock, nil)
	sendURL := ts.URL + "/api/v1/machines/" + local + "/agents/relay/send"

	postExpect := func(t *testing.T, req RelaySendRequest, wantStatus int, wantCode string) {
		t.Helper()
		resp := doJSONRequest(t, http.MethodPost, sendURL, req)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != wantStatus {
			t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
		}
		if wantCode != "" {
			var body map[string]string
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if body["code"] != wantCode {
				t.Fatalf("code = %q, want %q (body=%+v)", body["code"], wantCode, body)
			}
		}
	}

	// 1. P0 #1: herdr peer is NEVER sent to tmux (409 no_reach).
	t.Run("herdr refused", func(t *testing.T) {
		setPeers([]map[string]any{{
			"id": "a-herdr-1", "agent": "claude", "name": "claude-h",
			"terminal": "herdr", "state": "idle", "reach": "typed", "can_send": true,
		}})
		called := false
		srv.relayDeliverFn = func(context.Context, RelayPeerAgent, string) (string, error) {
			called = true
			return "delivered", nil
		}
		postExpect(t, RelaySendRequest{To: "a-herdr-1", Text: "hi"}, http.StatusConflict, "no_reach")
		if called {
			t.Fatal("herdr target must never reach tmux deliverer")
		}
	})

	// 2. P0 #1: leading-'-' tmux window name rejected (409 invalid_argument).
	t.Run("leading dash target rejected", func(t *testing.T) {
		if _, ok := formatTmuxPeerTarget(local, RelayPeerAgent{Name: "-evil"}); ok {
			t.Fatal("expected leading-dash window name to be rejected")
		}
		if _, ok := formatTmuxPeerTarget(local, RelayPeerAgent{Pane: "-evil"}); ok {
			t.Fatal("expected non-%N pane id to be rejected")
		}
		if got, ok := formatTmuxPeerTarget(local, RelayPeerAgent{Name: "claude-w1"}); !ok || got != "="+local+":=claude-w1" {
			t.Fatalf("got (%q, %v), want (%q, true)", got, ok, "="+local+":=claude-w1")
		}
		setPeers([]map[string]any{{
			"id": "a-dash-1", "agent": "claude", "name": "-evil",
			"terminal": "tmux", "state": "idle", "reach": "typed", "can_send": true,
		}})
		postExpect(t, RelaySendRequest{To: "a-dash-1", Text: "hi"}, http.StatusConflict, "invalid_argument")
	})

	// 3. P0 #1: working peer refused with 409 busy.
	t.Run("working peer refused", func(t *testing.T) {
		setPeers([]map[string]any{{
			"id": "a-work-1", "agent": "claude", "name": "claude-w1", "pane": "%9",
			"terminal": "tmux", "state": "working", "reach": "typed", "can_send": true,
		}})
		postExpect(t, RelaySendRequest{To: "a-work-1", Text: "hi"}, http.StatusConflict, "busy")
	})

	// 4. P0 #1: dead/missing pane refused with 409 pane_gone.
	t.Run("dead pane refused", func(t *testing.T) {
		setPeers([]map[string]any{{
			"id": "a-dead-1", "agent": "claude", "name": "claude-w1", "pane": "%9",
			"terminal": "tmux", "state": "idle", "reach": "typed", "can_send": true,
		}})
		srv.tmuxInspectFn = func(context.Context, string) (tmuxPaneInfo, error) {
			return tmuxPaneInfo{Dead: true, Command: "claude"}, nil
		}
		postExpect(t, RelaySendRequest{To: "a-dead-1", Text: "hi"}, http.StatusConflict, "pane_gone")

		srv.tmuxInspectFn = func(context.Context, string) (tmuxPaneInfo, error) {
			return tmuxPaneInfo{}, errors.New("can't find pane")
		}
		postExpect(t, RelaySendRequest{To: "a-dead-1", Text: "hi"}, http.StatusConflict, "pane_gone")
	})

	// 5. P0 #1: copy-mode pane refused with 409 in_copy_mode.
	t.Run("copy mode refused", func(t *testing.T) {
		setPeers([]map[string]any{{
			"id": "a-copy-1", "agent": "claude", "name": "claude-w1", "pane": "%9",
			"terminal": "tmux", "state": "idle", "reach": "typed", "can_send": true,
		}})
		srv.tmuxInspectFn = func(context.Context, string) (tmuxPaneInfo, error) {
			return tmuxPaneInfo{InMode: true, Command: "claude"}, nil
		}
		postExpect(t, RelaySendRequest{To: "a-copy-1", Text: "hi"}, http.StatusConflict, "in_copy_mode")
	})

	// 6. P0 #1: plain shell pane (exited agent) refused with 409 no_reach!
	t.Run("plain shell pane refused", func(t *testing.T) {
		setPeers([]map[string]any{{
			"id": "a-sh-1", "agent": "claude", "name": "claude-w1", "pane": "%9",
			"terminal": "tmux", "state": "idle", "reach": "typed", "can_send": true,
		}})
		for _, sh := range []string{"bash", "sh", "zsh", "fish", "dash"} {
			srv.tmuxInspectFn = func(context.Context, string) (tmuxPaneInfo, error) {
				return tmuxPaneInfo{Command: sh, PID: 0}, nil
			}
			postExpect(t, RelaySendRequest{To: "a-sh-1", Text: "rm -rf /"}, http.StatusConflict, "no_reach")
		}
	})

	// 7. P1 #6: live tmux agent succeeds AFTER POST /relay/send was hit and returned no_sender.
	t.Run("live agent fallback after no_sender", func(t *testing.T) {
		beforeHits := sendHits.Load()
		setPeers([]map[string]any{{
			"id": "a5555555555555555", "agent": "claude", "name": "claude-main", "pane": "%9",
			"terminal": "tmux", "state": "idle", "reach": "typed", "can_send": true,
		}})
		var inspectedTarget string
		srv.tmuxInspectFn = func(_ context.Context, target string) (tmuxPaneInfo, error) {
			inspectedTarget = target
			return tmuxPaneInfo{Command: "claude", PID: 1234}, nil
		}
		var deliveredPeer RelayPeerAgent
		var deliveredBody string
		srv.relayDeliverFn = func(_ context.Context, peer RelayPeerAgent, text string) (string, error) {
			deliveredPeer = peer
			deliveredBody = text
			return "delivered", nil
		}

		postExpect(t, RelaySendRequest{To: "claude-main", Text: "switch to race tests", ReplyTo: "msg-42"}, http.StatusOK, "")
		if sendHits.Load() <= beforeHits {
			t.Fatal("expected POST /relay/send on hooks.sock to be hit before falling back")
		}
		if inspectedTarget != "%9" {
			t.Fatalf("inspected target = %q, want %%9", inspectedTarget)
		}
		if deliveredPeer.ID != "a5555555555555555" || deliveredBody != "[reply_to msg-42] switch to race tests" {
			t.Fatalf("unexpected fallback delivery: peer=%+v body=%q", deliveredPeer, deliveredBody)
		}

		// Refusal from deliverer (at_dialog) propagates 409 with code & hint.
		srv.relayDeliverFn = func(context.Context, RelayPeerAgent, string) (string, error) {
			return "", &hooksRelayRefusal{
				Code:    "at_dialog",
				Message: "claude-main is showing a dialog",
				Hint:    "Open the agent terminal to answer the prompt, then retry.",
			}
		}
		postExpect(t, RelaySendRequest{To: "claude-main", Text: "hello"}, http.StatusConflict, "at_dialog")
	})
}

func TestPaneRunsLiveAgentRejectsSuspendedOrBackgroundedShellForeground(t *testing.T) {
	procRoot := t.TempDir()
	// Create synthetic /proc with pane PID 100 (bash) and child PID 200 (claude),
	// representing a suspended (Ctrl-Z) or backgrounded (claude &) agent.
	writeStat := func(pid int, comm string, ppid int) {
		t.Helper()
		dir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 100 100 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100\n", pid, comm, ppid)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
			t.Fatalf("write stat: %v", err)
		}
	}
	writeStat(100, "bash", 1)
	writeStat(200, "claude", 100)

	// Foreground TTY owner is bash (agent suspended/backgrounded): MUST return false!
	if paneRunsLiveAgent(tmuxPaneInfo{Command: "bash", PID: 100}, AgentClaude, procRoot) {
		t.Fatal("expected plain shell foreground with child claude process to be rejected")
	}
	// Empty foreground command: MUST return false!
	if paneRunsLiveAgent(tmuxPaneInfo{Command: "", PID: 100}, AgentClaude, procRoot) {
		t.Fatal("expected empty foreground command to be rejected")
	}
	// Non-shell foreground command (e.g. versioned wrapper or node) with live child claude: MUST return true!
	if !paneRunsLiveAgent(tmuxPaneInfo{Command: "node", PID: 100}, AgentClaude, procRoot) {
		t.Fatal("expected non-shell foreground command with live child claude process to be accepted")
	}
}

func TestRelayViewTmuxPeerNeverHijacksWorkspaceThreadAndBroadcastMixedStatus(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agents": []map[string]any{
				{
					"id":       "tmux-ops-1",
					"agent":    "codex",
					"name":     "ops-shell",
					"dir":      "repo",
					"branch":   "main",
					"pane":     "%3",
					"terminal": "tmux",
					"state":    "idle",
					"reach":    "typed",
					"can_send": true,
				},
				{
					"id":        "ws-thr-codex-1",
					"agent":     "codex",
					"name":      "codex-ws",
					"dir":       "repo",
					"branch":    "main",
					"terminal":  "workspace",
					"state":     "idle",
					"reach":     "workspace",
					"can_send":  true,
					"thread_id": "thr-codex-ws",
				},
			},
		})
	})
	mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"msg_id":  "relay-tmux-1",
			"to":      "tmux-ops-1",
			"to_name": "ops-shell",
			"state":   "waiting",
		})
	})

	sock := startMockHooksSocket(t, mux)
	srv, ts, local := newRelayTestServer(t, sock, nil)
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 2 * time.Millisecond
	srv.tmuxInspectFn = func(_ context.Context, _ string) (tmuxPaneInfo, error) {
		return tmuxPaneInfo{Command: "codex", PID: 4321}, nil
	}
	srv.relayDeliverFn = func(_ context.Context, _ RelayPeerAgent, _ string) (string, error) {
		return "queued", nil
	}

	now := time.Now().UTC().Format(time.RFC3339)
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, "thr-codex-ws")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-codex-ws",
			Machine:   local,
			Title:     "Codex Workspace Thread",
			Agent:     AgentCodex,
			Model:     "gpt-5.4",
			Worktree:  "repo",
			Branch:    "main",
			Status:    "idle",
			Bucket:    BucketReady,
			UpdatedAt: now,
		},
		Turns:            []Turn{},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}
	srv.runner.mu.Unlock()

	// 1. Regression: tmux peer ops-shell must NEVER receive thr-codex-ws as its ThreadID.
	resp, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/agents/relay")
	if err != nil {
		t.Fatalf("GET relay: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got AgentRelayResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode relay: %v", err)
	}
	var opsPeer, wsPeer *RelayPeerAgent
	for i := range got.Peers {
		switch got.Peers[i].ID {
		case "tmux-ops-1":
			opsPeer = &got.Peers[i]
		case "ws-thr-codex-1":
			wsPeer = &got.Peers[i]
		}
	}
	if opsPeer == nil || wsPeer == nil {
		t.Fatalf("expected both tmux and workspace codex peers, got %+v", got.Peers)
	}
	if opsPeer.ThreadID != "" {
		t.Fatalf("tmux peer ops-shell falsely linked to thread %q", opsPeer.ThreadID)
	}
	if wsPeer.ThreadID != "thr-codex-ws" {
		t.Fatalf("workspace peer thread_id = %q, want thr-codex-ws", wsPeer.ThreadID)
	}

	// 2. Regression: human @all broadcast with 1 delivered (workspace) + 1 queued (tmux)
	// must report aggregate top-level status "queued" (matching aggregateBroadcastStatus).
	bResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/agents/relay/send", RelaySendRequest{
		To:   "@all",
		Text: "Run smoke checks",
	})
	defer func() { _ = bResp.Body.Close() }()
	if bResp.StatusCode != http.StatusOK {
		t.Fatalf("broadcast status = %d, want 200", bResp.StatusCode)
	}
	var bGot RelaySendResponse
	if err := json.NewDecoder(bResp.Body).Decode(&bGot); err != nil {
		t.Fatalf("decode broadcast: %v", err)
	}
	if !bGot.Broadcast || bGot.Status != "queued" || bGot.Message.Status != "queued" {
		t.Fatalf("expected mixed delivered+queued broadcast status=queued, got status=%q msg.status=%q recips=%+v", bGot.Status, bGot.Message.Status, bGot.Recipients)
	}
}
