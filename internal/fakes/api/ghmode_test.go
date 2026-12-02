package api

import "testing"

// The GitHub mode (DECISIONS I-1872, I-1874) refuses what the api refuses:
// app without a working GitHub connector, a GitHub grant outside app, and
// the old login_copy never leaves app. Connecting sets app; disconnecting
// the last GitHub connector in app sets none.
func TestFakeGitHubModeMirrorsTheAPI(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, err := f.CreateProject("gh-mode", "large")
	if err != nil {
		t.Fatal(err)
	}
	mode := func() (string, bool) {
		t.Helper()
		var me struct {
			GitHub struct {
				Mode      string `json:"mode"`
				LoginCopy bool   `json:"login_copy"`
			} `json:"github"`
		}
		call(t, f, "GET", "/v1/me", tok, nil).json(t, &me)
		return me.GitHub.Mode, me.GitHub.LoginCopy
	}
	patch := func(github map[string]any) resp {
		t.Helper()
		return call(t, f, "PATCH", "/v1/me", tok, map[string]any{"github": github})
	}
	wantMode := func(m string) {
		t.Helper()
		got, copyOn := mode()
		if got != m || copyOn != (m == ghModeLogin) {
			t.Fatalf("mode %q login_copy %v, want %q", got, copyOn, m)
		}
	}

	wantMode(ghModeLogin)
	wantErr(t, patch(map[string]any{"mode": "app"}), 409, "github_not_connected")
	wantErr(t, patch(map[string]any{"mode": "both"}), 400, "invalid")
	wantMode(ghModeLogin)
	want(t, patch(map[string]any{"login_copy": false}), 200)
	wantMode(ghModeNone)
	want(t, patch(map[string]any{"login_copy": true}), 200)
	wantMode(ghModeLogin)

	// Connecting with GitHub's code sets app; a GitHub user who cannot
	// reach the installation is refused and changes nothing.
	wantErr(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "other-user"}), 403, "forbidden")
	wantMode(ghModeLogin)
	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "c1"}), 200)
	wantMode(ghModeApp)
	// login_copy false never leaves app.
	want(t, patch(map[string]any{"login_copy": false}), 200)
	wantMode(ghModeApp)

	// The automatic grant switch (I-1908): on for a new account, and a
	// PATCH turns it off and on without touching the mode.
	automatic := func() bool {
		t.Helper()
		var me struct {
			GitHub struct {
				Automatic bool `json:"automatic"`
			} `json:"github"`
		}
		call(t, f, "GET", "/v1/me", tok, nil).json(t, &me)
		return me.GitHub.Automatic
	}
	if !automatic() {
		t.Fatal("a new account's automatic grant is off")
	}
	want(t, patch(map[string]any{"automatic": false}), 200)
	if automatic() {
		t.Fatal("automatic false left it on")
	}
	wantMode(ghModeApp)
	want(t, patch(map[string]any{"automatic": true}), 200)
	if !automatic() {
		t.Fatal("automatic true left it off")
	}

	// In app a grant and a standing grant are taken.
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/connector-grants", tok, map[string]any{"connector": "github"}), 201)
	standing := map[string]any{"standing": []map[string]any{{"project_id": p.ID, "scope": "editor"}}}
	want(t, call(t, f, "PUT", "/v1/me/connectors/github/standing", tok, standing), 200)

	// Leaving app ends the live grant; outside app both are refused.
	want(t, patch(map[string]any{"mode": "login"}), 200)
	var gs []FakeGrant
	call(t, f, "GET", "/v1/projects/"+p.ID+"/connector-grants", tok, nil).json(t, &gs)
	if len(gs) != 1 || gs[0].State != "ended" {
		t.Fatalf("grants after leaving app: %+v", gs)
	}
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/connector-grants", tok, map[string]any{"connector": "github"}), 409, "github_mode_off")
	wantErr(t, call(t, f, "PUT", "/v1/me/connectors/github/standing", tok, standing), 409, "github_mode_off")
	want(t, call(t, f, "PUT", "/v1/me/connectors/github/standing", tok, map[string]any{"standing": []any{}}), 200)
	if _, err := f.AddGrantQuestion(p.ID, "claude", "github", "", 0, "x", 0); err == nil {
		t.Fatal("a GitHub grant question outside app")
	}

	// A connector GitHub will not refresh is broken signin_needed: app is
	// refused, a check does not mend it, a setup without a code leaves it
	// broken, and one with a code mends it.
	f.SetConnectorBroken(CannedUser.ID, "github")
	var c FakeConnector
	call(t, f, "GET", "/v1/me/connectors/github", tok, nil).json(t, &c)
	if c.Status != "broken" || c.StatusReason != reasonSigninNeeded || c.Next == "" {
		t.Fatalf("broken: %+v", c)
	}
	wantErr(t, patch(map[string]any{"mode": "app"}), 409, "github_not_connected")
	wantErr(t, call(t, f, "POST", "/v1/me/connectors/github/check", tok, nil), 422, "connector_check_failed")
	call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42"}).json(t, &c)
	if c.StatusReason != reasonSigninNeeded {
		t.Fatalf("mended without a sign-in: %+v", c)
	}
	call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "c2"}).json(t, &c)
	if c.Status != "ok" {
		t.Fatalf("not mended by a sign-in: %+v", c)
	}
	wantMode(ghModeApp)

	// Disconnecting the last GitHub connector in app sets none, never login.
	want(t, call(t, f, "DELETE", "/v1/me/connectors/github", tok, nil), 204)
	wantMode(ghModeNone)
}

// Another repose account may connect the same installation (I-1874).
func TestFakeGitHubInstallationSharedByAccounts(t *testing.T) {
	other := User{ID: "u-other", Handle: "other", Email: "other@example.com"}
	f := New(Options{Users: map[string]User{tok: CannedUser, "other-token": other}})
	defer f.Close()
	setup := map[string]any{"installation_id": "7", "code": "c1"}
	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, setup), 200)
	want(t, call(t, f, "POST", "/v1/connectors/github/setup", "other-token", setup), 200)
}
