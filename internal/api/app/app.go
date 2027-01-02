package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/heracraft/repose/internal/api/abuse"
	"github.com/heracraft/repose/internal/api/answering"
	"github.com/heracraft/repose/internal/api/auth"
	"github.com/heracraft/repose/internal/api/basebump"
	"github.com/heracraft/repose/internal/api/baseprefetch"
	"github.com/heracraft/repose/internal/api/buildlog"
	"github.com/heracraft/repose/internal/api/ca"
	"github.com/heracraft/repose/internal/api/clirelease"
	"github.com/heracraft/repose/internal/api/config"
	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/edge"
	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/hostupdate"
	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/idle"
	"github.com/heracraft/repose/internal/api/layerrollout"
	"github.com/heracraft/repose/internal/api/lifecycle"
	"github.com/heracraft/repose/internal/api/localedge"
	"github.com/heracraft/repose/internal/api/meter"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/api/questions"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/resume"
	"github.com/heracraft/repose/internal/api/say"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/slack"
	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/temp"
	"github.com/heracraft/repose/internal/api/tokens"
	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/api/voice"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/api/webhooks"
	"github.com/heracraft/repose/internal/api/webpush"
	"github.com/heracraft/repose/internal/api/workspaceupdate"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/fakes/kv"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/keys"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/obs/instrument"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
	"github.com/heracraft/repose/internal/previewtoken"
	"github.com/heracraft/repose/internal/triggerrun"

	"github.com/google/uuid"
)

// App is the assembled process.
type App struct {
	cfg              Config
	log              *slog.Logger
	pool             *db.Pool
	reg              *prometheus.Registry
	m                *metrics.M
	sec              *secrets.Store
	ca               *ca.CA
	hostMgr          *hostmgr.Server
	blob             snapshots.BlobStore
	byoStores        *snapshots.BYOManager
	hostUpdates      *hostupdate.Service
	workspaceUpdates *workspaceupdate.Service
	layers           *layerrollout.Service
	agentPacks       *layerrollout.AgentService
	basePrefetch     *baseprefetch.Service
	localEdge        *localedge.Service
	cliLatest        *clirelease.Latest // nil reads no release (I-626)
	engine           *ops.Engine
	logs             *buildlog.Store
	events           *events.Ingest
	meterIn          *meter.Ingest
	abuse            *abuse.Guard
	questions        *questions.Service
	say              *say.Service
	voice            *voice.Service
	routes           *webhooks.Store
	slack            *slack.Service
	webpush          *notify.WebPush
	triggers         *triggers.Store
	triggerClock     *triggers.Clock
	connectors       *connectors.Service
	resting          *resting.Service
	resume           *resume.Resumer
	outbox           *notify.Outbox
	polar            *billing.Polar
	billing          *billing.Service
	overage          *billing.Overage
	hooks            *billing.Webhooks
	gate             *billing.Gate
	seats            *waitlist.Service
	bcfg             billing.Config
	server           *httpapi.Server
	version          string
	otelOff          func(context.Context) error
}

