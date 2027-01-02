package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/keepjson"
)

type machineGovState struct {
	connectors             []ConnectorGrant
	approvals              []PendingApproval
	mcpServers             []MCPServerStatus
	webhooks               []WebhookRoute
	triggers               []TriggerDef
	triggerPrompts         map[string]string
	triggerRuns            []TriggerRun
	snapshots              []Snapshot
	notifyWhenAway         bool
	lastRestoredSnapshotID string
	lastRestoredAt         string
}

type persistedMachineTriggers struct {
	Triggers []TriggerDef `json:"triggers"`
}

type persistedWorkspaceTriggers struct {
	Machines map[string]persistedMachineTriggers `json:"machines"`
}

// DueTrigger identifies a scheduled trigger that came due for execution.
type DueTrigger struct {
	Machine string
	Trigger TriggerDef
}

// Demo fixture trigger ids. Demo mode keeps its fixtures in memory. A real
// server drops these ids on load: builds before I-2612 wrote them to the shared
// triggers file, where the scheduler fired them. CreateTrigger ids are "trg-"
// plus eight hex digits, so no user trigger carries one of these.
const (
	demoTriggerSentryTriage  = "trg-sentry-triage"
	demoTriggerNightlyAudit  = "trg-nightly-audit"
	demoTriggerStripeDispute = "trg-stripe-dispute"
	demoTriggerSLOBurn       = "trg-slo-burn"
)

func isDemoSeedTriggerID(id string) bool {
	switch id {
	case demoTriggerSentryTriage, demoTriggerNightlyAudit, demoTriggerStripeDispute, demoTriggerSLOBurn:
		return true
	}
	return false
}

// withoutDemoSeedTriggers returns triggers minus the demo fixtures.
func withoutDemoSeedTriggers(triggers []TriggerDef) []TriggerDef {
	kept := make([]TriggerDef, 0, len(triggers))
	for _, t := range triggers {
		if !isDemoSeedTriggerID(t.ID) {
			kept = append(kept, t)
		}
	}
	return kept
}

// DefaultWorkspaceTriggersPath returns ~/.repose/workspace-triggers.json when a home
// directory is available, or empty string otherwise.
func DefaultWorkspaceTriggersPath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".repose", "workspace-triggers.json")
}

// GovernanceManager manages connectors, timed grants, inline approvals, MCP
// servers, webhooks, triggers, and snapshots across the fleet.
type GovernanceManager struct {
	localSlug string
	demo      bool
	broker    *EventBroker

	mu                sync.RWMutex
	machines          map[string]*machineGovState
	triggersPath      string
	triggersExtra     *keepjson.Extra // what a newer daemon wrote there and this one does not know
	persistedTriggers map[string][]TriggerDef
	lastFiredMinute   map[string]time.Time // key: machine + "\x00" + triggerID

	onApprovalDecided      func(approval PendingApproval, grant *ConnectorGrant)
	channelsConfiguredFn   func() bool
	pendingToolApprovalsFn func(machine string) []PendingApproval
}

func NewGovernanceManager(localSlug string, demo bool, broker *EventBroker) *GovernanceManager {
	gm := &GovernanceManager{
		localSlug:         localSlug,
		demo:              demo,
		broker:            broker,
		machines:          make(map[string]*machineGovState),
		persistedTriggers: make(map[string][]TriggerDef),
		lastFiredMinute:   make(map[string]time.Time),
	}
	gm.initLocal()
	if demo {
		gm.initDemoMachines()
	}
	return gm
}

// ConfigureTriggersPersistence enables atomic 0600 disk persistence of triggers
// (including user schedules, prompts, enabled flags, and deletions) at path and
// loads any existing persisted trigger definitions immediately. A demo manager
// ignores the call: its triggers are fixtures, and the default path is the
// user's real triggers file (I-2612).
func (g *GovernanceManager) ConfigureTriggersPersistence(path string) {
	path = strings.TrimSpace(path)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.demo {
		return
	}
	g.triggersPath = path
	if path != "" {
		g.loadPersistedTriggersLocked()
	}
}

func (g *GovernanceManager) loadPersistedTriggersLocked() {
	if g.triggersPath == "" {
		return
	}
	raw, err := os.ReadFile(g.triggersPath)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var doc persistedWorkspaceTriggers
	extra, err := keepjson.Decode(raw, &doc)
	if err != nil || doc.Machines == nil {
		return
	}
	g.triggersExtra = extra
	droppedSeeds := false
	for machine, mt := range doc.Machines {
		if !isSafeSlug(machine) {
			continue
		}
		kept := withoutDemoSeedTriggers(mt.Triggers)
		st, known := g.machines[machine]
		if len(kept) != len(mt.Triggers) {
			droppedSeeds = true
			if len(kept) == 0 && !known {
				// A demo-only machine: nothing of the user's to keep.
				continue
			}
		}
		cloned := cloneTriggerDefs(kept)
		g.persistedTriggers[machine] = cloned
		if known {
			applyTriggersToStateLocked(st, cloned)
		}
	}
	if droppedSeeds {
		g.savePersistedTriggersLocked()
	}
}

func (g *GovernanceManager) savePersistedTriggersLocked() {
	if g.triggersPath == "" {
		return
	}
	doc := persistedWorkspaceTriggers{
		Machines: make(map[string]persistedMachineTriggers, len(g.machines)+len(g.persistedTriggers)),
	}
	for machine, trgs := range g.persistedTriggers {
		doc.Machines[machine] = persistedMachineTriggers{Triggers: cloneTriggerDefs(trgs)}
	}
	for machine, st := range g.machines {
		cloned := cloneTriggerDefs(st.triggers)
		g.persistedTriggers[machine] = cloned
		doc.Machines[machine] = persistedMachineTriggers{Triggers: cloned}
	}

	dir := filepath.Dir(g.triggersPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	data, err := keepjson.EncodeIndent(doc, g.triggersExtra)
	if err != nil {
		return
	}
	data = append(data, '\n')
	tmpPath := g.triggersPath + ".tmp-" + shortRandHex(4)
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return
	}
	_ = os.Chmod(tmpPath, 0o600)
	if err := os.Rename(tmpPath, g.triggersPath); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func applyTriggersToStateLocked(st *machineGovState, triggers []TriggerDef) {
	st.triggers = cloneTriggerDefs(triggers)
	st.triggerPrompts = make(map[string]string, len(st.triggers))
	for _, t := range st.triggers {
		if t.Prompt != "" {
			st.triggerPrompts[t.ID] = t.Prompt
		}
	}
}

func cloneTriggerDefs(src []TriggerDef) []TriggerDef {
	if len(src) == 0 {
		return []TriggerDef{}
	}
	out := make([]TriggerDef, len(src))
	for i, t := range src {
		if t.LastRun != nil {
			r := *t.LastRun
			t.LastRun = &r
		}
		out[i] = t
	}
	return out
}

func (g *GovernanceManager) SetApprovalCallback(fn func(PendingApproval, *ConnectorGrant)) {
	g.mu.Lock()
	g.onApprovalDecided = fn
	g.mu.Unlock()
}

func (g *GovernanceManager) SetChannelsConfiguredFn(fn func() bool) {
	g.mu.Lock()
	g.channelsConfiguredFn = fn
	g.mu.Unlock()
}

func (g *GovernanceManager) SetPendingToolApprovalsFn(fn func(machine string) []PendingApproval) {
	g.mu.Lock()
	g.pendingToolApprovalsFn = fn
	g.mu.Unlock()
}

func (g *GovernanceManager) channelsConfigured() bool {
	g.mu.RLock()
	fn := g.channelsConfiguredFn
	g.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return false
}

func (g *GovernanceManager) mergePendingToolApprovals(machine string, gov *MachineGovernance) {
	g.mu.RLock()
	fn := g.pendingToolApprovalsFn
	g.mu.RUnlock()
	if fn == nil {
		return
	}
	toolApprovals := fn(machine)
	if len(toolApprovals) == 0 {
		return
	}
	seen := make(map[string]bool, len(gov.PendingApprovals)+len(toolApprovals))
	for _, a := range gov.PendingApprovals {
		seen[a.ID] = true
	}
	for _, a := range toolApprovals {
		if !seen[a.ID] {
			seen[a.ID] = true
			gov.PendingApprovals = append(gov.PendingApprovals, a)
		}
	}
}

func (g *GovernanceManager) publishGovernance(machine string, gov MachineGovernance) {
	if g.broker == nil {
		return
	}
	gov.NotifyChannelsConfigured = g.channelsConfigured()
	g.mergePendingToolApprovals(machine, &gov)
	g.broker.Publish(WorkspaceEvent{
		Type:    "governance.updated",
		Machine: machine,
		Payload: normalizeGovernance(gov),
	})
}

// PublishState emits the latest governance snapshot (including live runner
// tool_exec approvals) for machine over SSE.
func (g *GovernanceManager) PublishState(machine string) {
	g.mu.RLock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.RUnlock()
		return
	}
	govCopy := cloneGovernance(machine, st)
	g.mu.RUnlock()
	g.publishGovernance(machine, govCopy)
}

