package notify_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/notify"
)

type recordURL struct{ got []string }

func (r *recordURL) RoundTrip(req *http.Request) (*http.Response, error) {
	r.got = append(r.got, req.URL.String())
	return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}, nil
}

// Day-2 review of I-2040: the api refuses an http:// ntfy URL when it is
// saved, but an account that saved one before kept getting notices in the
// clear. To ntfy.sh, which serves https on the same path, the sender now
// posts over https; a self-hosted http:// server still gets its notices,
// since moving it could drop every one.
func TestNtfySendsToNtfyShOverHTTPS(t *testing.T) {
	rec := &recordURL{}
	n := &notify.Ntfy{HTTP: &http.Client{Transport: rec}}
	for _, u := range []string{"http://ntfy.sh/x", "http://ntfy.example/topic"} {
		if err := n.Send(context.Background(), notify.Message{Kind: "completed", NtfyURL: u, Dashboard: "https://d"}); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if len(rec.got) != 2 || !strings.HasPrefix(rec.got[0], "https://ntfy.sh/") || !strings.HasPrefix(rec.got[1], "http://ntfy.example/") {
		t.Fatalf("posted to %v", rec.got)
	}
}
