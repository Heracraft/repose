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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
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

// relayBridge maintains the local Unix-socket bridge between repose-workspace
// and guestd's agent relay (DECISIONS I-2340, I-2342).
type relayBridge struct {
	server *Server

	sockMu     sync.Mutex // serializes startSocket / ensureSocketHealthy / Close socket lifecycle
	mu         sync.Mutex
	socketPath string
	listener   net.Listener
	httpSrv    *http.Server
	started    bool
	bound      bool
	boundInfo  os.FileInfo
	hasSynced  bool
	closed     bool

	// Per-thread ephemeral 256-bit random capability tokens, revoked on
	// thread delete, archive eviction, or server shutdown. Never logged or persisted.
	tokens map[string]string
	// Live per-turn subprocess PIDs per thread_id.
	activePIDs map[string]map[int]struct{}
	// Thread IDs known to have been synced to guestd at least once.
	syncedThreads map[string]bool
	// Last capability token confirmed synced to guestd per thread_id.
	syncedTokens map[string]string
	// Optional extra daemon PIDs for package tests simulating shared daemons.
	testDaemonPIDs []relay.WorkspaceDaemonPID

	syncCh   chan struct{}
	turnEvCh chan relay.WorkspaceTurnEvent
}

func newRelayBridge(s *Server, socketPath string) *relayBridge {
	return &relayBridge{
		server:        s,
		socketPath:    strings.TrimSpace(socketPath),
		tokens:        make(map[string]string),
		activePIDs:    make(map[string]map[int]struct{}),
		syncedThreads: make(map[string]bool),
		syncedTokens:  make(map[string]string),
		syncCh:        make(chan struct{}, 1),
		turnEvCh:      make(chan relay.WorkspaceTurnEvent, 64),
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
	go b.turnEventLoop(ctx)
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
	mux.HandleFunc("POST /internal/relay/event", b.handleEvent)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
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
	b.mu.Unlock()
	b.TriggerSync()
	return tok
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
	b.mu.Lock()
	delete(b.tokens, threadID)
	delete(b.activePIDs, threadID)
	delete(b.syncedTokens, threadID)
	b.mu.Unlock()
	b.TriggerSync()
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
func (b *relayBridge) SyncNow(ctx context.Context) {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" {
		return
	}
	b.ensureSocketHealthy()
	localSlug := b.server.fleet.LocalSlug()
	if localSlug == "" {
		return
	}
	threads := b.server.runner.ListThreads(ctx, localSlug, "")
	active := make([]ThreadSummary, 0, len(threads))
	for _, th := range threads {
		if th.Settled {
			continue
		}
		active = append(active, th)
	}
	slugs := buildWorkspacePeerSlugs(active)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	activeSet := make(map[string]bool, len(active))
	sentTokens := make(map[string]string, len(active))
	peers := make([]relay.WorkspacePeer, 0, len(active))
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
			ID:         wsPeerID(th.ID),
			ThreadID:   th.ID,
			Name:       slugs[th.ID],
			Title:      th.Title,
			Agent:      string(th.Agent),
			Dir:        shortWorkspaceDir(th.Worktree, b.server.homeDir),
			Branch:     th.Branch,
			State:      normalizePeerState(th.Status),
			ActivePIDs: pids,
			Token:      tok,
		})
	}
	// Prune tokens, PIDs, and sync state for settled or deleted threads so nothing accumulates.
	for tid := range b.tokens {
		if !activeSet[tid] {
			delete(b.tokens, tid)
		}
	}
	for tid := range b.activePIDs {
		if !activeSet[tid] {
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
		Peers:          peers,
		DaemonPIDs:     daemons,
	}
	if b.postToGuestd(ctx, "/relay/workspace/sync", reqBody) {
		b.mu.Lock()
		b.hasSynced = true
		for tid, tok := range sentTokens {
			b.syncedThreads[tid] = true
			if b.tokens[tid] == tok {
				b.syncedTokens[tid] = tok
			}
		}
		b.mu.Unlock()
	}
}

// NotifyTurnLifecycle enqueues a Workspace thread turn event (prompt, completed,
// error, needs_input) onto an ordered worker so lifecycle transitions never race.
func (b *relayBridge) NotifyTurnLifecycle(threadID, kind, state, summary string) {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" || strings.TrimSpace(threadID) == "" {
		return
	}
	b.mu.Lock()
	running := b.started && !b.closed
	b.mu.Unlock()
	if !running {
		return
	}
	ev := relay.WorkspaceTurnEvent{
		ThreadID: threadID,
		Kind:     kind,
		State:    state,
		Summary:  truncateUTF8(strings.TrimSpace(summary), 256),
	}
	select {
	case b.turnEvCh <- ev:
	default:
		// Queue saturated under heavy burst: drop oldest or trigger reconcile sync.
		b.TriggerSync()
	}
}

func (b *relayBridge) turnEventLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-b.turnEvCh:
			b.mu.Lock()
			known := b.syncedThreads[ev.ThreadID]
			b.mu.Unlock()
			if !known || ev.Kind == "prompt" {
				// Ensure guestd knows about newly created threads before /turn.
				if !known {
					b.SyncNow(ctx)
				}
			}
			b.postToGuestd(ctx, "/relay/workspace/turn", ev)
		}
	}
}

func (b *relayBridge) postToGuestd(ctx context.Context, path string, payload any) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, relayBridgeSyncTimeout)
	defer cancel()
	client, cleanup := b.server.hooksUnixClient(relayBridgeSyncTimeout)
	defer cleanup()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://guestd"+path, bytes.NewReader(raw))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (b *relayBridge) handleDeliver(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSON(w, http.StatusForbidden, relay.WorkspaceDeliverResponse{
			Code:   "unauthorized",
			Reason: "caller not authorized on workspace relay bridge",
		})
		return
	}
	var req relay.WorkspaceDeliverRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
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
	writeJSON(w, http.StatusOK, relay.WorkspaceDeliverResponse{State: state})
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
	b.WriteString("[from ")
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
			b.WriteString("; reply 1-to-1 with agent_send to=")
			b.WriteString(origin.FromID)
			b.WriteString(" reply_to=")
			b.WriteString(origin.MsgID)
			b.WriteString(")")
		} else {
			b.WriteString("\n\n(reply with agent_send to=")
			b.WriteString(origin.FromID)
			b.WriteString(" reply_to=")
			b.WriteString(origin.MsgID)
			b.WriteString(")")
		}
	}
	return b.String()
}
