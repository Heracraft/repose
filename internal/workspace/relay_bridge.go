package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/relaymcp"
)

const (
	defaultRelayBridgeSocketPath = "/run/repose/workspace/relay.sock"
	// relayBridgeSyncInterval periodically reconciles active Workspace threads
	// and tokens with guestd so either daemon restarting self-heals cleanly.
	relayBridgeSyncInterval = 10 * time.Second
	// relayBridgeDebounce coalesces rapid thread/PID state changes into one sync.
	relayBridgeDebounce = 60 * time.Millisecond
	// relayBridgeSyncTimeout bounds POST /relay/workspace/sync and /turn calls.
	relayBridgeSyncTimeout = 2500 * time.Millisecond
	// maxRelayPeerSlugLen bounds generated readable slugs from thread titles.
	maxRelayPeerSlugLen = 32
)

type bridgePeerKey struct{}

type turnEvItem struct {
	noticeID string // non-empty when backed by /run/repose/workspace/notices/<id>.json
	ev       relay.WorkspaceTurnEvent
	onFail   func() // optional callback when delivery fails or queue drops the event
}

// relayBridge maintains the local Unix-socket bridge between repose-workspace
// and guestd's agent relay (DECISIONS I-2340, I-2342).
type relayBridge struct {
	server *Server

	sockMu        sync.Mutex // serializes startSocket / ensureSocketHealthy / Close socket lifecycle
	mu            sync.Mutex
	socketPath    string
	listener      net.Listener
	httpSrv       *http.Server
	started       bool
	bound         bool
	boundInfo     os.FileInfo
	hasSynced     bool
	syncFailing   bool
	syncFailLogAt time.Time
	leaving       bool
	closed        bool

	// Per-thread ephemeral 256-bit random capability tokens, revoked on
	// thread delete or archive eviction. Never logged, and kept only on the
	// tmpfs, for the agents that outlive this daemon (held.go).
	tokens map[string]string
	// Live per-turn subprocess PIDs per thread_id.
	activePIDs map[string]map[int]struct{}
	// Thread IDs known to have been synced to guestd at least once.
	syncedThreads map[string]bool
	// Last capability token confirmed synced to guestd per thread_id.
	syncedTokens map[string]string
	// Optional extra daemon PIDs for package tests simulating shared daemons.
	testDaemonPIDs []relay.WorkspaceDaemonPID

	syncCh        chan struct{}
	turnEvCh      chan turnEvItem
	turnStopCh    chan struct{}
	turnDone      chan struct{}
	turnStopOnce  sync.Once
	retryNoticeCh chan struct{}
	deliverWG     sync.WaitGroup
	stateGen      atomic.Uint64
}

func newRelayBridge(s *Server, socketPath string) *relayBridge {
	tokens := make(map[string]string)
	if h := s.runner.held; h != nil {
		maps.Copy(tokens, h.state.doc.Tokens)
	}
	return &relayBridge{
		server:        s,
		socketPath:    strings.TrimSpace(socketPath),
		tokens:        tokens,
		activePIDs:    make(map[string]map[int]struct{}),
		syncedThreads: make(map[string]bool),
		syncedTokens:  make(map[string]string),
		syncCh:        make(chan struct{}, 1),
		turnEvCh:      make(chan turnEvItem, 64),
		turnStopCh:    make(chan struct{}),
		turnDone:      make(chan struct{}),
		retryNoticeCh: make(chan struct{}, 1),
	}
}

func defaultWorkspaceRelaySocket(cfg Config) string {
	if s := strings.TrimSpace(cfg.RelayBridgeSocket); s != "" {
		return s
	}
	if cfg.SocketPath != "" {
		return filepath.Join(filepath.Dir(cfg.SocketPath), "relay.sock")
	}
	if cfg.Mode == "hosted" {
		return defaultRelayBridgeSocketPath
	}
	// Never claim /run/repose/workspace/relay.sock in local dev or test mode:
	// on a repose machine that path is owned exclusively by the systemd-managed
	// hosted repose-workspace daemon (DECISIONS I-2588).
	return ""
}

// Start opens the local peercred-verified Unix socket (if configured) and runs
// the background reconciliation loop with guestd until ctx is cancelled.
func (b *relayBridge) Start(ctx context.Context) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed || b.started {
		b.mu.Unlock()
		return
	}
	b.started = true
	b.mu.Unlock()
	if err := b.startSocket(); err != nil && b.server != nil && b.server.log != nil {
		b.server.log.Warn("workspace relay bridge socket unavailable",
			"event", "workspace_relay_bridge",
			"outcome", "socket_unavailable",
		)
	}
	go b.syncLoop(ctx)
	go b.turnEventLoop()
}

func (b *relayBridge) startSocket() error {
	b.sockMu.Lock()
	defer b.sockMu.Unlock()
	return b.startSocketLocked()
}

func (b *relayBridge) startSocketLocked() error {
	b.mu.Lock()
	sock := b.socketPath
	if b.closed || sock == "" || b.listener != nil {
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return err
	}
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	// Disable Go's unconditional unlink-on-Close so Close() and rebind never
	// delete a replacement socket inode owned by another process (I-2588).
	if ul, ok := l.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = l.Close()
		_ = os.Remove(sock)
		return err
	}
	fi, statErr := os.Lstat(sock)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/relay/deliver", b.handleDeliver)
	mux.HandleFunc("POST /internal/relay/delegate", b.handleSpawn)
	// Accepted for one release during rolling base upgrades (DECISIONS I-2645).
	mux.HandleFunc("POST /internal/relay/spawn", b.handleSpawn)
	mux.HandleFunc("POST /internal/relay/subagent/manage", b.handleManageSubagent)
	mux.HandleFunc("GET /internal/relay/models", b.handleModels)
	mux.HandleFunc("POST /internal/relay/event", b.handleEvent)
	mux.HandleFunc("POST /internal/relay/trigger", b.handleTrigger)
	mux.HandleFunc("POST /internal/relay/trigger-cancel", b.handleTriggerCancel)
	mux.HandleFunc("POST "+codexHookPath, b.handleCodexHook)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second,
		ConnContext:       b.connContext,
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = l.Close()
		if statErr == nil {
			if cur, err := os.Lstat(sock); err == nil && os.SameFile(fi, cur) {
				_ = os.Remove(sock)
			}
		}
		return nil
	}
	b.listener = l
	b.httpSrv = srv
	b.bound = true
	b.boundInfo = fi
	b.mu.Unlock()

	go func() {
		_ = srv.Serve(l)
	}()
	return nil
}

// ensureSocketHealthy checks that a bound relay bridge socket still points to
// the exact inode created by this daemon and transparently rebinds if another
// process unlinked or replaced it (DECISIONS I-2588).
func (b *relayBridge) ensureSocketHealthy() {
	b.sockMu.Lock()
	defer b.sockMu.Unlock()

	b.mu.Lock()
	if b.closed || !b.started || b.socketPath == "" {
		b.mu.Unlock()
		return
	}
	sock := b.socketPath
	ln := b.listener
	srv := b.httpSrv
	bound := b.bound
	boundInfo := b.boundInfo
	b.mu.Unlock()

	if ln == nil {
		if err := b.startSocketLocked(); err == nil && b.server != nil && b.server.log != nil {
			b.server.log.Warn("workspace relay bridge socket restored",
				"event", "workspace_relay_bridge",
				"outcome", "restored",
			)
		}
		return
	}
	if !bound || boundInfo == nil {
		return
	}
	cur, err := os.Lstat(sock)
	if err == nil && os.SameFile(boundInfo, cur) {
		return
	}

	// Socket file disappeared or was replaced on disk: drop the orphaned
	// listener and rebind our path so guestd deliveries recover automatically.
	b.mu.Lock()
	if b.closed || b.listener != ln {
		b.mu.Unlock()
		return
	}
	b.listener = nil
	b.httpSrv = nil
	b.bound = false
	b.boundInfo = nil
	b.mu.Unlock()

	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = srv.Shutdown(shutCtx)
		cancel()
	} else {
		_ = ln.Close()
	}
	if err := b.startSocketLocked(); err == nil && b.server != nil && b.server.log != nil {
		b.server.log.Warn("workspace relay bridge socket rebound after external removal",
			"event", "workspace_relay_bridge",
			"outcome", "rebound",
		)
	}
}

// TriggerRepairIfUnhealthy performs a non-blocking inode check on the bound
// relay bridge socket and schedules an immediate sync (which rebinds the socket
// via ensureSocketHealthy and pushes a fresh SyncWorkspace to guestd) whenever
// the socket is missing, replaced, or has never completed an initial sync.
func (b *relayBridge) TriggerRepairIfUnhealthy() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed || !b.started || b.socketPath == "" {
		b.mu.Unlock()
		return
	}
	sock := b.socketPath
	ln := b.listener
	bound := b.bound
	boundInfo := b.boundInfo
	hasSynced := b.hasSynced
	b.mu.Unlock()

	if ln == nil || !hasSynced {
		b.TriggerSync()
		return
	}
	if !bound || boundInfo == nil {
		return
	}
	cur, err := os.Lstat(sock)
	if err != nil || !os.SameFile(boundInfo, cur) {
		b.TriggerSync()
	}
}

