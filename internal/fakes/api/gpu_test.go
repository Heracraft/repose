package api

import "testing"

func TestFakeGPUGuardsAndToggle(t *testing.T) {
	f := New(Options{})
	defer f.Close()

	// No owned hosts: gpu: true is refused.
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{
		"name": "gpu-none", "class": "large", "gpu": true,
	})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "gpu_unsupported" {
		t.Fatalf("detail %v", detailOf(t, r))
	}

	// Add a ready Mac host with GPU and a ready Linux host without GPU.
	var macHost, linuxHost OwnedHost
	call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-m4", "provider": "mac"}).json(t, &macHost)
	call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "x86-box", "provider": "metal"}).json(t, &linuxHost)
	f.SetOwnedHostState("mac-m4", "ready")
	f.SetOwnedHostState("x86-box", "ready")
	f.SetHostGPU(macHost.ID, true)

	// Hosted placement + gpu: true is refused even when user owns a GPU Mac.
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{
		"name": "gpu-hosted", "class": "large", "placement": "hosted", "gpu": true,
	})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "gpu_unsupported" {
		t.Fatalf("detail %v", detailOf(t, r))
	}

	// Pinned non-GPU host + gpu: true is refused.
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{
		"name": "gpu-linux", "class": "large", "host": "x86-box", "gpu": true,
	})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "gpu_unsupported" {
		t.Fatalf("detail %v", detailOf(t, r))
	}

	// Unpinned gpu: true places on the GPU Mac host.
	var p Project
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{
		"name": "gpu-ok", "class": "large", "gpu": true,
	})
	want(t, r, 201)
	r.json(t, &p)
	if !p.GPU || p.HostID != macHost.ID {
		t.Fatalf("got gpu=%v host=%s, want true on %s", p.GPU, p.HostID, macHost.ID)
	}

	// Running project cannot toggle GPU.
	r = call(t, f, "PATCH", "/v1/projects/"+p.ID, tok, map[string]any{"gpu": false})
	wantErr(t, r, 409, "conflict")

	// Stop project, toggle GPU off and back on.
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, map[string]any{}), 202)
	var patched Project
	r = call(t, f, "PATCH", "/v1/projects/"+p.ID, tok, map[string]any{"gpu": false})
	want(t, r, 200)
	r.json(t, &patched)
	if patched.GPU {
		t.Fatalf("expected gpu=false after patch")
	}
	r = call(t, f, "PATCH", "/v1/projects/"+p.ID, tok, map[string]any{"gpu": true})
	want(t, r, 200)
	r.json(t, &patched)
	if !patched.GPU {
		t.Fatalf("expected gpu=true after patch")
	}

	// Non-GPU host project cannot turn GPU on when stopped.
	var lp Project
	call(t, f, "POST", "/v1/projects", tok, map[string]any{
		"name": "cpu-linux", "class": "large", "host": "x86-box",
	}).json(t, &lp)
	want(t, call(t, f, "POST", "/v1/projects/"+lp.ID+"/stop", tok, map[string]any{}), 202)
	r = call(t, f, "PATCH", "/v1/projects/"+lp.ID, tok, map[string]any{"gpu": true})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "gpu_unsupported" {
		t.Fatalf("detail %v", detailOf(t, r))
	}
}
