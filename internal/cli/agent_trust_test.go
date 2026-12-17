//go:build !desktopd

package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/agentprompt"
)

// runScript runs a trust script with HOME set to home and CODEX_HOME
// unset, the way startAgentWindow's ssh runs it in the guest.
func runScript(t *testing.T, home, script string) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not on PATH")
	}
	cmd := exec.Command("bash", "-c", script+"echo started")
	env := []string{"HOME=" + home}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "CODEX_HOME=") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "started" {
		t.Fatalf("trust script: %v, output %q (want only the command after it)", err, out)
	}
}

func trustHome(t *testing.T) (home, resolved string) {
	t.Helper()
	home = t.TempDir()
	real := filepath.Join(home, "proj")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	resolved, _ = filepath.EvalSymlinks(real)
	return home, resolved
}

// TestCodexTrustScript (I-544): the folder a codex window starts in gets a
// trusted [projects."<dir>"] table in ~/.codex/config.toml, appended
// after what is there, once.
func TestCodexTrustScript(t *testing.T) {
	home, resolved := trustHome(t)
	cfg := filepath.Join(home, ".codex", "config.toml")
	table := `[projects."` + resolved + `"]` + "\ntrust_level = \"trusted\"\n"

	t.Run("no file yet", func(t *testing.T) {
		runScript(t, home, codexTrustScript("~/proj"))
		b, err := os.ReadFile(cfg)
		if err != nil || strings.TrimLeft(string(b), "\n") != table {
			t.Fatalf("config.toml = %q, %v; want %q", b, err, table)
		}
		if info, _ := os.Stat(cfg); info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v, want 0600", info.Mode().Perm())
		}
	})

	t.Run("appends after the user's keys, without a final newline too", func(t *testing.T) {
		user := "notify = [\"repose-hook\"]\nmodel = \"o4\"\n\n[tui]\ntheme = \"dark\""
		if err := os.WriteFile(cfg, []byte(user), 0o600); err != nil {
			t.Fatal(err)
		}
		runScript(t, home, codexTrustScript(`"$HOME"/link`))
		b, _ := os.ReadFile(cfg)
		if !strings.HasPrefix(string(b), user+"\n") || !strings.HasSuffix(string(b), "\n"+table) {
			t.Fatalf("config.toml = %q", b)
		}
		if strings.Contains(string(b), filepath.Join(home, "link")) {
			t.Fatal("the symlink's own path was trusted")
		}
	})

	t.Run("a table for the folder is left as it is", func(t *testing.T) {
		for _, user := range []string{
			table,
			"[projects.'" + resolved + "']\ntrust_level = \"untrusted\"\n",
			"[projects.\"" + resolved + "\"]\ntrust_level = \"untrusted\"\n",
		} {
			if err := os.WriteFile(cfg, []byte(user), 0o600); err != nil {
				t.Fatal(err)
			}
			runScript(t, home, codexTrustScript("~/proj"))
			if b, _ := os.ReadFile(cfg); string(b) != user {
				t.Fatalf("%q changed to %q", user, b)
			}
		}
	})

	t.Run("a symlinked config.toml is left alone", func(t *testing.T) {
		target := filepath.Join(home, "dotfiles-config.toml")
		if err := os.WriteFile(target, []byte("model = \"o4\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(cfg); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, cfg); err != nil {
			t.Fatal(err)
		}
		runScript(t, home, codexTrustScript("~/proj"))
		if fi, err := os.Lstat(cfg); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("the link was replaced: %v", err)
		}
		if b, _ := os.ReadFile(target); string(b) != "model = \"o4\"\n" {
			t.Fatalf("link target changed to %q", b)
		}
	})

	t.Run("a path TOML would need escapes for is not written", func(t *testing.T) {
		if err := os.Remove(cfg); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(home, `we"ird`), 0o755); err != nil {
			t.Fatal(err)
		}
		runScript(t, home, codexTrustScript(`~/'we"ird'`))
		runScript(t, home, codexTrustScript("~/gone"))
		if _, err := os.Stat(cfg); !os.IsNotExist(err) {
			t.Fatalf("config.toml written: %v", err)
		}
	})

	entries, _ := os.ReadDir(filepath.Join(home, ".codex"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "config.toml.") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

// TestAgentWindowCommandTrustsPerAgent: each agent's trust write rides in
// front of its own new-window, in the folder the window gets, and no
// agent writes another's file.
func TestAgentWindowCommandTrustsPerAgent(t *testing.T) {
	files := map[string]string{"claude": ".claude.json", "codex": "config.toml"}
	for _, a := range []string{"claude", "gemini", "codex", "opencode", "pi", "cat"} {
		c := agentWindowCommand("proj", "", a, "~/proj-worktree-1", a, "", "", mcpApprovals{})
		if !strings.HasSuffix(c, "tmux new-window -t proj -n "+a+" -c ~/proj-worktree-1 -d '"+a+"'") {
			t.Fatalf("%s: %s", a, c)
		}
		for agent, f := range files {
			if got, want := strings.Contains(c, f), agent == a; got != want {
				t.Fatalf("%s: mentions %s = %v, want %v: %s", a, f, got, want, c)
			}
		}
		if _, ok := files[a]; ok && !strings.Contains(c, "cd ~/proj-worktree-1 ") {
			t.Fatalf("%s trusts another folder: %s", a, c)
		}
		c = agentWindowCommand("proj", "", a, "", a, "", "", mcpApprovals{})
		if _, ok := files[a]; ok && (!strings.Contains(c, `cd "$repose_co" `) || strings.Index(c, "repose_co=") > strings.Index(c, files[a])) {
			t.Fatalf("%s in the guest's checkout: %s", a, c)
		}
	}
}

// TestAgentDialogErrorNamesTheAgent: the message names the agent that
// showed the dialog, not always Claude Code.
func TestAgentDialogErrorNamesTheAgent(t *testing.T) {
	for bin, want := range map[string]string{"claude": "Claude Code is", "gemini": "Gemini CLI is", "codex": "Codex is", "cat": "cat is"} {
		var err error = &agentDialogError{agent: bin}
		var d *agentDialogError
		if !errors.As(err, &d) || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %q, want prefix %q", bin, err.Error(), want)
		}
	}
	for _, c := range []string{
		"│ Do you trust the files in this folder?",
		"  Trust this folder? Codex can read, edit, and run files here",
	} {
		if !paneShowsDialog(c) {
			t.Errorf("paneShowsDialog(%q) = false", c)
		}
	}
}

