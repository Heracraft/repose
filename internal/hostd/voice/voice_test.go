package voice

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func makeTestWav() []byte {
	b := make([]byte, 64)
	copy(b[0:4], "RIFF")
	copy(b[8:12], "WAVE")
	return b
}

func makeFakeHexZip(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: "Hex.app/Contents/MacOS/hex", Method: zip.Deflate}
	h.SetMode(0o755)
	w, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("#!/bin/sh\necho fake-hex\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

type fakeProc struct {
	baseURL    string
	token      string
	apiVersion int
	stopped    atomic.Bool
	done       chan struct{}
	once       sync.Once
}

func newFakeProc(baseURL, token string, apiVersion int) *fakeProc {
	return &fakeProc{
		baseURL:    baseURL,
		token:      token,
		apiVersion: apiVersion,
		done:       make(chan struct{}),
	}
}

func (p *fakeProc) Endpoint() (string, string, int) { return p.baseURL, p.token, p.apiVersion }
func (p *fakeProc) Wait() error                     { <-p.done; return nil }
func (p *fakeProc) Stop() error {
	p.stopped.Store(true)
	p.once.Do(func() { close(p.done) })
	return nil
}

func waitState(t *testing.T, m *Manager, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, _, _, _ := m.Status()
		if st == want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	st, ch, _, ready := m.Status()
	t.Fatalf("voice state = %q (choice=%q ready=%v), want %q", st, ch, ready, want)
}

func TestVoiceOptInInstallTranscribeEvictAndReclaim(t *testing.T) {
	zipBytes, zipSHA := makeFakeHexZip(t)
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer dlSrv.Close()

	var prepareCalls, transcribeCalls atomic.Int32
	var needPrepare atomic.Bool
	hexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !strings.HasPrefix(r.Host, "127.0.0.1") {
			http.Error(w, "bad host", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "apiVersion": 2})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prepare"):
			prepareCalls.Add(1)
			needPrepare.Store(false)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"progress\",\"percent\":50}\n\ndata: {\"type\":\"ok\"}\n\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/transcriptions":
			transcribeCalls.Add(1)
			if r.ContentLength <= 0 {
				http.Error(w, "missing content-length", http.StatusLengthRequired)
				return
			}
			if needPrepare.Load() {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "model-not-ready"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"transcript": "deploy hostd to mac mini",
				"durationMs": 2100,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hexSrv.Close()

	var procsMu sync.Mutex
	var procs []*fakeProc
	var memShort atomic.Bool
	var changes atomic.Int32

	dir := filepath.Join(t.TempDir(), "voice")
	m := NewManager(Config{
		Dir:            dir,
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      zipSHA,
		IdleTimeout:    80 * time.Millisecond,
		DownloadClient: dlSrv.Client(),
		HTTPClient:     hexSrv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		MemoryShort:    func() bool { return memShort.Load() },
		OnChange:       func() { changes.Add(1) },
		StartProcess: func(_ context.Context, binPath string, env []string, _, _ int) (Process, error) {
			if _, err := os.Stat(binPath); err != nil {
				return nil, err
			}
			foundNoUpdates := false
			for _, e := range env {
				if e == "HEX_DISABLE_UPDATES=1" {
					foundNoUpdates = true
				}
			}
			if !foundNoUpdates {
				return nil, errors.New("missing HEX_DISABLE_UPDATES=1")
			}
			p := newFakeProc(hexSrv.URL, "test-tok", 2)
			procsMu.Lock()
			procs = append(procs, p)
			procsMu.Unlock()
			return p, nil
		},
	})
	defer m.Close()

	// Default is strictly opt-in (off, 0 downloads).
	st, ch, model, ready := m.Status()
	if st != StateOff || ch != "" || model != DefaultModel || ready {
		t.Fatalf("initial status = (%q,%q,%q,%v), want off", st, ch, model, ready)
	}

	// Enable triggers async pinned download + SHA-256 + prepare.
	if err := m.SetChoice(context.Background(), ChoiceOn); err != nil {
		t.Fatalf("SetChoice(on): %v", err)
	}
	waitState(t, m, StateOn)

	if _, _, _, ready = m.Status(); !ready {
		t.Fatal("expected ready=true after install")
	}

	// Transcribe works and auto-recovers on 409 model-not-ready.
	needPrepare.Store(true)
	res, err := m.Transcribe(context.Background(), makeTestWav(), "", "")
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Transcript != "deploy hostd to mac mini" || res.DurationMS != 2100 {
		t.Fatalf("Transcribe result = %+v", res)
	}
	if prepareCalls.Load() < 2 {
		t.Fatalf("expected prepare retry on 409, got %d prepare calls", prepareCalls.Load())
	}

	// Idle timer evicts the Hex process cleanly while keeping state=on on disk.
	time.Sleep(150 * time.Millisecond)
	procsMu.Lock()
	firstProc := procs[0]
	procsMu.Unlock()
	if !firstProc.stopped.Load() {
		t.Fatal("expected idle timer to stop Hex process")
	}

	// Next Warm respawns Hex cleanly.
	if _, err := m.Warm(context.Background(), "", ""); err != nil {
		t.Fatalf("Warm after idle evict: %v", err)
	}
	procsMu.Lock()
	if len(procs) < 2 {
		procsMu.Unlock()
		t.Fatalf("expected respawn after idle evict, got %d spawns", len(procs))
	}
	secondProc := procs[1]
	procsMu.Unlock()

	// memory_short evicts Hex and refuses new work until pressure clears.
	memShort.Store(true)
	if _, err := m.Transcribe(context.Background(), makeTestWav(), "", ""); err == nil {
		t.Fatal("expected Transcribe refusal during memory_short")
	} else {
		var ce *CodedError
		if !errors.As(err, &ce) || ce.Code != CodeMemoryShort {
			t.Fatalf("got err %v, want CodedError(%q)", err, CodeMemoryShort)
		}
	}
	if !secondProc.stopped.Load() {
		t.Fatal("expected memory_short to evict running Hex process")
	}
	memShort.Store(false)

	// Disabling reclaims all binary + model storage cleanly.
	if err := m.SetChoice(context.Background(), ChoiceOff); err != nil {
		t.Fatalf("SetChoice(off): %v", err)
	}
	if st, ch, _, ready := m.Status(); st != StateOff || ch != ChoiceOff || ready {
		t.Fatalf("status after off = (%q,%q,%v)", st, ch, ready)
	}
	for _, gone := range []string{"versions", "current", "data", "home"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be reclaimed on disable", gone)
		}
	}
}

func TestVoiceDiskGuardRefusesTightDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "voice")
	m := NewManager(Config{
		Dir:      dir,
		DiskFree: func(string) (uint64, uint64, error) { return 2 << 30, 100 << 30, nil }, // < 5 GiB
	})
	defer m.Close()

	if err := m.SetChoice(context.Background(), ChoiceOn); err != nil {
		t.Fatalf("SetChoice(on): %v", err)
	}
	st, ch, _, ready := m.Status()
	if st != StateNoRoom || ch != ChoiceOn || ready {
		t.Fatalf("status on tight disk = (%q,%q,%v), want no_room", st, ch, ready)
	}
}

