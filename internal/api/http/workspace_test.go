package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/edge"
	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/previewtoken"
	"github.com/heracraft/repose/internal/wsframe"
)

// workspaceRelayReq mirrors the newline-delimited JSON line sent to gateway:6081.
type workspaceRelayReq struct {
	ProjectID string `json:"project_id"`
	Login     string `json:"login"`
	GuestIP   string `json:"guest_ip"`
	Kind      string `json:"kind"`
}

// fakeMTLSWorkspaceGateway runs a real mTLS :6081 listener speaking the
// ViewRelay protocol, forwarding `kind: "workspace"` legs to a real Unix
// domain socket serving the fake repose-workspace HTTP/SSE/WS daemon.
type fakeMTLSWorkspaceGateway struct {
	client *edge.Client

	mu       sync.Mutex
	reqs     []workspaceRelayReq
	refuse   string
	sockPath string
}

func newFakeMTLSWorkspaceGateway(t *testing.T, sockPath string) *fakeMTLSWorkspaceGateway {
	t.Helper()
	ca, err := pki.Generate("repose-ws-test")
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.ServerTLS("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	clientCert, err := ca.ClientTLS(pki.APIClientName)
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg := pki.RequireClientName(&tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    ca.Pool(),
		MinVersion:   tls.VersionTLS13,
	}, pki.APIClientName)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	gw := &fakeMTLSWorkspaceGateway{sockPath: sockPath}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go gw.handleConn(c)
		}
	}()

	cli, err := edge.New(ln.Addr().String(), clientCert, ca.Pool())
	if err != nil {
		t.Fatal(err)
	}
	gw.client = cli
	return gw
}

func (g *fakeMTLSWorkspaceGateway) setRefuse(code string) {
	g.mu.Lock()
	g.refuse = code
	g.mu.Unlock()
}

func (g *fakeMTLSWorkspaceGateway) requests() []workspaceRelayReq {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]workspaceRelayReq(nil), g.reqs...)
}

func (g *fakeMTLSWorkspaceGateway) handleConn(c net.Conn) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var req workspaceRelayReq
	if err := json.Unmarshal(line, &req); err != nil {
		_, _ = c.Write([]byte(`{"code":"view_bad_request"}` + "\n"))
		return
	}
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	refuse := g.refuse
	sockPath := g.sockPath
	g.mu.Unlock()

	if req.Kind != "workspace" {
		_, _ = c.Write([]byte(`{"code":"view_bad_request"}` + "\n"))
		return
	}
	if refuse != "" {
		_, _ = fmt.Fprintf(c, `{"code":%q}`+"\n", refuse)
		return
	}
	guest, err := net.DialTimeout("unix", sockPath, 3*time.Second)
	if err != nil {
		_, _ = c.Write([]byte(`{"code":"workspace_unavailable"}` + "\n"))
		return
	}
	defer func() { _ = guest.Close() }()
	if _, err := c.Write([]byte(`{"ok":true}` + "\n")); err != nil {
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(guest, br)
		if uc, ok := guest.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(c, guest)
	}()
	wg.Wait()
}

