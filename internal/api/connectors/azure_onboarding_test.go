package connectors_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/fakes/entra"
)

func TestAzureOnboardingWithoutTenantIDAndCallback(t *testing.T) {
	e := newDEnv(t)
	e.svc.APIBase = "https://api.example.test"
	e.svc.EntraRetryDelays = []time.Duration{}

	// Decision 1: tenant_id is optional at connect time, matching AWS.
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "azure"})
	if err != nil {
		t.Fatalf("connect azure with empty inputs: %v", err)
	}
	if v.Status != cn.StatusBroken || v.StatusReason != connectors.ReasonSetup {
		t.Fatalf("expected setup state, got %+v", v)
	}
	for _, sc := range v.Scopes {
		if sc.Ready {
			t.Fatalf("scope %s should not be ready before tenant/client IDs exist", sc.Name)
		}
	}

	st, err := e.svc.SetupFor(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatalf("SetupFor: %v", err)
	}
	if st.DeployURL == "" || st.DeployRGURL == "" || st.Template == "" || st.TemplateRG == "" ||
		st.CloudShellURL != cn.AzureCloudShellURL || st.CloudShellScript == "" ||
		st.CallbackURL == "" || st.CLICommand != "repose connectors setup azure" {
		t.Fatalf("missing Azure onboarding fields: %+v", st)
	}
	if !strings.HasPrefix(st.CallbackURL, "https://api.example.test/v1/public/azure-setup/") {
		t.Fatalf("unexpected callback URL: %s", st.CallbackURL)
	}
	if !strings.Contains(st.CloudShellScript, st.CallbackURL) {
		t.Fatalf("CloudShellScript does not embed callback URL")
	}

	// Extract the public template token from DeployURL and verify both subscription & RG JSON + UI.
	const marker = "https%3A%2F%2Fapi.example.test%2Fv1%2Fpublic%2Fazure-template%2F"
	idx := strings.Index(st.DeployURL, marker)
	if idx < 0 {
		t.Fatalf("DeployURL missing encoded template URL: %s", st.DeployURL)
	}
	rest := st.DeployURL[idx+len(marker):]
	tmplTok, _, _ := strings.Cut(rest, "/")
	tmplTok, _ = url.PathUnescape(tmplTok)

	for _, scope := range []string{"subscription", "rg"} {
		for _, ui := range []bool{false, true} {
			raw, err := e.svc.AzureTemplateByToken(e.ctx, tmplTok, scope, ui)
			if err != nil {
				t.Fatalf("AzureTemplateByToken(%s, ui=%v): %v", scope, ui, err)
			}
			var parsed map[string]any
			if err := json.Unmarshal(raw, &parsed); err != nil {
				t.Fatalf("invalid JSON (%s, ui=%v): %v", scope, ui, err)
			}
		}
	}
	if _, err := e.svc.AzureTemplateByToken(e.ctx, "unknown-token", "subscription", false); err == nil {
		t.Fatal("expected error for unknown template token")
	}

	// Register federated credentials on fake Entra before invoking callback.
	viewerID := "11111111-1111-1111-1111-111111111111"
	editorID := "22222222-2222-2222-2222-222222222222"
	tenantID := "AAAAAAAA-0000-0000-0000-000000000000"
	for _, sc := range st.Scopes {
		var cred entra.Credential
		if err := json.Unmarshal([]byte(sc.Credential), &cred); err != nil {
			t.Fatal(err)
		}
		cid := viewerID
		if sc.Name == "editor" {
			cid = editorID
		}
		if err := e.entra.AddCredential(cid, cred); err != nil {
			t.Fatal(err)
		}
	}

	cbTok := strings.TrimPrefix(st.CallbackURL, "https://api.example.test/v1/public/azure-setup/")
	res, err := e.svc.CompleteAzureSetupCallback(e.ctx, cbTok, connectors.AzureCallbackInput{
		TenantID:       tenantID,
		ViewerClientID: viewerID,
		EditorClientID: editorID,
	})
	if err != nil {
		t.Fatalf("CompleteAzureSetupCallback: %v", err)
	}
	if res.Status != "ok" || res.Name != "azure" {
		t.Fatalf("unexpected callback result: %+v", res)
	}

	// Single-use invariant: replaying the callback token must be rejected.
	if _, err := e.svc.CompleteAzureSetupCallback(e.ctx, cbTok, connectors.AzureCallbackInput{
		TenantID:       tenantID,
		ViewerClientID: viewerID,
	}); err == nil {
		t.Fatal("replayed callback token must be rejected")
	}

	// Once configured, connector is ok and SetupFor no longer mints a callback URL.
	got, err := e.svc.Get(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != cn.StatusOK || got.Inputs["tenant_id"] != strings.ToLower(tenantID) ||
		got.Inputs["viewer_client_id"] != viewerID || got.Inputs["editor_client_id"] != editorID {
		t.Fatalf("configured connector state: %+v", got)
	}
	after, err := e.svc.SetupFor(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatal(err)
	}
	if after.CallbackURL != "" {
		t.Fatalf("configured connector must not mint a callback URL: %s", after.CallbackURL)
	}
}

