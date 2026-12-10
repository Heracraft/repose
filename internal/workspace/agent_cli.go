package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

const maxInlineImageBytes = 20 << 20

type cliRunSpec struct {
	Agent       AgentKind
	Model       string
	Effort      EffortLevel
	AccessMode  AccessMode
	WorkDir     string
	HomeDir     string
	SessionID   string
	ForkSession bool
	Prompt      string
	Mentions    []string
	Attachments []AttachmentRef
}

type cliInvocation struct {
	Bin           string
	Args          []string
	StdinPayload  []byte
	KeepStdinOpen bool
	Protocol      string
}

type cliRunResult struct {
	SessionID     string
	ContextTokens int64
	OutputTokens  int64
	ErrMsg        string
	Cancelled     bool
}

type cliStderrBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *cliStderrBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = c.buf.Write(p[:rem])
		} else {
			_, _ = c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cliStderrBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

type safeStdinWriter struct {
	mu     sync.Mutex
	w      io.WriteCloser
	closed bool
}

func (s *safeStdinWriter) WriteLine(data []byte) error {
	if s == nil || s.w == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return io.ErrClosedPipe
	}
	if _, err := s.w.Write(data); err != nil {
		return err
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		if _, err := s.w.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

func (s *safeStdinWriter) Close() {
	if s == nil || s.w == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		_ = s.w.Close()
	}
}

func formatPromptWithMentions(prompt string, mentions []string) string {
	if len(mentions) == 0 {
		return prompt
	}
	seen := make(map[string]bool, len(mentions))
	cleaned := make([]string, 0, len(mentions))
	for _, m := range mentions {
		m = strings.TrimSpace(strings.TrimPrefix(m, "@"))
		if m != "" && !seen[m] {
			seen[m] = true
			cleaned = append(cleaned, m)
		}
	}
	if len(cleaned) == 0 {
		return prompt
	}
	return fmt.Sprintf("Referenced files:\n- %s\n\n%s", strings.Join(cleaned, "\n- "), prompt)
}

func isImageAttachment(att AttachmentRef) bool {
	if mime := strings.ToLower(strings.TrimSpace(att.MIME)); mime != "" {
		return isSafeRasterImageMIME(mime)
	}
	if att.IsImage || strings.EqualFold(att.Kind, "image") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(firstNonEmpty(att.Path, att.Name)))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

func splitAttachments(atts []AttachmentRef) (images []AttachmentRef, files []AttachmentRef) {
	for _, a := range atts {
		if strings.TrimSpace(a.Path) == "" {
			continue
		}
		if isImageAttachment(a) {
			images = append(images, a)
		} else {
			files = append(files, a)
		}
	}
	return images, files
}

func formatPromptWithAttachments(prompt string, mentions []string, atts []AttachmentRef, geminiAtSyntax bool) string {
	base := formatPromptWithMentions(prompt, mentions)
	var paths []string
	seen := make(map[string]bool, len(atts))
	for _, a := range atts {
		p := strings.TrimSpace(a.Path)
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return base
	}
	if strings.TrimSpace(base) == "" {
		base = "Please inspect the attached files."
	}
	if geminiAtSyntax {
		var refs []string
		for _, p := range paths {
			refs = append(refs, "@"+p)
		}
		return strings.Join(refs, "\n") + "\n\n" + base
	}
	return fmt.Sprintf("Attached files:\n- %s\n\n%s", strings.Join(paths, "\n- "), base)
}

func buildClaudeStreamInputMessage(prompt string, imageAtts []AttachmentRef) []byte {
	if strings.TrimSpace(prompt) == "" && len(imageAtts) > 0 {
		prompt = "Please inspect the attached image."
	}
	blocks := make([]map[string]any, 0, 1+len(imageAtts))
	var fallbackPaths []string

	for _, img := range imageAtts {
		p := strings.TrimSpace(img.Path)
		if p == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > maxInlineImageBytes {
			fallbackPaths = append(fallbackPaths, p)
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			fallbackPaths = append(fallbackPaths, p)
			continue
		}
		mime := strings.TrimSpace(img.MIME)
		if mime == "" || !strings.HasPrefix(strings.ToLower(mime), "image/") {
			mime = detectImageMIME(p, raw)
		}
		blocks = append(blocks, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mime,
				"data":       base64.StdEncoding.EncodeToString(raw),
			},
		})
	}

	if len(fallbackPaths) > 0 {
		prompt = fmt.Sprintf("Attached files:\n- %s\n\n%s", strings.Join(fallbackPaths, "\n- "), prompt)
	}
	blocks = append([]map[string]any{{"type": "text", "text": prompt}}, blocks...)

	envelope := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": blocks,
		},
	}
	b, _ := json.Marshal(envelope)
	return b
}

func detectImageMIME(path string, raw []byte) string {
	if len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
		return "image/webp"
	}
	ct := normalizeMIMEType(http.DetectContentType(raw))
	if isSafeRasterImageMIME(ct) {
		return ct
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return "image/png"
}

func isSafeSessionID(sessionID string) bool {
	if sessionID == "" || len(sessionID) > 128 || strings.HasPrefix(sessionID, "-") {
		return false
	}
	for _, r := range sessionID {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != ':' && r != '-' {
			return false
		}
	}
	return true
}

func attachmentIncludeDirs(atts []AttachmentRef) []string {
	seen := make(map[string]bool, len(atts))
	dirs := make([]string, 0, len(atts))
	for _, att := range atts {
		p := strings.TrimSpace(att.Path)
		if p == "" {
			continue
		}
		dir := filepath.Dir(filepath.Clean(p))
		if dir == "" || dir == "." || seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs
}

func isSafeModelArg(model string) bool {
	m := strings.TrimSpace(model)
	if m == "" || len(m) > 128 || strings.HasPrefix(m, "-") {
		return false
	}
	for _, r := range m {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' && r != '/' && r != ':' && r != '#' && r != '~' && r != '@' {
			return false
		}
	}
	return true
}

// buildAgentCommand is preserved for backward compatibility with existing command-arg unit tests.
func buildAgentCommand(spec cliRunSpec) (string, []string) {
	effectivePrompt := formatPromptWithMentions(spec.Prompt, spec.Mentions)
	agent := spec.Agent
	if agent == "" {
		agent = AgentClaude
	}

	switch agent {
	case AgentClaude:
		args := []string{"-p", "--output-format", "stream-json", "--verbose"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "--model", strings.TrimSpace(spec.Model))
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--resume", spec.SessionID)
			if spec.ForkSession {
				args = append(args, "--fork-session")
			}
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--permission-mode", "plan")
		case AccessFull:
			args = append(args, "--permission-mode", "bypassPermissions")
		}
		if strings.HasPrefix(effectivePrompt, "-") {
			args = append(args, "--")
		}
		args = append(args, effectivePrompt)
		return "claude", args

	case AgentAgy:
		args := []string{"--disable-slash-commands"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "--model", strings.TrimSpace(spec.Model))
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--mode", "plan")
		case AccessFull:
			args = append(args, "--mode", "auto")
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--conversation", spec.SessionID)
		}
		args = append(args, "-p", effectivePrompt)
		return "agy", args

	case AgentCodex:
		args := []string{"exec"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "-m", strings.TrimSpace(spec.Model))
		}
		if spec.AccessMode == AccessFull {
			args = append(args, "--full-auto")
		}
		args = append(args, effectivePrompt)
		return "codex", args

	case AgentGemini:
		args := make([]string, 0, 6)
		if isSafeModelArg(spec.Model) {
			args = append(args, "-m", strings.TrimSpace(spec.Model))
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--approval-mode", "plan")
		case AccessFull:
			args = append(args, "--approval-mode", "yolo")
		}
		args = append(args, "-p", effectivePrompt)
		return "gemini", args

	case AgentOpenCode:
		args := []string{"run"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "-m", strings.TrimSpace(spec.Model))
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--session", spec.SessionID)
		}
		if spec.AccessMode == AccessFull {
			args = append(args, "--auto")
		}
		args = append(args, effectivePrompt)
		return "opencode", args

	case AgentPi:
		args := []string{"-p"}
		if isSafeModelArg(spec.Model) {
			m := strings.TrimSpace(spec.Model)
			if prov, mod, ok := strings.Cut(m, "/"); ok {
				if isSafeModelArg(prov) && isSafeModelArg(mod) {
					args = append(args, "--provider", prov, "--model", mod)
				}
			} else {
				args = append(args, "--model", m)
			}
		}
		args = append(args, effectivePrompt)
		return "pi", args

	default:
		return string(agent), []string{"-p", effectivePrompt}
	}
}

