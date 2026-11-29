package sample

import "time"

// DeliveredWithin is how long a delivery to an agent's inbox marks that
// agent's next prompt as delivered rather than typed (DECISIONS I-1774).
// The agent reads an inbox message at its next tool round, or starts a
// turn at once when idle; two minutes covers a turn's round.
const DeliveredWithin = 2 * time.Minute

// MarkDelivered records that repose put a message into the inbox of the
// registry's agent process proc ("pid:starttime"): a `repose say`, or a
// relay. The prompt it starts is not the owner typing, so the next prompt
// hook from that process within DeliveredWithin does not count as
// presence (I-1272, I-1774). One mark per delivery; a later one replaces
// an unconsumed one.
func (w *Watcher) MarkDelivered(proc string, at time.Time) {
	if _, _, ok := splitProcKey(proc); !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.delivered == nil {
		w.delivered = map[string]time.Time{}
	}
	for k, t := range w.delivered {
		if at.Sub(t) > DeliveredWithin {
			delete(w.delivered, k)
		}
	}
	w.delivered[proc] = at
}

// takeDeliveredLocked consumes proc's mark: true when a delivery to it
// was marked within DeliveredWithin before at. Called with mu held.
func (w *Watcher) takeDeliveredLocked(proc string, at time.Time) bool {
	t, ok := w.delivered[proc]
	if !ok {
		return false
	}
	delete(w.delivered, proc)
	return at.Sub(t) <= DeliveredWithin
}
