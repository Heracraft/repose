package trigger

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/heracraft/repose/internal/triggerrun"
)

// ErrWorkspaceUnavailable signals that repose-workspace is not running or
// predates /internal/relay/trigger, so interactive runs fall back to tmux
// (DECISIONS I-2771).
var ErrWorkspaceUnavailable = errors.New("workspace trigger bridge unavailable")

// WorkspaceTriggerReq is the payload guestd/trigger hands to repose-workspace
// when starting an interactive trigger run as a Workspace thread (I-2771).
type WorkspaceTriggerReq struct {
	RunID          string
	TriggerName    string
	Kind           string
	Source         string
	Agent          string
	Workdir        string
	Prompt         string
	PayloadPath    string
	HeadersPath    string
	PayloadPreview string
	ReplayOf       string
	Env            []string
	TimeoutS       uint32
}

// WorkspaceTriggers bridges interactive trigger runs into repose-workspace.
type WorkspaceTriggers interface {
	StartTrigger(ctx context.Context, req WorkspaceTriggerReq) (threadID string, err error)
	CancelTrigger(ctx context.Context, runID, threadID string) error
	ThreadState(threadID string) (state string, present bool)
}

// SetWorkspace wires the repose-workspace trigger bridge into the runner.
// When set, interactive (non-headless) triggers spawn a Workspace thread first
// and fall back to tmux only when ErrWorkspaceUnavailable is returned (I-2771).
func (r *Runner) SetWorkspace(ws WorkspaceTriggers) {
	r.mu.Lock()
	r.ws = ws
	r.mu.Unlock()
}

const maxPayloadPreviewBytes = 4 << 10

func payloadPreview(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	if len(payload) <= maxPayloadPreviewBytes {
		return string(payload)
	}
	cut := payload[:maxPayloadPreviewBytes]
	for len(cut) > 0 && !utf8.Valid(cut) {
		cut = cut[:len(cut)-1]
	}
	return string(cut) + "\n… (truncated)"
}

// OnWorkspaceTriggerDone records the terminal outcome of an interactive
// Workspace trigger run reported by repose-workspace over hooks.sock (I-2771).
// Idempotent: duplicate reports for an already-ended or unknown run are ignored.
func (r *Runner) OnWorkspaceTriggerDone(runID, threadID, state, reason, summary string) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return
	}
	now := r.now()
	r.mu.Lock()
	rn, ok := r.runs[runID]
	if !ok || !rn.Workspace || rn.Ended {
		r.mu.Unlock()
		return
	}
	if threadID != "" && rn.ThreadID == "" {
		rn.ThreadID = threadID
	}
	if summary = cut(summary, SummaryCap); summary != "" && rn.Summary == "" {
		rn.Summary = summary
	}
	st := triggerrun.StateDone
	why := ""
	switch strings.TrimSpace(state) {
	case triggerrun.StateFailed, "error":
		st = triggerrun.StateFailed
		why = strings.TrimSpace(reason)
		if why == "" {
			why = triggerrun.ReasonAgentExit
		}
	case triggerrun.StateTimeout:
		st = triggerrun.StateTimeout
		why = strings.TrimSpace(reason)
		if why == "" {
			why = triggerrun.ReasonTimeout
		}
	default:
		if rn.LoginFailed {
			st = triggerrun.StateFailed
			why = triggerrun.ReasonNotLoggedIn
		}
	}
	rn.Ended, rn.State, rn.Reason, rn.EndedAt, rn.LastSeen = true, st, why, now, now
	snap := *rn
	r.mu.Unlock()

	r.report(&snap, st, why)
	r.removeMark(runID)
}
