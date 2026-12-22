package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Claude Code and codex can say how full the account is without a model call.
// The daemon asks when a person looks (POST .../usage/refresh), and starts no
// session for it. Neither answer costs usage. The other agents have no such
// question.

const (
	usageReadTimeout = 15 * time.Second
	usageReadEvery   = time.Minute
)

// readClaudeUsage sends get_usage to a claude that gets no prompt. The CLI
// calls the answer experimental, so anything unexpected is no answer.
func readClaudeUsage(ctx context.Context, homeDir string) (accountReport, bool) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		return accountReport{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, usageReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--setting-sources", "", "--strict-mcp-config", "--no-session-persistence")
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	env := withWorkspaceEnv(os.Environ())
	if homeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", homeDir)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return accountReport{}, false
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return accountReport{}, false
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	const ask = `{"type":"control_request","request_id":"usage","request":{"subtype":"get_usage","skip_behaviors":true}}` + "\n"
	if _, err := io.WriteString(stdin, ask); err != nil {
		return accountReport{}, false
	}
	lines := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := lines.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"control_response"`)) {
			return parseClaudeUsage(line)
		}
		if err != nil {
			return accountReport{}, false
		}
	}
}

func parseClaudeUsage(line []byte) (accountReport, bool) {
	type window struct {
		DisplayName string   `json:"display_name"`
		Utilization *float64 `json:"utilization"` // 0 to 100 here, 0 to 1 on rate_limit_event
		ResetsAt    string   `json:"resets_at"`
	}
	var ev struct {
		Response struct {
			RequestID string `json:"request_id"`
			Response  struct {
				Limits *struct {
					FiveHour *window  `json:"five_hour"`
					Weekly   *window  `json:"seven_day"`
					Opus     *window  `json:"seven_day_opus"`
					Sonnet   *window  `json:"seven_day_sonnet"`
					Models   []window `json:"model_scoped"`
					Extra    *struct {
						Enabled bool `json:"is_enabled"`
					} `json:"extra_usage"`
				} `json:"rate_limits"`
			} `json:"response"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Response.RequestID != "usage" || ev.Response.Response.Limits == nil {
		return accountReport{}, false
	}
	l := ev.Response.Response.Limits
	var out accountReport
	add := func(name, model string, w *window) {
		if w == nil || w.Utilization == nil {
			return
		}
		u := UsageWindow{Window: name, Model: model, UsedPercent: *w.Utilization}
		if at := parseRFC3339(w.ResetsAt); !at.IsZero() {
			u.ResetsAt = wallRFC3339(at)
		}
		out.windows = append(out.windows, u)
	}
	add("five_hour", "", l.FiveHour)
	add("weekly", "", l.Weekly)
	add("model", "Opus", l.Opus)
	add("model", "Sonnet", l.Sonnet)
	for i := range l.Models {
		add("model", l.Models[i].DisplayName, &l.Models[i])
	}
	out.extra = l.Extra != nil && l.Extra.Enabled
	sortUsageWindows(out.windows)
	return out, len(out.windows) > 0
}

// readUsage asks the shared app-server, starting it when there is none.
func (m *codexAppServerManager) readUsage(ctx context.Context) (accountReport, bool) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		return accountReport{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, usageReadTimeout)
	defer cancel()
	m.beginTurn() // keeps the process from being reaped under the question
	defer m.endTurn()
	proc, err := m.ensureProcess(ctx, bin)
	if err != nil {
		return accountReport{}, false
	}
	var ans struct {
		Allowed *bool                              `json:"ordinaryUsageAllowed"`
		Single  *codexRateLimitSnapshot            `json:"rateLimits"`
		ByID    map[string]*codexRateLimitSnapshot `json:"rateLimitsByLimitId"`
	}
	if proc.call(ctx, "account/rateLimits/read", nil, &ans) != nil || ans.Single == nil {
		return accountReport{}, false
	}
	proc.mu.Lock()
	next := codexRateLimits{byID: map[string]codexRateLimitSnapshot{ans.Single.LimitID: *ans.Single}, latest: ans.Single.LimitID}
	for id, s := range ans.ByID {
		if s != nil {
			next.byID[id] = *s
		}
	}
	proc.rateLimits = next
	windows := next.windows()
	proc.mu.Unlock()
	return accountReport{windows: windows, extra: ans.Single.Credits != nil && ans.Single.Credits.HasCredits}, len(windows) > 0
}

// RefreshUsage asks each installed agent that can answer, at most once a
// minute, and frees the threads whose limit lifted early.
func (r *ThreadRunner) RefreshUsage(ctx context.Context, machine string) {
	if machine != r.fleet.LocalSlug() {
		return
	}
	r.usageReadMu.Lock()
	defer r.usageReadMu.Unlock()
	if time.Since(r.usageReadAt) < usageReadEvery {
		return
	}
	r.usageReadAt = time.Now()
	r.mu.Lock()
	logins := r.usageLogins
	r.mu.Unlock()
	// A closed tab does not end the read: the next page wants the answer.
	ctx = context.WithoutCancel(ctx)
	asked := time.Now()
	reads := make(chan struct{}, 2)
	go func() {
		defer func() { reads <- struct{}{} }()
		if got, ok := r.readClaude(ctx, r.scanner.homeDir); ok {
			r.keepRead(machine, AgentClaude, got, asked, logins)
		}
	}()
	go func() {
		defer func() { reads <- struct{}{} }()
		if got, ok := r.readCodex(ctx); ok {
			r.keepRead(machine, AgentCodex, got, asked, logins)
		}
	}()
	<-reads
	<-reads
}

func (r *ThreadRunner) keepRead(machine string, agent AgentKind, got accountReport, asked time.Time, logins int) {
	r.mu.Lock()
	if r.usageLogins != logins {
		r.mu.Unlock()
		return // it can be the last account's
	}
	got.at = asked
	r.accounts[string(agent)] = got
	r.markIndexDirtyLocked()
	held := r.heldLocked(machine)
	r.mu.Unlock()
	for _, sum := range held {
		h := sum.Hold
		if h.Agent == agent && !h.Lifted && windowHasRoom(got.windows, h) {
			r.liftHolds(machine, agent, &h.OnModel, asked)
		}
	}
	r.publishUsage(machine)
}

// windowHasRoom reports whether the window that held the thread is there and
// is no longer full, and no other window that covers it is.
func windowHasRoom(windows []UsageWindow, h *UsageHold) bool {
	found := false
	for _, w := range windows {
		mine := w.Window == h.Window && strings.EqualFold(w.Model, h.Model)
		if (mine || w.Window != "model") && w.UsedPercent >= 100 {
			return false
		}
		found = found || mine
	}
	return found
}
