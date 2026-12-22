package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/relaymcp"
)

func TestBatchThreadsSettleReopenDeleteAndPartialFailures(t *testing.T) {
	storeDir := t.TempDir()
	srv := NewServer(Config{
		Mode:          "dev",
		HomeDir:       t.TempDir(),
		ThreadsDir:    storeDir,
		NoGuestdRelay: true,
	})
	ctx := context.Background()
	local := srv.fleet.LocalSlug()

	t1, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Title: "One", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Title: "Two", Agent: AgentAgy})
	if err != nil {
		t.Fatal(err)
	}
	t3, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Title: "Three", Agent: AgentCodex})
	if err != nil {
		t.Fatal(err)
	}

	callBatch := func(action string, ids []string) (*httptest.ResponseRecorder, BatchThreadsResponse) {
		body, _ := json.Marshal(BatchThreadsRequest{Action: action, ThreadIDs: ids})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/batch", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var out BatchThreadsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}

	// 1. Batch settle with duplicate ID and one nonexistent ID.
	rec, res := callBatch("settle", []string{t1.ID, t1.ID, t2.ID, "thr-missing1234"})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch settle status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(res.Succeeded) != 2 || len(res.Failed) != 1 || res.Failed[0].ID != "thr-missing1234" {
		t.Fatalf("unexpected settle response: %+v", res)
	}
	got1, _ := srv.runner.GetThread(ctx, local, t1.ID)
	got2, _ := srv.runner.GetThread(ctx, local, t2.ID)
	got3, _ := srv.runner.GetThread(ctx, local, t3.ID)
	if !got1.Settled || !got2.Settled || got3.Settled {
		t.Fatalf("settled mismatch: t1=%v t2=%v t3=%v", got1.Settled, got2.Settled, got3.Settled)
	}

	// 2. Batch reopen.
	rec, res = callBatch("reopen", []string{t1.ID, t2.ID})
	if rec.Code != http.StatusOK || len(res.Succeeded) != 2 || len(res.Failed) != 0 {
		t.Fatalf("unexpected reopen status=%d res=%+v", rec.Code, res)
	}
	got1, _ = srv.runner.GetThread(ctx, local, t1.ID)
	if got1.Settled || got1.Bucket != BucketReady {
		t.Fatalf("expected t1 reopened to ready, got settled=%v bucket=%s", got1.Settled, got1.Bucket)
	}

	// 3. Batch delete removes threads from memory and index.
	rec, res = callBatch("delete", []string{t1.ID, t3.ID})
	if rec.Code != http.StatusOK || len(res.Succeeded) != 2 || len(res.Failed) != 0 {
		t.Fatalf("unexpected delete status=%d res=%+v", rec.Code, res)
	}
	if _, err := srv.runner.GetThread(ctx, local, t1.ID); err == nil {
		t.Fatalf("expected t1 deleted")
	}
	if _, err := srv.runner.GetThread(ctx, local, t2.ID); err != nil {
		t.Fatalf("expected t2 to remain, got %v", err)
	}
	if _, err := srv.runner.GetThread(ctx, local, t3.ID); err == nil {
		t.Fatalf("expected t3 deleted")
	}

	// 4. Validation errors return 400.
	rec, _ = callBatch("bogus", []string{t2.ID})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid action, got %d", rec.Code)
	}
	rec, _ = callBatch("delete", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty thread_ids, got %d", rec.Code)
	}
}