func (b *relayBridge) connContext(ctx context.Context, c net.Conn) context.Context {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return ctx
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return ctx
	}
	uid := ^uint32(0)
	_ = raw.Control(func(fd uintptr) {
		if peerUID, ok := unixPeerUID(fd); ok {
			uid = peerUID
		}
	})
	return context.WithValue(ctx, bridgePeerKey{}, uid)
}

func (b *relayBridge) authorizePeer(r *http.Request) bool {
	uid, ok := r.Context().Value(bridgePeerKey{}).(uint32)
	if !ok {
		return false
	}
	// In hosted guest mode, accept ONLY root (guestd, uid 0) so no dev-user
	// shell command can forge /internal/relay/deliver or /internal/relay/event (I-2340).
	if b.server != nil && b.server.cfg.Mode == "hosted" {
		return uid == 0
	}
	// Local dev / unit tests: accept root or same-user local process.
	return uid == 0 || int(uid) == os.Getuid()
}

// Close shuts down the bridge Unix socket, removes the socket file only if
// this instance bound it and still owns the inode, and revokes all tokens.
func (b *relayBridge) Close() {
	if b == nil {
		return
	}
	b.sockMu.Lock()
	defer b.sockMu.Unlock()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.leaving = true
	wasStarted := b.started
	srv := b.httpSrv
	sock := b.socketPath
	wasBound := b.bound
	boundInfo := b.boundInfo
	b.httpSrv = nil
	b.listener = nil
	b.bound = false
	b.boundInfo = nil
	clear(b.tokens)
	clear(b.activePIDs)
	clear(b.syncedTokens)
	b.mu.Unlock()

	b.stopTurnLoop()
	if wasStarted {
		select {
		case <-b.turnDone:
		case <-time.After(500 * time.Millisecond):
		}
	}
	b.deliverWG.Wait()

	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		_ = srv.Shutdown(shutCtx)
		cancel()
	}
	if wasBound && sock != "" {
		if boundInfo == nil {
			_ = os.Remove(sock)
		} else if cur, err := os.Lstat(sock); err == nil && os.SameFile(boundInfo, cur) {
			_ = os.Remove(sock)
		}
	}
}

// SocketPath returns the active bridge callback socket path, or "" if not listening.
func (b *relayBridge) SocketPath() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.listener == nil {
		return ""
	}
	return b.socketPath
}

// TriggerSync schedules an asynchronous debounced sync with guestd.
func (b *relayBridge) TriggerSync() {
	if b == nil {
		return
	}
	select {
	case b.syncCh <- struct{}{}:
	default:
	}
}

// TokenForThread returns (minting if needed) the ephemeral 256-bit capability
// token bound to threadID.
func (b *relayBridge) TokenForThread(threadID string) string {
	if b == nil || strings.TrimSpace(threadID) == "" {
		return ""
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ""
	}
	if tok, ok := b.tokens[threadID]; ok && tok != "" {
		b.mu.Unlock()
		return tok
	}
	tok := newRelayCapabilityToken()
	b.tokens[threadID] = tok
	b.carryTokensLocked()
	b.mu.Unlock()
	b.TriggerSync()
	return tok
}

// carryTokensLocked keeps the tokens for the next daemon: an agent that runs on
// has its own in its environment.
func (b *relayBridge) carryTokensLocked() {
	h := b.server.runner.held
	if h == nil {
		return
	}
	tokens := maps.Clone(b.tokens)
	h.state.change(func(d *carriedDoc) { d.Tokens = tokens })
}

// SyncIfStarted synchronously flushes current Workspace peers, tokens, and
// shared daemon PIDs to guestd when the bridge is active (DECISIONS I-2588).
func (b *relayBridge) SyncIfStarted(ctx context.Context) {
	if b == nil {
		return
	}
	b.mu.Lock()
	running := b.started && !b.closed
	b.mu.Unlock()
	if !running {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	b.SyncNow(syncCtx)
	cancel()
}

// EnsureTokenSynced returns threadID's capability token and synchronously
// flushes to guestd when the bridge is running and guestd has not yet
// confirmed this exact token (DECISIONS I-2588).
func (b *relayBridge) EnsureTokenSynced(ctx context.Context, threadID string) string {
	tok := b.TokenForThread(threadID)
	if tok == "" || b == nil {
		return tok
	}
	b.mu.Lock()
	needSync := b.started && !b.closed && b.syncedTokens[threadID] != tok
	b.mu.Unlock()
	if needSync {
		syncCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		b.SyncNow(syncCtx)
		cancel()
	}
	return tok
}

// RevokeThread deletes a thread's capability token and PID tracking and triggers sync.
func (b *relayBridge) RevokeThread(threadID string) {
	if b == nil || strings.TrimSpace(threadID) == "" {
		return
	}
	b.RevokeThreads([]string{threadID})
}

// RevokeThreads revokes capability tokens and PID tracking for multiple threads
// under one lock acquisition and triggers a single coalesced sync (I-2632).
func (b *relayBridge) RevokeThreads(threadIDs []string) {
	if b == nil || len(threadIDs) == 0 {
		return
	}
	b.mu.Lock()
	changed := false
	for _, threadID := range threadIDs {
		tid := strings.TrimSpace(threadID)
		if tid == "" {
			continue
		}
		delete(b.tokens, tid)
		delete(b.activePIDs, tid)
		delete(b.syncedTokens, tid)
		delete(b.syncedThreads, tid)
		changed = true
	}
	b.mu.Unlock()
	if changed {
		b.mu.Lock()
		b.carryTokensLocked()
		b.mu.Unlock()
		b.TriggerSync()
	}
}

// TrackThreadPID registers a running per-turn subprocess PID for threadID and
// synchronously flushes to guestd so kernel /proc identity is available before
// the subprocess makes its first repose-agents MCP call (I-2340).
func (b *relayBridge) TrackThreadPID(threadID string, pid int) {
	if b == nil || strings.TrimSpace(threadID) == "" || pid <= 1 {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	if b.activePIDs[threadID] == nil {
		b.activePIDs[threadID] = make(map[int]struct{})
	}
	b.activePIDs[threadID][pid] = struct{}{}
	shouldSync := b.started
	b.mu.Unlock()
	if !shouldSync {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	b.SyncNow(syncCtx)
	cancel()
}

// UntrackThreadPID removes an exited subprocess PID for threadID.
func (b *relayBridge) UntrackThreadPID(threadID string, pid int) {
	if b == nil || strings.TrimSpace(threadID) == "" || pid <= 1 {
		return
	}
	b.mu.Lock()
	if set := b.activePIDs[threadID]; set != nil {
		delete(set, pid)
		if len(set) == 0 {
			delete(b.activePIDs, threadID)
		}
	}
	b.mu.Unlock()
	b.TriggerSync()
}

func (b *relayBridge) syncLoop(ctx context.Context) {
	// Perform an initial sync shortly after startup.
	b.SyncNow(ctx)
	tick := time.NewTicker(relayBridgeSyncInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			b.SyncNow(ctx)
		case <-b.syncCh:
			// Brief coalesce window for back-to-back mutations.
			timer := time.NewTimer(relayBridgeDebounce)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			}
			// Drain any extra signal queued during coalesce.
			select {
			case <-b.syncCh:
			default:
			}
			b.SyncNow(ctx)
		}
	}
}

// SyncNow pushes the current snapshot of active Workspace threads, tokens,
// and daemon PIDs to guestd over /run/repose/hooks.sock.
// It reports whether guestd accepted the sync.
func (b *relayBridge) SyncNow(ctx context.Context) bool {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" {
		return false
	}
	b.ensureSocketHealthy()
	localSlug := b.server.fleet.LocalSlug()
	if localSlug == "" {
		return false
	}
	syncGen := b.stateGen.Load()
	threads := b.server.runner.ListThreads(ctx, localSlug, "")
	active := make([]ThreadSummary, 0, len(threads))
	held := make(map[string]bool, len(threads))
	for _, th := range threads {
		held[th.ID] = true
		if th.Settled {
			continue
		}
		active = append(active, th)
	}
	// Prioritize live working/needs_you threads, then pinned, then newest
	// UpdatedAt so the MaxWorkspacePeers sync ceiling never drops active threads (I-2632).
	sort.SliceStable(active, func(i, j int) bool {
		ri := syncThreadPriorityRank(active[i])
		rj := syncThreadPriorityRank(active[j])
		if ri != rj {
			return ri < rj
		}
		if active[i].UpdatedAt != active[j].UpdatedAt {
			return active[i].UpdatedAt > active[j].UpdatedAt
		}
		return active[i].ID < active[j].ID
	})
	slugs := buildWorkspacePeerSlugs(active)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return false
	}
	activeSet := make(map[string]bool, len(active))
	sentTokens := make(map[string]string, len(active))
	peers := make([]relay.WorkspacePeer, 0, len(active))
	known := len(b.tokens)
	for _, th := range active {
		activeSet[th.ID] = true
		tok := b.tokens[th.ID]
		if tok == "" {
			tok = newRelayCapabilityToken()
			b.tokens[th.ID] = tok
		}
		sentTokens[th.ID] = tok
		var pids []int
		for pid := range b.activePIDs[th.ID] {
			pids = append(pids, pid)
		}
		sort.Ints(pids)
		peers = append(peers, relay.WorkspacePeer{
			ID:             wsPeerID(th.ID),
			ThreadID:       th.ID,
			ParentThreadID: th.ParentThreadID,
			IsSubagent:     th.IsSubagent,
			Role:           th.SubagentRole,
			Name:           slugs[th.ID],
			Title:          th.Title,
			Agent:          string(th.Agent),
			Model:          th.Model,
			Dir:            shortWorkspaceDir(th.Worktree, b.server.homeDir),
			Branch:         th.Branch,
			AccessMode:     string(th.AccessMode),
			State:          normalizePeerState(th.Status),
			ActivePIDs:     pids,
			Token:          tok,
			UpdatedAt:      th.UpdatedAt,
			SpawnedBy:      th.SpawnedBy,
		})
	}
	// Prune what belongs to threads that are gone so nothing accumulates. A
	// settled thread keeps its token and its processes here, unsent: its agent
	// can still be up, and is the same process when the thread reopens (I-2736).
	changed := len(b.tokens) != known
	for tid := range b.tokens {
		if !held[tid] {
			delete(b.tokens, tid)
			changed = true
		}
	}
	if changed {
		b.carryTokensLocked()
	}
	for tid := range b.activePIDs {
		if !held[tid] {
			delete(b.activePIDs, tid)
		}
	}
	for tid := range b.syncedThreads {
		if !activeSet[tid] {
			delete(b.syncedThreads, tid)
		}
	}
	for tid := range b.syncedTokens {
		if !activeSet[tid] {
			delete(b.syncedTokens, tid)
		}
	}
	sock := ""
	if b.listener != nil {
		sock = b.socketPath
	}
	b.mu.Unlock()

	daemons := b.server.runner.sharedDaemonPIDs()
	b.mu.Lock()
	if len(b.testDaemonPIDs) > 0 {
		daemons = append(daemons, b.testDaemonPIDs...)
	}
	b.mu.Unlock()
	reqBody := relay.WorkspaceSyncRequest{
		CallbackSocket: sock,
		SyncGen:        syncGen,
		Peers:          peers,
		DaemonPIDs:     daemons,
	}
	status, code, ok := b.postToGuestdStatus(ctx, "/relay/workspace/sync", reqBody)
	if ok {
		b.mu.Lock()
		b.hasSynced = true
		b.syncFailing = false
		for tid, tok := range sentTokens {
			b.syncedThreads[tid] = true
			if b.tokens[tid] == tok {
				b.syncedTokens[tid] = tok
			}
		}
		b.mu.Unlock()
		if b.server != nil && b.server.runner != nil && b.server.runner.held != nil {
			if len(b.server.runner.held.listNotices()) > 0 {
				b.scheduleNoticeRetry()
			}
		}
		return true
	}
	now := time.Now()
	b.mu.Lock()
	shouldLog := !b.syncFailing || now.Sub(b.syncFailLogAt) >= time.Minute
	if shouldLog {
		b.syncFailing = true
		b.syncFailLogAt = now
	}
	b.mu.Unlock()
	if shouldLog && b.server != nil && b.server.log != nil {
		b.server.log.Warn("workspace relay sync failed",
			"event", "workspace_relay_bridge",
			"outcome", "sync_failed",
			"status", status,
			"code", code,
		)
	}
	return false
}

