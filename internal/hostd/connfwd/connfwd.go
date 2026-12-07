// Package connfwd is hostd's half of the connector path (DECISIONS
// I-1844): a listener on each running guest's vsock port 5300, the first
// port a guest dials rather than hostd. Cloud Hypervisor delivers a
// guest's connection to CID 2 port 5300 on that guest's own Unix socket,
// <guest dir>/vsock.sock_5300, so the socket names the sender and no
// address can be spoofed. The socket is open to the hypervisor's group,
// which every guest's Cloud Hypervisor shares, as vsock.sock is: a
// hypervisor a guest escaped into could connect to another guest's
// socket, and would still need that guest's sealed child. hostd drops any Repose-Source the guest
// sent, adds its own, and forwards the request over HTTP/2 with mutual
// TLS (the host's certificate) to the connector proxy, streaming the
// answer back unbuffered. hostd sees the sealed child, which it cannot
// open, and never a credential.
package connfwd

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/obs"
)

// SocketName is the listener's file in the guest directory: Cloud
// Hypervisor's host-side vsock socket with the port appended, which is
// where it delivers a guest-initiated connection to that port.
var SocketName = fmt.Sprintf("vsock.sock_%d", connectors.VsockPort)

// Limits (proposal §4.2).
const (
	// MaxStreams is the most requests one guest may have open through
	// the proxy at once; the next answers proxy_unreachable at once.
	MaxStreams = 32
	// MaxConns is the most connections one guest may hold open on its
	// socket at once (critic P2-3): twice MaxStreams, so requests waiting
	// for a stream have room; past it a connection is closed at once.
	MaxConns = 2 * MaxStreams
	// MaxBody caps a request body: 10 MiB, the proxy's own cap.
	MaxBody = 10 << 20
)

// Config is the forwarder's setup.
type Config struct {
	// ProxyURL is the connector proxy, https://10.200.3.4:8446 on a
	// fleet host, https://10.255.255.1:8446 on an owned one (through the
	// edge's hub, which routes it and cannot read it).
	ProxyURL string
	// ClientCert is the host's current certificate, read at each new
	// connection to the proxy, since hostd rotates it.
	ClientCert func() (*tls.Certificate, error)
	// RootCAs verify the proxy's certificate: the api's CA, which issued
	// it. ServerName, when set, is the name checked; empty checks the
	// address's host (the proxy's certificate carries its IPs as SANs).
	RootCAs    *x509.CertPool
	ServerName string
	// SocketGID is the group the hypervisor runs as; the socket is
	// root:SocketGID 0660 so Cloud Hypervisor can connect to it and
	// nothing else on the host can. -1 leaves the group as created.
	SocketGID int
	Log       *slog.Logger
	// Dial, when set, opens each connection to the proxy, with
	// DialTimeout around it. A Mac reaches the proxy only through
	// hostd's own WireGuard netstack (unet.Edge.DialContext, DECISIONS
	// I-1670), where macOS has no route to the hub (ENG-399, I-2008); nil
	// is the kernel's dial, which a Linux host's wg0 serves.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
	// Transport replaces the HTTP/2 transport to the proxy (tests).
	Transport http.RoundTripper
}

// DialTimeout bounds one dial to the proxy, inside the region or over the
// WireGuard hub: 5 s is many times a regional round trip and short enough
// that guestd's own 10 s of retries see an answer.
const DialTimeout = 5 * time.Second

// Forwarder holds one listener per running guest.
type Forwarder struct {
	cfg   Config
	proxy *url.URL
	log   *slog.Logger

	tmu    sync.Mutex
	cur    *http.Transport // the transport for the current certificate
	curDER []byte

	mu     sync.Mutex
	guests map[string]*guestListener
}

type guestListener struct {
	id   string
	path string
	ln   net.Listener
	srv  *http.Server
	sem  chan struct{}
}

// New builds a Forwarder. It dials nothing until a guest sends a request.
func New(cfg Config) (*Forwarder, error) {
	u, err := url.Parse(cfg.ProxyURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("connector proxy address %q: want https://host:port", cfg.ProxyURL)
	}
	f := &Forwarder{cfg: cfg, proxy: u, guests: map[string]*guestListener{}, log: cfg.Log}
	if f.log == nil {
		f.log = obs.Nop(obs.ComponentHostd)
	}
	return f, nil
}

