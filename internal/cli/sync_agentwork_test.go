//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// ENG-393 and ENG-397 (customer review, 2026-12-06): the quickstart loop
// of a dirty checkout, an agent that commits on the machine, and a user
// who keeps working and runs `repose sync`. Every commit the agent makes
// stays on its branch through any number of syncs, and a sync refuses
// only over a file both sides changed since the last sync (I-1974,
// I-1976, I-1978).

// agentCommits commits paths (git add arguments) in the guest as an
// agent would, and returns the commit.
func agentCommits(t *testing.T, repo, msg string, add ...string) string {
	t.Helper()
	mustRun(t, repo, append([]string{"git", "add"}, add...)...)
	mustRun(t, repo, "git", "-c", "user.email=agent@example.com", "-c", "user.name=agent", "commit", "-q", "-m", msg)
	return mustRun(t, repo, "git", "rev-parse", "HEAD")
}

// wantOnBranchWith fails unless the guest is on main and every commit in
// cs is on it.
func wantOnBranchWith(t *testing.T, repo string, cs ...string) {
	t.Helper()
	if ref, err := exec.Command("git", "-C", repo, "symbolic-ref", "-q", "HEAD").Output(); err != nil || strings.TrimSpace(string(ref)) != "refs/heads/main" {
		t.Fatalf("the machine is not on main: %q %v\n%s", ref, err, mustRun(t, repo, "git", "status", "-sb"))
	}
	for _, c := range cs {
		if out, err := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", c, "refs/heads/main").CombinedOutput(); err != nil {
			t.Fatalf("the agent's %s is not on main: %v %s\n%s", c[:7], err, out, mustRun(t, repo, "git", "log", "--oneline", "--graph", "--all"))
		}
	}
}

// The P0 sequence: the agent commits everything, the laptop's synced
// files included; the user edits one of them again and syncs. The
// machine stays on its branch, at the agent's commit, with the user's
// work on top; the agent's next commit lands on the branch, `git fetch`
// from the machine brings it, and the next two syncs (plain and
// --stash-machine) keep it there.
func TestSyncKeepsTheAgentsCommitsOnTheirBranch(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"README.md": "laptop\n", "NOTES.txt": "notes\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"AGENT.txt": "agent\n"})
	first := agentCommits(t, g, "agent's work", "-A")

	writeFiles(t, f.local, map[string]string{"README.md": "laptop\nline2\n"})
	s, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync over the agent's commit: %v", err)
	}
	if s.Detached || len(s.Warnings()) != 0 {
		t.Fatalf("summary %+v %q", s, s.Warnings())
	}
	wantOnBranchWith(t, g, first)
	if got := mustRun(t, g, "git", "rev-parse", "HEAD"); got != first {
		t.Fatalf("HEAD = %s, want the agent's %s: nothing needed merging", got[:7], first[:7])
	}
	wantFile(t, g, "README.md", "laptop\nline2\n")
	wantFile(t, g, "NOTES.txt", "notes\n")
	wantFile(t, g, "AGENT.txt", "agent\n")

	// The agent works on; the user fetches it.
	writeFiles(t, g, map[string]string{"AFTER.txt": "after\n"})
	after := agentCommits(t, g, "agent work after sync", "AFTER.txt")
	wantOnBranchWith(t, g, after)
	mustRun(t, f.local, "git", "fetch", "-q", g, "+refs/heads/*:refs/remotes/repose/*")
	if out, err := exec.Command("git", "-C", f.local, "merge-base", "--is-ancestor", after, "refs/remotes/repose/main").CombinedOutput(); err != nil {
		t.Fatalf("git fetch from the machine did not bring the agent's commit: %v %s", err, out)
	}

	// Two more routine syncs, the second as the old refusal advised.
	writeFiles(t, f.local, map[string]string{"README.md": "laptop\nline2\nline3\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("third sync: %v", err)
	}
	wantOnBranchWith(t, g, first, after)
	writeFiles(t, f.local, map[string]string{"MORE.txt": "more\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{StashRemote: true}); err != nil {
		t.Fatalf("--stash-machine sync: %v", err)
	}
	wantOnBranchWith(t, g, first, after)
	wantFile(t, g, "README.md", "laptop\nline2\nline3\n")
	wantFile(t, g, "MORE.txt", "more\n")
	wantFile(t, g, "AFTER.txt", "after\n")
}

// The P1 sequence, on a project with a remote and on one without (a
// temporary machine): the agent commits a file of its own, and the next
// sync goes through instead of blaming the machine for the laptop's own
// earlier sync. --stash-machine counts no commits the laptop did not
// send.
func TestSyncAfterAnAgentCommitTakesTheLastSyncAsItsOwn(t *testing.T) {
	t.Parallel()
	for _, noRemote := range []bool{false, true} {
		name := "remote"
		if noRemote {
			name = "no remote"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSyncFixture(t)
			ctx := context.Background()
			g := f.guestRepo()
			opts := SyncOptions{NoRemote: noRemote}
			// Commits only the laptop has, as a fresh project with local work.
			writeFiles(t, f.local, map[string]string{"lib.go": "package lib\n"})
			mustRun(t, f.local, "git", "add", "lib.go")
			mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's own commit")
			writeFiles(t, f.local, map[string]string{"README.md": "laptop\n", "U.txt": "u\n"})
			if _, err := syncGuest(ctx, f.target, f.local, testSlug, opts); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, f.local, map[string]string{"V.txt": "v\n"})
			if _, err := syncGuest(ctx, f.target, f.local, testSlug, opts); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, g, map[string]string{"AGENT.txt": "agent\n"})
			agent := agentCommits(t, g, "agent commit", "AGENT.txt")

			writeFiles(t, f.local, map[string]string{"W.txt": "w\n"})
			s, err := syncGuest(ctx, f.target, f.local, testSlug, opts)
			if err != nil {
				t.Fatalf("sync after the agent's commit: %v", err)
			}
			if s.Commits != 0 {
				t.Fatalf("summary counts %d new commits; the laptop sent none: %q", s.Commits, s.String())
			}
			wantOnBranchWith(t, g, agent)
			for rel, body := range map[string]string{"README.md": "laptop\n", "U.txt": "u\n", "V.txt": "v\n", "W.txt": "w\n", "AGENT.txt": "agent\n"} {
				wantFile(t, g, rel, body)
			}

			writeFiles(t, f.local, map[string]string{"X.txt": "x\n"})
			s, err = syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{NoRemote: noRemote, StashRemote: true})
			if err != nil {
				t.Fatalf("--stash-machine: %v", err)
			}
			if s.Commits != 0 {
				t.Fatalf("--stash-machine counts %d new commits; the laptop sent none: %q", s.Commits, s.String())
			}
			wantOnBranchWith(t, g, agent)
		})
	}
}

