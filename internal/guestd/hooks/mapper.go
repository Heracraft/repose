package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ErrNoEvent means the payload is a hook this agent fires that repose does not
// report. repose-hook exits 0 on it: a hook that fails must never block an
// agent, and neither must a hook that has nothing to say.
var ErrNoEvent = errors.New("hooks: payload carries no reportable event")

// TranscriptTail is how much of a Claude Code transcript is read to find the
// last assistant line (docs/workstreams/04-guestd.md §5).
const TranscriptTail = 4 << 10

// SummaryChars is how much of that line is kept.
const SummaryChars = 200

// Map turns one agent's native hook payload into the {agent, kind, summary}
// that the hook socket accepts. agent must be one of the six; the payload
// shapes are recorded in testdata beside this file and in features/agents.md.
func Map(agent string, payload []byte) (Payload, error) {
	if !agents[agent] {
		return Payload{}, fmt.Errorf("hooks: %q is not a known agent", agent)
	}
	// A wrapper may already speak the socket's own shape.
	if p, ok := asNative(agent, payload); ok {
		return p, nil
	}
	switch agent {
	case "claude":
		return mapClaude(payload)
	case "codex":
		return mapCodex(agent, payload)
	case "opencode":
		return mapOpencode(agent, payload)
	case "gemini":
		return mapGemini(payload)
	case "agy":
		return mapAgy(payload)
	case "pi":
		// The platform's pi extension posts the socket's own shape
		// (asNative above); nothing else is an event.
		return Payload{}, ErrNoEvent
	}
	return Payload{}, ErrNoEvent
}

// asNative accepts the socket's own shape, so a wrapper that can emit it
// directly needs no mapping at all.
func asNative(agent string, payload []byte) (Payload, bool) {
	var p Payload
	if err := json.Unmarshal(payload, &p); err != nil {
		return Payload{}, false
	}
	if p.Kind == "" || !kinds[p.Kind] {
		return Payload{}, false
	}
	if p.Agent == "" {
		p.Agent = agent
	}
	p.Summary = truncate(p.Summary, SummaryCap)
	return p, true
}

// claudeHook is the part of Claude Code's hook payload repose reads.
// UserPromptSubmit's prompt is kept undecoded, and only its first bytes
// are compared with Claude Code's own task-notification marker; it is
// never stored, logged or sent.
type claudeHook struct {
	Prompt           json.RawMessage `json:"prompt"`
	HookEventName    string          `json:"hook_event_name"`
	TranscriptPath   string          `json:"transcript_path"`
	Message          string          `json:"message"`
	NotificationType string          `json:"notification_type"`
	Error            string          `json:"error"`
	// Stop, Claude Code 2.1.x (DECISIONS I-688; fixtures captured from
	// 2.1.283): the final assistant text and the background tasks still
	// running.
	LastAssistantMessage string `json:"last_assistant_message"`
	BackgroundTasks      []struct {
		Status string `json:"status"`
	} `json:"background_tasks"`
}

// paused reports whether a Stop is a pause rather than the end of the
// turn: a background task is still running or pending, after which the
// agent takes another turn by itself. A recurring cron (session_crons) is
// no pause: between its runs the agent waits at its prompt.
// stop_hook_active is no pause either: Claude Code sets it on the Stop
// that ends a turn a Stop hook forced on, and repose's hook cannot know
// whether another hook will block this Stop (DECISIONS I-688, Built).
func (h claudeHook) paused() bool {
	for _, t := range h.BackgroundTasks {
		switch t.Status {
		case "running", "pending", "":
			return true
		}
	}
	return false
}

// needsInputNotifications are the notification types that mean the agent is
// waiting for the user (docs/workstreams/04-guestd.md §5). idle_prompt is
// not one: Claude Code sends it a minute after every turn that ends, so it
// turned each "finished" into a second "needs input" notification and left
// a finished agent showing needs_input (I-418).
var needsInputNotifications = map[string]bool{
	"permission_prompt": true,
	"agent_needs_input": true,
}