func (b *relayBridge) stopTurnLoop() {
	if b == nil {
		return
	}
	b.turnStopOnce.Do(func() {
		close(b.turnStopCh)
	})
}

// StopAccepting rejects new /internal/relay/deliver calls (returning 503
// no_reach so guestd retries on the replacement daemon) and waits for any
// in-flight deliveries to finish persisting before Leave() exits.
func (b *relayBridge) StopAccepting() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.leaving = true
	b.mu.Unlock()
	b.deliverWG.Wait()
}

// DrainTurns stops the turn event loop after flushing buffered events and any
// persisted pending notices to guestd while this process's /proc/<pid>/exe is
// still live.
func (b *relayBridge) DrainTurns(wait time.Duration) {
	if b == nil {
		return
	}
	b.mu.Lock()
	started := b.started
	b.mu.Unlock()
	b.stopTurnLoop()
	if !started {
		return
	}
	if wait <= 0 {
		wait = 2 * time.Second
	}
	select {
	case <-b.turnDone:
	case <-time.After(wait):
	}
}

func (b *relayBridge) enterDeliver() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.leaving {
		return false
	}
	b.deliverWG.Add(1)
	return true
}

func (b *relayBridge) scheduleNoticeRetry() {
	if b == nil {
		return
	}
	select {
	case b.retryNoticeCh <- struct{}{}:
	default:
	}
}

// NotifyTurnLifecycle enqueues a Workspace thread turn event (prompt, completed,
// error, needs_input) onto an ordered worker so lifecycle transitions never race.
func (b *relayBridge) NotifyTurnLifecycle(threadID, kind, state, summary string) {
	b.NotifyTurnLifecycleWithID("", threadID, kind, state, summary)
}

// NotifyTurnLifecycleWithID enqueues a turn lifecycle event; when noticeID is
// non-empty, notices/<noticeID>.json is removed only after guestd accepts the
// POST so a SIGTERM or SIGKILL before 200 OK never loses the notification.
func (b *relayBridge) NotifyTurnLifecycleWithID(noticeID, threadID, kind, state, summary string) {
	b.NotifyTurnLifecycleForTarget(noticeID, threadID, "", kind, state, summary, nil)
}

// canWakeApprover reports whether this bridge is started and configured to
// deliver turn lifecycle wakeups to guestd's hooks socket.
func (b *relayBridge) canWakeApprover() bool {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.started && !b.closed && !b.leaving
}

// NotifyTurnLifecycleForTarget enqueues a turn lifecycle event and optionally
// ensures notifyThreadID (e.g. a full-mode parent approver, I-3050) receives it.
// If onFail is non-nil, it is invoked asynchronously when delivery fails or the
// event cannot be queued so callers can fall back cleanly.
func (b *relayBridge) NotifyTurnLifecycleForTarget(noticeID, threadID, notifyThreadID, kind, state, summary string, onFail func()) {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" || strings.TrimSpace(threadID) == "" {
		if onFail != nil {
			go onFail()
		}
		return
	}
	maxSummary := 256
	if kind == "needs_input" {
		maxSummary = 512
	}
	b.enqueueTurnEvent(turnEvItem{
		noticeID: noticeID,
		ev: relay.WorkspaceTurnEvent{
			ThreadID:       threadID,
			Kind:           kind,
			State:          state,
			Summary:        captureToolOutput(strings.TrimSpace(summary), maxSummary),
			NotifyThreadID: strings.TrimSpace(notifyThreadID),
		},
		onFail: onFail,
	})
}

// NotifyGoalChainReset sends a synthetic prompt event marked GoalChainReset so
// older guestd builds reset legacy hop counters while post-I-2758 guestd keeps
// PairBurst loop protection intact for Goals.
func (b *relayBridge) NotifyGoalChainReset(threadID string) {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" || strings.TrimSpace(threadID) == "" {
		return
	}
	b.enqueueTurnEvent(turnEvItem{
		ev: relay.WorkspaceTurnEvent{
			ThreadID:       threadID,
			Kind:           "prompt",
			State:          "working",
			GoalChainReset: true,
		},
	})
}

func (b *relayBridge) enqueueTurnEvent(item turnEvItem) {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" || strings.TrimSpace(item.ev.ThreadID) == "" {
		if item.onFail != nil {
			go item.onFail()
		}
		return
	}
	b.mu.Lock()
	running := b.started && !b.closed
	b.mu.Unlock()
	if !running {
		if item.onFail != nil {
			go item.onFail()
		}
		return
	}
	select {
	case b.turnEvCh <- item:
	default:
		// Queue saturated under heavy burst: trigger reconcile sync and let
		// the notice retry loop pick up any persisted pending notice.
		b.TriggerSync()
		if item.noticeID != "" {
			b.scheduleNoticeRetry()
		}
		if item.onFail != nil {
			go item.onFail()
		}
	}
}