// newTransport is an HTTP/2 transport to the proxy presenting cert.
func (f *Forwarder) newTransport(cert *tls.Certificate) *http.Transport {
	dial := (&net.Dialer{Timeout: DialTimeout, KeepAlive: 30 * time.Second}).DialContext
	if f.cfg.Dial != nil {
		dial = func(ctx context.Context, _, addr string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, DialTimeout)
			defer cancel()
			return f.cfg.Dial(ctx, addr)
		}
	}
	return &http.Transport{
		Proxy:       nil,
		DialContext: dial,
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      f.cfg.RootCAs,
			ServerName:   f.cfg.ServerName,
			Certificates: []tls.Certificate{*cert},
		},
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: 4,
		// No ResponseHeaderTimeout: the proxy answers when the provider
		// does, and an MCP stream's headers can follow a slow tool call.
	}
}

// transport is the transport for the next request. hostd rotates its
// certificate and the api stops admitting the old serial at the host's
// first use of the new one, while an HTTP/2 connection keeps the
// certificate it was opened with (critic cr-cn-proxy P1-A). So the
// current certificate is read for each request, and when it changed, a
// new transport presents it: requests from then on dial anew, and streams
// already open finish on the old connection, whose idle ones are closed.
func (f *Forwarder) transport() (http.RoundTripper, error) {
	if f.cfg.Transport != nil {
		return f.cfg.Transport, nil
	}
	cert, err := f.cfg.ClientCert()
	if err != nil || cert == nil || len(cert.Certificate) == 0 {
		return nil, errors.New("no host certificate")
	}
	f.tmu.Lock()
	defer f.tmu.Unlock()
	if f.cur == nil || !bytes.Equal(f.curDER, cert.Certificate[0]) {
		old := f.cur
		f.cur, f.curDER = f.newTransport(cert), cert.Certificate[0]
		if old != nil {
			old.CloseIdleConnections()
			f.log.Info("host certificate changed; new connections to the proxy", "event", "connector_forward", "outcome", "cert_rotated")
		}
	}
	return f.cur, nil
}

// Start binds the guest's vsock.sock_5300 in dir and serves it. A stale
// socket from an earlier hostd is replaced; a listener already running
// for the guest is kept. It is idempotent: hostd calls it at every boot,
// restore and reconcile of a running guest (I-1844: re-bound at start,
// before Hello).
func (f *Forwarder) Start(guestID, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := filepath.Join(dir, SocketName)
	if g, ok := f.guests[guestID]; ok {
		if g.path == path {
			if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
				return nil
			}
		}
		f.stopLocked(guestID)
	}
	// The guest directory is writable by the hypervisor's user (sticky,
	// so it cannot remove hostd's files): a name there may be anything
	// it planted. Remove whatever is there (a link is removed, not
	// followed) and bind; bind refuses a name that reappeared.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("connector socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("connector socket: %w", err)
	}
	// Ours now, and the sticky directory keeps it ours: chown and chmod
	// by name cannot be redirected.
	if err := os.Lchown(path, -1, f.cfg.SocketGID); err != nil && f.cfg.SocketGID >= 0 {
		_ = ln.Close()
		return fmt.Errorf("connector socket group: %w", err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		_ = ln.Close()
		return fmt.Errorf("connector socket mode: %w", err)
	}
	ln = &capListener{Listener: ln, slots: make(chan struct{}, MaxConns)}
	g := &guestListener{id: guestID, path: path, ln: ln, sem: make(chan struct{}, MaxStreams)}
	g.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(g, w, r) }),
		// guestd writes its headers at once; 10 s is generous for a
		// local socket and short enough that a guest cannot hold
		// connections open half-written.
		ReadHeaderTimeout: 10 * time.Second,
		// guestd sends one request per connection, so a connection that
		// is done is closed rather than kept idle; IdleTimeout covers a
		// client that asks for keep-alive anyway (critic P2-3).
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(f.log.Handler(), slog.LevelDebug),
	}
	g.srv.SetKeepAlivesEnabled(false)
	f.guests[guestID] = g
	go func() { _ = g.srv.Serve(ln) }() // ends with Stop; a broken socket shows as guestd's proxy_unreachable
	f.log.Info("connector listener bound", "event", "connector_forward", "guest_id", guestID, "outcome", "bound")
	return nil
}

// Stop closes the guest's listener and removes its socket. Requests in
// flight end with it.
func (f *Forwarder) Stop(guestID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopLocked(guestID)
}

func (f *Forwarder) stopLocked(guestID string) {
	g, ok := f.guests[guestID]
	if !ok {
		return
	}
	delete(f.guests, guestID)
	_ = g.srv.Close() // closes the listener, which unlinks the socket
	_ = os.Remove(g.path)
	f.log.Info("connector listener closed", "event", "connector_forward", "guest_id", guestID, "outcome", "closed")
}

// Close stops every listener (hostd exiting; the guests run on).
func (f *Forwarder) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id := range f.guests {
		f.stopLocked(id)
	}
}

// Bound reports whether guestID has a listener.
func (f *Forwarder) Bound(guestID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.guests[guestID]
	return ok
}

