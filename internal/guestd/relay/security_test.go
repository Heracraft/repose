package relay

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

func linkExe(t *testing.T, procRoot string, pid int, target string) {
	t.Helper()
	if err := os.Symlink(target, filepath.Join(procRoot, strconv.Itoa(pid), "exe")); err != nil {
		t.Fatal(err)
	}
}

func makeFakeBin(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// ENG-318: a process in window A, an external shell outside tmux, a trigger
// run, or a fake shared daemon under another agent cannot spoof prompt or
// turn-end hooks for window B to reset B's loop/depth state or forge turn_ended.
func TestObserveHookRejectsCrossWindowAndExternalSpoofing(t *testing.T) {
	src := &fakeSource{pending: map[string]string{}, agents: []sample.RelayAgent{
		{Proc: pk(100), ID: "a1000000000000001", Agent: "claude", Window: "w1", WindowID: "@1", PanePID: 90, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(110), ID: "a1100000000000001", Agent: "codex", Window: "w2", WindowID: "@2", PanePID: 91, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(130), ID: "a1300000000000001", Agent: "claude", Window: "w4", WindowID: "@4", PanePID: 93, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(140), ID: "a1400000000000001", Agent: "codex", Window: "t-run", WindowID: "@5", PanePID: 94, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped, Trigger: true},
	}}
	root := procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		90:  {comm: "bash", ppid: 50},
		100: {comm: "claude", ppid: 90},
		101: {comm: "repose-hook", ppid: 100},
		150: {comm: "codex", ppid: 100, args: []string{"app-server"}}, // fake shared daemon under w1 (claude)
		151: {comm: "repose-hook", ppid: 150},
		91:  {comm: "bash", ppid: 50},
		110: {comm: "codex", ppid: 91},
		111: {comm: "repose-hook", ppid: 110},
		93:  {comm: "bash", ppid: 50},
		130: {comm: "claude", ppid: 93},
		131: {comm: "repose-hook", ppid: 130},
		94:  {comm: "bash", ppid: 50},
		140: {comm: "codex", ppid: 94},
		141: {comm: "repose-hook", ppid: 140},
		142: {comm: "codex", ppid: 140, args: []string{"app-server"}}, // fake shared daemon under trigger run
		143: {comm: "repose-hook", ppid: 142},
		200: {comm: "bash", ppid: 1}, // shell outside tmux
		201: {comm: "repose-hook", ppid: 200},
	})
	codexBin := makeFakeBin(t, "codex")
	linkExe(t, root, 110, codexBin)
	linkExe(t, root, 150, codexBin)
	linkExe(t, root, 142, codexBin)
	c := &clock{t: time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)}
	r := New(Config{Source: src, ProcRoot: root, IDsFile: filepath.Join(t.TempDir(), "relay-ids.json"), Now: c.now})
	src.obs = r

	// w1 sends a task to w2 and w2 starts its turn legitimately; w1<->w2 pair burst is full.
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "run checks"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.ObserveHook(111, "w2", "", sample.KindPrompt, "") {
		t.Fatal("legitimate w2 prompt hook was rejected")
	}
	r.mu.Lock()
	pk := pairKey(key(src.agents[0]), key(src.agents[1]))
	r.pairBurst[pk] = make([]time.Time, PairBurst)
	for i := range r.pairBurst[pk] {
		r.pairBurst[pk][i] = c.now()
	}
	r.mu.Unlock()

	// Probes: none of these callers may reset w2's pair burst or forge turn_ended.
	spoofers := []struct {
		name string
		pid  int
	}{
		{"window A (claude)", 101},
		{"external shell outside tmux", 201},
		{"fake codex app-server under claude", 151},
		{"trigger run child", 141},
		{"fake codex app-server under trigger run", 143},
		{"other claude window", 131},
		{"invalid pid", 0},
	}
	for _, sp := range spoofers {
		if r.ObserveHook(sp.pid, "w2", "", sample.KindPrompt, "") {
			t.Fatalf("%s spoofed prompt hook for w2", sp.name)
		}
		if r.ObserveHook(sp.pid, "w2", "", sample.KindCompleted, "forged by "+sp.name) {
			t.Fatalf("%s spoofed completed hook for w2", sp.name)
		}
	}

	// Same-agent cross-window spoof: w1 (claude) cannot spoof w4 (claude).
	if r.ObserveHook(101, "w4", "", sample.KindPrompt, "") {
		t.Fatal("w1 (claude) spoofed prompt hook for w4 (claude)")
	}

	// w2's pair burst is still exhausted: Send from w2 to w1 is refused with CodePairLoop.
	if _, err := r.Send(context.Background(), 111, SendRequest{To: "w1", Text: "bypass"}); AsRefusal(err).Code != CodePairLoop {
		t.Fatalf("after spoofed prompts, w2 send = %v, want %s", err, CodePairLoop)
	}

	// w1 received NO forged turn_ended.
	noBlock := false
	if ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock}); err != nil || ev.Kind != KindTimeout {
		t.Fatalf("w1 received forged event %+v, %v", ev, err)
	}

	// Real w2 completion still works and delivers turn_ended to w1.
	if !r.ObserveHook(111, "w2", "", sample.KindCompleted, "all checks green") {
		t.Fatal("legitimate w2 completion hook was rejected")
	}
	ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
	if err != nil || ev.Kind != KindTurnEnded || ev.ReplyTo != res.MsgID || ev.Summary != "all checks green" {
		t.Fatalf("w1 wait after real completion = %+v, %v", ev, err)
	}

	// Real w2 human prompt clears w2's pair burst so w2 can send again.
	if !r.ObserveHook(111, "w2", "", sample.KindPrompt, "") {
		t.Fatal("legitimate w2 prompt hook was rejected")
	}
	if _, err := r.Send(context.Background(), 111, SendRequest{To: "w1", Text: "new exchange"}); err != nil {
		t.Fatalf("w2 send after real prompt reset: %v", err)
	}
}

