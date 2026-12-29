package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/workspace"
)

// goalDaemonStub answers the daemon's goal routes the way the contract says,
// and keeps what it was sent.
type goalDaemonStub struct {
	got    []string
	bodies []string
	refuse string
}

func (d *goalDaemonStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/health" {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "local_machine": "box"})
		return
	}
	body, _ := io.ReadAll(r.Body)
	d.got = append(d.got, r.Method+" "+r.URL.Path)
	d.bodies = append(d.bodies, string(body))
	if d.refuse != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": d.refuse, "code": "goal_refused"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"goal": map[string]any{
		"lead_thread_id": "thr-1",
		"steps":          []map[string]string{{"state": "done"}, {"state": "todo"}},
		"decisions":      []map[string]string{{"what": "w"}},
	}})
}

func TestGoalCommandReachesEachRoute(t *testing.T) {
	t.Setenv("REPOSE_GOAL_LEAD", "")
	t.Setenv("REPOSE_THREAD_ID", "")
	stub := &goalDaemonStub{}
	srv := httptest.NewServer(stub)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := runGoal(append([]string{"--addr", addr}, args...), strings.NewReader(stdin), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	const sent = `{"now":"n","steps":[{"title":"a","state":"todo"}]}`
	for _, c := range []struct {
		stdin string
		args  []string
		route string
	}{
		{"", []string{"show", "--thread", "thr-1"}, "GET /api/v1/machines/box/goals/thr-1"},
		{sent, []string{"steps", "--thread", "thr-1"}, "PUT /api/v1/machines/box/goals/thr-1/steps"},
		{"", []string{"decide", "--thread", "thr-1", "--what", "w", "--why", "y"}, "POST /api/v1/machines/box/goals/thr-1/decisions"},
		{"", []string{"finish", "--thread", "thr-1", "--now", "n", "--tested", "t", "--left-out", "l"}, "POST /api/v1/machines/box/goals/thr-1/finish"},
	} {
		code, out, errOut := run(c.stdin, c.args...)
		if code != 0 || errOut != "" || strings.Count(out, "\n") != 1 || stub.got[len(stub.got)-1] != c.route {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q, route %q", c.args, code, out, errOut, stub.got[len(stub.got)-1])
		}
	}
	if stub.bodies[1] != sent {
		t.Fatalf("steps sent %q", stub.bodies[1])
	}
	var decided map[string]string
	if json.Unmarshal([]byte(stub.bodies[2]), &decided) != nil || decided["what"] != "w" || decided["why"] != "y" {
		t.Fatalf("decide sent %q", stub.bodies[2])
	}

	var finished workspace.FinishGoalRequest
	if json.Unmarshal([]byte(stub.bodies[3]), &finished) != nil || finished != (workspace.FinishGoalRequest{Now: "n", Tested: "t", LeftOut: "l"}) {
		t.Fatalf("finish sent %q", stub.bodies[3])
	}

	// A refusal comes back as the daemon's sentence, on stderr, with exit 1.
	stub.refuse = "Step \"a\" is done without proof: add proof."
	if code, out, errOut := run(sent, "steps", "--thread", "thr-1"); code != 1 || out != "" || strings.TrimSpace(errOut) != stub.refuse {
		t.Fatalf("refusal: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, bad := range [][]string{{"steps"}, {"nonsense", "--thread", "thr-1"}, {}} {
		if code, out, errOut := run("", bad...); code != 1 || out != "" || errOut == "" {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", bad, code, out, errOut)
		}
	}
	srv.Close()
	if code, _, errOut := run("", "show", "--thread", "thr-1"); code != 1 || errOut == "" {
		t.Fatalf("no daemon: exit %d, stderr %q", code, errOut)
	}
}

func TestGoalCLIUpgrades(t *testing.T) {
	var (
		gotPaths  []string
		gotBodies []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "local_machine": "box"})
			return
		}
		body, _ := io.ReadAll(r.Body)
		gotPaths = append(gotPaths, r.Method+" "+r.URL.RequestURI())
		gotBodies = append(gotBodies, string(body))
		if r.Method == http.MethodGet && r.URL.Query().Get("live") == "1" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"goal": workspace.Goal{
					LeadThreadID: "thr-lead",
					Name:         "Ship Goals UX",
					Text:         "Redesign goals end to end",
					Now:          "Wiring backend",
					Workers:      &workspace.GoalWorkers{Agent: workspace.AgentClaude, Model: "claude-sonnet-4-5", Effort: workspace.EffortMedium},
					Steps: []workspace.GoalStep{
						{ID: "st-1", Title: "Fix proofs", State: "done", ThreadID: "thr-w1", Proof: "https://github.com/Heracraft/repose/pull/42", Note: "Proofs open"},
						{ID: "st-2", Title: "Upgrade CLI", State: "doing", ThreadID: "thr-w2"},
					},
					Decisions: []workspace.GoalDecision{
						{ID: "d-1", What: "Use SQLite", Why: "Simpler deployment"},
						{ID: "d-2", What: "Keep monochrome theme", Why: "Which palette?", By: "you"},
					},
				},
				"base_branch": "main",
				"base_commit": "abcdef1234567890",
				"workers_live": []workspace.GoalWorkerLive{
					{ThreadID: "thr-lead", PeerID: "ws-lead", Title: "Lead", Status: "idle", IsLead: true},
					{ThreadID: "thr-w1", PeerID: "ws-w1", Title: "Worker 1", Agent: "claude", Model: "sonnet", Status: "idle", Branch: "feat/proofs", Settled: true},
					{ThreadID: "thr-w2", PeerID: "ws-w2", Title: "Worker 2", Agent: "codex", Model: "gpt-5.4", Status: "error", Branch: "feat/cli", LastError: "rate limited"},
					{ThreadID: "thr-w3", PeerID: "ws-w3", Title: "Scout", Agent: "claude", Status: "working", Branch: "feat/scout"},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"goal": map[string]any{
				"lead_thread_id": "thr-lead",
				"steps":          []map[string]string{{"state": "done"}, {"state": "doing"}},
			},
			"settled": true,
		})
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	t.Setenv("REPOSE_GOAL_LEAD", "thr-lead")
	t.Setenv("REPOSE_THREAD_ID", "thr-worker-sub")

	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := runGoal(args, strings.NewReader(""), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// 1. --addr AFTER verb + default --thread from REPOSE_GOAL_LEAD!
	if code, out, errOut := run("now", "Running tests", "--addr", addr); code != 0 || errOut != "" || !strings.Contains(out, "Status updated") {
		t.Fatalf("now with --addr after verb: code=%d out=%q err=%q", code, out, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "PATCH /api/v1/machines/box/goals/thr-lead/now" || !strings.Contains(gotBodies[len(gotBodies)-1], `"Running tests"`) {
		t.Fatalf("now request: %s %s", gotPaths[len(gotPaths)-1], gotBodies[len(gotBodies)-1])
	}

	// 2. step with positional ID and partial flags (omits unset note/thread_id).
	if code, out, errOut := run("step", "st-1", "--state", "done", "--proof", "verified: ok", "--addr", addr); code != 0 || errOut != "" || !strings.Contains(out, "Step saved:") {
		t.Fatalf("step: code=%d out=%q err=%q", code, out, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "PATCH /api/v1/machines/box/goals/thr-lead/step" {
		t.Fatalf("step path: %s", gotPaths[len(gotPaths)-1])
	}
	var stepPayload map[string]any
	if err := json.Unmarshal([]byte(gotBodies[len(gotBodies)-1]), &stepPayload); err != nil {
		t.Fatalf("decode step payload: %v", err)
	}
	if stepPayload["id"] != "st-1" || stepPayload["state"] != "done" || stepPayload["proof"] != "verified: ok" {
		t.Fatalf("unexpected step payload: %+v", stepPayload)
	}
	if _, hasNote := stepPayload["note"]; hasNote {
		t.Fatalf("unset --note should be omitted so existing note is not wiped: %+v", stepPayload)
	}

	// 3. settle-worker with positional worker ID.
	if code, out, errOut := run("settle-worker", "thr-w1", "--addr", addr); code != 0 || errOut != "" || !strings.Contains(out, "Worker settled") {
		t.Fatalf("settle-worker: code=%d out=%q err=%q", code, out, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "POST /api/v1/machines/box/goals/thr-lead/settle-worker" || !strings.Contains(gotBodies[len(gotBodies)-1], `"thr-w1"`) {
		t.Fatalf("settle-worker request: %s %s", gotPaths[len(gotPaths)-1], gotBodies[len(gotBodies)-1])
	}

	// 4. show --pretty hits ?live=1, prints `by: you` decisions FIRST, live worker info, and unassigned workers.
	code, prettyOut, errOut := run("show", "--pretty", "--addr", addr)
	if code != 0 || errOut != "" {
		t.Fatalf("show --pretty: code=%d err=%q", code, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "GET /api/v1/machines/box/goals/thr-lead?live=1" {
		t.Fatalf("show --pretty path: %s", gotPaths[len(gotPaths)-1])
	}
	for _, want := range []string{
		"Goal: Ship Goals UX (thr-lead) [active]",
		"Worker policy: claude/claude-sonnet-4-5 (medium effort) [default]",
		"Decisions by you (1):",
		"Keep monochrome theme",
		"branch=feat/cli",
		"error=rate limited",
		"Unassigned workers (1):",
		"thr-w3 (Scout)",
	} {
		if !strings.Contains(prettyOut, want) {
			t.Fatalf("show --pretty missing %q:\n%s", want, prettyOut)
		}
	}
	if strings.Index(prettyOut, "Decisions by you") > strings.Index(prettyOut, "Steps (") {
		t.Fatalf("Decisions by you must appear before Steps:\n%s", prettyOut)
	}

	// 5. Fallback to REPOSE_THREAD_ID when REPOSE_GOAL_LEAD is empty.
	t.Setenv("REPOSE_GOAL_LEAD", "")
	if code, _, errOut := run("now", "from thread env", "--addr", addr); code != 0 || errOut != "" {
		t.Fatalf("REPOSE_THREAD_ID fallback: code=%d err=%q", code, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "PATCH /api/v1/machines/box/goals/thr-worker-sub/now" {
		t.Fatalf("expected REPOSE_THREAD_ID fallback path, got %s", gotPaths[len(gotPaths)-1])
	}
}

func TestGoalV2CLISubcommands(t *testing.T) {
	var (
		gotPaths  []string
		gotBodies []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "local_machine": "box"})
			return
		}
		body, _ := io.ReadAll(r.Body)
		gotPaths = append(gotPaths, r.Method+" "+r.URL.RequestURI())
		gotBodies = append(gotBodies, string(body))
		if strings.HasSuffix(r.URL.Path, "/checks/run") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"goal": map[string]any{"lead_thread_id": "thr-lead"},
				"check": workspace.GoalCheck{
					ID:         "chk-1",
					Name:       "Unit tests",
					Status:     "pass",
					ExitCode:   0,
					DurationMs: 42,
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"goal": map[string]any{"lead_thread_id": "thr-lead"}})
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	t.Setenv("REPOSE_GOAL_LEAD", "thr-lead")

	run := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := runGoal(append([]string{"--addr", addr}, args...), strings.NewReader(""), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	if code, out, errOut := run("wave", "--wait-for", "thr-w1,thr-w2", "--label", "Build wave"); code != 0 || errOut != "" || !strings.Contains(out, "2 worker(s)") {
		t.Fatalf("wave: code=%d out=%q err=%q", code, out, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "POST /api/v1/machines/box/goals/thr-lead/wave" || !strings.Contains(gotBodies[len(gotBodies)-1], `"thr-w2"`) {
		t.Fatalf("wave req: %s %s", gotPaths[len(gotPaths)-1], gotBodies[len(gotBodies)-1])
	}

	if code, out, errOut := run("check", "--name", "Unit tests", "--cmd", "go test ./..."); code != 0 || errOut != "" || !strings.Contains(out, `Check "Unit tests": pass`) {
		t.Fatalf("check: code=%d out=%q err=%q", code, out, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "POST /api/v1/machines/box/goals/thr-lead/checks/run" {
		t.Fatalf("check path: %s", gotPaths[len(gotPaths)-1])
	}

	if code, out, errOut := run("handoff", "--note", "Next: integration pass", "--wake"); code != 0 || errOut != "" || !strings.Contains(out, "Blackboard snapshot") {
		t.Fatalf("handoff: code=%d out=%q err=%q", code, out, errOut)
	}
	if gotPaths[len(gotPaths)-1] != "POST /api/v1/machines/box/goals/thr-lead/rotate" || !strings.Contains(gotBodies[len(gotBodies)-1], `"wake":true`) {
		t.Fatalf("handoff req: %s %s", gotPaths[len(gotPaths)-1], gotBodies[len(gotBodies)-1])
	}
}
