package httpapi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/edge"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/previewtoken"
)

// Hosted Workspace proxy, stream tickets and Option A1 app previews
// (DECISIONS I-2083, I-2087).
//
// Every guest workspace request flows from the dashboard to api.repose.run,
// then over mTLS through gateway:6081 (`kind: "workspace"`) to the guest's
// fixed Unix socket `/run/repose/workspace/workspace.sock`. The two stream
// routes carry no project id: the short-lived HttpOnly cookie ticket names
// the project and user, closing any cross-tenant path substitution.
//
// Privacy invariant: never log tenant prompts, file paths, attachment names,
// request/response bodies, cookies, stream tickets, or preview tokens.

const (
	workspaceMaxBodyBytes        = 52 << 20 // 52 MiB upload / request cap
	workspaceStreamCookie        = "repose_ws_stream"
	workspaceStreamCookiePrefix  = "repose_ws_stream_"
	workspaceStreamCookiePath    = "/v1/workspace/stream"
	workspaceStreamEventsPath    = "/v1/workspace/stream/events"
	workspaceStreamPTYPath       = "/v1/workspace/stream/pty"
	workspaceTicketTTL           = 2 * time.Minute
	workspaceSSESessionCap       = 4 * time.Hour
	workspacePTYSessionCap       = 4 * time.Hour
	workspacePTYHandshakeTimeout = 15 * time.Second
	workspaceProxyHeaderTimeout  = 60 * time.Second
	workspaceSSEHeaderTimeout    = 30 * time.Second
	workspaceFailMaxPerMin       = 30
	workspaceFailWindow          = time.Minute
	workspaceFailMaxEntries      = 4096
)

var errBadGuestSSEContentType = errors.New("workspace: guest sse response is not text/event-stream")

func workspaceProjectStreamCookie(id uuid.UUID) string {
	return workspaceStreamCookiePrefix + strings.ReplaceAll(id.String(), "-", "")
}

// touchWorkspaceActive records interactive Workspace activity on the project
// at most once per minute so the unattended cloud trial CPU guard knows a
// human is present without writing on every request or blocking idle resting
// (DECISIONS I-2362).
func (s *Server) touchWorkspaceActive(ctx context.Context, p *store.Project) {
	if s.d.Pool == nil || p == nil {
		return
	}
	now := s.now().UTC()
	if p.WorkspaceActiveAt != nil && now.Sub(*p.WorkspaceActiveAt) < time.Minute {
		return
	}
	if _, err := s.d.Pool.Exec(ctx, "update projects set workspace_active_at = $2 where id = $1", p.ID, now); err == nil {
		t := now
		p.WorkspaceActiveAt = &t
	}
}

// workspaceHeartbeatInterval is how often an active Workspace stream flushes
// workspace_active_at to Postgres. Five minutes stays well inside both the
// 10-minute unpaid trial rest window and the 15-minute paid window while
// bounding Postgres writes. Tests may shorten it.
var workspaceHeartbeatInterval = 5 * time.Minute

// startWorkspaceHeartbeat refreshes workspace_active_at while an authenticated
// PTY stream to a live guest remains open, so attended Workspace terminal users
// watching long builds are never falsely frozen by CheckTrialCPU (DECISIONS I-2362).
func (s *Server) startWorkspaceHeartbeat(ctx context.Context, projectID uuid.UUID) func() {
	if s.d.Pool == nil {
		return func() {}
	}
	hbCtx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(workspaceHeartbeatInterval)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				_, _ = s.d.Pool.Exec(hbCtx, "update projects set workspace_active_at = $2 where id = $1", projectID, s.now().UTC())
			}
		}
	}()
	return cancel
}

