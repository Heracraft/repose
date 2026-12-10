package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestSessionCloseLogsRealRelayByteCounts proves session_close logs the
// real bytes relayed across every channel in the session instead of 0/0
// (DECISIONS I-2086), and that RelayBytesTotal receives the exact same
// totals without double-counting.
func TestSessionCloseLogsRealRelayByteCounts(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	_, key := genKey(t)
	c, _, err := h.dial(h.login, h.userCert(t, key, []string{h.project.ID}, time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	// Run two channels on the same multiplexed SSH session to verify
	// session_close sums both channels and RelayBytesTotal matches.
	payload1 := bytes.Repeat([]byte("a"), 16384)
	payload2 := bytes.Repeat([]byte("b"), 8192)
	for _, p := range [][]byte{payload1, payload2} {
		sess, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		sess.Stdin = bytes.NewReader(p)
		var out bytes.Buffer
		sess.Stdout = &out
		if err := sess.Run("cat"); err != nil {
			t.Fatalf("cat: %v", err)
		}
		if out.Len() != len(p) {
			t.Fatalf("relayed %d bytes, want %d", out.Len(), len(p))
		}
	}
	_ = c.Close()

	want := int64(len(payload1) + len(payload2))
	var gotToGuest, gotToClient int64
	found := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(h.logs.String(), "\n") {
			if !strings.Contains(line, `"event":"session_close"`) {
				continue
			}
			var rec struct {
				Event         string `json:"event"`
				BytesToGuest  int64  `json:"bytes_to_guest"`
				BytesToClient int64  `json:"bytes_to_client"`
			}
			if err := json.Unmarshal([]byte(line), &rec); err == nil && rec.Event == "session_close" {
				gotToGuest = rec.BytesToGuest
				gotToClient = rec.BytesToClient
				found = true
				break
			}
		}
		if found {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !found {
		t.Fatalf("no session_close log line:\n%s", h.logs.String())
	}
	if gotToGuest != want || gotToClient != want {
		t.Fatalf("session_close bytes_to_guest=%d bytes_to_client=%d, want %d/%d", gotToGuest, gotToClient, want, want)
	}
	metricToGuest := int64(testutil.ToFloat64(h.metrics.RelayBytesTotal.WithLabelValues("client_to_guest")))
	metricToClient := int64(testutil.ToFloat64(h.metrics.RelayBytesTotal.WithLabelValues("guest_to_client")))
	if metricToGuest != want || metricToClient != want {
		t.Fatalf("RelayBytesTotal client_to_guest=%d guest_to_client=%d, want %d/%d", metricToGuest, metricToClient, want, want)
	}
}
