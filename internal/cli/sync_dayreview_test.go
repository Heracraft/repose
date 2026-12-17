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

// The day-2 review of I-1974..I-1980 (2026-12-07), each trace replayed
// as the reviewer wrote it.

// secondLaptop is another clone of the fixture's origin, as a teammate's
// laptop would be.
func secondLaptop(t *testing.T, f *syncFixture) string {
	t.Helper()
	dir := t.TempDir()
	mustRun(t, dir, "git", "clone", "-q", f.bare, ".")
	mustRun(t, dir, "git", "config", "user.email", "y@example.com")
	mustRun(t, dir, "git", "config", "user.name", "Laptop Y")
	return dir
}

func guestShow(t *testing.T, repo, spec string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "show", spec).Output()
	if err != nil {
		t.Fatalf("git show %s: %v\n%s", spec, err, mustRun(t, repo, "git", "log", "--oneline", "--graph", "--all"))
	}
	return string(out)
}

// P0, one laptop: the user syncs uncommitted work on p; the agent edits
// p further without committing and commits another file; the user
// commits p and syncs. The merge must keep the user's committed p: the
// agent's commits never changed it.
func TestSyncMergeKeepsTheLaptopsCommittedFileTheAgentOnlyEdited(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"p.txt": "v1\n"})
	mustRun(t, f.local, "git", "add", "p.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "p")
	writeFiles(t, f.local, map[string]string{"p.txt": "v1\nlaptop\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"p.txt": "v1\nlaptop\nagent, uncommitted\n", "X.txt": "x\n"})
	agentCommits(t, g, "agent's other file", "X.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-am", "wip")

	_, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{})
	var ee *exitError
	if err != nil && (!errors.As(err, &ee) || ee.code != ExitDirtyRemoteTree) {
		t.Fatalf("sync: %v", err)
	}
	if err == nil {
		if got := guestShow(t, g, "main:p.txt"); got != "v1\nlaptop\n" {
			t.Fatalf("the merge on main holds p.txt = %q; the laptop committed %q", got, "v1\nlaptop\n")
		}
	}
	// Both changed p.txt since the last sync (the machine without
	// committing): the user stashes the machine's copy.
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{StashRemote: true}); err != nil {
		t.Fatalf("--stash-machine: %v", err)
	}
	if got := guestShow(t, g, "main:p.txt"); got != "v1\nlaptop\n" {
		t.Fatalf("main holds p.txt = %q; the laptop committed %q", got, "v1\nlaptop\n")
	}
}

// P0, two laptops: X commits p and syncs more uncommitted p; Y never
// touched p and syncs a commit of its own. The merge keeps X's committed
// p.
func TestSyncMergeKeepsAnotherLaptopsCommittedFile(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	y := secondLaptop(t, f)
	writeFiles(t, f.local, map[string]string{"p.txt": "x1\n"})
	mustRun(t, f.local, "git", "add", "p.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "X's p")
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, f.local, map[string]string{"p.txt": "x1\nx2\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, y, map[string]string{"q.txt": "y\n"})
	mustRun(t, y, "git", "add", "q.txt")
	mustRun(t, y, "git", "commit", "-q", "-m", "Y's q")

	if _, err := syncGuest(ctx, f.target, y, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("sync from Y: %v", err)
	}
	if got := guestShow(t, g, "main:p.txt"); got != "x1\n" {
		t.Fatalf("main holds p.txt = %q; X committed %q", got, "x1\n")
	}
}

// P1: the user syncs uncommitted p; the agent edits p and commits it;
// the user changes only another file and syncs. The laptop did not change
// p since the last sync, so the machine keeps its committed p and the
// sync goes through, twice.
func TestSyncKeepsTheAgentsCommittedFileTheLaptopLeftAlone(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"README.md": "laptop\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, g, map[string]string{"README.md": "laptop\nagent\n"})
	agent := agentCommits(t, g, "agent's README", "README.md")
	for i, q := range []string{"q1\n", "q2\n"} {
		writeFiles(t, f.local, map[string]string{"q.txt": q})
		if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
			t.Fatalf("sync %d: %v", i+1, err)
		}
		wantOnBranchWith(t, g, agent)
		wantFile(t, g, "README.md", "laptop\nagent\n")
		wantFile(t, g, "q.txt", q)
	}
	// The laptop commits its README.md as it is: the machine's commit
	// is still the newer one, and the merge keeps it.
	mustRun(t, f.local, "git", "commit", "-q", "-am", "wip")
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("sync of the laptop's commit: %v", err)
	}
	wantOnBranchWith(t, g, agent)
	if got := guestShow(t, g, "main:README.md"); got != "laptop\nagent\n" {
		t.Fatalf("main holds README.md = %q, want the agent's", got)
	}
	// The laptop then edits README.md itself: a real conflict, and the
	// refusal says to commit or stash before the merge it names.
	writeFiles(t, f.local, map[string]string{"README.md": "laptop, later\n"})
	_, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != ExitDirtyRemoteTree || !strings.Contains(ee.msg, "  README.md\n") || !strings.Contains(ee.msg, "stash") {
		t.Fatalf("err = %v, want exit 6 naming README.md and saying to commit or stash", err)
	}
}