// startWorkspaceSSEHeartbeat refreshes workspace_active_at only when the SSE
// stream forwarded real non-keepalive event bytes since the last write
// (DECISIONS I-3045). Idle tabs receiving only `: keepalive` comments stop
// advancing workspace_active_at so idle machines can pause and freeze cleanly
// while active streaming turns and builds stay protected.
func (s *Server) startWorkspaceSSEHeartbeat(ctx context.Context, projectID uuid.UUID, lastEvent *atomic.Int64) func() {
	if s.d.Pool == nil || lastEvent == nil {
		return func() {}
	}
	hbCtx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(workspaceHeartbeatInterval)
		defer t.Stop()
		var lastWritten int64
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				ts := lastEvent.Load()
				if ts <= 0 || ts <= lastWritten {
					continue
				}
				at := time.Unix(0, ts).UTC()
				if _, err := s.d.Pool.Exec(hbCtx, "update projects set workspace_active_at = greatest(coalesce(workspace_active_at, $2), $2) where id = $1", projectID, at); err == nil {
					lastWritten = ts
				}
			}
		}
	}()
	return cancel
}

// sseActivityReader wraps a guest SSE response body without extra buffering and
// stamps lastEvent whenever a non-empty, non-comment SSE line (anything not
// starting with ':') passes through. `: keepalive\n\n` comments never advance
// lastEvent (DECISIONS I-3045).
type sseActivityReader struct {
	rc            io.ReadCloser
	now           func() time.Time
	lastEvent     *atomic.Int64
	atLineStart   bool
	inCommentLine bool
}

func newSSEActivityReader(rc io.ReadCloser, now func() time.Time, lastEvent *atomic.Int64) *sseActivityReader {
	if now == nil {
		now = time.Now
	}
	return &sseActivityReader{
		rc:          rc,
		now:         now,
		lastEvent:   lastEvent,
		atLineStart: true,
	}
}

func (r *sseActivityReader) Read(p []byte) (int, error) {
	n, err := r.rc.Read(p)
	if n > 0 && r.lastEvent != nil {
		sawEvent := false
		for _, b := range p[:n] {
			if b == '\n' {
				r.atLineStart = true
				r.inCommentLine = false
				continue
			}
			if b == '\r' {
				continue
			}
			if r.atLineStart {
				r.atLineStart = false
				if b == ':' {
					r.inCommentLine = true
					continue
				}
				r.inCommentLine = false
				sawEvent = true
				continue
			}
			if !r.inCommentLine {
				sawEvent = true
			}
		}
		if sawEvent {
			r.lastEvent.Store(r.now().UTC().UnixNano())
		}
	}
	return n, err
}

func (r *sseActivityReader) Close() error {
	return r.rc.Close()
}

