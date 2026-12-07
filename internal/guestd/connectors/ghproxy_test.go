package connectors

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestGitHubProxyCALifecycle(t *testing.T) {
	h, p := newTestHandler(t)
	sysCA := filepath.Join(t.TempDir(), "sys-ca.pem")
	if err := os.WriteFile(sysCA, []byte("# system-ca-marker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.ghSystemCA = sysCA

	ctx := context.Background()
	single := &hostdv1.ConnectorDelivery{
		Name: "github", ConnectorId: "c-gh", Kind: "github", Transport: "direct", Grant: "live", State: "ok",
		DirectOrigin: "https://api.githubcopilot.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s",
		Files: []*hostdv1.ConnectorFile{
			{Name: connectors.TokenFile, Value: []byte("tok-a")},
			{Name: connectors.GitHubRepoTokensFile, Value: []byte(`{"org-a/repo1":"tok-a"}`)},
		},
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{single}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.GitHubProxyCAPath()); !os.IsNotExist(err) {
		t.Fatalf("single-org grant should not write proxy CA, got err=%v", err)
	}

	multi := &hostdv1.ConnectorDelivery{
		Name: "github", ConnectorId: "c-gh", Kind: "github", Transport: "direct", Grant: "live", State: "ok",
		DirectOrigin: "https://api.githubcopilot.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s",
		Files: []*hostdv1.ConnectorFile{
			{Name: connectors.TokenFile, Value: []byte("tok-a")},
			{Name: connectors.GitHubRepoTokensFile, Value: []byte(`{"org-a/repo1":"tok-a","org-b/repo2":"tok-b"}`)},
		},
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{multi}); err != nil {
		t.Fatal(err)
	}
	caBytes, err := os.ReadFile(h.GitHubProxyCAPath())
	if err != nil {
		t.Fatalf("multi-org grant should write proxy CA: %v", err)
	}
	if !bytes.Contains(caBytes, []byte("# system-ca-marker")) || !bytes.Contains(caBytes, []byte("BEGIN CERTIFICATE")) {
		t.Fatalf("proxy CA bundle missing system CA or ephemeral CA")
	}

	// Simulate guestd restart: new Handler generates a fresh CA and overwrites the file on Restore.
	h2 := New(p, nil, quiet(), nil)
	h2.uid, h2.gid = -1, -1
	h2.ghSystemCA = sysCA
	h2.Restore()
	caBytes2, err := os.ReadFile(h2.GitHubProxyCAPath())
	if err != nil {
		t.Fatalf("Restore should rewrite proxy CA: %v", err)
	}
	if bytes.Equal(caBytes, caBytes2) {
		t.Fatalf("Restore kept stale CA from prior process instead of writing new ephemeral CA")
	}

	// Revoking back to grant=none removes the proxy CA.
	revoked := &hostdv1.ConnectorDelivery{
		Name: "github", ConnectorId: "c-gh", Kind: "github", Transport: "direct", Grant: "none", State: "ok",
		DirectOrigin: "https://api.githubcopilot.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s",
	}
	if err := h2.Write(ctx, []*hostdv1.ConnectorDelivery{revoked}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h2.GitHubProxyCAPath()); !os.IsNotExist(err) {
		t.Fatalf("revoked grant should remove proxy CA, got err=%v", err)
	}
}

func TestGitHubConnectProxyRESTGraphQLAndSecurity(t *testing.T) {
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+"|"+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	h, _ := newTestHandler(t)
	h.ghSystemCA = filepath.Join(t.TempDir(), "empty-sys.pem")
	h.ghAPIUpstream = upstream.URL
	h.ghClient = upstream.Client()

	// Set up a mock raw TCP server for github.com passthrough test.
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawLn.Close() }()
	go func() {
		for {
			c, err := rawLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "PASSTHROUGH-OK\n")
			}(c)
		}
	}()
	h.ghPassthroughDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return net.Dial("tcp", rawLn.Addr().String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	multi := &hostdv1.ConnectorDelivery{
		Name: "github", ConnectorId: "c-gh", Kind: "github", Transport: "direct", Grant: "live", State: "ok",
		DirectOrigin: "https://api.githubcopilot.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s",
		Files: []*hostdv1.ConnectorFile{
			{Name: connectors.TokenFile, Value: []byte("tok-heracraft")},
			{Name: connectors.GitHubRepoTokensFile, Value: []byte(`{"heracraft/repose-internal":"tok-heracraft","teksafari/toolbar":"tok-teksafari"}`)},
		},
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{multi}); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = h.ServeListener(ctx, ln) }()

	caPEM, err := os.ReadFile(h.GitHubProxyCAPath())
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("failed to parse proxy CA PEM")
	}
	proxyURL, _ := url.Parse("http://" + ln.Addr().String())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}
	defer client.CloseIdleConnections()

	doReq := func(method, u, body string) {
		t.Helper()
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, u, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "token tok-heracraft")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, u, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: status %d", method, u, resp.StatusCode)
		}
	}

	// 1. Secondary org REST repo path
	doReq("GET", "https://api.github.com/repos/teKsafari/toolbar", "")
	// 2. Primary org REST repo path
	doReq("GET", "https://api.github.com/repos/Heracraft/repose-internal/pulls", "")
	// 3. Secondary org REST org path
	doReq("GET", "https://api.github.com/orgs/teKsafari/repos", "")
	// 4. Secondary org GraphQL variables
	doReq("POST", "https://api.github.com/graphql", `{"query":"query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id}}","variables":{"owner":"teKsafari","name":"toolbar"}}`)
	// 5. Secondary org GraphQL inline query literal
	doReq("POST", "https://api.github.com/graphql", `{"query":"{ repository(owner:\"teKsafari\", name:\"toolbar\") { id } }"}`)
	// 6. Unscoped /user preserves incoming Authorization
	doReq("GET", "https://api.github.com/user", "")

	want := []string{
		"GET /repos/teKsafari/toolbar|Bearer tok-teksafari",
		"GET /repos/Heracraft/repose-internal/pulls|Bearer tok-heracraft",
		"GET /orgs/teKsafari/repos|Bearer tok-teksafari",
		"POST /graphql|Bearer tok-teksafari",
		"POST /graphql|Bearer tok-teksafari",
		"GET /user|token tok-heracraft",
	}
	if len(seen) != len(want) {
		t.Fatalf("seen %d requests (%v), want %d", len(seen), seen, len(want))
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("req %d: got %q, want %q", i, seen[i], want[i])
		}
	}

	// 7. Non-MITM passthrough for github.com:443
	rawConn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawConn.Close() }()
	_, _ = io.WriteString(rawConn, "CONNECT github.com:443 HTTP/1.1\r\nHost: github.com:443\r\n\r\n")
	br := bufio.NewReader(rawConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("passthrough CONNECT status = %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	got, err := br.ReadString('\n')
	if err != nil || got != "PASSTHROUGH-OK\n" {
		t.Fatalf("passthrough payload = %q err=%v", got, err)
	}

	// 8. Refuses non-GitHub hosts, non-443 ports, and browser Origin.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"non-github", "CONNECT evil.example.com:443 HTTP/1.1\r\nHost: evil.example.com:443\r\n\r\n"},
		{"non-443", "CONNECT api.github.com:80 HTTP/1.1\r\nHost: api.github.com:80\r\n\r\n"},
		{"browser-origin", "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nOrigin: https://evil.example\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			_, _ = io.WriteString(c, tc.raw)
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil || !strings.Contains(line, "403") {
				t.Fatalf("%s: got %q err=%v, want 403", tc.name, line, err)
			}
		})
	}
}
