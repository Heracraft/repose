//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func TestRestartRunningAndStoppedProject(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e := newLifecycleEnv(t, fake)
	var out, errBuf bytes.Buffer
	e.Out = &out
	e.ErrOut = &errBuf
	ctx := context.Background()

	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "app", Class: "large"})
	if err != nil {
		t.Fatal(err)
	}
	if err := StartCmd(ctx, e, p.ID); err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	out.Reset()
	errBuf.Reset()

	if err := RestartCmd(ctx, e, RestartOptions{Project: p.Slug, Yes: true}); err != nil {
		t.Fatalf("RestartCmd running: %v (err=%s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "app is running") {
		t.Fatalf("expected running line, got:\n%s", out.String())
	}
	got, err := e.Client.GetProject(ctx, p.ID)
	if err != nil || got.State != "running" {
		t.Fatalf("state after restart = %q err=%v, want running", got.State, err)
	}

	// Stopped project starts directly without stopping first.
	p2, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "idle-app", Class: "large"})
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := RestartCmd(ctx, e, RestartOptions{Project: p2.Slug, Yes: true}); err != nil {
		t.Fatalf("RestartCmd stopped: %v (err=%s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "idle-app is running") {
		t.Fatalf("expected running line for stopped project, got:\n%s", out.String())
	}
}
