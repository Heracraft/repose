package connectors_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/connproxy"
	"github.com/heracraft/repose/internal/fakes/sts"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type env struct {
	t       *testing.T
	ctx     context.Context
	pool    *db.Pool
	proxy   *connproxy.Fake
	svc     *connectors.Service
	logs    *bytes.Buffer
	user    uuid.UUID
	proj    uuid.UUID
	guest   uuid.UUID
	host    uuid.UUID
	clock   time.Time
	mu      sync.Mutex
	pushes  map[uuid.UUID]int
	issuer  *httptest.Server
	sts     *sts.Fake
	svcLogs *syncBuf
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), pool: testdb.Open(t), proxy: connproxy.New(), logs: &bytes.Buffer{}, clock: time.Now().UTC().Truncate(time.Second), pushes: map[uuid.UUID]int{}}
	t.Cleanup(e.proxy.Close)
	e.proxy.SetNow(e.now)
	sb := &syncBuf{}
	e.user, e.proj, e.guest, e.host = store.NewID(), store.NewID(), store.NewID(), store.NewID()
	e.exec("insert into users (id, logto_sub, handle, email, billing_status, has_card, connectors_enabled) values ($1, 'sub-cn', 'cnuser', 'cn@example.com', 'trial', true, true)", e.user)
	e.exec("insert into hosts (id, name, state, features, cert_serial, prev_cert_serial) values ($1, 'host-cn', 'ready', $2, '1001', '1000')", e.host, []string{cn.FeatureForward})
	e.exec("insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, guest_id) values ($1, $2, 'web', 'web', 'small', 'running', 1, $3, $4)", e.proj, e.user, e.host, e.guest)
	// The proxy's key row, as the proxy posts it at first start.
	e.exec("insert into connector_proxy_keys (id, box_public, kv_key_version, active_at) values ($1, $2, 'v1', now())", store.NewID(), e.proxy.PublicKey())
	signer, err := oidc.NewLocalSigner("k1")
	if err != nil {
		t.Fatal(err)
	}
	var iss *oidc.Issuer
	e.issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { iss.Handler().ServeHTTP(w, r) }))
	t.Cleanup(e.issuer.Close)
	iss = oidc.New(e.issuer.URL, signer)
	iss.Now = e.now
	e.sts = sts.New(nil)
	t.Cleanup(e.sts.Close)
	e.svc = &connectors.Service{Pool: e.pool, Proxy: e.proxy.Client(), Issuer: iss, STS: &connectors.HTTPSTS{Endpoint: e.sts.URL()},
		Log: slog.New(slog.NewJSONHandler(sb, nil)), Now: e.now,
		Push: func(ctx context.Context, p uuid.UUID) (uuid.UUID, error) {
			e.mu.Lock()
			e.pushes[p]++
			e.mu.Unlock()
			return uuid.Nil, nil
		}}
	e.svc.Gate.Store(true)
	t.Cleanup(func() { e.logs.Write(sb.b.Bytes()) })
	e.svcLogs = sb
	return e
}

func (e *env) now() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.clock }
func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.clock = e.clock.Add(d)
	e.mu.Unlock()
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, q, args...); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

func code(err error) string {
	var ce *connectors.Error
	if errors.As(err, &ce) {
		return ce.Code
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return ""
}

const coolifyToken = "cool-SECRET-token-123"
const grafanaToken = "graf-SECRET-admin-456"

func (e *env) connectCoolify(name string) *connectors.View {
	e.t.Helper()
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Name: name, Inputs: map[string]string{"url": "https://dash.example.com"}, Token: coolifyToken})
	if err != nil {
		e.t.Fatalf("connect coolify: %v", err)
	}
	return v
}

func (e *env) connectGrafana() *connectors.View {
	e.t.Helper()
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "grafana", Inputs: map[string]string{"url": "https://grafana.example.com", "viewer_service_account_id": "7", "editor_service_account_id": "8"}, Token: grafanaToken})
	if err != nil {
		e.t.Fatalf("connect grafana: %v", err)
	}
	return v
}

// dumpTables is every connector table as text, for the plaintext check.
func (e *env) dumpTables() string {
	var b strings.Builder
	for _, tbl := range []string{"connectors", "connector_projects", "connector_standing", "connector_grants", "connector_children", "connector_seals", "connector_proxy_keys"} {
		rows, err := e.pool.Query(e.ctx, "select row_to_json(t)::text from "+tbl+" t")
		if err != nil {
			e.t.Fatal(err)
		}
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			fmt.Fprintf(&b, "%s: %s\n", tbl, s)
		}
		rows.Close()
	}
	var audit string
	_ = e.pool.QueryRow(e.ctx, "select coalesce(string_agg(action || ' ' || detail::text, E'\\n'), '') from audit_log where action like 'connector%'").Scan(&audit)
	b.WriteString(audit)
	return b.String()
}
