package browserproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

// cdpTargetInfo carries the CDP TargetInfo fields the isolator inspects.
type cdpTargetInfo struct {
	TargetID         string `json:"targetId"`
	Type             string `json:"type"`
	URL              string `json:"url"`
	OpenerID         string `json:"openerId"`
	OpenerFrameID    string `json:"openerFrameId"`
	BrowserContextID string `json:"browserContextId"`
}

func isPageTarget(typ string) bool {
	return typ == "page"
}

func isTopLevelTarget(typ string) bool {
	return typ == "page" || typ == "tab"
}

func isBlankURL(raw string) bool {
	s := strings.TrimSpace(strings.ToLower(raw))
	return s == "" || s == "about:blank"
}

// Hub coordinates tab ownership across all active browser-level CDP sessions.
type Hub struct {
	upstream   string
	httpClient *http.Client

	// createMu serializes Target.createTarget calls across sessions so Chrome's
	// asynchronous Target.targetCreated / Target.attachedToTarget events can
	// never race ahead of the Target.createTarget RPC reply and be claimed by
	// another session.
	createMu sync.Mutex

	mu             sync.Mutex
	nextClientID   uint64
	clients        map[uint64]*cdpSession
	owners         map[string]uint64        // page targetId -> owner clientID
	meta           map[string]cdpTargetInfo // targetId -> latest known TargetInfo
	unownedOrder   []string                 // FIFO order of unowned navigated page targetIds
	creatingClient uint64                   // clientID currently holding createMu, or 0
}

func newHub(upstream string) *Hub {
	return &Hub{
		upstream: upstream,
		httpClient: &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				DialContext:       (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
				DisableKeepAlives: true,
			},
		},
		clients: map[uint64]*cdpSession{},
		owners:  map[string]uint64{},
		meta:    map[string]cdpTargetInfo{},
	}
}

func (h *Hub) clientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// register assigns a fresh clientID and ensures the session starts with at
// least one owned page target before client traffic begins.
func (h *Hub) register(clientConn, upstreamConn net.Conn, upstreamBR *bufio.Reader) (*cdpSession, error) {
	sess := &cdpSession{
		hub:           h,
		clientConn:    clientConn,
		upstreamConn:  upstreamConn,
		toClient:      &lockedWriter{w: clientConn},
		toChrome:      &lockedWriter{w: upstreamConn},
		pending:       map[string]string{},
		pendingIDs:    map[string]int{},
		injected:      map[string]bool{},
		ownedSessions:  map[string]bool{},
		hiddenSessions: map[string]bool{},
		knownTargets:   map[string]bool{},
		autoCreated:    map[string]bool{},
		// High 31-bit base: never collides with normal client IDs (1, 2, ...)
		// and fits Chromium's int32 CDP id parser.
		nextID:        1 << 30,
		done:          make(chan struct{}),
	}

	h.mu.Lock()
	h.nextClientID++
	sess.id = h.nextClientID
	h.clients[sess.id] = sess
	h.mu.Unlock()

	if err := h.bootstrapSession(sess, upstreamBR); err != nil {
		h.mu.Lock()
		delete(h.clients, sess.id)
		h.mu.Unlock()
		return nil, err
	}
	return sess, nil
}

