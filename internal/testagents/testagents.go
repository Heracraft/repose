// Package testagents keeps tests away from the agent CLIs of the machine they
// run on, and from their logins and models (DECISIONS I-2673).
//
// The Workspace daemon asks each installed agent for its models when it
// starts. On a machine with the six CLIs, `go test ./internal/workspace` ran
// them about 850 times, 65 OpenCode processes at once, with the developer's
// own logins in reach.
package testagents

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Names are the agents' programs.
var Names = []string{"claude", "codex", "opencode", "gemini", "pi", "agy"}

// Run is a TestMain for a package whose tests can start an agent.
func Run(m *testing.M) int {
	undo, err := Shadow()
	if err != nil {
		fmt.Fprintln(os.Stderr, "testagents:", err)
		return 1
	}
	defer undo()
	return m.Run()
}

// Shadow puts a stand-in that fails before each agent on the PATH, gives the
// process an empty home, and takes the agents' keys and addresses out of its
// environment. A test that puts its own fake first on the PATH still gets it.
// REPOSE_LIVE_AGENTS=1 and GOALS_REAL_OUT leave everything as it is, for the
// tests that are about the real ones.
func Shadow() (undo func(), err error) {
	if os.Getenv("REPOSE_LIVE_AGENTS") == "1" || os.Getenv("GOALS_REAL_OUT") != "" {
		return func() {}, nil
	}
	dir, err := os.MkdirTemp("", "testagents-")
	if err != nil {
		return nil, err
	}
	undo = func() { _ = os.RemoveAll(dir) }
	bin, home := filepath.Join(dir, "bin"), filepath.Join(dir, "home")
	for _, d := range []string{bin, home} {
		if err := os.Mkdir(d, 0o700); err != nil {
			undo()
			return nil, err
		}
	}
	for _, name := range Names {
		script := "#!/bin/sh\necho '" + name + ": stand-in of the tests' >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			undo()
			return nil, err
		}
	}
	// A test that builds a program keeps the caches of the real home.
	if real := os.Getenv("HOME"); real != "" {
		for name, value := range map[string]string{"GOENV": filepath.Join(real, ".config", "go", "env"), "GOPATH": filepath.Join(real, "go"), "GOCACHE": filepath.Join(real, ".cache", "go-build")} {
			if os.Getenv(name) == "" {
				_ = os.Setenv(name, value)
			}
		}
	}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if agentSetting(name) {
			_ = os.Unsetenv(name)
		}
	}
	for name, value := range map[string]string{
		"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME": home, "XDG_CONFIG_HOME": "", "XDG_DATA_HOME": "", "XDG_STATE_HOME": "", "XDG_CACHE_HOME": "",
		// A closed port, should a real one start after all.
		"ANTHROPIC_BASE_URL": closed, "OPENAI_BASE_URL": closed, "GOOGLE_GEMINI_BASE_URL": closed,
	} {
		if value == "" {
			_ = os.Unsetenv(name)
			continue
		}
		_ = os.Setenv(name, value)
	}
	return undo, nil
}

const closed = "http://127.0.0.1:9"

func agentSetting(name string) bool {
	for _, prefix := range []string{"ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_", "GEMINI_", "GOOGLE_", "OPENCODE_", "OPENROUTER_", "PI_", "AGY_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return strings.HasSuffix(name, "_API_KEY")
}
