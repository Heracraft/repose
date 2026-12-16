package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/fakes/entra"
)

func TestAzurePublicTemplateAndCallbackHTTP(t *testing.T) {
	fakeEntra := entra.New(nil)
	t.Cleanup(fakeEntra.Close)

	signer, err := oidc.NewLocalSigner("test-azure")
	if err != nil {
		t.Fatal(err)
	}
	var iss *oidc.Issuer
	var baseURL string
	a := newAskEnvOpts(t, "azhttp", apitest.Options{Connectors: func(s *connectors.Service) {
		s.Entra = &connectors.HTTPEntra{Authority: fakeEntra.URL()}
		s.EntraRetryDelays = []time.Duration{}
		s.Gate.Store(false)
	}})
	baseURL = a.api.URL
	iss = oidc.New(baseURL, signer)
	a.h.Connectors.Issuer = iss
	a.h.Connectors.APIBase = baseURL

	// Connect Azure without tenant_id.
	r := a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "azure"})
	if r.status != http.StatusCreated {
		t.Fatalf("POST /me/connectors: %d %s", r.status, r.raw)
	}

	// Fetch setup payload.
	sr := a.do(t, a.tok, "GET", "/me/connectors/azure/setup", nil)
	if sr.status != http.StatusOK {
		t.Fatalf("GET /setup: %d %s", sr.status, sr.raw)
	}
	var st connectors.Setup
	if err := json.Unmarshal(sr.raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.DeployURL == "" || st.CallbackURL == "" {
		t.Fatalf("missing deploy_url or callback_url: %+v", st)
	}

	// Fetch public ARM template + UI definition with portal.azure.com Origin (CORS).
	cbPrefix := baseURL + "/v1/public/azure-setup/"
	if !strings.HasPrefix(st.CallbackURL, cbPrefix) {
		t.Fatalf("unexpected callback URL: %s", st.CallbackURL)
	}
	// Extract template token from DeployURL.
	const uriTag = "/uri/"
	uStart := strings.Index(st.DeployURL, uriTag)
	uiTag := strings.Index(st.DeployURL, "/createUIDefinitionUri/")
	if uStart < 0 || uiTag < 0 {
		t.Fatalf("unexpected deploy_url: %s", st.DeployURL)
	}
	tmplPath := strings.TrimPrefix(st.DeployURL[uStart+len(uriTag):uiTag], "http%3A%2F%2F")
	idx := strings.Index(tmplPath, "%2Fv1%2Fpublic%2Fazure-template%2F")
	if idx < 0 {
		t.Fatalf("deploy_url missing template path: %s", st.DeployURL)
	}
	tmplTok := tmplPath[idx+len("%2Fv1%2Fpublic%2Fazure-template%2F"):]

	for _, path := range []string{
		"/v1/public/azure-template/" + tmplTok,
		"/v1/public/azure-template/" + tmplTok + "?scope=rg",
		"/v1/public/azure-template/" + tmplTok + "/ui",
		"/v1/public/azure-template/" + tmplTok + "/ui?scope=rg",
	} {
		req, _ := http.NewRequest("GET", baseURL+path, nil)
		req.Header.Set("Origin", "https://portal.azure.com")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		var doc map[string]any
		decErr := json.NewDecoder(resp.Body).Decode(&doc)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decErr != nil {
			t.Fatalf("GET %s: status=%d err=%v", path, resp.StatusCode, decErr)
		}
		if acao := resp.Header.Get("Access-Control-Allow-Origin"); acao != "*" && acao != "https://portal.azure.com" {
			t.Fatalf("GET %s missing portal CORS header, got %q", path, acao)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control=%q, want no-store", path, cc)
		}
	}

	// Register federated credentials in fake Entra, then POST callback without any auth header.
	viewerID := "11111111-1111-1111-1111-111111111111"
	editorID := "22222222-2222-2222-2222-222222222222"
	tenantID := "aaaaaaaa-0000-0000-0000-000000000000"
	for _, sc := range st.Scopes {
		var cred entra.Credential
		if err := json.Unmarshal([]byte(sc.Credential), &cred); err != nil {
			t.Fatal(err)
		}
		cid := viewerID
		if sc.Name == "editor" {
			cid = editorID
		}
		if err := fakeEntra.AddCredential(cid, cred); err != nil {
			t.Fatal(err)
		}
	}

	// Reject unknown fields on callback.
	badBody := []byte(`{"tenant_id":"` + tenantID + `","viewer_client_id":"` + viewerID + `","extra":"nope"}`)
	badResp, err := http.Post(st.CallbackURL, "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field callback status=%d, want 400", badResp.StatusCode)
	}

	// Valid callback completes setup and returns 200.
	okBody, _ := json.Marshal(connectors.AzureCallbackInput{
		TenantID:       tenantID,
		ViewerClientID: viewerID,
		EditorClientID: editorID,
	})
	okResp, err := http.Post(st.CallbackURL, "application/json", bytes.NewReader(okBody))
	if err != nil {
		t.Fatal(err)
	}
	var cbRes connectors.AzureCallbackResult
	_ = json.NewDecoder(okResp.Body).Decode(&cbRes)
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || cbRes.Status != "ok" {
		t.Fatalf("callback status=%d res=%+v", okResp.StatusCode, cbRes)
	}

	// Replay is rejected with 404.
	repResp, err := http.Post(st.CallbackURL, "application/json", bytes.NewReader(okBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = repResp.Body.Close()
	if repResp.StatusCode != http.StatusNotFound {
		t.Fatalf("replayed callback status=%d, want 404", repResp.StatusCode)
	}
}