func isWorkspaceMutatingMethod(m string) bool {
	switch m {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// isWorkspaceInteractiveRequest reports whether a verified 2xx/3xx Workspace
// HTTP request represents explicit interactive user activity (mutating actions
// or interactive file/diff/thread/search inspection) rather than passive
// background polling such as GET /health or GET /threads (DECISIONS I-2362,
// I-3045).
func isWorkspaceInteractiveRequest(method, cleanPath string) bool {
	if cleanPath == "" || cleanPath == "health" {
		return false
	}
	if isWorkspaceMutatingMethod(method) {
		return true
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	sub := cleanPath
	if rest, ok := strings.CutPrefix(sub, "machines/"); ok {
		if _, afterMachine, ok2 := strings.Cut(rest, "/"); ok2 {
			sub = afterMachine
		}
	}
	switch {
	case sub == "fs" || strings.HasPrefix(sub, "fs/"),
		sub == "files" || strings.HasPrefix(sub, "files/"),
		sub == "git" || strings.HasPrefix(sub, "git/"),
		strings.HasPrefix(sub, "attachments/"),
		sub == "threads/search":
		return true
	case strings.HasPrefix(sub, "threads/"):
		rest := strings.TrimPrefix(sub, "threads/")
		return rest != "" && rest != "digests"
	default:
		return false
	}
}

// proxyWorkspace handles GET|POST|PUT|PATCH|DELETE /v1/projects/{id}/workspace/{path...}.
func (s *Server) proxyWorkspace(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	if p.State != "running" || p.RestingSince != nil || p.GuestIP == nil {
		return s.writeMachineNotRunning(w, r, p)
	}
	if s.d.WorkspaceRelay == nil {
		writeWorkspaceRelayUnconfigured(w)
		return nil
	}
	cleanPath, ok := cleanWorkspacePath(r.PathValue("path"), r.URL.RawPath)
	if !ok {
		return errf("invalid", "workspace path is invalid")
	}
	if r.ContentLength > workspaceMaxBodyBytes {
		writeWorkspaceTooLarge(w)
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, workspaceMaxBodyBytes)

	u := userFrom(ctx)
	conn, err := s.d.WorkspaceRelay.DialWorkspace(ctx, p.ID.String(), p.Slug+"."+u.Handle, p.GuestIP.String())
	if err != nil {
		s.writeWorkspaceDialError(w, r, p, u.ID.String(), err)
		return nil
	}
	var used atomic.Bool
	defer func() {
		if !used.Load() {
			_ = conn.Close()
		}
	}()

	tr := &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: workspaceProxyHeaderTimeout,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if used.Swap(true) {
				return nil, errors.New("workspace: connection already used")
			}
			return conn, nil
		},
	}
	defer tr.CloseIdleConnections()

	targetPath := "/api/v1/" + cleanPath
	rawQuery := r.URL.RawQuery
	proxy := &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "localhost"
			pr.Out.Host = "localhost"
			pr.Out.URL.Path = targetPath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = rawQuery
			stripWorkspaceRequestHeaders(pr.Out.Header)
		},
		ModifyResponse: func(res *http.Response) error {
			stripWorkspaceResponseHeaders(res.Header)
			// Only count verified, non-error interactive Workspace actions
			// (mutations or explicit file/diff/thread/search reads) as
			// interactive presence so passive GET polling (/health, /threads)
			// or 404 pings never block idle resting or evade CheckTrialCPU
			// (DECISIONS I-2362, I-3045).
			if isWorkspaceInteractiveRequest(r.Method, cleanPath) && res.StatusCode >= 200 && res.StatusCode < 400 {
				s.touchWorkspaceActive(ctx, p)
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			var maxErr *http.MaxBytesError
			if errors.As(proxyErr, &maxErr) {
				writeWorkspaceTooLarge(rw)
				return
			}
			if req.Context().Err() != nil {
				return
			}
			var netErr net.Error
			if errors.Is(proxyErr, context.DeadlineExceeded) || (errors.As(proxyErr, &netErr) && netErr.Timeout()) {
				obs.Logger(req.Context(), s.d.Log).Warn("workspace proxy timed out", "event", "route_fail", "reason", "workspace_timeout",
					"project_id", p.ID.String(), "user_id", u.ID.String())
				writeJSON(rw, http.StatusGatewayTimeout, map[string]any{
					"error": "Workspace request timed out.",
					"code":  "workspace_timeout",
				})
				return
			}
			obs.Logger(req.Context(), s.d.Log).Warn("workspace proxy failed", "event", "route_fail", "reason", "bad_gateway",
				"project_id", p.ID.String(), "user_id", u.ID.String())
			writeWorkspaceBadGateway(rw, "Workspace connection lost during request.")
		},
	}
	proxy.ServeHTTP(w, r)
	return nil
}

