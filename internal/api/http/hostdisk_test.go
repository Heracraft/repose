package httpapi_test

import (
	"strings"
	"testing"
	"time"
)

// ENG-395, ENG-403, DECISIONS I-1992: on a host the account owns, GET
// /hosts carries the disk pool its machines share and what is free, and
// a resize past 90 percent of that pool is refused with the figure. The
// fake host's pool is 1 TiB, so the review's `repose resize ... 1T` is
// refused and 900G goes.
func TestOwnedHostDiskIsShownAndBoundsAResize(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-disk", "disk")
	uid := e.exempt(t, "sub-disk")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, name = 'review-x86' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	shareHost(t, e)
	r := e.do(t, tok, "GET", "/hosts", nil)
	if r.status != 200 || !strings.Contains(string(r.raw), `"disk_bytes":1099511627776`) || !strings.Contains(string(r.raw), `"disk_free_bytes":`) {
		t.Fatalf("hosts: %d %s, want disk_bytes 1 TiB and disk_free_bytes", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "e2e-x-b"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(1) << 40})
	if r.status != 400 || errDetail(r, "reason") != "host_disk" || !strings.Contains(errMessage(r), "921G") || !strings.Contains(errMessage(r), "review-x86") {
		t.Fatalf("1T on a 1 TiB pool: %d %s, want 400 host_disk naming 921G and the host", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(900) << 30})
	if r.status != 202 {
		t.Fatalf("900G on a 1 TiB pool: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)
}

// A host repose runs keeps the plan's bound, and GET /hosts lists only
// the account's own hosts, so no fleet pool figure reaches a tenant.
func TestFleetResizeKeepsThePlanBound(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-fleet", "fleet")
	e.exempt(t, "sub-fleet")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "big", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(1) << 40})
	if errDetail(r, "reason") == "host_disk" {
		t.Fatalf("a fleet resize met the owned-host bound: %d %s", r.status, r.raw)
	}
}

// The review's second pass: a Mac's disks are files that hostd neither
// guards nor bounds, so the api's resize bound does not apply there.
func TestMacResizeHasNoPoolBound(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, name = 'mac-mini', provider = 'mac' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	shareHost(t, e)
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "big"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(1) << 40})
	if errDetail(r, "reason") == "host_disk" {
		t.Fatalf("a Mac's resize met the thin-pool bound: %d %s", r.status, r.raw)
	}
}

// The review's second pass: past the mark where LVM refuses a new thin
// volume, GET /hosts and the destroy's answer say the final snapshot may
// be skipped, so a client says so before and when it destroys.
func TestFullOwnedPoolSaysTheSnapshotIsAtRisk(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-risk", "risk")
	uid := e.exempt(t, "sub-risk")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, name = 'review-x86' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	shareHost(t, e)
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "e2e-x-b"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	if r = e.do(t, tok, "GET", "/hosts", nil); strings.Contains(string(r.raw), "snapshot_at_risk") {
		t.Fatalf("an empty pool is at risk: %s", r.raw)
	}
	e.h.Fake.SetPoolFree(100 << 30) // 1 TiB, 90 percent used
	deadline := time.Now().Add(10 * time.Second)
	for {
		if r = e.do(t, tok, "GET", "/hosts", nil); strings.Contains(string(r.raw), `"snapshot_at_risk":true`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hosts at 90 percent: %s", r.raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	r = e.do(t, tok, "DELETE", "/projects/"+pid, nil)
	if r.status != 202 || r.body["final_snapshot_at_risk"] != true {
		t.Fatalf("destroy at 90 percent: %d %s", r.status, r.raw)
	}
}
