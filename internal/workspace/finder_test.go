package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func (g *proseRig) find(req FindThreadsRequest) FindThreadsResponse {
	g.t.Helper()
	body, _ := json.Marshal(req)
	resp, err := http.Post(g.ts.URL+"/api/v1/machines/"+g.m+"/threads/find", "application/json", bytes.NewReader(body))
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out FindThreadsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		g.t.Fatalf("find: %d %v", resp.StatusCode, err)
	}
	return out
}

func findCandidate(id, title, opening, updated string) FindThreadCandidate {
	return FindThreadCandidate{Key: "m:" + id, ThreadDigest: ThreadDigest{Machine: "m", ID: id, Title: title, OpeningPrompt: opening, UpdatedAt: updated}}
}

func hitIDs(hits []FindThreadHit) []string {
	var ids []string
	for _, h := range hits {
		ids = append(ids, h.ID)
	}
	return ids
}

func TestParseFinderAnswerTakesOnlyRowNumbers(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []int
		ok   bool
	}{
		{"3\n1\n", []int{3, 1}, true},
		{" 2 \r\n2\n4", []int{2, 4}, true},
		{"1\n2\n3\n4", []int{1, 2, 3}, true},
		{"NONE", nil, true},
		{"0\n6\n-1\n+2\n99999999999999999999\nthr-abc\nrow 2\n2.", nil, false},
		{"", nil, false},
	} {
		got, ok := parseFinderAnswer(tc.raw, 5, 3)
		if ok != tc.ok || !slices.Equal(got, tc.want) {
			t.Errorf("%q: %v %v", tc.raw, got, ok)
		}
	}
}

func TestFinderPromptHoldsEveryCandidate(t *testing.T) {
	var req FindThreadsRequest
	req.Query = "the one with\nTOPSECRET"
	for i := range maxFindCandidates {
		c := findCandidate(fmt.Sprint(i), fmt.Sprintf("title %d", i), strings.Repeat("opening\n7\n", 40), "2026-12-20T10:00:00Z")
		c.LastPrompt = strings.Repeat("last ", 40)
		c.EditedFiles = []string{strings.Repeat("dir/", 60) + "main.go"}
		req.Candidates = append(req.Candidates, c)
	}
	p := buildFinderPrompt(NormalizeFindRequest(req), func(s string) string { return strings.ReplaceAll(s, "TOPSECRET", "[REDACTED]") }, time.Now())
	if len(p) > maxFinderPromptBytes+100 || strings.Contains(p, "TOPSECRET") {
		t.Fatalf("prompt of %d bytes", len(p))
	}
	if n := strings.Count(p, "\n"); n != maxFindCandidates+3 {
		t.Fatalf("%d lines: a candidate's text broke its row", n)
	}
	if !strings.Contains(p, "\n300. title 299 | open | 2026-12-20") {
		t.Fatal("the last row is missing")
	}
}

