package guest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/layer/updater"
)

type stressSelfcheckSys struct{}

func (stressSelfcheckSys) Ctl(time.Duration, ...string) error { return nil }
func (stressSelfcheckSys) Show(...string) (map[string]updater.UnitState, error) {
	return map[string]updater.UnitState{}, nil
}
func (stressSelfcheckSys) Health(time.Duration) (updater.Health, error) {
	return updater.Health{}, nil
}
func (stressSelfcheckSys) AgentPIDs() []int                 { return nil }
func (stressSelfcheckSys) StrayPIDs() []int                 { return nil }
func (stressSelfcheckSys) StopAgents(time.Duration) error   { return nil }
func (stressSelfcheckSys) Signal(int, syscall.Signal) error { return nil }
func (stressSelfcheckSys) CanHandOver() bool                { return true }
func (stressSelfcheckSys) Selfcheck(limit time.Duration, argv ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// realGuestUpdaterPort serves a real updater.Updater over the hypervisor vsock
// unix socket protocol ("CONNECT 9227\n" -> "OK 1\n" -> layer.Request + stream).
func serveRealUpdaterVsock(t *testing.T, sock string, u *updater.Updater) {
	t.Helper()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				r := bufio.NewReaderSize(conn, 256<<10)
				line, err := r.ReadString('\n')
				if err != nil || line != fmt.Sprintf("CONNECT %d\n", layer.Port) {
					return
				}
				if _, err := conn.Write([]byte("OK 1\n")); err != nil {
					return
				}
				_ = u.Serve("test", r, conn)
			}(c)
		}
	}()
}

