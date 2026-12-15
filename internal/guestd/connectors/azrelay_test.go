package connectors

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestAzureLoopbackMSIAndCONNECTRelay(t *testing.T) {
	h, _ := newTestHandler(t)

	var mu sync.Mutex
	var gotSealed []string
	var gotPaths []string
	var gotAuth []string
	scopeDeniedNext := false

	// Fake hostd vsock endpoint receiving relayed HTTP requests from guestd.
	h.DialHost = func(ctx context.Context) (netConn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer func() { _ = c2.Close() }()
			br := bufio.NewReader(c2)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			mu.Lock()
			gotSealed = append(gotSealed, req.Header.Get(connectors.HeaderSealed))
			gotPaths = append(gotPaths, req.URL.RequestURI())
			gotAuth = append(gotAuth, req.Header.Get("Authorization"))
			deny := scopeDeniedNext
			scopeDeniedNext = false
			mu.Unlock()
			if deny {
				body := `{"error":{"code":"ScopeDenied","message":"The azure grant (compute:read:my-rg) does not allow this request."}}`
				resp := &http.Response{
					StatusCode:    http.StatusForbidden,
					ProtoMajor:    1,
					ProtoMinor:    1,
					Header:        http.Header{"Content-Type": {"application/json"}, "X-Repose-Error": {"scope_denied"}},
					Body:          io.NopCloser(strings.NewReader(body)),
					ContentLength: int64(len(body)),
				}
				_ = resp.Write(c2)
				return
			}
			body := `{"value":[{"subscriptionId":"sub-1"}]}`
			resp := &http.Response{
				StatusCode:    http.StatusOK,
				ProtoMajor:    1,
				ProtoMinor:    1,
				Header:        http.Header{"Content-Type": {"application/json"}},
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)),
			}
			_ = resp.Write(c2)
		}()
		return c1, nil
	}

	// Write TWO relayed Azure connectors: "azure" and "azure-prod".
	err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{
		{
			Name:             "azure",
			ConnectorId:      "cid-1",
			Kind:             string(connectors.KindAzure),
			Transport:        string(connectors.TransportLocal),
			Relayed:          proto.Bool(true),
			Grant:            connectors.GrantLive,
			GrantExpiresUnix: time.Now().Add(time.Hour).Unix(),
			State:            connectors.StateOK,
			Scope:            "compute:read:my-rg",
			Sealed:           []byte("SEALED-AZURE-1"),
			EnvDefault:       true,
			Env: []*hostdv1.ConnectorEnv{
				{Name: "AZURE_TENANT_ID", Value: "11111111-1111-1111-1111-111111111111"},
				{Name: "AZURE_CLIENT_ID", Value: "22222222-2222-2222-2222-222222222222"},
			},
		},
		{
			Name:             "azure-prod",
			ConnectorId:      "cid-2",
			Kind:             string(connectors.KindAzure),
			Transport:        string(connectors.TransportLocal),
			Relayed:          proto.Bool(true),
			Grant:            connectors.GrantLive,
			GrantExpiresUnix: time.Now().Add(time.Hour).Unix(),
			State:            connectors.StateOK,
			Scope:            "cost:read",
			Sealed:           []byte("SEALED-AZURE-2"),
			Env: []*hostdv1.ConnectorEnv{
				{Name: "AZURE_TENANT_ID", Value: "33333333-3333-3333-3333-333333333333"},
				{Name: "AZURE_CLIENT_ID", Value: "44444444-4444-4444-4444-444444444444"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	caBytes, err := os.ReadFile(h.AzureProxyCAPath())
	if err != nil || len(caBytes) == 0 {
		t.Fatalf("azure-proxy-ca.pem not written: %v", err)
	}

	srv := httptest.NewServer(h)
	defer srv.Close()

	// 1. MSI endpoint rejects missing identity header.
	resp, err := http.Get(srv.URL + "/azure/msi/token?api-version=2019-08-01&resource=https://management.azure.com/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("MSI without header: status=%d, want 403", resp.StatusCode)
	}

	// 2. Fetch placeholder JWTs for both connectors.
	fetchMSI := func(name string) string {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/"+name+"/msi/token?api-version=2019-08-01&resource=https://management.azure.com/", nil)
		req.Header.Set("X-IDENTITY-HEADER", connectors.Placeholder)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Body.Close() }()
		if r.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(r.Body)
			t.Fatalf("MSI %s: status=%d body=%s", name, r.StatusCode, string(b))
		}
		var m struct {
			AccessToken string `json:"access_token"`
			TokenType   string `json:"token_type"`
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.AccessToken == "" || m.TokenType != "Bearer" {
			t.Fatalf("bad MSI response: %+v (%v)", m, err)
		}
		parts := strings.Split(m.AccessToken, ".")
		if len(parts) != 3 {
			t.Fatalf("MSI token is not JWT-shaped: %q", m.AccessToken)
		}
		pb, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatalf("MSI payload decode: %v", err)
		}
		if !strings.Contains(string(pb), `"repose_connector":"`+name+`"`) {
			t.Fatalf("MSI payload missing connector claim: %s", string(pb))
		}
		return m.AccessToken
	}

	tok1 := fetchMSI("azure")
	tok2 := fetchMSI("azure-prod")

	// 3. Configure an HTTPS client using guestd as HTTPS_PROXY and trusting azure-proxy-ca.pem.
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caBytes) {
		t.Fatal("failed to parse azure-proxy-ca.pem")
	}
	proxyURL, _ := url.Parse(srv.URL)
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}

	// Call management.azure.com with tok1 -> must relay with SEALED-AZURE-1 and strip Authorization.
	req1, _ := http.NewRequest(http.MethodGet, "https://management.azure.com/subscriptions?api-version=2022-12-01", nil)
	req1.Header.Set("Authorization", "Bearer "+tok1)
	r1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("HTTPS proxy call 1 failed: %v", err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS proxy call 1 status = %d", r1.StatusCode)
	}

	// Call management.azure.com with tok2 -> must route to azure-prod (SEALED-AZURE-2)!
	req2, _ := http.NewRequest(http.MethodGet, "https://management.azure.com/subscriptions?api-version=2022-12-01", nil)
	req2.Header.Set("Authorization", "Bearer "+tok2)
	r2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("HTTPS proxy call 2 failed: %v", err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS proxy call 2 status = %d", r2.StatusCode)
	}

	mu.Lock()
	if len(gotSealed) != 2 || gotSealed[0] != "SEALED-AZURE-1" || gotSealed[1] != "SEALED-AZURE-2" {
		t.Fatalf("routed seals = %v, want [SEALED-AZURE-1 SEALED-AZURE-2]", gotSealed)
	}
	if gotAuth[0] != "" || gotAuth[1] != "" {
		t.Fatalf("guest Authorization was not stripped: %v", gotAuth)
	}
	mu.Unlock()

	// 4. ScopeDenied 403 passes through verbatim without stamping last-failure.
	mu.Lock()
	scopeDeniedNext = true
	mu.Unlock()
	req3, _ := http.NewRequest(http.MethodGet, "https://management.azure.com/subscriptions/s1/resourceGroups/other-rg/providers/Microsoft.Compute/virtualMachines", nil)
	req3.Header.Set("Authorization", "Bearer "+tok1)
	r3, err := client.Do(req3)
	if err != nil {
		t.Fatalf("scope denied call failed: %v", err)
	}
	b3, _ := io.ReadAll(r3.Body)
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusForbidden || !strings.Contains(string(b3), "ScopeDenied") {
		t.Fatalf("scope denied answer: status=%d body=%s", r3.StatusCode, string(b3))
	}
	if _, err := os.Stat(h.Dir() + "/azure/" + LastFailureFile); err == nil {
		t.Fatal("scope_denied must not stamp last-failure (would overwrite agent message in mcpshim)")
	}

	// 5. CONNECT to non-Azure host is refused.
	reqBad, _ := http.NewRequest(http.MethodGet, "https://evil.example.com/secret", nil)
	if rBad, err := client.Do(reqBad); err == nil {
		_ = rBad.Body.Close()
		t.Fatalf("CONNECT to evil.example.com unexpectedly succeeded: %d", rBad.StatusCode)
	}

	// 6. Removing Azure connectors cleans up azure-proxy-ca.pem.
	if err := h.Write(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.AzureProxyCAPath()); !os.IsNotExist(err) {
		t.Fatalf("azure-proxy-ca.pem was not removed after connectors cleared: %v", err)
	}
}

func TestAzureProxyCARenewal(t *testing.T) {
	var p azProxyTLS
	t0 := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	ca1, _, err := p.ensure(t0)
	if err != nil {
		t.Fatal(err)
	}
	// Well before expiry: returns cached CA.
	ca2, _, err := p.ensure(t0.Add(180 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if string(ca1) != string(ca2) {
		t.Fatal("CA regenerated prematurely")
	}
	// Within 24 hours of expiry: regenerates a fresh CA.
	ca3, _, err := p.ensure(t0.Add(365*24*time.Hour - 12*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if string(ca1) == string(ca3) {
		t.Fatal("CA did not regenerate within 24 hours of expiry")
	}
}
