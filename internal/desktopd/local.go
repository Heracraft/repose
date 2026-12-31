package desktopd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/cli"
	"github.com/heracraft/repose/internal/workspace"
)

type localBackend struct {
	version      string
	hub          *EventHub
	workspaceURL string
	localDir     string

	wsServer   *workspace.Server
	wsHandler  http.Handler
	upstream   *url.URL
	httpClient *http.Client
	transport  *http.Transport
	archive    *threadArchive

	ctx    context.Context
	cancel context.CancelFunc

	mu            sync.RWMutex
	slug          string
	machineID     string
	browserActive bool
	browserViews  atomic.Int64
}

func newLocalBackend(version, workspaceURL, localDir, archivePath string, log *slog.Logger, hub *EventHub) (*localBackend, error) {
	ctx, cancel := context.WithCancel(context.Background())
	archive, archErr := openThreadArchive(archivePath, archiveConfig{}, log)
	if archErr != nil && log != nil {
		log.Warn("local thread archive disabled", "event", "archive_open_failed", "err", archErr)
	}
	lb := &localBackend{
		version:      version,
		hub:          hub,
		workspaceURL: strings.TrimSpace(workspaceURL),
		localDir:     strings.TrimSpace(localDir),
		machineID:    newID(),
		archive:      archive,
		ctx:          ctx,
		cancel:       cancel,
	}

	if lb.workspaceURL != "" {
		u, err := url.Parse(lb.workspaceURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "unix") {
			cancel()
			return nil, fmt.Errorf("invalid --workspace-url %q: must be http://, https://, or unix://", lb.workspaceURL)
		}
		lb.upstream = u
		tr := &http.Transport{
			MaxIdleConns:          16,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 65 * time.Second,
		}
		if u.Scheme == "unix" {
			sockPath := u.Path
			tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			}
		}
		lb.transport = tr
		lb.httpClient = &http.Client{Transport: tr, Timeout: 15 * time.Second}
		slug, _, _ := workspace.DetectLocalMachine("")
		lb.slug = slug
	} else {
		repoRoot := workspace.DetectLocalRepo(lb.localDir)
		srv := workspace.NewServer(workspace.Config{
			RepoRoot:    repoRoot,
			ScriptsPath: workspace.DefaultWorkspaceScriptsPath(),
			Mode:        "local",
			Version:     version,
		})
		// End the login panes a previous run of this embedded server left. Its
		// tmux socket name is derived from its mode, home and project root
		// (workspace.ResolveAgentLoginTmuxSocket), the same at every start.
		srv.ReconcileAgentLogins()
		srv.StartWatchers(ctx)
		lb.wsServer = srv
		lb.wsHandler = srv.Handler()
		slug, _, _ := workspace.DetectLocalMachine("")
		lb.slug = slug
	}

	return lb, nil
}

func (l *localBackend) Mode() string { return "local" }

func (l *localBackend) Close() {
	l.cancel()
	if l.archive != nil {
		l.archive.Close()
	}
	if l.wsServer != nil {
		l.wsServer.Close()
	}
	if l.transport != nil {
		l.transport.CloseIdleConnections()
	}
}

func (l *localBackend) localMachine(ctx context.Context) DesktopMachine {
	slug, name, size := workspace.DetectLocalMachine("")
	repoRoot := workspace.DetectLocalRepo(l.localDir)
	memMB, diskGB := sizeDefaults(size)
	if memMB == 0 {
		memMB, diskGB = 8192, 50
	}
	now := nowRFC3339()

	// Enrich from upstream health if configured.
	if l.upstream != nil {
		var h struct {
			LocalMachine string `json:"local_machine"`
		}
		if err := l.getUpstreamJSON(ctx, "/api/v1/health", &h); err == nil && h.LocalMachine != "" {
			slug = h.LocalMachine
			name = h.LocalMachine
		}
	}

	l.mu.Lock()
	l.slug = slug
	id := l.machineID
	browserActive := l.browserActive
	l.mu.Unlock()

	return DesktopMachine{
		ID:                 id,
		Slug:               slug,
		Name:               name,
		State:              "running",
		Size:               size,
		Placement:          "own",
		IsLocal:            true,
		MemoryMB:           memMB,
		MemoryUsedMB:       memMB / 4,
		DiskGB:             diskGB,
		DiskUsedGB:         float64(diskGB) * 0.25,
		KeepAwake:          true,
		DefaultRepo:        repoRoot,
		GuestRuntime:       "local",
		BaseVersion:        l.version,
		BrowserActive:      browserActive,
		AutoForwardEnabled: false,
		WorkspaceTransport: "local",
		BrowserTransport:   "local",
		CreatedAt:          now,
		StartedAt:          &now,
	}
}