// P2 (a): a laptop on a detached HEAD while the agent commits there
// makes one kept- branch per sync; once the laptop's branch holds those
// commits, the next sync removes the kept- branches it contains.
func TestSyncPrunesKeptBranchesTheBranchContains(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	for i := 0; i < 3; i++ {
		mustRun(t, f.local, "git", "checkout", "-q", "--detach")
		writeFiles(t, f.local, map[string]string{"README.md": strings.Repeat("laptop\n", i+1)})
		if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, g, map[string]string{"agent.txt": strings.Repeat("agent\n", i+1)})
		agentCommits(t, g, "agent on the detached HEAD", "agent.txt")
	}
	// The laptop goes back to main and takes every kept branch's work.
	mustRun(t, f.local, "git", "checkout", "-q", "-f", "main")
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	kept := strings.Fields(mustRun(t, g, "git", "for-each-ref", "--format=%(refname:short)", "refs/heads/kept-*"))
	if len(kept) == 0 {
		t.Fatal("no kept- branch for the agent's detached commits")
	}
	mustRun(t, f.local, "git", "fetch", "-q", g, "+refs/heads/*:refs/remotes/repose/*")
	for _, k := range kept {
		mustRun(t, f.local, "git", "-c", "user.email=l@x", "-c", "user.name=l", "merge", "-q", "--no-edit", "-X", "theirs", "repose/"+k)
	}
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if left := mustRun(t, g, "git", "for-each-ref", "--format=%(refname:short)", "refs/heads/kept-*"); left != "" {
		t.Fatalf("kept branches main already holds are still there: %q", left)
	}
}

// P2 (b): the agent commits on main while the sync stashes the machine's
// changes (a reference-transaction hook moves main when refs/stash
// moves). The sync stops and the agent's commit stays on main.
func TestSyncStopsWhenTheBranchMovesUnderIt(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{"README.md": "laptop\n"})
	mustRun(t, f.local, "git", "commit", "-q", "-am", "laptop's work")
	writeFiles(t, g, map[string]string{"scratch.txt": "the agent's\n"})
	hook := `#!/bin/sh
[ "$1" = committed ] || exit 0
while read -r old new ref; do
  if [ "$ref" = refs/stash ] && [ ! -e .git/raced ]; then
    : > .git/raced
    c=$(git commit-tree -p refs/heads/main -m "agent, mid-sync" "refs/heads/main^{tree}")
    git update-ref refs/heads/main "$c"
    echo "$c" > .git/raced
  fi
done
`
	if err := os.WriteFile(filepath.Join(g, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, g, "git", "config", "user.email", "a@x")
	mustRun(t, g, "git", "config", "user.name", "agent")

	_, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{StashRemote: true})
	raced := strings.TrimSpace(mustRun(t, g, "cat", ".git/raced"))
	if raced == "" {
		t.Fatal("the hook never ran")
	}
	if err == nil {
		if out, err := exec.Command("git", "-C", g, "merge-base", "--is-ancestor", raced, "refs/heads/main").CombinedOutput(); err != nil {
			t.Fatalf("the agent's mid-sync commit is not on main: %v %s", err, out)
		}
		return
	}
	if got := mustRun(t, g, "git", "rev-parse", "refs/heads/main"); got != raced {
		t.Fatalf("main = %s, want the agent's mid-sync %s", got, raced)
	}
}

