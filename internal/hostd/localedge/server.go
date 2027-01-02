// Package localedge runs an account-scoped direct SSH listener on private LAN
// and VPN interfaces of owned hosts (DECISIONS I-3041).
//
// Security invariants:
//   - Binds strictly to validated private/VPN interface IPs (RFC1918,
//     CGNAT/Tailscale 100.64.0.0/10, IPv6 ULA), never 0.0.0.0 or [::].
//   - Presents a Host CA certificate signed solely for <host-id>.host.repose.
//   - Authenticates user certificates against platform UserCAPub, enforces
//     single-owner key_id (<owner_id>:<owner_handle>), checks project placement
//     on this host and certificate principals, enforces account-scoped
//     revocations (ending open relays live), and fails closed after
//     OfflineGrace without api contact or on host removal.
//   - Reuses internal/gateway's relay rules (direct-streamlocal@openssh.com
//     for Workspace/Desktop, blocks agent forwarding and guest-initiated
//     forwarded-streamlocal, filters env, enforces 256-channel cap).
package localedge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/gateway"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/localaddr"
	"github.com/heracraft/repose/internal/obs"
)

const (
	// DefaultOfflineGrace matches the central gateway's StaleAfter (1h): while
	// hostd is connected to api, revocations arrive in <1s; if contact with
	// api is lost past OfflineGrace, localedge fails closed for new logins.
	DefaultOfflineGrace = time.Hour

	// ReconcileInterval is how often localedge re-enumerates local private/VPN
	// interfaces to follow DHCP renewals or VPN up/down events. Stream
	// reconnects (wake from sleep or network changes) also reconcile immediately.
	ReconcileInterval = 60 * time.Second

	defaultMaxPreAuth  = 64
	defaultMaxConns    = 64
	defaultDialTimeout = 10 * time.Second
	defaultWakeTimeout = 125 * time.Second
	defaultKeepalive   = 30 * time.Second
	defaultSessionCap  = 24 * time.Hour
	maxCertSpan        = sshca.UserCertTTL + time.Hour
)

// GuestInfo describes a guest managed locally by hostd.
type GuestInfo struct {
	GuestID    string
	ProjectID  string
	UserID     string
	Slug       string
	State      string
	IP         string
	Resting    bool
	Principals []string
}

// GuestBackend is the subset of hostd's guest.Manager that localedge calls.
type GuestBackend interface {
	LookupLocalGuest(slug string) (*GuestInfo, bool)
	WakeLocal(ctx context.Context, guestID string) error
	EnsureLocalUserCA(ctx context.Context, guestID string) error
	LocalSessionDelta(guestID string, delta int)
}

// Options configures a localedge Server.
type Options struct {
	HostID       string
	StateDir     string
	Port         int
	OfflineGrace time.Duration
	Backend      GuestBackend
	// DialGuest dials a guest's SSH port (br-guests TCP on Linux, unet.DialGuestSSH on macOS).
	DialGuest func(ctx context.Context, guestIP string) (net.Conn, error)
	// ReportSession reports local SSH session open/close to api over the gRPC stream.
	ReportSession func(projectID string, certSerial uint64, sessionID string, opened bool)
	// Enumerate overrides localaddr.Enumerate (tests).
	Enumerate func(port int) []string
	// Clock overrides time.Now (tests).
	Clock func() time.Time
	Log   *slog.Logger
}

type syncState struct {
	enabled      bool
	userCA       ssh.PublicKey
	hostCA       ssh.PublicKey
	hostSigner   ssh.Signer
	ownerID      string
	ownerHandle  string
	revoked      map[uint64]struct{}
	lastSync     time.Time
	disableCause string
}

type activeRelay struct {
	serial uint64
	cancel context.CancelFunc
}

