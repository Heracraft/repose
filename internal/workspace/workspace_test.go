package workspace

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClaudeTokenCountingFix(t *testing.T) {
	// Simulate 4 API round-trips in one turn, each reading ~180k cached context tokens.
	// Old cockpit summed cache_read across calls (~720k+ -> 53.6M over long sessions).
	// Unified workspace must report ONLY the latest API call's context window usage.
	jsonl := strings.Join([]string{
		`{"type":"user","cwd":"/home/dev/proj-workspace","timestamp":"2026-12-09T00:00:01Z","uuid":"u1","message":{"role":"user","content":"Fix the preview server"}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:02Z","uuid":"a1","message":{"id":"msg_1","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"tc1","name":"Read","input":{"file_path":"/home/dev/proj-workspace/internal/preview.go"}}],"usage":{"input_tokens":1200,"cache_creation_input_tokens":4000,"cache_read_input_tokens":180000,"output_tokens":150}}}`,
		`{"type":"user","timestamp":"2026-12-09T00:00:03Z","uuid":"u2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tc1","content":"package workspace"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:04Z","uuid":"a2","message":{"id":"msg_2","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"tc2","name":"Edit","input":{"file_path":"/home/dev/proj-workspace/internal/preview.go","old_string":"oldLine()","new_string":"newLine()\nsecondLine()"}}],"usage":{"input_tokens":900,"cache_creation_input_tokens":2000,"cache_read_input_tokens":184000,"output_tokens":320}}}`,
		`{"type":"user","timestamp":"2026-12-09T00:00:05Z","uuid":"u3","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tc2","content":"ok"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:06Z","uuid":"a3","message":{"id":"msg_3","model":"claude-sonnet-4-6","content":[{"type":"text","text":"Updated preview.go cleanly."}],"usage":{"input_tokens":500,"cache_creation_input_tokens":1000,"cache_read_input_tokens":186000,"output_tokens":210}}}`,
		`{"type":"system","subtype":"turn_duration","timestamp":"2026-12-09T00:00:07Z","durationMs":6000}`,
	}, "\n")

	wts := []Worktree{
		{Path: "/home/dev/proj", Name: "proj", Branch: "main", IsPrimary: true},
		{Path: "/home/dev/proj-workspace", Name: "proj-workspace", Branch: "workspace-app"},
	}
	detail, err := ParseClaudeTranscript(strings.NewReader(jsonl), "sess-1", "proj", "/home/dev", "", wts, "/home/dev/proj", false)
	if err != nil {
		t.Fatalf("ParseClaudeTranscript failed: %v", err)
	}

	// Latest API call context = 500 + 1000 + 186000 = 187500 (NOT 550k+ sum!)
	if detail.ContextTokens != 187500 {
		t.Fatalf("expected context_tokens=187500, got %d", detail.ContextTokens)
	}
	// Output tokens = 150 + 320 + 210 = 680
	if detail.OutputTokens != 680 {
		t.Fatalf("expected output_tokens=680, got %d", detail.OutputTokens)
	}
	if detail.Branch != "workspace-app" {
		t.Fatalf("expected branch workspace-app, got %q", detail.Branch)
	}
	if len(detail.Turns) != 1 {
		t.Fatalf("expected 1 turn, got %d", len(detail.Turns))
	}
	turn := detail.Turns[0]
	if len(turn.Steps) != 2 {
		t.Fatalf("expected 2 tool steps, got %d", len(turn.Steps))
	}
	if turn.Steps[0].Label != "Read internal/preview.go" {
		t.Fatalf("unexpected step 0 label: %q", turn.Steps[0].Label)
	}
	if turn.Steps[1].Kind != "edit" || turn.Steps[1].OldString != "oldLine()" || turn.Steps[1].NewString != "newLine()\nsecondLine()" {
		t.Fatalf("expected edit step with old_string/new_string, got %+v", turn.Steps[1])
	}
	if len(turn.EditedFiles) != 1 || turn.EditedFiles[0] != "internal/preview.go" {
		t.Fatalf("unexpected edited_files: %+v", turn.EditedFiles)
	}
}

func TestWorktreeLongestPrefixResolution(t *testing.T) {
	wts := []Worktree{
		{Path: "/home/dev/app", Name: "app", Branch: "main", IsPrimary: true},
		{Path: "/home/dev/app-guests-awake", Name: "app-guests-awake", Branch: "guests-awake"},
		{Path: "/home/dev/app-workspace", Name: "app-workspace", Branch: "workspace-app"},
	}

	cases := []struct {
		cwd        string
		wantWT     string
		wantBranch string
	}{
		{"/home/dev/app", "/home/dev/app", "main"},
		{"/home/dev/app/cmd/api", "/home/dev/app", "main"},
		{"/home/dev/app-guests-awake", "/home/dev/app-guests-awake", "guests-awake"},
		{"/home/dev/app-workspace/internal/workspace", "/home/dev/app-workspace", "workspace-app"},
		{"/home/dev/app-other", "", ""},
	}
	for _, tc := range cases {
		wt, br := ResolveWorktreeForPath(tc.cwd, wts)
		if wt != tc.wantWT || br != tc.wantBranch {
			t.Errorf("cwd=%q: got (%q, %q), want (%q, %q)", tc.cwd, wt, br, tc.wantWT, tc.wantBranch)
		}
	}
}

func TestAgyAndCodexSemanticParsing(t *testing.T) {
	wts := []Worktree{
		{Path: "/home/dev/demo-repo", Name: "demo-repo", Branch: "feat/ui", IsPrimary: true},
	}

	agyJSONL := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-09T00:00:01Z","content":"Command Working Directory: /home/dev/demo-repo\n<USER_REQUEST>Update header spacing</USER_REQUEST>"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:02Z","model":"gemini-3-pro","input_tokens":14000,"output_tokens":300,"tool_calls":[{"name":"update_steps","args":{}},{"name":"replace_file_content","args":{"TargetFile":"\"/home/dev/demo-repo/ui.css\"","TargetContent":"\".hdr{height:56px}\"","ReplacementContent":"\".hdr{height:44px}\""}}]}`,
		`{"step_index":3,"type":"GENERIC","status":"OK","content":"Created At: x\nCompleted At: y\nUpdated"}`,
		`{"step_index":4,"type":"GENERIC","status":"OK","content":"Edited ui.css"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:04Z","model":"gemini-3-pro","input_tokens":15500,"output_tokens":120,"content":"Header height is now 44px."}`,
	}, "\n")

	agy, err := ParseAgyTranscript(strings.NewReader(agyJSONL), "agy-1", "demo", "/home/dev", wts, "/home/dev/demo-repo", false)
	if err != nil {
		t.Fatalf("ParseAgyTranscript failed: %v", err)
	}
	if agy.ContextTokens != 15500 {
		t.Fatalf("expected latest agy context_tokens=15500, got %d", agy.ContextTokens)
	}
	if agy.OutputTokens != 420 {
		t.Fatalf("expected agy output_tokens=420, got %d", agy.OutputTokens)
	}
	if agy.Branch != "feat/ui" {
		t.Fatalf("expected branch feat/ui, got %q", agy.Branch)
	}
	if len(agy.Turns) != 1 || len(agy.Turns[0].Steps) != 2 {
		t.Fatalf("unexpected agy turns/steps: %+v", agy.Turns)
	}
	if agy.Turns[0].Steps[0].Label != "Update plan checklist" {
		t.Fatalf("expected clean semantic label for update_steps, got %q", agy.Turns[0].Steps[0].Label)
	}
	if agy.Turns[0].Steps[1].OldString != ".hdr{height:56px}" || agy.Turns[0].Steps[1].NewString != ".hdr{height:44px}" {
		t.Fatalf("expected diff strings on replace_file_content, got %+v", agy.Turns[0].Steps[1])
	}

	codexJSONL := strings.Join([]string{
		`{"timestamp":"2026-12-09T00:00:01Z","type":"session_meta","payload":{"id":"cx-abc","cwd":"/home/dev/demo-repo"}}`,
		`{"timestamp":"2026-12-09T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"text":"Run unit tests"}]}}}`,
		`{"timestamp":"2026-12-09T00:00:03Z","type":"response_item","payload":{"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"command\":\"go test ./...\"}"}}`,
		`{"timestamp":"2026-12-09T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"ok"}}`,
		`{"timestamp":"2026-12-09T00:00:05Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"All tests passed."}]}}`,
	}, "\n")
	cx, err := ParseCodexTranscript(strings.NewReader(codexJSONL), "cx-abc", "demo", "/home/dev", wts, "/home/dev/demo-repo", false)
	if err != nil {
		t.Fatalf("ParseCodexTranscript failed: %v", err)
	}
	if cx.Branch != "feat/ui" || len(cx.Turns) != 1 || len(cx.Turns[0].Steps) != 1 {
		t.Fatalf("unexpected codex parse: %+v", cx)
	}
	if cx.Turns[0].Steps[0].Label != "Run go test ./..." {
		t.Fatalf("unexpected codex step label: %q", cx.Turns[0].Steps[0].Label)
	}
}

