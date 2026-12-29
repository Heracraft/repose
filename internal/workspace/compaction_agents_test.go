package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These run the real runner against testdata/compaction/replay_agent.py, which
// plays back what each CLI sent (codex 0.172.0, agy 1.5.20, opencode 2.4.2,
// pi 1.7.0).

type replayPlan struct {
	Compact []string `json:"compact,omitempty"`
	Turn    []string `json:"turn,omitempty"`
}

type replay struct {
	t       *testing.T
	runner  *ThreadRunner
	machine string
	thread  string
	log     string
}

func startReplay(t *testing.T, agent AgentKind, plan replayPlan) *replay {
	t.Helper()
	rp := beginReplay(t, agent, plan)
	rp.idle()
	return rp
}

// beginReplay returns while the first turn runs.
func beginReplay(t *testing.T, agent AgentKind, plan replayPlan) *replay {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	dir := t.TempDir()
	proto := map[AgentKind]string{AgentCodex: "codex", AgentPi: "pi"}[agent]
	if proto == "" {
		proto = "acp"
	}
	script, err := filepath.Abs("testdata/compaction/replay_agent.py")
	if err != nil {
		t.Fatal(err)
	}
	rawPlan, _ := json.Marshal(plan)
	planPath, logPath := filepath.Join(dir, "plan.json"), filepath.Join(dir, "requests.jsonl")
	shim := fmt.Sprintf("#!/bin/sh\nexec python3 '%s' %s '%s' '%s' \"$@\"\n", script, proto, planPath, logPath)
	for name, body := range map[string][]byte{planPath: rawPlan, filepath.Join(dir, string(agent)): []byte(shim)} {
		if err := os.WriteFile(name, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	broker := NewEventBroker()
	t.Cleanup(broker.Close)
	home := t.TempDir()
	fleet := NewFleetManager(home, t.TempDir(), false, broker)
	runner := NewThreadRunner(fleet, NewGovernanceManager(fleet.LocalSlug(), false, broker), NewTranscriptScanner(home), broker, false)
	runner.titleExecFn = noTitle
	t.Cleanup(runner.Close)

	rp := &replay{t: t, runner: runner, machine: fleet.LocalSlug(), log: logPath}
	td, err := runner.CreateThread(context.Background(), rp.machine, CreateThreadRequest{Agent: agent, AccessMode: AccessFull, Prompt: "one"})
	if err != nil {
		t.Fatal(err)
	}
	rp.thread = td.ID
	return rp
}

func (rp *replay) waitFor(what string, ok func(ThreadDetail) bool) ThreadDetail {
	rp.t.Helper()
	var td ThreadDetail
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var err error
		if td, err = rp.runner.GetThread(context.Background(), rp.machine, rp.thread); err == nil && ok(td) {
			return td
		}
	}
	rp.t.Fatalf("timed out waiting for %s: %+v", what, td)
	return td
}

func (rp *replay) idle() ThreadDetail {
	rp.t.Helper()
	return rp.waitFor("an idle thread", func(td ThreadDetail) bool { return td.Status != "working" })
}

func (rp *replay) compact(focus string) {
	rp.t.Helper()
	if _, err := rp.runner.CompactThread(context.Background(), rp.machine, rp.thread, focus); err != nil {
		rp.t.Fatal(err)
	}
}

func (rp *replay) send(text string) ThreadDetail {
	rp.t.Helper()
	if _, err := rp.runner.SendMessage(context.Background(), rp.machine, rp.thread, SendMessageRequest{Text: text, Mode: "send"}); err != nil {
		rp.t.Fatal(err)
	}
	return rp.idle()
}

// requests returns the raw requests the agent got, one a line.
func (rp *replay) requests() string {
	rp.t.Helper()
	raw, err := os.ReadFile(rp.log)
	if err != nil {
		rp.t.Fatal(err)
	}
	return string(raw)
}

func compactionsOf(turn Turn) []Compaction {
	var out []Compaction
	for _, st := range turn.Steps {
		if st.Compaction != nil {
			out = append(out, *st.Compaction)
		}
	}
	return out
}

func lastTurnCompaction(t *testing.T, td ThreadDetail) Compaction {
	t.Helper()
	turn := td.Turns[len(td.Turns)-1]
	found := compactionsOf(turn)
	if len(found) != 1 {
		t.Fatalf("want one compaction in the last turn, got %d: %+v", len(found), turn)
	}
	return found[0]
}

func TestManualCompactionIsTheAgentsOwn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agent   AgentKind
		plan    replayPlan
		request string // what the agent must have been asked
		before  int64  // context size after the first turn
		window  int64
		summary bool
	}{
		{"codex", AgentCodex, replayPlan{[]string{"codex-manual.jsonl"}, []string{"codex-turn.jsonl"}}, `"thread/compact/start"`, 12100, 258400, false},
		{"agy", AgentAgy, replayPlan{[]string{"agy-manual.jsonl"}, []string{"agy-turn.jsonl"}}, `"text": "/compact"`, 20061, 1048576, true},
		{"opencode", AgentOpenCode, replayPlan{[]string{"opencode-manual.jsonl"}, []string{"opencode-turn.jsonl"}}, `"text": "/compact"`, 19761, 1048576, true},
		{"opencode without summaries", AgentOpenCode, replayPlan{[]string{"opencode-meta-manual.jsonl"}, []string{"opencode-turn.jsonl"}}, `"text": "/compact"`, 19761, 1048576, false},
		{"pi", AgentPi, replayPlan{[]string{"pi-manual.jsonl"}, []string{"pi-turn.jsonl"}}, `"customInstructions": "boxes"`, 4282, 1000000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := startReplay(t, tc.agent, tc.plan)
			first := rp.idle()
			if first.ContextTokens != tc.before || first.ContextWindow != tc.window || !first.CanCompact {
				t.Fatalf("meter before: tokens=%d window=%d can_compact=%v", first.ContextTokens, first.ContextWindow, first.CanCompact)
			}

			rp.compact("boxes")
			td := rp.idle()
			c := lastTurnCompaction(t, td)
			if c.State != CompactionDone || c.Trigger != "manual" || c.BeforeTokens != tc.before {
				t.Fatalf("compaction = %+v", c)
			}
			if (c.Summary != "") != tc.summary || strings.Contains(c.Summary, "Conversation Logs") || strings.Contains(c.Summary, "<read-files>") {
				t.Fatalf("summary = %q", c.Summary)
			}
			// Each of these agents sends a figure here, and none is the size of
			// the context.
			if td.ContextTokens != 0 || c.AfterTokens != 0 {
				t.Fatalf("size after should be unknown: thread=%d step=%d", td.ContextTokens, c.AfterTokens)
			}
			if !strings.Contains(rp.requests(), tc.request) {
				t.Fatalf("agent was never asked %s:\n%s", tc.request, rp.requests())
			}

			next := rp.send("go on")
			if next.ContextTokens != tc.before {
				t.Fatalf("meter after the next turn = %d, want %d", next.ContextTokens, tc.before)
			}
			if got := strings.Count(rp.requests(), `"thread/start"`) + strings.Count(rp.requests(), `"session/new"`); got > 1 {
				t.Fatalf("the thread moved to a fresh session (%d started)", got)
			}
		})
	}
}

func TestFailedManualCompactionSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent AgentKind
		plan  replayPlan
		says  string // the agent's own reason, which the person needs
	}{
		{"codex sends no item/completed", AgentCodex, replayPlan{[]string{"codex-manual-failed.jsonl"}, []string{"codex-turn.jsonl"}}, "sign in again"},
		{"codex passes the response body on", AgentCodex, replayPlan{[]string{"codex-manual-refused.jsonl"}, []string{"codex-turn.jsonl"}}, "lab refused the summary"},
		{"opencode ends the turn cleanly", AgentOpenCode, replayPlan{[]string{"opencode-meta-manual-failed.jsonl"}, []string{"opencode-turn.jsonl"}}, "lab refused the summary"},
		{"opencode has too little", AgentOpenCode, replayPlan{[]string{"opencode-too-small.jsonl"}, []string{"opencode-turn.jsonl"}}, ""},
		{"agy replies with the error", AgentAgy, replayPlan{[]string{"agy-manual-failed.jsonl"}, []string{"agy-turn.jsonl"}}, "exhausted your capacity"},
		{"agy answers the command", AgentAgy, replayPlan{[]string{"agy-turn.jsonl"}, []string{"agy-turn.jsonl"}}, ""},
		{"pi has too little", AgentPi, replayPlan{[]string{"pi-too-small.jsonl"}, []string{"pi-turn.jsonl"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := startReplay(t, tc.agent, tc.plan)
			before := rp.idle().ContextTokens
			rp.compact("")
			td := rp.idle()
			c := lastTurnCompaction(t, td)
			if c.State != CompactionFailed || c.Error == "" || !strings.Contains(c.Error, tc.says) {
				t.Fatalf("compaction = %+v", c)
			}
			if strings.ContainsAny(c.Error, "\n[{") {
				t.Fatalf("error is not one plain sentence: %q", c.Error)
			}
			if td.ContextTokens != before {
				t.Fatalf("the context did not change, but the meter went from %d to %d", before, td.ContextTokens)
			}
			if md := td.Turns[len(td.Turns)-1].AssistantMD; md != "" {
				t.Fatalf("a compaction has no reply, got %q", md)
			}
		})
	}
}

