// Package fakeguestd is the unix-socket stand-in for a guest's guestd, per
// docs/interfaces/vsock-guestd.md. hostd's tests point the vsock dialer at
// it; it records every request, answers with canned results, sends Ready
// on connect, and runs the 10 s freeze watchdog like the real daemon.
package fakeguestd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	gconnectors "github.com/heracraft/repose/internal/guestd/connectors"
	"github.com/heracraft/repose/internal/hostd/vsockrpc"
	"github.com/heracraft/repose/internal/workspaceupdate"
	"google.golang.org/protobuf/proto"
)

// Call is one recorded request.
type Call struct {
	Kind string
	Req  *guestdv1.Request
}

// Options tune the fake.
type Options struct {
	// ReadyDelay is how long after a connection Ready is sent; a negative
	// value never sends it (a guest that never boots).
	ReadyDelay time.Duration
	// FreezeWatchdog is the self-thaw timeout; zero means the real 10 s.
	FreezeWatchdog time.Duration
	// NeedsReboot lists closures whose Switch answers needs_reboot.
	NeedsReboot map[string]bool
	// SayState is the state SayToAgent answers; empty is delivered.
	SayState string
	// Fail makes a request kind answer with the given error.
	Fail map[string]*guestdv1.Error
	// FailOnce answers the first request of that kind with the error and
	// the later ones normally (a guestd that refused one write).
	FailOnce map[string]*guestdv1.Error
	// DropOnce closes the connection instead of answering the first request
	// of that kind (the shape of guestd restarted by an activation, I-148);
	// the next connection answers normally.
	DropOnce map[string]bool
	// Delay holds a request kind's answer back for that long (a guest
	// whose SetupProject waits on a slow home-manager activation).
	Delay map[string]time.Duration
	// Sample is the canned Sample reply; nil gives a small default.
	Sample *guestdv1.SampleResult
	// OnSample, when set, overrides Sample dynamically per call.
	OnSample func() *guestdv1.SampleResult
	// ClockStep, when true, makes Ping apply clock_unix_ns and return
	// ClockSet=true (DECISIONS I-2353).
	ClockStep   bool
	OnClockStep func(unixNs int64)
	// Version and BootID for Ping.
	Version string
	BootID  string
	// OnFreeze and OnThaw run when Freeze and Thaw arrive (a host check
	// freezes a real filesystem with them); an error fails the request.
	OnFreeze, OnThaw func() error
	// OnExec answers an Exec the test cares about (the pause's write-back
	// and its read of the next timer elapse, I-818); nil, or a nil
	// answer, leaves the canned reply.
	OnExec func(argv []string) *guestdv1.ExecResult
	// Erofs makes the fake an erofs guest (DECISIONS I-1460): Switch and
	// RegisterPaths answer unimplemented, and ApplyMenu works. Without
	// it the fake is a Nix guest and ApplyMenu answers unimplemented.
	Erofs bool
	// BaseUpgraded is the initramfs's .base-upgraded marker at the fake's
	// start: the first ApplyMenu with replay_after_base_upgrade installs
	// the menu and removes it, as guestd does.
	BaseUpgraded bool
	// AppliedMenu is the menu the guest last applied, as guestd keeps it
	// in /run/repose/rw/menu-applied.json across boots: a test hands the
	// last fake's Applied to the next.
	AppliedMenu []byte
	// NoTriggerResult answers a RunTrigger ok with no result, as every
	// guestd before 2026-12-02 did: its dispatch built the answer and
	// dropped it (DECISIONS I-1900).
	NoTriggerResult bool
	// MenuLines are the progress lines an ApplyMenu that installs sends
	// as Notify frames before its answer; nil sends one per item.
	MenuLines []string
	// MenuWork is how long an ApplyMenu that installs works before its
	// lines and answer. MenuKeepalive, when set, is guestd's keepalive
	// (DECISIONS I-1558): an empty line at once and then at that interval
	// while it works; zero is a guestd from before it, which sends none.
	// MenuKeepaliveFor, when set, stops the keepalive after that long
	// while the work goes on: a guestd that hung.
	// MenuWork, when set, is how long an ApplyMenu that installs works
	// before its lines and answer. OnApplyMenu, when set, runs when an
	// installing ApplyMenu starts, letting a test deterministically hold
	// or observe the call without wall-clock sleeps.
	MenuWork, MenuKeepalive, MenuKeepaliveFor time.Duration
	OnApplyMenu                               func(ctx context.Context, r *guestdv1.ApplyMenu)
	// NoWorkspaceSwap omits "workspace_swap" from PingResult.Features even on
	// an erofs guest, modeling an older guestd before DECISIONS I-2096.
	NoWorkspaceSwap bool
	// WorkspaceVersion and WorkspaceSHA256 are the initial installed binary
	// metadata reported in PingResult.
	WorkspaceVersion string
	WorkspaceSHA256  string
	// WorkspaceBusy causes SwapWorkspaceBinary to return state="deferred_busy".
	WorkspaceBusy bool
	// WorkspaceRollback causes SwapWorkspaceBinary to return state="rolled_back".
	WorkspaceRollback bool
	// WorkspaceSelftestFail causes final StageWorkspaceBinary to return selftest_failed.
	WorkspaceSelftestFail bool
}

