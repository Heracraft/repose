//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Second review of 8ac89382f: try to lose work.

func rv2Sync(t *testing.T, f *syncFixture, dir string, opts SyncOptions) error {
	t.Helper()
	_, err := syncGuest(context.Background(), f.target, dir, testSlug, opts)
	var ee *exitError
	if err != nil && errors.As(err, &ee) {
		t.Logf("sync from %s: exit %d: %s", filepath.Base(dir), ee.code, ee.msg)
	} else if err != nil {
		t.Logf("sync from %s: %v", filepath.Base(dir), err)
	} else {
		t.Logf("sync from %s: ok", filepath.Base(dir))
	}
	return err
}

func rv2Show(repo, spec string) string {
	out, err := exec.Command("git", "-C", repo, "show", spec).Output()
	if err != nil {
		return "<missing>"
	}
	return string(out)
}

func rv2Read(dir, rel string) string {
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

// rv2Everywhere reports whether body appears as p in any commit, stash
// or the working tree of repo.
func rv2Everywhere(t *testing.T, repo, p, body string) []string {
	t.Helper()
	var where []string
	if rv2Read(repo, p) == body {
		where = append(where, "worktree")
	}
	revs := mustRun(t, repo, "git", "rev-list", "--all", "--reflog")
	for _, r := range strings.Fields(revs) {
		if rv2Show(repo, r+":"+p) == body {
			where = append(where, "commit "+r[:7])
		}
	}
	st := mustRun(t, repo, "git", "stash", "list", "--format=%H")
	for _, s := range strings.Fields(st) {
		if rv2Show(repo, s+":"+p) == body {
			where = append(where, "stash "+s[:7])
		}
		if rv2Show(repo, s+"^3:"+p) == body {
			where = append(where, "stash-untracked "+s[:7])
		}
	}
	return where
}

func rv2Base(t *testing.T, f *syncFixture) {
	t.Helper()
	writeFiles(t, f.local, map[string]string{"p.txt": "1\n2\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "add", "p.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "base p")
	mustRun(t, f.local, "git", "push", "-q", "origin", "HEAD:main")
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
}

func rv2Graph(t *testing.T, g string) {
	t.Logf("guest:\n%s\nstatus:\n%s\nrecord:%q", mustRun(t, g, "git", "log", "--oneline", "--graph", "--all"), mustRun(t, g, "git", "status", "--short"), rv2Read(g, ".git/repose-synced-paths"))
}

// 1a. laptop commits p, agent edits p uncommitted, laptop syncs.
func TestRev2Seq1LaptopCommitsAgentEdits(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nLAPTOP\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop p")
	writeFiles(t, g, map[string]string{"p.txt": "1\n2\n3\n4\nAGENT\n"})
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil && rv2Read(g, "p.txt") != "1\n2\n3\n4\nAGENT\n" {
		if len(rv2Everywhere(t, g, "p.txt", "1\n2\n3\n4\nAGENT\n")) == 0 {
			t.Fatal("agent's uncommitted p lost")
		}
	}
	if err := rv2Sync(t, f, f.local, SyncOptions{StashRemote: true}); err != nil {
		t.Fatal(err)
	}
	rv2Graph(t, g)
	if w := rv2Everywhere(t, g, "p.txt", "1\n2\n3\n4\nAGENT\n"); len(w) == 0 {
		t.Fatal("agent's uncommitted p lost after --stash-machine")
	} else {
		t.Logf("agent's p at %v", w)
	}
	if got := rv2Show(g, "main:p.txt"); got != "1\nLAPTOP\n3\n4\n5\n" {
		t.Fatalf("main:p = %q", got)
	}
}

// 1b. same, with p in the record and the agent's other commits forcing a
// merge.
func TestRev2Seq1RecordedAndMerge(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nLAPTOP\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"X.txt": "x\n"})
	agentCommits(t, g, "agent other", "X.txt")
	writeFiles(t, g, map[string]string{"p.txt": "1\nLAPTOP\n3\n4\nAGENT\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop p")
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if w := rv2Everywhere(t, g, "p.txt", "1\nLAPTOP\n3\n4\nAGENT\n"); len(w) == 0 {
		t.Fatal("agent's uncommitted p lost")
	}
	if err == nil {
		if got := rv2Show(g, "main:p.txt"); got != "1\nLAPTOP\n3\n4\n5\n" {
			t.Fatalf("main:p = %q", got)
		}
	}
}

// 2a. agent commits p, laptop commits a different change to p.
func TestRev2Seq2BothCommit(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, g, map[string]string{"p.txt": "1\nAGENT\n3\n4\n5\n"})
	agentCommits(t, g, "agent p", "p.txt")
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nLAPTOP\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop p")
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		t.Fatalf("sync picked silently: main:p = %q", rv2Show(g, "main:p.txt"))
	}
}