// buildStructuredAgentCommand builds the exact verified structured-streaming
// invocation for all 6 CLIs (including effort, multi-turn resume, attachments,
// and Claude's interactive stdio permission control protocol).
func buildStructuredAgentCommand(spec cliRunSpec) cliInvocation {
	agent := spec.Agent
	if agent == "" {
		agent = AgentClaude
	}
	effort := normalizeEffort(spec.Effort)

	switch agent {
	case AgentClaude:
		imageAtts, fileAtts := splitAttachments(spec.Attachments)
		effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, fileAtts, false)
		useStreamInput := spec.AccessMode == AccessSupervised || len(imageAtts) > 0

		args := []string{"-p"}
		if useStreamInput {
			args = append(args, "--input-format", "stream-json")
		}
		args = append(args, "--output-format", "stream-json", "--verbose")
		if isSafeModelArg(spec.Model) {
			args = append(args, "--model", strings.TrimSpace(spec.Model))
		}
		if effort != "" {
			args = append(args, "--effort", string(effort))
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--resume", spec.SessionID)
			if spec.ForkSession {
				args = append(args, "--fork-session")
			}
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--permission-mode", "plan")
		case AccessFull:
			args = append(args, "--permission-mode", "bypassPermissions")
		case AccessSupervised:
			args = append(args, "--permission-prompt-tool", "stdio", "--permission-mode", "manual")
		}

		if useStreamInput {
			return cliInvocation{
				Bin:           "claude",
				Args:          args,
				StdinPayload:  buildClaudeStreamInputMessage(effectivePrompt, imageAtts),
				KeepStdinOpen: spec.AccessMode == AccessSupervised,
				Protocol:      "claude",
			}
		}
		args = append(args, "--", effectivePrompt)
		return cliInvocation{
			Bin:      "claude",
			Args:     args,
			Protocol: "claude",
		}

	case AgentCodex:
		imageAtts, fileAtts := splitAttachments(spec.Attachments)
		effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, fileAtts, false)
		if strings.TrimSpace(effectivePrompt) == "" && len(imageAtts) > 0 {
			effectivePrompt = "Please inspect the attached image."
		}
		hasSession := isSafeSessionID(spec.SessionID)
		var args []string
		if hasSession {
			if spec.ForkSession {
				args = []string{"exec", "fork", "--json"}
			} else {
				args = []string{"exec", "resume", "--json"}
			}
		} else {
			args = []string{"exec", "--json"}
		}
		if isSafeModelArg(spec.Model) {
			args = append(args, "-m", strings.TrimSpace(spec.Model))
		}
		if effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+string(effort))
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "-c", `sandbox_mode="read-only"`)
		case AccessFull:
			args = append(args, "-c", `sandbox_mode="workspace-write"`, "-c", `approval_policy="never"`)
		}
		for _, img := range imageAtts {
			args = append(args, "-i", img.Path)
		}
		if hasSession {
			args = append(args, "--", spec.SessionID, effectivePrompt)
		} else {
			args = append(args, "--", effectivePrompt)
		}
		return cliInvocation{
			Bin:      "codex",
			Args:     args,
			Protocol: "codex",
		}

	case AgentAgy:
		effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, spec.Attachments, false)
		args := []string{"--disable-slash-commands", "--output-format", "stream-json"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "--model", strings.TrimSpace(spec.Model))
		}
		if effort != "" {
			args = append(args, "--effort", string(effort))
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--mode", "plan")
		case AccessFull:
			args = append(args, "--mode", "auto")
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--resume", spec.SessionID)
		}
		args = append(args, "-p="+effectivePrompt)
		return cliInvocation{
			Bin:      "agy",
			Args:     args,
			Protocol: "agy",
		}

	case AgentGemini:
		effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, spec.Attachments, true)
		args := []string{"-o", "stream-json"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "-m", strings.TrimSpace(spec.Model))
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--resume", spec.SessionID)
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--approval-mode", "plan")
		case AccessFull:
			args = append(args, "--approval-mode", "yolo")
		}
		for _, dir := range attachmentIncludeDirs(spec.Attachments) {
			args = append(args, "--include-directories", dir)
		}
		args = append(args, "-p="+effectivePrompt)
		return cliInvocation{
			Bin:      "gemini",
			Args:     args,
			Protocol: "gemini",
		}

	case AgentOpenCode:
		effectivePrompt := formatPromptWithMentions(spec.Prompt, spec.Mentions)
		if strings.TrimSpace(effectivePrompt) == "" && len(spec.Attachments) > 0 {
			effectivePrompt = "Please inspect the attached files."
		}
		args := []string{"run", "--format", "json", "--thinking"}
		if isSafeModelArg(spec.Model) {
			args = append(args, "-m", strings.TrimSpace(spec.Model))
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "-s", spec.SessionID)
			if spec.ForkSession {
				args = append(args, "--fork")
			}
		}
		if spec.AccessMode == AccessFull {
			args = append(args, "--auto")
		}
		for _, att := range spec.Attachments {
			if p := strings.TrimSpace(att.Path); p != "" {
				args = append(args, "-f", p)
			}
		}
		args = append(args, "--", effectivePrompt)
		return cliInvocation{
			Bin:      "opencode",
			Args:     args,
			Protocol: "opencode",
		}

	case AgentPi:
		effectivePrompt := formatPromptWithMentions(spec.Prompt, spec.Mentions)
		if strings.TrimSpace(effectivePrompt) == "" && len(spec.Attachments) > 0 {
			effectivePrompt = "Please inspect the attached files."
		}
		args := []string{"--mode", "json"}
		if isSafeModelArg(spec.Model) {
			m := strings.TrimSpace(spec.Model)
			if prov, mod, ok := strings.Cut(m, "/"); ok {
				if isSafeModelArg(prov) && isSafeModelArg(mod) {
					args = append(args, "--provider", prov, "--model", mod)
				}
			} else {
				args = append(args, "--model", m)
			}
		}
		if effort != "" {
			args = append(args, "--thinking", string(effort))
		}
		if isSafeSessionID(spec.SessionID) {
			if spec.ForkSession {
				args = append(args, "--fork", spec.SessionID)
			} else {
				args = append(args, "--session", spec.SessionID)
			}
		}
		args = append(args, "--")
		for _, att := range spec.Attachments {
			if p := strings.TrimSpace(att.Path); p != "" {
				args = append(args, "@"+p)
			}
		}
		args = append(args, effectivePrompt)
		return cliInvocation{
			Bin:      "pi",
			Args:     args,
			Protocol: "pi",
		}

	default:
		effectivePrompt := formatPromptWithMentions(spec.Prompt, spec.Mentions)
		return cliInvocation{
			Bin:      string(agent),
			Args:     []string{"-p", effectivePrompt},
			Protocol: "plain",
		}
	}
}

