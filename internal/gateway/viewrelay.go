package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/obs"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
)

// The browser view's relay (DECISIONS I-1216, amending I-292): the edge
// end of the dashboard's view of a project's machine browser. The api
// terminates the WebSocket and does every authentication a user has;
// this side has the two things the api cannot reach -- a network path to
// a guest's sshd and the Host CA -- and does the RFB handshake so that
// the guest's per-boot VNC password never leaves the edge.
//
// The leg is one line of JSON in, one line of JSON out, and then the RFB
// stream:
//
//	-> {"project_id":"...","login":"...","guest_ip":"10.64.x.y"}
//	<- {"ok":true}   or   {"code":"view_busy"}
//
// after which the connection carries RFB in both directions, already
// authenticated to the guest. The relay is a byte pipe past that point,
// so nothing a rooted guest sends is parsed on the platform.
//
// What authenticates the api here is its client certificate from the
// api's own CA, with the CN pinned (cmd/gateway's VIEW_LISTEN block) --
// the mirror of the api's /internal listener, which admits the gateway's
// certificate and nothing else (I-431). A WireGuard source address is a
// filter in nftables, never the credential: the control VM is a shared
// Docker host, so "it came from 10.255.255.1" says only that something
// on that box sent it.
//
// The api holds the byte budget, the idle close and the hard session cap,
// because the api is on the byte path and the budget has to survive a
// reconnect. This side owns the handshake deadline and the concurrency
// counters.

// View refusal codes, the closed set the api maps to its own refusals.
// Every one of them is a word a log line may carry.
const (
	ViewBusy          = "view_busy"           // another view holds this project
	ViewCapacity      = "view_capacity"       // the edge is at its global view cap
	ViewBadRequest    = "view_bad_request"    // the request line is not one the relay will act on
	ViewDialFailed    = "view_dial_failed"    // the guest's sshd did not answer
	ViewDesktopFailed = "view_desktop_failed" // `desktop start` failed, or printed no password
	ViewAuthFailed    = "view_auth_failed"    // the RFB handshake with Xvnc failed
)

// ViewRelayed is the result of a view that reached the byte pipe. The
// words above and this one are the whole `result` label of
// repose_gateway_view_requests_total, listed as
// obsmetrics.ViewResults so the series exist before the first view; a
// test holds the two lists together.
const ViewRelayed = "relayed"

// ViewAbandoned is a view whose api side closed before the relay
// answered: the page left during a cold desktop start, or the api gave
// up. It is a metric result and never a reply, because nobody is left to
// read one (DECISIONS I-1964).
const ViewAbandoned = "abandoned"

// Workspace relay refusal and result codes (DECISIONS I-2083). Listed in
// obsmetrics.ViewResults alongside the view_* codes above.
const (
	WorkspaceRelayed     = "workspace_relayed"
	WorkspaceBusy        = "workspace_busy"
	WorkspaceCapacity    = "workspace_capacity"
	WorkspaceDialFailed  = "workspace_dial_failed"
	WorkspaceUnavailable = "workspace_unavailable"
)

// WorkspaceSocketPath is the hardcoded Unix socket path opened inside the
// guest over SSH direct-streamlocal@openssh.com (DECISIONS I-2083). It is
// never accepted from the client request.
const WorkspaceSocketPath = "/run/repose/workspace/workspace.sock"

// View relay limits.
const (
	// viewsPerProject is 1: Xvnc is -AlwaysShared (nix/guest/base/
	// desktop.nix) so a second viewer would work and double the frame
	// cost for nothing.
	viewsPerProject = 1
	// viewsMax bounds the edge's share of this feature however many
	// projects ask at once, which the per-project counter alone does not
	// (the gateway's own DefaultMaxConns is the same idea).
	viewsMax = 64
	// Workspace concurrency limits are tracked separately from VNC views
	// so opening /workspace never blocks a browser view and vice versa.
	workspaceConnsPerProject = 16
	workspaceConnsGlobal     = 512
	// wsBusyWait is how long a workspace request waits for a project slot
	// before refusing workspace_busy.
	wsBusyWait = 2 * time.Second
	// workspaceSSHIdleReuse bounds how long an idle pooled workspace SSH
	// client stays open after its last active stream closes. An SSH client
	// with any active request, SSE, or PTY stream is never swept.
	workspaceSSHIdleReuse = 60 * time.Second
	// viewHandshake bounds `desktop start` plus the RFB handshake,
	// separately from the SSH dial's own DialTimeout. A guest that stalls
	// costs one goroutine for this long and no more.
	viewHandshake = 10 * time.Second
	// viewRequestMax bounds the request line.
	viewRequestMax = 4 << 10
	// viewPasswordMax bounds what the relay reads from `desktop start`:
	// the password is eight characters, and a guest that prints a
	// gigabyte instead must not be buffered.
	viewPasswordMax = 256
	// viewBusyWait is how long a request waits for its project's slot
	// before it is refused view_busy. A page that reconnects during a
	// cold desktop start (8.4 s measured, ENG-314) reaches the relay
	// before the abandoned attempt's close does; the wait lets that close
	// land instead of refusing the attempt that is still wanted
	// (DECISIONS I-1964). A view that is really open still answers busy,
	// this much later.
	viewBusyWait = 4 * time.Second
	// viewReplyWait is the room the reply line gets, on top of whatever
	// the phase before it spent. Without it a guest that used the whole
	// handshake budget would leave the api with a closed connection
	// instead of the code naming which leg failed.
	viewReplyWait = 5 * time.Second
	// viewPipeDrainWait bounds how long a half-closed workspace relay stream
	// waits for the reverse peer to finish after a clean EOF before closing
	// both sides so a stalled peer cannot leak goroutines or concurrency slots.
	viewPipeDrainWait = 3 * time.Second
)

