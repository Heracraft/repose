package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestTriggerHeadlessGate: the fake answers a trigger's headless setting
// and its base gate as the real api does (I-1941), so the dashboard's
// tests see the same refusals.
func TestTriggerHeadlessGate(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	f.SetDefaultGuestRuntime("erofs") // agy ships only on the Ubuntu base
	p := mkProject(t, f, tok, "hl", "")
	path := "/v1/projects/" + p.ID + "/triggers"
	headless := func(r resp) bool {
		t.Helper()
		var tr FakeTrigger
		if err := json.Unmarshal(r.body, &tr); err != nil {
			t.Fatalf("%s: %v", r.body, err)
		}
		return tr.Headless
	}

	r := call(t, f, "POST", path, tok, map[string]any{"name": "sweep", "kind": "schedule", "spec": "daily 03:00"})
	want(t, r, http.StatusCreated)
	if headless(r) {
		t.Fatal("a trigger without headless is headless")
	}
	// No min base: refused; off is never refused.
	wantErr(t, call(t, f, "POST", path, tok, map[string]any{"name": "sweep", "headless": true}), http.StatusConflict, "conflict")
	want(t, call(t, f, "POST", path, tok, map[string]any{"name": "sweep", "headless": false}), http.StatusOK)

	f.SetHeadlessMinBase(baseVersion)
	r = call(t, f, "POST", path, tok, map[string]any{"name": "sweep", "headless": true})
	want(t, r, http.StatusOK)
	if !headless(r) {
		t.Fatal("headless on a base that carries it was not stored")
	}
	// agy has no one-shot form.
	wantErr(t, call(t, f, "POST", path, tok, map[string]any{"name": "sweep", "agent": "agy"}), http.StatusBadRequest, "invalid")

	// Modern base with omitted headless defaults to headless=true (I-2771),
	// except agy which defaults to interactive (false).
	r = call(t, f, "POST", path, tok, map[string]any{"name": "bg-default", "kind": "schedule", "spec": "daily 04:00"})
	want(t, r, http.StatusCreated)
	if !headless(r) {
		t.Fatal("modern base new trigger should default to headless=true")
	}
	r = call(t, f, "POST", path, tok, map[string]any{"name": "agy-default", "kind": "schedule", "spec": "daily 05:00", "agent": "agy"})
	want(t, r, http.StatusCreated)
	if headless(r) {
		t.Fatal("agy trigger with omitted headless should default to interactive (false)")
	}
}
