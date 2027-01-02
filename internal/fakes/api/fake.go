package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	cn "github.com/heracraft/repose/internal/connectors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/ca/testca"
)

// Options configures New. The zero value is a usable fake.
type Options struct {
	// Listen is the address to serve on; empty is 127.0.0.1 on a random
	// port. A preview for someone on another machine sets one that
	// machine reaches.
	Listen string
	// Users maps bearer tokens to users. Nil accepts any non-empty token
	// as the canned user (CannedUser); non-nil rejects every other token.
	Users map[string]User
	// Billing starts the fake with billing on and the account active on
	// Solo (BillingActive) instead of off (BillingOff, 503
	// billing_disabled and an exempt account). SetBilling changes it later.
	Billing bool
	// RateLimit enforces the api's per-user limits with 429: 60 writes and
	// 600 GETs per minute per token (I-187).
	RateLimit bool
	// Now replaces the clock; nil means time.Now in UTC.
	Now func() time.Time
	// CA, when set, backs /certs, /internal/ca and /internal/gateway-certs
	// with real certificates from the test CA (docs/interfaces/
	// ssh-gateway.md "Test CA"), so the gateway relay can be tested end
	// to end. Nil keeps the canned placeholder strings.
	CA *testca.CA
	// CreateDelay makes POST /projects answer state "creating" (and read
	// back as "building" while the op runs, as the engine does) with an
	// op_id whose op finishes (and the guest runs) only after the delay,
	// the way the real engine does; a start meanwhile is a conflict. Zero
	// keeps the instant create.
	CreateDelay time.Duration
	// CreateHold holds POST /projects for the duration before it makes
	// anything; a client that gives up meanwhile creates nothing.
	// CreateReplyDelay makes the project at once and holds only the
	// answer. Both stand in for a create request cut short by Ctrl-C
	// (DECISIONS I-575); other requests are served meanwhile.
	CreateHold       time.Duration
	CreateReplyDelay time.Duration
	// GatewayHost and GatewayPort are the gateway POST /certs names, as
	// a staging api names its own; empty and zero are 127.0.0.1 at
	// FakeGatewayPort, a port nothing listens on.
	GatewayHost string
	GatewayPort int
	// CLILatest, when set, is sent as every answer's X-Repose-CLI-Latest
	// header, the newest CLI release (DECISIONS I-626).
	CLILatest string
	// CLIOldest, when set, is sent as every answer's X-Repose-CLI-Oldest
	// header, the oldest CLI release the api answers as documented
	// (DECISIONS I-1088).
	CLIOldest string
	// StartDelay makes POST /projects/:id/start on a stopped project leave
	// the project "starting" and its op "running" (phase start_guest) for
	// the delay, then running and done. Zero keeps the instant start.
	StartDelay time.Duration
	// DestroyDelay makes DELETE /projects/:id leave the project
	// "destroying" and its op "running" for the delay, then destroyed and
	// done, the way the real destroy op does. Zero keeps the instant
	// destroy.
	DestroyDelay time.Duration
	// StopDelay makes POST /projects/:id/stop on a running project leave
	// it "stopping" and its op "running" for the delay, then stopped and
	// done, as the real stop op does while it snapshots and shuts down.
	// Zero keeps the instant stop.
	StopDelay time.Duration
	// StopPickup, with StopDelay, keeps the project "running" for this
	// long after the stop is accepted: the real api reads "stopping" only
	// once its engine has picked the op up.
	StopPickup time.Duration
	// ConfigDelay makes a PUT /projects/:id/config op stay "running" for
	// the delay (phase build on a Nix project, apply_config on an erofs
	// one), with its log streaming one line at a time meanwhile, then end
	// done or error. Zero keeps the op done at its first read.
	ConfigDelay time.Duration
	// NoLongPoll makes GET /projects/:id/ops/:op_id ignore ?wait and
	// answer without version, phase or project_state, as the api before
	// I-236 did.
	NoLongPoll bool
	// NoProjectOpID makes GET /projects/:id leave out op_id, as the api
	// before I-722 did.
	NoProjectOpID bool
	// ViewOrigins, when set, are the only origins answered by name with
	// Allow-Credentials, every other origin gets `*`, as the real api does
	// with httpapi.DashboardOrigins(DASHBOARD_URL) (I-1812). Nil keeps
	// the old answer: any Origin echoed, for a harness that serves the
	// dashboard from wherever it likes.
	ViewOrigins []string
}

// OpWaitMax caps ?wait on the op read, as the api does (I-236).
const OpWaitMax = 20 * time.Second

// LongPollHeader marks an op read whose ?wait was honoured (I-236).
const LongPollHeader = "Repose-Long-Poll"

// CannedUser is the user every token maps to when Options.Users is nil.
var CannedUser = User{
	ID:          "00000000-0000-7000-8000-000000000001",
	Handle:      "heracraft",
	Email:       "dev@example.com",
	GitHubLogin: "heracraft",
}

// FakeGatewayPort is the gateway port POST /certs names by default, on
// 127.0.0.1: port 1 binds only as root, so on loopback it refuses at once,
// and a CLI pointed at the fake never dials the production gateway
// (council 2026-11-22, CLI C3).
const FakeGatewayPort = 1

const (
	hostCAPub   = "ssh-ed25519 AAAA...fakeca"
	userCAPub   = "ssh-ed25519 AAAA...fakeuserca"
	baseVersion = "2026.09.15"
	hostID      = "host-01"
	// FakeHostName is the name GET /projects/:id/route reports for hostID.
	FakeHostName  = "fake-host-01"
	logPattern    = "GET /v1/projects/{id}/ops/{op_id}/log"
	streamPattern = "GET /v1/browser/stream"
	opPattern     = "GET /v1/projects/{id}/ops/{op_id}"
	rateWindow    = time.Minute
	rateBurst     = 60
)