// New wires the process. Nothing listens yet.
func New(ctx context.Context, cfg Config, version string) (*App, error) {
	level := slog.LevelInfo
	if lv, err := obs.ParseLevel(os.Getenv("LOG_LEVEL")); err == nil {
		level = lv
	}
	log := obs.NewLogger(obs.LogOptions{Component: obs.ComponentAPI, Level: level})
	a := &App{cfg: cfg, log: log, version: version}
	// One tracing setup for every binary (DECISIONS I-59): no exporter and no
	// connection when OTEL_EXPORTER_OTLP_ENDPOINT is unset, OTLP over HTTP or
	// gRPC as OTEL_EXPORTER_OTLP_PROTOCOL asks.
	_, off, err := instrument.SetupTracing(ctx, instrument.TraceOptions{
		Component: obs.ComponentAPI, Version: version, Insecure: true,
	})
	if err != nil {
		return nil, err
	}
	a.otelOff = off
	enabled := instrument.TracingEnabled()
	log.Info("starting", "event", "start", "mode", cfg.Mode, "version", version, "otel", enabled, "dev", cfg.Dev)
	if cfg.WaitlistPercentSet {
		log.Warn("WAITLIST_PERCENT is ignored since DECISIONS I-290; the seats waitlist uses SEATS_TOTAL (0 derives it from the hosts). Remove the variable.", "event", "config_deprecated", "name", "WAITLIST_PERCENT")
	}
	a.pool, err = db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.Migrate {
		applied, err := db.MigrateUp(ctx, a.pool)
		if err != nil {
			return nil, fmt.Errorf("migrate: %w", err)
		}
		log.Info("migrations applied", "event", "migrate", "count", len(applied))
	}
	st, err := db.MigrateStatus(ctx, a.pool)
	if err != nil {
		return nil, err
	}
	if len(st.Pending) > 0 {
		log.Warn("migrations pending; /healthz reports unhealthy until `repose-admin db migrate` runs", "event", "migrate_pending", "count", len(st.Pending))
	} else if err := db.EnsurePartitions(ctx, a.pool, time.Now()); err != nil {
		return nil, err
	}
	// The registry from internal/obs/metrics refuses a metric outside the
	// repose_ namespace or with a label outside the low-cardinality list, so
	// every series in internal/api/metrics is checked at startup
	// (docs/workstreams/10-observability.md §5).
	om := obsmetrics.NewVersion(obs.ComponentAPI, version)
	a.reg = om.Registry()
	a.m = metrics.New(om)
	var kvs secrets.KeyVault
	if cfg.KeyVault != nil {
		kvs = cfg.KeyVault
	} else {
		w, err := keys.NewDEKWrapper(ctx, cfg.dekConfig())
		if err != nil {
			return nil, err
		}
		if w == nil {
			log.Warn("REPOSE_DEV=1: using the in-memory key vault; secrets do not survive a restart", "event", "dev_kv")
			kvs = kv.New()
		} else {
			kvs = w
		}
	}
	a.sec = secrets.New(a.pool, kvs)
	a.ca, err = ca.Load(ctx, a.pool, a.sec)
	if errors.Is(err, ca.ErrNotInitialised) {
		a.ca, err = a.initCA(ctx, log)
	}
	if err != nil {
		return nil, err
	}
	a.logs = buildlog.New(a.pool, log)
	a.logs.Metrics = a.m
	a.events = events.New(a.pool, a.m, log)
	a.meterIn = meter.New(a.pool, a.m, log)
	a.hostMgr = hostmgr.New(a.pool, a.ca.X509(), cfg.ReplicaID, a.m, log)
	a.hostMgr.SetHostCAPub(a.ca.HostCAPub)
	a.byoStores = snapshots.NewBYOManager(a.pool, a.sec, log)
	a.hostMgr.SetBYOPresigner(a.byoStores)
	if err := a.setupSnapshots(ctx); err != nil {
		return nil, err
	}
	if err := a.setupParkKey(ctx); err != nil {
		return nil, err
	}
	abuse.TermsURL = strings.TrimSuffix(cfg.DashboardURL, "/") + "/terms"
	headroomPct := cfg.HostThawHeadroomPct
	a.engine = ops.New(a.pool, a.hostMgr, a.ca, a.sec, a.logs, a.events, a.m, log, ops.Config{BaseRef: cfg.BaseRef, ThawHeadroomPct: &headroomPct})
	a.abuse = abuse.New(a.pool, a.engine, a.events, a.m, log)
	if cfg.AbuseList != nil {
		// The operator's names reach no log, only their counts and the
		// numbers of the lines left out (I-1826).
		a.abuse.List, a.meterIn.Watched = cfg.AbuseList, cfg.AbuseList.Watched
		n, p, w := cfg.AbuseList.Counts()
		a.m.AbuseListBadLines.Set(float64(len(cfg.AbuseListBad)))
		if len(cfg.AbuseListBad) > 0 {
			log.Warn("abuse list lines left out", "event", "abuse_list", "names", n, "prefixes", p, "watch", w, "bad_lines", cfg.AbuseListBad)
		} else {
			log.Info("abuse list", "event", "abuse_list", "names", n, "prefixes", p, "watch", w)
		}
	}
	a.questions = questions.New(a.pool, a.events, a.hostMgr, log)
	a.questions.Metrics = a.m
	a.events.SetQuestions(a.questions)
	// Owned-host updates (DECISIONS I-2064..I-2066): the http replica
	// serves the channel and stores holds; the grpc one, which holds the
	// streams, records Hellos and delivers holds.
	a.hostUpdates = &hostupdate.Service{Pool: a.pool, Send: a.hostMgr, Rollbacks: a.m.HostdUpdatesRefusedTotal, Log: log.With("component", "api")}
	// Zero-restart repose-workspace binary hot-swaps (DECISIONS I-2096).
	a.workspaceUpdates = &workspaceupdate.Service{Pool: a.pool, Send: a.hostMgr, Log: log.With("component", "api")}
	// What repose ships into a running machine (DECISIONS I-2689).
	a.layers = &layerrollout.Service{Pool: a.pool, Send: a.hostMgr, Log: log.With("component", "api"),
		Halted: func(string) { a.m.LayerHaltsTotal.Inc() },
		Counted: func(c layerrollout.Counts) {
			for state, n := range map[string]int{"on_target": c.Total - c.Behind, "behind": c.Behind, "failed": c.Failed} {
				a.m.LayerGuests.WithLabelValues(state).Set(float64(n))
			}
		}}
	// Per-agent live CLI packs, decoupled from the 24h core-layer rollout (DECISIONS I-2777).
	a.agentPacks = &layerrollout.AgentService{Pool: a.pool, Send: a.hostMgr, Log: log.With("component", "api")}
	// Proactive erofs base image prefetch onto ready hosts (DECISIONS I-2108).
	a.basePrefetch = &baseprefetch.Service{Pool: a.pool, Send: a.hostMgr, Log: log.With("component", "api")}
	// Owned-host direct LAN/VPN SSH edge sync & revocation push (DECISIONS I-3041).
	a.localEdge = localedge.New(a.pool, a.ca, a.hostMgr, log)
	a.say = say.New(a.pool, a.hostMgr, log)
	a.say.Metrics = a.m
	a.events.SetSays(a.say)
	var voiceSender voice.Sender
	if cfg.Mode != "http" {
		voiceSender = a.hostMgr
	}
	a.voice = voice.New(a.pool, voiceSender, log)
	a.voice.Metrics = a.m
	// Triggers (DECISIONS I-1248..I-1262). The store is shared with the
	// http process through Deps; the clock and the worker run here, in
	// the process that holds the host streams (I-1162).
	a.routes = webhooks.New(a.pool, a.sec, cfg.WebhookHost)
	a.triggers = triggers.New(a.pool, a.routes)
	a.triggerClock = triggers.NewClock(a.triggers, a.hostMgr, log)
	a.triggerClock.Metrics = a.m
	a.triggers.SetEvents(a.events)
	a.triggers.SetMetrics(a.m)
	a.triggers.SetDone(a.StopAfterRun)
	a.events.SetTriggers(a.triggers)
	// Every create, start and restore carries the set, which is what
	// makes a guest that lost it come back with it (I-1248).
	a.engine.SetTriggers(a.triggers)
	a.events.SetTriggerDone(a.StopAfterRun)
	// Connectors (DECISIONS I-1834..I-1862): the set every create, start
	// and restore carries, the grants an op's end changes, a guest's
	// auth failure, and grant questions.
	if err := a.setupConnectors(ctx); err != nil {
		return nil, err
	}
	// The rest rule and the wake (DECISIONS I-818). It sends straight to
	// the host, outside the op engine: the op that needs a machine awake
	// is itself that project's one open op.
	a.resting = resting.New(a.pool, a.hostMgr, log)
	a.resting.Metrics = a.m
	// Counted here, where every caller of Wake passes (I-822).
	if a.m != nil {
		a.resting.CountWake = func(reason, result string) {
			a.m.RestingWakeTotal.WithLabelValues(reason, result).Inc()
		}
		// The dry run (I-844): what the rule picked, split by whether its
		// host acts on it. The gauge is this minute's picture; the counter
		// integrates into machine-hours.
		a.resting.CountCandidates = func(paused, would int) {
			a.m.RestingCandidates.WithLabelValues("paused").Set(float64(paused))
			a.m.RestingCandidates.WithLabelValues("would_rest").Set(float64(would))
			a.m.RestingCandidateMinutesTotal.WithLabelValues("paused").Add(float64(paused))
			a.m.RestingCandidateMinutesTotal.WithLabelValues("would_rest").Add(float64(would))
		}
	}
	a.events.SetResting(a.resting)
	a.questions.Waker = a.resting
	a.say.Waker = a.resting
	a.triggerClock.Wake = a.resting
	a.triggerClock.Start = a
	// The push is this process's: only it holds a host's stream, so the
	// http one notifies and the clock's listener does the sending
	// (I-1162).
	a.triggerClock.Push = a.pushTriggers
	a.hostMgr.SetHandlers(hostmgr.Handlers{
		// The resume rows first (DECISIONS I-645): an error refuses the
		// Hello, the stream closes and the host sends it again.
		Hello: func(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) error {
			if err := a.resume.OnHello(ctx, hostID, h); err != nil {
				return err
			}
			a.engine.OnHello(ctx, hostID, h)
			// After the engine's reconcile: the marker is additive, and a
			// project whose state the Hello just settled reads the same
			// row (I-818).
			a.resting.OnHello(ctx, hostID, h)
			// hostd keeps no connector set; the reconcile re-pushes it.
			a.connectors.OnHello(ctx, hostID)
			// Its version, its updater's last install and its hold
			// (DECISIONS I-2065, I-2066).
			a.hostUpdates.OnHello(ctx, hostID, h)
			// Active zero-restart workspace binary rollout (DECISIONS I-2096).
			a.workspaceUpdates.OnHello(ctx, hostID, h)
			a.layers.OnHello(ctx, hostID, h) // DECISIONS I-2689
			a.agentPacks.OnHello(ctx, hostID, h) // DECISIONS I-2777
			// Warm the latest erofs base bundle in the background (DECISIONS I-2108).
			a.basePrefetch.OnHello(ctx, hostID, h)
			// Sync owned-host local SSH edge host cert & revocations (DECISIONS I-3041).
			a.localEdge.OnHello(ctx, hostID, h)
			return nil
		},
		Heartbeat: a.hostUpdates.OnHeartbeat,
		Result: func(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) {
			if a.resting.OnResult(ctx, hostID, r) { // a pause or a wake (I-818)
				return
			}
			if a.questions.OnResult(ctx, hostID, r) { // an AnswerQuestion delivery (I-245)
				return
			}
			if a.say.OnResult(ctx, hostID, r) { // a `repose say` (I-1144)
				return
			}
			if a.voice.OnResult(ctx, hostID, r) { // host GPU voice dictation (I-2819)
				return
			}
			if a.triggerClock.OnResult(ctx, hostID, r) { // a RunTrigger (I-1252)
				return
			}
			if a.hostUpdates.OnResult(ctx, hostID, r) { // a SetUpdateHold (I-2066)
				return
			}
			if a.workspaceUpdates.OnResult(ctx, hostID, r) { // a SetWorkspaceBinary (I-2096)
				return
			}
			if a.layers.OnResult(ctx, hostID, r) { // a SetLayer (I-2689)
				return
			}
			if a.agentPacks.OnResult(ctx, hostID, r) { // a SetAgentPacks (I-2777)
				return
			}
			if a.basePrefetch.OnResult(ctx, hostID, r) { // a PrefetchBase (I-2108)
				return
			}
			a.engine.OnResult(ctx, hostID, r)
		},
		Samples: func(ctx context.Context, hostID uuid.UUID, s *hostdv1.Samples) {
			a.meterIn.OnSamples(ctx, hostID, s)
			a.abuse.OnSamples(ctx, hostID, s) // DECISIONS I-239: a miner stops its guest
		},
		Event: func(ctx context.Context, hostID uuid.UUID, ev *hostdv1.Event) bool {
			if a.layers.OnEvent(ctx, hostID, ev) { // a machine's layer (I-2689)
				return true
			}
			if a.agentPacks.OnEvent(ctx, hostID, ev) { // a machine's per-agent packs (I-2777)
				return true
			}
			if a.localEdge.OnEvent(ctx, hostID, ev) { // owned-host local SSH session open/close (I-3041)
				return true
			}
			return a.events.OnEvent(ctx, hostID, ev)
		},
		BuildLog: func(ctx context.Context, hostID uuid.UUID, l *hostdv1.BuildLog) {
			a.logs.AppendFrom(hostID, l.CommandId, int64(l.Seq), l.Line) // a line from another host is refused (I-1368)
		},
	})
	scfg := cfg.Slack
	scfg.Dashboard = cfg.DashboardURL
	a.slack = slack.NewService(a.pool, a.sec, scfg, log)
	if !scfg.Enabled() {
		log.Info("slack disabled until SLACK_CLIENT_ID, SLACK_CLIENT_SECRET and SLACK_SIGNING_SECRET are set (DECISIONS I-1800)", "event", "slack_disabled")
	}
	// Browser notifications (DECISIONS I-1926): off without a VAPID key,
	// and a key that does not parse is logged by its fault, never its value.
	a.webpush = &notify.WebPush{Pool: a.pool}
	switch keys, err := webpush.ParseKey(cfg.WebPushKey); {
	case cfg.WebPushKey == "":
		log.Info("web push disabled until WEBPUSH_VAPID_PRIVATE_KEY is set (DECISIONS I-1926)", "event", "webpush_disabled")
	case err != nil:
		log.Error("web push disabled: WEBPUSH_VAPID_PRIVATE_KEY does not parse (DECISIONS I-1926)", "event", "webpush_disabled", "err", err.Error())
	default:
		// The push endpoint is a URL a browser gave, so it is posted to
		// as ntfy's are: public addresses only, no redirect.
		a.webpush.Push = &webpush.Sender{Keys: keys, Subject: cfg.DashboardURL, HTTP: notify.PublicClient(15 * time.Second)}
	}
	senders := map[string]notify.Sender{"email": &notify.Email{APIKey: cfg.ResendAPIKey, From: cfg.NotifyFrom}, "ntfy": &notify.Ntfy{}, "gchat": &notify.GChat{}, "slack": &notify.Slack{Svc: a.slack}, events.ChannelWebPush: a.webpush}
	a.outbox = notify.New(a.pool, senders, a.m, log)
	a.outbox.Dashboard = cfg.DashboardURL
	a.outbox.APIBase = cfg.APIResource
	a.outbox.QuestionCardPosted = a.questions.ReplyIfClosed
	unsub, err := notify.LoadOrCreateUnsubscriber(ctx, a.sec)
	if err != nil {
		log.Warn("unsubscribe key unavailable; email unsubscribe links are disabled", "event", "notify_unsub_unavailable", "err", err.Error())
	} else {
		a.outbox.Unsub = unsub
	}
	// Billing (workstream 09, DECISIONS I-289, I-604). With no
	// POLAR_ACCESS_TOKEN the api starts normally, the billing routes answer
	// 503 billing_disabled and the gate refuses every non-exempt start with
	// subscription_required; with one, a half-configured Polar is refused
	// rather than silently selling nothing.
	bcfg, polarOn := billing.ConfigFromEnv()
	bcfg.DashboardURL = cfg.DashboardURL
	if err := bcfg.Validate(); err != nil {
		return nil, fmt.Errorf("billing: %w", err)
	}
	a.bcfg = bcfg
	ctPolicy := bcfg.CloudTrialPolicy()
	a.resting.TrialPauseAfter = ctPolicy.PauseAfter
	a.resting.TrialFreezeAfter = ctPolicy.FreezeAfter
	a.abuse.PauseSync = a.resting
	a.abuse.Pause = a.hostMgr
	a.abuse.TrialCPUPct = ctPolicy.CPUPct
	a.abuse.TrialCPUWindow = ctPolicy.CPUWindow
	a.gate = billing.NewGate(a.pool, bcfg, a.m, log)
	a.resume = resume.New(a.pool, a.engine, a.gate, a.m, log)
	// Placement asks the plan one question (DECISIONS I-1366): may this
	// account's machines run on hardware repose bought? An Own hardware
	// plan sells no memory there, so the answer is no and every
	// placement of that account stays on its own host.
	a.engine.SetFleetPolicy(a.gate)
	// A frozen machine's wake asks for the plan's memory as a start does
	// (DECISIONS I-1934), whichever process sends it.
	a.engine.SetThawer(a.gate)
	a.resting.Thaw = a.gate.Thaw
	// The seat count (I-290, I-739, I-2362, I-2582): live subscriptions, active
	// passes/trials, and unexpired invitations against what the ready hosts
	// deliver, with unpaid cloud trials capped at TrialSeatPct (default 20%)
	// and freeze multiplexing scaled by MuxPct (SEAT_MUX_PCT).
	trialPct := ctPolicy.SeatPct
	if trialPct == 0 {
		trialPct = -1 // explicit 0% disables unpaid cloud trial seats
	}
	a.seats = &waitlist.Service{Pool: a.pool, Total: cfg.SeatsTotal, TrialSeatPct: trialPct, MuxPct: cfg.SeatMuxPct, M: a.m, Log: log}
	seats := a.seats
	if polarOn {
		a.polar = billing.NewPolar(bcfg, log)
		a.overage = billing.NewOverage(a.pool, a.polar, bcfg, a.engine, a.m, log)
		a.billing = billing.NewService(a.pool, a.polar, bcfg, seats, a.overage, log)
		a.hooks = billing.NewWebhooks(a.pool, bcfg, a.m, log)
		a.hooks.Stop = a.engine
		a.hooks.Seats = seats
		log.Info("billing enabled", "event", "billing_enabled", "enforced", bcfg.Enforce, "environment", bcfg.Environment())
	} else {
		a.overage = billing.NewOverage(a.pool, nil, bcfg, a.engine, a.m, log)
		log.Info("billing disabled until POLAR_ACCESS_TOKEN is set (DECISIONS I-16, I-289, I-604)", "event", "billing_disabled")
	}
	if _, err := billing.RecordEnforcement(ctx, a.pool, bcfg.Enforce, "api", log); err != nil {
		return nil, err
	}

	parser, ok := config.NewParser()
	if !ok {
		log.Warn("nix-instantiate not found; fragments are accepted without a parse check", "event", "config_parse_unavailable")
		parser = nil
	}
	var verifier *auth.Verifier
	var users *auth.Provisioner
	if cfg.LogtoIssuer != "" {
		verifier = auth.NewVerifier(cfg.LogtoIssuer, cfg.APIResource, nil)
		users = auth.NewProvisioner(a.pool, auth.NewLogtoManagement(cfg.LogtoIssuer, cfg.LogtoM2MID, cfg.LogtoM2MSecret, nil))
	}
	if u := cfg.CLIReleasesURL; u != "off" && (u != "" || !cfg.Dev) {
		a.cliLatest = clirelease.New(u, log)
	}
	// The browser view's leg to the edge (DECISIONS I-1216). The api
	// presents its own client certificate from the platform CA, named
	// `api`, which is the only thing the relay admits; the relay's server
	// certificate comes from that same CA. With no VIEW_RELAY_ADDR the
	// client is nil and the view's mint route answers `unavailable`.
	var viewRelay *edge.Client
	if cfg.ViewRelayAddr != "" {
		apiCert, err := a.ca.X509().ClientTLS(pki.APIClientName)
		if err != nil {
			return nil, fmt.Errorf("api client certificate for the view relay: %w", err)
		}
		viewRelay, err = edge.New(cfg.ViewRelayAddr, apiCert, a.ca.X509().Pool())
		if err != nil {
			return nil, err
		}
		log.Info("browser view enabled", "event", "listen", "listener", "view_relay")
	}
	// Edge-direct Option A1 preview token signer (DECISIONS I-2087).
	// Fail-closed: missing or invalid key leaves previewSigner nil and
	// POST /v1/projects/{id}/preview/mint answers 503 preview_unconfigured.
	// Never log the key value.
	var previewSigner *previewtoken.Signer
	rawPreviewKey := cfg.PreviewSigningKey
	if rawPreviewKey == "" && cfg.PreviewSigningKeyFile != "" {
		b, err := os.ReadFile(cfg.PreviewSigningKeyFile)
		if err != nil {
			if !os.IsNotExist(err) {
				log.Error("app previews disabled: could not read PREVIEW_SIGNING_KEY_FILE", "event", "preview_disabled", "err", err.Error())
			}
		} else {
			rawPreviewKey = string(b)
		}
	}
	if rawPreviewKey != "" {
		keyBytes, err := previewtoken.ParseKey(rawPreviewKey)
		if err != nil {
			log.Error("app previews disabled: PREVIEW_SIGNING_KEY is invalid", "event", "preview_disabled", "err", err.Error())
		} else {
			signer, err := previewtoken.NewSigner(keyBytes)
			if err != nil {
				log.Error("app previews disabled: preview signer init failed", "event", "preview_disabled", "err", err.Error())
			} else {
				previewSigner = signer
			}
		}
	}
	previewOrigin := strings.TrimRight(cfg.PreviewOrigin, "/")
	if previewSigner != nil && previewOrigin != "" {
		log.Info("app previews enabled", "event", "preview_enabled", "origin", previewOrigin)
	}
	a.server = httpapi.New(httpapi.Deps{
		Pool: a.pool, Verifier: verifier, Users: users, CA: a.ca, Secrets: a.sec, Engine: a.engine, Logs: a.logs, Events: a.events, Outbox: a.outbox, Unsub: unsub, Questions: a.questions, Say: a.say,
		Parser: parser, Metrics: a.m, Registry: a.reg, Log: log, Billing: a.billing, Webhooks: a.hooks, Gate: a.gate, BillingEnforce: bcfg.Enforce,
		Gateway: httpapi.Gateway{Host: cfg.GatewayHost, Port: cfg.GatewayPort},
		Seats:   a.seats,
		Resting: a.resting,
		// The browser view's relay on the edge (DECISIONS I-1216); nil
		// makes the view's mint route answer `unavailable`. The dashboard's
		// origins are the ones its stream route accepts an upgrade from and
		// the ones CORS names with credentials.
		ViewRelay:      viewRelay,
		WorkspaceRelay: viewRelay,
		PreviewOrigin:  previewOrigin,
		PreviewSigner:  previewSigner,
		ViewOrigins:    httpapi.DashboardOrigins(cfg.DashboardURL),
		DashboardURL:   cfg.DashboardURL,
		// The webhook routes the edge serves (DECISIONS I-1110); the
		// token's envelope is the secrets store's, so it takes it.
		WebhookRoutes: a.routes,
		Slack:         a.slack,
		WebPush:       a.webpush,
		BYOStores:     a.byoStores,
		Triggers:      a.triggers,
		Connectors:    a.connectors,
		HostUpdates:   a.hostUpdates,
		Voice:         a.voice,
		Tokens:        tokens.NewStore(a.pool),
		// The http process cannot send a command (I-1162), so a changed
		// set is pushed by the grpc one, which the store's own NOTIFY
		// wakes. In API_MODE=all this is the same process and the push
		// is a fast path; in API_MODE=http there is no stream to send
		// on, and trying warned "host not connected" on every add about
		// a set that had already arrived.
		TriggerPush: triggerPush(a, cfg.Mode),
		CLILatest:   a.cliLatest.Version,
		CLIOldest:   clirelease.Oldest,
		Migrations: func(ctx context.Context) (int, error) {
			st, err := db.MigrateStatus(ctx, a.pool)
			return len(st.Pending), err
		},
	})
	return a, nil
}

