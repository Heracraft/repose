// Package googlests is a fake Google Security Token Service for the GCP
// connector's tests (slice D, DECISIONS I-1854): the token exchange of
// workload identity federation, as Google documents it. Each provider
// (//iam.googleapis.com/projects/N/locations/global/workloadIdentityPools/P/providers/X)
// trusts one issuer; without allowed audiences it accepts only the
// provider's full resource URL as the token's aud. google.subject is the
// token's sub, at most 127 characters. The signature is checked against
// the issuer's JWKS with github.com/golang-jwt/jwt.
package googlests

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/golang-jwt/jwt/v5"

	"github.com/heracraft/repose/internal/api/oidc"
)

// Provider is one workload identity pool provider.
type Provider struct {
	Issuer           string
	AllowedAudiences []string // empty: https: + the provider's name
}

// Call is one exchange answered: the federated principal's subject.
type Call struct {
	Audience, Subject string
	OK                bool
	Code              string
}

// Fake is the fake STS.
type Fake struct {
	srv *httptest.Server
	hc  *http.Client

	mu        sync.Mutex
	providers map[string]Provider
	calls     []Call
}

// New starts a fake; jwksClient fetches issuers' JWKS (nil: the default).
func New(jwksClient *http.Client) *Fake {
	if jwksClient == nil {
		jwksClient = http.DefaultClient
	}
	f := &Fake{hc: jwksClient, providers: map[string]Provider{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// URL is the token endpoint, as https://sts.googleapis.com/v1/token.
func (f *Fake) URL() string { return f.srv.URL + "/v1/token" }

// Close stops it.
func (f *Fake) Close() { f.srv.Close() }

// AddProvider adds a provider by its //iam.googleapis.com/... name.
func (f *Fake) AddProvider(name string, p Provider) {
	f.mu.Lock()
	f.providers[name] = p
	f.mu.Unlock()
}

// Calls are every call answered.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

func (f *Fake) fail(w http.ResponseWriter, c Call, status int, code, desc string) {
	c.Code = code
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	c := Call{Audience: r.Form.Get("audience")}
	if r.URL.Path != "/v1/token" || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" ||
		r.Form.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:jwt" {
		f.fail(w, c, 400, "invalid_request", "bad request")
		return
	}
	f.mu.Lock()
	p, ok := f.providers[c.Audience]
	f.mu.Unlock()
	if !ok {
		f.fail(w, c, 400, "invalid_target", "The target service indicated by the \"audience\" parameters is invalid.")
		return
	}
	auds := p.AllowedAudiences
	if len(auds) == 0 {
		auds = []string{"https:" + c.Audience}
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(r.Form.Get("subject_token"), claims, func(t *jwt.Token) (any, error) {
		resp, err := f.hc.Get(p.Issuer + "/jwks.json")
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		var set struct {
			Keys []oidc.JWK `json:"keys"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
			return nil, err
		}
		kid, _ := t.Header["kid"].(string)
		for _, k := range set.Keys {
			if k.Kid == kid {
				return oidc.RSAFromJWK(k)
			}
		}
		return nil, errors.New("no key")
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(p.Issuer), jwt.WithExpirationRequired())
	if err != nil {
		f.fail(w, c, 400, "invalid_grant", "The provided token is invalid.")
		return
	}
	audOK := false
	got, _ := claims.GetAudience()
	for _, a := range got {
		for _, want := range auds {
			if a == want {
				audOK = true
			}
		}
	}
	if !audOK {
		f.fail(w, c, 400, "invalid_grant", "The audience in ID Token does not match the expected audience.")
		return
	}
	sub, _ := claims.GetSubject()
	c.Subject = sub
	if sub == "" || len(sub) > 127 {
		f.fail(w, c, 400, "invalid_grant", "The mapped attribute google.subject exceeds the 127 bytes limit.")
		return
	}
	c.OK = true
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.fake-" + strings.ReplaceAll(sub, ":", "-"), "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer", "expires_in": 3600})
}
