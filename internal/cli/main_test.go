//go:build !desktopd

package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/heracraft/repose/internal/testagents"
)

// TestMain points HOME (and XDG_CONFIG_HOME) at a throwaway directory for
// the whole package, so no test can write the developer's real
// ~/.ssh/repose or ~/.config/repose. A restore test that renewed the
// certificate (I-188) overwrote the dev box's real certificate, config and
// known_hosts with the fake CA's before this existed. Tests that need
// their own home still call withHome.
// realHome is the developer's HOME, for the one test that runs `go build`
// (whose module and build caches live under it).
var realHome string

func TestMain(m *testing.M) {
	// The test binary doubles as a process the tests start: the stdio MCP
	// server and repose-mcp of the forward's tests (mcpforward_test.go).
	if h := os.Getenv(testHelperEnv); h != "" {
		os.Exit(runTestHelper(h, os.Args[1:]))
	}
	closeInheritedFDs()
	realHome = os.Getenv("HOME")
	showAgents, err := testagents.Shadow()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	home, err := os.MkdirTemp("", "repose-cli-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("XDG_CONFIG_HOME", home+"/.config")
	_ = os.Setenv("XDG_CACHE_HOME", home+"/.cache")
	// A test run inside a repose guest inherits REPOSE=1 and REPOSE_PROJECT
	// from the guest shell; unset both so tests default to a clean laptop
	// environment and guest-mode tests set them explicitly (DECISIONS I-2583).
	_ = os.Unsetenv(envInGuest)
	_ = os.Unsetenv(envProject)
	// git reads /etc/gitconfig under every HOME. On a repose machine with
	// the GitHub connector it rewrites git@github.com: to HTTPS, and six
	// sync tests then read a remote the test never wrote (2026-12-21).
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// A developer who moved their Claude config would otherwise have the
	// carry tests read it instead of the test home's ~/.claude.
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	// A test run from a herdr pane would pick herdr for new projects,
	// and the developer's own herdr must never see a test's reconcile
	// (I-510): tests that want a laptop herdr set lookHerdr themselves.
	_ = os.Unsetenv("HERDR_ENV")
	lookHerdr = func(string) (string, error) { return "", exec.ErrNotFound }
	// The test guest is a shell on this machine, so a carry's sudo is this
	// machine's: on a repose machine each run rewrote /etc/repose/env and
	// moved it to the test's zone (2026-12-21).
	if err := stubSudo(home); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	showAgents()
	removeFixtureDir()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// stubSudo puts a sudo first on PATH that takes the carry's write to
// /etc/repose/env and drops it, and refuses anything else as sudo -n does
// for a user with no right to it.
func stubSudo(home string) error {
	bin := filepath.Join(home, "stub-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	const script = `#!/bin/sh
case "$*" in
"-n sh -c cat > /etc/repose/env"*) cat >/dev/null ;;
*) echo "sudo: a password is required" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(script), 0o755); err != nil {
		return err
	}
	return os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
