package httpapi_test

import (
	"strings"
	"testing"
	"time"

	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
)

// ubuntuHost is a host that boots published images, one of which exists, and
// nothing else to place a machine on.
func ubuntuHost(t *testing.T, e *env) *fakehostd.Fake {
	t.Helper()
	host, fake := e.h.AddHost(t, "mini", fakehostd.Options{Erofs: true, Arch: "x86_64"})
	e.h.WaitFor("erofs host", func() bool {
		var ok bool
		err := e.h.Pool.QueryRow(e.h.Ctx, "select 'erofs' = any(features) from hosts where id = $1", host).Scan(&ok)
		return err == nil && ok
	})
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into base_versions (version, nix_rev, format, image_amd64_url, image_amd64_sha256, kernel_amd64_url, kernel_amd64_sha256,
		initramfs_amd64_url, initramfs_amd64_sha256, kernel_version, manifest_url) values ('2026.11.22.1', '', 'erofs', 'https://x.test/r', $1, 'https://x.test/k', $1, 'https://x.test/i', $1, '6.8.0', 'https://x.test/m')`,
		strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update users set billing_status = 'exempt'"); err != nil { // may choose the runtime
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set draining = true where id <> $1", host); err != nil {
		t.Fatal(err)
	}
	return fake
}

// A first machine whose Ubuntu did not arrive is created by the next start,
// however often that takes (I-2677). It used to be started, and its host
// answered that it has no such machine, for ever.
func TestStartAfterAFailedDownloadCreates(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-again", "again")
	fake := ubuntuHost(t, e)
	fake.SetBaseDownload(20*time.Millisecond, "base_download_failed")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app", "class": "small", "guest_runtime": "erofs"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "error" {
		t.Fatalf("the first create: %s", op.State)
	}
	for range 2 {
		r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
		if r.status != 202 || r.body["create"] != true {
			t.Fatalf("start: %d %s", r.status, r.raw)
		}
		if op := e.waitOp(t, r); op.State != "error" || op.Error["code"] != "base_download_failed" {
			t.Fatalf("still no line: %s %+v", op.State, op.Error)
		}
	}
	// A machine its host had made and could not boot is one it goes on with.
	fake.SetBaseDownload(0, "")
	fake.SetFail("CreateGuest", "boot_failed")
	r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if op := e.waitOp(t, r); op.State != "error" {
		t.Fatalf("a boot told to fail: %s", op.State)
	}
	fake.SetFail("CreateGuest", "")
	r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("with the line back: %+v", op.Error)
	}
	// It ran, so from here on a failure is a restart's to mend: what its host
	// has of it is the user's.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set state = 'error' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	if r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil); r.body["restart"] != true || r.body["create"] == true {
		t.Fatalf("start of a machine that ran: %s", r.raw)
	}
}

// A start that waits for the base says so in its op, and each percent ends a
// held read (I-2677).
func TestAStartSaysHowMuchOfTheBaseIsThere(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-wait", "wait")
	fake := ubuntuHost(t, e)
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app", "class": "small", "guest_runtime": "erofs"})
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/stop", nil)
	e.waitOp(t, r)
	fake.SetBaseDownload(2*time.Second, "")
	r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	op, seen := r.body["op_id"].(string), ""
	said := map[float64]bool{}
	for {
		r = e.do(t, tok, "GET", "/projects/"+pid+"/ops/"+op+"?wait=5s&seen="+seen, nil)
		if b, ok := r.body["base_download"].(map[string]any); ok {
			said[b["percent"].(float64)] = true
		}
		if r.body["state"] == "done" {
			break
		}
		if r.status != 200 || r.body["state"] == "error" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		seen = r.body["version"].(string)
	}
	if len(said) < 5 {
		t.Fatalf("the held reads named %d percentages", len(said))
	}
	if r.body["base_download"] != nil {
		t.Error("a finished start still downloads")
	}
}
