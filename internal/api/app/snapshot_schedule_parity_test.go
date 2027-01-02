package app_test

import (
	"testing"

	"github.com/heracraft/repose/internal/api/idle"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/snapshots"
)

// TestSnapshotSchedulerActivityMatchesIdleAndResting keeps the snapshot
// scheduler's activity definitions pinned to idle.UsedSQL and
// resting.CPUNsPerSample without introducing a package import cycle.
func TestSnapshotSchedulerActivityMatchesIdleAndResting(t *testing.T) {
	if snapshots.UsedSampleSQL != idle.UsedSQL {
		t.Fatalf("snapshots.UsedSampleSQL drifted from idle.UsedSQL")
	}
	if snapshots.ActivityCPUNsPerSample != resting.CPUNsPerSample {
		t.Fatalf("snapshots.ActivityCPUNsPerSample = %d, want %d", snapshots.ActivityCPUNsPerSample, resting.CPUNsPerSample)
	}
}