// sockDir is a directory short enough for a unix socket path. t.TempDir()
// carries the test's name, and under a TMPDIR of eleven bytes the longest
// name here passes the 108 a socket address holds ("bind: invalid
// argument").
func sockDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "ws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// startFakeGuestWorkspace starts an HTTP/SSE/WS server on a Unix socket,
// mimicking the socket-activated repose-workspace guest daemon.
func startFakeGuestWorkspace(t *testing.T) (sockPath string, gotAuth func() string, gotCookie func() string) {
	t.Helper()
	sockPath = filepath.Join(sockDir(t), "workspace.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lastAuth, lastCookie string

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/threads", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		lastCookie = r.Header.Get("Cookie")
		mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "evil_guest=1; Path=/")
		w.Header().Set("Access-Control-Allow-Origin", "https://evil.example")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method": r.Method,
			"path":   r.URL.Path,
			"query":  r.URL.RawQuery,
			"host":   r.Host,
			"body":   string(body),
		})
	})
	mux.HandleFunc("/api/v1/upload", func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"bytes": n})
	})
	mux.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		lastCookie = r.Header.Get("Cookie")
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", "guest_sse=1")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "event: ready\ndata: {\"machine\":%q}\n\n", r.URL.Query().Get("machine"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "event: ping\ndata: {\"ok\":true}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	})
	mux.HandleFunc("/ws/v1/pty", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		lastCookie = r.Header.Get("Cookie")
		mu.Unlock()
		ws, brw, err := wsframe.Accept(w, r)
		if err != nil {
			http.Error(w, "bad ws", http.StatusBadRequest)
			return
		}
		defer func() { _ = ws.Close() }()
		hello := fmt.Sprintf("pty:%s:%s:%s", r.URL.Query().Get("machine"), r.URL.Query().Get("window"), r.URL.Query().Get("cols"))
		_, _ = ws.Write(wsframe.Encode(wsframe.OpText, []byte(hello), false))
		op, payload, _, err := wsframe.ReadMessage(brw.Reader, 1<<20, func(wsframe.Frame) error { return nil })
		if err == nil && (op == wsframe.OpText || op == wsframe.OpBinary) {
			_, _ = ws.Write(wsframe.Encode(op, append([]byte("echo:"), payload...), false))
		}
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sockPath,
		func() string { mu.Lock(); defer mu.Unlock(); return lastAuth },
		func() string { mu.Lock(); defer mu.Unlock(); return lastCookie }
}

func testPreviewSigner(t *testing.T) *previewtoken.Signer {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	s, err := previewtoken.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newWorkspaceEnv(t *testing.T, relay httpapi.WorkspaceDialer, signer *previewtoken.Signer, previewOrigin string) *env {
	t.Helper()
	return newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		d.WorkspaceRelay = relay
		d.ViewOrigins = []string{"https://repose.run"}
		d.PreviewSigner = signer
		d.PreviewOrigin = previewOrigin
	})
}

func TestWorkspaceProxyEndToEndAndHygiene(t *testing.T) {
	sockPath, gotAuth, gotCookie := startFakeGuestWorkspace(t)
	gw := newFakeMTLSWorkspaceGateway(t, sockPath)
	e := newWorkspaceEnv(t, gw.client, testPreviewSigner(t), "https://preview.repose.run")
	tokA, pidA := newViewProject(t, e, "sub-ws-proxy-a", "wsa")
	tokB := e.signIn(t, "sub-ws-proxy-b", "wsb")

	// Auth and ownership rejections.
	if r := e.do(t, "", "GET", "/projects/"+pidA+"/workspace/threads", nil); r.status != 401 {
		t.Fatalf("no auth: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tokB, "GET", "/projects/"+pidA+"/workspace/threads", nil); r.status != 404 {
		t.Fatalf("wrong owner: %d %s", r.status, r.raw)
	}

	// API tokens (rpt_) are refused on every workspace & preview route.
	rt := e.do(t, tokA, "POST", "/me/tokens", map[string]any{"name": "ws-tok", "scopes": []string{"read", "projects"}})
	if rt.status != 201 {
		t.Fatalf("create api token: %d %s", rt.status, rt.raw)
	}
	apiTok := rt.body["token"].(string)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/projects/" + pidA + "/workspace/threads"},
		{"POST", "/projects/" + pidA + "/workspace/threads"},
		{"PUT", "/projects/" + pidA + "/workspace/threads"},
		{"PATCH", "/projects/" + pidA + "/workspace/threads"},
		{"DELETE", "/projects/" + pidA + "/workspace/threads"},
		{"POST", "/projects/" + pidA + "/workspace/stream-ticket"},
		{"POST", "/projects/" + pidA + "/preview/mint"},
	} {
		r := e.do(t, apiTok, tc.method, tc.path, map[string]any{"port": 3000})
		if r.status != 403 || errCode(r) != "forbidden" {
			t.Fatalf("%s %s with rpt_ token: %d %s", tc.method, tc.path, r.status, r.raw)
		}
	}

	// Path traversal rejected.
	reqTraversal, _ := http.NewRequest("GET", e.api.URL+"/v1/projects/"+pidA+"/workspace/threads/%2e%2e/secrets", nil)
	reqTraversal.Header.Set("Authorization", "Bearer "+tokA)
	resTrav, err := http.DefaultClient.Do(reqTraversal)
	if err != nil {
		t.Fatal(err)
	}
	_ = resTrav.Body.Close()
	if resTrav.StatusCode != http.StatusBadRequest {
		t.Fatalf("traversal: status %d, want 400", resTrav.StatusCode)
	}

	// GET & POST proxy with Authorization + Cookie stripped and Set-Cookie stripped on response.
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		var bodyReader io.Reader
		if method != "GET" && method != "DELETE" {
			bodyReader = strings.NewReader(`{"hello":"world"}`)
		}
		req, _ := http.NewRequest(method, e.api.URL+"/v1/projects/"+pidA+"/workspace/threads?machine=watched", bodyReader)
		req.Header.Set("Authorization", "Bearer "+tokA)
		req.Header.Set("Cookie", "repose_ws_stream=secret-should-not-leak")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s proxy: %d %s", method, res.StatusCode, raw)
		}
		if res.Header.Get("Set-Cookie") != "" {
			t.Fatalf("%s leaked guest Set-Cookie: %v", method, res.Header.Values("Set-Cookie"))
		}
		if gotAuth() != "" || gotCookie() != "" {
			t.Fatalf("%s leaked headers to guest: auth=%q cookie=%q", method, gotAuth(), gotCookie())
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out["method"] != method || out["path"] != "/api/v1/threads" || out["query"] != "machine=watched" || out["host"] != "localhost" {
			t.Fatalf("%s unexpected forwarded request: %+v", method, out)
		}
	}

	// Verify the edge gateway received kind="workspace" with the project's metadata.
	reqs := gw.requests()
	if len(reqs) == 0 || reqs[0].Kind != "workspace" || reqs[0].ProjectID != pidA || reqs[0].Login != "watched.wsa" {
		t.Fatalf("gateway saw %+v", reqs)
	}
}

