package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const (
	// claudeStreamIdleTimeout bounds how long an idle persistent `claude`
	// stream-json subprocess stays warm between turns before being reaped.
	// Matches agy_acp.go and codex_appserver.go to protect 2-4 GB microVMs.
	claudeStreamIdleTimeout = 5 * time.Minute
	// claudeInterruptGrace is how long we wait for Claude Code to acknowledge a
	// protocol-level `control_request: interrupt` with a clean `result` frame
	// before escalating to process signals. Keeping the session alive across
	// clean interrupts prevents orphaned tool_use JSONL corruption and preserves
	// prompt caches (DECISIONS I-2644).
	claudeInterruptGrace = 1500 * time.Millisecond
	// claudeUnreadSteerTimeout ends a run whose turn is over when Claude does not
	// go on to a steer it has not read. A real one starts on it within 100 ms.
	claudeUnreadSteerTimeout = 10 * time.Second
	// claudeStdinWriteTimeout prevents a wedged child with a full pipe buffer
	// from deadlocking graceful interrupt or turn dispatch.
	claudeStdinWriteTimeout = 1500 * time.Millisecond
)

// claudeTurnSink receives parsed Claude stream-json events for one active turn
// (plus any live-injected steered follow-up turns on the same open stream).
type claudeTurnSink struct {
	ctx        context.Context
	runner     *ThreadRunner
	stdin      *safeStdinWriter
	machine    string
	threadID   string
	workDir    string
	homeDir    string
	onSession  func(string)
	approvalWG sync.WaitGroup

	mu                    sync.Mutex
	curTurnID             string
	stepsByID             map[string]ToolStep
	stepTurnID            map[string]string
	substepParent         map[string]string
	substepsByID          map[string]ToolStep
	asyncSubagents        map[string]bool // parent tool_use_id -> running background subagent
	asyncBashTasks        map[string]bool // parent tool_use_id -> running background bash task
	taskToToolUse         map[string]string
	subagentText          map[string]string
	activeBackgroundTasks int
	waitingForBG          bool
	msgOut                map[string]int64
	msgCtx                map[string]int64
	lastMsg               string
	emittedText           bool
	emittedTextByTurn     map[string]bool
	emittedFallback       bool
	lineNum               int
	activeBlockType       string
	activeThinkID         string
	currentStreamMsgID    string
	streamedTextForMsg    bool
	streamedThinkForMsg   bool
	streamedTextByMsgID   map[string]bool
	streamedThinkByMsgID  map[string]bool
	res                   cliRunResult
	pendingInterruptID    string
	interruptAcked        bool
	measuredTokens        int64 // the answer to get_context_usage
	seen                  claudeCompactionSeen
	endPending            bool // the result came, the size is still asked for
	endErr                string
	doneCh                chan struct{}
	doneOnce              sync.Once
	unread                map[string]bool // steers written to Claude that it has not read yet
	receipts              bool            // Claude says when it reads a message; an older one does not
	over                  bool            // the last result came: no steer goes in any more

	// Read loop only.
	state        *claudeProcState
	compaction   *claudeCompaction
	limitedSteps map[string]bool // subagent steps that met the usage limit
	sizeReqID    string          // context usage asked after an automatic compaction
	endReqID     string          // context usage asked when the turn is over
	endTimer     *time.Timer
	unreadTimer  *time.Timer // ends the run when Claude does not go on to an unread steer
}

// claudeProcState is what a Claude process said that the next turn on it
// needs. Only the read loop touches it.
type claudeProcState struct {
	rateLimit       claudeRateLimitInfo // the newest rate_limit_event
	subagentLimited bool                // that event was about a subagent's request
	modelWindows    map[string]int64
}

func newClaudeProcState() *claudeProcState {
	return &claudeProcState{modelWindows: make(map[string]int64)}
}

// newest returns the newest rate_limit_event. A refusal whose window has
// reset since is from an earlier turn and no longer says anything.
func (st *claudeProcState) newest() claudeRateLimitInfo {
	info := st.rateLimit
	if info.Status == "rejected" && info.ResetsAt > 0 && time.Now().Unix() >= info.ResetsAt {
		info.Status = ""
	}
	return info
}

// noteRateLimit keeps a rate_limit_event and returns it.
func (st *claudeProcState) noteRateLimit(line []byte) claudeRateLimitInfo {
	st.rateLimit, st.subagentLimited = parseClaudeRateLimit(line), false
	return st.rateLimit
}

func newClaudeTurnSink(
	ctx context.Context,
	runner *ThreadRunner,
	stdin *safeStdinWriter,
	machine, threadID, turnID, workDir, homeDir string,
	onSession func(string),
) *claudeTurnSink {
	return &claudeTurnSink{
		ctx:                  ctx,
		runner:               runner,
		stdin:                stdin,
		machine:              machine,
		threadID:             threadID,
		workDir:              workDir,
		homeDir:              homeDir,
		onSession:            onSession,
		curTurnID:            turnID,
		stepsByID:            make(map[string]ToolStep),
		stepTurnID:           make(map[string]string),
		substepParent:        make(map[string]string),
		substepsByID:         make(map[string]ToolStep),
		asyncSubagents:       make(map[string]bool),
		asyncBashTasks:       make(map[string]bool),
		taskToToolUse:        make(map[string]string),
		subagentText:         make(map[string]string),
		msgOut:               make(map[string]int64),
		msgCtx:               make(map[string]int64),
		emittedTextByTurn:    make(map[string]bool),
		streamedTextByMsgID:  make(map[string]bool),
		streamedThinkByMsgID: make(map[string]bool),
		doneCh:               make(chan struct{}),
		unread:               make(map[string]bool),
		state:                newClaudeProcState(),
		compaction:           &claudeCompaction{r: runner, machine: machine, threadID: threadID},
		limitedSteps:         make(map[string]bool),
	}
}

func (s *claudeTurnSink) currentTurnID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.curTurnID
}

// steer moves the run to the steer's turn and notes the message as unread. It
// reports false when the run is over: Claude would answer into nothing.
func (s *claudeTurnSink) steer(turnID, msgID string) (prev string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return "", false
	}
	prev, s.curTurnID = s.curTurnID, turnID
	s.unread[msgID] = true
	return prev, true
}

func (s *claudeTurnSink) unsteer(prev, msgID string) {
	s.mu.Lock()
	delete(s.unread, msgID)
	s.curTurnID = prev
	s.mu.Unlock()
}

func (s *claudeTurnSink) replaySteer(turnID, msgID string) {
	s.mu.Lock()
	s.curTurnID = turnID
	if msgID != "" {
		s.unread[msgID] = true
	}
	s.mu.Unlock()
}

func (s *claudeTurnSink) unreadIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.unread))
}

// hasUnread reports whether Claude still holds a steer it has not read. It
// starts on that one by itself once the turn is over, so its process must not
// serve another turn.
func (s *claudeTurnSink) hasUnread() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.receipts && len(s.unread) > 0
}

func (s *claudeTurnSink) stepOwnerTurnLocked(stepID string) string {
	if tid := s.stepTurnID[stepID]; tid != "" {
		return tid
	}
	return s.curTurnID
}

func (s *claudeTurnSink) bgCountsLocked() (total int, subagentCount int) {
	subagentCount = len(s.asyncSubagents)
	tracked := len(s.asyncSubagents) + len(s.asyncBashTasks)
	total = tracked
	if s.activeBackgroundTasks > total {
		total = s.activeBackgroundTasks
	}
	return total, subagentCount
}

func (s *claudeTurnSink) setPendingInterruptID(id string) {
	s.mu.Lock()
	s.pendingInterruptID = id
	s.mu.Unlock()
}

func (s *claudeTurnSink) finish(errMsg string, interrupted bool) {
	s.mu.Lock()
	if errMsg != "" && s.res.ErrMsg == "" {
		s.res.ErrMsg = errMsg
	}
	if interrupted {
		s.interruptAcked = true
	}
	s.mu.Unlock()
	s.doneOnce.Do(func() { close(s.doneCh) })
}

func (s *claudeTurnSink) snapshotResult() (cliRunResult, string, map[string]ToolStep, map[string]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := s.res
	if s.lastMsg != "" && s.msgCtx[s.lastMsg] > 0 {
		res.ContextTokens = s.msgCtx[s.lastMsg]
	}
	if s.measuredTokens > 0 {
		res.ContextTokens = s.measuredTokens
	}
	res.compaction = s.seen.frozen()
	if len(s.msgOut) > 0 {
		var outSum int64
		for _, v := range s.msgOut {
			outSum += v
		}
		res.OutputTokens = outSum
	}
	res.EmittedText = s.emittedText
	steps := make(map[string]ToolStep, len(s.stepsByID))
	for k, v := range s.stepsByID {
		steps[k] = v
	}
	stepTurns := make(map[string]string, len(s.stepTurnID))
	for k, v := range s.stepTurnID {
		stepTurns[k] = v
	}
	return res, s.curTurnID, steps, stepTurns, s.interruptAcked
}

// handleLine takes one line of the process's output. The read loop calls it.
func (s *claudeTurnSink) handleLine(rawLine []byte) {
	s.handleEvent(rawLine)
	s.keepCompaction()
}

// keepCompaction copies what the compaction says so far to where the turn's
// result is read from.
func (s *claudeTurnSink) keepCompaction() {
	seen := s.compaction.seenSoFar()
	s.mu.Lock()
	s.seen = seen
	s.mu.Unlock()
}

// processExited closes what the process left open. The read loop calls it.
// It reports whether the turn had its result already: how the process ended
// after that says nothing about the turn.
func (s *claudeTurnSink) processExited() bool {
	s.compaction.exited()
	s.keepCompaction()
	return s.endedAlready()
}

// endedAlready reports whether the turn's result came and only the size is
// still asked for. It ends the turn then.
func (s *claudeTurnSink) endedAlready() bool {
	s.mu.Lock()
	pending, errMsg := s.endPending, s.endErr
	s.mu.Unlock()
	if pending {
		s.finish(errMsg, false)
	}
	return pending
}

