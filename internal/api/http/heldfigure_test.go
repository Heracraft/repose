package httpapi_test

import (
	"testing"

	"github.com/heracraft/repose/internal/api/store"
)

// review pass 2 on a Mac machine's held figure: no figure when hostd sent
// no footprint for a running machine, 0 only while it rests as a save,
// never above the VM's size (P2-2).
func TestMacHeldFigure(t *testing.T) {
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
}

// I-2698: a Mac whose hostd says it swaps for want of memory is listed
// with the machine that holds the most of it.
func TestHostListNamesWhoHoldsAShortMacsMemory(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-short", "short")
	uid := e.exempt(t, "sub-short")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, features = array_cat(features, '{shared,restart}') where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	for slug, held := range map[string]int64{"small": 2 << 30, "big": 6 << 30, "none": 0} {
		id := store.NewID()
		if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes, vm_size)
			values ($1, $2, $3, $3, 'large', 'running', $4, 1, '{"mem_mib":8192}')`, id, uid, slug, e.h.HostID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into meter_samples (ts, project_id, host_id, state, class, mem_rss) values (now(), $1, $2, 'running', 'large', $3)`, id, e.h.HostID, held); err != nil {
			t.Fatal(err)
		}
	}
	short := func(v bool) map[string]any {
		t.Helper()
		if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set memory_short = $1 where id = $2", v, e.h.HostID); err != nil {
			t.Fatal(err)
		}
		row, _ := e.do(t, tok, "GET", "/hosts", nil).list[0].(map[string]any)
		m, _ := row["memory_short"].(map[string]any)
		return m
	}
	if m := short(false); m != nil {
		t.Fatalf("not short: %v", m)
	}
	if m := short(true); m["most_held_by"] != "big" || m["most_held_bytes"] != float64(6<<30) {
		t.Fatalf("short: %v", m)
	}
	others := func(n int64) {
		t.Helper()
		if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set other_programs_bytes = $1 where id = $2", n, e.h.HostID); err != nil {
			t.Fatal(err)
		}
	}
	others(11 << 30)
	if m := short(true); m["most_held_by"] != nil || m["other_programs_bytes"] != float64(11<<30) {
		t.Fatalf("a program of the Mac's holds more than any machine: %v", m)
	}
	others(4 << 30)
	// Frozen seconds ago, its newest sample still from before.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set resting_since = now(), resting_tier = 'frozen', resting_tier_at = now() where slug = 'big'"); err != nil {
		t.Fatal(err)
	}
	if m := short(true); m["other_programs_bytes"] != float64(4<<30) {
		t.Fatalf("the largest is frozen, others hold 4: %v", m)
	}
	others(0)
	if m := short(true); m["most_held_by"] != "small" {
		t.Fatalf("the largest is frozen: %v", m)
	}
}
