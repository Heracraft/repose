package connectors

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Azure narrow scopes (DECISIONS I-2338): an Azure grant may name products,
// read or edit, optionally scoped to a single resource group where ARM
// enforces resource-group boundaries. Because Microsoft Entra ID has no
// inline session policy, the connector proxy enforces the sealed narrow
// scope on every Azure Resource Manager request before injecting the
// short-lived Entra bearer token. The Entra identity's RBAC roles stay the
// ceiling: viewer for read-only grants, editor once any part edits.

// AzureARMOrigin is the Azure Resource Manager origin every Azure child
// relays to.
const AzureARMOrigin = "https://management.azure.com"

// AzureProxyCAFile is the combined CA bundle (system CAs + guestd's
// ephemeral CA) written under /run/repose/connectors/ while a relayed Azure
// connector is present so @azure/mcp, az CLI, and Azure SDKs verify TLS to
// management.azure.com through guestd's loopback proxy.
const AzureProxyCAFile = "azure-proxy-ca.pem"

// ValidAzureProxyHost reports whether host is an Azure HTTPS hostname
// guestd's loopback CONNECT proxy may terminate for a relayed Azure grant
// (management.azure.com plus the five allowlisted data-plane services,
// DECISIONS I-2338, I-2344).
func ValidAzureProxyHost(host string) bool {
	_, ok := ParseAzureHost(host)
	return ok
}

// azureRPRule matches one ARM Resource Provider namespace and, when Types is
// non-empty, restricts matching to those exact top-level resource types under
// /providers/<Namespace>/<Type>/... (case-insensitive).
type azureRPRule struct {
	Namespace string
	Types     []string
}

type azureProduct struct {
	NarrowProduct
	rules []azureRPRule
}

var (
	azureReadOnly = []string{"read"}
	// Azure Resource Group names: 1-90 chars of ASCII letters, digits,
	// underscores, hyphens, and periods, never ending with a period.
	// Parentheses are excluded to stay within scopeTextRe and avoid shell
	// quoting friction in repose-ask --scope.
	azureRGRe = regexp.MustCompile(`^[A-Za-z0-9_-](?:[A-Za-z0-9_.-]{0,88}[A-Za-z0-9_-])?$`)
)

func azureRGProduct(access []string) NarrowProduct {
	return NarrowProduct{
		Access:     access,
		Resource:   "resource-group",
		ResourceRe: azureRGRe,
		Fold:       true,
	}
}

