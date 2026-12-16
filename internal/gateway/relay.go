package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

// session is one authenticated connection and its relay to the guest.
type session struct {
	gw     *Gateway
	conn   *ssh.ServerConn
	chans  <-chan ssh.NewChannel
	reqs   <-chan *ssh.Request
	route  *Route
	slug   string
	handle string
	serial uint64
	// validTo is the certificate's expiry; zero for none.
	validTo time.Time
	// id names this relay in the session reports (I-176): random, so two
	// connections under one certificate are two sessions.
	id     string
	prefix string

	startedAt time.Time
	relays    sync.WaitGroup
	// user keys the user's channel budget (Gateway.channels).
	user     string
	guest    ssh.Conn
	toGuest  atomic.Int64
	toClient atomic.Int64
	log      *slog.Logger

	// cancel ends the relay; endReason says why, for the close log line.
	cancel    context.CancelFunc
	endReason atomic.Value
}

// Why a relay ended before either side closed it (I-436).
const (
	endRevoked     = "revoked"
	endCertExpired = "cert_expired"
	endSessionCap  = "session_cap"
)

// end stops the relay; the first reason given is the one logged.
func (s *session) end(reason string) {
	s.endReason.CompareAndSwap(nil, reason)
	s.cancel()
}

// Channel types relayed in each direction (06-gateway-edge.md §5.4, I-2355).
// Clients may open sessions, TCP local forwards (direct-tcpip), and Unix-socket
// local forwards (direct-streamlocal@openssh.com). Guest-initiated channels stay
// limited to forwarded-tcpip: auth-agent@openssh.com (I-247) and
// forwarded-streamlocal@openssh.com are rejected outright.
var (
	clientChannelTypes = map[string]bool{
		"session":                        true,
		"direct-tcpip":                   true,
		"direct-streamlocal@openssh.com": true,
	}
	guestChannelTypes = map[string]bool{"forwarded-tcpip": true}
)