// mintWorkspaceStreamTicket handles POST /v1/projects/{id}/workspace/stream-ticket.
func (s *Server) mintWorkspaceStreamTicket(w http.ResponseWriter, r *http.Request) error {
	if s.d.WorkspaceRelay == nil {
		writeWorkspaceRelayUnconfigured(w)
		return nil
	}
	ctx := r.Context()
	// Sweep expired tickets on every mint so rows never accumulate.
	if err := store.DeleteExpiredWorkspaceTickets(ctx, s.d.Pool); err != nil {
		return err
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	if p.State != "running" || p.RestingSince != nil || p.GuestIP == nil {
		return s.writeMachineNotRunning(w, r, p)
	}
	u := userFrom(ctx)
	ticket, hash, err := newViewTicket()
	if err != nil {
		return err
	}
	expires := time.Now().UTC().Add(workspaceTicketTTL)
	ticketID, err := store.InsertWorkspaceTicket(ctx, s.d.Pool, hash, p.ID, u.ID, expires)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     workspaceStreamCookie,
		Value:    ticket,
		Path:     workspaceStreamCookiePath,
		MaxAge:   int(workspaceTicketTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     workspaceProjectStreamCookie(p.ID),
		Value:    ticket,
		Path:     workspaceStreamCookiePath,
		MaxAge:   int(workspaceTicketTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	obs.Logger(ctx, s.d.Log).Info("workspace stream ticket minted", "event", "workspace_stream_ticket",
		"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticketID.String())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"events_path": workspaceStreamEventsPath,
		"pty_path":    workspaceStreamPTYPath,
		"expires_at":  expires.Format(time.RFC3339),
	})
	return nil
}

// workspaceStreamEvents handles GET /v1/workspace/stream/events (SSE).
func (s *Server) workspaceStreamEvents(w http.ResponseWriter, r *http.Request) error {
	if s.d.WorkspaceRelay == nil {
		writeWorkspaceRelayUnconfigured(w)
		return nil
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") ||
		strings.EqualFold(r.Header.Get("Sec-Fetch-Dest"), "document") {
		return errf("forbidden", "workspace event stream cannot be navigated to directly")
	}
	ticket, p, u, handled, err := s.authenticateWorkspaceStream(w, r)
	if err != nil || handled {
		return err
	}
	streamCtx, cancelStream := context.WithTimeout(r.Context(), workspaceSSESessionCap)
	defer cancelStream()
	stopHeartbeat := func() {}
	defer func() { stopHeartbeat() }()

	conn, err := s.d.WorkspaceRelay.DialWorkspace(streamCtx, p.ID.String(), p.Slug+"."+u.Handle, p.GuestIP.String())
	if err != nil {
		s.writeWorkspaceDialError(w, r, p, u.ID.String(), err)
		return nil
	}
	var used atomic.Bool
	defer func() {
		if !used.Load() {
			_ = conn.Close()
		}
	}()

	// Clear any server write deadline so long-lived SSE streams stay open.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	tr := &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: workspaceSSEHeaderTimeout,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if used.Swap(true) {
				return nil, errors.New("workspace: connection already used")
			}
			return conn, nil
		},
	}
	defer tr.CloseIdleConnections()

	start := time.Now()
	rawQuery := stripQueryParam(r.URL.RawQuery, "project_id")
	proxy := &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "localhost"
			pr.Out.Host = "localhost"
			pr.Out.URL.Path = "/api/v1/events/stream"
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = rawQuery
			stripWorkspaceRequestHeaders(pr.Out.Header)
		},
		ModifyResponse: func(res *http.Response) error {
			mediaType, _, parseErr := mime.ParseMediaType(res.Header.Get("Content-Type"))
			if parseErr != nil || !strings.EqualFold(mediaType, "text/event-stream") {
				return errBadGuestSSEContentType
			}
			stripWorkspaceResponseHeaders(res.Header)
			res.Header.Set("Content-Type", "text/event-stream; charset=utf-8")
			res.Header.Set("X-Content-Type-Options", "nosniff")
			res.Header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
			res.Header.Set("Cache-Control", "no-cache")
			res.Header.Set("X-Accel-Buffering", "no")
			s.touchWorkspaceActive(streamCtx, p)
			var lastSSEEvent atomic.Int64
			res.Body = newSSEActivityReader(res.Body, s.now, &lastSSEEvent)
			stopHeartbeat = s.startWorkspaceSSEHeartbeat(streamCtx, p.ID, &lastSSEEvent)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			if errors.Is(proxyErr, errBadGuestSSEContentType) {
				obs.Logger(req.Context(), s.d.Log).Warn("workspace events stream unexpected content-type", "event", "route_fail", "reason", "bad_gateway",
					"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String())
				writeWorkspaceBadGateway(rw, "workspace event stream returned an unexpected content type")
				return
			}
			if req.Context().Err() != nil {
				return
			}
			obs.Logger(req.Context(), s.d.Log).Warn("workspace events stream failed", "event", "route_fail", "reason", "bad_gateway",
				"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String())
			writeWorkspaceBadGateway(rw, "Workspace event stream connection lost.")
		},
	}
	proxy.ServeHTTP(w, r.WithContext(streamCtx))
	obs.Logger(r.Context(), s.d.Log).Info("workspace events stream closed", "event", "workspace_events_close",
		"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String(),
		"duration_ms", time.Since(start).Milliseconds())
	return nil
}

