package connproxy

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/curve25519"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// HKDF info labels (docs/interfaces/connector-proxy.md "Keys"). Changing
// either makes every sealed parent and child unopenable.
const (
	infoBox = "repose connector-proxy box v1"
	infoMAC = "repose connector-proxy mac v1"
)

// SeedLen is the seed's length: 32 random bytes.
const SeedLen = 32

// Key is one seed's two derived keys. Only the proxy has one.
type Key struct {
	ID   string
	Pub  *[32]byte // X25519 public: what the api seals parents to
	priv *[32]byte
	mac  []byte // HMAC-SHA256 key for children and the next row's chain
	// Retired keys open nothing; they are kept only as chain anchors.
	created time.Time
}

// DeriveKey derives the box key pair and the MAC key from seed with
// HKDF-SHA256, no salt, and the two fixed labels.
func DeriveKey(id string, seed []byte) (*Key, error) {
	if len(seed) != SeedLen {
		return nil, fmt.Errorf("connproxy: seed is %d bytes, want %d", len(seed), SeedLen)
	}
	boxPriv, err := hkdf.Key(sha256.New, seed, nil, infoBox, 32)
	if err != nil {
		return nil, err
	}
	macKey, err := hkdf.Key(sha256.New, seed, nil, infoMAC, 32)
	if err != nil {
		return nil, err
	}
	var priv [32]byte
	copy(priv[:], boxPriv)
	pubB, err := curve25519.X25519(priv[:], curve25519.Basepoint)
	if err != nil {
		return nil, err
	}
	var pub [32]byte
	copy(pub[:], pubB)
	return &Key{ID: id, Pub: &pub, priv: &priv, mac: macKey}, nil
}

// MACChild is the child's mac: HMAC-SHA256 under k's MAC key over the
// child's canonical JSON (connectors.Child.Canonical).
func (k *Key) MACChild(c connectors.Child) ([]byte, error) {
	js, err := c.Canonical()
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, k.mac)
	m.Write(js)
	return m.Sum(nil), nil
}

// chainInput is what a row's chain_mac covers: box_public || id ||
// created_at as 8 bytes big-endian unix seconds.
func chainInput(row cpc.KeyRow) []byte {
	b := make([]byte, 0, len(row.BoxPublic)+len(row.ID)+8)
	b = append(b, row.BoxPublic...)
	b = append(b, row.ID...)
	return binary.BigEndian.AppendUint64(b, uint64(row.CreatedAt))
}

// ChainMAC is the MAC k makes over the next row.
func (k *Key) ChainMAC(next cpc.KeyRow) []byte {
	m := hmac.New(sha256.New, k.mac)
	m.Write(chainInput(next))
	return m.Sum(nil)
}

// Wrapper wraps and unwraps a seed with Key Vault's connector-wrap key
// (RSA-OAEP-256). park.KeyVault and park.FileKey satisfy it: the proxy
// takes the custodian pattern I-653 built for image keys. Wrap needs only
// the public half (fetched by Refresh); Unwrap is the vault's.
type Wrapper interface {
	Refresh(ctx context.Context) error
	Wrap(seed []byte) (wrapped []byte, version string, err error)
	Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error)
}

// KeyStore is where the wrapped rows live: the api's
// /internal/connector-proxy/keys. The proxy has no database.
type KeyStore interface {
	Keys(ctx context.Context) ([]cpc.KeyRow, error)
	PostKey(ctx context.Context, row cpc.KeyRow) error
}

// ErrNoPin is a start with rows and no CONNECTOR_PROXY_ROOT_KEY: the
// proxy will not trust rows the api serves until a fingerprint is pinned.
var ErrNoPin = errors.New("connproxy: CONNECTOR_PROXY_ROOT_KEY is not set")

// Ring is the proxy's keys: the active one seals and MACs; every key
// whose seed is still wrapped in its row opens and checks.
type Ring struct {
	mu     sync.RWMutex
	active *Key
	open   []*Key // active first, then older ones still holding a seed
	store  KeyStore
	wrap   Wrapper
	now    func() time.Time
}

