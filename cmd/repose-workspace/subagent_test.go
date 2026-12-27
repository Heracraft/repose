package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/workspace"
)

func TestRunSubagentClear(t *testing.T) {
	var gotPath string
	var gotReq workspace.SettleSubagentsRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"local_machine": "box"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/settle-subagents"):
			gotPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			_ = json.NewEncoder(w).Encode(workspace.SettleSubagentsResponse{
				Settled:        []string{"sub-1"},
				SkippedWorking: []string{"sub-2"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	t.Setenv("REPOSE_THREAD_ID", "thr-parent")
	t.Setenv("REPOSE_WORKSPACE_SOCKET", "")
	t.Setenv("REPOSE_WORKSPACE_ADDR", addr)

	var out, errBuf bytes.Buffer
	code := runSubagent([]string{"clear", "--all"}, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 {
		t.Fatalf("clear --all failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if gotPath != "/api/v1/machines/box/threads/thr-parent/settle-subagents" || !gotReq.All {
		t.Fatalf("unexpected request: path=%q req=%+v", gotPath, gotReq)
	}
	if !strings.Contains(out.String(), "Cleared 1 subagent (1 still working).") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	gotReq = workspace.SettleSubagentsRequest{}
	code = runSubagent([]string{"clear", "sub-1", "--thread", "thr-other"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("clear single failed: code=%d err=%q", code, errBuf.String())
	}
	if gotPath != "/api/v1/machines/box/threads/thr-other/settle-subagents" || gotReq.ThreadID != "sub-1" || gotReq.All {
		t.Fatalf("unexpected single request: path=%q req=%+v", gotPath, gotReq)
	}
}