// desktopStartCmd starts the socket-activated desktop chain in the guest
// and prints the boot's VNC password, which is what the relay needs and
// what `repose browser` already runs (internal/cli/browsercmd.go).
const desktopStartCmd = "repose-guest-profile desktop start"

// desktopVNCPort is Xvnc's loopback port inside the guest
// (nix/guest/base/desktop.nix). The relay dials it over the SSH
// connection, so the guest opens no port to anyone.
const desktopVNCPort = 5900

// ViewRelay serves the api's view and workspace relay requests on the WireGuard address.
type ViewRelay struct {
	g   *Gateway
	log *slog.Logger
	m   *obsmetrics.GatewayMetrics

	perProject *keyedCounter
	global     *connCounter

	wsPerProject *keyedCounter
	wsGlobal     *connCounter
	wsSSHPool    *workspaceSSHPool

	// handshake is viewHandshake; a test shortens it.
	handshake time.Duration
	// busyWait is viewBusyWait; a test shortens it.
	busyWait time.Duration
	// workspaceBusyWait is wsBusyWait; a test shortens it.
	workspaceBusyWait time.Duration
	// pipeDrainWait is viewPipeDrainWait; a test shortens it.
	pipeDrainWait time.Duration
}

// NewViewRelay builds the relay over a running gateway, whose SSH dial,
// Host CA and per-project certificates it uses.
func NewViewRelay(g *Gateway, log *slog.Logger, m *obsmetrics.GatewayMetrics) *ViewRelay {
	if log == nil {
		log = obs.Nop(obs.ComponentGateway)
	}
	var clock func() time.Time
	if g != nil {
		clock = g.cfg.Clock
	}
	return &ViewRelay{
		g:                 g,
		log:               log,
		m:                 m,
		perProject:        newKeyedCounter(viewsPerProject),
		global:            &connCounter{max: viewsMax},
		wsPerProject:      newKeyedCounter(workspaceConnsPerProject),
		wsGlobal:          &connCounter{max: workspaceConnsGlobal},
		wsSSHPool:         newWorkspaceSSHPool(clock, workspaceSSHIdleReuse),
		handshake:         viewHandshake,
		busyWait:          viewBusyWait,
		workspaceBusyWait: wsBusyWait,
		pipeDrainWait:     viewPipeDrainWait,
	}
}

// viewRequest is the api's line. Every field comes from the ticket's row
// in Postgres; the relay trusts none of it for identity -- the login is
// what the guest's host certificate is checked against, and guest_ip must
// be a guest address.
type viewRequest struct {
	ProjectID string `json:"project_id"`
	Login     string `json:"login"`
	GuestIP   string `json:"guest_ip"`
	Kind      string `json:"kind,omitempty"`
}

// viewReply is the relay's line: ok, or a refusal code from the closed
// set above. Never a message: the api has the user's words.
type viewReply struct {
	OK   bool   `json:"ok,omitempty"`
	Code string `json:"code,omitempty"`
}

func (v *ViewRelay) result(result string) {
	if v.m != nil {
		v.m.ViewRequestsTotal.WithLabelValues(result).Inc()
	}
}

// Serve accepts view requests until ln is closed.
func (v *ViewRelay) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go v.handle(c)
	}
}

