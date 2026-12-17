//go:build !desktopd

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DECISIONS I-573: a sync refuses only when the guest changed a path the
// sync writes. The guest's changes anywhere else stay where they are.

func writeAt(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	if string(b) != body {
		t.Fatalf("%s = %q, want %q", rel, b, body)
	}
}

// No overlap: the laptop's commit, edit and untracked file land, and the
// agent's edit of another tracked file and its untracked files stay.
func TestSyncKeepsTheGuestsChangesElsewhere(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	writeAt(t, f.local, "lib.go", "package lib\n")
	mustRun(t, f.local, "git", "add", "lib.go")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's commit")
	if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}

	writeAt(t, f.guestRepo(), "lib.go", "package lib // the agent's edit\n")
	writeAt(t, f.guestRepo(), "agent.txt", "the agent's file\n")
	writeAt(t, f.local, "README.md", "laptop edit\n")
	writeAt(t, f.local, "notes.md", "laptop notes\n")
	writeAt(t, f.local, "more.go", "package lib // more\n")
	mustRun(t, f.local, "git", "add", "more.go")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's second commit")

	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync beside the agent's changes: %v", err)
	}
	if s.GuestKept != 2 || !strings.HasSuffix(s.String(), "; kept the machine's changes to 2 files") {
		t.Fatalf("summary %+v %q", s, s.String())
	}
	wantFile(t, f.guestRepo(), "lib.go", "package lib // the agent's edit\n")
	wantFile(t, f.guestRepo(), "agent.txt", "the agent's file\n")
	wantFile(t, f.guestRepo(), "README.md", "laptop edit\n")
	wantFile(t, f.guestRepo(), "notes.md", "laptop notes\n")
	wantFile(t, f.guestRepo(), "more.go", "package lib // more\n")
	if got, want := mustRun(t, f.guestRepo(), "git", "rev-parse", "HEAD"), mustRun(t, f.local, "git", "rev-parse", "HEAD"); got != want {
		t.Fatalf("guest HEAD = %s, want %s", got, want)
	}

	// The next sync sets the last sync's own changes aside and nothing of
	// the agent's: those files are neither stashed nor touched.
	writeAt(t, f.local, "README.md", "laptop edit, later\n")
	s, err = syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if !s.StashedLastSync || s.GuestKept != 2 {
		t.Fatalf("second summary %+v", s)
	}
	wantFile(t, f.guestRepo(), "README.md", "laptop edit, later\n")
	wantFile(t, f.guestRepo(), "lib.go", "package lib // the agent's edit\n")
	wantFile(t, f.guestRepo(), "agent.txt", "the agent's file\n")
	stashed := mustRun(t, f.guestRepo(), "git", "stash", "show", "--include-untracked", "--name-only", "stash@{0}")
	if strings.Contains(stashed, "lib.go") || strings.Contains(stashed, "agent.txt") || !strings.Contains(stashed, "README.md") {
		t.Fatalf("the last-sync stash holds %q", stashed)
	}
}

// Overlap: the agent edited a file the laptop edits too. Refused, the
// message names that file and not the agent's other one, and nothing in
// the guest moves.
func TestSyncRefusesNamingTheOverlap(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	writeAt(t, f.guestRepo(), "README.md", "the agent's README\n")
	writeAt(t, f.guestRepo(), "agent.txt", "the agent's file\n")
	writeAt(t, f.local, "README.md", "laptop edit\n")
	before := mustRun(t, f.guestRepo(), "git", "status", "--porcelain")

	_, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	wantDirtyRefusal(t, err)
	msg := err.(*exitError).msg
	if !strings.HasPrefix(msg, "Not synced: the machine changed 1 file that your laptop changed too:\n  README.md\n") || strings.Contains(msg, "agent.txt") {
		t.Fatalf("message:\n%s", msg)
	}
	wantFile(t, f.guestRepo(), "README.md", "the agent's README\n")
	if after := mustRun(t, f.guestRepo(), "git", "status", "--porcelain"); after != before {
		t.Fatalf("guest status %q, before %q", after, before)
	}
}

