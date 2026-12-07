package connfwd

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/connproxy"
)

// DECISIONS I-1982: a git push to github.com goes through hostd with its
// pack, past the 10 MiB every other relayed body keeps.
func TestGitHubPushPassesTheBodyCap(t *testing.T) {
	ca, srvCert, cliCert := pkiPair(t)
	var got int64
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "ok")
	}))
	proxy.TLS = connproxy.TLSConfig(srvCert, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	defer proxy.Close()
	f, err := New(Config{ProxyURL: proxy.URL, RootCAs: ca.Pool(), ClientCert: func() (*tls.Certificate, error) { return &cliCert, nil }, SocketGID: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir := shortDir(t)
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", MaxBody+1<<20)
	send := func(host string) int {
		got = 0
		req, _ := http.NewRequest("POST", "http://guest/r/"+connID+"/acme/app.git/git-receive-pack", strings.NewReader(big))
		req.Header.Set(connectors.HeaderGitHubHost, host)
		c, err := net.Dial("unix", filepath.Join(dir, SocketName))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		go func() { _ = req.Write(c) }() // hostd may answer and close before the body is sent
		resp, err := http.ReadResponse(bufio.NewReader(c), req)
		if err != nil {
			return 0
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := send("github.com"); code != 200 || got != int64(len(big)) {
		t.Fatalf("push: %d, %d bytes reached the proxy", code, got)
	}
	if code := send("api.github.com"); code == 200 && got == int64(len(big)) {
		t.Fatalf("api body passed the cap: %d", code)
	}
}