// handle is one view, from the request line to the last byte piped.
func (v *ViewRelay) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	// The whole exchange before the pipe has the handshake budget; the
	// pipe itself has none here, because the api holds the idle close and
	// the session cap.
	_ = c.SetDeadline(time.Now().Add(v.handshake))
	// Read the request line a byte at a time rather than through a
	// bufio.Reader: a buffered read would swallow the first RFB bytes
	// after it, and the pipe below reads the connection itself.
	line, err := readViewLine(c, viewRequestMax)
	if err != nil {
		v.refuse(c, ViewBadRequest)
		return
	}
	var req viewRequest
	if err := json.Unmarshal(line, &req); err != nil || !validViewRequest(req) {
		v.refuse(c, ViewBadRequest)
		return
	}
	if req.Kind == "workspace" {
		v.handleWorkspace(c, req)
		return
	}
	if !v.global.acquire() {
		v.refuse(c, ViewCapacity)
		return
	}
	defer v.global.release()

	// From here to the reply the api sends nothing, so a read that
	// returns is the api leaving: the page closed during a cold start,
	// or the api gave up. The attempt then ends at once and its project
	// slot comes back, instead of holding it for a stream nobody will
	// read while the page's retry is refused view_busy (ENG-314,
	// DECISIONS I-1964).
	w := watchAPI(c)
	defer w.stop()
	if !v.acquireProject(w.ctx, req.ProjectID) {
		if w.ctx.Err() != nil {
			v.result(ViewAbandoned)
			return
		}
		v.refuse(c, ViewBusy)
		return
	}
	defer v.perProject.release(req.ProjectID)
	// The handshake budget starts once the slot is ours, so a wait for
	// it does not eat the cold start's time.
	_ = c.SetDeadline(time.Now().Add(v.handshake))

	// Fast path: reuse an already-warm pooled SSH client for this guest
	// (e.g. when opening Browser from Mobile/Web Workspace) so VNC startup
	// skips a cold SSH handshake. Per-channel cancellation ensures an abandoned
	// or timed-out view never closes a shared client carrying Workspace streams.
	poolKey := workspaceSSHKey(req)
	var (
		pooledEntry *workspaceSSHEntry
		client      *ssh.Client
		guest       net.Conn
		pw          string
		code        string
	)
	if v.wsSSHPool != nil {
		if existing := v.wsSSHPool.acquire(poolKey); existing != nil {
			g, p, dcode, transportDead := v.desktopPooled(w.ctx, existing.client)
			if dcode == "" {
				pooledEntry = existing
				guest = g
				pw = p
			} else if transportDead {
				v.wsSSHPool.evictAndRelease(poolKey, existing)
				if w.ctx.Err() != nil {
					v.result(ViewAbandoned)
					return
				}
			} else {
				v.wsSSHPool.release(poolKey, existing)
				v.refuseUnlessGone(c, w, dcode)
				return
			}
		}
	}

	var unwatch func() bool
	if pooledEntry != nil {
		defer v.wsSSHPool.release(poolKey, pooledEntry)
		defer func() { _ = guest.Close() }()
		unwatch = context.AfterFunc(w.ctx, func() { _ = guest.Close() })
		defer unwatch()
	} else {
		client, code = v.connect(w.ctx, req)
		if code != "" {
			v.refuseUnlessGone(c, w, code)
			return
		}
		defer func() { _ = client.Close() }()
		// The guest's half ends with the api's: closing the client ends the
		// desktop start and the RFB handshake below, whichever is running.
		unwatch = context.AfterFunc(w.ctx, func() { _ = client.Close() })
		defer unwatch()

		guest, pw, code = v.desktop(client)
		if code != "" {
			v.refuseUnlessGone(c, w, code)
			return
		}
		defer func() { _ = guest.Close() }()
	}

	// VncAuth with the guest, then the answer, then the handshake the
	// page's noVNC expects. The password is in this local and in the
	// relay's memory for the length of the handshake; it is never
	// written, never logged, never returned to the api and never sent to
	// the browser.
	if err := rfbAuthenticate(guest, pw); err != nil {
		v.refuseUnlessGone(c, w, ViewAuthFailed)
		return
	}
	if !unwatch() || !w.stop() {
		v.result(ViewAbandoned)
		return
	}
	_ = c.SetDeadline(time.Now().Add(viewReplyWait))
	if err := writeViewReply(c, viewReply{OK: true}); err != nil {
		return
	}
	_ = c.SetDeadline(time.Now().Add(v.handshake))
	if err := rfbOfferNone(c); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	v.result(ViewRelayed)
	v.pipe(c, guest, false)
}