func TestPreviewServerOriginIsolationAndConcurrency(t *testing.T) {
	// Spin up two distinct local upstream servers.
	var receivedCookieA string
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedCookieA = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Frame-Options", "DENY")
		_, _ = w.Write([]byte("app-A:" + r.URL.Path))
	}))
	defer upA.Close()

	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte("app-B:" + r.URL.Path))
	}))
	defer upB.Close()

	portA := mustURLPort(t, upA.URL)
	portB := mustURLPort(t, upB.URL)

	ps := NewPreviewServer("http://127.0.0.1:4174", func(port int) bool {
		return port == 4173 || port == 4174
	})

	// Reject platform ports and workspace ports.
	for _, bad := range []int{80, 5900, 6080, 9224, 9228, 4173, 4174} {
		if _, err := ps.Mint("local", bad); err == nil {
			t.Fatalf("expected Mint to reject port %d", bad)
		}
	}

	mintA, err := ps.Mint("local", portA)
	if err != nil {
		t.Fatalf("Mint A failed: %v", err)
	}
	mintB, err := ps.Mint("local", portB)
	if err != nil {
		t.Fatalf("Mint B failed: %v", err)
	}

	prevSrv := httptest.NewServer(ps)
	defer prevSrv.Close()

	// 1. Fetch app A with a repose session cookie; verify it is stripped upstream and X-Frame-Options removed.
	reqA, _ := http.NewRequest(http.MethodGet, prevSrv.URL+"/p/"+mintA.Token+"/index", nil)
	reqA.AddCookie(&http.Cookie{Name: "repose_session", Value: "secret-should-strip"})
	reqA.AddCookie(&http.Cookie{Name: "app_pref", Value: "keep-me"})
	respA, err := http.DefaultClient.Do(reqA)
	if err != nil {
		t.Fatalf("GET preview A failed: %v", err)
	}
	bodyA, _ := io.ReadAll(respA.Body)
	_ = respA.Body.Close()
	if string(bodyA) != "app-A:/index" {
		t.Fatalf("unexpected preview A body: %q", bodyA)
	}
	if respA.Header.Get("X-Frame-Options") != "" {
		t.Fatalf("expected X-Frame-Options stripped")
	}
	if strings.Contains(receivedCookieA, "repose_session") || !strings.Contains(receivedCookieA, "app_pref=keep-me") {
		t.Fatalf("unexpected upstream Cookie header: %q", receivedCookieA)
	}

	// 2. Concurrent root-relative asset fetch for app B using Referer -> must hit port B even if cookie points to A!
	reqB, _ := http.NewRequest(http.MethodGet, prevSrv.URL+"/assets/main.js", nil)
	reqB.Header.Set("Referer", prevSrv.URL+"/p/"+mintB.Token+"/")
	reqB.AddCookie(&http.Cookie{Name: previewCookieName, Value: mintA.Token})
	respB, err := http.DefaultClient.Do(reqB)
	if err != nil {
		t.Fatalf("GET preview B asset failed: %v", err)
	}
	bodyB, _ := io.ReadAll(respB.Body)
	_ = respB.Body.Close()
	if string(bodyB) != "app-B:/assets/main.js" {
		t.Fatalf("expected Referer-scoped routing to app B, got %q", bodyB)
	}

	// 3. Unknown/expired token returns 404.
	respBad, err := http.Get(prevSrv.URL + "/p/nonexistent-token/")
	if err != nil {
		t.Fatalf("GET bad token failed: %v", err)
	}
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for invalid token, got %d", respBad.StatusCode)
	}
}

