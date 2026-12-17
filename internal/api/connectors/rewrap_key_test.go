package connectors_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db/testdb"
)

func TestServiceRewrapKeyCASAndAudit(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	svc := &connectors.Service{Pool: pool}

	keyID := uuid.Must(uuid.NewV7()).String()
	boxPub := bytes.Repeat([]byte{0x22}, 32)
	chainMAC := bytes.Repeat([]byte{0x33}, 32)
	oldWrapped := []byte("azure-wrapped-seed")
	newWrapped := []byte("aws-kms-wrapped-seed")
	now := time.Now().UTC().Truncate(time.Second)

	if err := svc.PostKey(ctx, cpc.KeyRow{
		ID:           keyID,
		BoxPublic:    boxPub,
		WrappedSeed:  oldWrapped,
		ChainMAC:     chainMAC,
		KVKeyVersion: "legacy32hex",
		CreatedAt:    now.Unix(),
		ActiveAt:     now.Unix(),
	}); err != nil {
		t.Fatalf("PostKey: %v", err)
	}

	// Wrong expected_kv_key_version -> 409 conflict.
	err := svc.RewrapKey(ctx, cpc.RewrapKeyRequest{
		ID:                   keyID,
		ExpectedKVKeyVersion: "wrong-version",
		WrappedSeed:          newWrapped,
		KVKeyVersion:         "aws-kms:11111111-2222-3333-4444-555555555555",
	})
	var apiErr *connectors.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("stale expected version err = %v, want 409 conflict", err)
	}

	// Matching expected_kv_key_version succeeds and preserves box_public + chain_mac.
	if err := svc.RewrapKey(ctx, cpc.RewrapKeyRequest{
		ID:                   keyID,
		ExpectedKVKeyVersion: "legacy32hex",
		WrappedSeed:          newWrapped,
		KVKeyVersion:         "aws-kms:11111111-2222-3333-4444-555555555555",
	}); err != nil {
		t.Fatalf("RewrapKey: %v", err)
	}

	ks, err := svc.Keys(ctx)
	if err != nil || len(ks.Keys) != 1 {
		t.Fatalf("Keys: %+v err=%v", ks, err)
	}
	got := ks.Keys[0]
	if !bytes.Equal(got.BoxPublic, boxPub) || !bytes.Equal(got.ChainMAC, chainMAC) {
		t.Fatal("RewrapKey altered box_public or chain_mac")
	}
	if !bytes.Equal(got.WrappedSeed, newWrapped) || got.KVKeyVersion != "aws-kms:11111111-2222-3333-4444-555555555555" {
		t.Fatalf("RewrapKey did not persist new seed/version: %+v", got)
	}

	// Audit row was written.
	var auditCount int
	if err := pool.QueryRow(ctx, "select count(*) from audit_log where action = 'connector_proxy_key_rewrap' and target = $1", keyID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("audit_log count=%d err=%v", auditCount, err)
	}

	// Retire the key; RewrapKey must refuse with 409 conflict.
	if err := svc.PostKey(ctx, cpc.KeyRow{
		ID:        keyID,
		BoxPublic: boxPub,
		CreatedAt: now.Unix(),
		RetiredAt: now.Add(time.Minute).Unix(),
	}); err != nil {
		t.Fatalf("retire PostKey: %v", err)
	}
	err = svc.RewrapKey(ctx, cpc.RewrapKeyRequest{
		ID:                   keyID,
		ExpectedKVKeyVersion: "aws-kms:11111111-2222-3333-4444-555555555555",
		WrappedSeed:          []byte("other"),
		KVKeyVersion:         "file:deadbeef",
	})
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("retired row err = %v, want 409 conflict", err)
	}

	// Unknown ID -> 404 not_found.
	err = svc.RewrapKey(ctx, cpc.RewrapKeyRequest{
		ID:                   uuid.Must(uuid.NewV7()).String(),
		ExpectedKVKeyVersion: "v1",
		WrappedSeed:          []byte("other"),
		KVKeyVersion:         "file:deadbeef",
	})
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("unknown id err = %v, want 404 not_found", err)
	}
}
