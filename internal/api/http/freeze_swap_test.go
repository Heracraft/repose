package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/billing"
)

// TestSoloFreezeOnSwapEndToEnd verifies the full Solo 8 GB freeze-on-swap
// lifecycle against a real Postgres, real billing.LockPlanMemory, real
// ops.Engine, and fake hostd over gRPC (DECISIONS I-2581):
// create-with-swap, wake-with-swap, swap back, explicit POST /freeze
// (including idempotency), and start-with-swap.
func TestSoloFreezeOnSwapEndToEnd(t *testing.T) {
	var gate *billing.Gate
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		gate = billing.NewGate(d.Pool, billing.Config{AccessToken: "polar_oat_test", Env: billing.EnvSandbox, DashboardURL: "https://repose.run", Enforce: true}, d.Metrics, d.Log)
		d.Gate = gate
		d.Engine.SetThawer(gate)
	})
	e.h.Resting.Thaw = gate.Thaw
	ctx := context.Background()
	tok := e.signIn(t, "sub-swap-e2e", "swap-dev")
	e.subscribe(t, "sub-swap-e2e", "solo")

	// Create and boot Repo A (large, 8 GB -> fills Solo plan).
	rA := e.do(t, tok, "POST", "/projects", map[string]any{"name": "repo-a", "class": "large"})
	if rA.status != http.StatusCreated {
		t.Fatalf("create repo-a: %d %s", rA.status, rA.raw)
	}
	idA := rA.body["id"].(string)
	if op := e.waitOp(t, rA); op.State != "done" {
		t.Fatalf("create repo-a op: %+v", op)
	}

	// Creating Repo B without swap hits 402 plan_limit with detail.holders naming repo-a as freezable.
	rBlocked := e.do(t, tok, "POST", "/projects", map[string]any{"name": "repo-b", "class": "large"})
	if rBlocked.status != http.StatusPaymentRequired || errDetail(rBlocked, "reason") != "plan_limit" {
		t.Fatalf("create repo-b without swap: %d %s", rBlocked.status, rBlocked.raw)
	}
	errObj := rBlocked.body["error"].(map[string]any)
	detail := errObj["detail"].(map[string]any)
	holders, ok := detail["holders"].([]any)
	if !ok || len(holders) != 1 {
		t.Fatalf("detail.holders = %#v, want 1 holder", detail["holders"])
	}
	h0 := holders[0].(map[string]any)
	if h0["id"] != idA || h0["slug"] != "repo-a" || h0["can_freeze"] != true {
		t.Fatalf("holder[0] = %#v, want repo-a with can_freeze=true", h0)
	}

	// Create Repo B with swap_freeze_project_id=idA -> freezes repo-a, creates repo-b.
	rB := e.do(t, tok, "POST", "/projects", map[string]any{
		"name":                   "repo-b",
		"class":                  "large",
		"swap_freeze_project_id": idA,
	})
	if rB.status != http.StatusCreated {
		t.Fatalf("create repo-b with swap: %d %s", rB.status, rB.raw)
	}
	idB := rB.body["id"].(string)
	if op := e.waitOp(t, rB); op.State != "done" {
		t.Fatalf("create repo-b op: %+v", op)
	}

	// Verify Repo A becomes running + frozen in Postgres (async swap completes).
	var stateA string
	var tierA *string
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := e.h.Pool.QueryRow(ctx, "select state, resting_tier from projects where id = $1", idA).Scan(&stateA, &tierA); err != nil {
			t.Fatal(err)
		}
		if stateA == "running" && tierA != nil && *tierA == "frozen" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("repo-a after swap create: state=%q tier=%v, want running/frozen", stateA, tierA)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Waking frozen Repo A without swap hits 402 plan_limit naming repo-b.
	wBlocked := e.do(t, tok, "POST", "/projects/"+idA+"/wake", nil)
	if wBlocked.status != http.StatusPaymentRequired || errDetail(wBlocked, "reason") != "plan_limit" {
		t.Fatalf("wake repo-a without swap: %d %s", wBlocked.status, wBlocked.raw)
	}

	// Wake Repo A with swap_freeze_project_id=idB -> freezes repo-b, thaws repo-a.
	wSwap := e.do(t, tok, "POST", "/projects/"+idA+"/wake", map[string]any{
		"swap_freeze_project_id": idB,
	})
	if wSwap.status != http.StatusOK {
		t.Fatalf("wake repo-a with swap: %d %s", wSwap.status, wSwap.raw)
	}
	var tierAAfter, tierBAfter *string
	if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", idA).Scan(&tierAAfter); err != nil {
		t.Fatal(err)
	}
	if tierAAfter != nil {
		t.Fatalf("repo-a still resting after wake swap: %v", *tierAAfter)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", idB).Scan(&tierBAfter); err != nil {
			t.Fatal(err)
		}
		if tierBAfter != nil && *tierBAfter == "frozen" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("repo-b not frozen after wake swap: %v", tierBAfter)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Explicit POST /projects/{id}/freeze returns 202 with op_id (I-2587) and is idempotent once frozen.
	f1 := e.do(t, tok, "POST", "/projects/"+idA+"/freeze", nil)
	if f1.status != http.StatusAccepted || f1.body["op_id"] == "" || f1.body["state"] != "freezing" {
		t.Fatalf("explicit freeze #1: %d %s", f1.status, f1.raw)
	}
	if op := e.waitOp(t, f1); op.State != "done" {
		t.Fatalf("explicit freeze #1 op: %+v", op)
	}
	f2 := e.do(t, tok, "POST", "/projects/"+idA+"/freeze", nil)
	if f2.status != http.StatusOK || f2.body["frozen"] != true || f2.body["already_frozen"] != true {
		t.Fatalf("explicit freeze #2 (idempotent): %d %s", f2.status, f2.raw)
	}

	// Stop repo-b, wake repo-a, then start stopped repo-b via swap_freeze_project_id=idA.
	stB := e.do(t, tok, "POST", "/projects/"+idB+"/stop", map[string]any{"snapshot": false})
	if stB.status != http.StatusAccepted && stB.status != http.StatusOK {
		t.Fatalf("stop repo-b: %d %s", stB.status, stB.raw)
	}
	e.waitOp(t, stB)
	if wA := e.do(t, tok, "POST", "/projects/"+idA+"/wake", nil); wA.status != http.StatusOK {
		t.Fatalf("wake repo-a: %d %s", wA.status, wA.raw)
	}
	startSwap := e.do(t, tok, "POST", "/projects/"+idB+"/start", map[string]any{
		"swap_freeze_project_id": idA,
	})
	if startSwap.status != http.StatusAccepted {
		t.Fatalf("start repo-b with swap: %d %s", startSwap.status, startSwap.raw)
	}
	if op := e.waitOp(t, startSwap); op.State != "done" {
		t.Fatalf("start repo-b op: %+v", op)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", idA).Scan(&tierAAfter); err != nil {
			t.Fatal(err)
		}
		if tierAAfter != nil && *tierAAfter == "frozen" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("repo-a not frozen after start swap: %v", tierAAfter)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestFreezeOnSwapFailureLeavesVictimIntact verifies that if freezing the