// bootstrapSession queries Chrome's current targets on sess's own upstream WS
// and assigns sess its initial owned tab(s), creating a new about:blank tab if
// all existing tabs belong to other active sessions.
func (h *Hub) bootstrapSession(sess *cdpSession, upstreamBR *bufio.Reader) error {
	// Serialize bootstrap with Target.createTarget so two agents connecting at
	// the exact same instant cannot both adopt the same unowned tab or confuse
	// each other's newly created tab.
	h.createMu.Lock()
	defer h.createMu.Unlock()

	targets, err := sess.syncGetTargets(upstreamBR)
	if err != nil {
		return err
	}

	h.mu.Lock()
	liveTop := map[string]cdpTargetInfo{}
	livePages := map[string]cdpTargetInfo{}
	beforeTabs := map[string]bool{}
	for _, ti := range targets {
		h.mergeMetaLocked(ti)
		if isTopLevelTarget(ti.Type) {
			liveTop[ti.TargetID] = ti
		}
		if isPageTarget(ti.Type) {
			livePages[ti.TargetID] = ti
		}
		if ti.Type == "tab" {
			beforeTabs[ti.TargetID] = true
		}
	}
	// Prune dead targets from ownership state.
	for tid := range h.owners {
		if _, ok := liveTop[tid]; !ok {
			delete(h.owners, tid)
		}
	}
	h.pruneUnownedLocked(livePages)

	var unownedTop []cdpTargetInfo
	hasUnownedPage := false
	for _, ti := range targets {
		if isTopLevelTarget(ti.Type) && h.owners[ti.TargetID] == 0 {
			unownedTop = append(unownedTop, ti)
			if isPageTarget(ti.Type) {
				hasUnownedPage = true
			}
		}
	}

	soleClient := len(h.clients) == 1
	assigned := false
	if soleClient && hasUnownedPage {
		// Single connected agent: adopt existing unowned page and tab targets
		// (initial about:blank, restored tabs, or a tab the human opened).
		for _, ti := range unownedTop {
			h.owners[ti.TargetID] = sess.id
			h.removeUnownedLocked(ti.TargetID)
		}
		assigned = true
	}

	if !assigned {
		h.creatingClient = sess.id
	}
	h.mu.Unlock()

	if assigned {
		return nil
	}

	// Create a dedicated blank tab in its own Chromium window while createMu is
	// held so this session's active tab stays visibilityState="visible" even
	// while another session's window is in front (otherwise headed Chromium
	// pauses requestAnimationFrame in background tabs and hangs Playwright's
	// click stability check).
	newID, err := sess.syncCreateTarget(upstreamBR, "about:blank", true)
	var afterTargets []cdpTargetInfo
	if err == nil && newID != "" {
		afterTargets, _ = sess.syncGetTargets(upstreamBR)
	}
	h.mu.Lock()
	h.creatingClient = 0
	if err == nil && newID != "" {
		h.owners[newID] = sess.id
		h.mergeMetaLocked(cdpTargetInfo{TargetID: newID, Type: "page", URL: "about:blank"})
		// Also claim the newly created Chromium "tab" wrapper target so
		// Puppeteer/chrome-devtools-mcp sees this tab and never attaches to
		// another client's "tab" wrapper.
		for _, ti := range afterTargets {
			if ti.Type == "tab" && !beforeTabs[ti.TargetID] && h.owners[ti.TargetID] == 0 {
				h.owners[ti.TargetID] = sess.id
				h.mergeMetaLocked(ti)
			}
		}
		sess.mu.Lock()
		sess.autoCreated[newID] = true
		sess.mu.Unlock()
	}
	h.mu.Unlock()
	return err
}

func (h *Hub) unregister(sess *cdpSession) {
	sess.closeDone()
	// Ensure we never leak createMu if the client disconnected mid-create.
	sess.releaseCreateLock()

	var maybeBlankClose []string
	var overflowClose []string
	h.mu.Lock()
	delete(h.clients, sess.id)

	// Count live page targets currently tracked so we never close Chrome's last
	// remaining tab (closing the last tab exits Chromium).
	livePageCount := 0
	for _, ti := range h.meta {
		if isPageTarget(ti.Type) {
			livePageCount++
		}
	}

	var released []string
	for tid, owner := range h.owners {
		if owner == sess.id {
			delete(h.owners, tid)
			released = append(released, tid)
		}
	}

	sess.mu.Lock()
	for _, tid := range released {
		ti := h.meta[tid]
		if !isPageTarget(ti.Type) {
			continue
		}
		if sess.autoCreated[tid] && isBlankURL(ti.URL) && livePageCount > 1 {
			maybeBlankClose = append(maybeBlankClose, tid)
		}
		h.appendUnownedLocked(tid)
	}
	sess.mu.Unlock()

	// Cap unowned navigated tabs so long-running VMs with many short-lived
	// subagents never accumulate unbounded tabs.
	for len(h.unownedOrder) > maxUnownedTabs && livePageCount > 1 {
		oldest := h.unownedOrder[0]
		h.unownedOrder = h.unownedOrder[1:]
		if h.owners[oldest] != 0 {
			continue
		}
		overflowClose = append(overflowClose, oldest)
		delete(h.meta, oldest)
		livePageCount--
	}
	h.mu.Unlock()

	if len(maybeBlankClose) > 0 || len(overflowClose) > 0 {
		go h.cleanupTargets(maybeBlankClose, overflowClose)
	}
}

