package oidc_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/golang-jwt/jwt/v5"

	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/keys"
)

type stubKMSOIDC struct {
	keyUUID string
	priv    *rsa.PrivateKey
}

func (s *stubKMSOIDC) DescribeKey(_ context.Context, _ *kms.DescribeKeyInput, _ ...func(*kms.Options)) (*kms.DescribeKeyOutput, error) {
	return &kms.DescribeKeyOutput{KeyMetadata: &kmstypes.KeyMetadata{KeyId: aws.String(s.keyUUID)}}, nil
}
func (s *stubKMSOIDC) Encrypt(context.Context, *kms.EncryptInput, ...func(*kms.Options)) (*kms.EncryptOutput, error) {
	return nil, errors.New("unused")
}
func (s *stubKMSOIDC) Decrypt(context.Context, *kms.DecryptInput, ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	return nil, errors.New("unused")
}
func (s *stubKMSOIDC) GetPublicKey(_ context.Context, _ *kms.GetPublicKeyInput, _ ...func(*kms.Options)) (*kms.GetPublicKeyOutput, error) {
	der, err := x509.MarshalPKIXPublicKey(&s.priv.PublicKey)
	return &kms.GetPublicKeyOutput{KeyId: aws.String(s.keyUUID), PublicKey: der}, err
}
func (s *stubKMSOIDC) Sign(_ context.Context, in *kms.SignInput, _ ...func(*kms.Options)) (*kms.SignOutput, error) {
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.priv, crypto.SHA256, in.Message)
	return &kms.SignOutput{KeyId: aws.String(s.keyUUID), Signature: sig}, err
}