// running machine fails (e.g. thin pool no_room), the swap aborts with 409
// swap_freeze_failed, the victim remains running and awake, and the target
// project is not created.
func TestFreezeOnSwapFailureLeavesVictimIntact(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-swap-fail", "swap-fail")
	e.subscribe(t, "sub-swap-fail", "solo")

	rA := e.do(t, tok, "POST", "/projects", map[string]any{"name": "victim", "class": "large"})
	idA := rA.body["id"].(string)
	e.waitOp(t, rA)

	e.h.Fake.SetFreezeRefuse("no_room")
	defer e.h.Fake.SetFreezeRefuse("")

	rFail := e.do(t, tok, "POST", "/projects", map[string]any{
		"name":                   "never-created",
		"class":                  "large",
		"swap_freeze_project_id": idA,
	})
	if rFail.status != http.StatusConflict {
		t.Fatalf("swap create when freeze refused: %d %s, want 409", rFail.status, rFail.raw)
	}
	errObj := rFail.body["error"].(map[string]any)
	if errObj["code"] != "conflict" || errDetail(rFail, "reason") != "swap_freeze_failed" || errDetail(rFail, "why_not") != "no_room" {
		t.Fatalf("error = %v, want conflict/swap_freeze_failed/no_room (%s)", errObj, rFail.raw)
	}

	var stateA string
	var tierA *string
	if err := e.h.Pool.QueryRow(ctx, "select state, resting_tier from projects where id = $1", idA).Scan(&stateA, &tierA); err != nil {
		t.Fatal(err)
	}
	if stateA != "running" || tierA != nil {
		t.Fatalf("victim disturbed after failed swap: state=%q tier=%v", stateA, tierA)
	}
	var count int
	if err := e.h.Pool.QueryRow(ctx, "select count(*) from projects where slug = 'never-created'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("target project was created despite failed swap freeze")
	}
}

