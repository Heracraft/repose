package connectors

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
)

// GitHub grants are relayed (DECISIONS I-1982): the api mints the grant's
// scoped user tokens, one per GitHub account or organisation the grant
// reaches, and the connector proxy seals them into one child bound to the
// machine. The machine holds the sealed child and the names of the owners
// it covers, never a token. guestd answers git, gh and the MCP server on
// 127.0.0.1:9228 and relays each request over vsock with the child, the
// GitHub host it is for and the owner it is about; the proxy picks that
// owner's token, adds it, and sends the request to the one host, which is
// fixed in code (GitHubRelayHost).

// GitHubTarget is one owner's scoped token inside a sealed GitHub child.
type GitHubTarget struct {
	Owner string `json:"owner"` // lower case
	Token string `json:"token"`
}

// GitHubSpec is what a GitHub child carries: the first target is the one
// a request that names no owner (or an owner it does not cover) uses. It
// exists only inside a sealed box.
type GitHubSpec struct {
	Targets []GitHubTarget `json:"targets"`
}

// MaxGitHubTargets bounds the owners one child carries; with tokens of
// about 40 bytes, 32 fit well inside MaxPayloadBytes.
const MaxGitHubTargets = 32

// HeaderGitHubHost names the GitHub host a relayed request is for
// (github.com, api.github.com or uploads.github.com). Absent, the request
// goes to GitHub's MCP server, the child's sealed upstream.
const HeaderGitHubHost = "Repose-GitHub-Host"

// HeaderGitHubOwner names the owner a relayed request is about, so the
// proxy picks that owner's token. Absent or unknown, the first target's.
const HeaderGitHubOwner = "Repose-GitHub-Owner"

// GitHubOwnersFile is the file a relayed GitHub delivery carries: the
// owners its child covers, one lower-case login a line, the first the
// primary. It holds no secret; guestd routes by it.
const GitHubOwnersFile = "github-owners"

// GitHubMCPOrigin is the sealed upstream of a GitHub child: GitHub's
// remote MCP server.
const GitHubMCPOrigin = "https://api.githubcopilot.com"

// GitHubPlaceholderToken is what gh's hosts.yml holds on a machine whose
// GitHub grant is relayed: a word, not a credential. guestd drops it
// with every other Authorization before a request leaves.
const GitHubPlaceholderToken = "repose-connector"

// GitHubMaxPushBody caps a relayed request body to github.com (a git
// push's pack): GitHub's own limit for a push. Other relayed bodies keep
// the 10 MiB cap.
const GitHubMaxPushBody = 2 << 30

// githubRelayHosts are the hosts a GitHub child may reach besides its MCP
// server: git over HTTPS, the REST and GraphQL API, and release uploads.
var githubRelayHosts = map[string]bool{"github.com": true, "api.github.com": true, "uploads.github.com": true}

// GitHubRelayHost reports whether host is a GitHub host the proxy relays
// to with a GitHub child.
func GitHubRelayHost(host string) bool { return githubRelayHosts[strings.ToLower(host)] }

// GitHubRelayHosts lists them, for guestd's loopback proxy.
func GitHubRelayHosts() []string {
	return []string{"github.com", "api.github.com", "uploads.github.com"}
}

var githubOwnerRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidGitHubOwner reports whether s is a lower-case GitHub login.
func ValidGitHubOwner(s string) bool { return len(s) <= 39 && githubOwnerRe.MatchString(s) }

// Check refuses a spec the proxy would not seal: no target, too many, an
// owner that is not a lower-case login or appears twice, or a token that
// is empty or has a line break or a space.
func (s *GitHubSpec) Check() error {
	if s == nil || len(s.Targets) == 0 || len(s.Targets) > MaxGitHubTargets {
		return errors.New("github spec needs 1 to 32 targets")
	}
	seen := map[string]bool{}
	for _, t := range s.Targets {
		if !ValidGitHubOwner(t.Owner) || seen[t.Owner] {
			return errors.New("github spec owner is not a lower-case login or appears twice")
		}
		seen[t.Owner] = true
		if t.Token == "" || strings.ContainsAny(t.Token, " \t\r\n\x00") {
			return errors.New("github spec token is empty or not one word")
		}
	}
	return nil
}

// TokenFor is owner's token, or the first target's when the spec does not
// cover owner.
func (s *GitHubSpec) TokenFor(owner string) string {
	owner = strings.ToLower(strings.TrimSpace(owner))
	for _, t := range s.Targets {
		if t.Owner == owner {
			return t.Token
		}
	}
	return s.Targets[0].Token
}

// GitHubAuthorization is the Authorization value for token at host: git
// over HTTPS at github.com takes Basic with the x-access-token user, as
// gh's own credential helper answers; the API and the MCP server take
// Bearer.
func GitHubAuthorization(host, token string) string {
	if strings.EqualFold(host, "github.com") {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	}
	return "Bearer " + token
}

// GitHubOwnerOfGitPath is the owner of a git-over-HTTPS path at
// github.com ("/Owner/repo.git/info/refs"), lower case, or "".
func GitHubOwnerOfGitPath(path string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segs) < 2 || segs[0] == "" {
		return ""
	}
	o := strings.ToLower(segs[0])
	if !ValidGitHubOwner(o) {
		return ""
	}
	return o
}

// GitHubRepoOfGitPath is owner/repo from a git-over-HTTPS path at
// github.com ("/Owner/repo.git/info/refs"), or "".
func GitHubRepoOfGitPath(path string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segs) < 2 || segs[0] == "" || segs[1] == "" {
		return ""
	}
	repo := strings.TrimSuffix(segs[1], ".git")
	full := segs[0] + "/" + repo
	if !ValidGitHubRepo(full) {
		return ""
	}
	return full
}
