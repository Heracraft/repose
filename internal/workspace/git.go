package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxDiffContentBytes = 2 << 20 // 2 MiB max per-file diff/content cap
	maxGitFileEntries   = 250
	maxSearchFiles      = 60
)

// DiscoverWorktrees parses `git worktree list --porcelain` for repoRoot.
func DiscoverWorktrees(ctx context.Context, repoRoot string) []Worktree {
	if repoRoot == "" {
		return []Worktree{}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	out, err := runGit(ctx, repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		abs := absOr(repoRoot)
		branch, _, _ := currentBranchInfo(ctx, abs)
		if branch == "" {
			branch = "main"
		}
		return []Worktree{{
			Path:      abs,
			Name:      filepath.Base(abs),
			Branch:    branch,
			IsPrimary: true,
		}}
	}

	list := make([]Worktree, 0)
	var cur *Worktree
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			if cur != nil {
				list = append(list, *cur)
			}
			p := filepath.Clean(strings.TrimSpace(strings.TrimPrefix(line, "worktree ")))
			cur = &Worktree{
				Path:      p,
				Name:      filepath.Base(p),
				IsPrimary: len(list) == 0,
			}
		case cur != nil && strings.HasPrefix(line, "branch "):
			b := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(b, "refs/heads/")
		case cur != nil && line == "detached":
			if cur.Branch == "" {
				cur.Branch = "HEAD"
			}
		}
	}
	if cur != nil {
		list = append(list, *cur)
	}
	for i := range list {
		if list[i].Branch == "" {
			list[i].Branch = "HEAD"
		}
	}
	return list
}

// ResolveWorktreeForPath finds the worktree matching cwd via longest-prefix match
// on clean path boundaries (never falling back wrongly to main when a sibling
// worktree path matches).
func ResolveWorktreeForPath(cwd string, worktrees []Worktree) (worktreePath, branch string) {
	if cwd == "" || len(worktrees) == 0 {
		return "", ""
	}
	cleaned := expandHome(cwd)
	cleaned = filepath.Clean(cleaned)

	bestLen := -1
	for _, wt := range worktrees {
		wp := filepath.Clean(wt.Path)
		if cleaned == wp || strings.HasPrefix(cleaned, wp+string(filepath.Separator)) {
			if len(wp) > bestLen {
				bestLen = len(wp)
				worktreePath = wp
				branch = wt.Branch
			}
		}
	}
	return worktreePath, branch
}

// ResolveWorktreeByNameOrPath matches a requested worktree query (path, name, or branch).
func ResolveWorktreeByNameOrPath(req string, worktrees []Worktree, defaultRoot string) string {
	req = strings.TrimSpace(req)
	if req != "" {
		cleanReq := filepath.Clean(expandHome(req))
		for _, wt := range worktrees {
			if filepath.Clean(wt.Path) == cleanReq || wt.Name == req || wt.Branch == req {
				return wt.Path
			}
		}
	}
	cleanDefault := filepath.Clean(absOr(defaultRoot))
	for _, wt := range worktrees {
		if filepath.Clean(wt.Path) == cleanDefault {
			return wt.Path
		}
	}
	if len(worktrees) > 0 {
		return worktrees[0].Path
	}
	return cleanDefault
}

// GetGitState returns worktrees and changed files for a machine.
func (s *Server) GetGitState(ctx context.Context, machine, requestedWorktree string) GitState {
	if !s.fleet.IsLocal(machine) {
		return s.demoGitState(machine, requestedWorktree)
	}

	cacheKey := machine + "\x00" + requestedWorktree
	val := s.gitCache.Do(cacheKey, false, func() any {
		return s.computeLocalGitState(ctx, requestedWorktree)
	})
	return val.(GitState)
}