// ENG-318: double-forked processes spoofing comm via prctl(PR_SET_NAME) or
// running dev-owned fake /tmp/codex or /tmp/opencode binaries, or invoking a
// shared daemon from a foreign pane, are rejected.
func TestObserveHookRejectsForgedSharedDaemonBinariesAndForeignPanes(t *testing.T) {
	src := &fakeSource{pending: map[string]string{}, agents: []sample.RelayAgent{
		{Proc: pk(100), ID: "a1000000000000001", Agent: "claude", Window: "claude", WindowID: "@1", PanePID: 90, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(110), ID: "a1100000000000001", Agent: "codex", Window: "codex", WindowID: "@2", PanePID: 91, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(140), ID: "a1400000000000001", Agent: "opencode", Window: "opencode", WindowID: "@6", PanePID: 95, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
	}}
	root := procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		90:  {comm: "bash", ppid: 50},
		100: {comm: "claude", ppid: 90},
		91:  {comm: "bash", ppid: 50},
		110: {comm: "codex", ppid: 91},
		95:  {comm: "bash", ppid: 50},
		140: {comm: "opencode", ppid: 95},

		// 1. Double-forked process (ppid=1) spoofing comm="codex" while exe is bash.
		300: {comm: "codex", ppid: 1, args: []string{"app-server"}},
		301: {comm: "repose-hook", ppid: 300},
		// 2. Double-forked process running a dev-created /tmp/.../codex binary.
		310: {comm: "codex", ppid: 1, args: []string{"app-server"}},
		311: {comm: "repose-hook", ppid: 310},
		// 3. Double-forked process running a dev-created /tmp/.../opencode binary.
		320: {comm: "opencode", ppid: 1, args: []string{"serve", "--service"}},
		321: {comm: "repose-hook", ppid: 320},
		// 4. Process with NO /proc/<pid>/exe link at all.
		330: {comm: "codex", ppid: 1, args: []string{"app-server"}},
		331: {comm: "repose-hook", ppid: 330},
		// 5. Real codex binary launched directly under claude's pane shell (otherPane).
		340: {comm: "codex", ppid: 90, args: []string{"app-server"}},
		341: {comm: "repose-hook", ppid: 340},
		// 6. Real codex binary launched directly under opencode's pane shell (otherPane).
		350: {comm: "codex", ppid: 95, args: []string{"app-server"}},
		351: {comm: "repose-hook", ppid: 350},
		// 7. Legitimate codex app-server (same binary inode as live codex target, ppid=1).
		360: {comm: "codex", ppid: 1, args: []string{"app-server"}},
		361: {comm: "repose-hook", ppid: 360},
	})
	realCodex := makeFakeBin(t, "codex")
	realOpenCode := makeFakeBin(t, "opencode")
	fakeBash := makeFakeBin(t, "bash")
	fakeTmpCodex := makeFakeBin(t, "codex")
	fakeTmpOpenCode := makeFakeBin(t, "opencode")

	linkExe(t, root, 110, realCodex)
	linkExe(t, root, 140, realOpenCode)
	linkExe(t, root, 300, fakeBash)
	linkExe(t, root, 310, fakeTmpCodex)
	linkExe(t, root, 320, fakeTmpOpenCode)
	linkExe(t, root, 340, realCodex)
	linkExe(t, root, 350, realCodex)
	linkExe(t, root, 360, realCodex)

	r := New(Config{Source: src, ProcRoot: root})

	cases := []struct {
		name   string
		pid    int
		window string
		want   bool
	}{
		{"prctl-spoofed comm with bash exe", 301, "codex", false},
		{"dev-owned fake /tmp/codex binary", 311, "codex", false},
		{"dev-owned fake /tmp/opencode binary", 321, "opencode", false},
		{"missing exe link", 331, "codex", false},
		{"real codex binary inside claude pane (otherPane)", 341, "codex", false},
		{"real codex binary inside opencode pane (otherPane)", 351, "codex", false},
		{"real codex app-server matching target inode", 361, "codex", true},
		{"real codex app-server cannot spoof claude", 361, "claude", false},
	}
	for _, tc := range cases {
		if got := r.ObserveHook(tc.pid, tc.window, "", sample.KindPrompt, ""); got != tc.want {
			t.Errorf("%s: ObserveHook(%d, %q) = %v, want %v", tc.name, tc.pid, tc.window, got, tc.want)
		}
	}

	// Verify isTrustedSystemExe rejects dev-owned files and accepts root-owned
	// non-writable binaries under /usr/ (if present on the test machine).
	fiDev, err := os.Stat(fakeTmpCodex)
	if err != nil {
		t.Fatal(err)
	}
	if isTrustedSystemExe(fakeTmpCodex, fiDev) {
		t.Fatalf("isTrustedSystemExe accepted dev-owned %q", fakeTmpCodex)
	}
	if isTrustedSystemExe("/opt/repose/../tmp/codex", fiDev) {
		t.Fatal("isTrustedSystemExe accepted uncleaned traversal path")
	}
	if fiSys, err := os.Stat("/usr/bin/env"); err == nil {
		if !isTrustedSystemExe("/usr/bin/env", fiSys) {
			t.Fatal("isTrustedSystemExe rejected root-owned /usr/bin/env")
		}
		if isTrustedSystemExe("/tmp/env", fiSys) {
			t.Fatal("isTrustedSystemExe accepted untrusted prefix /tmp/env")
		}
	}
}

