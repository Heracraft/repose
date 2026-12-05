package connproxy

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestProbeTraceEchoesCredential (cr-cn-proxy): the proxy relays any
// method. An upstream that answers TRACE as RFC 9110 §9.3.8 says echoes
// the request it received, the injected credential with it, so the guest
// reads the plaintext token the design keeps out of it. Expected: TRACE
// (and TRACK) refused before the seal is used.
func TestProbeTraceEchoesCredential(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "TRACE" {
			w.Header().Set("Content-Type", "message/http")
			_, _ = io.WriteString(w, "TRACE "+req.URL.Path+" HTTP/1.1\r\nAuthorization: "+req.Header.Get("Authorization")+"\r\n")
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	w := r.do("TRACE", "/r/"+conn1+"/x", r.child(nil), nil)
	if strings.Contains(w.Body.String(), goodTok) {
		t.Fatalf("TRACE through the proxy returned the injected token to the guest: %d %q", w.Code, w.Body.String())
	}
}
