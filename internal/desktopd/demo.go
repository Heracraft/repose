package desktopd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/cli"
	"github.com/heracraft/repose/internal/workspace"
	"github.com/heracraft/repose/internal/wsframe"
)

type demoBackend struct {
	version string
	hub     *EventHub

	mu           sync.RWMutex
	machines     map[string]*DesktopMachine // keyed by slug
	machineOrder []string
	autoForward  map[string]bool
	forwards     map[string][]ForwardTunnel // slug -> forwards
	reverses     map[string][]ReverseTunnel // slug -> reverses
	bridges      map[string]*BridgeStatus   // slug -> bridge
	browsers     map[string]*BrowserStatus  // slug -> browser
	asks         map[string]*DesktopAsk     // id -> ask
	askOrder     []string

	// Demo workspace state (threads, messages, git, files, terminals)
	threads     map[string]*demoThread // id -> thread
	threadOrder []string
	gitFiles    map[string][]workspace.GitFileChange // slug -> dirty files
	gitAhead    map[string]int                       // slug -> commits ahead
	wsHub       *EventHub                            // per-workspace SSE fanout (mirrors to daemon hub too)

	// Account-wide synced Workspace UI state (DECISIONS I-2349)
	wsStateRev       int64
	wsStateUpdatedAt string
	wsStateJSON      json.RawMessage
	wsThreads        map[string]demoWorkspaceThreads

	ctx    context.Context
	cancel context.CancelFunc
}

type demoThread struct {
	ID            string           `json:"id"`
	Machine       string           `json:"machine"`
	Title         string           `json:"title"`
	Agent         string           `json:"agent"`
	Model         string           `json:"model"`
	Effort        string           `json:"effort,omitempty"`
	Worktree      string           `json:"worktree"`
	Branch        string           `json:"branch"`
	AccessMode    string           `json:"access_mode"`
	Bucket        string           `json:"bucket"`
	Status        string           `json:"status"`
	StatusLine    string           `json:"status_line,omitempty"`
	Pinned        bool             `json:"pinned"`
	Settled       bool             `json:"settled"`
	DiffAdditions int              `json:"diff_additions"`
	DiffDeletions int              `json:"diff_deletions"`
	TurnCount     int              `json:"turn_count"`
	ContextTokens int              `json:"context_tokens"`
	OutputTokens  int              `json:"output_tokens"`
	UpdatedAt     string           `json:"updated_at"`
	CreatedAt     string           `json:"created_at"`
	Turns         []demoTurn       `json:"turns"`
	Queue         []map[string]any `json:"queue"`
	Approvals     []map[string]any `json:"pending_approvals"`
}

type demoToolStep struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Summary    string `json:"summary,omitempty"`
	Command    string `json:"command,omitempty"`
	FilePath   string `json:"file_path,omitempty"`
	Output     string `json:"output,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	Status     string `json:"status"`
	DurationMS int    `json:"duration_ms,omitempty"`
}

type demoTurn struct {
	ID            string         `json:"id"`
	Index         int            `json:"index"`
	Prompt        string         `json:"prompt"`
	AccessMode    string         `json:"access_mode,omitempty"`
	CreatedAt     string         `json:"created_at"`
	DurationMS    int            `json:"duration_ms,omitempty"`
	Steps         []demoToolStep `json:"steps"`
	AssistantMD   string         `json:"assistant_md"`
	Streaming     bool           `json:"streaming"`
	EditedFiles   []string       `json:"edited_files"`
	ExecutedModel string         `json:"executed_model,omitempty"`
	ContextTokens int            `json:"context_tokens"`
	OutputTokens  int            `json:"output_tokens"`
}

func newDemoBackend(version string, hub *EventHub) *demoBackend {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC()
	startedKanali := now.Add(-2 * time.Hour).Format(time.RFC3339)
	startedBilling := now.Add(-6 * time.Hour).Format(time.RFC3339)

	kanaliID := "0194a000-0000-7000-8000-000000000001"
	billingID := "0194a000-0000-7000-8000-000000000002"
	stagingID := "0194a000-0000-7000-8000-000000000003"

	d := &demoBackend{
		version:     version,
		hub:         hub,
		wsHub:       NewEventHub(),
		machines:    make(map[string]*DesktopMachine),
		autoForward: make(map[string]bool),
		forwards:    make(map[string][]ForwardTunnel),
		reverses:    make(map[string][]ReverseTunnel),
		bridges:     make(map[string]*BridgeStatus),
		browsers:    make(map[string]*BrowserStatus),
		asks:        make(map[string]*DesktopAsk),
		threads:     make(map[string]*demoThread),
		gitFiles:    make(map[string][]workspace.GitFileChange),
		gitAhead:    make(map[string]int),
		ctx:         ctx,
		cancel:      cancel,
	}

	d.machines["kanali"] = &DesktopMachine{
		ID:                 kanaliID,
		Slug:               "kanali",
		Name:               "kanali",
		State:              "running",
		Size:               "large",
		Placement:          "hosted",
		MemoryMB:           8192,
		MemoryUsedMB:       3420,
		DiskGB:             50,
		DiskUsedGB:         18.4,
		NotifyWhenAway:     true,
		DefaultRepo:        "Heracraft/repose-internal",
		GuestRuntime:       "erofs",
		BaseVersion:        "2026-12-14",
		ActivePorts:        2,
		ActiveTunnels:      3,
		AutoForwardEnabled: true,
		PendingApprovals:   1,
		PendingAsks:        1,
		ActiveThreads:      2,
		WorkspaceTransport: "demo",
		BrowserTransport:   "demo",
		CreatedAt:          now.Add(-14 * 24 * time.Hour).Format(time.RFC3339),
		StartedAt:          &startedKanali,
	}
	d.machines["billing-worker"] = &DesktopMachine{
		ID:                 billingID,
		Slug:               "billing-worker",
		Name:               "billing-worker",
		State:              "running",
		Resting:            &MachineResting{Since: now.Add(-38 * time.Minute).Format(time.RFC3339), Tier: "frozen"},
		Size:               "small",
		Placement:          "hosted",
		MemoryMB:           4096,
		MemoryUsedMB:       0,
		DiskGB:             40,
		DiskUsedGB:         11.2,
		NotifyWhenAway:     true,
		DefaultRepo:        "Heracraft/billing-worker",
		GuestRuntime:       "erofs",
		BaseVersion:        "2026-12-14",
		AutoForwardEnabled: true,
		PendingApprovals:   1,
		PendingAsks:        1,
		ActiveThreads:      1,
		WorkspaceTransport: "demo",
		BrowserTransport:   "demo",
		CreatedAt:          now.Add(-9 * 24 * time.Hour).Format(time.RFC3339),
		StartedAt:          &startedBilling,
	}
	d.machines["staging-web"] = &DesktopMachine{
		ID:                 stagingID,
		Slug:               "staging-web",
		Name:               "staging-web",
		State:              "stopped",
		Size:               "tiny",
		Placement:          "hosted",
		MemoryMB:           2048,
		MemoryUsedMB:       0,
		DiskGB:             20,
		DiskUsedGB:         4.6,
		NotifyWhenAway:     false,
		DefaultRepo:        "Heracraft/staging-web",
		GuestRuntime:       "erofs",
		BaseVersion:        "2026-12-14",
		AutoForwardEnabled: false,
		WorkspaceTransport: "demo",
		BrowserTransport:   "demo",
		CreatedAt:          now.Add(-4 * 24 * time.Hour).Format(time.RFC3339),
	}
	d.machineOrder = []string{"kanali", "billing-worker", "staging-web"}

	d.autoForward["kanali"] = true
	d.autoForward["billing-worker"] = true
	d.autoForward["staging-web"] = false

	d.forwards["kanali"] = []ForwardTunnel{
		{
			ID: "kanali:out:5173", Machine: "kanali", Direction: "guest_to_laptop",
			GuestPort: 5173, GuestHost: "127.0.0.1", LaptopPort: 5173, Remapped: false,
			Process: "vite", URL: "http://localhost:5173", Status: "active",
		},
		{
			ID: "kanali:out:3000", Machine: "kanali", Direction: "guest_to_laptop",
			GuestPort: 3000, GuestHost: "127.0.0.1", LaptopPort: 3001, Remapped: true,
			Process: "node", URL: "http://localhost:3001", Status: "active",
		},
	}
	d.reverses["kanali"] = []ReverseTunnel{
		{
			ID: "kanali:in:5037", Machine: "kanali", Direction: "laptop_to_guest",
			MachinePort: 5037, LaptopPort: 5037, Process: "adb", Status: "active",
		},
	}

	for _, slug := range d.machineOrder {
		d.bridges[slug] = &BridgeStatus{
			Machine:    slug,
			Active:     false,
			State:      "inactive",
			Allow:      []string{},
			RecentNavs: []BridgeNavEntry{},
		}
		d.browsers[slug] = &BrowserStatus{
			Machine:      slug,
			Active:       false,
			Transport:    "demo_rfb",
			RFBWSPath:    "/desktop/v1/machines/" + slug + "/browser/rfb",
			Width:        demoRFBWidth,
			Height:       demoRFBHeight,
			IdleTimeoutS: 1800,
		}
	}

	ask1ID := "0194b1a1-0000-7000-8000-000000000001"
	ask2ID := "0194b1a1-0000-7000-8000-000000000002"
	d.asks[ask1ID] = &DesktopAsk{
		ID:        ask1ID,
		Machine:   "kanali",
		ProjectID: kanaliID,
		Kind:      "connector_grant",
		Agent:     "claude",
		Window:    "claude-1",
		Text:      "Push branch experimental/native-app to Heracraft/repose-internal",
		Options:   []string{},
		State:     "pending",
		Grant: &AskGrant{
			ConnectorID:      "01949000-0000-7000-8000-000000000001",
			Connector:        "github",
			Kind:             "github",
			Scope:            "repo:edit:Heracraft/repose-internal",
			ScopeDescription: "Read and write repository contents",
			DurationS:        3600,
			Repeat:           true,
			Confirm:          false,
			RecentGrants:     3,
		},
		CreatedAt: now.Add(-6 * time.Minute).Format(time.RFC3339),
		ExpiresAt: now.Add(114 * time.Minute).Format(time.RFC3339),
	}
	d.asks[ask2ID] = &DesktopAsk{
		ID:        ask2ID,
		Machine:   "billing-worker",
		ProjectID: billingID,
		Kind:      "question",
		Agent:     "codex",
		Window:    "codex-1",
		Text:      "Retry webhook deliveries with exponential backoff up to 24h or cap at 6h?",
		Options:   []string{"24h backoff", "6h cap"},
		State:     "pending",
		CreatedAt: now.Add(-12 * time.Minute).Format(time.RFC3339),
		ExpiresAt: now.Add(108 * time.Minute).Format(time.RFC3339),
	}
	d.askOrder = []string{ask1ID, ask2ID}

	zero := 0
	t1ID := "0194c000-0000-7000-8000-000000000001"
	t2ID := "0194c000-0000-7000-8000-000000000002"
	d.threads[t1ID] = &demoThread{
		ID:            t1ID,
		Machine:       "kanali",
		Title:         "Build native desktop sidecar daemon",
		Agent:         "claude",
		Model:         "claude-sonnet-4-5",
		Effort:        "high",
		Worktree:      "/home/dev/kanali-experimental-native-app",
		Branch:        "experimental/native-app",
		AccessMode:    "supervised",
		Bucket:        "active",
		Status:        "idle",
		Pinned:        true,
		DiffAdditions: 412,
		DiffDeletions: 28,
		TurnCount:     1,
		ContextTokens: 18420,
		OutputTokens:  1240,
		CreatedAt:     now.Add(-25 * time.Minute).Format(time.RFC3339),
		UpdatedAt:     now.Add(-3 * time.Minute).Format(time.RFC3339),
		Queue:         []map[string]any{},
		Approvals:     []map[string]any{},
		Turns: []demoTurn{
			{
				ID:            "turn-1",
				Index:         0,
				Prompt:        "Wire up repose-desktopd with RFB 3.8 streaming and tunnel management.",
				AccessMode:    "supervised",
				CreatedAt:     now.Add(-24 * time.Minute).Format(time.RFC3339),
				DurationMS:    4200,
				ExecutedModel: "claude-sonnet-4-5",
				ContextTokens: 18420,
				OutputTokens:  1240,
				EditedFiles:   []string{"internal/cli/desktop_api.go", "internal/desktopd/server.go"},
				Steps: []demoToolStep{
					{
						ID: "step-1", Kind: "read", Label: "Read desktop-daemon.md",
						FilePath: "docs/interfaces/desktop-daemon.md", Status: "ok", DurationMS: 45,
					},
					{
						ID: "step-2", Kind: "edit", Label: "Implement internal/desktopd/rfb.go",
						FilePath: "internal/desktopd/rfb.go", Status: "ok", DurationMS: 320,
					},
					{
						ID: "step-3", Kind: "bash", Label: "Run go test -race ./internal/desktopd/...",
						Command:  "go test -race ./internal/desktopd/...",
						Output:   "ok  github.com/heracraft/repose/internal/desktopd 0.42s",
						ExitCode: &zero, Status: "ok", DurationMS: 840,
					},
				},
				AssistantMD: "Implemented `repose-desktopd` reusing `internal/cli` directly for auth, SSH mux, auto/reverse tunnels, Chrome bridge, and RFB 3.8 streaming.\n\nPreview the running Vite app at [http://localhost:5173/dashboard](http://localhost:5173/dashboard).\n\n```mermaid\nflowchart LR\n  Desktop[\"Repose Desktop\"] -->|HTTP+SSE+WS| Daemon[\"repose-desktopd\"]\n  Daemon --> CLI[\"internal/cli\"]\n  Daemon --> WS[\"repose-workspace\"]\n```\n",
			},
		},
	}
	d.threads[t2ID] = &demoThread{
		ID:            t2ID,
		Machine:       "kanali",
		Title:         "Audit port forwarding collision handling",
		Agent:         "codex",
		Model:         "gpt-5.2-codex",
		Effort:        "medium",
		Worktree:      "/home/dev/kanali-experimental-native-app",
		Branch:        "experimental/native-app",
		AccessMode:    "full",
		Bucket:        "ready",
		Status:        "idle",
		DiffAdditions: 42,
		DiffDeletions: 6,
		TurnCount:     1,
		ContextTokens: 9100,
		OutputTokens:  480,
		CreatedAt:     now.Add(-50 * time.Minute).Format(time.RFC3339),
		UpdatedAt:     now.Add(-18 * time.Minute).Format(time.RFC3339),
		Queue:         []map[string]any{},
		Approvals:     []map[string]any{},
		Turns: []demoTurn{
			{
				ID:            "turn-2",
				Index:         0,
				Prompt:        "Verify port 1355 is never silently remapped and denied reverse ports return 403.",
				CreatedAt:     now.Add(-49 * time.Minute).Format(time.RFC3339),
				DurationMS:    1900,
				ExecutedModel: "gpt-5.2-codex",
				ContextTokens: 9100,
				OutputTokens:  480,
				EditedFiles:   []string{"internal/cli/desktop_api.go"},
				Steps: []demoToolStep{
					{ID: "step-2-1", Kind: "search", Label: "Inspect reverseDeniedLaptopPorts", Status: "ok", DurationMS: 30},
				},
				AssistantMD: "Confirmed: `ValidateReversePort` delegates directly to `internal/cli`'s `reverseDeniedLaptopPorts` (`9222`, `9229`, `2375`, `2376`) and `forwardPlatformPorts`.",
			},
		},
	}
	d.threadOrder = []string{t1ID, t2ID}

	d.gitFiles["kanali"] = []workspace.GitFileChange{
		{Path: "internal/cli/desktop_api.go", Status: "A", Staged: true, Additions: 380, Deletions: 0},
		{Path: "internal/desktopd/server.go", Status: "A", Staged: true, Additions: 310, Deletions: 0},
		{Path: "internal/desktopd/rfb.go", Status: "M", Staged: false, Additions: 84, Deletions: 12},
	}
	d.gitAhead["kanali"] = 2

	return d
}

