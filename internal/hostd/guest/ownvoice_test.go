package guest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/voice"
)

type fakeVoiceProc struct {
	url  string
	done chan struct{}
}

func (p *fakeVoiceProc) Endpoint() (string, string, int) { return p.url, "tok", 2 }
func (p *fakeVoiceProc) Wait() error                     { <-p.done; return nil }
func (p *fakeVoiceProc) Stop() error {
	select {
	case <-p.done:
	default:
		close(p.done)
	}
	return nil
}

// TestVoiceTranscribeNeverPersistsTranscriptInBbolt verifies that hostd's 7-day
// bbolt command result cache strips VoiceTranscribeResult payloads so spoken
// tenant words never land on disk (DECISIONS I-2819, I-2822).
func TestVoiceTranscribeNeverPersistsTranscriptInBbolt(t *testing.T) {
	const secretPhrase = "canary-purple-giraffe-spoken-phrase-9876"

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("Hex.app/Contents/MacOS/hex")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("#!/bin/sh\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())

	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(buf.Bytes())
	}))
	defer dlSrv.Close()

	hexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "apiVersion": "2"})
		case strings.HasPrefix(r.URL.Path, "/models/") && strings.HasSuffix(r.URL.Path, "/prepare"):
			_, _ = w.Write([]byte("data: {\"type\":\"ready\"}\n\n"))
		case r.URL.Path == "/transcriptions":
			_ = json.NewEncoder(w).Encode(map[string]any{"transcript": secretPhrase, "durationMs": 420})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hexSrv.Close()

	vm := voice.NewManager(voice.Config{
		Dir:            filepath.Join(t.TempDir(), "voice"),
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      hex.EncodeToString(sum[:]),
		DownloadClient: dlSrv.Client(),
		HTTPClient:     hexSrv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		StartProcess: func(context.Context, string, []string, int, int) (voice.Process, error) {
			return &fakeVoiceProc{url: hexSrv.URL, done: make(chan struct{})}, nil
		},
	})
	defer vm.Close()

	dbPath := filepath.Join(t.TempDir(), "voice-state.db")
	st, err := state.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	h := newHarnessWith(t, nil, func(d *Deps) {
		d.Voice = vm
		d.State = st
	})

	// Turn voice on and wait until ready.
	h.mustOK(&hostdv1.Command{
		CommandId: "voice-set-on",
		Cmd:       &hostdv1.Command_SetHostVoice{SetHostVoice: &hostdv1.SetHostVoice{Voice: "on"}},
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, _, _, ready := vm.Status(); st == voice.StateOn && ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	wav := make([]byte, 44+320)
	copy(wav[0:4], "RIFF")
	copy(wav[8:12], "WAVE")
	res := h.mustOK(&hostdv1.Command{
		CommandId: "voice-transcribe-privacy-1",
		Cmd:       &hostdv1.Command_VoiceTranscribe{VoiceTranscribe: &hostdv1.VoiceTranscribe{AudioWav: wav}},
	})
	if got := res.GetVoiceTranscribe().GetTranscript(); got != secretPhrase {
		t.Fatalf("transcript = %q, want %q", got, secretPhrase)
	}

	// Close manager & DB and scan the entire raw bbolt file for the spoken phrase.
	h.m.Close()
	_ = st.Close()
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawDB, []byte(secretPhrase)) {
		t.Fatalf("PRIVACY VIOLATION: spoken transcript %q found in hostd bbolt state file", secretPhrase)
	}
}