func TestStopEndsAManualCompaction(t *testing.T) {
	for _, tc := range []struct {
		agent  AgentKind
		plan   replayPlan
		start  string
		cancel string
	}{
		{AgentCodex, replayPlan{[]string{"codex-manual-stopped.jsonl"}, []string{"codex-turn.jsonl"}}, `"thread/compact/start"`, `"turn/interrupt"`},
		{AgentOpenCode, replayPlan{[]string{"opencode-manual-stopped.jsonl"}, []string{"opencode-turn.jsonl"}}, `"/compact"`, `"session/cancel"`},
		{AgentPi, replayPlan{[]string{"pi-manual-stopped.jsonl"}, []string{"pi-turn.jsonl"}}, `"type": "compact"`, `"abort"`},
	} {
		t.Run(string(tc.agent), func(t *testing.T) {
			rp := startReplay(t, tc.agent, tc.plan)
			rp.compact("")
			for deadline := time.Now().Add(10 * time.Second); !strings.Contains(rp.requests(), tc.start); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the agent was never asked to compact")
				}
			}
			if _, err := rp.runner.CancelTurn(context.Background(), rp.machine, rp.thread); err != nil {
				t.Fatal(err)
			}
			if c := lastTurnCompaction(t, rp.idle()); c.State != CompactionStopped {
				t.Fatalf("compaction = %+v", c)
			}
			// The next message must find the agent free again.
			td := rp.send("go on")
			if td.ContextTokens == 0 || len(compactionsOf(td.Turns[len(td.Turns)-1])) != 0 {
				t.Fatalf("turn after the stop: %+v", td.Turns[len(td.Turns)-1])
			}
			if !strings.Contains(rp.requests(), tc.cancel) {
				t.Fatalf("the agent never got %s", tc.cancel)
			}
		})
	}
}

// Stop can land between codex taking thread/compact/start and answering it.
// The compaction runs by then, and codex refuses a message while it does.
func TestStopBeforeCodexAnswersStillEndsTheCompaction(t *testing.T) {
	t.Setenv("REPLAY_COMPACT_ANSWER_DELAY", "0.3")
	rp := startReplay(t, AgentCodex, replayPlan{[]string{"codex-manual-stopped.jsonl"}, []string{"codex-turn.jsonl"}})
	rp.compact("")
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(rp.requests(), `"thread/compact/start"`); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("codex was never asked to compact")
		}
	}
	if _, err := rp.runner.CancelTurn(context.Background(), rp.machine, rp.thread); err != nil {
		t.Fatal(err)
	}
	if td := rp.send("go on"); td.Status != "idle" || !strings.Contains(rp.requests(), `"turn/interrupt"`) {
		t.Fatalf("after the stop: %+v", td.ThreadSummary)
	}
}

