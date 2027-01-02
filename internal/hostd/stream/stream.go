// Package stream holds the Session stream to the api: dial with the host
// certificate, Hello from bbolt, heartbeats every 15 s, commands down to
// the Manager, results, events, samples and build logs up. Any error
// reconnects with backoff 1, 2, 4, 8, 16, 30, 30... seconds plus jitter.
// Samples are buffered for 60 minutes across an outage; events are kept
// until the api acks them.
package stream

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/metrics"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/obs/instrument"
)

// Host is what the stream needs from the guest Manager.
type Host interface {
	Hello() *hostdv1.Hello
	Heartbeat() *hostdv1.Heartbeat
	Dispatch(cmd *hostdv1.Command)
}

// Dialer opens a Session; the default dials gRPC over mTLS, tests use an
// in-process server.
type Dialer interface {
	Dial(ctx context.Context) (hostdv1.HostService_SessionClient, func(), error)
}

// GRPCDialer dials the api with the host's client certificate.
type GRPCDialer struct {
	Addr string
	TLS  *tls.Config
	// NetDial, when set, opens the connection under gRPC: on macOS the api's
	// hub address is reached through hostd's own WireGuard netstack
	// (unet.Edge.DialContext, DECISIONS I-1670). Nil is gRPC's own dial,
	// as on every Linux host.
	NetDial func(ctx context.Context, addr string) (net.Conn, error)
}

// Dial implements Dialer.
func (d GRPCDialer) Dial(ctx context.Context) (hostdv1.HostService_SessionClient, func(), error) {
	// instrument.GRPCDialOptions puts the Session stream in a trace when an OTLP
	// endpoint is configured, and costs one context value per RPC when it is
	// not (docs/workstreams/10-observability.md §5 "Traces").
	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(d.TLS)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
	}, instrument.GRPCDialOptions()...)
	if d.NetDial != nil {
		// A Mac's dial goes through its own WireGuard (I-1670), which the
		// edge peers within its 30 s sync after a registration: a 3 s
		// connect window retries within seconds of the peer appearing,
		// where gRPC's 20 s default left a just-joined Mac waiting up to
		// 20 s more (d2-core, 2026-11-27). Linux keeps the default.
		opts = append(opts, grpc.WithContextDialer(d.NetDial),
			grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 10 * time.Second}, MinConnectTimeout: 3 * time.Second}))
	}
	conn, err := grpc.NewClient(d.Addr, opts...)
	if err != nil {
		return nil, nil, err
	}
	s, err := hostdv1.NewHostServiceClient(conn).Session(ctx)
	if err != nil {
		_ = conn.Close() // the dial error is what matters
		return nil, nil, err
	}
	return s, func() { _ = conn.Close() }, nil // closing a connection we are abandoning; nothing to report
}

// Config tunes the stream.
type Config struct {
	HeartbeatInterval time.Duration
	SampleBuffer      int
	MaxBackoff        time.Duration
	// FirstMaxBackoff caps the wait between tries until the stream has
	// connected once, where set (0 is MaxBackoff): a Mac just registered
	// waits for the edge to peer its new key within the edge's 30 s sync,
	// and a wait grown to 10 s found it late (d2-core, 2026-11-27).
	FirstMaxBackoff time.Duration
	// Backoff overrides the schedule (tests).
	BackoffBase time.Duration
	// OnPermissionDenied fires when api refuses Session with PermissionDenied
	// (host retired or lost) so localedge shuts down immediately (DECISIONS I-3041).
	OnPermissionDenied func()
	// OnHeartbeatSent fires after each Heartbeat is sent on an active stream.
	OnHeartbeatSent func()
}

