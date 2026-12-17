package connproxy

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// RewrapStore is the subset of the API client needed by RewrapKeys.
type RewrapStore interface {
	Keys(ctx context.Context) ([]cpc.KeyRow, error)
	RewrapKey(ctx context.Context, req cpc.RewrapKeyRequest) error
}

// RewrapKey posts an atomic compare-and-swap seed rewrap for one key row.
func (c *APIClient) RewrapKey(ctx context.Context, req cpc.RewrapKeyRequest) error {
	return c.do(ctx, http.MethodPost, cpc.APIPathKeysRewrap, req, nil)
}

// RewrapResult summarizes a connector-proxy --rewrap pass.
type RewrapResult struct {
	Total         int
	Rewrapped     int
	Skipped       int
	TargetVersion string
}

type versionedWrapper interface {
	CurrentVersion(ctx context.Context) (string, error)
}

// RewrapKeys unwraps every non-retired connector_proxy_keys row carrying a
// wrapped seed, verifies its derived X25519 public key matches box_public (and
// verifies the active key's chain against pins when provided), re-wraps the
// identical 32-byte seed under wrap's primary backend, verifies round-trip
// unwrap on the primary backend before mutating Postgres, posts the CAS update,
// and zeroes every seed buffer immediately. box_public, chain_mac, and
// CONNECTOR_PROXY_ROOT_KEY never change.
func RewrapKeys(ctx context.Context, store RewrapStore, wrap Wrapper, pins []string) (RewrapResult, error) {
	if err := wrap.Refresh(ctx); err != nil {
		return RewrapResult{}, fmt.Errorf("connproxy rewrap: wrapping key: %w", err)
	}
	var targetVer string
	if vw, ok := wrap.(versionedWrapper); ok {
		v, err := vw.CurrentVersion(ctx)
		if err != nil {
			return RewrapResult{}, fmt.Errorf("connproxy rewrap: current version: %w", err)
		}
		targetVer = v
	}

	rows, err := store.Keys(ctx)
	if err != nil {
		return RewrapResult{}, fmt.Errorf("connproxy rewrap: reading key rows: %w", err)
	}
	if len(rows) == 0 {
		return RewrapResult{TargetVersion: targetVer}, nil
	}

	// Sort oldest first so chain verification matches LoadRing exactly.
	slices.SortFunc(rows, func(a, b cpc.KeyRow) int {
		if a.CreatedAt != b.CreatedAt {
			return int(a.CreatedAt - b.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})

	pins = cleanPins(pins)
	if len(pins) == 0 {
		return RewrapResult{}, fmt.Errorf("%w: pin %s", ErrNoPin, connectors.Fingerprint(rows[0].BoxPublic))
	}

	// Verify chain integrity and newest pin anchor before mutating any row.
	act := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].ActiveAt != 0 && rows[i].RetiredAt == 0 && len(rows[i].WrappedSeed) > 0 {
			act = i
			break
		}
	}
	if act < 0 {
		return RewrapResult{}, errors.New("connproxy rewrap: no active key row with a seed")
	}

	derived := make([]*Key, len(rows))
	defer func() {
		for _, k := range derived {
			if k == nil {
				continue
			}
			if k.priv != nil {
				wipe(k.priv[:])
			}
			wipe(k.mac)
		}
	}()
	for i, row := range rows {
		if len(row.BoxPublic) != 32 {
			return RewrapResult{}, fmt.Errorf("connproxy rewrap: key row %s: public key is %d bytes", row.ID, len(row.BoxPublic))
		}
		if len(row.WrappedSeed) == 0 || row.RetiredAt != 0 {
			continue
		}
		k, err := deriveAndVerifyRow(ctx, wrap, row)
		if err != nil {
			return RewrapResult{}, err
		}
		derived[i] = k
	}
	newest := pins[len(pins)-1]
	anchor := ""
	for i := act; i >= 0; i-- {
		fp := connectors.Fingerprint(rows[i].BoxPublic)
		if fp == newest {
			anchor = fp
			break
		}
		if i == 0 {
			break
		}
		prev := derived[i-1]
		if prev == nil {
			return RewrapResult{}, fmt.Errorf("connproxy rewrap: key row %s cannot be checked: previous row keeps no seed and newest pin was not reached", rows[i].ID)
		}
		if !hmac.Equal(prev.ChainMAC(rows[i]), rows[i].ChainMAC) {
			return RewrapResult{}, fmt.Errorf("connproxy rewrap: key row %s does not chain to the row before it", rows[i].ID)
		}
	}
	if anchor == "" {
		return RewrapResult{}, fmt.Errorf("connproxy rewrap: the newest pinned key %s is not on the active key's chain", newest)
	}

	res := RewrapResult{TargetVersion: targetVer}
	for _, row := range rows {
		if row.RetiredAt != 0 || len(row.WrappedSeed) == 0 {
			continue
		}
		res.Total++
		if targetVer != "" && row.KVKeyVersion == targetVer {
			res.Skipped++
			continue
		}
		newVer, err := rewrapSingleRow(ctx, store, wrap, row)
		if err != nil {
			return res, err
		}
		if res.TargetVersion == "" {
			res.TargetVersion = newVer
		}
		res.Rewrapped++
	}
	return res, nil
}

