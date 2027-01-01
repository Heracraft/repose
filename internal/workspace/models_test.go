package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseClaudeCatalogAndSettings(t *testing.T) {
	catalogJSON := `{
		"version": 1,
		"catalog": {
			"config": {
				"provider_alias_targets": {
					"opus": {"default": "claude-opus-5-5"},
					"sonnet": {"default": "claude-sonnet-5-5"},
					"haiku": {"default": "claude-haiku-5-5"}
				},
				"models": [
					{"id": "claude-sonnet-4-6", "name": "Sonnet 4.6", "short_name": "Sonnet", "section": "overflow", "runtime": {"family": "sonnet"}},
					{"id": "claude-opus-5-5", "name": "Opus 5.5", "short_name": "Opus", "section": "main", "runtime": {"family": "opus"}},
					{"id": "claude-sonnet-5-5", "name": "Sonnet 5.5", "short_name": "Sonnet", "section": "main", "runtime": {"family": "sonnet"}},
					{"id": "claude-opus-5-5", "name": "Opus 5.5 dup", "short_name": "Opus", "section": "main"},
					{"id": "claude-haiku-5-5", "short_name": "Haiku", "section": "main", "runtime": {"family": "haiku"}},
					{"id": "claude-opus-4-7", "name": "Opus 4.7", "short_name": "Opus", "section": "overflow", "runtime": {"family": "opus"}}
				]
			}
		}
	}`

	models, aliases, err := parseClaudeCatalog([]byte(catalogJSON))
	if err != nil {
		t.Fatalf("parseClaudeCatalog: %v", err)
	}
	wantIDs := []string{
		"claude-opus-5-5",
		"claude-sonnet-5-5",
		"claude-haiku-5-5",
		"claude-sonnet-4-6",
		"claude-opus-4-7",
	}
	var gotIDs []string
	for _, m := range models {
		gotIDs = append(gotIDs, m.ID)
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("claude order mismatch:\n got=%v\nwant=%v", gotIDs, wantIDs)
	}
	if models[0].Section != "main" || models[0].Label != "Opus 5.5" || models[0].Provider != "anthropic" {
		t.Fatalf("unexpected first model: %+v", models[0])
	}
	if models[2].Label != "Haiku" {
		t.Fatalf("expected short_name fallback label Haiku, got %q", models[2].Label)
	}
	if models[3].Section != "overflow" {
		t.Fatalf("expected overflow section, got %+v", models[3])
	}

	// Settings default resolution: alias with [1m], exact ID, empty settings.
	if got := resolveClaudeDefaultModel(parseClaudeSettingsDefault([]byte(`{"model":"opus[1m]"}`)), models, aliases); got != "claude-opus-5-5" {
		t.Fatalf("opus[1m] resolved to %q, want claude-opus-5-5", got)
	}
	if got := resolveClaudeDefaultModel(parseClaudeSettingsDefault([]byte(`{"model":"claude-sonnet-5-5"}`)), models, aliases); got != "claude-sonnet-5-5" {
		t.Fatalf("exact id resolved to %q, want claude-sonnet-5-5", got)
	}
	if got := resolveClaudeDefaultModel("", models, aliases); got != "claude-opus-5-5" {
		t.Fatalf("empty pref resolved to %q, want first main model claude-opus-5-5", got)
	}
}

