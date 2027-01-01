package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/keepjson"
)

const (
	notifyTurnMinDuration = 15 * time.Second
	notifyRateLimitWindow = 60 * time.Second
	notifyExecTimeout     = 5 * time.Second
	notifyRateMapMaxAge   = 10 * time.Minute
)

type persistedWorkspacePrefs struct {
	Machines map[string]MachinePreferences `json:"machines"`
}

// WorkspaceNotifier gates and dispatches privacy-safe notifications via
// `repose-notify`. It never includes prompts, commands, terminal output,
// file paths, or secrets in notification arguments.
type WorkspaceNotifier struct {
	prefsPath            string
	nowFn                func() time.Time
	notifyFn             func(ctx context.Context, args []string) error
	channelsConfiguredFn func() bool

	mu              sync.Mutex
	prefs           map[string]MachinePreferences
	prefsExtra      *keepjson.Extra // what a newer daemon wrote there and this one does not know
	lastSentByKey   map[string]time.Time
	lastRateCleanup time.Time
}

// DefaultWorkspacePrefsPath returns ~/.repose/workspace-prefs.json when a home
// directory is available, or empty string otherwise.
func DefaultWorkspacePrefsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".repose", "workspace-prefs.json")
}

// NewWorkspaceNotifier creates a WorkspaceNotifier. If prefsPath is non-empty,
// existing per-machine preferences are loaded from disk and saved on updates.
func NewWorkspaceNotifier(prefsPath string) *WorkspaceNotifier {
	n := &WorkspaceNotifier{
		prefsPath:     strings.TrimSpace(prefsPath),
		nowFn:         time.Now,
		notifyFn:      defaultNotifyExec,
		prefs:         make(map[string]MachinePreferences),
		lastSentByKey: make(map[string]time.Time),
	}
	if n.prefsPath != "" {
		n.loadPrefsLocked()
	}
	return n
}

// DefaultForAgent returns the user's saved Workspace model and effort default
// for agent, checking per-agent AgentDefaults first and falling back to the
// top-level DefaultAgent/DefaultModel pair (DECISIONS I-2813).
func (p MachinePreferences) DefaultForAgent(agent AgentKind) (string, EffortLevel, bool) {
	if agent == "" {
		return "", "", false
	}
	if ent, ok := p.AgentDefaults[agent]; ok && strings.TrimSpace(ent.Model) != "" {
		return strings.TrimSpace(ent.Model), normalizeEffort(ent.Effort), true
	}
	if p.DefaultAgent == agent && strings.TrimSpace(p.DefaultModel) != "" {
		return strings.TrimSpace(p.DefaultModel), normalizeEffort(p.DefaultEffort), true
	}
	return "", "", false
}

