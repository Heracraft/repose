package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// piRPCInitTimeout bounds the initial `get_state` handshake on `pi --mode rpc`
	// so non-RPC stub binaries fall back cleanly to `pi --mode json`.
	piRPCInitTimeout = 10 * time.Second
	// piRPCShutdownGrace bounds waiting for Pi to exit cleanly after closing stdin
	// or sending `abort` before sending SIGTERM/SIGKILL.
	piRPCShutdownGrace = 1500 * time.Millisecond
)

// errPiRPCUnsupported signals that the installed `pi` binary does not speak
// `--mode rpc` (e.g. a unit-test stub), so the caller falls back to `--mode json`.
var errPiRPCUnsupported = errors.New("pi rpc unsupported")

// piWorkspaceGateExtensionJS is loaded via `pi --mode rpc -e <path>` so Pi
// honors live mode switches in all directions (YOLO <-> Ask first <-> Plan) on
// every tool_call with zero IPC overhead in YOLO.
const piWorkspaceGateExtensionJS = `import fs from "node:fs";

const READ_ONLY_TOOLS = new Set(["read", "grep", "find", "ls", "glob", "read_file", "list_dir"]);

function currentMode() {
  const f = process.env.REPOSE_WORKSPACE_MODE_FILE;
  try {
    const raw = fs.readFileSync(f, "utf8").trim();
    if (raw === "plan" || raw === "full") return raw;
  } catch {
    // fall through to asking
  }
  return "supervised";
}

export default function (pi) {
  pi.on("tool_call", async (event, ctx) => {
    const mode = currentMode();
    if (mode === "full") return;
    const toolName = String(event?.toolName || "tool");
    if (mode === "plan") {
      if (!READ_ONLY_TOOLS.has(toolName.toLowerCase())) {
        return {
          block: true,
          reason: "Plan mode is active (read-only). Do not edit files or run mutating commands.",
        };
      }
      return;
    }
    if (!ctx?.hasUI) {
      return { block: true, reason: "Nobody can approve this tool here." };
    }
    const payload = JSON.stringify({ tool: toolName, input: event?.input ?? {} });
    const ok = await ctx.ui.confirm("repose:tool_approval", payload);
    if (!ok) {
      return { block: true, reason: "Denied by user" };
    }
  });
}
`

type parkedPiProc struct {
	pid      int
	threadID string
	shutdown func()
}

type piRPCManager struct {
	runner  *ThreadRunner
	homeDir string

	mu         sync.Mutex
	sessLocks  map[string]*sync.Mutex
	activePIDs map[int]string             // active pi pid -> threadID
	parked     map[string][]*parkedPiProc // threadKey -> FD-tethered idle pi procs kept alive for Open thread servers

	extMu   sync.Mutex
	extPath string
}

func newPiRPCManager(r *ThreadRunner, homeDir string) *piRPCManager {
	return &piRPCManager{
		runner:     r,
		homeDir:    homeDir,
		sessLocks:  make(map[string]*sync.Mutex),
		activePIDs: make(map[int]string),
		parked:     make(map[string][]*parkedPiProc),
	}
}

func (m *piRPCManager) PIDs() []int {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]int, 0, len(m.activePIDs)+len(m.parked))
	for pid := range m.activePIDs {
		if pid > 1 {
			out = append(out, pid)
		}
	}
	for _, list := range m.parked {
		for _, p := range list {
			if p != nil && p.pid > 1 && pidAlive(p.pid) {
				out = append(out, p.pid)
			}
		}
	}
	return out
}

func (m *piRPCManager) ThreadForPID(pid int) string {
	if m == nil || pid <= 1 {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if tid, ok := m.activePIDs[pid]; ok {
		return tid
	}
	for _, list := range m.parked {
		for _, p := range list {
			if p != nil && p.pid == pid {
				return p.threadID
			}
		}
	}
	return ""
}

func (m *piRPCManager) sessionMutex(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if lk, ok := m.sessLocks[key]; ok {
		return lk
	}
	lk := &sync.Mutex{}
	m.sessLocks[key] = lk
	return lk
}

func (m *piRPCManager) ForgetThread(key string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.sessLocks, key)
	parked := m.parked[key]
	delete(m.parked, key)
	m.mu.Unlock()
	for _, p := range parked {
		if p != nil && p.shutdown != nil {
			go p.shutdown()
		}
	}
}

