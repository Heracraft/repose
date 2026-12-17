package keys_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"

	"github.com/heracraft/repose/internal/keys"
)

// fakeKMS simulates AWS KMS for symmetric AES-GCM, asymmetric RSA-OAEP-SHA256,
// and asymmetric RS256 signing keys, supporting alias -> immutable UUID resolution.
type fakeKMS struct {
	mu           sync.Mutex
	aliases      map[string]string
	symKeys      map[string][]byte
	rsaKeys      map[string]*rsa.PrivateKey
	disabled     map[string]bool
	describeHits atomic.Int32
	encryptHits  atomic.Int32
	decryptErr   error
}

func newFakeKMS() *fakeKMS {
	return &fakeKMS{
		aliases:  map[string]string{},
		symKeys:  map[string][]byte{},
		rsaKeys:  map[string]*rsa.PrivateKey{},
		disabled: map[string]bool{},
	}
}

func (f *fakeKMS) addSymmetric(alias, keyUUID string) {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aliases[alias] = keyUUID
	f.symKeys[keyUUID] = k
}

func (f *fakeKMS) addRSA(t *testing.T, alias, keyUUID string, bits int) *rsa.PrivateKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aliases[alias] = keyUUID
	f.rsaKeys[keyUUID] = priv
	return priv
}

func (f *fakeKMS) resolve(ref string) (string, error) {
	if u, ok := f.aliases[ref]; ok {
		return u, nil
	}
	if _, ok := f.symKeys[ref]; ok {
		return ref, nil
	}
	if _, ok := f.rsaKeys[ref]; ok {
		return ref, nil
	}
	return "", &kmstypes.NotFoundException{Message: aws.String("key not found: " + ref)}
}

func (f *fakeKMS) DescribeKey(_ context.Context, in *kms.DescribeKeyInput, _ ...func(*kms.Options)) (*kms.DescribeKeyOutput, error) {
	f.describeHits.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	u, err := f.resolve(aws.ToString(in.KeyId))
	if err != nil {
		return nil, err
	}
	if f.disabled[u] {
		return nil, &kmstypes.DisabledException{Message: aws.String("key disabled")}
	}
	return &kms.DescribeKeyOutput{
		KeyMetadata: &kmstypes.KeyMetadata{
			KeyId: aws.String(u),
			Arn:   aws.String("arn:aws:kms:us-east-1:111122223333:key/" + u),
		},
	}, nil
}

func (f *fakeKMS) Encrypt(_ context.Context, in *kms.EncryptInput, _ ...func(*kms.Options)) (*kms.EncryptOutput, error) {
	f.encryptHits.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	u, err := f.resolve(aws.ToString(in.KeyId))
	if err != nil {
		return nil, err
	}
	if f.disabled[u] {
		return nil, &kmstypes.DisabledException{Message: aws.String("key disabled")}
	}
	k, ok := f.symKeys[u]
	if !ok {
		return nil, &kmstypes.InvalidKeyUsageException{Message: aws.String("not a symmetric key")}
	}
	blk, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(blk)
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	ct := gcm.Seal(nonce, nonce, in.Plaintext, []byte(u))
	return &kms.EncryptOutput{
		KeyId:          aws.String("arn:aws:kms:us-east-1:111122223333:key/" + u),
		CiphertextBlob: ct,
	}, nil
}

func (f *fakeKMS) Decrypt(_ context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.decryptErr != nil {
		return nil, f.decryptErr
	}
	u, err := f.resolve(aws.ToString(in.KeyId))
	if err != nil {
		return nil, err
	}
	if f.disabled[u] {
		return nil, &kmstypes.DisabledException{Message: aws.String("key disabled")}
	}
	if in.EncryptionAlgorithm == kmstypes.EncryptionAlgorithmSpecRsaesOaepSha256 {
		priv, ok := f.rsaKeys[u]
		if !ok {
			return nil, &kmstypes.InvalidKeyUsageException{Message: aws.String("not an rsa key")}
		}
		pt, err := rsa.DecryptOAEP(sha256.New(), nil, priv, in.CiphertextBlob, nil)
		if err != nil {
			return nil, fmt.Errorf("rsa decrypt: %w", err)
		}
		return &kms.DecryptOutput{KeyId: aws.String(u), Plaintext: pt}, nil
	}
	k, ok := f.symKeys[u]
	if !ok {
		return nil, &kmstypes.InvalidKeyUsageException{Message: aws.String("not a symmetric key")}
	}
	blk, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(blk)
	ns := gcm.NonceSize()
	if len(in.CiphertextBlob) < ns {
		return nil, errors.New("short ciphertext")
	}
	pt, err := gcm.Open(nil, in.CiphertextBlob[:ns], in.CiphertextBlob[ns:], []byte(u))
	if err != nil {
		return nil, err
	}
	return &kms.DecryptOutput{KeyId: aws.String(u), Plaintext: pt}, nil
}