func deriveAndVerifyRow(ctx context.Context, wrap Wrapper, row cpc.KeyRow) (*Key, error) {
	seed, err := wrap.Unwrap(ctx, row.WrappedSeed, row.KVKeyVersion)
	if err != nil {
		return nil, fmt.Errorf("connproxy rewrap: unwrapping key row %s: %w", row.ID, err)
	}
	defer wipe(seed)
	k, err := DeriveKey(row.ID, seed)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(k.Pub[:], row.BoxPublic) {
		return nil, fmt.Errorf("connproxy rewrap: key row %s: its seed does not make its public key", row.ID)
	}
	return k, nil
}

func rewrapSingleRow(ctx context.Context, store RewrapStore, wrap Wrapper, row cpc.KeyRow) (string, error) {
	seed, err := wrap.Unwrap(ctx, row.WrappedSeed, row.KVKeyVersion)
	if err != nil {
		return "", fmt.Errorf("connproxy rewrap: unwrapping key row %s: %w", row.ID, err)
	}
	defer wipe(seed)

	k, err := DeriveKey(row.ID, seed)
	if err != nil {
		return "", err
	}
	if !hmac.Equal(k.Pub[:], row.BoxPublic) {
		return "", fmt.Errorf("connproxy rewrap: key row %s: its seed does not make its public key", row.ID)
	}

	newWrapped, newVer, err := wrap.Wrap(seed)
	if err != nil {
		return "", fmt.Errorf("connproxy rewrap: wrapping key row %s: %w", row.ID, err)
	}
	if newVer == "" {
		return "", fmt.Errorf("connproxy rewrap: primary wrapper returned empty version for row %s", row.ID)
	}
	// Verify the primary backend can actually decrypt what it just wrapped
	// before mutating Postgres (catches missing kms:Decrypt permissions early).
	checkSeed, err := wrap.Unwrap(ctx, newWrapped, newVer)
	if err != nil {
		return "", fmt.Errorf("connproxy rewrap: verify unwrap on primary backend for row %s: %w", row.ID, err)
	}
	defer wipe(checkSeed)
	if !hmac.Equal(checkSeed, seed) {
		return "", fmt.Errorf("connproxy rewrap: round-trip seed mismatch for row %s", row.ID)
	}

	if err := store.RewrapKey(ctx, cpc.RewrapKeyRequest{
		ID:                   row.ID,
		ExpectedKVKeyVersion: row.KVKeyVersion,
		WrappedSeed:          newWrapped,
		KVKeyVersion:         newVer,
	}); err != nil {
		return "", fmt.Errorf("connproxy rewrap: posting rewrapped row %s: %w", row.ID, err)
	}
	return newVer, nil
}
