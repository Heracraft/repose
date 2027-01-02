package relaymcp

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// guestd stands in for the hook socket's relay routes.
func guestd(t *testing.T, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "hooks.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

// session runs the server over pipes and returns a function that sends
// one request and reads its answer.
func session(t *testing.T, sock string) func(id int, method string, params any) map[string]any {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &Server{Socket: sock, Version: "test"}
	go func() { _ = s.Serve(inR, outW); _ = outW.Close() }()
	t.Cleanup(func() { _ = inW.Close() })
	rd := bufio.NewReader(outR)
	var mu sync.Mutex
	return func(id int, method string, params any) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		line, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
}

func text(t *testing.T, m map[string]any) (string, bool) {
	t.Helper()
	res, _ := m["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("result = %v", m)
	}
	c, _ := content[0].(map[string]any)
	s, _ := c["text"].(string)
	isErr, _ := res["isError"].(bool)
	return s, isErr
}

func TestToolsReachTheRelayAndTheWaitIsCappedForTheClient(t *testing.T) {
	var gotWait struct {
		TimeoutS int `json:"timeout_s"`
	}
	var gotListQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, r *http.Request) {
		gotListQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"agents":[{"id":"a1","agent":"codex","name":"w2"}],"total":1}`))
	})
	mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"not_found","message":"no agent w2 on this machine","hint":"available agents: w1 (a1, idle)"}`))
	})
	mux.HandleFunc("POST /relay/wait", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotWait)
		_, _ = w.Write([]byte(`{"kind":"timeout"}`))
	})
	var gotDelegate struct {
		Agent       string `json:"agent"`
		Prompt      string `json:"prompt"`
		Role        string `json:"role"`
		NewWorktree bool   `json:"new_worktree"`
		TopLevel    bool   `json:"top_level"`
		Notify      *bool  `json:"notify"`
	}
	mux.HandleFunc("POST /relay/delegate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotDelegate)
		_, _ = w.Write([]byte(`{"thread_id":"thr-abc123","peer_id":"p1234567890","name":"worker","title":"Worker","role":"builder","agent":"codex","access_mode":"full","status":"working","subagent":true,"subscribed":true}`))
	})
	var gotManage struct {
		Target     string `json:"target"`
		Action     string `json:"action"`
		AccessMode string `json:"access_mode"`
		ApprovalID string `json:"approval_id"`
		Scope      string `json:"scope"`
	}
	mux.HandleFunc("POST /relay/subagent/manage", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotManage)
		_, _ = w.Write([]byte(`{"thread_id":"thr-abc123","action":"set_mode","access_mode":"full","status":"working"}`))
	})
	call := session(t, guestd(t, mux))

	init := call(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "clientInfo": map[string]any{"name": "codex-mcp-client"}})
	if res, _ := init["result"].(map[string]any); res["serverInfo"].(map[string]any)["name"] != ServerName {
		t.Fatalf("initialize = %v", init)
	}
	list := call(2, "tools/list", nil)
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("tools = %v", tools)
	}
	out, isErr := text(t, call(3, "tools/call", map[string]any{"name": "agents_list"}))
	if isErr || !strings.Contains(out, `"id":"a1"`) || gotListQuery != "" {
		t.Fatalf("agents_list = %q %v query=%q", out, isErr, gotListQuery)
	}
	out, isErr = text(t, call(30, "tools/call", map[string]any{"name": "agents_list", "arguments": map[string]any{"scope": "spawned", "query": "worker", "limit": 10}}))
	if isErr || gotListQuery != "limit=10&query=worker&scope=spawned" {
		t.Fatalf("agents_list filtered = %q %v query=%q", out, isErr, gotListQuery)
	}
	out, isErr = text(t, call(31, "tools/call", map[string]any{"name": "agents_list", "arguments": map[string]any{"include_models": true}}))
	if isErr || gotListQuery != "include_models=1" {
		t.Fatalf("agents_list include_models = %q %v query=%q", out, isErr, gotListQuery)
	}
	out, isErr = text(t, call(4, "tools/call", map[string]any{"name": "agent_send", "arguments": map[string]any{"to": "w2", "text": "x"}}))
	if !isErr || out != "no agent w2 on this machine (available agents: w1 (a1, idle))" {
		t.Fatalf("agent_send = %q %v", out, isErr)
	}
	out, _ = text(t, call(5, "tools/call", map[string]any{"name": "agent_wait", "arguments": map[string]any{"timeout_s": 600}}))
	if out != `{"kind":"timeout"}` || gotWait.TimeoutS != 50 {
		t.Fatalf("agent_wait = %q, forwarded timeout %d s, want 50 for Codex (60 s tool timeout)", out, gotWait.TimeoutS)
	}
	out, isErr = text(t, call(6, "tools/call", map[string]any{"name": "delegate_task", "arguments": map[string]any{"agent": "codex", "prompt": "fix tests", "role": "builder", "new_worktree": true}}))
	if isErr || !strings.Contains(out, `"thread_id":"thr-abc123"`) || gotDelegate.Agent != "codex" || gotDelegate.Role != "builder" || !gotDelegate.NewWorktree || gotDelegate.TopLevel || gotDelegate.Notify != nil {
		t.Fatalf("delegate_task = %q (err=%v), gotDelegate=%+v", out, isErr, gotDelegate)
	}
	out, isErr = text(t, call(60, "tools/call", map[string]any{"name": "manage_subagent", "arguments": map[string]any{"target": "thr-abc123", "action": "set_mode", "access_mode": "full"}}))
	if isErr || !strings.Contains(out, `"access_mode":"full"`) || gotManage.Target != "thr-abc123" || gotManage.Action != "set_mode" || gotManage.AccessMode != "full" {
		t.Fatalf("manage_subagent = %q (err=%v), gotManage=%+v", out, isErr, gotManage)
	}
	// agent_spawn was completely renamed to delegate_task (DECISIONS I-2645).
	out, isErr = text(t, call(7, "tools/call", map[string]any{"name": "agent_spawn", "arguments": map[string]any{"prompt": "hi"}}))
	if !isErr || !strings.Contains(out, "delegate_task") {
		t.Fatalf("removed agent_spawn should fail naming delegate_task, got %q (err=%v)", out, isErr)
	}
}