func TestGovernanceApprovalsGrantsTriggersAndSnapshots(t *testing.T) {
	srv := newTestServer(t, true)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// Verify initial governance on local machine has pending aws approval and live github grant.
	gov := getJSON[MachineGovernance](t, ts.URL+"/api/v1/machines/"+local+"/governance")
	if len(gov.PendingApprovals) != 1 || gov.PendingApprovals[0].ID != "apr-aws-cw" {
		t.Fatalf("expected pending apr-aws-cw, got %+v", gov.PendingApprovals)
	}

	// Approve inline aws grant.
	dec := postJSON[ApprovalDecisionResponse](t, ts.URL+"/api/v1/machines/"+local+"/approvals/apr-aws-cw", ApprovalDecisionRequest{
		Decision:  "grant",
		DurationS: 7200,
		Scope:     "read-only",
	})
	if dec.Approval.Status != "granted" || dec.Grant == nil || dec.Grant.Status != "live" {
		t.Fatalf("expected granted approval + live connector grant, got %+v", dec)
	}

	// Proactive grant + revoke on cloudflare.
	grantRes := postJSON[struct {
		Grant ConnectorGrant `json:"grant"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/grants", GrantConnectorRequest{
		Connector: "cloudflare",
		Scope:     "dns:read",
		DurationS: 1800,
	})
	if grantRes.Grant.Status != "live" || grantRes.Grant.Scope != "dns:read" {
		t.Fatalf("unexpected proactive grant: %+v", grantRes.Grant)
	}

	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/machines/"+local+"/grants/"+grantRes.Grant.ID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke grant failed: err=%v resp=%v", err, delResp)
	}
	_ = delResp.Body.Close()

	// Expire grants cleanly.
	srv.gov.ExpireGrants(time.Now().UTC().Add(10 * time.Hour))
	afterExp := srv.gov.Get(local)
	for _, c := range afterExp.Connectors {
		if c.Status == "live" {
			t.Fatalf("expected all grants expired, %s still live", c.Connector)
		}
	}

	// Fire a trigger -> creates a new streaming thread with TriggerOrigin Turn 0 card.
	fireRes := postJSON[FireTriggerResponse](t, ts.URL+"/api/v1/machines/"+local+"/triggers/trg-sentry-triage/fire", FireTriggerRequest{})
	if fireRes.ThreadID == "" || fireRes.Run.TriggerID != "trg-sentry-triage" {
		t.Fatalf("unexpected fire trigger response: %+v", fireRes)
	}
	thrRes := getJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+fireRes.ThreadID)
	if thrRes.Thread.TriggerOrigin == nil || thrRes.Thread.TriggerOrigin.TriggerName != "sentry-regression-triage" {
		t.Fatalf("expected TriggerOrigin on fired trigger thread, got %+v", thrRes.Thread.TriggerOrigin)
	}

	// Snapshot Create -> Restore -> Delete.
	snapRes := postJSON[struct {
		Snapshot Snapshot `json:"snapshot"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/snapshots", CreateSnapshotRequest{Label: "checkpoint-1"})
	if snapRes.Snapshot.Label != "checkpoint-1" {
		t.Fatalf("unexpected snapshot: %+v", snapRes.Snapshot)
	}
	restoreRes := postJSON[struct {
		OK bool `json:"ok"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/snapshots/"+snapRes.Snapshot.ID+"/restore", map[string]any{})
	if !restoreRes.OK {
		t.Fatalf("expected snapshot restore ok")
	}
	delSnapReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/machines/"+local+"/snapshots/"+snapRes.Snapshot.ID, nil)
	delSnapResp, err := http.DefaultClient.Do(delSnapReq)
	if err != nil || delSnapResp.StatusCode != http.StatusOK {
		t.Fatalf("delete snapshot failed")
	}
	_ = delSnapResp.Body.Close()
}

func TestFleetFrozenWakeAndComposerQueueSteerCancel(t *testing.T) {
	srv := newTestServer(t, true)
	srv.fleet.wakeDelay = 60 * time.Millisecond
	srv.runner.streamStepDelay = 25 * time.Millisecond
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Subscribe to SSE broker to verify fleet.updated & thread.delta events fire.
	evCh, unsub := srv.broker.Subscribe()
	defer unsub()

	// Verify billing-api starts frozen.
	fleet := getJSON[FleetResponse](t, ts.URL+"/api/v1/fleet")
	var billing Machine
	for _, m := range fleet.Machines {
		if m.Slug == "billing-api" {
			billing = m
		}
	}
	if billing.Resting == nil || billing.Resting.Tier != RestFrozen || billing.MemoryUsedMB != 0 {
		t.Fatalf("expected billing-api frozen with 0 MB, got %+v", billing)
	}

	// Send a message directly to billing-api's webhook thread -> auto-wakes frozen machine & streams!
	sendRes := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/billing-api/threads/thr-stripe-dispute/messages", SendMessageRequest{
		Text: "Also add Prometheus counter for duplicate disputes",
		Mode: "send",
	})
	if sendRes.Thread.Status != "working" {
		t.Fatalf("expected working status, got %q", sendRes.Thread.Status)
	}

	// Queue a follow-up while busy (must NOT return 409 Conflict!).
	qRes := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/billing-api/threads/thr-stripe-dispute/messages", SendMessageRequest{
		Text: "Run go vet after that",
		Mode: "queue",
	})
	if len(qRes.Thread.Queue) != 1 {
		t.Fatalf("expected 1 queued message, got %d", len(qRes.Thread.Queue))
	}
	qid := qRes.Thread.Queue[0].ID

	// Delete queued message cleanly.
	delQReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/machines/billing-api/threads/thr-stripe-dispute/queue/"+qid, nil)
	delQResp, err := http.DefaultClient.Do(delQReq)
	if err != nil || delQResp.StatusCode != http.StatusOK {
		t.Fatalf("delete queued failed")
	}
	_ = delQResp.Body.Close()

	// Wait for billing-api to finish waking (starting -> running) and stream a delta event.
	sawFleetWake := false
	sawDelta := false
	deadline := time.After(2 * time.Second)
	for !sawFleetWake || !sawDelta {
		select {
		case ev := <-evCh:
			if ev.Type == "fleet.updated" {
				if cur, ok := srv.fleet.Get("billing-api"); ok && cur.State == StateRunning && cur.Resting == nil {
					sawFleetWake = true
				}
			}
			if ev.Type == "thread.delta" && ev.ThreadID == "thr-stripe-dispute" && ev.Delta != "" {
				sawDelta = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SSE events (fleet=%v delta=%v)", sawFleetWake, sawDelta)
		}
	}

	// Verify billing-api is now running and awake.
	afterM, _ := srv.fleet.Get("billing-api")
	if afterM.State != StateRunning || afterM.Resting != nil {
		t.Fatalf("expected billing-api awake and running, got %+v", afterM)
	}

	// Cancel turn cleanly.
	cancelRes := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/billing-api/threads/thr-stripe-dispute/cancel", map[string]any{})
	if cancelRes.Thread.Status != "idle" {
		t.Fatalf("expected idle after cancel, got %q", cancelRes.Thread.Status)
	}
}

func TestGitOperationsOnTempRepo(t *testing.T) {
	tmp := t.TempDir()
	runCmd := func(dir string, name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v failed: %s (%v)", name, args, out, err)
		}
	}
	runCmd(tmp, "git", "init", "-b", "main")
	runCmd(tmp, "git", "config", "user.email", "dev@example.com")
	runCmd(tmp, "git", "config", "user.name", "Dev")
	if err := os.WriteFile(filepath.Join(tmp, "hello.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(tmp, "git", "add", "hello.go")
	runCmd(tmp, "git", "commit", "-m", "initial")

	// Modify hello.go and add a binary untracked file.
	if err := os.WriteFile(filepath.Join(tmp, "hello.go"), []byte("package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hi\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "blob.bin"), []byte{0x89, 0x50, 0x4e, 0x00, 0x01}, 0o644); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Config{
		RepoRoot: tmp,
		HomeDir:  t.TempDir(),
		Demo:     false,
	})
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	gs := getJSON[GitState](t, ts.URL+"/api/v1/machines/"+local+"/git")
	if len(gs.Files) != 2 {
		t.Fatalf("expected 2 changed files, got %+v", gs.Files)
	}
	if gs.TrackedCount != 1 || gs.UntrackedCount != 1 {
		t.Fatalf("expected tracked_count=1 untracked_count=1, got tracked=%d untracked=%d", gs.TrackedCount, gs.UntrackedCount)
	}
	if len(gs.Worktrees) == 0 || gs.Worktrees[0].DirtyCount != 1 {
		t.Fatalf("expected worktree DirtyCount=1 (tracked only), got %+v", gs.Worktrees)
	}
	if gs.Files[0].Path != "hello.go" || gs.Files[1].Path != "blob.bin" {
		t.Fatalf("expected tracked file first then untracked file, got %+v", gs.Files)
	}

	diff := getJSON[GitDiffResponse](t, ts.URL+"/api/v1/machines/"+local+"/git/diff?path=hello.go")
	if diff.Binary || !strings.Contains(diff.NewContent, "fmt.Println") || !strings.Contains(diff.Unified, "+import") {
		t.Fatalf("unexpected diff response: %+v", diff)
	}

	binDiff := getJSON[GitDiffResponse](t, ts.URL+"/api/v1/machines/"+local+"/git/diff?path=blob.bin")
	if !binDiff.Binary {
		t.Fatalf("expected binary=true for blob.bin")
	}

	// Stage hello.go and commit.
	postJSON[map[string]any](t, ts.URL+"/api/v1/machines/"+local+"/git/stage", GitStageRequest{
		Worktree: tmp,
		Paths:    []string{"hello.go"},
		Action:   "stage",
	})
	commitRes := postJSON[GitCommitResponse](t, ts.URL+"/api/v1/machines/"+local+"/git/commit", GitCommitRequest{
		Worktree: tmp,
		Message:  "print greeting",
	})
	if commitRes.SHA == "" || commitRes.Summary != "print greeting" {
		t.Fatalf("unexpected commit response: %+v", commitRes)
	}

	// Fuzzy file search.
	filesRes := getJSON[struct {
		Files []string `json:"files"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/files?q=hlo")
	if len(filesRes.Files) == 0 || filesRes.Files[0] != "hello.go" {
		t.Fatalf("expected hello.go in fuzzy search, got %+v", filesRes.Files)
	}
}

func TestUnixSocketMode0600(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "run", "workspace.sock")
	ln, err := ListenUnixSocket(sockPath)
	if err != nil {
		t.Fatalf("ListenUnixSocket failed: %v", err)
	}
	defer func() { _ = ln.Close() }()

	st, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected socket mode 0600, got %04o", perm)
	}
}

func TestRFBAuthStrippingHandshake(t *testing.T) {
	password := "s3cr3t88"
	challenge := []byte("0123456789abcdef")

	// Mock guest Xvnc requiring VncAuth.
	guestSrv, guestCli := net.Pipe()
	defer func() {
		_ = guestSrv.Close()
		_ = guestCli.Close()
	}()
	go func() {
		_, _ = guestSrv.Write([]byte("RFB 003.008\n"))
		var ver [12]byte
		_, _ = io.ReadFull(guestSrv, ver[:])
		_, _ = guestSrv.Write([]byte{1, rfbSecVncAuth})
		var chosen [1]byte
		_, _ = io.ReadFull(guestSrv, chosen[:])
		_, _ = guestSrv.Write(challenge)
		var resp [16]byte
		_, _ = io.ReadFull(guestSrv, resp[:])
		want, _ := vncAuthDES(password, challenge)
		if bytes.Equal(resp[:], want) {
			_, _ = guestSrv.Write([]byte{0, 0, 0, 0})
		} else {
			_, _ = guestSrv.Write([]byte{0, 0, 0, 1})
		}
	}()

	if err := rfbAuthenticate(guestCli, password); err != nil {
		t.Fatalf("rfbAuthenticate failed: %v", err)
	}

	// Mock browser noVNC client expecting SecurityType None.
	browserSrv, browserCli := net.Pipe()
	defer func() {
		_ = browserSrv.Close()
		_ = browserCli.Close()
	}()
	errCh := make(chan error, 1)
	go func() {
		errCh <- rfbOfferNone(browserSrv)
	}()

	var ver [12]byte
	if _, err := io.ReadFull(browserCli, ver[:]); err != nil || string(ver[:]) != "RFB 003.008\n" {
		t.Fatalf("unexpected server version: %q (%v)", ver, err)
	}
	_, _ = browserCli.Write([]byte("RFB 003.008\n"))
	var sec [2]byte
	if _, err := io.ReadFull(browserCli, sec[:]); err != nil || sec[0] != 1 || sec[1] != rfbSecNone {
		t.Fatalf("expected security type None only, got %v (%v)", sec, err)
	}
	_, _ = browserCli.Write([]byte{rfbSecNone})
	var res [4]byte
	if _, err := io.ReadFull(browserCli, res[:]); err != nil || binary.BigEndian.Uint32(res[:]) != 0 {
		t.Fatalf("expected SecurityResult 0, got %v (%v)", res, err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("rfbOfferNone failed: %v", err)
	}
}

func TestParseReposeMCPJSON(t *testing.T) {
	raw := []byte(`{
		"version": 1,
		"servers": [
			{"name":"aws","from":"repose","agents":["claude","agy"],"state":"no grant","connector":"aws"},
			{"name":"github","from":"repose","agents":["claude"],"state":"grant ends 02:30 UTC","connector":"github"},
			{"name":"custom","from":"laptop","agents":["claude"],"state":"needs API_KEY","needs":["API_KEY"]}
		]
	}`)
	now := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	conns, mcps := ParseReposeMCPJSON(raw, now)
	if len(conns) != 2 || len(mcps) != 3 {
		t.Fatalf("unexpected counts: conns=%d mcps=%d", len(conns), len(mcps))
	}
	if conns[1].Connector != "github" || conns[1].Status != "live" || conns[1].ExpiresAt != "2026-12-09T02:30:00Z" {
		t.Fatalf("unexpected github connector: %+v", conns[1])
	}
	if mcps[2].Status != "needs_secret" || mcps[2].MissingSecret != "API_KEY" {
		t.Fatalf("unexpected custom mcp: %+v", mcps[2])
	}
}

func TestZeroNullSlicesInJSON(t *testing.T) {
	// 1. Direct zero-value normalizer assertions for every struct & slice type.
	directCases := map[string]any{
		"normalizeThreadDetail(zero)": normalizeThreadDetail(ThreadDetail{Turns: []Turn{{}}}),
		"normalizeTurn(zero)":         normalizeTurn(Turn{}),
		"normalizeGovernance(zero)": normalizeGovernance(MachineGovernance{
			Connectors: []ConnectorGrant{{ID: "c1"}},
			MCPServers: []MCPServerStatus{{Name: "m1"}},
		}),
		"normalizeFleet(zero)":       normalizeFleet(FleetResponse{}),
		"normalizeGit(zero)":         normalizeGit(GitState{}),
		"normalizePorts(nil)":        map[string]any{"ports": normalizePorts(nil)},
		"normalizeBrowserTabs(zero)": normalizeBrowserTabs(BrowserTabsResponse{}),
		"normalizeTerminals(nil)":    map[string]any{"windows": normalizeTerminals(nil)},
		"normalizeAgents(nil)":       map[string]any{"agents": normalizeAgents([]AgentOption{{Kind: AgentClaude}})},
	}
	for label, val := range directCases {
		raw, err := json.Marshal(val)
		if err != nil {
			t.Fatalf("%s marshal failed: %v", label, err)
		}
		assertNoNullJSON(t, label, raw)
	}

	// 2. End-to-end REST & SSE verification against a clean git repo + demo fleet.
	tmpRepo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "dev@example.com"},
		{"config", "user.name", "Dev"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = tmpRepo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmpRepo, "README.md"), []byte("# clean\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "README.md"}, {"commit", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = tmpRepo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}

	srv := NewServer(Config{
		Addr:        "127.0.0.1:4173",
		PreviewAddr: "127.0.0.1:4174",
		RepoRoot:    tmpRepo,
		HomeDir:     t.TempDir(),
		Demo:        true,
	})
	srv.fleet.wakeDelay = 40 * time.Millisecond
	srv.runner.streamStepDelay = 20 * time.Millisecond
	srv.runner.simulateLocal = true
	defer srv.Close()

	evCh, unsub := srv.broker.Subscribe()
	defer unsub()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// Collect GET endpoints across fleet, governance, git, ports, browser, terminals, agents, files, and all 3 demo threads.
	getPaths := []string{
		"/api/v1/fleet",
		"/api/v1/threads",
		"/api/v1/machines/" + local + "/threads/thr-gateway-latency",
		"/api/v1/machines/billing-api/threads/thr-stripe-dispute",
		"/api/v1/machines/prod-monitor/threads/thr-monitor-slo",
		"/api/v1/machines/" + local + "/governance",
		"/api/v1/machines/billing-api/governance",
		"/api/v1/machines/prod-monitor/governance",
		"/api/v1/machines/" + local + "/git",
		"/api/v1/machines/billing-api/git",
		"/api/v1/machines/prod-monitor/git",
		"/api/v1/machines/" + local + "/ports",
		"/api/v1/machines/billing-api/ports",
		"/api/v1/machines/prod-monitor/ports",
		"/api/v1/machines/" + local + "/browser/tabs",
		"/api/v1/machines/billing-api/browser/tabs",
		"/api/v1/machines/" + local + "/terminals",
		"/api/v1/machines/billing-api/terminals",
		"/api/v1/machines/" + local + "/agents",
		"/api/v1/machines/" + local + "/files?q=nonexistent_match_xyz",
	}
	for _, p := range getPaths {
		raw := getRaw(t, ts.URL+p)
		assertNoNullJSON(t, "GET "+p, raw)
	}

	// Verify thr-stripe-dispute has a real edit step with both modified and added lines for Myers inline diff.
	stripeRes := getJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/billing-api/threads/thr-stripe-dispute")
	foundEdit := false
	for _, st := range stripeRes.Thread.Turns[0].Steps {
		if st.Kind == "edit" && st.FilePath != "" && st.OldString != "" && st.NewString != "" && st.OldString != st.NewString {
			if strings.Contains(st.OldString, "HoldFunds(") && strings.Contains(st.NewString, "HoldFundsWithKey(") {
				foundEdit = true
			}
		}
	}
	if !foundEdit {
		t.Fatalf("expected thr-stripe-dispute to contain realistic edit step with line+word diff, got %+v", stripeRes.Thread.Turns[0].Steps)
	}

	// POST /threads -> zero null slices.
	createRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent: AgentClaude,
	})
	assertNoNullJSON(t, "POST /threads", createRaw)
	var created struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatalf("unmarshal create thread: %v", err)
	}
	newID := created.Thread.ID

	// POST /messages (send) -> zero null slices.
	sendRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads/"+newID+"/messages", SendMessageRequest{
		Text: "Check build status",
		Mode: "send",
	})
	assertNoNullJSON(t, "POST /messages send", sendRaw)

	// POST /messages (queue) -> zero null slices.
	queueRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads/"+newID+"/messages", SendMessageRequest{
		Text: "Run tests next",
		Mode: "queue",
	})
	assertNoNullJSON(t, "POST /messages queue", queueRaw)
	var queued struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(queueRaw, &queued); err != nil || len(queued.Thread.Queue) == 0 {
		t.Fatalf("expected queued message, err=%v raw=%s", err, string(queueRaw))
	}

	// DELETE /queue/{qid} -> zero null slices.
	delQReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/machines/"+local+"/threads/"+newID+"/queue/"+queued.Thread.Queue[0].ID, nil)
	delQResp, err := http.DefaultClient.Do(delQReq)
	if err != nil || delQResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE queue failed: err=%v resp=%v", err, delQResp)
	}
	delQRaw, _ := io.ReadAll(delQResp.Body)
	_ = delQResp.Body.Close()
	assertNoNullJSON(t, "DELETE /queue/{qid}", delQRaw)

	// POST /cancel -> zero null slices.
	cancelRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads/"+newID+"/cancel", map[string]any{})
	assertNoNullJSON(t, "POST /cancel", cancelRaw)

	// POST /approvals/{aid} -> zero null slices on both decision response and thread detail.
	approveRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/approvals/apr-aws-cw", ApprovalDecisionRequest{
		Decision:  "grant",
		DurationS: 7200,
		Scope:     "read-only",
	})
	assertNoNullJSON(t, "POST /approvals/apr-aws-cw", approveRaw)
	afterApproveRaw := getRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads/thr-gateway-latency")
	assertNoNullJSON(t, "GET thr-gateway-latency post-approval", afterApproveRaw)

	// Verify approval continuation turn has empty Prompt and clean SystemNote (no fake user bubble).
	var postApprove struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(afterApproveRaw, &postApprove); err != nil {
		t.Fatalf("unmarshal post-approval thread: %v", err)
	}
	if len(postApprove.Thread.Turns) != 2 {
		t.Fatalf("expected 2 turns after approval, got %d", len(postApprove.Thread.Turns))
	}
	cont := postApprove.Thread.Turns[1]
	if cont.Prompt != "" {
		t.Fatalf("expected empty Prompt on approval continuation turn, got %q", cont.Prompt)
	}
	if cont.SystemNote != "Access granted for aws (read-only · 2h)" {
		t.Fatalf("unexpected approval continuation SystemNote: %q", cont.SystemNote)
	}

	// POST /triggers/{tid}/fire -> returns {run, thread_id}, immediately GETtable with Turn 0 TriggerOrigin, broadcasts thread.updated + governance.updated.
	fireRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/triggers/trg-sentry-triage/fire", FireTriggerRequest{})
	assertNoNullJSON(t, "POST /triggers/trg-sentry-triage/fire", fireRaw)
	var fireRes FireTriggerResponse
	if err := json.Unmarshal(fireRaw, &fireRes); err != nil {
		t.Fatalf("unmarshal fire trigger: %v", err)
	}
	if fireRes.ThreadID == "" || fireRes.Run.ThreadID != fireRes.ThreadID {
		t.Fatalf("expected matching non-empty thread_id on fire response and run, got %+v", fireRes)
	}
	firedThrRaw := getRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads/"+fireRes.ThreadID)
	assertNoNullJSON(t, "GET fired trigger thread", firedThrRaw)
	var firedThr struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(firedThrRaw, &firedThr); err != nil {
		t.Fatalf("unmarshal fired thread: %v", err)
	}
	if firedThr.Thread.TriggerOrigin == nil || firedThr.Thread.TriggerOrigin.TriggerName != "sentry-regression-triage" {
		t.Fatalf("expected Turn 0 TriggerOrigin on fired thread, got %+v", firedThr.Thread.TriggerOrigin)
	}

	// Publish synthetic ports.updated + git.updated events too and validate ALL captured SSE payloads have zero :null!
	srv.broker.Publish(WorkspaceEvent{
		Type:    "ports.updated",
		Machine: local,
		Payload: map[string]any{"ports": ([]ListeningPort)(nil)},
	})
	srv.broker.Publish(WorkspaceEvent{
		Type:    "git.updated",
		Machine: local,
		Payload: GitState{},
	})

	sawFireThreadUpdated := false
	sawFireGovUpdated := false
	sawApprovalUpdated := false
	sawPortsUpdated := false
	drainDeadline := time.After(500 * time.Millisecond)
