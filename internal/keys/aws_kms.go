package keys

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
)

// KMSClient is the subset of *kms.Client used by the AWS KMS key backends.
// Tests substitute an in-memory implementation.
type KMSClient interface {
	DescribeKey(ctx context.Context, params *kms.DescribeKeyInput, optFns ...func(*kms.Options)) (*kms.DescribeKeyOutput, error)
	Encrypt(ctx context.Context, params *kms.EncryptInput, optFns ...func(*kms.Options)) (*kms.EncryptOutput, error)
	Decrypt(ctx context.Context, params *kms.DecryptInput, optFns ...func(*kms.Options)) (*kms.DecryptOutput, error)
	GetPublicKey(ctx context.Context, params *kms.GetPublicKeyInput, optFns ...func(*kms.Options)) (*kms.GetPublicKeyOutput, error)
	Sign(ctx context.Context, params *kms.SignInput, optFns ...func(*kms.Options)) (*kms.SignOutput, error)
}

// NewAWSKMSClient builds an AWS SDK v2 KMS client using the default AWS
// credential chain (environment variables, shared config, etc.).
func NewAWSKMSClient(ctx context.Context, region string) (*kms.Client, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if strings.TrimSpace(region) != "" {
		opts = append(opts, awsconfig.WithRegion(strings.TrimSpace(region)))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("keys: load aws config: %w", err)
	}
	return kms.NewFromConfig(cfg), nil
}

// kmsKeyResolver resolves any configured key identifier (alias, ARN, or UUID)
// via kms:DescribeKey once and caches the immutable KeyId UUID so
// CurrentVersion and Wrap always return the identical "aws-kms:<key-uuid>".
type kmsKeyResolver struct {
	client KMSClient
	keyRef string

	mu   sync.Mutex
	uuid string
}

func (r *kmsKeyResolver) resolveUUID(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.uuid != "" {
		u := r.uuid
		r.mu.Unlock()
		return u, nil
	}
	r.mu.Unlock()

	out, err := r.client.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: aws.String(r.keyRef)})
	if err != nil {
		return "", wrapKMSError("describe key", err)
	}
	if out.KeyMetadata == nil || out.KeyMetadata.KeyId == nil || *out.KeyMetadata.KeyId == "" {
		return "", errors.New("keys: aws kms describe key returned empty KeyId")
	}
	u := normalizeKMSKeyUUID(*out.KeyMetadata.KeyId)
	if u == "" {
		return "", errors.New("keys: aws kms describe key returned invalid KeyId")
	}
	r.mu.Lock()
	r.uuid = u
	r.mu.Unlock()
	return u, nil
}

func normalizeKMSKeyUUID(raw string) string {
	raw = strings.TrimSpace(raw)
	if idx := strings.LastIndex(raw, ":key/"); idx >= 0 {
		raw = raw[idx+len(":key/"):]
	}
	return raw
}

func wrapKMSError(op string, err error) error {
	if err == nil {
		return nil
	}
	var notFound *kmstypes.NotFoundException
	var disabled *kmstypes.DisabledException
	var invalidUsage *kmstypes.InvalidKeyUsageException
	var invalidState *kmstypes.KMSInvalidStateException
	if errors.As(err, &notFound) || errors.As(err, &disabled) || errors.As(err, &invalidUsage) || errors.As(err, &invalidState) {
		return fmt.Errorf("keys: aws kms %s: %w: %w", op, ErrKeyGone, err)
	}
	return fmt.Errorf("keys: aws kms %s: %w", op, err)
}

func parseAWSKMSVersion(version string) (string, error) {
	prefix, id := SplitVersion(version)
	if prefix != BackendAWSKMS || id == "" {
		return "", fmt.Errorf("keys: aws-kms backend cannot unwrap version %q", version)
	}
	return id, nil
}

// AWSKMSSymmetric wraps and unwraps short secret keys (e.g. 32-byte DEKs)
// using an AWS KMS SYMMETRIC_DEFAULT key (kms:Encrypt / kms:Decrypt).
type AWSKMSSymmetric struct {
	res kmsKeyResolver
}

// NewAWSKMSSymmetric constructs a symmetric AWS KMS wrapper for keyID (alias,
// ARN, or key UUID).
func NewAWSKMSSymmetric(client KMSClient, keyID string) (*AWSKMSSymmetric, error) {
	if client == nil {
		return nil, errors.New("keys: aws kms client is required")
	}
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("keys: aws kms key id is required")
	}
	return &AWSKMSSymmetric{res: kmsKeyResolver{client: client, keyRef: strings.TrimSpace(keyID)}}, nil
}

