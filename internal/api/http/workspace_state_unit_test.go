package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceStateGoalUINormalization(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

	// 1. Nil GoalUI remains nil and is omitted from JSON.
	normNil, err := normalizeWorkspaceState(&workspaceSyncedState{Version: 1}, now)
	if err != nil {
		t.Fatalf("normalize nil GoalUI: %v", err)
	}
	if normNil.GoalUI != nil {
		t.Fatalf("expected nil GoalUI, got %+v", normNil.GoalUI)
	}
	rawNil, err := json.Marshal(normNil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawNil), "goal_ui") {
		t.Fatalf("expected goal_ui omitted from JSON, got %s", rawNil)
	}

	// 2. Round-trip, validation, normalization, and JSON equality.
	tooLongKey := "m1:" + strings.Repeat("a", workspaceStateMaxGoalKeyChars)
	in := &workspaceSyncedState{
		Version: 1,
		GoalUI: &workspaceGoalUIState{
			BesideCollapsed: true,
			ByGoal: map[string]workspaceGoalUIPrefs{
				"m1:thr-log": {
					View:           "log",
					WordsOpen:      true,
					DoneFoldOpen:   true,
					DecisionFilter: "you",
					FoldOpen:       true,
					UpdatedAt:      1735000000123,
				},
				"m1:thr-norm": {
					View:           "bogus",
					DecisionFilter: "all",
					UpdatedAt:      -42,
				},
				"m2:thr-agent": {
					View:           "page",
					DecisionFilter: "agent",
					UpdatedAt:      500,
				},
				"no-colon": {
					View:      "log",
					UpdatedAt: 999,
				},
				"   ": {
					View:      "log",
					UpdatedAt: 999,
				},
				tooLongKey: {
					View:      "log",
					UpdatedAt: 999,
				},
			},
		},
	}
	got, err := normalizeWorkspaceState(in, now)
	if err != nil {
		t.Fatalf("normalize valid GoalUI: %v", err)
	}
	if got.GoalUI == nil || !got.GoalUI.BesideCollapsed {
		t.Fatalf("expected beside_collapsed=true, got %+v", got.GoalUI)
	}
	if len(got.GoalUI.ByGoal) != 3 {
		t.Fatalf("expected 3 valid goal_ui entries, got %d: %+v", len(got.GoalUI.ByGoal), got.GoalUI.ByGoal)
	}
	if p := got.GoalUI.ByGoal["m1:thr-log"]; p.View != "log" || !p.WordsOpen || !p.DoneFoldOpen || p.DecisionFilter != "you" || !p.FoldOpen || p.UpdatedAt != 1735000000123 {
		t.Fatalf("unexpected m1:thr-log: %+v", p)
	}
	if p := got.GoalUI.ByGoal["m1:thr-norm"]; p.View != "page" || p.DecisionFilter != "" || p.UpdatedAt != 0 {
		t.Fatalf("unexpected normalized m1:thr-norm: %+v", p)
	}
	if p := got.GoalUI.ByGoal["m2:thr-agent"]; p.View != "page" || p.DecisionFilter != "agent" || p.UpdatedAt != 500 {
		t.Fatalf("unexpected m2:thr-agent: %+v", p)
	}

	b1, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip workspaceSyncedState
	if err := json.Unmarshal(b1, &roundTrip); err != nil {
		t.Fatal(err)
	}
	got2, err := normalizeWorkspaceState(&roundTrip, now)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(got2)
	if err != nil {
		t.Fatal(err)
	}
	if !workspaceStateJSONEqual(b1, b2) {
		t.Fatalf("round-trip JSON mismatch:\n%s\nvs\n%s", b1, b2)
	}

	// 3. Capping at 200 entries keeps highest updated_at with key ascending tie-break.
	many := make(map[string]workspaceGoalUIPrefs, 230)
	for i := 1; i <= 25; i++ {
		many[fmt.Sprintf("m1:old-%03d", i)] = workspaceGoalUIPrefs{View: "page", UpdatedAt: int64(i)}
	}
	for i := 1; i <= 195; i++ {
		many[fmt.Sprintf("m1:new-%03d", i)] = workspaceGoalUIPrefs{View: "log", UpdatedAt: int64(1000 + i)}
	}
	for i := 1; i <= 10; i++ {
		many[fmt.Sprintf("m1:tie-%02d", i)] = workspaceGoalUIPrefs{View: "page", UpdatedAt: 500}
	}
	capped, err := normalizeWorkspaceState(&workspaceSyncedState{
		Version: 1,
		GoalUI:  &workspaceGoalUIState{ByGoal: many},
	}, now)
	if err != nil {
		t.Fatalf("normalize capped GoalUI: %v", err)
	}
	if len(capped.GoalUI.ByGoal) != workspaceStateMaxGoalUIEntries {
		t.Fatalf("expected %d entries, got %d", workspaceStateMaxGoalUIEntries, len(capped.GoalUI.ByGoal))
	}
	if _, ok := capped.GoalUI.ByGoal["m1:old-025"]; ok {
		t.Fatalf("expected old entry m1:old-025 to be evicted")
	}
	if _, ok := capped.GoalUI.ByGoal["m1:new-001"]; !ok {
		t.Fatalf("expected newer entry m1:new-001 to be retained")
	}
	for i := 1; i <= 5; i++ {
		if _, ok := capped.GoalUI.ByGoal[fmt.Sprintf("m1:tie-%02d", i)]; !ok {
			t.Fatalf("expected tie-break winner m1:tie-%02d to be retained", i)
		}
	}
	for i := 6; i <= 10; i++ {
		if _, ok := capped.GoalUI.ByGoal[fmt.Sprintf("m1:tie-%02d", i)]; ok {
			t.Fatalf("expected tie-break loser m1:tie-%02d to be evicted", i)
		}
	}
}