drainLoop:
	for {
		select {
		case ev := <-evCh:
			evRaw, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("marshal SSE event %s: %v", ev.Type, err)
			}
			assertNoNullJSON(t, "SSE "+ev.Type, evRaw)
			if ev.Type == "thread.updated" && ev.ThreadID == fireRes.ThreadID {
				sawFireThreadUpdated = true
			}
			if ev.Type == "governance.updated" && ev.Machine == local {
				if gov, ok := ev.Payload.(MachineGovernance); ok {
					for _, r := range gov.TriggerRuns {
						if r.ThreadID == fireRes.ThreadID {
							sawFireGovUpdated = true
						}
					}
				}
			}
			if ev.Type == "approval.updated" {
				sawApprovalUpdated = true
			}
			if ev.Type == "ports.updated" {
				sawPortsUpdated = true
			}
			if sawFireThreadUpdated && sawFireGovUpdated && sawApprovalUpdated && sawPortsUpdated {
				break drainLoop
			}
		case <-drainDeadline:
			break drainLoop
		}
	}
	if !sawFireThreadUpdated || !sawFireGovUpdated {
		t.Fatalf("expected SSE thread.updated (%v) and governance.updated (%v) for fired trigger %s", sawFireThreadUpdated, sawFireGovUpdated, fireRes.ThreadID)
	}
	if !sawApprovalUpdated || !sawPortsUpdated {
		t.Fatalf("expected SSE approval.updated (%v) and ports.updated (%v)", sawApprovalUpdated, sawPortsUpdated)
	}
}

func TestIsWorkspaceSelfPort(t *testing.T) {
	// Real apps/web dir in this checkout contains src/routes/workspace.
	tmpWeb := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpWeb, "src", "routes", "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		port  int
		proc  string
		cmd   string
		cwd   string
		title string
		want  bool
	}{
		{
			name: "workspace vite on 5173 in kanali apps/web",
			port: 5173,
			proc: "node",
			cmd:  "node /home/dev/kanali-workspace/apps/web/node_modules/.bin/vite dev --port 5173",
			cwd:  "/home/dev/kanali-workspace/apps/web",
			want: true,
		},
		{
			name: "workspace vite on arbitrary port when src/routes/workspace exists",
			port: 5179,
			proc: "node",
			cmd:  "node ./node_modules/.bin/vite dev",
			cwd:  tmpWeb,
			want: true,
		},
		{
			name:  "repose title on 5173 without cwd",
			port:  5173,
			proc:  "node",
			cmd:   "node server.js",
			cwd:   "",
			title: "repose",
			want:  true,
		},
		{
			name:  "repose landing title on 5173",
			port:  5173,
			proc:  "node",
			cmd:   "vite",
			cwd:   "",
			title: "repose: sandboxes for your coding agents",
			want:  true,
		},
		{
			name:  "user python server on 8765 with repose end cards title",
			port:  8765,
			proc:  "python3",
			cmd:   "python3 -m http.server 8765",
			cwd:   "/home/dev/endcards",
			title: "repose end cards",
			want:  false,
		},
		{
			name:  "user vite app on 5173 in unrelated project",
			port:  5173,
			proc:  "node",
			cmd:   "node /home/dev/todo-app/node_modules/.bin/vite",
			cwd:   "/home/dev/todo-app",
			title: "Todo App",
			want:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isWorkspaceSelfPort(tc.port, tc.proc, tc.cmd, tc.cwd, tc.title); got != tc.want {
				t.Fatalf("isWorkspaceSelfPort(%d, %q, %q, %q, %q) = %v, want %v", tc.port, tc.proc, tc.cmd, tc.cwd, tc.title, got, tc.want)
			}
		})
	}
}

