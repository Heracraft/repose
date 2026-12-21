package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	gitBranchListTimeout       = 6 * time.Second
	gitWorktreeTimeout         = 20 * time.Second
	gitShipTimeout             = 45 * time.Second
	ghPRProbeTimeout           = 3 * time.Second
	maxWorktreePathRetryRounds = 8
)

var (
	errDefaultBranchGuard = errors.New("refusing to ship directly on default branch without confirmation or a new feature branch")
	errTurnRunningOnWT    = errors.New("cannot mutate or switch branches while a turn is running in this checkout")
	branchSlugCleanRE     = regexp.MustCompile(`[^a-z0-9]+`)
)

// validateHTTPURL returns a sanitized http/https URL with a non-empty host, or false.
func validateHTTPURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return "", false
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return "", false
	}
	return u.String(), true
}

// isValidGitBranchName validates a git branch name against ref-format rules,
// flag injection, path traversal, and reserved internal checkpoint refs.
func isValidGitBranchName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") {
		return false
	}
	if strings.HasPrefix(name, checkpointRefPrefix) || strings.HasPrefix(name, "refs/") {
		return false
	}
	if strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".lock") {
		return false
	}
	if name == "@" || name == "HEAD" {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '~', '^', ':', '?', '*', '[', '\\':
			return false
		}
	}
	return true
}

// validateGitBranchName runs both lexical checks and `git check-ref-format --branch`.
func validateGitBranchName(ctx context.Context, dir, name string) bool {
	if !isValidGitBranchName(name) {
		return false
	}
	if strings.TrimSpace(dir) == "" {
		return true
	}
	_, err := runGit(ctx, dir, "check-ref-format", "--branch", name)
	return err == nil
}

func sanitizeWorktreeSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "/", "-")
	s = branchSlugCleanRE.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" {
		s = "wt-" + shortRandHex(3)
	}
	return s
}

func generateAutoBranchName(hint string, changedFiles []string) string {
	base := strings.TrimSpace(hint)
	if base == "" && len(changedFiles) > 0 {
		base = strings.TrimSuffix(filepath.Base(changedFiles[0]), filepath.Ext(changedFiles[0]))
	}
	slug := sanitizeWorktreeSlug(base)
	if slug == "" {
		slug = "changes"
	}
	return fmt.Sprintf("ws/%s-%s", slug, shortRandHex(2))
}

func generateAutoCommitMessage(files []string) string {
	if len(files) == 0 {
		return "Update workspace changes"
	}
	if len(files) == 1 {
		return fmt.Sprintf("Update %s", filepath.Base(files[0]))
	}
	dir := filepath.Dir(files[0])
	sameDir := dir != "." && dir != ""
	if sameDir {
		for _, f := range files[1:] {
			if filepath.Dir(f) != dir {
				sameDir = false
				break
			}
		}
	}
	if sameDir {
		return fmt.Sprintf("Update %d files in %s", len(files), dir)
	}
	return fmt.Sprintf("Update %s and %d other files", filepath.Base(files[0]), len(files)-1)
}

func detectDefaultBranch(ctx context.Context, dir string, localBranches []string) string {
	if ref, err := runGit(ctx, dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		b := strings.TrimPrefix(strings.TrimSpace(ref), "origin/")
		if b != "" && isValidGitBranchName(b) {
			return b
		}
	}
	for _, cand := range []string{"main", "master"} {
		for _, b := range localBranches {
			if b == cand {
				return cand
			}
		}
	}
	if len(localBranches) > 0 {
		return localBranches[0]
	}
	return "main"
}

func detectAheadOfDefault(ctx context.Context, dir, currentBranch, defaultBranch string) int {
	if currentBranch == "" || defaultBranch == "" || currentBranch == defaultBranch || currentBranch == "HEAD" {
		return 0
	}
	if !isValidGitBranchName(defaultBranch) || strings.HasPrefix(defaultBranch, "-") {
		return 0
	}
	var base string
	if _, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+defaultBranch); err == nil {
		base = "refs/remotes/origin/" + defaultBranch
	} else if _, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+defaultBranch); err == nil {
		base = "refs/heads/" + defaultBranch
	} else {
		return 0
	}
	out, err := runGit(ctx, dir, "rev-list", "--count", base+"..HEAD", "--")
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	return n
}