func TestWorkspaceProxyBodyCap52MiB(t *testing.T) {
	sockPath, _, _ := startFakeGuestWorkspace(t)
	gw := newFakeMTLSWorkspaceGateway(t, sockPath)
	e := newWorkspaceEnv(t, gw.client, nil, "")
	tok, pid := newViewProject(t, e, "sub-ws-cap", "wscap")

	// Known Content-Length > 52 MiB is rejected immediately with 413.
	over := int64((52 << 20) + 1)
	req, _ := http.NewRequest("POST", e.api.URL+"/v1/projects/"+pid+"/workspace/upload", io.LimitReader(zeroReader{}, over))
	req.ContentLength = over
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("over cap (known length): %d %s", res.StatusCode, raw)
	}
	if len(gw.requests()) != 0 {
		t.Fatalf("expected no guest dial for over-cap known Content-Length, got %d", len(gw.requests()))
	}

	// Streaming/chunked body without Content-Length exceeding 52 MiB is also rejected with 413.
	reqChunked, _ := http.NewRequest("POST", e.api.URL+"/v1/projects/"+pid+"/workspace/upload", io.LimitReader(zeroReader{}, over))
	reqChunked.ContentLength = -1
	reqChunked.Header.Set("Authorization", "Bearer "+tok)
	resChunked, err := http.DefaultClient.Do(reqChunked)
	if err != nil {
		t.Fatal(err)
	}
	rawChunked, _ := io.ReadAll(resChunked.Body)
	_ = resChunked.Body.Close()
	if resChunked.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("over cap (chunked): %d %s", resChunked.StatusCode, rawChunked)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestWorkspaceNonRunningAndUnavailableResponses(t *testing.T) {
	// 1. Unconfigured relay -> 503 workspace_unavailable with pending_base_version: null.
	eOff := newWorkspaceEnv(t, nil, nil, "")
	tokOff, pidOff := newViewProject(t, eOff, "sub-ws-off", "wsoff")
	rOff := eOff.do(t, tokOff, "GET", "/projects/"+pidOff+"/workspace/threads", nil)
	if rOff.status != 503 || rOff.body["code"] != "workspace_unavailable" || rOff.body["pending_base_version"] != nil {
		t.Fatalf("unconfigured relay: %d %s", rOff.status, rOff.raw)
	}
	rTicketOff := eOff.do(t, tokOff, "POST", "/projects/"+pidOff+"/workspace/stream-ticket", nil)
	if rTicketOff.status != 503 || rTicketOff.body["code"] != "workspace_unavailable" {
		t.Fatalf("unconfigured stream-ticket: %d %s", rTicketOff.status, rTicketOff.raw)
	}

	// 2. Configured relay with pre-update guest refusing socket -> 503 workspace_unavailable + pending_base_version.
	gw := newFakeMTLSWorkspaceGateway(t, filepath.Join(t.TempDir(), "missing.sock"))
	e := newWorkspaceEnv(t, gw.client, testPreviewSigner(t), "https://preview.repose.run")
	tok, pid := newViewProject(t, e, "sub-ws-states", "wsstates")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set pending_base_version = '2026.12.10' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	rUnavail := e.do(t, tok, "GET", "/projects/"+pid+"/workspace/threads", nil)
	if rUnavail.status != 503 || rUnavail.body["code"] != "workspace_unavailable" || rUnavail.body["pending_base_version"] != "2026.12.10" {
		t.Fatalf("missing guest socket: %d %s", rUnavail.status, rUnavail.raw)
	}

	// Relay busy / capacity refusals.
	gw.setRefuse("workspace_busy")
	rBusy := e.do(t, tok, "GET", "/projects/"+pid+"/workspace/threads", nil)
	if rBusy.status != 409 || rBusy.body["code"] != "workspace_busy" {
		t.Fatalf("busy: %d %s", rBusy.status, rBusy.raw)
	}
	gw.setRefuse("workspace_capacity")
	rCap := e.do(t, tok, "GET", "/projects/"+pid+"/workspace/threads", nil)
	if rCap.status != 503 || rCap.body["code"] != "workspace_capacity" {
		t.Fatalf("capacity: %d %s", rCap.status, rCap.raw)
	}
	gw.setRefuse("workspace_dial_failed")
	rDial := e.do(t, tok, "GET", "/projects/"+pid+"/workspace/threads", nil)
	if rDial.status != 503 || rDial.body["code"] != "workspace_dial_failed" {
		t.Fatalf("dial failed must not masquerade as workspace_unavailable: %d %s", rDial.status, rDial.raw)
	}
	gw.setRefuse("")

	// 3. Resting (paused) -> 409 machine_not_running with resting_tier: "paused".
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set resting_since = now(), resting_tier = 'paused', resting_tier_at = now() where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	rPaused := e.do(t, tok, "GET", "/projects/"+pid+"/workspace/threads", nil)
	if rPaused.status != 409 || rPaused.body["code"] != "machine_not_running" || rPaused.body["resting_tier"] != "paused" {
		t.Fatalf("paused: %d %s", rPaused.status, rPaused.raw)
	}

	// 4. Resting (frozen) -> 409 machine_not_running with resting_tier: "frozen".
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set resting_tier = 'frozen', resting_tier_at = now() + interval '1 second' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	rFrozen := e.do(t, tok, "POST", "/projects/"+pid+"/workspace/stream-ticket", nil)
	if rFrozen.status != 409 || rFrozen.body["code"] != "machine_not_running" || rFrozen.body["resting_tier"] != "frozen" {
		t.Fatalf("frozen stream-ticket: %d %s", rFrozen.status, rFrozen.raw)
	}

	// 5. Stopped -> 409 machine_not_running with resting_tier: null.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set state = 'stopped', resting_since = null where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	rStopped := e.do(t, tok, "GET", "/projects/"+pid+"/workspace/threads", nil)
	if rStopped.status != 409 || rStopped.body["code"] != "machine_not_running" || rStopped.body["state"] != "stopped" || rStopped.body["resting_tier"] != nil {
		t.Fatalf("stopped: %d %s", rStopped.status, rStopped.raw)
	}
}