func TestAnOlderGuestdIsNamed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		// The hook catch-all of a guestd before the relay.
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("unknown_agent\n"))
	})
	call := session(t, guestd(t, mux))
	out, isErr := text(t, call(1, "tools/call", map[string]any{"name": "agent_send", "arguments": map[string]any{"to": "w2", "text": "x"}}))
	if !isErr || out != "this machine's base is older than the agent relay; it comes with the next base update" {
		t.Fatalf("= %q %v", out, isErr)
	}
}

func TestWaitCaps(t *testing.T) {
	for client, want := range map[string]int{
		"codex-mcp-client":      50,
		"gemini-cli-mcp-client": 540,
		"claude-code":           120,
		"antigravity-cli":       120,
		"agy":                   120,
		"":                      50,
	} {
		if got := int(WaitCap(client).Seconds()); got != want {
			t.Errorf("WaitCap(%q) = %d, want %d", client, got, want)
		}
	}
}

func TestNonBlockingWaitForwardsBlockFalse(t *testing.T) {
	var got struct {
		TimeoutS int   `json:"timeout_s"`
		Block    *bool `json:"block"`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/wait", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"kind":"timeout","hint":"no unread messages"}`))
	})
	call := session(t, guestd(t, mux))
	out, isErr := text(t, call(1, "tools/call", map[string]any{"name": "agent_wait", "arguments": map[string]any{"block": false}}))
	if isErr || got.Block == nil || *got.Block || got.TimeoutS != 0 || !strings.Contains(out, `"no unread messages"`) {
		t.Fatalf("non-blocking wait: out=%q isErr=%v got=%+v", out, isErr, got)
	}
}

