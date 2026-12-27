package workspace

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

// acpPin is what the next daemon needs to use an ACP process between turns.
type acpPin struct {
	Agent             AgentKind `json:"agent"`
	Key               string    `json:"key,omitempty"`                 // opencode: the thread it is for
	Mode              string    `json:"mode,omitempty"`                // opencode: the file its gate reads the access mode from
	Gated             bool      `json:"gated,omitempty"`               // opencode: the gate is in place
	AskArgs           []string  `json:"ask,omitempty"`                 // gemini: the policy it was started with
	Folders           []string  `json:"folders,omitempty"`             // gemini: the folders that policy is for
	Supervised        bool      `json:"supervised,omitempty"`          // agy: started without --dangerously-skip-permissions
	ProcessPerSession bool      `json:"process_per_session,omitempty"` // agy: started with --process-per-session
	Caps              []string  `json:"caps,omitempty"`
	Loaded            []string  `json:"loaded,omitempty"` // the sessions open in it
}

func (p *agyACPProcess) caps() map[string]*bool {
	return map[string]*bool{"resume": &p.canResume, "fork": &p.canFork, "close": &p.canClose, "steer": &p.canSteer, "child": &p.canChildUpdates}
}

func (p *agyACPProcess) keepPin() {
	if !p.io.held() {
		return
	}
	pin := acpPin{
		Agent:             p.agent,
		Key:               p.key,
		AskArgs:           p.askArgs,
		Folders:           p.folders,
		Supervised:        p.supervised,
		ProcessPerSession: p.processPerSession,
	}
	if p.gate != nil {
		pin.Mode, pin.Gated = p.gate.modeFile, p.gate.ready()
	}
	caps := p.caps()
	for _, name := range slices.Sorted(maps.Keys(caps)) {
		if *caps[name] {
			pin.Caps = append(pin.Caps, name)
		}
	}
	p.mu.Lock()
	pin.Loaded = slices.Sorted(maps.Keys(p.loaded))
	p.mu.Unlock()
	p.io.setPin(pin)
}

// agyProcFlagsFromCmdline infers agy's supervised and process-per-session flags
// from a live process's argv when adopting a holder written by an older daemon
// whose acpPin predated those fields.
func agyProcFlagsFromCmdline(pid int) (supervised, processPerSession, ok bool) {
	if pid <= 1 {
		return false, false, false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(raw) == 0 {
		return false, false, false
	}
	argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	if !slices.Contains(argv, "acp") {
		return false, false, false
	}
	return !slices.Contains(argv, "--dangerously-skip-permissions"),
		slices.Contains(argv, "--process-per-session"),
		true
}

func (m *agyACPManager) adoptHeld(io *agentIO, stderr *cliStderrBuffer) heldHost {
	var pin acpPin
	_ = json.Unmarshal(io.hold.pin, &pin)
	var gate *openCodeGate
	if m.agent == AgentOpenCode {
		gate = &openCodeGate{modeFile: pin.Mode}
		if pin.Gated && !gate.ready() { // /tmp is cleaned of what is old
			_ = os.WriteFile(gate.modeFile+".ready", nil, 0o600)
		}
	}
	p := newACPProcess(m.agent, io, stderr, gate)
	p.runner = m.runner
	p.key, p.askArgs, p.folders = pin.Key, pin.AskArgs, pin.Folders
	p.supervised, p.processPerSession = pin.Supervised, pin.ProcessPerSession
	if m.agent == AgentAgy && io.pid > 0 && (!p.supervised || !p.processPerSession) {
		if sup, pps, ok := agyProcFlagsFromCmdline(io.pid); ok {
			if sup {
				p.supervised = true
			}
			if pps {
				p.processPerSession = true
			}
		}
	}
	caps := p.caps()
	for _, name := range pin.Caps {
		if on := caps[name]; on != nil {
			*on = true
		}
	}
	for _, sid := range pin.Loaded {
		p.loaded[sid], p.lastUsed[sid] = true, time.Now()
	}
	if io.pid > 0 {
		if m.agent == AgentAgy && (p.supervised != pin.Supervised || p.processPerSession != pin.ProcessPerSession) {
			p.keepPin()
		}
		m.mu.Lock()
		switch {
		case m.agent == AgentOpenCode:
			m.threadProcs[p.key], m.threadLastUsed[p.key] = p, time.Now()
		case m.agent == AgentAgy && p.supervised:
			if m.supervisedProc == nil || !m.supervisedProc.isAlive() {
				m.supervisedProc = p
			} else {
				go p.retire()
			}
		case m.proc == nil || !m.proc.isAlive():
			// The policy goes with the process, or the next turn would run in one
			// that does not ask for what the person's own settings allow.
			m.proc, m.askArgs, m.folders = p, p.askArgs, p.folders
		default:
			go p.retire() // from before a change of what must be asked
		}
		m.mu.Unlock()
		m.beginTurn()
		m.endTurn() // sets the idle timer when no turn goes on
	}
	return p
}

func (p *agyACPProcess) heldLine(line []byte) {
	var msg acpRPCMessage
	if json.Unmarshal(line, &msg) == nil {
		p.dispatchMessage(msg)
	}
}

func (p *agyACPProcess) heldLive() {
	go p.readLoop(p.io.out)
	go p.waitLoop()
}

func (p *agyACPProcess) heldDrop(n *heldNote) {
	_ = p.notify("session/cancel", map[string]any{"sessionId": n.Session})
}