func (h *Hub) cleanupTargets(maybeBlank, overflow []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Verify auto-created tabs are still blank via Chromium's live /json/list
	// before closing them (a client using Target.setAutoAttach without
	// Target.setDiscoverTargets may have navigated without emitting
	// Target.targetInfoChanged).
	toClose := append([]string(nil), overflow...)
	if len(maybeBlank) > 0 {
		liveURLs, pageCount := h.fetchLivePageURLs(ctx)
		for _, id := range maybeBlank {
			if pageCount <= 1 {
				break
			}
			u, exists := liveURLs[id]
			if !exists || !isBlankURL(u) {
				continue
			}
			h.mu.Lock()
			stillUnowned := h.owners[id] == 0
			if stillUnowned {
				h.removeUnownedLocked(id)
				delete(h.meta, id)
			}
			h.mu.Unlock()
			if stillUnowned {
				toClose = append(toClose, id)
				pageCount--
			}
		}
	}

	seen := map[string]bool{}
	for _, id := range toClose {
		if seen[id] {
			continue
		}
		seen[id] = true
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+h.upstream+"/json/close/"+id, nil)
		if err != nil {
			continue
		}
		resp, err := h.httpClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
			_ = resp.Body.Close()
		}
	}
}

func (h *Hub) fetchLivePageURLs(ctx context.Context) (map[string]string, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+h.upstream+"/json/list", nil)
	if err != nil {
		return nil, 0
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, 0
	}
	defer func() { _ = resp.Body.Close() }()
	var list []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHTTPResponseBytes)).Decode(&list); err != nil {
		return nil, 0
	}
	urls := make(map[string]string, len(list))
	for _, item := range list {
		if isPageTarget(item.Type) {
			urls[item.ID] = item.URL
		}
	}
	return urls, len(urls)
}

func (h *Hub) mergeMetaLocked(ti cdpTargetInfo) {
	if ti.TargetID == "" {
		return
	}
	prev, ok := h.meta[ti.TargetID]
	if ok {
		if ti.Type == "" {
			ti.Type = prev.Type
		}
		if ti.OpenerID == "" {
			ti.OpenerID = prev.OpenerID
		}
		if ti.OpenerFrameID == "" {
			ti.OpenerFrameID = prev.OpenerFrameID
		}
		if ti.BrowserContextID == "" {
			ti.BrowserContextID = prev.BrowserContextID
		}
	}
	h.meta[ti.TargetID] = ti
}

func (h *Hub) appendUnownedLocked(tid string) {
	for _, existing := range h.unownedOrder {
		if existing == tid {
			return
		}
	}
	h.unownedOrder = append(h.unownedOrder, tid)
}

func (h *Hub) removeUnownedLocked(tid string) {
	out := h.unownedOrder[:0]
	for _, existing := range h.unownedOrder {
		if existing != tid {
			out = append(out, existing)
		}
	}
	h.unownedOrder = out
}

func (h *Hub) pruneUnownedLocked(live map[string]cdpTargetInfo) {
	out := h.unownedOrder[:0]
	for _, tid := range h.unownedOrder {
		if _, ok := live[tid]; ok && h.owners[tid] == 0 {
			out = append(out, tid)
		}
	}
	h.unownedOrder = out
}

// visibleTo records ti and reports whether clientID is allowed to see it.
func (h *Hub) visibleTo(clientID uint64, ti cdpTargetInfo) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mergeMetaLocked(ti)
	ti = h.meta[ti.TargetID]

	if isTopLevelTarget(ti.Type) {
		owner := h.owners[ti.TargetID]
		if owner == 0 {
			openerOwner := uint64(0)
			if ti.OpenerID != "" {
				openerOwner = h.owners[ti.OpenerID]
			}
			if openerOwner == 0 && ti.OpenerFrameID != "" {
				// Chromium omits openerId for implicit-noopener <a target="_blank">
				// links, but still populates openerFrameId (equal to the main
				// frame's targetId).
				openerOwner = h.owners[ti.OpenerFrameID]
			}
			switch {
			case openerOwner != 0:
				owner = openerOwner
				h.owners[ti.TargetID] = owner
				h.removeUnownedLocked(ti.TargetID)
			case h.creatingClient != 0:
				owner = h.creatingClient
				h.owners[ti.TargetID] = owner
				h.removeUnownedLocked(ti.TargetID)
			case len(h.clients) == 1:
				owner = clientID
				h.owners[ti.TargetID] = clientID
				h.removeUnownedLocked(ti.TargetID)
			}
		}
		return owner == clientID
	}

	// Non-page targets (iframes, workers, service workers): hide if their opener
	// is a page owned by a different client.
	for _, opener := range []string{ti.OpenerID, ti.OpenerFrameID} {
		if opener != "" {
			if owner := h.owners[opener]; owner != 0 && owner != clientID {
				return false
			}
		}
	}
	return true
}