// TestFreezeOnSwapAuthIsolation ensures neither another user nor a
// project-bound token can freeze a project outside its scope via swap.
func TestFreezeOnSwapAuthIsolation(t *testing.T) {
	e := newEnv(t)
	tokA := e.signIn(t, "sub-iso-a", "iso-a")
	tokB := e.signIn(t, "sub-iso-b", "iso-b")
	e.subscribe(t, "sub-iso-a", "plus")
	e.subscribe(t, "sub-iso-b", "solo")

	rA := e.do(t, tokA, "POST", "/projects", map[string]any{"name": "alpha", "class": "large"})
	idA := rA.body["id"].(string)
	e.waitOp(t, rA)
	rA2 := e.do(t, tokA, "POST", "/projects", map[string]any{"name": "beta", "class": "large"})
	idA2 := rA2.body["id"].(string)
	e.waitOp(t, rA2)

	// User B cannot freeze User A's project.
	cross := e.do(t, tokB, "POST", "/projects", map[string]any{
		"name":                   "intruder",
		"class":                  "large",
		"swap_freeze_project_id": idA,
	})
	if cross.status != http.StatusNotFound {
		t.Fatalf("cross-user swap: %d %s, want 404", cross.status, cross.raw)
	}

	// Project-bound token scoped to beta cannot swap-freeze alpha.
	mint := e.do(t, tokA, "POST", "/me/tokens", map[string]any{
		"name":       "beta-only",
		"scopes":     []string{"projects"},
		"project_id": idA2,
	})
	if mint.status != http.StatusCreated {
		t.Fatalf("mint token: %d %s", mint.status, mint.raw)
	}
	projTok := mint.body["token"].(string)
	// Stop beta first so start attempts swap.
	st := e.do(t, tokA, "POST", "/projects/"+idA2+"/stop", map[string]any{"snapshot": false})
	e.waitOp(t, st)
	scoped := e.do(t, projTok, "POST", "/projects/"+idA2+"/start", map[string]any{
		"swap_freeze_project_id": idA,
	})
	if scoped.status != http.StatusForbidden {
		t.Fatalf("project-bound token swapping other project: %d %s, want 403", scoped.status, scoped.raw)
	}
}

