package guest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

type wsTestSigner struct {
	priv   *ecdsa.PrivateKey
	pubPEM string
}

func newWSTestSigner(t *testing.T) *wsTestSigner {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	return &wsTestSigner{priv: priv, pubPEM: pubPEM}
}

func (s *wsTestSigner) signedManifestJSON(t *testing.T, version, amdURL string, amdBin []byte, armURL string, armBin []byte) ([]byte, string, string) {
	t.Helper()
	amdSum := sha256.Sum256(amdBin)
	armSum := sha256.Sum256(armBin)
	amdHex := hex.EncodeToString(amdSum[:])
	armHex := hex.EncodeToString(armSum[:])
	var m workspaceupdate.Manifest
	m.Version = version
	m.Arches.AMD64 = workspaceupdate.Asset{URL: amdURL, SHA256: amdHex}
	m.Arches.ARM64 = workspaceupdate.Asset{URL: armURL, SHA256: armHex}
	signed, err := workspaceupdate.Sign(m, s.priv)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	return raw, amdHex, armHex
}

func wsCmd(raw []byte, security, allowDowngrade bool) *hostdv1.Command {
	cmdSeq++
	return &hostdv1.Command{
		CommandId: fmt.Sprintf("ws-cmd-%04d", cmdSeq),
		Cmd: &hostdv1.Command_SetWorkspaceBinary{
			SetWorkspaceBinary: &hostdv1.SetWorkspaceBinary{
				ManifestJson:   raw,
				Security:       security,
				AllowDowngrade: allowDowngrade,
			},
		},
	}
}

func waitCond(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestWorkspaceSwapChunkedAndDowngradeProtection(t *testing.T) {
	signer := newWSTestSigner(t)
	// 600 KiB payload -> forces 3 chunks of <=256 KiB over vsock.
	amdBinV2 := bytes.Repeat([]byte("A2"), 300*1024)
	armBinV2 := bytes.Repeat([]byte("R2"), 300*1024)
	amdBinV1 := bytes.Repeat([]byte("A1"), 100*1024)
	armBinV1 := bytes.Repeat([]byte("R1"), 100*1024)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2-amd64":
			_, _ = w.Write(amdBinV2)
		case "/v2-arm64":
			_, _ = w.Write(armBinV2)
		case "/v1-amd64":
			_, _ = w.Write(amdBinV1)
		case "/v1-arm64":
			_, _ = w.Write(armBinV1)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.WorkspaceArch = "x86_64"
		c.WorkspaceDebounce = 20 * time.Millisecond
		c.WorkspaceRetryBase = 30 * time.Millisecond
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	if !slices.Contains(h.m.Hello().Features, workspaceupdate.FeatureWorkspaceSwap) {
		t.Fatalf("expected Hello.features to include %q, got %v", workspaceupdate.FeatureWorkspaceSwap, h.m.Hello().Features)
	}

	h.gopts.WorkspaceVersion = "2026.12.10.1"
	h.gopts.WorkspaceSHA256 = "0000000000000000000000000000000000000000000000000000000000000001"
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))

	// Invalid signature must be rejected.
	badManifest := []byte(`{"version":"2026.12.11.2","arches":{"amd64":{"url":"https://x/a","sha256":"` + hex.EncodeToString(make([]byte, 32)) + `"},"arm64":{"url":"https://x/b","sha256":"` + hex.EncodeToString(make([]byte, 32)) + `"}},"signature":"AAAA"}`)
	h.mustFail(wsCmd(badManifest, false, false), CodeInvalidArgument)

	// Valid v2 manifest swaps in 3 chunks.
	rawV2, amdHexV2, _ := signer.signedManifestJSON(t, "2026.12.11.2", srv.URL+"/v2-amd64", amdBinV2, srv.URL+"/v2-arm64", armBinV2)
	h.mustOK(wsCmd(rawV2, false, false))

	waitCond(t, 3*time.Second, "gid1 swapped to v2", func() bool {
		v, sha, stages, swaps := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.2" && sha == amdHexV2 && stages == 3 && swaps == 1
	})

	// Older v1 manifest WITHOUT allow_downgrade MUST NOT downgrade gid1.
	rawV1, amdHexV1, _ := signer.signedManifestJSON(t, "2026.12.11.1", srv.URL+"/v1-amd64", amdBinV1, srv.URL+"/v1-arm64", armBinV1)
	h.mustOK(wsCmd(rawV1, false, false))
	time.Sleep(150 * time.Millisecond)
	if v, _, _, swaps := h.guestd(gid1).WorkspaceState(); v != "2026.12.11.2" || swaps != 1 {
		t.Fatalf("unexpected downgrade without allow_downgrade: ver=%s swaps=%d", v, swaps)
	}

	// Older v1 manifest WITH allow_downgrade MUST downgrade gid1.
	h.mustOK(wsCmd(rawV1, false, true))
	waitCond(t, 3*time.Second, "gid1 rolled back to v1 with allow_downgrade", func() bool {
		v, sha, _, _ := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.1" && sha == amdHexV1
	})
}

