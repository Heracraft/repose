// Package github is a fake GitHub for the GitHub connector's tests (slice
// D, DECISIONS I-1856, I-1874): the App endpoints repose calls (the
// installation; the install's code exchanged for a user token and its
// refresh token; a refresh; a scoped child of a user token; revoking a
// token; the user's installations and their repositories), installation
// tokens (kept for older tests), a remote MCP server that takes a live
// token as Bearer, and git's smart HTTP info/refs, which records whose
// credential each git request carried.
//
// It refuses what GitHub refuses: an App JWT not signed by the App's key
// or past 10 minutes, an unknown installation, a permission the
// installation was not granted (422), a repository the user cannot reach
// (422), a revoked or expired token, a code or refresh token used twice.
// GitHub does not document whether a child outlives its parent's refresh;
// KillChildrenOnRefresh makes the fake end them.
package github

import (
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Installation is one installation of the App on the fake.
type Installation struct {
	ID           int64
	Account      string
	Repositories []string // owner/repo; a repository's id is its index + 1000
	// Permissions the owner granted the App on this installation.
	Permissions map[string]string
	// Users are the GitHub logins who can see it (GET /user/installations).
	Users []string
	// Org marks an organisation's installation (account.type
	// Organization); Admins are its owners (GET /user/memberships/orgs
	// role admin). On a user's installation the owner is Account.
	Org    bool
	Admins []string
	// Access is each user's access to each repository: "pull" or "push".
	// Unlisted, an owner (Account on a user installation, an Admin on an
	// org) has push on every repository and anyone else none.
	Access map[string]map[string]string
}

// RepoID is the fake's id of an installation's i-th repository.
func RepoID(i int) int64 { return int64(1000 + i) }

func (in *Installation) access(login, repo string) string {
	if a := in.Access[login][repo]; a != "" {
		return a
	}
	if (!in.Org && login == in.Account) || contains(in.Admins, login) {
		return "push"
	}
	return ""
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Mint is one installation token the fake made.
type Mint struct {
	Installation int64
	Token        string
	Permissions  map[string]string
	Expires      time.Time
	// Repositories the token reaches: the requested repository_ids, or
	// every repository of the installation when none was asked.
	Repositories []string
	// User is the login a child of a user token acts as; "" for an
	// installation token.
	User        string
	parent      string
	membersOnly bool
}

// user is one user access token.
type user struct {
	login   string
	expires time.Time
	refresh string
}

// Fake is the fake GitHub.
type Fake struct {
	srv *httptest.Server
	pub *rsa.PublicKey
	iss string
	now func() time.Time

	mu           sync.Mutex
	inst         map[int64]*Installation
	tokens       map[string]*Mint
	revoked      []string
	mints        []Mint
	codes        map[string]string // code -> login
	users        map[string]*user  // user token -> its user
	refreshes    map[string]string // refresh token -> user token
	clientID     string
	clientSecret string
	refreshCount int
	// NoRefresh makes the code exchange answer as an App whose user
	// tokens never expire: no refresh token.
	NoRefresh bool
	// KillChildrenOnRefresh ends every child of a user token when it is
	// refreshed.
	KillChildrenOnRefresh bool
	gitAuth               []GitRequest
	mcpCalls              []string
	n                     int
	memberTokens          int
	// UserTokensRevoked counts DELETE /applications/{client_id}/token.
	UserTokensRevoked int
}

// GitRequest is one git info/refs request: the repository and the
// credential it carried ("" for none).
type GitRequest struct {
	Repo     string
	Service  string
	Username string
	Password string
}

// New starts a fake that trusts JWTs signed by the App's key pub with iss.
func New(pub *rsa.PublicKey, iss string) *Fake {
	f := &Fake{pub: pub, iss: iss, now: time.Now, inst: map[int64]*Installation{}, tokens: map[string]*Mint{}, codes: map[string]string{}, users: map[string]*user{}, refreshes: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// NewTLS starts the fake behind TLS (for git, whose credential helpers
// answer only for https); Client trusts it.
func NewTLS(pub *rsa.PublicKey, iss string) *Fake {
	f := &Fake{pub: pub, iss: iss, now: time.Now, inst: map[int64]*Installation{}, tokens: map[string]*Mint{}, codes: map[string]string{}, users: map[string]*user{}, refreshes: map[string]string{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	return f
}

// URL is the fake's base URL, both api.github.com's and github.com's.
func (f *Fake) URL() string { return f.srv.URL }

// Client trusts the fake's certificate.
func (f *Fake) Client() *http.Client { return f.srv.Client() }

// Server is the httptest server (its certificate, for git).
func (f *Fake) Server() *httptest.Server { return f.srv }

// Close stops it.
func (f *Fake) Close() { f.srv.Close() }

// SetNow sets the fake's clock.
func (f *Fake) SetNow(now func() time.Time) { f.mu.Lock(); f.now = now; f.mu.Unlock() }

// AddInstallation adds an installation.
func (f *Fake) AddInstallation(in Installation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := in
	f.inst[in.ID] = &cp
}

// RemoveInstallation uninstalls the App.
func (f *Fake) RemoveInstallation(id int64) { f.mu.Lock(); delete(f.inst, id); f.mu.Unlock() }

// AddCode makes code an install's code for login.
func (f *Fake) AddCode(code, login string) { f.mu.Lock(); f.codes[code] = login; f.mu.Unlock() }

// SetClient makes the fake require the App's client id and secret on
// /applications/{client_id} calls.
func (f *Fake) SetClient(id, secret string) {
	f.mu.Lock()
	f.clientID, f.clientSecret = id, secret
	f.mu.Unlock()
}

// Refreshes counts refresh-token exchanges.
func (f *Fake) Refreshes() int { f.mu.Lock(); defer f.mu.Unlock(); return f.refreshCount }

// RevokeAuthorization ends every user token, refresh token and child of
// login, as a user revoking the App on GitHub does.
func (f *Fake) RevokeAuthorization(login string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for t, u := range f.users {
		if u.login == login {
			delete(f.refreshes, u.refresh)
			delete(f.users, t)
		}
	}
	for t, m := range f.tokens {
		if m.User == login {
			delete(f.tokens, t)
		}
	}
}

// userOf is the live user token's login; f.mu is held.
func (f *Fake) userOf(tok string) (string, bool) {
	u := f.users[tok]
	if u == nil || !f.now().Before(u.expires) {
		return "", false
	}
	return u.login, true
}

// newUser makes a user token and refresh token for login; f.mu is held.
func (f *Fake) newUser(login string) (string, string) {
	f.n++
	tok := fmt.Sprintf("ghu_fake%d", f.n)
	ref := fmt.Sprintf("ghr_fake%d", f.n)
	f.users[tok] = &user{login: login, expires: f.now().Add(8 * time.Hour), refresh: ref}
	if !f.NoRefresh {
		f.refreshes[ref] = tok
	}
	return tok, ref
}

// clientOK checks an /applications/{client_id} call's basic auth; f.mu
// is held.
func (f *Fake) clientOK(r *http.Request) bool {
	if f.clientID == "" {
		return true
	}
	id, sec, ok := r.BasicAuth()
	return ok && id == f.clientID && sec == f.clientSecret && strings.HasPrefix(r.URL.Path, "/applications/"+f.clientID+"/")
}

// Mints are every installation token made, in order.
func (f *Fake) Mints() []Mint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Mint(nil), f.mints...)
}

// MemberTokens counts members-only tokens (owner checks).
func (f *Fake) MemberTokens() int { f.mu.Lock(); defer f.mu.Unlock(); return f.memberTokens }

// Revoked are the tokens revoked, in order.
func (f *Fake) Revoked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

// GitRequests are the git requests seen.
func (f *Fake) GitRequests() []GitRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]GitRequest(nil), f.gitAuth...)
}

// MCPCalls are the MCP methods called, as "method token-prefix".
func (f *Fake) MCPCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.mcpCalls...)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func msg(w http.ResponseWriter, status int, m string) {
	writeJSON(w, status, map[string]string{"message": m})
}

