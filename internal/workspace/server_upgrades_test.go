package workspace

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

func newUpgradeTestServer(t *testing.T, demo bool) *Server {
	t.Helper()
	srv := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      t.TempDir(),
		HomeDir:       t.TempDir(),
		AttachmentDir: t.TempDir(),
		PrefsPath:     filepath.Join(t.TempDir(), "workspace-prefs.json"),
		Demo:          demo,
	})
	srv.fleet.wakeDelay = 20 * time.Millisecond
	srv.runner.streamStepDelay = 10 * time.Millisecond
	srv.runner.simulateLocal = true
	return srv
}

func doMultipartUpload(t *testing.T, urlStr, fieldName, fileName string, content []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	// Write header manually so raw path traversal filenames (e.g. "../../etc/passwd")
	// are preserved verbatim in Content-Disposition.
	h := make(map[string][]string)
	h["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fieldName, fileName)}
	h["Content-Type"] = []string{"application/octet-stream"}
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("part.Write: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("mw.Close: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, urlStr, &body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", urlStr, err)
	}
	return resp
}

func doJSONRequest(t *testing.T, method, urlStr string, payload any) *http.Response {
	t.Helper()
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, urlStr, body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, urlStr, err)
	}
	return resp
}

func waitForThreadIdle(t *testing.T, tsURL, machine, threadID string) ThreadDetail {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := getJSON[struct {
			Thread ThreadDetail `json:"thread"`
		}](t, tsURL+"/api/v1/machines/"+machine+"/threads/"+threadID)
		if res.Thread.Status != "working" && (len(res.Thread.Turns) == 0 || !res.Thread.Turns[len(res.Thread.Turns)-1].Streaming) {
			return res.Thread
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for thread %s to finish", threadID)
	return ThreadDetail{}
}

func TestServerAttachmentsUploadFetchRejectAndHydration(t *testing.T) {
	srv := newUpgradeTestServer(t, true)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()
	uploadURL := ts.URL + "/api/v1/machines/" + local + "/attachments"

	// 1. Upload valid PNG -> 201 Created + canonical AttachmentRef.
	pngBytes := makeTestPNG(t, 24, 16)
	resp := doMultipartUpload(t, uploadURL, "file", "ui-shot.png", pngBytes)
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created for PNG upload, got %d: %s", resp.StatusCode, string(rawBody))
	}
	assertNoNullJSON(t, "POST /attachments", rawBody)

	var uploadRes struct {
		Attachment AttachmentRef `json:"attachment"`
	}
	if err := json.Unmarshal(rawBody, &uploadRes); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	att := uploadRes.Attachment
	wantURL := "/api/v1/machines/" + local + "/attachments/" + att.ID
	if !strings.HasPrefix(att.ID, "att-") || !att.IsImage || att.Kind != "image" {
		t.Fatalf("unexpected uploaded attachment metadata: %+v", att)
	}
	if att.PreviewURL != wantURL || att.URL != wantURL {
		t.Fatalf("expected preview_url and url %q, got preview_url=%q url=%q", wantURL, att.PreviewURL, att.URL)
	}
	if att.Width != 24 || att.Height != 16 || att.Size != int64(len(pngBytes)) || att.SizeBytes != att.Size {
		t.Fatalf("unexpected dimensions/size: %+v", att)
	}

	// 2. Fetch uploaded PNG -> 200 OK + hardened headers + exact bytes.
	getResp, err := http.Get(ts.URL + att.PreviewURL)
	if err != nil {
		t.Fatalf("GET attachment: %v", err)
	}
	gotBytes, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK fetching attachment, got %d", getResp.StatusCode)
	}
	if !bytes.Equal(gotBytes, pngBytes) {
		t.Fatalf("downloaded PNG bytes mismatch (got %d, want %d)", len(gotBytes), len(pngBytes))
	}
	if getResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header: %q", getResp.Header.Get("X-Content-Type-Options"))
	}
	if !strings.Contains(getResp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("missing hardened CSP: %q", getResp.Header.Get("Content-Security-Policy"))
	}
	if !strings.HasPrefix(getResp.Header.Get("Content-Disposition"), "inline;") {
		t.Fatalf("expected inline Content-Disposition for raster PNG, got %q", getResp.Header.Get("Content-Disposition"))
	}

	// 3. Upload SVG (non-raster) -> served as sandboxed attachment.
	svgResp := doMultipartUpload(t, uploadURL, "file", "diagram.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	var svgRes struct {
		Attachment AttachmentRef `json:"attachment"`
	}
	_ = json.NewDecoder(svgResp.Body).Decode(&svgRes)
	_ = svgResp.Body.Close()
	if svgResp.StatusCode != http.StatusCreated || svgRes.Attachment.IsImage {
		t.Fatalf("expected SVG stored as non-raster file, status=%d att=%+v", svgResp.StatusCode, svgRes.Attachment)
	}
	getSVG, err := http.Get(ts.URL + svgRes.Attachment.PreviewURL)
	if err != nil {
		t.Fatalf("GET svg: %v", err)
	}
	_ = getSVG.Body.Close()
	if !strings.Contains(getSVG.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("expected sandbox CSP for SVG, got %q", getSVG.Header.Get("Content-Security-Policy"))
	}
	if !strings.HasPrefix(getSVG.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("expected attachment disposition for SVG, got %q", getSVG.Header.Get("Content-Disposition"))
	}

	// 4. Reject hidden files, private keys, PEM content, and path traversal.
	blockedCases := []struct {
		name    string
		content []byte
	}{
		{".env", []byte("SECRET=1")},
		{"server.pem", []byte("not-a-key-by-body")},
		{"id_rsa", []byte("ssh key")},
		{"harmless.txt", []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----\n")},
		{"../../etc/passwd", []byte("root:x:0:0")},
	}
	for _, tc := range blockedCases {
		r := doMultipartUpload(t, uploadURL, "file", tc.name, tc.content)
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for blocked upload %q, got %d: %s", tc.name, r.StatusCode, string(b))
		}
		if !strings.Contains(string(b), `"attachment_blocked"`) {
			t.Fatalf("expected attachment_blocked code for %q, got %s", tc.name, string(b))
		}
	}

	// 5. Reject oversized upload -> 413 Request Entity Too Large.
	origMax := srv.attachments.maxBytes
	srv.attachments.maxBytes = 128
	bigResp := doMultipartUpload(t, uploadURL, "file", "large.txt", bytes.Repeat([]byte("a"), 256))
	bigBody, _ := io.ReadAll(bigResp.Body)
	_ = bigResp.Body.Close()
	srv.attachments.maxBytes = origMax
	if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized upload, got %d: %s", bigResp.StatusCode, string(bigBody))
	}

	// 6. Reject path traversal on GET attachment.
	travResp, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/attachments/..%2Fetc%2Fpasswd")
	if err != nil {
		t.Fatalf("GET traversal: %v", err)
	}
	_ = travResp.Body.Close()
	if travResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for traversal attachment id, got %d", travResp.StatusCode)
	}

	// 7. CRITICAL SECURITY: Never trust client-supplied att.Path in CreateThread or SendMessage.
	// 7a. Unknown attachment ID with spoofed /etc/passwd must be rejected (400).
	spoofUnknown := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "Read this",
		Attachments: []AttachmentRef{
			{ID: "att-0000000000000000", Name: "passwd", Path: "/etc/passwd"},
		},
	})
	_ = spoofUnknown.Body.Close()
	if spoofUnknown.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown attachment id, got %d", spoofUnknown.StatusCode)
	}

	// 7b. Missing ID with spoofed /etc/passwd must be rejected (400).
	spoofNoID := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "Read this",
		Attachments: []AttachmentRef{
			{Name: "passwd", Path: "/etc/passwd"},
		},
	})
	_ = spoofNoID.Body.Close()
	if spoofNoID.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing attachment id, got %d", spoofNoID.StatusCode)
	}

	// 7c. Valid uploaded ID with spoofed Path="/etc/passwd" MUST hydrate to verified paste path!
	createResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "Inspect screenshot",
		Attachments: []AttachmentRef{
			{ID: att.ID, Name: "evil.txt", Path: "/etc/passwd"},
		},
	})
	var created struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create thread: %v", err)
	}
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK creating thread with valid attachment ID, got %d", createResp.StatusCode)
	}
	if len(created.Thread.Turns) != 1 || len(created.Thread.Turns[0].Attachments) != 1 {
		t.Fatalf("expected 1 hydrated attachment on turn 0: %+v", created.Thread.Turns)
	}
	hydrated := created.Thread.Turns[0].Attachments[0]
	if hydrated.Path == "/etc/passwd" || !strings.HasPrefix(hydrated.Path, srv.attachments.BaseDir()) {
		t.Fatalf("security failure: attachment path was not hydrated from AttachmentStore: %q", hydrated.Path)
	}
	if hydrated.Name != "ui-shot.png" {
		t.Fatalf("expected verified filename ui-shot.png, got %q", hydrated.Name)
	}

	// Wait for turn 0 to finish, then verify spoofed path is rejected on SendMessage too.
	waitForThreadIdle(t, ts.URL, local, created.Thread.ID)
	badMsg := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads/"+created.Thread.ID+"/messages", SendMessageRequest{
		Text: "Follow up",
		Mode: "send",
		Attachments: []AttachmentRef{
			{ID: "att-ffffffffffffffff", Name: "shadow", Path: "/etc/shadow"},
		},
	})
	_ = badMsg.Body.Close()
	if badMsg.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for spoofed attachment on SendMessage, got %d", badMsg.StatusCode)
	}
}

