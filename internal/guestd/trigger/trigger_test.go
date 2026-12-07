package trigger_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/agentwindow"
	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/guestd/trigger"
	"github.com/heracraft/repose/internal/triggerrun"
)

// agents is the two signals the runner reads, as a test sets them.
type agents struct {
	state    string
	present  bool
	question bool
	// asking is the windows with a question open, one by one, and
	// cancelled the windows whose questions the runner closed.
	mu        sync.Mutex
	asking    map[string]bool
	cancelled []string
}

func (a *agents) WindowAgent(string) (string, bool) { return a.state, a.present }
func (a *agents) QuestionOpen(w string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.question || a.asking[w]
}
func (a *agents) CancelQuestions(w string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancelled = append(a.cancelled, w)
	delete(a.asking, w)
}

type harness struct {
	t      *testing.T
	root   string
	runner *sysdep.FakeRunner
	tmux   *fakeTmux
	ag     *agents
	r      *trigger.Runner
	now    time.Time
	mux    string
	// mu guards runs: two deliveries at once report from two
	// goroutines, as two of the edge's connections would. In the guest
	// the emit is a channel send (guestd's enqueue).
	mu   sync.Mutex
	runs []*guestdv1.TriggerRun
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"home/dev", "run/repose", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := &harness{t: t, root: root, runner: sysdep.NewFakeRunner(),
		ag: &agents{}, now: time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)}
	h.tmux = newFakeTmux(h.runner)
	paths := sysdep.Paths{Root: root}
	h.r = trigger.New(paths, h.tmux, h.ag,
		func() trigger.Project { return trigger.Project{Slug: "todo-app", Mux: h.mux} },
		func(n *guestdv1.TriggerRun) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.runs = append(h.runs, n)
		},
		slog.New(slog.DiscardHandler), func() time.Time { return h.now })
	// tmux answers with the windows the test says exist.
	h.setWindows()
	return h
}

// newHarnessAt is a runner over a volume that already exists, which is
// what a restarted guestd is.
func newHarnessAt(t *testing.T, root string) *harness {
	t.Helper()
	h := &harness{t: t, root: root, runner: sysdep.NewFakeRunner(),
		ag: &agents{}, now: time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)}
	h.tmux = newFakeTmux(h.runner)
	h.r = trigger.New(sysdep.Paths{Root: root}, h.tmux, h.ag,
		func() trigger.Project { return trigger.Project{Slug: "todo-app", Mux: h.mux} },
		func(n *guestdv1.TriggerRun) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.runs = append(h.runs, n)
		},
		slog.New(slog.DiscardHandler), func() time.Time { return h.now })
	h.setWindows()
	return h
}

// setWindows is what `tmux list-windows` answers: the shell window and
// names. A window already open keeps its id.
func (h *harness) setWindows(names ...string) { h.tmux.set(append([]string{"shell"}, names...)...) }

// fakeTmux is one tmux server as the runner sees it: windows with ids
// that are never reused, a server pid and start time, the clients and
// what each shows. Every call is recorded by the FakeRunner under it,
// which answers everything that is not tmux.
type fakeTmux struct {
	inner *sysdep.FakeRunner
	mu    sync.Mutex
	pid   int
	start int64
	next  int
	wins  []fakeWin
	// viewing is the window ids the attached clients show.
	viewing []string
	// pane is what capture-pane prints.
	pane string
	// noIdentity makes new-window print nothing, as a tmux that does not
	// take -P would.
	noIdentity bool
	// killFails is how many kill-windows fail, leaving the window.
	killFails int
}

type fakeWin struct{ id, name string }

func newFakeTmux(inner *sysdep.FakeRunner) *fakeTmux {
	f := &fakeTmux{inner: inner, pid: 4242, start: 1763362800, next: 1}
	f.set("shell")
	return f
}

func (f *fakeTmux) set(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	used := map[string]bool{}
	var next []fakeWin
	for _, n := range names {
		id := ""
		for _, w := range f.wins {
			if w.name == n && !used[w.id] {
				id = w.id
				break
			}
		}
		if id == "" {
			id = "@" + strconv.Itoa(f.next)
			f.next++
		}
		used[id] = true
		next = append(next, fakeWin{id, n})
	}
	f.wins = next
}

// restart is a new tmux server: every window gone, a new pid and start,
// and window ids counted from the start again, as a new server does.
func (f *fakeTmux) restart(names ...string) {
	f.mu.Lock()
	f.pid, f.start, f.wins, f.next = f.pid+1, f.start+60, nil, 1
	f.mu.Unlock()
	f.set(names...)
}

// ids is the open windows' ids by name, the last of a name winning.
func (f *fakeTmux) id(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := ""
	for _, w := range f.wins {
		if w.name == name {
			id = w.id
		}
	}
	return id
}

func (f *fakeTmux) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.wins)
}

func (f *fakeTmux) Run(ctx context.Context, spec sysdep.RunSpec) (sysdep.RunResult, error) {
	res, err := f.inner.Run(ctx, spec)
	if err != nil {
		return res, err
	}
	joined := strings.Join(spec.Argv, " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case len(spec.Argv) > 2 && strings.Contains(spec.Argv[2], "tmux new-window"):
		cmd := spec.Argv[2]
		cmd = cmd[strings.Index(cmd, "tmux new-window"):]
		name := ""
		if i := strings.Index(cmd, " -n "); i >= 0 {
			name = strings.Fields(cmd[i+4:])[0]
		}
		id := "@" + strconv.Itoa(f.next)
		f.next++
		f.wins = append(f.wins, fakeWin{id, name})
		if f.noIdentity || res.ExitCode != 0 {
			return res, nil
		}
		res.Stdout = []byte(id + " " + strconv.Itoa(f.pid) + " " + strconv.FormatInt(f.start, 10) + "\n")
	case strings.HasPrefix(joined, "tmux list-windows"):
		var b strings.Builder
		for _, w := range f.wins {
			fmt.Fprintf(&b, "%s\t%d\t%d\t%s\n", w.id, f.pid, f.start, w.name)
		}
		res.Stdout = []byte(b.String())
	case strings.HasPrefix(joined, "tmux list-clients"):
		res.Stdout = []byte(strings.Join(f.viewing, "\n"))
	case strings.HasPrefix(joined, "tmux capture-pane"):
		res.Stdout = []byte(f.pane)
	case strings.HasPrefix(joined, "tmux kill-window"):
		target := spec.Argv[len(spec.Argv)-1]
		if f.killFails > 0 {
			f.killFails--
			res.ExitCode = 1
			return res, nil
		}
		if strings.HasPrefix(target, "=todo-app:=") {
			name := strings.TrimPrefix(target, "=todo-app:=")
			for _, w := range f.wins {
				if w.name == name {
					target = w.id
					break
				}
			}
		}
		kept := f.wins[:0]
		for _, w := range f.wins {
			if w.id != target {
				kept = append(kept, w)
			}
		}
		f.wins = kept
	}
	return res, nil
}

// writePrompt puts a prompt file in the checkout.
func (h *harness) writePrompt(rel, text string) {
	h.t.Helper()
	p := filepath.Join(h.root, "home/dev/todo-app", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) set(ts ...trigger.Trigger) { h.r.SetTriggers(ts) }

func (h *harness) last() *guestdv1.TriggerRun {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.runs) == 0 {
		h.t.Fatal("no run was reported")
	}
	return h.runs[len(h.runs)-1]
}

func basic(name string) trigger.Trigger {
	return trigger.Trigger{Name: name, Kind: "route", PromptPath: ".repose/triggers/" + name + ".md",
		Workdir: "checkout", Agent: "claude", TimeoutS: 3600, Concurrency: 1, Enabled: true}
}

// A delivery opens one window, with the prompt as the agent's own
// argument (I-780) and the payload as a file the session can read.
func TestADeliveryOpensOneWindowWithThePromptOnArgv(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "Read $REPOSE_PAYLOAD and apply if it fits")

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: "019b2c71-0000-7000-8000-000000000001",
		Source: triggerrun.SourceRoute, Payload: []byte(`{"id":"evt_1"}`),
		Headers: map[string]string{"X-GitHub-Delivery": "d1", "Repose-Webhook-URL": "https://hooks/x/tok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateWorking || res.Window != "t-apply" {
		t.Fatalf("result %+v, want working in t-apply", res)
	}
	var opened *sysdep.RunSpec
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			spec := c
			opened = &spec
		}
	}
	if opened == nil {
		t.Fatal("no window was opened")
	}
	cmd := opened.Argv[2]
	if !strings.Contains(cmd, "-n t-apply") {
		t.Errorf("the window is not named t-apply: %s", cmd)
	}
	// The prompt is a word on claude's own command line, not typed
	// (I-780): the window's shell reads the run's prompt file into that
	// word (I-1904), so tmux starts claude, `--` and the prompt.
	file := h.promptFile("apply", "019b2c71-0000-7000-8000-000000000001")
	prompt, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(prompt), "Read $REPOSE_PAYLOAD and apply if it fits\n\n") {
		t.Errorf("the run's prompt file holds %q (%v)", prompt, err)
	}
	if want, _ := runStart("claude", string(prompt), file); !strings.HasSuffix(cmd, want) {
		t.Errorf("the window does not start claude on the run's prompt file:\n got %s\nwant suffix %s", cmd, want)
	}
	// And nothing is typed into a pane: no send-keys anywhere.
	for _, c := range h.runner.Calls() {
		if strings.Contains(strings.Join(c.Argv, " "), "send-keys") {
			t.Error("the runner typed the prompt into a pane, which submits 1 in 10 (I-780)")
		}
	}
	if opened.User != "dev" {
		t.Errorf("the window was opened as %q, want dev", opened.User)
	}
	// The window's own environment, on `new-window -e`, and not the
	// environment of the command that runs tmux: a tmux window inherits
	// the server's environment, not the client's, so the first version
	// of this assertion passed while the agent said "REPOSE_PAYLOAD
	// isn't set in this shell" on a real machine.
	for _, want := range []string{
		"-e 'REPOSE_TRIGGER=apply'",
		"-e 'REPOSE_RUN=019b2c71-0000-7000-8000-000000000001'",
		"-e 'REPOSE_SOURCE=route'",
		"-e 'REPOSE_PAYLOAD=" + h.root + "/home/dev/.repose/triggers/apply/runs/019b2c71-0000-7000-8000-000000000001/payload'",
		"-e 'REPOSE_PAYLOAD_HEADERS=",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the window is opened without %s:\n%s", want, cmd)
		}
	}
	// And every -e comes before the command, where tmux reads it. Only
	// the tmux part: the trust script before it has a `jq -e` of its own.
	tmuxLine := cmd[strings.Index(cmd, "tmux new-window"):]
	if i, j := strings.LastIndex(tmuxLine, " -e "), strings.Index(tmuxLine, " -d "); i > j {
		t.Errorf("an -e after the -d command word:\n%s", tmuxLine)
	}
	// The payload and its headers are files in the machine.
	dir := filepath.Join(h.root, "home/dev/.repose/triggers/apply/runs/019b2c71-0000-7000-8000-000000000001")
	if b, err := os.ReadFile(filepath.Join(dir, "payload")); err != nil || string(b) != `{"id":"evt_1"}` {
		t.Errorf("payload file: %q %v", b, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "headers.json"))
	if err != nil {
		t.Fatalf("headers file: %v", err)
	}
	var headers map[string]string
	if err := json.Unmarshal(b, &headers); err != nil {
		t.Fatal(err)
	}
	if headers["x-github-delivery"] != "d1" {
		t.Errorf("the provider's header is missing: %v", headers)
	}
	// Never the one that carries the route's token: a file an agent
	// reads is no place for a credential that fires the trigger.
	for k := range headers {
		if strings.EqualFold(k, "repose-webhook-url") {
			t.Error("headers.json carries Repose-Webhook-URL, which is the route's token")
		}
	}
	if got := h.last(); got.State != triggerrun.StateWorking || got.Window != "t-apply" {
		t.Errorf("reported %+v", got)
	}
}