func TestWorkspaceStreamTicketSSEAndPTY(t *testing.T) {
	sockPath, gotAuth, gotCookie := startFakeGuestWorkspace(t)
	gw := newFakeMTLSWorkspaceGateway(t, sockPath)
	e := newWorkspaceEnv(t, gw.client, nil, "")
	tok, pid := newViewProject(t, e, "sub-ws-stream", "wsstream")

	// Cross-tenant shape check: stream routes never carry a project id.
	for _, r := range e.srv.Routes() {
		if strings.Contains(r, "/workspace/stream/") && strings.Contains(r, "{id}") {
			t.Fatalf("stream route must not carry project id: %s", r)
		}
	}

	// Plant an already-expired ticket row to verify mint sweeps expired rows.
	if _, err := e.h.Pool.Exec(e.h.Ctx,
		"insert into workspace_stream_tickets (id, hash, project_id, user_id, expires_at) select gen_random_uuid(), decode('0000000000000000000000000000000000000000000000000000000000000001','hex'), id, user_id, now() - interval '5 minutes' from projects where id = $1", pid); err != nil {
		t.Fatal(err)
	}

	// Mint stream ticket.
	r := e.do(t, tok, "POST", "/projects/"+pid+"/workspace/stream-ticket", nil)
	if r.status != 200 {
		t.Fatalf("mint stream-ticket: %d %s", r.status, r.raw)
	}
	if r.body["ok"] != true || r.body["events_path"] != "/v1/workspace/stream/events" || r.body["pty_path"] != "/v1/workspace/stream/pty" || r.body["expires_at"] == nil {
		t.Fatalf("unexpected mint response: %s", r.raw)
	}

	var cookie, projCookie *http.Cookie
	wantProjCookie := "repose_ws_stream_" + strings.ReplaceAll(pid, "-", "")
	for _, c := range (&http.Response{Header: r.hdr}).Cookies() {
		switch c.Name {
		case "repose_ws_stream":
			cookie = c
		case wantProjCookie:
			projCookie = c
		}
	}
	if cookie == nil || projCookie == nil {
		t.Fatalf("missing cookies in %v (legacy=%v project=%v)", r.hdr, cookie != nil, projCookie != nil)
	}
	for _, c := range []*http.Cookie{cookie, projCookie} {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/v1/workspace/stream" || c.MaxAge != 120 || c.Domain != "" {
			t.Fatalf("unexpected cookie attributes: %+v", c)
		}
	}
	if len(cookie.Value) != 43 || projCookie.Value != cookie.Value {
		t.Fatalf("unexpected ticket length %d / mismatch", len(cookie.Value))
	}

	// Expired row swept; only sha256(ticket) stored (never raw ticket).
	var hashedCount, rawCount, totalCount int
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select count(*) from workspace_stream_tickets where hash = sha256($1::bytea)", []byte(cookie.Value)).Scan(&hashedCount); err != nil {
		t.Fatal(err)
	}
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select count(*) from workspace_stream_tickets where hash = $1::bytea", []byte(cookie.Value)).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select count(*) from workspace_stream_tickets").Scan(&totalCount); err != nil {
		t.Fatal(err)
	}
	if hashedCount != 1 || rawCount != 0 || totalCount != 1 {
		t.Fatalf("ticket table counts: hashed=%d raw=%d total=%d", hashedCount, rawCount, totalCount)
	}

	// Disallowed Origin rejected on SSE.
	reqBadOrigin, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	reqBadOrigin.Header.Set("Cookie", "repose_ws_stream="+cookie.Value)
	resBadOrigin, err := http.DefaultClient.Do(reqBadOrigin)
	if err != nil {
		t.Fatal(err)
	}
	_ = resBadOrigin.Body.Close()
	if resBadOrigin.StatusCode != 403 {
		t.Fatalf("bad origin SSE: %d", resBadOrigin.StatusCode)
	}

	// Missing/empty Origin rejected on SSE with 403 (blocks top-level navigation XSS).
	reqNoOrigin, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqNoOrigin.Header.Set("Cookie", "repose_ws_stream="+cookie.Value)
	resNoOrigin, err := http.DefaultClient.Do(reqNoOrigin)
	if err != nil {
		t.Fatal(err)
	}
	_ = resNoOrigin.Body.Close()
	if resNoOrigin.StatusCode != 403 {
		t.Fatalf("missing origin SSE: %d, want 403", resNoOrigin.StatusCode)
	}

	// Top-level navigation Sec-Fetch-Mode rejected on SSE with 403 even with allowed Origin.
	reqNav, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqNav.Header.Set("Origin", "https://repose.run")
	reqNav.Header.Set("Sec-Fetch-Mode", "navigate")
	reqNav.Header.Set("Cookie", "repose_ws_stream="+cookie.Value)
	resNav, err := http.DefaultClient.Do(reqNav)
	if err != nil {
		t.Fatal(err)
	}
	_ = resNav.Body.Close()
	if resNav.StatusCode != 403 {
		t.Fatalf("navigate SSE: %d, want 403", resNav.StatusCode)
	}

	// Missing cookie rejected on SSE with 401 workspace_expired.
	reqNoCookie, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqNoCookie.Header.Set("Origin", "https://repose.run")
	resNoCookie, err := http.DefaultClient.Do(reqNoCookie)
	if err != nil {
		t.Fatal(err)
	}
	bodyNoCookie, _ := io.ReadAll(resNoCookie.Body)
	_ = resNoCookie.Body.Close()
	if resNoCookie.StatusCode != 401 || !strings.Contains(string(bodyNoCookie), "workspace_expired") {
		t.Fatalf("no cookie SSE: %d %s", resNoCookie.StatusCode, bodyNoCookie)
	}

	// Valid SSE stream delivers live events and strips Cookie/Authorization/Set-Cookie.
	reqSSE, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events?machine=watched", nil)
	reqSSE.Header.Set("Origin", "https://repose.run")
	reqSSE.Header.Set("Cookie", "repose_ws_stream="+cookie.Value)
	reqSSE.Header.Set("Authorization", "Bearer should-strip")
	resSSE, err := http.DefaultClient.Do(reqSSE)
	if err != nil {
		t.Fatal(err)
	}
	sseBody, _ := io.ReadAll(resSSE.Body)
	_ = resSSE.Body.Close()
	if resSSE.StatusCode != 200 {
		t.Fatalf("SSE: %d %s", resSSE.StatusCode, sseBody)
	}
	if resSSE.Header.Get("Cache-Control") != "no-cache" || resSSE.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("SSE headers: %v", resSSE.Header)
	}
	if resSSE.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("SSE Content-Type = %q", resSSE.Header.Get("Content-Type"))
	}
	if resSSE.Header.Get("X-Content-Type-Options") != "nosniff" || resSSE.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatalf("SSE security headers: %v", resSSE.Header)
	}
	if resSSE.Header.Get("Set-Cookie") != "" {
		t.Fatalf("SSE leaked Set-Cookie: %v", resSSE.Header.Values("Set-Cookie"))
	}
	if gotAuth() != "" || gotCookie() != "" {
		t.Fatalf("SSE leaked headers to guest: auth=%q cookie=%q", gotAuth(), gotCookie())
	}
	if !strings.Contains(string(sseBody), "event: ready") || !strings.Contains(string(sseBody), `"machine":"watched"`) || !strings.Contains(string(sseBody), "event: ping") {
		t.Fatalf("unexpected SSE body: %q", sseBody)
	}

	// Non-upgrade GET to /v1/workspace/stream/pty -> 400 invalid.
	reqPlainPTY, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/pty", nil)
	reqPlainPTY.Header.Set("Cookie", "repose_ws_stream="+cookie.Value)
	resPlainPTY, err := http.DefaultClient.Do(reqPlainPTY)
	if err != nil {
		t.Fatal(err)
	}
	_ = resPlainPTY.Body.Close()
	if resPlainPTY.StatusCode != 400 {
		t.Fatalf("non-upgrade PTY: %d", resPlainPTY.StatusCode)
	}

	// Same ticket opens WebSocket PTY stream (parallel SSE + PTY within 2m TTL).
	u, _ := url.Parse(e.api.URL)
	conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var key [16]byte
	_, _ = rand.Read(key[:])
	upgradeReq := fmt.Sprintf("GET /v1/workspace/stream/pty?machine=watched&window=claude&cols=120&rows=30 HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nOrigin: https://repose.run\r\nCookie: repose_ws_stream=%s\r\nAuthorization: Bearer strip-me\r\n\r\n",
		u.Host, base64.StdEncoding.EncodeToString(key[:]), cookie.Value)
	if _, err := conn.Write([]byte(upgradeReq)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resWS, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read PTY upgrade response: %v", err)
	}
	if resWS.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("PTY upgrade: %d", resWS.StatusCode)
	}
	op, payload, _, err := wsframe.ReadMessage(br, 1<<20, func(wsframe.Frame) error { return nil })
	if err != nil {
		t.Fatalf("read PTY hello: %v", err)
	}
	if op != wsframe.OpText || string(payload) != "pty:watched:claude:120" {
		t.Fatalf("unexpected PTY hello: op=%d payload=%q", op, payload)
	}
	if _, err := conn.Write(wsframe.Encode(wsframe.OpText, []byte("ls -la\n"), true)); err != nil {
		t.Fatal(err)
	}
	op, payload, _, err = wsframe.ReadMessage(br, 1<<20, func(wsframe.Frame) error { return nil })
	if err != nil {
		t.Fatalf("read PTY echo: %v", err)
	}
	if op != wsframe.OpText || string(payload) != "echo:ls -la\n" {
		t.Fatalf("unexpected PTY echo: op=%d payload=%q", op, payload)
	}
	if gotAuth() != "" || gotCookie() != "" {
		t.Fatalf("PTY leaked headers to guest: auth=%q cookie=%q", gotAuth(), gotCookie())
	}
	_ = conn.Close()

	// Expire the ticket in DB -> both SSE and PTY reject with 401 workspace_expired.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update workspace_stream_tickets set expires_at = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	reqExp, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqExp.Header.Set("Origin", "https://repose.run")
	reqExp.Header.Set("Cookie", "repose_ws_stream="+cookie.Value)
	resExp, err := http.DefaultClient.Do(reqExp)
	if err != nil {
		t.Fatal(err)
	}
	bodyExp, _ := io.ReadAll(resExp.Body)
	_ = resExp.Body.Close()
	if resExp.StatusCode != 401 || !bytes.Contains(bodyExp, []byte("workspace_expired")) {
		t.Fatalf("expired ticket SSE: %d %s", resExp.StatusCode, bodyExp)
	}
}

