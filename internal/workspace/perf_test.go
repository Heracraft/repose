package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func seedLargeThread(t *testing.T, srv *Server, machine string, turns, stepsPerTurn int) string {
	t.Helper()
	detail, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
		Title: "Heavy performance thread",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	blob := strings.Repeat("line of captured tool output for performance benchmarking\n", 12)
	key := threadKey(machine, detail.ID)
	srv.runner.mu.Lock()
	th := srv.runner.managed[key]
	for i := 0; i < turns; i++ {
		steps := make([]ToolStep, 0, stepsPerTurn)
		for j := 0; j < stepsPerTurn; j++ {
			steps = append(steps, ToolStep{
				ID:     fmt.Sprintf("s-%d-%d", i, j),
				Kind:   "read",
				Label:  fmt.Sprintf("Read file_%d_%d.go", i, j),
				Status: "ok",
				Output: blob,
			})
		}
		th.Turns = append(th.Turns, Turn{
			ID:          fmt.Sprintf("turn-%d", i),
			Index:       i,
			Prompt:      fmt.Sprintf("Inspect batch %d", i),
			AssistantMD: strings.Repeat("Summary paragraph. ", 25),
			Steps:       steps,
			CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		})
	}
	th.TurnCount = len(th.Turns)
	srv.runner.markPersistDirtyLocked(machine, th.ID)
	srv.runner.mu.Unlock()
	srv.runner.FlushPersistence()
	return detail.ID
}

func TestCompactMutationViewDeltaAndSSEPatch(t *testing.T) {
	srv := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      t.TempDir(),
		HomeDir:       t.TempDir(),
		AttachmentDir: t.TempDir(),
		ThreadsDir:    t.TempDir(),
		PrefsPath:     t.TempDir() + "/workspace-prefs.json",
		Demo:          false,
	})
	srv.runner.simulateLocal = true
	t.Cleanup(func() { srv.Close() })
	srv.runner.streamStepDelay = 120 * time.Millisecond

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	machine := srv.fleet.LocalSlug()
	threadID := seedLargeThread(t, srv, machine, 15, 20)

	// Subscribe to SSE broker before mutating.
	evCh, unsub := srv.broker.Subscribe()
	defer unsub()

	// 1. POST /messages?view=delta returns compact O(1) payload (not full history).
	body := `{"text":"Check status","mode":"send"}`
	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/messages?view=delta", ts.URL, machine, threadID),
		strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /messages?view=delta status = %d body = %s", resp.StatusCode, string(raw))
	}
	if len(raw) > 8192 {
		t.Fatalf("compact POST /messages?view=delta returned %d bytes, want < 8192", len(raw))
	}

	var compact CompactMutationResponse
	if err := json.Unmarshal(raw, &compact); err != nil {
		t.Fatalf("unmarshal compact response: %v", err)
	}
	if compact.Summary.ID != threadID || compact.Turn == nil || compact.Turn.Prompt != "Check status" {
		t.Fatalf("unexpected compact response: %+v", compact)
	}
	if compact.Summary.TurnCount != 16 {
		t.Fatalf("compact turn_count = %d, want 16", compact.Summary.TurnCount)
	}

	// Ensure the raw JSON does NOT embed a full "turns" array.
	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err == nil {
		if _, hasThread := rawMap["thread"]; hasThread {
			t.Fatalf("compact response unexpectedly included full thread key")
		}
	}

	// Verify SSE thread.updated used the compact patch envelope (< 8 KB, has "patch", no top-level "turns").
	var gotPatch bool
	deadline := time.After(2 * time.Second)
	for !gotPatch {
		select {
		case ev := <-evCh:
			if ev.Type != "thread.updated" || ev.ThreadID != threadID {
				continue
			}
			b, err := json.Marshal(ev.Payload)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > 8192 {
				t.Fatalf("SSE thread.updated payload was %d bytes (expected compact patch < 8192)", len(b))
			}
			var pm map[string]any
			if err := json.Unmarshal(b, &pm); err != nil {
				t.Fatal(err)
			}
			if _, hasTurns := pm["turns"]; hasTurns {
				t.Fatalf("SSE thread.updated leaked full turns array")
			}
			if _, hasPatch := pm["patch"]; hasPatch {
				gotPatch = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for compact SSE thread.updated patch")
		}
	}

	// 2. Queue a message while turn is running, then delete it with ?view=delta.
	qResp, err := http.Post(
		fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/messages?view=delta", ts.URL, machine, threadID),
		"application/json",
		strings.NewReader(`{"text":"Follow up","mode":"queue"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	qRaw, _ := io.ReadAll(qResp.Body)
	_ = qResp.Body.Close()
	if qResp.StatusCode != http.StatusOK || len(qRaw) > 8192 {
		t.Fatalf("queue POST status=%d len=%d", qResp.StatusCode, len(qRaw))
	}
	var qCompact CompactMutationResponse
	if err := json.Unmarshal(qRaw, &qCompact); err != nil {
		t.Fatal(err)
	}
	if len(qCompact.Queue) != 1 || qCompact.Queue[0].Text != "Follow up" {
		t.Fatalf("unexpected queue: %+v", qCompact.Queue)
	}

	delReq, _ := http.NewRequest(http.MethodDelete,
		fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/queue/%s?view=delta", ts.URL, machine, threadID, qCompact.Queue[0].ID),
		nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delRaw, _ := io.ReadAll(delResp.Body)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK || len(delRaw) > 8192 {
		t.Fatalf("DELETE queue?view=delta status=%d len=%d", delResp.StatusCode, len(delRaw))
	}

	// 3. Cancel active turn with ?view=delta returns compact payload.
	cResp, err := http.Post(
		fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/cancel?view=delta", ts.URL, machine, threadID),
		"application/json",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	cRaw, _ := io.ReadAll(cResp.Body)
	_ = cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK || len(cRaw) > 8192 {
		t.Fatalf("POST cancel?view=delta status=%d len=%d", cResp.StatusCode, len(cRaw))
	}

	// 4. Legacy POST /messages WITHOUT ?view=delta still returns full { thread: { turns: [...] } }.
	legResp, err := http.Post(
		fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/messages", ts.URL, machine, threadID),
		"application/json",
		strings.NewReader(`{"text":"Legacy caller","mode":"send"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	legRaw, _ := io.ReadAll(legResp.Body)
	_ = legResp.Body.Close()
	if legResp.StatusCode != http.StatusOK {
		t.Fatalf("legacy POST /messages status=%d", legResp.StatusCode)
	}
	var legBody struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(legRaw, &legBody); err != nil {
		t.Fatalf("legacy unmarshal: %v", err)
	}
	if len(legBody.Thread.Turns) != 17 {
		t.Fatalf("legacy response turns = %d, want 17", len(legBody.Thread.Turns))
	}

	// Cancel and verify async persistence worker flushes all 17 turns to disk cleanly.
	_, _ = srv.runner.CancelTurn(context.Background(), machine, threadID)
	srv.runner.FlushPersistence()

	if srv.runner.store == nil {
		t.Fatalf("expected runner store to be configured")
	}
	rec, ok := srv.runner.store.LoadThread(threadID, machine)
	if !ok {
		t.Fatalf("LoadThread persisted record missing for %s", threadID)
	}
	if len(rec.Detail.Turns) != 17 {
		t.Fatalf("on-disk turns = %d, want 17", len(rec.Detail.Turns))
	}
}