func (m *piRPCManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	var all []*parkedPiProc
	for k, list := range m.parked {
		all = append(all, list...)
		delete(m.parked, k)
	}
	m.mu.Unlock()
	for _, p := range all {
		if p != nil && p.shutdown != nil {
			p.shutdown()
		}
	}
}

func (m *piRPCManager) reapIdleUntethered(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	snapshot := make(map[string][]*parkedPiProc, len(m.parked))
	for k, list := range m.parked {
		snapshot[k] = append([]*parkedPiProc(nil), list...)
	}
	m.mu.Unlock()

	for k, list := range snapshot {
		var keep []*parkedPiProc
		var drop []*parkedPiProc
		for _, p := range list {
			if p == nil || !pidAlive(p.pid) {
				continue
			}
			if m.runner != nil && m.runner.servers != nil && m.runner.servers.IsAgentTethered(ctx, p.pid) {
				keep = append(keep, p)
			} else {
				drop = append(drop, p)
			}
		}
		m.mu.Lock()
		if len(keep) == 0 {
			delete(m.parked, k)
		} else {
			m.parked[k] = keep
		}
		m.mu.Unlock()
		for _, p := range drop {
			if p.shutdown != nil {
				p.shutdown()
			}
		}
	}
}

func (m *piRPCManager) ensureGateExtension() (string, error) {
	m.extMu.Lock()
	defer m.extMu.Unlock()
	if m.extPath != "" {
		if _, err := os.Stat(m.extPath); err == nil {
			return m.extPath, nil
		}
	}
	sum := sha256.Sum256([]byte(piWorkspaceGateExtensionJS))
	name := "repose-workspace-pi-gate-" + hex.EncodeToString(sum[:6]) + ".mjs"
	path := filepath.Join(os.TempDir(), name)
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, []byte(piWorkspaceGateExtensionJS), 0o600); err != nil {
		return "", fmt.Errorf("write pi gate extension: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("install pi gate extension: %w", err)
	}
	m.extPath = path
	return path, nil
}

