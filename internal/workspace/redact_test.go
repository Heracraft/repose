package workspace

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRedactSecretsPEMAndNonPEMPrivateKeys(t *testing.T) {
	t.Parallel()

	rsaBody := "MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGy0AHB7M5f6kP2PLANTEDSECRET1\n" +
		"7QIDAQABAoIBAQCfb892kLp9v3PLANTEDSECRET2mN8xVqW9K2zL0pQ7rS5tU3vW1xYz\n"
	rsaPEM := "-----BEGIN RSA PRIVATE KEY-----\n" + rsaBody + "-----END RSA PRIVATE KEY-----"
	opensshPEM := "-----BEGIN OPENSSH PRIVATE KEY-----\r\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQPLANTEDSSHKEY\r\n-----END OPENSSH PRIVATE KEY-----"
	pgpPriv := "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\nlQdGBGZPLANTEDPGPSECRETKEYMATERIAL9988776655==\n=abcd\n-----END PGP PRIVATE KEY BLOCK-----"
	genericKey := "-----BEGIN KEY-----\nRAW_SYMMETRIC_PLANTED_KEY_MATERIAL_991122\n-----END KEY-----"

	for name, in := range map[string]string{
		"rsa":     "before\n" + rsaPEM + "\nafter",
		"openssh": opensshPEM,
		"pgp":     pgpPriv,
		"generic": genericKey,
	} {
		got := RedactSecrets(in)
		for _, secret := range []string{"PLANTEDSECRET1", "PLANTEDSECRET2", "PLANTEDSSHKEY", "PLANTEDPGPSECRET", "RAW_SYMMETRIC_PLANTED"} {
			if strings.Contains(got, secret) {
				t.Fatalf("%s leaked secret %q in %q", name, secret, got)
			}
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("%s missing [REDACTED] marker: %q", name, got)
		}
		// Idempotency check.
		if twice := RedactSecrets(got); twice != got {
			t.Fatalf("%s not idempotent:\nfirst:  %q\nsecond: %q", name, got, twice)
		}
	}

	// Combined certificate + private key: certificate and public keys must stay byte-for-byte intact.
	pubPEM := "-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAJrQLj5P/89iXES9+vFgrIy29clF9CC/oPPsw3c5D0bs=\n-----END PUBLIC KEY-----"
	pgpPub := "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQINBGZPUBLICKEYMATERIALKEEPME==\n-----END PGP PUBLIC KEY BLOCK-----"
	certPEM := "-----BEGIN CERTIFICATE-----\nMIIDXTCCAkWgAwIBAgIJALaKEEPTHISCERTBODY==\n-----END CERTIFICATE-----"
	combined := pubPEM + "\n" + pgpPub + "\n" + certPEM + "\n" + rsaPEM
	gotCombined := RedactSecrets(combined)
	if !strings.Contains(gotCombined, pubPEM) {
		t.Fatalf("public key was mutated:\n%s", gotCombined)
	}
	if !strings.Contains(gotCombined, pgpPub) {
		t.Fatalf("PGP public key was mutated:\n%s", gotCombined)
	}
	if !strings.Contains(gotCombined, certPEM) {
		t.Fatalf("certificate was mutated:\n%s", gotCombined)
	}
	if strings.Contains(gotCombined, "PLANTEDSECRET") {
		t.Fatalf("private key leaked in combined bundle:\n%s", gotCombined)
	}

	// Single-line JSON-escaped PEM (such as GCP service-account.json) must scrub key and remain valid JSON.
	saJSON := `{"type":"service_account","private_key":"-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgPLANTEDJSONKEY12345\n-----END PRIVATE KEY-----\n","client_email":"svc@example.iam.gserviceaccount.com"}`
	gotJSON := RedactSecrets(saJSON)
	if strings.Contains(gotJSON, "PLANTEDJSONKEY") {
		t.Fatalf("JSON-escaped PEM leaked: %s", gotJSON)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(gotJSON), &parsed); err != nil {
		t.Fatalf("scrubbed JSON became invalid (%v): %s", err, gotJSON)
	}
	if parsed["client_email"] != "svc@example.iam.gserviceaccount.com" {
		t.Fatalf("adjacent JSON field corrupted: %v", parsed)
	}

	// Unclosed / truncated PEM block fails closed.
	truncatedPEM := "header line\n-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIPLANTEDTRUNCATEDECKEY987654321"
	gotTrunc := RedactSecrets(truncatedPEM)
	if strings.Contains(gotTrunc, "PLANTEDTRUNCATEDECKEY") || !strings.Contains(gotTrunc, "[REDACTED (truncated)]") {
		t.Fatalf("truncated PEM did not fail closed: %q", gotTrunc)
	}

	// Age secret key (single-line and wrapped at 80 cols) vs age1... public key.
	agePub := "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
	ageBody := "QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQPLANTED9" // 58 chars
	wrappedAge := "secret=" + "AGE-SECRET-KEY-1" + ageBody[:50] + "\n  " + ageBody[50:] + "\npublic=" + agePub
	gotAge := RedactSecrets(wrappedAge)
	if strings.Contains(gotAge, "QQQQQQ") || strings.Contains(gotAge, "PLANTED9") {
		t.Fatalf("wrapped age secret key leaked: %q", gotAge)
	}
	if !strings.Contains(gotAge, "public="+agePub) {
		t.Fatalf("age public key was mutated: %q", gotAge)
	}

	// PuTTY private key block.
	putty := "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none\nComment: imported\nPublic-Lines: 2\nAAAAC3NzaC1lZDI1NTE5\nPrivate-Lines: 1\nPLANTEDPUTTYPRIVATEKEYLINE==\nPrivate-MAC: 0123456789abcdef\ntrailing ok"
	gotPuTTY := RedactSecrets(putty)
	if strings.Contains(gotPuTTY, "PLANTEDPUTTYPRIVATEKEYLINE") || !strings.Contains(gotPuTTY, "trailing ok") {
		t.Fatalf("PuTTY redaction failed: %q", gotPuTTY)
	}
}