// The dedupe window is a file on the volume, so a provider's retry after
// a reboot is still a duplicate (I-1254).
func TestDedupeSkipsARetryAndSurvivesARestart(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	tr.Dedupe = "header:X-GitHub-Delivery"
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "do it")

	req := func(id, delivery string) trigger.Request {
		return trigger.Request{Trigger: "apply", RunID: id, Source: triggerrun.SourceRoute,
			Headers: map[string]string{"X-GitHub-Delivery": delivery}}
	}
	if res, err := h.r.Start(context.Background(), req("r1", "d1")); err != nil || res.State != triggerrun.StateWorking {
		t.Fatalf("first delivery: %+v %v", res, err)
	}
	// The same delivery again, with the concurrency slot free.
	h.ag.state, h.ag.present = "idle", true
	h.setWindows("t-apply")
	h.r.SetTriggers([]trigger.Trigger{tr}) // the api re-sends the set
	res, err := h.r.Start(context.Background(), req("r2", "d1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateSkipped || res.Reason != triggerrun.ReasonDuplicate {
		t.Fatalf("a retry of one delivery is %+v, want skipped/duplicate", res)
	}
	// A new runner over the same home is a guestd restart: the window is
	// still remembered.
	h2 := trigger.New(sysdep.Paths{Root: h.root}, h.tmux, h.ag,
		func() trigger.Project { return trigger.Project{Slug: "todo-app"} },
		func(*guestdv1.TriggerRun) {}, slog.New(slog.DiscardHandler), func() time.Time { return h.now })
	h2.SetTriggers([]trigger.Trigger{tr})
	res, err = h2.Start(context.Background(), req("r3", "d1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateSkipped || res.Reason != triggerrun.ReasonDuplicate {
		t.Fatalf("after a restart the retry is %+v, want skipped/duplicate", res)
	}
}

// A gate's non-zero exit skips the run, and its own last line of stderr
// is the reason the owner reads. The payload reaches it on stdin.
func TestAGateRefusesAnEventAndSaysWhy(t *testing.T) {
	h := newHarness(t)
	tr := basic("deploy")
	tr.Gate = "./verify.sh"
	h.set(tr)
	h.writePrompt(".repose/triggers/deploy.md", "deploy")
	h.runner.Match["verify.sh"] = sysdep.RunResult{ExitCode: 1, Stderr: []byte("checking\nno signature header\n")}

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "deploy", RunID: "r1", Source: triggerrun.SourceRoute, Payload: []byte("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateSkipped {
		t.Fatalf("a gated event is %+v, want skipped", res)
	}
	if res.Reason != triggerrun.GateReason("no signature header") {
		t.Errorf("the reason is %q, want the gate's last line", res.Reason)
	}
	// And no window was opened.
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			t.Error("a gated event opened a window")
		}
	}
	// The gate saw the payload on stdin and ran as dev.
	var gate *sysdep.RunSpec
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "verify.sh") {
			spec := c
			gate = &spec
		}
	}
	if gate == nil {
		t.Fatal("the gate did not run")
	}
	if string(gate.Stdin) != "{}" {
		t.Errorf("the gate's stdin is %q, want the payload", gate.Stdin)
	}
	if gate.User != "dev" {
		t.Errorf("the gate ran as %q, want dev", gate.User)
	}
	// Its whole output is in the run's directory, where
	// guest-conventions.md says it is: the row carries the last line
	// only, and `fire --dry-run` is a loop a gate is written in.
	b, err := os.ReadFile(filepath.Join(h.root, "home/dev/.repose/triggers/deploy/runs/r1/gate.err"))
	if err != nil {
		t.Fatalf("gate.err: %v", err)
	}
	if !strings.Contains(string(b), "checking") {
		t.Errorf("gate.err holds %q, want the gate's own output", b)
	}
}

// `--dry-run` runs the gate and starts no agent, which is how a gate
// gets written.
func TestADryRunRunsTheGateAndStartsNoAgent(t *testing.T) {
	h := newHarness(t)
	tr := basic("deploy")
	tr.Gate = "true"
	h.set(tr)
	h.writePrompt(".repose/triggers/deploy.md", "deploy")

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "deploy", RunID: "r1", Source: triggerrun.SourceHand, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateSkipped || res.Reason != triggerrun.ReasonDryRun {
		t.Fatalf("a dry run is %+v, want skipped/dry_run", res)
	}
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			t.Error("a dry run opened a window")
		}
	}
}

// Admission, in the order of §7: a trigger that is off takes no event
// but still takes a hand fire; the concurrency limit skips; a missing
// prompt fails and says so rather than firing every morning in silence.
func TestAdmissionRefusals(t *testing.T) {
	h := newHarness(t)
	off := basic("sweep")
	off.Enabled = false
	h.set(off)
	h.writePrompt(".repose/triggers/sweep.md", "sweep")

	res, _ := h.r.Start(context.Background(), trigger.Request{Trigger: "sweep", RunID: "r1", Source: triggerrun.SourceRoute})
	if res.State != triggerrun.StateSkipped || res.Reason != triggerrun.ReasonOff {
		t.Errorf("an event on a trigger that is off is %+v, want skipped/off", res)
	}
	// `off` shuts the doors; a fire is the owner asking.
	res, _ = h.r.Start(context.Background(), trigger.Request{Trigger: "sweep", RunID: "r2", Source: triggerrun.SourceHand})
	if res.State != triggerrun.StateWorking {
		t.Errorf("a hand fire of a trigger that is off is %+v, want working", res)
	}
	// Its slot is taken now.
	res, _ = h.r.Start(context.Background(), trigger.Request{Trigger: "sweep", RunID: "r3", Source: triggerrun.SourceHand})
	if res.State != triggerrun.StateSkipped || res.Reason != triggerrun.ReasonConcurrency {
		t.Errorf("a second run at the limit is %+v, want skipped/concurrency", res)
	}
	// A prompt file that is not there.
	gone := basic("gone")
	h.set(gone)
	res, _ = h.r.Start(context.Background(), trigger.Request{Trigger: "gone", RunID: "r4", Source: triggerrun.SourceClock})
	if res.State != triggerrun.StateFailed || res.Reason != triggerrun.ReasonPromptMissing {
		t.Errorf("a missing prompt is %+v, want failed/prompt_missing", res)
	}
	// A trigger this guest does not know is an api that has not re-sent
	// its set.
	if _, err := h.r.Start(context.Background(), trigger.Request{Trigger: "nope", RunID: "r5"}); err == nil {
		t.Error("an unknown trigger was accepted")
	}
}

// A fire the api sent twice is one run and one agent: the run's id is
// the command's id, so a re-send after a reconnect lands on the same
// row (I-1252).
func TestARepeatedFireStartsNoSecondAgent(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	req := trigger.Request{Trigger: "apply", RunID: "r1", Source: triggerrun.SourceClock}
	if _, err := h.r.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	windows := 0
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			windows++
		}
	}
	if _, err := h.r.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	after := 0
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			after++
		}
	}
	if after != windows {
		t.Errorf("a repeated fire opened %d windows, want the first one alone", after-windows+1)
	}
}

// The supervisor ends a run when the agent's turn ends, and the run's
// clock stops while a question it asked is waiting: a `repose-ask` at
// 02:00 must not be killed by the timeout (I-1256).
func TestTheSupervisorEndsARunAndWaitsForAQuestion(t *testing.T) {
	h := newHarness(t)
	tr := basic("triage")
	tr.TimeoutS = 60
	h.set(tr)
	h.writePrompt(".repose/triggers/triage.md", "triage")
	if _, err := h.r.Start(context.Background(), trigger.Request{Trigger: "triage", RunID: "r1", Source: triggerrun.SourceClock}); err != nil {
		t.Fatal(err)
	}
	h.setWindows("t-triage")

	// Working, and a question is pending: hours pass and the run lives.
	h.ag.state, h.ag.present, h.ag.question = "needs_input", true, true
	for range 5 {
		h.now = h.now.Add(time.Hour)
		h.r.Sweep(context.Background())
	}
	if got := h.last(); got.State != triggerrun.StateWorking {
		t.Fatalf("a run waiting for an answer ended as %q/%q", got.State, got.Reason)
	}

	// The owner answers and the agent reports its own words; the next
	// pass ends the run as done with those words.
	h.ag.question = false
	h.r.OnAgentEvent("t-triage", "agent_done", "12 issues triaged, 2 need you", "", "")
	h.ag.state = "idle"
	h.now = h.now.Add(time.Minute)
	h.r.Sweep(context.Background())
	got := h.last()
	if got.State != triggerrun.StateDone {
		t.Fatalf("the run ended as %q/%q, want done", got.State, got.Reason)
	}
	if got.Summary != "12 issues triaged, 2 need you" {
		t.Errorf("the summary is %q, want the agent's own words", got.Summary)
	}
}

// A run past its timeout is killed, and only its own window: killing the
// server would take every agent on the machine.
func TestATimeoutKillsThatWindowAndNoOther(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	tr.TimeoutS = 60
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "go")
	if _, err := h.r.Start(context.Background(), trigger.Request{Trigger: "apply", RunID: "r1", Source: triggerrun.SourceClock}); err != nil {
		t.Fatal(err)
	}
	h.setWindows("t-apply")
	h.ag.state, h.ag.present = "working", true
	// Two passes with time working between them, past the minute.
	for range 2 {
		h.now = h.now.Add(90 * time.Second)
		h.r.Sweep(context.Background())
	}
	if got := h.last(); got.State != triggerrun.StateTimeout || got.Reason != triggerrun.ReasonTimeout {
		t.Fatalf("the run is %q/%q, want timeout", got.State, got.Reason)
	}
	var killed []string
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 1 && c.Argv[0] == "tmux" && c.Argv[1] == "kill-window" {
			killed = append(killed, c.Argv[len(c.Argv)-1])
		}
		if len(c.Argv) > 1 && c.Argv[1] == "kill-server" {
			t.Fatal("the timeout killed the tmux server, which takes every agent with it")
		}
	}
	// By the window's id, never by its name (I-1941).
	if len(killed) != 1 || killed[0] != "@2" {
		t.Errorf("killed %v, want @2 (t-apply) alone", killed)
	}
}

// guestd restarting does not touch tmux, so a run whose window is alive
// keeps working and only a run with no window ends (I-1256).
func TestReconcileKeepsALiveRunAndEndsALostOne(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"), basic("sweep"))
	h.writePrompt(".repose/triggers/apply.md", "a")
	h.writePrompt(".repose/triggers/sweep.md", "s")
	for name, id := range map[string]string{"apply": "r1", "sweep": "r2"} {
		if _, err := h.r.Start(context.Background(), trigger.Request{Trigger: name, RunID: id, Source: triggerrun.SourceClock}); err != nil {
			t.Fatal(err)
		}
	}
	// A new runner over the same /run is the restart. Only t-apply's
	// window survived.
	var reported []*guestdv1.TriggerRun
	h2 := trigger.New(sysdep.Paths{Root: h.root}, h.tmux, h.ag,
		func() trigger.Project { return trigger.Project{Slug: "todo-app"} },
		func(n *guestdv1.TriggerRun) { reported = append(reported, n) },
		slog.New(slog.DiscardHandler), func() time.Time { return h.now })
	h.setWindows("t-apply")
	h2.Reconcile(context.Background())

	states := map[string]string{}
	for _, n := range reported {
		states[n.GetRunId()] = n.GetState() + "/" + n.GetReason()
	}
	if states["r1"] != triggerrun.StateWorking+"/" {
		t.Errorf("the run whose window is alive is %q, want working", states["r1"])
	}
	if states["r2"] != triggerrun.StateFailed+"/"+triggerrun.ReasonGuestRestart {
		t.Errorf("the run whose window is gone is %q, want failed/guest_restart", states["r2"])
	}
}