// handleWorkspace relays a hosted workspace request to the guest's
// socket-activated repose-workspace daemon over SSH direct-streamlocal
// (DECISIONS I-2083). Its concurrency counters are separate from the VNC
// browser view so workspace traffic never blocks VNC and vice versa.
//
// Workspace SSH clients are ref-counted and pooled per (project, login, guestIP)
// so sequential REST calls (sending prompts, fetching threads, git, ports)
// skip redundant SSH handshakes while long-lived SSE/PTY streams remain
// protected from idle eviction for as long as their refcount > 0.
func (v *ViewRelay) handleWorkspace(c net.Conn, req viewRequest) {
	if !v.wsGlobal.acquire() {
		v.refuse(c, WorkspaceCapacity)
		return
	}
	defer v.wsGlobal.release()

	w := watchAPI(c)
	defer w.stop()
	if !v.acquireCounter(w.ctx, v.wsPerProject, req.ProjectID, v.workspaceBusyWait) {
		if w.ctx.Err() != nil {
			v.result(ViewAbandoned)
			return
		}
		v.refuse(c, WorkspaceBusy)
		return
	}
	defer v.wsPerProject.release(req.ProjectID)
	_ = c.SetDeadline(time.Now().Add(v.handshake))

	poolKey := workspaceSSHKey(req)
	var (
		entry  *workspaceSSHEntry
		guest  net.Conn
		pooled bool
	)

	// Fast path: reuse an existing healthy pooled SSH client for this guest.
	if v.wsSSHPool != nil {
		if existing := v.wsSSHPool.acquire(poolKey); existing != nil {
			dialCtx, cancelDial := context.WithTimeout(w.ctx, v.handshake)
			gconn, err := existing.client.DialContext(dialCtx, "unix", WorkspaceSocketPath)
			cancelDial()
			if err == nil {
				entry = existing
				guest = gconn
				pooled = true
			} else {
				// Evict stale or stalled pooled client and fall back to one fresh dial.
				v.wsSSHPool.evictAndRelease(poolKey, existing)
				if w.ctx.Err() != nil {
					v.result(ViewAbandoned)
					return
				}
			}
		}
	}

	if !pooled {
		if v.wsSSHPool != nil {
			// Singleflight cold SSH dials per guest so parallel Workspace startup
			// requests share one SSH handshake instead of triggering a thundering herd.
			e, dialCode := v.wsSSHPool.acquireOrDial(w.ctx, poolKey, func(dctx context.Context) (*ssh.Client, string) {
				return v.connectWithCode(dctx, req, WorkspaceDialFailed)
			})
			if dialCode != "" {
				v.refuseUnlessGone(c, w, dialCode)
				return
			}
			if e == nil {
				v.result(ViewAbandoned)
				return
			}
			entry = e
			dialCtx, cancelDial := context.WithTimeout(w.ctx, v.handshake)
			gconn, err := entry.client.DialContext(dialCtx, "unix", WorkspaceSocketPath)
			cancelDial()
			if err != nil {
				v.wsSSHPool.evictAndRelease(poolKey, entry)
				entry = nil
				if w.ctx.Err() != nil {
					v.result(ViewAbandoned)
					return
				}
				v.log.Warn("workspace socket dial failed", "event", obs.EventRouteFail, "reason", WorkspaceUnavailable, "project_id", req.ProjectID)
				v.refuseUnlessGone(c, w, WorkspaceUnavailable)
				return
			}
			guest = gconn
		} else {
			client, code := v.connectWithCode(w.ctx, req, WorkspaceDialFailed)
			if code != "" {
				v.refuseUnlessGone(c, w, code)
				return
			}
			unwatch := context.AfterFunc(w.ctx, func() { _ = client.Close() })
			dialCtx, cancelDial := context.WithTimeout(w.ctx, v.handshake)
			gconn, err := client.DialContext(dialCtx, "unix", WorkspaceSocketPath)
			cancelDial()
			if err != nil {
				unwatch()
				_ = client.Close()
				v.log.Warn("workspace socket dial failed", "event", obs.EventRouteFail, "reason", WorkspaceUnavailable, "project_id", req.ProjectID)
				v.refuseUnlessGone(c, w, WorkspaceUnavailable)
				return
			}
			if !unwatch() {
				_ = gconn.Close()
				_ = client.Close()
				v.result(ViewAbandoned)
				return
			}
			guest = gconn
			defer func() { _ = client.Close() }()
		}
	}

	if entry != nil {
		defer v.wsSSHPool.release(poolKey, entry)
	}
	defer func() { _ = guest.Close() }()

	if !w.stop() {
		v.result(ViewAbandoned)
		return
	}
	_ = c.SetDeadline(time.Now().Add(viewReplyWait))
	if err := writeViewReply(c, viewReply{OK: true}); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	v.result(WorkspaceRelayed)
	v.pipe(c, guest, true)
}

func workspaceSSHKey(req viewRequest) string {
	return req.ProjectID + "\x00" + req.Login + "\x00" + req.GuestIP
}

type workspaceSSHEntry struct {
	client    *ssh.Client
	active    int
	idleSince time.Time
	evicted   bool
	closed    bool
}

type sshDialCall struct {
	done    chan struct{}
	code    string
	waiters int
	cancel  context.CancelFunc
}

type workspaceSSHPool struct {
	mu       sync.Mutex
	entries  map[string]*workspaceSSHEntry
	inflight map[string]*sshDialCall
	clock    func() time.Time
	idleTTL  time.Duration
	timers   map[*workspaceSSHEntry]*time.Timer
}