// initCA creates the platform CA on the first start against an empty
// database. Until 2026-09-20 this was `repose-admin ca init`, a human step
// after the first deploy; on Coolify that step needs a running container,
// and a container whose api exits on ErrNotInitialised never runs long
// enough to exec into (DECISIONS I-90). Idempotent: ca.Init refuses when
// the CA exists, which is treated as done. Replicas serialise on an
// advisory lock: the one that gets it generates the keys, the others wait
// and load what it wrote. The keys are wrapped by the same Key Vault key
// as every other platform secret, so nothing about their storage changes.
func (a *App) initCA(ctx context.Context, log *slog.Logger) (*ca.CA, error) {
	if a.cfg.Dev {
		log.Warn("REPOSE_DEV=1: initialising the CA in the in-memory key vault", "event", "dev_ca")
	} else {
		log.Info("CA not initialised; generating the platform CA", "event", "ca_init")
	}
	for {
		release, ok, err := db.TryLock(ctx, a.pool, db.LockCAInit)
		if err != nil {
			return nil, err
		}
		if ok {
			err := ca.Init(ctx, a.sec)
			release()
			if err != nil && !errors.Is(err, ca.ErrAlreadyInitialised) {
				return nil, fmt.Errorf("ca init: %w", err)
			}
			return ca.Load(ctx, a.pool, a.sec)
		}
		// Another replica holds the lock and is generating; poll until its
		// secrets are readable.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		c, err := ca.Load(ctx, a.pool, a.sec)
		if err == nil {
			return c, nil
		}
		if !errors.Is(err, ca.ErrNotInitialised) {
			return nil, err
		}
	}
}