// The receiver answers the edge, not the provider's world: 202 when the
// event is admitted, 200 with the reason when admission dropped it, 404
// for a trigger that is not there, and it never waits for the agent.
func TestTheReceiverAnswersTheEdge(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "go")
	srv := httptest.NewServer(http.HandlerFunc(h.r.HandleForTest))
	defer srv.Close()

	post := func(path string, body string) (int, string) {
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, _ := post("/t/apply", `{"id":1}`); code != http.StatusAccepted {
		t.Errorf("an admitted event answered %d, want 202", code)
	}
	// The slot is taken, so the next one is dropped with its reason.
	code, body := post("/t/apply", `{"id":2}`)
	if code != http.StatusOK || !strings.Contains(body, triggerrun.ReasonConcurrency) {
		t.Errorf("a dropped event answered %d %q", code, body)
	}
	if code, _ := post("/t/nope", ""); code != http.StatusNotFound {
		t.Errorf("an unknown trigger answered %d, want 404", code)
	}
	if code, _ := post("/t/apply", strings.Repeat("x", trigger.PayloadCap+1)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over the cap answered %d, want 413", code)
	}
}

// Two deliveries that arrive together take one slot and one window
// name. The first version checked the limit, then wrote the payload,
// then ran a gate of up to ten seconds, and only then registered the
// run: both passed `concurrency: 1` and both opened `t-apply`.
func TestTwoDeliveriesAtOnceTakeOneSlotAndOneName(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	tr.Concurrency = 1
	tr.Gate = "slow-gate"
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "go")
	// The gate admits, slowly, which is where the window was.
	h.runner.Match["slow-gate"] = sysdep.RunResult{ExitCode: 0}

	type got struct {
		res trigger.Result
		err error
	}
	out := make(chan got, 2)
	for i := range 2 {
		go func(i int) {
			res, err := h.r.Start(context.Background(), trigger.Request{
				Trigger: "apply", RunID: "r" + string(rune('1'+i)), Source: triggerrun.SourceRoute,
				Payload: []byte("{}"),
			})
			out <- got{res, err}
		}(i)
	}
	working, skipped := 0, 0
	for range 2 {
		g := <-out
		if g.err != nil {
			t.Fatal(g.err)
		}
		switch g.res.State {
		case triggerrun.StateWorking:
			working++
		case triggerrun.StateSkipped:
			skipped++
			if g.res.Reason != triggerrun.ReasonConcurrency {
				t.Errorf("the second delivery is %q, want concurrency", g.res.Reason)
			}
		}
	}
	if working != 1 || skipped != 1 {
		t.Fatalf("%d working and %d skipped, want one of each", working, skipped)
	}
	var windows []string
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			windows = append(windows, c.Argv[2])
		}
	}
	if len(windows) != 1 {
		t.Fatalf("%d windows opened for one slot", len(windows))
	}
}

// A run that ends with no summary is still done: the state is the
// machine's and the words are the agent's (I-688). The first version
// read "no summary" as "no agent" and failed, notified and alarmed the
// owner for every quiet run.
func TestARunThatSaidNothingIsStillDone(t *testing.T) {
	h := newHarness(t)
	h.set(basic("sweep"))
	h.writePrompt(".repose/triggers/sweep.md", "sweep")
	if _, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "sweep", RunID: "r1", Source: triggerrun.SourceClock,
	}); err != nil {
		t.Fatal(err)
	}
	h.setWindows("t-sweep")
	h.ag.state, h.ag.present = "working", true
	h.now = h.now.Add(time.Second)
	h.r.Sweep(context.Background())
	// The agent finishes and exits without saying anything; its window's
	// shell is what is left. A window that went while its agent read
	// working is window_lost (I-1941, TestAWindowLostMidWorkFails).
	h.ag.present = false
	h.now = h.now.Add(time.Second)
	h.r.Sweep(context.Background())
	got := h.last()
	if got.State != triggerrun.StateDone {
		t.Fatalf("a quiet run ended %q/%q, want done", got.State, got.Reason)
	}
	if got.Summary != "" {
		t.Errorf("summary %q, want none", got.Summary)
	}
}

// A gated event is not remembered as seen: it paid for nothing, so the
// provider's retry of it is gated again rather than read as a duplicate.
func TestAGatedEventIsNotADuplicateNextTime(t *testing.T) {
	h := newHarness(t)
	tr := basic("deploy")
	tr.Gate = "verify.sh"
	tr.Dedupe = "header:X-Delivery"
	h.set(tr)
	h.writePrompt(".repose/triggers/deploy.md", "deploy")
	h.runner.Match["verify.sh"] = sysdep.RunResult{ExitCode: 1, Stderr: []byte("no signature\n")}

	req := func(id string) trigger.Request {
		return trigger.Request{Trigger: "deploy", RunID: id, Source: triggerrun.SourceRoute,
			Headers: map[string]string{"X-Delivery": "d1"}, Payload: []byte("{}")}
	}
	if res, _ := h.r.Start(context.Background(), req("r1")); res.State != triggerrun.StateSkipped {
		t.Fatalf("the gated event is %+v", res)
	}
	// The gate is fixed and the provider retries the same delivery.
	h.runner.Match["verify.sh"] = sysdep.RunResult{ExitCode: 0}
	res, err := h.r.Start(context.Background(), req("r2"))
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateWorking {
		t.Fatalf("the retry of a gated event is %+v, want working: a gated event paid for nothing", res)
	}
}

// The set is the api's state and the receiver answers 404 without it, so
// a guestd that restarts reads back the set it was last sent. Without
// this every delivery after a guestd restart was a 404 the edge reports
// as `route_gone` — "the route was removed" — about a route that is
// still there, and every scheduled fire failed the same way, until the
// next start of the machine.
func TestTheSetSurvivesAGuestdRestart(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"), basic("triage"))

	// A second runner over the same volume is the restarted guestd.
	next := newHarnessAt(t, h.root)
	if _, ok := next.r.Get("apply"); ok {
		t.Fatal("the set was there before Load, so this test proves nothing")
	}
	next.r.Load()
	for _, name := range []string{"apply", "triage"} {
		if _, ok := next.r.Get(name); !ok {
			t.Errorf("%s was lost by the restart, so its deliveries are 404s", name)
		}
	}
	// A set emptied by the api does not come back from the volume.
	h.set()
	last := newHarnessAt(t, h.root)
	last.r.Load()
	if _, ok := last.r.Get("apply"); ok {
		t.Error("a trigger the user removed came back after a restart")
	}
}

// A run on a herdr project is refused with the reason that says so. The
// runner opens a tmux window, and a herdr machine has no tmux session,
// so `tmux new-window` failed and the run was reported `no_agent` — "the
// agent is not installed on this machine" — which is not what happened.
func TestAHerdrMachineRefusesTheFireAndSaysWhy(t *testing.T) {
	h := newHarness(t)
	h.mux = "herdr"
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: "r1", Source: triggerrun.SourceRoute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateSkipped || res.Reason != triggerrun.ReasonHerdr {
		t.Fatalf("a herdr machine answered %q/%q, want skipped/herdr", res.State, res.Reason)
	}
	for _, c := range h.runner.Calls() {
		if strings.Contains(strings.Join(c.Argv, " "), "new-window") {
			t.Error("it tried to open a tmux window on a herdr machine")
		}
	}
}

// A prompt-hooked agent reads `idle` until its first hook, so the
// seconds between its window opening and it taking the prompt look
// exactly like a finished turn. The supervisor ticks every five seconds:
// without the settle grace a run was reported `done`, with no summary,
// while its agent was still starting — and `--stop-after` then stopped
// the machine under it.
func TestARunIsNotDoneBeforeItsAgentStarts(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	if _, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: "r1", Source: triggerrun.SourceRoute,
	}); err != nil {
		t.Fatal(err)
	}
	h.setWindows("t-apply")

	// Claude is in the window and has sent no hook yet.
	h.ag.state, h.ag.present = "idle", true
	for range 6 {
		h.now = h.now.Add(5 * time.Second)
		h.r.Sweep(context.Background())
	}
	if got := h.last(); got.State != triggerrun.StateWorking {
		t.Fatalf("a run whose agent had not started yet ended as %q/%q", got.State, got.Reason)
	}

	// Its first hook arrives, it works, and the turn ends: that idle is
	// the real one.
	h.ag.state = "working"
	h.now = h.now.Add(5 * time.Second)
	h.r.Sweep(context.Background())
	h.ag.state = "idle"
	h.now = h.now.Add(5 * time.Second)
	h.r.Sweep(context.Background())
	if got := h.last(); got.State != triggerrun.StateDone {
		t.Fatalf("the finished turn did not end the run: %q/%q", got.State, got.Reason)
	}
}

// An agent that never starts at all does end, so a run is not open for
// ever: past the settle grace the supervisor believes the idle it reads.
func TestAnAgentThatNeverStartsEndsPastTheGrace(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	if _, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: "r1", Source: triggerrun.SourceRoute,
	}); err != nil {
		t.Fatal(err)
	}
	h.setWindows("t-apply")
	h.ag.state, h.ag.present = "idle", true
	h.now = h.now.Add(trigger.SettleGrace + time.Second)
	h.r.Sweep(context.Background())
	if got := h.last(); !triggerrun.Terminal(got.State) {
		t.Fatalf("the run is still %q past the settle grace", got.State)
	}
}

// Two sets at once: hostd sends one on a start and another when a
// restarted guestd says Ready, so the write to the volume has to be
// serialised with the map. An unsynchronised save could rename the
// older set in last, or tear the file between the two, which is the
// failure keeping it on the volume exists to prevent. Run with -race.
func TestTwoSetsAtOnceLeaveOneWholeFile(t *testing.T) {
	h := newHarness(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				h.r.SetTriggers([]trigger.Trigger{basic("apply"), basic("triage")})
				return
			}
			h.r.SetTriggers([]trigger.Trigger{basic("apply"), basic("triage"), basic("sweep")})
		}()
	}
	wg.Wait()

	next := newHarnessAt(t, h.root)
	next.r.Load()
	// Whichever of the two sets landed last, the file is one of them
	// whole: `apply` and `triage` are in both.
	for _, name := range []string{"apply", "triage"} {
		if _, ok := next.r.Get(name); !ok {
			t.Errorf("%s is missing, so the kept set was torn", name)
		}
	}
	// And no temp file is left behind for a Load to trip over.
	entries, err := os.ReadDir(filepath.Dir(next.r.SetPathForTest()))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".trigger-set-") {
			t.Errorf("a temp file was left behind: %s", e.Name())
		}
	}
}

// Every directory the runner makes under dev's home belongs to dev.
// guestd runs as root, and plain MkdirAll left ~/.repose/triggers
// root-owned 0700: the agent could not read its own payload through it,
// and `repose triggers fire --payload`, which writes over SSH as dev,
// failed with "mkdir: cannot create directory '.repose/triggers':
// Permission denied" on the first live run.
func TestEveryDirectoryUnderTheHomeIsDevs(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	owned := map[string]bool{}
	h.r.SetChownForTest(func(name string, uid, gid int) error {
		mu.Lock()
		defer mu.Unlock()
		owned[name] = true
		return nil
	})
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	if _, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: "r1", Source: triggerrun.SourceRoute,
		Payload: []byte(`{"id":"evt_1"}`),
	}); err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(h.root, "home/dev")
	for _, rel := range []string{
		".repose",
		".repose/triggers",
		".repose/triggers/apply",
		".repose/triggers/apply/runs",
		".repose/triggers/apply/runs/r1",
	} {
		p := filepath.Join(home, rel)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was not made: %v", rel, err)
			continue
		}
		mu.Lock()
		got := owned[p]
		mu.Unlock()
		if !got {
			t.Errorf("%s was left to root, so dev cannot write or read through it", rel)
		}
	}
	// EnsureDirs does it before anything has run, which is what makes
	// `fire --payload` work on a machine whose triggers are all new.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "home/dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	next := newHarnessAt(t, root)
	var made []string
	next.r.SetChownForTest(func(name string, uid, gid int) error {
		made = append(made, name)
		return nil
	})
	next.r.EnsureDirs()
	if len(made) == 0 {
		t.Error("EnsureDirs gave nothing to dev")
	}
	if _, err := os.Stat(filepath.Join(next.root, "home/dev/.repose/triggers")); err != nil {
		t.Errorf("EnsureDirs did not make the trigger folder: %v", err)
	}
}