// Stream is the running connection manager. It implements guest.Emitter.
type Stream struct {
	cfg Config
	// everConnected is set by the first connected session
	// (FirstMaxBackoff).
	everConnected atomic.Bool
	dialer        Dialer
	host          Host
	metrics       *metrics.M
	log           *slog.Logger

	out       chan *hostdv1.HostMessage
	mu        sync.Mutex
	events    map[string]*hostdv1.Event
	eventList []string
	// Guest-originated events wait in their own list with their own cap, so
	// a guest that floods cannot evict a host's state change or snapshot
	// event, and they never block on out (I-445). guestSent marks the ones
	// sent on the current session.
	guestList []string
	guestSent map[string]bool
	guestKick chan struct{}
	samples   []*hostdv1.Samples
	kick      chan struct{}
	hbKick    chan struct{}
	connected bool
	reconnect chan struct{}
	dropped   uint64
}

// New builds a Stream.
func New(cfg Config, dialer Dialer, host Host, m *metrics.M, log *slog.Logger) *Stream {
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 15 * time.Second
	}
	if cfg.SampleBuffer == 0 {
		cfg.SampleBuffer = 60
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = 30 * time.Second
	}
	if cfg.BackoffBase == 0 {
		cfg.BackoffBase = time.Second
	}
	if log == nil {
		log = obs.Nop(obs.ComponentHostd)
	}
	return &Stream{
		cfg: cfg, dialer: dialer, host: host, metrics: m, log: log,
		out: make(chan *hostdv1.HostMessage, 8192), events: map[string]*hostdv1.Event{},
		kick: make(chan struct{}, 1), hbKick: make(chan struct{}, 1), reconnect: make(chan struct{}, 1),
		guestSent: map[string]bool{}, guestKick: make(chan struct{}, 1),
	}
}

// KickHeartbeat requests an immediate Heartbeat on the active session.
func (s *Stream) KickHeartbeat() {
	select {
	case s.hbKick <- struct{}{}:
	default:
	}
}

// Connected reports whether a session is open.
func (s *Stream) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected
}

// Reconnect drops the current session (certificate rotation).
func (s *Stream) Reconnect() {
	select {
	case s.reconnect <- struct{}{}:
	default:
	}
}

// Result implements guest.Emitter. Results are already in bbolt; a send
// that never happens is replayed on the api's request after Hello.
func (s *Stream) Result(res *hostdv1.Result) {
	s.out <- &hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Result{Result: res}}
}

// Caps on events awaiting an ack, host-originated and guest-originated.
const (
	MaxHostEvents  = 10000
	MaxGuestEvents = 2000
)

// Event implements guest.Emitter: kept until acked.
func (s *Stream) Event(ev *hostdv1.Event) {
	s.mu.Lock()
	s.events[ev.EventId] = ev
	s.eventList, _ = s.push(s.eventList, ev.EventId, MaxHostEvents)
	s.setPending()
	s.mu.Unlock()
	s.out <- &hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Event{Event: ev}}
}

// GuestEvent implements guest.Emitter for an event a guest's notification
// raised. It never blocks; it reports false when the guest list was full and
// its oldest unacked event was dropped to make room.
func (s *Stream) GuestEvent(ev *hostdv1.Event) bool {
	s.mu.Lock()
	s.events[ev.EventId] = ev
	var evicted bool
	s.guestList, evicted = s.push(s.guestList, ev.EventId, MaxGuestEvents)
	s.setPending()
	s.mu.Unlock()
	select {
	case s.guestKick <- struct{}{}:
	default:
	}
	return !evicted
}

// push appends id to list, dropping acked ids and then the oldest unacked
// one when the list is past max. Called with mu held.
func (s *Stream) push(list []string, id string, max int) ([]string, bool) {
	list = append(list, id)
	if len(list) <= max {
		return list, false
	}
	live := list[:0]
	for _, x := range list {
		if _, ok := s.events[x]; ok {
			live = append(live, x)
		} else {
			delete(s.guestSent, x)
		}
	}
	list = live
	if len(list) <= max {
		return list, false
	}
	old := list[0]
	delete(s.events, old)
	delete(s.guestSent, old)
	return list[1:], true
}

func (s *Stream) setPending() {
	if s.metrics != nil {
		s.metrics.EventsPending.Set(float64(len(s.events)))
	}
}