func newWorkspaceSSHPool(clock func() time.Time, idleTTL time.Duration) *workspaceSSHPool {
	if clock == nil {
		clock = time.Now
	}
	if idleTTL <= 0 {
		idleTTL = workspaceSSHIdleReuse
	}
	return &workspaceSSHPool{
		entries:  make(map[string]*workspaceSSHEntry),
		inflight: make(map[string]*sshDialCall),
		clock:    clock,
		idleTTL:  idleTTL,
		timers:   make(map[*workspaceSSHEntry]*time.Timer),
	}
}

// acquireOrDial returns an existing healthy pooled entry or singleflights a
// cold SSH dial per key so parallel workspace requests share one handshake.
// The shared dial runs on a detached context cancelled only once all waiters
// leave, so a cancelled leader never fails healthy sibling waiters.
func (p *workspaceSSHPool) acquireOrDial(ctx context.Context, key string, dialFn func(context.Context) (*ssh.Client, string)) (*workspaceSSHEntry, string) {
	for {
		if ctx.Err() != nil {
			return nil, ""
		}
		if existing := p.acquire(key); existing != nil {
			return existing, ""
		}
		p.mu.Lock()
		if e, ok := p.entries[key]; ok && !e.evicted && !e.closed {
			if e.active > 0 || e.idleSince.IsZero() || p.clock().Sub(e.idleSince) <= p.idleTTL {
				p.stopTimerLocked(e)
				e.active++
				e.idleSince = time.Time{}
				p.mu.Unlock()
				return e, ""
			}
		}
		call, joining := p.inflight[key]
		if joining {
			call.waiters++
			p.mu.Unlock()
		} else {
			dialCtx, cancelDial := context.WithCancel(context.Background())
			call = &sshDialCall{
				done:    make(chan struct{}),
				waiters: 1,
				cancel:  cancelDial,
			}
			p.inflight[key] = call
			p.mu.Unlock()

			go func(c *sshDialCall, dctx context.Context, cancel context.CancelFunc) {
				defer cancel()
				client, code := dialFn(dctx)
				p.mu.Lock()
				stillActive := p.inflight[key] == c
				if stillActive {
					delete(p.inflight, key)
				}
				if code != "" || client == nil {
					if stillActive && c.waiters > 0 {
						c.code = code
					}
					p.mu.Unlock()
					if client != nil {
						_ = client.Close()
					}
					close(c.done)
					return
				}
				if c.waiters <= 0 {
					p.mu.Unlock()
					_ = client.Close()
					close(c.done)
					return
				}
				e := &workspaceSSHEntry{
					client:    client,
					active:    0,
					idleSince: p.clock(),
				}
				if old, ok := p.entries[key]; ok && old != e {
					old.evicted = true
					p.stopTimerLocked(old)
					if old.active == 0 {
						p.closeEntryAsyncLocked(old)
					}
				}
				p.entries[key] = e
				p.armIdleTimerLocked(key, e)
				p.mu.Unlock()
				close(c.done)
			}(call, dialCtx, cancelDial)
		}

		select {
		case <-call.done:
			if ctx.Err() != nil {
				return nil, ""
			}
			if call.code != "" {
				return nil, call.code
			}
			// Re-acquire from pool (or loop if evicted or superseded).
			continue
		case <-ctx.Done():
			p.mu.Lock()
			call.waiters--
			if call.waiters <= 0 && p.inflight[key] == call {
				delete(p.inflight, key)
				call.cancel()
			}
			p.mu.Unlock()
			return nil, ""
		}
	}
}

func (p *workspaceSSHPool) acquire(key string) *workspaceSSHEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.entries[key]
	if !ok || e.evicted || e.closed {
		return nil
	}
	if e.active == 0 && !e.idleSince.IsZero() && p.clock().Sub(e.idleSince) > p.idleTTL {
		delete(p.entries, key)
		e.evicted = true
		p.stopTimerLocked(e)
		p.closeEntryAsyncLocked(e)
		return nil
	}
	p.stopTimerLocked(e)
	e.active++
	e.idleSince = time.Time{}
	return e
}

func (p *workspaceSSHPool) release(key string, e *workspaceSSHEntry) {
	if e == nil {
		return
	}
	p.mu.Lock()
	if e.active > 0 {
		e.active--
	}
	if e.active == 0 {
		if e.evicted || p.entries[key] != e {
			p.stopTimerLocked(e)
			p.closeEntryAsyncLocked(e)
		} else {
			e.idleSince = p.clock()
			p.armIdleTimerLocked(key, e)
		}
	}
	p.mu.Unlock()
}

func (p *workspaceSSHPool) evictAndRelease(key string, e *workspaceSSHEntry) {
	if e == nil {
		return
	}
	p.mu.Lock()
	e.evicted = true
	if p.entries[key] == e {
		delete(p.entries, key)
	}
	p.stopTimerLocked(e)
	if e.active > 0 {
		e.active--
	}
	if e.active == 0 {
		p.closeEntryAsyncLocked(e)
	}
	p.mu.Unlock()
}

