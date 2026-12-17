//go:build !desktopd

package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
	"github.com/heracraft/repose/internal/triggerrun"
)

// A trigger is active or paused, the words the dashboard says (the owner,
// 2026-12-02: "Paused everywhere"). `pause` and `resume` are the verbs;
// `on` and `off`, the names before, still work for one release and are
// in no help.

// tableCells reads a tabwriter table by its header: a column starts where
// a header word follows two spaces, so "LAST RUN" stays one column. Each
// row maps a column's header to its cell, which lets a test say which
// column a fact sits in without pinning the words around it.
func tableCells(t *testing.T, out string) []map[string]string {
	t.Helper()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	header := lines[0]
	var starts []int
	for i := range header {
		if header[i] != ' ' && (i == 0 || (i >= 2 && header[i-1] == ' ' && header[i-2] == ' ')) {
			starts = append(starts, i)
		}
	}
	cut := func(l string, k int) string {
		if starts[k] >= len(l) {
			return ""
		}
		end := len(l)
		if k+1 < len(starts) && starts[k+1] < end {
			end = starts[k+1]
		}
		return strings.TrimSpace(l[starts[k]:end])
	}
	var rows []map[string]string
	for _, l := range lines[1:] {
		row := map[string]string{}
		for k := range starts {
			row[cut(header, k)] = cut(l, k)
		}
		rows = append(rows, row)
	}
	return rows
}

// triggersCLI runs `repose triggers ARGS...` against e and answers what
// it printed on each stream.
func triggersCLI(e *Env, args ...string) (stdout, stderr string, err error) {
	out, errOut := &discardWriter{}, &discardWriter{}
	e.Out, e.ErrOut = out, errOut
	cmd := newTriggersCmd(func() (*Env, error) { return e, nil }, &globalFlags{})
	cmd.SetArgs(args)
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	err = cmd.Execute()
	return out.buf.String(), errOut.buf.String(), err
}

