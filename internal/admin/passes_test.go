package admin_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/db/testdb"
)

func TestAdminPassesCreateListShowRevokeGrantEnd(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	run := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		env := &admin.Env{Stdout: &out, Stderr: &errBuf, Actor: "admin:founder"}
		env.SetPool(pool)
		err := admin.Run(ctx, env, args)
		return out.String(), err
	}

	// Create Solo, Plus, Pro passes.
	out, err := run("passes", "create", "--plan", "pro", "--days", "14", "--uses", "3", "--code", "founder-pro", "--note", "Tim")
	if err != nil {
		t.Fatalf("passes create: %v", err)
	}
	if !strings.Contains(out, "https://repose.run/try/founder-pro") || !strings.Contains(out, "plan=pro") {
		t.Fatalf("passes create output: %s", out)
	}

	// List shows active pass.
	out, err = run("passes", "list")
	if err != nil || !strings.Contains(out, "founder-pro") || !strings.Contains(out, "0/3") {
		t.Fatalf("passes list: %v\n%s", err, out)
	}

	// Show displays details.
	out, err = run("passes", "show", "founder-pro")
	if err != nil || !strings.Contains(out, "status:  available") || !strings.Contains(out, "note:    Tim") {
		t.Fatalf("passes show: %v\n%s", err, out)
	}

	// Revoke marks it revoked and hides it from default list, shows with --all.
	if _, err := run("passes", "revoke", "founder-pro"); err != nil {
		t.Fatalf("passes revoke: %v", err)
	}
	out, err = run("passes", "list")
	if err != nil || strings.Contains(out, "founder-pro") {
		t.Fatalf("revoked pass still in default list: %v\n%s", err, out)
	}
	out, err = run("passes", "list", "--all")
	if err != nil || !strings.Contains(out, "founder-pro") || !strings.Contains(out, "revoked") {
		t.Fatalf("revoked pass missing from --all: %v\n%s", err, out)
	}

	// Direct grant + billing show + end on a user handle.
	if _, err := pool.Exec(ctx, `insert into users (id, logto_sub, handle, email, billing_status) values (gen_random_uuid(), 'sub-tim', 'tim', 'tim@example.com', 'none')`); err != nil {
		t.Fatal(err)
	}
	out, err = run("passes", "grant", "tim", "--plan", "plus", "--days", "14", "--note", "DM invite")
	if err != nil || !strings.Contains(out, "granted tim plus pass") {
		t.Fatalf("passes grant: %v\n%s", err, out)
	}
	out, err = run("billing", "show", "tim")
	if err != nil || !strings.Contains(out, "plus active") || !strings.Contains(out, "16 GB running") || !strings.Contains(out, "1x, pass") {
		t.Fatalf("billing show with active pass: %v\n%s", err, out)
	}
	// Active pass holders list includes direct grants.
	out, err = run("passes", "active")
	if err != nil || !strings.Contains(out, "tim") || !strings.Contains(out, "plus") || !strings.Contains(out, "DM invite") {
		t.Fatalf("passes active: %v\n%s", err, out)
	}
	// Extend pass days and upgrade tier.
	out, err = run("passes", "extend", "tim", "--days", "7", "--plan", "pro")
	if err != nil || !strings.Contains(out, "updated tim pass to pro") {
		t.Fatalf("passes extend: %v\n%s", err, out)
	}
	// End pass immediately (even seconds after creation, no check-constraint error).
	out, err = run("passes", "end", "tim")
	if err != nil || !strings.Contains(out, "ended active pass for tim") {
		t.Fatalf("passes end: %v\n%s", err, out)
	}
}