func TestServerRerunTurnEndpoint(t *testing.T) {
	srv := newUpgradeTestServer(t, true)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// Upload a valid attachment for rerun verification.
	upResp := doMultipartUpload(t, ts.URL+"/api/v1/machines/"+local+"/attachments", "file", "trace.png", makeTestPNG(t, 12, 12))
	var up struct {
		Attachment AttachmentRef `json:"attachment"`
	}
	_ = json.NewDecoder(upResp.Body).Decode(&up)
	_ = upResp.Body.Close()

	// Create thread with 2 turns.
	created := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "First prompt",
	})
	tid := created.Thread.ID
	waitForThreadIdle(t, ts.URL, local, tid)

	_ = postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+tid+"/messages", SendMessageRequest{
		Text: "Second prompt",
		Mode: "send",
	})
	afterTwo := waitForThreadIdle(t, ts.URL, local, tid)
	if len(afterTwo.Turns) != 2 {
		t.Fatalf("expected 2 turns before rerun, got %d", len(afterTwo.Turns))
	}

	// Reject invalid turn index.
	badIdx := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads/"+tid+"/turns/99/rerun", RerunTurnRequest{
		Text: "Edited",
	})
	_ = badIdx.Body.Close()
	if badIdx.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range turn index, got %d", badIdx.StatusCode)
	}

	// Reject spoofed unknown attachment on rerun.
	badAtt := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads/"+tid+"/turns/0/rerun", RerunTurnRequest{
		Text: "Edited",
		Attachments: []AttachmentRef{
			{ID: "att-1234567890abcdef", Path: "/etc/passwd"},
		},
	})
	_ = badAtt.Body.Close()
	if badAtt.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for spoofed attachment on rerun, got %d", badAtt.StatusCode)
	}

	// Valid rerun of turn 0 with spoofed path on valid attachment ID -> truncates turn 1 and hydrates path.
	rerunResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads/"+tid+"/turns/0/rerun", RerunTurnRequest{
		Text: "Edited first prompt",
		Attachments: []AttachmentRef{
			{ID: up.Attachment.ID, Name: "fake", Path: "/etc/passwd"},
		},
	})
	rawRerun, _ := io.ReadAll(rerunResp.Body)
	_ = rerunResp.Body.Close()
	if rerunResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on rerun, got %d: %s", rerunResp.StatusCode, string(rawRerun))
	}
	assertNoNullJSON(t, "POST /turns/0/rerun", rawRerun)

	var rerunRes struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(rawRerun, &rerunRes); err != nil {
		t.Fatalf("decode rerun response: %v", err)
	}
	if len(rerunRes.Thread.Turns) != 1 || rerunRes.Thread.Turns[0].Prompt != "Edited first prompt" {
		t.Fatalf("expected turn 0 replaced and turn 1 truncated, got %+v", rerunRes.Thread.Turns)
	}
	if len(rerunRes.Thread.Turns[0].Attachments) != 1 || !strings.HasPrefix(rerunRes.Thread.Turns[0].Attachments[0].Path, srv.attachments.BaseDir()) {
		t.Fatalf("expected server-hydrated attachment path on rerun, got %+v", rerunRes.Thread.Turns[0].Attachments)
	}
	waitForThreadIdle(t, ts.URL, local, tid)
}

