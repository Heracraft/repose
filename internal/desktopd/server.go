package desktopd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Config configures a desktopd Server instance.
type Config struct {
	Mode           string   // "auto" | "cloud" | "local" | "demo"
	SocketPath     string   // Unix socket path; "" disables Unix socket
	ListenAddr     string   // Loopback TCP address, default "127.0.0.1:0"
	WorkspaceURL   string   // Upstream repose-workspace URL for local mode
	LocalDir       string   // Repo root for embedded local mode
	APIURL         string   // Control-plane API URL override
	ArchivePath    string   // Optional override for local thread archive bbolt path (default DefaultArchivePath())
	AllowedOrigins []string // Optional extra loopback dev renderer origins allowed alongside repose-app://desktop
	Version        string
	Token          string // Optional override for tests; empty generates 32-byte random hex
	Logger         *slog.Logger
}

type backend interface {
	Mode() string
	Health(ctx context.Context) HealthResponse
	Login(ctx context.Context, req LoginRequest) (int, LoginResponse, error)
	Logout(ctx context.Context) error
	Fleet(ctx context.Context) (FleetResponse, error)
	CreateMachine(ctx context.Context, req CreateMachineRequest) (MachineActionResponse, error)
	MachineAction(ctx context.Context, id, action string, req MachineActionRequest) (MachineActionResponse, error)
	Tunnels(ctx context.Context, machineFilter string) (TunnelsResponse, error)
	SetAutoForward(ctx context.Context, id string, enabled bool) (AutoForwardResponse, error)
	AddReverse(ctx context.Context, id string, req AddReverseRequest) (AddReverseResponse, error)
	DeleteReverse(ctx context.Context, id string, port int) (DeleteReverseResponse, error)
	BridgeStatus(ctx context.Context, id string) (BridgeStatus, error)
	BridgeStart(ctx context.Context, id string, req BridgeStartRequest) (BridgeStatus, error)
	BridgeStop(ctx context.Context, id string) (BridgeStatus, error)
	BrowserStart(ctx context.Context, id string) (BrowserStatus, error)
	BrowserStop(ctx context.Context, id string) (BrowserStatus, error)
	BrowserRFB(w http.ResponseWriter, r *http.Request, id string)
	OpenEditor(ctx context.Context, id string, req OpenEditorRequest) (OpenEditorResponse, error)
	Asks(ctx context.Context, machineFilter, stateFilter string) (AsksResponse, error)
	ReplyAsk(ctx context.Context, askID string, req AskReplyRequest) (AskReplyResponse, error)
	GetWorkspaceState(w http.ResponseWriter, r *http.Request)
	PutWorkspaceState(w http.ResponseWriter, r *http.Request)
	ListWorkspaceThreads(w http.ResponseWriter, r *http.Request)
	PutWorkspaceThreads(w http.ResponseWriter, r *http.Request, id string)
	SearchThreads(w http.ResponseWriter, r *http.Request)
	ThreadDigests(w http.ResponseWriter, r *http.Request)
	FindThreads(w http.ResponseWriter, r *http.Request)
	GetArchivedThread(w http.ResponseWriter, r *http.Request, id, tid string)
	GetArchiveIndex(w http.ResponseWriter, r *http.Request, id string)
	ProxyWorkspace(w http.ResponseWriter, r *http.Request, id, rest string)
	RelayControl(w http.ResponseWriter, r *http.Request, rt controlRoute, rest string)
	Close()
}

type httpError struct {
	Status  int
	Code    string
	Message string
	Detail  map[string]any
	cause   error
}

func newHTTPError(status int, code, msg string, detail map[string]any) *httpError {
	return &httpError{Status: status, Code: code, Message: msg, Detail: detail}
}

func (e *httpError) Error() string { return e.Message }

func (e *httpError) Unwrap() error { return e.cause }

func writeHTTPError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var he *httpError
	if errors.As(err, &he) {
		writeError(w, he.Status, he.Code, he.Message, he.Detail)
		return
	}
	writeError(w, http.StatusInternalServerError, "internal", err.Error(), nil)
}

