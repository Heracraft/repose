// Package httpapi serves docs/interfaces/api.md: the user routes behind
// Logto JWT verification on the HTTP app, the /internal routes behind
// the gateway's client certificate, and /healthz and /readyz; /metrics is
// the separate metrics listener only (DECISIONS I-136).
// Every response carries X-Request-Id; errors use the documented
// envelope; ids are validated as UUIDs before the database is touched.
package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/heracraft/repose/internal/api/auth"
	"github.com/heracraft/repose/internal/api/buildlog"
	"github.com/heracraft/repose/internal/api/ca"
	"github.com/heracraft/repose/internal/api/config"
	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/questions"
	"github.com/heracraft/repose/internal/api/ratelimit"
	"github.com/heracraft/repose/internal/api/say"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/slack"
	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/tokens"
	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/api/voice"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/api/webhooks"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
	"github.com/heracraft/repose/internal/previewtoken"
)

// Gateway is what POST /certs tells the CLI about the SSH gateway.
type Gateway struct {
	Host string
	Port int
}

// Deps is everything the handlers need.
type Deps struct {
	Pool     *db.Pool
	Verifier *auth.Verifier
	Users    *auth.Provisioner
	CA       *ca.CA
	Secrets  *secrets.Store
	Engine   *ops.Engine
	Logs     *buildlog.Store
	Events   *events.Ingest
	Outbox   *notify.Outbox
	// Unsub verifies the email unsubscribe link (13-notifications.md §5.6);
	// nil makes /notify/unsubscribe answer 503 rather than panic.
	Unsub *notify.Unsubscriber
	// Questions is repose-ask's store (DECISIONS I-245); nil answers the
	// question routes with 500.
	Questions *questions.Service
	// Say carries `repose say` to the machine (DECISIONS I-1144); nil
	// answers POST /projects/:id/say with 500.
	Say *say.Service
	// Triggers owns a project's triggers and their runs (DECISIONS
	// I-1248); nil answers every trigger route `internal`. TriggerPush,
	// when set, tells the machine the set changed: it is the grpc
	// process's job, so the http one calls it through the app.
	// Connectors is the account's provider connections and their grants
	// (DECISIONS I-1834); nil answers every connector route `unavailable`.
	Connectors  *connectors.Service
	Triggers    *triggers.Store
	TriggerPush func(ctx context.Context, projectID uuid.UUID)
	// HostUpdates is the rollout channel and the owners' update holds
	// (DECISIONS I-2064, I-2066); nil answers the channel 404 and a hold
	// `internal`.
	HostUpdates *hostupdate.Service
	// Voice routes account-wide Workspace speech-to-text to any online owned
	// GPU host (DECISIONS I-2819); nil answers voice routes unavailable.
	Voice *voice.Service
	// Tokens is the api's own bearers (DECISIONS I-1314); nil refuses
	// every `rpt_` token as invalid and answers the token routes 500.
	Tokens   *tokens.Store
	Parser   *config.Parser
	Metrics  *metrics.M
	Registry *prometheus.Registry
	Log      *slog.Logger
	// Billing is the /billing routes' service (DECISIONS I-289); nil makes
	// every one answer 503 billing_disabled.
	Billing *billing.Service
	// Webhooks applies Polar events; nil makes POST /billing/webhook
	// answer 503 billing_disabled.
	Webhooks *billing.Webhooks
	// Gate is the compute gate; nil builds a disabled one (no Polar, so
	// every non-exempt user is subscription_required) that honours
	// BillingEnforce.
	Gate *billing.Gate
	// BillingEnforce is BILLING_ENFORCE (§8): false keeps metering but
	// stops blocking starts. Read only when Gate is nil.
	BillingEnforce bool
	Gateway        Gateway
	// Migrations reports pending migrations for /healthz.
	Migrations func(ctx context.Context) (pending int, err error)
	// Limits override the documented per-minute rate limits (tests).
	Limits *RateLimits
	// Seats is the seats waitlist (DECISIONS I-290): POST /billing/waitlist
	// joins it, GET /public/seats and GET /billing read its count, and
	// checkout asks it before a Polar checkout. nil answers those
	// routes with 500 (tests that do not care).
	Seats *waitlist.Service
	// CLILatest is the newest CLI release ("v0.1.32"), named in every
	// answer's X-Repose-CLI-Latest header (DECISIONS I-626); nil or ""
	// sends no header.
	CLILatest func() string
	// CLIOldest is the oldest CLI release this api still answers as
	// documented ("v0.1.30"), named in every answer's X-Repose-CLI-Oldest
	// header (DECISIONS I-1088); "" sends no header.
	CLIOldest string
	// Resting wakes a machine that rests (DECISIONS I-818) for the
	// gateway's POST /internal/wake, which the grpc process serves, so it
	// sends on that process's host stream. nil makes the wake route
	// answer 503.
	Resting Waker
	// UserWake is the wake a user route asks for: the browser view's mint
	// and a keep_awake the user has just turned on. Those routes run in
	// the http process, which holds no host's stream, so the wake is an
	// op, as `repose start` is (DECISIONS I-1642). nil uses Engine's
	// Wake; tests put a fake here.
	UserWake Waker
	// DashboardURL is the deployment's own origin, which the addresses
	// in a host refusal are built from (DECISIONS I-1366). Empty uses
	// https://repose.run, the same fallback billing.Config has.
	DashboardURL string
	// ViewOrigins are the browser origins the view's stream route accepts
	// an upgrade from and CORS names with credentials (DashboardOrigins of
	// DASHBOARD_URL: its origin and the www twin). The ticket is
	// a cookie, so it is ambient; empty switches the check off, which is
	// what a test api gets.
	ViewOrigins []string
	// ViewIdle overrides the view stream's idle close (tests); zero is
	// the documented 120 s.
	ViewIdle time.Duration
	// ViewRelay dials the edge's browser-view relay (DECISIONS I-1216);
	// nil makes POST /projects/{id}/browser/view answer `unavailable`,
	// which is what an api with no VIEW_RELAY_ADDR does.
	ViewRelay ViewDialer
	// WorkspaceRelay dials the edge's relay to a guest's workspace Unix socket
	// (DECISIONS I-2083); nil makes workspace routes answer 503
	// workspace_unavailable.
	WorkspaceRelay WorkspaceDialer
	// PreviewOrigin is PREVIEW_ORIGIN (e.g. https://preview.repose.run,
	// trailing slash trimmed) and PreviewSigner signs Option A1 preview
	// tokens (DECISIONS I-2087). Either unset makes preview minting answer
	// 503 preview_unconfigured.
	PreviewOrigin string
	PreviewSigner *previewtoken.Signer
	// WebhookRoutes is a project's public webhook routes (DECISIONS
	// I-1110): the `repose webhooks` routes and the table the edge syncs.
	// nil makes every one of them answer 500, which is what a test that
	// does not care gets.
	WebhookRoutes *webhooks.Store
	// Slack is the Slack app (DECISIONS I-1800); nil or unconfigured makes
	// its routes answer `unavailable` and Slack's requests 503.
	Slack *slack.Service
	// WebPush is browser notifications (DECISIONS I-1926); nil or without
	// a VAPID key, GET /me says push is off and subscribing answers
	// `unavailable`.
	WebPush *notify.WebPush
	// BYOStores manages account-scoped BYO S3 snapshot storage for owned hosts
	// (DECISIONS I-3048); nil falls back to constructing one from Pool+Secrets.
	BYOStores *snapshots.BYOManager
}

