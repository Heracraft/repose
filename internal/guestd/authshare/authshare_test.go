package authshare

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

func fixture(t *testing.T) (*Keeper, *sysdep.FakeRunner, string, string) {
	t.Helper()
	p := sysdep.Paths{Root: t.TempDir()}
	share := filepath.Join(p.RunDir(), "claude-auth", ".credentials.json")
	target := filepath.Join(p.Home(), ".claude", ".credentials.json")
	for _, f := range []string{share, target, filepath.Join(p.Root, Script)} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.Root, Script), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(share, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The bind, as the same inode: a hard link stands in for it.
	if err := os.Link(share, target); err != nil {
		t.Fatal(err)
	}
	run := sysdep.NewFakeRunner()
	clk := time.Date(2026, 11, 29, 22, 0, 0, 0, time.UTC)
	return &Keeper{Paths: p, Run: run, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return clk }}, run, share, target
}

func rebinds(run *sysdep.FakeRunner) int {
	n := 0
	for _, c := range run.Calls() {
		if strings.Contains(strings.Join(c.Argv, " "), Script) {
			n++
		}
	}
	return n
}

// TestReplacedShareFileIsBoundAgain (ENG-260, I-1780): while the bind is
// the share's file, nothing runs; once the share's file is replaced by
// rename (the bind now pins another inode), the keeper runs the guest's
// rebind once; a failed rebind waits RetryAfter.
func TestReplacedShareFileIsBoundAgain(t *testing.T) {
	k, run, share, _ := fixture(t)
	ctx := context.Background()
	if k.Stale() || k.Check(ctx) || rebinds(run) != 0 {
		t.Fatalf("a current bind was bound again: %d", rebinds(run))
	}
	tmp := share + ".new"
	if err := os.WriteFile(tmp, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, share); err != nil {
		t.Fatal(err)
	}
	if !k.Stale() {
		t.Fatal("a bind of the replaced file is not seen as stale")
	}
	if !k.Check(ctx) || rebinds(run) != 1 {
		t.Fatalf("rebinds = %d, want 1", rebinds(run))
	}
	run.Match[Script] = sysdep.RunResult{ExitCode: 1}
	k.Check(ctx)
	k.Check(ctx)
	if n := rebinds(run); n != 2 {
		t.Fatalf("after a failed rebind, tries = %d, want one more and then a wait", n)
	}
}

// TestNoShareNoBindNoScriptIsLeftAlone: a guest without the share, a
// login file of the guest's own, or a base without the script, runs
// nothing.
func TestNoShareNoBindNoScriptIsLeftAlone(t *testing.T) {
	k, run, share, target := fixture(t)
	ctx := context.Background()
	if err := os.Remove(share); err != nil {
		t.Fatal(err)
	}
	if k.Check(ctx) {
		t.Fatal("no share, yet a rebind ran")
	}
	if err := os.WriteFile(share, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(k.Paths.Root, Script)); err != nil {
		t.Fatal(err)
	}
	if k.Check(ctx) {
		t.Fatal("a base without the script ran a rebind")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if k.Check(ctx) || rebinds(run) != 0 {
		t.Fatalf("rebinds = %d", rebinds(run))
	}
}
