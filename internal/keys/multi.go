package keys

import (
	"context"
	"crypto/rsa"
	"errors"
)

// MultiWrapper wraps with primary and routes Unwrap by version prefix
// ("aws-kms", "file", "azure-kv", or "" for legacy unprefixed versions).
type MultiWrapper struct {
	primary   Wrapper
	fallbacks map[string]Wrapper
}

// NewMultiWrapper builds a MultiWrapper that always wraps and reports
// CurrentVersion via primary, while routing Unwrap for any prefix registered
// in fallbacks to that fallback wrapper.
func NewMultiWrapper(primary Wrapper, fallbacks map[string]Wrapper) (*MultiWrapper, error) {
	if primary == nil {
		return nil, errors.New("keys: primary wrapper is required")
	}
	fb := make(map[string]Wrapper, len(fallbacks))
	for k, v := range fallbacks {
		if v != nil {
			fb[k] = v
		}
	}
	return &MultiWrapper{primary: primary, fallbacks: fb}, nil
}

// Wrap always wraps with the primary wrapper.
func (m *MultiWrapper) Wrap(ctx context.Context, plaintext []byte) ([]byte, string, error) {
	return m.primary.Wrap(ctx, plaintext)
}

// CurrentVersion returns the primary wrapper's canonical version string.
func (m *MultiWrapper) CurrentVersion(ctx context.Context) (string, error) {
	return m.primary.CurrentVersion(ctx)
}

// Unwrap routes by version prefix to a registered fallback wrapper, or falls
// back to primary when no fallback matches the prefix.
func (m *MultiWrapper) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	prefix, _ := SplitVersion(version)
	if fb, ok := m.fallbacks[prefix]; ok {
		return fb.Unwrap(ctx, wrapped, version)
	}
	return m.primary.Unwrap(ctx, wrapped, version)
}

// MultiPublicWrapper is a PublicWrapper whose PublicKey, Wrap, and
// CurrentVersion use primary while Unwrap routes across fallbacks by prefix.
type MultiPublicWrapper struct {
	*MultiWrapper
	primaryPub PublicWrapper
}

// NewMultiPublicWrapper builds a MultiPublicWrapper from a primary
// PublicWrapper and optional prefix-keyed unwrap fallbacks.
func NewMultiPublicWrapper(primary PublicWrapper, fallbacks map[string]Wrapper) (*MultiPublicWrapper, error) {
	if primary == nil {
		return nil, errors.New("keys: primary public wrapper is required")
	}
	mw, err := NewMultiWrapper(primary, fallbacks)
	if err != nil {
		return nil, err
	}
	return &MultiPublicWrapper{MultiWrapper: mw, primaryPub: primary}, nil
}

// PublicKey returns the primary wrapper's RSA public key and canonical version.
func (m *MultiPublicWrapper) PublicKey(ctx context.Context) (*rsa.PublicKey, string, error) {
	return m.primaryPub.PublicKey(ctx)
}