func TestClaudeFallbacksAndNewestCatalog(t *testing.T) {
	t.Run("picks newest catalog file", func(t *testing.T) {
		home := t.TempDir()
		catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
		if err := os.MkdirAll(catDir, 0o755); err != nil {
			t.Fatal(err)
		}
		oldPath := filepath.Join(catDir, "old-cc.json")
		newPath := filepath.Join(catDir, "new-cc.json")
		oldData := `{"catalog":{"config":{"models":[{"id":"claude-old-1","name":"Old 1","section":"main"}]}}}`
		newData := `{"catalog":{"config":{"models":[{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main"}]}}}`
		if err := os.WriteFile(oldPath, []byte(oldData), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newPath, []byte(newData), 0o600); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-2 * time.Hour)
		_ = os.Chtimes(oldPath, past, past)

		md := NewModelDiscovery(home)
		models, def, ok := md.probeClaude()
		if !ok || len(models) != 1 || models[0].ID != "claude-opus-5-5" || def != "claude-opus-5-5" {
			t.Fatalf("expected newest catalog claude-opus-5-5, got ok=%v def=%q models=%+v", ok, def, models)
		}
	})

	t.Run("falls back to additionalModelOptionsCache combined with base aliases when catalog absent", func(t *testing.T) {
		home := t.TempDir()
		claudeJSON := `{"additionalModelOptionsCache":[{"value":"claude-fable-5-2[1m]","label":"Fable 5.2"}]}`
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(claudeJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		md := NewModelDiscovery(home)
		models, def, ok := md.probeClaude()
		wantIDs := []string{"claude-fable-5-2", "sonnet", "opus", "haiku"}
		var gotIDs []string
		for _, m := range models {
			gotIDs = append(gotIDs, m.ID)
		}
		if !ok || !reflect.DeepEqual(gotIDs, wantIDs) || def != "claude-fable-5-2" {
			t.Fatalf("expected additionalModelOptionsCache + base aliases, got ok=%v def=%q ids=%v models=%+v", ok, def, gotIDs, models)
		}
	})

	t.Run("skips disabled update-required placeholders in additionalModelOptionsCache", func(t *testing.T) {
		home := t.TempDir()
		claudeJSON := `{"additionalModelOptionsCache":[
			{"value":"cc-update-required-1","label":"Opus 5.6 (disabled)","description":"Update to 2.1.354+ to use Opus 5.6","disabled":true},
			{"value":"cc-update-required-2","label":"Sonnet 5.6 (disabled)","description":"Update to 2.1.354+ to use Sonnet 5.6","disabled":true}
		]}`
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(claudeJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		md := NewModelDiscovery(home)
		md.lookPathFn = func(bin string) (string, error) {
			if bin == "claude" {
				return "/usr/bin/claude", nil
			}
			return "", errors.New("not installed")
		}
		md.runCmdFn = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("unused") }
		agents := md.Discover(context.Background())
		var claudeOpt AgentOption
		for _, a := range agents {
			if a.Kind == AgentClaude {
				claudeOpt = a
			}
		}
		if !claudeOpt.Installed || !claudeOpt.Degraded {
			t.Fatalf("expected degraded fallback when only disabled teasers exist, got %+v", claudeOpt)
		}
		for _, m := range claudeOpt.Models {
			if strings.HasPrefix(m.ID, "cc-update-required") || strings.Contains(m.Label, "(disabled)") {
				t.Fatalf("disabled placeholder leaked into models: %+v", claudeOpt.Models)
			}
		}
		if claudeOpt.DefaultModel != "sonnet" || len(claudeOpt.Models) != 3 {
			t.Fatalf("expected sonnet/opus/haiku fallback, got default=%q models=%+v", claudeOpt.DefaultModel, claudeOpt.Models)
		}
	})

	t.Run("falls back to local JSONL transcripts when catalog and claude.json absent", func(t *testing.T) {
		home := t.TempDir()
		projDir := filepath.Join(home, ".claude", "projects", "-home-dev-app")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		lines := strings.Join([]string{
			`{"type":"assistant","message":{"model":"<synthetic>"}}`,
			`{"type":"assistant","message":{"model":"claude-sonnet-5-5"}}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(projDir, "sess1.jsonl"), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		md := NewModelDiscovery(home)
		models, def, ok := md.probeClaude()
		if !ok || len(models) != 1 || models[0].ID != "claude-sonnet-5-5" || def != "claude-sonnet-5-5" {
			t.Fatalf("expected transcript fallback claude-sonnet-5-5, got ok=%v def=%q models=%+v", ok, def, models)
		}
	})
}

func TestParseCodexModelsAndConfig(t *testing.T) {
	payload := `{
		"models": [
			{"slug": "gpt-6-hidden", "display_name": "Hidden", "visibility": "hide", "priority": 0},
			{"slug": "gpt-6-astra", "display_name": "GPT-6-Astra", "visibility": "list", "priority": 5},
			{"slug": "gpt-6.2-sol", "display_name": "GPT-6.2-Sol", "visibility": "list", "priority": 1},
			{"slug": "gpt-6.2-astra", "display_name": "GPT-6.2-Astra", "visibility": "list", "priority": 2}
		]
	}`
	models, err := parseCodexModels([]byte(payload))
	if err != nil {
		t.Fatalf("parseCodexModels: %v", err)
	}
	wantIDs := []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6-astra"}
	var gotIDs []string
	for _, m := range models {
		gotIDs = append(gotIDs, m.ID)
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("codex filtered/sorted mismatch:\n got=%v\nwant=%v", gotIDs, wantIDs)
	}
	if models[0].Label != "GPT-6.2-Sol" || models[0].Provider != "openai" {
		t.Fatalf("unexpected first codex model: %+v", models[0])
	}

	// Fallback when none are marked visibility=="list".
	noListPayload := `{"models":[{"slug":"m-b","priority":2},{"slug":"m-a","priority":1}]}`
	allModels, err := parseCodexModels([]byte(noListPayload))
	if err != nil || len(allModels) != 2 || allModels[0].ID != "m-a" {
		t.Fatalf("expected all models fallback sorted by priority, got err=%v models=%+v", err, allModels)
	}

	// Discovered reasoning levels and default_reasoning_level are preserved per model.
	effortPayload := `{
		"models": [
			{
				"slug": "gpt-6.2-sol",
				"display_name": "GPT-6.2-Sol",
				"visibility": "list",
				"priority": 1,
				"default_reasoning_level": "low",
				"supported_reasoning_levels": [
					{"effort": "low"},
					{"effort": "medium"},
					{"effort": "high"},
					{"effort": "xhigh"},
					{"effort": "max"},
					{"effort": "ultra"}
				]
			},
			{
				"slug": "gpt-5.5",
				"display_name": "GPT-5.5",
				"visibility": "list",
				"priority": 2,
				"default_reasoning_level": "medium",
				"supported_reasoning_levels": [
					{"effort": "low"},
					{"effort": "medium"},
					{"effort": "high"},
					{"effort": "xhigh"}
				]
			}
		]
	}`
	codexParsed, err := parseCodexModels([]byte(effortPayload))
	if err != nil {
		t.Fatalf("parseCodexModels efforts: %v", err)
	}
	codexCapped := applyModelCapabilities(AgentCodex, codexParsed)
	wantSol := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
	want55 := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}
	if !reflect.DeepEqual(codexCapped[0].EffortLevels, wantSol) || codexCapped[0].DefaultEffort != EffortLow {
		t.Fatalf("unexpected codex gpt-6.2-sol efforts: %+v", codexCapped[0])
	}
	if !reflect.DeepEqual(codexCapped[1].EffortLevels, want55) || codexCapped[1].DefaultEffort != EffortMedium {
		t.Fatalf("unexpected codex gpt-5.5 efforts: %+v", codexCapped[1])
	}

	// Claude per-model thinking catalog: 5 levels, 4 levels, and thinking.type == "none".
	claudeThinkingCatalog := `{
		"version": 2,
		"catalog": {
			"config": {
				"models": [
					{"id": "claude-opus-5-6", "name": "Opus 5.6", "section": "main", "thinking": {"type": "effort", "effort_options": [{"id": "low"}, {"id": "medium"}, {"id": "high"}, {"id": "xhigh"}, {"id": "max"}]}},
					{"id": "claude-opus-4-6", "name": "Opus 4.6", "section": "overflow", "thinking": {"type": "effort", "effort_options": [{"id": "low"}, {"id": "medium"}, {"id": "high"}, {"id": "max"}]}},
					{"id": "claude-haiku-4-5-20251001", "name": "Haiku 4.5", "section": "overflow", "thinking": {"type": "none", "effort_options": []}}
				]
			}
		}
	}`
	claudeParsed, _, err := parseClaudeCatalog([]byte(claudeThinkingCatalog))
	if err != nil {
		t.Fatalf("parseClaudeCatalog thinking: %v", err)
	}
	claudeCapped := applyModelCapabilities(AgentClaude, claudeParsed)
	if !reflect.DeepEqual(claudeCapped[0].EffortLevels, []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}) {
		t.Fatalf("unexpected claude-opus-5-6 efforts: %+v", claudeCapped[0])
	}
	if !reflect.DeepEqual(claudeCapped[1].EffortLevels, []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortMax}) {
		t.Fatalf("unexpected claude-opus-4-6 efforts: %+v", claudeCapped[1])
	}
	if len(claudeCapped[2].EffortLevels) != 0 || claudeCapped[2].DefaultEffort != "" {
		t.Fatalf("expected no efforts for claude-haiku-4-5 thinking=none, got %+v", claudeCapped[2])
	}

	// config.toml top-level vs profile section.
	tomlTop := "# comment\nmodel = \"gpt-6.2-astra\" # inline\n[profiles.fast]\nmodel = \"o4-mini\"\n"
	if got := parseCodexConfigModel([]byte(tomlTop)); got != "gpt-6.2-astra" {
		t.Fatalf("parseCodexConfigModel top-level = %q, want gpt-6.2-astra", got)
	}
	tomlSectionOnly := "[profiles.fast]\nmodel = \"o4-mini\"\n"
	if got := parseCodexConfigModel([]byte(tomlSectionOnly)); got != "" {
		t.Fatalf("parseCodexConfigModel section-only = %q, want empty", got)
	}
}

func TestParseAgyModels(t *testing.T) {
	tsv := strings.Join([]string{
		"gemini-4-neon-medium\tGemini 4 Neon (Medium)",
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-high\tGemini 4 Neon (High) dup",
		"claude-opus-5-5-high\tClaude Opus 5.5 (High)",
		"not-a-tsv-banner-line",
		"",
	}, "\n")

	models := parseAgyModels([]byte(tsv))
	if len(models) != 3 {
		t.Fatalf("expected 3 agy models, got %d: %+v", len(models), models)
	}
	if models[0].ID != "gemini-4-neon-medium" || models[0].Provider != "google" {
		t.Fatalf("unexpected models[0]: %+v", models[0])
	}
	if models[2].ID != "claude-opus-5-5-high" || models[2].Provider != "anthropic" {
		t.Fatalf("unexpected models[2]: %+v", models[2])
	}
	if got := selectAgyDefault(models); got != "gemini-4-neon-high" {
		t.Fatalf("selectAgyDefault = %q, want gemini-4-neon-high", got)
	}
	if got := selectAgyDefault(models[:1]); got != "gemini-4-neon-medium" {
		t.Fatalf("selectAgyDefault fallback = %q, want gemini-4-neon-medium", got)
	}
}

func TestParseGeminiModels(t *testing.T) {
	// Include leading log noise to verify resilient JSON extraction.
	raw := "Loading models...\n" + `[
		{"modelId": "auto", "id": "auto", "displayName": "Auto"},
		{"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
		{"id": "gemini-3.5-flash", "displayName": "Gemini 3.5 Flash"}
	]`
	models, err := parseGeminiModels([]byte(raw))
	if err != nil {
		t.Fatalf("parseGeminiModels: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("expected 3 gemini models, got %d: %+v", len(models), models)
	}
	if models[0].ID != "auto" || models[0].Label != "Auto" || models[0].Provider != "google" {
		t.Fatalf("unexpected models[0]: %+v", models[0])
	}
	if models[1].ID != "gemini-2.5-pro" || models[1].Label != "Gemini 2.5 Pro" {
		t.Fatalf("unexpected models[1]: %+v", models[1])
	}
}

func TestParseOpenCodeModelsAndConfig(t *testing.T) {
	lines := strings.Join([]string{
		"",
		"openai/gpt-6.2-sol",
		"anthropic/claude-opus-5-5",
		"openai/gpt-6.2-sol",
		"amazon-bedrock/anthropic.claude-sonnet-5-5",
		"not-a-provider-model",
	}, "\n")
	models := parseOpenCodeModels([]byte(lines))
	wantIDs := []string{
		"openai/gpt-6.2-sol",
		"anthropic/claude-opus-5-5",
		"amazon-bedrock/anthropic.claude-sonnet-5-5",
	}
	var gotIDs []string
	for _, m := range models {
		gotIDs = append(gotIDs, m.ID)
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("opencode models mismatch:\n got=%v\nwant=%v", gotIDs, wantIDs)
	}
	if models[1].Provider != "anthropic" || models[1].Label != "claude-opus-5-5" {
		t.Fatalf("expected provider anthropic and stripped label claude-opus-5-5, got %+v", models[1])
	}
	if models[2].ID != "amazon-bedrock/anthropic.claude-sonnet-5-5" || models[2].Provider != "amazon-bedrock" || models[2].Label != "anthropic.claude-sonnet-5-5" {
		t.Fatalf("expected full ID with stripped label for amazon-bedrock model, got %+v", models[2])
	}
	if got := parseOpenCodeConfigModel([]byte(`{"model":"anthropic/claude-opus-5-5"}`)); got != "anthropic/claude-opus-5-5" {
		t.Fatalf("parseOpenCodeConfigModel = %q", got)
	}
}

func TestParsePiModelsAndSettings(t *testing.T) {
	table := strings.Join([]string{
		"provider        model                                    context  max-out  thinking  images",
		"-------------------------------------------------------------------------------------------",
		"amazon-bedrock  anthropic.claude-opus-5-5                1M       128K     yes       yes   ",
		"amazon-bedrock  anthropic.claude-sonnet-5-5              1M       128K     yes       yes   ",
		"openrouter      ~anthropic/claude-opus-latest            1M       128K     yes       yes   ",
		"deepseek        deepseek-chat                            128K     8K       no        no    ",
		"deepseek        deepseek-chat                            128K     8K       no        no    ",
	}, "\n")

	models := parsePiModels([]byte(table))
	if len(models) != 4 {
		t.Fatalf("expected 4 deduplicated pi models, got %d: %+v", len(models), models)
	}
	if models[1].ID != "amazon-bedrock/anthropic.claude-sonnet-5-5" || models[1].Provider != "amazon-bedrock" || models[1].Label != "anthropic.claude-sonnet-5-5" {
		t.Fatalf("unexpected amazon-bedrock pi model: %+v", models[1])
	}
	if models[2].ID != "openrouter/~anthropic/claude-opus-latest" || models[2].Provider != "openrouter" || models[2].Label != "~anthropic/claude-opus-latest" {
		t.Fatalf("unexpected openrouter pi model: %+v", models[2])
	}

	st := parsePiSettings([]byte(`{
		"defaultProvider": "amazon-bedrock",
		"defaultModel": "anthropic.claude-sonnet-5-5",
		"enabledModels": ["amazon-bedrock/anthropic.claude-*", "openrouter/*"]
	}`))
	filtered, def := applyPiSettings(models, st)
	if len(filtered) != 3 {
		t.Fatalf("expected 3 enabled pi models (deepseek filtered out), got %d: %+v", len(filtered), filtered)
	}
	if def != "amazon-bedrock/anthropic.claude-sonnet-5-5" {
		t.Fatalf("expected default amazon-bedrock/anthropic.claude-sonnet-5-5, got %q", def)
	}
}

func TestModelDiscoveryCacheTTLCoalescingAndRefresh(t *testing.T) {
	home := t.TempDir()
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "live-cc.json"), []byte(`{
		"catalog":{"config":{"models":[{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main"}]}}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var probeCalls atomic.Int32
	var failCodex atomic.Bool
	nowMu := sync.Mutex{}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	md := NewModelDiscovery(home)
	md.cacheTTL = 5 * time.Minute
	md.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	md.lookPathFn = func(bin string) (string, error) {
		if bin == "gemini" {
			return "", errors.New("not installed")
		}
		return "/usr/bin/" + bin, nil
	}
	md.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		probeCalls.Add(1)
		time.Sleep(15 * time.Millisecond)
		switch bin {
		case "codex":
			if failCodex.Load() {
				return nil, errors.New("timeout")
			}
			return []byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":1}]}`), nil
		case "agy":
			return []byte("gemini-4-neon-high\tGemini 4 Neon (High)\n"), nil
		case "opencode":
			return []byte("openai/gpt-6.2-sol\n"), nil
		case "pi":
			return []byte("provider model context\namazon-bedrock anthropic.claude-opus-5-5 1M\n"), nil
		default:
			return nil, errors.New("unexpected bin")
		}
	}

	// 1. Concurrent calls coalesce into a single probe run (4 subprocess CLIs: codex, agy, opencode, pi).
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			agents := md.Discover(context.Background())
			if len(agents) != 6 {
				t.Errorf("expected 6 agents, got %d", len(agents))
			}
		}()
	}
	wg.Wait()
	if got := probeCalls.Load(); got != 4 {
		t.Fatalf("expected coalesced probe calls = 4, got %d", got)
	}

	// 2. Cached call within 5m TTL performs 0 subprocess probes and marks gemini not installed.
	agents := md.Discover(context.Background())
	if got := probeCalls.Load(); got != 4 {
		t.Fatalf("expected cache hit with 0 new probes, got total %d", got)
	}
	byKind := make(map[AgentKind]AgentOption, len(agents))
	for _, a := range agents {
		byKind[a.Kind] = a
	}
	if byKind[AgentGemini].Installed || len(byKind[AgentGemini].Models) != 0 || byKind[AgentGemini].DefaultModel != "" {
		t.Fatalf("uninstalled gemini must have installed=false and empty models, got %+v", byKind[AgentGemini])
	}
	if byKind[AgentClaude].DefaultModel != "claude-opus-5-5" {
		t.Fatalf("expected live claude-opus-5-5, got %+v", byKind[AgentClaude])
	}
	for _, m := range byKind[AgentClaude].Models {
		if m.ID == "claude-sonnet-4-6" {
			t.Fatalf("stale claude-sonnet-4-6 must not appear when live catalog succeeded")
		}
	}

	// 3. Advance past 5m TTL + simulate codex probe failure -> falls back to lastGood!
	failCodex.Store(true)
	nowMu.Lock()
	now = now.Add(6 * time.Minute)
	nowMu.Unlock()

	agents2 := md.Discover(context.Background())
	if got := probeCalls.Load(); got != 8 {
		t.Fatalf("expected re-probe after TTL expiry (8 total), got %d", got)
	}
	for _, a := range agents2 {
		if a.Kind == AgentCodex {
			if !a.Installed || a.DefaultModel != "gpt-6.2-sol" || len(a.Models) != 1 {
				t.Fatalf("expected codex lastGood fallback gpt-6.2-sol, got %+v", a)
			}
		}
	}

	// 4. Explicit Invalidate() forces fresh probe immediately.
	failCodex.Store(false)
	md.Invalidate()
	_ = md.Discover(context.Background())
	if got := probeCalls.Load(); got != 12 {
		t.Fatalf("expected re-probe after Invalidate (12 total), got %d", got)
	}
}

func TestServerRefreshInvalidatesModelCacheAndDemoThreadsUseLiveDefault(t *testing.T) {
	home := t.TempDir()
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "cc-catalog-cc.json"), []byte(`{
		"catalog":{"config":{
			"provider_alias_targets":{"opus":{"default":"claude-opus-5-5"}},
			"models":[{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main"}]
		}}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"opus[1m]"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Config{
		RepoRoot: t.TempDir(),
		HomeDir:  home,
		Demo:     true,
	})
	defer srv.Close()

	var calls atomic.Int32
	srv.models.lookPathFn = func(bin string) (string, error) { return "/usr/bin/" + bin, nil }
	srv.models.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		calls.Add(1)
		switch bin {
		case "codex":
			return []byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":1}]}`), nil
		case "agy":
			return []byte("gemini-4-neon-high\tGemini 4 Neon (High)\n"), nil
		case "gemini":
			return []byte(`[{"id":"auto","displayName":"Auto"}]`), nil
		case "opencode":
			return []byte("openai/gpt-6.2-sol\n"), nil
		case "pi":
			return []byte("provider model\namazon-bedrock anthropic.claude-opus-5-5\n"), nil
		default:
			return nil, errors.New("unexpected")
		}
	}

	// Verify demo threads received live discovered Claude default model (claude-opus-5-5).
	local := srv.fleet.LocalSlug()
	for _, tc := range []struct{ machine, id string }{
		{local, "thr-gateway-latency"},
		{"billing-api", "thr-stripe-dispute"},
		{"prod-monitor", "thr-monitor-slo"},
	} {
		thr, err := srv.runner.GetThread(context.Background(), tc.machine, tc.id)
		if err != nil {
			t.Fatalf("GetThread %s/%s: %v", tc.machine, tc.id, err)
		}
		if thr.Model != "claude-opus-5-5" {
			t.Fatalf("demo thread %s model = %q, want live claude-opus-5-5", tc.id, thr.Model)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// First GET /agents probes all 5 subprocess CLIs once.
	raw1 := getRaw(t, ts.URL+"/api/v1/machines/"+local+"/agents")
	assertNoNullJSON(t, "GET /agents first", raw1)
	if calls.Load() != 5 {
		t.Fatalf("expected 5 subprocess probe calls on first GET /agents, got %d", calls.Load())
	}

	// Second GET /agents served from cache (0 new calls).
	_ = getRaw(t, ts.URL+"/api/v1/machines/"+local+"/agents")
	if calls.Load() != 5 {
		t.Fatalf("expected cached GET /agents with 0 new calls, got %d", calls.Load())
	}

	// POST /api/v1/refresh invalidates model cache.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/refresh", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/v1/refresh: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/refresh status = %d", resp.StatusCode)
	}

	// Next GET /agents re-probes live models.
	_ = getRaw(t, ts.URL+"/api/v1/machines/"+local+"/agents")
	if calls.Load() != 10 {
		t.Fatalf("expected re-probe after POST /api/v1/refresh (10 total), got %d", calls.Load())
	}
}

func TestBuildAgentCommandAllSixCLIs(t *testing.T) {
	tests := []struct {
		name     string
		spec     cliRunSpec
		wantBin  string
		wantArgs []string
	}{
		{
			name:     "claude passes --model",
			spec:     cliRunSpec{Agent: AgentClaude, Model: "claude-opus-5-5", Prompt: "hi"},
			wantBin:  "claude",
			wantArgs: []string{"-p", "--output-format", "stream-json", "--verbose", "--model", "claude-opus-5-5", "hi"},
		},
		{
			name:     "agy passes --model including any real or custom model ID",
			spec:     cliRunSpec{Agent: AgentAgy, Model: "gemini-4-neon-high", Prompt: "hi"},
			wantBin:  "agy",
			wantArgs: []string{"--disable-slash-commands", "--model", "gemini-4-neon-high", "-p", "hi"},
		},
		{
			name:     "agy does not special-case drop gemini-3-pro",
			spec:     cliRunSpec{Agent: AgentAgy, Model: "gemini-3-pro", Prompt: "hi"},
			wantBin:  "agy",
			wantArgs: []string{"--disable-slash-commands", "--model", "gemini-3-pro", "-p", "hi"},
		},
		{
			name:     "codex passes -m",
			spec:     cliRunSpec{Agent: AgentCodex, Model: "gpt-6.2-sol", Prompt: "hi"},
			wantBin:  "codex",
			wantArgs: []string{"exec", "-m", "gpt-6.2-sol", "hi"},
		},
		{
			name:     "gemini passes -m",
			spec:     cliRunSpec{Agent: AgentGemini, Model: "gemini-2.5-pro", Prompt: "hi"},
			wantBin:  "gemini",
			wantArgs: []string{"-m", "gemini-2.5-pro", "-p", "hi"},
		},
		{
			name:     "opencode passes -m",
			spec:     cliRunSpec{Agent: AgentOpenCode, Model: "anthropic/claude-opus-5-5", Prompt: "hi"},
			wantBin:  "opencode",
			wantArgs: []string{"run", "-m", "anthropic/claude-opus-5-5", "hi"},
		},
		{
			name:     "pi splits provider/model into --provider and --model",
			spec:     cliRunSpec{Agent: AgentPi, Model: "openrouter/~anthropic/claude-opus-latest", Prompt: "hi"},
			wantBin:  "pi",
			wantArgs: []string{"-p", "--provider", "openrouter", "--model", "~anthropic/claude-opus-latest", "hi"},
		},
		{
			name:     "pi without provider slash passes --model",
			spec:     cliRunSpec{Agent: AgentPi, Model: "sonnet", Prompt: "hi"},
			wantBin:  "pi",
			wantArgs: []string{"-p", "--model", "sonnet", "hi"},
		},
		{
			name:     "pi rejects flag-injection after provider slash",
			spec:     cliRunSpec{Agent: AgentPi, Model: "openrouter/--evil-flag", Prompt: "hi"},
			wantBin:  "pi",
			wantArgs: []string{"-p", "hi"},
		},
		{
			name:     "pi rejects short flag-injection after provider slash",
			spec:     cliRunSpec{Agent: AgentPi, Model: "openrouter/-x", Prompt: "hi"},
			wantBin:  "pi",
			wantArgs: []string{"-p", "hi"},
		},
		{
			name:     "pi rejects empty model or provider around slash",
			spec:     cliRunSpec{Agent: AgentPi, Model: "openrouter/", Prompt: "hi"},
			wantBin:  "pi",
			wantArgs: []string{"-p", "hi"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bin, args := buildAgentCommand(tc.spec)
			if bin != tc.wantBin {
				t.Fatalf("bin = %q, want %q", bin, tc.wantBin)
			}
			if !reflect.DeepEqual(args, tc.wantArgs) {
				t.Fatalf("args mismatch:\n got=%#v\nwant=%#v", args, tc.wantArgs)
			}
		})
	}
}

func TestModelDiscoveryDetachedFlightAndShortRetryTTL(t *testing.T) {
	home := t.TempDir()
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "live-cc.json"), []byte(`{
		"catalog":{"config":{"models":[{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main"}]}}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	nowMu := sync.Mutex{}
	now := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)

	probeStarted := make(chan struct{}, 1)
	releaseProbe := make(chan struct{})
	var probeCtxCancelled atomic.Bool
	var codexCalls atomic.Int32
	var failCodex atomic.Bool

	md := NewModelDiscovery(home)
	md.cacheTTL = 5 * time.Minute
	md.retryTTL = 30 * time.Second
	md.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	md.lookPathFn = func(bin string) (string, error) {
		if bin == "claude" || bin == "codex" {
			return "/usr/bin/" + bin, nil
		}
		return "", errors.New("not installed")
	}
	md.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin != "codex" {
			return nil, errors.New("unexpected bin")
		}
		call := codexCalls.Add(1)
		if call == 1 {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseProbe:
			case <-ctx.Done():
				probeCtxCancelled.Store(true)
				return nil, ctx.Err()
			}
		}
		if failCodex.Load() {
			return nil, errors.New("transient codex failure")
		}
		return []byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":1}]}`), nil
	}

	// 1. Caller A starts flight; Caller B coalesces on same flight; Caller A cancels mid-probe.
	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan []AgentOption, 1)
	go func() {
		doneA <- md.Discover(ctxA)
	}()

	<-probeStarted

	doneB := make(chan []AgentOption, 1)
	go func() {
		doneB <- md.Discover(context.Background())
	}()

	// Let Caller B join the in-flight probe before Caller A cancels.
	time.Sleep(15 * time.Millisecond)
	cancelA()

	// Caller A must unblock promptly on cancellation.
	select {
	case <-doneA:
	case <-time.After(time.Second):
		t.Fatal("Caller A did not return promptly after ctx cancellation")
	}

	// Release the probe and verify Caller B receives full live results without cancellation.
	close(releaseProbe)
	var resB []AgentOption
	select {
	case resB = <-doneB:
	case <-time.After(2 * time.Second):
		t.Fatal("Caller B did not receive coalesced probe result")
	}
	if probeCtxCancelled.Load() {
		t.Fatal("Caller A cancellation poisoned the detached coalesced probe context")
	}
	var gotCodex AgentOption
	for _, a := range resB {
		if a.Kind == AgentCodex {
			gotCodex = a
		}
	}
	if gotCodex.DefaultModel != "gpt-6.2-sol" || len(gotCodex.Models) != 1 {
		t.Fatalf("Caller B expected live codex gpt-6.2-sol, got %+v", gotCodex)
	}
	if codexCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 coalesced codex probe call, got %d", codexCalls.Load())
	}

	// 2. Transient failure on an installed CLI caches with short retryTTL (30s), not 5m.
	md.Invalidate()
	failCodex.Store(true)
	_ = md.Discover(context.Background())
	if codexCalls.Load() != 2 {
		t.Fatalf("expected 2nd codex probe after Invalidate, got %d", codexCalls.Load())
	}

	// Within 30s retry window: served from cache (0 new probes).
	nowMu.Lock()
	now = now.Add(15 * time.Second)
	nowMu.Unlock()
	_ = md.Discover(context.Background())
	if codexCalls.Load() != 2 {
		t.Fatalf("expected cache hit within 30s retry window, got %d calls", codexCalls.Load())
	}

	// Past 30s retry window (well before 5m TTL): re-probes and recovers!
	failCodex.Store(false)
	nowMu.Lock()
	now = now.Add(20 * time.Second) // total +35s since degraded probe
	nowMu.Unlock()
	recovered := md.Discover(context.Background())
	if codexCalls.Load() != 3 {
		t.Fatalf("expected retry probe after 30s degraded TTL, got %d calls", codexCalls.Load())
	}
	for _, a := range recovered {
		if a.Kind == AgentCodex && a.DefaultModel != "gpt-6.2-sol" {
			t.Fatalf("expected recovered codex gpt-6.2-sol, got %+v", a)
		}
	}

	// 3. Now that all installed CLIs succeeded, cache stays fresh past 35s (full 5m TTL).
	nowMu.Lock()
	now = now.Add(60 * time.Second)
	nowMu.Unlock()
	_ = md.Discover(context.Background())
	if codexCalls.Load() != 3 {
		t.Fatalf("expected full 5m cache TTL after healthy probe, got %d calls", codexCalls.Load())
	}
}

func TestModelDiscoverySWRAndDegradedBackoff(t *testing.T) {
	home := t.TempDir()
	nowMu := sync.Mutex{}
	now := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)

	var calls atomic.Int32
	var failProbe atomic.Bool
	blockSecond := make(chan struct{})
	secondStarted := make(chan struct{}, 1)

	md := NewModelDiscovery(home)
	md.cacheTTL = 5 * time.Minute
	md.retryTTL = 30 * time.Second
	md.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	md.lookPathFn = func(bin string) (string, error) {
		if bin == "codex" {
			return "/usr/bin/codex", nil
		}
		return "", errors.New("not installed")
	}
	md.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		n := calls.Add(1)
		if n == 2 {
			select {
			case secondStarted <- struct{}{}:
			default:
			}
			<-blockSecond
		}
		if failProbe.Load() {
			return nil, errors.New("not logged in")
		}
		if n == 1 {
			return []byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":1}]}`), nil
		}
		return []byte(`{"models":[{"slug":"gpt-6.3-pro","display_name":"GPT-6.3-Pro","visibility":"list","priority":1}]}`), nil
	}

	// Cold call populates cache.
	first := md.DiscoverSWR(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("cold calls = %d, want 1", calls.Load())
	}
	if first[1].DefaultModel != "gpt-6.2-sol" {
		t.Fatalf("cold codex default = %q, want gpt-6.2-sol", first[1].DefaultModel)
	}

	// Advance past 5m TTL: DiscoverSWR returns cached snapshot immediately without blocking on call #2.
	nowMu.Lock()
	now = now.Add(6 * time.Minute)
	nowMu.Unlock()

	t0 := time.Now()
	stale := md.DiscoverSWR(context.Background())
	if elapsed := time.Since(t0); elapsed > 200*time.Millisecond {
		t.Fatalf("DiscoverSWR blocked for %v while refreshing stale cache", elapsed)
	}
	if stale[1].DefaultModel != "gpt-6.2-sol" {
		t.Fatalf("stale codex default = %q, want gpt-6.2-sol", stale[1].DefaultModel)
	}

	select {
	case <-secondStarted:
	case <-time.After(time.Second):
		t.Fatal("background SWR refresh did not start")
	}
	close(blockSecond)

	// Wait briefly for background refresh to commit.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cur := md.DiscoverSWR(context.Background())
		if cur[1].DefaultModel == "gpt-6.3-pro" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := md.DiscoverSWR(context.Background())[1].DefaultModel; got != "gpt-6.3-pro" {
		t.Fatalf("refreshed codex default = %q, want gpt-6.3-pro", got)
	}

	// Repeated degraded probes back off (30s -> 60s) instead of hammering every 30s.
	md.Invalidate()
	failProbe.Store(true)
	_ = md.Discover(context.Background()) // degradedStreak=1 -> 30s
	beforeBackoff := calls.Load()
	nowMu.Lock()
	now = now.Add(35 * time.Second)
	nowMu.Unlock()
	_ = md.Discover(context.Background()) // degradedStreak=2 -> 60s
	if calls.Load() != beforeBackoff+1 {
		t.Fatalf("expected 1 retry after 30s, got %d", calls.Load()-beforeBackoff)
	}
	// At +40s (< 60s backoff), must still serve cached without re-probing.
	nowMu.Lock()
	now = now.Add(40 * time.Second)
	nowMu.Unlock()
	_ = md.Discover(context.Background())
	if calls.Load() != beforeBackoff+1 {
		t.Fatalf("expected 60s exponential backoff to hold at +40s, got extra probe")
	}
}