func (r *ThreadRunner) runLocalAgentCLI(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) cliRunResult {
	inv := buildStructuredAgentCommand(spec)
	binPath, err := exec.LookPath(inv.Bin)
	if err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("%s is not installed on %s", inv.Bin, machine)}
	}

	cmd := exec.Command(binPath, inv.Args...)
	cmd.Dir = spec.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Use an explicit os.Pipe for stdout so cmd.Wait() can reap the subprocess
	// concurrently without closing stdoutR before buffered output is drained.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("failed to open %s output: %v", inv.Bin, err)}
	}
	cmd.Stdout = stdoutW

	var stdinWriter *safeStdinWriter
	if len(inv.StdinPayload) > 0 || inv.KeepStdinOpen {
		stdinPipe, perr := cmd.StdinPipe()
		if perr != nil {
			_ = stdoutR.Close()
			_ = stdoutW.Close()
			return cliRunResult{ErrMsg: fmt.Sprintf("failed to open %s stdin: %v", inv.Bin, perr)}
		}
		stdinWriter = &safeStdinWriter{w: stdinPipe}
	}
	stderrBuf := &cliStderrBuffer{max: 8192}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return cliRunResult{ErrMsg: fmt.Sprintf("failed to start %s: %v", inv.Bin, err)}
	}
	// Close parent's copy of write end so stdoutR observes EOF when child exits.
	_ = stdoutW.Close()
	defer func() { _ = stdoutR.Close() }()

	initWriteDone := make(chan struct{})
	if stdinWriter != nil {
		go func() {
			defer close(initWriteDone)
			if len(inv.StdinPayload) > 0 {
				_ = stdinWriter.WriteLine(inv.StdinPayload)
			}
			if !inv.KeepStdinOpen {
				stdinWriter.Close()
			}
		}()
	} else {
		close(initWriteDone)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	var procMu sync.Mutex
	procExited := false
	waitDone := make(chan struct{})
	waitCh := make(chan error, 1)

	// Reap the subprocess immediately on exit and cancel runCtx so any blocked
	// mid-turn tool_exec approval unblocks immediately with zero zombie process.
	go func() {
		werr := cmd.Wait()
		procMu.Lock()
		procExited = true
		procMu.Unlock()
		close(waitDone)
		waitCh <- werr
		cancelRun()
	}()

	go func() {
		select {
		case <-ctx.Done():
			if stdinWriter != nil {
				stdinWriter.Close()
			}
			procMu.Lock()
			if !procExited && pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			procMu.Unlock()
		case <-waitDone:
		}
	}()

	var res cliRunResult
	switch inv.Protocol {
	case "claude":
		res = r.consumeClaudeStreamJSON(runCtx, stdoutR, stdinWriter, initWriteDone, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	case "codex":
		res = r.consumeCodexStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	case "agy":
		res = r.consumeAgyStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	case "gemini":
		res = r.consumeGeminiStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	case "opencode":
		res = r.consumeOpenCodeStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	case "pi":
		res = r.consumePiStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	default:
		r.consumePlainTextStream(stdoutR, machine, threadID, turnID)
	}

	if stdinWriter != nil {
		stdinWriter.Close()
	}
	waitErr := <-waitCh

	if ctx.Err() != nil {
		res.Cancelled = true
		return res
	}
	if waitErr != nil {
		errMsg := conciseCLIError(stderrBuf.String(), res.ErrMsg, waitErr)
		res.ErrMsg = errMsg
	}
	return res
}

// ---------- Claude Code Stream JSON Consumer (with Thinking, Subagents & Mid-Turn Control Approvals) ----------

type claudeControlRequest struct {
	Subtype     string          `json:"subtype"`
	ToolName    string          `json:"tool_name"`
	DisplayName string          `json:"display_name"`
	Input       json.RawMessage `json:"input"`
	Description string          `json:"description"`
	BlockedPath string          `json:"blocked_path"`
	ToolUseID   string          `json:"tool_use_id"`
}

func (r *ThreadRunner) consumeClaudeStreamJSON(
	ctx context.Context,
	stdout io.Reader,
	stdinWriter *safeStdinWriter,
	initWriteDone <-chan struct{},
	machine, threadID, turnID, workDir, homeDir string,
) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)

	stepsByID := make(map[string]ToolStep)
	substepParent := make(map[string]string) // child callID -> parent callID
	substepsByID := make(map[string]ToolStep)
	msgOut := make(map[string]int64)
	msgCtx := make(map[string]int64)
	lastMsg := ""
	emittedText := false
	emittedFallback := false
	lineNum := 0

	// Active partial-message tracking for --include-partial-messages streams.
	activeBlockType := ""
	activeThinkID := ""
	currentStreamMsgID := ""
	streamedTextForMsg := false
	streamedThinkForMsg := false
	streamedTextByMsgID := make(map[string]bool)
	streamedThinkByMsgID := make(map[string]bool)

	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 {
			lineNum++
			var ev struct {
				Type            string          `json:"type"`
				Subtype         string          `json:"subtype"`
				SessionID       string          `json:"session_id"`
				ParentToolUseID string          `json:"parent_tool_use_id"`
				RequestID       string          `json:"request_id"`
				Request         json.RawMessage `json:"request"`
				IsError         bool            `json:"is_error"`
				Result          string          `json:"result"`
				Error           string          `json:"error"`
				Usage           *claudeUsage    `json:"usage"`
				Message         json.RawMessage `json:"message"`
				Event           json.RawMessage `json:"event"`
			}
			if line[0] != '{' {
				// Graceful non-JSON fallback so plain-text output is never dropped.
				chunk := string(rawLine)
				if emittedFallback || emittedText {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, turnID, chunk)
				emittedFallback = true
				emittedText = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
				// Never dump raw JSON objects into chat markdown.
				goto nextLine
			}
			if ev.SessionID != "" {
				res.SessionID = ev.SessionID
			}

			switch ev.Type {
			case "stream_event":
				var se struct {
					Type    string `json:"type"`
					Index   int    `json:"index"`
					Message *struct {
						ID string `json:"id"`
					} `json:"message"`
					ContentBlock struct {
						Type string `json:"type"`
					} `json:"content_block"`
					Delta struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						Thinking string `json:"thinking"`
					} `json:"delta"`
				}
				if json.Unmarshal(ev.Event, &se) == nil {
					switch se.Type {
					case "message_start":
						currentStreamMsgID = ""
						if se.Message != nil {
							currentStreamMsgID = se.Message.ID
						}
						streamedTextForMsg = false
						streamedThinkForMsg = false
					case "content_block_start":
						activeBlockType = se.ContentBlock.Type
						if activeBlockType == "thinking" {
							activeThinkID = fmt.Sprintf("step-think-%d", lineNum)
							st := ToolStep{
								ID:     activeThinkID,
								Kind:   "think",
								Label:  "Thinking",
								Status: "running",
							}
							stepsByID[activeThinkID] = st
							r.emitStep(machine, threadID, turnID, st)
							streamedThinkForMsg = true
							if currentStreamMsgID != "" {
								streamedThinkByMsgID[currentStreamMsgID] = true
							}
						}
					case "content_block_delta":
						switch se.Delta.Type {
						case "thinking_delta":
							if se.Delta.Thinking != "" && activeThinkID != "" {
								st := stepsByID[activeThinkID]
								st.Output = truncateUTF8(st.Output+se.Delta.Thinking, maxToolOutputLen)
								stepsByID[activeThinkID] = st
								r.emitStepDelta(machine, threadID, turnID, activeThinkID, se.Delta.Thinking)
								streamedThinkForMsg = true
								if currentStreamMsgID != "" {
									streamedThinkByMsgID[currentStreamMsgID] = true
								}
							}
						case "text_delta":
							if se.Delta.Text != "" {
								r.emitDelta(machine, threadID, turnID, se.Delta.Text)
								emittedText = true
								streamedTextForMsg = true
								if currentStreamMsgID != "" {
									streamedTextByMsgID[currentStreamMsgID] = true
								}
							}
						}
					case "content_block_stop":
						if activeBlockType == "thinking" && activeThinkID != "" {
							st := stepsByID[activeThinkID]
							st.Label = "Thought"
							st.Status = "ok"
							stepsByID[activeThinkID] = st
							r.emitStep(machine, threadID, turnID, st)
							activeThinkID = ""
						}
						activeBlockType = ""
					}
				}

			case "control_request":
				var creq claudeControlRequest
				if json.Unmarshal(ev.Request, &creq) == nil && creq.Subtype == "can_use_tool" && ev.RequestID != "" {
					select {
					case <-initWriteDone:
					case <-ctx.Done():
						finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, true)
						return res
					}
					if aborted := r.handleClaudeToolApproval(ctx, machine, threadID, turnID, ev.RequestID, creq, stdinWriter); aborted {
						finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, true)
						return res
					}
				}

			case "assistant":
				var msg claudeAssistantMsg
				if json.Unmarshal(ev.Message, &msg) != nil {
					goto nextLine
				}
				// If this assistant event belongs to a subagent, attach its steps under the parent subagent step.
				if ev.ParentToolUseID != "" {
					if parent, hasParent := stepsByID[ev.ParentToolUseID]; hasParent {
						for bi, b := range msg.Content {
							switch b.Type {
							case "thinking":
								if thought := strings.TrimSpace(b.Thinking); thought != "" {
									child := ToolStep{
										ID:     fmt.Sprintf("step-subthink-%d-%d", lineNum, bi),
										Kind:   "think",
										Label:  "Thought",
										Output: truncateUTF8(thought, maxToolOutputLen),
										Status: "ok",
									}
									if _, ok := appendSubstepCapped(&parent, child); ok {
										stepsByID[ev.ParentToolUseID] = parent
										r.emitSubstep(machine, threadID, turnID, parent.ID, child)
									}
								}
							case "tool_use":
								callID := fallbackStr(b.ID, fmt.Sprintf("subcall-%d-%d", lineNum, bi))
								var inputMap map[string]any
								_ = json.Unmarshal(b.Input, &inputMap)
								child := buildSemanticToolStep(callID, b.Name, inputMap, string(b.Input), workDir, homeDir, true)
								if _, ok := appendSubstepCapped(&parent, child); ok {
									stepsByID[ev.ParentToolUseID] = parent
									substepParent[callID] = ev.ParentToolUseID
									substepsByID[callID] = child
									r.emitSubstep(machine, threadID, turnID, parent.ID, child)
								}
							}
						}
						goto nextLine
					}
				}

				msgKey := fallbackStr(msg.ID, fmt.Sprintf("stream-%d", lineNum))
				if ctxTok := msg.Usage.contextTotal(); ctxTok > 0 {
					if ctxTok > msgCtx[msgKey] {
						msgCtx[msgKey] = ctxTok
					}
					lastMsg = msgKey
					res.ContextTokens = msgCtx[msgKey]
				}
				if msg.Usage.OutputTokens > msgOut[msgKey] {
					msgOut[msgKey] = msg.Usage.OutputTokens
				}

				skipStreamedThink := streamedThinkForMsg || (msg.ID != "" && streamedThinkByMsgID[msg.ID])
				skipStreamedText := streamedTextForMsg || (msg.ID != "" && streamedTextByMsgID[msg.ID])

				for bi, b := range msg.Content {
					switch b.Type {
					case "thinking":
						if skipStreamedThink {
							continue
						}
						if thought := strings.TrimSpace(b.Thinking); thought != "" {
							thinkID := fmt.Sprintf("step-think-%d-%d", lineNum, bi)
							st := ToolStep{
								ID:     thinkID,
								Kind:   "think",
								Label:  "Thought",
								Output: truncateUTF8(thought, maxToolOutputLen),
								Status: "ok",
							}
							stepsByID[thinkID] = st
							r.emitStep(machine, threadID, turnID, st)
							if msg.ID != "" {
								streamedThinkByMsgID[msg.ID] = true
							}
						}

					case "tool_use":
						callID := fallbackStr(b.ID, fmt.Sprintf("call-%d-%d", lineNum, bi))
						var inputMap map[string]any
						_ = json.Unmarshal(b.Input, &inputMap)
						step := buildSemanticToolStep(callID, b.Name, inputMap, string(b.Input), workDir, homeDir, true)
						stepsByID[callID] = step
						r.emitStep(machine, threadID, turnID, step)

					case "text":
						if skipStreamedText {
							continue
						}
						txt := b.Text
						if isPlaceholderAssistantText(txt) {
							continue
						}
						if emittedText && !strings.HasPrefix(txt, "\n") {
							r.emitDelta(machine, threadID, turnID, "\n\n"+txt)
						} else {
							r.emitDelta(machine, threadID, turnID, txt)
						}
						emittedText = true
						if msg.ID != "" {
							streamedTextByMsgID[msg.ID] = true
						}
					}
				}
				streamedTextForMsg = false
				streamedThinkForMsg = false

			case "user":
				var msg struct {
					Content json.RawMessage `json:"content"`
				}
				if json.Unmarshal(ev.Message, &msg) != nil || len(msg.Content) == 0 || msg.Content[0] != '[' {
					goto nextLine
				}
				var blocks []claudeContentBlock
				if json.Unmarshal(msg.Content, &blocks) != nil {
					goto nextLine
				}
				for _, b := range blocks {
					if b.Type != "tool_result" {
						continue
					}
					if parentID, isSub := substepParent[b.ToolUseID]; isSub {
						if child, ok := substepsByID[b.ToolUseID]; ok {
							child.Output = truncateUTF8(extractToolResultText(b.Content), maxToolOutputLen)
							if b.IsError {
								child.Status = "error"
							} else {
								child.Status = "ok"
							}
							substepsByID[b.ToolUseID] = child
							if parent, hasParent := stepsByID[parentID]; hasParent {
								appendSubstepCapped(&parent, child)
								stepsByID[parentID] = parent
								r.emitSubstep(machine, threadID, turnID, parent.ID, child)
							}
						}
						continue
					}
					if step, ok := stepsByID[b.ToolUseID]; ok {
						step.Output = truncateUTF8(extractToolResultText(b.Content), maxToolOutputLen)
						if b.IsError {
							step.Status = "error"
						} else {
							step.Status = "ok"
						}
						if step.Kind == "subagent" {
							step.SubagentStatus = step.Status
						}
						stepsByID[b.ToolUseID] = step
						r.emitStep(machine, threadID, turnID, step)
					}
				}

			case "result":
				if ev.Usage != nil {
					if res.ContextTokens == 0 {
						if c := ev.Usage.contextTotal(); c > 0 {
							res.ContextTokens = c
						}
					}
					if len(msgOut) == 0 && ev.Usage.OutputTokens > 0 {
						res.OutputTokens = ev.Usage.OutputTokens
					}
				}
				if ev.IsError {
					res.ErrMsg = strings.TrimSpace(fallbackStr(ev.Result, ev.Error))
				} else if !emittedText && strings.TrimSpace(ev.Result) != "" {
					r.emitDelta(machine, threadID, turnID, ev.Result)
					emittedText = true
				}
				// Close stdin so persistent stream-json claude exits cleanly after turn completion.
				if stdinWriter != nil {
					stdinWriter.Close()
				}
			}
		}
	nextLine:
		if readErr != nil {
			break
		}
	}

	if lastMsg != "" && msgCtx[lastMsg] > 0 {
		res.ContextTokens = msgCtx[lastMsg]
	}
	if len(msgOut) > 0 {
		var outSum int64
		for _, v := range msgOut {
			outSum += v
		}
		res.OutputTokens = outSum
	}

	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

