//go:build !desktopd

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// `repose triggers add NAME --headless` (DECISIONS I-1941), through the
// real command tree: the flag reaches the body, the api's base gate
// comes back as its own words, and agy is refused before a round trip.
func TestTriggersAddHeadless(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("REPOSE_API_URL", fake.URL()+"/v1")
	t.Setenv("REPOSE_PROJECT", "")
	if err := os.MkdirAll(filepath.Join(cfg, "repose"), 0o700); err != nil {
		t.Fatal(err)
	}
	creds, _ := json.Marshal(Credentials{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour), LogtoIssuer: "https://auth.example"})
	if err := os.WriteFile(filepath.Join(cfg, "repose", "credentials.json"), creds, 0o600); err != nil {
		t.Fatal(err)
	}
	// agy ships only on the Ubuntu base, so the machine runs it.
	fake.SetDefaultGuestRuntime("erofs")
	client := newClient(fake.URL()+"/v1", staticToken("tok"))
	ctx := context.Background()
	p, err := client.CreateProject(ctx, CreateProjectRequest{Name: "izma", Class: "large"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetBaseVersion(p.ID, "2026.12.10")

	run := func(args ...string) error {
		root := newRootCmd("test")
		root.SetArgs(args)
		root.SetOut(&strings.Builder{})
		root.SetErr(&strings.Builder{})
		return root.ExecuteContext(ctx)
	}
	headless := func(name string) bool {
		t.Helper()
		ts, err := client.ListTriggers(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range ts {
			if tr.Name == name {
				return tr.Headless
			}
		}
		t.Fatalf("no trigger %s", name)
		return false
	}
	quietStdout(t)

	// No base carries it yet: the api's 409, in its own words, exit 1.
	err = run("triggers", "add", "sweep", "--every", "daily 03:00", "--headless", "--project", "izma")
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != ExitGeneric || !strings.Contains(ee.Error(), "headless") {
		t.Fatalf("--headless before any base carries it: %v, want exit 1 naming headless", err)
	}

	fake.SetHeadlessMinBase("2026.12.01")
	if err := run("triggers", "add", "sweep", "--every", "daily 03:00", "--headless", "--project", "izma"); err != nil {
		t.Fatalf("--headless on a base that carries it: %v", err)
	}
	if !headless("sweep") {
		t.Fatal("--headless did not reach the trigger")
	}
	// A flag the user did not pass leaves it as it is.
	if err := run("triggers", "add", "sweep", "--concurrency", "2", "--project", "izma"); err != nil {
		t.Fatal(err)
	}
	if !headless("sweep") {
		t.Fatal("an edit that did not name --headless turned it off")
	}
	if err := run("triggers", "add", "sweep", "--headless=false", "--project", "izma"); err != nil {
		t.Fatal(err)
	}
	if headless("sweep") {
		t.Fatal("--headless=false left it on")
	}

	err = run("triggers", "add", "sweep", "--agent", "agy", "--headless", "--project", "izma")
	if !errors.As(err, &ee) || ee.code != ExitUsage || !strings.Contains(ee.Error(), "one-shot") {
		t.Fatalf("--agent agy --headless: %v, want exit 2 naming the one-shot form", err)
	}
	// The api refuses an agy that the flags do not name: the trigger's own.
	if err := run("triggers", "add", "sweep", "--agent", "agy", "--project", "izma"); err != nil {
		t.Fatal(err)
	}
	err = run("triggers", "add", "sweep", "--headless", "--project", "izma")
	if !errors.As(err, &ee) || ee.code != ExitUsage || !strings.Contains(ee.Error(), "one-shot") {
		t.Fatalf("--headless on an agy trigger: %v, want the api's exit 2", err)
	}
	// New trigger without --headless or --interactive defaults to headless=true (I-2771).
	if err := run("triggers", "add", "bgjob", "--every", "daily 04:00", "--project", "izma"); err != nil {
		t.Fatalf("default trigger add: %v", err)
	}
	if !headless("bgjob") {
		t.Fatal("new trigger should default to headless=true")
	}
	// --interactive opts into a Workspace thread (headless=false).
	if err := run("triggers", "add", "bgjob", "--interactive", "--project", "izma"); err != nil {
		t.Fatalf("--interactive: %v", err)
	}
	if headless("bgjob") {
		t.Fatal("--interactive did not turn headless off")
	}
	// --headless and --interactive together are refused.
	err = run("triggers", "add", "bgjob", "--headless", "--interactive", "--project", "izma")
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("--headless --interactive: %v, want mutually exclusive usage error", err)
	}
}

// `triggers runs --json` names each run's folder in the machine, built
// from the trigger's name and the run id, for a run that opened a window:
// the saved scrollback and a headless run's output are there (I-1941).
// A skip opened none and gets none.
func TestTriggerRunsJSONNamesTheRunFolder(t *testing.T) {
	e, _ := newContractRunsEnv(t)
	out := &discardWriter{}
	e.Out, e.JSON = out, true
	if err := TriggersRunsCmd(context.Background(), e, "", "", 0, false, false); err != nil {
		t.Fatal(err)
	}
	var runs []map[string]any
	if err := json.Unmarshal([]byte(out.buf.String()), &runs); err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		got, _ := r["run_folder"].(string)
		want := ""
		if r["window"] != nil && r["window"] != "" {
			want = "~/.repose/triggers/apply/runs/" + r["run_id"].(string) + "/"
		}
		if got != want {
			t.Errorf("run %v: run_folder %q, want %q", r["run_id"], got, want)
		}
	}
}
