package park

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

const (
	// APISealerCacheFile is the filename under hostd's state directory holding
	// the cached RSA public key and canonical key_id for offline Wrap (H1,
	// DECISIONS I-2592, I-2598).
	APISealerCacheFile = "park-pub.json"

	// HostBindingBytes is the 16-byte raw host UUID prefix inside the 80-byte
	// RSA-OAEP plaintext envelope (host_uuid[16] || image_key[64]).
	HostBindingBytes = 16

	// APIEnvelopeBytes is the exact plaintext size encrypted by APISealer.Wrap
	// and verified by api-grpc UnwrapParkKey.
	APIEnvelopeBytes = HostBindingBytes + KeyBytes
)

// HostServiceDialer opens a HostServiceClient over hostd's current rotated
// mTLS identity. Callers invoke the returned close func when done.
type HostServiceDialer func(ctx context.Context) (hostdv1.HostServiceClient, func(), error)

type cachedParkPub struct {
	KeyID        string `json:"key_id"`
	PublicKeyDER []byte `json:"public_key_der"`
	FetchedAt    string `json:"fetched_at,omitempty"`
}

// APISealer implements Sealer for fleet hosts using HostService.GetParkPublicKey
// and HostService.UnwrapParkKey over mTLS (DECISIONS I-2592, I-2598).
//
// Wrap runs 100% offline using the RSA public key cached in memory and on disk
// at cachePath (park-pub.json), binding each wrapped key to hostID via an
// 80-byte envelope (hostID[16] || key[64]). Unwrap sends the ciphertext over
// mTLS to api-grpc, which verifies the host binding in constant time, writes
// an audit_log entry, and returns the 64-byte image key without storing it.
type APISealer struct {
	hostID    uuid.UUID
	cachePath string
	dial      HostServiceDialer

	mu    sync.RWMutex
	pub   *rsa.PublicKey
	keyID string
}

// NewAPISealer builds an APISealer bound to hostID and backed by dial. If
// cachePath exists and contains a valid cached RSA public key, it is loaded
// immediately so Wrap works offline right after boot before Refresh runs (H1).
func NewAPISealer(hostID uuid.UUID, cachePath string, dial HostServiceDialer) (*APISealer, error) {
	if hostID == uuid.Nil {
		return nil, errors.New("api park sealer: host id is required")
	}
	if dial == nil {
		return nil, errors.New("api park sealer: dialer is required")
	}
	s := &APISealer{
		hostID:    hostID,
		cachePath: strings.TrimSpace(cachePath),
		dial:      dial,
	}
	if s.cachePath != "" {
		// Best-effort offline cache load: missing or corrupt cache leaves pub
		// nil until Refresh succeeds and atomically rewrites the file.
		if pub, keyID, err := loadCachedParkPub(s.cachePath); err == nil {
			s.pub = pub
			s.keyID = keyID
		}
	}
	return s, nil
}

// Ready implements Sealer.
func (s *APISealer) Ready() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.pub == nil || s.keyID == "" {
		return errors.New("api park public key not fetched yet")
	}
	return nil
}

// Refresh implements Sealer: fetches the current RSA public key and canonical
// key_id from api-grpc, updates memory, and atomically writes park-pub.json
// (temp file + fsync + rename, mode 0600).
func (s *APISealer) Refresh(ctx context.Context) error {
	client, closeFn, err := s.dial(ctx)
	if err != nil {
		return fmt.Errorf("api park key dial: %w", err)
	}
	if closeFn != nil {
		defer closeFn()
	}
	resp, err := client.GetParkPublicKey(ctx, &hostdv1.GetParkPublicKeyRequest{})
	if err != nil {
		return fmt.Errorf("api park key get public key: %w", err)
	}
	keyID := strings.TrimSpace(resp.GetKeyId())
	if keyID == "" {
		return errors.New("api park key: empty key_id")
	}
	pub, err := parseParkPublicKeyDER(resp.GetPublicKeyDer())
	if err != nil {
		return fmt.Errorf("api park key: %w", err)
	}
	if s.cachePath != "" {
		if err := writeCachedParkPub(s.cachePath, keyID, resp.GetPublicKeyDer()); err != nil {
			return fmt.Errorf("api park key cache write: %w", err)
		}
	}
	s.mu.Lock()
	s.pub = pub
	s.keyID = keyID
	s.mu.Unlock()
	return nil
}