func (g *GovernanceManager) initLocal() {
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	connectors, mcpServers := readRealLocalMCP(ctx)

	// Ensure standard connectors exist in demo mode if repose-mcp wasn't present.
	if g.demo {
		connectors = ensureDemoLocalConnectors(connectors, now)
	}

	st := &machineGovState{
		connectors:  connectors,
		approvals:   []PendingApproval{},
		mcpServers:  mcpServers,
		webhooks:    []WebhookRoute{},
		triggers:    []TriggerDef{},
		triggerRuns: []TriggerRun{},
		snapshots:   []Snapshot{},
	}

	if g.demo {
		// Pending inline approval for aws on local machine.
		st.approvals = []PendingApproval{
			{
				ID:               "apr-aws-cw",
				Machine:          g.localSlug,
				ThreadID:         "thr-gateway-latency",
				Kind:             "connector_grant",
				Connector:        "aws",
				ProviderKind:     "aws",
				Scope:            "read-only",
				ScopeDescription: "Read CloudWatch alarms, metrics, and log groups",
				DurationS:        14400,
				Reason:           "Inspect staging CloudWatch alarms for gateway latency spike",
				Status:           "pending",
				CreatedAt:        now.Add(-4 * time.Minute).Format(time.RFC3339),
			},
		}

		// Sync connector status with demo grants/pending approval.
		for i := range st.connectors {
			switch st.connectors[i].Connector {
			case "aws":
				st.connectors[i].Status = "pending"
				st.connectors[i].Scope = "read-only"
			case "github":
				st.connectors[i].Status = "live"
				st.connectors[i].Scope = "repo:write"
				st.connectors[i].ExpiresAt = now.Add(58 * time.Minute).Format(time.RFC3339)
			}
		}
		syncMCPWithConnectors(st.mcpServers, st.connectors)

		st.webhooks = []WebhookRoute{
			{
				ID:             "wh-sentry",
				Name:           "sentry-alerts",
				URL:            fmt.Sprintf("https://hooks.repose.run/%s/sentry", g.localSlug),
				TargetPort:     9227,
				AllowStart:     true,
				LastDeliveryAt: now.Add(-26 * time.Minute).Format(time.RFC3339),
				LastStatus:     200,
			},
			{
				ID:             "wh-gh-ci",
				Name:           "github-ci-failure",
				URL:            fmt.Sprintf("https://hooks.repose.run/%s/ci", g.localSlug),
				TargetPort:     9227,
				AllowStart:     false,
				LastDeliveryAt: now.Add(-3 * time.Hour).Format(time.RFC3339),
				LastStatus:     200,
			},
		}

		lastSentryRun := TriggerRun{
			ID:          "run-sentry-01",
			TriggerID:   demoTriggerSentryTriage,
			TriggerName: "sentry-regression-triage",
			Status:      "ok",
			StartedAt:   now.Add(-26 * time.Minute).Format(time.RFC3339),
			DurationMs:  14200,
		}
		st.triggers = []TriggerDef{
			{
				ID:      demoTriggerSentryTriage,
				Name:    "sentry-regression-triage",
				Kind:    "webhook",
				Spec:    "POST /hooks/sentry",
				Agent:   AgentClaude,
				Enabled: true,
				LastRun: &lastSentryRun,
			},
			{
				ID:      demoTriggerNightlyAudit,
				Name:    "nightly-dep-audit",
				Kind:    "schedule",
				Spec:    "daily 03:00 UTC",
				Agent:   AgentCodex,
				Enabled: true,
			},
		}
		st.triggerRuns = []TriggerRun{lastSentryRun}

		st.snapshots = []Snapshot{
			{
				ID:        "snap-pre-workspace",
				Label:     "pre-workspace-refactor",
				Kind:      "manual",
				SizeMB:    412.5,
				CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
			},
			{
				ID:        "snap-auto-0300",
				Label:     "daily-auto-0300",
				Kind:      "auto",
				SizeMB:    398.2,
				CreatedAt: now.Add(-14 * time.Hour).Format(time.RFC3339),
			},
		}
	}

	g.machines[g.localSlug] = st
}

func (g *GovernanceManager) initDemoMachines() {
	now := time.Now().UTC()

	stripeRun := TriggerRun{
		ID:          "run-stripe-409",
		TriggerID:   demoTriggerStripeDispute,
		TriggerName: "stripe-dispute-triage",
		Status:      "ok",
		StartedAt:   now.Add(-46 * time.Minute).Format(time.RFC3339),
		DurationMs:  19400,
		WakeMs:      1840,
		ThreadID:    "thr-stripe-dispute",
	}

	g.machines["billing-api"] = &machineGovState{
		connectors: []ConnectorGrant{
			{
				ID:              "conn-billing-github",
				Connector:       "github",
				Kind:            "github",
				Health:          "ok",
				Status:          "live",
				Scope:           "repo:write",
				AvailableScopes: defaultScopesForKind("github"),
				ExpiresAt:       now.Add(44 * time.Minute).Format(time.RFC3339),
			},
			{
				ID:              "conn-billing-aws",
				Connector:       "aws",
				Kind:            "aws",
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind("aws"),
			},
			{
				ID:              "conn-billing-grafana",
				Connector:       "grafana",
				Kind:            "grafana",
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind("grafana"),
			},
		},
		approvals: []PendingApproval{},
		mcpServers: []MCPServerStatus{
			{Name: "github", Status: "ready", Connector: "github", Agents: []AgentKind{AgentClaude, AgentCodex}},
			{Name: "aws", Status: "needs_grant", Connector: "aws", Agents: []AgentKind{AgentClaude}},
			{Name: "grafana", Status: "needs_grant", Connector: "grafana", Agents: []AgentKind{AgentClaude}},
		},
		webhooks: []WebhookRoute{
			{
				ID:             "wh-stripe",
				Name:           "stripe-events",
				URL:            "https://hooks.repose.run/billing-api/stripe",
				TargetPort:     8080,
				AllowStart:     true,
				LastDeliveryAt: now.Add(-46 * time.Minute).Format(time.RFC3339),
				LastStatus:     200,
			},
		},
		triggers: []TriggerDef{
			{
				ID:      demoTriggerStripeDispute,
				Name:    "stripe-dispute-triage",
				Kind:    "webhook",
				Spec:    "POST /hooks/stripe",
				Agent:   AgentClaude,
				Enabled: true,
				LastRun: &stripeRun,
			},
		},
		triggerRuns: []TriggerRun{stripeRun},
		snapshots: []Snapshot{
			{
				ID:        "snap-billing-base",
				Label:     "pre-stripe-v2",
				Kind:      "manual",
				SizeMB:    284.0,
				CreatedAt: now.Add(-5 * time.Hour).Format(time.RFC3339),
			},
		},
	}

	sloRun := TriggerRun{
		ID:          "run-slo-88",
		TriggerID:   demoTriggerSLOBurn,
		TriggerName: "slo-burn-check",
		Status:      "ok",
		StartedAt:   now.Add(-15 * time.Minute).Format(time.RFC3339),
		DurationMs:  6200,
		ThreadID:    "thr-monitor-slo",
	}

	g.machines["prod-monitor"] = &machineGovState{
		connectors: []ConnectorGrant{
			{
				ID:              "conn-mon-grafana",
				Connector:       "grafana",
				Kind:            "grafana",
				Health:          "ok",
				Status:          "live",
				Scope:           "read",
				AvailableScopes: defaultScopesForKind("grafana"),
				ExpiresAt:       now.Add(2 * time.Hour).Format(time.RFC3339),
			},
			{
				ID:              "conn-mon-aws",
				Connector:       "aws",
				Kind:            "aws",
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind("aws"),
			},
		},
		approvals: []PendingApproval{},
		mcpServers: []MCPServerStatus{
			{Name: "grafana", Status: "ready", Connector: "grafana", Agents: []AgentKind{AgentClaude}},
			{Name: "aws", Status: "needs_grant", Connector: "aws", Agents: []AgentKind{AgentClaude}},
		},
		webhooks: []WebhookRoute{},
		triggers: []TriggerDef{
			{
				ID:      demoTriggerSLOBurn,
				Name:    "slo-burn-check",
				Kind:    "schedule",
				Spec:    "every 15m",
				Agent:   AgentClaude,
				Enabled: true,
				LastRun: &sloRun,
			},
		},
		triggerRuns: []TriggerRun{sloRun},
		snapshots: []Snapshot{
			{
				ID:        "snap-mon-auto",
				Label:     "daily-auto-0300",
				Kind:      "auto",
				SizeMB:    142.4,
				CreatedAt: now.Add(-14 * time.Hour).Format(time.RFC3339),
			},
		},
	}
}