// The owner's case (2026-10-07): only untracked files on the machine, an
// agent's scratch directory among them, and new commits on the laptop.
// It syncs and the untracked files stay.
func TestSyncWithOnlyUntrackedGuestFilesElsewhere(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	writeAt(t, f.guestRepo(), ".playwright-mcp/page.yml", "snapshot\n")
	writeAt(t, f.guestRepo(), "q1.yml", "q1\n")
	writeAt(t, f.local, "out/resume.tex", "laptop resume\n")
	mustRun(t, f.local, "git", "add", "out/resume.tex")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's commit")

	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if s.Commits != 1 || s.GuestKept != 2 {
		t.Fatalf("summary %+v", s)
	}
	wantFile(t, f.guestRepo(), ".playwright-mcp/page.yml", "snapshot\n")
	wantFile(t, f.guestRepo(), "q1.yml", "q1\n")
	wantFile(t, f.guestRepo(), "out/resume.tex", "laptop resume\n")
}

// An untracked file on the machine at a path the laptop also adds, as an
// untracked file or in a commit, is an overlap: the untracked tar or the
// checkout would write over it. A file inside an untracked directory the
// laptop adds counts the same.
func TestSyncRefusesAGuestUntrackedFileTheLaptopAlsoAdds(t *testing.T) {
	t.Parallel()
	for name, laptop := range map[string]func(t *testing.T, f *syncFixture){
		"untracked": func(t *testing.T, f *syncFixture) { writeAt(t, f.local, "notes/todo.md", "laptop\n") },
		"committed": func(t *testing.T, f *syncFixture) {
			writeAt(t, f.local, "notes/todo.md", "laptop\n")
			mustRun(t, f.local, "git", "add", "notes/todo.md")
			mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's todo")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSyncFixture(t)
			writeAt(t, f.guestRepo(), "notes/todo.md", "the agent's\n")
			writeAt(t, f.guestRepo(), "notes/other.md", "the agent's other\n")
			laptop(t, f)
			_, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
			wantDirtyRefusal(t, err)
			msg := err.(*exitError).msg
			if !strings.Contains(msg, "\n  notes/todo.md\n") || strings.Contains(msg, "other.md") {
				t.Fatalf("message:\n%s", msg)
			}
			wantFile(t, f.guestRepo(), "notes/todo.md", "the agent's\n")
		})
	}
}

// A rename the agent staged counts at both of its paths.
func TestSyncRefusesOverTheOldPathOfAGuestRename(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	mustRun(t, f.guestRepo(), "git", "mv", "README.md", "READ.md")
	writeAt(t, f.local, "README.md", "laptop edit\n")
	_, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	wantDirtyRefusal(t, err)
	if msg := err.(*exitError).msg; !strings.Contains(msg, "\n  README.md\n") {
		t.Fatalf("message:\n%s", msg)
	}
}

// The owner's whole case: the agent committed on the branch and left
// uncommitted files at other paths, and the laptop has new commits. The
// laptop's commits are merged into the agent's branch and the files stay.
func TestSyncMergesBesideTheGuestsUncommittedFiles(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	writeAt(t, f.guestRepo(), "agent.go", "package agent\n")
	mustRun(t, f.guestRepo(), "git", "add", "agent.go")
	mustRun(t, f.guestRepo(), "git", "commit", "-q", "-m", "agent's commit")
	writeAt(t, f.guestRepo(), "agent.go", "package agent // uncommitted\n")
	writeAt(t, f.guestRepo(), "q2.yml", "q2\n")
	writeAt(t, f.local, "laptop.go", "package laptop\n")
	mustRun(t, f.local, "git", "add", "laptop.go")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's commit")

	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !s.Merged || s.Detached || s.GuestKept != 2 {
		t.Fatalf("summary %+v", s)
	}
	if ref := mustRun(t, f.guestRepo(), "git", "symbolic-ref", "-q", "HEAD"); ref != "refs/heads/main" {
		t.Fatalf("guest HEAD = %q", ref)
	}
	wantFile(t, f.guestRepo(), "agent.go", "package agent // uncommitted\n")
	wantFile(t, f.guestRepo(), "q2.yml", "q2\n")
	wantFile(t, f.guestRepo(), "laptop.go", "package laptop\n")
}

