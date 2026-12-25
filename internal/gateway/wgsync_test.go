package gateway

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// fakeWG records peer and route operations and answers Peers from its
// current set, so a sync's diff can be asserted.
type fakeWG struct {
	mu       sync.Mutex
	peers    map[string][]string // pubkey -> allowed-ips
	routes   map[string]bool     // cidr -> present
	setErr   map[string]error
	used     map[string]bool // keys that completed a handshake
	setCalls atomic.Int64
}

func newFakeWG(initial ...string) *fakeWG {
	w := &fakeWG{peers: map[string][]string{}, routes: map[string]bool{}, setErr: map[string]error{}}
	for _, p := range initial {
		w.peers[p] = nil
	}
	return w
}

func (w *fakeWG) Peers(context.Context) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.peers))
	for p := range w.peers {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

func (w *fakeWG) SetPeer(_ context.Context, pubkey string, allowed []string, _ time.Duration) error {
	w.setCalls.Add(1)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.setErr[pubkey]; err != nil {
		return err
	}
	w.peers[pubkey] = allowed
	return nil
}

func (w *fakeWG) Handshakes(context.Context) (map[string]bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.used), nil
}

func (w *fakeWG) RemovePeer(_ context.Context, pubkey string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.peers, pubkey)
	return nil
}

func (w *fakeWG) ReplaceRoute(_ context.Context, cidr string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[cidr] = true
	return nil
}

func (w *fakeWG) DeleteRoute(_ context.Context, cidr string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.routes, cidr)
	return nil
}

func (w *fakeWG) snapshot() (map[string][]string, map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := map[string][]string{}
	for k, v := range w.peers {
		p[k] = v
	}
	r := map[string]bool{}
	for k := range w.routes {
		r[k] = true
	}
	return p, r
}

