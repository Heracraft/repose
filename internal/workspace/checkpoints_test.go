package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustRunGit(t, dir, "init", "-b", "main")
	mustRunGit(t, dir, "config", "user.name", "Test User")
	mustRunGit(t, dir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".env\nnode_modules/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nfunc Hello() string { return \"v1\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, dir, "add", ".gitignore", "app.go", "keep.txt")
	mustRunGit(t, dir, "commit", "-m", "initial commit")
	return dir
}

func mustRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGit(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v failed: %v", args, err)
	}
	return out
}

func newCheckpointTestServer(t *testing.T, repoRoot string) (*Server, string) {
	t.Helper()
	s := NewServer(Config{
		RepoRoot: repoRoot,
		HomeDir:  t.TempDir(),
		Demo:     false,
		Mode:     "local",
	})
	t.Cleanup(func() { s.Close() })
	s.runner.simulateLocal = true
	s.runner.streamStepDelay = 2 * time.Millisecond
	return s, s.fleet.LocalSlug()
}

func TestCheckpointsZeroMutationAndBinaryDiff(t *testing.T) {
	dir := initTestGitRepo(t)
	s, machine := newCheckpointTestServer(t, dir)

	// Stage a change in the user's real .git/index so we prove capture NEVER mutates it.
	if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("user staged content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, dir, "add", "staged.txt")
	indexPath := filepath.Join(dir, ".git", "index")
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}

	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Checkpoint test",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Capture baseline ordinal 0.
	cp0, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, td.ID, 0, "")
	if err != nil {
		t.Fatalf("CaptureOrdinal 0: %v", err)
	}
	if cp0.Status != "ready" || cp0.CommitOID == "" {
		t.Fatalf("expected ready ordinal 0, got %+v", cp0)
	}

	// Verify real .git/index bytes are byte-for-byte identical.
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatalf("capture mutated real .git/index")
	}

	// Simulate turn 1 edits: modify app.go, delete keep.txt, add untracked + binary file + ignored .env.
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nfunc Hello() string { return \"v2\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# Turn 1\nline 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0x02}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("API_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Add synthetic turn 1 record so ListThreadCheckpoints matches it.
	s.runner.mu.Lock()
	s.runner.managed[threadKey(machine, td.ID)].Turns = []Turn{{
		ID:     "turn-1",
		Index:  0,
		Prompt: "First prompt",
	}}
	s.runner.mu.Unlock()

	cp1, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, td.ID, 1, "turn-1")
	if err != nil {
		t.Fatalf("CaptureOrdinal 1: %v", err)
	}
	if cp1.Status != "ready" {
		t.Fatalf("expected ready ordinal 1, got %+v", cp1)
	}

	// Hidden refs must never leak into GetGitBranches or git branch -a.
	branches := s.GetGitBranches(context.Background(), machine, dir)
	for _, b := range branches.Branches {
		if strings.Contains(b.Name, "checkpoint") || strings.HasPrefix(b.Name, "refs/workspace") {
			t.Fatalf("hidden checkpoint ref leaked into branches: %+v", b)
		}
	}
	branchOut := mustRunGit(t, dir, "branch", "-a")
	if strings.Contains(branchOut, "checkpoint") {
		t.Fatalf("hidden checkpoint ref leaked into git branch -a: %s", branchOut)
	}

	// Inspect per-turn checkpoint diff over HTTP.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+machine+"/threads/"+td.ID+"/checkpoints/1/diff", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("checkpoint diff status=%d body=%s", rec.Code, rec.Body.String())
	}
	var diffResp CheckpointDiffResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &diffResp); err != nil {
		t.Fatal(err)
	}
	if diffResp.Status != "ready" {
		t.Fatalf("expected ready diff, got %+v", diffResp)
	}
	seenFiles := map[string]CheckpointFileStat{}
	for _, f := range diffResp.Files {
		seenFiles[f.Path] = f
	}
	if _, ok := seenFiles["app.go"]; !ok {
		t.Fatalf("expected app.go in diff files: %+v", diffResp.Files)
	}
	if _, ok := seenFiles["keep.txt"]; !ok {
		t.Fatalf("expected keep.txt deletion in diff files: %+v", diffResp.Files)
	}
	if _, ok := seenFiles["notes.md"]; !ok {
		t.Fatalf("expected notes.md untracked file in diff files: %+v", diffResp.Files)
	}
	if bin, ok := seenFiles["logo.png"]; !ok || !bin.Binary || bin.Additions != 0 || bin.Deletions != 0 {
		t.Fatalf("expected binary logo.png with 0/0 stats, got %+v", bin)
	}
	if _, ok := seenFiles[".env"]; ok {
		t.Fatalf(".gitignore'd .env should not appear in checkpoint diff")
	}
	if !strings.Contains(diffResp.Patch, "+func Hello() string { return \"v2\" }") {
		t.Fatalf("expected unified patch to contain v2 change, got:\n%s", diffResp.Patch)
	}
}

