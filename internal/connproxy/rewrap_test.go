package connproxy_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/connproxy"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/keys"
)

// memRewrapStore simulates /internal/connector-proxy/keys and /keys/rewrap with
// atomic CAS semantics matching internal/api/connectors/internal.go.
type memRewrapStore struct {
	rows        []cpc.KeyRow
	rewrapCalls int
}

func (m *memRewrapStore) Keys(context.Context) ([]cpc.KeyRow, error) {
	out := make([]cpc.KeyRow, len(m.rows))
	copy(out, m.rows)
	return out, nil
}

func (m *memRewrapStore) PostKey(_ context.Context, row cpc.KeyRow) error {
	m.rows = append(m.rows, row)
	return nil
}

func (m *memRewrapStore) RewrapKey(_ context.Context, req cpc.RewrapKeyRequest) error {
	m.rewrapCalls++
	for i := range m.rows {
		if m.rows[i].ID == req.ID {
			if m.rows[i].RetiredAt != 0 || len(m.rows[i].WrappedSeed) == 0 {
				return &connproxy.APIError{Status: 409, Code: "conflict"}
			}
			if m.rows[i].KVKeyVersion != req.ExpectedKVKeyVersion {
				return &connproxy.APIError{Status: 409, Code: "conflict"}
			}
			m.rows[i].WrappedSeed = append([]byte(nil), req.WrappedSeed...)
			m.rows[i].KVKeyVersion = req.KVKeyVersion
			return nil
		}
	}
	return &connproxy.APIError{Status: 404, Code: "not_found"}
}

// legacyRSAWrapper simulates legacy Azure Key Vault (bare 32-hex version).
type legacyRSAWrapper struct {
	priv    *rsa.PrivateKey
	version string
}

func newLegacyRSAWrapper(t *testing.T, ver string) *legacyRSAWrapper {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &legacyRSAWrapper{priv: priv, version: ver}
}

func (l *legacyRSAWrapper) CurrentVersion(context.Context) (string, error) { return l.version, nil }
func (l *legacyRSAWrapper) PublicKey(context.Context) (*rsa.PublicKey, string, error) {
	return &l.priv.PublicKey, l.version, nil
}
func (l *legacyRSAWrapper) Wrap(_ context.Context, pt []byte) ([]byte, string, error) {
	w, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &l.priv.PublicKey, pt, nil)
	return w, l.version, err
}
func (l *legacyRSAWrapper) Unwrap(_ context.Context, w []byte, ver string) ([]byte, error) {
	if ver != l.version {
		return nil, errors.New("wrong legacy version")
	}
	return rsa.DecryptOAEP(sha256.New(), nil, l.priv, w, nil)
}

