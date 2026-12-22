package workspace

import (
	"strings"
	"testing"
)

// The streams are recordings of the real CLI against a server that answered
// 429 (testdata/compaction/limit-*.jsonl, busy-retry.jsonl).

func TestUsageLimitEndsTheTurnWithItsWindowAndReset(t *testing.T) {
	for _, kind := range []string{"limit-first-request", "limit-midturn"} {
		t.Run(kind, func(t *testing.T) {
			g := newCompactionRig(t, kind, "ok", "ok")
			g.send("send", "second")
			g.idle()
			turn := g.last()
			if turn.ErrorCode != turnErrorCodeUsageLimit || turn.Limit == nil {
				t.Fatalf("error code %q, limit %+v", turn.ErrorCode, turn.Limit)
			}
			if turn.Limit.Agent != AgentClaude || turn.Limit.Window == "other" || turn.Limit.ResetsAt == "" {
				t.Fatalf("limit %+v", turn.Limit)
			}
			if n := strings.Count(turn.AssistantMD, "hit your"); n != 1 {
				t.Fatalf("the agent's sentence appears %d times: %q", n, turn.AssistantMD)
			}
			if kind == "limit-midturn" && len(turn.Steps) != 1 {
				t.Fatalf("finished work is gone: %+v", turn.Steps)
			}
			if _, err := g.r.RerunTurn(t.Context(), g.m, g.id, 1, RerunTurnRequest{Text: "second"}); err != nil {
				t.Fatal(err)
			}
			g.idle()
			if c := g.c.call(2); c.Resume != "sid-0" {
				t.Fatalf("running again lost the session: %+v", c)
			}
			if again := g.last(); again.ErrorCode != "" || again.Limit != nil {
				t.Fatalf("the limit outlived the rerun: %+v", again.Limit)
			}
		})
	}
}

func TestABusyServerIsNotAUsageLimit(t *testing.T) {
	g := newCompactionRig(t, "busy-retry")
	g.send("send", "second")
	g.idle()
	if turn := g.last(); turn.ErrorCode != "" || turn.Limit != nil || turn.AssistantMD != "ok then" {
		t.Fatalf("%+v", turn)
	}
}

func TestUsageComesFromTheAgentFullestFirst(t *testing.T) {
	g := newCompactionRig(t, "limit-warning")
	g.send("send", "second")
	g.idle()
	u := g.get().Usage
	if len(u) < 2 || u[0].Window != "five_hour" || u[0].UsedPercent != 91 || u[0].ResetsAt == "" {
		t.Fatalf("usage %+v", u)
	}
}

// A warm process can say how full the account is while no turn runs.
func TestUsageSaidBetweenTurnsIsKept(t *testing.T) {
	g := newCompactionRig(t)
	p := &claudeStreamProc{machine: g.m, threadID: g.id, runner: g.r, state: newClaudeProcState()}
	p.handleIdleLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.42}}}}`))
	if u := g.get().Usage; len(u) != 1 || u[0].Window != "five_hour" || u[0].UsedPercent != 42 {
		t.Fatalf("usage %+v", u)
	}
	if p.state.rateLimit.RateLimitType != "five_hour" {
		t.Fatal("the next turn would not know the window")
	}
}
