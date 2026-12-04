// Package sts is a fake AWS STS that answers AssumeRoleWithWebIdentity as
// AWS documents it, for the connectors' federation tests (DECISIONS
// I-1854, critic F1). Each role has a trust policy pinned with
// StringEquals on `<provider>:aud` and `<provider>:sub`; the token's
// signature is checked against the issuer's JWKS, fetched over HTTP, with
// github.com/golang-jwt/jwt, a library independent of the issuer's own
// code. A token whose sub is not the role's gets AccessDenied, as AWS
// answers it.
package sts

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/heracraft/repose/internal/api/oidc"
)

// Trust is one role's trust policy.
type Trust struct {
	Issuer string // the OIDC provider's URL
	Aud    string
	Sub    string
}

// Fake is the fake STS.
type Fake struct {
	srv *httptest.Server
	hc  *http.Client

	mu    sync.Mutex
	roles map[string]Trust
	calls []Call
}

// Call is one AssumeRoleWithWebIdentity the fake answered.
type Call struct {
	RoleArn string
	Sub     string
	OK      bool
	Code    string
	// Policy is the session policy the call carried, "" for none;
	// Seconds its DurationSeconds (DECISIONS I-1914).
	Policy  string
	Seconds int
}

// New starts a fake STS; jwksClient fetches the issuer's JWKS (nil uses
// http.DefaultClient).
func New(jwksClient *http.Client) *Fake {
	if jwksClient == nil {
		jwksClient = http.DefaultClient
	}
	f := &Fake{roles: map[string]Trust{}, hc: jwksClient}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// URL is the endpoint, as STS's https://sts.amazonaws.com/.
func (f *Fake) URL() string { return f.srv.URL + "/" }

// Close stops it.
func (f *Fake) Close() { f.srv.Close() }

// AddRole sets roleArn's trust policy.
func (f *Fake) AddRole(roleArn string, t Trust) {
	f.mu.Lock()
	f.roles[roleArn] = t
	f.mu.Unlock()
}

// Calls are every call answered.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

type errorResponse struct {
	XMLName xml.Name `xml:"ErrorResponse"`
	Error   struct {
		Type    string `xml:"Type"`
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Error"`
}

func (f *Fake) deny(w http.ResponseWriter, c Call, status int, code, msg string) {
	c.Code = code
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	var e errorResponse
	e.Error.Type, e.Error.Code, e.Error.Message = "Sender", code, msg
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(status)
	_ = xml.NewEncoder(w).Encode(e)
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
	_ = r.ParseForm()
	if r.Form.Get("Action") != "AssumeRoleWithWebIdentity" {
		f.deny(w, Call{}, 400, "InvalidAction", "unknown action")
		return
	}
	role, tok := r.Form.Get("RoleArn"), r.Form.Get("WebIdentityToken")
	secs, _ := strconv.Atoi(r.Form.Get("DurationSeconds"))
	if secs == 0 {
		secs = 3600
	}
	c := Call{RoleArn: role, Policy: r.Form.Get("Policy"), Seconds: secs}
	f.mu.Lock()
	trust, ok := f.roles[role]
	f.mu.Unlock()
	if !ok {
		f.deny(w, c, 403, "AccessDenied", "Not authorized to perform sts:AssumeRoleWithWebIdentity")
		return
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(tok, claims, f.keyFor(trust.Issuer),
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(trust.Issuer), jwt.WithAudience(trust.Aud), jwt.WithExpirationRequired())
	if err != nil {
		f.deny(w, c, 400, "InvalidIdentityToken", "The web identity token that was passed could not be validated by AWS.")
		return
	}
	sub, _ := claims["sub"].(string)
	c.Sub = sub
	if sub != trust.Sub {
		f.deny(w, c, 403, "AccessDenied", "Not authorized to perform sts:AssumeRoleWithWebIdentity")
		return
	}
	c.OK = true
	f.mu.Lock()
	f.calls = append(f.calls, c)
	n := len(f.calls)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	exp := time.Now().Add(time.Duration(secs) * time.Second).UTC().Format(time.RFC3339)
	_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleWithWebIdentityResult><SubjectFromWebIdentityToken>%s</SubjectFromWebIdentityToken><Credentials><AccessKeyId>ASIAFAKE%d</AccessKeyId><SecretAccessKey>fake</SecretAccessKey><SessionToken>fake</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`, sub, n, exp)
}
