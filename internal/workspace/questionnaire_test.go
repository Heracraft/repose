package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseAndBuildACPElicitation(t *testing.T) {
	// Exact wire payload captured from agy v1.5.20 `ask_question`, extended with
	// q10 (lexicographic vs numeric ordering) and "(Recommended)" badges.
	raw := json.RawMessage(`{
		"sessionId": "sess-1",
		"toolCallId": "tc-1",
		"mode": "form",
		"message": "The agent has 3 questions.",
		"requestedSchema": {
			"type": "object",
			"required": ["q1", "q2"],
			"properties": {
				"q10": {
					"type": "boolean",
					"title": "Enable telemetry?"
				},
				"q1": {
					"type": "string",
					"title": "Pick a color:",
					"oneOf": [
						{"const": "1", "title": "Red (Recommended)", "description": "Warm primary"},
						{"const": "2", "title": "Blue", "description": "Cool primary"}
					]
				},
				"q1_other": {
					"type": "string",
					"title": "Other",
					"description": "Optional free-form answer to: Pick a color:"
				},
				"q2": {
					"type": "array",
					"title": "Pick fruits:",
					"items": {
						"anyOf": [
							{"const": "1", "title": "Apple"},
							{"const": "2", "title": "(Recommended) Banana"}
						]
					}
				},
				"q2_other": {
					"type": "string",
					"title": "Other",
					"description": "Optional free-form answer to: Pick fruits:"
				}
			}
		}
	}`)

	parsed, err := parseACPElicitationRequest(raw)
	if err != nil {
		t.Fatalf("parseACPElicitationRequest failed: %v", err)
	}
	if len(parsed.Questions) != 3 {
		t.Fatalf("expected 3 questions, got %d: %+v", len(parsed.Questions), parsed.Questions)
	}
	// Numeric q1 < q2 < q10 order must hold even though q10 appeared first in JSON.
	if parsed.Questions[0].ID != "q1" || parsed.Questions[1].ID != "q2" || parsed.Questions[2].ID != "q10" {
		t.Fatalf("expected natural numeric order [q1 q2 q10], got [%s %s %s]",
			parsed.Questions[0].ID, parsed.Questions[1].ID, parsed.Questions[2].ID)
	}
	q1 := parsed.Questions[0]
	if q1.MultiSelect || !q1.AllowOther || !q1.Required {
		t.Fatalf("unexpected q1 flags: %+v", q1)
	}
	if len(q1.Options) != 2 || q1.Options[0].Value != "1" || q1.Options[0].Label != "Red" || !q1.Options[0].Recommended || q1.Options[0].Description != "Warm primary" {
		t.Fatalf("unexpected q1 options: %+v", q1.Options)
	}
	q2 := parsed.Questions[1]
	if !q2.MultiSelect || !q2.AllowOther || !q2.Required {
		t.Fatalf("unexpected q2 flags: %+v", q2)
	}
	if len(q2.Options) != 2 || q2.Options[1].Label != "Banana" || !q2.Options[1].Recommended {
		t.Fatalf("unexpected q2 options: %+v", q2.Options)
	}
	q10 := parsed.Questions[2]
	if q10.MultiSelect || len(q10.Options) != 2 || q10.Options[0].Value != "true" || q10.Options[1].Value != "false" {
		t.Fatalf("unexpected boolean q10: %+v", q10)
	}

	answers := map[string]QuestionAnswer{
		"q1":  {OtherText: "Emerald"},
		"q2":  {Selected: []string{"1"}, OtherText: "Mango"},
		"q10": {Selected: []string{"true"}},
	}
	res := buildACPElicitationResult(parsed, answers, false)
	if res["action"] != "accept" {
		t.Fatalf("expected action=accept, got %+v", res)
	}
	content, ok := res["content"].(map[string]any)
	if !ok {
		t.Fatalf("expected content map, got %#v", res["content"])
	}
	if content["q1_other"] != "Emerald" {
		t.Fatalf("expected q1_other=Emerald, got %#v", content["q1_other"])
	}
	if _, hasQ1 := content["q1"]; hasQ1 {
		t.Fatalf("expected q1 to be omitted when only q1_other was provided, got %#v", content["q1"])
	}
	if !reflect.DeepEqual(content["q2"], []string{"1"}) || content["q2_other"] != "Mango" {
		t.Fatalf("unexpected q2 content: %#v", content)
	}
	if content["q10"] != true {
		t.Fatalf("expected q10=true, got %#v", content["q10"])
	}

	cancelRes := buildACPElicitationResult(parsed, nil, true)
	if cancelRes["action"] != "cancel" {
		t.Fatalf("expected cancel action, got %+v", cancelRes)
	}

	// Non-form mode (e.g., url) must fail parse so handleElicitationRequest replies decline.
	if _, err := parseACPElicitationRequest(json.RawMessage(`{"mode":"url","url":"https://example.com"}`)); err == nil {
		t.Fatal("expected non-form mode to return error")
	}
}