// Server serves direct LAN/VPN SSH connections on an owned host.
type Server struct {
	opt     Options
	hostKey *keyPair
	guestCA *localGuestCA
	clock   func() time.Time
	log     *slog.Logger

	limiter  *gateway.AuthLimiter
	channels *gateway.ChannelCounter

	preAuthCur atomic.Int64
	connsCur   atomic.Int64

	stateMu sync.RWMutex
	st      syncState

	lnMu      sync.Mutex
	runCtx    context.Context
	listeners map[string]net.Listener
	addrs     []string

	relaysMu sync.Mutex
	relays   map[*activeRelay]struct{}

	wg sync.WaitGroup
}

// New initializes hostd's local SSH edge keypairs and state. Call Run to bind
// private/VPN listeners and serve connections.
func New(opt Options) (*Server, error) {
	if opt.Port < localaddr.MinPort || opt.Port > 65535 {
		return nil, fmt.Errorf("localedge: invalid port %d", opt.Port)
	}
	if opt.StateDir == "" {
		return nil, errors.New("localedge: state dir required")
	}
	if opt.OfflineGrace <= 0 {
		opt.OfflineGrace = DefaultOfflineGrace
	}
	if opt.Clock == nil {
		opt.Clock = time.Now
	}
	if opt.Enumerate == nil {
		opt.Enumerate = localaddr.Enumerate
	}
	if opt.DialGuest == nil {
		opt.DialGuest = func(ctx context.Context, guestIP string) (net.Conn, error) {
			d := &net.Dialer{Timeout: defaultDialTimeout}
			return d.DialContext(ctx, "tcp", net.JoinHostPort(guestIP, "22"))
		}
	}
	if opt.Log == nil {
		opt.Log = obs.NewLogger(obs.LogOptions{Component: obs.ComponentHostd, Writer: io.Discard})
	}
	hostKey, err := loadOrCreateKey(filepath.Join(opt.StateDir, "local_edge_ed25519"))
	if err != nil {
		return nil, err
	}
	guestCA, err := loadOrCreateGuestCA(opt.StateDir)
	if err != nil {
		return nil, err
	}
	return &Server{
		opt:       opt,
		hostKey:   hostKey,
		guestCA:   guestCA,
		clock:     opt.Clock,
		log:       opt.Log.With("component", "localedge"),
		limiter:   gateway.NewAuthLimiter(gateway.DefaultMaxAuthPerIP, opt.Clock),
		channels:  gateway.NewChannelCounter(gateway.DefaultMaxChannelsPerUser),
		listeners: make(map[string]net.Listener),
		relays:    make(map[*activeRelay]struct{}),
	}, nil
}

// SetBackend attaches the guest Manager after construction (called before Run).
func (s *Server) SetBackend(b GuestBackend) { s.opt.Backend = b }

// SetDialGuest overrides the guest SSH dialer after platform net setup (called before Run).
func (s *Server) SetDialGuest(fn func(ctx context.Context, guestIP string) (net.Conn, error)) {
	if fn != nil {
		s.opt.DialGuest = fn
	}
}

// HostSSHPubKey returns the host's OpenSSH public key line sent in Hello so
// api can sign its <host-id>.host.repose Host CA certificate.
func (s *Server) HostSSHPubKey() string { return s.hostKey.pub }

// LocalGuestCAPub returns the OpenSSH public key line of this host's local
// Guest CA, appended as a second line to /run/repose/user_ca.pub on owned guests.
func (s *Server) LocalGuestCAPub() string { return s.guestCA.PublicLine() }

// LocalAddrs returns the sorted list of private/VPN ip:port endpoints
// localedge is currently listening on.
func (s *Server) LocalAddrs() []string {
	s.lnMu.Lock()
	defer s.lnMu.Unlock()
	if len(s.addrs) == 0 {
		return nil
	}
	out := make([]string, len(s.addrs))
	copy(out, s.addrs)
	return out
}