func formatToolApprovalPreview(toolName string, rawInput json.RawMessage) string {
	var inMap map[string]any
	if json.Unmarshal(rawInput, &inMap) == nil {
		lower := strings.ToLower(toolName)
		switch lower {
		case "bash", "run_command", "shell", "exec":
			if cmd := strMapVal(inMap, "command", "CommandLine", "cmd"); cmd != "" {
				return truncateUTF8(cmd, 1024)
			}
		case "edit", "write", "read", "multiedit", "edit_file", "write_file":
			if fp := strMapVal(inMap, "file_path", "path", "Path", "TargetFile"); fp != "" {
				return fmt.Sprintf("%s %s", toolName, fp)
			}
		}
	}
	trimmed := strings.TrimSpace(string(rawInput))
	if trimmed == "" || trimmed == "{}" {
		return toolName
	}
	return fmt.Sprintf("%s %s", toolName, truncateUTF8(trimmed, 512))
}

func buildClaudeControlResponse(requestID string, allow bool, origInput json.RawMessage, denyMsg string) []byte {
	var inner map[string]any
	if allow {
		var updatedInput any = map[string]any{}
		if len(bytes.TrimSpace(origInput)) > 0 {
			var parsed any
			if json.Unmarshal(origInput, &parsed) == nil && parsed != nil {
				updatedInput = parsed
			}
		}
		inner = map[string]any{
			"behavior":           "allow",
			"updatedInput":       updatedInput,
			"updatedPermissions": []any{},
		}
	} else {
		if denyMsg == "" {
			denyMsg = "Denied by user"
		}
		inner = map[string]any{
			"behavior": "deny",
			"message":  denyMsg,
		}
	}
	payload := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   inner,
		},
	}
	b, _ := json.Marshal(payload)
	return b
}

