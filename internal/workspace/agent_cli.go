package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const maxInlineImageBytes = 20 << 20

type ResolvedSkillRef struct {
	Name string
	Path string
}

type cliRunSpec struct {
	run *turnRun // what a daemon that takes the turn over needs (held.go)

	Agent             AgentKind
	Model             string
	Effort            EffortLevel
	AccessMode        AccessMode
	WorkDir           string
	HomeDir           string
	SessionID         string
	ForkSession       bool
	Prompt            string
	RawPrompt         string // user prompt before skill dispatch so lazy prior-context fallback can re-dispatch leading /skills
	PriorContext      string
	PriorContextFn    func() string // lazy fallback for stale-session recovery; avoids building summaries on the resumed-session hot path
	OnSessionID       func(string)  // eager callback invoked as soon as the provider emits/creates a session ID
	RelayToken        string        // per-thread ephemeral Workspace relay capability token (I-2340); never logged
	OnProcessPID      func(int)     // invoked with child PID on start and 0 on exit for relay dedup/attribution
	Mentions          []string
	Attachments       []AttachmentRef
	Skills            []ResolvedSkillRef
	SurfaceHint       string   // Repose Workspace rendering hint injected only by repose-workspace (I-2350)
	InlineSurfaceHint bool     // true on Turn 1 / fresh session for harnesses without native system-prompt append
	ExtraEnv          []string // KEY=VAL pairs injected into child agent process env (REPOSE_THREAD_ID, REPOSE_GOAL_LEAD, etc.)
}

func (s cliRunSpec) resolvePriorContext() string {
	if s.PriorContext != "" {
		return s.PriorContext
	}
	if s.PriorContextFn != nil {
		return s.PriorContextFn()
	}
	return ""
}

// applyPriorContext prepends prior context onto promptText and, when RawPrompt
// is set, re-dispatches leading /skill invocations with hasPrefix=true so
// slash-command skills still trigger when prior context is injected lazily.
func (s cliRunSpec) applyPriorContext(promptText, prior string) (string, []ResolvedSkillRef) {
	if prior == "" || strings.Contains(promptText, prior) {
		return promptText, s.Skills
	}
	base := promptText
	skills := s.Skills
	if s.RawPrompt != "" {
		dispatched, resolved := resolvePromptSkillDispatch(s.Agent, s.WorkDir, s.HomeDir, s.RawPrompt, true)
		base = dispatched
		skills = resolved
	}
	return prior + "\n\n" + base, skills
}

func (s cliRunSpec) notifySessionID(id string) {
	if s.OnSessionID != nil && isSafeSessionID(id) {
		s.OnSessionID(id)
	}
}

// isStaleSessionError reports whether an error string indicates a missing,
// expired, unknown, or corrupted provider session (as opposed to transient
// network/rate-limit/auth/timeout errors where the native session is healthy).
func isStaleSessionError(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	// Never treat timeouts, rate limits, or auth errors as stale sessions.
	for _, transient := range []string{
		"context deadline exceeded",
		"timeout",
		"timed out",
		"rate limit",
		"429",
		"502",
		"503",
		"504",
		"overloaded",
		"unauthorized",
		"authentication",
		"unauthenticated",
		"forbidden",
		"quota",
		"billing",
		"connection refused",
		"connection reset",
	} {
		if strings.Contains(low, transient) {
			return false
		}
	}
	for _, stale := range []string{
		"no conversation found",
		"session not found",
		"thread not found",
		"conversation not found",
		"failed to read session",
		"unknown session",
		"invalid session",
		"session does not exist",
		"cannot resume",
		"cannot fork",
		"no such session",
		"session expired",
		"unexpected `tool_use_id`",
		"unexpected tool_use_id",
		"tool_use ids were found without tool_result",
		"missing tool_result",
		"corrupt",
	} {
		if strings.Contains(low, stale) {
			return true
		}
	}
	return false
}

type cliInvocation struct {
	Bin                      string
	Args                     []string
	Env                      []string
	StdinPayload             []byte
	KeepStdinOpen            bool
	Protocol                 string
	InlineSurfaceHintApplied bool
}

type cliRunResult struct {
	SessionID       string
	ExecutedModel   string
	ContextTokens   int64
	OutputTokens    int64
	ErrMsg          string
	Cancelled       bool
	SessionInvalid  bool // true only when provider reported session missing/corrupt/unresumable
	EmittedText     bool // true once assistant prose was emitted to the UI
	SurfaceHintSent bool // true when an inline Workspace surface hint was delivered on this turn
	AuthFailed      bool // true when the CLI's own error channel said its login is missing

	Limit      *UsageLimit       // the plan's limit that ended the turn
	compaction *claudeCompaction // what a Claude process said about compacting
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
	if len(data) == 0 || data[len(data)-1] != '\n' {
		data = append(data[:len(data):len(data)], '\n') // in one write: a line is whole or absent
	}
	_, err := s.w.Write(data)
	return err
}

// writeNoted sends the line that n is about, in one step with n.
func (s *safeStdinWriter) writeNoted(c *agentIO, n *heldNote, line []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return io.ErrClosedPipe
	}
	return c.writeNoted(n, line)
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

// buildClaudeStreamInputMessage writes one user message for Claude's stdin. With
// an id, Claude repeats that id on stdout when it reads the message.
func buildClaudeStreamInputMessage(prompt string, imageAtts []AttachmentRef, id ...string) []byte {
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
	if len(id) > 0 {
		envelope["uuid"] = id[0]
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
			args = append(args, "--dangerously-skip-permissions")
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
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "-c", `sandbox_mode="read-only"`)
		case AccessFull:
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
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
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--agent", "plan")
		case AccessFull:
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
		if spec.AccessMode == AccessFull {
			args = append(args, "--approve")
		}
		args = append(args, effectivePrompt)
		return "pi", args

	default:
		return string(agent), []string{"-p", effectivePrompt}
	}
}

func claudePermissionModeArg(access AccessMode) string {
	switch access {
	case AccessPlan:
		return "plan"
	case AccessSupervised:
		return "default"
	default:
		return "bypassPermissions"
	}
}

func buildClaudeSetPermissionModeRequest(requestID string, access AccessMode) []byte {
	payload := map[string]any{
		"type":       "control_request",
		"request_id": requestID,
		"request": map[string]any{
			"subtype": "set_permission_mode",
			"mode":    claudePermissionModeArg(access),
		},
	}
	b, _ := json.Marshal(payload)
	return b
}

// buildStructuredAgentCommand builds the exact verified structured-streaming
// invocation for all 6 CLIs (including effort, multi-turn resume, attachments,
// true YOLO flags, and Claude's live bidirectional stdio permission protocol).
func buildStructuredAgentCommand(spec cliRunSpec) cliInvocation {
	inv := buildStructuredAgentCommandCore(spec)
	if len(spec.ExtraEnv) > 0 {
		inv.Env = append(append([]string(nil), inv.Env...), spec.ExtraEnv...)
	}
	return inv
}