// run dials the guest and relays until either side closes, the session
// cap passes, or ctx ends.
func (s *session) run(ctx context.Context) {
	g := s.gw
	s.log = g.log.With("project_id", s.route.ProjectID, "cert_serial", s.serial)
	// A relay lasts at most SessionCap, and never past the certificate it
	// was opened with (I-436): ssh multiplexes later commands over this
	// connection without authenticating again.
	limit, reason := g.cfg.SessionCap, endSessionCap
	if !s.validTo.IsZero() {
		if d := s.validTo.Sub(g.cfg.Clock()); d < limit {
			limit, reason = d, endCertExpired
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.cancel = cancel
	capTimer := time.AfterFunc(max(limit, 0), func() { s.end(reason) })
	defer capTimer.Stop()
	// Registered before the dial, then checked once: a revocation that
	// landed between authentication and here ends the relay too.
	g.addSession(s)
	defer g.removeSession(s)
	if g.revoked.IsRevoked(s.serial) {
		s.end(endRevoked)
	}

	guest, gchans, greqs, err := s.dialGuest(ctx)
	if err != nil {
		// A host a customer owns goes off with its lid or its power, and
		// that is theirs to fix, not an incident: it is counted apart
		// from the hosts repose runs, which GatewayDialFailing pages on
		// (DECISIONS I-2046, as I-1366 did for the host gauges).
		owned := s.route.HostOwnerID != ""
		if owned {
			g.cfg.Metrics.OwnedDialFailTotal.Inc()
		} else {
			g.cfg.Metrics.DialFailTotal.Inc()
		}
		reason, msg := dialFailure(err)
		s.log.Warn("guest dial failed", "event", "dial_fail", "reason", reason, "host_owned", owned)
		s.refuse(ctx, msg)
		return
	}
	s.guest = guest
	g.cfg.Metrics.Sessions.Inc()
	g.cfg.Metrics.SessionsTotal.Inc()
	// resting says the route this session was opened on had the machine
	// frozen, so a dial that took a second has its reason on the line
	// (I-818).
	s.log.Info("session opened", "event", "session_open", "source_prefix", s.prefix, "resting", s.route.Resting)
	// Reported on a context the session's end does not cancel: a client
	// that connects and leaves within the round trip used to cancel its
	// own "opened" mid-flight, and the "closed" below waits for this so the
	// api never sees a close before its open (I-123).
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		s.report(context.WithoutCancel(ctx), true)
	}()

	var wg sync.WaitGroup
	done := func() { cancel() }
	wg.Add(4)
	go func() {
		defer wg.Done()
		for nc := range s.chans {
			s.clientChannel(ctx, nc)
		}
		done()
	}()
	go func() {
		defer wg.Done()
		for nc := range gchans {
			s.guestChannel(ctx, nc)
		}
		done()
	}()
	go func() {
		defer wg.Done()
		for req := range s.reqs {
			s.forwardGlobal(req, s.guest)
		}
		done()
	}()
	go func() {
		defer wg.Done()
		for req := range greqs {
			s.guestGlobal(req)
		}
		done()
	}()
	go s.keepalive(ctx, cancel)

	<-ctx.Done()
	// Close the guest first: that ends every relay's source, so the pipes
	// finish forwarding the last of the guest's output and close their
	// client channels cleanly. Only then tear down the client transport, so
	// buffered output is not discarded by an abrupt transport close.
	_ = s.guest.Close()
	drained := make(chan struct{})
	go func() { s.relays.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
	}
	_ = s.conn.Close()
	wg.Wait()
	s.relays.Wait()

	g.cfg.Metrics.Sessions.Dec()
	dur := g.cfg.Clock().Sub(s.startedAt)
	g.cfg.Metrics.SessionSeconds.Observe(dur.Seconds())
	ended, _ := s.endReason.Load().(string)
	if ended == "" {
		ended = "closed"
	}
	s.log.Info("session closed", "event", "session_close", "source_prefix", s.prefix, "reason", ended,
		"duration_ms", dur.Milliseconds(), "bytes_to_guest", s.toGuest.Load(), "bytes_to_client", s.toClient.Load())
	go func() {
		<-opened
		s.report(context.WithoutCancel(ctx), false)
	}()
}

// dialGuest opens the SSH client connection to guest_ip:22 with a
// gateway-issued certificate and the guest's host certificate checked
// against the Host CA for principal <slug>.<handle> (ssh-gateway.md,
// DECISIONS I-42).
func (s *session) dialGuest(ctx context.Context) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	g := s.gw
	signer, err := g.certs.Signer(ctx, g.cfg.API, g.cfg.GatewayKey, s.route.ProjectID)
	if err != nil {
		return nil, nil, nil, &dialError{reason: "cert", err: err}
	}
	_, hostCA, err := g.cas.Keys()
	if err != nil {
		return nil, nil, nil, &dialError{reason: "ca", err: err}
	}
	checker := &ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, _ string) bool { return keysEqual(auth, hostCA) },
		Clock:           g.cfg.Clock,
	}
	// The one place every user-facing SSH action converges -- plain ssh,
	// scp, VS Code Remote-SSH, every repose command and the fast attach,
	// which makes no api call of its own -- so it is the one place a wake
	// covers them all (DECISIONS I-818). It is here and not in the
	// publickey callback: that runs under the connection's 10 s
	// handshake deadline and the per-source cap of 4 handshakes, so a
	// wake there would both break the handshake promise of
	// ssh-gateway.md and throttle a client that opens several
	// connections. The wake gets its own budget; the dial's starts after
	// it.
	login := s.slug + "." + s.handle
	woke := false
	if s.route.Resting {
		if err := g.wake(ctx, s.route.ProjectID, login); err != nil {
			return nil, nil, nil, &dialError{reason: "wake", err: err}
		}
		woke = true
	}
	dctx, cancel := context.WithTimeout(ctx, g.cfg.DialTimeout)
	defer cancel()
	nc, err := g.cfg.Dial(dctx, "tcp", net.JoinHostPort(s.route.GuestIP, strconv.Itoa(g.cfg.GuestPort)))
	if err != nil && !woke {
		// The route is cached for RouteTTL, so a machine that paused
		// within those seconds still reads awake and this dial met a
		// guest whose vCPUs are stopped: no SYN is answered and the dial
		// spends its whole budget. The flag is not worth trusting in
		// that direction, and a wake is idempotent, so the recovery is
		// to ask for one and dial again rather than hand the user "did
		// not answer ssh" for a machine that is merely frozen
		// (DECISIONS I-822).
		g.routes.Invalidate(login)
		if r2, rerr := g.routes.Lookup(ctx, g.cfg.API, login); rerr == nil && r2 != nil && r2.Resting {
			if werr := g.wake(ctx, s.route.ProjectID, login); werr == nil {
				d2ctx, cancel2 := context.WithTimeout(ctx, g.cfg.DialTimeout)
				defer cancel2()
				nc, err = g.cfg.Dial(d2ctx, "tcp", net.JoinHostPort(s.route.GuestIP, strconv.Itoa(g.cfg.GuestPort)))
				dctx = d2ctx
			}
		}
	}
	if err != nil {
		return nil, nil, nil, &dialError{reason: "tcp", err: err}
	}
	// The handshake gets what is left of DialTimeout. Not a socket
	// deadline: that had to be cleared after the handshake, and a
	// handshake finishing just inside it could lose the race to its own
	// deadline, leaving the guest connection to fail its next read ("guest:
	// read tcp ...: i/o timeout"); it was also set from cfg.Clock, which
	// tests move. A timer that closes the socket only while the handshake
	// is still running has no such window.
	var hsMu sync.Mutex
	hsDone, hsTimedOut := false, false
	hsTimer := time.AfterFunc(time.Until(dialDeadline(dctx)), func() {
		hsMu.Lock()
		defer hsMu.Unlock()
		if !hsDone {
			hsTimedOut = true
			_ = nc.Close() // ends the handshake's reads and writes
		}
	})
	ccfg := &ssh.ClientConfig{
		User:            "dev",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: checker.CheckHostKey,
		Timeout:         g.cfg.DialTimeout,
	}
	// The address passed here is what CheckHostKey takes the expected
	// principal from: the login name, not the guest's address.
	c, chans, reqs, err := ssh.NewClientConn(nc, s.slug+"."+s.handle+":"+strconv.Itoa(g.cfg.GuestPort), ccfg)
	hsTimer.Stop()
	hsMu.Lock()
	hsDone = true
	timedOut := hsTimedOut
	hsMu.Unlock()
	if err == nil && timedOut {
		_ = c.Close() // finished as the timer closed its socket: unusable
		err = errHandshakeTimeout
	}
	if err != nil {
		_ = nc.Close() // the handshake failed; the socket is useless
		if timedOut {
			err = errHandshakeTimeout
		}
		return nil, nil, nil, &dialError{reason: "handshake", err: err}
	}
	return c, chans, reqs, nil
}

