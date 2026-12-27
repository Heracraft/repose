package workspace

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"
)

// Usage limits of the account behind an agent
// (docs/interfaces/workspace-usage-limits.md). The agent's own events carry
// everything here; its sentences are never parsed, because the wording and
// the time zone in them vary.

// turnErrorCodeUsageLimit marks a turn the agent's plan refused. A server
// that is only busy never gets it.
const turnErrorCodeUsageLimit = "usage_limit"

// UsageLimit says which limit ended a turn and when it lifts.
type UsageLimit struct {
	Agent    AgentKind `json:"agent"`
	Window   string    `json:"window"`              // five_hour | weekly | model | credits | other
	Model    string    `json:"model,omitempty"`     // which model a "model" limit covers, as the agent names it
	ResetsAt string    `json:"resets_at,omitempty"` // RFC 3339, UTC; absent when the agent did not say
}

// UsageWindow is how much of one limit the account has used.
type UsageWindow struct {
	Window      string  `json:"window"`
	Model       string  `json:"model,omitempty"` // which model a "model" window covers
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    string  `json:"resets_at,omitempty"`
}

func unixToRFC3339(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}

// usageWindowName reads Claude Code's name for a limit. A model's limit comes
// with the model's name.
func usageWindowName(agentName string) (window, model string) {
	switch agentName {
	case "five_hour":
		return "five_hour", ""
	case "seven_day":
		return "weekly", ""
	case "seven_day_opus":
		return "model", "Opus"
	case "seven_day_sonnet":
		return "model", "Sonnet"
	case "seven_day_overage_included": // Claude Code's own label for it
		return "model", "Fable"
	case "overage":
		return "credits", ""
	}
	return "other", ""
}

// claudeRateLimitInfo is what Claude Code puts on rate_limit_event.
type claudeRateLimitInfo struct {
	Status         string  `json:"status"`
	ResetsAt       int64   `json:"resetsAt"`
	RateLimitType  string  `json:"rateLimitType"`
	Utilization    float64 `json:"utilization"`
	UsingOverage   bool    `json:"isUsingOverage"`
	UnifiedWindows map[string]struct {
		Utilization float64 `json:"utilization"`
		ResetsAt    int64   `json:"resetsAt"`
	} `json:"unifiedWindows"`
}

func parseClaudeRateLimit(line []byte) claudeRateLimitInfo {
	var ev struct {
		Info claudeRateLimitInfo `json:"rate_limit_info"`
	}
	_ = json.Unmarshal(line, &ev)
	return ev.Info
}

func (i claudeRateLimitInfo) limit() *UsageLimit {
	l := &UsageLimit{Agent: AgentClaude, ResetsAt: unixToRFC3339(i.ResetsAt)}
	l.Window, l.Model = usageWindowName(i.RateLimitType)
	return l
}

// windows lists the fullest first. Claude sends fractions.
func (i claudeRateLimitInfo) windows() []UsageWindow {
	var out []UsageWindow
	for name, w := range i.UnifiedWindows {
		out = append(out, claudeWindow(name, w.Utilization*100, unixToRFC3339(w.ResetsAt)))
	}
	if len(out) == 0 && i.Utilization > 0 {
		out = append(out, claudeWindow(i.RateLimitType, i.Utilization*100, unixToRFC3339(i.ResetsAt)))
	}
	sortUsageWindows(out)
	return out
}

func claudeWindow(name string, percent float64, resetsAt string) UsageWindow {
	window, model := usageWindowName(name)
	return UsageWindow{Window: window, Model: model, UsedPercent: percent, ResetsAt: resetsAt}
}

func sortUsageWindows(ws []UsageWindow) {
	sort.Slice(ws, func(a, b int) bool {
		if ws[a].UsedPercent != ws[b].UsedPercent {
			return ws[a].UsedPercent > ws[b].UsedPercent
		}
		return ws[a].Window < ws[b].Window
	})
}

// AccountUsage is what an agent last said about its account, and what waits on
// it. One account serves every thread of the agent on the machine.
type AccountUsage struct {
	Agent AgentKind `json:"agent"`
	// Provider is set for opencode and pi, which hold an account per provider.
	Provider string        `json:"provider,omitempty"`
	Windows  []UsageWindow `json:"windows"`
	SaidAt   string        `json:"said_at,omitempty"`
	// Extra says that paid usage carries on past a full plan.
	Extra bool `json:"extra,omitempty"`
	// Limit is the limit that refuses work now.
	Limit *UsageLimit `json:"limit,omitempty"`
	// Waiting counts the threads that go on by themselves when it lifts, Held
	// every thread it stopped.
	Waiting int `json:"waiting"`
	Held    int `json:"held"`
}

type accountReport struct {
	windows []UsageWindow
	at      time.Time
	extra   bool // paid usage takes over when the plan's is gone
}

// reportUsage keeps what claude or codex said about the account. Nothing said
// changes nothing.
func (r *ThreadRunner) reportUsage(machine, threadID string, agent AgentKind, windows []UsageWindow, extra bool) {
	if len(windows) == 0 {
		return
	}
	now := time.Now()
	r.mu.Lock()
	td := r.managed[threadKey(machine, threadID)]
	act := r.active[threadKey(machine, threadID)]
	if td == nil || (act != nil && act.replay != nil) { // the past, and on disk since then
		r.mu.Unlock()
		return
	}
	if threadAgent(td) == agent { // the person can switch while a turn runs
		td.Usage = windows
	}
	account := string(agent)
	prev := r.accounts[account]
	// A turn reports the windows it met. A model's own window that only a read
	// told of stays.
	merged := slices.Clone(windows)
	for _, w := range prev.windows {
		if !slices.ContainsFunc(windows, func(n UsageWindow) bool { return n.Window == w.Window && strings.EqualFold(n.Model, w.Model) }) {
			merged = append(merged, w)
		}
	}
	sortUsageWindows(merged)
	changed := !sameUsage(prev.windows, merged) || prev.extra != extra
	r.accounts[account] = accountReport{windows: merged, at: now, extra: extra}
	if changed {
		r.markIndexDirtyLocked()
	}
	r.mu.Unlock()
	if changed {
		r.publishUsage(machine)
		r.usageChangedForGoals(machine)
	}
}

