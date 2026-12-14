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
	"testing"
)

func initTestRepoWithBareOrigin(t *testing.T) (repoDir, bareOrigin string) {
	t.Helper()
	parent := t.TempDir()
	bareOrigin = filepath.Join(parent, "origin.git")
	if err := os.MkdirAll(bareOrigin, 0o700); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, bareOrigin, "init", "--bare", "-b", "main")

	repoDir = filepath.Join(parent, "app")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repoDir, "init", "-b", "main")
	mustRunGit(t, repoDir, "config", "user.name", "Test User")
	mustRunGit(t, repoDir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# App\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repoDir, "add", "README.md")
	mustRunGit(t, repoDir, "commit", "-m", "initial commit")
	mustRunGit(t, repoDir, "remote", "add", "origin", bareOrigin)
	mustRunGit(t, repoDir, "push", "-u", "origin", "main")
	mustRunGit(t, repoDir, "remote", "set-head", "origin", "main")
	return repoDir, bareOrigin
}

func TestBranchesWorktreesAndCheckout(t *testing.T) {
	repoDir, _ := initTestRepoWithBareOrigin(t)
	s, machine := newCheckpointTestServer(t, repoDir)

	// Add a hidden checkpoint ref to ensure /git/branches always filters it out.
	if _, err := s.checkpoints.CaptureOrdinal(context.Background(), repoDir, machine, "th-filter", 0, ""); err != nil {
		t.Fatal(err)
	}

	// Create a new isolated worktree.
	wtRes, err := s.CreateGitWorktree(context.Background(), machine, CreateWorktreeRequest{
		Branch:     "feat/worktree-one",
		FromRemote: true,
	})
	if err != nil {
		t.Fatalf("CreateGitWorktree: %v", err)
	}
	if wtRes.Worktree.Branch != "feat/worktree-one" || wtRes.Worktree.IsPrimary {
		t.Fatalf("unexpected worktree: %+v", wtRes.Worktree)
	}
	if len(wtRes.Worktrees) < 2 {
		t.Fatalf("expected at least 2 worktrees, got %d", len(wtRes.Worktrees))
	}

	// Invalid branch names must be rejected.
	if _, err := s.CreateGitWorktree(context.Background(), machine, CreateWorktreeRequest{Branch: "-bad-flag"}); err == nil {
		t.Fatalf("expected invalid branch error for leading dash")
	}
	if _, err := s.CreateGitWorktree(context.Background(), machine, CreateWorktreeRequest{Branch: "refs/workspace/checkpoints/x"}); err == nil {
		t.Fatalf("expected invalid branch error for checkpoint namespace")
	}

	// List branches and verify metadata + hidden-ref filtering.
	branches := s.GetGitBranches(context.Background(), machine, repoDir)
	if !branches.IsGitRepo || branches.CurrentBranch != "main" || branches.DefaultBranch != "main" || !branches.HasRemote {
		t.Fatalf("unexpected branches response: %+v", branches)
	}
	foundWT := false
	for _, b := range branches.Branches {
		if strings.Contains(b.Name, "checkpoint") {
			t.Fatalf("checkpoint ref leaked into GetGitBranches: %+v", b)
		}
		if b.Name == "feat/worktree-one" && b.WorktreePath != "" {
			foundWT = true
		}
	}
	if !foundWT {
		t.Fatalf("expected feat/worktree-one with WorktreePath in branches: %+v", branches.Branches)
	}

	// Checkout new branch via HTTP; first verify refusal when a turn is running on that checkout.
	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Active turn",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(machine, td.ID)
	s.runner.mu.Lock()
	s.runner.active[k] = &activeRun{turnID: "t1", cancel: func() {}}
	s.runner.mu.Unlock()

	body, _ := json.Marshal(CheckoutBranchRequest{Worktree: repoDir, Branch: "feat/new-branch", Create: true})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/git/checkout", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when turn running, got %d body=%s", rec.Code, rec.Body.String())
	}

	s.runner.mu.Lock()
	delete(s.runner.active, k)
	s.runner.mu.Unlock()

	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/git/checkout", bytes.NewReader(body))
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on checkout, got %d body=%s", rec.Code, rec.Body.String())
	}
	if cur := strings.TrimSpace(mustRunGit(t, repoDir, "branch", "--show-current")); cur != "feat/new-branch" {
		t.Fatalf("expected current branch feat/new-branch, got %q", cur)
	}
}