// HostCA exposes the X.509 host authority (tests, repose-admin).
func (a *App) HostCA() *pki.CA { return a.ca.X509() }

// Run serves until ctx ends, then drains.
func (a *App) Run(ctx context.Context) error {
	errCh := make(chan error, 8)
	var httpSrv, internalSrv, metricsSrv *http.Server
	var gs interface {
		GracefulStop()
		Stop()
	}
	bg, cancelBG := context.WithCancel(ctx)
	defer cancelBG()
	go a.logs.Run(bg)
	// Every api process, in every mode, binds the name-only secret rows
	// to their project in the background (DECISIONS I-474): startup does
	// not wait on Key Vault, and the passes retry until it answers.
	go a.sec.ResealLoop(bg, a.log, a.cfg.Reseal)

	if a.cfg.Mode == "http" || a.cfg.Mode == "all" {
		if a.cfg.LogtoIssuer == "" {
			a.log.Warn("REPOSE_DEV=1 without LOGTO_ISSUER: user routes will refuse every token", "event", "dev_no_logto")
		}
		httpSrv = &http.Server{Addr: a.cfg.Listen, Handler: a.server.Handler(), ReadHeaderTimeout: 10 * time.Second}
		go func() { errCh <- serve(httpSrv, "http", a.log) }()
		if a.cliLatest != nil {
			go a.cliLatest.Run(bg)
		}
	}
	if a.cfg.Mode == "grpc" || a.cfg.Mode == "all" {
		var serverCert *tls.Certificate
		if a.cfg.GRPCServerCert != "" {
			c, err := tls.LoadX509KeyPair(a.cfg.GRPCServerCert, a.cfg.GRPCServerKey)
			if err != nil {
				return fmt.Errorf("grpc server certificate: %w", err)
			}
			serverCert = &c
		}
		names := a.cfg.GRPCServerNames
		if len(names) == 0 {
			names = []string{"localhost", "127.0.0.1"}
		}
		tlsCfg, err := a.hostMgr.TLSConfig(serverCert, names...)
		if err != nil {
			return err
		}
		grpcSrv := a.hostMgr.GRPCServer(tlsCfg)
		gs = grpcSrv
		ln, err := net.Listen("tcp", a.cfg.GRPCListen)
		if err != nil {
			return fmt.Errorf("grpc listen: %w", err)
		}
		a.log.Info("grpc listening", "event", "listen", "addr", a.cfg.GRPCListen)
		go func() { errCh <- grpcSrv.Serve(ln) }()
		// /internal over HTTPS with the gateway's client certificate, and
		// only that one: a host's certificate comes from the same CA
		// (I-431).
		itls := pki.RequireClientName(tlsCfg, pki.GatewayClientName)
		internalSrv = &http.Server{Addr: a.cfg.InternalListen, Handler: a.server.InternalHandler(), TLSConfig: itls, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			a.log.Info("internal listening", "event", "listen", "addr", a.cfg.InternalListen)
			err := internalSrv.ListenAndServeTLS("", "")
			if !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("internal: %w", err)
			}
		}()
		// The connector proxy's pulls (DECISIONS I-1840): its own listener,
		// behind its own client certificate, so neither the gateway's nor
		// a host's opens it.
		if a.cfg.ConnectorProxyListen != "" {
			ptls := pki.RequireClientName(tlsCfg, connproxyclient.CNProxy)
			cpSrv := &http.Server{Addr: a.cfg.ConnectorProxyListen, Handler: a.server.ConnectorProxyHandler(), TLSConfig: ptls, ReadHeaderTimeout: 10 * time.Second}
			go func() {
				a.log.Info("connector proxy listener", "event", "listen", "addr", a.cfg.ConnectorProxyListen)
				if err := cpSrv.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
					errCh <- fmt.Errorf("connector proxy listener: %w", err)
				}
			}()
			defer func() { _ = cpSrv.Close() }()
		}
		go a.engine.Run(bg)
		go a.outbox.Run(bg)
		go a.questions.Run(bg)
		// The say delivery worker (DECISIONS I-1162): only the process
		// holding the host streams can send a SayToAgent, and the http
		// replica waits on the row this one writes back.
		go a.say.Run(bg)
		// The owners' update holds (DECISIONS I-2066): only this process
		// holds the streams.
		go a.hostUpdates.Run(bg)
		// Zero-restart workspace daemon rollout delivery (DECISIONS I-2096).
		go a.workspaceUpdates.Run(bg)
		go a.layers.Run(bg)
		go a.agentPacks.Run(bg)
		// Proactive erofs base image prefetch delivery (DECISIONS I-2108).
		go a.basePrefetch.Run(bg)
		// Account-wide host GPU voice handoff worker (DECISIONS I-2819).
		go a.voice.Run(bg)
		// Owned-host local SSH edge revocation listener & safety sync (DECISIONS I-3041).
		go a.localEdge.Run(bg)
		go a.loops(bg)
	}
	if a.cfg.MetricsListen != "" && a.cfg.MetricsListen != "off" {
		metricsSrv = &http.Server{Addr: a.cfg.MetricsListen, Handler: a.server.MetricsHandler(), ReadHeaderTimeout: 10 * time.Second}
		go func() { errCh <- serve(metricsSrv, "metrics", a.log) }()
	}
	a.server.SetReady(true)
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
		if runErr != nil {
			a.log.Error("listener failed", "event", "listen_fail", "err", runErr.Error())
		}
	}
	a.log.Info("shutting down", "event", "shutdown")
	a.server.SetReady(false)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if httpSrv != nil {
		_ = httpSrv.Shutdown(shutdownCtx) // best effort during drain
	}
	if internalSrv != nil {
		_ = internalSrv.Shutdown(shutdownCtx)
	}
	if metricsSrv != nil {
		_ = metricsSrv.Shutdown(shutdownCtx)
	}
	if gs != nil {
		done := make(chan struct{})
		go func() { gs.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			gs.Stop()
		}
	}
	cancelBG()
	if a.otelOff != nil {
		_ = a.otelOff(shutdownCtx)
	}
	a.pool.Close()
	return runErr
}

