package hostmgr

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"errors"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/api/store"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/keys"
)

const (
	parkHostIDBytes        = 16
	parkImageKeyBytes      = 64
	parkEnvelopeBytes      = parkHostIDBytes + parkImageKeyBytes
	maxWrappedParkKeyBytes = 4096
	maxParkKeyIDLen        = 256
)

var parkAuditGuestIDRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// GetParkPublicKey implements HostService.GetParkPublicKey (DECISIONS I-2592,
// I-2598): returns the PKIX SPKI DER-encoded RSA public key and canonical
// key_id so fleet hosts can wrap park/freeze image keys offline.
func (s *Server) GetParkPublicKey(ctx context.Context, _ *hostdv1.GetParkPublicKeyRequest) (*hostdv1.GetParkPublicKeyResponse, error) {
	if s.parkKey == nil {
		return nil, status.Error(codes.Unimplemented, "park key service not configured")
	}
	h, _, err := s.authHost(ctx, "get_park_public_key")
	if err != nil {
		return nil, err
	}
	if h.OwnerAccountID != nil {
		s.log.Warn("park public key refused for owned host", "event", "get_park_public_key", "host_id", h.ID.String())
		return nil, status.Error(codes.PermissionDenied, "owned hosts do not use fleet park keys")
	}
	pub, keyID, err := s.parkKey.PublicKey(ctx)
	if err != nil {
		if errors.Is(err, keys.ErrKeyGone) {
			s.log.Warn("park public key gone", "event", "get_park_public_key", "host_id", h.ID.String(), "result", "key_gone")
			return nil, status.Error(codes.NotFound, "park wrapping key not found or disabled")
		}
		s.log.Error("park public key fetch failed", "event", "get_park_public_key", "host_id", h.ID.String(), "result", "unavailable", "err", err.Error())
		return nil, status.Error(codes.Unavailable, "park wrapping key temporarily unavailable")
	}
	keyID = strings.TrimSpace(keyID)
	if pub == nil || keyID == "" {
		s.log.Error("park key backend returned empty public key", "event", "get_park_public_key", "host_id", h.ID.String())
		return nil, status.Error(codes.Internal, "park key backend returned empty public key")
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		s.log.Error("marshal park public key failed", "event", "get_park_public_key", "host_id", h.ID.String(), "err", err.Error())
		return nil, status.Error(codes.Internal, "failed to encode park public key")
	}
	return &hostdv1.GetParkPublicKeyResponse{
		PublicKeyDer: der,
		KeyId:        keyID,
	}, nil
}