// Server is one fake guest listening on a unix socket.
type Server struct {
	path string
	opts Options
	ln   net.Listener

	mu      sync.Mutex
	calls   []Call
	dropped map[string]bool
	// failedOnce are the kinds FailOnce has failed.
	failedOnce map[string]bool
	secrets    map[string][]byte
	princ      []string
	// connectors is the last set WriteConnectors carried (DECISIONS
	// I-1860), and connectorWrites how many it took.
	connectors      []*hostdv1.ConnectorDelivery
	connectorWrites int
	// triggers is the last set SetTriggers carried (DECISIONS I-1248).
	triggers []*guestdv1.Trigger
	// prompts is what WriteTriggerPrompt wrote, by trigger name, which
	// is the file a real guest would hold (DECISIONS I-1266).
	prompts map[string][]byte
	// applied is the last menu an ApplyMenu installed, and menuRuns how
	// many ApplyMenus installed anything (a replay that found nothing to
	// do is not one).
	applied      []byte
	menuRuns     int
	baseUpgraded bool
	frozen       bool
	conn         *vsockrpc.ServerConn
	closed       bool
	stopped      chan struct{}
	shutdown     func()
	wg           sync.WaitGroup

	// Workspace hot-swap state (DECISIONS I-2096).
	wsVer          string
	wsSHA          string
	wsBusy         bool
	wsRollback     bool
	wsSelftestFail bool
	wsTransferID   string
	wsBuf          []byte
	wsStagedVer    string
	wsStagedSHA    string
	wsStagedBytes  []byte
	wsStageCalls   int
	wsSwapCalls    int
}

// Listen starts a fake guestd on path.
func Listen(path string, opts Options) (*Server, error) {
	_ = os.Remove(path) // a stale socket from a previous run; Listen reports the real error if it is not one
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("fake guestd listen: %w", err)
	}
	if opts.FreezeWatchdog == 0 {
		opts.FreezeWatchdog = 10 * time.Second
	}
	if opts.Version == "" {
		opts.Version = "fake"
	}
	if opts.BootID == "" {
		opts.BootID = "boot-1"
	}
	s := &Server{
		path: path, opts: opts, ln: ln, secrets: map[string][]byte{}, stopped: make(chan struct{}),
		baseUpgraded: opts.BaseUpgraded, applied: opts.AppliedMenu,
		wsVer: opts.WorkspaceVersion, wsSHA: opts.WorkspaceSHA256,
		wsBusy: opts.WorkspaceBusy, wsRollback: opts.WorkspaceRollback, wsSelftestFail: opts.WorkspaceSelftestFail,
	}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Path is the socket path.
func (s *Server) Path() string { return s.path }

