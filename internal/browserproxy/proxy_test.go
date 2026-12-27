package browserproxy

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

func TestRewriteDebuggerURLs(t *testing.T) {
	in := `{"Browser":"Chrome/159","webSocketDebuggerUrl":"ws://127.0.0.1:9225/devtools/browser/abc-123"}`
	got := string(rewriteDebuggerURLs([]byte(in), "127.0.0.1:9224"))
	if !strings.Contains(got, `"ws://127.0.0.1:9224/devtools/browser/abc-123"`) {
		t.Fatalf("unexpected rewrite: %s", got)
	}

	listIn := `[{"id":"T1","type":"page","webSocketDebuggerUrl":"ws://127.0.0.1:9225/devtools/page/T1"}]`
	listGot := string(rewriteDebuggerURLs([]byte(listIn), "localhost:9224"))
	if !strings.Contains(listGot, `"ws://localhost:9224/devtools/page/T1"`) {
		t.Fatalf("unexpected list rewrite: %s", listGot)
	}

	for _, p := range []string{"/json", "/json/", "/json/list", "/json/list/", "/json/version", "/json/version/", "/json/new"} {
		if !shouldRewriteJSON(p) {
			t.Errorf("shouldRewriteJSON(%q) = false, want true", p)
		}
	}
	if shouldRewriteJSON("/json/protocol") {
		t.Errorf("shouldRewriteJSON(/json/protocol) = true, want false")
	}
}

// fakeChrome simulates Chromium's DevTools HTTP and WebSocket endpoints so
// unit tests can deterministically exercise tab isolation, races, popups,
// waitForDebuggerOnStart detaches, Browser.close, and disconnect cleanup.
type fakeChrome struct {
	srv *httptest.Server

	mu            sync.Mutex
	nextTargetSeq int
	nextSessSeq   int
	targets       []cdpTargetInfo
	conns         map[*fakeChromeConn]bool
	closedIDs     []string
	detachedSids  []string
	browserClosed bool
}

type fakeChromeConn struct {
	c        net.Conn
	w        *lockedWriter
	autoAtch bool
	discover bool
}

func newFakeChrome(t *testing.T, initial ...cdpTargetInfo) *fakeChrome {
	t.Helper()
	fc := &fakeChrome{
		targets: append([]cdpTargetInfo(nil), initial...),
		conns:   map[*fakeChromeConn]bool{},
	}
	fc.srv = httptest.NewServer(http.HandlerFunc(fc.handle))
	t.Cleanup(fc.srv.Close)
	return fc
}

func (fc *fakeChrome) addr() string {
	return strings.TrimPrefix(fc.srv.URL, "http://")
}