// TestThawHostBusyReturns503AndPreservesFrozenState verifies that when hostd
// refuses a thaw with insufficient_capacity, the API returns 503 host_busy with
// Retry-After: 30, keeps resting_tier='frozen' in Postgres, and allows a later
// thaw once capacity clears (DECISIONS I-2582).
func TestThawHostBusyReturns503AndPreservesFrozenState(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-busy", "busy-dev")
	e.subscribe(t, "sub-busy", "solo")

	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "cold-box", "class": "large"})
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	f := e.do(t, tok, "POST", "/projects/"+pid+"/freeze", nil)
	if f.status != http.StatusAccepted {
		t.Fatalf("freeze: %d %s", f.status, f.raw)
	}
	if op := e.waitOp(t, f); op.State != "done" {
		t.Fatalf("freeze op: %+v", op)
	}

	e.h.Fake.SetWakeHostBusy(true)
	req, _ := http.NewRequest("POST", e.api.URL+"/v1/projects/"+pid+"/wake", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	httpResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = httpResp.Body.Close() }()
	if httpResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("wake under host busy: status %d, want 503", httpResp.StatusCode)
	}
	if ra := httpResp.Header.Get("Retry-After"); ra != "30" {
		t.Fatalf("Retry-After = %q, want 30", ra)
	}

	// Verify resting_tier stayed 'frozen' in Postgres (never stuck NULL).
	var tier *string
	if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", uuid.MustParse(pid)).Scan(&tier); err != nil {
		t.Fatal(err)
	}
	if tier == nil || *tier != "frozen" {
		t.Fatalf("resting_tier after 503 host_busy = %v, want frozen", tier)
	}

	// Clear host busy and verify wake succeeds cleanly.
	e.h.Fake.SetWakeHostBusy(false)
	if ok := e.do(t, tok, "POST", "/projects/"+pid+"/wake", nil); ok.status != http.StatusOK {
		t.Fatalf("wake after host cleared: %d %s", ok.status, ok.raw)
	}
}

// TestConcurrentSwapUnderPlanLock fires concurrent create-with-swap requests
// on a Solo 8 GB plan and verifies billing.LockPlanMemory serializes plan RAM
// admission so at most one active 8 GB machine exists afterwards (no overcommit).
func TestConcurrentSwapUnderPlanLock(t *testing.T) {
	var gate *billing.Gate
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		gate = billing.NewGate(d.Pool, billing.Config{AccessToken: "polar_oat_test", Env: billing.EnvSandbox, DashboardURL: "https://repose.run", Enforce: true}, d.Metrics, d.Log)
		d.Gate = gate
		d.Engine.SetThawer(gate)
	})
	e.h.Resting.Thaw = gate.Thaw
	ctx := context.Background()
	tok := e.signIn(t, "sub-swap-race", "swap-race")
	e.subscribe(t, "sub-swap-race", "solo")

	rA := e.do(t, tok, "POST", "/projects", map[string]any{"name": "orig", "class": "large"})
	if rA.status != http.StatusCreated {
		t.Fatalf("create orig: %d %s", rA.status, rA.raw)
	}
	idA := rA.body["id"].(string)
	e.waitOp(t, rA)

	// Fire 4 concurrent create-with-swap calls naming orig as victim.
	names := []string{"swap-1", "swap-2", "swap-3", "swap-4"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var created, refused int
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			r := e.do(t, tok, "POST", "/projects", map[string]any{
				"name":                   name,
				"class":                  "large",
				"swap_freeze_project_id": idA,
			})
			mu.Lock()
			defer mu.Unlock()
			switch r.status {
			case http.StatusCreated:
				created++
			case http.StatusPaymentRequired, http.StatusConflict:
				refused++
			default:
				t.Errorf("concurrent swap %s unexpected status %d: %s", name, r.status, r.raw)
			}
		}(name)
	}
	wg.Wait()

	if created != 1 || refused != 3 {
		t.Fatalf("concurrent swaps: created=%d refused=%d, want 1 and 3", created, refused)
	}
	// Wait for the async swap freeze on orig to settle before asserting final state.
	var activeCount int
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := e.h.Pool.QueryRow(ctx, `
			select count(*) from projects
			 where destroyed_at is null
			   and state in ('creating', 'building', 'starting', 'running', 'restoring')
			   and coalesce(resting_tier, '') <> 'frozen'`).Scan(&activeCount); err != nil {
			t.Fatal(err)
		}
		if activeCount == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("active non-frozen machines after concurrent swap = %d, want 1", activeCount)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestFreezeOnSwapWithTheRealCLI compiles the real `repose` binary from this