func TestTranscriptScannerUsesAttachedModelDiscovery(t *testing.T) {
	home := t.TempDir()
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "scoped-cc.json"), []byte(`{
		"catalog":{"config":{"models":[{"id":"claude-scoped-test-9","name":"Scoped 9","section":"main"}]}}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	projDir := filepath.Join(home, ".claude", "projects", "-home-dev-app")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Transcript has a user turn but no assistant message with a model field yet.
	transcript := `{"type":"user","uuid":"u1","cwd":"/home/dev/app","timestamp":"2026-12-09T12:00:00Z","message":{"content":"hello world"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "sess-nomodel.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}

	md := NewModelDiscovery(home)
	md.lookPathFn = func(bin string) (string, error) {
		if bin == "claude" {
			return "/usr/bin/claude", nil
		}
		return "", errors.New("not installed")
	}

	ts := NewTranscriptScanner(home)
	ts.SetModelDiscovery(md)

	sums := ts.ScanLocalSummaries("local", nil, "/home/dev/app")
	if len(sums) != 1 {
		t.Fatalf("expected 1 transcript summary, got %d", len(sums))
	}
	if sums[0].Model != "claude-scoped-test-9" {
		t.Fatalf("ScanLocalSummaries model = %q, want claude-scoped-test-9 from ts.models", sums[0].Model)
	}

	detail, ok := ts.LoadLocalDetail("local", "sess-nomodel", nil, "/home/dev/app")
	if !ok {
		t.Fatal("LoadLocalDetail returned ok=false")
	}
	if detail.Model != "claude-scoped-test-9" {
		t.Fatalf("LoadLocalDetail model = %q, want claude-scoped-test-9 from ts.models", detail.Model)
	}
}

// TestLiveDiscoverAgentsSmoke runs the agent CLIs this machine has, with
// its real home: a live check of whatever is installed and logged in, not
// a unit test. On the suite's box an installed opencode with no models
// failed it (2026-12-21). The cache, the six kinds and the JSON shape are
// held by the tests above with stand-in binaries.
func TestLiveDiscoverAgentsSmoke(t *testing.T) {
	if os.Getenv("REPOSE_LIVE_AGENTS") != "1" {
		t.Skip("set REPOSE_LIVE_AGENTS=1 to run the installed agent CLIs")
	}
	t0 := time.Now()
	agents := DiscoverAgents()
	coldDur := time.Since(t0)

	t1 := time.Now()
	cached := DiscoverAgents()
	warmDur := time.Since(t1)

	if len(agents) != 6 || len(cached) != 6 {
		t.Fatalf("expected 6 agents, got cold=%d warm=%d", len(agents), len(cached))
	}
	if warmDur > 50*time.Millisecond {
		t.Fatalf("expected warm cached DiscoverAgents to be fast, took %v", warmDur)
	}

	raw, err := json.Marshal(map[string]any{"agents": agents})
	if err != nil {
		t.Fatalf("marshal agents: %v", err)
	}
	assertNoNullJSON(t, "live DiscoverAgents()", raw)

	for _, a := range agents {
		t.Logf("live agent=%-8s installed=%-5v models=%-4d default=%q", a.Kind, a.Installed, len(a.Models), a.DefaultModel)
		if a.Installed {
			if len(a.Models) == 0 {
				t.Errorf("installed agent %s returned 0 models", a.Kind)
			}
			if a.DefaultModel == "" {
				t.Errorf("installed agent %s returned empty default_model", a.Kind)
			}
		}
	}
	t.Logf("live DiscoverAgents timings: cold=%v warm=%v", coldDur, warmDur)
}

func TestModelDiscoveryDiskCacheSurvivesRestartAndAvoidsOneModelFallback(t *testing.T) {
	home := t.TempDir()
	// Plant a recent agy transcript containing only a single model to reproduce
	// the cold-start 1-model fallback scenario.
	trDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-1", ".system_generated", "logs")
	if err := os.MkdirAll(trDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trDir, "transcript.jsonl"), []byte(`{"model":"gemini-4-neon-high"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 20, 14, 44, 0, 0, time.UTC)
	agyTSV := strings.Join([]string{
		"gemini-4-neon-high\tGemini Neon (High)",
		"gemini-4-neon-low\tGemini Neon (Low)",
		"gemini-4-carbon-high\tGemini Carbon (High)",
		"claude-opus-5-5-high\tClaude Opus 5.5 (High)",
	}, "\n")

	// 1. First process instance discovers all 4 live Antigravity models and persists disk cache.
	md1 := NewModelDiscovery(home)
	md1.nowFn = func() time.Time { return now }
	md1.lookPathFn = func(bin string) (string, error) {
		if bin == "agy" {
			return "/usr/local/bin/agy", nil
		}
		return "", errors.New("not installed")
	}
	md1.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == "agy" {
			return []byte(agyTSV), nil
		}
		return nil, errors.New("unexpected")
	}

	first := md1.Discover(context.Background())
	var firstAgy AgentOption
	for _, a := range first {
		if a.Kind == AgentAgy {
			firstAgy = a
		}
	}
	if !firstAgy.Installed || firstAgy.Degraded || len(firstAgy.Models) != 4 {
		t.Fatalf("first agy = %+v, want 4 live non-degraded models", firstAgy)
	}

	// 2. Simulate repose-workspace idle restart: new ModelDiscovery instance where
	// the live agy probe fails (e.g. cold-start timeout). It must keep all 4 models
	// from the persisted disk cache instead of shrinking to the 1-model transcript fallback.
	var probeDone atomic.Bool
	var failAgy atomic.Bool
	failAgy.Store(true)

	md2 := NewModelDiscovery(home)
	md2.nowFn = func() time.Time { return now.Add(35 * time.Minute) }
	md2.lookPathFn = md1.lookPathFn
	md2.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		defer probeDone.Store(true)
		if failAgy.Load() {
			return nil, context.DeadlineExceeded
		}
		return []byte(agyTSV), nil
	}

	swr := md2.DiscoverSWR(context.Background())
	var swrAgy AgentOption
	for _, a := range swr {
		if a.Kind == AgentAgy {
			swrAgy = a
		}
	}
	if !swrAgy.Installed || !swrAgy.Degraded || len(swrAgy.Models) != 4 {
		t.Fatalf("cold SWR after restart = %+v, want 4 disk-cached models with degraded=true", swrAgy)
	}

	// Wait for the background failed probe to finish, then confirm we still have 4 models (not 1).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !probeDone.Load() {
		time.Sleep(5 * time.Millisecond)
	}
	afterFail := md2.Discover(context.Background())
	var failAgyOpt AgentOption
	for _, a := range afterFail {
		if a.Kind == AgentAgy {
			failAgyOpt = a
		}
	}
	if !failAgyOpt.Installed || !failAgyOpt.Degraded || len(failAgyOpt.Models) != 4 {
		t.Fatalf("after failed probe = %+v, want 4 lastGood models with degraded=true", failAgyOpt)
	}

	// 3. Once live probe recovers, Degraded clears back to false.
	failAgy.Store(false)
	md2.Invalidate()
	recovered := md2.Discover(context.Background())
	var recAgy AgentOption
	for _, a := range recovered {
		if a.Kind == AgentAgy {
			recAgy = a
		}
	}
	if !recAgy.Installed || recAgy.Degraded || len(recAgy.Models) != 4 {
		t.Fatalf("recovered agy = %+v, want 4 live models with degraded=false", recAgy)
	}
}

func TestModelDiscoveryDegradedFlagOnTranscriptFallback(t *testing.T) {
	home := t.TempDir()
	trDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-1", ".system_generated", "logs")
	if err := os.MkdirAll(trDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trDir, "transcript.jsonl"), []byte(`{"model":"gemini-4-neon-high"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	md := NewModelDiscovery(home)
	md.lookPathFn = func(bin string) (string, error) {
		if bin == "agy" {
			return "/usr/local/bin/agy", nil
		}
		return "", errors.New("not installed")
	}
	md.runCmdFn = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}

	got := md.Discover(context.Background())
	var agyOpt AgentOption
	for _, a := range got {
		if a.Kind == AgentAgy {
			agyOpt = a
		}
	}
	if !agyOpt.Installed || !agyOpt.Degraded || len(agyOpt.Models) != 1 || agyOpt.Models[0].ID != "gemini-4-neon-high" {
		t.Fatalf("transcript fallback agy = %+v, want degraded=true with 1 transcript model", agyOpt)
	}
}

func TestClaudeAndCodexVersionAndDisabledModelFiltering(t *testing.T) {
	t.Run("claude catalog filters disabled rows, min_claude_code_version, and claude.json update-required floors", func(t *testing.T) {
		home := t.TempDir()
		catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
		if err := os.MkdirAll(catDir, 0o755); err != nil {
			t.Fatal(err)
		}
		catJSON := `{"catalog":{"config":{
			"provider_alias_targets":{"opus":{"default":"claude-opus-5-6"},"sonnet":{"default":"claude-sonnet-5-5"}},
			"models":[
				{"id":"claude-opus-5-6","name":"Opus 5.6","section":"main"},
				{"id":"claude-fable-5-2","name":"Fable 5.2","section":"main","min_claude_code_version":"2.1.350"},
				{"id":"claude-disabled-1","name":"Locked","section":"main","disabled":true},
				{"id":"claude-reason-1","name":"Plan Only","section":"main","disabled_reason":{"type":"plan_required","required_plan":"max"}},
				{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main","min_claude_code_version":"2.1.280"},
				{"id":"claude-sonnet-5-5","name":"Sonnet 5.5","section":"main"}
			]
		}}}`
		if err := os.WriteFile(filepath.Join(catDir, "acct-cc.json"), []byte(catJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		claudeJSON := `{"additionalModelOptionsCache":[
			{"value":"cc-update-required-1","label":"Opus 5.6 (disabled)","description":"Update to 2.1.354+ to use Opus 5.6","disabled":true}
		]}`
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(claudeJSON), 0o600); err != nil {
			t.Fatal(err)
		}

		// On 2.1.332: Opus 5.6 (<2.1.354 via claude.json floor), Fable 5.2 (<2.1.350), and disabled rows are filtered.
		mdOld := NewModelDiscovery(home)
		mdOld.cliVersionFn = func(context.Context, string) string { return "2.1.332" }
		modelsOld, defOld, ok := mdOld.probeClaude()
		if !ok {
			t.Fatalf("expected ok=true on 2.1.332")
		}
		var idsOld []string
		for _, m := range modelsOld {
			idsOld = append(idsOld, m.ID)
		}
		if !reflect.DeepEqual(idsOld, []string{"claude-opus-5-5", "claude-sonnet-5-5"}) || defOld != "claude-opus-5-5" {
			t.Fatalf("2.1.332 got ids=%v def=%q, want [claude-opus-5-5 claude-sonnet-5-5] def=claude-opus-5-5", idsOld, defOld)
		}

		// On 2.1.358: Opus 5.6 and Fable 5.2 unlock while disabled rows stay filtered.
		mdNew := NewModelDiscovery(home)
		mdNew.cliVersionFn = func(context.Context, string) string { return "2.1.358" }
		modelsNew, defNew, ok := mdNew.probeClaude()
		if !ok {
			t.Fatalf("expected ok=true on 2.1.358")
		}
		var idsNew []string
		for _, m := range modelsNew {
			idsNew = append(idsNew, m.ID)
		}
		if !reflect.DeepEqual(idsNew, []string{"claude-opus-5-6", "claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5"}) || defNew != "claude-opus-5-6" {
			t.Fatalf("2.1.358 got ids=%v def=%q", idsNew, defNew)
		}
	})

	t.Run("codex filters supported_in_api=false and minimal_client_version above installed", func(t *testing.T) {
		payload := `{"models":[
			{"slug":"gpt-future","display_name":"GPT Future","visibility":"list","priority":0,"supported_in_api":true,"minimal_client_version":"0.180.0"},
			{"slug":"gpt-web-only","display_name":"GPT Web Only","visibility":"list","priority":1,"supported_in_api":false},
			{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":2,"supported_in_api":true,"minimal_client_version":"0.170.0"}
		]}`
		oldModels, err := parseCodexModelsWithVersion([]byte(payload), "0.172.0")
		if err != nil {
			t.Fatal(err)
		}
		if len(oldModels) != 1 || oldModels[0].ID != "gpt-6.2-sol" {
			t.Fatalf("codex 0.172.0 got %+v, want [gpt-6.2-sol]", oldModels)
		}
		newModels, err := parseCodexModelsWithVersion([]byte(payload), "0.180.0")
		if err != nil {
			t.Fatal(err)
		}
		if len(newModels) != 2 || newModels[0].ID != "gpt-future" || newModels[1].ID != "gpt-6.2-sol" {
			t.Fatalf("codex 0.180.0 got %+v, want [gpt-future gpt-6.2-sol]", newModels)
		}
	})

	t.Run("disk cache strips previously poisoned cc-update-required entries and InvalidateAgent clears lastGood", func(t *testing.T) {
		home := t.TempDir()
		poisoned := map[AgentKind]AgentOption{
			AgentClaude: {
				Kind:         AgentClaude,
				Label:        "Claude Code",
				Installed:    true,
				DefaultModel: "cc-update-required-1",
				Models: []AgentModelOption{
					{ID: "cc-update-required-1", Label: "Opus 5.6 (disabled)", Provider: "anthropic", Section: "main"},
				},
			},
			AgentCodex: {
				Kind:         AgentCodex,
				Label:        "Codex",
				Installed:    true,
				DefaultModel: "gpt-6.2-sol",
				Models: []AgentModelOption{
					{ID: "gpt-6.2-sol", Label: "GPT-6.2-Sol", Provider: "openai", Section: "main"},
				},
			},
		}
		saveModelDiskCache(home, time.Now(), poisoned)

		md := NewModelDiscovery(home)
		md.lookPathFn = func(bin string) (string, error) {
			if bin == "claude" || bin == "codex" {
				return "/usr/bin/" + bin, nil
			}
			return "", errors.New("missing")
		}
		md.runCmdFn = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("fail") }

		snap := md.Snapshot()
		for _, a := range snap {
			if a.Kind == AgentClaude {
				for _, m := range a.Models {
					if strings.HasPrefix(m.ID, "cc-update-required") {
						t.Fatalf("poisoned disk cache leaked into Snapshot: %+v", a)
					}
				}
			}
		}

		// InvalidateAgent removes codex lastGood without waiting on TTL.
		md.InvalidateAgent(AgentCodex)
		if _, err := os.Stat(modelDiskCachePath(home)); !os.IsNotExist(err) {
			t.Fatalf("expected disk cache file removed when last agent cleared, err=%v", err)
		}
	})

	t.Run("claude catalog write busts TTL cache and fires onUpdated callback", func(t *testing.T) {
		home := t.TempDir()
		md := NewModelDiscovery(home)
		md.lookPathFn = func(bin string) (string, error) {
			if bin == "claude" {
				return "/usr/bin/claude", nil
			}
			return "", errors.New("missing")
		}
		md.runCmdFn = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("unused") }

		updatedCh := make(chan []AgentOption, 4)
		md.SetOnUpdated(func(opts []AgentOption) {
			updatedCh <- opts
		})

		first := md.Discover(context.Background())
		if first[0].DefaultModel != "sonnet" {
			t.Fatalf("initial fallback default = %q, want sonnet", first[0].DefaultModel)
		}
		<-updatedCh // initial population

		// Simulate Claude writing ~/.claude/cache/model-catalog/fresh-cc.json after login/first turn.
		catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
		if err := os.MkdirAll(catDir, 0o755); err != nil {
			t.Fatal(err)
		}
		catJSON := `{"catalog":{"config":{"models":[{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main"}]}}}`
		if err := os.WriteFile(filepath.Join(catDir, "fresh-cc.json"), []byte(catJSON), 0o600); err != nil {
			t.Fatal(err)
		}

		if !md.RefreshIfClaudeCatalogChanged() {
			t.Fatalf("expected RefreshIfClaudeCatalogChanged to trigger refresh")
		}
		select {
		case next := <-updatedCh:
			if next[0].DefaultModel != "claude-opus-5-5" || next[0].Degraded {
				t.Fatalf("expected refreshed claude-opus-5-5 non-degraded, got %+v", next[0])
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for onUpdated callback after catalog write")
		}
	})
}

func TestSelectAgyDefaultSkipsOrchestratorWhenFlagshipRotates(t *testing.T) {
	models := parseAgyModels([]byte(strings.Join([]string{
		"gemini-5-neon-high\tGemini 5 Neon (High)",
		"gemini-5-neon-low\tGemini 5 Neon (Low)",
		"gemini-pro-orchestrator-neon\tOrchestrator Neon",
	}, "\n")))
	if len(models) != 3 || models[0].ID != "gemini-pro-orchestrator-neon" {
		t.Fatalf("expected orchestrator sorted first, got %+v", models)
	}
	if got := selectAgyDefault(models); got != "gemini-5-neon-high" {
		t.Fatalf("selectAgyDefault = %q, want gemini-5-neon-high (must skip orchestrator)", got)
	}
}

func TestModelDiscoveryAgentsForResolveRefreshesStaleDiskCacheAndConfigChanges(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)

	// Seed a stale disk cache claiming Claude default is claude-opus-5-5.
	saveModelDiskCache(home, now.Add(-1*time.Hour), map[AgentKind]AgentOption{
		AgentClaude: {
			Kind:         AgentClaude,
			Label:        "Claude Code",
			Installed:    true,
			DefaultModel: "claude-opus-5-5",
			Models:       []AgentModelOption{{ID: "claude-opus-5-5", Label: "Opus 5.5", Section: "main"}},
		},
		AgentCodex: {
			Kind:         AgentCodex,
			Label:        "Codex",
			Installed:    true,
			DefaultModel: "gpt-6.1-sol",
			Models:       []AgentModelOption{{ID: "gpt-6.1-sol", Label: "GPT-6.1-Sol", Section: "main"}},
		},
	})

	// Write a fresh live Claude catalog on disk with claude-opus-5-6 and claude-fable-5-2.
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	catJSON := `{"catalog":{"config":{"provider_alias_targets":{"opus":{"default":"claude-opus-5-6"}},"models":[{"id":"claude-opus-5-6","name":"Opus 5.6","section":"main"},{"id":"claude-fable-5-2","name":"Fable 5.2","section":"main"},{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main"}]}}}`
	if err := os.WriteFile(filepath.Join(catDir, "live-cc.json"), []byte(catJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"opus[1m]"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also write a fresh ~/.codex/config.toml pointing at gpt-6.2-sol.
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte("model = \"gpt-6.2-sol\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	md := NewModelDiscovery(home)
	md.nowFn = func() time.Time { return now }
	md.lookPathFn = func(bin string) (string, error) {
		if bin == "claude" || bin == "codex" {
			return "/usr/bin/" + bin, nil
		}
		return "", errors.New("missing")
	}
	md.cliVersionFn = func(_ context.Context, bin string) string {
		if bin == "claude" {
			return "2.1.354"
		}
		return "0.175.0"
	}
	md.runCmdFn = func(_ context.Context, bin string, _ ...string) ([]byte, error) {
		if bin == "codex" {
			return []byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":0}]}`), nil
		}
		return nil, errors.New("unused")
	}

	// AgentsForResolve(AgentClaude) must NOT serve stale disk cache claude-opus-5-5.
	gotClaude := md.AgentsForResolve(context.Background(), AgentClaude)
	var claudeOpt *AgentOption
	for i := range gotClaude {
		if gotClaude[i].Kind == AgentClaude {
			claudeOpt = &gotClaude[i]
			break
		}
	}
	if claudeOpt == nil || claudeOpt.DefaultModel != "claude-opus-5-6" || claudeOpt.InstalledVersion != "2.1.354" {
		t.Fatalf("expected live claude-opus-5-6 (v2.1.354), got %+v", claudeOpt)
	}

	// AgentsForResolve(AgentCodex) overlays fresh ~/.codex/config.toml even on stale cache.
	gotCodex := md.AgentsForResolve(context.Background(), AgentCodex)
	var codexOpt *AgentOption
	for i := range gotCodex {
		if gotCodex[i].Kind == AgentCodex {
			codexOpt = &gotCodex[i]
			break
		}
	}
	if codexOpt == nil || codexOpt.DefaultModel != "gpt-6.2-sol" {
		t.Fatalf("expected fresh codex config default gpt-6.2-sol, got %+v", codexOpt)
	}
}

func TestParseClaudeAndCodexVersionGatedMetadata(t *testing.T) {
	catJSON := `{
		"catalog":{"config":{
			"provider_alias_targets":{"opus":{"default":"claude-opus-5-6"}},
			"models":[
				{"id":"claude-opus-5-6","name":"Opus 5.6","section":"main"},
				{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main","min_claude_code_version":"2.1.280"},
				{"id":"claude-fable-5-2","name":"Fable 5.2","section":"main","min_claude_code_version":"2.1.290"}
			]
		}}
	}`
	extra := parseClaudeDisabledMinVersions([]byte(`{"additionalModelOptionsCache":[{"value":"cc-update-required-1","label":"Opus 5.6 (disabled)","description":"Update to 2.1.354+ to use Opus 5.6","disabled":true}]}`))
	models, _, gated, err := parseClaudeCatalogWithVersionDetails([]byte(catJSON), "2.1.332", extra)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "claude-opus-5-5" || models[1].ID != "claude-fable-5-2" {
		t.Fatalf("unexpected enabled claude models: %+v", models)
	}
	if len(gated) != 1 || gated[0].ID != "claude-opus-5-6" || gated[0].MinVersion != "2.1.354" {
		t.Fatalf("unexpected claude version_gated: %+v", gated)
	}

	codexJSON := `{"models":[
		{"slug":"gpt-future","display_name":"GPT Future","visibility":"list","priority":0,"supported_in_api":true,"minimal_client_version":"0.180.0"},
		{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":1,"supported_in_api":true,"minimal_client_version":"0.170.0"}
	]}`
	cModels, cGated, err := parseCodexModelsWithVersionDetails([]byte(codexJSON), "0.172.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(cModels) != 1 || cModels[0].ID != "gpt-6.2-sol" {
		t.Fatalf("unexpected enabled codex models: %+v", cModels)
	}
	if len(cGated) != 1 || cGated[0].ID != "gpt-future" || cGated[0].MinVersion != "0.180.0" {
		t.Fatalf("unexpected codex version_gated: %+v", cGated)
	}
}
