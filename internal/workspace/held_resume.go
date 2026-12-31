package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/hold"
)

// How a daemon takes over the agents of the one before it. For each holder it
// reads the notes, puts the threads of the open turns back to where those turns
// began, and lets each agent's own reader read the journal from there.
//
// What a reader does while it reads the past must not reach the outside twice.
// The rules:
//   - Clients hear nothing of the thread until the reading is over, and then
//     get the whole turn.
//   - A request of the agent that was answered is passed over. One that was not
//     is taken up after the reading, with the thread's mode as it is now.
//   - What went out has a note (told), and does not go out again.
//   - Usage, the queue and goals are on disk with what the last daemon knew; the
//     reading changes none of them.
//   - A turn is settled after the reading. It tells anybody only when its end is
//     on disk, and a turn whose end is on disk is not read again.

// errHeldLost is what a thread says when its agent went away in a turn.
const errHeldLost = "the agent stopped before it finished, send a message to go on"

// errAgentGone is the same for one that this daemon runs, and that ended with no
// word of its own: the kernel ran out of memory, most often.
var errAgentGone = errors.New(errHeldLost)

const (
	// heldFirstLook is how long the daemon's start waits for the agents. One
	// that is slower is taken over behind it.
	heldFirstLook = 6 * time.Second
	// heldPatience is how long a holder that does not answer is asked again.
	heldPatience = 60 * time.Second
)

// heldReplay collects the text of a turn while the journal is read. Adding it
// piece by piece would copy the whole answer each time.
type heldReplay struct {
	text strings.Builder
	over chan struct{} // closed when the turn is read
}

// heldHost is a process record of a provider, taken over between two daemons.
type heldHost interface {
	heldLine(line []byte) // one line from the past, or an open request after it
	heldLive()            // read on from the process
	heldDrop(n *heldNote) // the turn is over for the person: stop it in the agent
}

// heldHooks is what a provider gives the reading for one turn.
type heldHooks struct {
	start func()             // the turn's own output follows
	line  func(line []byte)  // pi: it reads its own process
	steer func(n *heldNote)  // the run goes on in turn n.Turn
	mode  func(m AccessMode) // tell the agent the thread's mode, whatever it has
}

// heldResume is one turn on its way into this daemon.
type heldResume struct {
	note  heldNote
	io    *agentIO
	host  heldHost
	begin chan heldHooks
	read  chan struct{} // closed when the journal has been read
	gone  chan struct{} // closed when the turn's goroutine is over
}

// await is called by a provider's turn when it is ready for its past. It
// returns when that has been read.
func (h *heldResume) await(hooks heldHooks) {
	h.begin <- hooks
	<-h.read
}

// takenHeld is one holder in this daemon's hands.
type takenHeld struct {
	open   []*heldNote            // turns with no end, oldest first
	steers map[string][]*heldNote // by the turn that the run began with
	seq    map[string]uint64      // the number of a turn's note
	gap    uint64                 // the number of the newest gap
	done   map[string]bool
	told   map[string]bool
	hooks  []*heldNote
}

func readHeldNotes(items []hold.Item) *takenHeld {
	t := &takenHeld{steers: map[string][]*heldNote{}, seq: map[string]uint64{}, done: map[string]bool{}, told: map[string]bool{}}
	for _, it := range items {
		if it.Kind == hold.KindGap {
			t.gap = it.Seq
			continue
		}
		var n heldNote
		if json.Unmarshal(it.Line, &n) != nil {
			continue
		}
		switch n.K {
		case noteTurn:
			if n.Start != nil {
				t.open = append(t.open, &n)
				t.seq[n.Turn] = it.Seq
			}
		case noteSteer:
			t.steers[n.Of] = append(t.steers[n.Of], &n)
		case noteEnd:
			t.open = slices.DeleteFunc(t.open, func(o *heldNote) bool { return o.Turn == n.Turn })
		case noteDone:
			t.done[n.ID] = true
		case noteTold:
			t.told[n.ID] = true
		case noteHook:
			t.hooks = append(t.hooks, &n)
		}
	}
	return t
}

