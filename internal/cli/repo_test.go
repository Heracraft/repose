//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func TestParseRepoArg(t *testing.T) {
	for in, want := range map[string]string{
		"acme/Todo":                        "acme/Todo",
		" acme/todo ":                      "acme/todo",
		"github.com/acme/todo":             "acme/todo",
		"GitHub.com/acme/todo":             "acme/todo",
		"https://github.com/acme/todo.git": "acme/todo",
		"https://github.com/acme/todo/":    "acme/todo",
		"git@github.com:acme/todo.git":     "acme/todo",
		"ssh://git@github.com/acme/todo":   "acme/todo",
		"acme/todo.js":                     "acme/todo.js",
		"todo":                             "",
		"acme/todo/tree/main":              "",
		"gitlab.com/acme/todo":             "",
		"https://gitlab.com/acme/todo":     "",
		"acme/../etc":                      "",
		"acme/to do":                       "",
		"github.com/acme":                  "",
		"acme:todo":                        "",
	} {
		got, ok := parseRepoArg(in)
		if got != want || ok != (want != "") {
			t.Errorf("parseRepoArg(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestRepoFlagRefusesWhatItCannotMean(t *testing.T) {
	for _, o := range []RunOptions{
		{Repo: "acme/todo", On: "web"},
		{Repo: "acme/todo", Session: "abc"},
		{Repo: "not a repo"},
	} {
		var ue cobraUsageError
		if err := checkRepoFlag(&o); !errors.As(err, &ue) {
			t.Errorf("%+v: %v, want a usage error", o, err)
		}
	}
}

// writeCloneState stands in for guestd's clone.json on the fixture guest.
func writeCloneState(t *testing.T, guestHome, body string) {
	t.Helper()
	dir := filepath.Join(guestHome, ".repose")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clone.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// `repose run --repo` (DECISIONS I-1968): a new machine is made with
// clone and the repository's remote, nothing of the laptop's folder is
// synced, and the run waits for the machine's clone and says where it is.
func TestRunRepoMakesAMachineThatClones(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	out := &discardWriter{}
	f.env.Out = out
	writeCloneState(t, f.guestHome, `{"repo":"acme/Todo","state":"done","checkout":"Todo","attempts":1}`)

	if err := runRun(context.Background(), f.env, RunOptions{Repo: "acme/Todo", NoAttach: true}, false); err != nil {
		t.Fatalf("runRun: %v", err)
	}
	projects, err := f.env.Client.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 {
		t.Fatalf("projects = %+v", projects)
	}
	p := projects[0]
	if p.RemoteURL != "github.com/acme/todo" || p.CloneRepository == nil || *p.CloneRepository != "acme/todo" || p.State != "running" {
		t.Fatalf("project = %+v", p)
	}
	if !strings.Contains(out.buf.String(), "~/Todo") {
		t.Fatalf("output = %q, want the checkout named", out.buf.String())
	}

	// A second run finds the same machine by its remote.
	if err := runRun(context.Background(), f.env, RunOptions{Repo: "github.com/acme/todo", NoAttach: true}, false); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if projects, _ := f.env.Client.ListProjects(context.Background()); len(projects) != 1 {
		t.Fatalf("a second run made another machine: %+v", projects)
	}
	// Another name for the same repository is refused: a remote has one
	// machine.
	err = runRun(context.Background(), f.env, RunOptions{Repo: "acme/todo", Name: "todo-2", NoAttach: true}, false)
	if code := exitCodeOf(err); code != ExitUsage {
		t.Fatalf("a second machine for the remote: %v (exit %d)", err, code)
	}
}

func TestRunRepoSaysWhyTheCloneFailed(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	writeCloneState(t, f.guestHome, `{"repo":"acme/secret","state":"failed","code":"auth","message":"GitHub would not let this machine clone acme/secret."}`)
	err := runRun(context.Background(), f.env, RunOptions{Repo: "acme/secret", NoAttach: true}, false)
	if exitCodeOf(err) != ExitGeneric || !strings.Contains(err.Error(), "acme/secret") {
		t.Fatalf("failed clone: %v", err)
	}
}

func TestRunRepoOnABaseThatCannotClone(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	err := runRun(context.Background(), f.env, RunOptions{Repo: "acme/old", NoAttach: true}, false)
	if exitCodeOf(err) != ExitGeneric {
		t.Fatalf("no clone.json: %v", err)
	}
}