// sendGuestEvents sends the guest events not yet sent on this session.
func (s *Stream) sendGuestEvents(sess hostdv1.HostService_SessionClient) error {
	s.mu.Lock()
	var todo []*hostdv1.Event
	for _, id := range s.guestList {
		if ev, ok := s.events[id]; ok && !s.guestSent[id] {
			todo = append(todo, ev)
			s.guestSent[id] = true
		}
	}
	s.mu.Unlock()
	for _, ev := range todo {
		if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Event{Event: ev}}); err != nil {
			return err
		}
	}
	return nil
}

// Samples implements guest.Emitter: buffered, oldest dropped past the cap.
func (s *Stream) Samples(sm *hostdv1.Samples) {
	s.mu.Lock()
	s.samples = append(s.samples, sm)
	for len(s.samples) > s.cfg.SampleBuffer {
		s.samples = s.samples[1:]
		s.dropped++
		if s.metrics != nil {
			s.metrics.SamplesDroppedTotal.Inc()
		}
	}
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// BuildLog implements guest.Emitter; a full queue drops the line rather
// than stalling the build.
func (s *Stream) BuildLog(commandID string, seq uint64, line string) {
	msg := &hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Log{Log: &hostdv1.BuildLog{CommandId: commandID, Seq: seq, Line: line}}}
	select {
	case s.out <- msg:
	default:
	}
}

// Dropped is the count of samples dropped from the buffer.
func (s *Stream) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

func (s *Stream) setConnected(v bool) {
	if v {
		s.everConnected.Store(true)
	}
	s.mu.Lock()
	s.connected = v
	s.mu.Unlock()
	if s.metrics != nil {
		if v {
			s.metrics.StreamConnected.Set(1)
		} else {
			s.metrics.StreamConnected.Set(0)
		}
	}
}

// Run keeps a session open until ctx ends.
func (s *Stream) Run(ctx context.Context) {
	attempt := 0
	for {
		if ctx.Err() != nil {
			return
		}
		err := s.session(ctx)
		s.setConnected(false)
		if err != nil && status.Code(err) == codes.PermissionDenied && s.cfg.OnPermissionDenied != nil {
			s.cfg.OnPermissionDenied()
		}
		if ctx.Err() != nil {
			return
		}
		if s.metrics != nil {
			s.metrics.StreamReconnectsTotal.Inc()
		}
		d := s.backoff(attempt)
		if f := s.cfg.FirstMaxBackoff; f > 0 && !s.everConnected.Load() && d > f {
			d = f
		}
		attempt++
		if err != nil {
			s.log.Warn("stream disconnected", "event", "stream_disconnect", "err", err.Error(), "retry_ms", d.Milliseconds())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
	}
}

func (s *Stream) backoff(attempt int) time.Duration {
	d := s.cfg.BackoffBase << uint(attempt)
	if attempt > 10 || d > s.cfg.MaxBackoff {
		d = s.cfg.MaxBackoff
	}
	jitter := time.Duration(rand.Int63n(int64(d)/4 + 1))
	return d + jitter
}

func (s *Stream) session(ctx context.Context) error {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sess, closeFn, err := s.dialer.Dial(sctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Hello{Hello: s.host.Hello()}}); err != nil {
		// In gRPC bidi streams, Send returns io.EOF when the server closes the
		// stream with a non-OK status (such as PermissionDenied for a retired
		// host); call Recv to retrieve the actual gRPC status error.
		if errors.Is(err, io.EOF) {
			if _, rerr := sess.Recv(); rerr != nil {
				return rerr
			}
		}
		return err
	}
	s.setConnected(true)
	s.log.Info("stream connected", "event", "stream_connect")

	var wg sync.WaitGroup
	sendErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		sendErr <- s.sender(sctx, sess)
	}()
	recvErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		recvErr <- s.receiver(sctx, sess)
	}()
	select {
	case err = <-sendErr:
		// If Send returned io.EOF because the server ended the stream with a
		// gRPC status, give receiver a moment to surface the real status code
		// before cancelling sctx.
		if errors.Is(err, io.EOF) {
			select {
			case rerr := <-recvErr:
				if rerr != nil {
					err = rerr
				}
			case <-time.After(2 * time.Second):
			}
		}
	case err = <-recvErr:
	case <-s.reconnect:
		err = errors.New("reconnect requested")
	case <-ctx.Done():
		err = nil
	}
	cancel()
	wg.Wait()
	return err
}