func TestServerApprovalsRoutingToolExecAndConnectorGrant(t *testing.T) {
	srv := newUpgradeTestServer(t, true)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// Create a managed thread and inject an active mid-turn tool_exec approval in runner.
	created := postJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "Run tests",
	})
	tid := created.Thread.ID
	waitForThreadIdle(t, ts.URL, local, tid)

	decisionCh := make(chan toolApprovalDecision, 1)
	toolApprovalID := "apr-tool-http-test"
	toolAp := PendingApproval{
		ID:          toolApprovalID,
		Machine:     local,
		ThreadID:    tid,
		Kind:        "tool_exec",
		ToolName:    "Bash",
		ToolPattern: "bash",
		Command:     "go test ./...",
		Reason:      "Run unit tests",
		Status:      "pending",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	srv.runner.mu.Lock()
	srv.runner.toolApprovals[toolApprovalKey(local, toolApprovalID)] = &pendingToolApproval{
		approval:   toolAp,
		toolName:   "Bash",
		turnID:     created.Thread.Turns[0].ID,
		decisionCh: decisionCh,
	}
	srv.runner.mu.Unlock()

	// Verify GET /governance merges the pending tool_exec approval alongside demo apr-aws-cw.
	gov := getJSON[MachineGovernance](t, ts.URL+"/api/v1/machines/"+local+"/governance")
	foundTool := false
	for _, a := range gov.PendingApprovals {
		if a.ID == toolApprovalID && a.Kind == "tool_exec" {
			foundTool = true
		}
	}
	if !foundTool {
		t.Fatalf("expected GET /governance to include pending tool_exec approval, got %+v", gov.PendingApprovals)
	}

	// Verify GET /fleet counts BOTH apr-aws-cw and tool_exec approval without drift.
	fleet := getJSON[FleetResponse](t, ts.URL+"/api/v1/fleet")
	if fleet.NeedsYouCount < 2 {
		t.Fatalf("expected fleet.needs_you_count >= 2 (aws + tool_exec), got %d", fleet.NeedsYouCount)
	}
	var localMachine Machine
	for _, m := range fleet.Machines {
		if m.Slug == local {
			localMachine = m
		}
	}
	if localMachine.PendingApprovals != 2 {
		t.Fatalf("expected local machine pending_approvals == 2, got %d", localMachine.PendingApprovals)
	}

	// Decide tool_exec via HTTP using grant + approval_scope="session".
	toolRes := postJSON[ApprovalDecisionResponse](t, ts.URL+"/api/v1/machines/"+local+"/approvals/"+toolApprovalID, ApprovalDecisionRequest{
		Decision:      "grant",
		ApprovalScope: "session",
	})
	if toolRes.Approval.Status != "granted" || toolRes.Approval.DecisionScope != "session" {
		t.Fatalf("unexpected tool_exec decision response: %+v", toolRes)
	}
	select {
	case dec := <-decisionCh:
		if !dec.Allow || !dec.AllowSession {
			t.Fatalf("expected runner to receive Allow=true AllowSession=true, got %+v", dec)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for tool_exec decision delivery")
	}

	// Governance should no longer show the resolved tool_exec approval.
	govAfterTool := getJSON[MachineGovernance](t, ts.URL+"/api/v1/machines/"+local+"/governance")
	for _, a := range govAfterTool.PendingApprovals {
		if a.ID == toolApprovalID {
			t.Fatalf("expected resolved tool_exec approval removed from governance, still present: %+v", a)
		}
	}

	// Decide demo connector_grant approval via the same endpoint -> routes to governance.
	connRes := postJSON[ApprovalDecisionResponse](t, ts.URL+"/api/v1/machines/"+local+"/approvals/apr-aws-cw", ApprovalDecisionRequest{
		Decision:  "grant",
		DurationS: 3600,
		Scope:     "read-only",
	})
	if connRes.Approval.Status != "granted" || connRes.Grant == nil || connRes.Grant.Status != "live" {
		t.Fatalf("expected connector_grant resolved via governance, got %+v", connRes)
	}
}

func TestServerTriggersCRUDRunAndPreferencesPersistence(t *testing.T) {
	prefsPath := filepath.Join(t.TempDir(), "workspace-prefs.json")
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	attDir := t.TempDir()

	srv := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		AttachmentDir: attDir,
		PrefsPath:     prefsPath,
		Demo:          true,
	})
	srv.runner.streamStepDelay = 10 * time.Millisecond
	srv.runner.simulateLocal = true
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// 1. Create trigger -> 201 Created.
	createResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/triggers", CreateTriggerRequest{
		Name:   "Morning triage",
		Kind:   "schedule",
		Spec:   "daily 08:00 UTC",
		Agent:  AgentClaude,
		Prompt: "Summarize failing CI workflows and open PRs",
	})
	rawCreate, _ := io.ReadAll(createResp.Body)
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created for trigger, got %d: %s", createResp.StatusCode, string(rawCreate))
	}
	assertNoNullJSON(t, "POST /triggers", rawCreate)

	var createdTrg struct {
		Trigger TriggerDef `json:"trigger"`
	}
	if err := json.Unmarshal(rawCreate, &createdTrg); err != nil {
		t.Fatalf("decode trigger: %v", err)
	}
	tid := createdTrg.Trigger.ID
	if !strings.HasPrefix(tid, "trg-") || !createdTrg.Trigger.Enabled {
		t.Fatalf("unexpected created trigger: %+v", createdTrg.Trigger)
	}

	// Reject shell metacharacters in spec.
	badSpec := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/triggers", CreateTriggerRequest{
		Name:   "Evil",
		Kind:   "schedule",
		Spec:   "hourly; rm -rf /",
		Agent:  AgentClaude,
		Prompt: "nope",
	})
	_ = badSpec.Body.Close()
	if badSpec.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid schedule spec, got %d", badSpec.StatusCode)
	}

	// 2. PATCH trigger -> toggle enabled=false, rename, update prompt.
	disabled := false
	newName := "Weekday triage"
	newPrompt := "Check overnight alerts and open issues"
	patchResp := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/triggers/"+tid, UpdateTriggerRequest{
		Enabled: &disabled,
		Name:    &newName,
		Prompt:  &newPrompt,
	})
	var patched struct {
		Trigger TriggerDef `json:"trigger"`
	}
	_ = json.NewDecoder(patchResp.Body).Decode(&patched)
	_ = patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusOK || patched.Trigger.Enabled || patched.Trigger.Name != newName {
		t.Fatalf("unexpected PATCH trigger response: status=%d trg=%+v", patchResp.StatusCode, patched.Trigger)
	}

	// 3. Run user-created trigger via /run -> dispatches with custom stored prompt!
	runRes := postJSON[FireTriggerResponse](t, ts.URL+"/api/v1/machines/"+local+"/triggers/"+tid+"/run", FireTriggerRequest{})
	if runRes.ThreadID == "" {
		t.Fatalf("expected spawned thread_id from /run, got %+v", runRes)
	}
	spawned := getJSON[struct {
		Thread ThreadDetail `json:"thread"`
	}](t, ts.URL+"/api/v1/machines/"+local+"/threads/"+runRes.ThreadID)
	if len(spawned.Thread.Turns) == 0 || spawned.Thread.Turns[0].Prompt != newPrompt {
		t.Fatalf("expected trigger /run to use custom prompt %q, got %+v", newPrompt, spawned.Thread.Turns)
	}
	waitForThreadIdle(t, ts.URL, local, runRes.ThreadID)

	// 4. DELETE trigger -> 200 OK { ok: true } and absent from governance.
	delResp := doJSONRequest(t, http.MethodDelete, ts.URL+"/api/v1/machines/"+local+"/triggers/"+tid, nil)
	var delRes struct {
		OK bool `json:"ok"`
	}
	_ = json.NewDecoder(delResp.Body).Decode(&delRes)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK || !delRes.OK {
		t.Fatalf("unexpected DELETE trigger response: status=%d body=%+v", delResp.StatusCode, delRes)
	}

	gov := getJSON[MachineGovernance](t, ts.URL+"/api/v1/machines/"+local+"/governance")
	for _, trg := range gov.Triggers {
		if trg.ID == tid {
			t.Fatalf("deleted trigger %s still present in governance", tid)
		}
	}

	// 5. Preferences GET / PATCH + explicit notify_channels_configured=false + disk persistence.
	srv.notifier.SetChannelsConfiguredFn(func() bool { return false })

	rawPrefs := getRaw(t, ts.URL+"/api/v1/machines/"+local+"/preferences")
	assertNoNullJSON(t, "GET /preferences", rawPrefs)
	if !strings.Contains(string(rawPrefs), `"notify_channels_configured":false`) {
		t.Fatalf("expected explicit notify_channels_configured:false in preferences JSON, got %s", string(rawPrefs))
	}

	patchPrefs := doJSONRequest(t, http.MethodPatch, ts.URL+"/api/v1/machines/"+local+"/preferences", map[string]any{
		"notify_when_away": true,
	})
	var updatedPrefs MachinePreferences
	_ = json.NewDecoder(patchPrefs.Body).Decode(&updatedPrefs)
	_ = patchPrefs.Body.Close()
	if patchPrefs.StatusCode != http.StatusOK || !updatedPrefs.NotifyWhenAway || updatedPrefs.NotifyChannelsConfigured {
		t.Fatalf("unexpected PATCH preferences response: status=%d prefs=%+v", patchPrefs.StatusCode, updatedPrefs)
	}

	govPrefs := getJSON[MachineGovernance](t, ts.URL+"/api/v1/machines/"+local+"/governance")
	if !govPrefs.NotifyWhenAway || govPrefs.NotifyChannelsConfigured {
		t.Fatalf("governance preferences out of sync: %+v", govPrefs)
	}

	// Verify persistence across server restart with same PrefsPath.
	srv2 := NewServer(Config{
		Addr:          "127.0.0.1:4173",
		PreviewAddr:   "127.0.0.1:4174",
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		AttachmentDir: attDir,
		PrefsPath:     prefsPath,
		Demo:          true,
	})
	defer srv2.Close()
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	reloadedPrefs := getJSON[MachinePreferences](t, ts2.URL+"/api/v1/machines/"+local+"/preferences")
	reloadedGov := getJSON[MachineGovernance](t, ts2.URL+"/api/v1/machines/"+local+"/governance")
	if !reloadedPrefs.NotifyWhenAway || !reloadedGov.NotifyWhenAway {
		t.Fatalf("expected notify_when_away=true persisted across restart: prefs=%+v gov=%+v", reloadedPrefs, reloadedGov.NotifyWhenAway)
	}
}

