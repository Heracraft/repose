package connectors

// GitHub: installation tokens of repose's GitHub App, minted in the api
// with the App's own key (proposal §11.4, DECISIONS I-1856), used
// directly from the guest. The agent sees MCP server `github`, the shim,
// which guestd sends to GitHub's remote MCP server with the current
// installation token from the connector's file. git reaches the
// installation's repositories through `repose-mcp git-credential`, and
// falls through to the user's own `gh` login for every other repository.
// No GH_TOKEN (DECISIONS I-1860): it would hide the carried login, and an
// hourly token would outrun the 16 values the env file keeps.
func init() {
	register(&Definition{
		Kind:      KindGitHub,
		Title:     "GitHub",
		Method:    MethodMint,
		Transport: TransportDirect,
		SetupOnly: true,
		Inputs: []Input{
			// Set by the App's setup callback, not typed.
			{Name: "installation_id", Label: "Installation", Required: true, Kind: "id", Clean: digits("The installation id")},
			{Name: "account", Label: "Account", Kind: "text"},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "Read code, issues and pull requests"},
			{Name: "editor", Description: "Push code, and open and change issues and pull requests"},
		},
		Inject: Inject{Header: "Authorization", Format: "Bearer %s"},
		MCPURL: GitHubMCPURL,
		Steps: []string{
			"Install the repose app on your GitHub account or organisation and pick the repositories agents may reach.",
			"An organisation on Copilot Business or Enterprise must allow MCP servers in Copilot.",
		},
	})
}

// GitHubMCPURL is GitHub's remote MCP server.
const GitHubMCPURL = "https://api.githubcopilot.com/mcp/"

// GitHubPermissions are the installation-token permissions each scope asks
// for (POST /app/installations/{id}/access_tokens). The App's own
// registration must hold at least the editor set (proposal §17 item 12).
var GitHubPermissions = map[string]map[string]string{
	"viewer": {"contents": "read", "metadata": "read", "issues": "read", "pull_requests": "read", "actions": "read"},
	"editor": {"contents": "write", "metadata": "read", "issues": "write", "pull_requests": "write", "actions": "read"},
}

// GitHubRepositoriesFile is the file a GitHub delivery carries with the
// repositories the token reaches, one owner/repo per line; the git helper
// answers only for those.
const GitHubRepositoriesFile = "repositories"

// MaxGitHubRepositories caps the list a grant carries (10 pages of 100).
const MaxGitHubRepositories = 1000