func (b *relayBridge) removePendingNotice(noticeID string) {
	if noticeID == "" || b == nil || b.server == nil || b.server.runner == nil || b.server.runner.held == nil {
		return
	}
	b.server.runner.held.removeNotice(noticeID)
}

func (b *relayBridge) threadIsActive(threadID string) bool {
	if b == nil || b.server == nil || b.server.runner == nil {
		return false
	}
	localSlug := b.server.fleet.LocalSlug()
	if localSlug == "" {
		return false
	}
	for _, th := range b.server.runner.ListThreads(context.Background(), localSlug, "") {
		if th.ID == threadID {
			return !th.Settled
		}
	}
	return false
}

func isRelayNotFound(status int, code string) bool {
	return status == http.StatusNotFound || code == relay.CodeNotFound
}

func (b *relayBridge) sendTurnEvent(ctx context.Context, item turnEvItem) bool {
	return b.sendTurnEventWithSync(ctx, item, false)
}

func (b *relayBridge) sendTurnEventWithSync(ctx context.Context, item turnEvItem, alreadySynced bool) bool {
	ev := item.ev
	synced := alreadySynced
	b.mu.Lock()
	known := b.syncedThreads[ev.ThreadID]
	b.mu.Unlock()
	if !known && !synced {
		if !b.SyncNow(ctx) {
			return false
		}
		synced = true
	}
	status, code, ok := b.postToGuestdStatus(ctx, "/relay/workspace/turn", ev)
	if ok {
		b.removePendingNotice(item.noticeID)
		return true
	}
	if isRelayNotFound(status, code) {
		if !synced {
			// guestd may have restarted and dropped its in-memory peer table:
			// re-sync once and retry immediately.
			if !b.SyncNow(ctx) {
				return false
			}
			status, code, ok = b.postToGuestdStatus(ctx, "/relay/workspace/turn", ev)
			if ok {
				b.removePendingNotice(item.noticeID)
				return true
			}
		}
		if isRelayNotFound(status, code) && !b.threadIsActive(ev.ThreadID) {
			b.removePendingNotice(item.noticeID)
			return true
		}
	}
	return false
}

func (b *relayBridge) isSyncFailing() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.syncFailing
}

func (b *relayBridge) turnEventLoop() {
	defer close(b.turnDone)
	const noticeRetryMaxDelay = 10 * time.Second
	var retryTimer *time.Timer
	var retryC <-chan time.Time
	retryDelay := 100 * time.Millisecond
	armRetry := func() {
		if retryTimer == nil {
			retryTimer = time.NewTimer(retryDelay)
		} else {
			if !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			retryTimer.Reset(retryDelay)
		}
		retryC = retryTimer.C
		if retryDelay < noticeRetryMaxDelay {
			retryDelay = min(retryDelay*2, noticeRetryMaxDelay)
		}
	}
	resetRetry := func() {
		retryDelay = 100 * time.Millisecond
		if retryTimer != nil {
			if !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			retryC = nil
		}
	}
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()

	drainOne := func(item turnEvItem) {
		if b.sendTurnEvent(context.Background(), item) {
			if b.server == nil || b.server.runner == nil || b.server.runner.held == nil || len(b.server.runner.held.listNotices()) == 0 {
				resetRetry()
			}
		} else {
			if item.noticeID != "" {
				armRetry()
			}
			if item.onFail != nil {
				go item.onFail()
			}
		}
	}
	retryDisk := func() {
		if b.server == nil || b.server.runner == nil {
			resetRetry()
			return
		}
		items := b.server.runner.collectPendingNotices()
		if len(items) == 0 {
			resetRetry()
			return
		}
		needSync := false
		b.mu.Lock()
		for _, it := range items {
			if !b.syncedThreads[it.ev.ThreadID] {
				needSync = true
				break
			}
		}
		b.mu.Unlock()
		syncedPass := false
		if needSync {
			if !b.SyncNow(context.Background()) {
				armRetry()
				return
			}
			syncedPass = true
		}
		allOK := true
		for _, it := range items {
			if !b.sendTurnEventWithSync(context.Background(), it, syncedPass) {
				allOK = false
				break
			}
		}
		if allOK {
			resetRetry()
		} else {
			armRetry()
		}
	}

	for {
		select {
		case item := <-b.turnEvCh:
			drainOne(item)
		case <-b.retryNoticeCh:
			if !b.isSyncFailing() {
				retryDelay = 100 * time.Millisecond
				armRetry()
			} else if retryC == nil {
				armRetry()
			}
		case <-retryC:
			retryC = nil
			retryDisk()
		case <-b.turnStopCh:
			// Drain buffered events and any surviving tmpfs notices with a bounded
			// context so SIGTERM / Leave() delivers settled turns before exit.
			drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			for {
				select {
				case item := <-b.turnEvCh:
					if drainCtx.Err() == nil {
						b.sendTurnEvent(drainCtx, item)
					}
				default:
					if b.server != nil && b.server.runner != nil {
						for _, it := range b.server.runner.collectPendingNotices() {
							if drainCtx.Err() != nil {
								break
							}
							if !b.sendTurnEvent(drainCtx, it) {
								break
							}
						}
					}
					cancel()
					return
				}
			}
		}
	}
}

// turnRetry spaces the attempts of a turn event guestd did not take.
var turnRetry = []time.Duration{100 * time.Millisecond, time.Second, 3 * time.Second, 5 * time.Second}

// reportTurn hands one turn event to guestd. An agent that waits for this
// thread hears its end from this event alone, so one that guestd did not take
// (it restarts, or its thread list lacks the thread) is sent again after a sync
// (I-2736). It gives up on a thread that is no longer open, and where no guestd
// ever answered.
func (b *relayBridge) reportTurn(ctx context.Context, ev relay.WorkspaceTurnEvent) {
	for _, wait := range turnRetry {
		if b.postToGuestd(ctx, "/relay/workspace/turn", ev) {
			return
		}
		b.mu.Lock()
		answered := b.hasSynced && !b.closed
		b.mu.Unlock()
		if !answered {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if !b.SyncNow(ctx) {
			continue
		}
		b.mu.Lock()
		open := b.syncedThreads[ev.ThreadID]
		b.mu.Unlock()
		if !open {
			return
		}
	}
	if b.postToGuestd(ctx, "/relay/workspace/turn", ev) || b.server.log == nil {
		return
	}
	b.server.log.Warn("guestd did not take a turn event", "event", "workspace_relay_bridge", "outcome", "turn_lost", "kind", ev.Kind)
}

func (b *relayBridge) postToGuestd(ctx context.Context, path string, payload any) bool {
	_, _, ok := b.postToGuestdStatus(ctx, path, payload)
	return ok
}

func (b *relayBridge) postToGuestdStatus(ctx context.Context, path string, payload any) (int, string, bool) {
	// With no hooks socket (Config.NoGuestdRelay, a daemon beside the machine's
	// own one) nothing goes to guestd: hooksUnixClient would fall back to the
	// machine's real socket.
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" {
		return 0, "", false
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, "", false
	}
	reqCtx, cancel := context.WithTimeout(ctx, relayBridgeSyncTimeout)
	defer cancel()
	client, cleanup := b.server.hooksUnixClient(relayBridgeSyncTimeout)
	defer cleanup()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://guestd"+path, bytes.NewReader(raw))
	if err != nil {
		return 0, "", false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", false
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, "", true
	}
	var ref struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &ref)
	return resp.StatusCode, strings.TrimSpace(ref.Code), false
}

