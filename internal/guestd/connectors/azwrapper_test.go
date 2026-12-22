package connectors

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/connproxy"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
	"google.golang.org/protobuf/proto"
)

func TestAzWrapper(t *testing.T) {
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "..", "images", "guest", "rootfs", "usr", "local", "bin", "az"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wrapper); err != nil {
		t.Fatalf("wrapper not found at %s: %v", wrapper, err)
	}

	// Fake real az records every invocation (including auto-login).
	binDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "az.log")
	fakeAz := filepath.Join(binDir, "az")
	fakeScript := "#!/bin/sh\n" +
		"printf 'AZ args=%s HTTPS_PROXY=%s SSL_CERT_FILE=%s REQUESTS_CA_BUNDLE=%s AZURE_CONFIG_DIR=%s IDENTITY_ENDPOINT=%s\\n' " +
		"\"$*\" \"${HTTPS_PROXY:-}\" \"${SSL_CERT_FILE:-}\" \"${REQUESTS_CA_BUNDLE:-}\" \"${AZURE_CONFIG_DIR:-}\" \"${IDENTITY_ENDPOINT:-}\" >> " + logFile + "\n" +
		"printf 'OUT:%s\\n' \"$*\"\n"
	if err := os.WriteFile(fakeAz, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(home, connDir string, extraEnv []string, args ...string) (stdout, stderr string, code int) {
		cmd := exec.Command(wrapper, args...)
		env := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"REPOSE_CONNECTORS_DIR=" + connDir,
			"REPOSE_AZ_BIN=" + fakeAz,
		}
		cmd.Env = append(env, extraEnv...)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %s: %v", wrapper, err)
			}
		}
		return outBuf.String(), errBuf.String(), code
	}

	t.Run("no azure connector passes through untouched", func(t *testing.T) {
		_ = os.WriteFile(logFile, nil, 0o600)
		home := t.TempDir()
		connDir := t.TempDir()
		stdout, stderr, code := run(home, connDir, nil, "group", "list")
		if code != 0 || stderr != "" || stdout != "OUT:group list\n" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		b, _ := os.ReadFile(logFile)
		if strings.Contains(string(b), "HTTPS_PROXY=http://") || strings.Contains(string(b), "login --identity") {
			t.Fatalf("unexpected proxy/login when no Azure connector exists: %s", string(b))
		}
	})

	t.Run("azure-cli.ask with no live grant prints hint and exits 4", func(t *testing.T) {
		home := t.TempDir()
		connDir := t.TempDir()
		askMsg := "This machine has no grant for the azure connector. Ask for one: repose-ask --grant azure --scope <scope> \"<why>\".\n"
		if err := os.WriteFile(filepath.Join(connDir, azCLIAskFile), []byte(askMsg), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := run(home, connDir, nil, "group", "list")
		if code != 4 || stdout != "" || stderr != askMsg {
			t.Fatalf("code=%d stdout=%q stderr=%q, want 4 + askMsg", code, stdout, stderr)
		}
		// Help & version still pass through!
		for _, args := range [][]string{{"--version"}, {"--help"}, {"group", "list", "--help"}} {
			stdout, stderr, code := run(home, connDir, nil, args...)
			if code != 0 || stderr != "" || !strings.HasPrefix(stdout, "OUT:") {
				t.Errorf("az %v: code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
			}
		}
	})

	t.Run("live grant auto-logins once per grant sig and caches", func(t *testing.T) {
		_ = os.WriteFile(logFile, nil, 0o600)
		home := t.TempDir()
		connDir := t.TempDir()
		azCfg := filepath.Join(connDir, "azure", "az-config")
		caPath := filepath.Join(connDir, connectors.AzureProxyCAFile)
		writeEnv := func(sig string) {
			content := fmt.Sprintf(
				"REPOSE_AZ_CONNECTOR='azure'\nREPOSE_AZ_GRANT_SIG='%s'\nAZURE_CONFIG_DIR='%s'\nAZURE_CLIENT_ID='cid'\nAZURE_TENANT_ID='tid'\nIDENTITY_ENDPOINT='http://127.0.0.1:9228/azure/msi/token'\nIDENTITY_HEADER='repose-connector'\nHTTPS_PROXY='http://127.0.0.1:9228'\nSSL_CERT_FILE='%s'\nREQUESTS_CA_BUNDLE='%s'\nNO_PROXY='127.0.0.1,localhost,10.63.255.254'\n",
				sig, azCfg, caPath, caPath,
			)
			if err := os.WriteFile(filepath.Join(connDir, azCLIEnvFile), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		writeEnv("conn1:cid:compute:read:1000")

		// First call triggers az login --identity, then group list.
		if _, _, code := run(home, connDir, nil, "group", "list"); code != 0 {
			t.Fatalf("first call code=%d", code)
		}
		// Second call skips az login --identity (cached by sig).
		if _, _, code := run(home, connDir, nil, "vm", "list"); code != 0 {
			t.Fatalf("second call code=%d", code)
		}
		b, _ := os.ReadFile(logFile)
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 invocations (login + group list + vm list), got %d:\n%s", len(lines), string(b))
		}
		if !strings.Contains(lines[0], "args=login --identity") || !strings.Contains(lines[1], "args=group list") || !strings.Contains(lines[2], "args=vm list") {
			t.Fatalf("unexpected sequence:\n%s", string(b))
		}
		if !strings.Contains(lines[1], "HTTPS_PROXY=http://127.0.0.1:9228") || !strings.Contains(lines[1], "REQUESTS_CA_BUNDLE="+caPath) || !strings.Contains(lines[1], "AZURE_CONFIG_DIR="+azCfg) {
			t.Fatalf("missing proxy/config env on az invocation: %s", lines[1])
		}

		// Grant signature changes -> re-runs login --identity once.
		writeEnv("conn1:cid:compute:edit:2000")
		if _, _, code := run(home, connDir, nil, "vm", "list"); code != 0 {
			t.Fatalf("after sig change code=%d", code)
		}
		b, _ = os.ReadFile(logFile)
		lines = strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) != 5 || !strings.Contains(lines[3], "args=login --identity") {
			t.Fatalf("expected re-login after grant sig change, got:\n%s", string(b))
		}
	})
}

// TestAzCLIRealBinaryEndToEnd empirically verifies /usr/local/bin/az with the
// real Azure CLI 2.93.0 binary against a real guestd + connproxy stack using
// zero manual HTTPS_PROXY/REQUESTS_CA_BUNDLE/az login setup and an isolated
// AZURE_CONFIG_DIR under the test temp directory (never touching ~/.azure).
func TestAzCLIRealBinaryEndToEnd(t *testing.T) {
	const realAzBin = "/nix/store/yfbxrfs8g4jwd87xbki23mpdy7kfzfgc-python3.14-azure-cli-2.93.0/bin/az"
	if _, err := os.Stat(realAzBin); err != nil {
		t.Skip("real az 2.93.0 binary not present on this machine")
	}
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "..", "images", "guest", "rootfs", "usr", "local", "bin", "az"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Start real connproxy with fake ARM + Blob Storage upstream.
	const (
		hostID     = "01950000-0000-7000-8000-000000000002"
		guestID    = "guest-az-e2e"
		connID     = "conn-az-e2e"
		subID      = "33333333-3333-3333-3333-333333333333"
		tenantID   = "11111111-1111-1111-1111-111111111111"
		clientID   = "22222222-2222-2222-2222-222222222222"
		armToken   = "real-arm-e2e-token"
		blobToken  = "real-blob-e2e-token"
		acrEntra   = "real-acr-entra-e2e-token"
		acrRefresh = "real-acr-refresh-e2e-token"
		acrJWT     = "real-acr-jwt-e2e-token"
	)
	now := time.Now().UTC()
	ring, _, err := connproxy.LoadRing(context.Background(), &memKeyStore{}, nopWrapper{}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	lists := connproxy.NewLists(time.Now)
	lists.Set(cpc.State{
		At:         now.UnixMilli(),
		Placements: []cpc.Placement{{GuestID: guestID, HostID: hostID}},
		Hosts:      []cpc.HostCert{{HostID: hostID, CertSerials: []string{"1"}}},
	})

	var blobHits, acrHits atomic.Int32
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mk := func(status int, ct, body string) *http.Response {
			h := make(http.Header)
			h.Set("Content-Type", ct)
			return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}
		}
		switch req.URL.Host {
		case "management.azure.com":
			if req.Header.Get("Authorization") != "Bearer "+armToken {
				return mk(401, "application/json", `{"error":"bad arm token"}`), nil
			}
			switch req.URL.Path {
			case "/subscriptions":
				return mk(200, "application/json", fmt.Sprintf(`{"value":[{"id":"/subscriptions/%s","subscriptionId":"%s","displayName":"Demo Sub","state":"Enabled","tenantId":"%s"}]}`, subID, subID, tenantID)), nil
			case "/tenants":
				return mk(200, "application/json", fmt.Sprintf(`{"value":[{"id":"/tenants/%s","tenantId":"%s"}]}`, tenantID, tenantID)), nil
			case "/subscriptions/" + subID + "/resourcegroups", "/subscriptions/" + subID + "/resourceGroups":
				return mk(200, "application/json", `{"value":[{"id":"/subscriptions/`+subID+`/resourceGroups/rag-prod","name":"rag-prod","location":"eastus","properties":{"provisioningState":"Succeeded"}}]}`), nil
			case "/subscriptions/" + subID + "/resourceGroups/rag-prod/providers/Microsoft.Storage/storageAccounts/ragstore":
				return mk(200, "application/json", `{"name":"ragstore"}`), nil
			case "/subscriptions/" + subID + "/resourceGroups/rag-prod/providers/Microsoft.ContainerRegistry/registries/ragacr":
				return mk(200, "application/json", `{"id":"/subscriptions/`+subID+`/resourceGroups/rag-prod/providers/Microsoft.ContainerRegistry/registries/ragacr","name":"ragacr","location":"eastus","sku":{"name":"Basic"},"properties":{"loginServer":"ragacr.azurecr.io","adminUserEnabled":false}}`), nil
			case "/subscriptions/" + subID + "/providers/Microsoft.ContainerRegistry/registries":
				return mk(200, "application/json", `{"value":[{"id":"/subscriptions/`+subID+`/resourceGroups/rag-prod/providers/Microsoft.ContainerRegistry/registries/ragacr","name":"ragacr","location":"eastus","sku":{"name":"Basic"},"properties":{"loginServer":"ragacr.azurecr.io","adminUserEnabled":false}}]}`), nil
			case "/subscriptions/" + subID + "/resources":
				return mk(200, "application/json", `{"value":[{"id":"/subscriptions/`+subID+`/resourceGroups/rag-prod/providers/Microsoft.ContainerRegistry/registries/ragacr","name":"ragacr","type":"Microsoft.ContainerRegistry/registries","location":"eastus"}]}`), nil
			}
			t.Logf("unhandled fake ARM path: %s?%s", req.URL.Path, req.URL.RawQuery)
			return mk(404, "application/json", `{"error":{"code":"ResourceNotFound","message":"not found"}}`), nil
		case "ragstore.blob.core.windows.net":
			if req.Header.Get("Authorization") != "Bearer "+blobToken {
				return mk(401, "application/xml", `<Error><Code>AuthenticationFailed</Code></Error>`), nil
			}
			blobHits.Add(1)
			xmlBody := `<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="https://ragstore.blob.core.windows.net/"><Containers><Container><Name>docs</Name><Properties><Last-Modified>Tue, 15 Dec 2026 16:00:00 GMT</Last-Modified><Etag>"0x1"</Etag></Properties></Container></Containers><NextMarker /></EnumerationResults>`
			return mk(200, "application/xml", xmlBody), nil
		case "ragacr.azurecr.io":
			switch req.URL.Path {
			case "/oauth2/exchange":
				b, _ := io.ReadAll(req.Body)
				if !strings.Contains(string(b), "access_token="+acrEntra) {
					return mk(401, "application/json", `{"error":"bad entra token"}`), nil
				}
				return mk(200, "application/json", `{"refresh_token":"`+acrRefresh+`"}`), nil
			case "/oauth2/token":
				b, _ := io.ReadAll(req.Body)
				if !strings.Contains(string(b), "refresh_token="+acrRefresh) {
					return mk(401, "application/json", `{"error":"bad refresh token"}`), nil
				}
				return mk(200, "application/json", `{"access_token":"`+acrJWT+`"}`), nil
			case "/acr/v1/_catalog", "/v2/_catalog":
				if req.Header.Get("Authorization") != "Bearer "+acrJWT {
					resp := mk(401, "application/json", `{"errors":[{"code":"UNAUTHORIZED"}]}`)
					resp.Header.Set("WWW-Authenticate", `Bearer realm="https://ragacr.azurecr.io/oauth2/token",service="ragacr.azurecr.io",scope="registry:catalog:*"`)
					return resp, nil
				}
				acrHits.Add(1)
				return mk(200, "application/json", `{"repositories":["rag/worker"]}`), nil
			default:
				t.Logf("unhandled fake ACR path: %s %s?%s", req.Method, req.URL.Path, req.URL.RawQuery)
			}
		}
		return mk(404, "application/json", `{"error":"unknown host"}`), nil
	})

	cpSrv := &connproxy.Server{
		Ring:     ring,
		Lists:    lists,
		Upstream: upstream,
		Metrics:  connproxy.NewMetrics(nil),
		Egress:   connproxy.NewEgress(nil, nil),
		Log:      obs.Nop(obs.ComponentConnectorProxy),
		Caller:   func(*http.Request) string { return hostID },
		Serial:   func(*http.Request) string { return "1" },
	}
	// Bridge guestd DialHost -> connproxy Server via loopback HTTP + hostd source attestation.
	cpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(connectors.HeaderSource, "guest="+guestID)
		cpSrv.ServeHTTP(w, r)
	}))
	defer cpHTTP.Close()

	sealed, err := ring.MakeAzureChild(cpc.Binding{
		AccountID: "acct-1", ProjectID: "proj-1", GuestID: guestID, ConnectorID: connID, GrantID: "grant-1",
	}, now.Add(time.Hour).Unix(), &connectors.AzureSpec{
		Token:    armToken,
		Scope:    "acr:read:rag-prod,resources:read,storage:read:rag-prod",
		TenantID: tenantID,
		Tokens:   map[string]string{"storage": blobToken, "acr": acrEntra},
	}, now)
	if err != nil {
		t.Fatalf("MakeAzureChild: %v", err)
	}

	// 2. Start real guestd Handler on an ephemeral loopback port.
	h, _ := newTestHandler(t)
	h.uid = os.Getuid()
	h.gid = os.Getgid()
	h.DialHost = func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", cpHTTP.Listener.Addr().String())
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.azProxyPort = ln.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.ServeListener(ctx, ln) }()

	err = h.Write(ctx, []*hostdv1.ConnectorDelivery{{
		Name:             "azure",
		ConnectorId:      connID,
		Kind:             string(connectors.KindAzure),
		Transport:        string(connectors.TransportLocal),
		Relayed:          proto.Bool(true),
		Grant:            connectors.GrantLive,
		GrantExpiresUnix: now.Add(time.Hour).Unix(),
		State:            connectors.StateOK,
		Scope:            "acr:read:rag-prod,resources:read,storage:read:rag-prod",
		Sealed:           sealed.Child,
		EnvDefault:       true,
		Env: []*hostdv1.ConnectorEnv{
			{Name: "AZURE_CLIENT_ID", Value: clientID},
			{Name: "AZURE_TENANT_ID", Value: tenantID},
		},
	}})
	if err != nil {
		t.Fatalf("h.Write: %v", err)
	}

	// 3. Run the az wrapper with ZERO manual proxy/CA/login env vars!
	home := t.TempDir()
	runAz := func(args ...string) (string, string, error) {
		cmd := exec.Command(wrapper, args...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"REPOSE_CONNECTORS_DIR=" + h.Dir(),
			"REPOSE_AZ_BIN=" + realAzBin,
		}
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		return outBuf.String(), errBuf.String(), err
	}

	// 3a. `az group list` succeeds with zero setup (auto-logins via MSI + CONNECT proxy).
	out1, err1, rerr := runAz("group", "list", "-o", "json")
	if rerr != nil {
		t.Fatalf("az group list failed: %v\nstdout=%s\nstderr=%s", rerr, out1, err1)
	}
	if !strings.Contains(out1, `"rag-prod"`) {
		t.Fatalf("az group list output missing rag-prod: %s", out1)
	}

	// 3b. Verify cached login signature was written inside isolated AZURE_CONFIG_DIR (and ~/.azure untouched!).
	if _, err := os.Stat(filepath.Join(home, ".azure")); !os.IsNotExist(err) {
		t.Fatalf("wrapper must NOT touch ~/.azure")
	}
	sigPath := filepath.Join(h.Dir(), "azure", azConfigDirName, ".repose-grant-sig")
	if b, err := os.ReadFile(sigPath); err != nil || len(strings.TrimSpace(string(b))) == 0 {
		t.Fatalf("missing cached grant sig at %s: %v", sigPath, err)
	}

	// 3c. `az storage container list --account-name ragstore --auth-mode login` works end-to-end
	//     through guestd's per-host TLS cert + connproxy's RG ownership check + sealed storage token!
	out2, err2, rerr := runAz("storage", "container", "list", "--account-name", "ragstore", "--auth-mode", "login", "-o", "json")
	if rerr != nil {
		t.Fatalf("az storage container list failed: %v\nstdout=%s\nstderr=%s", rerr, out2, err2)
	}
	if !strings.Contains(out2, `"docs"`) || blobHits.Load() == 0 {
		t.Fatalf("az storage container list missing docs (hits=%d): %s", blobHits.Load(), out2)
	}
	// 3d. `az acr repository list -n ragacr -g rag-prod` works end-to-end with proxy-side
	//     ACR OAuth2 exchange and ZERO real ACR refresh/access tokens reaching az!
	out3, err3, rerr := runAz("acr", "repository", "list", "--name", "ragacr", "--resource-group", "rag-prod", "-o", "json")
	if rerr != nil {
		t.Fatalf("az acr repository list failed: %v\nstdout=%s\nstderr=%s", rerr, out3, err3)
	}
	if !strings.Contains(out3, `"rag/worker"`) || acrHits.Load() == 0 {
		t.Fatalf("az acr repository list missing rag/worker (hits=%d): %s", acrHits.Load(), out3)
	}
	t.Logf("Empirical real az 2.93.0 end-to-end passed: ARM group list + Blob Storage container list + ACR repository list (zero setup, zero tokens in guest)")
}

