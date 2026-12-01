package connectors

// Grafana: service account tokens minted per grant on the proxy from a
// sealed parent, relayed sealed (proposal §11.2). The shim starts the
// pinned mcp-grafana in the guest pointed at http://127.0.0.1:9228/<name>,
// with the placeholder token, which the proxy strips; every Grafana call
// goes through the proxy, which injects the minted child.
func init() {
	register(&Definition{
		Kind:      KindGrafana,
		Title:     "Grafana",
		Method:    MethodMint,
		Transport: TransportLocal,
		Relayed:   true,
		HasParent: true,
		Inputs: []Input{
			{Name: "url", Label: "Grafana address", Required: true, Kind: "url"},
			{Name: "viewer_service_account_id", Label: "Viewer service account id", Kind: "id", Scope: "viewer", Auto: true, Clean: digits("The viewer service account id")},
			{Name: "editor_service_account_id", Label: "Editor service account id", Kind: "id", Scope: "editor", Auto: true, Clean: digits("The editor service account id")},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "Read dashboards, alerts and data sources"},
			{Name: "editor", Description: "Read and change dashboards and alerts"},
		},
		Inject: Inject{Header: "Authorization", Format: "Bearer %s"},
		// The parent can list service accounts (it must create tokens on
		// them), so this proves both the address and the token.
		Checks: []Check{
			{Method: "GET", Path: "/api/serviceaccounts/search?perpage=1"},
			// The token must make tokens, and service accounts when repose
			// makes its own; a lesser token would connect and fail at the
			// first grant (I-1878).
			{Method: "GET", Path: "/api/access-control/user/permissions",
				Need: []string{"serviceaccounts:write"}, NeedAuto: []string{"serviceaccounts:create"}},
		},
		Local: &Local{
			// Pinned by slice C's measurement (F19, 2026-11-30): 2.2.0
			// (2026-11-02) takes an http:// GRAFANA_URL with a path and
			// sends the placeholder as "Bearer repose-connector". Usage
			// statistics off: a tenant's machine reports nothing.
			Command: "uvx",
			Args:    []string{"mcp-grafana==2.2.0", "-t", "stdio"},
			Env: []EnvVar{
				{Name: "GRAFANA_URL", Value: "http://127.0.0.1:9228/{name}"},
				{Name: "GRAFANA_SERVICE_ACCOUNT_TOKEN", Value: Placeholder},
				{Name: "GRAFANA_USAGE_STATS", Value: "disabled"},
			},
		},
		// Left empty, the service account ids are repose's own accounts,
		// repose-viewer and repose-editor, which the proxy makes with the
		// parent token on the first grant of each scope (DECISIONS I-1878).
		Steps: []string{
			"In Grafana, Administration, Service accounts: make one with the Admin role and add a token to it.",
		},
	})
}
