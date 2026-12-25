package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Codex asks the daemon before a command unless a rule in ~/.codex/rules
// allows it, and such a rule holds in each thread, Plan included. Where there
// are rules, a thread in Ask first or Plan gets a hook of ours that Codex runs
// before each command (I-2672): the thread's mode decides there, and Codex's
// own question about the same command is answered from it.
const (
	codexHookEvent   = "PreToolUse"
	codexHookPath    = "/internal/codex/command"
	codexHookTimeout = 7 * 24 * 60 * 60 // a card may wait over a weekend; Stop ends it sooner
	maxCodexHookBody = 8 << 20
)

type codexHookInput struct {
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id,omitempty"` // a subagent's own thread
	ToolUseID string `json:"tool_use_id"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

type codexHookReply struct {
	Deny string `json:"deny,omitempty"`
}

// codexHookConfig is the hook as Codex's config has it.
func codexHookConfig(socket string) []any {
	bin, err := ownPath()
	if socket == "" || err != nil {
		return nil
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return []any{map[string]any{
		"matcher": "^Bash$",
		"hooks": []any{map[string]any{
			"type": "command",
			// Codex goes on when a hook fails. The shell it starts the hook in
			// says no when the hook was killed or its file is gone.
			"command": quote(bin) + " codex-hook " + quote(socket) +
				" || { echo 'Workspace did not answer, so the command did not run.' >&2; exit 2; }",
			"timeout": codexHookTimeout,
		}},
	}}
}

// ownPath is where this program is started from. A Codex outlives the daemon that
// started it, and the file os.Executable names is in a version that goes when
// nobody uses it: every command would be refused from then on.
func ownPath() (string, error) {
	exe, err := os.Executable()
	exe = strings.TrimSuffix(exe, " (deleted)")
	if at := os.Args[0]; filepath.IsAbs(at) {
		a, errA := os.Stat(at)
		b, errB := os.Stat("/proc/self/exe")
		if errB != nil {
			b, errB = os.Stat(exe)
		}
		if errA == nil && errB == nil && os.SameFile(a, b) {
			return at, nil
		}
	}
	return exe, err
}

// hookOverrides returns the hook for a thread's config. Codex runs a hook only
// when its hash is trusted, so the daemon asks for the hash of its own and
// vouches for that one alone.
func (p *codexAppServerProcess) hookOverrides(ctx context.Context, workDir string) (map[string]any, error) {
	callCtx, cancel := context.WithTimeout(ctx, codexAppServerRPCTimeout)
	defer cancel()
	var list struct {
		Data []struct {
			Hooks []struct {
				Key     string `json:"key"`
				Source  string `json:"source"`
				Command string `json:"command"`
				Hash    string `json:"currentHash"`
			} `json:"hooks"`
		} `json:"data"`
	}
	if err := p.call(callCtx, "hooks/list", map[string]any{"cwds": []string{workDir}}, &list); err != nil {
		return nil, err
	}
	state := map[string]any{}
	for _, dir := range list.Data {
		for _, h := range dir.Hooks {
			if h.Source == "sessionFlags" && strings.Contains(h.Command, " codex-hook ") {
				state[h.Key] = map[string]any{"trusted_hash": h.Hash, "enabled": true}
			}
		}
	}
	if len(state) == 0 {
		return nil, errors.New("codex does not take the hook that asks you first, so your message did not run")
	}
	return map[string]any{
		"hooks":    map[string]any{codexHookEvent: p.hook, "state": state},
		"features": map[string]any{"hooks": true},
	}, nil
}

// codexRulesExist reports whether Codex reads any rules file for a folder:
// the machine's, the person's, or one of a project's from the folder up.
func codexRulesExist(homeDir, workDir string) bool {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		if homeDir == "" {
			homeDir, _ = os.UserHomeDir()
		}
		home = filepath.Join(homeDir, ".codex")
	}
	dirs := []string{"/etc/codex", home}
	for dir := workDir; ; dir = filepath.Dir(dir) {
		dirs = append(dirs, filepath.Join(dir, ".codex"))
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, dir := range dirs {
		if files, _ := filepath.Glob(filepath.Join(dir, "rules", "*.rules")); len(files) > 0 {
			return true
		}
	}
	return false
}

// sinkFor returns the turn a Codex thread belongs to: its own, or for a
// subagent the one that started it, also when that turn is over.
func (p *codexAppServerProcess) sinkFor(threadID string) *codexTurnSink {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range 16 { // a subagent of a subagent
		if s := p.sinks[threadID]; s != nil {
			return s
		}
		parent := p.parents[threadID]
		if parent == "" {
			return p.ended[threadID]
		}
		threadID = parent
	}
	return nil
}

func (p *codexAppServerProcess) setParent(child, parent string) {
	if child == "" || parent == "" || child == parent {
		return
	}
	p.mu.Lock()
	known := p.parents[child] == parent
	p.parents[child] = parent
	p.mu.Unlock()
	if !known {
		p.keepPin()
	}
}

// noteSubagentItem keeps what a later question needs: which thread started a
// subagent, and which files a subagent's patch changes. The thread that owns
// the turn shows the rest.
func (p *codexAppServerProcess) noteSubagentItem(threadID string, subagent bool, params json.RawMessage) {
	var ev struct {
		Item struct {
			ID        string   `json:"id"`
			Type      string   `json:"type"`
			Receivers []string `json:"receiverThreadIds"`
			Changes   []struct {
				Path string `json:"path"`
			} `json:"changes"`
		} `json:"item"`
	}
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	for _, child := range ev.Item.Receivers {
		p.setParent(child, threadID)
	}
	if !subagent || ev.Item.Type != "fileChange" {
		return
	}
	if sink := p.sinkFor(threadID); sink != nil {
		files := make([]string, 0, len(ev.Item.Changes))
		for _, c := range ev.Item.Changes {
			files = append(files, relativizeToolPath(c.Path, sink.workDir, sink.homeDir))
		}
		sink.mu.Lock()
		if sink.changedFiles == nil {
			sink.changedFiles = make(map[string][]string)
		}
		sink.changedFiles[ev.Item.ID] = files
		sink.mu.Unlock()
	}
}

// noteTurn keeps which turn runs in each thread, a subagent's included.
func (p *codexAppServerProcess) noteTurn(threadID string, started bool, params json.RawMessage) {
	var ev struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	p.mu.Lock()
	if started {
		p.running[threadID] = ev.Turn.ID
	} else if p.running[threadID] == ev.Turn.ID {
		delete(p.running, threadID)
	}
	p.mu.Unlock()
	p.keepPin()
}

// stopSubagents ends the turns of a thread's subagents, theirs included.
func (p *codexAppServerProcess) stopSubagents(root string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		left := map[string]string{}
		p.mu.Lock()
		for id, turn := range p.running {
			up := p.parents[id]
			for range 16 {
				if up == root {
					left[id] = turn
				}
				up = p.parents[up]
			}
		}
		p.mu.Unlock()
		if len(left) == 0 || ctx.Err() != nil || !p.isAlive() {
			return
		}
		for id, turn := range left {
			_ = p.call(ctx, "turn/interrupt", map[string]any{"threadId": id, "turnId": turn}, nil)
		}
		time.Sleep(50 * time.Millisecond) // turn/completed takes them out of running
	}
}

// stopUnheldSubagents ends the subagents of a thread that left YOLO, when they
// were started without the hook and the person's rules let commands through.
func (m *codexAppServerManager) stopUnheldSubagents(machine, threadID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	proc := m.proc
	m.mu.Unlock()
	if proc == nil {
		return
	}
	var roots []string
	proc.mu.Lock()
	for _, sinks := range []map[string]*codexTurnSink{proc.sinks, proc.ended} {
		for id, s := range sinks {
			if s.machine == machine && s.threadID == threadID && !proc.hooked[id] && codexRulesExist(m.homeDir, s.workDir) {
				roots = append(roots, id)
			}
		}
	}
	proc.mu.Unlock()
	for _, id := range roots {
		proc.stopSubagents(id)
	}
}

// hookSocket is where the hook reaches this daemon, "" when nothing listens.
func (m *codexAppServerManager) hookSocket() string {
	if m.runner == nil {
		return ""
	}
	b := m.runner.getRelayBridge()
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.socketPath
}

// tomlInline writes a value made of JSON's types as TOML for Codex's -c.
func tomlInline(v any) string {
	switch v := v.(type) {
	case map[string]any:
		parts := make([]string, 0, len(v))
		for _, key := range slices.Sorted(maps.Keys(v)) {
			parts = append(parts, key+"="+tomlInline(v[key]))
		}
		return "{" + strings.Join(parts, ",") + "}"
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, tomlInline(item))
		}
		return "[" + strings.Join(parts, ",") + "]"
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// commandHook decides one command before Codex runs it.
func (m *codexAppServerManager) commandHook(ctx context.Context, in codexHookInput) codexHookReply {
	if m.runner.held != nil {
		// A daemon that has just started may not have taken over this codex yet.
		select {
		case <-m.runner.held.ready:
		case <-ctx.Done():
		}
	}
	proc, sink := m.threadOfHook(in)
	if sink == nil {
		return codexHookReply{Deny: "Workspace does not know this thread."}
	}
	switch sink.runner.currentAccessMode(sink.machine, sink.threadID, sink.access) {
	case AccessFull:
		return codexHookReply{}
	case AccessPlan:
		return codexHookReply{Deny: "Plan mode is active (read-only). Do not run commands."}
	}
	if sink.ctx.Err() != nil {
		return codexHookReply{Deny: "The turn is over, so nobody can approve this command. Finish without it."}
	}
	tool, input, desc := "bash", map[string]any{"command": in.ToolInput.Command}, "Run command"
	if files := patchedFiles(in.ToolInput.Command, sink.workDir, sink.homeDir); len(files) > 0 {
		tool, input, desc = "edit", map[string]any{"path": strings.Join(files, ", ")}, "Modify workspace files"
	}
	if in.AgentID != "" {
		desc += " (a subagent)"
	}
	proc.mu.Lock()
	allow, said := proc.hookSaid[in.ToolUseID]
	proc.mu.Unlock()
	if said { // to a daemon that went away before it could pass it on
		return sink.hookReply(in.ToolUseID, allow)
	}
	rawInput, _ := json.Marshal(input)
	askCtx, cancel := context.WithCancel(sink.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)() // Codex gave the hook up
	dec, cancelled := sink.runner.requestToolExecApproval(askCtx, sink.machine, sink.threadID, sink.currentTurnID(),
		"codex-hook-"+firstNonEmpty(in.ToolUseID, shortRandHex(6)), tool, rawInput, desc)
	if cancelled {
		return codexHookReply{Deny: "Denied by user"}
	}
	_ = proc.io.keep(heldNote{K: noteHook, ID: in.ToolUseID, OK: dec.Allow})
	return sink.hookReply(in.ToolUseID, dec.Allow)
}

// threadOfHook finds the process and the turn that a hook speaks for. After a
// login there can be two processes.
func (m *codexAppServerManager) threadOfHook(in codexHookInput) (*codexAppServerProcess, *codexTurnSink) {
	m.mu.Lock()
	procs := append([]*codexAppServerProcess{}, m.retired...)
	if m.proc != nil {
		procs = append(procs, m.proc)
	}
	m.mu.Unlock()
	for _, p := range slices.Backward(procs) {
		if p.sinkFor(in.SessionID) == nil {
			continue
		}
		p.setParent(in.AgentID, in.SessionID)
		return p, p.sinkFor(firstNonEmpty(in.AgentID, in.SessionID))
	}
	return nil, nil
}

func (s *codexTurnSink) hookReply(itemID string, allow bool) codexHookReply {
	if !allow {
		return codexHookReply{Deny: "Denied by user"}
	}
	s.mu.Lock()
	if s.hookAllowed == nil {
		s.hookAllowed = make(map[string]bool)
	}
	s.hookAllowed[itemID] = true
	s.mu.Unlock()
	return codexHookReply{}
}

var (
	patchCommand = regexp.MustCompile(`(?s)^apply_patch <<'(\w+)'\n(\*\*\* Begin Patch\n.*)\n(\w+)\n?$`)
	patchFile    = regexp.MustCompile(`^\*\*\* (?:Add File|Update File|Delete File|Move to): (.+)$`)
	patchMark    = regexp.MustCompile(`^\*\*\* (?:Begin Patch|End Patch|End of File)$`)
)

// patchedFiles names the files of a command that is one patch and nothing
// else, which is how Codex edits. Anything more, a patch the shell would expand
// first, and a patch with a header we do not know are shown as the command they
// are. Codex takes a header with space around it, so we do too: a line of the
// file's own text that looks like one adds a name to the card.
func patchedFiles(command, workDir, homeDir string) []string {
	m := patchCommand.FindStringSubmatch(command)
	if m == nil || m[1] != m[3] || strings.Contains(m[2]+"\n", "\n"+m[1]+"\n") {
		return nil
	}
	var files []string
	for line := range strings.Lines(m[2]) {
		line = strings.TrimSpace(line)
		if f := patchFile.FindStringSubmatch(line); f != nil {
			files = append(files, relativizeToolPath(strings.TrimSpace(f[1]), workDir, homeDir))
		} else if strings.HasPrefix(line, "*** ") && !patchMark.MatchString(line) {
			return nil
		}
	}
	return files
}

// takeHookAllowed reports, once, that the person let this command through.
func (s *codexTurnSink) takeHookAllowed(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := s.hookAllowed[itemID]
	delete(s.hookAllowed, itemID)
	return ok
}

func (b *relayBridge) handleCodexHook(w http.ResponseWriter, r *http.Request) {
	// The bridge's limits are for quick calls; this one waits for a person.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	var in codexHookInput
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCodexHookBody)).Decode(&in); err != nil || b.server.runner.codexApp == nil {
		writeJSONError(w, http.StatusBadRequest, "bad hook request")
		return
	}
	writeJSON(w, http.StatusOK, b.server.runner.codexApp.commandHook(r.Context(), in))
}

// RunCodexHook is `repose-workspace codex-hook SOCKET`, which Codex runs before
// a command. Without an answer the command does not run.
func RunCodexHook(args []string, stdin io.Reader, stdout io.Writer) int {
	reply, err := askCodexHook(args, stdin)
	if err != nil {
		reply.Deny = "Workspace did not answer, so the command did not run."
	}
	if reply.Deny != "" {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName":            codexHookEvent,
			"permissionDecision":       "deny",
			"permissionDecisionReason": reply.Deny,
		}})
	}
	return 0
}

// codexHookPatience is how long the hook looks for a daemon. One is replaced in
// a second, and comes back from a crash as fast.
const codexHookPatience = 60 * time.Second

// askCodexHook asks the daemon, and asks the next one when it goes away before
// it has answered. The card and its answer are the same there.
func askCodexHook(args []string, stdin io.Reader) (codexHookReply, error) {
	if len(args) != 1 {
		return codexHookReply{}, errors.New("usage: repose-workspace codex-hook SOCKET")
	}
	body, err := io.ReadAll(io.LimitReader(stdin, maxCodexHookBody))
	if err != nil {
		return codexHookReply{}, err
	}
	for alone := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		began := time.Now()
		reply, again, err := askCodexHookOnce(args[0], body)
		if !again {
			return reply, err
		}
		if time.Since(began) > time.Second { // it was there, and is gone now
			alone = time.Now()
		}
		if time.Since(alone) > codexHookPatience {
			return reply, err
		}
	}
}

func askCodexHookOnce(socket string, body []byte) (reply codexHookReply, again bool, err error) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
	}}}
	resp, err := client.Post("http://workspace"+codexHookPath, "application/json", bytes.NewReader(body))
	if err != nil {
		return reply, true, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return reply, false, fmt.Errorf("status %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&reply)
	return reply, err != nil, err
}