// 2b. with p in the record: laptop synced r, agent built on r and
// committed, laptop built on r and committed.
func TestRev2Seq2BothCommitOverRecord(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"p.txt": "1\nR\nAGENT\n4\n5\n"})
	agentCommits(t, g, "agent p", "p.txt")
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR\nLAPTOP\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop p")
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		t.Fatalf("sync picked silently: main:p = %q", rv2Show(g, "main:p.txt"))
	}
}

// 2c. laptop syncs r; agent discards r and commits its own change from
// the base; laptop commits r. Git would conflict.
func TestRev2Seq2AgentDiscardedR(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	mustRun(t, g, "git", "checkout", "--", "p.txt")
	writeFiles(t, g, map[string]string{"p.txt": "1\nAGENT\n3\n4\n5\n"})
	agentCommits(t, g, "agent p", "p.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop r")
	// The conductor's ruling: the machine's commit may stand, but not
	// silently; the summary names each such path.
	sum, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	rv2Graph(t, g)
	if err == nil && !strings.Contains(strings.Join(sum.Warnings(), "\n"), "p.txt") {
		t.Errorf("silent pick: main:p = %q (laptop committed R, agent AGENT), warnings %q", rv2Show(g, "main:p.txt"), sum.Warnings())
	}
}

// 2d. agent commits the synced r (commit -A), then laptop commits a
// further change: the laptop's commit should win, the agent's is r.
func TestRev2Seq2AgentCommittedRLaptopMoves(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	agentCommits(t, g, "agent -A", "-A")
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR2\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop r2")
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	rv2Graph(t, g)
	if got := rv2Show(g, "main:p.txt"); got != "1\nR2\n3\n4\n5\n" {
		t.Fatalf("main:p = %q", got)
	}
}

// 3. k:<hash> across syncs; the laptop finally edits p, then commits it.
func TestRev2Seq3KeptRecord(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"p.txt": "1\nR\n3\nAGENT\n5\n"})
	agent := agentCommits(t, g, "agent p", "p.txt")
	for i, q := range []string{"q1\n", "q2\n"} {
		writeFiles(t, f.local, map[string]string{"q.txt": q})
		if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
		if !strings.Contains(rv2Read(g, ".git/repose-synced-paths"), "k:") {
			t.Fatalf("no k: record: %q", rv2Read(g, ".git/repose-synced-paths"))
		}
		wantFile(t, g, "p.txt", "1\nR\n3\nAGENT\n5\n")
	}
	// Laptop edits p (uncommitted) on a line the agent did not touch.
	writeFiles(t, f.local, map[string]string{"p.txt": "LAPTOP\nR\n3\n4\n5\n"})
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		t.Logf("uncommitted edit synced: guest p = %q", rv2Read(g, "p.txt"))
		if !strings.Contains(rv2Read(g, "p.txt"), "AGENT") && rv2Show(g, "main:p.txt") != "1\nR\n3\nAGENT\n5\n" {
			t.Fatal("agent's commit gone")
		}
	}
	// Laptop commits it and syncs.
	mustRun(t, f.local, "git", "add", "-A")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop p and q")
	err = rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		got := rv2Show(g, "main:p.txt")
		t.Logf("main:p = %q", got)
		wantOnBranchWith(t, g, agent)
		if !strings.Contains(got, "LAPTOP") || !strings.Contains(got, "AGENT") {
			t.Fatalf("a side's change silently gone: main:p = %q", got)
		}
	}
	// And a third variant: laptop goes back to R exactly and commits.
}

// 3b. k: record, then the laptop commits p exactly as synced (R) plus a
// change in another hunk, in two commits: R then R+laptop.
func TestRev2Seq3KeptThenLaptopCommitsTwice(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nR\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"p.txt": "1\nR\n3\nAGENT\n5\n"})
	agentCommits(t, g, "agent p", "p.txt")
	writeFiles(t, f.local, map[string]string{"q.txt": "q\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "-A")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop r")
	writeFiles(t, f.local, map[string]string{"p.txt": "LAPTOP\nR\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop more")
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		got := rv2Show(g, "main:p.txt")
		if !strings.Contains(got, "LAPTOP") || !strings.Contains(got, "AGENT") {
			t.Fatalf("a side's change silently gone: main:p = %q", got)
		}
	}
}

