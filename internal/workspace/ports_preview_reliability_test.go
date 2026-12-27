package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseHostPortAndLoopbackFilter(t *testing.T) {
	cases := []struct {
		addr     string
		wantHost string
		wantPort int
		wantOK   bool
		loopback bool
	}{
		{"127.0.0.1:3000", "127.0.0.1", 3000, true, true},
		{"127.0.0.1%lo:3000", "127.0.0.1", 3000, true, true},
		{"[::1]:5173", "::1", 5173, true, true},
		{"[::1%lo]:5173", "::1", 5173, true, true},
		{"0.0.0.0:8080", "0.0.0.0", 8080, true, true},
		{"[::]:4173", "::", 4173, true, true},
		{"*:9000", "*", 9000, true, true},
		{"127.0.0.53%lo:53", "127.0.0.53", 53, true, false},
		{"172.20.0.1:8080", "172.20.0.1", 8080, true, false},
		{"10.64.1.2:3000", "10.64.1.2", 3000, true, false},
	}
	for _, tc := range cases {
		h, p, ok := parseHostPort(tc.addr)
		if ok != tc.wantOK || h != tc.wantHost || p != tc.wantPort {
			t.Fatalf("parseHostPort(%q) = (%q, %d, %v), want (%q, %d, %v)", tc.addr, h, p, ok, tc.wantHost, tc.wantPort, tc.wantOK)
		}
		if got := isLoopbackOrWildcardHost(h); got != tc.loopback {
			t.Fatalf("isLoopbackOrWildcardHost(%q) = %v, want %v", h, got, tc.loopback)
		}
	}
}

func TestProbeCandidateHTTP_IPv6OnlyAndSlowAndStreaming(t *testing.T) {
	// 1. IPv6-only [::1] listener (matches Node.js/Vite default on Ubuntu 24.04).
	ln6, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	srv6 := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><title>IPv6 Blog</title><h1>Hi</h1>")
		}),
	}
	go func() { _ = srv6.Serve(ln6) }()
	defer func() { _ = srv6.Close() }()

	port6 := ln6.Addr().(*net.TCPAddr).Port
	cand6 := &portCandidate{
		port:  ListeningPort{Port: port6, Host: "::1"},
		hasV4: false,
		hasV6: true,
	}
	probeCandidateHTTP(context.Background(), cand6)
	if !cand6.port.HTTPOK || cand6.port.Title != "IPv6 Blog" {
		t.Fatalf("expected IPv6-only probe HTTPOK=true title='IPv6 Blog', got %+v", cand6.port)
	}

	// 2. Slow cold-boot server (700ms header latency — previously failed at 450ms).
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<title>Slow Next App</title>")
	}))
	defer slowSrv.Close()
	slowPort := slowSrv.Listener.Addr().(*net.TCPAddr).Port
	candSlow := &portCandidate{
		port:  ListeningPort{Port: slowPort, Host: "127.0.0.1"},
		hasV4: true,
	}
	probeCandidateHTTP(context.Background(), candSlow)
	if !candSlow.port.HTTPOK || candSlow.port.Title != "Slow Next App" {
		t.Fatalf("expected slow cold-boot probe HTTPOK=true title='Slow Next App', got %+v", candSlow.port)
	}

	// 3. Streaming SSE endpoint on / must not stall probeCandidateHTTP.
	streamDone := make(chan struct{})
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			_, _ = io.WriteString(w, ": open\n\n")
			f.Flush()
		}
		select {
		case <-streamDone:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(streamDone)
		streamSrv.Close()
	}()
	streamPort := streamSrv.Listener.Addr().(*net.TCPAddr).Port
	candStream := &portCandidate{
		port:  ListeningPort{Port: streamPort, Host: "127.0.0.1"},
		hasV4: true,
	}
	start := time.Now()
	probeCandidateHTTP(context.Background(), candStream)
	elapsed := time.Since(start)
	if !candStream.port.HTTPOK {
		t.Fatalf("expected streaming probe HTTPOK=true, got %+v", candStream.port)
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("streaming probe stalled for %v (should return immediately on text/event-stream)", elapsed)
	}
}

