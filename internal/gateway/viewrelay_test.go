package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"golang.org/x/crypto/ssh"
)

// The view relay against the fake guest: the api's half of the leg, the
// guest's Xvnc, and the page's noVNC are all stood in for, so that what
// is tested is the relay's own refusals, its deadline and the two RFB
// handshakes (DECISIONS I-1216).

// fakeXvnc is Xvnc's RFB server side: version 3.8, VncAuth with one
// password, and after SecurityResult it sends `frame` and echoes
// whatever the viewer sends, so a test can assert the pipe carries both
// directions.
type fakeXvnc struct {
	password string
	frame    []byte
	// offerNone makes it offer security type None instead of VncAuth,
	// which the relay must refuse rather than fall back to.
	offerNone bool
	// silent never sends the version string.
	silent bool
	// refuse answers a non-zero SecurityResult.
	refuse bool

	ln   net.Listener
	sent chan []byte
}

func newFakeXvnc(t *testing.T, x *fakeXvnc) *fakeXvnc {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x.ln = ln
	x.sent = make(chan []byte, 8)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go x.serve(c)
		}
	}()
	return x
}

func (x *fakeXvnc) addr() string { return x.ln.Addr().String() }

func (x *fakeXvnc) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	if x.silent {
		time.Sleep(30 * time.Second)
		return
	}
	if _, err := c.Write([]byte("RFB 003.008\n")); err != nil {
		return
	}
	var version [12]byte
	if _, err := io.ReadFull(c, version[:]); err != nil {
		return
	}
	if x.offerNone {
		_, _ = c.Write([]byte{1, rfbSecNone})
		return
	}
	if _, err := c.Write([]byte{1, rfbSecVncAuth}); err != nil {
		return
	}
	var chosen [1]byte
	if _, err := io.ReadFull(c, chosen[:]); err != nil || chosen[0] != rfbSecVncAuth {
		return
	}
	challenge := bytes.Repeat([]byte{0x5a}, 16)
	if _, err := c.Write(challenge); err != nil {
		return
	}
	got := make([]byte, 16)
	if _, err := io.ReadFull(c, got); err != nil {
		return
	}
	want, err := vncAuthResponse(x.password, challenge)
	if err != nil || !bytes.Equal(got, want) || x.refuse {
		_, _ = c.Write([]byte{0, 0, 0, 1})
		return
	}
	if _, err := c.Write([]byte{0, 0, 0, 0}); err != nil {
		return
	}
	if len(x.frame) > 0 {
		_, _ = c.Write(x.frame)
	}
	// Everything the viewer sends after the handshake: ClientInit and the
	// key and pointer events.
	buf := make([]byte, 64)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			select {
			case x.sent <- append([]byte(nil), buf[:n]...):
			default:
			}
		}
		if err != nil {
			return
		}
	}
}

// viewHarness is the gateway harness with a relay in front of it.
type viewHarness struct {
	*harness
	relay *ViewRelay
	addr  string
	xvnc  *fakeXvnc
}