func mapClaude(payload []byte) (Payload, error) {
	var h claudeHook
	if err := json.Unmarshal(payload, &h); err != nil {
		return Payload{}, fmt.Errorf("hooks: parse claude payload: %w", err)
	}
	switch h.HookEventName {
	case "UserPromptSubmit":
		if bytes.HasPrefix(h.Prompt, []byte(`"<task-notification>`)) {
			// The turn a finished background task starts (2.1.283):
			// nobody typed it, so it closes no question; the agent works
			// again.
			return Payload{Agent: "claude", Kind: KindResume}, nil
		}
		return Payload{Agent: "claude", Kind: KindPrompt}, nil
	case "Stop":
		if h.paused() {
			return Payload{}, ErrNoEvent
		}
		// The payload's last assistant message, else the last assistant
		// line from the transcript tail (older builds), else the
		// fallback guest-conventions.md names (an empty summary reached
		// the api from the first real Stop on host-01, I-121).
		summary := clip(h.LastAssistantMessage)
		if summary == "" {
			summary = lastAssistantLine(h.TranscriptPath)
		}
		if summary == "" {
			summary = "claude finished"
		}
		return Payload{Agent: "claude", Kind: "completed", Summary: summary}, nil
	case "Notification":
		// Older builds carry only `message`; classify from it when the
		// explicit type is absent, so the wrapper works on both.
		nt := h.NotificationType
		if nt == "" {
			nt = classifyClaudeMessage(h.Message)
		}
		if !needsInputNotifications[nt] {
			return Payload{}, ErrNoEvent
		}
		return Payload{Agent: "claude", Kind: "needs_input", Summary: truncate(h.Message, SummaryCap)}, nil
	case "SessionStart":
		// The agent registry's start and end (DECISIONS I-1676): an
		// agent with no terminal is listed from its start, at its
		// prompt, and leaves the list at its end.
		return Payload{Agent: "claude", Kind: KindSessionStart}, nil
	case "SessionEnd":
		return Payload{Agent: "claude", Kind: KindSessionEnd}, nil
	case "StopFailure":
		summary := h.Error
		if summary == "" {
			summary = h.Message
		}
		return Payload{Agent: "claude", Kind: "error", Summary: truncate(summary, SummaryCap)}, nil
	default:
		return Payload{}, ErrNoEvent
	}
}

// classifyClaudeMessage recognises the two notification messages Claude Code
// sends without a type: a permission request and an idle wait.
func classifyClaudeMessage(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "permission"):
		return "permission_prompt"
	case strings.Contains(lower, "waiting for your input"), strings.Contains(lower, "is idle"):
		return "idle_prompt"
	default:
		return ""
	}
}

// codexHook is Codex CLI's notify argument, or the stdin of a hook from
// its hooks table (UserPromptSubmit, I-690), whose prompt is not decoded.
type codexHook struct {
	Type                 string `json:"type"`
	LastAssistantMessage string `json:"last-assistant-message"`
	HookEventName        string `json:"hook_event_name"`
}

func mapCodex(agent string, payload []byte) (Payload, error) {
	var h codexHook
	if err := json.Unmarshal(payload, &h); err != nil {
		return Payload{}, fmt.Errorf("hooks: parse codex payload: %w", err)
	}
	if h.HookEventName == "UserPromptSubmit" {
		return Payload{Agent: agent, Kind: KindPrompt}, nil
	}
	switch h.Type {
	case "agent-turn-complete":
		return Payload{Agent: agent, Kind: "completed", Summary: clip(h.LastAssistantMessage)}, nil
	default:
		return Payload{}, ErrNoEvent
	}
}

// geminiHook is the part of a Gemini CLI hook payload repose reads
// (0.61.0, from the platform extension's hooks/hooks.json, I-690). The
// prompt is not decoded.
type geminiHook struct {
	HookEventName  string `json:"hook_event_name"`
	PromptResponse string `json:"prompt_response"`
}

func mapGemini(payload []byte) (Payload, error) {
	var h geminiHook
	if err := json.Unmarshal(payload, &h); err != nil {
		return Payload{}, fmt.Errorf("hooks: parse gemini payload: %w", err)
	}
	switch h.HookEventName {
	case "BeforeAgent":
		return Payload{Agent: "gemini", Kind: KindPrompt}, nil
	case "AfterAgent":
		// stop_hook_active is read by nobody: as with Claude's Stop, it
		// marks the end of a turn a hook forced on.
		summary := clip(h.PromptResponse)
		if summary == "" {
			summary = "gemini finished"
		}
		return Payload{Agent: "gemini", Kind: "completed", Summary: summary}, nil
	default:
		return Payload{}, ErrNoEvent
	}
}

// agyHook is the part of an Antigravity CLI hook payload repose reads
// (agy 1.5.20, from the platform plugin's hooks.json, DECISIONS I-1762;
// testdata/agy). lastUserInput, the prompt, is not decoded.
type agyHook struct {
	HookEventName   string `json:"hookEventName"`
	InvocationNum   *int   `json:"invocationNum"`
	InitialNumSteps int    `json:"initialNumSteps"`
	FullyIdle       *bool  `json:"fullyIdle"`
	TranscriptPath  string `json:"transcriptPath"`
}

// mapAgy: agy fires PreInvocation before every model call of an
// execution, numbered from 0 within it, so only the first can be a
// prompt. An execution also starts when a background task it started
// ends (testdata/agy/pre-invocation-after-background.json): then the
// newest step in the transcript is agy's own, not the user's input, and
// the turn is a resume, which closes no question. Stop ends the
// execution loop; with fullyIdle false a background task is still
// running and the turn is not over (stop-background-running.json).
func mapAgy(payload []byte) (Payload, error) {
	var h agyHook
	if err := json.Unmarshal(payload, &h); err != nil {
		return Payload{}, fmt.Errorf("hooks: parse agy payload: %w", err)
	}
	switch h.HookEventName {
	case "PreInvocation":
		if h.InvocationNum == nil || *h.InvocationNum != 0 {
			return Payload{}, ErrNoEvent
		}
		if t := agyStepType(h.TranscriptPath, h.InitialNumSteps-1); t != "" && t != "USER_INPUT" {
			return Payload{Agent: "agy", Kind: KindResume}, nil
		}
		return Payload{Agent: "agy", Kind: KindPrompt}, nil
	case "Stop":
		if h.FullyIdle == nil || !*h.FullyIdle {
			return Payload{}, ErrNoEvent
		}
		summary := lastAgyResponse(h.TranscriptPath)
		if summary == "" {
			summary = "agy finished"
		}
		return Payload{Agent: "agy", Kind: "completed", Summary: summary}, nil
	default:
		return Payload{}, ErrNoEvent
	}
}

