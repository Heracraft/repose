package gateway

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/obs"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
)

// AuthOutcome classifies an SSH authentication attempt for per-source rate
// limiting (DECISIONS I-599, I-2775).
type AuthOutcome = authOutcome

const (
	AuthOK      = authOK
	AuthFailed  = authFailed
	AuthRefused = authRefused
)

// AuthLimiter wraps the gateway's per-source handshake slot and fail2ban
// limiter so owned-host localedge enforces identical brute-force limits.
type AuthLimiter struct {
	l *limiter
}

// NewAuthLimiter creates a per-source authentication limiter.
func NewAuthLimiter(maxAuthPerIP int, clock func() time.Time) *AuthLimiter {
	if maxAuthPerIP <= 0 {
		maxAuthPerIP = DefaultMaxAuthPerIP
	}
	if clock == nil {
		clock = time.Now
	}
	return &AuthLimiter{l: newLimiter(maxAuthPerIP, clock)}
}

func (a *AuthLimiter) BeginAuth(src string) bool { return a.l.beginAuth(src) }
func (a *AuthLimiter) EndAuth(src string, outcome AuthOutcome) (int, bool) {
	return a.l.endAuth(src, outcome)
}

// SourceKey returns the per-source rate-limit key (IPv4 exact, IPv6 /64).
func SourceKey(addr net.Addr) string { return sourceKey(addr) }

// SourcePrefix returns the privacy-preserving logged prefix for addr.
func SourcePrefix(addr net.Addr) string { return sourcePrefix(addr) }

// ChannelCounter bounds concurrent relayed SSH channels per user.
type ChannelCounter struct {
	k *keyedCounter
}

// NewChannelCounter creates a per-user channel counter capped at maxPerUser.
func NewChannelCounter(maxPerUser int) *ChannelCounter {
	if maxPerUser <= 0 {
		maxPerUser = DefaultMaxChannelsPerUser
	}
	return &ChannelCounter{k: newKeyedCounter(maxPerUser)}
}

// StateMessage formats the canonical gateway banner for a non-running project.
func StateMessage(slug, state string) string { return stateMessage(slug, state) }

// CertUser splits a user certificate's key_id ("<user_id>:<handle>") and
// rejects gateway-suffixed or malformed forms.
func CertUser(keyID string) (userID, handle string, ok bool) { return certUser(keyID) }

// KeysEqual reports whether two SSH public keys are wire-identical.
func KeysEqual(a, b ssh.PublicKey) bool { return keysEqual(a, b) }

// RefuseEarly writes the canonical pre-handshake refusal banner and closes c.
func RefuseEarly(c net.Conn, msg string) {
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = c.Write([]byte("repose gateway: " + msg + "\r\n"))
	_ = c.Close()
}

// RefuseChannels rejects every incoming session channel with msg on stderr and
// exit status 255 (identical to central gateway post-auth refusals).
func RefuseChannels(ctx context.Context, conn *ssh.ServerConn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request, msg string, log *slog.Logger) {
	if log == nil {
		log = obs.Nop(obs.ComponentHostd)
	}
	s := &session{conn: conn, chans: chans, reqs: reqs, log: log}
	s.refuse(ctx, msg)
}

// RelayParams configures a bidirectional SSH relay reusing the central
// gateway's channel filtering, env allowlist, agent-forwarding block,
// direct-streamlocal support (I-2355), keepalives, and clean guest-first drain.
type RelayParams struct {
	Client       *ssh.ServerConn
	ClientChans  <-chan ssh.NewChannel
	ClientReqs   <-chan *ssh.Request
	Guest        ssh.Conn
	GuestChans   <-chan ssh.NewChannel
	GuestReqs    <-chan *ssh.Request
	UserKey      string
	Channels     *ChannelCounter
	Keepalive    time.Duration
	Clock        func() time.Time
	Log          *slog.Logger
	GuestStopped func(context.Context) bool
}

// RelayResult reports byte totals and close reason for one relayed SSH session.
type RelayResult struct {
	BytesToGuest  int64
	BytesToClient int64
	Reason        string
}

// RelayPipes runs a bidirectional SSH relay between Client and Guest until ctx
// is cancelled, either side closes, or keepalives time out.
func RelayPipes(ctx context.Context, p RelayParams) RelayResult {
	if p.Keepalive <= 0 {
		p.Keepalive = 30 * time.Second
	}
	if p.Clock == nil {
		p.Clock = time.Now
	}
	if p.Log == nil {
		p.Log = obs.Nop(obs.ComponentHostd)
	}
	chCounter := p.Channels
	if chCounter == nil {
		chCounter = NewChannelCounter(DefaultMaxChannelsPerUser)
	}
	gw := &Gateway{
		cfg: Config{
			Keepalive: p.Keepalive,
			Clock:     p.Clock,
			Metrics:   obsmetrics.NewGatewayMetrics(obsmetrics.New(obs.ComponentGateway)),
		},
		channels: chCounter.k,
		log:      p.Log,
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &session{
		gw:        gw,
		conn:      p.Client,
		chans:     p.ClientChans,
		reqs:      p.ClientReqs,
		guest:     p.Guest,
		user:      p.UserKey,
		startedAt: p.Clock(),
		log:       p.Log,
		cancel:    cancel,
	}

	var wg sync.WaitGroup
	done := func() { cancel() }
	wg.Add(4)
	go func() {
		defer wg.Done()
		for nc := range s.chans {
			s.clientChannel(rctx, nc)
		}
		done()
	}()
	go func() {
		defer wg.Done()
		for nc := range p.GuestChans {
			s.guestChannel(rctx, nc)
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
		for req := range p.GuestReqs {
			s.guestGlobal(req)
		}
		done()
	}()
	go func() {
		every := p.Keepalive
		go s.keepaliveSide(rctx, cancel, s.guest, max(every/3, time.Millisecond), 3*every, p.GuestStopped)
		s.keepaliveSide(rctx, cancel, s.conn, every, 3*every, nil)
	}()

	<-rctx.Done()
	// Close guest first so buffered guest output drains cleanly to client.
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

	reason, _ := s.endReason.Load().(string)
	if reason == "" {
		reason = "closed"
	}
	return RelayResult{
		BytesToGuest:  s.toGuest.Load(),
		BytesToClient: s.toClient.Load(),
		Reason:        reason,
	}
}