func (s *claudeTurnSink) askContextUsage(id string) {
	if !s.runner.tellOnce(s.machine, s.threadID, id) {
		return // a daemon before this one asked: the answer is in the journal, or comes
	}
	// The pipe can be full while the child is busy: never block the reader.
	go func() { _ = s.stdin.WriteLine(buildClaudeContextUsageRequest(id)) }()
}

func (s *claudeTurnSink) handleEvent(rawLine []byte) {
	line := bytes.TrimSpace(rawLine)
	if len(line) == 0 {
		return
	}

	s.mu.Lock()
	s.lineNum++
	lineNum := s.lineNum
	activeTID := s.curTurnID
	s.mu.Unlock()

	if line[0] != '{' {
		if s.ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		wasWaiting := s.waitingForBG
		s.waitingForBG = false
		bgTotal, _ := s.bgCountsLocked()
		chunk := string(rawLine)
		if s.emittedFallback || s.emittedTextByTurn[activeTID] {
			chunk = "\n" + chunk
		}
		s.emittedFallback = true
		s.emittedText = true
		s.emittedTextByTurn[activeTID] = true
		s.mu.Unlock()
		if wasWaiting {
			s.runner.setActiveWaitingBackground(s.machine, s.threadID, activeTID, false, bgTotal)
		}
		s.runner.emitDelta(s.machine, s.threadID, activeTID, chunk)
		return
	}

	var ev struct {
		Type            string          `json:"type"`
		Subtype         string          `json:"subtype"`
		SessionID       string          `json:"session_id"`
		ParentToolUseID string          `json:"parent_tool_use_id"`
		RequestID       string          `json:"request_id"`
		Request         json.RawMessage `json:"request"`
		Response        json.RawMessage `json:"response"`
		IsError         bool            `json:"is_error"`
		Result          string          `json:"result"`
		Error           string          `json:"error"`
		TerminalReason  string          `json:"terminal_reason"`
		APIError        string          `json:"api_error"`
		LocalCommand    string          `json:"local_command"`
		IsSynthetic     bool            `json:"isSynthetic"`
		IsReplay        bool            `json:"isReplay"`
		UUID            string          `json:"uuid"`
		Usage           *claudeUsage    `json:"usage"`
		Message         json.RawMessage `json:"message"`
		Event           json.RawMessage `json:"event"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
		return
	}
	if ev.SessionID != "" {
		s.mu.Lock()
		changed := s.res.SessionID != ev.SessionID
		s.res.SessionID = ev.SessionID
		s.mu.Unlock()
		if changed && s.onSession != nil {
			s.onSession(ev.SessionID)
		}
	}
	// Once the turn context is cancelled, stop emitting late streaming deltas or
	// tool steps into the cancelled turn, while still observing control_response
	// and result frames so protocol-level interrupt unwinds cleanly.
	if s.ctx.Err() != nil && ev.Type != "result" && ev.Type != "control_response" {
		return
	}

	syncBGState := func() {
		s.mu.Lock()
		cnt, _ := s.bgCountsLocked()
		tid := s.curTurnID
		if cnt == 0 {
			s.waitingForBG = false
		}
		s.mu.Unlock()
		s.runner.setActiveBackgroundWork(s.machine, s.threadID, tid, cnt > 0, cnt)
	}
	markParentActive := func() {
		s.mu.Lock()
		if !s.waitingForBG {
			s.mu.Unlock()
			return
		}
		s.waitingForBG = false
		cnt, _ := s.bgCountsLocked()
		tid := s.curTurnID
		s.mu.Unlock()
		s.runner.setActiveWaitingBackground(s.machine, s.threadID, tid, false, cnt)
	}

	if s.unreadTimer != nil && (ev.Type == "assistant" || ev.Type == "user" || ev.Type == "stream_event" || ev.Type == "system") {
		s.unreadTimer.Stop()
		s.unreadTimer = nil
	}

	compaction := s.compaction
	switch ev.Type {
	case "system":
		if ev.ParentToolUseID != "" && (ev.Subtype == "status" || ev.Subtype == "compact_boundary") {
			return // a subagent's context, not the thread's
		}
		switch ev.Subtype {
		case "init":
			markParentActive()
		case "status":
			compaction.status(line, activeTID)
		case "compact_boundary":
			compaction.boundary(line, activeTID)
			// Every size read so far is from before.
			s.mu.Lock()
			clear(s.msgCtx)
			s.lastMsg = ""
			s.res.ContextTokens = 0
			s.measuredTokens = 0
			s.mu.Unlock()
		case "api_retry":
			s.runner.showAgentRetry(s.machine, s.threadID, activeTID)
		case "background_tasks_changed":
			var bt struct {
				Tasks []json.RawMessage `json:"tasks"`
			}
			if json.Unmarshal(line, &bt) == nil {
				s.mu.Lock()
				s.activeBackgroundTasks = len(bt.Tasks)
				s.mu.Unlock()
				syncBGState()
			}
		case "task_started":
			var ts struct {
				TaskID         string `json:"task_id"`
				ToolUseID      string `json:"tool_use_id"`
				TaskType       string `json:"task_type"`
				Description    string `json:"description"`
				SubagentType   string `json:"subagent_type"`
				IsBackgrounded bool   `json:"is_backgrounded"`
			}
			if json.Unmarshal(line, &ts) == nil && ts.ToolUseID != "" {
				var emitStep *ToolStep
				var ownerTID string
				s.mu.Lock()
				if ts.TaskID != "" {
					s.taskToToolUse[ts.TaskID] = ts.ToolUseID
				}
				parent, hasParent := s.stepsByID[ts.ToolUseID]
				isSubagentTask := strings.EqualFold(ts.TaskType, "local_agent") ||
					ts.SubagentType != "" ||
					(hasParent && parent.Kind == "subagent")
				if ts.IsBackgrounded {
					if isSubagentTask {
						s.asyncSubagents[ts.ToolUseID] = true
					} else {
						s.asyncBashTasks[ts.ToolUseID] = true
					}
				}
				if hasParent {
					if isSubagentTask {
						if ts.TaskID != "" {
							parent.SubagentID = ts.TaskID
						}
						if ts.SubagentType != "" && (parent.SubagentRole == "" || parent.SubagentRole == "subagent") {
							parent.SubagentRole = strings.ToLower(truncateUTF8(ts.SubagentType, 32))
						}
						parent.SubagentStatus = "running"
					}
					parent.Status = "running"
					s.stepsByID[ts.ToolUseID] = parent
					ownerTID = s.stepOwnerTurnLocked(ts.ToolUseID)
					cp := parent
					emitStep = &cp
				}
				s.mu.Unlock()
				if ts.IsBackgrounded {
					syncBGState()
				}
				if emitStep != nil {
					s.runner.emitStep(s.machine, s.threadID, ownerTID, *emitStep)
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
				var emitStep *ToolStep
				var ownerTID string
				s.mu.Lock()
				toolUseID := fallbackStr(tp.ToolUseID, s.taskToToolUse[tp.TaskID])
				if parent, ok := s.stepsByID[toolUseID]; ok {
					if d := strings.TrimSpace(tp.Description); d != "" {
						parent.Summary = truncateUTF8(d, 120)
					}
					if tp.Usage != nil && tp.Usage.DurationMs > 0 {
						parent.DurationMs = tp.Usage.DurationMs
					}
					parent.Status = "running"
					if parent.Kind == "subagent" {
						parent.SubagentStatus = "running"
					}
					s.stepsByID[toolUseID] = parent
					ownerTID = s.stepOwnerTurnLocked(toolUseID)
					cp := parent
					emitStep = &cp
				}
				s.mu.Unlock()
				if emitStep != nil {
					s.runner.emitStep(s.machine, s.threadID, ownerTID, *emitStep)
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
					var emitStep *ToolStep
					var ownerTID string
					s.mu.Lock()
					toolUseID := fallbackStr(tu.ToolUseID, s.taskToToolUse[tu.TaskID])
					delete(s.asyncSubagents, toolUseID)
					delete(s.asyncBashTasks, toolUseID)
					if parent, ok := s.stepsByID[toolUseID]; ok && parent.Status == "running" {
						parent.Status = "error"
						if parent.Kind == "subagent" {
							parent.SubagentStatus = "error"
							if parent.ErrorMsg == "" {
								parent.ErrorMsg = "Subagent " + stLow
							}
						} else if parent.ErrorMsg == "" {
							parent.ErrorMsg = "Background task " + stLow
						}
						parent.Summary = ""
						s.stepsByID[toolUseID] = parent
						ownerTID = s.stepOwnerTurnLocked(toolUseID)
						cp := parent
						emitStep = &cp
					}
					s.mu.Unlock()
					syncBGState()
					if emitStep != nil {
						s.runner.emitStep(s.machine, s.threadID, ownerTID, *emitStep)
					}
				}
			}
		case "task_notification":
			var tn struct {
				TaskID     string `json:"task_id"`
				ToolUseID  string `json:"tool_use_id"`
				Status     string `json:"status"`
				Summary    string `json:"summary"`
				OutputFile string `json:"output_file"`
				Usage      *struct {
					DurationMs int64 `json:"duration_ms"`
				} `json:"usage"`
			}
			if json.Unmarshal(line, &tn) == nil {
				var emitStep *ToolStep
				var ownerTID string
				// A background command's output is in the file the CLI names
				// here, and nowhere in the stream.
				taskOutput := readClaudeTaskOutput(tn.OutputFile)
				s.mu.Lock()
				toolUseID := fallbackStr(tn.ToolUseID, s.taskToToolUse[tn.TaskID])
				inBackground := s.asyncSubagents[toolUseID] || s.asyncBashTasks[toolUseID]
				delete(s.asyncSubagents, toolUseID)
				delete(s.asyncBashTasks, toolUseID)
				parent, ok := s.stepsByID[toolUseID]
				if ok && parent.Kind != "subagent" && !inBackground {
					// A command in the foreground: its tool_result follows and
					// holds the output. The summary here is its description.
					ok = false
				}
				if ok {
					stLow := strings.ToLower(strings.TrimSpace(tn.Status))
					if stLow == "completed" || stLow == "ok" || stLow == "success" || stLow == "" {
						parent.Status = "ok"
					} else {
						parent.Status = "error"
					}
					if parent.Kind == "subagent" {
						parent.SubagentStatus = parent.Status
					}
					parent.Summary = ""
					if tn.Usage != nil && tn.Usage.DurationMs > 0 {
						parent.DurationMs = tn.Usage.DurationMs
					}
					reply := strings.TrimSpace(fallbackStr(s.subagentText[toolUseID], cleanClaudeSubagentSummary(tn.Summary)))
					if parent.Kind != "subagent" {
						// The summary says that the command ended, not what it printed.
						if taskOutput != "" {
							parent.Output = taskOutput
						}
					} else if reply != "" {
						parent.Output = truncateUTF8(reply, maxToolOutputLen)
					}
					if parent.Status == "error" && parent.ErrorMsg == "" {
						prefix := "Subagent "
						if parent.Kind != "subagent" {
							prefix = "Background task "
						}
						parent.ErrorMsg = truncateUTF8(fallbackStr(reply, prefix+stLow), 240)
					}
					for i := range parent.Substeps {
						if parent.Substeps[i].Status == "running" {
							parent.Substeps[i].Status = parent.Status
						}
					}
					s.stepsByID[toolUseID] = parent
					ownerTID = s.stepOwnerTurnLocked(toolUseID)
					cp := parent
					emitStep = &cp
				}
				s.mu.Unlock()
				syncBGState()
				if emitStep != nil {
					s.runner.emitStep(s.machine, s.threadID, ownerTID, *emitStep)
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
		if json.Unmarshal(ev.Event, &se) != nil {
			return
		}
		switch se.Type {
		case "message_start":
			markParentActive()
			s.mu.Lock()
			s.currentStreamMsgID = ""
			if se.Message != nil {
				s.currentStreamMsgID = se.Message.ID
			}
			s.streamedTextForMsg = false
			s.streamedThinkForMsg = false
			s.mu.Unlock()
		case "content_block_start":
			if se.ContentBlock.Type == "thinking" {
				markParentActive()
			}
			var emitStep *ToolStep
			s.mu.Lock()
			s.activeBlockType = se.ContentBlock.Type
			if s.activeBlockType == "thinking" {
				thinkID := fmt.Sprintf("step-think-%d", lineNum)
				s.activeThinkID = thinkID
				st := ToolStep{
					ID:     thinkID,
					Kind:   "think",
					Label:  "Thinking",
					Status: "running",
				}
				s.stepsByID[thinkID] = st
				s.stepTurnID[thinkID] = activeTID
				s.streamedThinkForMsg = true
				if s.currentStreamMsgID != "" {
					s.streamedThinkByMsgID[s.currentStreamMsgID] = true
				}
				cp := st
				emitStep = &cp
			}
			s.mu.Unlock()
			if emitStep != nil {
				s.runner.emitStep(s.machine, s.threadID, activeTID, *emitStep)
			}
		case "content_block_delta":
			switch se.Delta.Type {
			case "thinking_delta":
				if se.Delta.Thinking != "" {
					var thinkID, ownerTID string
					s.mu.Lock()
					if s.activeThinkID != "" {
						thinkID = s.activeThinkID
						st := s.stepsByID[thinkID]
						st.Output = truncateUTF8(st.Output+se.Delta.Thinking, maxToolOutputLen)
						s.stepsByID[thinkID] = st
						ownerTID = s.stepOwnerTurnLocked(thinkID)
						s.streamedThinkForMsg = true
						if s.currentStreamMsgID != "" {
							s.streamedThinkByMsgID[s.currentStreamMsgID] = true
						}
					}
					s.mu.Unlock()
					if thinkID != "" {
						s.runner.emitStepDelta(s.machine, s.threadID, ownerTID, thinkID, se.Delta.Thinking)
					}
				}
			case "text_delta":
				if se.Delta.Text != "" {
					markParentActive()
					s.mu.Lock()
					s.emittedText = true
					s.emittedTextByTurn[activeTID] = true
					s.streamedTextForMsg = true
					if s.currentStreamMsgID != "" {
						s.streamedTextByMsgID[s.currentStreamMsgID] = true
					}
					s.mu.Unlock()
					s.runner.emitDelta(s.machine, s.threadID, activeTID, se.Delta.Text)
				}
			}
		case "content_block_stop":
			var emitStep *ToolStep
			var ownerTID string
			s.mu.Lock()
			if s.activeBlockType == "thinking" && s.activeThinkID != "" {
				st := s.stepsByID[s.activeThinkID]
				st.Label = "Thought"
				st.Status = "ok"
				s.stepsByID[s.activeThinkID] = st
				ownerTID = s.stepOwnerTurnLocked(s.activeThinkID)
				cp := st
				emitStep = &cp
				s.activeThinkID = ""
			}
			s.activeBlockType = ""
			s.mu.Unlock()
			if emitStep != nil {
				s.runner.emitStep(s.machine, s.threadID, ownerTID, *emitStep)
			}
		}

	case "rate_limit_event":
		info := s.state.noteRateLimit(line)
		compaction.limit = nil
		if info.Status == "rejected" {
			compaction.limit = info.limit()
		}
		s.runner.reportUsage(s.machine, s.threadID, AgentClaude, info.windows(), info.UsingOverage)

	case "control_request":
		var creq claudeControlRequest
		if json.Unmarshal(ev.Request, &creq) == nil && creq.Subtype == "can_use_tool" && ev.RequestID != "" {
			reqID := ev.RequestID
			approvalTID := activeTID
			s.approvalWG.Add(1)
			go func(requestID, targetTID string, req claudeControlRequest) {
				defer s.approvalWG.Done()
				_ = s.runner.handleClaudeToolApproval(s.ctx, s.machine, s.threadID, targetTID, requestID, req, s.stdin)
			}(reqID, approvalTID, creq)
		}

	case "assistant":
		if ev.Error == claudeAuthFailedError && ev.ParentToolUseID == "" {
			s.mu.Lock()
			s.res.AuthFailed = true
			s.mu.Unlock()
		}
		if ev.Error == "rate_limit" {
			limit := claudeRefusal(ev.APIError, s.state.newest(), s.state.subagentLimited)
			if limit != nil && ev.ParentToolUseID == "" {
				s.mu.Lock()
				s.res.Limit = limit
				s.mu.Unlock()
				return // the turn's end says it, once
			}
			if limit != nil {
				// A subagent met the limit. Its parent goes on, and is
				// refused itself if the limit is the whole plan's.
				s.state.subagentLimited = true
				s.limitedSteps[ev.ParentToolUseID] = true
			}
		}
		var msg claudeAssistantMsg
		if json.Unmarshal(ev.Message, &msg) != nil {
			return
		}
		if ev.ParentToolUseID != "" {
			type subEmit struct {
				ownerTID string
				parentID string
				child    ToolStep
			}
			var emits []subEmit
			s.mu.Lock()
			if parent, hasParent := s.stepsByID[ev.ParentToolUseID]; hasParent {
				ownerTID := s.stepOwnerTurnLocked(ev.ParentToolUseID)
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
								s.stepsByID[ev.ParentToolUseID] = parent
								emits = append(emits, subEmit{ownerTID: ownerTID, parentID: parent.ID, child: child})
							}
						}
					case "tool_use":
						callID := fallbackStr(b.ID, fmt.Sprintf("subcall-%d-%d", lineNum, bi))
						var inputMap map[string]any
						_ = json.Unmarshal(b.Input, &inputMap)
						child := buildSemanticToolStep(callID, b.Name, inputMap, string(b.Input), s.workDir, s.homeDir, true)
						if _, ok := appendSubstepCapped(&parent, child); ok {
							s.stepsByID[ev.ParentToolUseID] = parent
							s.substepParent[callID] = ev.ParentToolUseID
							s.substepsByID[callID] = child
							emits = append(emits, subEmit{ownerTID: ownerTID, parentID: parent.ID, child: child})
						}
					case "text":
						if txt := strings.TrimSpace(b.Text); txt != "" && !isPlaceholderAssistantText(txt) {
							s.subagentText[ev.ParentToolUseID] = txt
						}
					}
				}
				s.mu.Unlock()
				for _, em := range emits {
					s.runner.emitSubstep(s.machine, s.threadID, em.ownerTID, em.parentID, em.child)
				}
				return
			}
			s.mu.Unlock()
		}

		markParentActive()
		type outAction struct {
			step  *ToolStep
			delta string
		}
		var actions []outAction
		var sizeAfter int64 // the first size since a compaction
		s.mu.Lock()
		msgKey := fallbackStr(msg.ID, fmt.Sprintf("stream-%d", lineNum))
		if ctxTok := msg.Usage.contextTotal(); ctxTok > 0 {
			if ctxTok > s.msgCtx[msgKey] {
				s.msgCtx[msgKey] = ctxTok
			}
			s.lastMsg = msgKey
			s.res.ContextTokens = s.msgCtx[msgKey]
			if compaction.wantSize {
				compaction.wantSize = false
				sizeAfter = ctxTok
			}
		}
		if msg.Usage.OutputTokens > s.msgOut[msgKey] {
			s.msgOut[msgKey] = msg.Usage.OutputTokens
		}
		skipStreamedThink := s.streamedThinkForMsg || (msg.ID != "" && s.streamedThinkByMsgID[msg.ID])
		skipStreamedText := s.streamedTextForMsg || (msg.ID != "" && s.streamedTextByMsgID[msg.ID])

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
					s.stepsByID[thinkID] = st
					s.stepTurnID[thinkID] = activeTID
					if msg.ID != "" {
						s.streamedThinkByMsgID[msg.ID] = true
					}
					cp := st
					actions = append(actions, outAction{step: &cp})
				}
			case "tool_use":
				callID := fallbackStr(b.ID, fmt.Sprintf("call-%d-%d", lineNum, bi))
				var inputMap map[string]any
				_ = json.Unmarshal(b.Input, &inputMap)
				step := buildSemanticToolStep(callID, b.Name, inputMap, string(b.Input), s.workDir, s.homeDir, true)
				s.stepsByID[callID] = step
				s.stepTurnID[callID] = activeTID
				cp := step
				actions = append(actions, outAction{step: &cp})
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
				chunk := txt
				if s.emittedTextByTurn[activeTID] && !strings.HasPrefix(txt, "\n") {
					chunk = "\n\n" + txt
				}
				s.emittedText = true
				s.emittedTextByTurn[activeTID] = true
				if msg.ID != "" {
					s.streamedTextByMsgID[msg.ID] = true
				}
				actions = append(actions, outAction{delta: chunk})
			}
		}
		s.streamedTextForMsg = false
		s.streamedThinkForMsg = false
		s.mu.Unlock()

		if sizeAfter > 0 {
			s.runner.reportContext(s.machine, s.threadID, compaction.turnID, contextReport{Tokens: sizeAfter})
		}
		for _, act := range actions {
			if act.step != nil {
				s.runner.emitStep(s.machine, s.threadID, activeTID, *act.step)
			}
			if act.delta != "" {
				s.runner.emitDelta(s.machine, s.threadID, activeTID, act.delta)
			}
		}

	case "user":
		if ev.IsReplay {
			s.mu.Lock()
			s.receipts = true
			delete(s.unread, ev.UUID)
			s.mu.Unlock()
			return
		}
		var msg struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(ev.Message, &msg) != nil || len(msg.Content) == 0 {
			return
		}
		if ev.IsSynthetic && ev.ParentToolUseID == "" && compaction.summary(msg.Content) {
			if s.stdin != nil && !compaction.manualRun {
				s.sizeReqID = "ctx-" + lineKey(rawLine)
				s.askContextUsage(s.sizeReqID)
			}
			return
		}
		if msg.Content[0] != '[' {
			return
		}
		var blocks []claudeContentBlock
		if json.Unmarshal(msg.Content, &blocks) != nil {
			return
		}
		// The CLI can move a running command to the background. Its
		// tool_result is then a note that it still runs, not its output.
		var moved struct {
			Result struct {
				BackgroundTaskID string `json:"backgroundTaskId"`
			} `json:"tool_use_result"`
		}
		if len(blocks) == 1 && json.Unmarshal(line, &moved) == nil && moved.Result.BackgroundTaskID != "" {
			s.mu.Lock()
			if step, ok := s.stepsByID[blocks[0].ToolUseID]; ok && step.Kind == "bash" {
				s.asyncBashTasks[blocks[0].ToolUseID] = true
				s.taskToToolUse[moved.Result.BackgroundTaskID] = blocks[0].ToolUseID
			}
			s.mu.Unlock()
		}
		for _, b := range blocks {
			if b.Type != "tool_result" {
				continue
			}
			var subEmit *struct {
				ownerTID string
				parentID string
				child    ToolStep
			}
			var stepEmit *struct {
				ownerTID string
				step     ToolStep
			}
			needSyncBG := false

			s.mu.Lock()
			if parentID, isSub := s.substepParent[b.ToolUseID]; isSub {
				if child, ok := s.substepsByID[b.ToolUseID]; ok {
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
					s.substepsByID[b.ToolUseID] = child
					if parent, hasParent := s.stepsByID[parentID]; hasParent {
						appendSubstepCapped(&parent, child)
						s.stepsByID[parentID] = parent
						subEmit = &struct {
							ownerTID string
							parentID string
							child    ToolStep
						}{ownerTID: s.stepOwnerTurnLocked(parentID), parentID: parent.ID, child: child}
					}
				}
				s.mu.Unlock()
				if subEmit != nil {
					s.runner.emitSubstep(s.machine, s.threadID, subEmit.ownerTID, subEmit.parentID, subEmit.child)
				}
				continue
			}

			if step, ok := s.stepsByID[b.ToolUseID]; ok {
				rawOut := extractToolResultText(b.Content)
				ownerTID := s.stepOwnerTurnLocked(b.ToolUseID)
				if step.Kind == "subagent" && !b.IsError && (s.asyncSubagents[b.ToolUseID] || strings.HasPrefix(strings.TrimSpace(rawOut), "Async agent launched successfully")) {
					s.asyncSubagents[b.ToolUseID] = true
					step.Status = "running"
					step.SubagentStatus = "running"
					s.stepsByID[b.ToolUseID] = step
					stepEmit = &struct {
						ownerTID string
						step     ToolStep
					}{ownerTID: ownerTID, step: step}
					needSyncBG = true
					s.mu.Unlock()
					s.runner.emitStep(s.machine, s.threadID, stepEmit.ownerTID, stepEmit.step)
					if needSyncBG {
						syncBGState()
					}
					continue
				}
				if step.Kind == "bash" && !b.IsError && s.asyncBashTasks[b.ToolUseID] {
					step.Status = "running"
					s.stepsByID[b.ToolUseID] = step
					stepEmit = &struct {
						ownerTID string
						step     ToolStep
					}{ownerTID: ownerTID, step: step}
					needSyncBG = true
					s.mu.Unlock()
					s.runner.emitStep(s.machine, s.threadID, stepEmit.ownerTID, stepEmit.step)
					if needSyncBG {
						syncBGState()
					}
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
					cleaned := fallbackStr(s.subagentText[b.ToolUseID], cleanClaudeSubagentSummary(rawOut))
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
					if s.limitedSteps[b.ToolUseID] {
						step.Status = "error"
					}
					step.SubagentStatus = step.Status
					step.Summary = ""
				}
				s.stepsByID[b.ToolUseID] = step
				stepEmit = &struct {
					ownerTID string
					step     ToolStep
				}{ownerTID: ownerTID, step: step}
			}
			s.mu.Unlock()
			if stepEmit != nil {
				s.runner.emitStep(s.machine, s.threadID, stepEmit.ownerTID, stepEmit.step)
			}
		}

	case "control_response":
		if u, ok := parseClaudeContextUsage(line, s.endReqID); ok {
			s.endReqID = ""
			if s.endTimer != nil {
				s.endTimer.Stop()
			}
			rep := u.report(s.state.modelWindows)
			s.mu.Lock()
			s.measuredTokens = rep.Tokens
			errMsg := s.endErr
			s.mu.Unlock()
			s.runner.reportContext(s.machine, s.threadID, activeTID, rep)
			s.finish(errMsg, false)
			return
		}
		if u, ok := parseClaudeContextUsage(line, s.sizeReqID); ok {
			s.sizeReqID = ""
			if compaction.wantSize && u.TotalTokens > 0 {
				compaction.wantSize = false
				s.runner.reportContext(s.machine, s.threadID, compaction.turnID, u.report(s.state.modelWindows))
			}
			return
		}
		var resp struct {
			RequestID string `json:"request_id"`
			Subtype   string `json:"subtype"`
		}
		_ = json.Unmarshal(ev.Response, &resp)
		reqID := fallbackStr(resp.RequestID, ev.RequestID)
		s.mu.Lock()
		// The answer to a withdrawal: the steer is out of Claude's queue, or it
		// is the turn that the interrupt behind this request ends.
		if resp.Subtype == "success" {
			delete(s.unread, reqID)
		}
		matchedInterrupt := s.pendingInterruptID != "" && reqID == s.pendingInterruptID
		wasWaitingBG := s.waitingForBG
		if matchedInterrupt && wasWaitingBG {
			s.waitingForBG = false
		}
		s.mu.Unlock()
		// When Claude already emitted a result and is only idling for background
		// tasks, no second result arrives after interrupt; finish on the ack so
		// the healthy warm process is kept alive instead of force-killed.
		if matchedInterrupt && wasWaitingBG {
			s.runner.setActiveLiveInjector(s.machine, s.threadID, activeTID, nil)
			s.runner.setActiveBackgroundWork(s.machine, s.threadID, activeTID, false, 0)
			s.finish("", true)
		}

	case "result":
		var emitFallback string
		var waitBG bool
		var bgTotal int
		var doneErr string
		var interrupted bool
		var mu struct {
			ModelUsage map[string]struct {
				ContextWindow int64 `json:"contextWindow"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal(line, &mu) == nil {
			for m, u := range mu.ModelUsage {
				s.state.modelWindows[m] = u.ContextWindow
			}
		}

		s.mu.Lock()
		if ev.Usage != nil {
			// The result adds up every request of the turn, so after a
			// compaction it says nothing about the size now.
			if s.res.ContextTokens == 0 && !compaction.compacted {
				if c := ev.Usage.contextTotal(); c > 0 {
					s.res.ContextTokens = c
				}
			}
			if len(s.msgOut) == 0 && ev.Usage.OutputTokens > 0 {
				s.res.OutputTokens = ev.Usage.OutputTokens
			}
		}
		if strings.EqualFold(ev.Subtype, "interrupted") || strings.EqualFold(ev.Error, "interrupted") {
			interrupted = true
		}
		// Background work can wake the agent after it was refused. The
		// newest answer is how the turn ended.
		limit := s.res.Limit
		if !ev.IsError {
			s.res.Limit = nil
		}
		// A steer that came during the last words of a reply is still unread
		// here. Claude answers it next, with a result of its own.
		if s.receipts && len(s.unread) > 0 && !interrupted && s.ctx.Err() == nil {
			errText := ""
			if ev.IsError {
				errText = strings.TrimSpace(fallbackStr(ev.Result, ev.Error))
			}
			s.mu.Unlock()
			if limit != nil && !ev.IsError {
				s.runner.setActiveLimited(s.machine, s.threadID, nil)
			}
			s.unreadTimer = time.AfterFunc(claudeUnreadSteerTimeout, func() {
				s.mu.Lock()
				s.over = true
				s.mu.Unlock()
				s.runner.setActiveLiveInjector(s.machine, s.threadID, s.currentTurnID(), nil)
				s.finish(errText, false)
			})
			return
		}
		if ev.IsError && !interrupted {
			doneErr = strings.TrimSpace(fallbackStr(ev.Result, ev.Error))
			if ev.TerminalReason == "rapid_refill_breaker" {
				doneErr = "Claude compacted three times in a row and filled its context again each time. Ask it to read less at once, or start a fresh session."
			}
		} else if compaction.manualRun || (compaction.seen && ev.LocalCommand == "compact") {
			// The step already says how it went.
		} else if !ev.IsError && !s.emittedTextByTurn[activeTID] && strings.TrimSpace(ev.Result) != "" {
			emitFallback = ev.Result
			s.emittedText = true
			s.emittedTextByTurn[activeTID] = true
		}
		bgTotal, _ = s.bgCountsLocked()
		if bgTotal == 0 || interrupted {
			s.waitingForBG = false
			waitBG = false
		} else {
			s.waitingForBG = true
			waitBG = true
		}
		s.over = !waitBG
		// Ask how full the context is before the turn ends. The process
		// stays for the next turn, so only the turn waits for the answer.
		askSize := !waitBG && !interrupted && s.stdin != nil && s.ctx.Err() == nil && s.endReqID == ""
		if askSize {
			s.endPending, s.endErr = true, doneErr
		}
		s.mu.Unlock()

		if limit != nil && !ev.IsError {
			s.runner.setActiveLimited(s.machine, s.threadID, nil)
		}
		if emitFallback != "" {
			s.runner.emitDelta(s.machine, s.threadID, activeTID, emitFallback)
		}
		if waitBG {
			if ev.IsError && limit != nil {
				s.runner.setActiveLimited(s.machine, s.threadID, limit)
			}
			s.runner.setActiveWaitingBackground(s.machine, s.threadID, activeTID, true, bgTotal)
			return
		}
		s.runner.setActiveLiveInjector(s.machine, s.threadID, activeTID, nil)
		s.runner.setActiveBackgroundWork(s.machine, s.threadID, activeTID, false, 0)
		if !askSize {
			s.finish(doneErr, interrupted)
			return
		}
		s.endReqID = "ctx-" + lineKey(rawLine)
		s.askContextUsage(s.endReqID)
		s.endTimer = time.AfterFunc(claudeContextUsageTimeout, func() { s.finish(doneErr, false) })
	}
}

