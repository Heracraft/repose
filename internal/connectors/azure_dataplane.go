package connectors

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Azure data-plane relay headers (DECISIONS I-2344).
// All X-Repose-* headers are stripped from untrusted guest input by guestd and
// stripped before forwarding upstream by connproxy.
const (
	// HeaderAzureHost names the allowlisted Azure data-plane hostname for a
	// relayed request (e.g. myacct.blob.core.windows.net). Absent or
	// management.azure.com routes to Azure Resource Manager.
	HeaderAzureHost = "X-Repose-Azure-Host"
	// HeaderAzureProbe is set by guestd to "1" on an unauthenticated GET /v2/
	// request to *.azurecr.io so connproxy can answer with a synthetic Bearer
	// challenge (after verifying the grant and RG ownership) without leaking
	// any real token.
	HeaderAzureProbe = "X-Repose-Azure-Probe"
	// HeaderACRChallenge marks connproxy's synthetic 401 Bearer challenge for
	// *.azurecr.io GET /v2/ so guestd forwards the challenge instead of
	// treating it as a dead connector token.
	HeaderACRChallenge = "X-Repose-ACR-Challenge"
)

// AzureAudienceSpec describes one Entra ID data-plane token audience sealed
// alongside the ARM token in AzureSpec.Tokens (DECISIONS I-2344).
type AzureAudienceSpec struct {
	Key     string // map key in AzureSpec.Tokens ("storage", "acr", "openai", "keyvault", "logs")
	Scope   string // Entra v2.0 token scope ("https://.../.default")
	Product string // narrow Azure product that governs this data plane
}

// AzureDataPlaneAudiences lists the five supported Azure data-plane Entra
// audiences in stable order.
var AzureDataPlaneAudiences = []AzureAudienceSpec{
	{Key: "acr", Scope: "https://containerregistry.azure.net/.default", Product: "acr"},
	{Key: "keyvault", Scope: "https://vault.azure.net/.default", Product: "keyvault"},
	{Key: "logs", Scope: "https://api.loganalytics.io/.default", Product: "logs"},
	{Key: "openai", Scope: "https://cognitiveservices.azure.com/.default", Product: "openai"},
	{Key: "storage", Scope: "https://storage.azure.com/.default", Product: "storage"},
}

var azureAudienceByKey = func() map[string]AzureAudienceSpec {
	m := make(map[string]AzureAudienceSpec, len(AzureDataPlaneAudiences))
	for _, a := range AzureDataPlaneAudiences {
		m[a.Key] = a
	}
	return m
}()

var azureAudienceByProduct = func() map[string]AzureAudienceSpec {
	m := make(map[string]AzureAudienceSpec, len(AzureDataPlaneAudiences))
	for _, a := range AzureDataPlaneAudiences {
		m[a.Product] = a
	}
	return m
}()

// ValidAzureAudienceKey reports whether k is one of the allowlisted Azure
// data-plane audience keys.
func ValidAzureAudienceKey(k string) bool {
	_, ok := azureAudienceByKey[k]
	return ok
}