func (l *localBackend) matchLocal(id string) (string, error) {
	l.mu.RLock()
	slug, mid := l.slug, l.machineID
	l.mu.RUnlock()
	if id == "" || strings.EqualFold(id, slug) || id == mid || strings.EqualFold(id, "local") {
		return slug, nil
	}
	return "", newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Machine %q not found in local mode.", id), map[string]any{"machine": id})
}

func (l *localBackend) Health(ctx context.Context) HealthResponse {
	m := l.localMachine(ctx)
	return HealthResponse{
		OK:             true,
		Version:        l.version,
		Mode:           "local",
		Authenticated:  true,
		AuthSource:     "local",
		APIURL:         l.workspaceURL,
		ActiveMachines: 1,
		TotalMachines:  1,
		ActiveTunnels:  0,
		PendingAsks:    0,
		ActiveBridges:  0,
		User: &DesktopUser{
			ID:     m.ID,
			Handle: "local",
			Plan:   "local",
		},
	}
}

func (l *localBackend) Login(ctx context.Context, _ LoginRequest) (int, LoginResponse, error) {
	h := l.Health(ctx)
	return http.StatusOK, LoginResponse{Status: "authenticated", User: h.User}, nil
}

func (l *localBackend) Logout(_ context.Context) error { return nil }

func (l *localBackend) Fleet(ctx context.Context) (FleetResponse, error) {
	m := l.localMachine(ctx)
	return FleetResponse{
		Machines:    []DesktopMachine{m},
		ActiveCount: 1,
	}, nil
}

func (l *localBackend) CreateMachine(_ context.Context, _ CreateMachineRequest) (MachineActionResponse, error) {
	return MachineActionResponse{}, newHTTPError(http.StatusConflict, "conflict", "Creating cloud machines is not available in local mode.", nil)
}

func (l *localBackend) MachineAction(ctx context.Context, id, action string, _ MachineActionRequest) (MachineActionResponse, error) {
	if _, err := l.matchLocal(id); err != nil {
		return MachineActionResponse{}, err
	}
	m := l.localMachine(ctx)
	return MachineActionResponse{Machine: m, OpID: newID()}, nil
}

func (l *localBackend) Tunnels(_ context.Context, _ string) (TunnelsResponse, error) {
	l.mu.RLock()
	slug := l.slug
	l.mu.RUnlock()
	return TunnelsResponse{
		Machines: map[string]MachineTunnelState{
			slug: {AutoForwardEnabled: false, SSHConnected: false, MasterPID: 0},
		},
		Forwards: []ForwardTunnel{},
		Reverses: []ReverseTunnel{},
	}, nil
}

func (l *localBackend) SetAutoForward(_ context.Context, id string, _ bool) (AutoForwardResponse, error) {
	slug, err := l.matchLocal(id)
	if err != nil {
		return AutoForwardResponse{}, err
	}
	return AutoForwardResponse{Machine: slug, AutoForwardEnabled: false, Forwards: []ForwardTunnel{}}, nil
}

func (l *localBackend) AddReverse(_ context.Context, id string, req AddReverseRequest) (AddReverseResponse, error) {
	machinePort := req.MachinePort
	if machinePort == 0 {
		machinePort = req.LaptopPort
	}
	if code, msg := cli.ValidateReversePort(machinePort, req.LaptopPort); code != "" {
		status := http.StatusBadRequest
		if code == "port_denied" {
			status = http.StatusForbidden
		}
		return AddReverseResponse{}, newHTTPError(status, code, msg, nil)
	}
	if _, err := l.matchLocal(id); err != nil {
		return AddReverseResponse{}, err
	}
	return AddReverseResponse{}, newHTTPError(http.StatusConflict, "conflict", "Reverse port lending requires a remote cloud machine.", nil)
}

