package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/workspace"
)

// goalDaemonStub answers the daemon's goal routes the way the contract says,
// and keeps what it was sent.
type goalDaemonStub struct {
	got    []string
	bodies []string
	refuse string
}

func (d *goalDaemonStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/health" {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "local_machine": "box"})
		return
	}
	body, _ := io.ReadAll(r.Body)
	d.got = append(d.got, r.Method+" "+r.URL.Path)
	d.bodies = append(d.bodies, string(body))
	if d.refuse != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": d.refuse, "code": "goal_refused"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"goal": map[string]any{
		"lead_thread_id": "thr-1",
		"steps":          []map[string]string{{"state": "done"}, {"state": "todo"}},
		"decisions":      []map[string]string{{"what": "w"}},
	}})
}

func TestGoalCommandReachesEachRoute(t *testing.T) {
	stub := &goalDaemonStub{}
	srv := httptest.NewServer(stub)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := runGoal(append([]string{"--addr", addr}, args...), strings.NewReader(stdin), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	const sent = `{"now":"n","steps":[{"title":"a","state":"todo"}]}`
	for _, c := range []struct {
		stdin string
		args  []string
		route string
	}{
		{"", []string{"show", "--thread", "thr-1"}, "GET /api/v1/machines/box/goals/thr-1"},
		{sent, []string{"steps", "--thread", "thr-1"}, "PUT /api/v1/machines/box/goals/thr-1/steps"},
		{"", []string{"decide", "--thread", "thr-1", "--what", "w", "--why", "y"}, "POST /api/v1/machines/box/goals/thr-1/decisions"},
		{"", []string{"finish", "--thread", "thr-1", "--now", "n", "--tested", "t", "--left-out", "l"}, "POST /api/v1/machines/box/goals/thr-1/finish"},
	} {
		code, out, errOut := run(c.stdin, c.args...)
		if code != 0 || errOut != "" || strings.Count(out, "\n") != 1 || stub.got[len(stub.got)-1] != c.route {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q, route %q", c.args, code, out, errOut, stub.got[len(stub.got)-1])
		}
	}
	if stub.bodies[1] != sent {
		t.Fatalf("steps sent %q", stub.bodies[1])
	}
	var decided map[string]string
	if json.Unmarshal([]byte(stub.bodies[2]), &decided) != nil || decided["what"] != "w" || decided["why"] != "y" {
		t.Fatalf("decide sent %q", stub.bodies[2])
	}

	var finished workspace.FinishGoalRequest
	if json.Unmarshal([]byte(stub.bodies[3]), &finished) != nil || finished != (workspace.FinishGoalRequest{Now: "n", Tested: "t", LeftOut: "l"}) {
		t.Fatalf("finish sent %q", stub.bodies[3])
	}

	// A refusal comes back as the daemon's sentence, on stderr, with exit 1.
	stub.refuse = "Step \"a\" is done without proof: add proof."
	if code, out, errOut := run(sent, "steps", "--thread", "thr-1"); code != 1 || out != "" || strings.TrimSpace(errOut) != stub.refuse {
		t.Fatalf("refusal: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, bad := range [][]string{{"steps"}, {"nonsense", "--thread", "thr-1"}, {}} {
		if code, out, errOut := run("", bad...); code != 1 || out != "" || errOut == "" {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", bad, code, out, errOut)
		}
	}
	srv.Close()
	if code, _, errOut := run("", "show", "--thread", "thr-1"); code != 1 || errOut == "" {
		t.Fatalf("no daemon: exit %d, stderr %q", code, errOut)
	}
}