func (p *workspaceSSHPool) sweep() {
	now := p.clock()
	p.mu.Lock()
	for k, e := range p.entries {
		if e.active == 0 && !e.idleSince.IsZero() && now.Sub(e.idleSince) >= p.idleTTL {
			delete(p.entries, k)
			e.evicted = true
			p.stopTimerLocked(e)
			p.closeEntryAsyncLocked(e)
		}
	}
	p.mu.Unlock()
}

func (p *workspaceSSHPool) armIdleTimerLocked(key string, e *workspaceSSHEntry) {
	p.stopTimerLocked(e)
	ttl := p.idleTTL
	var timer *time.Timer
	timer = time.AfterFunc(ttl, func() {
		p.mu.Lock()
		// Verify timer identity and elapsed idle time so an old timer racing a
		// rapid acquire+release never evicts a freshly reused SSH client.
		if p.timers[e] != timer {
			p.mu.Unlock()
			return
		}
		delete(p.timers, e)
		if e.active == 0 && !e.idleSince.IsZero() && p.entries[key] == e && p.clock().Sub(e.idleSince) >= p.idleTTL {
			delete(p.entries, key)
			e.evicted = true
			p.closeEntryAsyncLocked(e)
		}
		p.mu.Unlock()
	})
	p.timers[e] = timer
}

func (p *workspaceSSHPool) stopTimerLocked(e *workspaceSSHEntry) {
	if t, ok := p.timers[e]; ok {
		t.Stop()
		delete(p.timers, e)
	}
}

func (p *workspaceSSHPool) closeEntryAsyncLocked(e *workspaceSSHEntry) {
	if e.closed {
		return
	}
	e.closed = true
	c := e.client
	go func() { _ = c.Close() }()
}

// connect dials the project's guest over SSH. It is g.dialGuestSSH and
// never webhookClient: the webhook path's cache closes a client 30
// seconds after its last use (webhook.IdleReuse), which would cut an open
// view mid-frame. A view holds its own client for the session.
func (v *ViewRelay) connect(parent context.Context, req viewRequest) (*ssh.Client, string) {
	return v.connectWithCode(parent, req, ViewDialFailed)
}

func (v *ViewRelay) connectWithCode(parent context.Context, req viewRequest, failCode string) (*ssh.Client, string) {
	ctx, cancel := context.WithTimeout(parent, v.g.cfg.DialTimeout)
	defer cancel()
	client, err := v.g.dialGuestSSH(ctx, req.ProjectID, req.Login, req.GuestIP)
	if err != nil {
		// project_id and the reason, never the address or the error's
		// own text beyond what the ssh library wrote.
		v.log.Warn("view dial failed", "event", obs.EventDialFail, "reason", failCode, "project_id", req.ProjectID)
		return nil, failCode
	}
	return client, ""
}

// desktopPooled runs desktopStartCmd and dials Xvnc over a shared pooled SSH
// client without closing the underlying client on channel cancellation. If
// opening the session or dialing fails at the transport level — or hangs past
// ctx cancellation (indicating a wedged TCP transport) — transportDead is true
// so the caller evicts the stale entry and retries once with a fresh dial.
func (v *ViewRelay) desktopPooled(parent context.Context, client *ssh.Client) (net.Conn, string, string, bool) {
	ctx, cancel := context.WithTimeout(parent, v.handshake)
	defer cancel()

	type runResult struct {
		out []byte
		err error
	}
	sessCh := make(chan *ssh.Session, 1)
	doneCh := make(chan runResult, 1)
	go func() {
		sess, err := client.NewSession()
		if err != nil {
			doneCh <- runResult{err: err}
			return
		}
		sessCh <- sess
		var out bytes.Buffer
		sess.Stdout = &limitedWriter{w: &out, left: viewPasswordMax}
		sess.Stderr = io.Discard
		err = sess.Run(desktopStartCmd)
		_ = sess.Close()
		doneCh <- runResult{out: out.Bytes(), err: err}
	}()

	var res runResult
	select {
	case res = <-doneCh:
	case <-ctx.Done():
		// Attempt channel-scoped close first so healthy workspace streams on
		// the same pooled SSH client stay alive.
		select {
		case sess := <-sessCh:
			_ = sess.Close()
		default:
		}
		select {
		case <-doneCh:
			return nil, "", ViewDesktopFailed, false
		case <-time.After(250 * time.Millisecond):
			// Underlying SSH transport is wedged; evict it so the goroutine unblocks.
			return nil, "", ViewDesktopFailed, true
		}
	}

	if res.err != nil {
		if ctx.Err() != nil {
			return nil, "", ViewDesktopFailed, false
		}
		// Non-zero remote command exit is a guest desktop failure, not a dead SSH transport.
		var exitErr *ssh.ExitError
		if errors.As(res.err, &exitErr) {
			v.log.Warn("view desktop start failed", "event", obs.EventRouteFail, "reason", ViewDesktopFailed)
			return nil, "", ViewDesktopFailed, false
		}
		return nil, "", ViewDesktopFailed, true
	}
	pw := lastLine(res.out)
	if !plausiblePassword(pw) {
		v.log.Warn("view desktop printed no password", "event", obs.EventRouteFail, "reason", ViewDesktopFailed)
		return nil, "", ViewDesktopFailed, false
	}
	guest, err := client.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", desktopVNCPort))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ViewDesktopFailed, false
		}
		return nil, "", ViewDesktopFailed, true
	}
	return guest, pw, "", false
}