func TestWorkspaceSwapDoesNotDowngradeNewerBaseWithBuildMetadata(t *testing.T) {
	signer := newWSTestSigner(t)
	bin := bytes.Repeat([]byte("O"), 16*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.WorkspaceArch = "x86_64"
		c.WorkspaceDebounce = 25 * time.Millisecond
		c.WorkspaceRetryBase = 30 * time.Millisecond
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	// Base images embed "+<git-sha>" in repose-workspace's version string.
	h.gopts.WorkspaceVersion = "2026.12.25.1+1152c15ccce1b3745fe520640058327336fcdb50"
	h.gopts.WorkspaceSHA256 = "0000000000000000000000000000000000000000000000000000000000000002"
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.25.1", nil)))

	rawOld, _, _ := signer.signedManifestJSON(t, "2026.12.23.1", srv.URL+"/old-amd64", bin, srv.URL+"/old-arm64", bin)
	h.mustOK(wsCmd(rawOld, false, false))
	time.Sleep(150 * time.Millisecond)

	if v, _, stages, swaps := h.guestd(gid1).WorkspaceState(); v != h.gopts.WorkspaceVersion || stages != 0 || swaps != 0 {
		t.Fatalf("unexpected downgrade of newer base with +sha metadata: ver=%s stages=%d swaps=%d", v, stages, swaps)
	}
}

func TestWorkspaceSwapDeferredBusyRetriesOnAgentCompletedWithoutReStaging(t *testing.T) {
	signer := newWSTestSigner(t)
	bin := bytes.Repeat([]byte("B"), 300*1024) // 2 chunks
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.WorkspaceArch = "x86_64"
		c.WorkspaceDebounce = 25 * time.Millisecond
		c.WorkspaceRetryBase = 10 * time.Second // long tick retry so AgentEvent must drive the retry
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	h.gopts.WorkspaceVersion = "2026.12.10.1"
	h.gopts.WorkspaceBusy = true
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))

	raw, amdHex, _ := signer.signedManifestJSON(t, "2026.12.11.2", srv.URL+"/amd64", bin, srv.URL+"/arm64", bin)
	h.mustOK(wsCmd(raw, false, false))

	// Wait until initial stage (2 chunks) + 1 swap attempt (deferred_busy) happened.
	waitCond(t, 3*time.Second, "initial deferred_busy", func() bool {
		v, _, stages, swaps := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.10.1" && stages == 2 && swaps == 1
	})

	// Turn finishes -> clear busy and emit AgentEvent{completed}.
	h.guestd(gid1).SetWorkspaceBusy(false)
	if err := h.guestd(gid1).Notify(&guestdv1.Notify{N: &guestdv1.Notify_AgentEvent{AgentEvent: &guestdv1.AgentEvent{
		Agent: "claude", TmuxWindow: "claude", Kind: "completed", Summary: "done",
	}}}); err != nil {
		t.Fatal(err)
	}

	// Retry MUST call SwapWorkspaceBinary directly with ZERO extra StageWorkspaceBinary calls!
	waitCond(t, 3*time.Second, "swapped after AgentEvent{completed} with 0 bytes re-sent", func() bool {
		v, sha, stages, swaps := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.2" && sha == amdHex && stages == 2 && swaps == 2
	})
}