// cr-relay pass 3 P2-1: notifications/cancelled ends the agent_wait it
// names, so guestd's relay sees the caller go and keeps any event for the
// next wait; the cancelled call gets no answer.
func TestACancelledWaitEndsAtGuestd(t *testing.T) {
	gone := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/wait", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // guestd reads the request first, as here
		<-r.Context().Done()
		close(gone)
	})
	mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agents":[]}`))
	})
	sock := guestd(t, mux)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &Server{Socket: sock, Version: "test"}
	go func() { _ = s.Serve(inR, outW); _ = outW.Close() }()
	t.Cleanup(func() { _ = inW.Close() })
	send := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": "agent_wait", "arguments": map[string]any{"timeout_s": 30}}})
	time.Sleep(100 * time.Millisecond)
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": 7}})
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("guestd's wait was not ended by the cancel")
	}
	// The next answer on the wire is the next call's, not the cancelled one's.
	send(map[string]any{"jsonrpc": "2.0", "id": 8, "method": "tools/call", "params": map[string]any{"name": "agents_list"}})
	line, err := bufio.NewReader(outR).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"id":8`) {
		t.Fatalf("answer = %s", line)
	}
}

// P2-2: a wait whose connection breaks (guestd restarted) says so.
func TestAWaitThroughARestartSaysSo(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/wait", func(w http.ResponseWriter, _ *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close() // guestd went away mid-wait
	})
	call := session(t, guestd(t, mux))
	out, isErr := text(t, call(1, "tools/call", map[string]any{"name": "agent_wait", "arguments": map[string]any{"timeout_s": 5}}))
	if !isErr || !strings.HasPrefix(out, "relay_restarted: ") {
		t.Fatalf("= %q %v", out, isErr)
	}
}

// pass 4 P3-2: stdin's end (the client went away) ends a wait in flight.
func TestTheClientsEndEndsAWait(t *testing.T) {
	gone := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/wait", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-r.Context().Done()
		close(gone)
	})
	sock := guestd(t, mux)
	inR, inW := io.Pipe()
	s := &Server{Socket: sock, Version: "test"}
	served := make(chan struct{})
	go func() { _ = s.Serve(inR, io.Discard); close(served) }()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "agent_wait", "arguments": map[string]any{"timeout_s": 30}}})
	_, _ = inW.Write(append(b, '\n'))
	time.Sleep(100 * time.Millisecond)
	_ = inW.Close()
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("the wait outlived the client")
	}
	<-served
}

// TestUnknownToolFieldsAreNamedOnRefusal verifies DECISIONS I-2736: when a
// refused agent_send or delegate_task call carries unknown fields, the error
// names those fields and the accepted ones; valid refusals and successful calls
// with extra fields are left unchanged.
func TestUnknownToolFieldsAreNamedOnRefusal(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if txt, _ := body["text"].(string); strings.TrimSpace(txt) == "" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"invalid_argument","message":"a message with nothing in it"}`))
			return
		}
		_, _ = w.Write([]byte(`{"msg_id":"m1","state":"delivered"}`))
	})
	mux.HandleFunc("POST /relay/delegate", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"invalid_argument","message":"prompt is required"}`))
	})
	call := session(t, guestd(t, mux))

	out, isErr := text(t, call(1, "tools/call", map[string]any{
		"name":      "agent_send",
		"arguments": map[string]any{"to": "b", "message": "hi"},
	}))
	if !isErr || !strings.Contains(out, "agent_send does not take message; it takes ") || !strings.Contains(out, "text") {
		t.Fatalf("wrong-field agent_send = %q (err=%v)", out, isErr)
	}

	out, isErr = text(t, call(2, "tools/call", map[string]any{
		"name":      "delegate_task",
		"arguments": map[string]any{"model_name": "claude"},
	}))
	if !isErr || !strings.Contains(out, "delegate_task does not take model_name; it takes ") {
		t.Fatalf("wrong-field delegate_task = %q (err=%v)", out, isErr)
	}

	// Valid field names on refusal: no unknown-field suffix.
	out, isErr = text(t, call(3, "tools/call", map[string]any{
		"name":      "agent_send",
		"arguments": map[string]any{"to": "b", "text": ""},
	}))
	if !isErr || strings.Contains(out, "does not take") {
		t.Fatalf("known-field refusal should not append unknown fields: %q (err=%v)", out, isErr)
	}

	// Successful call with an extra client field: left untouched.
	out, isErr = text(t, call(4, "tools/call", map[string]any{
		"name":      "agent_send",
		"arguments": map[string]any{"to": "b", "text": "hello", "client_meta": "x"},
	}))
	if isErr || strings.Contains(out, "does not take") {
		t.Fatalf("successful call with extra field should pass untouched: %q (err=%v)", out, isErr)
	}
}