// P2 (c): the agent commits the last sync's own file; the laptop edits
// it again, syncs, then commits it and syncs. The merge takes the
// laptop's commit: the machine's copy is an older sync's. With eol=crlf
// (git-lfs is the same shape) the working copy never hashed equal to
// its committed blob.
func TestSyncMergeOverAnOlderSyncTheAgentCommitted(t *testing.T) {
	t.Parallel()
	for _, eol := range []string{"\n", "\r\n"} {
		name := "lf"
		if eol != "\n" {
			name = "crlf"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSyncFixture(t)
			ctx := context.Background()
			g := f.guestRepo()
			if eol != "\n" {
				writeFiles(t, f.local, map[string]string{".gitattributes": "*.txt text eol=crlf\n"})
				mustRun(t, f.local, "git", "add", ".gitattributes")
				mustRun(t, f.local, "git", "commit", "-q", "-m", "attributes")
			}
			writeFiles(t, f.local, map[string]string{"notes.txt": "one" + eol})
			if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
				t.Fatal(err)
			}
			agent := agentCommits(t, g, "agent commits everything", "-A")
			writeFiles(t, f.local, map[string]string{"notes.txt": "one" + eol + "two" + eol})
			if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
				t.Fatalf("sync over the agent's commit of the last sync's file: %v", err)
			}
			mustRun(t, f.local, "git", "add", "notes.txt")
			mustRun(t, f.local, "git", "commit", "-q", "-m", "notes")
			if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
				t.Fatalf("sync of the laptop's commit: %v", err)
			}
			wantOnBranchWith(t, g, agent)
			if got := guestShow(t, g, "main:notes.txt"); got != "one\ntwo\n" {
				t.Fatalf("main holds notes.txt = %q, want the laptop's commit", got)
			}
			wantFile(t, g, "notes.txt", "one"+eol+"two"+eol)
		})
	}
}

// Second review, P2: a guest record an older CLI wrote hashes bytes as
// they are (--no-filters), which never equals a committed eol=crlf blob.
// The first sync after the upgrade still takes the last sync's file for
// its own, and names nothing as both sides' change.
func TestSyncReadsARecordAnOlderCLIWrote(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	ctx := context.Background()
	g := f.guestRepo()
	writeFiles(t, f.local, map[string]string{".gitattributes": "*.txt text eol=crlf\n", "p.txt": "1\r\n2\r\n"})
	mustRun(t, f.local, "git", "add", "-A")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "base")
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, f.local, map[string]string{"p.txt": "1\r\nR\r\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	head := mustRun(t, g, "git", "rev-parse", "HEAD")
	raw := mustRun(t, g, "git", "hash-object", "--no-filters", "p.txt")
	if err := os.WriteFile(filepath.Join(g, ".git", "repose-synced-paths"), []byte(head+"\x00"+raw+"\x00p.txt\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	agent := agentCommits(t, g, "agent commits everything", "-A")
	writeFiles(t, f.local, map[string]string{"p.txt": "1\r\nR\r\nL\r\n"})
	if _, err := syncGuest(ctx, f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("first sync over an older CLI's record: %v", err)
	}
	wantOnBranchWith(t, g, agent)
	wantFile(t, g, "p.txt", "1\r\nR\r\nL\r\n")
}