func TestPickFinderAgentAndModel(t *testing.T) {
	g := newProseRig(t, Config{})
	r := g.srv.runner
	installed := map[string]bool{"claude": true, "agy": true}
	r.finderWorkers.lookPath = func(bin string) (string, error) {
		if installed[bin] {
			return bin, nil
		}
		return "", errors.New("not found")
	}
	loggedOut := map[AgentKind]bool{}
	r.agentLoggedOut = func(a AgentKind) bool { return loggedOut[a] }
	pick := func() string {
		a, m, _ := r.pickFinderAgentAndModel(g.m, nil)
		return string(a) + " " + m
	}
	if got := pick(); !strings.HasPrefix(got, "claude ") || !strings.Contains(got, "haiku") {
		t.Fatalf("got %q, want Haiku first", got)
	}
	loggedOut[AgentClaude] = true
	if got := pick(); got != "agy gemini-helium-low" {
		t.Fatalf("logged out of Claude: got %q", got)
	}
	loggedOut[AgentClaude] = false
	r.mu.Lock()
	r.accounts[limitAccount(AgentClaude, "haiku")] = accountReport{windows: []UsageWindow{{Window: "five_hour", UsedPercent: 100, ResetsAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}}
	r.mu.Unlock()
	if got := pick(); got != "agy gemini-helium-low" {
		t.Fatalf("Claude at its limit: got %q", got)
	}
	installed["agy"] = false
	if got := pick(); got != " " {
		t.Fatalf("nothing left: got %q", got)
	}

	ids := func(ids ...string) (out []AgentModelOption) {
		for _, id := range ids {
			out = append(out, AgentModelOption{ID: id})
		}
		return out
	}
	for _, tc := range []struct {
		agent  AgentKind
		models []AgentModelOption
		want   string
	}{
		{AgentClaude, ids("claude-opus-5-5", "claude-haiku-4-5-20251001", "claude-haiku-5-5"), "claude-haiku-5-5"},
		{AgentClaude, nil, "haiku"},
		{AgentAgy, ids("gemini-4-hydrogen-low", "gemini-3-flash", "gemini-helium-high", "gemini-helium-low"), "gemini-helium-low"},
		{AgentAgy, ids("gemini-4-hydrogen-low", "gemini-3-flash"), "gemini-3-flash"},
		{AgentAgy, ids("gemini-4-neon-high"), ""},
		{AgentGemini, ids("gemini-3-pro", "gemini-3-flash"), "gemini-3-flash"},
		{AgentCodex, ids("gpt-6", "gpt-6-mini"), "gpt-6-mini"},
		{AgentOpenCode, ids("google/gemini-3-pro"), ""},
	} {
		if got := pickFinderModel(tc.agent, tc.models); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.agent, got, tc.want)
		}
	}
}

func TestFindThreadsMapsRowsAndFallsBack(t *testing.T) {
	var logs bytes.Buffer
	g := newProseRig(t, Config{Logger: slog.New(slog.NewJSONHandler(&logs, nil))},
		proseThread("thr-local", "Rotate the walrus keys", Turn{ID: "t0", Prompt: "rotate"}))
	r := g.srv.runner
	r.finderWorkers.lookPath = func(bin string) (string, error) { return bin, nil }
	req := FindThreadsRequest{Query: "sign in trouble quokka", Candidates: []FindThreadCandidate{
		findCandidate("a", "Fix the quokka page", "", "2026-12-01T00:00:00Z"),
		findCandidate("b", "Login loop", "oauth", "2026-12-02T00:00:00Z"),
	}}
	var asked []AgentKind
	answer := func(ctx context.Context, spec asideRunSpec) (asideExecResult, error) {
		return asideExecResult{AnswerMD: "2\n9", ExecutedModel: "claude-haiku-5-5"}, nil
	}
	r.finderExecFn = func(ctx context.Context, spec asideRunSpec) (asideExecResult, error) {
		asked = append(asked, spec.Agent)
		return answer(ctx, spec)
	}
	out := g.find(req)
	if out.Fallback || out.Model != "claude-haiku-5-5" || !slices.Equal(out.Hits, []FindThreadHit{{Key: "m:b", Machine: "m", ID: "b"}}) {
		t.Fatalf("model answer: %+v", out)
	}

	// The next agent gets its turn when the first one fails.
	asked = nil
	answer = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		if spec.Agent == AgentClaude {
			return asideExecResult{}, errors.New("Not logged in")
		}
		return asideExecResult{AnswerMD: "NONE"}, nil
	}
	if out = g.find(req); out.Fallback || len(out.Hits) != 0 || out.Hits == nil || out.Model != finderPinnedAgyModel || !slices.Equal(asked, []AgentKind{AgentClaude, AgentAgy}) {
		t.Fatalf("second agent: %+v, asked %v", out, asked)
	}

	r.finderTimeout = 50 * time.Millisecond
	answer = func(ctx context.Context, _ asideRunSpec) (asideExecResult, error) {
		<-ctx.Done()
		return asideExecResult{}, ctx.Err()
	}
	if out = g.find(req); !out.Fallback || out.Model != "" || !slices.Equal(hitIDs(out.Hits), []string{"a"}) {
		t.Fatalf("timeout: %+v", out)
	}
	r.finderTimeout = 0
	answer = func(context.Context, asideRunSpec) (asideExecResult, error) {
		return asideExecResult{AnswerMD: "I think thread thr-zzz"}, nil
	}
	if out = g.find(req); !out.Fallback || !slices.Equal(hitIDs(out.Hits), []string{"a"}) {
		t.Fatalf("made-up answer: %+v", out)
	}
	// No candidates: the machine's own threads.
	answer = func(context.Context, asideRunSpec) (asideExecResult, error) {
		return asideExecResult{AnswerMD: "1"}, nil
	}
	if out = g.find(FindThreadsRequest{Query: "walrus"}); !slices.Equal(hitIDs(out.Hits), []string{"thr-local"}) || out.Hits[0].Machine != g.m {
		t.Fatalf("local threads: %+v", out)
	}

	g.srv.Close()
	text := logs.String()
	for _, want := range []string{"thread_find", `"candidate_count":2`, `"err_code":"timeout"`, `"err_code":"bad_answer"`} {
		if !strings.Contains(text, want) {
			t.Errorf("log lacks %s", want)
		}
	}
	for _, leak := range []string{"quokka", "walrus", "Login loop", "Not logged in"} {
		if strings.Contains(text, leak) {
			t.Errorf("log holds what a person typed: %q", leak)
		}
	}
}