func verifyJWTAgainstJWKS(t *testing.T, tok, issURL string, jwks []oidc.JWK) string {
	t.Helper()
	parsed, err := jwt.Parse(tok, func(tk *jwt.Token) (any, error) {
		kid, _ := tk.Header["kid"].(string)
		for _, j := range jwks {
			if j.Kid == kid {
				return oidc.RSAFromJWK(j)
			}
		}
		return nil, jwt.ErrTokenUnverifiable
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(issURL), jwt.WithAudience("sts.amazonaws.com"), jwt.WithExpirationRequired())
	if err != nil || !parsed.Valid {
		t.Fatalf("verify token: %v", err)
	}
	kid, _ := parsed.Header["kid"].(string)
	return kid
}

func TestCompositeSignerDualJWKSCutoverFlow(t *testing.T) {
	ctx := context.Background()
	if oidc.PublishAhead < 24*time.Hour {
		t.Fatalf("PublishAhead = %s, want >= 24h", oidc.PublishAhead)
	}
	if oidc.TokenLife != time.Hour {
		t.Fatalf("TokenLife = %s, want 1h", oidc.TokenLife)
	}

	// Legacy Azure key (simulated by LocalSigner) + new AWS KMS key.
	azureLegacy, err := oidc.NewLocalSigner("azure-v1-hex")
	if err != nil {
		t.Fatal(err)
	}
	awsPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kmsUUID = "55555555-6666-7777-8888-999999999999"
	awsSigner, err := oidc.NewAWSSignerWithClient(&stubKMSOIDC{keyUUID: kmsUUID, priv: awsPriv}, "alias/repose-oidc-signing")
	if err != nil {
		t.Fatal(err)
	}

	// Step 1 (>= 24h pre-publish): primary = Azure, extra = [AWSSigner].
	step1Signer, err := oidc.NewCompositeSigner(azureLegacy, []oidc.Signer{awsSigner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var iss *oidc.Issuer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { iss.Handler().ServeHTTP(w, r) }))
	defer srv.Close()
	iss = oidc.New(srv.URL, step1Signer)

	fetchJWKS := func(path string) []oidc.JWK {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var set struct{ Keys []oidc.JWK }
		if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
			t.Fatal(err)
		}
		return set.Keys
	}

	step1Keys := fetchJWKS("/jwks.json")
	if len(step1Keys) != 2 {
		t.Fatalf("step 1 jwks len = %d, want 2 (azure + aws)", len(step1Keys))
	}
	// /.well-known/jwks.json serves the exact same dual-JWKS set.
	wellKnownKeys := fetchJWKS("/.well-known/jwks.json")
	if len(wellKnownKeys) != 2 {
		t.Fatalf("step 1 /.well-known/jwks.json len = %d, want 2", len(wellKnownKeys))
	}

	tokStep1, _, err := iss.Token(ctx, oidc.Claims{Sub: "repose:connector:c1:scope:viewer", Aud: "sts.amazonaws.com"})
	if err != nil {
		t.Fatal(err)
	}
	if kid := verifyJWTAgainstJWKS(t, tokStep1, srv.URL, step1Keys); kid != "azure-v1-hex" {
		t.Fatalf("step 1 token kid = %q, want azure-v1-hex", kid)
	}

	// Step 2 (flip primary to AWS KMS; keep Azure public JWK in OIDC_EXTRA_JWKS_JSON
	// so Azure credentials can be removed immediately while existing tokens expire).
	azPubs, err := azureLegacy.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	extraJSON, err := json.Marshal(map[string]any{"keys": azPubs})
	if err != nil {
		t.Fatal(err)
	}
	parsedExtra, err := oidc.ParseExtraJWKS(string(extraJSON))
	if err != nil {
		t.Fatalf("ParseExtraJWKS: %v", err)
	}
	step2Signer, err := oidc.NewCompositeSigner(awsSigner, nil, parsedExtra)
	if err != nil {
		t.Fatal(err)
	}
	iss = oidc.New(srv.URL, step2Signer)

	step2Keys := fetchJWKS("/jwks.json")
	if len(step2Keys) != 2 {
		t.Fatalf("step 2 jwks len = %d, want 2 (aws + static azure)", len(step2Keys))
	}
	tokStep2, _, err := iss.Token(ctx, oidc.Claims{Sub: "repose:connector:c1:scope:viewer", Aud: "sts.amazonaws.com"})
	if err != nil {
		t.Fatal(err)
	}
	if kid := verifyJWTAgainstJWKS(t, tokStep2, srv.URL, step2Keys); kid != "aws-kms:"+kmsUUID {
		t.Fatalf("step 2 token kid = %q, want aws-kms:%s", kid, kmsUUID)
	}
	// Pre-flip Azure token STILL verifies against Step 2's JWKS during 1h overlap!
	if kid := verifyJWTAgainstJWKS(t, tokStep1, srv.URL, step2Keys); kid != "azure-v1-hex" {
		t.Fatalf("pre-flip token failed against step 2 jwks: kid=%q", kid)
	}
	// Pre-published AWS key in Step 1's cached JWKS ALSO verifies Step 2's new token!
	if kid := verifyJWTAgainstJWKS(t, tokStep2, srv.URL, step1Keys); kid != "aws-kms:"+kmsUUID {
		t.Fatalf("step 2 token failed against step 1 cached jwks: kid=%q", kid)
	}

	// Deduplication when the same key is in both primary and extra.
	dupSigner, err := oidc.NewCompositeSigner(awsSigner, []oidc.Signer{awsSigner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dupKeys, err := dupSigner.Keys(ctx)
	if err != nil || len(dupKeys) != 1 {
		t.Fatalf("expected deduplicated 1 key, got %d (%v)", len(dupKeys), err)
	}
}

func TestFileSignerAndParseExtraJWKSValidation(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	if _, err := keys.InitDir(base, keys.PurposeOIDC); err != nil {
		t.Fatal(err)
	}
	oidcDir, err := keys.PurposeDir(base, keys.PurposeOIDC)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := oidc.NewFileSigner(oidcDir, keys.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	iss := oidc.New("https://id.selfhosted.test", fs)
	tok, _, err := iss.Token(ctx, oidc.Claims{Sub: "repose:connector:c1:scope:viewer", Aud: "sts.amazonaws.com"})
	if err != nil {
		t.Fatal(err)
	}
	jwks, err := fs.Keys(ctx)
	if err != nil || len(jwks) != 1 {
		t.Fatalf("file signer keys: %+v %v", jwks, err)
	}
	verifyJWTAgainstJWKS(t, tok, "https://id.selfhosted.test", jwks)

	// ParseExtraJWKS validation cases.
	if empty, err := oidc.ParseExtraJWKS(`{"keys":[]}`); err != nil || len(empty) != 0 {
		t.Fatalf("empty keys array: %v %v", empty, err)
	}
	if _, err := oidc.ParseExtraJWKS(`{bad json`); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
	if _, err := oidc.ParseExtraJWKS(`[{"kty":"EC","kid":"k1","n":"AA","e":"AQAB"}]`); err == nil {
		t.Fatal("expected error for non-RSA kty")
	}
	if _, err := oidc.ParseExtraJWKS(`[{"kty":"RSA","kid":"","n":"AA","e":"AQAB"}]`); err == nil {
		t.Fatal("expected error for empty kid")
	}
}