// CurrentVersion resolves and returns canonical "aws-kms:<key-uuid>".
func (a *AWSKMSSymmetric) CurrentVersion(ctx context.Context) (string, error) {
	u, err := a.res.resolveUUID(ctx)
	if err != nil {
		return "", err
	}
	return PrefixAWSKMS + u, nil
}

// Wrap encrypts plaintext with AWS KMS and returns the ciphertext and the
// canonical "aws-kms:<key-uuid>" matching CurrentVersion.
func (a *AWSKMSSymmetric) Wrap(ctx context.Context, plaintext []byte) ([]byte, string, error) {
	u, err := a.res.resolveUUID(ctx)
	if err != nil {
		return nil, "", err
	}
	out, err := a.res.client.Encrypt(ctx, &kms.EncryptInput{
		KeyId:     aws.String(u),
		Plaintext: plaintext,
	})
	if err != nil {
		return nil, "", wrapKMSError("encrypt", err)
	}
	outUUID := u
	if out.KeyId != nil && *out.KeyId != "" {
		if parsed := normalizeKMSKeyUUID(*out.KeyId); parsed != "" {
			outUUID = parsed
		}
	}
	return out.CiphertextBlob, PrefixAWSKMS + outUUID, nil
}

// Unwrap decrypts a ciphertext wrapped under "aws-kms:<key-uuid>".
func (a *AWSKMSSymmetric) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	keyUUID, err := parseAWSKMSVersion(version)
	if err != nil {
		return nil, err
	}
	out, err := a.res.client.Decrypt(ctx, &kms.DecryptInput{
		KeyId:          aws.String(keyUUID),
		CiphertextBlob: wrapped,
	})
	if err != nil {
		return nil, wrapKMSError("decrypt", err)
	}
	return out.Plaintext, nil
}

// AWSKMSAsymmetric implements PublicWrapper using an AWS KMS RSA-3072
// ENCRYPT_DECRYPT key with RSAES_OAEP_SHA_256. Wrap encrypts locally with the
// public key fetched via kms:GetPublicKey (requiring only kms:DescribeKey,
// kms:GetPublicKey, and kms:Decrypt — never kms:Encrypt).
type AWSKMSAsymmetric struct {
	res kmsKeyResolver

	mu  sync.Mutex
	pub *rsa.PublicKey
	ver string
}

// NewAWSKMSAsymmetric constructs an asymmetric RSA-OAEP-SHA256 AWS KMS
// PublicWrapper (for fleet host park keys and connector-proxy seeds).
func NewAWSKMSAsymmetric(client KMSClient, keyID string) (*AWSKMSAsymmetric, error) {
	if client == nil {
		return nil, errors.New("keys: aws kms client is required")
	}
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("keys: aws kms key id is required")
	}
	return &AWSKMSAsymmetric{res: kmsKeyResolver{client: client, keyRef: strings.TrimSpace(keyID)}}, nil
}

// CurrentVersion resolves and returns canonical "aws-kms:<key-uuid>".
func (a *AWSKMSAsymmetric) CurrentVersion(ctx context.Context) (string, error) {
	u, err := a.res.resolveUUID(ctx)
	if err != nil {
		return "", err
	}
	return PrefixAWSKMS + u, nil
}

// PublicKey fetches (and caches) the RSA public key and canonical version.
func (a *AWSKMSAsymmetric) PublicKey(ctx context.Context) (*rsa.PublicKey, string, error) {
	a.mu.Lock()
	if a.pub != nil && a.ver != "" {
		pub, ver := a.pub, a.ver
		a.mu.Unlock()
		return pub, ver, nil
	}
	a.mu.Unlock()

	u, err := a.res.resolveUUID(ctx)
	if err != nil {
		return nil, "", err
	}
	out, err := a.res.client.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: aws.String(u)})
	if err != nil {
		return nil, "", wrapKMSError("get public key", err)
	}
	pub, err := parseRSAPublicKeyDER(out.PublicKey)
	if err != nil {
		return nil, "", err
	}
	ver := PrefixAWSKMS + u
	a.mu.Lock()
	a.pub, a.ver = pub, ver
	a.mu.Unlock()
	return pub, ver, nil
}

// Wrap encrypts plaintext with RSA-OAEP-SHA256 under the key's RSA public half.
func (a *AWSKMSAsymmetric) Wrap(ctx context.Context, plaintext []byte) ([]byte, string, error) {
	pub, ver, err := a.PublicKey(ctx)
	if err != nil {
		return nil, "", err
	}
	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, plaintext, nil)
	if err != nil {
		return nil, "", fmt.Errorf("keys: rsa oaep wrap: %w", err)
	}
	return wrapped, ver, nil
}