// DropNext makes the next request of that kind close the connection, as
// DropOnce does from the start; it can be set once the fake is serving.
func (s *Server) DropNext(kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opts.DropOnce == nil {
		s.opts.DropOnce = map[string]bool{}
	}
	s.opts.DropOnce[kind] = true
	delete(s.dropped, kind)
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.conn != nil {
			_ = s.conn.Close() // one connection at a time; the older one is dropped, as the contract says
		}
		sc := vsockrpc.Serve(context.Background(), c, s)
		s.conn = sc
		s.mu.Unlock()
		if s.opts.ReadyDelay >= 0 {
			go func() {
				time.Sleep(s.opts.ReadyDelay)
				_ = sc.Notify(&guestdv1.Notify{N: &guestdv1.Notify_Ready{Ready: &guestdv1.Ready{BootId: s.opts.BootID}}}) // the peer may be gone; nothing to do
			}()
		}
	}
}

// Close stops the fake and removes the socket.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conn := s.conn
	s.mu.Unlock()
	err := s.ln.Close()
	if conn != nil {
		_ = conn.Close() // ending the fake; the peer sees EOF, which is the point
	}
	s.wg.Wait()
	_ = os.Remove(s.path) // best effort cleanup of the socket file
	return err
}

// Notify pushes an unsolicited message, as a real guestd would for agent
// events and warnings.
func (s *Server) Notify(n *guestdv1.Notify) error {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return errors.New("fake guestd: no connection")
	}
	return c.Notify(n)
}

// Calls returns the recorded requests.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// Kinds returns just the recorded request kinds, in order.
func (s *Server) Kinds() []string {
	var out []string
	for _, c := range s.Calls() {
		out = append(out, c.Kind)
	}
	return out
}

// reservedName is guestd's sshd material (internal/guestd/secrets), which a
// WriteSecrets without it does not remove.
var reservedName = map[string]bool{"ssh_host_ed25519_key": true, "ssh_host_ed25519_key-cert.pub": true, "user_ca.pub": true}

// Triggers is the set the last SetTriggers carried.
func (s *Server) Triggers() []*guestdv1.Trigger {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*guestdv1.Trigger(nil), s.triggers...)
}

// Prompts returns what WriteTriggerPrompt wrote, by trigger name.
func (s *Server) Prompts() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]byte, len(s.prompts))
	for k, v := range s.prompts {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

// Secrets returns what WriteSecrets delivered.
func (s *Server) Secrets() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range s.secrets {
		out[k] = v
	}
	return out
}

// Connectors returns the last set WriteConnectors delivered.
func (s *Server) Connectors() []*hostdv1.ConnectorDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*hostdv1.ConnectorDelivery(nil), s.connectors...)
}

// ConnectorWrites is how many WriteConnectors the fake took.
func (s *Server) ConnectorWrites() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connectorWrites
}

// Principals returns what SetPrincipals delivered.
func (s *Server) Principals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.princ...)
}

// Frozen reports whether the fake filesystem is frozen.
func (s *Server) Frozen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frozen
}

// ShutdownCalled is closed when a Shutdown request arrived.
func (s *Server) ShutdownCalled() <-chan struct{} { return s.stopped }

// OnShutdown registers a callback run when Shutdown arrives (tests use it
// to mark the fake unit as exited).
func (s *Server) OnShutdown(f func()) {
	s.mu.Lock()
	s.shutdown = f
	s.mu.Unlock()
}

func kindOf(req *guestdv1.Request) string {
	switch req.Req.(type) {
	case *guestdv1.Request_Ping:
		return "Ping"
	case *guestdv1.Request_Freeze:
		return "Freeze"
	case *guestdv1.Request_Thaw:
		return "Thaw"
	case *guestdv1.Request_Switch:
		return "Switch"
	case *guestdv1.Request_RegisterPaths:
		return "RegisterPaths"
	case *guestdv1.Request_AnswerQuestion:
		return "AnswerQuestion"
	case *guestdv1.Request_SayToAgent:
		return "SayToAgent"
	case *guestdv1.Request_SetTriggers:
		return "SetTriggers"
	case *guestdv1.Request_RunTrigger:
		return "RunTrigger"
	case *guestdv1.Request_WriteTriggerPrompt:
		return "WriteTriggerPrompt"
	case *guestdv1.Request_GrowFs:
		return "GrowFs"
	case *guestdv1.Request_WriteSecrets:
		return "WriteSecrets"
	case *guestdv1.Request_WriteConnectors:
		return "WriteConnectors"
	case *guestdv1.Request_SetPrincipals:
		return "SetPrincipals"
	case *guestdv1.Request_SetupProject:
		return "SetupProject"
	case *guestdv1.Request_Sample:
		return "Sample"
	case *guestdv1.Request_Exec:
		return "Exec"
	case *guestdv1.Request_Shutdown:
		return "Shutdown"
	case *guestdv1.Request_ApplyMenu:
		return "ApplyMenu"
	case *guestdv1.Request_StageWorkspaceBinary:
		return "StageWorkspaceBinary"
	case *guestdv1.Request_SwapWorkspaceBinary:
		return "SwapWorkspaceBinary"
	case *guestdv1.Request_SetHostPorts:
		return "SetHostPorts"
	}
	return "unknown"
}

