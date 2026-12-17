package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestFreezeAsyncDefaultAndWait verifies that `repose freeze` returns once the
// freeze op starts without waiting on a multi-second snapshot, handles
// already_freezing / already_frozen idempotently, supports --wait, and stays
// compatible with older synchronous APIs (DECISIONS I-2587).
func TestFreezeAsyncDefaultAndWait(t *testing.T) {
	var opState atomic.Value
	opState.Store("running")
	var postCount atomic.Int32
	var projFreezing atomic.Bool
	var projFrozen atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects":
			p := Project{ID: "p1", Name: "alpha", Slug: "alpha", Class: "large", State: "running", Freezing: projFreezing.Load()}
			if projFrozen.Load() {
				now := time.Now()
				p.Resting = &ProjectResting{Since: now, Tier: "frozen"}
			}
			_ = json.NewEncoder(w).Encode([]Project{p})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/p1":
			p := Project{ID: "p1", Name: "alpha", Slug: "alpha", Class: "large", State: "running", Freezing: projFreezing.Load()}
			if projFreezing.Load() {
				p.OpID = "op-freeze-1"
			}
			if projFrozen.Load() {
				now := time.Now()
				p.Resting = &ProjectResting{Since: now, Tier: "frozen"}
			}
			_ = json.NewEncoder(w).Encode(p)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/p1/freeze":
			postCount.Add(1)
			projFreezing.Store(true)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"op_id":          "op-freeze-1",
				"state":          "freezing",
				"frozen":         false,
				"already_frozen": false,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/projects/p1/ops/op-freeze-1"):
			st := opState.Load().(string)
			_ = json.NewEncoder(w).Encode(Op{
				State:        st,
				Version:      st,
				ProjectState: "running",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	e := &Env{
		Client:  newClient(srv.URL+"/v1", nil),
		Out:     &out,
		ErrOut:  &errOut,
		HomeDir: t.TempDir(),
	}

	// Default async freeze returns immediately once op enters running.
	t0 := time.Now()
	if err := FreezeProjectsCmd(context.Background(), e, FreezeOptions{Projects: []string{"alpha"}}); err != nil {
		t.Fatalf("async freeze failed: %v", err)
	}
	if time.Since(t0) > 2*time.Second {
		t.Fatalf("async freeze blocked too long: %s", time.Since(t0))
	}
	if got := strings.TrimSpace(out.String()); got != "Freezing alpha." {
		t.Fatalf("async freeze output = %q, want %q", got, "Freezing alpha.")
	}

	// Second call while already freezing reports cleanly without a second POST.
	out.Reset()
	if err := FreezeProjectsCmd(context.Background(), e, FreezeOptions{Projects: []string{"alpha"}}); err != nil {
		t.Fatalf("repeat freeze failed: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "alpha is already freezing." {
		t.Fatalf("repeat freeze output = %q, want %q", got, "alpha is already freezing.")
	}
	if postCount.Load() != 1 {
		t.Fatalf("POST /freeze called %d times, want 1", postCount.Load())
	}

	// --wait follows the in-flight freeze op to completion.
	out.Reset()
	go func() {
		time.Sleep(60 * time.Millisecond)
		opState.Store("done")
		projFreezing.Store(false)
		projFrozen.Store(true)
	}()
	if err := FreezeProjectsCmd(context.Background(), e, FreezeOptions{Projects: []string{"alpha"}, Wait: true}); err != nil {
		t.Fatalf("freeze --wait failed: %v", err)
	}
	if got := strings.TrimSpace(out.String()); !strings.HasPrefix(got, "Frozen alpha in ") {
		t.Fatalf("freeze --wait output = %q, want prefix %q", got, "Frozen alpha in ")
	}
}

// TestLongOpRequestsOutliveDefault30sTimeout verifies that WakeProject and
// FreezeProject use postLong so they do not fail prematurely when the default
// Client.HTTP.Timeout is shorter than a slow thaw or legacy sync freeze
// (DECISIONS I-2587).
func TestLongOpRequestsOutliveDefault30sTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/p1/wake":
			_ = json.NewEncoder(w).Encode(map[string]any{"was_resting": true, "wake_ms": 120})
		case "/v1/projects/p1/freeze":
			_ = json.NewEncoder(w).Encode(map[string]any{"frozen": true, "already_frozen": false})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL+"/v1", nil)
	// Shrink default short-request timeout below the 120 ms server delay.
	c.HTTP.Timeout = 40 * time.Millisecond

	if err := c.WakeProject(context.Background(), "p1"); err != nil {
		t.Fatalf("WakeProject hit short client timeout: %v", err)
	}
	res, err := c.FreezeProject(context.Background(), "p1")
	if err != nil {
		t.Fatalf("FreezeProject hit short client timeout: %v", err)
	}
	if !res.Frozen {
		t.Fatalf("FreezeProject legacy sync result = %+v, want frozen=true", res)
	}
}

// TestFreezingProjectStateAndPlanExclusion verifies that a currently freezing
// project displays as "running freezing" and is excluded from machinesToStop
// (DECISIONS I-2587).
func TestFreezingProjectStateAndPlanExclusion(t *testing.T) {
	p := &Project{ID: "p1", Slug: "alpha", Class: "large", State: "running", Freezing: true}
	if got := stateWithFrozen(p); got != "running freezing" {
		t.Fatalf("stateWithFrozen = %q, want %q", got, "running freezing")
	}
	me := &Me{}
	me.Limits.MemoryGB = 8
	chosen := machinesToStop(me, []Project{*p}, "beta", "large", "", "")
	if len(chosen) != 0 {
		t.Fatalf("machinesToStop picked freezing project: %+v", chosen)
	}
}