// desktop starts the guest's desktop chain, reads the boot's VNC password
// and opens Xvnc's loopback port, all under the handshake deadline. The
// SSH channel the dial returns cannot carry a deadline of its own, so the
// budget is enforced by closing the client, as the gateway's own dial
// does.
func (v *ViewRelay) desktop(client *ssh.Client) (net.Conn, string, string) {
	var mu sync.Mutex
	done := false
	timer := time.AfterFunc(v.handshake, func() {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			_ = client.Close()
		}
	})
	stop := func() {
		timer.Stop()
		mu.Lock()
		done = true
		mu.Unlock()
	}
	defer stop()

	sess, err := client.NewSession()
	if err != nil {
		return nil, "", ViewDesktopFailed
	}
	var out bytes.Buffer
	sess.Stdout = &limitedWriter{w: &out, left: viewPasswordMax}
	sess.Stderr = io.Discard
	err = sess.Run(desktopStartCmd)
	_ = sess.Close()
	if err != nil {
		// The helper exits non-zero when the chain did not start, and
		// then whatever it printed is not a password. Its output is never
		// logged: on a working guest it is the password.
		v.log.Warn("view desktop start failed", "event", obs.EventRouteFail, "reason", ViewDesktopFailed)
		return nil, "", ViewDesktopFailed
	}
	pw := lastLine(out.Bytes())
	if !plausiblePassword(pw) {
		// A guest that prints something else instead of the password is
		// refused here rather than at the handshake, so the refusal says
		// which leg failed. The output itself is never logged: it is the
		// password on a working guest.
		v.log.Warn("view desktop printed no password", "event", obs.EventRouteFail, "reason", ViewDesktopFailed)
		return nil, "", ViewDesktopFailed
	}
	guest, err := dialLoopback(client, desktopVNCPort)
	if err != nil {
		return nil, "", ViewDesktopFailed
	}
	return guest, pw, ""
}

// acquireProject takes the project's view slot, waiting up to busyWait
// for a holder to let go. It gives up early when ctx ends (the api left).
func (v *ViewRelay) acquireProject(ctx context.Context, projectID string) bool {
	return v.acquireCounter(ctx, v.perProject, projectID, v.busyWait)
}

func (v *ViewRelay) acquireCounter(ctx context.Context, counter *keyedCounter, key string, limit time.Duration) bool {
	if counter.acquire(key) {
		return true
	}
	if limit <= 0 {
		return false
	}
	wait := time.NewTimer(limit)
	defer wait.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-wait.C:
			return counter.acquire(key)
		case <-tick.C:
			if counter.acquire(key) {
				return true
			}
		}
	}
}

// refuseUnlessGone answers code, or counts the view abandoned when the
// api side has already closed and nobody would read the answer.
func (v *ViewRelay) refuseUnlessGone(c net.Conn, w *apiWatch, code string) {
	if w.ctx.Err() != nil {
		v.result(ViewAbandoned)
		return
	}
	v.refuse(c, code)
}

// apiWatch reads the api's side of the leg while the relay works on the
// guest. The api writes nothing between its request line and the
// relay's reply, so a read that returns -- end of file, a reset, or a
// byte it should not have sent -- means the attempt is abandoned, and
// ctx ends. A deadline is not the api leaving: it is the handshake
// budget, which the phase that is running answers for with its own
// code. stop ends the watch by moving the read deadline to now.
type apiWatch struct {
	c      net.Conn
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func watchAPI(c net.Conn) *apiWatch {
	ctx, cancel := context.WithCancel(context.Background())
	w := &apiWatch{c: c, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		var b [1]byte
		_, err := c.Read(b[:])
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return
		}
		cancel()
	}()
	return w
}

// stop ends the watch and reports whether the api is still there. It is
// safe to call more than once; the connection's read deadline is left in
// the past, so the caller sets the next one.
func (w *apiWatch) stop() bool {
	w.once.Do(func() {
		_ = w.c.SetReadDeadline(time.Now())
		<-w.done
	})
	return w.ctx.Err() == nil
}

