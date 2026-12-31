package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hold"
)

// On a machine, Claude Code, Codex, OpenCode, Gemini CLI, Antigravity and pi
// run under repose-hold (docs/interfaces/agent-holder.md, DECISIONS I-2708,
// I-2747). The daemon can be replaced or crash; the next one reads the open
// turns again from the holders' journals with its own code (held_resume.go).
//
// Two daemons, maybe of different versions, share the notes below and the pin.
// Both are JSON whose unknown fields and kinds are skipped, and a field's
// meaning never changes.

// heldAgents is how this daemon starts agents under holders.
type heldAgents struct {
	bin     string
	dir     string // of the journals, on a tmpfs
	version string
	capOwn  int64
	capAll  int64
	log     *slog.Logger
	state   *carriedState
	guard   *crashGuard
	noScope bool // tests

	ready   chan struct{} // closed when every agent is taken over
	outside chan struct{} // closed when guestd can hear of a turn's end
}

const (
	heldCapOwn = 64 << 20
	heldCapAll = 256 << 20
)

// newHeldAgents returns nil when this daemon has no holder beside it.
func newHeldAgents(bin, dir, version string, log *slog.Logger) *heldAgents {
	if bin == "" || dir == "" {
		return nil
	}
	if _, err := os.Stat(bin); err != nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	h := &heldAgents{bin: bin, dir: dir, version: version, capOwn: heldCapOwn, capAll: heldCapAll, log: log,
		ready: make(chan struct{}), outside: make(chan struct{})}
	if mem := machineMemory(); mem > 0 {
		h.capAll = min(h.capAll, mem*6/100)
		h.capOwn = min(h.capOwn, h.capAll/2)
	}
	h.guard = openCrashGuard(filepath.Dir(dir))
	h.state = loadCarriedState(filepath.Join(filepath.Dir(dir), "carried.json"))
	return h
}

func machineMemory() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(b)) {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
			return kb << 10
		}
	}
	return 0
}

// heldNote is one line that a daemon keeps in an agent's journal.
type heldNote struct {
	// turn: the message of Turn went to the agent in the same step.
	// steer: so did the message of Turn, into the run that began with Of.
	// end: Turn is over and saved.
	// done: the request ID of the agent was answered, or ours was sent.
	// told: the person or guestd has heard of ID.
	// hook: the person decided the command ID in Codex's hook.
	K    string `json:"k"`
	Turn string `json:"turn,omitempty"`
	Of   string `json:"of,omitempty"`
	ID   string `json:"id,omitempty"`
	OK   bool   `json:"ok,omitempty"`

	Start   *turnStart `json:"start,omitempty"`
	Rec     *Turn      `json:"rec,omitempty"`     // the turn as the thread had it then
	Session string     `json:"session,omitempty"` // the agent's own session
	RPC     int64      `json:"rpc,omitempty"`     // the request whose answer ends the turn
	Hint    bool       `json:"hint,omitempty"`    // the message carried the surface hint
	File    string     `json:"file,omitempty"`    // pi: the file that holds the mode
}

const (
	noteTurn  = "turn"
	noteSteer = "steer"
	noteEnd   = "end"
	noteDone  = "done"
	noteTold  = "told"
	noteHook  = "hook"
)

// turnStart is what settling a turn needs to know of its beginning.
type turnStart struct {
	Machine      string      `json:"machine"`
	Thread       string      `json:"thread"`
	Turn         string      `json:"turn"`
	At           time.Time   `json:"at"`
	Agent        AgentKind   `json:"agent"`
	WorkDir      string      `json:"work_dir,omitempty"`
	HomeDir      string      `json:"home_dir,omitempty"`
	Model        string      `json:"model,omitempty"`
	Effort       EffortLevel `json:"effort,omitempty"`
	Access       AccessMode  `json:"access,omitempty"`
	SessionID    string      `json:"session_id,omitempty"`
	Fork         bool        `json:"fork,omitempty"`
	PriorCount   int         `json:"prior_count,omitempty"`
	PendingPrior string      `json:"pending_prior,omitempty"`
	SkipPrior    bool        `json:"skip_prior,omitempty"`
	Withdrawn    bool        `json:"withdrawn,omitempty"`
	HoldDelta    bool        `json:"hold_delta,omitempty"`
	GoalTold     string      `json:"goal_told,omitempty"` // which of the daemon's notes to a goal's lead the message carried
	Compact      bool        `json:"compact,omitempty"`   // a manual compaction
	Focus        string      `json:"focus,omitempty"`
}

