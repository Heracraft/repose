// Package github is the api's client for repose's GitHub App (proposal
// §11.4, DECISIONS I-1856, I-1874): the install's code exchanged for the
// user's token and its refresh token, the installation's repositories
// that user reaches, a child token per grant narrowed to repositories and
// permissions, and revoking a token. Every token acts as the user who
// signed in, never as the App's bot.
//
// The App's private key and client secret are repose's own, platform
// credentials in the api's environment like the Polar and Resend keys
// (I-1842). A user token leaves this package only to be stored as
// ciphertext; a child only to be stored and pushed to the granted machine.
// Nothing here logs a token, a code, an account name or a repository name.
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

// AuthorizeURL starts the GitHub App's user OAuth flow when the App is already
// installed on GitHub and Configure returned without an OAuth code
// (setup_action=update). Returns "" when ClientID is unset.
func (a *App) AuthorizeURL(state string) string {
	if a.ClientID == "" {
		return ""
	}
	q := url.Values{"client_id": {a.ClientID}}
	if state != "" {
		q.Set("state", state)
	}
	return a.web() + "/login/oauth/authorize?" + q.Encode()
}

// Error is GitHub's refusal. RateLimited marks a 403 or 429 that is
// GitHub's rate limit (x-ratelimit-remaining 0 or retry-after), which
// passes.
type Error struct {
	Status      int
	Op          string
	RateLimited bool
	// Message is GitHub's own reason (its `message` and each error's
	// `code`), cut to 200 bytes: a 422 says which field it refused only
	// there (ENG-387).
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("github %s: HTTP %d", e.Op, e.Status)
	}
	return fmt.Sprintf("github %s: HTTP %d: %s", e.Op, e.Status, e.Message)
}

