//go:build goalsreal

package workspace

// A real run of a goal: a real `claude` on the person's own login leads, the
// agent's own relay tools start a worker, and the daemon holds the worker's
// report while the goal is paused. It costs usage, so it builds only with
// -tags goalsreal and runs only when GOALS_REAL_OUT names a file for the
// evidence.
//
// The daemon and guestd's relay are this branch's code in this process, on
// sockets in a temp directory; the machine's own daemon, guestd and ~/.repose
// are not touched. GOALS_REAL_BIN is a built repose-workspace (for `goal`),
// GOALS_REAL_MCP a built repose-hook (for `repose-mcp relay`).
//
//	go test -tags goalsreal -run TestGoalRealRun -timeout 30m ./internal/workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
)

func TestGoalRealRun(t *testing.T) {
	outPath, bin, mcp := os.Getenv("GOALS_REAL_OUT"), os.Getenv("GOALS_REAL_BIN"), os.Getenv("GOALS_REAL_MCP")
	if outPath == "" || bin == "" || mcp == "" {
		t.Skip("set GOALS_REAL_OUT, GOALS_REAL_BIN and GOALS_REAL_MCP")
	}
	addr := os.Getenv("GOALS_REAL_ADDR")
	if addr == "" {
		addr = "127.0.0.1:5790"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := os.MkdirTemp("/tmp", "goal-run-")
	if err != nil {
		t.Fatal(err)
	}
	var ev bytes.Buffer
	say := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		t.Log(line)
		ev.WriteString(line + "\n")
		_ = os.WriteFile(outPath, ev.Bytes(), 0o600)
	}
	block := func(title string, v any) {
		raw, _ := json.MarshalIndent(v, "", "  ")
		say("\n### %s\n\n```json\n%s\n```", title, raw)
	}

	// A toy repository.
	repo := filepath.Join(tmp, "repo")
	sh := func(dir string, args ...string) string {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "calc.py"), []byte("def add(a, b):\n    return a + b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sh(repo, "git", "init", "-q", "-b", "main")
	sh(repo, "git", "add", ".")
	sh(repo, "git", "-c", "user.name=goal-run", "-c", "user.email=goal-run@example.invalid", "commit", "-q", "-m", "calc: add")
	sh(repo, "git", "config", "user.name", "goal-run")
	sh(repo, "git", "config", "user.email", "goal-run@example.invalid")

	// guestd's relay and hooks server, on a socket of their own. Every agent
	// process of this run reaches them through a repose-mcp that names that
	// socket itself, so none can reach the machine's own relay.
	hooksSock, bridgeSock := filepath.Join(tmp, "hooks.sock"), filepath.Join(tmp, "relay.sock")
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// bash, for exec -a: the binary reads its own name.
	wrapper := "#!/bin/bash\nexport REPOSE_HOOKS_SOCKET=" + hooksSock + " REPOSE_HOOK_SOCKET=" + hooksSock +
		"\nexec -a \"$(basename \"$0\")\" " + mcp + " \"$@\"\n"
	for _, name := range []string{"repose-mcp", "repose-hook"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(wrapper), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("REPOSE_HOOKS_SOCKET", hooksSock)
	t.Setenv("REPOSE_HOOK_SOCKET", hooksSock)

	logFile, err := os.Create(filepath.Join(tmp, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelInfo}))
	rl := relay.New(relay.Config{
		Source: stubRelaySource{}, ProcRoot: "/proc", AllowedWorkspaceSockDir: tmp,
		VerifyWorkspaceCaller: func(int) bool { return true }, Log: logger,
	})
	hs := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, logger)
	hs.SetRelay(rl)
	if err := hs.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = hs.Serve() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rl.Run(ctx)

	srv := NewServer(Config{
		RepoRoot: repo, RepoRootPinned: true, HomeDir: home, Mode: "local", Addr: addr,
		RelayBridgeSocket: bridgeSock,
		ThreadsDir:        filepath.Join(tmp, "threads"), PrefsPath: filepath.Join(tmp, "prefs.json"),
		TriggersPath: filepath.Join(tmp, "triggers.json"), AttachmentDir: filepath.Join(tmp, "attachments"),
		AgentLoginTmuxSocket: "repose-goal-run",
		GoalCommand:          bin + " goal --addr " + addr,
		Logger:               logger,
	})
	srv.hooksSocketPath = hooksSock
	defer srv.Close()
	srv.relayBridge.Start(ctx)
	go srv.runner.watchHolds(ctx)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(ln, srv.Handler()) }()
	defer ln.Close()
	m := srv.fleet.LocalSlug()

	api := func(method, path string, body any) (int, map[string]json.RawMessage) {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, "http://"+addr+"/api/v1/machines/"+m+path, &buf)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]json.RawMessage{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	goalOf := func(lead string) Goal {
		_, out := api("GET", "/goals/"+lead, nil)
		var g Goal
		_ = json.Unmarshal(out["goal"], &g)
		return g
	}
	type row struct {
		ID, Title, Status, SpawnedBy, GoalLead, GoalHold string
		Turns, Queued                                    int
	}
	threads := func() []row {
		var rows []row
		for _, sum := range srv.runner.ListThreads(ctx, m, "") {
			td, err := srv.runner.GetThread(ctx, m, sum.ID)
			if err != nil {
				continue
			}
			rows = append(rows, row{td.ID, td.Title, td.Status, td.SpawnedBy, td.GoalLead, td.GoalHold, len(td.Turns), len(td.Queue)})
		}
		return rows
	}
	until := func(what string, limit time.Duration, ok func() bool) bool {
		deadline := time.Now().Add(limit)
		for time.Now().Before(deadline) {
			if ok() {
				return true
			}
			time.Sleep(300 * time.Millisecond)
		}
		say("\nTIMED OUT after %s waiting for: %s", limit, what)
		return false
	}

	// The relay this run's agents reach is the one in this process: its list
	// shows a thread that exists only here.
	probe, err := srv.runner.CreateThread(ctx, m, CreateThreadRequest{Agent: AgentClaude, Title: "probe-" + shortRandHex(4)})
	if err != nil {
		t.Fatal(err)
	}
	srv.relayBridge.SyncNow(ctx)
	list := exec.Command(filepath.Join(binDir, "repose-mcp"), "relay")
	listIn, _ := list.StdinPipe()
	var listed syncBuffer
	list.Stdout, list.Stderr = &listed, &listed
	if err := list.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = listIn.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"agents_list","arguments":{}}}` + "\n"))
	for i := 0; i < 50 && !strings.Contains(listed.String(), `"id":2`); i++ {
		time.Sleep(200 * time.Millisecond)
	}
	_ = listIn.Close()
	_ = list.Process.Kill()
	_ = list.Wait()
	if got := listed.String(); !strings.Contains(got, probe.ID) && !strings.Contains(got, probe.Title) {
		t.Fatalf("the relay tools do not reach this run's relay; stopping before any agent starts:\n%.900s", got)
	}
	_ = srv.runner.DeleteThread(ctx, m, probe.ID)
	say("# A real goal run\n\nStarted %s. Daemon on %s, files under %s.\nThe relay tools reach this run's own relay (its list shows this run's probe thread).", time.Now().UTC().Format(time.RFC3339), addr, tmp)

	words := os.Getenv("GOALS_REAL_TEXT")
	if words == "" {
		words = "calc.py has add(). Add subtract(a, b) and multiply(a, b), each with a test in test_calc.py that passes, and commit them. Pick the test tool yourself. Use at most two workers."
	}
	model := os.Getenv("GOALS_REAL_MODEL")
	if model == "" {
		model = "haiku"
	}
	started := time.Now()
	code, out := api("POST", "/goals", StartGoalRequest{Text: words, Agent: AgentClaude, Model: model, Effort: "low", AccessMode: AccessFull})
	if code != http.StatusOK {
		t.Fatalf("start: %d %s", code, out["error"])
	}
	var g Goal
	_ = json.Unmarshal(out["goal"], &g)
	lead := g.LeadThreadID
	say("\n## 1. The goal starts\n\n`POST /goals` with model %s, effort low. Lead thread `%s`.", model, lead)
	block("the goal as created", g)

	if until("the lead to publish its steps", 5*time.Minute, func() bool { return len(goalOf(lead).Steps) > 0 }) {
		say("\n## 2. The lead published its steps, %s after the start", time.Since(started).Round(time.Second))
		block("goal", goalOf(lead))
	}

	// Pause as soon as a worker runs, so its report meets the pause.
	worker := ""
	if until("a worker to start working", 6*time.Minute, func() bool {
		for _, r := range threads() {
			if r.SpawnedBy != "" && r.GoalLead == lead && r.Status == "working" {
				worker = r.ID
				return true
			}
		}
		return goalOf(lead).FinishedAt != ""
	}) && worker != "" {
		say("\n## 3. The lead started a worker, %s after the start\n\nWorker thread `%s`: spawned_by and goal_lead are set by the daemon.", time.Since(started).Round(time.Second), worker)
		block("threads", threads())
		code, out := api("POST", "/goals/"+lead+"/pause", nil)
		say("\n## 4. Pause\n\n`POST /goals/%s/pause` answered %d while the worker was working.", lead, code)
		_ = out
		held := until("a report to wait at the pause", 6*time.Minute, func() bool {
			td, err := srv.runner.GetThread(ctx, m, lead)
			return err == nil && td.GoalHold == goalHoldPaused && len(td.Queue) > 0 && td.Status != "working"
		})
		if held {
			td, _ := srv.runner.GetThread(ctx, m, lead)
			type waiting struct {
				From, WakeKind, Text string
				IsWake               bool
			}
			var q []waiting
			for _, qm := range td.Queue {
				w := waiting{Text: qm.Text}
				if qm.PeerOrigin != nil {
					w.From, w.WakeKind, w.IsWake = qm.PeerOrigin.FromThreadID, qm.PeerOrigin.WakeKind, qm.PeerOrigin.IsWake
				}
				q = append(q, w)
			}
			say("\nThe worker's turn ended and its report did not start a turn in the lead. The lead: status `%s`, goal_hold `%s`, %d turns, %d queued.", td.Status, td.GoalHold, len(td.Turns), len(td.Queue))
			block("what waits in the lead's queue", q)
			block("threads while paused", threads())
			turnsBefore := len(td.Turns)
			time.Sleep(12 * time.Second)
			td, _ = srv.runner.GetThread(ctx, m, lead)
			say("\n12 seconds later the lead still has %d turns (was %d) and goal_hold `%s`.", len(td.Turns), turnsBefore, td.GoalHold)
		}
		code, _ = api("POST", "/goals/"+lead+"/resume", nil)
		say("\n## 5. Resume\n\n`POST /goals/%s/resume` answered %d.", lead, code)
		until("the lead to take up the report", time.Minute, func() bool {
			td, err := srv.runner.GetThread(ctx, m, lead)
			return err == nil && td.GoalHold == ""
		})
		td, _ := srv.runner.GetThread(ctx, m, lead)
		say("The lead: status `%s`, goal_hold `%s`, %d turns, %d queued.", td.Status, td.GoalHold, len(td.Turns), len(td.Queue))
	}

	finished := until("the lead to finish the goal", 12*time.Minute, func() bool { return goalOf(lead).FinishedAt != "" })
	final := goalOf(lead)
	say("\n## 6. The end, %s after the start\n\nfinished: %v, %d steps, %d decisions, revision %d.", time.Since(started).Round(time.Second), finished, len(final.Steps), len(final.Decisions), final.Revision)
	block("the goal at the end", final)
	block("threads at the end", threads())
	if td, err := srv.runner.GetThread(ctx, m, lead); err == nil {
		type turn struct {
			Index                    int
			Prompt, SystemNote, From string
			Steps                    int
			Ms                       int64
		}
		var turns []turn
		for _, tr := range td.Turns {
			row := turn{Index: tr.Index, Prompt: tr.Prompt, SystemNote: tr.SystemNote, Steps: len(tr.Steps), Ms: tr.DurationMs}
			if tr.PeerOrigin != nil {
				row.From = tr.PeerOrigin.FromThreadID + " " + tr.PeerOrigin.WakeKind
			}
			if len(row.Prompt) > 300 {
				row.Prompt = row.Prompt[:300] + "..."
			}
			turns = append(turns, row)
		}
		block("the lead's turns", turns)
	}
	say("\n### the toy repository\n\n```\n%s\n%s```", sh(repo, "git", "log", "--oneline", "--stat"), sh(repo, "git", "status", "--short"))
	// Let running turns end before the daemon goes.
	until("every thread to rest", 2*time.Minute, func() bool {
		for _, r := range threads() {
			if r.Status == "working" {
				return false
			}
		}
		return true
	})
	// The relay's waker runs every 5 seconds: give a late wake time to land.
	time.Sleep(12 * time.Second)
	until("every thread to rest again", 2*time.Minute, func() bool {
		for _, r := range threads() {
			if r.Status == "working" {
				return false
			}
		}
		return true
	})
	block("threads once all rest, 12 seconds and more after the finish", threads())
	say("\nDaemon log: %s", filepath.Join(tmp, "daemon.log"))
}