// Server is the authenticated local HTTP + SSE + WebSocket daemon.
type Server struct {
	cfg     Config
	token   string
	version string
	log     *slog.Logger
	hub     *EventHub
	backend backend
	mux     *http.ServeMux
	handler http.Handler

	mu             sync.Mutex
	tcpLn          net.Listener
	unixLn         net.Listener
	httpServer     *http.Server
	ipcConns       map[net.Conn]struct{}
	closed         bool
	inflightWrites sync.WaitGroup
}

// NewServer initializes a desktopd Server with the requested backend mode.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Version == "" {
		cfg.Version = "0.1.0-dev"
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	if err := ValidateLoopbackAddr(cfg.ListenAddr); err != nil {
		return nil, err
	}
	token := cfg.Token
	if token == "" {
		var err error
		token, err = generateSessionToken()
		if err != nil {
			return nil, err
		}
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	mode := resolveMode(cfg)
	hub := NewEventHub()

	var b backend
	var err error
	switch mode {
	case "demo":
		b = newDemoBackend(cfg.Version, hub)
	case "local":
		b, err = newLocalBackend(cfg.Version, cfg.WorkspaceURL, cfg.LocalDir, cfg.ArchivePath, log, hub)
	case "cloud":
		b, err = newCloudBackend(cfg.Version, cfg.APIURL, cfg.ArchivePath, log, hub)
	default:
		hub.Close()
		return nil, fmt.Errorf("unsupported mode %q: expected auto, cloud, local, or demo", cfg.Mode)
	}
	if err != nil {
		hub.Close()
		return nil, err
	}

	s := &Server{
		cfg:      cfg,
		token:    token,
		version:  cfg.Version,
		log:      log,
		hub:      hub,
		backend:  b,
		ipcConns: make(map[net.Conn]struct{}),
	}

	mux := http.NewServeMux()
	s.registerRoutes(mux)
	s.mux = mux
	s.handler = authMiddleware(token, cfg.AllowedOrigins, mux)
	return s, nil
}

func (s *Server) registerIPCConn(c net.Conn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = c.Close()
		return
	}
	s.ipcConns[c] = struct{}{}
	s.mu.Unlock()
}

func (s *Server) unregisterIPCConn(c net.Conn) {
	s.mu.Lock()
	delete(s.ipcConns, c)
	s.mu.Unlock()
}

func resolveMode(cfg Config) string {
	m := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if m == "" || m == "auto" {
		if strings.TrimSpace(cfg.WorkspaceURL) != "" || strings.TrimSpace(cfg.LocalDir) != "" {
			return "local"
		}
		return "cloud"
	}
	return m
}

// Token returns the session bearer token.
func (s *Server) Token() string { return s.token }

// Mode returns the resolved operating mode ("cloud", "local", or "demo").
func (s *Server) Mode() string { return s.backend.Mode() }

// Handler returns the authenticated HTTP handler (useful for httptest).
func (s *Server) Handler() http.Handler { return s.handler }

// Start binds the loopback TCP listener and optional mode-0600 Unix domain
// socket, starts serving, and returns EndpointInfo for --print-endpoint.
func (s *Server) Start() (EndpointInfo, error) {
	if err := ValidateLoopbackAddr(s.cfg.ListenAddr); err != nil {
		return EndpointInfo{}, err
	}
	tcpLn, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return EndpointInfo{}, fmt.Errorf("listen tcp %s: %w", s.cfg.ListenAddr, err)
	}

	var unixLn net.Listener
	if s.cfg.SocketPath != "" {
		unixLn, err = ListenUnixSocket(s.cfg.SocketPath)
		if err != nil {
			_ = tcpLn.Close()
			return EndpointInfo{}, err
		}
	}

	httpSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	s.mu.Lock()
	s.tcpLn = tcpLn
	s.unixLn = unixLn
	s.httpServer = httpSrv
	s.mu.Unlock()

	go func() {
		if err := httpSrv.Serve(tcpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("tcp listener stopped", "event", "listener_stopped", "listener", "tcp", "err", err.Error())
		}
	}()
	if unixLn != nil {
		go func() {
			if err := httpSrv.Serve(unixLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("unix listener stopped", "event", "listener_stopped", "listener", "unix", "err", err.Error())
			}
		}()
	}

	return EndpointInfo{
		Addr:    tcpLn.Addr().String(),
		Socket:  s.cfg.SocketPath,
		Token:   s.token,
		PID:     os.Getpid(),
		Version: s.version,
		Mode:    s.backend.Mode(),
	}, nil
}