// ResumeHeld takes over the agents that an earlier daemon left. It returns when
// all that answer are read, or after heldFirstLook; the others follow behind.
func (r *ThreadRunner) ResumeHeld() (agents, turns, failed int) {
	h := r.held
	if h == nil {
		return
	}
	all, _ := os.ReadDir(h.dir)
	var ents []os.DirEntry
	for _, e := range all {
		if why := h.guard.aside(e.Name(), errHeldAside); why != "" {
			r.setAside(filepath.Join(h.dir, e.Name()), why)
			failed++
			continue
		}
		ents = append(ents, e)
	}
	if h.guard.careful {
		n, bad := r.resumeOneByOne(ents)
		close(h.ready)
		return len(all), n, failed + bad
	}
	type result struct {
		turns int
		err   error
	}
	results := make(chan result, len(ents))
	var each sync.WaitGroup
	for _, e := range ents {
		each.Go(func() {
			var once sync.Once
			// One that does not answer is not waited for: its turns show as running
			// from then on.
			slow := func() { once.Do(func() { results <- result{err: hold.ErrSilent} }) }
			n, err := r.takeHolder(filepath.Join(h.dir, e.Name()), slow)
			once.Do(func() { results <- result{n, err} })
		})
	}
	go func() { each.Wait(); close(h.ready) }()
	limit := time.NewTimer(heldFirstLook)
	defer limit.Stop()
	for range ents {
		agents++
		select {
		case res := <-results:
			turns += res.turns
			if res.err != nil {
				failed++
			}
		case <-limit.C:
			return len(all), turns, failed + len(ents) - agents + 1
		}
	}
	return len(all), turns, failed
}

// resumeOneByOne does it after a crash: each agent alone, by its name. One that
// does not answer goes on behind the others, and has no name then.
func (r *ThreadRunner) resumeOneByOne(ents []os.DirEntry) (turns, failed int) {
	for _, e := range ents {
		r.held.guard.alone(e.Name(), func() {
			type result struct {
				turns int
				err   error
			}
			got := make(chan result, 2)
			go func() {
				n, err := r.takeHolder(filepath.Join(r.held.dir, e.Name()), func() { got <- result{err: hold.ErrSilent} })
				got <- result{n, err}
			}()
			res := <-got
			turns += res.turns
			if res.err != nil {
				failed++
			}
		})
	}
	return turns, failed
}

// takeHolder takes over one holder and returns how many turns go on. It calls
// slow when the holder does not answer.
func (r *ThreadRunner) takeHolder(dir string, slow func()) (int, error) {
	stderr := &cliStderrBuffer{max: 8192}
	p, err := hold.Attach(dir, r.held.version, stderr)
	shown := false
	for end := time.Now().Add(heldPatience); errors.Is(err, hold.ErrSilent) && time.Now().Before(end); p, err = hold.Attach(dir, r.held.version, stderr) {
		if !shown { // its threads show that they work, and take no second agent
			r.waitForHolder(dir)
			shown = true
			slow()
		}
		time.Sleep(time.Second)
	}
	if errors.Is(err, hold.ErrSilent) {
		hold.Kill(dir)
		err = hold.ErrLeft
	}
	if errors.Is(err, hold.ErrLeft) {
		if p, err = hold.OpenLeft(dir, stderr); err != nil { // it ended before it had begun
			_ = os.RemoveAll(dir)
			return 0, nil
		}
	}
	if err != nil {
		return 0, err
	}
	n, err := r.readHolder(p, stderr)
	if err != nil {
		r.held.log.Warn("an agent was not taken over", "event", "held_resume_fail", "agent", p.Hello.Agent)
	}
	return n, err
}