func serve(s *http.Server, name string, log *slog.Logger) error {
	log.Info(name+" listening", "event", "listen", "addr", s.Addr)
	err := s.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("%s: %w", name, err)
}

// loops runs the periodic jobs of the grpc app.
func (a *App) loops(ctx context.Context) {
	blob := a.blob
	if blob == nil {
		a.log.Warn("snapshot blob store unset: snapshot expiry only marks rows", "event", "blob_unset")
		blob = markOnly{}
	}
	// A log line at start is read once and then scrolls away, so the state
	// is also a gauge: with no blob store the retention deletes no bytes
	// and Postgres still reports the rows deleted (I-800).
	if a.m != nil {
		configured := 0.0
		if _, markOnlyStore := blob.(markOnly); !markOnlyStore {
			configured = 1
		}
		a.m.BlobConfigured.Set(configured)
	}
	expiry := snapshots.New(a.pool, blob, a.m, a.log)
	expiry.Hosts = hostSnapshots{a.hostMgr}
	expiry.BYOStores = a.byoStores
	go expiry.Run(ctx, 24*time.Hour)
	go expiry.RunAgeGauge(ctx, time.Hour)
	if a.engine != nil {
		snapSched := snapshots.NewScheduler(a.pool, a.engine, a.log)
		go snapSched.Run(ctx, snapshots.DefaultScheduleInterval)
	}
	rollup := billing.NewRollup(a.pool, a.m, a.log)
	// The burst allowance (DECISIONS I-1128). It reads usage_hours, so
	// it runs beside the rollup that fills them and under the same lock.
	burst := billing.NewAllowance(a.pool, a.hostMgr, a.log)
	fleet := billing.NewFleet(a.pool, a.m)
	dunning := billing.NewDunning(a.pool, a.engine, a.events, a.bcfg, a.m, a.log)
	bump := basebump.New(a.pool, a.engine, a.events, a.log)
	idleWarn := &idle.Warner{Pool: a.pool, Events: a.events}
	// A machine whose guestd has not answered for about three minutes
	// (DECISIONS I-1652): one event per silent stretch.
	silentWarn := &answering.Warner{Pool: a.pool, Events: a.events}
	// A rest held paused past the freeze line (DECISIONS I-2022): one
	// event per rest, saying why.
	heldWarn := &resting.HeldWarner{Pool: a.pool, Events: a.events}
	frozenExpire := &resting.FrozenExpirer{
		Pool:      a.pool,
		Engine:    a.engine,
		Events:    a.events,
		Log:       a.log,
		Retention: time.Duration(a.cfg.FrozenRetentionDays) * 24 * time.Hour,
	}
	reaper := &temp.Reaper{Pool: a.pool, Engine: a.engine, Events: a.events, Log: a.log}
	inviter := &waitlist.Inviter{Pool: a.pool, Total: a.cfg.SeatsTotal, MuxPct: a.cfg.SeatMuxPct, M: a.m, Log: a.log}
	a.engine.SetOnFinished(func(ctx context.Context, op *store.Op) {
		bump.OnOpFinished(ctx, op)
		a.resume.OnOpFinished(ctx, op)
	})
	go bump.Run(ctx)
	// Machines a host restart stopped start again (DECISIONS I-645), on
	// the replica that holds the resume lock. REPOSE_RESUME=off holds them.
	if !a.resume.Enabled() {
		a.log.Warn("REPOSE_RESUME=off: machines a host restart stops are not started again", "event", "guest_resume")
	}
	go a.resume.Run(ctx)
	// The rest rule, every minute, on the replica that holds its own lock
	// (I-818).
	go a.resting.Run(ctx)
	// The trigger clock: it claims the schedules that are due and sends
	// every pending run, on the replica that holds its own lock (I-1252).
	go a.triggerClock.Run(ctx)
	// Connectors: the minute's expiry, retries, re-derives and federation
	// pushes, and the day's sweep, each on one replica at a time.
	go a.connectorLoop(ctx)
	// The abuse gauges (BusyUnattended, EgressHigh, held projects) are
	// read-only aggregates; every replica exports them and the alerts take
	// the max (DECISIONS I-239).
	abuseTick := time.NewTicker(5 * time.Minute)
	defer abuseTick.Stop()
	refreshAbuse := func() {
		if err := a.abuse.Refresh(ctx); err != nil && ctx.Err() == nil {
			a.log.Error("abuse gauges", "event", "abuse_refresh_fail", "err", err.Error())
		}
	}
	refreshAbuse()
	// Both of these are published again every minute below. They run once
	// here so a redeploy's first scrape reads a number rather than an
	// absent series (I-800, I-802).
	if err := rollup.Lag(ctx); err != nil && ctx.Err() == nil {
		a.log.Error("rollup lag", "event", "rollup_lag_fail", "err", err.Error())
	}
	if err := fleet.Refresh(ctx); err != nil && ctx.Err() == nil {
		a.log.Error("fleet gauges", "event", "fleet_refresh_fail", "err", err.Error())
	}
	// Silence while no replica ran is not a host's: HostNotices counts
	// a host's silence from this start at the earliest (I-2058).
	started := time.Now()
	sweep := time.NewTicker(15 * time.Second)
	hourly := time.NewTicker(time.Minute)
	daily := time.NewTicker(24 * time.Hour)
	limiters := time.NewTicker(10 * time.Minute)
	defer sweep.Stop()
	defer hourly.Stop()
	defer daily.Stop()
	defer limiters.Stop()
	lastRollup := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			if _, err := a.hostMgr.Sweep(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("host sweep", "event", "sweep_fail", "err", err.Error())
			}
			// An owned host's offline and back notices (I-2058), from
			// the states the sweep just wrote. A failure leaves the
			// hosts row unchanged, and the next sweep tries again.
			if err := a.events.HostNotices(ctx, started); err != nil && ctx.Err() == nil {
				a.log.Error("host offline notices", "event", "host_offline_fail", "err", err.Error())
			}
		case now := <-hourly.C:
			// The rollup's lag, from every replica and outside the
			// rollup's lock, because the gauge the rollup itself sets
			// rises only when a rollup succeeds (I-800, Rollup.Lag).
			if err := rollup.Lag(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("rollup lag", "event", "rollup_lag_fail", "err", err.Error())
			}
			// The subscription and revenue gauges, from every replica and
			// outside any lock (I-802, billing.Fleet).
			if err := fleet.Refresh(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("fleet gauges", "event", "fleet_refresh_fail", "err", err.Error())
			}
			// The seats waitlist expires holds that ran out and invites
			// the oldest waiting users while a seat is free, every minute,
			// one replica at a time (DECISIONS I-269, I-290).
			if release, ok, err := db.TryLock(ctx, a.pool, db.LockWaitlistTick); err == nil && ok {
				invited, expired, err := inviter.Run(ctx, now)
				if err != nil && ctx.Err() == nil {
					a.log.Error("waitlist tick", "event", "waitlist_invite_fail", "err", err.Error())
				}
				if invited > 0 {
					a.log.Info("waitlisted users invited", "event", "waitlist_invite", "count", invited)
				}
				if expired > 0 {
					a.log.Info("waitlist holds expired", "event", "waitlist_expire", "count", expired)
				}
				release()
			}
			// Temporary machines: the hour's warning and the destroy at
			// expiry, every minute, one replica at a time (DECISIONS
			// I-347, I-350). The daily ticker would not do: a redeploy
			// restarts it (I-112).
			if release, ok, err := db.TryLock(ctx, a.pool, db.LockSweeper); err == nil && ok {
				res, err := reaper.Run(ctx, now)
				if err != nil && ctx.Err() == nil {
					a.log.Error("temporary machines", "event", "temp_reap_fail", "err", err.Error())
				}
				if res.Warned > 0 || res.Destroyed > 0 {
					a.log.Info("temporary machines", "event", "temp_reap", "warned", res.Warned, "destroyed", res.Destroyed, "waiting", res.Waiting)
				}
				if n, err := silentWarn.Run(ctx, now); err != nil && ctx.Err() == nil {
					a.log.Error("not answering", "event", "not_answering_fail", "err", err.Error())
				} else if n > 0 {
					a.log.Info("machines not answering", "event", "not_answering", "count", n)
				}
				if n, err := heldWarn.Run(ctx, now); err != nil && ctx.Err() == nil {
					a.log.Error("not frozen", "event", "not_frozen_fail", "err", err.Error())
				} else if n > 0 {
					a.log.Info("machines kept paused past the freeze line", "event", "not_frozen", "count", n)
				}
				// Fast cardless cloud trial anti-abuse guardrails (DECISIONS I-2362):
				// enforce the 25 GB hard egress cap from live samples and auto-freeze
				// sustained unattended >90% CPU guests every minute.
				if a.overage != nil {
					if _, err := a.overage.HardStopCloudTrials(ctx); err != nil && ctx.Err() == nil {
						a.log.Error("cloud trial egress guard", "event", "overage_fail", "err", err.Error())
					}
				}
				if n, err := a.abuse.CheckTrialCPU(ctx); err != nil && ctx.Err() == nil {
					a.log.Error("cloud trial cpu guard", "event", "abuse_stop_fail", "err", err.Error())
				} else if n > 0 {
					a.log.Warn("cloud trial unattended cpu guarded", "event", "abuse_stop", "kind", abuse.KindTrialCPU, "count", n)
				}
				if n, err := frozenExpire.Run(ctx, now); err != nil && ctx.Err() == nil {
					a.log.Error("frozen retention", "event", "frozen_expire_fail", "err", err.Error())
				} else if n > 0 {
					a.log.Info("expired frozen machines stopped with snapshot", "event", "frozen_expired", "count", n)
				}
				release()
			}
			// Rollup at :05 past each hour, under the advisory lock.
			if now.Minute() < 5 || now.Sub(lastRollup) < 50*time.Minute {
				continue
			}
			release, ok, err := db.TryLock(ctx, a.pool, db.LockRollup)
			if err != nil || !ok {
				if !ok {
					a.log.Info("rollup: not leader", "event", "rollup_skip")
				}
				continue
			}
			if _, err := rollup.Due(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("rollup", "event", "rollup_fail", "err", err.Error())
			}
			// Past-due accounts are stopped from the same hourly tick and
			// under the same lock, so only one replica acts (§5.6); the
			// egress overage line and hard stop run beside it (I-289).
			if _, err := dunning.Run(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("dunning", "event", "dunning_fail", "err", err.Error())
			}
			if _, _, err := a.overage.Run(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("overage", "event", "overage_fail", "err", err.Error())
			}
			// Burst past the plan's allowance stops at the base cores
			// each class sells; nothing is charged and no machine stops
			// (DECISIONS I-1128). It reconciles, so a missed tick costs
			// an hour and nothing else.
			if _, err := burst.Run(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("burst allowance", "event", "burst_allowance_fail", "err", err.Error())
			}
			// The idle-cost warning: one notification per idle stretch,
			// never a stop (DECISIONS I-262, R1-5).
			if n, err := idleWarn.Run(ctx, now); err != nil && ctx.Err() == nil {
				a.log.Error("idle warning", "event", "idle_warn_fail", "err", err.Error())
			} else if n > 0 {
				a.log.Info("idle warnings raised", "event", "idle_warn", "count", n)
			}
			release()
			lastRollup = now
		case <-daily.C:
			release, ok, err := db.TryLock(ctx, a.pool, db.LockCertCleanup)
			if err != nil || !ok {
				continue
			}
			if n, err := a.ca.Prune(ctx, 30*24*time.Hour); err == nil {
				a.log.Info("certificates pruned", "event", "cert_prune", "count", n)
			}
			if err := db.EnsurePartitions(ctx, a.pool, time.Now()); err != nil {
				a.m.PartitionDropFailTotal.Inc()
				a.log.Error("partitions", "event", "partition_fail", "err", err.Error())
			}
			if dropped, err := db.DropExpiredPartitions(ctx, a.pool, time.Now()); err != nil {
				a.m.PartitionDropFailTotal.Inc()
				a.log.Error("partition drop", "event", "partition_drop_fail", "err", err.Error())
			} else if len(dropped) > 0 {
				a.log.Info("partitions dropped", "event", "partition_drop", "count", len(dropped))
			}
			if n, err := a.logs.Trim(ctx, 20); err == nil && n > 0 {
				a.log.Info("build logs trimmed", "event", "buildlog_trim", "rows", n)
			}
			release()
		case <-limiters.C:
			a.server.SweepLimiters()
		case <-abuseTick.C:
			refreshAbuse()
		}
	}
}