func fail(code, msg string) *guestdv1.Response {
	return &guestdv1.Response{Ok: false, Error: &guestdv1.Error{Code: code, Message: msg}}
}

// MenuRuns is how many ApplyMenus installed something.
func (s *Server) MenuRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.menuRuns
}

// Applied is the last menu an ApplyMenu installed, as bytes.
func (s *Server) Applied() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.applied...)
}

// BaseUpgraded reports whether the .base-upgraded marker is still there.
func (s *Server) BaseUpgraded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseUpgraded
}

// SetWorkspaceBusy toggles whether SwapWorkspaceBinary returns deferred_busy.
func (s *Server) SetWorkspaceBusy(v bool) {
	s.mu.Lock()
	s.wsBusy = v
	s.mu.Unlock()
}

// SetWorkspaceRollback toggles whether SwapWorkspaceBinary returns rolled_back.
func (s *Server) SetWorkspaceRollback(v bool) {
	s.mu.Lock()
	s.wsRollback = v
	s.mu.Unlock()
}

// SetWorkspaceSelftestFail toggles whether final StageWorkspaceBinary returns selftest_failed.
func (s *Server) SetWorkspaceSelftestFail(v bool) {
	s.mu.Lock()
	s.wsSelftestFail = v
	s.mu.Unlock()
}

// DropStagedWorkspace clears any staged binary, simulating a guestd restart or cleanup.
func (s *Server) DropStagedWorkspace() {
	s.mu.Lock()
	s.wsStagedVer = ""
	s.wsStagedSHA = ""
	s.wsStagedBytes = nil
	s.mu.Unlock()
}

// WorkspaceState returns the fake guest's active workspace version, sha256, stage RPC count, and swap RPC count.
func (s *Server) WorkspaceState() (version, sha string, stageCalls, swapCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wsVer, s.wsSHA, s.wsStageCalls, s.wsSwapCalls
}

func (s *Server) stageWorkspaceBinary(r *guestdv1.StageWorkspaceBinary) *guestdv1.Response {
	if !s.opts.Erofs || s.opts.NoWorkspaceSwap {
		return fail("unimplemented", "StageWorkspaceBinary requires erofs with workspace_swap")
	}
	if len(r.GetData()) > workspaceupdate.MaxChunkBytes {
		return fail("invalid_argument", "chunk exceeds max size")
	}
	if r.GetTotalBytes() == 0 || r.GetTotalBytes() > workspaceupdate.MaxBinaryBytes {
		return fail("invalid_argument", "invalid total_bytes")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wsStageCalls++
	if r.GetOffset() == 0 {
		if s.wsSHA != "" && s.wsSHA == r.GetSha256() {
			return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_StageWorkspaceBinary{
				StageWorkspaceBinary: &guestdv1.StageWorkspaceBinaryResult{ReceivedBytes: r.GetTotalBytes(), Verified: true},
			}}
		}
		s.wsTransferID = r.GetTransferId()
		s.wsBuf = nil
	} else if r.GetTransferId() != s.wsTransferID || r.GetOffset() != uint64(len(s.wsBuf)) {
		return fail("invalid_argument", "unexpected transfer_id or offset")
	}
	s.wsBuf = append(s.wsBuf, r.GetData()...)
	if !r.GetFinal() {
		return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_StageWorkspaceBinary{
			StageWorkspaceBinary: &guestdv1.StageWorkspaceBinaryResult{ReceivedBytes: uint64(len(s.wsBuf)), Verified: false},
		}}
	}
	if uint64(len(s.wsBuf)) != r.GetTotalBytes() {
		s.wsBuf = nil
		return fail("checksum_mismatch", "size mismatch")
	}
	sum := sha256.Sum256(s.wsBuf)
	got := hex.EncodeToString(sum[:])
	if got != r.GetSha256() {
		s.wsBuf = nil
		return fail("checksum_mismatch", "sha256 mismatch")
	}
	if s.wsSelftestFail {
		s.wsBuf = nil
		return fail("selftest_failed", "fake selfcheck failed")
	}
	s.wsStagedVer = r.GetVersion()
	s.wsStagedSHA = got
	s.wsStagedBytes = append([]byte(nil), s.wsBuf...)
	s.wsBuf = nil
	return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_StageWorkspaceBinary{
		StageWorkspaceBinary: &guestdv1.StageWorkspaceBinaryResult{ReceivedBytes: uint64(len(s.wsStagedBytes)), Verified: true},
	}}
}

