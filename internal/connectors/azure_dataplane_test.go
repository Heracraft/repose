package connectors

import (
	"reflect"
	"testing"
)

func TestParseAzureHost(t *testing.T) {
	valid := []struct {
		host    string
		isARM   bool
		product string
		audKey  string
		label   string
	}{
		{"management.azure.com", true, "", "", ""},
		{"MANAGEMENT.AZURE.COM.", true, "", "", ""},
		{"api.loganalytics.io", false, "logs", "logs", ""},
		{"ragstore.blob.core.windows.net", false, "storage", "storage", "ragstore"},
		{"ragstore.queue.core.windows.net", false, "storage", "storage", "ragstore"},
		{"ragstore.table.core.windows.net", false, "storage", "storage", "ragstore"},
		{"myreg123.azurecr.io", false, "acr", "acr", "myreg123"},
		{"my-openai.openai.azure.com", false, "openai", "openai", "my-openai"},
		{"my-cog.cognitiveservices.azure.com", false, "openai", "openai", "my-cog"},
		{"prod-kv-01.vault.azure.net", false, "keyvault", "keyvault", "prod-kv-01"},
	}
	for _, tc := range valid {
		got, ok := ParseAzureHost(tc.host)
		if !ok {
			t.Errorf("ParseAzureHost(%q) = false, want true", tc.host)
			continue
		}
		if got.IsARM != tc.isARM || got.Product != tc.product || got.AudienceKey != tc.audKey || got.ResourceLabel != tc.label {
			t.Errorf("ParseAzureHost(%q) = %+v, want arm=%v prod=%q aud=%q label=%q", tc.host, got, tc.isARM, tc.product, tc.audKey, tc.label)
		}
		if !ValidAzureProxyHost(tc.host) {
			t.Errorf("ValidAzureProxyHost(%q) = false, want true", tc.host)
		}
	}

	invalid := []string{
		"",
		"127.0.0.1",
		"169.254.169.254",
		"management.azure.com:443",
		"ragstore.blob.core.windows.net:443",
		"sub.ragstore.blob.core.windows.net",
		".blob.core.windows.net",
		"blob.core.windows.net",
		"-bad.vault.azure.net",
		"bad-.vault.azure.net",
		"bad_name.vault.azure.net",
		"evil.api.loganalytics.io",
		"graph.microsoft.com",
		"login.microsoftonline.com",
		"evil.com",
		"ragstore.dfs.core.windows.net",
		"ragstore.file.core.windows.net",
		"ragstore.blob.core.windows.net/path",
	}
	for _, h := range invalid {
		if _, ok := ParseAzureHost(h); ok {
			t.Errorf("ParseAzureHost(%q) = true, want false", h)
		}
	}
}

func TestAzureDataPlaneAudiencesForScope(t *testing.T) {
	keys := func(scope string) []string {
		var out []string
		for _, a := range AzureDataPlaneAudiencesForScope(scope) {
			out = append(out, a.Key)
		}
		return out
	}
	all5 := []string{"acr", "keyvault", "logs", "openai", "storage"}
	if got := keys(""); !reflect.DeepEqual(got, all5) {
		t.Fatalf("empty scope audiences = %v, want %v", got, all5)
	}
	if got := keys("viewer"); !reflect.DeepEqual(got, all5) {
		t.Fatalf("viewer audiences = %v, want %v", got, all5)
	}
	if got := keys("editor"); !reflect.DeepEqual(got, all5) {
		t.Fatalf("editor audiences = %v, want %v", got, all5)
	}
	if got := keys("compute:read:rg1,cost:read"); len(got) != 0 {
		t.Fatalf("ARM-only narrow scope audiences = %v, want empty", got)
	}
	if got := keys("storage:edit:rag-prod,openai:edit:rag-prod"); !reflect.DeepEqual(got, []string{"openai", "storage"}) {
		t.Fatalf("storage+openai audiences = %v, want [openai storage]", got)
	}
}