// 4a. a branch the agent named kept-<hex> is removed.
func TestRev2Seq4AgentsKeptNamedBranch(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	mustRun(t, g, "git", "branch", "kept-beef")
	writeFiles(t, f.local, map[string]string{"q.txt": "q\n"})
	mustRun(t, f.local, "git", "add", "q.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "q")
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if out := mustRun(t, g, "git", "branch", "--list", "kept-beef"); out == "" {
		t.Errorf("the agent's own branch kept-beef was deleted (its commits are in main)")
	}
}

// 4b. detached laptop: kept branch pruned when the laptop's detached
// HEAD contains it, then the laptop leaves that HEAD. Is the work on a
// guest branch?
func TestRev2Seq4DetachedPrune(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	mustRun(t, f.local, "git", "checkout", "-q", "--detach")
	writeFiles(t, f.local, map[string]string{"README.md": "laptop\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"agent.txt": "agent\n"})
	agent := agentCommits(t, g, "agent on detached", "agent.txt")
	mustRun(t, f.local, "git", "checkout", "-q", "-f", "main")
	writeFiles(t, f.local, map[string]string{"z.txt": "z\n"})
	mustRun(t, f.local, "git", "add", "z.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "z")
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	rv2Graph(t, g)
	// The laptop takes the kept branch into a detached HEAD and syncs.
	mustRun(t, f.local, "git", "fetch", "-q", g, "+refs/heads/*:refs/remotes/repose/*")
	kept := strings.TrimSpace(mustRun(t, g, "git", "for-each-ref", "--format=%(refname:short)", "refs/heads/kept-*"))
	if kept == "" {
		t.Fatal("no kept branch")
	}
	mustRun(t, f.local, "git", "checkout", "-q", "--detach", "repose/"+kept)
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	rv2Graph(t, g)
	// The laptop goes back to main; its detached HEAD is gone.
	mustRun(t, f.local, "git", "checkout", "-q", "-f", "main")
	mustRun(t, f.local, "git", "fetch", "-q", "--prune", g, "+refs/heads/*:refs/remotes/repose/*")
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	rv2Graph(t, g)
	if out := mustRun(t, g, "git", "for-each-ref", "--contains", agent, "refs/heads"); out == "" {
		t.Fatalf("agent's %s on no guest branch", agent[:7])
	}
}

// 5. two laptops alternating, commits on both and on the machine; X's
// synced r committed by the agent, Y commits its own p.
func TestRev2Seq5TwoLaptopsAgentCommittedXsR(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	y := secondLaptop(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nX\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	agentCommits(t, g, "agent commits all", "-A")
	writeFiles(t, y, map[string]string{"p.txt": "1\nY\n3\n4\n5\n"})
	mustRun(t, y, "git", "commit", "-q", "-am", "Y p")
	err := rv2Sync(t, f, y, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		t.Errorf("silent pick across laptops: main:p = %q; X's line (committed by the agent) and Y's commit conflict in git", rv2Show(g, "main:p.txt"))
	}
}

// 5b. same, Y's p uncommitted.
func TestRev2Seq5TwoLaptopsUncommitted(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	y := secondLaptop(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nX\n3\n4\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	agentCommits(t, g, "agent commits all", "-A")
	writeFiles(t, y, map[string]string{"p.txt": "1\nY\n3\n4\n5\n"})
	err := rv2Sync(t, f, y, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		t.Errorf("silent overwrite across laptops: guest p = %q over the agent's committed %q", rv2Read(g, "p.txt"), rv2Show(g, "HEAD:p.txt"))
	}
}

// 5c. alternation with commits everywhere, no record overlap.
func TestRev2Seq5Alternating(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	y := secondLaptop(t, f)
	var want []string
	for i := 0; i < 3; i++ {
		writeFiles(t, f.local, map[string]string{"x.txt": strings.Repeat("x\n", i+1), "p.txt": "1\n2\n3\n4\n5\n" + strings.Repeat("xp\n", i+1)})
		mustRun(t, f.local, "git", "add", "-A")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "X")
		want = append(want, mustRun(t, f.local, "git", "rev-parse", "HEAD"))
		writeFiles(t, f.local, map[string]string{"xd.txt": strings.Repeat("xd\n", i+1)})
		if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, g, map[string]string{"a.txt": strings.Repeat("a\n", i+1)})
		want = append(want, agentCommits(t, g, "A", "a.txt"))
		writeFiles(t, y, map[string]string{"y.txt": strings.Repeat("y\n", i+1)})
		mustRun(t, y, "git", "add", "-A")
		mustRun(t, y, "git", "commit", "-q", "-m", "Y")
		want = append(want, mustRun(t, y, "git", "rev-parse", "HEAD"))
		writeFiles(t, y, map[string]string{"yd.txt": strings.Repeat("yd\n", i+1)})
		if err := rv2Sync(t, f, y, SyncOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	rv2Graph(t, g)
	wantOnBranchWith(t, g, want...)
}

// 6. amend of a synced commit.
func TestRev2Seq6Amend(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nL1\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "L1")
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"a.txt": "a\n"})
	agent := agentCommits(t, g, "A", "a.txt")
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nL1-amended\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "--amend", "-am", "L1'")
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		t.Logf("main:p = %q", rv2Show(g, "main:p.txt"))
		wantOnBranchWith(t, g, agent)
	}
}

// 6b. amend of a synced commit whose file was then also dirty-synced.
func TestRev2Seq6AmendWithRecord(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	rv2Base(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nL1\n3\n4\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "L1")
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nL1\n3\nDIRTY\n5\n"})
	if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"a.txt": "a\n"})
	agent := agentCommits(t, g, "A", "a.txt")
	// The user folds the dirty change into L1 with a different line 2.
	writeFiles(t, f.local, map[string]string{"p.txt": "1\nL1b\n3\nDIRTY\n5\n"})
	mustRun(t, f.local, "git", "commit", "-q", "--amend", "-am", "L1'")
	err := rv2Sync(t, f, f.local, SyncOptions{})
	rv2Graph(t, g)
	if err == nil {
		got := rv2Show(g, "main:p.txt")
		t.Logf("main:p = %q", got)
		wantOnBranchWith(t, g, agent)
		if got != "1\nL1b\n3\nDIRTY\n5\n" {
			t.Errorf("the laptop's amended p did not land: %q", got)
		}
	}
	// Agent's view: dirty p on guest after commit L1 + DIRTY own
}