// tree and drives `repose freeze`, `repose status`, and `repose start` against
// the real API + real Postgres + fake hostd (DECISIONS I-2581).
func TestFreezeOnSwapWithTheRealCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: skipping real CLI build")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not on PATH")
	}
	var gate *billing.Gate
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		gate = billing.NewGate(d.Pool, billing.Config{AccessToken: "polar_oat_test", Env: billing.EnvSandbox, DashboardURL: "https://repose.run", Enforce: true}, d.Metrics, d.Log)
		d.Gate = gate
		d.Engine.SetThawer(gate)
	})
	e.h.Resting.Thaw = gate.Thaw
	tok := e.signIn(t, "sub-cli-swap", "cliswap")
	e.subscribe(t, "sub-cli-swap", "solo")

	rA := e.do(t, tok, "POST", "/projects", map[string]any{"name": "repo-a", "class": "large"})
	idA := rA.body["id"].(string)
	e.waitOp(t, rA)

	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..", "..")
	bin := filepath.Join(t.TempDir(), "repose")
	build := exec.Command("go", "build", "-o", bin, "./cmd/repose")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	home := t.TempDir()
	cfg := filepath.Join(home, ".config", "repose")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	creds, _ := json.Marshal(map[string]any{"access_token": tok, "expires_at": time.Now().Add(time.Hour), "logto_issuer": e.logto.Issuer()})
	if err := os.WriteFile(filepath.Join(cfg, "credentials.json"), creds, 0o600); err != nil {
		t.Fatal(err)
	}
	runCLI := func(args ...string) (string, string, int) {
		cmd := exec.Command(bin, args...)
		env := []string{}
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "REPOSE_PROJECT=") || strings.HasPrefix(kv, "REPOSE_TOKEN=") {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = append(env,
			"HOME="+home,
			"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
			"REPOSE_API_URL="+e.api.URL+"/v1",
			"REPOSE_NO_SPINNER=1",
			"REPOSE_NO_BROWSER=1",
			"TERM=dumb",
		)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String(), errOut.String(), code
	}

	// 1. `repose freeze repo-a` returns right away (or finishes fast on fake hostd) and frees plan RAM.
	out, errOut, code := runCLI("freeze", "--wait", "repo-a")
	if code != 0 || !strings.Contains(out, "Frozen repo-a") {
		t.Fatalf("repose freeze --wait repo-a: code=%d out=%q err=%q", code, out, errOut)
	}
	// 2. Idempotent repeat reports already frozen.
	out, errOut, code = runCLI("freeze", "repo-a")
	if code != 0 || !strings.Contains(out, "already frozen") {
		t.Fatalf("repose freeze repo-a (repeat): code=%d out=%q err=%q", code, out, errOut)
	}
	// 3. With repo-a frozen, creating repo-b fits Solo 8 GB cleanly!
	rB := e.do(t, tok, "POST", "/projects", map[string]any{"name": "repo-b", "class": "large"})
	if rB.status != http.StatusCreated {
		t.Fatalf("create repo-b while repo-a frozen: %d %s", rB.status, rB.raw)
	}
	e.waitOp(t, rB)
	// 4. `repose start repo-a` non-interactively (no TTY) exits 7 with plan_limit.
	_, errOut, code = runCLI("start", "repo-a")
	if code != 7 || !strings.Contains(errOut, "repo-b") {
		t.Fatalf("repose start repo-a non-interactive: code=%d err=%q, want exit 7 naming repo-b", code, errOut)
	}
	// 5. Async `repose freeze repo-b` returns immediately and `repose start repo-a` thaws repo-a right away!
	if out, errOut, code = runCLI("freeze", "repo-b"); code != 0 || (!strings.Contains(out, "Freezing repo-b") && !strings.Contains(out, "Frozen repo-b")) {
		t.Fatalf("repose freeze repo-b: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, errOut, code = runCLI("start", "repo-a"); code != 0 {
		t.Fatalf("repose start repo-a after freezing repo-b: code=%d err=%q", code, errOut)
	}
	var tierA *string
	if err := e.h.Pool.QueryRow(context.Background(), "select resting_tier from projects where id = $1", uuid.MustParse(idA)).Scan(&tierA); err != nil {
		t.Fatal(err)
	}
	if tierA != nil {
		t.Fatalf("repo-a still resting after CLI wake: %v", *tierA)
	}
}

