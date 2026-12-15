package guest

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/connproxy"
	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/connfwd"
)

// connHarness is a harness whose guests get connector listeners that
// forward to a stand-in proxy over mutual TLS.
type connHarness struct {
	*harness
	proxy *httptest.Server
	ca    *pki.CA
	cli   tls.Certificate
}

func newConnHarness(t *testing.T) *connHarness {
	t.Helper()
	ca, err := pki.Generate("repose test ca")
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := ca.ServerTLS("127.0.0.1")
	cli, _ := ca.ClientTLS("0193a000-0000-7000-8000-00000000000a")
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Join(r.Header.Values(connectors.HeaderSource), ","))
	}))
	proxy.TLS = connproxy.TLSConfig(srv, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	t.Cleanup(proxy.Close)
	// A short guests directory: the socket path must fit a unix address.
	gdir, err := os.MkdirTemp("", "cg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(gdir) })
	ch := &connHarness{proxy: proxy, ca: ca, cli: cli}
	ch.harness = newHarnessWith(t, func(c *Config) { c.GuestsDir = filepath.Join(gdir, "g") }, func(d *Deps) { d.ConnFwd = ch.newForwarder(t) })
	return ch
}

func (ch *connHarness) newForwarder(t *testing.T) *connfwd.Forwarder {
	t.Helper()
	f, err := connfwd.New(connfwd.Config{ProxyURL: ch.proxy.URL, RootCAs: ch.ca.Pool(), SocketGID: -1,
		ClientCert: func() (*tls.Certificate, error) { return &ch.cli, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// guestRequest is a guest's connect to CID 2 port 5300 and one request.
func (ch *connHarness) guestRequest(t *testing.T, id string) (int, string) {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(ch.cfg.GuestsDir, id, connfwd.SocketName))
	if err != nil {
		t.Fatalf("guest %s: %v", id, err)
	}
	defer func() { _ = c.Close() }()
	req, _ := http.NewRequest("GET", "http://guest/r/0193d000-0000-7000-8000-000000000001/x", nil)
	req.Header.Set(connectors.HeaderSource, "guest=forged")
	_ = req.Write(c)
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestConnectorListenersRebindBeforeHello (F9): after a hostd restart with
// two running guests, both vsock.sock_5300 listeners are bound by the
// reconcile, which runs before Hello is built, Hello names
// connector_forward, and a request from each guest reaches the proxy
// tagged with that guest's id.
func TestConnectorListenersRebindBeforeHello(t *testing.T) {
	ch := newConnHarness(t)
	ch.create(gid1)
	ch.create(gid2)
	for _, id := range []string{gid1, gid2} {
		if st, body := ch.guestRequest(t, id); st != 200 || body != "guest="+id {
			t.Fatalf("before restart, %s: %d %s", id, st, body)
		}
	}
	// hostd dies: its listeners go with the process, the socket files
	// stay behind in the guest directories, and the guests run on.
	ch.restart()
	fresh := ch.newForwarder(t)
	ch.m.d.ConnFwd = fresh
	for _, id := range []string{gid1, gid2} {
		if fresh.Bound(id) {
			t.Fatalf("%s bound before the reconcile", id)
		}
	}
	if err := ch.m.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	// What app.go does next is build Hello; by then both are bound.
	bound := []bool{fresh.Bound(gid1), fresh.Bound(gid2)}
	hello := ch.m.Hello()
	t.Logf("after the reconcile, before Hello: bound %s=%v %s=%v; Hello.features=%v", gid1, bound[0], gid2, bound[1], hello.Features)
	if !bound[0] || !bound[1] || !slices.Contains(hello.Features, connectors.FeatureForward) {
		t.Fatal("a listener was not bound before Hello, or Hello lacks connector_forward")
	}
	// This hostd's forward carries a push (DECISIONS I-1982): the api may
	// relay GitHub to its guests.
	if !slices.Contains(hello.Features, "github_relay") {
		t.Fatalf("Hello.features %v lacks github_relay", hello.Features)
	}
	for _, id := range []string{gid1, gid2} {
		st, body := ch.guestRequest(t, id)
		t.Logf("after restart, guest %s -> %d, proxy saw Repose-Source %q", id, st, body)
		if st != 200 || body != "guest="+id {
			t.Fatalf("after restart, %s: %d %s", id, st, body)
		}
	}
	// A stop closes the listener and removes its socket.
	ch.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	if _, err := os.Lstat(filepath.Join(ch.cfg.GuestsDir, gid1, connfwd.SocketName)); !os.IsNotExist(err) || fresh.Bound(gid1) {
		t.Fatalf("stopped guest's socket: %v bound=%v", err, fresh.Bound(gid1))
	}
}

// TestHostWithoutForwardSaysNothing: a host without --connector-proxy
// names no connector_forward, so the api sends its guests relayed
// connectors as not_on_this_host.
func TestHostWithoutForwardSaysNothing(t *testing.T) {
	h := newHarness(t, nil)
	f := h.m.Hello().Features
	if slices.Contains(f, connectors.FeatureForward) || slices.Contains(f, "github_relay") || !slices.Contains(f, connectors.FeatureGuest) || !slices.Contains(f, connectors.FeatureWideProducts) {
		t.Fatalf("Hello.features %v: want connectors + connector_products_128 and no connector_forward", f)
	}
}

func updateConnectors(id string, set []*hostdv1.ConnectorDelivery) *hostdv1.Command {
	return &hostdv1.Command{CommandId: "cmd-conn-" + time.Now().Format("150405.000000000"), Cmd: &hostdv1.Command_UpdateConnectors{UpdateConnectors: &hostdv1.UpdateConnectors{GuestId: id, Connectors: set}}}
}

// TestUpdateConnectorsRelayedAndNotKept: UpdateConnectors reaches guestd
// as WriteConnectors with the set as sent, a start delivers the cached
// set before SetupProject, a resent command_id returns the stored result
// without a second write, and nothing of the set (the sealed child, the
// minted token) is written to bbolt or anywhere under the state or guest
// directories.
func TestUpdateConnectorsRelayedAndNotKept(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	set := []*hostdv1.ConnectorDelivery{{
		Name: "coolify", ConnectorId: "0193d000-0000-7000-8000-000000000001", Kind: "coolify", Transport: "relay", Grant: "live",
		GrantExpiresUnix: time.Now().Add(time.Hour).Unix(), Sealed: []byte("SEALED-CHILD-MARKER"), State: "ok",
	}, {
		Name: "grafana", ConnectorId: "0193d000-0000-7000-8000-000000000002", Kind: "grafana", Transport: "local", Grant: "live",
		Files: []*hostdv1.ConnectorFile{{Name: "token", Value: []byte("MINTED-TOKEN-MARKER")}}, State: "ok",
	}}
	c := updateConnectors(gid1, set)
	res := h.mustOK(c)
	writes := func() []*guestdv1.WriteConnectors {
		var out []*guestdv1.WriteConnectors
		for _, call := range h.guestd(gid1).Calls() {
			if w := call.Req.GetWriteConnectors(); w != nil {
				out = append(out, w)
			}
		}
		return out
	}
	w := writes()
	if len(w) != 1 || len(w[0].Connectors) != 2 || string(w[0].Connectors[0].Sealed) != "SEALED-CHILD-MARKER" || string(w[0].Connectors[1].Files[0].Value) != "MINTED-TOKEN-MARKER" {
		t.Fatalf("guestd got %v", w)
	}
	t.Logf("UpdateConnectors -> guestd WriteConnectors with %d entries (%s, %s)", len(w[0].Connectors), w[0].Connectors[0].Name, w[0].Connectors[1].Name)
	// The same command_id again: the stored result, no second write.
	again := h.run(c)
	if !again.Ok || again.CommandId != res.CommandId || len(writes()) != 1 {
		t.Fatalf("resent command: %+v writes=%d", again, len(writes()))
	}
	t.Logf("resent command_id %s -> stored result ok=%v, writes still %d", c.CommandId, again.Ok, len(writes()))
	// A stop and a start: the start delivers the cached set at boot.
	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	h.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1, Connectors: set}))
	kinds := h.guestd(gid1).Kinds()
	wi, si := slices.Index(kinds, "WriteConnectors"), slices.Index(kinds, "SetupProject")
	var bootWrite *guestdv1.WriteConnectors
	for _, call := range h.guestd(gid1).Calls() {
		if x := call.Req.GetWriteConnectors(); x != nil {
			bootWrite = x
		}
	}
	if bootWrite == nil || len(bootWrite.Connectors) != 2 || wi < 0 || si < 0 || wi > si {
		t.Fatalf("start: write=%v kinds=%v", bootWrite, kinds)
	}
	t.Logf("start: WriteConnectors (call %d) before SetupProject (call %d)", wi, si)
	// An empty set removes them all, and is relayed as such.
	h.mustOK(updateConnectors(gid1, nil))
	if w := writes(); len(w[len(w)-1].Connectors) != 0 {
		t.Fatalf("empty set relayed as %v", w[len(w)-1])
	}
	// Nothing of the set on disk: the bbolt file and every file under
	// the guests directory.
	var hits []string
	scan := func(root string) {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr == nil && (bytes.Contains(b, []byte("SEALED-CHILD-MARKER")) || bytes.Contains(b, []byte("MINTED-TOKEN-MARKER"))) {
				hits = append(hits, p)
			}
			return nil
		})
	}
	dbPath := h.st.Path()
	// The grep finds a planted copy, so an empty answer below means none.
	plant := filepath.Join(h.cfg.GuestsDir, gid1, "plant")
	_ = os.WriteFile(plant, []byte("x SEALED-CHILD-MARKER x"), 0o600)
	scan(h.cfg.GuestsDir)
	if len(hits) != 1 {
		t.Fatalf("the grep missed a planted copy: %v", hits)
	}
	hits = nil
	_ = os.Remove(plant)
	scan(filepath.Dir(dbPath))
	scan(h.cfg.GuestsDir)
	t.Logf("grep for the sealed child and the minted token in %s and %s: %d files", filepath.Dir(dbPath), h.cfg.GuestsDir, len(hits))
	if len(hits) > 0 {
		t.Fatalf("the set reached disk: %v", hits)
	}
}

