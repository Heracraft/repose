package keys

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azkeys"
)

// AzureKVWrapper implements both Wrapper and PublicWrapper against an RSA key
// in Azure Key Vault (RSA-OAEP-256). It returns canonical "azure-kv:<version>"
// strings and unwraps both "azure-kv:<version>" and legacy unprefixed 32-hex
// versions.
type AzureKVWrapper struct {
	client  *azkeys.Client
	keyName string
}

// NewAzureKVWrapper connects to vaultURL and uses keyName. When cred is nil,
// azidentity.NewDefaultAzureCredential is used.
func NewAzureKVWrapper(vaultURL, keyName string, cred azcore.TokenCredential) (*AzureKVWrapper, error) {
	if strings.TrimSpace(vaultURL) == "" {
		return nil, errors.New("keys: azure key vault url is required")
	}
	if strings.TrimSpace(keyName) == "" {
		return nil, errors.New("keys: azure key vault key name is required")
	}
	if cred == nil {
		c, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("keys: azure credential: %w", err)
		}
		cred = c
	}
	client, err := azkeys.NewClient(vaultURL, cred, nil)
	if err != nil {
		return nil, fmt.Errorf("keys: azure key vault client: %w", err)
	}
	return &AzureKVWrapper{client: client, keyName: keyName}, nil
}

// CurrentVersion returns canonical "azure-kv:<version>" for the key's current version.
func (a *AzureKVWrapper) CurrentVersion(ctx context.Context) (string, error) {
	resp, err := a.client.GetKey(ctx, a.keyName, "", nil)
	if err != nil {
		return "", wrapAzureKVError("get key", err)
	}
	if resp.Key == nil || resp.Key.KID == nil || resp.Key.KID.Version() == "" {
		return "", fmt.Errorf("keys: azure key vault key %s has no version", a.keyName)
	}
	return PrefixAzureKV + resp.Key.KID.Version(), nil
}

// PublicKey fetches the current RSA public key and canonical "azure-kv:<version>".
func (a *AzureKVWrapper) PublicKey(ctx context.Context) (*rsa.PublicKey, string, error) {
	resp, err := a.client.GetKey(ctx, a.keyName, "", nil)
	if err != nil {
		return nil, "", wrapAzureKVError("get key", err)
	}
	if resp.Key == nil || resp.Key.KID == nil || len(resp.Key.N) == 0 || len(resp.Key.E) == 0 {
		return nil, "", fmt.Errorf("keys: azure key vault key %s is not an RSA key", a.keyName)
	}
	pub := &rsa.PublicKey{
		N: new(big.Int).SetBytes(resp.Key.N),
		E: int(new(big.Int).SetBytes(resp.Key.E).Int64()),
	}
	return pub, PrefixAzureKV + resp.Key.KID.Version(), nil
}

// Wrap wraps plaintext with Azure Key Vault RSA-OAEP-256 and returns canonical
// "azure-kv:<version>".
func (a *AzureKVWrapper) Wrap(ctx context.Context, plaintext []byte) ([]byte, string, error) {
	ver, err := a.CurrentVersion(ctx)
	if err != nil {
		return nil, "", err
	}
	bareVer := strings.TrimPrefix(ver, PrefixAzureKV)
	alg := azkeys.EncryptionAlgorithmRSAOAEP256
	resp, err := a.client.WrapKey(ctx, a.keyName, bareVer, azkeys.KeyOperationParameters{
		Algorithm: &alg,
		Value:     plaintext,
	}, nil)
	if err != nil {
		return nil, "", wrapAzureKVError("wrap key", err)
	}
	return resp.Result, ver, nil
}

// Unwrap unwraps ciphertext encrypted under "azure-kv:<version>" or a legacy
// unprefixed Azure Key Vault version.
func (a *AzureKVWrapper) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	prefix, bareVer := SplitVersion(version)
	if prefix != "" && prefix != BackendAzureKV {
		return nil, fmt.Errorf("keys: azure-kv backend cannot unwrap version %q", version)
	}
	alg := azkeys.EncryptionAlgorithmRSAOAEP256
	resp, err := a.client.UnwrapKey(ctx, a.keyName, bareVer, azkeys.KeyOperationParameters{
		Algorithm: &alg,
		Value:     wrapped,
	}, nil)
	if err != nil {
		return nil, wrapAzureKVError("unwrap key", err)
	}
	return resp.Result, nil
}

func wrapAzureKVError(op string, err error) error {
	if err == nil {
		return nil
	}
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		if re.StatusCode == 404 || (re.StatusCode == 403 && strings.Contains(strings.ToLower(err.Error()), "disabled")) {
			return fmt.Errorf("keys: azure kv %s: %w: %w", op, ErrKeyGone, err)
		}
	}
	return fmt.Errorf("keys: azure kv %s: %w", op, err)
}
