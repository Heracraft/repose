package main

import (
	"os"
	"path/filepath"
	"testing"
)

// cr-say second pass P3-f: the key file is in the session's own
// CLAUDE_CONFIG_DIR, read from its environ; without one, ~/.claude.
func TestSessionsDirIsTheSessions(t *testing.T) {
	proc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proc, "501"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := "PATH=/usr/bin\x00CLAUDE_CONFIG_DIR=/home/dev/.claude-work\x00HOME=/home/dev\x00"
	if err := os.WriteFile(filepath.Join(proc, "501", "environ"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sessionsDir(proc, 501); got != "/home/dev/.claude-work/sessions" {
		t.Fatalf("with its own config dir: %q", got)
	}
	t.Setenv("HOME", "/home/dev")
	if got := sessionsDir(proc, 502); got != "/home/dev/.claude/sessions" {
		t.Fatalf("with none: %q", got)
	}
}