func buildStructuredAgentCommandCore(spec cliRunSpec) cliInvocation {
	agent := spec.Agent
	if agent == "" {
		agent = AgentClaude
	}
	effort := normalizeEffort(spec.Effort)

	switch agent {
	case AgentClaude:
		imageAtts, fileAtts := splitAttachments(spec.Attachments)
		effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, fileAtts, false)

		// Always keep Claude's stream-json stdio control channel open with
		// --allow-dangerously-skip-permissions + --permission-prompt-tool stdio
		// so live mid-turn set_permission_mode works in every direction
		// (YOLO <-> Ask first <-> Plan).
		args := []string{
			"-p",
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--replay-user-messages",
			"--verbose",
		}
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
		args = append(
			args,
			"--allow-dangerously-skip-permissions",
			"--permission-prompt-tool", "stdio",
			"--permission-mode", claudePermissionModeArg(spec.AccessMode),
			"--settings", claudeAskSettings(spec.HomeDir, spec.WorkDir),
		)
		if hint := strings.TrimSpace(spec.SurfaceHint); hint != "" {
			args = append(args, "--append-system-prompt", hint)
		}

		return cliInvocation{
			Bin:           "claude",
			Args:          args,
			StdinPayload:  buildClaudeStreamInputMessage(effectivePrompt, imageAtts),
			KeepStdinOpen: true,
			Protocol:      "claude",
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
		if hint := strings.TrimSpace(spec.SurfaceHint); hint != "" {
			args = append(args, "-c", codexDeveloperInstructionsConfigArg(hint))
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "-c", `sandbox_mode="read-only"`)
		case AccessSupervised:
			args = append(args, "-c", `sandbox_mode="danger-full-access"`, "-c", `approval_policy="untrusted"`)
		default:
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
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
		args := []string{"--output-format", "stream-json"}
		// agy 1.5.20 ignores --mode plan when --disable-slash-commands is set, and
		// explicit slash commands (/compact, /plan, skills) need slash commands enabled.
		isSlashPrompt := strings.HasPrefix(strings.TrimSpace(spec.Prompt), "/")
		if spec.AccessMode != AccessPlan && !isSlashPrompt {
			args = append([]string{"--disable-slash-commands"}, args...)
		}
		inlineApplied := false
		if spec.InlineSurfaceHint && !isSlashPrompt {
			effectivePrompt, inlineApplied = prependInlineSurfaceHint(effectivePrompt, spec.SurfaceHint)
		}
		modelTrimmed := strings.TrimSpace(spec.Model)
		// agy rejects --effort on Orchestrator models ("does not support --effort")
		// and rejects --effort when --model already has an effort suffix ("conflicts with --effort").
		// When an effort-suffixed model is paired with a different explicit effort
		// (for example delegate_task inheriting gemini-4-neon-high with effort="low"),
		// strip the embedded suffix and pass --effort so CLI fallback matches ACP.
		baseModel, embeddedEff, hasEmbeddedEffort := parseAgyEffortVariant(modelTrimmed)
		if hasEmbeddedEffort && effort != "" && effort != embeddedEff && !isAgyOrchestratorModel(modelTrimmed) {
			modelTrimmed = baseModel
			hasEmbeddedEffort = false
		}
		if isSafeModelArg(modelTrimmed) {
			args = append(args, "--model", modelTrimmed)
		}
		if effort != "" && !isAgyOrchestratorModel(modelTrimmed) && !hasEmbeddedEffort {
			agyEffort := string(effort)
			if effort == EffortMax {
				agyEffort = "xhigh"
			}
			args = append(args, "--effort", agyEffort)
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--mode", "plan")
		case AccessFull:
			args = append(args, "--dangerously-skip-permissions")
		}
		if isSafeSessionID(spec.SessionID) {
			args = append(args, "--resume", spec.SessionID)
		}
		args = append(args, "-p="+effectivePrompt)
		return cliInvocation{
			Bin:                      "agy",
			Args:                     args,
			Protocol:                 "agy",
			InlineSurfaceHintApplied: inlineApplied,
		}

	case AgentGemini:
		effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, spec.Attachments, true)
		inlineApplied := false
		if spec.InlineSurfaceHint && !strings.HasPrefix(strings.TrimSpace(spec.Prompt), "/") {
			effectivePrompt, inlineApplied = prependInlineSurfaceHint(effectivePrompt, spec.SurfaceHint)
		}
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
		case AccessSupervised:
			args = append(args, "--approval-mode", "default")
		default:
			args = append(args, "--approval-mode", "yolo")
		}
		for _, dir := range attachmentIncludeDirs(spec.Attachments) {
			args = append(args, "--include-directories", dir)
		}
		args = append(args, "-p="+effectivePrompt)
		return cliInvocation{
			Bin:                      "gemini",
			Args:                     args,
			Protocol:                 "gemini",
			InlineSurfaceHintApplied: inlineApplied,
		}

	case AgentOpenCode:
		effectivePrompt := formatPromptWithMentions(spec.Prompt, spec.Mentions)
		if strings.TrimSpace(effectivePrompt) == "" && len(spec.Attachments) > 0 {
			effectivePrompt = "Please inspect the attached files."
		}
		inlineApplied := false
		if spec.InlineSurfaceHint && !strings.HasPrefix(strings.TrimSpace(spec.Prompt), "/") {
			effectivePrompt, inlineApplied = prependInlineSurfaceHint(effectivePrompt, spec.SurfaceHint)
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
		var env []string
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--agent", "plan")
		case AccessFull:
			args = append(args, "--auto")
			env = append(env, `OPENCODE_PERMISSION={"*":"allow"}`)
		}
		for _, att := range spec.Attachments {
			if p := strings.TrimSpace(att.Path); p != "" {
				args = append(args, "-f", p)
			}
		}
		args = append(args, "--", effectivePrompt)
		return cliInvocation{
			Bin:                      "opencode",
			Args:                     args,
			Env:                      env,
			Protocol:                 "opencode",
			InlineSurfaceHintApplied: inlineApplied,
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
		if hint := strings.TrimSpace(spec.SurfaceHint); hint != "" {
			args = append(args, "--append-system-prompt", hint)
		}
		switch spec.AccessMode {
		case AccessPlan:
			args = append(args, "--tools", "read,grep,find,ls")
		case AccessFull:
			args = append(args, "--approve")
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
	switch spec.Agent {
	case AgentClaude, "":
		if r.claudeStream != nil {
			return r.claudeStream.RunTurn(ctx, machine, threadID, turnID, spec)
		}
	case AgentAgy:
		if r.agyACP != nil {
			if res, err := r.agyACP.RunTurn(ctx, machine, threadID, turnID, spec); !errors.Is(err, errACPUnsupported) {
				return res
			}
		}
	case AgentGemini:
		if r.geminiACP != nil {
			if res, err := r.geminiACP.RunTurn(ctx, machine, threadID, turnID, spec); !errors.Is(err, errACPUnsupported) {
				return res
			}
		}
	case AgentOpenCode:
		if r.opencodeACP != nil {
			if res, err := r.opencodeACP.RunTurn(ctx, machine, threadID, turnID, spec); !errors.Is(err, errACPUnsupported) {
				return res
			}
		}
	case AgentCodex:
		if r.codexApp != nil {
			if res, err := r.codexApp.RunTurn(ctx, machine, threadID, turnID, spec); !errors.Is(err, errCodexAppServerUnsupported) {
				return res
			}
		}
	case AgentPi:
		if r.piRPC != nil {
			if res, err := r.piRPC.RunTurn(ctx, machine, threadID, turnID, spec); !errors.Is(err, errPiRPCUnsupported) {
				return res
			}
		}
	}

	if _, compacting := compactCommand(spec.Prompt); compacting && (spec.Agent == AgentCodex || spec.Agent == AgentOpenCode || spec.Agent == AgentPi) {
		// Their print modes would send /compact to the model as a message.
		return cliRunResult{ErrMsg: noNativeCompactionText(spec.Agent)}
	}

	if access := r.currentAccessMode(machine, threadID, spec.AccessMode); !printModeKeepsAccess(spec.Agent, access) {
		return cliRunResult{ErrMsg: errCannotAsk}
	}

	res := r.runStructuredAgentCLIOnce(ctx, machine, threadID, turnID, spec)
	// Stale/corrupted session auto-recovery for CLI providers (Claude Code and
	// CLI fallbacks): if resume/fork failed before emitting assistant prose,
	// transparently retry once with a fresh session + prior-turn summary.
	if spec.SessionID != "" && !res.Cancelled && res.ErrMsg != "" && !res.EmittedText && ctx.Err() == nil && isStaleSessionError(res.ErrMsg) {
		retrySpec := spec
		retrySpec.SessionID = ""
		retrySpec.ForkSession = false
		if !agentUsesNativeSurfaceHint(spec.Agent) && strings.TrimSpace(spec.SurfaceHint) != "" {
			retrySpec.InlineSurfaceHint = true
		}
		if prior := spec.resolvePriorContext(); prior != "" {
			retrySpec.Prompt, retrySpec.Skills = spec.applyPriorContext(spec.Prompt, prior)
		}
		retryRes := r.runStructuredAgentCLIOnce(ctx, machine, threadID, turnID, retrySpec)
		if retryRes.ErrMsg != "" && retryRes.SessionID == "" {
			retryRes.SessionInvalid = true
		}
		return retryRes
	}
	if spec.SessionID != "" && res.ErrMsg != "" && isStaleSessionError(res.ErrMsg) {
		res.SessionInvalid = true
	}
	return res
}

// printModeKeepsAccess reports whether an agent's print mode, which nobody can
// answer, still holds back what the access mode holds back. OpenCode and pi run
// every tool there unless told which tools exist.
func printModeKeepsAccess(agent AgentKind, access AccessMode) bool {
	switch agent {
	case AgentOpenCode, AgentGemini: // gemini runs what its settings allow
		return access == AccessFull
	case AgentPi:
		return access != AccessSupervised
	default:
		return true
	}
}

func (r *ThreadRunner) runStructuredAgentCLIOnce(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) cliRunResult {
	defer spec.run.sent() // the message is in its arguments
	inv := buildStructuredAgentCommand(spec)
	binPath, err := exec.LookPath(inv.Bin)
	if err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("%s is not installed on %s", inv.Bin, machine)}
	}

	cmd := exec.Command(binPath, inv.Args...)
	cmd.Dir = spec.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := withWorkspaceEnv(os.Environ())
	if spec.HomeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", spec.HomeDir)
	}
	if len(inv.Env) > 0 {
		env = append(env, inv.Env...)
	}
	cmd.Env = env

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

	if err := startAgent(cmd); err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return cliRunResult{ErrMsg: fmt.Sprintf("failed to start %s: %v", inv.Bin, err)}
	}
	if spec.OnProcessPID != nil && cmd.Process != nil && cmd.Process.Pid > 1 {
		spec.OnProcessPID(cmd.Process.Pid)
		defer spec.OnProcessPID(0)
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

	// Signal the child gracefully (Claude protocol interrupt first with grace
	// wait, then SIGINT -> SIGTERM -> SIGKILL) without ever blocking on
	// stdinWriter.mu first, so a stalled child with a full 64 KiB stdin pipe
	// can never deadlock cancellation (DECISIONS I-2644).
	go func() {
		select {
		case <-ctx.Done():
			if inv.Protocol == "claude" && stdinWriter != nil && inv.KeepStdinOpen {
				// Send protocol-level interrupt first and wait up to 2.5s for Claude
				// to unwind tools and flush valid tool_result JSONL cleanly before
				// escalating to OS signals.
				select {
				case <-initWriteDone:
					go func() {
						req, _ := json.Marshal(map[string]any{
							"type":       "control_request",
							"request_id": "int-" + shortRandHex(4),
							"request":    map[string]any{"subtype": "interrupt"},
						})
						_ = stdinWriter.WriteLine(req)
					}()
					select {
					case <-waitDone:
						return
					case <-time.After(2500 * time.Millisecond):
					}
				default:
				}
			}
			signalPG := func(sig syscall.Signal) {
				procMu.Lock()
				if !procExited && pid > 0 {
					_ = syscall.Kill(-pid, sig)
				}
				procMu.Unlock()
			}
			// Interrupt gracefully first so Claude/CLIs flush session JSONL cleanly.
			signalPG(syscall.SIGINT)
			select {
			case <-waitDone:
				return
			case <-time.After(1800 * time.Millisecond):
			}
			signalPG(syscall.SIGTERM)
			select {
			case <-waitDone:
				return
			case <-time.After(900 * time.Millisecond):
			}
			signalPG(syscall.SIGKILL)
		case <-waitDone:
		}
	}()

	var res cliRunResult
	switch inv.Protocol {
	case "claude":
		if stdinWriter != nil && inv.KeepStdinOpen {
			r.setActiveModeHook(machine, threadID, turnID, func(next AccessMode) {
				select {
				case <-initWriteDone:
				case <-runCtx.Done():
					return
				}
				req := buildClaudeSetPermissionModeRequest("mode-"+shortRandHex(4), next)
				_ = stdinWriter.WriteLine(req)
			})
			defer r.setActiveModeHook(machine, threadID, turnID, nil)
		}
		res = r.consumeClaudeStreamJSON(runCtx, stdoutR, stdinWriter, initWriteDone, machine, threadID, turnID, spec.WorkDir, spec.HomeDir, spec.notifySessionID)
	case "codex":
		res = r.consumeCodexStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
		if isSafeSessionID(spec.SessionID) {
			// A resumed run reports the thread's total, which the thread's
			// earlier turns have already counted.
			res.OutputTokens = 0
		}
	case "agy":
		res = r.consumeAgyStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	case "gemini":
		res = r.consumeGeminiStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir, spec.notifySessionID)
	case "opencode":
		res = r.consumeOpenCodeStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir, spec.notifySessionID)
	case "pi":
		res = r.consumePiStreamJSON(stdoutR, machine, threadID, turnID, spec.WorkDir, spec.HomeDir)
	default:
		r.consumePlainTextStream(stdoutR, machine, threadID, turnID)
	}

	waitErr := <-waitCh
	if stdinWriter != nil {
		// Child has already exited so any blocked stdin write wakes with EPIPE.
		stdinWriter.Close()
	}

	res.SurfaceHintSent = inv.InlineSurfaceHintApplied
	if res.SessionID != "" {
		spec.notifySessionID(res.SessionID)
	}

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
	onSessionIDFn ...func(string),
) cliRunResult {
	var onSessionID func(string)
	if len(onSessionIDFn) > 0 {
		onSessionID = onSessionIDFn[0]
	}
	var res cliRunResult
	var approvalWG sync.WaitGroup
	defer approvalWG.Wait()
	br := bufio.NewReaderSize(stdout, 128<<10)

	var curTurnMu sync.Mutex
	curTurnID := turnID
	getCurTurnID := func() string {
		curTurnMu.Lock()
		defer curTurnMu.Unlock()
		return curTurnID
	}

	if stdinWriter != nil {
		r.setActiveLiveInjector(machine, threadID, turnID, func(in liveMessageInput) error {
			select {
			case <-initWriteDone:
			case <-ctx.Done():
				return errors.New("claude run exited")
			}
			imageAtts, fileAtts := splitAttachments(in.Attachments)
			effective := formatPromptWithAttachments(in.Text, in.Mentions, fileAtts, false)
			payload := buildClaudeStreamInputMessage(effective, imageAtts)
			curTurnMu.Lock()
			prevID := curTurnID
			curTurnID = in.TurnID
			curTurnMu.Unlock()
			if err := stdinWriter.WriteLine(payload); err != nil {
				curTurnMu.Lock()
				if curTurnID == in.TurnID {
					curTurnID = prevID
				}
				curTurnMu.Unlock()
				return err
			}
			return nil
		})
		defer func() {
			r.setActiveLiveInjector(machine, threadID, getCurTurnID(), nil)
		}()
	}

	stepsByID := make(map[string]ToolStep)
	stepTurnID := make(map[string]string)    // stepID -> turnID that owns that step
	substepParent := make(map[string]string) // child callID -> parent callID
	substepsByID := make(map[string]ToolStep)
	asyncSubagents := make(map[string]bool)  // parent tool_use_id -> running in background
	taskToToolUse := make(map[string]string) // claude task_id -> parent tool_use_id
	subagentText := make(map[string]string)  // parent tool_use_id -> latest child assistant text
	activeBackgroundTasks := 0
	waitingForBG := false
	stepOwnerTurn := func(stepID string) string {
		if tid := stepTurnID[stepID]; tid != "" {
			return tid
		}
		return getCurTurnID()
	}
	bgCount := func() int {
		if len(asyncSubagents) > activeBackgroundTasks {
			return len(asyncSubagents)
		}
		return activeBackgroundTasks
	}
	syncBGState := func() {
		cnt := bgCount()
		r.setActiveBackgroundWork(machine, threadID, getCurTurnID(), cnt > 0, cnt)
		if cnt == 0 {
			waitingForBG = false
		}
	}
	markParentActive := func() {
		if waitingForBG {
			waitingForBG = false
			r.setActiveWaitingBackground(machine, threadID, getCurTurnID(), false, bgCount())
		}
	}

	msgOut := make(map[string]int64)
	msgCtx := make(map[string]int64)
	lastMsg := ""
	var rateLimit claudeRateLimitInfo // the newest rate_limit_event
	subagentLimited := false          // that event was about a subagent's request
	limitedSteps := make(map[string]bool)
	compaction := &claudeCompaction{
		r: r, machine: machine, threadID: threadID,
		manualRun: r.isCompactionTurn(machine, threadID, turnID),
	}
	res.compaction = compaction
	modelWindows := make(map[string]int64)
	var measuredTokens int64
	sizeReqID := "" // context usage asked after an automatic compaction
	endReqID := ""  // context usage asked when the turn is over, before stdin closes
	askContextUsage := func(id string) {
		// The pipe can be full while the child is busy: never block the reader.
		go func() { _ = stdinWriter.WriteLine(buildClaudeContextUsageRequest(id)) }()
	}
	var endTimer *time.Timer
	defer func() {
		if endTimer != nil {
			endTimer.Stop()
		}
	}()
	emittedText := false
	emittedTextByTurn := make(map[string]bool)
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
				TerminalReason  string          `json:"terminal_reason"`
				APIError        string          `json:"api_error"`
				LocalCommand    string          `json:"local_command"`
				IsSynthetic     bool            `json:"isSynthetic"`
				Usage           *claudeUsage    `json:"usage"`
				Message         json.RawMessage `json:"message"`
				Event           json.RawMessage `json:"event"`
			}
			activeTID := getCurTurnID()
			if line[0] != '{' {
				// Graceful non-JSON fallback so plain-text output is never dropped.
				markParentActive()
				chunk := string(rawLine)
				if emittedFallback || emittedTextByTurn[activeTID] {
					chunk = "\n" + chunk
				}
				r.emitDelta(machine, threadID, activeTID, chunk)
				emittedFallback = true
				emittedText = true
				emittedTextByTurn[activeTID] = true
				goto nextLine
			}
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
				// Never dump raw JSON objects into chat markdown.
				goto nextLine
			}
			if ev.SessionID != "" {
				if res.SessionID != ev.SessionID && onSessionID != nil {
					onSessionID(ev.SessionID)
				}
				res.SessionID = ev.SessionID
			}

			switch ev.Type {
			case "system":
				if ev.ParentToolUseID != "" && (ev.Subtype == "status" || ev.Subtype == "compact_boundary") {
					goto nextLine // a subagent's context, not the thread's
				}
				switch ev.Subtype {
				case "init":
					markParentActive()
				case "status":
					compaction.status(line, activeTID)
				case "compact_boundary":
					compaction.boundary(line, activeTID)
					// Every size read so far is from before.
					clear(msgCtx)
					lastMsg = ""
					res.ContextTokens = 0
				case "api_retry":
					r.showAgentRetry(machine, threadID, activeTID)
				case "background_tasks_changed":
					var bt struct {
						Tasks []json.RawMessage `json:"tasks"`
					}
					if json.Unmarshal(line, &bt) == nil {
						activeBackgroundTasks = len(bt.Tasks)
						syncBGState()
					}

				case "task_started":
					var ts struct {
						TaskID         string `json:"task_id"`
						ToolUseID      string `json:"tool_use_id"`
						Description    string `json:"description"`
						SubagentType   string `json:"subagent_type"`
						IsBackgrounded bool   `json:"is_backgrounded"`
					}
					if json.Unmarshal(line, &ts) == nil && ts.ToolUseID != "" {
						if ts.TaskID != "" {
							taskToToolUse[ts.TaskID] = ts.ToolUseID
						}
						if ts.IsBackgrounded {
							asyncSubagents[ts.ToolUseID] = true
							syncBGState()
						}
						if parent, ok := stepsByID[ts.ToolUseID]; ok {
							if ts.TaskID != "" {
								parent.SubagentID = ts.TaskID
							}
							if ts.SubagentType != "" && (parent.SubagentRole == "" || parent.SubagentRole == "subagent") {
								parent.SubagentRole = strings.ToLower(truncateUTF8(ts.SubagentType, 32))
							}
							parent.Status = "running"
							parent.SubagentStatus = "running"
							stepsByID[ts.ToolUseID] = parent
							r.emitStep(machine, threadID, stepOwnerTurn(ts.ToolUseID), parent)
						}
					}

				case "task_progress":
					var tp struct {
						TaskID      string `json:"task_id"`
						ToolUseID   string `json:"tool_use_id"`
						Description string `json:"description"`
						Usage       *struct {
							DurationMs int64 `json:"duration_ms"`
						} `json:"usage"`
					}
					if json.Unmarshal(line, &tp) == nil {
						toolUseID := fallbackStr(tp.ToolUseID, taskToToolUse[tp.TaskID])
						if parent, ok := stepsByID[toolUseID]; ok {
							if d := strings.TrimSpace(tp.Description); d != "" {
								parent.Summary = truncateUTF8(d, 120)
							}
							if tp.Usage != nil && tp.Usage.DurationMs > 0 {
								parent.DurationMs = tp.Usage.DurationMs
							}
							parent.Status = "running"
							parent.SubagentStatus = "running"
							stepsByID[toolUseID] = parent
							r.emitStep(machine, threadID, stepOwnerTurn(toolUseID), parent)
						}
					}

				case "task_updated":
					var tu struct {
						TaskID    string `json:"task_id"`
						ToolUseID string `json:"tool_use_id"`
						Patch     *struct {
							Status string `json:"status"`
						} `json:"patch"`
					}
					if json.Unmarshal(line, &tu) == nil && tu.Patch != nil {
						stLow := strings.ToLower(tu.Patch.Status)
						if stLow == "failed" || stLow == "error" || stLow == "stopped" || stLow == "killed" {
							toolUseID := fallbackStr(tu.ToolUseID, taskToToolUse[tu.TaskID])
							delete(asyncSubagents, toolUseID)
							syncBGState()
							if parent, ok := stepsByID[toolUseID]; ok && parent.Status == "running" {
								parent.Status = "error"
								parent.SubagentStatus = "error"
								parent.Summary = ""
								if parent.ErrorMsg == "" {
									parent.ErrorMsg = "Subagent " + stLow
								}
								stepsByID[toolUseID] = parent
								r.emitStep(machine, threadID, stepOwnerTurn(toolUseID), parent)
							}
						}
					}

				case "task_notification":
					var tn struct {
						TaskID    string `json:"task_id"`
						ToolUseID string `json:"tool_use_id"`
						Status    string `json:"status"`
						Summary   string `json:"summary"`
						Usage     *struct {
							DurationMs int64 `json:"duration_ms"`
						} `json:"usage"`
					}
					if json.Unmarshal(line, &tn) == nil {
						toolUseID := fallbackStr(tn.ToolUseID, taskToToolUse[tn.TaskID])
						inBackground := asyncSubagents[toolUseID]
						delete(asyncSubagents, toolUseID)
						syncBGState()
						// A command in the foreground ends with its tool_result.
						if parent, ok := stepsByID[toolUseID]; ok && (parent.Kind == "subagent" || inBackground) {
							stLow := strings.ToLower(strings.TrimSpace(tn.Status))
							if stLow == "completed" || stLow == "ok" || stLow == "success" || stLow == "" {
								parent.Status = "ok"
							} else {
								parent.Status = "error"
							}
							parent.SubagentStatus = parent.Status
							parent.Summary = ""
							if tn.Usage != nil && tn.Usage.DurationMs > 0 {
								parent.DurationMs = tn.Usage.DurationMs
							}
							reply := strings.TrimSpace(fallbackStr(subagentText[toolUseID], cleanClaudeSubagentSummary(tn.Summary)))
							// A command's summary is its description, not its output.
							if reply != "" && parent.Kind == "subagent" {
								parent.Output = truncateUTF8(reply, maxToolOutputLen)
							}
							if parent.Status == "error" && parent.ErrorMsg == "" {
								parent.ErrorMsg = truncateUTF8(fallbackStr(reply, "Subagent "+stLow), 240)
							}
							for i := range parent.Substeps {
								if parent.Substeps[i].Status == "running" {
									parent.Substeps[i].Status = parent.Status
								}
							}
							stepsByID[toolUseID] = parent
							r.emitStep(machine, threadID, stepOwnerTurn(toolUseID), parent)
						}
					}
				}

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
						markParentActive()
						currentStreamMsgID = ""
						if se.Message != nil {
							currentStreamMsgID = se.Message.ID
						}
						streamedTextForMsg = false
						streamedThinkForMsg = false
					case "content_block_start":
						activeBlockType = se.ContentBlock.Type
						if activeBlockType == "thinking" {
							markParentActive()
							activeThinkID = fmt.Sprintf("step-think-%d", lineNum)
							st := ToolStep{
								ID:     activeThinkID,
								Kind:   "think",
								Label:  "Thinking",
								Status: "running",
							}
							stepsByID[activeThinkID] = st
							stepTurnID[activeThinkID] = activeTID
							r.emitStep(machine, threadID, activeTID, st)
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
								r.emitStepDelta(machine, threadID, stepOwnerTurn(activeThinkID), activeThinkID, se.Delta.Thinking)
								streamedThinkForMsg = true
								if currentStreamMsgID != "" {
									streamedThinkByMsgID[currentStreamMsgID] = true
								}
							}
						case "text_delta":
							if se.Delta.Text != "" {
								markParentActive()
								r.emitDelta(machine, threadID, activeTID, se.Delta.Text)
								emittedText = true
								emittedTextByTurn[activeTID] = true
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
							r.emitStep(machine, threadID, stepOwnerTurn(activeThinkID), st)
							activeThinkID = ""
						}
						activeBlockType = ""
					}
				}

			case "control_response":
				if u, ok := parseClaudeContextUsage(line, endReqID); ok {
					endReqID = ""
					rep := u.report(modelWindows)
					measuredTokens = rep.Tokens
					r.reportContext(machine, threadID, activeTID, rep)
					stdinWriter.Close()
				} else if u, ok := parseClaudeContextUsage(line, sizeReqID); ok {
					sizeReqID = ""
					if compaction.wantSize && u.TotalTokens > 0 {
						compaction.wantSize = false
						r.reportContext(machine, threadID, compaction.turnID, u.report(modelWindows))
					}
				}

			case "rate_limit_event":
				rateLimit, subagentLimited = parseClaudeRateLimit(line), false
				compaction.limit = nil
				if rateLimit.Status == "rejected" {
					compaction.limit = rateLimit.limit()
				}
				r.reportUsage(machine, threadID, AgentClaude, rateLimit.windows(), rateLimit.UsingOverage)

			case "control_request":
				var creq claudeControlRequest
				if json.Unmarshal(ev.Request, &creq) == nil && creq.Subtype == "can_use_tool" && ev.RequestID != "" {
					reqID := ev.RequestID
					approvalTID := activeTID
					// Dispatch tool approvals in a goroutine so stdout never
					// stalls or deadlocks on a full pipe while waiting for the user.
					approvalWG.Add(1)
					go func(requestID, targetTID string, req claudeControlRequest) {
						defer approvalWG.Done()
						select {
						case <-initWriteDone:
						case <-ctx.Done():
							return
						}
						_ = r.handleClaudeToolApproval(ctx, machine, threadID, targetTID, requestID, req, stdinWriter)
					}(reqID, approvalTID, creq)
				}

			case "assistant":
				// Claude Code marks a logged-out turn on the event itself, beside
				// the message: "error": "authentication_failed".
				if ev.Error == claudeAuthFailedError && ev.ParentToolUseID == "" {
					res.AuthFailed = true
				}
				if ev.Error == "rate_limit" {
					limit := claudeRefusal(ev.APIError, rateLimit, subagentLimited)
					if limit != nil && ev.ParentToolUseID == "" {
						res.Limit = limit
						goto nextLine // the turn's end says it, once
					}
					if limit != nil {
						// A subagent met the limit. Its parent goes on, and is
						// refused itself if the limit is the whole plan's.
						subagentLimited = true
						limitedSteps[ev.ParentToolUseID] = true
					}
				}
				var msg claudeAssistantMsg
				if json.Unmarshal(ev.Message, &msg) != nil {
					goto nextLine
				}
				// If this assistant event belongs to a subagent, attach its steps under the parent subagent step.
				if ev.ParentToolUseID != "" {
					if parent, hasParent := stepsByID[ev.ParentToolUseID]; hasParent {
						ownerTID := stepOwnerTurn(ev.ParentToolUseID)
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
										r.emitSubstep(machine, threadID, ownerTID, parent.ID, child)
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
									r.emitSubstep(machine, threadID, ownerTID, parent.ID, child)
								}
							case "text":
								if txt := strings.TrimSpace(b.Text); txt != "" && !isPlaceholderAssistantText(txt) {
									subagentText[ev.ParentToolUseID] = txt
								}
							}
						}
						goto nextLine
					}
				}

				markParentActive()
				msgKey := fallbackStr(msg.ID, fmt.Sprintf("stream-%d", lineNum))
				if ctxTok := msg.Usage.contextTotal(); ctxTok > 0 {
					if ctxTok > msgCtx[msgKey] {
						msgCtx[msgKey] = ctxTok
					}
					lastMsg = msgKey
					res.ContextTokens = msgCtx[msgKey]
					if compaction.wantSize {
						compaction.wantSize = false
						r.reportContext(machine, threadID, compaction.turnID, contextReport{Tokens: ctxTok})
					}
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
							stepTurnID[thinkID] = activeTID
							r.emitStep(machine, threadID, activeTID, st)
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
						stepTurnID[callID] = activeTID
						r.emitStep(machine, threadID, activeTID, step)

					case "text":
						if skipStreamedText {
							continue
						}
						txt := b.Text
						if isPlaceholderAssistantText(txt) {
							continue
						}
						if msg.Model == "<synthetic>" && (compaction.localCommand(line, txt) || compaction.failedWith(txt) || strings.HasPrefix(txt, claudeThrashingPrefix)) {
							continue
						}
						if compaction.manualRun {
							continue
						}
						if emittedTextByTurn[activeTID] && !strings.HasPrefix(txt, "\n") {
							r.emitDelta(machine, threadID, activeTID, "\n\n"+txt)
						} else {
							r.emitDelta(machine, threadID, activeTID, txt)
						}
						emittedText = true
						emittedTextByTurn[activeTID] = true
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
				if json.Unmarshal(ev.Message, &msg) != nil || len(msg.Content) == 0 {
					goto nextLine
				}
				if ev.IsSynthetic && ev.ParentToolUseID == "" && compaction.summary(msg.Content) {
					if stdinWriter != nil && !compaction.manualRun {
						sizeReqID = "ctx-" + shortRandHex(4)
						askContextUsage(sizeReqID)
					}
					goto nextLine
				}
				if msg.Content[0] != '[' {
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
							rawSubOut := extractToolResultText(b.Content)
							if child.Kind == "bash" {
								cleaned, exitCode := parseBashOutputAndExitCode(rawSubOut)
								child.Output = captureToolOutput(cleaned, maxToolOutputLen)
								if exitCode != nil {
									child.ExitCode = exitCode
								}
							} else {
								child.Output = captureToolOutput(rawSubOut, maxToolOutputLen)
							}
							if b.IsError || (child.ExitCode != nil && *child.ExitCode != 0) {
								child.Status = "error"
								if child.Kind != "bash" && child.ErrorMsg == "" {
									child.ErrorMsg = captureToolOutput(strings.TrimSpace(rawSubOut), 240)
								}
							} else {
								child.Status = "ok"
							}
							substepsByID[b.ToolUseID] = child
							if parent, hasParent := stepsByID[parentID]; hasParent {
								appendSubstepCapped(&parent, child)
								stepsByID[parentID] = parent
								r.emitSubstep(machine, threadID, stepOwnerTurn(parentID), parent.ID, child)
							}
						}
						continue
					}
					if step, ok := stepsByID[b.ToolUseID]; ok {
						rawOut := extractToolResultText(b.Content)
						ownerTID := stepOwnerTurn(b.ToolUseID)
						// Async Claude Agent/Task launches return an immediate launch-ack tool_result
						// containing internal metadata boilerplate before the subagent has run.
						if step.Kind == "subagent" && !b.IsError && (asyncSubagents[b.ToolUseID] || strings.HasPrefix(strings.TrimSpace(rawOut), "Async agent launched successfully")) {
							asyncSubagents[b.ToolUseID] = true
							step.Status = "running"
							step.SubagentStatus = "running"
							stepsByID[b.ToolUseID] = step
							r.emitStep(machine, threadID, ownerTID, step)
							syncBGState()
							continue
						}
						switch step.Kind {
						case "bash":
							cleaned, exitCode := parseBashOutputAndExitCode(rawOut)
							step.Output = captureToolOutput(cleaned, maxToolOutputLen)
							if exitCode != nil {
								step.ExitCode = exitCode
							}
						case "subagent":
							cleaned := fallbackStr(subagentText[b.ToolUseID], cleanClaudeSubagentSummary(rawOut))
							step.Output = captureToolOutput(cleaned, maxToolOutputLen)
						default:
							step.Output = captureToolOutput(rawOut, maxToolOutputLen)
						}
						if b.IsError || (step.ExitCode != nil && *step.ExitCode != 0) {
							step.Status = "error"
							if step.Kind != "bash" && step.ErrorMsg == "" {
								step.ErrorMsg = captureToolOutput(strings.TrimSpace(rawOut), 240)
							}
						} else {
							step.Status = "ok"
						}
						if step.Kind == "subagent" {
							if limitedSteps[b.ToolUseID] {
								step.Status = "error"
							}
							step.SubagentStatus = step.Status
							step.Summary = ""
						}
						stepsByID[b.ToolUseID] = step
						r.emitStep(machine, threadID, ownerTID, step)
					}
				}

			case "result":
				var mu struct {
					ModelUsage map[string]struct {
						ContextWindow int64 `json:"contextWindow"`
					} `json:"modelUsage"`
				}
				if json.Unmarshal(line, &mu) == nil {
					for m, u := range mu.ModelUsage {
						modelWindows[m] = u.ContextWindow
					}
				}
				if ev.Usage != nil {
					// The result adds up every request of the turn, so after a
					// compaction it says nothing about the size now.
					if res.ContextTokens == 0 && !compaction.compacted {
						if c := ev.Usage.contextTotal(); c > 0 {
							res.ContextTokens = c
						}
					}
					if len(msgOut) == 0 && ev.Usage.OutputTokens > 0 {
						res.OutputTokens = ev.Usage.OutputTokens
					}
				}
				if !ev.IsError {
					// Background work can wake the agent after it was refused.
					// The newest answer is how the turn ended.
					if res.Limit != nil {
						res.ErrMsg, res.Limit = "", nil
						r.setActiveLimited(machine, threadID, nil)
					}
				}
				if ev.IsError {
					res.ErrMsg = strings.TrimSpace(fallbackStr(ev.Result, ev.Error))
					if ev.TerminalReason == "rapid_refill_breaker" {
						res.ErrMsg = "Claude compacted three times in a row and filled its context again each time. Ask it to read less at once, or start a fresh session."
					}
				} else if compaction.manualRun || (compaction.seen && ev.LocalCommand == "compact") {
					// The step already says how it went.
				} else if !emittedTextByTurn[activeTID] && strings.TrimSpace(ev.Result) != "" {
					r.emitDelta(machine, threadID, activeTID, ev.Result)
					emittedText = true
					emittedTextByTurn[activeTID] = true
				}
				// Close stdin only when no background subagents remain active.
				// While background subagents are still running, mark the parent as
				// waiting on background work so follow-up messages inject immediately
				// into stdin instead of queueing or cancelling the subagents.
				if activeBackgroundTasks == 0 && len(asyncSubagents) == 0 {
					waitingForBG = false
					if stdinWriter != nil {
						r.setActiveLiveInjector(machine, threadID, activeTID, nil)
						r.setActiveBackgroundWork(machine, threadID, activeTID, false, 0)
						// Ask how full the context is, then close stdin on the
						// answer or on the timer, whichever comes first.
						if endReqID == "" {
							endReqID = "ctx-" + shortRandHex(4)
							askContextUsage(endReqID)
							endTimer = time.AfterFunc(claudeContextUsageTimeout, stdinWriter.Close)
						}
					}
				} else {
					waitingForBG = true
					if ev.IsError && res.Limit != nil {
						r.setActiveLimited(machine, threadID, res.Limit)
					}
					r.setActiveWaitingBackground(machine, threadID, activeTID, true, bgCount())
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
	if measuredTokens > 0 {
		res.ContextTokens = measuredTokens
	}
	compaction.exited()
	if len(msgOut) > 0 {
		var outSum int64
		for _, v := range msgOut {
			outSum += v
		}
		res.OutputTokens = outSum
	}

	res.EmittedText = emittedText
	finalizeRunningStepsByTurn(r, machine, threadID, getCurTurnID(), stepsByID, stepTurnID, res.ErrMsg != "")
	return res
}