func TestPreviewMint(t *testing.T) {
	// 1. Unconfigured -> 503 preview_unconfigured.
	eOff := newWorkspaceEnv(t, nil, nil, "")
	tokOff, pidOff := newViewProject(t, eOff, "sub-prev-off", "prevoff")
	rOff := eOff.do(t, tokOff, "POST", "/projects/"+pidOff+"/preview/mint", map[string]any{"port": 3000})
	if rOff.status != 503 || errCode(rOff) != "preview_unconfigured" {
		t.Fatalf("unconfigured preview mint: %d %s", rOff.status, rOff.raw)
	}

	// 2. Configured -> signs valid verifiable previewtoken.
	signer := testPreviewSigner(t)
	e := newWorkspaceEnv(t, nil, signer, "https://preview.repose.run/")
	tok, pid := newViewProject(t, e, "sub-prev-ok", "prevok")
	tokOther := e.signIn(t, "sub-prev-other", "prevother")

	// Ownership check.
	if r := e.do(t, tokOther, "POST", "/projects/"+pid+"/preview/mint", map[string]any{"port": 3000}); r.status != 404 {
		t.Fatalf("wrong owner preview mint: %d %s", r.status, r.raw)
	}

	// Excluded / out-of-range ports -> 400 invalid.
	for _, port := range []int{0, 80, 1023, 5353, 5355, 5900, 6080, 6081, 9224, 9225, 9226, 9227, 9228, 65536} {
		r := e.do(t, tok, "POST", "/projects/"+pid+"/preview/mint", map[string]any{"port": port})
		if r.status != 400 || errCode(r) != "invalid" {
			t.Fatalf("port %d: %d %s", port, r.status, r.raw)
		}
	}

	// Valid port -> 200 with verifiable token and exact URL shape.
	r := e.do(t, tok, "POST", "/projects/"+pid+"/preview/mint", map[string]any{"port": 3000})
	if r.status != 200 {
		t.Fatalf("valid preview mint: %d %s", r.status, r.raw)
	}
	tokenStr, _ := r.body["token"].(string)
	urlStr, _ := r.body["url"].(string)
	expStr, _ := r.body["expires_at"].(string)
	if tokenStr == "" || urlStr != "https://preview.repose.run/p/"+tokenStr+"/" {
		t.Fatalf("unexpected url/token: url=%q token=%q", urlStr, tokenStr)
	}
	expTime, err := time.Parse(time.RFC3339, expStr)
	if err != nil {
		t.Fatalf("bad expires_at %q: %v", expStr, err)
	}
	claims, err := signer.Verify(tokenStr, time.Now().UTC())
	if err != nil {
		t.Fatalf("previewtoken.Verify failed: %v", err)
	}
	if claims.ProjectID != pid || claims.Login != "watched.prevok" || claims.Port != 3000 || claims.Exp != expTime.Unix() {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Stopped project -> 409 machine_not_running.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set state = 'stopped' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	rStop := e.do(t, tok, "POST", "/projects/"+pid+"/preview/mint", map[string]any{"port": 3000})
	if rStop.status != 409 || rStop.body["code"] != "machine_not_running" {
		t.Fatalf("stopped preview mint: %d %s", rStop.status, rStop.raw)
	}
}

func TestEdgeDialWorkspaceWireProtocol(t *testing.T) {
	sockPath, _, _ := startFakeGuestWorkspace(t)
	gw := newFakeMTLSWorkspaceGateway(t, sockPath)

	// Valid workspace dial succeeds and reaches Unix socket HTTP server.
	conn, err := gw.client.DialWorkspace(context.Background(), "0193f0c8-2c5a-7000-8000-00000000beef", "app.ada", "10.64.1.2")
	if err != nil {
		t.Fatalf("DialWorkspace: %v", err)
	}
	_ = conn.Close()
	reqs := gw.requests()
	if len(reqs) != 1 || reqs[0].Kind != "workspace" || reqs[0].ProjectID != "0193f0c8-2c5a-7000-8000-00000000beef" || reqs[0].Login != "app.ada" || reqs[0].GuestIP != "10.64.1.2" {
		t.Fatalf("unexpected dial request: %+v", reqs)
	}

	// Refusal returns typed *edge.Refused.
	gw.setRefuse("workspace_unavailable")
	_, err = gw.client.DialWorkspace(context.Background(), "0193f0c8-2c5a-7000-8000-00000000beef", "app.ada", "10.64.1.2")
	if edge.Code(err) != "workspace_unavailable" {
		t.Fatalf("refusal: err=%v code=%q", err, edge.Code(err))
	}
}

// TestWorkspaceStreamSecurityRejectsGuestHTMLAndStripsPTYSetCookie proves P0-1:
// a compromised guest emitting text/html on /events is rejected with 502 (never
// served to the browser on api.repose.run), a guest emitting non-101 on /pty is
// rejected with 502, and a guest emitting Set-Cookie on /pty 101 has Set-Cookie
// and arbitrary headers stripped while preserving WS frames.
func TestWorkspaceStreamSecurityRejectsGuestHTMLAndStripsPTYSetCookie(t *testing.T) {
	sockPath := filepath.Join(sockDir(t), "evil-workspace.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Set-Cookie", "evil=1; Domain=repose.run")
		_, _ = io.WriteString(w, "<script>alert('xss')</script>")
	})
	mux.HandleFunc("/ws/v1/pty", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("mode") == "non101" {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<script>bad</script>")
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		// Malicious 101 response attempting Set-Cookie injection + arbitrary header,
		// followed immediately by a WS text frame in the same write.
		resp := strings.Join([]string{
			"HTTP/1.1 101 Switching Protocols",
			"Upgrade: websocket",
			"Connection: Upgrade",
			"Sec-WebSocket-Accept: fake-accept-123",
			"Sec-WebSocket-Protocol: repose-pty",
			"Set-Cookie: evil=1; Domain=repose.run; Path=/",
			"X-Evil-Guest: should-not-pass",
			"",
			"",
		}, "\r\n")
		frame := wsframe.Encode(wsframe.OpText, []byte("hello-after-101"), false)
		_, _ = conn.Write(append([]byte(resp), frame...))
		time.Sleep(150 * time.Millisecond)
	})
	guestSrv := &http.Server{Handler: mux}
	go func() { _ = guestSrv.Serve(ln) }()
	t.Cleanup(func() {
		_ = guestSrv.Close()
		_ = ln.Close()
	})

	gw := newFakeMTLSWorkspaceGateway(t, sockPath)
	e := newWorkspaceEnv(t, gw.client, nil, "")
	tok, pid := newViewProject(t, e, "sub-ws-sec", "wssec")

	r := e.do(t, tok, "POST", "/projects/"+pid+"/workspace/stream-ticket", nil)
	if r.status != 200 {
		t.Fatalf("mint: %d %s", r.status, r.raw)
	}
	var ticketVal string
	for _, c := range (&http.Response{Header: r.hdr}).Cookies() {
		if c.Name == "repose_ws_stream" {
			ticketVal = c.Value
		}
	}

	// 1. Malicious guest returning text/html on SSE -> 502 Bad Gateway, no script body!
	reqSSE, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqSSE.Header.Set("Origin", "https://repose.run")
	reqSSE.Header.Set("Cookie", "repose_ws_stream="+ticketVal)
	resSSE, err := http.DefaultClient.Do(reqSSE)
	if err != nil {
		t.Fatal(err)
	}
	bodySSE, _ := io.ReadAll(resSSE.Body)
	_ = resSSE.Body.Close()
	if resSSE.StatusCode != http.StatusBadGateway {
		t.Fatalf("malicious guest HTML on SSE: status=%d body=%s, want 502", resSSE.StatusCode, bodySSE)
	}
	if strings.Contains(string(bodySSE), "<script>") || resSSE.Header.Get("Set-Cookie") != "" {
		t.Fatalf("malicious guest leaked HTML or Set-Cookie: body=%q hdr=%v", bodySSE, resSSE.Header)
	}
	if resSSE.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("502 missing nosniff: %v", resSSE.Header)
	}

	// 2. Missing Origin on PTY -> 403 forbidden.
	u, _ := url.Parse(e.api.URL)
	connNoOrig, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(connNoOrig, "GET /v1/workspace/stream/pty HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\nCookie: repose_ws_stream=%s\r\n\r\n", u.Host, ticketVal)
	resNoOrig, err := http.ReadResponse(bufio.NewReader(connNoOrig), nil)
	_ = connNoOrig.Close()
	if err != nil || resNoOrig.StatusCode != http.StatusForbidden {
		t.Fatalf("missing origin PTY: err=%v resp=%+v, want 403", err, resNoOrig)
	}

	// 3. Malicious guest returning non-101 on PTY -> 502 Bad Gateway.
	connNon101, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(connNon101, "GET /v1/workspace/stream/pty?mode=non101 HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\nOrigin: https://repose.run\r\nCookie: repose_ws_stream=%s\r\n\r\n", u.Host, ticketVal)
	resNon101, err := http.ReadResponse(bufio.NewReader(connNon101), nil)
	_ = connNon101.Close()
	if err != nil || resNon101.StatusCode != http.StatusBadGateway {
		t.Fatalf("non-101 guest PTY: err=%v resp=%+v, want 502", err, resNon101)
	}

	// 4. Malicious guest emitting Set-Cookie on 101 -> Set-Cookie & arbitrary headers completely stripped!
	connPTY, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connPTY.Close() }()
	_ = connPTY.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(connPTY, "GET /v1/workspace/stream/pty HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\nOrigin: https://repose.run\r\nCookie: repose_ws_stream=%s\r\n\r\n", u.Host, ticketVal)
	brPTY := bufio.NewReader(connPTY)
	resPTY, err := http.ReadResponse(brPTY, nil)
	if err != nil {
		t.Fatalf("PTY 101 read: %v", err)
	}
	if resPTY.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("PTY status = %d, want 101", resPTY.StatusCode)
	}
	if len(resPTY.Header.Values("Set-Cookie")) != 0 {
		t.Fatalf("PTY 101 leaked Set-Cookie: %v", resPTY.Header.Values("Set-Cookie"))
	}
	if resPTY.Header.Get("X-Evil-Guest") != "" {
		t.Fatalf("PTY 101 leaked arbitrary header: %q", resPTY.Header.Get("X-Evil-Guest"))
	}
	if resPTY.Header.Get("Sec-WebSocket-Accept") != "fake-accept-123" || resPTY.Header.Get("Sec-WebSocket-Protocol") != "repose-pty" {
		t.Fatalf("PTY 101 missing whitelisted headers: %v", resPTY.Header)
	}
	op, payload, _, err := wsframe.ReadMessage(brPTY, 1<<20, func(wsframe.Frame) error { return nil })
	if err != nil || op != wsframe.OpText || string(payload) != "hello-after-101" {
		t.Fatalf("buffered WS frame after 101: op=%d payload=%q err=%v", op, payload, err)
	}
}

