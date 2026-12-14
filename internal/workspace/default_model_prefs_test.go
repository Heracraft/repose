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