var claudeToolsUsedTagRe = regexp.MustCompile(`(?s)<tools-used-before-summary>.*?</tools-used-before-summary>`)

// cleanClaudeSubagentSummary strips Claude Code's internal `[Subagent hand-back]`
// security frame and `<tools-used-before-summary>` metadata from task_notification.summary.
func cleanClaudeSubagentSummary(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if idx := strings.Index(s, "The report follows:\n"); idx >= 0 {
		body := s[idx+len("The report follows:\n"):]
		lines := strings.Split(body, "\n")
		for i, l := range lines {
			lines[i] = strings.TrimPrefix(l, "  ")
		}
		return strings.TrimSpace(strings.Join(lines, "\n"))
	}
	s = claudeToolsUsedTagRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

// toolPreviewKey holds the line for the card when an agent sends no input.
const toolPreviewKey = "_preview"

func formatToolApprovalPreview(toolName string, rawInput json.RawMessage) string {
	var inMap map[string]any
	if json.Unmarshal(rawInput, &inMap) == nil {
		if line := strMapVal(inMap, toolPreviewKey); line != "" {
			return truncateUTF8(line, 1024)
		}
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
					OutputTokens int64 `json:"output_tokens"`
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
						label = "Run " + truncateUTF8(oneLine, 96)
					}
					fullCmd := captureToolOutput(it.Command, maxToolOutputLen)
					var exitCode *int
					if it.ExitCode != nil {
						v := *it.ExitCode
						exitCode = &v
						if v != 0 {
							status = "error"
						}
					}
					step := ToolStep{
						ID:       "step-" + itemID,
						Kind:     "bash",
						Label:    label,
						Command:  fullCmd,
						Detail:   fullCmd,
						Output:   captureToolOutput(it.AggregatedOutput, maxToolOutputLen),
						ExitCode: exitCode,
						Status:   status,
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
					outText := strings.Join(summary, "\n")
					if outText == "" && rel != "" {
						outText = "Modified " + rel
					}
					step := ToolStep{
						ID:       "step-" + itemID,
						Kind:     "edit",
						Label:    label,
						FilePath: rel,
						Detail:   rel,
						Output:   truncateUTF8(outText, maxToolOutputLen),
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
						Output: captureToolOutput(outStr, maxToolOutputLen),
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
				// input_tokens adds up every call the thread ever made, so it says
				// nothing about the size of the context.
				if ev.Usage != nil {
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

	res.EmittedText = emittedText
	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- Antigravity (`agy`) Stream JSON Consumer ----------

var (
	agyExitCodeRe       = regexp.MustCompile(`^Command exited with code (-?\d+)\.?$`)
	claudeExitCodeRe    = regexp.MustCompile(`^Exit code (-?\d+)\b`)
	agyShowingRe        = regexp.MustCompile(`^Showing lines \d+-\d+ of \d+\s*$`)
	agyReadSummaryRe    = regexp.MustCompile(`^\d+ lines?,\s*\d+ bytes?$`)
	agySubagentConvIDRe = regexp.MustCompile(`"conversationId"\s*:\s*"([0-9a-fA-F-]+)"`)
	agyMsgSenderRe      = regexp.MustCompile(`\[Message\][^\n]*\bsender=([0-9a-fA-F-]+)\b`)
)

func stripAgyTimestamps(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) {
		trimmed := strings.TrimSpace(lines[start])
		if strings.HasPrefix(trimmed, "Created At: ") || strings.HasPrefix(trimmed, "Completed At: ") {
			start++
			continue
		}
		break
	}
	return strings.Join(lines[start:], "\n")
}

// parseBashOutputAndExitCode strips CLI wrapper boilerplate (agy timestamps and
// "Command exited with code N." / "Command output:" headers, or Claude's
// "Exit code N" prefix) and returns the clean stdout/stderr plus any parsed exit code.
func parseBashOutputAndExitCode(raw string) (string, *int) {
	s := stripAgyTimestamps(raw)
	lines := strings.Split(s, "\n")
	var exitCode *int
	idx := 0

	// Skip leading blank lines before checking status header.
	for idx < len(lines) && strings.TrimSpace(lines[idx]) == "" {
		idx++
	}
	if idx < len(lines) {
		head := strings.TrimSpace(lines[idx])
		if m := agyExitCodeRe.FindStringSubmatch(head); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				exitCode = &n
			}
			idx++
			for idx < len(lines) && strings.TrimSpace(lines[idx]) == "" {
				idx++
			}
			if idx < len(lines) && strings.TrimSpace(lines[idx]) == "Command output:" {
				idx++
			}
		} else if m := claudeExitCodeRe.FindStringSubmatch(head); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				exitCode = &n
			}
			rest := strings.TrimSpace(head[len(m[0]):])
			if rest == "" {
				idx++
			} else {
				lines[idx] = rest
			}
		}
	}

	body := strings.TrimRight(strings.Join(lines[idx:], "\n"), " \t\n")
	body = strings.TrimLeft(body, "\n")
	if strings.TrimSpace(body) == "No output from the command." {
		body = ""
	}
	return body, exitCode
}