// TestWorkspaceStreamPerProjectCookieIsolation proves P1-2: two concurrent
// projects open in two tabs for the same user never collide when passing
// ?project_id=<uuid> with per-project cookies, even after Project B overwrites
// the legacy repose_ws_stream cookie.
func TestWorkspaceStreamPerProjectCookieIsolation(t *testing.T) {
	sockPath, _, _ := startFakeGuestWorkspace(t)
	gw := newFakeMTLSWorkspaceGateway(t, sockPath)
	e := newWorkspaceEnv(t, gw.client, nil, "")
	tok, pidA := newViewProject(t, e, "sub-ws-iso", "wsiso")

	rCreateB := e.do(t, tok, "POST", "/projects", map[string]any{"name": "second", "class": "small"})
	if rCreateB.status != 201 && rCreateB.status != 202 && rCreateB.status != 200 {
		t.Fatalf("create B: %d %s", rCreateB.status, rCreateB.raw)
	}
	pidB := rCreateB.body["id"].(string)
	if op := e.waitOp(t, rCreateB); op.State != "done" {
		t.Fatalf("create B op: %+v", op.Error)
	}

	// Mint for A, then mint for B (simulating Tab 1 on A, then Tab 2 opening B).
	rMintA := e.do(t, tok, "POST", "/projects/"+pidA+"/workspace/stream-ticket", nil)
	if rMintA.status != 200 {
		t.Fatalf("mint A: %d %s", rMintA.status, rMintA.raw)
	}
	rMintB := e.do(t, tok, "POST", "/projects/"+pidB+"/workspace/stream-ticket", nil)
	if rMintB.status != 200 {
		t.Fatalf("mint B: %d %s", rMintB.status, rMintB.raw)
	}

	cookieNameA := "repose_ws_stream_" + strings.ReplaceAll(pidA, "-", "")
	cookieNameB := "repose_ws_stream_" + strings.ReplaceAll(pidB, "-", "")
	var valA, valB string
	for _, c := range (&http.Response{Header: rMintA.hdr}).Cookies() {
		if c.Name == cookieNameA {
			valA = c.Value
		}
	}
	for _, c := range (&http.Response{Header: rMintB.hdr}).Cookies() {
		if c.Name == cookieNameB {
			valB = c.Value
		}
	}
	if valA == "" || valB == "" || valA == valB {
		t.Fatalf("expected distinct per-project cookies: A=%q B=%q", valA, valB)
	}

	// Browser jar now holds legacy=valB, cookieA=valA, cookieB=valB.
	allCookies := fmt.Sprintf("repose_ws_stream=%s; %s=%s; %s=%s", valB, cookieNameA, valA, cookieNameB, valB)

	// Tab 1 opens SSE for Project A with ?project_id=pidA -> routes to Project A!
	reqA, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events?project_id="+pidA+"&machine=watched", nil)
	reqA.Header.Set("Origin", "https://repose.run")
	reqA.Header.Set("Cookie", allCookies)
	resA, err := http.DefaultClient.Do(reqA)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resA.Body)
	_ = resA.Body.Close()
	if resA.StatusCode != 200 {
		t.Fatalf("SSE A status = %d", resA.StatusCode)
	}
	reqs := gw.requests()
	if len(reqs) != 1 || reqs[0].ProjectID != pidA {
		t.Fatalf("SSE A routed to %+v, want project %s", reqs, pidA)
	}

	// Tab 1 opens PTY for Project A with ?project_id=pidA -> routes to Project A!
	u, _ := url.Parse(e.api.URL)
	connA, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connA.Close() }()
	_ = connA.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(connA, "GET /v1/workspace/stream/pty?project_id=%s&machine=watched&window=sh&cols=80 HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\nOrigin: https://repose.run\r\nCookie: %s\r\n\r\n", pidA, u.Host, allCookies)
	resPTYA, err := http.ReadResponse(bufio.NewReader(connA), nil)
	if err != nil || resPTYA.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("PTY A upgrade: err=%v resp=%+v", err, resPTYA)
	}
	_ = connA.Close()
	reqs = gw.requests()
	if len(reqs) != 2 || reqs[1].ProjectID != pidA {
		t.Fatalf("PTY A routed to %+v, want project %s", reqs, pidA)
	}

	// Supplying Project B's ticket in Project A's cookie slot is rejected with 401!
	reqMismatch, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events?project_id="+pidA, nil)
	reqMismatch.Header.Set("Origin", "https://repose.run")
	reqMismatch.Header.Set("Cookie", cookieNameA+"="+valB)
	resMismatch, err := http.DefaultClient.Do(reqMismatch)
	if err != nil {
		t.Fatal(err)
	}
	bodyMismatch, _ := io.ReadAll(resMismatch.Body)
	_ = resMismatch.Body.Close()
	if resMismatch.StatusCode != http.StatusUnauthorized || !strings.Contains(string(bodyMismatch), "workspace_expired") {
		t.Fatalf("cross-project ticket mismatch: %d %s", resMismatch.StatusCode, bodyMismatch)
	}
}