func TestRewrapKeysPreservesRootKeyBoxPublicAndChainMAC(t *testing.T) {
	ctx := context.Background()
	store := &memRewrapStore{}
	legacy := newLegacyRSAWrapper(t, "0123456789abcdef0123456789abcdef")
	legacyOffline, err := keys.NewOfflineWrapper(legacy)
	if err != nil {
		t.Fatal(err)
	}

	// Create initial seed + rotated second seed under legacy wrapper.
	now := time.Unix(1760000000, 0)
	ring, load1, err := connproxy.LoadRing(ctx, store, legacyOffline, nil, func() time.Time { return now })
	if err != nil || !load1.Created {
		t.Fatalf("LoadRing first start: res=%+v err=%v", load1, err)
	}
	rootPin := load1.Fingerprint
	now = now.Add(time.Minute)
	if _, err := ring.Rotate(ctx); err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	// Capture original box_public and chain_mac, and seal a parent + MAC a child.
	origPub0 := append([]byte(nil), store.rows[0].BoxPublic...)
	origPub1 := append([]byte(nil), store.rows[1].BoxPublic...)
	origChain1 := append([]byte(nil), store.rows[1].ChainMAC...)
	parentSealed, err := connectors.SealParent(ring.Active().Pub[:], connectors.Parent{
		V: 1, Class: connectors.ClassParent, ConnectorID: "c1", AccountID: "a1", Kind: "coolify",
		Upstream: "https://dash.example.com",
		Inject:   connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "tok-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	child := connectors.Child{
		V: 1, Class: connectors.ClassChild, SID: "s1", ConnectorID: "c1", AccountID: "a1",
		ProjectID: "p1", GuestID: "g1", GrantID: "gr1", Exp: now.Add(time.Hour).Unix(),
		Upstream: "https://dash.example.com", KID: ring.Active().ID,
	}
	origMAC, err := ring.Active().MACChild(child)
	if err != nil {
		t.Fatal(err)
	}

	// Build new primary key backend (file) + legacy fallback via MultiWrapper.
	dir := t.TempDir()
	if _, err := keys.InitDir(dir, keys.PurposeConnector); err != nil {
		t.Fatal(err)
	}
	connDir, err := keys.PurposeDir(dir, keys.PurposeConnector)
	if err != nil {
		t.Fatal(err)
	}
	newPrimary, err := keys.NewFileWrapper(connDir, keys.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	newTargetVer, err := newPrimary.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mw, err := keys.NewMultiWrapper(newPrimary, map[string]keys.Wrapper{
		"": legacy,
	})
	if err != nil {
		t.Fatal(err)
	}
	cutoverWrap, err := keys.NewOfflineWrapperWithFallback(newPrimary, mw)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong pin must refuse BEFORE making any RewrapKey POST!
	if _, err := connproxy.RewrapKeys(ctx, store, cutoverWrap, []string{"sha256:0000"}); err == nil {
		t.Fatal("expected error for wrong pin")
	}
	if store.rewrapCalls != 0 {
		t.Fatalf("wrong pin still called RewrapKey %d times", store.rewrapCalls)
	}

	// Run RewrapKeys with the real CONNECTOR_PROXY_ROOT_KEY.
	res, err := connproxy.RewrapKeys(ctx, store, cutoverWrap, []string{rootPin})
	if err != nil {
		t.Fatalf("RewrapKeys: %v", err)
	}
	if res.Total != 2 || res.Rewrapped != 2 || res.Skipped != 0 || res.TargetVersion != newTargetVer {
		t.Fatalf("unexpected RewrapResult: %+v", res)
	}

	// Verify box_public and chain_mac are byte-for-byte UNCHANGED, while kv_key_version updated.
	if !bytes.Equal(store.rows[0].BoxPublic, origPub0) || !bytes.Equal(store.rows[1].BoxPublic, origPub1) {
		t.Fatal("RewrapKeys altered box_public!")
	}
	if !bytes.Equal(store.rows[1].ChainMAC, origChain1) {
		t.Fatal("RewrapKeys altered chain_mac!")
	}
	if store.rows[0].KVKeyVersion != newTargetVer || store.rows[1].KVKeyVersion != newTargetVer {
		t.Fatalf("versions after rewrap = %q, %q; want %q", store.rows[0].KVKeyVersion, store.rows[1].KVKeyVersion, newTargetVer)
	}

	// Second RewrapKeys is idempotent (0 rewrapped, 2 skipped).
	res2, err := connproxy.RewrapKeys(ctx, store, cutoverWrap, []string{rootPin})
	if err != nil || res2.Rewrapped != 0 || res2.Skipped != 2 {
		t.Fatalf("second RewrapKeys: %+v err=%v", res2, err)
	}

	// Drop legacy fallback completely! LoadRing with ONLY newPrimary + original CONNECTOR_PROXY_ROOT_KEY
	// must open BOTH keys, open the pre-rewrap sealed parent, and match the pre-rewrap child MAC.
	onlyNewOffline, err := keys.NewOfflineWrapper(newPrimary)
	if err != nil {
		t.Fatal(err)
	}
	ringAfter, loadAfter, err := connproxy.LoadRing(ctx, store, onlyNewOffline, []string{rootPin}, nil)
	if err != nil {
		t.Fatalf("LoadRing after dropping legacy backend: %v", err)
	}
	if loadAfter.Anchor != rootPin || loadAfter.Keys != 2 {
		t.Fatalf("LoadRing after cutover: %+v", loadAfter)
	}
	openedParent, err := ringAfter.OpenParent(parentSealed)
	if err != nil || openedParent.Inject.Token != "tok-secret" {
		t.Fatalf("OpenParent after rewrap: %+v err=%v", openedParent, err)
	}
	afterMAC, err := ringAfter.Active().MACChild(child)
	if err != nil || !bytes.Equal(afterMAC, origMAC) {
		t.Fatal("child MAC changed after seed rewrap!")
	}
}