// markOnly is the blob store when no account is configured: rows are
// marked deleted and the Blob lifecycle rules (workstream 11) reclaim.
type markOnly struct{}

func (markOnly) Delete(context.Context, string) error { return nil }

// triggerPush is the fast path for a changed set, in the process that
// holds the host's streams. In API_MODE=http there is none, and the
// NOTIFY the store writes is the whole hand-off.
func triggerPush(a *App, mode string) func(context.Context, uuid.UUID) {
	if mode == "http" {
		return nil
	}
	return func(ctx context.Context, projectID uuid.UUID) { a.pushTriggers(ctx, projectID) }
}

// pushTriggers sends the project's whole trigger set to its machine
// (DECISIONS I-1248). A machine that is not running is not an error: the
// api sends the set again at its next start, which is what makes a guest
// that lost it come back with it.
func (a *App) pushTriggers(ctx context.Context, projectID uuid.UUID) {
	if a.triggers == nil {
		return
	}
	var guestID, hostID *uuid.UUID
	var state string
	var relay bool
	if err := a.pool.QueryRow(ctx,
		`select state, guest_id, host_id, agent_relay from projects where id = $1`, projectID).
		Scan(&state, &guestID, &hostID, &relay); err != nil {
		return
	}
	if state != "running" || guestID == nil || hostID == nil {
		return
	}
	set, err := a.triggers.ForGuest(ctx, projectID)
	if err != nil {
		a.log.Error("trigger set", "event", "trigger_run", "err", err.Error())
		return
	}
	cmd := triggerSetCommand(*guestID, set, relay)
	if err := a.hostMgr.Send(ctx, *hostID, cmd); err != nil {
		// The set is state the api owns, not an event: the next start
		// carries it, so a host that is away costs nothing but latency.
		a.log.Warn("trigger set not pushed", "event", "trigger_run", "err", err.Error())
		return
	}
	a.writeTriggerPrompts(ctx, projectID, *guestID, *hostID)
}