func (f *fakeKMS) GetPublicKey(_ context.Context, in *kms.GetPublicKeyInput, _ ...func(*kms.Options)) (*kms.GetPublicKeyOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, err := f.resolve(aws.ToString(in.KeyId))
	if err != nil {
		return nil, err
	}
	if f.disabled[u] {
		return nil, &kmstypes.DisabledException{Message: aws.String("key disabled")}
	}
	priv, ok := f.rsaKeys[u]
	if !ok {
		return nil, &kmstypes.InvalidKeyUsageException{Message: aws.String("not an rsa key")}
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, err
	}
	return &kms.GetPublicKeyOutput{KeyId: aws.String(u), PublicKey: der}, nil
}

func (f *fakeKMS) Sign(_ context.Context, in *kms.SignInput, _ ...func(*kms.Options)) (*kms.SignOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if in.MessageType != kmstypes.MessageTypeDigest {
		return nil, errors.New("expected MessageType=DIGEST")
	}
	if in.SigningAlgorithm != kmstypes.SigningAlgorithmSpecRsassaPkcs1V15Sha256 {
		return nil, errors.New("expected RSASSA_PKCS1_V1_5_SHA_256")
	}
	u, err := f.resolve(aws.ToString(in.KeyId))
	if err != nil {
		return nil, err
	}
	priv, ok := f.rsaKeys[u]
	if !ok {
		return nil, &kmstypes.InvalidKeyUsageException{Message: aws.String("not an rsa key")}
	}
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, in.Message)
	if err != nil {
		return nil, err
	}
	return &kms.SignOutput{KeyId: aws.String(u), Signature: sig}, nil
}

func TestAWSKMSSymmetricCanonicalVersionAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	fk := newFakeKMS()
	const keyUUID = "11111111-2222-3333-4444-555555555555"
	fk.addSymmetric("alias/repose-dek-kek", keyUUID)

	w, err := keys.NewAWSKMSSymmetric(fk, "alias/repose-dek-kek")
	if err != nil {
		t.Fatal(err)
	}
	cur, err := w.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantVer := "aws-kms:" + keyUUID
	if cur != wantVer {
		t.Fatalf("CurrentVersion = %q, want %q", cur, wantVer)
	}

	dek := bytes.Repeat([]byte{0x42}, 32)
	wrapped, wrapVer, err := w.Wrap(ctx, dek)
	if err != nil {
		t.Fatal(err)
	}
	if wrapVer != cur {
		t.Fatalf("Wrap version %q != CurrentVersion %q", wrapVer, cur)
	}
	if fk.describeHits.Load() != 1 {
		t.Fatalf("DescribeKey called %d times, want 1 (cached)", fk.describeHits.Load())
	}

	got, err := w.Unwrap(ctx, wrapped, wrapVer)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, dek) {
		t.Fatalf("unwrapped DEK mismatch")
	}

	// Wrong prefix is rejected locally without calling KMS.
	if _, err := w.Unwrap(ctx, wrapped, "file:deadbeef"); err == nil {
		t.Fatal("expected error unwrapping file: version on aws-kms backend")
	}
	if _, err := w.Unwrap(ctx, wrapped, "legacy32hexversion"); err == nil {
		t.Fatal("expected error unwrapping bare version on aws-kms backend")
	}

	// Disabled key maps to ErrKeyGone and preserves DisabledException via errors.As;
	// transient error does not map to ErrKeyGone.
	fk.disabled[keyUUID] = true
	if _, err = w.Unwrap(ctx, wrapped, wrapVer); !errors.Is(err, keys.ErrKeyGone) {
		t.Fatalf("disabled key err = %v, want ErrKeyGone", err)
	}
	var disabledErr *kmstypes.DisabledException
	if !errors.As(err, &disabledErr) {
		t.Fatalf("disabled key err = %v, want errors.As(*kmstypes.DisabledException)", err)
	}
	fk.disabled[keyUUID] = false
	fk.decryptErr = errors.New("connection reset by peer")
	if _, err := w.Unwrap(ctx, wrapped, wrapVer); err == nil || errors.Is(err, keys.ErrKeyGone) {
		t.Fatalf("transient err = %v, must NOT wrap ErrKeyGone", err)
	}
}