func (b *relayBridge) handleDeliver(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSON(w, http.StatusForbidden, relay.WorkspaceDeliverResponse{
			Code:   "unauthorized",
			Reason: "caller not authorized on workspace relay bridge",
		})
		return
	}
	if !b.enterDeliver() {
		writeJSON(w, http.StatusServiceUnavailable, relay.WorkspaceDeliverResponse{
			Code:   relay.CodeNoReach,
			Reason: "workspace daemon is restarting",
		})
		return
	}
	defer b.deliverWG.Done()
	var req relay.WorkspaceDeliverRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, relay.WorkspaceDeliverResponse{
			Code:   "invalid_argument",
			Reason: "malformed delivery payload",
		})
		return
	}
	tid := strings.TrimSpace(req.ThreadID)
	text := strings.TrimSpace(req.Text)
	if tid == "" || text == "" {
		writeJSON(w, http.StatusBadRequest, relay.WorkspaceDeliverResponse{
			Code:   "invalid_argument",
			Reason: "thread_id and text are required",
		})
		return
	}
	localSlug := b.server.fleet.LocalSlug()
	ts := req.Timestamp
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	origin := &PeerOrigin{
		FromID:       req.FromID,
		FromName:     fallbackStr(req.FromName, req.FromLabel),
		FromLabel:    req.FromLabel,
		FromAgent:    normalizeOptionalAgentKind(req.FromAgent),
		FromThreadID: req.FromThreadID,
		FromBranch:   req.FromBranch,
		MsgID:        req.MsgID,
		ReplyTo:      req.ReplyTo,
		BroadcastID:  req.BroadcastID,
		IsBroadcast:  req.IsBroadcast,
		ToAll:        req.ToAll,
		Recipients:   req.Recipients,
		IsSpawn:      req.IsSpawn,
		IsWake:       req.IsWake,
		WakeKind:     req.WakeKind,
		ReceivedAt:   ts,
	}

	// Atomically verify thread is active/not settled and idle before starting
	// the peer-origin turn (no TOCTOU window between IsActive and dispatch).
	state, err := b.server.runner.DeliverPeerMessageIfIdle(r.Context(), localSlug, tid, text, origin)
	if err != nil {
		if errors.Is(err, errThreadNotFound) {
			writeJSON(w, http.StatusNotFound, relay.WorkspaceDeliverResponse{
				Code:   "not_found",
				Reason: "workspace thread not found or settled",
			})
			return
		}
		writeJSON(w, http.StatusConflict, relay.WorkspaceDeliverResponse{
			Code:   "delivery_failed",
			Reason: err.Error(),
		})
		return
	}
	// Persist the accepted turn / queue entry before returning 200 OK so guestd
	// never deletes wake mail before starting/<turn>.json and the thread record
	// are durable on disk.
	if state == "delivered" {
		b.server.keepWord(localSlug, tid)
	}
	// Retained for one release so a new Workspace daemon on an older guestd
	// still resets Goal lead hops (DECISIONS I-2758).
	resetHop := state == "delivered" && b.server.runner.isGoalInternalToLead(localSlug, tid, origin)
	writeJSON(w, http.StatusOK, relay.WorkspaceDeliverResponse{State: state, ResetHop: resetHop})
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (b *relayBridge) handleSpawn(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSON(w, http.StatusForbidden, relay.WorkspaceSpawnResponse{
			Code:   "unauthorized",
			Reason: "caller not authorized on workspace relay bridge",
		})
		return
	}
	var req relay.WorkspaceSpawnRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
			Code:   "invalid_argument",
			Reason: "malformed spawn payload",
		})
		return
	}
	localSlug := b.server.fleet.LocalSlug()
	if localSlug == "" || !b.server.fleet.Exists(localSlug) {
		writeJSON(w, http.StatusConflict, relay.WorkspaceSpawnResponse{
			Code:   "no_reach",
			Reason: "local workspace machine is unavailable",
		})
		return
	}

	// Re-check live caller thread state (access mode ceiling, agent, model, worktree)
	// directly inside ThreadRunner so mode changes made between sync ticks are enforced.
	var (
		callerAgent    AgentKind
		callerModel    string
		callerWorktree string
		callerAccess   AccessMode
	)
	if fromTID := strings.TrimSpace(req.FromThreadID); fromTID != "" {
		if callerTD, err := b.server.runner.GetThread(r.Context(), localSlug, fromTID); err == nil {
			callerAgent = callerTD.Agent
			callerModel = callerTD.Model
			callerWorktree = callerTD.Worktree
			callerAccess = callerTD.AccessMode
		}
	}
	if callerAccess == "" {
		if am := parseAccessModeStrict(req.CallerAccessMode); am != "" {
			callerAccess = am
		} else {
			callerAccess = AccessFull
		}
	}

	// Enforce machine-scaled concurrent working and agent-spawned open thread
	// caps against live ThreadRunner state (manual human open threads never
	// count toward the agent-spawned open cap, I-2632).
	defaultMaxWorking, defaultMaxSpawned := relay.MachineSpawnCaps(relay.ReadMemTotalBytes("/proc"))
	maxWorking := req.MaxWorkingThreads
	if maxWorking <= 0 {
		maxWorking = defaultMaxWorking
	}
	maxSpawnedOpen := req.MaxSpawnedOpenThreads
	if maxSpawnedOpen <= 0 {
		maxSpawnedOpen = defaultMaxSpawned
	}
	existing := b.server.runner.ListThreads(r.Context(), localSlug, "")
	workingCount := 0
	spawnedOpenCount := 0
	for _, th := range existing {
		if th.Settled {
			continue
		}
		if normalizePeerState(th.Status) == "working" {
			workingCount++
		}
		if strings.TrimSpace(th.SpawnedBy) != "" {
			spawnedOpenCount++
		}
	}
	if spawnedOpenCount >= maxSpawnedOpen {
		writeJSON(w, http.StatusConflict, relay.WorkspaceSpawnResponse{
			Code:   relay.CodeSpawnLimit,
			Reason: fmt.Sprintf("this machine already has %d open agent-spawned Workspace threads (limit %d for this machine size)", spawnedOpenCount, maxSpawnedOpen),
			Hint:   "reuse an existing thread with " + relaymcp.ToolSend + " or mark finished threads done",
		})
		return
	}
	if strings.TrimSpace(req.PromptHint) != "" && workingCount >= maxWorking {
		writeJSON(w, http.StatusConflict, relay.WorkspaceSpawnResponse{
			Code:   relay.CodeSpawnLimit,
			Reason: fmt.Sprintf("this machine already has %d working Workspace threads (limit %d for this machine size)", workingCount, maxWorking),
			Hint:   "wait for a working thread to finish or resize the machine for more concurrency",
		})
		return
	}

	// Goal worker policy (AX-1, I-2742):
	// - Strict pinned: enforces the configured agent/model/effort on every spawn,
	//   clearing mismatched effort if agent changed and policy has no effort.
	// - Pool mode: dynamically allows any entry in w.Pool (and fallback when allowed);
	//   if the caller omitted agent/model, picks the first healthy entry in w.Pool.
	// - Default pinned (non-strict): applies only where the caller omitted agent/model/effort,
	//   so mixed-model workflows and low-effort read subagents are honored.
	var workerPolicyNote string
	var strictOverride bool
	if w := b.server.runner.goalWorkers(localSlug, strings.TrimSpace(req.FromThreadID)); w != nil {
		origAgent := strings.ToLower(strings.TrimSpace(req.Agent))
		origModel := strings.TrimSpace(req.Model)
		origEffort := strings.ToLower(strings.TrimSpace(req.Effort))
		switch w.effectiveMode() {
		case GoalWorkerModeAuto:
			// Dynamic across all healthy harnesses: leave caller choice intact.
		case GoalWorkerModePool:
			if origAgent == "" && origModel == "" && len(w.Pool) > 0 {
				// Pick first healthy entry in the pool (skipping currently rate-limited accounts).
				accounts := b.server.runner.Usage(localSlug)
				chosen := w.Pool[0]
				now := time.Now()
				for _, entry := range w.Pool {
					if ok, _ := accountStatusFor(accounts, entry.Agent, entry.Family, now); ok {
						chosen = entry
						break
					}
				}
				req.Agent = string(chosen.Agent)
				if chosen.Model != "" {
					req.Model = chosen.Model
				} else if chosen.Family != "" {
					req.Model = chosen.Family
				}
				if origEffort == "" && chosen.Effort != "" {
					req.Effort = string(chosen.Effort)
				}
			}
		default:
			if w.Strict {
				req.Agent, req.Model = string(w.Agent), w.Model
				if w.Effort != "" {
					req.Effort = string(w.Effort)
				} else if origAgent != "" && origAgent != string(w.Agent) {
					req.Effort = ""
				}
				if (origAgent != "" && origAgent != string(w.Agent)) ||
					(origModel != "" && origModel != w.Model) ||
					(origEffort != "" && w.Effort != "" && origEffort != string(w.Effort)) {
					strictOverride = true
					workerPolicyNote = fmt.Sprintf("Goal worker policy (strict) selected %s", w.Agent)
					if w.Model != "" {
						workerPolicyNote += "/" + w.Model
					}
					if w.Effort != "" {
						workerPolicyNote += " (" + string(w.Effort) + " effort)"
					}
					workerPolicyNote += "."
				}
			} else {
				if origAgent == "" && origModel == "" {
					req.Agent = string(w.Agent)
					req.Model = w.Model
				} else if origAgent == string(w.Agent) && origModel == "" {
					req.Model = w.Model
				}
				if origEffort == "" && w.Effort != "" {
					resolvedAgent := strings.ToLower(strings.TrimSpace(req.Agent))
					if resolvedAgent == "" {
						resolvedAgent = string(callerAgent)
					}
					callerAskedPlanSubagent := !req.TopLevel && strings.EqualFold(strings.TrimSpace(req.AccessMode), string(AccessPlan))
					if resolvedAgent == string(w.Agent) && !callerAskedPlanSubagent {
						req.Effort = string(w.Effort)
					}
				}
			}
		}
	}

	// Validate and resolve agent.
	var agent AgentKind
	if rawAgent := strings.ToLower(strings.TrimSpace(req.Agent)); rawAgent != "" {
		agent = parseSpawnAgentKind(rawAgent)
		if agent == "" {
			writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
				Code:   "invalid_argument",
				Reason: fmt.Sprintf("unknown agent %q; use claude, codex, agy, gemini, opencode, or pi", req.Agent),
			})
			return
		}
	} else if callerAgent != "" {
		agent = callerAgent
	} else if fromAg := parseSpawnAgentKind(req.FromAgent); fromAg != "" {
		agent = fromAg
	} else {
		agent = AgentClaude
	}

	// Validate and enforce access_mode ceiling (never escalate above caller).
	access := callerAccess
	if rawAccess := strings.TrimSpace(req.AccessMode); rawAccess != "" {
		parsed := parseAccessModeStrict(rawAccess)
		if parsed == "" {
			writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
				Code:   "invalid_argument",
				Reason: fmt.Sprintf("unknown access_mode %q; use plan, supervised, or full", req.AccessMode),
			})
			return
		}
		if relay.AccessModeRank(string(parsed)) > relay.AccessModeRank(string(callerAccess)) {
			writeJSON(w, http.StatusConflict, relay.WorkspaceSpawnResponse{
				Code:   relay.CodeAccessEscalation,
				Reason: fmt.Sprintf("cannot spawn a %s thread from a %s thread", parsed, callerAccess),
				Hint:   fmt.Sprintf("omit access_mode or pass %s", callerAccess),
			})
			return
		}
		access = parsed
	}

	// Validate effort.
	effortStr := strings.ToLower(strings.TrimSpace(req.Effort))
	if effortStr != "" && effortStr != "low" && effortStr != "medium" && effortStr != "high" && effortStr != "xhigh" && effortStr != "max" {
		writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
			Code:   "invalid_argument",
			Reason: fmt.Sprintf("unknown effort %q; use low, medium, high, xhigh, or max", req.Effort),
		})
		return
	}
	effort := EffortLevel(effortStr)
	// Default read-only delegated subagents to low effort when the caller omits
	// effort, avoiding unnecessary thinking-token burn on quick scans (I-2645).
	if effort == "" && !req.TopLevel && access == AccessPlan {
		effort = EffortLow
	}

	// Inherit caller model only when spawning the same agent brand; otherwise
	// honor the user's saved per-agent Workspace preference (when valid in the
	// live catalog) before falling back to the live discovered provider default
	// (DECISIONS I-2813).
	model := strings.TrimSpace(req.Model)
	if model == "" && callerModel != "" && callerAgent == agent {
		model = callerModel
	}
	var modelNote string
	if b.server != nil && b.server.runner != nil && b.server.runner.models != nil {
		snap := b.server.runner.models.AgentsForResolve(r.Context(), agent)
		fromPrefs := false
		if model == "" && b.server.notifier != nil {
			prefs := b.server.notifier.GetPreferences(localSlug)
			if prefModel, prefEff, ok := resolveEffectiveDefaultForAgent(snap, prefs, agent, effort); ok {
				model = prefModel
				effort = prefEff
				fromPrefs = true
			}
		}
		if len(snap) > 0 {
			model, effort, modelNote = resolveSpawnModelAndEffortDetailed(snap, agent, model, effort, !fromPrefs)
		}
	} else if model == "" && b.server != nil && b.server.notifier != nil {
		prefs := b.server.notifier.GetPreferences(localSlug)
		if prefModel, prefEff, ok := resolveEffectiveDefaultForAgent(nil, prefs, agent, effort); ok {
			model = prefModel
			effort = prefEff
		}
	}

	// Validate and resolve workspace directory / isolated git worktree BEFORE
	// creating the thread so invalid refs or dirs leave zero orphan threads.
	if strings.TrimSpace(req.Dir) != "" && req.NewWorktree {
		writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
			Code:   "invalid_argument",
			Reason: "cannot set both dir and new_worktree",
		})
		return
	}
	// Enforce Goal Policy Envelope (I-2768): worktrees_only isolates write-capable
	// workers and base_branch sets the default base for new worktrees.
	var goalPol *GoalPolicy
	if pol := b.server.runner.goalPolicy(localSlug, strings.TrimSpace(req.FromThreadID)); pol != nil {
		goalPol = pol
		if pol.WorktreesOnly && access != AccessPlan && !req.NewWorktree && strings.TrimSpace(req.Dir) == "" {
			req.NewWorktree = true
		}
		if pol.BaseBranch != "" && req.NewWorktree && strings.TrimSpace(req.BaseBranch) == "" {
			req.BaseBranch = pol.BaseBranch
		}
	}
	var targetWorktree string
	switch {
	case req.NewWorktree:
		wtReq := CreateWorktreeRequest{
			Branch:     strings.TrimSpace(req.Branch),
			BaseBranch: strings.TrimSpace(req.BaseBranch),
			Path:       fallbackStr(strings.TrimSpace(req.Branch), strings.TrimSpace(req.Title)),
		}
		wtRes, err := b.server.CreateGitWorktree(r.Context(), localSlug, wtReq)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
				Code:   "invalid_argument",
				Reason: err.Error(),
				Hint:   "pass a valid branch/base_branch or omit new_worktree to share the current checkout",
			})
			return
		}
		targetWorktree = wtRes.Worktree.Path
	case strings.TrimSpace(req.Dir) != "":
		// Discover fresh worktrees so a worktree created moments ago via git CLI matches immediately.
		b.server.runner.worktreesCache.Forget(b.server.repoRootPath())
		worktrees := DiscoverWorktrees(r.Context(), b.server.repoRootPath())
		matched, ok := matchStrictWorktree(req.Dir, b.server.homeDir, worktrees)
		if !ok {
			names := make([]string, 0, min(len(worktrees), 8))
			for i := 0; i < len(worktrees) && i < 8; i++ {
				names = append(names, worktrees[i].Name)
			}
			hint := "pass new_worktree=true to create a new worktree"
			if len(names) > 0 {
				hint = fmt.Sprintf("use one of: %s, or pass new_worktree=true", strings.Join(names, ", "))
			}
			writeJSON(w, http.StatusBadRequest, relay.WorkspaceSpawnResponse{
				Code:   "invalid_argument",
				Reason: fmt.Sprintf("dir %q does not match any worktree in this project", req.Dir),
				Hint:   hint,
			})
			return
		}
		if goalPol != nil && goalPol.WorktreesOnly && access != AccessPlan && b.server.runner.checkWorktreePolicyViolation(matched) {
			writeJSON(w, http.StatusConflict, relay.WorkspaceSpawnResponse{
				Code:   "policy_refused",
				Reason: "goal policy requires isolated worktrees for write-capable workers",
				Hint:   "pass new_worktree=true or target a non-main worktree",
			})
			return
		}
		targetWorktree = matched
	default:
		if callerWorktree != "" {
			targetWorktree = callerWorktree
		} else if fromDir := strings.TrimSpace(req.FromDir); fromDir != "" {
			worktrees := b.server.runner.discoverWorktreesCached(r.Context(), b.server.repoRootPath())
			if matched, ok := matchStrictWorktree(fromDir, b.server.homeDir, worktrees); ok {
				targetWorktree = matched
			} else {
				absDir := expandHome(fromDir)
				if !filepath.IsAbs(absDir) && b.server.homeDir != "" {
					absDir = filepath.Join(b.server.homeDir, fromDir)
				}
				if matched, _ := ResolveWorktreeForPath(absDir, worktrees); matched != "" {
					targetWorktree = matched
				}
			}
		}
	}

	explicitTitle := strings.TrimSpace(req.Title)
	parentTID := ""
	isSubagent := false
	subagentRole := ""
	if !req.TopLevel && strings.TrimSpace(req.FromThreadID) != "" {
		parentTID = strings.TrimSpace(req.FromThreadID)
		isSubagent = true
		subagentRole = strings.ToLower(strings.TrimSpace(req.Role))
		if subagentRole == "" {
			subagentRole = "subagent"
		}
	}
	td, err := b.server.runner.CreateThread(r.Context(), localSlug, CreateThreadRequest{
		Title:          explicitTitle,
		ParentThreadID: parentTID,
		IsSubagent:     isSubagent,
		SubagentRole:   subagentRole,
		Agent:          agent,
		Model:          model,
		Effort:         effort,
		Worktree:       targetWorktree,
		AccessMode:     access,
		// One meaning on every surface: the caller's thread. A caller with no
		// thread (an agent in a tmux pane) leaves its peer id, so the spawn
		// caps still count the thread.
		SpawnedBy: fallbackStr(strings.TrimSpace(req.FromThreadID), strings.TrimSpace(req.FromID)),
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, relay.WorkspaceSpawnResponse{
			Code:   "spawn_failed",
			Reason: err.Error(),
		})
		return
	}
	if explicitTitle == "" && strings.TrimSpace(req.PromptHint) != "" {
		autoTitle := cleanThreadTitle(req.PromptHint)
		if autoTitle != "" {
			b.server.runner.setAutoTitle(localSlug, td.ID, autoTitle)
			td.Title = autoTitle
		}
	}

	tok := b.TokenForThread(td.ID)
	allActive := make([]ThreadSummary, 0, len(existing)+1)
	for _, th := range b.server.runner.ListThreads(r.Context(), localSlug, "") {
		if !th.Settled {
			allActive = append(allActive, th)
		}
	}
	slugs := buildWorkspacePeerSlugs(allActive)
	slug := slugs[td.ID]
	if slug == "" {
		slug = slugifyPeerTitle(td.Title, string(td.Agent), td.ID)
	}

	peer := relay.WorkspacePeer{
		ID:             wsPeerID(td.ID),
		ThreadID:       td.ID,
		ParentThreadID: td.ParentThreadID,
		IsSubagent:     td.IsSubagent,
		Role:           td.SubagentRole,
		Name:           slug,
		Title:          td.Title,
		Agent:          string(td.Agent),
		Model:          td.Model,
		Dir:            shortWorkspaceDir(td.Worktree, b.server.homeDir),
		Branch:         td.Branch,
		AccessMode:     string(td.AccessMode),
		State:          normalizePeerState(td.Status),
		Token:          tok,
		UpdatedAt:      td.UpdatedAt,
		SpawnedBy:      td.SpawnedBy,
	}

	// Advance the monotonic state generation so any in-flight SyncNow that
	// snapshotted ListThreads before CreateThread cannot erase this peer in guestd.
	spawnGen := b.stateGen.Add(1)

	// Mark token/thread synced once returned to guestd (guestd inserts it synchronously
	// before dispatching turn 1), and schedule a background sync for full convergence.
	b.mu.Lock()
	if !b.closed {
		b.syncedThreads[td.ID] = true
		b.syncedTokens[td.ID] = tok
	}
	b.mu.Unlock()
	b.TriggerSync()
	b.server.keepWord(localSlug, td.ID)

	defaultNotify := req.TopLevel && strings.TrimSpace(req.PromptHint) != "" &&
		b.server.runner.isGoalLead(localSlug, strings.TrimSpace(req.FromThreadID))
	if strictOverride && b.server.log != nil {
		b.server.log.Info("goal strict worker policy applied",
			"event", "goal_worker_policy_override",
			"thread_id", td.ID,
			"agent", string(td.Agent),
			"model", td.Model,
			"effort", string(td.Effort),
		)
	}

	spawnHint := workerPolicyNote
	if modelNote != "" {
		if spawnHint != "" {
			spawnHint += " " + modelNote
		} else {
			spawnHint = modelNote
		}
	}

	writeJSON(w, http.StatusOK, relay.WorkspaceSpawnResponse{
		Peer:          peer,
		SyncGen:       spawnGen,
		Model:         td.Model,
		AccessMode:    string(td.AccessMode),
		Dir:           td.Worktree,
		Branch:        td.Branch,
		DefaultNotify: defaultNotify,
		Hint:          spawnHint,
	})
}