func writeAtomicModeFile(path string, mode AccessMode) error {
	val := string(mode)
	if val == "" {
		val = string(AccessFull)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(val+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func buildPiRPCImages(atts []AttachmentRef) (images []map[string]any, fallbackFiles []AttachmentRef) {
	imageAtts, fileAtts := splitAttachments(atts)
	fallbackFiles = append(fallbackFiles, fileAtts...)
	for _, img := range imageAtts {
		p := strings.TrimSpace(img.Path)
		if p == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > maxInlineImageBytes {
			fallbackFiles = append(fallbackFiles, img)
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			fallbackFiles = append(fallbackFiles, img)
			continue
		}
		mime := strings.TrimSpace(img.MIME)
		if mime == "" || !strings.HasPrefix(strings.ToLower(mime), "image/") {
			mime = detectImageMIME(p, raw)
		}
		images = append(images, map[string]any{
			"type":     "image",
			"mimeType": mime,
			"data":     base64.StdEncoding.EncodeToString(raw),
		})
	}
	return images, fallbackFiles
}

// RunTurn executes a single Pi turn via `pi --mode rpc --approve -e <gate.mjs>`.
// Returns (result, errPiRPCUnsupported) when the installed `pi` binary does not
// speak RPC so the caller falls back to `pi --mode json`.
func (m *piRPCManager) RunTurn(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) (cliRunResult, error) {
	// Serialize turns on the same Workspace thread so a steered Pi turn never
	// runs concurrently against the same session file while the prior turn exits.
	sessMu := m.sessionMutex(threadKey(machine, threadID))
	sessMu.Lock()
	defer sessMu.Unlock()

	_, compacting := compactCommand(spec.Prompt)
	if compacting && !isSafeSessionID(spec.SessionID) {
		return cliRunResult{ErrMsg: errTooLittleToCompact}, nil
	}

	res, err := m.runTurnOnce(ctx, machine, threadID, turnID, spec)
	if err == nil && res.SessionInvalid && !compacting && spec.SessionID != "" && !res.Cancelled && !res.EmittedText && ctx.Err() == nil {
		retrySpec := spec
		retrySpec.SessionID = ""
		retrySpec.ForkSession = false
		if prior := spec.resolvePriorContext(); prior != "" {
			retrySpec.Prompt, retrySpec.Skills = spec.applyPriorContext(spec.Prompt, prior)
		}
		retryRes, retryErr := m.runTurnOnce(ctx, machine, threadID, turnID, retrySpec)
		if retryErr == nil && retryRes.ErrMsg != "" && retryRes.SessionID == "" {
			retryRes.SessionInvalid = true
		}
		return retryRes, retryErr
	}
	return res, err
}

func (m *piRPCManager) runTurnOnce(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) (cliRunResult, error) {
	var res cliRunResult
	binPath, err := exec.LookPath("pi")
	if err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("pi is not installed on %s", machine)}, nil
	}
	extPath, err := m.ensureGateExtension()
	if err != nil {
		return res, errPiRPCUnsupported
	}

	resume := spec.run.resumed()
	modeFile := filepath.Join(os.TempDir(), fmt.Sprintf("repose-ws-pi-mode-%s-%s.txt", shortRandHex(4), turnID))
	if resume != nil {
		modeFile = resume.note.File // pi reads it by this name
		_ = writeAtomicModeFile(modeFile, spec.AccessMode)
	} else if err := writeAtomicModeFile(modeFile, spec.AccessMode); err != nil {
		return res, errPiRPCUnsupported
	}
	defer func() { _ = os.Remove(modeFile) }()

	args := []string{"--mode", "rpc", "--approve", "-e", extPath}
	if isSafeModelArg(spec.Model) {
		modStr := strings.TrimSpace(spec.Model)
		if prov, mod, ok := strings.Cut(modStr, "/"); ok {
			if isSafeModelArg(prov) && isSafeModelArg(mod) {
				args = append(args, "--provider", prov, "--model", mod)
			}
		} else {
			args = append(args, "--model", modStr)
		}
	}
	if eff := normalizeEffort(spec.Effort); eff != "" {
		args = append(args, "--thinking", string(eff))
	}
	if hint := strings.TrimSpace(spec.SurfaceHint); hint != "" {
		args = append(args, "--append-system-prompt", hint)
	}
	if isSafeSessionID(spec.SessionID) {
		if spec.ForkSession {
			args = append(args, "--fork", spec.SessionID)
		} else {
			args = append(args, "--session", spec.SessionID)
		}
	}

	cmd := exec.Command(binPath, args...)
	cmd.Dir = spec.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := withWorkspaceEnv(os.Environ())
	if m.homeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", m.homeDir)
	}
	env = replaceOrAppendEnv(env, "REPOSE_WORKSPACE_MODE_FILE", modeFile)
	for _, kv := range spec.ExtraEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			env = replaceOrAppendEnv(env, k, v)
		}
	}
	cmd.Env = env

	stderrBuf := &cliStderrBuffer{max: 8192}
	var child *agentIO
	if resume != nil {
		child = resume.io
		if child == nil {
			res.ErrMsg = errHeldLost
			return res, nil
		}
	} else if child, err = m.runner.startAgentIO(AgentPi, cmd, stderrBuf); err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("start pi rpc: %v", err)}, nil
	}
	child.setPin(map[string]any{"agent": AgentPi})
	spec.run.uses(child)
	stdoutR := child.out
	var closeStdoutOnce sync.Once
	closeStdoutR := func() { closeStdoutOnce.Do(func() { _ = stdoutR.Close() }) }
	defer closeStdoutR()

	stdinWriter := &safeStdinWriter{w: child.in}
	pid := child.pid
	if pid > 1 {
		m.mu.Lock()
		m.activePIDs[pid] = threadID
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			delete(m.activePIDs, pid)
			m.mu.Unlock()
		}()
	}
	if spec.OnProcessPID != nil && pid > 1 {
		spec.OnProcessPID(pid)
		defer spec.OnProcessPID(0)
	}

	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = child.wait()
		close(waitDone)
	}()

	stopRead := make(chan struct{})
	var stopReadOnce sync.Once
	closeStopRead := func() { stopReadOnce.Do(func() { close(stopRead) }) }
	defer closeStopRead()

	shutdownChild := func() {
		closeStopRead()
		// Signal child process group BEFORE locking stdinWriter to close stdin
		// so a blocked >64 KiB write(2) on a stalled child wakes with EPIPE
		// immediately instead of deadlocking shutdown.
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-waitDone:
			case <-time.After(piRPCShutdownGrace):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				<-waitDone
			}
		}
		stdinWriter.Close()
	}

	shutdownChildPreservingServers := func() {
		if m.runner == nil || m.runner.servers == nil || pid <= 1 {
			shutdownChild()
			return
		}
		evacCtx := context.Background()
		m.runner.servers.EvacuateForTurn(evacCtx, threadID, pid, spec.WorkDir)
		if m.runner.servers.IsAgentTethered(evacCtx, pid) {
			// A live server's stdout/stderr is still tethered to this pi process
			// (e.g. bare `cmd &` without log redirection). Park pi until the
			// server stops or the thread is marked Done/Deleted (I-2755).
			closeStopRead()
			parkedKey := threadKey(machine, threadID)
			parked := &parkedPiProc{
				pid:      pid,
				threadID: threadID,
				shutdown: func() {
					m.runner.servers.KillAgentPreservingServers(pid, false)
					select {
					case <-waitDone:
					case <-time.After(piRPCShutdownGrace):
					}
					stdinWriter.Close()
				},
			}
			m.mu.Lock()
			m.parked[parkedKey] = append(m.parked[parkedKey], parked)
			m.mu.Unlock()
			go func() {
				ticker := time.NewTicker(30 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-waitDone:
						return
					case <-ticker.C:
						if !m.runner.servers.IsAgentTethered(context.Background(), pid) {
							m.reapIdleUntethered(context.Background())
							return
						}
					}
				}
			}()
			return
		}
		if m.runner.servers.HasEvacuatedServerInPGID(pid) || m.runner.servers.HasEvacuatedServerForThread(evacCtx, threadID) {
			closeStopRead()
			m.runner.servers.KillAgentPreservingServers(pid, false)
			select {
			case <-waitDone:
			case <-time.After(piRPCShutdownGrace):
			}
			stdinWriter.Close()
			return
		}
		// Even if a freshly backgrounded dev server (e.g. `pnpm dev &`) has not
		// bound its port yet at the millisecond the turn ends, closing stdin
		// first lets pi exit cleanly without blasting `-pid` and killing the
		// server during startup (I-2755).
		closeStopRead()
		stdinWriter.Close()
		select {
		case <-waitDone:
			return
		case <-time.After(400 * time.Millisecond):
		}
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			select {
			case <-waitDone:
				return
			case <-time.After(piRPCShutdownGrace):
				_ = syscall.Kill(pid, syscall.SIGKILL)
				<-waitDone
			}
		}
	}

	setMode := func(next AccessMode) { _ = writeAtomicModeFile(modeFile, next) }
	// Register live mode-switch hook so switching YOLO <-> Ask first <-> Plan
	// mid-turn atomically updates the file checked on every Pi tool_call.
	if m.runner != nil {
		m.runner.setActiveModeHook(machine, threadID, turnID, setMode)
		defer m.runner.setActiveModeHook(machine, threadID, turnID, nil)
	}

	// Handshake via get_state to confirm RPC mode and capture sessionId.
	if resume == nil {
		initCmd, _ := json.Marshal(map[string]any{"id": "ws-init", "type": "get_state"})
		if err := stdinWriter.WriteLine(initCmd); err != nil {
			shutdownChild()
			return res, errPiRPCUnsupported
		}
	}

	br := bufio.NewReaderSize(stdoutR, 256<<10)
	linesCh := make(chan []byte, 64)
	readDone := make(chan struct{})
	live := make(chan struct{}) // closed when what a daemon before this one had read is over
	if resume == nil {
		close(live)
	}
	go func() {
		defer close(readDone)
		defer close(linesCh)
		select {
		case <-live:
		case <-stopRead:
			return
		}
		for {
			rawLine, truncated, rerr := readJSONLine(br)
			if !truncated {
				trimmed := bytes.TrimSpace(rawLine)
				if len(trimmed) > 0 && trimmed[0] == '{' {
					cp := append([]byte(nil), trimmed...)
					select {
					case linesCh <- cp:
					case <-stopRead:
						return
					}
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	defer func() {
		closeStopRead()
		// Close stdoutR BEFORE waiting on readDone so an orphaned setsid child
		// holding the write end cannot block readJSONLine and deadlock sessMu.
		closeStdoutR()
		<-readDone
	}()

	initTimer := time.NewTimer(piRPCInitTimeout)
	initOK := resume != nil
	for !initOK {
		select {
		case line, ok := <-linesCh:
			if !ok {
				initTimer.Stop()
				shutdownChild()
				if spec.SessionID != "" {
					errTxt := stderrBuf.String()
					if isStaleSessionError(errTxt) || strings.Contains(strings.ToLower(errTxt), "session") || strings.Contains(strings.ToLower(errTxt), "not found") {
						res.SessionInvalid = true
						res.ErrMsg = conciseCLIError(errTxt, "", waitErr)
						return res, nil
					}
				}
				return res, errPiRPCUnsupported
			}
			var resp struct {
				ID      string `json:"id"`
				Type    string `json:"type"`
				Command string `json:"command"`
				Success bool   `json:"success"`
				Data    struct {
					SessionID   string `json:"sessionId"`
					SessionFile string `json:"sessionFile"`
					AutoCompact *bool  `json:"autoCompactionEnabled"`
					Model       struct {
						ContextWindow int64 `json:"contextWindow"`
					} `json:"model"`
				} `json:"data"`
			}
			if json.Unmarshal(line, &resp) == nil && resp.Type == "response" && resp.ID == "ws-init" {
				if !resp.Success {
					initTimer.Stop()
					shutdownChild()
					return res, errPiRPCUnsupported
				}
				if resp.Data.SessionID != "" {
					res.SessionID = resp.Data.SessionID
					spec.notifySessionID(resp.Data.SessionID)
				}
				rep := contextReport{Window: resp.Data.Model.ContextWindow}
				if resp.Data.AutoCompact != nil && !*resp.Data.AutoCompact {
					rep.AutoCompactAt = -1
				}
				m.runner.reportContext(machine, threadID, turnID, rep)
				initOK = true
			}
		case <-initTimer.C:
			shutdownChild()
			return res, errPiRPCUnsupported
		case <-ctx.Done():
			initTimer.Stop()
			shutdownChild()
			res.Cancelled = true
			return res, nil
		}
	}
	initTimer.Stop()

	// Send the prompt (with inline base64 images when present).
	images, fallbackFiles := buildPiRPCImages(spec.Attachments)
	effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, fallbackFiles, false)
	if strings.TrimSpace(effectivePrompt) == "" && len(images) > 0 {
		effectivePrompt = "Please inspect the attached image."
	}
	promptPayload := map[string]any{
		"id":      "ws-prompt",
		"type":    "prompt",
		"message": effectivePrompt,
	}
	if len(images) > 0 {
		promptPayload["images"] = images
	}
	focus, compacting := compactCommand(spec.Prompt)
	if compacting {
		promptPayload = map[string]any{"id": "ws-prompt", "type": "compact"}
		if focus != "" {
			promptPayload["customInstructions"] = focus
		}
	}
	promptBytes, _ := json.Marshal(promptPayload)
	if resume != nil {
		res.SessionID = resume.note.Session
	} else {
		note := spec.run.note(res.SessionID, 0)
		if note != nil {
			note.File = modeFile
		}
		if err := stdinWriter.writeNoted(child, note, promptBytes); err != nil {
			shutdownChild()
			res.ErrMsg = fmt.Sprintf("send pi prompt: %v", err)
			return res, nil
		}
		spec.run.sent()
	}

	stepsByID := make(map[string]ToolStep)
	stepTurnID := make(map[string]string)
	activeThinkID := ""
	compactErr := ""
	compactAnswered := false
	lineNum := 0
	var uiWG sync.WaitGroup

	var curTurnMu sync.Mutex
	curTurnID := turnID
	getCurTurnID := func() string {
		curTurnMu.Lock()
		defer curTurnMu.Unlock()
		return curTurnID
	}
	stepOwnerTurn := func(stepID string) string {
		if tid := stepTurnID[stepID]; tid != "" {
			return tid
		}
		return getCurTurnID()
	}
	runningSubagents := func() int {
		n := 0
		for _, st := range stepsByID {
			if st.Kind == "subagent" && st.Status == "running" {
				n++
			}
		}
		return n
	}

	if m.runner != nil && !compacting {
		m.runner.setActiveLiveInjector(machine, threadID, turnID, func(in liveMessageInput) error {
			select {
			case <-ctx.Done():
				return context.Canceled
			default:
			}
			steerImgs, steerFallback := buildPiRPCImages(in.Attachments)
			steerMsg := formatPromptWithAttachments(in.Text, in.Mentions, steerFallback, false)
			if strings.TrimSpace(steerMsg) == "" && len(steerImgs) > 0 {
				steerMsg = "Please inspect the attached image."
			}
			steerPayload := map[string]any{
				"type":    "steer",
				"message": steerMsg,
			}
			if len(steerImgs) > 0 {
				steerPayload["images"] = steerImgs
			}
			b, _ := json.Marshal(steerPayload)
			curTurnMu.Lock()
			prevTID := curTurnID
			curTurnID = in.TurnID
			curTurnMu.Unlock()
			if err := stdinWriter.writeNoted(child, spec.run.steerNote(in.TurnID, "", 0), b); err != nil {
				curTurnMu.Lock()
				if curTurnID == in.TurnID {
					curTurnID = prevTID
				}
				curTurnMu.Unlock()
				return err
			}
			return nil
		})
		defer func() {
			m.runner.setActiveLiveInjector(machine, threadID, getCurTurnID(), nil)
		}()
	}

	settled := false
	take := func(line []byte) {
		lineNum++
		var ev struct {
			ID                    string          `json:"id"`
			Type                  string          `json:"type"`
			Command               string          `json:"command"`
			Success               bool            `json:"success"`
			Error                 string          `json:"error"`
			ErrorMessage          string          `json:"errorMessage"`
			Aborted               bool            `json:"aborted"`
			Method                string          `json:"method"`
			Title                 string          `json:"title"`
			ToolCallID            string          `json:"toolCallId"`
			ToolName              string          `json:"toolName"`
			Args                  map[string]any  `json:"args"`
			PartialResult         json.RawMessage `json:"partialResult"`
			Result                json.RawMessage `json:"result"`
			IsError               bool            `json:"isError"`
			AssistantMessageEvent *struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			} `json:"assistantMessageEvent"`
			RawMessage json.RawMessage `json:"message"`
			Data       struct {
				Disposition string `json:"disposition"`
			} `json:"data"`
		}
		if json.Unmarshal(line, &ev) != nil {
			return
		}

		activeTID := getCurTurnID()
		switch ev.Type {
		case "auto_retry_start":
			if isPiBusyError(ev.ErrorMessage) {
				m.runner.showAgentRetry(machine, threadID, activeTID)
			}

		case "compaction_start", "compaction_end":
			compacted, errText := m.runner.notePiCompaction(machine, threadID, activeTID, line)
			if compacted {
				res.ContextTokens = 0 // unknown until the next model call
			}
			if compacting && errText != "" {
				compactErr = errText
			}

		case "response":
			if ev.ID == "ws-prompt" && compacting {
				compactAnswered = true
				if strings.Contains(strings.ToLower(ev.Error), "compaction cancelled") {
					res.Cancelled = true
				} else if !ev.Success {
					res.Limit, _ = piUsageLimit(ev.Error)
					res.ErrMsg = firstNonEmpty(compactErr, ev.Error, compactionErrorText(AgentPi, ""))
				}
				settled = true
			} else if ev.ID == "ws-prompt" && !ev.Success {
				res.ErrMsg = fallbackStr(strings.TrimSpace(ev.Error), "pi prompt rejected")
				settled = true
			} else if ev.ID == "ws-prompt" && ev.Data.Disposition == "handled" {
				settled = true
			}

		case "extension_ui_request":
			reqID := ev.ID
			method := ev.Method
			title := ev.Title
			uiTID := activeTID
			var bodyStr string
			_ = json.Unmarshal(ev.RawMessage, &bodyStr)
			// Handle asynchronously so stdout never stalls while awaiting user approval.
			uiWG.Add(1)
			go func() {
				defer uiWG.Done()
				m.handleExtensionUIRequest(ctx, machine, threadID, uiTID, spec.AccessMode, reqID, method, title, bodyStr, stdinWriter)
			}()

		case "message_update":
			if ev.AssistantMessageEvent == nil {
				return
			}
			switch ev.AssistantMessageEvent.Type {
			case "text_delta":
				if ev.AssistantMessageEvent.Delta != "" {
					res.EmittedText = true
					m.runner.emitDelta(machine, threadID, activeTID, ev.AssistantMessageEvent.Delta)
				}
			case "thinking_start":
				activeThinkID = fmt.Sprintf("step-pi-think-%d", lineNum)
				st := ToolStep{ID: activeThinkID, Kind: "think", Label: "Thinking", Status: "running"}
				stepsByID[activeThinkID] = st
				stepTurnID[activeThinkID] = activeTID
				m.runner.emitStep(machine, threadID, activeTID, st)
			case "thinking_delta":
				if ev.AssistantMessageEvent.Delta != "" {
					if activeThinkID == "" {
						activeThinkID = fmt.Sprintf("step-pi-think-%d", lineNum)
						st := ToolStep{
							ID:     activeThinkID,
							Kind:   "think",
							Label:  "Thinking",
							Output: truncateUTF8(ev.AssistantMessageEvent.Delta, maxToolOutputLen),
							Status: "running",
						}
						stepsByID[activeThinkID] = st
						stepTurnID[activeThinkID] = activeTID
						m.runner.emitStep(machine, threadID, activeTID, st)
					} else {
						st := stepsByID[activeThinkID]
						st.Output = truncateUTF8(st.Output+ev.AssistantMessageEvent.Delta, maxToolOutputLen)
						stepsByID[activeThinkID] = st
						m.runner.emitStepDelta(machine, threadID, stepOwnerTurn(activeThinkID), activeThinkID, ev.AssistantMessageEvent.Delta)
					}
				}
			case "thinking_end":
				if activeThinkID != "" {
					st := stepsByID[activeThinkID]
					st.Label = "Thought"
					st.Status = "ok"
					stepsByID[activeThinkID] = st
					m.runner.emitStep(machine, threadID, stepOwnerTurn(activeThinkID), st)
					activeThinkID = ""
				}
			}

		case "tool_execution_start":
			callID := fallbackStr(ev.ToolCallID, fmt.Sprintf("pi-tool-%d", lineNum))
			st := buildSemanticToolStep(callID, ev.ToolName, ev.Args, "", spec.WorkDir, spec.HomeDir, true)
			stepsByID[callID] = st
			stepTurnID[callID] = activeTID
			if st.Kind == "subagent" && m.runner != nil {
				n := runningSubagents()
				m.runner.setActiveBackgroundWork(machine, threadID, activeTID, n > 0, n)
			}
			m.runner.emitStep(machine, threadID, activeTID, st)

		case "tool_execution_update":
			if st, ok := stepsByID[ev.ToolCallID]; ok {
				if txt := extractPiResultText(ev.PartialResult); txt != "" {
					st.Output = captureToolOutput(txt, maxToolOutputLen)
					stepsByID[ev.ToolCallID] = st
					m.runner.emitStep(machine, threadID, stepOwnerTurn(ev.ToolCallID), st)
				}
			}

		case "tool_execution_end":
			if st, ok := stepsByID[ev.ToolCallID]; ok {
				if txt := extractPiResultText(ev.Result); txt != "" {
					st.Output = captureToolOutput(txt, maxToolOutputLen)
				}
				if ev.IsError {
					st.Status = "error"
				} else {
					st.Status = "ok"
				}
				if st.Kind == "subagent" {
					st.SubagentStatus = st.Status
				}
				stepsByID[ev.ToolCallID] = st
				if st.Kind == "subagent" && m.runner != nil {
					n := runningSubagents()
					m.runner.setActiveBackgroundWork(machine, threadID, activeTID, n > 0, n)
				}
				m.runner.emitStep(machine, threadID, stepOwnerTurn(ev.ToolCallID), st)
			}

		case "message_end":
			var msgObj struct {
				StopReason   string   `json:"stopReason"`
				ErrorMessage string   `json:"errorMessage"`
				Usage        *piUsage `json:"usage"`
			}
			if json.Unmarshal(ev.RawMessage, &msgObj) == nil {
				if msgObj.Usage != nil {
					if c := msgObj.Usage.contextSize(); c > 0 {
						res.ContextTokens = c
						m.runner.reportContext(machine, threadID, activeTID, contextReport{Tokens: c})
					}
					res.OutputTokens += msgObj.Usage.Output
				}
				if msgObj.StopReason != "" && msgObj.StopReason != "error" {
					res.ErrMsg, res.Limit = "", nil // pi tried again and it worked
				}
				if msgObj.StopReason == "error" && strings.TrimSpace(msgObj.ErrorMessage) != "" && res.ErrMsg == "" {
					res.ErrMsg = strings.TrimSpace(msgObj.ErrorMessage)
					if limit, said := piUsageLimit(msgObj.ErrorMessage); limit != nil {
						res.Limit, res.ErrMsg = limit, firstNonEmpty(said, res.ErrMsg)
					}
				}
			}

		case "agent_settled":
			if ev.Aborted {
				res.Cancelled = true
			}
			settled = true
		}
	}
	if resume != nil {
		resume.await(heldHooks{
			line: func(line []byte) {
				if line = bytes.TrimSpace(line); len(line) > 0 && line[0] == '{' && !settled {
					take(line)
				}
			},
			steer: func(n *heldNote) { curTurnMu.Lock(); curTurnID = n.Turn; curTurnMu.Unlock() },
			mode:  setMode,
		})
		close(live)
	}

	// Consume Pi RPC events until agent_settled or cancellation.
	gone := false // it ended first
	for !settled {
		select {
		case <-ctx.Done():
			abortBytes, _ := json.Marshal(map[string]any{"type": "abort"})
			_ = stdinWriter.WriteLine(abortBytes)
			// Wait briefly for Pi to flush its session file and emit agent_settled
			// before terminating the process.
			abortTimer := time.NewTimer(2500 * time.Millisecond)
		abortWait:
			for {
				select {
				case line, ok := <-linesCh:
					if !ok {
						break abortWait
					}
					var aev struct {
						Type string `json:"type"`
						ID   string `json:"id"`
					}
					// A compaction ends with its own response and never settles.
					if json.Unmarshal(line, &aev) == nil && (aev.Type == "agent_settled" || (compacting && aev.ID == "ws-prompt")) {
						break abortWait
					}
				case <-abortTimer.C:
					break abortWait
				}
			}
			abortTimer.Stop()
			shutdownChild()
			uiWG.Wait()
			finalizeRunningStepsByTurn(m.runner, machine, threadID, getCurTurnID(), stepsByID, stepTurnID, true)
			res.Cancelled = true
			return res, nil

		case line, ok := <-linesCh:
			if !ok {
				settled, gone = true, true
				break
			}
			take(line)
		}
	}

	if m.runner != nil {
		m.runner.setActiveLiveInjector(machine, threadID, getCurTurnID(), nil)
		m.runner.setActiveBackgroundWork(machine, threadID, getCurTurnID(), false, 0)
	}
	shutdownChildPreservingServers()
	uiWG.Wait()
	if waitErr != nil && res.ErrMsg == "" && !res.Cancelled {
		// Pi may exit non-zero only if it crashed before settling.
		if s := strings.TrimSpace(stderrBuf.String()); s != "" {
			res.ErrMsg = conciseCLIError(s, "", waitErr)
		}
	}
	if gone && res.ErrMsg == "" && !res.Cancelled {
		res.ErrMsg = errHeldLost // half an answer must not look like a whole one
	}
	if res.ErrMsg != "" && !res.Cancelled && isStaleSessionError(res.ErrMsg) {
		res.SessionInvalid = true
	}
	if compacting && !compactAnswered {
		// pi went away before it said how the compaction ended.
		res.ErrMsg = compactionErrorText(AgentPi, res.ErrMsg)
	}
	finalizeRunningStepsByTurn(m.runner, machine, threadID, getCurTurnID(), stepsByID, stepTurnID, res.ErrMsg != "")
	return res, nil
}

func (m *piRPCManager) handleExtensionUIRequest(
	ctx context.Context,
	machine, threadID, turnID string,
	fallbackAccess AccessMode,
	reqID, method, title, body string,
	stdinWriter *safeStdinWriter,
) {
	// Only dialog methods expect a response; fire-and-forget notifications do not.
	switch method {
	case "confirm", "select", "input", "editor":
	default:
		return
	}

	if method == "confirm" && title == "repose:tool_approval" {
		liveAccess := fallbackAccess
		if m.runner != nil {
			liveAccess = m.runner.currentAccessMode(machine, threadID, fallbackAccess)
		}
		if liveAccess == AccessFull {
			resp, _ := json.Marshal(map[string]any{"type": "extension_ui_response", "id": reqID, "confirmed": true})
			_ = stdinWriter.WriteLine(resp)
			return
		}
		if liveAccess == AccessPlan {
			resp, _ := json.Marshal(map[string]any{"type": "extension_ui_response", "id": reqID, "confirmed": false})
			_ = stdinWriter.WriteLine(resp)
			return
		}

		var payload struct {
			Tool  string          `json:"tool"`
			Input json.RawMessage `json:"input"`
		}
		_ = json.Unmarshal([]byte(body), &payload)
		toolName := fallbackStr(strings.TrimSpace(payload.Tool), "tool")
		dec, cancelled := m.runner.requestToolExecApproval(
			ctx, machine, threadID, turnID,
			"pi-"+lineKey([]byte(threadID))+"-"+reqID,
			toolName, payload.Input, "Allow "+toolName,
		)
		if cancelled {
			resp, _ := json.Marshal(map[string]any{"type": "extension_ui_response", "id": reqID, "cancelled": true})
			_ = stdinWriter.WriteLine(resp)
			return
		}
		resp, _ := json.Marshal(map[string]any{"type": "extension_ui_response", "id": reqID, "confirmed": dec.Allow})
		_ = stdinWriter.WriteLine(resp)
		return
	}

	// Unrecognized dialog from a third-party extension: cancel cleanly so Pi never hangs.
	resp, _ := json.Marshal(map[string]any{"type": "extension_ui_response", "id": reqID, "cancelled": true})
	_ = stdinWriter.WriteLine(resp)
}