type agyStreamUsage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
}

type agyToolError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type agyToolInfo struct {
	Name       string         `json:"name"`
	Parameters map[string]any `json:"parameters"`
	Output     string         `json:"output"`
	Error      *agyToolError  `json:"error"`
}

type agySubagentReply struct {
	content   string
	createdAt string
}

// agyTranscriptHydrator incrementally reads agy's companion transcript.jsonl to
// hydrate fields omitted from `agy --output-format stream-json` (write_file Content,
// edit_file Target/Replacement, run_command toolSummary, read_file line contents,
// and invoke_subagent Role/Prompt/conversationId/child steps/replies).
type agyTranscriptHydrator struct {
	homeDir              string
	convID               string
	offset               int64
	toolArgsByStep       map[int]map[string]any
	genericContentByStep map[int]string
	stepCreatedAt        map[int]string
	subagentReplies      map[string]agySubagentReply
	subagentConvIDs      []string
	seenSubagentConvID   map[string]bool
	lastExecutedModel    string
	checkpoints          []agyCheckpoint // compactions read and not yet reported
}

// agyCheckpoint is one compaction, which agy records as a CHECKPOINT row.
type agyCheckpoint struct {
	stepIndex  int
	startedAt  time.Time
	summary    string
	durationMs int64
}