// newViewHarness builds the relay and starts its accept loop. A test that
// needs a relay knob (the handshake budget, the global cap) sets it in an
// option, before Serve: a write after it races the handler goroutines'
// reads, which the race detector reports (r20261117-1).
func newViewHarness(t *testing.T, x *fakeXvnc, opts ...func(*ViewRelay)) *viewHarness {
	t.Helper()
	h := newHarness(t, harnessOpts{})
	xvnc := newFakeXvnc(t, x)
	h.guest.mu.Lock()
	h.guest.redirect[desktopVNCPort] = xvnc.addr()
	h.guest.desktop = desktopBehaviour{password: x.password}
	h.guest.mu.Unlock()

	relay := NewViewRelay(h.gw, slog.New(slog.NewJSONHandler(h.logs, nil)), h.metrics)
	for _, o := range opts {
		o(relay)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() { _ = relay.Serve(ln) }()
	return &viewHarness{harness: h, relay: relay, addr: ln.Addr().String(), xvnc: xvnc}
}

// request opens one view leg and returns the connection and the relay's
// reply line.
func (v *viewHarness) request(t *testing.T, req viewRequest) (net.Conn, viewReply) {
	t.Helper()
	c, err := net.DialTimeout("tcp", v.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := readViewLine(c, 4096)
	if err != nil {
		t.Fatalf("read the relay's reply: %v", err)
	}
	var reply viewReply
	if err := json.Unmarshal(line, &reply); err != nil {
		t.Fatalf("the relay's reply %q: %v", line, err)
	}
	return c, reply
}

// ok is the request the api makes for the harness project.
func (v *viewHarness) ok() viewRequest {
	return viewRequest{ProjectID: v.project.ID, Login: v.login, GuestIP: v.project.GuestIP}
}

// clientHandshake is what the page's noVNC does: read the version, answer
// it, take the one security type offered, read SecurityResult, send
// ClientInit.
func clientHandshake(t *testing.T, c net.Conn) {
	t.Helper()
	var version [12]byte
	if _, err := io.ReadFull(c, version[:]); err != nil {
		t.Fatalf("read the relay's version string: %v", err)
	}
	if string(version[:]) != "RFB 003.008\n" {
		t.Fatalf("version %q", version[:])
	}
	if _, err := c.Write([]byte("RFB 003.008\n")); err != nil {
		t.Fatal(err)
	}
	var types [2]byte
	if _, err := io.ReadFull(c, types[:]); err != nil {
		t.Fatalf("read the security types: %v", err)
	}
	if types[0] != 1 || types[1] != rfbSecNone {
		t.Fatalf("the relay offered %v, want one None: the page must never be asked for a password", types)
	}
	if _, err := c.Write([]byte{rfbSecNone}); err != nil {
		t.Fatal(err)
	}
	var result [4]byte
	if _, err := io.ReadFull(c, result[:]); err != nil {
		t.Fatalf("read SecurityResult: %v", err)
	}
	if binary.BigEndian.Uint32(result[:]) != 0 {
		t.Fatalf("SecurityResult %v", result)
	}
	if _, err := c.Write([]byte{1}); err != nil { // ClientInit, shared
		t.Fatal(err)
	}
}

// The happy path: the relay authenticates to the guest with the boot's
// password, offers the page None, and the guest's frames arrive. The
// password is never on the leg the page reads.
func TestViewRelayReachesTheBytePipe(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "s3cr3tpw", frame: []byte("FRAME-ONE")})
	c, reply := v.request(t, v.ok())
	if !reply.OK || reply.Code != "" {
		t.Fatalf("reply %+v", reply)
	}
	clientHandshake(t, c)
	got := make([]byte, len("FRAME-ONE"))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatalf("read a frame: %v", err)
	}
	if string(got) != "FRAME-ONE" {
		t.Fatalf("frame %q", got)
	}
	select {
	case sent := <-v.xvnc.sent:
		if !bytes.Equal(sent, []byte{1}) {
			t.Fatalf("the guest saw %v, want the page's ClientInit", sent)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the page's ClientInit never reached the guest")
	}
	if n := viewResults(t, v.harness, ViewRelayed); n != 1 {
		t.Fatalf("relayed counter %d", n)
	}
	// The one thing the page must never see.
	if strings.Contains(v.logs.String(), "s3cr3tpw") {
		t.Fatal("the guest's VNC password reached a log line")
	}
}

// One view per project: Xvnc is -AlwaysShared, so a second viewer would
// work and double the frame cost for nothing. The slot comes back when
// the first view ends.
func TestViewRelayRefusesASecondViewOfOneProject(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("F")}, func(r *ViewRelay) { r.busyWait = 200 * time.Millisecond })
	first, reply := v.request(t, v.ok())
	if !reply.OK {
		t.Fatalf("the first view: %+v", reply)
	}
	clientHandshake(t, first)
	if _, reply := v.request(t, v.ok()); reply.Code != ViewBusy {
		t.Fatalf("the second view: %+v, want %s", reply, ViewBusy)
	}
	_ = first.Close()
	// The relay frees the slot as its goroutine unwinds.
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, reply := v.request(t, v.ok())
		if reply.OK {
			_ = c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the project's slot never came back: %+v", reply)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The global cap is the peer the per-project counter does not give: one
// project each, past the cap, is refused.
func TestViewRelayRefusesPastTheGlobalCap(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("F")}, func(r *ViewRelay) { r.global = &connCounter{max: 1} })
	open, reply := v.request(t, v.ok())
	if !reply.OK {
		t.Fatalf("the first view: %+v", reply)
	}
	clientHandshake(t, open)
	// Another project entirely: the global cap is checked before the
	// per-project one, so this is view_capacity and not view_busy.
	other := viewRequest{ProjectID: "0193f0c8-2c5a-7000-8000-00000000beef", Login: "other.handle", GuestIP: "10.64.9.9"}
	if _, reply := v.request(t, other); reply.Code != ViewCapacity {
		t.Fatalf("past the cap: %+v, want %s", reply, ViewCapacity)
	}
	_ = open.Close()
}