// A prompt written through the api is the file the next fire opens
// (DECISIONS I-1266). `repose triggers add -p` writes it over SSH as
// dev; a browser has none, so the api carries the text and guestd
// writes it here, under the trigger's own working directory and owned
// by dev through the same path a payload takes.
func TestAPromptWrittenThroughTheApiIsTheFileTheRunReads(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	owned := map[string]bool{}
	h.r.SetChownForTest(func(name string, uid, gid int) error {
		mu.Lock()
		defer mu.Unlock()
		owned[name] = true
		return nil
	})
	h.set(basic("apply"))

	const text = "Read $REPOSE_PAYLOAD and apply if it fits"
	if err := h.r.WritePrompt("apply", "checkout", ".repose/triggers/apply.md", []byte(text)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.root, "home/dev/todo-app/.repose/triggers/apply.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the prompt was not written: %v", err)
	}
	if string(b) != text {
		t.Errorf("the file holds %q", b)
	}
	// Every directory it made is dev's: guestd is root, and a root-owned
	// folder is what the first live run found (2026-11-17).
	mu.Lock()
	gotDir := owned[filepath.Join(h.root, "home/dev/todo-app/.repose/triggers")]
	mu.Unlock()
	if !gotDir {
		t.Error("the prompt's folder was left to root, so dev cannot write through it")
	}

	// And the run reads exactly that file, with no prompt file put there
	// by the test.
	if _, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: "r1", Source: triggerrun.SourceRoute,
		Payload: []byte(`{"id":"evt_1"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(h.promptFile("apply", "r1")); err != nil || !strings.HasPrefix(string(b), text+"\n\n") {
		t.Errorf("the agent did not start on the written prompt: %q (%v)", b, err)
	}

	// A worktree's prompt goes under that worktree, as the runner reads
	// it; and the refusals are the runner's own caps.
	if err := h.r.WritePrompt("apply", "worktree-2", "notes.md", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.root, "home/dev/todo-app-worktree-2/notes.md")); err != nil {
		t.Errorf("a worktree's prompt is not under the worktree: %v", err)
	}
	for _, bad := range []struct {
		why                 string
		name, workdir, path string
		text                []byte
	}{
		{"no name", "", "checkout", "p.md", []byte("x")},
		{"no path", "apply", "checkout", "", []byte("x")},
		{"nothing to write", "apply", "checkout", "p.md", nil},
		{"over the cap", "apply", "checkout", "p.md", []byte(strings.Repeat("x", trigger.PromptCap+1))},
	} {
		if err := h.r.WritePrompt(bad.name, bad.workdir, bad.path, bad.text); err == nil {
			t.Errorf("%s was accepted", bad.why)
		}
	}
}

// windowCmd is the shell line the run's window was opened with.
func (h *harness) windowCmd() string {
	h.t.Helper()
	var cmd string
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			cmd = c.Argv[2]
		}
	}
	if cmd == "" {
		h.t.Fatal("no window was opened")
	}
	return cmd
}

// I-1896: a run that has an event tells its agent so. The prompt is the
// user's file, then EventNote naming the payload and headers files, on
// every agent's own command line; the event's bytes and its headers'
// values never are. A clock run's prompt is the file alone.
func TestARunWithAnEventTellsTheAgentWhereItIs(t *testing.T) {
	const text = "Pick up the first responder skill and run it on this alert"
	const body = `{"alert":"disk_full_marker"}`
	for _, agent := range []string{"claude", "codex", "opencode", "pi", "agy", "gemini"} {
		t.Run(agent, func(t *testing.T) {
			h := newHarness(t)
			tr := basic("triage")
			tr.Agent = agent
			h.set(tr)
			h.writePrompt(".repose/triggers/triage.md", text)
			const run = "019b2c71-0000-7000-8000-0000000000a1"
			res, err := h.r.Start(context.Background(), trigger.Request{
				Trigger: "triage", RunID: run, Source: triggerrun.SourceRoute,
				Payload: []byte(body), Headers: map[string]string{"X-Grafana-Signature": "sig_marker"},
			})
			if err != nil || res.State != triggerrun.StateWorking {
				t.Fatalf("Start = %+v, %v", res, err)
			}
			dir := filepath.Join(h.root, "home/dev/.repose/triggers/triage/runs", run)
			note := trigger.EventNote(filepath.Join(dir, "payload"), filepath.Join(dir, "headers.json"))
			if !strings.Contains(note, filepath.Join(dir, "payload")) || !strings.Contains(note, filepath.Join(dir, "headers.json")) {
				t.Fatalf("the note does not name both files: %q", note)
			}
			cmd, file := h.windowCmd(), h.promptFile("triage", run)
			got, _ := os.ReadFile(file)
			if string(got) != text+"\n\n"+note {
				t.Errorf("the agent's prompt is not the file then the note:\n got %q", got)
			}
			if want, _ := runStart(agent, string(got), file); !strings.HasSuffix(cmd, want) {
				t.Errorf("the window does not start %s on the run's prompt file:\n got %s\nwant suffix %s", agent, cmd, want)
			}
			for _, never := range []string{"disk_full_marker", "sig_marker"} {
				if strings.Contains(cmd, never) || strings.Contains(string(got), never) {
					t.Errorf("the window's command or prompt carries the event's own bytes (%s)", never)
				}
			}
		})
	}
}

func TestARunWithNoEventGetsThePromptAlone(t *testing.T) {
	const text = "Summarise yesterday's merged pull requests"
	for _, src := range []string{triggerrun.SourceClock, triggerrun.SourceHand} {
		t.Run(src, func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("daily"))
			h.writePrompt(".repose/triggers/daily.md", text)
			const run = "019b2c71-0000-7000-8000-0000000000a2"
			if _, err := h.r.Start(context.Background(), trigger.Request{
				Trigger: "daily", RunID: run, Source: src,
			}); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(h.promptFile("daily", run)); string(got) != text {
				t.Errorf("a run with no event changed the prompt: %q", got)
			}
			if cmd, want := h.windowCmd(), h.startFromFile("claude", "daily", run); !strings.HasSuffix(cmd, want) {
				t.Errorf("got %s\nwant suffix %s", cmd, want)
			}
		})
	}
}

// A hand fire with --payload names the payload file, and no headers
// file, since there was no delivery.
func TestAHandFireWithAPayloadNamesOnlyThePayload(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "apply")
	const run = "019b2c71-0000-7000-8000-0000000000a3"
	if _, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "apply", RunID: run, Source: triggerrun.SourceHand, Payload: []byte("x"),
	}); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(h.root, "home/dev/.repose/triggers/apply/runs", run, "payload")
	note := trigger.EventNote(payload, "")
	if note == "" || strings.Contains(note, "headers.json") {
		t.Fatalf("note = %q", note)
	}
	if got, _ := os.ReadFile(h.promptFile("apply", run)); string(got) != "apply\n\n"+note {
		t.Errorf("the prompt is %q", got)
	}
	if cmd, want := h.windowCmd(), h.startFromFile("claude", "apply", run); !strings.HasSuffix(cmd, want) {
		t.Errorf("got %s\nwant suffix %s", cmd, want)
	}
	if trigger.EventNote("", "") != "" {
		t.Error("a run with no event files has a note")
	}
}

// I-1898: a duplicate names the run that first let its event in, and
// carries the event's dedupe key, so a surface can say "same event as run
// X" and replay X's payload. The link is kept with the key on the volume,
// so it survives a guestd restart as the key does.
func TestADuplicateNamesTheRunThatLetItIn(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	tr.Dedupe = "header:X-GitHub-Delivery"
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "do it")
	req := func(id, delivery string) trigger.Request {
		return trigger.Request{Trigger: "apply", RunID: id, Source: triggerrun.SourceRoute,
			Headers: map[string]string{"X-GitHub-Delivery": delivery}}
	}
	const first = "019b2c71-0000-7000-8000-0000000000d1"
	if res, err := h.r.Start(context.Background(), req(first, "d1")); err != nil || res.State != triggerrun.StateWorking {
		t.Fatalf("first delivery: %+v %v", res, err)
	}
	h.ag.state, h.ag.present = "idle", true
	h.setWindows("t-apply")
	h.r.SetTriggers([]trigger.Trigger{tr})
	if res, _ := h.r.Start(context.Background(), req("019b2c71-0000-7000-8000-0000000000d2", "d1")); res.Reason != triggerrun.ReasonDuplicate {
		t.Fatalf("the retry is %+v, want skipped/duplicate", res)
	}
	got := h.last()
	if got.GetDuplicateOf() != first || got.GetDedupeKey() != "d1" {
		t.Errorf("the duplicate reported duplicate_of %q and dedupe_key %q, want %q and d1", got.GetDuplicateOf(), got.GetDedupeKey(), first)
	}

	// A restarted guestd reads the link back off the volume.
	var after []*guestdv1.TriggerRun
	h2 := trigger.New(sysdep.Paths{Root: h.root}, h.tmux, h.ag,
		func() trigger.Project { return trigger.Project{Slug: "todo-app"} },
		func(n *guestdv1.TriggerRun) { after = append(after, n) }, slog.New(slog.DiscardHandler), func() time.Time { return h.now })
	h2.SetTriggers([]trigger.Trigger{tr})
	if res, _ := h2.Start(context.Background(), req("019b2c71-0000-7000-8000-0000000000d3", "d1")); res.Reason != triggerrun.ReasonDuplicate {
		t.Fatalf("after a restart the retry is %+v, want skipped/duplicate", res)
	}
	if len(after) == 0 || after[len(after)-1].GetDuplicateOf() != first {
		t.Errorf("after a restart the duplicate does not name %s: %+v", first, after)
	}
}

// A key remembered by a guestd from before I-1898 has no run with it: the
// event is still a duplicate, and says of nothing.
func TestASeenLineFromAnOlderGuestdStillDedupes(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	tr.Dedupe = "header:X-GitHub-Delivery"
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "do it")
	dir := filepath.Join(h.root, "home/dev/.repose/triggers/apply")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := strconv.FormatInt(h.now.Add(-time.Hour).Unix(), 10) + " d 1\n"
	if err := os.WriteFile(filepath.Join(dir, "seen"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	res, _ := h.r.Start(context.Background(), trigger.Request{Trigger: "apply", RunID: "019b2c71-0000-7000-8000-0000000000d4",
		Source: triggerrun.SourceRoute, Headers: map[string]string{"X-GitHub-Delivery": "d 1"}})
	if res.Reason != triggerrun.ReasonDuplicate {
		t.Fatalf("an older guestd's key is %+v, want skipped/duplicate", res)
	}
	if got := h.last(); got.GetDuplicateOf() != "" || got.GetDedupeKey() != "d 1" {
		t.Errorf("reported duplicate_of %q, dedupe_key %q", got.GetDuplicateOf(), got.GetDedupeKey())
	}
}

// A key is the provider's bytes: a JSON id holding a newline or a space
// is still one key, and its retry is still a duplicate.
func TestAnyKeyRoundTripsThroughTheSeenFile(t *testing.T) {
	for _, key := range []string{"evt 1", "line\nbreak", "tab\there", `quote"d`} {
		t.Run(strconv.Quote(key), func(t *testing.T) {
			h := newHarness(t)
			tr := basic("apply")
			tr.Dedupe = "json:id"
			h.set(tr)
			h.writePrompt(".repose/triggers/apply.md", "do it")
			body, _ := json.Marshal(map[string]string{"id": key})
			const first = "019b2c71-0000-7000-8000-0000000000e1"
			if res, _ := h.r.Start(context.Background(), trigger.Request{Trigger: "apply", RunID: first,
				Source: triggerrun.SourceRoute, Payload: body}); res.State != triggerrun.StateWorking {
				t.Fatalf("first: %+v", res)
			}
			h.ag.state, h.ag.present = "idle", true
			h.setWindows("t-apply")
			h.r.SetTriggers([]trigger.Trigger{tr})
			res, _ := h.r.Start(context.Background(), trigger.Request{Trigger: "apply", RunID: "019b2c71-0000-7000-8000-0000000000e2",
				Source: triggerrun.SourceRoute, Payload: body})
			if res.Reason != triggerrun.ReasonDuplicate {
				t.Fatalf("the retry is %+v, want skipped/duplicate", res)
			}
			if got := h.last(); got.GetDuplicateOf() != first || got.GetDedupeKey() != key {
				t.Errorf("duplicate_of %q, dedupe_key %q", got.GetDuplicateOf(), got.GetDedupeKey())
			}
		})
	}
}