func TestCheckAzureDataPlaneRequest(t *testing.T) {
	tests := []struct {
		name     string
		scope    string
		host     string
		method   string
		path     string
		rawQuery string
		wantOK   bool
		wantRGs  []string
		wantRO   bool
	}{
		// Storage
		{"storage read list containers", "storage:read:rag-prod", "ragstore.blob.core.windows.net", "GET", "/", "comp=list", true, []string{"rag-prod"}, true},
		{"storage read get blob", "storage:read:rag-prod", "ragstore.blob.core.windows.net", "GET", "/docs/a.txt", "", true, []string{"rag-prod"}, true},
		{"storage read denies PUT", "storage:read:rag-prod", "ragstore.blob.core.windows.net", "PUT", "/docs/a.txt", "", false, nil, false},
		{"storage edit allows PUT", "storage:edit:rag-prod", "ragstore.blob.core.windows.net", "PUT", "/docs/a.txt", "", true, []string{"rag-prod"}, false},
		{"storage unscoped needs no RG", "storage:edit", "ragstore.blob.core.windows.net", "PUT", "/docs/a.txt", "", true, nil, false},
		{"wrong product denies storage", "compute:edit:rag-prod", "ragstore.blob.core.windows.net", "GET", "/docs/a.txt", "", false, nil, false},

		// Key Vault strict least privilege
		{"kv read list secrets", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/secrets", "api-version=7.4", true, []string{"rag-prod"}, true},
		{"kv read list keys", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/keys", "api-version=7.4", true, []string{"rag-prod"}, true},
		{"kv read list certs", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/certificates", "api-version=7.4", true, []string{"rag-prod"}, true},
		{"kv read secret versions", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/secrets/db-pass/versions", "api-version=7.4", true, []string{"rag-prod"}, true},
		{"kv read DENIES secret value", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/secrets/db-pass", "api-version=7.4", false, nil, false},
		{"kv read DENIES secret version value", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/secrets/db-pass/abc123", "api-version=7.4", false, nil, false},
		{"kv read DENIES backup", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "POST", "/secrets/db-pass/backup", "", false, nil, false},
		{"kv read DENIES decrypt", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "POST", "/keys/k1/decrypt", "", false, nil, false},
		{"kv edit allows secret value", "keyvault:edit:rag-prod", "ragkv.vault.azure.net", "GET", "/secrets/db-pass", "api-version=7.4", true, []string{"rag-prod"}, false},
		{"kv edit allows set secret", "keyvault:edit:rag-prod", "ragkv.vault.azure.net", "PUT", "/secrets/db-pass", "api-version=7.4", true, []string{"rag-prod"}, false},
		{"kv edit allows soft delete", "keyvault:edit:rag-prod", "ragkv.vault.azure.net", "DELETE", "/secrets/db-pass", "api-version=7.4", true, []string{"rag-prod"}, false},
		{"kv edit DENIES purge secret", "keyvault:edit:rag-prod", "ragkv.vault.azure.net", "DELETE", "/deletedsecrets/db-pass", "api-version=7.4", false, nil, false},
		{"kv edit DENIES purge key", "keyvault:edit:rag-prod", "ragkv.vault.azure.net", "DELETE", "/deletedkeys/k1", "api-version=7.4", false, nil, false},
		{"kv edit DENIES purge cert", "keyvault:edit:rag-prod", "ragkv.vault.azure.net", "DELETE", "/deletedcertificates/c1", "api-version=7.4", false, nil, false},

		// OpenAI / Cognitive Services
		{"openai read GET models", "openai:read:rag-prod", "myaoai.openai.azure.com", "GET", "/openai/models", "api-version=2024-06-01", true, []string{"rag-prod"}, true},
		{"openai read DENIES chat completions", "openai:read:rag-prod", "myaoai.openai.azure.com", "POST", "/openai/deployments/gpt4/chat/completions", "", false, nil, false},
		{"openai edit allows chat completions", "openai:edit:rag-prod", "myaoai.openai.azure.com", "POST", "/openai/deployments/gpt4/chat/completions", "", true, []string{"rag-prod"}, false},
		{"cognitiveservices edit allows embeddings", "openai:edit:rag-prod", "mycog.cognitiveservices.azure.com", "POST", "/openai/deployments/embed/embeddings", "", true, []string{"rag-prod"}, false},

		// ACR
		{"acr read catalog", "acr:read:rag-prod", "myreg.azurecr.io", "GET", "/acr/v1/_catalog", "", true, []string{"rag-prod"}, true},
		{"acr read oauth2 exchange", "acr:read:rag-prod", "myreg.azurecr.io", "POST", "/oauth2/exchange", "", true, []string{"rag-prod"}, true},
		{"acr read oauth2 token", "acr:read:rag-prod", "myreg.azurecr.io", "POST", "/oauth2/token", "", true, []string{"rag-prod"}, true},
		{"acr read DENIES push manifest", "acr:read:rag-prod", "myreg.azurecr.io", "PUT", "/v2/app/manifests/latest", "", false, nil, false},
		{"acr edit allows push manifest", "acr:edit:rag-prod", "myreg.azurecr.io", "PUT", "/v2/app/manifests/latest", "", true, []string{"rag-prod"}, false},

		// Log Analytics
		{"logs read query", "logs:read:rag-prod", "api.loganalytics.io", "POST", "/v1/workspaces/11111111-1111-1111-1111-111111111111/query", "", true, []string{"rag-prod"}, true},
		{"logs read metadata", "logs:read:rag-prod", "api.loganalytics.io", "GET", "/v1/workspaces/11111111-1111-1111-1111-111111111111/metadata", "", true, []string{"rag-prod"}, true},
		{"logs read DENIES batch query", "logs:read:rag-prod", "api.loganalytics.io", "POST", "/v1/query", "", false, nil, false},
		{"logs read DENIES PUT", "logs:read:rag-prod", "api.loganalytics.io", "PUT", "/v1/workspaces/11111111-1111-1111-1111-111111111111/savedSearches/s1", "", false, nil, false},

		// Path smuggling
		{"smuggling encoded slash", "storage:edit:rag-prod", "ragstore.blob.core.windows.net", "GET", "/docs/%2f/a.txt", "", false, nil, false},
		{"smuggling dot-dot", "keyvault:read:rag-prod", "ragkv.vault.azure.net", "GET", "/secrets/../secrets/db-pass", "", false, nil, false},
		{"smuggling double slash", "storage:read:rag-prod", "ragstore.blob.core.windows.net", "GET", "//docs/a.txt", "", false, nil, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dec := CheckAzureDataPlaneRequest(tc.scope, tc.host, tc.method, tc.path, tc.path, tc.rawQuery)
			if dec.Allowed != tc.wantOK {
				t.Fatalf("Allowed=%v (reason=%q), want %v", dec.Allowed, dec.Reason, tc.wantOK)
			}
			if tc.wantOK {
				if !reflect.DeepEqual(dec.RequiredRGs, tc.wantRGs) {
					t.Errorf("RequiredRGs=%v, want %v", dec.RequiredRGs, tc.wantRGs)
				}
				if dec.ReadOnly != tc.wantRO {
					t.Errorf("ReadOnly=%v, want %v", dec.ReadOnly, tc.wantRO)
				}
			}
		})
	}
}