func TestAWSKMSInvalidStatePendingDeletionMapsToErrKeyGone(t *testing.T) {
	ctx := context.Background()
	fk := newFakeKMS()
	const symUUID = "22222222-3333-4444-5555-666666666666"
	const rsaUUID = "33333333-4444-5555-6666-777777777777"
	fk.addSymmetric("alias/repose-dek-pending", symUUID)
	fk.addRSA(t, "alias/repose-park-pending", rsaUUID, 2048)

	sym, err := keys.NewAWSKMSSymmetric(fk, "alias/repose-dek-pending")
	if err != nil {
		t.Fatal(err)
	}
	symWrapped, symVer, err := sym.Wrap(ctx, bytes.Repeat([]byte{0x11}, 32))
	if err != nil {
		t.Fatal(err)
	}

	asym, err := keys.NewAWSKMSAsymmetric(fk, "alias/repose-park-pending")
	if err != nil {
		t.Fatal(err)
	}
	asymWrapped, asymVer, err := asym.Wrap(ctx, bytes.Repeat([]byte{0x22}, 80))
	if err != nil {
		t.Fatal(err)
	}

	// Simulate real AWS KMS PendingDeletion response: *kmstypes.KMSInvalidStateException.
	fk.decryptErr = &kmstypes.KMSInvalidStateException{
		Message: aws.String("arn:aws:kms:us-east-1:111122223333:key/" + rsaUUID + " is pending deletion."),
	}

	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{"symmetric unwrap", func() error { _, err := sym.Unwrap(ctx, symWrapped, symVer); return err }},
		{"asymmetric unwrap", func() error { _, err := asym.Unwrap(ctx, asymWrapped, asymVer); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if !errors.Is(err, keys.ErrKeyGone) {
				t.Fatalf("KMSInvalidStateException err = %v, want errors.Is(ErrKeyGone)", err)
			}
			var invalidState *kmstypes.KMSInvalidStateException
			if !errors.As(err, &invalidState) {
				t.Fatalf("KMSInvalidStateException err = %v, want errors.As(*kmstypes.KMSInvalidStateException)", err)
			}
		})
	}
}

func TestAWSKMSAsymmetricAndOfflineWrapper(t *testing.T) {
	ctx := context.Background()
	fk := newFakeKMS()
	const keyUUID = "aaaa1111-bbbb-2222-cccc-333333333333"
	fk.addRSA(t, "alias/repose-park-wrap", keyUUID, 3072)

	pw, err := keys.NewAWSKMSAsymmetric(fk, "alias/repose-park-wrap")
	if err != nil {
		t.Fatal(err)
	}
	pub, pubVer, err := pw.PublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	curVer, err := pw.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantVer := "aws-kms:" + keyUUID
	if pub == nil || pubVer != wantVer || curVer != wantVer {
		t.Fatalf("pubVer=%q curVer=%q want=%q", pubVer, curVer, wantVer)
	}

	// Wrap locally using public key (zero kms:Encrypt calls).
	plain := make([]byte, 80) // 16-byte host UUID + 64-byte park key
	_, _ = rand.Read(plain)
	wrapped, wrapVer, err := pw.Wrap(ctx, plain)
	if err != nil {
		t.Fatal(err)
	}
	if wrapVer != wantVer {
		t.Fatalf("wrapVer=%q want=%q", wrapVer, wantVer)
	}
	if fk.encryptHits.Load() != 0 {
		t.Fatalf("asymmetric Wrap called kms:Encrypt %d times, want 0", fk.encryptHits.Load())
	}
	got, err := pw.Unwrap(ctx, wrapped, wrapVer)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatal("asymmetric unwrap mismatch")
	}

	// OfflineWrapper caches public key and refuses Wrap before Refresh.
	ow, err := keys.NewOfflineWrapper(pw)
	if err != nil {
		t.Fatal(err)
	}
	if err := ow.Ready(); err == nil {
		t.Fatal("expected Ready() error before Refresh")
	}
	if _, _, err := ow.Wrap(plain); err == nil {
		t.Fatal("expected Wrap() error before Refresh")
	}
	if err := ow.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ow.Ready(); err != nil {
		t.Fatalf("Ready after Refresh: %v", err)
	}
	w2, v2, err := ow.Wrap(plain)
	if err != nil || v2 != wantVer {
		t.Fatalf("OfflineWrapper.Wrap: ver=%q err=%v", v2, err)
	}
	got2, err := ow.Unwrap(ctx, w2, v2)
	if err != nil || !bytes.Equal(got2, plain) {
		t.Fatalf("OfflineWrapper.Unwrap: err=%v equal=%v", err, bytes.Equal(got2, plain))
	}
}

