// Package vsockclient is hostd's side of docs/interfaces/vsock-guestd.md.
// A Dialer opens the per-guest connection: through Cloud Hypervisor's vsock
// unix socket on a host, or a plain unix socket in dev mode.
package vsockclient

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/vsockrpc"
)

// Port is guestd's vsock port.
const Port = 5000

// Timeouts per request family, from workstream 04's handler deadlines.
//
// The two boot-phase deadlines are the host's to choose and guestd's only
// to backstop (DECISIONS I-1408). Until then guestd's own 3 minutes was
// the deadline that fired, so neither the operator nor the api could say
// which phase had run out, and a host whose hardware is slower than 3
// minutes had no way to say so: on the Mac appliance every start after a
// stop failed in this phase pair, five for five (ENG-80, 2026-11-19).
const (
	DefaultTimeout = 30 * time.Second
	SwitchTimeout  = 10 * time.Minute
	// PathsTimeout is RegisterPaths's: the load of the closure's
	// registration into the guest's nix database, which took 2 min 6 s on
	// the Mac appliance with the store over virtiofs against 16 s with it
	// on a disk (research/mac-mini-nested-kvm.md §10). The default is
	// guestd's old 3 minutes, so a host that sets nothing keeps the
	// deadline it had.
	PathsTimeout = 3 * time.Minute
	// SetupTimeout is SetupProject's: guestd gave it 3 minutes, since it
	// waits for home-manager's first activation (DECISIONS I-705).
	SetupTimeout = 3 * time.Minute
	// MenuTimeout is ApplyMenu's outer bound: guestd's own deadline for
	// a whole menu (config.Deadline, 60 minutes) and five more, so guestd,
	// which bounds each step at 20 minutes and says why, always answers
	// first (DECISIONS I-1558). It was 20 minutes of wall clock, which
	// cut off an apt install slowed by an agent working in the guest
	// (ENG-184).
	MenuTimeout = 65 * time.Minute
	// MenuIdle is how long an ApplyMenu may go with no frame at all from
	// guestd once guestd has shown it sends keepalives: an empty progress
	// line every 30 seconds (DECISIONS I-1558). A guestd that is gone is
	// given up on in two minutes; one that is only slow never is. A guestd
	// from before the keepalive sends none, and only MenuTimeout bounds it.
	MenuIdle = 2 * time.Minute
)

// ErrMenuSilent is the error of an ApplyMenu whose guestd stopped sending
// its keepalive.
var ErrMenuSilent = errors.New("the machine stopped answering while it applied the menu: nothing from it for 2 minutes")

// Timeouts bound a session's calls per request family. A zero field takes
// the constant above, so a caller sets only what its host overrides.
type Timeouts struct {
	Default, Switch, Paths, Setup time.Duration
}

func (t Timeouts) resolve() timeouts {
	out := defaultTimeouts
	if t.Default > 0 {
		out.def = t.Default
	}
	if t.Switch > 0 {
		out.sw = t.Switch
	}
	if t.Paths > 0 {
		out.paths = t.Paths
	}
	if t.Setup > 0 {
		out.setup = t.Setup
	}
	return out
}

// Target names a guest to connect to.
type Target struct {
	GuestID string
	Dir     string // /var/lib/repose/guests/<id>
	CID     uint32
}

// Dialer opens a Session to a guest.
type Dialer interface {
	Dial(ctx context.Context, t Target) (Session, error)
}

