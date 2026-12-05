package agentwindow_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ENG-350, I-1892: the agent wrappers run repose-agent-setup only when it
// is due, not at every start. These run the Ubuntu base's own files:
// install-agents.sh's wrap(), repose-agent-setup and agent-setup-due.sh,
// with /etc paths pointed into the repository and a throwaway HOME and
// runtime directory.

type dueGuest struct {
	t       *testing.T
	root    string // images/guest/rootfs
	home    string
	run     string // XDG_RUNTIME_DIR
	bin     string // PATH's first directory
	setup   string // repose-agent-setup, its paths rewritten
	due     string // agent-setup-due.sh
	extra   []string
	pathEnv string
}

func newDueGuest(t *testing.T) *dueGuest {
	t.Helper()
	for _, c := range []string{"jq", "git", "bash"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skipf("%s is not on PATH", c)
		}
	}
	g := &dueGuest{t: t, root: filepath.Join("..", "..", "images", "guest", "rootfs")}
	g.home, _ = filepath.EvalSymlinks(t.TempDir())
	g.run = t.TempDir()
	g.bin = t.TempDir()
	g.due, _ = filepath.Abs(filepath.Join(g.root, "etc", "repose", "agent-setup-due.sh"))
	platform, _ := filepath.Abs(filepath.Join(g.root, "etc", "repose", "claude-settings.json"))
	src := g.read(filepath.Join("usr", "local", "bin", "repose-agent-setup"))
	src = strings.Replace(src, "platform_claude=/etc/repose/claude-settings.json", "platform_claude="+platform, 1)
	src = strings.Replace(src, "\ndue=/etc/repose/agent-setup-due.sh\n", "\ndue="+g.due+"\n", 1)
	if !strings.Contains(src, "due="+g.due) {
		t.Fatal("repose-agent-setup no longer sets due=/etc/repose/agent-setup-due.sh")
	}
	g.setup = filepath.Join(t.TempDir(), "repose-agent-setup")
	g.write(g.setup, src, 0o755)
	// The base's repose-mcp and repose-checkout, as stubs that log.
	g.write(filepath.Join(g.bin, "repose-mcp"), "#!/bin/sh\necho \"mcp $*\" >> \"$HOME/.calls\"\n", 0o755)
	g.write(filepath.Join(g.bin, "repose-checkout"), "#!/bin/sh\necho \"$HOME\"\n", 0o755)
	jq, _ := exec.LookPath("jq")
	git, _ := exec.LookPath("git")
	bash, _ := exec.LookPath("bash")
	g.pathEnv = g.bin + ":" + filepath.Dir(jq) + ":" + filepath.Dir(git) + ":" + filepath.Dir(bash) + ":/usr/bin:/bin"
	return g
}

func (g *dueGuest) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(g.root, rel))
	if err != nil {
		g.t.Fatal(err)
	}
	return string(b)
}

func (g *dueGuest) write(path, body string, mode os.FileMode) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		g.t.Fatal(err)
	}
}

func (g *dueGuest) env() []string {
	return append([]string{"HOME=" + g.home, "XDG_RUNTIME_DIR=" + g.run, "PATH=" + g.pathEnv, "REPOSE_SECRETS_DIR=" + g.secrets()}, g.extra...)
}

func (g *dueGuest) secrets() string { return filepath.Join(g.run, "secrets") }

// runSetup runs repose-agent-setup AGENT and fails on a non-zero exit.
func (g *dueGuest) runSetup(agent string) {
	g.t.Helper()
	cmd := exec.Command("bash", g.setup, agent)
	cmd.Env = g.env()
	cmd.Dir = g.home
	if out, err := cmd.CombinedOutput(); err != nil {
		g.t.Fatalf("repose-agent-setup %s: %v\n%s", agent, err, out)
	}
}

// isDue is what the wrapper asks: _repose_setup_due AGENT.
func (g *dueGuest) isDue(agent string) bool {
	g.t.Helper()
	cmd := exec.Command("bash", "-c", `. "$1" && _repose_setup_due "$2"`, "due", g.due, agent)
	cmd.Env = g.env()
	err := cmd.Run()
	if err == nil {
		return true
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false
	}
	g.t.Fatalf("_repose_setup_due %s: %v", agent, err)
	return false
}