// hopByHop headers belong to one connection and are never passed on.
var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Connection": true, "Te": true, "Trailer": true,
	"Transfer-Encoding": true, "Upgrade": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
}

func writeError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	msg := "Not a connector request."
	if code == connectors.ErrProxyUnreachable {
		msg = connectors.Message(code, "", "")
	}
	_ = json.NewEncoder(w).Encode(cpc.ErrorBody{Error: code, Message: msg}) // the guest may be gone
}

// serve forwards one guest request to the proxy.
func (f *Forwarder) serve(g *guestListener, w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	outcome, status := "", 0
	var in, out int64
	var cnt *counter
	defer func() {
		if cnt != nil {
			in = cnt.n.Load()
		}
		f.log.Info("connector request", "event", "connector_forward", "guest_id", g.id, "outcome", outcome, "status", status,
			"bytes_in", in, "bytes_out", out, "duration_ms", time.Since(start).Milliseconds())
	}()
	if !strings.HasPrefix(r.URL.Path, cpc.RequestPathPrefix) || r.Method == http.MethodConnect {
		outcome, status = "bad_request", http.StatusNotFound
		writeError(w, status, connectors.ErrNoGrant)
		return
	}
	select {
	case g.sem <- struct{}{}:
		defer func() { <-g.sem }()
	default:
		outcome, status = "busy", http.StatusServiceUnavailable
		writeError(w, status, connectors.ErrProxyUnreachable)
		return
	}
	target := *f.proxy
	target.Path, target.RawPath, target.RawQuery = r.URL.Path, r.URL.RawPath, r.URL.RawQuery
	var body io.Reader
	if r.ContentLength != 0 {
		// A git push to github.com may carry a pack up to GitHub's limit
		// (DECISIONS I-1982); the proxy holds every other body, and any
		// child that is not GitHub's, to MaxBody whatever this header says.
		limit := int64(MaxBody)
		if strings.EqualFold(r.Header.Get(connectors.HeaderGitHubHost), "github.com") {
			limit = connectors.GitHubMaxPushBody
		}
		cnt = &counter{r: http.MaxBytesReader(w, r.Body, limit)}
		body = cnt
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), body)
	if err != nil {
		outcome, status = "bad_request", http.StatusBadRequest
		writeError(w, status, connectors.ErrNoGrant)
		return
	}
	if r.ContentLength > 0 {
		req.ContentLength = r.ContentLength
	}
	for k, vs := range r.Header {
		if hopByHop[k] || k == "Host" || k == connectors.HeaderSource {
			continue
		}
		req.Header[k] = append([]string(nil), vs...)
	}
	// hostd's attestation: the socket the request came in on names the
	// guest; whatever the guest wrote here was dropped above.
	req.Header.Set(connectors.HeaderSource, "guest="+g.id)
	rt, err := f.transport()
	var resp *http.Response
	if err == nil {
		resp, err = rt.RoundTrip(req)
	}
	if err != nil {
		outcome, status = "proxy_unreachable", http.StatusBadGateway
		writeError(w, status, connectors.ErrProxyUnreachable)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for k, vs := range resp.Header {
		if hopByHop[k] {
			continue
		}
		w.Header()[k] = append([]string(nil), vs...)
	}
	w.WriteHeader(resp.StatusCode)
	status, outcome = resp.StatusCode, "relayed"
	out, _ = streamCopy(w, resp.Body) // a reset ends the copy; the bytes so far are counted
}

// streamCopy copies as it reads and flushes after each read, so an MCP
// event stream reaches the guest event by event.
func streamCopy(w http.ResponseWriter, r io.Reader) (int64, error) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	var n int64
	for {
		k, err := r.Read(buf)
		if k > 0 {
			wk, werr := w.Write(buf[:k])
			n += int64(wk)
			if werr != nil {
				return n, werr
			}
			_ = rc.Flush() // a writer that cannot flush still delivers at the end
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// counter counts a request body as the transport reads it. The HTTP/2
// transport reads it on its own goroutine, possibly after RoundTrip
// returns, so the count is atomic and read when the answer is done.
type counter struct {
	r io.ReadCloser
	n atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n.Add(int64(k))
	return k, err
}

func (c *counter) Close() error { return c.r.Close() }

// capListener holds a guest to MaxConns open connections: one past the
// cap is accepted and closed at once, so a guest cannot grow hostd's
// goroutines and descriptors without bound.
type capListener struct {
	net.Listener
	slots chan struct{}
}

func (l *capListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &capConn{Conn: c, release: func() { <-l.slots }}, nil
		default:
			_ = c.Close() // over the cap: the guest sees the connection end
		}
	}
}

type capConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *capConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