// A request the relay will not act on is refused before anything is
// dialled: the relay checks the project is a uuid, the login is a login
// and the address is inside the guest range, however the api got them.
func TestViewRelayRefusesARequestItWillNotActOn(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"})
	for _, tc := range []struct {
		name string
		req  viewRequest
	}{
		{"no project", viewRequest{Login: v.login, GuestIP: v.project.GuestIP}},
		{"not a uuid", viewRequest{ProjectID: "../../etc", Login: v.login, GuestIP: v.project.GuestIP}},
		{"an address that is not a guest", viewRequest{ProjectID: v.project.ID, Login: v.login, GuestIP: "10.255.255.1"}},
		{"no login", viewRequest{ProjectID: v.project.ID, GuestIP: v.project.GuestIP}},
		{"a login with a port in it", viewRequest{ProjectID: v.project.ID, Login: "a.b:22", GuestIP: v.project.GuestIP}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, reply := v.request(t, tc.req); reply.Code != ViewBadRequest {
				t.Fatalf("%+v, want %s", reply, ViewBadRequest)
			}
		})
	}
}

// A guest that prints something else instead of the password is refused
// with a code from the closed set, and so is one that prints for ever.
// Neither answer carries what the guest printed.
func TestViewRelayRefusesAGuestWithNoPassword(t *testing.T) {
	for _, d := range []desktopBehaviour{{garbage: true}, {flood: true}} {
		v := newViewHarness(t, &fakeXvnc{password: "pw123456"})
		v.guest.mu.Lock()
		v.guest.desktop = d
		v.guest.mu.Unlock()
		if _, reply := v.request(t, v.ok()); reply.Code != ViewDesktopFailed {
			t.Fatalf("%+v, want %s", reply, ViewDesktopFailed)
		}
	}
}

// A guest that never answers costs one goroutine for the handshake
// budget and no more: the deadline ends the attempt and nothing is left
// behind.
func TestViewRelayDropsAStalledGuestAndLeaksNoGoroutine(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"}, func(r *ViewRelay) { r.handshake = 300 * time.Millisecond })
	v.guest.mu.Lock()
	v.guest.desktop = desktopBehaviour{hang: true}
	v.guest.mu.Unlock()

	before := runtime.NumGoroutine()
	start := time.Now()
	c, reply := v.request(t, v.ok())
	if reply.Code != ViewDesktopFailed {
		t.Fatalf("%+v, want %s", reply, ViewDesktopFailed)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the stalled guest held the relay for %v", took)
	}
	_ = c.Close()
	// Give the relay's goroutines time to unwind, then compare.
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d after a stalled handshake", before, after)
	}
}

// An Xvnc that offers no VncAuth, and one that refuses the password, both
// end as a refusal and never as a stream the page could draw.
func TestViewRelayRefusesAFailedRFBHandshake(t *testing.T) {
	for _, x := range []*fakeXvnc{
		{password: "pw123456", offerNone: true},
		{password: "pw123456", refuse: true},
	} {
		v := newViewHarness(t, x)
		if _, reply := v.request(t, v.ok()); reply.Code != ViewAuthFailed {
			t.Fatalf("%+v, want %s", reply, ViewAuthFailed)
		}
	}
}

func viewResults(t *testing.T, h *harness, result string) int {
	t.Helper()
	c, err := h.metrics.ViewRequestsTotal.GetMetricWithLabelValues(result)
	if err != nil {
		t.Fatal(err)
	}
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return int(m.GetCounter().GetValue())
}

// send writes one request line and returns the connection without
// reading the reply: the api's half of a leg it may abandon.
func (v *viewHarness) send(t *testing.T, req viewRequest) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", v.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	return c
}