// Wrap implements Sealer offline: constructs the 80-byte host-bound envelope
// (hostID[16] || key[64]), encrypts it with RSA-OAEP-SHA256 using the cached
// public key, and wipes the envelope buffer before returning.
func (s *APISealer) Wrap(key []byte) ([]byte, string, error) {
	if len(key) != KeyBytes {
		return nil, "", fmt.Errorf("api park key wrap: expected %d-byte key, got %d", KeyBytes, len(key))
	}
	s.mu.RLock()
	pub, keyID := s.pub, s.keyID
	s.mu.RUnlock()
	if pub == nil || keyID == "" {
		return nil, "", errors.New("api park public key not fetched yet")
	}
	var envelope [APIEnvelopeBytes]byte
	copy(envelope[:HostBindingBytes], s.hostID[:])
	copy(envelope[HostBindingBytes:], key)
	defer Wipe(envelope[:])

	wrapped, err := wrapWith(pub, envelope[:])
	if err != nil {
		return nil, "", fmt.Errorf("api park key wrap: %w", err)
	}
	return wrapped, keyID, nil
}

// Unwrap implements Sealer: asks api-grpc UnwrapParkKey over mTLS to unwrap a
// host-bound key, propagating guest_id and reason from WithUnwrapAudit if set.
// gRPC status errors are wrapped with %w so KeyGone(err) returns true only for
// codes.NotFound and false for transient outages (codes.Unavailable, timeouts).
func (s *APISealer) Unwrap(ctx context.Context, wrapped []byte, keyID string) ([]byte, error) {
	if len(wrapped) == 0 {
		return nil, errors.New("api park key unwrap: wrapped key is empty")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, errors.New("api park key unwrap: key_id is empty")
	}
	client, closeFn, err := s.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("api park key dial: %w", err)
	}
	if closeFn != nil {
		defer closeFn()
	}
	audit := UnwrapAuditFromContext(ctx)
	resp, err := client.UnwrapParkKey(ctx, &hostdv1.UnwrapParkKeyRequest{
		WrappedKey: wrapped,
		KeyId:      keyID,
		GuestId:    audit.GuestID,
		Reason:     audit.Reason,
	})
	if err != nil {
		return nil, fmt.Errorf("api park key unwrap: %w", err)
	}
	key := resp.GetKey()
	if len(key) != KeyBytes {
		Wipe(key)
		return nil, fmt.Errorf("api park key unwrap: expected %d-byte key, got %d", KeyBytes, len(key))
	}
	return key, nil
}

func parseParkPublicKeyDER(der []byte) (*rsa.PublicKey, error) {
	if len(der) == 0 {
		return nil, errors.New("empty public key DER")
	}
	anyKey, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("parse public key DER: %w", err)
	}
	pub, ok := anyKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("public key is not RSA")
	}
	if pub.N.BitLen() < 2048 {
		return nil, fmt.Errorf("RSA public key too small (%d bits)", pub.N.BitLen())
	}
	return pub, nil
}

func loadCachedParkPub(path string) (*rsa.PublicKey, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var c cachedParkPub
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, "", err
	}
	keyID := strings.TrimSpace(c.KeyID)
	if keyID == "" {
		return nil, "", errors.New("cached park public key missing key_id")
	}
	pub, err := parseParkPublicKeyDER(c.PublicKeyDER)
	if err != nil {
		return nil, "", err
	}
	return pub, keyID, nil
}

func writeCachedParkPub(path, keyID string, der []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(cachedParkPub{
		KeyID:        keyID,
		PublicKeyDER: der,
		FetchedAt:    time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".park-pub-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