// isHiddenTargetID reports whether clientID is prohibited from targeting id
// directly (Target.attachToTarget, activateTarget, closeTarget, getTargetInfo).
func (h *Hub) isHiddenTargetID(clientID uint64, id string) bool {
	if id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ti, ok := h.meta[id]
	if ok && isTopLevelTarget(ti.Type) {
		return h.owners[id] != clientID
	}
	if owner, owned := h.owners[id]; owned && owner != clientID {
		return true
	}
	return false
}

func (h *Hub) claimCreatedTarget(clientID uint64, targetID string) {
	if targetID == "" {
		return
	}
	h.mu.Lock()
	h.owners[targetID] = clientID
	h.mergeMetaLocked(cdpTargetInfo{TargetID: targetID, Type: "page"})
	h.removeUnownedLocked(targetID)
	h.mu.Unlock()
}

func (h *Hub) forgetTarget(targetID string) {
	if targetID == "" {
		return
	}
	h.mu.Lock()
	delete(h.owners, targetID)
	delete(h.meta, targetID)
	h.removeUnownedLocked(targetID)
	h.mu.Unlock()
}

// cdpSession manages one browser-level CDP WebSocket connection.
type cdpSession struct {
	id           uint64
	hub          *Hub
	clientConn   net.Conn
	upstreamConn net.Conn
	toClient     *lockedWriter
	toChrome     *lockedWriter

	doneOnce sync.Once
	done     chan struct{}

	mu             sync.Mutex
	pending        map[string]string // "<sessionId>/<id>" -> method
	pendingIDs     map[string]int    // "<id>" -> refcount for fast cdpPeek
	injected       map[string]bool   // proxy-injected command ids
	ownedSessions  map[string]bool   // attached flattened CDP sessionIds
	hiddenSessions map[string]bool   // hidden sessionIds awaiting Target.detachedFromTarget
	hiddenCount    atomic.Int32
	knownTargets   map[string]bool // targetIds exposed to this client
	autoCreated    map[string]bool // targetIds created automatically at bootstrap
	nextID        int64
	createHeld    bool
	createWait    chan struct{}
}

func (s *cdpSession) closeDone() {
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *cdpSession) acquireCreateLock() bool {
	s.hub.createMu.Lock()
	select {
	case <-s.done:
		s.hub.createMu.Unlock()
		return false
	default:
	}
	wait := make(chan struct{})
	s.mu.Lock()
	s.createHeld = true
	s.createWait = wait
	s.mu.Unlock()

	s.hub.mu.Lock()
	s.hub.creatingClient = s.id
	s.hub.mu.Unlock()
	return true
}

func (s *cdpSession) releaseCreateLock() {
	s.mu.Lock()
	if !s.createHeld {
		s.mu.Unlock()
		return
	}
	s.createHeld = false
	wait := s.createWait
	s.createWait = nil
	s.mu.Unlock()

	s.hub.mu.Lock()
	if s.hub.creatingClient == s.id {
		s.hub.creatingClient = 0
	}
	s.hub.mu.Unlock()

	if wait != nil {
		close(wait)
	}
	s.hub.createMu.Unlock()
}