func TestCaptureToolOutputScrubsPEMStraddling16KiBTruncation(t *testing.T) {
	t.Parallel()

	padding := strings.Repeat("log line: normal build output 12345\n", 450) // ~16,200 bytes
	if len(padding) < maxToolOutputLen-300 || len(padding) >= maxToolOutputLen {
		t.Fatalf("unexpected padding length %d", len(padding))
	}
	straddlingKey := "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
		strings.Repeat("b3BlbnNzaC1rZXktPLANTEDSTRADDLEKEY998877665544332211\n", 15) +
		"-----END OPENSSH PRIVATE KEY-----\n"
	raw := padding + straddlingKey

	got := captureToolOutput(raw, maxToolOutputLen)
	if strings.Contains(got, "PLANTEDSTRADDLEKEY") {
		t.Fatalf("PEM key straddling 16 KiB boundary leaked: len=%d tail=%q", len(got), got[max(0, len(got)-300):])
	}
	if len(got) > maxToolOutputLen {
		t.Fatalf("captureToolOutput exceeded maxToolOutputLen: %d > %d", len(got), maxToolOutputLen)
	}
}

func TestRedactSecretsWrappedOAuthCallbacksAndFalsePositiveSafety(t *testing.T) {
	t.Parallel()

	// 1. 48-column mobile tmux hard-wrap across 3 lines.
	fullCB := "http://127.0.0.1:54321/auth/callback?code=4%2F0AanRRrt8x9yZPLANTEDCODE1234567890abcdef&state=st_ok_123&scope=openid+email"
	wrapped48 := hardWrapAt(fullCB, 48)
	got48 := RedactSecrets("pane dump:\n" + wrapped48 + "\ndone")
	if strings.Contains(got48, "PLANTEDCODE") || strings.Contains(got48, "1234567890abcdef") {
		t.Fatalf("48-col wrapped OAuth callback leaked:\n%s", got48)
	}
	if !strings.Contains(got48, "http://127.0.0.1:54321/auth/callback?code=[REDACTED]&state=st_ok_123&scope=openid+email") {
		t.Fatalf("48-col wrapped OAuth callback lost non-secret params:\n%s", got48)
	}

	// 2. Parameter key itself split across 80-col newline seam ("?co\nde=...").
	seamLine1 := "https://app.example.com/api/v1/authentication/providers/google/oauth/callback?co"
	seamLine2 := "de=def50200PLANTEDSEAMTOKEN998877665544332211&state=nonce42"
	gotSeam := RedactSecrets(seamLine1 + "\n" + seamLine2)
	if strings.Contains(gotSeam, "PLANTEDSEAMTOKEN") || !strings.Contains(gotSeam, "?code=[REDACTED]&state=nonce42") {
		t.Fatalf("seam-split ?co\\nde= leaked:\n%s", gotSeam)
	}

	// 3. Implicit/fragment callback with JWT state, refresh_token, access_token wrapped in quotes.
	jwtState := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyLTEyMyIsIm5vbmNlIjoiPLANTEDJWTSTATEIn0.signaturePart123456"
	fragURL := fmt.Sprintf(`Location: "http://localhost:3000/cb#access_token=ya29.a0PLANTEDACCESSTOKEN123456789&refresh_token=1//0gPLANTEDREFRESHTOKEN987654321&state=%s"`, jwtState)
	gotFrag := RedactSecrets(hardWrapAt(fragURL, 76))
	for _, leak := range []string{"PLANTEDACCESSTOKEN", "PLANTEDREFRESHTOKEN", "PLANTEDJWTSTATE"} {
		if strings.Contains(gotFrag, leak) {
			t.Fatalf("wrapped fragment OAuth URL leaked %s:\n%s", leak, gotFrag)
		}
	}

	// 4. Relative server log callback path & backslash-continued curl command.
	relLog := "GET /api/auth/callback/github?code=ghu_PLANTEDGITHUBUSERTOKEN1234567890&state=abc HTTP/1.1"
	if got := RedactSecrets(relLog); strings.Contains(got, "PLANTEDGITHUBUSERTOKEN") || !strings.Contains(got, "code=[REDACTED]&state=abc") {
		t.Fatalf("relative callback path leaked: %s", got)
	}
	curlWrap := "curl \"http://localhost:4173/callback?code=spl_PLANTEDCURLTOKEN1234567890\\\nabcdef9876543210&state=1\""
	if got := RedactSecrets(curlWrap); strings.Contains(got, "PLANTEDCURLTOKEN") || strings.Contains(got, "abcdef9876543210") {
		t.Fatalf("backslash-wrapped curl OAuth URL leaked: %s", got)
	}

	// 5. Standalone wrapped Claude OOB code#state paste code & wrapped JSON token response.
	claudeCode := "Paste code here if prompted > dGhpcyBpcyBhIHZlcnkgbG9uZyBjbGF1ZGUgb2F1dGggPLANTED#c3RhdGVfPLANTED123456"
	if got := RedactSecrets(hardWrapAt(claudeCode, 68)); strings.Contains(got, "PLANTED") || !strings.Contains(got, "[REDACTED OAUTH CODE]") {
		t.Fatalf("wrapped Claude code#state leaked: %s", got)
	}
	wrappedJSONTok := "{\n  \"access_token\": \"eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.PLANTEDJSONACCESSTOKEN\n998877665544332211\",\n  \"token_type\": \"Bearer\"\n}"
	if got := RedactSecrets(wrappedJSONTok); strings.Contains(got, "PLANTEDJSONACCESSTOKEN") || strings.Contains(got, "998877665544332211") {
		t.Fatalf("wrapped JSON access_token leaked: %s", got)
	}

	// 6. False-positive corpus: none of these developer strings may change a single byte.
	cleanCorpus := []string{
		"commit 7b9eb5f4fd467de053c6048fdabbc67f89cb1312\nAuthor: dev <dev@example.com>",
		"/nix/store/ilazks9wgdw6vbc6q8gb2i4by1r1cr73-golangci-lint-2.13.2/bin/golangci-lint",
		`"narHash": "sha256-ilazks9wgdw6vbc6q8gb2i4by1r1cr73abc12345678="`,
		"See https://github.com/Heracraft/repose/blob/main/internal/workspace/runner.go#L5432-L5593",
		"http://localhost:5173/login?error=access_denied&code=401",
		"http://localhost:5173/oauth/callback?error=unsupported_response_type&code=temporarily_unavailable",
		"https://registry.npmjs.org/@sveltejs/kit/-/kit-2.15.0-very-long-tarball-path-that-wraps\n-across-two-lines-without-any-oauth-secrets.tgz",
		`{"access_token": "${ACCESS_TOKEN}", "client_secret": "<YOUR_CLIENT_SECRET>"}`,
		pubKeyFixture(),
	}
	for _, sample := range cleanCorpus {
		if got := RedactSecrets(sample); got != sample {
			t.Fatalf("false positive mutated clean sample:\nin:  %q\ngot: %q", sample, got)
		}
	}
}

