package workspace

import (
	"context"
	"encoding/json"
	"maps"
	"time"
)

// codexPin is what the next daemon needs to use the shared codex process
// between turns. The gates are in it: which threads have our command hook, whose
// subagent a thread is, and which thread a turn that is over belonged to. With
// one of them unknown, a command would be refused or, worse, run unasked.
type codexPin struct {
	Agent   AgentKind                         `json:"agent"`
	Hook    []any                             `json:"hook,omitempty"`
	Hooked  map[string]bool                   `json:"hooked,omitempty"`
	Parents map[string]string                 `json:"parents,omitempty"`
	Ended   map[string]codexEnded             `json:"ended,omitempty"`
	Running map[string]string                 `json:"running,omitempty"`
	Limits  map[string]codexRateLimitSnapshot `json:"limits,omitempty"`
	Latest  string                            `json:"latest,omitempty"`
}

type codexEnded struct {
	Machine string     `json:"machine"`
	Thread  string     `json:"thread"`
	Turn    string     `json:"turn"`
	WorkDir string     `json:"work_dir,omitempty"`
	HomeDir string     `json:"home_dir,omitempty"`
	Access  AccessMode `json:"access,omitempty"`
}

func (p *codexAppServerProcess) keepPin() {
	if !p.io.held() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pin := codexPin{Agent: AgentCodex, Hook: p.hook, Hooked: p.hooked, Parents: p.parents, Running: p.running, Limits: p.rateLimits.byID, Latest: p.rateLimits.latest}
	if len(p.ended) > 0 {
		pin.Ended = make(map[string]codexEnded, len(p.ended))
		for id, s := range p.ended {
			pin.Ended[id] = codexEnded{Machine: s.machine, Thread: s.threadID, Turn: s.turnID, WorkDir: s.workDir, HomeDir: s.homeDir, Access: s.access}
		}
	}
	p.io.setPin(pin)
}

func (m *codexAppServerManager) adoptHeld(io *agentIO, stderr *cliStderrBuffer) heldHost {
	var pin codexPin
	_ = json.Unmarshal(io.hold.pin, &pin)
	p := newCodexProcess(io, stderr, pin.Hook)
	maps.Copy(p.hooked, pin.Hooked)
	maps.Copy(p.parents, pin.Parents)
	maps.Copy(p.running, pin.Running)
	p.rateLimits = codexRateLimits{byID: pin.Limits, latest: pin.Latest}
	over, end := context.WithCancel(context.Background())
	end()
	for id, e := range pin.Ended {
		p.ended[id] = &codexTurnSink{ctx: over, over: true, runner: m.runner, machine: e.Machine, threadID: e.Thread, turnID: e.Turn,
			codexThreadID: id, procName: io.name(), workDir: e.WorkDir, homeDir: e.HomeDir, access: e.Access}
	}
	m.mu.Lock()
	if m.proc == nil {
		m.proc = p
	} else {
		// From before a login, or a daemon that died in its start. Its turns are
		// not read yet, so nobody can say now that it has none.
		go p.retireQuiet()
	}
	m.mu.Unlock()
	m.beginTurn()
	m.endTurn() // sets the idle timer when no turn goes on
	return p
}

// retireQuiet ends a process once no turn has used it for a minute.
func (p *codexAppServerProcess) retireQuiet() {
	for quiet := 0; quiet < 60 && p.isAlive(); quiet++ {
		p.mu.Lock()
		if len(p.sinks) > 0 {
			quiet = 0
		}
		p.mu.Unlock()
		select {
		case <-p.deadCh:
		case <-time.After(time.Second):
		}
	}
	p.shutdown()
}

func (p *codexAppServerProcess) heldLine(line []byte) {
	var msg codexRPCMessage
	if json.Unmarshal(line, &msg) == nil {
		p.dispatchMessage(msg)
	}
}

func (p *codexAppServerProcess) heldLive() {
	go p.readLoop(p.io.out)
	go p.waitLoop()
}

func (p *codexAppServerProcess) heldDrop(n *heldNote) {
	p.mu.Lock()
	turn := p.running[n.Session]
	p.mu.Unlock()
	if turn == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = p.call(ctx, "turn/interrupt", map[string]any{"threadId": n.Session, "turnId": turn}, nil)
}

// keepHookDecision remembers what the person said to a command in the hook. The
// hook asks again when the daemon went away before it could pass that on.
func (p *codexAppServerProcess) keepHookDecision(itemID string, allow bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hookSaid[itemID] = allow
}
