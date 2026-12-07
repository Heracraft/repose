package httpapi_test

import (
	"strings"
	"testing"

	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
)

// TestRestoredErofsConfigIsApplied is ENG-431: an Ubuntu (erofs) project
// destroyed and restored, or restored from a snapshot as a new project,
// read its configuration as `building` for good, because its copy of the
// revision waited for a build that an erofs project never runs. It reads
// `applied` once the restored machine runs.
func TestRestoredErofsConfigIsApplied(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-ero", "ero")
	if _, err := e.h.Pool.Exec(ctx, "update users set billing_status = 'exempt' where handle = 'ero'"); err != nil {
		t.Fatal(err)
	}
	host, _ := e.h.AddHost(t, "erofs-01", fakehostd.Options{Erofs: true, Arch: "x86_64"})
	e.h.WaitFor("erofs host", func() bool {
		var ok bool
		err := e.h.Pool.QueryRow(ctx, "select arch = 'x86_64' and 'erofs' = any(features) from hosts where id = $1", host).Scan(&ok)
		return err == nil && ok
	})
	s := strings.Repeat("d", 64)
	if _, err := e.h.Pool.Exec(ctx, `insert into base_versions (version, nix_rev, format, image_amd64_url, image_amd64_sha256, kernel_amd64_url, kernel_amd64_sha256,
		initramfs_amd64_url, initramfs_amd64_sha256, kernel_version, manifest_url) values ('2026.11.22.1', '', 'erofs', 'https://x.test/r', $1, 'https://x.test/k', $1, 'https://x.test/i', $1, '6.8.0', 'https://x.test/m')`, s); err != nil {
		t.Fatal(err)
	}
	// The nix host the env starts with takes no erofs machine, and its
	// first guest's address is the erofs host's first too.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set draining = true where id <> $1", host); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "ero", "class": "small", "guest_runtime": "erofs"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	pid := r.body["id"].(string)
	configStatus := func(id string) string {
		t.Helper()
		r := e.do(t, tok, "GET", "/projects/"+id+"/config/revisions", nil)
		if r.status != 200 || len(r.list) == 0 {
			t.Fatalf("revisions: %d %s", r.status, r.raw)
		}
		return r.list[0].(map[string]any)["status"].(string)
	}
	if st := configStatus(pid); st != "applied" {
		t.Fatalf("created project's config: %s", st)
	}

	// Restored from a snapshot as a new project.
	r = e.do(t, tok, "POST", "/projects/"+pid+"/snapshots", nil)
	if op := e.waitOp(t, r); r.status != 202 || op.State != "done" {
		t.Fatalf("snapshot: %d %s", r.status, r.raw)
	}
	snaps := e.do(t, tok, "GET", "/projects/"+pid+"/snapshots", nil)
	if len(snaps.list) == 0 {
		t.Fatalf("no snapshot: %s", snaps.raw)
	}
	sid := snaps.list[0].(map[string]any)["id"].(string)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/snapshots/"+sid+"/restore", map[string]any{"as_new_project": "ero-copy"})
	if r.status != 202 {
		t.Fatalf("restore as new: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("restore as new op: %+v", op.Error)
	}
	if st := configStatus(r.body["project_id"].(string)); st != "applied" {
		t.Fatalf("copy's config: %s, want applied", st)
	}

	// Destroyed, then restored by name.
	r = e.do(t, tok, "DELETE", "/projects/"+pid, nil)
	if op := e.waitOp(t, r); r.status != 202 || op.State != "done" {
		t.Fatalf("destroy: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects/restore", map[string]any{"slug": "ero"})
	if r.status != 202 {
		t.Fatalf("restore: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("restore op: %+v", op.Error)
	}
	if st := configStatus(r.body["project_id"].(string)); st != "applied" {
		t.Fatalf("restored project's config: %s, want applied", st)
	}
}