func TestStepStreamGateHoldsChunkedSecretsAndStreamsSafeTextLive(t *testing.T) {
	t.Parallel()

	secDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(secDir, "STRIPE_SECRET"), []byte("sk_live_PLANTED_NAMED_SECRET_998877\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	red := NewWorkspaceRedactor(secDir)

	// 1. Safe thinking prose without newline emits immediately.
	gSafe := newStepStreamGate(red)
	if out := gSafe.push("Checking the router "); out != "Checking the router " {
		t.Fatalf("safe prose delayed: got %q", out)
	}

	// 2. Hostile 1-byte, 3-byte, and 13-byte chunking across PEM + wrapped OAuth + named secret + 64 KiB oversized PEM!
	bigPEM := "-----BEGIN PGP PRIVATE KEY BLOCK-----\n" +
		strings.Repeat("PLANTEDBIGSTREAMINGKEYLINE0123456789abcdefghijklmnopqrstuvwxyz\n", 600) + // ~38 KiB > maxStreamHoldBytes (16 KiB)
		"-----END PGP PRIVATE KEY BLOCK-----\n"
	streamDoc := strings.Join([]string{
		"Step 1: ok\n",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktPLANTEDSMALLSTREAMKEY\n-----END OPENSSH PRIVATE KEY-----\n",
		"Callback:\n" + hardWrapAt("http://127.0.0.1:43111/callback?code=4/0AanRRrtPLANTEDSTREAMOAUTH1234567890&state=s1", 52) + "\n",
		"Env leak: sk_live_PLANTED_NAMED_SECRET_998877 end\n",
		bigPEM,
		"All checks complete.\n",
	}, "")

	for _, chunkSize := range []int{1, 3, 13, 64} {
		g := newStepStreamGate(red)
		var allChunks strings.Builder
		for pos := 0; pos < len(streamDoc); pos += chunkSize {
			end := min(len(streamDoc), pos+chunkSize)
			emitted := g.push(streamDoc[pos:end])
			for _, forbidden := range []string{
				"PLANTEDSMALLSTREAMKEY",
				"PLANTEDSTREAMOAUTH",
				"sk_live_PLANTED_NAMED_SECRET_998877",
				"PLANTEDBIGSTREAMINGKEYLINE",
			} {
				if strings.Contains(emitted, forbidden) {
					t.Fatalf("chunkSize=%d leaked %q in live SSE delta %q", chunkSize, forbidden, emitted)
				}
			}
			allChunks.WriteString(emitted)
		}
		tail := g.flush()
		allChunks.WriteString(tail)
		finalOut := allChunks.String()
		for _, forbidden := range []string{
			"PLANTEDSMALLSTREAMKEY",
			"PLANTEDSTREAMOAUTH",
			"sk_live_PLANTED_NAMED_SECRET_998877",
			"PLANTEDBIGSTREAMINGKEYLINE",
		} {
			if strings.Contains(finalOut, forbidden) {
				t.Fatalf("chunkSize=%d leaked %q in final assembled stream:\n%s", chunkSize, forbidden, finalOut)
			}
		}
		if !strings.Contains(finalOut, "Step 1: ok") || !strings.Contains(finalOut, "All checks complete.") {
			t.Fatalf("chunkSize=%d lost surrounding non-secret output:\n%s", chunkSize, finalOut)
		}
	}
}

func TestSecretsDirRotationBase64AndDeletion(t *testing.T) {
	t.Parallel()

	secDir := t.TempDir()
	multiPEM := "-----BEGIN CUSTOM THING-----\nLINE_ONE_PLANTED_MULTI_SECRET_111\nLINE_TWO_PLANTED_MULTI_SECRET_222\n-----END CUSTOM THING-----\n"
	apiTok := "custom_opaque_PLANTED_ROTATABLE_887766"
	if err := os.WriteFile(filepath.Join(secDir, "MULTI"), []byte(multiPEM), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "API_TOK"), []byte(apiTok), 0o400); err != nil {
		t.Fatal(err)
	}

	red := NewWorkspaceRedactor(secDir)
	b64 := base64.StdEncoding.EncodeToString([]byte(apiTok))
	sample := fmt.Sprintf("raw=%s b64=%s line2=LINE_TWO_PLANTED_MULTI_SECRET_222", apiTok, b64)
	got := red.Redact(sample)
	if strings.Contains(got, apiTok) || strings.Contains(got, b64) || strings.Contains(got, "LINE_TWO_PLANTED_MULTI_SECRET_222") {
		t.Fatalf("SecretsDir needles failed to scrub raw/base64/multiline: %q", got)
	}

	// Remove API_TOK and force refresh past secretRefreshMinInterval: deleted secret leaves the needle ring.
	if err := os.Remove(filepath.Join(secDir, "API_TOK")); err != nil {
		t.Fatal(err)
	}
	red.lastCheckNano.Store(time.Now().Add(-time.Second).UnixNano())
	afterDelete := red.Redact("raw=" + apiTok)
	if afterDelete != "raw="+apiTok {
		t.Fatalf("deleted secret remained cached in needle ring: got %q", afterDelete)
	}
}

