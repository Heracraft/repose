package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultAsideTimeout        = 55 * time.Second
	maxConcurrentAsideRequests = 4
	maxAsideQuestionBytes      = 16 << 10
	maxAsideContextBytes       = 12 << 10
	maxAsideOutputBytes        = 256 << 10
	maxAsideStderrBytes        = 8 << 10
	maxAsideRecentTurns        = 10
)

type asideRunSpec struct {
	Agent    AgentKind
	Model    string
	WorkDir  string
	HomeDir  string
	Prompt   string
	Question string
}

type asideInvocation struct {
	Bin      string
	Args     []string
	Protocol string
}

type asideExecResult struct {
	AnswerMD      string
	ExecutedModel string
}

func (s *Server) handleThreadAside(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	s.serveAside(w, r, m, id)
}

func (s *Server) handleMachineAside(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) {
		writeJSONError(w, http.StatusBadRequest, "invalid machine target")
		return
	}
	s.serveAside(w, r, m, "")
}

func (s *Server) serveAside(w http.ResponseWriter, r *http.Request, machine, threadID string) {
	if !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req AsideQuestionRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	question := strings.TrimSpace(req.Question)
	if question == "" {
		writeJSONError(w, http.StatusBadRequest, "question is required")
		return
	}
	if len(question) > maxAsideQuestionBytes {
		writeJSONError(w, http.StatusBadRequest, "question is too long")
		return
	}
	req.Question = question

	s.asides.Add(1)
	defer s.asides.Add(-1)
	if s.asideSem != nil {
		select {
		case s.asideSem <- struct{}{}:
			defer func() { <-s.asideSem }()
		default:
			writeJSONError(w, http.StatusTooManyRequests, "too many side questions running")
			return
		}
	}

	timeout := s.asideTimeout
	if timeout <= 0 {
		timeout = defaultAsideTimeout
	}
	runCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	resp, err := s.runner.askAside(runCtx, machine, threadID, req, s.asideExecFn)
	if err != nil {
		switch {
		case errors.Is(err, errThreadNotFound):
			writeJSONError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, context.DeadlineExceeded):
			writeJSONError(w, http.StatusGatewayTimeout, "side question timed out")
		case errors.Is(err, context.Canceled):
			writeJSONError(w, 499, "side question cancelled")
		default:
			writeJSONError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// askAside answers an ephemeral read-only side question using a point-in-time
// snapshot of the thread (or machine workspace when threadID is empty).
// It never acquires active-turn ownership, never mutates thread history or
// provider session state, and works while the main thread is streaming.
func (r *ThreadRunner) askAside(
	ctx context.Context,
	machine, threadID string,
	req AsideQuestionRequest,
	execOverride func(context.Context, asideRunSpec) (asideExecResult, error),
) (AsideQuestionResponse, error) {
	start := time.Now()

	var threadSnap *ThreadDetail
	if threadID != "" {
		td, err := r.GetThread(ctx, machine, threadID)
		if err != nil {
			return AsideQuestionResponse{}, err
		}
		for i := range td.Turns {
			td.Turns[i] = r.redactor.ScrubTurn(td.Turns[i], true)
		}
		threadSnap = &td
	}

	agent := normalizeAsideAgent(req.Agent)
	if agent == "" && threadSnap != nil {
		agent = normalizeAsideAgent(threadSnap.Agent)
	}
	if agent == "" {
		agent = AgentClaude
	}

	model := strings.TrimSpace(req.Model)
	if model == "" && threadSnap != nil && normalizeAsideAgent(threadSnap.Agent) == agent {
		model = strings.TrimSpace(threadSnap.Model)
	}
	if model == "" {
		model = r.defaultModelForMachine(ctx, machine, agent)
	}

	workDir := r.fleet.LocalRepo()
	branch := ""
	if threadSnap != nil {
		if strings.TrimSpace(threadSnap.Worktree) != "" {
			workDir = threadSnap.Worktree
		}
		branch = strings.TrimSpace(threadSnap.Branch)
	} else if r.fleet.IsLocal(machine) {
		worktrees := DiscoverWorktrees(ctx, r.fleet.LocalRepo())
		workDir = ResolveWorktreeByNameOrPath(req.Worktree, worktrees, r.fleet.LocalRepo())
		_, branch = ResolveWorktreeForPath(workDir, worktrees)
	} else if m, ok := r.fleet.Get(machine); ok {
		workDir = m.DefaultRepo
	}

	prompt := buildAsidePrompt(threadSnap, machine, workDir, branch, req.Question)
	homeDir := ""
	if r.scanner != nil {
		homeDir = r.scanner.homeDir
	}

	spec := asideRunSpec{
		Agent:    agent,
		Model:    model,
		WorkDir:  workDir,
		HomeDir:  homeDir,
		Prompt:   prompt,
		Question: req.Question,
	}

	var (
		res asideExecResult
		err error
	)
	if execOverride != nil {
		res, err = execOverride(ctx, spec)
	} else if !r.fleet.IsLocal(machine) || r.simulateLocal {
		res = asideExecResult{
			AnswerMD:      buildSimulatedAsideAnswer(threadSnap, machine, branch, req.Question),
			ExecutedModel: model,
		}
	} else {
		res, err = execAsideCLI(ctx, spec)
	}
	if err != nil {
		return AsideQuestionResponse{}, err
	}

	usedModel := strings.TrimSpace(res.ExecutedModel)
	if usedModel == "" {
		usedModel = model
	}

	answer := strings.TrimSpace(res.AnswerMD)
	if answer == "" {
		return AsideQuestionResponse{}, errors.New("agent returned an empty side answer")
	}

	return AsideQuestionResponse{
		Question:   req.Question,
		AnswerMD:   r.redactor.CaptureText(answer, maxAsideOutputBytes),
		Agent:      agent,
		Model:      usedModel,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func normalizeAsideAgent(a AgentKind) AgentKind {
	switch AgentKind(strings.ToLower(strings.TrimSpace(string(a)))) {
	case AgentClaude:
		return AgentClaude
	case AgentCodex:
		return AgentCodex
	case AgentOpenCode:
		return AgentOpenCode
	case AgentGemini:
		return AgentGemini
	case AgentAgy:
		return AgentAgy
	case AgentPi:
		return AgentPi
	default:
		return ""
	}
}

// buildAsidePrompt constructs a bounded, read-only side-question prompt from
// a point-in-time thread snapshot (or workspace metadata when no thread exists).
func buildAsidePrompt(thread *ThreadDetail, machine, workDir, branch, question string) string {
	var b strings.Builder
	b.WriteString("You are answering a quick, ephemeral side question (/btw) from the user.\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Answer concisely and directly in Markdown. Repose Workspace renders fenced mermaid/pele diagrams, GFM tables, GitHub alerts, carousel blocks, and clickable file:///abs/path#L10-L20 links.\n")
	b.WriteString("- Read-only: do NOT call tools, run shell commands, or edit files.\n")
	b.WriteString("- Use the thread context below and your general knowledge. If a detail is not in the provided context, say so plainly.\n\n")

	b.WriteString("Workspace metadata:\n")
	if machine != "" {
		b.WriteString("- Machine: ")
		b.WriteString(machine)
		b.WriteByte('\n')
	}
	if workDir != "" {
		b.WriteString("- Worktree: ")
		b.WriteString(filepath.Base(workDir))
		b.WriteByte('\n')
	}
	if branch != "" {
		b.WriteString("- Branch: ")
		b.WriteString(branch)
		b.WriteByte('\n')
	}

	if thread != nil {
		if title := strings.TrimSpace(thread.Title); title != "" {
			b.WriteString("- Thread: ")
			b.WriteString(truncateInlineUTF8(collapseInlineWhitespace(title, 160), 160))
			b.WriteByte('\n')
		}
		if thread.Status == "working" {
			b.WriteString("- Status: currently working on an active turn\n")
		}
		allEdited := collectUniqueEditedFiles(thread.Turns, 24)
		if len(allEdited) > 0 {
			b.WriteString("- Edited files: ")
			b.WriteString(joinEditedFilesBounded(allEdited, 600))
			b.WriteByte('\n')
		}

		if len(thread.Turns) > 0 {
			type selectedTurn struct {
				idx   int
				entry string
			}
			selected := make([]selectedTurn, 0, maxAsideRecentTurns)
			usedBytes := 0
			omittedOlder := false
			var scratch strings.Builder

			// Walk newest-first so /btw ALWAYS keeps the most recent turns (including
			// the currently streaming turn), never chops the tail, and stops cleanly
			// at any explicit /clear Fresh session boundary.
			for i := len(thread.Turns) - 1; i >= 0; i-- {
				t := thread.Turns[i]
				sysNote := strings.TrimSpace(t.SystemNote)
				p := strings.TrimSpace(t.Prompt)
				a := strings.TrimSpace(t.AssistantMD)
				edited := joinEditedFilesBounded(t.EditedFiles, 280)
				stepSummary := summarizeAsideSteps(t.Steps, 6)
				if p == "" && a == "" && edited == "" && stepSummary == "" {
					if sysNote == "Fresh session" {
						break
					}
					continue
				}
				if len(selected) >= maxAsideRecentTurns {
					omittedOlder = true
					break
				}

				isRecent := len(selected) < 2
				userCap := 500
				asstCap := 900
				if isRecent {
					userCap = 1200
					asstCap = 2400
				}

				scratch.Reset()
				fmt.Fprintf(&scratch, "Turn %d", i+1)
				if t.Streaming {
					scratch.WriteString(" (in progress)")
				}
				scratch.WriteString(":\n")
				if sysNote != "" {
					scratch.WriteString("Note: ")
					scratch.WriteString(collapseInlineWhitespace(sysNote, 160))
					scratch.WriteByte('\n')
				}
				if p != "" {
					scratch.WriteString("User: ")
					scratch.WriteString(truncateMiddleUTF8(p, userCap))
					scratch.WriteByte('\n')
				}
				if edited != "" {
					scratch.WriteString("Edited: ")
					scratch.WriteString(edited)
					scratch.WriteByte('\n')
				}
				if stepSummary != "" {
					scratch.WriteString("Steps: ")
					scratch.WriteString(stepSummary)
					scratch.WriteByte('\n')
				}
				if a != "" {
					scratch.WriteString("Assistant: ")
					scratch.WriteString(truncateMiddleUTF8(a, asstCap))
					scratch.WriteByte('\n')
				}
				entry := scratch.String()
				if len(selected) > 0 && usedBytes+len(entry)+1 > maxAsideContextBytes {
					omittedOlder = true
					break
				}
				selected = append(selected, selectedTurn{idx: i, entry: entry})
				usedBytes += len(entry) + 1

				if sysNote == "Fresh session" {
					break
				}
			}

			if len(selected) > 0 {
				b.WriteString("\nConversation context:\n")
				if omittedOlder {
					fmt.Fprintf(&b, "(showing most recent %d turns)\n", len(selected))
				}
				for i := len(selected) - 1; i >= 0; i-- {
					if i < len(selected)-1 {
						b.WriteByte('\n')
					}
					b.WriteString(selected[i].entry)
				}
			}
		}
	}

	b.WriteString("\nSide question:\n")
	b.WriteString(question)
	return b.String()
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func collectUniqueEditedFiles(turns []Turn, limit int) []string {
	seen := make(map[string]bool)
	var out []string
	for i := len(turns) - 1; i >= 0 && len(out) < limit; i-- {
		for _, f := range turns[i].EditedFiles {
			f = strings.TrimSpace(f)
			if f == "" || seen[f] {
				continue
			}
			seen[f] = true
			out = append(out, f)
			if len(out) >= limit {
				break
			}
		}
		if strings.TrimSpace(turns[i].SystemNote) == "Fresh session" {
			break
		}
	}
	return out
}

func summarizeAsideSteps(steps []ToolStep, limit int) string {
	if len(steps) == 0 {
		return ""
	}
	start := 0
	if len(steps) > limit {
		start = len(steps) - limit
	}
	parts := make([]string, 0, len(steps)-start)
	for i := start; i < len(steps); i++ {
		st := steps[i]
		label := strings.TrimSpace(firstNonEmpty(st.Label, st.Summary, st.Command, st.Kind))
		if label == "" {
			continue
		}
		item := truncateInlineUTF8(collapseInlineWhitespace(label, 80), 80)
		switch st.Status {
		case "running":
			item += " [running]"
		case "error":
			item += " [error]"
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, "; ")
}

// buildAsideCommand constructs a read-only, single-turn, non-persisted CLI
// invocation for each supported workspace agent.
func buildAsideCommand(spec asideRunSpec) asideInvocation {
	agent := normalizeAsideAgent(spec.Agent)
	if agent == "" {
		agent = AgentClaude
	}
	model := strings.TrimSpace(spec.Model)

	switch agent {
	case AgentClaude:
		args := []string{
			"-p",
			"--tools", "",
			"--no-session-persistence",
			"--permission-mode", "plan",
			"--output-format", "json",
		}
		if isSafeModelArg(model) {
			args = append(args, "--model", model)
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "claude", Args: args, Protocol: "claude"}

	case AgentCodex:
		args := []string{
			"exec",
			"--ephemeral",
			"--json",
			"-s", "read-only",
		}
		if isSafeModelArg(model) {
			args = append(args, "-m", model)
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "codex", Args: args, Protocol: "codex"}

	case AgentAgy:
		args := []string{
			"--mode", "plan",
			"--output-format", "text",
		}
		if isSafeModelArg(model) {
			args = append(args, "--model", model)
		}
		args = append(args, "-p="+spec.Prompt)
		return asideInvocation{Bin: "agy", Args: args, Protocol: "agy"}

	case AgentGemini:
		args := []string{
			"--approval-mode", "plan",
			"-o", "json",
		}
		if isSafeModelArg(model) {
			args = append(args, "-m", model)
		}
		args = append(args, "-p="+spec.Prompt)
		return asideInvocation{Bin: "gemini", Args: args, Protocol: "gemini"}

	case AgentOpenCode:
		args := []string{
			"run",
			"--standalone", // the shared server would not load the gate
			"--archived",
			"--agent", "plan",
			"--format", "json",
		}
		if isSafeModelArg(model) {
			args = append(args, "-m", model)
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{
			Bin:      "opencode",
			Args:     args,
			Protocol: "opencode",
		}

	case AgentPi:
		args := []string{
			"-p",
			"--no-session",
			"--no-tools",
			"--mode", "text",
		}
		if isSafeModelArg(model) {
			if prov, mod, ok := strings.Cut(model, "/"); ok {
				if isSafeModelArg(prov) && isSafeModelArg(mod) {
					args = append(args, "--provider", prov, "--model", mod)
				}
			} else {
				args = append(args, "--model", model)
			}
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "pi", Args: args, Protocol: "pi"}

	default:
		return asideInvocation{
			Bin:      string(agent),
			Args:     []string{"-p", spec.Prompt},
			Protocol: "plain",
		}
	}
}

func execAsideCLI(ctx context.Context, spec asideRunSpec) (asideExecResult, error) {
	inv := buildAsideCommand(spec)
	binPath, err := exec.LookPath(inv.Bin)
	if err != nil {
		return asideExecResult{}, fmt.Errorf("%s is not installed on this machine", inv.Bin)
	}

	cmd := exec.Command(binPath, inv.Args...)
	if spec.WorkDir != "" {
		cmd.Dir = spec.WorkDir
	}
	env := withWorkspaceEnv(os.Environ())
	if spec.HomeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", spec.HomeDir)
	}
	if inv.Protocol == "opencode" {
		// OpenCode 2 ignores OPENCODE_PERMISSION, and its plan agent runs commands.
		gate, gated, err := newOpenCodeGate(env, openCodeNoTools)
		if err != nil {
			return asideExecResult{}, err
		}
		defer gate.remove()
		env = gated
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutBuf := &limitedBuffer{max: maxAsideOutputBytes}
	stderrBuf := &cliStderrBuffer{max: maxAsideStderrBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	if err := startAgent(cmd); err != nil {
		return asideExecResult{}, fmt.Errorf("failed to start %s: %w", inv.Bin, err)
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}

	var procMu sync.Mutex
	procExited := false
	waitDone := make(chan struct{})
	waitCh := make(chan error, 1)

	go func() {
		werr := cmd.Wait()
		procMu.Lock()
		procExited = true
		procMu.Unlock()
		close(waitDone)
		waitCh <- werr
	}()

	go func() {
		select {
		case <-ctx.Done():
			procMu.Lock()
			if !procExited && pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			procMu.Unlock()
		case <-waitDone:
		}
	}()

	waitErr := <-waitCh
	if ctx.Err() != nil {
		return asideExecResult{}, ctx.Err()
	}

	rawStdout := stdoutBuf.buf.String()
	answer, usedModel, parseErrMsg := parseAsideOutput(inv.Protocol, rawStdout)
	if parseErrMsg != "" && answer == "" {
		return asideExecResult{}, errors.New(parseErrMsg)
	}
	if waitErr != nil && answer == "" {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		return asideExecResult{}, fmt.Errorf("%s failed: %s", inv.Bin, truncateUTF8(msg, 240))
	}
	return asideExecResult{
		AnswerMD:      answer,
		ExecutedModel: usedModel,
	}, nil
}

func parseAsideOutput(protocol, raw string) (answer string, model string, errMsg string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", ""
	}

	switch protocol {
	case "claude":
		var payload struct {
			Result     string         `json:"result"`
			IsError    bool           `json:"is_error"`
			ModelUsage map[string]any `json:"modelUsage"`
		}
		if json.Unmarshal([]byte(trimmed), &payload) == nil && (payload.Result != "" || payload.IsError) {
			for k := range payload.ModelUsage {
				if k != "" {
					model = k
					break
				}
			}
			if payload.IsError {
				return "", model, strings.TrimSpace(payload.Result)
			}
			return strings.TrimSpace(payload.Result), model, ""
		}
		return trimmed, "", ""

	case "codex":
		var parts []string
		for _, line := range strings.Split(trimmed, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] != '{' {
				continue
			}
			var ev struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Item    *struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"item"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			if ev.Type == "error" && ev.Message != "" {
				errMsg = ev.Message
			}
			if ev.Item != nil && ev.Item.Type == "agent_message" && strings.TrimSpace(ev.Item.Text) != "" {
				parts = append(parts, strings.TrimSpace(ev.Item.Text))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n\n"), "", ""
		}
		if errMsg != "" {
			return "", "", errMsg
		}
		return trimmed, "", ""

	case "gemini":
		var payload struct {
			Response string `json:"response"`
			Error    *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(trimmed), &payload) == nil && (payload.Response != "" || payload.Error != nil) {
			if payload.Error != nil && payload.Error.Message != "" {
				return "", "", payload.Error.Message
			}
			return strings.TrimSpace(payload.Response), "", ""
		}
		return trimmed, "", ""

	case "opencode":
		var parts []string
		for _, line := range strings.Split(trimmed, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] != '{' {
				continue
			}
			var ev struct {
				Type  string          `json:"type"`
				Error json.RawMessage `json:"error"` // a sentence, or an object
				Part  *struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"part"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			if msg := opencodeErrorText(ev.Error); msg != "" {
				errMsg = msg
			}
			if ev.Part != nil && ev.Part.Type == "text" && ev.Part.Text != "" {
				parts = append(parts, ev.Part.Text)
			}
		}
		if len(parts) > 0 {
			return strings.TrimSpace(strings.Join(parts, "")), "", ""
		}
		if errMsg != "" {
			return "", "", errMsg
		}
		return trimmed, "", ""

	case "agy", "pi", "plain":
		if strings.HasPrefix(trimmed, "{") {
			var obj struct {
				Result   string `json:"result"`
				Response string `json:"response"`
				Text     string `json:"text"`
			}
			if json.Unmarshal([]byte(trimmed), &obj) == nil {
				if out := strings.TrimSpace(firstNonEmpty(obj.Result, obj.Response, obj.Text)); out != "" {
					return out, "", ""
				}
			}
		}
		return trimmed, "", ""

	default:
		return trimmed, "", ""
	}
}

func buildSimulatedAsideAnswer(thread *ThreadDetail, machine, branch, question string) string {
	var b bytes.Buffer
	if thread != nil {
		fmt.Fprintf(&b, "Based on **%s**", thread.Title)
		if branch != "" {
			fmt.Fprintf(&b, " (`%s`)", branch)
		}
		if thread.Status == "working" {
			b.WriteString(" (currently running)")
		}
		b.WriteString(":\n\n")
		edited := collectUniqueEditedFiles(thread.Turns, 5)
		if len(edited) > 0 {
			fmt.Fprintf(&b, "- Touched files: `%s`\n", strings.Join(edited, "`, `"))
		}
		fmt.Fprintf(&b, "- Turns so far: %d\n", len(thread.Turns))
		fmt.Fprintf(&b, "- Side question answered in read-only mode without changing thread history: *%s*", truncateUTF8(question, 160))
		return b.String()
	}
	fmt.Fprintf(&b, "Read-only side answer for **%s**: *%s*", machine, truncateUTF8(question, 160))
	return b.String()
}

func opencodeErrorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var obj struct {
		Name    string `json:"name"`
		Message string `json:"message"`
		Data    struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	return firstNonEmpty(obj.Data.Message, obj.Message, obj.Name)
}
