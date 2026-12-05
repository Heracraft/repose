package connectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestLastFailureRecorded (rv-agent P1-1): each relayed failure leaves its
// code in <name>/last-failure for the shim, and a request that works
// removes it.
func TestLastFailureRecorded(t *testing.T) {
	h, _ := newTestHandler(t)
	answerWith := func(status int, body string) {
		host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}}
		h.DialHost = host.dial
	}
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{coolify("live", "U0VBTEVE")}); err != nil {
		t.Fatal(err)
	}
	lf := filepath.Join(h.Dir(), "coolify", LastFailureFile)
	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{500, "<html>oops</html>", ErrUpstreamError},
		{403, `{"error":"forbidden","message":"x"}`, ErrForbidden},
		{403, "nope", ErrForbidden},
		{502, `{"error":"connector_broken","message":"x"}`, "connector_broken"},
		{502, `{"error":"proxy_unreachable","message":"x"}`, "proxy_unreachable"},
		{200, `{}`, ""},
	} {
		answerWith(c.status, c.body)
		resp, _ := get(t, "GET", base+"/coolify/api/v1/x", nil)
		b, err := os.ReadFile(lf)
		var got LastFailure
		_ = json.Unmarshal(b, &got)
		t.Logf("%d %s -> %d, last-failure %q", c.status, strings.TrimSpace(c.body), resp.StatusCode, got.Code)
		if c.want == "" && err == nil {
			t.Errorf("a request that worked left %s", b)
		}
		if c.want != "" && got.Code != c.want {
			t.Errorf("%d %s: recorded %q, want %q", c.status, c.body, got.Code, c.want)
		}
	}
}
