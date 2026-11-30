package connproxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// TestDialIsPublicOnly (F6): with the production transport, a child whose
// sealed origin is a private, loopback, CGNAT, link-local (metadata) or
// Azure platform address is refused at the dial, through
// notify.PublicClient's dialer, unchanged.
func TestDialIsPublicOnly(t *testing.T) {
	r := newRig(t, nil)
	r.s.Upstream = PublicTransport()
	for _, ip := range []string{"10.0.0.1", "100.64.0.1", "168.63.129.16", "127.0.0.1", "169.254.169.254", "[::1]", "10.200.3.4"} {
		d, err := r.ring.MakeChild(cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}, 0,
			"https://"+ip, connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}, r.clock())
		if err != nil {
			t.Fatal(err)
		}
		w := r.do("GET", "/r/"+conn1+"/latest/meta-data/", d.Child, nil)
		var eb cpc.ErrorBody
		_ = json.Unmarshal(w.Body.Bytes(), &eb)
		if w.Code != 502 || eb.Error != connectors.ErrUpstreamUnreachable || r.lastOutcome() != OutcomeUpstreamError {
			t.Errorf("%s: %d %s %s", ip, w.Code, w.Body, r.lastOutcome())
		}
		t.Logf("upstream %-17s -> %d %s %q (log outcome=%s)", ip, w.Code, eb.Error, eb.Message, r.lastOutcome())
	}
}

// TestRedirectComesBack (F6): a 302 from the provider goes back to the
// guest as a 302 with its Location; the proxy never follows it, so the
// credential never reaches a second URL.
func TestRedirectComesBack(t *testing.T) {
	var second int
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) { second++; _, _ = io.WriteString(w, "followed") })
	r := newRig(t, mux)
	w := r.do("GET", "/r/"+conn1+"/start", r.child(nil), nil)
	if w.Code != 302 || w.Header().Get("Location") != "/elsewhere" || second != 0 {
		t.Fatalf("redirect: %d %v second=%d", w.Code, w.Header(), second)
	}
	t.Logf("upstream 302 -> %d Location=%s; requests to the target: %d", w.Code, w.Header().Get("Location"), second)
	if _, ok := PublicTransport().(*http.Transport); !ok {
		t.Fatal("the production transport is not an http.Transport: its RoundTrip might follow redirects")
	}
}

// silentAPI answers the state route until silenced, then hangs as an api
// that stopped answering does.
type silentAPI struct {
	mu     sync.Mutex
	silent bool
	pulls  int
}

func (a *silentAPI) State(ctx context.Context) (cpc.State, error) {
	a.mu.Lock()
	silent := a.silent
	a.pulls++
	a.mu.Unlock()
	if silent {
		<-ctx.Done()
		return cpc.State{}, ctx.Err()
	}
	return cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}, Hosts: []cpc.HostCert{{HostID: hostA, CertSerials: []string{testSerial}}}}, nil
}

func (a *silentAPI) set(s bool) {
	a.mu.Lock()
	a.silent = s
	a.mu.Unlock()
}

