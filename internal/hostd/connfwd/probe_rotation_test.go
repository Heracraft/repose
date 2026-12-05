package connfwd

// cr-cn-proxy round 2, run against a048c6105 (probes3.log: FAIL, serials
// 4167749714155749440 x3). Place in internal/hostd/connfwd/.

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/heracraft/repose/internal/connproxy"
)

// TestProbeRotatedCertStaysOnPooledConn: after hostd rotates its
// certificate, requests keep going out on the pooled HTTP/2 connection with
// the OLD certificate; the proxy (HostAdmitted) refuses it once the api
// clears prev_cert_serial (hostmgr.go:767, at the host's first gRPC use of
// the new one).
func TestProbeRotatedCertStaysOnPooledConn(t *testing.T) {
	ca, srvCert, cliOld := pkiPair(t)
	cliNew, err := ca.ClientTLS(hostID)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var serials []string
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		serials = append(serials, r.TLS.PeerCertificates[0].SerialNumber.String())
		mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	proxy.TLS = connproxy.TLSConfig(srvCert, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	defer proxy.Close()
	var cur atomic.Pointer[tls.Certificate]
	cur.Store(&cliOld)
	f, err := New(Config{ProxyURL: proxy.URL, RootCAs: ca.Pool(), SocketGID: -1,
		ClientCert: func() (*tls.Certificate, error) { return cur.Load(), nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir := shortDir(t)
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	req := func() {
		r, _ := http.NewRequest("GET", "http://g/r/"+connID+"/x", nil)
		resp := guestDial(t, dir, r)
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	req()
	cur.Store(&cliNew) // hostd rotated its certificate
	req()
	req()
	leaf, _ := x509.ParseCertificate(cliNew.Certificate[0])
	mu.Lock()
	defer mu.Unlock()
	t.Logf("serials the proxy saw: %s", strings.Join(serials, ", "))
	if serials[len(serials)-1] != leaf.SerialNumber.String() {
		t.Fatalf("after rotation the proxy still sees the old certificate's serial on hostd's pooled connection")
	}
}