// A guest an older CLI synced has the last sync's fingerprint and no
// per-path record. Its own changes, untouched since, are still the last
// sync's: stashed whole, not taken for an agent's and refused.
func TestSyncStashesAnOlderSyncsChangesWithoutTheRecord(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	writeAt(t, f.local, "README.md", "laptop edit\n")
	if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	record := strings.TrimSpace(mustRun(t, f.guestRepo(), "git", "rev-parse", "--git-path", "repose-synced-paths"))
	if !filepath.IsAbs(record) {
		record = filepath.Join(f.guestRepo(), record)
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	writeAt(t, f.local, "README.md", "laptop edit, later\n")

	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if !s.StashedLastSync || s.GuestKept != 0 {
		t.Fatalf("summary %+v", s)
	}
	wantFile(t, f.guestRepo(), "README.md", "laptop edit, later\n")
}

// agentMidMerge leaves the guest's main in the middle of a merge of a
// side branch (staged side.txt, MERGE_HEAD), with a commit of its own the
// laptop lacks, and gives the laptop a new commit.
func agentMidMerge(t *testing.T, f *syncFixture) {
	t.Helper()
	g := f.guestRepo()
	mustRun(t, g, "git", "checkout", "-q", "-b", "side")
	writeAt(t, g, "side.txt", "side\n")
	mustRun(t, g, "git", "add", "side.txt")
	mustRun(t, g, "git", "commit", "-q", "-m", "side")
	mustRun(t, g, "git", "checkout", "-q", "main")
	writeAt(t, g, "agent.go", "package agent\n")
	mustRun(t, g, "git", "add", "agent.go")
	mustRun(t, g, "git", "commit", "-q", "-m", "agent's commit")
	mustRun(t, g, "git", "merge", "-q", "--no-commit", "--no-ff", "side")
	writeAt(t, f.local, "laptop.go", "package laptop\n")
	mustRun(t, f.local, "git", "add", "laptop.go")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's commit")
}

// A merge, rebase, cherry-pick, revert, am or bisect in progress on the
// machine refuses the sync, naming it, and nothing moves; --stash-machine
// refuses too and says why; --discard-machine throws the state away and
// syncs (I-573).
func TestSyncRefusesWhileTheAgentIsMidMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts SyncOptions
		want string
	}{
		{"plain", SyncOptions{}, "Not synced: the machine's checkout is in the middle of a git merge. Finish or abort it there, or run `repose sync --discard-machine` to end it and move the machine's changes to its git stash."},
		{"stash", SyncOptions{StashRemote: true}, "Not synced: the machine's checkout is in the middle of a git merge, which `--stash-machine` can't keep. Finish or abort it there, or run `repose sync --discard-machine` to end it and move the machine's changes to its git stash."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSyncFixture(t)
			agentMidMerge(t, f)
			g := f.guestRepo()
			head := mustRun(t, g, "git", "rev-parse", "HEAD")
			_, err := syncGuest(context.Background(), f.target, f.local, testSlug, tc.opts)
			wantDirtyRefusal(t, err)
			if msg := err.(*exitError).msg; msg != tc.want {
				t.Fatalf("message:\n%s\nwant:\n%s", msg, tc.want)
			}
			if _, err := os.Stat(filepath.Join(g, ".git", "MERGE_HEAD")); err != nil {
				t.Fatalf("the agent's merge is gone: %v", err)
			}
			if got := mustRun(t, g, "git", "rev-parse", "HEAD"); got != head {
				t.Fatalf("guest HEAD moved to %s", got)
			}
			if st := mustRun(t, g, "git", "status", "--porcelain"); !strings.Contains(st, "A  side.txt") {
				t.Fatalf("guest status %q, want the agent's staged side.txt", st)
			}
			if list := mustRun(t, g, "git", "stash", "list"); list != "" {
				t.Fatalf("stashed: %q", list)
			}
		})
	}
}

