package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeGetsThePersonsAllowsBackAsQuestions(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	work := filepath.Join(repo, "pkg")
	if got := claudeAskSettings(home, work); strings.Contains(got, `"ask"`) || !strings.Contains(got, `"useAutoModeDuringPlan":false`) {
		t.Fatalf("nothing is allowed, and claude is told %s", got)
	}
	writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"permissions":{"allow":["Bash(git push:*)","Read(//etc/**)","Read"],"deny":["Bash(rm:*)"]},"sandbox":{"enabled":true}}`)
	writeTestFile(t, filepath.Join(repo, ".claude", "settings.local.json"), `{"permissions":{"allow":["mcp__lab","Edit"],"Allow":[]}}`)
	writeTestFile(t, filepath.Join(home, ".claude.json"), `{"projects":{"`+repo+`":{"allowedTools":["WebFetch"]},"/elsewhere":{"allowedTools":["Write"]}}}`)
	const want = `{"permissions":{"ask":["Bash(git push:*)","Edit","WebFetch","mcp__lab"],"disableAutoMode":"disable"},"sandbox":{"autoAllowBashIfSandboxed":false},"useAutoModeDuringPlan":false}`
	if got := claudeAskSettings(home, work); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestGeminiGetsThePersonsAllowsBackAsQuestions(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if args, err := geminiAskPolicy(home, []string{repo}).write(); err != nil || args != nil {
		t.Fatalf("nothing is allowed: %v %v", args, err)
	}
	writeTestFile(t, filepath.Join(home, ".gemini", "settings.json"), `{"tools":{"allowed":["run_shell_command(git status)","read_file"]},"mcpServers":{"lab":{"command":"x","trust":true},"plain":{"command":"y"}}}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "policies", "mine.toml"), "[[rule]]\ntoolName = \"web_fetch\"\ndecision = \"allow\"\npriority = 900\nmodes = [\"default\"]\n[[rule]]\ncommandPrefix = \"rm\"\ntoolName = \"run_shell_command\"\ndecision = \"deny\"\npriority = 5\n")
	writeTestFile(t, filepath.Join(repo, ".gemini", "settings.json"), "// mine\n{\"tools\":{/* \\\" */\"allowed\":[\"write_file\"/*, \"x\"*/],\"hint\":\"a // b\"}}")
	args, err := geminiAskPolicy(home, []string{repo}).write()
	if err != nil || len(args) != 2 {
		t.Fatalf("%v %v", args, err)
	}
	var policy geminiPolicy
	if _, err := toml.DecodeFile(args[1], &policy); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range policy.Rules {
		line, _ := json.Marshal([]any{r["mcpName"], r["toolName"], r["commandPrefix"], r["modes"], r["decision"], r["priority"]})
		got = append(got, string(line))
	}
	slices.Sort(got)
	want := []string{
		`["lab","*",null,["default","autoEdit","plan"],"deny",998]`,
		`[null,"run_shell_command","git status",["autoEdit"],"ask_user",500]`,
		`[null,"run_shell_command","git status",["default"],"ask_user",500]`,
		`[null,"run_shell_command","git status",["plan"],"deny",500]`,
		`[null,"run_shell_command","rm",null,"deny",999]`,
		`[null,"web_fetch",null,["default"],"ask_user",500]`,
		`[null,"write_file",null,["autoEdit"],"ask_user",500]`,
		`[null,"write_file",null,["default"],"ask_user",500]`,
		`[null,"write_file",null,["plan"],"deny",500]`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestGeminiAsksForEverythingBesideSettingsWeCannotRead(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, ".gemini", "settings.json"), `{"tools":`)
	policy := geminiAskPolicy(home, nil)
	if len(policy.Rules) != 3*len(geminiAskAll) {
		t.Errorf("%d rules, want one per tool and mode: %v", len(policy.Rules), policy.Rules)
	}
}