func TestRewindAtomicRestoreAndRollbackAndDeleteCleanup(t *testing.T) {
	dir := initTestGitRepo(t)
	s, machine := newCheckpointTestServer(t, dir)

	// Ignored file must survive rewind.
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("LOCAL_SECRET=stay\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Rewind thread",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Capture ordinal 0 (clean baseline).
	if _, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, td.ID, 0, ""); err != nil {
		t.Fatal(err)
	}
	// Turn 1 changes app.go to v2 + creates turn1.txt.
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nfunc Hello() string { return \"v2\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "turn1.txt"), []byte("from turn 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, td.ID, 1, "turn-1"); err != nil {
		t.Fatal(err)
	}
	// Turn 2 changes app.go to v3, removes keep.txt, adds turn2.txt.
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nfunc Hello() string { return \"v3\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "turn2.txt"), []byte("from turn 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, td.ID, 2, "turn-2"); err != nil {
		t.Fatal(err)
	}

	k := threadKey(machine, td.ID)
	s.runner.mu.Lock()
	s.runner.managed[k].Turns = []Turn{
		{ID: "turn-1", Index: 0, Prompt: "First prompt"},
		{ID: "turn-2", Index: 1, Prompt: "Second prompt", Attachments: []AttachmentRef{{ID: "att-1", Name: "spec.md"}}},
	}
	s.runner.managed[k].TurnCount = 2
	s.runner.providerSessions[k] = map[AgentKind]providerSession{
		AgentClaude: {SessionID: "sess-stale", TurnCount: 2},
	}
	s.runner.mu.Unlock()

	// 1. Refuse rewind while a turn is actively running.
	s.runner.mu.Lock()
	s.runner.active[k] = &activeRun{turnID: "turn-2", cancel: func() {}}
	s.runner.mu.Unlock()
	if _, err := s.RewindThread(context.Background(), machine, td.ID, RewindThreadRequest{TurnIndex: 1, RevertFiles: true}); !errors.Is(err, errTurnRunningForRewind) {
		t.Fatalf("expected errTurnRunningForRewind, got %v", err)
	}
	s.runner.mu.Lock()
	delete(s.runner.active, k)
	s.runner.mu.Unlock()

	// 2. Inject failure during restore clean step -> must roll back from pre-rewind!
	s.checkpoints.setRestoreStepFailHook(func(step string) error {
		if step == "clean" {
			return errors.New("simulated clean failure")
		}
		return nil
	})
	if _, err := s.RewindThread(context.Background(), machine, td.ID, RewindThreadRequest{TurnIndex: 1, RevertFiles: true}); err == nil {
		t.Fatalf("expected error on injected failure")
	}
	s.checkpoints.setRestoreStepFailHook(nil)
	// Verify v3 and turn2.txt were restored by pre-rewind rollback and thread still has 2 turns.
	gotApp, _ := os.ReadFile(filepath.Join(dir, "app.go"))
	if !strings.Contains(string(gotApp), `"v3"`) {
		t.Fatalf("expected pre-rewind rollback to keep v3, got %q", string(gotApp))
	}
	if _, err := os.Stat(filepath.Join(dir, "turn2.txt")); err != nil {
		t.Fatalf("expected turn2.txt preserved after rollback: %v", err)
	}
	// Pre-rewind ref must be cleaned up.
	preRef := checkpointPreRewindRef(machine, td.ID)
	if _, err := runGit(context.Background(), dir, "rev-parse", "--verify", "--quiet", preRef); err == nil {
		t.Fatalf("expected transient pre-rewind ref to be deleted")
	}

	// 3. Rewind to Turn 2 (turn_index=1) with revert_files=true.
	res, err := s.RewindThread(context.Background(), machine, td.ID, RewindThreadRequest{
		TurnIndex:   1,
		RevertFiles: true,
	})
	if err != nil {
		t.Fatalf("RewindThread: %v", err)
	}
	if !res.RevertedFiles || res.Prompt != "Second prompt" || len(res.Attachments) != 1 || res.Attachments[0].Name != "spec.md" {
		t.Fatalf("unexpected rewind response: %+v", res)
	}
	if len(res.Thread.Turns) != 1 || res.PrunedCheckpoints != 1 {
		t.Fatalf("expected 1 remaining turn and 1 pruned checkpoint, got turns=%d pruned=%d", len(res.Thread.Turns), res.PrunedCheckpoints)
	}
	gotApp, _ = os.ReadFile(filepath.Join(dir, "app.go"))
	if !strings.Contains(string(gotApp), `"v2"`) {
		t.Fatalf("expected app.go restored to v2, got %q", string(gotApp))
	}
	if _, err := os.Stat(filepath.Join(dir, "turn1.txt")); err != nil {
		t.Fatalf("expected turn1.txt preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatalf("expected keep.txt restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "turn2.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected turn2.txt removed, err=%v", err)
	}
	if _, err := os.Stat(envPath); err != nil {
		t.Fatalf("expected gitignored .env preserved: %v", err)
	}
	// Provider session must be cleared.
	s.runner.mu.Lock()
	_, hasSess := s.runner.providerSessions[k]
	s.runner.mu.Unlock()
	if hasSess {
		t.Fatalf("expected stale provider session cleared after rewind")
	}

	// 4. DeleteThread must prune all remaining checkpoint refs (Day-2 accumulation check).
	if err := s.runner.DeleteThread(context.Background(), machine, td.ID); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}
	remRefs := mustRunGit(t, dir, "for-each-ref", checkpointScopePrefix(machine, td.ID))
	if strings.TrimSpace(remRefs) != "" {
		t.Fatalf("expected all checkpoint refs pruned on thread delete, remaining:\n%s", remRefs)
	}
}

