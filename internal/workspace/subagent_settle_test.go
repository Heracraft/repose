package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSettleSubagentsAndRecursiveCascade(t *testing.T) {
	ctx := context.Background()
	srv := NewServer(Config{Mode: "local", RepoRoot: t.TempDir()})
	local := srv.fleet.LocalSlug()

	parent, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Title: "Parent",
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	doneChild, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Title:          "Done child",
		Agent:          AgentClaude,
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "researcher",
	})
	if err != nil {
		t.Fatalf("create doneChild: %v", err)
	}
	grandChild, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Title:          "Grandchild",
		Agent:          AgentClaude,
		ParentThreadID: doneChild.ID,
		IsSubagent:     true,
		SubagentRole:   "reviewer",
	})
	if err != nil {
		t.Fatalf("create grandChild: %v", err)
	}
	workingChild, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Title:          "Working child",
		Agent:          AgentClaude,
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "builder",
	})
	if err != nil {
		t.Fatalf("create workingChild: %v", err)
	}

	// Mark workingChild as actively working.
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, workingChild.ID)].Status = "working"
	srv.runner.mu.Unlock()

	// Refuses to settle a working subagent directly.
	body, _ := json.Marshal(SettleSubagentsRequest{ThreadID: "ws-" + workingChild.ID})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/"+parent.ID+"/settle-subagents", bytes.NewReader(body))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for working subagent, got %d: %s", rec.Code, rec.Body.String())
	}

	// Settle all idle descendants via HTTP route: settles doneChild + grandChild, skips workingChild.
	body, _ = json.Marshal(SettleSubagentsRequest{All: true})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/"+parent.ID+"/settle-subagents", bytes.NewReader(body))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("settle-subagents --all: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp SettleSubagentsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.SkippedWorking) != 1 || resp.SkippedWorking[0] != workingChild.ID {
		t.Fatalf("expected workingChild skipped, got %+v", resp)
	}
	gotDone, _ := srv.runner.GetThread(ctx, local, doneChild.ID)
	gotGrand, _ := srv.runner.GetThread(ctx, local, grandChild.ID)
	gotWorking, _ := srv.runner.GetThread(ctx, local, workingChild.ID)
	if !gotDone.Settled || !gotGrand.Settled || gotWorking.Settled {
		t.Fatalf("unexpected settled state: done=%v grand=%v working=%v", gotDone.Settled, gotGrand.Settled, gotWorking.Settled)
	}

	// Verify parent UpdateThread cascade also settles persisted-only (unloaded) idle subagents.
	unloadedChild, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Title:          "Persisted child",
		Agent:          AgentClaude,
		ParentThreadID: parent.ID,
		IsSubagent:     true,
	})
	if err != nil {
		t.Fatalf("create unloadedChild: %v", err)
	}
	srv.runner.mu.Lock()
	srv.runner.persistedIndex[threadKey(local, unloadedChild.ID)] = unloadedChild.ThreadSummary
	srv.runner.mu.Unlock()

	settledTrue := true
	if _, err := srv.runner.UpdateThread(ctx, local, parent.ID, UpdateThreadRequest{Settled: &settledTrue}); err != nil {
		t.Fatalf("settle parent: %v", err)
	}
	gotUnloaded, err := srv.runner.GetThread(ctx, local, unloadedChild.ID)
	if err != nil || !gotUnloaded.Settled {
		t.Fatalf("expected unloadedChild settled via parent cascade, got settled=%v err=%v", gotUnloaded.Settled, err)
	}
}
