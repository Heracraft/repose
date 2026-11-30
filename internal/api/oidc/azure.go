package oidc

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azkeys"
)

// PublishAhead is how long a new key version is published before it signs
// (proposal §10): a verifier that caches the JWKS for a day still knows it.
const PublishAhead = 24 * time.Hour

// AzureSigner signs with an RSA key in Key Vault through its sign
// operation; the private key never leaves the vault. Every enabled
// version is published; the newest version older than PublishAhead signs
// (the oldest when none is that old, so a first key signs at once).
type AzureSigner struct {
	client  *azkeys.Client
	keyName string
	now     func() time.Time

	mu      sync.Mutex
	fetched time.Time
	keys    []azureKey
}

type azureKey struct {
	version string
	created time.Time
	jwk     JWK
}

// NewAzureSigner connects to the vault at vaultURL and signs with keyName.
func NewAzureSigner(vaultURL, keyName string, cred azcore.TokenCredential) (*AzureSigner, error) {
	if cred == nil {
		c, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("azure credential: %w", err)
		}
		cred = c
	}
	client, err := azkeys.NewClient(vaultURL, cred, nil)
	if err != nil {
		return nil, fmt.Errorf("key vault client: %w", err)
	}
	return &AzureSigner{client: client, keyName: keyName, now: time.Now}, nil
}

func (a *AzureSigner) load(ctx context.Context) ([]azureKey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.keys != nil && a.now().Sub(a.fetched) < 5*time.Minute {
		return a.keys, nil
	}
	var out []azureKey
	pager := a.client.NewListKeyPropertiesVersionsPager(a.keyName, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Value {
			if p.KID == nil || p.Attributes == nil || p.Attributes.Enabled == nil || !*p.Attributes.Enabled {
				continue
			}
			v := p.KID.Version()
			resp, err := a.client.GetKey(ctx, a.keyName, v, nil)
			if err != nil {
				return nil, err
			}
			if resp.Key == nil || len(resp.Key.N) == 0 {
				continue
			}
			created := time.Time{}
			if p.Attributes.Created != nil {
				created = *p.Attributes.Created
			}
			pub := PublicJWK(v, rsaPub(resp.Key.N, resp.Key.E))
			out = append(out, azureKey{version: v, created: created, jwk: pub})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("oidc: the signing key has no enabled version")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].created.Before(out[j].created) })
	a.keys, a.fetched = out, a.now()
	return out, nil
}

// Keys implements Signer.
func (a *AzureSigner) Keys(ctx context.Context) ([]JWK, error) {
	ks, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]JWK, len(ks))
	for i, k := range ks {
		out[i] = k.jwk
	}
	return out, nil
}

func (a *AzureSigner) current(ctx context.Context) (azureKey, error) {
	ks, err := a.load(ctx)
	if err != nil {
		return azureKey{}, err
	}
	cur := ks[0]
	for _, k := range ks {
		if a.now().Sub(k.created) >= PublishAhead {
			cur = k
		}
	}
	return cur, nil
}

// CurrentKID names the version that signs now.
func (a *AzureSigner) CurrentKID(ctx context.Context) (string, error) {
	k, err := a.current(ctx)
	return k.version, err
}

// Sign implements Signer.
func (a *AzureSigner) Sign(ctx context.Context, digest []byte) (string, []byte, error) {
	k, err := a.current(ctx)
	if err != nil {
		return "", nil, err
	}
	alg := azkeys.SignatureAlgorithmRS256
	resp, err := a.client.Sign(ctx, a.keyName, k.version, azkeys.SignParameters{Algorithm: &alg, Value: digest}, nil)
	if err != nil {
		return "", nil, err
	}
	return k.version, resp.Result, nil
}

func rsaPub(n, e []byte) *rsa.PublicKey {
	return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
}