var azureProducts = map[string]azureProduct{
	// --- Compute & Containers ---
	"compute": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Compute"}},
	},
	"aks": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.ContainerService"}},
	},
	"acr": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.ContainerRegistry"}},
	},
	"containerapps": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.App"}},
	},
	"aci": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.ContainerInstance"}},
	},
	"webapp": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Web"}},
	},
	"batch": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Batch"}},
	},

	// --- Storage ---
	// storage: read also relays data-plane GET/HEAD on blob, queue, and table
	// endpoints, so it is marked SensitiveRead (DECISIONS I-2344).
	"storage": {
		NarrowProduct: NarrowProduct{
			Resource:      "resource-group",
			ResourceRe:    azureRGRe,
			Fold:          true,
			SensitiveRead: true,
		},
		rules: []azureRPRule{{Namespace: "Microsoft.Storage"}},
	},

	// --- Databases & Analytics ---
	"postgres": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.DBforPostgreSQL"}},
	},
	"mysql": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.DBforMySQL"}},
	},
	"sql": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Sql"}},
	},
	"cosmosdb": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.DocumentDB"}},
	},
	"redis": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Cache"}},
	},
	"datafactory": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.DataFactory"}},
	},
	"databricks": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Databricks"}},
	},
	"kusto": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Kusto"}},
	},

	// --- Networking & Edge ---
	"network": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Network"}},
	},
	"dns": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Network", Types: []string{"dnsZones", "privateDnsZones"}}},
	},
	"cdn": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Cdn"}},
	},
	"apim": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.ApiManagement"}},
	},

	// --- Messaging & Events ---
	"servicebus": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.ServiceBus"}},
	},
	"eventhubs": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.EventHub"}},
	},
	"eventgrid": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.EventGrid"}},
	},
	"logicapps": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Logic"}},
	},

	// --- Observability ---
	"monitor": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Insights"}},
	},
	"logs": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.OperationalInsights"}},
	},

	// --- Security, Secrets & Governance ---
	// keyvault: read inspects ARM vault/key/secret metadata only; edit omits
	// permanent purge of soft-deleted vaults.
	"keyvault": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.KeyVault"}},
	},
	// managedidentity: read-only so a narrow grant cannot attach federated
	// credentials to a privileged managed identity.
	"managedidentity": {
		NarrowProduct: azureRGProduct(azureReadOnly),
		rules:         []azureRPRule{{Namespace: "Microsoft.ManagedIdentity"}},
	},
	"rbac": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules: []azureRPRule{{
			Namespace: "Microsoft.Authorization",
			Types: []string{
				"roleAssignments", "roleDefinitions", "denyAssignments",
				"permissions", "classicAdministrators", "roleManagementPolicies",
				"roleEligibilitySchedules", "roleAssignmentSchedules",
			},
		}},
	},
	"policy": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules: []azureRPRule{
			{Namespace: "Microsoft.PolicyInsights"},
			{
				Namespace: "Microsoft.Authorization",
				Types:     []string{"policyDefinitions", "policySetDefinitions", "policyAssignments", "policyExemptions"},
			},
		},
	},
	"security": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules:         []azureRPRule{{Namespace: "Microsoft.Security"}},
	},
	"advisor": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules:         []azureRPRule{{Namespace: "Microsoft.Advisor"}},
	},

	// --- Resource Management ---
	// resources: read inspects resource groups, resources, tags, and
	// deployment status; edit manages resource groups and tags but blocks
	// ARM template deployments (which can provision arbitrary resource types).
	"resources": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Resources"}},
	},
	"resourcegraph": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules:         []azureRPRule{{Namespace: "Microsoft.ResourceGraph"}},
	},

	// --- Billing, Cost, Pricing & Quotas ---
	"cost": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules:         []azureRPRule{{Namespace: "Microsoft.CostManagement"}},
	},
	"consumption": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules:         []azureRPRule{{Namespace: "Microsoft.Consumption"}},
	},
	"billing": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules:         []azureRPRule{{Namespace: "Microsoft.Billing"}},
	},
	"budgets": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.Consumption", Types: []string{"budgets"}}},
	},
	"quotas": {
		NarrowProduct: NarrowProduct{},
		rules: []azureRPRule{
			{Namespace: "Microsoft.Quota"},
			{Namespace: "Microsoft.Capacity"},
		},
	},
	"pricing": {
		NarrowProduct: NarrowProduct{Access: azureReadOnly},
		rules: []azureRPRule{
			{Namespace: "Microsoft.Commerce"},
			{Namespace: "Microsoft.Compute", Types: []string{"skus"}},
		},
	},

	// --- AI & ML ---
	"openai": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.CognitiveServices"}},
	},
	"ml": {
		NarrowProduct: azureRGProduct(nil),
		rules:         []azureRPRule{{Namespace: "Microsoft.MachineLearningServices"}},
	},
}

// azureLegacyPriority orders the 32 highest-utility Azure products kept when
// trimming deliveries for older hostd/guestd binaries capped at
// LegacyMaxProducts (DECISIONS I-2337, I-2338).
var azureLegacyPriority = []string{
	"compute", "aks", "acr", "containerapps", "aci", "webapp",
	"storage", "postgres", "mysql", "sql", "cosmosdb", "redis",
	"network", "dns", "cdn", "apim",
	"servicebus", "eventhubs", "eventgrid",
	"monitor", "logs",
	"keyvault", "managedidentity", "rbac", "policy", "security", "advisor",
	"resources", "resourcegraph",
	"cost", "quotas", "openai",
}

func azureNarrowProducts() map[string]NarrowProduct {
	out := make(map[string]NarrowProduct, len(azureProducts))
	for n, p := range azureProducts {
		out[n] = p.NarrowProduct
	}
	return out
}

// azureBase is the preset identity a narrow Azure scope rides on: viewer when
// every part is read-only, editor once any part edits.
func azureBase(needs []Need) string {
	for _, n := range needs {
		if n.Access == "edit" {
			return "editor"
		}
	}
	return "viewer"
}

// azurePresetCovers reports whether preset covers every need of an Azure
// narrow scope: viewer (Reader) covers every read-only narrow scope, and
// editor (Contributor) covers every narrow scope (unlike AWS PowerUserAccess,
// Azure Contributor includes Microsoft.Authorization/*/read).
func azurePresetCovers(preset string, needs []Need) bool {
	if len(needs) == 0 {
		return false
	}
	switch preset {
	case "viewer":
		for _, n := range needs {
			if n.Access != "read" {
				return false
			}
		}
		return true
	case "editor":
		return true
	default:
		return false
	}
}

