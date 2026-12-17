//go:build !desktopd

package cli

import (
	"context"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// ENG-403, DECISIONS I-1992: `repose host ls` shows the disk pool a
// host's machines share and what of it is free, so the ceiling is seen
// before a full pool hits it.
func TestHostLsShowsTheDiskPool(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, _ := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out = out
	fake.AddOwnedLinuxHost("review-x86")
	fake.SetOwnedHostDisk("review-x86", 95<<30, 12<<30)
	if err := HostLsCmd(ctx, e); err != nil {
		t.Fatal(err)
	}
	got := out.buf.String()
	if !strings.Contains(got, "DISK") || !strings.Contains(got, "95 GB, 12 GB free") {
		t.Fatalf("host ls:\n%s", got)
	}
}

// ENG-395: `repose resize e2e-x-b 1T` was accepted on a 95 GiB pool. It
// is refused, the figure named, and the disk keeps its size.
func TestResizePastTheHostDiskIsRefused(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, p := newRoundtripEnv(t, fake)
	e.Out, e.ErrOut = &discardWriter{}, &discardWriter{}
	fake.SetProjectHost(p.ID, fake.AddOwnedLinuxHost("review-x86"))
	fake.SetOwnedHostDisk("review-x86", 95<<30, 90<<30)
	err := ResizeCmd(ctx, e, p.ID, 1<<40)
	if err == nil || !strings.Contains(err.Error(), "85G") || !strings.Contains(err.Error(), "review-x86") {
		t.Fatalf("resize 1T on a 95 GiB pool: %v", err)
	}
	pr, _ := e.Client.GetProject(ctx, p.ID)
	if pr.VolumeBytes == 1<<40 {
		t.Fatal("the refused resize grew the disk")
	}
}

// ENG-395, ENG-418, DECISIONS I-1994: a destroy on a host whose disk pool
// is full ends, and its last line says it kept no final snapshot rather
// than promising one.
func TestDestroyOnAFullHostSaysTheSnapshotWasSkipped(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, p := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out, e.ErrOut = out, &discardWriter{}
	fake.SetProjectHost(p.ID, fake.AddOwnedLinuxHost("review-x86"))
	fake.SetOwnedHostDisk("review-x86", 95<<30, 0)
	if err := DestroyCmd(ctx, e, p.ID, true, true, nil); err != nil {
		t.Fatal(err)
	}
	got := out.buf.String()
	if !strings.Contains(got, "no final snapshot") || !strings.Contains(got, "review-x86") || strings.Contains(got, "is kept on your host") {
		t.Fatalf("rm --wait on a full host:\n%s", got)
	}
}

// DECISIONS I-1992: a machine the disk guard stopped says why in `repose
// ls` and `repose status`, as an out-of-memory stop does; a running
// machine whose disk took errors when the pool filled does not read as
// running with nothing wrong.
func TestDiskGuardLinesAreShown(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, p := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out, e.ErrOut = out, &discardWriter{}
	fake.SetProjectHost(p.ID, fake.AddOwnedLinuxHost("review-x86"))
	fake.SetState(p.ID, "stopped")
	stopped := "stopped: your host review-x86's disk is nearly full and todo-app was filling it, so repose stopped todo-app to keep the others running. `repose start todo-app` starts it again; files you delete in it free the space"
	fake.SetLastError(p.ID, "disk_stopped: "+stopped)
	for name, run := range map[string]func() error{"ls": func() error { return ProjectsCmd(ctx, e) }, "status": func() error { return StatusCmd(ctx, e, "") }} {
		out.buf.Reset()
		if err := run(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.buf.String(), "repose start todo-app") {
			t.Fatalf("%s of a disk-guard stop:\n%s", name, out.buf.String())
		}
	}
	fake.SetState(p.ID, "running")
	fake.SetLastError(p.ID, "disk_errors: your host review-x86's disk filled up while todo-app ran, so todo-app's disk may be read-only. `repose restart todo-app` checks and repairs it")
	for name, run := range map[string]func() error{"ls": func() error { return ProjectsCmd(ctx, e) }, "status": func() error { return StatusCmd(ctx, e, "") }} {
		out.buf.Reset()
		if err := run(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.buf.String(), "repose restart todo-app") {
			t.Fatalf("%s of a running machine with disk errors:\n%s", name, out.buf.String())
		}
	}
}

// The review's second pass: on a host whose disk pool is nearly full the
// question before a destroy, and the line of a destroy that does not
// wait, say the final snapshot may be skipped instead of promising it.
func TestDestroyOnANearlyFullHostSaysTheSnapshotMayBeSkipped(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, p := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out, e.ErrOut = out, &discardWriter{}
	fake.SetProjectHost(p.ID, fake.AddOwnedLinuxHost("review-x86"))
	fake.SetOwnedHostDisk("review-x86", 95<<30, 5<<30)
	var asked string
	no := func(prompt string) (bool, error) { asked = prompt; return false, nil }
	_ = DestroyCmd(ctx, e, p.ID, false, false, no)
	if !strings.Contains(asked, "may keep no final snapshot") || strings.Contains(asked, "is kept on your host") {
		t.Fatalf("question: %q", asked)
	}
	if err := DestroyCmd(ctx, e, p.ID, true, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); !strings.Contains(got, "may keep no final snapshot") || strings.Contains(got, "is kept on your host") {
		t.Fatalf("rm without --wait:\n%s", got)
	}
}
