package connectors_test

import (
	"testing"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
)

// TestAzureMultiAudienceExchange verifies that makeAzureCredential exchanges
// only the Entra data-plane audiences needed by the grant's scope (zero extra
// calls for ARM-only narrow grants, exact subset for data-plane narrow grants,
// all 5 for presets) and omits an audience gracefully if Entra refuses it
// without failing the ARM grant (DECISIONS I-2344).
func TestAzureMultiAudienceExchange(t *testing.T) {
	e := newAzureExtendEnv(t)
	e.connectAzure(t, true)

	// 1. ARM-only narrow grant (compute:read:rag-prod): exchanges ARM only (no data-plane tokens).
	e.grant(t, "azure", "compute:read:rag-prod", time.Hour)
	ch := e.sealedChild(t)
	if len(ch.Azure.Tokens) != 0 {
		t.Fatalf("ARM-only grant should have 0 data-plane tokens, got %+v", ch.Azure.Tokens)
	}
	if ch.Azure.TenantID != e.tenant {
		t.Fatalf("TenantID = %q, want %q", ch.Azure.TenantID, e.tenant)
	}

	// 2. Narrow grant with storage + openai: seals ONLY storage and openai data-plane tokens.
	e.grant(t, "azure", "storage:edit:rag-prod,openai:edit:rag-prod", time.Hour)
	ch = e.sealedChild(t)
	if len(ch.Azure.Tokens) != 2 || ch.Azure.Tokens["storage"] == "" || ch.Azure.Tokens["openai"] == "" {
		t.Fatalf("storage+openai grant tokens = %+v, want only storage & openai", ch.Azure.Tokens)
	}

	// 3. Preset grant (viewer): seals all 5 data-plane audiences.
	e.grant(t, "azure", "viewer", time.Hour)
	ch = e.sealedChild(t)
	if len(ch.Azure.Tokens) != 5 {
		t.Fatalf("viewer preset should seal all 5 data-plane tokens, got %d (%+v)", len(ch.Azure.Tokens), ch.Azure.Tokens)
	}

	// 4. Graceful omission: Entra refuses vault.azure.net -> ARM grant STILL succeeds with remaining 4 audiences.
	e.entra.RefuseScope("https://vault.azure.net/.default", "AADSTS500011")
	defer e.entra.RefuseScope("https://vault.azure.net/.default", "")
	e.grant(t, "azure", "viewer", time.Hour)
	ch = e.sealedChild(t)
	if ch.Azure.Token == "" || len(ch.Azure.Tokens) != 4 || ch.Azure.Tokens["keyvault"] != "" {
		t.Fatalf("refused keyvault audience must be omitted gracefully: tokens=%+v", ch.Azure.Tokens)
	}
	for _, k := range []string{"storage", "acr", "openai", "logs"} {
		if ch.Azure.Tokens[k] == "" {
			t.Errorf("expected data-plane token for %q", k)
		}
	}
	// Verify the newest grant itself is live (not pending/broken).
	gs, err := e.svc.Grants(e.ctx, e.user, "azure")
	if err != nil || len(gs) == 0 || gs[0].State != cn.GrantLive {
		t.Fatalf("grant should remain live after single data-plane audience refusal: %+v (%v)", gs, err)
	}
}