// CheckAzurePath validates an Azure ARM request path and query against
// traversal, encoded delimiters, double-encoding, backslashes, semicolons,
// empty segments, and control characters, returning the clean path segments.
func CheckAzurePath(sub, escapedSub, rawQuery string) ([]string, bool) {
	if sub == "" || sub[0] != '/' {
		return nil, false
	}
	if escapedSub == "" {
		escapedSub = sub
	}
	if hasAzureBadChars(sub) || hasAzureBadChars(escapedSub) || hasControlOrNull(rawQuery) {
		return nil, false
	}
	if hasEncodedSmuggling(escapedSub) {
		return nil, false
	}
	trimmed := strings.TrimSuffix(escapedSub, "/")
	if trimmed == "" {
		return nil, true
	}
	rawSegs := strings.Split(strings.TrimPrefix(trimmed, "/"), "/")
	segs := make([]string, 0, len(rawSegs))
	for _, rs := range rawSegs {
		if rs == "" {
			// Empty segment (e.g. //subscriptions/...) rejected.
			return nil, false
		}
		dec, err := url.PathUnescape(rs)
		if err != nil || dec == "" || dec == "." || dec == ".." {
			return nil, false
		}
		if hasAzureBadChars(dec) || strings.ContainsAny(dec, "/\\;") {
			return nil, false
		}
		segs = append(segs, dec)
	}
	return segs, true
}

func hasControlOrNull(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasAzureBadChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == '\\' || c == ';' || c == '#' || c == '?' {
			return true
		}
	}
	return false
}

// hasEncodedSmuggling rejects malformed percent escapes, double encoding
// (%25), and percent-encoded dots (%2e), slashes (%2f), backslashes (%5c),
// semicolons (%3b), query/fragment delimiters (%3f, %23), nulls (%00), and
// control chars (%00-%1f, %7f).
func hasEncodedSmuggling(escaped string) bool {
	for i := 0; i < len(escaped); i++ {
		if escaped[i] != '%' {
			continue
		}
		if i+2 >= len(escaped) {
			return true
		}
		hi, ok1 := fromHex(escaped[i+1])
		lo, ok2 := fromHex(escaped[i+2])
		if !ok1 || !ok2 {
			return true
		}
		b := (hi << 4) | lo
		if b < 0x20 || b == 0x7f || b == '.' || b == '/' || b == '\\' || b == '%' || b == ';' || b == '#' || b == '?' {
			return true
		}
		i += 2
	}
	return false
}