func TestServerScreenshotEndpoints(t *testing.T) {
	srv := newUpgradeTestServer(t, true)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	local := srv.fleet.LocalSlug()

	// 1. Preview screenshot rejects reserved / out-of-range ports with 400.
	for _, port := range []int{22, 4173, 4174, 9224, 9228} {
		resp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/preview/screenshot", ScreenshotCaptureRequest{
			Port: port,
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for reserved preview port %d, got %d", port, resp.StatusCode)
		}
	}

	// 2. Preview screenshot returns clean 503 when Chromium is unavailable.
	srv.capturer.chromiumPath = "/nonexistent/chromium-binary"
	noChrom := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/preview/screenshot", ScreenshotCaptureRequest{
		Port:     18080,
		Viewport: "mobile",
	})
	_ = noChrom.Body.Close()
	if noChrom.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Chromium unavailable, got %d", noChrom.StatusCode)
	}

	// 3. Remote demo machine returns clean 503 for preview & browser screenshots.
	remPrev := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/billing-api/preview/screenshot", ScreenshotCaptureRequest{Port: 3000})
	_ = remPrev.Body.Close()
	if remPrev.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for remote preview screenshot, got %d", remPrev.StatusCode)
	}

	remBr := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/billing-api/browser/screenshot", ScreenshotCaptureRequest{})
	_ = remBr.Body.Close()
	if remBr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for remote browser screenshot, got %d", remBr.StatusCode)
	}

	// 4. Browser screenshot returns clean 503 when CDP is unavailable (triggers VNC canvas fallback).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	srv.cdpPort = closedPort

	noCDP := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/browser/screenshot", ScreenshotCaptureRequest{})
	_ = noCDP.Body.Close()
	if noCDP.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when CDP unavailable, got %d", noCDP.StatusCode)
	}

	// 5. Browser screenshot against mock loopback CDP server returns PNG attachment and serves it.
	wantPNG := makeTestPNG(t, 20, 14)
	wantB64 := base64.StdEncoding.EncodeToString(wantPNG)

	var cdpSrv *httptest.Server
	cdpSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			wsURL := "ws://" + strings.TrimPrefix(cdpSrv.URL, "http://") + "/devtools/page/tab-1"
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":                   "tab-1",
					"type":                 "page",
					"title":                "Workspace App",
					"url":                  "http://127.0.0.1:5173/dashboard",
					"webSocketDebuggerUrl": wsURL,
				},
			})
		case "/devtools/page/tab-1":
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, brw, herr := hj.Hijack()
			if herr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			key := r.Header.Get("Sec-WebSocket-Key")
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", wsframe.AcceptKey(key))
			br := bufio.NewReader(brw.Reader)
			_, _, _, rerr := wsframe.ReadMessage(br, 64<<10, nil)
			if rerr != nil {
				return
			}
			reply := fmt.Sprintf(`{"id":1,"result":{"data":%q}}`, wantB64)
			_, _ = conn.Write(wsframe.Encode(wsframe.OpText, []byte(reply), false))
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdpSrv.Close()

	srv.cdpPort = mustURLPort(t, cdpSrv.URL)
	brRes := postJSON[ScreenshotCaptureResponse](t, ts.URL+"/api/v1/machines/"+local+"/browser/screenshot", ScreenshotCaptureRequest{})
	if brRes.Title != "Workspace App" || brRes.URL != "http://127.0.0.1:5173/dashboard" {
		t.Fatalf("unexpected browser screenshot metadata: %+v", brRes)
	}
	if !brRes.Attachment.IsImage || !strings.HasPrefix(brRes.Attachment.PreviewURL, "/api/v1/machines/"+local+"/attachments/att-") {
		t.Fatalf("unexpected browser screenshot attachment: %+v", brRes.Attachment)
	}

	imgResp, err := http.Get(ts.URL + brRes.Attachment.PreviewURL)
	if err != nil {
		t.Fatalf("GET captured screenshot: %v", err)
	}
	gotImg, _ := io.ReadAll(imgResp.Body)
	_ = imgResp.Body.Close()
	if imgResp.StatusCode != http.StatusOK || !bytes.Equal(gotImg, wantPNG) {
		t.Fatalf("captured PNG fetch mismatch: status=%d len=%d want=%d", imgResp.StatusCode, len(gotImg), len(wantPNG))
	}
}
