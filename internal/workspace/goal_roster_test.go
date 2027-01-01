package workspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testCatalogAgents() []AgentOption {
	return []AgentOption{
		{
			Kind:         AgentAgy,
			Label:        "Antigravity",
			Installed:    true,
			DefaultModel: "gemini-4-neon-high",
			Models: []AgentModelOption{
				{ID: "gemini-4-neon-xhigh", Label: "Gemini Neon (XHigh)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
				{ID: "gemini-4-neon-high", Label: "Gemini Neon (High)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
				{ID: "gemini-4-neon-medium", Label: "Gemini Neon (Medium)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
				{ID: "gemini-4-neon-low", Label: "Gemini Neon (Low)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
				{ID: "gemini-4-carbon-high", Label: "Gemini Carbon (High)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh}},
				{ID: "gemini-4-carbon-low", Label: "Gemini Carbon (Low)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh}},
				{ID: "gemini-helium-low", Label: "Gemini Helium (Low)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
				{ID: "gemini-helium-high", Label: "Gemini Helium (High)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
				{ID: "claude-opus-5-5-high", Label: "Claude Opus 5.5 (High)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh}},
				{ID: "claude-sonnet-5-5-medium", Label: "Claude Sonnet 5.5 (Medium)", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh}},
			},
		},
		{
			Kind:         AgentClaude,
			Label:        "Claude Code",
			Installed:    true,
			DefaultModel: "claude-opus-5-6",
			Models: []AgentModelOption{
				{ID: "claude-opus-5-6", Label: "Opus 5.6", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}},
				{ID: "claude-fable-5-2", Label: "Fable 5.2", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}},
				{ID: "claude-sonnet-5-6", Label: "Sonnet 5.6", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}},
				{ID: "claude-haiku-5-5", Label: "Haiku 5.5", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}},
			},
		},
		{
			Kind:         AgentPi,
			Label:        "pi",
			Installed:    true,
			DefaultModel: "deepseek/deepseek-flash",
			Models: []AgentModelOption{
				{ID: "deepseek/deepseek-flash", Label: "deepseek-flash", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}},
				{ID: "deepseek/deepseek-v4-pro", Label: "deepseek-v4-pro", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}},
			},
		},
	}
}

func TestResolveSpawnModelAndEffortRepairsSuffixAndHallucinations(t *testing.T) {
	agents := testCatalogAgents()

	// Conflicting effort suffix (`gemini-4-neon-high` + `effort: low`) repairs to `gemini-4-neon-low`.
	m, eff := resolveSpawnModelAndEffort(agents, AgentAgy, "gemini-4-neon-high", EffortLow)
	if m != "gemini-4-neon-low" || eff != EffortLow {
		t.Fatalf("got (%q, %q), want (gemini-4-neon-low, low)", m, eff)
	}

	// Base model ID + max on xhigh-only family clamps to xhigh variant.
	m, eff = resolveSpawnModelAndEffort(agents, AgentAgy, "gemini-4-neon", EffortMax)
	if m != "gemini-4-neon-xhigh" || eff != EffortXHigh {
		t.Fatalf("got (%q, %q), want (gemini-4-neon-xhigh, xhigh)", m, eff)
	}

	// Hallucinated fast model (`gemini-3-flash` on `agy`) maps to real fast tier (`gemini-helium-low`).
	m, eff = resolveSpawnModelAndEffort(agents, AgentAgy, "gemini-3-flash", EffortLow)
	if m != "gemini-helium-low" || eff != EffortLow {
		t.Fatalf("got (%q, %q), want (gemini-helium-low, low)", m, eff)
	}

	// Shorthand alias (`opus`) resolves cleanly to real Claude catalog model.
	m, eff = resolveSpawnModelAndEffort(agents, AgentClaude, "opus", EffortHigh)
	if m != "claude-opus-5-6" || eff != EffortHigh {
		t.Fatalf("got (%q, %q), want (claude-opus-5-6, high)", m, eff)
	}
}

func TestBuildGoalRosterRespectsPoolAndRateLimits(t *testing.T) {
	now := time.Date(2026, 12, 25, 7, 30, 0, 0, time.UTC)
	accounts := []AccountUsage{
		{
			Agent:    AgentAgy,
			Provider: "gemini",
			Windows:  []UsageWindow{{Window: "five_hour", UsedPercent: 25, ResetsAt: now.Add(time.Hour).Format(time.RFC3339)}},
		},
		{
			Agent:    AgentAgy,
			Provider: "claude_gpt",
			Windows:  []UsageWindow{{Window: "five_hour", UsedPercent: 0}},
		},
		{
			Agent:   AgentClaude,
			Windows: []UsageWindow{{Window: "weekly", UsedPercent: 100, ResetsAt: now.Add(48 * time.Hour).Format(time.RFC3339)}},
			Limit:   &UsageLimit{Agent: AgentClaude, Window: "weekly", ResetsAt: now.Add(48 * time.Hour).Format(time.RFC3339)},
		},
	}

	workers := &GoalWorkers{
		Mode: GoalWorkerModePool,
		Pool: []GoalWorkerPoolEntry{
			{Agent: AgentAgy, Family: "gemini", Label: "Gemini (Antigravity)"},
			{Agent: AgentPi, Label: "Pi"},
			{Agent: AgentClaude, Label: "Claude Code"},
		},
	}
	roster := buildGoalRoster(testCatalogAgents(), accounts, workers, now)

	if roster.Mode != GoalWorkerModePool || !roster.AllowFallback {
		t.Fatalf("unexpected roster mode/fallback: %+v", roster)
	}
	if !strings.Contains(roster.Text, "RATE-LIMITED") {
		t.Fatalf("expected rate-limited Claude warning in roster:\n%s", roster.Text)
	}
	if !strings.Contains(roster.Text, "gemini-helium") || !strings.Contains(roster.Text, "gemini-4-neon") {
		t.Fatalf("expected Gemini tiers in roster:\n%s", roster.Text)
	}
	if !strings.Contains(roster.Text, "deepseek/deepseek-flash") {
		t.Fatalf("expected Pi models in roster:\n%s", roster.Text)
	}
	if !strings.Contains(roster.Text, "claude-opus-5-5") {
		t.Fatalf("expected healthy agy/claude fallback entry in roster:\n%s", roster.Text)
	}
}

func TestGoalContextValidationAndWorkerPropagation(t *testing.T) {
	// Reject path traversal.
	if _, err := checkGoalContext(&GoalContext{Files: []string{"../secrets.env"}}); err == nil {
		t.Fatalf("expected path traversal rejection")
	}

	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, ".agents", "skills", "custom-craft")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: custom-craft\ndescription: Keep surfaces crisp.\n---\n# Custom Craft\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	skills := DiscoverAllSkills(tmp, t.TempDir())
	if len(skills) != 1 || skills[0].Name != "custom-craft" || !strings.HasSuffix(skills[0].Path, "SKILL.md") {
		t.Fatalf("unexpected discovered skills: %+v", skills)
	}

	ctxBlock := formatGoalContextBlock(&GoalContext{
		Instructions: "Run go test -race before reporting.",
		Skills:       []string{"custom-craft"},
		Files:        []string{"server.js"},
		Attachments:  []AttachmentRef{{ID: "att-0123456789abcdef", Name: "mockup.png", Kind: "image", Path: "/tmp/mockup.png"}},
		ThreadIDs:    []string{"thr-abc123456789"},
	}, tmp, t.TempDir(), map[string]ThreadSummary{
		"thr-abc123456789": {ID: "thr-abc123456789", Title: "Prior API audit"},
	}, true)

	for _, want := range []string{
		"[Goal context — inherited from your goal]",
		"Run go test -race before reporting.",
		"custom-craft (" + filepath.Join(skillDir, "SKILL.md") + ")",
		"server.js",
		"mockup.png [image]: /tmp/mockup.png",
		"Prior API audit (thr-abc123456789",
	} {
		if !strings.Contains(ctxBlock, want) {
			t.Fatalf("worker context block missing %q:\n%s", want, ctxBlock)
		}
	}
}

func TestGoalHTTPStartEditContextRosterAndSkills(t *testing.T) {
	repoDir := t.TempDir()
	skillDir := filepath.Join(repoDir, ".agents", "skills", "ui-craft")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: ui-craft\ndescription: Quiet craft.\n---\n"), 0o644)

	homeDir := t.TempDir()
	srv := NewServer(Config{
		Mode:       "local",
		RepoRoot:   repoDir,
		HomeDir:    homeDir,
		ThreadsDir: t.TempDir(),
	})
	t.Cleanup(srv.Close)
	machine := srv.fleet.LocalSlug()

	// 1. GET /skills lists repo skill.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+machine+"/skills", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /skills status %d: %s", rec.Code, rec.Body.String())
	}
	var skResp struct {
		Skills []SkillOption `json:"skills"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &skResp); err != nil {
		t.Fatal(err)
	}
	foundSkill := false
	for _, s := range skResp.Skills {
		if s.Name == "ui-craft" {
			foundSkill = true
		}
	}
	if !foundSkill {
		t.Fatalf("expected ui-craft in GET /skills, got %+v", skResp.Skills)
	}

	// 2. checkGoalWorkers accepts multi-model pool and auto modes, and rejects empty pool.
	if err := checkGoalWorkers(&GoalWorkers{Mode: GoalWorkerModeAuto}); err != nil {
		t.Fatalf("auto mode rejected: %v", err)
	}
	if err := checkGoalWorkers(&GoalWorkers{
		Mode: GoalWorkerModePool,
		Pool: []GoalWorkerPoolEntry{
			{Agent: AgentAgy, Family: "gemini"},
			{Agent: AgentPi, Model: "deepseek/deepseek-flash", Effort: EffortLow},
		},
	}); err != nil {
		t.Fatalf("pool mode rejected: %v", err)
	}
	if err := checkGoalWorkers(&GoalWorkers{Mode: GoalWorkerModePool}); err == nil {
		t.Fatalf("expected empty pool rejection")
	}

	// 3. ReferencedAttachmentIDs protects goal context attachments.
	srv.runner.mu.Lock()
	srv.runner.goals[threadKey(machine, "thr-111111111111")] = &goalRecord{
		Version: goalStoreVersion,
		Goal: Goal{
			LeadThreadID: "thr-111111111111",
			Machine:      machine,
			Text:         "ship it",
			Context: &GoalContext{
				Attachments: []AttachmentRef{{ID: "att-1234567890abcdef", Name: "ref.png"}},
			},
		},
	}
	srv.runner.mu.Unlock()
	refs := srv.runner.ReferencedAttachmentIDs()
	if _, ok := refs["att-1234567890abcdef"]; !ok {
		t.Fatalf("expected goal context attachment to be protected by ReferencedAttachmentIDs")
	}

	// 4. GET /goals/{lead}/roster returns live roster JSON.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+machine+"/goals/thr-111111111111/roster", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /roster status %d: %s", rec.Code, rec.Body.String())
	}
	var rosterResp GoalRoster
	if err := json.Unmarshal(rec.Body.Bytes(), &rosterResp); err != nil {
		t.Fatal(err)
	}
	if rosterResp.Mode != GoalWorkerModeAuto {
		t.Fatalf("expected auto roster mode, got %q", rosterResp.Mode)
	}

	// 5. PATCH /goals/{lead} updates context & worker pool atomically.
	patchBody := `{"workers":{"mode":"pool","pool":[{"agent":"agy","family":"gemini"},{"agent":"pi"}]},"context":{"instructions":"Keep diffs small.","skills":["ui-craft"],"files":["README.md"]}}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/machines/"+machine+"/goals/thr-111111111111", strings.NewReader(patchBody))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /goals status %d: %s", rec.Code, rec.Body.String())
	}
	var patchResp struct {
		Goal Goal `json:"goal"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &patchResp); err != nil {
		t.Fatal(err)
	}
	if patchResp.Goal.Workers == nil || patchResp.Goal.Workers.Mode != GoalWorkerModePool || len(patchResp.Goal.Workers.Pool) != 2 {
		t.Fatalf("expected updated worker pool, got %+v", patchResp.Goal.Workers)
	}
	if patchResp.Goal.Context == nil || patchResp.Goal.Context.Instructions != "Keep diffs small." || len(patchResp.Goal.Context.Skills) != 1 {
		t.Fatalf("expected updated goal context, got %+v", patchResp.Goal.Context)
	}

	_ = context.Background()
}

func TestResolveSpawnModelAndEffortDetailedNotesAndMainPreference(t *testing.T) {
	agents := []AgentOption{
		{
			Kind:             AgentClaude,
			Label:            "Claude Code",
			Installed:        true,
			InstalledVersion: "2.1.332",
			DefaultModel:     "claude-opus-5-5",
			Models: []AgentModelOption{
				{ID: "claude-opus-4-6", Label: "Opus 4.6", Section: "overflow"},
				{ID: "claude-opus-5-5", Label: "Opus 5.5", Section: "main", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortMax}},
				{ID: "claude-fable-5-2", Label: "Fable 5.2", Section: "main", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortMax}},
				{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", Section: "main"},
			},
			VersionGated: []VersionGatedModel{
				{ID: "claude-opus-5-6", Label: "Opus 5.6", MinVersion: "2.1.354"},
			},
		},
	}

	// 1. Shorthand "opus" prefers DefaultModel / main over overflow even if overflow appears earlier.
	m, _, note := resolveSpawnModelAndEffortDetailed(agents, AgentClaude, "opus", EffortHigh, false)
	if m != "claude-opus-5-5" || note != "" {
		t.Fatalf("shorthand opus: got (%q, %q), want (claude-opus-5-5, \"\")", m, note)
	}

	// 2. Requesting a version-gated model explains why it fell back and lists available models.
	m, _, note = resolveSpawnModelAndEffortDetailed(agents, AgentClaude, "claude-opus-5-6", EffortHigh, false)
	if m != "claude-opus-5-5" || !strings.Contains(note, "requires claude 2.1.354+") || !strings.Contains(note, "claude-fable-5-2") {
		t.Fatalf("version-gated explicit request: got (%q, %q)", m, note)
	}

	// 3. Omitting model when the same family has a version-gated upgrade emits an informative note.
	m, _, note = resolveSpawnModelAndEffortDetailed(agents, AgentClaude, "", EffortHigh, true)
	if m != "claude-opus-5-5" || !strings.Contains(note, "claude-opus-5-6") || !strings.Contains(note, "2.1.354+") || !strings.Contains(note, "claude-fable-5-2") {
		t.Fatalf("version-gated default: got (%q, %q)", m, note)
	}

	// 4. Unknown non-gated model ID emits catalog-miss note naming available models.
	m, _, note = resolveSpawnModelAndEffortDetailed(agents, AgentClaude, "claude-fable-9-9", EffortHigh, false)
	if m != "claude-opus-5-5" || !strings.Contains(note, "not in claude's catalog") || !strings.Contains(note, "claude-fable-5-2") {
		t.Fatalf("unknown explicit model: got (%q, %q)", m, note)
	}
}