func TestCleanOutputZeroAllocations(t *testing.T) {
	sample := "=== RUN   TestRouter\n--- PASS: TestRouter (0.01s)\nPASS\nok  \tgithub.com/heracraft/repose/internal/router\t0.042s\n"
	allocs := testing.AllocsPerRun(200, func() {
		if got := RedactSecrets(sample); got != sample {
			t.Fatal("unexpected mutation")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocations on clean tool output, got %v", allocs)
	}
}

func TestProductionHardeningANSIBase64K8sAndFormOAuth(t *testing.T) {
	t.Parallel()

	// 1. ANSI-colored grep --color=always splitting "PRIVATE KEY", "code=", and SecretsDir needle,
	// while clean ANSI-colored test output keeps its escape codes byte-for-byte.
	secDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(secDir, "WEBHOOK_KEY"), []byte("whsec_ANSI_PLANTED_SECRET_998877"), 0o400); err != nil {
		t.Fatal(err)
	}
	red := NewWorkspaceRedactor(secDir)

	cleanANSI := "\x1b[32m✓ PASS\x1b[0m src/router.test.ts (14 tests)\n"
	if got := red.Redact(cleanANSI); got != cleanANSI {
		t.Fatalf("clean ANSI output lost color codes: got %q, want %q", got, cleanANSI)
	}

	ansiGrep := strings.Join([]string{
		"-----BEGIN RSA \x1b[01;31m\x1b[KPRIVATE KEY\x1b[m\x1b[K-----",
		"MIIEpAIBAAKCAQEA_PLANTED_ANSI_PEM_BODY_12345",
		"-----END RSA \x1b[01;31m\x1b[KPRIVATE KEY\x1b[m\x1b[K-----",
		"http://localhost:3000/callback?\x1b[01;31mcode\x1b[0m=4/0AanRRrt_PLANTED_ANSI_OAUTH_123456&state=ok",
		"env: \x1b[31mwhsec_ANSI\x1b[0m_PLANTED_SECRET_998877",
		"\x1b]8;;http://127.0.0.1:4173/cb?code=gho_PLANTED_OSC8_OAUTH_1234567890abcdef\x1b\\Click callback\x1b]8;;\x1b\\",
	}, "\n")
	gotANSI := red.Redact(ansiGrep)
	for _, leak := range []string{"PLANTED_ANSI_PEM_BODY", "PLANTED_ANSI_OAUTH", "whsec_ANSI_PLANTED_SECRET_998877", "PLANTED_OSC8_OAUTH"} {
		if strings.Contains(gotANSI, leak) {
			t.Fatalf("ANSI escape bypass leaked %q:\n%s", leak, gotANSI)
		}
	}

	// Also verify 1-byte streaming of ANSI-colored grep PEM through stepStreamGate.
	g := newStepStreamGate(red)
	var streamed strings.Builder
	for i := 0; i < len(ansiGrep); i++ {
		chunk := g.push(ansiGrep[i : i+1])
		for _, leak := range []string{"PLANTED_ANSI_PEM_BODY", "PLANTED_ANSI_OAUTH", "PLANTED_SECRET_998877", "PLANTED_OSC8_OAUTH"} {
			if strings.Contains(chunk, leak) {
				t.Fatalf("1-byte ANSI stream leaked %q in live delta %q", leak, chunk)
			}
		}
		streamed.WriteString(chunk)
	}
	streamed.WriteString(g.flush())

	// 2. Kubernetes Secret YAML / kubeconfig base64 PEM private key vs base64 certificate & public key.
	b64Priv := base64.StdEncoding.EncodeToString([]byte("-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBg_PLANTED_K8S_TLS_KEY\n-----END PRIVATE KEY-----\n"))
	b64Cert := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nMIIDXTCCAkWgAwIBAgIJA_KEEP_THIS_K8S_CERT\n-----END CERTIFICATE-----\n"))
	k8sYAML := fmt.Sprintf("apiVersion: v1\nkind: Secret\ndata:\n  tls.crt: %s\n  tls.key: %s\n", b64Cert, hardWrapAt(b64Priv, 60))
	gotK8s := RedactSecrets(k8sYAML)
	if strings.Contains(gotK8s, b64Priv[:32]) || !strings.Contains(gotK8s, "[REDACTED BASE64 PRIVATE KEY]") {
		t.Fatalf("base64 K8s tls.key leaked:\n%s", gotK8s)
	}
	if !strings.Contains(gotK8s, "tls.crt: "+b64Cert) {
		t.Fatalf("base64 K8s tls.crt certificate was falsely redacted:\n%s", gotK8s)
	}

	// 3. Bare form-urlencoded OAuth token exchange payload (without http://), wrapped at 64 cols.
	formBody := `curl -d "grant_type=authorization_code&code=spl_PLANTED_FORM_EXCHANGE_CODE_1234567890&client_id=repose-cli&redirect_uri=http%3A%2F%2F127.0.0.1%3A9999%2Fcb"`
	gotForm := RedactSecrets(hardWrapAt(formBody, 64))
	if strings.Contains(gotForm, "PLANTED_FORM_EXCHANGE_CODE") || !strings.Contains(gotForm, "code=[REDACTED]&client_id=repose-cli") {
		t.Fatalf("wrapped form-urlencoded OAuth body leaked:\n%s", gotForm)
	}

	// 4. Live external TranscriptScanner session (mtime = now -> live == true) scrubs both
	// tool outputs and AssistantMD against SecretsDir and PEM patterns.
	homeDir := t.TempDir()
	extSecDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(extSecDir, "EXT_API"), []byte("rk_live_PLANTED_EXT_SCANNER_778899"), 0o400); err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(homeDir, ".claude", "projects", "-ext")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nowTS := time.Now().UTC().Format(time.RFC3339)
	jsonl := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","sessionId":"ext-live-01","cwd":%q,"timestamp":%q,"message":{"role":"user","content":"Check key"}}`, homeDir, nowTS),
		fmt.Sprintf(`{"type":"assistant","sessionId":"ext-live-01","cwd":%q,"timestamp":%q,"message":{"id":"m1","model":"claude-sonnet-4-6","role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"cat k"}},{"type":"text","text":"Reply:\n-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEI_PLANTED_EXT_PEM\n-----END EC PRIVATE KEY-----\nnamed=rk_live_PLANTED_EXT_SCANNER_778899\nkeep_ext_ok"}]}}`, homeDir, nowTS),
		fmt.Sprintf(`{"type":"user","sessionId":"ext-live-01","cwd":%q,"timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"named=rk_live_PLANTED_EXT_SCANNER_778899"}]}}`, homeDir, nowTS),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "ext-live-01.jsonl"), []byte(jsonl), 0o600); err != nil {
		t.Fatal(err)
	}
	scanner := NewTranscriptScanner(homeDir)
	scanner.SetRedactor(NewWorkspaceRedactor(extSecDir))
	extDetail, ok := scanner.LoadLocalDetail("kanali", "ext-live-01", nil, homeDir)
	if !ok || len(extDetail.Turns) == 0 {
		t.Fatalf("LoadLocalDetail failed: ok=%v turns=%d", ok, len(extDetail.Turns))
	}
	if strings.Contains(extDetail.Turns[0].AssistantMD, "PLANTED_EXT_PEM") ||
		strings.Contains(extDetail.Turns[0].AssistantMD, "PLANTED_EXT_SCANNER") ||
		strings.Contains(extDetail.Turns[0].Steps[0].Output, "PLANTED_EXT_SCANNER") {
		t.Fatalf("live external transcript leaked secret: assistant=%q step=%q", extDetail.Turns[0].AssistantMD, extDetail.Turns[0].Steps[0].Output)
	}
	if !strings.Contains(extDetail.Turns[0].AssistantMD, "keep_ext_ok") {
		t.Fatalf("expected keep_ext_ok preserved in external transcript: %q", extDetail.Turns[0].AssistantMD)
	}
}