// readClaudeTaskOutput reads what a background command printed from the file
// a task_notification names. Anything but a plain file reads as nothing.
func readClaudeTaskOutput(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	buf, _ := io.ReadAll(io.LimitReader(f, maxRedactScanBytes))
	return captureToolOutput(strings.TrimRight(string(buf), "\n"), maxToolOutputLen)
}

// claudeStreamProc owns one long-lived `claude -p --input-format stream-json --output-format stream-json`
// subprocess bound to a single Workspace thread. Keeping the process alive across
// turns avoids cold restarts, preserves prompt caches, enables non-destructive
// Steer on every turn, and lets Interrupt unwind cleanly without killing -pid (I-2644).
type claudeStreamProc struct {
	key       string
	machine   string
	threadID  string
	runner    *ThreadRunner
	state     *claudeProcState // read loop only
	past      bool             // read loop only: the lines are the journal's
	workDir   string
	homeDir   string
	model     string
	effort    EffortLevel
	io        *agentIO
	pid       int
	stdin     *safeStdinWriter
	stdout    io.ReadCloser
	stderr    *cliStderrBuffer
	onExitPID func(int)

	mu              sync.Mutex
	closed          bool
	sessionID       string
	accessMode      AccessMode
	askSettings     string // the rules to ask that it was started with
	surfaceHintSent bool
	sink            *claudeTurnSink
	active          bool
	lastUsed        time.Time
	deadCh          chan struct{}
	closeErr        error
}