// ---------- Codex JSONL Consumer ----------

func (r *ThreadRunner) consumeCodexStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)
	stepsByID := make(map[string]ToolStep)
	emittedItemText := make(map[string]string)
	emittedText := false
	lineNum := 0

	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 {
			lineNum++
			var ev struct {
				Type     string `json:"type"`
				ThreadID string `json:"thread_id"`
				Error    *struct {
					Message string `json:"message"`
				} `json:"error"`
				Usage *struct {
					InputTokens       int64 `json:"input_tokens"`
					CachedInputTokens int64 `json:"cached_input_tokens"`
					OutputTokens      int64 `json:"output_tokens"`
				} `json:"usage"`
				Item *struct {
					ID               string `json:"id"`
					Type             string `json:"type"`
					Text             string `json:"text"`
					Command          string `json:"command"`
					AggregatedOutput string `json:"aggregated_output"`
					ExitCode         *int   `json:"exit_code"`
					Status           string `json:"status"`
					Name             string `json:"name"`
					Tool             string `json:"tool"`
					Server           string `json:"server"`
					Path             string `json:"path"`
					Changes          []struct {
						Path string `json:"path"`
						Kind string `json:"kind"`
					} `json:"changes"`
					Result any `json:"result"`
				} `json:"item"`
			}
			if line[0] != '{' {
				chunk := string(rawLine)
				if emittedText {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, turnID, chunk)
				emittedText = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
				goto nextLine
			}
			if ev.ThreadID != "" {
				res.SessionID = ev.ThreadID
			}

			switch ev.Type {
			case "thread.started":
				if ev.ThreadID != "" {
					res.SessionID = ev.ThreadID
				}

			case "item.started", "item.updated", "item.completed":
				if ev.Item == nil {
					goto nextLine
				}
				it := ev.Item
				itemID := fallbackStr(it.ID, fmt.Sprintf("cx-%d", lineNum))
				status := "running"
				if ev.Type == "item.completed" || it.Status == "completed" {
					status = "ok"
				} else if it.Status == "failed" || it.Status == "error" {
					status = "error"
				}
				if it.ExitCode != nil && *it.ExitCode != 0 {
					status = "error"
				}

				switch it.Type {
				case "reasoning":
					txt := strings.TrimSpace(it.Text)
					if txt != "" {
						label := "Thought"
						if status == "running" {
							label = "Thinking"
						}
						step := ToolStep{
							ID:     "step-" + itemID,
							Kind:   "think",
							Label:  label,
							Output: truncateUTF8(txt, maxToolOutputLen),
							Status: status,
						}
						stepsByID[itemID] = step
						r.emitStep(machine, threadID, turnID, step)
					}

				case "command_execution":
					oneLine := strings.Join(strings.Fields(it.Command), " ")
					label := "Run shell command"
					if oneLine != "" {
						label = "Run " + truncateUTF8(oneLine, 64)
					}
					step := ToolStep{
						ID:     "step-" + itemID,
						Kind:   "bash",
						Label:  label,
						Detail: truncateUTF8(it.Command, 512),
						Output: truncateUTF8(it.AggregatedOutput, maxToolOutputLen),
						Status: status,
					}
					stepsByID[itemID] = step
					r.emitStep(machine, threadID, turnID, step)

				case "file_change":
					p := it.Path
					var summary []string
					for _, ch := range it.Changes {
						rel := relativizeToolPath(ch.Path, workDir, homeDir)
						if p == "" {
							p = rel
						}
						summary = append(summary, fmt.Sprintf("%s %s", fallbackStr(ch.Kind, "edit"), rel))
					}
					rel := relativizeToolPath(p, workDir, homeDir)
					label := "Edit files"
					if rel != "" {
						label = "Edit " + rel
					}
					step := ToolStep{
						ID:       "step-" + itemID,
						Kind:     "edit",
						Label:    label,
						FilePath: rel,
						Output:   truncateUTF8(strings.Join(summary, "\n"), maxToolOutputLen),
						Status:   status,
					}
					stepsByID[itemID] = step
					r.emitStep(machine, threadID, turnID, step)

				case "mcp_tool_call":
					toolName := firstNonEmpty(it.Tool, it.Name)
					if it.Server != "" && toolName != "" {
						toolName = it.Server + ": " + humanizeToolName(toolName)
					} else {
						toolName = humanizeToolName(toolName)
					}
					outStr := ""
					if it.Result != nil {
						if b, err := json.Marshal(it.Result); err == nil {
							outStr = string(b)
						}
					}
					step := ToolStep{
						ID:     "step-" + itemID,
						Kind:   "other",
						Label:  toolName,
						Output: truncateUTF8(outStr, maxToolOutputLen),
						Status: status,
					}
					stepsByID[itemID] = step
					r.emitStep(machine, threadID, turnID, step)

				case "agent_message":
					txt := it.Text
					if isPlaceholderAssistantText(txt) {
						goto nextLine
					}
					prev := emittedItemText[itemID]
					if strings.HasPrefix(txt, prev) {
						delta := txt[len(prev):]
						if delta != "" {
							if emittedText && prev == "" && !strings.HasPrefix(delta, "\n") {
								r.emitDelta(machine, threadID, turnID, "\n\n"+delta)
							} else {
								r.emitDelta(machine, threadID, turnID, delta)
							}
							emittedItemText[itemID] = txt
							emittedText = true
						}
					} else if txt != prev {
						if emittedText && !strings.HasPrefix(txt, "\n") {
							r.emitDelta(machine, threadID, turnID, "\n\n"+txt)
						} else {
							r.emitDelta(machine, threadID, turnID, txt)
						}
						emittedItemText[itemID] = txt
						emittedText = true
					}
				}

			case "turn.completed":
				if ev.Usage != nil {
					if c := ev.Usage.InputTokens + ev.Usage.CachedInputTokens; c > 0 {
						res.ContextTokens = c
					}
					if ev.Usage.OutputTokens > 0 {
						res.OutputTokens += ev.Usage.OutputTokens
					}
				}

			case "turn.failed", "error":
				if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
					res.ErrMsg = strings.TrimSpace(ev.Error.Message)
				}
			}
		}
	nextLine:
		if readErr != nil {
			break
		}
	}

	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- Antigravity (`agy`) Stream JSON Consumer ----------