// §7.5: a skip at the concurrency limit carries the dedupe key it came
// in with, so a user can see which event was dropped.
func TestASkipCarriesTheEventsDedupeKey(t *testing.T) {
	h := newHarness(t)
	tr := basic("apply")
	tr.Dedupe = "header:X-GitHub-Delivery"
	h.set(tr)
	h.writePrompt(".repose/triggers/apply.md", "do it")
	req := func(id, delivery string) trigger.Request {
		return trigger.Request{Trigger: "apply", RunID: id, Source: triggerrun.SourceRoute,
			Headers: map[string]string{"X-GitHub-Delivery": delivery}}
	}
	if res, _ := h.r.Start(context.Background(), req("019b2c71-0000-7000-8000-0000000000f1", "d1")); res.State != triggerrun.StateWorking {
		t.Fatalf("first: %+v", res)
	}
	if res, _ := h.r.Start(context.Background(), req("019b2c71-0000-7000-8000-0000000000f2", "d2")); res.Reason != triggerrun.ReasonConcurrency {
		t.Fatalf("second: %+v, want skipped/concurrency", res)
	}
	if got := h.last(); got.GetDedupeKey() != "d2" || got.GetDuplicateOf() != "" {
		t.Errorf("the concurrency skip carries dedupe_key %q, duplicate_of %q; want d2 and none", got.GetDedupeKey(), got.GetDuplicateOf())
	}
}

// runStart is the command a run's window starts agent with: the prompt
// read from the run's file, in the run's own scope (I-1904, I-1941).
func runStart(agent, prompt, file string) (string, bool) {
	run := filepath.Base(filepath.Dir(file))
	return agentwindow.RunWindow{Binary: agent, Prompt: prompt, PromptFile: file, Scope: "repose-run-" + run}.Command()
}

// promptFile is the run's own copy of what its agent was started with.
func (h *harness) promptFile(trigger, run string) string {
	return filepath.Join(h.root, "home/dev/.repose/triggers", trigger, "runs", run, "prompt")
}

// startFromFile is the command a run's window starts agent with.
func (h *harness) startFromFile(agent, trigger, run string) string {
	h.t.Helper()
	b, err := os.ReadFile(h.promptFile(trigger, run))
	if err != nil {
		h.t.Fatalf("the run kept no prompt: %v", err)
	}
	cmd, ok := runStart(agent, string(b), h.promptFile(trigger, run))
	if !ok {
		h.t.Fatalf("%s has no file form for this prompt", agent)
	}
	return cmd
}

// I-1904: a prompt up to the 64 KB cap starts its agent. tmux takes a
// command of at most 16 KiB, so a prompt carried in the window's command
// failed past about 15 KB and the run ended no_agent. The run writes the
// prompt (and I-1896's note) into its own directory, dev's and 0600, and
// the window reads it from there: the command does not grow with it.
func TestALongPromptStartsFromTheRunsOwnFile(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	owned := map[string]bool{}
	h.r.SetChownForTest(func(name string, uid, gid int) error {
		mu.Lock()
		defer mu.Unlock()
		owned[name] = true
		return nil
	})
	h.set(basic("triage"))
	text := strings.Repeat("Read the alert, find the runbook; it's in the repo.\n", 1300)[:trigger.PromptCap-10]
	h.writePrompt(".repose/triggers/triage.md", text)
	const run = "019b2c71-0000-7000-8000-0000000000c1"
	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "triage", RunID: run, Source: triggerrun.SourceRoute, Payload: []byte(`{"a":1}`),
	})
	if err != nil || res.State != triggerrun.StateWorking {
		t.Fatalf("Start = %+v, %v", res, err)
	}
	file := h.promptFile("triage", run)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("the run kept no prompt file: %v", err)
	}
	dir := filepath.Dir(file)
	if want := strings.TrimSpace(text) + "\n\n" + trigger.EventNote(filepath.Join(dir, "payload"), ""); string(b) != want {
		t.Errorf("the prompt file holds %d bytes, want the prompt and the note (%d)", len(b), len(want))
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the prompt file's mode: %v %v", st, err)
	}
	// The file is chowned by WriteFileAtomic itself, which a test user
	// cannot do; the directory goes through mkdirDev's hook.
	mu.Lock()
	gotDir := owned[dir]
	mu.Unlock()
	if !gotDir {
		t.Error("the run's directory was left to root, so dev's window cannot read through it")
	}
	cmd := h.windowCmd()
	if len(cmd) > 8<<10 || strings.Contains(cmd, "Read the alert") {
		t.Errorf("the window's command carries the prompt (%d bytes)", len(cmd))
	}
	if !strings.Contains(cmd, file) {
		t.Errorf("the window does not read %s:\n%s", file, cmd)
	}
}

// A run whose prompt cannot be written starts no agent: the window would
// have nothing to read. It fails `error`, like a payload the disk refused,
// and opens no window.
func TestARunWhosePromptCannotBeWrittenOpensNoWindow(t *testing.T) {
	h := newHarness(t)
	h.set(basic("daily"))
	h.writePrompt(".repose/triggers/daily.md", "Summarise yesterday")
	// A file where the run directories go: nothing can be made under it.
	runs := filepath.Join(h.root, "home/dev/.repose/triggers/daily/runs")
	if err := os.MkdirAll(filepath.Dir(runs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "daily", RunID: "019b2c71-0000-7000-8000-0000000000c2", Source: triggerrun.SourceClock,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != triggerrun.StateFailed || res.Reason != triggerrun.ReasonError {
		t.Errorf("Start = %+v, want failed/error", res)
	}
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 2 && strings.Contains(c.Argv[2], "tmux new-window") {
			t.Error("a window was opened with no prompt to read")
		}
	}
}

// ENG-366: a run that ended leaves its window open, with the agent at its
// prompt. The next run takes another name, so `-t` picks one window and
// the supervisor reads the new run's agent, not the old one's. A window
// the user opened under the name counts the same.
func TestARunNeverTakesTheNameOfAnOpenWindow(t *testing.T) {
	h := newHarness(t)
	h.set(basic("live"))
	h.writePrompt(".repose/triggers/live.md", "go")
	ctx := context.Background()
	first, err := h.r.Start(ctx, trigger.Request{Trigger: "live", RunID: "r1", Source: triggerrun.SourceRoute})
	if err != nil || first.Window != "t-live" {
		t.Fatalf("first run: %+v %v", first, err)
	}
	h.setWindows("t-live")
	h.ag.state, h.ag.present = "idle", true
	h.r.OnAgentEvent("t-live", "completed", "", "", "")
	h.now = h.now.Add(10 * time.Second)
	h.r.Sweep(ctx)
	if got := h.last(); got.State != triggerrun.StateDone {
		t.Fatalf("first run is %q, want done", got.State)
	}
	// Its window is still open, and somebody is reading it, so the fire
	// keeps it (I-1941): the next run must not share the name.
	h.tmux.viewing = []string{h.tmux.id("t-live")}
	second, err := h.r.Start(ctx, trigger.Request{Trigger: "live", RunID: "r2", Source: triggerrun.SourceHand})
	if err != nil || second.State != triggerrun.StateWorking {
		t.Fatalf("second run: %+v %v", second, err)
	}
	if second.Window == "t-live" {
		t.Fatalf("the second run took the open window's name %q", second.Window)
	}
	// tmux reads a dot in a target as the pane separator, so a name with
	// one cannot be targeted (I-1932).
	if strings.ContainsAny(second.Window, ".:") {
		t.Fatalf("window %q holds a character tmux reads in a target", second.Window)
	}
	// The old window's idle agent is not this run's: no hook from the new
	// window yet, so the start guard holds it open.
	h.setWindows("t-live", second.Window)
	h.now = h.now.Add(10 * time.Second)
	h.r.Sweep(ctx)
	if got := h.last(); got.RunId != "r2" || got.State != triggerrun.StateWorking {
		t.Fatalf("second run is %q/%q, want working", got.RunId, got.State)
	}

	// A window nobody's run owns is taken too.
	h2 := newHarness(t)
	h2.set(basic("apply"))
	h2.writePrompt(".repose/triggers/apply.md", "go")
	h2.setWindows("t-apply")
	res, err := h2.r.Start(ctx, trigger.Request{Trigger: "apply", RunID: "r1", Source: triggerrun.SourceRoute})
	if err != nil || res.Window == "t-apply" || res.Window == "" {
		t.Fatalf("run beside a user's t-apply got window %q (%v)", res.Window, err)
	}
}

// ENG-367: an agent that takes the prompt and finishes between two
// five-second samples never reads working. Its prompt hook says it worked,
// so the run ends at the next sample rather than after SettleGrace. With
// no hook, an idle agent is still one that has not started.
func TestAShortTurnEndsAtTheNextSample(t *testing.T) {
	for _, c := range []struct {
		hook string
		want string
	}{{"prompt", triggerrun.StateDone}, {"completed", triggerrun.StateDone}, {"", triggerrun.StateWorking}} {
		t.Run("hook="+c.hook, func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("quick"))
			h.writePrompt(".repose/triggers/quick.md", "go")
			ctx := context.Background()
			if _, err := h.r.Start(ctx, trigger.Request{Trigger: "quick", RunID: "r1", Source: triggerrun.SourceHand}); err != nil {
				t.Fatal(err)
			}
			h.setWindows("t-quick")
			h.ag.state, h.ag.present = "idle", true
			if c.hook != "" {
				h.r.OnAgentEvent("t-quick", c.hook, "", "", "")
			}
			h.now = h.now.Add(trigger.SuperviseEvery)
			h.r.Sweep(ctx)
			if got := h.last(); got.State != c.want {
				t.Fatalf("after one sample the run is %q, want %q", got.State, c.want)
			}
		})
	}
}

// restartGuestd is a new runner over the same volume, /run and tmux
// server, with the same set: what a guestd restart leaves.
func (h *harness) restartGuestd() *harness {
	h.t.Helper()
	h2 := &harness{t: h.t, root: h.root, runner: h.runner, tmux: h.tmux, ag: h.ag, now: h.now}
	h2.r = trigger.New(sysdep.Paths{Root: h.root}, h.tmux, h.ag,
		func() trigger.Project { return trigger.Project{Slug: "todo-app"} },
		func(n *guestdv1.TriggerRun) {
			h2.mu.Lock()
			defer h2.mu.Unlock()
			h2.runs = append(h2.runs, n)
		},
		slog.New(slog.DiscardHandler), func() time.Time { return h2.now })
	h2.r.Load()
	return h2
}