func hardWrapAt(s string, width int) string {
	var parts []string
	for len(s) > width {
		parts = append(parts, s[:width])
		s = s[width:]
	}
	if s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n")
}

func pubKeyFixture() string {
	return "const releaseKey = `-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAJrQLj5P/89iXES9+vFgrIy29clF9CC/oPPsw3c5D0bs=\n-----END PUBLIC KEY-----`"
}

func TestRedactSecretsLargeMixedWorkloadAndASCIIFold(t *testing.T) {
	t.Parallel()

	// Verify indexFoldASCII across anchor-byte, all-letter, and boundary cases.
	for _, tc := range []struct {
		haystack string
		needle   string
		want     int
	}{
		{"", "", 0},
		{"abc", "", 0},
		{"ab", "abc", -1},
		{"foo -----BEGIN RSA PRIVATE KEY-----", "-----begin ", 4},
		{"see LocalHost:8080/callback", "localhost:", 4},
		{"x=AGE-SECRET-KEY-1QQQ", "age-secret-key-1", 2},
		{"header: Authorization_Code=1", "authorization_code", 8},
		{"no match with \x00 or \xff", "token", -1},
		{"my ToKeN here", "token", 3},
	} {
		if got := indexFoldASCII(tc.haystack, tc.needle); got != tc.want {
			t.Fatalf("indexFoldASCII(%q, %q) = %d, want %d", tc.haystack, tc.needle, got, tc.want)
		}
	}

	// Build a ~2 MB realistic agent output mixing Markdown tables, headings, Go code,
	// normal links, and planted secrets (including a Claude paste code after an earlier '#').
	var b strings.Builder
	b.Grow(2 << 20)
	chunk := strings.Join([]string{
		"### Build summary (#291)",
		"| file | status | link |",
		"|------|--------|------|",
		"| internal/workspace/redact.go | PASS | https://github.com/Heracraft/repose/pull/291 |",
		"if err := run(&cfg); err != nil && cfg.Code == 0 { log.Printf(\"file:///home/dev/kanali/main.go:42 token count=%d\", n) }",
		"2026-12-29T10:00:00Z ok github.com/heracraft/repose/internal/workspace 0.42s",
	}, "\n") + "\n"
	for b.Len() < 2<<20 {
		b.WriteString(chunk)
	}
	b.WriteString("callback: http://localhost:4173/api/oauth2callback?code=4/0AanRRrtPLANTEDLARGEWORKLOAD123456&state=ok\n")
	b.WriteString("form: grant_type=authorization_code&code=spl_PLANTEDLARGEFORMSECRET12345678&client_id=repose\n")
	b.WriteString("paste after heading: AbCdEfGhIjKlMnOpQrStUvWxYz012345#9876543210AbCdEf\n")
	b.WriteString("-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgPLANTEDLARGEPEMBODY12345\n-----END PRIVATE KEY-----\n")
	payload := b.String()

	t0 := time.Now()
	got := RedactSecrets(payload)
	elapsed := time.Since(t0)

	for _, leaked := range []string{
		"PLANTEDLARGEWORKLOAD",
		"PLANTEDLARGEFORMSECRET",
		"AbCdEfGhIjKlMnOpQrStUvWxYz012345",
		"PLANTEDLARGEPEMBODY",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("large workload leaked %q", leaked)
		}
	}
	if !strings.Contains(got, "https://github.com/Heracraft/repose/pull/291") {
		t.Fatal("large workload mutated benign GitHub URL")
	}
	if !strings.Contains(got, "[REDACTED OAUTH CODE]") {
		t.Fatal("Claude paste code appearing after earlier '#' heading was not redacted")
	}
	if twice := RedactSecrets(got); twice != got {
		t.Fatal("RedactSecrets not idempotent on large mixed workload")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("RedactSecrets on %d bytes took %s (expected < 2s)", len(payload), elapsed)
	}
}