// AgyTranscriptTail is how much of an agy transcript is read: each line
// is one whole step, so it is larger than Claude's. A step longer than it
// is not read; the summary is then the fallback and a prompt stays a
// prompt.
const AgyTranscriptTail = 64 << 10

// agyTail is the whole lines of the transcript's last AgyTranscriptTail
// bytes, nil when it cannot be read.
func agyTail(path string) []string {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck // read-only
	fi, err := f.Stat()
	if err != nil {
		return nil
	}
	offset := int64(0)
	if fi.Size() > AgyTranscriptTail {
		offset = fi.Size() - AgyTranscriptTail
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	lines := strings.Split(string(buf), "\n")
	if offset > 0 && len(lines) > 0 {
		lines = lines[1:] // the first line is a fragment of an earlier step
	}
	return lines
}

// agyStepType is the type of step index in an agy transcript
// (USER_INPUT, PLANNER_RESPONSE, ...), "" when it is not in the tail. Only
// the step's index and type are decoded, never its content.
func agyStepType(path string, index int) string {
	lines := agyTail(path)
	for i := len(lines) - 1; i >= 0; i-- {
		var step struct {
			Index *int   `json:"step_index"`
			Type  string `json:"type"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(lines[i])), &step) != nil || step.Index == nil {
			continue
		}
		if *step.Index == index {
			return step.Type
		}
	}
	return ""
}

// lastAgyResponse is the content of the last PLANNER_RESPONSE step with
// text in an agy transcript_full.jsonl tail, clipped; "" when there is
// none or the file cannot be read.
func lastAgyResponse(path string) string {
	lines := agyTail(path)
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.Contains(line, `"PLANNER_RESPONSE"`) {
			continue
		}
		var step struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(line), &step) != nil || step.Type != "PLANNER_RESPONSE" || strings.TrimSpace(step.Content) == "" {
			continue
		}
		return clip(step.Content)
	}
	return ""
}

// opencodeHook is opencode's event payload.
type opencodeHook struct {
	Type       string `json:"type"`
	Message    string `json:"message"`
	Properties struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	} `json:"properties"`
}

func mapOpencode(agent string, payload []byte) (Payload, error) {
	var h opencodeHook
	if err := json.Unmarshal(payload, &h); err != nil {
		return Payload{}, fmt.Errorf("hooks: parse opencode payload: %w", err)
	}
	summary := h.Properties.Message
	if summary == "" {
		summary = h.Message
	}
	switch h.Type {
	case "session.idle":
		return Payload{Agent: agent, Kind: "completed", Summary: clip(summary)}, nil
	case "session.error":
		if summary == "" {
			summary = h.Properties.Error
		}
		return Payload{Agent: agent, Kind: "error", Summary: clip(summary)}, nil
	case "permission.asked", "permission.updated":
		return Payload{Agent: agent, Kind: "needs_input", Summary: clip(summary)}, nil
	default:
		return Payload{}, ErrNoEvent
	}
}

// transcriptLine is the part of a Claude Code transcript entry that holds the
// assistant's words.
type transcriptLine struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

// lastAssistantLine reads the tail of a transcript and returns the most recent
// assistant text, clipped. A missing or unreadable transcript is not an error:
// the event is still worth sending, just without a summary.
func lastAssistantLine(path string) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // read-only

	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	size := fi.Size()
	offset := int64(0)
	if size > TranscriptTail {
		offset = size - TranscriptTail
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(buf), "\n")
	if offset > 0 && len(lines) > 0 {
		lines = lines[1:] // the first line is a fragment of an earlier record
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || !strings.Contains(line, `"type":"assistant"`) {
			continue
		}
		var tl transcriptLine
		if err := json.Unmarshal([]byte(line), &tl); err != nil || tl.Type != "assistant" {
			continue
		}
		var parts []string
		for _, c := range tl.Message.Content {
			if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
				parts = append(parts, strings.TrimSpace(c.Text))
			}
		}
		if len(parts) == 0 {
			continue
		}
		return clip(strings.Join(parts, " "))
	}
	return ""
}

// clip collapses whitespace and keeps the first SummaryChars characters, so a
// summary is one line the user can read in a notification.
func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= SummaryChars {
		return s
	}
	return string([]rune(s)[:SummaryChars]) + "…"
}
