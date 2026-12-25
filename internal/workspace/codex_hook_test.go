package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPatchedFilesNamesOnlyAPlainPatch(t *testing.T) {
	const patch = "*** Begin Patch\n*** Update File: /w/a.go\n@@\n-x\n+y\n*** Move to: /w/b.go\n*** End Patch"
	for command, want := range map[string]string{
		"apply_patch <<'EOF'\n" + patch + "\nEOF":                "a.go,b.go",
		"apply_patch <<'EOF'\n" + patch + "\nEOF\n":              "a.go,b.go",
		"apply_patch <<EOF\n" + patch + "\nEOF":                  "", // the shell expands it
		"apply_patch <<'EOF'\n" + patch + "\nEOF\nrm -rf x":      "",
		"apply_patch <<'EOF'\n" + patch + "\nEOF\nrm -rf x\nEOF": "",
		"apply_patch <<'EOF' && rm -rf x\n" + patch + "\nEOF":    "",
		"cd /w && apply_patch <<'EOF'\n" + patch + "\nEOF":       "",
		// Codex takes a header with space before it, and one it knows may be new to us.
		"apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: a\n+x\n \t*** Add File: b\n+x\n*** End Patch\nEOF": "a,b",
		"apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: a\n+x\n*** Copy File: b\n*** End Patch\nEOF":       "",
	} {
		if got := strings.Join(patchedFiles(command, "/w", "/home/x"), ","); got != want {
			t.Errorf("%q: got %q, want %q", command, got, want)
		}
	}
}

// Codex runs our hook before a command that a rule of the person's allows, and
// before a subagent's. The mode of the thread decides both.
func TestCodexCommandHookFollowsTheMode(t *testing.T) {
	srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
	defer srv.Close()
	local := srv.fleet.LocalSlug()
	proc := &codexAppServerProcess{sinks: map[string]*codexTurnSink{}, ended: map[string]*codexTurnSink{}, parents: map[string]string{}, hooked: map[string]bool{}, running: map[string]string{}, deadCh: make(chan struct{})}
	srv.runner.codexApp.proc = proc
	defer func() { srv.runner.codexApp.proc = nil }()

	sock := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+codexHookPath, srv.relayBridge.handleCodexHook)
	hookServer := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go func() { _ = hookServer.Serve(listener) }()
	defer func() { _ = hookServer.Close() }()

	run := func(input string) string {
		t.Helper()
		var out bytes.Buffer
		RunCodexHook([]string{sock}, strings.NewReader(input), &out)
		var reply struct {
			Hook struct {
				Decision string `json:"permissionDecision"`
				Reason   string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		if out.Len() == 0 {
			return "runs"
		}
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Hook.Decision != "deny" {
			t.Fatalf("codex cannot read %q", out.String())
		}
		return reply.Hook.Reason
	}
	thread := func(access AccessMode) *codexTurnSink {
		srv.runner.mu.Lock()
		srv.runner.managed[threadKey(local, "thr")] = &ThreadDetail{
			ThreadSummary: ThreadSummary{ID: "thr", Machine: local, Agent: AgentCodex, AccessMode: access, Status: "working"},
			Turns:         []Turn{{ID: "turn", Streaming: true}},
		}
		srv.runner.mu.Unlock()
		s := &codexTurnSink{ctx: t.Context(), runner: srv.runner, machine: local, threadID: "thr", turnID: "turn", access: access, stepsByID: map[string]ToolStep{}}
		proc.sinks["root"] = s
		return s
	}
	const own = `{"session_id":"root","tool_use_id":"c1","tool_input":{"command":"make"}}`
	const child = `{"session_id":"root","agent_id":"child","tool_use_id":"c2","tool_input":{"command":"make"}}`

	thread(AccessFull)
	if got := run(own) + "," + run(child); got != "runs,runs" {
		t.Errorf("YOLO: %s", got)
	}
	thread(AccessPlan)
	if got := run(own); !strings.HasPrefix(got, "Plan mode") {
		t.Errorf("Plan: %s", got)
	}
	for decision, want := range map[string]string{"allow_once": "runs", "deny": "Denied by user"} {
		sink := thread(AccessSupervised)
		go func() {
			for range 400 {
				srv.runner.mu.Lock()
				id := ""
				for _, pa := range srv.runner.toolApprovals {
					id = pa.approval.ID
				}
				srv.runner.mu.Unlock()
				if id != "" {
					_, _ = srv.runner.ResolveToolApproval(local, id, decision)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		if got := run(child); got != want {
			t.Errorf("Ask first, %s: %s", decision, got)
		}
		// Codex's own question about the same command is answered from the hook.
		if want == "runs" && !sink.takeHookAllowed("c2") {
			t.Error("the person would be asked twice")
		}
	}

	// The turn is over and the subagent goes on.
	over, end := context.WithCancel(t.Context())
	end()
	delete(proc.sinks, "root")
	proc.ended["root"] = &codexTurnSink{ctx: over, over: true, runner: srv.runner, machine: local, threadID: "thr", turnID: "turn", access: AccessSupervised}
	if got := run(child); !strings.HasPrefix(got, "The turn is over") {
		t.Errorf("after the turn: %s", got)
	}
	if got := run(`{"session_id":"stranger","tool_input":{"command":"make"}}`); got == "runs" {
		t.Error("a thread nobody knows ran a command")
	}
	_ = hookServer.Close()
	if got := run(own); !strings.HasPrefix(got, "Workspace did not answer") {
		t.Errorf("no daemon: %s", got)
	}
}