func (d *demoBackend) Mode() string { return "demo" }

func (d *demoBackend) Close() {
	d.cancel()
	d.wsHub.Close()
}

func (d *demoBackend) resolveMachineLocked(idOrSlug string) (*DesktopMachine, error) {
	if m, ok := d.machines[idOrSlug]; ok {
		return m, nil
	}
	for _, m := range d.machines {
		if strings.EqualFold(m.Slug, idOrSlug) || m.ID == idOrSlug {
			return m, nil
		}
	}
	return nil, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Machine %q not found.", idOrSlug), map[string]any{"machine": idOrSlug})
}

func (d *demoBackend) recomputeCountsLocked() {
	for _, m := range d.machines {
		m.AutoForwardEnabled = d.autoForward[m.Slug]
		m.ActivePorts = len(d.forwards[m.Slug])
		m.ActiveTunnels = len(d.forwards[m.Slug]) + len(d.reverses[m.Slug])
		if b := d.bridges[m.Slug]; b != nil {
			m.BridgeActive = b.Active
		}
		if br := d.browsers[m.Slug]; br != nil {
			m.BrowserActive = br.Active
		}
		pending := 0
		for _, a := range d.asks {
			if a.Machine == m.Slug && a.State == "pending" {
				pending++
			}
		}
		m.PendingAsks = pending
		m.PendingApprovals = pending

		threads := 0
		for _, t := range d.threads {
			if t.Machine == m.Slug {
				threads++
			}
		}
		m.ActiveThreads = threads
	}
}

func (d *demoBackend) fleetSnapshotLocked() FleetResponse {
	d.recomputeCountsLocked()
	machines := make([]DesktopMachine, 0, len(d.machineOrder))
	activeCount := 0
	pendingAsks := 0
	needsYou := 0
	for _, slug := range d.machineOrder {
		m := d.machines[slug]
		if m == nil {
			continue
		}
		cp := *m
		if m.Resting != nil {
			r := *m.Resting
			cp.Resting = &r
		}
		machines = append(machines, cp)
		if m.State == "running" {
			activeCount++
		}
		pendingAsks += m.PendingAsks
		if m.PendingAsks > 0 {
			needsYou += m.PendingAsks
		}
	}
	return FleetResponse{
		Machines:      machines,
		NeedsYouCount: needsYou,
		ActiveCount:   activeCount,
		PendingAsks:   pendingAsks,
	}
}

func (d *demoBackend) tunnelsSnapshotLocked(machineFilter string) TunnelsResponse {
	res := TunnelsResponse{
		Machines: make(map[string]MachineTunnelState),
		Forwards: []ForwardTunnel{},
		Reverses: []ReverseTunnel{},
	}
	var targetSlug string
	if machineFilter != "" {
		if m, err := d.resolveMachineLocked(machineFilter); err == nil {
			targetSlug = m.Slug
		} else {
			return res
		}
	}
	for _, slug := range d.machineOrder {
		if targetSlug != "" && slug != targetSlug {
			continue
		}
		m := d.machines[slug]
		running := m != nil && m.State == "running" && m.Resting == nil
		pid := 0
		if running {
			pid = 42100 + len(slug)
		}
		res.Machines[slug] = MachineTunnelState{
			AutoForwardEnabled: d.autoForward[slug],
			SSHConnected:       running,
			MasterPID:          pid,
		}
		if fwds := d.forwards[slug]; len(fwds) > 0 {
			res.Forwards = append(res.Forwards, fwds...)
		}
		if revs := d.reverses[slug]; len(revs) > 0 {
			res.Reverses = append(res.Reverses, revs...)
		}
	}
	return res
}

func (d *demoBackend) asksSnapshotLocked(machineFilter, stateFilter string) AsksResponse {
	if stateFilter == "" {
		stateFilter = "pending"
	}
	var targetSlug string
	if machineFilter != "" {
		if m, err := d.resolveMachineLocked(machineFilter); err == nil {
			targetSlug = m.Slug
		} else {
			return AsksResponse{Asks: []DesktopAsk{}}
		}
	}
	out := make([]DesktopAsk, 0, len(d.askOrder))
	for _, id := range d.askOrder {
		a := d.asks[id]
		if a == nil {
			continue
		}
		if targetSlug != "" && a.Machine != targetSlug {
			continue
		}
		if stateFilter != "all" && a.State != stateFilter {
			continue
		}
		cp := *a
		if cp.Options == nil {
			cp.Options = []string{}
		}
		out = append(out, cp)
	}
	return AsksResponse{Asks: out}
}

func (d *demoBackend) Health(_ context.Context) HealthResponse {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recomputeCountsLocked()
	activeMachines, activeTunnels, pendingAsks, activeBridges := 0, 0, 0, 0
	for _, m := range d.machines {
		if m.State == "running" {
			activeMachines++
		}
		activeTunnels += m.ActiveTunnels
		pendingAsks += m.PendingAsks
		if m.BridgeActive {
			activeBridges++
		}
	}
	return HealthResponse{
		OK:            true,
		Version:       d.version,
		Mode:          "demo",
		Authenticated: true,
		AuthSource:    "demo",
		APIURL:        "https://demo.repose.local/v1",
		User: &DesktopUser{
			ID:            "0194b1a0-0000-7000-8000-000000000001",
			Handle:        "demo",
			Email:         "demo@repose.local",
			GitHubLogin:   "demo",
			Plan:          "pro",
			BillingStatus: "active",
			Limits: DesktopLimits{
				Projects: 20, XL: 2, MemoryGB: 32, DiskGB: 200, EgressGB: 1000, Hosts: 5,
			},
		},
		ActiveMachines: activeMachines,
		TotalMachines:  len(d.machines),
		ActiveTunnels:  activeTunnels,
		PendingAsks:    pendingAsks,
		ActiveBridges:  activeBridges,
	}
}

