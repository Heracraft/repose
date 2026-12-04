package connectors

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// RepoRef is one repository a GitHub connector's installation reaches,
// and whether the connecting user may push to it.
type RepoRef struct {
	Name string `json:"name"` // owner/repo, as GitHub spells it
	Push bool   `json:"push"`
}

// GitHubRemoteRepo is the owner/repo of a project's remote when it is on
// GitHub (projects store github.com/owner/repo), or "".
func GitHubRemoteRepo(remote string) string {
	r, ok := strings.CutPrefix(remote, "github.com/")
	if !ok || strings.Count(r, "/") != 1 || strings.HasPrefix(r, "/") || strings.HasSuffix(r, "/") {
		return ""
	}
	return r
}

// GitHubReach is what a GitHub grant of scope reaches for a project whose
// remote is remote (DECISIONS I-1882): the project's own repository when
// it is on GitHub, named as the installation spells it, and reached says
// whether the installation has it; with no GitHub remote, every
// repository the scope can use, counted. An editor grant uses only the
// repositories the user may push to.
func GitHubReach(remote, scope string, repos []RepoRef) (repo string, reached bool, count int) {
	if want := GitHubRemoteRepo(remote); want != "" {
		for _, r := range repos {
			if strings.EqualFold(r.Name, want) && (scope != "editor" || r.Push) {
				return r.Name, true, 1
			}
		}
		return want, false, 0
	}
	for _, r := range repos {
		if scope != "editor" || r.Push {
			count++
		}
	}
	return "", false, count
}

// ShortRepo is a repository's name in a sentence: without its owner when
// the connector's account owns it, and cut in the middle past 32
// characters, so a long name keeps its start and end.
func ShortRepo(name, account string) string {
	if owner, repo, ok := strings.Cut(name, "/"); ok && account != "" && strings.EqualFold(owner, account) {
		name = repo
	}
	const most = 32
	if utf8.RuneCountInString(name) <= most {
		return name
	}
	r := []rune(name)
	return string(r[:20]) + "…" + string(r[len(r)-11:])
}

// GitHubReachText is the few words a grant's question uses for what it
// reaches: the short repository name, or "all N repositories".
func GitHubReachText(repo string, count int, account string) string {
	if repo != "" {
		return ShortRepo(repo, account)
	}
	if count == 1 {
		return "1 repository"
	}
	return "all " + strconv.Itoa(count) + " repositories"
}