// ViewDialer is internal/api/edge's Dial, the one leg where the api dials
// the edge. An interface here so the HTTP layer can be tested with a fake
// relay, and so nothing but the stream handler depends on the transport.
type ViewDialer interface {
	Dial(ctx context.Context, projectID, login, guestIP string) (net.Conn, error)
}

// WorkspaceDialer is internal/api/edge's DialWorkspace, opening a relayed
// connection to a project's guest workspace Unix socket (DECISIONS I-2083).
type WorkspaceDialer interface {
	DialWorkspace(ctx context.Context, projectID, login, guestIP string) (net.Conn, error)
}

// Waker is internal/api/resting's Wake, the api's only way to resume a
// machine that rests. It is an interface here so the HTTP layer does not
// depend on the service that owns the host stream.
type Waker interface {
	Wake(ctx context.Context, projectID uuid.UUID, reason string) (*hostdv1.WakeResult, error)
}

// userWake is the waker for a user route (I-1642): Deps.UserWake, or
// the ops engine, or nil when neither is configured.
func (s *Server) userWake() Waker {
	if s.d.UserWake != nil {
		return s.d.UserWake
	}
	if s.d.Engine != nil {
		return s.d.Engine
	}
	return nil
}

// hostBusyErr matches ops.ErrHostBusy and resting.ErrHostBusy.
type hostBusyErr interface {
	error
	HostBusy() bool
}