func (s *Server) computeLocalGitState(ctx context.Context, requestedWorktree string) GitState {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(requestedWorktree, worktrees, s.repoRootPath())

	// Populate tracked dirty counts concurrently across sibling worktrees.
	var wg sync.WaitGroup
	for i := range worktrees {
		if worktrees[i].Path == target {
			continue
		}
		wg.Add(1)
		go func(idx int, p string) {
			defer wg.Done()
			if stOut, err := runGit(ctx, p, "status", "--porcelain=v1", "--untracked-files=no"); err == nil {
				worktrees[idx].DirtyCount = countNonEmptyLines(stOut)
			}
		}(i, worktrees[i].Path)
	}
	wg.Wait()

	state := GitState{
		Worktrees:      worktrees,
		ActiveWorktree: target,
		Files:          []GitFileChange{},
	}

	statusOut, err := runGit(ctx, target, "status", "--porcelain=v1", "-b", "--untracked-files=all")
	if err != nil {
		return state
	}

	stagedNumstat := parseNumstat(ctx, target, true)
	unstagedNumstat := parseNumstat(ctx, target, false)

	trackedFiles := make([]GitFileChange, 0)
	untrackedFiles := make([]GitFileChange, 0)
	trackedPaths := make(map[string]struct{})
	untrackedCount := 0

	for _, line := range strings.Split(strings.TrimRight(statusOut, "\n"), "\n") {
		if strings.HasPrefix(line, "## ") {
			_, state.Ahead, state.Behind = parseBranchHeader(strings.TrimPrefix(line, "## "))
			continue
		}
		if len(line) < 4 {
			continue
		}
		x := line[0]
		y := line[1]
		path := strings.TrimSpace(line[3:])
		if idx := strings.Index(path, " -> "); idx >= 0 {
			path = path[idx+4:]
		}
		path = strings.Trim(path, `"`)
		if path == "" {
			continue
		}

		if x == '?' && y == '?' {
			untrackedCount++
			if len(untrackedFiles) < maxGitFileEntries {
				adds := countFileLinesCapped(filepath.Join(target, path))
				untrackedFiles = append(untrackedFiles, GitFileChange{
					Path:      path,
					Status:    "U",
					Staged:    false,
					Additions: adds,
					Deletions: 0,
				})
			}
			continue
		}

		if x != ' ' && x != '?' {
			trackedPaths[path] = struct{}{}
			st := normalizeGitStatusByte(x)
			ns := stagedNumstat[path]
			trackedFiles = append(trackedFiles, GitFileChange{
				Path:      path,
				Status:    st,
				Staged:    true,
				Additions: ns[0],
				Deletions: ns[1],
			})
		}
		if y != ' ' && y != '?' {
			trackedPaths[path] = struct{}{}
			st := normalizeGitStatusByte(y)
			ns := unstagedNumstat[path]
			trackedFiles = append(trackedFiles, GitFileChange{
				Path:      path,
				Status:    st,
				Staged:    false,
				Additions: ns[0],
				Deletions: ns[1],
			})
		}
	}

	// Always place tracked changes first so untracked files never crowd them out.
	files := make([]GitFileChange, 0, min(len(trackedFiles)+len(untrackedFiles), maxGitFileEntries))
	if len(trackedFiles) > maxGitFileEntries {
		files = append(files, trackedFiles[:maxGitFileEntries]...)
	} else {
		files = append(files, trackedFiles...)
		if rem := maxGitFileEntries - len(files); rem > 0 {
			if len(untrackedFiles) > rem {
				untrackedFiles = untrackedFiles[:rem]
			}
			files = append(files, untrackedFiles...)
		}
	}

	state.Files = files
	state.TrackedCount = len(trackedPaths)
	state.UntrackedCount = untrackedCount

	for i := range state.Worktrees {
		if state.Worktrees[i].Path == target {
			state.Worktrees[i].DirtyCount = state.TrackedCount
		}
	}

	return normalizeGit(state)
}