// ENG-318: real hooks from all six supported agents (Claude, standalone and
// shared-daemon Codex, Gemini with relaunched child node, Agy, standalone and
// shared-daemon OpenCode, Pi) plus the pre-scan PanePID fallback are accepted,
// while cross-agent shared-daemon spoofing is rejected.
func TestObserveHookAcceptsAllSixRealAgents(t *testing.T) {
	src := &fakeSource{pending: map[string]string{}, agents: []sample.RelayAgent{
		{Proc: pk(100), ID: "a1000000000000001", Agent: "claude", Window: "claude", WindowID: "@1", PanePID: 90, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(110), ID: "a1100000000000001", Agent: "codex", Window: "codex", WindowID: "@2", PanePID: 91, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(112), ID: "a1120000000000001", Agent: "codex", Window: "codex-2", WindowID: "@3", PanePID: 92, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(120), ID: "a1200000000000001", Agent: "gemini", Window: "gemini", WindowID: "@4", PanePID: 93, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(130), ID: "a1300000000000001", Agent: "agy", Window: "agy", WindowID: "@5", PanePID: 94, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(140), ID: "a1400000000000001", Agent: "opencode", Window: "opencode", WindowID: "@6", PanePID: 95, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(150), ID: "a1500000000000001", Agent: "pi", Window: "pi", WindowID: "@7", PanePID: 96, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: "", ID: "tmux:fresh", Agent: "claude", Window: "fresh", WindowID: "@8", PanePID: 97, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
	}}
	root := procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		90:  {comm: "bash", ppid: 50},
		100: {comm: "claude", ppid: 90}, 101: {comm: "sh", ppid: 100}, 102: {comm: "repose-hook", ppid: 101},
		91:  {comm: "bash", ppid: 50},
		110: {comm: "codex", ppid: 91}, 111: {comm: "repose-hook", ppid: 110},
		115: {comm: "codex", ppid: 110, args: []string{"app-server"}}, 116: {comm: "repose-hook", ppid: 115},
		92:  {comm: "bash", ppid: 50},
		112: {comm: "codex", ppid: 92},
		93:  {comm: "bash", ppid: 50},
		120: {comm: "node", ppid: 93}, 121: {comm: "node", ppid: 120}, 122: {comm: "sh", ppid: 121}, 123: {comm: "repose-hook", ppid: 122},
		94:  {comm: "bash", ppid: 50},
		130: {comm: "agy", ppid: 94}, 131: {comm: "sh", ppid: 130}, 132: {comm: "repose-hook", ppid: 131},
		95:  {comm: "bash", ppid: 50},
		140: {comm: "opencode", ppid: 95}, 141: {comm: "repose-hook", ppid: 140},
		145: {comm: "opencode", ppid: 1, args: []string{"serve", "--service"}}, 146: {comm: "repose-hook", ppid: 145},
		96:  {comm: "bash", ppid: 50},
		150: {comm: "pi", ppid: 96}, 151: {comm: "sh", ppid: 150}, 152: {comm: "repose-hook", ppid: 151},
		97: {comm: "bash", ppid: 50}, 160: {comm: "claude", ppid: 97}, 161: {comm: "repose-hook", ppid: 160},
	})
	codexBin := makeFakeBin(t, "codex")
	opencodeBin := makeFakeBin(t, "opencode")
	linkExe(t, root, 110, codexBin)
	linkExe(t, root, 112, codexBin)
	linkExe(t, root, 115, codexBin)
	linkExe(t, root, 140, opencodeBin)
	linkExe(t, root, 145, opencodeBin)

	r := New(Config{Source: src, ProcRoot: root})

	cases := []struct {
		name   string
		pid    int
		window string
		want   bool
	}{
		{"claude", 102, "claude", true},
		{"codex standalone", 111, "codex", true},
		{"codex app-server for own window", 116, "codex", true},
		{"codex app-server for second codex window", 116, "codex-2", true},
		{"codex app-server cannot spoof claude", 116, "claude", false},
		{"gemini relaunched child node", 123, "gemini", true},
		{"agy", 132, "agy", true},
		{"opencode standalone", 141, "opencode", true},
		{"opencode shared --service", 146, "opencode", true},
		{"opencode --service cannot spoof claude", 146, "claude", false},
		{"pi", 152, "pi", true},
		{"pre-scan pane fallback accepts child of pane", 161, "fresh", true},
		{"pre-scan pane fallback rejects other window", 102, "fresh", false},
	}
	for _, tc := range cases {
		if got := r.ObserveHook(tc.pid, tc.window, "", sample.KindPrompt, ""); got != tc.want {
			t.Errorf("%s: ObserveHook(%d, %q) = %v, want %v", tc.name, tc.pid, tc.window, got, tc.want)
		}
	}
}

