//go:build darwin

package voice

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestVoiceLiveMacM4 exercises the full pinned Hex sidecar lifecycle on a real
// Apple Silicon Mac when REPOSE_VOICE_LIVE_ZIP points to hex-3.9.1-macos-arm64.zip:
// opt-in default -> pinned download + SHA-256 -> atomic extract -> hex service
// --embedded spawn + API v2 health check -> Metal model prepare -> real spoken
// WAV transcription -> memory_short eviction -> Warm respawn -> disable cleanup.
func TestVoiceLiveMacM4(t *testing.T) {
	zipPath := os.Getenv("REPOSE_VOICE_LIVE_ZIP")
	if zipPath == "" {
		t.Skip("set REPOSE_VOICE_LIVE_ZIP=/path/to/hex-3.9.1-macos-arm64.zip to run live Apple Silicon test")
	}
	if _, err := os.Stat(zipPath); err != nil {
		t.Fatalf("missing zip %s: %v", zipPath, err)
	}

	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, zipPath)
	}))
	defer dlSrv.Close()

	workDir := t.TempDir()
	aiff := filepath.Join(workDir, "prompt.aiff")
	wavPath := filepath.Join(workDir, "prompt.wav")
	if out, err := exec.Command("say", "-o", aiff, "Check voice dictation on the Apple M4 Mac mini across cloud and x86 machines.").CombinedOutput(); err != nil {
		t.Fatalf("say failed: %v: %s", err, out)
	}
	if out, err := exec.Command("afconvert", "-f", "WAVE", "-d", "LEI16@16000", "-c", "1", aiff, wavPath).CombinedOutput(); err != nil {
		t.Fatalf("afconvert failed: %v: %s", err, out)
	}
	wavBytes, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var memShort atomic.Bool
	voiceDir := filepath.Join(workDir, "voice")
	mgr := NewManager(Config{
		Dir:         voiceDir,
		HexURL:      dlSrv.URL + "/hex-3.9.1-macos-arm64.zip",
		HexSHA256:   DefaultHexDarwinArm64SHA256,
		IdleTimeout: 30 * time.Second,
		MemoryShort: func() bool { return memShort.Load() },
		Log:         slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})),
	})
	defer mgr.Close()

	if st, _, _, ready := mgr.Status(); st != StateOff || ready {
		t.Fatalf("initial status = (%q, %v), want (off, false)", st, ready)
	}

	t0 := time.Now()
	if err := mgr.SetChoice(ctx, ChoiceOn); err != nil {
		t.Fatalf("SetChoice(on): %v", err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	var st string
	var ready bool
	for time.Now().Before(deadline) {
		st, _, _, ready = mgr.Status()
		if st == StateOn && ready {
			break
		}
		if st == StateError || st == StateNoRoom {
			t.Fatalf("install failed with state=%s", st)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if st != StateOn || !ready {
		t.Fatalf("install timed out: state=%s ready=%v", st, ready)
	}
	t.Logf("installed+prepared on Apple Silicon Metal in %dms", time.Since(t0).Milliseconds())

	res1, err := mgr.Transcribe(ctx, wavBytes, "", "")
	if err != nil {
		t.Fatalf("Transcribe #1: %v", err)
	}
	t.Logf("transcribe #1: inference_ms=%d duration_ms=%d transcript=%q", res1.InferenceMS, res1.DurationMS, res1.Transcript)
	if res1.Transcript == "" {
		t.Fatal("empty transcript")
	}

	// Simulate memory_short -> must evict Hex and refuse cleanly.
	memShort.Store(true)
	_, err = mgr.Transcribe(ctx, wavBytes, "", "")
	var ce *CodedError
	if !errors.As(err, &ce) || ce.Code != CodeMemoryShort {
		t.Fatalf("expected memory_short refusal, got %v", err)
	}

	// Clear memory_short -> Warm respawns Hex cleanly from disk and transcribes again.
	memShort.Store(false)
	tWake := time.Now()
	wRes, err := mgr.Warm(ctx, "", "")
	if err != nil || !wRes.Ready {
		t.Fatalf("Warm after eviction: %+v %v", wRes, err)
	}
	res2, err := mgr.Transcribe(ctx, wavBytes, "", "")
	if err != nil || res2.Transcript == "" {
		t.Fatalf("Transcribe #2: %+v %v", res2, err)
	}
	t.Logf("respawn+transcribe after eviction: warm_ms=%d inference_ms=%d transcript=%q", time.Since(tWake).Milliseconds(), res2.InferenceMS, res2.Transcript)

	// Disable -> must stop Hex and remove all downloaded files.
	if err := mgr.SetChoice(ctx, ChoiceOff); err != nil {
		t.Fatalf("SetChoice(off): %v", err)
	}
	for _, gone := range []string{"versions", "current", "data", "home"} {
		if _, err := os.Stat(filepath.Join(voiceDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted after disable", gone)
		}
	}
}