func (d *demoBackend) Login(ctx context.Context, _ LoginRequest) (int, LoginResponse, error) {
	h := d.Health(ctx)
	return http.StatusOK, LoginResponse{
		Status: "authenticated",
		User:   h.User,
	}, nil
}

func (d *demoBackend) Logout(_ context.Context) error {
	d.mu.Lock()
	fleet := d.fleetSnapshotLocked()
	d.mu.Unlock()
	d.hub.Publish("fleet_updated", "", fleet)
	return nil
}

func (d *demoBackend) Fleet(_ context.Context) (FleetResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fleetSnapshotLocked(), nil
}

func (d *demoBackend) CreateMachine(_ context.Context, req CreateMachineRequest) (MachineActionResponse, error) {
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if name == "" || len(name) < 2 || len(name) > 32 {
		return MachineActionResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "Machine name must be 2 to 32 characters.", nil)
	}
	size := req.Size
	if size == "" {
		size = "small"
	}
	memMB, diskGB := sizeDefaults(size)
	if memMB == 0 {
		return MachineActionResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "Size must be tiny, small, large, or xl.", nil)
	}

	d.mu.Lock()
	if _, exists := d.machines[name]; exists {
		d.mu.Unlock()
		return MachineActionResponse{}, newHTTPError(http.StatusConflict, "conflict", fmt.Sprintf("Machine %q already exists.", name), nil)
	}
	now := nowRFC3339()
	placement := req.Placement
	if placement == "" {
		placement = "hosted"
	}
	m := &DesktopMachine{
		ID:                 newID(),
		Slug:               name,
		Name:               name,
		State:              "running",
		Size:               size,
		HostName:           req.Host,
		Placement:          placement,
		MemoryMB:           memMB,
		MemoryUsedMB:       512,
		DiskGB:             diskGB,
		DiskUsedGB:         2.1,
		NotifyWhenAway:     true,
		DefaultRepo:        req.Repo,
		GuestRuntime:       "erofs",
		BaseVersion:        "2026-12-14",
		AutoForwardEnabled: true,
		CreatedAt:          now,
		StartedAt:          &now,
	}
	d.machines[name] = m
	d.machineOrder = append(d.machineOrder, name)
	d.autoForward[name] = true
	d.bridges[name] = &BridgeStatus{Machine: name, State: "inactive", Allow: []string{}, RecentNavs: []BridgeNavEntry{}}
	d.browsers[name] = &BrowserStatus{
		Machine: name, Transport: "demo_rfb",
		RFBWSPath: "/desktop/v1/machines/" + name + "/browser/rfb",
		Width:     demoRFBWidth, Height: demoRFBHeight, IdleTimeoutS: 1800,
	}
	fleet := d.fleetSnapshotLocked()
	created := *d.machines[name]
	d.mu.Unlock()

	d.hub.Publish("fleet_updated", name, fleet)
	return MachineActionResponse{Machine: created, OpID: newID()}, nil
}

func (d *demoBackend) MachineAction(_ context.Context, id, action string, req MachineActionRequest) (MachineActionResponse, error) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return MachineActionResponse{}, err
	}
	now := nowRFC3339()
	switch action {
	case "start":
		if m.State == "running" && m.Resting == nil {
			d.mu.Unlock()
			return MachineActionResponse{}, newHTTPError(http.StatusConflict, "already_running", fmt.Sprintf("Machine %s is already running.", m.Slug), map[string]any{"machine": m.Slug, "state": m.State})
		}
		m.State = "running"
		m.Resting = nil
		m.MemoryUsedMB = m.MemoryMB / 3
		m.StartedAt = &now
	case "stop":
		if m.State == "stopped" {
			d.mu.Unlock()
			return MachineActionResponse{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is already stopped.", m.Slug), map[string]any{"machine": m.Slug, "state": m.State})
		}
		m.State = "stopped"
		m.Resting = nil
		m.MemoryUsedMB = 0
		m.StartedAt = nil
		d.forwards[m.Slug] = nil
		d.reverses[m.Slug] = nil
		if b := d.bridges[m.Slug]; b != nil {
			b.Active = false
			b.State = "inactive"
			b.AgentAttached = false
			b.StartedAt = nil
		}
		if br := d.browsers[m.Slug]; br != nil {
			br.Active = false
		}
	case "wake":
		if m.State != "running" {
			d.mu.Unlock()
			return MachineActionResponse{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
		}
		m.Resting = nil
		m.MemoryUsedMB = m.MemoryMB / 3
	case "freeze":
		if m.State != "running" {
			d.mu.Unlock()
			return MachineActionResponse{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
		}
		m.Resting = &MachineResting{Since: now, Tier: "frozen"}
		m.MemoryUsedMB = 0
		d.forwards[m.Slug] = nil
		if b := d.bridges[m.Slug]; b != nil {
			b.Active = false
			b.State = "inactive"
		}
	case "pause":
		if m.State != "running" {
			d.mu.Unlock()
			return MachineActionResponse{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
		}
		m.Resting = &MachineResting{Since: now, Tier: "paused"}
	case "restart":
		m.State = "running"
		m.Resting = nil
		m.MemoryUsedMB = m.MemoryMB / 3
		m.StartedAt = &now
	case "size":
		memMB, _ := sizeDefaults(req.Size)
		if memMB == 0 {
			d.mu.Unlock()
			return MachineActionResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "Size must be tiny, small, large, or xl.", nil)
		}
		m.Size = req.Size
		m.MemoryMB = memMB
		if m.State == "running" {
			m.Resting = nil
			m.MemoryUsedMB = memMB / 3
			m.StartedAt = &now
		}
	default:
		d.mu.Unlock()
		return MachineActionResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "Unknown lifecycle action.", nil)
	}

	fleet := d.fleetSnapshotLocked()
	tunnels := d.tunnelsSnapshotLocked("")
	updated := *m
	if m.Resting != nil {
		r := *m.Resting
		updated.Resting = &r
	}
	slug := m.Slug
	d.mu.Unlock()

	d.hub.Publish("fleet_updated", slug, fleet)
	if action == "stop" || action == "freeze" {
		d.hub.Publish("tunnel_updated", slug, tunnels)
	}
	d.hub.Publish("notification", slug, DesktopNotification{
		ID: newID(), Kind: "machine_state",
		Title: slug, Body: fmt.Sprintf("Machine %s: %s complete.", slug, action),
		Machine: slug, Urgency: "low", CreatedAt: nowRFC3339(),
	})
	return MachineActionResponse{Machine: updated, OpID: newID()}, nil
}

func (d *demoBackend) Tunnels(_ context.Context, machineFilter string) (TunnelsResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tunnelsSnapshotLocked(machineFilter), nil
}

func (d *demoBackend) SetAutoForward(_ context.Context, id string, enabled bool) (AutoForwardResponse, error) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return AutoForwardResponse{}, err
	}
	slug := m.Slug
	d.autoForward[slug] = enabled
	if !enabled {
		d.forwards[slug] = nil
	} else if m.State == "running" && m.Resting == nil && len(d.forwards[slug]) == 0 {
		d.forwards[slug] = []ForwardTunnel{
			{
				ID: slug + ":out:5173", Machine: slug, Direction: "guest_to_laptop",
				GuestPort: 5173, GuestHost: "127.0.0.1", LaptopPort: 5173, Remapped: false,
				Process: "vite", URL: "http://localhost:5173", Status: "active",
			},
		}
	}
	fwds := append([]ForwardTunnel{}, d.forwards[slug]...)
	tunnels := d.tunnelsSnapshotLocked("")
	fleet := d.fleetSnapshotLocked()
	d.mu.Unlock()

	d.hub.Publish("tunnel_updated", slug, tunnels)
	d.hub.Publish("fleet_updated", slug, fleet)
	return AutoForwardResponse{
		Machine:            slug,
		AutoForwardEnabled: enabled,
		Forwards:           fwds,
	}, nil
}

func (d *demoBackend) AddReverse(_ context.Context, id string, req AddReverseRequest) (AddReverseResponse, error) {
	machinePort := req.MachinePort
	if machinePort == 0 {
		machinePort = req.LaptopPort
	}
	if code, msg := cli.ValidateReversePort(machinePort, req.LaptopPort); code != "" {
		status := http.StatusBadRequest
		if code == "port_denied" {
			status = http.StatusForbidden
		}
		return AddReverseResponse{}, newHTTPError(status, code, msg, map[string]any{
			"laptop_port": req.LaptopPort, "machine_port": machinePort,
		})
	}

	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return AddReverseResponse{}, err
	}
	if m.State != "running" {
		d.mu.Unlock()
		return AddReverseResponse{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
	}
	slug := m.Slug
	if len(d.reverses[slug]) >= cli.ReverseMaxPorts() {
		d.mu.Unlock()
		return AddReverseResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", fmt.Sprintf("At most %d reverse ports per machine.", cli.ReverseMaxPorts()), nil)
	}
	for _, r := range d.reverses[slug] {
		if r.MachinePort == machinePort {
			d.mu.Unlock()
			return AddReverseResponse{}, newHTTPError(http.StatusConflict, "port_busy", fmt.Sprintf("Machine port %d is already lent.", machinePort), map[string]any{"machine_port": machinePort})
		}
	}
	proc := demoProcessName(req.LaptopPort)
	rev := ReverseTunnel{
		ID:          fmt.Sprintf("%s:in:%d", slug, machinePort),
		Machine:     slug,
		Direction:   "laptop_to_guest",
		MachinePort: machinePort,
		LaptopPort:  req.LaptopPort,
		Process:     proc,
		Status:      "active",
	}
	d.reverses[slug] = append(d.reverses[slug], rev)
	sort.Slice(d.reverses[slug], func(i, j int) bool { return d.reverses[slug][i].MachinePort < d.reverses[slug][j].MachinePort })
	tunnels := d.tunnelsSnapshotLocked("")
	fleet := d.fleetSnapshotLocked()
	d.mu.Unlock()

	d.hub.Publish("tunnel_updated", slug, tunnels)
	d.hub.Publish("fleet_updated", slug, fleet)
	return AddReverseResponse{Reverse: rev}, nil
}