// waitForHolder shows the turns of a holder that does not answer as running.
func (r *ThreadRunner) waitForHolder(dir string) {
	t := readHeldNotes(hold.PeekNotes(dir))
	for _, n := range t.open {
		if r.openHeldTurn(n, t.steers[n.Turn], false) {
			k := threadKey(n.Start.Machine, n.Start.Thread)
			done := make(chan struct{})
			over := sync.OnceFunc(func() { close(done) })
			var once sync.Once
			r.mu.Lock()
			// Stop, or a message that cannot wait, ends the agent with its holder.
			r.active[k] = &activeRun{turnID: n.Turn, ownedTurns: map[string]bool{n.Turn: true}, agent: n.Start.Agent, done: done, standIn: over,
				cancel: func() { once.Do(func() { go func() { hold.Kill(dir); over() }() }) }}
			r.mu.Unlock()
		}
	}
}

func (r *ThreadRunner) readHolder(p *hold.Proc, stderr *cliStderrBuffer) (int, error) {
	items, err := p.Notes()
	if err != nil {
		hold.Kill(p.Dir)
		p.Forget()
		return 0, err
	}
	r.FlushPersistence() // a stop while the holder did not answer
	t := readHeldNotes(items)
	if p.Hello.Lossy {
		// The journal was full. What it misses can hold a question that waits for
		// an answer, or a whole turn, so the agent cannot go on.
		for _, n := range t.open {
			if r.openHeldTurn(n, t.steers[n.Turn], false) {
				r.endHeldTurn(n, t.steers[n.Turn], errHeldLost)
			}
		}
		hold.Kill(p.Dir)
		_ = os.RemoveAll(p.Dir)
		return 0, errors.New("the journal was full")
	}
	io := newHeldIO(p)
	var pin struct {
		Agent AgentKind `json:"agent"`
	}
	_ = json.Unmarshal(p.Hello.Pin, &pin)
	host := r.adoptHeld(pin.Agent, io, stderr)

	hooks := map[string]heldHooks{}
	var resumed []*heldResume
	var dropped []*heldNote
	from := p.Hello.Head
	for _, n := range t.open {
		whole := t.gap < t.seq[n.Turn] && pin.Agent != "" && (host != nil || pin.Agent == AgentPi)
		if !r.openHeldTurn(n, t.steers[n.Turn], whole) {
			dropped = append(dropped, n) // over, and saved
			from = min(from, t.seq[n.Turn])
			continue
		}
		if !whole {
			r.endHeldTurn(n, t.steers[n.Turn], errHeldLost)
			dropped = append(dropped, n)
			continue
		}
		io.hold.mu.Lock()
		io.hold.turns[n.Turn] = &heldTurn{seq: t.seq[n.Turn]}
		io.hold.mu.Unlock()
		res := &heldResume{note: *n, io: io, host: host, begin: make(chan heldHooks, 1), read: make(chan struct{}), gone: make(chan struct{})}
		r.startHeldTurn(res, t)
		select {
		case hooks[n.Turn] = <-res.begin:
			resumed = append(resumed, res)
			from = min(from, t.seq[n.Turn])
		case <-res.gone: // it could not even begin, and said so
			r.endHeldReplay(n)
			dropped = append(dropped, n)
		}
	}
	for _, n := range t.hooks {
		if c, ok := host.(*codexAppServerProcess); ok {
			c.keepHookDecision(n.ID, n.OK)
		}
	}
	if host == nil && len(resumed) == 0 {
		// pi has a process for each turn, and one with no pin had not said hello.
		if p.Hello.PID > 1 {
			_ = syscall.Kill(-p.Hello.PID, syscall.SIGTERM)
		}
		go func() {
			select {
			case <-p.Done():
			case <-time.After(3 * time.Second):
				hold.Kill(p.Dir)
			}
			<-p.Done()
			p.Forget()
		}()
		return 0, p.Replay(from, func(hold.Item) {})
	}

	var asked [][]byte // requests that nobody has answered
	line := func(b []byte) {
		if host != nil {
			host.heldLine(b)
			return
		}
		for _, h := range hooks {
			if h.line != nil {
				h.line(b)
			}
		}
	}
	if c, ok := host.(*claudeStreamProc); ok {
		c.past = true
	}
	err = p.Replay(from, func(it hold.Item) {
		switch it.Kind {
		case hold.KindOut:
			switch id := askedID(it.Line); {
			case id == "":
				line(it.Line)
			case !t.done[id]:
				asked = append(asked, it.Line)
			}
		case hold.KindNote:
			var n heldNote
			_ = json.Unmarshal(it.Line, &n)
			switch n.K {
			case noteTurn:
				if h, ok := hooks[n.Turn]; ok && h.start != nil {
					h.start()
				}
			case noteSteer:
				if h, ok := hooks[n.Of]; ok {
					r.steerHeldTurn(&n, threadKeyOf(resumed, n.Of))
					if h.steer != nil {
						h.steer(&n)
					}
				}
			}
		}
	})
	if err != nil { // the holder stopped in the middle: what it holds is lost
		hold.Kill(p.Dir)
	}
	for _, res := range resumed {
		r.endHeldReplay(&res.note)
	}
	if c, ok := host.(*claudeStreamProc); ok {
		c.past = false
	}
	for _, b := range asked {
		line(b)
	}
	if host != nil {
		host.heldLive()
		for _, n := range dropped {
			host.heldDrop(n)
		}
	}
	for _, res := range resumed {
		if h := hooks[res.note.Turn]; h.mode != nil {
			go r.tellHeldMode(res.note.Start, h.mode)
		}
		close(res.read)
		go r.steerAgain(res.note.Start.Machine, res.note.Start.Thread)
	}
	for _, n := range dropped {
		_ = io.keep(heldNote{K: noteEnd, Turn: n.Turn})
	}
	if len(resumed) == 0 {
		_ = p.Trim(1 << 62)
	}
	return len(resumed), err
}