// EnsureMachine initializes clean governance state for a newly created machine.
func (g *GovernanceManager) EnsureMachine(machine string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.machines[machine]; exists {
		return
	}
	now := time.Now().UTC()
	g.machines[machine] = &machineGovState{
		connectors: []ConnectorGrant{
			{
				ID:              "conn-" + machine + "-github",
				Connector:       "github",
				Kind:            "github",
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind("github"),
			},
			{
				ID:              "conn-" + machine + "-aws",
				Connector:       "aws",
				Kind:            "aws",
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind("aws"),
			},
			{
				ID:              "conn-" + machine + "-grafana",
				Connector:       "grafana",
				Kind:            "grafana",
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind("grafana"),
			},
		},
		approvals: []PendingApproval{},
		mcpServers: []MCPServerStatus{
			{Name: "github", Status: "needs_grant", Connector: "github", Agents: []AgentKind{AgentClaude, AgentCodex}},
			{Name: "aws", Status: "needs_grant", Connector: "aws", Agents: []AgentKind{AgentClaude}},
			{Name: "grafana", Status: "needs_grant", Connector: "grafana", Agents: []AgentKind{AgentClaude}},
		},
		webhooks:    []WebhookRoute{},
		triggers:    []TriggerDef{},
		triggerRuns: []TriggerRun{},
		snapshots: []Snapshot{
			{
				ID:        "snap-" + shortRandHex(4),
				Label:     "initial-base",
				Kind:      "auto",
				SizeMB:    120.0,
				CreatedAt: now.Format(time.RFC3339),
			},
		},
	}
	if persisted, ok := g.persistedTriggers[machine]; ok {
		applyTriggersToStateLocked(g.machines[machine], persisted)
	}
}

// RefreshLocal re-reads live local MCP/connector health without clobbering user grants or snapshots.
func (g *GovernanceManager) RefreshLocal(ctx context.Context) {
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	freshConns, freshMCP := readRealLocalMCP(rctx)
	if len(freshConns) == 0 && len(freshMCP) == 0 {
		return
	}
	g.mu.Lock()
	st, ok := g.machines[g.localSlug]
	if !ok {
		g.mu.Unlock()
		return
	}
	byName := make(map[string]ConnectorGrant, len(freshConns))
	for _, c := range freshConns {
		byName[c.Connector] = c
	}
	for i := range st.connectors {
		if fc, exists := byName[st.connectors[i].Connector]; exists {
			st.connectors[i].Health = fc.Health
		}
	}
	if len(freshMCP) > 0 {
		st.mcpServers = freshMCP
		syncMCPWithConnectors(st.mcpServers, st.connectors)
	}
	g.mu.Unlock()
}

func (g *GovernanceManager) Get(machine string) MachineGovernance {
	g.mu.RLock()
	st, ok := g.machines[machine]
	var gov MachineGovernance
	if !ok {
		gov = MachineGovernance{
			Machine:          machine,
			Connectors:       []ConnectorGrant{},
			PendingApprovals: []PendingApproval{},
			MCPServers:       []MCPServerStatus{},
			Webhooks:         []WebhookRoute{},
			Triggers:         []TriggerDef{},
			TriggerRuns:      []TriggerRun{},
			Snapshots:        []Snapshot{},
		}
	} else {
		gov = cloneGovernance(machine, st)
	}
	g.mu.RUnlock()
	gov.NotifyChannelsConfigured = g.channelsConfigured()
	g.mergePendingToolApprovals(machine, &gov)
	return normalizeGovernance(gov)
}

func (g *GovernanceManager) PendingApprovalCounts() map[string]int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	counts := make(map[string]int, len(g.machines))
	for slug, st := range g.machines {
		n := 0
		for _, a := range st.approvals {
			if a.Status == "pending" {
				n++
			}
		}
		counts[slug] = n
	}
	return counts
}

// AllPendingApprovals returns all pending approvals across every machine in the fleet.
func (g *GovernanceManager) AllPendingApprovals() []PendingApproval {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []PendingApproval
	for _, st := range g.machines {
		for _, a := range st.approvals {
			if a.Status == "pending" {
				out = append(out, clonePendingApproval(a))
			}
		}
	}
	return out
}

func (g *GovernanceManager) ApprovalsForThread(machine, threadID string) []PendingApproval {
	g.mu.RLock()
	defer g.mu.RUnlock()
	st, ok := g.machines[machine]
	if !ok {
		return []PendingApproval{}
	}
	out := []PendingApproval{}
	for _, a := range st.approvals {
		if a.ThreadID == threadID {
			out = append(out, clonePendingApproval(a))
		}
	}
	return out
}

func (g *GovernanceManager) DecideApproval(machine, approvalID string, req ApprovalDecisionRequest) (ApprovalDecisionResponse, error) {
	switch req.Decision {
	case "grant", "deny", "answer", "dismiss":
	default:
		return ApprovalDecisionResponse{}, errors.New("decision must be grant, deny, answer, or dismiss")
	}

	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return ApprovalDecisionResponse{}, fmt.Errorf("unknown machine %q", machine)
	}
	idx := -1
	for i := range st.approvals {
		if st.approvals[i].ID == approvalID {
			idx = i
			break
		}
	}
	if idx < 0 {
		g.mu.Unlock()
		return ApprovalDecisionResponse{}, fmt.Errorf("approval %q not found", approvalID)
	}

	ap := &st.approvals[idx]
	if ap.Status != "pending" {
		status := ap.Status
		g.mu.Unlock()
		return ApprovalDecisionResponse{}, fmt.Errorf("approval %q is already %s", approvalID, status)
	}
	if req.Decision == "answer" && ap.Kind != "question" {
		g.mu.Unlock()
		return ApprovalDecisionResponse{}, errors.New("answer decision is only valid for question approvals")
	}
	if req.Decision == "grant" && (ap.Kind == "question" || ap.Kind == "secret") {
		g.mu.Unlock()
		return ApprovalDecisionResponse{}, errors.New("grant decision is not valid for question or secret prompts")
	}
	if req.Decision == "answer" {
		trimmed := strings.TrimSpace(req.Answer)
		if trimmed == "" {
			g.mu.Unlock()
			return ApprovalDecisionResponse{}, errors.New("answer is required")
		}
		if len(ap.Options) > 0 {
			matched := false
			for _, opt := range ap.Options {
				if opt == trimmed {
					matched = true
					break
				}
			}
			if !matched {
				g.mu.Unlock()
				return ApprovalDecisionResponse{}, errors.New("answer must be one of the options")
			}
		}
		ap.Answer = trimmed
		ap.Status = "granted"
	} else if req.Decision == "grant" {
		ap.Status = "granted"
	} else {
		ap.Status = "denied"
	}
	if ap.Kind == "connector_grant" {
		if req.Scope != "" {
			ap.Scope = req.Scope
		}
		if req.DurationS > 0 {
			ap.DurationS = req.DurationS
		}
	}

	var granted *ConnectorGrant
	if ap.Kind == "connector_grant" && ap.Connector != "" {
		dur := ap.DurationS
		if dur <= 0 {
			dur = 14400
		}
		for i := range st.connectors {
			if st.connectors[i].Connector == ap.Connector {
				if req.Decision == "grant" {
					st.connectors[i].Status = "live"
					st.connectors[i].Scope = fallbackStr(ap.Scope, "read-only")
					st.connectors[i].ExpiresAt = time.Now().UTC().Add(time.Duration(dur) * time.Second).Format(time.RFC3339)
				} else {
					st.connectors[i].Status = "none"
					st.connectors[i].Scope = ""
					st.connectors[i].ExpiresAt = ""
				}
				cp := normalizeConnectorGrant(st.connectors[i])
				cp.AvailableScopes = cloneSlice(cp.AvailableScopes)
				granted = &cp
				break
			}
		}
		syncMCPWithConnectors(st.mcpServers, st.connectors)
	}

	apCopy := *ap
	apCopy.Options = cloneSlice(ap.Options)
	govCopy := cloneGovernance(machine, st)
	cb := g.onApprovalDecided
	g.mu.Unlock()

	if g.broker != nil {
		g.broker.Publish(WorkspaceEvent{
			Type:     "approval.updated",
			Machine:  machine,
			ThreadID: apCopy.ThreadID,
			Payload:  apCopy,
		})
		g.publishGovernance(machine, govCopy)
		g.broker.Publish(WorkspaceEvent{
			Type: "fleet.updated",
		})
	}

	if cb != nil {
		cb(apCopy, granted)
	}

	return normalizeApprovalDecision(ApprovalDecisionResponse{
		Approval: apCopy,
		Grant:    granted,
	}), nil
}