// LoadResult says what LoadRing did.
type LoadResult struct {
	// Created is a first start: no row existed, a seed was made, wrapped
	// and posted. Fingerprint is then the one to pin.
	Created     bool
	Fingerprint string // the active key's
	// Anchor is the pinned fingerprint the active key chained back to.
	Anchor string
	Keys   int // keys that open
}

// LoadRing reads the rows through store, checks that the active row
// chains back to the newest pinned fingerprint, unwraps every row that
// still has a seed, and returns the ring. pins is CONNECTOR_PROXY_ROOT_KEY
// split on commas, oldest first: the first row's fingerprint, then each
// rotation's new key, appended by the conductor once the api has resealed
// every parent and derived new children (DECISIONS I-1840). Only the
// newest pin anchors: the keys from the active one back to it open, and
// none older.
//
// With no row, LoadRing makes the first key (the first start of §6.1).
// With rows and no pin it refuses (ErrNoPin), naming the fingerprint to
// pin, so the api cannot hand a fresh proxy a key of its own.
func LoadRing(ctx context.Context, store KeyStore, wrap Wrapper, pins []string, now func() time.Time) (*Ring, LoadResult, error) {
	if now == nil {
		now = time.Now
	}
	r := &Ring{store: store, wrap: wrap, now: now}
	if err := wrap.Refresh(ctx); err != nil {
		return nil, LoadResult{}, fmt.Errorf("connproxy: wrapping key: %w", err)
	}
	rows, err := store.Keys(ctx)
	if err != nil {
		return nil, LoadResult{}, fmt.Errorf("connproxy: reading key rows: %w", err)
	}
	pins = cleanPins(pins)
	if len(rows) == 0 {
		if len(pins) > 0 {
			// A pinned proxy that finds no row: the rows were lost or
			// removed. Making a new key would orphan every sealed parent
			// and trust whatever the api serves next; refuse.
			return nil, LoadResult{}, errors.New("connproxy: a root key is pinned but the api has no key rows")
		}
		k, row, err := r.newKey(nil)
		if err != nil {
			return nil, LoadResult{}, err
		}
		if err := store.PostKey(ctx, row); err != nil {
			return nil, LoadResult{}, fmt.Errorf("connproxy: posting the first key row: %w", err)
		}
		r.active, r.open = k, []*Key{k}
		fp := connectors.Fingerprint(k.Pub[:])
		return r, LoadResult{Created: true, Fingerprint: fp, Keys: 1}, nil
	}
	// Oldest first.
	slices.SortFunc(rows, func(a, b cpc.KeyRow) int {
		if a.CreatedAt != b.CreatedAt {
			return int(a.CreatedAt - b.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(pins) == 0 {
		return nil, LoadResult{}, fmt.Errorf("%w: pin %s", ErrNoPin, connectors.Fingerprint(rows[0].BoxPublic))
	}
	// The active row is the newest one with active_at and a seed.
	act := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].ActiveAt != 0 && rows[i].RetiredAt == 0 && len(rows[i].WrappedSeed) > 0 {
			act = i
			break
		}
	}
	if act < 0 {
		return nil, LoadResult{}, errors.New("connproxy: no active key row with a seed")
	}
	keys := make([]*Key, len(rows))
	for i, row := range rows {
		if len(row.BoxPublic) != 32 {
			return nil, LoadResult{}, fmt.Errorf("connproxy: key row %s: public key is %d bytes", row.ID, len(row.BoxPublic))
		}
		if len(row.WrappedSeed) == 0 {
			continue
		}
		seed, err := wrap.Unwrap(ctx, row.WrappedSeed, row.KVKeyVersion)
		if err != nil {
			return nil, LoadResult{}, fmt.Errorf("connproxy: unwrapping key row %s: %w", row.ID, err)
		}
		k, err := DeriveKey(row.ID, seed)
		wipe(seed)
		if err != nil {
			return nil, LoadResult{}, err
		}
		if !hmac.Equal(k.Pub[:], row.BoxPublic) {
			return nil, LoadResult{}, fmt.Errorf("connproxy: key row %s: its seed does not make its public key", row.ID)
		}
		k.created = time.Unix(row.CreatedAt, 0)
		keys[i] = k
	}
	// Walk back from the active row to the newest pin: each link is
	// checked with the key before it, and the walk stops at the newest
	// pinned fingerprint. Only the keys on that segment open; nothing
	// older than the newest pin ever does, so the api can neither plant a
	// row below a pin and rewrite the pinned row's link (critic
	// cr-cn-proxy P2-1) nor roll the proxy back to a key a rotation
	// replaced by hiding or retiring the newer row (P2-2): the newest pin
	// must be on the active key's chain, at or before it.
	newest := pins[len(pins)-1]
	anchor := ""
	segment := []*Key{}
	for i := act; i >= 0; i-- {
		if keys[i] != nil && rows[i].RetiredAt == 0 {
			segment = append(segment, keys[i])
		}
		fp := connectors.Fingerprint(rows[i].BoxPublic)
		if fp == newest {
			anchor = fp
			break
		}
		if i == 0 {
			break
		}
		prev := keys[i-1]
		if prev == nil {
			return nil, LoadResult{}, fmt.Errorf("connproxy: key row %s cannot be checked: the row before it keeps no seed and the newest pin was not reached", rows[i].ID)
		}
		if !hmac.Equal(prev.ChainMAC(rows[i]), rows[i].ChainMAC) {
			return nil, LoadResult{}, fmt.Errorf("connproxy: key row %s does not chain to the row before it", rows[i].ID)
		}
	}
	if anchor == "" {
		return nil, LoadResult{}, fmt.Errorf("connproxy: the newest pinned key %s is not on the active key's chain", newest)
	}
	r.active = keys[act]
	r.open = segment
	return r, LoadResult{Fingerprint: connectors.Fingerprint(r.active.Pub[:]), Anchor: anchor, Keys: len(r.open)}, nil
}

func cleanPins(pins []string) []string {
	var out []string
	for _, p := range pins {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// newKey makes a seed, wraps it and builds its row; prev, when set,
// chains the row and the row becomes active.
func (r *Ring) newKey(prev *Key) (*Key, cpc.KeyRow, error) {
	seed := make([]byte, SeedLen)
	if _, err := rand.Read(seed); err != nil {
		return nil, cpc.KeyRow{}, err
	}
	defer wipe(seed)
	id := uuid.Must(uuid.NewV7()).String()
	k, err := DeriveKey(id, seed)
	if err != nil {
		return nil, cpc.KeyRow{}, err
	}
	wrapped, version, err := r.wrap.Wrap(seed)
	if err != nil {
		return nil, cpc.KeyRow{}, fmt.Errorf("connproxy: wrapping a new seed: %w", err)
	}
	now := r.now()
	k.created = now
	row := cpc.KeyRow{ID: id, BoxPublic: append([]byte(nil), k.Pub[:]...), WrappedSeed: wrapped, KVKeyVersion: version,
		CreatedAt: now.Unix(), ActiveAt: now.Unix()}
	if prev != nil {
		row.ChainMAC = prev.ChainMAC(row)
	}
	return k, row, nil
}

// Rotate makes a new seed chained to the active one, posts its row and
// makes it active. The old key keeps opening until its row is retired.
func (r *Ring) Rotate(ctx context.Context) (*Key, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.wrap.Refresh(ctx); err != nil {
		return nil, fmt.Errorf("connproxy: wrapping key: %w", err)
	}
	k, row, err := r.newKey(r.active)
	if err != nil {
		return nil, err
	}
	if err := r.store.PostKey(ctx, row); err != nil {
		return nil, fmt.Errorf("connproxy: posting the new key row: %w", err)
	}
	r.active = k
	r.open = append([]*Key{k}, r.open...)
	return k, nil
}

// Active is the key that seals and MACs.
func (r *Ring) Active() *Key {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.active
}

// Open returns every key that opens, the active one first.
func (r *Ring) Open() []*Key {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]*Key(nil), r.open...)
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