// TestPaneRuns: Gemini CLI's pane shows node, the others their binary.
func TestPaneRuns(t *testing.T) {
	for _, c := range []struct {
		binary, current string
		want            bool
	}{
		{"gemini", "node", true},
		{"gemini", "gemini", true},
		{"gemini", "bash", false},
		{"claude", "node", false},
		{"claude", "claude", true},
		{"codex", "codex", true},
	} {
		if got := paneRuns(c.binary, c.current); got != c.want {
			t.Errorf("paneRuns(%q, %q) = %v", c.binary, c.current, got)
		}
	}
}

// TestHerdrStartScriptTrustsPerAgent: herdr's start script writes the
// same per-agent folder trust as the tmux window, in the tab's folder,
// before the tab opens.
func TestHerdrStartScriptTrustsPerAgent(t *testing.T) {
	files := map[string]string{"claude": ".claude.json", "codex": "config.toml"}
	for _, a := range []string{"claude", "gemini", "codex", "opencode", "pi"} {
		c := herdrStartScript(agentStart{Slug: "proj", Agent: a, Name: a, Dir: "~/proj-worktree-1", Prompt: "p"}, "")
		for agent, f := range files {
			if got, want := strings.Contains(c, f), agent == a; got != want {
				t.Fatalf("%s: mentions %s = %v, want %v: %s", a, f, got, want, c)
			}
		}
		if f, ok := files[a]; ok && (!strings.Contains(c, `cd "$repose_d" `) || strings.Index(c, f) > strings.Index(c, "herdr tab create")) {
			t.Fatalf("%s: trust not written in the tab's folder before the tab: %s", a, c)
		}
	}
}