// Fake is the running fake api.
type Fake struct {
	Server *httptest.Server

	// createWaits makes create leave the project creating, unrun: a
	// create waiting for its host (I-1700).
	createWaits bool

	// startOutcome is how the next start of a project ends, when set:
	// the op fails with an error, or ends done with a warning the way a
	// start whose new system did not boot does (DECISIONS I-590).
	startOutcome map[string]startOutcome
	// stopOutcome is how the next stop of a project ends, when set.
	stopOutcome map[string]stopOutcome
	// refuseCreate is the sentence the next create's host refuses it
	// with, "" for none (RefuseNextCreate, DECISIONS I-1648).
	refuseCreate string
	// console is each project's console lines from failed boots, what
	// GET /logs?kind=console serves (I-592).
	console map[string][]string
	// wsThreads is each project's seeded Workspace thread list
	// (SetWorkspaceThreads, I-2615); a project with none answers 503.
	wsThreads map[string][]WorkspaceThread

	opts   Options
	mux    *http.ServeMux
	routes []string

	mu     sync.Mutex
	seq    int64
	reqSeq int64
	ipSeq  int
	serial uint64
	tokens map[string]string // token -> user id
	// apiTokens is the api's own bearers by secret (I-1314).
	apiTokens map[string]*fakeToken
	// calls counts the requests that reached each route pattern, for a
	// test that cares how many round trips a command costs (Calls).
	calls    map[string]int
	users    map[string]*userRec
	projects map[string]*project
	ops      map[string]*op
	passes   map[string]*FakePass
	// conns is the connectors' state (DECISIONS I-1834), connectors.go.
	conns *connectorState
	// webhookTombstones are the hex sha256 of tokens rotated or removed
	// (DECISIONS I-1110); the edge answers 410 for them.
	webhookTombstones []string
	// The browser view's fake desktop (DECISIONS I-1216), off unless a
	// test turns it on: see desktop.go.
	desktopOn     bool
	desktopCopy   string
	desktopPastes []string
	certs         map[uint64]*cert
	revoked       []revocation
	failOnce      []failRule
	failAlways    map[string]string
	hits          map[string][]time.Time
	hosts         []Host // nil means the one canned host
	// ownedHosts are the hosts users own, of GET /hosts (DECISIONS
	// I-1366); hostInstall and hostLimit are what SetHostInstall and
	// SetHostLimit put there.
	ownedHosts     []*ownedHostRec
	hostInstall    string
	hostInstallSet bool
	hostLimit      *int
	// hostAddressesFull is SetHostAddressesFull: every host address in
	// the deployment is held (ENG-215).
	hostAddressesFull bool
	// hostStorageTestErr makes POST /v1/hosts/storage/test fail with this message (I-3048).
	hostStorageTestErr string
	// defaultRuntime is settings.default_guest_runtime (I-1462); "" is nix.
	defaultRuntime string
	// noRuntimeHost is a guest runtime no host runs (SetNoRuntimeHost):
	// a create of it is refused as the api's placement refuses it.
	noRuntimeHost string
	gatewayCerts  int // POST /internal/gateway-certs calls, for cache tests
	// noFreeze disables freezing on fleet hosts in fake api (tests fallback to stop).
	noFreeze bool
	// freezeRefuse makes POST /projects/:id/freeze and swap freezes refuse with why_not.
	freezeRefuse string
	// wakeHostBusy makes POST /projects/:id/wake and /internal/wake answer 503 host_busy.
	wakeHostBusy bool
	// wakeFails makes POST /internal/wake answer an error, so a gateway
	// test can see what a failed wake does to a dial (DECISIONS I-818).
	wakeFails bool
	// wakeDelay is how long POST /internal/wake takes, as a Mac's
	// restore from a rest save does (I-1696).
	wakeDelay time.Duration
	// wakeWaits makes POST /internal/wake answer 409 with this sentence,
	// as the api does for a machine resting as a save its locked Mac
	// cannot read (I-1712).
	wakeWaits string
	// wakes counts POST /internal/wake, for the gateway's dedupe tests;
	// userWakes counts POST /projects/:id/wake (I-1682).
	userWakes int
	// agentStarts counts agent windows opened and agentFails is the
	// failure every agent op ends with, "" for none (I-1702).
	agentStarts int
	agentFails  string
	wakes       int
	sessions    []SessionReport
	questions   []*Question // newest last (DECISIONS I-245)
	holds       []string    // question ids the dashboard held (I-1242)
	// says are the `repose say` messages the fake took, and sayAgents /
	// sayState / sayReplaced what it answers with (DECISIONS I-1144).
	says         []Say
	sayAgents    []string
	sayAgentsSet bool
	sayState     string
	sayReplaced  bool
	sayDialog    string          // SetSayDialog: "trust", "mcp" or ""
	sayNoInbox   map[string]bool // SetSayNoInbox: windowless agent ids with no inbox
	// sayReply is the agent's answer SetSayReply makes up for a
	// preview, and sayReplyAfter how long the agent takes to give it.
	sayReply      string
	sayReplyAfter time.Duration
	secretAnswers map[string][]byte // question id -> the value its secret answer stored (I-929)
	// bill is the billing mode, plan, seats and waitlist (billing.go); the
	// one account the fake has is the one they describe.
	bill billingState
	// herdrMinBase is the first base with herdr; empty refuses herdr
	// (SetHerdrMinBase, I-502).
	herdrMinBase string
	// headlessMinBase is the first base whose guestd runs a headless
	// trigger; empty refuses headless (SetHeadlessMinBase, I-1941).
	headlessMinBase string
	// onGet runs after each GET /v1/projects/{id} of a project is
	// answered (OnGet).
	onGet map[string]func(*Project) bool
}