func TestNonGitDirectoryConversationOnlyRewind(t *testing.T) {
	nonGitDir := t.TempDir()
	s, machine := newCheckpointTestServer(t, nonGitDir)

	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Non-git thread",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: nonGitDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(machine, td.ID)
	s.runner.mu.Lock()
	s.runner.managed[k].Turns = []Turn{
		{ID: "t1", Index: 0, Prompt: "Hello non-git"},
	}
	s.runner.managed[k].TurnCount = 1
	s.runner.mu.Unlock()

	cp0, err := s.checkpoints.CaptureOrdinal(context.Background(), nonGitDir, machine, td.ID, 0, "")
	if err != nil {
		t.Fatalf("non-git capture should not error: %v", err)
	}
	if cp0.Status != "missing" {
		t.Fatalf("expected missing status for non-git dir, got %+v", cp0)
	}

	list, err := s.ListThreadCheckpoints(context.Background(), machine, td.ID)
	if err != nil {
		t.Fatal(err)
	}
	if list.IsGitRepo {
		t.Fatalf("expected IsGitRepo=false")
	}

	// revert_files=true fails cleanly with errCheckpointMissing.
	if _, err := s.RewindThread(context.Background(), machine, td.ID, RewindThreadRequest{TurnIndex: 0, RevertFiles: true}); !errors.Is(err, errCheckpointMissing) {
		t.Fatalf("expected errCheckpointMissing, got %v", err)
	}

	// Conversation-only rewind (revert_files=false) succeeds in non-Git folders.
	res, err := s.RewindThread(context.Background(), machine, td.ID, RewindThreadRequest{TurnIndex: 0, RevertFiles: false})
	if err != nil {
		t.Fatalf("conversation-only rewind failed: %v", err)
	}
	if res.Prompt != "Hello non-git" || len(res.Thread.Turns) != 0 || res.RevertedFiles {
		t.Fatalf("unexpected rewind response: %+v", res)
	}
}