// turnRun follows one turn through its provider. A nil one, as tests have,
// does nothing.
type turnRun struct {
	runner *ThreadRunner
	start  turnStart
	resume *heldResume // not nil: another daemon began it

	mu     sync.Mutex
	io     *agentIO
	onSent func()
}

// uses tells the run which process its turn is in.
func (t *turnRun) uses(io *agentIO) {
	if t == nil || io == nil {
		return
	}
	t.mu.Lock()
	t.io = io
	t.mu.Unlock()
	t.runner.mu.Lock()
	if act := t.runner.active[threadKey(t.start.Machine, t.start.Thread)]; act != nil && act.ownsTurn(t.start.Turn) {
		act.io = io
	}
	t.runner.mu.Unlock()
}

// sent says that the message is with the agent: from here on nobody sends it
// again.
func (t *turnRun) sent() {
	if t == nil {
		return
	}
	t.mu.Lock()
	f := t.onSent
	t.onSent = nil
	t.mu.Unlock()
	if f != nil {
		f()
	}
}

func (t *turnRun) resumed() *heldResume {
	if t == nil {
		return nil
	}
	return t.resume
}

// note is the note that goes with the turn's message.
func (t *turnRun) note(session string, rpc int64) *heldNote {
	if t == nil {
		return nil
	}
	return &heldNote{K: noteTurn, Turn: t.start.Turn, Start: &t.start, Session: session, RPC: rpc, Rec: t.runner.bareTurn(t.start.Machine, t.start.Thread, t.start.Turn)}
}

// steerNote is the note that goes with a message into the running turn.
func (t *turnRun) steerNote(turnID, session string, rpc int64) *heldNote {
	if t == nil {
		return nil
	}
	return &heldNote{K: noteSteer, Turn: turnID, Of: t.start.Turn, Session: session, RPC: rpc, Rec: t.runner.bareTurn(t.start.Machine, t.start.Thread, turnID)}
}

// bareTurn is a turn without what the agent did in it.
func (r *ThreadRunner) bareTurn(machine, threadID, turnID string) *Turn {
	r.mu.Lock()
	defer r.mu.Unlock()
	td := r.managed[threadKey(machine, threadID)]
	if td == nil {
		return nil
	}
	i := turnIndexByID(td, turnID)
	if i < 0 {
		return nil
	}
	t := td.Turns[i]
	t.Steps, t.Blocks, t.AssistantMD, t.Approval, t.Approvals, t.EditedFiles = []ToolStep{}, nil, "", nil, nil, []string{}
	return &t
}

