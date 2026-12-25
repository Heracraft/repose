package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// startingTurn is a message that is on its way to its agent. It lies on the
// tmpfs from the moment its turn begins until the agent has it, so a daemon that
// dies in between loses no message, and no message goes twice: with the agent's
// note in the journal, or with no file here, nobody sends it again.
type startingTurn struct {
	Machine  string   `json:"machine"`
	Thread   string   `json:"thread"`
	Turn     Turn     `json:"turn"`
	Prompt   string   `json:"prompt"`
	Mentions []string `json:"mentions,omitempty"`

	PendingPrior string `json:"pending_prior,omitempty"`
	SkipPrior    bool   `json:"skip_prior,omitempty"`
	Withdrawn    bool   `json:"withdrawn,omitempty"`
}

func (h *heldAgents) startingDir() string { return filepath.Join(filepath.Dir(h.dir), "starting") }

// turnStartRef tracks one message between dispatch and handoff to its agent.
// Created synchronously before go executeTurn so Leave() and SIGKILL see the
// starting/<turn>.json record immediately (before HTTP 200 returns).
type turnStartRef struct {
	save func(func(*startingTurn))
	sent func()
}

// turnStarts counts a turn whose message is on its way, and writes it down
// where agents are held. The sent func ends that, once.
func (r *ThreadRunner) turnStarts(machine, threadID, turnID, prompt string, mentions []string) *turnStartRef {
	r.starting.Add(1)
	var once sync.Once
	if r.held == nil || !r.fleet.IsLocal(machine) {
		return &turnStartRef{
			save: func(func(*startingTurn)) {},
			sent: func() { once.Do(func() { r.starting.Add(-1) }) },
		}
	}
	st := r.writeStarting(machine, threadID, turnID, prompt, mentions)
	return &turnStartRef{
		save: func(change func(*startingTurn)) { change(st); r.held.saveStarting(st) },
		sent: func() {
			once.Do(func() {
				_ = os.Remove(filepath.Join(r.held.startingDir(), turnID+".json"))
				r.starting.Add(-1)
			})
		},
	}
}

func (r *ThreadRunner) writeStarting(machine, threadID, turnID, prompt string, mentions []string) *startingTurn {
	st := &startingTurn{Machine: machine, Thread: threadID, Prompt: prompt, Mentions: mentions}
	if t := r.bareTurn(machine, threadID, turnID); t != nil {
		st.Turn = *t
	}
	if r.held != nil && st.Turn.ID != "" {
		r.held.saveStarting(st)
	}
	return st
}

func (h *heldAgents) saveStarting(st *startingTurn) {
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	path := filepath.Join(h.startingDir(), st.Turn.ID+".json")
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if os.WriteFile(path+".new", b, 0o600) == nil {
		_ = os.Rename(path+".new", path)
	}
}

// readUnsent finds the messages that the daemon before did not get to their
// agents. It runs before the agents are taken over.
func (r *ThreadRunner) readUnsent() {
	if r.held == nil {
		return
	}
	files, _ := filepath.Glob(filepath.Join(r.held.startingDir(), "*.json"))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unsent = make(map[string]*startingTurn)
	for _, f := range files {
		var st startingTurn
		b, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(b, &st) != nil || st.Turn.ID == "" {
			_ = os.Remove(f)
			continue
		}
		if r.held.noted(st.Turn.ID) {
			_ = os.Remove(f) // the agent has it: the daemon died before it took the file away
			continue
		}
		k := threadKey(st.Machine, st.Thread)
		if prev := r.unsent[k]; prev == nil || prev.Turn.CreatedAt < st.Turn.CreatedAt || prev.Turn.Index < st.Turn.Index {
			r.unsent[k] = &st
		}
		r.recordRecoveredDeliveryLocked(st.Machine, st.Thread, st.Turn.PeerOrigin, st.Prompt)
	}
}

// sendUnsent sends them. It runs when guestd can hear of a turn.
func (r *ThreadRunner) sendUnsent(ctx context.Context) (n int) {
	r.mu.Lock()
	unsent := r.unsent
	r.unsent = nil
	r.mu.Unlock()
	g := r.held.guard
	for k, st := range unsent {
		name, sent := "message "+st.Turn.ID, false
		refused := g.aside(name, errMessageAside)
		send := func() {
			if td, err := r.ensureManagedThread(ctx, st.Machine, st.Thread); err == nil {
				sent = r.reopenUnsent(k, td, st, refused)
			}
		}
		if g.careful && refused == "" {
			g.alone(name, send)
		} else {
			send()
		}
		if sent {
			n++
			continue
		}
		_ = os.Remove(filepath.Join(r.held.startingDir(), st.Turn.ID+".json"))
	}
	return n
}

// reopenUnsent begins the turn of a message again. With refused the turn ends
// there, on those words: daemons crashed on the message.
func (r *ThreadRunner) reopenUnsent(k string, td *ThreadDetail, st *startingTurn, refused string) bool {
	if streaming, ok := r.store.streamingTurns(st.Thread); !ok || (!streaming[st.Turn.ID] && turnIndexByID(td, st.Turn.ID) >= 0) {
		return false // deleted, or stopped by the person
	}
	r.mu.Lock()
	if r.active[k] != nil || r.closed {
		r.mu.Unlock()
		return false
	}
	i := turnIndexByID(td, st.Turn.ID)
	switch {
	case i < 0:
		td.Turns = append(td.Turns, st.Turn)
		td.TurnCount = len(td.Turns)
		i = len(td.Turns) - 1
	case i != len(td.Turns)-1 || len(td.Turns[i].Steps) > 0 || strings.TrimSpace(td.Turns[i].AssistantMD) != "":
		r.mu.Unlock()
		return false // it has an answer, or the thread went on
	}
	td.Turns[i].Streaming, td.Turns[i].SystemNote = true, st.Turn.SystemNote
	td.Status, td.Bucket, td.StatusLine = "working", BucketActive, "Starting turn"
	if st.PendingPrior != "" {
		r.pendingPriorContext[k] = st.PendingPrior
	}
	if st.SkipPrior {
		r.skipPriorContext[k] = true
	}
	if st.Withdrawn {
		r.withdrawnMessage[k] = threadAgent(td)
	}
	cut := r.cutAtExit[:0]
	for _, id := range r.cutAtExit {
		if id != st.Thread {
			cut = append(cut, id)
		}
	}
	r.cutAtExit = cut
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.active[k] = &activeRun{cancel: cancel, turnID: st.Turn.ID, agent: threadAgent(td), done: done}
	r.markPersistDirtyLocked(st.Machine, st.Thread)
	if refused != "" {
		r.mu.Unlock()
		cancel()
		go func() {
			r.finishTurnError(st.Machine, st.Thread, st.Turn.ID, 0, 0, 0, refused)
			close(done)
		}()
		return false
	}
	r.mu.Unlock()
	startRef := r.turnStarts(st.Machine, st.Thread, st.Turn.ID, st.Prompt, st.Mentions)
	go r.executeTurn(ctx, st.Machine, st.Thread, st.Turn.ID, st.Prompt, st.Mentions, st.Turn.Attachments, done, nil, startRef)
	return true
}