func (b *relayBridge) handleManageSubagent(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSON(w, http.StatusForbidden, relay.WorkspaceManageSubagentResponse{
			Code:   "unauthorized",
			Reason: "caller not authorized on workspace relay bridge",
		})
		return
	}
	if !b.enterDeliver() {
		writeJSON(w, http.StatusServiceUnavailable, relay.WorkspaceManageSubagentResponse{
			Code:   relay.CodeNoReach,
			Reason: "workspace daemon is restarting",
		})
		return
	}
	defer b.deliverWG.Done()
	var req relay.WorkspaceManageSubagentRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, relay.WorkspaceManageSubagentResponse{
			Code:   "invalid_argument",
			Reason: "malformed manage_subagent payload",
		})
		return
	}
	localSlug := b.server.fleet.LocalSlug()
	if localSlug == "" || !b.server.fleet.Exists(localSlug) {
		writeJSON(w, http.StatusConflict, relay.WorkspaceManageSubagentResponse{
			Code:   "no_reach",
			Reason: "local workspace machine is unavailable",
		})
		return
	}
	res, err := b.server.runner.ManageSubagent(
		r.Context(),
		localSlug,
		req.FromThreadID,
		req.TargetThreadID,
		req.Action,
		req.AccessMode,
		req.ApprovalID,
		req.Scope,
	)
	if err != nil {
		var merr *SubagentManageError
		if errors.As(err, &merr) {
			status := http.StatusConflict
			switch merr.Code {
			case relay.CodeInvalidArg:
				status = http.StatusBadRequest
			case relay.CodeForbidden:
				status = http.StatusForbidden
			case relay.CodeNotFound:
				status = http.StatusNotFound
			}
			writeJSON(w, status, relay.WorkspaceManageSubagentResponse{
				Code:   merr.Code,
				Reason: merr.Reason,
				Hint:   merr.Hint,
			})
			return
		}
		writeJSON(w, http.StatusConflict, relay.WorkspaceManageSubagentResponse{
			Code:   "manage_failed",
			Reason: err.Error(),
		})
		return
	}
	b.stateGen.Add(1)
	b.TriggerSync()
	if req.Action == "stop" || req.Action == "set_mode" || req.Action == "clear" {
		b.server.keepWord(localSlug, req.TargetThreadID)
	}
	writeJSON(w, http.StatusOK, relay.WorkspaceManageSubagentResponse{
		ThreadID:   res.ThreadID,
		Action:     res.Action,
		AccessMode: res.AccessMode,
		Status:     res.Status,
		ApprovalID: res.ApprovalID,
		Decision:   res.Decision,
		Settled:    res.Settled,
	})
}