func TestWGSyncAddsAndRemovesPeers(t *testing.T) {
	api := fakeapi.New(fakeapi.Options{})
	defer api.Close()
	client, err := NewClient(api.URL(), nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wg := newFakeWG("staleoldpeerkeythatisnolongerinthelist000000=")
	s := NewWGSync(client, wg, "wg0", nil)

	// Two registered hosts.
	api.SetHosts([]fakeapi.Host{
		{HostID: "h1", WGPubkey: "peer1key00000000000000000000000000000000000=", WGIP: "10.255.0.7", GuestCIDR: "10.64.4.0/22", State: "ready"},
		{HostID: "h2", WGPubkey: "peer2key00000000000000000000000000000000000=", WGIP: "10.255.0.8", GuestCIDR: "10.64.8.0/22", State: "ready"},
	})
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	peers, routes := wg.snapshot()
	if len(peers) != 2 {
		t.Fatalf("peers after sync: %v", peers)
	}
	if got := peers["peer1key00000000000000000000000000000000000="]; strings.Join(got, ",") != "10.255.0.7/32,10.64.4.0/22" {
		t.Fatalf("peer1 allowed-ips %v", got)
	}
	if !routes["10.64.4.0/22"] || !routes["10.64.8.0/22"] {
		t.Fatalf("routes %v", routes)
	}

	// A host is retired and another removed from the list: its peer and
	// route go away within one sync.
	api.SetHosts([]fakeapi.Host{
		{HostID: "h1", WGPubkey: "peer1key00000000000000000000000000000000000=", WGIP: "10.255.0.7", GuestCIDR: "10.64.4.0/22", State: "ready"},
		{HostID: "h2", WGPubkey: "peer2key00000000000000000000000000000000000=", WGIP: "10.255.0.8", GuestCIDR: "10.64.8.0/22", State: "retired"},
	})
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	peers, routes = wg.snapshot()
	if len(peers) != 1 || peers["peer1key00000000000000000000000000000000000="] == nil {
		t.Fatalf("after retire, peers %v", peers)
	}
	if routes["10.64.8.0/22"] {
		t.Fatalf("retired host's route still present: %v", routes)
	}
}

func TestParsePeers(t *testing.T) {
	out := "peerAkey=\npeerBkey=\n\n"
	got := parsePeers(out)
	if len(got) != 2 || got[0] != "peerAkey=" || got[1] != "peerBkey=" {
		t.Fatalf("parsePeers = %v", got)
	}
}

func TestExecWGBuildsCommands(t *testing.T) {
	var cmds [][]string
	e := &execWG{iface: "wg0", run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		cmds = append(cmds, append([]string{name}, args...))
		if name == "wg" && len(args) > 1 && args[0] == "show" {
			return []byte("peerXkey=\n"), nil
		}
		return nil, nil
	}}
	ctx := context.Background()
	peers, err := e.Peers(ctx)
	if err != nil || len(peers) != 1 {
		t.Fatalf("peers %v %v", peers, err)
	}
	if err := e.SetPeer(ctx, "peerXkey=", []string{"10.255.0.7/32", "10.64.4.0/22"}, 25*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := e.ReplaceRoute(ctx, "10.64.4.0/22"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetPeer(ctx, "peerYkey=", nil, 25*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := e.RemovePeer(ctx, "peerXkey="); err != nil {
		t.Fatal(err)
	}
	want := "wg set wg0 peer peerXkey= allowed-ips 10.255.0.7/32,10.64.4.0/22 persistent-keepalive 25"
	if got := strings.Join(cmds[1], " "); got != want {
		t.Fatalf("set peer command:\n got %q\nwant %q", got, want)
	}
	if got := strings.Join(cmds[2], " "); got != "ip route replace 10.64.4.0/22 dev wg0" {
		t.Fatalf("route command: %q", got)
	}
	if got := strings.Join(cmds[4], " "); got != "wg set wg0 peer peerXkey= remove" {
		t.Fatalf("remove command: %q", got)
	}
	if len(cmds[3]) != 9 || cmds[3][5] != "allowed-ips" || cmds[3][6] != "" {
		t.Fatalf("a peer with no addresses yet: %q", cmds[3])
	}
	// A malformed CIDR is refused before shelling out.
	if err := e.ReplaceRoute(ctx, "not-a-cidr"); err == nil {
		t.Fatal("ReplaceRoute accepted a bad CIDR")
	}
}

// The control plane's peer is declared by the edge configuration, not by
// /internal/hosts; a sync must leave it alone (DECISIONS I-92).
func TestWGSyncKeepsStaticPeers(t *testing.T) {
	api := fakeapi.New(fakeapi.Options{})
	defer api.Close()
	client, err := NewClient(api.URL(), nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const control = "controlplanepeerkey000000000000000000000000="
	wg := newFakeWG(control, "staleoldpeerkeythatisnolongerinthelist000000=")
	s := NewWGSync(client, wg, "wg0", nil)
	s.KeepStatic([]string{"", " " + control + " "})
	api.SetHosts([]fakeapi.Host{
		{HostID: "h1", WGPubkey: "peer1key00000000000000000000000000000000000=", WGIP: "10.255.0.7", GuestCIDR: "10.64.4.0/22", State: "ready"},
	})
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	peers, _ := wg.snapshot()
	if _, ok := peers[control]; !ok {
		t.Fatalf("static peer removed: %v", peers)
	}
	if _, ok := peers["staleoldpeerkeythatisnolongerinthelist000000="]; ok {
		t.Fatalf("stale peer kept: %v", peers)
	}
	if len(peers) != 2 {
		t.Fatalf("peers after sync: %v", peers)
	}
}

// Registration gives a host a new key in an answer that travels through
// the old key's tunnel: the old key keeps the host's addresses until the
// host has used the new one, or 30 s, and the host's route stays through
// the change (DECISIONS I-2734). A host that is removed in the middle
// loses both keys at once.
func TestWGSyncChangesAHostsKey(t *testing.T) {
	const ip, cidr = "10.255.0.7", "10.64.4.0/22"
	host := func(id, key string) Host {
		return Host{HostID: id, WGPubkey: key, WGIP: ip, GuestCIDR: cidr, State: "registering"}
	}
	setup := func(t *testing.T) (*WGSync, *fakeWG, *time.Time) {
		wg := newFakeWG()
		s := NewWGSync(nil, wg, "wg0", nil)
		now := time.Unix(1000, 0)
		s.clock = func() time.Time { return now }
		for _, l := range [][]Host{{host("h1", "old=")}, {host("h1", "new=")}, {host("h1", "new=")}} {
			if err := s.apply(t.Context(), l, true); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.finishSwaps(t.Context()); err != nil {
			t.Fatal(err)
		}
		peers, routes := wg.snapshot()
		if a, ok := peers["new="]; !ok || len(a) != 0 || len(peers["old="]) != 2 || !routes[cidr] {
			t.Fatalf("before the new key is used: peers %v routes %v", peers, routes)
		}
		return s, wg, &now
	}
	swapped := func(t *testing.T, s *WGSync, wg *fakeWG) {
		t.Helper()
		if err := s.finishSwaps(t.Context()); err != nil {
			t.Fatal(err)
		}
		peers, routes := wg.snapshot()
		if len(peers) != 1 || len(peers["new="]) != 2 || !routes[cidr] || len(s.swaps) != 0 {
			t.Fatalf("after: peers %v routes %v", peers, routes)
		}
	}
	t.Run("used", func(t *testing.T) {
		s, wg, _ := setup(t)
		wg.used = map[string]bool{"new=": true}
		swapped(t, s, wg)
	})
	t.Run("never used", func(t *testing.T) {
		s, wg, now := setup(t)
		*now = now.Add(wgSwapMax)
		swapped(t, s, wg)
	})
	t.Run("removed", func(t *testing.T) {
		s, wg, _ := setup(t)
		if err := s.apply(t.Context(), nil, false); err != nil {
			t.Fatal(err)
		}
		if peers, routes := wg.snapshot(); len(peers) != 0 || routes[cidr] || len(s.swaps) != 0 {
			t.Fatalf("a removed host: peers %v routes %v", peers, routes)
		}
	})
	t.Run("its addresses go to another host", func(t *testing.T) {
		s, wg, _ := setup(t)
		if err := s.apply(t.Context(), []Host{host("h2", "other=")}, false); err != nil {
			t.Fatal(err)
		}
		if peers, routes := wg.snapshot(); len(peers) != 1 || len(peers["other="]) != 2 || !routes[cidr] {
			t.Fatalf("peers %v routes %v", peers, routes)
		}
	})
	t.Run("key changes again mid-swap", func(t *testing.T) {
		s, wg, now := setup(t)
		*now = now.Add(25 * time.Second)
		if err := s.apply(t.Context(), []Host{host("h1", "third=")}, false); err != nil {
			t.Fatal(err)
		}
		peers, routes := wg.snapshot()
		if _, hasSecond := peers["new="]; hasSecond {
			t.Fatalf("superseded key stayed on interface: %v", peers)
		}
		if a, ok := peers["third="]; !ok || len(a) != 0 || len(peers["old="]) != 2 || !routes[cidr] {
			t.Fatalf("during second swap: peers %v routes %v", peers, routes)
		}
		// Original old-key deadline (t0 + wgSwapMax) must not be extended
		// past 30 s when rotating old -> new -> third at t=25 s.
		*now = now.Add(5 * time.Second) // t=30 s from original swap start
		if err := s.finishSwaps(t.Context()); err != nil {
			t.Fatal(err)
		}
		peers, routes = wg.snapshot()
		if len(peers) != 1 || len(peers["third="]) != 2 || !routes[cidr] || len(s.swaps) != 0 {
			t.Fatalf("after original deadline elapsed: peers %v routes %v swaps %v", peers, routes, s.swaps)
		}
	})
	t.Run("key and addresses change together", func(t *testing.T) {
		wg := newFakeWG()
		s := NewWGSync(nil, wg, "wg0", nil)
		now := time.Unix(1000, 0)
		s.clock = func() time.Time { return now }
		if err := s.apply(t.Context(), []Host{host("h1", "old=")}, true); err != nil {
			t.Fatal(err)
		}
		moved := Host{HostID: "h1", WGPubkey: "new=", WGIP: "10.255.0.9", GuestCIDR: "10.64.8.0/22", State: "ready"}
		if err := s.apply(t.Context(), []Host{moved}, false); err != nil {
			t.Fatal(err)
		}
		peers, routes := wg.snapshot()
		if len(s.swaps) != 0 || len(peers) != 1 || strings.Join(peers["new="], ",") != "10.255.0.9/32,10.64.8.0/22" || routes[cidr] || !routes["10.64.8.0/22"] {
			t.Fatalf("key+address jump should skip overlap: peers %v routes %v swaps %v", peers, routes, s.swaps)
		}
	})
}

// Fast unchanged responses (such as when the api is draining or over its
// concurrent waiter cap) must back off and skip full reconciles instead of
// spinning at 10 Hz (DECISIONS I-2734).
func TestWGSyncBacksOffOnFastUnchangedReturns(t *testing.T) {
	var version atomic.Value
	version.Store("v1")
	var hosts atomic.Value
	base := []Host{
		{HostID: "h1", WGPubkey: "k1=", WGIP: "10.255.0.11", GuestCIDR: "10.64.4.0/22", State: "ready"},
		{HostID: "h2", WGPubkey: "k2=", WGIP: "10.255.0.12", GuestCIDR: "10.64.8.0/22", State: "ready"},
		{HostID: "h3", WGPubkey: "k3=", WGIP: "10.255.0.13", GuestCIDR: "10.64.12.0/22", State: "ready"},
		{HostID: "h4", WGPubkey: "k4=", WGIP: "10.255.0.14", GuestCIDR: "10.64.16.0/22", State: "ready"},
		{HostID: "h5", WGPubkey: "k5=", WGIP: "10.255.0.15", GuestCIDR: "10.64.20.0/22", State: "ready"},
		{HostID: "h6", WGPubkey: "k6=", WGIP: "10.255.0.16", GuestCIDR: "10.64.24.0/22", State: "ready"},
	}
	hosts.Store(base)
	var reqs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": version.Load().(string),
			"hosts":   hosts.Load().([]Host),
		})
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL, nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wg := newFakeWG()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { NewWGSync(client, wg, "wg0", nil).Run(ctx); close(done) }()
	defer func() { stop(); <-done }()

	// Wait 1.2 s while the server answers immediately with unchanged v1.
	// Before the fix this fired ~12 HTTP GETs and ~72 SetPeer calls; with
	// early-return backoff it must stay at 6 initial SetPeers and <=3 GETs.
	time.Sleep(1200 * time.Millisecond)
	if got := wg.setCalls.Load(); got != int64(len(base)) {
		t.Fatalf("fast unchanged answers caused %d SetPeer calls in 1.2 s, want %d (initial sync only)", got, len(base))
	}
	if got := reqs.Load(); got > 4 {
		t.Fatalf("fast unchanged answers spun %d HTTP requests in 1.2 s, want <=4", got)
	}

	// Once the list actually changes, the next backed-off poll applies it.
	next := append(append([]Host(nil), base...), Host{HostID: "h7", WGPubkey: "k7=", WGIP: "10.255.0.17", GuestCIDR: "10.64.28.0/22", State: "ready"})
	hosts.Store(next)
	version.Store("v2")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if wg.setCalls.Load() == int64(len(next)) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("new host after backoff not applied: setCalls=%d, want %d", wg.setCalls.Load(), len(next))
}

// An older api that ignores wait and answers with a bare JSON array still
// reconciles peers cleanly via HostsWait with an empty version.
func TestHostsWaitAcceptsOlderAPIBareList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Host{{HostID: "h1", WGPubkey: "one=", WGIP: "10.255.0.7", GuestCIDR: "10.64.4.0/22", State: "ready"}})
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL, nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	hosts, version, err := client.HostsWait(t.Context(), "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if version != "" || len(hosts) != 1 || hosts[0].WGPubkey != "one=" {
		t.Fatalf("got version=%q hosts=%+v, want empty version and 1 host", version, hosts)
	}
}

// The edge applies each answer of a held ask, asks again with its
// version, and keeps its peers while the api does not answer or answers
// something that is no list.
func TestWGSyncFollowsTheList(t *testing.T) {
	asks := make(chan string)
	answers := make(chan string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asks <- r.URL.Query().Get("since"):
		case <-r.Context().Done():
			return
		}
		select {
		case a := <-answers:
			if a == "" {
				w.WriteHeader(http.StatusBadGateway)
			}
			_, _ = w.Write([]byte(a))
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL, nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wg := newFakeWG()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { NewWGSync(client, wg, "wg0", nil).Run(ctx); close(done) }()
	defer func() { stop(); <-done }()

	list := func(version string, hosts ...Host) string {
		b, _ := json.Marshal(map[string]any{"version": version, "hosts": hosts})
		return string(b)
	}
	h1 := Host{HostID: "h1", WGPubkey: "one=", WGIP: "10.255.0.7", GuestCIDR: "10.64.4.0/22"}
	h2 := Host{HostID: "h2", WGPubkey: "two=", WGIP: "10.255.0.8", GuestCIDR: "10.64.8.0/22"}
	for _, step := range []struct{ since, answer, peers string }{
		{"", list("a", h1), "one="},
		{"a", list("b", h1, h2), "one=,two="},
		{"b", "", "one=,two="},
		{"b", "{}", "one=,two="},
		{"b", list("c", h2), "two="},
	} {
		if since := <-asks; since != step.since {
			t.Fatalf("asked since %q, want %q", since, step.since)
		}
		answers <- step.answer
		deadline := time.Now().Add(5 * time.Second)
		for {
			got, _ := wg.Peers(ctx)
			if strings.Join(got, ",") == step.peers {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after %q: peers %v, want %s", step.answer, got, step.peers)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}