// GetGitDiff returns old_content, new_content, and unified diff for a file.
func (s *Server) GetGitDiff(ctx context.Context, machine, requestedWorktree, relPath string, staged bool) (GitDiffResponse, error) {
	if !isSafeRelPath(relPath) {
		return GitDiffResponse{}, errors.New("invalid file path")
	}
	if !s.fleet.IsLocal(machine) {
		return s.demoGitDiff(machine, relPath), nil
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(requestedWorktree, worktrees, s.repoRootPath())

	resp := GitDiffResponse{Path: relPath}

	var oldBytes, newBytes []byte
	var oldTrunc, newTrunc bool
	var diffArgs []string

	if staged {
		oldBytes, oldTrunc = gitShowCapped(ctx, target, "HEAD:"+relPath)
		newBytes, newTrunc = gitShowCapped(ctx, target, ":"+relPath)
		diffArgs = []string{"diff", "--cached", "--", relPath}
	} else {
		// Compare against index if staged, else HEAD.
		idxBytes, idxTrunc, idxErr := gitShowCappedErr(ctx, target, ":"+relPath)
		if idxErr == nil {
			oldBytes, oldTrunc = idxBytes, idxTrunc
		} else {
			oldBytes, oldTrunc = gitShowCapped(ctx, target, "HEAD:"+relPath)
		}
		full := filepath.Join(target, relPath)
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			newBytes, newTrunc = readFileCapped(full, maxDiffContentBytes)
		}
		diffArgs = []string{"diff", "--", relPath}
	}

	if isBinaryBytes(oldBytes) || isBinaryBytes(newBytes) {
		resp.Binary = true
		resp.Unified = fmt.Sprintf("Binary file %s differs", relPath)
		return resp, nil
	}

	resp.OldContent = string(oldBytes)
	resp.NewContent = string(newBytes)
	resp.Truncated = oldTrunc || newTrunc

	unified, diffTrunc, err := runGitCapped(ctx, target, maxDiffContentBytes, diffArgs...)
	if err == nil && strings.TrimSpace(unified) != "" {
		if diffTrunc {
			unified += "\n... (truncated)\n"
			resp.Truncated = true
		}
		resp.Unified = unified
		resp.Additions, resp.Deletions = countUnifiedStats(unified)
		return resp, nil
	}

	// Untracked or newly added file without git diff output: synthesize unified diff.
	if len(oldBytes) == 0 && len(newBytes) > 0 {
		lines := splitLines(resp.NewContent)
		var b strings.Builder
		fmt.Fprintf(&b, "--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", relPath, len(lines))
		for _, l := range lines {
			b.WriteByte('+')
			b.WriteString(l)
			b.WriteByte('\n')
		}
		resp.Unified = b.String()
		resp.Additions = len(lines)
		return resp, nil
	}

	if len(oldBytes) > 0 && len(newBytes) == 0 {
		lines := splitLines(resp.OldContent)
		var b strings.Builder
		fmt.Fprintf(&b, "--- a/%s\n+++ /dev/null\n@@ -1,%d +0,0 @@\n", relPath, len(lines))
		for _, l := range lines {
			b.WriteByte('-')
			b.WriteString(l)
			b.WriteByte('\n')
		}
		resp.Unified = b.String()
		resp.Deletions = len(lines)
		return resp, nil
	}

	return resp, nil
}