func (l *localBackend) DeleteReverse(_ context.Context, id string, port int) (DeleteReverseResponse, error) {
	if _, err := l.matchLocal(id); err != nil {
		return DeleteReverseResponse{}, err
	}
	return DeleteReverseResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Reverse port %d not found.", port), nil)
}

func (l *localBackend) BridgeStatus(_ context.Context, id string) (BridgeStatus, error) {
	slug, err := l.matchLocal(id)
	if err != nil {
		return BridgeStatus{}, err
	}
	return BridgeStatus{Machine: slug, State: "inactive", Allow: []string{}, RecentNavs: []BridgeNavEntry{}}, nil
}

func (l *localBackend) BridgeStart(_ context.Context, id string, _ BridgeStartRequest) (BridgeStatus, error) {
	if _, err := l.matchLocal(id); err != nil {
		return BridgeStatus{}, err
	}
	return BridgeStatus{}, newHTTPError(http.StatusConflict, "conflict", "Chrome bridge requires a remote cloud machine.", nil)
}

func (l *localBackend) BridgeStop(_ context.Context, id string) (BridgeStatus, error) {
	return l.BridgeStatus(context.Background(), id)
}

func (l *localBackend) BrowserStart(_ context.Context, id string) (BrowserStatus, error) {
	slug, err := l.matchLocal(id)
	if err != nil {
		return BrowserStatus{}, err
	}
	l.mu.Lock()
	l.browserActive = true
	l.mu.Unlock()
	status := BrowserStatus{
		Machine:       slug,
		Active:        true,
		Transport:     "local_ws",
		RFBWSPath:     "/desktop/v1/machines/" + slug + "/browser/rfb",
		Width:         demoRFBWidth,
		Height:        demoRFBHeight,
		IdleTimeoutS:  1800,
		ActiveViewers: int(l.browserViews.Load()),
	}
	l.hub.Publish("browser_updated", slug, status)
	return status, nil
}

func (l *localBackend) BrowserStop(_ context.Context, id string) (BrowserStatus, error) {
	slug, err := l.matchLocal(id)
	if err != nil {
		return BrowserStatus{}, err
	}
	l.mu.Lock()
	l.browserActive = false
	l.mu.Unlock()
	status := BrowserStatus{
		Machine:       slug,
		Active:        false,
		Transport:     "local_ws",
		RFBWSPath:     "/desktop/v1/machines/" + slug + "/browser/rfb",
		Width:         demoRFBWidth,
		Height:        demoRFBHeight,
		IdleTimeoutS:  1800,
		ActiveViewers: int(l.browserViews.Load()),
	}
	l.hub.Publish("browser_updated", slug, status)
	return status, nil
}

func (l *localBackend) BrowserRFB(w http.ResponseWriter, r *http.Request, id string) {
	slug, err := l.matchLocal(id)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	if l.wsHandler != nil {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/ws/v1/browser"
		q := r2.URL.Query()
		q.Set("machine", slug)
		r2.URL.RawQuery = q.Encode()
		l.wsHandler.ServeHTTP(w, r2)
		return
	}
	wsTarget := l.buildUpstreamWSURL("/ws/v1/browser", "machine="+url.QueryEscape(slug))
	proxyWebSocket(w, r, wsTarget, nil, "binary", func(delta int) {
		l.browserViews.Add(int64(delta))
	})
}

func (l *localBackend) OpenEditor(_ context.Context, id string, req OpenEditorRequest) (OpenEditorResponse, error) {
	slug, err := l.matchLocal(id)
	if err != nil {
		return OpenEditorResponse{}, err
	}
	edName, label, isLink, err := cli.ResolveEditorMeta(req.Editor)
	if err != nil {
		return OpenEditorResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
	}
	dir := workspace.DetectLocalRepo(l.localDir)
	res := OpenEditorResponse{
		OK:       true,
		Machine:  slug,
		Editor:   edName,
		Label:    label,
		Host:     "localhost",
		Dir:      dir,
		Launched: false,
	}
	if isLink {
		res.Link = cli.ClaudeDesktopLink(slug, slug)
	}
	return res, nil
}

func (l *localBackend) Asks(_ context.Context, _, _ string) (AsksResponse, error) {
	return AsksResponse{Asks: []DesktopAsk{}}, nil
}