// syncCall sends one CDP command directly to Chrome during bootstrap (before
// the bidirectional proxy loop starts) and waits for its response.
func (s *cdpSession) syncCall(upstreamBR *bufio.Reader, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	s.mu.Unlock()
	idStr := strconv.FormatInt(id, 10)

	reqObj := map[string]any{"id": id, "method": method}
	if params != nil {
		reqObj["params"] = params
	}
	payload, err := json.Marshal(reqObj)
	if err != nil {
		return nil, err
	}

	_ = s.upstreamConn.SetDeadline(time.Now().Add(upstreamDialTimeout))
	defer func() { _ = s.upstreamConn.SetDeadline(time.Time{}) }()

	if err := s.toChrome.write(wsframe.Encode(wsframe.OpText, payload, true)); err != nil {
		return nil, err
	}

	for {
		op, msg, _, err := wsframe.ReadMessage(upstreamBR, maxCDPMessageBytes, func(f wsframe.Frame) error {
			if f.Op == wsframe.OpPing {
				return s.toChrome.write(wsframe.Encode(wsframe.OpPong, f.Payload, true))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if op != wsframe.OpText {
			continue
		}
		var resp struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &resp) != nil {
			continue
		}
		if strings.TrimSpace(string(resp.ID)) != idStr {
			continue
		}
		if resp.Error != nil {
			return nil, errors.New(resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (s *cdpSession) syncGetTargets(upstreamBR *bufio.Reader) ([]cdpTargetInfo, error) {
	// Include Chromium "tab" wrapper targets alongside "page" targets so
	// bootstrap claims both halves of each tab for Puppeteer/chrome-devtools-mcp.
	params := map[string]any{
		"filter": []map[string]any{
			{"type": "tab", "exclude": false},
			{"type": "page", "exclude": false},
		},
	}
	res, err := s.syncCall(upstreamBR, "Target.getTargets", params)
	if err != nil {
		return nil, err
	}
	var out struct {
		TargetInfos []cdpTargetInfo `json:"targetInfos"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return out.TargetInfos, nil
}

func (s *cdpSession) syncCreateTarget(upstreamBR *bufio.Reader, targetURL string, newWindow bool) (string, error) {
	params := map[string]any{"url": targetURL}
	if newWindow {
		params["newWindow"] = true
	}
	res, err := s.syncCall(upstreamBR, "Target.createTarget", params)
	if err != nil {
		return "", err
	}
	var out struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	return out.TargetID, nil
}

type cdpClientMsg struct {
	ID        json.RawMessage `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
}

func (s *cdpSession) proxy(clientBR, upstreamBR *bufio.Reader) {
	wgDone := make(chan struct{}, 2)

	go func() {
		defer func() { wgDone <- struct{}{} }()
		for {
			op, payload, _, err := wsframe.ReadMessage(clientBR, maxCDPMessageBytes, func(f wsframe.Frame) error {
				return s.toChrome.write(wsframe.Encode(f.Op, f.Payload, true))
			})
			if err != nil {
				return
			}
			if op != wsframe.OpText {
				return
			}
			out, reply, waitCh := s.fromClient(payload)
			if reply != nil {
				if s.toClient.writeUnmasked(wsframe.OpText, reply) != nil {
					return
				}
				continue
			}
			if s.toChrome.write(wsframe.Encode(wsframe.OpText, out, true)) != nil {
				s.releaseCreateLock()
				return
			}
			if waitCh != nil {
				// Wait for the serialized Target.createTarget reply before
				// processing another client command, bounded so a stalled
				// Chrome cannot wedge the proxy.
				select {
				case <-waitCh:
				case <-s.done:
					s.releaseCreateLock()
					return
				case <-time.After(10 * time.Second):
					s.releaseCreateLock()
				}
			}
		}
	}()

	go func() {
		defer func() { wgDone <- struct{}{} }()
		for {
			op, payload, raw, err := wsframe.ReadMessage(upstreamBR, maxCDPMessageBytes, func(f wsframe.Frame) error {
				if len(f.Raw) > 0 {
					return s.toClient.write(f.Raw)
				}
				return s.toClient.writeUnmasked(f.Op, f.Payload)
			})
			if err != nil {
				return
			}
			if op != wsframe.OpText {
				return
			}
			out, keep := s.fromChrome(payload)
			switch {
			case !keep:
				continue
			case out == nil && len(raw) > 0:
				err = s.toClient.write(raw)
			case out == nil:
				err = s.toClient.writeUnmasked(wsframe.OpText, payload)
			default:
				err = s.toClient.writeUnmasked(wsframe.OpText, out)
			}
			if err != nil {
				return
			}
		}
	}()

	<-wgDone
	s.closeDone()
	_ = s.clientConn.Close()
	_ = s.upstreamConn.Close()
	<-wgDone
}

func (s *cdpSession) fromClient(payload []byte) (out, reply []byte, waitCh <-chan struct{}) {
	// Fast check: only Target.* methods and Browser.close need inspection.
	if _, method, ok := cdpPeek(payload); ok && method != "" {
		if !strings.HasPrefix(method, "Target.") && method != "Browser.close" {
			return payload, nil, nil
		}
	}

	var msg cdpClientMsg
	if err := json.Unmarshal(bytes.TrimSpace(payload), &msg); err != nil {
		return payload, nil, nil
	}
	id := strings.TrimSpace(string(msg.ID))
	sid := msg.SessionID
	method := msg.Method

	if method == "Browser.close" {
		if s.hub.clientCount() > 1 {
			return nil, cdpResultOK(id, sid), nil
		}
		return payload, nil, nil
	}

	if !strings.HasPrefix(method, "Target.") {
		return payload, nil, nil
	}

	switch method {
	case "Target.attachToTarget", "Target.activateTarget", "Target.closeTarget", "Target.getTargetInfo", "Target.sendMessageToTarget":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if len(msg.Params) > 0 && json.Unmarshal(msg.Params, &p) == nil && p.TargetID != "" {
			if s.hub.isHiddenTargetID(s.id, p.TargetID) {
				return nil, cdpError(id, sid, -32602, "No target with given id found"), nil
			}
		}
	case "Target.createTarget":
		if id == "" {
			return nil, cdpError(id, sid, -32600, "Target.createTarget requires id"), nil
		}
		if !s.acquireCreateLock() {
			return nil, cdpError(id, sid, -32000, "session closed"), nil
		}
		s.mu.Lock()
		wait := s.createWait
		s.pending[sid+"/"+id] = method
		s.pendingIDs[id]++
		s.mu.Unlock()
		return payload, nil, wait
	}

	switch method {
	case "Target.getTargets", "Target.getTargetInfo", "Target.attachToTarget":
		if id != "" {
			s.mu.Lock()
			s.pending[sid+"/"+id] = method
			s.pendingIDs[id]++
			s.mu.Unlock()
		}
	}
	return payload, nil, nil
}

func (s *cdpSession) fromChrome(payload []byte) (out []byte, keep bool) {
	if s.hiddenCount.Load() == 0 {
		if id, method, ok := cdpPeek(payload); ok {
			if id != "" {
				s.mu.Lock()
				interesting := s.pendingIDs[id] > 0 || s.injected[id]
				s.mu.Unlock()
				if !interesting {
					return nil, true
				}
			} else if !strings.HasPrefix(method, "Target.") {
				return nil, true
			}
		}
	}

	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		return nil, true
	}
	var sid, method string
	_ = json.Unmarshal(m["sessionId"], &sid)
	_ = json.Unmarshal(m["method"], &method)

	if sid != "" && s.hiddenCount.Load() > 0 {
		s.mu.Lock()
		hidden := s.hiddenSessions[sid]
		s.mu.Unlock()
		if hidden {
			return nil, false
		}
	}

	if rawID, ok := m["id"]; ok {
		id := strings.TrimSpace(string(rawID))
		s.mu.Lock()
		if s.injected[id] {
			delete(s.injected, id)
			s.mu.Unlock()
			return nil, false
		}
		kind, matched := s.pending[sid+"/"+id]
		if matched {
			delete(s.pending, sid+"/"+id)
			if s.pendingIDs[id]--; s.pendingIDs[id] <= 0 {
				delete(s.pendingIDs, id)
			}
		}
		s.mu.Unlock()
		if !matched {
			return nil, true
		}
		return s.filterResult(kind, m)
	}

	return s.filterEvent(method, sid, m)
}

func (s *cdpSession) filterResult(kind string, m map[string]json.RawMessage) ([]byte, bool) {
	switch kind {
	case "Target.createTarget":
		defer s.releaseCreateLock()
		if m["result"] != nil {
			var r struct {
				TargetID string `json:"targetId"`
			}
			if json.Unmarshal(m["result"], &r) == nil && r.TargetID != "" {
				s.hub.claimCreatedTarget(s.id, r.TargetID)
				s.mu.Lock()
				s.knownTargets[r.TargetID] = true
				s.mu.Unlock()
			}
		}
		return nil, true

	case "Target.attachToTarget":
		if m["result"] != nil {
			var r struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(m["result"], &r) == nil && r.SessionID != "" {
				s.mu.Lock()
				s.ownedSessions[r.SessionID] = true
				s.mu.Unlock()
			}
		}
		return nil, true

	case "Target.getTargetInfo":
		if m["result"] == nil {
			return nil, true
		}
		var r struct {
			TargetInfo cdpTargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(m["result"], &r) == nil && !s.hub.visibleTo(s.id, r.TargetInfo) {
			delete(m, "result")
			m["error"], _ = json.Marshal(map[string]any{"code": -32602, "message": "No target with given id found"})
			b, _ := json.Marshal(m)
			return b, true
		}
		return nil, true

	case "Target.getTargets":
		if m["result"] == nil {
			return nil, true
		}
		var r struct {
			TargetInfos []json.RawMessage `json:"targetInfos"`
		}
		if json.Unmarshal(m["result"], &r) != nil {
			return nil, true
		}
		kept := make([]json.RawMessage, 0, len(r.TargetInfos))
		for _, raw := range r.TargetInfos {
			var ti cdpTargetInfo
			if json.Unmarshal(raw, &ti) == nil && s.hub.visibleTo(s.id, ti) {
				s.mu.Lock()
				s.knownTargets[ti.TargetID] = true
				s.mu.Unlock()
				kept = append(kept, raw)
			}
		}
		m["result"], _ = json.Marshal(map[string]any{"targetInfos": kept})
		b, _ := json.Marshal(m)
		return b, true
	}
	return nil, true
}

func (s *cdpSession) filterEvent(method, sid string, m map[string]json.RawMessage) ([]byte, bool) {
	switch method {
	case "Target.targetCreated", "Target.targetInfoChanged":
		var p struct {
			TargetInfo cdpTargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(m["params"], &p) == nil {
			if !s.hub.visibleTo(s.id, p.TargetInfo) {
				return nil, false
			}
			s.mu.Lock()
			s.knownTargets[p.TargetInfo.TargetID] = true
			s.mu.Unlock()
		}
		return nil, true

	case "Target.targetDestroyed", "Target.targetCrashed":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(m["params"], &p) == nil && p.TargetID != "" {
			if method == "Target.targetDestroyed" {
				s.hub.forgetTarget(p.TargetID)
			}
			s.mu.Lock()
			known := s.knownTargets[p.TargetID]
			if method == "Target.targetDestroyed" {
				delete(s.knownTargets, p.TargetID)
			}
			s.mu.Unlock()
			if !known {
				return nil, false
			}
		}
		return nil, true

	case "Target.attachedToTarget":
		var p struct {
			SessionID          string        `json:"sessionId"`
			TargetInfo         cdpTargetInfo `json:"targetInfo"`
			WaitingForDebugger bool          `json:"waitingForDebugger"`
		}
		if json.Unmarshal(m["params"], &p) != nil {
			return nil, true
		}

		// A non-page child target (iframe, worker) auto-attached under a
		// session this client already owns always belongs to this client.
		// Page targets (including pages attached inside a Chromium "tab"
		// wrapper session by Puppeteer/chrome-devtools-mcp) must always pass
		// hub.visibleTo so one client never sees another client's page.
		if sid != "" && !isTopLevelTarget(p.TargetInfo.Type) {
			s.mu.Lock()
			parentOwned := s.ownedSessions[sid]
			if parentOwned {
				s.ownedSessions[p.SessionID] = true
				if p.TargetInfo.TargetID != "" {
					s.knownTargets[p.TargetInfo.TargetID] = true
				}
			}
			s.mu.Unlock()
			if parentOwned {
				return nil, true
			}
		}

		if !s.hub.visibleTo(s.id, p.TargetInfo) {
			// Resume (if paused for debugger) and detach immediately so
			// waitForDebuggerOnStart in this session never stalls another
			// client's newly opened tab or popup, and drop any in-flight events
			// for this session until Target.detachedFromTarget.
			if p.SessionID != "" {
				s.mu.Lock()
				if !s.hiddenSessions[p.SessionID] {
					s.hiddenSessions[p.SessionID] = true
					s.hiddenCount.Add(1)
				}
				s.mu.Unlock()
				if p.WaitingForDebugger {
					s.inject(p.SessionID, "Runtime.runIfWaitingForDebugger", nil)
				}
			}
			s.inject(sid, "Target.detachFromTarget", map[string]string{"sessionId": p.SessionID})
			return nil, false
		}

		s.mu.Lock()
		s.ownedSessions[p.SessionID] = true
		if p.TargetInfo.TargetID != "" {
			s.knownTargets[p.TargetInfo.TargetID] = true
		}
		s.mu.Unlock()
		return nil, true

	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(m["params"], &p) == nil && p.SessionID != "" {
			s.mu.Lock()
			if s.hiddenSessions[p.SessionID] {
				delete(s.hiddenSessions, p.SessionID)
				s.hiddenCount.Add(-1)
			}
			owned := s.ownedSessions[p.SessionID]
			delete(s.ownedSessions, p.SessionID)
			s.mu.Unlock()
			if !owned {
				return nil, false
			}
		}
		return nil, true
	}
	return nil, true
}

func (s *cdpSession) inject(sid, method string, params any) {
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	s.injected[strconv.FormatInt(id, 10)] = true
	s.mu.Unlock()

	m := map[string]any{"id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	if sid != "" {
		m["sessionId"] = sid
	}
	b, _ := json.Marshal(m)
	_ = s.toChrome.write(wsframe.Encode(wsframe.OpText, b, true))
}

func cdpResultOK(id, sid string) []byte {
	var b bytes.Buffer
	b.WriteString("{")
	if id != "" {
		fmt.Fprintf(&b, `"id":%s,`, id)
	}
	if sid != "" {
		raw, _ := json.Marshal(sid)
		fmt.Fprintf(&b, `"sessionId":%s,`, raw)
	}
	b.WriteString(`"result":{}}`)
	return b.Bytes()
}

func cdpError(id, sid string, code int, msg string) []byte {
	var b bytes.Buffer
	b.WriteString("{")
	if id != "" {
		fmt.Fprintf(&b, `"id":%s,`, id)
	}
	if sid != "" {
		raw, _ := json.Marshal(sid)
		fmt.Fprintf(&b, `"sessionId":%s,`, raw)
	}
	rawMsg, _ := json.Marshal(msg)
	fmt.Fprintf(&b, `"error":{"code":%d,"message":%s}}`, code, rawMsg)
	return b.Bytes()
}

// cdpPeek reads id or method from the front of a CDP JSON object without
// unmarshaling large screenshot or DOM snapshot payloads.
func cdpPeek(payload []byte) (id, method string, ok bool) {
	n := len(payload)
	i := 0
	for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
		i++
	}
	if i >= n || payload[i] != '{' {
		return "", "", false
	}
	i++
	for fields := 0; fields < 3; fields++ {
		for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
			i++
		}
		if i >= n || payload[i] != '"' {
			return "", "", false
		}
		keyStart := i + 1
		keyEnd := bytes.IndexByte(payload[keyStart:], '"')
		if keyEnd < 0 {
			return "", "", false
		}
		key := payload[keyStart : keyStart+keyEnd]
		i = keyStart + keyEnd + 1
		for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
			i++
		}
		if i >= n || payload[i] != ':' {
			return "", "", false
		}
		i++
		for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
			i++
		}
		if i >= n {
			return "", "", false
		}
		if bytes.Equal(key, []byte("id")) {
			numStart := i
			for i < n && payload[i] >= '0' && payload[i] <= '9' {
				i++
			}
			if i > numStart && i < n && (payload[i] == ',' || payload[i] == '}' || payload[i] == ' ' || payload[i] == '\t') {
				return string(payload[numStart:i]), "", true
			}
			return "", "", false
		}
		if bytes.Equal(key, []byte("method")) {
			if payload[i] != '"' {
				return "", "", false
			}
			valStart := i + 1
			valEnd := bytes.IndexByte(payload[valStart:], '"')
			if valEnd <= 0 || bytes.IndexByte(payload[valStart:valStart+valEnd], '\\') >= 0 {
				return "", "", false
			}
			return "", string(payload[valStart : valStart+valEnd]), true
		}
		if bytes.Equal(key, []byte("sessionId")) {
			if payload[i] != '"' {
				return "", "", false
			}
			i++
			for i < n && payload[i] != '"' {
				if payload[i] == '\\' {
					return "", "", false
				}
				i++
			}
			if i >= n {
				return "", "", false
			}
			i++
			for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
				i++
			}
			if i >= n || payload[i] != ',' {
				return "", "", false
			}
			i++
			continue
		}
		return "", "", false
	}
	return "", "", false
}