// ENG-318: ObserveQuestion refuses forged questions whose SO_PEERCRED agent
// proc is empty or belongs to another window, and never fails open when
// target.Proc is empty (pre-scan tmux windows or herdr panes).
func TestObserveQuestionRejectsCrossWindowAndExternalSpoofing(t *testing.T) {
	r, _, _ := machine(t)
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "check"}); err != nil {
		t.Fatal(err)
	}
	r.Observe("w2", "", sample.KindPrompt, "")

	// Forged question from outside tmux (proc "") or from w1 (pk(100)) naming w2.
	r.ObserveQuestion("q-ext", "w2", "", "forged external question")
	r.ObserveQuestion("q-other", "w2", pk(100), "forged cross-window question")
	noBlock := false
	if ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock}); err != nil || ev.Kind != KindTimeout {
		t.Fatalf("forged question reached w1: %+v, %v", ev, err)
	}

	// Real question from w2 (pk(110)) reaches w1.
	r.ObserveQuestion("q-real", "w2", pk(110), "which branch?")
	ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
	if err != nil || ev.Kind != KindQuestion || ev.Summary != "which branch?" {
		t.Fatalf("real question wait = %+v, %v", ev, err)
	}
}

// ENG-318: verifyQuestionCaller / ObserveQuestion must fail closed when
// target.Proc is empty (pre-scan tmux windows or herdr windows): only a live
// caller inside target.PanePID (with no otherPane) is accepted.
func TestObserveQuestionFailsClosedWhenTargetProcEmpty(t *testing.T) {
	src := &fakeSource{pending: map[string]string{}, agents: []sample.RelayAgent{
		{Proc: pk(100), ID: "a1000000000000001", Agent: "claude", Window: "w1", WindowID: "@1", PanePID: 90, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: "", ID: "tmux:fresh", Agent: "claude", Window: "fresh", WindowID: "@8", PanePID: 97, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: "", ID: "herdr:h1", Agent: "claude", Window: "herdr-w", Terminal: "herdr", State: sample.StateIdle, Reach: sample.ReachNone},
	}}
	root := procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		90:  {comm: "bash", ppid: 50},
		100: {comm: "claude", ppid: 90},
		101: {comm: "repose-hook", ppid: 100},
		97:  {comm: "bash", ppid: 50},
		160: {comm: "claude", ppid: 97}, // real agent inside fresh's pane
		250: {comm: "claude", ppid: 1},  // external windowless claude
	})
	r := New(Config{Source: src, ProcRoot: root})
	src.obs = r

	// w1 sends to fresh and subscribes; also manually attach a subscription on herdr-w.
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "fresh", Text: "go"}); err != nil {
		t.Fatal(err)
	}
	r.Observe("fresh", "", sample.KindPrompt, "")
	r.mu.Lock()
	r.subs[key(src.agents[2])] = []sub{{key: key(src.agents[0]), msgID: "m-herdr"}}
	r.mu.Unlock()

	// All forged questions against target.Proc == "" must be rejected.
	r.ObserveQuestion("q-empty", "fresh", "", "forged empty proc")
	r.ObserveQuestion("q-other-pane", "fresh", pk(100), "forged from w1 pane")
	r.ObserveQuestion("q-ext-claude", "fresh", pk(250), "forged from external claude")
	r.ObserveQuestion("q-herdr-empty", "herdr-w", "", "forged herdr empty")
	r.ObserveQuestion("q-herdr-other", "herdr-w", pk(100), "forged herdr from w1")

	noBlock := false
	if ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock}); err != nil || ev.Kind != KindTimeout {
		t.Fatalf("forged question against empty-Proc target reached w1: %+v, %v", ev, err)
	}

	// Real caller inside fresh's pane (pid 160 under PanePID 97) is accepted.
	r.ObserveQuestion("q-fresh-real", "fresh", pk(160), "confirm deploy?")
	ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
	if err != nil || ev.Kind != KindQuestion || ev.Summary != "confirm deploy?" {
		t.Fatalf("real pre-scan question wait = %+v, %v", ev, err)
	}
}

