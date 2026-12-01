package connectors

// Coolify: a static API token, relayed sealed (proposal §11.1). The agent
// sees MCP server `coolify`, the shim relaying to Coolify's own MCP server
// at https://<your Coolify>/mcp through the proxy; scripts reach REST at
// http://127.0.0.1:9228/<name>/api/v1/... No env, no plaintext in the
// guest.
func init() {
	register(&Definition{
		Kind:      KindCoolify,
		Title:     "Coolify",
		Method:    MethodRelay,
		Transport: TransportRelay,
		Relayed:   true,
		HasParent: true,
		Inputs: []Input{
			{Name: "url", Label: "Coolify address", Required: true, Kind: "url"},
		},
		// The token's own permissions are the scope. An owner who wants a
		// read-only and a deploy grant connects two tokens as two
		// connectors.
		Scopes:  []Scope{{Name: "full", Description: "Everything the token you pasted allows"}},
		Inject:  Inject{Header: "Authorization", Format: "Bearer %s"},
		Checks:  []Check{{Method: "GET", Path: "/api/v1/teams/current"}},
		MCPPath: "/mcp",
		// REST for scripts, and for agents when Coolify's MCP is off: the
		// relay's base on the machine; the sealed token goes on at the
		// proxy, so env holds no credential (owner ruling 2026-11-30).
		Env:     []EnvVar{{Name: "COOLIFY_URL", Value: "http://127.0.0.1:9228/{name}"}},
		Warning: "A token with write permission can deploy host bind mounts.",
		Steps: []string{
			"In Coolify, under Settings, Advanced, turn on API access and \"API and MCP\".",
			"Check that MCP is on for your team.",
			"Under Keys & Tokens, API Tokens, make a token with the permissions agents should have.",
			"Paste the address and the token here.",
		},
	})
}