// Session is one live connection to a guest's guestd.
type Session interface {
	Ping(ctx context.Context) (*guestdv1.PingResult, error)
	// PingClock sends Ping with clock_unix_ns set so guestd steps the guest
	// clock and touches desktop idle stamps in-process without forking a
	// shell (DECISIONS I-2353). Older guestd ignores the field and returns
	// ClockSet=false.
	PingClock(ctx context.Context, unixNs int64) (*guestdv1.PingResult, error)
	Freeze(ctx context.Context) error
	Thaw(ctx context.Context) error
	Switch(ctx context.Context, closure string, forceReboot bool, registration []byte) (*guestdv1.SwitchResult, error)
	// RegisterPaths loads a `nix-store --dump-db` listing into the guest's
	// database (DECISIONS I-67).
	RegisterPaths(ctx context.Context, registration []byte) error
	GrowFs(ctx context.Context) (uint64, error)
	WriteSecrets(ctx context.Context, secrets []*guestdv1.Secret) error
	// WriteConnectors gives guestd the guest's whole connector set
	// (DECISIONS I-1860); guestd validates it whole and writes
	// /run/repose/connectors/.
	WriteConnectors(ctx context.Context, set []*hostdv1.ConnectorDelivery) error
	// SetHostPorts reconciles guest loopback listeners forwarded to host
	// localhost over vsock port 5301 (DECISIONS I-2810).
	SetHostPorts(ctx context.Context, ports []*guestdv1.HostPort) error
	SetPrincipals(ctx context.Context, principals []string) error
	SetupProject(ctx context.Context, p *guestdv1.SetupProject) error
	Sample(ctx context.Context) (*guestdv1.SampleResult, error)
	Exec(ctx context.Context, argv []string, timeoutS uint32, asUser string) (*guestdv1.ExecResult, error)
	Shutdown(ctx context.Context, timeoutS uint32) error
	// AnswerQuestion closes a question a repose-ask is waiting on
	// (DECISIONS I-244).
	AnswerQuestion(ctx context.Context, a *guestdv1.AnswerQuestion) error
	// SayToAgent puts a message the owner typed into an agent's own
	// terminal, now or at the end of the agent's turn (DECISIONS I-1144).
	SayToAgent(ctx context.Context, m *guestdv1.SayToAgent) (*guestdv1.SayResult, error)
	// SetTriggers gives the guest the project's whole trigger set, and
	// RunTrigger fires one (DECISIONS I-1248, I-1252).
	SetTriggers(ctx context.Context, m *guestdv1.SetTriggers) error
	RunTrigger(ctx context.Context, m *guestdv1.RunTrigger) (*guestdv1.TriggerRunResult, error)
	// WriteTriggerPrompt writes one trigger's prompt into the machine as
	// dev, which is what a browser has in place of SSH (DECISIONS I-1266).
	WriteTriggerPrompt(ctx context.Context, m *guestdv1.WriteTriggerPrompt) error
	// ApplyMenu makes an erofs guest's packages and services match menu
	// (DECISIONS I-1460). line gets each progress line guestd sends
	// before its answer; it runs on the session's read loop and must not
	// block. The result is the final ApplyMenuProgress; a failure is a
	// RemoteError with guestd's code (menu_failed, invalid_argument), and
	// the result, when guestd sent one, is returned beside it.
	ApplyMenu(ctx context.Context, m *guestdv1.ApplyMenu, line func(string)) (*guestdv1.ApplyMenuProgress, error)
	// StageWorkspaceBinary streams a verified Linux repose-workspace binary
	// into the guest in <=256 KiB chunks (DECISIONS I-2096).
	StageWorkspaceBinary(ctx context.Context, m *guestdv1.StageWorkspaceBinary) (*guestdv1.StageWorkspaceBinaryResult, error)
	// SwapWorkspaceBinary atomically replaces /usr/local/bin/repose-workspace
	// and drains an idle daemon without restarting the VM (DECISIONS I-2096).
	SwapWorkspaceBinary(ctx context.Context, m *guestdv1.SwapWorkspaceBinary) (*guestdv1.SwapWorkspaceBinaryResult, error)
	Notifications() <-chan *guestdv1.Notify
	Done() <-chan struct{}
	Close() error
}

// CHDialer connects through Cloud Hypervisor's host-side vsock socket
// (`--vsock cid=N,socket=<dir>/vsock.sock`): connect, send `CONNECT 5000`,
// expect `OK <port>`.
type CHDialer struct {
	// Timeouts overrides the per-family deadlines of the sessions this
	// dialer opens; the zero value keeps the constants above.
	Timeouts Timeouts
}

// Dial implements Dialer.
func (d0 CHDialer) Dial(ctx context.Context, t Target) (Session, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", filepath.Join(t.Dir, "vsock.sock"))
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl) // handshake bounded by ctx; cleared below
	}
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", Port); err != nil {
		_ = c.Close() // handshake failed; the error is returned
		return nil, fmt.Errorf("vsock connect: %w", err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		_ = c.Close() // handshake failed; the error is returned
		return nil, fmt.Errorf("vsock handshake: %w", err)
	}
	if !strings.HasPrefix(line, "OK ") {
		_ = c.Close() // handshake refused; the error is returned
		return nil, fmt.Errorf("vsock handshake refused: %s", strings.TrimSpace(line))
	}
	_ = c.SetDeadline(time.Time{}) // clearing a deadline cannot fail on a live socket
	return newSessionWith(c, d0.Timeouts), nil
}

// UnixDialer connects to a plain unix socket, for guests without vsock
// (dev machines) and the fake guestd in tests. Path maps a target to its
// socket; the default is `<dir>/guestd.sock`.
type UnixDialer struct {
	Path func(t Target) string
	// Timeouts overrides the per-family deadlines, as CHDialer's does.
	Timeouts Timeouts
}