func (s *Server) swapWorkspaceBinary(r *guestdv1.SwapWorkspaceBinary) *guestdv1.Response {
	if !s.opts.Erofs || s.opts.NoWorkspaceSwap {
		return fail("unimplemented", "SwapWorkspaceBinary requires erofs with workspace_swap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wsSwapCalls++
	if s.wsSHA != "" && s.wsSHA == r.GetSha256() {
		return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_SwapWorkspaceBinary{
			SwapWorkspaceBinary: &guestdv1.SwapWorkspaceBinaryResult{
				State: "already_current", ActiveVersion: s.wsVer, ActiveSha256: s.wsSHA,
			},
		}}
	}
	if s.wsStagedSHA == "" || s.wsStagedSHA != r.GetSha256() {
		return fail("failed_precondition", "staged binary missing")
	}
	if s.wsBusy {
		return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_SwapWorkspaceBinary{
			SwapWorkspaceBinary: &guestdv1.SwapWorkspaceBinaryResult{
				State: "deferred_busy", ActiveVersion: s.wsVer, ActiveSha256: s.wsSHA, ActiveTurns: 1,
			},
		}}
	}
	if s.wsRollback {
		s.wsStagedVer = ""
		s.wsStagedSHA = ""
		s.wsStagedBytes = nil
		return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_SwapWorkspaceBinary{
			SwapWorkspaceBinary: &guestdv1.SwapWorkspaceBinaryResult{
				State: "rolled_back", ActiveVersion: s.wsVer, ActiveSha256: s.wsSHA,
			},
		}}
	}
	s.wsVer = r.GetVersion()
	s.wsSHA = r.GetSha256()
	s.wsStagedVer = ""
	s.wsStagedSHA = ""
	s.wsStagedBytes = nil
	return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_SwapWorkspaceBinary{
		SwapWorkspaceBinary: &guestdv1.SwapWorkspaceBinaryResult{
			State: "swapped", ActiveVersion: s.wsVer, ActiveSha256: s.wsSHA,
		},
	}}
}