// 7. old CLI's record: HEAD then --no-filters hashes; HEAD since moved.
func TestRev2Seq7OldRecord(t *testing.T) {
	t.Parallel()
	for _, crlf := range []bool{false, true} {
		crlf := crlf
		name := "lf"
		if crlf {
			name = "crlf"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSyncFixture(t)
			g := f.guestRepo()
			eol := "\n"
			if crlf {
				eol = "\r\n"
				writeFiles(t, f.local, map[string]string{".gitattributes": "*.txt text eol=crlf\n"})
				mustRun(t, f.local, "git", "add", ".gitattributes")
				mustRun(t, f.local, "git", "commit", "-q", "-m", "attrs")
			}
			rv2Base(t, f)
			writeFiles(t, f.local, map[string]string{"p.txt": strings.ReplaceAll("1\nR\n3\n4\n5\n", "\n", eol)})
			if err := rv2Sync(t, f, f.local, SyncOptions{}); err != nil {
				t.Fatal(err)
			}
			// Rewrite the record as the old CLI wrote it.
			head := mustRun(t, g, "git", "rev-parse", "HEAD")
			h := mustRun(t, g, "git", "hash-object", "--no-filters", "p.txt")
			if err := os.WriteFile(filepath.Join(g, ".git", "repose-synced-paths"), []byte(head+"\x00"+h+"\x00p.txt\x00"), 0o644); err != nil {
				t.Fatal(err)
			}
			// The agent commits -A (an old CLI would now see nothing own).
			agent := agentCommits(t, g, "agent -A", "-A")
			writeFiles(t, f.local, map[string]string{"p.txt": strings.ReplaceAll("1\nR\n3\n4\nL2\n", "\n", eol)})
			err := rv2Sync(t, f, f.local, SyncOptions{})
			rv2Graph(t, g)
			if err == nil {
				wantOnBranchWith(t, g, agent)
				t.Logf("guest p = %q", rv2Read(g, "p.txt"))
			}
			// Laptop commits R+L2, agent commits more on another line.
			if err != nil {
				return
			}
			writeFiles(t, g, map[string]string{"p.txt": strings.ReplaceAll("A\nR\n3\n4\nL2\n", "\n", eol)})
			agentCommits(t, g, "agent p", "p.txt")
			mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop")
			err = rv2Sync(t, f, f.local, SyncOptions{})
			rv2Graph(t, g)
			if err == nil {
				got := rv2Show(g, "main:p.txt")
				if !strings.Contains(got, "A\n") || !strings.Contains(got, "L2") {
					t.Fatalf("lost a side: %q", got)
				}
			}
		})
	}
}
