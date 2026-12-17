package app

import (
	"testing"
	"time"
)

func TestEdgeWatchdogDetectsOneWayAndRateLimits(t *testing.T) {
	wd := newEdgeWatchdog()
	t0 := time.Unix(1_797_000_000, 0)

	// First sample establishes baseline only.
	if ok, _ := wd.shouldRebind(t0, t0.Add(-5*time.Minute).Unix(), 100, 200); ok {
		t.Fatal("first sample must not rebind")
	}

	// Healthy tunnel: fresh handshake and traffic flowing both ways.
	t1 := t0.Add(time.Minute)
	if ok, _ := wd.shouldRebind(t1, t1.Add(-20*time.Second).Unix(), 500, 600); ok {
		t.Fatal("healthy tunnel must not rebind")
	}

	// Quiet tunnel: stale handshake but tx did not advance.
	t2 := t1.Add(4 * time.Minute)
	if ok, _ := wd.shouldRebind(t2, t1.Add(-20*time.Second).Unix(), 500, 600); ok {
		t.Fatal("quiet tunnel must not rebind")
	}

	// Edge IP flipped / NAT blackhole: handshake stale, tx rose (keepalives), rx flat.
	t3 := t2.Add(time.Minute)
	ok, age := wd.shouldRebind(t3, t1.Add(-20*time.Second).Unix(), 500, 900)
	if !ok || age < edgeStaleAfter {
		t.Fatalf("expected rebind on one-way tunnel, got ok=%v age=%v", ok, age)
	}

	// If Rebind failed (markRebound not called), next tick retries immediately.
	t4 := t3.Add(time.Minute)
	if ok, _ := wd.shouldRebind(t4, t1.Add(-20*time.Second).Unix(), 500, 1200); !ok {
		t.Fatal("failed rebind should retry on next tick")
	}

	// After a successful rebind, minInterval rate-limits repeats.
	wd.markRebound(t4)
	t5 := t4.Add(5 * time.Minute)
	if ok, _ := wd.shouldRebind(t5, t1.Add(-20*time.Second).Unix(), 500, 1500); ok {
		t.Fatal("rebind within minInterval should be rate-limited")
	}

	// Past minInterval, still one-way -> triggers again.
	t6 := t4.Add(edgeRebindMinInterval)
	if ok, _ := wd.shouldRebind(t6, t1.Add(-20*time.Second).Unix(), 500, 1800); !ok {
		t.Fatal("rebind after minInterval should fire")
	}

	// Peer that never handshaked (hs == 0) with keepalives advancing tx triggers after baseline.
	wd.reset()
	if ok, _ := wd.shouldRebind(t6, 0, 0, 148); ok {
		t.Fatal("first sample after reset must not rebind")
	}
	if ok, _ := wd.shouldRebind(t6.Add(time.Minute), 0, 0, 296); !ok {
		t.Fatal("zero-handshake one-way tunnel must trigger rebind")
	}
}