// ENG-314: the page closes its socket during a cold desktop start and
// reconnects. The api closes its leg, the relay ends the abandoned
// attempt and frees the project's slot, and the reconnect gets the view
// rather than view_busy for the rest of the first attempt's budget.
// Probe: without the watch the second request waits out viewBusyWait
// behind the 3-second start and is refused view_busy.
func TestViewRelayFreesTheSlotWhenTheAPILeaves(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("F")}, func(r *ViewRelay) { r.busyWait = 500 * time.Millisecond })
	v.guest.mu.Lock()
	v.guest.desktop = desktopBehaviour{password: "pw123456", delay: 3 * time.Second}
	v.guest.mu.Unlock()

	first := v.send(t, v.ok())
	time.Sleep(300 * time.Millisecond) // inside the cold start
	_ = first.Close()

	v.guest.mu.Lock()
	v.guest.desktop = desktopBehaviour{password: "pw123456"}
	v.guest.mu.Unlock()
	start := time.Now()
	c, reply := v.request(t, v.ok())
	if !reply.OK {
		t.Fatalf("the reconnect: %+v after %v, want the view", reply, time.Since(start))
	}
	clientHandshake(t, c)
	deadline := time.Now().Add(5 * time.Second)
	for viewResults(t, v.harness, ViewAbandoned) != 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := viewResults(t, v.harness, ViewAbandoned); n != 1 {
		t.Fatalf("abandoned counter %d, want 1", n)
	}
	if n := viewResults(t, v.harness, ViewBusy); n != 0 {
		t.Fatalf("busy counter %d, want 0", n)
	}
}

// A request that arrives while the slot's holder is ending waits for it
// instead of being refused: the reconnect that races the close of the
// attempt it replaces. Probe: with viewBusyWait at zero this is
// view_busy.
func TestViewRelayWaitsForASlotBeingFreed(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("F")})
	first, reply := v.request(t, v.ok())
	if !reply.OK {
		t.Fatalf("the first view: %+v", reply)
	}
	clientHandshake(t, first)
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = first.Close()
	}()
	if _, reply := v.request(t, v.ok()); !reply.OK {
		t.Fatalf("the second view: %+v, want it once the first ended", reply)
	}
}

// Regression test for Finding 4: a stalled peer must not hang ViewRelay.pipe()
// or leak perProject / wsPerProject slots after the client disconnects.
func TestViewRelayPipeStalledPeerDoesNotHangOrLeakSlots(t *testing.T) {
	t.Run("vnc_immediate_close_on_stalled_peer", func(t *testing.T) {
		relay := &ViewRelay{pipeDrainWait: 5 * time.Second}
		cClient, cRelay := net.Pipe()
		gRelay, gServer := net.Pipe()
		defer func() {
			_ = cClient.Close()
			_ = gServer.Close()
		}()

		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			relay.pipe(cRelay, gRelay, false)
		}()

		// Client disconnects while gServer stalls and never reads or closes.
		_ = cClient.Close()

		select {
		case <-pipeDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("VNC pipe hung waiting on stalled peer instead of closing both sides immediately")
		}
	})

	t.Run("workspace_bounded_drain_releases_slots_on_stalled_server", func(t *testing.T) {
		v := newViewHarness(t, &fakeXvnc{password: "pw123456"}, func(r *ViewRelay) {
			r.pipeDrainWait = 120 * time.Millisecond
			r.wsPerProject = newKeyedCounter(1)
			r.workspaceBusyWait = 800 * time.Millisecond
		})

		unblock := make(chan struct{})
		defer close(unblock)
		sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/stall" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("started\n"))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				// Ignore client disconnect and stall until test cleanup.
				<-unblock
				return
			}
			_, _ = w.Write([]byte("healthy"))
		}))

		wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
		wsGuest.mu.Lock()
		wsGuest.socketTarget = sockPath
		wsGuest.mu.Unlock()
		v.route(v.project.GuestIP, wsGuest.addr())

		req := v.ok()
		req.Kind = "workspace"
		c1, reply1 := v.request(t, req)
		if !reply1.OK {
			t.Fatalf("first workspace request refused: %+v", reply1)
		}
		if _, err := io.WriteString(c1, "GET /stall HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c1), nil)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		buf := make([]byte, len("started\n"))
		if _, err := io.ReadFull(resp.Body, buf); err != nil {
			t.Fatalf("read initial chunk: %v", err)
		}
		// Client disconnects cleanly while the guest handler stays stalled.
		_ = c1.Close()

		// Because wsPerProject has cap 1, a second request can succeed ONLY if
		// pipe() enforces pipeDrainWait and releases wsPerProject/wsGlobal/pool.
		c2, reply2 := v.request(t, req)
		if !reply2.OK {
			t.Fatalf("second workspace request refused (%+v); stalled peer leaked wsPerProject slot", reply2)
		}
		if got := doWorkspaceHealthHTTP(t, c2); got != "healthy" {
			t.Fatalf("second workspace body = %q, want healthy", got)
		}
		_ = c2.Close()
	})
}

