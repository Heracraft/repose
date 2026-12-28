package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// Broadcast & group messaging limits (DECISIONS I-2341, I-2758).
var (
	// MaxBroadcastRecipients caps how many peers one broadcast or group send
	// may fan out to, preventing unbounded amplification.
	MaxBroadcastRecipients = 8
	// BroadcastPerHour bounds total broadcasts and group sends across the
	// machine in a rolling hour so broadcast -> 1-to-1 -> broadcast cycles
	// cannot spin unchecked (I-2758).
	BroadcastPerHour = 12
)

// RecipientResult reports the delivery outcome for one recipient of a
// broadcast or group send (DECISIONS I-2341).
type RecipientResult struct {
	To            string `json:"to"`
	ToName        string `json:"to_name,omitempty"`
	State         string `json:"state"` // delivered | waiting | skipped
	QueuePosition int    `json:"queue_position,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// UnmarshalJSON accepts `to` as either a single string (peer target or "@all")
// or a string array (group targets), alongside optional `targets`, keeping
// backward compatibility with single-string callers (DECISIONS I-2341).
func (req *SendRequest) UnmarshalJSON(data []byte) error {
	var raw struct {
		To      json.RawMessage `json:"to"`
		Targets []string        `json:"targets,omitempty"`
		Text    string          `json:"text"`
		MsgID   string          `json:"msg_id,omitempty"`
		ReplyTo string          `json:"reply_to,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	req.Text = raw.Text
	req.MsgID = raw.MsgID
	req.ReplyTo = raw.ReplyTo
	req.Targets = raw.Targets
	trimmedTo := bytes.TrimSpace(raw.To)
	if len(trimmedTo) == 0 || bytes.Equal(trimmedTo, []byte("null")) {
		req.To = ""
		return nil
	}
	switch trimmedTo[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmedTo, &s); err != nil {
			return err
		}
		req.To = s
	case '[':
		var list []string
		if err := json.Unmarshal(trimmedTo, &list); err != nil {
			return err
		}
		req.Targets = append(req.Targets, list...)
		req.To = ""
	default:
		return fmt.Errorf("to must be a string or string array")
	}
	return nil
}

func isAllTarget(to string) bool {
	t := strings.ToLower(strings.TrimSpace(to))
	return t == "@all" || t == "all"
}

func hasAllTarget(req SendRequest) bool {
	if isAllTarget(req.To) {
		return true
	}
	for _, t := range req.Targets {
		if isAllTarget(t) {
			return true
		}
	}
	return false
}

func isBroadcastRequest(req SendRequest) bool {
	if hasAllTarget(req) {
		return true
	}
	return len(req.Targets) > 1
}

func formatBroadcastDeliveredText(text, replyTo, msgID, fromID, fromName string, targetCanSend bool) string {
	body := text
	if replyTo != "" {
		body = "[reply_to " + replyTo + "] " + body
	}
	if !targetCanSend {
		return "[broadcast] " + body + "\n\n(" + fromName + " hears when this turn ends)"
	}
	return "[broadcast] " + body + "\n\n(broadcast from " + fromName + "; reply 1-to-1 with agent_send to " + fromID + " reply_to=" + msgID + ")"
}

