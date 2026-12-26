// Package workspace implements guest-side zero-restart hot-swap for the
// repose-workspace daemon on Ubuntu erofs guests (DECISIONS I-2096).
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

const (
	// Swap outcome states reported in SwapWorkspaceBinaryResult.state.
	StateSwapped        = "swapped"
	StateAlreadyCurrent = "already_current"
	StateDeferredBusy   = "deferred_busy"
	StateRolledBack     = "rolled_back"

	serviceUnit = "repose-workspace.service"

	minFreeMargin             = 32 << 20
	defaultDrainTimeout       = 10 * time.Second
	maxDrainTimeout           = 15 * time.Second
	defaultPollInterval       = 50 * time.Millisecond
	defaultRaceCheckAfter     = 2 * time.Second
	defaultHealthRetryEvery   = 100 * time.Millisecond
	defaultHealthTimeout      = 5 * time.Second
	defaultHealthProbeTimeout = 2 * time.Second
	defaultSelfcheckTimeout   = 3 * time.Second
	versionProbeTimeout       = 2 * time.Second

	elfClass64   = 2
	elfDataLSB   = 1
	elfEMX86_64  = 62
	elfEMAArch64 = 183
)

// Config configures a Swapper. Zero overrides use the real guest paths and OS
// calls derived from Paths and Runner.
type Config struct {
	Paths  sysdep.Paths
	Runner sysdep.Runner
	Log    *slog.Logger

	// Path overrides (empty defaults to Paths.*).
	BinaryPath  string
	LowerPath   string
	StatfsPath  string
	SocketPath  string
	CachePath   string
	CgroupProcs string
	ProcRoot    string

	// Injectable OS/systemd hooks (nil defaults to real implementations).
	FreeBytes    func(path string) (uint64, error)
	SendSignal   func(pid int, sig syscall.Signal) error
	ProcessAlive func(pid int) bool
	ServiceState func(ctx context.Context) (activeState string, mainPID int, err error)
	StopService  func(ctx context.Context) error
	ResetFailed  func(ctx context.Context) error
	RunAsDev     func(ctx context.Context, argv []string) (sysdep.RunResult, error)
	DialSocket   func(ctx context.Context, network, addr string) (net.Conn, error)

	// Timing overrides for tests (zero uses production defaults).
	PollInterval       time.Duration
	RaceCheckAfter     time.Duration
	HealthRetryEvery   time.Duration
	HealthTimeout      time.Duration
	HealthProbeTimeout time.Duration
	SelfcheckTimeout   time.Duration
}

