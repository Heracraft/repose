package api

import (
	"net/http"

	cn "github.com/heracraft/repose/internal/connectors"
)

// The account's GitHub mode (DECISIONS I-1872): the machines reach GitHub
// with the laptop's gh login, with repose's GitHub App acting as the user,
// or with neither; never two at once. The fake refuses what the api
// refuses: app without a connected, unbroken GitHub connector is
// github_not_connected, and a grant or standing grant of a GitHub
// connector outside app is github_mode_off.

const (
	ghModeLogin = "login"
	ghModeApp   = "app"
	ghModeNone  = "none"
)

// reasonSigninNeeded is a GitHub connector whose user token GitHub would
// not refresh (I-1874): only going through GitHub again mends it.
const reasonSigninNeeded = "signin_needed"

func init() {
	statusOf["github_not_connected"] = http.StatusConflict
	statusOf["github_mode_off"] = http.StatusConflict
}

// checkGhMode refuses a mode the account cannot take.
func (f *Fake) checkGhMode(u *userRec, mode string) *apiError {
	switch mode {
	case ghModeLogin, ghModeNone:
		return nil
	case ghModeApp:
		for _, c := range f.cstate().byUser[u.ID] {
			if c.Kind == string(cn.KindGitHub) && c.Status != cn.StatusBroken {
				return nil
			}
		}
		return errf("github_not_connected", "Connect GitHub first: %s/connect/github", cn.SettingsURL)
	}
	return invalid("github.mode is login, app or none")
}

// setGhMode sets the mode; leaving app ends the live grants of the
// account's GitHub connectors.
func (f *Fake) setGhMode(u *userRec, mode string) {
	if u.GhMode == ghModeApp && mode != ghModeApp {
		ids := map[string]bool{}
		for _, c := range f.cstate().byUser[u.ID] {
			if c.Kind == string(cn.KindGitHub) {
				ids[c.ID] = true
			}
		}
		f.endGrants(func(g *FakeGrant) bool { return ids[g.ConnectorID] }, cn.EndRevoked)
	}
	u.GhMode = mode
}

// setGhAutomatic sets the App mode automatic grant switch (I-1908);
// turning it off ends the account's live automatic grants.
func (f *Fake) setGhAutomatic(u *userRec, on bool) {
	if !on && !u.GhAutomaticOff {
		ids := map[string]bool{}
		for _, c := range f.cstate().byUser[u.ID] {
			if c.Kind == string(cn.KindGitHub) {
				ids[c.ID] = true
			}
		}
		f.endGrants(func(g *FakeGrant) bool { return ids[g.ConnectorID] && g.GrantedVia == cn.ViaAutomatic }, cn.EndRevoked)
	}
	u.GhAutomaticOff = !on
}

// ghModeOff refuses a grant of a GitHub connector outside app mode.
func (f *Fake) ghModeOff(c *FakeConnector) *apiError {
	if c.Kind != string(cn.KindGitHub) {
		return nil
	}
	if u := f.users[c.owner]; u != nil && u.GhMode == ghModeApp {
		return nil
	}
	return errf("github_mode_off", "Machines don't use the GitHub app. Switch to it at https://repose.run/settings#github.")
}