const maxRelayCatalogModelsPerAgent = 16

// handleModels returns installed harnesses, their effective Workspace default
// model/effort (respecting per-agent user preferences), compact available model
// IDs, and any version-gated models for agents_list(include_models=true) (I-2813).
func (b *relayBridge) handleModels(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "unauthorized"})
		return
	}
	if b.server == nil || b.server.runner == nil || b.server.runner.models == nil {
		writeJSON(w, http.StatusOK, relay.WorkspaceModelsResponse{Agents: []relay.AgentModelCatalog{}})
		return
	}
	localSlug := b.server.fleet.LocalSlug()
	var prefs MachinePreferences
	if b.server.notifier != nil && localSlug != "" {
		prefs = b.server.notifier.GetPreferences(localSlug)
	}
	agents := b.server.runner.models.AgentsForResolve(r.Context(), "")
	out := make([]relay.AgentModelCatalog, 0, len(agents))
	for _, opt := range agents {
		if !opt.Installed {
			continue
		}
		effModel := opt.DefaultModel
		var effEffort EffortLevel
		if pm, pe, ok := resolveEffectiveDefaultForAgent(agents, prefs, opt.Kind, ""); ok && pm != "" {
			effModel = pm
			effEffort = pe
		}
		models := make([]string, 0, min(maxRelayCatalogModelsPerAgent, len(opt.Models)))
		seen := make(map[string]bool, maxRelayCatalogModelsPerAgent)
		add := func(id string) {
			if id == "" || seen[id] || len(models) >= maxRelayCatalogModelsPerAgent {
				return
			}
			seen[id] = true
			models = append(models, id)
		}
		if effModel != "" {
			add(effModel)
		}
		for _, m := range opt.Models {
			if m.Section == "" || m.Section == "main" {
				add(m.ID)
			}
		}
		for _, m := range opt.Models {
			add(m.ID)
		}
		var gated []relay.VersionGatedCatalog
		for _, vg := range opt.VersionGated {
			gated = append(gated, relay.VersionGatedCatalog{
				ID:         vg.ID,
				MinVersion: vg.MinVersion,
			})
		}
		out = append(out, relay.AgentModelCatalog{
			Agent:            string(opt.Kind),
			DefaultModel:     effModel,
			DefaultEffort:    string(effEffort),
			Models:           models,
			TotalModels:      len(opt.Models),
			InstalledVersion: opt.InstalledVersion,
			VersionGated:     gated,
		})
	}
	writeJSON(w, http.StatusOK, relay.WorkspaceModelsResponse{Agents: out})
}

func syncThreadPriorityRank(th ThreadSummary) int {
	switch normalizePeerState(th.Status) {
	case "working":
		return 0
	case "needs_input":
		return 1
	default:
		if th.Pinned {
			return 2
		}
		return 3
	}
}

