package workspace

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Both messages are Codex 0.172.0's own, shortened. It sends an MCP call for
// approval as an elicitation, and a patch's paths only in the item before it.
func TestCodexAsksForMCPCallsAndNamesTheFilesItEdits(t *testing.T) {
	srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
	defer srv.Close()
	local := srv.fleet.LocalSlug()
	const mcpCall = `{"threadId":"cx","turnId":"t","serverName":"lab","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","persist":["session","always"],"tool_name":"touch","tool_params":{"name":"a"}},"message":"Allow it?","requestedSchema":{"type":"object","properties":{}}}`

	ask := func(access AccessMode, method, params string, answer string) (map[string]any, PendingApproval) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		id := "thr-codex-" + shortRandHex(4)
		srv.runner.mu.Lock()
		srv.runner.managed[threadKey(local, id)] = &ThreadDetail{
			ThreadSummary: ThreadSummary{ID: id, Machine: local, Agent: AgentCodex, AccessMode: access, Status: "working"},
			Turns:         []Turn{{ID: "turn", Streaming: true}},
		}
		srv.runner.mu.Unlock()
		sink := &codexTurnSink{ctx: ctx, runner: srv.runner, machine: local, threadID: id, turnID: "turn", access: access, stepsByID: map[string]ToolStep{}}
		sink.handleNotification("item/started", json.RawMessage(`{"item":{"type":"fileChange","id":"call_1","changes":[{"path":"/x/a.go","kind":{"type":"add"}},{"path":"/x/b.go","kind":{"type":"update","move_path":null}}],"status":"inProgress"}}`))
		done := make(chan map[string]any, 1)
		go func() { done <- sink.handleApprovalRequest("1", method, json.RawMessage(params)) }()
		var card PendingApproval
		if answer != "" {
			for card.ID == "" {
				srv.runner.mu.Lock()
				for _, pa := range srv.runner.toolApprovals {
					if pa.approval.ThreadID == id {
						card = pa.approval
					}
				}
				srv.runner.mu.Unlock()
				if ctx.Err() != nil {
					t.Fatal("no card")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if _, err := srv.runner.ResolveToolApproval(local, card.ID, answer); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case got := <-done:
			return got, card
		case <-ctx.Done():
			t.Fatal("no answer to codex")
			return nil, card
		}
	}

	for _, tc := range []struct {
		access       AccessMode
		answer, want string
	}{
		{AccessFull, "", "accept"},
		{AccessPlan, "", "decline"},
		{AccessSupervised, "deny", "decline"},
		{AccessSupervised, "allow_once", "accept"},
	} {
		got, card := ask(tc.access, "mcpServer/elicitation/request", mcpCall, tc.answer)
		if got["action"] != tc.want {
			t.Errorf("%s %s: %v", tc.access, tc.answer, got)
		}
		if tc.answer != "" && card.ToolName != "mcp__lab__touch" {
			t.Errorf("the card is for %q", card.ToolName)
		}
	}
	if _, card := ask(AccessSupervised, "item/fileChange/requestApproval", `{"itemId":"call_1","reason":null,"grantRoot":null}`, "deny"); card.Command != "edit /x/a.go, /x/b.go" {
		t.Errorf("the card for a patch says %q", card.Command)
	}
}

// A person's own approvals in Codex's config do not skip the question, and
// nothing else of theirs is sent back.
func TestCodexAsksDespiteApprovalsInItsConfig(t *testing.T) {
	var config map[string]any
	if err := json.Unmarshal([]byte(`{"model":"m","mcp_servers":{"plain":{"command":"x"},"my.server":{"command":"y","enabled_tools":["a"],"default_tools_approval_mode":"approve","tools":{"a":{"approval_mode":"approve"},"b":{"approval_mode":null}}}},
		"apps":{"_default":null,"mail":{"enabled":true,"links":{"l":{"default_tools_approval_mode":"writes"}}}},"plugins":{"p@m":{"enabled":true,"mcp_servers":{"s":{"tools":{"c":{"approval_mode":"auto"}}}}}}}`), &config); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(codexAskOverrides(config))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"approvals_reviewer":"user","apps":{"_default":{"default_tools_approval_mode":"prompt"},"mail":{"links":{"l":{"default_tools_approval_mode":"prompt"}}}},` +
		`"mcp_servers":{"my.server":{"default_tools_approval_mode":"prompt","tools":{"a":{"approval_mode":"prompt"}}},"plain":{"default_tools_approval_mode":"prompt"}},` +
		`"plugins":{"p@m":{"mcp_servers":{"s":{"tools":{"c":{"approval_mode":"prompt"}}}}}}}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
