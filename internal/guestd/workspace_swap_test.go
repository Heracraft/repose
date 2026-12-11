package guestd

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"testing"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

func TestPingReportsWorkspaceSwapFeatureAndInfoOnErofsOnly(t *testing.T) {
	// Erofs guest: advertises workspace_swap + cached version/sha256.
	payload := []byte("#!/bin/sh\necho 'repose-workspace 2026.12.11.5'\n")
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	erofs := newHarness(t, erofsGuest, func(h *harness) {
		binPath := h.paths.WorkspaceBinary()
		if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binPath, payload, 0o755); err != nil {
			t.Fatal(err)
		}
		h.runner.Match["--version"] = sysdep.RunResult{
			ExitCode: 0,
			Stdout:   []byte("repose-workspace 2026.12.11.5\n"),
		}
	})

	resp := erofs.do(t, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{}}})
	if !resp.GetOk() {
		t.Fatalf("erofs Ping failed: %+v", resp.GetError())
	}
	p := resp.GetPing()
	if !slices.Contains(p.GetFeatures(), workspaceupdate.FeatureWorkspaceSwap) {
		t.Fatalf("erofs Ping features = %v, want %q", p.GetFeatures(), workspaceupdate.FeatureWorkspaceSwap)
	}
	if p.GetWorkspaceVersion() != "2026.12.11.5" || p.GetWorkspaceSha256() != wantSHA {
		t.Fatalf("erofs Ping workspace = (%q, %q), want (2026.12.11.5, %s)",
			p.GetWorkspaceVersion(), p.GetWorkspaceSha256(), wantSHA)
	}

	// Second Ping must hit cache and not invoke --version again.
	erofs.runner.Reset()
	resp2 := erofs.do(t, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{}}})
	if !resp2.GetOk() || resp2.GetPing().GetWorkspaceSha256() != wantSHA {
		t.Fatalf("second Ping = %+v", resp2)
	}
	if _, ran := erofs.runner.Ran("--version"); ran {
		t.Fatal("second Ping re-ran --version instead of hitting stat cache")
	}

	// Nix guest: omits workspace_swap feature and answers unimplemented to Stage/Swap.
	nix := newHarness(t, nixGuest)
	nResp := nix.do(t, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{}}})
	if !nResp.GetOk() {
		t.Fatalf("nix Ping failed: %+v", nResp.GetError())
	}
	if slices.Contains(nResp.GetPing().GetFeatures(), workspaceupdate.FeatureWorkspaceSwap) {
		t.Fatalf("nix Ping unexpectedly advertised %q: %v", workspaceupdate.FeatureWorkspaceSwap, nResp.GetPing().GetFeatures())
	}
	stResp := nix.do(t, &guestdv1.Request{Req: &guestdv1.Request_StageWorkspaceBinary{
		StageWorkspaceBinary: &guestdv1.StageWorkspaceBinary{},
	}})
	if stResp.GetOk() || stResp.GetError().GetCode() != sysdep.CodeUnimplemented {
		t.Fatalf("nix StageWorkspaceBinary = %+v, want unimplemented", stResp)
	}
	swResp := nix.do(t, &guestdv1.Request{Req: &guestdv1.Request_SwapWorkspaceBinary{
		SwapWorkspaceBinary: &guestdv1.SwapWorkspaceBinary{},
	}})
	if swResp.GetOk() || swResp.GetError().GetCode() != sysdep.CodeUnimplemented {
		t.Fatalf("nix SwapWorkspaceBinary = %+v, want unimplemented", swResp)
	}
}
