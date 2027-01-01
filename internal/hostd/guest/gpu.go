package guest

import (
	"context"
	"runtime"
	"strings"

	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// FeatureGPU is the Hello feature advertised only by owned Apple Silicon
// Mac hosts running macOS 27+ with Repose's GPU passthrough libraries
// installed (DECISIONS I-2808).
const FeatureGPU = "gpu"

// FeatureHostPorts is the Hello feature advertised by Mac hosts configured
// with opt-in host-localhost port sharing over vsock 5301 (DECISIONS I-2810).
const FeatureHostPorts = "host_ports"

// GPUShmMiB returns the proportional lazy-faulted VirtIO-GPU SHM BAR size
// in MiB for the host's total memory (DECISIONS I-2808):
//   - <= 16 GiB host RAM -> 4096 MiB (4 GiB)
//   - > 16 GiB host RAM (24 GB+) -> 8192 MiB (8 GiB)
func GPUShmMiB(totalMemBytes uint64) uint64 {
	const sixteenGiB uint64 = 16 << 30
	if totalMemBytes <= sixteenGiB {
		return 4096
	}
	return 8192
}

func (m *Manager) gpuReady() bool {
	return m.cfg.Owned && m.cfg.GPUCapable
}

// isGPUActiveSaveErr reports whether a vm.snapshot refusal came from repose-vm
// refusing to freeze while a guest process holds mapped GPU VRAM (DECISIONS I-2808).
// Unlike a macOS locked-screen save failure, this is guest-local and must not
// revoke host-wide save capability via saveFailed.
func isGPUActiveSaveErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "gpu_active")
}

// pushHostPorts reconciles host-localhost port sharing on a booted or
// reconnected guestd session (including an empty slice when ports are cleared
// across a hostd restart, DECISIONS I-2810). Older guestd binaries that do not
// implement SetHostPorts are ignored silently when no ports are configured.
func (m *Manager) pushHostPorts(ctx context.Context, g *state.Guest, sess vsockclient.Session) {
	if runtime.GOOS != "darwin" && len(m.cfg.HostSharePorts) == 0 {
		return
	}
	if err := sess.SetHostPorts(ctx, m.cfg.HostSharePorts); err != nil {
		msg := strings.ToLower(err.Error())
		if len(m.cfg.HostSharePorts) == 0 && (strings.Contains(msg, "unimplemented") || strings.Contains(msg, "unknown")) {
			return
		}
		m.log(g).Warn("shared host ports not pushed", "event", "host_ports", "err", err.Error())
	}
}