// Unwrap calls kms:Decrypt with RSAES_OAEP_SHA_256 for the key UUID named in
// version ("aws-kms:<key-uuid>").
func (a *AWSKMSAsymmetric) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	keyUUID, err := parseAWSKMSVersion(version)
	if err != nil {
		return nil, err
	}
	out, err := a.res.client.Decrypt(ctx, &kms.DecryptInput{
		KeyId:               aws.String(keyUUID),
		CiphertextBlob:      wrapped,
		EncryptionAlgorithm: kmstypes.EncryptionAlgorithmSpecRsaesOaepSha256,
	})
	if err != nil {
		return nil, wrapKMSError("decrypt", err)
	}
	return out.Plaintext, nil
}

// AWSKMSSigner implements Signer using an AWS KMS RSA SIGN_VERIFY key with
// RSASSA_PKCS1_V1_5_SHA_256 (RS256) over SHA-256 digests.
type AWSKMSSigner struct {
	res kmsKeyResolver

	mu  sync.Mutex
	pub *rsa.PublicKey
	kid string
}

// NewAWSKMSSigner constructs an RS256 AWS KMS signer for OIDC tokens.
func NewAWSKMSSigner(client KMSClient, keyID string) (*AWSKMSSigner, error) {
	if client == nil {
		return nil, errors.New("keys: aws kms client is required")
	}
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("keys: aws kms key id is required")
	}
	return &AWSKMSSigner{res: kmsKeyResolver{client: client, keyRef: strings.TrimSpace(keyID)}}, nil
}

func (s *AWSKMSSigner) loadPublic(ctx context.Context) (*rsa.PublicKey, string, error) {
	s.mu.Lock()
	if s.pub != nil && s.kid != "" {
		pub, kid := s.pub, s.kid
		s.mu.Unlock()
		return pub, kid, nil
	}
	s.mu.Unlock()

	u, err := s.res.resolveUUID(ctx)
	if err != nil {
		return nil, "", err
	}
	out, err := s.res.client.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: aws.String(u)})
	if err != nil {
		return nil, "", wrapKMSError("get public key", err)
	}
	pub, err := parseRSAPublicKeyDER(out.PublicKey)
	if err != nil {
		return nil, "", err
	}
	kid := PrefixAWSKMS + u
	s.mu.Lock()
	s.pub, s.kid = pub, kid
	s.mu.Unlock()
	return pub, kid, nil
}

// PublicKeys returns this KMS key's public key and canonical kid.
func (s *AWSKMSSigner) PublicKeys(ctx context.Context) ([]PublicSignKey, error) {
	pub, kid, err := s.loadPublic(ctx)
	if err != nil {
		return nil, err
	}
	return []PublicSignKey{{KID: kid, Pub: pub}}, nil
}

// CurrentKID resolves and returns the canonical "aws-kms:<key-uuid>" kid.
func (s *AWSKMSSigner) CurrentKID(ctx context.Context) (string, error) {
	u, err := s.res.resolveUUID(ctx)
	if err != nil {
		return "", err
	}
	return PrefixAWSKMS + u, nil
}

// Sign signs a 32-byte SHA-256 digest using RSASSA_PKCS1_V1_5_SHA_256.
func (s *AWSKMSSigner) Sign(ctx context.Context, digest []byte) (string, []byte, error) {
	if len(digest) != sha256.Size {
		return "", nil, fmt.Errorf("keys: expected %d-byte sha256 digest, got %d", sha256.Size, len(digest))
	}
	u, err := s.res.resolveUUID(ctx)
	if err != nil {
		return "", nil, err
	}
	out, err := s.res.client.Sign(ctx, &kms.SignInput{
		KeyId:            aws.String(u),
		Message:          digest,
		MessageType:      kmstypes.MessageTypeDigest,
		SigningAlgorithm: kmstypes.SigningAlgorithmSpecRsassaPkcs1V15Sha256,
	})
	if err != nil {
		return "", nil, wrapKMSError("sign", err)
	}
	return PrefixAWSKMS + u, out.Signature, nil
}

func parseRSAPublicKeyDER(der []byte) (*rsa.PublicKey, error) {
	if len(der) == 0 {
		return nil, errors.New("keys: empty public key DER")
	}
	anyKey, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("keys: parse public key DER: %w", err)
	}
	pub, ok := anyKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("keys: public key is not RSA")
	}
	if pub.N.BitLen() < 2048 {
		return nil, fmt.Errorf("keys: RSA public key too small (%d bits)", pub.N.BitLen())
	}
	return pub, nil
}