// hostBusyRetryAfterS is the Retry-After hint returned on 503 host_busy.
const hostBusyRetryAfterS = 30

func isHostBusy(err error) bool {
	var hb hostBusyErr
	return errors.As(err, &hb) && hb.HostBusy()
}

// wakeFailed is a user route's answer to a wake that failed, in words the
// user can act on (I-1642): `503 unavailable` with detail.reason
// wake_failed, or `503 host_busy` when host RAM is temporarily full
// (I-2582). An error the wake did not produce stays a 500.
func wakeFailed(slug string, err error) error {
	if r := thawRefused(err); r != nil {
		return r
	}
	if isHostBusy(err) {
		return withDetail(errf("host_busy", "%s could not thaw: its host has too little free memory. Try again shortly; on your own server, freeze or stop another machine first", slug),
			map[string]any{"reason": "host_busy", "retry_after_s": hostBusyRetryAfterS})
	}
	var we *ops.WakeError
	switch {
	case errors.Is(err, ops.ErrWakeNoHost):
		return withDetail(errf("unavailable", "%s did not wake: its host is not connected", slug), map[string]any{"reason": "wake_failed"})
	case errors.Is(err, ops.ErrWakeTimeout):
		return withDetail(errf("unavailable", "%s did not wake within %d seconds", slug, int(ops.WakeWait.Seconds())), map[string]any{"reason": "wake_failed"})
	case errors.As(err, &we):
		return withDetail(errf("unavailable", "%s did not wake: %s", slug, strings.TrimSuffix(we.Message, ".")), map[string]any{"reason": "wake_failed"})
	}
	return err
}

// thawRefused is the answer to a frozen machine's wake the plan's memory
// has no room for (DECISIONS I-1934): 402 payment_required with
// detail.reason plan_limit and the start's sentence, as a refused start
// answers. nil for any other error.
func thawRefused(err error) error {
	var ref *billing.Refusal
	if errors.As(err, &ref) {
		return withDetail(errf("payment_required", "%s", ref.Message), ref.Detail)
	}
	var tr *ops.ThawRefused
	if errors.As(err, &tr) {
		return withDetail(errf("payment_required", "%s", tr.Message), map[string]any{"reason": billing.ReasonPlanLimit})
	}
	return nil
}

// RateLimits are the per-user limits from docs/interfaces/api.md.
type RateLimits struct {
	// General is every request that is not a GET.
	General int
	// Reads is GET requests, which a waiting CLI and an open dashboard tab
	// send every second or so; zero means ten times General (I-187).
	Reads  int
	Certs  int
	Config int
}

// ReplyLinkRate caps tries per question on the public reply links.
const ReplyLinkRate = 20

// NotifyTestRate caps POST /me/notify-test per user a minute: each one
// sends a real email and push (DECISIONS I-691).
const NotifyTestRate = 6

// AzureTemplateRate and AzureCallbackRate cap unauthenticated Azure onboarding
// fetches and single-use Cloud Shell callbacks per client IP per minute
// (DECISIONS I-2357).
const (
	AzureTemplateRate = 60
	AzureCallbackRate = 10
)

// DefaultRateLimits are 60/min for writes, 600/min for reads, 10/min POST
// /certs, 5/min PUT /config (api.md "Rate limits", DECISIONS I-187).
var DefaultRateLimits = RateLimits{General: 60, Reads: 600, Certs: 10, Config: 5}