func (d *demoBackend) DeleteReverse(_ context.Context, id string, port int) (DeleteReverseResponse, error) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return DeleteReverseResponse{}, err
	}
	slug := m.Slug
	list := d.reverses[slug]
	found := false
	next := make([]ReverseTunnel, 0, len(list))
	for _, r := range list {
		if r.MachinePort == port {
			found = true
			continue
		}
		next = append(next, r)
	}
	if !found {
		d.mu.Unlock()
		return DeleteReverseResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Reverse port %d not found on %s.", port, slug), nil)
	}
	d.reverses[slug] = next
	tunnels := d.tunnelsSnapshotLocked("")
	fleet := d.fleetSnapshotLocked()
	d.mu.Unlock()

	d.hub.Publish("tunnel_updated", slug, tunnels)
	d.hub.Publish("fleet_updated", slug, fleet)
	return DeleteReverseResponse{OK: true, Machine: slug, MachinePort: port}, nil
}

func (d *demoBackend) BridgeStatus(_ context.Context, id string) (BridgeStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		return BridgeStatus{}, err
	}
	return cloneBridgeStatus(d.bridges[m.Slug]), nil
}

func (d *demoBackend) BridgeStart(_ context.Context, id string, req BridgeStartRequest) (BridgeStatus, error) {
	allow, err := cli.ValidateBridgeAllow(req.Allow)
	if err != nil {
		return BridgeStatus{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
	}
	if err := cli.ValidateBridgeCDPURL(req.CDP); err != nil {
		return BridgeStatus{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
	}
	if allow == nil {
		allow = []string{}
	}

	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return BridgeStatus{}, err
	}
	if m.State != "running" {
		d.mu.Unlock()
		return BridgeStatus{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
	}
	slug := m.Slug
	b := d.bridges[slug]
	if b.Active {
		if req.UpdateAllow {
			b.Allow = allow
			status := cloneBridgeStatus(b)
			d.mu.Unlock()
			d.hub.Publish("bridge_updated", slug, BridgeEvent{Status: status})
			return status, nil
		}
		d.mu.Unlock()
		return BridgeStatus{}, newHTTPError(http.StatusConflict, "bridge_held", fmt.Sprintf("Bridge to %s is already open.", slug), nil)
	}
	now := nowRFC3339()
	nav := BridgeNavEntry{
		Timestamp: now,
		Place:     "github.com/Heracraft/repose",
		Blocked:   false,
	}
	b.Active = true
	b.State = "active"
	b.Browser = "Chrome 144"
	b.SwitchMode = req.CDP == ""
	b.Allow = allow
	b.AgentAttached = true
	b.StartedAt = &now
	b.Error = ""
	b.RecentNavs = append(b.RecentNavs, nav)
	if len(b.RecentNavs) > 200 {
		b.RecentNavs = b.RecentNavs[len(b.RecentNavs)-200:]
	}
	status := cloneBridgeStatus(b)
	fleet := d.fleetSnapshotLocked()
	d.mu.Unlock()

	d.hub.Publish("bridge_updated", slug, BridgeEvent{Status: status, Nav: &nav})
	d.hub.Publish("fleet_updated", slug, fleet)
	return status, nil
}

func (d *demoBackend) BridgeStop(_ context.Context, id string) (BridgeStatus, error) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return BridgeStatus{}, err
	}
	slug := m.Slug
	b := d.bridges[slug]
	b.Active = false
	b.State = "inactive"
	b.AgentAttached = false
	b.StartedAt = nil
	b.Error = ""
	status := cloneBridgeStatus(b)
	fleet := d.fleetSnapshotLocked()
	d.mu.Unlock()

	d.hub.Publish("bridge_updated", slug, BridgeEvent{Status: status})
	d.hub.Publish("fleet_updated", slug, fleet)
	return status, nil
}

func (d *demoBackend) BrowserStart(_ context.Context, id string) (BrowserStatus, error) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return BrowserStatus{}, err
	}
	if m.State != "running" {
		d.mu.Unlock()
		return BrowserStatus{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
	}
	br := d.browsers[m.Slug]
	br.Active = true
	status := *br
	fleet := d.fleetSnapshotLocked()
	slug := m.Slug
	d.mu.Unlock()

	d.hub.Publish("browser_updated", slug, status)
	d.hub.Publish("fleet_updated", slug, fleet)
	return status, nil
}

func (d *demoBackend) BrowserStop(_ context.Context, id string) (BrowserStatus, error) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		return BrowserStatus{}, err
	}
	br := d.browsers[m.Slug]
	br.Active = false
	status := *br
	fleet := d.fleetSnapshotLocked()
	slug := m.Slug
	d.mu.Unlock()

	d.hub.Publish("browser_updated", slug, status)
	d.hub.Publish("fleet_updated", slug, fleet)
	return status, nil
}

func (d *demoBackend) BrowserRFB(w http.ResponseWriter, r *http.Request, id string) {
	d.mu.Lock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.Unlock()
		writeHTTPError(w, err)
		return
	}
	if m.State != "running" {
		d.mu.Unlock()
		writeError(w, http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", m.Slug, m.State), map[string]any{"machine": m.Slug, "state": m.State})
		return
	}
	slug := m.Slug
	d.browsers[slug].Active = true
	d.mu.Unlock()

	serveDemoRFB(w, r, slug, func(delta int) {
		d.mu.Lock()
		br := d.browsers[slug]
		br.ActiveViewers += delta
		if br.ActiveViewers < 0 {
			br.ActiveViewers = 0
		}
		snap := *br
		d.mu.Unlock()
		d.hub.Publish("browser_updated", slug, snap)
	})
}

func (d *demoBackend) OpenEditor(_ context.Context, id string, req OpenEditorRequest) (OpenEditorResponse, error) {
	edName, label, isLink, err := cli.ResolveEditorMeta(req.Editor)
	if err != nil {
		return OpenEditorResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
	}
	d.mu.RLock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.RUnlock()
		return OpenEditorResponse{}, err
	}
	slug := m.Slug
	d.mu.RUnlock()

	checkout := strings.TrimSpace(req.Checkout)
	if checkout == "" {
		checkout = slug
	}
	res := OpenEditorResponse{
		OK:       true,
		Machine:  slug,
		Editor:   edName,
		Label:    label,
		Host:     slug + ".repose",
		Dir:      "/home/dev/" + checkout,
		Launched: true,
	}
	if isLink {
		res.Link = cli.ClaudeDesktopLink(slug, checkout)
	}
	return res, nil
}

func (d *demoBackend) Asks(_ context.Context, machineFilter, stateFilter string) (AsksResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asksSnapshotLocked(machineFilter, stateFilter), nil
}

func (d *demoBackend) ReplyAsk(_ context.Context, askID string, req AskReplyRequest) (AskReplyResponse, error) {
	// Zero secret material if present (privacy invariant: never log or return).
	if req.SecretValueB64 != "" {
		if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.SecretValueB64)); err != nil {
			return AskReplyResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "secret_value_b64 must be valid base64.", nil)
		} else {
			for i := range raw {
				raw[i] = 0
			}
		}
	}

	d.mu.Lock()
	a, ok := d.asks[askID]
	if !ok {
		d.mu.Unlock()
		return AskReplyResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Ask %q not found.", askID), nil)
	}
	if a.State != "pending" {
		d.mu.Unlock()
		return AskReplyResponse{}, newHTTPError(http.StatusConflict, "conflict", "Ask is no longer pending.", map[string]any{"state": a.State})
	}
	if a.Kind == "connector_grant" && req.Decision == "grant" && a.Grant != nil && a.Grant.Confirm {
		d.mu.Unlock()
		return AskReplyResponse{}, newHTTPError(http.StatusForbidden, "forbidden", "This grant requires web confirmation.", map[string]any{
			"confirm_url": cli.QuestionsDashboardURL(),
		})
	}

	switch req.Decision {
	case "dismiss":
		a.State = "cancelled"
	case "grant", "deny", "answer", "allow_once", "allow_session":
		if a.Kind == "secret" && req.Decision == "answer" && strings.TrimSpace(req.SecretValueB64) == "" {
			d.mu.Unlock()
			return AskReplyResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "secret_value_b64 is required.", nil)
		}
		a.State = "answered"
	default:
		d.mu.Unlock()
		return AskReplyResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", fmt.Sprintf("Unsupported decision %q.", req.Decision), nil)
	}

	updated := *a
	machine := a.Machine
	asksSnap := d.asksSnapshotLocked("", "pending")
	fleetSnap := d.fleetSnapshotLocked()
	d.mu.Unlock()

	d.hub.Publish("ask_updated", machine, asksSnap)
	d.hub.Publish("fleet_updated", machine, fleetSnap)
	return AskReplyResponse{Ask: updated, OK: true}, nil
}

// ---------- Demo Workspace API, SSE & Interactive PTY ----------

func (d *demoBackend) ProxyWorkspace(w http.ResponseWriter, r *http.Request, id, rest string) {
	d.mu.RLock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.RUnlock()
		writeHTTPError(w, err)
		return
	}
	slug := m.Slug
	d.mu.RUnlock()

	kind, targetPath, _ := rewriteWorkspacePath(slug, rest, r.URL.RawQuery)
	switch kind {
	case "sse":
		d.wsHub.ServeHTTP(w, r)
		return
	case "pty":
		d.serveDemoPTY(w, r, slug)
		return
	case "browser":
		d.BrowserRFB(w, r, slug)
		return
	}

	d.handleDemoWorkspaceHTTP(w, r, slug, targetPath)
}

