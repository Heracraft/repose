// Package oidc makes repose an OpenID Connect issuer for connectors that
// federate (DECISIONS I-1854): AWS, Azure and GCP trust
// https://id.repose.run and exchange its short-lived tokens for their own
// credentials, so repose stores no cloud secret. The api serves the
// discovery document and the JWKS and signs each token with an RSA key
// that never leaves Key Vault (RS256, the one algorithm Entra has tested
// for federation). The scope is in the `sub`,
// repose:connector:<id>:scope:<scope>, because AWS cannot condition a
// trust policy on a custom claim (critic F1).
package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DefaultIssuer is the production issuer.
const DefaultIssuer = "https://id.repose.run"

// TokenLife is a token's life: 1 h (DECISIONS I-1854).
const TokenLife = time.Hour

// JWK is one RSA public key in a JWKS.
type JWK struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// Signer signs with an RSA key it never hands out.
type Signer interface {
	// Keys are every public key to publish: the signing key and any key
	// that will sign within a day.
	Keys(ctx context.Context) ([]JWK, error)
	// Sign signs the SHA-256 digest of input with the current key, RS256,
	// and names the key.
	Sign(ctx context.Context, digest []byte) (kid string, sig []byte, err error)
}

// Claims are one token's claims (proposal §10).
type Claims struct {
	Sub     string // connectors.FederationSub
	Aud     string // per cloud
	Project string // repose_project, for the provider's logs
	Guest   string // repose_guest
	// NotAfter caps exp: a grant's end, so no token outlives its grant
	// (critic cr-cn-api finding 7). Zero is no cap.
	NotAfter time.Time
}

// Issuer signs tokens and serves discovery.
type Issuer struct {
	URL    string
	Signer Signer
	Now    func() time.Time
}

// New returns an issuer at url signing with s.
func New(url string, s Signer) *Issuer {
	return &Issuer{URL: strings.TrimSuffix(url, "/"), Signer: s, Now: time.Now}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Token signs a token for c, living TokenLife. It holds ids only: the
// provider logs the `sub`.
func (i *Issuer) Token(ctx context.Context, c Claims) (string, time.Time, error) {
	if c.Sub == "" || c.Aud == "" {
		return "", time.Time{}, errors.New("oidc: sub and aud are required")
	}
	now := i.Now().UTC().Truncate(time.Second)
	exp := now.Add(TokenLife)
	if !c.NotAfter.IsZero() && c.NotAfter.Before(exp) {
		exp = c.NotAfter.UTC().Truncate(time.Second)
	}
	if !exp.After(now) {
		return "", time.Time{}, errors.New("oidc: the grant has ended")
	}
	keys, err := i.Signer.Keys(ctx)
	if err != nil || len(keys) == 0 {
		return "", time.Time{}, errors.New("oidc: no signing key")
	}
	payload := map[string]any{
		"iss": i.URL, "sub": c.Sub, "aud": c.Aud,
		"iat": now.Unix(), "nbf": now.Unix(), "exp": exp.Unix(),
	}
	if c.Project != "" {
		payload["repose_project"] = c.Project
	}
	if c.Guest != "" {
		payload["repose_guest"] = c.Guest
	}
	pb, err := json.Marshal(payload)
	if err != nil {
		return "", time.Time{}, err
	}
	// The kid in the header must be the key that signs; ask the signer
	// first with a digest of a header we cannot finish yet, so sign twice
	// is avoided: the signer names its current key up front.
	kid, err := currentKID(ctx, i.Signer)
	if err != nil {
		return "", time.Time{}, err
	}
	hb, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	input := b64(hb) + "." + b64(pb)
	d := sha256.Sum256([]byte(input))
	gotKID, sig, err := i.Signer.Sign(ctx, d[:])
	if err != nil {
		return "", time.Time{}, err
	}
	if gotKID != kid {
		return "", time.Time{}, errors.New("oidc: the signing key changed while signing; try again")
	}
	return input + "." + b64(sig), exp, nil
}

// currentKIDer is a Signer that can name its current key without signing.
type currentKIDer interface {
	CurrentKID(ctx context.Context) (string, error)
}

func currentKID(ctx context.Context, s Signer) (string, error) {
	if c, ok := s.(currentKIDer); ok {
		return c.CurrentKID(ctx)
	}
	return "", errors.New("oidc: signer cannot name its key")
}

// Discovery is the openid-configuration document.
func (i *Issuer) Discovery() map[string]any {
	return map[string]any{
		"issuer":                                i.URL,
		"jwks_uri":                              i.URL + "/jwks.json",
		"response_types_supported":              []string{"id_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"claims_supported":                      []string{"sub", "aud", "exp", "iat", "iss", "nbf", "repose_project", "repose_guest"},
	}
}

// Handler serves GET /.well-known/openid-configuration and GET /jwks.json.
// Mount it on the issuer's own host name; both answers are public and
// cacheable for five minutes.
func (i *Issuer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, i.Discovery())
	})
	jwksHandler := func(w http.ResponseWriter, r *http.Request) {
		keys, err := i.Signer.Keys(r.Context())
		if err != nil {
			http.Error(w, `{"error":"unavailable","message":"The key service did not answer."}`, http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]any{"keys": keys})
	}
	mux.HandleFunc("GET /jwks.json", jwksHandler)
	mux.HandleFunc("GET /.well-known/jwks.json", jwksHandler)
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(v)
}

// PublicJWK is k's public half as a JWK named kid.
func PublicJWK(kid string, k *rsa.PublicKey) JWK {
	return JWK{Kty: "RSA", Use: "sig", Alg: "RS256", Kid: kid, N: b64(k.N.Bytes()), E: b64(big.NewInt(int64(k.E)).Bytes())}
}

// RSAFromJWK reads a JWK back, for verifiers and tests.
func RSAFromJWK(j JWK) (*rsa.PublicKey, error) {
	n, err := base64.RawURLEncoding.DecodeString(j.N)
	if err != nil {
		return nil, err
	}
	e, err := base64.RawURLEncoding.DecodeString(j.E)
	if err != nil {
		return nil, err
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
}

// LocalSigner holds an RSA key in memory: tests and the dev api. The real
// one is AzureSigner.
type LocalSigner struct {
	mu  sync.Mutex
	kid string
	key *rsa.PrivateKey
}

// NewLocalSigner makes a 2048-bit key named kid.
func NewLocalSigner(kid string) (*LocalSigner, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return &LocalSigner{kid: kid, key: k}, nil
}

// Keys implements Signer.
func (l *LocalSigner) Keys(context.Context) ([]JWK, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return []JWK{PublicJWK(l.kid, &l.key.PublicKey)}, nil
}

// CurrentKID names the key.
func (l *LocalSigner) CurrentKID(context.Context) (string, error) { return l.kid, nil }

// Sign implements Signer.
func (l *LocalSigner) Sign(_ context.Context, digest []byte) (string, []byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sig, err := rsa.SignPKCS1v15(rand.Reader, l.key, crypto.SHA256, digest)
	return l.kid, sig, err
}