func probeOpenPR(ctx context.Context, dir, branch string) *GitPRInfo {
	branch = strings.TrimSpace(branch)
	if !isValidGitBranchName(branch) || strings.HasPrefix(branch, "-") {
		return nil
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return nil
	}
	pCtx, cancel := context.WithTimeout(ctx, ghPRProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(pCtx, "gh", "pr", "view", "--json", "number,title,url,state,isDraft,headRefName,baseRefName", "--", branch)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil
	}
	var raw struct {
		Number      int    `json:"number"`
		Title       string `json:"title"`
		URL         string `json:"url"`
		State       string `json:"state"`
		IsDraft     bool   `json:"isDraft"`
		HeadRefName string `json:"headRefName"`
		BaseRefName string `json:"baseRefName"`
	}
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil || raw.Number <= 0 {
		return nil
	}
	safeURL, ok := validateHTTPURL(raw.URL)
	if !ok {
		return nil
	}
	return &GitPRInfo{
		Number:      raw.Number,
		Title:       raw.Title,
		URL:         safeURL,
		State:       raw.State,
		IsDraft:     raw.IsDraft,
		HeadRefName: raw.HeadRefName,
		BaseRefName: raw.BaseRefName,
	}
}

func extractFirstSafeURL(stdout string) string {
	lines := splitNonEmptyLines(stdout)
	for i := len(lines) - 1; i >= 0; i-- {
		if safe, ok := validateHTTPURL(lines[i]); ok {
			return safe
		}
	}
	return ""
}

// GetGitBranches returns local/remote branches, worktrees, sync state, and optional PR info.
// Hidden refs under refs/workspace/checkpoints/ are always excluded.
func (s *Server) GetGitBranches(ctx context.Context, machine, requestedWorktree string) GitBranchesResponse {
	if !s.fleet.IsLocal(machine) {
		return s.demoGitBranches(machine, requestedWorktree)
	}

	ctx, cancel := context.WithTimeout(ctx, gitBranchListTimeout)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(requestedWorktree, worktrees, s.repoRootPath())

	top, _, isGit := resolveGitDirs(ctx, target)
	if !isGit {
		return GitBranchesResponse{
			IsGitRepo: false,
			Worktree:  target,
			Branches:  []GitBranchInfo{},
			Worktrees: []Worktree{},
		}
	}

	return s.inspectGitBranchesForTop(ctx, top, worktrees, true)
}