// applyMenu is guestd's ApplyMenu as vsock-guestd.md states it: a replay
// works only after a base upgrade or for a menu that differs from the
// last one applied, sends a progress line per item under the request's
// id, and removes the marker after a replay that succeeded.
func (s *Server) applyMenu(ctx context.Context, r *guestdv1.ApplyMenu) *guestdv1.Response {
	if !s.opts.Erofs {
		return fail("unimplemented", "ApplyMenu is for erofs guests")
	}
	for _, it := range r.GetMenu().GetItems() {
		if (it.GetId() == "") == (it.GetPackage() == "") {
			return &guestdv1.Response{Ok: false, Error: &guestdv1.Error{Code: "invalid_argument", Message: "an item names exactly one of id and package"},
				Result: &guestdv1.Response_ApplyMenu{ApplyMenu: &guestdv1.ApplyMenuProgress{Done: true, ErrorCode: "invalid_argument"}}}
		}
	}
	b, _ := proto.Marshal(r.GetMenu()) // a message the fake just decoded marshals
	s.mu.Lock()
	same := string(b) == string(s.applied)
	upgraded := s.baseUpgraded
	conn := s.conn
	s.mu.Unlock()
	if r.GetReplayAfterBaseUpgrade() && !upgraded && same {
		return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_ApplyMenu{ApplyMenu: &guestdv1.ApplyMenuProgress{Done: true}}}
	}
	lines := s.opts.MenuLines
	if lines == nil {
		for _, it := range r.GetMenu().GetItems() {
			lines = append(lines, "installing "+it.GetId()+it.GetPackage())
		}
	}
	id := vsockrpc.RequestID(ctx)
	if s.opts.OnApplyMenu != nil {
		s.opts.OnApplyMenu(ctx, r)
	}
	if w := s.opts.MenuWork; w > 0 {
		start := time.Now()
		every := s.opts.MenuKeepalive
		for time.Since(start) < w {
			alive := every > 0 && (s.opts.MenuKeepaliveFor <= 0 || time.Since(start) < s.opts.MenuKeepaliveFor)
			if alive && conn != nil {
				_ = conn.NotifyFor(id, &guestdv1.Notify{N: &guestdv1.Notify_ApplyMenuProgress{ApplyMenuProgress: &guestdv1.ApplyMenuProgress{}}}) // the peer may be gone
			}
			step := w / 20
			if every > 0 {
				step = every
			}
			time.Sleep(step)
		}
	}
	for _, l := range lines {
		if conn != nil {
			_ = conn.NotifyFor(id, &guestdv1.Notify{N: &guestdv1.Notify_ApplyMenuProgress{ApplyMenuProgress: &guestdv1.ApplyMenuProgress{Line: l}}}) // the peer may be gone
		}
	}
	s.mu.Lock()
	s.applied = b
	s.menuRuns++
	if r.GetReplayAfterBaseUpgrade() {
		s.baseUpgraded = false
	}
	s.mu.Unlock()
	return &guestdv1.Response{Ok: true, Result: &guestdv1.Response_ApplyMenu{ApplyMenu: &guestdv1.ApplyMenuProgress{Done: true, Line: "menu applied"}}}
}

