package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

const pendingNoticeMaxAge = 15 * time.Minute

// pendingTurnNotice is a terminal turn event (completed or error) written to
// tmpfs before Streaming=false is flushed to disk, and removed only after
// guestd accepts POST /relay/workspace/turn (or the thread is gone).
type pendingTurnNotice struct {
	ID        string                   `json:"id"`
	Machine   string                   `json:"machine"`
	Event     relay.WorkspaceTurnEvent `json:"event"`
	CreatedAt time.Time                `json:"created_at"`
}

func (h *heldAgents) noticesDir() string { return filepath.Join(filepath.Dir(h.dir), "notices") }

func (h *heldAgents) saveNotice(n *pendingTurnNotice) {
	if h == nil || n == nil || n.ID == "" {
		return
	}
	b, err := json.Marshal(n)
	if err != nil {
		return
	}
	path := filepath.Join(h.noticesDir(), n.ID+".json")
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if os.WriteFile(path+".new", b, 0o600) == nil {
		_ = os.Rename(path+".new", path)
	}
}

func (h *heldAgents) removeNotice(id string) {
	if h == nil || id == "" {
		return
	}
	_ = os.Remove(filepath.Join(h.noticesDir(), id+".json"))
}

func (h *heldAgents) listNotices() []*pendingTurnNotice {
	if h == nil {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(h.noticesDir(), "*.json"))
	if len(files) == 0 {
		return nil
	}
	now := time.Now()
	out := make([]*pendingTurnNotice, 0, len(files))
	for _, f := range files {
		b, err := os.ReadFile(f)
		var n pendingTurnNotice
		if err != nil || json.Unmarshal(b, &n) != nil || n.ID == "" || strings.TrimSpace(n.Event.ThreadID) == "" {
			_ = os.Remove(f)
			continue
		}
		if !n.CreatedAt.IsZero() && now.Sub(n.CreatedAt) > pendingNoticeMaxAge {
			_ = os.Remove(f)
			continue
		}
		out = append(out, &n)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// savePendingTurnNotice writes a terminal turn notice to tmpfs before
// saveBeforeTelling flushes Streaming=false to disk, so neither SIGTERM nor
// SIGKILL can strand a completed turn without notifying guestd's relay.
func (r *ThreadRunner) savePendingTurnNotice(machine, threadID, turnID, kind, state, summary string) {
	if r == nil || r.held == nil || !r.fleet.IsLocal(machine) || strings.TrimSpace(turnID) == "" || strings.TrimSpace(threadID) == "" {
		return
	}
	b := r.getRelayBridge()
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" {
		return
	}
	r.held.saveNotice(&pendingTurnNotice{
		ID:      turnID,
		Machine: machine,
		Event: relay.WorkspaceTurnEvent{
			ThreadID: threadID,
			Kind:     kind,
			State:    state,
			Summary:  truncateUTF8(strings.TrimSpace(summary), 256),
		},
		CreatedAt: time.Now().UTC(),
	})
}

// collectPendingNotices returns persisted turn notices whose turn is no longer
// actively replaying on this daemon. If a newer turn is already active on the
// same thread, the event's reported State is upgraded to "working" so retrying
// the older notice never clobbers the thread's live working state in guestd.
func (r *ThreadRunner) collectPendingNotices() []turnEvItem {
	if r == nil || r.held == nil {
		return nil
	}
	notices := r.held.listNotices()
	if len(notices) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]turnEvItem, 0, len(notices))
	for _, n := range notices {
		k := threadKey(n.Machine, n.Event.ThreadID)
		if r.deleted[k] {
			r.held.removeNotice(n.ID)
			continue
		}
		act := r.active[k]
		if act != nil && act.ownsTurn(n.ID) {
			// Still being replayed/settled by ResumeHeld; finishTurn will send it.
			continue
		}
		ev := n.Event
		if act != nil {
			ev.State = "working"
		}
		out = append(out, turnEvItem{noticeID: n.ID, ev: ev})
	}
	return out
}

// flushPendingNotices hands any turn-ended notices left on tmpfs by an earlier
// daemon to the relay bridge so guestd notifies waiting parents even when the
// previous daemon died between flushing Streaming=false and POSTing /turn.
func (r *ThreadRunner) flushPendingNotices() {
	if r == nil || r.held == nil {
		return
	}
	b := r.getRelayBridge()
	if b == nil {
		return
	}
	for _, item := range r.collectPendingNotices() {
		b.enqueueTurnEvent(item)
	}
}

// peerDeliveryKey builds a stable deduplication key for a guestd
// /internal/relay/deliver request so a crash after FlushPersistence() but
// before writing HTTP 200 cannot start the same wake or peer message twice.
func peerDeliveryKey(machine, threadID string, origin *PeerOrigin, text string) string {
	if origin == nil {
		return ""
	}
	if id := strings.TrimSpace(origin.MsgID); id != "" {
		return machine + "\x00" + threadID + "\x00msg:" + id
	}
	if origin.IsWake {
		sum := sha256.Sum256([]byte(strings.Join([]string{
			machine,
			threadID,
			strings.TrimSpace(origin.FromID),
			strings.TrimSpace(origin.FromThreadID),
			strings.TrimSpace(origin.WakeKind),
			strings.TrimSpace(origin.ReplyTo),
			strings.TrimSpace(text),
		}, "\x00")))
		return machine + "\x00" + threadID + "\x00wake:" + hex.EncodeToString(sum[:12])
	}
	return ""
}

func (r *ThreadRunner) recordRecoveredDeliveryLocked(machine, threadID string, origin *PeerOrigin, text string) {
	dk := peerDeliveryKey(machine, threadID, origin, text)
	if dk == "" {
		return
	}
	if r.recoveredDeliveries == nil {
		r.recoveredDeliveries = make(map[string]bool)
	}
	r.recoveredDeliveries[dk] = true
}