func (fc *fakeChrome) handle(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		if strings.HasPrefix(r.URL.Path, "/devtools/page/") {
			c, brw, err := wsframe.Accept(w, r)
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
			for {
				op, payload, _, err := wsframe.ReadMessage(brw.Reader, 1<<20, nil)
				if err != nil {
					return
				}
				if op == wsframe.OpText {
					// Echo page-level command result back.
					var req struct {
						ID json.RawMessage `json:"id"`
					}
					_ = json.Unmarshal(payload, &req)
					resp := fmt.Sprintf(`{"id":%s,"result":{"pagePath":%q}}`, string(req.ID), r.URL.Path)
					_ = wsframe.WriteUnmasked(c, wsframe.OpText, []byte(resp))
				}
			}
		}

		c, brw, err := wsframe.Accept(w, r)
		if err != nil {
			return
		}
		conn := &fakeChromeConn{c: c, w: &lockedWriter{w: c}}
		fc.mu.Lock()
		fc.conns[conn] = true
		fc.mu.Unlock()
		defer func() {
			fc.mu.Lock()
			delete(fc.conns, conn)
			fc.mu.Unlock()
			_ = c.Close()
		}()
		fc.serveBrowserWS(conn, brw.Reader)
		return
	}

	p := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case p == "/json/version":
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"Browser":"FakeChrome/1","webSocketDebuggerUrl":"ws://%s/devtools/browser/root"}`, fc.addr())
	case p == "/json" || p == "/json/list":
		fc.mu.Lock()
		list := make([]map[string]any, 0, len(fc.targets))
		for _, ti := range fc.targets {
			list = append(list, map[string]any{
				"id":                   ti.TargetID,
				"type":                 ti.Type,
				"url":                  ti.URL,
				"webSocketDebuggerUrl": fmt.Sprintf("ws://%s/devtools/page/%s", fc.addr(), ti.TargetID),
			})
		}
		fc.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	case strings.HasPrefix(p, "/json/close/"):
		id := strings.TrimPrefix(p, "/json/close/")
		fc.mu.Lock()
		fc.closedIDs = append(fc.closedIDs, id)
		out := fc.targets[:0]
		for _, ti := range fc.targets {
			if ti.TargetID != id {
				out = append(out, ti)
			}
		}
		fc.targets = out
		fc.mu.Unlock()
		fc.broadcastEvent("Target.targetDestroyed", map[string]any{"targetId": id})
		_, _ = w.Write([]byte("Target is closing"))
	default:
		http.NotFound(w, r)
	}
}

func (fc *fakeChrome) broadcastEvent(method string, params any) {
	msg, _ := json.Marshal(map[string]any{"method": method, "params": params})
	fc.mu.Lock()
	conns := make([]*fakeChromeConn, 0, len(fc.conns))
	for c := range fc.conns {
		conns = append(conns, c)
	}
	fc.mu.Unlock()
	for _, c := range conns {
		_ = c.w.writeUnmasked(wsframe.OpText, msg)
	}
}

func (fc *fakeChrome) emitPopup(openerID, url string) cdpTargetInfo {
	fc.mu.Lock()
	fc.nextTargetSeq++
	ti := cdpTargetInfo{
		TargetID: fmt.Sprintf("T-popup-%d", fc.nextTargetSeq),
		Type:     "page",
		URL:      url,
		OpenerID: openerID,
	}
	fc.targets = append(fc.targets, ti)
	conns := make([]*fakeChromeConn, 0, len(fc.conns))
	for c := range fc.conns {
		conns = append(conns, c)
	}
	fc.mu.Unlock()

	for _, c := range conns {
		if c.discover {
			ev, _ := json.Marshal(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": ti}})
			_ = c.w.writeUnmasked(wsframe.OpText, ev)
		}
		if c.autoAtch {
			fc.mu.Lock()
			fc.nextSessSeq++
			sid := fmt.Sprintf("S-%d", fc.nextSessSeq)
			fc.mu.Unlock()
			ev, _ := json.Marshal(map[string]any{
				"method": "Target.attachedToTarget",
				"params": map[string]any{"sessionId": sid, "targetInfo": ti, "waitingForDebugger": true},
			})
			_ = c.w.writeUnmasked(wsframe.OpText, ev)
		}
	}
	return ti
}

func (fc *fakeChrome) serveBrowserWS(conn *fakeChromeConn, br *bufio.Reader) {
	for {
		op, payload, _, err := wsframe.ReadMessage(br, 1<<20, nil)
		if err != nil {
			return
		}
		if op != wsframe.OpText {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if json.Unmarshal(payload, &req) != nil {
			continue
		}
		switch req.Method {
		case "Target.getTargets":
			fc.mu.Lock()
			ts := append([]cdpTargetInfo(nil), fc.targets...)
			fc.mu.Unlock()
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"targetInfos": ts}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)

		case "Target.createTarget":
			u, _ := req.Params["url"].(string)
			fc.mu.Lock()
			fc.nextTargetSeq++
			ti := cdpTargetInfo{
				TargetID: fmt.Sprintf("T-new-%d", fc.nextTargetSeq),
				Type:     "page",
				URL:      u,
			}
			fc.targets = append(fc.targets, ti)
			conns := make([]*fakeChromeConn, 0, len(fc.conns))
			for c := range fc.conns {
				conns = append(conns, c)
			}
			fc.mu.Unlock()

			// Emit async Target.targetCreated / Target.attachedToTarget BEFORE
			// sending the RPC response, matching real Chromium's race order!
			for _, other := range conns {
				if other.discover {
					ev, _ := json.Marshal(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": ti}})
					_ = other.w.writeUnmasked(wsframe.OpText, ev)
				}
				if other.autoAtch {
					fc.mu.Lock()
					fc.nextSessSeq++
					sid := fmt.Sprintf("S-%d", fc.nextSessSeq)
					fc.mu.Unlock()
					ev, _ := json.Marshal(map[string]any{
						"method": "Target.attachedToTarget",
						"params": map[string]any{"sessionId": sid, "targetInfo": ti, "waitingForDebugger": true},
					})
					_ = other.w.writeUnmasked(wsframe.OpText, ev)
				}
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"targetId": ti.TargetID}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)

		case "Target.setDiscoverTargets":
			conn.discover = true
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)

		case "Target.setAutoAttach":
			conn.autoAtch = true
			fc.mu.Lock()
			ts := append([]cdpTargetInfo(nil), fc.targets...)
			fc.mu.Unlock()
			for _, ti := range ts {
				fc.mu.Lock()
				fc.nextSessSeq++
				sid := fmt.Sprintf("S-%d", fc.nextSessSeq)
				fc.mu.Unlock()
				ev, _ := json.Marshal(map[string]any{
					"method": "Target.attachedToTarget",
					"params": map[string]any{"sessionId": sid, "targetInfo": ti, "waitingForDebugger": false},
				})
				_ = conn.w.writeUnmasked(wsframe.OpText, ev)
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)

		case "Target.detachFromTarget":
			sid, _ := req.Params["sessionId"].(string)
			fc.mu.Lock()
			fc.detachedSids = append(fc.detachedSids, sid)
			fc.mu.Unlock()
			ev, _ := json.Marshal(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": sid}})
			_ = conn.w.writeUnmasked(wsframe.OpText, ev)
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)

		case "Browser.close":
			fc.mu.Lock()
			fc.browserClosed = true
			fc.mu.Unlock()
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)

		default:
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			_ = conn.w.writeUnmasked(wsframe.OpText, resp)
		}
	}
}

type testCDPClient struct {
	c      net.Conn
	br     *bufio.Reader
	nextID int
	events []map[string]any
}

func dialTestCDP(t *testing.T, addr, path string) *testCDPClient {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	key := base64.StdEncoding.EncodeToString(nonce[:])
	_, err = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, addr, key)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReaderSize(c, 64<<10)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade status %d", resp.StatusCode)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &testCDPClient{c: c, br: br}
}

func (tc *testCDPClient) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	tc.nextID++
	id := tc.nextID
	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, _ := json.Marshal(req)
	if _, err := tc.c.Write(wsframe.Encode(wsframe.OpText, b, true)); err != nil {
		t.Fatalf("write %s: %v", method, err)
	}
	_ = tc.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	defer func() { _ = tc.c.SetReadDeadline(time.Time{}) }()
	for {
		op, payload, _, err := wsframe.ReadMessage(tc.br, 1<<20, nil)
		if err != nil {
			t.Fatalf("read %s: %v", method, err)
		}
		if op != wsframe.OpText {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(payload, &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if rawID, ok := m["id"].(float64); ok && int(rawID) == id {
			return m
		}
		tc.events = append(tc.events, m)
	}
}

func TestConcurrentTabIsolationAndCleanup(t *testing.T) {
	fc := newFakeChrome(t, cdpTargetInfo{TargetID: "T0", Type: "page", URL: "about:blank"})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(fc.addr(), 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()
	proxyAddr := ln.Addr().String()

	// 1. Client A connects alone -> adopts T0.
	cA := dialTestCDP(t, proxyAddr, "/devtools/browser/root")
	cA.call(t, "Target.setDiscoverTargets", map[string]any{"discover": true})
	cA.call(t, "Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true})
	resA := cA.call(t, "Target.getTargets", nil)
	idsA := extractTargetIDs(t, resA)
	if len(idsA) != 1 || idsA[0] != "T0" {
		t.Fatalf("client A initial targets = %v, want [T0]", idsA)
	}

	// 2. Client B connects concurrently -> T0 is owned by A, so proxy creates T-new-1 for B.
	cB := dialTestCDP(t, proxyAddr, "/devtools/browser/root")
	cB.call(t, "Target.setDiscoverTargets", map[string]any{"discover": true})
	cB.call(t, "Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true})
	resB := cB.call(t, "Target.getTargets", nil)
	idsB := extractTargetIDs(t, resB)
	if len(idsB) != 1 || idsB[0] == "T0" {
		t.Fatalf("client B initial targets = %v, want 1 isolated tab != T0", idsB)
	}
	tabB := idsB[0]

	// Verify A still sees ONLY T0 (B's auto-created tab was hidden + detached).
	idsA2 := extractTargetIDs(t, cA.call(t, "Target.getTargets", nil))
	if len(idsA2) != 1 || idsA2[0] != "T0" {
		t.Fatalf("client A sees B's tab: %v", idsA2)
	}

	// 3. Client B tries to touch A's tab T0 -> refused.
	for _, method := range []string{"Target.attachToTarget", "Target.activateTarget", "Target.closeTarget", "Target.getTargetInfo"} {
		resp := cB.call(t, method, map[string]any{"targetId": "T0"})
		if resp["error"] == nil {
			t.Errorf("client B %s(T0) succeeded, want error", method)
		}
	}

	// 4. Client A opens a new tab explicitly -> visible to A, hidden from B.
	createRes := cA.call(t, "Target.createTarget", map[string]any{"url": "https://a.test"})
	tabA2 := createRes["result"].(map[string]any)["targetId"].(string)
	if ids := extractTargetIDs(t, cB.call(t, "Target.getTargets", nil)); len(ids) != 1 || ids[0] != tabB {
		t.Fatalf("client B saw A's created tab %s: %v", tabA2, ids)
	}

	// 5. Popup opened from T0 -> inherited by A, hidden from B.
	pop := fc.emitPopup("T0", "https://a.test/popup")
	idsA3 := extractTargetIDs(t, cA.call(t, "Target.getTargets", nil))
	if !contains(idsA3, pop.TargetID) {
		t.Fatalf("client A did not inherit popup %s: %v", pop.TargetID, idsA3)
	}
	idsB3 := extractTargetIDs(t, cB.call(t, "Target.getTargets", nil))
	if contains(idsB3, pop.TargetID) {
		t.Fatalf("client B saw A's popup %s: %v", pop.TargetID, idsB3)
	}

	// 6. Browser.close while >1 client connected is absorbed, never kills Chrome.
	closeResp := cB.call(t, "Browser.close", nil)
	if closeResp["error"] != nil {
		t.Fatalf("Browser.close returned error: %v", closeResp)
	}
	fc.mu.Lock()
	bc := fc.browserClosed
	detachedCount := len(fc.detachedSids)
	fc.mu.Unlock()
	if bc {
		t.Fatal("Browser.close reached Chrome while another client was connected")
	}
	if detachedCount == 0 {
		t.Fatal("expected proxy to inject Target.detachFromTarget for hidden auto-attached targets")
	}

	// 7. Workspace HTTP /json sees ALL tabs (unfiltered) with rewritten WS URL.
	httpResp, err := http.Get("http://" + proxyAddr + "/json")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if !strings.Contains(string(body), proxyAddr) || strings.Contains(string(body), fc.addr()) {
		t.Fatalf("/json did not rewrite debugger URLs: %s", body)
	}
	if !strings.Contains(string(body), `"T0"`) || !strings.Contains(string(body), `"`+tabB+`"`) {
		t.Fatalf("/json missing tabs: %s", body)
	}

	// 8. Per-page WebSocket (/devtools/page/T0) passes straight through.
	pageClient := dialTestCDP(t, proxyAddr, "/devtools/page/T0")
	pageResp := pageClient.call(t, "Page.captureScreenshot", nil)
	if pageResp["result"].(map[string]any)["pagePath"] != "/devtools/page/T0" {
		t.Fatalf("unexpected page passthrough response: %v", pageResp)
	}

	// 9. Disconnect Client B (whose auto-created tabB is still about:blank) -> tabB is closed.
	_ = cB.c.Close()
	deadline := time.Now().Add(2 * time.Second)
	closed := false
	for time.Now().Before(deadline) {
		fc.mu.Lock()
		closed = contains(fc.closedIDs, tabB)
		fc.mu.Unlock()
		if closed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !closed {
		t.Fatalf("expected unused auto-created blank tab %s to be closed on disconnect", tabB)
	}
}

func TestTabWrapperTargetsStayIsolated(t *testing.T) {
	// Simulate Chromium emitting both "page" and "tab" wrapper targets (as
	// Puppeteer / chrome-devtools-mcp requests).
	fc := newFakeChrome(t,
		cdpTargetInfo{TargetID: "P0", Type: "page", URL: "https://a.test"},
		cdpTargetInfo{TargetID: "TAB0", Type: "tab", URL: "https://a.test"},
	)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(fc.addr(), 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()
	proxyAddr := ln.Addr().String()

	// Client A adopts both P0 and TAB0.
	cA := dialTestCDP(t, proxyAddr, "/devtools/browser/root")
	// Client B connects concurrently -> must NOT see P0 or TAB0.
	cB := dialTestCDP(t, proxyAddr, "/devtools/browser/root")
	resB := cB.call(t, "Target.getTargets", nil)
	infos := resB["result"].(map[string]any)["targetInfos"].([]any)
	for _, raw := range infos {
		m := raw.(map[string]any)
		if m["targetId"] == "P0" || m["targetId"] == "TAB0" {
			t.Fatalf("client B saw client A's target: %v", m)
		}
	}
	_ = cA
}

func TestOpenerFrameIDInheritance(t *testing.T) {
	fc := newFakeChrome(t, cdpTargetInfo{TargetID: "T0", Type: "page", URL: "https://a.test"})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(fc.addr(), 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()
	proxyAddr := ln.Addr().String()

	cA := dialTestCDP(t, proxyAddr, "/devtools/browser/root")
	cB := dialTestCDP(t, proxyAddr, "/devtools/browser/root")

	// Simulate an implicit-noopener <a target="_blank"> popup with empty
	// openerId and populated openerFrameId == "T0".
	fc.mu.Lock()
	fc.targets = append(fc.targets, cdpTargetInfo{
		TargetID:      "T-blank-pop",
		Type:          "page",
		URL:           "https://a.test/newtab",
		OpenerFrameID: "T0",
	})
	fc.mu.Unlock()

	idsA := extractTargetIDs(t, cA.call(t, "Target.getTargets", nil))
	idsB := extractTargetIDs(t, cB.call(t, "Target.getTargets", nil))
	if !contains(idsA, "T-blank-pop") {
		t.Fatalf("client A did not inherit openerFrameId popup: %v", idsA)
	}
	if contains(idsB, "T-blank-pop") {
		t.Fatalf("client B saw client A's openerFrameId popup: %v", idsB)
	}
}

func TestIdleTimeoutExitsCleanly(t *testing.T) {
	fc := newFakeChrome(t, cdpTargetInfo{TargetID: "T0", Type: "page", URL: "about:blank"})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(fc.addr(), 80*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), ln) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned error on idle exit: %v", err)
		}
	case <-time.After(2 * time.Second):
		srv.Close()
		t.Fatal("Serve did not exit after idleTimeout")
	}
}

func extractTargetIDs(t *testing.T, resp map[string]any) []string {
	t.Helper()
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing result: %v", resp)
	}
	infos, ok := res["targetInfos"].([]any)
	if !ok {
		t.Fatalf("missing targetInfos: %v", resp)
	}
	var out []string
	for _, raw := range infos {
		m := raw.(map[string]any)
		if m["type"] == "page" {
			out = append(out, m["targetId"].(string))
		}
	}
	return out
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