type agyStreamUsage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
}

func (r *ThreadRunner) consumeAgyStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)
	stepsByID := make(map[string]ToolStep)
	emittedText := false
	lineNum := 0

	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 {
			lineNum++
			var ev struct {
				Event          string `json:"event"`
				ConversationID string `json:"conversation_id"`
				StepUpdate     *struct {
					ConversationID string          `json:"conversation_id"`
					StepIndex      int             `json:"step_index"`
					State          string          `json:"state"`
					StepType       string          `json:"step_type"`
					TextDelta      string          `json:"text_delta"`
					ThinkingDelta  string          `json:"thinking_delta"`
					Thought        string          `json:"thought"`
					ToolName       string          `json:"tool_name"`
					ToolCallID     string          `json:"tool_call_id"`
					Args           map[string]any  `json:"args"`
					Input          map[string]any  `json:"input"`
					Output         string          `json:"output"`
					Error          string          `json:"error"`
					DurationSec    float64         `json:"duration_seconds"`
					Usage          *agyStreamUsage `json:"usage"`
				} `json:"step_update"`
				Result *struct {
					ConversationID string          `json:"conversation_id"`
					Status         string          `json:"status"`
					Response       string          `json:"response"`
					Error          string          `json:"error"`
					Usage          *agyStreamUsage `json:"usage"`
				} `json:"result"`
			}
			if line[0] != '{' {
				chunk := string(rawLine)
				if emittedText {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, turnID, chunk)
				emittedText = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Event == "" {
				goto nextLine
			}
			if ev.ConversationID != "" {
				res.SessionID = ev.ConversationID
			}

			switch ev.Event {
			case "init":
				if ev.ConversationID != "" {
					res.SessionID = ev.ConversationID
				}

			case "step_update":
				su := ev.StepUpdate
				if su == nil {
					goto nextLine
				}
				if su.ConversationID != "" {
					res.SessionID = su.ConversationID
				}
				if su.Usage != nil {
					if c := su.Usage.InputTokens + su.Usage.CacheReadTokens; c > 0 {
						res.ContextTokens = c
					}
					if su.Usage.OutputTokens > 0 {
						res.OutputTokens += su.Usage.OutputTokens
					}
				}
				status := "running"
				switch strings.ToUpper(su.State) {
				case "DONE", "SUCCESS", "COMPLETED", "OK":
					status = "ok"
				case "ERROR", "FAILED":
					status = "error"
				}

				if su.ThinkingDelta != "" || su.Thought != "" || su.StepType == "thinking" || su.StepType == "thought" {
					key := fmt.Sprintf("agy-think-%d", su.StepIndex)
					st, exists := stepsByID[key]
					delta := firstNonEmpty(su.ThinkingDelta, su.Thought)
					if !exists {
						label := "Thinking"
						if status != "running" {
							label = "Thought"
						}
						st = ToolStep{
							ID:         "step-" + key,
							Kind:       "think",
							Label:      label,
							Output:     truncateUTF8(delta, maxToolOutputLen),
							Status:     status,
							DurationMs: int64(su.DurationSec * 1000),
						}
						stepsByID[key] = st
						r.emitStep(machine, threadID, turnID, st)
					} else {
						if delta != "" {
							st.Output = truncateUTF8(st.Output+delta, maxToolOutputLen)
							r.emitStepDelta(machine, threadID, turnID, st.ID, delta)
						}
						if status != "running" {
							st.Label = "Thought"
							st.Status = status
							if su.DurationSec > 0 {
								st.DurationMs = int64(su.DurationSec * 1000)
							}
							r.emitStep(machine, threadID, turnID, st)
						}
						stepsByID[key] = st
					}
				}

				if su.ToolName != "" || su.StepType == "tool_call" || su.StepType == "tool_use" {
					key := fallbackStr(su.ToolCallID, fmt.Sprintf("agy-tool-%d", su.StepIndex))
					st, exists := stepsByID[key]
					if !exists {
						args := su.Args
						if len(args) == 0 {
							args = su.Input
						}
						st = buildSemanticToolStep(key, su.ToolName, normalizeAgyArgs(args), "", workDir, homeDir, status == "running")
					}
					st.Status = status
					if st.Kind == "subagent" {
						st.SubagentStatus = status
					}
					if su.DurationSec > 0 {
						st.DurationMs = int64(su.DurationSec * 1000)
					}
					if su.Output != "" {
						st.Output = truncateUTF8(su.Output, maxToolOutputLen)
					} else if su.Error != "" {
						st.Output = truncateUTF8(su.Error, maxToolOutputLen)
					}
					stepsByID[key] = st
					r.emitStep(machine, threadID, turnID, st)
				}

				if su.TextDelta != "" {
					r.emitDelta(machine, threadID, turnID, su.TextDelta)
					emittedText = true
				}

			case "result":
				if ev.Result != nil {
					if ev.Result.ConversationID != "" {
						res.SessionID = ev.Result.ConversationID
					}
					if ev.Result.Usage != nil {
						if res.ContextTokens == 0 {
							if c := ev.Result.Usage.InputTokens + ev.Result.Usage.CacheReadTokens; c > 0 {
								res.ContextTokens = c
							}
						}
						if res.OutputTokens == 0 && ev.Result.Usage.OutputTokens > 0 {
							res.OutputTokens = ev.Result.Usage.OutputTokens
						}
					}
					stUp := strings.ToUpper(ev.Result.Status)
					if stUp == "ERROR" || stUp == "FAILED" || strings.TrimSpace(ev.Result.Error) != "" {
						res.ErrMsg = strings.TrimSpace(fallbackStr(ev.Result.Error, ev.Result.Response))
					} else if !emittedText && strings.TrimSpace(ev.Result.Response) != "" {
						r.emitDelta(machine, threadID, turnID, ev.Result.Response)
						emittedText = true
					}
				}
			}
		}
	nextLine:
		if readErr != nil {
			break
		}
	}

	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- Gemini CLI Stream JSON Consumer ----------

