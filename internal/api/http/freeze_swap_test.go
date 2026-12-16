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

	// Verify Repo A is running + frozen in Postgres (plan RAM freed).
	var stateA string
	var tierA *string
	if err := e.h.Pool.QueryRow(ctx, "select state, resting_tier from projects where id = $1", idA).Scan(&stateA, &tierA); err != nil {
		t.Fatal(err)
	}
	if stateA != "running" || tierA == nil || *tierA != "frozen" {
		t.Fatalf("repo-a after swap create: state=%q tier=%v, want running/frozen", stateA, tierA)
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
	if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", idB).Scan(&tierBAfter); err != nil {
		t.Fatal(err)
	}
	if tierAAfter != nil {
		t.Fatalf("repo-a still resting after wake swap: %v", *tierAAfter)
	}
	if tierBAfter == nil || *tierBAfter != "frozen" {
		t.Fatalf("repo-b not frozen after wake swap: %v", tierBAfter)
	}

	// Explicit POST /projects/{id}/freeze freezes repo-a and is idempotent on repeat.
	f1 := e.do(t, tok, "POST", "/projects/"+idA+"/freeze", nil)
	if f1.status != http.StatusOK || f1.body["frozen"] != true || f1.body["already_frozen"] != false {
		t.Fatalf("explicit freeze #1: %d %s", f1.status, f1.raw)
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
	if err := e.h.Pool.QueryRow(ctx, "select resting_tier from projects where id = $1", idA).Scan(&tierAAfter); err != nil {
		t.Fatal(err)
	}
	if tierAAfter == nil || *tierAAfter != "frozen" {
		t.Fatalf("repo-a not frozen after start swap: %v", tierAAfter)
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
	if f := e.do(t, tok, "POST", "/projects/"+pid+"/freeze", nil); f.status != http.StatusOK {
		t.Fatalf("freeze: %d %s", f.status, f.raw)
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
	var activeCount int
	if err := e.h.Pool.QueryRow(ctx, `
		select count(*) from projects
		 where destroyed_at is null
		   and state in ('creating', 'building', 'starting', 'running', 'restoring')
		   and coalesce(resting_tier, '') <> 'frozen'`).Scan(&activeCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 1 {
		t.Fatalf("active non-frozen machines after concurrent swap = %d, want 1", activeCount)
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

	// 1. `repose freeze repo-a` freezes repo-a on the real API + Postgres.
	out, errOut, code := runCLI("freeze", "repo-a")
	if code != 0 || !strings.Contains(out, "Frozen repo-a") {
		t.Fatalf("repose freeze repo-a: code=%d out=%q err=%q", code, out, errOut)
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
	// 5. `repose freeze repo-b` then `repose start repo-a` thaws repo-a cleanly!
	if _, errOut, code = runCLI("freeze", "repo-b"); code != 0 {
		t.Fatalf("repose freeze repo-b: code=%d err=%q", code, errOut)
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