// Shutdown gracefully stops listeners, SSE streams, and all backend resources
// (ControlMasters, tunnels, Chrome bridges, RFB sessions).
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	httpSrv := s.httpServer
	sockPath := s.cfg.SocketPath
	ipcConns := make([]net.Conn, 0, len(s.ipcConns))
	for c := range s.ipcConns {
		ipcConns = append(ipcConns, c)
	}
	s.ipcConns = make(map[net.Conn]struct{})
	s.mu.Unlock()

	// Allow in-flight workspace-state writes (e.g. renderer pagehide flush) up to
	// 1.5s to finish cleanly before closing IPC sockets and stopping listeners.
	drainDone := make(chan struct{})
	go func() {
		s.inflightWrites.Wait()
		close(drainDone)
	}()
	drainTimer := time.NewTimer(1500 * time.Millisecond)
	select {
	case <-drainDone:
		drainTimer.Stop()
	case <-drainTimer.C:
	case <-ctx.Done():
		drainTimer.Stop()
	}

	for _, c := range ipcConns {
		_ = c.Close()
	}
	s.hub.Close()
	var err error
	if httpSrv != nil {
		err = httpSrv.Shutdown(ctx)
	}
	s.backend.Close()
	if sockPath != "" {
		_ = os.Remove(sockPath)
	}
	return err
}

// WriteEndpointLine writes the single compact JSON discovery line to w.
func WriteEndpointLine(w io.Writer, info EndpointInfo) error {
	b, err := json.Marshal(info)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}

// ---------- Route Registration ----------

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Health, persistent IPC upgrade & SSE
	mux.HandleFunc("GET /desktop/v1/health", s.handleHealth)
	mux.HandleFunc("GET /desktop/v1/ipc", s.handleIPCUpgrade)
	mux.Handle("GET /desktop/v1/events", s.hub)

	// Auth
	mux.HandleFunc("POST /desktop/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /desktop/v1/auth/logout", s.handleLogout)

	// Fleet & Machine Lifecycle
	mux.HandleFunc("GET /desktop/v1/fleet", s.handleFleet)
	mux.HandleFunc("POST /desktop/v1/machines", s.handleCreateMachine)
	mux.HandleFunc("POST /desktop/v1/machines/{id}/start", s.handleMachineAction("start"))
	mux.HandleFunc("POST /desktop/v1/machines/{id}/stop", s.handleMachineAction("stop"))
	mux.HandleFunc("POST /desktop/v1/machines/{id}/wake", s.handleMachineAction("wake"))
	mux.HandleFunc("POST /desktop/v1/machines/{id}/freeze", s.handleMachineAction("freeze"))
	mux.HandleFunc("POST /desktop/v1/machines/{id}/pause", s.handleMachineAction("pause"))
	mux.HandleFunc("POST /desktop/v1/machines/{id}/restart", s.handleMachineAction("restart"))
	mux.HandleFunc("POST /desktop/v1/machines/{id}/size", s.handleMachineAction("size"))

	// Port Tunnels
	mux.HandleFunc("GET /desktop/v1/tunnels", s.handleTunnels)
	mux.HandleFunc("POST /desktop/v1/machines/{id}/tunnels/auto", s.handleAutoForward)
	mux.HandleFunc("POST /desktop/v1/machines/{id}/tunnels/reverse", s.handleAddReverse)
	mux.HandleFunc("DELETE /desktop/v1/machines/{id}/tunnels/reverse/{port}", s.handleDeleteReverse)

	// Laptop Chrome Bridge
	mux.HandleFunc("GET /desktop/v1/machines/{id}/bridge", s.handleBridgeStatus)
	mux.HandleFunc("POST /desktop/v1/machines/{id}/bridge/start", s.handleBridgeStart)
	mux.HandleFunc("POST /desktop/v1/machines/{id}/bridge/stop", s.handleBridgeStop)

	// Machine Browser / Native RFB Viewer
	mux.HandleFunc("POST /desktop/v1/machines/{id}/browser/start", s.handleBrowserStart)
	mux.HandleFunc("POST /desktop/v1/machines/{id}/browser/stop", s.handleBrowserStop)
	mux.HandleFunc("GET /desktop/v1/machines/{id}/browser/rfb", s.handleBrowserRFB)

	// Open Local Editor
	mux.HandleFunc("POST /desktop/v1/machines/{id}/open-editor", s.handleOpenEditor)

	// Pending Asks
	mux.HandleFunc("GET /desktop/v1/asks", s.handleAsks)
	mux.HandleFunc("POST /desktop/v1/asks/{id}/reply", s.handleReplyAsk)

	// Account-wide Workspace UI State Sync (DECISIONS I-2349)
	mux.HandleFunc("GET /desktop/v1/workspace-state", s.handleGetWorkspaceState)
	mux.HandleFunc("PUT /desktop/v1/workspace-state", s.handlePutWorkspaceState)

	// Workspace thread index for resting machines (DECISIONS I-2609)
	mux.HandleFunc("GET /desktop/v1/workspace-threads", s.handleListWorkspaceThreads)
	mux.HandleFunc("PUT /desktop/v1/machines/{id}/workspace-threads", s.handlePutWorkspaceThreads)
	// Local full-text thread search and archive (DECISIONS I-2766)
	mux.HandleFunc("GET /desktop/v1/search/threads", s.handleSearchThreads)
	mux.HandleFunc("GET /desktop/v1/search/digests", s.backend.ThreadDigests)
	mux.HandleFunc("POST /desktop/v1/search/find", s.backend.FindThreads)
	mux.HandleFunc("GET /desktop/v1/archive/machines/{id}/threads/{tid}", s.handleGetArchivedThread)
	mux.HandleFunc("GET /desktop/v1/archive/machines/{id}/index", s.handleGetArchiveIndex)
	// The control plane's routes the New machine dialog uses (DECISIONS I-2624)
	mux.HandleFunc("/desktop/v1/control/{rest...}", s.handleControlRelay)

	// Workspace API, SSE & PTY Proxy
	mux.HandleFunc("/desktop/v1/machines/{id}/workspace/{rest...}", s.handleWorkspaceProxy)
	mux.HandleFunc("/desktop/v1/machines/{id}/workspace", s.handleWorkspaceProxy)

	// Fallback 404 in standard error envelope
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("Route %s %s not found.", r.Method, r.URL.Path), nil)
	})
}