func (p *claudeStreamProc) isAlive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.deadCh:
		return false
	default:
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		return !closed
	}
}

func (p *claudeStreamProc) writeLineTimed(line []byte, timeout time.Duration) error {
	return p.writeNotedTimed(nil, line, timeout)
}

func (p *claudeStreamProc) writeNotedTimed(n *heldNote, line []byte, timeout time.Duration) error {
	if p == nil || p.stdin == nil {
		return errors.New("claude stdin closed")
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- p.stdin.writeNoted(p.io, n, line)
	}()
	select {
	case err := <-errCh:
		return err
	case <-time.After(timeout):
		return errors.New("claude stdin write timed out")
	}
}

func (p *claudeStreamProc) readLoop() {
	defer func() {
		_ = p.stdout.Close()
		werr := p.io.wait()
		p.mu.Lock()
		p.closed = true
		p.closeErr = werr
		sink := p.sink
		p.sink = nil
		p.mu.Unlock()
		if p.stdin != nil {
			p.stdin.Close()
		}
		if p.onExitPID != nil && p.pid > 1 {
			p.onExitPID(0)
		}
		close(p.deadCh)
		if sink != nil {
			errMsg := ""
			if werr != nil {
				errMsg = conciseCLIError(p.stderr.String(), "", werr)
			}
			// It may have died while compacting: the step must not run on.
			if !sink.processExited() {
				sink.finish(errMsg, false)
			}
		}
	}()

	br := bufio.NewReaderSize(p.stdout, 128<<10)
	for {
		rawLine, truncated, readErr := readJSONLine(br)
		if !truncated {
			p.takeLine(rawLine)
		}
		if readErr != nil {
			break
		}
	}
}

