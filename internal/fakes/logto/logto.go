// Package logto is an in-process Logto for the api's tests: it serves the
// OIDC JWKS, the client-credentials token endpoint and the Management API
// user lookup, and mints RS256 access tokens for any subject.
package logto

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// User is what the Management API returns for a subject.
type User struct {
	Email       string
	GithubLogin string
	Username    string
	// LegacyShape emits the flat details.login of older GitHub connectors
	// instead of rawData.userInfo.login (DECISIONS I-105).
	LegacyShape bool
	// Optional GitHub eligibility fields (DECISIONS I-2361). When zero/nil
	// on a non-legacy user, defaults to userId 42 with no created_at/repos
	// unless explicitly set so existing tests remain unaffected.
	GithubUserID      int64
	GithubCreatedAt   *time.Time
	GithubPublicRepos *int
	GithubPublicGists *int
	GithubType        string
	// OverrideUserInfoID, when non-zero, emits a mismatched rawData.userInfo.id
	// to test fail-closed handling.
	OverrideUserInfoID int64
}

// Fake is the server.
type Fake struct {
	Server   *httptest.Server
	key      *rsa.PrivateKey
	kid      string
	audience string
	mu       sync.Mutex
	users    map[string]User
	// JWKSDown makes the JWKS endpoint fail; MgmtDown the users endpoint.
	JWKSDown, MgmtDown bool
	jwksHits           int
}

// New starts the fake for the given API resource audience.
func New(audience string) *Fake {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic("fake logto: rsa keygen: " + err.Error()) // test fixture
	}
	f := &Fake{key: key, kid: "k1", audience: audience, users: map[string]User{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oidc/jwks", f.jwks)
	mux.HandleFunc("POST /oidc/token", f.token)
	mux.HandleFunc("GET /api/users/{id}", f.user)
	f.Server = httptest.NewServer(mux)
	return f
}

// Close stops the server.
func (f *Fake) Close() { f.Server.Close() }

// Issuer is the Logto endpoint, what LOGTO_ISSUER carries. As with real
// Logto, tokens carry iss = Issuer() + "/oidc" (DECISIONS I-85).
func (f *Fake) Issuer() string { return f.Server.URL }

// AddUser registers a subject's identity.
func (f *Fake) AddUser(sub string, u User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[sub] = u
}

// JWKSHits reports how often the JWKS was fetched.
func (f *Fake) JWKSHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jwksHits
}

// Token mints an access token for sub with the configured audience.
func (f *Fake) Token(sub string) string {
	return f.TokenWith(sub, f.audience, time.Hour)
}

// TokenWith mints a token with a chosen audience and lifetime.
func (f *Fake) TokenWith(sub, aud string, ttl time.Duration) string {
	claims := jwt.MapClaims{"sub": sub, "aud": aud, "iss": f.Issuer() + "/oidc", "exp": time.Now().Add(ttl).Unix(), "iat": time.Now().Unix()}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = f.kid
	s, err := tok.SignedString(f.key)
	if err != nil {
		panic("fake logto: sign: " + err.Error()) // test fixture
	}
	return s
}

// TokenWrongKey mints a token signed by an unknown key.
func (f *Fake) TokenWrongKey(sub string) string {
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	claims := jwt.MapClaims{"sub": sub, "aud": f.audience, "iss": f.Issuer() + "/oidc", "exp": time.Now().Add(time.Hour).Unix()}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = f.kid
	s, _ := tok.SignedString(other)
	return s
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *Fake) jwks(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.jwksHits++
	down := f.JWKSDown
	f.mu.Unlock()
	if down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	pub := f.key.PublicKey
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{ // test server
		"kty": "RSA", "kid": f.kid, "use": "sig", "alg": "RS256",
		"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "client_credentials" {
		http.Error(w, "bad grant", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "m2m-" + r.Form.Get("client_id"), "token_type": "Bearer", "expires_in": 3600}) // test server
}

func (f *Fake) user(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	u, ok := f.users[r.PathValue("id")]
	down := f.MgmtDown
	f.mu.Unlock()
	if down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer m2m-") {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{ // test server
		"id": r.PathValue("id"), "primaryEmail": u.Email, "username": u.Username,
		"identities": githubIdentity(u),
	})
}

// githubIdentity renders the identity the way Logto's GitHub connector
// stores it (verified against accounts.herakraft.co at the M2 gate,
// DECISIONS I-105): details {id, name, avatar, email, rawData} with the
// login only inside rawData.userInfo, GitHub's own user object. A User
// with LegacyShape emits the flat details.login of older connectors, and
// one with no GithubLogin has no github identity at all (an email
// sign-in).
func githubIdentity(u User) map[string]any {
	if u.GithubLogin == "" {
		return map[string]any{}
	}
	uid := u.GithubUserID
	if uid == 0 {
		uid = 42
	}
	uidStr := strconv.FormatInt(uid, 10)
	if u.LegacyShape {
		return map[string]any{"github": map[string]any{"userId": uidStr, "details": map[string]any{"login": u.GithubLogin, "email": u.Email}}}
	}
	infoID := uid
	if u.OverrideUserInfoID != 0 {
		infoID = u.OverrideUserInfoID
	}
	userInfo := map[string]any{
		"login":      u.GithubLogin,
		"id":         infoID,
		"name":       "Octo Cat",
		"email":      u.Email,
		"avatar_url": "https://avatars.githubusercontent.com/u/" + uidStr,
	}
	if u.GithubType != "" {
		userInfo["type"] = u.GithubType
	} else {
		userInfo["type"] = "User"
	}
	if u.GithubCreatedAt != nil {
		userInfo["created_at"] = u.GithubCreatedAt.UTC().Format(time.RFC3339)
	}
	if u.GithubPublicRepos != nil {
		userInfo["public_repos"] = *u.GithubPublicRepos
	}
	if u.GithubPublicGists != nil {
		userInfo["public_gists"] = *u.GithubPublicGists
	}
	return map[string]any{"github": map[string]any{"userId": uidStr, "details": map[string]any{
		"id": uidStr, "name": "Octo Cat", "avatar": "https://avatars.githubusercontent.com/u/" + uidStr, "email": u.Email,
		"rawData": map[string]any{
			"userInfo":   userInfo,
			"userEmails": []map[string]any{{"email": u.Email, "primary": true, "verified": true}},
		},
	}}}
}