// ApplySync applies a SyncLocalEdge command from api, updating verification
// keys, the signed <host-id>.host.repose host certificate, and account-scoped
// revocations, and terminating any open relays whose certificate was revoked
// or if localedge was disabled.
func (s *Server) ApplySync(cmd *hostdv1.SyncLocalEdge) error {
	if cmd == nil {
		return errors.New("nil SyncLocalEdge")
	}
	if !cmd.GetEnabled() {
		s.Disable("api_disabled")
		return nil
	}
	userCA, err := sshca.ParsePublicKey(cmd.GetUserCaPub())
	if err != nil {
		return fmt.Errorf("parse user_ca_pub: %w", err)
	}
	hostCA, err := sshca.ParsePublicKey(cmd.GetHostCaPub())
	if err != nil {
		return fmt.Errorf("parse host_ca_pub: %w", err)
	}
	certPub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(cmd.GetHostCert()))
	if err != nil {
		return fmt.Errorf("parse host_cert: %w", err)
	}
	cert, ok := certPub.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.HostCert {
		return errors.New("host_cert is not an SSH host certificate")
	}
	hostSigner, err := ssh.NewCertSigner(cert, s.hostKey.signer)
	if err != nil {
		return fmt.Errorf("bind host_cert to host key: %w", err)
	}
	rev := make(map[uint64]struct{}, len(cmd.GetRevokedSerials()))
	for _, ser := range cmd.GetRevokedSerials() {
		if ser > 0 {
			rev[uint64(ser)] = struct{}{}
		}
	}
	s.stateMu.Lock()
	s.st = syncState{
		enabled:     true,
		userCA:      userCA,
		hostCA:      hostCA,
		hostSigner:  hostSigner,
		ownerID:     cmd.GetOwnerId(),
		ownerHandle: cmd.GetOwnerHandle(),
		revoked:     rev,
		lastSync:    s.clock(),
	}
	s.stateMu.Unlock()

	s.endRevoked(rev)
	s.log.Info("local edge synced", "event", "local_edge_sync", "revoked", len(rev))
	return nil
}

// TouchSync refreshes lastSync while hostd's stream to api is healthy (called
// on successful Heartbeat) so the offline grace window starts only when api
// connectivity actually drops.
func (s *Server) TouchSync() {
	s.stateMu.Lock()
	if s.st.enabled && s.st.hostSigner != nil {
		s.st.lastSync = s.clock()
	}
	s.stateMu.Unlock()
}

// Disable immediately refuses new local SSH connections and terminates all
// active local relays (e.g. when the host is removed or suspended).
func (s *Server) Disable(cause string) {
	s.stateMu.Lock()
	s.st.enabled = false
	s.st.disableCause = cause
	s.stateMu.Unlock()
	s.endAllRelays()
	s.log.Info("local edge disabled", "event", "local_edge_disabled", "reason", cause)
}

func (s *Server) endRevoked(rev map[uint64]struct{}) {
	if len(rev) == 0 {
		return
	}
	s.relaysMu.Lock()
	var victims []*activeRelay
	for r := range s.relays {
		if _, ok := rev[r.serial]; ok {
			victims = append(victims, r)
		}
	}
	s.relaysMu.Unlock()
	for _, v := range victims {
		v.cancel()
	}
}

func (s *Server) endAllRelays() {
	s.relaysMu.Lock()
	victims := make([]*activeRelay, 0, len(s.relays))
	for r := range s.relays {
		victims = append(victims, r)
	}
	s.relaysMu.Unlock()
	for _, v := range victims {
		v.cancel()
	}
}

// Run binds private/VPN interface listeners, reconciles them on interface
// changes, and serves incoming local SSH connections until ctx is cancelled.
func (s *Server) Run(ctx context.Context) {
	s.lnMu.Lock()
	s.runCtx = ctx
	s.lnMu.Unlock()
	s.ReconcileListeners(ctx)
	t := time.NewTicker(ReconcileInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.closeAllListeners()
			s.endAllRelays()
			s.wg.Wait()
			return
		case <-t.C:
			s.ReconcileListeners(ctx)
		}
	}
}

// ReconcileNow triggers an immediate listener reconciliation using the server's
// Run context (no-op before Run starts or after shutdown). Called on gRPC
// stream reconnects so wake-from-sleep and network switches update local_addrs
// right away without waiting for ReconcileInterval.
func (s *Server) ReconcileNow() {
	s.lnMu.Lock()
	ctx := s.runCtx
	s.lnMu.Unlock()
	if ctx != nil && ctx.Err() == nil {
		s.ReconcileListeners(ctx)
	}
}