func (g *GovernanceManager) GrantConnector(machine string, req GrantConnectorRequest) (ConnectorGrant, error) {
	if strings.TrimSpace(req.Connector) == "" {
		return ConnectorGrant{}, errors.New("connector required")
	}
	dur := req.DurationS
	if dur <= 0 {
		dur = 3600
	}
	if dur > 86400 {
		dur = 86400
	}

	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return ConnectorGrant{}, fmt.Errorf("unknown machine %q", machine)
	}

	var updated ConnectorGrant
	found := false
	exp := time.Now().UTC().Add(time.Duration(dur) * time.Second).Format(time.RFC3339)
	for i := range st.connectors {
		if st.connectors[i].Connector == req.Connector || st.connectors[i].ID == req.Connector {
			st.connectors[i].Status = "live"
			st.connectors[i].Scope = fallbackStr(req.Scope, firstScopeName(st.connectors[i].AvailableScopes))
			st.connectors[i].ExpiresAt = exp
			updated = normalizeConnectorGrant(st.connectors[i])
			updated.AvailableScopes = cloneSlice(updated.AvailableScopes)
			found = true
			break
		}
	}
	if !found {
		g.mu.Unlock()
		return ConnectorGrant{}, fmt.Errorf("connector %q not found", req.Connector)
	}

	// Resolve any pending approvals for this connector.
	var resolved []PendingApproval
	for i := range st.approvals {
		if st.approvals[i].Status == "pending" && st.approvals[i].Connector == updated.Connector {
			st.approvals[i].Status = "granted"
			st.approvals[i].Scope = updated.Scope
			resolved = append(resolved, st.approvals[i])
		}
	}
	syncMCPWithConnectors(st.mcpServers, st.connectors)
	govCopy := cloneGovernance(machine, st)
	cb := g.onApprovalDecided
	g.mu.Unlock()

	if g.broker != nil {
		for _, ap := range resolved {
			g.broker.Publish(WorkspaceEvent{
				Type:     "approval.updated",
				Machine:  machine,
				ThreadID: ap.ThreadID,
				Payload:  ap,
			})
		}
		g.publishGovernance(machine, govCopy)
		g.broker.Publish(WorkspaceEvent{Type: "fleet.updated"})
	}
	if cb != nil {
		for _, ap := range resolved {
			cp := updated
			cb(ap, &cp)
		}
	}

	return updated, nil
}

func (g *GovernanceManager) RevokeGrant(machine, grantID string) error {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return fmt.Errorf("unknown machine %q", machine)
	}

	found := false
	for i := range st.connectors {
		if st.connectors[i].ID == grantID || st.connectors[i].Connector == grantID {
			st.connectors[i].Status = "none"
			st.connectors[i].Scope = ""
			st.connectors[i].ExpiresAt = ""
			found = true
			break
		}
	}
	if !found {
		g.mu.Unlock()
		return fmt.Errorf("grant %q not found", grantID)
	}
	syncMCPWithConnectors(st.mcpServers, st.connectors)
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return nil
}

// ExpireGrants checks for expired live connector grants and transitions them back to none.
func (g *GovernanceManager) ExpireGrants(now time.Time) {
	g.mu.Lock()
	var changed []MachineGovernance
	for slug, st := range g.machines {
		dirty := false
		for i := range st.connectors {
			c := &st.connectors[i]
			if c.Status == "live" && c.ExpiresAt != "" {
				if exp, err := time.Parse(time.RFC3339, c.ExpiresAt); err == nil && !exp.After(now) {
					c.Status = "none"
					c.Scope = ""
					c.ExpiresAt = ""
					dirty = true
				}
			}
		}
		if dirty {
			syncMCPWithConnectors(st.mcpServers, st.connectors)
			changed = append(changed, cloneGovernance(slug, st))
		}
	}
	g.mu.Unlock()

	for _, gov := range changed {
		g.publishGovernance(gov.Machine, gov)
	}
}

func (g *GovernanceManager) FindTrigger(machine, triggerID string) (TriggerDef, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	st, ok := g.machines[machine]
	if !ok {
		return TriggerDef{}, false
	}
	for _, t := range st.triggers {
		if t.ID == triggerID {
			if t.LastRun != nil {
				r := *t.LastRun
				t.LastRun = &r
			}
			return t, true
		}
	}
	return TriggerDef{}, false
}

const (
	maxTriggersPerMachine = 64
	maxTriggerNameLen     = 80
	maxTriggerSpecLen     = 80
	maxTriggerPromptBytes = 16 << 10
)

// CreateTrigger validates and registers a scheduled trigger on machine and
// publishes a governance.updated event.
func (g *GovernanceManager) CreateTrigger(machine, name, spec, agent, prompt string) (TriggerDef, error) {
	name = strings.TrimSpace(name)
	spec = strings.TrimSpace(spec)
	prompt = strings.TrimSpace(prompt)

	if err := validateTriggerName(name); err != nil {
		return TriggerDef{}, err
	}
	if err := validateScheduleSpec(spec); err != nil {
		return TriggerDef{}, err
	}
	agentKind := matchAgentKind(agent)
	if agentKind == "" {
		return TriggerDef{}, fmt.Errorf("unsupported agent %q", strings.TrimSpace(agent))
	}
	if prompt == "" {
		return TriggerDef{}, errors.New("trigger prompt is required")
	}
	if len(prompt) > maxTriggerPromptBytes {
		return TriggerDef{}, errors.New("trigger prompt exceeds maximum length")
	}

	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return TriggerDef{}, fmt.Errorf("unknown machine %q", machine)
	}
	if len(st.triggers) >= maxTriggersPerMachine {
		g.mu.Unlock()
		return TriggerDef{}, fmt.Errorf("machine %q reached maximum trigger limit (%d)", machine, maxTriggersPerMachine)
	}

	trg := TriggerDef{
		ID:      "trg-" + shortRandHex(4),
		Name:    name,
		Kind:    "schedule",
		Spec:    spec,
		Agent:   agentKind,
		Prompt:  prompt,
		Enabled: true,
	}
	st.triggers = append(st.triggers, trg)
	if st.triggerPrompts == nil {
		st.triggerPrompts = make(map[string]string)
	}
	st.triggerPrompts[trg.ID] = prompt
	g.savePersistedTriggersLocked()
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return trg, nil
}

// UpdateTrigger updates a trigger's enabled flag, name, and/or schedule spec
// and publishes a governance.updated event.
func (g *GovernanceManager) UpdateTrigger(machine, triggerID string, enabled *bool, name, spec *string) (TriggerDef, error) {
	return g.UpdateTriggerFields(machine, triggerID, UpdateTriggerRequest{
		Enabled: enabled,
		Name:    name,
		Spec:    spec,
	})
}

// UpdateTriggerFields applies a partial UpdateTriggerRequest to triggerID on machine.
func (g *GovernanceManager) UpdateTriggerFields(machine, triggerID string, req UpdateTriggerRequest) (TriggerDef, error) {
	var cleanName string
	if req.Name != nil {
		cleanName = strings.TrimSpace(*req.Name)
		if err := validateTriggerName(cleanName); err != nil {
			return TriggerDef{}, err
		}
	}
	var cleanSpec string
	if req.Spec != nil {
		cleanSpec = strings.TrimSpace(*req.Spec)
		if cleanSpec == "" || len(cleanSpec) > maxTriggerSpecLen {
			return TriggerDef{}, errors.New("invalid trigger schedule")
		}
	}
	var cleanAgent AgentKind
	if req.Agent != nil {
		cleanAgent = matchAgentKind(string(*req.Agent))
		if cleanAgent == "" {
			return TriggerDef{}, fmt.Errorf("unsupported agent %q", strings.TrimSpace(string(*req.Agent)))
		}
	}
	var cleanPrompt string
	if req.Prompt != nil {
		cleanPrompt = strings.TrimSpace(*req.Prompt)
		if cleanPrompt == "" {
			return TriggerDef{}, errors.New("trigger prompt is required")
		}
		if len(cleanPrompt) > maxTriggerPromptBytes {
			return TriggerDef{}, errors.New("trigger prompt exceeds maximum length")
		}
	}

	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return TriggerDef{}, fmt.Errorf("unknown machine %q", machine)
	}

	idx := -1
	for i := range st.triggers {
		if st.triggers[i].ID == triggerID {
			idx = i
			break
		}
	}
	if idx < 0 {
		g.mu.Unlock()
		return TriggerDef{}, fmt.Errorf("trigger %q not found", triggerID)
	}

	if req.Spec != nil && st.triggers[idx].Kind == "schedule" {
		if err := validateScheduleSpec(cleanSpec); err != nil {
			g.mu.Unlock()
			return TriggerDef{}, err
		}
	}

	if req.Enabled != nil {
		st.triggers[idx].Enabled = *req.Enabled
	}
	if req.Name != nil {
		st.triggers[idx].Name = cleanName
	}
	if req.Spec != nil {
		st.triggers[idx].Spec = cleanSpec
	}
	if req.Agent != nil {
		st.triggers[idx].Agent = cleanAgent
	}
	if req.Model != nil {
		st.triggers[idx].Model = strings.TrimSpace(*req.Model)
	}
	if req.Prompt != nil {
		st.triggers[idx].Prompt = cleanPrompt
		if st.triggerPrompts == nil {
			st.triggerPrompts = make(map[string]string)
		}
		st.triggerPrompts[triggerID] = cleanPrompt
	}

	updated := st.triggers[idx]
	if updated.LastRun != nil {
		r := *updated.LastRun
		updated.LastRun = &r
	}
	g.savePersistedTriggersLocked()
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return updated, nil
}