func TestWorkspaceSwapHoldAndSecurityBypass(t *testing.T) {
	signer := newWSTestSigner(t)
	binV2 := []byte("workspace-v2-normal")
	binV3 := []byte("workspace-v3-security")
	var v2Fetches atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2":
			v2Fetches.Add(1)
			_, _ = w.Write(binV2)
		case "/v3":
			_, _ = w.Write(binV3)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	holdDir := t.TempDir()
	h := newHarnessWith(t, func(c *Config) {
		c.Owned = true
		c.UpdateStateDir = holdDir
		c.WorkspaceArch = "x86_64"
		c.WorkspaceRetryBase = 20 * time.Millisecond
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	h.gopts.WorkspaceVersion = "2026.12.10.1"
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))

	// Place a 24h update hold via SetUpdateHold.
	future := time.Now().Add(24 * time.Hour).Unix()
	h.mustOK(&hostdv1.Command{CommandId: "hold-on", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: future}}})

	// Normal update must be deferred and NOT downloaded or swapped.
	rawV2, hexV2, _ := signer.signedManifestJSON(t, "2026.12.11.2", srv.URL+"/v2", binV2, srv.URL+"/v2", binV2)
	h.mustOK(wsCmd(rawV2, false, false))
	time.Sleep(150 * time.Millisecond)
	if v2Fetches.Load() != 0 {
		t.Fatalf("held update fetched binary %d times, want 0", v2Fetches.Load())
	}
	if v, _, stages, swaps := h.guestd(gid1).WorkspaceState(); v != "2026.12.10.1" || stages != 0 || swaps != 0 {
		t.Fatalf("held update touched guest: ver=%s stages=%d swaps=%d", v, stages, swaps)
	}

	// Clearing hold (UntilUnix: 0) must immediately apply the deferred v2 update!
	h.mustOK(&hostdv1.Command{CommandId: "hold-off", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: 0}}})
	waitCond(t, 3*time.Second, "deferred v2 applied after hold cleared", func() bool {
		v, sha, _, _ := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.2" && sha == hexV2
	})

	// Re-apply hold and push a --security v3 update: MUST bypass hold!
	h.mustOK(&hostdv1.Command{CommandId: "hold-on-2", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: future}}})
	rawV3, hexV3, _ := signer.signedManifestJSON(t, "2026.12.11.3", srv.URL+"/v3", binV3, srv.URL+"/v3", binV3)
	h.mustOK(wsCmd(rawV3, true, false))
	waitCond(t, 3*time.Second, "security v3 bypassed hold", func() bool {
		v, sha, _, _ := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.3" && sha == hexV3
	})
}

func TestWorkspaceSwapCircuitBreakerAfterTwoRollbacks(t *testing.T) {
	signer := newWSTestSigner(t)
	bin := []byte("workspace-broken-v9")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.WorkspaceArch = "x86_64"
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	h.gopts.WorkspaceVersion = "2026.12.10.1"
	h.gopts.WorkspaceRollback = true
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))
	h.mustOK(cmd(h.erofsCreate(gid2, "2026.12.10.1", nil)))

	raw, _, _ := signer.signedManifestJSON(t, "2026.12.11.9", srv.URL+"/amd64", bin, srv.URL+"/arm64", bin)
	h.mustOK(wsCmd(raw, false, false))

	waitCond(t, 3*time.Second, "circuit breaker warning emitted", func() bool {
		return slices.Contains(h.rec.warnings(), "workspace_swap_circuit_open")
	})

	// Boot a 3rd healthy guest: circuit breaker MUST prevent pushing v9 to gid3!
	h.gopts.WorkspaceRollback = false
	h.mustOK(cmd(h.erofsCreate(gid3, "2026.12.10.1", nil)))
	time.Sleep(150 * time.Millisecond)
	if v, _, stages, swaps := h.guestd(gid3).WorkspaceState(); v != "2026.12.10.1" || stages != 0 || swaps != 0 {
		t.Fatalf("circuit breaker failed to protect gid3: ver=%s stages=%d swaps=%d", v, stages, swaps)
	}
}

