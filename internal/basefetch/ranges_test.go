package basefetch

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A connection that brings a little all the time is given up, and what it
// brought is kept.
func TestADrippingConnectionIsGivenUp(t *testing.T) {
	want := bytes.Repeat([]byte("repose"), 20000)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) != 2 { // the first asks for the size
			http.ServeContent(w, r, "x", time.Time{}, bytes.NewReader(want))
			return
		}
		w.Header().Set("Content-Range", "bytes 0-119999/120000")
		w.WriteHeader(http.StatusPartialContent)
		for i := 0; r.Context().Err() == nil && i < len(want); i++ {
			_, _ = w.Write(want[i : i+1])
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	}))
	defer srv.Close()
	f := &Fetcher{Stall: 100 * time.Millisecond, Floor: 1000, Wait: time.Millisecond}
	lay, err := f.Layout(t.Context(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, start := make([]byte, len(want)), time.Now()
	if err := f.Range(t.Context(), lay, got, 0); err != nil || !bytes.Equal(got, want) || time.Since(start) > 5*time.Second {
		t.Fatal(err, time.Since(start))
	}
}
