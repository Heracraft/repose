package httpapi_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/scheduler"
)

// TestProjectSamples: the samples route draws the rows hostd sends, as
// fractions of the class, with pressure unknown (null) for a row from a
// guest that predates I-493, and the busiest process names (I-492).
func TestProjectSamples(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-sam", "sam")
	e.subscribe(t, "sub-sam", "")
	if _, err := e.h.Pool.Exec(ctx, "update users set billing_status = 'exempt' where logto_sub = 'sub-sam'"); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "busy", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	e.waitOp(t, r)
	if _, err := e.h.Pool.Exec(ctx, "delete from meter_samples where project_id = $1", id); err != nil {
		t.Fatal(err)
	}

	// Two minutes in one bucket: a large (2 vCPU) machine at full CPU for
	// one minute and half for the next; the newer row carries pressure,
	// the older one predates I-493 (mem_used 0). A third, stopped, row and
	// a row older than the window are left out.
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	ins := func(ts time.Time, state string, cpuNs, memUsed, pressure, wait, disk int64) {
		t.Helper()
		if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, cpu_ns, mem_used, cpu_pressure_us, host_cpu_wait_us, disk_used)
			values ($1, $2, $3, 'large', $4, $5, $6, $7, $8)`, ts, id, state, cpuNs, memUsed, pressure, wait, disk); err != nil {
			t.Fatal(err)
		}
	}
	// A minute of every vCPU the class has, derived rather than written
	// out, so the bucket stays "full, then half" when the class's vCPUs
	// move (DECISIONS I-784) instead of reading as a tenth of a machine.
	busy := int64(scheduler.ClassMilliVCPU("large")) * 60e9 / 1000
	ins(base.Add(5*time.Second), "running", busy, 0, 0, 6e6, 1<<30)
	ins(base.Add(50*time.Second), "running", busy/2, 2<<30, 30e6, 0, 2<<30)
	ins(base.Add(55*time.Second), "stopped", 999e9, 9<<30, 60e6, 60e6, 9<<30)
	ins(time.Now().Add(-2*time.Hour), "running", busy, 1<<30, 60e6, 60e6, 1<<30)
	for _, p := range []struct {
		comm string
		cpu  int64
		rss  int64
		ago  time.Duration
	}{{"node", 200e9, 1 << 30, 0}, {"cc1plus", 300e9, 2 << 20, 0}, {"node", 150e9, 3 << 30, 10 * time.Second}, {"old", 900e9, 1, 3 * time.Hour}} {
		if _, err := e.h.Pool.Exec(ctx, "insert into proc_samples (ts, project_id, comm, cpu_ns, rss) values ($1, $2, $3, $4, $5)",
			time.Now().Add(-p.ago-time.Minute), id, p.comm, p.cpu, p.rss); err != nil {
			t.Fatal(err)
		}
	}

	r = e.do(t, tok, "GET", "/projects/"+id+"/samples", nil)
	if r.status != 200 {
		t.Fatalf("samples: %d %s", r.status, r.raw)
	}
	if r.body["window"] != "1h" || r.body["step_s"].(float64) != 60 || r.body["vcpus"].(float64) != 2 || r.body["memory_bytes"].(float64) != 8<<30 {
		t.Fatalf("header: %s", r.raw)
	}
	pts := r.body["points"].([]any)
	if len(pts) != 1 {
		t.Fatalf("points: %s", r.raw)
	}
	pt := pts[0].(map[string]any)
	if pt["cpu"].(float64) != 0.75 {
		t.Errorf("cpu %v, want 0.75", pt["cpu"])
	}
	if pt["mem_used_bytes"].(float64) != 2<<30 {
		t.Errorf("mem_used_bytes %v, want only the row that reported it", pt["mem_used_bytes"])
	}
	if pt["cpu_pressure"].(float64) != 0.5 {
		t.Errorf("cpu_pressure %v, want 0.5 over the one reporting row", pt["cpu_pressure"])
	}
	if pt["host_cpu_wait"].(float64) != 0.05 {
		t.Errorf("host_cpu_wait %v, want 0.05", pt["host_cpu_wait"])
	}
	if pt["disk_used_bytes"].(float64) != 2<<30 {
		t.Errorf("disk_used_bytes %v", pt["disk_used_bytes"])
	}
	if pt["cores"].(float64) != 1.5 || r.body["ceiling_vcpus"].(float64) != 2 {
		t.Errorf("cores %v, ceiling_vcpus %v; want 1.5 and the class's 2 on a host that does not burst", pt["cores"], r.body["ceiling_vcpus"])
	}
	procs := r.body["procs"].([]any)
	if len(procs) != 2 {
		t.Fatalf("procs: %v", procs)
	}
	first := procs[0].(map[string]any)
	if first["comm"] != "node" || first["cpu_s"].(float64) != 350 || first["rss_max_bytes"].(float64) != 3<<30 {
		t.Fatalf("node not summed over the window: %v", procs)
	}

	// Only old rows: pressure is null, never a false zero.
	if _, err := e.h.Pool.Exec(ctx, "update meter_samples set mem_used = 0 where project_id = $1", id); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "GET", "/projects/"+id+"/samples?window=24h", nil)
	if r.status != 200 || r.body["step_s"].(float64) != 300 {
		t.Fatalf("24h: %d %s", r.status, r.raw)
	}
	for _, p := range r.body["points"].([]any) {
		if v := p.(map[string]any)["cpu_pressure"]; v != nil {
			t.Fatalf("pressure from rows without it: %v", v)
		}
	}

	if r := e.do(t, tok, "GET", "/projects/"+id+"/samples?window=2y", nil); r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("bad window: %d %s", r.status, r.raw)
	}
	other := e.signIn(t, "sub-eve", "eve")
	if r := e.do(t, other, "GET", "/projects/"+id+"/samples", nil); r.status != 404 {
		t.Fatalf("another user's project: %d %s", r.status, r.raw)
	}
}

// TestProjectCarriesRootFilesystem: GET /projects/:id carries the guest's
// root filesystem from the newest sample beside disk_used_bytes, the
// volume's allocated figure, and leaves it out when the sample has none
// (a guest older than I-567).
func TestProjectCarriesRootFilesystem(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-root", "rooted")
	e.subscribe(t, "sub-root", "")
	if _, err := e.h.Pool.Exec(ctx, "update users set billing_status = 'exempt' where logto_sub = 'sub-root'"); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "full", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	e.waitOp(t, r)
	// A minute ahead, so a sample the fake host sends meanwhile is older.
	ts := time.Now().UTC().Add(time.Minute)
	if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, disk_used, root_used, root_size)
		values ($1, $2, 'running', 'large', $3, $4, $5)`, ts, id, int64(39500)<<20, int64(33)<<30, int64(39)<<30); err != nil {
		t.Fatal(err)
	}
	g := e.do(t, tok, "GET", "/projects/"+id, nil)
	if g.body["root_used_bytes"] != float64(int64(33)<<30) || g.body["root_size_bytes"] != float64(int64(39)<<30) {
		t.Fatalf("root %v of %v: %s", g.body["root_used_bytes"], g.body["root_size_bytes"], g.raw)
	}
	if g.body["disk_used_bytes"] != float64(int64(39500)<<20) {
		t.Fatalf("disk_used_bytes %v, want the allocated figure", g.body["disk_used_bytes"])
	}
	if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, disk_used)
		values ($1, $2, 'running', 'large', $3)`, ts.Add(time.Minute), id, int64(1)<<30); err != nil {
		t.Fatal(err)
	}
	g = e.do(t, tok, "GET", "/projects/"+id, nil)
	if _, ok := g.body["root_size_bytes"]; ok {
		t.Fatalf("root_size_bytes from a sample without it: %s", g.raw)
	}
}

// TestOwnHostMachineHasNoSize: a machine on a host its account owns, whose
// hostd shares it, is
// `sized: false` and reports what it uses (`mem_used_bytes`, running
// only), and its samples are drawn against the host's vCPUs and memory,
// since it may use all of them (DECISIONS I-1630, I-1632). The same
// machine on a host repose runs is sized and drawn against its class.
func TestOwnHostMachineHasNoSize(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-own", "own")
	uid := e.exempt(t, "sub-own")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "shared", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	get := func() map[string]any {
		t.Helper()
		g := e.do(t, tok, "GET", "/projects/"+id, nil)
		if g.status != 200 {
			t.Fatalf("get: %d %s", g.status, g.raw)
		}
		return g.body
	}
	if b := get(); b["sized"] != true {
		t.Fatalf("on a host repose runs: sized %v, want true", b["sized"])
	}
	if _, err := e.h.Pool.Exec(ctx, "delete from meter_samples where project_id = $1", id); err != nil {
		t.Fatal(err)
	}
	busy := int64(8) * 60e9 // a minute of 8 vCPUs
	if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, cpu_ns, mem_used)
		values (now(), $1, 'running', 'large', $2, $3)`, id, busy, int64(3<<30)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1, vcpus = 16, mem_bytes = 24::bigint << 30 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	// Owned but its hostd does not share yet: still sized (I-1630).
	if b := get(); b["sized"] != true {
		t.Fatalf("on an owned host that does not share: sized %v, want true", b["sized"])
	}
	shareHost(t, e)
	b := get()
	if b["sized"] != false || b["mem_used_bytes"] != float64(3<<30) || b["class"] != "large" {
		t.Fatalf("on the account's own host: sized %v, mem_used_bytes %v, class %v; want false, 3 GiB, large kept", b["sized"], b["mem_used_bytes"], b["class"])
	}
	s := e.do(t, tok, "GET", "/projects/"+id+"/samples", nil)
	if s.status != 200 || s.body["vcpus"] != float64(16) || s.body["memory_bytes"] != float64(24<<30) {
		t.Fatalf("samples header %s, want the host's 16 vCPUs and 24 GiB", s.raw)
	}
	pts := s.body["points"].([]any)
	if len(pts) == 0 || pts[len(pts)-1].(map[string]any)["cpu"] != 0.5 {
		t.Fatalf("points %v, want 8 of the host's 16 vCPUs, 0.5", pts)
	}
	// Stopped, it uses nothing, and says nothing.
	if _, err := e.h.Pool.Exec(ctx, "update projects set state = 'stopped' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if b := get(); b["sized"] != false || b["mem_used_bytes"] != nil {
		t.Fatalf("stopped on the own host: sized %v, mem_used_bytes %v; want false, absent", b["sized"], b["mem_used_bytes"])
	}
}

