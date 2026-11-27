package httpapi_test

import (
	"testing"
	"time"
)

// review pass 2 on a Mac machine's held figure and the CLI restart path:
// no figure when hostd sent no footprint for a running machine, 0 only
// while it rests as a save, never above the VM's size, and a sample that
// says parked waits_for restart reads parked "restart" (P2-1, P2-2).
func TestMacHeldFigureAndParkedForRestart(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-held", "held")
	uid := e.exempt(t, "sub-held")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, features = array_cat(features, '{shared,restart}') where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "held", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	id := r.body["id"].(string)
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update projects set vm_size = '{"vcpus":5,"mem_mib":8192,"full_vcpus":5,"full_mem_mib":8192}'::jsonb where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	n := 0
	sample := func(cols string, vals ...any) {
		t.Helper()
		n++
		args := append([]any{id, e.h.HostID, n}, vals...)
		q := `insert into meter_samples (ts, project_id, host_id, state, class` + cols + `) values (now() + make_interval(secs => $3), $1, $2, 'running', 'large'`
		for i := range vals {
			q += ", $" + string(rune('4'+i))
		}
		if _, err := e.h.Pool.Exec(e.h.Ctx, q+")", args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func() map[string]any { return e.do(t, tok, "GET", "/projects/"+id, nil).body }

	sample(", mem_rss", int64(0))
	if p := get(); p["mem_used_bytes"] != nil {
		t.Fatalf("running, no footprint read: mem_used_bytes %v, want none", p["mem_used_bytes"])
	}
	sample(", mem_rss", int64(12)<<30)
	if p := get(); p["mem_used_bytes"] != float64(8<<30) {
		t.Fatalf("footprint over the VM's size: %v, want 8 GiB", p["mem_used_bytes"])
	}
	sample(", mem_rss, resting", int64(0), true)
	if p := get(); p["mem_used_bytes"] != float64(0) {
		t.Fatalf("resting as a save: %v, want 0", p["mem_used_bytes"])
	}
	sample(", mem_rss, parked_waiting_since, waits_for", int64(0), "2026-11-27T18:47:20Z", "restart")
	parked, _ := get()["parked"].(map[string]any)
	if parked["waits_for"] != "restart" {
		t.Fatalf("parked for a restart: %v, want waits_for restart", parked)
	}
}

// The CLI's `repose host restart` parks through hostd's control socket, so
// the api hears of it only from hostd's samples, which hostd sends at once
// after the park on a Mac: the machine then reads parked, waiting for the
// restart, and reads running again once hostd says it is restored. Proved
// through the fake hostd and the api's ingest (review pass 2, P2-1).
func TestCLIRestartPathShowsParkedThroughSamples(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-cliparked", "cliparked")
	uid := e.exempt(t, "sub-cliparked")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, features = array_cat(features, '{shared,restart}') where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "cliparked", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	id := r.body["id"].(string)
	var guest string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select guest_id::text from projects where id = $1", id).Scan(&guest); err != nil {
		t.Fatal(err)
	}
	waits := func() any {
		parked, _ := e.do(t, tok, "GET", "/projects/"+id, nil).body["parked"].(map[string]any)
		if parked == nil {
			return nil
		}
		return parked["waits_for"]
	}
	// A sample in the start's own second reads as from before it (I-225).
	time.Sleep(1100 * time.Millisecond)
	e.h.Fake.SetParkedForRestart(guest, true)
	e.h.WaitFor("parked for the restart", func() bool { return waits() == "restart" })
	// The api keys samples by the second (I-448).
	time.Sleep(1100 * time.Millisecond)
	e.h.Fake.SetParkedForRestart(guest, false)
	e.h.WaitFor("running again", func() bool { return waits() == nil })
}