func fromHex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// CheckAzureRequest enforces a sealed Azure grant's narrow scope policy on an
// incoming ARM HTTP request before the connector proxy injects the Entra
// bearer token (DECISIONS I-2338). An empty scope represents a preset
// (viewer/editor), which still undergoes HTTP method and path-smuggling checks.
func CheckAzureRequest(scope, method, sub, escapedSub, rawQuery string) (bool, string) {
	m := strings.ToUpper(method)
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete:
	default:
		return false, "HTTP method " + m + " is not allowed."
	}
	segs, ok := CheckAzurePath(sub, escapedSub, rawQuery)
	if !ok {
		return false, "Request path is not a valid Azure Resource Manager path."
	}
	if scope == "" {
		return true, ""
	}
	def := Lookup(KindAzure)
	if def == nil {
		return false, "Azure connector is not registered."
	}
	needs, _, ok := def.Narrow(scope)
	if !ok || len(needs) == 0 {
		return false, "Grant scope is not a valid narrow Azure scope."
	}

	isReadMethod := m == http.MethodGet || m == http.MethodHead

	// Reject empty root path and ARM batch API on all narrow scopes.
	if len(segs) == 0 {
		return false, "Request path is not allowed by this grant scope."
	}
	if strings.EqualFold(segs[0], "batch") {
		return false, "Batch requests are not allowed on narrow Azure grants."
	}

	// Find the LAST "providers" segment so ARM extension resources
	// (e.g. .../virtualMachines/vm1/providers/Microsoft.Authorization/roleAssignments/...)
	// are always evaluated against the extension provider, never the parent.
	lastProv := -1
	for i, seg := range segs {
		if strings.EqualFold(seg, "providers") {
			lastProv = i
		}
	}

	// Global write denials on every narrow scope.
	if !isReadMethod {
		if lastProv >= 0 && lastProv+1 < len(segs) {
			lastRP := segs[lastProv+1]
			rpRest := segs[lastProv+2:]
			if strings.EqualFold(lastRP, "Microsoft.Authorization") {
				return false, "Authorization and RBAC writes are not allowed on narrow Azure grants."
			}
			if strings.EqualFold(lastRP, "Microsoft.Subscription") {
				return false, "Subscription writes are not allowed on narrow Azure grants."
			}
			if strings.EqualFold(lastRP, "Microsoft.Resources") && len(rpRest) >= 1 {
				if strings.EqualFold(rpRest[0], "deployments") ||
					strings.EqualFold(rpRest[0], "deploymentScripts") ||
					strings.EqualFold(rpRest[0], "deploymentStacks") ||
					strings.EqualFold(rpRest[0], "templateSpecs") {
					return false, "ARM template deployments are not allowed on narrow Azure grants."
				}
			}
			if strings.EqualFold(lastRP, "Microsoft.KeyVault") {
				if isKeyVaultPurgePath(rpRest) {
					return false, "Purging deleted Key Vaults is not allowed on narrow Azure grants."
				}
				if isKeyVaultAccessPoliciesPath(rpRest) {
					return false, "Modifying Key Vault access policies is not allowed on narrow Azure grants."
				}
			}
		}
		// Never allow mutating /subscriptions or /subscriptions/{sub} directly.
		if lastProv < 0 && strings.EqualFold(segs[0], "subscriptions") && len(segs) <= 2 {
			return false, "Subscription writes are not allowed on narrow Azure grants."
		}
	}

	// Case A: Non-provider paths (discovery, resource groups, subscription resources).
	if lastProv < 0 {
		return checkAzureNonProvider(needs, m, isReadMethod, segs)
	}

	// Malformed /providers with no namespace segment.
	if lastProv+1 >= len(segs) {
		return false, "Request path is missing a resource provider namespace."
	}

	lastRP := segs[lastProv+1]
	rpRest := segs[lastProv+2:]

	// Determine whether the path is scoped to a specific resource group.
	pathRG := ""
	if len(segs) >= 4 && strings.EqualFold(segs[0], "subscriptions") && strings.EqualFold(segs[2], "resourceGroups") && lastProv >= 4 {
		pathRG = segs[3]
	}

	// Case B: Provider metadata (/subscriptions/{sub}/providers/{RP} or /providers/{RP}/operations).
	if isReadMethod {
		if len(rpRest) == 0 && len(segs) == 4 && strings.EqualFold(segs[0], "subscriptions") && lastProv == 2 {
			if anyNeedCoversRP(needs, lastRP) {
				return true, ""
			}
			return false, "Grant scope does not cover provider " + lastRP + "."
		}
		if lastProv == 0 && len(rpRest) == 1 && strings.EqualFold(rpRest[0], "operations") {
			if anyNeedCoversRP(needs, lastRP) {
				return true, ""
			}
			return false, "Grant scope does not cover provider " + lastRP + "."
		}
		// Case C: Async LRO status polling for an RP where the grant holds edit access.
		if isAzureLROStatusPath(segs, lastProv, rpRest) && anyEditNeedCoversRP(needs, lastRP) {
			return true, ""
		}
	}

	if len(rpRest) == 0 {
		return false, "Request path is not allowed by this grant scope."
	}

	// Case D: Normal ARM Resource Provider call.
	for _, n := range needs {
		if !azureNeedMatchesRP(n, lastRP, rpRest) {
			continue
		}
		if n.Resource != "" && !strings.EqualFold(pathRG, n.Resource) {
			continue
		}
		switch {
		case isReadMethod:
			return true, ""
		case m == http.MethodPost:
			if n.Access == "edit" {
				return true, ""
			}
			if isAzureReadOnlyPOST(n.Product, n.Resource == "", lastRP, rpRest) {
				return true, ""
			}
		default: // PUT, PATCH, DELETE
			if n.Access == "edit" {
				return true, ""
			}
		}
	}

	return false, "Grant scope does not allow " + m + " on " + lastRP + "."
}