// Regression test for Finding 5: cancelling the singleflight leader mid-dial
// must not fail healthy sibling waiters sharing the cold SSH dial.
func TestViewRelayWorkspaceSingleflightLeaderCancelDoesNotFailWaiter(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"})
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	v.route(v.project.GuestIP, wsGuest.addr())

	pool := newWorkspaceSSHPool(nil, time.Minute)
	dialStarted := make(chan struct{})
	dialRelease := make(chan struct{})
	var dialCalls atomic.Int32
	var dialCtxCancelled atomic.Bool

	dialFn := func(dctx context.Context) (*ssh.Client, string) {
		dialCalls.Add(1)
		close(dialStarted)
		select {
		case <-dialRelease:
		case <-dctx.Done():
			dialCtxCancelled.Store(true)
			return nil, WorkspaceDialFailed
		}
		return v.relay.connectWithCode(dctx, v.ok(), WorkspaceDialFailed)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()

	type dialOut struct {
		entry *workspaceSSHEntry
		code  string
	}
	res1Ch := make(chan dialOut, 1)
	res2Ch := make(chan dialOut, 1)

	go func() {
		e, code := pool.acquireOrDial(ctx1, "proj-key", dialFn)
		res1Ch <- dialOut{entry: e, code: code}
	}()
	<-dialStarted

	go func() {
		e, code := pool.acquireOrDial(ctx2, "proj-key", dialFn)
		res2Ch <- dialOut{entry: e, code: code}
	}()

	// Wait until Caller 2 has joined the in-flight singleflight call.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pool.mu.Lock()
		c := pool.inflight["proj-key"]
		waiters := 0
		if c != nil {
			waiters = c.waiters
		}
		pool.mu.Unlock()
		if waiters >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Cancel Caller 1 (the singleflight leader) mid-dial.
	cancel1()
	out1 := <-res1Ch
	if out1.entry != nil || out1.code != "" {
		t.Fatalf("cancelled leader got entry=%v code=%q, want nil/empty", out1.entry, out1.code)
	}
	if dialCtxCancelled.Load() {
		t.Fatal("cancelling leader aborted shared dial while healthy waiter was still waiting")
	}

	// Unblock the shared dial: Caller 2 must succeed on the same single handshake.
	close(dialRelease)
	out2 := <-res2Ch
	if out2.entry == nil || out2.code != "" {
		t.Fatalf("healthy waiter failed after leader cancel: entry=%v code=%q", out2.entry, out2.code)
	}
	pool.release("proj-key", out2.entry)
	pool.evictAndRelease("proj-key", out2.entry)

	if got := dialCalls.Load(); got != 1 {
		t.Fatalf("dialFn called %d times, want 1", got)
	}

	// Verify that when ALL waiters cancel, the shared dial context IS cancelled promptly.
	allStarted := make(chan struct{})
	allCancelled := make(chan struct{})
	ctxOnly, cancelOnly := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = pool.acquireOrDial(ctxOnly, "proj-cancel-all", func(dctx context.Context) (*ssh.Client, string) {
			close(allStarted)
			<-dctx.Done()
			close(allCancelled)
			return nil, WorkspaceDialFailed
		})
	}()
	<-allStarted
	cancelOnly()
	select {
	case <-allCancelled:
	case <-time.After(1 * time.Second):
		t.Fatal("shared dial context was not cancelled after all waiters left")
	}
	wg.Wait()
}
