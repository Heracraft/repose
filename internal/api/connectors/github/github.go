// Package github is the api's client for repose's GitHub App (proposal
// §11.4, DECISIONS I-1856): the App JWT, installation tokens minted per
// grant with the scope's permissions, the repositories a token reaches,
// revoking a token, and proving at connect that the signed-in GitHub user
// owns the installation they came back with.
//
// The App's private key is repose's own, a platform credential in the
// api's environment like the Polar and Resend keys (I-1842). A minted
// installation token leaves this package only to be stored as ciphertext
// and pushed to the granted machine. Nothing here logs a token, a code, an
// account name or a repository name.
package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// App is repose's GitHub App.
type App struct {
	// ID is the App's client id (GitHub recommends it as the JWT's iss)
	// or its numeric app id.
	ID string
	// Slug names the App in its install URL, github.com/apps/<slug>.
	Slug string
	// ClientID and ClientSecret exchange the code GitHub returns after an
	// install for a user token, which proves the installer can see the
	// installation (GitHub's setup URL warns that installation_id can be
	// spoofed).
	ClientID     string
	ClientSecret string
	Key          *rsa.PrivateKey
	// API is https://api.github.com and Web https://github.com; tests
	// point both at a fake.
	API string
	Web string
	HC  *http.Client
	Now func() time.Time
}

// New reads the App's PEM private key.
func New(id, slug, clientID, clientSecret string, pemKey []byte) (*App, error) {
	k, err := jwt.ParseRSAPrivateKeyFromPEM(pemKey)
	if err != nil {
		return nil, fmt.Errorf("github app key: %w", err)
	}
	if id == "" || slug == "" {
		return nil, errors.New("github app: id and slug are required")
	}
	return &App{ID: id, Slug: slug, ClientID: clientID, ClientSecret: clientSecret, Key: k}, nil
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *App) api() string {
	if a.API != "" {
		return strings.TrimSuffix(a.API, "/")
	}
	return "https://api.github.com"
}

func (a *App) web() string {
	if a.Web != "" {
		return strings.TrimSuffix(a.Web, "/")
	}
	return "https://github.com"
}