func TestCheckpointsConcurrentCaptureRace(t *testing.T) {
	dir := initTestGitRepo(t)
	mgr := newCheckpointManager()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(ord int) {
			defer wg.Done()
			if _, err := mgr.CaptureOrdinal(context.Background(), dir, "local", "th-race", ord, ""); err != nil {
				t.Errorf("CaptureOrdinal(%d): %v", ord, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestRunnerAutoCapturesBaselineAndPostTurnCheckpoints(t *testing.T) {
	dir := initTestGitRepo(t)
	s, machine := newCheckpointTestServer(t, dir)

	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Auto capture test",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.runner.SendMessage(context.Background(), machine, td.ID, SendMessageRequest{
		Text: "Run turn 1",
		Mode: "send",
	}); err != nil {
		t.Fatal(err)
	}

	// Wait for the simulated turn and async post-turn checkpoint to settle.
	deadline := time.Now().Add(5 * time.Second)
	var list ThreadCheckpointsResponse
	for time.Now().Before(deadline) {
		cur, err := s.runner.GetThread(context.Background(), machine, td.ID)
		if err == nil && cur.Status != "working" && len(cur.Turns) == 1 && !cur.Turns[0].Streaming {
			list, err = s.ListThreadCheckpoints(context.Background(), machine, td.ID)
			if err == nil && len(list.Checkpoints) == 2 && list.Checkpoints[0].Status == "ready" && list.Checkpoints[1].Status == "ready" {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !list.IsGitRepo || len(list.Checkpoints) != 2 {
		t.Fatalf("expected 2 checkpoints (ordinal 0 and 1), got %+v", list)
	}
	if list.Checkpoints[0].Status != "ready" || list.Checkpoints[1].Status != "ready" {
		t.Fatalf("expected both baseline and post-turn checkpoints ready, got %+v", list.Checkpoints)
	}
}

func TestRewindRefusesSiblingActiveTurnInSubdirectoryAndRewindGuard(t *testing.T) {
	dir := initTestGitRepo(t)
	subDir := filepath.Join(dir, "pkg", "sub")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, machine := newCheckpointTestServer(t, dir)

	tdA, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Thread A",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	tdB, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Thread B in subdir",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: subDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, tdA.ID, 0, ""); err != nil {
		t.Fatal(err)
	}

	kA := threadKey(machine, tdA.ID)
	kB := threadKey(machine, tdB.ID)
	s.runner.mu.Lock()
	s.runner.managed[kA].Turns = []Turn{{ID: "t1", Index: 0, Prompt: "edit"}}
	s.runner.managed[kA].TurnCount = 1
	// Sibling thread B is actively running in a subdirectory of the same git repo.
	s.runner.active[kB] = &activeRun{turnID: "tb1", cancel: func() {}}
	s.runner.mu.Unlock()

	if _, err := s.RewindThread(context.Background(), machine, tdA.ID, RewindThreadRequest{TurnIndex: 0, RevertFiles: true}); !errors.Is(err, errTurnRunningForRewind) {
		t.Fatalf("expected errTurnRunningForRewind when sibling thread runs in subdir, got %v", err)
	}

	// Clear sibling active run and verify rewindingWorktrees blocks concurrent SendMessage.
	top := canonicalGitTopOrPath(context.Background(), dir)
	s.runner.mu.Lock()
	delete(s.runner.active, kB)
	s.runner.rewindingWorktrees[top] = true
	s.runner.mu.Unlock()

	if _, err := s.runner.SendMessage(context.Background(), machine, tdB.ID, SendMessageRequest{Text: "hello"}); !errors.Is(err, errRewindInProgress) {
		t.Fatalf("expected errRewindInProgress during in-flight rewind, got %v", err)
	}
	s.runner.mu.Lock()
	delete(s.runner.rewindingWorktrees, top)
	s.runner.mu.Unlock()
}

func TestSharedSecondaryWorktreeDisablesIsolatedFlag(t *testing.T) {
	dir := initTestGitRepo(t)
	s, machine := newCheckpointTestServer(t, dir)

	wtRes, err := s.CreateGitWorktree(context.Background(), machine, CreateWorktreeRequest{
		Branch: "feat/iso-wt",
	})
	if err != nil {
		t.Fatal(err)
	}
	wtPath := wtRes.Worktree.Path

	td1, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Solo WT thread",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: wtPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	cp1, err := s.ListThreadCheckpoints(context.Background(), machine, td1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !cp1.IsIsolatedWorktree {
		t.Fatalf("expected IsIsolatedWorktree=true for single thread in secondary worktree")
	}

	// Adding a second thread on the same secondary worktree makes it shared!
	if _, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Second WT thread",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: wtPath,
	}); err != nil {
		t.Fatal(err)
	}
	cp2, err := s.ListThreadCheckpoints(context.Background(), machine, td1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cp2.IsIsolatedWorktree {
		t.Fatalf("expected IsIsolatedWorktree=false when sibling thread shares secondary worktree")
	}
}

func TestRerunTurnPrunesStaleCheckpointsAndUpdateThreadLocksWorktree(t *testing.T) {
	dir := initTestGitRepo(t)
	s, machine := newCheckpointTestServer(t, dir)

	wtRes, err := s.CreateGitWorktree(context.Background(), machine, CreateWorktreeRequest{
		Branch: "feat/lock-wt",
	})
	if err != nil {
		t.Fatal(err)
	}

	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Lock & prune test",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Changing worktree BEFORE first turn is allowed.
	otherWT := wtRes.Worktree.Path
	if _, err := s.runner.UpdateThread(context.Background(), machine, td.ID, UpdateThreadRequest{Worktree: &otherWT}); err != nil {
		t.Fatalf("expected worktree switch before turn 1 to succeed, got %v", err)
	}
	if _, err := s.runner.UpdateThread(context.Background(), machine, td.ID, UpdateThreadRequest{Worktree: &dir}); err != nil {
		t.Fatalf("expected switch back to primary before turn 1 to succeed, got %v", err)
	}

	// Seed 2 turns + checkpoints 0, 1, 2.
	for ord := 0; ord <= 2; ord++ {
		if _, err := s.checkpoints.CaptureOrdinal(context.Background(), dir, machine, td.ID, ord, ""); err != nil {
			t.Fatal(err)
		}
	}
	k := threadKey(machine, td.ID)
	s.runner.mu.Lock()
	s.runner.managed[k].Turns = []Turn{
		{ID: "t1", Index: 0, Prompt: "one"},
		{ID: "t2", Index: 1, Prompt: "two"},
	}
	s.runner.managed[k].TurnCount = 2
	s.runner.mu.Unlock()

	// Changing worktree AFTER turns exist must be rejected with errWorktreeLocked (HTTP 409).
	if _, err := s.runner.UpdateThread(context.Background(), machine, td.ID, UpdateThreadRequest{Worktree: &otherWT}); !errors.Is(err, errWorktreeLocked) {
		t.Fatalf("expected errWorktreeLocked after turn 1, got %v", err)
	}

	// RerunTurn at index 0 must prune ordinal/1 and ordinal/2 before running the new turn.
	if _, err := s.runner.RerunTurn(context.Background(), machine, td.ID, 0, RerunTurnRequest{Text: "one revised"}); err != nil {
		t.Fatalf("RerunTurn: %v", err)
	}
	if _, err := runGit(context.Background(), dir, "rev-parse", "--verify", "--quiet", checkpointOrdinalRef(machine, td.ID, 2)); err == nil {
		t.Fatalf("expected stale ordinal/2 checkpoint ref to be pruned by RerunTurn")
	}
}
