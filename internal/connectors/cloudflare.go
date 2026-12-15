package connectors

import (
	"fmt"
	"regexp"
	"strings"
)

// Cloudflare: account API tokens minted per grant on the connector proxy
// from a sealed parent that may create tokens (proposal §11.5, DECISIONS
// I-1856), relayed sealed as Grafana's are (DECISIONS I-1886): the minted
// token stays in the proxy, so no Cloudflare token is ever on the
// machine. The agent sees MCP server `cloudflare`, the shim, relaying
// through the proxy to Cloudflare's own MCP server (RelayOrigin sends its
// one path to that host); scripts reach the API at
// http://127.0.0.1:9228/<name>/client/v4/..., and wrangler takes the same
// base from CLOUDFLARE_API_BASE_URL with the placeholder token, which
// guestd strips. The child is minted for the grant's whole life.
func init() {
	register(&Definition{
		Kind:         KindCloudflare,
		Title:        "Cloudflare",
		Method:       MethodMint,
		Transport:    TransportRelay,
		Relayed:      true,
		HasParent:    true,
		Upstream:     CloudflareAPI,
		ParentInputs: []string{"account_id"},
		Inputs: []Input{
			{Name: "account_id", Label: "Account id", Required: true, Kind: "id", Clean: cloudflareAccount},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "Read Workers, Pages, KV, D1, R2 and DNS"},
			{Name: "editor", Description: "Deploy Workers and Pages, and change KV, D1, R2 and DNS"},
		},
		// Narrower than a preset: one product, read or edit, and DNS on
		// named zones (DECISIONS I-1912).
		Products: cloudflareProducts,
		Inject:   Inject{Header: "Authorization", Format: "Bearer %s"},
		// Listing permission groups needs the token-creating permission
		// the parent must have, so this proves the account id and the
		// token together.
		Checks: []Check{{Method: "GET", Path: "/client/v4/accounts/{input:account_id}/tokens/permission_groups"}},
		MCPURL: CloudflareMCPURL,
		Env: []EnvVar{
			{Name: "CLOUDFLARE_API_BASE_URL", Value: fmt.Sprintf("http://127.0.0.1:%d/{name}/client/v4", GuestPort)},
			{Name: "CLOUDFLARE_API_TOKEN", Value: Placeholder},
			{Name: "CLOUDFLARE_ACCOUNT_ID", Value: "{input:account_id}"},
		},
		Warning: "This token never enters a machine.",
		Steps: []string{
			"In Cloudflare, Manage Account, Account API Tokens: create a token with Account API Tokens Edit and no IP filter.",
		},
	})
}

// CloudflareAPI is the origin a Cloudflare parent is sealed with.
const CloudflareAPI = "https://api.cloudflare.com"

// CloudflareMCPOrigin is the host of Cloudflare's own MCP server (the
// Code Mode API server), which takes the same API token as Bearer.
const CloudflareMCPOrigin = "https://mcp.cloudflare.com"

// cloudflareMCPPath is the MCP server's path on CloudflareMCPOrigin.
const cloudflareMCPPath = "/mcp"

// CloudflareMCPURL is Cloudflare's own MCP server.
const CloudflareMCPURL = CloudflareMCPOrigin + cloudflareMCPPath

// RelayOrigin is where the proxy sends a relayed request for path sub of
// a child sealed with upstream. Cloudflare's MCP server is on its own
// host beside its API, so that one path goes there (DECISIONS I-1886);
// both hosts are fixed here, and the guest names only the path. Every
// other request goes to upstream.
func RelayOrigin(upstream, sub string) string {
	if upstream == CloudflareAPI && (sub == cloudflareMCPPath || strings.HasPrefix(sub, cloudflareMCPPath+"/")) {
		return CloudflareMCPOrigin
	}
	return upstream
}

// CloudflarePermission is one permission a scope's child gets: the
// permission group names Cloudflare may list it under (the dashboard's
// "Edit" and the API's "Write" differ; the first that the account's
// permission groups list is used) and whether it applies to the account
// or to every zone in it.
type CloudflarePermission struct {
	Names []string
	Zone  bool
	// Optional: minted without it when the account lists none of Names.
	Optional bool
}

