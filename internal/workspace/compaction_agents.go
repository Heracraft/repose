package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// What codex, agy, opencode and pi share when they compact: reading the
// /compact command, wording a failure, and pi's events, which its two
// protocols send in the same shape.

// Go runs init() in file-name order, so agy's entry here replaces the plain
// one compaction.go starts with.
func init() {
	for _, agent := range []AgentKind{AgentCodex, AgentAgy, AgentOpenCode, AgentPi} {
		nativeCompactors[agent] = compactByCommand
	}
}

// compactByCommand runs /compact as a turn. RunTurn of each agent turns it into
// the agent's own request and returns an error when it did not work.
func compactByCommand(r *ThreadRunner, ctx context.Context, run compactionRun) compactionOutcome {
	out := compactByPrompt(r, ctx, run)
	if out.Err != "" && !out.NotLoggedIn {
		out.Err = compactionErrorText(run.Spec.Agent, out.Err)
	}
	return out
}

const errTooLittleToCompact = "You have too little in this thread to compact yet."

// compactCommand reports whether a prompt is the /compact command, and what
// the person asked to keep.
func compactCommand(prompt string) (focus string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(prompt), "/compact")
	if !found || (rest != "" && !strings.ContainsAny(rest[:1], " \t\r\n")) {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// agyExecutorError opens the message agy sends when a request failed. The turn
// itself ends as if nothing was wrong.
const agyExecutorError = "⚠ agent executor error:"

// compactionTrigger names who started a compaction. A manual one already has
// its step, so this only counts for one the agent began or a typed /compact.
func compactionTrigger(compacting bool) string {
	if compacting {
		return compactionManual
	}
	return compactionAuto
}

func isTooLittleToCompact(raw string) bool {
	low := strings.ToLower(raw)
	return strings.Contains(low, "nothing to compact") || strings.Contains(low, "session too small")
}

// compactionErrorText is the sentence a person reads when an agent could not
// compact. raw is what the agent said, or a sentence from here.
func compactionErrorText(agent AgentKind, raw string) string {
	if isTooLittleToCompact(raw) {
		return errTooLittleToCompact
	}
	reason := strings.TrimSpace(raw)
	if raw == errTooLittleToCompact || raw == noNativeCompactionText(agent) || strings.HasPrefix(raw, agentLabel(agent)+" could not compact this thread") {
		return raw
	}
	for _, prefix := range []string{
		"Error running remote compact task:",
		"Compaction failed:",
		"Internal error:",
	} {
		reason = strings.TrimSpace(strings.TrimPrefix(reason, prefix))
	}
	reason = agyErrorSentence(reason)
	// codex and pi pass the provider's whole response body on.
	if i := strings.IndexByte(reason, '{'); i >= 0 {
		reason = firstNonEmpty(parseProviderError(reason).Message, strings.TrimRight(reason[:i], " :,"))
	}
	if i := strings.IndexAny(reason, "\r\n"); i >= 0 {
		reason = strings.TrimSpace(reason[:i])
	}
	if reason == "" {
		return fmt.Sprintf("%s could not compact this thread.", agentLabel(agent))
	}
	return truncateUTF8(fmt.Sprintf("%s could not compact this thread: %s", agentLabel(agent), reason), maxCompactionErrorBytes)
}

// noNativeCompactionText is for an installed CLI too old to compact when
// Workspace asks it to.
func noNativeCompactionText(agent AgentKind) string {
	return fmt.Sprintf("Your version of %s cannot compact from here. Update it and try again.", agentLabel(agent))
}

// piCompactionEvent is compaction_start or compaction_end.
type piCompactionEvent struct {
	Type         string `json:"type"`
	Reason       string `json:"reason"` // manual | threshold | overflow
	Aborted      bool   `json:"aborted"`
	ErrorMessage string `json:"errorMessage"`
	Result       *struct {
		Summary      string `json:"summary"`
		TokensBefore int64  `json:"tokensBefore"`
	} `json:"result"`
}

// notePiCompaction reports one of pi's compaction events. compacted is true
// when the context changed, so the size measured before no longer holds.
// pi's estimatedTokensAfter leaves out the system prompt and the tools, so it
// is never passed on.
func (r *ThreadRunner) notePiCompaction(machine, threadID, turnID string, line []byte) (compacted bool, errText string) {
	var ev piCompactionEvent
	if json.Unmarshal(line, &ev) != nil {
		return false, ""
	}
	trigger := compactionAuto
	if ev.Reason == compactionManual {
		trigger = compactionManual
	}
	if ev.Type == "compaction_start" {
		r.startCompaction(machine, threadID, turnID, trigger, "")
		return false, ""
	}
	switch {
	case ev.Aborted:
		r.stopCompaction(machine, threadID, turnID)
	case ev.Result != nil:
		r.finishCompaction(machine, threadID, turnID, compactionResult{
			Summary:      piSummaryText(ev.Result.Summary),
			BeforeTokens: ev.Result.TokensBefore,
		})
		return true, ""
	case trigger == compactionAuto && isTooLittleToCompact(ev.ErrorMessage):
		r.dropCompaction(machine, threadID, turnID)
	default:
		errText = compactionErrorText(AgentPi, ev.ErrorMessage)
		r.failCompaction(machine, threadID, turnID, errText)
	}
	return false, errText
}

// piSummaryText drops the file lists pi appends to a summary for itself.
func piSummaryText(summary string) string {
	for _, tag := range []string{"read-files", "modified-files"} {
		if start := strings.LastIndex(summary, "<"+tag+">"); start >= 0 {
			if end := strings.Index(summary[start:], "</"+tag+">"); end >= 0 {
				summary = summary[:start] + summary[start+end+len("</"+tag+">"):]
			}
		}
	}
	return strings.TrimSpace(summary)
}

// piUsage is what one of pi's model calls used.
type piUsage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cacheRead"`
	CacheWrite  int64 `json:"cacheWrite"`
	TotalTokens int64 `json:"totalTokens"`
}

// contextSize is the size of the context after the call, the figure pi's own
// contextUsage gives.
func (u piUsage) contextSize() int64 {
	if u.TotalTokens > 0 {
		return u.TotalTokens
	}
	return u.Input + u.Output + u.CacheRead + u.CacheWrite
}