func newAgyTranscriptHydrator(homeDir string) *agyTranscriptHydrator {
	return &agyTranscriptHydrator{
		homeDir:              homeDir,
		toolArgsByStep:       make(map[int]map[string]any),
		genericContentByStep: make(map[int]string),
		stepCreatedAt:        make(map[int]string),
		subagentReplies:      make(map[string]agySubagentReply),
		seenSubagentConvID:   make(map[string]bool),
	}
}

func (h *agyTranscriptHydrator) setConversation(convID string) {
	if convID != "" && h.convID == "" {
		h.convID = convID
	}
}

func (h *agyTranscriptHydrator) transcriptPath() string {
	return agyTranscriptPathFor(h.homeDir, h.convID)
}

func agyTranscriptPathFor(homeDir, convID string) string {
	if homeDir == "" || convID == "" {
		return ""
	}
	if strings.ContainsAny(convID, "/\\") || strings.Contains(convID, "..") {
		return ""
	}
	return filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs", "transcript.jsonl")
}

func (h *agyTranscriptHydrator) takeCheckpoints() []agyCheckpoint {
	found := h.checkpoints
	h.checkpoints = nil
	return found
}

// agyCheckpointSummary cuts agy's summary out of the text it resumes from. The
// rest of that text is agy's notes to itself.
func agyCheckpointSummary(content string) string {
	_, rest, ok := strings.Cut(content, "<summary>")
	if !ok {
		return ""
	}
	summary, _, ok := strings.Cut(rest, "</summary>")
	if !ok {
		return ""
	}
	return strings.TrimSpace(summary)
}