func TestRunnerPersistAndColdLoadScrubOutsideMutex(t *testing.T) {
	t.Parallel()

	secDir := t.TempDir()
	storeDir := t.TempDir()
	plantedSecret := "rk_live_PLANTED_PERSIST_RELOAD_998877"
	if err := os.WriteFile(filepath.Join(secDir, "LIVE_TOKEN"), []byte(plantedSecret), 0o400); err != nil {
		t.Fatal(err)
	}

	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	r := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer r.Close()
	r.SetRedactor(NewWorkspaceRedactor(secDir))
	r.ConfigurePersistence(storeDir)

	machine := r.fleet.LocalSlug()
	id := "thr-redact-persist-01"
	k := threadKey(machine, id)
	now := time.Now().UTC().Format(time.RFC3339)

	r.mu.Lock()
	r.managed[k] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        id,
			Machine:   machine,
			Title:     "Persist scrub test",
			Agent:     AgentClaude,
			CreatedAt: now,
			UpdatedAt: now,
		},
		Turns: []Turn{
			{
				ID:          "turn-1",
				Prompt:      "check",
				AssistantMD: "secret=" + plantedSecret + "\n-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEI_PLANTED_PERSIST_PEM\n-----END EC PRIVATE KEY-----\nkeep_ok",
				Steps: []ToolStep{
					{
						ID:     "step-1",
						Kind:   "bash",
						Output: "out=" + plantedSecret,
					},
				},
			},
		},
	}
	r.pendingPriorContext[k] = "prior=" + plantedSecret
	r.markPersistDirtyLocked(machine, id)
	r.mu.Unlock()

	r.drainPersist("", true)

	rawOnDisk, err := os.ReadFile(filepath.Join(storeDir, id+".json"))
	if err != nil {
		t.Fatalf("read persisted thread: %v", err)
	}
	for _, leak := range []string{plantedSecret, "PLANTED_PERSIST_PEM"} {
		if strings.Contains(string(rawOnDisk), leak) {
			t.Fatalf("persisted thread JSON leaked %q", leak)
		}
	}

	// Simulate cold load of an unredacted legacy thread file from disk.
	legacy := strings.ReplaceAll(string(rawOnDisk), "keep_ok", "keep_ok raw="+plantedSecret)
	if err := os.WriteFile(filepath.Join(storeDir, id+".json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	delete(r.managed, k)
	delete(r.pendingPriorContext, k)
	r.mu.Unlock()

	td, ok := r.loadPersistedIntoManaged(r.store, machine, id)
	if !ok || len(td.Turns) != 1 {
		t.Fatalf("loadPersistedIntoManaged failed: ok=%v", ok)
	}
	if strings.Contains(td.Turns[0].AssistantMD, plantedSecret) || !strings.Contains(td.Turns[0].AssistantMD, "keep_ok") {
		t.Fatalf("cold-loaded thread leaked secret or lost safe text: %q", td.Turns[0].AssistantMD)
	}
}

func TestRedactSecretsPatternOnlyProviderFormatsAndStreamHoldback(t *testing.T) {
	t.Parallel()

	// Empty SecretsDir models Desktop local mode where only pattern-based redaction runs.
	red := NewWorkspaceRedactor("")

	// Construct synthetic tokens via concatenation to avoid tripping static secret scanners.
	cases := []struct {
		name   string
		token  string
		secret string
		prefix string
	}{
		{"stripe_sk_live", "sk_" + "live_" + "TestFakeStripeKey9988776655", "TestFakeStripeKey9988776655", "sk_" + "live_"},
		{"stripe_sk_test", "sk_" + "test_" + "TestFakeStripeKey1122334455", "TestFakeStripeKey1122334455", "sk_" + "test_"},
		{"stripe_rk_live", "rk_" + "live_" + "TestFakeRestricted99887766", "TestFakeRestricted99887766", "rk_" + "live_"},
		{"stripe_rk_test", "rk_" + "test_" + "TestFakeRestricted11223344", "TestFakeRestricted11223344", "rk_" + "test_"},
		{"stripe_whsec", "wh" + "sec_" + "TestFakeWebhookSecret998877", "TestFakeWebhookSecret998877", "wh" + "sec_"},
		{"polar_oat", "polar_" + "oat_" + "TestFakePolarOAuth123456", "TestFakePolarOAuth123456", "polar_" + "oat_"},
		{"polar_generic", "polar_" + "TestFakePolarToken998877", "TestFakePolarToken998877", "polar_"},
		{"anthropic", "sk-" + "ant-" + "api03-TestFakeAnthropic998877", "TestFakeAnthropic998877", "sk-" + "ant-"},
		{"openrouter", "sk-" + "or-v1-" + "TestFakeOpenRouter998877", "TestFakeOpenRouter998877", "sk-" + "or-v1-"},
		{"openai_proj", "sk-" + "proj-" + "TestFakeOpenAIProj998877", "TestFakeOpenAIProj998877", "sk-" + "proj-"},
		{"openai_legacy", "sk-" + "TestFakeOpenAIKey0123456789abcdef", "TestFakeOpenAIKey0123456789abcdef", "sk-"},
		{"aws_akia", "AK" + "IA" + "IOSFODNN7TESTFAK", "IOSFODNN7TESTFAK", "AK" + "IA"},
		{"aws_asia", "AS" + "IA" + "IOSFODNN7TESTFAK", "IOSFODNN7TESTFAK", "AS" + "IA"},
		{"github_ghp", "gh" + "p_" + "TestFakeGitHubPat1234567890abcd", "TestFakeGitHubPat1234567890abcd", "gh" + "p_"},
		{"github_ghs", "gh" + "s_" + "TestFakeGitHubSrv1234567890abcd", "TestFakeGitHubSrv1234567890abcd", "gh" + "s_"},
		{"github_pat", "github_" + "pat_" + "11TESTFAKE0123456789_abcdef", "11TESTFAKE0123456789_abcdef", "github_" + "pat_"},
		{"repose_rpt", "rp" + "t_" + "TestFakeReposeTok1234567890", "TestFakeReposeTok1234567890", "rp" + "t_"},
		{"repose_tok", "repose_" + "tok_" + "TestFakeReposeApi998877", "TestFakeReposeApi998877", "repose_" + "tok_"},
		{"slack_xoxb", "xo" + "xb-" + "1234567890-1234567890123-TestFakeSlack", "TestFakeSlack", "xo" + "xb-"},
		{"slack_xoxp", "xo" + "xp-" + "9988776655-1234567890123-TestFakeSlack", "TestFakeSlack", "xo" + "xp-"},
		{"gcp_aiza", "AI" + "za" + "SyTestFakeGcpApiKey0123456789abcdef", "SyTestFakeGcpApiKey0123456789abcdef", "AI" + "za"},
		{"standalone_jwt", "eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + ".eyJ" + "zdWIiOiJ0ZXN0ZmFrZV91c2VyIn0" + ".TestFakeJwtSig123456", "TestFakeJwtSig123456", ""},
	}

	for _, tc := range cases {
		in := "before " + tc.token + " after"
		got := red.Redact(in)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("%s leaked secret %q in %q", tc.name, tc.secret, got)
		}
		if !strings.Contains(got, tc.prefix+"[REDACTED]") {
			t.Fatalf("%s missing %q in %q", tc.name, tc.prefix+"[REDACTED]", got)
		}
		if !strings.HasPrefix(got, "before ") || !strings.HasSuffix(got, " after") {
			t.Fatalf("%s corrupted surrounding text: %q", tc.name, got)
		}
		if twice := red.Redact(got); twice != got {
			t.Fatalf("%s not idempotent:\nfirst:  %q\nsecond: %q", tc.name, got, twice)
		}

		// Verify 1-byte and 3-byte chunked streaming never leaks a single secret byte.
		for _, chunkSize := range []int{1, 3} {
			g := newStepStreamGate(red)
			var assembled strings.Builder
			for pos := 0; pos < len(in); pos += chunkSize {
				end := min(len(in), pos+chunkSize)
				delta := g.push(in[pos:end])
				if strings.Contains(delta, tc.secret) {
					t.Fatalf("%s chunk=%d leaked in live delta %q", tc.name, chunkSize, delta)
				}
				assembled.WriteString(delta)
			}
			assembled.WriteString(g.flush())
			final := assembled.String()
			if strings.Contains(final, tc.secret) {
				t.Fatalf("%s chunk=%d leaked in assembled stream %q", tc.name, chunkSize, final)
			}
			if !strings.Contains(final, "[REDACTED]") {
				t.Fatalf("%s chunk=%d missing [REDACTED] in assembled stream %q", tc.name, chunkSize, final)
			}
		}
	}

	// False-positive checks for benign identifiers sharing generic prefixes.
	benign := []string{
		"const polar_coordinates_grid = compute()",
		"func rpt_monthly_summary_report() {}",
		"sk-kebab-case-slug-identifier-name",
		"repose-desktop-daemon is ready",
		"AKIA_SHORT",
	}
	for _, s := range benign {
		if got := red.Redact(s); got != s {
			t.Fatalf("benign identifier mutated:\nin:  %q\ngot: %q", s, got)
		}
	}
}

func TestEmitDeltaLiveStreamingAndHeldReplayRedaction(t *testing.T) {
	t.Parallel()

	secDir := t.TempDir()
	namedSecret := "opaque_live_delta_secret_445566"
	if err := os.WriteFile(filepath.Join(secDir, "CUSTOM_SECRET"), []byte(namedSecret), 0o400); err != nil {
		t.Fatal(err)
	}
	patternSecret := "sk_" + "live_" + "LiveDeltaChunkedSecret998877"

	broker := NewEventBroker()
	defer broker.Close()
	subCh, unsub := broker.Subscribe()
	defer unsub()

	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	r := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer r.Close()
	r.SetRedactor(NewWorkspaceRedactor(secDir))

	machine := fleet.LocalSlug()
	threadID := "thr-live-delta-redact-01"
	turnID := "turn-1"
	k := threadKey(machine, threadID)
	now := time.Now().UTC().Format(time.RFC3339)

	r.mu.Lock()
	r.managed[k] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        threadID,
			Machine:   machine,
			Title:     "Live delta redaction",
			Agent:     AgentClaude,
			Status:    "working",
			CreatedAt: now,
			UpdatedAt: now,
		},
		Turns: []Turn{
			{
				ID:        turnID,
				Prompt:    "check",
				Streaming: true,
			},
		},
	}
	r.active[k] = &activeRun{
		turnID:     turnID,
		ownedTurns: map[string]bool{turnID: true},
		agent:      AgentClaude,
	}
	r.mu.Unlock()

	// Stream a message containing both a pattern-matched Stripe key and a named secret split in 3-byte chunks.
	preStepText := "Found keys: " + patternSecret + " and " + namedSecret + " before step"
	for pos := 0; pos < len(preStepText); pos += 3 {
		end := min(len(preStepText), pos+3)
		r.emitDelta(machine, threadID, turnID, preStepText[pos:end])
	}

	// Verify in-memory AssistantMD has ZERO leaked secret bytes even while streaming!
	r.mu.Lock()
	midMD := r.managed[k].Turns[0].AssistantMD
	r.mu.Unlock()
	for _, leak := range []string{"LiveDeltaChunkedSecret998877", namedSecret} {
		if strings.Contains(midMD, leak) {
			t.Fatalf("live streaming AssistantMD leaked %q before finishTurn: %q", leak, midMD)
		}
	}

	// Block transition: emitting a step must flush held pre-step text cleanly before the step block.
	r.emitStep(machine, threadID, turnID, ToolStep{
		ID:     "step-1",
		Kind:   "bash",
		Label:  "echo ok",
		Status: "done",
		Output: "ok",
	})

	// Emit trailing text with another chunked secret right at turn end (flushed by finishTurn).
	postStepSecret := "gh" + "p_" + "TrailingTurnEndSecret1234567890"
	postStepText := "After step: " + postStepSecret
	for pos := 0; pos < len(postStepText); pos += 4 {
		end := min(len(postStepText), pos+4)
		r.emitDelta(machine, threadID, turnID, postStepText[pos:end])
	}

	r.finishTurn(machine, threadID, turnID, 100, 50, 20, "claude")

	// Drain all SSE events and verify ZERO live thread.delta events leaked any secret!
	var deltaEvents []string
	for {
		select {
		case ev := <-subCh:
			if ev.Type == "thread.delta" && ev.Delta != "" {
				deltaEvents = append(deltaEvents, ev.Delta)
				for _, leak := range []string{"LiveDeltaChunkedSecret998877", namedSecret, "TrailingTurnEndSecret1234567890"} {
					if strings.Contains(ev.Delta, leak) {
						t.Fatalf("SSE thread.delta leaked %q in delta %q", leak, ev.Delta)
					}
				}
			}
		default:
			goto doneDrain
		}
	}