func (p *claudeStreamProc) takeLine(rawLine []byte) {
	if len(bytes.TrimSpace(rawLine)) == 0 {
		return
	}
	// Track session_id at process level even when no sink is attached.
	if bytes.Contains(rawLine, []byte(`"session_id"`)) {
		var sidEv struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(rawLine, &sidEv) == nil && isSafeSessionID(sidEv.SessionID) {
			p.mu.Lock()
			p.sessionID = sidEv.SessionID
			p.mu.Unlock()
		}
	}
	p.mu.Lock()
	sink := p.sink
	p.mu.Unlock()
	if sink != nil {
		sink.handleLine(rawLine)
	} else {
		p.handleIdleLine(rawLine)
	}
	for _, news := range []string{`"rate_limit_event"`, `"type":"result"`, `"subtype":"init"`} {
		if bytes.Contains(rawLine, []byte(news)) {
			p.keepPin()
			break
		}
	}
}

// claudePin is what the next daemon needs to use the process again.
type claudePin struct {
	Agent       AgentKind           `json:"agent"`
	Machine     string              `json:"machine"`
	Thread      string              `json:"thread"`
	WorkDir     string              `json:"work_dir,omitempty"`
	HomeDir     string              `json:"home_dir,omitempty"`
	Model       string              `json:"model,omitempty"`
	Effort      EffortLevel         `json:"effort,omitempty"`
	AskSettings string              `json:"ask_settings,omitempty"`
	Session     string              `json:"session,omitempty"`
	RateLimit   claudeRateLimitInfo `json:"rate_limit"`
	Windows     map[string]int64    `json:"windows,omitempty"`
}

// keepPin runs where the lines are read, which alone touches p.state.
func (p *claudeStreamProc) keepPin() {
	p.mu.Lock()
	session := p.sessionID
	p.mu.Unlock()
	p.io.setPin(claudePin{Agent: AgentClaude, Machine: p.machine, Thread: p.threadID, WorkDir: p.workDir, HomeDir: p.homeDir,
		Model: p.model, Effort: p.effort, AskSettings: p.askSettings, Session: session, RateLimit: p.state.rateLimit, Windows: p.state.modelWindows})
}

func (m *claudeStreamManager) adoptHeld(io *agentIO, stderr *cliStderrBuffer) heldHost {
	var pin claudePin
	_ = json.Unmarshal(io.hold.pin, &pin)
	state := newClaudeProcState()
	state.rateLimit = pin.RateLimit
	if pin.Windows != nil {
		state.modelWindows = pin.Windows
	}
	p := &claudeStreamProc{
		key: threadKey(pin.Machine, pin.Thread), machine: pin.Machine, threadID: pin.Thread, runner: m.runner, state: state,
		workDir: pin.WorkDir, homeDir: pin.HomeDir, model: pin.Model, effort: pin.Effort, askSettings: pin.AskSettings, sessionID: pin.Session,
		io: io, pid: io.pid, stdin: &safeStdinWriter{w: io.in}, stdout: io.out, stderr: stderr,
		// accessMode stays empty, so the next turn tells the mode whatever it is:
		// the daemon before can have died between telling it and noting that.
		surfaceHintSent: true, lastUsed: time.Now(), deadCh: make(chan struct{}),
	}
	p.trackPID()
	m.mu.Lock()
	m.procs[p.key] = p
	m.scheduleIdleReapLocked()
	m.mu.Unlock()
	return p
}

// trackPID tells guestd which thread the process is, until it ends.
func (p *claudeStreamProc) trackPID() {
	if p.runner == nil || p.pid <= 1 {
		return
	}
	if b := p.runner.getRelayBridge(); b != nil {
		b.TrackThreadPID(p.threadID, p.pid)
		p.onExitPID = func(int) { b.UntrackThreadPID(p.threadID, p.pid) }
	}
}

func (p *claudeStreamProc) heldLine(line []byte) { p.takeLine(line) }
func (p *claudeStreamProc) heldLive()            { go p.readLoop() }
func (p *claudeStreamProc) heldDrop(*heldNote) {
	b, _ := json.Marshal(map[string]any{"type": "control_request", "request_id": "int-" + shortRandHex(4), "request": map[string]any{"subtype": "interrupt"}})
	_ = p.writeLineTimed(b, claudeStdinWriteTimeout)
}

// handleIdleLine takes a line that came between turns. The account can say
// how full it is then, and the next turn's refusal is read against that.
func (p *claudeStreamProc) handleIdleLine(rawLine []byte) {
	if !bytes.Contains(rawLine, []byte(`"rate_limit_event"`)) {
		return
	}
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(rawLine, &ev) != nil || ev.Type != "rate_limit_event" || p.runner == nil {
		return
	}
	info := p.state.noteRateLimit(rawLine)
	if p.past {
		return
	}
	p.runner.reportUsage(p.machine, p.threadID, AgentClaude, info.windows(), info.UsingOverage)
}

func (p *claudeStreamProc) closeGracefully() {
	if p == nil {
		return
	}
	p.mu.Lock()
	alreadyClosed := p.closed
	p.closed = true
	pid := p.pid
	p.mu.Unlock()
	if alreadyClosed {
		return
	}
	if p.stdin != nil {
		p.stdin.Close()
	}
	select {
	case <-p.deadCh:
		return
	case <-time.After(1500 * time.Millisecond):
	}
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-p.deadCh:
			return
		case <-time.After(900 * time.Millisecond):
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	select {
	case <-p.deadCh:
	case <-time.After(500 * time.Millisecond):
	}
}