// TestGrantQuestionAndAuthFailedRelayed: a repose-ask --grant reaches the
// api with its grant fields, cleaned, and a direct connector's refused
// token becomes the connector_auth_failed event with ids only.
func TestGrantQuestionAndAuthFailedRelayed(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	q := &guestdv1.Question{QuestionId: "0199aaaa-0000-7000-8000-0000000000c1", Agent: "claude", Text: "deploy the fix", TimeoutS: 600,
		GrantConnector: "coolify", GrantScope: "deploy", GrantDurationS: 999999}
	_ = h.guestd(gid1).Notify(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: q}})
	_ = h.guestd(gid1).Notify(&guestdv1.Notify{N: &guestdv1.Notify_ConnectorAuthFailed{ConnectorAuthFailed: &guestdv1.ConnectorAuthFailed{ConnectorId: "0193d000-0000-7000-8000-000000000003"}}})
	_ = h.guestd(gid1).Notify(&guestdv1.Notify{N: &guestdv1.Notify_ConnectorAuthFailed{ConnectorAuthFailed: &guestdv1.ConnectorAuthFailed{ConnectorId: "not a uuid"}}})
	deadline := time.Now().Add(2 * time.Second)
	var aq *hostdv1.AgentQuestion
	var af []*hostdv1.ConnectorAuthFailed
	for time.Now().Before(deadline) && (aq == nil || len(af) == 0) {
		h.rec.mu.Lock()
		af = nil
		for _, e := range h.rec.events {
			if a := e.GetAgentQuestion(); a != nil {
				aq = a
			}
			if x := e.GetConnectorAuthFailed(); x != nil {
				af = append(af, x)
			}
		}
		h.rec.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if aq == nil || aq.GrantConnector != "coolify" || aq.GrantScope != "deploy" || aq.GrantDurationS != connectors.MaxGrantSeconds {
		t.Fatalf("grant question: %+v", aq)
	}
	time.Sleep(50 * time.Millisecond)
	if len(af) != 1 || af[0].GuestId != gid1 || af[0].ConnectorId != "0193d000-0000-7000-8000-000000000003" {
		t.Fatalf("auth failed events: %+v", af)
	}
	t.Logf("grant question: connector=%s scope=%s duration_s=%d (asked 999999); auth failed: %+v", aq.GrantConnector, aq.GrantScope, aq.GrantDurationS, af[0])
}
