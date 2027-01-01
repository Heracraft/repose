// Package apitest wires a whole control plane in-process for tests: a
// fresh Postgres, an in-memory CA, secrets on the fake Key Vault, hostmgr
// on a loopback mTLS listener, the ops engine, build logs, events and
// meter ingest, and one registered fake host connected over the real
// stream. HTTP tests and ops tests both build on it.
package apitest

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/heracraft/repose/internal/api/buildlog"
	"github.com/heracraft/repose/internal/api/ca"
	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/meter"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/questions"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/say"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/api/voice"
	"github.com/heracraft/repose/internal/api/webhooks"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/connproxy"
	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
	"github.com/heracraft/repose/internal/fakes/kv"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
)

// Harness is the assembled control plane.
type Harness struct {
	T       *testing.T
	Ctx     context.Context
	Pool    *db.Pool
	CA      *ca.CA
	KV      *kv.Fake
	Secrets *secrets.Store
	Metrics *metrics.M
	Log     *slog.Logger
	HostMgr *hostmgr.Server
	Logs    *buildlog.Store
	Events  *events.Ingest
	Meter   *meter.Ingest
	Engine  *ops.Engine
	// Questions is repose-ask's store; its worker is not running unless a
	// test starts it (Questions.Once drives it by hand).
	Questions *questions.Service
	// Resting decides what rests and serves the wakes (DECISIONS I-818).
	// Its tick is not running unless a test drives it (Resting.Once).
	Resting *resting.Service
	// Say carries `repose say` to the machine (DECISIONS I-1144). Its
	// delivery worker runs here, as it does in the grpc process
	// (I-1162).
	Say *say.Service
	// Triggers owns a project's triggers and their runs (I-1248). Its
	// clock does not tick unless a test drives it.
	Triggers *triggers.Store
	// Connectors is the account's connectors (DECISIONS I-1834), on the
	// fake proxy ConnProxy, ungated. Its tick does not run unless a test
	// drives it (Connectors.Tick).
	Connectors  *connectors.Service
	ConnProxy   *connproxy.Fake
	HostUpdates *hostupdate.Service
	Voice       *voice.Service

	engine       atomic.Pointer[ops.Engine]
	saysCancel   context.CancelFunc
	voiceCancel  context.CancelFunc
	helloHook    atomic.Pointer[func(ctx context.Context, hostID uuid.UUID, hl *hostdv1.Hello) error]
	grpcAddr     string
	cancel       context.CancelFunc
	engineCancel context.CancelFunc

	// Host is the registered fake host.
	HostID   uuid.UUID
	Fake     *fakehostd.Fake
	hostCert tls.Certificate
	fakeStop context.CancelFunc
}

// Options tune the harness.
type Options struct {
	BuildDelay time.Duration
	FakeOpts   fakehostd.Options
	// NoHost skips registering and connecting the fake host.
	NoHost bool
	// Connectors, when set, changes the connectors service before the
	// engine starts, so a test's clock or issuer is in place before any
	// goroutine reads them (a field set later is a data race).
	Connectors func(*connectors.Service)
}