// DeleteTrigger removes triggerID from machine and publishes governance.updated.
func (g *GovernanceManager) DeleteTrigger(machine, triggerID string) error {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return fmt.Errorf("unknown machine %q", machine)
	}

	idx := -1
	for i := range st.triggers {
		if st.triggers[i].ID == triggerID {
			idx = i
			break
		}
	}
	if idx < 0 {
		g.mu.Unlock()
		return fmt.Errorf("trigger %q not found", triggerID)
	}

	st.triggers = append(st.triggers[:idx], st.triggers[idx+1:]...)
	if st.triggerPrompts != nil {
		delete(st.triggerPrompts, triggerID)
	}
	delete(g.lastFiredMinute, machine+"\x00"+triggerID)
	g.savePersistedTriggersLocked()
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return nil
}

// TriggerPrompt returns the stored prompt for triggerID on machine, if any.
func (g *GovernanceManager) TriggerPrompt(machine, triggerID string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	st, ok := g.machines[machine]
	if !ok || st.triggerPrompts == nil {
		return ""
	}
	return st.triggerPrompts[triggerID]
}

// SetNotifyWhenAwayQuiet synchronizes initial persisted preferences into governance
// without broadcasting an SSE event.
func (g *GovernanceManager) SetNotifyWhenAwayQuiet(machine string, enabled bool) {
	g.mu.Lock()
	if st, ok := g.machines[machine]; ok {
		st.notifyWhenAway = enabled
	}
	g.mu.Unlock()
}

// GetPreferences returns the stored workspace preferences for machine.
func (g *GovernanceManager) GetPreferences(machine string) MachinePreferences {
	g.mu.RLock()
	st, ok := g.machines[machine]
	notify := false
	if ok {
		notify = st.notifyWhenAway
	}
	g.mu.RUnlock()
	return MachinePreferences{
		NotifyWhenAway:           notify,
		NotifyChannelsConfigured: g.channelsConfigured(),
	}
}

// SetPreferences updates per-machine preferences and publishes governance.updated.
func (g *GovernanceManager) SetPreferences(machine string, prefs MachinePreferences) (MachinePreferences, error) {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return MachinePreferences{}, fmt.Errorf("unknown machine %q", machine)
	}
	st.notifyWhenAway = prefs.NotifyWhenAway
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return MachinePreferences{
		NotifyWhenAway:           prefs.NotifyWhenAway,
		NotifyChannelsConfigured: g.channelsConfigured(),
	}, nil
}

var (
	humanEverySpecRe = regexp.MustCompile(`^every\s+([1-9][0-9]*)([mh])$`)
	humanDailySpecRe = regexp.MustCompile(`^daily(?:\s+([01]?[0-9]|2[0-3]):([0-5][0-9])(?:\s+(utc))?)?$`)
	onCalEveryMinRe  = regexp.MustCompile(`^\*:([0-5]?[0-9])/([1-9][0-9]*)$`)
	onCalClockRe     = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])(?::([0-5][0-9]))?$`)
)

type scheduleMatcher struct {
	everyMinutes int
	everyHours   int

	isCron bool
	mins   [60]bool
	hours  [24]bool
	doms   [32]bool // 1..31
	months [13]bool // 1..12
	dows   [7]bool  // 0=Sun..6=Sat
	domAny bool
	dowAny bool
}

func (m scheduleMatcher) matchesMinute(t time.Time) bool {
	u := t.UTC().Truncate(time.Minute)
	if m.everyMinutes > 0 {
		return (u.Unix()/60)%int64(m.everyMinutes) == 0
	}
	if m.everyHours > 0 {
		return u.Minute() == 0 && (u.Unix()/3600)%int64(m.everyHours) == 0
	}
	if !m.isCron {
		return false
	}
	if !m.mins[u.Minute()] || !m.hours[u.Hour()] || !m.months[int(u.Month())] {
		return false
	}
	domMatch := m.doms[u.Day()]
	dowMatch := m.dows[int(u.Weekday())]
	if !m.domAny && !m.dowAny {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

func validateTriggerName(name string) error {
	if name == "" {
		return errors.New("trigger name is required")
	}
	if len(name) > maxTriggerNameLen {
		return fmt.Errorf("trigger name must be at most %d characters", maxTriggerNameLen)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("trigger name contains invalid control characters")
		}
	}
	return nil
}

func validateScheduleSpec(spec string) error {
	_, err := parseScheduleSpec(spec)
	return err
}

func parseScheduleSpec(spec string) (scheduleMatcher, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return scheduleMatcher{}, errors.New("schedule spec is required")
	}
	if len(spec) > maxTriggerSpecLen {
		return scheduleMatcher{}, fmt.Errorf("schedule spec must be at most %d characters", maxTriggerSpecLen)
	}
	for _, r := range spec {
		if r < 0x20 || r == 0x7f {
			return scheduleMatcher{}, errors.New("schedule spec contains invalid control characters")
		}
	}
	if strings.ContainsAny(spec, ";|&`$()<>\\\"'") {
		return scheduleMatcher{}, errors.New("schedule spec contains disallowed characters")
	}

	lower := strings.ToLower(spec)
	switch lower {
	case "hourly":
		return parseCronFields([]string{"0", "*", "*", "*", "*"})
	case "daily":
		return parseCronFields([]string{"0", "0", "*", "*", "*"})
	case "weekly":
		return parseCronFields([]string{"0", "0", "*", "*", "1"})
	case "monthly":
		return parseCronFields([]string{"0", "0", "1", "*", "*"})
	}

	if m := humanEverySpecRe.FindStringSubmatch(lower); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			return scheduleMatcher{}, fmt.Errorf("invalid schedule spec %q", spec)
		}
		if m[2] == "m" {
			if n > 1440 {
				return scheduleMatcher{}, fmt.Errorf("invalid schedule spec %q", spec)
			}
			return scheduleMatcher{everyMinutes: n}, nil
		}
		if n > 168 {
			return scheduleMatcher{}, fmt.Errorf("invalid schedule spec %q", spec)
		}
		return scheduleMatcher{everyHours: n}, nil
	}

	if m := humanDailySpecRe.FindStringSubmatch(lower); m != nil {
		if m[1] == "" {
			return parseCronFields([]string{"0", "0", "*", "*", "*"})
		}
		return parseCronFields([]string{m[2], m[1], "*", "*", "*"})
	}

	// Standard 5-field cron expression (e.g. "0 9 * * 1-5" or "*/15 * * * *").
	fields := strings.Fields(spec)
	if len(fields) == 5 {
		if sched, err := parseCronFields(fields); err == nil {
			return sched, nil
		}
		return scheduleMatcher{}, fmt.Errorf("invalid schedule spec %q", spec)
	}

	// Strict systemd OnCalendar expressions:
	//   - "*:0/15" or "*:M/N"
	//   - "*-*-* HH:MM" or "*-*-* HH:MM:SS"
	//   - "Mon..Fri 09:00", "Mon,Wed,Fri 08:30:00", "Sun 00:00"
	if sched, ok := parseSystemdOnCalendar(spec); ok {
		return sched, nil
	}

	return scheduleMatcher{}, fmt.Errorf("invalid schedule spec %q", spec)
}

func parseCronFields(fields []string) (scheduleMatcher, error) {
	if len(fields) != 5 {
		return scheduleMatcher{}, errors.New("cron requires 5 fields")
	}
	var m scheduleMatcher
	m.isCron = true

	mins, _, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return scheduleMatcher{}, err
	}
	for v := range mins {
		m.mins[v] = true
	}

	hours, _, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return scheduleMatcher{}, err
	}
	for v := range hours {
		m.hours[v] = true
	}

	doms, domAny, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return scheduleMatcher{}, err
	}
	m.domAny = domAny
	for v := range doms {
		m.doms[v] = true
	}

	months, _, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return scheduleMatcher{}, err
	}
	for v := range months {
		m.months[v] = true
	}

	dows, dowAny, err := parseCronField(fields[4], 0, 7, true)
	if err != nil {
		return scheduleMatcher{}, err
	}
	m.dowAny = dowAny
	for v := range dows {
		m.dows[v%7] = true
	}
	return m, nil
}