func TestAgentSetupIsDueOnlyAfterAnInputChanges(t *testing.T) {
	g := newDueGuest(t)
	if !g.isDue("claude") {
		t.Fatal("a boot with no setup run yet: not due")
	}
	g.runSetup("claude")
	if g.isDue("claude") {
		t.Fatal("right after setup: due")
	}
	settings := filepath.Join(g.home, ".claude", "settings.json")
	if _, err := os.Stat(filepath.Join(g.run, "repose-agent-setup", "claude", "done")); err != nil {
		t.Fatalf("no done record: %v", err)
	}

	steps := []struct {
		what   string
		change func()
		due    bool
	}{
		{"the remote-control switch written for the first time", func() {
			g.write(filepath.Join(g.home, ".repose", "remote-control"), "on\n", 0o644)
		}, true},
		// Each carry renames the switch in with the same word.
		{"the same switch written again", func() {
			p := filepath.Join(g.home, ".repose", "remote-control")
			g.write(p+".new", "on\n", 0o644)
			if err := os.Rename(p+".new", p); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the switch turned off", func() {
			g.write(filepath.Join(g.home, ".repose", "remote-control"), "off\n", 0o644)
		}, true},
		{"settings.json edited", func() {
			b, _ := os.ReadFile(settings)
			g.write(settings, strings.Replace(string(b), "{", `{"model":"opus",`, 1), 0o600)
		}, true},
		{"a project.json rewritten while no checkout is named", func() {
			g.write(filepath.Join(g.home, ".repose", "project.json"), `{"slug":"todo-app"}`, 0o644)
		}, true},
		{"a secret set", func() {
			g.write(filepath.Join(g.secrets(), "LINEAR_TOKEN"), "x", 0o400)
		}, true},
		// guestd renames every secret in again at each push.
		{"the same secrets written again", func() {
			p := filepath.Join(g.secrets(), "LINEAR_TOKEN")
			_ = os.Remove(p)
			g.write(p, "y", 0o400)
		}, false},
		{"a secret removed", func() {
			_ = os.Remove(filepath.Join(g.secrets(), "LINEAR_TOKEN"))
		}, true},
		{"the carry's laptop.json", func() {
			g.write(filepath.Join(g.home, ".repose", "mcp", "laptop.json"), `{"version":1}`, 0o600)
		}, true},
		{"laptop.json removed", func() {
			_ = os.Remove(filepath.Join(g.home, ".repose", "mcp", "laptop.json"))
		}, true},
		{"the checkout named", func() {
			_ = os.MkdirAll(filepath.Join(g.home, "todo-app"), 0o755)
			g.write(filepath.Join(g.home, ".repose", "checkout"), "todo-app\n", 0o644)
		}, true},
		{"the checkout's .mcp.json", func() {
			g.write(filepath.Join(g.home, "todo-app", ".mcp.json"), `{"mcpServers":{}}`, 0o644)
		}, true},
		// With a checkout named, project.json is guestd's, rewritten at
		// every start, and nothing setup reads.
		{"project.json rewritten with a checkout named", func() {
			g.write(filepath.Join(g.home, ".repose", "project.json"), `{"slug":"todo-app","x":1}`, 0o644)
		}, false},
		{"~/.claude.json gone", func() {
			_ = os.Remove(filepath.Join(g.home, ".claude.json"))
		}, true},
	}
	for _, s := range steps {
		s.change()
		if got := g.isDue("claude"); got != s.due {
			t.Fatalf("%s: due = %v, want %v", s.what, got, s.due)
		}
		g.runSetup("claude")
		if g.isDue("claude") {
			t.Fatalf("%s: still due after setup ran", s.what)
		}
	}

	// In a herdr pane the integration is checked once.
	g.extra = []string{"HERDR_ENV=1"}
	if !g.isDue("claude") {
		t.Fatal("a herdr pane before herdr's integration was checked: not due")
	}

	// Each agent keeps its own record.
	g.extra = nil
	if !g.isDue("codex") {
		t.Fatal("codex, never set up this boot: not due")
	}
}

// Setup's own writes leave it not due: the record follows each file it
// writes, links included.
func TestAgentSetupOwnWritesDoNotMakeItDue(t *testing.T) {
	g := newDueGuest(t)
	for _, agent := range []string{"claude", "agy", "pi", "antigravity"} {
		g.runSetup(agent)
		if g.isDue(agent) {
			t.Errorf("%s: due right after its own setup", agent)
		}
	}
}

// A settings.json renamed in while setup runs (the carry's merge) is never
// replaced by setup's older merge; setup leaves no done record, so the next
// start merges again.
func TestAgentSetupKeepsASettingsFileWrittenUnderIt(t *testing.T) {
	g := newDueGuest(t)
	settings := filepath.Join(g.home, ".claude", "settings.json")
	g.write(settings, `{"model":"sonnet"}`, 0o600)
	// A jq that, on setup's hook merge, renames the carry's file in first.
	realJQ, _ := exec.LookPath("jq")
	g.write(filepath.Join(g.bin, "jq"), `#!/bin/bash
case "$*" in
  *has_repose*)
    if [ ! -e "$HOME/.carried" ]; then
      printf '{"model":"opus"}' > "$HOME/.claude/settings.json.c" && mv -f "$HOME/.claude/settings.json.c" "$HOME/.claude/settings.json"
      : > "$HOME/.carried"
    fi ;;
esac
exec `+realJQ+` "$@"
`, 0o755)
	g.runSetup("claude")
	b, _ := os.ReadFile(settings)
	if !bytes.Equal(b, []byte(`{"model":"opus"}`)) {
		t.Fatalf("setup replaced the file written under it: %s", b)
	}
	if !g.isDue("claude") {
		t.Fatal("a run that met a concurrent write left setup not due")
	}
	g.runSetup("claude")
	b, _ = os.ReadFile(settings)
	if !strings.Contains(string(b), `"opus"`) || !strings.Contains(string(b), "repose-hook") {
		t.Fatalf("the next run did not merge into the carried file: %s", b)
	}
	if g.isDue("claude") {
		t.Fatal("due after a clean run")
	}
}