func TestWorkspaceStateShortcutsNormalization(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	// 1. Default-only shortcuts normalize to nil and omit JSON key.
	normDef, err := normalizeWorkspaceState(&workspaceSyncedState{
		Version: 1,
		Shortcuts: &workspaceShortcutsPrefs{
			Preset:          "repose",
			DefaultFollowUp: "steer",
			SendKey:         "enter",
			Overrides:       map[string][]string{},
		},
	}, now)
	if err != nil {
		t.Fatalf("normalize default shortcuts: %v", err)
	}
	if normDef.Shortcuts != nil {
		t.Fatalf("expected default shortcuts normalized to nil, got %+v", normDef.Shortcuts)
	}
	rawDef, err := json.Marshal(normDef)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDef), "shortcuts") {
		t.Fatalf("expected shortcuts omitted from JSON, got %s", rawDef)
	}

	// 2. Custom preset, follow-up, send key, explicit unbind ([]), dedupe, cap, invalid key drop.
	in := &workspaceSyncedState{
		Version: 1,
		Shortcuts: &workspaceShortcutsPrefs{
			Preset:          "t3code",
			DefaultFollowUp: "queue",
			SendKey:         "mod-enter",
			UpdatedAt:       1735600000000,
			Overrides: map[string][]string{
				"send-alternate": {"⌘⌥↵", "⌘⌥↵", "", "⌘1", "⌘2", "⌘3", "⌘4"},
				"sidebar":        {},
				"INVALID KEY":    {"⌘B"},
				"too-long-combo": {strings.Repeat("x", 40)},
			},
		},
	}
	got, err := normalizeWorkspaceState(in, now)
	if err != nil {
		t.Fatalf("normalize custom shortcuts: %v", err)
	}
	if got.Shortcuts == nil {
		t.Fatal("expected non-nil shortcuts")
	}
	if got.Shortcuts.Preset != "t3code" || got.Shortcuts.DefaultFollowUp != "queue" || got.Shortcuts.SendKey != "mod-enter" {
		t.Fatalf("unexpected header: %+v", got.Shortcuts)
	}
	if _, ok := got.Shortcuts.Overrides["INVALID KEY"]; ok {
		t.Fatal("invalid action id should be dropped")
	}
	if got := got.Shortcuts.Overrides["send-alternate"]; len(got) != 4 || got[0] != "⌘⌥↵" {
		t.Fatalf("expected 4 deduped combos, got %+v", got)
	}
	if got, ok := got.Shortcuts.Overrides["sidebar"]; !ok || len(got) != 0 {
		t.Fatalf("expected explicit unbind [] preserved, ok=%v got=%+v", ok, got)
	}
	if got := got.Shortcuts.Overrides["too-long-combo"]; len(got) != 0 {
		t.Fatalf("expected overlong combo dropped, got %+v", got)
	}

	// 3. Round-trip equality.
	b1, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var rt workspaceSyncedState
	if err := json.Unmarshal(b1, &rt); err != nil {
		t.Fatal(err)
	}
	got2, err := normalizeWorkspaceState(&rt, now)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(got2)
	if err != nil {
		t.Fatal(err)
	}
	if !workspaceStateJSONEqual(b1, b2) {
		t.Fatalf("round-trip mismatch:\n%s\nvs\n%s", b1, b2)
	}

	// 4. Unknown preset falls back to claude; overrides capped at 128.
	many := make(map[string][]string, 150)
	for i := 0; i < 150; i++ {
		many[fmt.Sprintf("act-%03d", i)] = []string{"⌘K"}
	}
	capped, err := normalizeWorkspaceState(&workspaceSyncedState{
		Version: 1,
		Shortcuts: &workspaceShortcutsPrefs{
			Preset:    "unknown-preset",
			Overrides: many,
		},
	}, now)
	if err != nil {
		t.Fatalf("normalize capped: %v", err)
	}
	if capped.Shortcuts.Preset != "repose" {
		t.Fatalf("expected fallback preset repose, got %q", capped.Shortcuts.Preset)
	}
	if len(capped.Shortcuts.Overrides) != workspaceStateMaxShortcutOverrides {
		t.Fatalf("expected %d capped overrides, got %d", workspaceStateMaxShortcutOverrides, len(capped.Shortcuts.Overrides))
	}
}