func parseCronField(field string, minVal, maxVal int, isDOW bool) (map[int]bool, bool, error) {
	if field == "" {
		return nil, false, errors.New("empty cron field")
	}
	isWildcard := field == "*"
	out := make(map[int]bool)
	parts := strings.Split(field, ",")
	for _, part := range parts {
		if part == "" {
			return nil, false, fmt.Errorf("invalid cron segment in %q", field)
		}
		rangePart := part
		step := 1
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 || pieces[0] == "" || pieces[1] == "" {
				return nil, false, fmt.Errorf("invalid cron step in %q", part)
			}
			rangePart = pieces[0]
			s, err := parseStrictUint(pieces[1])
			if err != nil || s < 1 || s > (maxVal-minVal+1) {
				return nil, false, fmt.Errorf("invalid cron step %q", pieces[1])
			}
			step = s
		}

		var start, end int
		switch {
		case rangePart == "*":
			start, end = minVal, maxVal
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 || bounds[0] == "" || bounds[1] == "" {
				return nil, false, fmt.Errorf("invalid cron range %q", rangePart)
			}
			a, err1 := parseStrictUint(bounds[0])
			b, err2 := parseStrictUint(bounds[1])
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return nil, false, fmt.Errorf("cron range out of bounds %q", rangePart)
			}
			start, end = a, b
		default:
			v, err := parseStrictUint(rangePart)
			if err != nil || v < minVal || v > maxVal {
				return nil, false, fmt.Errorf("cron value out of bounds %q", rangePart)
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			if isDOW && v == 7 {
				out[0] = true
			} else {
				out[v] = true
			}
		}
	}
	if len(out) == 0 {
		return nil, false, fmt.Errorf("empty cron values in %q", field)
	}
	return out, isWildcard, nil
}

func parseStrictUint(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty integer")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errors.New("non-digit")
		}
	}
	return strconv.Atoi(s)
}

func parseSystemdOnCalendar(spec string) (scheduleMatcher, bool) {
	fields := strings.Fields(spec)
	if len(fields) == 1 {
		if m := onCalEveryMinRe.FindStringSubmatch(fields[0]); m != nil {
			startMin, err1 := strconv.Atoi(m[1])
			stepMin, err2 := strconv.Atoi(m[2])
			if err1 != nil || err2 != nil || startMin < 0 || startMin > 59 || stepMin < 1 || stepMin > 59 {
				return scheduleMatcher{}, false
			}
			var sched scheduleMatcher
			sched.isCron = true
			sched.domAny = true
			sched.dowAny = true
			for v := startMin; v <= 59; v += stepMin {
				sched.mins[v] = true
			}
			for h := 0; h < 24; h++ {
				sched.hours[h] = true
			}
			for d := 1; d <= 31; d++ {
				sched.doms[d] = true
			}
			for mo := 1; mo <= 12; mo++ {
				sched.months[mo] = true
			}
			for w := 0; w < 7; w++ {
				sched.dows[w] = true
			}
			return sched, true
		}
		return scheduleMatcher{}, false
	}

	if len(fields) != 2 {
		return scheduleMatcher{}, false
	}
	clock := onCalClockRe.FindStringSubmatch(fields[1])
	if clock == nil {
		return scheduleMatcher{}, false
	}
	hh, _ := strconv.Atoi(clock[1])
	mm, _ := strconv.Atoi(clock[2])

	var sched scheduleMatcher
	sched.isCron = true
	sched.mins[mm] = true
	sched.hours[hh] = true
	for d := 1; d <= 31; d++ {
		sched.doms[d] = true
	}
	for mo := 1; mo <= 12; mo++ {
		sched.months[mo] = true
	}
	sched.domAny = true

	if fields[0] == "*-*-*" {
		sched.dowAny = true
		for w := 0; w < 7; w++ {
			sched.dows[w] = true
		}
		return sched, true
	}

	days, ok := parseSystemdWeekdays(fields[0])
	if !ok {
		return scheduleMatcher{}, false
	}
	sched.dowAny = false
	for _, w := range days {
		sched.dows[w] = true
	}
	return sched, true
}

func parseSystemdWeekdays(spec string) ([]int, bool) {
	if spec == "" {
		return nil, false
	}
	var out []int
	seen := [7]bool{}
	for _, part := range strings.Split(spec, ",") {
		if part == "" {
			return nil, false
		}
		if strings.Contains(part, "..") {
			bounds := strings.Split(part, "..")
			if len(bounds) != 2 {
				return nil, false
			}
			start, ok1 := parseWeekdayToken(bounds[0])
			end, ok2 := parseWeekdayToken(bounds[1])
			if !ok1 || !ok2 {
				return nil, false
			}
			for cur := start; ; cur = (cur + 1) % 7 {
				if !seen[cur] {
					seen[cur] = true
					out = append(out, cur)
				}
				if cur == end {
					break
				}
			}
		} else {
			d, ok := parseWeekdayToken(part)
			if !ok {
				return nil, false
			}
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out, len(out) > 0
}

func parseWeekdayToken(tok string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "sun":
		return 0, true
	case "mon":
		return 1, true
	case "tue":
		return 2, true
	case "wed":
		return 3, true
	case "thu":
		return 4, true
	case "fri":
		return 5, true
	case "sat":
		return 6, true
	default:
		return 0, false
	}
}

// ClaimDueScheduledTriggers evaluates all enabled schedule triggers across the
// fleet for scheduled minutes strictly after since (and each trigger's LastRun)
// up to now, marking each matched minute so a trigger fires at most once per
// scheduled window.
func (g *GovernanceManager) ClaimDueScheduledTriggers(since, now time.Time) []DueTrigger {
	nowMin := now.UTC().Truncate(time.Minute)
	sinceMin := since.UTC().Truncate(time.Minute)
	if !nowMin.After(sinceMin) {
		return nil
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	var due []DueTrigger
	for machine, st := range g.machines {
		for _, t := range st.triggers {
			if t.Kind != "schedule" || !t.Enabled {
				continue
			}
			if t.LastRun != nil && t.LastRun.Status == "running" {
				continue
			}
			sched, err := parseScheduleSpec(t.Spec)
			if err != nil {
				continue
			}
			afterMin := sinceMin
			if t.LastRun != nil && t.LastRun.StartedAt != "" {
				if lt, perr := time.Parse(time.RFC3339, t.LastRun.StartedAt); perr == nil {
					lmin := lt.UTC().Truncate(time.Minute)
					if lmin.After(afterMin) {
						afterMin = lmin
					}
				}
			}
			fireKey := machine + "\x00" + t.ID
			if prev, ok := g.lastFiredMinute[fireKey]; ok && prev.After(afterMin) {
				afterMin = prev
			}
			if !nowMin.After(afterMin) {
				continue
			}

			// Bound scan window to 15 minutes so a long pause cannot cause unbounded iteration.
			earliest := afterMin.Add(time.Minute)
			floor := nowMin.Add(-14 * time.Minute)
			if earliest.Before(floor) {
				earliest = floor
			}

			matched := false
			var matchedMin time.Time
			for cand := nowMin; !cand.Before(earliest); cand = cand.Add(-time.Minute) {
				if sched.matchesMinute(cand) {
					matched = true
					matchedMin = cand
					break
				}
			}
			if matched {
				g.lastFiredMinute[fireKey] = matchedMin
				cp := t
				if cp.LastRun != nil {
					r := *cp.LastRun
					cp.LastRun = &r
				}
				due = append(due, DueTrigger{Machine: machine, Trigger: cp})
			}
		}
	}
	return due
}

func webhookMatchesTrigger(wh WebhookRoute, trigSpec, trigName string) bool {
	specPath := strings.TrimSpace(trigSpec)
	if parts := strings.Fields(specPath); len(parts) >= 2 {
		specPath = parts[len(parts)-1]
	}
	specSeg := strings.Trim(filepath.Base(specPath), "/")
	urlSeg := strings.Trim(filepath.Base(strings.TrimRight(wh.URL, "/")), "/")
	if specSeg != "" && urlSeg != "" && strings.EqualFold(specSeg, urlSeg) {
		return true
	}
	if wh.Name != "" && trigName != "" && strings.Contains(strings.ToLower(trigName), strings.ToLower(strings.Split(wh.Name, "-")[0])) {
		return true
	}
	return false
}

func (g *GovernanceManager) RecordTriggerRun(machine string, run TriggerRun) {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return
	}
	updated := false
	for i := range st.triggerRuns {
		if st.triggerRuns[i].ID == run.ID {
			st.triggerRuns[i] = run
			updated = true
			break
		}
	}
	if !updated {
		st.triggerRuns = append([]TriggerRun{run}, st.triggerRuns...)
		if len(st.triggerRuns) > 25 {
			st.triggerRuns = st.triggerRuns[:25]
		}
	}
	var trigKind, trigSpec string
	for i := range st.triggers {
		if st.triggers[i].ID == run.TriggerID {
			cp := run
			st.triggers[i].LastRun = &cp
			trigKind = st.triggers[i].Kind
			trigSpec = st.triggers[i].Spec
			break
		}
	}
	// Only update webhook delivery metadata when a webhook trigger fires; never
	// clobber webhook timestamps when a scheduled trigger runs.
	if trigKind == "webhook" {
		statusCode := 200
		if run.Status == "error" {
			statusCode = 500
		}
		matched := false
		for i := range st.webhooks {
			if webhookMatchesTrigger(st.webhooks[i], trigSpec, run.TriggerName) {
				st.webhooks[i].LastDeliveryAt = run.StartedAt
				st.webhooks[i].LastStatus = statusCode
				matched = true
			}
		}
		if !matched && len(st.webhooks) == 1 {
			st.webhooks[0].LastDeliveryAt = run.StartedAt
			st.webhooks[0].LastStatus = statusCode
		}
	}
	g.savePersistedTriggersLocked()
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
}

func (g *GovernanceManager) CreateSnapshot(machine, label string) (Snapshot, error) {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return Snapshot{}, fmt.Errorf("unknown machine %q", machine)
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = "snapshot-" + time.Now().UTC().Format("150405")
	}
	snap := Snapshot{
		ID:        "snap-" + shortRandHex(4),
		Label:     label,
		Kind:      "manual",
		SizeMB:    310.4,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	st.snapshots = append([]Snapshot{snap}, st.snapshots...)
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return snap, nil
}

func (g *GovernanceManager) HasSnapshot(machine, snapshotID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	st, ok := g.machines[machine]
	if !ok {
		return false
	}
	for _, s := range st.snapshots {
		if s.ID == snapshotID {
			return true
		}
	}
	return false
}

// RestoreSnapshot validates the snapshot, records the restored state, and emits governance.updated.
func (g *GovernanceManager) RestoreSnapshot(machine, snapshotID string) (Snapshot, error) {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return Snapshot{}, fmt.Errorf("unknown machine %q", machine)
	}
	var found *Snapshot
	for i := range st.snapshots {
		if st.snapshots[i].ID == snapshotID {
			cp := st.snapshots[i]
			found = &cp
			break
		}
	}
	if found == nil {
		g.mu.Unlock()
		return Snapshot{}, fmt.Errorf("snapshot %q not found", snapshotID)
	}
	st.lastRestoredSnapshotID = found.ID
	st.lastRestoredAt = time.Now().UTC().Format(time.RFC3339)
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return *found, nil
}