// Codex lives on after a turn, so no exiting process tells the peers.
func TestPeersHearThatACompactionWasStopped(t *testing.T) {
	rp := startReplay(t, AgentCodex, replayPlan{[]string{"codex-manual-stopped.jsonl"}, []string{"codex-turn.jsonl"}})
	b := newRelayBridge(&Server{runner: rp.runner}, "")
	rp.runner.SetRelayBridge(b)
	rp.compact("")
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(rp.requests(), `"thread/compact/start"`); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("codex was never asked to compact")
		}
	}
	select {
	case <-b.syncCh: // the start
	default:
	}
	if _, err := rp.runner.CancelTurn(context.Background(), rp.machine, rp.thread); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.syncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("the stop was not sent on")
	}
}

func TestAutomaticCompactionIsAStepInTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agent   AgentKind
		fixture string
		state   CompactionState
		tokens  int64 // thread's context size when the turn ends, 0 unknown
	}{
		{"codex", AgentCodex, "codex-auto.jsonl", CompactionDone, 12100},
		{"agy", AgentAgy, "agy-auto.jsonl", CompactionDone, 20061},
		{"opencode", AgentOpenCode, "opencode-meta-auto.jsonl", CompactionDone, 23906},
		{"opencode fails", AgentOpenCode, "opencode-meta-auto-failed.jsonl", CompactionFailed, 0},
		{"pi, to retry a prompt that did not fit", AgentPi, "pi-overflow.jsonl", CompactionDone, 6239},
		{"pi, after its reply", AgentPi, "pi-auto.jsonl", CompactionDone, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := startReplay(t, tc.agent, replayPlan{Turn: []string{tc.fixture}})
			td := rp.idle()
			c := lastTurnCompaction(t, td)
			if c.State != tc.state || c.Trigger != "auto" || c.AfterTokens != tc.tokens {
				t.Fatalf("compaction = %+v", c)
			}
			if td.ContextTokens != tc.tokens {
				t.Fatalf("context_tokens = %d, want %d", td.ContextTokens, tc.tokens)
			}
			if md := td.Turns[0].AssistantMD; tc.state == CompactionDone && strings.Contains(md, "Error") {
				t.Fatalf("the turn worked, but reads %q", md)
			}
			if md := td.Turns[0].AssistantMD; tc.state == CompactionFailed && md != "" {
				t.Fatalf("the step has the error already, and the turn repeats it: %q", md)
			}
			if blocks := td.Turns[0].Blocks; len(blocks) == 0 {
				t.Fatal("the step has no place in the turn")
			}
		})
	}
}

func TestCodexFullContextReadsAsFull(t *testing.T) {
	rp := startReplay(t, AgentCodex, replayPlan{Turn: []string{"codex-overflow.jsonl"}})
	if td := rp.idle(); td.ContextWindow != 258400 || td.ContextTokens != td.ContextWindow {
		t.Fatalf("tokens=%d window=%d", td.ContextTokens, td.ContextWindow)
	}
}

func TestPrintModeUsageThatIsNotTheContext(t *testing.T) {
	r := newTestACPTestRunner(t)
	codex := `{"type":"turn.completed","usage":{"input_tokens":64000,"cached_input_tokens":58000,"output_tokens":300}}`
	if res := r.consumeCodexStreamJSON(strings.NewReader(codex), "m", "t", "u", "", ""); res.ContextTokens != 0 {
		t.Fatalf("codex exec's running total became the context size: %d", res.ContextTokens)
	}
	agy := `{"event":"step_update","step_update":{"step_index":4,"state":"DONE","step_type":"checkpoint","duration_seconds":8.02,"usage":{"input_tokens":21396,"output_tokens":965,"cache_read_tokens":39691}}}`
	if res := r.consumeAgyStreamJSON(strings.NewReader(agy), "m", "t", "u", "", ""); res.ContextTokens != 0 {
		t.Fatalf("agy's summary request became the context size: %d", res.ContextTokens)
	}
	gemini := `{"type":"result","status":"success","stats":{"input_tokens":12000,"cached":10000,"output_tokens":40}}`
	if res := r.consumeGeminiStreamJSON(strings.NewReader(gemini), "m", "t", "u", "", ""); res.ContextTokens != 12000 {
		t.Fatalf("gemini's cached tokens were counted twice: %d", res.ContextTokens)
	}
}