// pipe copies in both directions until either side ends, then ends the
// other. No byte of the stream is read, counted by content or logged:
// framebuffer rectangles are the contents of a tenant's screen.
//
// When allowHalfClose is false (VNC) or a copy ends with an error, both sides
// are closed immediately so a stalled peer cannot hold a slot. When
// allowHalfClose is true (Workspace HTTP/SSE/WS) and a side ends with clean
// EOF, the relay half-closes the opposite write side and enforces a bounded
// drain deadline before falling back to a full close of both sides.
func tryCloseWrite(c net.Conn) bool {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite() == nil
	}
	return false
}

func (v *ViewRelay) pipe(client net.Conn, guest net.Conn, allowHalfClose bool) {
	drainWait := v.pipeDrainWait
	if drainWait <= 0 {
		drainWait = viewPipeDrainWait
	}
	closeBoth := func() {
		_ = client.Close()
		_ = guest.Close()
	}
	var (
		drainMu    sync.Mutex
		drainTimer *time.Timer
		finished   bool
	)
	armDrain := func(peer net.Conn) {
		_ = peer.SetReadDeadline(time.Now().Add(drainWait))
		drainMu.Lock()
		if !finished && drainTimer == nil {
			drainTimer = time.AfterFunc(drainWait, closeBoth)
		}
		drainMu.Unlock()
	}
	copyDir := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if !allowHalfClose || err != nil {
			closeBoth()
			return
		}
		if !tryCloseWrite(dst) {
			closeBoth()
			return
		}
		armDrain(dst)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		copyDir(guest, client)
	}()
	go func() {
		defer wg.Done()
		copyDir(client, guest)
	}()
	wg.Wait()

	drainMu.Lock()
	finished = true
	if drainTimer != nil {
		drainTimer.Stop()
	}
	drainMu.Unlock()
	closeBoth()
}

// refuse answers one code and counts it. A refusal is the whole answer:
// the connection closes, and the api turns the code into the user's
// words.
func (v *ViewRelay) refuse(c net.Conn, code string) {
	v.result(code)
	// The phase that failed may have spent the whole handshake budget,
	// and the code is what tells the api which leg to look at.
	_ = c.SetDeadline(time.Now().Add(viewReplyWait))
	_ = writeViewReply(c, viewReply{Code: code})
}

func writeViewReply(w io.Writer, reply viewReply) error {
	b, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// validViewRequest is the relay's own check on what it was asked to dial,
// independent of the api's: a uuid project, a login that is a login, and
// a guest address inside 10.64.0.0/12. The api derives all three from the
// ticket's row, so a mismatch here is a bug or a caller that should not
// have reached the listener.
func validViewRequest(req viewRequest) bool {
	if req.Kind != "" && req.Kind != "view" && req.Kind != "workspace" {
		return false
	}
	if _, err := uuid.Parse(req.ProjectID); err != nil {
		return false
	}
	if !isGuestAddr(req.GuestIP) {
		return false
	}
	return validLogin(req.Login)
}

// plausiblePassword is the shape of the per-boot password
// (nix/guest/base/desktop.nix generates eight base62 characters): one
// line, printable, no space. A guest that exits 0 and prints a sentence
// instead is refused here, where the code says which leg failed, rather
// than at the RFB handshake.
func plausiblePassword(pw string) bool {
	if pw == "" || len(pw) > 64 {
		return false
	}
	for _, r := range pw {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// validLogin bounds the principal the host certificate is checked
// against: the `<slug>.<handle>` shape of docs/interfaces/ssh-gateway.md.
func validLogin(login string) bool {
	if login == "" || len(login) > 128 || strings.ContainsAny(login, " \t\r\n:/\\") {
		return false
	}
	return true
}

// lastLine is the last non-empty line of a command's output, which is
// where `repose-guest-profile desktop start` prints the password
// (internal/cli/open.go does the same with the same output).
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// limitedWriter stops after left bytes with an error, so a guest that
// writes for ever on this path ends its own session instead of filling
// the edge's memory.
type limitedWriter struct {
	w    io.Writer
	left int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > l.left {
		if l.left > 0 {
			_, _ = l.w.Write(p[:l.left])
			l.left = 0
		}
		return 0, fmt.Errorf("output over %d bytes", viewPasswordMax)
	}
	n, err := l.w.Write(p)
	l.left -= n
	return n, err
}

// readViewLine reads one newline-terminated line of at most max bytes,
// leaving everything after the newline on the connection.
func readViewLine(r io.Reader, max int) ([]byte, error) {
	line := make([]byte, 0, 128)
	var b [1]byte
	for len(line) < max {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		line = append(line, b[0])
	}
	return nil, errors.New("gateway: a view request line over the cap")
}