func TestParseAndBuildClaudeAskUserQuestion(t *testing.T) {
	rawInput := json.RawMessage(`{
		"questions": [
			{
				"header": "Database",
				"question": "Which database should we target?",
				"multiSelect": false,
				"options": [
					{"label": "Postgres (Recommended)", "description": "Primary relational store"},
					{"label": "SQLite", "description": "Embedded file store"}
				]
			},
			{
				"header": "Features",
				"question": "Which extras should we include?",
				"multiSelect": true,
				"options": [
					{"label": "Metrics", "description": "Prometheus counters"},
					{"label": "Tracing", "description": "OTel spans"}
				]
			}
		]
	}`)

	items, err := parseClaudeAskUserQuestion(rawInput)
	if err != nil {
		t.Fatalf("parseClaudeAskUserQuestion failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].Header != "Database" || items[0].MultiSelect || !items[0].AllowOther || !items[0].Options[0].Recommended || items[0].Options[0].Label != "Postgres" {
		t.Fatalf("unexpected item[0]: %+v", items[0])
	}
	if !items[1].MultiSelect {
		t.Fatalf("expected item[1] multi_select=true: %+v", items[1])
	}

	answers := map[string]QuestionAnswer{
		"q1": {Selected: []string{"Postgres (Recommended)"}},
		"q2": {Selected: []string{"Metrics"}, OtherText: "Audit log"},
	}
	rawResp := buildClaudeAskUserQuestionResponse("req-42", rawInput, items, answers, false)
	var decoded struct {
		Type     string `json:"type"`
		Response struct {
			Subtype   string `json:"subtype"`
			RequestID string `json:"request_id"`
			Response  struct {
				Behavior     string `json:"behavior"`
				UpdatedInput struct {
					Questions []any             `json:"questions"`
					Answers   map[string]string `json:"answers"`
				} `json:"updatedInput"`
			} `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(rawResp, &decoded); err != nil {
		t.Fatalf("unmarshal claude response: %v", err)
	}
	if decoded.Response.RequestID != "req-42" || decoded.Response.Response.Behavior != "allow" {
		t.Fatalf("unexpected claude envelope: %+v", decoded)
	}
	if len(decoded.Response.Response.UpdatedInput.Questions) != 2 {
		t.Fatalf("expected original questions preserved in updatedInput, got %+v", decoded.Response.Response.UpdatedInput.Questions)
	}
	gotAns := decoded.Response.Response.UpdatedInput.Answers
	if gotAns["Which database should we target?"] != "Postgres (Recommended)" {
		t.Fatalf("unexpected q1 answer: %q", gotAns["Which database should we target?"])
	}
	if gotAns["Which extras should we include?"] != "Metrics, Audit log" {
		t.Fatalf("unexpected q2 answer: %q", gotAns["Which extras should we include?"])
	}

	// Cancel must emit behavior=deny.
	rawCancel := buildClaudeAskUserQuestionResponse("req-42", rawInput, items, nil, true)
	if !strings.Contains(string(rawCancel), `"behavior":"deny"`) {
		t.Fatalf("expected deny on cancel, got %s", string(rawCancel))
	}
}

func TestParseAndBuildCodexUserInput(t *testing.T) {
	raw := json.RawMessage(`{
		"threadId": "codex-thr-1",
		"turnId": "codex-turn-1",
		"itemId": "codex-item-1",
		"questions": [
			{
				"id": "deploy_env",
				"header": "Environment",
				"question": "Where should we deploy?",
				"isOther": true,
				"options": [
					{"label": "Staging (Recommended)", "description": "Safe verification env"},
					{"label": "Production", "description": "Live traffic"}
				]
			},
			{
				"id": "checks",
				"question": "Which checks?",
				"multiSelect": true,
				"isOther": false,
				"options": [
					{"label": "Smoke"},
					{"label": "Load"}
				]
			}
		]
	}`)

	parsed, err := parseCodexUserInputRequest(raw)
	if err != nil {
		t.Fatalf("parseCodexUserInputRequest failed: %v", err)
	}
	if len(parsed.Questions) != 2 || parsed.Questions[0].ID != "deploy_env" || !parsed.Questions[0].AllowOther || parsed.Questions[1].AllowOther || !parsed.Questions[1].MultiSelect {
		t.Fatalf("unexpected parsed codex questions: %+v", parsed.Questions)
	}

	answers := map[string]QuestionAnswer{
		"deploy_env": {Selected: []string{"Staging (Recommended)"}},
		"checks":     {Selected: []string{"Smoke", "Load"}},
	}
	resp := buildCodexUserInputResponse(parsed.Questions, answers, false)
	ansMap, ok := resp["answers"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected answers shape: %#v", resp)
	}
	envAns, _ := ansMap["deploy_env"].(map[string]any)
	if !reflect.DeepEqual(envAns["answers"], []string{"Staging (Recommended)"}) {
		t.Fatalf("unexpected deploy_env answer: %#v", envAns)
	}
	checksAns, _ := ansMap["checks"].(map[string]any)
	if !reflect.DeepEqual(checksAns["answers"], []string{"Smoke", "Load"}) {
		t.Fatalf("unexpected checks answer: %#v", checksAns)
	}
}

func TestNormalizeAndValidateQuestionnaireAnswers(t *testing.T) {
	questions := []QuestionItem{
		{
			ID:         "q1",
			Question:   "Pick one",
			AllowOther: false,
			Required:   true,
			Options: []QuestionOption{
				{Value: "1", Label: "Alpha"},
				{Value: "2", Label: "Beta"},
			},
		},
		{
			ID:          "q2",
			Question:    "Pick many",
			MultiSelect: true,
			AllowOther:  true,
			Required:    false,
			Options: []QuestionOption{
				{Value: "a", Label: "A"},
				{Value: "b", Label: "B"},
			},
		},
	}

	// Missing required q1 fails.
	if _, err := normalizeAndValidateQuestionnaireAnswers(questions, map[string]QuestionAnswer{}); err == nil {
		t.Fatal("expected error when required q1 is unanswered")
	}

	// Invalid option value fails.
	if _, err := normalizeAndValidateQuestionnaireAnswers(questions, map[string]QuestionAnswer{
		"q1": {Selected: []string{"does-not-exist"}},
	}); err == nil {
		t.Fatal("expected error for unknown option value")
	}

	// Single-select with multiple selections fails.
	if _, err := normalizeAndValidateQuestionnaireAnswers(questions, map[string]QuestionAnswer{
		"q1": {Selected: []string{"1", "2"}},
	}); err == nil {
		t.Fatal("expected error for multiple selections on single-select question")
	}

	// Other text when AllowOther is false fails.
	if _, err := normalizeAndValidateQuestionnaireAnswers(questions, map[string]QuestionAnswer{
		"q1": {OtherText: "Custom"},
	}); err == nil {
		t.Fatal("expected error when other_text is given on allow_other=false")
	}

	// Valid answer normalizes duplicates and trims whitespace.
	norm, err := normalizeAndValidateQuestionnaireAnswers(questions, map[string]QuestionAnswer{
		"q1": {Selected: []string{"1"}},
		"q2": {Selected: []string{"a", "a", "b"}, OtherText: "  extra note  "},
	})
	if err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if !reflect.DeepEqual(norm["q1"].Selected, []string{"1"}) {
		t.Fatalf("unexpected q1: %+v", norm["q1"])
	}
	if !reflect.DeepEqual(norm["q2"].Selected, []string{"a", "b"}) || norm["q2"].OtherText != "extra note" {
		t.Fatalf("unexpected q2: %+v", norm["q2"])
	}
	summary := formatQuestionnaireSummary(questions, norm)
	if !strings.Contains(summary, "Alpha") || !strings.Contains(summary, "A, B, extra note") {
		t.Fatalf("unexpected summary: %q", summary)
	}
}

func TestQuestionnaireEndToEndACPRoundtripAndDay2Invariants(t *testing.T) {
	binDir := t.TempDir()
	workDir := t.TempDir()
	homeDir := t.TempDir()
	capsLog := filepath.Join(t.TempDir(), "init.json")
	replyLog := filepath.Join(t.TempDir(), "elicitation-reply.json")

	// Fake `agy` ACP stdio server that checks clientCapabilities.elicitation.form,
	// sends a 2-question elicitation/create request, verifies the structured answer,
	// and completes the turn cleanly.
	fakeAgy := filepath.Join(binDir, "agy")
	script := `#!/usr/bin/env python3
import json, sys

caps_log = ` + jsonQuote(capsLog) + `
reply_log = ` + jsonQuote(replyLog) + `

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    method = msg.get("method")
    req_id = msg.get("id")
    if method == "initialize":
        with open(caps_log, "w") as f:
            json.dump(msg.get("params", {}), f)
        send({"jsonrpc": "2.0", "id": req_id, "result": {"protocolVersion": 1, "agentCapabilities": {"loadSession": True}}})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"sessionId": "acp-sess-q1", "configOptions": []}})
    elif method == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"configOptions": []}})
    elif method == "session/prompt":
        # Ask a 2-question structured form mid-turn.
        send({
            "jsonrpc": "2.0",
            "id": "elic-1",
            "method": "elicitation/create",
            "params": {
                "sessionId": "acp-sess-q1",
                "toolCallId": "tc-ask-1",
                "mode": "form",
                "message": "The agent has 2 questions.",
                "requestedSchema": {
                    "type": "object",
                    "required": ["q1"],
                    "properties": {
                        "q1": {
                            "type": "string",
                            "title": "Pick a color:",
                            "oneOf": [
                                {"const": "1", "title": "Red (Recommended)"},
                                {"const": "2", "title": "Blue"}
                            ]
                        },
                        "q1_other": {"type": "string", "title": "Other"},
                        "q2": {
                            "type": "array",
                            "title": "Pick fruits:",
                            "items": {
                                "anyOf": [
                                    {"const": "1", "title": "Apple"},
                                    {"const": "2", "title": "Banana"}
                                ]
                            }
                        },
                        "q2_other": {"type": "string", "title": "Other"}
                    }
                }
            }
        })
        # Wait for elicitation response without blocking other requests.
        while True:
            resp_line = sys.stdin.readline()
            if not resp_line:
                sys.exit(0)
            resp = json.loads(resp_line)
            if resp.get("id") == "elic-1":
                with open(reply_log, "w") as f:
                    json.dump(resp.get("result", {}), f)
                res = resp.get("result", {})
                if res.get("action") == "accept":
                    c = res.get("content", {})
                    text = f"Got q1={c.get('q1','')} q1_other={c.get('q1_other','')} q2={c.get('q2',[])} q2_other={c.get('q2_other','')}"
                    send({
                        "jsonrpc": "2.0",
                        "method": "session/update",
                        "params": {
                            "sessionId": "acp-sess-q1",
                            "update": {
                                "sessionUpdate": "agent_message_chunk",
                                "content": {"type": "text", "text": text}
                            }
                        }
                    })
                send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
                break
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("HOME", homeDir)

	srv := NewServer(Config{
		RepoRoot: workDir,
		HomeDir:  homeDir,
	})
	defer srv.Close()
	ctx := context.Background()
	local := srv.fleet.LocalSlug()

	// Create a YOLO thread (AccessFull) — questionnaires MUST NOT be auto-approved in YOLO!
	td, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Agent:      AgentAgy,
		Model:      "gemini-4-carbon",
		AccessMode: AccessFull,
		Prompt:     "Ask me two questions",
	})
	if err != nil {
		t.Fatalf("CreateThread failed: %v", err)
	}

	// Wait until the questionnaire approval appears on GET /threads, GET /governance, and GET /fleet.
	var pending PendingApproval
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := srv.runner.GetThread(ctx, local, td.ID)
		if err == nil {
			for _, a := range cur.PendingApprovals {
				if a.Kind == "questionnaire" && a.Status == "pending" {
					pending = a
					break
				}
			}
		}
		if pending.ID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pending.ID == "" {
		t.Fatal("timed out waiting for pending questionnaire in YOLO mode")
	}
	if len(pending.Questions) != 2 {
		t.Fatalf("expected 2 questions on pending approval, got %+v", pending.Questions)
	}

	// Verify initialize advertised elicitation.form capability.
	initRaw, err := os.ReadFile(capsLog)
	if err != nil {
		t.Fatalf("read init log: %v", err)
	}
	if !strings.Contains(string(initRaw), `"elicitation"`) || !strings.Contains(string(initRaw), `"form"`) {
		t.Fatalf("expected initialize to advertise elicitation.form, got %s", string(initRaw))
	}

	// Verify GET /api/v1/machines/{m}/governance includes the pending questionnaire.
	govReq := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+local+"/governance", nil)
	govRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(govRec, govReq)
	if govRec.Code != http.StatusOK {
		t.Fatalf("GET governance status=%d body=%s", govRec.Code, govRec.Body.String())
	}
	var gov MachineGovernance
	if err := json.Unmarshal(govRec.Body.Bytes(), &gov); err != nil {
		t.Fatalf("decode governance: %v", err)
	}
	foundInGov := false
	for _, a := range gov.PendingApprovals {
		if a.ID == pending.ID && a.Kind == "questionnaire" && len(a.Questions) == 2 {
			foundInGov = true
		}
	}
	if !foundInGov {
		t.Fatalf("expected questionnaire in GET /governance, got %+v", gov.PendingApprovals)
	}

	// Verify invalid submission (missing required q1) returns 400 and keeps questionnaire pending.
	badBody := `{"decision":"submit","answers":{"q2":{"selected":["1"]}}}`
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/approvals/"+pending.ID, strings.NewReader(badBody))
	badRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on missing required answer, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// Submit valid answers via HTTP API.
	goodBody := `{"decision":"submit","answers":{"q1":{"other_text":"Emerald"},"q2":{"selected":["1"],"other_text":"Mango"}}}`
	goodReq := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/approvals/"+pending.ID, strings.NewReader(goodBody))
	goodRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on submit, got %d: %s", goodRec.Code, goodRec.Body.String())
	}
	var decResp ApprovalDecisionResponse
	if err := json.Unmarshal(goodRec.Body.Bytes(), &decResp); err != nil {
		t.Fatalf("decode decision response: %v", err)
	}
	if decResp.Approval.Status != "granted" || decResp.Approval.Answers["q1"].OtherText != "Emerald" {
		t.Fatalf("unexpected settled approval: %+v", decResp.Approval)
	}

	// Rapid double-submit on the same approval MUST return 409 Conflict with the settled approval.
	dupReq := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/approvals/"+pending.ID, strings.NewReader(goodBody))
	dupRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on duplicate submit, got %d: %s", dupRec.Code, dupRec.Body.String())
	}
	var dupResp struct {
		Error    string          `json:"error"`
		Approval PendingApproval `json:"approval"`
	}
	if err := json.Unmarshal(dupRec.Body.Bytes(), &dupResp); err != nil {
		t.Fatalf("decode 409 body: %v", err)
	}
	if dupResp.Approval.ID != pending.ID || dupResp.Approval.Status != "granted" {
		t.Fatalf("expected settled approval in 409 response, got %+v", dupResp)
	}

	// Wait for turn to finish and verify the fake agy received the exact structured reply and echoed it.
	var final ThreadDetail
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := srv.runner.GetThread(ctx, local, td.ID)
		if err == nil && cur.Status == "idle" && len(cur.Turns) > 0 && !cur.Turns[0].Streaming {
			final = cur
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if final.ID == "" {
		t.Fatal("timed out waiting for ACP turn to finish after questionnaire submission")
	}
	if !strings.Contains(final.Turns[0].AssistantMD, "q1_other=Emerald") || !strings.Contains(final.Turns[0].AssistantMD, "q2_other=Mango") {
		t.Fatalf("expected assistant reply to reflect structured answers, got: %q", final.Turns[0].AssistantMD)
	}
	if final.Turns[0].Approval == nil || final.Turns[0].Approval.Status != "granted" || len(final.Turns[0].Approval.Answers) != 2 {
		t.Fatalf("expected turn approval to retain structured answered state, got: %+v", final.Turns[0].Approval)
	}

	replyRaw, err := os.ReadFile(replyLog)
	if err != nil {
		t.Fatalf("read reply log: %v", err)
	}
	if !strings.Contains(string(replyRaw), `"action": "accept"`) && !strings.Contains(string(replyRaw), `"action":"accept"`) {
		t.Fatalf("expected accept elicitation reply, got %s", string(replyRaw))
	}
}