func (l *localBackend) ReplyAsk(_ context.Context, askID string, _ AskReplyRequest) (AskReplyResponse, error) {
	return AskReplyResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Ask %q not found.", askID), nil)
}

func (l *localBackend) ProxyWorkspace(w http.ResponseWriter, r *http.Request, id, rest string) {
	slug, err := l.matchLocal(id)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	kind, targetPath, targetQuery := rewriteWorkspacePath(slug, rest, r.URL.RawQuery)

	outW := w
	var archiveTap *archiveTapResponseWriter
	capKind, capTID := classifyArchiveRequest(r, targetPath, targetQuery)
	if l.archive != nil && capKind != passiveCaptureNone {
		archiveTap = &archiveTapResponseWriter{ResponseWriter: w}
		outW = archiveTap
		defer func() {
			if capKind == passiveCaptureLightThread {
				l.archive.ingestLight(slug, capTID, archiveTap, func(w http.ResponseWriter, r *http.Request) { l.ProxyWorkspace(w, r, id, rest) })
				return
			}
			l.archive.ingestCapturedResponse(slug, capKind, capTID, archiveTap)
		}()
	}

	if l.wsHandler != nil {
		r2 := r.Clone(r.Context())
		r2.URL.Path = targetPath
		r2.URL.RawPath = ""
		r2.URL.RawQuery = targetQuery
		l.wsHandler.ServeHTTP(outW, r2)
		return
	}

	if kind == "pty" || kind == "browser" {
		subproto := ""
		if kind == "browser" {
			subproto = "binary"
		}
		wsTarget := l.buildUpstreamWSURL(targetPath, targetQuery)
		proxyWebSocket(w, r, wsTarget, nil, subproto, nil)
		return
	}

	proxy := &httputil.ReverseProxy{
		Transport:     l.transport,
		FlushInterval: -1, // immediate flush for SSE streams
		Rewrite: func(pr *httputil.ProxyRequest) {
			if l.upstream.Scheme == "unix" {
				pr.Out.URL.Scheme = "http"
				pr.Out.URL.Host = "localhost"
				pr.Out.Host = "localhost"
			} else {
				pr.Out.URL.Scheme = l.upstream.Scheme
				pr.Out.URL.Host = l.upstream.Host
				pr.Out.Host = l.upstream.Host
			}
			pr.Out.URL.Path = targetPath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = targetQuery
			pr.Out.Header.Del("Authorization")
		},
		ModifyResponse: sanitizeWorkspaceProxyResponse,
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
			writeError(rw, http.StatusBadGateway, "upstream_unreachable", "Local workspace server is unreachable.", nil)
		},
	}
	proxy.ServeHTTP(outW, r)
}

func (l *localBackend) GetWorkspaceState(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotImplemented, "not_supported", "workspace state sync requires cloud mode", nil)
}

func (l *localBackend) PutWorkspaceState(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotImplemented, "not_supported", "workspace state sync requires cloud mode", nil)
}

func (l *localBackend) ListWorkspaceThreads(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotImplemented, "not_supported", "the thread index requires cloud mode", nil)
}

func (l *localBackend) PutWorkspaceThreads(w http.ResponseWriter, _ *http.Request, _ string) {
	writeError(w, http.StatusNotImplemented, "not_supported", "the thread index requires cloud mode", nil)
}

func (l *localBackend) buildUpstreamWSURL(targetPath, targetQuery string) string {
	reqURI := targetPath
	if targetQuery != "" {
		reqURI += "?" + targetQuery
	}
	if l.upstream.Scheme == "unix" {
		return "unix://" + l.upstream.Path + "#" + reqURI
	}
	scheme := "ws"
	if l.upstream.Scheme == "https" {
		scheme = "wss"
	}
	return scheme + "://" + l.upstream.Host + reqURI
}

func (l *localBackend) getUpstreamJSON(ctx context.Context, p string, out any) error {
	return l.upstreamJSON(ctx, http.MethodGet, p, nil, out)
}

func (l *localBackend) upstreamJSON(ctx context.Context, method, p string, body []byte, out any) error {
	base := l.workspaceURL
	if l.upstream.Scheme == "unix" {
		base = "http://localhost"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(base, "/")+p, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