func TestVoiceRejectsSHA256MismatchAndBadAPIVersion(t *testing.T) {
	zipBytes, zipSHA := makeFakeHexZip(t)
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(zipBytes)
	}))
	defer dlSrv.Close()

	// 1. Bad SHA-256 must fail install into StateError.
	mBadSHA := NewManager(Config{
		Dir:            filepath.Join(t.TempDir(), "voice-bad-sha"),
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      strings.Repeat("0", 64),
		DownloadClient: dlSrv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
	})
	defer mBadSHA.Close()
	if err := mBadSHA.SetChoice(context.Background(), ChoiceOn); err != nil {
		t.Fatal(err)
	}
	waitState(t, mBadSHA, StateError)

	// 2. Wrong apiVersion from Hex /health must be rejected.
	v3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "apiVersion": 3})
	}))
	defer v3Srv.Close()

	mBadAPI := NewManager(Config{
		Dir:            filepath.Join(t.TempDir(), "voice-bad-api"),
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      zipSHA,
		DownloadClient: dlSrv.Client(),
		HTTPClient:     v3Srv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		StartProcess: func(context.Context, string, []string, int, int) (Process, error) {
			return newFakeProc(v3Srv.URL, "tok", 0), nil
		},
	})
	defer mBadAPI.Close()
	if err := mBadAPI.SetChoice(context.Background(), ChoiceOn); err != nil {
		t.Fatal(err)
	}
	waitState(t, mBadAPI, StateError)
}