func parseSpawnAgentKind(raw string) AgentKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(AgentClaude):
		return AgentClaude
	case string(AgentCodex):
		return AgentCodex
	case string(AgentAgy):
		return AgentAgy
	case string(AgentGemini):
		return AgentGemini
	case string(AgentOpenCode):
		return AgentOpenCode
	case string(AgentPi):
		return AgentPi
	default:
		return ""
	}
}

func parseAccessModeStrict(raw string) AccessMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(AccessPlan):
		return AccessPlan
	case string(AccessSupervised):
		return AccessSupervised
	case string(AccessFull):
		return AccessFull
	default:
		return ""
	}
}

func matchStrictWorktree(query, homeDir string, worktrees []Worktree) (string, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", false
	}
	cleanAbs := filepath.Clean(expandHome(q))
	relUnderHome := ""
	if homeDir != "" && !filepath.IsAbs(q) && !strings.HasPrefix(q, "~") {
		relUnderHome = filepath.Clean(filepath.Join(homeDir, q))
	}
	for _, wt := range worktrees {
		wp := filepath.Clean(wt.Path)
		if wp == cleanAbs || (relUnderHome != "" && wp == relUnderHome) || wt.Name == q || wt.Branch == q {
			return wt.Path, true
		}
	}
	return "", false
}

func (b *relayBridge) handleEvent(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "unauthorized"})
		return
	}
	var ev relay.RelayFeedEvent
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&ev); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "malformed event"})
		return
	}
	localSlug := b.server.fleet.LocalSlug()
	switch ev.Type {
	case "relay.message":
		ts := ev.Timestamp
		if ts == "" {
			ts = time.Now().UTC().Format(time.RFC3339)
		}
		recips := make([]RelayRecipientStatus, 0, len(ev.Recipients))
		for _, rr := range ev.Recipients {
			recips = append(recips, RelayRecipientStatus{
				ID:            rr.ID,
				Name:          rr.Name,
				Agent:         normalizeOptionalAgentKind(rr.Agent),
				ThreadID:      rr.ThreadID,
				Status:        normalizeDeliveryStatus(rr.Status),
				QueuePosition: rr.QueuePosition,
				Reason:        rr.Reason,
			})
		}
		msg := RelayMessage{
			ID:           fallbackStr(ev.ID, newRelayMsgID()),
			BroadcastID:  ev.BroadcastID,
			IsBroadcast:  ev.IsBroadcast,
			ToAll:        ev.ToAll,
			From:         ev.From,
			FromName:     fallbackStr(ev.FromName, ev.From),
			FromAgent:    normalizeOptionalAgentKind(ev.FromAgent),
			FromThreadID: ev.FromThreadID,
			FromBranch:   ev.FromBranch,
			To:           ev.To,
			ToName:       fallbackStr(ev.ToName, ev.To),
			ToAgent:      normalizeOptionalAgentKind(ev.ToAgent),
			ToThreadID:   ev.ToThreadID,
			ToBranch:     ev.ToBranch,
			Recipients:   recips,
			Timestamp:    ts,
			Preview:      buildRelayPreview(ev.Body),
			Body:         truncateUTF8(ev.Body, maxRelayTextBytes),
			ReplyTo:      ev.ReplyTo,
			Status:       normalizeDeliveryStatus(ev.Status),
			ThreadID:     fallbackStr(ev.ToThreadID, ev.FromThreadID),
		}
		b.server.recordRelayMessage(localSlug, msg)
		b.server.broker.Publish(WorkspaceEvent{
			Type:    "relay.message",
			Machine: localSlug,
			Payload: msg,
		})

	case "relay.delivery":
		status := normalizeDeliveryStatus(ev.Status)
		b.server.updateRelayMessageDelivery(localSlug, ev.ID, ev.RecipientID, status, ev.Reason)
		b.server.broker.Publish(WorkspaceEvent{
			Type:    "relay.delivery",
			Machine: localSlug,
			Payload: map[string]any{
				"id":           ev.ID,
				"recipient_id": ev.RecipientID,
				"status":       status,
				"reason":       ev.Reason,
				"timestamp":    ev.Timestamp,
			},
		})

	case "relay.peers":
		b.server.broker.Publish(WorkspaceEvent{
			Type:    "relay.peers",
			Machine: localSlug,
		})
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// wsPeerID derives a stable, deterministic peer ID from a Workspace thread ID.
func wsPeerID(threadID string) string {
	sum := sha256.Sum256([]byte("repose-ws-peer:" + threadID))
	return "ws-" + hex.EncodeToString(sum[:7])
}

func newRelayCapabilityToken() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func normalizeOptionalAgentKind(raw string) AgentKind {
	k := AgentKind(strings.ToLower(strings.TrimSpace(raw)))
	if isValidAgentKind(k) {
		return k
	}
	return ""
}

func shortWorkspaceDir(wt, homeDir string) string {
	wt = filepath.Clean(strings.TrimSpace(wt))
	if wt == "" || wt == "." {
		return ""
	}
	if homeDir != "" {
		home := filepath.Clean(homeDir)
		if wt == home {
			return "."
		}
		if rel, ok := strings.CutPrefix(wt, home+"/"); ok && rel != "" {
			return rel
		}
	}
	return filepath.Base(wt)
}

// buildWorkspacePeerSlugs converts thread titles into clean, human-readable
// lowercase slugs with deterministic collision disambiguation (-2, -3, ...).
func buildWorkspacePeerSlugs(threads []ThreadSummary) map[string]string {
	sorted := make([]ThreadSummary, len(threads))
	copy(sorted, threads)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})
	counts := make(map[string]int, len(sorted))
	out := make(map[string]string, len(sorted))
	for _, th := range sorted {
		base := slugifyPeerTitle(th.Title, string(th.Agent), th.ID)
		counts[base]++
		if counts[base] == 1 {
			out[th.ID] = base
		} else {
			out[th.ID] = fmt.Sprintf("%s-%d", base, counts[base])
		}
	}
	return out
}

func slugifyPeerTitle(title, agent, threadID string) string {
	raw := strings.ToLower(strings.TrimSpace(title))
	if raw == "" || raw == "new thread" || raw == "untitled thread" {
		if len(threadID) >= 6 {
			return agent + "-" + strings.ToLower(threadID[len(threadID)-6:])
		}
		return agent
	}
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= maxRelayPeerSlugLen {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		if len(threadID) >= 6 {
			return agent + "-" + strings.ToLower(threadID[len(threadID)-6:])
		}
		return agent
	}
	return slug
}

// formatPeerModelPrompt frames a structured PeerOrigin message cleanly for the
// LLM while keeping Turn.Prompt free of raw protocol boilerplate (DECISIONS I-2342).
func formatPeerModelPrompt(text string, origin *PeerOrigin) string {
	if origin == nil {
		return text
	}
	if origin.IsWake {
		return "[from the agent relay] " + text
	}
	header := origin.FromLabel
	if header == "" {
		shortID := origin.FromID
		if len(shortID) > 9 {
			shortID = shortID[:9]
		}
		parts := []string{}
		if origin.FromAgent != "" {
			parts = append(parts, string(origin.FromAgent))
		}
		if origin.FromName != "" && origin.FromName != string(origin.FromAgent) {
			parts = append(parts, origin.FromName)
		}
		if shortID != "" {
			parts = append(parts, "("+shortID+")")
		}
		header = strings.Join(parts, " ")
	}
	if origin.FromBranch != "" {
		header += " · branch " + origin.FromBranch
	}
	var b strings.Builder
	if origin.IsSpawn {
		b.WriteString("[spawned by ")
	} else {
		b.WriteString("[from ")
	}
	b.WriteString(header)
	b.WriteString("]")
	if origin.IsBroadcast {
		b.WriteString(" [broadcast]")
	}
	if origin.ReplyTo != "" {
		b.WriteString(" [reply_to ")
		b.WriteString(origin.ReplyTo)
		b.WriteString("]")
	}
	b.WriteString("\n")
	b.WriteString(text)
	if origin.FromID != "" && origin.MsgID != "" {
		if origin.IsBroadcast {
			b.WriteString("\n\n(broadcast from ")
			b.WriteString(fallbackStr(origin.FromName, origin.FromID))
			b.WriteString("; reply 1-to-1 with " + relaymcp.ToolSend + " to=")
			b.WriteString(origin.FromID)
			b.WriteString(" reply_to=")
			b.WriteString(origin.MsgID)
			b.WriteString(")")
		} else {
			b.WriteString("\n\n(reply with " + relaymcp.ToolSend + " to=")
			b.WriteString(origin.FromID)
			b.WriteString(" reply_to=")
			b.WriteString(origin.MsgID)
			b.WriteString(")")
		}
	}
	return b.String()
}
