package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestProductionDaemonEndToEndSecretRedaction boots a real repose-workspace
// child daemon process (--mode=hosted --isolate-dir --demo=false) with a live
// SSE subscriber, live SecretsDir rotation, real `/bin/bash` `!` commands, a
// real streaming `codex app-server` JSON-RPC subprocess trickling 3-byte deltas,
// native on-disk Claude/Codex/Antigravity JSONL transcripts, full-text search,
// cross-provider PriorContext handoff into a `claude` subprocess, and a final
// byte-level disk audit of persisted thread JSON files.
func TestProductionDaemonEndToEndSecretRedaction(t *testing.T) {
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	repoDir := filepath.Join(root, "repo")
	isoDir := filepath.Join(root, "isolate")
	secretsDir := filepath.Join(isoDir, "secrets")
	fakeBinDir := filepath.Join(root, "bin")
	for _, d := range []string{homeDir, repoDir, secretsDir, fakeBinDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Initialize a real git worktree so Workspace thread creation, branches, and `!` commands run against real git.
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(),
			"HOME="+homeDir,
			"GIT_AUTHOR_NAME=dev",
			"GIT_AUTHOR_EMAIL=dev@example.com",
			"GIT_COMMITTER_NAME=dev",
			"GIT_COMMITTER_EMAIL=dev@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# prod e2e\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	// Seed live SecretsDir (mirrors /run/repose/secrets in hosted guests).
	const (
		secretLiveKey   = "rk_live_PROD_E2E_NAMED_SECRET_88776655"
		secretSSHLine   = "b3BlbnNzaC1rZXktPROD_E2E_DEPLOY_LINE_443322"
		secretRotated   = "whsec_PROD_E2E_ROTATED_LIVE_99001122"
		secretBangRSA   = "MIIEpAIBAAKCAQEA_PROD_E2E_ANSI_RSA_KEY_776655"
		secretBangK8s   = "MIIEvgIBADANBg_PROD_E2E_K8S_B64_KEY_665544"
		secretBangOAuth = "4/0AanRRrt_PROD_E2E_BANG_OAUTH_5544332211"
		secretBangForm  = "spl_PROD_E2E_FORM_CODE_112233445566"
		secretStraddle  = "b3BlbnNzaC1rZXktPROD_E2E_16K_STRADDLE_332211"
		secretCodexEC   = "MHcCAQEEI_PROD_E2E_CODEX_STREAM_EC_221100"
		secretCodexURL  = "def50200_PROD_E2E_CODEX_SEAM_OAUTH_998877"
		secretClaudeSA  = "MIIEvQIBADANBg_PROD_E2E_CLAUDE_JSON_PEM_13579"
		secretAgyPaste  = "dGhpcyBpcyBhIHZlcnkgbG9uZyBPROD_E2E_AGY_PASTE"
		secretDiskAge   = "QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQPRODAGE99"
		secretAsideKey  = "MHcCAQEEI_PROD_E2E_BTW_ASIDE_KEY_97531"
		secretLateWarm  = "sk_live_PROD_E2E_LATE_WARM_ROTATED_86420"
	)
	allForbidden := []string{
		secretLiveKey,
		base64.StdEncoding.EncodeToString([]byte(secretLiveKey)),
		secretSSHLine,
		secretRotated,
		secretBangRSA,
		secretBangK8s,
		"PROD_E2E_BANG_OAUTH",
		secretBangForm,
		secretStraddle,
		secretCodexEC,
		"PROD_E2E_CODEX_SEAM_OAUTH",
		secretClaudeSA,
		"PROD_E2E_AGY_PASTE",
		"QQQQQQQQQQQQQQ",
		"PRODAGE99",
		secretAsideKey,
	}

	deployPEM := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + secretSSHLine + "\n-----END OPENSSH PRIVATE KEY-----\n"
	if err := os.WriteFile(filepath.Join(secretsDir, "PROD_API_KEY"), []byte(secretLiveKey+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "DEPLOY_KEY"), []byte(deployPEM), 0o400); err != nil {
		t.Fatal(err)
	}

	// Seed a legacy pre-upgrade persisted thread file (<isoDir>/threads/thr-legacy01.json)
	// written before redaction shipped (carrying unredacted JSON-escaped GCP service-account
	// PEM, Age secret key, Claude OOB paste code, and a SecretsDir needle) to verify both
	// cold search scrubbing and read-time scrubbing on GET /threads/{id}.
	legacyThreadsDir := filepath.Join(isoDir, "threads")
	if err := os.MkdirAll(legacyThreadsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyThreadID := "thr-legacy01"
	saPayload := fmt.Sprintf(`{"type":"service_account","private_key":"-----BEGIN PRIVATE KEY-----\\n%s\\n-----END PRIVATE KEY-----\\n","age":"AGE-SECRET-KEY-1%s"}`, secretClaudeSA, secretDiskAge)
	legacyOut := saPayload + "\nPaste > " + secretAgyPaste + "#c3RhdGVfMTIzNDU2Nzg5MA\nnamed=" + secretLiveKey
	legacyRec := map[string]any{
		"version": 1,
		"detail": map[string]any{
			"id":          legacyThreadID,
			"machine":     "local",
			"title":       "Legacy pre-upgrade thread",
			"agent":       "claude",
			"model":       "claude-sonnet-4-6",
			"worktree":    repoDir,
			"branch":      "main",
			"access_mode": "full",
			"bucket":      "ready",
			"status":      "idle",
			"turn_count":  1,
			"updated_at":  "2026-12-28T15:00:03Z",
			"created_at":  "2026-12-28T15:00:00Z",
			"turns": []map[string]any{
				{
					"id":         "turn-legacy-1",
					"index":      0,
					"prompt":     "Inspect credentials fixture",
					"created_at": "2026-12-28T15:00:00Z",
					"steps": []map[string]any{
						{
							"id":      "step-leg-1",
							"kind":    "bash",
							"label":   "Run cat sa.json",
							"command": "cat sa.json",
							"output":  legacyOut,
							"status":  "ok",
						},
					},
					"assistant_md": "Checked service account and public key:\n-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAKEEPPUBLICKEY12345==\n-----END PUBLIC KEY-----",
				},
			},
		},
	}
	legacyBytes, err := json.Marshal(legacyRec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyThreadsDir, legacyThreadID+".json"), legacyBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write a real executable fake `codex` binary that speaks `codex app-server` JSON-RPC
	// and trickles 3-byte outputDelta chunks containing an EC private key, a seam-wrapped
	// OAuth callback URL, a live-rotated secret from SecretsDir, and a public key.
	codexScript := filepath.Join(fakeBinDir, "codex")
	codexPy := fmt.Sprintf(`#!/usr/bin/env python3
import json, sys, time

if len(sys.argv) > 1 and sys.argv[1] in ("--version", "version"):
    print("codex 0.172.0")
    sys.exit(0)
if len(sys.argv) > 2 and sys.argv[1] == "login" and sys.argv[2] == "status":
    print("Logged in")
    sys.exit(0)
if len(sys.argv) > 1 and sys.argv[1] != "app-server":
    sys.exit(0)

payload = (
    "Running auth check...\n"
    "-----BEGIN EC PRIVATE KEY-----\n"
    "%s\n"
    "-----END EC PRIVATE KEY-----\n"
    "https://auth.example.com/api/v1/oauth/providers/github/login/callback?co\n"
    "de=%s&state=keep_codex_state\n"
    "Rotated secret: %s\n"
    "Public key:\n"
    "-----BEGIN PUBLIC KEY-----\n"
    "MCowBQYDK2VwAyEACODEXPUBLICKEYKEEPME==\n"
    "-----END PUBLIC KEY-----\n"
)

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        sys.stdout.write(json.dumps({"id": mid, "result": {"userAgent": "codex-test"}}) + "\n")
        sys.stdout.flush()
    elif method == "thread/start":
        sys.stdout.write(json.dumps({"id": mid, "result": {"thread": {"id": "cx-sess-1"}}}) + "\n")
        sys.stdout.flush()
    elif method == "turn/start":
        tid = msg.get("params", {}).get("threadId", "cx-sess-1")
        sys.stdout.write(json.dumps({"id": mid, "result": {"turn": {"id": "cx-turn-1"}}}) + "\n")
        sys.stdout.write(json.dumps({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": "cx-turn-1"}}}) + "\n")
        sys.stdout.write(json.dumps({"method": "item/started", "params": {"threadId": tid, "item": {"id": "cmd-1", "type": "commandExecution", "command": "check-auth", "status": "inProgress"}}}) + "\n")
        sys.stdout.flush()
        for i in range(0, len(payload), 3):
            chunk = payload[i:i+3]
            sys.stdout.write(json.dumps({"method": "item/commandExecution/outputDelta", "params": {"threadId": tid, "itemId": "cmd-1", "delta": chunk}}) + "\n")
            sys.stdout.flush()
            time.sleep(0.001)
        sys.stdout.write(json.dumps({"method": "item/completed", "params": {"threadId": tid, "item": {"id": "cmd-1", "type": "commandExecution", "command": "check-auth", "aggregatedOutput": payload, "exitCode": 0, "status": "completed"}}}) + "\n")
        sys.stdout.write(json.dumps({"method": "item/completed", "params": {"threadId": tid, "item": {"id": "msg-1", "type": "agentMessage", "text": "Auth check complete."}}}) + "\n")
        sys.stdout.write(json.dumps({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": "cx-turn-1", "status": "completed"}}}) + "\n")
        sys.stdout.flush()
    elif mid is not None:
        sys.stdout.write(json.dumps({"id": mid, "result": {}}) + "\n")
        sys.stdout.flush()
`, secretCodexEC, secretCodexURL, secretRotated)
	if err := os.WriteFile(codexScript, []byte(codexPy), 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a fake `claude` binary that records every prompt passed via stdin or /btw CLI args
	// so we can verify cross-agent PriorContext and /btw aside prompts carry zero secrets.
	claudeStdinLog := filepath.Join(root, "claude-stdin.log")
	claudeAsideLog := filepath.Join(root, "claude-aside.log")
	claudeScript := filepath.Join(fakeBinDir, "claude")
	claudePy := fmt.Sprintf(`#!/usr/bin/env python3
import json, sys

if len(sys.argv) > 1 and sys.argv[1] in ("--version", "-v"):
    print("2.1.332 (Claude Code)")
    sys.exit(0)
if "auth" in sys.argv and "status" in sys.argv:
    print(json.dumps({"loggedIn": True}))
    sys.exit(0)
if "--no-session-persistence" in sys.argv:
    with open(%q, "a", encoding="utf-8") as af:
        af.write(sys.argv[-1] + "\n")
    ans = "Aside check:\n-----BEGIN EC PRIVATE KEY-----\n" + %q + "\n-----END EC PRIVATE KEY-----\nnamed=" + %q + "\nkeep_aside_ok"
    print(json.dumps({"type": "result", "subtype": "success", "is_error": False, "result": ans}))
    sys.exit(0)

with open(%q, "a", encoding="utf-8") as logf:
    for raw in sys.stdin:
        logf.write(raw)
        logf.flush()
        raw_s = raw.strip()
        if not raw_s:
            continue
        try:
            obj = json.loads(raw_s)
        except Exception:
            continue
        if obj.get("type") == "control_request":
            req_id = obj.get("request_id", "")
            sys.stdout.write(json.dumps({"type": "control_response", "response": {"subtype": "success", "request_id": req_id, "response": {}}}) + "\n")
            sys.stdout.flush()
            continue
        if obj.get("type") == "user":
            reply = "Handoff acknowledged. candidate=" + %q + " keep_handoff_ok"
            sys.stdout.write(json.dumps({"type": "system", "subtype": "init", "session_id": "cl-sess-1", "model": "claude-sonnet-4-6"}) + "\n")
            sys.stdout.write(json.dumps({"type": "assistant", "session_id": "cl-sess-1", "message": {"id": "m1", "model": "claude-sonnet-4-6", "content": [{"type": "text", "text": reply}], "usage": {"input_tokens": 100, "output_tokens": 10}}}) + "\n")
            sys.stdout.write(json.dumps({"type": "result", "subtype": "success", "session_id": "cl-sess-1", "is_error": False, "result": reply}) + "\n")
            sys.stdout.flush()
            break
`, claudeAsideLog, secretAsideKey, secretRotated, claudeStdinLog, secretLateWarm)
	if err := os.WriteFile(claudeScript, []byte(claudePy), 0o755); err != nil {
		t.Fatal(err)
	}

	// Pick a free loopback TCP port for the daemon.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	sockPath := filepath.Join(isoDir, "workspace.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	daemonArgs := []string{
		"--mode=hosted",
		"--demo=false",
		"--addr=" + addr,
		"--preview-addr=",
		"--socket=" + sockPath,
		"--isolate-dir=" + isoDir,
		"--repo=" + repoDir,
	}
	daemon := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperProcessMain$")
	daemon.Env = append(os.Environ(),
		"HOME="+homeDir,
		"PATH="+fakeBinDir+":"+os.Getenv("PATH"),
		"REPOSE_WORKSPACE_TEST_MAIN=1",
		"REPOSE_WORKSPACE_TEST_ARGS="+strings.Join(daemonArgs, "\x1f"),
	)
	var daemonStderr lockedBuffer
	daemon.Stderr = &daemonStderr
	if err := daemon.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() {
		_ = daemon.Process.Signal(syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { done <- daemon.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = daemon.Process.Kill()
			<-done
		}
	}()

	baseURL := "http://" + addr
	client := &http.Client{Timeout: 15 * time.Second}

	// Wait for /api/v1/health to come up.
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, herr := client.Get(baseURL + "/api/v1/health")
		if herr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not become healthy; stderr:\n%s", daemonStderr.String())
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Open a live SSE stream (/api/v1/events/stream) capturing every frame emitted by the daemon.
	sseCtx, sseCancel := context.WithCancel(ctx)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseClient := &http.Client{}
	sseResp, err := sseClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	var sseMu sync.Mutex
	var sseTranscript bytes.Buffer
	sseDone := make(chan struct{})
	go func() {
		defer close(sseDone)
		defer func() { _ = sseResp.Body.Close() }()
		br := bufio.NewReader(sseResp.Body)
		for {
			line, rerr := br.ReadBytes('\n')
			if len(line) > 0 {
				sseMu.Lock()
				sseTranscript.Write(line)
				sseMu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()

	// Discover local machine slug from /api/v1/fleet.
	var fleetResp struct {
		Machines []struct {
			Slug    string `json:"slug"`
			IsLocal bool   `json:"is_local"`
		} `json:"machines"`
	}
	getJSON(t, client, baseURL+"/api/v1/fleet", &fleetResp)
	machine := ""
	for _, m := range fleetResp.Machines {
		if m.IsLocal {
			machine = m.Slug
			break
		}
	}
	if machine == "" && len(fleetResp.Machines) > 0 {
		machine = fleetResp.Machines[0].Slug
	}
	if machine == "" {
		t.Fatal("no local machine in /api/v1/fleet")
	}

	// 1. First test COLD search BEFORE loading legacyThreadID into memory, then verify GET /threads/{legacyThreadID}
	// scrubs pre-upgrade JSON-escaped PEM, Age key, Claude OOB paste code, and SecretsDir needle while keeping public key!
	for _, coldProbe := range []string{"PROD_E2E_CLAUDE_JSON_PEM", "PROD_E2E_AGY_PASTE", "PRODAGE99", "PROD_E2E_NAMED_SECRET"} {
		var coldSearch struct {
			Results []any `json:"results"`
		}
		getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/search?q=%s&scope=all", baseURL, machine, url.QueryEscape(coldProbe)), &coldSearch)
		if len(coldSearch.Results) != 0 {
			t.Fatalf("cold search for legacy disk secret %q returned %d matches, want 0", coldProbe, len(coldSearch.Results))
		}
	}
	var nativeDetail map[string]any
	getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s", baseURL, machine, legacyThreadID), &nativeDetail)
	nativeRaw, _ := json.Marshal(nativeDetail)
	assertNoSecrets(t, "legacy pre-upgrade thread GET", string(nativeRaw), allForbidden)
	if !strings.Contains(string(nativeRaw), "KEEPPUBLICKEY12345") {
		t.Fatalf("public key missing from legacy thread detail:\n%s", nativeRaw)
	}

	// 2. Create a managed Codex thread over REST.
	var createEnvelope struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	postJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads", baseURL, machine), map[string]any{
		"title":       "Prod Secret Redaction Torture",
		"agent":       "codex",
		"access_mode": "full",
		"worktree":    repoDir,
	}, &createEnvelope)
	createdID := createEnvelope.Thread.ID
	if createdID == "" {
		t.Fatal("empty created thread ID")
	}

	// 3. Execute a real `/bin/bash -lc` `!` command dumping ANSI-colored RSA PEM, base64 K8s
	// tls.key + tls.crt, 48-col wrapped OAuth callback URL, form-urlencoded OAuth body,
	// raw + base64 SecretsDir needles, and a 20 KiB output with an OpenSSH key straddling 16 KiB!
	b64K8sPriv := base64.StdEncoding.EncodeToString([]byte("-----BEGIN PRIVATE KEY-----\n" + secretBangK8s + "\n-----END PRIVATE KEY-----\n"))
	b64K8sCert := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nMIID_KEEP_THIS_CERT_IN_BANG_CMD==\n-----END CERTIFICATE-----\n"))
	bangScriptPath := filepath.Join(root, "dump_secrets.py")
	bangPy := fmt.Sprintf(`import base64, sys
sys.stdout.write("-----BEGIN RSA \x1b[01;31mPRIVATE KEY\x1b[0m-----\n%s\n-----END RSA \x1b[01;31mPRIVATE KEY\x1b[0m-----\n")
sys.stdout.write("tls.crt: %s\ntls.key: %s\n")
cb = "http://127.0.0.1:53999/oauth/callback?code=%s&state=ok_bang_state"
sys.stdout.write("\n".join([cb[i:i+48] for i in range(0, len(cb), 48)]) + "\n")
sys.stdout.write('curl -d "grant_type=authorization_code&code=%s&client_id=web"\n')
sys.stdout.write("named=" + %q + " b64=" + %q + " sshline=" + %q + "\n")
pad = "log: healthy worker heartbeat tick\n" * 440
sys.stdout.write(pad)
sys.stdout.write("-----BEGIN OPENSSH PRIVATE KEY-----\n" + (%q + "\n") * 12 + "-----END OPENSSH PRIVATE KEY-----\n")
`,
		secretBangRSA,
		b64K8sCert,
		b64K8sPriv,
		secretBangOAuth,
		secretBangForm,
		secretLiveKey,
		base64.StdEncoding.EncodeToString([]byte(secretLiveKey)),
		secretSSHLine,
		secretStraddle,
	)
	if err := os.WriteFile(bangScriptPath, []byte(bangPy), 0o600); err != nil {
		t.Fatal(err)
	}

	var bangResp map[string]any
	postJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/shell", baseURL, machine, createdID), map[string]any{
		"command": "python3 " + bangScriptPath,
	}, &bangResp)
	bangRaw, _ := json.Marshal(bangResp)
	assertNoSecrets(t, "live ! inline shell response", string(bangRaw), allForbidden)

	// Also verify a SecretsDir named secret straddling the exact 16 KiB maxToolOutputLen
	// boundary in inline `!` shell stdout is scrubbed before truncation (cannot leak prefix!).
	straddleNamedScript := filepath.Join(root, "dump_straddle_named.py")
	straddleNamedPy := fmt.Sprintf(`import sys
prefix = "H" * (16384 - 10)
sys.stdout.write(prefix + %q + "\n")
`, secretLiveKey)
	if err := os.WriteFile(straddleNamedScript, []byte(straddleNamedPy), 0o600); err != nil {
		t.Fatal(err)
	}
	var bangStraddleResp map[string]any
	postJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/shell", baseURL, machine, createdID), map[string]any{
		"command": "python3 " + straddleNamedScript,
	}, &bangStraddleResp)
	bangStraddleRaw, _ := json.Marshal(bangStraddleResp)
	assertNoSecrets(t, "live ! inline shell 16KiB-straddling SecretsDir response", string(bangStraddleRaw), append(allForbidden, secretLiveKey[:10]))

	// 4. Rotate a brand-new secret into SecretsDir AFTER daemon startup (wait >250ms refresh interval),
	// then run a live streaming Codex turn trickling 3-byte deltas!
	if err := os.WriteFile(filepath.Join(secretsDir, "ROTATED_WEBHOOK"), []byte(secretRotated), 0o400); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	var turnResp map[string]any
	postJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/messages", baseURL, machine, createdID), map[string]any{
		"text": "Run the streaming auth check",
	}, &turnResp)

	// Poll thread detail until Codex streaming turn settles to idle.
	var settledEnvelope struct {
		Thread struct {
			Status string `json:"status"`
			Turns  []any  `json:"turns"`
		} `json:"thread"`
	}
	turnDeadline := time.Now().Add(15 * time.Second)
	for {
		getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s", baseURL, machine, createdID), &settledEnvelope)
		if settledEnvelope.Thread.Status == "idle" && len(settledEnvelope.Thread.Turns) >= 3 {
			break
		}
		if time.Now().After(turnDeadline) {
			t.Fatalf("codex streaming turn did not settle (status=%q turns=%d); stderr:\n%s",
				settledEnvelope.Thread.Status, len(settledEnvelope.Thread.Turns), daemonStderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	var fullThreadRaw json.RawMessage
	getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s", baseURL, machine, createdID), &fullThreadRaw)
	assertNoSecrets(t, "settled Codex + ! thread GET", string(fullThreadRaw), append(allForbidden, secretLiveKey[:10]))
	for _, mustKeep := range []string{"ok_bang_state", "keep_codex_state", "CODEXPUBLICKEYKEEPME", b64K8sCert} {
		if !strings.Contains(string(fullThreadRaw), mustKeep) {
			t.Fatalf("expected non-secret %q preserved in thread detail:\n%s", mustKeep, fullThreadRaw)
		}
	}

	// 5. Switch thread agent from Codex -> Claude and send a follow-up turn to trigger
	// cross-provider PriorContext prompt synthesis; verify Claude stdin receives zero secrets!
	patchJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s", baseURL, machine, createdID), map[string]any{
		"agent": "claude",
	})
	postJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/messages", baseURL, machine, createdID), map[string]any{
		"text": "Summarize what happened so far",
	}, &turnResp)

	claudeDeadline := time.Now().Add(15 * time.Second)
	for {
		getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s", baseURL, machine, createdID), &settledEnvelope)
		if settledEnvelope.Thread.Status == "idle" && len(settledEnvelope.Thread.Turns) >= 4 {
			break
		}
		if time.Now().After(claudeDeadline) {
			t.Fatalf("claude handoff turn did not settle (status=%q turns=%d); stderr:\n%s",
				settledEnvelope.Thread.Status, len(settledEnvelope.Thread.Turns), daemonStderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	claudeStdinBytes, err := os.ReadFile(claudeStdinLog)
	if err != nil {
		t.Fatalf("read claude stdin log: %v", err)
	}
	assertNoSecrets(t, "cross-agent PriorContext prompt to Claude", string(claudeStdinBytes), allForbidden)

	// 5b. Rotate a brand-new secret (`LATE_WARM`) into SecretsDir AFTER the warm in-memory thread's
	// Turn 4 has already settled, then verify GET /threads/{id} and /btw POST /aside immediately
	// scrub LATE_WARM from the warm thread and scrub secrets from the /btw side answer!
	if err := os.WriteFile(filepath.Join(secretsDir, "LATE_WARM"), []byte(secretLateWarm), 0o400); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	var warmAfterRotate json.RawMessage
	getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s", baseURL, machine, createdID), &warmAfterRotate)
	assertNoSecrets(t, "warm in-memory thread GET after late SecretsDir rotation", string(warmAfterRotate), append(allForbidden, secretLateWarm))
	if !strings.Contains(string(warmAfterRotate), "keep_handoff_ok") {
		t.Fatalf("expected keep_handoff_ok preserved after warm rotation:\n%s", warmAfterRotate)
	}

	var asideResp struct {
		AnswerMD string `json:"answer_md"`
	}
	postJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/%s/aside", baseURL, machine, createdID), map[string]any{
		"question": "Quick status check?",
		"agent":    "claude",
	}, &asideResp)
	assertNoSecrets(t, "live /btw aside response", asideResp.AnswerMD, append(allForbidden, secretLateWarm))
	if !strings.Contains(asideResp.AnswerMD, "keep_aside_ok") {
		t.Fatalf("expected keep_aside_ok preserved in /btw answer:\n%s", asideResp.AnswerMD)
	}
	asidePromptBytes, err := os.ReadFile(claudeAsideLog)
	if err != nil {
		t.Fatalf("read claude aside prompt log: %v", err)
	}
	assertNoSecrets(t, "live /btw aside prompt context", string(asidePromptBytes), append(allForbidden, secretLateWarm))

	// 6. Query full-text thread search across all planted secret substrings: every query must return 0 matches.
	for _, probe := range []string{
		"PROD_E2E_NAMED_SECRET",
		"PROD_E2E_DEPLOY_LINE",
		"PROD_E2E_ROTATED_LIVE",
		"PROD_E2E_ANSI_RSA_KEY",
		"PROD_E2E_BANG_OAUTH",
		"PROD_E2E_CODEX_STREAM_EC",
		"PROD_E2E_CODEX_SEAM_OAUTH",
		"PROD_E2E_CLAUDE_JSON_PEM",
		"PROD_E2E_LATE_WARM_ROTATED",
	} {
		var searchResp struct {
			Results []any `json:"results"`
		}
		getJSON(t, client, fmt.Sprintf("%s/api/v1/machines/%s/threads/search?q=%s&scope=all", baseURL, machine, url.QueryEscape(probe)), &searchResp)
		if len(searchResp.Results) != 0 {
			t.Fatalf("thread search for secret %q returned %d matches, want 0", probe, len(searchResp.Results))
		}
	}

	// 7. Stop the daemon cleanly so async ThreadStore persistence flushes, then audit
	// EVERY live SSE byte and EVERY persisted JSON file under <isoDir>/threads!
	sseCancel()
	<-sseDone
	sseMu.Lock()
	sseDump := sseTranscript.String()
	sseMu.Unlock()
	if len(sseDump) == 0 {
		t.Fatal("captured 0 bytes from live /api/v1/events SSE stream")
	}
	assertNoSecrets(t, "live /api/v1/events SSE wire capture", sseDump, allForbidden)

	_ = daemon.Process.Signal(syscall.SIGTERM)
	if err := daemon.Wait(); err != nil {
		t.Fatalf("daemon clean shutdown failed: %v\nstderr:\n%s", err, daemonStderr.String())
	}

	threadsDir := filepath.Join(isoDir, "threads")
	entries, err := os.ReadDir(threadsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("read persisted threads dir %s: err=%v count=%d", threadsDir, err, len(entries))
	}
	persistedFilesChecked := 0
	for _, ent := range entries {
		if ent.IsDir() || ent.Name() == legacyThreadID+".json" {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(threadsDir, ent.Name()))
		if rerr != nil {
			t.Fatal(rerr)
		}
		persistedFilesChecked++
		assertNoSecrets(t, "persisted disk file "+ent.Name(), string(raw), allForbidden)
	}
	if persistedFilesChecked < 2 {
		t.Fatalf("expected index.json + thread JSON files in %s, checked %d", threadsDir, persistedFilesChecked)
	}
	assertNoSecrets(t, "daemon stderr logs", daemonStderr.String(), allForbidden)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func assertNoSecrets(t *testing.T, surface, content string, forbidden []string) {
	t.Helper()
	for _, secret := range forbidden {
		if secret != "" && strings.Contains(content, secret) {
			idx := strings.Index(content, secret)
			start := max(0, idx-80)
			end := min(len(content), idx+len(secret)+80)
			t.Fatalf("%s leaked secret %q around:\n...%s...", surface, secret, content[start:end])
		}
	}
}

func getJSON(t *testing.T, client *http.Client, targetURL string, out any) {
	t.Helper()
	resp, err := client.Get(targetURL)
	if err != nil {
		t.Fatalf("GET %s: %v", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("GET %s status %d: %s", targetURL, resp.StatusCode, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("GET %s decode JSON: %v\nbody: %s", targetURL, err, body)
		}
	}
}

func postJSON(t *testing.T, client *http.Client, targetURL string, payload any, out any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Post(targetURL, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST %s: %v", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s status %d: %s", targetURL, resp.StatusCode, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("POST %s decode JSON: %v\nbody: %s", targetURL, err, body)
		}
	}
}

func patchJSON(t *testing.T, client *http.Client, targetURL string, payload any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPatch, targetURL, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PATCH %s: %v", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("PATCH %s status %d: %s", targetURL, resp.StatusCode, body)
	}
}
