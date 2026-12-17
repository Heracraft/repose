//go:build !desktopd

package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
	"github.com/heracraft/repose/internal/testguest"
)

// The probe finds a window's `-worktree-N` folder, its branch, tip and
// changes, and the other windows in it; the remove script removes it
// from its checkout; a window that is not there exits typeExitNoWindow
// (I-639). Run against a private tmux server and real git.
func TestStopWindowScripts(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	base := t.TempDir()
	base, _ = filepath.EvalSymlinks(base)
	sock := tmuxTmpdir(t)
	env := append(os.Environ(), "TMUX=", "TMUX_PANE=", "TMUX_TMPDIR="+sock, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
	sh := func(script string) (string, int) {
		t.Helper()
		c := exec.Command("bash", "-c", script)
		c.Dir, c.Env = base, env
		out, err := c.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	app := filepath.Join(base, "app")
	wt := filepath.Join(base, "app-worktree-1")
	if out, code := sh("git init -q -b main app && git -C app commit -q --allow-empty -m one && git -C app worktree add -q -b worktree-1 " + wt + " && git -C " + wt + " commit -q --allow-empty -m agent"); code != 0 {
		t.Fatal(out)
	}
	if out, code := sh("tmux new-session -d -s app -n shell -c " + app + " && tmux new-window -d -t =app: -n claude-2 -c " + wt + " && tmux new-window -d -t =app: -n codex -c " + app); code != 0 {
		t.Fatal(out)
	}
	defer sh("tmux kill-server")

	out, code := sh(stopWindowProbeScript("app", "claude-2"))
	w := parseStopWindowProbe(out)
	if code != 0 || w == nil || w.Dir != wt || w.Branch != "worktree-1" || w.Dirty != 0 || len(w.Others) != 0 || len(w.Tip) != 40 {
		t.Fatalf("probe: %d %q -> %+v", code, out, w)
	}
	// The main checkout is no worktree, and the probe says which test it
	// gave up on: every one of those paths exits 0 having printed
	// nothing, so without a reason a reader cannot tell "not a worktree"
	// from a probe that read the wrong folder (I-1060).
	out, _ = sh(stopWindowProbeScript("app", "codex"))
	if parseStopWindowProbe(out) != nil {
		t.Fatalf("the checkout is no worktree: %q", out)
	}
	if !strings.Contains(out, "#why main-checkout ") {
		t.Fatalf("the probe gave up without saying which test failed: %q", out)
	}
	if _, code := sh(stopWindowProbeScript("app", "claude-9")); code != typeExitNoWindow {
		t.Fatalf("missing window exit %d", code)
	}
	// Why the probe reads the pane with list-panes and not with
	// display-message (I-1060). For a window that is not there,
	// display-message prints the *active* pane's path and exits 0, so the
	// probe would read a folder belonging to some other window and hand
	// it to `git worktree remove`; list-panes fails. If a tmux release
	// ever makes display-message fail too this test says so, and the
	// extra work in the probe can go.
	if out, code := sh("tmux display-message -p -t '=app:=claude-9' '#{pane_current_path}'"); code != 0 || strings.TrimSpace(out) == "" {
		t.Errorf("display-message on a missing window: %d %q, want 0 and the active pane's path", code, out)
	} else if strings.TrimSpace(out) != app {
		t.Errorf("display-message fell back to %q, want the active pane %q", strings.TrimSpace(out), app)
	}
	if _, code := sh("tmux list-panes -t '=app:=claude-9' -F '#{pane_current_path}'"); code == 0 {
		t.Error("list-panes on a missing window exited 0; the probe relies on it failing")
	}
	// Another window in the worktree, and an uncommitted file.
	sh("tmux new-window -d -t =app: -n claude-3 -c " + wt + " && echo x > " + wt + "/new.txt")
	out, _ = sh(stopWindowProbeScript("app", "claude-2"))
	if w := parseStopWindowProbe(out); w == nil || w.Dirty != 1 || strings.Join(w.Others, ",") != "claude-3" {
		t.Fatalf("probe with company: %q -> %+v", out, w)
	}
	if why := keptBecause(parseStopWindowProbe(out), true); why != "claude-3 is working in it" {
		t.Fatalf("kept because %q", why)
	}
	_ = os.Remove(filepath.Join(wt, "new.txt"))

	if _, code := sh(tmuxMux{}.CloseScript("app", "claude-2")); code != 0 {
		t.Fatal("close failed")
	}
	if _, code := sh(tmuxMux{}.CloseScript("app", "claude-2")); code != typeExitNoWindow {
		t.Fatalf("second close exit %d", code)
	}
	if out, code := sh(worktreeRemoveScript(wt)); code != 0 {
		t.Fatalf("remove: %s", out)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatal("worktree still there")
	}
	if out, _ := sh("git -C app branch --list worktree-1"); !strings.Contains(out, "worktree-1") {
		t.Fatal("the branch went with the worktree")
	}

	// run -w types into the window.
	if _, code := sh(tmuxMux{}.TypeScript("app", "codex", "echo typed-here")); code != 0 {
		t.Fatal("type failed")
	}
	if _, code := sh(tmuxMux{}.TypeScript("app", "nobody", "x")); code != typeExitNoWindow {
		t.Fatalf("type into a missing window exit %d", code)
	}
}

func TestKeptBecause(t *testing.T) {
	w := &windowWorktree{Branch: "worktree-2", Tip: "0123456789abcdef"}
	if got := keptBecause(w, false); got != "worktree-2 is not fetched to this laptop" {
		t.Fatal(got)
	}
	if got := keptBecause(w, true); got != "" {
		t.Fatal(got)
	}
	w.Dirty = 3
	if got := keptBecause(w, true); got != "3 files not committed" {
		t.Fatal(got)
	}
}

// tmuxTmpdir is a $TMUX_TMPDIR whose path is short whatever this test is
// called: t.TempDir() carries the test's name, and tmux's socket under it
// can overrun the 108-byte unix-socket limit (testguest.TmuxTmpdir has the
// full account). Removed when the test ends.
func tmuxTmpdir(t *testing.T) string {
	t.Helper()
	dir, err := testguest.TmuxTmpdir()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// ENG-429 (DECISIONS I-2026): `repose stop -w claude-2` read the agent's
// state from the api's sample, a minute old, and refused to close a
// window `repose ps` read idle. The state is the window's own now, read
// in the probe's ssh, as ps reads it.
func TestStopWindowReadsTheAgentStateNow(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	f := newRunFixture(t, fake)
	ctx := context.Background()
	t.Cleanup(func() { _, _ = runSSH(context.Background(), f.target, "tmux kill-server", nil) })
	if err := runRun(ctx, f.env, RunOptions{Name: testSlug, NoAttach: true}, false); err != nil {
		t.Fatal(err)
	}
	projects, err := f.env.Client.ListProjects(ctx)
	if err != nil || len(projects) != 1 {
		t.Fatalf("projects: %v %v", projects, err)
	}
	// The window's agent finished its turn: guestd set idle on it. The
	// api's sample still says working.
	if _, err := runSSH(ctx, f.target, "tmux new-window -d -t "+testSlug+" -n claude-2 'sleep 301' && tmux set-option -w -t "+testSlug+":claude-2 "+psStateOption+" idle", nil); err != nil {
		t.Fatal(err)
	}
	fake.SetAgents(projects[0].ID, []fakeapi.AgentSignal{{Agent: "claude", Window: "claude-2", State: "working"}})
	f.env.Out = &discardWriter{}
	if err := StopWindowCmd(ctx, f.env, StopWindowOptions{Project: testSlug, Window: "claude-2"}); err != nil {
		t.Fatalf("stop -w on an idle agent with no terminal: %v, want it closed", err)
	}
	if out, _ := runSSH(ctx, f.target, "tmux list-windows -t "+testSlug+" -F '#{window_name}'", nil); strings.Contains(string(out), "claude-2") {
		t.Fatalf("claude-2 still open: %q", out)
	}

	// A window whose agent works now is still asked about, whatever the
	// sample says.
	if _, err := runSSH(ctx, f.target, "tmux new-window -d -t "+testSlug+" -n claude-3 'sleep 301' && tmux set-option -w -t "+testSlug+":claude-3 "+psStateOption+" working", nil); err != nil {
		t.Fatal(err)
	}
	fake.SetAgents(projects[0].ID, []fakeapi.AgentSignal{{Agent: "claude", Window: "claude-3", State: "idle"}})
	err = StopWindowCmd(ctx, f.env, StopWindowOptions{Project: testSlug, Window: "claude-3"})
	if exitCode(err) != ExitUsage {
		t.Fatalf("stop -w on a working agent with no terminal: %v, want the usage refusal", err)
	}
}

// ENG-414 (DECISIONS I-2026): `repose status` read its agent rows from
// the api's sample, up to a minute old: an agent started since was
// missing, and one that went idle read working where `repose ps` read
// idle. It reads the machine's tmux windows and their states now.
func TestStatusReadsTheAgentsNow(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	f := newRunFixture(t, fake)
	ctx := context.Background()
	t.Cleanup(func() { _, _ = runSSH(context.Background(), f.target, "tmux kill-server", nil) })
	if err := runRun(ctx, f.env, RunOptions{Name: testSlug, NoAttach: true}, false); err != nil {
		t.Fatal(err)
	}
	projects, err := f.env.Client.ListProjects(ctx)
	if err != nil || len(projects) != 1 {
		t.Fatalf("projects: %v %v", projects, err)
	}
	// claude-2 went idle since the sample; codex started since it.
	if _, err := runSSH(ctx, f.target, "tmux new-window -d -t "+testSlug+" -n claude-2 'sleep 301' && tmux set-option -w -t "+testSlug+":claude-2 "+psStateOption+" idle && "+
		"tmux new-window -d -t "+testSlug+" -n codex 'sleep 302' && tmux set-option -w -t "+testSlug+":codex "+psStateOption+" working", nil); err != nil {
		t.Fatal(err)
	}
	fake.SetAgents(projects[0].ID, []fakeapi.AgentSignal{{Agent: "claude", Window: "claude-2", State: "working"}})
	out := &discardWriter{}
	f.env.Out, f.env.JSON = out, true
	if err := StatusCmd(ctx, f.env, testSlug); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Signals struct {
			Agents []AgentSignal `json:"agents"`
		} `json:"signals"`
	}
	if err := json.Unmarshal([]byte(out.buf.String()), &doc); err != nil {
		t.Fatalf("status --json: %v\n%s", err, out.buf.String())
	}
	got := map[string]string{}
	for _, a := range doc.Signals.Agents {
		got[a.Window] = a.State
	}
	if got["claude-2"] != "idle" || got["codex"] != "working" {
		t.Fatalf("status agents %v, want claude-2 idle and codex working", got)
	}
}