// steerAgainPrefix marks a queued message that was meant for the running turn.
const steerAgainPrefix = "q-steer-"

// steerAgain sends a message into the run that the daemon before did not get to
// the agent.
func (r *ThreadRunner) steerAgain(machine, threadID string) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	td := r.managed[k]
	if td == nil || len(td.Queue) == 0 || !strings.HasPrefix(td.Queue[0].ID, steerAgainPrefix) || r.active[k] == nil {
		r.mu.Unlock()
		return // nothing, or the turn has ended and the message runs as the next
	}
	msg := td.Queue[0]
	td.Queue = td.Queue[1:]
	r.mu.Unlock()
	if _, err := r.SendMessage(context.Background(), machine, threadID, SendMessageRequest{Text: msg.Text, Mode: "steer", Attachments: msg.Attachments, PeerOrigin: msg.PeerOrigin}); err != nil {
		r.mu.Lock()
		td.Queue = append([]QueuedMessage{msg}, td.Queue...)
		r.mu.Unlock()
	}
	r.FlushPersistence()
}

// tellHeldMode gives the agent the thread's mode. The daemon before may have
// died between the person's switch and the agent, and nobody knows. A switch in
// the same moment wins: the mode is told until it is still the thread's.
func (r *ThreadRunner) tellHeldMode(st *turnStart, tell func(AccessMode)) {
	for range 5 {
		mode := r.currentAccessMode(st.Machine, st.Thread, st.Access)
		tell(mode)
		if r.currentAccessMode(st.Machine, st.Thread, st.Access) == mode {
			return
		}
	}
}

func threadKeyOf(all []*heldResume, turn string) string {
	for _, res := range all {
		if res.note.Turn == turn {
			return threadKey(res.note.Start.Machine, res.note.Start.Thread)
		}
	}
	return ""
}

// adoptHeld gives the process to its provider. pi has none between turns, and
// neither has an agent of a kind this daemon does not know.
func (r *ThreadRunner) adoptHeld(agent AgentKind, io *agentIO, stderr *cliStderrBuffer) heldHost {
	switch agent {
	case AgentClaude:
		return r.claudeStream.adoptHeld(io, stderr)
	case AgentCodex:
		return r.codexApp.adoptHeld(io, stderr)
	case AgentAgy:
		return r.agyACP.adoptHeld(io, stderr)
	case AgentGemini:
		return r.geminiACP.adoptHeld(io, stderr)
	case AgentOpenCode:
		return r.opencodeACP.adoptHeld(io, stderr)
	}
	return nil
}