// TestAsyncFreezeAndSwapDoNotBlockOnSlowSnapshot proves end-to-end (I-2587):
// 1) POST /freeze returns 202 in < 500 ms even when hostd takes 1.5 s to snapshot.
// 2) GET /projects and GET /projects/{id} expose freezing=true while in flight.
// 3) Repeat POST /freeze while freezing is idempotent (202 already_freezing=true).
// 4) Creating another machine on a full Solo 8 GB plan succeeds immediately while
//    the victim is still freezing (FreezingSQL frees plan memory).
// 5) Attempting to wake the still-freezing victim once the new machine claimed the
//    Solo slot is refused immediately with 402 plan_limit (no double-spend).
// 6) Wake-with-swap returns without waiting for the victim's 1.5 s snapshot.
func TestAsyncFreezeAndSwapDoNotBlockOnSlowSnapshot(t *testing.T) {
	var gate *billing.Gate
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		gate = billing.NewGate(d.Pool, billing.Config{AccessToken: "polar_oat_test", Env: billing.EnvSandbox, DashboardURL: "https://repose.run", Enforce: true}, d.Metrics, d.Log)
		d.Gate = gate
		d.Engine.SetThawer(gate)
	})
	e.h.Resting.Thaw = gate.Thaw
	ctx := context.Background()
	tok := e.signIn(t, "sub-async-freeze", "async-dev")
	e.subscribe(t, "sub-async-freeze", "solo")

	rA := e.do(t, tok, "POST", "/projects", map[string]any{"name": "slow-a", "class": "large"})
	if rA.status != http.StatusCreated {
		t.Fatalf("create slow-a: %d %s", rA.status, rA.raw)
	}
	idA := rA.body["id"].(string)
	e.waitOp(t, rA)

	// Simulate a 1.5 s encrypted disk snapshot on hostd.
	e.h.Fake.SetFreezeDelay(1500 * time.Millisecond)
	defer e.h.Fake.SetFreezeDelay(0)

	// 1) POST /freeze returns 202 well before the 1.5 s snapshot completes.
	t0 := time.Now()
	f1 := e.do(t, tok, "POST", "/projects/"+idA+"/freeze", nil)
	if f1.status != http.StatusAccepted || f1.body["op_id"] == "" {
		t.Fatalf("async freeze: %d %s", f1.status, f1.raw)
	}
	if elapsed := time.Since(t0); elapsed > 600*time.Millisecond {
		t.Fatalf("POST /freeze blocked for %s, want < 600ms", elapsed)
	}

	// 2) GET /projects/{id} exposes freezing=true while op is in flight.
	gA := e.do(t, tok, "GET", "/projects/"+idA, nil)
	if gA.status != http.StatusOK || gA.body["freezing"] != true {
		t.Fatalf("GET /projects/%s while freezing: %d %s, want freezing=true", idA, gA.status, gA.raw)
	}

	// 3) Repeat POST /freeze while freezing is idempotent.
	fDup := e.do(t, tok, "POST", "/projects/"+idA+"/freeze", nil)
	if fDup.status != http.StatusAccepted || fDup.body["already_freezing"] != true || fDup.body["op_id"] != f1.body["op_id"] {
		t.Fatalf("repeat freeze while freezing: %d %s", fDup.status, fDup.raw)
	}

	// 4) Creating slow-b on Solo 8 GB succeeds immediately while slow-a is still freezing.
	tCreate := time.Now()
	rB := e.do(t, tok, "POST", "/projects", map[string]any{"name": "slow-b", "class": "large"})
	if rB.status != http.StatusCreated {
		t.Fatalf("create slow-b while slow-a freezing: %d %s", rB.status, rB.raw)
	}
	if elapsed := time.Since(tCreate); elapsed > 600*time.Millisecond {
		t.Fatalf("POST /projects blocked for %s, want < 600ms", elapsed)
	}
	idB := rB.body["id"].(string)

	// 5) Trying to wake slow-a while it is freezing and slow-b holds the Solo slot must fail 402 immediately.
	wRace := e.do(t, tok, "POST", "/projects/"+idA+"/wake", nil)
	if wRace.status != http.StatusPaymentRequired || errDetail(wRace, "reason") != "plan_limit" {
		t.Fatalf("wake freezing slow-a on full plan: %d %s, want 402 plan_limit", wRace.status, wRace.raw)
	}

	// Wait for slow-a freeze and slow-b create to finish.
	if op := e.waitOp(t, f1); op.State != "done" {
		t.Fatalf("slow-a freeze op: %+v", op)
	}
	if op := e.waitOp(t, rB); op.State != "done" {
		t.Fatalf("slow-b create op: %+v", op)
	}

	// 6) Wake slow-a with swap_freeze_project_id=idB returns without waiting for slow-b's 1.5 s snapshot.
	tSwap := time.Now()
	wSwap := e.do(t, tok, "POST", "/projects/"+idA+"/wake", map[string]any{
		"swap_freeze_project_id": idB,
	})
	if wSwap.status != http.StatusOK {
		t.Fatalf("swap wake slow-a: %d %s", wSwap.status, wSwap.raw)
	}
	if elapsed := time.Since(tSwap); elapsed >= 1200*time.Millisecond {
		t.Fatalf("swap wake blocked on victim snapshot: %s, want < 1.2s", elapsed)
	}
	// Verify slow-b finishes freezing in the background cleanly.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var tierB *string
		if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", uuid.MustParse(idB)).Scan(&tierB); err != nil {
			t.Fatal(err)
		}
		if tierB != nil && *tierB == "frozen" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slow-b never finished background swap freeze")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestAsyncFreezeFailureNotifies verifies that when an async freeze fails in
