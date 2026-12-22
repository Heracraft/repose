package workspace

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// Claude Code refuses some automatic attempts within a millisecond. A
	// start waits this long before anybody sees it, so those never flash.
	claudeCompactionShowDelay = 250 * time.Millisecond
	// A CLI that does not answer get_context_usage holds the end of a turn
	// back by this much. A real answer takes about 20 ms.
	claudeContextUsageTimeout = time.Second

	claudeThrashingPrefix = "Autocompact is thrashing"
)

func init() {
	nativeCompactors[AgentClaude] = compactClaude
}

// claudeCompaction follows the compactions of one Claude Code process on its
// stream-json output. The events are recorded in testdata/compaction.
type claudeCompaction struct {
	r                 *ThreadRunner
	machine, threadID string
	manualRun         bool // the process runs only to compact: its prose is not a reply

	turnID       string      // the turn the running compaction belongs to
	open         bool        // "compacting" seen, no result yet
	seen         bool        // a compact_result was seen in this process
	worked       bool        // the newest one succeeded
	compacted    bool        // at least one succeeded in this process
	aborted      bool        // the newest one was interrupted
	limit        *UsageLimit // the account's usage limit, once it is reached
	errText      string      // the newest one's own error, raw
	wantSummary  bool
	wantSize     bool // no measured size since the newest success
	result       compactionResult
	outcomeError string // local command error when no compact_result came

	showMu sync.Mutex // guards show against its own timer
	show   *time.Timer
}

func (c *claudeCompaction) begin(turnID string) {
	if c.open {
		return // repeated every 30 s
	}
	c.open, c.turnID = true, turnID
	c.worked, c.aborted, c.errText = false, false, ""
	c.wantSummary, c.wantSize = false, false
	c.result = compactionResult{}
	if focus, asked := c.r.turnAsksToCompact(c.machine, c.threadID, turnID); asked {
		c.r.startCompaction(c.machine, c.threadID, turnID, compactionManual, focus)
		return
	}
	c.showMu.Lock()
	defer c.showMu.Unlock()
	var t *time.Timer
	t = time.AfterFunc(claudeCompactionShowDelay, func() {
		c.showMu.Lock()
		defer c.showMu.Unlock()
		if c.show == t {
			c.show = nil
			c.r.startCompaction(c.machine, c.threadID, turnID, compactionAuto, "")
		}
	})
	c.show = t
}

// settle cancels a start still waiting to be shown. It reports whether the
// person has not seen the step yet.
func (c *claudeCompaction) settle() (unseen bool) {
	c.showMu.Lock()
	defer c.showMu.Unlock()
	if c.show == nil {
		return false
	}
	c.show.Stop()
	c.show = nil
	return true
}

// status reads a system/status line. turnID is the turn now running.
func (c *claudeCompaction) status(line []byte, turnID string) {
	var ev struct {
		Status        string `json:"status"`
		CompactResult string `json:"compact_result"`
		CompactError  string `json:"compact_error"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if ev.Status == "compacting" {
		c.begin(turnID)
		return
	}
	switch ev.CompactResult {
	case "success":
		c.succeed(turnID)
	case "failed":
		c.fail(ev.CompactError)
	}
}

func (c *claudeCompaction) succeed(turnID string) {
	if !c.open {
		c.begin(turnID)
	}
	if c.settle() {
		c.r.startCompaction(c.machine, c.threadID, c.turnID, compactionAuto, "")
	}
	c.open, c.seen, c.worked, c.compacted = false, true, true, true
	c.wantSummary, c.wantSize = true, true
	c.add(compactionResult{})
}

// add reports what is known so far. In a manual run executeCompaction closes
// the step, once the process has ended well.
func (c *claudeCompaction) add(res compactionResult) {
	if res.Summary != "" {
		c.result.Summary = res.Summary
	}
	if res.BeforeTokens > 0 {
		c.result.BeforeTokens = res.BeforeTokens
	}
	if res.DurationMs > 0 {
		c.result.DurationMs = res.DurationMs
	}
	if !c.manualRun {
		c.r.finishCompaction(c.machine, c.threadID, c.turnID, res)
	}
}

func (c *claudeCompaction) fail(raw string) {
	if !c.open {
		return
	}
	unseen := c.settle()
	c.open, c.seen = false, true
	raw = strings.TrimSpace(raw)
	c.errText = raw
	c.aborted = raw == "aborted" || strings.Contains(raw, "Request was aborted")
	if c.manualRun {
		return
	}
	if _, asked := c.r.turnAsksToCompact(c.machine, c.threadID, c.turnID); !asked && (raw == "too_few_groups" || strings.HasPrefix(raw, "Not enough messages")) {
		if !unseen {
			c.r.dropCompaction(c.machine, c.threadID, c.turnID)
		}
		return
	}
	if unseen {
		c.r.startCompaction(c.machine, c.threadID, c.turnID, compactionAuto, "")
	}
	if c.aborted {
		c.r.stopCompaction(c.machine, c.threadID, c.turnID)
		return
	}
	c.r.failCompaction(c.machine, c.threadID, c.turnID, claudeCompactionError(raw))
}

// boundary reads compact_boundary. Its metadata also holds an organization
// id: take the numbers and nothing else.
func (c *claudeCompaction) boundary(line []byte, turnID string) {
	var ev struct {
		Meta struct {
			PreTokens  int64 `json:"pre_tokens"`
			DurationMs int64 `json:"duration_ms"`
		} `json:"compact_metadata"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if !c.worked || c.result.BeforeTokens > 0 {
		c.succeed(turnID) // a CLI that sends no status lines
	}
	c.wantSummary = true
	c.add(compactionResult{BeforeTokens: ev.Meta.PreTokens, DurationMs: ev.Meta.DurationMs})
}

// summary takes a synthetic user message. It reports whether that was the
// summary of the compaction just seen.
func (c *claudeCompaction) summary(content json.RawMessage) bool {
	if !c.wantSummary {
		return false
	}
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []claudeContentBlock
		if json.Unmarshal(content, &blocks) != nil {
			return false
		}
		for _, b := range blocks {
			if b.Type == "text" {
				text += b.Text
			}
		}
	}
	if strings.TrimSpace(text) == "" {
		return false
	}
	c.wantSummary = false
	c.add(compactionResult{Summary: cleanClaudeSummary(text)})
	return true
}