func TestSyncDiscardRemoteEndsTheAgentsMerge(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	agentMidMerge(t, f)
	g := f.guestRepo()
	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{DiscardRemote: true})
	if err != nil {
		t.Fatalf("sync --discard-machine: %v", err)
	}
	if _, err := os.Stat(filepath.Join(g, ".git", "MERGE_HEAD")); err == nil {
		t.Fatal("the agent's merge is still in progress")
	}
	if !s.Merged {
		t.Fatalf("summary %+v, want the laptop's commit merged", s)
	}
	wantFile(t, g, "laptop.go", "package laptop\n")
	if _, err := os.Stat(filepath.Join(g, "side.txt")); err == nil {
		t.Fatal("side.txt, the discarded merge's, is still there")
	}
	// The merge's files went to the stash, not away (I-618).
	if list := mustRun(t, g, "git", "stash", "list"); !strings.Contains(list, "repose sync --discard-machine") {
		t.Fatalf("stash list = %q", list)
	}
	if files := mustRun(t, g, "git", "stash", "show", "--include-untracked", "--name-only", "stash@{0}"); !strings.Contains(files, "side.txt") {
		t.Fatalf("the stash holds %q, want side.txt", files)
	}
	if s.StashedFiles != 1 || s.StashRef == "" {
		t.Fatalf("summary %+v, want 1 file stashed", s)
	}
}

// A bisect is named as such.
func TestSyncRefusesDuringABisect(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	mustRun(t, f.guestRepo(), "git", "bisect", "start")
	writeAt(t, f.local, "laptop.go", "package laptop\n")
	mustRun(t, f.local, "git", "add", "laptop.go")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's commit")
	_, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	wantDirtyRefusal(t, err)
	if msg := err.(*exitError).msg; !strings.HasPrefix(msg, "Not synced: the machine's checkout is in the middle of a git bisect.") {
		t.Fatalf("message:\n%s", msg)
	}
}

// The merge's committer is the identity the sync carries, the laptop's,
// even on a guest whose git has none of its own yet (I-574).
func TestSyncMergesWithTheLaptopsIdentity(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	g := f.guestRepo()
	writeAt(t, g, "agent.go", "package agent\n")
	mustRun(t, g, "git", "add", "agent.go")
	mustRun(t, g, "git", "commit", "-q", "-m", "agent's commit")
	mustRun(t, g, "git", "config", "--unset", "user.email")
	mustRun(t, g, "git", "config", "--unset", "user.name")
	writeAt(t, f.local, "laptop.go", "package laptop\n")
	mustRun(t, f.local, "git", "add", "laptop.go")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "laptop's commit")

	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !s.Merged {
		t.Fatalf("summary %+v, want merged", s)
	}
	if got := mustRun(t, g, "git", "log", "-1", "--format=%cn <%ce> %an <%ae>"); got != "Dev Laptop <dev@example.com> Dev Laptop <dev@example.com>" {
		t.Fatalf("merge commit identity = %q", got)
	}
}

// After a sync that kept the agent's file beside the laptop's, a sync
// with nothing new counts the agent's file alone, every untracked file
// on its own; once the agent's file is gone, nothing is the machine's.
func TestSyncNothingNewCountsOnlyTheGuestsOwn(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	writeAt(t, f.local, "README.md", "laptop edit\n")
	writeAt(t, f.local, "notes.md", "laptop notes\n")
	writeAt(t, f.guestRepo(), "gen/a.go", "package gen\n")
	writeAt(t, f.guestRepo(), "gen/b.go", "package gen\n")
	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil || s.GuestKept != 2 {
		t.Fatalf("first sync: %+v %v", s, err)
	}

	s, err = syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Nothing new to sync. The machine has uncommitted changes to 2 files."; !s.GuestAhead || s.String() != want {
		t.Fatalf("summary %+v %q, want %q", s, s.String(), want)
	}

	if err := os.RemoveAll(filepath.Join(f.guestRepo(), "gen")); err != nil {
		t.Fatal(err)
	}
	s, err = syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s.String() != nothingNewLine {
		t.Fatalf("summary %+v %q", s, s.String())
	}
}
