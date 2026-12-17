package secrets_test

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/kv"
	"github.com/heracraft/repose/internal/keys"
)

// countingWrapper wraps a keys.Wrapper and counts Wrap/Unwrap calls so we can
// verify DEK deduplication across all 6 tables and verify Wrap's returned
// version is what gets stored.
type countingWrapper struct {
	inner      keys.Wrapper
	wrapHits   atomic.Int32
	unwrapHits atomic.Int32
}

func (c *countingWrapper) CurrentVersion(ctx context.Context) (string, error) {
	return c.inner.CurrentVersion(ctx)
}

func (c *countingWrapper) Wrap(ctx context.Context, pt []byte) ([]byte, string, error) {
	c.wrapHits.Add(1)
	return c.inner.Wrap(ctx, pt)
}

func (c *countingWrapper) Unwrap(ctx context.Context, w []byte, v string) ([]byte, error) {
	c.unwrapHits.Add(1)
	return c.inner.Unwrap(ctx, w, v)
}

func TestRewrapAllSixTablesAndNullableColumns(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	// Legacy KV simulates Azure KV (unprefixed version strings like "v1").
	legacyKV := kv.New()
	oldStore := secrets.New(pool, legacyKV)

	uid, pid := newProject(t, oldStore, pool)

	// 1. secrets
	if err := oldStore.Put(ctx, uid, pid, "API_KEY", []byte("secret-1")); err != nil {
		t.Fatal(err)
	}
	// 2. account_secrets (reuses same user DEK)
	if err := oldStore.PutAccount(ctx, uid, "ACCT_KEY", []byte("secret-2")); err != nil {
		t.Fatal(err)
	}

	// Grab the user's wrapped DEK via SealValue for tables 3..6 so all 6 share
	// the user's DEK, and verify deduplication does 1 Unwrap + 1 Wrap!
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	whCT, whDEK, whVer, err := oldStore.SealValue(ctx, tx, uid, pid, "webhook-tok", []byte("wh-secret"))
	if err != nil {
		t.Fatal(err)
	}
	slCT, slDEK, slVer, err := oldStore.SealValue(ctx, tx, uid, uid, "slack-bot", []byte("xoxb-secret"))
	if err != nil {
		t.Fatal(err)
	}
	ccCT, ccDEK, ccVer, err := oldStore.SealValue(ctx, tx, uid, pid, "cf-child", []byte("cf-tok"))
	if err != nil {
		t.Fatal(err)
	}
	ghCT, ghDEK, ghVer, err := oldStore.SealValue(ctx, tx, uid, "connector:gh", "github-user", []byte("ghu-tok"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// 3. webhook_routes
	whID := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, `insert into webhook_routes
		(id, project_id, name, port, path, token_sha256, ciphertext, dek_wrapped, kv_key_version)
		values ($1, $2, 'hook1', 8080, '/hook', $3, $4, $5, $6)`,
		whID, pid, bytes.Repeat([]byte{0xab}, 32), whCT, whDEK, whVer); err != nil {
		t.Fatalf("insert webhook_routes: %v", err)
	}

	// 4. slack_installs (PK is user_id, not id!)
	if _, err := pool.Exec(ctx, `insert into slack_installs
		(user_id, team_id, team_name, app_id, bot_user_id, installer, ciphertext, dek_wrapped, kv_key_version)
		values ($1, 'T1', 'Team', 'A1', 'B1', 'U1', $2, $3, $4)`,
		uid, slCT, slDEK, slVer); err != nil {
		t.Fatalf("insert slack_installs: %v", err)
	}

	// 6a. connectors (with github_dek_wrapped set AND a second connector with NULL github_dek_wrapped)
	connWithGH := uuid.Must(uuid.NewV7())
	connNoGH := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, `insert into connectors
		(id, user_id, name, kind, github_ciphertext, github_dek_wrapped, github_kv_key_version)
		values ($1, $2, 'gh-main', 'github', $3, $4, $5)`,
		connWithGH, uid, ghCT, ghDEK, ghVer); err != nil {
		t.Fatalf("insert connector with gh dek: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into connectors (id, user_id, name, kind) values ($1, $2, 'aws-main', 'aws')`,
		connNoGH, uid); err != nil {
		t.Fatalf("insert connector without gh dek: %v", err)
	}
	// Also test a nullable connector with non-null github_dek_wrapped and NULL github_kv_key_version!
	connNullVer := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, `insert into connectors
		(id, user_id, name, kind, github_ciphertext, github_dek_wrapped, github_kv_key_version)
		values ($1, $2, 'gh-nullver', 'github', $3, $4, null)`,
		connNullVer, uid, ghCT, ghDEK); err != nil {
		t.Fatalf("insert connector with null ver: %v", err)
	}

	// 5. connector_children (one with DEK, one NULL DEK for relayed child)
	grantID := uuid.Must(uuid.NewV7())
	guestID := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, `insert into connector_grants
		(id, connector_id, project_id, guest_id, scope, expires_at, granted_via)
		values ($1, $2, $3, $4, 'viewer', $5, 'cli')`,
		grantID, connWithGH, pid, guestID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert connector_grants: %v", err)
	}
	childWithDEK := uuid.Must(uuid.NewV7())
	childNoDEK := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, `insert into connector_children
		(id, grant_id, connector_id, name, handle, ciphertext, dek_wrapped, kv_key_version, expires_at)
		values ($1, $2, $3, 'repose-child-1', 'h1', $4, $5, $6, $7)`,
		childWithDEK, grantID, connWithGH, ccCT, ccDEK, ccVer, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert connector_children with dek: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into connector_children
		(id, grant_id, connector_id, name, handle, expires_at)
		values ($1, $2, $3, 'repose-child-2', 'h2', $4)`,
		childNoDEK, grantID, connWithGH, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert connector_children null dek: %v", err)
	}

	// Now migrate to a new file-backed primary wrapper with legacyKV as fallback!
	fileDir := t.TempDir()
	if _, err := keys.InitDir(fileDir, keys.PurposeDEK); err != nil {
		t.Fatal(err)
	}
	dekDir, err := keys.PurposeDir(fileDir, keys.PurposeDEK)
	if err != nil {
		t.Fatal(err)
	}
	primaryFile, err := keys.NewFileWrapper(dekDir, keys.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	targetVer, err := primaryFile.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Allow empty/NULL version fallback (as Azure KV accepts "" for latest)
	// so we exercise IS DISTINCT FROM / IS NOT DISTINCT FROM on NULL version rows.
	legacyFallback := &nullVersionAdapter{inner: legacyKV, defaultVer: ghVer}
	mw, err := keys.NewMultiWrapper(primaryFile, map[string]keys.Wrapper{
		"": legacyFallback,
	})
	if err != nil {
		t.Fatal(err)
	}
	cw := &countingWrapper{inner: mw}
	newStore := secrets.New(pool, cw)

	// RewrapStatus before rewrap reports remaining rows across all 6 tables.
	cur, beforeCounts, err := newStore.RewrapStatus(ctx)
	if err != nil || cur != targetVer {
		t.Fatalf("RewrapStatus before: cur=%q err=%v", cur, err)
	}
	wantBefore := map[string]int64{
		"secrets":            1,
		"account_secrets":    1,
		"webhook_routes":     1,
		"slack_installs":     1,
		"connector_children": 1,
		"connectors":         2, // connWithGH + connNullVer; connNoGH has NULL dek_wrapped
	}
	for _, c := range beforeCounts {
		if c.Remaining != wantBefore[c.Table] {
			t.Fatalf("before %s remaining = %d, want %d", c.Table, c.Remaining, wantBefore[c.Table])
		}
	}

	// Execute Rewrap across all 6 tables.
	n, err := newStore.Rewrap(ctx)
	if err != nil {
		t.Fatalf("Rewrap: %v", err)
	}
	if n != 7 {
		t.Fatalf("Rewrap updated %d rows, want 7", n)
	}
	// Deduplication: 6 rows share (dek, "v1") + 1 row has (dek, "") => at most 2 unwraps & 2 wraps.
	if cw.unwrapHits.Load() > 2 || cw.wrapHits.Load() > 2 {
		t.Fatalf("deduplication failed: unwraps=%d wraps=%d (want <= 2)", cw.unwrapHits.Load(), cw.wrapHits.Load())
	}

	// Verify 0 remaining rows across all 6 tables.
	_, afterCounts, err := newStore.RewrapStatus(ctx)
	if err != nil {
		t.Fatalf("RewrapStatus after: %v", err)
	}
	for _, c := range afterCounts {
		if c.Remaining != 0 {
			t.Fatalf("after %s remaining = %d, want 0", c.Table, c.Remaining)
		}
	}

	// Second Rewrap is a complete no-op.
	n2, err := newStore.Rewrap(ctx)
	if err != nil || n2 != 0 {
		t.Fatalf("second Rewrap: n=%d err=%v", n2, err)
	}

	// Now DROP legacyKV completely: a brand new Store with ONLY primaryFile must
	// decrypt every single value across all 6 tables!
	onlyNewStore := secrets.New(pool, primaryFile)
	vals, err := onlyNewStore.DecryptForGuest(ctx, pid)
	if err != nil || len(vals) != 2 {
		t.Fatalf("secrets+account_secrets decrypt after cutover: %+v err=%v", vals, err)
	}
	gotMap := map[string]string{}
	for _, v := range vals {
		gotMap[v.Name] = string(v.Value)
	}
	if gotMap["API_KEY"] != "secret-1" || gotMap["ACCT_KEY"] != "secret-2" {
		t.Fatalf("decrypted secrets mismatch: %+v", gotMap)
	}

	checkOpen := func(query string, arg any, scope, name, want string) {
		t.Helper()
		var ct, dek []byte
		var ver string
		if err := pool.QueryRow(ctx, query, arg).Scan(&ct, &dek, &ver); err != nil {
			t.Fatalf("query %s: %v", name, err)
		}
		if ver != targetVer {
			t.Fatalf("%s version = %q, want %q", name, ver, targetVer)
		}
		pt, err := onlyNewStore.OpenValue(ctx, dek, ver, scope, name, ct)
		if err != nil || string(pt) != want {
			t.Fatalf("%s open: got %q err=%v, want %q", name, string(pt), err, want)
		}
	}
	checkOpen("select ciphertext, dek_wrapped, kv_key_version from webhook_routes where id = $1", whID, pid, "webhook-tok", "wh-secret")
	checkOpen("select ciphertext, dek_wrapped, kv_key_version from slack_installs where user_id = $1", uid, uid, "slack-bot", "xoxb-secret")
	checkOpen("select ciphertext, dek_wrapped, kv_key_version from connector_children where id = $1", childWithDEK, pid, "cf-child", "cf-tok")
	checkOpen("select github_ciphertext, github_dek_wrapped, github_kv_key_version from connectors where id = $1", connWithGH, "connector:gh", "github-user", "ghu-tok")
	checkOpen("select github_ciphertext, github_dek_wrapped, github_kv_key_version from connectors where id = $1", connNullVer, "connector:gh", "github-user", "ghu-tok")

	// Confirm NULL rows stayed NULL (never corrupted).
	var nullDEK []byte
	var nullVer *string
	if err := pool.QueryRow(ctx, "select github_dek_wrapped, github_kv_key_version from connectors where id = $1", connNoGH).Scan(&nullDEK, &nullVer); err != nil {
		t.Fatal(err)
	}
	if nullDEK != nil || nullVer != nil {
		t.Fatalf("connNoGH was modified: dek=%v ver=%v", nullDEK, nullVer)
	}
}

type nullVersionAdapter struct {
	inner      keys.Wrapper
	defaultVer string
}

func (a *nullVersionAdapter) CurrentVersion(ctx context.Context) (string, error) {
	return a.inner.CurrentVersion(ctx)
}

func (a *nullVersionAdapter) Wrap(ctx context.Context, pt []byte) ([]byte, string, error) {
	return a.inner.Wrap(ctx, pt)
}

func (a *nullVersionAdapter) Unwrap(ctx context.Context, w []byte, v string) ([]byte, error) {
	if v == "" {
		v = a.defaultVer
	}
	return a.inner.Unwrap(ctx, w, v)
}