// Server holds the routers.
type Server struct {
	d             Deps
	user          *http.ServeMux
	internal      *http.ServeMux
	routes        []string
	general       *ratelimit.Limiter
	reads         *ratelimit.Limiter
	certs         *ratelimit.Limiter
	cfg           *ratelimit.Limiter
	replies       *ratelimit.Limiter // per question, on the public reply links
	passes        *ratelimit.Limiter // per IP, on GET /v1/public/passes/{code}
	passRedeem    *ratelimit.Limiter // per user, on POST /v1/billing/passes/redeem
	azureTemplate *ratelimit.Limiter // per IP, on GET /v1/public/azure-template/{token}
	azureCallback *ratelimit.Limiter // per IP, on POST /v1/public/azure-setup/{token}
	tests         *ratelimit.Limiter // POST /me/notify-test, per user
	views         *ratelimit.Limiter // POST /projects/{id}/browser/view, per user per hour
	// viewConns bounds the stream route, which is the one route a cookie
	// authenticates: `authed`'s per-user buckets never run there
	// (viewlimit.go).
	viewConns     *viewLimiter
	wsStreamFails *workspaceFailLimiter
	sessions      *sessionTracker
	seats         seatsCache  // GET /public/seats, a minute old at most
	bases         publicBases // GET /public/base, the same
	ready         bool
	waiters       opWaiters     // held op reads (I-236)
	draining      atomic.Bool   // SetReady(false): held op and peer reads answer now
	drainCh       chan struct{} // closed while draining; replaced on SetReady(true) when closed
	peerWaiters   atomic.Int32  // concurrent held GET /internal/hosts waits
	mu            sync.Mutex
}

// New builds the server and registers every route.
func New(d Deps) *Server {
	if d.Gate == nil {
		d.Gate = billing.NewGate(d.Pool, billing.Config{Enforce: d.BillingEnforce}, d.Metrics, d.Log)
	}
	if d.Gateway.Host == "" {
		d.Gateway = Gateway{Host: "ssh.repose.run", Port: 22}
	}
	lim := DefaultRateLimits
	if d.Limits != nil {
		lim = *d.Limits
	}
	if lim.Reads == 0 {
		lim.Reads = 10 * lim.General
	}
	s := &Server{d: d, user: http.NewServeMux(), internal: http.NewServeMux(),
		general: ratelimit.New(lim.General), reads: ratelimit.New(lim.Reads), certs: ratelimit.New(lim.Certs), cfg: ratelimit.New(lim.Config), replies: ratelimit.New(ReplyLinkRate), passes: ratelimit.New(PassLookupRate), passRedeem: ratelimit.New(PassRedeemRate), azureTemplate: ratelimit.New(AzureTemplateRate), azureCallback: ratelimit.New(AzureCallbackRate), tests: ratelimit.New(NotifyTestRate), views: ratelimit.NewPerHour(ViewMintRate),
		viewConns:     newViewLimiter(viewMaxPerSource, viewMaxStreams, nil),
		wsStreamFails: newWorkspaceFailLimiter(workspaceFailMaxPerMin, workspaceFailWindow, workspaceFailMaxEntries, nil),
		sessions:      newSessionTracker(d.Pool),
		drainCh:       make(chan struct{})}
	s.registerUserRoutes()
	s.registerInternalRoutes()
	s.route(s.user, "GET /v1/notify/unsubscribe", s.unsubscribeGet)
	s.route(s.user, "POST /v1/notify/unsubscribe", s.unsubscribePost)
	// Reply links carry their own signed token, like the unsubscribe link.
	s.route(s.user, "GET /v1/questions/reply", s.replyGet)
	s.route(s.user, "POST /v1/questions/reply", s.replyPost)
	// Slack's own calls carry its signature instead of a token (I-1800).
	s.route(s.user, "GET /v1/slack/oauth", s.slackOAuth)
	s.route(s.user, "POST /v1/slack/interactivity", s.slackInteractivity)
	s.route(s.user, "POST /v1/slack/events", s.slackEvents)
	s.user.HandleFunc("GET /healthz", s.healthz)
	s.user.HandleFunc("GET /readyz", s.readyz)
	// /metrics is not on this mux. The user listener sits behind the public
	// proxy, so anything mounted here is on the internet; the metrics
	// listener (MetricsHandler, API_METRICS_LISTEN) is the only place the
	// registry is served (DECISIONS I-136).
	return s
}

// Handler is the user-facing router with middleware.
func (s *Server) Handler() http.Handler { return s.wrap(s.user, "http") }

// InternalHandler is the /internal router; the listener enforces the
// gateway's client certificate.
func (s *Server) InternalHandler() http.Handler { return s.wrap(s.internal, "internal") }

// MetricsHandler serves the internal metrics listener (:9103, published on
// api-grpc as 10.255.255.1:9104): GET /metrics for Prometheus scrapes and
// `api -healthcheck`, and GET /sd/hosts for Prometheus HTTP service
// discovery of fleet hosts (DECISIONS I-136, I-2596).
func (s *Server) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	reg := s.d.Registry
	if reg == nil {
		reg = obsmetrics.New(obs.ComponentAPI).Registry()
	}
	prom := promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	mux.Handle("GET /metrics", prom)
	mux.Handle("HEAD /metrics", prom)
	mux.HandleFunc("GET /sd/hosts", s.sdHosts)
	return mux
}