func bearer(r *http.Request) string {
	a := r.Header.Get("Authorization")
	for _, p := range []string{"Bearer ", "token "} {
		if strings.HasPrefix(a, p) {
			return strings.TrimPrefix(a, p)
		}
	}
	return ""
}

func (f *Fake) appOK(r *http.Request) bool {
	tok, err := jwt.Parse(bearer(r), func(*jwt.Token) (any, error) { return f.pub, nil },
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(f.iss), jwt.WithExpirationRequired(), jwt.WithTimeFunc(f.now))
	if err != nil || !tok.Valid {
		return false
	}
	exp, _ := tok.Claims.GetExpirationTime()
	iat, _ := tok.Claims.GetIssuedAt()
	return exp != nil && iat != nil && exp.Sub(iat.Time) <= 10*time.Minute
}

// liveToken returns the installation token's mint, unrevoked and
// unexpired; f.mu is held.
func (f *Fake) liveToken(r *http.Request) *Mint {
	m := f.tokens[bearer(r)]
	if m == nil || !f.now().Before(m.Expires) {
		return nil
	}
	return m
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/app/installations/") && strings.HasSuffix(p, "/access_tokens"):
		f.mint(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "/app/installations/"), "/access_tokens"))
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/app/installations/"):
		if !f.appOK(r) {
			msg(w, 401, "A JSON web token could not be decoded")
			return
		}
		id, _ := strconv.ParseInt(strings.TrimPrefix(p, "/app/installations/"), 10, 64)
		f.mu.Lock()
		in := f.inst[id]
		f.mu.Unlock()
		if in == nil {
			msg(w, 404, "Not Found")
			return
		}
		typ := "User"
		if in.Org {
			typ = "Organization"
		}
		writeJSON(w, 200, map[string]any{"id": in.ID, "account": map[string]any{"login": in.Account, "type": typ}, "repository_selection": "selected", "suspended_at": nil})
	case r.Method == http.MethodGet && p == "/installation/repositories":
		f.mu.Lock()
		m := f.liveToken(r)
		var repos []string
		if m != nil && f.inst[m.Installation] != nil {
			repos = append(repos, m.Repositories...)
		}
		f.mu.Unlock()
		if m == nil {
			msg(w, 401, "Bad credentials")
			return
		}
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if per <= 0 || per > 100 {
			per = 30
		}
		if page <= 0 {
			page = 1
		}
		var out []map[string]any
		for i := (page - 1) * per; i < len(repos) && i < page*per; i++ {
			out = append(out, map[string]any{"full_name": repos[i]})
		}
		writeJSON(w, 200, map[string]any{"total_count": len(repos), "repositories": out})
	case r.Method == http.MethodDelete && p == "/installation/token":
		f.mu.Lock()
		m := f.liveToken(r)
		if m != nil {
			delete(f.tokens, m.Token)
			if !m.membersOnly {
				f.revoked = append(f.revoked, m.Token)
			}
		}
		f.mu.Unlock()
		if m == nil {
			msg(w, 401, "Bad credentials")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && p == "/login/oauth/access_token":
		_ = r.ParseForm()
		f.mu.Lock()
		var login string
		var ok bool
		if r.Form.Get("grant_type") == "refresh_token" {
			old, found := f.refreshes[r.Form.Get("refresh_token")]
			delete(f.refreshes, r.Form.Get("refresh_token"))
			if found && f.users[old] != nil {
				login, ok = f.users[old].login, true
				delete(f.users, old)
				f.refreshCount++
				if f.KillChildrenOnRefresh {
					for t, m := range f.tokens {
						if m.parent == old {
							delete(f.tokens, t)
						}
					}
				}
			}
			if !ok {
				f.mu.Unlock()
				writeJSON(w, 200, map[string]string{"error": "bad_refresh_token"})
				return
			}
		} else {
			login, ok = f.codes[r.Form.Get("code")]
			delete(f.codes, r.Form.Get("code"))
			if !ok {
				f.mu.Unlock()
				writeJSON(w, 200, map[string]string{"error": "bad_verification_code"})
				return
			}
		}
		tok, ref := f.newUser(login)
		noRefresh := f.NoRefresh
		f.mu.Unlock()
		out := map[string]any{"access_token": tok, "token_type": "bearer", "expires_in": 28800}
		if !noRefresh {
			out["refresh_token"], out["refresh_token_expires_in"] = ref, 15897600
		}
		writeJSON(w, 200, out)
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/applications/") && strings.HasSuffix(p, "/token/scoped"):
		f.scoped(w, r)
	case r.Method == http.MethodGet && p == "/user/installations":
		f.mu.Lock()
		login, ok := f.userOf(bearer(r))
		var out []map[string]any
		for _, in := range f.inst {
			for _, u := range in.Users {
				if ok && u == login {
					out = append(out, map[string]any{"id": in.ID})
				}
			}
		}
		f.mu.Unlock()
		if !ok {
			msg(w, 401, "Bad credentials")
			return
		}
		writeJSON(w, 200, map[string]any{"total_count": len(out), "installations": out})
	case r.Method == http.MethodGet && p == "/user":
		f.mu.Lock()
		login, ok := f.userOf(bearer(r))
		if !ok {
			if m := f.liveToken(r); m != nil && m.User != "" {
				login, ok = m.User, true
			}
		}
		f.mu.Unlock()
		if !ok {
			msg(w, 401, "Bad credentials")
			return
		}
		writeJSON(w, 200, map[string]any{"login": login})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/user/memberships/orgs/"):
		org := strings.TrimPrefix(p, "/user/memberships/orgs/")
		f.mu.Lock()
		login, ok := f.userOf(bearer(r))
		role, perm := "", false
		for _, in := range f.inst {
			if in.Org && in.Account == org {
				perm = perm || in.Permissions["members"] != ""
				if contains(in.Users, login) {
					role = "member"
					if contains(in.Admins, login) {
						role = "admin"
					}
				}
			}
		}
		f.mu.Unlock()
		if !ok {
			msg(w, 401, "Bad credentials")
			return
		}
		if !perm {
			// A user token of the App reads memberships only with the
			// App's Organization "Members: read".
			msg(w, 403, "Resource not accessible by integration")
			return
		}
		if role == "" {
			msg(w, 404, "Not Found")
			return
		}
		writeJSON(w, 200, map[string]any{"state": "active", "role": role, "organization": map[string]any{"login": org}})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/orgs/") && strings.Contains(p, "/memberships/"):
		parts := strings.Split(strings.TrimPrefix(p, "/orgs/"), "/memberships/")
		f.mu.Lock()
		m := f.liveToken(r)
		var in *Installation
		if m != nil {
			in = f.inst[m.Installation]
		}
		f.mu.Unlock()
		if m == nil || in == nil {
			msg(w, 401, "Bad credentials")
			return
		}
		if m.Permissions["members"] == "" || !in.Org || in.Account != parts[0] {
			msg(w, 403, "Resource not accessible by integration")
			return
		}
		if !contains(in.Users, parts[1]) {
			msg(w, 404, "Not Found")
			return
		}
		role := "member"
		if contains(in.Admins, parts[1]) {
			role = "admin"
		}
		writeJSON(w, 200, map[string]any{"state": "active", "role": role})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/user/installations/") && strings.HasSuffix(p, "/repositories"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/user/installations/"), "/repositories"), 10, 64)
		f.mu.Lock()
		login, ok := f.userOf(bearer(r))
		in := f.inst[id]
		var out []map[string]any
		if ok && in != nil && contains(in.Users, login) {
			for i, repo := range in.Repositories {
				a := in.access(login, repo)
				if a == "" {
					continue
				}
				out = append(out, map[string]any{"id": RepoID(i), "full_name": repo, "permissions": map[string]bool{"pull": true, "push": a == "push"}})
			}
		}
		f.mu.Unlock()
		if !ok {
			msg(w, 401, "Bad credentials")
			return
		}
		if in == nil || !contains(in.Users, login) {
			msg(w, 404, "Not Found")
			return
		}
		// GitHub pages this list (per_page at most 100, 30 by default).
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if per <= 0 || per > 100 {
			per = 30
		}
		if page <= 0 {
			page = 1
		}
		total := len(out)
		lo, hi := min((page-1)*per, total), min(page*per, total)
		writeJSON(w, 200, map[string]any{"total_count": total, "repositories": out[lo:hi]})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/applications/") && strings.HasSuffix(p, "/token"):
		var b struct {
			AccessToken string `json:"access_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		if !f.clientOK(r) {
			f.mu.Unlock()
			msg(w, 404, "Not Found")
			return
		}
		found := false
		if m := f.tokens[b.AccessToken]; m != nil && m.User != "" {
			delete(f.tokens, b.AccessToken)
			f.revoked = append(f.revoked, b.AccessToken)
			found = true
		}
		if u := f.users[b.AccessToken]; u != nil {
			delete(f.users, b.AccessToken)
			f.UserTokensRevoked++
			found = true
		}
		f.mu.Unlock()
		if !found {
			msg(w, 404, "Not Found")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(p, "/mcp"):
		f.mcp(w, r)
	case strings.HasSuffix(p, "/info/refs"):
		f.git(w, r)
	default:
		msg(w, 404, "Not Found")
	}
}

func (f *Fake) mint(w http.ResponseWriter, r *http.Request, idStr string) {
	if !f.appOK(r) {
		msg(w, 401, "A JSON web token could not be decoded")
		return
	}
	id, _ := strconv.ParseInt(idStr, 10, 64)
	var body struct {
		Permissions   map[string]string `json:"permissions"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.inst[id]
	if in == nil {
		msg(w, 404, "Not Found")
		return
	}
	for k, v := range body.Permissions {
		g := in.Permissions[k]
		if g == "" || (v == "write" && g != "write") {
			msg(w, 422, "The permissions requested are not granted to this installation.")
			return
		}
	}
	repos := append([]string(nil), in.Repositories...)
	if len(body.RepositoryIDs) > 0 {
		if len(body.RepositoryIDs) > 500 {
			msg(w, 422, "Too many repository_ids.")
			return
		}
		repos = nil
		for _, rid := range body.RepositoryIDs {
			i := int(rid - 1000)
			if i < 0 || i >= len(in.Repositories) {
				msg(w, 422, "There is at least one repository that does not exist or is not accessible to the parent installation.")
				return
			}
			repos = append(repos, in.Repositories[i])
		}
	}
	f.n++
	m := &Mint{Installation: id, Token: fmt.Sprintf("ghs_fake%04d", f.n), Permissions: body.Permissions, Expires: f.now().Add(time.Hour).UTC().Truncate(time.Second), Repositories: repos}
	f.tokens[m.Token] = m
	if len(body.Permissions) == 1 && body.Permissions["members"] != "" {
		m.membersOnly = true
		// A members-only token (the organisation owner check) reaches no
		// repository: kept out of Mints.
		f.memberTokens++
	} else {
		f.mints = append(f.mints, *m)
	}
	writeJSON(w, 201, map[string]any{"token": m.Token, "expires_at": m.Expires.Format(time.RFC3339), "permissions": m.Permissions, "repository_selection": "selected"})
}