// sendBroadcast handles `@all` and multi-recipient group sends with storm and
// loop guards, per-recipient delivery accounting, and a single grouped feed event.
func (r *Relay) sendBroadcast(ctx context.Context, from sample.RelayAgent, req SendRequest, all []sample.RelayAgent) (SendResult, error) {
	fk := key(from)
	if req.MsgID == "" {
		req.MsgID = newID()
	}
	toAll := hasAllTarget(req)
	targetLabel := "@all"
	if !toAll {
		targetLabel = "group"
	}
	idKey := fk + "\x00" + req.MsgID
	sender := label(from)
	now := r.now()

	r.mu.Lock()
	if rec, seen := r.ids[idKey]; seen {
		r.mu.Unlock()
		if rec.To != "" && rec.To != targetLabel {
			return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true}, refuse(
				CodeUsedID, "msg_id %s was already used for %s", req.MsgID, rec.To,
			)
		}
		if rec.Code != "" {
			return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true, Recipients: append([]RecipientResult(nil), rec.Recipients...)}, &Refusal{Code: rec.Code, Message: rec.Message}
		}
		return SendResult{MsgID: req.MsgID, To: rec.To, ToName: targetLabel, State: rec.State, Broadcast: true, Recipients: append([]RecipientResult(nil), rec.Recipients...)}, nil
	}
	// Storm & loop guard: a turn triggered by a broadcast cannot re-broadcast,
	// and machine-wide broadcasts are bounded by BroadcastPerHour (I-2758).
	if r.fromBroadcast[fk] {
		r.mu.Unlock()
		return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true}, refuseHint(
			CodeBroadcastLoop,
			"reply 1-to-1 to the original sender instead of broadcasting again",
			"broadcasts cannot be chained from a broadcast turn",
		)
	}
	r.broadcasts = prune(r.broadcasts, now, time.Hour)
	if len(r.broadcasts) >= BroadcastPerHour {
		wait := retryAfterSeconds(r.broadcasts, now, time.Hour)
		r.mu.Unlock()
		return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true}, refuseRetry(
			CodeRate, wait,
			fmt.Sprintf("wait %ds or message peers 1-to-1", wait),
			"agents on this machine sent %d broadcasts this hour", BroadcastPerHour,
		)
	}
	r.names[fk] = peerName{label: sender, id: from.ID, window: name(from), seen: now}
	r.mu.Unlock()

	var (
		recipients []sample.RelayAgent
		skipped    []RecipientResult
		feedRecips []RelayFeedRecipient
	)
	seenKey := map[string]bool{fk: true}

	if toAll {
		for _, a := range all {
			ak := key(a)
			if seenKey[ak] || a.ID == from.ID {
				continue
			}
			// Do not spam private delegated subagents belonging to other threads (I-2645).
			if a.IsSubagent && (from.ThreadID == "" || a.ParentThreadID != from.ThreadID) {
				continue
			}
			if a.Reach == sample.ReachNone {
				skipped = append(skipped, RecipientResult{
					To: a.ID, ToName: name(a), State: "skipped", Reason: CodeNoReach,
				})
				feedRecips = append(feedRecips, RelayFeedRecipient{
					ID: a.ID, Name: name(a), Agent: a.Agent, ThreadID: a.ThreadID,
					Status: "skipped", Reason: CodeNoReach,
				})
				continue
			}
			// Skip dormant idle Workspace threads older than BroadcastIdleWindow so
			// @all never wakes unrelated historical chats (I-2632).
			if a.Terminal == TerminalWorkspace && a.State != sample.StateWorking && a.State != sample.StateNeedsInput {
				if ts, ok := parsePeerTime(a.UpdatedAt); ok && now.Sub(ts) > BroadcastIdleWindow {
					skipped = append(skipped, RecipientResult{
						To: a.ID, ToName: name(a), State: "skipped", Reason: "idle_stale",
					})
					feedRecips = append(feedRecips, RelayFeedRecipient{
						ID: a.ID, Name: name(a), Agent: a.Agent, ThreadID: a.ThreadID,
						Status: "skipped", Reason: "idle_stale",
					})
					continue
				}
			}
			if len(recipients) >= MaxBroadcastRecipients {
				skipped = append(skipped, RecipientResult{
					To: a.ID, ToName: name(a), State: "skipped", Reason: "fanout_cap",
				})
				feedRecips = append(feedRecips, RelayFeedRecipient{
					ID: a.ID, Name: name(a), Agent: a.Agent, ThreadID: a.ThreadID,
					Status: "skipped", Reason: "fanout_cap",
				})
				continue
			}
			seenKey[ak] = true
			recipients = append(recipients, a)
		}
		if len(recipients) == 0 {
			err := refuseHint(CodeNotFound, "start another reachable agent or Workspace thread on this machine",
				"no other reachable agents on this machine to broadcast to")
			return SendResult{MsgID: req.MsgID, To: "@all", ToName: "@all", Broadcast: true, Recipients: skipped}, err
		}
	} else {
		rawTargets := req.Targets
		if req.To != "" {
			rawTargets = append([]string{req.To}, rawTargets...)
		}
		for _, rawT := range rawTargets {
			rawT = strings.TrimSpace(rawT)
			if rawT == "" {
				continue
			}
			to, err := target(rawT, all)
			if err != nil {
				skipped = append(skipped, RecipientResult{
					To: rawT, ToName: rawT, State: "skipped", Reason: AsRefusal(err).Code,
				})
				continue
			}
			tk := key(to)
			if to.ID == from.ID || tk == fk {
				continue // never echo back to sender
			}
			if seenKey[tk] {
				continue
			}
			if len(recipients) >= MaxBroadcastRecipients {
				return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true}, refuseHint(
					CodeInvalidArg,
					fmt.Sprintf("send to at most %d recipients at once", MaxBroadcastRecipients),
					"group send exceeds maximum of %d recipients", MaxBroadcastRecipients,
				)
			}
			seenKey[tk] = true
			recipients = append(recipients, to)
		}
		if len(recipients) == 0 {
			if len(skipped) == 0 {
				return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true}, refuse(CodeSelf, "cannot broadcast only to yourself")
			}
			return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true, Recipients: skipped}, refuseHint(
				CodeNotFound, "available agents: "+peersSummary(all),
				"none of the named targets matched a reachable peer",
			)
		}
	}

	recipientNames := make([]string, 0, len(recipients))
	for _, a := range recipients {
		recipientNames = append(recipientNames, name(a))
	}

	// Atomically claim one broadcast slot after validating recipients.
	r.mu.Lock()
	r.broadcasts = prune(r.broadcasts, now, time.Hour)
	if len(r.broadcasts) >= BroadcastPerHour {
		wait := retryAfterSeconds(r.broadcasts, now, time.Hour)
		r.mu.Unlock()
		return SendResult{MsgID: req.MsgID, To: targetLabel, Broadcast: true}, refuseRetry(
			CodeRate, wait,
			fmt.Sprintf("wait %ds or message peers 1-to-1", wait),
			"agents on this machine sent %d broadcasts this hour", BroadcastPerHour,
		)
	}
	r.broadcasts = append(r.broadcasts, now)
	r.mu.Unlock()

	results := make([]RecipientResult, 0, len(recipients)+len(skipped))
	deliveredCount := 0
	queuedCount := 0
	var firstErr error

	for _, to := range recipients {
		perMsgID := req.MsgID
		rr, deliverErr := r.deliverBroadcastRecipient(ctx, from, to, req, perMsgID, toAll, recipientNames, all)
		results = append(results, rr)
		feedStatus := rr.State
		if feedStatus == sample.SayWaiting {
			feedStatus = "queued"
		}
		feedRecips = append(feedRecips, RelayFeedRecipient{
			ID: to.ID, Name: name(to), Agent: to.Agent, ThreadID: to.ThreadID,
			Status: feedStatus, QueuePosition: rr.QueuePosition, Reason: rr.Reason,
		})
		if deliverErr != nil {
			if firstErr == nil {
				firstErr = deliverErr
			}
			continue
		}
		switch rr.State {
		case sample.SayDelivered:
			deliveredCount++
		case sample.SayWaiting:
			queuedCount++
		}
	}
	results = append(results, skipped...)

	if deliveredCount == 0 && queuedCount == 0 {
		if firstErr == nil {
			firstErr = refuse(CodeNoReach, "no broadcast recipient accepted the message")
		}
		if code := AsRefusal(firstErr).Code; code == CodeNotFound || code == CodeInvalidArg || code == CodeNoReach {
			r.mu.Lock()
			r.rememberLocked(idKey, req.MsgID, targetLabel, "", firstErr)
			r.mu.Unlock()
		}
		return SendResult{
			MsgID:      req.MsgID,
			To:         targetLabel,
			ToName:     targetLabel,
			Broadcast:  true,
			Recipients: results,
		}, firstErr
	}

	overallState := sample.SayDelivered
	if deliveredCount == 0 && queuedCount > 0 {
		overallState = sample.SayWaiting
	}
	toDisplay := fmt.Sprintf("All peers (%d)", len(recipients))
	if !toAll {
		toDisplay = strings.Join(recipientNames, ", ")
	}
	res := SendResult{
		MsgID:      req.MsgID,
		To:         targetLabel,
		ToName:     toDisplay,
		State:      overallState,
		Broadcast:  true,
		Recipients: results,
	}
	if queuedCount > 0 {
		res.Hint = fmt.Sprintf("delivered to %d, queued for %d", deliveredCount, queuedCount)
	}

	r.mu.Lock()
	r.rememberLocked(idKey, req.MsgID, targetLabel, overallState, nil)
	if rec, ok := r.ids[idKey]; ok {
		rec.Recipients = append([]RecipientResult(nil), results...)
		r.ids[idKey] = rec
	}
	r.mu.Unlock()

	feedStatus := "delivered"
	if overallState == sample.SayWaiting {
		feedStatus = "queued"
	}
	r.emitFeedEvent(RelayFeedEvent{
		Type:         "relay.message",
		ID:           req.MsgID,
		BroadcastID:  req.MsgID,
		IsBroadcast:  true,
		ToAll:        toAll,
		From:         from.ID,
		FromName:     name(from),
		FromAgent:    from.Agent,
		FromThreadID: from.ThreadID,
		FromBranch:   from.Branch,
		To:           targetLabel,
		ToName:       toDisplay,
		Recipients:   feedRecips,
		Body:         req.Text,
		ReplyTo:      req.ReplyTo,
		Status:       feedStatus,
		Timestamp:    now.UTC().Format(time.RFC3339),
	})
	return res, nil
}