// TestAzureProxyLazyCARotationRewritesBundle verifies B8: when the ephemeral
// Azure proxy CA rotates lazily during a CONNECT handshake, guestd atomically
// rewrites azure-proxy-ca.pem on disk with the new CA cert.
func TestAzureProxyLazyCARotationRewritesBundle(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	h, _ := newTestHandler(t)
	h.now = func() time.Time { return now }

	relayed := true
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{{
		Name: "azure", ConnectorId: "c-az", Kind: string(connectors.KindAzure),
		Transport: string(connectors.TransportLocal), Grant: connectors.GrantLive,
		GrantExpiresUnix: now.Add(time.Hour).Unix(), State: connectors.StateOK,
		Scope: "storage:read", Relayed: &relayed, Sealed: []byte("sealed-child"),
	}}); err != nil {
		t.Fatal(err)
	}
	caBefore, err := os.ReadFile(h.AzureProxyCAPath())
	if err != nil || len(caBefore) == 0 {
		t.Fatalf("read initial CA: %v", err)
	}

	// Advance clock into the final 24h rotation window (364d + 2h).
	now = now.Add(364*24*time.Hour + 2*time.Hour)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.ServeListener(ctx, ln) }()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "CONNECT ragstore.blob.core.windows.net:443 HTTP/1.1\r\nHost: ragstore.blob.core.windows.net:443\r\n\r\n")
	respBuf := make([]byte, 64)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := conn.Read(respBuf)
	if !strings.Contains(string(respBuf[:n]), "200 Connection Established") {
		t.Fatalf("expected 200 Connection Established, got %q", string(respBuf[:n]))
	}

	caAfter, err := os.ReadFile(h.AzureProxyCAPath())
	if err != nil || len(caAfter) == 0 {
		t.Fatalf("read rotated CA: %v", err)
	}
	if bytes.Equal(caBefore, caAfter) {
		t.Fatal("B8: lazy CA rotation during serveConnect did not rewrite azure-proxy-ca.pem on disk")
	}
}