// openHeldTurn puts a thread back to where a turn began. It reports false when
// the turn's end is on disk already, or its thread is gone. With empty the turn
// is to be read again, and what was saved of it goes.
func (r *ThreadRunner) openHeldTurn(n *heldNote, steers []*heldNote, empty bool) bool {
	st := n.Start
	r.mu.Lock()
	store := r.store
	r.mu.Unlock()
	if store == nil {
		return false
	}
	streaming, ok := store.streamingTurns(st.Thread)
	if !ok {
		return false // deleted
	}
	all := append([]*heldNote{n}, steers...)
	last := all[len(all)-1].Turn
	// A message into the run moves the thread to its own turn before the agent has
	// it. With no note it never got there, and the run it was for goes on.
	onItsWay := ""
	for id, on := range streaming {
		if on && id != last && !r.held.noted(id) {
			onItsWay = id
		}
	}
	if on, known := streaming[last]; known && !on && onItsWay == "" {
		return false
	}
	td, ok := r.loadPersistedIntoManaged(store, st.Machine, st.Thread)
	if !ok {
		return false
	}
	k := threadKey(st.Machine, st.Thread)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unsent[k] != nil {
		return false // a newer message had put an end to it
	}
	at := -1
	for i, s := range all {
		j := turnIndexByID(td, s.Turn)
		if j < 0 {
			if s.Rec == nil {
				return false
			}
			td.Turns = append(td.Turns, *s.Rec) // sent, and the daemon died before it saved
			j = len(td.Turns) - 1
		}
		t := &td.Turns[j]
		if empty {
			emptyForReplay(t)
		} else {
			reconcilePendingTurnApprovals(t)
		}
		t.Approval, t.Streaming = nil, i == 0
		if s.Rec != nil {
			t.SystemNote = s.Rec.SystemNote
			r.recordRecoveredDeliveryLocked(st.Machine, st.Thread, s.Rec.PeerOrigin, s.Rec.Prompt)
		}
		r.recordRecoveredDeliveryLocked(st.Machine, st.Thread, t.PeerOrigin, t.Prompt)
		at = max(at, j)
	}
	if i := turnIndexByID(td, onItsWay); i > at {
		// It waits at the head of the queue, and goes in once the run is read
		// (steerAgain).
		t := td.Turns[i]
		td.Turns = td.Turns[:i]
		td.Queue = append([]QueuedMessage{{ID: steerAgainPrefix + t.ID, Text: t.Prompt, Attachments: t.Attachments, PeerOrigin: clonePeerOrigin(t.PeerOrigin), CreatedAt: t.CreatedAt}}, td.Queue...)
	}
	td.TurnCount = len(td.Turns)
	td.PendingApprovals = []PendingApproval{}
	td.Status, td.Bucket, td.StatusLine = "working", BucketActive, "Responding"
	if st.Compact && empty {
		// Workspace opened the step itself, so no line of the agent does.
		step := newCompactionStep(compactionManual, st.Focus, st.At)
		step.Compaction.BeforeTokens = td.ContextTokens
		t := &td.Turns[at]
		t.Steps, t.Blocks = append([]ToolStep{step}, t.Steps...), append([]TurnBlock{{Kind: "step", StepID: step.ID}}, t.Blocks...)
		td.StatusLine = compactionStatusLine
	}
	keep := func(ids []string) []string {
		return slices.DeleteFunc(ids, func(id string) bool { return id == st.Thread })
	}
	r.cutAtExit, r.compactingAtExit = keep(r.cutAtExit), keep(r.compactingAtExit)
	if rec := r.goals[k]; rec != nil && st.GoalTold != "" && goalTellKey(rec) == st.GoalTold {
		rec.toldIn = st.Turn
	}
	r.markPersistDirtyLocked(st.Machine, st.Thread)
	return true
}