func TestShipDefaultBranchGuardAutoCommitAndPush(t *testing.T) {
	repoDir, _ := initTestRepoWithBareOrigin(t)
	s, machine := newCheckpointTestServer(t, repoDir)

	if err := os.WriteFile(filepath.Join(repoDir, "feature.go"), []byte("package app\n\nconst Version = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Default-branch guard: commit_push on main without new_branch or confirm_default_branch -> 409.
	body, _ := json.Marshal(GitShipRequest{Worktree: repoDir, Action: "commit_push"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/git/ship", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "default_branch_guard") {
		t.Fatalf("expected 409 default_branch_guard, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. PR on default branch without new_branch -> always refused even with confirm_default_branch.
	if _, err := s.ShipGit(context.Background(), machine, GitShipRequest{
		Worktree:             repoDir,
		Action:               "commit_push_pr",
		ConfirmDefaultBranch: true,
	}); !errors.Is(err, errDefaultBranchGuard) {
		t.Fatalf("expected errDefaultBranchGuard for PR on default branch, got %v", err)
	}

	// 3. Ship with new_branch="auto" and empty message -> creates ws/... branch, auto-generates message, commits & pushes!
	shipRes, err := s.ShipGit(context.Background(), machine, GitShipRequest{
		Worktree:  repoDir,
		Action:    "commit_push",
		NewBranch: "auto",
		Files:     []string{"feature.go"},
	})
	if err != nil {
		t.Fatalf("ShipGit commit_push with auto branch: %v", err)
	}
	if !strings.HasPrefix(shipRes.CreatedBranch, "ws/") || !shipRes.Pushed || shipRes.CommitSHA == "" {
		t.Fatalf("unexpected ship result: %+v", shipRes)
	}
	if !strings.Contains(shipRes.CommitSummary, "feature.go") {
		t.Fatalf("expected auto-generated commit summary mentioning feature.go, got %q", shipRes.CommitSummary)
	}

	// 4. Switch back to main, modify README, commit_push with confirm_default_branch=true succeeds.
	mustRunGit(t, repoDir, "checkout", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# App v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shipMain, err := s.ShipGit(context.Background(), machine, GitShipRequest{
		Worktree:             repoDir,
		Action:               "commit_push",
		Message:              "Update README on main",
		ConfirmDefaultBranch: true,
	})
	if err != nil {
		t.Fatalf("confirmed push to main failed: %v", err)
	}
	if !shipMain.Pushed || shipMain.Branch != "main" {
		t.Fatalf("unexpected main ship result: %+v", shipMain)
	}

	// 5. Git init on non-git folder.
	emptyDir := t.TempDir()
	sEmpty, mEmpty := newCheckpointTestServer(t, emptyDir)
	initRes, err := sEmpty.ShipGit(context.Background(), mEmpty, GitShipRequest{
		Worktree: emptyDir,
		Action:   "init",
	})
	if err != nil || !initRes.Initialized {
		t.Fatalf("git init ship failed: res=%+v err=%v", initRes, err)
	}
	if !sEmpty.GetGitBranches(context.Background(), mEmpty, emptyDir).IsGitRepo {
		t.Fatalf("expected IsGitRepo=true after init")
	}
}

func TestValidateHTTPURLAndExtractSafeURL(t *testing.T) {
	if _, ok := validateHTTPURL("javascript:alert(1)"); ok {
		t.Fatalf("expected javascript: URL to be rejected")
	}
	if _, ok := validateHTTPURL("data:text/html,<h1>x</h1>"); ok {
		t.Fatalf("expected data: URL to be rejected")
	}
	if _, ok := validateHTTPURL("not a url at all"); ok {
		t.Fatalf("expected non-URL to be rejected")
	}
	if _, ok := validateHTTPURL("https://"); ok {
		t.Fatalf("expected empty host to be rejected")
	}
	got, ok := validateHTTPURL("https://github.com/Heracraft/repose/pull/83")
	if !ok || got != "https://github.com/Heracraft/repose/pull/83" {
		t.Fatalf("expected valid https URL, got %q ok=%v", got, ok)
	}
	if extracted := extractFirstSafeURL("Creating pull request...\njavascript:alert(1)\nnot a url\n"); extracted != "" {
		t.Fatalf("expected empty extraction for unsafe stdout, got %q", extracted)
	}
	if extracted := extractFirstSafeURL("Warning: something\nhttps://github.com/org/repo/pull/9\n"); extracted != "https://github.com/org/repo/pull/9" {
		t.Fatalf("expected https URL extracted, got %q", extracted)
	}
}

func TestShipPartialFilesLeavesUncheckedStagedFileUntouched(t *testing.T) {
	repoDir, _ := initTestRepoWithBareOrigin(t)
	s, machine := newCheckpointTestServer(t, repoDir)

	// Stage an unchecked file ahead of time.
	if err := os.WriteFile(filepath.Join(repoDir, "unchecked_staged.txt"), []byte("keep staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repoDir, "add", "unchecked_staged.txt")

	// Modify/create the selected file.
	if err := os.WriteFile(filepath.Join(repoDir, "selected.go"), []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := s.ShipGit(context.Background(), machine, GitShipRequest{
		Worktree: repoDir,
		Action:   "commit",
		Message:  "Commit only selected.go",
		Files:    []string{"selected.go"},
	})
	if err != nil {
		t.Fatalf("ShipGit partial commit: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatalf("expected commit SHA")
	}

	// Verify HEAD commit contains selected.go and NOT unchecked_staged.txt.
	committedFiles := mustRunGit(t, repoDir, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD")
	if !strings.Contains(committedFiles, "selected.go") {
		t.Fatalf("expected selected.go in HEAD commit, got:\n%s", committedFiles)
	}
	if strings.Contains(committedFiles, "unchecked_staged.txt") {
		t.Fatalf("unchecked_staged.txt was unexpectedly committed:\n%s", committedFiles)
	}

	// Verify unchecked_staged.txt remains staged in the index.
	stillStaged := mustRunGit(t, repoDir, "diff", "--cached", "--name-only")
	if !strings.Contains(stillStaged, "unchecked_staged.txt") {
		t.Fatalf("expected unchecked_staged.txt to stay staged, got:\n%s", stillStaged)
	}

	// Pathspec magic like :(glob)* must be treated literally (not match files).
	if _, err := s.ShipGit(context.Background(), machine, GitShipRequest{
		Worktree: repoDir,
		Action:   "commit",
		Files:    []string{":(glob)*"},
	}); err == nil {
		t.Fatalf("expected literal pathspec failure for :(glob)*")
	}
}

func TestWorktreeSymlinkCollisionAndActiveTurnShipGuards(t *testing.T) {
	repoDir, _ := initTestRepoWithBareOrigin(t)
	s, machine := newCheckpointTestServer(t, repoDir)

	// Place a dangling symlink where the default sibling worktree path would land.
	collidingPath := filepath.Join(filepath.Dir(repoDir), filepath.Base(repoDir)+"-feat-symlink-safe")
	if err := os.Symlink("/nonexistent/dangling-target", collidingPath); err != nil {
		t.Fatal(err)
	}
	wtRes, err := s.CreateGitWorktree(context.Background(), machine, CreateWorktreeRequest{
		Branch: "feat/symlink-safe",
	})
	if err != nil {
		t.Fatalf("CreateGitWorktree with dangling symlink collision: %v", err)
	}
	if canonicalRepoPath(wtRes.Worktree.Path) == canonicalRepoPath(collidingPath) {
		t.Fatalf("expected collision avoidance to pick a different path from dangling symlink")
	}

	// Active turn on checkout must block ShipGit pull and commit.
	td, err := s.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Title:    "Busy checkout",
		Agent:    AgentClaude,
		Model:    "claude-sonnet-4-6",
		Worktree: repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(machine, td.ID)
	s.runner.mu.Lock()
	s.runner.active[k] = &activeRun{turnID: "t1", cancel: func() {}}
	s.runner.mu.Unlock()

	if _, err := s.ShipGit(context.Background(), machine, GitShipRequest{Worktree: repoDir, Action: "pull"}); !errors.Is(err, errTurnRunningOnWT) {
		t.Fatalf("expected errTurnRunningOnWT on pull during active turn, got %v", err)
	}
	if _, err := s.ShipGit(context.Background(), machine, GitShipRequest{Worktree: repoDir, Action: "commit"}); !errors.Is(err, errTurnRunningOnWT) {
		t.Fatalf("expected errTurnRunningOnWT on commit during active turn, got %v", err)
	}
	s.runner.mu.Lock()
	delete(s.runner.active, k)
	s.runner.mu.Unlock()
}
