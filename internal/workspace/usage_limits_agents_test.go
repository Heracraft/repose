package workspace

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestEachAgentsLimitEndsTheTurnAsOne(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agent   AgentKind
		fixture string
		window  string
		resets  string
		says    string // the provider's sentence, once
	}{
		{"codex", AgentCodex, "codex-limit.jsonl", "five_hour", "2026-12-22T05:48:58Z", "hit your usage limit"},
		{"opencode", AgentOpenCode, "opencode-limit.jsonl", "other", "", "exceeded your current quota"},
		{"pi", AgentPi, "pi-limit.jsonl", "other", "", "exceeded your current quota"},
		{"gemini", AgentGemini, "gemini-limit.jsonl", "other", "", "exhausted your capacity"},
		{"gemini for the day", AgentGemini, "gemini-limit-daily.jsonl", "model", "", "daily quota"},
		{"agy, sent as a reply", AgentAgy, "agy-limit.jsonl", "other", "2026-12-22T08:00:00Z", "exhausted your capacity"},
		{"agy, after a step", AgentAgy, "agy-limit-midturn.jsonl", "other", "2026-12-22T08:00:00Z", "exhausted your capacity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := startReplay(t, tc.agent, replayPlan{Turn: []string{tc.fixture}})
			turn := rp.idle().Turns[0]
			want := UsageLimit{Agent: tc.agent, Window: tc.window, ResetsAt: tc.resets}
			if turn.Limit != nil && tc.resets == "" && tc.fixture == "gemini-limit.jsonl" {
				// gemini says how long, and the fixture says three hours.
				if wait := time.Until(parseRFC3339(turn.Limit.ResetsAt)); wait < 2*time.Hour || wait > 4*time.Hour {
					t.Fatalf("resets_at %q", turn.Limit.ResetsAt)
				}
				want.ResetsAt = turn.Limit.ResetsAt
			}
			if turn.ErrorCode != turnErrorCodeUsageLimit || turn.Limit == nil || *turn.Limit != want {
				t.Fatalf("error_code=%q limit=%+v, want %+v", turn.ErrorCode, turn.Limit, want)
			}
			if strings.Count(turn.AssistantMD, tc.says) != 1 || strings.ContainsAny(turn.AssistantMD, "{[") {
				t.Fatalf("turn text = %q", turn.AssistantMD)
			}
		})
	}
}

func TestNotEveryRefusalIsALimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agent   AgentKind
		fixture string
	}{
		{"codex gives up on a busy server", AgentCodex, "codex-busy.jsonl"},
		{"pi gives up on a busy server", AgentPi, "pi-busy.jsonl"},
		{"agy's reply quotes its own error", AgentAgy, "agy-quotes-limit.jsonl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := startReplay(t, tc.agent, replayPlan{Turn: []string{tc.fixture}})
			turn := rp.idle().Turns[0]
			if turn.ErrorCode != "" || turn.Limit != nil {
				t.Fatalf("error_code=%q limit=%+v", turn.ErrorCode, turn.Limit)
			}
			if tc.agent == AgentAgy && !strings.Contains(turn.AssistantMD, agyExecutorError) {
				t.Fatalf("the reply lost its text: %q", turn.AssistantMD)
			}
		})
	}
}

func TestWaitingForABusyServerShows(t *testing.T) {
	for agent, fixture := range map[AgentKind]string{
		AgentCodex:    "codex-busy-wait.jsonl",
		AgentOpenCode: "opencode-busy-wait.jsonl",
		AgentPi:       "pi-busy-wait.jsonl",
	} {
		t.Run(string(agent), func(t *testing.T) {
			rp := beginReplay(t, agent, replayPlan{Turn: []string{fixture}})
			rp.waitFor("the busy server line", func(td ThreadDetail) bool { return td.StatusLine == "Waiting for a busy server" })
			if _, err := rp.runner.CancelTurn(context.Background(), rp.machine, rp.thread); err != nil {
				t.Fatal(err)
			}
			rp.idle()
		})
	}
}