// New assembles a harness on a fresh database.
func New(t *testing.T, o Options) *Harness {
	t.Helper()
	pool := testdb.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	// The strict test logger: every line the api writes during a harness test
	// must name an event and carry no never-log field
	// (docs/workstreams/10-observability.md §5). APITEST_VERBOSE shows them.
	out := io.Discard
	if os.Getenv("APITEST_VERBOSE") != "" {
		out = os.Stderr
	}
	log := obs.NewTestLogger(t, obs.ComponentAPI, out)
	h := &Harness{T: t, Ctx: ctx, Pool: pool, KV: kv.New(), Metrics: metrics.NewNop(), Log: log, cancel: cancel}
	h.Secrets = secrets.New(pool, h.KV)
	var err error
	h.CA, err = ca.NewInMemory(pool)
	if err != nil {
		t.Fatal(err)
	}
	h.HostMgr = hostmgr.New(pool, h.CA.X509(), "replica-1", h.Metrics, log)
	h.Logs = buildlog.New(pool, log)
	h.Logs.Metrics = h.Metrics
	h.Events = events.New(pool, h.Metrics, log)
	h.Meter = meter.New(pool, h.Metrics, log)
	h.Questions = questions.New(pool, h.Events, h.HostMgr, log)
	h.Questions.Metrics = h.Metrics
	h.Events.SetQuestions(h.Questions)
	h.Resting = resting.New(pool, h.HostMgr, log)
	h.Resting.Metrics = h.Metrics
	h.Events.SetResting(h.Resting)
	h.Questions.Waker = h.Resting
	h.Say = say.New(pool, h.HostMgr, log)
	h.Say.Metrics = h.Metrics
	h.Events.SetSays(h.Say)
	h.Say.Waker = h.Resting
	// Triggers, with the webhooks store a route trigger needs. Its
	// clock is not running: a test that wants a fire drives the store
	// itself, as it drives Questions.Once and Resting.Once.
	h.Triggers = triggers.New(pool, webhooks.New(pool, h.Secrets, "hooks.test"))
	h.Events.SetTriggers(h.Triggers)
	h.ConnProxy = connproxy.New()
	t.Cleanup(h.ConnProxy.Close)
	if _, err := pool.Exec(ctx, "insert into connector_proxy_keys (id, box_public, kv_key_version, active_at) values ($1, $2, 'test', now())", store.NewID(), h.ConnProxy.PublicKey()); err != nil {
		t.Fatal(err)
	}
	h.Connectors = &connectors.Service{Pool: pool, Proxy: h.ConnProxy.Client(), Log: log,
		Push: func(ctx context.Context, projectID uuid.UUID) (uuid.UUID, error) {
			pid := projectID
			e := h.engine.Load()
			if e == nil {
				return uuid.Nil, nil
			}
			return e.Enqueue(ctx, pool, ops.NewOp{Kind: ops.KindUpdateConnectors, ProjectID: &pid, Phases: ops.PlanUpdateConnectors()}, true)
		}}
	if o.Connectors != nil {
		o.Connectors(h.Connectors)
	}
	h.Questions.Grants = h.Connectors
	h.Events.SetConnectorAuth(h.Connectors.GuestAuthFailed)
	h.HostUpdates = &hostupdate.Service{Pool: pool, Send: h.HostMgr, Log: log, ChannelCacheTTL: -1, Interval: 50 * time.Millisecond}
	h.Voice = voice.New(pool, h.HostMgr, log)
	h.Voice.Metrics = h.Metrics
	h.HostMgr.SetHandlers(hostmgr.Handlers{
		Hello: func(ctx context.Context, hostID uuid.UUID, hl *hostdv1.Hello) error {
			if f := h.helloHook.Load(); f != nil {
				if err := (*f)(ctx, hostID, hl); err != nil {
					return err
				}
			}
			if e := h.engine.Load(); e != nil {
				e.OnHello(ctx, hostID, hl)
			}
			h.Resting.OnHello(ctx, hostID, hl)
			h.Connectors.OnHello(ctx, hostID)
			h.HostUpdates.OnHello(ctx, hostID, hl)
			return nil
		},
		Heartbeat: func(ctx context.Context, hostID uuid.UUID, hb *hostdv1.Heartbeat) {
			h.HostUpdates.OnHeartbeat(ctx, hostID, hb)
		},
		Result: func(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) {
			if h.HostUpdates.OnResult(ctx, hostID, r) {
				return
			}
			if h.Resting.OnResult(ctx, hostID, r) {
				return
			}
			if h.Questions.OnResult(ctx, hostID, r) {
				return
			}
			if h.Say.OnResult(ctx, hostID, r) {
				return
			}
			if h.Voice.OnResult(ctx, hostID, r) {
				return
			}
			if e := h.engine.Load(); e != nil {
				e.OnResult(ctx, hostID, r)
			}
		},
		Samples: h.Meter.OnSamples,
		Event:   h.Events.OnEvent,
		BuildLog: func(ctx context.Context, hostID uuid.UUID, l *hostdv1.BuildLog) {
			h.Logs.AppendFrom(hostID, l.CommandId, int64(l.Seq), l.Line)
		},
	})
	tlsCfg, err := h.HostMgr.TLSConfig(nil, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	gs := h.HostMgr.GRPCServer(tlsCfg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(ln) }()
	h.grpcAddr = ln.Addr().String()
	go h.Logs.Run(ctx)
	// `API_MODE=all`: this one process both serves the route and holds
	// the host streams, so it runs the say delivery worker too
	// (DECISIONS I-1162).
	h.StartSays()
	h.StartVoice()
	h.StartEngine(ops.Config{BaseRef: "deadbeef"})
	t.Cleanup(func() {
		cancel()
		gs.Stop()
	})
	if !o.NoHost {
		fo := o.FakeOpts
		if fo.Heartbeat == 0 {
			fo.Heartbeat = 100 * time.Millisecond
		}
		if fo.SampleInterval == 0 {
			fo.SampleInterval = time.Hour
		}
		fo.BuildDelay = o.BuildDelay
		h.ConnectHost(t, "host-01", fo)
	}
	return h
}

// Refused is the current value of
// repose_api_host_reports_refused_total for one reason.
func (h *Harness) Refused(reason string) int {
	return int(testutil.ToFloat64(h.Metrics.HostReportsRefused.WithLabelValues(reason)))
}

// StartEngine replaces the ops engine (simulating an api restart).
func (h *Harness) StartEngine(cfg ops.Config) *ops.Engine {
	if h.engineCancel != nil {
		h.engineCancel()
	}
	ectx, ecancel := context.WithCancel(h.Ctx)
	h.engineCancel = ecancel
	e := ops.New(h.Pool, h.HostMgr, h.CA, h.Secrets, h.Logs, h.Events, h.Metrics, h.Log, cfg)
	if h.Connectors != nil {
		e.SetConnectors(h.Connectors)
	}
	h.engine.Store(e)
	h.Engine = e
	go e.Run(ectx)
	return e
}

// StartSays runs the say delivery worker, as the grpc process does
// (DECISIONS I-1162).
func (h *Harness) StartSays() {
	h.StopSays()
	sctx, scancel := context.WithCancel(h.Ctx)
	h.saysCancel = scancel
	go h.Say.Run(sctx)
}

// StopSays halts the say delivery worker, which is what the grpc
// process being down looks like to the one serving the route.
func (h *Harness) StopSays() {
	if h.saysCancel != nil {
		h.saysCancel()
		h.saysCancel = nil
		// The advisory lock is released when the loop's connection returns.
		time.Sleep(50 * time.Millisecond)
	}
}

// StartVoice runs the voice handoff worker (as API_MODE=grpc does; I-2819).
func (h *Harness) StartVoice() {
	h.StopVoice()
	vctx, vcancel := context.WithCancel(h.Ctx)
	h.voiceCancel = vcancel
	go h.Voice.Run(vctx)
}

// StopVoice halts the voice handoff worker.
func (h *Harness) StopVoice() {
	if h.voiceCancel != nil {
		h.voiceCancel()
		h.voiceCancel = nil
		time.Sleep(50 * time.Millisecond)
	}
}

// SetHelloHook runs f on every Hello before the engine's own handling, as
// app.go runs the resume's (DECISIONS I-645); an error refuses the Hello
// and closes the host's stream.
func (h *Harness) SetHelloHook(f func(ctx context.Context, hostID uuid.UUID, hl *hostdv1.Hello) error) {
	h.helloHook.Store(&f)
}

// StopEngine halts the engine loop without replacing it.
func (h *Harness) StopEngine() {
	if h.engineCancel != nil {
		h.engineCancel()
	}
	h.engine.Store(nil)
	// The advisory lock is released when the loop's connection returns.
	time.Sleep(50 * time.Millisecond)
}

// register mints a join token for name and registers a fake host with it,
// returning the new host id and the client certificate it must use.
func (h *Harness) register(t *testing.T, name string) (uuid.UUID, tls.Certificate, string) {
	t.Helper()
	token, err := hostmgr.MintJoinToken(h.Ctx, h.Pool, name, "fake", "fake", "local", false)
	if err != nil {
		t.Fatal(err)
	}
	conn := h.dial(t, nil)
	resp, err := hostdv1.NewHostServiceClient(conn).Register(h.Ctx, &hostdv1.RegisterRequest{JoinToken: token, Info: &hostdv1.HostInfo{Hostname: name, MemBytes: 256 << 30, Vcpus: 64, Cores: 32, PoolBytes: 2 << 40}})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	cert, err := tls.X509KeyPair(resp.ClientCert, resp.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	return uuid.MustParse(resp.HostId), cert, resp.GuestCidr
}

// ConnectHost registers a fake host and connects its stream. It replaces
// the harness's primary host; for a second host alongside it, use AddHost.
func (h *Harness) ConnectHost(t *testing.T, name string, fo fakehostd.Options) {
	t.Helper()
	id, cert, cidr := h.register(t, name)
	h.HostID, h.hostCert = id, cert
	fo.HostID = id.String()
	if fo.GuestCIDR == "" {
		fo.GuestCIDR = cidr
	}
	h.Fake = fakehostd.New(fo)
	h.ReconnectHost(t)
}

// AddHost registers and connects an additional fake host and leaves the
// primary host's stream alone. A test that moves a guest between hosts
// needs both ends connected at once, and ConnectHost would disconnect the
// guest's current host and leave the move waiting on a dead stream.
func (h *Harness) AddHost(t *testing.T, name string, fo fakehostd.Options) (uuid.UUID, *fakehostd.Fake) {
	t.Helper()
	id, cert, cidr := h.register(t, name)
	fo.HostID = id.String()
	if fo.GuestCIDR == "" {
		fo.GuestCIDR = cidr
	}
	fake := fakehostd.New(fo)
	fctx, fcancel := context.WithCancel(h.Ctx)
	t.Cleanup(fcancel)
	conn := h.dial(t, &cert)
	go func() { _ = fake.Run(fctx, conn) }()
	h.WaitFor("host "+name+" connected", func() bool {
		hr, err := store.GetHost(h.Ctx, h.Pool, id)
		return err == nil && (hr.State == "ready" || hr.State == "draining") && hr.LastHeartbeatAt != nil && h.HostMgr.Connected(id)
	})
	return id, fake
}

// ReconnectHost drops the host's stream and opens a new one with the
// same fake (its guests survive, like hostd's bbolt state).
func (h *Harness) ReconnectHost(t *testing.T) {
	t.Helper()
	if h.fakeStop != nil {
		h.fakeStop()
		h.WaitFor("host disconnected", func() bool { return !h.HostMgr.Connected(h.HostID) })
	}
	fctx, fcancel := context.WithCancel(h.Ctx)
	h.fakeStop = fcancel
	conn := h.dial(t, &h.hostCert)
	go func() { _ = h.Fake.Run(fctx, conn) }()
	h.WaitFor("host connected", func() bool {
		hr, err := store.GetHost(h.Ctx, h.Pool, h.HostID)
		return err == nil && (hr.State == "ready" || hr.State == "draining") && hr.LastHeartbeatAt != nil && h.HostMgr.Connected(h.HostID)
	})
}

// DisconnectHost drops the stream without reconnecting.
func (h *Harness) DisconnectHost() {
	if h.fakeStop != nil {
		h.fakeStop()
		h.WaitFor("host disconnected", func() bool { return !h.HostMgr.Connected(h.HostID) })
	}
}

func (h *Harness) dial(t *testing.T, cert *tls.Certificate) *grpc.ClientConn {
	t.Helper()
	cfg := &tls.Config{RootCAs: h.CA.X509().Pool(), ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	conn, err := grpc.NewClient(h.grpcAddr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// WaitFor polls cond for up to 15 s.
func (h *Harness) WaitFor(what string, cond func() bool) {
	h.T.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	h.T.Fatalf("timed out waiting for %s", what)
}

// NewUser inserts a user. It has email notifications on, as a user who
// turned them on does: a new account starts with them off (I-1924), and
// the tests of every channel read email as one of them.
func (h *Harness) NewUser(handle string) *store.User {
	h.T.Helper()
	id := store.NewID()
	email := handle + "@example.com"
	if _, err := h.Pool.Exec(h.Ctx, "insert into users (id, logto_sub, handle, email, billing_status, has_card, notify_email) values ($1, $2, $3, $4, 'trial', true, true)", id, "sub-"+handle, handle, email); err != nil {
		h.T.Fatal(err)
	}
	u, err := store.GetUser(h.Ctx, h.Pool, id)
	if err != nil {
		h.T.Fatal(err)
	}
	return u
}

// NewProject inserts a project in state creating with a default revision
// and returns it (the HTTP handler's job, done directly here).
func (h *Harness) NewProject(u *store.User, name, class string) *store.Project {
	h.T.Helper()
	pid := store.NewID()
	rid := store.NewID()
	err := db.InTx(h.Ctx, h.Pool, func(tx db.Tx) error {
		if _, err := tx.Exec(h.Ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes, config_revision_id) values ($1, $2, $3, $3, $4, 'creating', $5, $6)", pid, u.ID, name, class, int64(40)<<30, rid); err != nil {
			return err
		}
		_, err := tx.Exec(h.Ctx, "insert into config_revisions (id, project_id, fragment, status) values ($1, $2, $3, 'building')", rid, pid, "{ pkgs, ... }: { }")
		return err
	})
	if err != nil {
		h.T.Fatal(err)
	}
	p, err := store.GetProject(h.Ctx, h.Pool, pid)
	if err != nil {
		h.T.Fatal(err)
	}
	return p
}

// Enqueue inserts an op and kicks the engine.
func (h *Harness) Enqueue(n ops.NewOp) uuid.UUID {
	h.T.Helper()
	id, err := h.Engine.Enqueue(h.Ctx, h.Pool, n, false)
	if err != nil {
		h.T.Fatal(err)
	}
	h.Engine.Kick()
	return id
}

// WaitOp waits for an op to finish and returns it.
func (h *Harness) WaitOp(id uuid.UUID) *store.Op {
	h.T.Helper()
	ctx, cancel := context.WithTimeout(h.Ctx, 30*time.Second)
	defer cancel()
	for {
		op, err := store.GetOp(ctx, h.Pool, id)
		if err != nil {
			h.T.Fatal(err)
		}
		if op.State == "done" || op.State == "error" {
			return op
		}
		select {
		case <-ctx.Done():
			h.T.Fatalf("op %s did not finish: state=%s step=%d", id, op.State, op.Step)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Project reloads a project.
func (h *Harness) Project(id uuid.UUID) *store.Project {
	h.T.Helper()
	p, err := store.GetProject(h.Ctx, h.Pool, id)
	if err != nil {
		h.T.Fatal(err)
	}
	return p
}

// CreateRunning creates a project and drives the create op to running.
func (h *Harness) CreateRunning(u *store.User, name string) *store.Project {
	h.T.Helper()
	p := h.NewProject(u, name, "large")
	pid := p.ID
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindCreate, ProjectID: &pid, Phases: ops.PlanCreate()}))
	if op.State != "done" {
		h.T.Fatalf("create failed: %+v", op.Error)
	}
	return h.Project(pid)
}

// WaitIdle blocks until the project has no pending or running op. Handlers
// that push to a running guest (secrets, principals) queue an op the caller
// never sees an id for, and a lifecycle request issued while it is still
// open answers 409 (CI, 2026-09-20).
func (h *Harness) WaitIdle(projectID uuid.UUID) {
	h.T.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var open int
		if err := h.Pool.QueryRow(h.Ctx, "select count(*) from ops where project_id = $1 and state in ('pending','running')", projectID).Scan(&open); err != nil {
			h.T.Fatal(err)
		}
		if open == 0 {
			return
		}
		if time.Now().After(deadline) {
			h.T.Fatalf("project %s still has %d open ops", projectID, open)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