func TestAWSKMSSignerRS256(t *testing.T) {
	ctx := context.Background()
	fk := newFakeKMS()
	const keyUUID = "dddd1111-eeee-2222-ffff-444444444444"
	fk.addRSA(t, "alias/repose-oidc-signing", keyUUID, 2048)

	s, err := keys.NewAWSKMSSigner(fk, "alias/repose-oidc-signing")
	if err != nil {
		t.Fatal(err)
	}
	wantKID := "aws-kms:" + keyUUID
	kid, err := s.CurrentKID(ctx)
	if err != nil || kid != wantKID {
		t.Fatalf("CurrentKID = %q (%v), want %q", kid, err, wantKID)
	}
	pks, err := s.PublicKeys(ctx)
	if err != nil || len(pks) != 1 || pks[0].KID != wantKID {
		t.Fatalf("PublicKeys = %+v (%v)", pks, err)
	}
	digest := sha256.Sum256([]byte("header.payload"))
	sigKID, sig, err := s.Sign(ctx, digest[:])
	if err != nil || sigKID != wantKID {
		t.Fatalf("Sign: kid=%q err=%v", sigKID, err)
	}
	if err := rsa.VerifyPKCS1v15(pks[0].Pub, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("VerifyPKCS1v15: %v", err)
	}
	if _, _, err := s.Sign(ctx, []byte("short")); err == nil {
		t.Fatal("expected error for non-32-byte digest")
	}
}