// ReconcileListeners ensures one TCP listener exists per current validated
// private/VPN interface address, closing vanished addresses without dropping
// active relays.
func (s *Server) ReconcileListeners(ctx context.Context) {
	wantList := localaddr.SanitizeList(s.opt.Enumerate(s.opt.Port))
	want := make(map[string]struct{}, len(wantList))
	for _, a := range wantList {
		want[a] = struct{}{}
	}

	s.lnMu.Lock()
	defer s.lnMu.Unlock()

	for addr, ln := range s.listeners {
		if _, keep := want[addr]; !keep {
			_ = ln.Close()
			delete(s.listeners, addr)
			s.log.Info("local edge listener closed", "event", "local_edge_listen", "addr", addr)
		}
	}
	for _, addr := range wantList {
		if _, exists := s.listeners[addr]; exists {
			continue
		}
		ap, err := localaddr.ParseAndValidate(addr)
		if err != nil {
			continue
		}
		network := "tcp4"
		if ap.Addr().Is6() {
			network = "tcp6"
		}
		ln, err := net.Listen(network, addr)
		if err != nil {
			s.log.Debug("local edge bind skipped", "event", "local_edge_listen", "addr", addr, "err", err.Error())
			continue
		}
		s.listeners[addr] = ln
		s.log.Info("local edge listening", "event", "local_edge_listen", "addr", addr)
		s.wg.Add(1)
		go func(l net.Listener) {
			defer s.wg.Done()
			s.acceptLoop(ctx, l)
		}(ln)
	}
	live := make([]string, 0, len(s.listeners))
	for addr := range s.listeners {
		live = append(live, addr)
	}
	sort.Strings(live)
	s.addrs = localaddr.SanitizeList(live)
}

func (s *Server) closeAllListeners() {
	s.lnMu.Lock()
	for addr, ln := range s.listeners {
		_ = ln.Close()
		delete(s.listeners, addr)
	}
	s.addrs = nil
	s.lnMu.Unlock()
}

func (s *Server) acceptLoop(ctx context.Context, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.wg.Add(1)
		go func(conn net.Conn) {
			defer s.wg.Done()
			s.HandleConn(ctx, conn)
		}(c)
	}
}

func (s *Server) snapshotState() syncState {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.st
}

type authResult struct {
	guest       *GuestInfo
	slug        string
	handle      string
	serial      uint64
	validBefore time.Time
	ownerID     string
}

type connAuthState struct {
	attemptedAuth bool
	ownCert       bool
	ours          bool
	told          string
	accepted      map[uint64]*authResult
}