// The wrapper install-agents.sh writes runs setup when it is due and
// skips it otherwise, and still execs the agent with its arguments.
func TestAgentWrapperRunsSetupOnlyWhenDue(t *testing.T) {
	g := newDueGuest(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "images", "guest", "scripts", "install-agents.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "\nwrap() {")
	j := strings.Index(s[i:], "\n}\n")
	if i < 0 || j < 0 {
		t.Fatal("install-agents.sh has no wrap()")
	}
	dir := t.TempDir()
	devshell, _ := filepath.Abs(filepath.Join(g.root, "etc", "repose", "devshell.sh"))
	// A setup that logs, and an agent that prints its arguments.
	logSetup := filepath.Join(dir, "setup")
	g.write(logSetup, "#!/bin/bash\necho \"setup $1\" >> \"$HOME/.calls\"\nexec bash "+g.setup+" \"$@\"\n", 0o755)
	agent := filepath.Join(dir, "agent")
	g.write(agent, "#!/bin/sh\necho \"agent $*\"\n", 0o755)
	gen := exec.Command("bash", "-c", `bin=$1; `+s[i+1:i+j+3]+`
wrap claude "$2"`, "gen", dir, agent)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("wrap: %v %s", err, out)
	}
	w, _ := os.ReadFile(filepath.Join(dir, "claude"))
	wrapper := strings.NewReplacer(
		"/usr/local/bin/repose-agent-setup", logSetup,
		"/etc/repose/agent-setup-due.sh", g.due,
		"/etc/repose/devshell.sh", devshell,
	).Replace(string(w))
	g.write(filepath.Join(dir, "claude"), wrapper, 0o755)
	start := func() string {
		cmd := exec.Command(filepath.Join(dir, "claude"), "--version")
		cmd.Env = g.env()
		cmd.Dir = g.home
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("wrapper: %v", err)
		}
		return string(out)
	}
	calls := func() int {
		b, _ := os.ReadFile(filepath.Join(g.home, ".calls"))
		return strings.Count(string(b), "setup claude")
	}
	if out := start(); out != "agent --version\n" {
		t.Fatalf("the agent got %q", out)
	}
	if calls() != 1 {
		t.Fatalf("first start: setup ran %d times, want 1", calls())
	}
	start()
	start()
	if calls() != 1 {
		t.Fatalf("two more starts with nothing changed: setup ran %d times in all, want 1", calls())
	}
	g.write(filepath.Join(g.home, ".repose", "remote-control"), "on\n", 0o644)
	start()
	if calls() != 2 {
		t.Fatalf("a start after the switch changed: setup ran %d times in all, want 2", calls())
	}
}

// With no .envrc or .env from the working directory up and no Nix, the
// dev shell loader runs no program; with an .envrc it asks direnv as
// before.
func TestDevshellRunsNothingWithoutAnEnvrc(t *testing.T) {
	g := newDueGuest(t)
	b, err := os.ReadFile(filepath.Join(g.root, "etc", "repose", "devshell.sh"))
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "direnv")
	g.write(stub, "#!/bin/sh\necho \"direnv $*\" >> \"$HOME/.calls\"\n", 0o755)
	ds := filepath.Join(t.TempDir(), "devshell.sh")
	g.write(ds, strings.ReplaceAll(string(b), "/usr/bin/direnv", stub), 0o644)
	work := filepath.Join(g.home, "todo-app", "web")
	_ = os.MkdirAll(work, 0o755)
	load := func() {
		cmd := exec.Command("bash", "-c", `. "$1" && _repose_devshell claude`, "ds", ds)
		// PATH without nix, as on the Ubuntu base.
		cmd.Env = []string{"HOME=" + g.home, "PATH=/usr/bin:/bin"}
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("_repose_devshell: %v %s", err, out)
		}
	}
	load()
	if c, _ := os.ReadFile(filepath.Join(g.home, ".calls")); len(c) != 0 {
		t.Fatalf("no .envrc anywhere, yet: %s", c)
	}
	g.write(filepath.Join(g.home, "todo-app", ".envrc"), "export A=1\n", 0o644)
	load()
	if c, _ := os.ReadFile(filepath.Join(g.home, ".calls")); !strings.Contains(string(c), "direnv status") {
		t.Fatalf("an .envrc above the folder: direnv not asked (%q)", c)
	}
}