func (r *Relay) deliverBroadcastRecipient(
	ctx context.Context,
	from, to sample.RelayAgent,
	req SendRequest,
	broadcastID string,
	toAll bool,
	recipientNames []string,
	all []sample.RelayAgent,
) (RecipientResult, error) {
	fk, tk := key(from), key(to)
	sender := label(from)
	now := r.now()
	rr := RecipientResult{To: to.ID, ToName: name(to)}

	r.mu.Lock()
	r.names[tk] = peerName{label: label(to), id: to.ID, window: name(to), seen: now}
	r.sends[fk] = prune(r.sends[fk], now, time.Minute)
	pk := pairKey(fk, tk)
	r.pairs[pk] = prune(r.pairs[pk], now, time.Hour)
	r.pairBurst[pk] = prune(r.pairBurst[pk], now, PairBurstWindow)
	r.machineSends = prune(r.machineSends, now, time.Hour)
	switch {
	case len(r.pairBurst[pk]) >= PairBurst:
		wait := retryAfterSeconds(r.pairBurst[pk], now, PairBurstWindow)
		r.mu.Unlock()
		rr.State, rr.Reason = "skipped", CodePairLoop
		return rr, refuseRetry(CodePairLoop, wait,
			fmt.Sprintf("wait %ds or let the user send a prompt to either agent to continue", wait),
			"%s and %s exchanged %d messages in %s", name(from), name(to), PairBurst, formatWindow(PairBurstWindow))
	case len(r.pairs[pk]) >= PairPerHour:
		wait := retryAfterSeconds(r.pairs[pk], now, time.Hour)
		r.mu.Unlock()
		rr.State, rr.Reason = "skipped", CodePair
		return rr, refuseRetry(CodePair, wait,
			fmt.Sprintf("wait %ds before messaging %s again", wait, name(to)),
			"%s and %s reached the hourly message limit", name(from), name(to))
	case len(r.sends[fk]) >= SenderPerMinute:
		wait := retryAfterSeconds(r.sends[fk], now, time.Minute)
		r.mu.Unlock()
		rr.State, rr.Reason = "skipped", CodeRate
		return rr, refuseRetry(CodeRate, wait,
			fmt.Sprintf("wait %ds before sending more messages", wait),
			"this agent sent %d messages in the last minute; wait a minute", SenderPerMinute)
	case len(r.machineSends) >= MachinePerHour:
		wait := retryAfterSeconds(r.machineSends, now, time.Hour)
		r.mu.Unlock()
		rr.State, rr.Reason = "skipped", CodeRate
		return rr, refuseRetry(CodeRate, wait,
			fmt.Sprintf("wait %ds for the hourly machine relay budget to reopen", wait),
			"agents on this machine sent %d relay messages this hour", MachinePerHour)
	}

	ev := &Event{
		Kind:          KindMessage,
		From:          from.ID,
		FromName:      sender,
		MsgID:         broadcastID,
		ReplyTo:       req.ReplyTo,
		BroadcastID:   broadcastID,
		IsBroadcast:   true,
		Text:          req.Text,
		at:            now,
		fromBroadcast: true,
	}

	// 1. Target is currently inside agent_wait.
	if w := r.waiters[tk]; w != nil && (w.from == "" || w.from == from.ID) {
		r.recordDeliveryLocked(fk, pk, now)
		r.postLocked(tk, ev)
		r.mu.Unlock()
		r.emit(to, sender)
		rr.State = sample.SayDelivered
		return rr, nil
	}

	if to.Reach == sample.ReachNone {
		r.mu.Unlock()
		rr.State, rr.Reason = "skipped", CodeNoReach
		return rr, refuse(CodeNoReach, "%s is not reachable", name(to))
	}

	// 2. Workspace peer delivery or FIFO queueing.
	if to.Reach == sample.ReachWorkspace {
		r.expireOutboxLocked(tk, now)
		if to.State == sample.StateWorking || len(r.outbox[tk]) > 0 {
			if len(r.outbox[tk]) >= TargetQueueCap {
				r.mu.Unlock()
				rr.State, rr.Reason = "skipped", CodeQueueFull
				return rr, refuse(CodeQueueFull, "%s queue is full", name(to))
			}
			r.recordDeliveryLocked(fk, pk, now)
			r.outbox[tk] = append(r.outbox[tk], &queuedSend{
				from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
				fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
				toID: to.ID, toName: name(to), msgID: broadcastID, replyTo: req.ReplyTo,
				broadcastID: broadcastID, isBroadcast: true, toAll: toAll, recipients: recipientNames,
				text: req.Text, at: now,
			})
			pos := len(r.outbox[tk])
			r.mu.Unlock()
			rr.State = sample.SayWaiting
			rr.QueuePosition = pos
			return rr, nil
		}
		r.recordDeliveryLocked(fk, pk, now)
		r.mu.Unlock()

		sayID := "relay-ws-" + newID()
		wsRes, err := r.deliverWorkspace(ctx, WorkspaceDeliverRequest{
			SayID:         sayID,
			ThreadID:      to.ThreadID,
			MsgID:         broadcastID,
			ReplyTo:       req.ReplyTo,
			BroadcastID:   broadcastID,
			IsBroadcast:   true,
			ToAll:         toAll,
			Recipients:    recipientNames,
			FromID:        from.ID,
			FromName:      name(from),
			FromLabel:     sender,
			FromAgent:     from.Agent,
			FromThreadID:  from.ThreadID,
			FromBranch:    from.Branch,
			FromCanSend:   canSend(from, all),
			TargetCanSend: true,
			Text:          req.Text,
			Timestamp:     now.UTC().Format(time.RFC3339),
		})
		if err != nil {
			rr.State, rr.Reason = "skipped", AsRefusal(err).Code
			return rr, err
		}
		if wsRes.State == sample.SayWaiting {
			r.mu.Lock()
			if len(r.outbox[tk]) < TargetQueueCap {
				r.outbox[tk] = append(r.outbox[tk], &queuedSend{
					from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
					fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
					toID: to.ID, toName: name(to), msgID: broadcastID, replyTo: req.ReplyTo,
					broadcastID: broadcastID, isBroadcast: true, toAll: toAll, recipients: recipientNames,
					text: req.Text, at: now,
				})
				pos := len(r.outbox[tk])
				r.mu.Unlock()
				rr.State = sample.SayWaiting
				rr.QueuePosition = pos
				return rr, nil
			}
			r.mu.Unlock()
			rr.State, rr.Reason = "skipped", CodeQueueFull
			return rr, refuse(CodeQueueFull, "%s queue is full", name(to))
		}
		r.mu.Lock()
		r.fromBroadcast[tk] = true
		r.subs[tk] = append(r.subs[tk], sub{key: fk, msgID: broadcastID})
		if p, ok := r.wsPeers[to.ThreadID]; ok {
			p.State = sample.StateWorking
			r.wsPeers[to.ThreadID] = p
		}
		r.mu.Unlock()
		r.emit(to, sender)
		rr.State = sample.SayDelivered
		return rr, nil
	}

	// 3. Tmux / Inbox peer delivery or FIFO queueing.
	hasPending := false
	if to.Window != "" {
		_, hasPending = r.cfg.Source.PendingSayFrom(to.Window)
	}
	r.expireOutboxLocked(tk, now)
	if to.Reach == sample.ReachTyped && (hasPending || len(r.outbox[tk]) > 0 || to.InMode) {
		if len(r.outbox[tk]) >= TargetQueueCap {
			r.mu.Unlock()
			rr.State, rr.Reason = "skipped", CodeQueueFull
			return rr, refuse(CodeQueueFull, "%s queue is full", name(to))
		}
		r.recordDeliveryLocked(fk, pk, now)
		r.outbox[tk] = append(r.outbox[tk], &queuedSend{
			from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
			fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
			toID: to.ID, toName: name(to), msgID: broadcastID, replyTo: req.ReplyTo,
			broadcastID: broadcastID, isBroadcast: true, toAll: toAll, recipients: recipientNames,
			text: req.Text, at: now,
		})
		pos := len(r.outbox[tk])
		if hasPending {
			pos++
		}
		r.mu.Unlock()
		rr.State = sample.SayWaiting
		rr.QueuePosition = pos
		return rr, nil
	}

	r.recordDeliveryLocked(fk, pk, now)
	sayID := "relay-" + newID()
	r.pends[sayID] = pend{
		from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
		fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
		toID: to.ID, msgID: broadcastID, replyTo: req.ReplyTo,
		broadcastID: broadcastID, isBroadcast: true,
		text: req.Text, targetName: name(to), at: now,
	}
	r.mu.Unlock()

	text := formatBroadcastDeliveredText(req.Text, req.ReplyTo, broadcastID, from.ID, name(from), canSend(to, all))
	window := to.Window
	if window == "" {
		window = to.ID
	}
	out, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: sayID, Window: window, Text: text, Sender: sender})
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if p, ok := r.pends[sayID]; ok {
			r.disarmLocked(sayID, p)
		}
		delete(r.pends, sayID)
		rr.State, rr.Reason = "skipped", sysdep.CodeOf(err)
		return rr, err
	}
	if out.State == sample.SayDelivered {
		delete(r.pends, sayID)
		rr.State = sample.SayDelivered
	} else {
		rr.State = sample.SayWaiting
		rr.QueuePosition = 1
	}
	return rr, nil
}