func TestWorkspaceSwapOlderGuestdAndNixCleanlySkipped(t *testing.T) {
	signer := newWSTestSigner(t)
	bin := []byte("workspace-v2")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.WorkspaceArch = "x86_64"
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	// gid1: erofs guest with older guestd (no "workspace_swap" feature).
	h.gopts.NoWorkspaceSwap = true
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))
	// gid2: legacy Nix guest.
	h.gopts.NoWorkspaceSwap = false
	h.create(gid2)

	raw, _, _ := signer.signedManifestJSON(t, "2026.12.11.2", srv.URL+"/amd64", bin, srv.URL+"/arm64", bin)
	h.mustOK(wsCmd(raw, false, false))
	time.Sleep(150 * time.Millisecond)

	if _, _, stages, swaps := h.guestd(gid1).WorkspaceState(); stages != 0 || swaps != 0 {
		t.Fatalf("older guestd should be skipped, got stages=%d swaps=%d", stages, swaps)
	}
	if _, _, stages, swaps := h.guestd(gid2).WorkspaceState(); stages != 0 || swaps != 0 {
		t.Fatalf("nix guest should be skipped, got stages=%d swaps=%d", stages, swaps)
	}
	if len(h.rec.warnings()) > 0 {
		t.Fatalf("unexpected warnings for unsupported guests: %v", h.rec.warnings())
	}
}

func TestWorkspaceSwapRestingPausedGuestNotWokenUntilWake(t *testing.T) {
	signer := newWSTestSigner(t)
	bin := []byte("workspace-v2-paused")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.PauseIdle = true
		c.WorkspaceArch = "x86_64"
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	h.gopts.WorkspaceVersion = "2026.12.10.1"
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))
	h.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1, Reason: "idle"}))

	raw, amdHex, _ := signer.signedManifestJSON(t, "2026.12.11.2", srv.URL+"/amd64", bin, srv.URL+"/arm64", bin)
	h.mustOK(wsCmd(raw, false, false))
	time.Sleep(150 * time.Millisecond)

	// Guest MUST still be resting and untouched.
	if h.m.restingMark(gid1) == nil {
		t.Fatal("resting guest was woken by workspace rollout!")
	}
	if _, _, stages, swaps := h.guestd(gid1).WorkspaceState(); stages != 0 || swaps != 0 {
		t.Fatalf("resting guest was dialed: stages=%d swaps=%d", stages, swaps)
	}

	// Now wake guest -> must automatically reconcile!
	h.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	waitCond(t, 3*time.Second, "paused guest swapped after wake", func() bool {
		v, sha, _, _ := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.2" && sha == amdHex
	})
}

func TestWorkspaceSwapPersistsAcrossHostdRestart(t *testing.T) {
	signer := newWSTestSigner(t)
	bin := []byte("workspace-v2-restart")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	h := newHarnessWith(t, func(c *Config) {
		c.WorkspaceArch = "x86_64"
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
	})

	raw, amdHex, _ := signer.signedManifestJSON(t, "2026.12.11.2", srv.URL+"/amd64", bin, srv.URL+"/arm64", bin)
	h.mustOK(wsCmd(raw, false, false))

	// Simulate hostd restart before any guest boots or api re-sends SetWorkspaceBinary.
	h.restart()

	h.gopts.WorkspaceVersion = "2026.12.10.1"
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.10.1", nil)))

	waitCond(t, 3*time.Second, "newly booted guest reconciled from persisted bbolt target", func() bool {
		v, sha, _, _ := h.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.2" && sha == amdHex
	})
}