func TestRelayBridgeSpawnWithManyHumanThreadsFilteredListAndBatchDelete(t *testing.T) {
	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	rl := relay.New(relay.Config{
		Source:                  stubRelaySource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: tmp,
		VerifyWorkspaceCaller:   func(int) bool { return true },
		Log:                     logger,
	})
	hs := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, logger)
	hs.SetRelay(rl)
	if err := hs.Listen(); err != nil {
		t.Fatalf("hooks.Listen: %v", err)
	}
	go func() { _ = hs.Serve() }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Close(shutCtx)
	}()

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go rl.Run(runCtx)

	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		ThreadsDir:        filepath.Join(tmp, "threads"),
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
		Logger:            logger,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 5 * time.Millisecond
	defer srv.Close()

	srv.relayBridge.testDaemonPIDs = []relay.WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}}
	srv.relayBridge.Start(runCtx)
	localSlug := srv.fleet.LocalSlug()

	// Create 40 manual human threads (exceeding the old 32 active-thread brick).
	lead, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{Title: "Lead", Agent: AgentAgy})
	if err != nil {
		t.Fatal(err)
	}
	humanIDs := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		th, cerr := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
			Title: fmt.Sprintf("Human note %02d", i),
			Agent: AgentAgy,
		})
		if cerr != nil {
			t.Fatal(cerr)
		}
		humanIDs = append(humanIDs, th.ID)
	}

	tokLead := srv.relayBridge.EnsureTokenSynced(runCtx, lead.ID)
	srv.relayBridge.SyncNow(runCtx)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	mcpSrv := &relaymcp.Server{Socket: hooksSock, Version: "test", Token: tokLead}
	go func() { _ = mcpSrv.Serve(inR, outW); _ = outW.Close() }()
	defer func() { _ = inW.Close() }()
	rd := bufio.NewReader(outR)

	callMCP := func(id int, tool string, args map[string]any) (string, bool) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "tools/call",
			"params":  map[string]any{"name": tool, "arguments": args},
		})
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		line, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var resp map[string]any
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		res, _ := resp["result"].(map[string]any)
		content, _ := res["content"].([]any)
		item, _ := content[0].(map[string]any)
		txt, _ := item["text"].(string)
		isErr, _ := res["isError"].(bool)
		return txt, isErr
	}

	// 1. delegate_task succeeds despite 41 manual human open threads.
	spawnTxt, spawnErr := callMCP(1, "delegate_task", map[string]any{"title": "Helper Worker", "top_level": true})
	if spawnErr {
		t.Fatalf("expected delegate_task to succeed with 41 human threads, got error: %s", spawnTxt)
	}
	var spawned relay.SpawnResult
	if err := json.Unmarshal([]byte(spawnTxt), &spawned); err != nil || spawned.ThreadID == "" {
		t.Fatalf("bad spawn result: %s (%v)", spawnTxt, err)
	}

	// 2. Default agents_list stays concise (<= 16 entries) with total=42 and omitted>0.
	listTxt, listErr := callMCP(2, "agents_list", map[string]any{})
	if listErr {
		t.Fatalf("agents_list failed: %s", listTxt)
	}
	var listRes relay.ListResult
	if err := json.Unmarshal([]byte(listTxt), &listRes); err != nil {
		t.Fatalf("decode agents_list: %v (%s)", err, listTxt)
	}
	if listRes.Total != 42 || len(listRes.Agents) != relay.ListActiveDefaultLimit || listRes.Omitted != 42-relay.ListActiveDefaultLimit {
		t.Fatalf("unexpected default agents_list: total=%d len=%d omitted=%d", listRes.Total, len(listRes.Agents), listRes.Omitted)
	}
	if !listRes.Agents[0].Self {
		t.Fatalf("expected self first in agents_list, got %+v", listRes.Agents[0])
	}

	// 3. scope=spawned returns only self + the freshly spawned helper.
	spTxt, spErr := callMCP(3, "agents_list", map[string]any{"scope": "spawned"})
	if spErr {
		t.Fatalf("agents_list spawned failed: %s", spTxt)
	}
	var spRes relay.ListResult
	if err := json.Unmarshal([]byte(spTxt), &spRes); err != nil {
		t.Fatalf("decode spawned list: %v", err)
	}
	if len(spRes.Agents) != 2 || spRes.Agents[1].ThreadID != spawned.ThreadID {
		t.Fatalf("expected self + spawned helper, got %+v", spRes.Agents)
	}

	// 4. Batch delete 10 human threads via HTTP and verify relay total drops by 10.
	batchBody, _ := json.Marshal(BatchThreadsRequest{Action: "delete", ThreadIDs: humanIDs[:10]})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+localSlug+"/threads/batch", bytes.NewReader(batchBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch delete status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.relayBridge.SyncNow(runCtx)

	afterTxt, afterErr := callMCP(4, "agents_list", map[string]any{"scope": "all"})
	if afterErr {
		t.Fatalf("agents_list after batch delete failed: %s", afterTxt)
	}
	var afterRes relay.ListResult
	if err := json.Unmarshal([]byte(afterTxt), &afterRes); err != nil {
		t.Fatalf("decode after list: %v", err)
	}
	if afterRes.Total != 32 {
		t.Fatalf("expected total=32 after deleting 10 of 42 threads, got %d", afterRes.Total)
	}
}

// A batch settle or delete takes a parent's subagents with it, as the
// one-thread paths do (DECISIONS I-2632, I-2645).
func TestBatchThreadsTakeSubagentsAlong(t *testing.T) {
	srv := NewServer(Config{Mode: "dev", HomeDir: t.TempDir(), ThreadsDir: t.TempDir(), NoGuestdRelay: true})
	defer srv.Close()
	ctx := context.Background()
	local := srv.fleet.LocalSlug()
	parent, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Title: "Parent", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	child, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Title: "Child", Agent: AgentClaude, ParentThreadID: parent.ID, IsSubagent: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.runner.BatchThreads(ctx, local, BatchThreadsRequest{Action: "settle", ThreadIDs: []string{parent.ID}}); err != nil {
		t.Fatal(err)
	}
	if got, err := srv.runner.GetThread(ctx, local, child.ID); err != nil || !got.Settled {
		t.Fatalf("subagent after batch settle: settled=%v err=%v", got.Settled, err)
	}
	if _, err := srv.runner.BatchThreads(ctx, local, BatchThreadsRequest{Action: "delete", ThreadIDs: []string{parent.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.runner.GetThread(ctx, local, child.ID); err == nil {
		t.Fatal("subagent still there after its parent was deleted in a batch")
	}
}