// ENG-319: renaming a tmux window preserves pair burst, pair hourly, and
// per-minute rate budgets as well as active turn subscriptions, because the
// relay keys tmux windows by their immutable tmux window ID ("@N").
func TestRenamingTmuxWindowPreservesRelayBudgets(t *testing.T) {
	newMachine := func() (*Relay, *fakeSource, *clock) {
		r, src, c := machine(t)
		src.agents[0].WindowID = "@1"
		src.agents[1].WindowID = "@2"
		src.agents[2].WindowID = "@3"
		return r, src, c
	}

	t.Run("pair burst budget survives rename", func(t *testing.T) {
		r, src, _ := newMachine()
		from, to := 101, 111
		for i := 1; i <= PairBurst; i++ {
			targetWin := src.agents[1].Window
			if from == 111 {
				targetWin = src.agents[0].Window
			}
			if _, err := r.Send(context.Background(), from, SendRequest{To: targetWin, Text: "pass"}); err != nil {
				t.Fatalf("burst %d: %v", i, err)
			}
			r.Observe(targetWin, "", sample.KindPrompt, "")
			from, to = to, from
		}
		// Rename both windows before the next send.
		src.agents[0].Window = "w1-renamed"
		src.agents[1].Window = "w2-renamed"
		targetWin := src.agents[1].Window
		if from == 111 {
			targetWin = src.agents[0].Window
		}
		if _, err := r.Send(context.Background(), from, SendRequest{To: targetWin, Text: "bypass"}); AsRefusal(err).Code != CodePairLoop {
			t.Fatalf("after rename, burst %d send = %v, want %s", PairBurst+1, err, CodePairLoop)
		}
	})

	t.Run("pair budget survives rename", func(t *testing.T) {
		r, src, c := newMachine()
		for i := range PairPerHour {
			who := 101
			toWin := src.agents[1].Window
			if i%2 == 1 {
				who = 111
				toWin = src.agents[0].Window
			}
			if _, err := r.Send(context.Background(), who, SendRequest{To: toWin, Text: "x"}); err != nil {
				t.Fatalf("send %d: %v", i, err)
			}
			c.add(61 * time.Second)
		}
		// Rename both windows: pair budget must remain exhausted and display the new names.
		src.agents[0].Window = "alpha"
		src.agents[1].Window = "beta"
		_, err := r.Send(context.Background(), 101, SendRequest{To: "beta", Text: "bypass"})
		ref := AsRefusal(err)
		if ref.Code != CodePair || !strings.Contains(ref.Message, "alpha and beta") {
			t.Fatalf("after rename, pair send = %+v, want %s naming alpha and beta", ref, CodePair)
		}
	})

	t.Run("per-minute rate budget survives rename", func(t *testing.T) {
		r, src, _ := newMachine()
		// Add a 4th target so cycling across w2, w3, w4 sends 10 to each
		// (reaching SenderPerMinute=30 without hitting PairBurst=10 first).
		src.agents = append(src.agents, sample.RelayAgent{
			Proc: pk(130), ID: "a1300000000000001", Agent: "gemini", Window: "w4", WindowID: "@4",
			Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped,
		})
		targets := []string{src.agents[1].Window, src.agents[2].Window, src.agents[3].Window}
		for i := range SenderPerMinute {
			toWin := targets[i%len(targets)]
			if _, err := r.Send(context.Background(), 101, SendRequest{To: toWin, Text: fmt.Sprintf("m%d", i)}); err != nil {
				t.Fatalf("send %d: %v", i, err)
			}
		}
		// Rename sender window and send to a fresh target w5 so SenderPerMinute (not PairBurst) is checked.
		src.agents = append(src.agents, sample.RelayAgent{
			Proc: pk(140), ID: "a1400000000000001", Agent: "agy", Window: "w5", WindowID: "@5",
			Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped,
		})
		src.agents[0].Window = "w1-fresh"
		if _, err := r.Send(context.Background(), 101, SendRequest{To: "w5", Text: "bypass"}); AsRefusal(err).Code != CodeRate {
			t.Fatalf("after rename, rate send = %v, want %s", err, CodeRate)
		}
	})

	t.Run("in-flight turn subscription survives rename", func(t *testing.T) {
		r, src, _ := newMachine()
		res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "work"})
		if err != nil {
			t.Fatal(err)
		}
		if !r.ObserveHook(111, "w2", "", sample.KindPrompt, "") {
			t.Fatal("prompt hook rejected")
		}
		// Rename both windows mid-turn.
		src.agents[0].Window = "orch-renamed"
		src.agents[1].Window = "worker-renamed"
		if !r.ObserveHook(111, "worker-renamed", "", sample.KindCompleted, "finished after rename") {
			t.Fatal("completion hook after rename rejected")
		}
		noBlock := false
		ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
		if err != nil || ev.Kind != KindTurnEnded || ev.ReplyTo != res.MsgID || ev.Summary != "finished after rename" {
			t.Fatalf("wait after rename = %+v, %v", ev, err)
		}
	})
}