// Mac mini (vzfake) behavioral test:
// 1. Always resolves linux/arm64 when host arch is aarch64.
// 2. Awake VM swaps cleanly even when the Mac screen is locked!
// 3. restSaved VM is NEVER woken during rollout, and swaps after wake!
// 4. held (parked on locked Mac) VM is NEVER woken during rollout, and swaps after unlock + RestoreHeld!
func TestVZMacMiniWorkspaceSwapLockedRestSavedAndHeld(t *testing.T) {
	signer := newWSTestSigner(t)
	amdBin := []byte("linux-amd64-binary-should-not-be-used-on-mac")
	armBin := []byte("linux-arm64-binary-for-mac-mini-guest")
	var amdHits, armHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/amd64":
			amdHits.Add(1)
			_, _ = w.Write(amdBin)
		case "/arm64":
			armHits.Add(1)
			_, _ = w.Write(armBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	vh := newVZHarness(t)
	vh.cfg.PauseIdle = true
	vh.cfg.WorkspaceArch = "aarch64"
	vh.m.cfg.PauseIdle = true
	vh.m.cfg.WorkspaceArch = "aarch64"
	vh.m.d.WorkspacePubKeyPEM = signer.pubPEM
	// Enable Mac rest-by-save (immediate save on pause).
	vh.m.d.RestBySave = func(context.Context, string) bool { return vh.unlocked() }
	vh.m.d.RestSaveAfter = 0

	vh.gopts.WorkspaceVersion = "2026.12.10.1"
	// gid1: awake erofs guest (will stay awake while Mac locks).
	vh.mustOK(cmd(vh.erofsCreate(gid1, "2026.12.10.1", nil)))
	// gid2: erofs guest that rests as a Mac restSaved VM (no hypervisor running).
	vh.mustOK(cmd(vh.erofsCreate(gid2, "2026.12.10.1", nil)))
	vh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid2, Reason: "idle"}))
	if !vh.m.restSaved(vh.guest(gid2)) || vh.unitActive(gid2) {
		t.Fatalf("expected gid2 to be restSaved with no active hypervisor")
	}

	// Lock the Mac screen!
	vh.lock(true)

	// Push workspace rollout while Mac screen is LOCKED.
	raw, _, armHex := signer.signedManifestJSON(t, "2026.12.11.5", srv.URL+"/amd64", amdBin, srv.URL+"/arm64", armBin)
	vh.mustOK(wsCmd(raw, false, false))

	// Awake gid1 MUST hot-swap seamlessly while screen is locked, using linux/arm64!
	waitCond(t, 3*time.Second, "awake Mac VM swapped while screen locked", func() bool {
		v, sha, _, _ := vh.guestd(gid1).WorkspaceState()
		return v == "2026.12.11.5" && sha == armHex
	})
	if amdHits.Load() != 0 || armHits.Load() != 1 {
		t.Fatalf("Mac mini must fetch linux/arm64 only: amdHits=%d armHits=%d", amdHits.Load(), armHits.Load())
	}

	// restSaved gid2 MUST remain saved and untouched (no wake, no hypervisor started!).
	time.Sleep(150 * time.Millisecond)
	if !vh.m.restSaved(vh.guest(gid2)) || vh.unitActive(gid2) {
		t.Fatal("restSaved Mac VM was woken during workspace rollout!")
	}

	// Unlock Mac and wake gid2 -> must restore and auto-swap to v5!
	vh.lock(false)
	vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid2, Reason: "connect"}))
	waitCond(t, 3*time.Second, "restSaved Mac VM swapped after unlock+wake", func() bool {
		gd := vh.guestd(gid2)
		if gd == nil {
			return false
		}
		v, sha, _, _ := gd.WorkspaceState()
		return v == "2026.12.11.5" && sha == armHex
	})

	// Now test Mac held guest: park gid1 while unlocked, lock Mac, restart hostd -> gid1 is held!
	if r := vh.parkOne(gid1); !r.OK {
		t.Fatalf("park gid1: %+v", r)
	}
	vh.lock(true)
	stale := true
	vh.hostdSees = &stale
	vh.nextStart("boot-ws-held")
	// Preserve WorkspaceArch + WorkspacePubKeyPEM across nextStart's new Manager.
	vh.m.cfg.WorkspaceArch = "aarch64"
	vh.m.d.WorkspacePubKeyPEM = signer.pubPEM
	if vh.m.heldSince(gid1) == 0 {
		t.Fatal("expected gid1 to be held while Mac is locked")
	}

	// Push v6 while gid1 is held: MUST NOT wake or fail on held guest!
	armBinV6 := []byte("linux-arm64-binary-v6-for-held-test")
	srvV6 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(armBinV6)
	}))
	defer srvV6.Close()
	rawV6, _, armHexV6 := signer.signedManifestJSON(t, "2026.12.11.6", srvV6.URL+"/amd64", armBinV6, srvV6.URL+"/arm64", armBinV6)
	vh.mustOK(wsCmd(rawV6, false, false))
	time.Sleep(150 * time.Millisecond)
	if vh.m.heldSince(gid1) == 0 || vh.unitActive(gid1) {
		t.Fatal("held Mac VM was woken during workspace rollout!")
	}

	// Unlock Mac and call RestoreHeld -> gid1 restores and reconciles to v6!
	vh.lock(false)
	if ran, err := vh.m.RestoreHeld(context.Background()); !ran || err != nil {
		t.Fatalf("RestoreHeld: ran=%v err=%v", ran, err)
	}
	waitCond(t, 3*time.Second, "held Mac VM swapped after unlock+RestoreHeld", func() bool {
		gd := vh.guestd(gid1)
		if gd == nil {
			return false
		}
		v, sha, _, _ := gd.WorkspaceState()
		return v == "2026.12.11.6" && sha == armHexV6
	})
}
