package project

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// cloneRunner is the FakeRunner with `git clone` answered by clone: the
// argv's last element is the directory git would make.
type cloneRunner struct {
	*sysdep.FakeRunner
	mu    sync.Mutex
	clone func(dir string) sysdep.RunResult
	order []string
}

func (r *cloneRunner) Run(ctx context.Context, spec sysdep.RunSpec) (sysdep.RunResult, error) {
	joined := strings.Join(spec.Argv, " ")
	r.mu.Lock()
	r.order = append(r.order, joined)
	f := r.clone
	r.mu.Unlock()
	if len(spec.Argv) > 2 && spec.Argv[0] == "git" && spec.Argv[1] == "clone" {
		_, _ = r.FakeRunner.Run(ctx, spec)
		return f(spec.Argv[len(spec.Argv)-1]), nil
	}
	return r.FakeRunner.Run(ctx, spec)
}

func (r *cloneRunner) set(f func(dir string) sysdep.RunResult) {
	r.mu.Lock()
	r.clone = f
	r.mu.Unlock()
}

func (r *cloneRunner) index(want string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, c := range r.order {
		if strings.Contains(c, want) {
			return i
		}
	}
	return -1
}

// cloned is a `git clone` that made dir a repository.
func cloned(dir string) sysdep.RunResult {
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644)
	return sysdep.RunResult{}
}

func failing(stderr string) func(string) sysdep.RunResult {
	return func(string) sysdep.RunResult { return sysdep.RunResult{ExitCode: 128, Stderr: []byte(stderr)} }
}

func newCloneHandler(t *testing.T, clone func(string) sysdep.RunResult) (*Handler, sysdep.Paths, *cloneRunner) {
	t.Helper()
	p := sysdep.Paths{Root: t.TempDir()}
	run := &cloneRunner{FakeRunner: sysdep.NewFakeRunner(), clone: clone}
	h := New(p, run, quietLog())
	h.uid, h.gid = -1, -1
	if err := os.MkdirAll(p.Home(), 0o755); err != nil {
		t.Fatal(err)
	}
	return h, p, run
}

func cloneReq(t *testing.T, remote, clone string) *guestdv1.SetupProject {
	t.Helper()
	b, err := json.Marshal(map[string]any{"project_id": "p1", "slug": "todo-app", "remote_url": remote, "clone": clone})
	if err != nil {
		t.Fatal(err)
	}
	return &guestdv1.SetupProject{ProjectSlug: "todo-app", RemoteUrl: remote, ProjectJson: b}
}