func (s *Server) inspectGitBranchesForTop(ctx context.Context, top string, worktrees []Worktree, probePR bool) GitBranchesResponse {
	wtByBranch := make(map[string]string, len(worktrees))
	for _, wt := range worktrees {
		if wt.Branch != "" && wt.Branch != "HEAD" {
			wtByBranch[wt.Branch] = wt.Path
		}
	}

	currentBranch, ahead, behind := currentBranchInfo(ctx, top)
	if currentBranch == "" || strings.HasPrefix(currentBranch, "No commits yet on ") {
		currentBranch = strings.TrimPrefix(currentBranch, "No commits yet on ")
	}
	if currentBranch == "" {
		if bOut, err := runGit(ctx, top, "branch", "--show-current"); err == nil {
			currentBranch = strings.TrimSpace(bOut)
		}
	}
	if currentBranch == "" {
		currentBranch = "HEAD"
	}

	remotesOut, _ := runGit(ctx, top, "remote")
	hasRemote := strings.TrimSpace(remotesOut) != ""

	// List local branches strictly under refs/heads (never refs/workspace/checkpoints/).
	localOut, _ := runGit(ctx, top, "for-each-ref", "--format=%(refname)\t%(refname:short)\t%(upstream:short)", "refs/heads")
	localSeen := make(map[string]bool)
	localNames := make([]string, 0)
	branches := make([]GitBranchInfo, 0)
	for _, line := range strings.Split(localOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		fullRef := parts[0]
		if isCheckpointRef(fullRef) {
			continue
		}
		name := strings.TrimSpace(parts[1])
		if name == "" {
			continue
		}
		upstream := ""
		if len(parts) >= 3 {
			upstream = strings.TrimSpace(parts[2])
		}
		localSeen[name] = true
		localNames = append(localNames, name)
		bi := GitBranchInfo{
			Name:         name,
			IsCurrent:    name == currentBranch,
			IsRemote:     false,
			WorktreePath: wtByBranch[name],
			Upstream:     upstream,
		}
		if bi.IsCurrent {
			bi.Ahead = ahead
			bi.Behind = behind
		}
		branches = append(branches, bi)
	}

	if currentBranch != "" && currentBranch != "HEAD" && !localSeen[currentBranch] {
		localSeen[currentBranch] = true
		localNames = append(localNames, currentBranch)
		branches = append(branches, GitBranchInfo{
			Name:         currentBranch,
			IsCurrent:    true,
			WorktreePath: top,
		})
	}

	defaultBranch := detectDefaultBranch(ctx, top, localNames)
	for i := range branches {
		if branches[i].Name == defaultBranch {
			branches[i].IsDefault = true
		}
	}

	// List remote branches under refs/remotes (excluding symbolic HEAD and checkpoint refs).
	remoteOut, _ := runGit(ctx, top, "for-each-ref", "--format=%(refname)\t%(refname:short)", "refs/remotes")
	for _, line := range strings.Split(remoteOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		fullRef := parts[0]
		if isCheckpointRef(fullRef) || strings.HasSuffix(fullRef, "/HEAD") {
			continue
		}
		shortName := strings.TrimSpace(parts[1])
		if shortName == "" || strings.HasSuffix(shortName, "/HEAD") {
			continue
		}
		bareName := shortName
		if idx := strings.Index(shortName, "/"); idx >= 0 {
			bareName = shortName[idx+1:]
		}
		if localSeen[bareName] {
			continue
		}
		branches = append(branches, GitBranchInfo{
			Name:      shortName,
			IsDefault: bareName == defaultBranch,
			IsRemote:  true,
		})
	}

	sort.Slice(branches, func(i, j int) bool {
		if branches[i].IsCurrent != branches[j].IsCurrent {
			return branches[i].IsCurrent
		}
		if branches[i].IsDefault != branches[j].IsDefault {
			return branches[i].IsDefault
		}
		if branches[i].IsRemote != branches[j].IsRemote {
			return !branches[i].IsRemote
		}
		return branches[i].Name < branches[j].Name
	})

	aheadOfDefault := detectAheadOfDefault(ctx, top, currentBranch, defaultBranch)
	var prInfo *GitPRInfo
	if probePR && hasRemote && currentBranch != "" && currentBranch != "HEAD" && currentBranch != defaultBranch {
		prInfo = probeOpenPR(ctx, top, currentBranch)
	}

	return GitBranchesResponse{
		IsGitRepo:      true,
		Worktree:       top,
		CurrentBranch:  currentBranch,
		DefaultBranch:  defaultBranch,
		HasRemote:      hasRemote,
		Ahead:          ahead,
		Behind:         behind,
		AheadOfDefault: aheadOfDefault,
		Branches:       branches,
		Worktrees:      worktrees,
		PR:             prInfo,
	}
}

func allocateSiblingWorktreePath(parentDir, basePrefix, slug string) (string, error) {
	for attempt := 0; attempt < maxWorktreePathRetryRounds; attempt++ {
		candidateName := basePrefix + "-" + slug
		if attempt > 0 {
			candidateName = basePrefix + "-" + slug + "-" + shortRandHex(3)
		}
		wtPath := filepath.Join(parentDir, candidateName)
		if filepath.Dir(wtPath) != parentDir {
			return "", errors.New("invalid worktree path")
		}
		// Use Lstat (not Stat) so dangling symlinks are detected as collisions.
		_, err := os.Lstat(wtPath)
		if errors.Is(err, os.ErrNotExist) {
			return wtPath, nil
		}
	}
	return "", errors.New("could not allocate an unused worktree directory path")
}