// StageGitFiles performs stage, unstage, or discard on validated relative paths.
func (s *Server) StageGitFiles(ctx context.Context, machine string, req GitStageRequest) error {
	if len(req.Paths) == 0 {
		return errors.New("paths required")
	}
	for _, p := range req.Paths {
		if !isSafeRelPath(p) {
			return fmt.Errorf("invalid path %q", p)
		}
	}
	if !s.fleet.IsLocal(machine) {
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(req.Worktree, worktrees, s.repoRootPath())

	switch req.Action {
	case "stage":
		args := append([]string{"add", "--"}, req.Paths...)
		if _, err := runGit(ctx, target, args...); err != nil {
			return err
		}
	case "unstage":
		args := append([]string{"reset", "HEAD", "--"}, req.Paths...)
		if _, err := runGit(ctx, target, args...); err != nil {
			return err
		}
	case "discard":
		for _, rel := range req.Paths {
			// Check if tracked; if untracked remove file, else checkout from index/HEAD.
			if _, err := runGit(ctx, target, "ls-files", "--error-unmatch", "--", rel); err != nil {
				_ = os.Remove(filepath.Join(target, rel))
			} else {
				if _, err := runGit(ctx, target, "checkout", "--", rel); err != nil {
					return err
				}
			}
		}
	default:
		return fmt.Errorf("unsupported action %q", req.Action)
	}

	s.gitCache.Forget(machine)
	s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	return nil
}

// CommitGit commits staged changes in the selected worktree.
func (s *Server) CommitGit(ctx context.Context, machine string, req GitCommitRequest) (GitCommitResponse, error) {
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return GitCommitResponse{}, errors.New("commit message required")
	}
	if !s.fleet.IsLocal(machine) {
		firstLine, _, _ := strings.Cut(msg, "\n")
		res := GitCommitResponse{SHA: "a4f91c2", Summary: firstLine}
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
		return res, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(req.Worktree, worktrees, s.repoRootPath())

	if _, err := runGit(ctx, target, "commit", "-m", msg); err != nil {
		return GitCommitResponse{}, err
	}
	sha, err := runGit(ctx, target, "rev-parse", "--short=8", "HEAD")
	if err != nil {
		sha = "HEAD"
	}
	firstLine, _, _ := strings.Cut(msg, "\n")
	s.gitCache.Forget(machine)
	s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	return GitCommitResponse{
		SHA:     strings.TrimSpace(sha),
		Summary: firstLine,
	}, nil
}

// SearchFiles returns fuzzy-matched workspace paths for @file mentions.
func (s *Server) SearchFiles(ctx context.Context, machine, requestedWorktree, query string) []string {
	if !s.fleet.IsLocal(machine) {
		return fuzzyFilterFiles(demoFilesForMachine(machine), query, maxSearchFiles)
	}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(requestedWorktree, worktrees, s.repoRootPath())

	all := s.filesCache.Do(target, false, func() any {
		out, err := runGit(ctx, target, "ls-files", "--cached", "--others", "--exclude-standard")
		if err != nil {
			return []string{}
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		clean := make([]string, 0, len(lines))
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l != "" {
				clean = append(clean, l)
			}
		}
		return clean
	}).([]string)

	return fuzzyFilterFiles(all, query, maxSearchFiles)
}

func fuzzyFilterFiles(files []string, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		path  string
		score int
		depth int
	}

	if q == "" {
		var ranked []scored
		for _, f := range files {
			lower := strings.ToLower(f)
			if isAgentSkillAssetPath(lower) || isBinaryOrMediaPath(lower) {
				continue
			}
			ranked = append(ranked, scored{
				path:  f,
				score: sourcePathBonus(lower),
				depth: strings.Count(f, "/"),
			})
		}
		sort.Slice(ranked, func(i, j int) bool {
			if ranked[i].score != ranked[j].score {
				return ranked[i].score > ranked[j].score
			}
			if ranked[i].depth != ranked[j].depth {
				return ranked[i].depth < ranked[j].depth
			}
			return ranked[i].path < ranked[j].path
		})
		if len(ranked) > limit {
			ranked = ranked[:limit]
		}
		out := make([]string, 0, len(ranked))
		for _, m := range ranked {
			out = append(out, m.path)
		}
		return out
	}

	var matches []scored
	for _, f := range files {
		lower := strings.ToLower(f)
		sc, ok := fuzzyScore(lower, q)
		if ok {
			matches = append(matches, scored{
				path:  f,
				score: sc + sourcePathBonus(lower),
				depth: strings.Count(f, "/"),
			})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m.path)
	}
	return out
}

func isAgentSkillAssetPath(lowerPath string) bool {
	return strings.HasPrefix(lowerPath, ".agents/skills/") && strings.Contains(lowerPath, "/assets/")
}

func isBinaryOrMediaPath(lowerPath string) bool {
	switch filepath.Ext(lowerPath) {
	case ".webp", ".png", ".jpg", ".jpeg", ".gif", ".ico", ".bmp", ".avif",
		".woff", ".woff2", ".ttf", ".otf", ".eot",
		".mp4", ".mov", ".webm", ".mp3", ".wav",
		".pdf", ".zip", ".tar", ".gz", ".bin", ".wasm":
		return true
	default:
		return false
	}
}

