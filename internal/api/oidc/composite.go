package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// CompositeSigner signs with primary while publishing the deduplicated union of
// primary's JWKs, any extra live signers' JWKs (e.g. OIDC_EXTRA_KMS_KEY_ID
// pre-published >= PublishAhead / 24h before a cutover), and any static public
// JWKs (e.g. OIDC_EXTRA_JWKS_JSON kept for >= TokenLife / 1h after flipping
// primary so legacy cloud credentials can be removed immediately).
type CompositeSigner struct {
	primary   Signer
	extra     []Signer
	extraJWKs []JWK
}

// NewCompositeSigner combines primary with optional extra signers and static
// public JWKs.
func NewCompositeSigner(primary Signer, extra []Signer, extraJWKs []JWK) (*CompositeSigner, error) {
	if primary == nil {
		return nil, errors.New("oidc: primary signer is required")
	}
	var ex []Signer
	for _, s := range extra {
		if s != nil {
			ex = append(ex, s)
		}
	}
	jwks := make([]JWK, len(extraJWKs))
	copy(jwks, extraJWKs)
	return &CompositeSigner{
		primary:   primary,
		extra:     ex,
		extraJWKs: jwks,
	}, nil
}

// Keys returns the deduplicated union of primary's keys, extra signers' keys,
// and static extraJWKs (ordered primary first). Any signer error fails closed
// so a half-populated JWKS is never served during a key transition.
func (c *CompositeSigner) Keys(ctx context.Context) ([]JWK, error) {
	pkeys, err := c.primary.Keys(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(pkeys)+len(c.extraJWKs)+len(c.extra))
	out := make([]JWK, 0, len(pkeys)+len(c.extraJWKs)+len(c.extra))
	add := func(ks []JWK) {
		for _, k := range ks {
			if k.Kid == "" {
				continue
			}
			if _, ok := seen[k.Kid]; ok {
				continue
			}
			seen[k.Kid] = struct{}{}
			out = append(out, k)
		}
	}
	add(pkeys)
	for _, s := range c.extra {
		eks, err := s.Keys(ctx)
		if err != nil {
			return nil, fmt.Errorf("oidc: extra signer keys: %w", err)
		}
		add(eks)
	}
	add(c.extraJWKs)
	return out, nil
}

// CurrentKID delegates to primary.
func (c *CompositeSigner) CurrentKID(ctx context.Context) (string, error) {
	return currentKID(ctx, c.primary)
}

// Sign delegates to primary.
func (c *CompositeSigner) Sign(ctx context.Context, digest []byte) (string, []byte, error) {
	return c.primary.Sign(ctx, digest)
}

// ParseExtraJWKS parses OIDC_EXTRA_JWKS_JSON, accepting either a JWKS object
// (`{"keys":[...]}`) or a bare JSON array (`[...]`). Every entry is validated
// as a usable RSA public key so malformed config fails closed at startup.
func ParseExtraJWKS(raw string) ([]JWK, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var jwks []JWK
	switch trimmed[0] {
	case '{':
		var doc struct {
			Keys []JWK `json:"keys"`
		}
		if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
			return nil, fmt.Errorf("OIDC_EXTRA_JWKS_JSON: %w", err)
		}
		jwks = doc.Keys
	case '[':
		if err := json.Unmarshal([]byte(trimmed), &jwks); err != nil {
			return nil, fmt.Errorf("OIDC_EXTRA_JWKS_JSON: %w", err)
		}
	default:
		return nil, errors.New("OIDC_EXTRA_JWKS_JSON must be a JSON object {\"keys\":[...]} or array [...]")
	}
	for i := range jwks {
		k := &jwks[i]
		if k.Kty != "RSA" {
			return nil, fmt.Errorf("OIDC_EXTRA_JWKS_JSON[%d]: kty must be RSA (got %q)", i, k.Kty)
		}
		if strings.TrimSpace(k.Kid) == "" || strings.TrimSpace(k.N) == "" || strings.TrimSpace(k.E) == "" {
			return nil, fmt.Errorf("OIDC_EXTRA_JWKS_JSON[%d]: kid, n, and e are required", i)
		}
		pub, err := RSAFromJWK(*k)
		if err != nil {
			return nil, fmt.Errorf("OIDC_EXTRA_JWKS_JSON[%d]: %w", i, err)
		}
		if pub.N.BitLen() < 2048 || pub.E < 3 {
			return nil, fmt.Errorf("OIDC_EXTRA_JWKS_JSON[%d]: invalid RSA public key parameters", i)
		}
		if k.Use == "" {
			k.Use = "sig"
		}
		if k.Alg == "" {
			k.Alg = "RS256"
		}
	}
	return jwks, nil
}
