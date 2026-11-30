package connproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/obs"
)

// memWrap is Key Vault's connector-wrap key in memory: RSA-OAEP-256, with
// counts.
type memWrap struct {
	mu      sync.Mutex
	key     *rsa.PrivateKey
	wraps   int
	unwraps int
}

func newMemWrap(t *testing.T) *memWrap {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &memWrap{key: k}
}

func (w *memWrap) Refresh(context.Context) error { return nil }
func (w *memWrap) Wrap(seed []byte) ([]byte, string, error) {
	w.mu.Lock()
	w.wraps++
	w.mu.Unlock()
	b, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &w.key.PublicKey, seed, nil)
	return b, "v1", err
}
func (w *memWrap) Unwrap(_ context.Context, b []byte, _ string) ([]byte, error) {
	w.mu.Lock()
	w.unwraps++
	w.mu.Unlock()
	return rsa.DecryptOAEP(sha256.New(), rand.Reader, w.key, b, nil)
}

// memStore is the api's key rows.
type memStore struct {
	mu   sync.Mutex
	rows []cpc.KeyRow
}

func (s *memStore) Keys(context.Context) ([]cpc.KeyRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.rows)
	slices.Reverse(out) // newest first, as the api serves them
	return out, nil
}

func (s *memStore) PostKey(_ context.Context, row cpc.KeyRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows {
		if r.ID == row.ID {
			return errors.New("409")
		}
	}
	s.rows = append(s.rows, row)
	return nil
}

// events records what the proxy posts to the api.
type events struct {
	mu  sync.Mutex
	evs []cpc.Event
}

func (e *events) Event(_ context.Context, ev cpc.Event) error {
	e.mu.Lock()
	e.evs = append(e.evs, ev)
	e.mu.Unlock()
	return nil
}

func (e *events) all() []cpc.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.evs)
}

// lockedBuf collects log lines from the proxy's goroutines.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const (
	hostA   = "0193a000-0000-7000-8000-00000000000a"
	hostB   = "0193b000-0000-7000-8000-00000000000b"
	guest1  = "0193c000-0000-7000-8000-000000000001"
	guest2  = "0193c000-0000-7000-8000-000000000002"
	conn1   = "0193d000-0000-7000-8000-000000000001"
	acct    = "0193e000-0000-7000-8000-000000000001"
	proj    = "0193f000-0000-7000-8000-000000000001"
	grant1  = "01940000-0000-7000-8000-000000000001"
	goodTok = "coolify-token-SECRET-1"
)

// rig is a proxy with a fresh key, fresh lists and an upstream double.
type rig struct {
	t      *testing.T
	s      *Server
	ring   *Ring
	lists  *Lists
	ev     *events
	logs   *lockedBuf
	up     *httptest.Server
	now    time.Time
	nowMu  sync.Mutex
	caller string
	// extraSerials are admitted beside testSerial.
	extraSerials []string
}

func (r *rig) clock() time.Time {
	r.nowMu.Lock()
	defer r.nowMu.Unlock()
	return r.now
}

func (r *rig) advance(d time.Duration) {
	r.nowMu.Lock()
	r.now = r.now.Add(d)
	r.nowMu.Unlock()
}

func newRig(t *testing.T, upstream http.Handler) *rig {
	t.Helper()
	r := &rig{t: t, now: time.Unix(1764500000, 0), caller: hostA, ev: &events{}, logs: &lockedBuf{}}
	ring, res, err := LoadRing(context.Background(), &memStore{}, newMemWrap(t), nil, r.clock)
	if err != nil || !res.Created {
		t.Fatalf("first key: %v %+v", err, res)
	}
	r.ring = ring
	r.lists = NewLists(r.clock)
	r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}, {GuestID: guest2, HostID: hostB}}})
	if upstream == nil {
		upstream = http.NotFoundHandler()
	}
	r.up = httptest.NewTLSServer(upstream)
	t.Cleanup(r.up.Close)
	log := obs.NewTestLogger(t, obs.ComponentConnectorProxy, r.logs)
	r.s = &Server{Ring: ring, Lists: r.lists, Upstream: r.up.Client().Transport, Events: r.ev, Log: log, Now: r.clock,
		Metrics: NewMetrics(func() float64 { return r.lists.Age().Seconds() }),
		Caller:  func(*http.Request) string { return r.caller },
		Serial:  func(*http.Request) string { return testSerial }}
	return r
}

// child derives a child for guest1 of conn1 against the double.
func (r *rig) child(mod func(*cpc.Binding, *int64)) []byte {
	r.t.Helper()
	b := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	exp := r.clock().Unix() + 3600
	if mod != nil {
		mod(&b, &exp)
	}
	d, err := r.ring.MakeChild(b, exp, r.up.URL, connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}, r.clock())
	if err != nil {
		r.t.Fatal(err)
	}
	return d.Child
}

// do sends a relayed request as hostd would.
func (r *rig) do(method, path string, sealed []byte, hdr map[string]string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	req.Header.Set(connectors.HeaderSource, "guest="+guest1)
	if sealed != nil {
		req.Header.Set(connectors.HeaderSealed, string(sealed))
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.s.ServeHTTP(w, req)
	return w
}

// lastOutcome is the outcome on the last connector_proxy_request line.
func (r *rig) lastOutcome() string {
	lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], `"event":"connector_proxy_request"`) {
			_, after, _ := strings.Cut(lines[i], `"outcome":"`)
			out, _, _ := strings.Cut(after, `"`)
			return out
		}
	}
	return ""
}

func httptestRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.ContentLength = int64(len(body))
	return r
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

// testSerial is the certificate serial the rig's hosts present.
const testSerial = "4242"

// setState is Lists.Set with both test hosts admitted under testSerial
// and any extra serials (a real certificate's).
func (r *rig) setState(st cpc.State) {
	if st.Hosts == nil {
		serials := append([]string{testSerial}, r.extraSerials...)
		st.Hosts = []cpc.HostCert{{HostID: hostA, CertSerials: serials}, {HostID: hostB, CertSerials: serials}}
	}
	r.lists.Set(st)
}