// Handle implements vsockrpc.Handler.
func (s *Server) Handle(ctx context.Context, req *guestdv1.Request) *guestdv1.Response {
	kind := kindOf(req)
	s.mu.Lock()
	s.calls = append(s.calls, Call{Kind: kind, Req: req})
	if e := s.opts.Fail[kind]; e != nil {
		s.mu.Unlock()
		return &guestdv1.Response{Ok: false, Error: e}
	}
	if e := s.opts.FailOnce[kind]; e != nil && !s.failedOnce[kind] {
		if s.failedOnce == nil {
			s.failedOnce = map[string]bool{}
		}
		s.failedOnce[kind] = true
		s.mu.Unlock()
		return &guestdv1.Response{Ok: false, Error: e}
	}
	if s.opts.DropOnce[kind] && !s.dropped[kind] {
		if s.dropped == nil {
			s.dropped = map[string]bool{}
		}
		s.dropped[kind] = true
		conn := s.conn
		s.mu.Unlock()
		if conn != nil {
			_ = conn.Close() // the peer sees EOF mid-call, as with a restarted guestd
		}
		return fail("dropped", "connection closed by the fake")
	}
	d := s.opts.Delay[kind]
	s.mu.Unlock()
	if d > 0 {
		time.Sleep(d)
	}
	ok := &guestdv1.Response{Ok: true}
	switch r := req.Req.(type) {
	case *guestdv1.Request_Ping:
		s.mu.Lock()
		wsVer, wsSHA := s.wsVer, s.wsSHA
		s.mu.Unlock()
		var feats []string
		if s.opts.Erofs && !s.opts.NoWorkspaceSwap {
			feats = []string{workspaceupdate.FeatureWorkspaceSwap}
		}
		clockSet := false
		if s.opts.ClockStep && r.Ping.GetClockUnixNs() > 0 {
			clockSet = true
			if s.opts.OnClockStep != nil {
				s.opts.OnClockStep(r.Ping.GetClockUnixNs())
			}
		}
		ok.Result = &guestdv1.Response_Ping{Ping: &guestdv1.PingResult{
			Version: s.opts.Version, UptimeS: 1, BootId: s.opts.BootID,
			Features: feats, WorkspaceVersion: wsVer, WorkspaceSha256: wsSHA,
			ClockSet: clockSet,
		}}
	case *guestdv1.Request_Freeze:
		if s.opts.OnFreeze != nil {
			if err := s.opts.OnFreeze(); err != nil {
				return fail("internal", err.Error())
			}
		}
		s.mu.Lock()
		s.frozen = true
		s.mu.Unlock()
		go func() {
			time.Sleep(s.opts.FreezeWatchdog)
			s.mu.Lock()
			wasFrozen := s.frozen
			s.frozen = false
			c := s.conn
			s.mu.Unlock()
			if wasFrozen && c != nil {
				_ = c.Notify(&guestdv1.Notify{N: &guestdv1.Notify_Warning{Warning: &guestdv1.Warning{Kind: "freeze_timeout", Detail: "thawed by watchdog"}}}) // peer may be gone
			}
		}()
	case *guestdv1.Request_Thaw:
		if s.opts.OnThaw != nil {
			if err := s.opts.OnThaw(); err != nil {
				return fail("internal", err.Error())
			}
		}
		s.mu.Lock()
		s.frozen = false
		s.mu.Unlock()
	case *guestdv1.Request_ApplyMenu:
		return s.applyMenu(ctx, r.ApplyMenu)
	case *guestdv1.Request_StageWorkspaceBinary:
		return s.stageWorkspaceBinary(r.StageWorkspaceBinary)
	case *guestdv1.Request_SwapWorkspaceBinary:
		return s.swapWorkspaceBinary(r.SwapWorkspaceBinary)
	case *guestdv1.Request_Switch:
		if s.opts.Erofs {
			return fail("unimplemented", "Switch is for Nix guests")
		}
		if s.opts.NeedsReboot[r.Switch.SystemClosure] && !r.Switch.ForceReboot {
			ok.Result = &guestdv1.Response_Switch{Switch: &guestdv1.SwitchResult{NeedsReboot: true, Output: []byte("kernel changed")}}
		} else {
			ok.Result = &guestdv1.Response_Switch{Switch: &guestdv1.SwitchResult{Rebooted: r.Switch.ForceReboot, Output: []byte("activating the configuration...\n")}}
		}
	case *guestdv1.Request_RegisterPaths:
		if s.opts.Erofs {
			return fail("unimplemented", "RegisterPaths is for Nix guests")
		}
	case *guestdv1.Request_GrowFs:
		ok.Result = &guestdv1.Response_GrowFs{GrowFs: &guestdv1.GrowFsResult{NewBytes: 1 << 30}}
	case *guestdv1.Request_WriteSecrets:
		// The list is the whole named set, as in guestd: a name not in it
		// goes, the sshd material stays until replaced.
		s.mu.Lock()
		for name := range s.secrets {
			if !reservedName[name] {
				delete(s.secrets, name)
			}
		}
		for _, sec := range r.WriteSecrets.Secrets {
			s.secrets[sec.Name] = sec.Value
		}
		s.mu.Unlock()
	case *guestdv1.Request_WriteConnectors:
		// The whole set, validated as guestd validates it: one bad entry
		// rejects the batch and keeps the last one (fakes mirror refusals).
		if err := gconnectors.Validate(r.WriteConnectors.GetConnectors()); err != nil {
			return fail("invalid_argument", err.Error())
		}
		s.mu.Lock()
		s.connectors = append([]*hostdv1.ConnectorDelivery(nil), r.WriteConnectors.GetConnectors()...)
		s.connectorWrites++
		s.mu.Unlock()
	case *guestdv1.Request_SetPrincipals:
		s.mu.Lock()
		s.princ = append([]string(nil), r.SetPrincipals.Principals...)
		s.mu.Unlock()
	case *guestdv1.Request_SetupProject:
		if r.SetupProject.ProjectSlug == "" {
			return fail("invalid_argument", "project_slug required")
		}
	case *guestdv1.Request_Sample:
		var sm *guestdv1.SampleResult
		if s.opts.OnSample != nil {
			sm = s.opts.OnSample()
		}
		if sm == nil {
			sm = s.opts.Sample
		}
		if sm == nil {
			sm = &guestdv1.SampleResult{
				Signals: &hostdv1.GuestSignals{SshSessions: 1, TmuxClients: 1, DockerContainers: 0, GuestdOk: true,
					Agents: []*hostdv1.AgentProc{{Agent: "claude", TmuxWindow: "claude", State: "working"}}},
				Procs: []*hostdv1.ProcSample{{Comm: "claude", CpuNsDelta: 500_000_000, RssBytes: 200 << 20}},
			}
		}
		ok.Result = &guestdv1.Response_Sample{Sample: sm}
	case *guestdv1.Request_Exec:
		if len(r.Exec.Argv) == 0 {
			return fail("invalid_argument", "argv required")
		}
		ex := &guestdv1.ExecResult{ExitCode: 0, Stdout: []byte("fake exec: " + r.Exec.Argv[0] + "\n")}
		if s.opts.OnExec != nil {
			if out := s.opts.OnExec(r.Exec.Argv); out != nil {
				ex = out
			}
		}
		ok.Result = &guestdv1.Response_Exec{Exec: ex}
	case *guestdv1.Request_Shutdown:
		s.mu.Lock()
		f := s.shutdown
		select {
		case <-s.stopped:
		default:
			close(s.stopped)
		}
		s.mu.Unlock()
		if f != nil {
			go f()
		}
	case *guestdv1.Request_AnswerQuestion:
		if r.AnswerQuestion.QuestionId == "" {
			return fail("invalid_argument", "question_id required")
		}
	case *guestdv1.Request_SayToAgent:
		if r.SayToAgent.Text == "" {
			return fail("invalid_argument", "text required")
		}
		// The fake guest's one agent window is claude, idle.
		window := r.SayToAgent.Window
		if window == "" {
			window = "claude"
		}
		ok.Result = &guestdv1.Response_Say{Say: &guestdv1.SayResult{State: cmp.Or(s.opts.SayState, "delivered"), Window: window}}
	case *guestdv1.Request_SetTriggers:
		// The set is state the api owns; the fake keeps the last one so a
		// test can read what hostd relayed (DECISIONS I-1248).
		s.mu.Lock()
		s.triggers = r.SetTriggers.GetTriggers()
		s.mu.Unlock()
	case *guestdv1.Request_WriteTriggerPrompt:
		w := r.WriteTriggerPrompt
		if w.GetTrigger() == "" || w.GetPromptPath() == "" || len(w.GetText()) == 0 {
			return fail("invalid_argument", "trigger, prompt_path and text required")
		}
		s.mu.Lock()
		if s.prompts == nil {
			s.prompts = map[string][]byte{}
		}
		s.prompts[w.GetTrigger()] = w.GetText()
		s.mu.Unlock()
	case *guestdv1.Request_RunTrigger:
		if r.RunTrigger.GetTrigger() == "" || r.RunTrigger.GetRunId() == "" {
			return fail("invalid_argument", "trigger and run_id required")
		}
		s.mu.Lock()
		known := false
		for _, t := range s.triggers {
			if t.GetName() == r.RunTrigger.GetTrigger() {
				known = true
			}
		}
		s.mu.Unlock()
		if !known {
			return fail("not_found", "no such trigger")
		}
		if s.opts.NoTriggerResult {
			break
		}
		ok.Result = &guestdv1.Response_TriggerRun{TriggerRun: &guestdv1.TriggerRunResult{
			State: "working", Window: "t-" + r.RunTrigger.GetTrigger(),
		}}
	case *guestdv1.Request_SetHostPorts:
		// Reconciled host-localhost port forwards (DECISIONS I-2810).
	default:
		return fail("invalid_argument", "unknown request")
	}
	return ok
}