// fullCheckpointContent returns a CHECKPOINT row's text from
// transcript_full.jsonl, for a row transcript.jsonl cuts at 4 KB. It reads the
// file's last 2 MiB: the row was written moments ago.
func (h *agyTranscriptHydrator) fullCheckpointContent(stepIndex int) string {
	p := h.transcriptPath()
	if p == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(filepath.Dir(p), "transcript_full.jsonl"))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	const tail = 2 << 20
	if info, err := f.Stat(); err == nil && info.Size() > tail {
		if _, err := f.Seek(-tail, io.SeekEnd); err != nil {
			return ""
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, tail))
	if err != nil {
		return ""
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"CHECKPOINT"`)) {
			continue
		}
		var row struct {
			StepIndex int    `json:"step_index"`
			Type      string `json:"type"`
			Content   string `json:"content"`
		}
		if json.Unmarshal(line, &row) == nil && row.Type == "CHECKPOINT" && row.StepIndex == stepIndex {
			return row.Content
		}
	}
	return ""
}

func parseAgySubagentSystemMessage(raw string) (senderID, content string) {
	m := agyMsgSenderRe.FindStringSubmatch(raw)
	if len(m) != 2 {
		return "", ""
	}
	senderID = m[1]
	idx := strings.Index(raw, "content=")
	if idx < 0 {
		return senderID, ""
	}
	body := raw[idx+len("content="):]
	if end := strings.Index(body, "</SYSTEM_MESSAGE>"); end >= 0 {
		body = body[:end]
	}
	return senderID, strings.TrimSpace(body)
}

// fastForwardToEOF advances the hydrator offset to the current end of
// transcript.jsonl in O(1) without reading prior turns into memory.
func (h *agyTranscriptHydrator) fastForwardToEOF() {
	p := h.transcriptPath()
	if p == "" {
		return
	}
	info, err := os.Stat(p)
	if err != nil {
		return
	}
	if info.Size() > h.offset {
		h.offset = info.Size()
	}
}

func (h *agyTranscriptHydrator) refresh() {
	p := h.transcriptPath()
	if p == "" {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() <= h.offset {
		return
	}
	if h.offset > 0 {
		if _, err := f.Seek(h.offset, io.SeekStart); err != nil {
			return
		}
	}
	data, err := io.ReadAll(f)
	if err != nil || len(data) == 0 {
		return
	}
	// Only advance offset through the last complete newline so partial lines aren't dropped.
	lastNL := bytes.LastIndexByte(data, '\n')
	if lastNL < 0 {
		return
	}
	complete := data[:lastNL+1]
	h.offset += int64(len(complete))

	for _, rawLine := range bytes.Split(complete, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row struct {
			StepIndex int      `json:"step_index"`
			Type      string   `json:"type"`
			CreatedAt string   `json:"created_at"`
			Content   string   `json:"content"`
			Truncated []string `json:"truncated_fields"`
			Model     string   `json:"model"`
			ToolCalls []struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		if row.CreatedAt != "" && row.StepIndex > 0 {
			h.stepCreatedAt[row.StepIndex] = row.CreatedAt
		}
		createdAt, _ := time.Parse(time.RFC3339, row.CreatedAt)
		if n := len(h.checkpoints); n > 0 && h.checkpoints[n-1].durationMs == 0 && row.Type == "PLANNER_RESPONSE" {
			// agy stamps the row when it starts, so the reply after it ends it.
			if at := h.checkpoints[n-1].startedAt; !at.IsZero() && createdAt.After(at) {
				h.checkpoints[n-1].durationMs = createdAt.Sub(at).Milliseconds()
			}
		}
		switch row.Type {
		case "CHECKPOINT":
			content := row.Content
			if len(row.Truncated) > 0 {
				content = h.fullCheckpointContent(row.StepIndex)
			}
			h.checkpoints = append(h.checkpoints, agyCheckpoint{stepIndex: row.StepIndex, startedAt: createdAt, summary: agyCheckpointSummary(content)})
		case "PLANNER_RESPONSE":
			if m := strings.TrimSpace(row.Model); m != "" {
				h.lastExecutedModel = m
			}
			for i, tc := range row.ToolCalls {
				if len(tc.Args) > 0 {
					h.toolArgsByStep[row.StepIndex+1+i] = normalizeAgyArgs(tc.Args)
				}
			}
		case "GENERIC":
			if row.Content != "" {
				cleaned := stripAgyTimestamps(row.Content)
				h.genericContentByStep[row.StepIndex] = cleaned
				if m := agySubagentConvIDRe.FindStringSubmatch(cleaned); len(m) == 2 && !h.seenSubagentConvID[m[1]] {
					h.seenSubagentConvID[m[1]] = true
					h.subagentConvIDs = append(h.subagentConvIDs, m[1])
				}
			}
		case "SYSTEM_MESSAGE":
			if sender, body := parseAgySubagentSystemMessage(row.Content); sender != "" {
				h.subagentReplies[sender] = agySubagentReply{
					content:   body,
					createdAt: row.CreatedAt,
				}
			}
		}
	}
}

// hydrateAgyChildTranscript reads a spawned agy subagent's companion transcript.jsonl
// (capped at 2 MiB) and extracts its tool steps and send_message reply.
func hydrateAgyChildTranscript(homeDir, childID, workDir string) ([]ToolStep, string) {
	p := agyTranscriptPathFor(homeDir, childID)
	if p == "" {
		return nil, ""
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, ""
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 2<<20))
	if err != nil || len(data) == 0 {
		return nil, ""
	}

	type childCall struct {
		name string
		args map[string]any
	}
	callsByStep := make(map[int]childCall)
	var stepOrder []int
	genericByStep := make(map[int]struct {
		content string
		status  string
		errMsg  string
	})
	fallbackReply := ""

	for _, rawLine := range bytes.Split(data, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row struct {
			StepIndex int    `json:"step_index"`
			Type      string `json:"type"`
			Status    string `json:"status"`
			Error     string `json:"error"`
			Content   string `json:"content"`
			ToolCalls []struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		switch row.Type {
		case "PLANNER_RESPONSE":
			for i, tc := range row.ToolCalls {
				idx := row.StepIndex + 1 + i
				norm := normalizeAgyArgs(tc.Args)
				if strings.EqualFold(tc.Name, "send_message") {
					if msg := strings.TrimSpace(strMapVal(norm, "Message", "message")); msg != "" {
						fallbackReply = msg
					}
					continue
				}
				if _, seen := callsByStep[idx]; !seen {
					stepOrder = append(stepOrder, idx)
				}
				callsByStep[idx] = childCall{name: tc.Name, args: norm}
			}
		case "GENERIC":
			genericByStep[row.StepIndex] = struct {
				content string
				status  string
				errMsg  string
			}{
				content: stripAgyTimestamps(row.Content),
				status:  strings.ToUpper(row.Status),
				errMsg:  strings.TrimSpace(row.Error),
			}
		}
	}

	var parentStub ToolStep
	for _, idx := range stepOrder {
		call := callsByStep[idx]
		gen, hasGen := genericByStep[idx]
		running := !hasGen || gen.status == "" || gen.status == "ACTIVE" || gen.status == "RUNNING"
		sub := buildSemanticToolStep(fmt.Sprintf("%s-%d", childID[:min(8, len(childID))], idx), call.name, call.args, "", workDir, homeDir, running)
		if hasGen {
			if gen.status == "ERROR" || gen.status == "FAILED" || gen.errMsg != "" {
				sub.Status = "error"
				sub.ErrorMsg = captureToolOutput(fallbackStr(gen.errMsg, strings.TrimSpace(gen.content)), 240)
				if sub.Output == "" {
					sub.Output = captureToolOutput(fallbackStr(gen.errMsg, gen.content), maxToolOutputLen)
				}
			} else {
				sub.Status = "ok"
			}
			if gen.content != "" {
				switch sub.Kind {
				case "bash":
					cleaned, exitCode := parseBashOutputAndExitCode(gen.content)
					sub.Output = captureToolOutput(cleaned, maxToolOutputLen)
					if exitCode != nil {
						sub.ExitCode = exitCode
						if *exitCode != 0 {
							sub.Status = "error"
						}
					}
				case "read":
					if sub.Status != "error" {
						sub.Output = captureToolOutput(stripAgyReadHeader(gen.content), maxToolOutputLen)
					}
				default:
					if sub.Kind != "write" && sub.Kind != "edit" {
						sub.Output = captureToolOutput(gen.content, maxToolOutputLen)
					}
				}
			}
		}
		appendSubstepCapped(&parentStub, sub)
	}
	return parentStub.Substeps, fallbackReply
}

// hydrateSubagentStep refreshes a subagent ToolStep's child steps and final reply
// using its SubagentID (works for both stream-json and ACP transports).
func (h *agyTranscriptHydrator) hydrateSubagentStep(st *ToolStep, workDir, homeDir string) bool {
	if h == nil || st == nil || st.Kind != "subagent" || st.SubagentID == "" {
		return false
	}
	changed := false
	subs, fallbackReply := hydrateAgyChildTranscript(homeDir, st.SubagentID, workDir)
	if len(subs) > 0 && (len(subs) != len(st.Substeps) || subs[len(subs)-1].Status != st.Substeps[len(st.Substeps)-1].Status) {
		st.Substeps = subs
		changed = true
	}
	if reply, done := h.subagentReplies[st.SubagentID]; done {
		if st.Status != "ok" {
			st.Status = "ok"
			st.SubagentStatus = "ok"
			st.Summary = ""
			changed = true
		}
		if out := strings.TrimSpace(fallbackStr(reply.content, fallbackReply)); out != "" && st.Output != truncateUTF8(out, maxToolOutputLen) {
			st.Output = truncateUTF8(out, maxToolOutputLen)
			changed = true
		}
	} else if st.Status == "running" {
		if len(subs) > 0 {
			latest := subs[len(subs)-1].Label
			if latest != "" && st.Summary != latest {
				st.Summary = latest
				changed = true
			}
		}
		if fallbackReply != "" && st.Output == "" {
			st.Output = truncateUTF8(fallbackReply, maxToolOutputLen)
			changed = true
		}
	}
	return changed
}

func (h *agyTranscriptHydrator) hydrateStep(stepIndex int, st *ToolStep, workDir, homeDir string) bool {
	if h == nil || stepIndex <= 0 || st == nil {
		return false
	}
	changed := false
	if args, ok := h.toolArgsByStep[stepIndex]; ok {
		switch st.Kind {
		case "subagent":
			if role := strMapVal(args, "TypeName", "subagent_type", "role", "type"); role != "" {
				normRole := strings.ToLower(truncateUTF8(role, 32))
				if st.SubagentRole == "" || st.SubagentRole == "subagent" || st.SubagentRole != normRole {
					st.SubagentRole = normRole
					changed = true
				}
			}
			if desc := strMapVal(args, "Role", "description", "task", "Task", "Prompt", "prompt"); desc != "" {
				lbl := truncateUTF8(strings.Join(strings.Fields(desc), " "), 72)
				if st.Label != lbl {
					st.Label = lbl
					changed = true
				}
			}
			if prompt := strMapVal(args, "Prompt", "prompt", "task", "Task"); prompt != "" && st.Detail == "" {
				st.Detail = truncateUTF8(prompt, maxToolOutputLen)
				changed = true
			}
		case "write":
			if st.NewString == "" {
				if content := strMapVal(args, "Content", "content", "CodeContent", "text"); content != "" {
					st.NewString = truncateUTF8(content, maxToolOutputLen)
					changed = true
				}
			}
		case "edit":
			if st.OldString == "" && st.NewString == "" {
				oldS := strMapVal(args, "Target", "old_string", "oldString", "TargetContent")
				newS := strMapVal(args, "Replacement", "new_string", "newString", "ReplacementContent")
				if oldS != "" || newS != "" {
					st.OldString = truncateUTF8(oldS, maxToolOutputLen)
					st.NewString = truncateUTF8(newS, maxToolOutputLen)
					changed = true
				}
			}
		case "bash":
			if st.Summary == "" {
				if sum := strMapVal(args, "toolSummary", "description", "Description"); sum != "" {
					st.Summary = truncateUTF8(strings.Join(strings.Fields(sum), " "), 120)
					changed = true
				}
			}
			if st.Command == "" {
				if cmd := strMapVal(args, "CommandLine", "command", "cmd"); cmd != "" {
					st.Command = truncateUTF8(cmd, maxToolOutputLen)
					if st.Detail == "" {
						st.Detail = st.Command
					}
					changed = true
				}
			}
		case "read":
			if st.StartLine == 0 {
				if v := intMapVal(args, "StartLine", "start_line", "offset"); v > 0 {
					st.StartLine = v
					changed = true
				}
			}
			if st.EndLine == 0 {
				if v := intMapVal(args, "EndLine", "end_line"); v > 0 {
					st.EndLine = v
					changed = true
				}
			}
		}
		if st.FilePath == "" {
			if fp := strMapVal(args, "Path", "file_path", "path", "TargetFile"); fp != "" {
				st.FilePath = relativizeToolPath(fp, workDir, homeDir)
				changed = true
			}
		}
	}

	if st.Kind == "subagent" {
		if st.SubagentID == "" {
			if content, ok := h.genericContentByStep[stepIndex]; ok {
				if m := agySubagentConvIDRe.FindStringSubmatch(content); len(m) == 2 {
					st.SubagentID = m[1]
					changed = true
				}
			}
		}
		if st.SubagentID != "" {
			subs, fallbackReply := hydrateAgyChildTranscript(homeDir, st.SubagentID, workDir)
			if len(subs) > 0 && (len(subs) != len(st.Substeps) || subs[len(subs)-1].Status != st.Substeps[len(st.Substeps)-1].Status) {
				st.Substeps = subs
				changed = true
			}
			if reply, done := h.subagentReplies[st.SubagentID]; done {
				if st.Status != "ok" {
					st.Status = "ok"
					st.SubagentStatus = "ok"
					st.Summary = ""
					changed = true
				}
				if out := strings.TrimSpace(fallbackStr(reply.content, fallbackReply)); out != "" && st.Output != truncateUTF8(out, maxToolOutputLen) {
					st.Output = truncateUTF8(out, maxToolOutputLen)
					changed = true
				}
				if launchTS := h.stepCreatedAt[stepIndex]; launchTS != "" && reply.createdAt != "" {
					if dur := tsDiffMs(launchTS, reply.createdAt); dur > 0 && st.DurationMs != dur {
						st.DurationMs = dur
						changed = true
					}
				}
			} else if st.Status == "running" {
				if len(subs) > 0 {
					latest := subs[len(subs)-1].Label
					if latest != "" && st.Summary != latest {
						st.Summary = latest
						changed = true
					}
				}
				if fallbackReply != "" && st.Output == "" {
					st.Output = truncateUTF8(fallbackReply, maxToolOutputLen)
					changed = true
				}
			}
		}
	}

	if st.Kind == "read" && st.Status != "error" {
		trimmedOut := strings.TrimSpace(st.Output)
		if trimmedOut == "" || agyReadSummaryRe.MatchString(trimmedOut) {
			if content, ok := h.genericContentByStep[stepIndex]; ok {
				body := stripAgyReadHeader(content)
				if body != "" {
					st.Output = truncateUTF8(body, maxToolOutputLen)
					changed = true
				}
			}
		}
	}
	return changed
}

func intMapVal(m map[string]any, keys ...string) int {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case float64:
			return int(v)
		case int:
			return v
		case int64:
			return int(v)
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return int(n)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return 0
}

func stripAgyReadHeader(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	idx := 0
	for idx < len(lines) && strings.TrimSpace(lines[idx]) == "" {
		idx++
	}
	if idx < len(lines) && agyShowingRe.MatchString(strings.TrimSpace(lines[idx])) {
		idx++
	}
	return strings.TrimRight(strings.Join(lines[idx:], "\n"), "\n")
}

func (r *ThreadRunner) consumeAgyStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string) cliRunResult {
	var res cliRunResult
	br := bufio.NewReaderSize(stdout, 128<<10)
	stepsByID := make(map[string]ToolStep)
	stepIndexByKey := make(map[string]int)
	stepEmittedText := make(map[int]bool)
	hydrator := newAgyTranscriptHydrator(homeDir)
	emittedText := false
	stepUsageSeen := false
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
					ToolInfo       *agyToolInfo    `json:"tool_info"`
					Args           map[string]any  `json:"args"`
					Input          map[string]any  `json:"input"`
					Output         string          `json:"output"`
					Error          json.RawMessage `json:"error"`
					DurationSec    float64         `json:"duration_seconds"`
					Usage          *agyStreamUsage `json:"usage"`
				} `json:"step_update"`
				Result *struct {
					ConversationID string          `json:"conversation_id"`
					Status         string          `json:"status"`
					Response       string          `json:"response"`
					Error          string          `json:"error"`
					NumTurns       int             `json:"num_turns"`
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
				hydrator.setConversation(ev.ConversationID)
			}

			switch ev.Event {
			case "init":
				if ev.ConversationID != "" {
					res.SessionID = ev.ConversationID
					hydrator.setConversation(ev.ConversationID)
				}

			case "step_update":
				su := ev.StepUpdate
				if su == nil {
					goto nextLine
				}
				if su.ConversationID != "" {
					res.SessionID = su.ConversationID
					hydrator.setConversation(su.ConversationID)
				}
				if su.StepType == "checkpoint" {
					// One step, sent when the compaction is over. Its usage is
					// the request for the summary, not the thread.
					if strings.EqualFold(su.State, "DONE") {
						r.startCompaction(machine, threadID, turnID, compactionAuto, "")
						hydrator.refresh()
						done := compactionResult{DurationMs: int64(su.DurationSec * 1000)}
						for _, cp := range hydrator.takeCheckpoints() {
							if cp.stepIndex == su.StepIndex {
								done.Summary = cp.summary
							}
						}
						r.finishCompaction(machine, threadID, turnID, done)
						res.ContextTokens = 0
						stepUsageSeen = true
					}
					goto nextLine
				}
				if su.Usage != nil {
					if c := su.Usage.InputTokens + su.Usage.CacheReadTokens; c > 0 {
						res.ContextTokens = c
						stepUsageSeen = true
						r.reportContext(machine, threadID, turnID, contextReport{Tokens: c})
					}
					if su.Usage.OutputTokens > 0 {
						res.OutputTokens += su.Usage.OutputTokens
						stepUsageSeen = true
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

				toolName := su.ToolName
				if toolName == "" && su.ToolInfo != nil {
					toolName = su.ToolInfo.Name
				}
				isToolStep := toolName != "" || su.ToolInfo != nil || su.StepType == "tool" || su.StepType == "subagent" || su.StepType == "tool_call" || su.StepType == "tool_use"
				if isToolStep {
					key := fallbackStr(su.ToolCallID, fmt.Sprintf("agy-tool-%d", su.StepIndex))
					var args map[string]any
					if su.ToolInfo != nil && len(su.ToolInfo.Parameters) > 0 {
						args = su.ToolInfo.Parameters
					} else if len(su.Args) > 0 {
						args = su.Args
					} else if len(su.Input) > 0 {
						args = su.Input
					}
					normArgs := normalizeAgyArgs(args)

					st, exists := stepsByID[key]
					if !exists {
						effectiveTool := toolName
						if effectiveTool == "" && su.StepType == "subagent" {
							effectiveTool = "invoke_subagent"
						}
						st = buildSemanticToolStep(key, effectiveTool, normArgs, "", workDir, homeDir, status == "running")
						if su.StepIndex > 0 {
							stepIndexByKey[key] = su.StepIndex
						}
					} else if len(normArgs) > 0 && st.FilePath == "" && st.Command == "" && st.Detail == "" {
						// Enrich if ACTIVE lacked parameters and DONE supplied them.
						rebuilt := buildSemanticToolStep(key, toolName, normArgs, "", workDir, homeDir, status == "running")
						rebuilt.Output = st.Output
						rebuilt.DurationMs = st.DurationMs
						st = rebuilt
					}

					rawOut := su.Output
					if su.ToolInfo != nil && su.ToolInfo.Output != "" {
						rawOut = su.ToolInfo.Output
					}
					errMsg := ""
					if su.ToolInfo != nil && su.ToolInfo.Error != nil && strings.TrimSpace(su.ToolInfo.Error.Message) != "" {
						errMsg = strings.TrimSpace(su.ToolInfo.Error.Message)
					} else if len(bytes.TrimSpace(su.Error)) > 0 {
						var s string
						if json.Unmarshal(su.Error, &s) == nil {
							errMsg = strings.TrimSpace(s)
						} else {
							var obj agyToolError
							if json.Unmarshal(su.Error, &obj) == nil {
								errMsg = strings.TrimSpace(obj.Message)
							}
						}
					}

					if rawOut != "" {
						if st.Kind == "bash" {
							cleaned, exitCode := parseBashOutputAndExitCode(rawOut)
							st.Output = captureToolOutput(cleaned, maxToolOutputLen)
							if exitCode != nil {
								st.ExitCode = exitCode
								if *exitCode != 0 {
									status = "error"
								}
							}
						} else if st.Kind != "subagent" {
							st.Output = captureToolOutput(stripAgyTimestamps(rawOut), maxToolOutputLen)
						}
					}
					if errMsg != "" {
						st.ErrorMsg = captureToolOutput(errMsg, 240)
						if st.Output == "" {
							st.Output = captureToolOutput(errMsg, maxToolOutputLen)
						}
						status = "error"
					}

					// In agy 1.5.20, invoke_subagent emits state=DONE immediately upon launching
					// the background child conversation. Keep running until parent SYSTEM_MESSAGE
					// delivers the child's reply (hydrated below) or the parent turn finishes.
					if st.Kind == "subagent" && status == "ok" && su.StepType == "subagent" {
						status = "running"
					}

					st.Status = status
					if st.Kind == "subagent" {
						st.SubagentStatus = status
					}
					if su.DurationSec > 0 && st.Kind != "subagent" {
						st.DurationMs = int64(su.DurationSec * 1000)
					}

					// Hydrate fields omitted by agy stream-json (write/edit diffs, read contents, bash toolSummary, subagent child work).
					if su.StepIndex > 0 {
						hydrator.refresh()
						hydrator.hydrateStep(su.StepIndex, &st, workDir, homeDir)
					}

					stepsByID[key] = st
					r.emitStep(machine, threadID, turnID, st)
				} else if su.StepType == "system_message" || su.StepType == "agent_response" {
					// Re-check any running agy subagents when parent receives system_message or resumes speaking.
					hasRunningSub := false
					for _, st := range stepsByID {
						if st.Kind == "subagent" && st.Status == "running" {
							hasRunningSub = true
							break
						}
					}
					if hasRunningSub {
						hydrator.refresh()
						for key, stepIdx := range stepIndexByKey {
							st, ok := stepsByID[key]
							if !ok || st.Kind != "subagent" || st.Status != "running" {
								continue
							}
							if hydrator.hydrateStep(stepIdx, &st, workDir, homeDir) {
								stepsByID[key] = st
								r.emitStep(machine, threadID, turnID, st)
							}
						}
					}
				}

				if su.TextDelta != "" {
					if strings.TrimSpace(su.TextDelta) != "" || stepEmittedText[su.StepIndex] {
						r.emitDelta(machine, threadID, turnID, su.TextDelta)
						stepEmittedText[su.StepIndex] = true
						emittedText = true
					}
				}

			case "result":
				if ev.Result != nil {
					if ev.Result.ConversationID != "" {
						res.SessionID = ev.Result.ConversationID
						hydrator.setConversation(ev.Result.ConversationID)
					}
					// Only use result.usage as fallback on single-turn runs where no step_update.usage arrived
					// (result.usage is cumulative across all calls and prior resumed turns in agy 1.5.20).
					if !stepUsageSeen && ev.Result.Usage != nil && ev.Result.NumTurns <= 1 {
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

	// Final hydration pass in case transcript.jsonl flushed slightly after tool DONE events.
	hydrator.refresh()
	if hydrator.lastExecutedModel != "" {
		res.ExecutedModel = hydrator.lastExecutedModel
	}
	for key, stepIdx := range stepIndexByKey {
		st, ok := stepsByID[key]
		if !ok {
			continue
		}
		if hydrator.hydrateStep(stepIdx, &st, workDir, homeDir) {
			stepsByID[key] = st
			r.emitStep(machine, threadID, turnID, st)
		}
	}

	res.EmittedText = emittedText
	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- Gemini CLI Stream JSON Consumer ----------

func (r *ThreadRunner) consumeGeminiStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string, onSessionIDFn ...func(string)) cliRunResult {
	var onSessionID func(string)
	if len(onSessionIDFn) > 0 {
		onSessionID = onSessionIDFn[0]
	}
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
				if res.SessionID != ev.SessionID && onSessionID != nil {
					onSessionID(ev.SessionID)
				}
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
					step.Output = captureToolOutput(out, maxToolOutputLen)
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
					// input_tokens holds the cached part, and adds up every
					// model call of the turn: it is the size of the context
					// only when there was one.
					if len(stepsByID) == 0 {
						res.ContextTokens = ev.Stats.InputTokens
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

	res.EmittedText = emittedText
	finalizeRunningSteps(r, machine, threadID, turnID, stepsByID, res.ErrMsg != "")
	return res
}

// ---------- OpenCode Stream JSON Consumer ----------

func (r *ThreadRunner) consumeOpenCodeStreamJSON(stdout io.Reader, machine, threadID, turnID, workDir, homeDir string, onSessionIDFn ...func(string)) cliRunResult {
	var onSessionID func(string)
	if len(onSessionIDFn) > 0 {
		onSessionID = onSessionIDFn[0]
	}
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
				if res.SessionID != ev.SessionID && onSessionID != nil {
					onSessionID(ev.SessionID)
				}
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
						st.Output = captureToolOutput(outStr, maxToolOutputLen)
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
					tok := ev.Part.Tokens
					if c := tok.Input + tok.Output + tok.Reasoning + tok.Cache.Read + tok.Cache.Write; c > 0 {
						res.ContextTokens = c
						r.reportContext(machine, threadID, turnID, contextReport{Tokens: c})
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

	res.EmittedText = emittedText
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
					Usage *piUsage `json:"usage"`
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
						st.Output = captureToolOutput(txt, maxToolOutputLen)
						stepsByID[ev.ToolCallID] = st
						r.emitStep(machine, threadID, turnID, st)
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
					r.emitStep(machine, threadID, turnID, st)
				}

			case "compaction_start", "compaction_end":
				if compacted, _ := r.notePiCompaction(machine, threadID, turnID, line); compacted {
					res.ContextTokens = 0
				}

			case "message_end":
				if ev.Message != nil && ev.Message.Usage != nil {
					if c := ev.Message.Usage.contextSize(); c > 0 {
						res.ContextTokens = c
						r.reportContext(machine, threadID, turnID, contextReport{Tokens: c})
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

	res.EmittedText = emittedText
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
	finalizeRunningStepsByTurn(r, machine, threadID, turnID, stepsByID, nil, hasErr)
}

func finalizeRunningStepsByTurn(r *ThreadRunner, machine, threadID, fallbackTurnID string, stepsByID map[string]ToolStep, stepTurnID map[string]string, hasErr bool) {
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
			targetTurnID := fallbackTurnID
			if stepTurnID != nil && stepTurnID[id] != "" {
				targetTurnID = stepTurnID[id]
			}
			r.emitStep(machine, threadID, targetTurnID, st)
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
