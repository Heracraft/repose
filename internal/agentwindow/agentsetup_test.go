package agentwindow_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runAgentSetup runs the Ubuntu base's repose-agent-setup for claude with
// a throwaway HOME, the image's own platform settings, and nothing on
// PATH but the system's (jq included), and returns ~/.claude.json.
func runAgentSetup(t *testing.T, home, userjson string, args ...string) map[string]any {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not on PATH")
	}
	root := filepath.Join("..", "..", "images", "guest", "rootfs")
	src, err := os.ReadFile(filepath.Join(root, "usr", "local", "bin", "repose-agent-setup"))
	if err != nil {
		t.Fatal(err)
	}
	platform, _ := filepath.Abs(filepath.Join(root, "etc", "repose", "claude-settings.json"))
	script := strings.Replace(string(src), "platform_claude=/etc/repose/claude-settings.json", "platform_claude="+platform, 1)
	path := filepath.Join(t.TempDir(), "repose-agent-setup")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if userjson != "" {
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(userjson), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	jq, _ := exec.LookPath("jq")
	if len(args) == 0 {
		args = []string{"claude"}
	}
	git, _ := exec.LookPath("git")
	bin := filepath.Join(t.TempDir(), "bin")
	_ = os.MkdirAll(bin, 0o755)
	if co := os.Getenv("TEST_CHECKOUT"); co != "" {
		_ = os.WriteFile(filepath.Join(bin, "repose-checkout"), []byte("#!/bin/sh\necho "+co+"\n"), 0o755)
	}
	cmd := exec.Command("bash", append([]string{path}, args...)...)
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + filepath.Dir(jq) + ":" + filepath.Dir(git) + ":/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("repose-agent-setup: %v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return map[string]any{"raw": string(b)}
	}
	return m
}

func trusted(m map[string]any, dir string) (any, bool) {
	p, _ := m["projects"].(map[string]any)
	e, _ := p[dir].(map[string]any)
	v, ok := e["hasTrustDialogAccepted"]
	return v, ok
}

// ENG-303, I-1782: the machine trusts the user's home for Claude Code
// once, so its folder trust dialog does not show in a folder under it
// (Claude Code's trust is inherited by subfolders and git worktrees). It
// only adds: a user's own answer for the home, false included, and every
// other entry stay, and a file that is not JSON is left alone.
func TestAgentSetupTrustsTheHomeOnce(t *testing.T) {
	home := t.TempDir()
	real, _ := filepath.EvalSymlinks(home)
	if v, ok := trusted(runAgentSetup(t, home, ""), real); !ok || v != true {
		t.Fatalf("a fresh home: hasTrustDialogAccepted = %v (%v), want true", v, ok)
	}

	home2 := t.TempDir()
	real2, _ := filepath.EvalSymlinks(home2)
	m := runAgentSetup(t, home2, `{"numStartups":3,"projects":{"`+real2+`":{"hasTrustDialogAccepted":false,"allowedTools":["x"]},"/srv/other":{"hasTrustDialogAccepted":true}}}`)
	if v, _ := trusted(m, real2); v != false {
		t.Fatalf("the user's own false became %v", v)
	}
	if v, _ := trusted(m, "/srv/other"); v != true || m["numStartups"] != float64(3) {
		t.Fatalf("other entries changed: %v", m)
	}

	home3 := t.TempDir()
	if m := runAgentSetup(t, home3, "{not json"); m["raw"] != "{not json" {
		t.Fatalf("a file that is not JSON was rewritten: %v", m)
	}
}

// Review pass 1, rv-guest P2-3: Claude Code 2.1.330 walks up for trust
// only as far as a git root (measured: a trusted home, a repository under
// it, the dialog), so the checkout repose makes is trusted at its root:
// by setup when repose-checkout names it, and by `claude-trust DIR`,
// which repose-tmux-session runs once the checkout exists.
func TestAgentSetupTrustsTheCheckoutAtItsGitRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	home := t.TempDir()
	real, _ := filepath.EvalSymlinks(home)
	repo := filepath.Join(real, "todo-app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	_ = os.MkdirAll(filepath.Join(repo, "web"), 0o755)
	m := runAgentSetup(t, home, "", "claude-trust", filepath.Join(repo, "web"))
	if v, ok := trusted(m, repo); !ok || v != true {
		t.Fatalf("claude-trust of a folder in the checkout: %v", m)
	}

	home2 := t.TempDir()
	real2, _ := filepath.EvalSymlinks(home2)
	repo2 := filepath.Join(real2, "todo-app")
	if out, err := exec.Command("git", "init", "-q", repo2).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Setenv("TEST_CHECKOUT", repo2)
	m = runAgentSetup(t, home2, "")
	if v, ok := trusted(m, repo2); !ok || v != true {
		t.Fatalf("setup with a checkout: %v", m)
	}
	if v, ok := trusted(m, real2); !ok || v != true {
		t.Fatalf("setup no longer trusts the home: %v", m)
	}
}
