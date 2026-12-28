package relay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// savedFile is what one guestd leaves to the next on the tmpfs, for root alone:
// messages that wait for an agent to be free, and what an agent has not read.
// It is read once and then removed, so an older copy never comes back.
type savedFile struct {
	Version    int                    `json:"version"`
	At         time.Time              `json:"at"`
	Outbox     map[string][]savedSend `json:"outbox,omitempty"`
	Mail       map[string][]savedMail `json:"mail,omitempty"`
	Subs       map[string][]savedSub  `json:"subs,omitempty"`
	Hops       map[string]int         `json:"hops,omitempty"` // retained for 1-release upgrade compatibility, ignored on load (I-2758)
	SpawnDepth map[string]int         `json:"spawn_depth,omitempty"`
}

type savedSend struct {
	From, To                                                         string
	FromID, FromName, FromShort, FromAgent, FromThreadID, FromBranch string
	ToID, ToName, MsgID, ReplyTo, BroadcastID                        string
	IsBroadcast, ToAll                                               bool
	Recipients                                                       []string
	Text                                                             string
	Hop                                                              int // retained for 1-release upgrade compatibility, ignored on load (I-2758)
	IDKey                                                            string
	At                                                               time.Time
}

type savedMail struct {
	Event         Event
	At            time.Time
	Hop           int // retained for 1-release upgrade compatibility, ignored on load (I-2758)
	FromBroadcast bool
	FromAgent     string
	FromThreadID  string
	FromBranch    string
	FromShort     string
}

type savedSub struct{ Key, MsgID string }

func (r *Relay) saveFile() string {
	if r.cfg.IDsFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(r.cfg.IDsFile), "relay-waiting.json")
}

// Save leaves what waits to the next guestd. It is called when this one ends.
func (r *Relay) Save() {
	path := r.saveFile()
	if path == "" {
		return
	}
	r.mu.Lock()
	doc := savedFile{Version: 1, At: r.now(), SpawnDepth: r.spawnDepth, Outbox: map[string][]savedSend{}, Mail: map[string][]savedMail{}, Subs: map[string][]savedSub{}}
	for k, qs := range r.outbox {
		for _, q := range qs {
			doc.Outbox[k] = append(doc.Outbox[k], savedSend{From: q.from, To: q.to, FromID: q.fromID, FromName: q.fromName, FromShort: q.fromShort,
				FromAgent: q.fromAgent, FromThreadID: q.fromThreadID, FromBranch: q.fromBranch, ToID: q.toID, ToName: q.toName, MsgID: q.msgID,
				ReplyTo: q.replyTo, BroadcastID: q.broadcastID, IsBroadcast: q.isBroadcast, ToAll: q.toAll, Recipients: q.recipients,
				Text: q.text, IDKey: q.idKey, At: q.at})
		}
	}
	for k, es := range r.mail {
		for _, e := range es {
			// A wake that was on its way brings the event again: better twice than
			// never, and an agent that has read it says so.
			doc.Mail[k] = append(doc.Mail[k], savedMail{Event: *e, At: e.at, FromBroadcast: e.fromBroadcast,
				FromAgent: e.fromAgent, FromThreadID: e.fromThreadID, FromBranch: e.fromBranch, FromShort: e.fromShort})
		}
	}
	for k, ss := range r.subs {
		for _, s := range ss {
			doc.Subs[k] = append(doc.Subs[k], savedSub{s.key, s.msgID})
		}
	}
	b, err := json.Marshal(doc)
	r.mu.Unlock()
	if err != nil {
		return
	}
	if err = os.WriteFile(path+".new", b, 0o600); err == nil {
		err = os.Rename(path+".new", path)
	}
	if err != nil {
		r.log.Warn("could not keep the messages that wait", "event", "relay")
	}
}

// loadSaved takes what the guestd before this one left.
func (r *Relay) loadSaved() {
	path := r.saveFile()
	if path == "" {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_ = os.Remove(path)
	var doc savedFile
	if json.Unmarshal(b, &doc) != nil || doc.Version != 1 || r.now().Sub(doc.At) > EventTTL {
		return
	}
	for k, n := range doc.SpawnDepth {
		r.spawnDepth[k] = n
	}
	for k, qs := range doc.Outbox {
		for _, q := range qs {
			r.outbox[k] = append(r.outbox[k], &queuedSend{from: q.From, to: q.To, fromID: q.FromID, fromName: q.FromName, fromShort: q.FromShort,
				fromAgent: q.FromAgent, fromThreadID: q.FromThreadID, fromBranch: q.FromBranch, toID: q.ToID, toName: q.ToName, msgID: q.MsgID,
				replyTo: q.ReplyTo, broadcastID: q.BroadcastID, isBroadcast: q.IsBroadcast, toAll: q.ToAll, recipients: q.Recipients,
				text: q.Text, idKey: q.IDKey, at: q.At})
		}
	}
	for k, es := range doc.Mail {
		for _, m := range es {
			e := m.Event
			e.at, e.fromBroadcast, e.fromAgent, e.fromThreadID, e.fromBranch, e.fromShort = m.At, m.FromBroadcast, m.FromAgent, m.FromThreadID, m.FromBranch, m.FromShort
			r.mail[k] = append(r.mail[k], &e)
		}
	}
	for k, ss := range doc.Subs {
		for _, s := range ss {
			r.subs[k] = append(r.subs[k], sub{key: s.Key, msgID: s.MsgID})
		}
	}
}