// ended lets go of the journal once the turn's end is on disk, and not before:
// on a full disk the journal stays until there is room.
func (t *turnRun) ended() {
	if t == nil {
		return
	}
	t.sent() // a turn that never got that far has ended all the same
	t.mu.Lock()
	io := t.io
	t.mu.Unlock()
	if !io.held() {
		return
	}
	r, st := t.runner, t.start
	if r.savedNow(st.Machine, st.Thread) {
		io.ended(st.Turn)
		return
	}
	go func() {
		for !r.savedNow(st.Machine, st.Thread) {
			select {
			case <-r.bgCtx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		io.ended(st.Turn)
	}()
}

// savedNow writes what is due and reports whether the thread is on disk as it
// is in memory.
func (r *ThreadRunner) savedNow(machine, threadID string) bool {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if r.unsaved[k] {
		r.markPersistDirtyLocked(machine, threadID)
	}
	r.mu.Unlock()
	r.flushThread(machine, threadID)
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.unsaved[k]
}

// ---------- one agent process ----------

// agentIO is an agent process and its pipes, under a holder or not.
type agentIO struct {
	pid  int
	in   io.WriteCloser
	out  io.ReadCloser
	wait func() error
	hold *heldIO // nil: a child of this daemon
}

func (c *agentIO) held() bool { return c != nil && c.hold != nil }

// journaled reports whether the journal has all that the agent did in its open
// turns, so that a daemon that dies now loses none of it.
func (c *agentIO) journaled() bool {
	return c.held() && !c.hold.broken()
}

// heldIO counts the turns that the journal is still needed for.
type heldIO struct {
	p *hold.Proc

	mu    sync.Mutex
	turns map[string]*heldTurn // open turns by id
	lossy bool                 // the journal takes nothing now
	pin   []byte
}

type heldTurn struct {
	seq uint64 // of its note, 0 until the holder has said it
	gap bool   // the journal misses some of it
}

// startAgentIO starts cmd, the leader of its own process group, under a holder
// where there is one.
func (r *ThreadRunner) startAgentIO(agent AgentKind, cmd *exec.Cmd, stderr io.Writer) (*agentIO, error) {
	if r != nil && r.held != nil {
		c, err := r.held.start(agent, cmd, stderr)
		if err == nil {
			return c, nil
		}
		r.held.log.Warn("agent started without a holder", "event", "hold_start_fail", "agent", string(agent))
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err == nil {
		cmd.Stdout, cmd.Stderr = outW, stderr
		err = startAgent(cmd)
	}
	_ = outW.Close()
	if err != nil {
		_ = outR.Close()
		return nil, err
	}
	return &agentIO{pid: cmd.Process.Pid, in: in, out: outR, wait: cmd.Wait}, nil
}

func (h *heldAgents) start(agent AgentKind, cmd *exec.Cmd, stderr io.Writer) (*agentIO, error) {
	id := string(agent) + "-" + shortRandHex(4)
	o := hold.StartOptions{
		// Of the user manager's slices and not of the daemon's unit, whose stop
		// and limits are not the agents'. The updater ends agents by this slice
		// (docs/interfaces/guest-layer.md, "Agents on the way back").
		Wrap: []string{"systemd-run", "--user", "--scope", "--quiet", "--collect", "--slice=repose-agents",
			"--unit=repose-agent-" + id, "--description=repose agent", "--property=OOMPolicy=continue"},
		Bin: h.bin, Base: h.dir, ID: id, Agent: string(agent), CapOwn: h.capOwn, CapAll: h.capAll, Stderr: stderr, Daemon: h.version,
	}
	scoped := *cmd
	if !hasEnv(cmd.Env, "XDG_RUNTIME_DIR") {
		scoped.Env = append(cmd.Env[:len(cmd.Env):len(cmd.Env)], "XDG_RUNTIME_DIR=/run/user/"+strconv.Itoa(os.Getuid()))
	}
	if h.noScope {
		o.Wrap = nil
	}
	p, err := hold.Start(o, &scoped)
	if err != nil && o.Wrap != nil { // no user manager: the holder still outlives the daemon
		h.log.Warn("agent started outside the agents' slice", "event", "hold_scope_fail", "agent", string(agent))
		o.Wrap = nil
		p, err = hold.Start(o, cmd)
	}
	if err != nil {
		return nil, err
	}
	c := newHeldIO(p)
	if err := p.Follow(); err != nil {
		hold.Kill(p.Dir)
		p.Forget()
		return nil, err
	}
	return c, nil
}

func hasEnv(env []string, key string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return true
		}
	}
	return false
}

func newHeldIO(p *hold.Proc) *agentIO {
	h := &heldIO{p: p, turns: make(map[string]*heldTurn), lossy: p.Hello.Lossy, pin: p.Hello.Pin}
	p.OnNote, p.OnLossy = h.noted, h.setLossy
	return &agentIO{pid: p.Hello.PID, in: heldStdin{h}, out: p.Stdout(), hold: h, wait: func() error {
		err := p.Wait()
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.turns) == 0 {
			p.Forget()
		}
		return err
	}}
}

// heldStdin is stdin for code that knows nothing of notes.
type heldStdin struct{ h *heldIO }

func (w heldStdin) Write(b []byte) (int, error) {
	if err := w.h.write(nil, b); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (w heldStdin) Close() error { return w.h.p.Close() }

var turnNotePrefix = []byte(`{"k":"` + noteTurn + `"`)

// noted learns the number of a turn's note.
func (h *heldIO) noted(rec hold.Rec) {
	if !bytes.HasPrefix(rec.Data, turnNotePrefix) {
		return
	}
	var n heldNote
	if json.Unmarshal(rec.Data, &n) != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.turns[n.Turn]; t != nil {
		t.seq = rec.Seq
	}
}

// setLossy hears that the journal is full, or takes records again. A turn that
// is open while it is full cannot be read by the next daemon.
func (h *heldIO) setLossy(lossy bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lossy = lossy
	for _, t := range h.turns {
		t.gap = true
	}
}

// broken reports whether a turn is open that the next daemon could not read.
func (h *heldIO) broken() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.turns {
		if t.gap {
			return true
		}
	}
	return false
}