func isHiddenOrDotPath(lowerPath string) bool {
	for _, seg := range strings.Split(lowerPath, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func sourcePathBonus(lowerPath string) int {
	bonus := 0
	if isBinaryOrMediaPath(lowerPath) {
		bonus -= 300
	}
	if isAgentSkillAssetPath(lowerPath) {
		bonus -= 200
	}
	if isHiddenOrDotPath(lowerPath) {
		return bonus - 220
	}
	for _, prefix := range []string{"apps/", "internal/", "cmd/", "packages/", "src/", "pkg/", "lib/"} {
		if strings.HasPrefix(lowerPath, prefix) {
			return bonus + 120
		}
	}
	if strings.HasPrefix(lowerPath, "docs/") {
		return bonus + 90
	}
	if !strings.Contains(lowerPath, "/") {
		return bonus + 80
	}
	return bonus + 40
}

func fuzzyScore(candidate, query string) (int, bool) {
	base := filepath.Base(candidate)
	if base == query {
		return 1000, true
	}
	if strings.HasPrefix(base, query) {
		return 800 - len(base), true
	}
	if strings.Contains(base, query) {
		return 600 - len(candidate), true
	}
	if strings.Contains(candidate, query) {
		return 400 - len(candidate), true
	}
	// Subsequence match
	qi := 0
	consec := 0
	score := 100
	for ci := 0; ci < len(candidate) && qi < len(query); ci++ {
		if candidate[ci] == query[qi] {
			qi++
			consec++
			score += consec * 5
		} else {
			consec = 0
		}
	}
	if qi == len(query) {
		return score - len(candidate), true
	}
	return 0, false
}

// ---------- Demo Git Data for Non-Local Machines ----------

func (s *Server) demoGitState(machine, _ string) GitState {
	switch machine {
	case "billing-api":
		wt := "/home/dev/billing-api"
		return GitState{
			Worktrees: []Worktree{
				{Path: wt, Name: "billing-api", Branch: "fix/stripe-dispute-idempotency", IsPrimary: true, DirtyCount: 2},
			},
			ActiveWorktree: wt,
			TrackedCount:   2,
			UntrackedCount: 0,
			Ahead:          1,
			Behind:         0,
			Files: []GitFileChange{
				{Path: "internal/stripe/dispute_handler.go", Status: "M", Staged: false, Additions: 14, Deletions: 2},
				{Path: "internal/stripe/dispute_handler_test.go", Status: "M", Staged: false, Additions: 14, Deletions: 0},
			},
		}
	default:
		wt := "/home/dev/" + machine
		if m, ok := s.fleet.Get(machine); ok && m.DefaultRepo != "" {
			wt = m.DefaultRepo
		}
		return GitState{
			Worktrees: []Worktree{
				{Path: wt, Name: machine, Branch: "main", IsPrimary: true, DirtyCount: 0},
			},
			ActiveWorktree: wt,
			TrackedCount:   0,
			UntrackedCount: 0,
			Files:          []GitFileChange{},
		}
	}
}

func (s *Server) demoGitDiff(machine, relPath string) GitDiffResponse {
	if machine == "billing-api" && relPath == "internal/stripe/dispute_handler.go" {
		oldCode := `package stripe

import (
	"context"
	"fmt"
)

func (h *Handler) HandleDispute(ctx context.Context, evt Event) error {
	chargeID := evt.Data.ChargeID
	if err := h.ledger.HoldFunds(ctx, chargeID, evt.Data.Amount); err != nil {
		return fmt.Errorf("hold funds: %w", err)
	}
	return h.notifier.SendDisputeAlert(ctx, chargeID)
}
`
		newCode := `package stripe

import (
	"context"
	"fmt"
)

func (h *Handler) HandleDispute(ctx context.Context, evt Event) error {
	if evt.ID == "" {
		return fmt.Errorf("missing stripe event id")
	}
	key := "dispute:" + evt.ID
	acquired, err := h.idempotency.Claim(ctx, key)
	if err != nil {
		return fmt.Errorf("claim idempotency key %s: %w", key, err)
	}
	if !acquired {
		return nil // duplicate webhook delivery already processed
	}
	chargeID := evt.Data.ChargeID
	if err := h.ledger.HoldFundsWithKey(ctx, key, chargeID, evt.Data.Amount); err != nil {
		_ = h.idempotency.Release(ctx, key)
		return fmt.Errorf("hold funds for %s: %w", chargeID, err)
	}
	return h.notifier.SendDisputeAlert(ctx, chargeID)
}
`
		unified := `--- a/internal/stripe/dispute_handler.go
+++ b/internal/stripe/dispute_handler.go
@@ -7,8 +7,20 @@ import (
 
 func (h *Handler) HandleDispute(ctx context.Context, evt Event) error {
+	if evt.ID == "" {
+		return fmt.Errorf("missing stripe event id")
+	}
+	key := "dispute:" + evt.ID
+	acquired, err := h.idempotency.Claim(ctx, key)
+	if err != nil {
+		return fmt.Errorf("claim idempotency key %s: %w", key, err)
+	}
+	if !acquired {
+		return nil // duplicate webhook delivery already processed
+	}
 	chargeID := evt.Data.ChargeID
-	if err := h.ledger.HoldFunds(ctx, chargeID, evt.Data.Amount); err != nil {
-		return fmt.Errorf("hold funds: %w", err)
+	if err := h.ledger.HoldFundsWithKey(ctx, key, chargeID, evt.Data.Amount); err != nil {
+		_ = h.idempotency.Release(ctx, key)
+		return fmt.Errorf("hold funds for %s: %w", chargeID, err)
 	}
 	return h.notifier.SendDisputeAlert(ctx, chargeID)
 }`
		return GitDiffResponse{
			Path:       relPath,
			OldContent: oldCode,
			NewContent: newCode,
			Unified:    unified,
			Additions:  14,
			Deletions:  2,
		}
	}
	if machine == "billing-api" && relPath == "internal/stripe/dispute_handler_test.go" {
		oldCode := `package stripe

import "testing"

func TestHandleDispute(t *testing.T) {
	h := newTestHandler(t)
	if err := h.HandleDispute(t.Context(), sampleDisputeEvent("evt_123")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
`
		newCode := `package stripe

import "testing"

func TestHandleDispute(t *testing.T) {
	h := newTestHandler(t)
	if err := h.HandleDispute(t.Context(), sampleDisputeEvent("evt_123")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHandleDisputeIdempotentReplay(t *testing.T) {
	h := newTestHandler(t)
	evt := sampleDisputeEvent("evt_replay_99")
	if err := h.HandleDispute(t.Context(), evt); err != nil {
		t.Fatalf("first delivery failed: %v", err)
	}
	if err := h.HandleDispute(t.Context(), evt); err != nil {
		t.Fatalf("replayed delivery failed: %v", err)
	}
	if got := h.ledger.HoldCount("ch_test"); got != 1 {
		t.Fatalf("expected 1 hold, got %d", got)
	}
}
`
		return GitDiffResponse{
			Path:       relPath,
			OldContent: oldCode,
			NewContent: newCode,
			Unified:    "--- a/" + relPath + "\n+++ b/" + relPath + "\n@@ -8,3 +8,17 @@ func TestHandleDispute(t *testing.T) {\n \t}\n }\n+\n+func TestHandleDisputeIdempotentReplay(t *testing.T) {\n+\th := newTestHandler(t)\n+\tevt := sampleDisputeEvent(\"evt_replay_99\")\n+\tif err := h.HandleDispute(t.Context(), evt); err != nil {\n+\t\tt.Fatalf(\"first delivery failed: %v\", err)\n+\t}\n+\tif err := h.HandleDispute(t.Context(), evt); err != nil {\n+\t\tt.Fatalf(\"replayed delivery failed: %v\", err)\n+\t}\n+\tif got := h.ledger.HoldCount(\"ch_test\"); got != 1 {\n+\t\tt.Fatalf(\"expected 1 hold, got %d\", got)\n+\t}\n+}\n",
			Additions:  14,
			Deletions:  0,
		}
	}
	return GitDiffResponse{Path: relPath}
}

func demoFilesForMachine(machine string) []string {
	if machine == "billing-api" {
		return []string{
			"cmd/billing-api/main.go",
			"internal/stripe/dispute_handler.go",
			"internal/stripe/dispute_handler_test.go",
			"internal/stripe/webhook_verify.go",
			"internal/ledger/holds.go",
			"go.mod",
		}
	}
	return []string{
		"cmd/monitor/main.go",
		"internal/slo/burn_rate.go",
		"internal/alerts/pager.go",
		"config/rules.yaml",
	}
}

// ---------- Git Helpers ----------

// noGitLock keeps `git status` from writing back what it learned about the
// index. That write holds the repository's index.lock: a commit at the same
// moment fails, and a status that is killed leaves the lock for good.
const noGitLock = "--no-optional-locks"

func runGitCapped(ctx context.Context, dir string, maxBytes int, args ...string) (string, bool, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{noGitLock, "-C", dir}, args...)...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &cappedBuffer{buf: &out, max: maxBytes + 1}
	cmd.Stderr = &cappedBuffer{buf: &stderr, max: 8192}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		verb := "git"
		if len(args) > 0 {
			verb = args[0]
		}
		return "", false, fmt.Errorf("git %s: %s", verb, msg)
	}
	b := out.Bytes()
	if len(b) > maxBytes {
		return string(trimUTF8Bytes(b[:maxBytes])), true, nil
	}
	return string(b), false, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{noGitLock, "-C", dir}, args...)...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.String(), nil
}

