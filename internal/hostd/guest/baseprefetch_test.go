package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestPrefetchBaseWarmsCacheAndDedupesMidFlightCreate verifies against a real
// HTTP server and real baseimg.Cache on disk that:
//  1. PrefetchBase returns ok immediately while warming the bundle asynchronously.
//  2. A CreateGuest arriving mid-prefetch shares the single in-flight fetch (1
//     HTTP download per file, never 2).
//  3. A subsequent CreateGuest after prefetch completes hits the local cache
//     with zero HTTP requests and base_fetch_ms == 0.
func TestPrefetchBaseWarmsCacheAndDedupesMidFlightCreate(t *testing.T) {
	kernel := []byte("fake-kernel-image-v1")
	initrd := []byte("fake-initrd-image-v1")
	rootfs := []byte("fake-rootfs-erofs-image-v1-payload")

	rootfsStarted := make(chan struct{})
	releaseRootfs := make(chan struct{})
	var startOnce sync.Once
	var kernelHits, initrdHits, rootfsHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" { // how large the file is
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", map[string]int{"/vmlinuz": len(kernel), "/initramfs.img": len(initrd), "/rootfs.erofs": len(rootfs)}[r.URL.Path]))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte{0})
			return
		}
		switch r.URL.Path {
		case "/vmlinuz":
			kernelHits.Add(1)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(kernel))
		case "/initramfs.img":
			initrdHits.Add(1)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(initrd))
		case "/rootfs.erofs":
			rootfsHits.Add(1)
			startOnce.Do(func() { close(rootfsStarted) })
			<-releaseRootfs
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(rootfs))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newHarness(t, nil)
	if !slices.Contains(h.m.Features(), FeatureBasePrefetch) {
		t.Fatalf("expected Hello.features to include %q, got %v", FeatureBasePrefetch, h.m.Features())
	}

	bi := &hostdv1.BaseImage{
		Version:         "2026.12.12.1",
		KernelVersion:   "6.12.0",
		KernelUrl:       srv.URL + "/vmlinuz",
		KernelSha256:    sha256Hex(kernel),
		InitramfsUrl:    srv.URL + "/initramfs.img",
		InitramfsSha256: sha256Hex(initrd),
		Url:             srv.URL + "/rootfs.erofs",
		Sha256:          sha256Hex(rootfs),
	}

	// 1. PrefetchBase returns ok immediately while rootfs download is blocked.
	pfDone := make(chan *hostdv1.Result, 1)
	go func() {
		pfDone <- h.m.Execute(context.Background(), &hostdv1.Command{
			CommandId: "base-prefetch-1",
			Cmd: &hostdv1.Command_PrefetchBase{
				PrefetchBase: &hostdv1.PrefetchBase{BaseImage: bi},
			},
		})
	}()
	select {
	case res := <-pfDone:
		if !res.GetOk() {
			t.Fatalf("PrefetchBase failed: %+v", res.GetError())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PrefetchBase blocked waiting on the download")
	}

	// Wait until background prefetch actually enters rootfs download.
	select {
	case <-rootfsStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("background prefetch never fetched rootfs")
	}

	// 2. A CreateGuest arriving mid-prefetch joins the same in-flight fetch.
	create1 := h.erofsCreate(gid1, bi.Version, menu())
	create1.BaseImage = bi
	c1Done := make(chan *hostdv1.Result, 1)
	go func() {
		c1Done <- h.m.Execute(context.Background(), cmd(create1))
	}()

	// Give CreateGuest time to enter baseimg.Cache.Ensure before releasing HTTP.
	time.Sleep(50 * time.Millisecond)
	close(releaseRootfs)

	select {
	case res := <-c1Done:
		if !res.GetOk() {
			t.Fatalf("CreateGuest 1 failed: %+v", res.GetError())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("CreateGuest 1 timed out waiting on shared prefetch")
	}

	if kernelHits.Load() != 1 || initrdHits.Load() != 1 || rootfsHits.Load() != 1 {
		t.Fatalf("expected 1 HTTP fetch per file across prefetch + mid-flight create, got kernel=%d initrd=%d rootfs=%d",
			kernelHits.Load(), initrdHits.Load(), rootfsHits.Load())
	}

	// 3. A second CreateGuest after prefetch completes hits disk cache directly.
	create2 := h.erofsCreate(gid2, bi.Version, menu())
	create2.BaseImage = bi
	res2 := h.m.Execute(context.Background(), cmd(create2))
	if !res2.GetOk() {
		t.Fatalf("CreateGuest 2 failed: %+v", res2.GetError())
	}
	if kernelHits.Load() != 1 || initrdHits.Load() != 1 || rootfsHits.Load() != 1 {
		t.Fatalf("expected 0 extra HTTP fetches on cached create, got kernel=%d initrd=%d rootfs=%d",
			kernelHits.Load(), initrdHits.Load(), rootfsHits.Load())
	}
	if !h.images.Has(bi.Version) {
		t.Fatalf("expected %s to be cached in baseimg", bi.Version)
	}
}

func TestPrefetchBaseValidationAndSkipsDraining(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("payload"))
	}))
	defer srv.Close()

	h := newHarness(t, nil)

	// Missing base_image -> invalid_argument.
	res := h.m.Execute(context.Background(), &hostdv1.Command{
		CommandId: "base-prefetch-bad",
		Cmd:       &hostdv1.Command_PrefetchBase{PrefetchBase: &hostdv1.PrefetchBase{}},
	})
	if res.GetOk() || res.GetError().GetCode() != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for empty PrefetchBase, got %+v", res)
	}

	// Draining host skips without fetching.
	h.mustOK(&hostdv1.Command{
		CommandId: "drain-for-prefetch",
		Cmd:       &hostdv1.Command_Drain{Drain: &hostdv1.Drain{}},
	})
	sum := sha256Hex([]byte("payload"))
	res = h.m.Execute(context.Background(), &hostdv1.Command{
		CommandId: "base-prefetch-drain",
		Cmd: &hostdv1.Command_PrefetchBase{
			PrefetchBase: &hostdv1.PrefetchBase{
				BaseImage: &hostdv1.BaseImage{
					Version:         "2026.12.12.2",
					KernelUrl:       srv.URL + "/vmlinuz",
					KernelSha256:    sum,
					InitramfsUrl:    srv.URL + "/initramfs.img",
					InitramfsSha256: sum,
					Url:             srv.URL + "/rootfs.erofs",
					Sha256:          sum,
				},
			},
		},
	})
	if !res.GetOk() {
		t.Fatalf("expected ok skip while draining, got %+v", res.GetError())
	}
	time.Sleep(50 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("draining host should not fetch base image, got %d requests", hits.Load())
	}
}