// AzureDataPlaneAudiencesForScope returns the data-plane Entra audiences an
// Azure grant needs sealed in its child: all five for presets (viewer, editor,
// or empty narrowScope), and only the audiences whose product appears in a
// narrow scope (DECISIONS I-2344).
func AzureDataPlaneAudiencesForScope(scope string) []AzureAudienceSpec {
	if scope == "" || scope == "viewer" || scope == "editor" {
		return append([]AzureAudienceSpec(nil), AzureDataPlaneAudiences...)
	}
	def := Lookup(KindAzure)
	if def == nil {
		return nil
	}
	needs, _, ok := def.Narrow(scope)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	var out []AzureAudienceSpec
	for _, n := range needs {
		if a, ok := azureAudienceByProduct[n.Product]; ok && !seen[a.Key] {
			seen[a.Key] = true
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// AzureDataPlaneTarget is a validated Azure hostname for guestd/connproxy.
type AzureDataPlaneTarget struct {
	Host          string // canonical lowercase hostname, no trailing dot
	IsARM         bool   // true for management.azure.com
	Product       string // "storage", "acr", "openai", "keyvault", "logs"
	AudienceKey   string // key in AzureSpec.Tokens
	ResourceLabel string // single DNS label before suffix; "" for api.loganalytics.io
}

// azureSingleLabelRe matches a single valid DNS label (no dots, no underscores,
// no ports, 1-63 lowercase ASCII letters/digits/hyphens, starting with alnum).
var (
	azureSingleLabelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	azureWorkspaceIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	// AzureKQLCrossRefRe matches KQL cross-workspace / cross-app / cross-cluster
	// functions that could reference data outside a granted resource group.
	AzureKQLCrossRefRe = regexp.MustCompile(`(?i)\b(workspace|app|adx|cluster)\s*\(`)
)

type azureSuffixRule struct {
	suffix      string
	product     string
	audienceKey string
}

var azureDataPlaneSuffixes = []azureSuffixRule{
	{suffix: ".blob.core.windows.net", product: "storage", audienceKey: "storage"},
	{suffix: ".queue.core.windows.net", product: "storage", audienceKey: "storage"},
	{suffix: ".table.core.windows.net", product: "storage", audienceKey: "storage"},
	{suffix: ".azurecr.io", product: "acr", audienceKey: "acr"},
	{suffix: ".openai.azure.com", product: "openai", audienceKey: "openai"},
	{suffix: ".cognitiveservices.azure.com", product: "openai", audienceKey: "openai"},
	{suffix: ".vault.azure.net", product: "keyvault", audienceKey: "keyvault"},
}

// ParseAzureHost validates an Azure hostname against the strict allowlist:
// management.azure.com (ARM), api.loganalytics.io, or <single-label>.<suffix>
// for the five allowlisted data-plane services. Rejects ports, IP literals,
// multi-label prefixes, and arbitrary hosts (DECISIONS I-2344).
func ParseAzureHost(host string) (AzureDataPlaneTarget, bool) {
	if host == "" || strings.ContainsAny(host, ":/\\ \t\r\n") {
		return AzureDataPlaneTarget{}, false
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "" || net.ParseIP(h) != nil {
		return AzureDataPlaneTarget{}, false
	}
	if h == "management.azure.com" {
		return AzureDataPlaneTarget{Host: h, IsARM: true}, true
	}
	if h == "api.loganalytics.io" {
		return AzureDataPlaneTarget{Host: h, Product: "logs", AudienceKey: "logs"}, true
	}
	for _, r := range azureDataPlaneSuffixes {
		if strings.HasSuffix(h, r.suffix) {
			label := strings.TrimSuffix(h, r.suffix)
			if !azureSingleLabelRe.MatchString(label) || strings.HasSuffix(label, "-") {
				return AzureDataPlaneTarget{}, false
			}
			return AzureDataPlaneTarget{
				Host:          h,
				Product:       r.product,
				AudienceKey:   r.audienceKey,
				ResourceLabel: label,
			}, true
		}
	}
	return AzureDataPlaneTarget{}, false
}

// AzureDataPlaneDecision is the result of evaluating a narrow Azure scope
// against a data-plane HTTP request.
type AzureDataPlaneDecision struct {
	Allowed     bool
	Reason      string
	Target      AzureDataPlaneTarget
	RequiredRGs []string // non-empty when RG ownership must be verified via ARM
	WorkspaceID string   // populated for api.loganalytics.io
	ReadOnly    bool     // true when only read access authorized this request (used for ACR scope capping)
}

// CheckAzureDataPlaneRequest enforces a sealed Azure grant's narrow scope
// policy on a data-plane request before connproxy injects the data-plane
// bearer token (DECISIONS I-2344). An empty scope represents a preset
// (viewer/editor), which still undergoes host, method, and path-smuggling checks.
func CheckAzureDataPlaneRequest(scope, host, method, sub, escapedSub, rawQuery string) AzureDataPlaneDecision {
	target, ok := ParseAzureHost(host)
	if !ok || target.IsARM {
		return AzureDataPlaneDecision{Reason: "Host is not an allowlisted Azure data-plane endpoint."}
	}
	m := strings.ToUpper(method)
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete:
	default:
		return AzureDataPlaneDecision{Target: target, Reason: "HTTP method " + m + " is not allowed."}
	}
	segs, ok := CheckAzurePath(sub, escapedSub, rawQuery)
	if !ok {
		return AzureDataPlaneDecision{Target: target, Reason: "Request path is not a valid Azure data-plane path."}
	}

	var wsID string
	if target.Product == "logs" {
		if len(segs) >= 3 && (strings.EqualFold(segs[0], "v1") || strings.EqualFold(segs[0], "beta")) &&
			strings.EqualFold(segs[1], "workspaces") && azureWorkspaceIDRe.MatchString(segs[2]) {
			wsID = segs[2]
		}
	}

	if scope == "" {
		return AzureDataPlaneDecision{
			Allowed:     true,
			Target:      target,
			WorkspaceID: wsID,
		}
	}

	def := Lookup(KindAzure)
	if def == nil {
		return AzureDataPlaneDecision{Target: target, Reason: "Azure connector is not registered."}
	}
	needs, _, ok := def.Narrow(scope)
	if !ok || len(needs) == 0 {
		return AzureDataPlaneDecision{Target: target, Reason: "Grant scope is not a valid narrow Azure scope."}
	}

	// Product-specific path rules that apply even before matching needs.
	isReadMethod := m == http.MethodGet || m == http.MethodHead
	switch target.Product {
	case "keyvault":
		// Permanent purge of soft-deleted secrets, keys, or certificates is
		// ALWAYS denied on narrow grants (read and edit).
		if m == http.MethodDelete && len(segs) >= 1 && isKeyVaultDeletedCollection(segs[0]) {
			return AzureDataPlaneDecision{Target: target, Reason: "Purging deleted Key Vault items is not allowed on narrow Azure grants."}
		}
	case "logs":
		// Restrict Log Analytics data-plane requests on narrow grants to a
		// single named workspace path (never cross-workspace POST /v1/query).
		if wsID == "" {
			return AzureDataPlaneDecision{Target: target, Reason: "Log Analytics requests on narrow grants must target /v1/workspaces/{workspaceId}/..."}
		}
	}

	var (
		matchedRead bool
		matchedEdit bool
		unscoped    bool
		rgs         []string
		rgSeen      = map[string]bool{}
	)

	for _, n := range needs {
		if n.Product != target.Product {
			continue
		}
		if !azureDataPlaneNeedAllows(target.Product, n.Access, m, isReadMethod, segs) {
			continue
		}
		if n.Access == "edit" {
			matchedEdit = true
		} else {
			matchedRead = true
		}
		if n.Resource == "" {
			unscoped = true
		} else {
			rg := strings.ToLower(n.Resource)
			if !rgSeen[rg] {
				rgSeen[rg] = true
				rgs = append(rgs, rg)
			}
		}
	}

	if !matchedRead && !matchedEdit {
		return AzureDataPlaneDecision{
			Target:      target,
			WorkspaceID: wsID,
			Reason:      azureDataPlaneDenyReason(target.Product, m, segs),
		}
	}

	if unscoped {
		rgs = nil
	} else {
		sort.Strings(rgs)
	}
	if target.Product == "logs" && len(rgs) > 0 && rawQuery != "" {
		qvals, err := url.ParseQuery(rawQuery)
		if err != nil {
			return AzureDataPlaneDecision{
				Target:      target,
				WorkspaceID: wsID,
				Reason:      "Malformed query string on resource-group-scoped Log Analytics grant.",
			}
		}
		for k, vs := range qvals {
			if strings.EqualFold(k, "workspaces") {
				return AzureDataPlaneDecision{
					Target:      target,
					WorkspaceID: wsID,
					Reason:      "Cross-workspace query parameters are not allowed on resource-group-scoped Log Analytics grants.",
				}
			}
			if strings.EqualFold(k, "query") {
				for _, q := range vs {
					if AzureKQLCrossRefRe.MatchString(q) {
						return AzureDataPlaneDecision{
							Target:      target,
							WorkspaceID: wsID,
							Reason:      "Cross-workspace KQL queries (workspace/app/adx/cluster) are not allowed on resource-group-scoped Log Analytics grants.",
						}
					}
				}
			}
		}
	}
	return AzureDataPlaneDecision{
		Allowed:     true,
		Target:      target,
		RequiredRGs: rgs,
		WorkspaceID: wsID,
		ReadOnly:    !matchedEdit,
	}
}

func azureDataPlaneNeedAllows(product, access, method string, isReadMethod bool, segs []string) bool {
	switch product {
	case "storage":
		if access == "edit" {
			return true
		}
		return isReadMethod

	case "acr":
		if access == "edit" {
			return true
		}
		if isReadMethod {
			return true
		}
		// Synthetic OAuth exchange/token endpoints handled proxy-side for az acr
		// and OCI clients (connproxy enforces read-only scopes on /oauth2/token).
		if method == http.MethodPost && len(segs) == 2 && strings.EqualFold(segs[0], "oauth2") &&
			(strings.EqualFold(segs[1], "exchange") || strings.EqualFold(segs[1], "token")) {
			return true
		}
		return false

	case "openai":
		if access == "edit" {
			return true
		}
		return isReadMethod

	case "keyvault":
		if access == "edit" {
			return true
		}
		// keyvault:read allows ONLY metadata listings:
		//   GET /secrets, GET /keys, GET /certificates
		//   GET /secrets/{name}/versions, GET /keys/{name}/versions, GET /certificates/{name}/versions
		// It explicitly denies GET /secrets/{name} and GET /secrets/{name}/{version}.
		if !isReadMethod {
			return false
		}
		if len(segs) == 1 && isKeyVaultItemCollection(segs[0]) {
			return true
		}
		if len(segs) == 3 && isKeyVaultItemCollection(segs[0]) && strings.EqualFold(segs[2], "versions") {
			return true
		}
		return false

	case "logs":
		if access == "edit" {
			return true
		}
		if isReadMethod {
			return true
		}
		// Read-only KQL query: POST /v1/workspaces/{id}/query
		if method == http.MethodPost && len(segs) == 4 && strings.EqualFold(segs[3], "query") {
			return true
		}
		return false
	}
	return false
}

func isKeyVaultItemCollection(seg string) bool {
	return strings.EqualFold(seg, "secrets") ||
		strings.EqualFold(seg, "keys") ||
		strings.EqualFold(seg, "certificates")
}

func isKeyVaultDeletedCollection(seg string) bool {
	return strings.EqualFold(seg, "deletedsecrets") ||
		strings.EqualFold(seg, "deletedkeys") ||
		strings.EqualFold(seg, "deletedcertificates")
}

func azureDataPlaneDenyReason(product, method string, segs []string) string {
	if product == "keyvault" && (method == http.MethodGet || method == http.MethodHead) &&
		len(segs) >= 2 && strings.EqualFold(segs[0], "secrets") {
		return "Reading Key Vault secret values requires keyvault:edit."
	}
	if product == "openai" && method == http.MethodPost {
		return "Azure OpenAI inference and write requests require openai:edit."
	}
	return "Grant scope does not allow " + method + " on Azure " + product + " data plane."
}