// CreateGitWorktree creates a new isolated sibling git worktree and branch.
func (s *Server) CreateGitWorktree(ctx context.Context, machine string, req CreateWorktreeRequest) (CreateWorktreeResponse, error) {
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = generateAutoBranchName(req.Path, nil)
	}
	if !isValidGitBranchName(branch) {
		return CreateWorktreeResponse{}, fmt.Errorf("invalid branch name %q", branch)
	}
	if !s.fleet.IsLocal(machine) {
		wt := Worktree{
			Path:      filepath.Join("/home/dev", machine+"-"+sanitizeWorktreeSlug(branch)),
			Name:      machine + "-" + sanitizeWorktreeSlug(branch),
			Branch:    branch,
			IsPrimary: false,
		}
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
		return CreateWorktreeResponse{Worktree: wt, Worktrees: []Worktree{wt}}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, gitWorktreeTimeout)
	defer cancel()

	primaryTop, _, ok := resolveGitDirs(ctx, s.repoRootPath())
	if !ok {
		return CreateWorktreeResponse{}, errors.New("repository is not a git checkout")
	}

	unlock := s.checkpoints.lockPath(primaryTop)
	defer unlock()

	if !validateGitBranchName(ctx, primaryTop, branch) {
		return CreateWorktreeResponse{}, fmt.Errorf("invalid branch name %q", branch)
	}

	if req.FromRemote {
		_, _ = runGit(ctx, primaryTop, "fetch", "--prune", "origin")
	}

	slug := sanitizeWorktreeSlug(req.Path)
	if strings.TrimSpace(req.Path) == "" {
		slug = sanitizeWorktreeSlug(branch)
	}
	wtPath, err := allocateSiblingWorktreePath(filepath.Dir(primaryTop), filepath.Base(primaryTop), slug)
	if err != nil {
		return CreateWorktreeResponse{}, err
	}

	// Determine whether branch already exists locally or on origin.
	_, localErr := runGit(ctx, primaryTop, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	_, remoteErr := runGit(ctx, primaryTop, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+branch)

	var args []string
	switch {
	case localErr == nil:
		for _, wt := range DiscoverWorktrees(ctx, primaryTop) {
			if wt.Branch == branch {
				return CreateWorktreeResponse{}, fmt.Errorf("branch %q is already checked out in %s", branch, wt.Name)
			}
		}
		args = []string{"worktree", "add", "--", wtPath, branch}
	case remoteErr == nil:
		args = []string{"worktree", "add", "-b", branch, "--", wtPath, "refs/remotes/origin/" + branch}
	default:
		args = []string{"worktree", "add", "-b", branch, "--", wtPath}
		base := strings.TrimSpace(req.BaseBranch)
		if base != "" {
			if !validateGitBranchName(ctx, primaryTop, base) {
				return CreateWorktreeResponse{}, fmt.Errorf("invalid base branch %q", base)
			}
			if req.FromRemote {
				if _, err := runGit(ctx, primaryTop, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+base); err == nil {
					base = "refs/remotes/origin/" + base
				}
			}
			args = append(args, base)
		} else if req.FromRemote {
			if ref, err := runGit(ctx, primaryTop, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
				originHead := strings.TrimSpace(ref)
				if originHead != "" && !strings.HasPrefix(originHead, "-") && strings.HasPrefix(originHead, "origin/") && isValidGitBranchName(strings.TrimPrefix(originHead, "origin/")) {
					args = append(args, "refs/remotes/"+originHead)
				}
			}
		}
	}

	if _, err := runGit(ctx, primaryTop, args...); err != nil {
		return CreateWorktreeResponse{}, err
	}

	s.gitCache.Forget(machine)
	s.filesCache.Forget(primaryTop)
	if s.runner != nil && s.runner.worktreesCache != nil {
		s.runner.worktreesCache.Forget(s.repoRootPath())
	}
	worktrees := DiscoverWorktrees(ctx, primaryTop)
	created := Worktree{
		Path:      wtPath,
		Name:      filepath.Base(wtPath),
		Branch:    branch,
		IsPrimary: false,
	}
	canonCreated := canonicalRepoPath(wtPath)
	for _, wt := range worktrees {
		if canonicalRepoPath(wt.Path) == canonCreated {
			created = wt
			break
		}
	}
	s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	s.log.Info("git worktree created",
		"event", "git_worktree_created",
		"machine", machine,
		"from_remote", req.FromRemote,
	)
	return CreateWorktreeResponse{
		Worktree:  created,
		Worktrees: worktrees,
	}, nil
}