// workspaceStreamPTY handles GET /v1/workspace/stream/pty (WebSocket upgrade).
func (s *Server) workspaceStreamPTY(w http.ResponseWriter, r *http.Request) error {
	if s.d.WorkspaceRelay == nil {
		writeWorkspaceRelayUnconfigured(w)
		return nil
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return errf("invalid", "this route takes a websocket upgrade")
	}
	ticket, p, u, handled, err := s.authenticateWorkspaceStream(w, r)
	if err != nil || handled {
		return err
	}
	ctx := r.Context()
	guestConn, err := s.d.WorkspaceRelay.DialWorkspace(ctx, p.ID.String(), p.Slug+"."+u.Handle, p.GuestIP.String())
	if err != nil {
		s.writeWorkspaceDialError(w, r, p, u.ID.String(), err)
		return nil
	}
	defer func() { _ = guestConn.Close() }()

	outReq := r.Clone(ctx)
	outReq.URL.Path = "/ws/v1/pty"
	outReq.URL.RawPath = ""
	outReq.URL.RawQuery = stripQueryParam(r.URL.RawQuery, "project_id")
	outReq.RequestURI = ""
	outReq.Host = "localhost"
	outReq.Header = r.Header.Clone()
	outReq.Header.Del("Cookie")
	outReq.Header.Del("Authorization")
	outReq.Header.Del("Origin")

	_ = guestConn.SetDeadline(time.Now().Add(workspacePTYHandshakeTimeout))
	if err := outReq.Write(guestConn); err != nil {
		obs.Logger(ctx, s.d.Log).Warn("workspace pty upgrade write failed", "event", "route_fail", "reason", "bad_gateway",
			"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String())
		writeWorkspaceBadGateway(w, "workspace terminal upgrade failed")
		return nil
	}
	guestBr := bufio.NewReader(guestConn)
	resp, err := http.ReadResponse(guestBr, outReq)
	if err != nil {
		obs.Logger(ctx, s.d.Log).Warn("workspace pty upgrade read failed", "event", "route_fail", "reason", "bad_gateway",
			"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String())
		writeWorkspaceBadGateway(w, "workspace terminal upgrade failed")
		return nil
	}
	accept := sanitizeWorkspaceHeaderValue(resp.Header.Get("Sec-WebSocket-Accept"))
	if resp.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Upgrade")), "websocket") || accept == "" {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		obs.Logger(ctx, s.d.Log).Warn("workspace pty upgrade refused by guest", "event", "route_fail", "reason", "bad_gateway",
			"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String(), "status", resp.StatusCode)
		writeWorkspaceBadGateway(w, "workspace terminal refused websocket upgrade")
		return nil
	}
	proto := sanitizeWorkspaceHeaderValue(resp.Header.Get("Sec-WebSocket-Protocol"))
	_ = guestConn.SetDeadline(time.Time{})
	s.touchWorkspaceActive(ctx, p)
	stopPTYHeartbeat := s.startWorkspaceHeartbeat(ctx, p.ID)
	defer stopPTYHeartbeat()

	hj, ok := w.(http.Hijacker)
	if !ok {
		return errf("internal", "the response cannot be hijacked")
	}
	clientConn, clientBRW, err := hj.Hijack()
	if err != nil {
		return err
	}
	defer func() { _ = clientConn.Close() }()
	_ = clientConn.SetDeadline(time.Time{})

	var hdr strings.Builder
	hdr.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	hdr.WriteString("Upgrade: websocket\r\n")
	hdr.WriteString("Connection: Upgrade\r\n")
	hdr.WriteString("Sec-WebSocket-Accept: " + accept + "\r\n")
	if proto != "" {
		hdr.WriteString("Sec-WebSocket-Protocol: " + proto + "\r\n")
	}
	hdr.WriteString("\r\n")
	if _, err := io.WriteString(clientConn, hdr.String()); err != nil {
		return nil
	}

	start := time.Now()
	done := make(chan struct{})
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = guestConn.Close()
			_ = clientConn.Close()
		})
	}

	// Enforce the 4-hour hard session cap and request cancellation teardown.
	go func() {
		timer := time.NewTimer(workspacePTYSessionCap)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
			closeBoth()
		case <-timer.C:
			closeBoth()
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer closeBoth()
		_, _ = io.Copy(guestConn, clientBRW.Reader)
	}()
	go func() {
		defer wg.Done()
		defer closeBoth()
		_, _ = io.Copy(clientConn, guestBr)
	}()
	wg.Wait()
	close(done)

	obs.Logger(ctx, s.d.Log).Info("workspace pty stream closed", "event", "workspace_pty_close",
		"project_id", p.ID.String(), "user_id", u.ID.String(), "ticket_id", ticket.ID.String(),
		"duration_ms", time.Since(start).Milliseconds())
	return nil
}

