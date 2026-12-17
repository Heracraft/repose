package admin_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/kv"
	"github.com/heracraft/repose/internal/keys"
)

func TestSecretsRewrapVerifyAndKeysInit(t *testing.T) {
	ctx := context.Background()

	// 1. Test `repose-admin keys init --dir <dir>` (no DB required).
	keyDir := t.TempDir()
	var out, errBuf bytes.Buffer
	env := &admin.Env{Stdout: &out, Stderr: &errBuf}
	if err := admin.Run(ctx, env, []string{"keys", "init", "--dir", keyDir}); err != nil {
		t.Fatalf("keys init: %v", err)
	}
	for _, p := range keys.AllPurposes {
		sub := filepath.Join(keyDir, p)
		entries, err := os.ReadDir(sub)
		if err != nil || len(entries) != 1 {
			t.Fatalf("purpose %s entries=%v err=%v", p, entries, err)
		}
		if !strings.Contains(out.String(), p) || !strings.Contains(out.String(), "created") {
			t.Fatalf("keys init output missing %s/created:\n%s", p, out.String())
		}
	}
	// Second run is idempotent ("existing").
	out.Reset()
	if err := admin.Run(ctx, env, []string{"keys", "init", "--dir", keyDir}); err != nil {
		t.Fatalf("keys init second run: %v", err)
	}
	if strings.Contains(out.String(), "created") || !strings.Contains(out.String(), "existing") {
		t.Fatalf("second keys init should report existing:\n%s", out.String())
	}

	// 2. Test `repose-admin secrets rewrap --verify` against Postgres.
	pool := testdb.Open(t)
	fk := kv.New()
	st := secrets.New(pool, fk)

	uid := uuid.Must(uuid.NewV7()).String()
	pid := uuid.Must(uuid.NewV7()).String()
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", uid, "rewrap-u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes) values ($1, $2, 'p', 'rewrap-p1', 'large', 'stopped', 1)", pid, uid); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(ctx, uid, pid, "TOKEN", []byte("val")); err != nil {
		t.Fatal(err)
	}
	fk.BumpVersion()

	out.Reset()
	errBuf.Reset()
	dbEnv := &admin.Env{Stdout: &out, Stderr: &errBuf, KV: fk}
	dbEnv.SetPool(pool)
	if err := admin.Run(ctx, dbEnv, []string{"secrets", "rewrap", "--verify"}); err != nil {
		t.Fatalf("secrets rewrap --verify: %v\nstdout: %s", err, out.String())
	}
	got := out.String()
	for _, tbl := range []string{"secrets", "account_secrets", "webhook_routes", "slack_installs", "connector_children", "connectors"} {
		if !strings.Contains(got, tbl) {
			t.Errorf("verify output missing table %s:\n%s", tbl, got)
		}
	}
	if !strings.Contains(got, "verified 0 remaining non-primary rows across 6 tables") {
		t.Fatalf("unexpected verify output:\n%s", got)
	}
}

type driftedVersionKV struct {
	secrets.KeyVault
	reportCurrent string
}

func (d *driftedVersionKV) CurrentVersion(context.Context) (string, error) {
	return d.reportCurrent, nil
}

func TestSecretsRewrapVerifyFailsWhenNonPrimaryRowsRemain(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	fk := kv.New()
	st := secrets.New(pool, fk)

	uid := uuid.Must(uuid.NewV7()).String()
	pid := uuid.Must(uuid.NewV7()).String()
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", uid, "rewrap-u2"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes) values ($1, $2, 'p', 'rewrap-p2', 'large', 'stopped', 1)", pid, uid); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(ctx, uid, pid, "TOKEN", []byte("val")); err != nil {
		t.Fatal(err)
	}

	// Simulate a wrapper whose Wrap returns v1 while CurrentVersion reports v2
	// so rows remain outside CurrentVersion after Rewrap -> --verify MUST fail.
	drifted := &driftedVersionKV{KeyVault: fk, reportCurrent: "aws-kms:future-version"}
	var out, errBuf bytes.Buffer
	env := &admin.Env{Stdout: &out, Stderr: &errBuf, KV: drifted}
	env.SetPool(pool)
	err := admin.Run(ctx, env, []string{"secrets", "rewrap", "--verify"})
	if err == nil || !strings.Contains(err.Error(), "1 row(s) remain outside aws-kms:future-version") {
		t.Fatalf("expected verify failure for remaining non-primary row, got err=%v\nstdout: %s", err, out.String())
	}
}