func waitClone(t *testing.T, h *Handler, state string) CloneStatus {
	t.Helper()
	// Under a load of 9 on the dev box a clone took 4.6 s here against
	// 0.1 to 0.3 s idle; 30 s clears that spread.
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, ok := h.CloneStatusNow()
		h.mu.RLock()
		running := h.cloning
		h.mu.RUnlock()
		if ok && st.State == state && (state == CloneCloning || !running) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("clone.json never reached %s: %+v (running %v)", state, st, running)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSetupClonesBeforeTheSession(t *testing.T) {
	h, p, run := newCloneHandler(t, cloned)
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/heracraft/todo-app", "Heracraft/Todo-App")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	st := waitClone(t, h, CloneDone)
	if st.Checkout != "Todo-App" || st.Attempts != 1 || st.Repo != "Heracraft/Todo-App" {
		t.Fatalf("clone.json = %+v", st)
	}
	if fi, err := os.Stat(filepath.Join(p.ProjectDir("Todo-App"), ".git")); err != nil || !fi.IsDir() {
		t.Fatalf("~/Todo-App has no .git: %v", err)
	}
	if _, err := os.Stat(p.CloneTmp()); !os.IsNotExist(err) {
		t.Fatalf("clone-tmp left behind: %v", err)
	}
	if h.Checkout() != "Todo-App" {
		t.Fatalf("Checkout() = %q", h.Checkout())
	}
	c, ok := run.Ran("git clone")
	if !ok || c.User != "dev" || !strings.Contains(strings.Join(c.Argv, " "), "https://github.com/Heracraft/Todo-App.git") {
		t.Fatalf("clone = %+v, %v", c, ok)
	}
	if !slicesContain(c.Env, "GIT_TERMINAL_PROMPT=0") {
		t.Fatalf("clone may prompt: env %v", c.Env)
	}
	if _, ok := run.Ran("git remote add origin https://github.com/heracraft/todo-app.git"); !ok {
		t.Fatalf("origin not set; calls: %v", run.Calls())
	}
	if _, ok := run.Ran("url.https://github.com/.insteadOf git@github.com:"); !ok {
		t.Fatalf("no HTTPS rewrite for the SSH origin; calls: %v", run.Calls())
	}
	if ci, si := run.index("git clone"), run.index("start "+TmuxUnit); ci < 0 || si < 0 || ci > si {
		t.Fatalf("clone at %d, session at %d: the session must open in the checkout", ci, si)
	}
}

func TestCloneWaitsForItsCredential(t *testing.T) {
	h, p, run := newCloneHandler(t, failing("fatal: could not read Username for 'https://github.com': terminal prompts disabled\n"))
	var notified []string
	h.SetCloneNotify(func(s string) { notified = append(notified, s) })
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	st := waitClone(t, h, CloneCloning)
	if st.Code != CloneCodeAuth {
		t.Fatalf("waiting clone = %+v", st)
	}
	if _, err := os.Stat(p.CheckoutFile()); !os.IsNotExist(err) {
		t.Fatalf("a failed try wrote a checkout: %v", err)
	}
	// The grant arrives with a connector set.
	run.set(cloned)
	h.NudgeClone()
	st = waitClone(t, h, CloneDone)
	if st.Attempts < 2 || st.Checkout != "b" || len(notified) != 0 {
		t.Fatalf("clone.json = %+v, notified %v", st, notified)
	}
}

func TestCloneFailsForGoodOnAFullDisk(t *testing.T) {
	h, p, _ := newCloneHandler(t, failing("fatal: write error: No space left on device\n"))
	got := make(chan string, 1)
	h.SetCloneNotify(func(s string) { got <- s })
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	st := waitClone(t, h, CloneFailed)
	if st.Code != CloneCodeDiskFull || st.Attempts != 1 || st.Message == "" {
		t.Fatalf("clone.json = %+v", st)
	}
	select {
	case s := <-got:
		if s != st.Message {
			t.Fatalf("notified %q, clone.json says %q", s, st.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the owner was not told")
	}
	if _, err := os.Stat(p.CheckoutFile()); !os.IsNotExist(err) {
		t.Fatalf("a failed clone wrote a checkout: %v", err)
	}
}

func TestADoneCloneIsNeverMadeAgain(t *testing.T) {
	h, p, run := newCloneHandler(t, cloned)
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatal(err)
	}
	waitClone(t, h, CloneDone)
	// The user removes the checkout; the next start leaves it gone.
	if err := os.RemoveAll(p.ProjectDir("b")); err != nil {
		t.Fatal(err)
	}
	run.Reset()
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatal(err)
	}
	if _, ok := run.Ran("git clone"); ok {
		t.Fatalf("a done clone ran again")
	}
}

func TestCloneRetriesAtTheNextStartAfterAFailure(t *testing.T) {
	h, _, run := newCloneHandler(t, failing("fatal: write error: No space left on device\n"))
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatal(err)
	}
	waitClone(t, h, CloneFailed)
	run.set(cloned)
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatal(err)
	}
	if st := waitClone(t, h, CloneDone); st.Checkout != "b" {
		t.Fatalf("clone.json = %+v", st)
	}
}

func TestCloneKeepsOutOfAFolderInUse(t *testing.T) {
	h, p, _ := newCloneHandler(t, cloned)
	if err := os.MkdirAll(p.ProjectDir("b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.ProjectDir("b"), "notes.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.Setup(context.Background(), cloneReq(t, "github.com/a/b", "a/b")); err != nil {
		t.Fatal(err)
	}
	st := waitClone(t, h, CloneDone)
	if st.Checkout != "todo-app" {
		t.Fatalf("clone.json = %+v, want the slug's folder", st)
	}
	if b, err := os.ReadFile(filepath.Join(p.ProjectDir("b"), "notes.txt")); err != nil || string(b) != "mine\n" {
		t.Fatalf("the user's folder changed: %q %v", b, err)
	}
}

func TestNoCloneWithoutAValidRepository(t *testing.T) {
	for _, clone := range []string{"", "../etc", "a/b/c", "a/..", "-x/y z"} {
		h, _, run := newCloneHandler(t, cloned)
		if err := h.Setup(context.Background(), cloneReq(t, "", clone)); err != nil {
			t.Fatalf("%q: %v", clone, err)
		}
		if _, ok := run.Ran("git clone"); ok {
			t.Fatalf("%q was cloned", clone)
		}
		if _, ok := h.CloneStatusNow(); ok {
			t.Fatalf("%q wrote clone.json", clone)
		}
	}
}

func TestCloneCode(t *testing.T) {
	for stderr, want := range map[string]string{
		"fatal: could not read Username for 'https://github.com': terminal prompts disabled":        CloneCodeAuth,
		"remote: Repository not found.\nfatal: repository 'https://github.com/a/b.git/' not found":  CloneCodeNotFound,
		"fatal: unable to access 'https://github.com/a/b.git/': Could not resolve host: github.com": CloneCodeNetwork,
		"error: RPC failed; curl 18 transfer closed\nfatal: early EOF":                              CloneCodeNetwork,
		"fatal: write error: No space left on device":                                               CloneCodeDiskFull,
		"fatal: something else": CloneCodeFailed,
	} {
		if got := cloneCode(stderr); got != want {
			t.Errorf("cloneCode(%q) = %s, want %s", stderr, got, want)
		}
	}
}

func slicesContain(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