func TestAzureCallbackSavesIDsDuringPropagationAndCapsTokens(t *testing.T) {
	e := newDEnv(t)
	e.svc.APIBase = "https://api.example.test"
	e.svc.EntraRetryDelays = []time.Duration{}

	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "azure"}); err != nil {
		t.Fatal(err)
	}

	// Repeated SetupFor calls must cap active rows per (connector_id, purpose) to <= 3.
	var lastSetup *connectors.Setup
	for i := 0; i < 8; i++ {
		st, err := e.svc.SetupFor(e.ctx, e.user, "azure")
		if err != nil {
			t.Fatal(err)
		}
		lastSetup = st
	}
	var count int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from connector_setup_tokens").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 6 {
		t.Fatalf("expected <= 6 capped setup tokens (3 template + 3 callback), got %d", count)
	}

	// Invoke callback BEFORE Entra has propagated the credentials -> returns propagating,
	// persists IDs, and consumes token so subsequent Check succeeds once Entra propagates.
	viewerID := "33333333-3333-3333-3333-333333333333"
	editorID := "44444444-4444-4444-4444-444444444444"
	tenantID := "bbbbbbbb-0000-0000-0000-000000000000"
	cbTok := strings.TrimPrefix(lastSetup.CallbackURL, "https://api.example.test/v1/public/azure-setup/")
	res, err := e.svc.CompleteAzureSetupCallback(e.ctx, cbTok, connectors.AzureCallbackInput{
		TenantID:       tenantID,
		ViewerClientID: viewerID,
		EditorClientID: editorID,
	})
	if err != nil {
		t.Fatalf("callback during propagation should return propagating, got err: %v", err)
	}
	if res.Status != "propagating" {
		t.Fatalf("expected propagating status, got %+v", res)
	}
	got, err := e.svc.Get(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatal(err)
	}
	if got.Inputs["tenant_id"] != tenantID || got.Inputs["viewer_client_id"] != viewerID || got.StatusReason != connectors.ReasonSetup {
		t.Fatalf("IDs should be saved while still in setup: %+v", got)
	}

	// Now add credentials to fake Entra and run Check -> flips ok.
	for _, sc := range lastSetup.Scopes {
		var cred entra.Credential
		if err := json.Unmarshal([]byte(sc.Credential), &cred); err != nil {
			t.Fatal(err)
		}
		cid := viewerID
		if sc.Name == "editor" {
			cid = editorID
		}
		if err := e.entra.AddCredential(cid, cred); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := e.svc.Check(e.ctx, e.user, "azure"); err != nil || v.Status != cn.StatusOK {
		t.Fatalf("Check after propagation: %+v %v", v, err)
	}

	// Sweep drops used/expired setup tokens.
	if err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	var usedRemaining int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from connector_setup_tokens where used_at is not null").Scan(&usedRemaining); err != nil {
		t.Fatal(err)
	}
	if usedRemaining != 0 {
		t.Fatalf("Sweep left %d used setup tokens", usedRemaining)
	}
}

func TestAzureCallbackRejectsBadPayload(t *testing.T) {
	e := newDEnv(t)
	e.svc.APIBase = "https://api.example.test"
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "azure"}); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.SetupFor(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatal(err)
	}
	cbTok := strings.TrimPrefix(st.CallbackURL, "https://api.example.test/v1/public/azure-setup/")
	_, err = e.svc.CompleteAzureSetupCallback(e.ctx, cbTok, connectors.AzureCallbackInput{
		TenantID:       "not-a-guid",
		ViewerClientID: "11111111-1111-1111-1111-111111111111",
	})
	var ce *connectors.Error
	if !errors.As(err, &ce) || ce.Status != 400 {
		t.Fatalf("expected 400 on bad tenant_id, got %v", err)
	}
}