// CheckoutGitBranch switches branches (or creates a new branch) in a worktree,
// refusing if any turn is currently running on that checkout.
func (s *Server) CheckoutGitBranch(ctx context.Context, machine string, req CheckoutBranchRequest) (CheckoutBranchResponse, error) {
	branch := strings.TrimSpace(req.Branch)
	if !isValidGitBranchName(branch) {
		return CheckoutBranchResponse{}, fmt.Errorf("invalid branch name %q", branch)
	}
	if !s.fleet.IsLocal(machine) {
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
		return CheckoutBranchResponse{Branch: branch, Worktree: req.Worktree}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, gitWorktreeTimeout)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(req.Worktree, worktrees, s.repoRootPath())
	top, _, ok := resolveGitDirs(ctx, target)
	if !ok {
		return CheckoutBranchResponse{}, errors.New("directory is not a git repository")
	}

	unlock := s.checkpoints.lockPath(top)
	defer unlock()

	if !validateGitBranchName(ctx, top, branch) {
		return CheckoutBranchResponse{}, fmt.Errorf("invalid branch name %q", branch)
	}

	if s.runner != nil && s.runner.HasActiveTurnForWorktree(ctx, machine, top) {
		return CheckoutBranchResponse{}, errTurnRunningOnWT
	}

	if req.Create {
		args := []string{"checkout", "-b", branch}
		if base := strings.TrimSpace(req.BaseBranch); base != "" {
			if !validateGitBranchName(ctx, top, base) {
				return CheckoutBranchResponse{}, fmt.Errorf("invalid base branch %q", base)
			}
			args = append(args, base)
		}
		if _, err := runGit(ctx, top, args...); err != nil {
			return CheckoutBranchResponse{}, err
		}
	} else {
		localBranch := branch
		if _, err := runGit(ctx, top, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			if _, err := runGit(ctx, top, "checkout", branch, "--"); err != nil {
				return CheckoutBranchResponse{}, err
			}
		} else if _, err := runGit(ctx, top, "show-ref", "--verify", "--quiet", "refs/remotes/"+branch); err == nil {
			if idx := strings.Index(branch, "/"); idx >= 0 {
				localBranch = branch[idx+1:]
			}
			if !validateGitBranchName(ctx, top, localBranch) {
				return CheckoutBranchResponse{}, fmt.Errorf("invalid branch name %q", localBranch)
			}
			if _, err := runGit(ctx, top, "checkout", "-b", localBranch, "--track", "refs/remotes/"+branch); err != nil {
				return CheckoutBranchResponse{}, err
			}
		} else if _, err := runGit(ctx, top, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
			if _, err := runGit(ctx, top, "checkout", "-b", branch, "--track", "refs/remotes/origin/"+branch); err != nil {
				return CheckoutBranchResponse{}, err
			}
		} else {
			return CheckoutBranchResponse{}, fmt.Errorf("branch %q not found", branch)
		}
		branch = localBranch
	}

	s.syncWorktreeBranchToThreads(machine, top, branch)
	s.gitCache.Forget(machine)
	if s.runner != nil && s.runner.worktreesCache != nil {
		s.runner.worktreesCache.Forget(s.repoRootPath())
	}
	s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	s.log.Info("git branch checked out",
		"event", "git_branch_checkout",
		"machine", machine,
		"created", req.Create,
	)
	return CheckoutBranchResponse{
		Branch:   branch,
		Worktree: top,
	}, nil
}

