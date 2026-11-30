package connectors

import (
	"regexp"
	"strings"
)

// Cloudflare: account API tokens minted per grant on the connector proxy
// from a sealed parent that may create tokens (proposal §11.5, DECISIONS
// I-1856), used directly from the guest. The agent sees MCP server
// `cloudflare`, the shim, which guestd sends to Cloudflare's own MCP
// server with the child token; wrangler reads CLOUDFLARE_API_TOKEN and
// CLOUDFLARE_ACCOUNT_ID. The child is minted for the grant's whole life,
// so its env value changes once per grant (DECISIONS I-1860). No sealed
// copy: the guest holds the plaintext for wrangler anyway (F17).
func init() {
	register(&Definition{
		Kind:         KindCloudflare,
		Title:        "Cloudflare",
		Method:       MethodMint,
		Transport:    TransportDirect,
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
		Inject: Inject{Header: "Authorization", Format: "Bearer %s"},
		// Listing permission groups needs the token-creating permission
		// the parent must have, so this proves the account id and the
		// token together.
		Checks: []Check{{Method: "GET", Path: "/client/v4/accounts/{input:account_id}/tokens/permission_groups"}},
		MCPURL: CloudflareMCPURL,
		Env: []EnvVar{
			{Name: "CLOUDFLARE_API_TOKEN", Value: "{token}"},
			{Name: "CLOUDFLARE_ACCOUNT_ID", Value: "{input:account_id}"},
		},
		Warning: "The token needs Account API Tokens Edit, which lets it make tokens with any permission in the account. Repose keeps it sealed, makes a token with the grant's scope from it for each grant, and deletes that token when the grant ends.",
		Steps: []string{
			"In the Cloudflare dashboard, under Manage Account, Account API Tokens, create a token with the Account API Tokens Edit permission and no client IP filter.",
			"Paste your account id and that token here.",
		},
	})
}

// CloudflareAPI is the origin a Cloudflare parent is sealed with.
const CloudflareAPI = "https://api.cloudflare.com"

// CloudflareMCPURL is Cloudflare's own MCP server (the Code Mode API
// server), which takes an API token as Bearer.
const CloudflareMCPURL = "https://mcp.cloudflare.com/mcp"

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

var cfAccountRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func cloudflareAccount(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if !cfAccountRe.MatchString(v) {
		return "", &ErrInput{Message: "The account id is 32 letters and digits, as the dashboard shows it under Account details."}
	}
	return v, nil
}