func (d *demoBackend) handleDemoWorkspaceHTTP(w http.ResponseWriter, r *http.Request, slug, targetPath string) {
	p := path.Clean("/" + strings.TrimPrefix(targetPath, "/"))

	// GET /api/v1/health
	if r.Method == http.MethodGet && p == "/api/v1/health" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "mode": "demo", "version": d.version, "local_machine": slug,
		})
		return
	}
	// GET /api/v1/fleet
	if r.Method == http.MethodGet && p == "/api/v1/fleet" {
		fleet, _ := d.Fleet(r.Context())
		writeJSON(w, http.StatusOK, fleet)
		return
	}
	// GET /api/v1/threads
	if r.Method == http.MethodGet && p == "/api/v1/threads" {
		machineQ := r.URL.Query().Get("machine")
		d.mu.RLock()
		items := make([]map[string]any, 0, len(d.threadOrder))
		for _, tid := range d.threadOrder {
			th := d.threads[tid]
			if th == nil {
				continue
			}
			if machineQ != "" && th.Machine != machineQ {
				continue
			}
			items = append(items, threadSummaryMap(th))
		}
		d.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"threads": items})
		return
	}
	// POST /api/v1/threads (top-level shorthand -> delegates to machine thread create)
	if r.Method == http.MethodPost && p == "/api/v1/threads" {
		d.handleDemoCreateThread(w, r, slug)
		return
	}
	// POST /api/v1/git/commit (top-level shorthand -> delegates to machine git commit)
	if r.Method == http.MethodPost && p == "/api/v1/git/commit" {
		d.handleDemoGitCommit(w, r, slug)
		return
	}

	// Routes under /api/v1/machines/{m}/...
	prefix := "/api/v1/machines/"
	if !strings.HasPrefix(p, prefix) {
		writeError(w, http.StatusNotFound, "not_found", "Workspace endpoint not found in demo mode.", nil)
		return
	}
	afterMachine := strings.TrimPrefix(p, prefix)
	machineSeg, sub, hasSub := strings.Cut(afterMachine, "/")
	if machineSeg == "" {
		machineSeg = slug
	}
	if !hasSub {
		writeError(w, http.StatusNotFound, "not_found", "Workspace endpoint not found.", nil)
		return
	}

	switch {
	case sub == "threads" && r.Method == http.MethodGet:
		d.mu.RLock()
		items := make([]map[string]any, 0)
		for _, tid := range d.threadOrder {
			if th := d.threads[tid]; th != nil && th.Machine == machineSeg {
				items = append(items, threadSummaryMap(th))
			}
		}
		d.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"threads": items})
		return

	case sub == "threads" && r.Method == http.MethodPost:
		d.handleDemoCreateThread(w, r, machineSeg)
		return

	case sub == "threads/search" && r.Method == http.MethodGet:
		q := r.URL.Query()
		limit := 0
		if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
			if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
				limit = n
			}
		}
		parseBool := func(raw string) bool {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "1", "true", "yes", "on":
				return true
			default:
				return false
			}
		}
		d.mu.RLock()
		details := make([]workspace.ThreadDetail, 0, len(d.threadOrder))
		for _, tid := range d.threadOrder {
			th := d.threads[tid]
			if th == nil || th.Machine != machineSeg {
				continue
			}
			details = append(details, d.demoThreadToDetailLocked(th))
		}
		d.mu.RUnlock()
		res, err := workspace.SearchThreadDetails(r.Context(), details, q.Get("q"), workspace.ThreadSearchOptions{
			Scope:         workspace.NormalizeSearchScope(q.Get("scope")),
			CaseSensitive: parseBool(q.Get("case")),
			WholeWord:     parseBool(q.Get("word")),
			Regex:         parseBool(q.Get("regex")),
			Limit:         limit,
			NoSnippets:    strings.TrimSpace(q.Get("snippets")) == "0",
		})
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_query", err.Error(), nil)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return

	case sub == "threads/digests" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, workspace.ThreadDigestsResponse{Digests: d.demoDigests(machineSeg)})
		return

	case sub == "threads/find" && r.Method == http.MethodPost:
		d.findThreads(w, r, machineSeg)
		return

	case strings.HasPrefix(sub, "threads/"):
		restThread := strings.TrimPrefix(sub, "threads/")
		tid, action, _ := strings.Cut(restThread, "/")
		d.mu.RLock()
		th, ok := d.threads[tid]
		d.mu.RUnlock()
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "Thread not found.", nil)
			return
		}
		switch {
		case action == "" && r.Method == http.MethodGet:
			d.mu.RLock()
			cp := cloneDemoThread(th)
			d.mu.RUnlock()
			writeJSON(w, http.StatusOK, cp)
			return

		case action == "messages" && r.Method == http.MethodPost:
			var body struct {
				Text   string `json:"text"`
				Prompt string `json:"prompt"`
			}
			if err := decodeJSONBody(r, &body, false); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid message body.", nil)
				return
			}
			prompt := strings.TrimSpace(body.Text)
			if prompt == "" {
				prompt = strings.TrimSpace(body.Prompt)
			}
			if prompt == "" {
				writeError(w, http.StatusBadRequest, "invalid_argument", "Message text is required.", nil)
				return
			}
			turn := d.startDemoTurn(tid, prompt)
			if r.URL.Query().Get("view") == "delta" {
				d.mu.RLock()
				summary := threadSummaryMap(d.threads[tid])
				d.mu.RUnlock()
				writeJSON(w, http.StatusAccepted, map[string]any{
					"summary":           summary,
					"turn":              turn,
					"queue":             []any{},
					"pending_approvals": []any{},
				})
				return
			}
			d.mu.RLock()
			cp := cloneDemoThread(d.threads[tid])
			d.mu.RUnlock()
			writeJSON(w, http.StatusAccepted, cp)
			return

		case action == "rewind" && r.Method == http.MethodPost:
			var body struct {
				TurnIndex int `json:"turn_index"`
			}
			if err := decodeJSONBody(r, &body, true); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid rewind body.", nil)
				return
			}
			d.mu.Lock()
			keep := body.TurnIndex + 1
			if keep < 0 {
				keep = 0
			}
			if keep > len(th.Turns) {
				keep = len(th.Turns)
			}
			th.Turns = th.Turns[:keep]
			th.TurnCount = len(th.Turns)
			th.Status = "idle"
			th.StatusLine = ""
			th.UpdatedAt = nowRFC3339()
			cp := cloneDemoThread(th)
			summary := threadSummaryMap(th)
			d.mu.Unlock()
			d.emitDemoWorkspaceEvent(machineSeg, "thread.updated", map[string]any{"summary": summary})
			writeJSON(w, http.StatusOK, cp)
			return

		case action == "cancel" && r.Method == http.MethodPost:
			d.mu.Lock()
			th.Status = "idle"
			if len(th.Turns) > 0 {
				th.Turns[len(th.Turns)-1].Streaming = false
			}
			summary := threadSummaryMap(th)
			d.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"summary": summary, "ok": true})
			return

		case action == "" && r.Method == http.MethodDelete:
			d.mu.Lock()
			delete(d.threads, tid)
			next := make([]string, 0, len(d.threadOrder))
			for _, id := range d.threadOrder {
				if id != tid {
					next = append(next, id)
				}
			}
			d.threadOrder = next
			d.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}

	case sub == "git" && r.Method == http.MethodGet:
		d.mu.RLock()
		st := d.demoGitStateLocked(machineSeg)
		d.mu.RUnlock()
		writeJSON(w, http.StatusOK, st)
		return

	case sub == "git/stage" && r.Method == http.MethodPost:
		var body workspace.GitStageRequest
		if err := decodeJSONBody(r, &body, false); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid git stage body.", nil)
			return
		}
		pathSet := make(map[string]bool, len(body.Paths))
		for _, fp := range body.Paths {
			pathSet[fp] = true
		}
		d.mu.Lock()
		files := d.gitFiles[machineSeg]
		next := make([]workspace.GitFileChange, 0, len(files))
		for _, f := range files {
			match := len(pathSet) == 0 || pathSet[f.Path]
			if match {
				switch body.Action {
				case "stage":
					f.Staged = true
				case "unstage":
					f.Staged = false
				case "discard":
					continue
				}
			}
			next = append(next, f)
		}
		d.gitFiles[machineSeg] = next
		st := d.demoGitStateLocked(machineSeg)
		d.mu.Unlock()
		d.emitDemoWorkspaceEvent(machineSeg, "git.updated", st)
		writeJSON(w, http.StatusOK, st)
		return

	case sub == "git/commit" && r.Method == http.MethodPost:
		d.handleDemoGitCommit(w, r, machineSeg)
		return

	case sub == "git/ship" && r.Method == http.MethodPost:
		var body workspace.GitShipRequest
		if err := decodeJSONBody(r, &body, true); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid git ship body.", nil)
			return
		}
		action := body.Action
		if action == "" {
			action = "commit"
		}
		msg := strings.TrimSpace(body.Message)
		if msg == "" {
			msg = "Demo commit"
		}
		sha := strings.ReplaceAll(newID(), "-", "")[:8]
		d.mu.Lock()
		if strings.Contains(action, "commit") {
			d.gitFiles[machineSeg] = nil
			d.gitAhead[machineSeg]++
		}
		if strings.Contains(action, "push") {
			d.gitAhead[machineSeg] = 0
		}
		st := d.demoGitStateLocked(machineSeg)
		d.mu.Unlock()
		d.emitDemoWorkspaceEvent(machineSeg, "git.updated", st)
		writeJSON(w, http.StatusOK, workspace.GitShipResponse{
			Action:        action,
			Branch:        "experimental/native-app",
			CommitSHA:     sha,
			CommitSummary: msg,
			Pushed:        strings.Contains(action, "push"),
		})
		return

	case sub == "git/diff" && r.Method == http.MethodGet:
		filePath := strings.TrimSpace(r.URL.Query().Get("path"))
		if filePath == "" {
			filePath = "internal/desktopd/server.go"
		}
		writeJSON(w, http.StatusOK, d.demoGitDiff(filePath))
		return

	case sub == "git/branches" && r.Method == http.MethodGet:
		d.mu.RLock()
		ahead := d.gitAhead[machineSeg]
		dirty := len(d.gitFiles[machineSeg])
		d.mu.RUnlock()
		wtPath := "/home/dev/" + machineSeg
		writeJSON(w, http.StatusOK, workspace.GitBranchesResponse{
			IsGitRepo:      true,
			Worktree:       wtPath,
			CurrentBranch:  "experimental/native-app",
			DefaultBranch:  "main",
			HasRemote:      true,
			Ahead:          ahead,
			Behind:         0,
			AheadOfDefault: ahead,
			Branches: []workspace.GitBranchInfo{
				{Name: "main", IsDefault: true},
				{Name: "experimental/native-app", IsCurrent: true, WorktreePath: wtPath, Upstream: "origin/experimental/native-app", Ahead: ahead},
			},
			Worktrees: []workspace.Worktree{
				{Path: wtPath, Name: machineSeg, Branch: "experimental/native-app", IsPrimary: true, DirtyCount: dirty},
			},
		})
		return

	case sub == "fs" && r.Method == http.MethodGet:
		reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
		fsResp, err := d.demoFSResponse(machineSeg, reqPath)
		if err != nil {
			writeHTTPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, fsResp)
		return

	case sub == "ports" && r.Method == http.MethodGet:
		d.mu.RLock()
		fwds := d.forwards[machineSeg]
		ports := make([]map[string]any, 0, len(fwds))
		for _, f := range fwds {
			ports = append(ports, map[string]any{
				"port": f.GuestPort, "process": f.Process, "url": f.URL, "status": f.Status,
			})
		}
		d.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"machine": machineSeg, "ports": ports})
		return

	case sub == "terminals" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"terminals": []map[string]any{
				{"id": machineSeg + ":0", "name": "shell", "cwd": "/home/dev/" + machineSeg, "command": "bash", "active": true},
			},
		})
		return

	case sub == "agents" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"agents": []map[string]any{
				{"kind": "claude", "available": true, "default_model": "claude-sonnet-4-5"},
				{"kind": "codex", "available": true, "default_model": "gpt-5.2-codex"},
				{"kind": "gemini", "available": true, "default_model": "gemini-2.5-pro"},
			},
		})
		return

	case sub == "governance" && r.Method == http.MethodGet:
		asks, _ := d.Asks(r.Context(), machineSeg, "pending")
		writeJSON(w, http.StatusOK, map[string]any{
			"machine":           machineSeg,
			"pending_approvals": asks.Asks,
			"grants":            []any{},
			"triggers":          []any{},
		})
		return
	}

	writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("Demo workspace route %s %s not implemented.", r.Method, p), nil)
}