// UnwrapParkKey implements HostService.UnwrapParkKey (DECISIONS I-2592,
// I-2598): unwraps a host-bound 80-byte park/freeze image key envelope
// (host_uuid[16] || image_key[64]), verifies the embedded host UUID in
// constant time against the authenticated host, audits every attempt, and
// returns the 64-byte image key without storing it.
func (s *Server) UnwrapParkKey(ctx context.Context, req *hostdv1.UnwrapParkKeyRequest) (*hostdv1.UnwrapParkKeyResponse, error) {
	if s.parkKey == nil {
		return nil, status.Error(codes.Unimplemented, "park key service not configured")
	}
	h, _, err := s.authHost(ctx, "unwrap_park_key")
	if err != nil {
		return nil, err
	}
	if h.OwnerAccountID != nil {
		s.log.Warn("park key unwrap refused for owned host", "event", "unwrap_park_key", "host_id", h.ID.String())
		return nil, status.Error(codes.PermissionDenied, "owned hosts do not use fleet park keys")
	}
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request required")
	}
	if len(req.WrappedKey) == 0 || len(req.WrappedKey) > maxWrappedParkKeyBytes {
		return nil, status.Error(codes.InvalidArgument, "wrapped_key size out of range")
	}
	keyID := strings.TrimSpace(req.KeyId)
	if keyID == "" || len(keyID) > maxParkKeyIDLen {
		return nil, status.Error(codes.InvalidArgument, "key_id required")
	}
	reason := strings.TrimSpace(req.Reason)
	if reason != "" && reason != "unpark" && reason != "thaw" {
		return nil, status.Error(codes.InvalidArgument, "reason must be empty, unpark, or thaw")
	}
	guestID := strings.TrimSpace(req.GuestId)
	if guestID != "" && !parkAuditGuestIDRE.MatchString(guestID) {
		return nil, status.Error(codes.InvalidArgument, "invalid guest_id")
	}

	actor := "host:" + h.ID.String()
	target := guestID
	if target == "" {
		target = h.ID.String()
	}

	plain, err := s.parkKey.Unwrap(ctx, req.WrappedKey, keyID)
	if len(plain) > 0 {
		defer keys.Wipe(plain)
	}
	if err != nil {
		if errors.Is(err, keys.ErrKeyGone) {
			s.log.Warn("park key gone during unwrap", "event", "unwrap_park_key", "host_id", h.ID.String(), "guest_id", guestID, "reason", reason, "key_id", keyID, "result", "key_gone")
			if _, aerr := store.Audit(ctx, s.pool, actor, "park_key_unwrap_failed", target, map[string]any{
				"reason": reason,
				"key_id": keyID,
				"result": "key_gone",
			}); aerr != nil {
				s.log.Error("park key unwrap failed audit write failed", "event", "unwrap_park_key", "host_id", h.ID.String(), "err", aerr.Error())
			}
			return nil, status.Error(codes.NotFound, "park wrapping key not found or disabled")
		}
		s.log.Error("park key unwrap backend failed", "event", "unwrap_park_key", "host_id", h.ID.String(), "guest_id", guestID, "reason", reason, "key_id", keyID, "result", "unavailable", "err", err.Error())
		if _, aerr := store.Audit(ctx, s.pool, actor, "park_key_unwrap_failed", target, map[string]any{
			"reason": reason,
			"key_id": keyID,
			"result": "unavailable",
		}); aerr != nil {
			s.log.Error("park key unwrap failed audit write failed", "event", "unwrap_park_key", "host_id", h.ID.String(), "err", aerr.Error())
		}
		return nil, status.Error(codes.Unavailable, "park wrapping key temporarily unavailable")
	}

	if len(plain) != parkEnvelopeBytes {
		s.log.Warn("park key unwrap denied", "event", "park_key_unwrap_denied", "host_id", h.ID.String(), "guest_id", guestID, "reason", reason, "key_id", keyID, "result", "denied", "cause", "invalid_envelope_length")
		if _, aerr := store.Audit(ctx, s.pool, actor, "park_key_unwrap_denied", target, map[string]any{
			"reason": reason,
			"key_id": keyID,
			"result": "denied",
			"cause":  "invalid_envelope_length",
		}); aerr != nil {
			s.log.Error("park key unwrap denied audit write failed", "event", "park_key_unwrap_denied", "host_id", h.ID.String(), "err", aerr.Error())
		}
		return nil, status.Error(codes.PermissionDenied, "park key envelope is invalid")
	}

	if subtle.ConstantTimeCompare(plain[:parkHostIDBytes], h.ID[:]) != 1 {
		s.log.Warn("park key unwrap denied", "event", "park_key_unwrap_denied", "host_id", h.ID.String(), "guest_id", guestID, "reason", reason, "key_id", keyID, "result", "denied", "cause", "host_id_mismatch")
		if _, aerr := store.Audit(ctx, s.pool, actor, "park_key_unwrap_denied", target, map[string]any{
			"reason": reason,
			"key_id": keyID,
			"result": "denied",
			"cause":  "host_id_mismatch",
		}); aerr != nil {
			s.log.Error("park key unwrap denied audit write failed", "event", "park_key_unwrap_denied", "host_id", h.ID.String(), "err", aerr.Error())
		}
		return nil, status.Error(codes.PermissionDenied, "park key is not bound to this host")
	}

	if _, aerr := store.Audit(ctx, s.pool, actor, "park_key_unwrap", target, map[string]any{
		"reason": reason,
		"key_id": keyID,
		"result": "ok",
	}); aerr != nil {
		s.log.Error("park key unwrap audit write failed", "event", "unwrap_park_key", "host_id", h.ID.String(), "guest_id", guestID, "reason", reason, "result", "audit_error", "err", aerr.Error())
		return nil, status.Error(codes.Unavailable, "failed to record unwrap audit log")
	}

	out := make([]byte, parkImageKeyBytes)
	copy(out, plain[parkHostIDBytes:parkEnvelopeBytes])
	s.log.Info("park key unwrapped", "event", "park_key_unwrap", "host_id", h.ID.String(), "guest_id", guestID, "reason", reason, "key_id", keyID, "result", "ok")
	return &hostdv1.UnwrapParkKeyResponse{Key: out}, nil
}
