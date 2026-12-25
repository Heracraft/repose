package basefetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// source serves one file, and may cut answers short, redirect to addresses
// that run out, or give no ranges.
type source struct {
	body     []byte
	sent     atomic.Int64
	cuts     atomic.Int64 // how many answers break off half way
	signed   bool
	epoch    atomic.Int64 // signed addresses of an older one answer 403
	noRanges bool
	delay    time.Duration
	srv      *httptest.Server
}

type counted struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c counted) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n.Add(int64(n))
	return n, err
}

func newSource(t *testing.T, size int) *source {
	s := &source{body: make([]byte, size)}
	rand.New(rand.NewSource(1)).Read(s.body)
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.signed && r.URL.Path == "/f" {
			http.Redirect(w, r, "/signed/"+string(rune('a'+s.epoch.Load())), http.StatusFound)
			return
		}
		if s.signed && r.URL.Path != "/signed/"+string(rune('a'+s.epoch.Load())) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if !s.signed && r.URL.Path != "/f" {
			http.NotFound(w, r)
			return
		}
		out := counted{w, &s.sent}
		if s.noRanges {
			_, _ = out.Write(s.body)
			return
		}
		if r.Header.Get("Range") != "bytes=0-0" {
			time.Sleep(s.delay)
			if s.cuts.Add(-1) >= 0 {
				w.Header().Set("Content-Length", "99999999")
				w.WriteHeader(http.StatusPartialContent)
				var from int
				for _, c := range strings.Split(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")[0] {
					from = from*10 + int(c-'0')
				}
				_, _ = out.Write(s.body[from:min(from+1<<20, len(s.body))])
				panic(http.ErrAbortHandler)
			}
		}
		http.ServeContent(out, r, "", time.Time{}, bytes.NewReader(s.body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *source) sum() string {
	h := sha256.Sum256(s.body)
	return hex.EncodeToString(h[:])
}

func fetch(ctx context.Context, f *Fetcher, s *source, dest string) error {
	lay, err := f.Layout(ctx, s.srv.URL+"/f")
	if err != nil {
		return err
	}
	return f.File(ctx, lay, dest, s.sum())
}

func same(t *testing.T, s *source, dest string) {
	t.Helper()
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, s.body) {
		t.Fatalf("the file differs: %d of %d bytes, %v", len(got), len(s.body), err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(dest)); len(ents) != 1 {
		t.Fatalf("%d files left beside it", len(ents)-1)
	}
}

func TestABrokenConnectionSendsNothingTwice(t *testing.T) {
	s := newSource(t, 60<<20)
	s.cuts.Store(9)
	dest := filepath.Join(t.TempDir(), "f")
	var progress atomic.Int64
	f := &Fetcher{Wait: time.Millisecond, OnBytes: func(n int64) { progress.Add(n) }}
	if err := fetch(context.Background(), f, s, dest); err != nil {
		t.Fatal(err)
	}
	same(t, s, dest)
	if n := s.sent.Load(); n > 61<<20 {
		t.Fatalf("%d bytes sent for a file of %d", n, len(s.body))
	}
	if progress.Load() != int64(len(s.body)) {
		t.Fatalf("progress says %d of %d", progress.Load(), len(s.body))
	}
}

func TestAStoppedDownloadGoesOn(t *testing.T) {
	s := newSource(t, 100<<20)
	s.delay = 5 * time.Millisecond
	dest := filepath.Join(t.TempDir(), "f")
	ctx, cancel := context.WithCancel(context.Background())
	var got atomic.Int64
	f := &Fetcher{OnBytes: func(n int64) {
		if got.Add(n) > 50<<20 {
			cancel()
		}
	}}
	if err := fetch(ctx, f, s, dest); err == nil {
		t.Fatal("a stopped download succeeded")
	}
	st, err := os.Stat(dest + Suffix)
	if err != nil || st.Size() == 0 {
		t.Fatalf("nothing kept: %v", err)
	}
	if err := fetch(context.Background(), &Fetcher{}, s, dest); err != nil {
		t.Fatal(err)
	}
	same(t, s, dest)
	if n := s.sent.Load(); n > (100+slots*8)<<20 {
		t.Fatalf("%d MB sent for a 100 MB file", n>>20)
	}
}

func TestASignedAddressMayRunOut(t *testing.T) {
	s := newSource(t, 40<<20)
	s.signed = true
	dest := filepath.Join(t.TempDir(), "f")
	var got atomic.Int64
	f := &Fetcher{Wait: time.Millisecond, OnBytes: func(n int64) {
		if got.Add(n) > 10<<20 {
			s.epoch.CompareAndSwap(0, 1)
		}
	}}
	if err := fetch(context.Background(), f, s, dest); err != nil {
		t.Fatal(err)
	}
	same(t, s, dest)
}

func TestAServerWithoutRanges(t *testing.T) {
	s := newSource(t, 3<<20)
	s.noRanges = true
	dest := filepath.Join(t.TempDir(), "f")
	if err := fetch(context.Background(), &Fetcher{}, s, dest); err != nil {
		t.Fatal(err)
	}
	same(t, s, dest)
}

func TestAWrongFileIsNotKept(t *testing.T) {
	s := newSource(t, 20<<20)
	dest := filepath.Join(t.TempDir(), "f")
	lay, err := (&Fetcher{}).Layout(context.Background(), s.srv.URL+"/f")
	if err != nil {
		t.Fatal(err)
	}
	want := s.sum()
	s.body[12<<20] ^= 1
	if err := (&Fetcher{}).File(context.Background(), lay, dest, want); Reason(err) != "checksum" {
		t.Fatalf("got %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(dest)); len(ents) != 0 {
		t.Fatal("a wrong file was kept")
	}
}