func currentBranchInfo(ctx context.Context, dir string) (string, int, int) {
	out, err := runGit(ctx, dir, "status", "--porcelain=v1", "-b")
	if err != nil {
		return "", 0, 0
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "## ") {
			return parseBranchHeader(strings.TrimPrefix(line, "## "))
		}
	}
	return "", 0, 0
}

func parseBranchHeader(header string) (branch string, ahead, behind int) {
	branch = header
	if idx := strings.Index(header, "..."); idx >= 0 {
		branch = header[:idx]
	} else if idx := strings.Index(header, " ["); idx >= 0 {
		branch = header[:idx]
	}
	if lb := strings.Index(header, "["); lb >= 0 {
		rb := strings.Index(header[lb:], "]")
		if rb > 0 {
			inner := header[lb+1 : lb+rb]
			for _, part := range strings.Split(inner, ",") {
				part = strings.TrimSpace(part)
				if strings.HasPrefix(part, "ahead ") {
					ahead, _ = strconv.Atoi(strings.TrimPrefix(part, "ahead "))
				} else if strings.HasPrefix(part, "behind ") {
					behind, _ = strconv.Atoi(strings.TrimPrefix(part, "behind "))
				}
			}
		}
	}
	return strings.TrimSpace(branch), ahead, behind
}