// localCommand takes a synthetic assistant line that carries the outcome of a
// slash command. It reports whether the line is about compaction and must not
// be shown as prose: the step already says it, or it is an old error the CLI
// sends again after a later success.
func (c *claudeCompaction) localCommand(line []byte, text string) bool {
	var ev struct {
		Run *struct {
			Command string `json:"command"`
		} `json:"local_command_run"`
		Outcome *struct {
			Kind string `json:"kind"`
		} `json:"local_command_outcome"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return c.manualRun
	}
	if c.manualRun {
		if ev.Outcome != nil && !c.seen {
			c.outcomeError = text
		}
		return true
	}
	return c.seen && ev.Run != nil && ev.Run.Command == "compact"
}

// failedWith reports whether text is the error of the compaction that failed
// last. The CLI prints it again when the request behind it fails the same way.
func (c *claudeCompaction) failedWith(text string) bool {
	return c.errText != "" && !c.aborted && claudeCompactionError(text) == claudeCompactionError(c.errText)
}

// claudeCompactionSeen is what a compaction says about how it went. A warm
// process goes on reading after the turn's result is taken, so the result
// holds this copy.
type claudeCompactionSeen struct {
	open, worked, aborted bool
	limit                 *UsageLimit
	errText, outcomeError string
	result                compactionResult
}

func (c *claudeCompaction) seenSoFar() claudeCompactionSeen {
	return claudeCompactionSeen{
		open: c.open, worked: c.worked, aborted: c.aborted, limit: c.limit,
		errText: c.errText, outcomeError: c.outcomeError, result: c.result,
	}
}

func (s claudeCompactionSeen) frozen() *claudeCompaction {
	return &claudeCompaction{
		open: s.open, worked: s.worked, aborted: s.aborted, limit: s.limit,
		errText: s.errText, outcomeError: s.outcomeError, result: s.result,
	}
}

// exited closes what the process left open: it died while compacting.
func (c *claudeCompaction) exited() {
	c.settle()
	if c.open && !c.manualRun {
		c.r.stopCompaction(c.machine, c.threadID, c.turnID)
	}
}

// turnAsksToCompact reports whether the person started the turn with /compact,
// and what they asked to keep.
func (r *ThreadRunner) turnAsksToCompact(machine, threadID, turnID string) (focus string, asked bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	td := r.managed[threadKey(machine, threadID)]
	if td == nil {
		return "", false
	}
	i := turnIndexByID(td, turnID)
	if i < 0 {
		return "", false
	}
	return compactCommandFocus(td.Turns[i].Prompt)
}

func (r *ThreadRunner) isCompactionTurn(machine, threadID, turnID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	td := r.managed[threadKey(machine, threadID)]
	if td == nil {
		return false
	}
	i := turnIndexByID(td, turnID)
	return i >= 0 && isManualCompactionTurn(td.Turns[i])
}

// compactClaude compacts the session in place. Claude Code writes the shorter
// context only after the summary is complete, so a run that fails or is
// stopped leaves the session as it was.
func compactClaude(r *ThreadRunner, ctx context.Context, run compactionRun) compactionOutcome {
	var res cliRunResult
	if r.claudeStream != nil {
		res = r.claudeStream.RunCompaction(ctx, run.Machine, run.ThreadID, run.TurnID, run.Spec)
	} else {
		res = r.runStructuredAgentCLIOnce(ctx, run.Machine, run.ThreadID, run.TurnID, run.Spec)
	}
	c := res.compaction
	if c == nil {
		c = &claudeCompaction{}
	}
	out := compactionOutcome{SessionID: res.SessionID, Limit: c.limit}
	switch {
	case c.worked:
		out.Limit = nil
		out.Result = c.result
		out.Context.Tokens = res.ContextTokens
	case res.Cancelled || c.aborted || c.open:
		// c.open: the process died part way.
		out.Cancelled = true
	case c.errText != "":
		out.Err = claudeCompactionError(c.errText)
	case res.ErrMsg != "":
		out.Err = claudeCompactionError(res.ErrMsg)
		out.NotLoggedIn = turnLoginErrorCode(AgentClaude, res) != ""
		out.SessionInvalid = isStaleSessionError(res.ErrMsg)
	default:
		out.Err = claudeCompactionError(c.outcomeError)
	}
	return out
}

var (
	claudeAPIErrorRe     = regexp.MustCompile(`API Error: (\d{3})\b`)
	claudeSummaryHeadRe  = regexp.MustCompile(`(?s)\A\s*This session is being continued[^\n]*\n+(?:\s*<system-reminder>.*?</system-reminder>)?\s*(?:Summary:[ \t]*\n)?`)
	claudeSummaryTailStr = "\nIf you need specific details from before compaction"
)

// claudeCompactionError turns the CLI's error into one sentence for the
// person.
func claudeCompactionError(raw string) string {
	s := strings.TrimSpace(raw)
	for _, p := range []string{"skipped: ", "Error: ", "Error during compaction: "} {
		s = strings.TrimSpace(strings.TrimPrefix(s, p))
	}
	switch {
	case s == "":
		return "Claude ended without compacting. Try again."
	case strings.HasPrefix(s, "Not enough messages"), strings.HasPrefix(s, "No messages to compact"), s == "too_few_groups":
		return "You have too little here to compact yet."
	case strings.Contains(s, "isn't available in this environment"):
		return "You have compaction turned off for Claude on this machine."
	case strings.HasPrefix(s, "Compaction blocked by PreCompact hook"):
		msg := "Your PreCompact hook blocked this compaction"
		if i := strings.LastIndex(s, "]: "); i >= 0 {
			if why := strings.TrimSpace(s[i+3:]); why != "" {
				return msg + ": " + why
			}
		}
		return msg + "."
	}
	if m := claudeAPIErrorRe.FindStringSubmatch(s); m != nil {
		return "Claude's servers returned an error (" + m[1] + "). Try again."
	}
	if i := strings.IndexByte(s, '\n'); i > 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// cleanClaudeSummary cuts what Claude Code wrote around the summary for the
// model: the opening sentence, its reminder block, and the closing orders with
// the transcript path. Text without those marks comes back whole.
func cleanClaudeSummary(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if loc := claudeSummaryHeadRe.FindStringIndex(s); loc != nil {
		s = s[loc[1]:]
	}
	if i := strings.LastIndex(s, claudeSummaryTailStr); i >= 0 {
		s = s[:i]
	}
	if s = strings.TrimSpace(s); s != "" {
		return s
	}
	return strings.TrimSpace(raw)
}

// claudeContextUsage is the answer to get_context_usage.
type claudeContextUsage struct {
	TotalTokens          int64  `json:"totalTokens"`
	MaxTokens            int64  `json:"maxTokens"`
	Model                string `json:"model"`
	AutoCompactThreshold int64  `json:"autoCompactThreshold"`
	IsAutoCompactEnabled bool   `json:"isAutoCompactEnabled"`
}

func buildClaudeContextUsageRequest(id string) []byte {
	b, _ := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": id,
		// "full" would call the token-count API.
		"request": map[string]any{"subtype": "get_context_usage", "detail": "summary"},
	})
	return b
}

// parseClaudeContextUsage reads a control_response. ok is false when it
// answers another request; an error answer is ok with a zero usage.
func parseClaudeContextUsage(line []byte, wantID string) (u claudeContextUsage, ok bool) {
	var ev struct {
		Response struct {
			RequestID string             `json:"request_id"`
			Response  claudeContextUsage `json:"response"`
		} `json:"response"`
	}
	if wantID == "" || json.Unmarshal(line, &ev) != nil || ev.Response.RequestID != wantID {
		return u, false
	}
	return ev.Response.Response, true
}

// report turns the answer into a contextReport. windows holds each model's own
// window from the turn's result; maxTokens can be smaller, because it follows
// a lowered auto-compact window.
func (u claudeContextUsage) report(windows map[string]int64) contextReport {
	rep := contextReport{Tokens: u.TotalTokens, Window: windows[u.Model]}
	if rep.Window == 0 {
		rep.Window = u.MaxTokens
	}
	switch {
	case u.IsAutoCompactEnabled:
		rep.AutoCompactAt = u.AutoCompactThreshold
	case u.MaxTokens > 0:
		rep.AutoCompactAt = -1
	}
	return rep
}