func checkAzureNonProvider(needs []Need, method string, isReadMethod bool, segs []string) (bool, string) {
	// Discovery endpoints (GET/HEAD only) required by az CLI, @azure/mcp, and SDKs.
	if isReadMethod {
		if len(segs) == 1 && (strings.EqualFold(segs[0], "subscriptions") || strings.EqualFold(segs[0], "tenants")) {
			return true, ""
		}
		if len(segs) == 2 && strings.EqualFold(segs[0], "subscriptions") {
			return true, ""
		}
		if len(segs) == 3 && strings.EqualFold(segs[0], "subscriptions") && strings.EqualFold(segs[2], "locations") {
			return true, ""
		}
		if len(segs) == 2 && strings.EqualFold(segs[0], "metadata") && strings.EqualFold(segs[1], "endpoints") {
			return true, ""
		}
	}

	if !strings.EqualFold(segs[0], "subscriptions") || len(segs) < 3 {
		return false, "Request path is not allowed by this grant scope."
	}

	// /subscriptions/{sub}/resources (GET/HEAD only; unscoped resources need only).
	if len(segs) == 3 && strings.EqualFold(segs[2], "resources") {
		if isReadMethod && hasAzureNeed(needs, "resources", "", false) {
			return true, ""
		}
		return false, "Listing subscription resources requires the unscoped resources scope."
	}

	if !strings.EqualFold(segs[2], "resourceGroups") {
		return false, "Request path is not allowed by this grant scope."
	}

	// /subscriptions/{sub}/resourceGroups (list all RGs: unscoped resources only).
	if len(segs) == 3 {
		if isReadMethod && hasAzureNeed(needs, "resources", "", false) {
			return true, ""
		}
		return false, "Listing all resource groups requires the unscoped resources scope."
	}

	rg := segs[3]

	// /subscriptions/{sub}/resourceGroups/{rg}
	if len(segs) == 4 {
		if isReadMethod {
			if hasAzureNeed(needs, "resources", "", false) || anyNeedCoversRG(needs, rg) {
				return true, ""
			}
			return false, "Grant scope does not cover resource group " + rg + "."
		}
		// PUT/PATCH/DELETE on the resource group itself requires resources:edit (unscoped or matching RG).
		if method != http.MethodPost && (hasAzureNeed(needs, "resources", "", true) || hasAzureNeed(needs, "resources", rg, true)) {
			return true, ""
		}
		return false, "Modifying resource group " + rg + " requires resources:edit."
	}

	// /subscriptions/{sub}/resourceGroups/{rg}/resources (GET/HEAD only).
	if len(segs) == 5 && strings.EqualFold(segs[4], "resources") {
		if isReadMethod && (hasAzureNeed(needs, "resources", "", false) || hasAzureNeed(needs, "resources", rg, false)) {
			return true, ""
		}
		return false, "Listing resources in resource group " + rg + " requires the resources scope."
	}

	return false, "Request path is not allowed by this grant scope."
}

func hasAzureNeed(needs []Need, product, rg string, requireEdit bool) bool {
	for _, n := range needs {
		if n.Product != product {
			continue
		}
		if requireEdit && n.Access != "edit" {
			continue
		}
		if rg == "" {
			if n.Resource == "" {
				return true
			}
		} else if n.Resource == "" || strings.EqualFold(n.Resource, rg) {
			return true
		}
	}
	return false
}

func anyNeedCoversRG(needs []Need, rg string) bool {
	for _, n := range needs {
		if n.Resource != "" && strings.EqualFold(n.Resource, rg) {
			return true
		}
	}
	return false
}

func anyNeedCoversRP(needs []Need, rp string) bool {
	for _, n := range needs {
		p, ok := azureProducts[n.Product]
		if !ok {
			continue
		}
		for _, r := range p.rules {
			if strings.EqualFold(r.Namespace, rp) {
				return true
			}
		}
	}
	return false
}

func anyEditNeedCoversRP(needs []Need, rp string) bool {
	for _, n := range needs {
		if n.Access != "edit" {
			continue
		}
		p, ok := azureProducts[n.Product]
		if !ok {
			continue
		}
		for _, r := range p.rules {
			if strings.EqualFold(r.Namespace, rp) {
				return true
			}
		}
	}
	return false
}

func azureNeedMatchesRP(n Need, rp string, rpRest []string) bool {
	p, ok := azureProducts[n.Product]
	if !ok {
		return false
	}
	for _, r := range p.rules {
		if !strings.EqualFold(r.Namespace, rp) {
			continue
		}
		if len(r.Types) == 0 {
			return true
		}
		if len(rpRest) == 0 {
			continue
		}
		for _, typ := range r.Types {
			if strings.EqualFold(typ, rpRest[0]) {
				return true
			}
		}
	}
	return false
}

func isKeyVaultPurgePath(rpRest []string) bool {
	for _, seg := range rpRest {
		if strings.EqualFold(seg, "deletedVaults") || strings.EqualFold(seg, "purge") {
			return true
		}
	}
	return false
}

