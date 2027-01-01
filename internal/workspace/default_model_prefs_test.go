package workspace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestServerDefaultModelPreferencesPersistence(t *testing.T) {
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	attDir := t.TempDir()
	prefsPath := filepath.Join(t.TempDir(), "workspace-prefs.json")

	srv := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		AttachmentDir: attDir,
		PrefsPath:     prefsPath,
		Demo:          true,
	})
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// 1. Save default_agent, default_model, default_effort via PATCH /preferences.
	res := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"default_agent":  "agy",
		"default_model":  "gemini-4-neon-high",
		"default_effort": "high",
	})
	var prefs MachinePreferences
	_ = json.NewDecoder(res.Body).Decode(&prefs)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("PATCH default model status=%d, want 200", res.StatusCode)
	}
	if prefs.DefaultAgent != AgentAgy || prefs.DefaultModel != "gemini-4-neon-high" || prefs.DefaultEffort != EffortHigh {
		t.Fatalf("unexpected preferences after PATCH: %+v", prefs)
	}

	// 2. Partial PATCH for notify_when_away preserves default model fields.
	res2 := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"notify_when_away": true,
	})
	var prefs2 MachinePreferences
	_ = json.NewDecoder(res2.Body).Decode(&prefs2)
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusOK || !prefs2.NotifyWhenAway ||
		prefs2.DefaultAgent != AgentAgy || prefs2.DefaultModel != "gemini-4-neon-high" || prefs2.DefaultEffort != EffortHigh {
		t.Fatalf("partial PATCH clobbered default model: status=%d prefs=%+v", res2.StatusCode, prefs2)
	}

	// 3. Invalid values return 400 and leave saved preferences untouched.
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{name: "bad agent", body: map[string]any{"default_agent": "cursor"}},
		{name: "bad model", body: map[string]any{"default_model": "--flag-injection"}},
		{name: "bad effort", body: map[string]any{"default_effort": "extreme"}},
	} {
		bad := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", tc.body)
		_ = bad.Body.Close()
		if bad.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400", tc.name, bad.StatusCode)
		}
	}

	// 4. Restart server with same PrefsPath and verify disk persistence.
	srv2 := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		AttachmentDir: attDir,
		PrefsPath:     prefsPath,
		Demo:          true,
	})
	defer srv2.Close()
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	reloaded := getJSON[MachinePreferences](t, ts2.URL+"/api/v1/machines/"+local+"/preferences")
	if !reloaded.NotifyWhenAway || reloaded.DefaultAgent != AgentAgy || reloaded.DefaultModel != "gemini-4-neon-high" || reloaded.DefaultEffort != EffortHigh {
		t.Fatalf("default model preferences did not survive restart: %+v", reloaded)
	}

	// 5. POST /threads without explicit agent/model/effort inherits persisted defaults.
	createRes := doJSONRequest(t, http.MethodPost, ts2.URL+"/api/v1/machines/"+local+"/threads", map[string]any{
		"title": "Inherited defaults",
	})
	var created struct {
		Thread ThreadDetail `json:"thread"`
	}
	_ = json.NewDecoder(createRes.Body).Decode(&created)
	_ = createRes.Body.Close()
	if createRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /threads status=%d, want 200", createRes.StatusCode)
	}
	if created.Thread.Agent != AgentAgy || created.Thread.Model != "gemini-4-neon-high" || created.Thread.Effort != EffortHigh {
		t.Fatalf("created thread did not inherit persisted defaults: agent=%q model=%q effort=%q",
			created.Thread.Agent, created.Thread.Model, created.Thread.Effort)
	}

	// 6. POST /threads with a different explicit agent does not inherit agy's model.
	otherRes := doJSONRequest(t, http.MethodPost, ts2.URL+"/api/v1/machines/"+local+"/threads", map[string]any{
		"agent": "claude",
		"title": "Explicit claude",
	})
	var other struct {
		Thread ThreadDetail `json:"thread"`
	}
	_ = json.NewDecoder(otherRes.Body).Decode(&other)
	_ = otherRes.Body.Close()
	if otherRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /threads explicit claude status=%d, want 200", otherRes.StatusCode)
	}
	if other.Thread.Agent != AgentClaude || other.Thread.Model == "gemini-4-neon-high" {
		t.Fatalf("explicit claude thread inherited wrong model: agent=%q model=%q", other.Thread.Agent, other.Thread.Model)
	}

	// 7. Clearing default_effort with empty string persists the cleared state.
	clearRes := doJSONRequest(t, http.MethodPatch, ts2.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"default_agent":  "pi",
		"default_model":  "openai/gpt-5",
		"default_effort": "",
	})
	var cleared MachinePreferences
	_ = json.NewDecoder(clearRes.Body).Decode(&cleared)
	_ = clearRes.Body.Close()
	if clearRes.StatusCode != http.StatusOK || cleared.DefaultAgent != AgentPi || cleared.DefaultModel != "openai/gpt-5" || cleared.DefaultEffort != EffortNone {
		t.Fatalf("failed to clear default_effort: status=%d prefs=%+v", clearRes.StatusCode, cleared)
	}
}