// Dial implements Dialer.
func (u UnixDialer) Dial(ctx context.Context, t Target) (Session, error) {
	p := filepath.Join(t.Dir, "guestd.sock")
	if u.Path != nil {
		p = u.Path(t)
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", p)
	if err != nil {
		return nil, err
	}
	return newSessionWith(c, u.Timeouts), nil
}

// timeouts are a session's per-family bounds; production sessions use the
// constants above, and a test scales them down to watch a call outlive one.
type timeouts struct {
	def, sw, paths, setup time.Duration
}

var defaultTimeouts = timeouts{def: DefaultTimeout, sw: SwitchTimeout, paths: PathsTimeout, setup: SetupTimeout}

type session struct {
	cl *vsockrpc.Client
	t  timeouts
	// menuIdle overrides MenuIdle (tests).
	menuIdle time.Duration
}

func newSessionWith(c net.Conn, t Timeouts) *session {
	return &session{cl: vsockrpc.NewClient(c, 256), t: t.resolve()}
}

func (s *session) call(ctx context.Context, timeout time.Duration, req *guestdv1.Request) (*guestdv1.Response, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return s.cl.Call(ctx, req)
}

// Features is what this hostd relays that an older one does not, told to
// guestd in every Ping: "question_secret" is AgentQuestion.secret
// (DECISIONS I-929), without which guestd refuses `repose-ask --secret`;
// "connectors" is AgentQuestion.grant_* and WriteConnectors (DECISIONS
// I-1852), without which guestd refuses `repose-ask --grant`.
var Features = []string{"question_secret", "connectors"}

func (s *session) Ping(ctx context.Context) (*guestdv1.PingResult, error) {
	return s.PingClock(ctx, 0)
}

func (s *session) PingClock(ctx context.Context, unixNs int64) (*guestdv1.PingResult, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{Features: Features, ClockUnixNs: unixNs}}})
	if err != nil {
		return nil, err
	}
	return r.GetPing(), nil
}

func (s *session) Freeze(ctx context.Context) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_Freeze{Freeze: &guestdv1.Freeze{}}})
	return err
}

func (s *session) Thaw(ctx context.Context) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_Thaw{Thaw: &guestdv1.Thaw{}}})
	return err
}

func (s *session) RegisterPaths(ctx context.Context, registration []byte) error {
	_, err := s.call(ctx, s.t.paths, &guestdv1.Request{Req: &guestdv1.Request_RegisterPaths{RegisterPaths: &guestdv1.RegisterPaths{Registration: registration}}})
	return err
}

func (s *session) Switch(ctx context.Context, closure string, force bool, registration []byte) (*guestdv1.SwitchResult, error) {
	r, err := s.call(ctx, s.t.sw, &guestdv1.Request{Req: &guestdv1.Request_Switch{Switch: &guestdv1.Switch{SystemClosure: closure, ForceReboot: force, Registration: registration}}})
	if err != nil {
		if r != nil && r.GetSwitch() != nil {
			return r.GetSwitch(), err
		}
		return nil, err
	}
	return r.GetSwitch(), nil
}

func (s *session) GrowFs(ctx context.Context) (uint64, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_GrowFs{GrowFs: &guestdv1.GrowFs{}}})
	if err != nil {
		return 0, err
	}
	return r.GetGrowFs().GetNewBytes(), nil
}

func (s *session) WriteSecrets(ctx context.Context, secrets []*guestdv1.Secret) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_WriteSecrets{WriteSecrets: &guestdv1.WriteSecrets{Secrets: secrets}}})
	return err
}

func (s *session) WriteConnectors(ctx context.Context, set []*hostdv1.ConnectorDelivery) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_WriteConnectors{WriteConnectors: &guestdv1.WriteConnectors{Connectors: set}}})
	return err
}

func (s *session) SetHostPorts(ctx context.Context, ports []*guestdv1.HostPort) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_SetHostPorts{SetHostPorts: &guestdv1.SetHostPorts{Ports: ports}}})
	return err
}

func (s *session) SetPrincipals(ctx context.Context, principals []string) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_SetPrincipals{SetPrincipals: &guestdv1.SetPrincipals{Principals: principals}}})
	return err
}

func (s *session) SetupProject(ctx context.Context, p *guestdv1.SetupProject) error {
	_, err := s.call(ctx, s.t.setup, &guestdv1.Request{Req: &guestdv1.Request_SetupProject{SetupProject: p}})
	return err
}

func (s *session) Sample(ctx context.Context) (*guestdv1.SampleResult, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_Sample{Sample: &guestdv1.Sample{}}})
	if err != nil {
		return nil, err
	}
	return r.GetSample(), nil
}