// ENG-319: a renamed window running a foreground command or focusing a split
// shell pane can transiently vanish from RelayAgents() for one or several 5s
// Wake ticks. Budgets (spawnDepth/sends/pairs/pairBurst), arms, subs, and unread
// mail must survive transient misses and only reap after their TTLs / EventTTL.
func TestTransientWindowDisappearancePreservesBudgetsAndState(t *testing.T) {
	r, src, c := machine(t)
	src.agents[0].WindowID = "@1"
	src.agents[1].WindowID = "@2"
	src.agents[2].WindowID = "@3"

	// Populate spawnDepth, sends, pairs, pairBurst, subs, arms, and unread mail on w1 (@1) and w2 (@2).
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "task"})
	if err != nil {
		t.Fatal(err)
	}
	r.Observe("w2", "", sample.KindPrompt, "")
	r.mu.Lock()
	r.spawnDepth["wid:@1"] = MaxSpawnDepth
	pk := pairKey("wid:@1", "wid:@2")
	r.pairBurst[pk] = make([]time.Time, PairBurst)
	for i := range r.pairBurst[pk] {
		r.pairBurst[pk][i] = c.now()
	}
	r.arms["wid:@1"] = []arm{{sub: "wid:@2", msgID: "arm-1", at: c.now()}}
	r.mail["wid:@1"] = []*Event{{Kind: KindMessage, From: src.agents[1].ID, FromName: "codex w2", Text: "unread reply", at: c.now()}}
	r.mu.Unlock()

	// Rename w1 to "work" and drop it from RelayAgents() across 5 consecutive 5s Wake ticks.
	savedW1 := src.agents[0]
	savedW1.Window = "work"
	src.agents = []sample.RelayAgent{src.agents[1], src.agents[2]}
	for range 5 {
		c.add(5 * time.Second)
		r.Wake(context.Background())
	}

	// All budgets and in-flight state must still be intact.
	r.mu.Lock()
	if r.spawnDepth["wid:@1"] != MaxSpawnDepth {
		t.Fatalf("spawnDepth wiped on transient miss: got %d, want %d", r.spawnDepth["wid:@1"], MaxSpawnDepth)
	}
	if len(r.sends["wid:@1"]) == 0 || len(r.pairs[pk]) == 0 || len(r.pairBurst[pk]) != PairBurst {
		t.Fatalf("sends/pairs/pairBurst wiped on transient miss: sends=%d pairs=%d burst=%d",
			len(r.sends["wid:@1"]), len(r.pairs[pk]), len(r.pairBurst[pk]))
	}
	if len(r.arms["wid:@1"]) != 1 || len(r.subs["wid:@2"]) != 1 || len(r.mail["wid:@1"]) != 1 {
		t.Fatalf("arms/subs/mail wiped on transient miss: arms=%d subs=%d mail=%d", len(r.arms["wid:@1"]), len(r.subs["wid:@2"]), len(r.mail["wid:@1"]))
	}
	r.mu.Unlock()

	// Window @1 reappears under its renamed name "work": pairBurst still holds,
	// unread mail is still delivered, and w2's turn_ended still reaches @1.
	src.agents = []sample.RelayAgent{savedW1, src.agents[0], src.agents[1]}
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "bypass"}); AsRefusal(err).Code != CodePairLoop {
		t.Fatalf("after reappearing, send = %v, want %s", err, CodePairLoop)
	}
	noBlock := false
	ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
	if err != nil || ev.Kind != KindMessage || ev.Text != "unread reply" {
		t.Fatalf("unread mail lost across transient miss: %+v, %v", ev, err)
	}
	r.Observe("w2", "", sample.KindCompleted, "done after flicker")
	ev2, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
	if err != nil || ev2.Kind != KindTurnEnded || ev2.ReplyTo != res.MsgID || ev2.Summary != "done after flicker" {
		t.Fatalf("subscription lost across transient miss: %+v, %v", ev2, err)
	}
}

