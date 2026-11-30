package mcpshim

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	gconnectors "github.com/heracraft/repose/internal/guestd/connectors"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// TestRealGrafanaFailuresReadPlainly (rv-agent P1-1, measured): the real
// pinned mcp-grafana (uvx mcp-grafana==2.2.0) behind the real shim and
// guestd's real 9228 listener, with the far side of vsock answering as the
// proxy would: down, a provider 500, a refusal, a dead token. It needs uv
// with mcp-grafana in its cache and 9228 free, so it runs only with
// REPOSE_REAL_GRAFANA=1.
func TestRealGrafanaFailuresReadPlainly(t *testing.T) {
	if os.Getenv("REPOSE_REAL_GRAFANA") != "1" {
		t.Skip("set REPOSE_REAL_GRAFANA=1 (needs uvx and mcp-grafana==2.2.0 in the uv cache)")
	}
	fastConn(t)
	var mode atomic.Value
	mode.Store("ok")
	var seen atomic.Int64
	proxy := func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		switch mode.Load().(string) {
		case "500":
			w.WriteHeader(500)
			_, _ = io.WriteString(w, "<html>Internal Server Error</html>")
		case "forbidden":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"error":"forbidden","message":"x"}`)
		case "down":
			// hostd's answer while the proxy does not answer.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"error":"proxy_unreachable","message":"x"}`)
		case "broken":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"error":"connector_broken","message":"x"}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"uid":"d1","title":"Fleet","type":"dash-db"}]`)
		}
	}
	dial := func(context.Context) (net.Conn, error) {
		c, s := net.Pipe()
		go func() {
			defer s.Close() //nolint:errcheck // test pipe
			req, err := http.ReadRequest(bufio.NewReader(s))
			if err != nil {
				return
			}
			_, _ = io.ReadAll(req.Body)
			rec := httptest.NewRecorder()
			proxy(rec, req)
			res := rec.Result()
			res.Close = true
			_ = res.Write(s)
		}()
		return c, nil
	}
	root := sysdep.Paths{Root: t.TempDir()}
	g := gconnectors.New(root, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), nil)
	g.Sync = func(context.Context) {}
	g.DialHost = dial
	ln, err := net.Listen("tcp", "127.0.0.1:9228")
	if err != nil {
		t.Skip("9228 is taken here")
	}
	srv := &http.Server{Handler: g}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	if err := g.Write(context.Background(), []*hostdv1.ConnectorDelivery{{Name: "grafana", ConnectorId: "g1", Kind: "grafana", Transport: "local",
		Grant: "live", GrantExpiresUnix: time.Now().Add(time.Hour).Unix(), State: "ok", Sealed: []byte("U0VBTEVE")}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRAFANA_USAGE_STATS", "disabled")
	p := testPaths(t)
	a := startConnShim(t, p, filepath.Join(g.Dir(), "mcp.json"), "http://127.0.0.1:9228", "grafana")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	call := func(id int) string {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search_dashboards","arguments":{"query":"Fleet"}}}`, id))
		for {
			l := a.next()
			if strings.Contains(l, fmt.Sprintf(`"id":%d`, id)) {
				var r struct {
					Result struct {
						Content []struct {
							Text string `json:"text"`
						} `json:"content"`
					} `json:"result"`
				}
				_ = json.Unmarshal([]byte(l), &r)
				if len(r.Result.Content) > 0 {
					return r.Result.Content[0].Text
				}
				return l
			}
		}
	}
	want := map[string]string{
		"ok":        "Fleet",
		"down":      "The connector proxy did not answer.",
		"500":       "answered with an error",
		"forbidden": "refused this request",
		"broken":    "token stopped working",
	}
	for i, m := range []string{"ok", "down", "500", "forbidden", "broken", "ok"} {
		mode.Store(m)
		got := call(100 + i)
		lf, _ := os.ReadFile(filepath.Join(g.Dir(), "grafana", "last-failure"))
		t.Logf("%-9s agent reads: %s (last-failure %s, proxy saw %d)", m, got, lf, seen.Load())
		if !strings.Contains(got, want[m]) || strings.Contains(got, "GrafanaHTTPAPI") || strings.Contains(got, "status 5") {
			t.Errorf("%s: %q, want %q", m, got, want[m])
		}
	}
}