// emptyForReplay takes out of a turn what the journal brings back: all but the
// commands the person ran, which the agent's journal does not have.
func emptyForReplay(t *Turn) {
	mine := slices.DeleteFunc(cloneToolSteps(t.Steps), func(st ToolStep) bool { return !st.ByUser })
	t.Steps, t.Blocks, t.AssistantMD, t.Approvals, t.EditedFiles = mine, nil, "", nil, []string{}
	for _, st := range mine {
		t.Blocks = append(t.Blocks, TurnBlock{Kind: "step", StepID: st.ID})
	}
}

// endStandIn ends the run that stood in for a holder that did not answer. A run
// of an agent closes its own channel: after two crashes a thread can have an open
// turn in two journals, and the second must not end the first one's.
func (a *activeRun) endStandIn() {
	if a != nil && a.standIn != nil {
		a.standIn()
	}
}

// startHeldTurn goes on with a turn from its beginning in the journal.
func (r *ThreadRunner) startHeldTurn(res *heldResume, t *takenHeld) {
	st := *res.note.Start
	k := threadKey(st.Machine, st.Thread)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	told := maps.Clone(t.told)
	maps.Copy(told, t.done) // what the daemon before asked the agent, it does not ask again
	r.mu.Lock()
	r.active[k].endStandIn()
	r.active[k] = &activeRun{cancel: cancel, turnID: st.Turn, ownedTurns: map[string]bool{st.Turn: true}, agent: st.Agent, done: done,
		compacting: st.Compact, io: res.io, told: told, replay: &heldReplay{over: make(chan struct{})},
		consumedPendingPrior: st.PendingPrior, consumedSkipPrior: st.SkipPrior, consumedWithdrawn: st.Withdrawn}
	epoch := r.sessionEpochs[k]
	r.mu.Unlock()
	if r.broker != nil {
		r.broker.mute(st.Thread, true)
	}
	spec := cliRunSpec{
		Agent: st.Agent, WorkDir: st.WorkDir, HomeDir: st.HomeDir, Model: st.Model, Effort: st.Effort, AccessMode: st.Access,
		SessionID: st.SessionID, ForkSession: st.Fork, OnSessionID: r.sessionKeeper(st.Machine, st.Thread, st.Turn, st.Agent, st.SessionID, epoch),
		run: &turnRun{runner: r, start: st, resume: res, io: res.io},
	}
	if st.Compact {
		spec.Prompt = strings.TrimSpace("/compact " + st.Focus)
	}
	go func() {
		var goneOnce sync.Once
		markGone := func() { goneOnce.Do(func() { close(res.gone) }) }
		defer func() {
			markGone()
			close(done)
			r.mu.Lock()
			if r.cancelling[k] == done {
				delete(r.cancelling, k)
			}
			r.mu.Unlock()
		}()
		r.attachRelay(ctx, st.Machine, st.Thread, &spec)
		if res.note.Rec != nil {
			r.restartGoalChain(st.Machine, st.Thread, st.Turn, res.note.Rec.PeerOrigin)
		}
		if st.Compact {
			run := compactionRun{Machine: st.Machine, ThreadID: st.Thread, TurnID: st.Turn, Focus: st.Focus, Spec: spec}
			var out compactionOutcome
			if fn := nativeCompactors[st.Agent]; fn != nil {
				out = fn(r, ctx, run)
			} else {
				out = compactionOutcome{Err: errHeldLost}
			}
			// Wake readHolder before waiting on outside if the turn exited before
			// calling resume.await, so TakeOver never deadlocks.
			markGone()
			<-r.held.outside
			r.settleCompaction(run, out, epoch)
			return
		}
		out := r.runLocalAgentCLI(ctx, st.Machine, st.Thread, st.Turn, spec)
		markGone()
		<-r.held.outside
		r.settleTurn(spec, out, done, epoch)
	}()
}

