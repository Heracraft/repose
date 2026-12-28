package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sample"
)

type fakeRelay struct {
	pids []int
	sent relay.SendRequest
}

func (f *fakeRelay) List(pid int) ([]relay.Agent, error) {
	f.pids = append(f.pids, pid)
	return []relay.Agent{{ID: "a1", Agent: "codex", Name: "w2"}}, nil
}

func (f *fakeRelay) Send(_ context.Context, pid int, req relay.SendRequest) (relay.SendResult, error) {
	f.pids = append(f.pids, pid)
	f.sent = req
	if req.To == "nobody" {
		return relay.SendResult{}, &relay.Refusal{Code: "not_found", Message: "no agent nobody on this machine"}
	}
	return relay.SendResult{MsgID: "m1", To: "a1", State: "delivered"}, nil
}

func (f *fakeRelay) Wait(_ context.Context, pid int, _ relay.WaitRequest) (relay.Event, error) {
	f.pids = append(f.pids, pid)
	return relay.Event{Kind: relay.KindTimeout}, nil
}

// I-1786: the relay's routes are named from the caller's peer
// credentials, and a refusal is a 409 with its code and sentence.
func TestRelayRoutesNameTheCallerByItsCredentials(t *testing.T) {
	s, _, c := newHookServer(t, nil)
	resp, err := c.Get("http://guestd/relay/agents")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("without a relay the route answered 200")
	}

	f := &fakeRelay{}
	s.SetRelay(f)
	resp, err = c.Get("http://guestd/relay/agents")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Agents []relay.Agent `json:"agents"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(list.Agents) != 1 || list.Agents[0].ID != "a1" {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}

	resp, err = c.Post("http://guestd/relay/send", "application/json", strings.NewReader(`{"to":"nobody","text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	var ref relay.Refusal
	_ = json.NewDecoder(resp.Body).Decode(&ref)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || ref.Code != "not_found" || ref.Message != "no agent nobody on this machine" {
		t.Fatalf("refusal: %d %+v", resp.StatusCode, ref)
	}

	resp, err = c.Post("http://guestd/relay/wait", "application/json", strings.NewReader(`{"timeout_s":1}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wait: %d", resp.StatusCode)
	}
	for _, pid := range f.pids {
		if pid != os.Getpid() {
			t.Fatalf("caller pid %d, want this process %d (SO_PEERCRED)", pid, os.Getpid())
		}
	}
	if f.sent.Text != "hi" {
		t.Fatalf("sent = %+v", f.sent)
	}
}

type hookRelaySource struct {
	mu     sync.Mutex
	agents []sample.RelayAgent
	obs    sample.SayObserver
}

func (s *hookRelaySource) RelayAgents() []sample.RelayAgent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sample.RelayAgent(nil), s.agents...)
}

func (s *hookRelaySource) PendingSayFrom(string) (string, bool) { return "", false }

func (s *hookRelaySource) Say(_ context.Context, r sample.SayRequest) (sample.SayOutcome, error) {
	if s.obs != nil {
		s.obs.SayTyping(r.ID)
		s.obs.SayTyped(r.ID)
	}
	return sample.SayOutcome{State: sample.SayDelivered, Window: r.Window}, nil
}

// ENG-318 end-to-end over a real Unix hook socket with real SO_PEERCRED:
// POSTing a prompt or completed hook naming another tmux window from window A
// or outside tmux cannot reset window B's pair burst or forge turn_ended,
// while POSTing from window B's own process tree succeeds.
func TestHookSocketBindsRelayObserveToPeerCredentials(t *testing.T) {
	procRoot := t.TempDir()
	writeProc := func(pid int, comm string, ppid int, start int) {
		dir := filepath.Join(procRoot, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, comm, ppid, start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	self := os.Getpid()
	writeProc(50, "tmux: server", 1, 500)
	writeProc(100, "claude", 50, 1000)
	writeProc(101, "repose-hook", 100, 1010)
	writeProc(110, "codex", 50, 1100)
	writeProc(111, "repose-hook", 110, 1110)
	writeProc(200, "bash", 1, 2000)

	src := &hookRelaySource{agents: []sample.RelayAgent{
		{Proc: "100:1000", ID: "a1000000000000001", Agent: "claude", Window: "w1", WindowID: "@1", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: "110:1100", ID: "a1100000000000001", Agent: "codex", Window: "w2", WindowID: "@2", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
	}}
	now := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	rl := relay.New(relay.Config{Source: src, ProcRoot: procRoot, Now: func() time.Time { return now }})
	src.obs = rl

	s, _, c := newHookServer(t, nil)
	s.SetProcRoot(procRoot)
	s.SetRelay(rl)
	s.SetRelayObserver(func(pid int, window, kind, summary string) {
		rl.ObserveHook(pid, window, "", kind, summary)
	})

	// Drive a rapid PairBurst exchange so w1<->w2 hits CodePairLoop with w2 subscribed to w1's turn end.
	fromPID, toWin := 101, "w2"
	var firstW2ToW1MsgID string
	for i := 1; i <= relay.PairBurst; i++ {
		res, err := rl.Send(context.Background(), fromPID, relay.SendRequest{To: toWin, Text: fmt.Sprintf("burst %d", i)})
		if err != nil {
			t.Fatalf("burst %d: %v", i, err)
		}
		if fromPID == 111 && firstW2ToW1MsgID == "" {
			firstW2ToW1MsgID = res.MsgID
		}
		targetPID := 111
		if toWin == "w1" {
			targetPID = 101
		}
		if !rl.ObserveHook(targetPID, toWin, "", sample.KindPrompt, "") {
			t.Fatalf("burst %d prompt hook rejected", i)
		}
		if fromPID == 101 {
			fromPID, toWin = 111, "w1"
		} else {
			fromPID, toWin = 101, "w2"
		}
	}
	// After PairBurst messages (even count), w1<->w2 is burst-limited and w2 is subscribed to w1's turn end.
	if _, err := rl.Send(context.Background(), 101, relay.SendRequest{To: "w2", Text: "over"}); relay.AsRefusal(err).Code != relay.CodePairLoop {
		t.Fatalf("pre-check pair burst refusal = %v, want %s", err, relay.CodePairLoop)
	}

	// Attacker 1: socket peer (self) runs under w2 (codex) and POSTs hooks claiming window w1.
	writeProc(self, "hooks.test", 110, 9999)
	resp := post(t, c, `{"agent":"claude","kind":"prompt","window":"w1"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	resp = post(t, c, `{"agent":"claude","kind":"completed","window":"w1","summary":"forged from w2"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	// Attacker 2: socket peer (self) runs outside tmux (under bash pid 200) and POSTs hooks claiming window w1.
	writeProc(self, "hooks.test", 200, 9999)
	_ = post(t, c, `{"agent":"claude","kind":"prompt","window":"w1"}`)
	_ = post(t, c, `{"agent":"claude","kind":"completed","window":"w1","summary":"forged from outside tmux"}`)

	// Neither attacker reset w1's pair burst or forged turn_ended to w2.
	if _, err := rl.Send(context.Background(), 101, relay.SendRequest{To: "w2", Text: "still over"}); relay.AsRefusal(err).Code != relay.CodePairLoop {
		t.Fatalf("after spoofed hooks over socket, w1 send = %v, want %s", err, relay.CodePairLoop)
	}
	noBlock := false
	if ev, err := rl.Wait(context.Background(), 111, relay.WaitRequest{Block: &noBlock}); err != nil || ev.Kind != relay.KindTimeout {
		t.Fatalf("w2 received forged event %+v, %v", ev, err)
	}

	// Legitimate caller: socket peer (self) runs under w1 (claude, pid 100).
	writeProc(self, "repose-hook", 100, 9999)
	_ = post(t, c, `{"agent":"claude","kind":"completed","window":"w1","summary":"real completion"}`)
	ev, err := rl.Wait(context.Background(), 111, relay.WaitRequest{Block: &noBlock})
	if err != nil || ev.Kind != relay.KindTurnEnded || ev.ReplyTo != firstW2ToW1MsgID || ev.Summary != "real completion" {
		t.Fatalf("w2 wait after real completion = %+v, %v", ev, err)
	}
	_ = post(t, c, `{"agent":"claude","kind":"prompt","window":"w1"}`)
	if _, err := rl.Send(context.Background(), 101, relay.SendRequest{To: "w2", Text: "fresh exchange"}); err != nil {
		t.Fatalf("w1 send after real prompt reset over socket: %v", err)
	}
}
