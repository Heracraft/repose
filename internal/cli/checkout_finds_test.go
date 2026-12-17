//go:build !desktopd

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// I-2072: a project made in the dashboard is found from its checkout.

func TestSameRemote(t *testing.T) {
	for _, c := range []struct {
		project, remote string
		want            bool
	}{
		{"", "", true},
		{"github.com/a/b", "github.com/a/b", true},
		// The dashboard kept the path's case before I-2072.
		{"github.com/Owner/Repo", "github.com/owner/repo", true},
		{"https://github.com/Owner/Repo.git", "github.com/owner/repo", true},
		// A bare OWNER/REPO typed into the dashboard is GitHub's.
		{"Owner/Repo", "github.com/owner/repo", true},
		{"Owner/Repo", "gitlab.com/owner/repo", false},
		{"github.com/a/b", "github.com/a/c", false},
		{"", "github.com/a/b", false},
		{"github.com/a/b", "", false},
	} {
		if got := sameRemote(c.project, c.remote); got != c.want {
			t.Errorf("sameRemote(%q, %q) = %v, want %v", c.project, c.remote, got, c.want)
		}
	}
}

func TestResolveFindsDashboardSpelling(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	client := newClient(fake.URL()+"/v1", staticToken("tok"))
	ctx := context.Background()
	p, err := client.CreateProject(ctx, CreateProjectRequest{Name: "todo-app", RemoteURL: "github.com/Owner/Todo-App", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}
	cache := newProjectsCache()
	dir := t.TempDir()
	deps := resolveDeps{RemoteFor: func(string) string { return "github.com/owner/todo-app" }}
	for i := 0; i < 2; i++ { // the second resolve goes by the cache
		res, err := resolveProject(ctx, client, dir, "/cwd", "", &cache, deps)
		if err != nil {
			t.Fatal(err)
		}
		if res.Project == nil || res.Project.ID != p.ID {
			t.Fatalf("resolve %d: got %+v, want %s", i, res.Project, p.ID)
		}
		if cache.ByRemote["github.com/owner/todo-app"].ProjectID != p.ID {
			t.Fatalf("resolve %d: by_remote %+v", i, cache.ByRemote)
		}
	}
}

func TestResolveRefusesTwoSpellingsOfOneRemote(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	client := newClient(fake.URL()+"/v1", staticToken("tok"))
	ctx := context.Background()
	for _, c := range []struct{ name, remote string }{{"a", "github.com/Owner/repo"}, {"b", "github.com/owner/repo"}} {
		if _, err := client.CreateProject(ctx, CreateProjectRequest{Name: c.name, RemoteURL: c.remote, Class: "small"}); err != nil {
			t.Fatal(err)
		}
	}
	cache := newProjectsCache()
	deps := resolveDeps{RemoteFor: func(string) string { return "github.com/owner/repo" }}
	_, err := resolveProject(ctx, client, t.TempDir(), "/cwd", "", &cache, deps)
	if exitCode(err) != ExitUsage || !strings.Contains(err.Error(), "a, b") {
		t.Fatalf("got %v (exit %d)", err, exitCode(err))
	}
}

// adoptEnv is a checkout named name with no remote, and an Env on it.
func adoptEnv(t *testing.T, fake *fakeapi.Fake, name string) *Env {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "git", "init", "-q")
	return &Env{
		Dir: t.TempDir(), Cfg: defaultConfig(), Cache: newProjectsCache(), Cwd: root, HomeDir: t.TempDir(),
		Client: newClient(fake.URL()+"/v1", staticToken("tok")),
		Out:    &discardWriter{}, ErrOut: &discardWriter{},
	}
}