type binaryCache struct {
	Ino     uint64 `json:"ino"`
	Size    int64  `json:"size"`
	MtimeNs int64  `json:"mtime_ns"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type stageTransfer struct {
	id         string
	version    string
	sha256     string
	totalBytes uint64
	written    uint64
	file       *os.File
	hash       hash.Hash
}

type healthProbe struct {
	OK                  bool   `json:"ok"`
	Mode                string `json:"mode"`
	Version             string `json:"version"`
	ActiveTurns         *int   `json:"active_turns"`
	AgyACPActive        bool   `json:"agy_acp_active"`
	SSEClients          int    `json:"sse_clients"`
	PTYSessions         int64  `json:"pty_sessions"`
	BrowserSessions     int64  `json:"browser_sessions"`
	Draining            bool   `json:"draining"`
	SupportsDrainSignal bool   `json:"supports_drain_signal"`
}

// Swapper stages, verifies, swaps, and rolls back /usr/local/bin/repose-workspace.
type Swapper struct {
	paths  sysdep.Paths
	runner sysdep.Runner
	log    *slog.Logger

	binaryPath   string
	stagePath    string
	stageBakPath string
	prevPath     string
	rollbackPath string
	lowerPath    string
	statfsPath   string
	socketPath   string
	cachePath    string
	cgroupProcs  string
	procRoot     string

	freeBytes    func(path string) (uint64, error)
	sendSignal   func(pid int, sig syscall.Signal) error
	processAlive func(pid int) bool
	serviceState func(ctx context.Context) (string, int, error)
	stopService  func(ctx context.Context) error
	resetFailed  func(ctx context.Context) error
	runAsDev     func(ctx context.Context, argv []string) (sysdep.RunResult, error)
	dialSocket   func(ctx context.Context, network, addr string) (net.Conn, error)

	pollInterval       time.Duration
	raceCheckAfter     time.Duration
	healthRetryEvery   time.Duration
	healthTimeout      time.Duration
	healthProbeTimeout time.Duration
	selfcheckTimeout   time.Duration

	// mu serializes Stage and Swap mutations.
	mu            sync.Mutex
	active        *stageTransfer
	stagedVersion string
	stagedSHA256  string

	// cacheMu guards Info() so Ping never blocks behind an active Stage/Swap.
	cacheMu sync.Mutex
	cached  *binaryCache
}

// New constructs a Swapper from cfg.
func New(cfg Config) *Swapper {
	log := cfg.Log
	if log == nil {
		log = obs.Nop(obs.ComponentGuestd)
	}
	runner := cfg.Runner
	if runner == nil {
		runner = sysdep.ExecRunner{}
	}
	binPath := cfg.BinaryPath
	if binPath == "" {
		binPath = cfg.Paths.WorkspaceBinary()
	}
	dir := filepath.Dir(binPath)
	lowerPath := cfg.LowerPath
	if lowerPath == "" {
		lowerPath = cfg.Paths.WorkspaceLowerBinary()
	}
	statfsPath := cfg.StatfsPath
	if statfsPath == "" {
		statfsPath = cfg.Paths.RWMount()
	}
	socketPath := cfg.SocketPath
	if socketPath == "" {
		socketPath = cfg.Paths.WorkspaceSocket()
	}
	cachePath := cfg.CachePath
	if cachePath == "" {
		cachePath = cfg.Paths.WorkspaceBinaryCache()
	}
	cgroupProcs := cfg.CgroupProcs
	if cgroupProcs == "" {
		cgroupProcs = cfg.Paths.WorkspaceCgroupProcs()
	}
	procRoot := cfg.ProcRoot
	if procRoot == "" {
		procRoot = cfg.Paths.Proc()
	}

	s := &Swapper{
		paths:              cfg.Paths,
		runner:             runner,
		log:                log,
		binaryPath:         binPath,
		stagePath:          filepath.Join(dir, ".repose-workspace.stage"),
		stageBakPath:       filepath.Join(dir, ".repose-workspace.stage.bak"),
		prevPath:           filepath.Join(dir, ".repose-workspace.prev"),
		rollbackPath:       filepath.Join(dir, ".repose-workspace.rollback"),
		lowerPath:          lowerPath,
		statfsPath:         statfsPath,
		socketPath:         socketPath,
		cachePath:          cachePath,
		cgroupProcs:        cgroupProcs,
		procRoot:           procRoot,
		pollInterval:       nonZeroDur(cfg.PollInterval, defaultPollInterval),
		raceCheckAfter:     nonZeroDur(cfg.RaceCheckAfter, defaultRaceCheckAfter),
		healthRetryEvery:   nonZeroDur(cfg.HealthRetryEvery, defaultHealthRetryEvery),
		healthTimeout:      nonZeroDur(cfg.HealthTimeout, defaultHealthTimeout),
		healthProbeTimeout: nonZeroDur(cfg.HealthProbeTimeout, defaultHealthProbeTimeout),
		selfcheckTimeout:   nonZeroDur(cfg.SelfcheckTimeout, defaultSelfcheckTimeout),
	}

	s.freeBytes = cfg.FreeBytes
	if s.freeBytes == nil {
		s.freeBytes = defaultFreeBytes
	}
	s.sendSignal = cfg.SendSignal
	if s.sendSignal == nil {
		s.sendSignal = syscall.Kill
	}
	s.processAlive = cfg.ProcessAlive
	if s.processAlive == nil {
		s.processAlive = s.defaultProcessAlive
	}
	s.serviceState = cfg.ServiceState
	if s.serviceState == nil {
		s.serviceState = s.defaultServiceState
	}
	s.stopService = cfg.StopService
	if s.stopService == nil {
		s.stopService = s.defaultStopService
	}
	s.resetFailed = cfg.ResetFailed
	if s.resetFailed == nil {
		s.resetFailed = s.defaultResetFailed
	}
	s.runAsDev = cfg.RunAsDev
	if s.runAsDev == nil {
		s.runAsDev = s.defaultRunAsDev
	}
	s.dialSocket = cfg.DialSocket
	if s.dialSocket == nil {
		s.dialSocket = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", s.socketPath)
		}
	}
	return s
}

func nonZeroDur(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

// Warm pre-populates the cached version and SHA-256 of /usr/local/bin/repose-workspace
// on startup so the first Ping completes in under 1 ms.
func (s *Swapper) Warm() {
	if s == nil || !s.paths.Erofs {
		return
	}
	_, _ = s.Info()
}

// Info returns the installed repose-workspace version and hex SHA-256, cached
// in memory and /run/repose/workspace-binary.json and invalidated whenever the
// binary's (ino, size, mtime) changes.
func (s *Swapper) Info() (version, sum string) {
	if s == nil {
		return "", ""
	}
	ino, size, mtimeNs, ok := statKey(s.binaryPath)
	if !ok {
		return "", ""
	}

	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	if s.cached != nil && s.cached.Ino == ino && s.cached.Size == size && s.cached.MtimeNs == mtimeNs {
		return s.cached.Version, s.cached.SHA256
	}

	if disk, ok := readBinaryCache(s.cachePath); ok && disk.Ino == ino && disk.Size == size && disk.MtimeNs == mtimeNs {
		s.cached = disk
		return disk.Version, disk.SHA256
	}

	sha, err := fileSHA256(s.binaryPath)
	if err != nil {
		return "", ""
	}
	ver := s.probeBinaryVersion(s.binaryPath)
	rec := &binaryCache{
		Ino:     ino,
		Size:    size,
		MtimeNs: mtimeNs,
		Version: ver,
		SHA256:  sha,
	}
	s.cached = rec
	writeBinaryCache(s.cachePath, rec)
	return ver, sha
}

func (s *Swapper) updateCache(version, sha string) {
	ino, size, mtimeNs, ok := statKey(s.binaryPath)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if !ok {
		s.cached = nil
		_ = os.Remove(s.cachePath)
		return
	}
	rec := &binaryCache{
		Ino:     ino,
		Size:    size,
		MtimeNs: mtimeNs,
		Version: version,
		SHA256:  sha,
	}
	s.cached = rec
	writeBinaryCache(s.cachePath, rec)
}

func (s *Swapper) invalidateCache() {
	s.cacheMu.Lock()
	s.cached = nil
	_ = os.Remove(s.cachePath)
	s.cacheMu.Unlock()
}

func (s *Swapper) probeBinaryVersion(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), versionProbeTimeout)
	defer cancel()
	res, err := s.runAsDev(ctx, []string{path, "--version"})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	return parseVersionOutput(string(res.Stdout))
}

func parseVersionOutput(out string) string {
	line := strings.TrimSpace(out)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	rest, ok := strings.CutPrefix(line, "repose-workspace ")
	if !ok {
		return ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// Stage receives a chunk of a new repose-workspace binary, verifies free space,
// streaming SHA-256, ELF architecture, and runs `.stage --selfcheck` as dev on
// the final chunk.
func (s *Swapper) Stage(ctx context.Context, req *guestdv1.StageWorkspaceBinary) (*guestdv1.StageWorkspaceBinaryResult, error) {
	if !s.paths.Erofs {
		return nil, sysdep.Unimplemented("StageWorkspaceBinary is for erofs guests; this guest is a Nix guest")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	transferID := strings.TrimSpace(req.GetTransferId())
	version := req.GetVersion()
	wantSHA := req.GetSha256()
	totalBytes := req.GetTotalBytes()
	offset := req.GetOffset()
	data := req.GetData()
	final := req.GetFinal()

	if transferID == "" || len(transferID) > 128 {
		return nil, sysdep.Invalid("transfer_id is required")
	}
	if !workspaceupdate.ValidVersion(version) {
		return nil, sysdep.Invalid("invalid version %q", version)
	}
	if !workspaceupdate.ValidSHA256(wantSHA) {
		return nil, sysdep.Invalid("invalid sha256")
	}
	if totalBytes == 0 || totalBytes > workspaceupdate.MaxBinaryBytes {
		return nil, sysdep.Invalid("total_bytes %d out of range", totalBytes)
	}
	if len(data) > workspaceupdate.MaxChunkBytes {
		return nil, sysdep.Invalid("chunk size %d exceeds %d", len(data), workspaceupdate.MaxChunkBytes)
	}

	// Idempotent short-circuit if the live binary already matches wantSHA.
	if liveSHA, err := fileSHA256(s.binaryPath); err == nil && liveSHA == wantSHA {
		s.resetTransferLocked(true)
		return &guestdv1.StageWorkspaceBinaryResult{
			ReceivedBytes: totalBytes,
			Verified:      true,
		}, nil
	}

	if offset == 0 {
		s.resetTransferLocked(true)

		avail, err := s.freeBytes(s.statfsPath)
		need := totalBytes + minFreeMargin
		if err != nil || avail < need {
			return nil, sysdep.Errf(sysdep.CodeNoSpace, "insufficient space on guest volume for workspace binary")
		}
		if err := os.MkdirAll(filepath.Dir(s.stagePath), 0o755); err != nil {
			return nil, fmt.Errorf("create stage dir: %w", err)
		}
		f, err := os.OpenFile(s.stagePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
		if err != nil {
			return nil, fmt.Errorf("open stage file: %w", err)
		}
		if err := f.Chmod(0o700); err != nil {
			_ = f.Close()
			_ = os.Remove(s.stagePath)
			return nil, fmt.Errorf("chmod stage file: %w", err)
		}
		s.active = &stageTransfer{
			id:         transferID,
			version:    version,
			sha256:     wantSHA,
			totalBytes: totalBytes,
			file:       f,
			hash:       sha256.New(),
		}
	} else {
		if s.active == nil || s.active.id != transferID || s.active.version != version || s.active.sha256 != wantSHA || s.active.totalBytes != totalBytes {
			return nil, sysdep.Invalid("no matching active transfer for transfer_id")
		}
		if offset != s.active.written {
			return nil, sysdep.Invalid("offset %d does not match expected %d", offset, s.active.written)
		}
	}

	if s.active.written+uint64(len(data)) > s.active.totalBytes {
		s.resetTransferLocked(true)
		return nil, sysdep.Invalid("chunk exceeds total_bytes")
	}

	if len(data) > 0 {
		n, err := s.active.file.Write(data)
		if err != nil {
			s.resetTransferLocked(true)
			return nil, fmt.Errorf("write stage chunk: %w", err)
		}
		_, _ = s.active.hash.Write(data[:n])
		s.active.written += uint64(n)
	}

	if !final {
		return &guestdv1.StageWorkspaceBinaryResult{
			ReceivedBytes: s.active.written,
			Verified:      false,
		}, nil
	}

	tr := s.active
	s.active = nil
	written := tr.written
	gotSHA := hex.EncodeToString(tr.hash.Sum(nil))

	failStage := func(err error) (*guestdv1.StageWorkspaceBinaryResult, error) {
		_ = tr.file.Close()
		_ = os.Remove(s.stagePath)
		s.stagedVersion = ""
		s.stagedSHA256 = ""
		return nil, err
	}

	if written != tr.totalBytes || gotSHA != tr.sha256 {
		return failStage(sysdep.Errf(sysdep.CodeChecksumMismatch,
			"staged binary mismatch: got %d bytes, want %d bytes", written, tr.totalBytes))
	}
	if err := tr.file.Chmod(0o755); err != nil {
		return failStage(fmt.Errorf("chmod staged binary: %w", err))
	}
	if err := tr.file.Sync(); err != nil {
		return failStage(fmt.Errorf("fsync staged binary: %w", err))
	}
	if err := tr.file.Close(); err != nil {
		_ = os.Remove(s.stagePath)
		s.stagedVersion = ""
		s.stagedSHA256 = ""
		return nil, fmt.Errorf("close staged binary: %w", err)
	}

	if err := verifyELFForHost(s.stagePath, runtime.GOARCH); err != nil {
		_ = os.Remove(s.stagePath)
		s.stagedVersion = ""
		s.stagedSHA256 = ""
		return nil, err
	}

	selfCtx, cancel := context.WithTimeout(ctx, s.selfcheckTimeout)
	defer cancel()
	argv := []string{
		s.stagePath,
		"--mode=hosted",
		"--demo=false",
		"--socket-fd",
		"--addr=",
		"--preview-addr=",
		"--idle-timeout=30m",
		"--selfcheck",
	}
	res, err := s.runAsDev(selfCtx, argv)
	wantPrefix := "repose-workspace " + tr.version + " ok"
	if err != nil || res.ExitCode != 0 || !strings.HasPrefix(strings.TrimSpace(string(res.Stdout)), wantPrefix) {
		_ = os.Remove(s.stagePath)
		s.stagedVersion = ""
		s.stagedSHA256 = ""
		s.log.Warn("workspace binary selfcheck failed",
			"event", "workspace_stage",
			"version", tr.version,
			"exit_code", res.ExitCode,
		)
		return nil, sysdep.Errf(sysdep.CodeSelftestFailed, "staged binary selfcheck failed (exit %d)", res.ExitCode)
	}

	_ = sysdep.SyncDir(filepath.Dir(s.stagePath))
	s.stagedVersion = tr.version
	s.stagedSHA256 = tr.sha256
	s.log.Info("staged workspace binary verified", "event", "workspace_stage", "version", tr.version)

	return &guestdv1.StageWorkspaceBinaryResult{
		ReceivedBytes: written,
		Verified:      true,
	}, nil
}

func (s *Swapper) resetTransferLocked(removeStage bool) {
	if s.active != nil {
		if s.active.file != nil {
			_ = s.active.file.Close()
		}
		s.active = nil
	}
	if removeStage {
		_ = os.Remove(s.stagePath)
		s.stagedVersion = ""
		s.stagedSHA256 = ""
	}
}

// Swap atomically replaces /usr/local/bin/repose-workspace with the verified
// staged binary and gracefully drains an idle active daemon so systemd socket
// activation launches the new binary with zero VM restart.
func (s *Swapper) Swap(ctx context.Context, req *guestdv1.SwapWorkspaceBinary) (*guestdv1.SwapWorkspaceBinaryResult, error) {
	if !s.paths.Erofs {
		return nil, sysdep.Unimplemented("SwapWorkspaceBinary is for erofs guests; this guest is a Nix guest")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	wantVer := req.GetVersion()
	wantSHA := req.GetSha256()
	if !workspaceupdate.ValidVersion(wantVer) {
		return nil, sysdep.Invalid("invalid version %q", wantVer)
	}
	if !workspaceupdate.ValidSHA256(wantSHA) {
		return nil, sysdep.Invalid("invalid sha256")
	}

	drainTimeout := time.Duration(req.GetDrainTimeoutS()) * time.Second
	if drainTimeout <= 0 {
		drainTimeout = defaultDrainTimeout
	}
	if drainTimeout > maxDrainTimeout {
		drainTimeout = maxDrainTimeout
	}

	activeState, mainPID, err := s.serviceState(ctx)
	if err != nil {
		return nil, fmt.Errorf("query %s state: %w", serviceUnit, err)
	}
	isActive := activeState == "active" || activeState == "activating"

	liveSHA, _ := fileSHA256(s.binaryPath)
	alreadyOnDisk := liveSHA != "" && liveSHA == wantSHA

	var health healthProbe
	var healthErr error
	if isActive {
		health, healthErr = s.probeHealth(ctx)
	}

	// Idempotent already_current check.
	if alreadyOnDisk {
		if !isActive {
			_ = os.Remove(s.stagePath)
			_ = os.Remove(s.stageBakPath)
			s.stagedVersion = ""
			s.stagedSHA256 = ""
			s.updateCache(wantVer, liveSHA)
			return &guestdv1.SwapWorkspaceBinaryResult{
				State:         StateAlreadyCurrent,
				ActiveVersion: wantVer,
				ActiveSha256:  liveSHA,
			}, nil
		}
		if healthErr == nil && health.OK && health.Version == wantVer {
			_ = os.Remove(s.stagePath)
			_ = os.Remove(s.stageBakPath)
			s.stagedVersion = ""
			s.stagedSHA256 = ""
			s.updateCache(health.Version, liveSHA)
			return &guestdv1.SwapWorkspaceBinaryResult{
				State:         StateAlreadyCurrent,
				ActiveVersion: health.Version,
				ActiveSha256:  liveSHA,
			}, nil
		}
	}

	// When the live binary does not yet match wantSHA, require a verified
	// .repose-workspace.stage on disk (re-hashed so guestd restarts never trust
	// stale in-memory metadata).
	if !alreadyOnDisk {
		stageSHA, serr := fileSHA256(s.stagePath)
		if serr != nil || stageSHA != wantSHA {
			return nil, sysdep.Errf(sysdep.CodeFailedPrecondition, "staged binary missing or does not match requested sha256")
		}
		if err := verifyELFForHost(s.stagePath, runtime.GOARCH); err != nil {
			_ = os.Remove(s.stagePath)
			return nil, sysdep.Errf(sysdep.CodeFailedPrecondition, "staged binary failed ELF check")
		}
	}

	// Branch 1: Service is INACTIVE — atomic rename and keep service stopped (0 MB RAM).
	if !isActive {
		if !alreadyOnDisk {
			if err := os.Rename(s.stagePath, s.binaryPath); err != nil {
				return nil, fmt.Errorf("rename staged binary: %w", err)
			}
			_ = sysdep.SyncDir(filepath.Dir(s.binaryPath))
		}
		_ = os.Remove(s.prevPath)
		_ = os.Remove(s.stageBakPath)
		s.stagedVersion = ""
		s.stagedSHA256 = ""
		s.updateCache(wantVer, wantSHA)
		s.log.Info("swapped inactive workspace binary",
			"event", "workspace_swap",
			"outcome", StateSwapped,
			"active", false,
			"version", wantVer,
		)
		return &guestdv1.SwapWorkspaceBinaryResult{
			State:         StateSwapped,
			ActiveVersion: wantVer,
			ActiveSha256:  wantSHA,
		}, nil
	}

	// Branch 2: Service is ACTIVE — check busyness first, keeping .stage on disk if busy.
	if busy, turns, sessions := s.checkActiveBusy(health, healthErr, mainPID); busy {
		curVer := health.Version
		if curVer == "" {
			curVer, _ = s.Info()
		}
		s.log.Info("deferred workspace swap while busy",
			"event", "workspace_swap",
			"outcome", StateDeferredBusy,
			"version", wantVer,
			"active_turns", turns,
			"active_sessions", sessions,
		)
		return &guestdv1.SwapWorkspaceBinaryResult{
			State:          StateDeferredBusy,
			ActiveVersion:  curVer,
			ActiveSha256:   liveSHA,
			ActiveTurns:    turns,
			ActiveSessions: sessions,
		}, nil
	}

	// Prepare overlayfs-safe rollback backup and stage backup before atomic swap.
	hadPrev := false
	prevWasLower := false
	if !alreadyOnDisk {
		lowerSHA, lerr := fileSHA256(s.lowerPath)
		prevWasLower = lerr == nil && lowerSHA != "" && lowerSHA == liveSHA
		_ = os.Remove(s.prevPath)
		if liveSHA != "" {
			hadPrev = true
			if !prevWasLower {
				if err := linkOrCopy(s.binaryPath, s.prevPath, 0o755); err != nil {
					return nil, fmt.Errorf("backup previous workspace binary: %w", err)
				}
			}
		}
		_ = os.Remove(s.stageBakPath)
		_ = linkOrCopy(s.stagePath, s.stageBakPath, 0o755)

		if err := os.Rename(s.stagePath, s.binaryPath); err != nil {
			_ = os.Remove(s.stageBakPath)
			_ = os.Remove(s.prevPath)
			return nil, fmt.Errorf("rename staged binary into place: %w", err)
		}
		_ = sysdep.SyncDir(filepath.Dir(s.binaryPath))
	}

	// Signal the old daemon to exit cleanly.
	usedDrainSignal := healthErr == nil && health.SupportsDrainSignal && mainPID > 0
	if usedDrainSignal {
		if err := s.sendSignal(mainPID, syscall.SIGUSR1); err != nil && !errors.Is(err, syscall.ESRCH) {
			s.log.Warn("failed to send SIGUSR1 to workspace daemon",
				"event", "workspace_swap",
				"version", wantVer,
			)
			return s.rollback(wantVer, hadPrev, prevWasLower), nil
		}
	} else {
		// Older daemon without supports_drain_signal: NEVER send SIGUSR1
		// (default disposition on Linux is immediate fatal Term).
		if err := s.stopService(ctx); err != nil {
			s.log.Warn("systemctl stop failed during workspace swap",
				"event", "workspace_swap",
				"version", wantVer,
			)
		}
	}

	// Poll for old MainPID exit (with 1ms race-guard abort when using SIGUSR1).
	if mainPID > 0 {
		exited, raceBusy, raceHealth := s.waitForExit(ctx, mainPID, drainTimeout, usedDrainSignal)
		if raceBusy {
			// User started a turn/session in the 1ms window before SIGUSR1 arrived.
			if hadPrev {
				_ = s.restorePrevious(prevWasLower)
			}
			if _, serr := os.Stat(s.stageBakPath); serr == nil {
				_ = os.Rename(s.stageBakPath, s.stagePath)
				_ = sysdep.SyncDir(filepath.Dir(s.stagePath))
			}
			_ = os.Remove(s.prevPath)
			s.invalidateCache()
			turns, sessions := extractBusyCounts(raceHealth)
			curVer := raceHealth.Version
			if curVer == "" {
				curVer, _ = s.Info()
			}
			s.log.Info("aborted workspace swap on race-guard busy",
				"event", "workspace_swap",
				"outcome", StateDeferredBusy,
				"version", wantVer,
				"active_turns", turns,
				"active_sessions", sessions,
			)
			return &guestdv1.SwapWorkspaceBinaryResult{
				State:          StateDeferredBusy,
				ActiveVersion:  curVer,
				ActiveSha256:   liveSHA,
				ActiveTurns:    turns,
				ActiveSessions: sessions,
			}, nil
		}
		if !exited {
			s.log.Warn("old workspace daemon did not exit within drain timeout",
				"event", "workspace_swap",
				"version", wantVer,
			)
			return s.rollback(wantVer, hadPrev, prevWasLower), nil
		}
	}

	// Probe /api/v1/health over Unix socket to trigger socket activation of the
	// NEW binary and verify version + new MainPID.
	if err := s.verifyActivatedNewDaemon(ctx, wantVer, mainPID); err != nil {
		s.log.Warn("new workspace daemon failed post-swap health verification",
			"event", "workspace_swap",
			"version", wantVer,
		)
		return s.rollback(wantVer, hadPrev, prevWasLower), nil
	}

	_ = os.Remove(s.prevPath)
	_ = os.Remove(s.stagePath)
	_ = os.Remove(s.stageBakPath)
	_ = os.Remove(s.rollbackPath)
	s.stagedVersion = ""
	s.stagedSHA256 = ""
	s.updateCache(wantVer, wantSHA)

	s.log.Info("swapped active workspace binary",
		"event", "workspace_swap",
		"outcome", StateSwapped,
		"active", true,
		"version", wantVer,
	)
	return &guestdv1.SwapWorkspaceBinaryResult{
		State:         StateSwapped,
		ActiveVersion: wantVer,
		ActiveSha256:  wantSHA,
	}, nil
}

func (s *Swapper) checkActiveBusy(health healthProbe, healthErr error, mainPID int) (busy bool, turns, sessions uint32) {
	if healthErr == nil && health.ActiveTurns != nil {
		t, sess := extractBusyCounts(health)
		if t > 0 || health.AgyACPActive || sess > 0 {
			if health.AgyACPActive && t == 0 {
				t = 1
			}
			return true, t, sess
		}
		return false, 0, 0
	}
	// Old-daemon fallback (no active_turns in /health, or health probe failed):
	// walk cgroup.procs for running agent child comms.
	if s.cgroupHasAgentChild(mainPID) {
		return true, 1, 0
	}
	return false, 0, 0
}

func extractBusyCounts(h healthProbe) (turns, sessions uint32) {
	if h.ActiveTurns != nil && *h.ActiveTurns > 0 {
		turns = uint32(*h.ActiveTurns)
	}
	if h.AgyACPActive && turns == 0 {
		turns = 1
	}
	s := h.PTYSessions + h.BrowserSessions
	if s > 0 {
		sessions = uint32(s)
	}
	return turns, sessions
}

func (s *Swapper) waitForExit(ctx context.Context, pid int, timeout time.Duration, checkRace bool) (exited bool, raceBusy bool, raceHealth healthProbe) {
	deadline := time.Now().Add(timeout)
	raceCheckAt := time.Now().Add(s.raceCheckAfter)
	raceChecked := false

	for {
		if !s.processAlive(pid) {
			return true, false, healthProbe{}
		}
		now := time.Now()
		if checkRace && !raceChecked && !now.Before(raceCheckAt) {
			raceChecked = true
			if h, err := s.probeHealth(ctx); err == nil && h.ActiveTurns != nil && !h.Draining {
				t, sess := extractBusyCounts(h)
				if t > 0 || h.AgyACPActive || sess > 0 {
					return false, true, h
				}
			}
		}
		if now.After(deadline) || ctx.Err() != nil {
			// Final race check before declaring drain timeout failure.
			if checkRace {
				probeCtx, cancel := context.WithTimeout(context.Background(), s.healthProbeTimeout)
				h, err := s.probeHealth(probeCtx)
				cancel()
				if err == nil && h.ActiveTurns != nil && !h.Draining {
					t, sess := extractBusyCounts(h)
					if t > 0 || h.AgyACPActive || sess > 0 {
						return false, true, h
					}
				}
			}
			return false, false, healthProbe{}
		}
		select {
		case <-ctx.Done():
			return false, false, healthProbe{}
		case <-time.After(s.pollInterval):
		}
	}
}

func (s *Swapper) verifyActivatedNewDaemon(ctx context.Context, wantVer string, oldMainPID int) error {
	deadline := time.Now().Add(s.healthTimeout)
	var lastErr error
	for {
		h, err := s.probeHealth(ctx)
		if err == nil && h.OK && h.Version == wantVer {
			_, newPID, serr := s.serviceState(ctx)
			if serr == nil && (oldMainPID == 0 || (newPID > 0 && newPID != oldMainPID)) {
				return nil
			}
			if serr != nil {
				lastErr = serr
			} else {
				lastErr = fmt.Errorf("main pid unchanged (%d)", newPID)
			}
		} else if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("unexpected health version %q (ok=%v), want %q", h.Version, h.OK, wantVer)
		}

		if time.Now().After(deadline) || ctx.Err() != nil {
			if lastErr == nil {
				lastErr = errors.New("health check timed out")
			}
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.healthRetryEvery):
		}
	}
}

func (s *Swapper) rollback(failedVer string, hadPrev, prevWasLower bool) *guestdv1.SwapWorkspaceBinaryResult {
	rbCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = s.stopService(rbCtx)
	_ = s.resetFailed(rbCtx)

	if hadPrev {
		if err := s.restorePrevious(prevWasLower); err != nil {
			s.log.Error("workspace binary rollback restore failed",
				"event", "workspace_swap",
				"version", failedVer,
			)
		}
	}

	_ = os.Remove(s.stagePath)
	_ = os.Remove(s.stageBakPath)
	_ = os.Remove(s.prevPath)
	_ = os.Remove(s.rollbackPath)
	s.stagedVersion = ""
	s.stagedSHA256 = ""
	s.invalidateCache()

	// Probe /api/v1/health to trigger socket activation of the restored daemon.
	var rbHealth healthProbe
	deadline := time.Now().Add(s.healthTimeout)
	for {
		h, err := s.probeHealth(rbCtx)
		if err == nil && h.OK {
			rbHealth = h
			break
		}
		if time.Now().After(deadline) || rbCtx.Err() != nil {
			break
		}
		time.Sleep(s.healthRetryEvery)
	}

	restoredVer, restoredSHA := s.Info()
	if rbHealth.Version != "" {
		restoredVer = rbHealth.Version
	}
	s.log.Warn("rolled back workspace binary",
		"event", "workspace_swap",
		"outcome", StateRolledBack,
		"version", failedVer,
		"active_version", restoredVer,
	)
	return &guestdv1.SwapWorkspaceBinaryResult{
		State:         StateRolledBack,
		ActiveVersion: restoredVer,
		ActiveSha256:  restoredSHA,
	}
}

// restorePrevious restores the prior binary over s.binaryPath. When the prior
// binary came from the read-only erofs lower layer, it copies from s.lowerPath
// into a sibling temp file and renames it into place so overlayfs never creates
// a whiteout hiding the lower file (DECISIONS I-2096).
func (s *Swapper) restorePrevious(prevWasLower bool) error {
	if prevWasLower {
		if err := copyFileAtomic(s.lowerPath, s.rollbackPath, s.binaryPath, 0o755); err != nil {
			return err
		}
		return sysdep.SyncDir(filepath.Dir(s.binaryPath))
	}
	if err := os.Rename(s.prevPath, s.binaryPath); err != nil {
		return err
	}
	return sysdep.SyncDir(filepath.Dir(s.binaryPath))
}

func (s *Swapper) probeHealth(ctx context.Context) (healthProbe, error) {
	probeCtx, cancel := context.WithTimeout(ctx, s.healthProbeTimeout)
	defer cancel()

	tr := &http.Transport{
		DialContext:       s.dialSocket,
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://unix/api/v1/health", nil)
	if err != nil {
		return healthProbe{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return healthProbe{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return healthProbe{}, fmt.Errorf("health status %d", resp.StatusCode)
	}
	var out healthProbe
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return healthProbe{}, err
	}
	return out, nil
}

func (s *Swapper) cgroupHasAgentChild(mainPID int) bool {
	b, err := os.ReadFile(s.cgroupProcs)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err != nil || pid <= 0 || pid == mainPID {
			continue
		}
		commBytes, err := os.ReadFile(filepath.Join(s.procRoot, strconv.Itoa(pid), "comm"))
		if err != nil {
			continue
		}
		if isBusyAgentComm(string(commBytes)) {
			return true
		}
	}
	return false
}

func isBusyAgentComm(raw string) bool {
	c := strings.ToLower(strings.TrimSpace(raw))
	if c == "" {
		return false
	}
	c = strings.TrimPrefix(c, ".")
	for _, prefix := range []string{"claude", "codex", "opencode", "gemini", "agy", "pi", "node", "python", "tmux"} {
		if c == prefix || strings.HasPrefix(c, prefix+"-") || strings.HasPrefix(c, prefix+".") {
			return true
		}
		if prefix == "python" && strings.HasPrefix(c, "python") {
			return true
		}
	}
	return false
}

func verifyELFForHost(path, goarch string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open staged binary for ELF check: %w", err)
	}
	defer func() { _ = f.Close() }()

	var hdr [20]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return sysdep.Invalid("invalid ELF binary")
	}
	if hdr[0] != 0x7f || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return sysdep.Invalid("invalid ELF magic")
	}
	if hdr[4] != elfClass64 || hdr[5] != elfDataLSB {
		return sysdep.Invalid("unsupported ELF class or endianness")
	}
	eMachine := binary.LittleEndian.Uint16(hdr[18:20])
	var wantMachine uint16
	switch goarch {
	case "amd64":
		wantMachine = elfEMX86_64
	case "arm64":
		wantMachine = elfEMAArch64
	default:
		return sysdep.Invalid("unsupported guest architecture %s", goarch)
	}
	if eMachine != wantMachine {
		return sysdep.Invalid("wrong architecture: ELF e_machine %d does not match %s", eMachine, goarch)
	}
	return nil
}

func defaultFreeBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, errors.New("invalid statfs block size")
	}
	return st.Bavail * uint64(st.Bsize), nil
}

func (s *Swapper) defaultProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	// Treat zombie processes awaiting parent wait as exited.
	if b, rerr := os.ReadFile(filepath.Join(s.procRoot, strconv.Itoa(pid), "stat")); rerr == nil {
		line := string(b)
		if idx := strings.LastIndexByte(line, ')'); idx >= 0 && idx+2 < len(line) {
			if line[idx+2] == 'Z' {
				return false
			}
		}
	}
	return true
}

func (s *Swapper) defaultServiceState(ctx context.Context) (string, int, error) {
	return ServiceState(ctx, s.paths, s.runner)
}

// ServiceState is what systemd says of repose-workspace.service: its state and
// its main process, 0 when none runs.
func ServiceState(ctx context.Context, paths sysdep.Paths, runner sysdep.Runner) (string, int, error) {
	res, err := runner.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"systemctl", "show", serviceUnit, "-p", "ActiveState", "-p", "MainPID"},
		Env:       sysdep.DevEnv(paths, "root"),
		MaxOutput: 4 << 10,
	})
	if err != nil {
		return "", 0, err
	}
	if res.ExitCode != 0 {
		return "", 0, fmt.Errorf("systemctl show exited %d", res.ExitCode)
	}
	return parseSystemctlShow(string(res.Stdout)), parseSystemctlMainPID(string(res.Stdout)), nil
}

func parseSystemctlShow(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, l := range lines {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ActiveState="); ok {
			return strings.TrimSpace(v)
		}
	}
	// Support raw --value two-line output in simple fakes.
	if len(lines) > 0 && !strings.Contains(lines[0], "=") {
		return strings.TrimSpace(lines[0])
	}
	return "inactive"
}

func parseSystemctlMainPID(out string) int {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, l := range lines {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "MainPID="); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	if len(lines) > 1 && !strings.Contains(lines[1], "=") {
		n, _ := strconv.Atoi(strings.TrimSpace(lines[1]))
		return n
	}
	return 0
}

func (s *Swapper) defaultStopService(ctx context.Context) error {
	res, err := s.runner.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"systemctl", "stop", serviceUnit},
		Env:       sysdep.DevEnv(s.paths, "root"),
		MaxOutput: 4 << 10,
	})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("systemctl stop exited %d", res.ExitCode)
	}
	return nil
}

func (s *Swapper) defaultResetFailed(ctx context.Context) error {
	_, err := s.runner.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"systemctl", "reset-failed", serviceUnit},
		Env:       sysdep.DevEnv(s.paths, "root"),
		MaxOutput: 4 << 10,
	})
	return err
}

func (s *Swapper) defaultRunAsDev(ctx context.Context, argv []string) (sysdep.RunResult, error) {
	return s.runner.Run(ctx, sysdep.RunSpec{
		Argv:      argv,
		User:      "dev",
		Env:       sysdep.DevEnv(s.paths, "dev"),
		MaxOutput: 4 << 10,
	})
}

func statKey(path string) (ino uint64, size int64, mtimeNs int64, ok bool) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0, 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fi.Size(), fi.ModTime().UnixNano(), true
	}
	return st.Ino, fi.Size(), fi.ModTime().UnixNano(), true
}

func readBinaryCache(path string) (*binaryCache, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var rec binaryCache
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, false
	}
	if !workspaceupdate.ValidSHA256(rec.SHA256) {
		return nil, false
	}
	return &rec, true
}

func writeBinaryCache(path string, rec *binaryCache) {
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_ = sysdep.WriteFileAtomic(path, b, 0o600, -1, -1)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func linkOrCopy(src, dst string, mode os.FileMode) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFileAtomic(src, dst+".tmp", dst, mode)
}

func copyFileAtomic(src, tmpPath, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	cleanup := func(e error) error {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return e
	}
	if _, err := io.Copy(out, in); err != nil {
		return cleanup(err)
	}
	if err := out.Chmod(mode); err != nil {
		return cleanup(err)
	}
	if err := out.Sync(); err != nil {
		return cleanup(err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