doneDrain:
	if len(deltaEvents) == 0 {
		t.Fatal("expected live SSE thread.delta events")
	}

	// Check final persisted/in-memory turn state and block ordering.
	r.mu.Lock()
	turn := r.managed[k].Turns[0]
	r.mu.Unlock()
	for _, leak := range []string{"LiveDeltaChunkedSecret998877", namedSecret, "TrailingTurnEndSecret1234567890"} {
		if strings.Contains(turn.AssistantMD, leak) {
			t.Fatalf("final AssistantMD leaked %q: %q", leak, turn.AssistantMD)
		}
	}
	if !strings.Contains(turn.AssistantMD, "Found keys: ") || !strings.Contains(turn.AssistantMD, "before step") || !strings.Contains(turn.AssistantMD, "After step: ") {
		t.Fatalf("final AssistantMD lost safe prose: %q", turn.AssistantMD)
	}
	if len(turn.Blocks) != 3 || turn.Blocks[0].Kind != "text" || turn.Blocks[1].Kind != "step" || turn.Blocks[2].Kind != "text" {
		t.Fatalf("unexpected block ordering after step transition: %+v", turn.Blocks)
	}
	if !strings.HasSuffix(turn.Blocks[0].Text, "before step") {
		t.Fatalf("pre-step text block did not flush before step transition: %q", turn.Blocks[0].Text)
	}

	// Verify addReplayedLocked (held_resume.go) redacts replayed text before mutating turn.
	replayThreadID := "thr-replay-redact-01"
	rk := threadKey(machine, replayThreadID)
	r.mu.Lock()
	r.managed[rk] = &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: replayThreadID, Machine: machine, Agent: AgentClaude},
		Turns:         []Turn{{ID: "t-replay", Streaming: true}},
	}
	rep := &heldReplay{over: make(chan struct{})}
	rep.text.WriteString("Replayed: " + patternSecret + " and " + namedSecret)
	r.active[rk] = &activeRun{
		turnID: "t-replay",
		replay: rep,
	}
	r.addReplayedLocked(rk)
	replayedMD := r.managed[rk].Turns[0].AssistantMD
	r.mu.Unlock()
	for _, leak := range []string{"LiveDeltaChunkedSecret998877", namedSecret} {
		if strings.Contains(replayedMD, leak) {
			t.Fatalf("addReplayedLocked leaked %q: %q", leak, replayedMD)
		}
	}
	if !strings.Contains(replayedMD, "Replayed: ") || !strings.Contains(replayedMD, "[REDACTED]") {
		t.Fatalf("addReplayedLocked lost safe text or redaction marker: %q", replayedMD)
	}
}