func (s *Server) syncWorktreeBranchToThreads(machine, worktreePath, branch string) {
	if s.runner == nil {
		return
	}
	want := canonicalRepoPath(worktreePath)
	s.runner.mu.Lock()
	for _, td := range s.runner.managed {
		if td == nil || td.Machine != machine {
			continue
		}
		wt := td.Worktree
		if wt == "" {
			wt = s.repoRootPath()
		}
		if canonicalRepoPath(wt) == want {
			td.Branch = branch
		}
	}
	s.runner.mu.Unlock()
}

// ShipGit executes the 1-click ship workflow: init / optional new branch -> stage & commit -> push -> open PR or pull.
func (s *Server) ShipGit(ctx context.Context, machine string, req GitShipRequest) (GitShipResponse, error) {
	action := strings.TrimSpace(req.Action)
	switch action {
	case "init", "commit", "push", "commit_push", "commit_push_pr", "push_pr", "create_pr", "pull":
	default:
		return GitShipResponse{}, fmt.Errorf("unsupported ship action %q", action)
	}

	if !s.fleet.IsLocal(machine) {
		return s.demoShipGit(machine, req), nil
	}

	ctx, cancel := context.WithTimeout(ctx, gitShipTimeout)
	defer cancel()

	worktrees := DiscoverWorktrees(ctx, s.repoRootPath())
	target := ResolveWorktreeByNameOrPath(req.Worktree, worktrees, s.repoRootPath())

	if action == "init" {
		unlock := s.checkpoints.lockPath(target)
		defer unlock()
		if _, _, ok := resolveGitDirs(ctx, target); !ok {
			if _, err := runGit(ctx, target, "init", "-b", "main"); err != nil {
				return GitShipResponse{}, err
			}
		}
		s.gitCache.Forget(machine)
		if s.runner != nil && s.runner.worktreesCache != nil {
			s.runner.worktreesCache.Forget(s.repoRootPath())
		}
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
		return GitShipResponse{
			Action:      action,
			Branch:      "main",
			Initialized: true,
		}, nil
	}

	top, _, ok := resolveGitDirs(ctx, target)
	if !ok {
		return GitShipResponse{}, errors.New("directory is not a git repository")
	}

	for _, f := range req.Files {
		if !isSafeRelPath(f) {
			return GitShipResponse{}, fmt.Errorf("invalid file path %q", f)
		}
	}

	// Acquire per-repo mutex BEFORE reading branch state and evaluating guards.
	unlock := s.checkpoints.lockPath(top)
	defer unlock()

	mutated := false
	defer func() {
		if !mutated {
			return
		}
		s.gitCache.Forget(machine)
		if s.runner != nil && s.runner.worktreesCache != nil {
			s.runner.worktreesCache.Forget(s.repoRootPath())
		}
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	}()

	branchInfo := s.inspectGitBranchesForTop(ctx, top, worktrees, false)
	currentBranch := branchInfo.CurrentBranch
	defaultBranch := branchInfo.DefaultBranch

	wantsPush := action == "push" || action == "commit_push" || action == "commit_push_pr" || action == "push_pr"
	wantsPR := action == "commit_push_pr" || action == "push_pr" || action == "create_pr"
	wantsCommit := action == "commit" || action == "commit_push" || action == "commit_push_pr"
	wantsCheckout := strings.TrimSpace(req.NewBranch) != ""

	// Guard against active turns on any mutating ship operation (pull, commit, branch switch).
	if (action == "pull" || wantsCommit || wantsCheckout) && s.runner != nil && s.runner.HasActiveTurnForWorktree(ctx, machine, top) {
		return GitShipResponse{}, errTurnRunningOnWT
	}

	// Default-branch safety guardrail: refuse direct push/PR on default branch unless
	// a new feature branch is requested or direct push was explicitly confirmed.
	onDefault := currentBranch == "" || currentBranch == defaultBranch
	if onDefault && !wantsCheckout {
		if wantsPR {
			return GitShipResponse{}, errDefaultBranchGuard
		}
		if wantsPush && !req.ConfirmDefaultBranch {
			return GitShipResponse{}, errDefaultBranchGuard
		}
	}

	resp := GitShipResponse{
		Action: action,
		Branch: currentBranch,
	}

	if action == "pull" {
		if _, err := runGit(ctx, top, "pull", "--ff-only"); err != nil {
			return GitShipResponse{}, err
		}
		mutated = true
		resp.Pulled = true
		return resp, nil
	}

	// Step 1: Optional new feature branch before committing/pushing.
	if nb := strings.TrimSpace(req.NewBranch); nb != "" {
		if nb == "auto" {
			changed := req.Files
			if len(changed) == 0 {
				changed = listChangedPaths(ctx, top)
			}
			hint := strings.TrimSpace(req.PRTitle)
			if hint == "" {
				hint = strings.TrimSpace(req.Message)
			}
			nb = generateAutoBranchName(hint, changed)
		}
		if !validateGitBranchName(ctx, top, nb) {
			return GitShipResponse{}, fmt.Errorf("invalid branch name %q", nb)
		}
		if _, err := runGit(ctx, top, "checkout", "-b", nb); err != nil {
			return GitShipResponse{}, err
		}
		mutated = true
		currentBranch = nb
		resp.Branch = nb
		resp.CreatedBranch = nb
		s.syncWorktreeBranchToThreads(machine, top, nb)
	}

	// Step 2: Stage & commit (using --literal-pathspecs and scoped commit when req.Files is specified
	// so unchecked previously-staged files are never accidentally committed).
	if wantsCommit {
		var commitFiles []string
		if len(req.Files) > 0 {
			addArgs := append([]string{"--literal-pathspecs", "add", "--"}, req.Files...)
			if _, err := runGit(ctx, top, addArgs...); err != nil {
				return GitShipResponse{}, err
			}
			diffArgs := append([]string{"--literal-pathspecs", "diff", "--cached", "--name-only", "--"}, req.Files...)
			stagedDiff, _ := runGit(ctx, top, diffArgs...)
			commitFiles = splitNonEmptyLines(stagedDiff)
			if len(commitFiles) == 0 {
				return GitShipResponse{}, errors.New("no changes to commit in selected files")
			}
		} else {
			if _, err := runGit(ctx, top, "add", "-A", "--", "."); err != nil {
				return GitShipResponse{}, err
			}
			stagedDiff, _ := runGit(ctx, top, "diff", "--cached", "--name-only")
			commitFiles = splitNonEmptyLines(stagedDiff)
			if len(commitFiles) == 0 {
				return GitShipResponse{}, errors.New("no changes to commit")
			}
		}

		msg := strings.TrimSpace(req.Message)
		if msg == "" {
			msg = generateAutoCommitMessage(commitFiles)
		}
		if len(req.Files) > 0 {
			commitArgs := append([]string{"--literal-pathspecs", "commit", "-m", msg, "--"}, req.Files...)
			if _, err := runGit(ctx, top, commitArgs...); err != nil {
				return GitShipResponse{}, err
			}
		} else {
			if _, err := runGit(ctx, top, "commit", "-m", msg); err != nil {
				return GitShipResponse{}, err
			}
		}
		mutated = true
		sha, err := runGit(ctx, top, "rev-parse", "--short=8", "HEAD")
		if err != nil {
			sha = "HEAD"
		}
		firstLine, _, _ := strings.Cut(msg, "\n")
		resp.CommitSHA = strings.TrimSpace(sha)
		resp.CommitSummary = firstLine
	}

	// Step 3: Push.
	if wantsPush {
		if _, err := runGit(ctx, top, "push", "-u", "origin", "HEAD"); err != nil {
			return GitShipResponse{}, err
		}
		mutated = true
		resp.Pushed = true
	}

	// Step 4: Create PR via gh CLI.
	if wantsPR {
		if _, err := exec.LookPath("gh"); err != nil {
			return GitShipResponse{}, errors.New("gh CLI is not installed on this machine")
		}
		prTitle := strings.TrimSpace(req.PRTitle)
		if prTitle == "" {
			prTitle = resp.CommitSummary
		}
		if prTitle == "" {
			if subj, err := runGit(ctx, top, "log", "-1", "--format=%s"); err == nil {
				prTitle = strings.TrimSpace(subj)
			}
		}
		if prTitle == "" {
			prTitle = currentBranch
		}
		prBody := strings.TrimSpace(req.PRBody)
		baseBranch := strings.TrimSpace(req.BaseBranch)
		if baseBranch == "" {
			baseBranch = defaultBranch
		}
		if baseBranch != "" && !validateGitBranchName(ctx, top, baseBranch) {
			return GitShipResponse{}, fmt.Errorf("invalid base branch %q", baseBranch)
		}

		// Use --flag=value form so titles/bodies starting with '-' are never parsed as flags.
		ghArgs := []string{"pr", "create", "--title=" + prTitle, "--body=" + prBody}
		if baseBranch != "" && baseBranch != currentBranch {
			ghArgs = append(ghArgs, "--base="+baseBranch)
		}
		if req.Draft {
			ghArgs = append(ghArgs, "--draft")
		}
		cmd := exec.CommandContext(ctx, "gh", ghArgs...)
		cmd.Dir = top
		var out, stderr bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			return GitShipResponse{}, fmt.Errorf("gh pr create: %s", msg)
		}
		mutated = true

		prInfo := probeOpenPR(ctx, top, currentBranch)
		if prInfo == nil {
			prInfo = &GitPRInfo{
				Title:       prTitle,
				URL:         extractFirstSafeURL(out.String()),
				State:       "OPEN",
				IsDraft:     req.Draft,
				HeadRefName: currentBranch,
				BaseRefName: baseBranch,
			}
		}
		resp.PR = prInfo
	}

	s.log.Info("git ship completed",
		"event", "git_ship_completed",
		"machine", machine,
		"action", action,
		"pushed", resp.Pushed,
		"has_pr", resp.PR != nil,
	)
	return resp, nil
}