func TestTrackedVsUntrackedCountsWithManyUntracked(t *testing.T) {
	tmp := t.TempDir()
	runCmd := func(dir, name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v failed: %s (%v)", name, args, out, err)
		}
	}
	runCmd(tmp, "git", "init", "-b", "main")
	runCmd(tmp, "git", "config", "user.email", "dev@example.com")
	runCmd(tmp, "git", "config", "user.name", "Dev")
	if err := os.WriteFile(filepath.Join(tmp, "z_tracked.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(tmp, "git", "add", "z_tracked.go")
	runCmd(tmp, "git", "commit", "-m", "initial")

	// Modify 1 tracked file whose name sorts after many untracked files.
	if err := os.WriteFile(filepath.Join(tmp, "z_tracked.go"), []byte("package main\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		name := filepath.Join(tmp, "a_untracked_"+strconv.Itoa(i)+".txt")
		if err := os.WriteFile(name, []byte("scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	srv := NewServer(Config{
		RepoRoot: tmp,
		HomeDir:  t.TempDir(),
		Demo:     false,
	})
	defer srv.Close()

	gs := srv.GetGitState(t.Context(), srv.fleet.LocalSlug(), "")
	if gs.TrackedCount != 1 {
		t.Fatalf("expected tracked_count=1, got %d", gs.TrackedCount)
	}
	if gs.UntrackedCount != 12 {
		t.Fatalf("expected untracked_count=12, got %d", gs.UntrackedCount)
	}
	if len(gs.Worktrees) != 1 || gs.Worktrees[0].DirtyCount != 1 {
		t.Fatalf("expected worktree DirtyCount=1 (tracked only), got %+v", gs.Worktrees)
	}
	if len(gs.Files) != 13 {
		t.Fatalf("expected all 13 files returned, got %d", len(gs.Files))
	}
	if gs.Files[0].Path != "z_tracked.go" || gs.Files[0].Status != "M" {
		t.Fatalf("expected tracked file first, got %+v", gs.Files[0])
	}
}

func TestBillingAPIDiffStatsConsistency(t *testing.T) {
	srv := newTestServer(t, true)
	defer srv.Close()

	gs := srv.GetGitState(t.Context(), "billing-api", "")
	if gs.TrackedCount != 2 || gs.UntrackedCount != 0 {
		t.Fatalf("expected billing-api tracked=2 untracked=0, got %+v", gs)
	}
	if len(gs.Files) != 2 {
		t.Fatalf("expected 2 billing-api files, got %+v", gs.Files)
	}

	totalAdd, totalDel := 0, 0
	for _, f := range gs.Files {
		diff, err := srv.GetGitDiff(t.Context(), "billing-api", "", f.Path, false)
		if err != nil {
			t.Fatalf("GetGitDiff(%s): %v", f.Path, err)
		}
		uAdd, uDel := countUnifiedStats(diff.Unified)
		if f.Additions != diff.Additions || f.Deletions != diff.Deletions {
			t.Fatalf("%s mismatch between file list (+%d -%d) and diff response (+%d -%d)",
				f.Path, f.Additions, f.Deletions, diff.Additions, diff.Deletions)
		}
		if diff.Additions != uAdd || diff.Deletions != uDel {
			t.Fatalf("%s mismatch between diff fields (+%d -%d) and unified lines (+%d -%d)",
				f.Path, diff.Additions, diff.Deletions, uAdd, uDel)
		}
		totalAdd += f.Additions
		totalDel += f.Deletions
	}
	if gs.Files[0].Additions != 14 || gs.Files[0].Deletions != 2 {
		t.Fatalf("expected dispute_handler.go +14 -2, got +%d -%d", gs.Files[0].Additions, gs.Files[0].Deletions)
	}
	if gs.Files[1].Additions != 14 || gs.Files[1].Deletions != 0 {
		t.Fatalf("expected dispute_handler_test.go +14 -0, got +%d -%d", gs.Files[1].Additions, gs.Files[1].Deletions)
	}

	thr, err := srv.runner.GetThread(t.Context(), "billing-api", "thr-stripe-dispute")
	if err != nil {
		t.Fatalf("GetThread thr-stripe-dispute: %v", err)
	}
	if thr.DiffAdditions != totalAdd || thr.DiffDeletions != totalDel || totalAdd != 28 || totalDel != 2 {
		t.Fatalf("expected thread summary +28 -2 matching files, got +%d -%d (files +%d -%d)",
			thr.DiffAdditions, thr.DiffDeletions, totalAdd, totalDel)
	}
	for _, st := range thr.Turns[0].Steps {
		if st.Kind == "edit" && st.FilePath == "internal/stripe/dispute_handler.go" {
			eAdd, eDel := estimateEditLines(st.OldString, st.NewString)
			if eAdd != 14 || eDel != 2 {
				t.Fatalf("expected worklog edit step +14 -2, got +%d -%d", eAdd, eDel)
			}
		}
	}
}

func TestSmartFileSearchRanking(t *testing.T) {
	files := []string{
		".agents/skills/anatomy/assets/hero.webp",
		".agents/skills/anatomy/SKILL.md",
		".claude/settings.json",
		".github/workflows/ci.yml",
		"apps/web/src/routes/workspace/+page.svelte",
		"apps/web/static/logo.png",
		"cmd/repose-workspace/main.go",
		"docs/DESIGN.md",
		"internal/workspace/server.go",
		"packages/ui/button.ts",
		"README.md",
	}

	// Empty query must skip .agents/skills/*/assets/ and binary/media files and rank source files first.
	empty := fuzzyFilterFiles(files, "", 10)
	for _, p := range empty {
		if strings.HasSuffix(p, ".webp") || strings.HasSuffix(p, ".png") || strings.Contains(p, "/assets/") {
			t.Fatalf("empty query must skip binary/skill-asset file %q, got %+v", p, empty)
		}
	}
	if len(empty) < 5 {
		t.Fatalf("expected source files in empty query, got %+v", empty)
	}
	// Top results should be real source directories (apps/, cmd/, internal/, packages/) before docs/ and dotfiles.
	for i := 0; i < 4; i++ {
		if strings.HasPrefix(empty[i], ".") {
			t.Fatalf("expected source file at rank %d, got dotfile %q (all=%+v)", i, empty[i], empty)
		}
	}
	// Dotfiles should be ranked after docs/ and README.md.
	dotIdx := -1
	docIdx := -1
	for i, p := range empty {
		if strings.HasPrefix(p, ".") && dotIdx == -1 {
			dotIdx = i
		}
		if p == "docs/DESIGN.md" {
			docIdx = i
		}
	}
	if docIdx == -1 || (dotIdx != -1 && dotIdx < docIdx) {
		t.Fatalf("expected docs/DESIGN.md ahead of dotfiles, got %+v", empty)
	}

	// Non-empty query ranks source files ahead of dotfiles/binaries.
	qMatch := fuzzyFilterFiles([]string{
		".agents/skills/anatomy/assets/server.png",
		".claude/server.json",
		"internal/workspace/server.go",
	}, "server", 10)
	if len(qMatch) == 0 || qMatch[0] != "internal/workspace/server.go" {
		t.Fatalf("expected internal/workspace/server.go first for 'server', got %+v", qMatch)
	}

	// Explicit search for a dotfile or binary asset still finds it.
	dotMatch := fuzzyFilterFiles(files, "ci.yml", 10)
	if len(dotMatch) == 0 || dotMatch[0] != ".github/workflows/ci.yml" {
		t.Fatalf("expected explicit search to find .github/workflows/ci.yml, got %+v", dotMatch)
	}
	imgMatch := fuzzyFilterFiles(files, "logo.png", 10)
	if len(imgMatch) == 0 || imgMatch[0] != "apps/web/static/logo.png" {
		t.Fatalf("expected explicit search to find apps/web/static/logo.png, got %+v", imgMatch)
	}
}

func TestZeroEllipsisPlaceholderRepliesAndDedupeTitles(t *testing.T) {
	wts := []Worktree{
		{Path: "/home/dev/demo-repo", Name: "demo-repo", Branch: "main", IsPrimary: true},
	}

	// 1. Agy tool-only turn with literal "..." must yield empty AssistantMD (never "...").
	agyJSONL := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-09T00:00:01Z","content":"Command Working Directory: /home/dev/demo-repo\n<USER_REQUEST>Check status</USER_REQUEST>"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:02Z","model":"gemini-4-neon-high","input_tokens":6400,"output_tokens":5700,"content":"...","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"git status\""}}]}`,
		`{"step_index":3,"type":"GENERIC","status":"OK","content":"clean"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:04Z","model":"gemini-4-neon-high","input_tokens":6400,"output_tokens":10,"content":"..."}`,
	}, "\n")
	agy, err := ParseAgyTranscript(strings.NewReader(agyJSONL), "agy-ellipsis", "demo", "/home/dev", wts, "/home/dev/demo-repo", false)
	if err != nil {
		t.Fatalf("ParseAgyTranscript failed: %v", err)
	}
	if len(agy.Turns) != 1 || agy.Turns[0].AssistantMD != "" {
		t.Fatalf("expected empty AssistantMD for tool-only '...' turn, got %q", agy.Turns[0].AssistantMD)
	}

	// 2. Claude turn with "..." followed by real prose must strip "..." and keep real prose.
	claudeJSONL := strings.Join([]string{
		`{"type":"user","cwd":"/home/dev/demo-repo","timestamp":"2026-12-09T00:00:01Z","uuid":"u1","message":{"role":"user","content":"Check tests"}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:02Z","uuid":"a1","message":{"id":"m1","model":"claude-sonnet-4-6","content":[{"type":"text","text":"..."}]}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:03Z","uuid":"a2","message":{"id":"m2","model":"claude-sonnet-4-6","content":[{"type":"text","text":"All tests pass."}]}}`,
	}, "\n")
	cl, err := ParseClaudeTranscript(strings.NewReader(claudeJSONL), "cl-ellipsis", "demo", "/home/dev", "", wts, "/home/dev/demo-repo", false)
	if err != nil {
		t.Fatalf("ParseClaudeTranscript failed: %v", err)
	}
	if len(cl.Turns) != 1 || cl.Turns[0].AssistantMD != "All tests pass." {
		t.Fatalf("expected only real prose without '...', got %q", cl.Turns[0].AssistantMD)
	}

	// 3. Deduplicating 12 identical idle zero-diff "First responder skill" threads keeps at most 2 and disambiguates them.
	baseTime := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	summaries := make([]ThreadSummary, 0, 14)
	for i := 0; i < 12; i++ {
		summaries = append(summaries, ThreadSummary{
			ID:        "thr-fr-" + strconv.Itoa(i),
			Title:     "First responder skill",
			Status:    "idle",
			Bucket:    BucketReady,
			UpdatedAt: baseTime.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339),
		})
	}
	// Also include an edited thread with a repeated title that must never be dropped.
	summaries = append(summaries, ThreadSummary{
		ID:            "thr-fr-edited",
		Title:         "First responder skill",
		Status:        "idle",
		Bucket:        BucketReady,
		DiffAdditions: 15,
		UpdatedAt:     baseTime.Add(-20 * time.Hour).Format(time.RFC3339),
	})
	summaries = append(summaries, ThreadSummary{
		ID:        "thr-other",
		Title:     "Unique session",
		Status:    "idle",
		Bucket:    BucketReady,
		UpdatedAt: baseTime.Format(time.RFC3339),
	})

	deduped := dedupeLocalSummaries(summaries)
	// Should keep 2 idle zero-diff + 1 edited + 1 unique = 4 total (dropped 10 noisy duplicates).
	if len(deduped) != 4 {
		t.Fatalf("expected 4 summaries after dedupe, got %d: %+v", len(deduped), deduped)
	}
	seenTitles := make(map[string]bool)
	for _, s := range deduped {
		if seenTitles[s.Title] {
			t.Fatalf("expected disambiguated unique titles after dedupe, saw duplicate %q in %+v", s.Title, deduped)
		}
		seenTitles[s.Title] = true
	}
}