// startDemoTurn appends a streaming turn and pushes realistic SSE delta frames
// to both the workspace SSE stream and the daemon's /desktop/v1/events hub.
func (d *demoBackend) demoThreadToDetailLocked(th *demoThread) workspace.ThreadDetail {
	turns := make([]workspace.Turn, 0, len(th.Turns))
	for _, t := range th.Turns {
		steps := make([]workspace.ToolStep, 0, len(t.Steps))
		for _, st := range t.Steps {
			steps = append(steps, workspace.ToolStep{
				ID:         st.ID,
				Kind:       st.Kind,
				Label:      st.Label,
				Summary:    st.Summary,
				Command:    st.Command,
				FilePath:   st.FilePath,
				Output:     st.Output,
				ExitCode:   st.ExitCode,
				Status:     st.Status,
				DurationMs: int64(st.DurationMS),
			})
		}
		turns = append(turns, workspace.Turn{
			ID:            t.ID,
			Index:         t.Index,
			Prompt:        t.Prompt,
			AccessMode:    workspace.AccessMode(t.AccessMode),
			CreatedAt:     t.CreatedAt,
			DurationMs:    int64(t.DurationMS),
			Steps:         steps,
			AssistantMD:   t.AssistantMD,
			Streaming:     t.Streaming,
			EditedFiles:   t.EditedFiles,
			ExecutedModel: t.ExecutedModel,
			ContextTokens: int64(t.ContextTokens),
			OutputTokens:  int64(t.OutputTokens),
		})
	}
	return workspace.ThreadDetail{
		ThreadSummary: workspace.ThreadSummary{
			ID:            th.ID,
			Machine:       th.Machine,
			Title:         th.Title,
			Agent:         workspace.AgentKind(th.Agent),
			Model:         th.Model,
			Effort:        workspace.EffortLevel(th.Effort),
			Worktree:      th.Worktree,
			Branch:        th.Branch,
			AccessMode:    workspace.AccessMode(th.AccessMode),
			Bucket:        workspace.ThreadBucket(th.Bucket),
			Status:        th.Status,
			StatusLine:    th.StatusLine,
			Pinned:        th.Pinned,
			Settled:       th.Settled,
			DiffAdditions: th.DiffAdditions,
			DiffDeletions: th.DiffDeletions,
			TurnCount:     th.TurnCount,
			ContextTokens: int64(th.ContextTokens),
			OutputTokens:  int64(th.OutputTokens),
			UpdatedAt:     th.UpdatedAt,
		},
		Turns: turns,
	}
}

func (d *demoBackend) startDemoTurn(tid, prompt string) demoTurn {
	d.mu.Lock()
	th := d.threads[tid]
	now := nowRFC3339()
	turnIdx := len(th.Turns)
	turn := demoTurn{
		ID:            newID(),
		Index:         turnIdx,
		Prompt:        prompt,
		AccessMode:    th.AccessMode,
		CreatedAt:     now,
		Steps:         []demoToolStep{{ID: newID(), Kind: "think", Label: "Planning response", Status: "running"}},
		AssistantMD:   "",
		Streaming:     true,
		EditedFiles:   []string{},
		ExecutedModel: th.Model,
		ContextTokens: th.ContextTokens + 180,
	}
	th.Turns = append(th.Turns, turn)
	th.TurnCount = len(th.Turns)
	th.Status = "working"
	th.StatusLine = "Working on response..."
	th.UpdatedAt = now
	machine := th.Machine
	retTurn := cloneDemoTurn(turn)
	d.mu.Unlock()

	publishWS := func(evType string, payload any) {
		wsEv := map[string]any{
			"type":    evType,
			"machine": machine,
			"payload": payload,
		}
		d.wsHub.Publish(evType, machine, payload)
		d.hub.Publish("workspace_event", machine, wsEv)
	}

	go func() {
		chunks := []string{
			"Running in **demo mode** on `" + machine + "`. ",
			"Received your request and verified tunnels, asks, and RFB streaming are live.\n\n",
			"- Daemon SSE fan-out: **connected**\n",
			"- Workspace state mutation: **active**\n",
		}
		for i, chunk := range chunks {
			select {
			case <-d.ctx.Done():
				return
			case <-time.After(60 * time.Millisecond):
			}
			d.mu.Lock()
			cur, ok := d.threads[tid]
			if !ok || turnIdx >= len(cur.Turns) {
				d.mu.Unlock()
				return
			}
			cur.Turns[turnIdx].AssistantMD += chunk
			cur.Turns[turnIdx].OutputTokens += 24
			cur.OutputTokens += 24
			if i == 0 && len(cur.Turns[turnIdx].Steps) > 0 {
				cur.Turns[turnIdx].Steps[0].Status = "ok"
				cur.Turns[turnIdx].Steps[0].DurationMS = 60
			}
			cur.UpdatedAt = nowRFC3339()
			tCopy := cloneDemoTurn(cur.Turns[turnIdx])
			summary := threadSummaryMap(cur)
			d.mu.Unlock()

			publishWS("thread.delta", map[string]any{
				"thread_id": tid,
				"turn":      tCopy,
				"delta":     chunk,
				"summary":   summary,
			})
		}

		d.mu.Lock()
		cur, ok := d.threads[tid]
		if !ok || turnIdx >= len(cur.Turns) {
			d.mu.Unlock()
			return
		}
		cur.Turns[turnIdx].Streaming = false
		cur.Turns[turnIdx].DurationMS = 280
		cur.Status = "idle"
		cur.StatusLine = ""
		cur.UpdatedAt = nowRFC3339()
		summary := threadSummaryMap(cur)
		tCopy := cloneDemoTurn(cur.Turns[turnIdx])
		d.mu.Unlock()

		publishWS("thread.updated", map[string]any{
			"summary": summary,
			"turn":    tCopy,
		})
		d.hub.Publish("notification", machine, DesktopNotification{
			ID: newID(), Kind: "turn_done",
			Title: machine + " · " + cur.Agent, Body: "Turn completed.",
			Machine: machine, ThreadID: tid, Urgency: "low", CreatedAt: nowRFC3339(),
		})
	}()

	return retTurn
}

func cloneDemoTurn(t demoTurn) demoTurn {
	cp := t
	cp.Steps = append([]demoToolStep(nil), t.Steps...)
	cp.EditedFiles = append([]string(nil), t.EditedFiles...)
	return cp
}