type failRule struct {
	key  string
	code string
}

// New starts the fake. Close it when done.
func New(opts Options) *Fake {
	f := &Fake{
		opts:       opts,
		mux:        http.NewServeMux(),
		tokens:     map[string]string{},
		apiTokens:  map[string]*fakeToken{},
		users:      map[string]*userRec{},
		projects:   map[string]*project{},
		ops:        map[string]*op{},
		certs:      map[uint64]*cert{},
		failAlways: map[string]string{},
		hits:       map[string][]time.Time{},
	}
	f.addUser(CannedUser)
	for tok, u := range opts.Users {
		f.addUser(u)
		f.tokens[tok] = u.ID
	}
	f.initBilling()
	if opts.Billing {
		f.setMode(BillingActive)
	}
	f.register()
	if opts.Listen == "" {
		f.Server = httptest.NewServer(f)
		return f
	}
	ln, err := net.Listen("tcp", opts.Listen)
	if err != nil {
		panic("fake api: listen: " + err.Error()) // test fixture
	}
	f.Server = httptest.NewUnstartedServer(f)
	_ = f.Server.Listener.Close()
	f.Server.Listener = ln
	f.Server.Start()
	return f
}

// URL is the server's base URL without the /v1 prefix.
func (f *Fake) URL() string { return f.Server.URL }

// Close stops the server.
func (f *Fake) Close() { f.Server.Close() }

// Routes lists the registered "METHOD /v1/path" patterns.
func (f *Fake) Routes() []string {
	out := make([]string, len(f.routes))
	copy(out, f.routes)
	return out
}

func (f *Fake) addUser(u User) {
	if _, ok := f.users[u.ID]; ok {
		return
	}
	f.users[u.ID] = &userRec{User: u, TZ: "UTC", CreatedAt: f.now(), GhMode: ghModeLogin}
}

func (f *Fake) now() time.Time {
	if f.opts.Now != nil {
		return f.opts.Now().UTC()
	}
	return time.Now().UTC().Truncate(time.Second)
}

// AddEventAs records an event with an agent and its tmux window, for the
// admin switch's mixed seeding of a project's events (I-662). AddEvent
// is the same with neither.
func (f *Fake) AddEventAs(projectID string, ts time.Time, kind, agent, window, summary string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.projects[projectID]; ok {
		p.events = append(p.events, &Event{ID: f.nextID(), TS: ts, Kind: kind, Agent: agent, Window: window, Summary: summary})
	}
}

// AddAgentEvent records an event from an agent with no terminal, with its
// agent_id and its agent's name as the window, as guestd relays it (I-1784).
func (f *Fake) AddAgentEvent(projectID string, ts time.Time, kind, agent, agentID, summary string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.projects[projectID]; ok {
		p.events = append(p.events, &Event{ID: f.nextID(), TS: ts, Kind: kind, Agent: agent, Window: agent, AgentID: agentID, Summary: summary, Source: "host"})
	}
}

// DeliveredLast sets `delivered` on the project's newest event, which is
// how a test reaches the hold's outcomes (I-1280).
func (f *Fake) DeliveredLast(projectID string, delivered map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[projectID]
	if !ok || len(p.events) == 0 || len(delivered) == 0 {
		return
	}
	p.events[len(p.events)-1].Delivered = delivered
}

// LinkLast gives the project's newest event the link a `--link URL
// --label TEXT` attaches (DECISIONS I-931), and the question it announces
// when questionID is set.
func (f *Fake) LinkLast(projectID, questionID, url, label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[projectID]
	if !ok || len(p.events) == 0 || url == "" {
		return
	}
	l := map[string]string{"url": url}
	if label != "" {
		l["label"] = label
	}
	p.events[len(p.events)-1].Link = l
	for _, q := range f.questions {
		if q.ID == questionID {
			q.Link = l
		}
	}
}

// BackdateCreation moves a project's creation to ts when it is newer: its
// created_at, a started_at equal to it, and the events written at create
// (project.created and the guest_state_changed beside it), so events
// seeded into the past still come after the project's first one, as on a
// real project.
func (f *Fake) BackdateCreation(projectID string, ts time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[projectID]
	if !ok || !p.CreatedAt.After(ts) {
		return
	}
	at := p.CreatedAt
	ts = ts.UTC()
	for _, ev := range p.events {
		if ev.TS.Equal(at) && (ev.Kind == "project.created" || ev.Kind == "guest_state_changed") {
			ev.TS = ts
		}
	}
	if p.StartedAt != nil && p.StartedAt.Equal(at) {
		p.StartedAt = &ts
	}
	p.CreatedAt = ts
}

// SetSessions sets the SSH sessions and tmux clients a running project's
// signals report.
func (f *Fake) SetSessions(projectID string, ssh, tmux int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.projects[projectID]; ok {
		if p.Signals == nil {
			p.Signals = &Signals{GuestdOK: true}
		}
		p.Signals.SSHSessions, p.Signals.TmuxClients = ssh, tmux
	}
}