// The agent's own edit to a file the laptop changes again is a real
// conflict, committed or not, and the sync refuses naming it.
func TestSyncRefusesOverACommittedChangeTheLaptopAlsoMade(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"README.md": "laptop\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"README.md": "the agent's\n"})
	agent := agentCommits(t, g, "agent's README", "README.md")
	writeFiles(t, f.local, map[string]string{"README.md": "laptop, later\n"})

	_, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{StashRemote: true})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != ExitDirtyRemoteTree || !strings.Contains(ee.msg, "  README.md\n") || !strings.Contains(ee.msg, "repose/main") {
		t.Fatalf("err = %v, want exit 6 naming README.md", err)
	}
	wantOnBranchWith(t, g, agent)
	if got := mustRun(t, g, "git", "rev-parse", "HEAD"); got != agent {
		t.Fatalf("a refused sync moved HEAD to %s", got[:7])
	}
	wantFile(t, g, "README.md", "the agent's\n")
}

// The agent committed what the last sync laid down, and the user
// committed the same file with more on it: git sees both sides change it,
// but only the laptop did since the last sync, so the merge takes the
// laptop's version and the agent's commit stays on the branch.
func TestSyncMergesOverTheLastSyncsOwnCommittedFiles(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"README.md": "one\ntwo\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"AGENT.txt": "agent\n"})
	agent := agentCommits(t, g, "agent's work", "-A")
	writeFiles(t, f.local, map[string]string{"README.md": "one, edited\ntwo\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop's README")
	head := mustRun(t, f.local, "git", "rev-parse", "HEAD")

	s, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !s.Merged {
		t.Fatalf("summary %+v, want merged", s)
	}
	wantOnBranchWith(t, g, agent, head)
	wantFile(t, g, "README.md", "one, edited\ntwo\n")
	if st := mustRun(t, g, "git", "status", "--porcelain"); st != "" {
		t.Fatalf("guest tree after the merge: %q", st)
	}
}

// A machine an older CLI left detached, with an agent's commit on no
// branch: the sync puts that commit on a branch before it moves HEAD,
// and says which.
func TestSyncKeepsCommitsOnADetachedHeadOnABranch(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, g, map[string]string{"A.txt": "a\n"})
	agentCommits(t, g, "agent on main", "A.txt")
	mustRun(t, g, "git", "checkout", "-q", "--detach", "HEAD~1")
	writeFiles(t, g, map[string]string{"D.txt": "d\n"})
	orphan := agentCommits(t, g, "agent on no branch", "D.txt")

	writeFiles(t, f.local, map[string]string{"README.md": "laptop\n"})
	s, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if s.KeptBranch == "" {
		t.Fatalf("summary %+v names no branch for the detached commit", s)
	}
	if got := mustRun(t, g, "git", "rev-parse", "refs/heads/"+s.KeptBranch); got != orphan {
		t.Fatalf("%s = %s, want %s", s.KeptBranch, got, orphan)
	}
	if w := strings.Join(s.Warnings(), "\n"); !strings.Contains(w, s.KeptBranch) {
		t.Fatalf("warnings %q do not name %s", w, s.KeptBranch)
	}
	wantOnBranchWith(t, g)
}