func listChangedPaths(ctx context.Context, top string) []string {
	out, err := runGit(ctx, top, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if idx := strings.Index(p, " -> "); idx >= 0 {
			p = p[idx+4:]
		}
		p = strings.Trim(p, `"`)
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func (s *Server) demoGitBranches(machine, _ string) GitBranchesResponse {
	st := s.demoGitState(machine, "")
	cur := "main"
	if len(st.Worktrees) > 0 && st.Worktrees[0].Branch != "" {
		cur = st.Worktrees[0].Branch
	}
	branches := []GitBranchInfo{
		{Name: cur, IsCurrent: true, IsDefault: cur == "main", WorktreePath: st.ActiveWorktree, Ahead: st.Ahead, Behind: st.Behind},
	}
	if cur != "main" {
		branches = append(branches, GitBranchInfo{Name: "main", IsDefault: true})
	}
	return GitBranchesResponse{
		IsGitRepo:      true,
		Worktree:       st.ActiveWorktree,
		CurrentBranch:  cur,
		DefaultBranch:  "main",
		HasRemote:      true,
		Ahead:          st.Ahead,
		Behind:         st.Behind,
		AheadOfDefault: st.Ahead,
		Branches:       branches,
		Worktrees:      st.Worktrees,
	}
}

func (s *Server) demoShipGit(machine string, req GitShipRequest) GitShipResponse {
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Update workspace changes"
	}
	firstLine, _, _ := strings.Cut(msg, "\n")
	branch := "feat/demo-ship"
	if req.NewBranch != "" && req.NewBranch != "auto" {
		branch = req.NewBranch
	}
	res := GitShipResponse{
		Action:        req.Action,
		Branch:        branch,
		CommitSHA:     "b7e21d9",
		CommitSummary: firstLine,
		Pushed:        strings.Contains(req.Action, "push"),
		Pulled:        req.Action == "pull",
	}
	if strings.Contains(req.Action, "pr") {
		res.PR = &GitPRInfo{
			Number:      42,
			Title:       firstLine,
			URL:         "https://github.com/example/repo/pull/42",
			State:       "OPEN",
			HeadRefName: branch,
			BaseRefName: "main",
		}
	}
	s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	return res
}
