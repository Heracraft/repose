package api

import "testing"

// TestFakeStartsAgentsAsTheApi: POST /projects/{id}/agents and a create
// with start_agent, with the api's answers and refusals (I-1702).
func TestFakeStartsAgentsAsTheApi(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	var p Project
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "dash", "class": "small", "agent_default": "codex", "start_agent": true})
	want(t, r, 201)
	r.json(t, &p)
	if p.OpID == "" || p.Signals == nil || len(p.Signals.Agents) != 1 || p.Signals.Agents[0].Agent != "codex" {
		t.Fatalf("create with start_agent: %s", r.body)
	}
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/agents", tok, nil)
	want(t, r, 202)
	var op struct {
		OpID  string `json:"op_id"`
		Agent string `json:"agent"`
	}
	r.json(t, &op)
	var o Op
	call(t, f, "GET", "/v1/projects/"+p.ID+"/ops/"+op.OpID, tok, nil).json(t, &o)
	if op.Agent != "codex" || o.Result["existed"] != true {
		t.Fatalf("the default agent again: %+v %+v", op, o)
	}
	// remote_control is read and dropped, as the api does for one release
	// (I-2614): with any agent, with start_agent or without it.
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/agents", tok, map[string]any{"agent": "codex", "remote_control": true}), 202)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/agents", tok, map[string]any{"agent": "claude", "remote_control": true}), 202)
	want(t, call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "dash-rc", "class": "small", "start_agent": true, "remote_control": true}), 201)
	var plain Project
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "dash-rc-alone", "class": "small", "remote_control": true})
	want(t, r, 201)
	r.json(t, &plain)
	if plain.Signals != nil && len(plain.Signals.Agents) != 0 {
		t.Fatalf("remote_control alone started an agent: %s", r.body)
	}
	// A field the api never had is still refused: the decoder is strict.
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/agents", tok, map[string]any{"agent": "codex", "remote_controls": true}), 400, "invalid")
	// agy as a NixOS machine's default, at create and PATCH (review pass 1).
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "dash-agy", "class": "small", "agent_default": "agy"})
	wantErr(t, r, 400, "invalid")
	r = call(t, f, "PATCH", "/v1/projects/"+p.ID, tok, map[string]any{"agent_default": "agy"})
	wantErr(t, r, 400, "invalid")
	// agy is on the Ubuntu base only, as the api refuses it (I-1762).
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/agents", tok, map[string]any{"agent": "agy"})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "agent_not_on_base" {
		t.Fatalf("agy on NixOS: %v", detailOf(t, r))
	}
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/triggers", tok, map[string]any{"name": "nightly", "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md", "agent": "agy"})
	wantErr(t, r, 400, "invalid")
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, nil), 202)
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/agents", tok, nil)
	wantErr(t, r, 409, "conflict")
	if detailOf(t, r)["reason"] != "not_running" {
		t.Fatalf("detail %v", detailOf(t, r))
	}
}