// cfPerm builds a permission whose dashboard and API names may differ.
func cfPerm(zone bool, names ...string) CloudflarePermission {
	return CloudflarePermission{Names: names, Zone: zone}
}

// cloudflareAccountRead lets the MCP server find the account an account
// token belongs to; its README calls it "Account Resources : Read". It is
// not in Cloudflare's permissions reference, so a token is minted without
// it when the account does not list it; it is never stood in for by
// "Account Settings Read", which also reads the account's members and
// their emails (critic cr-cn-more P3-7). Without it the agent passes the
// account id, which CLOUDFLARE_ACCOUNT_ID carries.
var cloudflareAccountRead = CloudflarePermission{Names: []string{"Account Resources Read"}, Optional: true}

// CloudflarePolicies are each scope's permissions. Never an IP condition:
// Cloudflare's MCP server refuses IP-filtered tokens.
var CloudflarePolicies = map[string][]CloudflarePermission{
	"viewer": {
		cloudflareAccountRead,
		cfPerm(false, "Workers Scripts Read"),
		cfPerm(false, "Cloudflare Pages Read", "Pages Read"),
		cfPerm(false, "Workers KV Storage Read"),
		cfPerm(false, "D1 Read"),
		cfPerm(false, "Workers R2 Storage Read"),
		cfPerm(true, "DNS Read"),
	},
	"editor": {
		cloudflareAccountRead,
		cfPerm(false, "Workers Scripts Write", "Workers Scripts Edit"),
		cfPerm(false, "Pages Write", "Cloudflare Pages Edit"),
		cfPerm(false, "Workers KV Storage Write", "Workers KV Storage Edit"),
		cfPerm(false, "D1 Write", "D1 Edit"),
		cfPerm(false, "Workers R2 Storage Write", "Workers R2 Storage Edit"),
		cfPerm(true, "DNS Write", "DNS Edit"),
	},
}

// cloudflareProducts are what a narrow Cloudflare scope names (DECISIONS
// I-1912). A Cloudflare token reaches a whole account for all of them but
// DNS, which a token may hold on named zones, so only dns takes a
// resource: dns:edit:example.com. Data stores (kv, d1, r2) are marked
// SensitiveRead so --auto-read never auto-approves reading stored values or
// objects (DECISIONS I-2344).
var cloudflareProducts = map[string]NarrowProduct{
	"workers": {},
	"pages":   {},
	"kv":      {SensitiveRead: true},
	"d1":      {SensitiveRead: true},
	"r2":      {SensitiveRead: true},
	"dns":     {Resource: "zone", ResourceRe: zoneRe, Fold: true},
}

// CloudflareProductPerms are each product's read and edit permissions;
// an edit part gets both.
var CloudflareProductPerms = map[string][2]CloudflarePermission{
	"workers": {cfPerm(false, "Workers Scripts Read"), cfPerm(false, "Workers Scripts Write", "Workers Scripts Edit")},
	"pages":   {cfPerm(false, "Cloudflare Pages Read", "Pages Read"), cfPerm(false, "Pages Write", "Cloudflare Pages Edit")},
	"kv":      {cfPerm(false, "Workers KV Storage Read"), cfPerm(false, "Workers KV Storage Write", "Workers KV Storage Edit")},
	"d1":      {cfPerm(false, "D1 Read"), cfPerm(false, "D1 Write", "D1 Edit")},
	"r2":      {cfPerm(false, "Workers R2 Storage Read"), cfPerm(false, "Workers R2 Storage Write", "Workers R2 Storage Edit")},
	"dns":     {cfPerm(true, "DNS Read"), cfPerm(true, "DNS Write", "DNS Edit")},
}

// CloudflareAccountRead is the permission every Cloudflare token carries.
var CloudflareAccountRead = cloudflareAccountRead

var cfAccountRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func cloudflareAccount(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if !cfAccountRe.MatchString(v) {
		return "", &ErrInput{Message: "The account id is 32 letters and digits, as the dashboard shows it under Account details."}
	}
	return v, nil
}
