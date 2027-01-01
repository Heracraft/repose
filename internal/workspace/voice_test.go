package workspace

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func makeTestWav(samples int) []byte {
	dataSize := samples * 2 // 16-bit mono
	buf := bytes.NewBuffer(make([]byte, 0, 44+dataSize))
	buf.WriteString("RIFF")
	_ = binary.Write(buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(buf, binary.LittleEndian, uint32(16))    // PCM chunk size
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))     // PCM
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))     // mono
	_ = binary.Write(buf, binary.LittleEndian, uint32(16000)) // 16 kHz
	_ = binary.Write(buf, binary.LittleEndian, uint32(32000)) // byte rate
	_ = binary.Write(buf, binary.LittleEndian, uint16(2))     // block align
	_ = binary.Write(buf, binary.LittleEndian, uint16(16))    // bits per sample
	buf.WriteString("data")
	_ = binary.Write(buf, binary.LittleEndian, uint32(dataSize))
	buf.Write(make([]byte, dataSize))
	return buf.Bytes()
}

func TestVoiceStatusUnconfigured(t *testing.T) {
	s := NewServer(Config{HomeDir: t.TempDir(), RepoRoot: t.TempDir(), Mode: "local", NoGuestdRelay: true})
	defer s.Close()

	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/voice/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var st VoiceStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Available {
		t.Fatalf("expected available=false when unconfigured")
	}
}

func TestVoiceTranscribeEndToEndAndAutoPrepare(t *testing.T) {
	const wantToken = "hex_test_secret_token"
	var prepared atomic.Bool
	var gotHost string
	var gotContentLength int64

	fakeHex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotHost = r.Host
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"2"}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/models/") && strings.HasSuffix(r.URL.Path, "/prepare"):
			prepared.Store(true)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"loading\"}\n\ndata: {\"type\":\"ready\"}\n\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/transcriptions":
			if r.Header.Get("Content-Type") != "audio/wav" {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			gotContentLength = r.ContentLength
			if gotContentLength <= 0 {
				w.WriteHeader(http.StatusLengthRequired)
				return
			}
			if !prepared.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"model-not-ready"}`))
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"transcript":"fix ComposerBar dictation on mobile","durationMs":2400}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeHex.Close()

	s := NewServer(Config{
		HomeDir:       t.TempDir(),
		RepoRoot:      t.TempDir(),
		Mode:          "local",
		NoGuestdRelay: true,
		Voice: VoiceConfig{
			HexURL:    fakeHex.URL,
			HexToken:  wantToken,
			Model:     "parakeet_unified_en",
			Language:  "en",
			HostLabel: "Mac mini · M4 Metal",
		},
	})
	defer s.Close()

	// 1. Status reports available & ready.
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/voice/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var st VoiceStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Available || !st.Ready || st.HostLabel != "Mac mini · M4 Metal" {
		t.Fatalf("unexpected status: %+v", st)
	}

	// 2. Transcribe triggers auto-prepare on 409 model-not-ready and succeeds on retry.
	wav := makeTestWav(16000)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/voice/transcribe", bytes.NewReader(wav))
	req.Header.Set("Content-Type", "audio/wav")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("transcribe status = %d, body = %s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(gotHost, "127.0.0.1:") {
		t.Fatalf("expected loopback Host header for Hex DNS-rebinding check, got %q", gotHost)
	}
	if gotContentLength != int64(len(wav)) {
		t.Fatalf("content length = %d, want %d", gotContentLength, len(wav))
	}
	var tr VoiceTranscribeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Transcript != "fix ComposerBar dictation on mobile" || tr.DurationMS != 2400 {
		t.Fatalf("unexpected transcript response: %+v", tr)
	}

	// 3. Rejects invalid non-WAV audio cleanly.
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/voice/transcribe", strings.NewReader("not-a-wav"))
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, badReq)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid audio status = %d, want 400", w.Code)
	}
}

func TestVoiceDiscoveryFileReload(t *testing.T) {
	dir := t.TempDir()
	discPath := filepath.Join(dir, "local-api.json")
	if err := os.WriteFile(discPath, []byte(`{"port":54321,"token":"tok_abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := newVoiceService(VoiceConfig{HexDiscoveryFile: discPath})
	u, tok, err := svc.resolveEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	if u != "http://127.0.0.1:54321" || tok != "tok_abc" {
		t.Fatalf("got (%q, %q)", u, tok)
	}
}