// ---------- Handlers ----------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.backend.Health(r.Context()))
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req LoginRequest
	if err := decodeJSONBody(r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	status, resp, err := s.backend.Login(r.Context(), req)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, status, resp)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.Logout(r.Context()); err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	fleet, err := s.backend.Fleet(r.Context())
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, fleet)
}

func (s *Server) handleCreateMachine(w http.ResponseWriter, r *http.Request) {
	var req CreateMachineRequest
	if err := decodeJSONBody(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	resp, err := s.backend.CreateMachine(r.Context(), req)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleMachineAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req MachineActionRequest
		if err := decodeJSONBody(r, &req, true); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
			return
		}
		resp, err := s.backend.MachineAction(r.Context(), r.PathValue("id"), action, req)
		if err != nil {
			writeHTTPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) handleTunnels(w http.ResponseWriter, r *http.Request) {
	resp, err := s.backend.Tunnels(r.Context(), r.URL.Query().Get("machine"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAutoForward(w http.ResponseWriter, r *http.Request) {
	var req AutoForwardRequest
	if err := decodeJSONBody(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	resp, err := s.backend.SetAutoForward(r.Context(), r.PathValue("id"), req.Enabled)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAddReverse(w http.ResponseWriter, r *http.Request) {
	var req AddReverseRequest
	if err := decodeJSONBody(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	resp, err := s.backend.AddReverse(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleDeleteReverse(w http.ResponseWriter, r *http.Request) {
	port, err := parsePortParam(r.PathValue("port"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	resp, err := s.backend.DeleteReverse(r.Context(), r.PathValue("id"), port)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBridgeStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := s.backend.BridgeStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBridgeStart(w http.ResponseWriter, r *http.Request) {
	var req BridgeStartRequest
	if err := decodeJSONBody(r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	resp, err := s.backend.BridgeStart(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBridgeStop(w http.ResponseWriter, r *http.Request) {
	resp, err := s.backend.BridgeStop(r.Context(), r.PathValue("id"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBrowserStart(w http.ResponseWriter, r *http.Request) {
	resp, err := s.backend.BrowserStart(r.Context(), r.PathValue("id"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBrowserStop(w http.ResponseWriter, r *http.Request) {
	resp, err := s.backend.BrowserStop(r.Context(), r.PathValue("id"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBrowserRFB(w http.ResponseWriter, r *http.Request) {
	s.backend.BrowserRFB(w, r, r.PathValue("id"))
}

func (s *Server) handleOpenEditor(w http.ResponseWriter, r *http.Request) {
	var req OpenEditorRequest
	if err := decodeJSONBody(r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	resp, err := s.backend.OpenEditor(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAsks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	resp, err := s.backend.Asks(r.Context(), q.Get("machine"), q.Get("state"))
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleReplyAsk(w http.ResponseWriter, r *http.Request) {
	var req AskReplyRequest
	if err := decodeJSONBody(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return
	}
	resp, err := s.backend.ReplyAsk(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetWorkspaceState(w http.ResponseWriter, r *http.Request) {
	s.backend.GetWorkspaceState(w, r)
}

func (s *Server) handlePutWorkspaceState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "shutting_down", "Desktop daemon is shutting down.", nil)
		return
	}
	s.inflightWrites.Add(1)
	s.mu.Unlock()
	defer s.inflightWrites.Done()
	s.backend.PutWorkspaceState(w, r)
}

func (s *Server) handleListWorkspaceThreads(w http.ResponseWriter, r *http.Request) {
	s.backend.ListWorkspaceThreads(w, r)
}

func (s *Server) handlePutWorkspaceThreads(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "shutting_down", "Desktop daemon is shutting down.", nil)
		return
	}
	s.inflightWrites.Add(1)
	s.mu.Unlock()
	defer s.inflightWrites.Done()
	s.backend.PutWorkspaceThreads(w, r, r.PathValue("id"))
}

func (s *Server) handleSearchThreads(w http.ResponseWriter, r *http.Request) {
	s.backend.SearchThreads(w, r)
}

func (s *Server) handleGetArchivedThread(w http.ResponseWriter, r *http.Request) {
	s.backend.GetArchivedThread(w, r, r.PathValue("id"), r.PathValue("tid"))
}

func (s *Server) handleGetArchiveIndex(w http.ResponseWriter, r *http.Request) {
	s.backend.GetArchiveIndex(w, r, r.PathValue("id"))
}

func (s *Server) handleWorkspaceProxy(w http.ResponseWriter, r *http.Request) {
	s.backend.ProxyWorkspace(w, r, r.PathValue("id"), r.PathValue("rest"))
}

// ---------- Workspace Path Rewriting (Section 11) ----------

// rewriteWorkspacePath applies docs/interfaces/desktop-daemon.md §11 rewrite
// rules and returns kind ("sse" | "pty" | "browser" | "http"), targetPath, and
// targetQuery (with ?token= stripped so the daemon token never leaks upstream).
func rewriteWorkspacePath(slug, rest, rawQuery string) (kind, targetPath, targetQuery string) {
	rest = strings.TrimPrefix(rest, "/")
	q, _ := url.ParseQuery(rawQuery)
	q.Del("token")

	switch {
	case rest == "api/v1/events/stream":
		return "sse", "/api/v1/events/stream", q.Encode()
	case strings.HasPrefix(rest, "api/v1/"):
		return "http", "/" + rest, q.Encode()
	case rest == "ws/v1/pty":
		if q.Get("machine") == "" {
			q.Set("machine", slug)
		}
		return "pty", "/ws/v1/pty", q.Encode()
	case rest == "ws/v1/browser":
		if q.Get("machine") == "" {
			q.Set("machine", slug)
		}
		return "browser", "/ws/v1/browser", q.Encode()
	default:
		if rest == "" {
			return "http", "/api/v1/health", q.Encode()
		}
		return "http", "/api/v1/machines/" + url.PathEscape(slug) + "/" + rest, q.Encode()
	}
}
