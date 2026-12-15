package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/mcpreg"
)

// TestDataDrivenUnknownKindAndLiveScopeUpdateE2E exercises the full guest
// pipeline end-to-end with a synthetic connector kind ("acme") that does NOT
// exist in connectors.Lookup, plus a REST-only unknown kind ("billing-rest"
// with has_mcp=false), plus live scope updates with zero guestd restart, plus
// guestd Restore() recovery and older-API Lookup fallback (DECISIONS I-2097).
func TestDataDrivenUnknownKindAndLiveScopeUpdateE2E(t *testing.T) {
	if connectors.Lookup("acme") != nil || connectors.Lookup("billing-rest") != nil {
		t.Fatal("test kinds must not exist in connectors.Lookup")
	}

	// Build the real repose-hook binary once for this test (invoked as
	// repose-mcp and repose-ask).
	binDir := t.TempDir()
	hookBin := filepath.Join(binDir, "repose-hook")
	buildCmd := exec.Command("go", "build", "-o", hookBin, "../../../cmd/repose-hook")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build repose-hook: %v\n%s", err, out)
	}
	mcpBin := filepath.Join(binDir, "repose-mcp")
	askBin := filepath.Join(binDir, "repose-ask")
	if err := os.Symlink(hookBin, mcpBin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hookBin, askBin); err != nil {
		t.Fatal(err)
	}

	// Start real guestd connectors Handler + real TCP listener + mock host relay.
	h, paths := newTestHandler(t)
	var seenSealed atomic.Value
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		seenSealed.Store(r.Header.Get(connectors.HeaderSealed))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"path":"`+r.URL.Path+`"}`)
	}}
	h.DialHost = host.dial
	ctx := context.Background()
	base := serve(t, h)

	// Start a real Unix-socket hooks endpoint backed by h.CheckGrantAsk so the
	// compiled repose-ask binary exercises the real socket -> guestd path.
	sockPath := filepath.Join(t.TempDir(), "hooks.sock")
	sockLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sockLn.Close() }()
	hookSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/ask" {
			var body struct {
				Grant      string `json:"grant"`
				GrantScope string `json:"grant_scope"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if code := h.CheckGrantAsk(body.Grant, body.GrantScope); code != "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, code)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "accepted_by_check_grant_ask")
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = hookSrv.Serve(sockLn) }()
	defer func() { _ = hookSrv.Close() }()

	// Clean HOME for repose-mcp sync across all 6 harnesses.
	home := paths.Home()
	runEnv := func() []string {
		return []string{
			"HOME=" + home,
			"PATH=" + binDir + ":" + os.Getenv("PATH"),
			"REPOSE_CONNECTORS_DIR=" + h.Dir(),
			"REPOSE_HOOK_SOCKET=" + sockPath,
		}
	}
	runBin := func(bin string, args ...string) (int, string, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = runEnv()
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %s %v: %v", bin, args, err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	acmeDelivery := func(grant string, sealed []byte, scope string, extraProducts ...*hostdv1.ConnectorProduct) *hostdv1.ConnectorDelivery {
		prods := []*hostdv1.ConnectorProduct{
			{Name: "audit", Access: []string{"read"}},
			{Name: "projects", Access: []string{"read", "edit"}, Resource: "org/project", ResourcePattern: `^[a-z0-9._-]+/[a-z0-9._-]+$`, ResourceNeeded: true, Fold: true},
		}
		prods = append(prods, extraProducts...)
		return &hostdv1.ConnectorDelivery{
			Name:             "acme",
			ConnectorId:      "0193d000-0000-7000-8000-0000000000aa",
			Kind:             "acme",
			Transport:        string(connectors.TransportRelay),
			Grant:            grant,
			GrantExpiresUnix: time.Now().Add(time.Hour).Unix(),
			Sealed:           sealed,
			State:            connectors.StateOK,
			Scope:            scope,
			UpstreamMcp:      "https://mcp.acme.example/mcp",
			Title:            "Acme Cloud",
			Method:           string(connectors.MethodMint),
			Relayed:          proto.Bool(true),
			HasMcp:           proto.Bool(true),
			Scopes:           []string{"viewer", "editor"},
			Products:         prods,
			NarrowReadBase:   "viewer",
			NarrowEditBase:   "editor",
		}
	}
	restOnlyDelivery := &hostdv1.ConnectorDelivery{
		Name:        "billing-rest",
		ConnectorId: "0193d000-0000-7000-8000-0000000000bb",
		Kind:        "billing-rest",
		Transport:   string(connectors.TransportRelay),
		Grant:       connectors.GrantNone,
		State:       connectors.StateOK,
		Title:       "Acme Billing",
		Method:      string(connectors.MethodRelay),
		Relayed:     proto.Bool(true),
		HasMcp:      proto.Bool(false),
		Scopes:      []string{"full"},
	}

	// 1. Deliver brand-new unknown kinds (no grant yet).
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{acmeDelivery(connectors.GrantNone, nil, ""), restOnlyDelivery}); err != nil {
		t.Fatalf("Write unknown kinds: %v", err)
	}

	// 2. Sync across ALL 6 harnesses using the real repose-mcp binary.
	code, _, stderr := runBin(mcpBin, "sync")
	if code != 0 {
		t.Fatalf("repose-mcp sync exit %d: %s", code, stderr)
	}
	// Verify every harness config got "acme" and NONE got "billing-rest" (has_mcp=false).
	code, stdout, stderr := runBin(mcpBin, "status", "--json")
	if code != 0 {
		t.Fatalf("repose-mcp status exit %d: %s", code, stderr)
	}
	var st mcpreg.Status
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("parse status json: %v\n%s", err, stdout)
	}
	byName := map[string]mcpreg.ServerStatus{}
	for _, s := range st.Servers {
		byName[s.Name] = s
	}
	acmeRow, ok := byName["acme"]
	if !ok {
		t.Fatalf("acme missing from status: %s", stdout)
	}
	if acmeRow.Kind != "acme" || acmeRow.Title != "Acme Cloud" || acmeRow.State != "no grant" {
		t.Fatalf("acme status row unexpected: %+v", acmeRow)
	}
	if !reflect.DeepEqual(acmeRow.Scopes, []string{"viewer", "editor"}) {
		t.Fatalf("acme scopes = %v", acmeRow.Scopes)
	}
	if !reflect.DeepEqual(acmeRow.NarrowScopes, []string{"audit:read", "projects:<read|edit>:<org/project>"}) {
		t.Fatalf("acme narrow_scopes = %v", acmeRow.NarrowScopes)
	}
	// Verify pi's rendered MCP view directly on disk (repose-mcp status only
	// counts pi when /etc/repose/pi-extension.js exists on the host).
	piRaw, err := os.ReadFile(filepath.Join(home, ".repose", "mcp", "agents", "pi.json"))
	if err != nil {
		t.Fatalf("read rendered pi.json: %v", err)
	}
	if !strings.Contains(string(piRaw), `"acme"`) || strings.Contains(string(piRaw), `"billing-rest"`) {
		t.Fatalf("rendered pi.json unexpected: %s", piRaw)
	}
	wantAgents := mcpreg.Agents
	if _, err := os.Stat("/etc/repose/pi-extension.js"); err != nil {
		wantAgents = []string{"claude", "codex", "gemini", "agy", "opencode"}
	}
	if !reflect.DeepEqual(acmeRow.Agents, wantAgents) {
		t.Fatalf("acme rendered agents = %v, want %v", acmeRow.Agents, wantAgents)
	}
	restRow, ok := byName["billing-rest"]
	if !ok {
		t.Fatalf("billing-rest missing from status: %s", stdout)
	}
	if restRow.State != "no MCP server; no grant" || len(restRow.Agents) != 0 || restRow.Title != "Acme Billing" {
		t.Fatalf("billing-rest row unexpected: %+v", restRow)
	}

	// 3. HTTP call without grant returns 403 no_grant with exact delivered scope hint.
	resp, body := get(t, "GET", base+"/acme/v1/projects", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("no_grant status = %d, body = %s", resp.StatusCode, body)
	}
	for _, want := range []string{`"error":"no_grant"`, "repose-ask --grant acme --scope <scope>", "audit:read", "projects:<read|edit>:<org/project>", "presets: viewer, editor"} {
		if !strings.Contains(body, want) {
			t.Fatalf("no_grant body missing %q: %s", want, body)
		}
	}

	// 4. Compiled repose-ask validates scopes using ONLY delivered metadata.
	code, _, stderr = runBin(askBin, "--grant", "acme", "--scope", "bogus:read", "check")
	if code != 2 || !strings.Contains(stderr, "the acme connector has no scope bogus:read") || !strings.Contains(stderr, "projects:<read|edit>:<org/project>") {
		t.Fatalf("bogus scope: exit=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runBin(askBin, "--grant", "acme", "--scope", "audit:edit", "write audit")
	if code != 2 || !strings.Contains(stderr, "the acme connector has no scope audit:edit") {
		t.Fatalf("read-only product edit should fail: exit=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runBin(askBin, "--grant", "acme", "--scope", "projects:read:Heracraft/web", "read project")
	if !strings.Contains(stderr, "accepted_by_check_grant_ask") {
		t.Fatalf("valid narrow scope should pass CheckGrantAsk: exit=%d stderr=%q", code, stderr)
	}

	// 5. Deliver a live grant -> HTTP succeeds with sealed child AND repose-ask
	// recognizes scope coverage without opening a new ask!
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{acmeDelivery(connectors.GrantLive, []byte("U0VBTEVE"), "projects:edit:heracraft/web"), restOnlyDelivery}); err != nil {
		t.Fatalf("Write live grant: %v", err)
	}
	resp, body = get(t, "GET", base+"/acme/v1/projects", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"/r/0193d000-0000-7000-8000-0000000000aa/v1/projects"`) || seenSealed.Load() != "U0VBTEVE" {
		t.Fatalf("live relay failed: status=%d sealed=%v body=%s", resp.StatusCode, seenSealed.Load(), body)
	}
	// projects:edit:heracraft/web covers projects:read:Heracraft/web (case-folded) -> exit 0!
	code, _, stderr = runBin(askBin, "--grant", "acme", "--scope", "projects:read:Heracraft/web", "already covered")
	if code != 0 || !strings.Contains(stderr, "this machine has the acme connector") {
		t.Fatalf("covered scope should exit 0: exit=%d stderr=%q", code, stderr)
	}

	// 6. Live scope update with ZERO guestd restart: add deployments:<read|edit>[:<env>].
	deployProd := &hostdv1.ConnectorProduct{
		Name:            "deployments",
		Access:          []string{"read", "edit"},
		Resource:        "env",
		ResourcePattern: `^[a-z0-9-]{2,32}$`,
		ResourceNeeded:  false,
		Fold:            true,
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{acmeDelivery(connectors.GrantLive, []byte("U0VBTEVE"), "projects:edit:heracraft/web", deployProd), restOnlyDelivery}); err != nil {
		t.Fatalf("Write live scope update: %v", err)
	}
	code, stdout, stderr = runBin(mcpBin, "status", "--json")
	if code != 0 || !strings.Contains(stdout, "deployments:<read|edit>[:<env>]") {
		t.Fatalf("live scope update missing from status: exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if got := h.CheckGrantAsk("acme", "deployments:read:prod"); got != "" {
		t.Fatalf("live-added deployments scope rejected by running guestd: %q", got)
	}

	// 7. Simulate guestd restart (Restore reads mcp.json back) -> metadata survives intact!
	h2 := New(paths, nil, h.log, nil)
	h2.Restore()
	if got := h2.CheckGrantAsk("acme", "deployments:read:prod"); got != "" {
		t.Fatalf("after Restore(), live-added deployments scope rejected: %q", got)
	}
	if got := h2.CheckGrantAsk("acme", "audit:edit"); got != "invalid_scope" {
		t.Fatalf("after Restore(), invalid audit:edit got %q, want invalid_scope", got)
	}

	// 8. Older-API fallback: delivery with empty metadata for built-in github
	// still falls back to Lookup(github) including actions:<read|edit>:<owner/repo>.
	oldGH := &hostdv1.ConnectorDelivery{
		Name:         "github",
		ConnectorId:  "0193d000-0000-7000-8000-0000000000cc",
		Kind:         string(connectors.KindGitHub),
		Transport:    string(connectors.TransportDirect),
		Grant:        connectors.GrantNone,
		State:        connectors.StateOK,
		DirectOrigin: "https://api.githubcopilot.com",
		DirectHeader: "Authorization",
		DirectFormat: "Bearer %s",
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{oldGH}); err != nil {
		t.Fatalf("Write older-api github: %v", err)
	}
	if got := h.CheckGrantAsk("github", "actions:read:Heracraft/repose"); got != "" {
		t.Fatalf("older-api github actions:read fallback failed: %q", got)
	}
	if got := h.CheckGrantAsk("github", "nonexistent:read:a/b"); got != "invalid_scope" {
		t.Fatalf("older-api github invalid scope fallback failed: %q", got)
	}
	resp, body = get(t, "POST", base+"/github/mcp", nil)
	if resp.StatusCode != 403 || !strings.Contains(body, "actions:<read|edit>:<owner/repo>") || !strings.Contains(body, "repo:<read|edit>:<owner/repo>") {
		t.Fatalf("older-api github no_grant fallback unexpected: %d %s", resp.StatusCode, body)
	}
}

// TestDataDrivenUnknownKindDirectUpstream verifies direct transport for a
// brand-new unknown kind against a real mock TLS/HTTP upstream server.
func TestDataDrivenUnknownKindDirectUpstream(t *testing.T) {
	h, _ := newTestHandler(t)
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Acme-Key") != "key-secret-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer up.Close()
	old := directClient
	directClient = up.Client()
	defer func() { directClient = old }()

	d := &hostdv1.ConnectorDelivery{
		Name:             "acme-direct",
		ConnectorId:      "0193d000-0000-7000-8000-0000000000dd",
		Kind:             "acme-direct",
		Transport:        string(connectors.TransportDirect),
		Grant:            connectors.GrantLive,
		GrantExpiresUnix: time.Now().Add(time.Hour).Unix(),
		State:            connectors.StateOK,
		DirectOrigin:     up.URL,
		DirectHeader:     "X-Acme-Key",
		DirectFormat:     "key-%s",
		Files:            []*hostdv1.ConnectorFile{{Name: connectors.TokenFile, Value: []byte("secret-123")}},
		Title:            "Acme Direct",
		Method:           string(connectors.MethodMint),
		Relayed:          proto.Bool(false),
		HasMcp:           proto.Bool(true),
		Scopes:           []string{"viewer", "editor"},
	}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{d}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.ServeListener(ctx, ln) }()
	base := "http://" + ln.Addr().String()

	resp, body := get(t, "GET", base+"/acme-direct/v1/ping", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("direct unknown kind failed: %d %s", resp.StatusCode, body)
	}
}