func (p *claudeStreamProc) forceKill() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	pid := p.pid
	p.mu.Unlock()
	if p.stdin != nil {
		p.stdin.Close()
	}
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGINT)
		select {
		case <-p.deadCh:
			return
		case <-time.After(1800 * time.Millisecond):
		}
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-p.deadCh:
			return
		case <-time.After(900 * time.Millisecond):
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	select {
	case <-p.deadCh:
	case <-time.After(500 * time.Millisecond):
	}
}

// claudeStreamManager manages persistent per-thread Claude Code stream-json
// subprocesses with bounded idle memory, LRU eviction, live permission mode
// switching, non-destructive Steer, and protocol-first graceful Interrupt (I-2644).
type claudeStreamManager struct {
	runner      *ThreadRunner
	homeDir     string
	idleTimeout time.Duration
	maxWarmIdle int

	mu        sync.Mutex
	closed    bool
	procs     map[string]*claudeStreamProc
	sessLocks map[string]*sync.Mutex
	idleTimer *time.Timer
}

func newClaudeStreamManager(r *ThreadRunner, homeDir string) *claudeStreamManager {
	return &claudeStreamManager{
		runner:      r,
		homeDir:     homeDir,
		idleTimeout: claudeStreamIdleTimeout,
		procs:       make(map[string]*claudeStreamProc),
		sessLocks:   make(map[string]*sync.Mutex),
	}
}

func (m *claudeStreamManager) warmIdleLimit() int {
	if m != nil && m.maxWarmIdle > 0 {
		return m.maxWarmIdle
	}
	return defaultMaxWarmIdleSessions()
}

func (m *claudeStreamManager) sessionLock(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.sessLocks[key]
	if !ok {
		lk = &sync.Mutex{}
		m.sessLocks[key] = lk
	}
	return lk
}

func (p *claudeStreamProc) closePreservingServers() {
	if p == nil {
		return
	}
	if p.runner == nil || p.runner.servers == nil || p.pid <= 1 {
		p.closeGracefully()
		return
	}
	ctx := context.Background()
	p.runner.servers.EvacuateForAgent(ctx, p.pid, p.threadID)
	hasSrv := p.runner.servers.HasEvacuatedServerForThread(ctx, p.threadID) ||
		p.runner.servers.HasEvacuatedServerInPGID(p.pid)
	if !hasSrv {
		p.closeGracefully()
		return
	}
	p.mu.Lock()
	alreadyClosed := p.closed
	p.closed = true
	pid := p.pid
	p.mu.Unlock()
	if alreadyClosed {
		return
	}
	// On SIGTERM or clean stdin EOF, Claude Code tears down background servers
	// it started (I-2671). Because this process is idle with no turn in flight,
	// SIGKILL to the agent PIDs alone frees Claude without killing evacuated
	// dev servers in repose-services.slice (I-2755).
	p.runner.servers.KillAgentPreservingServers(pid, true)
	if p.stdin != nil {
		p.stdin.Close()
	}
	select {
	case <-p.deadCh:
	case <-time.After(1500 * time.Millisecond):
	}
}

func (m *claudeStreamManager) PIDs() []int {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]int, 0, len(m.procs))
	for _, p := range m.procs {
		if p != nil && p.isAlive() && p.pid > 1 {
			out = append(out, p.pid)
		}
	}
	return out
}