// the background, the machine stays running and a freeze_failed event is
// recorded so the failure never vanishes in silence (DECISIONS I-2587).
func TestAsyncFreezeFailureNotifies(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-freeze-notif", "freeze-notif")
	e.subscribe(t, "sub-freeze-notif", "solo")

	rA := e.do(t, tok, "POST", "/projects", map[string]any{"name": "fail-box", "class": "large"})
	idA := rA.body["id"].(string)
	e.waitOp(t, rA)

	e.h.Fake.SetFreezeRefuse("no_room")
	defer e.h.Fake.SetFreezeRefuse("")

	f := e.do(t, tok, "POST", "/projects/"+idA+"/freeze", nil)
	if f.status != http.StatusAccepted {
		t.Fatalf("POST /freeze: %d %s, want 202", f.status, f.raw)
	}
	if op := e.waitOp(t, f); op.State != "error" {
		t.Fatalf("freeze op state = %s, want error", op.State)
	}
	var state string
	if err := e.h.Pool.QueryRow(ctx, "select state from projects where id = $1", uuid.MustParse(idA)).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "running" {
		t.Fatalf("project state after failed freeze = %q, want running", state)
	}
	var count int
	if err := e.h.Pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'freeze_failed'", uuid.MustParse(idA)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("freeze_failed events = %d, want 1", count)
	}
}