func (a *App) hc() *http.Client {
	if a.HC != nil {
		return a.HC
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// JWT is the App's own token: RS256, issued 60 s in the past for clock
// drift, living 9 minutes (GitHub allows at most 10).
func (a *App) JWT() (string, error) {
	now := a.now()
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    a.ID,
		IssuedAt:  jwt.NewNumericDate(now.Add(-60 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
	})
	return t.SignedString(a.Key)
}

// InstallURL is where the dashboard sends the owner to install the App;
// state comes back to the callback with the code.
func (a *App) InstallURL(state string) string {
	u := a.web() + "/apps/" + url.PathEscape(a.Slug) + "/installations/new"
	if state != "" {
		u += "?state=" + url.QueryEscape(state)
	}
	return u
}

// Error is GitHub's refusal. RateLimited marks a 403 or 429 that is
// GitHub's rate limit (x-ratelimit-remaining 0 or retry-after), which
// passes.
type Error struct {
	Status      int
	Op          string
	RateLimited bool
}

func (e *Error) Error() string { return fmt.Sprintf("github %s: HTTP %d", e.Op, e.Status) }

// Gone reports whether GitHub says the installation or its permission is
// no longer there: the App was uninstalled or suspended (401, 403, 404),
// or the scope asks for a permission the installation does not have (422).
// The connector is broken until the owner installs or approves again.
func Gone(err error) bool {
	var e *Error
	if !errors.As(err, &e) || e.RateLimited {
		return false
	}
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

func (a *App) do(ctx context.Context, op, method, u, auth string, body any, out any) (http.Header, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "repose")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := a.hc().Do(req)
	if err != nil {
		return nil, fmt.Errorf("github %s: unreachable", op)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rl := (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
			(resp.Header.Get("X-Ratelimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")
		return resp.Header, &Error{Status: resp.StatusCode, Op: op, RateLimited: rl}
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.Header, fmt.Errorf("github %s: unreadable answer", op)
		}
	}
	return resp.Header, nil
}

func (a *App) appAuth() (string, error) {
	j, err := a.JWT()
	if err != nil {
		return "", err
	}
	return "Bearer " + j, nil
}

// Installation is what repose keeps of an installation: no repository
// names, which come with each token.
type Installation struct {
	ID                  string
	Account             string // the user's or organisation's login
	Org                 bool   // installed on an organisation
	RepositorySelection string // all | selected
	Suspended           bool
}

// Installation reads one installation of the App.
func (a *App) Installation(ctx context.Context, id string) (*Installation, error) {
	auth, err := a.appAuth()
	if err != nil {
		return nil, err
	}
	var out struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			Slug  string `json:"slug"`
			Type  string `json:"type"`
		} `json:"account"`
		RepositorySelection string  `json:"repository_selection"`
		SuspendedAt         *string `json:"suspended_at"`
	}
	if _, err := a.do(ctx, "installation", http.MethodGet, a.api()+"/app/installations/"+url.PathEscape(id), auth, nil, &out); err != nil {
		return nil, err
	}
	acct := out.Account.Login
	if acct == "" {
		acct = out.Account.Slug
	}
	return &Installation{ID: strconv.FormatInt(out.ID, 10), Account: acct, Org: out.Account.Type == "Organization",
		RepositorySelection: out.RepositorySelection, Suspended: out.SuspendedAt != nil}, nil
}

// Token is one installation token and the repositories it reaches.
type Token struct {
	Token        string
	ExpiresAt    time.Time
	Repositories []string // owner/repo, sorted
}

// MaxRepositoryIDs is GitHub's limit on repository_ids in one token.
const MaxRepositoryIDs = 500

// Mint makes an installation token with perms (a scope's
// connectors.GitHubPermissions) for repoIDs only (at most
// MaxRepositoryIDs; never empty: a token without them would reach every
// repository of the installation), and lists the repositories it reaches,
// at most max of them.
func (a *App) Mint(ctx context.Context, installationID string, perms map[string]string, repoIDs []int64, max int) (*Token, error) {
	if len(repoIDs) == 0 || len(repoIDs) > MaxRepositoryIDs {
		return nil, ErrNoRepositories
	}
	auth, err := a.appAuth()
	if err != nil {
		return nil, err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if _, err := a.do(ctx, "mint", http.MethodPost, a.api()+"/app/installations/"+url.PathEscape(installationID)+"/access_tokens", auth,
		map[string]any{"permissions": perms, "repository_ids": repoIDs}, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, errors.New("github mint: no token in the answer")
	}
	t := &Token{Token: out.Token, ExpiresAt: out.ExpiresAt}
	if t.ExpiresAt.IsZero() {
		t.ExpiresAt = a.now().Add(time.Hour)
	}
	repos, err := a.Repositories(ctx, out.Token, max)
	if err != nil {
		// A token nobody can use for git still serves MCP; revoke it
		// rather than keep a token whose reach is unknown.
		_ = a.Revoke(ctx, out.Token)
		return nil, err
	}
	t.Repositories = repos
	return t, nil
}

// Repositories lists the repositories token reaches, at most max.
func (a *App) Repositories(ctx context.Context, token string, max int) ([]string, error) {
	var repos []string
	for page := 1; len(repos) < max; page++ {
		var out struct {
			TotalCount   int `json:"total_count"`
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		u := a.api() + "/installation/repositories?per_page=100&page=" + strconv.Itoa(page)
		if _, err := a.do(ctx, "repositories", http.MethodGet, u, "Bearer "+token, nil, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			if r.FullName != "" && len(repos) < max {
				repos = append(repos, r.FullName)
			}
		}
		if len(out.Repositories) < 100 || len(repos) >= out.TotalCount {
			break
		}
	}
	sort.Strings(repos)
	return repos, nil
}

// Revoke ends an installation token with the token itself. A token GitHub
// no longer knows (401) is revoked.
func (a *App) Revoke(ctx context.Context, token string) error {
	_, err := a.do(ctx, "revoke", http.MethodDelete, a.api()+"/installation/token", "Bearer "+token, nil, nil)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusUnauthorized {
		return nil
	}
	return err
}

// ErrNoRepositories is a mint with no repository the connecting owner
// may reach for that scope.
var ErrNoRepositories = errors.New("github: no repository for this scope")

// ErrNeedsMembers is GitHub refusing the organisation membership read:
// the App lacks Organization "Members: read", or the organisation has not
// approved it yet.
var ErrNeedsMembers = errors.New("github: the app may not read the organisation's members")

// ErrNotYours is the signed-in GitHub user not owning the installation:
// not the user it is installed on, nor an owner of the organisation.
var ErrNotYours = errors.New("github: the signed-in GitHub user does not own that installation")

// Repo is one repository the owner reaches in the installation.
type Repo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Push bool   `json:"push"`
}

// Owner proves that the GitHub user who finished the install owns ins:
// it exchanges code for that user's token; the user must see the
// installation, and be the user it is installed on or an owner (role
// admin, active) of its organisation. It returns the user's login and the
// repositories of the installation the user reaches, with push or not
// (GET /user/installations/{id}/repositories), at most MaxRepositoryIDs.
// The user token is used for nothing else, kept nowhere, and deleted.
func (a *App) Owner(ctx context.Context, code string, ins *Installation) (string, []Repo, error) {
	if a.ClientID == "" || a.ClientSecret == "" {
		return "", nil, errors.New("github: the app's client id and secret are not set")
	}
	form := url.Values{"client_id": {a.ClientID}, "client_secret": {a.ClientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.web()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.hc().Do(req)
	if err != nil {
		return "", nil, errors.New("github code exchange: unreachable")
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &tok) != nil || tok.AccessToken == "" {
		return "", nil, &Error{Status: http.StatusUnauthorized, Op: "code exchange"}
	}
	defer a.revokeUser(tok.AccessToken)
	auth := "Bearer " + tok.AccessToken
	var me struct {
		Login string `json:"login"`
	}
	if _, err := a.do(ctx, "user", http.MethodGet, a.api()+"/user", auth, nil, &me); err != nil {
		return "", nil, err
	}
	if ins.Org {
		var m struct {
			State string `json:"state"`
			Role  string `json:"role"`
		}
		_, err := a.do(ctx, "membership", http.MethodGet, a.api()+"/user/memberships/orgs/"+url.PathEscape(ins.Account), auth, nil, &m)
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return me.Login, nil, ErrNotYours
		}
		if errors.As(err, &e) && e.Status == http.StatusForbidden && !e.RateLimited {
			return me.Login, nil, ErrNeedsMembers
		}
		if err != nil {
			return me.Login, nil, err
		}
		if m.State != "active" || m.Role != "admin" {
			return me.Login, nil, ErrNotYours
		}
	} else if !strings.EqualFold(me.Login, ins.Account) {
		return me.Login, nil, ErrNotYours
	}
	var repos []Repo
	for page := 1; page <= 10 && len(repos) < MaxRepositoryIDs; page++ {
		var out struct {
			Repositories []struct {
				ID          int64  `json:"id"`
				FullName    string `json:"full_name"`
				Permissions struct {
					Push bool `json:"push"`
				} `json:"permissions"`
			} `json:"repositories"`
		}
		u := a.api() + "/user/installations/" + url.PathEscape(ins.ID) + "/repositories?per_page=100&page=" + strconv.Itoa(page)
		_, err := a.do(ctx, "user repositories", http.MethodGet, u, auth, nil, &out)
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return me.Login, nil, ErrNotYours
		}
		if err != nil {
			return me.Login, nil, err
		}
		for _, r := range out.Repositories {
			if len(repos) < MaxRepositoryIDs {
				repos = append(repos, Repo{ID: r.ID, Name: r.FullName, Push: r.Permissions.Push})
			}
		}
		if len(out.Repositories) < 100 {
			break
		}
	}
	return me.Login, repos, nil
}

// OrgAdmin reports whether login is still an active owner (role admin)
// of the organisation org the installation is on. It asks with a token of
// its own carrying Organization "Members: read" only (GET
// /orgs/{org}/memberships/{username}), revoked at once, so no agent's
// token ever reads the members. A 404 is no member at all.
func (a *App) OrgAdmin(ctx context.Context, installationID, org, login string) (bool, error) {
	auth, err := a.appAuth()
	if err != nil {
		return false, err
	}
	var tok struct {
		Token string `json:"token"`
	}
	_, err = a.do(ctx, "members token", http.MethodPost, a.api()+"/app/installations/"+url.PathEscape(installationID)+"/access_tokens", auth,
		map[string]any{"permissions": map[string]string{"members": "read"}}, &tok)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusUnprocessableEntity {
		return false, ErrNeedsMembers
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = a.Revoke(context.WithoutCancel(ctx), tok.Token) }()
	var m struct {
		State string `json:"state"`
		Role  string `json:"role"`
	}
	_, err = a.do(ctx, "org membership", http.MethodGet, a.api()+"/orgs/"+url.PathEscape(org)+"/memberships/"+url.PathEscape(login), "Bearer "+tok.Token, nil, &m)
	switch {
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		return false, nil
	case errors.As(err, &e) && e.Status == http.StatusForbidden && !e.RateLimited:
		return false, ErrNeedsMembers
	case err != nil:
		return false, err
	}
	return m.State == "active" && m.Role == "admin", nil
}

// revokeUser deletes the user token Confirm made (DELETE
// /applications/{client_id}/token, basic auth with the App's client id
// and secret). Best effort: it expires on its own.
func (a *App) revokeUser(token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, _ := json.Marshal(map[string]string{"access_token": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, a.api()+"/applications/"+url.PathEscape(a.ClientID)+"/token", bytes.NewReader(b))
	if err != nil {
		return
	}
	req.SetBasicAuth(a.ClientID, a.ClientSecret)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	if resp, err := a.hc().Do(req); err == nil {
		_ = resp.Body.Close()
	}
}
