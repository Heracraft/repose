package guest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/hostd/park"
)

type auditCapturingSealer struct {
	park.Sealer
	mu     sync.Mutex
	audits []park.UnwrapAudit
	err    error
}

func (s *auditCapturingSealer) Unwrap(ctx context.Context, wrapped []byte, keyID string) ([]byte, error) {
	s.mu.Lock()
	s.audits = append(s.audits, park.UnwrapAuditFromContext(ctx))
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.Sealer.Unwrap(ctx, wrapped, keyID)
}

func TestUnparkAndThawPropagateUnwrapAuditContext(t *testing.T) {
	ctx := context.Background()

	// 1. Unpark path (guest/park.go unwrapWithRetry) propagates guest_id + reason="unpark".
	ph := newParkHarness(t, nil)
	capUnpark := &auditCapturingSealer{Sealer: ph.sealer}
	ph.m.d.Park.Sealer = capUnpark

	gid1 := "guest-unpark-audit"
	k, err := park.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, keyID, err := capUnpark.Wrap(k)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ph.m.unwrapWithRetry(ctx, &park.Record{
		GuestID:    gid1,
		WrappedKey: wrapped,
		KeyID:      keyID,
	})
	if err != nil {
		t.Fatalf("unwrapWithRetry: %v", err)
	}
	park.Wipe(got)

	capUnpark.mu.Lock()
	if len(capUnpark.audits) != 1 || capUnpark.audits[0].GuestID != gid1 || capUnpark.audits[0].Reason != park.UnwrapReasonUnpark {
		t.Fatalf("unpark audits = %+v, want [{GuestID:%s Reason:%s}]", capUnpark.audits, gid1, park.UnwrapReasonUnpark)
	}
	capUnpark.mu.Unlock()

	// 2. Thaw path (guest/restfreeze.go) propagates guest_id + reason="thaw",
	// keeps the frozen save on gRPC Unavailable, and succeeds on thaw.
	fh := newFreezeHarness(t)
	capThaw := &auditCapturingSealer{Sealer: fh.sealer}
	fh.m.d.Park.Sealer = capThaw

	gid2 := "22222222-2222-4222-8222-222222222222"
	fh.create(gid2)
	fh.pauseOK(gid2)
	fh.pastFreezeLine(gid2)
	if n := fh.m.SaveRests(ctx); n != 1 {
		t.Fatalf("SaveRests = %d, want 1", n)
	}

	// Simulate transient control-plane outage (gRPC Unavailable): wake fails
	// with errNoKey, frozen save MUST stay intact, and audit context was sent.
	capThaw.mu.Lock()
	capThaw.err = status.Error(codes.Unavailable, "api-grpc restarting")
	capThaw.mu.Unlock()
	if _, err := fh.m.WakeGuest(ctx, gid2, "ssh"); err == nil || !strings.Contains(err.Error(), errNoKey.Error()) {
		t.Fatalf("WakeGuest during Unavailable err = %v, want %q", err, errNoKey.Error())
	}
	if _, err := fh.m.restRecords().Get(gid2); err != nil {
		t.Fatalf("frozen save was discarded on transient Unavailable: %v", err)
	}

	// Control plane recovers: WakeGuest thaws cleanly and propagates reason="thaw".
	capThaw.mu.Lock()
	capThaw.err = nil
	capThaw.mu.Unlock()
	if _, err := fh.m.WakeGuest(ctx, gid2, "ssh"); err != nil {
		t.Fatalf("WakeGuest after recovery: %v", err)
	}

	capThaw.mu.Lock()
	if len(capThaw.audits) < 2 {
		capThaw.mu.Unlock()
		t.Fatalf("thaw audits len = %d, want >= 2", len(capThaw.audits))
	}
	for i, a := range capThaw.audits {
		if a.GuestID != gid2 || a.Reason != park.UnwrapReasonThaw {
			capThaw.mu.Unlock()
			t.Fatalf("thaw audit[%d] = %+v, want {GuestID:%s Reason:%s}", i, a, gid2, park.UnwrapReasonThaw)
		}
	}
	capThaw.mu.Unlock()

	// 3. Verify gRPC NotFound classifies as KeyGone and discards the unreadable
	// frozen save (booting cold) instead of sticking forever.
	gid3 := "33333333-3333-4333-8333-333333333333"
	fh.create(gid3)
	fh.pauseOK(gid3)
	fh.pastFreezeLine(gid3)
	if n := fh.m.SaveRests(ctx); n != 1 {
		t.Fatalf("SaveRests(gid3) = %d, want 1", n)
	}
	capThaw.mu.Lock()
	capThaw.err = status.Error(codes.NotFound, "kms key deleted")
	capThaw.mu.Unlock()
	if _, err := fh.m.WakeGuest(ctx, gid3, "ssh"); err == nil || !strings.Contains(err.Error(), ReasonRestSaveLost) {
		t.Fatalf("WakeGuest on KeyGone NotFound err = %v, want %q", err, ReasonRestSaveLost)
	}
	if rec, err := fh.m.restRecords().Get(gid3); err == nil && rec != nil {
		t.Fatalf("frozen save was not discarded on gRPC NotFound KeyGone: %+v", rec)
	}
}