// triggerSetCommand is the push of a project's trigger set, which carries
// the agent relay's switch too (I-1786): a changed switch reaches a
// running machine with it, at once.
func triggerSetCommand(guestID uuid.UUID, set []*hostdv1.Trigger, relay bool) *hostdv1.Command {
	return &hostdv1.Command{
		CommandId: store.NewID().String(),
		Cmd: &hostdv1.Command_SetTriggers{SetTriggers: &hostdv1.SetTriggers{
			GuestId: guestID.String(), Triggers: set, AgentRelay: &relay,
		}},
	}
}

// writeTriggerPrompts gives the machine every prompt a browser typed and
// the api has not delivered yet, then forgets each one (DECISIONS
// I-1266). The http process cannot reach a host (I-1162), so the text
// waits on a row between the two processes; this is the end of that
// hand-off, and the api holds no prompt once the machine has it. A text
// that never arrives is swept after PromptHandoff and the trigger's
// first fire says the prompt file is missing, which the user reads in
// the runs list.
//
// The prompt is the user's own words: no log line carries it, or its
// trigger's name, or the path it went to. The size is a number and is
// allowed (OBSERVABILITY.md).
func (a *App) writeTriggerPrompts(ctx context.Context, projectID, guestID, hostID uuid.UUID) {
	pending, err := a.triggers.PendingPrompts(ctx, projectID)
	if err != nil {
		a.log.Error("trigger prompts", "event", "trigger_run", "err", err.Error())
		return
	}
	for _, p := range pending {
		cmd := &hostdv1.Command{
			CommandId: store.NewID().String(),
			Cmd: &hostdv1.Command_WriteTriggerPrompt{WriteTriggerPrompt: &hostdv1.WriteTriggerPrompt{
				GuestId: guestID.String(), Trigger: p.Trigger,
				Workdir: p.Workdir, PromptPath: p.PromptPath, Text: []byte(p.Body),
			}},
		}
		if err := a.hostMgr.Send(ctx, hostID, cmd); err != nil {
			a.log.Warn("trigger prompt not written", "event", "trigger_run", "err", err.Error())
			return
		}
		if err := a.triggers.ClearPrompt(ctx, projectID, p.Trigger); err != nil {
			a.log.Error("trigger prompt not forgotten", "event", "trigger_run", "err", err.Error())
		}
		a.log.Info("trigger prompt sent", "event", "trigger_run", "bytes", len(p.Body))
	}
}