func TestVoicePreloadLifecycleGuardsExpiryAndUpgrade(t *testing.T) {
	zipBytes, zipSHA := makeFakeHexZip(t)
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(zipBytes)
	}))
	defer dlSrv.Close()

	hexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "apiVersion": "2"})
		case strings.HasPrefix(r.URL.Path, "/models/") && strings.HasSuffix(r.URL.Path, "/prepare"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"ready\"}\n\n"))
		case r.URL.Path == "/transcriptions":
			_ = json.NewEncoder(w).Encode(map[string]any{"transcript": "hello preload", "durationMs": 500})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hexSrv.Close()

	var procsMu sync.Mutex
	var procs []*fakeProc
	startFn := func(context.Context, string, []string, int, int) (Process, error) {
		p := newFakeProc(hexSrv.URL, "tok", 2)
		procsMu.Lock()
		procs = append(procs, p)
		procsMu.Unlock()
		return p, nil
	}

	// 1. Preload guards: MacBook, tight disk (<20 GiB), base download, memory_short all skip silently.
	for _, tc := range []struct {
		name     string
		macBook  bool
		freeGiB  uint64
		baseDown bool
		memShort bool
	}{
		{"macbook", true, 80, false, false},
		{"under_20gib", false, 10, false, false},
		{"base_download", false, 80, true, false},
		{"memory_short", false, 80, false, true},
	} {
		t.Run("guard_"+tc.name, func(t *testing.T) {
			m := NewManager(Config{
				Dir:                filepath.Join(t.TempDir(), "voice"),
				HexURL:             dlSrv.URL + "/hex.zip",
				HexSHA256:          zipSHA,
				DownloadClient:     dlSrv.Client(),
				HTTPClient:         hexSrv.Client(),
				DiskFree:           func(string) (uint64, uint64, error) { return tc.freeGiB << 30, 200 << 30, nil },
				IsMacBook:          func() bool { return tc.macBook },
				BaseDownloadActive: func() bool { return tc.baseDown },
				MemoryShort:        func() bool { return tc.memShort },
				StartProcess:       startFn,
			})
			defer m.Close()
			res, err := m.Warm(context.Background(), "", "")
			if err != nil {
				t.Fatalf("Warm guard error: %v", err)
			}
			if res.Ready {
				t.Fatalf("expected ready=false when blocked by %s", tc.name)
			}
			time.Sleep(40 * time.Millisecond)
			if st, ch, _, ready := m.Status(); st != StateOff || ch != "" || ready {
				t.Fatalf("guard %s status = (%q,%q,%v), want (off,'',false)", tc.name, st, ch, ready)
			}
		})
	}

	// 2. Eligible desktop Mac: Warm triggers background preload, runs test load, evicts Hex (0 RAM), reports ready=true with choice="".
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	clock := func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return now }
	dir := filepath.Join(t.TempDir(), "voice-preload")
	m := NewManager(Config{
		Dir:                dir,
		HexVersion:         "3.9.0",
		HexURL:             dlSrv.URL + "/hex.zip",
		HexSHA256:          zipSHA,
		DownloadClient:     dlSrv.Client(),
		HTTPClient:         hexSrv.Client(),
		DiskFree:           func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		PreloadExpireAfter: 30 * 24 * time.Hour,
		StartProcess:       startFn,
		Now:                clock,
	})
	res, err := m.Warm(context.Background(), "", "")
	if err != nil || res.Ready {
		t.Fatalf("initial preload Warm = (%+v, %v), want ready=false, nil", res, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, ch, _, ready := m.Status()
		if st == StateOff && ch == "" && ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st, ch, _, ready := m.Status(); st != StateOff || ch != "" || !ready {
		t.Fatalf("after preload status = (%q,%q,%v), want (off,'',true)", st, ch, ready)
	}
	// Test load must have stopped Hex immediately so 0 RAM stays held.
	procsMu.Lock()
	preloadProc := procs[len(procs)-1]
	procsMu.Unlock()
	if !preloadProc.stopped.Load() {
		t.Fatal("expected Hex to be evicted immediately after preload test load")
	}

	// Repeat Warm on preloaded unset Mac must be a no-op (no new Hex spawn).
	beforeSpawns := len(procs)
	if wres, err := m.Warm(context.Background(), "", ""); err != nil || !wres.Ready {
		t.Fatalf("Warm on preloaded unset = (%+v, %v)", wres, err)
	}
	if len(procs) != beforeSpawns {
		t.Fatalf("expected Warm on preloaded unset Mac not to spawn Hex (spawns %d -> %d)", beforeSpawns, len(procs))
	}
	m.Close()

	// 3. 30-day unused preload expiry: restart after 31 days deletes files and writes expired marker.
	nowMu.Lock()
	now = now.Add(31 * 24 * time.Hour)
	nowMu.Unlock()
	mExp := NewManager(Config{
		Dir:            dir,
		HexVersion:     "3.9.0",
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      zipSHA,
		DownloadClient: dlSrv.Client(),
		HTTPClient:     hexSrv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		StartProcess:   startFn,
		Now:            clock,
	})
	if st, ch, _, ready := mExp.Status(); st != StateOff || ch != "" || ready {
		t.Fatalf("expired preload status = (%q,%q,%v), want (off,'',false)", st, ch, ready)
	}
	if _, err := os.Stat(filepath.Join(dir, "expired")); err != nil {
		t.Fatalf("expected expired marker on disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "versions")); !os.IsNotExist(err) {
		t.Fatalf("expected expired versions dir to be deleted")
	}
	// Warm after expiry must NOT re-download silently.
	if wres, err := mExp.Warm(context.Background(), "", ""); err != nil || wres.Ready {
		t.Fatalf("Warm after expiry = (%+v, %v)", wres, err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "versions")); !os.IsNotExist(err) {
		t.Fatalf("expired Mac must not re-download on Warm")
	}

	// 4. Explicit SetChoice("on") clears expired and installs; restarting with a newer pinned HexVersion upgrades side-by-side.
	if err := mExp.SetChoice(context.Background(), ChoiceOn); err != nil {
		t.Fatalf("SetChoice(on) after expiry: %v", err)
	}
	waitState(t, mExp, StateOn)
	mExp.Close()

	// Remove prepared.json (simulate crash before model prepare finished) -> restart must NOT report ready=true!
	_ = os.Remove(filepath.Join(dir, "prepared.json"))
	mNoMarker := NewManager(Config{
		Dir:            dir,
		HexVersion:     "3.9.0",
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      zipSHA,
		DownloadClient: dlSrv.Client(),
		HTTPClient:     hexSrv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		StartProcess:   startFn,
	})
	if st, _, _, ready := mNoMarker.Status(); st != StateInstalling || ready {
		t.Fatalf("restart without prepared.json = (%q,%v), want (installing,false)", st, ready)
	}
	mNoMarker.Start(context.Background())
	waitState(t, mNoMarker, StateOn)
	mNoMarker.Close()

	// Upgrade to pinned version 3.9.1: Start() upgrades side-by-side and prunes 3.9.0.
	mUp := NewManager(Config{
		Dir:            dir,
		HexVersion:     "3.9.1",
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      zipSHA,
		DownloadClient: dlSrv.Client(),
		HTTPClient:     hexSrv.Client(),
		DiskFree:       func(string) (uint64, uint64, error) { return 80 << 30, 200 << 30, nil },
		StartProcess:   startFn,
	})
	defer mUp.Close()
	mUp.Start(context.Background())
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pm, ok := mUp.hasPreparedMatch(); ok && pm.HexVersion == "3.9.1" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if pm, ok := mUp.hasPreparedMatch(); !ok || pm.HexVersion != "3.9.1" {
		t.Fatalf("expected side-by-side upgrade to 3.9.1, got (%+v, %v)", pm, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "versions", "3.9.0")); !os.IsNotExist(err) {
		t.Fatal("expected old 3.9.0 version directory to be pruned after upgrade")
	}
}

func TestVoiceWarmRetriesFromNoRoomAndError(t *testing.T) {
	zipBytes, zipSHA := makeFakeHexZip(t)
	var failDownload atomic.Bool
	failDownload.Store(true)
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failDownload.Load() {
			http.Error(w, "temporary outage", http.StatusBadGateway)
			return
		}
		_, _ = w.Write(zipBytes)
	}))
	defer dlSrv.Close()

	hexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "apiVersion": 2})
		case strings.HasPrefix(r.URL.Path, "/models/") && strings.HasSuffix(r.URL.Path, "/prepare"):
			_, _ = w.Write([]byte("data: {\"type\":\"ready\"}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer hexSrv.Close()

	var freeGiB atomic.Uint64
	freeGiB.Store(2) // tight disk initially (< 5 GiB)
	m := NewManager(Config{
		Dir:            filepath.Join(t.TempDir(), "voice-retry"),
		HexURL:         dlSrv.URL + "/hex.zip",
		HexSHA256:      zipSHA,
		DownloadClient: dlSrv.Client(),
		HTTPClient:     hexSrv.Client(),
		RetryInitial:   50 * time.Millisecond,
		RetryMax:       100 * time.Millisecond,
		DiskFree:       func(string) (uint64, uint64, error) { return freeGiB.Load() << 30, 200 << 30, nil },
		StartProcess: func(context.Context, string, []string, int, int) (Process, error) {
			return newFakeProc(hexSrv.URL, "tok", 2), nil
		},
	})
	defer m.Close()

	if err := m.SetChoice(context.Background(), ChoiceOn); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := m.Status(); st != StateNoRoom {
		t.Fatalf("expected StateNoRoom, got %q", st)
	}

	// Free up disk (>5 GiB free and <70% used) and retry via Warm -> downloads fail first (StateError), then backoff recovers once download succeeds!
	freeGiB.Store(80)
	if _, err := m.Warm(context.Background(), "", ""); err != nil {
		t.Fatalf("Warm retry from no_room: %v", err)
	}
	waitState(t, m, StateError)

	failDownload.Store(false)
	waitState(t, m, StateOn)
}
