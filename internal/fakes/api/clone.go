package api

import (
	"sort"
	"strings"

	"github.com/heracraft/repose/internal/checkoutname"
	cn "github.com/heracraft/repose/internal/connectors"
)

// POST /projects' clone (DECISIONS I-1968), refused as the api refuses
// it: a remote that is not a GitHub repository is invalid with reason
// clone; in App mode the automatic grant must be on and a connector with
// no project list must reach the repository. Sizes are not modelled. It
// answers the repository as the connector spells it and the checkout.
func (f *Fake) cloneCheck(u *userRec, remote string) (repo, checkout string, e *apiError) {
	repo = cn.CloneRepoOf(remote)
	if repo == "" {
		return "", "", invalid("clone needs a GitHub repository: remote_url github.com/OWNER/REPO").withDetail(map[string]any{"reason": "clone"})
	}
	if u.GhMode != ghModeApp {
		return repo, checkoutname.ForRepository(repo), nil
	}
	if u.GhAutomaticOff {
		return "", "", invalid("Your machines don't get their own repository without asking, so the clone would have no access. Turn that on under Connectors, GitHub access.")
	}
	var cs []*FakeConnector
	for _, c := range f.cstate().byUser[u.ID] {
		if c.Kind == string(cn.KindGitHub) && c.Status != cn.StatusBroken {
			cs = append(cs, c)
		}
	}
	if len(cs) == 0 {
		return "", "", errf("connector_broken", "Your GitHub connector stopped working, so the clone would have no access. Sign in to GitHub again on its page under Connectors.")
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	for _, c := range cs {
		for _, r := range c.Repositories {
			if !strings.EqualFold(r.Name, repo) {
				continue
			}
			if len(c.Projects) > 0 {
				return "", "", invalid("The %s connector reaches %s but only for the projects on its list, so a new machine gets no access. Clear the list on its page under Connectors.", c.Name, r.Name)
			}
			return r.Name, checkoutname.ForRepository(r.Name), nil
		}
	}
	return "", "", invalid("You have not given the repose app %s, or the name is wrong. Check it, or add it under Change repositories on the GitHub connector's page.", repo)
}