// scoped makes a child of a live user token (POST
// /applications/{client_id}/token/scoped): the target account's
// installation the user can see, the repositories by id, each one the user
// reaches, and permissions the installation was granted. The child acts
// as the user and expires with its parent.
func (f *Fake) scoped(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccessToken   string            `json:"access_token"`
		Target        string            `json:"target"`
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.clientOK(r) {
		msg(w, 404, "Not Found")
		return
	}
	login, ok := f.userOf(body.AccessToken)
	if !ok {
		msg(w, 404, "Not Found")
		return
	}
	var in *Installation
	for _, x := range f.inst {
		if strings.EqualFold(x.Account, body.Target) && contains(x.Users, login) {
			in = x
		}
	}
	if in == nil {
		msg(w, 422, "The target is not accessible.")
		return
	}
	for k, v := range body.Permissions {
		g := in.Permissions[k]
		if g == "" || (v == "write" && g != "write") {
			msg(w, 422, "The permissions requested are not granted to this installation.")
			return
		}
	}
	if len(body.RepositoryIDs) > 50 {
		msg(w, 422, fmt.Sprintf("Invalid request.\n\nNo more than 50 items are allowed; %d were supplied.", len(body.RepositoryIDs)))
		return
	}
	var repos []string
	if len(body.RepositoryIDs) == 0 {
		// No ids: every repository the user reaches in the target.
		for _, name := range in.Repositories {
			if in.access(login, name) != "" {
				repos = append(repos, name)
			}
		}
	}
	for _, rid := range body.RepositoryIDs {
		i := int(rid - 1000)
		if i < 0 || i >= len(in.Repositories) || in.access(login, in.Repositories[i]) == "" {
			msg(w, 422, "There is at least one repository that does not exist or is not accessible.")
			return
		}
		repos = append(repos, in.Repositories[i])
	}
	f.n++
	m := &Mint{Installation: in.ID, Token: fmt.Sprintf("ghu_child%04d", f.n), Permissions: body.Permissions,
		Expires: f.users[body.AccessToken].expires.UTC().Truncate(time.Second), Repositories: repos, User: login, parent: body.AccessToken}
	f.tokens[m.Token] = m
	f.mints = append(f.mints, *m)
	writeJSON(w, 201, map[string]any{"token": m.Token, "expires_at": m.Expires.Format(time.RFC3339), "permissions": m.Permissions})
}

