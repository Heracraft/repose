package oidc_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/connectors"
)

// The issuer serves discovery and the JWKS, and a token it signs verifies
// with github.com/golang-jwt/jwt against the served JWKS, with the
// scope in the sub.
func TestIssuerTokenVerifiesWithAnIndependentLibrary(t *testing.T) {
	s, err := oidc.NewLocalSigner("k1")
	if err != nil {
		t.Fatal(err)
	}
	var iss *oidc.Issuer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { iss.Handler().ServeHTTP(w, r) }))
	defer srv.Close()
	iss = oidc.New(srv.URL, s)

	resp, err := http.Get(srv.URL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var disc map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&disc)
	_ = resp.Body.Close()
	if disc["issuer"] != srv.URL || disc["jwks_uri"] != srv.URL+"/jwks.json" {
		t.Fatalf("discovery %v", disc)
	}
	t.Logf("discovery: issuer=%v jwks_uri=%v algs=%v", disc["issuer"], disc["jwks_uri"], disc["id_token_signing_alg_values_supported"])

	sub := connectors.FederationSub("0193aaaa-0000-7000-8000-000000000001", "viewer")
	tok, exp, err := iss.Token(context.Background(), oidc.Claims{Sub: sub, Aud: "sts.amazonaws.com", Project: "p1", Guest: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(srv.URL + "/jwks.json")
	if err != nil {
		t.Fatal(err)
	}
	var set struct{ Keys []oidc.JWK }
	_ = json.NewDecoder(resp.Body).Decode(&set)
	_ = resp.Body.Close()
	if len(set.Keys) != 1 || set.Keys[0].Kid != "k1" || set.Keys[0].Alg != "RS256" {
		t.Fatalf("jwks %+v", set)
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(tok, claims, func(t *jwt.Token) (any, error) { return oidc.RSAFromJWK(set.Keys[0]) },
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(srv.URL), jwt.WithAudience("sts.amazonaws.com"), jwt.WithExpirationRequired())
	if err != nil || !parsed.Valid {
		t.Fatalf("verify: %v", err)
	}
	if claims["sub"] != "repose:connector:0193aaaa-0000-7000-8000-000000000001:scope:viewer" {
		t.Fatalf("sub %v", claims["sub"])
	}
	if int64(claims["exp"].(float64))-int64(claims["iat"].(float64)) != 3600 || exp.IsZero() {
		t.Fatalf("life %v", claims)
	}
	t.Logf("verified with golang-jwt: sub=%v aud=%v life=%ds kid=%v", claims["sub"], claims["aud"], int64(claims["exp"].(float64))-int64(claims["iat"].(float64)), parsed.Header["kid"])
	// A tampered token fails.
	if _, err := jwt.Parse(tok[:len(tok)-4]+"AAAA", func(t *jwt.Token) (any, error) { return oidc.RSAFromJWK(set.Keys[0]) }); err == nil {
		t.Fatal("tampered token verified")
	}
}
