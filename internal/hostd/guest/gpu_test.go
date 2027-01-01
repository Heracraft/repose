package guest

import (
	"errors"
	"slices"
	"testing"

	"github.com/heracraft/repose/internal/hostd/ch"
)

func TestGPUShmMiBProportional(t *testing.T) {
	if got := GPUShmMiB(8 << 30); got != 4096 {
		t.Fatalf("8 GiB host got %d MiB, want 4096", got)
	}
	if got := GPUShmMiB(16 << 30); got != 4096 {
		t.Fatalf("16 GiB host got %d MiB, want 4096", got)
	}
	if got := GPUShmMiB(24 << 30); got != 8192 {
		t.Fatalf("24 GiB host got %d MiB, want 8192", got)
	}
	if got := GPUShmMiB(64 << 30); got != 8192 {
		t.Fatalf("64 GiB host got %d MiB, want 8192", got)
	}
}

func TestGPUFeatureRequiresOwnedAndCapable(t *testing.T) {
	// Not owned: never advertises gpu.
	h1 := newHarnessWith(t, func(c *Config) { c.Owned = false; c.GPUCapable = true }, nil)
	if slices.Contains(h1.m.Features(), FeatureGPU) {
		t.Fatalf("non-owned host advertised gpu feature")
	}
	// Owned + not capable: never advertises gpu.
	h2 := newHarnessWith(t, func(c *Config) { c.Owned = true; c.GPUCapable = false }, nil)
	if slices.Contains(h2.m.Features(), FeatureGPU) {
		t.Fatalf("non-capable owned host advertised gpu feature")
	}
	// Owned + capable: advertises gpu.
	h3 := newHarnessWith(t, func(c *Config) { c.Owned = true; c.GPUCapable = true }, nil)
	if !slices.Contains(h3.m.Features(), FeatureGPU) {
		t.Fatalf("owned GPU-capable host did not advertise gpu feature")
	}
}

func TestCHSpecGPUArgsOnlyWhenEnabled(t *testing.T) {
	base := ch.Spec{
		GuestDir: "/tmp/g", Kernel: "/k", Initrd: "/i", RootImage: "/r",
		VolumeDev: "/v", VCPUs: 4, MemMiB: 4096, Tap: "tap0", MAC: "52:54:00:00:00:01", CID: 1000,
	}
	cpuArgs := base.Args()
	if slices.Contains(cpuArgs, "--gpu") {
		t.Fatalf("CPU spec emitted --gpu: %v", cpuArgs)
	}
	gpuSpec := base
	gpuSpec.GPU = true
	gpuSpec.GPUShmMiB = 8192
	gpuSpec.GPULibDir = "/opt/repose/lib"
	gpuArgs := gpuSpec.Args()
	if !slices.Contains(gpuArgs, "--gpu") || !slices.Contains(gpuArgs, "--gpu-shm-mib") || !slices.Contains(gpuArgs, "8192") || !slices.Contains(gpuArgs, "--gpu-lib-dir") {
		t.Fatalf("GPU spec missing expected args: %v", gpuArgs)
	}
}

func TestIsGPUActiveSaveErr(t *testing.T) {
	if !isGPUActiveSaveErr(errors.New(`ch api vm.snapshot: status 500: {"error":"gpu_active: an active GPU process holds mapped VRAM"}`)) {
		t.Fatal("expected gpu_active refusal to match")
	}
	if isGPUActiveSaveErr(errors.New("ch api vm.snapshot: status 500: screen locked")) {
		t.Fatal("did not expect locked-screen save error to match")
	}
	if isGPUActiveSaveErr(nil) {
		t.Fatal("did not expect nil error to match")
	}
}
