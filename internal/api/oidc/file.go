package oidc

import (
	"context"

	"github.com/heracraft/repose/internal/keys"
)

// FileSigner signs OIDC JWTs using RSA PEM files in <KEY_FILE_DIR>/oidc
// (self-hosted deployments). All .pem keys in the directory are published in
// Keys for zero-downtime rotation; Sign uses the deterministic primary key.
type FileSigner struct {
	inner *keys.FileSigner
}

// NewFileSigner loads OIDC signing keys from purposeDir.
func NewFileSigner(purposeDir string, opts keys.FileOptions) (*FileSigner, error) {
	inner, err := keys.NewFileSigner(purposeDir, opts)
	if err != nil {
		return nil, err
	}
	return &FileSigner{inner: inner}, nil
}

// Keys implements Signer.
func (f *FileSigner) Keys(ctx context.Context) ([]JWK, error) {
	pks, err := f.inner.PublicKeys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]JWK, 0, len(pks))
	for _, pk := range pks {
		out = append(out, PublicJWK(pk.KID, pk.Pub))
	}
	return out, nil
}

// CurrentKID implements currentKIDer.
func (f *FileSigner) CurrentKID(ctx context.Context) (string, error) {
	return f.inner.CurrentKID(ctx)
}

// Sign implements Signer.
func (f *FileSigner) Sign(ctx context.Context, digest []byte) (string, []byte, error) {
	return f.inner.Sign(ctx, digest)
}