// HandleConn handles a single incoming TCP connection on a private/VPN listener.
func (s *Server) HandleConn(ctx context.Context, c net.Conn) {
	src := gateway.SourceKey(c.RemoteAddr())
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(defaultKeepalive)
	}
	if !s.limiter.BeginAuth(src) {
		gateway.RefuseEarly(c, gateway.MsgRateLimited)
		return
	}
	if s.preAuthCur.Add(1) > defaultMaxPreAuth {
		s.preAuthCur.Add(-1)
		s.limiter.EndAuth(src, gateway.AuthRefused)
		gateway.RefuseEarly(c, gateway.MsgBusy)
		return
	}

	snap := s.snapshotState()
	if !snap.enabled || snap.hostSigner == nil || snap.userCA == nil || snap.hostCA == nil {
		s.preAuthCur.Add(-1)
		s.limiter.EndAuth(src, gateway.AuthRefused)
		gateway.RefuseEarly(c, gateway.MsgControlPlane)
		return
	}
	if s.clock().Sub(snap.lastSync) > s.opt.OfflineGrace {
		s.preAuthCur.Add(-1)
		s.limiter.EndAuth(src, gateway.AuthRefused)
		gateway.RefuseEarly(c, gateway.MsgControlPlane)
		return
	}

	st := &connAuthState{accepted: make(map[uint64]*authResult)}
	scfg := &ssh.ServerConfig{
		MaxAuthTries:  gateway.DefaultMaxAuthTries,
		ServerVersion: "SSH-2.0-repose-local-edge",
		BannerCallback: func(conn ssh.ConnMetadata) string {
			if _, _, err := gateway.ParseLogin(conn.User()); err != nil {
				return gateway.BadLoginMessage
			}
			return ""
		},
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			st.attemptedAuth = true
			return s.authenticate(conn, key, snap, st)
		},
	}
	scfg.AddHostKey(snap.hostSigner)

	_ = c.SetDeadline(time.Now().Add(gateway.DefaultAuthTimeout))
	sconn, chans, reqs, err := ssh.NewServerConn(c, scfg)
	s.preAuthCur.Add(-1)

	outcome := gateway.AuthOK
	switch {
	case err != nil && (!st.attemptedAuth || st.ownCert || st.ours):
		// KEX-only LAN probes close cleanly before userauth (attemptedAuth == false),
		// and project-state / control-plane refusals do not count toward bans.
		outcome = gateway.AuthRefused
	case err != nil:
		outcome = gateway.AuthFailed
	}
	s.limiter.EndAuth(src, outcome)
	if err != nil {
		_ = c.Close()
		return
	}
	_ = c.SetDeadline(time.Time{})

	serStr := ""
	if sconn.Permissions != nil {
		serStr = sconn.Permissions.Extensions["repose-cert-serial"]
	}
	ser, _ := strconv.ParseUint(serStr, 10, 64)
	rec := st.accepted[ser]
	if rec == nil {
		_ = sconn.Close()
		return
	}

	if s.connsCur.Add(1) > defaultMaxConns {
		s.connsCur.Add(-1)
		gateway.RefuseChannels(ctx, sconn, chans, reqs, gateway.MsgBusy, s.log)
		return
	}
	defer s.connsCur.Add(-1)

	s.runRelay(ctx, sconn, chans, reqs, rec, snap)
}