func TestRunAdoptsTheFolderNamesMachine(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := adoptEnv(t, fake, "todo-app")
	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "todo-app", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}

	// No terminal: a refusal that names the machine, and nothing made.
	_, err = resolveForRun(ctx, e, RunOptions{Sync: true}, false)
	if exitCode(err) != ExitProjectNotFound || !strings.Contains(err.Error(), "repose sync todo-app") {
		t.Fatalf("no terminal: %v (exit %d)", err, exitCode(err))
	}

	// A no leaves the run to make its own.
	no := func(string) (bool, error) { return false, nil }
	res, err := resolveForRun(ctx, e, RunOptions{Adopt: no}, false)
	if err != nil || res.Project != nil {
		t.Fatalf("no: %+v, %v", res, err)
	}

	asked := 0
	yes := func(string) (bool, error) { asked++; return true, nil }
	res, err = resolveForRun(ctx, e, RunOptions{Adopt: yes}, false)
	if err != nil || res.Project == nil || res.Project.ID != p.ID || asked != 1 {
		t.Fatalf("yes: %+v, %v, asked %d", res, err, asked)
	}
	if e.adopted != p.ID || !e.checkoutOwnsProject(e.Cwd, res.Project) {
		t.Fatal("the adopted project does not own the checkout, so it gets no `repose` remote")
	}
	// Linked: the next resolve finds it with no question.
	res, err = resolveForRun(ctx, e, RunOptions{Adopt: yes}, false)
	if err != nil || res.Project == nil || res.Project.ID != p.ID || asked != 1 {
		t.Fatalf("again: %+v, %v, asked %d", res, err, asked)
	}
	if n := fake.Calls("POST /v1/projects"); n != 1 {
		t.Fatalf("%d creates", n)
	}
}

func TestRunLeavesAClaimedMachineAlone(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := adoptEnv(t, fake, "todo-app")
	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "todo-app", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}
	e.Cache.ByDir["/elsewhere/todo-app"] = p.ID
	ask := func(string) (bool, error) { t.Fatal("asked about another folder's machine"); return false, nil }
	res, err := resolveForRun(ctx, e, RunOptions{Adopt: ask}, false)
	if err != nil || res.Project != nil {
		t.Fatalf("got %+v, %v", res, err)
	}
	// A machine with a checkout is another folder's too.
	q, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "web", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Client.SetCheckout(ctx, q.ID, "web"); err != nil {
		t.Fatal(err)
	}
	e = adoptEnv(t, fake, "web")
	if res, err := resolveForRun(ctx, e, RunOptions{Adopt: ask}, false); err != nil || res.Project != nil {
		t.Fatalf("web: %+v, %v", res, err)
	}
}

func TestResolveByTheReposeRemote(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := adoptEnv(t, fake, "todo-app")
	mustRun(t, e.Cwd, "git", "remote", "add", "origin", "git@github.com:owner/todo-app.git")
	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "todo-app", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ensureReposeRemote(e.Cwd, p.Slug, "todo-app"); err != nil {
		t.Fatal(err)
	}
	res, err := resolveProject(ctx, e.Client, e.Dir, e.Cwd, "", &e.Cache, defaultResolveDeps())
	if err != nil || res.Project == nil || res.Project.ID != p.ID {
		t.Fatalf("got %+v, %v", res, err)
	}
	if !e.checkoutOwnsProject(e.Cwd, res.Project) {
		t.Fatal("the linked project does not own its checkout")
	}
}

// Review 2026-12-08 finding 5: `repose rm` from another folder leaves
// the checkout's `repose` remote behind; the next resolve there removes
// it and says which machine it named.
func TestResolveRemovesADeadReposeRemote(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := adoptEnv(t, fake, "todo-app")
	if _, err := ensureReposeRemote(e.Cwd, "todo-app-2", "todo-app"); err != nil {
		t.Fatal(err)
	}
	res, err := resolveProject(ctx, e.Client, e.Dir, e.Cwd, "", &e.Cache, defaultResolveDeps())
	if err != nil || res.Project != nil || res.Unlinked != "todo-app-2" {
		t.Fatalf("got %+v, %v", res, err)
	}
	if u := remoteURLOf(e.Cwd, reposeRemoteName); u != "" {
		t.Fatalf("the remote is still there: %q", u)
	}
	e.noteUnlinked(res)
	if out := e.ErrOut.(*discardWriter).buf.String(); !strings.Contains(out, "todo-app-2") {
		t.Fatalf("said %q", out)
	}
}

func TestStopLineNamesStartBeforeFetch(t *testing.T) {
	two := 2
	g := guestStatus{git: []gitRow{{Branch: "main", NotOnLaptop: &two}}}
	if l := withStopLeft("Stopped todo-app in 3s.", "todo-app", g); !strings.Contains(l, "`repose start todo-app`") {
		t.Fatalf("got %q", l)
	}
	zero := 0
	g = guestStatus{git: []gitRow{{Branch: "main", NotOnLaptop: &zero}}}
	if l := withStopLeft("Stopped todo-app in 3s.", "todo-app", g); strings.Contains(l, "repose start") {
		t.Fatalf("nothing to fetch, got %q", l)
	}
}
