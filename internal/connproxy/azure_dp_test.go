package connproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/obs"
)

// TestAzureDataPlaneSealSizing verifies that a realistic 1.8 KiB ARM JWT + all
// 5 realistic 1.8 KiB data-plane JWTs + a 10-part narrow scope fits well inside
// MaxSealedBytes (32 KiB) and round-trips cleanly.
func TestAzureDataPlaneSealSizing(t *testing.T) {
	now := time.Unix(1_760_000_000, 0)
	clock := func() time.Time { return now }
	ring, _, err := LoadRing(context.Background(), &memStore{}, newMemWrap(t), nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	b := cpc.Binding{
		AccountID: "acct-1", ProjectID: "proj-1", GuestID: "guest-1",
		ConnectorID: "conn-1", GrantID: "grant-1",
	}
	tok1800 := func(tag string) string {
		return "eyJhbGciOiJSUzI1NiJ9." + tag + strings.Repeat("a", 1780-len(tag)) + ".sig"
	}
	res, err := ring.MakeAzureChild(b, now.Add(time.Hour).Unix(), &connectors.AzureSpec{
		Token:    tok1800("arm"),
		Scope:    "acr:edit:rag-prod,compute:read:rag-prod,containerapps:edit:rag-prod,dns:edit:rag-prod,keyvault:edit:rag-prod,logs:read:rag-prod,monitor:read:rag-prod,network:read:rag-prod,openai:edit:rag-prod,storage:edit:rag-prod",
		TenantID: "11111111-1111-1111-1111-111111111111",
		Tokens: map[string]string{
			"storage":  tok1800("sto"),
			"acr":      tok1800("acr"),
			"openai":   tok1800("oai"),
			"keyvault": tok1800("kv"),
			"logs":     tok1800("log"),
		},
	}, now)
	if err != nil {
		t.Fatalf("MakeAzureChild all-5-dp + 10-part scope failed: %v", err)
	}
	if len(res.Child) > connectors.MaxSealedBytes {
		t.Fatalf("sealed child %d > MaxSealedBytes (%d)", len(res.Child), connectors.MaxSealedBytes)
	}
	t.Logf("All-5-data-plane + 10-part Azure sealed child size (6x 1.8 KiB JWTs): %d bytes (limit %d)", len(res.Child), connectors.MaxSealedBytes)
	ch, err := ring.OpenChild(res.Child)
	if err != nil {
		t.Fatalf("OpenChild: %v", err)
	}
	if len(ch.Azure.Tokens) != 5 || ch.Azure.TenantID != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("reopened AzureSpec = %+v", ch.Azure)
	}
}