func TestPerAgentDefaultModelsSurviveSwitchAndIgnoreStaleCatalogEntries(t *testing.T) {
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	attDir := t.TempDir()
	prefsPath := filepath.Join(t.TempDir(), "workspace-prefs.json")

	srv := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		AttachmentDir: attDir,
		PrefsPath:     prefsPath,
		Demo:          true,
	})
	defer srv.Close()

	// Seed a live non-degraded catalog for Claude and Agy.
	srv.models.mu.Lock()
	srv.models.cached = []AgentOption{
		{
			Kind:         AgentClaude,
			Label:        "Claude Code",
			Installed:    true,
			DefaultModel: "claude-opus-5-6",
			Models: []AgentModelOption{
				{ID: "claude-opus-5-6", Label: "Opus 5.6", Section: "main", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortMax}},
				{ID: "claude-fable-5-2", Label: "Fable 5.2", Section: "main", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortMax}},
			},
		},
		{
			Kind:         AgentAgy,
			Label:        "Antigravity",
			Installed:    true,
			DefaultModel: "gemini-4-neon-high",
			Models: []AgentModelOption{
				{ID: "gemini-4-neon-high", Label: "Gemini Neon (High)", Section: "main", EffortLevels: []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}},
			},
		},
	}
	srv.models.hasCached = true
	srv.models.cachedAt = srv.models.nowFn()
	srv.models.cachedTTL = srv.models.cacheTTL
	srv.models.claudeFingerprint = claudeCatalogFingerprint(homeDir)
	srv.models.configFingerprint = srv.models.computeConfigFingerprint()
	srv.models.mu.Unlock()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// 1. User chooses claude-fable-5-2 (high) on Claude, then switches active
	//    composer to agy/gemini-4-neon-high. Both per-agent defaults must persist.
	r1 := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"default_agent":  "claude",
		"default_model":  "claude-fable-5-2",
		"default_effort": "high",
	})
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("PATCH claude status=%d", r1.StatusCode)
	}

	r2 := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"default_agent":  "agy",
		"default_model":  "gemini-4-neon-high",
		"default_effort": "high",
	})
	var prefs MachinePreferences
	_ = json.NewDecoder(r2.Body).Decode(&prefs)
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("PATCH agy status=%d", r2.StatusCode)
	}
	if prefs.AgentDefaults[AgentClaude].Model != "claude-fable-5-2" || prefs.AgentDefaults[AgentClaude].Effort != EffortHigh {
		t.Fatalf("switching to agy clobbered claude agent_defaults: %+v", prefs.AgentDefaults)
	}
	if prefs.AgentDefaults[AgentAgy].Model != "gemini-4-neon-high" {
		t.Fatalf("missing agy agent_defaults: %+v", prefs.AgentDefaults)
	}

	// 2. Creating an explicit claude thread while default_agent=agy uses saved claude-fable-5-2.
	cRes := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", map[string]any{
		"agent": "claude",
		"title": "Claude with per-agent pref",
	})
	var cBody struct {
		Thread ThreadDetail `json:"thread"`
	}
	_ = json.NewDecoder(cRes.Body).Decode(&cBody)
	_ = cRes.Body.Close()
	if cRes.StatusCode != http.StatusOK || cBody.Thread.Model != "claude-fable-5-2" || cBody.Thread.Effort != EffortHigh {
		t.Fatalf("expected claude-fable-5-2/high from per-agent default, got status=%d thread=%+v", cRes.StatusCode, cBody.Thread)
	}

	// 3. Stale preference (removed model) is ignored in favor of live catalog default.
	r3 := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"agent_defaults": map[string]any{
			"claude": map[string]any{"model": "claude-opus-4-1-retired", "effort": "high"},
		},
	})
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusOK {
		t.Fatalf("PATCH stale claude agent_defaults status=%d", r3.StatusCode)
	}
	cRes2 := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", map[string]any{
		"agent": "claude",
		"title": "Claude after model retired",
	})
	var cBody2 struct {
		Thread ThreadDetail `json:"thread"`
	}
	_ = json.NewDecoder(cRes2.Body).Decode(&cBody2)
	_ = cRes2.Body.Close()
	if cRes2.StatusCode != http.StatusOK || cBody2.Thread.Model != "claude-opus-5-6" {
		t.Fatalf("expected retired pref ignored -> claude-opus-5-6, got status=%d model=%q", cRes2.StatusCode, cBody2.Thread.Model)
	}

	// 4. Invalid agent_defaults key/model/effort are rejected with 400.
	for _, body := range []map[string]any{
		{"agent_defaults": map[string]any{"bogus": map[string]any{"model": "x"}}},
		{"agent_defaults": map[string]any{"claude": map[string]any{"model": "--bad"}}},
		{"agent_defaults": map[string]any{"claude": map[string]any{"model": "claude-opus-5-6", "effort": "turbo"}}},
	} {
		bad := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", body)
		_ = bad.Body.Close()
		if bad.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for %v, got %d", body, bad.StatusCode)
		}
	}
}