func parseNumstat(ctx context.Context, dir string, staged bool) map[string][2]int {
	args := []string{"diff", "--numstat"}
	if staged {
		args = append(args, "--cached")
	}
	out, err := runGit(ctx, dir, args...)
	if err != nil {
		return nil
	}
	res := make(map[string][2]int)
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		add, _ := strconv.Atoi(parts[0])
		del, _ := strconv.Atoi(parts[1])
		res[parts[2]] = [2]int{add, del}
	}
	return res
}

func gitShowCapped(ctx context.Context, dir, spec string) ([]byte, bool) {
	b, trunc, _ := gitShowCappedErr(ctx, dir, spec)
	return b, trunc
}

func gitShowCappedErr(ctx context.Context, dir, spec string) ([]byte, bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "show", spec)
	var out bytes.Buffer
	cmd.Stdout = &cappedBuffer{buf: &out, max: maxDiffContentBytes + 1}
	if err := cmd.Run(); err != nil {
		return nil, false, err
	}
	b := out.Bytes()
	if len(b) > maxDiffContentBytes {
		return b[:maxDiffContentBytes], true, nil
	}
	return b, false, nil
}

type cappedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			c.buf.Write(p[:rem])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func readFileCapped(path string, maxBytes int) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	// Size the initial buffer from Stat() (capped to maxBytes+1) instead of
	// allocating maxBytes+1 upfront for every tiny untracked file.
	initCap := 4096
	if info, serr := f.Stat(); serr == nil && info.Size() >= 0 {
		sz := int(info.Size()) + 1
		if sz > maxBytes+1 {
			sz = maxBytes + 1
		}
		if sz > 0 {
			initCap = sz
		}
	}
	var buf bytes.Buffer
	buf.Grow(initCap)
	_, _ = buf.ReadFrom(io.LimitReader(f, int64(maxBytes)+1))
	b := buf.Bytes()
	if len(b) > maxBytes {
		return b[:maxBytes], true
	}
	return b, false
}

func isBinaryBytes(b []byte) bool {
	check := b
	if len(check) > 8192 {
		check = check[:8192]
	}
	return bytes.IndexByte(check, 0) >= 0
}

func normalizeGitStatusByte(c byte) string {
	switch c {
	case 'A':
		return "A"
	case 'D':
		return "D"
	case 'R', 'C':
		return "R"
	case '?':
		return "U"
	default:
		return "M"
	}
}

func countNonEmptyLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func countFileLinesCapped(path string) int {
	b, _ := readFileCapped(path, 256<<10)
	if len(b) == 0 || isBinaryBytes(b) {
		return 0
	}
	return bytes.Count(b, []byte{'\n'}) + 1
}

func countUnifiedStats(u string) (adds, dels int) {
	for _, line := range strings.Split(u, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			adds++
		} else if strings.HasPrefix(line, "-") {
			dels++
		}
	}
	return adds, dels
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func isSafeRelPath(p string) bool {
	if p == "" || filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return false
	}
	c := filepath.Clean(p)
	return c != ".." && !strings.HasPrefix(c, "../")
}

func absOr(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, strings.TrimPrefix(p, "~/"))
		}
	}
	return p
}