// Stress 6 (Real 256 MiB binary pack x 4 concurrent guests over real Unix vsock
// sockets through real hostd Manager + real updater.Serve):
// Mechanically proves:
//   - HTTP download happens ONCE per host (4 guests -> 1 HTTP fetch)
//   - Streaming transfer keeps hostd peak HeapAlloc delta tiny (O(1) RAM vs
//     1+ GiB with bytes.Buffer)
//   - All 4 guests verify signature + SHA-256 + selfcheck + activate concurrently
//   - Exact measured throughput, wall time, compressed size, and RAM overhead.
func TestStress256MBPackFourConcurrentGuestsRealHostd(t *testing.T) {
	s := newWSTestSigner(t)

	// Build a realistic 256 MiB payload modeling claude-code (252 MB ELF):
	// mix of 64 MiB high-entropy (incompressible) + 192 MiB structured data
	// so gzip compression ratio (~25-35%) resembles a real native JS/Bun binary!
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "claude"), []byte("#!/bin/sh\necho '2.1.358 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const payloadSize = 256 << 20
	payloadPath := filepath.Join(srcDir, "claude.bin")
	pf, err := os.Create(payloadPath)
	if err != nil {
		t.Fatal(err)
	}
	// 64 MiB random incompressible bytes (like embedded assets/compressed WASM)
	randChunk := make([]byte, 4<<20)
	for range 16 {
		if _, err := rand.Read(randChunk); err != nil {
			t.Fatal(err)
		}
		if _, err := pf.Write(randChunk); err != nil {
			t.Fatal(err)
		}
	}
	// 192 MiB semi-compressible code-like data
	pat := []byte("function claudeModelGate(v){return v>='2.1.350';}\x00\x7fELF")
	codeChunk := bytes.Repeat(pat, (4<<20)/len(pat)+1)[:4<<20]
	for range 48 {
		if _, err := pf.Write(codeChunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := pf.Close(); err != nil {
		t.Fatal(err)
	}

	buildT0 := time.Now()
	arch := layerArch(currentHostArchForTest())
	rel, err := layer.BuildAgentRelease(srcDir, t.TempDir(), layer.AgentManifest{
		Agent:      "claude",
		Version:    "2.1.358",
		Arch:       arch,
		Entrypoint: "claude",
		Selfcheck:  []string{"--version"},
	}, s.priv)
	if err != nil {
		t.Fatalf("BuildAgentRelease(256 MiB): %v", err)
	}
	// Pre-write pack to disk so HTTP server streams directly from disk with O(1) RAM.
	packPath := filepath.Join(t.TempDir(), "claude.pack")
	packFile, err := os.Create(packPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rel.WritePack(packFile, nil); err != nil {
		t.Fatal(err)
	}
	packStat, _ := packFile.Stat()
	_ = packFile.Close()
	buildDur := time.Since(buildT0)

	var httpFetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpFetches.Add(1)
		http.ServeFile(w, r, packPath)
	}))
	t.Cleanup(srv.Close)

	// Start real hostd Manager with 4 real running erofs guests.
	dir, err := os.MkdirTemp("", "apstress-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	h := newHarnessWith(t,
		func(c *Config) { c.LayerSecond, c.GuestsDir = 100 * time.Millisecond, dir },
		func(d *Deps) { d.LayerKeys = []string{s.pubPEM} },
	)

	guestIDs := []string{
		"11111111-1111-4111-8111-111111111111",
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
		"44444444-4444-4444-8444-444444444444",
	}
	updaters := make([]*updater.Updater, len(guestIDs))
	for i, gid := range guestIDs {
		req := h.erofsCreate(gid, "2026.12.10.1", nil)
		req.UserId, req.Class = fmt.Sprintf("u%d", i+1), "tiny"
		h.mustOK(cmd(req))
		gdir := filepath.Join(dir, gid)
		if err := os.MkdirAll(gdir, 0o755); err != nil {
			t.Fatal(err)
		}
		gBase := t.TempDir()
		gRoot := filepath.Join(gBase, "root")
		gLower := filepath.Join(gBase, "lower")
		gRW := filepath.Join(gBase, "rw", ".layer")
		gRun := filepath.Join(gBase, "run")
		gProc := filepath.Join(gBase, "proc")
		for _, d := range []string{
			filepath.Join(gRoot, "usr/local/libexec/repose/agents"),
			filepath.Join(gLower, "usr/local/share/repose"),
			gRW, gRun, gProc,
		} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_ = os.WriteFile(filepath.Join(gLower, "usr/local/share/repose/versions.json"),
			[]byte(`{"claude-code":{"version":"2.1.332"}}`), 0o644)
		u := &updater.Updater{
			Root:  gRoot,
			Lower: gLower,
			RW:    gRW,
			Store: gRW,
			Run:   gRun,
			Proc:  gProc,
			Arch:  arch,
			Keys:  []string{s.pubPEM},
			Now:   time.Now,
			Sys:   stressSelfcheckSys{},
			Free:  func() int64 { return 20 << 30 },
		}
		updaters[i] = u
		serveRealUpdaterVsock(t, filepath.Join(gdir, "vsock.sock"), u)
	}

	// Sample HeapAlloc continuously while all 4 guests receive 256 MiB concurrently!
	runtime.GC()
	var baseMS runtime.MemStats
	runtime.ReadMemStats(&baseMS)
	var peakHeap atomic.Uint64
	peakHeap.Store(baseMS.HeapAlloc)

	stopMem := make(chan struct{})
	go func() {
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopMem:
				return
			case <-tk.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				for {
					cur := peakHeap.Load()
					if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
			}
		}
	}()

	// Dispatch SetAgentPacks to hostd Manager!
	t0 := time.Now()
	h.mustOK(cmd2(&hostdv1.Command{Cmd: &hostdv1.Command_SetAgentPacks{SetAgentPacks: &hostdv1.SetAgentPacks{
		Agents: []*hostdv1.AgentPackWish{{
			Agent:   "claude",
			Version: "2.1.358",
			Releases: []*hostdv1.AgentPackRelease{{
				Version:  "2.1.358",
				Amd64Url: srv.URL + "/claude.pack",
				Arm64Url: srv.URL + "/claude.pack",
			}},
		}},
	}}}))

	// Wait until hostd Hello reports all 4 guests active on claude 2.1.358!
	deadline := time.Now().Add(90 * time.Second)
	for {
		reported := 0
		for _, gst := range h.m.Hello().GetGuests() {
			for _, ap := range gst.GetAgentPacks().GetAgents() {
				if ap.GetAgent() == "claude" && ap.GetVersion() == "2.1.358" {
					reported++
				}
			}
		}
		if reported == len(guestIDs) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for hostd Hello to report 4/4 guests on claude 2.1.358 (reported=%d/4)", reported)
		}
		time.Sleep(50 * time.Millisecond)
	}
	totalDur := time.Since(t0)
	close(stopMem)

	// Verify HTTP fetch happened ONLY ONCE for all 4 guests!
	fetches := httpFetches.Load()
	if fetches != 1 {
		t.Fatalf("expected 1 HTTP fetch for 4 guests (host-level cache dedup), got %d", fetches)
	}

	// Verify every guest updater also reports override 2.1.358 on disk!
	for i, u := range updaters {
		if st := u.AgentStatuses()["claude"]; st.Version != "2.1.358" || !st.Override {
			t.Fatalf("guest %d updater status = %+v, want override 2.1.358", i, st)
		}
	}

	// Verify every guest's shim actually runs claude 2.1.358!
	for i, u := range updaters {
		out, err := exec.Command(filepath.Join(u.Root, "usr/local/libexec/repose/agents/claude"), "--version").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "2.1.358") {
			t.Fatalf("guest %d shim output = %q err = %v", i, string(out), err)
		}
	}

	// Measure peak HeapAlloc delta!
	peakDeltaMiB := float64(int64(peakHeap.Load())-int64(baseMS.HeapAlloc)) / (1 << 20)
	if peakDeltaMiB < 0 {
		peakDeltaMiB = 0
	}
	rawTotalMiB := float64(payloadSize*len(guestIDs)) / (1 << 20)
	wireTotalMiB := float64(packStat.Size()*int64(len(guestIDs))) / (1 << 20)
	t.Logf("STRESS-6 (4 x 256 MiB concurrent guests via real hostd+vsock): build=%s pack=%.1f MiB (raw 256 MiB) http_fetches=%d wall=%s raw_throughput=%.1f MiB/s wire_throughput=%.1f MiB/s peak_heap_delta=%.1f MiB (vs >1024 MiB unbuffered)",
		buildDur.Round(time.Millisecond),
		float64(packStat.Size())/(1<<20),
		fetches,
		totalDur.Round(time.Millisecond),
		rawTotalMiB/totalDur.Seconds(),
		wireTotalMiB/totalDur.Seconds(),
		peakDeltaMiB,
	)

	// Hard mechanical bound: peak HeapAlloc delta MUST stay well under 256 MiB
	// (less than even ONE raw pack!) while streaming 1024 MiB across 4 guests.
	if peakDeltaMiB > 200 {
		t.Fatalf("streaming RAM bound exceeded: peak HeapAlloc delta = %.1f MiB (want < 200 MiB for 4 x 256 MiB transfers)", peakDeltaMiB)
	}
}

func currentHostArchForTest() string {
	if runtime.GOARCH == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}