func TestPreviewServerIPv6FallbackAndLoopbackRedirect(t *testing.T) {
	ln6, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	port6 := ln6.Addr().(*net.TCPAddr).Port
	srv6 := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/go" {
				http.Redirect(w, r, fmt.Sprintf("http://localhost:%d/blog/hello", port6), http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<h1>IPv6 Preview OK</h1>")
		}),
	}
	go func() { _ = srv6.Serve(ln6) }()
	defer func() { _ = srv6.Close() }()

	ps := NewPreviewServer("http://127.0.0.1:4174", nil)
	minted, err := ps.Mint("kanali", port6)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}

	previewTS := httptest.NewServer(ps)
	defer previewTS.Close()

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(previewTS.URL + "/p/" + minted.Token + "/")
	if err != nil {
		t.Fatalf("GET preview root: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "IPv6 Preview OK") {
		t.Fatalf("unexpected IPv6 preview response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// Verify loopback Location header rewrite keeps redirect inside /p/<token>/.
	redir, err := client.Get(previewTS.URL + "/p/" + minted.Token + "/go")
	if err != nil {
		t.Fatalf("GET preview redirect: %v", err)
	}
	_ = redir.Body.Close()
	wantLoc := "/p/" + minted.Token + "/blog/hello"
	if gotLoc := redir.Header.Get("Location"); gotLoc != wantLoc {
		t.Fatalf("Location = %q, want %q", gotLoc, wantLoc)
	}

	// Verify resolveLoopbackPreviewURL picks [::1] for IPv6-only listeners.
	if gotURL := resolveLoopbackPreviewURL(context.Background(), port6); gotURL != fmt.Sprintf("http://[::1]:%d/", port6) {
		t.Fatalf("resolveLoopbackPreviewURL(%d) = %q, want [::1]", port6, gotURL)
	}
}

func TestHostedModeAllowsVitePreviewPort4173(t *testing.T) {
	hostedSrv := NewServer(Config{
		Mode:        "hosted",
		Addr:        "",
		PreviewAddr: "",
		Demo:        false,
	})
	defer hostedSrv.Close()

	if hostedSrv.isExcludedPort(4173) {
		t.Fatalf("hosted mode must allow port 4173 (vite preview default)")
	}
	if hostedSrv.isExcludedPort(4174) {
		t.Fatalf("hosted mode must allow port 4174 when no local preview listener is bound")
	}
	if err := hostedSrv.capturer.validatePreviewPort(4173); err != nil {
		t.Fatalf("hosted mode screenshot capturer should allow port 4173, got %v", err)
	}
	if !hostedSrv.isExcludedPort(9224) {
		t.Fatalf("platform port 9224 must remain excluded in hosted mode")
	}

	localSrv := NewServer(Config{
		Mode:        "local",
		Addr:        "127.0.0.1:4173",
		PreviewAddr: "127.0.0.1:4174",
		Demo:        false,
	})
	defer localSrv.Close()

	if !localSrv.isExcludedPort(4173) || !localSrv.isExcludedPort(4174) {
		t.Fatalf("local mode bound on 4173/4174 must exclude its own ports")
	}
}

func TestIsWorkspaceSelfPortDoesNotHideUserViteUsingExternalBin(t *testing.T) {
	if isWorkspaceSelfPort(
		18501,
		"node",
		"node /home/dev/kanali-workspace/apps/web/node_modules/.bin/vite --port 18501",
		"/tmp/my-user-blog",
		"My Blog",
	) {
		t.Fatalf("user vite server in /tmp/my-user-blog must not be treated as workspace self port")
	}
}

func TestFreshSSEPublishesFirstZeroToOnePortTransition(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(Config{
		Mode:              "hosted",
		Addr:              "",
		PreviewAddr:       "",
		Demo:              false,
		RelayBridgeSocket: filepath.Join(tmp, "relay.sock"),
	})
	srv.hooksSocketPath = filepath.Join(tmp, "hooks.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer srv.Close()
	srv.StartWatchers(ctx)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Connect SSE client first (brand-new connection, zero prior watcher ticks).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Start a real external HTTP server (not workspace.test, which is filtered as a test binary).
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable for external listener test")
	}
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	appPort := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	js := fmt.Sprintf(
		`require('http').createServer((q,r)=>{r.writeHead(200,{'Content-Type':'text/html'});r.end('<title>SSE Instant Port</title>ok');}).listen(%d,'127.0.0.1')`,
		appPort,
	)
	appCmd := exec.CommandContext(ctx, nodePath, "-e", js)
	if err := appCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if appCmd.Process != nil {
			_ = appCmd.Process.Kill()
			_, _ = appCmd.Process.Wait()
		}
	}()
	// Wait until the child listener actually binds.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(appPort)), 100*time.Millisecond)
		if derr == nil {
			_ = c.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Trigger immediate scan (as an agent shell command does) and verify ports.updated arrives promptly.
	srv.TriggerPortsScan()

	foundCh := make(chan ListeningPort, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		var evType string
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event:") {
				evType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") && evType == "ports.updated" {
				raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				var ev struct {
					Payload struct {
						Ports []ListeningPort `json:"ports"`
					} `json:"payload"`
				}
				if json.Unmarshal([]byte(raw), &ev) == nil {
					for _, p := range ev.Payload.Ports {
						if p.Port == appPort {
							foundCh <- p
							return
						}
					}
				}
			}
		}
	}()

	select {
	case got := <-foundCh:
		if !got.HTTPOK || got.Title != "SSE Instant Port" {
			t.Fatalf("unexpected port payload: %+v", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for ports.updated SSE event for port %d on fresh connection", appPort)
	}
}

func TestProbeCandidateHTTPDetectsSelfSignedHTTPSAndPreviewProxiesIt(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/go" {
			http.Redirect(w, r, fmt.Sprintf("https://localhost:%d/app", r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr).Port), http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><title>HTTPS Dev App</title><h1>secure ok</h1>")
	}))
	defer tlsSrv.Close()

	tlsPort := tlsSrv.Listener.Addr().(*net.TCPAddr).Port
	cand := &portCandidate{
		port:  ListeningPort{Port: tlsPort, Host: "127.0.0.1"},
		hasV4: true,
	}
	probeCandidateHTTP(context.Background(), cand)
	if !cand.port.HTTPOK || cand.port.Title != "HTTPS Dev App" {
		t.Fatalf("HTTPS probe got %+v, want HTTPOK=true Title='HTTPS Dev App'", cand.port)
	}

	ps := NewPreviewServer("http://127.0.0.1:4174", nil)
	minted, err := ps.Mint("kanali", tlsPort)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	previewTS := httptest.NewServer(ps)
	defer previewTS.Close()

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(previewTS.URL + "/p/" + minted.Token + "/")
	if err != nil {
		t.Fatalf("GET HTTPS preview: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "secure ok") {
		t.Fatalf("HTTPS preview response = %d %q", resp.StatusCode, string(body))
	}

	redir, err := client.Get(previewTS.URL + "/p/" + minted.Token + "/go")
	if err != nil {
		t.Fatalf("GET HTTPS preview redirect: %v", err)
	}
	_ = redir.Body.Close()
	if gotLoc := redir.Header.Get("Location"); gotLoc != "/p/"+minted.Token+"/app" {
		t.Fatalf("HTTPS redirect Location = %q, want /p/%s/app", gotLoc, minted.Token)
	}
}