// mcp answers initialize, notifications/initialized and tools/list for a
// live installation token, and 401 with WWW-Authenticate otherwise, as
// GitHub's remote server answers an anonymous client.
func (f *Fake) mcp(w http.ResponseWriter, r *http.Request) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&m)
	f.mu.Lock()
	t := f.liveToken(r)
	if _, ok := f.userOf(bearer(r)); ok && t == nil {
		t = &Mint{Token: bearer(r)}
	}
	pre := bearer(r)
	if len(pre) > 8 {
		pre = pre[:8]
	}
	f.mcpCalls = append(f.mcpCalls, m.Method+" "+pre)
	f.mu.Unlock()
	if t == nil {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+f.srv.URL+`/.well-known/oauth-protected-resource/mcp/"`)
		msg(w, 401, "bad credentials")
		return
	}
	w.Header().Set("Mcp-Session-Id", "fake-session")
	switch m.Method {
	case "initialize":
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "github-mcp-server", "version": "fake"}}})
	case "tools/list":
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"tools": []map[string]any{
			{"name": "get_file_contents", "inputSchema": map[string]any{"type": "object"}},
			{"name": "create_pull_request", "inputSchema": map[string]any{"type": "object"}},
		}}})
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// git answers info/refs: 401 with a Basic challenge until a credential
// comes, then records it and answers 403 (the fake keeps no repository),
// which ends git's attempt after the credential was used.
func (f *Fake) git(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/info/refs"), ".git")
	gr := GitRequest{Repo: repo, Service: r.URL.Query().Get("service")}
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Basic ") {
		b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
		gr.Username, gr.Password, _ = strings.Cut(string(b), ":")
	}
	f.mu.Lock()
	f.gitAuth = append(f.gitAuth, gr)
	f.mu.Unlock()
	if gr.Username == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte("recorded\n"))
}

// Repos returns an installation's repositories sorted, for assertions.
func (f *Fake) Repos(id int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.inst[id]
	if in == nil {
		return nil
	}
	out := append([]string(nil), in.Repositories...)
	sort.Strings(out)
	return out
}