func TestConnectorCoherenceBrokenMCP(t *testing.T) {
	raw := []byte(`{
		"version": 1,
		"servers": [
			{"name":"aws","from":"repose","agents":["claude"],"state":"no grant","connector":"aws"},
			{"name":"coolify-personal","from":"repose","agents":["claude","agy"],"state":"broken: replace it at https://repose.run/connectors","connector":"coolify-personal"},
			{"name":"github","from":"repose","agents":["claude"],"state":"grant live","connector":"github"}
		]
	}`)
	now := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	conns, mcps := ParseReposeMCPJSON(raw, now)

	// Re-running syncMCPWithConnectors must preserve broken -> error + Reconnect required (never overwrite with needs_grant!).
	syncMCPWithConnectors(mcps, conns)

	var coolifyConn ConnectorGrant
	for _, c := range conns {
		if c.Connector == "coolify-personal" {
			coolifyConn = c
		}
	}
	if coolifyConn.Health != "broken" || coolifyConn.Status != "none" {
		t.Fatalf("expected coolify-personal connector health=broken status=none, got %+v", coolifyConn)
	}

	var coolifyMCP MCPServerStatus
	for _, m := range mcps {
		if m.Name == "coolify-personal" {
			coolifyMCP = m
		}
	}
	if coolifyMCP.Status != "error" || coolifyMCP.Note != "Reconnect required" {
		t.Fatalf("expected coolify-personal MCP status=error note='Reconnect required', got %+v", coolifyMCP)
	}
}