func (r *ThreadRunner) consumeGeminiStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)
	stepsByID := make(map[string]ToolStep)
	emittedText := false
	lineNum := 0

	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 {
			lineNum++
			var ev struct {
				Type       string         `json:"type"`
				SessionID  string         `json:"session_id"`
				Role       string         `json:"role"`
				Content    string         `json:"content"`
				Thought    string         `json:"thought"`
				ToolName   string         `json:"tool_name"`
				ToolID     string         `json:"tool_id"`
				Parameters map[string]any `json:"parameters"`
				Status     string         `json:"status"`
				Output     string         `json:"output"`
				Severity   string         `json:"severity"`
				Message    string         `json:"message"`
				Error      *struct {
					Message string `json:"message"`
				} `json:"error"`
				Stats *struct {
					InputTokens  int64 `json:"input_tokens"`
					Input        int64 `json:"input"`
					Cached       int64 `json:"cached"`
					OutputTokens int64 `json:"output_tokens"`
				} `json:"stats"`
			}
			if line[0] != '{' {
				chunk := string(rawLine)
				if emittedText {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, turnID, chunk)
				emittedText = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
				goto nextLine
			}
			if ev.SessionID != "" {
				res.SessionID = ev.SessionID
			}

			switch ev.Type {
			case "init":
				if ev.SessionID != "" {
					res.SessionID = ev.SessionID
				}
			case "message":
				if ev.Role == "assistant" && ev.Content != "" {
					r.emitDelta(machine, threadID, turnID, ev.Content)
					emittedText = true
				}
			case "thought", "thinking":
				if txt := strings.TrimSpace(firstNonEmpty(ev.Thought, ev.Content)); txt != "" {
					key := fmt.Sprintf("gem-think-%d", lineNum)
					st := ToolStep{
						ID:     "step-" + key,
						Kind:   "think",
						Label:  "Thought",
						Output: truncateUTF8(txt, maxToolOutputLen),
						Status: "ok",
					}
					stepsByID[key] = st
					r.emitStep(machine, threadID, turnID, st)
				}
			case "tool_use":
				callID := fallbackStr(ev.ToolID, fmt.Sprintf("gem-call-%d", lineNum))
				step := buildSemanticToolStep(callID, ev.ToolName, ev.Parameters, "", workDir, homeDir, true)
				stepsByID[callID] = step
				r.emitStep(machine, threadID, turnID, step)
			case "tool_result":
				if step, ok := stepsByID[ev.ToolID]; ok {
					out := ev.Output
					if ev.Status == "error" {
						step.Status = "error"
						if ev.Error != nil && ev.Error.Message != "" {
							out = ev.Error.Message
						}
					} else {
						step.Status = "ok"
					}
					step.Output = truncateUTF8(out, maxToolOutputLen)
					if step.Kind == "subagent" {
						step.SubagentStatus = step.Status
					}
					stepsByID[ev.ToolID] = step
					r.emitStep(machine, threadID, turnID, step)
				}
			case "error":
				if ev.Severity == "" || ev.Severity == "error" {
					res.ErrMsg = strings.TrimSpace(ev.Message)
				}
			case "result":
				if ev.Stats != nil {
					ctxTok := ev.Stats.InputTokens + ev.Stats.Cached
					if ctxTok == 0 {
						ctxTok = ev.Stats.Input
					}
					if ctxTok > 0 {
						res.ContextTokens = ctxTok
					}
					if ev.Stats.OutputTokens > 0 {
						res.OutputTokens = ev.Stats.OutputTokens
					}
				}
				if ev.Status == "error" && res.ErrMsg == "" {
					res.ErrMsg = "gemini run failed"
				}
			}
		}
	nextLine:
		if readErr != nil {
			break
		}
	}

	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- OpenCode Stream JSON Consumer ----------

func (r *ThreadRunner) consumeOpenCodeStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)
	stepsByID := make(map[string]ToolStep)
	emittedText := false
	lineNum := 0

	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 {
			lineNum++
			var ev struct {
				Type      string `json:"type"`
				SessionID string `json:"sessionID"` // camelCase in opencode!
				Error     string `json:"error"`
				Part      *struct {
					ID        string `json:"id"`
					SessionID string `json:"sessionID"`
					Type      string `json:"type"`
					Text      string `json:"text"`
					Tool      string `json:"tool"`
					ToolName  string `json:"toolName"`
					CallID    string `json:"callID"`
					State     *struct {
						Status string         `json:"status"`
						Input  map[string]any `json:"input"`
						Output string         `json:"output"`
						Error  string         `json:"error"`
					} `json:"state"`
					Input  map[string]any `json:"input"`
					Output string         `json:"output"`
					Tokens *struct {
						Input     int64 `json:"input"`
						Output    int64 `json:"output"`
						Reasoning int64 `json:"reasoning"`
						Cache     struct {
							Read  int64 `json:"read"`
							Write int64 `json:"write"`
						} `json:"cache"`
					} `json:"tokens"`
				} `json:"part"`
			}
			if line[0] != '{' {
				chunk := string(rawLine)
				if emittedText {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, turnID, chunk)
				emittedText = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
				goto nextLine
			}
			if ev.SessionID != "" {
				res.SessionID = ev.SessionID
			}
			if ev.Part != nil && ev.Part.SessionID != "" {
				res.SessionID = ev.Part.SessionID
			}

			switch ev.Type {
			case "reasoning":
				if ev.Part != nil && strings.TrimSpace(ev.Part.Text) != "" {
					key := fallbackStr(ev.Part.ID, fmt.Sprintf("oc-think-%d", lineNum))
					st := ToolStep{
						ID:     "step-" + key,
						Kind:   "think",
						Label:  "Thought",
						Output: truncateUTF8(strings.TrimSpace(ev.Part.Text), maxToolOutputLen),
						Status: "ok",
					}
					stepsByID[key] = st
					r.emitStep(machine, threadID, turnID, st)
				}

			case "tool_use":
				if ev.Part != nil {
					callID := firstNonEmpty(ev.Part.CallID, ev.Part.ID, fmt.Sprintf("oc-tool-%d", lineNum))
					toolName := firstNonEmpty(ev.Part.Tool, ev.Part.ToolName, ev.Part.Type)
					inMap := ev.Part.Input
					outStr := ev.Part.Output
					status := "running"
					if ev.Part.State != nil {
						if len(ev.Part.State.Input) > 0 {
							inMap = ev.Part.State.Input
						}
						if ev.Part.State.Output != "" {
							outStr = ev.Part.State.Output
						}
						switch ev.Part.State.Status {
						case "completed", "done", "ok":
							status = "ok"
						case "error", "failed":
							status = "error"
							if ev.Part.State.Error != "" {
								outStr = ev.Part.State.Error
							}
						}
					}
					st := buildSemanticToolStep(callID, toolName, inMap, "", workDir, homeDir, status == "running")
					st.Status = status
					if st.Kind == "subagent" {
						st.SubagentStatus = status
					}
					if outStr != "" {
						st.Output = truncateUTF8(outStr, maxToolOutputLen)
					}
					stepsByID[callID] = st
					r.emitStep(machine, threadID, turnID, st)
				}

			case "text":
				if ev.Part != nil && ev.Part.Text != "" {
					r.emitDelta(machine, threadID, turnID, ev.Part.Text)
					emittedText = true
				}

			case "step_finish":
				if ev.Part != nil && ev.Part.Tokens != nil {
					if c := ev.Part.Tokens.Input + ev.Part.Tokens.Cache.Read; c > 0 {
						res.ContextTokens = c
					}
					res.OutputTokens += ev.Part.Tokens.Output + ev.Part.Tokens.Reasoning
				}

			case "error":
				if strings.TrimSpace(ev.Error) != "" {
					res.ErrMsg = strings.TrimSpace(ev.Error)
				}
			}
		}
	nextLine:
		if readErr != nil {
			break
		}
	}

	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- Pi Stream JSON Consumer ----------