// finish ends the run in window as a finished turn: the agent's hook,
// then a sample that reads it idle.
func (h *harness) finish(window string) {
	h.t.Helper()
	h.ag.state, h.ag.present = "idle", true
	h.r.OnAgentEvent(window, "completed", "", "", "")
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.last(); got.State != triggerrun.StateDone {
		h.t.Fatalf("the run in %s is %q/%q, want done", window, got.State, got.Reason)
	}
}

// fire starts one clock run and fails the test unless it works.
func (h *harness) fire(name, id string) trigger.Result {
	h.t.Helper()
	res, err := h.r.Start(context.Background(), trigger.Request{Trigger: name, RunID: id, Source: triggerrun.SourceClock})
	if err != nil || res.State != triggerrun.StateWorking {
		h.t.Fatalf("fire %s: %+v %v", id, res, err)
	}
	return res
}

// killed is the targets of every kill-window.
func (h *harness) killed() []string {
	var out []string
	for _, c := range h.runner.Calls() {
		if len(c.Argv) > 1 && c.Argv[0] == "tmux" && c.Argv[1] == "kill-window" {
			out = append(out, c.Argv[len(c.Argv)-1])
		}
	}
	return out
}

// The incident of 2026-12-04: an `every 15m` trigger whose interactive
// agent never exits opened a window per run, and 32 idle agents held the
// machine's memory. A fire now closes the trigger's done window first, so
// after each of six fires one done window is open, not six (I-1941). The
// closed run's pane is saved, its questions are cancelled and its scope
// is stopped before its window is killed by id.
func TestSixFiresLeaveOneDoneWindow(t *testing.T) {
	h := newHarness(t)
	h.set(basic("sweep"))
	h.writePrompt(".repose/triggers/sweep.md", "sweep")
	h.tmux.pane = "the agent's last screen\n"
	for i := 1; i <= 6; i++ {
		id := fmt.Sprintf("019b2c71-0000-7000-8000-%012d", i)
		res := h.fire("sweep", id)
		if res.Window != "t-sweep" {
			t.Fatalf("fire %d opened %q, want t-sweep (the closed window gave its name back)", i, res.Window)
		}
		h.finish(res.Window)
		if got := h.tmux.count(); got != 2 {
			t.Fatalf("after fire %d, %d windows are open, want the shell and one done window", i, got)
		}
		if got := h.r.DoneWindows(); len(got) != 1 || !got["t-sweep"] {
			t.Fatalf("after fire %d the done windows are %v", i, got)
		}
	}
	if got := len(h.killed()); got != 5 {
		t.Errorf("%d windows were killed, want 5", got)
	}
	first := filepath.Join(h.root, "home/dev/.repose/triggers/sweep/runs/019b2c71-0000-7000-8000-000000000001/scrollback")
	if b, err := os.ReadFile(first); err != nil || string(b) != h.tmux.pane {
		t.Errorf("the first run's scrollback is %q (%v)", b, err)
	}
	// Questions, the pane, the scope, then the window, for each close.
	var order []string
	for _, c := range h.runner.Calls() {
		j := strings.Join(c.Argv, " ")
		switch {
		case strings.HasPrefix(j, "tmux capture-pane"):
			order = append(order, "capture")
		case strings.HasPrefix(j, "systemctl --user stop -- repose-run-019b2c71-0000-7000-8000-000000000001.scope"):
			order = append(order, "scope")
		case strings.HasPrefix(j, "tmux kill-window"):
			order = append(order, "kill")
		}
	}
	if len(order) < 3 || strings.Join(order[:3], ",") != "capture,scope,kill" {
		t.Errorf("the first close ran %v, want capture, scope, kill", order)
	}
	if len(h.ag.cancelled) != 5 {
		t.Errorf("questions were cancelled for %v, want five closes", h.ag.cancelled)
	}
}

// A done window somebody holds stays at the next fire: one an open
// question came from, and one an attached client is showing.
func TestAHeldDoneWindowSurvivesAFire(t *testing.T) {
	for _, held := range []string{"question", "client"} {
		t.Run(held, func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("apply"))
			h.writePrompt(".repose/triggers/apply.md", "go")
			h.finish(h.fire("apply", "r1").Window)
			id := h.tmux.id("t-apply")
			if held == "question" {
				h.ag.asking = map[string]bool{"t-apply": true}
			} else {
				h.tmux.viewing = []string{id}
			}
			res := h.fire("apply", "r2")
			if res.Window == "t-apply" {
				t.Fatalf("the second run took the held window's name")
			}
			if len(h.killed()) != 0 || h.tmux.id("t-apply") != id {
				t.Fatalf("the held window was closed (killed %v)", h.killed())
			}
			// Let go, the next fire closes both done windows.
			h.ag.asking, h.tmux.viewing = nil, nil
			h.finish(res.Window)
			h.fire("apply", "r3")
			if got := h.killed(); len(got) != 2 {
				t.Errorf("after the hold, killed %v, want both done windows", got)
			}
		})
	}
}

// guestd closes only a window it opened and can still name: a window the
// user opened under the run's name, and a stale identity after the tmux
// server restarted (the new server numbers its windows from the start
// again), are never closed, and neither is a window no mark names.
func TestAWindowGuestdCannotNameIsNeverClosed(t *testing.T) {
	t.Run("user window under the name", func(t *testing.T) {
		h := newHarness(t)
		h.set(basic("apply"))
		h.writePrompt(".repose/triggers/apply.md", "go")
		h.setWindows("t-apply") // the user's, before any run
		res := h.fire("apply", "r1")
		if res.Window != "t-apply_2" {
			t.Fatalf("the run opened %q beside the user's t-apply", res.Window)
		}
		h.finish(res.Window)
		// The user closes the run's window and opens one of their own
		// under its name: a new window, with a new id.
		h.setWindows("t-apply")
		h.setWindows("t-apply", "t-apply_2")
		h.fire("apply", "r2")
		if got := h.killed(); len(got) != 0 {
			t.Fatalf("killed %v, want nothing", got)
		}
	})
	t.Run("tmux server restarted", func(t *testing.T) {
		h := newHarness(t)
		h.set(basic("apply"))
		h.writePrompt(".repose/triggers/apply.md", "go")
		h.finish(h.fire("apply", "r1").Window)
		before := h.tmux.id("t-apply")
		h.tmux.restart("shell", "t-apply")
		if h.tmux.id("t-apply") != before {
			t.Fatalf("the fake's new server named the window %s, want the same %s", h.tmux.id("t-apply"), before)
		}
		// The same guestd fires: the kept run's identity names the old
		// server, so its window is not this one.
		h.fire("apply", "r2")
		if got := h.killed(); len(got) != 0 {
			t.Fatalf("killed %v after the server restarted, want nothing", got)
		}
	})
	t.Run("tmux and guestd restarted", func(t *testing.T) {
		h := newHarness(t)
		h.set(basic("apply"))
		h.writePrompt(".repose/triggers/apply.md", "go")
		h.finish(h.fire("apply", "r1").Window)
		h.tmux.restart("shell", "t-apply")
		h2 := h.restartGuestd()
		h2.r.Reconcile(context.Background())
		if _, err := os.Stat(filepath.Join(h.root, "run/repose/triggers/r1")); !os.IsNotExist(err) {
			t.Errorf("the stale mark is still there (%v)", err)
		}
		if got := h2.r.DoneWindows(); len(got) != 0 {
			t.Errorf("a stale mark came back as a done window: %v", got)
		}
		h2.fire("apply", "r2")
		if got := h.killed(); len(got) != 0 {
			t.Fatalf("killed %v, want nothing", got)
		}
	})
	t.Run("no mark", func(t *testing.T) {
		// A window an older guestd opened has no identity in its mark,
		// and one from before marks has no mark: neither is closed.
		h := newHarness(t)
		h.set(basic("apply"))
		h.writePrompt(".repose/triggers/apply.md", "go")
		h.tmux.noIdentity = true
		h.finish(h.fire("apply", "r1").Window)
		h.tmux.noIdentity = false
		h.fire("apply", "r2")
		if got := h.killed(); len(got) != 0 {
			t.Fatalf("killed %v, want nothing", got)
		}
	})
}

// A guestd restart brings a done window back as done, not working: the
// api hears nothing new about it, its agent stays out of the OOM
// protection, and the next fire closes it (I-1941).
func TestARestartReconcilesADoneWindowAsDone(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.finish(h.fire("apply", "r1").Window)
	id := h.tmux.id("t-apply")

	h2 := h.restartGuestd()
	h2.r.Reconcile(context.Background())
	for _, n := range h2.runs {
		t.Errorf("the restart reported %s as %q", n.GetRunId(), n.GetState())
	}
	if got := h2.r.DoneWindows(); !got["t-apply"] {
		t.Fatalf("the done window did not come back done: %v", got)
	}
	// It is still a trigger's window to the rest of guestd, so `say`
	// does not count it as the user's agent.
	if got := h2.r.RunWindows(); !got["t-apply"] {
		t.Errorf("the kept window is not a run window: %v", got)
	}
	// Its registry entry outlives EndedKept while the window is open.
	h2.now = h2.now.Add(trigger.EndedKept + time.Hour)
	h2.r.Sweep(context.Background())
	if got := h2.r.DoneWindows(); !got["t-apply"] {
		t.Fatalf("the registry dropped the kept run after EndedKept")
	}
	h2.fire("apply", "r2")
	if got := h.killed(); len(got) != 1 || got[0] != id {
		t.Errorf("killed %v, want %s", got, id)
	}
}

// runWindowCommand runs the start command of the last window the runner
// opened, through bash as tmux would, with bin first on PATH and no
// user manager (so no scope): the real wrapper, without tmux.
func (h *harness) runWindowCommand(bin string) {
	h.t.Helper()
	cmd := h.windowCmd()
	marker := "-F " + agentwindow.Quote(agentwindow.WindowIdentityFormat) + " "
	i := strings.Index(cmd, marker)
	if i < 0 {
		h.t.Fatalf("no identity format in %s", cmd)
	}
	start := cmd[i+len(marker):]
	c := exec.Command("bash", "-c", "bash -c "+start)
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + h.t.TempDir(),
		"XDG_RUNTIME_DIR=" + h.t.TempDir()}
	c.Env = env
	_ = c.Run() // the agent's own failure is what the test reads
}

