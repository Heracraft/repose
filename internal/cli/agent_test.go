//go:build !desktopd

package cli

import (
	"context"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// --agent and config.toml's default_agent accept exactly the six agents
// every guest ships (features/run-and-attach.md); anything else is refused
// before a tmux window is opened for it.
func TestIsAgent(t *testing.T) {
	for _, a := range []string{"claude", "opencode", "codex", "gemini", "pi"} {
		if !isAgent(a) {
			t.Errorf("isAgent(%q) = false", a)
		}
	}
	for _, a := range []string{"", "Claude", "bash", "claude-2", "aider"} {
		if isAgent(a) {
			t.Errorf("isAgent(%q) = true", a)
		}
	}
}

// `repose run --agent aider -p "..."` is a usage error (exit 2) naming the
// five, before anything reaches the api or the guest.
func TestRunRejectsUnknownAgent(t *testing.T) {
	root := newRootCmd("test")
	root.SetArgs([]string{"run", "--agent", "aider", "-p", "fix the tests"})
	root.SetOut(&strings.Builder{})
	root.SetErr(&strings.Builder{})
	err := root.ExecuteContext(context.Background())
	ue, ok := err.(cobraUsageError)
	if !ok {
		t.Fatalf("err = %T %v, want a usage error (exit 2)", err, err)
	}
	for _, w := range []string{"claude, opencode, codex, gemini, agy, pi", `"aider"`} {
		if !strings.Contains(ue.Error(), w) {
			t.Errorf("message lacks %q: %s", w, ue.Error())
		}
	}
}

// config.toml's default_agent becomes a new project's agent_default; one
// that is not an agent is not sent and the api's default stands.
func TestCreateSendsDefaultAgent(t *testing.T) {
	for _, tc := range []struct{ cfg, want string }{
		{"codex", "codex"},
		{"claude", "claude"},
		{"aider", "claude"},
		{"", "claude"},
	} {
		fake := fakeapi.New(fakeapi.Options{})
		e := newLifecycleEnv(t, fake)
		e.Cfg.DefaultAgent = tc.cfg
		p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, newProgress(&discardWriter{}, false))
		fake.Close()
		if err != nil {
			t.Fatalf("default_agent %q: %v", tc.cfg, err)
		}
		if p.AgentDefault != tc.want {
			t.Errorf("default_agent %q: project agent_default = %q, want %q", tc.cfg, p.AgentDefault, tc.want)
		}
	}
}

// TestAgentFlagOneWording: run and triggers add refuse an --agent that is
// not an agent in the same words (review pass 1, rv-cli P3-9).
func TestAgentFlagOneWording(t *testing.T) {
	aider := "aider"
	err := TriggersAddCmd(context.Background(), &Env{}, "", "nightly", TriggerAddOptions{Every: "daily 03:00", Agent: &aider})
	if err == nil || err.Error() != agentFlagError("aider") {
		t.Fatalf("triggers add: %v, want %q", err, agentFlagError("aider"))
	}
	if got := agentFlagError("aider"); got != `--agent must be one of claude, opencode, codex, gemini, agy, pi, got "aider"` {
		t.Fatalf("wording %q", got)
	}
}

// TestCreateWithDefaultAgentAgyOnNixOS: config.toml's default_agent agy
// where new machines run NixOS makes the machine with the api's default
// and says so in one line; --agent agy is refused in the api's words
// (review pass 1, rv-cli P3-1).
func TestCreateWithDefaultAgentAgyOnNixOS(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e := newLifecycleEnv(t, fake)
	errOut := &discardWriter{}
	e.ErrOut = errOut
	e.Cfg.DefaultAgent = "agy"
	p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, newProgress(&discardWriter{}, false))
	if err != nil || p.AgentDefault != "claude" {
		t.Fatalf("default_agent agy: %v %+v", err, p)
	}
	if !strings.Contains(errOut.buf.String(), `default_agent = "agy" in config.toml is not used here`) {
		t.Fatalf("no line said why: %q", errOut.buf.String())
	}
	_, err = createProjectForRun(context.Background(), e, "", RunOptions{Name: "other-app", Agent: "agy", SetAgent: true}, newProgress(&discardWriter{}, false))
	if err == nil || !strings.Contains(err.Error(), "new machines here run the older NixOS base") {
		t.Fatalf("--agent agy: %v", err)
	}
}