func (s *Stream) sender(ctx context.Context, sess hostdv1.HostService_SessionClient) error {
	// After Hello: pending events, then buffered samples.
	s.mu.Lock()
	pending := make([]*hostdv1.Event, 0, len(s.events))
	for _, id := range s.eventList {
		if ev, ok := s.events[id]; ok {
			pending = append(pending, ev)
		}
	}
	s.guestSent = map[string]bool{}
	s.mu.Unlock()
	for _, ev := range pending {
		if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Event{Event: ev}}); err != nil {
			return err
		}
	}
	if err := s.sendGuestEvents(sess); err != nil {
		return err
	}
	if err := s.flushSamples(sess); err != nil {
		return err
	}
	hb := time.NewTicker(s.cfg.HeartbeatInterval)
	defer hb.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-hb.C:
			if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: s.host.Heartbeat()}}); err != nil {
				return err
			}
			if s.cfg.OnHeartbeatSent != nil {
				s.cfg.OnHeartbeatSent()
			}
		case <-s.hbKick:
			if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: s.host.Heartbeat()}}); err != nil {
				return err
			}
			if s.cfg.OnHeartbeatSent != nil {
				s.cfg.OnHeartbeatSent()
			}
		case <-s.kick:
			if err := s.flushSamples(sess); err != nil {
				return err
			}
		case <-s.guestKick:
			if err := s.sendGuestEvents(sess); err != nil {
				return err
			}
		case m := <-s.out:
			if ev, ok := m.Msg.(*hostdv1.HostMessage_Event); ok {
				s.mu.Lock()
				_, still := s.events[ev.Event.EventId]
				s.mu.Unlock()
				if !still {
					continue // acked already (sent on a previous session)
				}
			}
			if _, ok := m.Msg.(*hostdv1.HostMessage_Result); ok {
				// A heartbeat ahead of every result: the command may have
				// freed or taken memory (a stop, a destroy, a create), and
				// the api places the next guest from free_mem_bytes, which
				// otherwise lags up to HeartbeatInterval. A restore right
				// after a destroy waited 7 s for it on host-01 (I-409).
				if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: s.host.Heartbeat()}}); err != nil {
					return err
				}
			}
			if err := sess.Send(m); err != nil {
				return err
			}
		}
	}
}

func (s *Stream) flushSamples(sess hostdv1.HostService_SessionClient) error {
	for {
		s.mu.Lock()
		if len(s.samples) == 0 {
			s.mu.Unlock()
			return nil
		}
		sm := s.samples[0]
		s.mu.Unlock()
		if err := sess.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Samples{Samples: sm}}); err != nil {
			return err
		}
		s.mu.Lock()
		if len(s.samples) > 0 && s.samples[0] == sm {
			s.samples = s.samples[1:]
		}
		s.mu.Unlock()
	}
}

func (s *Stream) receiver(ctx context.Context, sess hostdv1.HostService_SessionClient) error {
	for {
		msg, err := sess.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("api closed the stream")
			}
			return err
		}
		switch m := msg.Msg.(type) {
		case *hostdv1.ApiMessage_Command:
			if m.Command != nil {
				s.host.Dispatch(m.Command)
			}
		case *hostdv1.ApiMessage_Ack:
			s.mu.Lock()
			delete(s.events, m.Ack.EventId)
			delete(s.guestSent, m.Ack.EventId)
			s.setPending()
			s.mu.Unlock()
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}