func (r *ThreadRunner) consumePiStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)
	stepsByID := make(map[string]ToolStep)
	emittedText := false
	activeThinkID := ""
	lineNum := 0

	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 {
			lineNum++
			var ev struct {
				Type                  string          `json:"type"`
				ID                    string          `json:"id"`
				ToolCallID            string          `json:"toolCallId"`
				ToolName              string          `json:"toolName"`
				Args                  map[string]any  `json:"args"`
				IsError               bool            `json:"isError"`
				Result                json.RawMessage `json:"result"`
				PartialResult         json.RawMessage `json:"partialResult"`
				AssistantMessageEvent *struct {
					Type  string `json:"type"`
					Delta string `json:"delta"`
				} `json:"assistantMessageEvent"`
				Message *struct {
					Usage *struct {
						Input     int64 `json:"input"`
						Output    int64 `json:"output"`
						CacheRead int64 `json:"cacheRead"`
					} `json:"usage"`
				} `json:"message"`
			}
			if line[0] != '{' {
				chunk := string(rawLine)
				if emittedText {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, turnID, chunk)
				emittedText = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
				goto nextLine
			}

			switch ev.Type {
			case "session":
				if ev.ID != "" {
					res.SessionID = ev.ID
				}

			case "message_update":
				ame := ev.AssistantMessageEvent
				if ame == nil {
					goto nextLine
				}
				switch ame.Type {
				case "text_delta":
					if ame.Delta != "" {
						r.emitDelta(machine, threadID, turnID, ame.Delta)
						emittedText = true
					}
				case "thinking_start":
					activeThinkID = fmt.Sprintf("step-pi-think-%d", lineNum)
					st := ToolStep{
						ID:     activeThinkID,
						Kind:   "think",
						Label:  "Thinking",
						Status: "running",
					}
					stepsByID[activeThinkID] = st
					r.emitStep(machine, threadID, turnID, st)
				case "thinking_delta":
					if ame.Delta != "" {
						if activeThinkID == "" {
							activeThinkID = fmt.Sprintf("step-pi-think-%d", lineNum)
							st := ToolStep{
								ID:     activeThinkID,
								Kind:   "think",
								Label:  "Thinking",
								Output: truncateUTF8(ame.Delta, maxToolOutputLen),
								Status: "running",
							}
							stepsByID[activeThinkID] = st
							r.emitStep(machine, threadID, turnID, st)
						} else {
							st := stepsByID[activeThinkID]
							st.Output = truncateUTF8(st.Output+ame.Delta, maxToolOutputLen)
							stepsByID[activeThinkID] = st
							r.emitStepDelta(machine, threadID, turnID, activeThinkID, ame.Delta)
						}
					}
				case "thinking_end":
					if activeThinkID != "" {
						st := stepsByID[activeThinkID]
						st.Label = "Thought"
						st.Status = "ok"
						stepsByID[activeThinkID] = st
						r.emitStep(machine, threadID, turnID, st)
						activeThinkID = ""
					}
				}

			case "tool_execution_start":
				callID := fallbackStr(ev.ToolCallID, fmt.Sprintf("pi-tool-%d", lineNum))
				st := buildSemanticToolStep(callID, ev.ToolName, ev.Args, "", workDir, homeDir, true)
				stepsByID[callID] = st
				r.emitStep(machine, threadID, turnID, st)

			case "tool_execution_update":
				if st, ok := stepsByID[ev.ToolCallID]; ok {
					txt := extractPiResultText(ev.PartialResult)
					if txt != "" {
						st.Output = truncateUTF8(txt, maxToolOutputLen)
						stepsByID[ev.ToolCallID] = st
						r.emitStep(machine, threadID, turnID, st)
					}
				}

			case "tool_execution_end":
				if st, ok := stepsByID[ev.ToolCallID]; ok {
					if txt := extractPiResultText(ev.Result); txt != "" {
						st.Output = truncateUTF8(txt, maxToolOutputLen)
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
					r.emitStep(machine, threadID, turnID, st)
				}

			case "message_end":
				if ev.Message != nil && ev.Message.Usage != nil {
					if c := ev.Message.Usage.Input + ev.Message.Usage.CacheRead; c > 0 {
						res.ContextTokens = c
					}
					res.OutputTokens += ev.Message.Usage.Output
				}
			}
		}
	nextLine:
		if readErr != nil {
			break
		}
	}

	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

func extractPiResultText(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var obj struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &obj) == nil && len(obj.Content) > 0 {
		return extractToolResultText(obj.Content)
	}
	return extractToolResultText(raw)
}

func finalizeRunningSteps(r *ThreadRunner, machine, threadID, turnID string, stepsByID map[string]ToolStep, hasErr bool) {
	for id, st := range stepsByID {
		changed := false
		if st.Status == "running" {
			if hasErr {
				st.Status = "error"
			} else {
				st.Status = "ok"
			}
			if st.Kind == "think" && st.Label == "Thinking" {
				st.Label = "Thought"
			}
			if st.Kind == "subagent" {
				st.SubagentStatus = st.Status
			}
			changed = true
		}
		for i := range st.Substeps {
			if st.Substeps[i].Status == "running" {
				if hasErr {
					st.Substeps[i].Status = "error"
				} else {
					st.Substeps[i].Status = "ok"
				}
				changed = true
			}
		}
		if changed {
			stepsByID[id] = st
			r.emitStep(machine, threadID, turnID, st)
		}
	}
}

func (r *ThreadRunner) consumePlainTextStream(stdout io.Reader, machine, threadID, turnID string) {
	buf := make([]byte, 4096)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			r.emitDelta(machine, threadID, turnID, string(buf[:n]))
		}
		if err != nil {
			return
		}
	}
}

func conciseCLIError(stderr, streamErr string, waitErr error) string {
	if s := strings.TrimSpace(streamErr); s != "" {
		return truncateUTF8(strings.Join(strings.Fields(s), " "), 320)
	}
	if s := strings.TrimSpace(stderr); s != "" {
		lines := strings.Split(s, "\n")
		var kept []string
		for i := len(lines) - 1; i >= 0 && len(kept) < 3; i-- {
			l := strings.TrimSpace(lines[i])
			if l != "" {
				kept = append([]string{l}, kept...)
			}
		}
		if len(kept) > 0 {
			return truncateUTF8(strings.Join(kept, " | "), 320)
		}
	}
	if waitErr != nil {
		return truncateUTF8(waitErr.Error(), 320)
	}
	return "agent command failed"
}
