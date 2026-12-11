package connectors

import (
	"regexp"
	"strings"
)

var (
	githubRepoRe = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	githubSlugRe = regexp.MustCompile(`[^a-z0-9]+`)
)

// SuggestGitHubName picks the default name for a new GitHub connector:
// "github" for the first one, "github-<account>" for additional orgs or
// accounts (e.g. "github-teksafari"), falling back to SuggestName.
func SuggestGitHubName(account string, taken []string) string {
	used := make(map[string]bool, len(taken))
	for _, t := range taken {
		used[t] = true
	}
	if !used[string(KindGitHub)] {
		return string(KindGitHub)
	}
	slug := strings.Trim(githubSlugRe.ReplaceAllString(strings.ToLower(account), "-"), "-")
	if slug != "" {
		cand := "github-" + slug
		if len(cand) > 32 {
			cand = strings.TrimRight(cand[:32], "-")
		}
		if ValidName(cand) && !used[cand] {
			return cand
		}
	}
	return SuggestName(KindGitHub, taken)
}

func githubNarrowBase(needs []Need) string {
	for _, n := range needs {
		if n.Access == "edit" {
			return "editor"
		}
	}
	return "viewer"
}

// GitHub: repose's GitHub App acting as the user who connected it
// (proposal §11.4, DECISIONS I-1856, I-1874): the api keeps that user's
// token and refresh token sealed and makes a child per grant, narrowed to
// the grant's repositories and the scope's permissions. The agent sees
// MCP server `github`, the shim, which guestd sends to GitHub's remote MCP
// server with the child from the connector's file. git reaches the
// grant's repositories through `repose-mcp git-credential`, and in the
// account's App mode gh uses the same child through a hosts.yml link
// (I-1872); outside App mode no GitHub grant is made. No GH_TOKEN (I-1860):
// an hourly-changing token would outrun the 16 values the env file keeps.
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
			{Name: "accounts", Label: "Accounts", Kind: "text"},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "Read code, issues and pull requests"},
			{Name: "editor", Description: "Push code, and open and change issues and pull requests"},
		},
		Products: map[string]NarrowProduct{
			"repo": {
				Resource:       "owner/repo",
				ResourceRe:     githubRepoRe,
				ResourceNeeded: true,
				Fold:           true,
			},
			"actions": {
				Resource:       "owner/repo",
				ResourceRe:     githubRepoRe,
				ResourceNeeded: true,
				Fold:           true,
			},
		},
		NarrowBase: githubNarrowBase,
		Inject:     Inject{Header: "Authorization", Format: "Bearer %s"},
		MCPURL:     GitHubMCPURL,
		Steps: []string{
			"Install the repose app on your GitHub account or organisation, and pick the repositories.",
			"An organisation on Copilot Business or Enterprise must allow MCP servers in Copilot.",
		},
	})
}

// GitHubAskFile, in a GitHub delivery in App mode with no grant, is the
// line git's credential helper prints: git's own failure says nothing an
// agent can act on (DECISIONS I-1910).
const GitHubAskFile = "ask"

// GitHubMCPURL is GitHub's remote MCP server.
const GitHubMCPURL = "https://api.githubcopilot.com/mcp/"

// GitHubPermissions are the installation-token permissions each scope asks
// for (POST /app/installations/{id}/access_tokens). The App's own
// registration must hold at least the editor set (proposal §17 item 12).
var GitHubPermissions = map[string]map[string]string{
	"viewer": {"contents": "read", "metadata": "read", "issues": "read", "pull_requests": "read", "actions": "read"},
	"editor": {"contents": "write", "metadata": "read", "issues": "write", "pull_requests": "write", "actions": "read", "workflows": "write"},
}

// GitHubScopeBase returns the preset ("viewer" or "editor") that a GitHub
// preset or narrow scope rides on, or "" for an unknown scope.
func GitHubScopeBase(scope string) string {
	if _, ok := GitHubPermissions[scope]; ok {
		return scope
	}
	if d := Lookup(KindGitHub); d != nil {
		return d.NarrowBaseOf(scope)
	}
	return ""
}

// GitHubPermissionsFor returns the GitHub installation-token permissions
// map for a preset or narrow GitHub scope (DECISIONS I-2091). Presets and
// repo:* scopes keep actions at read so installations that have not
// approved Actions write keep working; actions:edit:<owner/repo> opts into
// actions: write.
func GitHubPermissionsFor(scope string) map[string]string {
	if base, ok := GitHubPermissions[scope]; ok {
		return clonePerms(base)
	}
	d := Lookup(KindGitHub)
	if d == nil {
		return nil
	}
	needs, _, ok := d.Narrow(scope)
	if !ok {
		return nil
	}
	var hasRepoRead, hasRepoEdit, hasActionsEdit bool
	for _, n := range needs {
		switch n.Product {
		case "repo":
			if n.Access == "edit" {
				hasRepoEdit = true
			} else {
				hasRepoRead = true
			}
		case "actions":
			if n.Access == "edit" {
				hasActionsEdit = true
			}
		}
	}
	var perms map[string]string
	switch {
	case hasRepoEdit:
		perms = clonePerms(GitHubPermissions["editor"])
	case hasRepoRead:
		perms = clonePerms(GitHubPermissions["viewer"])
	default:
		perms = map[string]string{"metadata": "read", "actions": "read"}
	}
	if hasActionsEdit {
		perms["actions"] = "write"
	}
	return perms
}

func clonePerms(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// GitHubRepositoriesFile is the file a GitHub delivery carries with the
// repositories its grant reaches, one owner/repo per line; the git helper
// answers only for those.
const GitHubRepositoriesFile = "repositories"

// GitHubRepoTokensFile is written alongside repositories when a single
// unified GitHub grant spans multiple GitHub accounts/organisations (each
// requiring its own /token/scoped target): a JSON map of lowercase
// "owner/repo" to that target's scoped token.
const GitHubRepoTokensFile = "repo-tokens.json"

// GitHubGhUserFile is the file the one GitHub delivery gh should use
// carries in App mode, with the GitHub login (DECISIONS I-1872): guestd
// writes gh's hosts.yml from it and the `token` file, and links dev's
// ~/.config/gh/hosts.yml to it.
const GitHubGhUserFile = "gh-user"

// MaxGitHubRepositories caps the repositories a token is minted for:
// GitHub's limit on repository_ids.
const MaxGitHubRepositories = 500