func isKeyVaultAccessPoliciesPath(rpRest []string) bool {
	return len(rpRest) >= 3 && strings.EqualFold(rpRest[0], "vaults") && strings.EqualFold(rpRest[2], "accessPolicies")
}

// isAzureLROStatusPath matches Azure ARM async operation polling endpoints
// (/subscriptions/{sub}/providers/{RP}/locations/{loc}/(operations|operationStatuses|operationResults|asyncOperations|azureAsyncOperations)/{opId}
// or /subscriptions/{sub}/providers/{RP}/(operations|operationStatuses|operationResults|asyncOperations|azureAsyncOperations)/{opId})
// where an explicit operation ID is present (never listing all operations).
func isAzureLROStatusPath(segs []string, lastProv int, rpRest []string) bool {
	if lastProv != 2 || len(segs) < 6 || !strings.EqualFold(segs[0], "subscriptions") {
		return false
	}
	if len(rpRest) == 4 && strings.EqualFold(rpRest[0], "locations") && isAzureOpKind(rpRest[2]) && rpRest[3] != "" {
		return true
	}
	if len(rpRest) == 2 && isAzureOpKind(rpRest[0]) && rpRest[1] != "" {
		return true
	}
	return false
}

func isAzureOpKind(seg string) bool {
	return strings.EqualFold(seg, "operations") ||
		strings.EqualFold(seg, "operationStatuses") ||
		strings.EqualFold(seg, "operationResults") ||
		strings.EqualFold(seg, "asyncOperations") ||
		strings.EqualFold(seg, "azureAsyncOperations")
}

// isAzureReadOnlyPOST is the strict, exact allowlist of verified read-only
// Azure ARM POST query endpoints permitted under read access. Every secret-
// dumping or mutating POST action (/listKeys, /listCredentials, /listSecrets,
// /listClusterAdminCredential, /listAccountSas, /runCommand, /export, etc.)
// is denied by default.
func isAzureReadOnlyPOST(product string, unscoped bool, rp string, rpRest []string) bool {
	switch product {
	case "cost":
		if strings.EqualFold(rp, "Microsoft.CostManagement") && len(rpRest) == 1 {
			return strings.EqualFold(rpRest[0], "query") || strings.EqualFold(rpRest[0], "forecast")
		}
	case "resourcegraph":
		if strings.EqualFold(rp, "Microsoft.ResourceGraph") && len(rpRest) == 1 {
			return strings.EqualFold(rpRest[0], "resources") ||
				strings.EqualFold(rpRest[0], "resourceChanges") ||
				strings.EqualFold(rpRest[0], "resourceChangeDetails")
		}
	case "logs":
		if strings.EqualFold(rp, "Microsoft.OperationalInsights") {
			// workspaces/{ws}/query or workspaces/{ws}/api/query
			if len(rpRest) == 3 && strings.EqualFold(rpRest[0], "workspaces") && strings.EqualFold(rpRest[2], "query") {
				return true
			}
			if len(rpRest) == 4 && strings.EqualFold(rpRest[0], "workspaces") && strings.EqualFold(rpRest[2], "api") && strings.EqualFold(rpRest[3], "query") {
				return true
			}
		}
	case "monitor":
		if strings.EqualFold(rp, "Microsoft.Insights") {
			// metrics:getBatch accepts arbitrary cross-RG resourceids in its JSON
			// body, so only allow it on unscoped monitor:read (RG-scoped reads use
			// GET .../providers/Microsoft.Insights/metrics).
			if unscoped && len(rpRest) == 1 && strings.EqualFold(rpRest[0], "metrics:getBatch") {
				return true
			}
			if len(rpRest) == 3 && strings.EqualFold(rpRest[0], "components") && strings.EqualFold(rpRest[2], "query") {
				return true
			}
		}
	case "policy":
		if strings.EqualFold(rp, "Microsoft.PolicyInsights") && len(rpRest) == 3 {
			if strings.EqualFold(rpRest[0], "policyStates") &&
				(strings.EqualFold(rpRest[1], "latest") || strings.EqualFold(rpRest[1], "default")) &&
				(strings.EqualFold(rpRest[2], "queryResults") || strings.EqualFold(rpRest[2], "summarize")) {
				return true
			}
			if (strings.EqualFold(rpRest[0], "policyEvents") || strings.EqualFold(rpRest[0], "policyTrackedResources")) &&
				strings.EqualFold(rpRest[1], "default") &&
				strings.EqualFold(rpRest[2], "queryResults") {
				return true
			}
		}
	}
	return false
}
