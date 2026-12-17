//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// TestAmbiguousSnapshotIDListsTheCandidates is ENG-410: snapshots taken
// minutes apart share the start of their id (a timestamp), so the start
// names several. The refusal lists each one as `snapshots list` shows
// it, and one of those resolves.
func TestAmbiguousSnapshotIDListsTheCandidates(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, p := newRoundtripEnv(t, fake)
	ctx := context.Background()
	for range 2 {
		if _, err := e.Client.CreateSnapshot(ctx, p.ID); err != nil {
			t.Fatal(err)
		}
	}
	snaps, err := e.Client.ListSnapshots(ctx, p.ID)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("snapshots: %v %v", snaps, err)
	}
	start := snaps[0].ID[:4]
	if snaps[1].ID[:4] != start {
		t.Fatalf("the fake's ids no longer share a start: %s %s", snaps[0].ID, snaps[1].ID)
	}
	_, err = resolveSnapshotID(ctx, e, "", start)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != ExitUsage {
		t.Fatalf("start of the id: %v", err)
	}
	for _, s := range snaps {
		if !strings.Contains(ee.msg, shortID(s.ID)) {
			t.Errorf("refusal does not list %s: %q", shortID(s.ID), ee.msg)
		}
	}
	for _, s := range snaps {
		got, err := resolveSnapshotID(ctx, e, "", shortID(s.ID))
		if err != nil || got != s.ID {
			t.Errorf("shown id %s: %q %v", shortID(s.ID), got, err)
		}
	}
}

// TestMatchIDNeverPicksBetweenAStartAndAShownID is ENG-410's day-2
// review: a part that starts one id and starts another's shown 8 names
// both, so a restore in place cannot take the snapshot the user did not
// mean; the refusal lists both.
func TestMatchIDNeverPicksBetweenAStartAndAShownID(t *testing.T) {
	ids := []string{"660cb2c3-0000-7000-8000-000000000001", "01a24b74-52f2-7158-a486-511c660cb2c3"}
	if got := matchID(ids, "660c"); len(got) != 2 {
		t.Fatalf("660c: %v, want both", got)
	}
	if got := matchID(ids, "01a2"); len(got) != 1 || got[0] != ids[1] {
		t.Fatalf("01a2: %v", got)
	}
	if got := matchID(ids, "1c660cb2c3"); len(got) != 1 || got[0] != ids[1] {
		t.Fatalf("an end only one id has: %v", got)
	}
}

// TestRestoreNamesTheSecretsItLeaves is ENG-411: a destroyed project
// came back without its secrets and nothing said so. The restore's last
// lines name each secret the source kept.
func TestRestoreNamesTheSecretsItLeaves(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e := newLifecycleEnv(t, fake)
	e.TargetFor = hostTarget
	var out strings.Builder
	e.Out = &out
	ctx := context.Background()
	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "age", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Client.PutSecret(ctx, p.ID, "REVIEW_A", []byte("v")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Client.DestroyProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := RestoreCmd(ctx, e, "age", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "REVIEW_A") {
		t.Fatalf("restore output names no secret it left: %q", got)
	}
	// A project that had none ends on the restore's one line.
	q, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "bare", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Client.DestroyProject(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := RestoreCmd(ctx, e, "bare", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "\n"); n != 1 {
		t.Fatalf("restore of a project with no secrets printed %d lines: %q", n, out.String())
	}
}