// TestAzureDataPlaneRelayAndRGIsolation verifies:
//   - Strict RG ownership verification for storage, keyvault, openai (including
//     customSubDomainName != account name), logs, and acr;
//   - Cross-RG requests fail CLOSED with 403 ScopeDenied;
//   - Singleflight + 60s TTL cache deduplicates concurrent ARM RG lookups;
//   - Proxy-side ACR token exchange never leaks Entra, refresh, or ACR JWTs to
//     the guest, and enforces read-only actions on acr:read;
//   - Key Vault read blocks secret values and edit blocks purge;
//   - Privacy invariant: logs contain zero paths, hostnames, RG names, or tokens.
func TestAzureDataPlaneRelayAndRGIsolation(t *testing.T) {
	now := time.Unix(1_760_000_000, 0)
	clock := func() time.Time { return now }
	ring, _, err := LoadRing(context.Background(), &memStore{}, newMemWrap(t), nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	hostID := "01950000-0000-7000-8000-000000000001"
	guestID := "guest-dp-1"
	connID := "conn-az-dp"

	const (
		armTok     = "real-arm-token-secret"
		storageTok = "real-storage-token-secret"
		kvTok      = "real-keyvault-token-secret"
		openaiTok  = "real-openai-token-secret"
		logsTok    = "real-logs-token-secret"
		acrEntra   = "real-acr-entra-token-secret"
		acrRefresh = "real-acr-refresh-token-secret"
		acrJWT     = "real-acr-registry-jwt-secret"
		wsRag      = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
		wsProd     = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	)

	var armStorageLookups atomic.Int32
	var mu sync.Mutex
	var upstreamLog []string

	// Fake upstream handling ARM + all 5 Azure data-plane hosts.
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		upstreamLog = append(upstreamLog, req.Method+" https://"+req.URL.Host+req.URL.RequestURI())
		mu.Unlock()

		// Ensure X-Repose-* and smuggling headers NEVER reach upstream.
		for k := range req.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-repose-") || strings.HasPrefix(strings.ToLower(k), "repose-") {
				t.Errorf("leaked internal header %q to upstream %s", k, req.URL.Host)
			}
		}

		makeResp := func(status int, body string, hdrs map[string]string) *http.Response {
			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			for k, v := range hdrs {
				h.Set(k, v)
			}
			return &http.Response{
				StatusCode: status,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}
		}

		switch req.URL.Host {
		case "management.azure.com":
			if req.Header.Get("Authorization") != "Bearer "+armTok {
				return makeResp(401, `{"error":"bad arm token"}`, nil), nil
			}
			p := req.URL.Path
			switch p {
			case "/subscriptions":
				return makeResp(200, `{"value":[{"subscriptionId":"sub-1"}]}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.Storage/storageAccounts/ragstore":
				armStorageLookups.Add(1)
				return makeResp(200, `{"name":"ragstore"}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.KeyVault/vaults/ragkv":
				return makeResp(200, `{"name":"ragkv"}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.ContainerRegistry/registries/ragacr":
				return makeResp(200, `{"name":"ragacr"}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.CognitiveServices/accounts":
				// Custom subdomain "rag-ai-sub" differs from ARM account name "rag-ai-acct"!
				return makeResp(200, `{"value":[{"name":"rag-ai-acct","properties":{"customSubDomainName":"rag-ai-sub","endpoint":"https://rag-ai-sub.openai.azure.com/"}}]}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.OperationalInsights/workspaces":
				return makeResp(200, `{"value":[{"name":"rag-ws","properties":{"customerId":"`+wsRag+`"}}]}`, nil), nil
			default:
				return makeResp(404, `{"error":{"code":"ResourceNotFound"}}`, nil), nil
			}

		case "ragstore.blob.core.windows.net":
			if req.Header.Get("Authorization") != "Bearer "+storageTok {
				return makeResp(401, `{"error":"wrong storage token"}`, nil), nil
			}
			return makeResp(200, `{"ok":"blob","path":"`+req.URL.Path+`"}`, nil), nil

		case "otherprodstore01.blob.core.windows.net":
			t.Errorf("cross-RG storage request reached upstream!")
			return makeResp(200, `{"leaked":true}`, nil), nil

		case "ragkv.vault.azure.net":
			if req.Header.Get("Authorization") != "Bearer "+kvTok {
				return makeResp(401, `{"error":"wrong kv token"}`, nil), nil
			}
			return makeResp(200, `{"value":"secret-ok"}`, nil), nil

		case "rag-ai-sub.openai.azure.com":
			if req.Header.Get("Authorization") != "Bearer "+openaiTok {
				return makeResp(401, `{"error":"wrong openai token"}`, nil), nil
			}
			return makeResp(200, `{"choices":[{"message":{"content":"hi"}}]}`, nil), nil

		case "api.loganalytics.io":
			if req.Header.Get("Authorization") != "Bearer "+logsTok {
				return makeResp(401, `{"error":"wrong logs token"}`, nil), nil
			}
			return makeResp(200, `{"tables":[]}`, nil), nil

		case "ragacr.azurecr.io":
			switch req.URL.Path {
			case "/oauth2/exchange":
				b, _ := io.ReadAll(req.Body)
				if !strings.Contains(string(b), "access_token="+acrEntra) {
					return makeResp(401, `{"error":"bad entra token"}`, nil), nil
				}
				return makeResp(200, `{"refresh_token":"`+acrRefresh+`"}`, nil), nil
			case "/oauth2/token":
				b, _ := io.ReadAll(req.Body)
				if !strings.Contains(string(b), "refresh_token="+acrRefresh) {
					return makeResp(401, `{"error":"bad refresh token"}`, nil), nil
				}
				return makeResp(200, `{"access_token":"`+acrJWT+`"}`, nil), nil
			case "/acr/v1/_catalog":
				if req.Header.Get("Authorization") != "Bearer "+acrJWT {
					return makeResp(401, `{"errors":[{"code":"UNAUTHORIZED"}]}`, map[string]string{
						"WWW-Authenticate": `Bearer realm="https://ragacr.azurecr.io/oauth2/token",service="ragacr.azurecr.io",scope="registry:catalog:*"`,
					}), nil
				}
				return makeResp(200, `{"repositories":["app/api"]}`, nil), nil
			}
		}
		return makeResp(404, `{"error":"unhandled"}`, nil), nil
	})

	var logBuf bytes.Buffer
	lists := NewLists(clock)
	lists.Set(cpc.State{
		At:         now.UnixMilli(),
		Placements: []cpc.Placement{{GuestID: guestID, HostID: hostID}},
		Hosts:      []cpc.HostCert{{HostID: hostID, CertSerials: []string{"1"}}},
	})
	srv := &Server{
		Ring:     ring,
		Lists:    lists,
		Upstream: upstream,
		Metrics:  NewMetrics(nil),
		Egress:   NewEgress(nil, nil),
		Log:      obs.NewLogger(obs.LogOptions{Component: obs.ComponentConnectorProxy, Writer: &logBuf}),
		Now:      clock,
		Caller:   func(*http.Request) string { return hostID },
		Serial:   func(*http.Request) string { return "1" },
	}

	seal := func(scope string) []byte {
		t.Helper()
		res, err := ring.MakeAzureChild(cpc.Binding{
			AccountID: "acct-1", ProjectID: "proj-1", GuestID: guestID, ConnectorID: connID, GrantID: "grant-1",
		}, now.Add(time.Hour).Unix(), &connectors.AzureSpec{
			Token:    armTok,
			Scope:    scope,
			TenantID: "11111111-1111-1111-1111-111111111111",
			Tokens: map[string]string{
				"storage":  storageTok,
				"keyvault": kvTok,
				"openai":   openaiTok,
				"logs":     logsTok,
				"acr":      acrEntra,
			},
		}, now)
		if err != nil {
			t.Fatalf("MakeAzureChild(%q): %v", scope, err)
		}
		return res.Child
	}

	doReq := func(sealed []byte, method, azHost, path, body string, extraHdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/r/"+connID+path, strings.NewReader(body))
		req.Header.Set(connectors.HeaderSource, "guest="+guestID)
		req.Header.Set(connectors.HeaderSealed, string(sealed))
		req.Header.Set(HeaderConnector, "azure")
		req.Header.Set(connectors.HeaderAzureHost, azHost)
		req.Header.Set("Authorization", "Bearer placeholder-guest-token")
		for k, v := range extraHdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Storage RG isolation + singleflight caching.
	stoSealed := seal("storage:edit:rag-prod")
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doReq(stoSealed, "PUT", "ragstore.blob.core.windows.net", "/docs/hello.txt", "hi", nil)
			if rec.Code != 200 {
				t.Errorf("ragstore PUT = %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	if n := armStorageLookups.Load(); n != 1 {
		t.Fatalf("expected 1 singleflight+cached ARM lookup for 10 concurrent blob requests, got %d", n)
	}
	// Cross-RG storage account MUST fail closed with 403 ScopeDenied!
	rec := doReq(stoSealed, "GET", "otherprodstore01.blob.core.windows.net", "/backups/db.sql", "", nil)
	if rec.Code != 403 || rec.Header().Get("X-Repose-Error") != "scope_denied" {
		t.Fatalf("cross-RG storage = %d (%s), want 403 scope_denied", rec.Code, rec.Body.String())
	}

	// 2. Key Vault: read allows list only (no secret values); edit allows secret value but denies purge.
	kvRead := seal("keyvault:read:rag-prod")
	if r := doReq(kvRead, "GET", "ragkv.vault.azure.net", "/secrets?api-version=7.4", "", nil); r.Code != 200 {
		t.Fatalf("kv read list secrets = %d: %s", r.Code, r.Body.String())
	}
	if r := doReq(kvRead, "GET", "ragkv.vault.azure.net", "/secrets/db-pass?api-version=7.4", "", nil); r.Code != 403 {
		t.Fatalf("kv read get secret value = %d, want 403", r.Code)
	}
	kvEdit := seal("keyvault:edit:rag-prod")
	if r := doReq(kvEdit, "GET", "ragkv.vault.azure.net", "/secrets/db-pass?api-version=7.4", "", nil); r.Code != 200 {
		t.Fatalf("kv edit get secret value = %d: %s", r.Code, r.Body.String())
	}
	if r := doReq(kvEdit, "DELETE", "ragkv.vault.azure.net", "/deletedsecrets/db-pass?api-version=7.4", "", nil); r.Code != 403 {
		t.Fatalf("kv edit purge secret = %d, want 403", r.Code)
	}

	// 3. OpenAI custom subdomain != account name verified via RG list fallback.
	oaiEdit := seal("openai:edit:rag-prod")
	if r := doReq(oaiEdit, "POST", "rag-ai-sub.openai.azure.com", "/openai/deployments/gpt4/chat/completions", `{"messages":[]}`, nil); r.Code != 200 {
		t.Fatalf("openai edit custom subdomain = %d: %s", r.Code, r.Body.String())
	}

	// 4. Log Analytics workspace RG isolation.
	logsRead := seal("logs:read:rag-prod")
	if r := doReq(logsRead, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsRag+"/query", `{"query":"Heartbeat"}`, nil); r.Code != 200 {
		t.Fatalf("logs read rag-prod workspace = %d: %s", r.Code, r.Body.String())
	}
	if r := doReq(logsRead, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsProd+"/query", `{"query":"Heartbeat"}`, nil); r.Code != 403 {
		t.Fatalf("logs read cross-RG workspace = %d, want 403", r.Code)
	}

	// 5. ACR proxy-side token exchange (ZERO real tokens in guest!).
	acrRead := seal("acr:read:rag-prod")
	// 5a. Unauthenticated GET /v2/ probe returns synthetic Bearer challenge.
	probe := doReq(acrRead, "GET", "ragacr.azurecr.io", "/v2/", "", map[string]string{connectors.HeaderAzureProbe: "1"})
	if probe.Code != 401 || probe.Header().Get(connectors.HeaderACRChallenge) != "1" || !strings.Contains(probe.Header().Get("WWW-Authenticate"), "https://ragacr.azurecr.io/oauth2/token") {
		t.Fatalf("acr probe = %d hdrs=%v", probe.Code, probe.Header())
	}
	// 5b. POST /oauth2/exchange returns placeholder (never real refresh token).
	exRec := doReq(acrRead, "POST", "ragacr.azurecr.io", "/oauth2/exchange", "grant_type=access_token&service=ragacr.azurecr.io&access_token=placeholder", nil)
	if exRec.Code != 200 || strings.Contains(exRec.Body.String(), acrRefresh) || !strings.Contains(exRec.Body.String(), connectors.Placeholder) {
		t.Fatalf("acr exchange leaked or failed: %d %s", exRec.Code, exRec.Body.String())
	}
	// 5c. POST /oauth2/token blocks push scope on acr:read, returns placeholder JWT on pull.
	if tokPush := doReq(acrRead, "POST", "ragacr.azurecr.io", "/oauth2/token", "grant_type=refresh_token&scope=repository:app:push", nil); tokPush.Code != 403 {
		t.Fatalf("acr read token push scope = %d, want 403", tokPush.Code)
	}
	tokPull := doReq(acrRead, "POST", "ragacr.azurecr.io", "/oauth2/token", "grant_type=refresh_token&scope=repository:app:pull", nil)
	if tokPull.Code != 200 || strings.Contains(tokPull.Body.String(), acrJWT) {
		t.Fatalf("acr token leaked or failed: %d %s", tokPull.Code, tokPull.Body.String())
	}
	// 5d. Real data-plane catalog request transparently exchanges inside connproxy!
	catRec := doReq(acrRead, "GET", "ragacr.azurecr.io", "/acr/v1/_catalog", "", nil)
	if catRec.Code != 200 || !strings.Contains(catRec.Body.String(), "app/api") {
		t.Fatalf("acr catalog = %d %s", catRec.Code, catRec.Body.String())
	}
	var catOut map[string]any
	if json.Unmarshal(catRec.Body.Bytes(), &catOut) != nil {
		t.Fatalf("catalog JSON invalid: %s", catRec.Body.String())
	}

	// 6. Privacy invariant: logs MUST NEVER contain hostnames, paths, RG names, or any token!
	logs := logBuf.String()
	for _, forbidden := range []string{
		armTok, storageTok, kvTok, openaiTok, logsTok, acrEntra, acrRefresh, acrJWT,
		"ragstore", "otherprodstore01", "rag-prod", "ragkv", "rag-ai-sub", "db-pass", wsRag,
	} {
		if strings.Contains(logs, forbidden) {
			t.Errorf("privacy violation: connproxy log contains %q", forbidden)
		}
	}
}

// TestAzureDataPlaneAuditHardening covers B3, B4, B5, B6, and P5 regressions:
//   - B3: decoy OpenAI account name and decoy Log Analytics workspace name denied;
//   - B4: cross-RG Storage x-ms-copy-source denied; same-RG copy allowed with
//     x-ms-copy-source-authorization stripped;
//   - B5: Log Analytics ?workspaces=, JSON workspaces, KQL workspace()/app(),
//     and malformed JSON denied on RG-scoped grants;
//   - B6: quote-aware WWW-Authenticate scope="repository:app:pull,push",
//     GET /oauth2/token + multi-scope param + trailing-slash /oauth2/* +
//     non-GET/POST /oauth2/* rejection + stale refresh token eviction;
//   - P5: same-origin nextLink pagination in ARM lookups.
func TestAzureDataPlaneAuditHardening(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ring, _, err := LoadRing(context.Background(), &memStore{}, newMemWrap(t), nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	const (
		armTok     = "ARM_HARDEN_TOK"
		storageTok = "STO_HARDEN_TOK"
		openaiTok  = "OAI_HARDEN_TOK"
		logsTok    = "LOG_HARDEN_TOK"
		acrEntra   = "ACR_ENTRA_HARDEN"
		wsPage2    = "22222222-2222-2222-2222-222222222222"
		wsDecoy    = "33333333-3333-3333-3333-333333333333"
	)

	var (
		copyAuthSeen    atomic.Bool
		acrExchangeCnt  atomic.Int32
		acrRefreshState atomic.Int32 // 1 = stale refresh1, 2 = fresh refresh2
		acrDirectOAuth  atomic.Bool
	)

	makeResp := func(status int, body string, hdrs map[string]string) *http.Response {
		h := http.Header{"Content-Type": {"application/json"}}
		for k, v := range hdrs {
			h.Set(k, v)
		}
		return &http.Response{
			StatusCode: status,
			Header:     h,
			Body:       io.NopCloser(strings.NewReader(body)),
		}
	}

	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "management.azure.com":
			switch req.URL.Path {
			case "/subscriptions":
				return makeResp(200, `{"value":[{"subscriptionId":"sub-1"}]}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.Storage/storageAccounts/ragstore",
				"/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.Storage/storageAccounts/ragstore2":
				return makeResp(200, `{"name":"ok"}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.ContainerRegistry/registries/ragacr":
				return makeResp(200, `{"name":"ragacr"}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.CognitiveServices/accounts/prod-ai":
				// B3 decoy: account named "prod-ai" inside rag-prod, but its endpoint is decoy.openai.azure.com!
				return makeResp(200, `{"name":"prod-ai","properties":{"endpoint":"https://decoy.openai.azure.com/"}}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.CognitiveServices/accounts":
				return makeResp(200, `{"value":[{"name":"prod-ai","properties":{"endpoint":"https://decoy.openai.azure.com/"}},{"name":"prod-ai-reg","properties":{"endpoint":"https://eastus.api.cognitive.microsoft.com/"}}]}`, nil), nil
			case "/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.OperationalInsights/workspaces":
				if req.URL.Query().Get("page") == "2" {
					return makeResp(200, `{"value":[{"name":"ws-p2","properties":{"customerId":"`+wsPage2+`"}}]}`, nil), nil
				}
				// B3 decoy: workspace named wsDecoy whose real customerId is different!
				// P5: page 1 points to page 2 via same-origin nextLink.
				return makeResp(200, `{"value":[{"name":"`+wsDecoy+`","properties":{"customerId":"99999999-9999-9999-9999-999999999999"}}],"nextLink":"https://management.azure.com/subscriptions/sub-1/resourceGroups/rag-prod/providers/Microsoft.OperationalInsights/workspaces?api-version=2023-09-01&page=2"}`, nil), nil
			default:
				return makeResp(404, `{"error":"not_found"}`, nil), nil
			}
		case "ragstore.blob.core.windows.net":
			if req.Header.Get("X-Ms-Copy-Source-Authorization") != "" {
				copyAuthSeen.Store(true)
			}
			return makeResp(200, `{"copied":true}`, nil), nil
		case "api.loganalytics.io":
			return makeResp(200, `{"tables":[]}`, nil), nil
		case "ragacr.azurecr.io":
			switch req.URL.Path {
			case "/oauth2/exchange":
				n := acrExchangeCnt.Add(1)
				acrRefreshState.Store(n)
				if n == 1 {
					return makeResp(200, `{"refresh_token":"stale-refresh-1"}`, nil), nil
				}
				return makeResp(200, `{"refresh_token":"fresh-refresh-2"}`, nil), nil
			case "/oauth2/token":
				b, _ := io.ReadAll(req.Body)
				vals, _ := url.ParseQuery(string(b))
				if vals.Get("refresh_token") == "stale-refresh-1" && vals.Get("scope") == "repository:app:pull,push" {
					// Simulate stale refresh token rejection on Step 2!
					return makeResp(401, `{"errors":[{"code":"UNAUTHORIZED"}]}`, nil), nil
				}
				return makeResp(200, `{"access_token":"jwt-for-`+vals.Get("scope")+`"}`, nil), nil
			case "/v2/app/manifests/latest":
				if req.Header.Get("Authorization") != "Bearer jwt-for-repository:app:pull,push" {
					return makeResp(401, `{}`, map[string]string{
						"WWW-Authenticate": `Bearer realm="https://ragacr.azurecr.io/oauth2/token",service="ragacr.azurecr.io",scope="repository:app:pull,push"`,
					}), nil
				}
				return makeResp(200, `{"pushed":true}`, nil), nil
			case "/v2/_catalog":
				if req.Header.Get("Authorization") != "Bearer jwt-for-registry:catalog:*" {
					return makeResp(401, `{}`, map[string]string{
						"WWW-Authenticate": `Bearer realm="https://ragacr.azurecr.io/oauth2/token",service="ragacr.azurecr.io",scope="registry:catalog:*"`,
					}), nil
				}
				return makeResp(200, `{"repositories":["app"]}`, nil), nil
			default:
				if strings.HasPrefix(strings.ToLower(req.URL.Path), "/oauth2") {
					acrDirectOAuth.Store(true)
				}
				return makeResp(404, `{}`, nil), nil
			}
		}
		return makeResp(500, `{}`, nil), nil
	})

	lists := NewLists(clock)
	lists.Set(cpc.State{
		At:         now.UnixMilli(),
		Placements: []cpc.Placement{{GuestID: "g1", HostID: "h1"}},
		Hosts:      []cpc.HostCert{{HostID: "h1", CertSerials: []string{"serial-1"}}},
	})
	srv := &Server{
		Ring:     ring,
		Lists:    lists,
		Upstream: upstream,
		Metrics:  NewMetrics(nil),
		Egress:   NewEgress(nil, nil),
		Now:      clock,
		Caller:   func(*http.Request) string { return "h1" },
		Serial:   func(*http.Request) string { return "serial-1" },
		Log:      obs.Nop(obs.ComponentConnectorProxy),
	}
	seal := func(sid, scope string) string {
		res, err := ring.MakeAzureChild(cpc.Binding{
			AccountID: "a1", ProjectID: "p1", GuestID: "g1", ConnectorID: "c-az", GrantID: "gr1",
		}, now.Add(time.Hour).Unix(), &connectors.AzureSpec{
			Token: armTok, Scope: scope, TenantID: "11111111-1111-1111-1111-111111111111",
			Tokens: map[string]string{"storage": storageTok, "openai": openaiTok, "logs": logsTok, "acr": acrEntra},
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		_ = sid
		return string(res.Child)
	}
	doReq := func(sealed, method, host, path, body string, extra map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, cpc.RequestPathPrefix+"c-az"+path, strings.NewReader(body))
		req.Header.Set(connectors.HeaderSource, "guest=g1")
		req.Header.Set(connectors.HeaderSealed, sealed)
		req.Header.Set(HeaderConnector, "azure")
		req.Header.Set(connectors.HeaderAzureHost, host)
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.relay(rec, req, "h1")
		return rec
	}

	// B3: decoy CognitiveServices account name must NOT match prod-ai.openai.azure.com.
	oai := seal("sid-oai", "openai:edit:rag-prod")
	if r := doReq(oai, "POST", "prod-ai.openai.azure.com", "/openai/deployments/gpt/chat/completions", `{}`, nil); r.Code != 403 {
		t.Fatalf("B3 decoy openai account = %d, want 403", r.Code)
	}
	if r := doReq(oai, "POST", "prod-ai-reg.openai.azure.com", "/openai/deployments/gpt/chat/completions", `{}`, nil); r.Code != 403 {
		t.Fatalf("B3 regional-endpoint decoy openai = %d, want 403", r.Code)
	}
	// B3: decoy Log Analytics workspace named wsDecoy must NOT match customerId check.
	logs := seal("sid-logs", "logs:read:rag-prod")
	if r := doReq(logs, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsDecoy+"/query", `{"query":"Heartbeat"}`, nil); r.Code != 403 {
		t.Fatalf("B3 decoy workspace name = %d, want 403", r.Code)
	}
	// P5: workspace on ARM page 2 via same-origin nextLink MUST succeed!
	if r := doReq(logs, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsPage2+"/query", `{"query":"Heartbeat"}`, nil); r.Code != 200 {
		t.Fatalf("P5 paginated workspace page 2 = %d: %s", r.Code, r.Body.String())
	}

	// B4: Storage cross-RG x-ms-copy-source denied; same-RG allowed & copy-source-authorization stripped.
	sto := seal("sid-sto", "storage:edit:rag-prod")
	if r := doReq(sto, "PUT", "ragstore.blob.core.windows.net", "/c/b", "", map[string]string{
		"X-Ms-Copy-Source": "https://prodacct.blob.core.windows.net/private/secret.txt",
	}); r.Code != 403 {
		t.Fatalf("B4 cross-RG copy-source = %d, want 403", r.Code)
	}
	if r := doReq(sto, "PUT", "ragstore.blob.core.windows.net", "/c/b", "", map[string]string{
		"X-Ms-Copy-Source":               "https://ragstore2.blob.core.windows.net/c/src",
		"X-Ms-Copy-Source-Authorization": "Bearer secret-source-tok",
	}); r.Code != 200 {
		t.Fatalf("B4 same-RG copy-source = %d: %s", r.Code, r.Body.String())
	}
	if copyAuthSeen.Load() {
		t.Fatal("B4 X-Ms-Copy-Source-Authorization leaked upstream!")
	}

	// B5: Log Analytics cross-workspace bypasses on RG-scoped logs:read:rag-prod.
	if r := doReq(logs, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsPage2+"/query?workspaces=other-ws", `{"query":"Heartbeat"}`, nil); r.Code != 403 {
		t.Fatalf("B5 ?workspaces= query param = %d, want 403", r.Code)
	}
	if r := doReq(logs, "GET", "api.loganalytics.io", `/v1/workspaces/`+wsPage2+`/query?query=workspace(%22other%22).Heartbeat`, "", nil); r.Code != 403 {
		t.Fatalf("B5 GET KQL workspace() = %d, want 403", r.Code)
	}
	if r := doReq(logs, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsPage2+"/query", `{"query":"Heartbeat","workspaces":["other-ws"]}`, nil); r.Code != 403 {
		t.Fatalf("B5 POST JSON workspaces = %d, want 403", r.Code)
	}
	if r := doReq(logs, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsPage2+"/query", `{"query":"workspace('other').Heartbeat"}`, nil); r.Code != 403 {
		t.Fatalf("B5 POST KQL workspace() = %d, want 403", r.Code)
	}
	if r := doReq(logs, "POST", "api.loganalytics.io", "/v1/workspaces/"+wsPage2+"/query", `{malformed`, nil); r.Code != 403 {
		t.Fatalf("B5 malformed JSON = %d, want 403", r.Code)
	}

	// B6: Quote-aware parseACRChallenge + service match.
	if _, _, sc, ok := parseACRChallenge(`Bearer realm="https://ragacr.azurecr.io/oauth2/token",service="ragacr.azurecr.io",scope="repository:app:pull,push"`, "ragacr.azurecr.io"); !ok || sc != "repository:app:pull,push" {
		t.Fatalf("B6 parseACRChallenge quoted comma: ok=%v scope=%q", ok, sc)
	}
	if _, _, _, ok := parseACRChallenge(`Bearer realm="https://ragacr.azurecr.io/oauth2/token",service="evil.azurecr.io",scope="repository:app:pull"`, "ragacr.azurecr.io"); ok {
		t.Fatal("B6 parseACRChallenge must reject mismatched service")
	}
	// B6: acr:read denies upstream challenge with quoted comma pull,push!
	acrRead := seal("sid-acr-r", "acr:read:rag-prod")
	if r := doReq(acrRead, "GET", "ragacr.azurecr.io", "/v2/app/manifests/latest", "", nil); r.Code != 403 {
		t.Fatalf("B6 acr:read quoted pull,push challenge = %d, want 403", r.Code)
	}
	// B6: GET /oauth2/token, multi-scope param attack, trailing slash, non-POST/GET rejection.
	if r := doReq(acrRead, "GET", "ragacr.azurecr.io", "/oauth2/token?service=ragacr.azurecr.io&scope=repository:app:pull", "", nil); r.Code != 200 {
		t.Fatalf("B6 GET /oauth2/token pull = %d: %s", r.Code, r.Body.String())
	}
	if r := doReq(acrRead, "GET", "ragacr.azurecr.io", "/oauth2/token?scope=repository:app:pull&scope=repository:app:push", "", nil); r.Code != 403 {
		t.Fatalf("B6 GET /oauth2/token multi-scope attack = %d, want 403", r.Code)
	}
	if r := doReq(acrRead, "POST", "ragacr.azurecr.io", "/oauth2/exchange/", "grant_type=access_token", nil); r.Code != 200 {
		t.Fatalf("B6 trailing-slash /oauth2/exchange/ = %d", r.Code)
	}
	if r := doReq(acrRead, "GET", "ragacr.azurecr.io", "/oauth2/token/?scope=repository:app:pull", "", nil); r.Code != 200 {
		t.Fatalf("B6 trailing-slash /oauth2/token/ = %d", r.Code)
	}
	acrEdit := seal("sid-acr-e", "acr:edit:rag-prod")
	if r := doReq(acrEdit, "DELETE", "ragacr.azurecr.io", "/oauth2/token", "", nil); r.Code != 403 {
		t.Fatalf("B6 DELETE /oauth2/token = %d, want 403", r.Code)
	}
	if r := doReq(acrEdit, "GET", "ragacr.azurecr.io", "/oauth2/other", "", nil); r.Code != 403 {
		t.Fatalf("B6 GET /oauth2/other = %d, want 403", r.Code)
	}
	if acrDirectOAuth.Load() {
		t.Fatal("B6 /oauth2/* fell through to upstream sendACR!")
	}
	// B6: Stale refresh token eviction & retry on Step 2 failure:
	// First call primes stale-refresh-1 via /v2/_catalog; second call asks for pull,push
	// which triggers 401 on stale-refresh-1 -> evicts -> re-exchanges fresh-refresh-2 -> 200!
	if r := doReq(acrEdit, "GET", "ragacr.azurecr.io", "/v2/_catalog", "", nil); r.Code != 200 {
		t.Fatalf("B6 prime catalog = %d: %s", r.Code, r.Body.String())
	}
	if r := doReq(acrEdit, "PUT", "ragacr.azurecr.io", "/v2/app/manifests/latest", `{"schemaVersion":2}`, nil); r.Code != 200 {
		t.Fatalf("B6 stale refresh retry on pull,push = %d: %s", r.Code, r.Body.String())
	}
	if acrExchangeCnt.Load() != 2 {
		t.Fatalf("B6 expected 2 ACR refresh exchanges (1 stale + 1 fresh retry), got %d", acrExchangeCnt.Load())
	}
}