// A headless run is the agent's one-shot form; its process's exit ends
// it. The real wrapper runs a claude that fails: the run is failed with
// agent_exit, and the output stays in the run's directory. Exit 0 is done.
func TestAHeadlessRunThatExitsOneFails(t *testing.T) {
	h := newHarness(t)
	tr := basic("check")
	tr.Headless = true
	h.set(tr)
	h.writePrompt(".repose/triggers/check.md", "check")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"),
		[]byte("#!/bin/sh\nprintf 'argv:%s|' \"$@\"; echo; echo 'API Error: 500' >&2; exit ${REPOSE_FAKE_EXIT:-1}\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.fire("check", "r1")
	// Idle readings say nothing about a headless run: it works until it
	// exits.
	h.ag.state, h.ag.present = "idle", true
	h.now = h.now.Add(time.Minute)
	h.r.Sweep(context.Background())
	if got := h.last(); got.State != triggerrun.StateWorking {
		t.Fatalf("an idle headless run ended %q", got.State)
	}
	h.runWindowCommand(bin)
	h.tmux.set("shell") // the process exited and its window closed
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	got := h.last()
	if got.State != triggerrun.StateFailed || got.Reason != triggerrun.ReasonAgentExit {
		t.Fatalf("the run is %q/%q, want failed/agent_exit", got.State, got.Reason)
	}
	dir := filepath.Join(h.root, "home/dev/.repose/triggers/check/runs/r1")
	if b, _ := os.ReadFile(filepath.Join(dir, "output")); !strings.Contains(string(b), "argv:-p|argv:--|argv:check|") || !strings.Contains(string(b), "API Error") {
		t.Errorf("the output is %q", b)
	}
	if len(h.r.DoneWindows()) != 0 {
		t.Errorf("a headless run kept a window")
	}

	// Exit 0 is done.
	t.Setenv("REPOSE_FAKE_EXIT", "0")
	h.fire("check", "r2")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.runWindowCommand(bin)
	h.tmux.set("shell")
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.last(); got.State != triggerrun.StateDone {
		t.Fatalf("a headless run that exited 0 is %q/%q", got.State, got.Reason)
	}
}

// A run that waits on a question has its --timeout clock stopped, so the
// wall cap is what ends it: 24 hours after it started, whatever it is
// doing, with its questions cancelled and its window closed (I-1941).
func TestTheWallCapEndsARun(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.fire("apply", "r1")
	id := h.tmux.id("t-apply")
	h.ag.state, h.ag.present, h.ag.question = "needs_input", true, true
	for range 23 {
		h.now = h.now.Add(time.Hour)
		h.r.Sweep(context.Background())
	}
	if got := h.last(); got.State != triggerrun.StateWorking {
		t.Fatalf("after 23 hours the run is %q", got.State)
	}
	h.now = h.now.Add(90 * time.Minute)
	h.r.Sweep(context.Background())
	got := h.last()
	if got.State != triggerrun.StateTimeout || got.Reason != triggerrun.ReasonWallCap {
		t.Fatalf("the run is %q/%q, want timeout/wall_cap", got.State, got.Reason)
	}
	if k := h.killed(); len(k) != 1 || k[0] != id {
		t.Errorf("killed %v, want %s", k, id)
	}
	if len(h.ag.cancelled) != 1 || h.ag.cancelled[0] != "t-apply" {
		t.Errorf("questions cancelled for %v, want t-apply", h.ag.cancelled)
	}
}

// scopesStopped is the runs whose scope guestd stopped.
func (h *harness) scopesStopped() []string {
	var out []string
	for _, c := range h.runner.Calls() {
		j := strings.Join(c.Argv, " ")
		if strings.HasPrefix(j, "systemctl --user stop -- repose-run-") {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(j, "systemctl --user stop -- repose-run-"), ".scope"))
		}
	}
	return out
}

// Type in a kept window and it is yours (I-1941): a prompt hook after
// the run ended, or its agent working again, makes the window the user's.
// It leaves the done windows (OOM protection back) and the run windows,
// and no fire closes it.
func TestTypingInAKeptWindowMakesItTheUsers(t *testing.T) {
	for _, how := range []string{"hook", "state"} {
		t.Run(how, func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("apply"))
			h.writePrompt(".repose/triggers/apply.md", "go")
			h.finish(h.fire("apply", "r1").Window)
			if how == "hook" {
				h.r.OnAgentEvent("t-apply", "prompt", "", "", "")
			} else {
				h.ag.state = "working"
			}
			h.now = h.now.Add(trigger.SuperviseEvery)
			h.r.Sweep(context.Background())
			if got := h.r.DoneWindows(); got["t-apply"] {
				t.Errorf("an adopted window kept its done mark: %v", got)
			}
			if got := h.r.RunWindows(); got["t-apply"] {
				t.Errorf("an adopted window is still a run window: %v", got)
			}
			h.ag.state = "idle"
			h.fire("apply", "r2")
			if got := h.killed(); len(got) != 0 {
				t.Fatalf("killed %v, want the user's window left alone", got)
			}
			if got := h.scopesStopped(); len(got) != 0 {
				t.Errorf("stopped the scopes of %v", got)
			}
		})
	}
	// And a fire that comes before any sweep reads the agent itself.
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.finish(h.fire("apply", "r1").Window)
	h.ag.state = "working"
	h.fire("apply", "r2")
	if got := h.killed(); len(got) != 0 {
		t.Fatalf("the fire killed %v, a window whose agent works again", got)
	}
}

// Every end of a run whose window is gone stops the run's scope, so what
// the agent started goes with it: a headless exit, a window closed by
// hand, an agent that exited (I-1941). A done window that stays keeps its
// scope until it closes.
func TestEveryEndStopsTheScope(t *testing.T) {
	h := newHarness(t)
	hl := basic("check")
	hl.Headless = true
	h.set(basic("apply"), hl)
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.writePrompt(".repose/triggers/check.md", "go")

	h.finish(h.fire("apply", "r1").Window)
	if got := h.scopesStopped(); len(got) != 0 {
		t.Fatalf("a kept window's scope was stopped: %v", got)
	}
	// The user closes the kept window by hand.
	h.tmux.set("shell")
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.scopesStopped(); len(got) != 1 || got[0] != "r1" {
		t.Fatalf("after the window was closed by hand, stopped %v, want r1", got)
	}
	// A headless run exits.
	h.fire("check", "r2")
	h.tmux.set("shell")
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.scopesStopped(); len(got) != 2 || got[1] != "r2" {
		t.Fatalf("after the headless exit, stopped %v, want r1 r2", got)
	}
	// An interactive agent whose window went after its turn.
	h.ag.state, h.ag.present = "working", true
	h.fire("apply", "r3")
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	h.ag.state = "idle"
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	h.tmux.set("shell")
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.scopesStopped(); len(got) != 3 || got[2] != "r3" {
		t.Fatalf("after the done window went, stopped %v, want r1 r2 r3", got)
	}
}

// A window that goes while its agent reads working ends failed with
// window_lost, not done (I-1941).
func TestAWindowLostMidWorkFails(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.fire("apply", "r1")
	h.ag.state, h.ag.present = "working", true
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	h.tmux.set("shell")
	h.ag.present = false
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.last(); got.State != triggerrun.StateFailed || got.Reason != triggerrun.ReasonWindowLost {
		t.Fatalf("the run is %q/%q, want failed/window_lost", got.State, got.Reason)
	}
}

// A run guestd opened with no identity (a mark from an older guestd) is
// still killed at its timeout and at the wall cap, by its name, which the
// mark proves guestd opened. Before I-1941's fix it was left running.
func TestARunWithNoIdentityIsKilledByName(t *testing.T) {
	for _, c := range []struct {
		name   string
		reason string
	}{{"timeout", triggerrun.ReasonTimeout}, {"wall cap", triggerrun.ReasonWallCap}} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			tr := basic("apply")
			h.set(tr)
			dir := filepath.Join(h.root, "run/repose/triggers")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			// The mark an older guestd wrote: no state, no identity.
			old := fmt.Sprintf(`{"trigger":"apply","window":"t-apply","source":"clock","started_unix":%d,"timeout_s":60}`, h.now.Unix())
			if err := os.WriteFile(filepath.Join(dir, "r1"), []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			h.setWindows("t-apply")
			id := h.tmux.id("t-apply")
			h.r.Reconcile(context.Background())
			if c.reason == triggerrun.ReasonTimeout {
				h.ag.state, h.ag.present = "working", true
				for range 2 {
					h.now = h.now.Add(90 * time.Second)
					h.r.Sweep(context.Background())
				}
			} else {
				h.ag.state, h.ag.present, h.ag.question = "needs_input", true, true
				h.now = h.now.Add(trigger.WallCap + time.Minute)
				h.r.Sweep(context.Background())
			}
			if got := h.last(); got.State != triggerrun.StateTimeout || got.Reason != c.reason {
				t.Fatalf("the run is %q/%q, want timeout/%s", got.State, got.Reason, c.reason)
			}
			if got := h.killed(); len(got) != 1 || got[0] != "=todo-app:=t-apply" {
				t.Fatalf("killed %v, want =todo-app:=t-apply", got)
			}
			if h.tmux.id("t-apply") != "" || h.tmux.count() != 1 {
				t.Errorf("window %s is still open", id)
			}
		})
	}
}

// A kept window closes when its trigger is turned off or removed, and
// 24 hours after its run ended when no fire came (I-1941).
func TestAKeptWindowClosesWithItsTriggerAndItsAge(t *testing.T) {
	for _, c := range []string{"off", "removed", "age"} {
		t.Run(c, func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("apply"), basic("other"))
			h.writePrompt(".repose/triggers/apply.md", "go")
			h.finish(h.fire("apply", "r1").Window)
			id := h.tmux.id("t-apply")
			switch c {
			case "off":
				tr := basic("apply")
				tr.Enabled = false
				h.set(tr, basic("other"))
			case "removed":
				h.set(basic("other"))
			case "age":
				h.now = h.now.Add(trigger.KeptCap - time.Minute)
				h.r.Sweep(context.Background())
				if len(h.killed()) != 0 {
					t.Fatal("closed before KeptCap")
				}
				h.now = h.now.Add(2 * time.Minute)
			}
			h.r.Sweep(context.Background())
			if got := h.killed(); len(got) != 1 || got[0] != id {
				t.Fatalf("killed %v, want %s", got, id)
			}
			if len(h.r.DoneWindows()) != 0 {
				t.Errorf("the closed window is still kept")
			}
		})
	}
}

// A failed run's window outlives its trigger's pause: the pause after
// FailStreak failures and the failure notice that names that window come
// together, and closing it would take the prompt the notice points to.
// Removing the trigger, or KeptCap, still closes it (day-2 review of
// I-2018).
func TestAPauseKeepsAFailedRunsWindow(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.fire("apply", "r1")
	h.ag.state, h.ag.present = "needs_input", true
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if got := h.last(); got.State != triggerrun.StateFailed {
		t.Fatalf("the run is %q, want failed", got.State)
	}
	id := h.tmux.id("t-apply")
	off := basic("apply")
	off.Enabled = false
	h.set(off)
	h.r.Sweep(context.Background())
	if got := h.killed(); len(got) != 0 {
		t.Fatalf("the pause closed the failed run's window: %v", got)
	}
	h.now = h.now.Add(trigger.KeptCap + time.Minute)
	h.r.Sweep(context.Background())
	if got := h.killed(); len(got) != 1 || got[0] != id {
		t.Fatalf("killed %v after KeptCap, want %s", got, id)
	}
}

// A close tmux refuses leaves the window kept and closing; the next
// sweep tries again, and only a confirmed close forgets the run.
func TestAFailedCloseIsTriedAgain(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.finish(h.fire("apply", "r1").Window)
	first := h.tmux.id("t-apply")
	h.tmux.killFails = 1
	h.tmux.viewing = []string{first} // hold it, so the fire opens beside it
	h.fire("apply", "r2")
	h.tmux.viewing = nil
	// The age cap is the close that fails once.
	h.now = h.now.Add(trigger.KeptCap + time.Minute)
	h.ag.state = "idle"
	h.r.Sweep(context.Background())
	if h.tmux.id("t-apply") != first {
		t.Fatalf("the window went although tmux refused")
	}
	if got := h.r.DoneWindows(); !got["t-apply"] {
		t.Fatalf("a failed close forgot the run: %v", got)
	}
	h.r.Sweep(context.Background())
	if h.tmux.id("t-apply") == first {
		t.Fatalf("the second sweep did not close it")
	}
	if got := h.r.DoneWindows(); got["t-apply"] {
		t.Errorf("a closed window is still kept: %v", got)
	}
}