func FuzzRedactSecretsAndStreamGate(f *testing.F) {
	seeds := []string{
		"",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA123456\n-----END RSA PRIVATE KEY-----",
		"-----BEGIN PRIVATE KEY-----\\nMIIEvgIBADANBg\\n-----END PRIVATE KEY-----",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nunclosed_body_here",
		"-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEA\n-----END PUBLIC KEY-----",
		"http://localhost:8080/callback?code=4/0AanRRrt1234567890abcdef\nghijklmnop&state=ok",
		"curl \"http://127.0.0.1:3000/cb?access_token=ya29.a0AfB_1234567890\\\nabcdef&refresh_token=1//0g9876543210\"",
		`{"access_token": "eyJhbGciOiJIUzI1NiJ9.payload123456.sig123456"}`,
		"AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ",
		"PuTTY-User-Key-File-2: ssh-rsa\nPrivate-Lines: 1\nabcd\nPrivate-MAC: 1234",
		"Paste > abcdefghijklmnopqrstuvwxyzABCD12#0123456789abcdef",
		"-----BEGIN 0000000 KEY-----\\n00000000000000\\",
		"127.0.0.1:00/#ya29.00000000000000000000#refresh_token=000000000",
	}
	for _, s := range seeds {
		f.Add(s, uint8(3))
		f.Add(s, uint8('H'))
	}
	f.Fuzz(func(t *testing.T, in string, rawChunk uint8) {
		out1 := RedactSecrets(in)
		out2 := RedactSecrets(out1)
		if out1 != out2 {
			t.Fatalf("RedactSecrets not idempotent on %q:\nout1=%q\nout2=%q", in, out1, out2)
		}

		// Splice a real private key and wrapped OAuth URL between arbitrary fuzzed text
		// and stream at fuzzed chunk size 1..32; zero planted secret bytes may leak.
		chunkSize := int(rawChunk%32) + 1
		planted := in + "\n-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIPLANTEDFUZZKEY998877\n-----END EC PRIVATE KEY-----\n" +
			hardWrapAt("http://127.0.0.1:9000/callback?code=4/0AanRRrtPLANTEDFUZZOAUTH12345678&state=1", 44) + "\n" + in
		g := newStepStreamGate(nil)
		var assembled strings.Builder
		for pos := 0; pos < len(planted); pos += chunkSize {
			end := min(len(planted), pos+chunkSize)
			delta := g.push(planted[pos:end])
			if strings.Contains(delta, "PLANTEDFUZZKEY") || strings.Contains(delta, "PLANTEDFUZZOAUTH") {
				t.Fatalf("stream gate leaked planted secret in live delta (chunk=%d): %q", chunkSize, delta)
			}
			assembled.WriteString(delta)
		}
		assembled.WriteString(g.flush())
		if got := assembled.String(); strings.Contains(got, "PLANTEDFUZZKEY") || strings.Contains(got, "PLANTEDFUZZOAUTH") {
			t.Fatalf("stream gate leaked planted secret in assembled output (chunk=%d): %q", chunkSize, got)
		}
	})
}