// ENG-319 Day-2 accumulation check: creating and closing many ephemeral tmux
// windows (@100, @101, ...) stays bounded within TTLs and reaps completely
// once each map's TTL elapses.
func TestDisappearedWindowsAreReapedWithoutUnboundedGrowth(t *testing.T) {
	r, src, c := machine(t)
	src.agents[0].WindowID = "@1"
	src.agents[1].WindowID = "@2"
	src.agents[2].WindowID = "@3"

	const churn = 1200
	baseAgents := append([]sample.RelayAgent(nil), src.agents...)
	for i := range churn {
		wid := fmt.Sprintf("@%d", 100+i)
		k := "wid:" + wid
		now := c.now()
		r.mu.Lock()
		r.spawnDepth[k] = 2
		r.arms[k] = []arm{{sub: "wid:@1", msgID: fmt.Sprintf("m-%d", i), at: now}}
		r.subs[k] = []sub{{key: "wid:@1", msgID: fmt.Sprintf("m-%d", i)}}
		r.sends[k] = []time.Time{now}
		r.pairs[pairKey("wid:@1", k)] = []time.Time{now}
		r.pairBurst[pairKey("wid:@1", k)] = []time.Time{now}
		r.machineSends = append(r.machineSends, now)
		r.broadcasts = append(r.broadcasts, now)
		r.mail[k] = []*Event{{Kind: KindMessage, From: "a1000000000000001", Text: "ephemeral", at: now}}
		r.names[k] = peerName{label: fmt.Sprintf("codex eph-%d", i), id: fmt.Sprintf("ae%015d", i), window: fmt.Sprintf("eph-%d", i), seen: now}
		r.mu.Unlock()
		c.add(time.Millisecond)
	}
	src.agents = baseAgents

	// Even immediately (within TTL), non-live spawnDepth/subs are capped at IDsKept.
	r.Wake(context.Background())
	r.mu.Lock()
	if len(r.spawnDepth) > IDsKept || len(r.subs) > IDsKept {
		t.Fatalf("uncapped churn within TTL: spawnDepth=%d subs=%d (cap %d)", len(r.spawnDepth), len(r.subs), IDsKept)
	}
	r.mu.Unlock()

	// After 1 minute: sends are pruned to 0.
	c.add(time.Minute + time.Second)
	r.Wake(context.Background())
	r.mu.Lock()
	if len(r.sends) != 0 {
		t.Fatalf("after 1m, r.sends = %d, want 0", len(r.sends))
	}
	r.mu.Unlock()

	// After PairBurstWindow: pairBurst entries are pruned to 0.
	c.add(PairBurstWindow)
	r.Wake(context.Background())
	r.mu.Lock()
	if len(r.pairBurst) != 0 {
		t.Fatalf("after PairBurstWindow, r.pairBurst = %d, want 0", len(r.pairBurst))
	}
	r.mu.Unlock()

	// After ArmTTL: arms are pruned to 0.
	c.add(ArmTTL)
	r.Wake(context.Background())
	r.mu.Lock()
	if len(r.arms) != 0 {
		t.Fatalf("after ArmTTL, r.arms = %d, want 0", len(r.arms))
	}
	r.mu.Unlock()

	// After EventTTL: spawnDepth, subs, mail, and names all reap to 0.
	c.add(EventTTL)
	r.Wake(context.Background())
	r.mu.Lock()
	if len(r.spawnDepth) != 0 || len(r.subs) != 0 || len(r.mail) != 0 || len(r.names) != 0 {
		t.Fatalf("after EventTTL, leaked entries: spawnDepth=%d subs=%d mail=%d names=%d",
			len(r.spawnDepth), len(r.subs), len(r.mail), len(r.names))
	}
	r.mu.Unlock()

	// After 1 hour: pairs, machineSends, and broadcasts are pruned to 0.
	c.add(time.Hour)
	r.Wake(context.Background())
	r.mu.Lock()
	if len(r.pairs) != 0 || len(r.machineSends) != 0 || len(r.broadcasts) != 0 {
		t.Fatalf("after 1h, leaked hourly slices: pairs=%d machineSends=%d broadcasts=%d",
			len(r.pairs), len(r.machineSends), len(r.broadcasts))
	}
	r.mu.Unlock()
}