// TestAgentWindowCommandLooksForAgyFirst: agy's window ssh trusts the
// folder, then refuses with typeExitNoAgent on a machine without agy,
// before tmux opens anything; the message says so plainly (I-1762).
func TestAgentWindowCommandLooksForAgyFirst(t *testing.T) {
	c := agentWindowCommand("proj", "", "agy", "~/proj", "agy", "", "", mcpApprovals{})
	guard := "command -v agy >/dev/null 2>&1 || exit 6\n"
	if !strings.Contains(c, guard) || strings.Index(c, guard) > strings.Index(c, "tmux new-window") || !strings.Contains(c, "trustedWorkspaces") {
		t.Fatalf("agy: %s", c)
	}
	if c := agentWindowCommand("proj", "", "gemini", "~/proj", "gemini", "", "", mcpApprovals{}); strings.Contains(c, "command -v") {
		t.Fatalf("gemini is on every base: %s", c)
	}
	// One sentence for the base the machine runs, ended once by the
	// caller (review pass 1).
	if got := (&agentMissingError{agent: "agy"}).Error(); got != "Antigravity CLI is not on this machine yet; it comes with the machine's next base update" {
		t.Fatalf("message %q", got)
	}
	if got := agentNotOnBase("agy", &Project{Slug: "todo-app", GuestRuntime: "nix"}); got != "Antigravity CLI is only on the Ubuntu base, and todo-app runs the older NixOS base." {
		t.Fatalf("NixOS %q", got)
	}
	if got := agentNotOnBase("agy", &Project{Slug: "todo-app", GuestRuntime: "erofs"}); got != "" {
		t.Fatalf("Ubuntu %q", got)
	}
	if got := agentNotOnBase("gemini", &Project{Slug: "todo-app", GuestRuntime: "nix"}); got != "" {
		t.Fatalf("gemini %q", got)
	}
}

// TestFirstRunScriptStopsAtASetupScreen runs firstRunScript against a
// tmux stand-in showing each captured screen (review pass 2): agy's
// sign-in, colour scheme and terms and Gemini CLI's authentication choice
// end it with ExitSetupScreen at once; a ready prompt ends it with 0.
func TestFirstRunScriptStopsAtASetupScreen(t *testing.T) {
	for _, c := range []struct {
		screen string
		exit   int
	}{
		{"../agentwindow/testdata/agy-screens/sign-in.txt", agentprompt.ExitSetupScreen},
		{"../agentwindow/testdata/agy-screens/colour-scheme.txt", agentprompt.ExitSetupScreen},
		{"../agentwindow/testdata/agy-screens/consent.txt", agentprompt.ExitSetupScreen},
		{"../agentprompt/testdata/gemini-0.70-auth.txt", agentprompt.ExitSetupScreen},
		{"../agentprompt/testdata/codex-0.171-signin.txt", agentprompt.ExitSetupScreen},
		{"testdata/gemini-0.70-ready.txt", 0},
	} {
		bin := t.TempDir()
		screen, err := filepath.Abs(c.screen)
		if err != nil {
			t.Fatal(err)
		}
		stub := "#!/bin/sh\ncase \"$1\" in capture-pane) cat " + screen + " ;; esac\n"
		if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", "-c", firstRunScript("todo-app", "agy"))
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		start := time.Now()
		err = cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != c.exit || time.Since(start) > 3*time.Second {
			t.Errorf("%s: exit %d after %s, want %d at once", c.screen, code, time.Since(start), c.exit)
		}
	}
	if got := (&agentFirstRunError{agent: "agy", slug: "todo-app", window: "agy"}).Error(); got != "Antigravity CLI on todo-app stopped at a screen of its first start (sign-in or terms), so your prompt has not run. Finish it with `repose attach todo-app -w agy`." {
		t.Errorf("message %q", got)
	}
}

// `run -d --agent codex -p` with no Codex login looks at the window and
// finds the sign-in, where it said Ready (ENG-413, DECISIONS I-2018). A
// Codex with a login is not looked at, so it pays no wait; agy and
// Gemini are always looked at, Claude Code never (its login is a file
// `run` reads first).
func TestCodexWithNoLoginIsLookedAt(t *testing.T) {
	yes, no := func() bool { return true }, func() bool { return false }
	for _, c := range []struct {
		agent string
		login func() bool
		want  bool
	}{
		{"codex", no, true},
		{"codex", yes, false},
		{"agy", yes, true},
		{"gemini", yes, true},
		{"claude", no, false},
		{"opencode", no, false},
	} {
		if got := wantsFirstRunCheck(c.agent, c.login); got != c.want {
			t.Errorf("%s (login %v): %v, want %v", c.agent, c.login(), got, c.want)
		}
	}
}