// nextID returns the next deterministic UUIDv7-looking id. Callers hold mu.
// nextUUID is nextID, named for the connectors' ids.
func (f *Fake) nextUUID() string { return f.nextID() }

func (f *Fake) nextID() string {
	f.seq++
	return fmt.Sprintf("01900000-0000-7000-8000-%012d", f.seq)
}

// The error switch.

// FailNext makes the next request matching method and path (an exact
// request path such as /v1/projects/<id>, or a pattern such as
// /projects/:id or /v1/projects/{id}) answer the given error code once.
func (f *Fake) FailNext(method, path, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failOnce = append(f.failOnce, failRule{key: normalizeKey(method, path), code: code})
}

// Fail makes every request matching pattern ("METHOD path", the path in
// any of the forms FailNext accepts) answer the given error code until
// Unfail.
func (f *Fake) Fail(pattern, code string) {
	method, path, _ := strings.Cut(strings.TrimSpace(pattern), " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failAlways[normalizeKey(method, path)] = code
}

// Unfail removes a Fail rule.
func (f *Fake) Unfail(pattern string) {
	method, path, _ := strings.Cut(strings.TrimSpace(pattern), " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.failAlways, normalizeKey(method, path))
}

// normalizeKey turns any accepted method/path spelling into the
// "METHOD /v1/path" form the mux reports, with :x params as {x}.
func normalizeKey(method, path string) string {
	path = strings.TrimSpace(path)
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	path = strings.Join(parts, "/")
	if path != "/v1" && !strings.HasPrefix(path, "/v1/") {
		path = "/v1" + path
	}
	return strings.ToUpper(strings.TrimSpace(method)) + " " + path
}

// forced returns the error code a switch has queued for this request, or
// "". Callers hold mu.
func (f *Fake) forced(r *http.Request, pattern string) string {
	keys := []string{normalizeKey(r.Method, r.URL.Path)}
	if pattern != "" {
		keys = append(keys, pattern)
	}
	for i, rule := range f.failOnce {
		for _, k := range keys {
			if rule.key == k {
				f.failOnce = append(f.failOnce[:i], f.failOnce[i+1:]...)
				return rule.code
			}
		}
	}
	for _, k := range keys {
		if code, ok := f.failAlways[k]; ok {
			return code
		}
	}
	return ""
}

// Error envelope.

type apiError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Detail  map[string]any `json:"detail,omitempty"`
}

type errEnvelope struct {
	Error apiError `json:"error"`
}

var statusOf = map[string]int{
	"unauthenticated":  http.StatusUnauthorized,
	"forbidden":        http.StatusForbidden,
	"not_found":        http.StatusNotFound,
	"invalid":          http.StatusBadRequest,
	"conflict":         http.StatusConflict,
	"payment_required": http.StatusPaymentRequired,
	"capacity":         http.StatusServiceUnavailable,
	"waitlisted":       http.StatusServiceUnavailable,
	"rate_limited":     http.StatusTooManyRequests,
	"internal":         http.StatusInternalServerError,
	"billing_disabled": http.StatusServiceUnavailable,
	// The api's 503 for a thing it has none of now: a view relay, a
	// wake, a host address (ENG-215). Missing here, the fake answered
	// 500 where the api answers 503.
	"unavailable":           http.StatusServiceUnavailable,
	"host_busy":             http.StatusServiceUnavailable,
	// A Nix file sent to an erofs machine (I-1462).
	"nix_config_retired": http.StatusConflict,
	// A config PUT from a client that read an older revision (I-1528).
	"menu_stale": http.StatusConflict,
	// Polar failed a checkout (I-1928).
	"payments_down": http.StatusBadGateway,
	// Hosted Workspace and Option A1 previews (I-2083, I-2087).
	"workspace_expired":     http.StatusUnauthorized,
	"machine_not_running":   http.StatusConflict,
	"workspace_busy":        http.StatusConflict,
	"workspace_unavailable": http.StatusServiceUnavailable,
	"workspace_capacity":    http.StatusServiceUnavailable,
	"preview_unconfigured":  http.StatusServiceUnavailable,
}

func errf(code, format string, args ...any) *apiError {
	return &apiError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) *apiError { return errf("invalid", format, args...) }
func notFound(what string) *apiError               { return errf("not_found", "%s not found", what) }

func (e *apiError) withDetail(detail map[string]any) *apiError {
	e.Detail = detail
	return e
}

func writeError(w http.ResponseWriter, e *apiError) {
	status, ok := statusOf[e.Code]
	if !ok {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, errEnvelope{Error: *e})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(`{"error":{"code":"internal","message":"encoding response"}}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(b); err != nil {
		return // the client went away; there is nobody left to tell
	}
}

// decodeBody decodes a JSON body into v, rejecting unknown fields. An
// empty body is accepted only when optional is set.
func decodeBody(r *http.Request, v any, optional bool) *apiError {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) && optional {
			return nil
		}
		return invalid("body: %v", err)
	}
	return nil
}

// Request pipeline.

type handler func(w http.ResponseWriter, r *http.Request) *apiError

type ctxKey int

const ctxUser ctxKey = 1

// ctxToken is the API token a request authenticated with (I-1314).
const ctxToken ctxKey = 2

func tokenFrom(r *http.Request) *fakeToken {
	t, _ := r.Context().Value(ctxToken).(*fakeToken)
	return t
}

func userFrom(r *http.Request) *userRec {
	u, _ := r.Context().Value(ctxUser).(*userRec) // internal routes carry no user; handlers that need one are never internal
	return u
}

// Calls is how many requests have reached a route, named as it is
// registered ("GET /v1/hosts").
func (f *Fake) Calls(pattern string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[pattern]
}

func (f *Fake) handle(pattern string, h handler) {
	f.routes = append(f.routes, pattern)
	f.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if e := h(w, r); e != nil {
			writeError(w, e)
		}
	})
}

// ServeHTTP stamps X-Request-Id, applies the error switch, authenticates
// user routes, rate-limits when asked, and then dispatches. Handlers other
// than the SSE log run under mu so they never lock themselves.
//
// CORS headers on every response, and OPTIONS answered without touching the
// mux (which has no registered OPTIONS handlers): the dashboard fetches
// this fake cross-origin in the Playwright suite exactly like it fetches
// the real api cross-origin in production (I-79).
//
// A request that carries an Origin gets that origin back by name with
// Allow-Credentials, as the real api does for the dashboard's own origin
// (I-1216): the browser view's mint answers with a `Set-Cookie`, which a
// browser drops from an uncredentialed cross-origin fetch and refuses
// from a credentialed answer that says `*`. The real api echoes only the
// origins on its view list; with Options.ViewOrigins this fixture does the
// same, and without it echoes any origin.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" && (f.opts.ViewOrigins == nil || slices.Contains(f.opts.ViewOrigins, origin)) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Add("Vary", "Origin")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	w.Header().Set("Access-Control-Expose-Headers", "Repose-Event-Count, X-Request-Id")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	isCreate := r.Method == http.MethodPost && r.URL.Path == "/v1/projects"
	if isCreate && f.opts.CreateHold > 0 {
		select {
		case <-time.After(f.opts.CreateHold):
		case <-r.Context().Done():
			return
		}
	}
	f.mu.Lock()
	f.reqSeq++
	w.Header().Set("X-Request-Id", fmt.Sprintf("req-%06d", f.reqSeq))
	if f.opts.CLILatest != "" {
		w.Header().Set("X-Repose-CLI-Latest", f.opts.CLILatest)
	}
	if f.opts.CLIOldest != "" {
		w.Header().Set("X-Repose-CLI-Oldest", f.opts.CLIOldest)
	}
	_, pattern := f.mux.Handler(r)
	if pattern == "" {
		f.mu.Unlock()
		writeError(w, notFound("route"))
		return
	}
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[pattern]++
	if code := f.forced(r, pattern); code != "" {
		f.mu.Unlock()
		writeError(w, errf(code, "forced by the test's error switch"))
		return
	}
	// The unsubscribe and reply links carry their own signed token, and
	// Slack's calls its signature (I-1800); the
	// public seats count (I-290) has none.
	// The view's stream route and workspace stream routes are authenticated by
	// their cookie tickets and not by a bearer token (I-1216, I-2083).
	if !strings.HasPrefix(r.URL.Path, "/v1/internal/") && !strings.HasPrefix(r.URL.Path, "/v1/public/") && r.URL.Path != "/v1/notify/unsubscribe" && r.URL.Path != "/v1/questions/reply" && r.URL.Path != "/v1/browser/stream" && r.URL.Path != "/v1/workspace/stream/events" && r.URL.Path != "/v1/workspace/stream/pty" && !strings.HasPrefix(r.URL.Path, "/v1/slack/") {
		u, tok, ok := f.authenticate(r, pattern)
		if bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); strings.HasPrefix(bearer, "rpt_") {
			// The api's own bearer (I-1314): the row says who, the policy
			// says whether.
			tu, tt, e := f.tokenAuth(r, pattern, bearer)
			if e != nil {
				f.mu.Unlock()
				writeError(w, e)
				return
			}
			u, tok, ok = tu, bearer, true
			r = r.WithContext(context.WithValue(r.Context(), ctxToken, tt))
		}
		if !ok {
			f.mu.Unlock()
			writeError(w, errf("unauthenticated", "missing or unknown bearer token"))
			return
		}
		if retry := f.rateLimited(tok, r.Method == http.MethodGet); retry > 0 {
			f.mu.Unlock()
			w.Header().Set("Retry-After", fmt.Sprint(retry))
			writeError(w, errf("rate_limited", "too many requests"))
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, u))
	}
	if pattern == logPattern || pattern == streamPattern || (pattern == opPattern && r.URL.Query().Get("wait") != "") {
		// The log streams, the view's stream stays open for as long as
		// someone watches, and a long-poll of an op waits: all three take
		// mu themselves, for their reads only.
		f.mu.Unlock()
		f.mux.ServeHTTP(w, r)
		return
	}
	if isCreate && f.opts.CreateReplyDelay > 0 {
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, r)
		f.mu.Unlock()
		select {
		case <-time.After(f.opts.CreateReplyDelay):
		case <-r.Context().Done():
			return
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return
	}
	defer f.mu.Unlock()
	f.mux.ServeHTTP(w, r)
}

func (f *Fake) authenticate(r *http.Request, pattern string) (*userRec, string, bool) {
	tok := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	if tok == "" && pattern == logPattern {
		tok = r.URL.Query().Get("access_token")
	}
	if tok == "" {
		return nil, "", false
	}
	id, ok := f.tokens[tok]
	if !ok {
		if f.opts.Users != nil {
			return nil, "", false
		}
		id = CannedUser.ID
		f.tokens[tok] = id
	}
	u, ok := f.users[id]
	if !ok {
		return nil, "", false
	}
	return u, tok, true
}

// rateLimited records a hit and returns the Retry-After seconds when the
// token is over budget, else 0.
func (f *Fake) rateLimited(tok string, read bool) int {
	if !f.opts.RateLimit {
		return 0
	}
	key, burst := tok, rateBurst
	if read {
		key, burst = tok+" reads", 10*rateBurst
	}
	now := f.now()
	kept := f.hits[key][:0]
	for _, t := range f.hits[key] {
		if now.Sub(t) < rateWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) >= burst {
		f.hits[key] = kept
		wait := rateWindow - now.Sub(kept[0])
		return int(math.Max(1, math.Ceil(wait.Seconds())))
	}
	f.hits[key] = append(kept, now)
	return 0
}

// register wires every route of docs/interfaces/api.md.
func (f *Fake) register() {
	// Users.
	f.handle("GET /v1/me", f.getMe)
	f.handle("PATCH /v1/me", f.patchMe)
	f.handle("DELETE /v1/me", f.deleteMe)
	f.handle("POST /v1/me/notify-test", f.notifyTest)
	f.handle("POST /v1/me/slack/install", f.slackInstall)
	f.handle("POST /v1/me/push-subscriptions", f.addPushSubscription)
	f.handle("DELETE /v1/me/push-subscriptions/{id}", f.deletePushSubscription)
	f.handle("GET /v1/me/slack/channels", f.slackChannels)
	// Slack's own routes, as the real api answers them with no Slack app
	// configured (this fake has none): the OAuth return goes back to the
	// settings with slack=unavailable, and Slack's calls are a bare 503.
	f.handle("GET /v1/slack/oauth", f.slackOAuth)
	f.handle("POST /v1/slack/interactivity", f.slackUnconfigured)
	f.handle("POST /v1/slack/events", f.slackUnconfigured)
	f.handle("GET /v1/me/config", f.getPersonal)
	f.handle("PUT /v1/me/config", f.putPersonal)
	f.handle("GET /v1/me/config/revisions", f.listPersonal)
	f.handle("GET /v1/notify/unsubscribe", f.notifyUnsubscribe)
	f.handle("POST /v1/notify/unsubscribe", f.notifyUnsubscribe)
	// Projects.
	// The hosts a user owns (DECISIONS I-1366).
	f.handle("GET /v1/hosts", f.listHosts)
	f.handle("POST /v1/hosts", f.createHost)
	f.handle("GET /v1/hosts/storage", f.getHostStorage)
	f.handle("PUT /v1/hosts/storage", f.putHostStorage)
	f.handle("POST /v1/hosts/storage/test", f.testHostStorage)
	f.handle("DELETE /v1/hosts/storage", f.deleteHostStorage)
	f.handle("DELETE /v1/hosts/{id}", f.deleteHost)
	f.handle("POST /v1/hosts/{id}/restart", f.restartHost)
	f.handle("PUT /v1/hosts/{id}/update-hold", f.setUpdateHold)
	f.handle("PUT /v1/hosts/{id}/freeze", f.setHostFreeze)
	f.handle("PUT /v1/hosts/{id}/voice", f.setHostVoice)
	f.handle("GET /v1/voice/status", f.voiceStatus)
	f.handle("POST /v1/voice/warm", f.voiceWarm)
	f.handle("POST /v1/voice/transcribe", f.voiceTranscribe)
	f.handle("DELETE /v1/hosts/{id}/update-hold", f.clearUpdateHold)
	f.handle("GET /v1/public/hostd-channel", f.hostdChannel)
	f.handle("GET /v1/public/base", f.publicBase)
	f.handle("GET /v1/hosts/{id}/ops/{op_id}", f.getHostOp)
	f.handle("GET /v1/projects", f.listProjects)
	f.handle("POST /v1/projects", f.createProject)
	f.handle("GET /v1/projects/destroyed", f.listDestroyed)
	f.handle("POST /v1/projects/restore", f.restoreByName)
	f.handle("GET /v1/projects/{id}", f.getProject)
	f.handle("PATCH /v1/projects/{id}", f.patchProject)
	f.handle("DELETE /v1/projects/{id}", f.destroyProject)
	f.handle("POST /v1/projects/{id}/start", f.startProject)
	f.handle("POST /v1/projects/{id}/wake", f.wakeProject)
	f.handle("POST /v1/projects/{id}/freeze", f.freezeProject)
	f.handle("POST /v1/projects/{id}/agents", f.startAgent)
	f.handle("POST /v1/projects/{id}/stop", f.stopProject)
	f.handle(opPattern, f.getOp)
	f.handle(logPattern, f.opLog)
	f.handle("POST /v1/projects/{id}/resize", f.resizeProject)
	f.handle("GET /v1/projects/{id}/route", f.projectRoute)
	f.handle("GET /v1/projects/{id}/relay", f.getRelay)
	f.handle("PUT /v1/projects/{id}/relay", f.putRelay)
	f.handle("GET /v1/projects/{id}/samples", f.projectSamples)
	// Config.
	f.handle("GET /v1/projects/{id}/config", f.getConfig)
	f.handle("PUT /v1/projects/{id}/config", f.putConfig)
	f.handle("GET /v1/projects/{id}/config/revisions", f.listRevisions)
	f.handle("POST /v1/projects/{id}/config/revisions/{rev}/apply", f.applyRevision)
	f.handle("GET /v1/catalog", f.getCatalog)
	// Certificates.
	f.handle("POST /v1/certs", f.issueCert)
	f.handle("POST /v1/certs/revoke", f.revokeCerts)
	// Secrets.
	f.handle("GET /v1/projects/{id}/secrets", f.listSecrets)
	f.handle("PUT /v1/projects/{id}/secrets/{name}", f.putSecret)
	f.handle("DELETE /v1/projects/{id}/secrets/{name}", f.deleteSecret)
	// Webhook routes (DECISIONS I-1110)
	// Triggers (DECISIONS I-1248..I-1262).
	f.registerConnectors()
	f.registerWorkspaceState()
	f.registerWorkspaceThreads()
	f.handle("GET /v1/projects/{id}/triggers", f.listTriggers)
	f.handle("POST /v1/projects/{id}/triggers", f.putTrigger)
	f.handle("GET /v1/projects/{id}/triggers/{name}", f.getTrigger)
	f.handle("DELETE /v1/projects/{id}/triggers/{name}", f.deleteTrigger)
	f.handle("POST /v1/projects/{id}/triggers/{name}/fire", f.fireTrigger)
	f.handle("GET /v1/trigger-runs", f.listAllTriggerRuns)
	f.handle("GET /v1/projects/{id}/trigger-runs", f.listTriggerRuns)
	f.handle("GET /v1/projects/{id}/trigger-runs/{run_id}", f.getTriggerRun)
	f.handle("GET /v1/projects/{id}/webhooks", f.listWebhooks)
	f.handle("POST /v1/projects/{id}/webhooks", f.putWebhook)
	f.handle("GET /v1/projects/{id}/webhooks/{name}", f.getWebhook)
	f.handle("DELETE /v1/projects/{id}/webhooks/{name}", f.deleteWebhook)
	f.handle("POST /v1/projects/{id}/webhooks/{name}/rotate", f.rotateWebhook)
	// The dashboard's browser view (DECISIONS I-1216). The stream route
	// carries no project id: the ticket names the project.
	f.handle("POST /v1/projects/{id}/browser/view", f.mintBrowserView)
	f.handle("GET /v1/browser/stream", f.browserStream)
	// Hosted Workspace and Option A1 app previews (DECISIONS I-2083, I-2087).
	f.handle("POST /v1/projects/{id}/workspace/stream-ticket", f.mintWorkspaceStreamTicket)
	f.handle("GET /v1/projects/{id}/workspace/{path...}", f.proxyWorkspace)
	f.handle("POST /v1/projects/{id}/workspace/{path...}", f.proxyWorkspace)
	f.handle("PUT /v1/projects/{id}/workspace/{path...}", f.proxyWorkspace)
	f.handle("PATCH /v1/projects/{id}/workspace/{path...}", f.proxyWorkspace)
	f.handle("DELETE /v1/projects/{id}/workspace/{path...}", f.proxyWorkspace)
	f.handle("GET /v1/workspace/stream/events", f.workspaceStreamEvents)
	f.handle("GET /v1/workspace/stream/pty", f.workspaceStreamPTY)
	f.handle("POST /v1/projects/{id}/preview/mint", f.mintPreview)
	f.handle("GET /v1/internal/webhook-routes", f.internalWebhookRoutes)
	f.handle("POST /v1/internal/webhook-start", f.internalWebhookStart)
	f.handle("POST /v1/internal/webhook-deliveries", f.internalWebhookDeliveries)
	f.handle("GET /v1/me/secrets", f.listAccountSecrets)
	f.handle("PUT /v1/me/secrets/{name}", f.putAccountSecret)
	f.handle("DELETE /v1/me/secrets/{name}", f.deleteAccountSecret)
	f.handle("GET /v1/me/tokens", f.listTokens)
	f.handle("POST /v1/me/tokens", f.createToken)
	f.handle("DELETE /v1/me/tokens/{name}", f.deleteToken)
	// Snapshots.
	f.handle("GET /v1/snapshots", f.listAllSnapshots)
	f.handle("GET /v1/projects/{id}/snapshots", f.listSnapshots)
	f.handle("POST /v1/projects/{id}/snapshots", f.createSnapshot)
	f.handle("POST /v1/projects/{id}/snapshots/{sid}/restore", f.restoreSnapshot)
	f.handle("POST /v1/projects/{id}/fork", f.forkRemoved)
	// Events and logs.
	f.handle("GET /v1/projects/{id}/events", f.listEvents)
	f.handle("GET /v1/projects/{id}/logs", f.projectLogs)
	// Questions (DECISIONS I-245).
	f.handle("GET /v1/questions", f.listQuestions)
	f.handle("GET /v1/projects/{id}/questions", f.listProjectQuestions)
	f.handle("POST /v1/projects/{id}/questions/{qid}/answer", f.answerQuestion)
	f.handle("POST /v1/projects/{id}/questions/{qid}/cancel", f.cancelQuestion)
	f.handle("POST /v1/projects/{id}/questions/{qid}/hold", f.holdQuestion)
	// A message for the project's agent (DECISIONS I-1144).
	f.handle("POST /v1/projects/{id}/say", f.sayToAgent)
	f.handle("GET /v1/projects/{id}/says", f.listSays)
	f.handle("GET /v1/questions/reply", f.replyQuestion)
	f.handle("POST /v1/questions/reply", f.replyQuestion)
	// Usage and billing.
	f.handle("GET /v1/usage", f.getUsage)
	f.handle("GET /v1/billing", f.getBilling)
	f.handle("POST /v1/billing/checkout", f.billingCheckout)
	f.handle("POST /v1/billing/waitlist", f.billingWaitlist)
	f.handle("POST /v1/billing/plan", f.billingPlan)
	f.handle("POST /v1/billing/cancel", f.billingCancel)
	f.handle("POST /v1/billing/resume", f.billingResume)
	f.handle("POST /v1/billing/portal", f.billingPortal)
	f.handle("GET /v1/billing/invoices", f.billingInvoices)
	f.handle("POST /v1/billing/webhook", f.billingWebhook)
	f.handle("GET /v1/public/seats", f.publicSeats)
	f.handle("GET /v1/public/passes/{code}", f.publicPass)
	f.handle("POST /v1/billing/passes/redeem", f.billingRedeemPass)
	f.handle("POST /v1/billing/cloud-trial", f.billingActivateCloudTrial)
	// Internal (gateway).
	f.handle("GET /v1/internal/route", f.internalRoute)
	f.handle("POST /v1/internal/wake", f.internalWake)
	f.handle("GET /v1/internal/revoked", f.internalRevoked)
	f.handle("GET /v1/internal/ca", f.internalCA)
	f.handle("POST /v1/internal/sessions", f.internalSessions)
	f.handle("GET /v1/internal/hosts", f.internalHosts)
	f.handle("POST /v1/internal/gateway-certs", f.internalGatewayCerts)
	f.handle("POST /v1/internal/events", f.internalEvents)
}

type stopOutcome struct {
	failMsg, snapshotFailMsg string
}

// SetStopFailure makes the next stop op of the project end in error with
// message, leaving the project in error with the reason the api writes
// (DECISIONS I-710).
func (f *Fake) SetStopFailure(projectID, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopOutcome == nil {
		f.stopOutcome = map[string]stopOutcome{}
	}
	f.stopOutcome[projectID] = stopOutcome{failMsg: message}
}

// RefuseNextCreate makes the host refuse the next create for room, as
// hostd does when its memory, its vCPUs or its pool are taken by the time
// the command lands (DECISIONS I-1648): the create answers 201 with its
// op, the op ends in error with message, and the project is gone at once,
// its read a 404 with detail.reason create_refused.
func (f *Fake) RefuseNextCreate(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuseCreate = message
}

// SetStopSnapshotFailure makes the next stop of the project take no
// snapshot and leave it stopped with last_error "snapshot_failed:
// message", as a stop whose upload failed does (I-158).
func (f *Fake) SetStopSnapshotFailure(projectID, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopOutcome == nil {
		f.stopOutcome = map[string]stopOutcome{}
	}
	f.stopOutcome[projectID] = stopOutcome{snapshotFailMsg: message}
}

// endStop stops p for op o, applying a stop outcome set for it. Under
// f.mu.
func (f *Fake) endStop(p *project, o *op, snapshot bool) {
	// Grants end at a stop, as the api ends them (I-1852).
	f.endGrants(func(g *FakeGrant) bool { return g.ProjectID == p.ID }, cn.EndStopped)
	out, ok := f.stopOutcome[p.ID]
	delete(f.stopOutcome, p.ID)
	switch {
	case ok && out.failMsg != "":
		o.State, o.Error = "error", out.failMsg
		p.State = "error"
		le := "stop_failed: stopping " + p.Slug + " failed: " + out.failMsg + ". `repose stop " + p.Slug + "` tries again"
		p.LastError = &le
		return
	case ok && out.snapshotFailMsg != "":
		f.stop(p, false)
		le := "snapshot_failed: " + out.snapshotFailMsg
		p.LastError = &le
	default:
		// The api's stop op carries the snapshot it recorded, as a
		// snapshot op does.
		if s := f.stop(p, snapshot); s != nil {
			o.Result = map[string]any{"snapshot_id": s.ID}
		}
	}
	o.State = "done"
}

// busyStopping is the api's 409 for an op sent while a stop op is open on
// the project: Engine.Enqueue's ErrOpInProgress.
func busyStopping(p *project) *apiError {
	if p.State != "stopping" {
		return nil
	}
	return errf("conflict", "an operation is in progress: a stop of this project; try again when it ends").withDetail(map[string]any{"op_kind": "stop"})
}

type startOutcome struct {
	failCode, failMsg string
	warnCode, warnMsg string
}

// SetStartFailure makes the next start op of the project end in error
// with code and message, leaving the project in error.
func (f *Fake) SetStartFailure(projectID, code, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startOutcome == nil {
		f.startOutcome = map[string]startOutcome{}
	}
	f.startOutcome[projectID] = startOutcome{failCode: code, failMsg: message}
}

// SetStartWarning makes the next start op of the project end done with
// result.warning {code, message} and last_error "code: message", the
// project running (DECISIONS I-590).
func (f *Fake) SetStartWarning(projectID, code, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startOutcome == nil {
		f.startOutcome = map[string]startOutcome{}
	}
	f.startOutcome[projectID] = startOutcome{warnCode: code, warnMsg: message}
}

// endStart applies a start outcome set for p to its op. Under f.mu.
func (f *Fake) endStart(p *project, o *op) {
	out, ok := f.startOutcome[p.ID]
	if !ok {
		return
	}
	delete(f.startOutcome, p.ID)
	switch {
	case out.failCode != "":
		o.State = "error"
		o.Error = out.failMsg
		p.State = "error"
		le := out.failCode + ": " + out.failMsg
		p.LastError = &le
	case out.warnCode != "":
		o.Result = map[string]any{"warning": map[string]any{"code": out.warnCode, "message": out.warnMsg}}
		le := out.warnCode + ": " + out.warnMsg
		p.LastError = &le
	}
}

// SetConsole sets the console lines GET /projects/:id/logs?kind=console
// serves for the project: what hostd kept of its boots that failed.
func (f *Fake) SetConsole(projectID string, lines ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.console == nil {
		f.console = map[string][]string{}
	}
	f.console[projectID] = lines
}