func (s *Server) authenticate(conn ssh.ConnMetadata, key ssh.PublicKey, snap syncState, st *connAuthState) (*ssh.Permissions, error) {
	fail := func(result, msg string) (*ssh.Permissions, error) {
		if msg == st.told || (st.told != "" && result == gateway.ResultNoCert) {
			msg = ""
		} else {
			st.told = msg
			msg += "\n"
		}
		return nil, &ssh.BannerError{Err: errors.New(result), Message: msg}
	}
	slug, handle, err := gateway.ParseLogin(conn.User())
	if err != nil {
		return fail(gateway.ResultBadLogin, gateway.BadLoginMessage)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert {
		return fail(gateway.ResultNoCert, gateway.MsgCertRequired)
	}
	if !gateway.KeysEqual(cert.SignatureKey, snap.userCA) {
		return fail(gateway.ResultBadCA, gateway.MsgBadCA)
	}
	now := s.clock()
	if uint64(now.Unix()) < cert.ValidAfter {
		return fail(gateway.ResultExpired, gateway.MsgNotYetValid)
	}
	if cert.ValidBefore != ssh.CertTimeInfinity && uint64(now.Unix()) >= cert.ValidBefore {
		return fail(gateway.ResultExpired, gateway.MsgExpired)
	}
	if cert.ValidBefore == ssh.CertTimeInfinity || cert.ValidBefore < cert.ValidAfter || time.Unix(int64(cert.ValidBefore), 0).Sub(time.Unix(int64(cert.ValidAfter), 0)) > maxCertSpan {
		return fail(gateway.ResultExpired, gateway.MsgExpired)
	}
	// Check live revocation set (not just snapshot) in case a revocation landed mid-handshake.
	s.stateMu.RLock()
	_, isRevoked := s.st.revoked[cert.Serial]
	stillEnabled := s.st.enabled
	s.stateMu.RUnlock()
	if !stillEnabled {
		st.ours = true
		return fail(gateway.ResultRouteError, gateway.MsgControlPlane)
	}
	if isRevoked {
		return fail(gateway.ResultRevoked, gateway.MsgRevoked)
	}
	certUID, certHandle, ok := gateway.CertUser(cert.KeyId)
	if !ok || certUID != snap.ownerID || certHandle != snap.ownerHandle || handle != snap.ownerHandle {
		return fail(gateway.ResultWrongPrincipal, gateway.MsgWrongPrincipal)
	}
	st.ownCert = true

	g, found := s.opt.Backend.LookupLocalGuest(slug)
	if !found {
		return fail(gateway.ResultNotFound, fmt.Sprintf(gateway.MsgNotFoundFmt, conn.User()))
	}
	if g.UserID != "" && g.UserID != snap.ownerID {
		return fail(gateway.ResultForeignHost, fmt.Sprintf(gateway.MsgForeignHostFmt, slug))
	}
	checker := &ssh.CertChecker{
		SupportedCriticalOptions: []string{"source-address"},
		IsUserAuthority:          func(auth ssh.PublicKey) bool { return gateway.KeysEqual(auth, snap.userCA) },
		IsRevoked: func(c *ssh.Certificate) bool {
			s.stateMu.RLock()
			defer s.stateMu.RUnlock()
			_, bad := s.st.revoked[c.Serial]
			return bad
		},
		Clock: s.clock,
	}
	if err := checker.CheckCert(g.ProjectID, cert); err != nil {
		return fail(gateway.ResultWrongPrincipal, gateway.MsgWrongPrincipal)
	}
	if g.State != "running" {
		return fail(gateway.ResultStopped, gateway.StateMessage(slug, g.State))
	}
	if g.IP == "" {
		return fail(gateway.ResultNoAddress, fmt.Sprintf(gateway.MsgNoAddressFmt, slug, slug, slug))
	}

	if len(st.accepted) < 8 {
		st.accepted[cert.Serial] = &authResult{
			guest:       g,
			slug:        slug,
			handle:      handle,
			serial:      cert.Serial,
			validBefore: time.Unix(int64(cert.ValidBefore), 0),
			ownerID:     snap.ownerID,
		}
	}
	return &ssh.Permissions{
		Extensions: map[string]string{
			"repose-cert-serial": strconv.FormatUint(cert.Serial, 10),
		},
	}, nil
}

func (s *Server) runRelay(ctx context.Context, client *ssh.ServerConn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request, rec *authResult, snap syncState) {
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()

	limit := defaultSessionCap
	if !rec.validBefore.IsZero() {
		if d := rec.validBefore.Sub(s.clock()); d < limit {
			limit = d
		}
	}
	capTimer := time.AfterFunc(max(limit, 0), cancel)
	defer capTimer.Stop()

	ar := &activeRelay{serial: rec.serial, cancel: cancel}
	s.relaysMu.Lock()
	s.relays[ar] = struct{}{}
	s.relaysMu.Unlock()
	defer func() {
		s.relaysMu.Lock()
		delete(s.relays, ar)
		s.relaysMu.Unlock()
	}()

	// Re-check revocation and enabled state after registering relay.
	s.stateMu.RLock()
	_, rev := s.st.revoked[rec.serial]
	enabled := s.st.enabled
	s.stateMu.RUnlock()
	if rev || !enabled {
		_ = client.Close()
		return
	}

	g := rec.guest
	if g.Resting {
		wctx, wcancel := context.WithTimeout(rctx, defaultWakeTimeout)
		werr := s.opt.Backend.WakeLocal(wctx, g.GuestID)
		wcancel()
		if werr != nil {
			s.log.Warn("local wake failed", "event", "local_wake_fail", "project_id", g.ProjectID, "err", werr.Error())
			gateway.RefuseChannels(rctx, client, chans, reqs, wakeFailureMessage(werr), s.log)
			return
		}
	}

	// Ensure guest trusts this host's local Guest CA (handles running guests
	// booted before hostd upgraded to localedge without requiring a VM reboot).
	ectx, ecancel := context.WithTimeout(rctx, 5*time.Second)
	_ = s.opt.Backend.EnsureLocalUserCA(ectx, g.GuestID)
	ecancel()

	guestConn, gchans, greqs, err := s.dialGuest(rctx, rec, snap.hostCA)
	if err != nil {
		// Re-check if guest paused right before dial.
		if g2, ok := s.opt.Backend.LookupLocalGuest(rec.slug); ok && g2.Resting {
			wctx, wcancel := context.WithTimeout(rctx, defaultWakeTimeout)
			werr := s.opt.Backend.WakeLocal(wctx, g2.GuestID)
			wcancel()
			if werr == nil {
				guestConn, gchans, greqs, err = s.dialGuest(rctx, rec, snap.hostCA)
			}
		}
	}
	if err != nil {
		s.log.Warn("local guest dial failed", "event", "local_dial_fail", "project_id", g.ProjectID, "err", err.Error())
		gateway.RefuseChannels(rctx, client, chans, reqs, gateway.MsgNotReady, s.log)
		return
	}

	sid := newSessionID()
	s.opt.Backend.LocalSessionDelta(g.GuestID, 1)
	defer s.opt.Backend.LocalSessionDelta(g.GuestID, -1)
	if s.opt.ReportSession != nil {
		s.opt.ReportSession(g.ProjectID, rec.serial, sid, true)
		defer s.opt.ReportSession(g.ProjectID, rec.serial, sid, false)
	}

	s.log.Info("local ssh session opened", "event", "local_session_open", "project_id", g.ProjectID, "cert_serial", rec.serial)
	res := gateway.RelayPipes(rctx, gateway.RelayParams{
		Client:      client,
		ClientChans: chans,
		ClientReqs:  reqs,
		Guest:       guestConn,
		GuestChans:  gchans,
		GuestReqs:   greqs,
		UserKey:     rec.ownerID,
		Channels:    s.channels,
		Keepalive:   defaultKeepalive,
		Clock:       s.clock,
		Log:         s.log.With("project_id", g.ProjectID, "cert_serial", rec.serial),
		GuestStopped: func(context.Context) bool {
			gNow, ok := s.opt.Backend.LookupLocalGuest(rec.slug)
			return !ok || gNow.State != "running"
		},
	})
	s.log.Info("local ssh session closed", "event", "local_session_close",
		"project_id", g.ProjectID, "cert_serial", rec.serial, "reason", res.Reason,
		"bytes_to_guest", res.BytesToGuest, "bytes_to_client", res.BytesToClient)
}

func (s *Server) dialGuest(ctx context.Context, rec *authResult, hostCA ssh.PublicKey) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	signer, err := s.guestCA.SignGuestSigner(rec.guest.ProjectID, rec.ownerID, rec.handle, s.clock())
	if err != nil {
		return nil, nil, nil, err
	}
	checker := &ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, _ string) bool { return gateway.KeysEqual(auth, hostCA) },
		Clock:           s.clock,
	}
	dctx, cancel := context.WithTimeout(ctx, defaultDialTimeout)
	defer cancel()
	nc, err := s.opt.DialGuest(dctx, rec.guest.IP)
	if err != nil {
		return nil, nil, nil, err
	}
	ccfg := &ssh.ClientConfig{
		User:            "dev",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: checker.CheckHostKey,
		Timeout:         defaultDialTimeout,
	}
	c, chans, reqs, err := ssh.NewClientConn(nc, rec.slug+"."+rec.handle+":22", ccfg)
	if err != nil {
		_ = nc.Close()
		return nil, nil, nil, err
	}
	return c, chans, reqs, nil
}

func wakeFailureMessage(err error) string {
	if err != nil {
		msg := err.Error()
		if len(msg) > 0 && (containsAny(msg, "unlock", "logged in", "screen")) {
			return msg
		}
	}
	return gateway.MsgWakeFailed
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && indexFold(s, sub) >= 0 {
			return true
		}
	}
	return false
}

func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