func cloneAgentDefaults(in map[AgentKind]AgentModelDefault) map[AgentKind]AgentModelDefault {
	if len(in) == 0 {
		return nil
	}
	out := make(map[AgentKind]AgentModelDefault, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// GetPreferences returns the stored preferences for machine (default NotifyWhenAway=false).
func (n *WorkspaceNotifier) GetPreferences(machine string) MachinePreferences {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.prefs[machine]
	p.AgentDefaults = cloneAgentDefaults(p.AgentDefaults)
	return p
}

// NotifyWhenAway reports whether notifications are enabled for machine.
func (n *WorkspaceNotifier) NotifyWhenAway(machine string) bool {
	return n.GetPreferences(machine).NotifyWhenAway
}

// SetChannelsConfiguredFn overrides the channel-availability check (thread-safe; used in tests).
func (n *WorkspaceNotifier) SetChannelsConfiguredFn(fn func() bool) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.channelsConfiguredFn = fn
	n.mu.Unlock()
}

// ChannelsConfigured reports whether `repose-notify` is available on this host.
func (n *WorkspaceNotifier) ChannelsConfigured() bool {
	configured, _ := n.channelsConfiguredWithOverride()
	return configured
}

func (n *WorkspaceNotifier) channelsConfiguredWithOverride() (configured bool, overridden bool) {
	if n != nil {
		n.mu.Lock()
		fn := n.channelsConfiguredFn
		n.mu.Unlock()
		if fn != nil {
			return fn(), true
		}
	}
	_, err := exec.LookPath("repose-notify")
	return err == nil, false
}

// SetNotifyWhenAway updates and optionally persists the notify_when_away preference.
func (n *WorkspaceNotifier) SetNotifyWhenAway(machine string, enabled bool) (MachinePreferences, error) {
	return n.UpdatePreferences(machine, MachinePreferencesPatch{
		NotifyWhenAway: &enabled,
	})
}

// UpdatePreferences applies a partial preference update for machine and persists it to disk.
func (n *WorkspaceNotifier) UpdatePreferences(machine string, patch MachinePreferencesPatch) (MachinePreferences, error) {
	if !isSafeSlug(machine) {
		return MachinePreferences{}, errors.New("invalid machine slug")
	}
	n.mu.Lock()
	defer n.mu.Unlock()

	prev, hadPrev := n.prefs[machine]
	p := prev
	p.AgentDefaults = cloneAgentDefaults(prev.AgentDefaults)
	changed := false

	if patch.NotifyWhenAway != nil {
		if p.NotifyWhenAway != *patch.NotifyWhenAway {
			p.NotifyWhenAway = *patch.NotifyWhenAway
			changed = true
		}
	}
	if patch.WaitAtLimit != nil && p.WaitAtLimit != *patch.WaitAtLimit {
		p.WaitAtLimit = *patch.WaitAtLimit
		changed = true
	}
	if patch.UsageReserve != nil {
		if v := *patch.UsageReserve; v != 0 && v != 10 && v != 20 && v != 30 {
			return MachinePreferences{}, errors.New("invalid usage_reserve: use 0, 10, 20 or 30")
		}
		if p.UsageReserve != *patch.UsageReserve {
			p.UsageReserve = *patch.UsageReserve
			changed = true
		}
	}
	if patch.DefaultAgent != nil {
		ag := AgentKind(strings.ToLower(strings.TrimSpace(string(*patch.DefaultAgent))))
		if ag != "" && !isValidAgentKind(ag) {
			return MachinePreferences{}, fmt.Errorf("invalid default_agent %q", *patch.DefaultAgent)
		}
		if p.DefaultAgent != ag {
			p.DefaultAgent = ag
			changed = true
		}
	}
	if patch.DefaultModel != nil {
		model := strings.TrimSpace(*patch.DefaultModel)
		if model != "" && !isSafeModelArg(model) {
			return MachinePreferences{}, errors.New("invalid default_model")
		}
		if p.DefaultModel != model {
			p.DefaultModel = model
			changed = true
		}
	}
	if patch.DefaultEffort != nil {
		rawEff := strings.TrimSpace(string(*patch.DefaultEffort))
		var eff EffortLevel
		if rawEff != "" {
			eff = normalizeEffort(*patch.DefaultEffort)
			if eff == EffortNone {
				return MachinePreferences{}, fmt.Errorf("invalid default_effort %q", *patch.DefaultEffort)
			}
		}
		if p.DefaultEffort != eff {
			p.DefaultEffort = eff
			changed = true
		}
	}
	explicitAgents := make(map[AgentKind]bool, len(patch.AgentDefaults))
	for rawAgent, rawEnt := range patch.AgentDefaults {
		ag := AgentKind(strings.ToLower(strings.TrimSpace(string(rawAgent))))
		if !isValidAgentKind(ag) {
			return MachinePreferences{}, fmt.Errorf("invalid agent_defaults key %q", rawAgent)
		}
		explicitAgents[ag] = true
		model := strings.TrimSpace(rawEnt.Model)
		if model == "" {
			if _, exists := p.AgentDefaults[ag]; exists {
				delete(p.AgentDefaults, ag)
				changed = true
			}
			continue
		}
		if !isSafeModelArg(model) {
			return MachinePreferences{}, fmt.Errorf("invalid agent_defaults model for %s", ag)
		}
		var eff EffortLevel
		if rawEff := strings.TrimSpace(string(rawEnt.Effort)); rawEff != "" {
			eff = normalizeEffort(rawEnt.Effort)
			if eff == EffortNone {
				return MachinePreferences{}, fmt.Errorf("invalid agent_defaults effort %q", rawEnt.Effort)
			}
		}
		ent := AgentModelDefault{Model: model, Effort: eff}
		if cur, exists := p.AgentDefaults[ag]; !exists || cur != ent {
			if p.AgentDefaults == nil {
				p.AgentDefaults = make(map[AgentKind]AgentModelDefault)
			}
			p.AgentDefaults[ag] = ent
			changed = true
		}
	}
	// Keep per-agent defaults in sync when callers update the legacy top-level
	// default_agent/default_model/default_effort pair so switching between
	// harnesses preserves each harness's chosen Workspace default (I-2813).
	if (patch.DefaultAgent != nil || patch.DefaultModel != nil || patch.DefaultEffort != nil) &&
		p.DefaultAgent != "" && p.DefaultModel != "" && !explicitAgents[p.DefaultAgent] {
		ent := AgentModelDefault{Model: p.DefaultModel, Effort: p.DefaultEffort}
		if cur, exists := p.AgentDefaults[p.DefaultAgent]; !exists || cur != ent {
			if p.AgentDefaults == nil {
				p.AgentDefaults = make(map[AgentKind]AgentModelDefault)
			}
			p.AgentDefaults[p.DefaultAgent] = ent
			changed = true
		}
	}
	if len(p.AgentDefaults) == 0 {
		p.AgentDefaults = nil
	}

	if !changed {
		ret := p
		ret.AgentDefaults = cloneAgentDefaults(p.AgentDefaults)
		return ret, nil
	}

	n.prefs[machine] = p
	if n.prefsPath != "" {
		if err := n.savePrefsLocked(); err != nil {
			if hadPrev {
				n.prefs[machine] = prev
			} else {
				delete(n.prefs, machine)
			}
			ret := prev
			ret.AgentDefaults = cloneAgentDefaults(prev.AgentDefaults)
			return ret, err
		}
	}
	ret := p
	ret.AgentDefaults = cloneAgentDefaults(p.AgentDefaults)
	return ret, nil
}

// NotifyTurnDone sends a notification when a turn finishes after at least 15s.
// It returns (true, nil) when a notification was dispatched, or (false, nil) when
// suppressed by preference, duration, or rate-limit rules.
func (n *WorkspaceNotifier) NotifyTurnDone(ctx context.Context, machine, threadID string, dur time.Duration) (bool, error) {
	if dur < notifyTurnMinDuration {
		return false, nil
	}
	safeMachine := sanitizeNotifyMachine(machine)
	if safeMachine == "" {
		return false, nil
	}
	msg := fmt.Sprintf("Repose Workspace: %s finished a run", safeMachine)
	return n.dispatchIfEligible(ctx, machine, threadID, []string{"--done", msg})
}

// NotifyTurnFailed sends a notification when a run ended on an error and
// left something for the person to pick up.
func (n *WorkspaceNotifier) NotifyTurnFailed(ctx context.Context, machine, threadID string) (bool, error) {
	safeMachine := sanitizeNotifyMachine(machine)
	if safeMachine == "" {
		return false, nil
	}
	msg := fmt.Sprintf("Repose Workspace: %s stopped a run on an error", safeMachine)
	return n.dispatchIfEligible(ctx, machine, threadID, []string{msg})
}

// NotifyGoal is the one alert a goal sends for itself: it finished, or it
// stands still with steps open. A question has its own alert. The goal's words
// stay out of it.
func (n *WorkspaceNotifier) NotifyGoal(ctx context.Context, machine, lead string, finished bool) (bool, error) {
	safeMachine := sanitizeNotifyMachine(machine)
	if safeMachine == "" {
		return false, nil
	}
	if finished {
		return n.dispatchIfEligible(ctx, machine, "goal finished "+lead, []string{"--done", fmt.Sprintf("Repose Workspace: a goal on %s is finished", safeMachine)})
	}
	return n.dispatchIfEligible(ctx, machine, "goal stopped "+lead, []string{fmt.Sprintf("Repose Workspace: a goal on %s stopped with steps open", safeMachine)})
}

// NotifyUsageLimit sends a notification when an account ran out. It names
// the agent, the limit and the wait: a server does not know the person's clock.
func (n *WorkspaceNotifier) NotifyUsageLimit(ctx context.Context, machine string, hold UsageHold) (bool, error) {
	safeMachine := sanitizeNotifyMachine(machine)
	if safeMachine == "" {
		return false, nil
	}
	msg := fmt.Sprintf("Repose Workspace: you reached %s on %s.", limitName(hold.UsageLimit), safeMachine)
	at, next := hold.ContinuesAt, "Your work goes on by itself in %s."
	if at == "" {
		at, next = hold.ResetsAt, "It lifts in %s. Your work waits for you."
	}
	if wait := parseRFC3339(at).Sub(n.now()); at != "" && wait > 0 {
		msg += " " + fmt.Sprintf(next, roughDuration(wait))
	} else {
		msg += " Your work waits for you."
	}
	return n.dispatchIfEligible(ctx, machine, "limit "+limitAccount(hold.Agent, hold.OnModel), []string{msg})
}

// roughDuration says a wait to the minute, or to the hour past a day.
func roughDuration(d time.Duration) string {
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	mins := max(1, int((d+30*time.Second)/time.Minute))
	big, small, bigName, smallName := mins/60, mins%60, "hour", "minute"
	if mins >= 24*60 {
		big, small, bigName, smallName = mins/(24*60), mins%(24*60)/60, "day", "hour"
	}
	switch {
	case big == 0:
		return unit(small, smallName)
	case small == 0:
		return unit(big, bigName)
	}
	return unit(big, bigName) + " " + unit(small, smallName)
}

// NotifyApprovalNeeded sends a notification when a thread pauses for approval.
// Zero tenant content (prompts, commands, secrets, or arbitrary kind text) is ever passed.
func (n *WorkspaceNotifier) NotifyApprovalNeeded(ctx context.Context, machine, threadID, kind string) (bool, error) {
	_ = kind // Never interpolate caller-supplied kind text into notifications.
	safeMachine := sanitizeNotifyMachine(machine)
	if safeMachine == "" {
		return false, nil
	}
	msg := fmt.Sprintf("Repose Workspace: %s needs approval", safeMachine)
	return n.dispatchIfEligible(ctx, machine, threadID, []string{msg})
}

func (n *WorkspaceNotifier) dispatchIfEligible(ctx context.Context, machine, threadID string, args []string) (bool, error) {
	if !n.NotifyWhenAway(machine) {
		return false, nil
	}

	rateKey := machine + "\x00" + threadID
	now := n.now()

	n.mu.Lock()
	if last, ok := n.lastSentByKey[rateKey]; ok && now.Sub(last) < notifyRateLimitWindow {
		n.mu.Unlock()
		return false, nil
	}
	n.lastSentByKey[rateKey] = now
	n.pruneRateMapLocked(now)
	notifyFn := n.notifyFn
	n.mu.Unlock()

	if notifyFn == nil {
		return false, nil
	}
	if err := notifyFn(ctx, args); err != nil {
		// Release the rate-limit slot on failure so a subsequent real event can retry.
		n.mu.Lock()
		if cur, ok := n.lastSentByKey[rateKey]; ok && cur.Equal(now) {
			delete(n.lastSentByKey, rateKey)
		}
		n.mu.Unlock()
		return false, err
	}
	return true, nil
}

func (n *WorkspaceNotifier) pruneRateMapLocked(now time.Time) {
	if !n.lastRateCleanup.IsZero() && now.Sub(n.lastRateCleanup) < notifyRateMapMaxAge {
		return
	}
	n.lastRateCleanup = now
	for k, ts := range n.lastSentByKey {
		if now.Sub(ts) >= notifyRateMapMaxAge {
			delete(n.lastSentByKey, k)
		}
	}
}

func (n *WorkspaceNotifier) now() time.Time {
	if n.nowFn != nil {
		return n.nowFn()
	}
	return time.Now()
}

func (n *WorkspaceNotifier) loadPrefsLocked() {
	raw, err := os.ReadFile(n.prefsPath)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var doc persistedWorkspacePrefs
	extra, err := keepjson.Decode(raw, &doc)
	if err != nil || doc.Machines == nil {
		return
	}
	n.prefsExtra = extra
	for slug, p := range doc.Machines {
		if !isSafeSlug(slug) {
			continue
		}
		p.DefaultAgent = AgentKind(strings.ToLower(strings.TrimSpace(string(p.DefaultAgent))))
		if !isValidAgentKind(p.DefaultAgent) {
			p.DefaultAgent = ""
		}
		p.DefaultModel = strings.TrimSpace(p.DefaultModel)
		if !isSafeModelArg(p.DefaultModel) {
			p.DefaultModel = ""
		}
		p.DefaultEffort = normalizeEffort(p.DefaultEffort)
		if len(p.AgentDefaults) > 0 {
			clean := make(map[AgentKind]AgentModelDefault, len(p.AgentDefaults))
			for rawAg, ent := range p.AgentDefaults {
				ag := AgentKind(strings.ToLower(strings.TrimSpace(string(rawAg))))
				m := strings.TrimSpace(ent.Model)
				if !isValidAgentKind(ag) || m == "" || !isSafeModelArg(m) {
					continue
				}
				clean[ag] = AgentModelDefault{
					Model:  m,
					Effort: normalizeEffort(ent.Effort),
				}
			}
			if len(clean) > 0 {
				p.AgentDefaults = clean
			} else {
				p.AgentDefaults = nil
			}
		}
		if p.DefaultAgent != "" && p.DefaultModel != "" {
			if p.AgentDefaults == nil {
				p.AgentDefaults = make(map[AgentKind]AgentModelDefault)
			}
			if _, ok := p.AgentDefaults[p.DefaultAgent]; !ok {
				p.AgentDefaults[p.DefaultAgent] = AgentModelDefault{
					Model:  p.DefaultModel,
					Effort: p.DefaultEffort,
				}
			}
		}
		if v := p.UsageReserve; v != 10 && v != 20 && v != 30 {
			p.UsageReserve = 0
		}
		n.prefs[slug] = p
	}
}

func (n *WorkspaceNotifier) savePrefsLocked() error {
	dir := filepath.Dir(n.prefsPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create prefs dir: %w", err)
	}
	doc := persistedWorkspacePrefs{
		Machines: n.prefs,
	}
	data, err := keepjson.EncodeIndent(doc, n.prefsExtra)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp := n.prefsPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write prefs temp file: %w", err)
	}
	if err := os.Rename(tmp, n.prefsPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit prefs file: %w", err)
	}
	return nil
}

func sanitizeNotifyMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if !isSafeSlug(machine) {
		return ""
	}
	return machine
}

func defaultNotifyExec(ctx context.Context, args []string) error {
	nctx, cancel := context.WithTimeout(ctx, notifyExecTimeout)
	defer cancel()
	cmd := exec.CommandContext(nctx, "repose-notify", args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}