func (g *GovernanceManager) DeleteSnapshot(machine, snapshotID string) error {
	g.mu.Lock()
	st, ok := g.machines[machine]
	if !ok {
		g.mu.Unlock()
		return fmt.Errorf("unknown machine %q", machine)
	}
	idx := -1
	for i := range st.snapshots {
		if st.snapshots[i].ID == snapshotID {
			idx = i
			break
		}
	}
	if idx < 0 {
		g.mu.Unlock()
		return fmt.Errorf("snapshot %q not found", snapshotID)
	}
	st.snapshots = append(st.snapshots[:idx], st.snapshots[idx+1:]...)
	govCopy := cloneGovernance(machine, st)
	g.mu.Unlock()

	g.publishGovernance(machine, govCopy)
	return nil
}

// ---------- Real `repose-mcp status --json` Reader ----------

var grantEndsClockRe = regexp.MustCompile(`grant ends (\d{2}):(\d{2}) UTC`)

func readRealLocalMCP(ctx context.Context) ([]ConnectorGrant, []MCPServerStatus) {
	out, err := exec.CommandContext(ctx, "repose-mcp", "status", "--json").Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return []ConnectorGrant{}, []MCPServerStatus{}
	}
	return ParseReposeMCPJSON(out, time.Now().UTC())
}

// ParseReposeMCPJSON parses `repose-mcp status --json` into ConnectorGrant and MCPServerStatus lists.
func ParseReposeMCPJSON(raw []byte, now time.Time) ([]ConnectorGrant, []MCPServerStatus) {
	var doc struct {
		Servers []struct {
			Name      string   `json:"name"`
			From      string   `json:"from"`
			Agents    []string `json:"agents"`
			State     string   `json:"state"`
			Needs     []string `json:"needs"`
			Missing   []string `json:"missing"`
			Connector string   `json:"connector"`
		} `json:"servers"`
	}
	if json.Unmarshal(bytes.TrimSpace(raw), &doc) != nil {
		return []ConnectorGrant{}, []MCPServerStatus{}
	}

	connectors := make([]ConnectorGrant, 0)
	mcpServers := make([]MCPServerStatus, 0, len(doc.Servers))
	seenConn := make(map[string]bool)

	for _, srv := range doc.Servers {
		agents := make([]AgentKind, 0, len(srv.Agents))
		for _, a := range srv.Agents {
			if k := matchAgentKind(a); k != "" {
				agents = append(agents, k)
			}
		}

		mcpSt := "ready"
		missingSecret := ""
		note := ""
		if len(srv.Needs) > 0 {
			mcpSt = "needs_secret"
			missingSecret = srv.Needs[0]
		} else if strings.Contains(srv.State, "broken") {
			mcpSt = "error"
			note = "Reconnect required"
		} else if len(srv.Missing) > 0 {
			mcpSt = "error"
			note = "Missing dependencies"
		} else if strings.Contains(srv.State, "not on this host") {
			mcpSt = "error"
			note = "Not on this host"
		} else if strings.Contains(srv.State, "no grant") || strings.Contains(srv.State, "grant pending") {
			mcpSt = "needs_grant"
		}

		mcpServers = append(mcpServers, MCPServerStatus{
			Name:          srv.Name,
			Status:        mcpSt,
			Connector:     srv.Connector,
			Agents:        agents,
			MissingSecret: missingSecret,
			Note:          note,
		})

		if srv.Connector != "" && !seenConn[srv.Connector] {
			seenConn[srv.Connector] = true
			kind := inferConnectorKind(srv.Connector)
			health := "ok"
			if strings.Contains(srv.State, "broken") {
				health = "broken"
			} else if strings.Contains(srv.State, "not on this host") {
				health = "not_on_this_host"
			}
			status := "none"
			expiresAt := ""
			scope := ""
			if health == "ok" {
				if m := grantEndsClockRe.FindStringSubmatch(srv.State); m != nil {
					status = "live"
					scope = firstScopeName(defaultScopesForKind(kind))
					expiresAt = nextUTCClock(m[1], m[2], now).Format(time.RFC3339)
				} else if strings.Contains(srv.State, "grant live") {
					status = "live"
					scope = firstScopeName(defaultScopesForKind(kind))
				} else if strings.Contains(srv.State, "grant pending") {
					status = "pending"
				}
			}

			connectors = append(connectors, ConnectorGrant{
				ID:              "conn-" + srv.Connector,
				Connector:       srv.Connector,
				Kind:            kind,
				Health:          health,
				Status:          status,
				Scope:           scope,
				AvailableScopes: defaultScopesForKind(kind),
				ExpiresAt:       expiresAt,
			})
		}
	}

	syncMCPWithConnectors(mcpServers, connectors)
	return connectors, mcpServers
}

func ensureDemoLocalConnectors(existing []ConnectorGrant, _ time.Time) []ConnectorGrant {
	seen := make(map[string]bool, len(existing))
	for _, c := range existing {
		seen[c.Connector] = true
	}
	defaults := []struct {
		name string
		kind string
	}{
		{"aws", "aws"},
		{"github", "github"},
		{"cloudflare", "cloudflare"},
		{"coolify-personal", "coolify"},
		{"coolify-teksafari", "coolify"},
		{"grafana", "grafana"},
	}
	for _, d := range defaults {
		if !seen[d.name] {
			existing = append(existing, ConnectorGrant{
				ID:              "conn-" + d.name,
				Connector:       d.name,
				Kind:            d.kind,
				Health:          "ok",
				Status:          "none",
				AvailableScopes: defaultScopesForKind(d.kind),
			})
		}
	}
	return existing
}

func inferConnectorKind(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.HasPrefix(l, "aws"):
		return "aws"
	case strings.HasPrefix(l, "cloudflare"):
		return "cloudflare"
	case strings.HasPrefix(l, "coolify"):
		return "coolify"
	case strings.HasPrefix(l, "github"):
		return "github"
	case strings.HasPrefix(l, "grafana"):
		return "grafana"
	case strings.HasPrefix(l, "azure"):
		return "azure"
	case strings.HasPrefix(l, "gcp"):
		return "gcp"
	default:
		return "aws"
	}
}