func TestQuestionnaireClaudeNeverAutoApprovedByYoloAndStopsCleanly(t *testing.T) {
	binDir := t.TempDir()
	workDir := t.TempDir()
	homeDir := t.TempDir()

	// Fake `claude` CLI emitting AskUserQuestion via control_request.
	fakeClaude := filepath.Join(binDir, "claude")
	script := `#!/usr/bin/env python3
import json, sys

# Read initial user message
_ = sys.stdin.readline()

# Emit AskUserQuestion control_request
sys.stdout.write(json.dumps({
    "type": "control_request",
    "request_id": "cr-ask-1",
    "request": {
        "subtype": "can_use_tool",
        "tool_name": "AskUserQuestion",
        "input": {
            "questions": [
                {
                    "header": "Mode",
                    "question": "Pick deployment mode",
                    "multiSelect": False,
                    "options": [
                        {"label": "Canary (Recommended)", "description": "Roll out to 5% first"},
                        {"label": "Full", "description": "Immediate 100%"}
                    ]
                }
            ]
        }
    }
}) + "\n")
sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    if msg.get("type") == "control_response":
        resp = msg.get("response", {}).get("response", {})
        if resp.get("behavior") == "allow":
            ans = resp.get("updatedInput", {}).get("answers", {})
            sys.stdout.write(json.dumps({
                "type": "assistant",
                "message": {"content": [{"type": "text", "text": "Mode chosen: " + ans.get("Pick deployment mode", "")}]}
            }) + "\n")
            sys.stdout.write(json.dumps({"type": "result", "subtype": "success"}) + "\n")
            sys.stdout.flush()
            sys.exit(0)
        else:
            sys.stdout.write(json.dumps({"type": "result", "subtype": "error", "is_error": True}) + "\n")
            sys.stdout.flush()
            sys.exit(0)
`
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("HOME", homeDir)

	srv := NewServer(Config{RepoRoot: workDir, HomeDir: homeDir})
	defer srv.Close()
	ctx := context.Background()
	local := srv.fleet.LocalSlug()

	// Create two concurrent threads: one in AccessSupervised (we'll flip it to YOLO mid-wait),
	// and one in AccessPlan (which we'll stop/abort while waiting).
	td1, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessSupervised,
		Prompt:     "Thread 1 question",
	})
	if err != nil {
		t.Fatalf("CreateThread 1: %v", err)
	}
	td2, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessPlan,
		Prompt:     "Thread 2 question",
	})
	if err != nil {
		t.Fatalf("CreateThread 2: %v", err)
	}

	waitForQ := func(threadID string) PendingApproval {
		t.Helper()
		var last ThreadDetail
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			cur, err := srv.runner.GetThread(ctx, local, threadID)
			if err == nil {
				last = cur
				for _, a := range cur.PendingApprovals {
					if a.Kind == "questionnaire" && a.Status == "pending" {
						return a
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for questionnaire on %s (status=%q line=%q turns=%+v pending=%+v)", threadID, last.Status, last.StatusLine, last.Turns, last.PendingApprovals)
		return PendingApproval{}
	}

	q1 := waitForQ(td1.ID)
	q2 := waitForQ(td2.ID)
	if q1.ID == q2.ID {
		t.Fatalf("expected distinct approval IDs for concurrent threads, got %q", q1.ID)
	}

	// Switching thread 1 to YOLO mid-turn MUST NOT auto-approve its pending questionnaire!
	fullMode := AccessFull
	if _, err := srv.runner.UpdateThread(ctx, local, td1.ID, UpdateThreadRequest{AccessMode: &fullMode}); err != nil {
		t.Fatalf("UpdateThread to YOLO failed: %v", err)
	}
	if !srv.runner.HasPendingToolApproval(local, q1.ID) {
		t.Fatal("switching thread to YOLO auto-approved a pending questionnaire (must stay pending)")
	}

	// Stopping thread 2 while waiting MUST cancel its questionnaire and clear NeedsYou cleanly.
	if _, err := srv.runner.CancelTurn(ctx, local, td2.ID); err != nil {
		t.Fatalf("CancelTurn 2 failed: %v", err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if !srv.runner.HasPendingToolApproval(local, q2.ID) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if srv.runner.HasPendingToolApproval(local, q2.ID) {
		t.Fatal("expected thread 2 questionnaire to be cleared after CancelTurn")
	}

	// Meanwhile thread 1's questionnaire must still be pending and answerable independently!
	body := `{"decision":"submit","answers":{"q1":{"selected":["Canary (Recommended)"]}}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/approvals/"+q1.ID, bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("submit thread 1 questionnaire status=%d body=%s", rec.Code, rec.Body.String())
	}

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := srv.runner.GetThread(ctx, local, td1.ID)
		if err == nil && cur.Status == "idle" && len(cur.Turns) > 0 && !cur.Turns[0].Streaming {
			if !strings.Contains(cur.Turns[0].AssistantMD, "Mode chosen: Canary") {
				t.Fatalf("unexpected thread 1 assistant output: %q", cur.Turns[0].AssistantMD)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for thread 1 to complete after answering AskUserQuestion")
}

func TestClonePendingApprovalDeepCopiesQuestionsAndAnswers(t *testing.T) {
	orig := PendingApproval{
		ID:      "apr-q-clone",
		Kind:    "questionnaire",
		Status:  "answered",
		Options: []string{"old"},
		Questions: []QuestionItem{
			{
				ID:       "q1",
				Question: "Pick?",
				Options:  []QuestionOption{{Value: "1", Label: "One"}},
			},
		},
		Answers: map[string]QuestionAnswer{
			"q1": {Selected: []string{"1"}, OtherText: "note"},
		},
	}
	cp := clonePendingApproval(orig)
	cp.Options[0] = "mutated"
	cp.Questions[0].Options[0].Label = "Mutated"
	cp.Answers["q1"] = QuestionAnswer{Selected: []string{"2"}, OtherText: "changed"}

	if orig.Options[0] != "old" || orig.Questions[0].Options[0].Label != "One" || orig.Answers["q1"].Selected[0] != "1" || orig.Answers["q1"].OtherText != "note" {
		t.Fatalf("clonePendingApproval leaked mutable references: orig=%+v", orig)
	}
}

func TestCodexTurnSinkRequestUserInputRoundtrip(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()
	local := fleet.LocalSlug()

	sink := &codexTurnSink{
		ctx:       context.Background(),
		runner:    runner,
		machine:   local,
		threadID:  "thr-codex-q",
		turnID:    "turn-1",
		access:    AccessFull, // Even in YOLO mode, requestUserInput must prompt the user.
		stepsByID: make(map[string]ToolStep),
	}

	params := json.RawMessage(`{
		"threadId": "codex-thr",
		"turnId": "codex-turn",
		"itemId": "codex-item",
		"questions": [
			{
				"id": "runtime",
				"question": "Pick runtime",
				"isOther": true,
				"options": [
					{"label": "Node 24 (Recommended)", "description": "LTS"},
					{"label": "Bun", "description": "Fast"}
				]
			}
		]
	}`)

	resultCh := make(chan map[string]any, 1)
	go func() {
		resultCh <- sink.handleApprovalRequest("codex-req-1", "item/tool/requestUserInput", params)
	}()

	var pending PendingApproval
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list := runner.PendingToolApprovals(local)
		if len(list) > 0 {
			pending = list[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if pending.ID == "" || pending.Kind != "questionnaire" || len(pending.Questions) != 1 {
		t.Fatalf("expected pending questionnaire from codex sink, got %+v", pending)
	}

	if _, err := runner.ResolveMidTurnApproval(local, pending.ID, "submit", map[string]QuestionAnswer{
		"runtime": {OtherText: "Deno 2"},
	}); err != nil {
		t.Fatalf("ResolveMidTurnApproval failed: %v", err)
	}

	select {
	case resp := <-resultCh:
		ansMap, ok := resp["answers"].(map[string]any)
		if !ok {
			t.Fatalf("unexpected codex user input response: %#v", resp)
		}
		rtAns, _ := ansMap["runtime"].(map[string]any)
		if !reflect.DeepEqual(rtAns["answers"], []string{"Deno 2"}) {
			t.Fatalf("unexpected codex runtime answer: %#v", rtAns)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for codex handleApprovalRequest to return")
	}
}