func TestFallbackRank(t *testing.T) {
	cands := []FindThreadCandidate{
		findCandidate("old", "Deploy the api", "", "2026-12-01T00:00:00Z"),
		findCandidate("new", "Deployment of the api", "", "2026-12-09T00:00:00Z"),
		findCandidate("rare", "Something else", "the api has a pangolin", "2026-11-01T00:00:00Z"),
		findCandidate("none", "Unrelated", "", "2026-12-10T00:00:00Z"),
	}
	if got := hitIDs(FallbackRankFindCandidates("where did we deploy", cands, 0)); !slices.Equal(got, []string{"new", "old"}) {
		t.Fatalf("recency among equals: %v", got)
	}
	if got := hitIDs(FallbackRankFindCandidates("the api pangolin thread", cands, 9)); got[0] != "rare" || len(got) != 3 {
		t.Fatalf("a rare word counts more: %v", got)
	}
	if got := FallbackRankFindCandidates("where is the thread", cands, 3); got == nil || len(got) != 0 {
		t.Fatalf("no words: %v", got)
	}
}

func TestTheFinderHasItsOwnWarmWorker(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "spawns")
	fake := filepath.Join(dir, "claude")
	script := `#!/usr/bin/env python3
import sys, json
with open("` + log + `", "a") as f:
    f.write(sys.argv[sys.argv.index("--system-prompt") + 1].split("\n")[0] + "\n")
for line in sys.stdin:
    print(json.dumps({"type": "result", "result": "1", "modelUsage": {"claude-haiku-5-5": {}}}), flush=True)
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	g := newProseRig(t, Config{})
	r := g.srv.runner
	r.finderWorkers.lookPath = func(bin string) (string, error) {
		if bin == "claude" {
			return fake, nil
		}
		return "", errors.New("not found")
	}
	req := FindThreadsRequest{Query: "x", Candidates: []FindThreadCandidate{findCandidate("a", "A", "", "")}}
	for i := range maxClaudeFinderTurns + 1 {
		if out := g.find(req); out.Fallback || len(out.Hits) != 1 {
			t.Fatalf("find %d: %+v", i, out)
		}
	}
	raw, _ := os.ReadFile(log)
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 2 || !strings.HasPrefix(finderSystemPrompt, lines[0]) {
		t.Fatalf("spawns: %q", lines)
	}
	if len(r.finderWorkers.PIDs()) != 1 || len(r.titleWorkers.PIDs()) != 0 || !slices.Contains(r.allManagedAgentPIDs(), r.finderWorkers.PIDs()[0]) {
		t.Fatal("the finder's worker is not its own, or nobody counts it")
	}
	r.Close()
	if len(r.finderWorkers.PIDs()) != 0 {
		t.Fatal("Close left the finder's worker")
	}
}