// StartForTrigger starts a stopped machine for a fire on a trigger that
// says --start (DECISIONS I-1252). It is the owner's own start path, so
// the plan's memory, an abuse hold and billing refuse it exactly as they
// refuse `repose start`, and the start is at most once per project per
// webhooks.StartInterval, which is the rule a delivery already obeys
// (I-1114). A refusal is not an error: the run's row records which.
func (a *App) StartForTrigger(ctx context.Context, projectID uuid.UUID) (bool, string, error) {
	p, err := store.GetProject(ctx, a.pool, projectID)
	if err != nil {
		return false, "", err
	}
	if p.DestroyedAt != nil || p.State != "stopped" {
		return false, triggerrun.ReasonStopped, nil
	}
	claimed, err := a.routes.ClaimStart(ctx, projectID)
	if err != nil {
		return false, "", err
	}
	if !claimed {
		// Another fire or a delivery started it within the window; the
		// next pass of the clock sends the run.
		return false, triggerrun.ReasonStopped, nil
	}
	u, err := store.GetUser(ctx, a.pool, p.UserID)
	if err != nil {
		return false, "", err
	}
	var res *lifecycle.Result
	err = db.InTx(ctx, a.pool, func(tx db.Tx) error {
		var ierr error
		res, ierr = lifecycle.Start(ctx, tx, lifecycle.Deps{Pool: a.pool, Engine: a.engine, Gate: a.gate}, u, projectID, lifecycle.Options{})
		return ierr
	})
	var ref *lifecycle.Refusal
	if errors.As(err, &ref) {
		reason := triggerrun.ReasonStopped
		if ref.Code == "payment_required" || ref.Code == "plan_limit" {
			reason = triggerrun.ReasonPlanLimit
		}
		a.log.Info("trigger start refused", "event", "trigger_run",
			"project_id", projectID.String(), "reason", ref.Code)
		return false, reason, nil
	}
	if err != nil {
		return false, "", err
	}
	a.engine.Kick()
	if _, err := store.Audit(ctx, a.pool, "api:trigger", "trigger_start", projectID.String(),
		map[string]any{"op_id": res.OpID.String()}); err != nil {
		return false, "", err
	}
	a.log.Info("a trigger started a machine", "event", "trigger_run",
		"project_id", projectID.String(), "op_id", res.OpID.String())
	return true, "", nil
}

// StopAfterRun stops the machine a finished run's own fire started, when
// its trigger says --stop-after (DECISIONS I-1252). repose stops no
// machine on its own; this is the flag the user set, so it is their
// instruction. A machine somebody is attached to is left alone: a stop
// under an SSH session or a tmux client would take the user's own work
// with it.
func (a *App) StopAfterRun(ctx context.Context, runID uuid.UUID) {
	projectID, ok, err := a.triggers.StopAfter(ctx, runID)
	if err != nil || !ok {
		if err != nil {
			a.log.Error("trigger stop-after", "event", "trigger_run", "err", err.Error())
		}
		return
	}
	busy, err := a.someoneAttached(ctx, projectID)
	if err != nil || busy {
		if busy {
			a.log.Info("trigger stop-after held: somebody is attached", "event", "trigger_run",
				"project_id", projectID.String())
		}
		return
	}
	p, err := store.GetProject(ctx, a.pool, projectID)
	if err != nil || p.State != "running" {
		return
	}
	// A stop is an op, as `repose stop` is: the engine owns it, and a
	// project with an op already under way keeps that one.
	if _, err := a.engine.Enqueue(ctx, a.pool, ops.NewOp{Kind: ops.KindStop, ProjectID: &projectID,
		Params: map[string]any{"snapshot": true}, Phases: ops.PlanStop()}, false); err != nil {
		a.log.Info("trigger stop-after did not stop the machine", "event", "trigger_run",
			"project_id", projectID.String())
		return
	}
	a.engine.Kick()
	a.log.Info("a trigger stopped the machine it started", "event", "trigger_run",
		"project_id", projectID.String())
}

// someoneAttached reports whether the project's latest sample saw an SSH
// session or a tmux client, which is the same presence the notification
// hold reads.
func (a *App) someoneAttached(ctx context.Context, projectID uuid.UUID) (bool, error) {
	var sessions, clients int
	err := a.pool.QueryRow(ctx, `select coalesce(ssh_sessions, 0), coalesce(tmux_clients, 0)
		from meter_samples where project_id = $1 order by ts desc limit 1`, projectID).Scan(&sessions, &clients)
	if err != nil {
		// No sample at all is nobody attached, which is the safe reading
		// for a machine this fire started seconds ago.
		return false, nil
	}
	return sessions > 0 || clients > 0, nil
}

// hostSnapshots sends an owned host's snapshot expiry to that host as
// hostd's DeleteSnapshot (DECISIONS I-1636). The send is the delete's
// whole part here: hostd's delete is idempotent, and a host with no
// stream now keeps the row for the next run.
type hostSnapshots struct{ m *hostmgr.Server }

func (h hostSnapshots) DeleteOnHost(ctx context.Context, hostID uuid.UUID, path string) error {
	cmd := &hostdv1.Command{CommandId: store.NewID().String(), Cmd: &hostdv1.Command_DeleteSnapshot{DeleteSnapshot: &hostdv1.DeleteSnapshot{BlobPath: path}}}
	if err := h.m.Send(ctx, hostID, cmd); err != nil {
		if errors.Is(err, hostmgr.ErrHostNotConnected) {
			return snapshots.ErrHostAway
		}
		return err
	}
	return nil
}