// TestAzureEnvDefaultPreservedAcrossRestore verifies P6: EnvDefault persists in
// mcp.json so guestd Restore() keeps selecting the default Azure connector.
func TestAzureEnvDefaultPreservedAcrossRestore(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	h, _ := newTestHandler(t)
	h.now = func() time.Time { return now }
	relayed := true
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{
		{
			Name: "az-dev", ConnectorId: "c-dev", Kind: string(connectors.KindAzure),
			Transport: string(connectors.TransportLocal), Grant: connectors.GrantLive,
			GrantExpiresUnix: now.Add(time.Hour).Unix(), State: connectors.StateOK,
			Scope: "compute:read", Relayed: &relayed, Sealed: []byte("sealed-dev"),
		},
		{
			Name: "az-prod", ConnectorId: "c-prod", Kind: string(connectors.KindAzure),
			Transport: string(connectors.TransportLocal), Grant: connectors.GrantLive,
			GrantExpiresUnix: now.Add(time.Hour).Unix(), State: connectors.StateOK,
			Scope: "compute:read", Relayed: &relayed, EnvDefault: true, Sealed: []byte("sealed-prod"),
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.Restore()
	envBytes, err := os.ReadFile(filepath.Join(h.Dir(), azCLIEnvFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envBytes), "/az-prod/msi/token") {
		t.Fatalf("P6: Restore() lost EnvDefault, azure-cli.env = %s", string(envBytes))
	}
}

// TestAzWrapperSelfRecursionGuard verifies B7: with REPOSE_AZ_BIN pointing at
// the wrapper itself, the wrapper passes over itself and runs the next az. The
// next az is the test's own, because a GitHub runner has a real one in /usr/bin.
func TestAzWrapperSelfRecursionGuard(t *testing.T) {
	wrapper, err := filepath.Abs("../../../images/guest/rootfs/usr/local/bin/az")
	if err != nil {
		t.Fatal(err)
	}
	run := func(path string) (string, error) {
		cmd := exec.Command(wrapper, "--version")
		cmd.Env = []string{
			"PATH=" + path,
			"HOME=" + t.TempDir(),
			"REPOSE_AZ_BIN=" + wrapper,
			"REPOSE_CONNECTORS_DIR=" + t.TempDir(),
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "az"), []byte("#!/bin/sh\necho next-az \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := run(bin + ":/usr/bin:/bin"); err != nil || strings.TrimSpace(out) != "next-az --version" {
		t.Fatalf("the wrapper did not run the next az: %v: %s", err, out)
	}
	if _, err := os.Stat("/usr/bin/az"); err == nil {
		return // the wrapper always looks there, so it has an az to run
	}
	out, err := run("/usr/bin:/bin")
	if err == nil {
		t.Fatalf("expected exit 127 with no real az, got ok: %s", out)
	}
	if !strings.Contains(out, "InstallAzureCLIDeb") || strings.Contains(out, "uv tool") {
		t.Fatalf("B7 install hint mismatch: %s", out)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type memKeyStore struct{ rows []cpc.KeyRow }

func (m *memKeyStore) Keys(context.Context) ([]cpc.KeyRow, error) { return m.rows, nil }
func (m *memKeyStore) PostKey(_ context.Context, k cpc.KeyRow) error {
	m.rows = append(m.rows, k)
	return nil
}

type nopWrapper struct{}

func (nopWrapper) Wrap(seed []byte) ([]byte, string, error) {
	return append([]byte(nil), seed...), "v1", nil
}
func (nopWrapper) Unwrap(_ context.Context, ct []byte, _ string) ([]byte, error) {
	return append([]byte(nil), ct...), nil
}
func (nopWrapper) Refresh(_ context.Context) error { return nil }
