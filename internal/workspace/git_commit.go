package workspace

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// One commit, for a proof a person opens from a goal
// (docs/interfaces/workspace-goals.md, "A commit as proof").

const (
	maxCommitPatchBytes = 512 << 10
	maxCommitFiles      = 500
)

type GitCommitFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
}

type GitCommitView struct {
	SHA        string          `json:"sha"`
	Subject    string          `json:"subject"`
	AuthorTime string          `json:"author_time"`
	Files      []GitCommitFile `json:"files"`
	Additions  int             `json:"additions"`
	Deletions  int             `json:"deletions"`
	Patch      string          `json:"patch"`
	// Truncated says that the patch, or the list of files, was cut.
	Truncated bool `json:"truncated"`
}

var (
	errCommitNotFound = errors.New("no such commit in this worktree")
	errBadCommit      = errors.New("a commit is named by 7 to 40 hex characters")
	errBadWorktree    = errors.New("no such worktree in this project")
)

func isCommitSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// GetGitCommit reads one commit of a worktree the machine knows.
func (s *Server) GetGitCommit(ctx context.Context, machine, requestedWorktree, sha string) (GitCommitView, error) {
	if !isCommitSHA(sha) {
		return GitCommitView{}, errBadCommit
	}
	if !s.fleet.IsLocal(machine) {
		return GitCommitView{}, errCommitNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	target := s.repoRootPath()
	if wt := strings.TrimSpace(requestedWorktree); wt != "" {
		matched, ok := matchStrictWorktree(wt, s.homeDir, DiscoverWorktrees(ctx, s.repoRootPath()))
		if !ok {
			return GitCommitView{}, errBadWorktree
		}
		target = matched
	}
	if target == "" {
		return GitCommitView{}, errBadWorktree
	}

	commit := sha + "^{commit}"
	head, err := runGit(ctx, target, "show", "-s", "--format=%H%x00%aI%x00%s", commit)
	if err != nil {
		return GitCommitView{}, errCommitNotFound
	}
	parts := strings.SplitN(strings.TrimRight(head, "\n"), "\x00", 3)
	if len(parts) != 3 {
		return GitCommitView{}, errCommitNotFound
	}
	resp := GitCommitView{SHA: parts[0], AuthorTime: parts[1], Subject: parts[2], Files: []GitCommitFile{}}

	// -m --first-parent shows a merge as what it brought to its first parent.
	resp.readDiff(ctx, target, "show", "--format=", "-M", "-m", "--first-parent", commit)
	return resp, nil
}

func (s *Server) handleGitCommitShow(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	commit, err := s.GetGitCommit(r.Context(), m, r.URL.Query().Get("worktree"), r.PathValue("sha"))
	switch {
	case errors.Is(err, errCommitNotFound):
		writeJSONErrorWithCode(w, http.StatusNotFound, "no_commit", err.Error())
	case err != nil:
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		writeJSON(w, http.StatusOK, commit)
	}
}

// readDiff fills in the files with their counts and the patch of a
// git command that prints a diff. args[0] is the command.
func (resp *GitCommitView) readDiff(ctx context.Context, dir string, args ...string) {
	with := func(flag string) []string {
		return append([]string{args[0], flag}, args[1:]...)
	}
	stat, _, err := runGitCapped(ctx, dir, 1<<20, with("--numstat")...)
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(stat), "\n") {
			f := strings.SplitN(line, "\t", 3)
			if len(f) != 3 {
				continue
			}
			if len(resp.Files) >= maxCommitFiles {
				resp.Truncated = true
				break
			}
			file := GitCommitFile{Path: f[2]}
			if f[0] == "-" {
				file.Binary = true
			} else {
				file.Additions, _ = strconv.Atoi(f[0])
				file.Deletions, _ = strconv.Atoi(f[1])
			}
			resp.Additions += file.Additions
			resp.Deletions += file.Deletions
			resp.Files = append(resp.Files, file)
		}
	}
	if text, cut, err := runGitCapped(ctx, dir, maxCommitPatchBytes, with("--patch")...); err == nil {
		resp.Patch = text
		resp.Truncated = resp.Truncated || cut
	}
}
