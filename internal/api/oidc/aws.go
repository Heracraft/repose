package oidc

import (
	"context"

	"github.com/heracraft/repose/internal/keys"
)

// AWSSigner signs OIDC JWTs using an AWS KMS RSA SIGN_VERIFY key (RS256)
// through keys.AWSKMSSigner; the private key never leaves KMS.
type AWSSigner struct {
	inner *keys.AWSKMSSigner
}

// NewAWSSigner builds an AWSSigner using the default AWS credential chain.
func NewAWSSigner(ctx context.Context, region, keyID string) (*AWSSigner, error) {
	client, err := keys.NewAWSKMSClient(ctx, region)
	if err != nil {
		return nil, err
	}
	return NewAWSSignerWithClient(client, keyID)
}

// NewAWSSignerWithClient builds an AWSSigner backed by client (tests and shared
// KMS clients).
func NewAWSSignerWithClient(client keys.KMSClient, keyID string) (*AWSSigner, error) {
	inner, err := keys.NewAWSKMSSigner(client, keyID)
	if err != nil {
		return nil, err
	}
	return &AWSSigner{inner: inner}, nil
}

// Keys implements Signer.
func (a *AWSSigner) Keys(ctx context.Context) ([]JWK, error) {
	pks, err := a.inner.PublicKeys(ctx)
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
func (a *AWSSigner) CurrentKID(ctx context.Context) (string, error) {
	return a.inner.CurrentKID(ctx)
}

// Sign implements Signer.
func (a *AWSSigner) Sign(ctx context.Context, digest []byte) (string, []byte, error) {
	return a.inner.Sign(ctx, digest)
}