// A create that waits says how far the base is, in its own log, and one that
// finds it there says nothing (DECISIONS I-2677).
func TestAWaitingCreateSaysHowFarTheBaseIs(t *testing.T) {
	kernel, initrd, rootfs := []byte("the kernel"), []byte("the initrd"), bytes.Repeat([]byte("r"), 1<<20)
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := map[string][]byte{"/k": kernel, "/i": initrd, "/r": rootfs}[r.URL.Path]
		if r.URL.Path == "/r" && r.Header.Get("Range") != "bytes=0-0" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(b)-1, len(b)))
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(b[:len(b)/2])
			w.(http.Flusher).Flush()
			<-hold
			_, _ = w.Write(b[len(b)/2:])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	}))
	defer srv.Close()
	h := newHarness(t, nil)
	bi := &hostdv1.BaseImage{Version: "2026.12.24.1", KernelUrl: srv.URL + "/k", KernelSha256: sha256Hex(kernel),
		InitramfsUrl: srv.URL + "/i", InitramfsSha256: sha256Hex(initrd), Url: srv.URL + "/r", Sha256: sha256Hex(rootfs)}
	lines := func() (n []string) {
		h.rec.mu.Lock()
		defer h.rec.mu.Unlock()
		for _, l := range h.rec.logs {
			if strings.HasPrefix(l, "downloading the base ") {
				n = append(n, l)
			}
		}
		return n
	}
	go func() {
		for i := 0; i < 500 && len(lines()) == 0; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		close(hold)
	}()
	c := h.erofsCreate(gid1, bi.Version, menu())
	c.BaseImage = bi
	h.mustOK(cmd(c))
	if got := lines(); len(got) != 2 || got[0] != "downloading the base 50%" || got[1] != "downloading the base 100%" {
		t.Fatalf("the create's log: %q", got)
	}
	c = h.erofsCreate(gid2, bi.Version, menu())
	c.BaseImage = bi
	h.mustOK(cmd(c))
	if got := lines(); len(got) != 2 {
		t.Fatalf("a create on a warm host said %q", got[2:])
	}
}
