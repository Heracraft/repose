//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func TestGPUConfigAndRepoToml(t *testing.T) {
	dir := t.TempDir()
	cfgText := `
default_gpu = true

[projects.cpu-only]
gpu = false
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if !cfg.projectGPU("other") {
		t.Fatal("default_gpu=true should enable GPU for unlisted project")
	}
	if cfg.projectGPU("cpu-only") {
		t.Fatal("[projects.cpu-only] gpu = false should override default_gpu")
	}

	repo := t.TempDir()
	if repoConfigGPU(repo) {
		t.Fatal("absent repose.toml should return false")
	}
	if err := os.WriteFile(filepath.Join(repo, "repose.toml"), []byte("gpu = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !repoConfigGPU(repo) {
		t.Fatal("repose.toml with gpu = true should return true")
	}
	// Explicit [projects.cpu-only] gpu = false must override repose.toml gpu = true;
	// explicit CLI --gpu overrides everything.
	if cfg.resolveGPU("cpu-only", false, repo) {
		t.Fatal("[projects.cpu-only] gpu = false should override repose.toml")
	}
	if !cfg.resolveGPU("cpu-only", true, repo) {
		t.Fatal("--gpu flag should override [projects.cpu-only] gpu = false")
	}
	if !cfg.resolveGPU("other", false, repo) {
		t.Fatal("repose.toml gpu = true should enable GPU for unlisted project")
	}
}

func TestGPUResizeCmd(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	hostID := fake.AddOwnedHost("m4-mini")
	fake.SetHostGPU(hostID, true)

	e := newLifecycleEnv(t, fake)
	out := &bytes.Buffer{}
	e.Out = out

	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{
		Name:      "gpu-app",
		Class:     "large",
		Placement: "own",
		Host:      hostID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Running -> decline confirm leaves GPU off.
	asked := ""
	err = ResizeGPUCmd(ctx, e, p.Slug, true, func(prompt string) (bool, error) {
		asked = prompt
		return false, nil
	})
	if err == nil || !strings.Contains(asked, "Enabling GPU") {
		t.Fatalf("expected confirm decline, err=%v prompt=%q", err, asked)
	}
	got, _ := e.Client.GetProject(ctx, p.ID)
	if got.GPU {
		t.Fatal("GPU should remain off after declined confirm")
	}

	// Running -> confirm=nil (-y) stops, enables GPU, starts again.
	out.Reset()
	if err := ResizeGPUCmd(ctx, e, p.Slug, true, nil); err != nil {
		t.Fatalf("ResizeGPUCmd enable: %v", err)
	}
	got, _ = e.Client.GetProject(ctx, p.ID)
	if !got.GPU || got.State != "running" {
		t.Fatalf("want GPU=true running, got GPU=%v state=%s", got.GPU, got.State)
	}
	if !strings.Contains(out.String(), "Turned GPU on") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	// Idempotent when already on.
	out.Reset()
	if err := ResizeGPUCmd(ctx, e, p.Slug, true, nil); err != nil {
		t.Fatalf("ResizeGPUCmd idempotent: %v", err)
	}
	if !strings.Contains(out.String(), "has GPU on") {
		t.Fatalf("unexpected idempotent output: %q", out.String())
	}

	// Stopped -> --no-gpu updates without starting.
	opID, err := e.Client.StopProject(ctx, p.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Client.GetOp(ctx, p.ID, opID); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := ResizeGPUCmd(ctx, e, p.Slug, false, nil); err != nil {
		t.Fatalf("ResizeGPUCmd disable stopped: %v", err)
	}
	got, _ = e.Client.GetProject(ctx, p.ID)
	if got.GPU || got.State != "stopped" {
		t.Fatalf("want GPU=false stopped, got GPU=%v state=%s", got.GPU, got.State)
	}
}

func TestGPUResizeRefusedOnHostedRestartsMachine(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e := newLifecycleEnv(t, fake)
	out := &bytes.Buffer{}
	e.Out = out

	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{
		Name:      "cloud-app",
		Class:     "large",
		Placement: "hosted",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	err = ResizeGPUCmd(ctx, e, p.Slug, true, nil)
	if err == nil {
		t.Fatal("expected refusal enabling GPU on hosted project")
	}
	got, _ := e.Client.GetProject(ctx, p.ID)
	if got.GPU {
		t.Fatal("hosted project should not have GPU enabled")
	}
	if got.State != "running" {
		t.Fatalf("expected rollback start to leave project running, got %s", got.State)
	}
}

func TestGPUFlagsAndStatus(t *testing.T) {
	root := docsRoot()
	runCmd, _, err := root.Find([]string{"new"})
	if err != nil || runCmd.Name() != "run" {
		t.Fatalf("expected `new` alias to resolve to `run`, got %v err=%v", runCmd, err)
	}
	if runCmd.Flags().Lookup("gpu") == nil {
		t.Fatal("expected --gpu flag on `repose run`")
	}

	resizeCmd, _, err := root.Find([]string{"resize"})
	if err != nil {
		t.Fatalf("find resize: %v", err)
	}
	if resizeCmd.Flags().Lookup("gpu") == nil || resizeCmd.Flags().Lookup("no-gpu") == nil {
		t.Fatal("expected --gpu and --no-gpu flags on `repose resize`")
	}

	var b bytes.Buffer
	writeStatusLines(&b, &Project{Slug: "m4-box", State: "running", Class: "large", GPU: true}, nil, nil, nil)
	if !strings.Contains(b.String(), "gpu") || !strings.Contains(b.String(), "on") {
		t.Fatalf("expected gpu row in status output, got:\n%s", b.String())
	}
	b.Reset()
	writeStatusLines(&b, &Project{Slug: "cpu-box", State: "running", Class: "large", GPU: false}, nil, nil, nil)
	if strings.Contains(b.String(), "gpu") {
		t.Fatalf("did not expect gpu row when GPU=false, got:\n%s", b.String())
	}
}