func TestCodexUsageKeepsWhatAnUpdateLeavesOut(t *testing.T) {
	var l codexRateLimits
	l.merge([]byte(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":82,"windowDurationMins":300,"resetsAt":1797918538},"secondary":{"usedPercent":91,"windowDurationMins":10080,"resetsAt":1798314938}}}`))
	l.merge([]byte(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":85,"windowDurationMins":300,"resetsAt":1797918538},"secondary":null}}`))
	got := l.windows()
	if len(got) != 2 || got[0].Window != "weekly" || got[0].UsedPercent != 91 || got[1].Window != "five_hour" || got[1].UsedPercent != 85 {
		t.Fatalf("usage = %+v", got)
	}
	if limit := l.limit(); limit.Window != "other" || limit.ResetsAt != "" {
		t.Fatalf("no window is full, yet the limit is %+v", limit)
	}
}

func TestCodexUsageReachesTheThread(t *testing.T) {
	rp := startReplay(t, AgentCodex, replayPlan{Turn: []string{"codex-limit.jsonl"}})
	if u := rp.idle().Usage; len(u) != 2 || u[0].Window != "five_hour" || u[0].UsedPercent != 100 || u[1].Window != "weekly" {
		t.Fatalf("usage = %+v", u)
	}
}

func TestQueueWaitsAfterACompactionHitALimit(t *testing.T) {
	for agent, fixture := range map[AgentKind]string{
		AgentCodex:    "codex-manual-limit.jsonl",
		AgentOpenCode: "opencode-meta-manual-limit.jsonl",
		AgentPi:       "pi-manual-limit.jsonl",
		AgentAgy:      "agy-manual-limit.jsonl",
	} {
		t.Run(string(agent), func(t *testing.T) {
			rp := startReplay(t, agent, replayPlan{Compact: []string{fixture}, Turn: []string{string(agent) + "-turn.jsonl"}})
			rp.compact("")
			if _, err := rp.runner.SendMessage(context.Background(), rp.machine, rp.thread, SendMessageRequest{Text: "next", Mode: "queue"}); err != nil {
				t.Fatal(err)
			}
			td := rp.idle()
			if len(td.Queue) != 1 || len(td.Turns) != 2 {
				t.Fatalf("queue=%d turns=%d", len(td.Queue), len(td.Turns))
			}
			if c := lastTurnCompaction(t, td); c.State != CompactionFailed || strings.ContainsAny(c.Error, "{[") {
				t.Fatalf("compaction = %+v", c)
			}
		})
	}
}

func TestResumedCodexExecDoesNotCountItsOutputAgain(t *testing.T) {
	rp := startReplay(t, AgentCodex, replayPlan{Turn: []string{"exec"}})
	for i, want := range []int64{200, 200} {
		if i > 0 {
			rp.send("again")
		}
		if got := rp.idle().OutputTokens; got != want {
			t.Fatalf("after run %d output_tokens = %d, want %d", i+1, got, want)
		}
	}
}

// agy counts its model families apart, so a full Gemini window says nothing
// about its Claude models.
func TestAgyUsageIsPerModelFamily(t *testing.T) {
	raw, err := os.ReadFile("testdata/compaction/agy-usage.json")
	if err != nil {
		t.Fatal(err)
	}
	got := parseAgyUsage(raw)
	gemini, others := got["agy/gemini"].windows, got["agy/claude_gpt"].windows
	if len(got) != 2 || len(gemini) != 2 || len(others) != 2 {
		t.Fatalf("%+v", got)
	}
	if gemini[0].Window != "five_hour" || gemini[0].UsedPercent != 100 || gemini[0].ResetsAt == "" ||
		gemini[1].Window != "weekly" || gemini[1].UsedPercent != 75 {
		t.Fatalf("gemini %+v", gemini)
	}
	if others[0].UsedPercent != 0 || others[0].ResetsAt != "" {
		t.Fatalf("others %+v", others)
	}

	hold := &UsageHold{UsageLimit: UsageLimit{Agent: AgentAgy, Window: "other"}, OnModel: "gemini-4-neon-high"}
	if !hold.stops(AgentAgy, "gemini-4-carbon-low") || hold.stops(AgentAgy, "claude-opus-5-5-high") {
		t.Fatal("a Gemini limit must hold agy's Gemini models and no others")
	}
	if windowHasRoom(gemini, hold) || !windowHasRoom(others, hold) {
		t.Fatal("a read lifts the hold only when no window of the family is full")
	}
	if parseAgyUsage([]byte(`{"status":"ERROR"}`)) != nil {
		t.Fatal("an answer it does not know counts as none")
	}
}