// When slug != checkout (e.g. slug "e2e-todo", checkout "todo"), triggers
// resolve "checkout" and "worktree-*" against the checkout directory rather
// than an empty ~/<slug>, while still opening the window in tmux session
// <slug>. When Checkout is "", it falls back to Slug.
func TestWorkdirUsesCheckoutWhenSlugDiffers(t *testing.T) {
	cases := []struct {
		name     string
		slug     string
		checkout string
		workdir  string
		wantSub  string
	}{
		{"checkout explicit", "e2e-todo", "todo", "checkout", "home/dev/todo"},
		{"checkout empty workdir", "e2e-todo", "todo", "", "home/dev/todo"},
		{"worktree-1", "e2e-todo", "todo", "worktree-1", "home/dev/todo-worktree-1"},
		{"fallback empty checkout", "e2e-todo", "", "checkout", "home/dev/e2e-todo"},
		{"fallback empty checkout worktree", "e2e-todo", "", "worktree-1", "home/dev/e2e-todo-worktree-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, d := range []string{"home/dev", "run/repose", "tmp"} {
				if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			runner := sysdep.NewFakeRunner()
			tmux := newFakeTmux(runner)
			tmux.set("shell")
			ag := &agents{}
			now := time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC)
			r := trigger.New(sysdep.Paths{Root: root}, tmux, ag,
				func() trigger.Project { return trigger.Project{Slug: tc.slug, Checkout: tc.checkout} },
				func(*guestdv1.TriggerRun) {}, slog.New(slog.DiscardHandler), func() time.Time { return now })

			if err := r.WritePrompt("nightly", tc.workdir, ".repose/triggers/nightly.md", []byte("check status\n")); err != nil {
				t.Fatalf("WritePrompt: %v", err)
			}
			wantDir := filepath.Join(root, tc.wantSub)
			wantPrompt := filepath.Join(wantDir, ".repose/triggers/nightly.md")
			if b, err := os.ReadFile(wantPrompt); err != nil || string(b) != "check status\n" {
				t.Fatalf("prompt at %s: %q (%v)", wantPrompt, b, err)
			}

			tr := basic("nightly")
			tr.Workdir = tc.workdir
			r.SetTriggers([]trigger.Trigger{tr})
			res, err := r.Start(context.Background(), trigger.Request{Trigger: "nightly", RunID: "r1", Source: triggerrun.SourceClock})
			if err != nil || res.State != triggerrun.StateWorking {
				t.Fatalf("Start: %+v %v", res, err)
			}
			// Find the tmux new-window command and verify both cwd and session name.
			found := false
			for _, c := range runner.Calls() {
				if len(c.Argv) == 3 && c.Argv[0] == "bash" && c.Argv[1] == "-lc" && strings.Contains(c.Argv[2], "tmux new-window") {
					found = true
					cmd := c.Argv[2]
					if !strings.Contains(cmd, "-c '"+wantDir+"'") {
						t.Errorf("new-window cwd does not use %s:\n%s", wantDir, cmd)
					}
					if !strings.Contains(cmd, "-t '="+tc.slug+":'") {
						t.Errorf("new-window session target does not use slug %s:\n%s", tc.slug, cmd)
					}
				}
			}
			if !found {
				t.Fatalf("no tmux new-window call recorded; calls: %+v", runner.Calls())
			}
		})
	}
}

// A run whose agent stops at its own permission dialog, with no
// repose-ask open, needs its owner: it fails with no_permission_mode
// instead of reading done (ENG-376, I-1956). Its window stays like a done
// one, so the owner can attach and answer, and the next fire replaces it.
func TestARunStoppedAtAPermissionPromptFails(t *testing.T) {
	h := newHarness(t)
	h.set(basic("sweep"))
	h.writePrompt(".repose/triggers/sweep.md", "sweep")
	res := h.fire("sweep", "019b2c71-0000-7000-8000-000000000001")
	h.r.OnAgentEvent(res.Window, "prompt", "", "", "")
	h.ag.state, h.ag.present = "needs_input", true
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	got := h.last()
	if got.State != triggerrun.StateFailed || got.Reason != triggerrun.ReasonNoPermissionMode {
		t.Fatalf("the run is %q/%q, want failed/no_permission_mode", got.State, got.Reason)
	}
	if k := h.killed(); len(k) != 0 {
		t.Fatalf("the failed run's window was killed: %v", k)
	}
	if s := h.scopesStopped(); len(s) != 0 {
		t.Fatalf("the failed run's agent was stopped: %v", s)
	}
	if w := h.r.DoneWindows(); !w["t-sweep"] {
		t.Fatalf("the failed run's window is not kept: %v", w)
	}
	// The next fire closes it and takes its name back.
	h.ag.state = "idle"
	if res := h.fire("sweep", "019b2c71-0000-7000-8000-000000000002"); res.Window != "t-sweep" {
		t.Fatalf("the next fire opened %q, want t-sweep", res.Window)
	}
	if k := h.killed(); len(k) != 1 {
		t.Fatalf("the next fire killed %v, want the failed run's window", k)
	}
}

// Answering the dialog in the kept window makes the window the user's,
// as typing in a done window does.
func TestAnsweringTheDialogMakesTheWindowTheUsers(t *testing.T) {
	h := newHarness(t)
	h.set(basic("sweep"))
	h.writePrompt(".repose/triggers/sweep.md", "sweep")
	h.fire("sweep", "r1")
	h.ag.state, h.ag.present = "needs_input", true
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	h.ag.state = "working"
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if w := h.r.DoneWindows(); len(w) != 0 {
		t.Fatalf("the window the user answered in is still the trigger's: %v", w)
	}
}

// A turn that ends on a login error fails with not_logged_in; any other
// error, and a later turn that worked, end done (I-1956).
func TestATurnThatEndsOnALoginErrorFails(t *testing.T) {
	for _, c := range []struct {
		events []string
		state  string
		reason string
	}{
		{[]string{"prompt", "error:authentication_failed"}, triggerrun.StateFailed, triggerrun.ReasonNotLoggedIn},
		{[]string{"prompt", "error:oauth_org_not_allowed"}, triggerrun.StateFailed, triggerrun.ReasonNotLoggedIn},
		{[]string{"prompt", "error:rate_limit"}, triggerrun.StateDone, ""},
		{[]string{"prompt", "error:authentication_failed", "prompt", "completed"}, triggerrun.StateDone, ""},
	} {
		t.Run(strings.Join(c.events, ","), func(t *testing.T) {
			h := newHarness(t)
			h.set(basic("sweep"))
			h.writePrompt(".repose/triggers/sweep.md", "sweep")
			res := h.fire("sweep", "r1")
			for _, e := range c.events {
				kind, summary, _ := strings.Cut(e, ":")
				h.r.OnAgentEvent(res.Window, kind, summary, "", "")
			}
			h.ag.state, h.ag.present = "idle", true
			h.now = h.now.Add(trigger.SuperviseEvery)
			h.r.Sweep(context.Background())
			got := h.last()
			if got.State != c.state || got.Reason != c.reason {
				t.Fatalf("the run is %q/%q, want %q/%q", got.State, got.Reason, c.state, c.reason)
			}
		})
	}
}

// A failed run's kept window comes back kept after a guestd restart.
func TestARestartReconcilesAFailedKeptWindow(t *testing.T) {
	h := newHarness(t)
	h.set(basic("apply"))
	h.writePrompt(".repose/triggers/apply.md", "go")
	h.fire("apply", "r1")
	h.ag.state, h.ag.present = "needs_input", true
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	h2 := h.restartGuestd()
	h2.r.Reconcile(context.Background())
	for _, n := range h2.runs {
		t.Errorf("the restart reported %s as %q", n.GetRunId(), n.GetState())
	}
	if got := h2.r.DoneWindows(); !got["t-apply"] {
		t.Fatalf("the failed run's window did not come back kept: %v", got)
	}
}

// A removed trigger's folder loses guestd's files an hour after the set
// stopped naming it, once no window of its runs is open; the user's own
// files stay, and a trigger re-added in that hour keeps everything
// (ENG-382, I-1960).
func TestARemovedTriggersFilesGo(t *testing.T) {
	h := newHarness(t)
	h.set(basic("keep"), basic("gone"), basic("mine"), basic("back"))
	h.writePrompt(".repose/triggers/gone.md", "go")
	base := filepath.Join(h.root, "home/dev/.repose/triggers")
	for _, name := range []string{"keep", "gone", "mine", "back"} {
		for _, f := range []string{"runs/r1/payload", "seen", "fire-payload"} {
			p := filepath.Join(base, name, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(base, "mine", "notes.md"), []byte("the user's"), 0o600); err != nil {
		t.Fatal(err)
	}
	// "gone" has a done window open when it is removed.
	h.finish(h.fire("gone", "019b2c71-0000-7000-8000-000000000001").Window)

	h.set(basic("keep"))
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())
	if _, err := os.Stat(filepath.Join(base, "mine", "runs")); err != nil {
		t.Fatalf("a removed trigger's runs went before the hour: %v", err)
	}
	h.set(basic("keep"), basic("back"))

	h.now = h.now.Add(trigger.GoneAfter + time.Minute)
	h.r.Sweep(context.Background()) // closes gone's kept window
	h.now = h.now.Add(trigger.SuperviseEvery)
	h.r.Sweep(context.Background())

	if _, err := os.Stat(filepath.Join(base, "gone")); !os.IsNotExist(err) {
		t.Errorf("the removed trigger's folder is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "mine", "runs")); !os.IsNotExist(err) {
		t.Errorf("the removed trigger's runs are still there: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(base, "mine", "notes.md")); err != nil || string(b) != "the user's" {
		t.Errorf("the user's own file in the folder went: %q %v", b, err)
	}
	for _, name := range []string{"keep", "back"} {
		if _, err := os.Stat(filepath.Join(base, name, "runs/r1/payload")); err != nil {
			t.Errorf("%s lost its runs: %v", name, err)
		}
	}
}

// A headless agent with no login on this machine exits 1 and says so on
// its last lines. The run reads `failed: the agent is not logged in`, the
// reason that names the fix, where it read "the agent exited with an
// error" with the reason only in the run's folder (ENG-413, DECISIONS
// I-2018). Claude Code's own words, measured on a new Mac host.
func TestAHeadlessRunWithNoLoginSaysSo(t *testing.T) {
	for _, said := range []string{"Not logged in · Please run /login", "Invalid API key · Please run /login"} {
		t.Run(said, func(t *testing.T) {
			h := newHarness(t)
			tr := basic("check")
			tr.Headless = true
			h.set(tr)
			h.writePrompt(".repose/triggers/check.md", "check")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"),
				[]byte("#!/bin/sh\necho '"+said+"'\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			h.fire("check", "r1")
			h.runWindowCommand(bin)
			h.tmux.set("shell")
			h.now = h.now.Add(trigger.SuperviseEvery)
			h.r.Sweep(context.Background())
			if got := h.last(); got.State != triggerrun.StateFailed || got.Reason != triggerrun.ReasonNotLoggedIn {
				t.Fatalf("the run is %q/%q, want failed/not_logged_in", got.State, got.Reason)
			}
		})
	}
}

// An agent that worked on an app's own login or API-key error, and
// quotes it, is not the agent's missing login: only the agent's own last
// line names it (day-2 review of I-2018).
func TestAHeadlessRunQuotingAnAppsKeyErrorIsNotALogin(t *testing.T) {
	for _, said := range []string{
		"Stripe said: Invalid API key provided\nThe test still fails; I stopped here.",
		"Error: not logged in (the app session cookie is missing)",
	} {
		t.Run(said, func(t *testing.T) {
			h := newHarness(t)
			tr := basic("check")
			tr.Headless = true
			h.set(tr)
			h.writePrompt(".repose/triggers/check.md", "check")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"),
				[]byte("#!/bin/sh\nprintf '"+said+"\\n'\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			h.fire("check", "r1")
			h.runWindowCommand(bin)
			h.tmux.set("shell")
			h.now = h.now.Add(trigger.SuperviseEvery)
			h.r.Sweep(context.Background())
			if got := h.last(); got.State != triggerrun.StateFailed || got.Reason != triggerrun.ReasonAgentExit {
				t.Fatalf("the run is %q/%q, want failed/agent_exit", got.State, got.Reason)
			}
		})
	}
}