func TestFileBackendFailClosedInitConcurrencyAndPrimarySelection(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	dekDir, err := keys.PurposeDir(base, keys.PurposeDEK)
	if err != nil {
		t.Fatal(err)
	}

	// Default AutoInit=false fails closed on missing/empty dir.
	if _, err := keys.NewFileWrapper(dekDir, keys.FileOptions{}); err == nil {
		t.Fatal("expected fail-closed error on missing dir with AutoInit=false")
	}

	// Concurrent InitPurposeDir across 8 goroutines produces exactly 1 PEM file.
	var wg sync.WaitGroup
	results := make([]keys.InitResult, 8)
	errs := make([]error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = keys.InitPurposeDir(dekDir, 2048)
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("goroutine %d init error: %v", i, e)
		}
	}
	entries, err := os.ReadDir(dekDir)
	if err != nil {
		t.Fatal(err)
	}
	pemCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".pem") {
			pemCount++
			info, _ := e.Info()
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("pem file %s mode = %o, want 0600", e.Name(), info.Mode().Perm())
			}
		}
	}
	if pemCount != 1 {
		t.Fatalf("concurrent init created %d pem files, want 1", pemCount)
	}
	for i := 1; i < len(results); i++ {
		if results[i].Version != results[0].Version {
			t.Fatalf("goroutines saw mismatched versions: %q vs %q", results[0].Version, results[i].Version)
		}
	}

	// InitDir initializes all 4 isolated purpose subdirectories idempotently.
	allRes, err := keys.InitDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(allRes) != 4 {
		t.Fatalf("InitDir returned %d results, want 4", len(allRes))
	}
	if allRes[0].Purpose != keys.PurposeDEK || allRes[0].Created {
		t.Fatalf("dek dir should already exist: %+v", allRes[0])
	}
	for _, r := range allRes[1:] {
		if !r.Created || !strings.HasPrefix(r.Version, "file:") {
			t.Fatalf("expected created file:* key for %s: %+v", r.Purpose, r)
		}
	}

	// Add a second older and newer key in a fresh purpose dir to test selection order.
	rotDir := filepath.Join(t.TempDir(), "dek")
	if err := os.MkdirAll(rotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeKey := func(name string) string {
		priv, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKCS8PrivateKey(priv)
		spki, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		sum := sha256.Sum256(spki)
		id := fmt.Sprintf("file:%x", sum[:4])
		b := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		if err := os.WriteFile(filepath.Join(rotDir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldVer := writeKey("20260101T000000Z-old.pem")
	newVer := writeKey("20261217T000000Z-new.pem")

	// Default picks lexicographically newest, but unwraps both.
	fw, err := keys.NewFileWrapper(rotDir, keys.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := fw.CurrentVersion(ctx); cur != newVer {
		t.Fatalf("default primary = %q, want newest %q", cur, newVer)
	}
	fwOld, err := keys.NewFileWrapper(rotDir, keys.FileOptions{Primary: "20260101T000000Z-old.pem"})
	if err != nil {
		t.Fatal(err)
	}
	dek := bytes.Repeat([]byte{0x99}, 32)
	oldWrapped, vOld, err := fwOld.Wrap(ctx, dek)
	if err != nil || vOld != oldVer {
		t.Fatalf("wrap old: ver=%q err=%v", vOld, err)
	}
	// Newer primary wrapper still unwraps older key!
	got, err := fw.Unwrap(ctx, oldWrapped, vOld)
	if err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap old key failed: err=%v", err)
	}

	// "current" symlink overrides lexicographical newest.
	if err := os.Symlink("20260101T000000Z-old.pem", filepath.Join(rotDir, "current")); err != nil {
		t.Fatal(err)
	}
	fwSym, err := keys.NewFileWrapper(rotDir, keys.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := fwSym.CurrentVersion(ctx); cur != oldVer {
		t.Fatalf("symlink primary = %q, want %q", cur, oldVer)
	}

	// Explicit KEY_FILE_PRIMARY overrides symlink.
	fwExp, err := keys.NewFileWrapper(rotDir, keys.FileOptions{Primary: newVer})
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := fwExp.CurrentVersion(ctx); cur != newVer {
		t.Fatalf("explicit primary = %q, want %q", cur, newVer)
	}

	// Unknown explicit primary fails closed.
	if _, err := keys.NewFileWrapper(rotDir, keys.FileOptions{Primary: "missing.pem"}); err == nil {
		t.Fatal("expected fail-closed error for missing Primary")
	}

	// Escaping symlink fails closed.
	_ = os.Remove(filepath.Join(rotDir, "current"))
	if err := os.Symlink("../escape.pem", filepath.Join(rotDir, "current")); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.NewFileWrapper(rotDir, keys.FileOptions{}); err == nil {
		t.Fatal("expected fail-closed error for escaping current symlink")
	}
	_ = os.Remove(filepath.Join(rotDir, "current"))

	// FileSigner publishes ALL keys in directory and signs with primary.
	fsigner, err := keys.NewFileSigner(rotDir, keys.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pks, err := fsigner.PublicKeys(ctx)
	if err != nil || len(pks) != 2 || pks[0].KID != newVer {
		t.Fatalf("FileSigner.PublicKeys = %+v (%v)", pks, err)
	}
	digest := sha256.Sum256([]byte("oidc.test"))
	skid, sig, err := fsigner.Sign(ctx, digest[:])
	if err != nil || skid != newVer {
		t.Fatalf("FileSigner.Sign: kid=%q err=%v", skid, err)
	}
	if err := rsa.VerifyPKCS1v15(pks[0].Pub, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("FileSigner verify: %v", err)
	}
}

type stubLegacyWrapper struct {
	version string
}

func (s *stubLegacyWrapper) CurrentVersion(context.Context) (string, error) { return s.version, nil }
func (s *stubLegacyWrapper) Wrap(_ context.Context, pt []byte) ([]byte, string, error) {
	out := append([]byte("legacy:"), pt...)
	return out, s.version, nil
}
func (s *stubLegacyWrapper) Unwrap(_ context.Context, wrapped []byte, _ string) ([]byte, error) {
	if !bytes.HasPrefix(wrapped, []byte("legacy:")) {
		return nil, errors.New("not legacy wrapped")
	}
	return bytes.TrimPrefix(wrapped, []byte("legacy:")), nil
}

func TestMultiWrapperCrossBackendRouting(t *testing.T) {
	ctx := context.Background()
	fk := newFakeKMS()
	const keyUUID = "99999999-8888-7777-6666-555555555555"
	fk.addSymmetric("alias/repose-dek-kek", keyUUID)
	primary, err := keys.NewAWSKMSSymmetric(fk, "alias/repose-dek-kek")
	if err != nil {
		t.Fatal(err)
	}
	legacyAz := &stubLegacyWrapper{version: "a1b2c3d4e5f60718293a4b5c6d7e8f90"}
	prefixedAz := &stubLegacyWrapper{version: "azure-kv:a1b2c3d4e5f60718293a4b5c6d7e8f90"}

	mw, err := keys.NewMultiWrapper(primary, map[string]keys.Wrapper{
		keys.BackendAzureKV: prefixedAz,
		"":                  legacyAz,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Wrap always uses primary (aws-kms:<uuid>).
	dek := bytes.Repeat([]byte{0x11}, 32)
	wKMS, vKMS, err := mw.Wrap(ctx, dek)
	if err != nil || vKMS != "aws-kms:"+keyUUID {
		t.Fatalf("MultiWrapper.Wrap: ver=%q err=%v", vKMS, err)
	}
	// Unwrap aws-kms: routes to primary.
	if got, err := mw.Unwrap(ctx, wKMS, vKMS); err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap aws-kms failed: %v", err)
	}
	// Unwrap bare legacy Azure KV version routes to "".
	wLegacy, vLegacy, _ := legacyAz.Wrap(ctx, dek)
	if got, err := mw.Unwrap(ctx, wLegacy, vLegacy); err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap bare legacy failed: %v", err)
	}
	// Unwrap azure-kv: version routes to "azure-kv".
	wPrefixed, vPrefixed, _ := prefixedAz.Wrap(ctx, dek)
	if got, err := mw.Unwrap(ctx, wPrefixed, vPrefixed); err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap azure-kv failed: %v", err)
	}
	// Unknown file: prefix fails closed.
	if _, err := mw.Unwrap(ctx, wKMS, "file:12345678"); err == nil {
		t.Fatal("expected error for unregistered file: prefix")
	}
}

func TestResolveDEKBackendFailClosed(t *testing.T) {
	cases := []struct {
		name    string
		cfg     keys.DEKConfig
		want    string
		wantErr bool
	}{
		{"prod empty fails closed", keys.DEKConfig{}, "", true},
		{"prod file dir without backend fails closed", keys.DEKConfig{FileDir: "/tmp/keys"}, "", true},
		{"legacy keyvault url infers azure-kv", keys.DEKConfig{AzureVaultURL: "https://kv.vault.azure.net/"}, "azure-kv", false},
		{"dev mode infers dev", keys.DEKConfig{Dev: true}, "dev", false},
		{"aws-kms valid", keys.DEKConfig{Backend: "aws-kms", KMSKeyID: "alias/repose-dek-kek"}, "aws-kms", false},
		{"aws-kms missing key id", keys.DEKConfig{Backend: "aws-kms"}, "", true},
		{"azure-kv missing url", keys.DEKConfig{Backend: "azure-kv"}, "", true},
		{"file valid", keys.DEKConfig{Backend: "file", FileDir: "/var/lib/repose/keys"}, "file", false},
		{"file missing dir", keys.DEKConfig{Backend: "file"}, "", true},
		{"unknown backend", keys.DEKConfig{Backend: "vault"}, "", true},
		{"dev with bad explicit backend fails closed", keys.DEKConfig{Dev: true, Backend: "bogus"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := keys.ResolveDEKBackend(tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got backend %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