func defaultScopesForKind(kind string) []ConnectorScope {
	switch kind {
	case "aws":
		return []ConnectorScope{
			{Name: "read-only", Description: "Read CloudWatch, EC2, S3, and IAM metadata"},
			{Name: "deploy:staging", Description: "Deploy and update staging ECS/Lambda workloads"},
		}
	case "github":
		return []ConnectorScope{
			{Name: "repo:read", Description: "Read repositories, issues, and pull requests"},
			{Name: "repo:write", Description: "Push branches and open pull requests"},
		}
	case "cloudflare":
		return []ConnectorScope{
			{Name: "dns:read", Description: "Read zones, DNS records, and Workers logs"},
			{Name: "workers:deploy", Description: "Publish Workers and update KV bindings"},
		}
	case "coolify":
		return []ConnectorScope{
			{Name: "read", Description: "Inspect servers, apps, logs, and deployments"},
			{Name: "deploy", Description: "Trigger deployments and update env vars"},
		}
	case "grafana":
		return []ConnectorScope{
			{Name: "read", Description: "Query Prometheus, Loki, Tempo, and dashboards"},
			{Name: "alerts:write", Description: "Create annotations, silences, and alert rules"},
		}
	default:
		return []ConnectorScope{
			{Name: "read", Description: "Read-only access"},
		}
	}
}

func firstScopeName(scopes []ConnectorScope) string {
	if len(scopes) > 0 {
		return scopes[0].Name
	}
	return "read"
}

func syncMCPWithConnectors(servers []MCPServerStatus, connectors []ConnectorGrant) {
	byConn := make(map[string]ConnectorGrant, len(connectors))
	for _, c := range connectors {
		byConn[c.Connector] = c
	}
	for i := range servers {
		if servers[i].Connector == "" {
			continue
		}
		c, ok := byConn[servers[i].Connector]
		if !ok {
			continue
		}
		switch c.Health {
		case "broken":
			servers[i].Status = "error"
			servers[i].Note = "Reconnect required"
			continue
		case "not_on_this_host":
			servers[i].Status = "error"
			servers[i].Note = "Not on this host"
			continue
		}
		if c.Status == "live" {
			servers[i].Status = "ready"
			servers[i].Note = ""
		} else if servers[i].MissingSecret == "" {
			servers[i].Status = "needs_grant"
			servers[i].Note = ""
		}
	}
}

func nextUTCClock(hh, mm string, now time.Time) time.Time {
	h, _ := strconv.Atoi(hh)
	m, _ := strconv.Atoi(mm)
	now = now.UTC()
	t := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.UTC)
	if t.Before(now.Add(-2 * time.Minute)) {
		t = t.Add(24 * time.Hour)
	}
	return t
}

func cloneGovernance(machine string, st *machineGovState) MachineGovernance {
	connectors := make([]ConnectorGrant, len(st.connectors))
	for i, c := range st.connectors {
		c.AvailableScopes = cloneSlice(c.AvailableScopes)
		connectors[i] = c
	}
	approvals := make([]PendingApproval, len(st.approvals))
	for i, a := range st.approvals {
		approvals[i] = clonePendingApproval(a)
	}
	mcpServers := make([]MCPServerStatus, len(st.mcpServers))
	for i, m := range st.mcpServers {
		m.Agents = cloneSlice(m.Agents)
		mcpServers[i] = m
	}
	webhooks := cloneSlice(st.webhooks)
	triggers := make([]TriggerDef, len(st.triggers))
	for i, t := range st.triggers {
		if t.LastRun != nil {
			r := *t.LastRun
			t.LastRun = &r
		}
		triggers[i] = t
	}
	runs := cloneSlice(st.triggerRuns)
	snaps := cloneSlice(st.snapshots)
	return normalizeGovernance(MachineGovernance{
		Machine:          machine,
		Connectors:       connectors,
		PendingApprovals: approvals,
		MCPServers:       mcpServers,
		Webhooks:         webhooks,
		Triggers:         triggers,
		TriggerRuns:      runs,
		Snapshots:        snaps,
		NotifyWhenAway:   st.notifyWhenAway,
	})
}

func shortRandHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------- What one request is: its folder and its key ----------

// approvalGroupKey is the same for two requests only when their kind, tool,
// folder, branch and whole tool input are the same. The line a card shows is
// a preview: two edits to one path look alike there and are not the same
// request, and one command in two worktrees is two commands.
func approvalGroupKey(kind, toolName, cwd, branch string, input []byte) string {
	h := sha256.New()
	for _, part := range []string{kind, strings.ToLower(toolName), cwd, branch} {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(part), part)
	}
	_, _ = h.Write(bytes.TrimSpace(input))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ---------- The daemon's own verbs, in supervised mode ----------

// ownVerbs are the repose-workspace commands an agent runs to read or write
// its own thread's desk and line (docs/interfaces/workspace-attention.md).
// In supervised mode a request to run exactly one of them is allowed without
// a card: asking the person whether the agent may learn where the person is
// would be circular.
var ownVerbs = map[string]bool{"desk": true, "here": true, "handoff": true}

// shellToolNames are the tool names under which agents ask to run a command.
var shellToolNames = map[string]bool{"bash": true, "run_command": true, "shell": true, "exec": true}

// commandKeys are the input keys under which those tools carry the line.
var commandKeys = []string{"command", "CommandLine", "cmd"}

// splitPlainCommand cuts a command line into arguments when it holds no shell
// syntax at all: no pipe, list, redirect, substitution, expansion, glob,
// group, escape, comment or line break. Single and double quotes hold one
// argument each; a `$`, a backtick or a backslash is refused inside them too.
// ok is false for anything a shell would do more with than start one program.
func splitPlainCommand(line string) (argv []string, ok bool) {
	var cur strings.Builder
	inWord := false
	quote := rune(0)
	for _, r := range line {
		if r == '$' || r == '`' || r == '\\' || r == '\n' || r == '\r' || r == 0 {
			return nil, false
		}
		if quote != 0 {
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
			continue
		}
		switch r {
		case '\'', '"':
			quote, inWord = r, true
		case ' ', '\t':
			if inWord {
				argv = append(argv, cur.String())
				cur.Reset()
				inWord = false
			}
		case '|', ';', '&', '<', '>', '(', ')', '{', '}', '*', '?', '[', ']', '~', '!', '#':
			return nil, false
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inWord {
		argv = append(argv, cur.String())
	}
	return argv, len(argv) > 0
}

// resolveOnPath finds the program a shell would start for a bare name. ok is
// false when the answer depends on the folder the shell stands in: an empty
// or relative PATH entry before the match.
func resolveOnPath(name, pathEnv string) (string, bool) {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || !filepath.IsAbs(dir) {
			return "", false
		}
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}

// ownVerbCommand reports whether line starts this daemon's own program with
// one of ownVerbs, for the thread that asks, and nothing else. exe is the
// daemon's program; pathEnv is the PATH agents get.
//
// The line names the program itself: `repose-workspace`, found on PATH, or an
// absolute path. A line that starts any other program is refused, a shell
// included, whatever that program is called and whatever it is asked to run:
// a file named bash in a cloned repository is not a shell (Round 2 council,
// 2026-12-28). The program found must be the daemon's own file.
func ownVerbCommand(line, threadID, exe, pathEnv string) bool {
	argv, ok := splitPlainCommand(line)
	if !ok || len(argv) < 2 || exe == "" || threadID == "" {
		return false
	}
	prog := argv[0]
	switch {
	case prog == "repose-workspace":
		found, ok := resolveOnPath(prog, pathEnv)
		if !ok {
			return false
		}
		prog = found
	case !filepath.IsAbs(prog):
		return false
	}
	own, err := os.Stat(exe)
	if err != nil {
		return false
	}
	// Stat follows links: a link to the daemon's program is that program.
	asked, err := os.Stat(prog)
	if err != nil || !os.SameFile(own, asked) {
		return false
	}
	if !ownVerbs[argv[1]] {
		return false
	}
	for i := 2; i < len(argv); i++ {
		arg := argv[i]
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch name {
		case "socket", "addr":
			return false
		case "thread":
			if !hasValue {
				if i+1 >= len(argv) {
					return false
				}
				value = argv[i+1]
			}
			if value != threadID {
				return false
			}
		}
	}
	return true
}

var ownExecutable = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
})

// allowsOwnVerb reports whether a tool request in a supervised thread is one
// call to this daemon's own verbs for that thread. The input carries the line
// under exactly one key: with two, the card and the agent's shell could read
// different ones.
func allowsOwnVerb(toolName string, input json.RawMessage, threadID string) bool {
	if !shellToolNames[strings.ToLower(toolName)] {
		return false
	}
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return false
	}
	line, found := "", 0
	for _, key := range commandKeys {
		if _, ok := in[key]; ok {
			found++
			line, _ = in[key].(string)
		}
	}
	if found != 1 || line == "" {
		return false
	}
	return ownVerbCommand(line, threadID, ownExecutable(), os.Getenv("PATH"))
}