// The reviewer's --stash-machine after an agent's commit: the machine's
// branch tip is a commit the laptop never saw, but the machine has every
// commit the laptop would send, so the line counts none (ENG-397).
func TestSyncCountsNoCommitsTheMachineHas(t *testing.T) {
	t.Parallel()
	for _, noRemote := range []bool{false, true} {
		f := newSyncFixture(t)
		ctx := context.Background()
		g := f.guestRepo()
		opts := SyncOptions{NoRemote: noRemote}
		for _, n := range []string{"a.go", "b.go", "c.go"} {
			writeFiles(t, f.local, map[string]string{n: "package x\n"})
			mustRun(t, f.local, "git", "add", n)
			mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop "+n)
		}
		writeFiles(t, f.local, map[string]string{"U.txt": "u\n"})
		if _, err := syncGuest(ctx, f.target, f.local, testSlug, opts); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, g, map[string]string{"AGENT.txt": "agent\n"})
		agentCommits(t, g, "agent commit", "AGENT.txt")
		writeFiles(t, f.local, map[string]string{"W.txt": "w\n"})
		opts.StashRemote = true
		s, err := syncGuest(ctx, f.target, f.local, testSlug, opts)
		if err != nil {
			t.Fatalf("noRemote=%v: %v", noRemote, err)
		}
		if s.Commits != 0 {
			t.Fatalf("noRemote=%v: %q counts %d commits the machine had", noRemote, s.String(), s.Commits)
		}
	}
}

// Over an agent's commit of the last sync's files, the laptop's staged
// and unstaged work keep their split (I-258): a staged path's index is
// the laptop's staged content, an unstaged path's index is the branch's.
func TestSyncOverTheAgentsCommitKeepsTheStagedSplit(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"README.md": "staged\n", "NOTES.txt": "notes\n"})
	mustRun(t, f.local, "git", "add", "README.md", "NOTES.txt")
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	agent := agentCommits(t, g, "agent's commit of everything", "-A")

	writeFiles(t, f.local, map[string]string{"README.md": "staged, again\n"})
	mustRun(t, f.local, "git", "add", "README.md")
	writeFiles(t, f.local, map[string]string{"README.md": "staged, again\nand unstaged\n", "NOTES.txt": "notes, unstaged\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	wantOnBranchWith(t, g, agent)
	if got := mustRun(t, g, "git", "rev-parse", "HEAD"); got != agent {
		t.Fatalf("HEAD = %s, want the agent's commit", got)
	}
	wantFile(t, g, "README.md", "staged, again\nand unstaged\n")
	wantFile(t, g, "NOTES.txt", "notes, unstaged\n")
	if got := mustRun(t, g, "git", "show", ":README.md"); got != "staged, again" {
		t.Fatalf("index README.md = %q, want the laptop's staged copy", got)
	}
	if got := mustRun(t, g, "git", "show", ":NOTES.txt"); got != "notes" {
		t.Fatalf("index NOTES.txt = %q, want the branch's", got)
	}
}