// write sends bytes to the agent together with a note, both or neither. A line
// that answers the agent, or asks it something, carries its own note.
func (h *heldIO) write(n *heldNote, line []byte) error {
	if n == nil {
		if id := repliedID(line); id != "" {
			n = &heldNote{K: noteDone, ID: id}
		}
	}
	var note []byte
	if n != nil {
		note, _ = json.Marshal(n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n != nil && n.K == noteTurn {
		h.turns[n.Turn] = &heldTurn{gap: h.lossy}
	}
	err := h.p.WriteNoted(note, line)
	if err != nil && n != nil && n.K == noteTurn {
		delete(h.turns, n.Turn)
	}
	return err
}

// writeNoted sends one line to the agent with a note of what it is.
func (c *agentIO) writeNoted(n *heldNote, line []byte) error {
	if len(line) == 0 || line[len(line)-1] != '\n' {
		line = append(line[:len(line):len(line)], '\n') // in one write: a line is whole or absent
	}
	if c.hold == nil {
		_, err := c.in.Write(line)
		return err
	}
	return c.hold.write(n, line)
}

// keep puts a note into the journal by itself.
func (c *agentIO) keep(n heldNote) error {
	if !c.held() {
		return nil
	}
	return c.hold.write(&n, nil)
}

// lost reports that this daemon has the agent no longer though the agent may
// live: it left it, or another one came.
func (c *agentIO) lost() bool { return c.held() && c.hold.p.Lost() }

// ended drops what only the turn needed from the journal.
func (c *agentIO) ended(turnID string) {
	h := c.hold
	note, _ := json.Marshal(heldNote{K: noteEnd, Turn: turnID})
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.turns[turnID] == nil {
		return
	}
	delete(h.turns, turnID)
	select {
	case <-h.p.Done():
		if len(h.turns) == 0 {
			h.p.Forget()
		}
		return
	default:
	}
	_ = h.p.WriteNoted(note, nil)
	from := uint64(1 << 62)
	for _, t := range h.turns {
		from = min(from, t.seq) // 0: not known yet, so nothing goes
	}
	_ = h.p.Trim(from)
}

// setPin keeps what the next daemon needs to use the process between turns.
func (c *agentIO) setPin(v any) {
	if !c.held() {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.hold.mu.Lock()
	defer c.hold.mu.Unlock()
	if !bytes.Equal(b, c.hold.pin) && c.hold.p.Pin(b) == nil {
		c.hold.pin = b
	}
}

// name is the same for the same process in every daemon, so a card that is
// open in a browser stays the same card.
func (c *agentIO) name() string {
	if c.held() {
		_, id, _ := strings.Cut(filepath.Base(c.hold.p.Dir), "-")
		return id
	}
	return shortRandHex(4)
}

// repliedID is the id of the agent's request that line answers, or of the
// request that line makes and whose answer a reader waits for.
func repliedID(line []byte) string {
	if len(line) == 0 || line[0] != '{' {
		return ""
	}
	var m struct {
		ID        json.RawMessage `json:"id"`
		Method    string          `json:"method"`
		Type      string          `json:"type"`
		RequestID string          `json:"request_id"`
		Response  struct {
			RequestID string `json:"request_id"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	switch m.Type {
	case "control_response":
		return m.Response.RequestID
	case "control_request":
		return m.RequestID
	case "extension_ui_response":
		return normalizeRPCIDKey(m.ID)
	case "":
		if m.Method == "" && len(m.ID) > 0 {
			return normalizeRPCIDKey(m.ID)
		}
	}
	return ""
}

// askedID is the id of the request that a line from the agent makes, "" when it
// makes none.
func askedID(line []byte) string {
	if !bytes.Contains(line, []byte(`"method"`)) && !bytes.Contains(line, []byte(`"control_request"`)) {
		return ""
	}
	var m struct {
		ID        json.RawMessage `json:"id"`
		Method    string          `json:"method"`
		Type      string          `json:"type"`
		RequestID string          `json:"request_id"`
	}
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	switch {
	case m.Type == "control_request":
		return m.RequestID
	case m.Method != "" && len(m.ID) > 0 && (m.Type == "" || m.Type == "extension_ui_request"):
		return normalizeRPCIDKey(m.ID)
	}
	return ""
}

// firstRPCID is where a daemon starts to number its requests to an agent. The
// daemons before it used numbers too, and an answer to one of theirs can still
// come: nobody makes a thousand requests a second, so the clock is ahead of all.
func firstRPCID(c *agentIO) int64 {
	if !c.held() {
		return 0
	}
	return time.Now().UnixMilli()
}

// lineKey names what a line of the agent sets off, the same in every daemon
// that reads the line.
func lineKey(line []byte) string {
	sum := sha256.Sum256(bytes.TrimSpace(line))
	return hex.EncodeToString(sum[:6])
}

// ---------- what outlives a daemon and belongs to no agent ----------

// carriedState keeps small tmpfs files beside the journals. They end with the
// machine's boot, as the agents do.
type carriedState struct {
	mu          sync.Mutex
	path        string // carried.json: relay tokens
	allowedPath string // allowed.json: "allow for this session" tool lists (unlinked on ENOSPC)
	modesPath   string // modes.json: stricter access_mode overrides when /home/dev is full
	writeFile   func(string, []byte, os.FileMode) error
	doc         carriedDoc
	allowed     map[string][]string
	modes       map[string]AccessMode
}

type carriedDoc struct {
	// Tokens are the threads' relay tokens: a running agent has its own in its
	// environment, and guestd takes no other from it.
	Tokens map[string]string `json:"tokens,omitempty"`
}

func loadCarriedState(path string) *carriedState {
	dir := filepath.Dir(path)
	s := &carriedState{
		path:        path,
		allowedPath: filepath.Join(dir, "allowed.json"),
		modesPath:   filepath.Join(dir, "modes.json"),
		writeFile:   os.WriteFile,
		allowed:     make(map[string][]string),
		modes:       make(map[string]AccessMode),
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &s.doc)
	}
	if b, err := os.ReadFile(s.allowedPath); err == nil {
		var m map[string][]string
		if json.Unmarshal(b, &m) == nil && m != nil {
			s.allowed = m
		}
	}
	if b, err := os.ReadFile(s.modesPath); err == nil {
		var m map[string]AccessMode
		if json.Unmarshal(b, &m) == nil && m != nil {
			s.modes = m
		}
	}
	return s
}

func (s *carriedState) writeAtomic(path string, b []byte) error {
	wf := s.writeFile
	if wf == nil {
		wf = os.WriteFile
	}
	tmp := path + ".new"
	if err := wf(tmp, b, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *carriedState) change(f func(*carriedDoc)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.doc)
	b, err := json.Marshal(s.doc)
	if err != nil {
		return
	}
	_ = s.writeAtomic(s.path, b)
}

// setAllowed writes session tool allowances to allowed.json. When writing fails
// (such as ENOSPC on /run), it unlinks allowed.json (0 blocks) so revoked
// allowances never come back after a daemon restart or crash.
func (s *carriedState) setAllowed(k string, tools []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.allowed == nil {
		s.allowed = make(map[string][]string)
	}
	if len(tools) == 0 {
		delete(s.allowed, k)
	} else {
		cp := make([]string, len(tools))
		copy(cp, tools)
		s.allowed[k] = cp
	}
	if len(s.allowed) == 0 {
		_ = os.Remove(s.allowedPath + ".new")
		_ = os.Remove(s.allowedPath)
		return
	}
	b, err := json.Marshal(s.allowed)
	if err != nil || s.writeAtomic(s.allowedPath, b) != nil {
		_ = os.Remove(s.allowedPath + ".new")
		_ = os.Remove(s.allowedPath)
	}
}

// setStrictMode records a stricter access_mode on tmpfs when the thread's file
// on disk could not be written (such as ENOSPC on /home/dev).
func (s *carriedState) setStrictMode(k string, mode AccessMode) bool {
	if s == nil || k == "" || mode == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modes == nil {
		s.modes = make(map[string]AccessMode)
	}
	s.modes[k] = mode
	b, err := json.Marshal(s.modes)
	if err != nil {
		return false
	}
	return s.writeAtomic(s.modesPath, b) == nil
}

func (s *carriedState) clearStrictMode(k string) {
	if s == nil || k == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.modes[k]; !ok {
		return
	}
	delete(s.modes, k)
	if len(s.modes) == 0 {
		_ = os.Remove(s.modesPath + ".new")
		_ = os.Remove(s.modesPath)
		return
	}
	if b, err := json.Marshal(s.modes); err == nil {
		_ = s.writeAtomic(s.modesPath, b)
	}
}

func (s *carriedState) strictMode(k string) (AccessMode, bool) {
	if s == nil || k == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.modes[k]
	return m, ok && m != ""
}

// noted reports whether any journal says that the turn's message is with its
// agent. It reads the files, so it asks no holder.
func (h *heldAgents) noted(turnID string) bool {
	ents, _ := os.ReadDir(h.dir)
	for _, e := range ents {
		for _, it := range hold.PeekNotes(filepath.Join(h.dir, e.Name())) {
			var n heldNote
			if json.Unmarshal(it.Line, &n) == nil && n.Turn == turnID && (n.K == noteTurn || n.K == noteEnd) {
				return true
			}
		}
	}
	return false
}

// ---------- the daemon's own start and end ----------

// takeHeldState gives the runner its holders and what the daemon before knew of
// the machine's session.
func (r *ThreadRunner) takeHeldState(h *heldAgents) {
	if h == nil {
		return
	}
	r.held = h
	for k, tools := range h.state.allowed {
		r.sessionAllowedTools[k] = make(map[string]bool, len(tools))
		for _, tool := range tools {
			r.sessionAllowedTools[k][tool] = true
		}
	}
}

func (h *heldAgents) hasAgents() bool {
	if h == nil {
		return false
	}
	ents, _ := os.ReadDir(h.dir)
	return len(ents) > 0
}

// TakeOver reads what an earlier daemon left. Run it before anything can ask
// for a thread or start one.
func (s *Server) TakeOver() {
	r := s.runner
	if r.held == nil {
		return
	}
	began := time.Now()
	r.held.guard.catchCrashes()
	r.readUnsent()
	agents, turns, failed := r.ResumeHeld()
	if agents > 0 || len(r.unsent) > 0 {
		s.log.Info("took over the agents", "event", "held_resume", "agents", agents, "turns", turns, "failed", failed,
			"unsent", len(r.unsent), "ms", time.Since(began).Milliseconds())
	}
}

// openOutside lets turns that ended meanwhile tell guestd, which can hear from
// now on, sends messages that had not reached their agents, and flushes any
// terminal relay notices left on tmpfs by an earlier daemon.
func (r *ThreadRunner) openOutside(ctx context.Context) {
	if r.held == nil {
		return
	}
	close(r.held.outside)
	r.sendUnsent(ctx)
	r.flushPendingNotices()
	time.AfterFunc(guardCalm, r.held.guard.well)
}

// Holding reports whether agents outlive this daemon.
func (s *Server) Holding() bool { return s.runner.held != nil }

// Leave ends the daemon and not its agents. New relay deliveries are refused
// first so guestd retries them on the next daemon; in-flight messages and
// pending turn-ended notices are flushed before exit.
func (s *Server) Leave(wait time.Duration) (turns int) {
	if s.relayBridge != nil {
		s.relayBridge.StopAccepting()
	}
	for end := time.Now().Add(wait); s.runner.starting.Load()+s.uploads.Load() > 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	turns = s.runner.ActiveTurnCount()
	s.runner.FlushPersistence()
	if s.relayBridge != nil {
		s.relayBridge.DrainTurns(min(wait, 2*time.Second))
	}
	s.runner.held.guard.well()
	return turns
}

// handoverBlocked names what a restart of this daemon would cut, and the most
// seconds that it can last.
func (s *Server) handoverBlocked() (string, int) {
	r := s.runner
	switch {
	case r == nil || r.held == nil:
		return "", 0
	case r.starting.Load() > 0:
		return "turn_starting", 30
	case s.uploads.Load() > 0:
		return "upload", 60
	case s.agentLogins.LiveAttempts() > 0:
		return "agent_login", 900
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, act := range r.active {
		switch {
		case act == nil:
		case !act.io.held():
			return "not_held", 0 // print-mode fallback, or an agent whose holder did not start
		case act.io.hold.broken():
			return "journal_full", 0
		}
	}
	if s.asides.Load() > 0 || s.shells.Load() > 0 {
		return "side_work", 0
	}
	return "", 0
}
