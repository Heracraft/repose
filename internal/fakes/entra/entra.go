// Package entra is a fake Microsoft Entra token endpoint for the Azure
// connector's tests (slice D, DECISIONS I-1854): the client credentials
// grant with a federated client_assertion, as Entra documents it. Each
// client id (an app registration or a managed identity) holds federated
// credentials {issuer, subject, audiences}; the assertion's signature is
// checked against the issuer's JWKS with github.com/golang-jwt/jwt, a
// library independent of the issuer's own code, and its sub must equal a
// credential's subject exactly (case-sensitive, no wildcard). A token no
// credential matches gets AADSTS700213, as Entra answers.
package entra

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

// Credential is one federated identity credential, as az takes it.
type Credential struct {
	Name      string   `json:"name"`
	Issuer    string   `json:"issuer"`
	Subject   string   `json:"subject"`
	Audiences []string `json:"audiences"`
}

// Call is one token request answered.
type Call struct {
	Tenant, ClientID, Sub string
	OK                    bool
	AADSTS                string
}

// Fake is the fake Entra.
type Fake struct {
	srv *httptest.Server
	hc  *http.Client

	mu    sync.Mutex
	creds map[string][]Credential // client id -> credentials
	calls []Call
}

// New starts a fake; jwksClient fetches issuers' JWKS (nil: the default).
func New(jwksClient *http.Client) *Fake {
	if jwksClient == nil {
		jwksClient = http.DefaultClient
	}
	f := &Fake{hc: jwksClient, creds: map[string][]Credential{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// URL is the authority, as https://login.microsoftonline.com.
func (f *Fake) URL() string { return f.srv.URL }

// Close stops it.
func (f *Fake) Close() { f.srv.Close() }

// AddCredential adds a federated credential to clientID. Like Entra, it
// accepts any subject; a wrong one shows only at the exchange. At most 20
// per identity.
func (f *Fake) AddCredential(clientID string, c Credential) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.creds[clientID]) >= 20 {
		return errors.New("an identity holds at most 20 federated credentials")
	}
	for _, x := range f.creds[clientID] {
		if x.Issuer == c.Issuer && x.Subject == c.Subject {
			return errors.New("issuer and subject already used on this identity")
		}
	}
	f.creds[clientID] = append(f.creds[clientID], c)
	return nil
}

// Calls are every call answered.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

func (f *Fake) fail(w http.ResponseWriter, c Call, code, desc string) {
	c.AADSTS = strings.SplitN(desc, ":", 2)[0]
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": code, "error_description": desc})
}

func (f *Fake) keyFor(iss string) jwt.Keyfunc {
	return func(t *jwt.Token) (any, error) {
		resp, err := f.hc.Get(iss + "/jwks.json")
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
		return nil, errors.New("no key " + kid)
	}
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	_ = r.ParseForm()
	c := Call{ClientID: r.Form.Get("client_id")}
	if len(parts) != 4 || parts[1] != "oauth2" || parts[3] != "token" || r.Form.Get("grant_type") != "client_credentials" ||
		r.Form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
		f.fail(w, c, "invalid_request", "AADSTS900144: The request body must contain the required parameters.")
		return
	}
	c.Tenant = parts[0]
	f.mu.Lock()
	creds := append([]Credential(nil), f.creds[c.ClientID]...)
	f.mu.Unlock()
	if len(creds) == 0 {
		f.fail(w, c, "unauthorized_client", "AADSTS700016: Application with identifier '"+c.ClientID+"' was not found in the directory.")
		return
	}
	assertion := r.Form.Get("client_assertion")
	unverified, _, err := jwt.NewParser().ParseUnverified(assertion, jwt.MapClaims{})
	if err != nil {
		f.fail(w, c, "invalid_client", "AADSTS50027: JWT token is invalid or malformed.")
		return
	}
	iss, _ := unverified.Claims.GetIssuer()
	sub, _ := unverified.Claims.GetSubject()
	c.Sub = sub
	for _, cr := range creds {
		if cr.Issuer != iss || cr.Subject != sub {
			continue
		}
		claims := jwt.MapClaims{}
		opts := []jwt.ParserOption{jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(cr.Issuer), jwt.WithExpirationRequired()}
		if len(cr.Audiences) > 0 {
			opts = append(opts, jwt.WithAudience(cr.Audiences[0]))
		}
		if _, err := jwt.ParseWithClaims(assertion, claims, f.keyFor(cr.Issuer), opts...); err != nil {
			f.fail(w, c, "invalid_client", "AADSTS700212: No matching federated identity record found for presented assertion audience.")
			return
		}
		c.OK = true
		f.mu.Lock()
		f.calls = append(f.calls, c)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "expires_in": 3599, "access_token": "eyFAKE"})
		return
	}
	f.fail(w, c, "invalid_client", "AADSTS700213: No matching federated identity record found for presented assertion subject '"+sub+"'. Please note that matching is done using a case-sensitive comparison.")
}