func TestCreateMachineAndRefresh(t *testing.T) {
	srv := newTestServer(t, true)
	srv.fleet.startDelay = 50 * time.Millisecond
	defer srv.Close()

	evCh, unsub := srv.broker.Subscribe()
	defer unsub()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Invalid slugs and sizes return 400.
	for _, bad := range []CreateMachineRequest{
		{Name: "a"},
		{Name: "UPPER-case"},
		{Name: "-leading-hyphen"},
		{Name: "bad_underscore"},
		{Name: "valid-slug", Size: "mega"},
	} {
		enc, _ := json.Marshal(bad)
		resp, err := http.Post(ts.URL+"/api/v1/machines", "application/json", bytes.NewReader(enc))
		if err != nil {
			t.Fatalf("POST /machines failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for %+v, got %d", bad, resp.StatusCode)
		}
	}

	// Valid creation returns 201 starting -> transitions to running via SSE.
	enc, _ := json.Marshal(CreateMachineRequest{
		Name: "staging-api",
		Size: "large",
		Repo: "/home/dev/staging-api",
	})
	resp, err := http.Post(ts.URL+"/api/v1/machines", "application/json", bytes.NewReader(enc))
	if err != nil {
		t.Fatalf("POST /machines: %v", err)
	}
	rawCreate, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", resp.StatusCode, string(rawCreate))
	}
	assertNoNullJSON(t, "POST /machines", rawCreate)

	var created struct {
		Machine Machine `json:"machine"`
	}
	if err := json.Unmarshal(rawCreate, &created); err != nil {
		t.Fatalf("decode created machine: %v", err)
	}
	if created.Machine.Slug != "staging-api" || created.Machine.State != StateStarting || created.Machine.Size != "large" {
		t.Fatalf("unexpected created machine: %+v", created.Machine)
	}

	// Duplicate slug rejected with 409 Conflict.
	dupResp, err := http.Post(ts.URL+"/api/v1/machines", "application/json", bytes.NewReader(enc))
	if err != nil {
		t.Fatalf("POST duplicate /machines: %v", err)
	}
	_ = dupResp.Body.Close()
	if dupResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on duplicate slug, got %d", dupResp.StatusCode)
	}

	// Wait for SSE fleet.updated transitioning staging-api -> running.
	deadline := time.After(2 * time.Second)
	becameRunning := false
	for !becameRunning {
		select {
		case ev := <-evCh:
			if ev.Type == "fleet.updated" {
				if cur, ok := srv.fleet.Get("staging-api"); ok && cur.State == StateRunning {
					becameRunning = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for staging-api to reach running")
		}
	}

	// Governance & git state initialized cleanly; remote machine returns empty ports & unavailable browser with reason.
	gov := getJSON[MachineGovernance](t, ts.URL+"/api/v1/machines/staging-api/governance")
	if len(gov.Connectors) == 0 || len(gov.Snapshots) == 0 {
		t.Fatalf("expected initialized governance for staging-api, got %+v", gov)
	}
	gs := getJSON[GitState](t, ts.URL+"/api/v1/machines/staging-api/git")
	if gs.ActiveWorktree != "/home/dev/staging-api" {
		t.Fatalf("expected git worktree /home/dev/staging-api, got %+v", gs)
	}
	ports := getJSON[struct {
		Ports []ListeningPort `json:"ports"`
	}](t, ts.URL+"/api/v1/machines/staging-api/ports")
	if len(ports.Ports) != 0 {
		t.Fatalf("expected empty ports for remote machine, got %+v", ports.Ports)
	}
	tabs := getJSON[BrowserTabsResponse](t, ts.URL+"/api/v1/machines/staging-api/browser/tabs")
	if tabs.Available || tabs.Reason == "" {
		t.Fatalf("expected unavailable browser with reason on remote machine, got %+v", tabs)
	}

	// POST /api/v1/refresh invalidates caches, publishes fleet.updated + ports.updated, returns { ok, machines, threads }.
	refRaw := postRaw(t, ts.URL+"/api/v1/refresh", map[string]any{})
	assertNoNullJSON(t, "POST /refresh", refRaw)
	var refRes struct {
		OK       bool            `json:"ok"`
		Machines []Machine       `json:"machines"`
		Threads  []ThreadSummary `json:"threads"`
	}
	if err := json.Unmarshal(refRaw, &refRes); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if !refRes.OK || len(refRes.Machines) < 2 {
		t.Fatalf("unexpected refresh response: %+v", refRes)
	}
	sawFleet, sawPorts := false, false
	refDeadline := time.After(500 * time.Millisecond)
	for !sawFleet || !sawPorts {
		select {
		case ev := <-evCh:
			if ev.Type == "fleet.updated" {
				sawFleet = true
			}
			if ev.Type == "ports.updated" {
				sawPorts = true
			}
		case <-refDeadline:
			t.Fatalf("expected refresh SSE fleet.updated (%v) and ports.updated (%v)", sawFleet, sawPorts)
		}
	}
}

func TestThreadForkRenameAndDelete(t *testing.T) {
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	threadsDir := filepath.Join(homeDir, ".repose", "workspace-threads")

	// External non-workspace CLI transcript on disk must NOT appear in Workspace.
	claudeDir := filepath.Join(homeDir, ".claude", "projects", "-tmp-repo")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "external-cli-sess.jsonl"), []byte(
		`{"type":"user","cwd":"`+repoDir+`","timestamp":"2026-12-09T00:00:01Z","uuid":"u1","message":{"role":"user","content":"Terminal session"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed a persisted Workspace thread with 2 turns.
	diskID := "thr-saved1"
	store := NewThreadStore(threadsDir)
	seeded := ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        diskID,
			Machine:   "local",
			Title:     "First turn question",
			Agent:     AgentClaude,
			Model:     "claude-sonnet-4-6",
			Worktree:  repoDir,
			Branch:    "main",
			Bucket:    BucketReady,
			Status:    "idle",
			TurnCount: 2,
			UpdatedAt: "2026-12-09T00:00:04Z",
		},
		Turns: []Turn{
			{ID: "t1", Index: 0, Prompt: "First turn question", AssistantMD: "First turn answer", CreatedAt: "2026-12-09T00:00:01Z"},
			{ID: "t2", Index: 1, Prompt: "Second turn question", AssistantMD: "Second turn answer", CreatedAt: "2026-12-09T00:00:03Z"},
		},
	}
	if err := store.SaveThread(persistedThreadRecord{Detail: seeded}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex([]ThreadSummary{seeded.ThreadSummary}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Config{
		RepoRoot:   repoDir,
		HomeDir:    homeDir,
		ThreadsDir: threadsDir,
		Demo:       false,
	})
	srv.runner.simulateLocal = true
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// Confirm non-workspace external CLI transcript is excluded from ListThreads.
	initialList := getJSON[struct {
		Threads []ThreadSummary `json:"threads"`
	}](t, ts.URL+"/api/v1/threads")
	for _, th := range initialList.Threads {
		if th.ID == "external-cli-sess" {
			t.Fatalf("external non-workspace transcript leaked into ListThreads: %+v", th)
		}
	}

	// 1. Fork at turn_index: 0 -> clones only Turn 0 into "<orig> (branch)".
	turnZero := 0
	forkRaw := postRaw(t, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID+"/fork", ForkThreadRequest{
		TurnIndex: &turnZero,
	})
	assertNoNullJSON(t, "POST /fork", forkRaw)
	var forked struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(forkRaw, &forked); err != nil {
		t.Fatalf("decode fork: %v", err)
	}
	if forked.Thread.ID == diskID || forked.Thread.Title != "First turn question (branch)" {
		t.Fatalf("unexpected forked thread metadata: %+v", forked.Thread.ThreadSummary)
	}
	if len(forked.Thread.Turns) != 1 || forked.Thread.Turns[0].Prompt != "First turn question" {
		t.Fatalf("expected 1 cloned turn, got %+v", forked.Thread.Turns)
	}

	// Fork with empty body defaults to cloning all turns.
	forkAll := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID+"/fork", map[string]any{})
	if len(forkAll.Thread.Turns) != 2 {
		t.Fatalf("expected all 2 turns cloned by default, got %d", len(forkAll.Thread.Turns))
	}

	// 2. Rename both disk thread and managed forked thread via PATCH title.
	renameReq := func(id, title string) *http.Response {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"title": title})
		req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/threads/"+id, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PATCH %s: %v", id, err)
		}
		return resp
	}
	// Empty title rejected with 400.
	badResp := renameReq(diskID, "   ")
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty title, got %d", badResp.StatusCode)
	}
	// Valid rename persists across GetThread & ListThreads even for disk thread!
	okResp := renameReq(diskID, "  Renamed Disk Thread  ")
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on rename, got %d", okResp.StatusCode)
	}
	reloaded := getJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID)
	if reloaded.Thread.Title != "Renamed Disk Thread" {
		t.Fatalf("expected persisted renamed title on disk thread, got %q", reloaded.Thread.Title)
	}

	// 3. Delete disk thread -> removed from ListThreads and 404 on GetThread.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE thread failed: err=%v resp=%v", err, delResp)
	}
	_ = delResp.Body.Close()

	list := getJSON[struct {
		Threads []ThreadSummary `json:"threads"`
	}](t, ts.URL+"/api/v1/threads")
	for _, th := range list.Threads {
		if th.ID == diskID {
			t.Fatalf("deleted disk thread still appeared in ListThreads")
		}
	}
	getDeleted, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/threads/" + diskID)
	if err != nil {
		t.Fatalf("GET deleted thread: %v", err)
	}
	_ = getDeleted.Body.Close()
	if getDeleted.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for deleted thread, got %d", getDeleted.StatusCode)
	}
}

func TestRealLocalCLIDispatchEvenInDemoMode(t *testing.T) {
	binDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "claude-args.log")

	// Fake `claude` binary emitting real stream-json NDJSON with session_id, Edit tool_use/tool_result, assistant text, and real usage.
	claudeScript := `#!/usr/bin/env bash
set -euo pipefail
IFS= read -r first_line || true
printf '===CALL===\n%s %s\n' "$*" "$first_line" >> "` + argsLog + `"
echo '{"type":"system","subtype":"init","session_id":"claude-real-sess-99"}'
echo '{"type":"assistant","session_id":"claude-real-sess-99","message":{"id":"msg_1","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"tu_1","name":"Edit","input":{"file_path":"internal/workspace/server.go","old_string":"oldCall()","new_string":"newCall()\nfixed()"}}],"usage":{"input_tokens":2000,"cache_creation_input_tokens":500,"cache_read_input_tokens":40000,"output_tokens":120}}}'
echo '{"type":"user","session_id":"claude-real-sess-99","message":{"content":[{"type":"tool_result","tool_use_id":"tu_1","content":"Edited cleanly"}]}}'
echo '{"type":"assistant","session_id":"claude-real-sess-99","message":{"id":"msg_2","model":"claude-sonnet-4-6","content":[{"type":"text","text":"REAL_CLAUDE_REPLY_OK"}],"usage":{"input_tokens":1500,"cache_creation_input_tokens":1000,"cache_read_input_tokens":40000,"output_tokens":190}}}'
echo '{"type":"result","session_id":"claude-real-sess-99","result":"REAL_CLAUDE_REPLY_OK"}'
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(claudeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake `agy` binary streaming stdout.
	agyScript := `#!/usr/bin/env bash
printf 'REAL_AGY_REPLY: %s' "$*"
`
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(agyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake `codex` binary exiting non-zero with stderr.
	codexScript := `#!/usr/bin/env bash
echo "codex auth token expired" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(codexScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	// IMPORTANT: Demo: true — local machine must STILL dispatch to real CLIs!
	srv := NewServer(Config{
		RepoRoot: t.TempDir(),
		HomeDir:  t.TempDir(),
		Demo:     true,
	})
	defer srv.Close()
	srv.runner.titleExecFn = noTitle

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	waitThreadSettled := func(id string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			res := getJSON[struct {
				Thread ThreadDetail `json:"thread"`
			}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+id)
			if res.Thread.Status != "working" {
				return res.Thread
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for thread %s to finish", id)
		return ThreadDetail{}
	}

	// 1. Claude with plan mode + mentions on CreateThread -> real NDJSON steps, real tokens, session_id captured!
	cRes := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:      AgentClaude,
		Model:      "claude-sonnet-4-6",
		AccessMode: AccessPlan,
		Prompt:     "Inspect server.go",
		Mentions:   []string{"internal/workspace/server.go"},
	})
	done1 := waitThreadSettled(cRes.Thread.ID)
	if done1.Status != "idle" || len(done1.Turns) != 1 {
		t.Fatalf("expected completed idle claude thread, got status=%q turns=%d", done1.Status, len(done1.Turns))
	}
	t1 := done1.Turns[0]
	if !strings.Contains(t1.AssistantMD, "REAL_CLAUDE_REPLY_OK") {
		t.Fatalf("expected real claude output, got %q", t1.AssistantMD)
	}
	if len(t1.Steps) != 1 || t1.Steps[0].Kind != "edit" || t1.Steps[0].OldString != "oldCall()" || t1.Steps[0].NewString != "newCall()\nfixed()" || t1.Steps[0].Status != "ok" {
		t.Fatalf("expected parsed Edit tool step with old/new strings, got %+v", t1.Steps)
	}
	if t1.ContextTokens != 42500 || t1.OutputTokens != 310 {
		t.Fatalf("expected real usage ctx=42500 out=310 (not fake 18400/540), got ctx=%d out=%d", t1.ContextTokens, t1.OutputTokens)
	}

	// 2. Turn 2 on same Claude thread must pass --resume claude-real-sess-99!
	postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+cRes.Thread.ID+"/messages", SendMessageRequest{
		Text: "Follow-up turn",
		Mode: "send",
	})
	_ = waitThreadSettled(cRes.Thread.ID)

	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read claude args log: %v", err)
	}
	calls := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(rawArgs)), "===CALL===\n"), "\n===CALL===\n")
	if len(calls) < 2 {
		t.Fatalf("expected 2 claude invocations, got %q", string(rawArgs))
	}
	if !strings.Contains(calls[0], "--permission-mode plan") || !strings.Contains(calls[0], "--model claude-sonnet-4-6") || !strings.Contains(calls[0], "internal/workspace/server.go") {
		t.Fatalf("turn 1 missing expected flags/mentions: %q", calls[0])
	}
	if !strings.Contains(calls[1], "--resume claude-real-sess-99") {
		t.Fatalf("turn 2 missing --resume claude-real-sess-99: %q", calls[1])
	}

	// 3. Agy thread dispatches to real agy binary (not claude!).
	aRes := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentAgy,
		Model:  "gemini-3-pro", // placeholder model omitted safely
		Prompt: "Hello agy",
	})
	doneAgy := waitThreadSettled(aRes.Thread.ID)
	if doneAgy.Status != "idle" || !strings.Contains(doneAgy.Turns[0].AssistantMD, "REAL_AGY_REPLY:") || !strings.Contains(doneAgy.Turns[0].AssistantMD, "--disable-slash-commands") {
		t.Fatalf("expected real agy output, got status=%q md=%q", doneAgy.Status, doneAgy.Turns[0].AssistantMD)
	}

	// 4. Failing codex CLI surfaces real stderr error cleanly on status: "error".
	cxRes := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentCodex,
		Prompt: "Run check",
	})
	doneCx := waitThreadSettled(cxRes.Thread.ID)
	if doneCx.Status != "error" || !strings.Contains(doneCx.Turns[0].AssistantMD, "codex auth token expired") {
		t.Fatalf("expected error status with stderr message, got status=%q line=%q md=%q", doneCx.Status, doneCx.StatusLine, doneCx.Turns[0].AssistantMD)
	}
}

func TestSendMessageDoesNotTrapActiveDiskThread(t *testing.T) {
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	threadsDir := filepath.Join(homeDir, ".repose", "workspace-threads")

	// Seed a persisted Workspace thread that was left in status="working" / streaming=true
	// across a daemon crash or restart.
	diskID := "thr-crashed1"
	store := NewThreadStore(threadsDir)
	seeded := ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        diskID,
			Machine:   "local",
			Title:     "Interrupted mid-turn",
			Agent:     AgentClaude,
			Model:     "claude-sonnet-4-6",
			Worktree:  repoDir,
			Branch:    "main",
			Bucket:    BucketActive,
			Status:    "working",
			TurnCount: 1,
			UpdatedAt: "2026-12-09T00:00:02Z",
		},
		Turns: []Turn{
			{ID: "t1", Index: 0, Prompt: "Working before restart", AssistantMD: "Partial output", Streaming: true, CreatedAt: "2026-12-09T00:00:01Z"},
		},
	}
	if err := store.SaveThread(persistedThreadRecord{Detail: seeded}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex([]ThreadSummary{seeded.ThreadSummary}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Config{
		RepoRoot:   repoDir,
		HomeDir:    homeDir,
		ThreadsDir: threadsDir,
		Demo:       false,
	})
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 10 * time.Millisecond
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// Confirm startup reconciliation cleared the crashed working/streaming state back to idle.
	before := getJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID)
	if before.Thread.Status != "idle" || before.Thread.Turns[0].Streaming {
		t.Fatalf("expected crashed thread reconciled to idle/non-streaming, got status=%q streaming=%v", before.Thread.Status, before.Thread.Turns[0].Streaming)
	}

	// Send a message (even with mode: "queue" as a stale UI might send!) -> because r.active[k] == nil,
	// it MUST dispatch immediately instead of trapping forever in UP NEXT (1)!
	after := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID+"/messages", SendMessageRequest{
		Text: "What branch are we on?",
		Mode: "queue",
	})
	if len(after.Thread.Queue) != 0 {
		t.Fatalf("expected message to dispatch immediately (queue len 0), got stranded queue: %+v", after.Thread.Queue)
	}
	if len(after.Thread.Turns) != 2 || after.Thread.Turns[1].Prompt != "What branch are we on?" {
		t.Fatalf("expected Turn 2 dispatched immediately, got %+v", after.Thread.Turns)
	}

	// Wait for turn to finish and settle cleanly back to idle.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur := getJSON[struct {
			Thread ThreadDetail `json:"thread"`
		}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+diskID)
		if cur.Thread.Status == "idle" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected active disk thread to complete and return to idle")
}

func TestEdgeCasesLocalGuardNeedsYouSumRemoteSafetyAndTitleHygiene(t *testing.T) {
	srv := newTestServer(t, true)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// 1. Local machine cannot be stopped, frozen, or paused; keep_awake succeeds.
	for _, action := range []string{"stop", "freeze", "pause"} {
		b, _ := json.Marshal(LifecycleRequest{Action: action})
		resp, err := http.Post(ts.URL+"/api/v1/machines/"+local+"/lifecycle", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatalf("lifecycle %s: %v", action, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "cannot stop the machine currently serving this workspace") {
			t.Fatalf("expected 400 local stop guard for %s, got %d: %s", action, resp.StatusCode, string(body))
		}
	}
	ka := true
	kaRes := postJSON[struct {
		Machine Machine `json:"machine"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/lifecycle", LifecycleRequest{Action: "keep_awake", KeepAwake: &ka})
	if !kaRes.Machine.KeepAwake {
		t.Fatalf("expected keep_awake=true on local machine")
	}

	// 2. needs_you_count sums across multiple machines (never max!).
	srv.gov.mu.Lock()
	srv.gov.machines["billing-api"].approvals = append(srv.gov.machines["billing-api"].approvals, PendingApproval{
		ID:        "apr-billing-aws",
		Machine:   "billing-api",
		ThreadID:  "thr-stripe-dispute",
		Kind:      "connector_grant",
		Connector: "aws",
		Status:    "pending",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	srv.gov.mu.Unlock()

	fleet := getJSON[FleetResponse](t, ts.URL+"/api/v1/fleet")
	if fleet.NeedsYouCount != 2 {
		t.Fatalf("expected needs_you_count=2 (sum across local + billing-api), got %d", fleet.NeedsYouCount)
	}

	// 3. Remote demo machine (billing-api) returns empty ports, rejects preview mint, and returns browser reason.
	bPorts := getJSON[struct {
		Ports []ListeningPort `json:"ports"`
	}](t, ts.URL+"/api/v1/machines/billing-api/ports")
	if len(bPorts.Ports) != 0 {
		t.Fatalf("expected 0 ports on remote demo billing-api, got %+v", bPorts.Ports)
	}
	mintBody, _ := json.Marshal(PreviewMintRequest{Port: 8080})
	mintResp, err := http.Post(ts.URL+"/api/v1/machines/billing-api/preview/mint", "application/json", bytes.NewReader(mintBody))
	if err != nil {
		t.Fatalf("POST preview/mint: %v", err)
	}
	_ = mintResp.Body.Close()
	if mintResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on preview mint for remote demo machine, got %d", mintResp.StatusCode)
	}
	bTabs := getJSON[BrowserTabsResponse](t, ts.URL+"/api/v1/machines/billing-api/browser/tabs")
	if bTabs.Available || bTabs.Reason != "Machine browser is available on connected live machines" {
		t.Fatalf("unexpected remote browser tabs response: %+v", bTabs)
	}

	// 4. Snapshot restore returns restored_snapshot.
	snapRes := postJSON[struct {
		Snapshot Snapshot `json:"snapshot"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/snapshots", CreateSnapshotRequest{Label: "before-deploy"})
	restored := postJSON[struct {
		OK               bool     `json:"ok"`
		Machine          Machine  `json:"machine"`
		RestoredSnapshot Snapshot `json:"restored_snapshot"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/snapshots/"+snapRes.Snapshot.ID+"/restore", map[string]any{})
	if !restored.OK || restored.RestoredSnapshot.ID != snapRes.Snapshot.ID || restored.RestoredSnapshot.Label != "before-deploy" {
		t.Fatalf("unexpected snapshot restore response: %+v", restored)
	}

	// 5. Title markdown stripping and automated subagent prompt filtering.
	if got := cleanThreadTitle("### **Fix `preview.go` timeout**"); got != "Fix preview.go timeout" {
		t.Fatalf("expected stripped markdown title, got %q", got)
	}
	if !isAutomatedSubagentPrompt("You are a dedicated **Gemini 4 Carbon** agent auditing the UI") {
		t.Fatalf("expected subagent wrapper prompt to be filtered")
	}
	if !isAutomatedSubagentPrompt("[Message] timestamp=2026-12-09T00:00:00Z sender=abc content=Run audit") {
		t.Fatalf("expected [Message] wrapper prompt to be filtered")
	}
	if isAutomatedSubagentPrompt("Fix the login redirect loop in apps/web") {
		t.Fatalf("must not filter real user prompt")
	}

	// 6. Agent TUI command filter in pty.go.
	for _, agentCmd := range []string{"claude", ".claude-wrapped", "agy", "codex", ".codex-wrapped", "opencode", "gemini", "pi"} {
		if !isAgentTUICommand(agentCmd) {
			t.Fatalf("expected isAgentTUICommand(%q) == true", agentCmd)
		}
	}
	for _, shellCmd := range []string{"bash", "zsh", "fish", "vim", "go", "node", "python3"} {
		if isAgentTUICommand(shellCmd) {
			t.Fatalf("expected isAgentTUICommand(%q) == false", shellCmd)
		}
	}
}

func TestTranscriptScannerFiltersSubagentAndQAPromptsPreservesUserThreads(t *testing.T) {
	leakedPrompts := []string{
		"You are a dedicated Gemini 4 Carbon reviewer auditing the workspace",
		"You are **Seat 2** scoring screenshots against the rubric",
		"You are executing Round 2 builder fixes in /home/dev/kanali-workspace",
		"You are the conductor merging verified batches",
		"What exact word did I ask you to remember?",
		"Reply with the exact single token PONG",
		"Audit check: confirm all SSE routes return 200",
		"QA_CANARY_98231 check transcript persistence",
		"Remember QA_CANARY_42 across turns",
		"Execute a focused sweep of the left rail layout",
		"Execute the Round 1 verification checklist",
		"Create the official release summary for workspace-app",
		"Fix EVERY contrast issue flagged in Round 1",
		"Do two focused edits on transcripts.go",
		"Upgrade **Terminal** pane resize handling",
		"Pull latest main and run go test",
		"Record the founder's note in DECISIONS.md",
		"Record the founder\u2019s note in DECISIONS.md",
	}
	for _, p := range leakedPrompts {
		if !isAutomatedSubagentPrompt(p) {
			t.Errorf("expected automated/QA prompt to be filtered: %q", p)
		}
	}

	realUserPrompts := []string{
		"see cockpit?",
		"grafana-review",
		"Research outside failure modes",
		"TN launch research on X.com",
		"Grant-retry brief",
		"UI council skill sync",
		"CI split brief",
	}
	for _, p := range realUserPrompts {
		if isAutomatedSubagentPrompt(p) {
			t.Errorf("must NOT filter real user prompt: %q", p)
		}
	}

	// End-to-end ScanLocalSummaries check across real temporary Claude & Agy transcript files.
	homeDir := t.TempDir()
	repoDir := filepath.Join(homeDir, "kanali")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(homeDir, ".claude", "projects", "-home-dev-kanali")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeClaude := func(id, prompt string) {
		t.Helper()
		rawPrompt, _ := json.Marshal(prompt)
		jsonl := strings.Join([]string{
			`{"type":"user","cwd":"` + repoDir + `","timestamp":"2026-12-09T00:00:01Z","uuid":"u1","message":{"role":"user","content":` + string(rawPrompt) + `}}`,
			`{"type":"assistant","timestamp":"2026-12-09T00:00:02Z","uuid":"a1","message":{"id":"m1","model":"claude-sonnet-4-6","content":[{"type":"text","text":"Done."}]}}`,
		}, "\n")
		p := filepath.Join(claudeDir, id+".jsonl")
		if err := os.WriteFile(p, []byte(jsonl), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeAgy := func(id, prompt string) {
		t.Helper()
		dir := filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		rawContent, _ := json.Marshal("Command Working Directory: " + repoDir + "\n<USER_REQUEST>" + prompt + "</USER_REQUEST>")
		jsonl := strings.Join([]string{
			`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-09T00:00:01Z","content":` + string(rawContent) + `}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:02Z","model":"gemini-3-pro","content":"Completed."}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(jsonl), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for i, p := range leakedPrompts {
		if i%2 == 0 {
			writeClaude("leaked-claude-"+strconv.Itoa(i), p)
		} else {
			writeAgy("leaked-agy-"+strconv.Itoa(i), p)
		}
	}
	for i, p := range realUserPrompts {
		if i%2 == 0 {
			writeClaude("user-claude-"+strconv.Itoa(i), p)
		} else {
			writeAgy("user-agy-"+strconv.Itoa(i), p)
		}
	}

	scanner := NewTranscriptScanner(homeDir)
	wts := []Worktree{{Path: repoDir, Name: "kanali", Branch: "main", IsPrimary: true}}
	summaries := scanner.ScanLocalSummaries("kanali", wts, repoDir)

	if len(summaries) != len(realUserPrompts) {
		titles := make([]string, 0, len(summaries))
		for _, s := range summaries {
			titles = append(titles, s.ID+":"+s.Title)
		}
		t.Fatalf("expected exactly %d real user threads, got %d: %v", len(realUserPrompts), len(summaries), titles)
	}
	gotTitles := make(map[string]bool, len(summaries))
	for _, s := range summaries {
		if strings.HasPrefix(s.ID, "leaked-") {
			t.Fatalf("leaked subagent/QA thread appeared in ScanLocalSummaries: %+v", s)
		}
		gotTitles[s.Title] = true
	}
	for _, want := range realUserPrompts {
		if !gotTitles[want] {
			t.Errorf("expected real user thread %q in ScanLocalSummaries, got %v", want, gotTitles)
		}
	}
}

func assertNoNullJSON(t *testing.T, label string, raw []byte) {
	t.Helper()
	if bytes.Contains(raw, []byte(":null")) || bytes.Contains(raw, []byte(": null")) {
		t.Fatalf("%s serialized JSON contains null value: %s", label, string(raw))
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("%s invalid JSON: %v (%s)", label, err, string(raw))
	}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case nil:
			t.Fatalf("%s has JSON null at %s", label, path)
		case map[string]any:
			for k, val := range x {
				walk(path+"."+k, val)
			}
		case []any:
			for i, val := range x {
				walk(path+"["+strconv.Itoa(i)+"]", val)
			}
		}
	}
	walk("$", parsed)
}

func getRaw(t *testing.T, urlStr string) []byte {
	t.Helper()
	resp, err := http.Get(urlStr)
	if err != nil {
		t.Fatalf("GET %s: %v", urlStr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status %d: %s", urlStr, resp.StatusCode, string(b))
	}
	return b
}

func postRaw(t *testing.T, urlStr string, body any) []byte {
	t.Helper()
	enc, _ := json.Marshal(body)
	resp, err := http.Post(urlStr, "application/json", bytes.NewReader(enc))
	if err != nil {
		t.Fatalf("POST %s: %v", urlStr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s status %d: %s", urlStr, resp.StatusCode, string(b))
	}
	return b
}

// ---------- Test Helpers ----------

func newTestServer(t *testing.T, demo bool) *Server {
	t.Helper()
	srv := NewServer(Config{
		Addr:        "127.0.0.1:4173",
		PreviewAddr: "127.0.0.1:4174",
		RepoRoot:    t.TempDir(),
		HomeDir:     t.TempDir(),
		Demo:        demo,
	})
	srv.runner.simulateLocal = true
	return srv
}

func getJSON[T any](t *testing.T, urlStr string) T {
	t.Helper()
	resp, err := http.Get(urlStr)
	if err != nil {
		t.Fatalf("GET %s: %v", urlStr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s status %d: %s", urlStr, resp.StatusCode, string(b))
	}
	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", urlStr, err)
	}
	return out
}

func postJSON[T any](t *testing.T, urlStr string, body any) T {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(urlStr, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("POST %s: %v", urlStr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		rb, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s status %d: %s", urlStr, resp.StatusCode, string(rb))
	}
	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", urlStr, err)
	}
	return out
}

func mustURLPort(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}