func (m *claudeStreamManager) ThreadForPID(pid int) string {
	if m == nil || pid <= 1 {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.procs {
		if p != nil && p.pid == pid {
			return p.threadID
		}
	}
	return ""
}

func (m *claudeStreamManager) ForgetThread(key string) {
	if m == nil || key == "" {
		return
	}
	m.mu.Lock()
	proc := m.procs[key]
	delete(m.procs, key)
	m.mu.Unlock()
	if proc != nil {
		proc.closeGracefully()
	}
}

func (m *claudeStreamManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	procs := make([]*claudeStreamProc, 0, len(m.procs))
	for k, p := range m.procs {
		procs = append(procs, p)
		delete(m.procs, k)
	}
	m.mu.Unlock()
	for _, p := range procs {
		p.closePreservingServers()
	}
}

func (m *claudeStreamManager) reapIdleUntethered(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	cands := make(map[string]*claudeStreamProc, len(m.procs))
	for k, p := range m.procs {
		if p == nil || !p.isAlive() {
			delete(m.procs, k)
			continue
		}
		p.mu.Lock()
		active := p.active
		p.mu.Unlock()
		if !active {
			cands[k] = p
		}
	}
	m.mu.Unlock()

	var toClose []*claudeStreamProc
	for k, p := range cands {
		if m.runner != nil && m.runner.servers != nil {
			m.runner.servers.EvacuateForAgent(ctx, p.pid, p.threadID)
			if m.runner.servers.IsAgentTethered(ctx, p.pid) {
				continue
			}
		}
		m.mu.Lock()
		if cur := m.procs[k]; cur == p {
			p.mu.Lock()
			active := p.active
			p.mu.Unlock()
			if !active {
				delete(m.procs, k)
				toClose = append(toClose, p)
			}
		}
		m.mu.Unlock()
	}
	for _, p := range toClose {
		p.closePreservingServers()
	}
}

func (m *claudeStreamManager) reapIfIdle() {
	if m == nil {
		return
	}
	var toClose []*claudeStreamProc
	m.mu.Lock()
	for k, p := range m.procs {
		if p == nil || !p.isAlive() {
			delete(m.procs, k)
			continue
		}
		p.mu.Lock()
		active := p.active
		p.mu.Unlock()
		if !active {
			delete(m.procs, k)
			toClose = append(toClose, p)
		}
	}
	m.mu.Unlock()
	for _, p := range toClose {
		go p.closePreservingServers()
	}
}

func (m *claudeStreamManager) scheduleIdleReapLocked() {
	if m.closed || m.idleTimeout <= 0 {
		return
	}
	if m.idleTimer != nil {
		m.idleTimer.Stop()
	}
	m.idleTimer = time.AfterFunc(m.idleTimeout, func() {
		m.reapExpiredIdle()
	})
}

func (m *claudeStreamManager) reapExpiredIdle() {
	if m == nil {
		return
	}
	now := time.Now()
	var expired []*claudeStreamProc
	expiredKeys := make(map[*claudeStreamProc]string)
	hasIdle := false

	m.mu.Lock()
	for k, p := range m.procs {
		if p == nil || !p.isAlive() {
			delete(m.procs, k)
			continue
		}
		p.mu.Lock()
		active := p.active
		last := p.lastUsed
		p.mu.Unlock()
		if active {
			continue
		}
		if now.Sub(last) >= m.idleTimeout {
			expired = append(expired, p)
			expiredKeys[p] = k
		} else {
			hasIdle = true
		}
	}
	m.mu.Unlock()

	ctx := context.Background()
	var toClose []*claudeStreamProc
	keptTethered := false
	for _, p := range expired {
		if m.runner != nil && m.runner.servers != nil {
			m.runner.servers.EvacuateForAgent(ctx, p.pid, p.threadID)
			if m.runner.servers.IsAgentTethered(ctx, p.pid) {
				keptTethered = true
				continue
			}
		}
		k := expiredKeys[p]
		m.mu.Lock()
		if cur := m.procs[k]; cur == p {
			p.mu.Lock()
			active := p.active
			p.mu.Unlock()
			if !active {
				delete(m.procs, k)
				toClose = append(toClose, p)
			}
		}
		m.mu.Unlock()
	}

	if (hasIdle || keptTethered) && !m.closed {
		m.mu.Lock()
		m.scheduleIdleReapLocked()
		m.mu.Unlock()
	}

	for _, p := range toClose {
		go p.closePreservingServers()
	}
}

func (m *claudeStreamManager) evictExcessIdle(keepKey string) []*claudeStreamProc {
	limit := m.warmIdleLimit()
	type idleEntry struct {
		key      string
		proc     *claudeStreamProc
		lastUsed time.Time
	}
	m.mu.Lock()
	var idles []idleEntry
	for k, p := range m.procs {
		if k == keepKey || p == nil || !p.isAlive() {
			if p == nil || !p.isAlive() {
				delete(m.procs, k)
			}
			continue
		}
		p.mu.Lock()
		active := p.active
		last := p.lastUsed
		p.mu.Unlock()
		if !active {
			idles = append(idles, idleEntry{key: k, proc: p, lastUsed: last})
		}
	}
	m.mu.Unlock()
	if len(idles) <= limit {
		return nil
	}
	// Check FD tethers OUTSIDE m.mu so slow /proc or ss scans never block
	// other Claude threads.
	ctx := context.Background()
	untethered := make([]idleEntry, 0, len(idles))
	for _, e := range idles {
		if m.runner != nil && m.runner.servers != nil {
			m.runner.servers.EvacuateForAgent(ctx, e.proc.pid, e.proc.threadID)
			if m.runner.servers.IsAgentTethered(ctx, e.proc.pid) {
				continue
			}
		}
		untethered = append(untethered, e)
	}
	if len(untethered) <= limit {
		return nil
	}
	// Sort oldest first and evict excess idle untethered Claude processes.
	for i := 0; i < len(untethered); i++ {
		for j := i + 1; j < len(untethered); j++ {
			if untethered[j].lastUsed.Before(untethered[i].lastUsed) {
				untethered[i], untethered[j] = untethered[j], untethered[i]
			}
		}
	}
	dropN := len(untethered) - limit
	evicted := make([]*claudeStreamProc, 0, dropN)
	m.mu.Lock()
	for i := 0; i < dropN; i++ {
		e := untethered[i]
		if cur := m.procs[e.key]; cur == e.proc {
			e.proc.mu.Lock()
			active := e.proc.active
			e.proc.mu.Unlock()
			if !active {
				delete(m.procs, e.key)
				evicted = append(evicted, e.proc)
			}
		}
	}
	m.mu.Unlock()
	return evicted
}

func (m *claudeStreamManager) canReuseProc(p *claudeStreamProc, spec cliRunSpec) bool {
	if p == nil || !p.isAlive() {
		return false
	}
	if spec.ForkSession {
		return false
	}
	if p.workDir != spec.WorkDir || p.homeDir != spec.HomeDir {
		return false
	}
	if strings.TrimSpace(p.model) != strings.TrimSpace(spec.Model) {
		return false
	}
	if normalizeEffort(p.effort) != normalizeEffort(spec.Effort) {
		return false
	}
	if p.askSettings != claudeAskSettings(spec.HomeDir, spec.WorkDir) {
		return false // the person changed what they allow
	}
	p.mu.Lock()
	procSID := p.sessionID
	p.mu.Unlock()
	// Fresh session requested (empty SessionID) while proc already has a session -> spawn fresh.
	if spec.SessionID == "" && procSID != "" {
		return false
	}
	if spec.SessionID != "" && procSID != "" && spec.SessionID != procSID {
		return false
	}
	return true
}

func (m *claudeStreamManager) startProc(key, machine, threadID string, spec cliRunSpec) (*claudeStreamProc, error) {
	inv := buildStructuredAgentCommand(spec)
	binPath, err := exec.LookPath(inv.Bin)
	if err != nil {
		return nil, fmt.Errorf("%s is not installed", inv.Bin)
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

	stderrBuf := &cliStderrBuffer{max: 8192}
	child, err := m.runner.startAgentIO(AgentClaude, cmd, stderrBuf)
	if err != nil {
		return nil, fmt.Errorf("failed to start claude: %w", err)
	}

	proc := &claudeStreamProc{
		key:             key,
		machine:         machine,
		threadID:        threadID,
		runner:          m.runner,
		state:           newClaudeProcState(),
		workDir:         spec.WorkDir,
		homeDir:         spec.HomeDir,
		model:           strings.TrimSpace(spec.Model),
		effort:          normalizeEffort(spec.Effort),
		io:              child,
		pid:             child.pid,
		stdin:           &safeStdinWriter{w: child.in},
		stdout:          child.out,
		stderr:          stderrBuf,
		sessionID:       spec.SessionID,
		accessMode:      spec.AccessMode,
		askSettings:     inv.Args[slices.Index(inv.Args, "--settings")+1],
		surfaceHintSent: true,
		active:          true,
		lastUsed:        time.Now(),
		deadCh:          make(chan struct{}),
	}
	proc.trackPID()
	proc.keepPin()
	// The caller starts readLoop once a sink is attached. A CLI that fails at
	// once says why before it reads anything, and that must reach the turn.
	return proc, nil
}

// claudeSessionJSONLPath returns Claude Code's on-disk transcript path for
// (homeDir, workDir, sessionID), or "" when paths are unavailable.
func claudeSessionJSONLPath(homeDir, workDir, sessionID string) string {
	if homeDir == "" || workDir == "" || !isSafeSessionID(sessionID) {
		return ""
	}
	enc := encodeClaudeProjectPath(workDir)
	if enc == "" {
		return ""
	}
	return filepath.Join(homeDir, ".claude", "projects", enc, sessionID+".jsonl")
}

func encodeClaudeProjectPath(workDir string) string {
	cleaned := filepath.Clean(workDir)
	if cleaned == "" || cleaned == "." {
		return ""
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r == '/' || r == '\\' || r == '.' || r == '_' || r == ' ' {
			b.WriteByte('-')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// claudeResumeFileMissing returns true ONLY when the Claude projects directory
// for workDir already exists on disk (confirming real Claude CLI layout) AND
// the target session's .jsonl file does not exist or is empty (e.g., Turn 1
// was interrupted before Claude flushed its first JSONL line).
func claudeResumeFileMissing(homeDir, workDir, sessionID string) bool {
	p := claudeSessionJSONLPath(homeDir, workDir, sessionID)
	if p == "" {
		return false
	}
	projDir := filepath.Dir(p)
	if st, err := os.Stat(projDir); err != nil || !st.IsDir() {
		return false
	}
	st, err := os.Stat(p)
	if err != nil {
		return os.IsNotExist(err)
	}
	return st.Size() == 0
}

// repairClaudeSessionJSONLTail inspects ONLY the final non-empty line of a
// Claude Code session JSONL file before cold `--resume`. If a prior OOM or hard
// kill left a truncated JSON line or a dangling assistant `tool_use` entry with
// no following `tool_result`, it truncates that single trailing incomplete entry
// so `--resume` preserves the entire prior conversation and prompt cache instead
// of falling back to a cold session (DECISIONS I-2644).
// Returns true if the file was repaired.
func repairClaudeSessionJSONLTail(homeDir, workDir, sessionID string) bool {
	p := claudeSessionJSONLPath(homeDir, workDir, sessionID)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() || st.Size() == 0 {
		return false
	}
	// Read up to the last 256 KiB to locate the final non-empty line without
	// loading multi-megabyte transcripts into memory.
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	const tailWindow = 256 << 10
	fileSize := st.Size()
	readStart := int64(0)
	if fileSize > tailWindow {
		readStart = fileSize - tailWindow
	}
	buf := make([]byte, fileSize-readStart)
	if _, err := f.ReadAt(buf, readStart); err != nil {
		return false
	}

	// Trim trailing whitespace/newlines to locate the last non-empty line.
	end := len(buf)
	for end > 0 && (buf[end-1] == '\n' || buf[end-1] == '\r' || buf[end-1] == ' ' || buf[end-1] == '\t') {
		end--
	}
	if end == 0 {
		return false
	}
	lineStart := bytes.LastIndexByte(buf[:end], '\n') + 1
	// If the single trailing line is larger than tailWindow, leave it untouched.
	if readStart > 0 && lineStart == 0 {
		return false
	}
	lastLine := bytes.TrimSpace(buf[lineStart:end])
	if len(lastLine) == 0 {
		return false
	}

	shouldTrim := false
	var entry struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(lastLine, &entry); err != nil {
		// Truncated / malformed trailing JSON line from crash or OOM.
		shouldTrim = true
	} else if entry.Type == "assistant" || entry.Message.Role == "assistant" {
		for _, blk := range entry.Message.Content {
			if blk.Type == "tool_use" {
				// Dangling tool_use at EOF has no subsequent tool_result;
				// Anthropic API rejects resuming such transcripts with HTTP 400.
				shouldTrim = true
				break
			}
		}
	}
	if !shouldTrim {
		return false
	}
	truncateAt := readStart + int64(lineStart)
	if err := f.Truncate(truncateAt); err != nil {
		return false
	}
	return true
}

// RunTurn executes one turn against a persistent per-thread Claude Code
// stream-json subprocess, transparently recovering if the session is stale.
func (m *claudeStreamManager) RunTurn(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) cliRunResult {
	key := threadKey(machine, threadID)
	lk := m.sessionLock(key)
	lk.Lock()
	defer lk.Unlock()

	if ctx.Err() != nil {
		return cliRunResult{Cancelled: true}
	}
	if spec.run.resumed() != nil {
		return m.runTurnOnce(ctx, machine, threadID, turnID, spec)
	}

	// Guard against Turn-1 phantom --resume IDs and crash-damaged JSONL tails:
	// when starting cold against an existing session ID, surgically repair any
	// truncated or dangling-tool_use final line so --resume keeps prompt cache,
	// or start fresh when Turn 1 never wrote a JSONL file.
	m.mu.Lock()
	existingProc := m.procs[key]
	m.mu.Unlock()
	if spec.SessionID != "" && !m.canReuseProc(existingProc, spec) {
		if claudeResumeFileMissing(spec.HomeDir, spec.WorkDir, spec.SessionID) {
			spec.SessionID = ""
			spec.ForkSession = false
			if prior := spec.resolvePriorContext(); prior != "" {
				spec.Prompt, spec.Skills = spec.applyPriorContext(spec.Prompt, prior)
			}
		} else {
			_ = repairClaudeSessionJSONLTail(spec.HomeDir, spec.WorkDir, spec.SessionID)
			// If trimming the single incomplete line emptied a Turn-1 file, start fresh.
			if claudeResumeFileMissing(spec.HomeDir, spec.WorkDir, spec.SessionID) {
				spec.SessionID = ""
				spec.ForkSession = false
				if prior := spec.resolvePriorContext(); prior != "" {
					spec.Prompt, spec.Skills = spec.applyPriorContext(spec.Prompt, prior)
				}
			}
		}
	}

	res := m.runTurnOnce(ctx, machine, threadID, turnID, spec)
	if spec.SessionID != "" && !res.Cancelled && res.ErrMsg != "" && !res.EmittedText && ctx.Err() == nil && isStaleSessionError(res.ErrMsg) {
		m.ForgetThread(key)
		retrySpec := spec
		retrySpec.SessionID = ""
		retrySpec.ForkSession = false
		if prior := spec.resolvePriorContext(); prior != "" {
			retrySpec.Prompt, retrySpec.Skills = spec.applyPriorContext(spec.Prompt, prior)
		}
		retryRes := m.runTurnOnce(ctx, machine, threadID, turnID, retrySpec)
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

// RunCompaction sends "/compact" to the thread's process, the warm one when
// there is one. A second process on the same session would leave the warm one
// with the long context. It never starts a fresh session: a compaction on a
// session that is gone has nothing to compact.
func (m *claudeStreamManager) RunCompaction(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) cliRunResult {
	key := threadKey(machine, threadID)
	lk := m.sessionLock(key)
	lk.Lock()
	defer lk.Unlock()
	if ctx.Err() != nil {
		return cliRunResult{Cancelled: true}
	}
	m.mu.Lock()
	cur := m.procs[key]
	m.mu.Unlock()
	if spec.run.resumed() == nil && spec.SessionID != "" && !m.canReuseProc(cur, spec) {
		_ = repairClaudeSessionJSONLTail(spec.HomeDir, spec.WorkDir, spec.SessionID)
	}
	return m.runTurnOnce(ctx, machine, threadID, turnID, spec)
}

func (m *claudeStreamManager) runTurnOnce(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) cliRunResult {
	key := threadKey(machine, threadID)

	var proc *claudeStreamProc
	var replaced *claudeStreamProc
	var evicted []*claudeStreamProc
	reused := false

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return cliRunResult{ErrMsg: "workspace is shutting down"}
	}
	resume := spec.run.resumed()
	if resume != nil {
		var ok bool
		proc, ok = resume.host.(*claudeStreamProc)
		if !ok || proc == nil {
			m.mu.Unlock()
			return cliRunResult{ErrMsg: errHeldLost}
		}
		reused = true
		proc.mu.Lock()
		proc.active = true
		proc.mu.Unlock()
	} else if cur := m.procs[key]; cur != nil {
		if m.canReuseProc(cur, spec) {
			proc = cur
			reused = true
			proc.mu.Lock()
			proc.active = true
			proc.lastUsed = time.Now()
			proc.mu.Unlock()
		} else {
			replaced = cur
			delete(m.procs, key)
		}
	}
	m.mu.Unlock()

	if replaced != nil {
		replaced.closeGracefully()
	}

	if !reused {
		var err error
		proc, err = m.startProc(key, machine, threadID, spec)
		if err != nil {
			return cliRunResult{ErrMsg: err.Error()}
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			go proc.readLoop() // reaps it
			proc.closeGracefully()
			return cliRunResult{ErrMsg: "workspace is shutting down"}
		}
		m.procs[key] = proc
		m.mu.Unlock()
		evicted = m.evictExcessIdle(key)
		for _, ev := range evicted {
			go ev.closePreservingServers()
		}
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	sink := newClaudeTurnSink(runCtx, m.runner, proc.stdin, machine, threadID, turnID, spec.WorkDir, spec.HomeDir, spec.notifySessionID)
	// The read loop owns proc.state. It reads it through the sink only once
	// the sink is attached below.
	sink.state = proc.state
	sink.compaction.manualRun = m.runner.isCompactionTurn(machine, threadID, turnID)
	spec.run.uses(proc.io)
	proc.mu.Lock()
	if resume == nil { // else it is attached where the turn begins in the journal
		proc.sink = sink
	}
	curAccess := proc.accessMode
	proc.mu.Unlock()
	if !reused {
		go proc.readLoop()
	}

	defer func() {
		cancelRun()
		sink.approvalWG.Wait()
		sink.compaction.settle()
		proc.mu.Lock()
		if proc.sink == sink {
			proc.sink = nil
		}
		proc.active = false
		proc.lastUsed = time.Now()
		alive := !proc.closed
		proc.mu.Unlock()

		m.mu.Lock()
		if !alive && m.procs[key] == proc {
			delete(m.procs, key)
		} else if alive && !m.closed {
			m.scheduleIdleReapLocked()
		}
		m.mu.Unlock()
	}()

	// Live permission-mode sync when reusing a warm Claude process across
	// Plan <-> Ask first <-> YOLO mode switches (zero restart).
	if reused && resume == nil && curAccess != spec.AccessMode {
		req := buildClaudeSetPermissionModeRequest("mode-"+shortRandHex(4), spec.AccessMode)
		if err := proc.writeLineTimed(req, claudeStdinWriteTimeout); err == nil {
			proc.mu.Lock()
			proc.accessMode = spec.AccessMode
			proc.mu.Unlock()
		}
	}

	// Register live permission mode hook and non-destructive live Steer injector.
	setMode := func(next AccessMode) {
		if !proc.isAlive() {
			return
		}
		req := buildClaudeSetPermissionModeRequest("mode-"+shortRandHex(4), next)
		if err := proc.writeLineTimed(req, claudeStdinWriteTimeout); err == nil {
			proc.mu.Lock()
			proc.accessMode = next
			proc.mu.Unlock()
		}
	}
	m.runner.setActiveModeHook(machine, threadID, turnID, setMode)
	defer m.runner.setActiveModeHook(machine, threadID, sink.currentTurnID(), nil)

	m.runner.setActiveLiveInjector(machine, threadID, turnID, func(in liveMessageInput) error {
		if !proc.isAlive() {
			return errors.New("claude process exited")
		}
		select {
		case <-sink.doneCh:
			return errors.New("claude turn already completed")
		case <-runCtx.Done():
			return errors.New("claude run cancelled")
		default:
		}
		imageAtts, fileAtts := splitAttachments(in.Attachments)
		effective := formatPromptWithAttachments(in.Text, in.Mentions, fileAtts, false)
		msgID := uuid.NewString()
		payload := buildClaudeStreamInputMessage(effective, imageAtts, msgID)
		prevID, ok := sink.steer(in.TurnID, msgID)
		if !ok {
			return errors.New("claude turn already completed")
		}
		if err := proc.writeNotedTimed(spec.run.steerNote(in.TurnID, msgID, 0), payload, claudeStdinWriteTimeout); err != nil {
			sink.unsteer(prevID, msgID)
			return err
		}
		return nil
	})
	defer func() {
		m.runner.setActiveLiveInjector(machine, threadID, sink.currentTurnID(), nil)
		m.runner.setActiveBackgroundWork(machine, threadID, sink.currentTurnID(), false, 0)
	}()

	imageAtts, fileAtts := splitAttachments(spec.Attachments)
	effectivePrompt := formatPromptWithAttachments(spec.Prompt, spec.Mentions, fileAtts, false)
	payload := buildClaudeStreamInputMessage(effectivePrompt, imageAtts)
	if resume != nil {
		resume.await(heldHooks{
			start: func() { proc.mu.Lock(); proc.sink = sink; proc.mu.Unlock() },
			steer: func(n *heldNote) { sink.replaySteer(n.Turn, n.Session) },
			mode:  setMode,
		})
	} else if err := proc.writeNotedTimed(spec.run.note(spec.SessionID, 0), payload, claudeStdinWriteTimeout); err != nil {
		// Warm process died right before write: evict and retry once cold if reused.
		m.dropProc(key, proc)
		if reused && ctx.Err() == nil {
			return m.runTurnOnce(ctx, machine, threadID, turnID, spec)
		}
		// Fresh process exited before reading stdin (e.g., immediate auth failure
		// or startup error printed to stdout/stderr). Drain readLoop briefly so we
		// surface Claude's real error and AuthFailed signal instead of EPIPE.
		select {
		case <-sink.doneCh:
		case <-time.After(1500 * time.Millisecond):
		}
		res, _, _, _, _ := sink.snapshotResult()
		if res.AuthFailed || res.ErrMsg != "" || res.EmittedText {
			return res
		}
		return cliRunResult{ErrMsg: fmt.Sprintf("failed to write prompt to claude: %v", err)}
	}

	spec.run.sent()

	// Wait for clean turn completion (`result`), process exit, or cancellation.
	select {
	case <-sink.doneCh:
	case <-ctx.Done():
		if sink.endedAlready() {
			// The turn was over and only its size was still asked for:
			// there is nothing to interrupt, and the process is healthy.
			res, _, _, _, _ := sink.snapshotResult()
			res.Cancelled = true
			return res
		}
		// Protocol-first graceful interrupt: send `control_request: interrupt`
		// and wait up to claudeInterruptGrace for Claude to unwind tools and
		// emit a clean `result` frame while keeping the session alive!
		//
		// The steers it has not read go first: after an interrupt Claude starts
		// on them by itself, and nobody would see or stop that work.
		for _, id := range sink.unreadIDs() {
			drop, _ := json.Marshal(map[string]any{
				"type":       "control_request",
				"request_id": id,
				"request":    map[string]any{"subtype": "cancel_async_message", "message_uuid": id},
			})
			_ = proc.writeLineTimed(drop, claudeStdinWriteTimeout)
		}
		intReqID := "int-" + shortRandHex(4)
		sink.setPendingInterruptID(intReqID)
		intReq, _ := json.Marshal(map[string]any{
			"type":       "control_request",
			"request_id": intReqID,
			"request":    map[string]any{"subtype": "interrupt"},
		})
		writeErr := proc.writeLineTimed(intReq, claudeStdinWriteTimeout)
		acked := false
		if writeErr == nil && proc.isAlive() {
			graceTimer := time.NewTimer(claudeInterruptGrace)
			select {
			case <-sink.doneCh:
				acked = true
			case <-proc.deadCh:
			case <-graceTimer.C:
			}
			graceTimer.Stop()
		}
		if !acked || sink.hasUnread() {
			// Process did not acknowledge interrupt cleanly in time, or goes on
			// to a steer it had not read: evict and escalate SIGINT -> SIGTERM ->
			// SIGKILL cleanly.
			m.dropProc(key, proc)
			proc.forceKill()
		}
		res, _, _, _, _ := sink.snapshotResult()
		proc.mu.Lock()
		if res.SessionID == "" && proc.sessionID != "" {
			res.SessionID = proc.sessionID
		}
		proc.mu.Unlock()
		if res.SessionID != "" {
			spec.notifySessionID(res.SessionID)
		}
		res.Cancelled = true
		return res
	}

	res, finalTurnID, stepsSnapshot, stepTurnSnapshot, interrupted := sink.snapshotResult()
	proc.mu.Lock()
	if res.SessionID == "" && proc.sessionID != "" {
		res.SessionID = proc.sessionID
	}
	proc.mu.Unlock()
	if res.SessionID != "" {
		spec.notifySessionID(res.SessionID)
	}
	res.SurfaceHintSent = true
	if sink.hasUnread() {
		m.dropProc(key, proc)
		proc.forceKill()
	}
	if res.AuthFailed {
		// Evict warm process that observed an auth failure so after the user logs
		// in and reruns, a fresh Claude process picks up the new credentials.
		m.dropProc(key, proc)
		go proc.closeGracefully()
	}
	if interrupted || ctx.Err() != nil {
		res.Cancelled = true
		return res
	}
	finalizeRunningStepsByTurn(m.runner, machine, threadID, finalTurnID, stepsSnapshot, stepTurnSnapshot, res.ErrMsg != "")
	return res
}

func (m *claudeStreamManager) dropProc(key string, proc *claudeStreamProc) {
	m.mu.Lock()
	if m.procs[key] == proc {
		delete(m.procs, key)
	}
	m.mu.Unlock()
}