// Routes lists every registered "METHOD /v1/path" pattern.
func (s *Server) Routes() []string {
	out := append([]string(nil), s.routes...)
	sort.Strings(out)
	return out
}

// SetReady flips /readyz. false is the start of a drain: held op reads
// (I-236) and held edge peer reads (I-2734) answer at once instead of
// holding the shutdown.
func (s *Server) SetReady(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = v
	s.draining.Store(!v)
	if !v {
		if s.drainCh != nil {
			select {
			case <-s.drainCh:
			default:
				close(s.drainCh)
			}
		}
		return
	}
	if s.drainCh == nil {
		s.drainCh = make(chan struct{})
		return
	}
	select {
	case <-s.drainCh:
		s.drainCh = make(chan struct{})
	default:
	}
}

func (s *Server) drainSignal() <-chan struct{} {
	s.mu.Lock()
	ch := s.drainCh
	s.mu.Unlock()
	return ch
}

type handler func(w http.ResponseWriter, r *http.Request) error

func (s *Server) route(mux *http.ServeMux, pattern string, h handler) {
	s.routes = append(s.routes, pattern)
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			s.writeError(w, r, err)
		}
	})
}

// --- errors -----------------------------------------------------------

// Error is the documented envelope.
type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Detail  map[string]any `json:"detail,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func withDetail(e *Error, detail map[string]any) *Error {
	e.Detail = detail
	return e
}

func statusOf(code string) int {
	switch code {
	case "unauthenticated":
		return http.StatusUnauthorized
	case "forbidden":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	case "invalid":
		return http.StatusBadRequest
	case "conflict":
		return http.StatusConflict
	case "payment_required":
		return http.StatusPaymentRequired
	case "capacity", "waitlisted", "billing_disabled":
		return http.StatusServiceUnavailable
	// The browser view's own refusals (DECISIONS I-1216). view_expired is
	// 401 because the ticket is a credential that ran out, and the page
	// answers it by minting another; view_busy and view_budget are 409
	// because nothing the user can resend fixes them now; view_capacity
	// and unavailable are 503, the api's word for "not now".
	case "view_expired", "workspace_expired":
		return http.StatusUnauthorized
	case "view_busy", "view_budget", "nix_config_retired", "menu_stale", "github_not_connected", "machine_not_running", "workspace_busy":
		return http.StatusConflict
	case "view_capacity", "unavailable", "host_busy", "workspace_unavailable", "workspace_dial_failed", "workspace_capacity", "preview_unconfigured":
		return http.StatusServiceUnavailable
	case "rate_limited":
		return http.StatusTooManyRequests
	// Polar failed a checkout (DECISIONS I-1928) or a user's BYO S3 bucket
	// probe failed (DECISIONS I-3048): an upstream failure, not the api's.
	case "payments_down", "storage_probe_failed":
		return http.StatusBadGateway
	}
	return http.StatusInternalServerError
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var e *Error
	var ce *connectors.Error
	if errors.As(err, &ce) {
		// A connectors refusal carries its own status (DECISIONS I-1834).
		writeJSON(w, ce.Status, map[string]any{"error": &Error{Code: ce.Code, Message: ce.Message, Detail: ce.Detail}})
		return
	}
	switch {
	case errors.As(err, &e):
	case errors.Is(err, db.ErrNotFound):
		e = errf("not_found", "not found")
	case errors.Is(err, ops.ErrOpInProgress):
		// The open op's kind is named, and carried as detail.op_kind
		// (I-2040); no detail.reason, so a client still retries it. The
		// message keeps "an operation is in progress", which the
		// dashboard's destroy refusal matches on.
		e = errf("conflict", "an operation is in progress")
		var oe *ops.OpInProgressError
		if errors.As(err, &oe) && oe.Kind != "" {
			e = withDetail(errf("conflict", "an operation is in progress: %s of this project; try again when it ends", ops.OpKindWords(oe.Kind)), map[string]any{"op_kind": oe.Kind})
		}
	case errors.Is(err, secrets.ErrKeyServiceUnavailable):
		e = errf("internal", "key service unavailable")
	case errors.Is(err, billing.ErrDisabled):
		e = errf("billing_disabled", "billing is not configured")
	case errors.Is(err, context.Canceled) && r.Context().Err() != nil:
		// Client disconnected before the response finished; record 499 so
		// client aborts/timeouts do not masquerade as server 500s (I-2587).
		writeJSON(w, 499, map[string]any{"error": errf("cancelled", "request cancelled")})
		return
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		e = errf("internal", "request cancelled")
	default:
		obs.Logger(r.Context(), s.d.Log).Error("request failed", "event", "request_error", "err", err.Error())
		e = errf("internal", "internal error")
	}
	if e.Code == "host_busy" {
		w.Header().Set("Retry-After", strconv.Itoa(hostBusyRetryAfterS))
	}
	writeJSON(w, statusOf(e.Code), map[string]any{"error": e})
}

func decodeOptional(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errf("invalid", "request body too large")
		}
		return errf("invalid", "invalid json")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client went away; nothing to report
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errf("invalid", "request body too large")
		}
		return errf("invalid", "malformed body: %v", err)
	}
	return nil
}

func pathID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, errf("invalid", "%s is not a valid id", name)
	}
	return id, nil
}

// --- middleware -----------------------------------------------------------

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}

// Hijack lets a route take the connection over, which the browser view's
// WebSocket needs (DECISIONS I-1216). Without it the assertion in
// wsframe.Accept fails on this wrapper and the upgrade is refused: an
// embedded ResponseWriter promotes only that interface's own methods. The
// status is recorded as 101 so the request line says what happened.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("the response cannot be hijacked")
	}
	c, brw, err := hj.Hijack()
	if err == nil {
		w.status = http.StatusSwitchingProtocols
	}
	return c, brw, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying ResponseWriter
// (for example, to clear write deadlines on long-lived SSE streams).
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// corsAllowedHeaders and corsAllowedMethods cover every header and verb the
// dashboard and CLI send from a browser (I-79, I-2107): bearer auth, JSON,
// conditional ETag/mtime validation, and Range requests for workspace file
// previews.
const corsAllowedHeaders = "Authorization, Content-Type, If-None-Match, If-Modified-Since, Range"
const corsAllowedMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"

// corsExposedHeaders are the answer headers the dashboard reads: the events
// count (I-662), the request id its error lines quote, and ETag/download/range
// metadata for workspace file previews (I-2107). Without this a cross-origin
// fetch sees none of them.
const corsExposedHeaders = "Repose-Event-Count, X-Request-Id, ETag, Content-Disposition, Accept-Ranges, Content-Range"

func (s *Server) wrap(mux *http.ServeMux, component string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if component == "http" {
			// The dashboard (repose.run) and the api (api.repose.run)
			// are different origins, and almost every route here is
			// authenticated by a bearer token, never a cookie, so a
			// wildcard origin leaks no ambient credential (I-79). The
			// wildcard is also what lets the old repose.herakraft.co
			// dashboard keep calling the api while both names answer
			// (I-1156). /internal is never called from a browser and
			// gets no CORS headers at all.
			//
			// The exception is the dashboard's own origins (its URL and
			// that name's www twin, DashboardOrigins), because the
			// browser view's mint sets the view cookie (I-1216): a browser
			// drops a `Set-Cookie` on a cross-origin fetch unless the
			// request was credentialed, and refuses a credentialed answer
			// that says `*`. The test is the request's `Origin`, not the
			// route, so EVERY route on this mux answers the dashboard's
			// own origin by name with Allow-Credentials, and every other
			// origin still gets the wildcard. That is wider than the mint
			// and deliberately so: one rule is easier to hold true than a
			// per-route one. It grants that origin nothing it did not
			// already have -- the list holds the dashboard's own name and
			// nothing else, the api authenticates with a bearer token and
			// not a cookie, and the view cookie is Path-scoped to
			// /v1/browser/stream.
			origin := r.Header.Get("Origin")
			if origin != "" && len(s.d.ViewOrigins) > 0 && s.viewOriginAllowed(origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Add("Vary", "Origin")
			} else {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			}
			w.Header().Set("Access-Control-Allow-Methods", corsAllowedMethods)
			w.Header().Set("Access-Control-Allow-Headers", corsAllowedHeaders)
			w.Header().Set("Access-Control-Expose-Headers", corsExposedHeaders)
			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Max-Age", "86400")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		start := time.Now()
		rid := r.Header.Get("X-Request-Id")
		if rid == "" || len(rid) > 64 {
			rid = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", rid)
		if s.d.CLILatest != nil {
			if v := s.d.CLILatest(); v != "" {
				w.Header().Set("X-Repose-CLI-Latest", v)
			}
		}
		if s.d.CLIOldest != "" {
			w.Header().Set("X-Repose-CLI-Oldest", s.d.CLIOldest)
		}
		log := s.d.Log.With("request_id", rid)
		// info is filled in by authed further down; the request the mux
		// sees is a copy, so neither its Pattern nor its context reaches
		// back here without it (every route logged as "unmatched" and no
		// request line carried a user_id before this).
		info := &reqInfo{}
		ctx := context.WithValue(obs.WithLogger(r.Context(), log), reqInfoKey, info)
		req := r.WithContext(ctx)
		sw := &statusWriter{ResponseWriter: w, status: 200}
		defer func() {
			var aborted bool
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					aborted = true
				} else {
					log.Error("handler panicked", "event", "request_panic", "route", req.Pattern)
					if !sw.wrote {
						writeJSON(sw, http.StatusInternalServerError, map[string]any{"error": errf("internal", "internal error")})
					}
				}
			}
			route := req.Pattern
			if route == "" {
				route = "unmatched"
			}
			s.d.Metrics.RequestsTotal.WithLabelValues(route, r.Method, strconv.Itoa(sw.status)).Inc()
			s.d.Metrics.RequestDuration.WithLabelValues(route).Observe(time.Since(start).Seconds())
			attrs := []any{"event", "request", "method", r.Method, "route", route, "status", sw.status, "duration_ms", time.Since(start).Milliseconds(), "client", clientKind(r)}
			if info.user != nil {
				attrs = append(attrs, "user_id", info.user.ID.String())
			}
			log.Info("request", attrs...)
			if aborted {
				panic(http.ErrAbortHandler)
			}
		}()
		mux.ServeHTTP(sw, req)
	})
}

type ctxKey int

const (
	userKey ctxKey = iota + 1
	reqInfoKey
	tokenKey
)

// reqInfo carries what the handlers learn about a request back to the
// request log line in wrap.
type reqInfo struct{ user *store.User }

// clientKind names which of our clients sent a request, for the request
// log: the CLI identifies itself, a browser is the dashboard. The
// User-Agent itself is never logged (docs/ops/OBSERVABILITY.md).
func clientKind(r *http.Request) string {
	ua := r.Header.Get("User-Agent")
	switch {
	case strings.HasPrefix(ua, "repose-cli"):
		return "cli"
	case strings.HasPrefix(ua, "Mozilla/"):
		return "dashboard"
	default:
		return "other"
	}
}

func userFrom(ctx context.Context) *store.User {
	u, _ := ctx.Value(userKey).(*store.User)
	return u
}

// authed wraps a user route: bearer token, first-sign-in provisioning,
// suspension, and the general rate limit. queryToken allows
// ?access_token= (the SSE log route only, I-7).
func (s *Server) authed(h handler, queryToken bool) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		token := ""
		if ah := r.Header.Get("Authorization"); strings.HasPrefix(ah, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(ah, "Bearer "))
		}
		if token == "" && queryToken {
			token = r.URL.Query().Get("access_token")
		}
		if token == "" {
			return errf("unauthenticated", "bearer token required")
		}
		var u *store.User
		var apiToken *tokens.Token
		if tokens.IsToken(token) {
			// The api's own bearer (DECISIONS I-1314): the row says who,
			// and the policy says whether this route is its to call.
			var err error
			u, apiToken, err = s.authToken(r, token)
			if err != nil {
				return err
			}
		} else {
			claims, err := s.d.Verifier.Verify(r.Context(), token)
			if err != nil {
				if errors.Is(err, auth.ErrIdentityProviderUnavailable) {
					return errf("unauthenticated", "identity provider unavailable")
				}
				return errf("unauthenticated", "invalid token")
			}
			u, err = s.d.Users.EnsureUser(r.Context(), claims.Sub)
			if err != nil {
				if errors.Is(err, auth.ErrProvisionFailed) {
					return errf("internal", "identity provider unavailable")
				}
				return err
			}
		}
		// A suspended account may only read itself and its billing, and
		// reach the portal to pay (api.md "Usage and billing"); every other
		// route answers the gate's 402 suspended, whose message says how to
		// lift it.
		if u.SuspendedAt != nil && r.Pattern != "GET /v1/me" && r.Pattern != "GET /v1/billing" && r.Pattern != "POST /v1/billing/portal" {
			ref := s.d.Gate.Suspended()
			return withDetail(errf("payment_required", "%s", ref.Message), ref.Detail)
		}
		// Reads have their own, larger bucket: two CLI polls a second
		// through a long build (I-154) used the whole 60/min general budget
		// that writes and the user's dashboard share, and the command
		// ended "rate_limited: too many requests" (I-187).
		bucket := s.general
		if r.Method == http.MethodGet {
			bucket = s.reads
		}
		if ok, retry := bucket.Allow(u.ID.String()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
			return errf("rate_limited", "too many requests")
		}
		if info, ok := r.Context().Value(reqInfoKey).(*reqInfo); ok {
			info.user = u
		}
		ctx := context.WithValue(r.Context(), userKey, u)
		log := obs.Logger(ctx, s.d.Log).With("user_id", u.ID.String())
		if apiToken != nil {
			ctx = context.WithValue(ctx, tokenKey, apiToken)
			log = log.With("token_id", apiToken.ID.String())
		}
		ctx = obs.WithLogger(ctx, log)
		return h(w, r.WithContext(ctx))
	}
}

func (s *Server) limited(l *ratelimit.Limiter, h handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		u := userFrom(r.Context())
		if ok, retry := l.Allow(u.ID.String()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
			return errf("rate_limited", "too many requests")
		}
		return h(w, r)
	}
}

// SweepLimiters drops idle rate-limit buckets.
func (s *Server) SweepLimiters() {
	s.general.Sweep(10 * time.Minute)
	s.reads.Sweep(10 * time.Minute)
	s.certs.Sweep(10 * time.Minute)
	s.cfg.Sweep(10 * time.Minute)
	s.replies.Sweep(10 * time.Minute)
	s.passes.Sweep(10 * time.Minute)
	s.passRedeem.Sweep(10 * time.Minute)
	s.azureTemplate.Sweep(10 * time.Minute)
	s.azureCallback.Sweep(10 * time.Minute)
	s.tests.Sweep(10 * time.Minute)
	s.views.Sweep(2 * time.Hour) // the bucket refills over an hour
	s.viewConns.sweep()
	s.wsStreamFails.sweep()
}

// --- health -------------------------------------------------------------

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.d.Pool.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "db unreachable"})
		return
	}
	if s.d.Migrations != nil {
		pending, err := s.d.Migrations(ctx)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "migration state unknown"})
			return
		}
		if pending > 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "migrations pending", "pending": pending})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ready := s.ready
	s.mu.Unlock()
	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "starting"})
		return
	}
	s.healthz(w, r)
}

// --- gateway sessions -------------------------------------------------------

type sessionTracker struct {
	pool *db.Pool
}

func newSessionTracker(pool *db.Pool) *sessionTracker { return &sessionTracker{pool: pool} }

// update records one relay's open or close. A row is one relay
// (project, certificate serial, the gateway's session id), so two
// connections under one certificate are two sessions and closing one
// leaves the other (DECISIONS I-176). A gateway older than I-176 sends no
// session id; its reports share the id "" and count one per certificate,
// as before.
func (t *sessionTracker) update(ctx context.Context, project uuid.UUID, serial int64, sessionID string, opened bool) error {
	if opened {
		_, err := t.pool.Exec(ctx, "insert into gateway_sessions (project_id, cert_serial, session_id) values ($1, $2, $3) on conflict (project_id, cert_serial, session_id) do update set opened_at = now()", project, serial, sessionID)
		return err
	}
	_, err := t.pool.Exec(ctx, "delete from gateway_sessions where project_id = $1 and cert_serial = $2 and session_id = $3", project, serial, sessionID)
	return err
}

// Count returns the open gateway sessions of a project reported in the
// last day (a gateway that died never sends its closes).
func (t *sessionTracker) Count(ctx context.Context, project uuid.UUID) int {
	var n int
	if err := t.pool.QueryRow(ctx, "select count(*) from gateway_sessions where project_id = $1 and opened_at > now() - interval '1 day'", project).Scan(&n); err != nil {
		return 0
	}
	return n
}
