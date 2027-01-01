package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// --nix-mode and the nix binary decide whether a hostd runs Nix guests
// (DECISIONS I-1484): on by default, off by the flag or by a host
// without nix on PATH.
func TestNixEnabled(t *testing.T) {
	old := nixLookPath
	t.Cleanup(func() { nixLookPath = old })
	have := func() error { return nil }
	none := func() error { return errors.New("not found") }
	for _, c := range []struct {
		mode string
		look func() error
		on   bool
		why  string
	}{
		{"", have, true, ""}, {"on", have, true, ""}, {"off", have, false, "nix_mode_off"},
		{"on", none, false, "no_nix_binary"}, {"maybe", have, false, "nix_mode_unknown"},
	} {
		nixLookPath = c.look
		on, why := NixEnabled(Options{NixMode: c.mode})
		if on != c.on || why != c.why {
			t.Errorf("mode %q: %v %q, want %v %q", c.mode, on, why, c.on, c.why)
		}
	}
}

// The owned vCPU rule (DECISIONS I-2821): under a hypervisor one per
// physical core, from two to four; every vCPU on bare metal;
// --owned-vcpus overrides both, never above the host's.
func TestOwnedVCPUs(t *testing.T) {
	for _, c := range []struct {
		flag        uint
		host, cores uint32
		nested      bool
		want        uint32
	}{
		{0, 2, 1, true, 2}, {0, 4, 2, true, 2}, {0, 6, 3, true, 3}, {0, 8, 4, true, 4}, {0, 32, 16, true, 4},
		{0, 1, 1, true, 1}, {0, 8, 4, false, 8},
		{2, 8, 4, false, 2}, {6, 8, 4, true, 6}, {12, 8, 4, true, 8}, {12, 8, 4, false, 8},
	} {
		if got := ownedVCPUs(c.flag, c.host, c.cores, c.nested); got != c.want {
			t.Fatalf("ownedVCPUs(%d, host %d, cores %d, nested %v) = %d, want %d", c.flag, c.host, c.cores, c.nested, got, c.want)
		}
	}
}

type recRunner struct{ argv [][]string }

func (r *recRunner) Run(_ context.Context, argv ...string) (shell.Result, error) {
	r.argv = append(r.argv, argv)
	return shell.Result{}, nil
}

func (r *recRunner) Start(context.Context, io.Reader, ...string) (shell.Proc, error) {
	return nil, errors.New("not used")
}

// guests.slice on an owned host keeps the larger CPU share for the
// appliance's own services and no CPUQuota (DECISIONS I-1640): a quota
// throttled the nested guests' vCPUs in every period, and four busy guests
// hung with 1.3 GiB free (the lab, 2026-11-26 02:51Z). "CPUQuota=" clears
// a quota an earlier hostd set at runtime.
func TestOwnedSliceKeepsAShareForTheHostWithoutAQuota(t *testing.T) {
	r := &recRunner{}
	ownedSlice(context.Background(), r, 16<<30, false, slog.New(slog.DiscardHandler))
	if len(r.argv) != 1 {
		t.Fatalf("runs %v", r.argv)
	}
	got := r.argv[0]
	joined := strings.Join(got, " ")
	for _, want := range []string{"set-property --runtime guests.slice", "MemoryMax=16642998272", "CPUWeight=50"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv %q lacks %q", joined, want)
		}
	}
	if !slices.Contains(got, "CPUQuota=") || strings.Contains(joined, "%") {
		t.Fatalf("argv %q: want CPUQuota= (cleared), no quota", joined)
	}
}

// A nested owned host never swaps guest RAM (DECISIONS I-1656): on the M4
// appliance a guest some of whose RAM the host swapped to zram spun both
// vCPUs and never answered again, idle or not (builder host, 2026-11-26
// 04:07Z and 04:10Z; 2 hangs in 4 runs with swap, none in 3 without).
// Bare metal keeps the kernel's default, and "infinity" clears a 0 an
// earlier setting left at runtime.
func TestOwnedSliceNeverSwapsANestedGuest(t *testing.T) {
	for nested, want := range map[bool]string{true: "MemorySwapMax=0", false: "MemorySwapMax=infinity"} {
		r := &recRunner{}
		ownedSlice(context.Background(), r, 16<<30, nested, slog.New(slog.DiscardHandler))
		if len(r.argv) != 1 || !slices.Contains(r.argv[0], want) {
			t.Fatalf("nested %v: argv %v lacks %s", nested, r.argv, want)
		}
	}
}