// TestFreshnessFailsClosed (F9): with the api silent, a valid child keeps
// working for 30 s on the last lists, then is refused proxy_unreachable
// until the api answers again.
func TestFreshnessFailsClosed(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	r.lists.Every = 20 * time.Millisecond
	api := &silentAPI{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.lists.Pull(ctx, api, r.s.Log)
	child := r.child(func(_ *cpc.Binding, exp *int64) { *exp = r.clock().Unix() + 3600 })
	waitFor := func(cond func() bool) {
		deadline := time.Now().Add(3 * time.Second)
		for !cond() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor(func() bool { return r.lists.Fresh() })
	api.set(true)
	time.Sleep(60 * time.Millisecond)
	r.advance(29 * time.Second)
	if w := r.do("GET", "/r/"+conn1+"/x", child, nil); w.Code != 200 {
		t.Fatalf("api silent 29 s: %d %s", w.Code, w.Body)
	}
	t.Logf("api silent for 29 s: 200 (outcome=%s)", r.lastOutcome())
	r.advance(2 * time.Second)
	w := r.do("GET", "/r/"+conn1+"/x", child, nil)
	if w.Code != 502 || !strings.Contains(w.Body.String(), connectors.ErrProxyUnreachable) || r.lastOutcome() != OutcomeStale {
		t.Fatalf("api silent 31 s: %d %s", w.Code, w.Body)
	}
	t.Logf("api silent for 31 s: %d %s (outcome=%s)", w.Code, strings.TrimSpace(w.Body.String()), r.lastOutcome())
	api.set(false)
	waitFor(func() bool { return r.lists.Fresh() })
	if w := r.do("GET", "/r/"+conn1+"/x", child, nil); w.Code != 200 {
		t.Fatalf("api back: %d %s", w.Code, w.Body)
	}
	t.Logf("api answers again: 200 (outcome=%s)", r.lastOutcome())
}

// TestBaseURLPath: a connector whose address has a path (a Grafana under
// /grafana) gets the guest's path appended to it, and the guest cannot
// climb out of it.
func TestBaseURLPath(t *testing.T) {
	var got string
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { got = req.URL.EscapedPath() }))
	d, err := r.ring.MakeChild(cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}, 0,
		r.up.URL+"/grafana/", connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}, r.clock())
	if err != nil {
		t.Fatal(err)
	}
	if w := r.do("GET", "/r/"+conn1+"/api/search", d.Child, nil); w.Code != 200 || got != "/grafana/api/search" {
		t.Fatalf("%d path %q", w.Code, got)
	}
	t.Logf("base %s/grafana/ + /api/search -> provider path %s", r.up.URL, got)
	got = ""
	if w := r.do("GET", "/r/"+conn1+"/api/%2e%2e/%2e%2e/admin", d.Child, nil); w.Code != 400 || got != "" {
		t.Fatalf("dot segments: %d, provider saw %q", w.Code, got)
	}
	if _, err := r.ring.MakeChild(cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}, 0,
		r.up.URL+"/a?b=c", connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}, r.clock()); err == nil {
		t.Fatal("a base URL with a query was taken")
	}
}

type poster struct {
	mu   sync.Mutex
	fail bool
	got  [][]cpc.Event
}

func (p *poster) Events(_ context.Context, evs []cpc.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return io.ErrUnexpectedEOF
	}
	p.got = append(p.got, evs)
	return nil
}

// TestEgressPerProjectMinute (I-1864): each allowed request's bytes are
// summed per project per minute, out what the guest sent the provider and
// in what it answered; finished minutes post in one batch; a batch the api
// did not take is posted with the next; refused requests count nothing.
func TestEgressPerProjectMinute(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		_, _ = io.WriteString(w, strings.Repeat("a", 1000))
	}))
	p := &poster{}
	r.s.Egress = NewEgress(p, r.s.Log)
	child := r.child(nil)
	post := func(body string) {
		req := httptestRequest("POST", "/r/"+conn1+"/mcp", body)
		req.Header.Set(connectors.HeaderSource, "guest="+guest1)
		req.Header.Set(connectors.HeaderSealed, string(child))
		w := newRecorder()
		r.s.ServeHTTP(w, req)
	}
	post(strings.Repeat("b", 100))
	post(strings.Repeat("b", 50))
	r.do("GET", "/r/"+conn1+"/x", []byte("not a box"), nil) // refused: counts nothing
	minute1 := r.clock().Unix() - r.clock().Unix()%60
	p.fail = true
	if err := r.s.Egress.Flush(context.Background(), r.clock().Add(time.Minute)); err == nil {
		t.Fatal("a failed post reported success")
	}
	r.advance(time.Minute)
	r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
	post(strings.Repeat("b", 10))
	p.fail = false
	if err := r.s.Egress.Flush(context.Background(), r.clock().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(p.got) != 1 || len(p.got[0]) != 2 {
		t.Fatalf("batches %v", p.got)
	}
	e0, e1 := p.got[0][0], p.got[0][1]
	if e0.Kind != cpc.EventEgress || e0.ProjectID != proj || e0.At != minute1 || e0.BytesOut != 150 || e0.BytesIn != 2000 || e1.At != minute1+60 || e1.BytesOut != 10 || e1.BytesIn != 1000 {
		t.Fatalf("events %+v %+v", e0, e1)
	}
	t.Logf("one batch after a failed post: %+v | %+v", e0, e1)
}
