package connectors

import (
	"net/http"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestAzureCatalogIntegrity(t *testing.T) {
	def := Lookup(KindAzure)
	if def == nil {
		t.Fatal("KindAzure not registered")
	}
	if !def.Relayed || def.Method != MethodFederate || def.Transport != TransportLocal {
		t.Fatalf("unexpected azure definition flags: relayed=%v method=%s transport=%s", def.Relayed, def.Method, def.Transport)
	}
	if got := len(def.Products); got != 42 {
		t.Fatalf("azure product count = %d, want 42", got)
	}
	for name, p := range azureProducts {
		if len(p.rules) == 0 {
			t.Errorf("product %s has no ARM RP rules", name)
		}
		if p.ResourceRe != nil {
			if _, err := SafeCompilePattern(p.ResourceRe.String()); err != nil {
				t.Errorf("product %s pattern fails SafeCompilePattern: %v", name, err)
			}
		}
		// Every read-only product must refuse edit.
		if len(p.Access) == 1 && p.Access[0] == "read" {
			if def.IsNarrow(name + ":edit") {
				t.Errorf("read-only product %s accepted :edit", name)
			}
		}
	}
	// Legacy 32-product priority list must have 32 distinct valid Azure products.
	if len(azureLegacyPriority) != LegacyMaxProducts {
		t.Fatalf("azureLegacyPriority len = %d, want %d", len(azureLegacyPriority), LegacyMaxProducts)
	}
	seen := map[string]bool{}
	for _, name := range azureLegacyPriority {
		if _, ok := azureProducts[name]; !ok {
			t.Errorf("azureLegacyPriority names unknown product %q", name)
		}
		if seen[name] {
			t.Errorf("azureLegacyPriority duplicates %q", name)
		}
		seen[name] = true
	}

	// Verify FillDeliveryMetadata + TrimDeliveryProducts.
	d := &hostdv1.ConnectorDelivery{Name: "azure", ConnectorId: "c1", Kind: string(KindAzure), Transport: string(TransportLocal), Grant: GrantNone, State: StateOK}
	FillDeliveryMetadata(d, def)
	if err := CheckDelivery(d); err != nil {
		t.Fatalf("full azure delivery refused: %v", err)
	}
	fullBytes := proto.Size(d)
	if fullBytes > 8192 {
		t.Fatalf("full azure delivery unexpectedly large: %d bytes", fullBytes)
	}
	TrimDeliveryProducts(d, LegacyMaxProducts)
	if len(d.Products) != LegacyMaxProducts {
		t.Fatalf("trimmed azure products = %d, want %d", len(d.Products), LegacyMaxProducts)
	}
	if err := CheckDelivery(d); err != nil {
		t.Fatalf("trimmed azure delivery refused: %v", err)
	}
	t.Logf("azure catalog=%d products, full delivery=%d bytes, ScopeHelp=%d chars", len(def.Products), fullBytes, len(def.ScopeHelp()))
}

func TestAzureScopeHelpAndHints(t *testing.T) {
	def := Lookup(KindAzure)
	help := def.ScopeHelp()
	if len(help) > 700 {
		t.Fatalf("azure ScopeHelp too long (%d chars): %s", len(help), help)
	}
	if !strings.Contains(help, "cost:read") || !strings.Contains(help, "rbac:read") || !strings.Contains(help, "repose-mcp status --json") {
		t.Fatalf("unexpected ScopeHelp: %s", help)
	}
	if got := def.ScopeHintFor("cost:edit"); !strings.Contains(got, "cost:read") || len(got) > 200 {
		t.Fatalf("ScopeHintFor(cost:edit) = %q", got)
	}
	if got := def.ScopeHintFor("compute:write:my-rg"); !strings.Contains(got, "compute:<read|edit>[:<resource-group>]") {
		t.Fatalf("ScopeHintFor(compute:write:my-rg) = %q", got)
	}
}

func TestAzureNarrowParsingCoveringAndBase(t *testing.T) {
	def := Lookup(KindAzure)

	// Case folding on resource-group names.
	needs, canon, ok := def.Narrow("Compute:Read:My-Prod-RG, cost:read")
	if !ok || canon != "compute:read:my-prod-rg,cost:read" || len(needs) != 2 {
		t.Fatalf("Narrow fold: needs=%+v canon=%q ok=%v", needs, canon, ok)
	}
	if base := def.NarrowBaseOf(canon); base != "viewer" {
		t.Fatalf("read-only base = %q, want viewer", base)
	}
	if base := def.NarrowBaseOf("compute:edit:my-rg,cost:read"); base != "editor" {
		t.Fatalf("mixed edit base = %q, want editor", base)
	}

	// Reject invalid RG names (trailing dot, slash, parens, too long) and RG on subscription-only products.
	for _, bad := range []string{
		"compute:read:my-rg.",
		"compute:read:rg/sub",
		"compute:read:rg(1)",
		"compute:read:" + strings.Repeat("a", 91),
		"cost:read:my-rg",
		"cost:edit",
		"billing:edit",
		"rbac:edit",
		"policy:edit",
		"security:edit",
		"advisor:edit",
		"resourcegraph:edit",
		"pricing:edit",
		"managedidentity:edit",
		"managedidentity:edit:my-rg",
	} {
		if def.IsNarrow(bad) {
			t.Errorf("expected %q to be refused", bad)
		}
	}

	// PresetCovers & ScopeCovers.
	if !def.ScopeCovers("viewer", "compute:read:my-rg,cost:read,rbac:read") {
		t.Fatal("viewer must cover read-only narrow scopes")
	}
	if def.ScopeCovers("viewer", "compute:edit:my-rg") {
		t.Fatal("viewer must not cover edit narrow scope")
	}
	if !def.ScopeCovers("editor", "compute:edit:my-rg,rbac:read,policy:read,cost:read") {
		t.Fatal("editor (Contributor) must cover all narrow scopes including rbac:read")
	}
	if !def.ScopeCovers("compute:read", "compute:read:my-rg") {
		t.Fatal("unscoped compute:read must cover RG-scoped compute:read:my-rg")
	}
	if def.ScopeCovers("compute:read:rg-a", "compute:read:rg-b") {
		t.Fatal("rg-a must not cover rg-b")
	}
	if !def.ScopeCovers("compute:edit:my-rg", "compute:read:MY-RG") {
		t.Fatal("compute:edit:my-rg must cover compute:read:MY-RG")
	}
	// Canonical union collapses redundant RG need when unscoped is added.
	u, ok := def.NarrowUnion("compute:read:rg-a,compute:read:rg-b", "compute:read")
	if !ok || u != "compute:read" {
		t.Fatalf("NarrowUnion collapse = %q (%v), want compute:read", u, ok)
	}
}

func TestCheckAzureRequestPolicyMatrix(t *testing.T) {
	sub := "00000000-0000-0000-0000-000000000001"
	cases := []struct {
		name   string
		scope  string
		method string
		path   string
		allow  bool
	}{
		// --- Discovery ---
		{"discovery subscriptions", "compute:read:my-rg", "GET", "/subscriptions", true},
		{"discovery subscription by id", "compute:read:my-rg", "GET", "/subscriptions/" + sub, true},
		{"discovery locations", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/locations", true},
		{"discovery tenants", "compute:read:my-rg", "GET", "/tenants", true},
		{"discovery metadata", "compute:read:my-rg", "GET", "/metadata/endpoints", true},
		{"deny delete subscription", "resources:edit", "DELETE", "/subscriptions/" + sub, false},
		{"deny put subscription", "resources:edit", "PUT", "/subscriptions/" + sub, false},
		{"deny microsoft.subscription write", "resources:edit", "POST", "/subscriptions/" + sub + "/providers/Microsoft.Subscription/cancel", false},

		// --- Resource group isolation ---
		{"rg metadata on granted rg", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/MY-RG", true},
		{"rg metadata denied on other rg", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/other-rg", false},
		{"list all rgs denied on rg-scoped compute", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups", false},
		{"list all rgs allowed on unscoped resources", "resources:read", "GET", "/subscriptions/" + sub + "/resourceGroups", true},
		{"list rg resources denied on compute:read:my-rg", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/resources", false},
		{"list rg resources allowed on resources:read:my-rg", "resources:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/resources", true},
		{"put rg allowed on resources:edit:my-rg", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg", true},
		{"put rg denied on other rg", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/other-rg", false},
		{"put rg denied on compute:edit:my-rg", "compute:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg", false},

		// --- Compute RG & method enforcement ---
		{"compute vm get in granted rg", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1", true},
		{"compute vm get case-insensitive", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourcegroups/MY-RG/providers/microsoft.compute/virtualmachines/vm1", true},
		{"compute vm denied in other rg", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/other-rg/providers/Microsoft.Compute/virtualMachines/vm1", false},
		{"compute sub-wide list denied when rg-scoped", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/virtualMachines", false},
		{"compute sub-wide list allowed when unscoped", "compute:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/virtualMachines", true},
		{"compute provider metadata allowed when rg-scoped", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute", true},
		{"compute operations metadata allowed", "compute:read:my-rg", "GET", "/providers/Microsoft.Compute/operations", true},
		{"compute runCommand blocked on read", "compute:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/runCommand", false},
		{"compute start allowed on edit", "compute:edit:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/start", true},
		{"compute LRO polling allowed on rg-scoped edit", "compute:edit:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/operations/op-1234", true},
		{"compute LRO asyncOperations allowed on rg-scoped edit", "compute:edit:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/asyncOperations/op-1234", true},
		{"compute LRO azureAsyncOperations allowed on rg-scoped edit", "compute:edit:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/azureAsyncOperations/op-1234", true},
		{"compute LRO polling denied on read", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/operations/op-1234", false},
		{"compute LRO listing without opId denied", "compute:edit:my-rg", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/operations", false},

		// --- Secret-exfiltrating POST actions BLOCKED on read ---
		{"storage listKeys blocked on read", "storage:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Storage/storageAccounts/sa1/listKeys", false},
		{"storage listAccountSas blocked on read", "storage:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Storage/storageAccounts/sa1/ListAccountSas", false},
		{"storage listServiceSas blocked on read", "storage:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Storage/storageAccounts/sa1/ListServiceSas", false},
		{"aks listClusterAdminCredential blocked on read", "aks:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.ContainerService/managedClusters/c1/listClusterAdminCredential", false},
		{"aks listClusterUserCredential blocked on read", "aks:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.ContainerService/managedClusters/c1/listClusterUserCredential", false},
		{"acr listCredentials blocked on read", "acr:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.ContainerRegistry/registries/r1/listCredentials", false},
		{"webapp appsettings list blocked on read", "webapp:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Web/sites/s1/config/appsettings/list", false},
		{"webapp listkeys blocked on read", "webapp:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Web/sites/s1/host/default/listkeys", false},
		{"cosmosdb listKeys blocked on read", "cosmosdb:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.DocumentDB/databaseAccounts/db1/listKeys", false},
		{"redis listKeys blocked on read", "redis:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Cache/redis/r1/listKeys", false},
		{"logs sharedKeys blocked on read", "logs:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.OperationalInsights/workspaces/ws1/sharedKeys", false},
		{"containerapps listSecrets blocked on read", "containerapps:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.App/containerApps/a1/listSecrets", false},
		{"openai listKeys blocked on read", "openai:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.CognitiveServices/accounts/ai1/listKeys", false},

		// --- Explicit read-only POST query allowlist ---
		{"cost query allowed on cost:read", "cost:read", "POST", "/subscriptions/" + sub + "/providers/Microsoft.CostManagement/query", true},
		{"cost forecast allowed on cost:read", "cost:read", "POST", "/subscriptions/" + sub + "/providers/Microsoft.CostManagement/forecast", true},
		{"cost export blocked on cost:read", "cost:read", "POST", "/subscriptions/" + sub + "/providers/Microsoft.CostManagement/exports/e1/run", false},
		{"resourcegraph resources allowed", "resourcegraph:read", "POST", "/providers/Microsoft.ResourceGraph/resources", true},
		{"resourcegraph denied on storage:read", "storage:read:my-rg", "POST", "/providers/Microsoft.ResourceGraph/resources", false},
		{"logs query allowed on logs:read:my-rg", "logs:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.OperationalInsights/workspaces/ws1/query", true},
		{"logs api/query allowed on logs:read:my-rg", "logs:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.OperationalInsights/workspaces/ws1/api/query", true},
		{"logs query denied on wrong rg", "logs:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/other-rg/providers/Microsoft.OperationalInsights/workspaces/ws1/query", false},
		{"monitor metrics:getBatch allowed unscoped", "monitor:read", "POST", "/subscriptions/" + sub + "/providers/Microsoft.Insights/metrics:getBatch", true},
		{"monitor metrics:getBatch denied when rg-scoped", "monitor:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/providers/Microsoft.Insights/metrics:getBatch", false},
		{"monitor appinsights query allowed", "monitor:read:my-rg", "POST", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Insights/components/ai1/query", true},
		{"policy queryResults allowed", "policy:read", "POST", "/subscriptions/" + sub + "/providers/Microsoft.PolicyInsights/policyStates/latest/queryResults", true},
		{"policy summarize allowed", "policy:read", "POST", "/subscriptions/" + sub + "/providers/Microsoft.PolicyInsights/policyStates/latest/summarize", true},

		// --- Sub-provider isolation (DNS, Policy, RBAC, Budgets, Pricing, Quotas) ---
		{"dns allows dnsZones", "dns:edit:prod-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/prod-rg/providers/Microsoft.Network/dnsZones/example.com/A/www", true},
		{"dns allows privateDnsZones", "dns:edit:prod-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/prod-rg/providers/Microsoft.Network/privateDnsZones/internal.local/A/api", true},
		{"dns denies virtualNetworks", "dns:edit:prod-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/prod-rg/providers/Microsoft.Network/virtualNetworks/vnet1", false},
		{"network allows virtualNetworks", "network:read:prod-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/prod-rg/providers/Microsoft.Network/virtualNetworks/vnet1", true},
		{"policy reads policyAssignments", "policy:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Authorization/policyAssignments", true},
		{"policy denies roleAssignments", "policy:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Authorization/roleAssignments", false},
		{"rbac reads roleAssignments", "rbac:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Authorization/roleAssignments", true},
		{"budgets edits budgets", "budgets:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Consumption/budgets/monthly", true},
		{"budgets denies usageDetails", "budgets:edit:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Consumption/usageDetails", false},
		{"consumption reads usageDetails", "consumption:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Consumption/usageDetails", true},
		{"pricing reads compute skus", "pricing:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/skus", true},
		{"pricing denies compute VMs", "pricing:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/virtualMachines", false},
		{"pricing reads commerce ratecard", "pricing:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Commerce/RateCard", true},
		{"quotas reads nested provider quotas", "quotas:read", "GET", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/providers/Microsoft.Quota/quotas", true},
		{"quotas edits nested provider quotas", "quotas:edit", "PUT", "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/eastus/providers/Microsoft.Quota/quotas/cores", true},

		// --- Privilege escalation & dangerous writes BLOCKED on narrow edit ---
		{"rbac write direct denied", "compute:edit", "PUT", "/subscriptions/" + sub + "/providers/Microsoft.Authorization/roleAssignments/a1", false},
		{"rbac write via extension resource denied", "compute:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/providers/Microsoft.Authorization/roleAssignments/a1", false},
		{"rbac elevateAccess denied", "resources:edit", "POST", "/providers/Microsoft.Authorization/elevateAccess", false},
		{"resources read deployments allowed", "resources:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/deployments/d1", true},
		{"resources write deployments denied", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/deployments/d1", false},
		{"resources write deploymentStacks rg denied", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/deploymentStacks/ds1", false},
		{"resources write deploymentStacks sub denied", "resources:edit", "PUT", "/subscriptions/" + sub + "/providers/Microsoft.Resources/deploymentStacks/ds1", false},
		{"resources read deploymentStacks allowed", "resources:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/deploymentStacks/ds1", true},
		{"resources write deploymentScripts denied", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/deploymentScripts/s1", false},
		{"resources write templateSpecs denied", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/templateSpecs/t1", false},
		{"resources write tags allowed", "resources:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Resources/tags/default", true},
		{"keyvault edit vault allowed", "keyvault:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.KeyVault/vaults/kv1", true},
		{"keyvault edit accessPolicies rg denied", "keyvault:edit:my-rg", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.KeyVault/vaults/kv1/accessPolicies/add", false},
		{"keyvault edit accessPolicies unscoped denied", "keyvault:edit", "PUT", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.KeyVault/vaults/kv1/accessPolicies/replace", false},
		{"keyvault purge deleted vault denied", "keyvault:edit", "POST", "/subscriptions/" + sub + "/providers/Microsoft.KeyVault/locations/eastus/deletedVaults/kv1/purge", false},
		{"batch api denied on narrow edit", "compute:edit", "POST", "/batch", false},
		{"batch api allowed on preset", "", "POST", "/batch", true},

		// --- Extension resource isolation ---
		{"monitor extension on compute vm denied without monitor", "compute:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/providers/Microsoft.Insights/metrics", false},
		{"monitor extension on compute vm allowed with monitor", "monitor:read:my-rg", "GET", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines/vm1/providers/Microsoft.Insights/metrics", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := CheckAzureRequest(tc.scope, tc.method, tc.path, tc.path, "api-version=2024-01-01")
			if got != tc.allow {
				t.Fatalf("CheckAzureRequest(%q, %s, %q) = (%v, %q), want %v", tc.scope, tc.method, tc.path, got, reason, tc.allow)
			}
		})
	}
}

func TestCheckAzurePathAntiSmuggling(t *testing.T) {
	sub := "00000000-0000-0000-0000-000000000001"
	badPaths := []struct {
		name    string
		sub     string
		escaped string
		query   string
	}{
		{"dotdot", "/subscriptions/" + sub + "/resourceGroups/my-rg/../other-rg/providers/Microsoft.Compute/virtualMachines", "", ""},
		{"single dot", "/subscriptions/" + sub + "/resourceGroups/./my-rg/providers/Microsoft.Compute/virtualMachines", "", ""},
		{"encoded dotdot", "/subscriptions/" + sub + "/resourceGroups/my-rg/../other-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg/%2e%2e/other-rg/providers/Microsoft.Compute/virtualMachines", ""},
		{"upper encoded dotdot", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg/%2E%2E/other-rg/providers/Microsoft.Compute/virtualMachines", ""},
		{"encoded slash", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg%2fother-rg/providers/Microsoft.Compute/virtualMachines", ""},
		{"double encoded", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg/%252e%252e/other-rg/providers/Microsoft.Compute/virtualMachines", ""},
		{"raw backslash", `/subscriptions/` + sub + `/resourceGroups/my-rg\..\other-rg/providers/Microsoft.Compute/virtualMachines`, "", ""},
		{"encoded backslash", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg/%5cother-rg/providers/Microsoft.Compute/virtualMachines", ""},
		{"null byte raw", "/subscriptions/" + sub + "/resourceGroups/my-rg\x00/providers/Microsoft.Compute/virtualMachines", "", ""},
		{"null byte encoded", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg%00/providers/Microsoft.Compute/virtualMachines", ""},
		{"semicolon", "/subscriptions/" + sub + "/resourceGroups/my-rg;other/providers/Microsoft.Compute/virtualMachines", "", ""},
		{"encoded semicolon", "/subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "/subscriptions/" + sub + "/resourceGroups/my-rg%3bother/providers/Microsoft.Compute/virtualMachines", ""},
		{"double slash", "//subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", "//subscriptions/" + sub + "/resourceGroups/my-rg/providers/Microsoft.Compute/virtualMachines", ""},
		{"malformed percent", "/subscriptions/" + sub + "/resourceGroups/my-rg", "/subscriptions/" + sub + "/resourceGroups/my-rg%2", ""},
		{"raw hash", "/subscriptions/" + sub + "/resourceGroups/my-rg#other", "", ""},
		{"raw question", "/subscriptions/" + sub + "/resourceGroups/my-rg?other", "", ""},
		{"encoded hash", "/subscriptions/" + sub + "/resourceGroups/my-rg", "/subscriptions/" + sub + "/resourceGroups/my-rg%23other", ""},
		{"encoded question", "/subscriptions/" + sub + "/resourceGroups/my-rg", "/subscriptions/" + sub + "/resourceGroups/my-rg%3fother", ""},
		{"control char in query", "/subscriptions/" + sub + "/resourceGroups/my-rg", "/subscriptions/" + sub + "/resourceGroups/my-rg", "api-version=2024\r\nX-Inject: 1"},
	}
	for _, tc := range badPaths {
		t.Run(tc.name, func(t *testing.T) {
			esc := tc.escaped
			if esc == "" {
				esc = tc.sub
			}
			// Rejected for BOTH narrow scopes AND presets!
			if ok, _ := CheckAzureRequest("compute:read:my-rg", http.MethodGet, tc.sub, esc, tc.query); ok {
				t.Fatalf("narrow scope allowed smuggled path: %+v", tc)
			}
			if ok, _ := CheckAzureRequest("", http.MethodGet, tc.sub, esc, tc.query); ok {
				t.Fatalf("preset allowed smuggled path: %+v", tc)
			}
		})
	}
	// Empty root path returns a path-not-allowed message rather than the /batch message.
	if ok, reason := CheckAzureRequest("compute:read:my-rg", http.MethodGet, "/", "/", ""); ok || strings.Contains(reason, "/batch") {
		t.Fatalf("empty root path = (%v, %q), want denied without /batch message", ok, reason)
	}
	// Non-standard methods rejected too.
	for _, m := range []string{"TRACE", "TRACK", "CONNECT", "MKCOL", "OPTIONS"} {
		if ok, _ := CheckAzureRequest("compute:edit", m, "/subscriptions", "/subscriptions", ""); ok {
			t.Fatalf("method %s should be rejected", m)
		}
	}
}

func BenchmarkAzureNarrowParse(b *testing.B) {
	def := Lookup(KindAzure)
	scope := "compute:read:prod-rg,aks:read:prod-rg,storage:edit:prod-rg,cost:read,quotas:read,monitor:read:prod-rg"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, _, ok := def.Narrow(scope); !ok {
			b.Fatal("parse failed")
		}
	}
}

func BenchmarkAzureCheckRequest(b *testing.B) {
	scope := "compute:read:prod-rg,aks:read:prod-rg,storage:edit:prod-rg,cost:read,quotas:read,monitor:read:prod-rg"
	p := "/subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/prod-rg/providers/Microsoft.Compute/virtualMachines/vm1"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if ok, _ := CheckAzureRequest(scope, http.MethodGet, p, p, "api-version=2024-07-01"); !ok {
			b.Fatal("request unexpectedly denied")
		}
	}
}

func BenchmarkAzureScopeHelp(b *testing.B) {
	def := Lookup(KindAzure)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = def.ScopeHelp()
	}
}
