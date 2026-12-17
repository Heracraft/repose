// Package keys provides pluggable control-plane key wrapping and signing
// backends (DECISIONS I-2592, I-2594): AWS KMS, Azure Key Vault, and local
// per-purpose PEM files for self-hosters.
//
// Version strings are backend-prefixed and canonical:
//   - "aws-kms:<key-uuid>" (resolved once via kms:DescribeKey, never an alias)
//   - "file:<sha256-8hex>" (first 8 lowercase hex chars of SPKI SHA-256)
//   - "azure-kv:<version>" (or legacy unprefixed 32-hex Azure KV versions)
package keys

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Backend names accepted by KEY_BACKEND, OIDC_KEY_BACKEND, PARK_KEY_BACKEND,
// and CONNECTOR_PROXY_KEY_BACKEND.
const (
	BackendAWSKMS  = "aws-kms"
	BackendAzureKV = "azure-kv"
	BackendFile    = "file"
)

// Canonical version prefixes. Legacy Azure Key Vault rows stored unprefixed
// 32-hex versions, which SplitVersion classifies under prefix "".
const (
	PrefixAWSKMS  = "aws-kms:"
	PrefixFile    = "file:"
	PrefixAzureKV = "azure-kv:"
)

// Per-purpose subdirectories under KEY_FILE_DIR so DEK, OIDC, park, and
// connector-proxy keys never mix on disk.
const (
	PurposeDEK       = "dek"
	PurposeOIDC      = "oidc"
	PurposePark      = "park"
	PurposeConnector = "connector"
)

// AllPurposes lists every isolated key purpose directory created by InitDir.
var AllPurposes = []string{
	PurposeDEK,
	PurposeOIDC,
	PurposePark,
	PurposeConnector,
}

// ErrKeyGone indicates the wrapping key or version no longer exists or is
// disabled, so the ciphertext can never be unwrapped again. Transient network
// or permission errors must NOT wrap ErrKeyGone (DECISIONS I-1818).
var ErrKeyGone = errors.New("keys: wrapping key gone or disabled")

// Wrapper wraps and unwraps short secret keys (32-byte DEKs, 32-byte
// connector-proxy seeds, 64-byte park image keys). Its method set matches
// internal/api/secrets.KeyVault.
type Wrapper interface {
	Wrap(ctx context.Context, plaintext []byte) (wrapped []byte, version string, err error)
	Unwrap(ctx context.Context, wrapped []byte, version string) (plaintext []byte, err error)
	CurrentVersion(ctx context.Context) (string, error)
}

// PublicWrapper is a Wrapper backed by an asymmetric RSA key whose public
// half can be cached for offline encryption (connector-proxy seed wrap and
// hostd offline park wrap).
type PublicWrapper interface {
	Wrapper
	PublicKey(ctx context.Context) (pub *rsa.PublicKey, version string, err error)
}

// PublicSignKey pairs an RSA signing public key with its canonical JWK kid.
type PublicSignKey struct {
	KID string
	Pub *rsa.PublicKey
}

// Signer signs SHA-256 digests using RSASSA-PKCS1-v1_5 (RS256) and publishes
// every active/overlap RSA public key.
type Signer interface {
	PublicKeys(ctx context.Context) ([]PublicSignKey, error)
	CurrentKID(ctx context.Context) (string, error)
	Sign(ctx context.Context, digest []byte) (kid string, sig []byte, err error)
}

// SplitVersion parses a version string into its backend prefix ("aws-kms",
// "file", "azure-kv", or "" for legacy unprefixed versions) and remainder.
func SplitVersion(version string) (backend, id string) {
	switch {
	case strings.HasPrefix(version, PrefixAWSKMS):
		return BackendAWSKMS, strings.TrimPrefix(version, PrefixAWSKMS)
	case strings.HasPrefix(version, PrefixFile):
		return BackendFile, strings.TrimPrefix(version, PrefixFile)
	case strings.HasPrefix(version, PrefixAzureKV):
		return BackendAzureKV, strings.TrimPrefix(version, PrefixAzureKV)
	default:
		return "", version
	}
}

// PurposeDir returns the isolated subdirectory for purpose under baseDir.
func PurposeDir(baseDir, purpose string) (string, error) {
	if strings.TrimSpace(baseDir) == "" {
		return "", errors.New("keys: base key directory is empty")
	}
	switch purpose {
	case PurposeDEK, PurposeOIDC, PurposePark, PurposeConnector:
		return filepath.Join(baseDir, purpose), nil
	default:
		return "", fmt.Errorf("keys: unknown key purpose %q", purpose)
	}
}

// Wipe overwrites a byte slice in place to clear key material from memory.
func Wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
