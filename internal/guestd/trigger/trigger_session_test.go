package trigger_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/guestd/trigger"
	"github.com/heracraft/repose/internal/triggerrun"
)

// ENG-386: a window tmux would not open is error, not no_agent, while
// the agent is installed; no_agent is for a login shell that finds no
// binary. The window's command opens the session by its exact name
// first, so a renamed machine with no session yet still runs.
func TestAWindowTmuxRefusedIsNoAgentOnlyWhenTheAgentIsMissing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		missing bool
		want    string
	}{
		{"installed", false, triggerrun.ReasonError},
		{"missing", true, triggerrun.ReasonNoAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("triage"))
			h.writePrompt(".repose/triggers/triage.md", "inspect the alert")
			h.runner.Match["tmux new-window"] = sysdep.RunResult{ExitCode: 1}
			if tc.missing {
				h.runner.Match["command -v -- 'claude' >/dev/null"] = sysdep.RunResult{ExitCode: 1}
			}
			var mu sync.Mutex
			var window string
			h.runner.Hook = func(s sysdep.RunSpec) {
				if len(s.Argv) > 2 && strings.Contains(s.Argv[2], "tmux new-window") {
					mu.Lock()
					window = s.Argv[2]
					mu.Unlock()
				}
			}
			res, err := h.r.Start(context.Background(), trigger.Request{Trigger: "triage", RunID: "r1", Source: triggerrun.SourceRoute})
			if err != nil {
				t.Fatal(err)
			}
			if res.State != triggerrun.StateFailed || res.Reason != tc.want {
				t.Errorf("got %+v, want failed/%s", res, tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, w := range []string{"tmux has-session -t '=todo-app'", "tmux new-session -d -s 'todo-app' -n shell", "tmux new-window -t '=todo-app:'"} {
				if !strings.Contains(window, w) {
					t.Errorf("window command lacks %q", w)
				}
			}
		})
	}
}