// TestNestedOwnedMachineDrawsAgainstItsCores: on a Mac (an aarch64 host
// the account owns, which runs its guests nested), a machine boots with
// two vCPUs (I-1640), so its CPU is a share of those two and not of the
// host's eight: a pegged machine read 23% of the host (review-dash 3,
// I-1654). Memory stays drawn against the host's.
func TestNestedOwnedMachineDrawsAgainstItsCores(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "nested", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	if _, err := e.h.Pool.Exec(ctx, "delete from meter_samples where project_id = $1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, cpu_ns, mem_used)
		values (now(), $1, 'running', 'large', $2, $3)`, id, int64(60e9), int64(1<<30)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1, vcpus = 8, mem_bytes = 12::bigint << 30, arch = 'aarch64' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	shareHost(t, e)
	s := e.do(t, tok, "GET", "/projects/"+id+"/samples", nil)
	if s.status != 200 || s.body["vcpus"] != float64(2) || s.body["memory_bytes"] != float64(12<<30) {
		t.Fatalf("samples header %s, want the machine's 2 vCPUs and the host's 12 GiB", s.raw)
	}
	pts := s.body["points"].([]any)
	if len(pts) == 0 || pts[len(pts)-1].(map[string]any)["cpu"] != 0.5 {
		t.Fatalf("points %v, want one of the machine's two vCPUs, 0.5", pts)
	}
}

// TestDesignTwoMacMachineDrawsAgainstItsVM: on a Mac without the appliance
// the api knows what the machine's VM got (Project.vm, I-1680), so its CPU
// and memory are shares of those, not of D1's two vCPUs nor of the whole
// host (I-1692).
func TestDesignTwoMacMachineDrawsAgainstItsVM(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-mac2", "mac2")
	uid := e.exempt(t, "sub-mac2")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "vz", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	if _, err := e.h.Pool.Exec(ctx, "delete from meter_samples where project_id = $1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, cpu_ns, mem_used)
		values (now(), $1, 'running', 'large', $2, $3)`, id, int64(60e9), int64(1<<30)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1, vcpus = 10, mem_bytes = 24::bigint << 30, arch = 'aarch64' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	shareHost(t, e)
	if _, err := e.h.Pool.Exec(ctx, `update projects set vm_size = '{"vcpus":4,"mem_mib":8192,"full_vcpus":5,"full_mem_mib":8192}'::jsonb where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	s := e.do(t, tok, "GET", "/projects/"+id+"/samples", nil)
	if s.status != 200 || s.body["vcpus"] != float64(4) || s.body["memory_bytes"] != float64(8<<30) {
		t.Fatalf("samples header %s, want the VM's 4 vCPUs and 8 GiB", s.raw)
	}
	pts := s.body["points"].([]any)
	if len(pts) == 0 || pts[len(pts)-1].(map[string]any)["cpu"] != 0.25 {
		t.Fatalf("points %v, want one of the VM's four vCPUs, 0.25", pts)
	}
}

// cr-sec P2-1 (I-1826): a row stored only because the abuse list watches
// it never shows in the user's samples, so a tenant cannot run candidate
// names and read back which ones the operator watches.
func TestSamplesLeaveOutWatchedOnlyRows(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-watchprobe", "watchprobe")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "probe", "class": "small"})
	id := r.body["id"].(string)
	e.waitOp(t, r)
	for _, p := range []struct {
		comm    string
		cpu     int64
		watched bool
	}{{"node", 1e9, false}, {"scanthing", 900e9, true}} {
		if _, err := e.h.Pool.Exec(ctx, "insert into proc_samples (ts, project_id, comm, cpu_ns, rss, watched) values ($1, $2, $3, $4, 1, $5)",
			time.Now().Add(-time.Minute), id, p.comm, p.cpu, p.watched); err != nil {
			t.Fatal(err)
		}
	}
	r = e.do(t, tok, "GET", "/projects/"+id+"/samples", nil)
	if r.status != 200 {
		t.Fatalf("samples: %d %s", r.status, r.raw)
	}
	if strings.Contains(string(r.raw), "scanthing") || !strings.Contains(string(r.raw), `"node"`) {
		t.Fatalf("samples: %s", r.raw)
	}
}

// TestSamplesShowBurst: on a host that names `burst`, a machine using
// idle cores above its class reads above it in `cores` while `cpu` stays
// clamped at 1, the answer's ceiling is the class's (6 for a large), and
// the project's cores_used is the newest minute's, absent while it rests
// and once that minute is stale (DECISIONS I-1902).
func TestSamplesShowBurst(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-burst", "burst")
	e.exempt(t, "sub-burst")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "builds", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set features = array_append(features, $2) where id = $1 and not ($2 = any(features))", e.h.HostID, scheduler.BurstFeature); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "delete from meter_samples where project_id = $1", id); err != nil {
		t.Fatal(err)
	}
	// A minute ahead, so a sample the fake host sends meanwhile is older.
	ts := time.Now().UTC().Add(time.Minute)
	sample := func(ts time.Time, cpuNs int64, resting bool) {
		t.Helper()
		if _, err := e.h.Pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, cpu_ns, resting) values ($1, $2, 'running', 'large', $3, $4)`, ts, id, cpuNs, resting); err != nil {
			t.Fatal(err)
		}
	}
	sample(ts, 354e9, false) // 5.9 cores for a minute

	s := e.do(t, tok, "GET", "/projects/"+id+"/samples", nil)
	if s.status != 200 || s.body["vcpus"] != float64(2) || s.body["ceiling_vcpus"] != scheduler.ClassCeilingVCPUs("large") {
		t.Fatalf("samples header %s, want vcpus 2 and the large ceiling", s.raw)
	}
	pts := s.body["points"].([]any)
	if len(pts) != 1 {
		t.Fatalf("points: %s", s.raw)
	}
	pt := pts[0].(map[string]any)
	if pt["cpu"] != float64(1) || pt["cores"] != 5.9 {
		t.Fatalf("point %v, want cpu clamped at 1 and cores 5.9", pt)
	}
	get := func() map[string]any {
		t.Helper()
		g := e.do(t, tok, "GET", "/projects/"+id, nil)
		if g.status != 200 {
			t.Fatalf("get: %d %s", g.status, g.raw)
		}
		return g.body
	}
	if b := get(); b["cores_used"] != 5.9 {
		t.Fatalf("cores_used %v, want 5.9", b["cores_used"])
	}
	sample(ts.Add(time.Second), 0, true)
	if b := get(); b["cores_used"] != nil {
		t.Fatalf("cores_used %v while resting, want absent", b["cores_used"])
	}
	if _, err := e.h.Pool.Exec(ctx, "update meter_samples set ts = ts - interval '10 minutes', resting = false where project_id = $1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "update projects set started_at = now() - interval '1 hour' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if b := get(); b["cores_used"] != nil {
		t.Fatalf("cores_used %v from a sample minutes old, want absent", b["cores_used"])
	}
}