// reason reads GitHub's error body: its message and the code, field and
// resource of each error, never a value it echoes back.
func reason(body []byte) string {
	var b struct {
		Message string `json:"message"`
		Errors  []struct {
			Resource string `json:"resource"`
			Field    string `json:"field"`
			Code     string `json:"code"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &b) != nil {
		return ""
	}
	out := b.Message
	for _, e := range b.Errors {
		out += " [" + strings.Trim(e.Resource+" "+e.Field+" "+e.Code, " ") + "]"
	}
	out = strings.Join(strings.Fields(out), " ")
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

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
		return resp.Header, &Error{Status: resp.StatusCode, Op: op, RateLimited: rl, Message: reason(b)}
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

// UserToken is a GitHub App user access token and its refresh token
// (DECISIONS I-1874): the App acting as the user who signed in.
type UserToken struct {
	Access     string    `json:"access"`
	AccessExp  time.Time `json:"access_exp"`
	Refresh    string    `json:"refresh"`
	RefreshExp time.Time `json:"refresh_exp,omitzero"`
}

// Token is one child token made from a user token for a grant.
type Token struct {
	Token     string
	ExpiresAt time.Time
}

// MaxRepositoryIDs caps the repositories repose reads from one
// installation (50 pages of 100) so large personal and organisation
// accounts do not silently truncate.
const MaxRepositoryIDs = 5000

// MaxScopedRepositoryIDs is GitHub's limit on repository_ids in one
// scoped user token: 422 "No more than 50 items are allowed" (measured
// 2026-12-05, ENG-387).
const MaxScopedRepositoryIDs = 50

// ErrTooManyRepositories is a scoped mint asked for more repositories
// than GitHub takes in one token.
var ErrTooManyRepositories = errors.New("github: more than 50 repositories in one scoped token")

// ErrNotYours is the signed-in GitHub user not reaching the installation.
var ErrNotYours = errors.New("github: the signed-in GitHub user cannot see that installation")

// ErrSignInNeeded is GitHub refusing the stored refresh token: it expired
// (six months), or the user revoked the App's authorization.
var ErrSignInNeeded = errors.New("github: the user must sign in again")

// Repo is one repository of an installation the user reaches.
type Repo struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Push          bool   `json:"push"`
	Private       bool   `json:"private,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
	PushedAt      string `json:"pushed_at,omitempty"`
	Target        string `json:"target,omitempty"` // GitHub account/org login for POST /token/scoped
	// SizeKB is GitHub's size of the repository in KB, 0 when unknown (a
	// list read before DECISIONS I-1968). A clone is refused when it
	// cannot fit the new machine's disk.
	SizeKB int64 `json:"size_kb,omitempty"`
}

// Auth is what a finished install gives: the user, every repository they
// reach across their installations, those account/org logins, and their token.
type Auth struct {
	Login    string
	Repos    []Repo
	Accounts []string
	Token    UserToken
}

// oauth posts to GitHub's token endpoint with the App's client id and
// secret: a code exchange or a refresh.
func (a *App) oauth(ctx context.Context, form url.Values) (*UserToken, error) {
	if a.ClientID == "" || a.ClientSecret == "" {
		return nil, errors.New("github: the app's client id and secret are not set")
	}
	form.Set("client_id", a.ClientID)
	form.Set("client_secret", a.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.web()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.hc().Do(req)
	if err != nil {
		return nil, errors.New("github token exchange: unreachable")
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	var out struct {
		AccessToken           string `json:"access_token"`
		ExpiresIn             int64  `json:"expires_in"`
		RefreshToken          string `json:"refresh_token"`
		RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
		Error                 string `json:"error"`
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return nil, &Error{Status: resp.StatusCode, Op: "token exchange", RateLimited: resp.StatusCode == http.StatusTooManyRequests}
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &out) != nil || out.AccessToken == "" {
		// GitHub answers a bad code or refresh token with 200 and an
		// error field (bad_verification_code, bad_refresh_token).
		return nil, &Error{Status: http.StatusUnauthorized, Op: "token exchange"}
	}
	now := a.now()
	t := &UserToken{Access: out.AccessToken, Refresh: out.RefreshToken, AccessExp: now.Add(8 * time.Hour)}
	if out.ExpiresIn > 0 {
		t.AccessExp = now.Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	if out.RefreshTokenExpiresIn > 0 {
		t.RefreshExp = now.Add(time.Duration(out.RefreshTokenExpiresIn) * time.Second)
	}
	return t, nil
}

// Connect finishes an install: it exchanges code for the installing
// user's token and reads the installation's repositories that user
// reaches. The user must see the installation; owning it is not needed,
// since every token acts as them and reaches only what they do. The
// token needs a refresh token (the App's expiring user tokens): without
// one the connector would stop in eight hours.
func (a *App) Connect(ctx context.Context, code string, ins *Installation) (*Auth, error) {
	tok, err := a.oauth(ctx, url.Values{"code": {code}})
	if err != nil {
		return nil, err
	}
	if tok.Refresh == "" {
		return nil, errors.New("github: the app's user tokens do not expire, so no refresh token came back")
	}
	login, err := a.User(ctx, tok.Access)
	if err != nil {
		_ = a.Revoke(context.WithoutCancel(ctx), tok.Access)
		return nil, err
	}
	repos, err := a.UserRepos(ctx, tok.Access, ins.ID)
	if err != nil {
		_ = a.Revoke(context.WithoutCancel(ctx), tok.Access)
		return nil, err
	}
	for i := range repos {
		if repos[i].Target == "" {
			repos[i].Target = ins.Account
		}
	}
	accounts := []string{}
	if ins.Account != "" {
		accounts = append(accounts, ins.Account)
	}
	// One user OAuth token reaches every installation (personal + every org)
	// the user has access to: discover them all so one unified GitHub
	// connector covers personal and organisation repositories together.
	if allRepos, allIns, err := a.AllUserRepos(ctx, tok.Access); err == nil && len(allRepos) > 0 {
		seenRepo := make(map[int64]bool, len(repos))
		for _, r := range repos {
			seenRepo[r.ID] = true
		}
		for _, r := range allRepos {
			if !seenRepo[r.ID] {
				seenRepo[r.ID] = true
				repos = append(repos, r)
			}
		}
		seenAcct := make(map[string]bool, len(accounts))
		for _, ac := range accounts {
			seenAcct[strings.ToLower(ac)] = true
		}
		for _, ai := range allIns {
			if ai.Account != "" && !seenAcct[strings.ToLower(ai.Account)] {
				seenAcct[strings.ToLower(ai.Account)] = true
				accounts = append(accounts, ai.Account)
			}
		}
	}
	return &Auth{Login: login, Repos: repos, Accounts: accounts, Token: *tok}, nil
}

// Refresh trades a refresh token for a new pair. GitHub ends the old
// pair; a refusal is ErrSignInNeeded.
func (a *App) Refresh(ctx context.Context, refresh string) (*UserToken, error) {
	t, err := a.oauth(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusUnauthorized {
		return nil, ErrSignInNeeded
	}
	return t, err
}

// User is the login a user token acts as.
func (a *App) User(ctx context.Context, access string) (string, error) {
	var me struct {
		Login string `json:"login"`
	}
	if _, err := a.do(ctx, "user", http.MethodGet, a.api()+"/user", "Bearer "+access, nil, &me); err != nil {
		return "", err
	}
	return me.Login, nil
}

// Profile is the GitHub account a user token acts as, with the public
// figures the cardless cloud trial's eligibility reads (DECISIONS I-2361).
type Profile struct {
	ID          int64
	Login       string
	Type        string // "User", "Organization", "Bot"
	CreatedAt   time.Time
	PublicRepos int
	PublicGists int
}

// Personal reports a person's account with an id: an organisation or a bot
// never counts as one.
func (p *Profile) Personal() bool {
	return p != nil && p.ID > 0 && strings.EqualFold(p.Type, "User")
}

// Profile reads the account a user token acts as (GET /user).
func (a *App) Profile(ctx context.Context, access string) (*Profile, error) {
	var me struct {
		ID          int64     `json:"id"`
		Login       string    `json:"login"`
		Type        string    `json:"type"`
		CreatedAt   time.Time `json:"created_at"`
		PublicRepos int       `json:"public_repos"`
		PublicGists int       `json:"public_gists"`
	}
	if _, err := a.do(ctx, "user", http.MethodGet, a.api()+"/user", "Bearer "+access, nil, &me); err != nil {
		return nil, err
	}
	return &Profile{ID: me.ID, Login: me.Login, Type: me.Type, CreatedAt: me.CreatedAt.UTC(), PublicRepos: me.PublicRepos, PublicGists: me.PublicGists}, nil
}

// UserRepos lists the installation's repositories the user reaches, with
// push or not (GET /user/installations/{id}/repositories), at most
// MaxRepositoryIDs. A 404 is ErrNotYours.
func (a *App) UserRepos(ctx context.Context, access, installationID string) ([]Repo, error) {
	var repos []Repo
	seen := make(map[int64]bool)
	for page := 1; page <= 50 && len(repos) < MaxRepositoryIDs; page++ {
		var out struct {
			TotalCount   int `json:"total_count"`
			Repositories []struct {
				ID            int64  `json:"id"`
				FullName      string `json:"full_name"`
				Private       bool   `json:"private"`
				DefaultBranch string `json:"default_branch"`
				PushedAt      string `json:"pushed_at"`
				Size          int64  `json:"size"`
				Permissions   struct {
					Push bool `json:"push"`
				} `json:"permissions"`
			} `json:"repositories"`
		}
		u := a.api() + "/user/installations/" + url.PathEscape(installationID) + "/repositories?per_page=100&page=" + strconv.Itoa(page)
		_, err := a.do(ctx, "user repositories", http.MethodGet, u, "Bearer "+access, nil, &out)
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return nil, ErrNotYours
		}
		if err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			if len(repos) < MaxRepositoryIDs && !seen[r.ID] {
				seen[r.ID] = true
				repos = append(repos, Repo{
					ID:            r.ID,
					Name:          r.FullName,
					Push:          r.Permissions.Push,
					Private:       r.Private,
					DefaultBranch: r.DefaultBranch,
					PushedAt:      r.PushedAt,
					SizeKB:        r.Size,
				})
			}
		}
		if len(out.Repositories) == 0 || len(out.Repositories) < 100 || (out.TotalCount > 0 && len(repos) >= out.TotalCount) {
			break
		}
	}
	return repos, nil
}

// UserInstallations lists every active installation of the App the user
// reaches (GET /user/installations), spanning personal accounts and orgs.
func (a *App) UserInstallations(ctx context.Context, access string) ([]Installation, error) {
	var installs []Installation
	for page := 1; page <= 20; page++ {
		var out struct {
			TotalCount    int `json:"total_count"`
			Installations []struct {
				ID      int64 `json:"id"`
				Account struct {
					Login string `json:"login"`
					Slug  string `json:"slug"`
					Type  string `json:"type"`
				} `json:"account"`
				RepositorySelection string  `json:"repository_selection"`
				SuspendedAt         *string `json:"suspended_at"`
			} `json:"installations"`
		}
		u := a.api() + "/user/installations?per_page=100&page=" + strconv.Itoa(page)
		if _, err := a.do(ctx, "user installations", http.MethodGet, u, "Bearer "+access, nil, &out); err != nil {
			return nil, err
		}
		for _, it := range out.Installations {
			acct := it.Account.Login
			if acct == "" {
				acct = it.Account.Slug
			}
			installs = append(installs, Installation{
				ID:                  strconv.FormatInt(it.ID, 10),
				Account:             acct,
				Org:                 it.Account.Type == "Organization",
				RepositorySelection: it.RepositorySelection,
				Suspended:           it.SuspendedAt != nil,
			})
		}
		if len(out.Installations) == 0 || len(out.Installations) < 100 || (out.TotalCount > 0 && len(installs) >= out.TotalCount) {
			break
		}
	}
	return installs, nil
}

// AllUserRepos discovers every non-suspended installation the user reaches
// and lists their repositories, tagging each with its target account/org,
// bounded globally by MaxRepositoryIDs across all installations.
func (a *App) AllUserRepos(ctx context.Context, access string) ([]Repo, []Installation, error) {
	installs, err := a.UserInstallations(ctx, access)
	if err != nil {
		return nil, nil, err
	}
	var active []Installation
	var repos []Repo
	seen := map[int64]bool{}
	for _, ins := range installs {
		if ins.Suspended {
			continue
		}
		if len(repos) >= MaxRepositoryIDs {
			active = append(active, ins)
			continue
		}
		rs, err := a.UserRepos(ctx, access, ins.ID)
		if err != nil {
			if errors.Is(err, ErrNotYours) {
				continue
			}
			return nil, nil, err
		}
		active = append(active, ins)
		for _, r := range rs {
			if len(repos) >= MaxRepositoryIDs {
				break
			}
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			r.Target = ins.Account
			repos = append(repos, r)
		}
	}
	return repos, active, nil
}

// clientAuth runs an /applications/{client_id} call with basic auth.
func (a *App) clientAuth(ctx context.Context, op, method, path string, body, out any) error {
	if a.ClientID == "" || a.ClientSecret == "" {
		return errors.New("github: the app's client id and secret are not set")
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, a.api()+"/applications/"+url.PathEscape(a.ClientID)+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.SetBasicAuth(a.ClientID, a.ClientSecret)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "repose")
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.hc().Do(req)
	if err != nil {
		return fmt.Errorf("github %s: unreachable", op)
	}
	defer func() { _ = resp.Body.Close() }()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rl := (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
			(resp.Header.Get("X-Ratelimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")
		return &Error{Status: resp.StatusCode, Op: op, RateLimited: rl, Message: reason(rb)}
	}
	if out != nil && len(rb) > 0 {
		if err := json.Unmarshal(rb, out); err != nil {
			return fmt.Errorf("github %s: unreadable answer", op)
		}
	}
	return nil
}

// Scoped makes a child of the user token (POST
// /applications/{client_id}/token/scoped): target is the installation's
// account, perms the scope's permissions. With repoIDs (at most
// MaxScopedRepositoryIDs) the child reaches those repositories; with none
// it reaches every repository the user reaches in target, which is what a
// whole-account grant asks for (ENG-387, I-1946). The child acts as the
// user, like its parent, so it never reaches further than the user does.
func (a *App) Scoped(ctx context.Context, access, target string, perms map[string]string, repoIDs []int64) (*Token, error) {
	if len(repoIDs) > MaxScopedRepositoryIDs {
		return nil, ErrTooManyRepositories
	}
	body := map[string]any{"access_token": access, "target": target, "permissions": perms}
	if len(repoIDs) > 0 {
		body["repository_ids"] = repoIDs
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.clientAuth(ctx, "scoped token", http.MethodPost, "/token/scoped", body, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, errors.New("github scoped token: no token in the answer")
	}
	t := &Token{Token: out.Token, ExpiresAt: out.ExpiresAt}
	if t.ExpiresAt.IsZero() {
		// GitHub does not document a child's life; an hour is the
		// shortest it could be, and the tick makes another before then.
		t.ExpiresAt = a.now().Add(time.Hour)
	}
	return t, nil
}

// Revoke ends one user or child token (DELETE
// /applications/{client_id}/token). A token GitHub no longer knows (404,
// 422) is revoked.
func (a *App) Revoke(ctx context.Context, token string) error {
	err := a.clientAuth(ctx, "revoke", http.MethodDelete, "/token", map[string]string{"access_token": token}, nil)
	var e *Error
	if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusUnprocessableEntity) {
		return nil
	}
	return err
}