// steerHeldTurn repeats what a message into the run did to its thread.
func (r *ThreadRunner) steerHeldTurn(n *heldNote, k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addReplayedLocked(k)
	td, act := r.managed[k], r.active[k]
	if td == nil || act == nil {
		return
	}
	for i := range td.Turns {
		td.Turns[i].Streaming = td.Turns[i].ID == n.Turn
	}
	act.waitingBackground, td.WaitingBackground = false, false
	act.addOwnedTurn(act.turnID)
	act.addOwnedTurn(n.Turn)
	act.turnID = n.Turn
}

// addReplayedLocked adds the text read so far to its turn.
func (r *ThreadRunner) addReplayedLocked(k string) {
	act, td := r.active[k], r.managed[k]
	if act == nil || act.replay == nil || act.replay.text.Len() == 0 || td == nil {
		return
	}
	text := act.replay.text.String()
	act.replay.text.Reset()
	if i := turnIndexByID(td, act.turnID); i >= 0 {
		t := &td.Turns[i]
		t.AssistantMD += text
		if n := len(t.Blocks); n > 0 && t.Blocks[n-1].Kind == "text" {
			t.Blocks[n-1].Text += text
		} else {
			t.Blocks = append(t.Blocks, TurnBlock{Kind: "text", Text: text})
		}
	}
}

// endHeldReplay shows the turn as it is now.
func (r *ThreadRunner) endHeldReplay(n *heldNote) {
	st := n.Start
	k := threadKey(st.Machine, st.Thread)
	r.mu.Lock()
	r.addReplayedLocked(k)
	act, td := r.active[k], r.managed[k]
	var patches []CompactMutationResponse
	waiting, bg, turnID := false, 0, n.Turn
	if act != nil && act.replay != nil {
		close(act.replay.over)
		act.replay = nil
		waiting, bg, turnID = act.waitingBackground, act.backgroundCount, act.turnID
	}
	if td != nil {
		for i := range td.Turns {
			if id := td.Turns[i].ID; id == n.Turn || act.ownsTurn(id) {
				patches = append(patches, buildCompactMutationLocked(td, i))
			}
		}
		r.markPersistDirtyLocked(st.Machine, st.Thread)
	}
	r.mu.Unlock()
	if r.broker != nil {
		r.broker.mute(st.Thread, false)
	}
	for _, p := range patches {
		r.publishThreadPatch(p)
	}
	if waiting { // a message in the queue may go in now
		r.setActiveWaitingBackground(st.Machine, st.Thread, turnID, true, bg)
	}
}

// waitReplayed holds a reader of the thread back while its turn is read again:
// it would see an answer with its end missing.
func (r *ThreadRunner) waitReplayed(ctx context.Context, k string) {
	r.mu.Lock()
	act := r.active[k]
	if act == nil || act.replay == nil {
		r.mu.Unlock()
		return
	}
	over := act.replay.over
	r.mu.Unlock()
	select {
	case <-over:
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
	}
}

// endHeldTurn ends a turn that cannot be read any more, with the text its
// thread had.
func (r *ThreadRunner) endHeldTurn(n *heldNote, steers []*heldNote, why string) {
	st := n.Start
	k := threadKey(st.Machine, st.Thread)
	last := n.Turn
	owned := map[string]bool{n.Turn: true}
	for _, s := range steers {
		last = s.Turn
		owned[s.Turn] = true
	}
	r.mu.Lock()
	r.active[k].endStandIn()
	r.active[k] = &activeRun{cancel: func() {}, turnID: last, ownedTurns: owned, agent: st.Agent}
	if td := r.managed[k]; td != nil {
		if i := turnIndexByID(td, last); i >= 0 {
			td.Turns[i].Streaming = true
		}
	}
	r.mu.Unlock()
	r.finishTurnError(st.Machine, st.Thread, last, time.Since(st.At).Milliseconds(), 0, 0, why)
	r.FlushPersistence()
}