// serveDemoPTY implements an interactive simulated bash shell over WebSocket
// matching docs/interfaces/desktop-daemon.md §11.
func (d *demoBackend) serveDemoPTY(w http.ResponseWriter, r *http.Request, slug string) {
	conn, brw, err := wsframe.Accept(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return
	}
	defer func() { _ = conn.Close() }()

	var writeMu sync.Mutex
	writeBin := func(data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, werr := conn.Write(wsframe.Encode(wsframe.OpBinary, data, false))
		return werr
	}

	prompt := fmt.Sprintf("\x1b[32mdev@%s\x1b[0m:\x1b[34m~/%s\x1b[0m$ ", slug, slug)
	_ = writeBin([]byte(fmt.Sprintf("Repose demo shell (%s) — type 'help', 'ls', 'git status', or 'exit'.\r\n%s", slug, prompt)))

	done := make(chan struct{})
	defer close(done)

	// 25s ping keepalive per spec §11.
	go func() {
		tick := time.NewTicker(25 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-d.ctx.Done():
				_ = conn.Close()
				return
			case <-tick.C:
				writeMu.Lock()
				_, perr := conn.Write(wsframe.Encode(wsframe.OpPing, nil, false))
				writeMu.Unlock()
				if perr != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	var lineBuf []byte
	for {
		op, payload, _, err := wsframe.ReadMessage(brw.Reader, 256<<10, func(f wsframe.Frame) error {
			switch f.Op {
			case wsframe.OpPing:
				writeMu.Lock()
				defer writeMu.Unlock()
				_, werr := conn.Write(wsframe.Encode(wsframe.OpPong, f.Payload, false))
				return werr
			case wsframe.OpClose:
				return context.Canceled
			}
			return nil
		})
		if err != nil {
			return
		}

		// Handle JSON resize control messages sent as text frames.
		if op == wsframe.OpText {
			var ctrl struct {
				Type string `json:"type"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(payload, &ctrl) == nil && ctrl.Type == "resize" {
				continue
			}
		}

		for _, b := range payload {
			switch b {
			case '\r', '\n':
				cmd := strings.TrimSpace(string(lineBuf))
				lineBuf = lineBuf[:0]
				_ = writeBin([]byte("\r\n"))
				switch cmd {
				case "":
				case "exit", "logout":
					_ = writeBin([]byte("logout\r\n"))
					return
				case "help":
					_ = writeBin([]byte("Demo commands: help, ls, pwd, uname -a, git status, clear, exit\r\n"))
				case "ls":
					_ = writeBin([]byte("README.md  apps/  cmd/  docs/  go.mod  internal/\r\n"))
				case "pwd":
					_ = writeBin([]byte("/home/dev/" + slug + "\r\n"))
				case "uname -a":
					_ = writeBin([]byte("Linux " + slug + " 6.12.0-repose #1 SMP x86_64 GNU/Linux\r\n"))
				case "git status":
					_ = writeBin([]byte("On branch experimental/native-app\r\nChanges to be committed:\r\n  new file: internal/desktopd/server.go\r\n"))
				case "clear":
					_ = writeBin([]byte("\x1b[2J\x1b[H"))
				default:
					_ = writeBin([]byte(fmt.Sprintf("demo: %s\r\n", cmd)))
				}
				_ = writeBin([]byte(prompt))
			case 0x03: // Ctrl-C
				lineBuf = lineBuf[:0]
				_ = writeBin([]byte("^C\r\n" + prompt))
			case 0x0c: // Ctrl-L
				_ = writeBin([]byte("\x1b[2J\x1b[H" + prompt + string(lineBuf)))
			case 0x7f, 0x08: // Backspace
				if len(lineBuf) > 0 {
					lineBuf = lineBuf[:len(lineBuf)-1]
					_ = writeBin([]byte("\b \b"))
				}
			default:
				if b >= 0x20 && b < 0x7f {
					lineBuf = append(lineBuf, b)
					_ = writeBin([]byte{b})
				}
			}
		}
	}
}

func (d *demoBackend) emitDemoWorkspaceEvent(machine, evType string, payload any) {
	wsEv := map[string]any{
		"type":    evType,
		"machine": machine,
		"payload": payload,
	}
	d.wsHub.Publish(evType, machine, payload)
	d.hub.Publish("workspace_event", machine, wsEv)
}

func (d *demoBackend) handleDemoCreateThread(w http.ResponseWriter, r *http.Request, machineSeg string) {
	var body struct {
		Title      string `json:"title"`
		Agent      string `json:"agent"`
		Model      string `json:"model"`
		Effort     string `json:"effort"`
		Worktree   string `json:"worktree"`
		Prompt     string `json:"prompt"`
		AccessMode string `json:"access_mode"`
	}
	if err := decodeJSONBody(r, &body, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid create thread body.", nil)
		return
	}
	if body.Agent == "" {
		body.Agent = "claude"
	}
	if body.Model == "" {
		body.Model = "claude-sonnet-4-5"
	}
	if body.AccessMode == "" {
		body.AccessMode = "supervised"
	}
	if body.Title == "" {
		if p := strings.TrimSpace(body.Prompt); p != "" {
			if len(p) > 48 {
				body.Title = p[:48] + "..."
			} else {
				body.Title = p
			}
		} else {
			body.Title = "New demo thread"
		}
	}
	wt := strings.TrimSpace(body.Worktree)
	if wt == "" {
		wt = "/home/dev/" + machineSeg
	}
	now := nowRFC3339()
	tid := newID()
	th := &demoThread{
		ID: tid, Machine: machineSeg, Title: body.Title, Agent: body.Agent, Model: body.Model,
		Effort: body.Effort, Worktree: wt, Branch: "experimental/native-app",
		AccessMode: body.AccessMode, Bucket: "active", Status: "idle",
		CreatedAt: now, UpdatedAt: now,
		Turns: []demoTurn{}, Queue: []map[string]any{}, Approvals: []map[string]any{},
	}
	d.mu.Lock()
	d.threads[tid] = th
	d.threadOrder = append([]string{tid}, d.threadOrder...)
	d.recomputeCountsLocked()
	d.mu.Unlock()
	if strings.TrimSpace(body.Prompt) != "" {
		d.startDemoTurn(tid, body.Prompt)
	}
	d.mu.RLock()
	out := cloneDemoThread(d.threads[tid])
	summary := threadSummaryMap(d.threads[tid])
	d.mu.RUnlock()
	d.emitDemoWorkspaceEvent(machineSeg, "thread.updated", map[string]any{"summary": summary})
	writeJSON(w, http.StatusCreated, out)
}

func (d *demoBackend) handleDemoGitCommit(w http.ResponseWriter, r *http.Request, machineSeg string) {
	var body workspace.GitCommitRequest
	if err := decodeJSONBody(r, &body, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid git commit body.", nil)
		return
	}
	msg := strings.TrimSpace(body.Message)
	if msg == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Commit message is required.", nil)
		return
	}
	d.mu.Lock()
	files := d.gitFiles[machineSeg]
	hasStaged := false
	for _, f := range files {
		if f.Staged {
			hasStaged = true
			break
		}
	}
	var remaining []workspace.GitFileChange
	if hasStaged {
		for _, f := range files {
			if !f.Staged {
				remaining = append(remaining, f)
			}
		}
	}
	d.gitFiles[machineSeg] = remaining
	d.gitAhead[machineSeg]++
	st := d.demoGitStateLocked(machineSeg)
	d.mu.Unlock()

	sha := strings.ReplaceAll(newID(), "-", "")[:8]
	summary := strings.Split(msg, "\n")[0]
	d.emitDemoWorkspaceEvent(machineSeg, "git.updated", st)
	writeJSON(w, http.StatusOK, workspace.GitCommitResponse{
		SHA:     sha,
		Summary: summary,
	})
}

func (d *demoBackend) demoGitStateLocked(machineSeg string) workspace.GitState {
	wtPath := "/home/dev/" + machineSeg
	files := make([]workspace.GitFileChange, len(d.gitFiles[machineSeg]))
	copy(files, d.gitFiles[machineSeg])
	tracked, untracked := 0, 0
	for _, f := range files {
		if f.Status == "?" || f.Status == "untracked" {
			untracked++
		} else {
			tracked++
		}
	}
	return workspace.GitState{
		Worktrees: []workspace.Worktree{
			{
				Path:       wtPath,
				Name:       machineSeg,
				Branch:     "experimental/native-app",
				IsPrimary:  true,
				DirtyCount: len(files),
			},
		},
		ActiveWorktree: wtPath,
		Files:          files,
		TrackedCount:   tracked,
		UntrackedCount: untracked,
		Ahead:          d.gitAhead[machineSeg],
		Behind:         0,
	}
}

func (d *demoBackend) demoGitDiff(filePath string) workspace.GitDiffResponse {
	switch filePath {
	case "internal/desktopd/rfb.go":
		oldC := "package desktopd\n\nif incremental && !state.dirty {\n\tcontinue\n}\n"
		newC := "package desktopd\n\nif incremental && !state.dirty {\n\tstate.pendingUpdate = true\n\tstate.pendingX, state.pendingY = rx, ry\n\tstate.pendingW, state.pendingH = rw, rh\n\tcontinue\n}\n"
		unified := "--- a/internal/desktopd/rfb.go\n+++ b/internal/desktopd/rfb.go\n@@ -654,5 +654,8 @@\n package desktopd\n \n if incremental && !state.dirty {\n+\tstate.pendingUpdate = true\n+\tstate.pendingX, state.pendingY = rx, ry\n+\tstate.pendingW, state.pendingH = rw, rh\n \tcontinue\n }\n"
		return workspace.GitDiffResponse{
			Path:       filePath,
			OldContent: oldC,
			NewContent: newC,
			Unified:    unified,
			Binary:     false,
			Truncated:  false,
			Additions:  3,
			Deletions:  0,
		}
	case "internal/cli/desktop_api.go":
		oldC := ""
		newC := "package cli\n\n// LoadDesktopEnv loads CLI config and credentials for repose-desktopd.\nfunc LoadDesktopEnv(apiURLOverride string) (*Env, string, error)\n"
		unified := "--- /dev/null\n+++ b/internal/cli/desktop_api.go\n@@ -0,0 +1,4 @@\n+package cli\n+\n+// LoadDesktopEnv loads CLI config and credentials for repose-desktopd.\n+func LoadDesktopEnv(apiURLOverride string) (*Env, string, error)\n"
		return workspace.GitDiffResponse{
			Path:       filePath,
			OldContent: oldC,
			NewContent: newC,
			Unified:    unified,
			Binary:     false,
			Truncated:  false,
			Additions:  4,
			Deletions:  0,
		}
	default:
		oldC := "package desktopd\n\n// Version returns the daemon version.\nfunc Version() string { return \"0.0.1\" }\n"
		newC := fmt.Sprintf("package desktopd\n\n// Repose Native Desktop App sidecar daemon.\nfunc Version() string { return %q }\n", d.version)
		unified := fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -1,4 +1,4 @@\n package desktopd\n \n-// Version returns the daemon version.\n-func Version() string { return \"0.0.1\" }\n+// Repose Native Desktop App sidecar daemon.\n+func Version() string { return %q }\n", filePath, filePath, d.version)
		return workspace.GitDiffResponse{
			Path:       filePath,
			OldContent: oldC,
			NewContent: newC,
			Unified:    unified,
			Binary:     false,
			Truncated:  false,
			Additions:  2,
			Deletions:  2,
		}
	}
}

type demoFSFile struct {
	kind      workspace.FsKind
	mime      string
	gitStatus string
	content   string
}

func (d *demoBackend) demoFSFiles() map[string]demoFSFile {
	return map[string]demoFSFile{
		"README.md": {
			kind:    workspace.FsKindMarkdown,
			mime:    "text/markdown; charset=utf-8",
			content: "# Repose\n\nPersistent Linux microVMs where coding agents keep working after your laptop closes.\n\n- `cmd/repose-desktopd`: local sidecar daemon\n- `internal/desktopd`: HTTP, SSE, PTY, and RFB 3.8 server\n",
		},
		"go.mod": {
			kind:    workspace.FsKindText,
			mime:    "text/plain; charset=utf-8",
			content: "module github.com/heracraft/repose\n\ngo 1.26.0\n",
		},
		"cmd/repose-desktopd/main.go": {
			kind:      workspace.FsKindText,
			mime:      "text/x-go; charset=utf-8",
			gitStatus: "A",
			content:   "package main\n\n// Entrypoint for repose-desktopd.\nfunc main() {}\n",
		},
		"docs/interfaces/desktop-daemon.md": {
			kind:    workspace.FsKindMarkdown,
			mime:    "text/markdown; charset=utf-8",
			content: "# Desktop daemon interface (`repose-desktopd`)\n\nContract between the Repose Native Desktop App and `repose-desktopd`.\n",
		},
		"internal/cli/desktop_api.go": {
			kind:      workspace.FsKindText,
			mime:      "text/x-go; charset=utf-8",
			gitStatus: "A",
			content:   "package cli\n\n// Facade exporting internal/cli capabilities for repose-desktopd.\n",
		},
		"internal/desktopd/server.go": {
			kind:      workspace.FsKindText,
			mime:      "text/x-go; charset=utf-8",
			gitStatus: "A",
			content:   fmt.Sprintf("package desktopd\n\n// Repose Native Desktop App sidecar daemon (%s).\n", d.version),
		},
		"internal/desktopd/rfb.go": {
			kind:      workspace.FsKindText,
			mime:      "text/x-go; charset=utf-8",
			gitStatus: "M",
			content:   "package desktopd\n\n// RFB 3.8 WebSocket proxy and interactive demo framebuffer server.\n",
		},
	}
}

func (d *demoBackend) demoFSResponse(machineSeg, reqPath string) (workspace.FsResponse, error) {
	clean := strings.Trim(path.Clean("/"+reqPath), "/")
	if clean == "." {
		clean = ""
	}
	now := nowRFC3339()
	files := d.demoFSFiles()

	buildBreadcrumbs := func(p string) []workspace.FsBreadcrumb {
		crumbs := []workspace.FsBreadcrumb{{Name: machineSeg, Path: ""}}
		if p == "" {
			return crumbs
		}
		parts := strings.Split(p, "/")
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur += "/" + part
			}
			crumbs = append(crumbs, workspace.FsBreadcrumb{Name: part, Path: cur})
		}
		return crumbs
	}

	parentOf := func(p string) string {
		if p == "" {
			return ""
		}
		dir := path.Dir(p)
		if dir == "." {
			return ""
		}
		return dir
	}

	// Exact file match
	if f, ok := files[clean]; ok {
		lines := strings.Count(f.content, "\n")
		if len(f.content) > 0 && !strings.HasSuffix(f.content, "\n") {
			lines++
		}
		return workspace.FsResponse{
			Kind:        f.kind,
			Path:        clean,
			DisplayPath: clean,
			Name:        path.Base(clean),
			ParentPath:  parentOf(clean),
			Breadcrumbs: buildBreadcrumbs(clean),
			SizeBytes:   int64(len(f.content)),
			Mtime:       now,
			ETag:        fmt.Sprintf(`"demo-%d"`, len(f.content)),
			MIME:        f.mime,
			IsSymlink:   false,
			GitStatus:   f.gitStatus,
			Content:     f.content,
			Truncated:   false,
			LineCount:   lines,
			Entries:     []workspace.FsEntry{},
		}, nil
	}

	// Directory listing derived from virtual file tree
	dirPrefix := ""
	if clean != "" {
		dirPrefix = clean + "/"
	}
	seenDirs := map[string]bool{}
	entries := make([]workspace.FsEntry, 0)
	for fp, f := range files {
		if dirPrefix != "" && !strings.HasPrefix(fp, dirPrefix) {
			continue
		}
		rem := strings.TrimPrefix(fp, dirPrefix)
		if seg, _, hasSlash := strings.Cut(rem, "/"); hasSlash {
			dirPath := dirPrefix + seg
			if !seenDirs[dirPath] {
				seenDirs[dirPath] = true
				entries = append(entries, workspace.FsEntry{
					Name:        seg,
					Path:        dirPath,
					DisplayPath: dirPath,
					Kind:        workspace.FsKindDir,
					SizeBytes:   0,
					Mtime:       now,
					MIME:        "inode/directory",
				})
			}
		} else {
			entries = append(entries, workspace.FsEntry{
				Name:        rem,
				Path:        fp,
				DisplayPath: fp,
				Kind:        f.kind,
				SizeBytes:   int64(len(f.content)),
				Mtime:       now,
				MIME:        f.mime,
				GitStatus:   f.gitStatus,
			})
		}
	}

	if clean != "" && len(entries) == 0 {
		return workspace.FsResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Path %q not found.", clean), nil)
	}

	sort.Slice(entries, func(i, j int) bool {
		di := entries[i].Kind == workspace.FsKindDir
		dj := entries[j].Kind == workspace.FsKindDir
		if di != dj {
			return di
		}
		return entries[i].Name < entries[j].Name
	})

	name := machineSeg
	display := "/home/dev/" + machineSeg
	if clean != "" {
		name = path.Base(clean)
		display = clean
	}
	return workspace.FsResponse{
		Kind:         workspace.FsKindDir,
		Path:         clean,
		DisplayPath:  display,
		Name:         name,
		ParentPath:   parentOf(clean),
		Breadcrumbs:  buildBreadcrumbs(clean),
		SizeBytes:    0,
		Mtime:        now,
		ETag:         fmt.Sprintf(`"demo-dir-%d"`, len(entries)),
		MIME:         "inode/directory",
		IsSymlink:    false,
		Entries:      entries,
		TotalEntries: len(entries),
	}, nil
}

func cloneDemoThread(th *demoThread) demoThread {
	cp := *th
	cp.Turns = make([]demoTurn, len(th.Turns))
	for i, t := range th.Turns {
		cp.Turns[i] = cloneDemoTurn(t)
	}
	cp.Queue = append([]map[string]any{}, th.Queue...)
	cp.Approvals = append([]map[string]any{}, th.Approvals...)
	return cp
}

func threadSummaryMap(th *demoThread) map[string]any {
	return map[string]any{
		"id":             th.ID,
		"machine":        th.Machine,
		"title":          th.Title,
		"agent":          th.Agent,
		"model":          th.Model,
		"effort":         th.Effort,
		"worktree":       th.Worktree,
		"branch":         th.Branch,
		"access_mode":    th.AccessMode,
		"bucket":         th.Bucket,
		"status":         th.Status,
		"status_line":    th.StatusLine,
		"pinned":         th.Pinned,
		"settled":        th.Settled,
		"diff_additions": th.DiffAdditions,
		"diff_deletions": th.DiffDeletions,
		"turn_count":     th.TurnCount,
		"context_tokens": th.ContextTokens,
		"output_tokens":  th.OutputTokens,
		"updated_at":     th.UpdatedAt,
		"created_at":     th.CreatedAt,
	}
}

func cloneBridgeStatus(b *BridgeStatus) BridgeStatus {
	if b == nil {
		return BridgeStatus{State: "inactive", Allow: []string{}, RecentNavs: []BridgeNavEntry{}}
	}
	cp := *b
	cp.Allow = append([]string{}, b.Allow...)
	cp.RecentNavs = append([]BridgeNavEntry{}, b.RecentNavs...)
	if b.StartedAt != nil {
		s := *b.StartedAt
		cp.StartedAt = &s
	}
	return cp
}

func sizeDefaults(size string) (memMB, diskGB int) {
	switch size {
	case "tiny":
		return 2048, 20
	case "small":
		return 4096, 40
	case "large":
		return 8192, 50
	case "xl":
		return 16384, 100
	default:
		return 0, 0
	}
}

func demoProcessName(port int) string {
	switch port {
	case 5037:
		return "adb"
	case 11434:
		return "ollama"
	case 5432:
		return "postgres"
	case 6379:
		return "redis-server"
	default:
		return "local-app"
	}
}

const demoUserID = "0194b1a0-0000-7000-8000-000000000001"

func workspaceStateETag(revision int64) string {
	return fmt.Sprintf(`"ws-rev-%d"`, revision)
}

func workspaceStateETagMatches(ifNoneMatch, etag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" || cand == etag || cand == "W/"+etag {
			return true
		}
	}
	return false
}

func (d *demoBackend) workspaceStateEnvelopeLocked() map[string]any {
	if len(d.wsStateJSON) == 0 {
		return map[string]any{
			"user_id":    demoUserID,
			"revision":   int64(0),
			"updated_at": nil,
			"state":      nil,
		}
	}
	return map[string]any{
		"user_id":    demoUserID,
		"revision":   d.wsStateRev,
		"updated_at": d.wsStateUpdatedAt,
		"state":      json.RawMessage(append([]byte(nil), d.wsStateJSON...)),
	}
}

func canonicalizeWorkspaceStateJSON(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("state is required")
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, errors.New("state must be a JSON object")
	}
	return json.Marshal(obj)
}

func (d *demoBackend) GetWorkspaceState(w http.ResponseWriter, r *http.Request) {
	d.mu.RLock()
	rev := d.wsStateRev
	etag := workspaceStateETag(rev)
	if workspaceStateETagMatches(r.Header.Get("If-None-Match"), etag) {
		d.mu.RUnlock()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	env := d.workspaceStateEnvelopeLocked()
	d.mu.RUnlock()

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	writeJSON(w, http.StatusOK, env)
}

func (d *demoBackend) PutWorkspaceState(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceStateMaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusBadRequest, "invalid", "workspace state exceeds 128 KB", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid", "could not read workspace state body", nil)
		return
	}
	var req struct {
		BaseRevision *int64          `json:"base_revision"`
		State        json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "malformed workspace state body", nil)
		return
	}
	if req.BaseRevision == nil || *req.BaseRevision < 0 {
		writeError(w, http.StatusBadRequest, "invalid", "base_revision must be a non-negative integer", nil)
		return
	}
	canonical, err := canonicalizeWorkspaceStateJSON(req.State)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error(), nil)
		return
	}
	if len(canonical) > workspaceStateMaxBodyBytes {
		writeError(w, http.StatusBadRequest, "invalid", "workspace state exceeds 128 KB", nil)
		return
	}

	d.mu.Lock()
	if *req.BaseRevision != d.wsStateRev {
		detail := d.workspaceStateEnvelopeLocked()
		d.mu.Unlock()
		writeError(w, http.StatusConflict, "conflict", "workspace state changed on another device", detail)
		return
	}
	if len(d.wsStateJSON) > 0 && bytes.Equal(d.wsStateJSON, canonical) {
		rev := d.wsStateRev
		env := d.workspaceStateEnvelopeLocked()
		d.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("ETag", workspaceStateETag(rev))
		writeJSON(w, http.StatusOK, env)
		return
	}
	d.wsStateRev++
	d.wsStateUpdatedAt = nowRFC3339()
	d.wsStateJSON = canonical
	rev := d.wsStateRev
	env := d.workspaceStateEnvelopeLocked()
	d.mu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", workspaceStateETag(rev))
	writeJSON(w, http.StatusOK, env)
}

// demoWorkspaceThreads is one demo machine's saved thread index (DECISIONS
// I-2609), kept as it was sent.
type demoWorkspaceThreads struct {
	UpdatedAt string
	Threads   json.RawMessage
}

func (d *demoBackend) ListWorkspaceThreads(w http.ResponseWriter, _ *http.Request) {
	d.mu.RLock()
	slugs := make([]string, 0, len(d.wsThreads))
	for slug := range d.wsThreads {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	out := make([]map[string]any, 0, len(slugs))
	for _, slug := range slugs {
		idx := d.wsThreads[slug]
		out = append(out, map[string]any{"project_id": slug, "slug": slug, "updated_at": idx.UpdatedAt, "threads": idx.Threads})
	}
	d.mu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
}

func (d *demoBackend) PutWorkspaceThreads(w http.ResponseWriter, r *http.Request, id string) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceThreadsMaxBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "thread index exceeds 64 KB", nil)
		return
	}
	var req struct {
		Threads *[]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil || req.Threads == nil {
		writeError(w, http.StatusBadRequest, "invalid", "threads is required", nil)
		return
	}
	entries := *req.Threads
	if len(entries) > 50 {
		entries = entries[:50]
	}
	threads, err := json.Marshal(entries)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "malformed thread index body", nil)
		return
	}
	d.mu.Lock()
	if d.wsThreads == nil {
		d.wsThreads = map[string]demoWorkspaceThreads{}
	}
	idx, ok := d.wsThreads[id]
	if !ok || !bytes.Equal(idx.Threads, threads) {
		idx = demoWorkspaceThreads{UpdatedAt: nowRFC3339(), Threads: threads}
		d.wsThreads[id] = idx
	}
	d.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"project_id": id, "slug": id, "updated_at": idx.UpdatedAt, "threads": idx.Threads})
}

// parsePortParam parses a positive TCP port path parameter.
func parsePortParam(s string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || p < 1 || p > 65535 {
		return 0, newHTTPError(http.StatusBadRequest, "invalid_argument", fmt.Sprintf("Invalid port %q.", s), nil)
	}
	return p, nil
}