var errHandshakeTimeout = errors.New("guest ssh handshake timed out")

// dialDeadline is the dial context's deadline (it always has one).
func dialDeadline(ctx context.Context) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Now().Add(10 * time.Second)
	}
	return d
}

type dialError struct {
	reason string
	err    error
}

func (e *dialError) Error() string { return e.reason + ": " + e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

// dialFailure maps a dial error to the log reason and the user's message
// (§5.3, §6). Addresses never reach either.
func dialFailure(err error) (reason, msg string) {
	var de *dialError
	if !errors.As(err, &de) {
		return "unknown", MsgNotReady
	}
	switch de.reason {
	case "wake":
		// A machine resting as a save its Mac cannot read now: the api
		// says what it waits for, in its own words (DECISIONS I-1712).
		var ae *APIError
		if errors.As(de.err, &ae) && ae.Code == "conflict" && ae.Message != "" {
			return "wake_waits", ae.Message
		}
		// A frozen machine whose plan's memory is in use (DECISIONS
		// I-1934): the api's sentence is the start's, which names the
		// machines using it and the way out.
		if errors.As(de.err, &ae) && ae.Code == "payment_required" && ae.Message != "" {
			return "wake_plan_limit", ae.Message
		}
		// A failure, not a machine that is not ready: the processes are
		// all still there and the machine did not resume (I-818).
		return "wake_failed", MsgWakeFailed
	case "cert", "ca":
		return de.reason, MsgControlPlane
	case "tcp":
		switch {
		case errors.Is(de.err, syscall.EHOSTUNREACH), errors.Is(de.err, syscall.ENETUNREACH):
			return "no_route", "cannot reach environment: no route to host"
		case errors.Is(de.err, syscall.ECONNREFUSED):
			return "refused", MsgNotReady
		}
		var ne net.Error
		if errors.As(de.err, &ne) && ne.Timeout() {
			return "timeout", MsgNotReady
		}
		return "tcp", MsgNotReady
	default:
		return "handshake", MsgNotReady
	}
}

// refuse answers each session the client opens with msg on stderr and exit
// status 255, so an interactive user or a scripted CLI sees why the guest
// could not be reached. It keeps the connection until the client hangs up
// (so the exit status is delivered), a grace period passes, or ctx ends;
// closing the transport the instant the channel closes would cut delivery
// off and the client would see only EOF.
func (s *session) refuse(ctx context.Context, msg string) {
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	defer func() { _ = s.conn.Close() }()
	go func() {
		for req := range s.reqs {
			if req.WantReply {
				_ = req.Reply(false, nil) // no global request is honoured on a refused connection
			}
		}
	}()
	for {
		select {
		case nc, ok := <-s.chans:
			if !ok {
				return // the client hung up
			}
			if nc.ChannelType() != "session" {
				s.reject(nc, ssh.ConnectionFailed, msg)
				continue
			}
			ch, reqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go s.refuseSession(ch, reqs, msg)
		case <-deadline.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// refuseSession delivers the message and a 255 exit on one session channel.
func (s *session) refuseSession(ch ssh.Channel, reqs <-chan *ssh.Request, msg string) {
	// Reply to the client's requests (exec, pty-req, shell) so it proceeds
	// to read output, then send the message once the command request has
	// been seen.
	sent := false
	deliver := func() {
		if sent {
			return
		}
		sent = true
		_, _ = fmt.Fprintf(ch.Stderr(), "%s\r\n", msg) // best effort: the peer may be gone
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{255}))
		_ = ch.Close()
	}
	for req := range reqs {
		switch req.Type {
		case "exec", "shell", "subsystem":
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			deliver()
		default:
			if req.WantReply {
				_ = req.Reply(true, nil) // pty-req, env, window-change: accepted so the message shows on a pty
			}
		}
	}
	deliver() // a client that opened a session without a command still gets the message
}

func (s *session) reject(nc ssh.NewChannel, reason ssh.RejectionReason, msg string) {
	if err := nc.Reject(reason, msg); err != nil {
		s.log.Debug("channel reject failed", "event", "relay", "err", err.Error())
	}
}

// claim takes one of the user's channel slots, shared by all of the
// user's connections (DefaultMaxChannelsPerUser); release gives it back.
func (s *session) claim() bool {
	if s.gw.channels.acquire(s.user) {
		return true
	}
	s.gw.cfg.Metrics.ChannelsRefusedTotal.Inc()
	s.log.Warn("channel refused: the user's channel budget is full", "event", "channel_refused", "limit", s.gw.cfg.MaxChannelsPerUser)
	return false
}

func (s *session) release() { s.gw.channels.release(s.user) }

// msgChannels is the refusal OpenSSH prints as "open failed: resource
// shortage: ..." on the client that asked.
func (s *session) msgChannels() string {
	return fmt.Sprintf("repose: you have %d channels open across your connections; close some port forwards and try again", s.gw.cfg.MaxChannelsPerUser)
}

// clientChannel relays a channel the client opened to the guest.
func (s *session) clientChannel(ctx context.Context, nc ssh.NewChannel) {
	if !clientChannelTypes[nc.ChannelType()] {
		s.reject(nc, ssh.UnknownChannelType, "channel type not relayed by the gateway")
		return
	}
	if !s.claim() {
		s.reject(nc, ssh.ResourceShortage, s.msgChannels())
		return
	}
	relayed := false
	defer func() {
		if !relayed {
			s.release()
		}
	}()
	gch, greqs, err := s.guest.OpenChannel(nc.ChannelType(), nc.ExtraData())
	if err != nil {
		var oe *ssh.OpenChannelError
		if errors.As(err, &oe) {
			s.reject(nc, oe.Reason, oe.Message)
		} else {
			s.reject(nc, ssh.ConnectionFailed, "guest: "+err.Error())
		}
		return
	}
	cch, creqs, err := nc.Accept()
	if err != nil {
		_ = gch.Close() // the client withdrew; drop the guest half
		return
	}
	isSession := nc.ChannelType() == "session"
	relayed = true
	s.relays.Add(1)
	go func() {
		defer s.relays.Done()
		defer s.release()
		s.pipe(cch, creqs, gch, greqs, isSession)
	}()
}

// guestChannel relays a channel the guest opened (a remote forward) back
// to the client. An agent channel is rejected (I-247).
func (s *session) guestChannel(ctx context.Context, nc ssh.NewChannel) {
	if !guestChannelTypes[nc.ChannelType()] {
		s.reject(nc, ssh.Prohibited, "channel type not relayed by the gateway")
		return
	}
	if !s.claim() {
		s.reject(nc, ssh.ResourceShortage, s.msgChannels())
		return
	}
	relayed := false
	defer func() {
		if !relayed {
			s.release()
		}
	}()
	cch, creqs, err := s.conn.OpenChannel(nc.ChannelType(), nc.ExtraData())
	if err != nil {
		var oe *ssh.OpenChannelError
		if errors.As(err, &oe) {
			s.reject(nc, oe.Reason, oe.Message)
		} else {
			s.reject(nc, ssh.ConnectionFailed, "client: "+err.Error())
		}
		return
	}
	gch, greqs, err := nc.Accept()
	if err != nil {
		_ = cch.Close() // the guest withdrew; drop the client half
		return
	}
	relayed = true
	s.relays.Add(1)
	go func() {
		defer s.relays.Done()
		defer s.release()
		s.pipe(cch, creqs, gch, greqs, false)
	}()
}

// pipe relays data, extended data (stderr) and channel requests both ways
// between a client channel and a guest channel until both are torn down.
//
// The ordering that matters, learned from the SSH channel lifecycle:
//   - A program like `cat` needs stdin EOF while it may still be writing, so
//     the half-close towards a side is sent as soon as that side's inbound
//     data ends (CloseWrite), not at full close.
//   - An OpenSSH-style client surfaces exit-status only when the channel's
//     request stream closes, which happens on CHANNEL_CLOSE. So each
//     destination is fully closed as soon as its *source* channel is drained
//     (data ended and its request stream ended), rather than waiting for the
//     far side to close first, which would deadlock: the client will not
//     close until it has the exit status, and the exit status does not
//     surface until the gateway closes the channel to it.
func (s *session) pipe(cch ssh.Channel, creqs <-chan *ssh.Request, gch ssh.Channel, greqs <-chan *ssh.Request, isSession bool) {
	var wg sync.WaitGroup

	var c2gData, g2cData sync.WaitGroup
	var creqsDone, greqsDone sync.WaitGroup
	c2gData.Add(2)
	g2cData.Add(2)
	creqsDone.Add(1)
	greqsDone.Add(1)
	// exited closes once a session's exit-status or exit-signal has been
	// relayed to the client, or the guest's request stream has ended.
	exited := make(chan struct{})
	var exitOnce sync.Once
	markExited := func() { exitOnce.Do(func() { close(exited) }) }

	var chToGuest, chToClient atomic.Int64
	copyStream := func(group *sync.WaitGroup, dst io.Writer, src io.Reader, counter *atomic.Int64) {
		defer wg.Done()
		defer group.Done()
		n, _ := io.Copy(dst, src) // ends on EOF or when the channel is closed
		counter.Add(n)
	}
	wg.Add(4)
	go copyStream(&c2gData, gch, cch, &chToGuest)
	go copyStream(&c2gData, gch.Stderr(), cch.Stderr(), &chToGuest)
	go copyStream(&g2cData, cch, gch, &chToClient)
	go copyStream(&g2cData, cch.Stderr(), gch.Stderr(), &chToClient)

	// started closes once the guest has answered a session's exec, shell
	// or subsystem request, or the client's request stream has ended.
	started := make(chan struct{})
	var startOnce sync.Once
	markStarted := func() { startOnce.Do(func() { close(started) }) }

	// The client's inbound data (stdin) is done: let the guest see EOF while
	// it may still be producing output. A client sends no extended data, so
	// waiting for both never blocks a normal client.
	//
	// For a session, the EOF waits for the guest's answer to the command
	// request (DECISIONS I-740). An OpenSSH client with stdin from
	// /dev/null sends EOF right after its exec, without waiting for the
	// reply; relayed from two goroutines, the EOF could reach the guest's
	// sshd first, where a session with no command yet has no stdin to
	// close, and the command's stdin then never ended (`cat` hung).
	go func() {
		c2gData.Wait()
		if isSession {
			<-started
		}
		_ = gch.CloseWrite() // an error means the guest already closed
	}()
	// The same half-close towards the client. For a session this is what
	// sshd does after the program's stdout ends; for a channel the guest
	// opened (the agent) it is the only way the client learns the guest's
	// side is done: OpenSSH's client keeps its agent socket open until it
	// sees EOF, sends its own EOF only then, and sshd sends CHANNEL_CLOSE
	// only after both directions are closed. Without this the agent channel
	// stayed half-open and an exec with -A never returned (DECISIONS I-110).
	//
	// For a session, the EOF waits for the exit status (DECISIONS I-212).
	// sshd sends EOF when the program's output drains and the exit status
	// when it reaps the child, a moment later; an OpenSSH client whose stdin
	// is already closed answers EOF with CHANNEL_CLOSE at once, and after
	// that nothing more reaches it. Relayed from two goroutines, the EOF
	// often won and the client reported 255. Exit status before EOF is
	// valid SSH (sshd itself sends it that way when the child is reaped
	// first).
	go func() {
		g2cData.Wait()
		if isSession {
			<-exited
		}
		_ = cch.CloseWrite() // an error means the client already closed
	}()

	// Closing cch (a full CHANNEL_CLOSE) is what surfaces exit-status to the
	// client. It must come after two things beyond the guest being done:
	//   - all guest->client data is flushed (g2cData), and
	//   - no reply to a client channel request is still in flight on cch.
	// The reply to a client's exec travels on cch; a fast guest can finish
	// and close before that reply is delivered, and closing cch first fails
	// the client's request with EOF and discards the buffered output. The
	// mutex below hands the close to whichever of the two finishes last.
	var mu sync.Mutex
	inflight := 0
	guestDone := false
	closed := false
	tryClose := func() { // mu held
		if guestDone && inflight == 0 && !closed {
			closed = true
			_ = cch.Close()
		}
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		defer creqsDone.Done()
		defer markStarted()
		for req := range creqs {
			mu.Lock()
			inflight++
			mu.Unlock()
			s.forwardChannelRequest(req, gch, isSession, true) // reply lands on cch
			switch req.Type {
			case "exec", "shell", "subsystem":
				markStarted()
			}
			mu.Lock()
			inflight--
			tryClose()
			mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		defer greqsDone.Done()
		defer markExited()
		for req := range greqs {
			if req.Type == "keepalive@openssh.com" {
				// sshd's ClientAliveInterval asks whether the gateway, its
				// client, is alive; the gateway answers. Relayed, it held
				// every later request of the channel (the exit status
				// among them) on a round trip to the laptop.
				s.reply(req, true)
				continue
			}
			s.forwardChannelRequest(req, cch, isSession, false)
			if req.Type == "exit-status" || req.Type == "exit-signal" {
				markExited()
			}
		}
	}()

	go func() {
		greqsDone.Wait()
		g2cData.Wait()
		mu.Lock()
		guestDone = true
		tryClose()
		mu.Unlock()
	}()
	go func() {
		creqsDone.Wait()
		c2gData.Wait()
		_ = gch.Close() // the client is done
	}()

	wg.Wait()
	// Add each channel's counts to the session totals (for session_close,
	// DECISIONS I-2086) and to the Prometheus counter without zeroing the
	// session totals.
	tg := chToGuest.Load()
	tc := chToClient.Load()
	s.toGuest.Add(tg)
	s.toClient.Add(tc)
	s.gw.cfg.Metrics.RelayBytesTotal.WithLabelValues("client_to_guest").Add(float64(tg))
	s.gw.cfg.Metrics.RelayBytesTotal.WithLabelValues("guest_to_client").Add(float64(tc))
}

// forwardChannelRequest sends one channel request to the other side with
// WantReply honoured. `env` is filtered on the way to the guest; X11 and
// agent forwarding are refused (I-247).
func (s *session) forwardChannelRequest(req *ssh.Request, to ssh.Channel, isSession, toGuest bool) {
	if toGuest && isSession {
		switch req.Type {
		case "env":
			if _, ok := filterEnv(req.Payload); !ok {
				s.reply(req, false)
				return
			}
		case "x11-req", "auth-agent-req@openssh.com":
			s.reply(req, false)
			return
		}
	}
	ok, err := to.SendRequest(req.Type, req.WantReply, req.Payload)
	if err != nil {
		// The far side went away mid-request; the connection is tearing down.
		s.reply(req, false)
		return
	}
	s.reply(req, ok)
}

func (s *session) reply(req *ssh.Request, ok bool) {
	if !req.WantReply {
		return
	}
	if err := req.Reply(ok, nil); err != nil {
		s.log.Debug("request reply failed", "event", "relay", "err", err.Error())
	}
}

// forwardGlobal relays a global request from the client to the guest:
// tcpip-forward and its cancel, no-more-sessions, and anything else the
// guest may understand. Keepalives are answered here.
func (s *session) forwardGlobal(req *ssh.Request, to ssh.Conn) {
	if req.Type == "keepalive@openssh.com" {
		s.reply(req, true)
		return
	}
	ok, payload, err := to.SendRequest(req.Type, req.WantReply, req.Payload)
	if err != nil {
		s.reply(req, false)
		return
	}
	if req.WantReply {
		if err := req.Reply(ok, payload); err != nil {
			s.log.Debug("global reply failed", "event", "relay", "err", err.Error())
		}
	}
}

// guestGlobal handles a global request from the guest's sshd. Its
// keepalives are answered; hostkeys-00@openssh.com is not forwarded (the
// client must not learn the guest's keys as the gateway's); nothing else
// is expected from a server.
func (s *session) guestGlobal(req *ssh.Request) {
	switch req.Type {
	case "keepalive@openssh.com":
		s.reply(req, true)
	default:
		s.reply(req, false)
	}
}

// keepalive sends keepalive@openssh.com to both sides and ends the
// session when a side stops answering for three intervals. A guest that
// is slow to answer (thrashing in swap, held by its cpu.max) keeps that
// whole wait. A guest whose VM stopped under the session (the
// out-of-memory rule on a host of the user's own, a stop from another
// laptop) sends no reset, and the session held `repose exec` for two
// minutes before it ended (ENG-419, DECISIONS I-2026). So the guest is
// asked three times as often, and while an answer is late the api is
// asked about the machine each time a ping would have gone: a machine
// that is no longer running ends the session then. The api is never
// asked while the guest answers.
func (s *session) keepalive(ctx context.Context, cancel context.CancelFunc) {
	every := s.gw.cfg.Keepalive
	go s.keepaliveSide(ctx, cancel, s.guest, max(every/3, time.Millisecond), 3*every, s.machineStopped)
	s.keepaliveSide(ctx, cancel, s.conn, every, 3*every, nil)
}

// endGuestGone is a relay ended because the api said the guest's
// machine stopped while its sshd did not answer (ENG-419).
const endGuestGone = "guest_gone"

// machineStopped asks the api whether the session's machine still runs.
// Only a clear answer that it does not counts: an api that does not
// answer, or a host it cannot reach, leaves the session to the silence
// limit.
func (s *session) machineStopped(ctx context.Context) bool {
	actx, cancel := context.WithTimeout(ctx, max(s.gw.cfg.Keepalive/3, time.Second))
	defer cancel()
	st, err := s.gw.cfg.API.ProjectState(actx, s.route.ProjectID)
	return err == nil && st.State != "" && st.State != "running"
}

// keepaliveSide pings one side of the relay every interval and ends the
// relay when an answer takes longer than wait or, while one is late,
// stopped says the machine no longer runs.
func (s *session) keepaliveSide(ctx context.Context, cancel context.CancelFunc, c ssh.Conn, every, wait time.Duration, stopped func(context.Context) bool) {
	t := time.NewTicker(every)
	defer t.Stop()
	side := map[bool]string{true: "guest", false: "client"}[c == s.guest]
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		switch s.ping(ctx, c, every, wait, stopped) {
		case pingStopped:
			s.log.Info("keepalive unanswered and the machine stopped", "event", "session_close", "reason", endGuestGone, "side", side)
			s.endReason.CompareAndSwap(nil, endGuestGone)
			cancel()
			return
		case pingTimeout:
			s.log.Info("keepalive unanswered", "event", "session_close", "reason", "keepalive", "side", side)
			cancel()
			return
		}
	}
}

type pingResult int

const (
	pingAnswered pingResult = iota
	pingTimeout
	pingStopped
)

// ping sends one keepalive and waits up to wait for its answer. While it
// is late, stopped (when set) is asked every interval.
func (s *session) ping(ctx context.Context, c ssh.Conn, every, wait time.Duration, stopped func(context.Context) bool) pingResult {
	done := make(chan bool, 1)
	go func() {
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		// OpenSSH answers an unknown request with failure; any answer is
		// liveness. Only a transport error means the peer is gone.
		done <- err == nil
	}()
	limit := time.NewTimer(wait)
	defer limit.Stop()
	var late <-chan time.Time
	if stopped != nil {
		t := time.NewTicker(every)
		defer t.Stop()
		late = t.C
	}
	for {
		select {
		case ok := <-done:
			if ok {
				return pingAnswered
			}
			return pingTimeout
		case <-limit.C:
			return pingTimeout
		case <-late:
			if stopped(ctx) {
				return pingStopped
			}
		case <-ctx.Done():
			return pingAnswered
		}
	}
}

// report posts the session event with one retry; a failure is a log line
// (§5.5).
// report posts one session event, synchronously, retrying once only when
// the request never reached the api (a connection error): a retry after a
// timeout or a refused answer could deliver the same event twice, and the
// api's `/internal/sessions` is what feeds the ssh_sessions signal (I-123).
func (s *session) report(ctx context.Context, opened bool) {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = s.gw.cfg.API.ReportSession(rctx, s.route.ProjectID, opened, s.serial, s.id)
		cancel()
		var ne *net.OpError
		if err == nil || !errors.As(err, &ne) {
			break
		}
	}
	if err != nil {
		s.log.Warn("session report failed", "event", "route_fail", "reason", "sessions", "opened", opened, "err", err.Error())
	}
}

// newSessionID is a relay's id in the session reports (I-176): 16 random
// bytes in hex, never derived from anything the user sent.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails on Linux (it panics instead)
	return hex.EncodeToString(b[:])
}

// wake asks the api to resume a machine that rests and waits for it,
// under WakeTimeout (DECISIONS I-818). One wake per project at a time,
// however many connections ask at once; the route cache entry goes as
// soon as one succeeds, so the next connection does not ask again on a
// five-second-old flag.
func (g *Gateway) wake(ctx context.Context, projectID, login string) error {
	started := g.cfg.Clock()
	err := g.wakes.Do(ctx, projectID, func() error {
		wctx, cancel := context.WithTimeout(ctx, g.cfg.WakeTimeout)
		defer cancel()
		res, err := g.cfg.API.Wake(wctx, projectID, "connect")
		if err != nil {
			return err
		}
		g.routes.Invalidate(login)
		g.log.Info("machine woken for a connection", "event", "guest_wake", "project_id", projectID,
			"was_resting", res.WasResting, "wake_ms", int(res.WakeMs), "waited_ms", g.cfg.Clock().Sub(started).Milliseconds())
		return nil
	})
	if err != nil {
		g.log.Warn("machine did not wake", "event", "guest_wake_fail", "project_id", projectID,
			"waited_ms", g.cfg.Clock().Sub(started).Milliseconds(), "err", err.Error())
	}
	return err
}