func (s *session) Exec(ctx context.Context, argv []string, timeoutS uint32, asUser string) (*guestdv1.ExecResult, error) {
	if timeoutS == 0 {
		timeoutS = 60
	}
	r, err := s.call(ctx, time.Duration(timeoutS)*time.Second+5*time.Second, &guestdv1.Request{Req: &guestdv1.Request_Exec{Exec: &guestdv1.Exec{Argv: argv, TimeoutS: timeoutS, AsUser: asUser}}})
	if err != nil {
		return nil, err
	}
	return r.GetExec(), nil
}

func (s *session) Shutdown(ctx context.Context, timeoutS uint32) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_Shutdown{Shutdown: &guestdv1.Shutdown{TimeoutS: timeoutS}}})
	return err
}

func (s *session) AnswerQuestion(ctx context.Context, a *guestdv1.AnswerQuestion) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_AnswerQuestion{AnswerQuestion: a}})
	return err
}

func (s *session) SayToAgent(ctx context.Context, m *guestdv1.SayToAgent) (*guestdv1.SayResult, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_SayToAgent{SayToAgent: m}})
	if err != nil {
		return nil, err
	}
	return r.GetSay(), nil
}

func (s *session) SetTriggers(ctx context.Context, m *guestdv1.SetTriggers) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_SetTriggers{SetTriggers: m}})
	return err
}

func (s *session) WriteTriggerPrompt(ctx context.Context, m *guestdv1.WriteTriggerPrompt) error {
	_, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_WriteTriggerPrompt{WriteTriggerPrompt: m}})
	return err
}

func (s *session) RunTrigger(ctx context.Context, m *guestdv1.RunTrigger) (*guestdv1.TriggerRunResult, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_RunTrigger{RunTrigger: m}})
	if err != nil {
		return nil, err
	}
	return r.GetTriggerRun(), nil
}

func (s *session) ApplyMenu(ctx context.Context, m *guestdv1.ApplyMenu, line func(string)) (*guestdv1.ApplyMenuProgress, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, MenuTimeout)
		defer cancel()
	}
	idle := s.menuIdle
	if idle <= 0 {
		idle = MenuIdle
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The idle guard arms at guestd's first keepalive and is pushed back
	// by every frame of this ApplyMenu (DECISIONS I-1558).
	var timer *time.Timer
	frames := make(chan struct{}, 1)
	go func() {
		var fire <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				if timer != nil {
					timer.Stop()
				}
				return
			case <-frames:
				if timer == nil {
					timer = time.NewTimer(idle)
				} else {
					timer.Reset(idle)
				}
				fire = timer.C
			case <-fire:
				cancel(ErrMenuSilent)
				return
			}
		}
	}()
	progress := func(n *guestdv1.Notify) {
		p := n.GetApplyMenuProgress()
		if p == nil {
			return
		}
		select {
		case frames <- struct{}{}:
		default:
		}
		if line != nil && p.GetLine() != "" {
			line(p.GetLine())
		}
	}
	r, err := s.cl.CallStream(ctx, &guestdv1.Request{Req: &guestdv1.Request_ApplyMenu{ApplyMenu: m}}, progress)
	if err != nil && errors.Is(context.Cause(ctx), ErrMenuSilent) {
		err = ErrMenuSilent
	}
	if r != nil && r.GetApplyMenu() != nil {
		return r.GetApplyMenu(), err
	}
	return nil, err
}

func (s *session) StageWorkspaceBinary(ctx context.Context, m *guestdv1.StageWorkspaceBinary) (*guestdv1.StageWorkspaceBinaryResult, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_StageWorkspaceBinary{StageWorkspaceBinary: m}})
	if err != nil {
		return nil, err
	}
	return r.GetStageWorkspaceBinary(), nil
}

func (s *session) SwapWorkspaceBinary(ctx context.Context, m *guestdv1.SwapWorkspaceBinary) (*guestdv1.SwapWorkspaceBinaryResult, error) {
	r, err := s.call(ctx, s.t.def, &guestdv1.Request{Req: &guestdv1.Request_SwapWorkspaceBinary{SwapWorkspaceBinary: m}})
	if err != nil {
		return nil, err
	}
	return r.GetSwapWorkspaceBinary(), nil
}

func (s *session) Notifications() <-chan *guestdv1.Notify { return s.cl.Notifications() }
func (s *session) Done() <-chan struct{}                  { return s.cl.Done() }
func (s *session) Close() error                           { return s.cl.Close() }

// IsRemote reports whether err came from guestd rather than the transport.
func IsRemote(err error) (*vsockrpc.RemoteError, bool) {
	var re *vsockrpc.RemoteError
	if errors.As(err, &re) {
		return re, true
	}
	return nil, false
}