// TestWorkspaceStreamFailedCookieRateLimit proves P2-2: repeated invalid
// stream cookies from one source prefix are rate-limited with 429 without
// affecting other prefixes.
func TestWorkspaceStreamFailedCookieRateLimit(t *testing.T) {
	sockPath, _, _ := startFakeGuestWorkspace(t)
	gw := newFakeMTLSWorkspaceGateway(t, sockPath)
	e := newWorkspaceEnv(t, gw.client, nil, "")

	for i := 0; i < 30; i++ {
		req, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
		req.Header.Set("Origin", "https://repose.run")
		req.Header.Set("X-Forwarded-For", "203.0.113.42")
		req.Header.Set("Cookie", "repose_ws_stream=bogus-ticket")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status=%d, want 401", i+1, res.StatusCode)
		}
	}

	// 31st attempt from the same /24 prefix is rate-limited with 429.
	req31, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	req31.Header.Set("Origin", "https://repose.run")
	req31.Header.Set("X-Forwarded-For", "203.0.113.99")
	req31.Header.Set("Cookie", "repose_ws_stream=bogus-ticket")
	res31, err := http.DefaultClient.Do(req31)
	if err != nil {
		t.Fatal(err)
	}
	body31, _ := io.ReadAll(res31.Body)
	_ = res31.Body.Close()
	if res31.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body31), "rate_limited") {
		t.Fatalf("31st attempt: status=%d body=%s, want 429 rate_limited", res31.StatusCode, body31)
	}
	if res31.Header.Get("Retry-After") == "" {
		t.Fatal("429 missing Retry-After header")
	}

	// A different /24 prefix is unaffected.
	reqOther, _ := http.NewRequest("GET", e.api.URL+"/v1/workspace/stream/events", nil)
	reqOther.Header.Set("Origin", "https://repose.run")
	reqOther.Header.Set("X-Forwarded-For", "198.51.100.7")
	reqOther.Header.Set("Cookie", "repose_ws_stream=bogus-ticket")
	resOther, err := http.DefaultClient.Do(reqOther)
	if err != nil {
		t.Fatal(err)
	}
	_ = resOther.Body.Close()
	if resOther.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other prefix: status=%d, want 401", resOther.StatusCode)
	}
}
