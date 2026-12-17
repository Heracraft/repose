package keys

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"sync"
)

// OfflineWrapper adapts a PublicWrapper to connproxy.Wrapper and park.Sealer
// by caching the primary RSA public key on Refresh and running RSA-OAEP-SHA256
// locally in Wrap without network calls. Unwrap routes through unwrap (which
// may be a MultiWrapper for cutover fallback).
type OfflineWrapper struct {
	pw     PublicWrapper
	unwrap Wrapper

	mu      sync.RWMutex
	pub     *rsa.PublicKey
	version string
}

// NewOfflineWrapper returns an OfflineWrapper backed by pw for both public-key
// wrapping and unwrapping.
func NewOfflineWrapper(pw PublicWrapper) (*OfflineWrapper, error) {
	return NewOfflineWrapperWithFallback(pw, pw)
}

// NewOfflineWrapperWithFallback returns an OfflineWrapper that caches pw's RSA
// public key for Wrap and routes Unwrap through unwrap (e.g. a MultiWrapper).
func NewOfflineWrapperWithFallback(pw PublicWrapper, unwrap Wrapper) (*OfflineWrapper, error) {
	if pw == nil {
		return nil, errors.New("keys: public wrapper is required")
	}
	if unwrap == nil {
		unwrap = pw
	}
	return &OfflineWrapper{pw: pw, unwrap: unwrap}, nil
}

// Refresh fetches and caches the primary RSA public key and canonical version.
func (o *OfflineWrapper) Refresh(ctx context.Context) error {
	pub, ver, err := o.pw.PublicKey(ctx)
	if err != nil {
		return err
	}
	if pub == nil || ver == "" {
		return errors.New("keys: public wrapper returned empty public key or version")
	}
	o.mu.Lock()
	o.pub = pub
	o.version = ver
	o.mu.Unlock()
	return nil
}

// Ready reports whether the RSA public key has been fetched.
func (o *OfflineWrapper) Ready() error {
	o.mu.RLock()
	ok := o.pub != nil && o.version != ""
	o.mu.RUnlock()
	if !ok {
		return errors.New("keys: public key not fetched yet")
	}
	return nil
}

// CurrentVersion returns the cached canonical version, or queries pw when not
// yet cached.
func (o *OfflineWrapper) CurrentVersion(ctx context.Context) (string, error) {
	o.mu.RLock()
	v := o.version
	o.mu.RUnlock()
	if v != "" {
		return v, nil
	}
	return o.pw.CurrentVersion(ctx)
}

// Wrap encrypts plaintext locally using RSA-OAEP-SHA256 with the cached RSA
// public key and returns the canonical version string.
func (o *OfflineWrapper) Wrap(plaintext []byte) ([]byte, string, error) {
	o.mu.RLock()
	pub, ver := o.pub, o.version
	o.mu.RUnlock()
	if pub == nil || ver == "" {
		return nil, "", errors.New("keys: public key not fetched yet")
	}
	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, plaintext, nil)
	if err != nil {
		return nil, "", err
	}
	return wrapped, ver, nil
}

// Unwrap decrypts wrapped using the configured unwrap backend.
func (o *OfflineWrapper) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	return o.unwrap.Unwrap(ctx, wrapped, version)
}