// mintPreview handles POST /v1/projects/{id}/preview/mint (DECISIONS I-2087).
func (s *Server) mintPreview(w http.ResponseWriter, r *http.Request) error {
	if s.d.PreviewSigner == nil || s.d.PreviewOrigin == "" {
		return errf("preview_unconfigured", "app previews are not configured on this api")
	}
	var body struct {
		Port int `json:"port"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	if p.State != "running" || p.RestingSince != nil || p.GuestIP == nil {
		return s.writeMachineNotRunning(w, r, p)
	}
	if !previewtoken.IsPortAllowed(body.Port) {
		return errf("invalid", "port must be between 1024 and 65535 and not reserved by the platform")
	}
	u := userFrom(r.Context())
	token, expiresAt, err := s.d.PreviewSigner.Sign(previewtoken.Claims{
		ProjectID: p.ID.String(),
		Login:     p.Slug + "." + u.Handle,
		GuestIP:   p.GuestIP.String(),
		Port:      body.Port,
	}, previewtoken.DefaultTTL)
	if err != nil {
		if errors.Is(err, previewtoken.ErrPortExcluded) {
			return errf("invalid", "port must be between 1024 and 65535 and not reserved by the platform")
		}
		if errors.Is(err, previewtoken.ErrUnconfigured) {
			return errf("preview_unconfigured", "app previews are not configured on this api")
		}
		return err
	}
	s.touchWorkspaceActive(r.Context(), p)
	origin := strings.TrimRight(s.d.PreviewOrigin, "/")
	obs.Logger(r.Context(), s.d.Log).Info("preview token minted", "event", "preview_mint",
		"project_id", p.ID.String(), "user_id", u.ID.String(), "port", body.Port)
	writeJSON(w, http.StatusOK, map[string]any{
		"url":        origin + "/p/" + token + "/",
		"token":      token,
		"expires_at": expiresAt.UTC().Format(time.RFC3339),
	})
	return nil
}

// authenticateWorkspaceStream validates Origin, the per-prefix failed-cookie
// rate limit, the stream cookie (per-project when ?project_id is given, or the
// legacy cookie otherwise), and the ticket's project and user state. Project
// and user are derived solely from the ticket row.
func (s *Server) authenticateWorkspaceStream(w http.ResponseWriter, r *http.Request) (*store.WorkspaceTicket, *store.Project, *store.User, bool, error) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" || !s.viewOriginAllowed(origin) {
		return nil, nil, nil, false, errf("forbidden", "that origin may not open a workspace stream")
	}
	prefix := sourcePrefix(r)
	if s.wsStreamFails != nil && !s.wsStreamFails.allow(prefix) {
		w.Header().Set("Retry-After", "60")
		return nil, nil, nil, false, errf("rate_limited", "too many invalid workspace stream requests; try again shortly")
	}
	recordFail := func() {
		if s.wsStreamFails != nil {
			s.wsStreamFails.fail(prefix)
		}
	}

	var (
		expectedProject    uuid.UUID
		hasExpectedProject bool
		cookieName         = workspaceStreamCookie
	)
	if rawPID := strings.TrimSpace(r.URL.Query().Get("project_id")); rawPID != "" {
		parsed, err := uuid.Parse(rawPID)
		if err != nil {
			recordFail()
			return nil, nil, nil, false, errf("invalid", "project_id is not a valid id")
		}
		expectedProject = parsed
		hasExpectedProject = true
		cookieName = workspaceProjectStreamCookie(parsed)
	}

	cookie, err := r.Cookie(cookieName)
	if err != nil || cookie.Value == "" {
		recordFail()
		return nil, nil, nil, false, errf("workspace_expired", "mint a workspace stream ticket first")
	}
	ctx := r.Context()
	sum := sha256.Sum256([]byte(cookie.Value))
	ticket, err := store.GetWorkspaceTicket(ctx, s.d.Pool, sum[:])
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			recordFail()
			return nil, nil, nil, false, errf("workspace_expired", "the workspace stream ticket has expired; mint another")
		}
		return nil, nil, nil, false, err
	}
	if hasExpectedProject && ticket.ProjectID != expectedProject {
		recordFail()
		return nil, nil, nil, false, errf("workspace_expired", "the workspace stream ticket does not match this project")
	}
	p, err := store.GetProject(ctx, s.d.Pool, ticket.ProjectID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			recordFail()
			return nil, nil, nil, false, errf("workspace_expired", "the workspace stream ticket is no longer valid")
		}
		return nil, nil, nil, false, err
	}
	if p.DestroyedAt != nil || p.UserID != ticket.UserID {
		recordFail()
		return nil, nil, nil, false, errf("workspace_expired", "the workspace stream ticket is no longer valid")
	}
	u, err := store.GetUser(ctx, s.d.Pool, ticket.UserID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			recordFail()
			return nil, nil, nil, false, errf("workspace_expired", "the workspace stream ticket is no longer valid")
		}
		return nil, nil, nil, false, err
	}
	if u.SuspendedAt != nil {
		recordFail()
		return nil, nil, nil, false, errf("workspace_expired", "the workspace stream ticket is no longer valid")
	}
	if p.State != "running" || p.RestingSince != nil || p.GuestIP == nil {
		if err := s.writeMachineNotRunning(w, r, p); err != nil {
			return nil, nil, nil, false, err
		}
		return nil, nil, nil, true, nil
	}
	return ticket, p, u, false, nil
}

func (s *Server) writeMachineNotRunning(w http.ResponseWriter, r *http.Request, p *store.Project) error {
	var restingTier any
	if p.RestingSince != nil {
		tier, err := store.ProjectRestingTier(r.Context(), s.d.Pool, p)
		if err != nil {
			return err
		}
		if tier != "" {
			restingTier = tier
		}
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":        fmt.Sprintf("%s is not running", p.Slug),
		"code":         "machine_not_running",
		"state":        p.State,
		"resting_tier": restingTier,
	})
	return nil
}

func (s *Server) writeWorkspaceDialError(w http.ResponseWriter, r *http.Request, p *store.Project, userID string, err error) {
	code := edge.Code(err)
	if code == "" {
		code = "workspace_dial_failed"
	}
	obs.Logger(r.Context(), s.d.Log).Warn("workspace relay refused", "event", "route_fail", "reason", code,
		"project_id", p.ID.String(), "user_id", userID)
	switch code {
	case "workspace_busy":
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "Workspace has too many open connections on this machine. Try again shortly.",
			"code":  "workspace_busy",
		})
	case "workspace_capacity":
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "Workspace relay is at capacity. Try again shortly.",
			"code":  "workspace_capacity",
		})
	case "workspace_unavailable":
		writeWorkspaceUnavailable(w, p)
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "Could not reach Workspace on this machine. Try again shortly.",
			"code":  "workspace_dial_failed",
		})
	}
}

func writeWorkspaceRelayUnconfigured(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"error":                "workspace relay is not configured",
		"code":                 "workspace_unavailable",
		"pending_base_version": nil,
	})
}

func writeWorkspaceUnavailable(w http.ResponseWriter, p *store.Project) {
	var pending any
	if p != nil && p.PendingBaseVersion != nil && *p.PendingBaseVersion != "" {
		pending = *p.PendingBaseVersion
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"error":                "Workspace is not running on this machine. Restart the machine to enable Workspace.",
		"code":                 "workspace_unavailable",
		"pending_base_version": pending,
	})
}

func writeWorkspaceTooLarge(w http.ResponseWriter) {
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
		"error": "Request body exceeds the 52 MiB limit.",
		"code":  "payload_too_large",
	})
}

func writeWorkspaceBadGateway(w http.ResponseWriter, msg string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJSON(w, http.StatusBadGateway, map[string]any{
		"error": msg,
		"code":  "bad_gateway",
	})
}

func sanitizeWorkspaceHeaderValue(v string) string {
	v = strings.TrimSpace(v)
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return v
}

func stripQueryParam(rawQuery, key string) string {
	if rawQuery == "" || !strings.Contains(rawQuery, key) {
		return rawQuery
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}
	vals.Del(key)
	return vals.Encode()
}

// workspaceFailLimiter caps invalid stream-cookie attempts per source prefix
// within a sliding window, with a bounded map and stale-entry pruning.
type workspaceFailLimiter struct {
	mu         sync.Mutex
	maxPerWin  int
	window     time.Duration
	maxEntries int
	clock      func() time.Time
	failures   map[string][]time.Time
}

func newWorkspaceFailLimiter(maxPerWin int, window time.Duration, maxEntries int, clock func() time.Time) *workspaceFailLimiter {
	if clock == nil {
		clock = time.Now
	}
	return &workspaceFailLimiter{
		maxPerWin:  maxPerWin,
		window:     window,
		maxEntries: maxEntries,
		clock:      clock,
		failures:   map[string][]time.Time{},
	}
}

func (l *workspaceFailLimiter) allow(prefix string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	ts := l.pruneLocked(prefix, now)
	return len(ts) < l.maxPerWin
}

func (l *workspaceFailLimiter) fail(prefix string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if _, exists := l.failures[prefix]; !exists && l.maxEntries > 0 && len(l.failures) >= l.maxEntries {
		l.sweepLocked(now)
		if len(l.failures) >= l.maxEntries {
			// Evict the oldest-activity entry so memory stays bounded.
			var oldestKey string
			var oldestTime time.Time
			for k, v := range l.failures {
				last := time.Time{}
				if len(v) > 0 {
					last = v[len(v)-1]
				}
				if oldestKey == "" || last.Before(oldestTime) {
					oldestKey = k
					oldestTime = last
				}
			}
			if oldestKey != "" {
				delete(l.failures, oldestKey)
			}
		}
	}
	ts := l.pruneLocked(prefix, now)
	l.failures[prefix] = append(ts, now)
}

func (l *workspaceFailLimiter) sweep() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweepLocked(l.clock())
}

func (l *workspaceFailLimiter) pruneLocked(prefix string, now time.Time) []time.Time {
	orig := l.failures[prefix]
	if len(orig) == 0 {
		return nil
	}
	kept := orig[:0]
	for _, t := range orig {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.failures, prefix)
		return nil
	}
	l.failures[prefix] = kept
	return kept
}

func (l *workspaceFailLimiter) sweepLocked(now time.Time) {
	for p, ts := range l.failures {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.window {
			delete(l.failures, p)
		}
	}
}

// cleanWorkspacePath validates and normalizes the wildcard segment after
// /v1/projects/{id}/workspace/, rejecting empty paths, backslashes, NUL bytes,
// and any ".." traversal segment.
func cleanWorkspacePath(raw, rawURLPath string) (string, bool) {
	if strings.Contains(strings.ToLower(rawURLPath), "%2e%2e") {
		return "", false
	}
	trimmed := strings.TrimPrefix(raw, "/")
	if trimmed == "" || strings.ContainsRune(trimmed, '\\') || strings.ContainsRune(trimmed, 0) {
		return "", false
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", false
		}
	}
	cleaned := path.Clean("/" + trimmed)
	if cleaned == "/" || strings.HasPrefix(cleaned, "/..") {
		return "", false
	}
	out := strings.TrimPrefix(cleaned, "/")
	if out == "" {
		return "", false
	}
	return out, true
}

func stripWorkspaceRequestHeaders(h http.Header) {
	for _, connVal := range h.Values("Connection") {
		for _, field := range strings.Split(connVal, ",") {
			if name := strings.TrimSpace(field); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range []string{
		"Authorization",
		"Cookie",
		"Upgrade",
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Te",
		"Trailer",
	} {
		h.Del(name)
	}
}

func stripWorkspaceResponseHeaders(h http.Header) {
	h.Del("Set-Cookie")
	h.Del("Access-Control-Allow-Origin")
	h.Del("Access-Control-Allow-Credentials")
	h.Del("Access-Control-Allow-Methods")
	h.Del("Access-Control-Allow-Headers")
	h.Del("Access-Control-Expose-Headers")
}