func TestTriggersPauseAndResume(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, p := newRoundtripEnv(t, fake)
	e.Out, e.ErrOut = &discardWriter{}, &discardWriter{}
	if err := TriggersAddCmd(ctx, e, "", "sweep", TriggerAddOptions{Every: "daily 03:00"}); err != nil {
		t.Fatal(err)
	}
	if err := TriggersAddCmd(ctx, e, "", "apply", TriggerAddOptions{Route: "recruiting"}); err != nil {
		t.Fatal(err)
	}
	enabled := func(name string) bool {
		t.Helper()
		tr, err := e.Client.GetTrigger(ctx, p.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		return tr.Enabled
	}

	// Each verb, and each old name, exits 0 and leaves the trigger in the
	// api in its state. What they print is copy, and no test holds it.
	for _, step := range []struct {
		args    []string
		enabled bool
	}{
		{[]string{"pause", "sweep"}, false},
		{[]string{"resume", "sweep"}, true},
		{[]string{"pause", "apply"}, false},
		{[]string{"resume", "apply"}, true},
		// The old names, hidden for a release, still work.
		{[]string{"off", "apply"}, false},
		{[]string{"on", "apply"}, true},
	} {
		if _, _, err := triggersCLI(e, step.args...); err != nil {
			t.Fatalf("triggers %v: %v", step.args, err)
		}
		if got := enabled(step.args[1]); got != step.enabled {
			t.Fatalf("after triggers %v the api has enabled %v, want %v", step.args, got, step.enabled)
		}
	}

	// --json is the trigger as the api sent it, `enabled` included.
	e.JSON = true
	out, _, err := triggersCLI(e, "pause", "apply")
	e.JSON = false
	if err != nil {
		t.Fatalf("pause --json: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || got["enabled"] != false || got["name"] != "apply" {
		t.Fatalf("pause --json = %q (%v), want the trigger with enabled false", out, err)
	}

	// A name the project does not have is exit 1, as for every other verb.
	for _, verb := range []string{"pause", "resume", "off", "on"} {
		if _, _, err := triggersCLI(e, verb, "nope"); exitCode(err) != ExitGeneric {
			t.Fatalf("triggers %s nope: %v, want exit %d", verb, err, ExitGeneric)
		}
	}
}

// pause and resume are in help; on and off are hidden, and so in no help,
// no completion and no docs.
func TestTriggersOnOffAreHiddenOldNames(t *testing.T) {
	root := newRootCmd("dev")
	for name, hidden := range map[string]bool{"pause": false, "resume": false, "on": true, "off": true} {
		c, _, err := root.Find([]string{"triggers", name})
		if err != nil || c.Name() != name {
			t.Errorf("repose triggers %s: %v", name, err)
			continue
		}
		if c.Hidden != hidden {
			t.Errorf("repose triggers %s: hidden %v, want %v", name, c.Hidden, hidden)
		}
	}
}

func TestTriggersListSaysActiveOrPaused(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, p := newRoundtripEnv(t, fake)
	e.Out, e.ErrOut = &discardWriter{}, &discardWriter{}
	for name, o := range map[string]TriggerAddOptions{
		"sweep": {Every: "daily 03:00"},
		"apply": {Route: "recruiting"},
	} {
		if err := TriggersAddCmd(ctx, e, "", name, o); err != nil {
			t.Fatal(err)
		}
	}
	off := false
	if _, err := e.Client.PutTrigger(ctx, p.ID, TriggerInput{Name: "sweep", Enabled: &off}); err != nil {
		t.Fatal(err)
	}

	out := &discardWriter{}
	e.Out = out
	if err := TriggersListCmd(ctx, e, "", false); err != nil {
		t.Fatal(err)
	}
	rows := tableCells(t, out.buf.String())
	want := map[string]string{"sweep": "paused", "apply": "active"}
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d:\n%s", len(rows), len(want), out.buf.String())
	}
	for _, r := range rows {
		if got, ok := r["STATUS"]; !ok || got != want[r["NAME"]] {
			t.Fatalf("%s: STATUS %q, want %q:\n%s", r["NAME"], got, want[r["NAME"]], out.buf.String())
		}
		// A paused schedule has no next fire to show.
		if r["NAME"] == "sweep" && r["NEXT"] != "" {
			t.Fatalf("a paused schedule shows a next fire %q", r["NEXT"])
		}
	}

	// --json is the api's own list: `enabled`, as it was.
	out.buf.Reset()
	e.JSON = true
	if err := TriggersListCmd(ctx, e, "", false); err != nil {
		t.Fatal(err)
	}
	var ts []map[string]any
	if err := json.Unmarshal([]byte(out.buf.String()), &ts); err != nil {
		t.Fatal(err)
	}
	for _, tr := range ts {
		if tr["enabled"] != (tr["name"] == "apply") {
			t.Fatalf("--json: %s enabled = %v", tr["name"], tr["enabled"])
		}
	}
}

// The repose status row gives a paused trigger the STATUS word, and a
// project with no trigger has no row.
func TestTriggerStatusLineSaysPaused(t *testing.T) {
	line := triggerStatusLine([]Trigger{{Name: "sweep", Kind: "schedule", Enabled: false}})
	if !strings.Contains(line, "sweep") || !strings.Contains(line, "paused") {
		t.Fatalf("status row %q; a paused trigger reads paused", line)
	}
	if line := triggerStatusLine(nil); line != "" {
		t.Fatalf("status row %q for a project with no trigger", line)
	}
}

// Run ids whose last 8 characters are what the tables print.
const (
	runFirst  = "019b2c70-1a2b-7c3d-8e4f-00007c0a1b94"
	runDup    = "019b2c70-1a2b-7c3d-8e4f-00002b6f80c1"
	runReplay = "019b2c70-1a2b-7c3d-8e4f-0000e5a19d03"
	runOldDup = "019b2c70-1a2b-7c3d-8e4f-00009d44e0aa"
)

// contractRuns serves a project's trigger runs in the api's shape since
// I-1898, duplicate_of and replay_of included, answers a fire with the
// run it starts and records the fire's body, and hands every other
// request to the fake. The fields are the contract's, so the test holds
// the CLI to it whatever the fake carries.
type contractRuns struct {
	mu    sync.Mutex
	runs  []map[string]any
	fired []map[string]any
}

func (c *contractRuns) serve(t *testing.T, fake *fakeapi.Fake) string {
	t.Helper()
	target, err := url.Parse(fake.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		answer := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/trigger-runs"):
			answer(http.StatusOK, c.runs)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/trigger-runs/"):
			for _, run := range c.runs {
				if run["run_id"] == path.Base(r.URL.Path) {
					answer(http.StatusOK, run)
					return
				}
			}
			answer(http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": "no run of that id"}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/fire"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			c.fired = append(c.fired, body)
			run := map[string]any{"run_id": runReplay, "trigger": path.Base(path.Dir(r.URL.Path)),
				"source": "hand", "state": "queued", "created_at": time.Now().UTC()}
			if pr, ok := body["payload_run"]; ok {
				run["replay_of"] = pr
			}
			answer(http.StatusAccepted, run)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func newContractRunsEnv(t *testing.T) (*Env, *contractRuns) {
	t.Helper()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, _ := newRoundtripEnv(t, fake)
	now := time.Now().UTC()
	c := &contractRuns{runs: []map[string]any{
		{"run_id": runReplay, "trigger": "apply", "source": "hand", "state": "working",
			"window": "t-apply", "replay_of": runFirst, "payload_bytes": 120, "payload_kept": true,
			"started_at": now, "created_at": now},
		{"run_id": runDup, "trigger": "apply", "source": "route", "state": "skipped",
			"reason": "duplicate", "dedupe_key": "d-17", "duplicate_of": runFirst,
			"payload_bytes": 0, "payload_kept": false, "created_at": now.Add(-time.Minute)},
		{"run_id": runFirst, "trigger": "apply", "source": "route", "state": "done",
			"summary": "applied to Senior Go at Intel", "dedupe_key": "d-17",
			"payload_bytes": 120, "payload_kept": true,
			"started_at": now.Add(-12 * time.Minute), "finished_at": now.Add(-10 * time.Minute),
			"created_at": now.Add(-12 * time.Minute)},
		// A duplicate an older guest reported: no link to its first run.
		{"run_id": runOldDup, "trigger": "apply", "source": "route", "state": "skipped",
			"reason": "duplicate", "payload_bytes": 0, "payload_kept": false,
			"created_at": now.Add(-time.Hour)},
	}}
	e.Client = newClient(c.serve(t, fake)+"/v1", staticToken("tok"))
	e.Out, e.ErrOut = &discardWriter{}, &discardWriter{}
	return e, c
}

// A duplicate says which run it repeats, and a replay which run's event
// it ran (I-1898), by the 8 characters `fire --run` takes.
func TestTriggerRunsNameTheRunADuplicateRepeatsAndAReplayReplays(t *testing.T) {
	ctx := context.Background()
	e, _ := newContractRunsEnv(t)
	out := &discardWriter{}
	e.Out = out
	if err := TriggersRunsCmd(ctx, e, "", "", 0, false, false); err != nil {
		t.Fatal(err)
	}
	byRun := map[string]map[string]string{}
	for _, r := range tableCells(t, out.buf.String()) {
		byRun[r["RUN"]] = r
	}
	first := shortID(runFirst)
	if dup := byRun[shortID(runDup)]; !strings.Contains(dup["WHY"], first) {
		t.Fatalf("the duplicate's WHY %q does not name run %s:\n%s", dup["WHY"], first, out.buf.String())
	}
	replay := byRun[shortID(runReplay)]
	if !strings.Contains(replay["SOURCE"], first) {
		t.Fatalf("the replay's SOURCE %q does not name run %s:\n%s", replay["SOURCE"], first, out.buf.String())
	}
	if strings.Contains(replay["WHY"], first) {
		t.Fatalf("the replay names its run in WHY too: %q", replay["WHY"])
	}
	// The rows with no link read as they did: the door's own word, and a
	// duplicate from an older guest in the reason's sentence.
	if src := byRun[first]["SOURCE"]; src != triggerrun.SourceRoute {
		t.Fatalf("a delivery's SOURCE is %q", src)
	}
	if why := byRun[shortID(runOldDup)]["WHY"]; why != triggerrun.Sentence(triggerrun.ReasonDuplicate) {
		t.Fatalf("an unlinked duplicate's WHY is %q", why)
	}

	// --json carries both links, and only on the rows that have them.
	out.buf.Reset()
	e.JSON = true
	if err := TriggersRunsCmd(ctx, e, "", "", 0, false, false); err != nil {
		t.Fatal(err)
	}
	var runs []map[string]any
	if err := json.Unmarshal([]byte(out.buf.String()), &runs); err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		wantDup, wantReplay := "", ""
		switch r["run_id"] {
		case runDup:
			wantDup = runFirst
		case runReplay:
			wantReplay = runFirst
		}
		if d, _ := r["duplicate_of"].(string); d != wantDup {
			t.Errorf("--json: %s duplicate_of = %q, want %q", r["run_id"], d, wantDup)
		}
		if rp, _ := r["replay_of"].(string); rp != wantReplay {
			t.Errorf("--json: %s replay_of = %q, want %q", r["run_id"], rp, wantReplay)
		}
	}
}

// `fire --run` on a duplicate runs that event again: a duplicate's own
// bytes are never kept (I-1898), and its event is the first run's by the
// provider's own id, which is what the dashboard's Run again fires too.
func TestFireRunOnADuplicateReplaysTheRunThatHadItsEvent(t *testing.T) {
	ctx := context.Background()
	e, c := newContractRunsEnv(t)
	for _, tc := range []struct{ run, want string }{
		{shortID(runDup), runFirst},   // the 8 characters the table prints
		{runDup, runFirst},            // a whole id, as runs -q prints it
		{shortID(runFirst), runFirst}, // a run that is not a duplicate is itself
		{runFirst, runFirst},
		{shortID(runOldDup), runOldDup}, // no link: the api says what it can
	} {
		c.mu.Lock()
		c.fired = nil
		c.mu.Unlock()
		if err := TriggersFireCmd(ctx, e, "", "apply", TriggerFireOptions{Run: tc.run}); err != nil {
			t.Fatalf("fire --run %s: %v", tc.run, err)
		}
		c.mu.Lock()
		fired := c.fired
		c.mu.Unlock()
		if len(fired) != 1 || fired[0]["payload_run"] != tc.want {
			t.Fatalf("fire --run %s sent %v, want payload_run %s", tc.run, fired, tc.want)
		}
	}
	// A whole id the project has no run of is the refusal a short one
	// gets, exit 2 naming the id, rather than the api's 404 read as a
	// missing trigger.
	unknown := "019b2c70-1a2b-7c3d-8e4f-0000deadbeef"
	err := TriggersFireCmd(ctx, e, "", "apply", TriggerFireOptions{Run: unknown})
	if exitCode(err) != ExitUsage || !strings.Contains(err.Error(), unknown) {
		t.Fatalf("fire --run with an unknown whole id: %v, want exit %d naming %s", err, ExitUsage, unknown)
	}
}
