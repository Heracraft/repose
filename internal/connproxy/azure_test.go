package connproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// TestAzureSealedRelayAndEnforcement verifies end-to-end Azure child
// derivation, seal size bounds, server-side narrow scope enforcement,
// anti-smuggling, method-override stripping, immediate revocation, and log
// privacy in connproxy (DECISIONS I-2338).
func TestAzureSealedRelayAndEnforcement(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	var mu sync.Mutex
	var upstreamCalls []struct {
		Method      string
		Path        string
		Auth        string
		Override    string
		OriginalURL string
		RewriteURL  string
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamCalls = append(upstreamCalls, struct {
			Method      string
			Path        string
			Auth        string
			Override    string
			OriginalURL string
			RewriteURL  string
		}{
			Method:      r.Method,
			Path:        r.URL.RequestURI(),
			Auth:        r.Header.Get("Authorization"),
			Override:    r.Header.Get("X-HTTP-Method-Override"),
			OriginalURL: r.Header.Get("X-Original-Url"),
			RewriteURL:  r.Header.Get("X-Rewrite-Url"),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ring, _, err := LoadRing(context.Background(), &memStore{}, newMemWrap(t), nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	hostID := "11111111-1111-7111-8111-111111111111"
	guestID := "22222222-2222-7222-8222-222222222222"
	connID := "33333333-3333-7333-8333-333333333333"
	lists := NewLists(clock)
	lists.Set(cpc.State{
		At:         now.UnixMilli(),
		Placements: []cpc.Placement{{GuestID: guestID, HostID: hostID}},
		Hosts:      []cpc.HostCert{{HostID: hostID, CertSerials: []string{"1"}}},
	})

	// Rewrite management.azure.com to our TLS test double.
	baseTr := upstream.Client().Transport
	rewriteTr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "management.azure.com" {
			t.Errorf("unexpected upstream host %q, want management.azure.com", r.URL.Host)
		}
		clone := r.Clone(r.Context())
		clone.URL.Host = strings.TrimPrefix(upstream.URL, "https://")
		return baseTr.RoundTrip(clone)
	})

	var caller string
	srv := &Server{
		Ring:     ring,
		Lists:    lists,
		Upstream: rewriteTr,
		Log:      logger,
		Now:      func() time.Time { return now },
		Caller:   func(*http.Request) string { return caller },
		Serial:   func(*http.Request) string { return "1" },
	}

	binding := cpc.Binding{
		AccountID:   "acct-1",
		ProjectID:   "proj-1",
		GuestID:     guestID,
		ConnectorID: connID,
		GrantID:     "grant-1",
	}

	derive := func(req cpc.DeriveRequest) (int, cpc.DeriveResponse) {
		caller = cpc.CNAPI
		body, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPost, cpc.PathDerive, bytes.NewReader(body))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		var out cpc.DeriveResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	// 1. Realistic 2 KiB Entra JWT + 10-part narrow scope fits comfortably within MaxSealedBytes.
	realisticToken := "eyJ0eXAiOiJKV1QiLCJhbGciOiJSUzI1NiJ9." + strings.Repeat("a", 1800) + ".sig"
	tenParts := "aks:read:my-rg,compute:edit:my-rg,cost:read,dns:edit:my-rg,keyvault:read:my-rg,logs:read:my-rg,monitor:read:my-rg,network:read:my-rg,quotas:read,storage:read:my-rg"
	code, tenRes := derive(cpc.DeriveRequest{
		Azure:   &connectors.AzureSpec{Token: realisticToken, Scope: tenParts},
		Binding: binding,
		Exp:     now.Add(time.Hour).Unix(),
	})
	if code != http.StatusOK || len(tenRes.Child) == 0 {
		t.Fatalf("derive 10-part azure child: status=%d res=%+v", code, tenRes)
	}
	if len(tenRes.Child) > connectors.MaxSealedBytes {
		t.Fatalf("10-part sealed azure child too large: %d > %d", len(tenRes.Child), connectors.MaxSealedBytes)
	}
	t.Logf("10-part Azure sealed child size (with 1.8 KiB Entra JWT): %d bytes (limit %d)", len(tenRes.Child), connectors.MaxSealedBytes)

	// Re-deriving an Azure child is refused (must exchange anew from Entra).
	if rc, _ := derive(cpc.DeriveRequest{Child: tenRes.Child, Binding: binding, Exp: now.Add(time.Hour).Unix()}); rc != http.StatusBadRequest {
		t.Fatalf("re-derive azure child status = %d, want 400", rc)
	}
	// Invalid narrow scope is refused at derive.
	if rc, _ := derive(cpc.DeriveRequest{Azure: &connectors.AzureSpec{Token: "tok", Scope: "cost:edit"}, Binding: binding, Exp: now.Add(time.Hour).Unix()}); rc != http.StatusBadRequest {
		t.Fatalf("invalid narrow scope status = %d, want 400", rc)
	}

	// 2. Narrow grant child: compute:edit:my-rg,storage:read:my-rg,cost:read
	narrowTok := "entra-narrow-secret-token"
	code, narrowRes := derive(cpc.DeriveRequest{
		Azure:   &connectors.AzureSpec{Token: narrowTok, Scope: "compute:edit:my-rg,storage:read:my-rg,cost:read"},
		Binding: binding,
		Exp:     now.Add(time.Hour).Unix(),
	})
	if code != http.StatusOK {
		t.Fatalf("derive narrow child: %d", code)
	}

	doRelay := func(child []byte, method, rawPath string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		caller = hostID
		r := httptest.NewRequest(method, "http://proxy"+cpc.RequestPathPrefix+connID+rawPath, nil)
		r.RequestURI = cpc.RequestPathPrefix + connID + rawPath
		r.Header.Set(connectors.HeaderSource, "guest="+guestID)
		r.Header.Set(connectors.HeaderSealed, string(child))
		r.Header.Set(HeaderConnector, "azure")
		r.Header.Set("Authorization", "Bearer placeholder-from-guest")
		for k, v := range extraHeaders {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	sub := "00000000-0000-0000-0000-000000000001"

	// Allowed: GET VM in my-rg (also verify X-HTTP-Method-Override, X-Original-Url, and X-Rewrite-Url are stripped!).
	w := doRelay(narrowRes.Child, http.MethodGet,
		"/subscriptions/"+sub+"/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1?api-version=2024-07-01",
		map[string]string{
			"X-HTTP-Method-Override": "DELETE",
			"X-Original-Url":         "/subscriptions/" + sub + "/resourceGroups/other-rg/providers/Microsoft.Compute/virtualMachines/vm2",
			"X-Rewrite-Url":          "/subscriptions/" + sub + "/providers/Microsoft.Authorization/roleAssignments/1",
		})
	if w.Code != http.StatusOK {
		t.Fatalf("allowed compute GET = %d: %s", w.Code, w.Body.String())
	}
	mu.Lock()
	if len(upstreamCalls) != 1 || upstreamCalls[0].Auth != "Bearer "+narrowTok || upstreamCalls[0].Override != "" ||
		upstreamCalls[0].OriginalURL != "" || upstreamCalls[0].RewriteURL != "" {
		t.Fatalf("unexpected upstream call: %+v", upstreamCalls)
	}
	mu.Unlock()

	// Allowed: POST CostManagement query on cost:read.
	w = doRelay(narrowRes.Child, http.MethodPost, "/subscriptions/"+sub+"/providers/Microsoft.CostManagement/query?api-version=2023-11-01", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("allowed cost POST query = %d: %s", w.Code, w.Body.String())
	}

	// Denied requests MUST return 403 ScopeDenied (or 400 for literal ..) and NEVER reach upstream!
	beforeDenied := len(upstreamCalls)
	denied := []struct {
		name   string
		method string
		path   string
		status int
	}{
		{"wrong rg", "GET", "/subscriptions/" + sub + "/resourceGroups/other-rg/providers/Microsoft.Compute/virtualMachines/vm1", 403},
		{"storage listKeys on read", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Storage/storageAccounts/sa1/listKeys", 403},
		{"rbac escalation via extension resource", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/providers/Microsoft.Authorization/roleAssignments/1111", 403},
		{"batch api bypass", "POST", "/batch?api-version=2020-06-01", 403},
		{"encoded traversal %2e%2e", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/%2e%2e/other-rg/providers/Microsoft.Compute/virtualMachines/vm1", 400},
		{"encoded slash %2f", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg%2fother-rg/providers/Microsoft.Compute/virtualMachines/vm1", 403},
		{"encoded backslash %5c", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/%5cother-rg/providers/Microsoft.Compute/virtualMachines/vm1", 403},
		{"double encoded %252e", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/%252e%252e/other-rg/providers/Microsoft.Compute/virtualMachines/vm1", 403},
		{"double slash //", "GET", "//subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1", 403},
		{"literal dotdot", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/../other-rg/providers/Microsoft.Compute/virtualMachines/vm1", 400},
	}
	for _, tc := range denied {
		w := doRelay(narrowRes.Child, tc.method, tc.path, nil)
		if w.Code != tc.status {
			t.Errorf("%s: got status %d, want %d (body: %s)", tc.name, w.Code, tc.status, w.Body.String())
		}
		if tc.status == 403 && w.Header().Get("X-Repose-Error") != "scope_denied" {
			t.Errorf("%s: missing X-Repose-Error: scope_denied header", tc.name)
		}
	}
	mu.Lock()
	afterDenied := len(upstreamCalls)
	mu.Unlock()
	if afterDenied != beforeDenied {
		t.Fatalf("%d denied requests leaked through to upstream!", afterDenied-beforeDenied)
	}

	// 3. Immediate revocation: revoking narrowRes.SID blocks the next call with 403 grant_ended.
	lists.Set(cpc.State{
		At:         now.UnixMilli(),
		RevokedSID: []string{narrowRes.SID},
		Placements: []cpc.Placement{{GuestID: guestID, HostID: hostID}},
		Hosts:      []cpc.HostCert{{HostID: hostID, CertSerials: []string{"1"}}},
	})
	w = doRelay(narrowRes.Child, http.MethodGet,
		"/subscriptions/"+sub+"/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1", nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), connectors.ErrGrantEnded) {
		t.Fatalf("revoked child: status=%d body=%s", w.Code, w.Body.String())
	}

	// 4. Privacy invariant: logs MUST NEVER contain tenant path, RG name, subscription ID, or Entra token!
	logs := logBuf.String()
	for _, secret := range []string{narrowTok, realisticToken, "my-rg", "other-rg", sub, "virtualMachines"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("connproxy log leaked %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, `"outcome":"scope_denied"`) {
		t.Fatalf("expected outcome=scope_denied in logs:\n%s", logs)
	}
}