// sameUsage compares to the whole percent, which is what a person sees.
func sameUsage(a, b []UsageWindow) bool {
	return slices.EqualFunc(a, b, func(x, y UsageWindow) bool {
		return x.Window == y.Window && x.Model == y.Model && x.ResetsAt == y.ResetsAt && int(x.UsedPercent) == int(y.UsedPercent)
	})
}

func (r *ThreadRunner) publishUsage(machine string) {
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{Type: "usage.updated", Machine: machine, Payload: map[string]any{"accounts": r.Usage(machine), "now": time.Now().UTC().Format(time.RFC3339Nano)}})
	}
}

// Usage lists the accounts the machine's agents have said something about.
func (r *ThreadRunner) Usage(machine string) []AccountUsage {
	now := time.Now()
	r.mu.Lock()
	out := r.usageLocked(machine, now)
	r.mu.Unlock()
	return out
}

func (r *ThreadRunner) usageLocked(machine string, now time.Time) []AccountUsage {
	byAccount := make(map[string]*AccountUsage)
	entry := func(account string) *AccountUsage {
		u := byAccount[account]
		if u == nil {
			agent, provider, _ := strings.Cut(account, "/")
			u = &AccountUsage{Agent: AgentKind(agent), Provider: provider, Windows: []UsageWindow{}}
			byAccount[account] = u
		}
		return u
	}
	if r.fleet != nil && machine == r.fleet.LocalSlug() {
		for account, rep := range r.accounts {
			u := entry(account)
			u.SaidAt, u.Extra = wallRFC3339(rep.at), rep.extra
			for _, w := range rep.windows {
				if reset := parseRFC3339(w.ResetsAt); reset.IsZero() || reset.After(now) {
					u.Windows = append(u.Windows, w)
				}
			}
		}
	}
	for _, sum := range r.heldLocked(machine) {
		u := entry(limitAccount(sum.Hold.Agent, sum.Hold.OnModel))
		u.Held++
		if holdWaits(&sum) {
			u.Waiting++
		}
		reset := parseRFC3339(sum.Hold.ResetsAt)
		if sum.Hold.Lifted || (!reset.IsZero() && !reset.After(now)) {
			continue
		}
		if u.Limit == nil || u.Limit.ResetsAt < sum.Hold.ResetsAt {
			limit := sum.Hold.UsageLimit
			u.Limit = &limit
		}
	}
	out := make([]AccountUsage, 0, len(byAccount))
	for _, u := range byAccount {
		out = append(out, *u)
	}
	sort.Slice(out, func(a, b int) bool {
		return string(out[a].Agent)+out[a].Provider < string(out[b].Agent)+out[b].Provider
	})
	return out
}

// forgetUsage drops what an account said, after a login that can be another
// account's.
func (r *ThreadRunner) forgetUsage(machine string, agent AgentKind) {
	r.mu.Lock()
	for account := range r.accounts {
		if name, _, _ := strings.Cut(account, "/"); AgentKind(name) == agent {
			delete(r.accounts, account)
		}
	}
	for _, td := range r.managed {
		if threadAgent(td) == agent {
			td.Usage = nil
			r.markPersistDirtyLocked(td.Machine, td.ID)
		}
	}
	for k, sum := range r.persistedIndex {
		if threadSummaryAgent(&sum) == agent && len(sum.Usage) > 0 {
			sum.Usage = nil
			r.persistedIndex[k] = sum
		}
	}
	r.markIndexDirtyLocked()
	r.usageLogins++
	r.mu.Unlock()
	go func() { // a read can be under way
		r.usageReadMu.Lock()
		r.usageReadAt = time.Time{}
		r.usageReadMu.Unlock()
	}()
	r.publishUsage(machine)
}

// showAgentRetry says why a turn is silent while the agent waits out a busy
// server. The agent's next step or reply replaces the line.
func (r *ThreadRunner) showAgentRetry(machine, threadID, turnID string) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	td, act := r.managed[k], r.active[k]
	if td == nil || act == nil || !act.ownsTurn(turnID) {
		r.mu.Unlock()
		return
	}
	td.StatusLine = "Waiting for a busy server"
	summary := td.ThreadSummary
	r.mu.Unlock()
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{Type: "thread.updated", Machine: machine, ThreadID: threadID, Payload: summary})
	}
}

// claudeRefusal reads why Claude refused a request it marked "rate_limit".
// That mark alone is also a busy server. apiError says which it is; a CLI too
// old to send it leaves the newest rate_limit_event, unless that was about a
// subagent.
func claudeRefusal(apiError string, info claudeRateLimitInfo, forSubagent bool) *UsageLimit {
	switch apiError {
	case "usage_limit_reached":
		return info.limit()
	case "model_requires_usage_credits":
		return &UsageLimit{Agent: AgentClaude, Window: "credits"}
	case "":
		if info.Status == "rejected" && !forSubagent {
			return info.limit()
		}
	}
	return nil
}

// setActiveLimited marks a run whose agent was refused while background work
// still goes on. Until a request works again, messages stay in the queue.
func (r *ThreadRunner) setActiveLimited(machine, threadID string, limit *UsageLimit) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if act := r.active[threadKey(machine, threadID)]; act != nil {
		act.limited = limit
	}
}
